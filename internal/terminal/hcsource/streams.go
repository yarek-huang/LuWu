package hcsource

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/hc0123"
	"github.com/yarek-huang/LuWu/internal/terminal"
)

// session is the attach side of one terminal record.
//
// Output and input are two streams, not one: the feed the bridge reads is a
// read-only attach (AttachObserved), and the write-capable attach
// (AttachControlled) is opened only when the bridge has authorised input and
// actually writes or resizes. Until then this source never asks the node for
// input rights at all.
type session struct {
	node *nodeState
	addr runtime.TerminalAddress
	id   string

	// gate serialises opening a stream for this session.
	gate chan struct{}

	mu        sync.Mutex
	observe   runtime.AttachSession
	control   runtime.AttachSession
	automatic bool
	closed    bool
	// screen is what was shown so far, retained for a fresh redraw.
	screen []byte

	// out carries output to the bridge. It is the only place output is held,
	// and it is bounded: a consumer that stops reading stops the node.
	out chan terminal.Output
}

// automaticInput reports whether the handshake and this attach both confirmed
// the automatic reply feature. Without an attach the answer is no.
func (s *session) automaticInput() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.automatic
}

// appendScreen retains the newest output for a fresh redraw. The bound is the
// screen cap: an old screen is dropped rather than kept forever.
func (s *session) appendScreen(chunk []byte, limit int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.screen = append(s.screen, chunk...)
	if over := len(s.screen) - limit; over > 0 {
		s.screen = append(s.screen[:0], s.screen[over:]...)
	}
}

// screenCopy is the retained screen, for a redraw of a new attachment.
func (s *session) screenCopy() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.screen...)
}

// close ends both streams of this session.
func (s *session) close() {
	s.mu.Lock()
	observe, control := s.observe, s.control
	s.closed = true
	s.mu.Unlock()
	if observe != nil {
		_ = observe.Close()
	}
	if control != nil {
		_ = control.Close()
	}
}

// drop forgets a connection that went away so the next call dials a new one. A
// refusal, a decode failure or a timeout is an answer from the node, not a link
// that flapped, so nothing is forgotten for those.
func (s *Source) drop(node runtime.NodeID, client *hc0123.Client, err error) {
	if client == nil || err == nil {
		return
	}
	if !runtime.IsKind(err, runtime.ErrUnreachable) {
		return
	}
	s.dial.Drop(node, client)
}

// Attach starts the output feed of one session: a read-only attach on the node,
// the screen retained so far for a fresh redraw, and the identity of the
// terminal record this feed belongs to.
func (s *Source) Attach(ctx context.Context, id string) (terminal.Feed, error) {
	node, addr, ok := parseSessionID(id)
	if !ok {
		return terminal.Feed{}, terminal.ErrSessionNotFound
	}
	st, ok := s.stateIfAny(node)
	if !ok {
		return terminal.Feed{}, terminal.ErrSessionNotFound
	}
	if err := s.ensure(ctx, st); err != nil {
		return terminal.Feed{}, err
	}
	rec, ok := st.record(addr)
	if !ok {
		return terminal.Feed{}, terminal.ErrSessionNotFound
	}
	ses := st.session(addr)
	if err := s.startObserve(ctx, st, ses, rec); err != nil {
		return terminal.Feed{}, err
	}
	cols, rows := rec.Cols, rec.Rows
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	return terminal.Feed{
		Output:      ses.out,
		Screen:      ses.screenCopy(),
		Incarnation: incarnationOf(rec),
		Cols:        cols,
		Rows:        rows,
	}, nil
}

