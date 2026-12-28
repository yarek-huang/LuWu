// Package hcsource is the node side of the browser terminal stream over the
// pinned hc v0.1.23 protocol: one connection per node, one event subscription
// per node and one attach per terminal record.
//
// It reports only what the node said. A field with no observation behind it
// carries the unknown value rather than a hopeful default: an unproven node
// identity is not trusted, a finished record is not interactive, a fact that
// was never reported is unreported. Nothing here fabricates a fact or a
// blocking episode, and nothing here retries a start or re-sends input.
//
// A build with no source wired in refuses every terminal request
// (terminal.ErrNoSource) instead of falling back to this package.
package hcsource

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/hc0123"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
	"github.com/yarek-huang/LuWu/internal/terminal"
)

// Dialer hands out the connection of one node. The pool behind it reuses a live
// connection and dials again on demand, so a source never opens a second
// connection to a node it is already connected to.
type Dialer interface {
	// Dial returns the connection of one node, opening it when there is none.
	Dial(ctx context.Context, node runtime.NodeID) (*hc0123.Client, error)
	// Drop forgets a connection that went away, so the next Dial opens a new one.
	// It only forgets the connection it was given.
	Drop(node runtime.NodeID, client *hc0123.Client)
}

// Defaults of one source.
const (
	// defaultCallTimeout bounds one call to a node (subscribe, list, attach,
	// interrupt). A node that stopped answering must not hang the control
	// service.
	defaultCallTimeout = 10 * time.Second
	// defaultIdentityTimeout bounds the one server.status an observation reads.
	defaultIdentityTimeout = 5 * time.Second
	// defaultOutputBuffer is how many chunks of output are held between the
	// node and the bridge. A full buffer is backpressure, not a dropped byte.
	defaultOutputBuffer = 64
	// defaultScreenCap bounds the screen retained for a fresh redraw.
	defaultScreenCap = 64 * 1024
	// interruptTimeout is what an interrupt request may take on the node.
	interruptTimeout = 5 * time.Second
	// channelBuffer bounds the facts and blocks queues. A full queue is a
	// stalled consumer: the reports are dropped rather than blocking the event
	// pump, and the four kinds stay whatever was last recorded.
	channelBuffer = 256
)

// Sources of a report. The bridge keeps them apart from a human mark.
const (
	sourceObservation   = "node_observation"
	sourceProgramReport = "program_report"
)

// blockKindUnspecified is the kind of a blocking episode the program reported
// without saying why. It is the program's own "blocked" with no kind, not a
// guessed permission or question prompt.
const blockKindUnspecified = "blocked"

// Options tune a source. The zero value is the pinned default.
type Options struct {
	// Nodes are the nodes this source offers sessions for, in order. A node the
	// source was not given is never dialled.
	Nodes []runtime.NodeID
	// Now is the clock. Zero means time.Now.
	Now func() time.Time
	// Logger receives sanitized diagnostics. No screen and no input ever goes
	// into it.
	Logger *slog.Logger
	// CallTimeout bounds one call to a node. Zero takes the default.
	CallTimeout time.Duration
	// IdentityTimeout bounds the one server.status an observation reads. Zero
	// takes the default.
	IdentityTimeout time.Duration
	// OutputBuffer is how many chunks of output are held for the bridge. Zero
	// takes the default.
	OutputBuffer int
	// ScreenCap bounds the screen retained for a fresh redraw. Zero takes the
	// default.
	ScreenCap int
}

// Source is a terminal.Source over the pinned runtime.
type Source struct {
	dial Dialer
	opt  Options

	mu    sync.Mutex
	nodes map[runtime.NodeID]*nodeState
	// order is the nodes this source offers, in the order they were added: the
	// ones the operator configured first, then the ones appended later. A
	// source built with no nodes is not a source that can never have any.
	order  []runtime.NodeID
	closed bool

	// ctx ends every pump of this source; Close cancels it.
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	facts  chan terminal.FactReport
	blocks chan terminal.BlockReport
}

