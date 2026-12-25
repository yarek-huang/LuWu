package nodeprobe

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/sim"
)

// Every test here is deterministic: the process the adapter would start is a
// fake one whose byte pipes are an in-memory pipe pair, so no ssh, no hc, no
// node and no configuration is ever touched.

// fakeProcess is one fake connect: the byte pipes, and a count of how often the
// adapter closed it and waited for it.
type fakeProcess struct {
	conn net.Conn

	mu     sync.Mutex
	closes int
	waits  int
	stderr []byte
	hint   string
	exit   error
}

func (p *fakeProcess) Read(b []byte) (int, error)  { return p.conn.Read(b) }
func (p *fakeProcess) Write(b []byte) (int, error) { return p.conn.Write(b) }

func (p *fakeProcess) Close() error {
	p.mu.Lock()
	p.closes++
	p.mu.Unlock()
	// Ending the process ends its ends of the pipes: the far side sees EOF and
	// a read blocked on this side returns.
	return p.conn.Close()
}

func (p *fakeProcess) Wait() error {
	p.mu.Lock()
	p.waits++
	p.mu.Unlock()
	return p.exit
}

func (p *fakeProcess) Stderr() (int, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.stderr), p.hint
}

func (p *fakeProcess) counts() (closes, waits int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closes, p.waits
}

// fakeExit is how a fake process reports an exit code.
type fakeExit struct{ code int }

func (e fakeExit) Error() string { return "exit status " + strconv.Itoa(e.code) }
func (e fakeExit) ExitCode() int { return e.code }

// fakeSSH is the launcher injected in place of the real OpenSSH client.
type fakeSSH struct {
	t *testing.T

	mu       sync.Mutex
	argvs    [][]string
	procs    []*fakeProcess
	startErr error
	// attach wires the node side of one attempt. Left nil it is the simulated
	// core of the pinned release, so the handshake really happens.
	attach func(p *fakeProcess, peer net.Conn)
}

func (f *fakeSSH) launch(argv []string) (Process, error) {
	f.mu.Lock()
	f.argvs = append(f.argvs, argv)
	startErr := f.startErr
	f.mu.Unlock()
	if startErr != nil {
		return nil, startErr
	}
	client, peer := net.Pipe()
	p := &fakeProcess{conn: client}
	f.mu.Lock()
	f.procs = append(f.procs, p)
	attach := f.attach
	f.mu.Unlock()
	switch {
	case attach != nil:
		attach(p, peer)
	default:
		go sim.NewCore().Serve(peer)
	}
	return p, nil
}

func (f *fakeSSH) started() []*fakeProcess {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*fakeProcess(nil), f.procs...)
}

func (f *fakeSSH) argvList() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]string(nil), f.argvs...)
}

// bound builds an adapter with one pre-authorised entry point and the fake
// launcher. It is the shape every test below uses.
func bound(t *testing.T, f *fakeSSH, tune func(*SSHOptions)) *SSHConnect {
	t.Helper()
	opts := SSHOptions{Start: f.launch, Attempts: 1, Backoff: time.Millisecond}
	if tune != nil {
		tune(&opts)
	}
	s := NewSSHConnect(opts)
	if err := s.Bind("ssh:box", SSHTarget{NodeID: "node-a", HostAlias: "box"}); err != nil {
		t.Fatalf("bind: %v", err)
	}
	return s
}

// awaitReclaimed waits until every process this test started has been closed and
// waited for exactly once. The close is done by whichever goroutine noticed the
// transport go away, so it is not necessarily finished by the time the caller's
// own call returns; what must never happen is a second Close or a second Wait.
func awaitReclaimed(t *testing.T, procs []*fakeProcess) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		done := true
		for i, p := range procs {
			closes, waits := p.counts()
			if closes > 1 || waits > 1 {
				t.Fatalf("process %d: closes = %d, waits = %d, want each at most once", i, closes, waits)
			}
			if closes != 1 || waits != 1 {
				done = false
			}
		}
		if done {
			return
		}
		if time.Now().After(deadline) {
			for i, p := range procs {
				closes, waits := p.counts()
				t.Fatalf("process %d was not reclaimed: closes = %d, waits = %d", i, closes, waits)
			}
		}
		time.Sleep(time.Millisecond)
	}
}

