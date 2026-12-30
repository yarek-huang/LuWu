package main

// The stop port assembly (#96): StopRun reaches the node a run was started on
// through the same pooled connection the probe and the dispatch ports use.
// Nothing here starts ssh, hc or a node: the transports are the in-memory fakes.

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/nodeprobe"
	"github.com/yarek-huang/LuWu/internal/runtime"
)

// TestNodeStopPortRoutesThroughThePooledConnection: the production stop port
// sends terminal.kill / terminal.interrupt over the node's pooled connection
// and reports what the node observed; an unbound node is unreachable.
func TestNodeStopPortRoutesThroughThePooledConnection(t *testing.T) {
	cfg, err := nodeprobe.ParseRuntimeConfig([]byte(runtimeConfigDoc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	transports, _, _ := testTransports()
	wiring, err := wireNodes(cfg, transports, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("wire: %v", err)
	}
	defer func() { _ = wiring.Close() }()

	stopPort, ok := newNodeStopPort(wiring.pool).(interface {
		StopAndInspect(context.Context, string, runtime.TerminalRef) (runtime.StopResult, error)
		Interrupt(context.Context, string, runtime.TerminalRef, time.Duration) (runtime.InterruptResult, error)
	})
	if !ok {
		t.Fatal("the wired stop port does not implement the stop interface")
	}
	if newNodeStopPort(nil) != nil {
		t.Fatal("a stop port was built without a pool")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Start one terminal on node-a through the dispatch port (same pool).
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
	ref := runtime.TerminalRef{Node: "node-a", Address: receipt.Address}

	// terminate: the node reports the bound record finished.
	result, err := stopPort.StopAndInspect(ctx, "node-a", ref)
	if err != nil {
		t.Fatalf("stop and inspect: %v", err)
	}
	if !result.Stopped || result.Record.State != runtime.TerminalFinished {
		t.Fatalf("stop result = stopped:%v state:%s", result.Stopped, result.Record.State)
	}

	// interrupt: an input action on another terminal of the same node.
	second, err := port.StartOnce(ctx, runtime.StartRequest{
		Node: "node-a", Argv: []string{"sh"}, Cwd: "/work", NoParent: true,
	})
	if err != nil {
		t.Fatalf("start second: %v", err)
	}
	interrupted, err := stopPort.Interrupt(ctx, "node-a",
		runtime.TerminalRef{Node: "node-a", Address: second.Address}, time.Second)
	if err != nil {
		t.Fatalf("interrupt: %v", err)
	}
	if interrupted.Outcome == "" {
		t.Fatalf("interrupt result = %+v", interrupted)
	}

	// A node the operator did not bind is unreachable: no connection is opened.
	if _, err := stopPort.StopAndInspect(ctx, "node-c", ref); !runtime.IsKind(err, runtime.ErrUnreachable) {
		t.Fatalf("stop on an unbound node: %v, want unreachable", err)
	}
	if _, err := stopPort.Interrupt(ctx, "", ref, time.Second); err == nil {
		t.Fatal("a stop without a node was accepted")
	}
}
