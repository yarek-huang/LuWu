package terminal

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Errors of the control endpoints.
var (
	// ErrControlHeld means another connection currently holds the write
	// authority and the caller did not ask to take it over.
	ErrControlHeld = errors.New("terminal: another connection holds control")
	// ErrControlEpoch means the caller's view of the control epoch is stale.
	ErrControlEpoch = errors.New("terminal: control epoch mismatch")
	// ErrControlRefused means the session may not be written to at all: the
	// service is read-only, the node is untrusted, the execution is isolated or
	// the program is no longer interactive.
	ErrControlRefused = errors.New("terminal: control refused")
	// ErrNotWriter means the caller does not hold the write authority.
	ErrNotWriter = errors.New("terminal: not the writer")
)

// AttachRequest is what the HTTP entry knows when a browser attaches.
type AttachRequest struct {
	// BrowserSessionID is the authenticated browser session.
	BrowserSessionID string
	// ActorID is the actor behind that session.
	ActorID string
	// ConnectionID is assigned by the caller and must be presented on every
	// control frame, so a frame of an older window cannot be mistaken for the
	// current writer.
	ConnectionID string
	// SessionID is the terminal session to attach to.
	SessionID string
	// Alive re-checks the browser session before every input frame. A revoked
	// or idle expired session stops writing immediately, without waiting for
	// the socket to close.
	Alive func() bool
}

// Attachment is one browser connection to a session. It starts read-only: a
// fresh connection never inherits write authority, and the user has to enter
// interactivity explicitly.
type Attachment struct {
	b     *Bridge
	ses   *session
	id    string
	bsec  string
	actor string
	alive func() bool

	streamEpoch uint64

	// out carries encoded server messages. It is drained by the WebSocket
	// writer; nothing else may block on it.
	out chan []byte

	// stateMu guards the life and death of the connection. It is the innermost
	// lock of the attachment: mu and the session lock may be held while taking
	// it, never the other way round.
	stateMu   sync.Mutex
	mu        sync.Mutex
	cursor    int64
	inFlight  int
	credit    int
	queued    int
	closed    bool
	ended     string
	rateStart int64
	rateBytes int
	lastFocus bool
	focusSeen int
	// forwarded counts the bytes that really crossed to the node. It is never
	// the input itself: input is not kept anywhere.
	forwarded int
	wake      chan struct{}
	done      chan struct{}
	pumpDone  chan struct{}
}

// End reasons of an attachment.
const (
	EndDetached       = "detached"
	EndSlowConsumer   = "slow_consumer"
	EndSessionEnded   = "session_ended"
	EndSessionRevoked = "session_revoked"
	EndBridgeClosed   = "bridge_closed"
)

// ID returns the connection id of this attachment.
func (a *Attachment) ID() string { return a.id }

// SessionID returns the terminal session this connection is attached to.
func (a *Attachment) SessionID() string { return a.ses.id }

// BrowserSessionID returns the browser session that opened this connection.
func (a *Attachment) BrowserSessionID() string { return a.bsec }

// StreamEpoch returns the terminal incarnation this attachment is bound to.
func (a *Attachment) StreamEpoch() uint64 { return a.streamEpoch }

// Out is the channel of encoded server messages.
func (a *Attachment) Out() <-chan []byte { return a.out }

// EndReason reports why the attachment ended, empty while it is alive.
func (a *Attachment) EndReason() string {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	return a.ended
}

