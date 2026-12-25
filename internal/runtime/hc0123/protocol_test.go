package hc0123

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
)

// 本文件是协议边界的确定性验收：全部走 net.Pipe 与假数据，没有真实 core、
// 真实进程、真实设备或真实配置。
//
// 对端是 scriptCore：hello 应答可以原样定制（错误应答、framed:false），
// 应答与别的字节可以写进同一次 Write（复现同包到达），并且记录客户端写来的
// 每一条消息的**原始字节**（用来核对 framed 通道上的 payload 到底是什么）。

// scriptCore 是可编排的对端应答器。
type scriptCore struct {
	t  *testing.T
	tr io.ReadWriteCloser

	// helloBody 是 hello 应答的完整 JSON（不含换行）；空表示默认的成功应答。
	helloBody string
	// stayPlain 表示 hello 之后不切换帧模式（拒绝与 framed:false 时固定发行版如此）。
	stayPlain bool
	// afterHello 与 hello 应答在同一次 Write 里写出（同包到达）。
	afterHello []byte
	// results 是各方法的成功结果 JSON。
	results map[string]string
	// garbageReply 让下一步应答写一行烂 JSON（复现协议损坏）。
	garbageReply bool
	// rawFrames 是握手之后原样写给客户端的帧（按请求顺序依次消费）。
	rawFrames [][]byte
	// rawFor 让指定方法收到一帧原样的字节（用来把协议违规放在某一个方法上）。
	rawFor map[string][]byte
	// floodBytes 是在应答之前写出的、不含换行的超长字节（复现超长消息行）。
	floodBytes int
	// closeAfterRaw 表示写完 rawFrames 就关掉连接（复现对端说到一半就消失）。
	closeAfterRaw bool

	mu       sync.Mutex
	framed   bool
	hellos   int
	payloads [][]byte
	lines    [][]byte
	quit     chan struct{}
	gone     chan struct{}
	once     sync.Once
}

func newScriptCore(t *testing.T, tr io.ReadWriteCloser) *scriptCore {
	t.Helper()
	c := &scriptCore{
		t:  t,
		tr: tr,
		results: map[string]string{
			methodRPCDiscover:  `{"openrpc":"1.3.2","info":{"title":"herdr-core","version":"0.1.23"}}`,
			methodServerStatus: `{"core":{"id":"core-1","name":"dev"},"version":"0.1.23","pid":4242,"uptime_ms":1500,"holder":{"pid":5150,"instance":"holder-1","current":true,"terminals":1}}`,
			methodTerminalGet:  `{"address":"t7","state":"live","argv":["claude"],"cwd":"/work","created_ms":1000,"screen":"exact"}`,
		},
		quit: make(chan struct{}),
		gone: make(chan struct{}),
	}
	t.Cleanup(func() {
		c.once.Do(func() { close(c.quit) })
		_ = tr.Close()
		<-c.gone
	})
	return c
}

// helloReplyFor 用默认的成功握手结果（固定发行版 v0.1.23 的字段）回应请求。
func helloReplyFor(line []byte, framed bool) string {
	var req struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(line, &req)
	id := req.ID
	if len(id) == 0 {
		id = json.RawMessage("1")
	}
	methods, _ := json.Marshal(PinnedMethods)
	return `{"jsonrpc":"2.0","id":` + string(id) + `,"result":{` +
		`"generation":1,"version":"0.1.23","core":{"id":"core-1","name":"dev"},` +
		`"framed":` + boolJSON(framed) + `,"methods":` + string(methods) + `,` +
		`"features":["automatic_input","resize_notifications"],` +
		`"keeps_running_after_logout":true}}`
}