// nodeLister is a dialer that can also say which nodes it can reach right now.
// A dialer that can (the pool, when managed connections are wired) is asked on
// every listing, so a node registered while the service runs shows up here
// without anything being re-wired.
type nodeLister interface {
	Nodes() []runtime.NodeID
}

var _ terminal.Source = (*Source)(nil)

// New builds a source over a dialer. It dials nothing until a session is
// listed or attached: constructing a source has no side effect on any node.
func New(dial Dialer, opts Options) *Source {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.CallTimeout <= 0 {
		opts.CallTimeout = defaultCallTimeout
	}
	if opts.IdentityTimeout <= 0 {
		opts.IdentityTimeout = defaultIdentityTimeout
	}
	if opts.OutputBuffer <= 0 {
		opts.OutputBuffer = defaultOutputBuffer
	}
	if opts.ScreenCap <= 0 {
		opts.ScreenCap = defaultScreenCap
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Source{
		dial:   dial,
		opt:    opts,
		nodes:  map[runtime.NodeID]*nodeState{},
		ctx:    ctx,
		cancel: cancel,
		facts:  make(chan terminal.FactReport, channelBuffer),
		blocks: make(chan terminal.BlockReport, channelBuffer),
	}
	for _, node := range opts.Nodes {
		s.addNode(node)
	}
	return s
}

// AddNode appends one node to the nodes this source offers sessions for.
//
// It is how a node that was registered while the service runs joins the
// terminal side: a source built with no nodes at all takes one here and lists
// and attaches to it on the next call. Adding a node that is already there
// changes nothing, and the node is not dialled by adding it — the first listing
// or attach does that.
func (s *Source) AddNode(node runtime.NodeID) {
	if node == "" {
		return
	}
	s.addNode(node)
}

// addNode records one node in the order and creates its state, once.
func (s *Source) addNode(node runtime.NodeID) {
	if node == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.order {
		if existing == node {
			return
		}
	}
	s.order = append(s.order, node)
	if _, ok := s.nodes[node]; !ok {
		s.nodes[node] = newNodeState(node, s)
	}
}

// refreshNodes asks the dialer, when it can tell, which nodes exist right now
// and appends the ones this source has not seen. It is what makes a node
// registered behind this source's back show up on the next listing; a dialer
// that cannot tell adds nothing.
func (s *Source) refreshNodes() {
	lister, ok := s.dial.(nodeLister)
	if !ok {
		return
	}
	for _, node := range lister.Nodes() {
		s.addNode(node)
	}
}

// Close ends every subscription and attach stream of this source. It stops
// nothing on the node: closing a stream is not stopping a program.
func (s *Source) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	states := make([]*nodeState, 0, len(s.nodes))
	for _, st := range s.nodes {
		states = append(states, st)
	}
	s.mu.Unlock()

	s.cancel()
	for _, st := range states {
		st.close()
	}
	s.wg.Wait()
	return nil
}

// ---------------------------------------------------------------------------
// Session identifiers
// ---------------------------------------------------------------------------

// sessionSep joins the node and the address in one session id. It is not a
// slash because a session id travels in a URL path segment, and it is not a
// character a node id may carry, so the node is always read before it.
const sessionSep = "@"

// SessionID is the identifier this source reports for one terminal record: the
// node it runs on and the address the runtime named. The same address on
// another node is another execution, so an address on its own is not an
// identity.
func SessionID(node runtime.NodeID, addr runtime.TerminalAddress) string {
	return string(node) + sessionSep + string(addr)
}

// parseSessionID splits a session id back into the node and the address.
func parseSessionID(id string) (runtime.NodeID, runtime.TerminalAddress, bool) {
	i := strings.Index(id, sessionSep)
	if i <= 0 || i >= len(id)-1 {
		return "", "", false
	}
	return runtime.NodeID(id[:i]), runtime.TerminalAddress(id[i+1:]), true
}

// ---------------------------------------------------------------------------
// Node state
// ---------------------------------------------------------------------------

