package main

// These tests cover the assembly, not a node: the transports are injected, so
// nothing here starts ssh, hc, a node or a socket. What is checked is that one
// runtime configuration turns into a probe, a pool, a terminal source and a set
// of dispatch ports that all speak over the same connection, and that an
// unusable configuration stops the service from starting at all.

import (
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/nodeprobe"
	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/hc0123"
	"github.com/yarek-huang/LuWu/internal/runtime/sim"
	"github.com/yarek-huang/LuWu/internal/terminal/hcsource"
)

// fakeProcess is one fake `ssh … hc connect`: its byte pipes are an in-memory
// pipe pair whose far side is the simulated core of the pinned release.
type fakeProcess struct {
	conn net.Conn
	mu   sync.Mutex
}

func (p *fakeProcess) Read(b []byte) (int, error)  { return p.conn.Read(b) }
func (p *fakeProcess) Write(b []byte) (int, error) { return p.conn.Write(b) }
func (p *fakeProcess) Close() error                { return p.conn.Close() }
func (p *fakeProcess) Wait() error                 { return nil }
func (p *fakeProcess) Stderr() (int, string)       { return 0, "" }

// fakeConnector opens an in-memory transport on a resolved local endpoint.
type fakeConnector struct {
	mu   sync.Mutex
	eps  []hc0123.Endpoint
	core *sim.Core
}

func (c *fakeConnector) Connect(_ context.Context, ep hc0123.Endpoint) (io.ReadWriteCloser, error) {
	c.mu.Lock()
	c.eps = append(c.eps, ep)
	core := c.core
	if core == nil {
		core = sim.NewCore()
		c.core = core
	}
	c.mu.Unlock()
	client, server := net.Pipe()
	go core.Serve(server)
	return client, nil
}

// testTransports is the pair of fake transports the wiring is given.
func testTransports() (nodeTransports, *fakeConnector, *int) {
	conn := &fakeConnector{}
	starts := new(int)
	var mu sync.Mutex
	return nodeTransports{
		ssh: nodeprobe.SSHOptions{
			Attempts: 1,
			Backoff:  time.Millisecond,
			Start: func(argv []string) (nodeprobe.Process, error) {
				mu.Lock()
				*starts++
				mu.Unlock()
				client, server := net.Pipe()
				go sim.NewCore().Serve(server)
				return &fakeProcess{conn: client}, nil
			},
		},
		local: nodeprobe.LocalOptions{Connector: conn},
	}, conn, starts
}

const runtimeConfigDoc = `{
  "connections": {
    "ssh:box":  {"node": "node-a", "ssh":   {"host": "box", "session": "work"}},
    "local:me": {"node": "node-b", "local": {"platform": "linux", "hc_socket": "/run/user/1000/herdr-core/default.sock"}}
  }
}`

