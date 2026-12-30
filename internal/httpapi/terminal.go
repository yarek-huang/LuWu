package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
	"github.com/yarek-huang/LuWu/internal/terminal"
)

// TerminalPath is the WebSocket path a browser attaches to with a ticket.
const TerminalPath = "/api/v1/terminals/ws"

// Terminal error codes.
const (
	CodeTerminalUnavailable = "TERMINAL_UNAVAILABLE"
	CodeTerminalNotFound    = "TERMINAL_NOT_FOUND"
	CodeTerminalRefused     = "TERMINAL_REFUSED"
	CodeTerminalDenied      = "TERMINAL_INPUT_DENIED"
	CodeControlHeld         = "CONTROL_HELD"
	CodeControlEpoch        = "CONTROL_EPOCH_MISMATCH"
	CodeBlockNotFound       = "BLOCK_NOT_FOUND"
)

// The bridge is optional on purpose. A build that wired no terminal source
// refuses every terminal request (default deny) instead of pretending a
// terminal exists: this slice is simulated only (§6, §8.2).
func (s *Server) terminalBridge(w http.ResponseWriter, r *http.Request) (*terminal.Bridge, bool) {
	bridge, apiErr := s.terminalBridgeOrError()
	if apiErr != nil {
		writeError(w, r, apiErr)
		return nil, false
	}
	return bridge, true
}

// terminalBridgeOrError is the same refusal as an error, for call sites inside
// a transaction that must not write a response themselves.
func (s *Server) terminalBridgeOrError() (*terminal.Bridge, *apiError) {
	if s.deps.Terminals == nil || !s.deps.Terminals.SourceWired() {
		return nil, newError(http.StatusServiceUnavailable, CodeTerminalUnavailable,
			"本构建未接入终端运行时，终端接口默认拒绝").retryable(false)
	}
	return s.deps.Terminals, nil
}

// terminalError maps a bridge refusal onto the API contract.
func terminalError(err error) *apiError {
	switch {
	case errors.Is(err, terminal.ErrNoSource):
		return newError(http.StatusServiceUnavailable, CodeTerminalUnavailable,
			"本构建未接入终端运行时").retryable(false)
	case errors.Is(err, terminal.ErrSessionNotFound):
		return newError(http.StatusNotFound, CodeTerminalNotFound, "终端会话不存在")
	case errors.Is(err, terminal.ErrControlHeld):
		return newError(http.StatusConflict, CodeControlHeld,
			"另一个连接持有输入权；接管需要显式确认")
	case errors.Is(err, terminal.ErrControlEpoch):
		return newError(http.StatusConflict, CodeControlEpoch,
			"输入权 epoch 已变化，请重新读取后重试")
	case errors.Is(err, terminal.ErrControlRefused):
		return newError(http.StatusConflict, CodeTerminalRefused,
			"当前不可写入该会话（服务只读、节点未核实、执行已隔离或程序不可交互）")
	case errors.Is(err, terminal.ErrNotWriter):
		return newError(http.StatusConflict, CodeTerminalDenied, "本连接不持有输入权")
	default:
		return storeError(err)
	}
}

// handleListTerminalSessions lists the sessions the wired source offers, with
// their four kinds of facts and pending blocker count.
func (s *Server) handleListTerminalSessions(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	bridge, ok := s.terminalBridge(w, r)
	if !ok {
		return
	}
	sessions, err := bridge.ListSessions(r.Context())
	if err != nil {
		writeError(w, r, terminalError(err))
		return
	}
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data:   map[string]any{"sessions": sessions},
	}, false)
}

// handleGetTerminalSession returns one session with facts and blocks.
func (s *Server) handleGetTerminalSession(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	bridge, ok := s.terminalBridge(w, r)
	if !ok {
		return
	}
	view, err := bridge.SessionViewOf(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, r, terminalError(err))
		return
	}
	s.writeResult(w, r, result{status: http.StatusOK, data: map[string]any{"session": view}}, false)
}

