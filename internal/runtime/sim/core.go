package sim

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
)

// Status 是终端记录里的 7501 自报状态。
type Status struct {
	State    string  `json:"state"`
	Kind     *string `json:"kind,omitempty"`
	Msg      string  `json:"msg,omitempty"`
	Title    string  `json:"title,omitempty"`
	App      string  `json:"app,omitempty"`
	Progress *int    `json:"progress,omitempty"`
}

// Foreground 是当前前台进程。
type Foreground struct {
	Pid  int      `json:"pid"`
	Name string   `json:"name"`
	Argv []string `json:"argv"`
	Cwd  string   `json:"cwd"`
}

// FirstMessage 是模板启动的首条消息结果。
type FirstMessage struct {
	Sent    bool    `json:"sent"`
	Started *bool   `json:"started,omitempty"`
	Turn    *uint64 `json:"turn,omitempty"`
	Reason  *string `json:"reason,omitempty"`
}

// Terminal 是模拟 core 保存的终端记录，字段与固定发行版 Terminal 一致。
type Terminal struct {
	Address       string            `json:"address"`
	Name          *string           `json:"name,omitempty"`
	Labels        map[string]string `json:"labels"`
	Argv          []string          `json:"argv"`
	Cwd           string            `json:"cwd"`
	State         string            `json:"state"`
	Reason        *string           `json:"reason,omitempty"`
	ExitCode      *int              `json:"exit_code,omitempty"`
	Signal        *int              `json:"signal,omitempty"`
	CreatedMs     int64             `json:"created_ms"`
	FinishedMs    *int64            `json:"finished_ms,omitempty"`
	Pid           *int              `json:"pid,omitempty"`
	Screen        string            `json:"screen"`
	Cols          int               `json:"cols"`
	Rows          int               `json:"rows"`
	Title         string            `json:"title"`
	Keep          bool              `json:"keep"`
	Identity      string            `json:"identity"`
	Parent        *string           `json:"parent,omitempty"`
	Template      *string           `json:"template,omitempty"`
	Status        *Status           `json:"status,omitempty"`
	StatusMs      *int64            `json:"status_ms,omitempty"`
	Reported      bool              `json:"reported"`
	Turn          uint64            `json:"turn"`
	Foreground    *Foreground       `json:"foreground,omitempty"`
	FirstMessage  *FirstMessage     `json:"first_message,omitempty"`
	Records       map[string]Status `json:"records,omitempty"`
	DieWithParent bool              `json:"die_with_parent"`
	Notify        bool              `json:"notify"`
	Rm            bool              `json:"rm"`
}

// Option 配置模拟 core。
type Option func(*Core)

// WithVersion 设置 core 报告的版本。
func WithVersion(v string) Option { return func(c *Core) { c.version = v } }

// WithGeneration 设置 core 报告的协议代际。
func WithGeneration(g uint32) Option { return func(c *Core) { c.generation = g } }

// WithFeatures 设置 hello 声明的 feature。传 nil 表示声明首站已知的两个 feature。
func WithFeatures(f []string) Option {
	return func(c *Core) { c.features = append([]string{}, f...) }
}

// WithoutFeature 从 hello 声明中移除某个 feature。
func WithoutFeature(name string) Option {
	return func(c *Core) {
		out := c.features[:0]
		for _, f := range c.features {
			if f != name {
				out = append(out, f)
			}
		}
		c.features = out
	}
}

// WithKeepsRunningAfterLogout 设置 hello 的 keeps_running_after_logout 字段。
func WithKeepsRunningAfterLogout(v *bool) Option {
	return func(c *Core) { c.keepsRunning = v }
}

// WithoutMethods 从 hello 方法表中移除若干方法，用于模拟能力缺失。
func WithoutMethods(methods ...string) Option {
	return func(c *Core) {
		drop := map[string]bool{}
		for _, m := range methods {
			drop[m] = true
		}
		out := c.methods[:0]
		for _, m := range c.methods {
			if !drop[m] {
				out = append(out, m)
			}
		}
		c.methods = out
	}
}

// WithClock 设置模拟 core 的时间来源。
func WithClock(fn func() time.Time) Option {
	return func(c *Core) {
		c.clock = fn
		c.coreStartedAt = fn().Add(-time.Hour)
	}
}