// TestWireNodesConnectsOneNodeThroughOneConnection is the whole point of the
// wiring: an observation, a terminal listing and a dispatch port all reach the
// node over the same pooled connection.
func TestWireNodesConnectsOneNodeThroughOneConnection(t *testing.T) {
	cfg, err := nodeprobe.ParseRuntimeConfig([]byte(runtimeConfigDoc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	transports, conn, starts := testTransports()
	log := slog.New(slog.DiscardHandler)

	wiring, err := wireNodes(cfg, transports, log)
	if err != nil {
		t.Fatalf("wire: %v", err)
	}
	defer func() { _ = wiring.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// The probe routes each reference to the transport it was bound to.
	obs, err := wiring.probe.Observe(ctx, nodeprobe.Request{NodeID: "node-a", ConnectionRef: "ssh:box"})
	if err != nil {
		t.Fatalf("observe over ssh: %v", err)
	}
	if !obs.IdentityConfirmed {
		t.Fatalf("observation = %+v", obs)
	}
	if *starts != 1 {
		t.Fatalf("ssh starts = %d, want 1", *starts)
	}

	// The dispatch port of the same node is reachable, and it uses the pool.
	port, ok := wiring.ports.For("node-a")
	if !ok {
		t.Fatal("a bound node has no dispatch port")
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

	// The terminal source sees the same node, and lists what was started.
	sessions := wiring.source.Sessions()
	if len(sessions) != 1 {
		t.Fatalf("sessions = %d, want 1", len(sessions))
	}
	if sessions[0].ID != hcsource.SessionID("node-a", receipt.Address) {
		t.Fatalf("session id = %q", sessions[0].ID)
	}
	if !sessions[0].Trusted {
		t.Fatalf("the node proved its identity, so its sessions are trusted: %+v", sessions[0])
	}

	// A node the configuration did not bind is unreachable everywhere.
	if _, ok := wiring.ports.For("node-c"); ok {
		t.Fatal("an unbound node has a dispatch port")
	}
	if _, err := wiring.probe.Observe(ctx, nodeprobe.Request{NodeID: "node-c", ConnectionRef: "ssh:nope"}); err == nil {
		t.Fatal("an unbound reference was observed")
	}

	// The local entry point was reached through the local transport, not ssh.
	sshBefore := *starts
	local, err := wiring.probe.Observe(ctx, nodeprobe.Request{NodeID: "node-b", ConnectionRef: "local:me"})
	if err != nil {
		t.Fatalf("observe over the local endpoint: %v", err)
	}
	if !local.IdentityConfirmed {
		t.Fatalf("local observation = %+v", local)
	}
	if len(conn.eps) == 0 {
		t.Fatal("the local entry point was never dialled")
	}
	for _, ep := range conn.eps {
		if ep.Address != "/run/user/1000/herdr-core/default.sock" {
			t.Fatalf("local endpoint dialled = %+v", ep)
		}
	}
	if *starts != sshBefore {
		t.Fatalf("ssh starts = %d, want %d: a local entry point must not go through ssh", *starts, sshBefore)
	}

	// Closing ends the connections: a later dispatch call is unreachable rather
	// than silently reopened.
	if err := wiring.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := port.NodeIdentity(ctx); !runtime.IsKind(err, runtime.ErrUnreachable) && err == nil {
		t.Fatalf("a closed wiring still answered: %v", err)
	}
}

// TestWireNodesRefusesALocalEntryWithNoLocalTransport: this build's production
// transports do include a local connector; a build without one refuses the
// configuration instead of starting a service whose local nodes never answer.
func TestWireNodesRefusesALocalEntryWithNoLocalTransport(t *testing.T) {
	cfg, err := nodeprobe.ParseRuntimeConfig([]byte(runtimeConfigDoc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := wireNodes(cfg, nodeTransports{}, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("a local entry point was wired with no local transport")
	}
}

// TestServeFailsOnAnUnusableRuntimeConfig: a configuration that is missing or
// invalid stops the service from starting. It never starts up degraded.
func TestServeFailsOnAnUnusableRuntimeConfig(t *testing.T) {
	var stdout, stderr strings.Builder
	dataDir := t.TempDir()

	// A file that is not there.
	code := run([]string{"serve", "--data-dir", dataDir,
		"--runtime-config", filepath.Join(dataDir, "absent.json")}, &stdout, &stderr)
	if code == 0 {
		t.Fatal("serve started with a configuration file that does not exist")
	}
	if !strings.Contains(stderr.String(), "运行时配置") {
		t.Fatalf("stderr = %q", stderr.String())
	}

	// A file that is there and does not hold up.
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(`{"connections": {"ssh:box": {"node": "node-a", "ssh": {"host": "-oProxyCommand=sh"}}}}`), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"serve", "--data-dir", dataDir, "--runtime-config", bad}, &stdout, &stderr)
	if code == 0 {
		t.Fatal("serve started with an invalid configuration")
	}
	if !strings.Contains(stderr.String(), "运行时配置") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}