// factsResponse is the four kinds plus the appended history.
type factsResponse struct {
	SessionID string              `json:"session_id"`
	Facts     terminal.FactsView  `json:"facts"`
	History   []historyRecordView `json:"history"`
}

type historyRecordView struct {
	ID            int64  `json:"id"`
	Kind          string `json:"kind"`
	Status        string `json:"status"`
	Reason        string `json:"reason,omitempty"`
	Source        string `json:"source"`
	Incarnation   string `json:"incarnation,omitempty"`
	Stale         bool   `json:"stale"`
	ObservedAt    int64  `json:"observed_at"`
	RecordedAt    int64  `json:"recorded_at"`
	IgnoredReason string `json:"ignored_reason,omitempty"`
}

// handleTerminalFacts returns the four kinds of fact and their history. The four
// are recorded separately, and a refused observation stays in the history with
// the reason it was refused.
func (s *Server) handleTerminalFacts(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	bridge, ok := s.terminalBridge(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	facts, history, err := bridge.SessionFacts(r.Context(), id)
	if err != nil {
		writeError(w, r, terminalError(err))
		return
	}
	views := make([]historyRecordView, 0, len(history))
	for _, rec := range history {
		views = append(views, historyRecordView{
			ID:            rec.ID,
			Kind:          rec.Kind,
			Status:        rec.Status,
			Reason:        rec.Reason,
			Source:        rec.Source,
			Incarnation:   rec.Incarnation,
			Stale:         rec.Stale,
			ObservedAt:    rec.ObservedAt,
			RecordedAt:    rec.RecordedAt,
			IgnoredReason: rec.IgnoredReason,
		})
	}
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data:   map[string]any{"facts": factsResponse{SessionID: id, Facts: facts, History: views}},
	}, false)
}

// blockView is the API shape of one blocking episode.
type blockView struct {
	BlockID      string  `json:"block_id"`
	SessionID    string  `json:"session_id"`
	Kind         string  `json:"kind"`
	Occurrence   string  `json:"occurrence"`
	Detail       string  `json:"detail,omitempty"`
	State        string  `json:"state"`
	OccurrenceNo int     `json:"occurrence_no"`
	OpenedAt     int64   `json:"opened_at"`
	ReadAt       *int64  `json:"read_at,omitempty"`
	ResolvedAt   *int64  `json:"resolved_at,omitempty"`
	ResolvedBy   *string `json:"resolved_by,omitempty"`
	// Pending is true for open and read: reading a blocker does not lift it.
	Pending bool `json:"pending"`
}

func viewOfBlock(b sqlite.TerminalBlock) blockView {
	return blockView{
		BlockID:      b.ID,
		SessionID:    b.SessionID,
		Kind:         b.Kind,
		Occurrence:   b.Occurrence,
		Detail:       b.Detail,
		State:        b.State,
		OccurrenceNo: b.OccurrenceNo,
		OpenedAt:     b.OpenedAt,
		ReadAt:       b.ReadAt,
		ResolvedAt:   b.ResolvedAt,
		ResolvedBy:   b.ResolvedBy,
		Pending:      b.Pending(),
	}
}

// handleTerminalBlocks lists the blocking episodes of one session. Resolved
// episodes stay in the list as history unless pending=1 asks for the inbox set.
func (s *Server) handleTerminalBlocks(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	bridge, ok := s.terminalBridge(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if _, err := bridge.SessionViewOf(r.Context(), id); err != nil {
		writeError(w, r, terminalError(err))
		return
	}
	pendingOnly := r.URL.Query().Get("pending") == "1" || r.URL.Query().Get("pending") == "true"
	blocks, err := s.deps.Store.ListTerminalBlocks(r.Context(), s.deps.Store.Read(), id, pendingOnly)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	views := make([]blockView, 0, len(blocks))
	for _, b := range blocks {
		views = append(views, viewOfBlock(b))
	}
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data:   map[string]any{"blocks": views, "pending_only": pendingOnly},
	}, false)
}