// Core 是模拟的 hc v0.1.23 core。
//
// 它按固定协议应答，并允许注入故障：启动回执丢失、记录丢失、控制服务重启、
// keep 产生新 shell。它不模拟真实 PTY、真实 CLI 或 SSH。
type Core struct {
	mu sync.Mutex

	// coreID 是 CoreInfo.id。固定发行版语义是“永久随机 id，只在状态被清空时重置”，
	// 因此它跨 core 重启保持不变；只有 WipeState 会换一个新的。
	coreID string
	// corePid 是 server.status.pid 的模拟值：core 进程换过它就变。
	corePid int
	// coreStartedAt 与 uptime_ms 对应：core 进程已经运行了多久。
	coreStartedAt time.Time
	// holderInstance / holderPid 是 HolderInfo 的进程级事实。
	holderInstance string
	holderPid      int

	name         string
	version      string
	generation   uint32
	features     []string
	methods      []string
	keepsRunning *bool

	seq          uint64
	nextTerminal int
	nextChannel  uint32
	terminals    map[string]*Terminal
	conns        []*wireConn
	subs         []*simSub

	// faults 是故障注入开关。
	dropResponse map[string]int
	// spawnPending 使下一次 terminal.run 直接留下 spawn_pending 占位。
	spawnPending bool
	// runErrorAfterStart 使接下来的若干次 terminal.run 先启动程序再回错误。
	runErrorAfterStart int
	// runCount 记录实际创建过的终端数（含已删除），用于证明启动次数。
	runCount int
	// instructionTexts 记录每个终端实际收到的输入正文。它是“接收端收到几次”
	// 的证据，与控制服务调用了多少次是两回事。
	instructionTexts map[string][]string
	// instructionTotal 是全部终端收到的输入总次数。
	instructionTotal int
	// sendStarted 是 terminal.send 回执里 started 的取值；为 nil 表示运行时未上报。
	sendStarted *bool

	clock func() time.Time
}

// NewCore 创建模拟 core。
func NewCore(opts ...Option) *Core {
	c := &Core{
		coreID:         "core-sim-0001",
		corePid:        4242,
		coreStartedAt:  time.Now().Add(-time.Hour),
		holderInstance: "holder-instance-1",
		holderPid:      4243,
		name:           "sim-host",
		version:        "0.1.23",
		generation:     1,
		features:       []string{"automatic_input", "resize_notifications"},
		keepsRunning:   boolPtr(false),
		terminals:      map[string]*Terminal{},
		dropResponse:   map[string]int{},
		clock:          time.Now,
	}
	c.methods = simMethods()
	for _, o := range opts {
		o(c)
	}
	return c
}

func simMethods() []string {
	return []string{
		"hello", "rpc.discover", "server.status", "terminal.run", "terminal.list",
		"terminal.get", "terminal.attach", "terminal.send", "terminal.interrupt",
		"terminal.kill", "terminal.keep", "terminal.wait", "terminal.read",
		"events.subscribe", "machine.exec", "doc.get", "doc.set", "templates.list",
	}
}

func boolPtr(b bool) *bool { return &b }

// ID 返回 CoreInfo.id。按固定发行版语义它是“永久随机 id，只在状态被清空时重置”，
// 因此 RestartCore 不改变它，只有 WipeState 改变它。
func (c *Core) ID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.coreID
}

// ProcessIdentity 返回模拟 core 当前的节点进程级身份证据（来自模拟的 server.status）。
// 这些值是 L1 夹具：真实 hc 上的取值须由实机核对提供。
func (c *Core) ProcessIdentity() runtime.NodeProcessIdentity {
	c.mu.Lock()
	defer c.mu.Unlock()
	return runtime.NodeProcessIdentity{
		CoreID:         c.coreID,
		CorePid:        c.corePid,
		CoreUptimeMs:   c.clock().Sub(c.coreStartedAt).Milliseconds(),
		HolderInstance: c.holderInstance,
		HolderPid:      c.holderPid,
	}
}

// Now 返回模拟 core 的当前时间。
func (c *Core) Now() time.Time { return c.clock() }

// Terminals 返回当前保存的终端记录副本，按地址排序。
func (c *Core) Terminals() []Terminal {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Terminal, 0, len(c.terminals))
	for _, t := range c.terminals {
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Address < out[j].Address })
	return out
}