// Attach binds a browser connection to a session. It refuses nothing but an
// unknown session: a connection that may not write still attaches, it simply
// stays read-only until the user takes control explicitly.
func (b *Bridge) Attach(ctx context.Context, req AttachRequest) (*Attachment, error) {
	if !b.SourceWired() {
		return nil, ErrNoSource
	}
	info, ok := b.src.Session(req.SessionID)
	if !ok {
		return nil, ErrSessionNotFound
	}
	ses, err := b.ensureSession(ctx, info)
	if err != nil {
		return nil, err
	}
	feed, err := b.src.Attach(ctx, req.SessionID)
	if err != nil {
		return nil, err
	}
	cols, rows := feed.Cols, feed.Rows
	if cols <= 0 {
		cols = ses.cols
	}
	if rows <= 0 {
		rows = ses.rows
	}

	// A different incarnation is a different terminal record: the same address
	// after a keep restart is a new shell, not the program that was there
	// before. The stream epoch advances and every older attachment loses its
	// ability to write (§6.3).
	ses.mu.Lock()
	if feed.Incarnation != "" && feed.Incarnation != ses.incarnation {
		ses.incarnation = feed.Incarnation
		if ses.attached {
			// A different terminal record behind the same address: the stream
			// epoch advances and the write authority of the old record is gone.
			ses.streamEpoch++
		}
		ses.attached = true
		ses.control = nil
	}
	ses.cols, ses.rows = cols, rows
	screen := append([]byte(nil), feed.Screen...)
	// The screen is handed to this attachment on its own, at the offset the
	// session has reached: the retained ring is left untouched so a second
	// window attaching does not disturb the first one's offsets.
	screenOffset := ses.written
	droppedBeforeScreen := ses.droppedBefore
	historyDropped := ses.historyDropped
	epoch := ses.streamEpoch
	ses.mu.Unlock()

	connID := req.ConnectionID
	if connID == "" {
		connID = "conn-" + uuid.NewString()
	}
	a := &Attachment{
		b:           b,
		ses:         ses,
		id:          connID,
		bsec:        req.BrowserSessionID,
		actor:       req.ActorID,
		alive:       req.Alive,
		streamEpoch: epoch,
		out:         make(chan []byte, 256),
		cursor:      screenOffset,
		credit:      b.opt.InitialCredit,
		wake:        make(chan struct{}, 1),
		done:        make(chan struct{}),
		pumpDone:    make(chan struct{}),
	}
	if len(screen) > 0 {
		a.inFlight = len(screen)
	}

	ses.mu.Lock()
	if ses.closed {
		ses.mu.Unlock()
		return nil, errors.New("terminal: session is closed")
	}
	ses.subs[a] = struct{}{}
	ses.ensureFeedLocked(b, ctx, feed)
	control := ControlView{}
	if ses.control != nil {
		control = ControlView{
			Writable:     true,
			ConnectionID: ses.control.connID,
			Epoch:        ses.control.epoch,
			ExpiresAt:    ses.control.expiresAt,
		}
	}
	ses.mu.Unlock()

	facts, fErr := b.factView(ctx, ses.id)
	if fErr != nil {
		facts = FactsView{}
	}

	// The first two messages are the attachment contract and the current
	// screen. A fresh attach is always a redraw, so a reconnecting window does
	// not depend on anything it saw before.
	a.sendNow(ServerMessage{
		Type:         MsgAttached,
		SessionID:    ses.id,
		ConnectionID: a.id,
		StreamEpoch:  a.streamEpoch,
		Mode:         ModeObserve,
		Cols:         ses.cols,
		Rows:         ses.rows,
		CreditBytes:  a.credit,
		ControlEpoch: control.Epoch,
		Writable:     control.ConnectionID == a.id,
		Message:      control.ConnectionID,
		Facts:        &facts,
	})
	a.sendNow(ServerMessage{
		Type:         MsgScreen,
		SessionID:    ses.id,
		ConnectionID: a.id,
		StreamEpoch:  a.streamEpoch,
		Offset:       screenOffset,
		Length:       len(screen),
		Data:         screen,
		// The redraw is current; history the bridge dropped before it is not
		// claimed. A reconnected window therefore gets a screen, never a replay
		// of what it missed.
		HistoryMissing: historyDropped || droppedBeforeScreen > ses.written,
		CreditBytes:    a.credit,
	})

	go a.pump()
	return a, nil
}

