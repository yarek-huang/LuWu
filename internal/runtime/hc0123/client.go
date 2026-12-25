package hc0123

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
)

// Client 是一条固定发行版 hc v0.1.23 连接，实现 runtime.Runtime。
//
// 连接总是以 plain 模式开始（每行一条 JSON-RPC 消息），调用 hello{framed:true}
// 之后切换为二进制帧。切换由读取循环自己完成：它只在握手响应分发之后才改用帧解析，
// 因此不会把帧字节当成 JSON 行读走。
//
// Client 不读浏览器的任意 RPC，也不隐含安装或启动 core：它只连接用户已经准备好的节点。
type Client struct {
	node runtime.NodeID
	tr   io.ReadWriteCloser
	br   *bufio.Reader
	w    *Writer

	mu      sync.Mutex
	nextID  uint64
	pending map[uint64]chan Response
	framed  bool
	// framedAfter 记录握手请求 id：读到该响应后切换 framed 模式。
	framedAfter uint64
	closed      bool
	closeErr    error

	chMu     sync.Mutex
	channels map[uint32]*streamBuffer

	subMu sync.Mutex
	sub   *Subscription

	// capability 是最近一次握手核对的能力快照。
	capMu      sync.Mutex
	capability runtime.CapabilitySnapshot
	coreID     string
	helloInfo  runtime.HelloInfo
	// identity 是最近一次 server.status 观测到的节点进程级身份证据。
	// 未观测时为不全的结构，调用方必须按 unknown 处理。
	identity runtime.NodeProcessIdentity

	// clock 是观测时间来源，测试可覆盖。
	clock func() time.Time

	done chan struct{}

	// hsMu/hs 记录握手阶段的状态。握手看门狗与握手结论都通过这把锁结算：
	// 谁先拿到它，谁决定这条连接是被定时器关掉还是继续可用。
	hsMu sync.Mutex
	hs   handshakeState
}

// HandshakeTimeout 是 Dial 的默认握手上限。
//
// 握手是连接上唯一有独立时限的阶段：调用方的 ctx 更短时用调用方的，否则用这个上限。
// 上限到而握手仍没有结论时，连接会被关闭并按超时返回：结果是“结果不明”，
// 调用方不得据此重发启动。握手一旦得出结论，这个上限立即失效——连接此后的寿命
// 不由握手定时器决定。
const HandshakeTimeout = 10 * time.Second

// errClientClosed 是主动关闭时记下的原因。
var errClientClosed = errors.New("connection closed")

// handshakeState 是握手阶段的状态。
type handshakeState uint8

const (
	// hsPending 表示握手仍在进行：看门狗可以接管关闭。
	hsPending handshakeState = iota
	// hsSettled 表示握手已得出结论（成功或失败）：看门狗不得再动连接。
	hsSettled
	// hsExpired 表示看门狗先判定超时并接管了关闭。
	hsExpired
)

// Dial 在已建立的传输上完成握手并返回连接。
// 握手失败时返回的结论仍可用于诊断：调用方应把 CapabilityReport 记入能力快照。
//
// 传输的所有权不因调用失败而转移：只有在读循环已经启动、必须靠关闭来解除阻塞时
// （握手超时或调用方 ctx 到期）本包才会关闭它；ctx 在动手前就已结束时，
// 返回的连接按本地逻辑关闭收拢，不再承载任何 RPC，而传输留给调用方关闭。
func Dial(ctx context.Context, node runtime.NodeID, tr io.ReadWriteCloser) (*Client, runtime.CapabilitySnapshot, error) {
	return dial(ctx, node, tr, HandshakeTimeout)
}

// dial 是 Dial 的实现。limit 是握手的独立上限，<=0 时用默认值。
func dial(ctx context.Context, node runtime.NodeID, tr io.ReadWriteCloser, limit time.Duration) (*Client, runtime.CapabilitySnapshot, error) {
	c, snap, err, _ := dialOwned(ctx, node, tr, limit)
	return c, snap, err
}

