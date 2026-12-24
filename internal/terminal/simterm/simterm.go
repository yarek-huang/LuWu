// Package simterm is an independent simulated terminal source for the browser
// terminal bridge. It exists for L1 deterministic tests only: it speaks the
// Source interface in memory, echoes what it is given, and records what reached
// it so a test can assert that a refused frame never did.
//
// It never starts a process, never opens a socket and never talks to a node or
// a coding CLI. A build with no source wired in refuses every terminal request
// instead of falling back to this package.
package simterm

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/yarek-huang/LuWu/internal/terminal"
)

// DefaultNodeID is the node a simulated terminal stands for when a test does
// not name one. Every simulated terminal carries a node identity: the bridge
// checks a run binding against node and process together, so a source that
// reported an address only could not be bound to an execution at all.
const DefaultNodeID = "node-sim"

// Terminal is one simulated terminal record.
type Terminal struct {
	src *Source
	id  string

	mu          sync.Mutex
	name        string
	nodeLabel   string
	nodeID      string
	procAddress string
	procCreated *int64
	procPid     *int64
	cols, rows  int
	trusted     bool
	isolated    bool
	interactive bool
	autoInput   bool
	incarnation string
	screen      []byte
	// received is every byte the bridge forwarded. It is the evidence that a
	// refused frame did not reach the node.
	received    []byte
	inputs      int
	interrupts  int
	resizes     int
	resizeLog   [][2]int
	credited    int
	closed      bool
	closeReason string

	feed      chan terminal.Output
	outbox    chan []byte
	screenCap int
}

// Source is the simulated runtime side. One Source may hold several terminals,
// which is how "two terminals in parallel" is exercised.
type Source struct {
	mu        sync.Mutex
	order     []string
	terminals map[string]*Terminal
	facts     chan terminal.FactReport
	blocks    chan terminal.BlockReport
}

// New builds an empty simulated source.
func New() *Source {
	return &Source{
		terminals: map[string]*Terminal{},
		facts:     make(chan terminal.FactReport, 256),
		blocks:    make(chan terminal.BlockReport, 256),
	}
}

// Option configures a simulated terminal.
type Option func(*Terminal)

// WithName sets the display name of the session.
func WithName(name string) Option { return func(t *Terminal) { t.name = name } }

// WithNode sets the node label the session belongs to.
func WithNode(label string) Option { return func(t *Terminal) { t.nodeLabel = label } }

// WithIdentity sets the node and the process the simulated terminal stands for.
// A run binding is checked against exactly this identity, so a test that binds
// a terminal to an execution has to say which node and which process it is:
// the same address on another node is another execution and never inherits the
// binding.
func WithIdentity(nodeID, address string, created, pid int64) Option {
	return func(t *Terminal) {
		t.nodeID = nodeID
		t.procAddress = address
		c, p := created, pid
		t.procCreated = &c
		t.procPid = &p
	}
}

// WithNodeID moves the simulated terminal to another node without touching its
// process. It exists to show that an address alone does not identify an
// execution: two nodes may both call a terminal `t1`.
func WithNodeID(nodeID string) Option { return func(t *Terminal) { t.nodeID = nodeID } }

// WithSize sets the initial terminal size.
func WithSize(cols, rows int) Option {
	return func(t *Terminal) { t.cols, t.rows = cols, rows }
}

// WithTrusted marks the node observation as confirmed. It defaults to true:
// the simulated node is the trusted observation in tests unless a test makes it
// untrusted on purpose.
func WithTrusted(v bool) Option { return func(t *Terminal) { t.trusted = v } }

// WithAutomaticInput marks the automatic reply feature as confirmed by both the
// runtime handshake and the attach.
func WithAutomaticInput(v bool) Option { return func(t *Terminal) { t.autoInput = v } }

// WithScreenCap bounds the retained screen of the simulated terminal.
func WithScreenCap(n int) Option { return func(t *Terminal) { t.screenCap = n } }

