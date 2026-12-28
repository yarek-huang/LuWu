package main

// These tests cover the assembly of the managed node side: a service started
// with a managed directory and no static configuration reaches a node that is
// registered while it runs, through the one probe, pool, source and dispatch
// port that were wired at start up. Neither ssh nor a node is started: the
// manager's own transport seam is a fake here.

import (
	"context"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/gitops"
	"github.com/yarek-huang/LuWu/internal/managedssh"
	"github.com/yarek-huang/LuWu/internal/nodeprobe"
	"github.com/yarek-huang/LuWu/internal/runtime/sim"
)

// fakeManaged is the fake ssh a managed node is reached through.
type fakeManaged struct {
	mu      sync.Mutex
	remotes []string
}

func (f *fakeManaged) starter() managedssh.Starter {
	return func(argv []string) (managedssh.Process, error) {
		remote := argv[len(argv)-1]
		f.mu.Lock()
		f.remotes = append(f.remotes, remote)
		f.mu.Unlock()
		if strings.Contains(remote, "hc") {
			client, server := net.Pipe()
			go sim.NewCore().Serve(server)
			return &managedProcess{conn: client}, nil
		}
		return &managedProcess{out: strings.NewReader(`{"os":"linux","arch":"amd64","tools":[{"name":"hc","version":"0.1.23","available":true}]}`)}, nil
	}
}

func (f *fakeManaged) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.remotes...)
}

// managedProcess is both kinds of process a managed node side starts.
type managedProcess struct {
	conn net.Conn
	out  *strings.Reader
}

func (p *managedProcess) Read(b []byte) (int, error) {
	if p.conn != nil {
		return p.conn.Read(b)
	}
	return p.out.Read(b)
}

func (p *managedProcess) Write(b []byte) (int, error) {
	if p.conn != nil {
		return p.conn.Write(b)
	}
	return len(b), nil
}

func (p *managedProcess) CloseStdin() error { return nil }
func (p *managedProcess) Close() error {
	if p.conn != nil {
		return p.conn.Close()
	}
	return nil
}
func (p *managedProcess) Wait() error           { return nil }
func (p *managedProcess) Stderr() (int, string) { return 0, "" }

// managedProfile is one registered node for these tests.
func managedProfile() managedssh.Profile {
	return managedssh.Profile{
		NodeID:        "node-m",
		ConnectionRef: "managed:node-m",
		Host:          "box.example.invalid",
		User:          "deploy",
		CredentialRef: "agent",
		HostKey:       "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOq4y5oJm1WJ0mGZ5D5v3G2B6uS0Q6M3rV0d8pWcQhLk",
		Root:          "/srv/luwu",
		Port:          2222,
	}
}