// dialOwned 是 dial 的实现，并额外报告传输归了谁：owned 为真表示连接已经接管
// 传输——它要么已经关掉了它（握手超时、协议违规），要么会在 Close 时关掉它；
// 关闭幂等，因此这条路径上传输总共只关一次。owned 为假表示连接没有接管：
// 读循环没有启动，没有任何阻塞需要解除，传输仍在调用方手里。
//
// 这个报告只对“把传输从别人手里取走、自己又不留句柄”的调用方有意义
// （DialEndpoint 就是）：owned 为假时它必须自己收回传输，否则就漏掉了。
func dialOwned(ctx context.Context, node runtime.NodeID, tr io.ReadWriteCloser, limit time.Duration) (*Client, runtime.CapabilitySnapshot, error, bool) {
	if limit <= 0 {
		limit = HandshakeTimeout
	}
	c := &Client{
		node:     node,
		tr:       tr,
		br:       bufio.NewReaderSize(tr, 64*1024),
		w:        NewWriter(tr),
		pending:  make(map[uint64]chan Response),
		channels: make(map[uint32]*streamBuffer),
		done:     make(chan struct{}),
	}

	snap := runtime.CapabilitySnapshot{Node: node}
	// 动手之前就已经取消的 ctx：一个字节都不读、不写，也不启动读循环——
	// 没有读者的连接不能再承载后续 RPC，所以按本地逻辑关闭收拢（见 closeLocal）。
	// 没有任何请求在等待，也就没有需要解除的阻塞，因此不关底层传输（连接归调用方关闭）。
	// 这是唯一一条连接没有接管传输的路径。
	if err := ctx.Err(); err != nil {
		reason := handshakeError(ctx, limit)
		c.closeLocal(reason)
		return c, snap, reason, false
	}

	go c.readLoop()

	// 握手期间由看门狗兜底：底层只有 io.ReadWriteCloser，没有 deadline 接口，
	// 阻塞中的写与读只能靠关闭传输来解除。
	hsCtx, cancel := handshakeContext(ctx, limit)
	defer cancel()
	stopWatchdog := c.watchHandshake(hsCtx, func() error { return handshakeError(ctx, limit) })
	defer stopWatchdog()

	var err error
	snap, err = c.ProbeCapabilities(hsCtx, runtime.ProbeRequest{Node: node})
	// 先与看门狗结算握手，再看有没有超时。这个顺序让两者互斥：成功的握手
	// 不会被随后到期的定时器关掉；反过来，握手的独立上限一旦到期，结论就是
	// 超时而不是成功，连接也随之关闭。
	if expired := !c.settleHandshake() || hsCtx.Err() != nil; expired {
		// shutdown 幂等：看门狗可能已经在关了，这里只是确保结论一致。
		_ = c.shutdown(handshakeError(ctx, limit))
		return c, snap, handshakeError(ctx, limit), true
	}
	if err != nil {
		// 读循环已经起来了：传输归连接（Close 会关掉它），即使这条连接已经断了。
		return c, snap, err, true
	}
	if snap.Report.Decision == runtime.Rejected {
		return c, snap, &runtime.Error{
			Kind:    runtime.ErrLuwuIncompatible,
			Message: "runtime rejected: " + firstReason(snap.Report.Reasons),
		}, true
	}
	return c, snap, nil, true
}

// handshakeContext 把握手的独立上限叠在调用方的 ctx 上：两者取更短的。
func handshakeContext(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	if limit <= 0 {
		limit = HandshakeTimeout
	}
	return context.WithTimeout(ctx, limit)
}

// handshakeError 构造握手超时的标准化错误。
// 分类与请求超时一致（结果不明），Cause 保留是调用方的 ctx 结束还是独立上限到期。
func handshakeError(ctx context.Context, limit time.Duration) *runtime.Error {
	cause := ctx.Err()
	if cause == nil {
		cause = fmt.Errorf("handshake did not finish within %s", limit)
	}
	return &runtime.Error{Kind: runtime.ErrLuwuTimeout, Message: "handshake", Cause: cause}
}

// watchHandshake 把握手的等待时限变成看门狗：时限到而握手还没有结论时，它关闭底层传输，
// 让阻塞中的写与读立刻返回。onTimeout 给出要记下的超时原因。返回的函数用来放掉这个协程。
//
// 它只在握手阶段有效：握手一旦得出结论就由 settleHandshake 让它失效，
// 因此成功的握手之后连接不会再被这个定时器关掉。
func (c *Client) watchHandshake(ctx context.Context, onTimeout func() error) (stop func()) {
	done := make(chan struct{})
	var once sync.Once
	go func() {
		select {
		case <-done:
			return
		case <-ctx.Done():
		}
		if !c.expireHandshake() {
			// 握手已经有结论：连接归调用方，不得再动它。
			return
		}
		// 记下超时原因并关闭：这一步同时解除握手协程里阻塞的写与读循环里阻塞的读。
		_ = c.shutdown(onTimeout())
	}()
	return func() { once.Do(func() { close(done) }) }
}

// expireHandshake 由看门狗在握手上限到达时调用。它返回 true 表示握手仍在进行、
// 由看门狗接管关闭；返回 false 表示握手已经有结论。
func (c *Client) expireHandshake() bool {
	c.hsMu.Lock()
	defer c.hsMu.Unlock()
	if c.hs != hsPending {
		return false
	}
	c.hs = hsExpired
	return true
}

// settleHandshake 在握手得出结论（成功或失败）时调用。
// 它返回 false 表示看门狗已先判定超时并接管了连接，调用方必须按超时返回。
func (c *Client) settleHandshake() bool {
	c.hsMu.Lock()
	defer c.hsMu.Unlock()
	if c.hs == hsExpired {
		return false
	}
	c.hs = hsSettled
	return true
}

func firstReason(reasons []string) string {
	if len(reasons) == 0 {
		return "unknown"
	}
	return reasons[0]
}

// Node 返回连接所属节点。
func (c *Client) Node() runtime.NodeID { return c.node }

