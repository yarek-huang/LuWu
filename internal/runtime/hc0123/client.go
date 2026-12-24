package hc0123

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
}

// Dial 在已建立的传输上完成握手并返回连接。
// 握手失败时返回的结论仍可用于诊断：调用方应把 CapabilityReport 记入能力快照。
func Dial(ctx context.Context, node runtime.NodeID, tr io.ReadWriteCloser) (*Client, runtime.CapabilitySnapshot, error) {
	c := &Client{
		node:     node,
		tr:       tr,
		br:       bufio.NewReaderSize(tr, 64*1024),
		w:        NewWriter(tr),
		pending:  make(map[uint64]chan Response),
		channels: make(map[uint32]*streamBuffer),
		done:     make(chan struct{}),
	}
	go c.readLoop()

	snap, err := c.ProbeCapabilities(ctx, runtime.ProbeRequest{Node: node})
	if err != nil {
		return c, snap, err
	}
	if snap.Report.Decision == runtime.Rejected {
		return c, snap, &runtime.Error{
			Kind:    runtime.ErrLuwuIncompatible,
			Message: "runtime rejected: " + firstReason(snap.Report.Reasons),
		}
	}
	return c, snap, nil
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
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.mu.Unlock()
	err := c.tr.Close()
	close(c.done)
	c.failChannels(errors.New("connection closed"))
	return err
}

// readLoop 是唯一的读取方。plain 模式按行读，framed 模式按帧读；
// 握手响应到达并把连接切换为 framed 之后才开始读帧。
func (c *Client) readLoop() {
	for {
		c.mu.Lock()
		framed := c.framed
		c.mu.Unlock()

		if framed {
			frame, err := ReadFrame(c.br)
			if err != nil {
				c.fail(err)
				return
			}
			c.handleFrame(frame)
			continue
		}

		line, err := c.br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			c.handleMessage(bytes.TrimSpace(line))
		}
		if err != nil {
			c.fail(err)
			return
		}
	}
}

// handleFrame 分发一帧。channel 0 的 DATA 是 JSON-RPC 消息，其余通道是流数据；
// 订阅通道上的 DATA 是事件 JSON 行，由订阅自行切行。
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
		// 未知 kind（例如同版本 master 的 SIZE_CONTROL）不改变流状态。
	}
}

// handleMessage 处理一条 JSON-RPC 消息：响应或通知。
func (c *Client) handleMessage(raw []byte) {
	var probe struct {
		ID     *uint64         `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return
	}
	if probe.ID == nil {
		// 通知：订阅相关。收到通知的连接也可能是订阅通道。
		c.handleNotification(probe.Method, probe.Params)
		return
	}
	var resp Response
	if err := json.Unmarshal(raw, &resp); err != nil {
		return
	}

	c.mu.Lock()
	ch := c.pending[*probe.ID]
	delete(c.pending, *probe.ID)
	if c.framedAfter != 0 && c.framedAfter == *probe.ID {
		// 握手响应之后切换二进制帧。
		c.framed = true
		c.framedAfter = 0
	}
	c.mu.Unlock()

	if ch != nil {
		select {
		case ch <- resp:
		default:
		}
	}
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

// fail 记录连接错误并唤醒所有等待方。
func (c *Client) fail(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.closeErr = err
	pending := c.pending
	c.pending = make(map[uint64]chan Response)
	c.mu.Unlock()

	for id, ch := range pending {
		select {
		case ch <- Response{Error: &RPCError{Code: -32000, Message: err.Error(), Data: &RPCData{Kind: string(runtime.ErrUnreachable)}}}:
		default:
		}
		delete(pending, id)
	}
	c.failChannels(err)
	if sub := c.subscription(); sub != nil {
		sub.fail(err)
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
	c.mu.Lock()
	if c.closed {
		err := c.closeErr
		c.mu.Unlock()
		if err == nil {
			err = errors.New("connection closed")
		}
		return nil, &runtime.Error{Kind: runtime.ErrUnreachable, Message: method, Cause: err}
	}
	c.nextID++
	id := c.nextID
	ch := make(chan Response, 1)
	c.pending[id] = ch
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
		return nil, &runtime.Error{Kind: runtime.ErrUnreachable, Message: method}
	}
}

func (c *Client) forget(id uint64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// writeMessage 在 channel 0 写一条 JSON-RPC 消息。
func (c *Client) writeMessage(payload []byte) error {
	c.mu.Lock()
	framed := c.framed
	c.mu.Unlock()
	if framed {
		return c.w.WriteData(ChannelJSONRPC, append(payload, '\n'))
	}
	_, err := c.tr.Write(append(payload, '\n'))
	return err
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

// callWithID 用预先保留的 id 发送请求。
func (c *Client) callWithID(ctx context.Context, id uint64, method string, params map[string]any) (json.RawMessage, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, &runtime.Error{Kind: runtime.ErrUnreachable, Message: method}
	}
	ch := make(chan Response, 1)
	c.pending[id] = ch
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
		return nil, &runtime.Error{Kind: runtime.ErrLuwuTimeout, Message: method, Cause: ctx.Err()}
	case <-c.done:
		c.forget(id)
		return nil, &runtime.Error{Kind: runtime.ErrUnreachable, Message: method}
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
