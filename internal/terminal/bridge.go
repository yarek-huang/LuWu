package terminal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// Source is the node side of a terminal session. The bridge never reaches a
// node by itself: it forwards only what a Source exposes, and a build with no
// Source wired in refuses every terminal request (see ErrNoSource).
//
// The interface is deliberately the shape the fixed distribution already has
// (attach, write, resize, interrupt, credit) so the simulated implementation
// used for L1 and a later real one are interchangeable.
type Source interface {
	// Sessions lists the terminal sessions the source offers right now.
	Sessions() []SessionInfo
	// Session re-reads one session. Trusted reports whether the node identity
	// and runtime capabilities were confirmed; Isolated reports whether the
	// execution was isolated; Interactive reports whether the program can
	// still take input.
	Session(id string) (SessionInfo, bool)
	// Attach starts the output feed of one session. Screen is the current
	// screen for a fresh redraw, and Incarnation identifies the terminal
	// record so a keep restart shows up as a different identity.
	Attach(ctx context.Context, id string) (Feed, error)
	// Write delivers input bytes that the bridge already authorized.
	Write(id string, data []byte) error
	// Resize changes the terminal size.
	Resize(id string, cols, rows int) error
	// Interrupt asks the program for Ctrl+C. It is a request, not a stop proof.
	Interrupt(id string) error
	// Credit acknowledges consumed output bytes back to the node. A consumer
	// that stops acknowledging stops receiving.
	Credit(id string, n int) error
	// Facts streams observations, one per kind of fact.
	Facts() <-chan FactReport
	// Blocks streams blocking reports. A repeated report of the same occurrence
	// is the source repeating itself; the bridge deduplicates it.
	Blocks() <-chan BlockReport
}

// SessionInfo is what a source exposes about one session.
type SessionInfo struct {
	ID          string
	DisplayName string
	NodeLabel   string
	Cols        int
	Rows        int
	// NodeID is the node the execution runs on and ProcessAddress the terminal
	// address the runtime named. Together with the process facts they are the
	// identity a run binding is checked against: an address on its own is not an
	// identity, because the same address on another node is another execution.
	NodeID         string
	ProcessAddress string
	ProcessCreated *int64
	ProcessPID     *int64
	// Trusted is a confirmed node observation. A client self report is never
	// trusted and therefore never enough to write input.
	Trusted bool
	// Isolated marks an execution that was isolated after a second
	// confirmation: it keeps its history and accepts no further input.
	Isolated bool
	// Interactive reports whether the program in the terminal can take input.
	Interactive bool
	// AutomaticInput is true only when both the runtime handshake and this
	// attach confirmed the automatic reply feature (§6.2). Without it an xterm
	// automatic reply is refused instead of guessed at.
	AutomaticInput bool
}

// Output is one chunk of terminal output.
type Output struct {
	Data []byte
	// Closed ends the feed. Reason is the runtime reason when known.
	Closed bool
	Reason string
}

// Feed is the output feed of one session plus what a fresh attach needs.
type Feed struct {
	Output      <-chan Output
	Screen      []byte
	Incarnation string
	Cols        int
	Rows        int
}

// FactReport is one observation pushed by the source. Source names where the
// observation came from: a program report, a node observation or a human mark.
type FactReport struct {
	SessionID   string
	Kind        string
	Status      string
	Reason      string
	Source      string
	Incarnation string
	Stale       bool
	ObservedAt  int64
}

// BlockReport is one blocking episode reported by the source. Occurrence
// identifies "this time it happened": repeating it does not raise a second
// reminder. Resolved lifts the episode.
type BlockReport struct {
	SessionID  string
	Kind       string
	Occurrence string
	Detail     string
	ObservedAt int64
	Resolved   bool
}