// CoreID 返回最近一次握手观测到的 CoreInfo.id。
// 固定发行版语义是“永久随机 id，只在状态被清空时重置”：它相同不代表同一个 core 进程。
func (c *Client) CoreID() string {
	c.capMu.Lock()
	defer c.capMu.Unlock()
	return c.coreID
}

// NodeIdentity 读取一次 server.status，折成节点进程级身份证据。
//
// 这是核对“发送时与取证时是不是同一对 core/holder 进程”的唯一来源：
// hello 只给 CoreInfo（永久 id，不随重启变化），进程事实在 server.status 里。
// holder 优先取 server.status.holder（新终端去的那一个）；没有单值 holder 时，
// 只有恰好一个 holder 才能确定，否则留空——留空会让核对按 unknown 处理。
func (c *Client) NodeIdentity(ctx context.Context) (runtime.NodeProcessIdentity, error) {
	raw, err := c.call(ctx, methodServerStatus, map[string]any{})
	if err != nil {
		return runtime.NodeProcessIdentity{}, err
	}
	var res serverStatusResult
	if err := unmarshalResult(raw, &res); err != nil {
		return runtime.NodeProcessIdentity{}, err
	}
	id := runtime.NodeProcessIdentity{
		CoreID:       res.Core.ID,
		CorePid:      res.Pid,
		CoreUptimeMs: res.UptimeMs,
	}
	switch {
	case res.Holder != nil:
		id.HolderInstance = res.Holder.Instance
		id.HolderPid = res.Holder.Pid
	case len(res.Holders) == 1:
		id.HolderInstance = res.Holders[0].Instance
		id.HolderPid = res.Holders[0].Pid
	}
	c.capMu.Lock()
	c.identity = id
	c.capMu.Unlock()
	return id, nil
}

// Identity 返回最近一次 NodeIdentity 观测到的进程级身份证据。
// 未观测过时返回不全的结构，调用方必须按 unknown 处理。
func (c *Client) Identity() runtime.NodeProcessIdentity {
	c.capMu.Lock()
	defer c.capMu.Unlock()
	id := c.identity
	if id.CoreID == "" {
		id.CoreID = c.coreID
	}
	return id
}

// Capability 返回最近一次能力快照。
func (c *Client) Capability() runtime.CapabilitySnapshot {
	c.capMu.Lock()
	defer c.capMu.Unlock()
	return c.capability
}

// Close 关闭连接。它不发送停止请求：关闭连接不等于停止远端程序。
func (c *Client) Close() error {
	return c.shutdown(errClientClosed)
}

// readLoop 是唯一的读取方。plain 模式按行读，framed 模式按帧读；
// 握手响应到达并把连接切换为 framed 之后才开始读帧。
//
// 两种模式共用同一个 bufio 缓冲，因此“握手应答与随后的帧在同一个数据包里到达”
// 不会丢字节：应答那一行读走之后，余下的字节还在缓冲里，下一轮按帧解析。
func (c *Client) readLoop() {
	for {
		c.mu.Lock()
		framed := c.framed
		c.mu.Unlock()

		if framed {
			frame, err := ReadFrame(c.br)
			if err != nil {
				c.fail(protocolFailure(err))
				return
			}
			c.handleFrame(frame)
			continue
		}

		line, err := c.readLine()
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			c.handleMessage(trimmed)
		}
		if err != nil {
			c.fail(protocolFailure(err))
			return
		}
	}
}

// maxLineBytes 是 plain 模式单行的上限。固定发行版没有为 plain 行单列上限，
// 而帧 payload 的上限是 16 MiB：这里用同一个数，避免一个不发换行的对端
// 让缓冲无限增长。
const maxLineBytes = MaxPayload

// errLineTooLarge 表示 plain 模式的单行超过上限。它属于协议解码问题。
var errLineTooLarge = errors.New("hc0123: message line exceeds limit")

// readLine 读一条以换行结尾的消息行，超过上限即拒绝。
//
// 返回的字节是一份拷贝：bufio 的缓冲在下次读之后就失效了。
// 读到一半遇到传输错误时，已读到的部分与错误一起返回，由调用方决定先处理还是先记错。
func (c *Client) readLine() ([]byte, error) {
	var line []byte
	for {
		chunk, err := c.br.ReadSlice('\n')
		if len(line)+len(chunk) > maxLineBytes {
			return nil, fmt.Errorf("%w: %d bytes", errLineTooLarge, maxLineBytes)
		}
		line = append(line, chunk...)
		switch {
		case err == nil:
			return line, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		default:
			return line, err
		}
	}
}

// protocolFailure 把读循环里的失败归到正确的错误类别：帧表之外的 kind、
// 超长帧、超长消息行都是与本固定协议不符的数据，属于解码问题；
// 其余（EOF、传输关闭）是连接层面的不可达。
func protocolFailure(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrUnknownKind) || errors.Is(err, ErrFrameTooLarge) || errors.Is(err, errLineTooLarge) {
		return &runtime.Error{Kind: runtime.ErrLuwuDecode, Message: "protocol violation", Cause: err}
	}
	return err
}