// startObserve opens the read-only attach of one session, once. A second
// attachment of the same session reads the same feed: the bridge reads one
// feed per session and hands a redraw to every window.
func (s *Source) startObserve(ctx context.Context, st *nodeState, ses *session, rec runtime.TerminalRecord) error {
	ses.mu.Lock()
	started := ses.observe != nil
	closed := ses.closed
	ses.mu.Unlock()
	if started {
		return nil
	}
	if closed {
		return terminal.ErrSessionNotFound
	}
	select {
	case ses.gate <- struct{}{}:
	case <-ctx.Done():
		return &runtime.Error{Kind: runtime.ErrLuwuTimeout, Message: "attach " + string(rec.Address), Cause: ctx.Err()}
	case <-s.ctx.Done():
		return errors.New("hcsource: the source is closed")
	}
	defer func() { <-ses.gate }()
	ses.mu.Lock()
	started = ses.observe != nil
	ses.mu.Unlock()
	if started {
		return nil
	}

	callCtx, cancel := context.WithTimeout(ctx, s.opt.CallTimeout)
	defer cancel()
	client, err := s.dial.Dial(callCtx, st.node)
	if err != nil {
		s.reportConnection(st, terminal.StatusConnectionOffline, "unreachable")
		return err
	}
	att, err := client.AttachObserved(callCtx, runtime.AttachRequest{
		Terminal: rec.Address, Cols: rec.Cols, Rows: rec.Rows,
	})
	if err != nil {
		s.drop(st.node, client, err)
		return err
	}
	ses.mu.Lock()
	ses.observe = att
	ses.automatic = automaticInputOf(att)
	ses.mu.Unlock()

	s.wg.Add(1)
	go s.readObserved(ses, att)
	return nil
}

// readObserved moves what the node sends into the feed, keeping the retained
// screen. It ends the feed with the runtime's own reason when the node says the
// stream is over; it never invents one.
func (s *Source) readObserved(ses *session, att runtime.AttachSession) {
	defer s.wg.Done()
	buf := make([]byte, 32*1024)
	for {
		n, err := att.Read(buf)
		if n > 0 {
			chunk := append([]byte(nil), buf[:n]...)
			ses.appendScreen(chunk, s.opt.ScreenCap)
			select {
			case ses.out <- terminal.Output{Data: chunk}:
			case <-s.ctx.Done():
				return
			}
		}
		if err != nil {
			reason := ""
			if cr := att.Closed(); cr != nil {
				reason = cr.Reason
			}
			ses.mu.Lock()
			ses.closed = true
			ses.mu.Unlock()
			select {
			case ses.out <- terminal.Output{Closed: true, Reason: reason}:
			case <-s.ctx.Done():
			}
			return
		}
	}
}

// controlled returns the write-capable attach of one session, opening it on
// first use. The bridge has already authorised this input: this source asks the
// node for input rights only when it is about to use them.
func (s *Source) controlled(ctx context.Context, st *nodeState, ses *session, rec runtime.TerminalRecord) (runtime.AttachSession, error) {
	ses.mu.Lock()
	att := ses.control
	ses.mu.Unlock()
	if att != nil {
		return att, nil
	}
	select {
	case ses.gate <- struct{}{}:
	case <-ctx.Done():
		return nil, &runtime.Error{Kind: runtime.ErrLuwuTimeout, Message: "attach " + string(rec.Address), Cause: ctx.Err()}
	case <-s.ctx.Done():
		return nil, errors.New("hcsource: the source is closed")
	}
	defer func() { <-ses.gate }()
	ses.mu.Lock()
	att = ses.control
	ses.mu.Unlock()
	if att != nil {
		return att, nil
	}

	callCtx, cancel := context.WithTimeout(ctx, s.opt.CallTimeout)
	defer cancel()
	client, err := s.dial.Dial(callCtx, st.node)
	if err != nil {
		s.reportConnection(st, terminal.StatusConnectionOffline, "unreachable")
		return nil, err
	}
	att, err = client.AttachControlled(callCtx, runtime.AttachRequest{
		Terminal: rec.Address, Cols: rec.Cols, Rows: rec.Rows,
	})
	if err != nil {
		s.drop(st.node, client, err)
		return nil, err
	}
	ses.mu.Lock()
	ses.control = att
	ses.mu.Unlock()

	// A write-capable attach also carries output. This source shows the
	// observed stream, so this one is drained and acknowledged at once: an
	// unread stream would exhaust the node's credit and stall the terminal.
	s.wg.Add(1)
	go s.drainControlled(att)
	return att, nil
}

