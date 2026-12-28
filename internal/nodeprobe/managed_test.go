package nodeprobe

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/managedssh"
	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/sim"
)

// managedFake is the fake ssh a managed observation drives: one hc connection
// whose byte pipes are the simulated core of the pinned release, and one node
// agent call answered with a scripted response. No test starts ssh or a node.
type managedFake struct {
	opts     []sim.Option
	agentOut string
	remotes  []string
}

func (f *managedFake) starter() managedssh.Starter {
	return func(argv []string) (managedssh.Process, error) {
		remote := argv[len(argv)-1]
		f.remotes = append(f.remotes, remote)
		if strings.Contains(remote, "hc") {
			core := sim.NewCore(f.opts...)
			client, server := net.Pipe()
			go core.Serve(server)
			return &managedProc{conn: client}, nil
		}
		return &managedProc{out: strings.NewReader(f.agentOut)}, nil
	}
}

// managedProc is both kinds of process a managed observation starts.
type managedProc struct {
	conn net.Conn
	out  *strings.Reader
}

func (p *managedProc) Read(b []byte) (int, error) {
	if p.conn != nil {
		return p.conn.Read(b)
	}
	return p.out.Read(b)
}

func (p *managedProc) Write(b []byte) (int, error) {
	if p.conn != nil {
		return p.conn.Write(b)
	}
	return len(b), nil
}

func (p *managedProc) CloseStdin() error { return nil }
func (p *managedProc) Close() error {
	if p.conn != nil {
		return p.conn.Close()
	}
	return nil
}
func (p *managedProc) Wait() error           { return nil }
func (p *managedProc) Stderr() (int, string) { return 0, "" }

// managedTestProfile is one registered managed node for these tests.
func managedTestProfile() managedssh.Profile {
	return managedssh.Profile{
		NodeID:        "node-a",
		ConnectionRef: "managed:node-a",
		Host:          "box.example.invalid",
		User:          "deploy",
		CredentialRef: "agent",
		HostKey:       "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOq4y5oJm1WJ0mGZ5D5v3G2B6uS0Q6M3rV0d8pWcQhLk",
		Root:          "/srv/luwu",
		Port:          2222,
	}
}

// newManagedConnect builds a manager with one registered node and the fake
// transport installed.
func newManagedConnect(t *testing.T, fake *managedFake) (*managedssh.Manager, *ManagedConnect) {
	t.Helper()
	mgr, err := managedssh.New(t.TempDir())
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	mgr.WithStarter(fake.starter())
	if err := mgr.Register(managedTestProfile()); err != nil {
		t.Fatalf("register: %v", err)
	}
	return mgr, NewManagedConnect(mgr, ManagedOptions{IdentityTimeout: 5 * time.Second, CallTimeout: 5 * time.Second})
}

// TestManagedObserveAsksTheAgentOnlyAfterTheIdentityIsProven: a trusted identity
// is what unlocks the tool list. An unauthenticated node is not a pass and its
// agent is never asked anything.
func TestManagedObserveAsksTheAgentOnlyAfterTheIdentityIsProven(t *testing.T) {
	fake := &managedFake{agentOut: `{"os":"linux","arch":"amd64","tools":[{"name":"hc","version":"0.1.23","available":true,"detail":"bin/hc"}]}`}
	_, probe := newManagedConnect(t, fake)

	obs, err := probe.Observe(context.Background(), Request{NodeID: "node-a", ConnectionRef: "managed:node-a"})
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	if !obs.IdentityConfirmed || obs.Result != "pass" {
		t.Fatalf("observation = %+v", obs)
	}
	if len(obs.Tools) != 1 || obs.Tools[0].Name != "hc" || !obs.Tools[0].Available {
		t.Fatalf("tools = %+v", obs.Tools)
	}
	if !strings.HasPrefix(obs.IdentityEvidenceRef, "host-key:sha256:") {
		t.Fatalf("identity evidence = %q", obs.IdentityEvidenceRef)
	}
	// One hc connection and one agent call, in that order.
	if len(fake.remotes) != 2 || !strings.Contains(fake.remotes[0], "hc") || !strings.Contains(fake.remotes[1], "luwu-node") {
		t.Fatalf("remotes = %q", fake.remotes)
	}
}

