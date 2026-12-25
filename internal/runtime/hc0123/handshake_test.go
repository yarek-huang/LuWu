package hc0123

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
)

// 本文件是握手的确定性管道测试：全部走 net.Pipe，没有任何真实网络、真实 core
// 或真实进程。对端是一个最小的固定发行版应答器，可以停在任何一步（不读、答一半、
// 干脆不答、直接关），用来复现阻塞写、阻塞读与断线。

// countingTransport 包住底层传输，记录读、写与关的次数：
// “取消时一个字节都不读写”与“超时时关闭底层传输”都是可观察的事实，不靠猜。
// 读在调用底层之前计数——阻塞在读上的实现同样要暴露出来。
type countingTransport struct {
	tr io.ReadWriteCloser

	mu      sync.Mutex
	reads   int
	read    int
	writes  int
	written int
	closes  int
}

func newCountingTransport(tr io.ReadWriteCloser) *countingTransport {
	return &countingTransport{tr: tr}
}

func (t *countingTransport) Read(p []byte) (int, error) {
	t.mu.Lock()
	t.reads++
	t.mu.Unlock()
	n, err := t.tr.Read(p)
	t.mu.Lock()
	t.read += n
	t.mu.Unlock()
	return n, err
}

func (t *countingTransport) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.writes++
	t.written += len(p)
	t.mu.Unlock()
	return t.tr.Write(p)
}

func (t *countingTransport) Close() error {
	t.mu.Lock()
	t.closes++
	t.mu.Unlock()
	return t.tr.Close()
}

func (t *countingTransport) counts() (writes, written, closes int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.writes, t.written, t.closes
}

// readCounts 返回读的次数与字节数：读循环没有启动时两者都必须是 0。
func (t *countingTransport) readCounts() (reads, read int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.reads, t.read
}

// coreMode 决定管道对端怎么扮演 core。
type coreMode int

const (
	// coreAnswer 正常应答：plain 握手加 framed 请求。
	coreAnswer coreMode = iota
	// coreSilent 读走握手但永不回答：客户端会阻塞在等响应上。
	coreSilent
	// coreNoRead 连读都不读：客户端连握手都写不出去。
	coreNoRead
)

// pipeCore 是确定性管道对端，按固定发行版 v0.1.23 的最小集合应答。
type pipeCore struct {
	t  *testing.T
	tr io.ReadWriteCloser

	hello   map[string]json.RawMessage
	results map[string]string
	stalled map[string]bool
	quit    chan struct{}
	gone    chan struct{}
	stallMu sync.Mutex
	// patch 可以改写握手结果：用来复现被拒绝的代际、缺方法的对端等。
	patch    func(result map[string]json.RawMessage)
	failures []error
	failMu   sync.Mutex
}

func newPipeCore(t *testing.T, tr io.ReadWriteCloser) *pipeCore {
	t.Helper()
	sample := strings.Split(strings.TrimSpace(string(readSample(t, "handshake.jsonl"))), "\n")
	if len(sample) != 2 {
		t.Fatalf("handshake sample lines = %d", len(sample))
	}
	var hello map[string]json.RawMessage
	if err := json.Unmarshal([]byte(sample[1]), &hello); err != nil {
		t.Fatalf("handshake sample: %v", err)
	}
	return &pipeCore{
		t:     t,
		tr:    tr,
		hello: hello,
		results: map[string]string{
			methodRPCDiscover:     `{"openrpc":"1.2.1","info":{"title":"hc","version":"0.1.23"}}`,
			methodServerStatus:    `{"core":{"id":"7d1f0f5a9c2b4e01","name":"dev-mac"},"version":"0.1.23","pid":4242,"uptime_ms":1500,"holder":{"pid":5150,"instance":"holder-1","current":true,"terminals":1}}`,
			methodTerminalGet:     `{"address":"t7","state":"live","argv":["claude"],"cwd":"/work","created_ms":1000,"screen":"exact"}`,
			methodEventsSubscribe: `{"seq":3,"terminals":[],"channel":7}`,
			methodTerminalAttach:  `{"channel":9,"terminal":{"address":"t7","state":"live","created_ms":1000,"screen":"exact"},"resize_notifications":true,"automatic_input":true}`,
		},
		stalled: map[string]bool{},
		quit:    make(chan struct{}),
		gone:    make(chan struct{}),
	}
}