// Add registers a terminal under a session id.
func (s *Source) Add(id string, opts ...Option) *Terminal {
	t := &Terminal{
		src:         s,
		id:          id,
		name:        id,
		nodeID:      DefaultNodeID,
		procAddress: id,
		cols:        80,
		rows:        24,
		trusted:     true,
		interactive: true,
		incarnation: "inc-1",
		feed:        make(chan terminal.Output, 64),
		outbox:      make(chan []byte, 1024),
		screenCap:   8 * 1024,
	}
	for _, opt := range opts {
		opt(t)
	}
	s.mu.Lock()
	s.terminals[id] = t
	s.order = append(s.order, id)
	s.mu.Unlock()
	go t.emitLoop()
	return t
}

// ID is the session id of the terminal.
func (t *Terminal) ID() string { return t.id }

// emitLoop forwards what the test put into the outbox to the feed. A blocking
// send here is the point: when the bridge stops reading, the simulated node is
// backpressured exactly like a real one.
func (t *Terminal) emitLoop() {
	for {
		t.mu.Lock()
		closed := t.closed
		t.mu.Unlock()
		select {
		case chunk := <-t.outbox:
			t.mu.Lock()
			t.appendScreenLocked(chunk)
			t.mu.Unlock()
			t.feed <- terminal.Output{Data: chunk}
		case <-time.After(2 * time.Millisecond):
			if closed {
				return
			}
		}
	}
}

func (t *Terminal) appendScreenLocked(chunk []byte) {
	t.screen = append(t.screen, chunk...)
	if over := len(t.screen) - t.screenCap; over > 0 {
		t.screen = append(t.screen[:0], t.screen[over:]...)
	}
}

// Emit writes terminal output. When the bridge is not reading, Emit blocks:
// that is the backpressure the flow control section asks for.
func (t *Terminal) Emit(text string) { t.EmitBytes([]byte(text)) }

// EmitBytes writes raw output bytes.
func (t *Terminal) EmitBytes(p []byte) {
	chunk := append([]byte(nil), p...)
	t.outbox <- chunk
}

// EmitAsync writes output without waiting for the feed to accept it. It is used
// where a test wants to fill the buffers without blocking its own goroutine.
func (t *Terminal) EmitAsync(p []byte) {
	chunk := append([]byte(nil), p...)
	go func() { t.outbox <- chunk }()
}

// SetTrusted changes whether the node observation counts as confirmed.
func (t *Terminal) SetTrusted(v bool) {
	t.mu.Lock()
	t.trusted = v
	t.mu.Unlock()
}

// SetIsolated marks the execution isolated: history stays, input is refused.
func (t *Terminal) SetIsolated(v bool) {
	t.mu.Lock()
	t.isolated = v
	t.mu.Unlock()
}

// SetInteractive reports whether the program can still take input.
func (t *Terminal) SetInteractive(v bool) {
	t.mu.Lock()
	t.interactive = v
	t.mu.Unlock()
}

// SetAutomaticInput changes whether automatic replies are allowed.
func (t *Terminal) SetAutomaticInput(v bool) {
	t.mu.Lock()
	t.autoInput = v
	t.mu.Unlock()
}

// NewIncarnation simulates a keep restart: the address stays, the terminal
// record is a new shell. The old program is gone, whatever the screen says.
func (t *Terminal) NewIncarnation(name string) {
	t.mu.Lock()
	t.incarnation = name
	t.mu.Unlock()
}

// SetIdentity moves the simulated terminal to another node or another process,
// the way a source that rebinds an address does. It exists so a test can show
// that a bound execution is not inherited by a record that merely reuses the
// same address: each frame re-reads the identity the session reports.
func (t *Terminal) SetIdentity(nodeID, address string, created, pid int64) {
	t.mu.Lock()
	t.nodeID = nodeID
	t.procAddress = address
	c, p := created, pid
	t.procCreated = &c
	t.procPid = &p
	t.mu.Unlock()
}