func boolJSON(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func (c *scriptCore) serve() {
	go func() {
		defer close(c.gone)
		r := bufio.NewReaderSize(c.tr, 64*1024)
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		c.mu.Lock()
		c.lines = append(c.lines, append([]byte(nil), line...))
		c.hellos++
		c.mu.Unlock()

		body := c.helloBody
		if body == "" {
			body = helloReplyFor(line, true)
		}
		var out []byte
		out = append(out, body...)
		out = append(out, '\n')
		out = append(out, c.afterHello...)
		if _, err := c.tr.Write(out); err != nil {
			return
		}
		if c.stayPlain {
			c.servePlain(r)
			return
		}
		c.mu.Lock()
		c.framed = true
		c.mu.Unlock()
		c.serveFramed(r)
	}()
}

// servePlain 在 plain 模式下一行一条地应答。
func (c *scriptCore) servePlain(r *bufio.Reader) {
	for {
		line, err := r.ReadBytes('\n')
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			c.mu.Lock()
			c.lines = append(c.lines, append([]byte(nil), trimmed...))
			c.mu.Unlock()
			if c.floodBytes > 0 {
				// 一条不发换行的超长消息：客户端必须在上限处拒绝，而不是把缓冲撑大。
				chunk := bytes.Repeat([]byte("x"), 64*1024)
				for n := 0; n < c.floodBytes; n += len(chunk) {
					if _, err := c.tr.Write(chunk); err != nil {
						return
					}
				}
				<-c.quit
				return
			}
			out := c.reply(trimmed, true)
			if _, err := c.tr.Write(append(out, '\n')); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// serveFramed 在 framed 模式下一帧一条地应答 channel 0 上的请求。
func (c *scriptCore) serveFramed(r *bufio.Reader) {
	for {
		f, err := ReadFrame(r)
		if err != nil {
			return
		}
		if f.Channel != ChannelJSONRPC || f.Kind != KindData {
			continue
		}
		c.mu.Lock()
		c.payloads = append(c.payloads, append([]byte(nil), f.Payload...))
		var raw []byte
		if len(c.rawFrames) > 0 {
			raw = c.rawFrames[0]
			c.rawFrames = c.rawFrames[1:]
		}
		if raw == nil && c.rawFor != nil {
			var req struct {
				Method string `json:"method"`
			}
			if json.Unmarshal(f.Payload, &req) == nil {
				raw = c.rawFor[req.Method]
			}
		}
		c.mu.Unlock()
		if raw != nil {
			if _, err := c.tr.Write(raw); err != nil {
				return
			}
			if c.closeAfterRaw {
				_ = c.tr.Close()
				return
			}
			continue
		}
		if c.floodBytes > 0 {
			// 事件通道上不发换行的超长行：由订阅自己在上限处结束。
			chunk := bytes.Repeat([]byte("x"), 64*1024)
			for n := 0; n < c.floodBytes; n += len(chunk) {
				frame, ferr := EncodeFrame(Frame{Channel: 9, Kind: KindData, Payload: chunk})
				if ferr != nil {
					return
				}
				if _, err := c.tr.Write(frame); err != nil {
					return
				}
			}
			<-c.quit
			return
		}
		out := c.reply(f.Payload, false)
		frame, ferr := EncodeFrame(Frame{Channel: ChannelJSONRPC, Kind: KindData, Payload: out})
		if ferr != nil {
			return
		}
		if _, err := c.tr.Write(frame); err != nil {
			return
		}
	}
}

// reply 按方法名造一条应答。plain 模式下尾部带换行（固定发行版按行写）。
func (c *scriptCore) reply(payload []byte, plain bool) []byte {
	if c.garbageReply {
		return []byte("not json at all")
	}
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return []byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"parse error","data":{"kind":"parse_error","hint":""}}}`)
	}
	if result, ok := c.results[req.Method]; ok {
		return []byte(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":` + result + `}`)
	}
	return []byte(`{"jsonrpc":"2.0","id":` + string(req.ID) +
		`,"error":{"code":-32601,"message":"unknown method","data":{"kind":"unknown_method","hint":""}}}`)
}

func (c *scriptCore) counts() (hellos int, framed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hellos, c.framed
}

func (c *scriptCore) seenPayloads() [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([][]byte(nil), c.payloads...)
}

// scriptConn 搭一条管道：返回客户端一侧的传输与假对端。
func scriptConn(t *testing.T) (io.ReadWriteCloser, *scriptCore) {
	t.Helper()
	clientSide, coreSide := net.Pipe()
	return clientSide, newScriptCore(t, coreSide)
}