// stall 让某个方法只被读走、永不回答，用来复现“请求悬在那里”。
func (p *pipeCore) stall(method string) {
	p.stallMu.Lock()
	p.stalled[method] = true
	p.stallMu.Unlock()
}

// patchHello 改写握手结果里的字段，模拟不同代际或缺少必需方法的对端。
func (p *pipeCore) patchHello(patch func(result map[string]json.RawMessage)) {
	p.patch = patch
}

func (p *pipeCore) serve(mode coreMode) {
	go func() {
		defer close(p.gone)
		r := bufio.NewReaderSize(p.tr, 64*1024)
		if mode == coreNoRead {
			// 一个字节都不读：客户端的写会一直阻塞到对端关闭。
			<-p.quit
			return
		}
		line, err := r.ReadBytes('\n')
		if err != nil {
			p.noteFailure(err)
			return
		}
		if mode == coreSilent {
			// 握手读到了，但永不回答。
			<-p.quit
			return
		}
		if _, err := p.tr.Write(p.helloReply(line)); err != nil {
			p.noteFailure(err)
			return
		}
		// 握手之后连接切到 framed 模式。
		for {
			f, err := ReadFrame(r)
			if err != nil {
				p.noteFailure(err)
				return
			}
			if f.Channel != ChannelJSONRPC || f.Kind != KindData {
				continue
			}
			payload, ok := p.answer(f.Payload)
			if !ok {
				continue
			}
			frame, err := EncodeFrame(Frame{Channel: ChannelJSONRPC, Kind: KindData, Payload: payload})
			if err != nil {
				p.noteFailure(err)
				return
			}
			if _, err := p.tr.Write(frame); err != nil {
				p.noteFailure(err)
				return
			}
		}
	}()
}

// helloReply 用归档样例做握手响应，只把 id 换成请求里的 id。
func (p *pipeCore) helloReply(line []byte) []byte {
	var req struct {
		ID json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal(line, &req); err != nil || len(req.ID) == 0 {
		p.noteFailure(errors.New("hello request without id"))
		return []byte("{}\n")
	}
	result := map[string]json.RawMessage{}
	if raw, ok := p.hello["result"]; ok {
		if err := json.Unmarshal(raw, &result); err != nil {
			p.noteFailure(err)
			return []byte("{}\n")
		}
	}
	if p.patch != nil {
		p.patch(result)
	}
	resultRaw, err := json.Marshal(result)
	if err != nil {
		p.noteFailure(err)
		return []byte("{}\n")
	}
	out := map[string]json.RawMessage{}
	for k, v := range p.hello {
		out[k] = v
	}
	out["id"] = req.ID
	out["result"] = resultRaw
	raw, err := json.Marshal(out)
	if err != nil {
		p.noteFailure(err)
		return []byte("{}\n")
	}
	return append(raw, '\n')
}

// answer 按方法名返回一条响应。没有结果的方法回 JSON-RPC 错误，
// 而不是留一个永远不会回答的请求。
func (p *pipeCore) answer(payload []byte) ([]byte, bool) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, false
	}
	p.stallMu.Lock()
	stalled := p.stalled[req.Method]
	p.stallMu.Unlock()
	if stalled {
		return nil, false
	}
	resp := map[string]json.RawMessage{}
	resp["jsonrpc"] = json.RawMessage(`"2.0"`)
	resp["id"] = req.ID
	if result, ok := p.results[req.Method]; ok {
		resp["result"] = json.RawMessage(result)
	} else {
		resp["error"] = json.RawMessage(`{"code":-32601,"message":"method not found","data":{"kind":"not_found"}}`)
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		p.noteFailure(err)
		return nil, false
	}
	return append(raw, '\n'), true
}

