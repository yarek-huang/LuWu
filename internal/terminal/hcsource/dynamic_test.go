package hcsource

import (
	"context"
	"net"
	"sort"
	"sync"
	"testing"

	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/hc0123"
	"github.com/yarek-huang/LuWu/internal/runtime/sim"
	"github.com/yarek-huang/LuWu/internal/terminal"
)

// dynamicRefs is a resolver that can be changed while a pool and a source are
// in use: it stands in for a managed registry that is filled in at runtime.
type dynamicRefs struct {
	mu   sync.Mutex
	refs map[runtime.NodeID]string
}

func (d *dynamicRefs) Ref(node runtime.NodeID) (string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ref, ok := d.refs[node]
	return ref, ok
}

func (d *dynamicRefs) Nodes() []runtime.NodeID {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]runtime.NodeID, 0, len(d.refs))
	for node := range d.refs {
		out = append(out, node)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (d *dynamicRefs) set(node runtime.NodeID, ref string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refs[node] = ref
}

// simOpener dials a simulated core of the pinned release for any reference.
type simOpener struct {
	mu    sync.Mutex
	dials []string
}

func (o *simOpener) Dial(_ context.Context, connectionRef string, node runtime.NodeID) (*hc0123.Client, runtime.CapabilitySnapshot, error) {
	o.mu.Lock()
	o.dials = append(o.dials, connectionRef)
	o.mu.Unlock()
	client, server := net.Pipe()
	go sim.NewCore().Serve(server)
	return hc0123.Dial(context.Background(), node, client)
}

// TestPoolServesANodeRegisteredAfterItWasBuilt: the pool asks the resolver on
// every call, so a binding made later is reachable through the same pool, and
// the same connection is shared by everyone who asks.
func TestPoolServesANodeRegisteredAfterItWasBuilt(t *testing.T) {
	refs := &dynamicRefs{refs: map[runtime.NodeID]string{"static-a": "ssh:static-a"}}
	opener := &simOpener{}
	pool := NewPool(PoolOptions{Refs: map[runtime.NodeID]string{"static-a": "ssh:static-a"}, Open: opener, Dynamic: refs})
	defer pool.Close()

	if pool.Bound("late-node") {
		t.Fatal("a node that is not bound answers as bound")
	}
	if _, err := pool.Dial(context.Background(), "late-node"); err == nil {
		t.Fatal("an unbound node was dialled")
	} else if !runtime.IsKind(err, runtime.ErrUnreachable) {
		t.Fatalf("error = %v, want unreachable", err)
	}
	refs.set("late-node", "managed:late-node")

	if !pool.Bound("late-node") {
		t.Fatal("a node registered at runtime is not reachable")
	}
	nodes := pool.Nodes()
	if len(nodes) != 2 || nodes[0] != "late-node" || nodes[1] != "static-a" {
		t.Fatalf("nodes = %v", nodes)
	}
	first, err := pool.Dial(context.Background(), "late-node")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	second, err := pool.Dial(context.Background(), "late-node")
	if err != nil {
		t.Fatalf("dial again: %v", err)
	}
	if first != second {
		t.Fatal("one node got two connections from one pool")
	}
	// The dispatch ports find the runtime-registered node through the same pool.
	ports := NewPorts(pool)
	port, ok := ports.For("late-node")
	if !ok {
		t.Fatal("a node registered at runtime has no dispatch port")
	}
	if _, err := port.NodeIdentity(context.Background()); err != nil {
		t.Fatalf("identity over the pooled connection: %v", err)
	}
	if len(opener.dials) != 1 {
		t.Fatalf("the node was dialled %d times, want one shared connection", len(opener.dials))
	}
}

// TestSourceStartsEmptyAndAppendsANodeItCanObserve: a terminal source built with
// no nodes is not a source that can never have any. A node appended later is
// listed and observed over the same pool.
func TestSourceStartsEmptyAndAppendsANodeItCanObserve(t *testing.T) {
	refs := &dynamicRefs{refs: map[runtime.NodeID]string{}}
	opener := &simOpener{}
	pool := NewPool(PoolOptions{Refs: map[runtime.NodeID]string{}, Open: opener, Dynamic: refs})
	defer pool.Close()
	src := New(pool, Options{})
	defer func() { _ = src.Close() }()

	if got := src.Sessions(); len(got) != 0 {
		t.Fatalf("an empty source listed %d sessions", len(got))
	}

	// A node registered in the registry behind the source shows up on the next
	// listing, without anything being re-wired.
	refs.set("late-node", "managed:late-node")
	sessions := src.Sessions()
	if len(sessions) != 0 {
		// A fresh simulated core reports no terminal yet; what matters is that
		// the node was reached at all.
		t.Logf("sessions right after registration: %+v", sessions)
	}
	if len(opener.dials) == 0 {
		t.Fatal("the node registered at runtime was never dialled")
	}

	// An explicitly appended node is recorded the moment it is appended, and is
	// observed on the next listing through the same pool.
	refs.set("appended-node", "managed:appended-node")
	src.AddNode("appended-node")
	if _, ok := src.stateIfAny("appended-node"); !ok {
		t.Fatal("an appended node has no state")
	}
	before := len(opener.dials)
	_ = src.Sessions()
	if len(opener.dials) == before {
		t.Fatal("an appended node was not dialled on the next listing")
	}

	// A node appended twice is still one node.
	count := len(src.nodeStates())
	src.AddNode("appended-node")
	if got := len(src.nodeStates()); got != count {
		t.Fatalf("appending a node twice changed the node count: %d -> %d", count, got)
	}
	var _ terminal.Source = src
	if err := src.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}