// Finish ends the terminal record, the way a finished process does: the feed
// closes with the given reason.
func (t *Terminal) Finish(reason string) {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	t.closeReason = reason
	t.mu.Unlock()
	t.feed <- terminal.Output{Closed: true, Reason: reason}
	close(t.feed)
}

// Report pushes one observation of one kind of fact.
func (t *Terminal) Report(kind, status, reason, source string) {
	t.mu.Lock()
	inc := t.incarnation
	t.mu.Unlock()
	t.src.facts <- terminal.FactReport{
		SessionID:   t.id,
		Kind:        kind,
		Status:      status,
		Reason:      reason,
		Source:      source,
		Incarnation: inc,
		ObservedAt:  time.Now().UTC().UnixMilli(),
	}
}

// ReportStale pushes an observation that is already too old to count.
func (t *Terminal) ReportStale(kind, status, reason, source string) {
	t.mu.Lock()
	inc := t.incarnation
	t.mu.Unlock()
	t.src.facts <- terminal.FactReport{
		SessionID:   t.id,
		Kind:        kind,
		Status:      status,
		Reason:      reason,
		Source:      source,
		Incarnation: inc,
		Stale:       true,
		ObservedAt:  time.Now().UTC().UnixMilli(),
	}
}

// ReportOld pushes an observation with an explicit observation time, which is
// how an out of order event is reproduced.
func (t *Terminal) ReportOld(kind, status, reason, source string, observedAt int64) {
	t.mu.Lock()
	inc := t.incarnation
	t.mu.Unlock()
	t.src.facts <- terminal.FactReport{
		SessionID:   t.id,
		Kind:        kind,
		Status:      status,
		Reason:      reason,
		Source:      source,
		Incarnation: inc,
		ObservedAt:  observedAt,
	}
}

// Block reports one blocking episode. Repeating the same occurrence is the
// source repeating itself.
func (t *Terminal) Block(kind, occurrence, detail string) {
	t.src.blocks <- terminal.BlockReport{
		SessionID:  t.id,
		Kind:       kind,
		Occurrence: occurrence,
		Detail:     detail,
		ObservedAt: time.Now().UTC().UnixMilli(),
	}
}

// ResolveBlock lifts one blocking episode.
func (t *Terminal) ResolveBlock(kind, occurrence string) {
	t.src.blocks <- terminal.BlockReport{
		SessionID:  t.id,
		Kind:       kind,
		Occurrence: occurrence,
		ObservedAt: time.Now().UTC().UnixMilli(),
		Resolved:   true,
	}
}

// Received is every byte the bridge forwarded to this terminal.
func (t *Terminal) Received() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]byte(nil), t.received...)
}

// ReceivedText is Received as a string, for readable assertions.
func (t *Terminal) ReceivedText() string { return string(t.Received()) }

// InputFrames counts the input frames that reached this terminal.
func (t *Terminal) InputFrames() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.inputs
}

// Interrupts counts the interrupt requests that reached this terminal.
func (t *Terminal) Interrupts() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.interrupts
}

// CreditTotal is how many bytes the bridge acknowledged back to the node.
func (t *Terminal) CreditTotal() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.credited
}

// Resizes is the size history the terminal was asked for.
func (t *Terminal) Resizes() [][2]int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([][2]int(nil), t.resizeLog...)
}

// ---------------------------------------------------------------------------
// terminal.Source
// ---------------------------------------------------------------------------

// Sessions lists the simulated terminals.
func (s *Source) Sessions() []terminal.SessionInfo {
	s.mu.Lock()
	order := append([]string(nil), s.order...)
	s.mu.Unlock()
	out := make([]terminal.SessionInfo, 0, len(order))
	for _, id := range order {
		if info, ok := s.Session(id); ok {
			out = append(out, info)
		}
	}
	return out
}

