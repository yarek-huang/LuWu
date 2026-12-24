package terminal

import (
	"context"
	"errors"

	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// This file is the frame by frame half of the run binding of 0007.
//
// A terminal session may be bound to exactly one execution: one run, its
// assignment, its task, the node it runs on and the process the acknowledged
// launch receipt named. When a session is bound, isolation, cancel and stop are
// not frozen into the binding row: they are re-read from the execution on every
// frame, so an isolation recorded while a window holds control is already in
// force for the next keystroke.
//
// A session with no binding is simply not bound to an execution; that is the
// case 0006 covered, and its rules are unchanged.

// SessionIdentity is what the source reports about the node and the process
// behind one terminal session. It is the identity a binding is checked against:
// an address alone is not an identity, because the same address on another node
// is another execution.
type SessionIdentity struct {
	SessionID      string
	NodeID         string
	ProcessAddress string
	ProcessCreated *int64
	ProcessPID     *int64
}

// SessionIdentity reports the node and process identity of one session.
func (b *Bridge) SessionIdentity(sessionID string) (SessionIdentity, bool) {
	info, ok := b.sessionInfo(sessionID)
	if !ok {
		return SessionIdentity{}, false
	}
	return identityOf(info), true
}

// identityOf projects a session info onto its identity.
func identityOf(info SessionInfo) SessionIdentity {
	return SessionIdentity{
		SessionID:      info.ID,
		NodeID:         info.NodeID,
		ProcessAddress: info.ProcessAddress,
		ProcessCreated: info.ProcessCreated,
		ProcessPID:     info.ProcessPID,
	}
}

// Matches reports whether a binding names exactly this node and this process.
func (id SessionIdentity) Matches(b sqlite.TerminalBinding) bool {
	return b.MatchesProcess(id.NodeID, id.ProcessAddress, id.ProcessCreated, id.ProcessPID)
}

// Bindable reports whether the session carries enough identity to be bound to
// an execution at all. A session that reports no node or no process cannot
// prove it is the one the receipt named, so it stays unbound.
func (id SessionIdentity) Bindable() bool {
	return id.NodeID != "" && id.ProcessAddress != ""
}

// BindingView is the API shape of a run binding: the execution a terminal
// shows. The task id is the real one, so a page can navigate to the task the
// terminal belongs to instead of guessing one from a session id.
type BindingView struct {
	SessionID      string `json:"session_id"`
	RunID          string `json:"run_id"`
	AssignmentID   string `json:"assignment_id"`
	TaskID         string `json:"task_id"`
	NodeID         string `json:"node_id"`
	ProcessAddress string `json:"process_address"`
	BoundAt        int64  `json:"bound_at"`
}

// bindingViewOf projects a stored binding onto its API shape.
func bindingViewOf(b sqlite.TerminalBinding) *BindingView {
	return &BindingView{
		SessionID:      b.SessionID,
		RunID:          b.RunID,
		AssignmentID:   b.AssignmentID,
		TaskID:         b.TaskID,
		NodeID:         b.NodeID,
		ProcessAddress: b.ProcessAddress,
		BoundAt:        b.BoundAt,
	}
}

// BindingOf returns the execution a session shows, or nil when it is unbound.
func (b *Bridge) BindingOf(ctx context.Context, sessionID string) (*BindingView, error) {
	binding, err := b.BoundExecution(ctx, sessionID)
	if err != nil || binding == nil {
		return nil, err
	}
	return bindingViewOf(*binding), nil
}

// BoundExecution reads the execution a session shows, if it is bound. It reads
// only: the binding is written by the control service from a verified receipt.
func (b *Bridge) BoundExecution(ctx context.Context, sessionID string) (*sqlite.TerminalBinding, error) {
	if b == nil || b.store == nil || !b.SourceWired() {
		return nil, ErrNoSource
	}
	binding, err := b.store.TerminalBindingBySession(ctx, b.store.Read(), sessionID)
	if err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return binding, nil
}

// boundExecutionDenial is the per frame check of the bound execution. It
// returns nil for a session that is not bound to a run: an unbound terminal
// keeps the rules it already had.
func (b *Bridge) boundExecutionDenial(info SessionInfo) error {
	if b == nil || b.store == nil {
		return nil
	}
	// The frame path has no request context of its own: the check is short,
	// read only and must not be cancelled by a closing connection.
	ctx := context.WithoutCancel(context.Background())
	binding, err := b.BoundExecution(ctx, info.ID)
	if err != nil || binding == nil {
		return nil
	}
	// 1. The terminal record must still be the one the receipt named. The same
	//    address on another node, or the same address after the record was
	//    replaced, is a different execution and does not inherit the binding.
	if !identityOf(info).Matches(*binding) {
		return deny(DenySessionRebound, "终端身份与执行绑定不一致")
	}
	// 2. Isolation, cancel and stop are read from the run itself, not from what
	//    the window believes.
	run, err := b.store.Run(ctx, b.store.Read(), binding.RunID)
	if err != nil {
		return deny(DenyExecutionStopped, "执行记录不可读，停止转发")
	}
	if run.Isolated {
		return deny(DenySessionIsolated, "该执行已隔离，禁止继续输入")
	}
	if !run.Active || run.Phase == sqlite.RunPhaseStopPending || run.Phase == sqlite.RunPhaseEnded {
		return deny(DenyExecutionStopped, "该执行已结束，禁止继续输入")
	}
	stops, err := b.store.ListStopIntentsForRun(ctx, b.store.Read(), run.ID)
	if err != nil {
		return deny(DenyExecutionStopped, "停止请求不可读，停止转发")
	}
	for _, in := range stops {
		if in.State != sqlite.StopStateConfirmed {
			return deny(DenyExecutionStopped, "该执行已请求停止")
		}
	}
	return nil
}
