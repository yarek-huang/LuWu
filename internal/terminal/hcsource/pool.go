package hcsource

// This file is the node connection pool and the dispatch side of it.
//
// One node, one connection. A node can be observed, attached to and dispatched
// to at the same time, and all three have to be talking about the same node
// process; a second connection would let two of them disagree about what is
// running there. So the pool keeps at most one hc0123 connection per node, hands
// the same one to every caller, and only opens a new one after the old one was
// dropped.
//
// Nothing here decides which entry point a node is reached through. That is the
// operator's binding, and the pool asks the probe it was given to dial it — so a
// node with no pre-authorised entry point is unreachable rather than guessed at.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/hc0123"
)

// errPoolClosed means the pool was closed: every connection it held is closed
// and it opens no more.
var errPoolClosed = errors.New("hcsource: the connection pool is closed")

// Opener is the one way the pool opens a connection: an authorised connection
// reference, the node it is bound to, and the connection that came up. It is the
// shape of nodeprobe.BoundProbe.Dial, which is the only implementation a real
// build wires in.
type Opener interface {
	Dial(ctx context.Context, connectionRef string, node runtime.NodeID) (*hc0123.Client, runtime.CapabilitySnapshot, error)
}

// PoolOptions configures a pool. The zero value binds nothing and opens nothing.
type PoolOptions struct {
	// Refs is the connection reference bound to each node. A node that is not in
	// it is unreachable: the pool does not pick an entry point for a node nobody
	// authorised.
	Refs map[runtime.NodeID]string
	// Open opens a connection through a pre-authorised entry point. Left nil no
	// node can be dialled at all: this package implements no connection of its
	// own, and a test injects an in-memory one.
	Open Opener
	// Dynamic, when set, is consulted for the nodes the static map cannot
	// answer for: a node registered while the service runs is reachable through
	// this pool without a restart, and one that was never registered is still
	// unreachable.
	Dynamic Resolver
}

// Resolver is how a pool learns about nodes that are not in a static map: the
// managed connections an operator registered, which exist only at runtime.
//
// Both methods are asked on every call, never cached: a registration that lands
// after the pool was built is reachable at once, and a forgotten one is not
// reachable at all.
type Resolver interface {
	// Ref returns the connection reference a node is reachable through right
	// now.
	Ref(node runtime.NodeID) (string, bool)
	// Nodes returns every node it binds right now.
	Nodes() []runtime.NodeID
}

// Pool holds at most one live connection per node and reuses it.
//
// It does not judge whether a connection is still alive. A node that stopped
// answering is reported by the caller as unreachable, and the caller then drops
// exactly that connection; the next Dial opens a new one.
type Pool struct {
	opt PoolOptions

	mu     sync.Mutex
	closed bool
	slots  map[runtime.NodeID]*poolSlot
}

// poolSlot is one node's place in the pool. The lock is on the slot, not on the
// pool: a node being dialled must not hold up another node, while two calls for
// the same node still produce one connection between them.
type poolSlot struct {
	mu     sync.Mutex
	client *hc0123.Client
}

var _ Dialer = (*Pool)(nil)

// NewPool builds a pool over the operator's bindings. It dials nothing until
// somebody asks for a node.
func NewPool(opts PoolOptions) *Pool {
	return &Pool{opt: opts, slots: map[runtime.NodeID]*poolSlot{}}
}

// Bound reports whether a node has a pre-authorised entry point. A node without
// one is unreachable, and saying so is not a failed connection: nothing was ever
// authorised there.
//
// A node registered while the service runs has one the moment it is registered:
// the resolver is asked on every call, so a binding made after this pool was
// built counts exactly like one that was in the configuration.
func (p *Pool) Bound(node runtime.NodeID) bool {
	if p == nil {
		return false
	}
	_, ok := p.refFor(node)
	return ok
}