// sendNow enqueues a message without blocking. An attachment whose queue is
// full is ended instead of letting it stall the session.
func (a *Attachment) sendNow(msg ServerMessage) {
	body, err := jsonString(msg)
	if err != nil {
		return
	}
	a.mu.Lock()
	if a.Closed() {
		a.mu.Unlock()
		return
	}
	full := false
	select {
	case a.out <- body:
		if msg.Type == MsgData || msg.Type == MsgScreen {
			a.queued += len(body)
		}
	default:
		full = true
	}
	a.mu.Unlock()
	if full {
		a.ses.endAttachment(a, EndSlowConsumer)
	}
}

// endAttachment ends one attachment under the session lock, which is the only
// place write authority is revoked.
func (s *session) endAttachment(a *Attachment, reason string) {
	s.mu.Lock()
	a.endLocked(reason)
	delete(s.subs, a)
	s.mu.Unlock()
	s.wakeAll()
}

// endLocked marks the attachment finished and wakes everyone waiting on it.
// The caller holds the session lock, because ending a connection is also where
// the write authority it held is revoked.
func (a *Attachment) endLocked(reason string) {
	a.stateMu.Lock()
	if a.closed {
		a.stateMu.Unlock()
		return
	}
	a.closed = true
	a.ended = reason
	close(a.done)
	a.stateMu.Unlock()
	if a.ses != nil {
		if a.ses.control != nil && a.ses.control.connID == a.id {
			// Losing the connection revokes the write authority at once: a
			// reconnected window starts read-only and has to ask again.
			a.ses.control = nil
		}
	}
}

// Detach ends the connection. Un-forwarded input is dropped: nothing is replayed
// when the browser comes back.
func (a *Attachment) Detach(reason string) {
	a.ses.mu.Lock()
	a.endLocked(reason)
	delete(a.ses.subs, a)
	a.ses.mu.Unlock()
	a.ses.wakeAll()
}

// Deny tells the browser why a frame was refused, through the same queue the
// stream uses so only one goroutine ever writes to the socket. The message
// carries the reason and never the frame.
func (a *Attachment) Deny(code, message string) {
	a.sendNow(ServerMessage{
		Type:         MsgError,
		SessionID:    a.ses.id,
		ConnectionID: a.id,
		StreamEpoch:  a.streamEpoch,
		Code:         code,
		Message:      message,
	})
}

// Closed reports whether the connection has ended.
func (a *Attachment) Closed() bool {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	return a.closed
}

// ---------------------------------------------------------------------------
// Output pump: credit, backpressure and the bounded backlog
// ---------------------------------------------------------------------------

// pump moves backlog bytes into the outbound queue while the credit allows.
//
// It never sends more than the node granted: credit starts at InitialCredit and
// only grows when the browser acknowledges bytes it actually wrote into xterm.
// A consumer that stops acknowledging therefore stops receiving, the session
// backlog fills to the hard cap, the oldest bytes are dropped and this
// attachment ends with slow_consumer. Re-attaching gets a fresh screen.
func (a *Attachment) pump() {
	defer close(a.pumpDone)
	for {
		if a.Closed() {
			return
		}
		if !a.sendAvailable() {
			select {
			case <-a.wake:
			case <-a.done:
				return
			}
		}
	}
}

