package hcsource

// The pool's contract is small and it is the whole point of the file: one
// connection per node, shared; a drop forgets only what it was given; closing
// ends everything. Every test here is in memory — the node side is the simulated
// core of the pinned release over net.Pipe.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/hc0123"
)

func newPool(t *testing.T, o *fakeOpener, nodes ...runtime.NodeID) *Pool {
	t.Helper()
	refs := map[runtime.NodeID]string{}
	for _, node := range nodes {
		refs[node] = "ref:" + string(node)
	}
	pool := NewPool(PoolOptions{Refs: refs, Open: o})
	t.Cleanup(func() { _ = pool.Close() })
	return pool
}

// TestPoolReusesOneConnectionPerNode: the same node always gets the same
// connection, and an unauthorised node gets none at all.
func TestPoolReusesOneConnectionPerNode(t *testing.T) {
	o := newOpener(t)
	pool := newPool(t, o, "node-a")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	first, err := pool.Dial(ctx, "node-a")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	second, err := pool.Dial(ctx, "node-a")
	if err != nil {
		t.Fatalf("second dial: %v", err)
	}
	if first != second {
		t.Fatal("the same node got two connections: an observation, a terminal and a dispatch would disagree")
	}
	if got := o.dialCount("node-a"); got != 1 {
		t.Fatalf("dials = %d, want 1", got)
	}
	if refs := o.refList(); len(refs) != 1 || refs[0] != "ref:node-a" {
		t.Fatalf("the pool dialled through %v, want the one bound reference", refs)
	}

	// A node nobody authorised is unreachable, and nothing is dialled for it.
	_, err = pool.Dial(ctx, "node-b")
	if !runtime.IsKind(err, runtime.ErrUnreachable) {
		t.Fatalf("dial of an unbound node = %v, want unreachable", err)
	}
	if got := o.dialCount("node-b"); got != 0 {
		t.Fatalf("dials of an unbound node = %d, want 0", got)
	}
	if pool.Bound("node-b") || !pool.Bound("node-a") {
		t.Fatalf("Bound: a = %v, b = %v", pool.Bound("node-a"), pool.Bound("node-b"))
	}
	if nodes := pool.Nodes(); len(nodes) != 1 || nodes[0] != "node-a" {
		t.Fatalf("Nodes() = %v, want [node-a]", nodes)
	}
}

// TestPoolWithoutConnectorIsUnreachable: a pool with no connector opens nothing.
// This package implements no real connection, so this is the state a build with
// no transport is in.
func TestPoolWithoutConnectorIsUnreachable(t *testing.T) {
	pool := NewPool(PoolOptions{Refs: map[runtime.NodeID]string{"node-a": "ref:node-a"}})
	_, err := pool.Dial(context.Background(), "node-a")
	if !runtime.IsKind(err, runtime.ErrUnreachable) {
		t.Fatalf("dial without a connector = %v, want unreachable", err)
	}
}

// TestPoolDropForgetsOnlyTheGivenClient: dropping the connection that died makes
// the next Dial open a new one, while a late drop of a connection that was
// already replaced must not take the live one away.
func TestPoolDropForgetsOnlyTheGivenClient(t *testing.T) {
	o := newOpener(t)
	pool := newPool(t, o, "node-a")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	first, err := pool.Dial(ctx, "node-a")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	pool.Drop("node-a", first)
	second, err := pool.Dial(ctx, "node-a")
	if err != nil {
		t.Fatalf("dial after drop: %v", err)
	}
	if second == first {
		t.Fatal("a dropped connection was handed out again")
	}
	if got := o.dialCount("node-a"); got != 2 {
		t.Fatalf("dials = %d, want 2", got)
	}

	// A late drop of the connection that was already replaced changes nothing.
	pool.Drop("node-a", first)
	third, err := pool.Dial(ctx, "node-a")
	if err != nil {
		t.Fatalf("dial after a stale drop: %v", err)
	}
	if third != second {
		t.Fatal("a stale drop took away the live connection")
	}
	if got := o.dialCount("node-a"); got != 2 {
		t.Fatalf("dials = %d, want 2: a stale drop must not cause a new one", got)
	}

	// Dropping nothing, or a node with no slot, is a no-op.
	pool.Drop("node-a", nil)
	pool.Drop("node-b", second)
	pool.Drop("node-b", (*hc0123.Client)(nil))
	if again, err := pool.Dial(ctx, "node-a"); err != nil || again != second {
		t.Fatalf("dial after a no-op drop = %v, %v", again, err)
	}
}