func (p *pipeCore) noteFailure(err error) {
	p.failMu.Lock()
	p.failures = append(p.failures, err)
	p.failMu.Unlock()
}

func (p *pipeCore) failuresSnapshot() []error {
	p.failMu.Lock()
	defer p.failMu.Unlock()
	return append([]error(nil), p.failures...)
}

// shutdown 结束对端协程。它不假设对端还在跑：coreNoRead 一直等 quit。
func (p *pipeCore) shutdown() {
	select {
	case <-p.quit:
	default:
		close(p.quit)
	}
	_ = p.tr.Close()
	<-p.gone
}

// pendingCount 返回还在等响应的请求数（测试用：确认关闭时一个都不留）。
func (c *Client) pendingCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pending)
}

// closedState 报告连接是否已经关闭。
func (c *Client) closedState() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// waitFor 轮询一个条件，只用于等待“某件事已经发生”，从不依赖固定的睡眠时长。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// dialPipe 搭一条管道：返回客户端这一侧（带计数包装）、对端与对端应答器。
func dialPipe(t *testing.T, mode coreMode) (*countingTransport, *pipeCore) {
	t.Helper()
	clientSide, coreSide := net.Pipe()
	tr := newCountingTransport(clientSide)
	core := newPipeCore(t, coreSide)
	core.serve(mode)
	t.Cleanup(func() {
		core.shutdown()
		_ = tr.Close()
	})
	return tr, core
}

// 验收：握手上限是独立的一段时限，叠加在调用方的 ctx 上，两者取更短的。
func TestHandshakeContextPrefersTheShorterDeadline(t *testing.T) {
	if HandshakeTimeout <= 0 || HandshakeTimeout > 30*time.Second {
		t.Fatalf("HandshakeTimeout = %s, want a sane default", HandshakeTimeout)
	}

	// 调用方没有期限时用握手的默认上限。
	hsCtx, cancel := handshakeContext(context.Background(), HandshakeTimeout)
	defer cancel()
	dl, ok := hsCtx.Deadline()
	if !ok {
		t.Fatal("handshake context must carry a deadline")
	}
	if left := time.Until(dl); left <= 0 || left > HandshakeTimeout || left < HandshakeTimeout-2*time.Second {
		t.Fatalf("handshake deadline in %s, want about %s", left, HandshakeTimeout)
	}

	// 调用方的 ctx 更短：用更短的，不能因为独立上限把等待拉长。
	short, cancelShort := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancelShort()
	shortCtx, cancelShortCtx := handshakeContext(short, HandshakeTimeout)
	defer cancelShortCtx()
	got, _ := shortCtx.Deadline()
	want, _ := short.Deadline()
	if !got.Equal(want) {
		t.Fatalf("handshake deadline = %v, want the caller's shorter %v", got, want)
	}

	// limit <= 0 落回默认上限，不会变成“无期限”。
	zeroCtx, cancelZero := handshakeContext(context.Background(), 0)
	defer cancelZero()
	if _, ok := zeroCtx.Deadline(); !ok {
		t.Fatal("a non-positive limit must fall back to HandshakeTimeout")
	}
}