// sendAvailable sends at most one chunk and reports whether it sent something.
func (a *Attachment) sendAvailable() bool {
	a.mu.Lock()
	if a.Closed() {
		a.mu.Unlock()
		return false
	}
	budget := a.credit - a.inFlight
	if budget > a.b.opt.QueueHighWater-a.queued {
		budget = a.b.opt.QueueHighWater - a.queued
	}
	a.mu.Unlock()
	if budget <= 0 {
		return false
	}
	if budget > MaxChunkBytes {
		budget = MaxChunkBytes
	}

	a.ses.mu.Lock()
	if a.ses.closed {
		a.ses.mu.Unlock()
		return false
	}
	if a.cursor < a.ses.droppedBefore {
		// The bytes this connection needed were dropped while it was behind.
		a.endLocked(EndSlowConsumer)
		a.ses.mu.Unlock()
		return false
	}
	available := a.ses.written - a.cursor
	if available <= 0 {
		a.ses.mu.Unlock()
		return false
	}
	if available < int64(budget) {
		budget = int(available)
	}
	start := a.cursor - a.ses.base
	chunk := append([]byte(nil), a.ses.backlog[start:start+int64(budget)]...)
	offset := a.cursor

	a.mu.Lock()
	// The cursor moves under the attachment lock: the session reader compares it
	// with the backlog while holding the session lock.
	a.cursor += int64(len(chunk))
	closed := a.Closed()
	if !closed {
		a.inFlight += len(chunk)
	}
	a.mu.Unlock()
	a.ses.mu.Unlock()
	if closed {
		return false
	}
	a.mu.Lock()
	body, err := jsonString(ServerMessage{
		Type:         MsgData,
		SessionID:    a.ses.id,
		ConnectionID: a.id,
		StreamEpoch:  a.streamEpoch,
		Offset:       offset,
		Length:       len(chunk),
		Data:         chunk,
	})
	if err != nil {
		a.mu.Unlock()
		return false
	}
	a.queued += len(body)
	full := false
	select {
	case a.out <- body:
	default:
		full = true
	}
	a.mu.Unlock()
	if full {
		a.ses.endAttachment(a, EndSlowConsumer)
		return false
	}
	return true
}

// ConsumedForWriter notes that the WebSocket writer handed `n` encoded bytes to
// the socket, freeing the same amount of queue budget.
func (a *Attachment) ConsumedForWriter(n int) {
	a.mu.Lock()
	if a.queued >= n {
		a.queued -= n
	} else {
		a.queued = 0
	}
	a.mu.Unlock()
	a.wakeUp()
}

// Consumed is the browser acknowledging that it wrote `n` output bytes into
// xterm. Only acknowledged bytes return credit to the node: an unread screen
// does not earn more, and a forged over-acknowledgement cannot inflate the
// budget past what was actually sent.
func (a *Attachment) Consumed(n int) error {
	if n <= 0 {
		return deny(DenyUnknownMessage, "consumed 必须为正数")
	}
	if a.Closed() {
		return &DenyError{Reason: a.EndReason(), Message: "连接已结束"}
	}
	a.mu.Lock()
	if n > a.inFlight {
		n = a.inFlight
	}
	a.inFlight -= n
	a.credit += n
	a.mu.Unlock()

	if a.b.SourceWired() {
		if err := a.b.src.Credit(a.ses.id, n); err != nil {
			a.b.opt.Logger.Debug("terminal_credit_failed", "error", err.Error())
		}
	}
	a.wakeUp()
	return nil
}

func (a *Attachment) wakeUp() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// ---------------------------------------------------------------------------
// Per frame input authorization
// ---------------------------------------------------------------------------

// Input authorizes and forwards one input frame. Every check of §6.4 runs on
// every frame: the order below is the order of the contract, and the refusal
// names which check failed.
func (a *Attachment) Input(msg ClientMessage) error {
	return a.authorizeAndForward(msg, "input")
}

// AutomaticInput authorizes an xterm automatic reply (device attributes, cursor
// reports). A read-only window's replies are never forwarded, and a build or
// runtime that did not confirm the feature refuses them outright.
func (a *Attachment) AutomaticInput(msg ClientMessage) error {
	info, ok := a.b.sessionInfo(a.ses.id)
	if !ok {
		return deny(DenySessionEnded, "会话已不存在")
	}
	if !info.AutomaticInput {
		return deny(DenyAutoInputUnsupported, "该终端未确认支持自动答复，自动回复不转发")
	}
	return a.authorizeAndForward(msg, "automatic_input")
}