// handleFrame 分发一帧。channel 0 的 DATA 是 JSON-RPC 消息，其余通道是流数据；
// 订阅通道上的 DATA 是事件 JSON 行，由订阅自行切行。
//
// 帧表之外的 kind 到不了这里：ReadFrame 在解析时就已经按未知拒绝
// （见 ErrUnknownKind）。因此这里不需要为“不认识的 kind”编造语义，
// default 分支只是兜底，不改变任何流状态。
func (c *Client) handleFrame(f Frame) {
	if f.Channel == ChannelJSONRPC && f.Kind == KindData {
		c.handleMessage(bytes.TrimSpace(f.Payload))
		return
	}
	if sub := c.subscription(); sub != nil && sub.channel == f.Channel && f.Channel != ChannelJSONRPC {
		if f.Kind == KindData {
			sub.onBytes(f.Payload)
		}
		return
	}

	buf := c.channel(f.Channel)
	if buf == nil {
		return
	}
	switch f.Kind {
	case KindData:
		buf.push(f.Payload)
	case KindCredit:
		// 客户端不需要处理 core 发来的 credit：它只对自己发出的数据计费。
	case KindClose:
		buf.closeWith(parseCloseReason(f.Payload))
	case KindResize:
		if cols, rows, err := DecodeResize(f.Payload); err == nil {
			buf.resize(cols, rows)
		}
	case KindFocus:
		if focused, err := DecodeFocus(f.Payload); err == nil {
			buf.focus(focused)
		}
	case KindFacts:
		// display facts 只作记录，不改变终端内容。
	default:
		// 读不到这里：ReadFrame 已经拒绝了帧表之外的 kind。
	}
}

// handleMessage 处理一条 JSON-RPC 消息：响应或通知。
//
// 解不开的消息不是“没有消息”：读循环之外没有任何人会替这条连接发现协议损坏，
// 放着不管只会让等待方挂到自己的时限上。因此协议不符一律按解码失败收拢连接。
func (c *Client) handleMessage(raw []byte) {
	var probe struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		c.fail(decodeErr("malformed message: %v", err))
		return
	}
	if len(probe.ID) == 0 {
		if probe.Method != "" {
			// 通知：订阅相关。收到通知的连接也可能是订阅通道。
			c.handleNotification(probe.Method, probe.Params)
			return
		}
		// 既没有 id 也没有 method：固定协议的响应都带请求 id（解析失败的应答
		// 会带 null id 与 error），没有人能认领它，按协议损坏处理。
		c.fail(decodeErr("message without id or method"))
		return
	}
	var id uint64
	if err := json.Unmarshal(probe.ID, &id); err != nil {
		// id 只可能是数字（本端发出的请求 id 是数字）。
		c.fail(decodeErr("response id %s is not a number", string(probe.ID)))
		return
	}
	var resp Response
	if err := json.Unmarshal(raw, &resp); err != nil {
		c.fail(decodeErr("malformed response: %v", err))
		return
	}

	c.mu.Lock()
	ch := c.pending[id]
	delete(c.pending, id)
	if c.framedAfter != 0 && c.framedAfter == id {
		// 握手响应到了：是否切换成二进制帧由这条响应本身决定。
		c.framedAfter = 0
		if switchToFramed(resp) {
			c.framed = true
		}
	}
	c.mu.Unlock()

	if ch != nil {
		select {
		case ch <- resp:
		default:
		}
	}
}

// switchToFramed 报告一条握手响应是否把连接切到 framed 模式。
//
// 固定发行版的规则是：**成功**的 hello 且结果里 framed 为 true 才切换
// （server.rs 在写完这条响应之后才切）。因此：
//   - 拒绝的握手（unsupported_generation 等错误响应）不切换——对端还在 plain 模式，
//     本端若擅自换成帧，后面的请求会被当成一行烂 JSON，连接直接失效；
//   - 结果里 framed 为 false（没协商上）也不切换，仍然按 plain 收发。
func switchToFramed(resp Response) bool {
	if resp.Error != nil {
		return false
	}
	if len(resp.Result) == 0 {
		return false
	}
	var r struct {
		Framed bool `json:"framed"`
	}
	if err := json.Unmarshal(resp.Result, &r); err != nil {
		return false
	}
	return r.Framed
}

// handleNotification 把 plain 模式下的通知转成订阅行处理。
// framed 模式下事件走订阅通道，不经过这里。
func (c *Client) handleNotification(method string, params json.RawMessage) {
	sub := c.subscription()
	if sub == nil {
		return
	}
	line, err := json.Marshal(Notification{JSONRPC: "2.0", Method: method, Params: params})
	if err != nil {
		return
	}
	sub.onLine(line)
}

// subscription 返回当前订阅（首站每条连接一个事件订阅）。
func (c *Client) subscription() *Subscription {
	c.subMu.Lock()
	defer c.subMu.Unlock()
	return c.sub
}

// fail 记录读循环的连接错误并唤醒所有等待方。
// 它与 Close 走同一条关闭路径，因此两者可以并发发生，且都幂等。
func (c *Client) fail(err error) {
	_ = c.shutdown(err)
}