// 验收：hello 被拒绝（错误应答）时连接留在 plain 模式——固定发行版也不切帧。
//
// 这是 hello→帧切换的关键边界：拒绝的握手不是“切换后的连接”。若本端擅自切成帧，
// 后面每一次调用都会变成一行烂 JSON，连接直接不可用；而拒绝之后仍然要能取
// server.status 的进程身份。
func TestRejectedHelloKeepsTheConnectionPlain(t *testing.T) {
	tr, core := scriptConn(t)
	core.helloBody = `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,` +
		`"message":"protocol generation 2 not supported",` +
		`"data":{"kind":"unsupported_generation","hint":"this core speaks generation 1"}}}`
	core.stayPlain = true
	core.serve()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, snap, err := Dial(ctx, "node-a", tr)
	defer tr.Close()
	if err == nil {
		t.Fatal("a refused hello must not dial successfully")
	}
	if !runtime.IsKind(err, runtime.ErrLuwuIncompatible) {
		t.Fatalf("kind = %v, want luwu_incompatible (%v)", runtime.KindOf(err), err)
	}
	if client == nil {
		t.Fatal("the connection must still be returned for diagnosis")
	}
	defer client.Close()
	if snap.Report.Decision != runtime.Rejected {
		t.Errorf("decision = %s, want rejected", snap.Report.Decision)
	}

	// 连接仍在 plain 模式：plain 往返必须成功，且一个帧都没写过。
	client.mu.Lock()
	framed := client.framed
	client.mu.Unlock()
	if framed {
		t.Fatal("the client switched to framed mode on a refused hello")
	}
	id, idErr := client.NodeIdentity(ctx)
	if idErr != nil {
		t.Fatalf("plain follow-up call failed: %v", idErr)
	}
	if !id.Complete() {
		t.Errorf("identity = %+v, want complete", id)
	}
	hellos, coreFramed := core.counts()
	if hellos != 1 {
		t.Errorf("hello sent %d times, want exactly 1", hellos)
	}
	if coreFramed {
		t.Error("the fake core never switched to frames; the client must not either")
	}
}

// 验收：hello 成功但结果里 framed 为 false 时也不切帧。
func TestHelloWithoutFramedNegotiationKeepsTheConnectionPlain(t *testing.T) {
	tr, core := scriptConn(t)
	core.helloBody = helloReplyFor([]byte(`{"id":1}`), false)
	// 固定发行版只在 hello 成功且结果 framed 为 true 时切帧；framed:false 时对端也不切。
	core.stayPlain = true
	core.serve()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, snap, err := Dial(ctx, "node-a", tr)
	defer tr.Close()
	if err == nil {
		t.Fatal("hello without framed negotiation must not dial successfully")
	}
	if !runtime.IsKind(err, runtime.ErrLuwuIncompatible) {
		t.Fatalf("kind = %v, want luwu_incompatible (%v)", runtime.KindOf(err), err)
	}
	if len(snap.Report.Reasons) == 0 || snap.Report.Reasons[0] != "framed_unavailable" {
		t.Errorf("reasons = %v, want framed_unavailable", snap.Report.Reasons)
	}
	if client == nil {
		t.Fatal("connection must still be returned")
	}
	defer client.Close()
	client.mu.Lock()
	framed := client.framed
	client.mu.Unlock()
	if framed {
		t.Fatal("the client switched to framed mode although framed was false")
	}
}

// 验收：握手应答与随后的帧在同一个数据包里到达时，余下的字节按帧解析，不丢不错位。
func TestHelloReplyAndFrameInTheSamePacket(t *testing.T) {
	streamFrame, err := EncodeFrame(Frame{Channel: 5, Kind: KindData, Payload: []byte("hi")})
	if err != nil {
		t.Fatal(err)
	}
	tr, core := scriptConn(t)
	core.afterHello = streamFrame
	core.serve()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, _, err := Dial(ctx, "node-a", tr)
	defer tr.Close()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()

	// 同一次 Write 里的那一帧必须落到它自己的流通道上。
	waitFor(t, "the frame that arrived with the hello reply", func() bool {
		return client.channel(5).pending() == len("hi")
	})
}

// 验收：framed 模式 channel 0 上的 payload 是消息本身，不额外补换行。
func TestFramedChannelPayloadCarriesNoTrailingNewline(t *testing.T) {
	tr, core := scriptConn(t)
	core.serve()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, _, err := Dial(ctx, "node-a", tr)
	defer tr.Close()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()

	if _, err := client.GetTerminal(ctx, runtime.TerminalRef{Address: "t7"}); err != nil {
		t.Fatalf("terminal.get: %v", err)
	}
	payloads := core.seenPayloads()
	if len(payloads) < 2 {
		t.Fatalf("payloads = %d, want at least hello + rpc.discover in framed mode", len(payloads))
	}
	for i, p := range payloads {
		if len(p) == 0 {
			t.Fatalf("payload %d is empty", i)
		}
		if p[len(p)-1] == '\n' {
			t.Fatalf("payload %d ends with a newline: %q", i, p)
		}
		if !json.Valid(p) {
			t.Fatalf("payload %d is not JSON: %q", i, p)
		}
	}
}