// Options configures a bridge. Zero values fall back to the §6.2 defaults.
type Options struct {
	// Now is the clock; UTC milliseconds are derived from it.
	Now func() time.Time
	// Logger receives sanitized diagnostics. No input and no screen ever goes
	// into it.
	Logger *slog.Logger
	// Writable reports whether the control service itself may write. A build
	// running in read-only recovery mode answers false and every control grant
	// is refused.
	Writable func() bool
	// ControlTTL bounds one control grant. Zero means two minutes.
	ControlTTL time.Duration
	// InitialCredit, QueueHighWater, QueueHardCap, MaxInputBytes tune the flow
	// control bounds. They exist so tests can exercise a small window.
	InitialCredit  int
	QueueHighWater int
	QueueHardCap   int
	MaxInputBytes  int
	MaxInputRate   int
}

// Bridge is the control service side of the terminal stream.
type Bridge struct {
	store *sqlite.Store
	src   Source
	opt   Options

	mu       sync.Mutex
	sessions map[string]*session
	closed   bool
	pumpStop chan struct{}
	pumpDone chan struct{}
}

// NewBridge builds a bridge over a source. A nil source is not an error here:
// the bridge exists but reports every session as unknown, and the HTTP entry
// refuses terminal requests with ErrNoSource instead of inventing one.
func NewBridge(store *sqlite.Store, src Source, opt Options) *Bridge {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Logger == nil {
		opt.Logger = slog.New(slog.DiscardHandler)
	}
	if opt.ControlTTL <= 0 {
		opt.ControlTTL = 2 * time.Minute
	}
	if opt.InitialCredit <= 0 {
		opt.InitialCredit = InitialCreditBytes
	}
	if opt.QueueHighWater <= 0 {
		opt.QueueHighWater = QueueHighWater
	}
	if opt.QueueHardCap <= 0 {
		opt.QueueHardCap = QueueHardCap
	}
	if opt.MaxInputBytes <= 0 {
		opt.MaxInputBytes = MaxInputBytes
	}
	if opt.MaxInputRate <= 0 {
		opt.MaxInputRate = MaxInputRateBytes
	}
	b := &Bridge{
		store:    store,
		src:      src,
		opt:      opt,
		sessions: map[string]*session{},
		pumpStop: make(chan struct{}),
		pumpDone: make(chan struct{}),
	}
	go b.pumpObservations()
	return b
}

// SourceWired reports whether a terminal source is attached to this bridge.
func (b *Bridge) SourceWired() bool { return b != nil && b.src != nil }

// Close stops the observation pump and detaches every connection.
func (b *Bridge) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	sessions := make([]*session, 0, len(b.sessions))
	for _, s := range b.sessions {
		sessions = append(sessions, s)
	}
	b.mu.Unlock()

	close(b.pumpStop)
	<-b.pumpDone
	for _, s := range sessions {
		s.closeAll("bridge_closed")
	}
}

// nowMS is the bridge clock in UTC milliseconds.
func (b *Bridge) nowMS() int64 { return b.opt.Now().UTC().UnixMilli() }

// AttachmentByConnection finds a live attachment by its connection id. The
// control endpoints address a connection, and a connection that just died is
// simply not found: authority never outlives the connection that held it.
func (b *Bridge) AttachmentByConnection(connectionID string) (*Attachment, bool) {
	if !b.SourceWired() || connectionID == "" {
		return nil, false
	}
	b.mu.Lock()
	sessions := make([]*session, 0, len(b.sessions))
	for _, s := range b.sessions {
		sessions = append(sessions, s)
	}
	b.mu.Unlock()
	for _, s := range sessions {
		s.mu.Lock()
		for a := range s.subs {
			if a.id == connectionID {
				s.mu.Unlock()
				return a, true
			}
		}
		s.mu.Unlock()
	}
	return nil, false
}

// SessionView is the API shape of one terminal session: what the source offers,
// the four kinds of facts and the pending blocks.
type SessionView struct {
	SessionID    string                 `json:"session_id"`
	DisplayName  string                 `json:"display_name"`
	NodeLabel    string                 `json:"node_label,omitempty"`
	Trusted      bool                   `json:"node_trusted"`
	Isolated     bool                   `json:"isolated"`
	Interactive  bool                   `json:"interactive"`
	Cols         int                    `json:"cols"`
	Rows         int                    `json:"rows"`
	Facts        FactsView              `json:"facts"`
	Control      ControlView            `json:"control"`
	PendingCount int                    `json:"pending_blocks"`
	Blocks       []sqlite.TerminalBlock `json:"blocks,omitempty"`
	// Binding names the execution this terminal shows. It is absent until the
	// control service has bound the session to a verified launch receipt.
	Binding *BindingView `json:"binding,omitempty"`
}