// 验收：对端只读不答时，握手的独立上限让 Dial 返回，并关闭底层传输解除阻塞的读。
func TestDialDeadlineClosesTransportWhenResponseNeverArrives(t *testing.T) {
	tr, core := dialPipe(t, coreSilent)

	start := time.Now()
	client, snap, err := dial(context.Background(), "node-a", tr, 40*time.Millisecond)
	if !runtime.IsKind(err, runtime.ErrLuwuTimeout) {
		t.Fatalf("err = %v, want luwu_timeout", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Dial took %s, want it bounded by the handshake limit", elapsed)
	}
	if client == nil {
		t.Fatal("Dial must return the client for diagnosis")
	}
	var luwu *runtime.Error
	if !errors.As(err, &luwu) {
		t.Fatalf("err = %T, want *runtime.Error", err)
	}
	// 调用方的 ctx 没有到期：原因必须指向握手的独立上限，而不是调用方超时。
	if luwu.Cause == nil || !strings.Contains(luwu.Cause.Error(), "handshake did not finish") {
		t.Fatalf("cause = %v, want the handshake limit named", luwu.Cause)
	}
	if snap.Node != "node-a" {
		t.Fatalf("snapshot node = %q", snap.Node)
	}
	// 底层传输被关掉了：这是解除阻塞读的唯一办法。
	if _, _, closes := tr.counts(); closes != 1 {
		t.Fatalf("transport closes = %d, want 1", closes)
	}
	if !client.closedState() {
		t.Fatal("a timed out handshake must leave the connection closed")
	}
	if n := client.pendingCount(); n != 0 {
		t.Fatalf("pending = %d, want 0 after a timed out handshake", n)
	}
	// 再关一次是幂等的，不会重复关传输。
	if err := client.Close(); err != nil {
		t.Fatalf("Close after a timed out handshake: %v", err)
	}
	if _, _, closes := tr.counts(); closes != 1 {
		t.Fatalf("transport closes = %d after Close, want 1", closes)
	}
	if errs := core.failuresSnapshot(); len(errs) != 0 {
		t.Fatalf("peer failures = %v", errs)
	}
}

// 验收：调用方的 ctx 更短时按调用方的时限返回，分类仍是超时。
func TestDialRespectsShorterCallerContext(t *testing.T) {
	tr, _ := dialPipe(t, coreSilent)

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, _, err := dial(ctx, "node-a", tr, 30*time.Second)
	if !runtime.IsKind(err, runtime.ErrLuwuTimeout) {
		t.Fatalf("err = %v, want luwu_timeout", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Dial took %s, want it bounded by the caller's ctx", elapsed)
	}
	var luwu *runtime.Error
	if !errors.As(err, &luwu) {
		t.Fatalf("err = %T, want *runtime.Error", err)
	}
	if !errors.Is(luwu.Cause, context.DeadlineExceeded) {
		t.Fatalf("cause = %v, want the caller's deadline", luwu.Cause)
	}
	if _, _, closes := tr.counts(); closes != 1 {
		t.Fatalf("transport closes = %d, want 1", closes)
	}
}

// 验收：对端连读都不读时握手会阻塞在写上，独立上限仍能让 Dial 返回并关闭传输。
func TestDialDeadlineUnblocksABlockingWrite(t *testing.T) {
	tr, _ := dialPipe(t, coreNoRead)

	start := time.Now()
	client, _, err := dial(context.Background(), "node-a", tr, 40*time.Millisecond)
	if !runtime.IsKind(err, runtime.ErrLuwuTimeout) {
		t.Fatalf("err = %v, want luwu_timeout", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Dial took %s, want the blocked write released by the handshake limit", elapsed)
	}
	writes, written, closes := tr.counts()
	if writes != 1 || written == 0 {
		t.Fatalf("writes = %d (%d bytes), want exactly one hello attempt", writes, written)
	}
	if closes != 1 {
		t.Fatalf("transport closes = %d, want 1", closes)
	}
	if !client.closedState() {
		t.Fatal("connection must be closed after the write timed out")
	}
}

// 验收：预取消的 ctx 一个字节都不读写，也不关底层传输；返回的连接按本地逻辑关闭收拢。
func TestDialPreCanceledReadsAndWritesNothing(t *testing.T) {
	tr, core := dialPipe(t, coreAnswer)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	client, snap, err := dial(ctx, "node-a", tr, 30*time.Second)
	if !runtime.IsKind(err, runtime.ErrLuwuTimeout) {
		t.Fatalf("err = %v, want luwu_timeout", err)
	}
	if snap.Node != "node-a" {
		t.Fatalf("snapshot node = %q", snap.Node)
	}
	if client == nil {
		t.Fatal("Dial must return the client for diagnosis")
	}
	// 检查必须在启动读循环之前：没有读者，传输的读端也一次都不该被碰。
	// 稍等一下再看，是为了让“偷偷起了个读者”的实现暴露出来。
	time.Sleep(50 * time.Millisecond)
	if writes, written, closes := tr.counts(); writes != 0 || written != 0 || closes != 0 {
		t.Fatalf("writes = %d (%d bytes), closes = %d, want none", writes, written, closes)
	}
	if reads, read := tr.readCounts(); reads != 0 || read != 0 {
		t.Fatalf("reads = %d (%d bytes), want none", reads, read)
	}
	// 没有读者就没有能应答的调用：连接在本地已经关掉（不是靠关传输）。
	if !client.closedState() {
		t.Fatal("a pre-canceled dial must leave the connection locally closed")
	}
	if n := client.pendingCount(); n != 0 {
		t.Fatalf("pending = %d, want 0", n)
	}
	// 传输的所有权没有转移：本包不关它，Close 在这里是幂等的空操作。
	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, _, closes := tr.counts(); closes != 0 {
		t.Fatalf("transport closes = %d, want 0: the transport stays with the caller", closes)
	}
	if errs := core.failuresSnapshot(); len(errs) != 0 {
		t.Fatalf("peer failures = %v", errs)
	}
}

// 验收：预取消之后返回的连接不能再承载后续 RPC——没有读者，任何调用都必须立刻
// 按不可达返回，既不挂在调用方自己的时限上，也不往上游写一个字节。
func TestPreCanceledClientRejectsLaterCallsWithoutBlocking(t *testing.T) {
	tr, _ := dialPipe(t, coreAnswer)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	client, _, err := dial(ctx, "node-a", tr, 30*time.Second)
	if !runtime.IsKind(err, runtime.ErrLuwuTimeout) {
		t.Fatalf("err = %v, want luwu_timeout", err)
	}

	// 三个 Background 调用（普通请求、启动、订阅）：都没有时限，实现若还允许发请求，
	// 这里就会一直挂着。
	results := make(chan error, 3)
	go func() {
		_, err := client.GetTerminal(context.Background(), runtime.TerminalRef{Address: "t7"})
		results <- err
	}()
	go func() {
		_, err := client.StartOnce(context.Background(), runtime.StartRequest{Argv: []string{"claude"}})
		results <- err
	}()
	go func() {
		_, err := client.SubscribeSnapshot(context.Background(), runtime.SubscribeRequest{Node: "node-a"})
		results <- err
	}()

	for i := 0; i < 3; i++ {
		select {
		case err := <-results:
			if !runtime.IsKind(err, runtime.ErrUnreachable) {
				t.Fatalf("call err = %v, want unreachable from a locally closed connection", err)
			}
			// 原因仍是握手那一次的超时：调用方看得出这台节点为什么不可用。
			var luwu *runtime.Error
			if !errors.As(err, &luwu) {
				t.Fatalf("err = %T, want *runtime.Error", err)
			}
			if !runtime.IsKind(luwu.Cause, runtime.ErrLuwuTimeout) {
				t.Fatalf("cause = %v, want the handshake timeout", luwu.Cause)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("a call on a pre-canceled connection blocked instead of failing")
		}
	}

	// 没有读者的连接不往上游发任何东西：不写，也不读。
	if writes, written, _ := tr.counts(); writes != 0 || written != 0 {
		t.Fatalf("writes = %d (%d bytes), want none", writes, written)
	}
	if reads, read := tr.readCounts(); reads != 0 || read != 0 {
		t.Fatalf("reads = %d (%d bytes), want none", reads, read)
	}
	if n := client.pendingCount(); n != 0 {
		t.Fatalf("pending = %d, want 0", n)
	}
}

// 验收：握手成功后，握手定时器不得再关这条连接——哪怕它随后就到期。
func TestSuccessfulHandshakeIsNotClosedByTheHandshakeTimer(t *testing.T) {
	tr, _ := dialPipe(t, coreAnswer)

	client, snap, err := dial(context.Background(), "node-a", tr, 40*time.Millisecond)
	if err != nil {
		t.Fatalf("dial: %v (report=%+v)", err, snap.Report)
	}
	if snap.Report.Decision == runtime.Rejected {
		t.Fatalf("decision = %s", snap.Report.Decision)
	}

	// 等过握手上限，看连接有没有被那个定时器关掉。
	time.Sleep(150 * time.Millisecond)
	if _, _, closes := tr.counts(); closes != 0 {
		t.Fatalf("transport closes = %d after the handshake limit, want 0", closes)
	}
	if client.closedState() {
		t.Fatal("a successful handshake must survive the handshake timer")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	rec, err := client.GetTerminal(ctx, runtime.TerminalRef{Address: "t7"})
	if err != nil {
		t.Fatalf("GetTerminal after the handshake limit: %v", err)
	}
	if rec.Address != "t7" || rec.State != runtime.TerminalLive {
		t.Fatalf("record = %+v", rec)
	}
	if n := client.pendingCount(); n != 0 {
		t.Fatalf("pending = %d, want 0", n)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// 验收：并发 Close 只关一次底层传输，且都幂等。
func TestConcurrentCloseShutsDownExactlyOnce(t *testing.T) {
	tr, _ := dialPipe(t, coreAnswer)

	client, _, err := dial(context.Background(), "node-a", tr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	const closers = 8
	var wg sync.WaitGroup
	errs := make(chan error, closers)
	start := make(chan struct{})
	for i := 0; i < closers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- client.Close()
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	}
	if _, _, closes := tr.counts(); closes != 1 {
		t.Fatalf("transport closes = %d, want 1", closes)
	}
	if n := client.pendingCount(); n != 0 {
		t.Fatalf("pending = %d, want 0", n)
	}
	// 关闭后不再发新请求，且失败分类仍是不可达。
	writesBefore, _, _ := tr.counts()
	_, err = client.GetTerminal(context.Background(), runtime.TerminalRef{Address: "t7"})
	if !runtime.IsKind(err, runtime.ErrUnreachable) {
		t.Fatalf("err = %v, want unreachable after Close", err)
	}
	if writesAfter, _, _ := tr.counts(); writesAfter != writesBefore {
		t.Fatalf("writes = %d, want %d: a closed connection must not write", writesAfter, writesBefore)
	}
}

// 验收：关闭（主动或断线）都释放 pending、唤醒订阅与流，不等调用方自己的时限。
func TestCloseReleasesPendingAndWakesSubscribers(t *testing.T) {
	tr, core := dialPipe(t, coreAnswer)
	core.stall(methodTerminalList)

	client, _, err := dial(context.Background(), "node-a", tr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	// 一条永远等不到回答的请求。
	callErr := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, err := client.ListIncludingFinished(ctx, runtime.ListRequest{Node: "node-a"})
		callErr <- err
	}()
	waitFor(t, "the stalled request to be pending", func() bool { return client.pendingCount() == 1 })

	// 一个订阅与一条附加流。
	subCtx, cancelSub := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelSub()
	sub, err := client.SubscribeSnapshot(subCtx, runtime.SubscribeRequest{Node: "node-a"})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	nextErr := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, err := sub.Next(ctx)
		nextErr <- err
	}()

	attachCtx, cancelAttach := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelAttach()
	session, err := client.AttachObserved(attachCtx, runtime.AttachRequest{Terminal: "t7"})
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	readErr := make(chan error, 1)
	go func() {
		buf := make([]byte, 64)
		for {
			if _, err := session.Read(buf); err != nil {
				readErr <- err
				return
			}
		}
	}()
	time.Sleep(10 * time.Millisecond)

	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// 三个等待方都必须在极短时间内被唤醒，而不是等满 30 秒。
	short := time.After(3 * time.Second)
	select {
	case err := <-callErr:
		if !runtime.IsKind(err, runtime.ErrUnreachable) {
			t.Fatalf("pending call err = %v, want unreachable", err)
		}
	case <-short:
		t.Fatal("the pending request was not released by Close")
	}
	select {
	case err := <-nextErr:
		if !runtime.IsKind(err, runtime.ErrUnreachable) {
			t.Fatalf("Next err = %v, want unreachable", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Next was not woken by Close")
	}
	select {
	case err := <-readErr:
		if err == nil {
			t.Fatal("Read must report the closed stream")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Read was not woken by Close")
	}
	if n := client.pendingCount(); n != 0 {
		t.Fatalf("pending = %d, want 0", n)
	}

	// 订阅上再等一次：已经结束的订阅立刻返回，不再阻塞。
	if _, err := sub.Next(context.Background()); !runtime.IsKind(err, runtime.ErrUnreachable) {
		t.Fatalf("Next after close = %v, want unreachable", err)
	}
	if err := sub.Close(); err != nil {
		t.Fatalf("subscription Close: %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close again: %v", err)
	}
	if _, _, closes := tr.counts(); closes != 1 {
		t.Fatalf("transport closes = %d, want 1", closes)
	}
}

// 验收：读循环的失败与主动关闭走同一条关闭路径，两者并发也幂等。
func TestReadLoopFailureUsesTheSameShutdownPath(t *testing.T) {
	tr, core := dialPipe(t, coreAnswer)
	core.stall(methodTerminalList)

	client, _, err := dial(context.Background(), "node-a", tr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	callErr := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, err := client.ListIncludingFinished(ctx, runtime.ListRequest{Node: "node-a"})
		callErr <- err
	}()
	waitFor(t, "the stalled request to be pending", func() bool { return client.pendingCount() == 1 })

	// 对端直接消失：读循环失败，等待方必须立刻拿到结果。
	_ = core.tr.Close()

	select {
	case err := <-callErr:
		if !runtime.IsKind(err, runtime.ErrUnreachable) {
			t.Fatalf("pending call err = %v, want unreachable", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the pending request was not released by the read loop failure")
	}
	waitFor(t, "the connection to be marked closed", client.closedState)
	if n := client.pendingCount(); n != 0 {
		t.Fatalf("pending = %d, want 0", n)
	}
	// 之后主动关闭不重复关传输。
	if err := client.Close(); err != nil {
		t.Fatalf("Close after a read loop failure: %v", err)
	}
	if _, _, closes := tr.counts(); closes != 1 {
		t.Fatalf("transport closes = %d, want 1", closes)
	}
}

// 验收：先主动关闭、后断线时，读循环的失败不会重复关闭或唤醒任何东西。
func TestCloseBeforePeerDisappearsIsIdempotent(t *testing.T) {
	tr, core := dialPipe(t, coreAnswer)

	client, _, err := dial(context.Background(), "node-a", tr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// 对端此后再关一次：读循环的失败必须是无操作。
	_ = core.tr.Close()
	time.Sleep(50 * time.Millisecond)

	if _, _, closes := tr.counts(); closes != 1 {
		t.Fatalf("transport closes = %d, want 1", closes)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close again: %v", err)
	}
	if n := client.pendingCount(); n != 0 {
		t.Fatalf("pending = %d, want 0", n)
	}
}

// handshakeStateOf 报告握手阶段的状态（测试用：确认看门狗与成功路径的互斥结果）。
func (c *Client) handshakeStateOf() handshakeState {
	c.hsMu.Lock()
	defer c.hsMu.Unlock()
	return c.hs
}

// 验收：握手被拒绝时连接仍然可用——诊断要用它，本票不改这条契约。
func TestRejectedHandshakeKeepsTheConnectionUsable(t *testing.T) {
	tr, core := dialPipe(t, coreAnswer)
	core.patchHello(func(result map[string]json.RawMessage) {
		// 缺必需方法：结论是被拒绝，而不是超时。
		result["methods"] = json.RawMessage(`["hello","rpc.discover","server.status"]`)
	})

	client, snap, err := dial(context.Background(), "node-a", tr, 3*time.Second)
	if !runtime.IsKind(err, runtime.ErrLuwuIncompatible) {
		t.Fatalf("err = %v, want luwu_incompatible", err)
	}
	if snap.Report.Decision != runtime.Rejected {
		t.Fatalf("decision = %s", snap.Report.Decision)
	}
	if len(snap.Report.MissingMethods) == 0 {
		t.Fatal("missing methods must be recorded in the snapshot")
	}
	if client == nil {
		t.Fatal("Dial must return the client on a rejection")
	}
	// 拒绝不是超时：没有请求被卡住，连接留给调用方继续取证，由它自己关闭。
	if _, _, closes := tr.counts(); closes != 0 {
		t.Fatalf("transport closes = %d, want 0 on a rejection", closes)
	}
	if client.closedState() {
		t.Fatal("a rejection must not close the connection")
	}
	if got := client.handshakeStateOf(); got != hsSettled {
		t.Fatalf("handshake state = %v, want settled", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := client.GetTerminal(ctx, runtime.TerminalRef{Address: "t7"}); err != nil {
		t.Fatalf("the connection must still answer after a rejection: %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, _, closes := tr.counts(); closes != 1 {
		t.Fatalf("transport closes = %d, want 1", closes)
	}
}

// 验收：传输已经不在时握手按不可达返回，不挂在那里等满时限。
func TestDialReportsUnreachableWhenTheTransportIsGone(t *testing.T) {
	clientSide, coreSide := net.Pipe()
	tr := newCountingTransport(clientSide)
	// 对端一开始就没了。
	_ = coreSide.Close()
	t.Cleanup(func() { _ = tr.Close() })

	start := time.Now()
	client, _, err := dial(context.Background(), "node-a", tr, 30*time.Second)
	if !runtime.IsKind(err, runtime.ErrUnreachable) {
		t.Fatalf("err = %v, want unreachable", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Dial took %s, want an immediate conclusion", elapsed)
	}
	if client == nil {
		t.Fatal("Dial must return the client for diagnosis")
	}
	waitFor(t, "the connection to be marked closed", client.closedState)
	if n := client.pendingCount(); n != 0 {
		t.Fatalf("pending = %d, want 0", n)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, _, closes := tr.counts(); closes != 1 {
		t.Fatalf("transport closes = %d, want 1", closes)
	}
}

// 验收：并发调用与关闭同时在飞时不死锁、不重复关闭，所有等待方都返回。
func TestConcurrentCallsAndCloseDoNotDeadlock(t *testing.T) {
	tr, core := dialPipe(t, coreAnswer)
	core.stall(methodTerminalList)
	core.stall(methodServerStatus)

	client, _, err := dial(context.Background(), "node-a", tr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	const callers = 8
	var wg sync.WaitGroup
	results := make(chan error, callers+1)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if i%2 == 0 {
				_, err := client.ListIncludingFinished(ctx, runtime.ListRequest{Node: "node-a"})
				results <- err
				return
			}
			_, err := client.NodeIdentity(ctx)
			results <- err
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(20 * time.Millisecond)
		results <- client.Close()
	}()

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("calls and Close deadlocked")
	}
	close(results)
	for err := range results {
		if err == nil {
			continue
		}
		if !runtime.IsKind(err, runtime.ErrUnreachable) && !runtime.IsKind(err, runtime.ErrLuwuTimeout) {
			t.Fatalf("err = %v, want unreachable or timeout", err)
		}
	}
	if n := client.pendingCount(); n != 0 {
		t.Fatalf("pending = %d, want 0", n)
	}
	if _, _, closes := tr.counts(); closes != 1 {
		t.Fatalf("transport closes = %d, want 1", closes)
	}
}