// TestPoolCloseEndsEveryConnection: closing ends every connection it held and
// refuses to open another. A closed pool does not quietly reconnect.
func TestPoolCloseEndsEveryConnection(t *testing.T) {
	o := newOpener(t)
	pool := newPool(t, o, "node-a", "node-b")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	a, err := pool.Dial(ctx, "node-a")
	if err != nil {
		t.Fatalf("dial node-a: %v", err)
	}
	b, err := pool.Dial(ctx, "node-b")
	if err != nil {
		t.Fatalf("dial node-b: %v", err)
	}
	if err := pool.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := pool.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	// The connections are closed: a call on one of them is unreachable now.
	if _, err := a.ListIncludingFinished(ctx, runtime.ListRequest{Node: "node-a"}); !runtime.IsKind(err, runtime.ErrUnreachable) {
		t.Fatalf("a closed connection answered %v, want unreachable", err)
	}
	if _, err := b.NodeIdentity(ctx); !runtime.IsKind(err, runtime.ErrUnreachable) {
		t.Fatalf("a closed connection answered %v, want unreachable", err)
	}
	// And the pool opens nothing more.
	if _, err := pool.Dial(ctx, "node-a"); err == nil {
		t.Fatal("a closed pool opened a new connection")
	}
	if got := o.dialCount("node-a"); got != 1 {
		t.Fatalf("dials after close = %d, want 1", got)
	}
}

// TestPortsHandOutOnlyBoundNodes: a node the operator did not bind is not
// reachable, so the dispatcher is told "no" rather than given a port that fails.
func TestPortsHandOutOnlyBoundNodes(t *testing.T) {
	o := newOpener(t)
	pool := newPool(t, o, "node-a")
	ports := NewPorts(pool)

	if _, ok := ports.For("node-a"); !ok {
		t.Fatal("a bound node must have a dispatch port")
	}
	if _, ok := ports.For("node-b"); ok {
		t.Fatal("an unbound node must not have a dispatch port")
	}
	var nilPorts *Ports
	if _, ok := nilPorts.For("node-a"); ok {
		t.Fatal("a nil ports value must hand out nothing")
	}
}