// Nodes returns the bound nodes, ordered by id: the static bindings plus
// whatever the resolver binds right now.
func (p *Pool) Nodes() []runtime.NodeID {
	if p == nil {
		return nil
	}
	seen := map[runtime.NodeID]struct{}{}
	out := make([]runtime.NodeID, 0, len(p.opt.Refs))
	for node, ref := range p.opt.Refs {
		if ref == "" {
			continue
		}
		seen[node] = struct{}{}
		out = append(out, node)
	}
	if p.opt.Dynamic != nil {
		for _, node := range p.opt.Dynamic.Nodes() {
			if _, ok := seen[node]; ok || node == "" {
				continue
			}
			seen[node] = struct{}{}
			out = append(out, node)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// refFor returns the connection reference one node is reachable through: the
// static binding first, then whatever the resolver binds right now. The static
// map wins where both could answer, so a configuration an operator wrote is
// never quietly replaced by a registration.
func (p *Pool) refFor(node runtime.NodeID) (string, bool) {
	if ref, ok := p.opt.Refs[node]; ok && ref != "" {
		return ref, true
	}
	if p.opt.Dynamic != nil {
		if ref, ok := p.opt.Dynamic.Ref(node); ok && ref != "" {
			return ref, true
		}
	}
	return "", false
}

// Dial returns the connection of one node, opening it when there is none.
//
// The connection is shared: every caller of one node gets the same one, so an
// observation, a terminal attach and a dispatch all speak to the same node
// process. A connection that was dropped is opened again; the one that was
// dropped is never reused.
func (p *Pool) Dial(ctx context.Context, node runtime.NodeID) (*hc0123.Client, error) {
	ref, ok := p.refFor(node)
	if !ok {
		return nil, unreachableNode(node, "没有已预授权的入口")
	}
	if p.opt.Open == nil {
		return nil, unreachableNode(node, "这个构建没有注入连接器")
	}
	slot, err := p.slotFor(node)
	if err != nil {
		return nil, err
	}

	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.client != nil {
		return slot.client, nil
	}

	client, _, err := p.opt.Open.Dial(ctx, ref, node)
	if err != nil {
		return nil, err
	}
	// The pool may have been closed while this connection was coming up: nobody
	// will ever be handed it, so it is closed here rather than kept.
	if p.isClosed() {
		_ = client.Close()
		return nil, errPoolClosed
	}
	slot.client = client
	return client, nil
}

// Drop forgets one connection, so the next Dial opens a new one.
//
// It forgets only the connection it was given. A caller that noticed a dead link
// late must not take away the live connection that replaced it, so a client that
// is not the one in the pool changes nothing. The connection itself is not
// closed here: whoever dropped it owns its lifetime.
func (p *Pool) Drop(node runtime.NodeID, client *hc0123.Client) {
	if client == nil {
		return
	}
	p.mu.Lock()
	slot := p.slots[node]
	p.mu.Unlock()
	if slot == nil {
		return
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.client == client {
		slot.client = nil
	}
}

// Close ends every connection the pool holds and refuses any further dial. A
// closed pool opens nothing: an attempt says so instead of quietly reopening.
func (p *Pool) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	slots := make([]*poolSlot, 0, len(p.slots))
	for _, slot := range p.slots {
		slots = append(slots, slot)
	}
	p.mu.Unlock()

	var first error
	for _, slot := range slots {
		slot.mu.Lock()
		client := slot.client
		slot.client = nil
		slot.mu.Unlock()
		if client == nil {
			continue
		}
		if err := client.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// slotFor returns the slot of one node, creating it on first use.
func (p *Pool) slotFor(node runtime.NodeID) (*poolSlot, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, errPoolClosed
	}
	slot, ok := p.slots[node]
	if !ok {
		slot = &poolSlot{}
		p.slots[node] = slot
	}
	return slot, nil
}

func (p *Pool) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

// unreachableNode is the refusal of a node this pool cannot reach. It is
// unreachable rather than a protocol or decode failure: there is no connection,
// so nothing about the node is known.
func unreachableNode(node runtime.NodeID, reason string) error {
	return &runtime.Error{
		Kind:    runtime.ErrUnreachable,
		Message: fmt.Sprintf("node %s: %s", node, reason),
	}
}

// ---------------------------------------------------------------------------
// Dispatch ports
// ---------------------------------------------------------------------------

// Ports is the dispatch side of the pool: it gives one node's runtime interface
// to the dispatcher, backed by the same connection the terminal source uses.
//
// It hands out only the three methods dispatch needs (start once, list including
// finished, node identity), so "dispatch can do more" stays impossible in the
// type system, and a node with no pre-authorised entry point gets nothing at all
// rather than an object whose every call fails.
type Ports struct {
	pool *Pool
}

var _ runtime.DispatchPorts = (*Ports)(nil)

// NewPorts builds the dispatch ports over a pool.
func NewPorts(pool *Pool) *Ports { return &Ports{pool: pool} }

// For returns the runtime interface of one node. A node the operator did not
// bind is not reachable, so the answer is "no" rather than a port that fails.
func (p *Ports) For(node runtime.NodeID) (runtime.DispatchRuntime, bool) {
	if p == nil || p.pool == nil || !p.pool.Bound(node) {
		return nil, false
	}
	return &nodePort{pool: p.pool, node: node}, true
}

// nodePort forwards the three dispatch methods to the pooled connection of one
// node, opening it on demand.
type nodePort struct {
	pool *Pool
	node runtime.NodeID
}

var _ runtime.DispatchRuntime = (*nodePort)(nil)

// StartOnce sends one start to this port's node. A request that names another
// node is refused before anything is dialled: a port bound to one node is not a
// licence to start a program on a second one.
func (r *nodePort) StartOnce(ctx context.Context, req runtime.StartRequest) (runtime.StartReceipt, error) {
	if req.Node != "" && req.Node != r.node {
		return runtime.StartReceipt{}, &runtime.Error{
			Kind:    runtime.ErrInvalidParams,
			Message: fmt.Sprintf("port for node %s can't start on node %s", r.node, req.Node),
		}
	}
	client, err := r.pool.Dial(ctx, r.node)
	if err != nil {
		return runtime.StartReceipt{}, err
	}
	receipt, err := client.StartOnce(ctx, req)
	if err != nil {
		r.pool.dropIfUnreachable(r.node, client, err)
	}
	return receipt, err
}

// ListIncludingFinished reads the node's full list, including finished records.
// A list that did not find anything is not proof that nothing was started.
func (r *nodePort) ListIncludingFinished(ctx context.Context, req runtime.ListRequest) ([]runtime.TerminalRecord, error) {
	if req.Node != "" && req.Node != r.node {
		return nil, &runtime.Error{
			Kind:    runtime.ErrInvalidParams,
			Message: fmt.Sprintf("port for node %s can't list node %s", r.node, req.Node),
		}
	}
	client, err := r.pool.Dial(ctx, r.node)
	if err != nil {
		return nil, err
	}
	records, err := client.ListIncludingFinished(ctx, req)
	if err != nil {
		r.pool.dropIfUnreachable(r.node, client, err)
	}
	return records, err
}

// NodeIdentity observes the node side core and holder process identity. An
// identity the node did not prove comes back incomplete, and the caller has to
// treat it as unknown.
func (r *nodePort) NodeIdentity(ctx context.Context) (runtime.NodeProcessIdentity, error) {
	client, err := r.pool.Dial(ctx, r.node)
	if err != nil {
		return runtime.NodeProcessIdentity{}, err
	}
	id, err := client.NodeIdentity(ctx)
	if err != nil {
		r.pool.dropIfUnreachable(r.node, client, err)
	}
	return id, err
}

// dropIfUnreachable forgets a connection that went away. A refusal, a decode
// failure or a timeout is an answer from the node, not a link that flapped, so
// nothing is forgotten for those.
func (p *Pool) dropIfUnreachable(node runtime.NodeID, client *hc0123.Client, err error) {
	if client == nil || err == nil || !runtime.IsKind(err, runtime.ErrUnreachable) {
		return
	}
	p.Drop(node, client)
}