// shutdown 是唯一的关闭路径：读循环失败、握手超时与主动 Close 都在这里收拢。
//
// 它幂等：并发调用只有一个生效，其余直接返回 nil。生效的那一次会
//  1. 置 closed 并记下原因，此后不再发新请求；
//  2. 关闭底层传输——io.ReadWriteCloser 没有 deadline 接口，阻塞中的读与写
//     只能靠关闭来解除，握手超时正是靠这一步让 Dial 能返回；
//  3. 释放全部 pending 请求，让等待方立刻拿到结果而不是等满自己的时限；
//  4. 唤醒等待 done 的调用方，并结束所有流缓冲与订阅，让 Read 与 Next 立刻返回。
//
// 关闭不发送任何 RPC：断开连接不等于停止远端程序，也不构成远端进程已结束的证据。
func (c *Client) shutdown(cause error) error {
	return c.end(cause, true)
}

// closeLocal 是只有本地语义的收拢：连接不再承载任何调用，但底层传输不归它关。
//
// 它用于“读循环根本没启动”的结论——握手动手之前 ctx 已经结束。这时一个字节都没有
// 读写，没有任何阻塞需要解除，因此不关闭传输：传输的所有权始终在调用方手里，
// 本包也不为此新增任何显式的关闭策略（不新增参数、不改 Dial 签名）。
// 反过来，这条连接此后也不会替调用方关掉传输：Close 在这里是幂等的空操作。
//
// 之所以必须本地关掉而不是原样返回：没有读循环就没有读者，任何后续 RPC 都等不到
// 响应，只有置 closed 才能让它们立刻按不可达返回，而不是挂在调用方自己的时限上。
func (c *Client) closeLocal(cause error) {
	_ = c.end(cause, false)
}

// end 是 shutdown 与 closeLocal 的共同实现。closeTransport 只对启动过读循环的连接
// 为真：只有那时才存在需要靠关闭来解除的阻塞。
func (c *Client) end(cause error, closeTransport bool) error {
	c.mu.Lock()
	if c.closed {
		// 已经关过：原因归第一个调用者，其余调用者不改写它。
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	if cause != nil {
		c.closeErr = cause
	}
	pending := c.pending
	c.pending = make(map[uint64]chan Response)
	c.mu.Unlock()

	reason := c.closeCause()
	var closeErr error
	if closeTransport {
		closeErr = c.tr.Close()
	}
	// 顺序是有意的：先把结果投给每个等待者，再唤醒 done。
	// 这样被 done 唤醒的等待方一定能在自己的响应通道里看到带类别的那一条，
	// 不会因为“先被唤醒”而只拿到一句笼统的不可达。
	// done 与 pending 的释放都在上面那把锁的胜者手里，因此各自只会发生一次。
	c.failPending(pending, reason)
	close(c.done)
	c.failChannels(reason)
	if sub := c.subscription(); sub != nil {
		sub.fail(reason)
	}
	return closeErr
}

// closeCause 返回连接关闭的原因：读循环失败时的错误，或主动关闭。
func (c *Client) closeCause() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closeErr != nil {
		return c.closeErr
	}
	return errClientClosed
}

// failPending 释放所有等待中的请求：每个等待者都拿到一条错误响应，
// pending 表里一个都不留。连接断开只说明这次请求没有结果，不说明远端进程已结束。
//
// 类别跟着原因走：对端说了与固定协议不符的东西（帧表之外的 kind、超长帧）
// 是解码问题，不该报成“节点不可达”；其余关闭一律按不可达。
func (c *Client) failPending(pending map[uint64]chan Response, reason error) {
	kind := runtime.ErrUnreachable
	if k := runtime.KindOf(reason); k != "" {
		kind = k
	}
	for _, ch := range pending {
		select {
		case ch <- Response{Error: &RPCError{Code: -32000, Message: reason.Error(), Data: &RPCData{Kind: string(kind)}}}:
		default:
		}
	}
}

// channel 返回（必要时创建）某个通道的缓冲。
func (c *Client) channel(id uint32) *streamBuffer {
	c.chMu.Lock()
	defer c.chMu.Unlock()
	buf, ok := c.channels[id]
	if !ok {
		buf = newStreamBuffer()
		c.channels[id] = buf
	}
	return buf
}

// dropChannel 删除一个已结束的通道缓冲。
func (c *Client) dropChannel(id uint32) {
	c.chMu.Lock()
	delete(c.channels, id)
	c.chMu.Unlock()
}

// failChannels 在连接失效时结束所有流。
func (c *Client) failChannels(err error) {
	c.chMu.Lock()
	bufs := make([]*streamBuffer, 0, len(c.channels))
	for _, b := range c.channels {
		bufs = append(bufs, b)
	}
	c.chMu.Unlock()
	for _, b := range bufs {
		b.fail(err)
	}
}

// call 发送一次请求并等待响应。它不重试。
func (c *Client) call(ctx context.Context, method string, params map[string]any) (json.RawMessage, error) {
	return c.callWithID(ctx, c.reserveID(), method, params)
}