// nodeState is what this source knows about one node: its subscription, the
// records the node reported and what it was last told about each of them.
type nodeState struct {
	node runtime.NodeID
	src  *Source

	// gate serialises the (re)subscribe of this node: one connection, one
	// subscription, no second dial from a concurrent caller.
	gate chan struct{}

	mu sync.Mutex
	// view is the current records of this node. Every access is under mu: the
	// subscription's own view belongs to its reader goroutine, so this one is
	// this source's own copy.
	view    *hc0123.View
	epoch   uint64
	sub     runtime.Subscription
	client  *hc0123.Client
	trusted bool
	// conn is the connection status last reported to the bridge, and known the
	// addresses it was reported for.
	conn  string
	known map[runtime.TerminalAddress]struct{}
	// last is the last process and agent report of each address, so a repeated
	// observation of the same thing is not reported again.
	last map[runtime.TerminalAddress]lastFacts
	// blocks is the open blocking episode of each address.
	blocks map[runtime.TerminalAddress]blockState
	// sessions are the attach streams of each address.
	sessions map[runtime.TerminalAddress]*session
}

// lastFacts is what was last reported for one address.
type lastFacts struct {
	process string
	agent   string
	reason  string
	inc     string
}

// blockState is one open blocking episode.
type blockState struct {
	kind       string
	occurrence string
}

func (st *nodeState) subscribed() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.sub != nil
}

func (st *nodeState) record(addr runtime.TerminalAddress) (runtime.TerminalRecord, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.view == nil {
		return runtime.TerminalRecord{}, false
	}
	return st.view.Terminal(addr)
}

func (st *nodeState) records() []runtime.TerminalRecord {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.view == nil {
		return nil
	}
	return st.view.Terminals()
}

func (st *nodeState) isTrusted() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.trusted
}

// session returns the attach state of one address, creating it on first use.
func (st *nodeState) session(addr runtime.TerminalAddress) *session {
	st.mu.Lock()
	defer st.mu.Unlock()
	if ses, ok := st.sessions[addr]; ok {
		return ses
	}
	ses := &session{
		node: st,
		addr: addr,
		id:   SessionID(st.node, addr),
		gate: make(chan struct{}, 1),
		out:  make(chan terminal.Output, st.src.opt.OutputBuffer),
	}
	st.sessions[addr] = ses
	return ses
}

// close ends the subscription and every attach stream of this node.
func (st *nodeState) close() {
	st.mu.Lock()
	sub := st.sub
	st.sub = nil
	sessions := make([]*session, 0, len(st.sessions))
	for _, ses := range st.sessions {
		sessions = append(sessions, ses)
	}
	st.mu.Unlock()
	if sub != nil {
		_ = sub.Close()
	}
	for _, ses := range sessions {
		ses.close()
	}
}

// state returns the state of one configured node, creating it on first use.
func (s *Source) state(node runtime.NodeID) *nodeState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.nodes[node]; ok {
		return st
	}
	st := newNodeState(node, s)
	s.nodes[node] = st
	return st
}

// newNodeState builds the state of one node. It touches no map: the caller
// decides where the state belongs.
func newNodeState(node runtime.NodeID, src *Source) *nodeState {
	return &nodeState{
		node:     node,
		src:      src,
		gate:     make(chan struct{}, 1),
		known:    map[runtime.TerminalAddress]struct{}{},
		last:     map[runtime.TerminalAddress]lastFacts{},
		blocks:   map[runtime.TerminalAddress]blockState{},
		sessions: map[runtime.TerminalAddress]*session{},
	}
}

// stateIfAny returns the state of one configured node without creating it: a
// node this source was not given is never dialled.
func (s *Source) stateIfAny(node runtime.NodeID) (*nodeState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.nodes[node]
	return st, ok
}