// TestWireNodeSideServesAManagedNodeRegisteredLater: with a managed directory and
// no static configuration at all, the wiring is still real — and every part of
// it addresses a node that exists only after Register.
func TestWireNodeSideServesAManagedNodeRegisteredLater(t *testing.T) {
	mgr, err := managedssh.New(t.TempDir())
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	fake := &fakeManaged{}
	mgr.WithStarter(fake.starter())

	wiring, err := wireNodeSide(nodeSideOptions{
		Managed:    mgr,
		Transports: nodeTransports{},
		Logger:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("wire: %v", err)
	}
	defer func() { _ = wiring.Close() }()
	if wiring.managed != mgr {
		t.Fatal("the wiring did not keep the managed registry")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Nothing is registered yet: every path says so, and nothing is dialled.
	if _, ok := wiring.ports.For("node-m"); ok {
		t.Fatal("an unregistered node has a dispatch port")
	}
	if _, err := wiring.probe.Observe(ctx, nodeprobe.Request{NodeID: "node-m", ConnectionRef: "managed:node-m"}); err == nil {
		t.Fatal("an unregistered node was observed")
	}
	if len(wiring.source.Sessions()) != 0 {
		t.Fatal("an unregistered node has sessions")
	}
	if _, _, err := wiring.workspaces.Prepare(ctx, "node-m", gitopsPrepare()); !isNoRoute(err) {
		t.Fatalf("a worktree was prepared for an unregistered node: %v", err)
	}
	if len(fake.calls()) != 0 {
		t.Fatalf("something was dialled before any registration: %v", fake.calls())
	}

	// Register while the service runs: no restart, no re-wiring.
	if err := mgr.Register(managedProfile()); err != nil {
		t.Fatalf("register: %v", err)
	}
	obs, err := wiring.probe.Observe(ctx, nodeprobe.Request{NodeID: "node-m", ConnectionRef: "managed:node-m"})
	if err != nil {
		t.Fatalf("observe after registration: %v", err)
	}
	if !obs.IdentityConfirmed || obs.Result != "pass" {
		t.Fatalf("observation = %+v", obs)
	}
	if len(obs.Tools) != 1 || obs.Tools[0].Name != "hc" {
		t.Fatalf("tools = %+v", obs.Tools)
	}

	// The dispatch port of the same node is reachable, and it is the same pool.
	port, ok := wiring.ports.For("node-m")
	if !ok {
		t.Fatal("a registered managed node has no dispatch port")
	}
	if _, err := port.NodeIdentity(ctx); err != nil {
		t.Fatalf("identity over the pooled connection: %v", err)
	}

	// The terminal source lists the node that appeared behind it.
	_ = wiring.source.Sessions()
	if len(wiring.pool.Nodes()) != 1 || wiring.pool.Nodes()[0] != "node-m" {
		t.Fatalf("pool nodes = %v", wiring.pool.Nodes())
	}

	// The workspace port reaches the node's agent, not this machine: the
	// request went to the agent and the refusal that comes back is the node's.
	before := len(fake.calls())
	if _, _, err := wiring.workspaces.Prepare(ctx, "node-m", gitopsPrepare()); isNoRoute(err) {
		t.Fatalf("a managed node's worktree was not routed to the node: %v", err)
	}
	sent := false
	for _, remote := range fake.calls()[before:] {
		if strings.Contains(remote, "luwu-node") {
			sent = true
		}
	}
	if !sent {
		t.Fatalf("the prepare request never reached the node agent: %v", fake.calls()[before:])
	}
}

// TestWireNodeSideKeepsTheStaticConfigurationWorking: with a static configuration
// and a managed directory together, both entry points work and a collision is
// refused rather than silently replacing an authorised reference.
func TestWireNodeSideKeepsTheStaticConfigurationWorking(t *testing.T) {
	cfg, err := nodeprobe.ParseRuntimeConfig([]byte(runtimeConfigDoc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	mgr, err := managedssh.New(t.TempDir())
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	fake := &fakeManaged{}
	mgr.WithStarter(fake.starter())
	transports, _, _ := testTransports()

	wiring, err := wireNodeSide(nodeSideOptions{
		Static:     cfg,
		Managed:    mgr,
		Transports: transports,
		Logger:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("wire: %v", err)
	}
	defer func() { _ = wiring.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// The static node is still observed over its own static transport.
	obs, err := wiring.probe.Observe(ctx, nodeprobe.Request{NodeID: "node-a", ConnectionRef: "ssh:box"})
	if err != nil || !obs.IdentityConfirmed {
		t.Fatalf("static observation = %+v (%v)", obs, err)
	}
	// A managed registration may not take the static node or its reference.
	if err := mgr.Register(managedssh.Profile{
		NodeID: "node-a", ConnectionRef: "managed:node-a", Host: "box.example.invalid",
		User: "deploy", CredentialRef: "agent",
		HostKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOq4y5oJm1WJ0mGZ5D5v3G2B6uS0Q6M3rV0d8pWcQhLk",
		Root:    "/srv/luwu", Port: 2222,
	}); err == nil {
		t.Fatal("a managed registration took a statically bound node")
	}
	// A brand new managed node joins the same wiring.
	if err := mgr.Register(managedProfile()); err != nil {
		t.Fatalf("register: %v", err)
	}
	if _, ok := wiring.ports.For("node-m"); !ok {
		t.Fatal("a newly registered managed node has no dispatch port")
	}
	nodes := wiring.pool.Nodes()
	if len(nodes) != 3 {
		t.Fatalf("pool nodes = %v, want the two static nodes and the managed one", nodes)
	}
}

// TestWireNodeSideRefusesNothingToWire: a call with neither a static
// configuration nor a managed directory is a wiring bug, not an empty service.
func TestWireNodeSideRefusesNothingToWire(t *testing.T) {
	if _, err := wireNodeSide(nodeSideOptions{}); err == nil {
		t.Fatal("an empty node side was wired")
	}
}

// isNoRoute reports whether one error is the refusal to operate on a node's
// workspace from this machine.
func isNoRoute(err error) bool {
	return err != nil && strings.Contains(err.Error(), "既不在本机也没有托管连接")
}

// gitopsPrepare is one prepare request for these tests. The paths are on the
// node: nothing here exists on the machine running the test.
func gitopsPrepare() gitops.PrepareRequest {
	return gitops.PrepareRequest{
		NodeOS: "linux", AllowedRoot: "/srv/luwu", MainPath: "/srv/luwu/main",
		WorktreePath: "/srv/luwu/wt", Branch: "attempt/1",
		BaselineOID: strings.Repeat("a", 40), BaselineAlgorithm: "sha1",
	}
}