func (c *Client) forget(id uint64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// writeMessage 在 channel 0 写一条 JSON-RPC 消息。写法由连接当前模式决定，
// 但两种写法都走同一个串行写入器：并发调用不会把两条消息写成一行，短写也会写完。
func (c *Client) writeMessage(payload []byte) error {
	c.mu.Lock()
	framed := c.framed
	c.mu.Unlock()
	return c.w.WriteMessage(framed, payload)
}

// markFramedAfter 让读取循环在收到该 id 的响应后切换到 framed 模式。
func (c *Client) markFramedAfter(id uint64) {
	c.mu.Lock()
	c.framedAfter = id
	c.mu.Unlock()
}

// ProbeCapabilities 执行握手并核对能力：hello 加 rpc.discover。
//
// 即使结论是拒绝，返回的快照也包含拒绝理由，调用方应保存它。
// generation 或必需方法不满足时返回 ErrLuwuIncompatible。
func (c *Client) ProbeCapabilities(ctx context.Context, req runtime.ProbeRequest) (runtime.CapabilitySnapshot, error) {
	want := runtime.DefaultHelloExpectation()
	if req.Expectation != nil {
		want = *req.Expectation
	}
	node := req.Node
	if node == "" {
		node = c.node
	}

	params := map[string]any{
		"generation": want.Generation,
		"framed":     true,
	}
	id := c.reserveID()
	c.markFramedAfter(id)
	raw, err := c.callWithID(ctx, id, methodHello, params)
	if err != nil {
		if runtime.IsKind(err, runtime.ErrUnsupportedGeneration) {
			// 上游明确拒绝该代际：能力快照仍要留下拒绝理由。
			snap := runtime.CapabilitySnapshot{
				Node: node,
				Report: runtime.CapabilityReport{
					Decision: runtime.Rejected,
					Reasons:  []string{"unexpected_generation"},
				},
			}
			c.capMu.Lock()
			c.capability = snap
			c.capMu.Unlock()
			return snap, &runtime.Error{Kind: runtime.ErrLuwuIncompatible, Message: "generation rejected by core", Cause: err}
		}
		return runtime.CapabilitySnapshot{Node: node}, err
	}

	var hello helloResult
	if err := unmarshalResult(raw, &hello); err != nil {
		return runtime.CapabilitySnapshot{Node: node}, err
	}
	now := c.now()
	info := hello.toHelloInfo(now)
	report := runtime.EvaluateHello(info, want)

	snap := runtime.CapabilitySnapshot{Node: node, Hello: info, Report: report}

	// rpc.discover 返回同一份 OpenRPC 文档；规范化摘要用于与固定发行版比较。
	if rawDiscover, derr := c.call(ctx, methodRPCDiscover, map[string]any{}); derr == nil {
		var doc json.RawMessage
		if err := unmarshalResult(rawDiscover, &doc); err == nil && len(doc) > 0 {
			if digest, err := runtime.CanonicalDigest(doc); err == nil {
				snap.SchemaDigest = digest
				snap.SchemaDigestMatches = digest == runtime.PinnedSchemaDigest
			}
		}
	}

	c.capMu.Lock()
	c.capability = snap
	c.coreID = info.CoreID
	c.helloInfo = info
	c.capMu.Unlock()

	if report.Decision == runtime.Rejected {
		return snap, &runtime.Error{
			Kind:    runtime.ErrLuwuIncompatible,
			Message: "runtime rejected: " + firstReason(report.Reasons),
		}
	}
	return snap, nil
}

// reserveID 预留一个请求 id，供需要提前标记模式的调用使用。
func (c *Client) reserveID() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	return c.nextID
}

// callWithID 用给定的 id 发送请求。
//
// 已经取消的 ctx 一个字节都不写：请求没有发出去，因此也没有“结果不明”
// 的请求留在上游等回执。发送之后才到期的情况归下面的 select 分支。
func (c *Client) callWithID(ctx context.Context, id uint64, method string, params map[string]any) (json.RawMessage, error) {
	c.mu.Lock()
	if c.closed {
		err := c.closeErr
		c.mu.Unlock()
		if err == nil {
			err = errClientClosed
		}
		return nil, &runtime.Error{Kind: runtime.ErrUnreachable, Message: method, Cause: err}
	}
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return nil, &runtime.Error{Kind: runtime.ErrLuwuTimeout, Message: method, Cause: err}
	}
	ch := make(chan Response, 1)
	c.pending[id] = ch
	// 连接若在登记之后断了，shutdown 会把这个表整个释放，等待方不会留在这里。
	c.mu.Unlock()

	req := NewRequest(id, method, params)
	payload, err := json.Marshal(req)
	if err != nil {
		c.forget(id)
		return nil, &runtime.Error{Kind: runtime.ErrLuwuDecode, Message: "encode request", Cause: err}
	}
	if err := c.writeMessage(payload); err != nil {
		c.forget(id)
		return nil, &runtime.Error{Kind: runtime.ErrUnreachable, Message: method, Cause: err}
	}

	select {
	case resp := <-ch:
		if resp.Error != nil {
			return nil, resp.Error.ToError()
		}
		return resp.Result, nil
	case <-ctx.Done():
		c.forget(id)
		// 结果不明：调用方不得据此重发启动。
		return nil, &runtime.Error{Kind: runtime.ErrLuwuTimeout, Message: method, Cause: ctx.Err()}
	case <-c.done:
		c.forget(id)
		// 关闭时 end 先把结果投给每个等待者、再唤醒 done，因此这里先看一眼
		// 响应通道：连接是对端说错了话而关的，就要按解码类别报，而不是笼统一句不可达。
		select {
		case resp := <-ch:
			if resp.Error != nil {
				return nil, resp.Error.ToError()
			}
			return resp.Result, nil
		default:
		}
		return nil, &runtime.Error{Kind: runtime.ErrUnreachable, Message: method, Cause: c.closeCause()}
	}
}