// 验收：帧表之外的 kind（同版本 master 的 7）按未知处理并明确报错，
// 等待中的调用拿到的是解码类别，不是“节点不可达”。
func TestUnknownFrameKindFailsAsDecodeError(t *testing.T) {
	// 手工造一帧 kind 7：这个实现连编都编不出来，因此只能直接拼字节。
	payload := []byte(`{"jsonrpc":"2.0","id":2,"result":{}}`)
	raw := make([]byte, frameHeaderLen+len(payload))
	binary.LittleEndian.PutUint32(raw[0:4], ChannelJSONRPC)
	raw[4] = 7 // SIZE_CONTROL 只在同版本 master 上存在
	binary.LittleEndian.PutUint32(raw[5:9], uint32(len(payload)))
	copy(raw[frameHeaderLen:], payload)

	tr, core := scriptConn(t)
	core.rawFor = map[string][]byte{methodTerminalGet: raw}
	core.serve()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, _, err := Dial(ctx, "node-a", tr)
	defer tr.Close()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()

	_, err = client.GetTerminal(ctx, runtime.TerminalRef{Address: "t7"})
	if err == nil {
		t.Fatal("a frame kind outside v0.1.23 must not be treated as an answer")
	}
	if !runtime.IsKind(err, runtime.ErrLuwuDecode) {
		t.Fatalf("kind = %v, want luwu_decode (%v)", runtime.KindOf(err), err)
	}
	waitFor(t, "the connection to be closed by the protocol violation", client.closedState)
	if client.pendingCount() != 0 {
		t.Errorf("pending = %d, want 0", client.pendingCount())
	}
}

// 验收：对端说到一半就断了（半个头部）仍是连接层面的不可达，不是解码错误。
func TestTruncatedFrameIsUnreachable(t *testing.T) {
	tr, core := scriptConn(t)
	core.rawFrames = [][]byte{{0, 0, 0}} // 只有 3 个字节的半个头部
	core.closeAfterRaw = true            // 对端说完这半个头就走了
	core.serve()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, _, err := Dial(ctx, "node-a", tr)
	defer tr.Close()
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()

	_, err = client.GetTerminal(ctx, runtime.TerminalRef{Address: "t7"})
	if !runtime.IsKind(err, runtime.ErrUnreachable) {
		t.Fatalf("kind = %v, want unreachable (%v)", runtime.KindOf(err), err)
	}
}

// shortWriter 是每次 Write 只写 1 个字节的传输：复现短写。
type shortWriter struct {
	tr    io.ReadWriteCloser
	wrote int
}

func (s *shortWriter) Read(p []byte) (int, error) { return s.tr.Read(p) }
func (s *shortWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n, err := s.tr.Write(p[:1])
	s.wrote += n
	return n, err
}
func (s *shortWriter) Close() error { return s.tr.Close() }

// 验收：底层短写不会截断消息——一行 JSON 与一帧都要写完。
func TestShortWritesStillDeliverWholeMessages(t *testing.T) {
	inner, core := scriptConn(t)
	tr := &shortWriter{tr: inner}
	core.serve()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, _, err := Dial(ctx, "node-a", tr)
	defer tr.Close()
	if err != nil {
		t.Fatalf("dial over a short-writing transport: %v", err)
	}
	defer client.Close()
	if _, err := client.GetTerminal(ctx, runtime.TerminalRef{Address: "t7"}); err != nil {
		t.Fatalf("terminal.get over a short-writing transport: %v", err)
	}
	if tr.wrote == 0 {
		t.Fatal("nothing was written")
	}
	// 对端确实收齐了每一条消息：framed 通道上的 payload 都是完整 JSON。
	payloads := core.seenPayloads()
	if len(payloads) < 2 {
		t.Fatalf("payloads = %d", len(payloads))
	}
	for i, p := range payloads {
		if !json.Valid(p) {
			t.Fatalf("payload %d arrived truncated: %q", i, p)
		}
	}
	hellos, _ := core.counts()
	if hellos != 1 {
		t.Errorf("hellos = %d, want 1", hellos)
	}
}