// handleReadBlock marks a blocker as read. Reading does not lift it: the state
// moves to read and the block stays pending, which the response says outright.
func (s *Server) handleReadBlock(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	if _, ok := s.terminalBridge(w, r); !ok {
		return
	}
	sessionID := r.PathValue("id")
	blockID := r.PathValue("blockID")
	body, apiErr := s.decodeBody(w, r, &struct{}{})
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	s.runIdempotent(w, r, sc, idemRequest{
		operation: sessionScopedOperation("terminal.block_read|"+sessionID+"|"+blockID, sc.session.ID),
		target:    blockID,
	}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		block, err := s.deps.Store.TerminalBlockByID(ctx, tx, blockID)
		if err != nil {
			if errors.Is(err, sqlite.ErrNotFound) {
				return result{}, newError(http.StatusNotFound, CodeBlockNotFound, "阻塞记录不存在")
			}
			return result{}, err
		}
		if block.SessionID != sessionID {
			return result{}, newError(http.StatusNotFound, CodeBlockNotFound, "阻塞记录不属于该会话")
		}
		now := s.nowMS()
		updated, err := s.deps.Store.MarkTerminalBlockRead(ctx, tx, blockID, now)
		if err != nil {
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			ActorID:   sc.actorID,
			ObjectID:  blockID,
			Action:    audit.ActionTerminalBlockRead,
			Result:    audit.ResultOK,
			Summary:   audit.Redact("标记终端阻塞已读：" + updated.Kind),
		}, now); err != nil {
			return result{}, err
		}
		// The state change is read; the blocker is still pending. An event
		// records that it was looked at, not that it was lifted.
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "terminal.block_read", blockID, map[string]any{
			"session_id": sessionID,
			"block_id":   blockID,
			"read_lifts": false,
			"pending":    updated.Pending(),
		}, now); err != nil {
			return result{}, err
		}
		return result{
			status: http.StatusOK,
			data: map[string]any{
				"block":         viewOfBlock(*updated),
				"read_lifts":    false,
				"still_pending": updated.Pending(),
			},
		}, nil
	})
}

// resolveBlockRequest is the body of a resolution.
type resolveBlockRequest struct {
	// Reason records why a person considers the blocking condition over.
	Reason string `json:"reason"`
}

// handleResolveBlock lifts a blocker after a person confirmed the condition
// ended. The resolved episode stays as history; a recurrence is a new
// occurrence and reminds again.
func (s *Server) handleResolveBlock(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	if _, ok := s.terminalBridge(w, r); !ok {
		return
	}
	sessionID := r.PathValue("id")
	blockID := r.PathValue("blockID")
	var req resolveBlockRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	if strings.TrimSpace(req.Reason) == "" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidRequest,
			"解除阻塞需要填写原因"))
		return
	}
	s.runIdempotent(w, r, sc, idemRequest{
		operation: sessionScopedOperation("terminal.block_resolve|"+sessionID+"|"+blockID, sc.session.ID),
		target:    blockID,
	}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		block, err := s.deps.Store.TerminalBlockByID(ctx, tx, blockID)
		if err != nil {
			if errors.Is(err, sqlite.ErrNotFound) {
				return result{}, newError(http.StatusNotFound, CodeBlockNotFound, "阻塞记录不存在")
			}
			return result{}, err
		}
		if block.SessionID != sessionID {
			return result{}, newError(http.StatusNotFound, CodeBlockNotFound, "阻塞记录不属于该会话")
		}
		now := s.nowMS()
		updated, err := s.deps.Store.ResolveTerminalBlock(ctx, tx, blockID, sc.actorID, now)
		if err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusConflict, CodeInvalidRequest,
					"该阻塞已解除；复发会记为新的发生")
			}
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			ActorID:   sc.actorID,
			ObjectID:  blockID,
			Action:    audit.ActionTerminalBlockResolved,
			Result:    audit.ResultOK,
			Summary:   audit.Redact("解除终端阻塞：" + req.Reason),
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "terminal.block_resolved", blockID, map[string]any{
			"session_id": sessionID,
			"block_id":   blockID,
			"reason":     audit.Redact(req.Reason),
			"pending":    false,
		}, now); err != nil {
			return result{}, err
		}
		return result{status: http.StatusOK, data: map[string]any{"block": viewOfBlock(*updated)}}, nil
	})
}