// now 是观测时间来源，测试可覆盖。
func (c *Client) now() time.Time {
	if c.clock != nil {
		return c.clock()
	}
	return time.Now()
}

// ExecStructured 以固定 argv 执行无 PTY 命令。
// 超时会结束程序及其启动的程序；这与 run/wait 的等待超时不同。
func (c *Client) ExecStructured(ctx context.Context, req runtime.ExecRequest) (runtime.ExecResult, error) {
	params := map[string]any{"argv": req.Argv}
	if req.Cwd != "" {
		params["cwd"] = req.Cwd
	}
	if len(req.Env) > 0 {
		params["env"] = req.Env
	}
	if req.On != "" {
		params["on"] = req.On
	}
	if req.Timeout > 0 {
		params["timeout"] = req.Timeout.Seconds()
	}
	raw, err := c.call(ctx, methodMachineExec, params)
	if err != nil {
		return runtime.ExecResult{}, err
	}
	var res execResult
	if err := unmarshalResult(raw, &res); err != nil {
		return runtime.ExecResult{}, err
	}
	return runtime.ExecResult{
		ExitCode:  res.Code,
		Signal:    res.Signal,
		Stdout:    res.Stdout,
		Stderr:    res.Stderr,
		Truncated: res.Truncated,
		TimedOut:  res.TimedOut,
		Duration:  time.Duration(res.Ms) * time.Millisecond,
	}, nil
}

// StartOnce 发送一次 terminal.run。
//
// 它只发一次、不重试。首站固定 keep=false、rm=false、wait=false、no_parent=true：
// 不从控制服务继承终端父子身份，也不依赖自动 resume。
func (c *Client) StartOnce(ctx context.Context, req runtime.StartRequest) (runtime.StartReceipt, error) {
	params := map[string]any{
		"argv":            req.Argv,
		"keep":            req.Keep,
		"rm":              req.Remove,
		"wait":            req.Wait,
		"no_parent":       req.NoParent,
		"die_with_parent": false,
	}
	if req.Cwd != "" {
		params["cwd"] = req.Cwd
	}
	if len(req.Labels) > 0 {
		params["labels"] = req.Labels
	}
	if len(req.Env) > 0 {
		params["env"] = req.Env
	}
	if req.Name != "" {
		params["name"] = req.Name
	}
	if req.On != "" {
		params["on"] = req.On
	}

	raw, err := c.call(ctx, methodTerminalRun, params)
	if err != nil {
		return runtime.StartReceipt{}, err
	}
	var res runResult
	if err := unmarshalResult(raw, &res); err != nil {
		return runtime.StartReceipt{}, err
	}
	rec, err := res.toRecord()
	if err != nil {
		return runtime.StartReceipt{}, err
	}
	return runtime.StartReceipt{
		Address:      rec.Address,
		Record:       rec,
		Identity:     c.Identity(),
		Received:     c.now(),
		FirstMessage: rec.FirstMsg,
	}, nil
}

// GetTerminal 取单个终端记录。
func (c *Client) GetTerminal(ctx context.Context, ref runtime.TerminalRef) (runtime.TerminalRecord, error) {
	raw, err := c.call(ctx, methodTerminalGet, map[string]any{"terminal": terminalRefString(ref)})
	if err != nil {
		return runtime.TerminalRecord{}, err
	}
	var rec terminalJSON
	if err := unmarshalResult(raw, &rec); err != nil {
		return runtime.TerminalRecord{}, err
	}
	return rec.toRecord()
}

