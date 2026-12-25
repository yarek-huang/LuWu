package hcsource

// Every test here is in memory: the node side is either the simulated core of
// the pinned release or the scripted peer above, both reached over net.Pipe. No
// ssh, no hc, no node, no socket and no real waiting.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
	"github.com/yarek-huang/LuWu/internal/terminal"
)

// TestSourceListsAttachesAndReports is the whole read path of one node: list,
// look up, attach, read the screen, acknowledge it, and see the facts.
func TestSourceListsAttachesAndReports(t *testing.T) {
	o := newOpener(t)
	src, pool := newNode(t, o, "node-a")
	addr := startTerminal(t, pool, "node-a", "sh")
	sessionID := SessionID("node-a", addr)

	sessions := src.Sessions()
	if len(sessions) != 1 {
		t.Fatalf("sessions = %d, want 1", len(sessions))
	}
	info := sessions[0]
	if info.ID != sessionID {
		t.Fatalf("session id = %q, want %q", info.ID, sessionID)
	}
	if !info.Trusted {
		t.Fatalf("a node that proved its identity must be trusted: %+v", info)
	}
	if !info.Interactive {
		t.Fatalf("a live program must be interactive: %+v", info)
	}
	if info.NodeID != "node-a" || info.ProcessAddress != string(addr) {
		t.Fatalf("session identity = %q/%q, want node-a/%s", info.NodeID, info.ProcessAddress, addr)
	}
	if info.ProcessPID == nil || info.ProcessCreated == nil {
		t.Fatalf("process identity is missing: %+v", info)
	}

	if got, ok := src.Session(sessionID); !ok || got.ID != sessionID {
		t.Fatalf("Session(%q) = %+v, %v", sessionID, got, ok)
	}
	if _, ok := src.Session("node-a@nope"); ok {
		t.Fatal("a record this source never saw must not be reported")
	}
	if _, ok := src.Session("garbage"); ok {
		t.Fatal("a malformed session id must not be reported")
	}

	// The facts the node's own observation produced.
	conn := awaitFact(t, src, sessionID, sqlite.FactConnection, terminal.StatusConnectionOnline)
	if conn.Source != sourceObservation {
		t.Fatalf("connection fact source = %q, want %q", conn.Source, sourceObservation)
	}
	proc := awaitFact(t, src, sessionID, sqlite.FactProcess, terminal.StatusProcessRunning)
	if proc.Incarnation == "" {
		t.Fatalf("a process fact must name the incarnation it observed: %+v", proc)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	feed, err := src.Attach(ctx, sessionID)
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	if feed.Incarnation == "" || feed.Cols <= 0 || feed.Rows <= 0 {
		t.Fatalf("feed identity is incomplete: %+v", feed)
	}
	if got := awaitOutput(t, feed.Output); !strings.Contains(string(got), "sim-screen") {
		t.Fatalf("first output = %q, want the screen the node sent", got)
	}
	if err := src.Credit(sessionID, len("sim-screen")); err != nil {
		t.Fatalf("credit: %v", err)
	}
}

// TestSourceAttachIsIdempotent: a second attach of one session reads the same
// feed. The bridge reads one feed per session and hands a redraw to every
// window, so a second attachment must not open a second stream on the node.
func TestSourceAttachIsIdempotent(t *testing.T) {
	o := newOpener(t)
	src, pool := newNode(t, o, "node-a")
	addr := startTerminal(t, pool, "node-a", "sh")
	id := SessionID("node-a", addr)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first, err := src.Attach(ctx, id)
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	second, err := src.Attach(ctx, id)
	if err != nil {
		t.Fatalf("second attach: %v", err)
	}
	if first.Incarnation != second.Incarnation {
		t.Fatalf("incarnation changed between attaches: %q -> %q", first.Incarnation, second.Incarnation)
	}
	if o.dialCount("node-a") != 1 {
		t.Fatalf("dials = %d, want 1: a second attach must not dial again", o.dialCount("node-a"))
	}
}

// TestSourceFinishedRecordIsNotInteractive: a finished record is listed, and it
// takes no input. "Finished" is the node's own word; the source never invents an
// end for a record it did not see finish.
func TestSourceFinishedRecordIsNotInteractive(t *testing.T) {
	o := newOpener(t)
	src, pool := newNode(t, o, "node-a")
	addr := startTerminal(t, pool, "node-a", "sh")
	id := SessionID("node-a", addr)

	if sessions := src.Sessions(); len(sessions) != 1 || !sessions[0].Interactive {
		t.Fatalf("before the end: %+v", sessions)
	}

	core := o.core("node-a")
	if !core.Finish(string(addr), "exit", 0) {
		t.Fatal("the simulated core did not finish the terminal")
	}
	// Wait for the source to see the end rather than assume it.
	waitFor(t, func() bool {
		info, ok := src.Session(id)
		return ok && !info.Interactive
	}, "the finished record to stop being interactive")

	info, ok := src.Session(id)
	if !ok {
		t.Fatal("a finished record is still listed: it is not invented away")
	}
	if info.Interactive {
		t.Fatalf("a finished record must not be interactive: %+v", info)
	}
	exited := awaitFact(t, src, id, sqlite.FactProcess, terminal.StatusProcessExited)
	if exited.Reason == "" {
		t.Fatalf("the process fact must carry the node's reason: %+v", exited)
	}
}

// TestSourceUnconfirmedIdentityIsUntrusted: a node that answered the handshake
// but did not prove which core and holder process it is leaves every session
// untrusted, so input stays refused.
func TestSourceUnconfirmedIdentityIsUntrusted(t *testing.T) {
	o := newOpener(t)
	p := newPeer(t, liveRecord("t1"))
	// The handshake is fine; server.status names no process identity.
	p.identity = map[string]any{"core": map[string]any{"id": "core-1"}, "pid": 0}
	o.usePeer("node-a", p)

	src, _ := newNode(t, o, "node-a")
	sessions := src.Sessions()
	if len(sessions) != 1 {
		t.Fatalf("sessions = %d, want 1", len(sessions))
	}
	if sessions[0].Trusted {
		t.Fatalf("an unproven node identity must not be trusted: %+v", sessions[0])
	}
	info, ok := src.Session(SessionID("node-a", "t1"))
	if !ok {
		t.Fatal("the session the node reported must still be listed")
	}
	if info.Trusted {
		t.Fatalf("Session must report the same untrusted answer: %+v", info)
	}
	// What the node did report is still reported: the record's own facts are
	// not thrown away because the identity was not proven.
	if !info.Interactive {
		t.Fatalf("a live program is still interactive: %+v", info)
	}
}

// TestSourceInputResizeAndCreditReachTheNode: what the bridge authorised has to
// arrive at the node as bytes on the wire, not merely as a call that returned
// nil. The peer records what it received.
func TestSourceInputResizeAndCreditReachTheNode(t *testing.T) {
	o := newOpener(t)
	p := newPeer(t, liveRecord("t1"))
	o.usePeer("node-a", p)
	src, _ := newNode(t, o, "node-a")
	id := SessionID("node-a", "t1")

	if sessions := src.Sessions(); len(sessions) != 1 {
		t.Fatalf("sessions = %d, want 1", len(sessions))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := src.Attach(ctx, id); err != nil {
		t.Fatalf("attach: %v", err)
	}

	if err := src.Write(id, []byte("echo hi\r")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := src.Resize(id, 120, 50); err != nil {
		t.Fatalf("resize: %v", err)
	}
	if err := src.Credit(id, 7); err != nil {
		t.Fatalf("credit: %v", err)
	}
	if err := src.Interrupt(id); err != nil {
		t.Fatalf("interrupt: %v", err)
	}

	waitFor(t, func() bool { return string(p.receivedInput()) == "echo hi\r" },
		"the input bytes to reach the node")
	resizes := p.resizeList()
	if len(resizes) != 1 || resizes[0].cols != 120 || resizes[0].rows != 50 {
		t.Fatalf("resizes at the node = %+v, want one 120x50", resizes)
	}
	credits := p.creditList()
	if len(credits) != 1 || credits[0] != 7 {
		t.Fatalf("credits at the node = %v, want [7]", credits)
	}
	if !containsString(p.methodList(), "terminal.interrupt") {
		t.Fatalf("interrupt never reached the node: %v", p.methodList())
	}

	// Closing the source ends the attach stream, and ends nothing on the node:
	// the peer sees a CLOSE frame, not a kill.
	if err := src.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	waitFor(t, func() bool { return p.closeCount() >= 1 }, "the attach stream to be closed")
	if containsString(p.methodList(), "terminal.kill") {
		t.Fatal("closing the source must not stop a program on the node")
	}
}

// TestSourceReportsBlockingEpisodes: a program that reports itself blocked
// produces one blocking report per episode, and a resolved report when it is no
// longer blocked. Nothing is invented for a program that never said so.
func TestSourceReportsBlockingEpisodes(t *testing.T) {
	o := newOpener(t)
	src, pool := newNode(t, o, "node-a")
	addr := startTerminal(t, pool, "node-a", "sh")
	id := SessionID("node-a", addr)
	src.Sessions() // subscribe and report what is there

	core := o.core("node-a")
	if !core.ReportStatus(string(addr), "blocked", "permission") {
		t.Fatal("the simulated core did not report a blocked status")
	}
	block := awaitBlock(t, src)
	if block.SessionID != id || block.Kind != "permission" || block.Resolved {
		t.Fatalf("block report = %+v, want an open permission block", block)
	}
	if block.Occurrence == "" || block.Detail == "" {
		t.Fatalf("block report is incomplete: %+v", block)
	}
	if agent := awaitFact(t, src, id, sqlite.FactAgent, terminal.StatusAgentBlocked); agent.Reason != "permission" {
		t.Fatalf("agent fact = %+v, want the program's own kind", agent)
	}

	// Observing the same record again is not a new episode: the source reports
	// only what changed, so listing again raises no second reminder.
	if sessions := src.Sessions(); len(sessions) != 1 {
		t.Fatalf("sessions = %d, want 1", len(sessions))
	}
	select {
	case again := <-src.Blocks():
		t.Fatalf("the same episode was reported twice: %+v", again)
	case <-time.After(100 * time.Millisecond):
	}

	if !core.ReportStatus(string(addr), "working", "") {
		t.Fatal("the simulated core did not report working")
	}
	resolved := awaitBlock(t, src)
	if !resolved.Resolved || resolved.Occurrence != block.Occurrence {
		t.Fatalf("resolved report = %+v, want the episode %q lifted", resolved, block.Occurrence)
	}
}

// TestSourceRefusesUnknownNodesAndSessions: a node the source was not given is
// never dialled, and a session it does not know is not a session.
func TestSourceRefusesUnknownNodesAndSessions(t *testing.T) {
	o := newOpener(t)
	src, _ := newNode(t, o, "node-a")

	if sessions := src.Sessions(); len(sessions) != 0 {
		t.Fatalf("sessions = %d, want 0", len(sessions))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := src.Attach(ctx, SessionID("node-b", "t1")); !errors.Is(err, terminal.ErrSessionNotFound) {
		t.Fatalf("attach to an unconfigured node = %v, want ErrSessionNotFound", err)
	}
	if err := src.Write(SessionID("node-b", "t1"), []byte("x")); !errors.Is(err, terminal.ErrSessionNotFound) {
		t.Fatalf("write to an unconfigured node = %v, want ErrSessionNotFound", err)
	}
	if err := src.Credit(SessionID("node-a", "nope"), 3); !errors.Is(err, terminal.ErrSessionNotFound) {
		t.Fatalf("credit for an unknown session = %v, want ErrSessionNotFound", err)
	}
	if o.dialCount("node-b") != 0 {
		t.Fatalf("dials of an unconfigured node = %d, want 0", o.dialCount("node-b"))
	}
}

// TestSourceReportsAnUnreachableNode: a node that cannot be dialled contributes
// nothing and is reported offline. Nothing about its programs is invented.
func TestSourceReportsAnUnreachableNode(t *testing.T) {
	o := newOpener(t)
	o.failDial("node-a", &runtime.Error{Kind: runtime.ErrUnreachable, Message: "no route"})
	src, _ := newNode(t, o, "node-a")

	if sessions := src.Sessions(); len(sessions) != 0 {
		t.Fatalf("sessions = %d, want 0", len(sessions))
	}
	if src.Sessions() != nil && len(src.Sessions()) != 0 {
		t.Fatal("an unreachable node must not invent a session")
	}
}

// ---------------------------------------------------------------------------
// Small helpers
// ---------------------------------------------------------------------------

// awaitOutput reads the first chunk of a feed.
func awaitOutput(t *testing.T, ch <-chan terminal.Output) []byte {
	t.Helper()
	select {
	case out := <-ch:
		if out.Closed {
			t.Fatalf("the feed closed before any output: %q", out.Reason)
		}
		return out.Data
	case <-time.After(3 * time.Second):
		t.Fatal("no output arrived on the feed")
		return nil
	}
}

// awaitBlock waits for one blocking report.
func awaitBlock(t *testing.T, src *Source) terminal.BlockReport {
	t.Helper()
	select {
	case rep := <-src.Blocks():
		return rep
	case <-time.After(3 * time.Second):
		t.Fatal("no blocking report arrived")
		return terminal.BlockReport{}
	}
}

// waitFor waits for one condition to hold, and fails the test if it never does.
func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func containsString(list []string, want string) bool {
	for _, got := range list {
		if got == want {
			return true
		}
	}
	return false
}