// drainControlled reads and immediately acknowledges the output of the
// write-capable attach. It never forwards those bytes: the observed stream is
// the one the bridge shows.
func (s *Source) drainControlled(att runtime.AttachSession) {
	defer s.wg.Done()
	buf := make([]byte, 8*1024)
	for {
		n, err := att.Read(buf)
		if n > 0 {
			if cerr := att.Consume(n); cerr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// automaticInputter is the one extra answer a pinned attach gives beyond the
// runtime interface: whether this path confirmed the automatic reply feature.
type automaticInputter interface {
	AutomaticInput() bool
}

// automaticInputOf reports whether the attach confirmed automatic replies. An
// attach that cannot say so is not trusted to: the answer is no.
func automaticInputOf(att runtime.AttachSession) bool {
	if a, ok := att.(automaticInputter); ok {
		return a.AutomaticInput()
	}
	return false
}

// sessionOf resolves one session id to the node, its attach state and the
// record this source last observed for it.
func (s *Source) sessionOf(id string) (*nodeState, *session, runtime.TerminalRecord, error) {
	node, addr, ok := parseSessionID(id)
	if !ok {
		return nil, nil, runtime.TerminalRecord{}, terminal.ErrSessionNotFound
	}
	st, ok := s.stateIfAny(node)
	if !ok {
		return nil, nil, runtime.TerminalRecord{}, terminal.ErrSessionNotFound
	}
	rec, ok := st.record(addr)
	if !ok {
		return nil, nil, runtime.TerminalRecord{}, terminal.ErrSessionNotFound
	}
	return st, st.session(addr), rec, nil
}

// Write delivers input bytes the bridge already authorised.
func (s *Source) Write(id string, data []byte) error {
	st, ses, rec, err := s.sessionOf(id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(s.ctx, controlTimeout)
	defer cancel()
	att, err := s.controlled(ctx, st, ses, rec)
	if err != nil {
		return err
	}
	return att.WriteInput(data)
}

// Resize changes the size of one terminal. It needs the write-capable attach,
// because a read-only one may not change the node's terminal size.
func (s *Source) Resize(id string, cols, rows int) error {
	st, ses, rec, err := s.sessionOf(id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(s.ctx, controlTimeout)
	defer cancel()
	att, err := s.controlled(ctx, st, ses, rec)
	if err != nil {
		return err
	}
	return att.Resize(cols, rows)
}

// Interrupt asks the program for Ctrl+C. It is a request, not a stop proof: the
// process fact stays whatever was observed.
func (s *Source) Interrupt(id string) error {
	st, _, rec, err := s.sessionOf(id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(s.ctx, s.opt.CallTimeout)
	defer cancel()
	client, err := s.dial.Dial(ctx, st.node)
	if err != nil {
		s.reportConnection(st, terminal.StatusConnectionOffline, "unreachable")
		return err
	}
	if _, err := client.Interrupt(ctx, runtime.TerminalRef{Node: st.node, Address: rec.Address}, interruptTimeout); err != nil {
		s.drop(st.node, client, err)
		return err
	}
	return nil
}

// Credit acknowledges consumed output bytes back to the node. Without an
// observed stream there is nothing to acknowledge, and no credit is invented.
func (s *Source) Credit(id string, n int) error {
	_, ses, _, err := s.sessionOf(id)
	if err != nil {
		return err
	}
	ses.mu.Lock()
	att := ses.observe
	ses.mu.Unlock()
	if att == nil || n <= 0 {
		return nil
	}
	return att.Consume(n)
}

// controlTimeout is the bound of one control call made without a caller
// context. It exists so a node that stopped answering cannot hold a bridge
// frame open forever.
const controlTimeout = 10 * time.Second