// RunCount 返回模拟 core 实际创建过的终端数。测试用它证明“启动至多一次”。
func (c *Core) RunCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runCount
}

// InstructionCount 返回某个终端实际收到的输入次数。它是“接收端收到几次”的证据。
func (c *Core) InstructionCount(addr string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.instructionTexts[addr])
}

// InstructionTotal 返回全部终端实际收到的输入总次数。
func (c *Core) InstructionTotal() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.instructionTotal
}

// InstructionTexts 返回某个终端按顺序收到的输入正文，用于核对内容完整送达。
func (c *Core) InstructionTexts(addr string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.instructionTexts[addr]))
	out = append(out, c.instructionTexts[addr]...)
	return out
}

// Serve 在一个内存连接上接受一个控制端。返回的连接可在测试中直接关闭以模拟断链。
func (c *Core) Serve(nc net_Conn) *wireConn {
	wc := newWireConn(nc)
	c.mu.Lock()
	c.conns = append(c.conns, wc)
	c.mu.Unlock()
	go c.runConn(wc)
	return wc
}

func (c *Core) runConn(wc *wireConn) {
	defer wc.close()
	for {
		wc.smu.Lock()
		framed := wc.framed
		wc.smu.Unlock()
		if !framed {
			line, err := wc.br.ReadBytes('\n')
			if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
				c.handleRPC(wc, trimmed)
			}
			if err != nil {
				return
			}
			continue
		}
		f, err := readWireFrame(wc.br)
		if err != nil {
			return
		}
		c.handleFrame(wc, f)
	}
}

// wireRequest 是一条 JSON-RPC 请求。
type wireRequest struct {
	ID     *uint64        `json:"id"`
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

func (c *Core) handleRPC(wc *wireConn, line []byte) {
	var req wireRequest
	if err := json.Unmarshal(line, &req); err != nil {
		return
	}
	if req.ID == nil {
		return
	}
	result, rpcErr, switchFramed := c.dispatch(wc, req)

	// 故障注入：吞掉这一次响应。core 已完成动作，控制端却看不到回执。
	if c.shouldDrop(req.Method) {
		return
	}

	var out []byte
	if rpcErr != nil {
		out, _ = json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      *req.ID,
			"error":   rpcErr,
		})
	} else {
		out, _ = json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      *req.ID,
			"result":  result,
		})
	}
	wc.smu.Lock()
	alreadyFramed := wc.framed
	wc.smu.Unlock()
	if alreadyFramed {
		// framed 模式的响应必须走帧，不能混写 JSON 行。
		_ = wc.writeFrame(wireFrame{channel: 0, kind: kindData, payload: append(out, '\n')})
	} else {
		_ = wc.writePlain(out)
	}

	if switchFramed {
		// 握手响应写完之后才切换二进制帧。
		wc.smu.Lock()
		wc.framed = true
		wc.smu.Unlock()
	}
}

func (c *Core) shouldDrop(method string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.dropResponse[method]; n > 0 {
		c.dropResponse[method] = n - 1
		return true
	}
	return false
}

func rpcError(kind, message string) map[string]any {
	return map[string]any{
		"code":    -32000,
		"message": message,
		"data":    map[string]any{"kind": kind, "hint": message},
	}
}

func (c *Core) dispatch(wc *wireConn, req wireRequest) (result any, rpcErr map[string]any, switchFramed bool) {
	switch req.Method {
	case "hello":
		return c.hello(wc, req.Params)
	case "rpc.discover":
		return c.discover(), nil, false
	case "terminal.run":
		return c.terminalRun(wc, req.Params)
	case "terminal.list":
		return c.terminalList(req.Params), nil, false
	case "terminal.get":
		return c.terminalGet(req.Params)
	case "terminal.attach":
		return c.terminalAttach(wc, req.Params)
	case "terminal.kill":
		return c.terminalKill(req.Params)
	case "terminal.interrupt":
		return map[string]any{"outcome": "interrupted", "key": "ctrl-c"}, nil, false
	case "terminal.keep":
		return c.terminalKeep(req.Params)
	case "terminal.send":
		return c.terminalSend(req.Params)
	case "events.subscribe":
		return c.eventsSubscribe(wc, req.Params)
	case "server.status":
		return c.serverStatus(), nil, false
	case "machine.exec":
		return map[string]any{
			"stdout": "", "stderr": "", "truncated": false, "timed_out": false,
			"ms": 1, "code": 0, "signal": nil,
		}, nil, false
	default:
		return nil, rpcError("invalid_params", "unknown method "+req.Method), false
	}
}