// ControlView is the current write authority of a session: who holds it, since
// which epoch, until when.
type ControlView struct {
	Writable     bool   `json:"writable"`
	ConnectionID string `json:"connection_id,omitempty"`
	Epoch        uint64 `json:"control_epoch"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
}

// ListSessions registers every session the source offers and returns their
// current view. Registration is idempotent, so listing twice does not create a
// second session.
func (b *Bridge) ListSessions(ctx context.Context) ([]SessionView, error) {
	if !b.SourceWired() {
		return nil, ErrNoSource
	}
	infos := b.src.Sessions()
	out := make([]SessionView, 0, len(infos))
	for _, info := range infos {
		ses, err := b.ensureSession(ctx, info)
		if err != nil {
			return nil, err
		}
		view, err := b.viewOf(ctx, ses)
		if err != nil {
			return nil, err
		}
		out = append(out, view)
	}
	return out, nil
}

// SessionViewOf returns the current view of one session.
func (b *Bridge) SessionViewOf(ctx context.Context, sessionID string) (SessionView, error) {
	if !b.SourceWired() {
		return SessionView{}, ErrNoSource
	}
	info, ok := b.src.Session(sessionID)
	if !ok {
		return SessionView{}, ErrSessionNotFound
	}
	ses, err := b.ensureSession(ctx, info)
	if err != nil {
		return SessionView{}, err
	}
	return b.viewOf(ctx, ses)
}

// SessionFacts returns the current projection of the four kinds of fact plus
// the appended history of one session.
func (b *Bridge) SessionFacts(ctx context.Context, sessionID string) (FactsView, []sqlite.TerminalFactRecord, error) {
	if _, ok := b.sessionInfo(sessionID); !ok {
		return FactsView{}, nil, ErrSessionNotFound
	}
	facts, err := b.factView(ctx, sessionID)
	if err != nil {
		return FactsView{}, nil, err
	}
	history, err := b.store.TerminalFactHistory(ctx, b.store.Read(), sessionID, 200)
	if err != nil {
		return FactsView{}, nil, err
	}
	return facts, history, nil
}

// HasSession reports whether the wired source offers this session. It reads
// nothing from the store, so it is safe inside a write transaction.
func (b *Bridge) HasSession(sessionID string) bool {
	_, ok := b.sessionInfo(sessionID)
	return ok
}

func (b *Bridge) sessionInfo(sessionID string) (SessionInfo, bool) {
	if !b.SourceWired() {
		return SessionInfo{}, false
	}
	return b.src.Session(sessionID)
}

// EnsureSession registers a session the source reports, so a server side
// binding can name it as a terminal record. It is idempotent and opens its own
// write transaction, so it must be called outside one. A session the source
// does not offer is not invented: it stays unknown.
func (b *Bridge) EnsureSession(ctx context.Context, sessionID string) error {
	info, ok := b.sessionInfo(sessionID)
	if !ok {
		return ErrSessionNotFound
	}
	_, err := b.ensureSession(ctx, info)
	return err
}

// viewOf assembles the read model of one session.
func (b *Bridge) viewOf(ctx context.Context, ses *session) (SessionView, error) {
	info, ok := b.sessionInfo(ses.id)
	if !ok {
		return SessionView{}, ErrSessionNotFound
	}
	facts, err := b.factView(ctx, ses.id)
	if err != nil {
		return SessionView{}, err
	}
	blocks, err := b.store.ListTerminalBlocks(ctx, b.store.Read(), ses.id, false)
	if err != nil {
		return SessionView{}, err
	}
	pending := 0
	for _, blk := range blocks {
		if blk.Pending() {
			pending++
		}
	}
	binding, err := b.BindingOf(ctx, ses.id)
	if err != nil {
		return SessionView{}, err
	}
	return SessionView{
		SessionID:    ses.id,
		DisplayName:  info.DisplayName,
		NodeLabel:    info.NodeLabel,
		Trusted:      info.Trusted,
		Isolated:     info.Isolated,
		Interactive:  info.Interactive,
		Cols:         ses.cols,
		Rows:         ses.rows,
		Facts:        facts,
		Control:      ses.controlView(),
		PendingCount: pending,
		Blocks:       blocks,
		Binding:      binding,
	}, nil
}

// factView reads the four kinds out of the store. A kind with no observation is
// reported as unreported rather than filled in with a hopeful default.
func (b *Bridge) factView(ctx context.Context, sessionID string) (FactsView, error) {
	rows, err := b.store.TerminalFacts(ctx, b.store.Read(), sessionID)
	if err != nil {
		return FactsView{}, err
	}
	view := func(kind, fallback string) FactView {
		f, ok := rows[kind]
		if !ok {
			return FactView{Status: fallback, Source: "unreported", Stale: true}
		}
		return FactView{
			Status:      f.Status,
			Reason:      f.Reason,
			Source:      f.Source,
			Incarnation: f.Incarnation,
			ObservedAt:  f.ObservedAt,
			Stale:       f.Stale,
		}
	}
	return FactsView{
		Connection: view(sqlite.FactConnection, StatusConnectionUnreported),
		Process:    view(sqlite.FactProcess, StatusProcessUnknown),
		Agent:      view(sqlite.FactAgent, StatusAgentUnreported),
		Delivery:   view(sqlite.FactDelivery, StatusDeliveryNone),
	}, nil
}

// ---------------------------------------------------------------------------
// Sessions
// ---------------------------------------------------------------------------

// session is one attachable terminal record in the bridge. Its backlog is the
// only place output is buffered, and it is bounded.
type session struct {
	id string

	mu sync.Mutex
	// notify wakes the backlog reader; done ends it.
	notify chan struct{}
	done   chan struct{}
	// feedRunning is true once the single output reader of this session runs.
	feedRunning bool
	// controlSeq is the monotonic counter of control epochs. It never goes
	// back: an old window presenting an old epoch is always refused.
	controlSeq uint64
	// cols, rows are the size the bridge believes the node has.
	cols, rows int
	// streamEpoch is bumped whenever the attachment binding changes (the
	// terminal record is re-created or the source re-registers it). An
	// attachment of an older stream epoch may no longer write.
	streamEpoch uint64
	incarnation string

	// backlog holds output from base onwards. written is the absolute offset
	// one past the newest byte; droppedBefore is the offset before which output
	// was dropped, so a consumer behind it gets a redraw instead of history.
	backlog       []byte
	base          int64
	written       int64
	droppedBefore int64
	// historyDropped stays true once output was dropped for want of room: a
	// redraw that replaces it says so instead of claiming a lossless log.
	historyDropped bool

	subs    map[*Attachment]struct{}
	control *writer

	attached bool
	closed   bool
	// lastErrCode is the most recent refusal, kept for diagnostics.
	lastDeny string
}

// writer is the current single write authority of a session.
type writer struct {
	connID    string
	epoch     uint64
	expiresAt int64
	// pending counts bytes this connection queued but has not forwarded. A
	// takeover drops them: they never reach the node.
	discarded int
}

func (b *Bridge) ensureSession(ctx context.Context, info SessionInfo) (*session, error) {
	b.mu.Lock()
	ses, ok := b.sessions[info.ID]
	if ok {
		b.mu.Unlock()
		return ses, nil
	}
	cols, rows := info.Cols, info.Rows
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	ses = &session{
		id:          info.ID,
		cols:        cols,
		rows:        rows,
		streamEpoch: 1,
		subs:        map[*Attachment]struct{}{},
		notify:      make(chan struct{}, 1),
		done:        make(chan struct{}),
	}
	b.sessions[info.ID] = ses
	b.mu.Unlock()

	if err := b.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return b.store.RegisterTerminalSession(ctx, tx, sqlite.TerminalSession{
			ID:           info.ID,
			DisplayName:  info.DisplayName,
			NodeLabel:    info.NodeLabel,
			RegisteredAt: b.nowMS(),
		})
	}); err != nil {
		b.mu.Lock()
		delete(b.sessions, info.ID)
		b.mu.Unlock()
		return nil, err
	}
	return ses, nil
}

func (b *Bridge) lookupSession(sessionID string) (*session, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ses, ok := b.sessions[sessionID]
	return ses, ok
}

// controlView reports who may write right now.
func (s *session) controlView() ControlView {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.control == nil {
		return ControlView{Writable: false}
	}
	return ControlView{
		Writable:     true,
		ConnectionID: s.control.connID,
		Epoch:        s.control.epoch,
		ExpiresAt:    s.control.expiresAt,
	}
}

// closeAll ends every attachment of a session.
func (s *session) closeAll(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		close(s.done)
	}
	s.closed = true
	for a := range s.subs {
		a.endLocked(reason)
	}
	s.subs = map[*Attachment]struct{}{}
	s.control = nil
}

// ---------------------------------------------------------------------------
// Observation pump
// ---------------------------------------------------------------------------

// pumpObservations applies what the source reports: the four kinds of facts and
// the blocking episodes. It is the only writer of those rows, so the order the
// source reports in is the order they are recorded in.
func (b *Bridge) pumpObservations() {
	defer close(b.pumpDone)
	if !b.SourceWired() {
		<-b.pumpStop
		return
	}
	facts := b.src.Facts()
	blocks := b.src.Blocks()
	for {
		select {
		case <-b.pumpStop:
			return
		case rep, ok := <-facts:
			if !ok {
				facts = nil
				if blocks == nil {
					return
				}
				continue
			}
			b.applyFact(rep)
		case rep, ok := <-blocks:
			if !ok {
				blocks = nil
				if facts == nil {
					return
				}
				continue
			}
			b.applyBlock(rep)
		}
	}
}

// applyFact records one observation and, when the projection changed, tells
// every attachment about the new four kinds.
func (b *Bridge) applyFact(rep FactReport) {
	ctx := context.Background()
	if _, ok := b.sessionInfo(rep.SessionID); !ok {
		return
	}
	ses, ok := b.lookupSession(rep.SessionID)
	if !ok {
		info, found := b.src.Session(rep.SessionID)
		if !found {
			return
		}
		var err error
		if ses, err = b.ensureSession(ctx, info); err != nil {
			b.opt.Logger.Warn("terminal_fact_session_failed", "error", err.Error())
			return
		}
	}
	now := b.nowMS()
	observedAt := rep.ObservedAt
	if observedAt == 0 {
		observedAt = now
	}
	fact := sqlite.TerminalFact{
		SessionID:   rep.SessionID,
		Kind:        rep.Kind,
		Status:      rep.Status,
		Reason:      rep.Reason,
		Source:      rep.Source,
		Incarnation: rep.Incarnation,
		Stale:       rep.Stale,
		ObservedAt:  observedAt,
		Revision:    1,
	}
	ignored := ""
	var err error
	err = b.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		current, rErr := b.store.TerminalFacts(ctx, tx, rep.SessionID)
		if rErr != nil {
			return rErr
		}
		ignored = verdictAgainstCurrent(current[rep.Kind], fact)
		return b.store.AppendTerminalFact(ctx, tx, fact, now, ignored)
	})
	if err != nil {
		b.opt.Logger.Warn("terminal_fact_record_failed", "error", err.Error())
		return
	}
	if ignored != "" {
		// The observation is kept in the history but does not become the
		// current projection. Nothing is broadcast.
		return
	}
	ses.publishFacts(b)
}

// applyBlock records a blocking episode with its dedup key and, only when the
// episode is new, raises a reminder event. A repeated report of the same
// occurrence changes nothing.
func (b *Bridge) applyBlock(rep BlockReport) {
	ctx := context.Background()
	if _, ok := b.sessionInfo(rep.SessionID); !ok {
		return
	}
	if _, ok := b.lookupSession(rep.SessionID); !ok {
		info, found := b.src.Session(rep.SessionID)
		if !found {
			return
		}
		if _, err := b.ensureSession(ctx, info); err != nil {
			b.opt.Logger.Warn("terminal_block_session_failed", "error", err.Error())
			return
		}
	}
	now := b.nowMS()
	observedAt := rep.ObservedAt
	if observedAt == 0 {
		observedAt = now
	}
	var created bool
	var block sqlite.TerminalBlock
	err := b.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if rep.Resolved {
			// A resolution only ever lifts an episode that was recorded: an
			// unknown occurrence does not get a row invented for it.
			existing, err := b.store.TerminalBlockByOccurrence(ctx, tx, rep.SessionID, rep.Kind, rep.Occurrence)
			if err != nil {
				if errors.Is(err, sqlite.ErrNotFound) {
					return nil
				}
				return err
			}
			block = *existing
			if _, err := b.store.ResolveTerminalBlock(ctx, tx, block.ID, "", now); err != nil {
				return err
			}
			return nil
		}
		var err error
		block, created, err = b.store.OpenTerminalBlock(ctx, tx, sqlite.TerminalBlock{
			ID:         "blk-" + uuid.NewString(),
			SessionID:  rep.SessionID,
			Kind:       rep.Kind,
			Occurrence: rep.Occurrence,
			Detail:     rep.Detail,
			OpenedAt:   observedAt,
		})
		if err != nil {
			return err
		}
		if !created {
			return nil
		}
		_, err = b.store.AppendBusinessEvent(ctx, tx, "terminal.blocked", block.ID, map[string]any{
			"session_id":    block.SessionID,
			"block_id":      block.ID,
			"kind":          block.Kind,
			"occurrence":    block.Occurrence,
			"occurrence_no": block.OccurrenceNo,
			"detail":        block.Detail,
			// A recurrence is a new occurrence, and it reminds again.
			"recurrence": block.OccurrenceNo > 1,
			"read_lifts": false,
		}, now)
		return err
	})
	if err != nil {
		b.opt.Logger.Warn("terminal_block_record_failed", "error", err.Error())
		return
	}
	if created && !rep.Resolved {
		_ = b.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			err := b.store.AppendAudit(ctx, tx, audit.Event{
				ActorID:  "system",
				ObjectID: block.ID,
				Action:   audit.ActionTerminalBlocked,
				Result:   audit.ResultOK,
				Summary:  audit.Redact("终端阻塞：" + block.Kind + " 第 " + itoa(block.OccurrenceNo) + " 次"),
			}, now)
			return err
		})
	}
}

// publishFacts sends the current four kinds to every attachment.
func (s *session) publishFacts(b *Bridge) {
	facts, err := b.factView(context.Background(), s.id)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for a := range s.subs {
		a.sendNow(ServerMessage{
			Type:      MsgFacts,
			SessionID: s.id,
			Facts:     &facts,
		})
	}
}

// itoa formats a small non-negative counter without pulling in strconv.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// Status vocabularies. A kind with no observation is reported as its own
// "unknown" value rather than as a hopeful default (§6.3).
const (
	StatusConnectionOnline       = "online"
	StatusConnectionReconnecting = "reconnecting"
	StatusConnectionOffline      = "offline"
	StatusConnectionUnreported   = "unreported"

	StatusProcessPreparing     = "preparing"
	StatusProcessLaunchUnknown = "launch_unknown"
	StatusProcessRunning       = "running"
	StatusProcessExited        = "exited"
	StatusProcessStopped       = "stopped"
	StatusProcessUnknown       = "unknown"

	StatusAgentUnreported = "unreported"
	StatusAgentWorking    = "working"
	StatusAgentBlocked    = "blocked"
	StatusAgentTurnDone   = "turn_done"
	StatusAgentIdle       = "idle"
	StatusAgentError      = "error"

	StatusDeliveryNone     = "none"
	StatusDeliveryReview   = "review"
	StatusDeliveryPass     = "pass"
	StatusDeliveryRejected = "rejected"
	StatusDeliveryStale    = "stale"
)

// jsonString encodes a server message for the WebSocket.
func jsonString(msg ServerMessage) ([]byte, error) {
	body, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	return body, nil
}

var errAttachmentClosed = errors.New("terminal: attachment closed")
