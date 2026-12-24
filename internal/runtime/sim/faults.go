package sim

import (
	"encoding/json"
	"time"
)

// simSub 是一条事件订阅。
type simSub struct {
	ch       uint32
	conn     *wireConn
	seq      uint64
	labels   map[string]string
	terminal string
	// missed 为真时下一条事件前先发 missed 快照，模拟订阅落后。
	missed bool
	// paused 为真时不投递事件，用于模拟消费者落后。
	paused bool
}

// DropNextResponse 让接下来的 n 次指定方法调用不回响应。core 仍会完成动作，
// 用于复现“启动回执丢失”。
func (c *Core) DropNextResponse(method string, n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropResponse[method] = n
}

// SetSpawnPending 让下一次 terminal.run 留下 spawn_pending 占位：
// 原程序可能已经启动，core 不凭猜测清掉 claim 或再起一个。
func (c *Core) SetSpawnPending(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.spawnPending = v
}

// SetRunErrorAfterStart 让接下来的 n 次 terminal.run 先真的启动程序，再回一个
// RPC 错误。这是最危险的一种不明结果：调用方拿到了明确的错误，而程序已经跑起来。
// 收到这种错误的执行只能记成 unknown，绝不能据此再发一次启动。
func (c *Core) SetRunErrorAfterStart(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.runErrorAfterStart = n
}

// SetSendStarted 设置 terminal.send 回执里 started 的取值：true / false 是运行时的
// 明确上报，nil 表示没有上报。nil 与 false 都不是“Agent 没开始工作”，只是没依据。
func (c *Core) SetSendStarted(started *bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sendStarted = started
}

// WipeRecords 丢弃全部终端记录，模拟记录丢失。
// 之后 terminal.list 是空的，但原进程可能仍在运行。
func (c *Core) WipeRecords() {
	c.mu.Lock()
	c.terminals = map[string]*Terminal{}
	c.mu.Unlock()
	c.closeAllStreams()
}

// WipeState 模拟状态被清空：记录丢失，且 CoreInfo.id 换成新的随机 id。
// 这是固定发行版里 core.id 唯一会变化的时机，因此它同时也让旧地址与旧记录都不可信。
func (c *Core) WipeState() {
	c.mu.Lock()
	c.terminals = map[string]*Terminal{}
	c.coreID = c.coreID + "-wiped"
	c.seq = 0
	c.subs = nil
	c.mu.Unlock()
	c.closeAllStreams()
}

// RestartCore 模拟 core 进程重启：core 进程 pid 变化、uptime 归零、seq 归零。
// 按固定发行版 CoreInfo 语义，core.id 是“永久随机 id，只在状态被清空时重置”，
// 所以这里 **不** 改变 core.id——重启本身不体现为 id 变化。
// withRecords 为真时保留终端记录（holder 仍拥有终端），屏幕标为 inexact；
// 为假时记录全部丢失。
func (c *Core) RestartCore(withRecords bool) {
	c.mu.Lock()
	c.corePid++
	c.coreStartedAt = c.clock()
	c.seq = 0
	if !withRecords {
		c.terminals = map[string]*Terminal{}
	} else {
		for _, t := range c.terminals {
			// core 崩溃后历史可能不全。
			t.Screen = "inexact"
		}
	}
	c.subs = nil
	c.mu.Unlock()
	c.closeAllStreams()
}

// RestartHolder 模拟 holder 进程重启：holder 实例与 pid 变化，它运行的终端全部丢失
// （keep 会原地等待新 shell）。core 进程与 core.id 都不变。
func (c *Core) RestartHolder() {
	c.mu.Lock()
	c.holderPid++
	c.holderInstance = c.holderInstance + "-next"
	for _, t := range c.terminals {
		if t.State == "live" {
			reason := "holder_lost"
			t.Reason = &reason
			t.Pid = nil
			t.Foreground = nil
		}
	}
	c.mu.Unlock()
	c.closeAllStreams()
}

