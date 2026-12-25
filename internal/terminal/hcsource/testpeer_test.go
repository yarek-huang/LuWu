package hcsource

// These tests never touch a node. The node side of every one of them is a
// scripted peer in memory, reached over net.Pipe: it answers the pinned release's
// wire format and records what the control side actually sent, so "the input
// reached the node" is a fact about bytes on the wire rather than about a call
// returning nil. No ssh, no hc, no node, no socket and no real waiting.
//
// The simulated core of the pinned release (internal/runtime/sim) is used where
// the whole event flow matters; the scripted peer below is used where the point
// is one exact exchange — an identity the node did not prove, or bytes that have
// to arrive at the far end.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/hc0123"
	"github.com/yarek-huang/LuWu/internal/runtime/sim"
	"github.com/yarek-huang/LuWu/internal/terminal"
)

// ---------------------------------------------------------------------------
// The scripted peer
// ---------------------------------------------------------------------------

// peerResize is one resize request the peer received.
type peerResize struct {
	channel    uint32
	cols, rows int
}

// peer is the node side of these tests: a scripted core that speaks the pinned
// wire format and records what arrived.
type peer struct {
	t *testing.T

	mu       sync.Mutex
	records  map[string]map[string]any
	identity map[string]any
	// methods are the RPC methods the control side called, in order.
	methods []string
	// input is what arrived on the attach streams, per channel.
	input map[uint32][]byte
	// resizes and credits are the control frames that arrived.
	resizes []peerResize
	credits []int
	// closes counts the CLOSE frames that arrived.
	closes int
	// channels allocated on this peer, and the writers of each connection.
	nextChannel uint32
	seq         uint64
	conns       []*peerConn
	// attachAutomatic is what an attach answers for automatic_input.
	attachAutomatic bool
	// subscribeFails makes events.subscribe answer an error.
	subscribeFails bool
}

// peerConn is one connection's write side.
type peerConn struct {
	w *hc0123.Writer
}

func newPeer(t *testing.T, records ...map[string]any) *peer {
	t.Helper()
	p := &peer{
		t:               t,
		records:         map[string]map[string]any{},
		input:           map[uint32][]byte{},
		attachAutomatic: true,
	}
	for _, rec := range records {
		addr, _ := rec["address"].(string)
		p.records[addr] = rec
	}
	return p
}

// liveRecord is one live terminal record as the pinned release reports it.
func liveRecord(addr string) map[string]any {
	return map[string]any{
		"address": addr, "state": "live", "pid": 4242,
		"cols": 100, "rows": 40, "created_ms": int64(1700000000000),
		"identity": "term-1", "title": "shell", "screen": "exact",
		"argv": []string{"sh"}, "name": addr, "reported": false,
	}
}

// finishedRecord is the same record after the program ended.
func finishedRecord(addr string) map[string]any {
	rec := liveRecord(addr)
	rec["state"] = "finished"
	rec["reason"] = "exit"
	rec["exit_code"] = 0
	rec["finished_ms"] = int64(1700000001000)
	return rec
}

// completeIdentity is a node process identity the node did prove.
func completeIdentity() map[string]any {
	return map[string]any{
		"core":   map[string]any{"id": "core-1", "name": "box"},
		"pid":    4242,
		"holder": map[string]any{"pid": 4243, "instance": "holder-1", "current": true},
	}
}

// serve answers one connection until it ends.
func (p *peer) serve(conn net.Conn) {
	defer conn.Close()
	pc := &peerConn{w: hc0123.NewWriter(conn)}
	p.mu.Lock()
	p.conns = append(p.conns, pc)
	p.mu.Unlock()

	br := bufio.NewReader(conn)
	framed := false
	for {
		if !framed {
			line, err := br.ReadBytes('\n')
			if err != nil {
				return
			}
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				continue
			}
			req, ok := p.decode(trimmed)
			if !ok {
				return
			}
			result, rpcErr, switchFramed := p.answer(req)
			if err := pc.reply(false, req.ID, result, rpcErr); err != nil {
				return
			}
			if switchFramed {
				framed = true
			}
			continue
		}
		f, err := hc0123.ReadFrame(br)
		if err != nil {
			return
		}
		switch {
		case f.Channel == hc0123.ChannelJSONRPC && f.Kind == hc0123.KindData:
			req, ok := p.decode(bytes.TrimSpace(f.Payload))
			if !ok {
				return
			}
			result, rpcErr, _ := p.answer(req)
			if err := pc.reply(true, req.ID, result, rpcErr); err != nil {
				return
			}
		case f.Kind == hc0123.KindData:
			p.recordInput(f.Channel, f.Payload)
		case f.Kind == hc0123.KindResize:
			cols, rows, derr := hc0123.DecodeResize(f.Payload)
			if derr == nil {
				p.mu.Lock()
				p.resizes = append(p.resizes, peerResize{channel: f.Channel, cols: cols, rows: rows})
				p.mu.Unlock()
			}
		case f.Kind == hc0123.KindCredit:
			n, derr := hc0123.DecodeCredit(f.Payload)
			if derr == nil {
				p.mu.Lock()
				p.credits = append(p.credits, n)
				p.mu.Unlock()
			}
		case f.Kind == hc0123.KindClose:
			p.mu.Lock()
			p.closes++
			p.mu.Unlock()
			_ = pc.w.WriteClose(f.Channel, nil)
		}
	}
}