// Session re-reads one simulated terminal.
func (s *Source) Session(id string) (terminal.SessionInfo, bool) {
	s.mu.Lock()
	t, ok := s.terminals[id]
	s.mu.Unlock()
	if !ok {
		return terminal.SessionInfo{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return terminal.SessionInfo{
		ID:             t.id,
		DisplayName:    t.name,
		NodeLabel:      t.nodeLabel,
		NodeID:         t.nodeID,
		ProcessAddress: t.procAddress,
		ProcessCreated: t.procCreated,
		ProcessPID:     t.procPid,
		Cols:           t.cols,
		Rows:           t.rows,
		Trusted:        t.trusted,
		Isolated:       t.isolated,
		Interactive:    t.interactive && !t.closed,
		AutomaticInput: t.autoInput,
	}, true
}

// Attach hands the bridge the shared feed of one simulated terminal plus the
// current screen for a fresh redraw.
func (s *Source) Attach(ctx context.Context, id string) (terminal.Feed, error) {
	s.mu.Lock()
	t, ok := s.terminals[id]
	s.mu.Unlock()
	if !ok {
		return terminal.Feed{}, terminal.ErrSessionNotFound
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return terminal.Feed{
		Output:      t.feed,
		Screen:      append([]byte(nil), t.screen...),
		Incarnation: t.incarnation,
		Cols:        t.cols,
		Rows:        t.rows,
	}, nil
}

// Write records authorized input and echoes it, the way a PTY does. It is never
// called for a frame the bridge refused.
func (s *Source) Write(id string, data []byte) error {
	s.mu.Lock()
	t, ok := s.terminals[id]
	s.mu.Unlock()
	if !ok {
		return terminal.ErrSessionNotFound
	}
	t.mu.Lock()
	t.received = append(t.received, data...)
	t.inputs++
	closed := t.closed
	t.mu.Unlock()
	if closed {
		return terminal.ErrSessionNotFound
	}
	// The echo goes through the outbox so the caller never blocks on the feed
	// while the bridge holds the session lock.
	echo := append([]byte(nil), data...)
	select {
	case t.outbox <- echo:
	default:
	}
	return nil
}

// Resize records a size change.
func (s *Source) Resize(id string, cols, rows int) error {
	s.mu.Lock()
	t, ok := s.terminals[id]
	s.mu.Unlock()
	if !ok {
		return terminal.ErrSessionNotFound
	}
	t.mu.Lock()
	t.cols, t.rows = cols, rows
	t.resizes++
	t.resizeLog = append(t.resizeLog, [2]int{cols, rows})
	t.mu.Unlock()
	return nil
}

// Interrupt records an interrupt request. A receipt is not a stop proof: the
// process fact stays whatever was observed.
func (s *Source) Interrupt(id string) error {
	s.mu.Lock()
	t, ok := s.terminals[id]
	s.mu.Unlock()
	if !ok {
		return terminal.ErrSessionNotFound
	}
	t.mu.Lock()
	t.interrupts++
	t.mu.Unlock()
	select {
	case t.outbox <- []byte("^C\r\n"):
	default:
	}
	return nil
}

// Credit records the bytes the bridge acknowledged as consumed.
func (s *Source) Credit(id string, n int) error {
	s.mu.Lock()
	t, ok := s.terminals[id]
	s.mu.Unlock()
	if !ok {
		return terminal.ErrSessionNotFound
	}
	t.mu.Lock()
	t.credited += n
	t.mu.Unlock()
	return nil
}

// Facts is the observation channel.
func (s *Source) Facts() <-chan terminal.FactReport { return s.facts }

// Blocks is the blocking report channel.
func (s *Source) Blocks() <-chan terminal.BlockReport { return s.blocks }

// Transcript is a readable summary of what reached a terminal, for test
// messages. It never includes anything the bridge refused.
func (t *Terminal) Transcript() string {
	return strings.TrimRight(t.ReceivedText(), "\r\n")
}