func (c *Core) hello(wc *wireConn, params map[string]any) (any, map[string]any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if g, ok := numberFrom(params["generation"]); ok && uint32(g) != c.generation {
		return nil, rpcError("unsupported_generation", "generation not supported"), false
	}
	framed, _ := params["framed"].(bool)
	if framed {
		// 先记下请求，切换发生在响应之后。
		defer func() {}()
	}
	result := map[string]any{
		"generation": c.generation,
		"version":    c.version,
		"core":       map[string]any{"id": c.coreID, "name": c.name},
		"framed":     framed,
		"methods":    append([]string{}, c.methods...),
		"features":   append([]string{}, c.features...),
	}
	if c.keepsRunning != nil {
		result["keeps_running_after_logout"] = *c.keepsRunning
	} else {
		result["keeps_running_after_logout"] = nil
	}
	return result, nil, framed
}

func (c *Core) discover() any {
	return map[string]any{
		"openrpc": "1.2.6",
		"info": map[string]any{
			"title":   "herdr-core API (simulated)",
			"version": c.versionOrNow(),
		},
		"methods": []any{},
	}
}

func (c *Core) versionOrNow() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.version
}

func (c *Core) terminalRun(wc *wireConn, params map[string]any) (any, map[string]any, bool) {
	c.mu.Lock()
	c.runCount++
	c.nextTerminal++
	addr := fmt.Sprintf("t%d", c.nextTerminal)
	argv := stringSlice(params["argv"])
	cwd, _ := params["cwd"].(string)
	labels := stringMap(params["labels"])
	keep, _ := params["keep"].(bool)
	rm, _ := params["rm"].(bool)
	now := c.clock()

	rec := &Terminal{
		Address:       addr,
		Labels:        labels,
		Argv:          argv,
		Cwd:           cwd,
		State:         "live",
		CreatedMs:     now.UnixMilli(),
		Pid:           intPtr(1000 + c.nextTerminal),
		Screen:        "exact",
		Cols:          200,
		Rows:          120,
		Title:         "sim",
		Keep:          keep,
		Identity:      "sim-term",
		DieWithParent: false,
		Notify:        true,
		Rm:            rm,
	}
	if name, ok := params["name"].(string); ok && name != "" {
		rec.Name = &name
	}
	if c.spawnPending {
		c.spawnPending = false
		reason := "spawn_pending"
		rec.Reason = &reason
		rec.Pid = nil
	}
	if rec.Labels == nil {
		rec.Labels = map[string]string{}
	}
	c.terminals[addr] = rec

	payload := *rec
	failAfterStart := false
	if c.runErrorAfterStart > 0 {
		c.runErrorAfterStart--
		failAfterStart = true
	}
	c.mu.Unlock()

	c.pushEvent("created", addr, payload)
	if failAfterStart {
		// 程序已经启动了，但调用方收到的是一个明确的错误：它不能据此认为
		// 什么都没发生，更不能据此再启动一次。
		return nil, rpcError("spawn_failed", "spawned, but the receipt could not be delivered"), false
	}
	return payload, nil, false
}

func (c *Core) terminalList(params map[string]any) any {
	c.mu.Lock()
	defer c.mu.Unlock()
	all, _ := params["all"].(bool)
	filter := stringMap(params["labels"])

	var terms []Terminal
	hidden := 0
	for _, t := range c.terminals {
		if t.State == "finished" && !all {
			hidden++
			continue
		}
		if !labelsMatch(t.Labels, filter) {
			continue
		}
		terms = append(terms, *t)
	}
	sort.Slice(terms, func(i, j int) bool { return terms[i].Address < terms[j].Address })
	if terms == nil {
		terms = []Terminal{}
	}
	return map[string]any{"terminals": terms, "hidden_finished": hidden, "machines": []any{}}
}