// rpcRequest is one request the control side sent.
type rpcRequest struct {
	ID     *uint64        `json:"id"`
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

func (p *peer) decode(raw []byte) (rpcRequest, bool) {
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return rpcRequest{}, false
	}
	p.mu.Lock()
	p.methods = append(p.methods, req.Method)
	p.mu.Unlock()
	return req, true
}

// answer is the scripted core: the pinned release's methods, and nothing else.
func (p *peer) answer(req rpcRequest) (result any, rpcErr map[string]any, switchFramed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch req.Method {
	case "hello":
		return map[string]any{
			"generation":                 runtime.PinnedGeneration,
			"version":                    runtime.PinnedVersion,
			"core":                       map[string]any{"id": "core-1", "name": "box"},
			"framed":                     true,
			"methods":                    runtime.RequiredMethods,
			"features":                   []string{"automatic_input", "resize_notifications"},
			"keeps_running_after_logout": true,
		}, nil, true
	case "rpc.discover":
		// The digest of a document this peer did not send is not compared here:
		// the source never reads the schema digest of an unverified document.
		return nil, rpcError("unknown_method", "rpc.discover is not served by this peer"), false
	case "server.status":
		if p.identity != nil {
			return p.identity, nil, false
		}
		return completeIdentity(), nil, false
	case "events.subscribe":
		if p.subscribeFails {
			return nil, rpcError("unavailable", "no subscription"), false
		}
		p.nextChannel++
		ch := p.nextChannel
		terms := make([]map[string]any, 0, len(p.records))
		for _, rec := range p.records {
			terms = append(terms, rec)
		}
		return map[string]any{"seq": p.seq, "terminals": terms, "channel": ch}, nil, false
	case "terminal.list":
		terms := make([]map[string]any, 0, len(p.records))
		for _, rec := range p.records {
			terms = append(terms, rec)
		}
		return map[string]any{"terminals": terms, "hidden_finished": 0, "machines": []any{}}, nil, false
	case "terminal.attach":
		addr, _ := req.Params["terminal"].(string)
		rec, ok := p.records[addr]
		if !ok {
			return nil, rpcError("not_found", "no terminal "+addr), false
		}
		p.nextChannel++
		ch := p.nextChannel
		return map[string]any{
			"channel":              ch,
			"terminal":             rec,
			"resize_notifications": true,
			"automatic_input":      p.attachAutomatic,
		}, nil, true
	case "terminal.interrupt":
		return map[string]any{"outcome": "interrupted", "key": "ctrl-c"}, nil, false
	default:
		return nil, rpcError("unknown_method", "unknown method "+req.Method), false
	}
}

// reply writes one JSON-RPC response in the connection's current mode.
func (pc *peerConn) reply(framed bool, id *uint64, result any, rpcErr map[string]any) error {
	if id == nil {
		return nil
	}
	env := map[string]any{"jsonrpc": "2.0", "id": *id}
	if rpcErr != nil {
		env["error"] = rpcErr
	} else {
		env["result"] = result
	}
	payload, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return pc.w.WriteMessage(framed, payload)
}

func rpcError(kind, message string) map[string]any {
	return map[string]any{
		"code":    -32000,
		"message": message,
		"data":    map[string]any{"kind": kind, "hint": message},
	}
}

func (p *peer) recordInput(channel uint32, payload []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.input[channel] = append(p.input[channel], payload...)
}

// pushData sends output on every channel this peer allocated: the test knows
// which terminal it attached to, so the bytes land on that stream.
func (p *peer) pushData(payload []byte) {
	p.mu.Lock()
	conns := append([]*peerConn(nil), p.conns...)
	channels := make([]uint32, 0, p.nextChannel)
	for ch := uint32(1); ch <= p.nextChannel; ch++ {
		channels = append(channels, ch)
	}
	p.mu.Unlock()
	for _, pc := range conns {
		for _, ch := range channels {
			_ = pc.w.WriteData(ch, payload)
		}
	}
}

// receivedInput is every input byte that arrived, in order.
func (p *peer) receivedInput() []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []byte
	channels := make([]uint32, 0, len(p.input))
	for ch := range p.input {
		channels = append(channels, ch)
	}
	// The order across channels is the order of arrival only within one channel;
	// a test that cares about order writes on one session, which is one channel.
	for _, ch := range channels {
		out = append(out, p.input[ch]...)
	}
	return out
}

func (p *peer) resizeList() []peerResize {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]peerResize(nil), p.resizes...)
}

func (p *peer) creditList() []int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]int(nil), p.credits...)
}