func (a *Attachment) authorizeAndForward(msg ClientMessage, kind string) error {
	// 1. The browser session is still valid and the actor may act on it.
	if a.alive != nil && !a.alive() {
		return deny(DenySessionEnded, "浏览器会话已失效")
	}
	if msg.SessionID != "" && msg.SessionID != a.ses.id {
		return deny(DenySessionRebound, "输入帧的会话与连接不匹配")
	}
	if msg.ConnectionID != "" && msg.ConnectionID != a.id {
		return deny(DenyNotWriter, "输入帧的 connection_id 不是当前连接")
	}

	if a.Closed() {
		return &DenyError{Reason: a.EndReason(), Message: "连接已结束"}
	}

	// 2. The control service itself may write (it is not in read-only recovery).
	if a.b.opt.Writable != nil && !a.b.opt.Writable() {
		return deny(DenyServiceReadOnly, "控制服务当前只读，不接受输入")
	}

	// 3. The node is trusted, the execution is not isolated and the program can
	//    still take input.
	info, ok := a.b.sessionInfo(a.ses.id)
	if !ok {
		return deny(DenySessionEnded, "会话已不存在")
	}
	if !info.Trusted {
		return deny(DenyNodeUntrusted, "节点身份未经核实")
	}
	if info.Isolated {
		return deny(DenySessionIsolated, "该执行已隔离，禁止继续输入")
	}
	if !info.Interactive {
		return deny(DenyProgramNotRunning, "程序已不可交互")
	}
	// 3.5. A terminal bound to an execution is checked against that execution on
	//      every frame: the identity the receipt named, its isolation, and
	//      whether it was cancelled or stopped since the last frame.
	if err := a.b.boundExecutionDenial(info); err != nil {
		return err
	}

	// 4. Length and rate, before anything is forwarded.
	if len(msg.Data) == 0 {
		return deny(DenyInputTooLarge, "空的输入帧不转发")
	}
	if len(msg.Data) > a.b.opt.MaxInputBytes {
		return deny(DenyInputTooLarge, "单次输入超过长度上限")
	}
	if !a.takeRate(len(msg.Data)) {
		return deny(DenyInputRateLimited, "输入速率超过上限")
	}

	// 5. The control epoch. This is the serial queue of §6.4: the epoch check
	//    and the forward happen under the same lock that a takeover takes.
	ses := a.ses
	ses.mu.Lock()
	if ses.closed {
		ses.mu.Unlock()
		return deny(DenySessionEnded, "会话已结束")
	}
	if ses.streamEpoch != a.streamEpoch {
		// The terminal record this attachment was bound to has been replaced.
		ses.mu.Unlock()
		return deny(DenySessionRebound, "会话已绑定到新的终端记录，请重新附加")
	}
	now := a.b.nowMS()
	if ses.control == nil {
		ses.mu.Unlock()
		return deny(DenyNotWriter, "本连接不持有输入权")
	}
	if msg.ControlEpoch != ses.control.epoch {
		// The frame presents an epoch that is no longer current: the authority
		// moved on, whatever this connection used to hold.
		ses.mu.Unlock()
		return deny(DenyEpochRevoked, "输入权已转移到新的 epoch")
	}
	if ses.control.connID != a.id {
		ses.mu.Unlock()
		return deny(DenyNotWriter, "本连接不持有输入权")
	}
	if now >= ses.control.expiresAt {
		ses.control = nil
		ses.mu.Unlock()
		a.b.broadcastControl(ses)
		return deny(DenyControlExpired, "输入权已过期，请重新接管")
	}
	// The forward happens under the same lock a takeover takes, so a frame
	// either precedes the revocation or is refused by it. Bytes already handed
	// to the node cannot be recalled; that boundary is reported, not hidden.
	err := a.b.src.Write(ses.id, append([]byte(nil), msg.Data...))
	ses.mu.Unlock()
	if err != nil {
		return deny(DenySessionEnded, "节点拒绝了输入")
	}
	a.mu.Lock()
	a.forwarded += len(msg.Data)
	a.mu.Unlock()
	_ = kind
	return nil
}

// takeRate is a simple sliding window bound on input bytes.
func (a *Attachment) takeRate(n int) bool {
	now := a.b.nowMS()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.rateStart == 0 || now-a.rateStart >= 1000 {
		a.rateStart = now
		a.rateBytes = 0
	}
	if a.rateBytes+n > a.b.opt.MaxInputRate {
		return false
	}
	a.rateBytes += n
	return true
}