func labelsMatch(labels, filter map[string]string) bool {
	for k, v := range filter {
		if labels[k] != v {
			return false
		}
	}
	return true
}

func (c *Core) terminalGet(params map[string]any) (any, map[string]any, bool) {
	addr, _ := params["terminal"].(string)
	c.mu.Lock()
	defer c.mu.Unlock()
	rec, ok := c.terminals[addr]
	if !ok {
		return nil, rpcError("not_found", "no terminal "+addr), false
	}
	return *rec, nil, false
}

func (c *Core) terminalAttach(wc *wireConn, params map[string]any) (any, map[string]any, bool) {
	addr, _ := params["terminal"].(string)
	c.mu.Lock()
	rec, ok := c.terminals[addr]
	if !ok {
		c.mu.Unlock()
		return nil, rpcError("not_found", "no terminal "+addr), false
	}
	if rec.Reason != nil && *rec.Reason == "spawn_pending" {
		c.mu.Unlock()
		return nil, rpcError("unavailable", "spawn pending"), false
	}
	c.nextChannel++
	ch := c.nextChannel
	stream := newSimStream(ch, wc)
	wc.smu.Lock()
	wc.streams[ch] = stream
	wc.smu.Unlock()
	record := *rec
	c.mu.Unlock()

	// 附加回复必须先于流帧。
	go func() {
		time.Sleep(time.Millisecond)
		stream.push([]byte("\x1b[2J\x1b[Hsim-screen\r\n"))
	}()

	return map[string]any{
		"channel":              ch,
		"terminal":             record,
		"resize_notifications": true,
		"automatic_input":      true,
	}, nil, true
}

func (c *Core) terminalKill(params map[string]any) (any, map[string]any, bool) {
	addr, _ := params["terminal"].(string)
	c.mu.Lock()
	rec, ok := c.terminals[addr]
	if !ok {
		c.mu.Unlock()
		return nil, rpcError("not_found", "no terminal "+addr), false
	}
	reason := "killed"
	exit := 137
	rec.State = "finished"
	rec.Reason = &reason
	rec.ExitCode = &exit
	rec.Foreground = nil
	finished := c.clock().UnixMilli()
	rec.FinishedMs = &finished
	payload := *rec
	c.mu.Unlock()

	c.pushEvent("finished", addr, map[string]any{
		"reason": reason, "exit_code": exit, "signal": nil, "finished_ms": finished,
	})
	return payload, nil, false
}

func (c *Core) terminalKeep(params map[string]any) (any, map[string]any, bool) {
	addr, _ := params["terminal"].(string)
	keep, _ := params["keep"].(bool)
	c.mu.Lock()
	defer c.mu.Unlock()
	rec, ok := c.terminals[addr]
	if !ok {
		return nil, rpcError("not_found", "no terminal "+addr), false
	}
	rec.Keep = keep
	payload := *rec
	go c.pushEvent("keep", addr, map[string]any{"keep": keep})
	return payload, nil, false
}

// terminalSend 把输入写进终端，并如实回报运行时自己知道的那一点事。
//
// 回执里的 started 与 status 来自运行时的观测，不是控制服务的推断：夹具默认
// started 为空（未上报），需要时由 SetSendStarted 明确设置。收到输入的终端会
// 记录一条收到的事实，测试用它证明“接收端至多收到一次”，而不是证明控制服务
// 调用了几次。
func (c *Core) terminalSend(params map[string]any) (any, map[string]any, bool) {
	addr, _ := params["terminal"].(string)
	text, _ := params["text"].(string)
	c.mu.Lock()
	defer c.mu.Unlock()
	rec, ok := c.terminals[addr]
	if !ok {
		return nil, rpcError("not_found", "no terminal "+addr), false
	}
	if rec.State != "live" {
		// 已经结束的终端不接受输入：写入会落到一个不存在的程序上。
		return nil, rpcError("finished", "terminal "+addr+" is not live"), false
	}
	if c.instructionTexts == nil {
		c.instructionTexts = map[string][]string{}
	}
	c.instructionTexts[addr] = append(c.instructionTexts[addr], text)
	c.instructionTotal++

	rec.Turn++
	result := map[string]any{"turn": rec.Turn, "status": nil, "started": nil}
	if rec.Status != nil {
		result["status"] = rec.Status.State
	}
	if c.sendStarted != nil {
		result["started"] = *c.sendStarted
		// 运行时报了 started=true，就说明它自己认为工作已经开始：
		// 这与“输入已写入”是两件事，但对下一次就绪判断同样有意义。
		if *c.sendStarted {
			now := c.clock().UnixMilli()
			rec.Status = &Status{State: "working", Msg: "turn " + fmt.Sprint(rec.Turn)}
			rec.StatusMs = &now
			rec.Reported = true
			result["status"] = "working"
		}
	}
	return result, nil, false
}