// inboxItem is one pending blocker plus the four kinds of the session it sits
// on: the inbox locates the terminal to look at, it does not judge delivery.
type inboxItem struct {
	Block   blockView           `json:"block"`
	Session inboxSessionSummary `json:"session"`
}

type inboxSessionSummary struct {
	SessionID   string               `json:"session_id"`
	DisplayName string               `json:"display_name"`
	NodeLabel   string               `json:"node_label,omitempty"`
	Facts       terminal.FactsView   `json:"facts"`
	Control     terminal.ControlView `json:"control"`
	Trusted     bool                 `json:"node_trusted"`
	Isolated    bool                 `json:"isolated"`
	// RunID, AssignmentID and TaskID name the execution the session is bound
	// to. They are the real ids from the binding, so the inbox can isolate by
	// task and open the task the terminal belongs to instead of treating a
	// session id as one. They are absent while the session is unbound.
	RunID        string `json:"run_id,omitempty"`
	AssignmentID string `json:"assignment_id,omitempty"`
	TaskID       string `json:"task_id,omitempty"`
}

// handleInbox is the inbox projection: every pending blocker, with the four
// kinds of its session side by side. A read blocker is still listed — reading
// it did not lift it.
func (s *Server) handleInbox(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	bridge, ok := s.terminalBridge(w, r)
	if !ok {
		return
	}
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 || v > 500 {
			writeError(w, r, newError(http.StatusBadRequest, CodeInvalidRequest,
				"limit 必须在 1..500 之间"))
			return
		}
		limit = v
	}
	blocks, err := s.deps.Store.ListPendingTerminalBlocks(r.Context(), s.deps.Store.Read(), limit)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}

	summaries := map[string]inboxSessionSummary{}
	views, err := bridge.ListSessions(r.Context())
	if err != nil {
		writeError(w, r, terminalError(err))
		return
	}
	for _, ses := range views {
		summary := inboxSessionSummary{
			SessionID:   ses.SessionID,
			DisplayName: ses.DisplayName,
			NodeLabel:   ses.NodeLabel,
			Facts:       ses.Facts,
			Control:     ses.Control,
			Trusted:     ses.Trusted,
			Isolated:    ses.Isolated,
		}
		if ses.Binding != nil {
			summary.RunID = ses.Binding.RunID
			summary.AssignmentID = ses.Binding.AssignmentID
			summary.TaskID = ses.Binding.TaskID
		}
		summaries[ses.SessionID] = summary
	}

	items := make([]inboxItem, 0, len(blocks))
	for _, b := range blocks {
		summary, ok := summaries[b.SessionID]
		if !ok {
			// The source no longer offers the session: the block is still
			// pending and still listed, without inventing facts for it. The
			// binding survives the session, so the task id it carries is still
			// the real one.
			summary = inboxSessionSummary{SessionID: b.SessionID, DisplayName: b.SessionID}
			binding, err := bridge.BindingOf(r.Context(), b.SessionID)
			if err == nil && binding != nil {
				summary.RunID = binding.RunID
				summary.AssignmentID = binding.AssignmentID
				summary.TaskID = binding.TaskID
			}
		}
		items = append(items, inboxItem{Block: viewOfBlock(b), Session: summary})
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Block.OpenedAt != items[j].Block.OpenedAt {
			return items[i].Block.OpenedAt < items[j].Block.OpenedAt
		}
		return items[i].Block.BlockID < items[j].Block.BlockID
	})

	// The business event cursor is included so an open page can follow the
	// stream; the runtime sequence is never exposed as a cursor.
	cursor, err := s.deps.Store.EventHighWater(r.Context(), s.deps.Store.Read())
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data:   map[string]any{"items": items, "cursor": cursor},
	}, false)
}