// recorder keeps every line a peer read, so a test can say what was sent.
type recorder struct {
	mu    sync.Mutex
	lines []string
}

func (r *recorder) add(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, line)
}

// methods returns the JSON-RPC method of every line received.
func (r *recorder) methods(t *testing.T) []string {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.lines))
	for _, line := range r.lines {
		var req struct {
			Method string `json:"method"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			t.Fatalf("the peer received a line that is not a request: %q", line)
		}
		out = append(out, req.Method)
	}
	return out
}

// recordInto reads everything from one attempt's peer and answers nothing, so
// the handshake can never conclude while the methods attempted stay visible.
func recordInto(peer net.Conn, r *recorder) {
	sc := bufio.NewScanner(peer)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		r.add(sc.Text())
	}
}

// recordOneThenGone reads the first request and walks away: the handshake fails
// without being cancelled, so the attempt is one that may be retried, and each
// replay stays visible.
func recordOneThenGone(peer net.Conn, r *recorder) {
	sc := bufio.NewScanner(peer)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	if sc.Scan() {
		r.add(sc.Text())
	}
	peer.Close()
}

// 验收：只有预授权绑定过的入口会被拨号，而且绑定只收一个主机别名。
func TestSSHDialsOnlyWhatAnOperatorBound(t *testing.T) {
	f := &fakeSSH{t: t}
	s := bound(t, f, nil)

	_, _, err := s.Dial(context.Background(), "ssh:nowhere", "node-a")
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want unavailable", err)
	}
	if procs := f.started(); len(procs) != 0 {
		t.Fatalf("an unbound reference started %d processes, want 0", len(procs))
	}

	// Anything that could read as a command, an option, another user or
	// another port is not a host alias binding, and a binding with no node is
	// not a binding either.
	for _, bad := range []SSHTarget{
		{NodeID: "node-a", HostAlias: ""},
		{NodeID: "node-a", HostAlias: "-oProxyCommand=touch /tmp/x"},
		{NodeID: "node-a", HostAlias: "box;id"},
		{NodeID: "node-a", HostAlias: "box hc run"},
		{NodeID: "node-a", HostAlias: "user@box"},
		{NodeID: "node-a", HostAlias: "box:2222"},
		{NodeID: "node-a", HostAlias: "box/../../etc"},
		{NodeID: "node-a", HostAlias: "box", Session: "a b"},
		{NodeID: "node-a", HostAlias: "box", Session: "--session"},
		{NodeID: "node-a", HostAlias: "box", Session: "-oProxyCommand=id"},
		{NodeID: "node-a", HostAlias: "box", Session: "scratch;id"},
		{NodeID: "node-a", HostAlias: "box", Session: "scratch\nrm -rf /"},
		{NodeID: "node-a", HostAlias: "box", Session: "$(id)"},
		{HostAlias: "box"},               // no node: an alias is not a licence
		{NodeID: "  ", HostAlias: "box"}, // and not a blank either
		{NodeID: "node a", HostAlias: "box"},
	} {
		if err := s.Bind("ssh:other", bad); err == nil {
			t.Fatalf("Bind accepted %+v", bad)
		}
	}
	if _, ok := s.target("ssh:other"); ok {
		t.Fatal("a refused binding must not be recorded")
	}
	if err := s.Bind("ssh:other", SSHTarget{NodeID: "node-b", HostAlias: "box-1.local", Session: "scratch"}); err != nil {
		t.Fatalf("a plain alias and session must bind: %v", err)
	}

	// A reference is bound once. Binding it again is refused, not an overwrite:
	// what an operator authorised must not be swapped out from under a running
	// service.
	before, _ := s.target("ssh:other")
	if err := s.Bind("ssh:other", SSHTarget{NodeID: "node-a", HostAlias: "elsewhere"}); err == nil {
		t.Fatal("binding the same reference twice must be refused, not silently overwritten")
	}
	if after, _ := s.target("ssh:other"); after != before {
		t.Fatalf("the first binding was overwritten: %+v -> %+v", before, after)
	}
}

// 验收：绑定是一个对——这条连接引用属于哪个节点。用授权给一个节点的入口去拨
// 另一个节点，一个进程都不启；没指明节点也不行。
func TestSSHDialsOnlyTheNodeItsEntryPointWasBoundTo(t *testing.T) {
	f := &fakeSSH{t: t}
	s := bound(t, f, nil)

	if _, _, err := s.Dial(context.Background(), "ssh:box", "node-b"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want unavailable for a node the reference was not bound to", err)
	}
	if _, _, err := s.Dial(context.Background(), "ssh:box", ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want unavailable when no node is named", err)
	}
	if procs := f.started(); len(procs) != 0 {
		t.Fatalf("a wrong node started %d processes, want 0", len(procs))
	}

	// The bound node still goes through, on the bound alias.
	client, _, err := s.Dial(context.Background(), "ssh:box", "node-a")
	if err != nil {
		t.Fatalf("the bound node must dial: %v", err)
	}
	started := f.started()
	if len(started) != 1 {
		t.Fatalf("processes started = %d, want 1", len(started))
	}
	if err := client.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	awaitReclaimed(t, started)
}

// 验收：argv 是固定的，主机密钥核验、非交互、不转发、不占本地端口、ServerAlive
// 断线检测都在这一份里，而且没有任何办法让它跑别的命令。
func TestSSHArgvIsFixedAndGoverned(t *testing.T) {
	want := []string{
		"ssh",
		"-T", // a byte channel, not a terminal
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "LogLevel=ERROR",
		"-o", "ConnectTimeout=5",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-o", "ForwardAgent=no",
		"-o", "ForwardX11=no",
		"-o", "ClearAllForwardings=yes",
		"-o", "PermitLocalCommand=no",
		"-o", "Tunnel=no",
		"-o", "ControlMaster=no",
		"-o", "ControlPath=none",
		"box",
		"hc", "connect",
	}
	got := sshArgv("ssh", SSHTarget{HostAlias: "box"})
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv = %q\nwant       %q", got, want)
	}

	// No forward, no local port, no prompting mode anywhere in the argv.
	for _, arg := range got {
		switch arg {
		case "-L", "-R", "-D", "-g", "-A", "-X", "-N", "-w":
			t.Fatalf("argv must not carry %q", arg)
		}
		lower := strings.ToLower(arg)
		if strings.Contains(lower, "accept-new") {
			t.Fatalf("an unknown host key must never be learned: %q", arg)
		}
		if strings.HasPrefix(arg, "StrictHostKeyChecking=") && arg != "StrictHostKeyChecking=yes" {
			t.Fatalf("host key checking must be yes, got %q", arg)
		}
		if strings.Contains(lower, "forwarding=yes") {
			t.Fatalf("argv must not enable forwarding: %q", arg)
		}
	}

	// The session is appended to the same fixed command, never in place of it.
	withSession := sshArgv("ssh", SSHTarget{HostAlias: "box", Session: "scratch"})
	tail := withSession[len(withSession)-4:]
	if strings.Join(tail, " ") != "hc connect --session scratch" {
		t.Fatalf("session argv tail = %q", tail)
	}
}

// 验收：固定协议在假进程的管道上真的握手；观测是一次访问，读完就关闭回收。
func TestSSHObservesThroughTheFakeProcessAndClosesAtTheEnd(t *testing.T) {
	f := &fakeSSH{t: t}
	s := bound(t, f, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	obs, err := s.Observe(ctx, Request{NodeID: "node-a", ConnectionRef: "ssh:box"})
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	if obs.Decision == string(runtime.Rejected) {
		t.Fatalf("decision = %s", obs.Decision)
	}
	if !obs.IdentityConfirmed || !strings.Contains(obs.RuntimeInstanceRef, "#") {
		t.Fatalf("identity = %q, confirmed = %v", obs.RuntimeInstanceRef, obs.IdentityConfirmed)
	}
	if obs.Result != "pass" {
		t.Fatalf("result = %s", obs.Result)
	}
	if obs.ConnectionRef != "ssh:box" || obs.ConnectionEpoch == "" {
		t.Fatalf("reference = %q, epoch = %q", obs.ConnectionRef, obs.ConnectionEpoch)
	}

	// One attempt, one process, closed and reclaimed exactly once.
	started := f.started()
	if len(started) != 1 {
		t.Fatalf("processes started = %d, want 1", len(started))
	}
	for i, p := range started {
		if closes, waits := p.counts(); closes != 1 || waits != 1 {
			t.Fatalf("process %d: closes = %d, waits = %d, want 1 and 1", i, closes, waits)
		}
	}
	// The argv that ran is the pinned one for the bound alias.
	argv := f.argvList()[0]
	if argv[len(argv)-2] != "hc" || argv[len(argv)-1] != "connect" {
		t.Fatalf("argv = %q", argv)
	}
}

// 验收：长会话不受握手 ctx 误杀——握手一有结论，那只 ctx 就与连接无关。
func TestSSHLongSessionSurvivesTheHandshakeContext(t *testing.T) {
	f := &fakeSSH{t: t}
	s := bound(t, f, nil)

	ctx, cancel := context.WithCancel(context.Background())
	client, _, err := s.Dial(ctx, "ssh:box", "node-a")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if client == nil {
		t.Fatal("dial must return the connection")
	}
	// The handshake is over: the caller lets its context go, as Dial's own
	// contract invites.
	cancel()
	time.Sleep(50 * time.Millisecond)

	started := f.started()
	if len(started) != 1 {
		t.Fatalf("processes started = %d, want 1", len(started))
	}
	if closes, waits := started[0].counts(); closes != 0 || waits != 0 {
		t.Fatalf("cancelling the handshake context closed the session: closes = %d, waits = %d", closes, waits)
	}
	// The session still answers after the handshake context is gone.
	readCtx, readCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer readCancel()
	if _, err := client.NodeIdentity(readCtx); err != nil {
		t.Fatalf("a long session must keep working after the handshake context: %v", err)
	}
	// Close, and only Close, ends it — once.
	if err := client.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if closes, waits := started[0].counts(); closes != 1 || waits != 1 {
		t.Fatalf("closes = %d, waits = %d, want 1 and 1", closes, waits)
	}
}

// 验收：握手没有结论时关闭回收一次——hc0123 的看门狗先关也一样。
func TestSSHHandshakeWithoutAnAnswerIsReclaimedOnce(t *testing.T) {
	f := &fakeSSH{t: t}
	f.attach = func(_ *fakeProcess, peer net.Conn) { go recordInto(peer, &recorder{}) }
	s := bound(t, f, func(o *SSHOptions) { o.Attempts = 3 })

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	at := time.Now()
	if _, _, err := s.Dial(ctx, "ssh:box", "node-a"); err == nil {
		t.Fatal("a peer that never answers must not yield a connection")
	}
	if elapsed := time.Since(at); elapsed > 3*time.Second {
		t.Fatalf("dial took %s, want a bounded wait", elapsed)
	}
	procs := f.started()
	if len(procs) == 0 {
		t.Fatal("no process was started")
	}
	for i, p := range procs {
		if closes, waits := p.counts(); closes != 1 || waits != 1 {
			t.Fatalf("process %d: closes = %d, waits = %d, want 1 and 1", i, closes, waits)
		}
	}
}

// 验收：链路这一侧消失（EOF）时每个进程都关闭回收一次，且重试次数有上限。
func TestSSHPeerThatGoesAwayIsRetriedUpToTheBound(t *testing.T) {
	f := &fakeSSH{t: t}
	f.attach = func(_ *fakeProcess, peer net.Conn) { peer.Close() }
	s := bound(t, f, func(o *SSHOptions) {
		o.Attempts = 3
		o.Backoff = time.Millisecond
	})

	if _, _, err := s.Dial(context.Background(), "ssh:box", "node-a"); err == nil {
		t.Fatal("a peer that is already gone must not yield a connection")
	}
	started := f.started()
	if len(started) != 3 {
		t.Fatalf("attempts = %d, want the bound of 3", len(started))
	}
	for i, p := range started {
		if closes, waits := p.counts(); closes != 1 || waits != 1 {
			t.Fatalf("process %d: closes = %d, waits = %d, want 1 and 1", i, closes, waits)
		}
	}
}

// 验收：节点给了答案就不重试——被拒绝（不兼容）不是链路的抖动。
func TestSSHRefusalIsNotRetried(t *testing.T) {
	f := &fakeSSH{t: t}
	f.attach = func(_ *fakeProcess, peer net.Conn) {
		// Missing a required method: the handshake concludes "rejected".
		go sim.NewCore(sim.WithoutMethods("terminal.run")).Serve(peer)
	}
	s := bound(t, f, func(o *SSHOptions) {
		o.Attempts = 3
		o.Backoff = time.Millisecond
	})

	_, snap, err := s.Dial(context.Background(), "ssh:box", "node-a")
	if !runtime.IsKind(err, runtime.ErrLuwuIncompatible) {
		t.Fatalf("err = %v, want luwu_incompatible", err)
	}
	if snap.Report.Decision != runtime.Rejected {
		t.Fatalf("decision = %s, want rejected", snap.Report.Decision)
	}
	started := f.started()
	if len(started) != 1 {
		t.Fatalf("a refusal was retried: attempts = %d, want 1", len(started))
	}
	if closes, waits := started[0].counts(); closes != 1 || waits != 1 {
		t.Fatalf("closes = %d, waits = %d, want 1 and 1", closes, waits)
	}
}

// 验收：主动取消不重试，也不留下一个跑来跑去的进程。
func TestSSHActiveCancelStopsTheAttempts(t *testing.T) {
	f := &fakeSSH{t: t}
	ctx, cancel := context.WithCancel(context.Background())
	f.attach = func(_ *fakeProcess, peer net.Conn) {
		go recordInto(peer, &recorder{})
		// A person gave up while this attempt was still being set up.
		cancel()
	}
	s := bound(t, f, func(o *SSHOptions) {
		o.Attempts = 5
		o.Backoff = time.Second
	})

	at := time.Now()
	if _, _, err := s.Dial(ctx, "ssh:box", "node-a"); err == nil {
		t.Fatal("a cancelled dial must not yield a connection")
	}
	if elapsed := time.Since(at); elapsed > 3*time.Second {
		t.Fatalf("dial took %s after the cancel, want an immediate return", elapsed)
	}
	procs := f.started()
	if len(procs) != 1 {
		t.Fatalf("a cancelled dial started %d processes, want 1", len(procs))
	}
	if closes, waits := procs[0].counts(); closes != 1 || waits != 1 {
		t.Fatalf("closes = %d, waits = %d, want 1 and 1", closes, waits)
	}
}

// 验收：已经在等退避的建连，取消就立刻收场，不把上限等完。
func TestSSHBackoffIsCancellable(t *testing.T) {
	f := &fakeSSH{t: t}
	f.attach = func(_ *fakeProcess, peer net.Conn) { peer.Close() }
	s := bound(t, f, func(o *SSHOptions) {
		o.Attempts = 4
		o.Backoff = 5 * time.Second
		o.MaxBackoff = 5 * time.Second
	})

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	at := time.Now()
	if _, _, err := s.Dial(ctx, "ssh:box", "node-a"); err == nil {
		t.Fatal("dial must fail here")
	}
	if elapsed := time.Since(at); elapsed > 2*time.Second {
		t.Fatalf("the backoff was not cancelled: dial took %s", elapsed)
	}
	if procs := f.started(); len(procs) != 1 {
		t.Fatalf("attempts = %d, want only the one that failed before the wait", len(procs))
	}
}

// 验收：重放的只有只读握手——这里没有任何派发或输入的入口。
func TestSSHRetryReplaysOnlyTheReadOnlyHandshake(t *testing.T) {
	f := &fakeSSH{t: t}
	rec := &recorder{}
	f.attach = func(_ *fakeProcess, peer net.Conn) { go recordOneThenGone(peer, rec) }
	s := bound(t, f, func(o *SSHOptions) {
		o.Attempts = 3
		o.Backoff = time.Millisecond
	})

	if _, _, err := s.Dial(context.Background(), "ssh:box", "node-a"); err == nil {
		t.Fatal("dial must fail here")
	}
	methods := rec.methods(t)
	if len(methods) == 0 {
		t.Fatal("the peer saw no request at all")
	}
	for _, m := range methods {
		if m != "hello" && m != "rpc.discover" {
			t.Fatalf("a retry sent %q: only the read-only handshake may be repeated", m)
		}
	}
	if len(methods) != 3 {
		t.Fatalf("requests seen = %d, want one per attempt", len(methods))
	}
}

// 验收：不泄露 stderr——错误里只有字节数与本包自己的说法。
func TestSSHFailureNeverQuotesStderr(t *testing.T) {
	const secret = "token=ghp_THIS_IS_A_SECRET_FROM_THE_REMOTE_LOGIN"
	f := &fakeSSH{t: t}
	f.attach = func(p *fakeProcess, peer net.Conn) {
		p.mu.Lock()
		p.stderr = []byte("Permission denied (publickey).\n" + secret + "\n")
		p.hint = classifyStderr(string(p.stderr))
		p.exit = fakeExit{code: 255}
		p.mu.Unlock()
		peer.Close()
	}
	s := bound(t, f, nil)

	_, _, err := s.Dial(context.Background(), "ssh:box", "node-a")
	if err == nil {
		t.Fatal("dial must fail here")
	}
	text := err.Error()
	if strings.Contains(text, secret) || strings.Contains(text, "ghp_") {
		t.Fatalf("the error leaked stderr: %q", text)
	}
	if !strings.Contains(text, "SSH 认证失败") {
		t.Fatalf("err = %q, want this package's own reason", text)
	}
	if !strings.Contains(text, "字节") || !strings.Contains(text, "退出码 255") {
		t.Fatalf("err = %q, want the stderr size and the exit code", text)
	}
}

// 验收：Close 幂等，Wait 只一次——多个协程同时收尾也一样。
func TestSSHCloseWaitsExactlyOnce(t *testing.T) {
	client, peer := net.Pipe()
	defer peer.Close()
	p := &fakeProcess{conn: client}
	conn := &sshConn{p: p}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := conn.Close(); err != nil {
				t.Errorf("close: %v", err)
			}
		}()
	}
	wg.Wait()
	if closes, waits := p.counts(); closes != 1 || waits != 1 {
		t.Fatalf("closes = %d, waits = %d, want 1 and 1", closes, waits)
	}
	// A write after the close fails instead of hanging.
	if _, err := conn.Write([]byte("hello\n")); err == nil {
		t.Fatal("a closed transport must refuse writes")
	}
}

// 验收：远端停止应答时 ssh 自己退出（ServerAlive），会话按不可达收场，进程只回收一次。
func TestSSHSessionEndsUnreachableWhenTheTransportGoesAway(t *testing.T) {
	f := &fakeSSH{t: t}
	var peers []net.Conn
	var peerMu sync.Mutex
	f.attach = func(_ *fakeProcess, peer net.Conn) {
		peerMu.Lock()
		peers = append(peers, peer)
		peerMu.Unlock()
		go sim.NewCore().Serve(peer)
	}
	s := bound(t, f, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, _, err := s.Dial(ctx, "ssh:box", "node-a")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	// The far end disappears: what ServerAliveCountMax reaching its limit looks
	// like from this side.
	peerMu.Lock()
	peers[0].Close()
	peerMu.Unlock()

	readCtx, readCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer readCancel()
	at := time.Now()
	if _, err := client.NodeIdentity(readCtx); err == nil {
		t.Fatal("the session must report unreachable after the transport goes away")
	} else if !runtime.IsKind(err, runtime.ErrUnreachable) {
		t.Fatalf("err = %v, want unreachable", err)
	}
	if elapsed := time.Since(at); elapsed > 3*time.Second {
		t.Fatalf("the session took %s to notice, want an immediate return", elapsed)
	}
	// The close is done by whichever goroutine noticed the transport go away,
	// so it may land just after this call returns; what matters is that it
	// happens, and exactly once.
	awaitReclaimed(t, f.started())
}

// 验收：进程本机这一侧起不来时同样不重试，也不假装有连接。
func TestSSHStartFailureIsNotRetried(t *testing.T) {
	f := &fakeSSH{t: t, startErr: errors.New("exec: \"ssh\": executable file not found in $PATH")}
	s := bound(t, f, func(o *SSHOptions) {
		o.Attempts = 3
		o.Backoff = time.Millisecond
	})
	_, _, err := s.Dial(context.Background(), "ssh:box", "node-a")
	if err == nil {
		t.Fatal("dial must fail when the client cannot start")
	}
	if !errors.Is(err, errStartFailed) {
		t.Fatalf("err = %v, want errStartFailed", err)
	}
	if procs := f.started(); len(procs) != 0 {
		t.Fatalf("processes started = %d, want 0", len(procs))
	}
}

// answerWith answers every request with one canned reply, so a node that
// refuses the handshake or garbles it is reproducible without a core.
func answerWith(peer net.Conn, reply func(id string) string) {
	sc := bufio.NewScanner(peer)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		if err := json.Unmarshal([]byte(sc.Text()), &req); err != nil {
			continue
		}
		if _, err := peer.Write([]byte(reply(string(req.ID)))); err != nil {
			return
		}
	}
}

// 验收：server.status 读不到时不无限挂起——限时到就取消并关掉底层连接，
// 进程只回收一次；身份没被节点证明，结论只能是 unknown，绝不是 pass。
func TestSSHIdentityReadIsBoundedAndNeverPassesWithoutAnIdentity(t *testing.T) {
	f := &fakeSSH{t: t}
	f.attach = func(_ *fakeProcess, peer net.Conn) {
		core := sim.NewCore()
		// The node answers the handshake and then says nothing about itself.
		core.DropNextResponse("server.status", 1)
		go core.Serve(peer)
	}
	s := bound(t, f, func(o *SSHOptions) { o.IdentityTimeout = 100 * time.Millisecond })

	// No deadline on the caller's context at all: the bound must come from the
	// adapter, not from whoever asked.
	at := time.Now()
	obs, err := s.Observe(context.Background(), Request{ConnectionRef: "ssh:box", NodeID: "node-a"})
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	if elapsed := time.Since(at); elapsed > 3*time.Second {
		t.Fatalf("the identity read was not bounded: observe took %s", elapsed)
	}
	if obs.IdentityConfirmed || obs.RuntimeInstanceRef != "" {
		t.Fatalf("identity = %q, confirmed = %v, want neither", obs.RuntimeInstanceRef, obs.IdentityConfirmed)
	}
	if obs.Result != "unknown" {
		t.Fatalf("result = %q, want unknown: an identity the node did not prove is not a pass", obs.Result)
	}
	// The connection was cut to release the stuck read, and the process was
	// closed and waited for exactly once.
	started := f.started()
	if len(started) != 1 {
		t.Fatalf("processes started = %d, want 1", len(started))
	}
	awaitReclaimed(t, started)
}

// 验收：ssh 自己说清原因的那些失败是答案，不是链路抖动——不重试。
func TestSSHDefinitiveStderrIsNotRetried(t *testing.T) {
	for _, tc := range []struct{ name, stderr, want string }{
		{"auth", "Permission denied (publickey).\n", "SSH 认证失败"},
		{"hostkey", "Host key verification failed.\n", "主机密钥未通过核验"},
		{"hostkey changed", "REMOTE HOST IDENTIFICATION HAS CHANGED!\n", "主机密钥与已记录的不一致"},
		{"unknown alias", "ssh: Could not resolve hostname box: nodename nor servname\n", "SSH 不认识这个主机别名"},
		{"no hc", "zsh:1: command not found: hc\n", "节点上没有 hc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeSSH{t: t}
			f.attach = func(p *fakeProcess, peer net.Conn) {
				p.mu.Lock()
				p.stderr = []byte(tc.stderr)
				p.hint = classifyStderr(string(p.stderr))
				p.exit = fakeExit{code: 255}
				p.mu.Unlock()
				peer.Close()
			}
			s := bound(t, f, func(o *SSHOptions) {
				o.Attempts = 3
				o.Backoff = time.Millisecond
			})

			_, _, err := s.Dial(context.Background(), "ssh:box", "node-a")
			if err == nil {
				t.Fatal("dial must fail here")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %q, want this package's own reason %q", err, tc.want)
			}
			started := f.started()
			if len(started) != 1 {
				t.Fatalf("a definitive reason was retried: attempts = %d, want 1", len(started))
			}
			awaitReclaimed(t, started)
		})
	}
}

// 验收：节点已经答了话——明确拒绝或解不开的载荷——都不重试。
func TestSSHAnAnswerFromTheNodeIsNotRetried(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply func(id string) string
	}{
		{"explicit rpc rejection", func(id string) string {
			return `{"jsonrpc":"2.0","id":` + id +
				`,"error":{"code":-32602,"message":"hello refused","data":{"kind":"invalid_params"}}}` + "\n"
		}},
		{"payload that does not decode", func(id string) string {
			return `{"jsonrpc":"2.0","id":` + id + `,"result":"not-an-object"}` + "\n"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeSSH{t: t}
			f.attach = func(_ *fakeProcess, peer net.Conn) { go answerWith(peer, tc.reply) }
			s := bound(t, f, func(o *SSHOptions) {
				o.Attempts = 3
				o.Backoff = time.Millisecond
			})

			_, _, err := s.Dial(context.Background(), "ssh:box", "node-a")
			if err == nil {
				t.Fatal("dial must fail here")
			}
			started := f.started()
			if len(started) != 1 {
				t.Fatalf("an answer from the node was retried: attempts = %d, want 1", len(started))
			}
			awaitReclaimed(t, started)
		})
	}
}

// 验收：三个结论只有一处判定——拒绝压过一切，身份未确认是 unknown，两样都成立才是 pass。
func TestSSHObservationResultNeverPassesWithoutAnIdentity(t *testing.T) {
	for _, tc := range []struct {
		decision string
		identity bool
		want     string
	}{
		{string(runtime.Compatible), true, "pass"},
		{string(runtime.Degraded), true, "pass"},
		{string(runtime.Compatible), false, "unknown"},
		{string(runtime.Degraded), false, "unknown"},
		{string(runtime.Rejected), true, "blocked"},
		{string(runtime.Rejected), false, "blocked"},
		{"", false, "unknown"},
		{"", true, "pass"},
	} {
		if got := observationResult(tc.decision, tc.identity); got != tc.want {
			t.Fatalf("observationResult(%q, %v) = %q, want %q", tc.decision, tc.identity, got, tc.want)
		}
	}
}

// 验收：取消在动手之前就到，一个进程都不启。
func TestSSHPreCancelledContextStartsNothing(t *testing.T) {
	f := &fakeSSH{t: t}
	s := bound(t, f, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, _, err := s.Dial(ctx, "ssh:box", "node-a")
	if !errors.Is(err, ErrUnavailable) || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want unavailable wrapping the cancel", err)
	}
	if procs := f.started(); len(procs) != 0 {
		t.Fatalf("processes started = %d, want 0", len(procs))
	}
}
