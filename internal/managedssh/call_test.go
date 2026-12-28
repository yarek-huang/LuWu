package managedssh

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/yarek-huang/LuWu/internal/nodeagent"
)

// TestCallSendsOneJSONLineThenThePayload: the agent's contract is one JSON line
// on stdin, the payload after it up to EOF, and one JSON document on stdout.
func TestCallSendsOneJSONLineThenThePayload(t *testing.T) {
	m, fake, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	proc := newScriptProc(`{"head":"abc123","tools":[{"name":"hc","version":"0.1.23","available":true}]}`+"\n", nil)
	fake.handler = func(argv []string) (Process, error) { return proc, nil }

	payload := "PAYLOAD-BYTES\x00\x01"
	req := nodeagent.Request{Action: ActionInstall, Package: "luwu-node", SHA256: strings.Repeat("a", 64)}
	resp, err := m.Call(context.Background(), p, req, strings.NewReader(payload))
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if resp.Head != "abc123" || len(resp.Tools) != 1 || resp.Tools[0].Name != "hc" {
		t.Fatalf("response = %+v", resp)
	}

	// The remote command is the fixed literal that runs the staged agent.
	argv := fake.last()
	if argv[len(argv)-1] != cmdNodeAgent {
		t.Fatalf("remote command = %q", argv[len(argv)-1])
	}
	line, rest, found := strings.Cut(proc.input(), "\n")
	if !found {
		t.Fatalf("stdin is not a JSON line followed by a payload: %q", proc.input())
	}
	if !strings.HasPrefix(line, `{"action":"install"`) {
		t.Fatalf("request line = %q", line)
	}
	if rest != payload {
		t.Fatalf("payload = %q, want %q", rest, payload)
	}
	if !proc.stdinEOF {
		t.Fatal("stdin was not closed after the payload: the agent would wait for EOF")
	}
}

// TestCallCarriesTheRootFromTheRegistration: the request may leave the root to
// the registration or repeat it, and naming a different one is refused before
// anything is started.
func TestCallCarriesTheRootFromTheRegistration(t *testing.T) {
	m, fake, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	proc := newScriptProc(`{"os":"linux","arch":"amd64"}`, nil)
	fake.handler = func(argv []string) (Process, error) { return proc, nil }
	if _, err := m.Call(context.Background(), p, nodeagent.Request{Action: ActionInventory}, nil); err != nil {
		t.Fatalf("call: %v", err)
	}
	if !strings.Contains(proc.input(), `"root":"`+p.Root+`"`) {
		t.Fatalf("the registered root did not travel with the request: %q", proc.input())
	}

	before := len(fake.calls())
	_, err := m.Call(context.Background(), p, nodeagent.Request{Action: ActionInventory, Root: "/etc"}, nil)
	if err == nil {
		t.Fatal("a request naming another root was sent")
	}
	if len(fake.calls()) != before {
		t.Fatal("a process was started for a refused request")
	}
}

// TestCallRefusesWhatItWasNotToldToRun: an action outside the five and a profile
// that was never registered are refused before a process exists: this ssh client
// is never a general purpose remote shell.
func TestCallRefusesWhatItWasNotToldToRun(t *testing.T) {
	m, fake, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	_, err := m.Call(context.Background(), p, nodeagent.Request{Action: "shell"}, nil)
	if err == nil || !strings.Contains(err.Error(), "不在受支持的动作之内") {
		t.Fatalf("error = %v", err)
	}
	if _, err := m.Call(context.Background(), p, nodeagent.Request{}, nil); err == nil {
		t.Fatal("an empty action was sent")
	}
	unknown := testProfile("node-z", "managed:node-z", "z.example.invalid")
	if _, err := m.Call(context.Background(), unknown, nodeagent.Request{Action: ActionInventory}, nil); err == nil {
		t.Fatal("an unregistered profile was used")
	} else if !errors.Is(err, ErrNotRegistered) {
		t.Fatalf("error = %v", err)
	}
	if len(fake.calls()) != 0 {
		t.Fatalf("a process was started for a refused request: %v", fake.remotes())
	}
}

// TestCallReportsWhatTheNodeSaid: a node that reports a failure is an answer, so
// the response comes back with the error; a node that exits non-zero or answers
// something that is not one JSON document is a failed call.
func TestCallReportsWhatTheNodeSaid(t *testing.T) {
	m, fake, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}

	// The node answers, and its answer is a refusal with a reason code.
	refusal := newScriptProc(`{"error":"digest-mismatch: 摘要是别的","code":"digest-mismatch"}`, nil)
	fake.handler = func(argv []string) (Process, error) { return refusal, nil }
	resp, err := m.Call(context.Background(), p, nodeagent.Request{Action: ActionInstall}, nil)
	if err == nil {
		t.Fatal("a reported failure came back as success")
	}
	if resp.Code != "digest-mismatch" || !strings.Contains(err.Error(), "digest-mismatch") {
		t.Fatalf("response = %+v, error = %v", resp, err)
	}

	// A non-zero exit is a failed call, and says how it ended without quoting
	// whatever the far end printed.
	failing := newScriptProc("", errors.New("exit status 255"))
	failing.stderrN, failing.stderrH = 64, "SSH 认证失败"
	fake.handler = func(argv []string) (Process, error) { return failing, nil }
	if _, err := m.Call(context.Background(), p, nodeagent.Request{Action: ActionInventory}, nil); err == nil {
		t.Fatal("a failing command came back as success")
	} else if !strings.Contains(err.Error(), "SSH 认证失败") {
		t.Fatalf("error = %v", err)
	}

	// Nothing on stdout is not an empty response.
	fake.handler = func(argv []string) (Process, error) { return newScriptProc("  \n", nil), nil }
	if _, err := m.Call(context.Background(), p, nodeagent.Request{Action: ActionInventory}, nil); err == nil {
		t.Fatal("an empty answer was accepted")
	}

	// Two documents are not one answer.
	fake.handler = func(argv []string) (Process, error) {
		return newScriptProc(`{"os":"linux"}{"os":"darwin"}`, nil), nil
	}
	if _, err := m.Call(context.Background(), p, nodeagent.Request{Action: ActionInventory}, nil); err == nil {
		t.Fatal("two JSON documents were accepted as one response")
	}
}

// TestCallStopsWhenTheContextEnds: a node that stops answering ends with the
// context rather than holding the control service.
func TestCallStopsWhenTheContextEnds(t *testing.T) {
	m, fake, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	said := make(chan struct{})
	fake.handler = func(argv []string) (Process, error) { return newBlockingProc(said), nil }
	go func() {
		// Cancel only once the call really reached the process.
		<-said
		cancel()
	}()
	if _, err := m.Call(ctx, p, nodeagent.Request{Action: ActionInventory}, nil); err == nil {
		t.Fatal("a call that never answered came back as success")
	} else if !strings.Contains(err.Error(), "取消") {
		t.Fatalf("error = %v", err)
	}
}