// TestManagedObserveDoesNotPassARejectedNode: a node the pinned handshake
// refused is not an observation at all, and its agent is never asked for tools:
// a node that did not pass does not get to report what it has.
func TestManagedObserveDoesNotPassARejectedNode(t *testing.T) {
	fake := &managedFake{
		opts:     []sim.Option{sim.WithGeneration(99)},
		agentOut: `{"tools":[{"name":"hc","version":"0.1.23","available":true}]}`,
	}
	_, probe := newManagedConnect(t, fake)

	obs, err := probe.Observe(context.Background(), Request{NodeID: "node-a", ConnectionRef: "managed:node-a"})
	if err == nil {
		t.Fatalf("a rejected node was observed: %+v", obs)
	}
	if obs.IdentityConfirmed {
		t.Fatalf("a rejected node was confirmed: %+v", obs)
	}
	if len(obs.Tools) != 0 {
		t.Fatalf("a node that did not pass reported tools: %+v", obs.Tools)
	}
	for _, remote := range fake.remotes {
		if strings.Contains(remote, "luwu-node") {
			t.Fatalf("the agent was called for a node that did not pass: %q", fake.remotes)
		}
	}
}

// TestManagedObserveIsUnknownWhenTheAgentDoesNotAnswer: a trusted identity with
// no tool list is not a pass either.
func TestManagedObserveIsUnknownWhenTheAgentDoesNotAnswer(t *testing.T) {
	fake := &managedFake{agentOut: "not json at all"}
	_, probe := newManagedConnect(t, fake)

	obs, err := probe.Observe(context.Background(), Request{NodeID: "node-a", ConnectionRef: "managed:node-a"})
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	if !obs.IdentityConfirmed {
		t.Fatalf("the identity was not observed: %+v", obs)
	}
	if obs.Result != "unknown" {
		t.Fatalf("result = %q, want unknown when the agent did not answer", obs.Result)
	}
}

// TestManagedObserveRefusesAnUnregisteredReference: nothing is dialled for a
// reference nobody registered.
func TestManagedObserveRefusesAnUnregisteredReference(t *testing.T) {
	fake := &managedFake{agentOut: `{}`}
	_, probe := newManagedConnect(t, fake)

	if _, err := probe.Observe(context.Background(), Request{NodeID: "node-z", ConnectionRef: "managed:nope"}); err == nil {
		t.Fatal("an unregistered reference was observed")
	} else if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("error = %v", err)
	}
	if len(fake.remotes) != 0 {
		t.Fatalf("a process was started for an unregistered reference: %q", fake.remotes)
	}
}

// TestBoundProbeRoutesARegistrationMadeLater: the managed transport is consulted
// when the observation is made, so a node registered after the probe was built
// is observed, and one that was never registered is not.
func TestBoundProbeRoutesARegistrationMadeLater(t *testing.T) {
	fake := &managedFake{agentOut: `{"tools":[]}`}
	mgr, err := managedssh.New(t.TempDir())
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	mgr.WithStarter(fake.starter())
	probe := NewBoundProbe(nil, nil).WithManaged(NewManagedConnect(mgr, ManagedOptions{}))

	req := Request{NodeID: "node-a", ConnectionRef: "managed:node-a"}
	if _, err := probe.Observe(context.Background(), req); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("error before registration = %v", err)
	}
	if err := mgr.Register(managedTestProfile()); err != nil {
		t.Fatalf("register: %v", err)
	}
	obs, err := probe.Observe(context.Background(), req)
	if err != nil {
		t.Fatalf("observe after registration: %v", err)
	}
	if !obs.IdentityConfirmed {
		t.Fatalf("observation = %+v", obs)
	}
	// The same routing serves a live connection for the pool.
	client, snap, err := probe.Dial(context.Background(), "managed:node-a", runtime.NodeID("node-a"))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()
	if snap.Node != "node-a" {
		t.Fatalf("snapshot node = %q", snap.Node)
	}
}