func (c *Core) closeAllStreams() {
	c.mu.Lock()
	conns := append([]*wireConn(nil), c.conns...)
	c.mu.Unlock()
	for _, wc := range conns {
		wc.smu.Lock()
		streams := make([]*simStream, 0, len(wc.streams))
		for _, s := range wc.streams {
			streams = append(streams, s)
		}
		wc.streams = map[uint32]*simStream{}
		wc.smu.Unlock()
		for _, s := range streams {
			s.closeWith("{\"reason\":\"holder_lost\",\"exit_code\":null,\"signal\":null}")
		}
	}
}

// LoseProgram 模拟 keep 的终端丢失原程序：记录仍是 live，
// reason=signaled，pid 与 foreground 被清空。这不等同于程序退出。
func (c *Core) LoseProgram(addr string) bool {
	c.mu.Lock()
	rec, ok := c.terminals[addr]
	if !ok {
		c.mu.Unlock()
		return false
	}
	reason := "signaled"
	signal := 9
	rec.Reason = &reason
	rec.Signal = &signal
	rec.Pid = nil
	rec.Foreground = nil
	rec.Keep = true
	c.mu.Unlock()

	c.pushEvent("lost", addr, map[string]any{
		"reason": reason, "exit_code": nil, "signal": signal, "finished_ms": nil,
	})
	return true
}

// SpawnReplacement 模拟 keep 起了新 shell：整条记录被替换，
// 地址不变但创建时间与 pid 都不同。原命令不会重跑。
func (c *Core) SpawnReplacement(addr string, pid int) bool {
	c.mu.Lock()
	rec, ok := c.terminals[addr]
	if !ok {
		c.mu.Unlock()
		return false
	}
	rec.State = "live"
	rec.Reason = nil
	rec.Signal = nil
	rec.ExitCode = nil
	rec.FinishedMs = nil
	rec.CreatedMs = c.clock().UnixMilli() + 1000
	rec.Pid = intPtr(pid)
	rec.Keep = true
	rec.Screen = "exact"
	rec.Title = "shell"
	payload := *rec
	c.mu.Unlock()

	c.pushEvent("restarted", addr, payload)
	return true
}

// Finish 模拟程序以确定结果结束。
func (c *Core) Finish(addr, reason string, exitCode int) bool {
	c.mu.Lock()
	rec, ok := c.terminals[addr]
	if !ok {
		c.mu.Unlock()
		return false
	}
	// finished 之前程序自报状态先被清空。
	rec.Status = nil
	rec.Reported = true
	rec.State = "finished"
	rec.Reason = &reason
	rec.ExitCode = &exitCode
	rec.Foreground = nil
	finished := c.clock().UnixMilli()
	rec.FinishedMs = &finished
	c.mu.Unlock()

	c.pushEvent("status", addr, map[string]any{
		"status": nil, "records": map[string]any{}, "reported": true, "status_ms": nil,
	})
	c.pushEvent("finished", addr, map[string]any{
		"reason": reason, "exit_code": exitCode, "signal": nil, "finished_ms": finished,
	})
	return true
}

// ReportStatus 模拟程序通过 OSC 7501 自报状态。
func (c *Core) ReportStatus(addr, state string, kind string) bool {
	c.mu.Lock()
	rec, ok := c.terminals[addr]
	if !ok {
		c.mu.Unlock()
		return false
	}
	now := c.clock().UnixMilli()
	st := &Status{State: state, Msg: state}
	if kind != "" {
		k := kind
		st.Kind = &k
	}
	rec.Status = st
	rec.StatusMs = &now
	rec.Reported = true
	c.mu.Unlock()

	c.pushEvent("status", addr, map[string]any{
		"status": st, "records": map[string]any{}, "reported": true, "status_ms": now,
	})
	return true
}

// pushEvent 递增 seq 并把事件投递给所有订阅。
func (c *Core) pushEvent(kind, terminal string, data any) {
	c.mu.Lock()
	c.seq++
	seq := c.seq
	subs := append([]*simSub(nil), c.subs...)
	c.mu.Unlock()

	for _, sub := range subs {
		if sub.terminal != "" && sub.terminal != terminal {
			continue
		}
		if sub.paused {
			continue
		}
		msg := map[string]any{
			"jsonrpc": "2.0",
			"method":  "event",
			"params": map[string]any{
				"seq":      seq,
				"type":     kind,
				"terminal": terminal,
				"data":     data,
			},
		}
		line, err := json.Marshal(msg)
		if err != nil {
			continue
		}
		_ = sub.conn.sendFrame(wireFrame{
			channel: sub.ch,
			kind:    kindData,
			payload: append(line, '\n'),
		})
	}
}