// nodeStates returns the nodes this source offers, in the order they were
// added, after taking in whatever the dialer can say exists right now.
func (s *Source) nodeStates() []*nodeState {
	s.refreshNodes()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*nodeState, 0, len(s.order))
	for _, node := range s.order {
		if st, ok := s.nodes[node]; ok {
			out = append(out, st)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Subscription
// ---------------------------------------------------------------------------

// ensure subscribes this node when it has no live subscription. A live
// subscription is reused: it is the one place the events come from.
func (s *Source) ensure(ctx context.Context, st *nodeState) error {
	if st.subscribed() {
		return nil
	}
	select {
	case st.gate <- struct{}{}:
	case <-ctx.Done():
		return &runtime.Error{Kind: runtime.ErrLuwuTimeout, Message: "subscribe " + string(st.node), Cause: ctx.Err()}
	case <-s.ctx.Done():
		return errors.New("hcsource: the source is closed")
	}
	defer func() { <-st.gate }()
	if st.subscribed() {
		return nil
	}

	callCtx, cancel := context.WithTimeout(ctx, s.opt.CallTimeout)
	defer cancel()

	client, err := s.dial.Dial(callCtx, st.node)
	if err != nil {
		s.reportConnection(st, terminal.StatusConnectionOffline, "unreachable")
		return err
	}
	sub, err := client.SubscribeSnapshot(callCtx, runtime.SubscribeRequest{Node: st.node})
	if err != nil {
		s.drop(st.node, client, err)
		s.reportConnection(st, terminal.StatusConnectionOffline, "subscribe_failed")
		return err
	}

	// The node's own process identity is what makes its sessions trusted. A
	// handshake says what the node offers, never which process is behind it, so
	// an identity that is missing or incomplete leaves every session untrusted.
	idCtx, cancelID := context.WithTimeout(ctx, s.opt.IdentityTimeout)
	id, idErr := client.NodeIdentity(idCtx)
	cancelID()
	if idErr != nil {
		_ = sub.Close()
		s.drop(st.node, client, idErr)
		s.reportConnection(st, terminal.StatusConnectionOffline, "identity_failed")
		return idErr
	}
	trusted := client.Capability().AllowsDispatch() && id.Complete()

	st.mu.Lock()
	st.epoch++
	st.sub = sub
	st.client = client
	st.trusted = trusted
	st.view = hc0123.NewView(st.epoch, sub.Snapshot())
	st.mu.Unlock()

	s.wg.Add(1)
	go s.pump(st, sub)
	s.reportConnection(st, terminal.StatusConnectionOnline, "")
	s.reportAll(st)
	return nil
}

// pump drains one subscription: it keeps the view current and turns what the
// node reported into the four kinds of fact and into blocking reports. It never
// invents an observation: a delivery it cannot read changes nothing.
func (s *Source) pump(st *nodeState, sub runtime.Subscription) {
	defer s.wg.Done()
	for {
		d, err := sub.Next(s.ctx)
		if err != nil {
			s.onSubscriptionEnded(st, sub, err)
			return
		}
		switch d.Kind {
		case runtime.DeliveryEvent:
			s.applyEvent(st, d.Event)
		case runtime.DeliveryMissed:
			// A missed delivery replaces the view: what happened in between is
			// not guessed at, it is re-read.
			if d.Snapshot != nil {
				s.replaceSnapshot(st, *d.Snapshot)
				s.reportAll(st)
			}
		case runtime.DeliveryHeartbeat:
			// A heartbeat says the subscription is still valid, not that any
			// process is running. It only refreshes the connection fact.
			s.reportConnection(st, terminal.StatusConnectionOnline, "")
		}
	}
}

// onSubscriptionEnded records that the node's events stopped. The records this
// source already saw stay as they are: a lost connection says nothing about the
// processes behind it.
func (s *Source) onSubscriptionEnded(st *nodeState, sub runtime.Subscription, cause error) {
	st.mu.Lock()
	var client *hc0123.Client
	if st.sub == sub {
		client = st.client
		st.sub = nil
		st.client = nil
		st.trusted = false
	}
	st.mu.Unlock()
	if client != nil {
		// The subscription ended with the connection it was made on, so the
		// next call dials a new one instead of reusing a dead link.
		s.dial.Drop(st.node, client)
	}
	if s.ctx.Err() != nil {
		return
	}
	s.opt.Logger.Debug("hcsource_subscription_ended", "node", string(st.node), "error", errText(cause))
	s.reportConnection(st, terminal.StatusConnectionOffline, "subscription_ended")
}

// applyEvent applies one event to the view and reports what it changed. A gap
// in the sequence means this source lost events: the records are re-read from
// the node instead of guessing what happened in between.
func (s *Source) applyEvent(st *nodeState, ev runtime.Event) {
	st.mu.Lock()
	view := st.view
	if view == nil {
		st.mu.Unlock()
		return
	}
	if ev.Seq > 0 && view.Seq()+1 < ev.Seq {
		st.mu.Unlock()
		s.resync(st, ev.Seq)
		return
	}
	applied := view.Apply(ev)
	var rec runtime.TerminalRecord
	haveRec := false
	if applied {
		rec, haveRec = view.Terminal(ev.Terminal)
	}
	st.mu.Unlock()
	if !applied {
		return
	}
	if !haveRec {
		// The record is gone. "Gone" is not a verified end: the process fact
		// says unknown, which keeps the execution occupying its slot until
		// someone verifies it.
		if ev.Type == runtime.EventRemoved {
			s.reportRecord(st, runtime.TerminalRecord{Address: ev.Terminal, State: runtime.TerminalLive,
				Reason: reasonRemoved})
		}
		return
	}
	s.reportRecord(st, rec)
}

// reasonRemoved is the reason of a process fact derived from a removed record.
// It is this package's own word, not one of the runtime's reasons.
const reasonRemoved = "removed"

// resync re-reads every record of one node and reports them again. It is what a
// sequence gap and a missed snapshot both end in.
func (s *Source) resync(st *nodeState, seq uint64) {
	ctx, cancel := context.WithTimeout(s.ctx, s.opt.CallTimeout)
	defer cancel()
	client, err := s.dial.Dial(ctx, st.node)
	if err != nil {
		return
	}
	recs, err := client.ListIncludingFinished(ctx, runtime.ListRequest{Node: st.node})
	if err != nil {
		s.drop(st.node, client, err)
		return
	}
	st.mu.Lock()
	st.epoch++
	st.view = hc0123.NewView(st.epoch, runtime.Snapshot{Epoch: st.epoch, Seq: seq, Terminals: recs})
	st.mu.Unlock()
	s.reportAll(st)
}

// replaceSnapshot replaces the view with a snapshot the node sent.
func (s *Source) replaceSnapshot(st *nodeState, snap runtime.Snapshot) {
	st.mu.Lock()
	st.epoch++
	st.view = hc0123.NewView(st.epoch, snap)
	st.mu.Unlock()
}

// replaceRecords replaces the view with a fresh list, keeping the event
// sequence the view has already applied so a later event is still newer.
func (s *Source) replaceRecords(st *nodeState, recs []runtime.TerminalRecord) {
	st.mu.Lock()
	seq := uint64(0)
	if st.view != nil {
		seq = st.view.Seq()
	}
	st.epoch++
	st.view = hc0123.NewView(st.epoch, runtime.Snapshot{Epoch: st.epoch, Seq: seq, Terminals: recs})
	st.mu.Unlock()
}

// reportAll reports every record the view holds, and reports the ones that
// disappeared as unknown rather than as an end.
func (s *Source) reportAll(st *nodeState) {
	recs := st.records()
	present := make(map[runtime.TerminalAddress]struct{}, len(recs))
	for _, rec := range recs {
		present[rec.Address] = struct{}{}
		s.reportRecord(st, rec)
	}
	st.mu.Lock()
	var gone []runtime.TerminalAddress
	for addr := range st.known {
		if _, ok := present[addr]; !ok {
			gone = append(gone, addr)
		}
	}
	st.mu.Unlock()
	for _, addr := range gone {
		s.reportRecord(st, runtime.TerminalRecord{Address: addr, State: runtime.TerminalLive, Reason: reasonRemoved})
	}
}

// ---------------------------------------------------------------------------
// Reports
// ---------------------------------------------------------------------------

// reportRecord reports the process and agent facts of one record, plus the
// blocking episode it is in. It reports a fact only when it changed: a repeated
// observation of the same thing is not a new observation.
func (s *Source) reportRecord(st *nodeState, rec runtime.TerminalRecord) {
	now := s.opt.Now()
	id := SessionID(st.node, rec.Address)
	inc := incarnationOf(rec)

	proc := runtime.ProcessFromRecord(rec, now)
	agent := runtime.AgentFromRecord(rec, now)
	procStatus := processStatus(proc.Status)
	agentValue := agentStatus(agent.Status)
	// A record that was removed carries no observation behind it: it is unknown
	// with this package's own reason, not an end.
	reason := proc.Reason

	st.mu.Lock()
	newSession := false
	if _, ok := st.known[rec.Address]; !ok {
		st.known[rec.Address] = struct{}{}
		newSession = true
	}
	prev := st.last[rec.Address]
	sendProc := newSession || prev.process != procStatus || prev.reason != reason || prev.inc != inc
	sendAgent := newSession || prev.agent != agentValue || prev.reason != reason || prev.inc != inc
	if sendProc || sendAgent {
		st.last[rec.Address] = lastFacts{process: procStatus, agent: agentValue, reason: reason, inc: inc}
	}
	conn := st.conn

	var block *terminal.BlockReport
	if agent.Status == runtime.AgentBlocked {
		kind := agent.Kind
		if kind == "" {
			kind = blockKindUnspecified
		}
		occ := blockOccurrence(rec, inc)
		if cur, ok := st.blocks[rec.Address]; !ok || cur.occurrence != occ || cur.kind != kind {
			st.blocks[rec.Address] = blockState{kind: kind, occurrence: occ}
			block = &terminal.BlockReport{
				SessionID: id, Kind: kind, Occurrence: occ, Detail: agent.Message,
				ObservedAt: agent.ReportedAt.UTC().UnixMilli(),
			}
		}
	} else if cur, ok := st.blocks[rec.Address]; ok {
		// The program is no longer blocked: the episode it was in is lifted.
		delete(st.blocks, rec.Address)
		block = &terminal.BlockReport{
			SessionID: id, Kind: cur.kind, Occurrence: cur.occurrence,
			ObservedAt: now.UTC().UnixMilli(), Resolved: true,
		}
	}
	st.mu.Unlock()

	if newSession && conn != "" {
		s.emitFact(terminal.FactReport{
			SessionID: id, Kind: sqlite.FactConnection, Status: conn,
			Source: sourceObservation, ObservedAt: now.UTC().UnixMilli(),
		})
	}
	if sendProc {
		s.emitFact(terminal.FactReport{
			SessionID: id, Kind: sqlite.FactProcess, Status: procStatus, Reason: reason,
			Source: sourceObservation, Incarnation: inc,
			ObservedAt: proc.ObservedAt.UTC().UnixMilli(),
		})
	}
	if sendAgent {
		s.emitFact(terminal.FactReport{
			SessionID: id, Kind: sqlite.FactAgent, Status: agentValue, Reason: agent.Kind,
			Source: agentSource(agent), Incarnation: inc,
			ObservedAt: agent.ReportedAt.UTC().UnixMilli(),
		})
	}
	if block != nil {
		s.emitBlock(*block)
	}
}

// reportConnection reports the reachability of one node. It reports only a
// change: a repeated heartbeat is not a new observation.
func (s *Source) reportConnection(st *nodeState, status, reason string) {
	st.mu.Lock()
	if st.conn == status {
		st.mu.Unlock()
		return
	}
	st.conn = status
	addrs := make([]runtime.TerminalAddress, 0, len(st.known))
	for addr := range st.known {
		addrs = append(addrs, addr)
	}
	st.mu.Unlock()

	now := s.opt.Now().UTC().UnixMilli()
	for _, addr := range addrs {
		s.emitFact(terminal.FactReport{
			SessionID: SessionID(st.node, addr), Kind: sqlite.FactConnection,
			Status: status, Reason: reason, Source: sourceObservation, ObservedAt: now,
		})
	}
}

// emitFact hands one observation to the bridge. A full queue means the consumer
// stalled: the report is dropped rather than blocking the event pump.
func (s *Source) emitFact(rep terminal.FactReport) {
	select {
	case s.facts <- rep:
	case <-s.ctx.Done():
	default:
	}
}

// emitBlock hands one blocking report to the bridge. Unlike a fact, a blocking
// report is a reminder that must not be dropped, so it waits for room until the
// source is closed.
func (s *Source) emitBlock(rep terminal.BlockReport) {
	select {
	case s.blocks <- rep:
	case <-s.ctx.Done():
	}
}

// Facts is the observation channel.
func (s *Source) Facts() <-chan terminal.FactReport { return s.facts }

// Blocks is the blocking report channel.
func (s *Source) Blocks() <-chan terminal.BlockReport { return s.blocks }

// ---------------------------------------------------------------------------
// terminal.Source: listing
// ---------------------------------------------------------------------------

// Sessions lists every terminal record the configured nodes report right now.
// It reads the node: a record that disappeared is not invented back, and a node
// that does not answer contributes nothing and is reported as offline.
func (s *Source) Sessions() []terminal.SessionInfo {
	out := []terminal.SessionInfo{}
	for _, st := range s.nodeStates() {
		ctx, cancel := context.WithTimeout(s.ctx, s.opt.CallTimeout)
		infos, err := s.sessionsOf(ctx, st)
		cancel()
		if err != nil {
			s.opt.Logger.Debug("hcsource_list_failed", "node", string(st.node), "error", errText(err))
			continue
		}
		out = append(out, infos...)
	}
	return out
}

// sessionsOf lists one node: it subscribes when it has to, reads the full list
// including finished records, and reports what the node said.
func (s *Source) sessionsOf(ctx context.Context, st *nodeState) ([]terminal.SessionInfo, error) {
	if err := s.ensure(ctx, st); err != nil {
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, s.opt.CallTimeout)
	defer cancel()
	client, err := s.dial.Dial(callCtx, st.node)
	if err != nil {
		s.reportConnection(st, terminal.StatusConnectionOffline, "unreachable")
		return nil, err
	}
	recs, err := client.ListIncludingFinished(callCtx, runtime.ListRequest{Node: st.node})
	if err != nil {
		s.drop(st.node, client, err)
		if runtime.IsKind(err, runtime.ErrUnreachable) {
			s.reportConnection(st, terminal.StatusConnectionOffline, "unreachable")
		}
		return nil, err
	}
	s.replaceRecords(st, recs)
	infos := make([]terminal.SessionInfo, 0, len(recs))
	for _, rec := range recs {
		infos = append(infos, s.info(st, rec))
	}
	return infos, nil
}

// Session re-reads one session from what this source already observed. It does
// no I/O on purpose: the bridge asks it on every input frame and inside a write
// transaction, so a call to the node here would hold the store's write lock for
// the length of a round trip. A record this source has not observed is not
// reported: an unknown session is not a session.
func (s *Source) Session(id string) (terminal.SessionInfo, bool) {
	node, addr, ok := parseSessionID(id)
	if !ok {
		return terminal.SessionInfo{}, false
	}
	st, ok := s.stateIfAny(node)
	if !ok {
		return terminal.SessionInfo{}, false
	}
	rec, ok := st.record(addr)
	if !ok {
		return terminal.SessionInfo{}, false
	}
	return s.info(st, rec), true
}

// info projects one record onto what a source exposes about a session.
func (s *Source) info(st *nodeState, rec runtime.TerminalRecord) terminal.SessionInfo {
	addr := rec.Address
	ses := st.session(addr)
	info := terminal.SessionInfo{
		ID:             SessionID(st.node, addr),
		DisplayName:    displayName(rec),
		NodeLabel:      string(st.node),
		Cols:           rec.Cols,
		Rows:           rec.Rows,
		NodeID:         string(st.node),
		ProcessAddress: string(addr),
		ProcessCreated: int64Ptr(rec.CreatedMs),
		ProcessPID:     pidPtr(rec.Pid),
		// Trusted is a confirmed node observation: a compatible capability
		// snapshot and a complete node process identity. Anything less is not a
		// confirmation, so input stays refused.
		Trusted: st.isTrusted(),
		// Isolation is not a node fact. The control service records it on the
		// execution and re-reads it on every frame; this source never claims it.
		Isolated:    false,
		Interactive: interactive(rec),
		// Automatic input needs both the handshake and this attach to confirm
		// it; before an attach exists the answer is no.
		AutomaticInput: ses.automaticInput(),
	}
	return info
}

// displayName is the name a person sees for one record: the name the runtime
// gave it, else its title, else its address. Nothing is invented.
func displayName(rec runtime.TerminalRecord) string {
	switch {
	case rec.Name != "":
		return rec.Name
	case rec.Title != "":
		return rec.Title
	default:
		return string(rec.Address)
	}
}

// interactive reports whether the program in the terminal can take input. A
// finished record cannot, and neither can a record whose program is gone and
// whose terminal is only waiting for a new shell.
func interactive(rec runtime.TerminalRecord) bool {
	if rec.State != runtime.TerminalLive || rec.Pid == nil {
		return false
	}
	switch rec.Reason {
	case runtime.ReasonSpawnPending, runtime.ReasonSignaled, runtime.ReasonHolderLost:
		return false
	}
	return true
}

// incarnationOf names one terminal record. A keep restart replaces the record
// behind the same address, so the creation time and the process are part of it.
func incarnationOf(rec runtime.TerminalRecord) string {
	pid := int64(0)
	if rec.Pid != nil {
		pid = int64(*rec.Pid)
	}
	return fmt.Sprintf("%s@%d#%d", rec.Identity, rec.CreatedMs, pid)
}

// blockOccurrence names one blocking episode. The root status time only changes
// when the program's own state changes, so a repeat of the same block collapses
// onto the same episode while a new one gets its own.
func blockOccurrence(rec runtime.TerminalRecord, inc string) string {
	if rec.StatusMs != nil {
		return fmt.Sprintf("%s#turn=%d@%d", inc, rec.Turn, *rec.StatusMs)
	}
	return fmt.Sprintf("%s#turn=%d", inc, rec.Turn)
}

// processStatus maps the runtime vocabulary onto the bridge's. The two are the
// same words; the mapping keeps them from drifting apart silently.
func processStatus(p runtime.ProcessStatus) string {
	switch p {
	case runtime.ProcessRunning:
		return terminal.StatusProcessRunning
	case runtime.ProcessExited:
		return terminal.StatusProcessExited
	case runtime.ProcessStopped:
		return terminal.StatusProcessStopped
	case runtime.ProcessLaunchUnknown:
		return terminal.StatusProcessLaunchUnknown
	case runtime.ProcessPreparing:
		return terminal.StatusProcessPreparing
	default:
		return terminal.StatusProcessUnknown
	}
}

// agentStatus maps the runtime vocabulary onto the bridge's.
func agentStatus(a runtime.AgentStatus) string {
	switch a {
	case runtime.AgentWorking:
		return terminal.StatusAgentWorking
	case runtime.AgentBlocked:
		return terminal.StatusAgentBlocked
	case runtime.AgentTurnDone:
		return terminal.StatusAgentTurnDone
	case runtime.AgentIdle:
		return terminal.StatusAgentIdle
	case runtime.AgentError:
		return terminal.StatusAgentError
	default:
		return terminal.StatusAgentUnreported
	}
}

// agentSource keeps a program's own report apart from the absence of one.
func agentSource(a runtime.AgentState) string {
	if a.Source == "program_report" {
		return sourceProgramReport
	}
	return sourceObservation
}

func int64Ptr(v int64) *int64 {
	if v == 0 {
		return nil
	}
	out := v
	return &out
}

func pidPtr(p *int) *int64 {
	if p == nil {
		return nil
	}
	out := int64(*p)
	return &out
}

// errText renders an error for a diagnostic line. It never carries a screen,
// input or any other payload of the node.
func errText(err error) string {
	if err == nil {
		return ""
	}
	if k := runtime.KindOf(err); k != "" {
		return string(k)
	}
	return err.Error()
}