// 验收：并发写不会互相截断在同一行里（plain 写法）。
func TestConcurrentPlainWritesDoNotInterleave(t *testing.T) {
	var mu sync.Mutex
	var buf bytes.Buffer
	w := NewWriter(&lockedWriter{mu: &mu, w: &buf})

	const writers, each = 8, 25
	payload := []byte(`{"jsonrpc":"2.0","id":7,"method":"hello","params":{}}`)
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < each; j++ {
				if err := w.WriteMessage(false, payload); err != nil {
					t.Errorf("write: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()

	lines := bytes.Split(bytes.TrimSuffix(buf.Bytes(), []byte("\n")), []byte("\n"))
	if len(lines) != writers*each {
		t.Fatalf("lines = %d, want %d", len(lines), writers*each)
	}
	for i, line := range lines {
		if !bytes.Equal(line, payload) {
			t.Fatalf("line %d = %q, want the whole payload", i, line)
		}
	}
}

// lockedWriter 让 Writer 的互斥量之外再加一层锁，避免测试自己引入竞争。
type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// 验收：plain 模式下的烂 JSON 是解码失败，不是“被忽略的一行”。
func TestMalformedPlainReplyFailsAsDecodeError(t *testing.T) {
	tr, core := scriptConn(t)
	core.helloBody = `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,` +
		`"message":"generation","data":{"kind":"unsupported_generation","hint":""}}}`
	core.stayPlain = true
	core.garbageReply = true
	core.serve()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, _, err := Dial(ctx, "node-a", tr)
	defer tr.Close()
	if client == nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()

	_, err = client.NodeIdentity(ctx)
	if err == nil {
		t.Fatal("a malformed reply must not be treated as an answer")
	}
	if !runtime.IsKind(err, runtime.ErrLuwuDecode) {
		t.Fatalf("kind = %v, want luwu_decode (%v)", runtime.KindOf(err), err)
	}
}

// 验收：plain 模式的单行有上限。对端不发换行时，连接按解码失败收拢，缓冲不无限增长。
func TestOversizedPlainLineIsRejected(t *testing.T) {
	tr, core := scriptConn(t)
	core.helloBody = `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,` +
		`"message":"generation","data":{"kind":"unsupported_generation","hint":""}}}`
	core.stayPlain = true
	core.floodBytes = maxLineBytes + 64*1024 // 超过上限且永不换行
	core.serve()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, _, err := Dial(ctx, "node-a", tr)
	defer tr.Close()
	if client == nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()

	_, err = client.NodeIdentity(ctx)
	if !runtime.IsKind(err, runtime.ErrLuwuDecode) {
		t.Fatalf("kind = %v, want luwu_decode (%v)", runtime.KindOf(err), err)
	}
}

// 验收：帧 payload 的长度边界。恰好 16 MiB 可以，16 MiB + 1 在分配之前就被拒绝。
func TestFramePayloadLengthBoundary(t *testing.T) {
	// 恰好到上限：手工造头部，避免为这个用例编码 16 MiB。
	hdr := make([]byte, frameHeaderLen)
	binary.LittleEndian.PutUint32(hdr[0:4], 3)
	hdr[4] = KindData
	binary.LittleEndian.PutUint32(hdr[5:9], uint32(MaxPayload))
	r := io.MultiReader(bytes.NewReader(hdr), io.LimitReader(zeroReader{}, MaxPayload))
	f, err := ReadFrame(r)
	if err != nil {
		t.Fatalf("a frame of exactly %d bytes must be accepted: %v", MaxPayload, err)
	}
	if len(f.Payload) != MaxPayload {
		t.Fatalf("payload = %d bytes", len(f.Payload))
	}

	// 多一个字节：拒绝，并且不分配 payload。
	binary.LittleEndian.PutUint32(hdr[5:9], uint32(MaxPayload)+1)
	if _, err := ReadFrame(bytes.NewReader(hdr)); !errIs(err, ErrFrameTooLarge) {
		t.Fatalf("err = %v, want the payload limit error", err)
	}

	// 编码一侧同样有上限。
	if _, err := EncodeFrame(Frame{Channel: 0, Kind: KindData, Payload: make([]byte, MaxPayload+1)}); !errIs(err, ErrFrameTooLarge) {
		t.Fatalf("encode err = %v, want the payload limit error", err)
	}
}

// zeroReader 只产生零字节，不占内存。
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func errIs(err, target error) bool {
	return err != nil && strings.Contains(err.Error(), target.Error())
}

// 验收：帧表之外的 kind 在两个方向都被拒绝。
func TestUnknownFrameKindIsRejectedOnBothSides(t *testing.T) {
	raw := make([]byte, frameHeaderLen)
	raw[4] = 7
	if _, err := ReadFrame(bytes.NewReader(raw)); !errIs(err, ErrUnknownKind) {
		t.Fatalf("decode err = %v, want the unknown-kind error", err)
	}
	if _, err := EncodeFrame(Frame{Channel: 0, Kind: 7}); !errIs(err, ErrUnknownKind) {
		t.Fatalf("encode err = %v, want the unknown-kind error", err)
	}
	// 固定发行版声明过的 kind 都在，未声明的都不在。
	for k := uint8(0); k <= 6; k++ {
		if !KnownKind(k) {
			t.Errorf("kind %d should be known", k)
		}
	}
	for _, k := range []uint8{7, 8, 200, 255} {
		if KnownKind(k) {
			t.Errorf("kind %d must not be known", k)
		}
	}
}

// 验收：上游错误的类别映射。固定发行版声明过的 kind 原样保留，
// 没声明过的取值不当作新类别照搬，归为解码错误。
func TestRPCErrorKindMapping(t *testing.T) {
	tests := []struct {
		name string
		err  *RPCError
		kind runtime.ErrorKind
	}{
		{
			name: "declared business kind",
			err:  &RPCError{Code: -32000, Message: "no terminal t9", Data: &RPCData{Kind: "not_found", Hint: "see hc ls"}},
			kind: runtime.ErrNotFound,
		},
		{
			name: "declared protocol kind",
			err:  &RPCError{Code: -32601, Message: "unknown method", Data: &RPCData{Kind: "unknown_method"}},
			kind: runtime.ErrorKind("unknown_method"),
		},
		{
			name: "generation refusal",
			err:  &RPCError{Code: -32000, Message: "protocol generation 2 not supported", Data: &RPCData{Kind: "unsupported_generation", Hint: "this core speaks generation 1"}},
			kind: runtime.ErrUnsupportedGeneration,
		},
		{
			name: "luwu kind coming back",
			err:  &RPCError{Code: -32000, Message: "stream closed", Data: &RPCData{Kind: string(runtime.ErrLuwuStreamClosed)}},
			kind: runtime.ErrLuwuStreamClosed,
		},
		{
			name: "undeclared kind",
			err:  &RPCError{Code: -32000, Message: "something new", Data: &RPCData{Kind: "brand_new_kind"}},
			kind: runtime.ErrLuwuDecode,
		},
		{
			name: "unknown method code without kind",
			err:  &RPCError{Code: -32601, Message: "method not found"},
			kind: runtime.ErrLuwuDecode,
		},
		{
			name: "invalid params code without kind",
			err:  &RPCError{Code: -32602, Message: "bad params"},
			kind: runtime.ErrInvalidParams,
		},
		{
			name: "parse error without kind",
			err:  &RPCError{Code: -32700, Message: "parse error"},
			kind: runtime.ErrLuwuDecode,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.err.ToError()
			if got.Kind != tc.kind {
				t.Errorf("kind = %q, want %q", got.Kind, tc.kind)
			}
			if got.Message == "" {
				t.Error("message is empty")
			}
			if tc.err.Data != nil && got.Hint != tc.err.Data.Hint {
				t.Errorf("hint = %q, want %q", got.Hint, tc.err.Data.Hint)
			}
		})
	}

	if !KnownErrorKind("not_found") || !KnownErrorKind("parse_error") || !KnownErrorKind("luwu_timeout") {
		t.Error("declared kinds must be known")
	}
	if KnownErrorKind("brand_new_kind") || KnownErrorKind("") {
		t.Error("undeclared kinds must not be known")
	}
}

// 验收：事件行也有上限。不发换行的对端让订阅在上限处结束，而不是把缓冲撑大。
func TestOversizedEventLineEndsTheSubscription(t *testing.T) {
	sub := &Subscription{
		client: &Client{}, // 只用它的时钟，不建连接
		queue:  make(chan runtime.Delivery, 4),
		done:   make(chan struct{}),
	}

	// 先投一条完整事件，再投一条永不换行的超长字节。
	sub.onBytes([]byte(`{"jsonrpc":"2.0","method":"heartbeat","params":{"seq":1}}` + "\n"))
	sub.onBytes(bytes.Repeat([]byte("x"), maxLineBytes+1))

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// 已经成行的投递先排空。
	d, err := sub.Next(ctx)
	if err != nil {
		t.Fatalf("first Next: %v", err)
	}
	if d.Kind != runtime.DeliveryHeartbeat {
		t.Fatalf("delivery = %+v, want the heartbeat that was already a whole line", d)
	}
	if _, err := sub.Next(ctx); !runtime.IsKind(err, runtime.ErrLuwuDecode) {
		t.Fatalf("err = %v, want luwu_decode", err)
	}
}