// SendHeartbeat 发送一条心跳。心跳只说明订阅仍有效。
func (c *Core) SendHeartbeat() {
	c.mu.Lock()
	seq := c.seq
	subs := append([]*simSub(nil), c.subs...)
	c.mu.Unlock()
	for _, sub := range subs {
		msg := map[string]any{
			"jsonrpc": "2.0",
			"method":  "heartbeat",
			"params":  map[string]any{"seq": seq},
		}
		line, _ := json.Marshal(msg)
		_ = sub.conn.sendFrame(wireFrame{channel: sub.ch, kind: kindData, payload: append(line, '\n')})
	}
}

// SendMissed 向所有订阅发送 missed 快照：调用方必须用快照替换当前视图，
// 并丢弃 seq 不大于快照的事件。缺失的历史标为未知。
func (c *Core) SendMissed() {
	c.mu.Lock()
	seq := c.seq
	terms := make([]Terminal, 0, len(c.terminals))
	for _, t := range c.terminals {
		terms = append(terms, *t)
	}
	subs := append([]*simSub(nil), c.subs...)
	c.mu.Unlock()

	for _, sub := range subs {
		msg := map[string]any{
			"jsonrpc": "2.0",
			"method":  "missed",
			"params":  map[string]any{"seq": seq + 100, "terminals": terms},
		}
		line, _ := json.Marshal(msg)
		_ = sub.conn.sendFrame(wireFrame{channel: sub.ch, kind: kindData, payload: append(line, '\n')})
	}
}

// PauseEvents 暂停或恢复事件投递，用于模拟消费者落后与重连补齐。
func (c *Core) PauseEvents(paused bool) {
	c.mu.Lock()
	for _, sub := range c.subs {
		sub.paused = paused
	}
	c.mu.Unlock()
}

// SendOutput 向某个终端的附加流推送输出字节。它遵守 credit：
// viewer 不返还 credit 时这些字节留在 pending 里，不会越界发送。
func (c *Core) SendOutput(addr string, payload []byte) bool {
	c.mu.Lock()
	conns := append([]*wireConn(nil), c.conns...)
	c.mu.Unlock()

	sent := false
	for _, wc := range conns {
		wc.smu.Lock()
		streams := make([]*simStream, 0, len(wc.streams))
		for _, s := range wc.streams {
			streams = append(streams, s)
		}
		wc.smu.Unlock()
		for _, s := range streams {
			s.push(payload)
			sent = true
		}
	}
	return sent
}

// StreamStats 返回第一条流的统计：已发送、待发与重绘次数。
func (c *Core) StreamStats() (sent, pending, repaints int) {
	c.mu.Lock()
	conns := append([]*wireConn(nil), c.conns...)
	c.mu.Unlock()
	for _, wc := range conns {
		wc.smu.Lock()
		var first *simStream
		for _, s := range wc.streams {
			first = s
			break
		}
		wc.smu.Unlock()
		if first != nil {
			return first.stats()
		}
	}
	return 0, 0, 0
}

// AdvanceClock 让模拟 core 的时间前进。
func (c *Core) AdvanceClock(d time.Duration) {
	c.mu.Lock()
	base := c.clock
	c.mu.Unlock()
	if base != nil {
		orig := base()
		c.mu.Lock()
		c.clock = func() time.Time { return orig.Add(d) }
		c.mu.Unlock()
	}
}

// ReportFirstMessage 模拟模板启动的首条消息结果：sent 表示模板说它已经发出。
// 模板已经带走首条消息时，普通输入路径不得再发一份。
func (c *Core) ReportFirstMessage(addr string, sent bool, reason string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	rec, ok := c.terminals[addr]
	if !ok {
		return false
	}
	fm := &FirstMessage{Sent: sent}
	if reason != "" {
		r := reason
		fm.Reason = &r
	}
	rec.FirstMessage = fm
	return true
}