// controlRequest is the body of a takeover.
type controlRequest struct {
	ConnectionID  string `json:"connection_id"`
	ExpectedEpoch uint64 `json:"expected_epoch"`
	// Takeover must be true to displace another connection. Without it a held
	// session answers 409 instead of silently moving the authority.
	Takeover bool `json:"takeover"`
}

// ---------------------------------------------------------------------------
// WebSocket attach
// ---------------------------------------------------------------------------

// handleTerminalWS attaches a browser to a terminal session.
//
// The handshake is the same gate as the event stream: exact Origin, the session
// cookie, and a single use ticket bound to that session. The connection starts
// read-only: writing needs an explicit control grant, so a reconnected or a
// second window can look but not type.
func (s *Server) handleTerminalWS(w http.ResponseWriter, r *http.Request) {
	if apiErr := s.checkOrigin(r); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	bridge, ok := s.terminalBridge(w, r)
	if !ok {
		return
	}
	ticketPlain := r.URL.Query().Get("ticket")
	if ticketPlain == "" {
		writeError(w, r, newError(http.StatusUnauthorized, CodeTicketRejected, "缺少 ticket"))
		return
	}
	cookie, err := r.Cookie(CookieName)
	if err != nil || cookie.Value == "" {
		writeError(w, r, newError(http.StatusUnauthorized, CodeUnauthenticated,
			"WS 握手必须携带签发票据的会话 Cookie"))
		return
	}
	sessionID := strings.TrimSpace(r.URL.Query().Get("session_id"))
	if sessionID == "" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidRequest,
			"终端连接必须指定 session_id"))
		return
	}
	connID := strings.TrimSpace(r.URL.Query().Get("connection_id"))

	ctx := r.Context()
	now := s.nowMS()
	var handshake sqlite.TicketHandshake
	err = s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		out, err := s.deps.Store.ConsumeTicketForSession(ctx, tx, sqlite.TicketHandshakeRequest{
			TicketHash: s.ticketDigest(ticketPlain),
			CookieHash: s.sessionDigest(cookie.Value),
			Kind:       StreamTerminal,
			TargetID:   sessionID,
			Now:        now,
			IdleTTLMS:  s.idleTTLMS(),
		})
		handshake = out
		return err
	})
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	if handshake.Rejection != sqlite.HandshakeAccepted || !handshake.Consumed {
		rejection := handshake.Rejection
		if rejection == sqlite.HandshakeAccepted {
			rejection = sqlite.HandshakeTicketSpent
		}
		writeError(w, r, handshakeError(rejection))
		return
	}
	session := handshake.Session
	state(r).actorID = session.ActorID

	// The browser session is re-checked before every frame, so a logout, a
	// rotation or an idle timeout stops input at once instead of at the next
	// reconnect.
	browserSessionID := session.ID
	alive := func() bool {
		ok, err := s.deps.Store.SessionAlive(context.WithoutCancel(ctx), s.deps.Store.Read(),
			browserSessionID, s.nowMS(), s.idleTTLMS())
		if err != nil {
			return false
		}
		return ok
	}

	attachment, err := bridge.Attach(ctx, terminal.AttachRequest{
		BrowserSessionID: browserSessionID,
		ActorID:          session.ActorID,
		ConnectionID:     connID,
		SessionID:        sessionID,
		Alive:            alive,
	})
	if err != nil {
		writeError(w, r, terminalError(err))
		return
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		attachment.Detach(terminal.EndDetached)
		s.deps.Logger.Warn("terminal_ws_upgrade_failed", "request_id", requestID(r))
		return
	}
	defer conn.CloseNow()
	// Closing the browser side never stops the program: it only detaches this
	// connection and revokes its write authority.
	defer attachment.Detach(terminal.EndDetached)

	// The reader below owns the read side, so CloseRead is not used: it would
	// consume and discard every frame before the authorization chain saw it.
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Writer: drain the attachment queue into the socket.
	writeErr := make(chan error, 1)
	go func() {
		for {
			select {
			case <-streamCtx.Done():
				writeErr <- nil
				return
			case body := <-attachment.Out():
				writeCtx, wCancel := context.WithTimeout(streamCtx, 5*time.Second)
				werr := conn.Write(writeCtx, websocket.MessageText, body)
				wCancel()
				if werr != nil {
					writeErr <- werr
					return
				}
				attachment.ConsumedForWriter(len(body))
			}
		}
	}()

	// Reader: authorize every frame.
	readErr := make(chan error, 1)
	go func() {
		for {
			_, body, rerr := conn.Read(streamCtx)
			if rerr != nil {
				readErr <- rerr
				return
			}
			msg, derr := terminal.DecodeClientMessage(body)
			if derr != nil {
				s.reportDenial(streamCtx, conn, attachment, terminal.DenyUnknownMessage, "消息格式无效")
				continue
			}
			s.dispatchClientFrame(streamCtx, conn, attachment, msg)
		}
	}()

	select {
	case <-streamCtx.Done():
	case <-writeErr:
	case <-readErr:
	}
	_ = conn.Close(websocket.StatusNormalClosure, "detached")
}

