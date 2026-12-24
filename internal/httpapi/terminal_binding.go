package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
	"github.com/yarek-huang/LuWu/internal/terminal"
)

// The binding of a terminal session to the execution it shows.
//
// The request names a session and nothing else: the run is in the path, and
// the assignment, the task, the node and the process identity all come from the
// acknowledged launch receipt of that run. A browser that claims a task or a run
// on its own cannot create a binding, because nothing it sends is trusted to
// say which execution a terminal belongs to.

// terminalBindingBody is the whole of what a caller may propose.
type terminalBindingBody struct {
	SessionID string `json:"session_id"`
}

// handleBindTerminal binds one terminal session to the execution whose launch
// receipt was acknowledged.
//
// It refuses when the receipt is not an acknowledged one (an unknown send is
// not a known execution), when the session reports a different node or a
// different process than the receipt named, and when the session or the run is
// already bound elsewhere. Binding never rewrites: a second execution binds a
// second row.
func (s *Server) handleBindTerminal(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	bridge, ok := s.terminalBridge(w, r)
	if !ok {
		return
	}
	runID := r.PathValue("id")
	var req terminalBindingBody
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidRequest,
			"绑定终端需要 session_id"))
		return
	}

	// The binding names a terminal record, so the record has to exist first. A
	// session the source no longer offers stays unknown and is refused below.
	if err := bridge.EnsureSession(r.Context(), sessionID); err != nil {
		if errors.Is(err, terminal.ErrSessionNotFound) {
			writeError(w, r, newError(http.StatusNotFound, CodeNotFound,
				"终端会话不存在").with("session_id", sessionID))
			return
		}
		writeError(w, r, storeError(err))
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "run.bind_terminal", target: runID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			binding, apiErr := s.buildTerminalBinding(ctx, tx, bridge, runID, sessionID)
			if apiErr != nil {
				return result{}, apiErr
			}
			if err := s.deps.Store.BindTerminalSession(ctx, tx, binding); err != nil {
				if errors.Is(err, sqlite.ErrConflict) {
					return result{}, newError(http.StatusConflict, CodeConflict,
						"该终端或该执行已经绑定到别的执行").with("session_id", sessionID).with("run_id", runID)
				}
				return result{}, err
			}
			// The insert may have been a no-op because the session was already
			// bound: the stored row decides, never this request.
			stored, err := s.deps.Store.TerminalBindingBySession(ctx, tx, sessionID)
			if err != nil {
				return result{}, err
			}
			if stored.RunID != runID || stored.TaskID != binding.TaskID {
				return result{}, newError(http.StatusConflict, CodeConflict,
					"该终端已绑定到另一个执行，不能改写绑定").
					with("session_id", sessionID).with("run_id", stored.RunID)
			}
			now := s.nowMS()
			if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
				RequestID: requestID(r), ActorID: sc.actorID, ObjectID: sessionID,
				Action: audit.ActionTerminalBind, Result: audit.ResultOK,
				Summary: audit.Redact("绑定终端到执行 " + runID),
			}, now); err != nil {
				return result{}, err
			}
			if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "terminal.bound", binding.TaskID,
				map[string]any{
					"session_id": binding.SessionID, "run_id": binding.RunID,
					"assignment_id": binding.AssignmentID, "task_id": binding.TaskID,
					"node_id": binding.NodeID, "process_address": binding.ProcessAddress,
				}, now); err != nil {
				return result{}, err
			}
			run, err := s.deps.Store.Run(ctx, tx, runID)
			if err != nil {
				return result{}, err
			}
			revision := run.Revision
			return result{
				status:   http.StatusCreated,
				data:     map[string]any{"binding": terminalBindingView(*stored)},
				revision: &revision,
			}, nil
		})
}

// buildTerminalBinding assembles the binding from server side facts only. The
// caller's session id is checked against what the runtime reports; the
// execution identity comes from the launch intent and the acknowledged receipt.
func (s *Server) buildTerminalBinding(ctx context.Context, q sqlite.Querier, bridge *terminal.Bridge,
	runID, sessionID string) (sqlite.TerminalBinding, *apiError) {
	run, err := s.deps.Store.Run(ctx, q, runID)
	if err != nil {
		return sqlite.TerminalBinding{}, storeError(err)
	}
	attempt, err := s.deps.Store.LaunchAttemptForRun(ctx, q, runID)
	if err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			return sqlite.TerminalBinding{}, newError(http.StatusConflict, CodeConflict,
				"该执行还没有启动回执，不能绑定终端").with("run_id", runID)
		}
		return sqlite.TerminalBinding{}, storeError(err)
	}
	if attempt.Outcome != sqlite.AttemptAcknowledged {
		// An unknown send is not a known execution: there is nothing to bind to.
		return sqlite.TerminalBinding{}, newError(http.StatusConflict, CodeConflict,
			"启动结果未核实，不能绑定终端").with("outcome", attempt.Outcome)
	}
	if strings.TrimSpace(attempt.ReceiptAddress) == "" {
		return sqlite.TerminalBinding{}, newError(http.StatusConflict, CodeConflict,
			"启动回执没有终端地址，不能绑定终端")
	}
	intent, err := s.deps.Store.LaunchIntentForRun(ctx, q, runID)
	if err != nil {
		return sqlite.TerminalBinding{}, storeError(err)
	}
	ident, ok := bridge.SessionIdentity(sessionID)
	if !ok {
		return sqlite.TerminalBinding{}, newError(http.StatusNotFound, CodeNotFound,
			"终端会话不存在").with("session_id", sessionID)
	}
	if !ident.Bindable() {
		return sqlite.TerminalBinding{}, newError(http.StatusConflict, CodeTerminalDenied,
			"该终端没有报告节点与进程身份，不能绑定到执行").with("session_id", sessionID)
	}
	binding := sqlite.TerminalBinding{
		SessionID:       sessionID,
		RunID:           run.ID,
		AssignmentID:    run.AssignmentID,
		TaskID:          run.TaskID,
		NodeID:          intent.NodeID,
		ProcessAddress:  attempt.ReceiptAddress,
		ProcessCreated:  attempt.ReceiptCreated,
		ProcessPID:      attempt.ReceiptPid,
		LaunchAttemptID: attempt.ID,
		ReceiptJSON:     attempt.ReceiptJSON,
		BoundAt:         s.nowMS(),
	}
	// Node and process together are the identity. The same address on another
	// node is another execution and never borrows this receipt.
	if !ident.Matches(binding) {
		return sqlite.TerminalBinding{}, newError(http.StatusConflict, CodeTerminalDenied,
			"终端报告的节点或进程与启动回执不一致，不能绑定").
			with("session_id", sessionID).with("session_node_id", ident.NodeID).
			with("receipt_node_id", binding.NodeID).
			with("session_process_address", ident.ProcessAddress).
			with("receipt_process_address", binding.ProcessAddress)
	}
	return binding, nil
}

// terminalBindingView is the API shape of one binding.
func terminalBindingView(b sqlite.TerminalBinding) map[string]any {
	out := map[string]any{
		"session_id": b.SessionID, "run_id": b.RunID, "assignment_id": b.AssignmentID,
		"task_id": b.TaskID, "node_id": b.NodeID, "process_address": b.ProcessAddress,
		"bound_at": b.BoundAt, "launch_attempt_id": b.LaunchAttemptID,
	}
	if b.ProcessCreated != nil {
		out["process_created"] = *b.ProcessCreated
	}
	if b.ProcessPID != nil {
		out["process_pid"] = *b.ProcessPID
	}
	return out
}