// ListIncludingFinished 取完整列表（all=true），含已结束记录。
func (c *Client) ListIncludingFinished(ctx context.Context, req runtime.ListRequest) ([]runtime.TerminalRecord, error) {
	params := map[string]any{"all": true}
	if len(req.OnlyLabels) > 0 {
		params["labels"] = req.OnlyLabels
	}
	raw, err := c.call(ctx, methodTerminalList, params)
	if err != nil {
		return nil, err
	}
	var res listResult
	if err := unmarshalResult(raw, &res); err != nil {
		return nil, err
	}
	out := make([]runtime.TerminalRecord, 0, len(res.Terminals))
	for _, t := range res.Terminals {
		rec, err := t.toRecord()
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	sortRecords(out)
	return out, nil
}

// Interrupt 发送 terminal.interrupt。它是输入动作，可能只中断当前 turn。
func (c *Client) Interrupt(ctx context.Context, ref runtime.TerminalRef, timeout time.Duration) (runtime.InterruptResult, error) {
	params := map[string]any{"terminal": terminalRefString(ref)}
	if timeout > 0 {
		params["timeout"] = timeout.Seconds()
	}
	raw, err := c.call(ctx, methodTerminalInterrupt, params)
	if err != nil {
		return runtime.InterruptResult{}, err
	}
	var res interruptResult
	if err := unmarshalResult(raw, &res); err != nil {
		return runtime.InterruptResult{}, err
	}
	return runtime.InterruptResult{Outcome: res.Outcome, Key: res.Key}, nil
}

// StopAndInspect 发送 terminal.kill 并返回观测到的记录。
// 回执只说明请求已被处理，不是自动释放分工占用的证据。
func (c *Client) StopAndInspect(ctx context.Context, ref runtime.TerminalRef) (runtime.StopResult, error) {
	raw, err := c.call(ctx, methodTerminalKill, map[string]any{"terminal": terminalRefString(ref)})
	if err != nil {
		return runtime.StopResult{}, err
	}
	var rec terminalJSON
	if err := unmarshalResult(raw, &rec); err != nil {
		return runtime.StopResult{}, err
	}
	record, err := rec.toRecord()
	if err != nil {
		return runtime.StopResult{}, err
	}
	return runtime.StopResult{
		Record:  record,
		Stopped: record.State == runtime.TerminalFinished,
	}, nil
}

// Keep 设置终端的 keep 标志。首站默认 keep=false；这里只为核对与新 shell 复现提供入口。
func (c *Client) Keep(ctx context.Context, ref runtime.TerminalRef, keep bool) (runtime.TerminalRecord, error) {
	raw, err := c.call(ctx, methodTerminalKeep, map[string]any{
		"terminal": terminalRefString(ref),
		"keep":     keep,
	})
	if err != nil {
		return runtime.TerminalRecord{}, err
	}
	var rec terminalJSON
	if err := unmarshalResult(raw, &rec); err != nil {
		return runtime.TerminalRecord{}, err
	}
	return rec.toRecord()
}

// Send 发送输入。首站不通过本包把浏览器输入直接送到节点：
// 输入必须先经控制服务的授权与串行队列。
func (c *Client) Send(ctx context.Context, ref runtime.TerminalRef, text string, force bool) error {
	raw, err := c.call(ctx, methodTerminalSend, map[string]any{
		"terminal": terminalRefString(ref),
		"text":     text,
		"force":    force,
	})
	if err != nil {
		return err
	}
	var res struct {
		Turn    uint64  `json:"turn"`
		Started *bool   `json:"started"`
		Status  *string `json:"status"`
	}
	if err := unmarshalResult(raw, &res); err != nil {
		return err
	}
	return nil
}

// DeliverInstructionOnce 向已核实的会话投递一次首条任务指令。
//
// 它走 terminal.send，只发一次、不重试：调用方在调用前已经写下了唯一的投递 claim。
// 回执里的 started 与 turn 是运行时的观测，可能为空；空值表示没有依据说 Agent 已经
// 开始工作，而不是“没有开始”。写入成功也不等于 Agent 收到。
func (c *Client) DeliverInstructionOnce(ctx context.Context, req runtime.InstructionRequest) (runtime.InstructionReceipt, error) {
	if req.Target.Address == "" || !req.Target.Complete() {
		return runtime.InstructionReceipt{}, &runtime.Error{
			Kind: runtime.ErrLuwuNotDelivered, Message: "instruction target is not a verified session",
		}
	}
	raw, err := c.call(ctx, methodTerminalSend, map[string]any{
		"terminal": string(req.Target.Address),
		"text":     req.Text,
		// force=false：不强制投递。运行时不接受时，控制服务要如实记录结果，
		// 而不是绕过它的判断再来一次。
		"force": false,
	})
	if err != nil {
		return runtime.InstructionReceipt{}, err
	}
	var res struct {
		Turn    uint64  `json:"turn"`
		Started *bool   `json:"started"`
		Status  *string `json:"status"`
		Reason  *string `json:"reason"`
	}
	if err := unmarshalResult(raw, &res); err != nil {
		return runtime.InstructionReceipt{}, err
	}
	receipt := runtime.InstructionReceipt{Sent: true, Started: res.Started, Received: c.now()}
	if res.Turn > 0 {
		turn := res.Turn
		receipt.Turn = &turn
	}
	if res.Reason != nil {
		receipt.Reason = *res.Reason
	}
	return receipt, nil
}

func terminalRefString(ref runtime.TerminalRef) string {
	if ref.Address != "" {
		return string(ref.Address)
	}
	return ref.Name
}