// TestPortsForwardToThePooledClient: the three dispatch methods are the node's
// own answers, read over the same connection the terminal source uses.
func TestPortsForwardToThePooledClient(t *testing.T) {
	o := newOpener(t)
	pool := newPool(t, o, "node-a")
	ports := NewPorts(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	port, ok := ports.For("node-a")
	if !ok {
		t.Fatal("no dispatch port for a bound node")
	}
	receipt, err := port.StartOnce(ctx, runtime.StartRequest{
		Node: "node-a", Argv: []string{"sh"}, Cwd: "/work", NoParent: true,
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if receipt.Address == "" {
		t.Fatal("the start receipt carries no address")
	}

	records, err := port.ListIncludingFinished(ctx, runtime.ListRequest{Node: "node-a"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(records) != 1 || records[0].Address != receipt.Address {
		t.Fatalf("list = %+v, want the one record that was started", records)
	}

	identity, err := port.NodeIdentity(ctx)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	if !identity.Complete() {
		t.Fatalf("identity is incomplete: %+v", identity)
	}

	// One connection: the port, the source and an observation all share it.
	if got := o.dialCount("node-a"); got != 1 {
		t.Fatalf("dials = %d, want 1", got)
	}
}

// TestPortsRefuseAnotherNode: a port bound to one node is not a licence to start
// a program on a second one, and the refusal happens before anything is dialled.
func TestPortsRefuseAnotherNode(t *testing.T) {
	o := newOpener(t)
	pool := newPool(t, o, "node-a")
	ports := NewPorts(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	port, _ := ports.For("node-a")
	if _, err := port.StartOnce(ctx, runtime.StartRequest{Node: "node-b", Argv: []string{"sh"}}); !runtime.IsKind(err, runtime.ErrInvalidParams) {
		t.Fatalf("start on another node = %v, want invalid params", err)
	}
	if _, err := port.ListIncludingFinished(ctx, runtime.ListRequest{Node: "node-b"}); !runtime.IsKind(err, runtime.ErrInvalidParams) {
		t.Fatalf("list of another node = %v, want invalid params", err)
	}
	if got := o.dialCount("node-b"); got != 0 {
		t.Fatalf("dials of the other node = %d, want 0", got)
	}
}

// TestPortsReportAnUnreachableNode: when the node cannot be dialled, every
// dispatch call says unreachable. It never answers as if nothing was running.
func TestPortsReportAnUnreachableNode(t *testing.T) {
	o := newOpener(t)
	o.failDial("node-a", &runtime.Error{Kind: runtime.ErrUnreachable, Message: "no route"})
	pool := newPool(t, o, "node-a")
	ports := NewPorts(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	port, ok := ports.For("node-a")
	if !ok {
		t.Fatal("a bound node must have a dispatch port even when it does not answer")
	}
	if _, err := port.NodeIdentity(ctx); !runtime.IsKind(err, runtime.ErrUnreachable) {
		t.Fatalf("identity = %v, want unreachable", err)
	}
	records, err := port.ListIncludingFinished(ctx, runtime.ListRequest{Node: "node-a"})
	if !runtime.IsKind(err, runtime.ErrUnreachable) || len(records) != 0 {
		t.Fatalf("list = %v, %v, want unreachable and no records", records, err)
	}
	if _, err := port.StartOnce(ctx, runtime.StartRequest{Node: "node-a", Argv: []string{"sh"}}); !runtime.IsKind(err, runtime.ErrUnreachable) {
		t.Fatalf("start = %v, want unreachable", err)
	}
}

// TestPortsDropAConnectionThatWentAway: a connection that went away is forgotten
// so the next call opens a new one, while an answer from the node (a refusal, a
// timeout) keeps the connection.
func TestPortsDropAConnectionThatWentAway(t *testing.T) {
	o := newOpener(t)
	pool := newPool(t, o, "node-a")
	ports := NewPorts(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	port, _ := ports.For("node-a")
	if _, err := port.NodeIdentity(ctx); err != nil {
		t.Fatalf("identity: %v", err)
	}
	client, err := pool.Dial(ctx, "node-a")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	// An answer from the node is not a link that flapped.
	pool.dropIfUnreachable("node-a", client, &runtime.Error{Kind: runtime.ErrLuwuDecode, Message: "bad payload"})
	if again, derr := pool.Dial(ctx, "node-a"); derr != nil || again != client {
		t.Fatalf("a refusal dropped the connection: %v", derr)
	}
	// The transport going away is.
	pool.dropIfUnreachable("node-a", client, &runtime.Error{Kind: runtime.ErrUnreachable, Message: "gone"})
	next, err := pool.Dial(ctx, "node-a")
	if err != nil {
		t.Fatalf("dial after a dropped connection: %v", err)
	}
	if next == client {
		t.Fatal("the connection that went away was handed out again")
	}
	if errors.Is(err, errPoolClosed) {
		t.Fatal("the pool reported itself closed")
	}
}