// dispatchClientFrame routes one browser frame through the bridge. Every frame
// that could change the node goes through the same authorization chain; a
// refusal answers with the reason and is audited without the bytes.
func (s *Server) dispatchClientFrame(ctx context.Context, conn *websocket.Conn,
	a *terminal.Attachment, msg terminal.ClientMessage) {
	var err error
	switch msg.Type {
	case terminal.MsgConsumed:
		err = a.Consumed(msg.Bytes)
	case terminal.MsgInput:
		err = a.Input(msg)
	case terminal.MsgAutoInput:
		err = a.AutomaticInput(msg)
	case terminal.MsgResize:
		err = a.Resize(msg)
	case terminal.MsgFocus:
		err = a.Focus(msg)
	case terminal.MsgInterrupt:
		err = a.Interrupt(msg)
	default:
		err = &terminal.DenyError{Reason: terminal.DenyUnknownMessage, Message: "不支持的消息类型"}
	}
	if err != nil {
		reason := terminal.DenyUnknownMessage
		text := err.Error()
		var d *terminal.DenyError
		if errors.As(err, &d) {
			reason = d.Reason
			text = d.Message
		}
		s.reportDenial(ctx, conn, a, reason, text)
	}
}

// reportDenial tells the browser why a frame was refused and records the fact
// in the audit trail. The frame's bytes are never part of either.
func (s *Server) reportDenial(ctx context.Context, conn *websocket.Conn,
	a *terminal.Attachment, reason, message string) {
	a.Deny(reason, message)

	now := s.nowMS()
	_ = s.deps.Store.WriteTx(context.WithoutCancel(ctx), func(ctx context.Context, tx *sql.Tx) error {
		return s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			ObjectID: a.ID(),
			Action:   audit.ActionTerminalInputDenied,
			Result:   audit.ResultDenied,
			Summary:  audit.Redact("拒绝终端帧：" + reason),
		}, now)
	})
}

// controlView is the API shape of one control grant.
type controlGrantView struct {
	SessionID     string `json:"session_id"`
	ConnectionID  string `json:"connection_id"`
	ControlEpoch  uint64 `json:"control_epoch"`
	ExpiresAt     int64  `json:"expires_at"`
	PreviousEpoch uint64 `json:"previous_control_epoch,omitempty"`
	// Note states the boundary the caller has to show: bytes already forwarded
	// to the node cannot be called back by a takeover.
	Note string `json:"note"`
}