func (c *Core) eventsSubscribe(wc *wireConn, params map[string]any) (any, map[string]any, bool) {
	c.mu.Lock()
	c.nextChannel++
	ch := c.nextChannel
	filter := stringMap(params["labels"])
	only, _ := params["terminal"].(string)

	sub := &simSub{ch: ch, conn: wc, seq: c.seq, labels: filter, terminal: only}
	c.subs = append(c.subs, sub)

	var terms []Terminal
	for _, t := range c.terminals {
		if only != "" && t.Address != only {
			continue
		}
		if !labelsMatch(t.Labels, filter) {
			continue
		}
		terms = append(terms, *t)
	}
	sort.Slice(terms, func(i, j int) bool { return terms[i].Address < terms[j].Address })
	if terms == nil {
		terms = []Terminal{}
	}
	seq := c.seq
	c.mu.Unlock()

	return map[string]any{
		"seq":       seq,
		"terminals": terms,
		"channel":   ch,
	}, nil, true
}

func (c *Core) serverStatus() any {
	c.mu.Lock()
	defer c.mu.Unlock()
	holder := map[string]any{
		"pid":       c.holderPid,
		"instance":  c.holderInstance,
		"current":   true,
		"terminals": len(c.terminals),
	}
	return map[string]any{
		"core":                       map[string]any{"id": c.coreID, "name": c.name},
		"version":                    c.version,
		"pid":                        c.corePid,
		"uptime_ms":                  c.clock().Sub(c.coreStartedAt).Milliseconds(),
		"live":                       len(c.terminals),
		"finished":                   0,
		"holder":                     holder,
		"holders":                    []any{holder},
		"keeps_running_after_logout": c.keepsRunning,
	}
}

// handleFrame 处理 framed 模式下的流内帧。
func (c *Core) handleFrame(wc *wireConn, f wireFrame) {
	if f.channel == 0 && f.kind == kindData {
		c.handleRPC(wc, bytes.TrimSpace(f.payload))
		return
	}
	wc.smu.Lock()
	stream := wc.streams[f.channel]
	wc.smu.Unlock()
	if stream == nil {
		return
	}
	switch f.kind {
	case kindCredit:
		if len(f.payload) == 4 {
			n := int(uint32(f.payload[0]) | uint32(f.payload[1])<<8 | uint32(f.payload[2])<<16 | uint32(f.payload[3])<<24)
			stream.give(n)
		}
	case kindClose:
		// viewer 关闭：core 回一条空 CLOSE。
		wc.smu.Lock()
		delete(wc.streams, f.channel)
		wc.smu.Unlock()
		_ = wc.sendFrame(wireFrame{channel: f.channel, kind: kindClose})
	case kindResize, kindFocus, kindFacts, kindAutomaticInput:
		// 尺寸/焦点/facts/自动回复不影响模拟 core 的终端内容。
	}
}

func stringSlice(v any) []string {
	list, ok := v.([]any)
	if !ok {
		if ss, ok := v.([]string); ok {
			return ss
		}
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func stringMap(v any) map[string]string {
	m, ok := v.(map[string]any)
	if !ok {
		if ms, ok := v.(map[string]string); ok {
			return ms
		}
		return nil
	}
	out := make(map[string]string, len(m))
	for k, item := range m {
		if s, ok := item.(string); ok {
			out[k] = s
		}
	}
	return out
}

func numberFrom(v any) (float64, bool) {
	f, ok := v.(float64)
	return f, ok
}

func intPtr(v int) *int { return &v }

// MethodsForTest 返回 hello 声明的方法表，供测试比对。
func (c *Core) MethodsForTest() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string{}, c.methods...)
}