func (p *peer) closeCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closes
}

func (p *peer) methodList() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.methods...)
}

// ---------------------------------------------------------------------------
// The opener the pool dials through
// ---------------------------------------------------------------------------

// fakeOpener is the one step the pool cannot do by itself: dial. It reaches a
// scripted peer or the simulated core over an in-memory pipe and counts what it
// was asked for, so a test can tell "reused" from "dialled again".
type fakeOpener struct {
	t *testing.T

	mu    sync.Mutex
	cores map[runtime.NodeID]*sim.Core
	peers map[runtime.NodeID]*peer
	dials map[runtime.NodeID]int
	refs  []string
	// fail makes the next dial of a node fail, which is how an unreachable node
	// is simulated without a real socket.
	fail map[runtime.NodeID]error
}

func newOpener(t *testing.T) *fakeOpener {
	t.Helper()
	return &fakeOpener{
		t:     t,
		cores: map[runtime.NodeID]*sim.Core{},
		peers: map[runtime.NodeID]*peer{},
		dials: map[runtime.NodeID]int{},
		fail:  map[runtime.NodeID]error{},
	}
}

// core returns the simulated core of a node, creating it on first use.
func (o *fakeOpener) core(node runtime.NodeID) *sim.Core {
	o.mu.Lock()
	defer o.mu.Unlock()
	if c, ok := o.cores[node]; ok {
		return c
	}
	c := sim.NewCore()
	o.cores[node] = c
	return c
}

// usePeer makes a node answer with the scripted peer instead of the core.
func (o *fakeOpener) usePeer(node runtime.NodeID, p *peer) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.peers[node] = p
}

// failDial makes every dial of a node fail.
func (o *fakeOpener) failDial(node runtime.NodeID, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.fail[node] = err
}

// Dial opens one connection to a node.
func (o *fakeOpener) Dial(ctx context.Context, connectionRef string, node runtime.NodeID) (*hc0123.Client, runtime.CapabilitySnapshot, error) {
	o.mu.Lock()
	o.dials[node]++
	o.refs = append(o.refs, connectionRef)
	fail := o.fail[node]
	p := o.peers[node]
	o.mu.Unlock()
	if fail != nil {
		return nil, runtime.CapabilitySnapshot{Node: node}, fail
	}
	clientSide, peerSide := net.Pipe()
	if p != nil {
		go p.serve(peerSide)
	} else {
		go o.core(node).Serve(peerSide)
	}
	client, snap, err := hc0123.Dial(ctx, node, clientSide)
	if err != nil {
		_ = clientSide.Close()
		_ = peerSide.Close()
		return nil, snap, err
	}
	return client, snap, nil
}

func (o *fakeOpener) dialCount(node runtime.NodeID) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.dials[node]
}

func (o *fakeOpener) refList() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.refs...)
}

// ---------------------------------------------------------------------------
// The source under test
// ---------------------------------------------------------------------------

// newNode builds a source over a pool, the way a real build wires them: one
// bound reference per node, one connection per node, shared by everything.
func newNode(t *testing.T, o *fakeOpener, nodes ...runtime.NodeID) (*Source, *Pool) {
	t.Helper()
	refs := map[runtime.NodeID]string{}
	for _, node := range nodes {
		refs[node] = "ref:" + string(node)
	}
	pool := NewPool(PoolOptions{Refs: refs, Open: o})
	src := New(pool, Options{Nodes: nodes, CallTimeout: 5 * time.Second, IdentityTimeout: 5 * time.Second})
	t.Cleanup(func() {
		_ = src.Close()
		_ = pool.Close()
	})
	return src, pool
}

// startTerminal asks the node for one terminal through the pooled connection,
// which is how a record exists to be listed at all.
func startTerminal(t *testing.T, pool *Pool, node runtime.NodeID, argv ...string) runtime.TerminalAddress {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := pool.Dial(ctx, node)
	if err != nil {
		t.Fatalf("dial %s: %v", node, err)
	}
	receipt, err := client.StartOnce(ctx, runtime.StartRequest{
		Node: node, Argv: argv, Cwd: "/work", NoParent: true,
	})
	if err != nil {
		t.Fatalf("start on %s: %v", node, err)
	}
	return receipt.Address
}

// awaitFact waits for one fact of a kind and status on a session, and returns
// what it said. Facts that are not the one awaited are dropped: the source
// reports every change of every session, and a test looks for one of them.
func awaitFact(t *testing.T, src *Source, session, kind, status string) terminal.FactReport {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case rep := <-src.Facts():
			if rep.SessionID == session && rep.Kind == kind && rep.Status == status {
				return rep
			}
		case <-deadline:
			t.Fatalf("no %s=%s fact for %s", kind, status, session)
		}
	}
}

// drainFacts empties the fact channel, so a later assertion sees only what came
// after it. It is what keeps "a repeated observation is not a new observation"
// checkable.
func drainFacts(src *Source) {
	for {
		select {
		case <-src.Facts():
		default:
			return
		}
	}
}