// handleTakeControl grants the write authority to one connection.
//
// It is a write action (session, Origin and CSRF are checked) but deliberately
// not an idempotent business action: replaying a grant would reopen authority
// that was revoked, which §6.4 forbids. The grant lives in process memory and
// dies with the connection, the browser session or the service.
func (s *Server) handleTakeControl(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	bridge, ok := s.terminalBridge(w, r)
	if !ok {
		return
	}
	sessionID := r.PathValue("id")
	var req controlRequest
	if _, apiErr := s.decodeBody(w, r, &req); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	if strings.TrimSpace(req.ConnectionID) == "" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidRequest,
			"接管输入权需要 connection_id"))
		return
	}
	attachment, found := bridge.AttachmentByConnection(req.ConnectionID)
	if !found {
		writeError(w, r, newError(http.StatusConflict, CodeTerminalDenied,
			"该连接已结束，输入权随连接一起失效").with("connection_id", req.ConnectionID))
		return
	}
	if attachment.SessionID() != sessionID {
		writeError(w, r, newError(http.StatusConflict, CodeTerminalDenied,
			"该连接不属于这个终端会话"))
		return
	}
	if attachment.BrowserSessionID() != sc.session.ID {
		// A connection of another browser session is not this caller's to take.
		writeError(w, r, newError(http.StatusForbidden, CodeTerminalDenied,
			"该连接不属于当前浏览器会话"))
		return
	}
	grant, err := bridge.TakeControl(r.Context(), attachment, req.ExpectedEpoch, req.Takeover)
	if err != nil {
		writeError(w, r, terminalError(err))
		return
	}
	now := s.nowMS()
	_ = s.deps.Store.WriteTx(r.Context(), func(ctx context.Context, tx *sql.Tx) error {
		return s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			ActorID:   sc.actorID,
			ObjectID:  sessionID,
			Action:    audit.ActionTerminalControlTake,
			Result:    audit.ResultOK,
			Summary:   audit.Redact("接管终端输入权，epoch " + strconv.FormatUint(grant.ControlEpoch, 10)),
		}, now)
	})
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data: map[string]any{"control": controlGrantView{
			SessionID:     grant.SessionID,
			ConnectionID:  grant.ConnectionID,
			ControlEpoch:  grant.ControlEpoch,
			ExpiresAt:     grant.ExpiresAt,
			PreviousEpoch: grant.PreviousEpoch,
			Note:          "接管只阻止之后的输入；已经转发到节点的字节无法撤回",
		}},
	}, false)
}

// handleReleaseControl gives the write authority up and leaves the session
// read-only.
func (s *Server) handleReleaseControl(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	bridge, ok := s.terminalBridge(w, r)
	if !ok {
		return
	}
	sessionID := r.PathValue("id")
	connID := strings.TrimSpace(r.URL.Query().Get("connection_id"))
	if connID == "" {
		var req controlRequest
		if _, apiErr := s.decodeBody(w, r, &req); apiErr != nil {
			writeError(w, r, apiErr)
			return
		}
		connID = strings.TrimSpace(req.ConnectionID)
	}
	attachment, found := bridge.AttachmentByConnection(connID)
	if !found {
		// Already gone: the authority died with the connection.
		s.writeResult(w, r, result{
			status: http.StatusOK,
			data:   map[string]any{"writable": false, "already_released": true},
		}, false)
		return
	}
	if attachment.SessionID() != sessionID || attachment.BrowserSessionID() != sc.session.ID {
		writeError(w, r, newError(http.StatusForbidden, CodeTerminalDenied,
			"该连接不属于当前会话"))
		return
	}
	if err := bridge.ReleaseControl(r.Context(), attachment); err != nil {
		writeError(w, r, terminalError(err))
		return
	}
	now := s.nowMS()
	_ = s.deps.Store.WriteTx(r.Context(), func(ctx context.Context, tx *sql.Tx) error {
		return s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r),
			ActorID:   sc.actorID,
			ObjectID:  sessionID,
			Action:    audit.ActionTerminalControlFree,
			Result:    audit.ResultOK,
			Summary:   "释放终端输入权，回到只读",
		}, now)
	})
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data:   map[string]any{"writable": false, "already_released": false},
	}, false)
}
