package managedssh

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/nodeagent"
)

// TestRunOneBoundsACommandWithNoDeadline: a managed command the caller never
// bounded still ends. The node keeps the pipe open, the bound runs out, and the
// call comes back saying the time was up instead of hanging the service.
func TestRunOneBoundsACommandWithNoDeadline(t *testing.T) {
	m, fake, _ := testManager(t)
	m.WithRunTimeout(50 * time.Millisecond)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	said := make(chan struct{})
	fake.handler = func(argv []string) (Process, error) { return newBlockingProc(said), nil }

	// No deadline anywhere in this context: the bound is the package's own.
	start := time.Now()
	_, err := m.Call(context.Background(), p, nodeagent.Request{Action: ActionInventory}, nil)
	if err == nil {
		t.Fatal("a command that never ended came back as success")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the deadline to be what ended it", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("the bound took %s to take effect", elapsed)
	}
	select {
	case <-said:
	default:
		t.Fatal("the command never reached the process")
	}

	// The default is the long bound, not whatever the last test set.
	m2, _, _ := testManager(t)
	if got := m2.runTimeoutOrDefault(); got != defaultRunTimeout {
		t.Fatalf("default bound = %s, want %s", got, defaultRunTimeout)
	}
	if defaultRunTimeout != 10*time.Minute {
		t.Fatalf("default bound = %s, want ten minutes", defaultRunTimeout)
	}
}

// TestRunOneRespectsTheParentBeingCancelled: the bound never replaces the
// caller's own cancellation. A parent cancelled before its deadline ends the
// command at once and says it was cancelled.
func TestRunOneRespectsTheParentBeingCancelled(t *testing.T) {
	m, fake, _ := testManager(t)
	// A very long bound: only the parent's cancellation can end this call.
	m.WithRunTimeout(time.Hour)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	said := make(chan struct{})
	fake.handler = func(argv []string) (Process, error) { return newBlockingProc(said), nil }
	go func() {
		<-said
		cancel()
	}()

	start := time.Now()
	_, err := m.Call(ctx, p, nodeagent.Request{Action: ActionInventory}, nil)
	if err == nil {
		t.Fatal("a cancelled call came back as success")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the parent's cancellation", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("cancelling the parent took %s to take effect", elapsed)
	}

	// A shorter parent deadline is kept: the package's bound does not stretch
	// it, and does not replace it either.
	m.WithRunTimeout(time.Hour)
	ctx2, cancel2 := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel2()
	said2 := make(chan struct{})
	fake.handler = func(argv []string) (Process, error) { return newBlockingProc(said2), nil }
	if _, err := m.Call(ctx2, p, nodeagent.Request{Action: ActionInventory}, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the parent's deadline", err)
	}
}

// TestDialHCIsNotBoundedByTheRunTimeout: the bound belongs to one command that
// runs to completion. A persistent hc session runs none, so the bound cannot
// reach it — a connection opened through DialHC is still there afterwards.
func TestDialHCIsNotBoundedByTheRunTimeout(t *testing.T) {
	m, fake, _ := testManager(t)
	m.WithRunTimeout(5 * time.Millisecond)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	dialHCTransport(fake)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, _, err := m.DialHC(ctx, "managed:node-a", "node-a")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()

	// Wait well past the bound, then use the session: it is still connected.
	time.Sleep(50 * time.Millisecond)
	if _, err := client.NodeIdentity(ctx); err != nil {
		t.Fatalf("the session was ended by the command bound: %v", err)
	}
}