// Resize authorizes a size change. Only the current writer may change the node
// size; an observing window can only receive it.
func (a *Attachment) Resize(msg ClientMessage) error {
	if err := a.authorizeControl(msg); err != nil {
		return err
	}
	if msg.Cols < MinScreenCols || msg.Cols > MaxScreenCols ||
		msg.Rows < MinScreenRows || msg.Rows > MaxScreenRows {
		return deny(DenyResizeOutOfRange, "终端尺寸超出允许范围")
	}
	ses := a.ses
	ses.mu.Lock()
	ses.cols, ses.rows = msg.Cols, msg.Rows
	ses.mu.Unlock()
	if err := a.b.src.Resize(ses.id, msg.Cols, msg.Rows); err != nil {
		return deny(DenySessionEnded, "节点拒绝了尺寸变更")
	}
	return nil
}

// Focus authorizes a focus report. A frame of an older epoch cannot take the
// size or the focus of a window that holds control now.
func (a *Attachment) Focus(msg ClientMessage) error {
	if err := a.authorizeControl(msg); err != nil {
		return err
	}
	a.mu.Lock()
	a.lastFocus = msg.Focused
	a.focusSeen++
	a.mu.Unlock()
	return nil
}

// authorizeControl runs the same admission chain as input without forwarding
// bytes; resize and focus need the epoch but carry no input.
func (a *Attachment) authorizeControl(msg ClientMessage) error {
	if a.alive != nil && !a.alive() {
		return deny(DenySessionEnded, "浏览器会话已失效")
	}
	if msg.ConnectionID != "" && msg.ConnectionID != a.id {
		return deny(DenyNotWriter, "控制帧的 connection_id 不是当前连接")
	}
	if a.b.opt.Writable != nil && !a.b.opt.Writable() {
		return deny(DenyServiceReadOnly, "控制服务当前只读")
	}
	info, ok := a.b.sessionInfo(a.ses.id)
	if !ok {
		return deny(DenySessionEnded, "会话已不存在")
	}
	if !info.Trusted {
		return deny(DenyNodeUntrusted, "节点身份未经核实")
	}
	if info.Isolated {
		return deny(DenySessionIsolated, "该执行已隔离")
	}
	if err := a.b.boundExecutionDenial(info); err != nil {
		return err
	}
	ses := a.ses
	ses.mu.Lock()
	defer ses.mu.Unlock()
	if ses.streamEpoch != a.streamEpoch {
		return deny(DenySessionRebound, "会话已绑定到新的终端记录，请重新附加")
	}
	if ses.control == nil {
		return deny(DenyNotWriter, "本连接不持有输入权")
	}
	if msg.ControlEpoch != ses.control.epoch {
		return deny(DenyEpochRevoked, "输入权已转移到新的 epoch")
	}
	if ses.control.connID != a.id {
		return deny(DenyNotWriter, "本连接不持有输入权")
	}
	if a.b.nowMS() >= ses.control.expiresAt {
		ses.control = nil
		return deny(DenyControlExpired, "输入权已过期，请重新接管")
	}
	return nil
}

// Interrupt asks the program for Ctrl+C through the same authorization chain as
// input. A receipt is not a stop proof: the process fact stays whatever the
// runtime observed.
func (a *Attachment) Interrupt(msg ClientMessage) error {
	if err := a.authorizeControl(msg); err != nil {
		return err
	}
	if err := a.b.src.Interrupt(a.ses.id); err != nil {
		return deny(DenySessionEnded, "节点拒绝了中断请求")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Control epoch
// ---------------------------------------------------------------------------

// ControlGrant is the write authority handed to one connection.
type ControlGrant struct {
	SessionID      string `json:"session_id"`
	ConnectionID   string `json:"connection_id"`
	ControlEpoch   uint64 `json:"control_epoch"`
	ExpiresAt      int64  `json:"expires_at"`
	PreviousEpoch  uint64 `json:"previous_control_epoch,omitempty"`
	ForwardedInput bool   `json:"forwarded_input_before_takeover"`
}

// TakeControl grants the write authority to this connection.
//
// The whole act is one serial step under the session lock (§6.4): the old epoch
// is invalidated first — every frame still presenting it is refused from that
// moment on — then control_changed goes out, and only then is the new epoch
// open. expectedEpoch must be the epoch the caller saw, so a window acting on a
// stale view is refused instead of silently winning.
func (b *Bridge) TakeControl(ctx context.Context, a *Attachment, expectedEpoch uint64, takeover bool) (ControlGrant, error) {
	if !b.SourceWired() {
		return ControlGrant{}, ErrNoSource
	}
	if b.opt.Writable != nil && !b.opt.Writable() {
		return ControlGrant{}, ErrControlRefused
	}
	info, ok := b.sessionInfo(a.ses.id)
	if !ok {
		return ControlGrant{}, ErrSessionNotFound
	}
	if !info.Trusted || info.Isolated || !info.Interactive {
		return ControlGrant{}, ErrControlRefused
	}
	// A bound execution that is isolated, cancelled or stopped hands out no new
	// write authority, whatever the connection already held.
	if err := b.boundExecutionDenial(info); err != nil {
		return ControlGrant{}, ErrControlRefused
	}
	now := b.nowMS()
	ses := a.ses

	ses.mu.Lock()
	if ses.closed {
		ses.mu.Unlock()
		return ControlGrant{}, ErrSessionNotFound
	}
	if ses.streamEpoch != a.streamEpoch {
		ses.mu.Unlock()
		return ControlGrant{}, ErrControlEpoch
	}
	current := uint64(0)
	heldByOther := false
	if ses.control != nil {
		if now >= ses.control.expiresAt {
			// An expired grant is no authority at all.
			ses.control = nil
		} else {
			current = ses.control.epoch
			heldByOther = ses.control.connID != a.id
		}
	}
	if expectedEpoch != current {
		ses.mu.Unlock()
		return ControlGrant{}, ErrControlEpoch
	}
	if heldByOther && !takeover {
		ses.mu.Unlock()
		return ControlGrant{}, ErrControlHeld
	}

	previous := current
	if heldByOther {
		// Revoke first: the old connection's frames are refused from now on.
		ses.control = nil
	}
	if ses.controlSeq == ^uint64(0) {
		ses.controlSeq = 0
	}
	ses.controlSeq++
	epoch := ses.controlSeq
	ses.control = &writer{connID: a.id, epoch: epoch, expiresAt: now + b.opt.ControlTTL.Milliseconds()}
	grant := ControlGrant{
		SessionID:     ses.id,
		ConnectionID:  a.id,
		ControlEpoch:  epoch,
		ExpiresAt:     ses.control.expiresAt,
		PreviousEpoch: previous,
	}
	// control_changed goes out before the new epoch is usable: the message is
	// queued now, while the lock is held, so no input can be forwarded in
	// between.
	b.broadcastControlLocked(ses)
	ses.mu.Unlock()
	return grant, nil
}

// ReleaseControl gives the write authority up. The session returns to read-only
// and every window is told.
func (b *Bridge) ReleaseControl(ctx context.Context, a *Attachment) error {
	if !b.SourceWired() {
		return ErrNoSource
	}
	ses := a.ses
	ses.mu.Lock()
	if ses.control == nil || ses.control.connID != a.id {
		ses.mu.Unlock()
		return ErrNotWriter
	}
	ses.control = nil
	b.broadcastControlLocked(ses)
	ses.mu.Unlock()
	return nil
}

// broadcastControl tells every attachment who may write now.
func (b *Bridge) broadcastControl(ses *session) {
	ses.mu.Lock()
	defer ses.mu.Unlock()
	b.broadcastControlLocked(ses)
}

func (b *Bridge) broadcastControlLocked(ses *session) {
	msg := ServerMessage{
		Type:        MsgControlChanged,
		SessionID:   ses.id,
		StreamEpoch: ses.streamEpoch,
		Writable:    ses.control != nil,
	}
	if ses.control != nil {
		msg.ControlEpoch = ses.control.epoch
		msg.ControlExpiresAt = ses.control.expiresAt
		// Each attachment compares this with its own id to learn whether the
		// authority is its own.
		msg.Message = ses.control.connID
	}
	for a := range ses.subs {
		msg.ConnectionID = a.id
		msg.Writable = ses.control != nil && ses.control.connID == a.id
		a.sendNow(msg)
	}
}

// ---------------------------------------------------------------------------
// Session output pump
// ---------------------------------------------------------------------------

// ensureFeedLocked starts the single output reader of a session. The caller
// holds ses.mu.
func (s *session) ensureFeedLocked(b *Bridge, ctx context.Context, feed Feed) {
	if s.feedRunning {
		return
	}
	s.feedRunning = true
	go s.readFeed(b, feed)
}

// readFeed appends what the source produces to the bounded backlog. It only
// reads while every attachment is close enough: a stopped consumer therefore
// stops the source instead of filling memory, and other sessions are untouched
// because each one has its own reader.
func (s *session) readFeed(b *Bridge, feed Feed) {
	for {
		s.mu.Lock()
		behind := s.written - s.slowestCursorLocked()
		s.mu.Unlock()
		if behind >= int64(b.opt.QueueHighWater) {
			select {
			case <-s.notify:
			case <-s.done:
				return
			}
			continue
		}
		select {
		case out, ok := <-feed.Output:
			if !ok || out.Closed {
				s.markEnded(out.Reason)
				return
			}
			s.appendOutput(out.Data, b)
		case <-s.done:
			return
		}
	}
}

// slowestCursorLocked is the least advanced consumer. With no attachment
// nothing is waiting, so the backlog itself is the only bound.
func (s *session) slowestCursorLocked() int64 {
	if len(s.subs) == 0 {
		return s.written
	}
	slowest := s.written
	for a := range s.subs {
		a.mu.Lock()
		c := a.cursor
		a.mu.Unlock()
		if c < slowest {
			slowest = c
		}
	}
	return slowest
}

// appendOutput appends one chunk and trims the backlog to the hard cap. Bytes
// that do not fit are dropped from the front and their offsets are remembered,
// so a consumer behind them is told instead of being handed a gap silently.
func (s *session) appendOutput(data []byte, b *Bridge) {
	if len(data) == 0 {
		return
	}
	s.mu.Lock()
	s.backlog = append(s.backlog, data...)
	s.written += int64(len(data))
	if over := len(s.backlog) - b.opt.QueueHardCap; over > 0 {
		cut := over + b.opt.QueueHardCap/2
		if cut > len(s.backlog) {
			cut = len(s.backlog)
		}
		s.backlog = append(s.backlog[:0], s.backlog[cut:]...)
		s.base += int64(cut)
		s.droppedBefore = s.base
		s.historyDropped = true
	}
	for a := range s.subs {
		a.wakeUp()
	}
	s.mu.Unlock()
	s.wakeAll()
}

// markEnded records that the terminal record ended. Attachments are told; the
// write authority is gone with the process.
func (s *session) markEnded(reason string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.control = nil
	subs := make([]*Attachment, 0, len(s.subs))
	for a := range s.subs {
		subs = append(subs, a)
	}
	s.mu.Unlock()
	for _, a := range subs {
		a.sendNow(ServerMessage{
			Type:      MsgClose,
			SessionID: s.id,
			Reason:    reason,
		})
		a.Detach(EndSessionEnded)
	}
}

// wakeAll signals the backlog reader and every attachment.
func (s *session) wakeAll() {
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

// ErrAttachmentEnded is returned to the HTTP entry when an attachment finished
// while it was still being served.
var ErrAttachmentEnded = errors.New("terminal: attachment ended")

// Ensure time is used even when the file is compiled on its own.
var _ = time.Second
