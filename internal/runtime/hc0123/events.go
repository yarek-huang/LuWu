package hc0123

import (
	"encoding/json"

	"github.com/yarek-huang/LuWu/internal/runtime"
)

// notificationJSON 是 core 发出的通知外壳：
//
//	{"jsonrpc":"2.0","method":"event","params":{"seq":42,"type":"status","terminal":"t7","data":{...}}}
//	{"jsonrpc":"2.0","method":"heartbeat","params":{"seq":42}}
//	{"jsonrpc":"2.0","method":"missed","params":{"seq":57,"terminals":[...]}}
const (
	methodEvent     = "event"
	methodHeartbeat = "heartbeat"
	methodMissed    = "missed"
)

type eventParams struct {
	Seq      uint64          `json:"seq"`
	Type     string          `json:"type"`
	Terminal string          `json:"terminal"`
	Machine  *string         `json:"machine"`
	Data     json.RawMessage `json:"data"`
}

type heartbeatParams struct {
	Seq uint64 `json:"seq"`
}

type missedParams struct {
	Seq       uint64         `json:"seq"`
	Terminals []terminalJSON `json:"terminals"`
}

// decodeEvent 把一条 event 通知翻译成标准化事件。
func decodeEvent(p eventParams) (runtime.Event, error) {
	ev := runtime.Event{
		Seq:      p.Seq,
		Type:     runtime.EventType(p.Type),
		Terminal: runtime.TerminalAddress(p.Terminal),
	}
	if p.Machine != nil {
		ev.Machine = *p.Machine
	}

	switch ev.Type {
	case runtime.EventCreated, runtime.EventRestarted:
		var rec terminalJSON
		if err := json.Unmarshal(p.Data, &rec); err != nil {
			return ev, &runtime.Error{Kind: runtime.ErrLuwuDecode, Message: "decode created", Cause: err}
		}
		record, err := rec.toRecord()
		if err != nil {
			return ev, err
		}
		ev.Terminal = record.Address
		ev.Payload = runtime.CreatedPayload{Record: record}

	case runtime.EventLost:
		var d struct {
			Reason     string `json:"reason"`
			ExitCode   *int   `json:"exit_code"`
			Signal     *int   `json:"signal"`
			FinishedMs *int64 `json:"finished_ms"`
		}
		if err := json.Unmarshal(p.Data, &d); err != nil {
			return ev, decodeErr("decode lost: %v", err)
		}
		ev.Payload = runtime.LostPayload{
			Reason: d.Reason, ExitCode: d.ExitCode, Signal: d.Signal, FinishedMs: d.FinishedMs,
		}

	case runtime.EventFinished:
		var d struct {
			Reason     string `json:"reason"`
			ExitCode   *int   `json:"exit_code"`
			Signal     *int   `json:"signal"`
			FinishedMs *int64 `json:"finished_ms"`
		}
		if err := json.Unmarshal(p.Data, &d); err != nil {
			return ev, decodeErr("decode finished: %v", err)
		}
		ev.Payload = runtime.FinishedPayload{
			Reason: d.Reason, ExitCode: d.ExitCode, Signal: d.Signal, FinishedMs: d.FinishedMs,
		}

	case runtime.EventKeep:
		var d struct {
			Keep bool `json:"keep"`
		}
		if err := json.Unmarshal(p.Data, &d); err != nil {
			return ev, decodeErr("decode keep: %v", err)
		}
		ev.Payload = runtime.KeepPayload{Keep: d.Keep}

	case runtime.EventStatus:
		var d struct {
			Status   *statusJSON           `json:"status"`
			Records  map[string]statusJSON `json:"records"`
			Reported bool                  `json:"reported"`
			StatusMs *int64                `json:"status_ms"`
		}
		if err := json.Unmarshal(p.Data, &d); err != nil {
			return ev, decodeErr("decode status: %v", err)
		}
		payload := runtime.StatusPayload{Reported: d.Reported, StatusMs: d.StatusMs}
		if d.Status != nil {
			s := d.Status.toReport()
			payload.Status = &s
		}
		if len(d.Records) > 0 {
			payload.Records = make(map[string]runtime.StatusReport, len(d.Records))
			for k, v := range d.Records {
				payload.Records[k] = v.toReport()
			}
		}
		ev.Payload = payload

	case runtime.EventTurn:
		var d struct {
			Turn  uint64 `json:"turn"`
			State string `json:"state"`
		}
		if err := json.Unmarshal(p.Data, &d); err != nil {
			return ev, decodeErr("decode turn: %v", err)
		}
		ev.Payload = runtime.TurnPayload{Turn: d.Turn, State: d.State}

	case runtime.EventTitle:
		var d struct {
			Title string `json:"title"`
		}
		if err := json.Unmarshal(p.Data, &d); err != nil {
			return ev, decodeErr("decode title: %v", err)
		}
		ev.Payload = runtime.TitlePayload{Title: d.Title}

	case runtime.EventLabels:
		var d struct {
			Labels map[string]string `json:"labels"`
			Record *terminalJSON     `json:"record"`
		}
		if err := json.Unmarshal(p.Data, &d); err != nil {
			return ev, decodeErr("decode labels: %v", err)
		}
		payload := runtime.LabelsPayload{Labels: d.Labels}
		if d.Record != nil {
			rec, err := d.Record.toRecord()
			if err != nil {
				return ev, err
			}
			payload.Record = &rec
		}
		ev.Payload = payload

	case runtime.EventSize:
		var d struct {
			Cols int `json:"cols"`
			Rows int `json:"rows"`
		}
		if err := json.Unmarshal(p.Data, &d); err != nil {
			return ev, decodeErr("decode size: %v", err)
		}
		ev.Payload = runtime.SizePayload{Cols: d.Cols, Rows: d.Rows}

	case runtime.EventForeground:
		// data 可以是对象，也可以是 null（当前没有前台进程）。
		if len(p.Data) == 0 || string(p.Data) == "null" {
			ev.Payload = runtime.ForegroundPayload{}
			break
		}
		var fg foregroundJSON
		if err := json.Unmarshal(p.Data, &fg); err != nil {
			return ev, decodeErr("decode foreground: %v", err)
		}
		ev.Payload = runtime.ForegroundPayload{Foreground: &runtime.Foreground{
			Pid: fg.Pid, Name: fg.Name, Argv: fg.Argv, Cwd: fg.Cwd,
		}}

	case runtime.EventRemoved:
		ev.Payload = runtime.RemovedPayload{}

	case runtime.EventDoc:
		var d struct {
			Name    string `json:"name"`
			Version uint64 `json:"version"`
		}
		if err := json.Unmarshal(p.Data, &d); err != nil {
			return ev, decodeErr("decode doc: %v", err)
		}
		ev.Payload = runtime.DocPayload{Name: d.Name, Version: d.Version}

	default:
		// 未定义的事件类型保留原始类型名，调用方不得据此变更记录。
		ev.Payload = nil
	}
	return ev, nil
}

// View 是事件订阅的当前视图。它按 seq 与订阅 epoch 管理，
// 处理 missed 快照替换与 core 重启后的 seq 归零。
type View struct {
	epoch     uint64
	seq       uint64
	terminals map[runtime.TerminalAddress]runtime.TerminalRecord
	// pending 是 seq 高于快照但尚未应用的积压事件。
	applied int
	ignored int
}

// NewView 从一个订阅 epoch 的快照创建视图。
func NewView(epoch uint64, snap runtime.Snapshot) *View {
	v := &View{
		epoch:     epoch,
		seq:       snap.Seq,
		terminals: make(map[runtime.TerminalAddress]runtime.TerminalRecord, len(snap.Terminals)),
	}
	for _, rec := range snap.Terminals {
		v.terminals[rec.Address] = rec.Clone()
	}
	return v
}

// Epoch 返回视图所属的订阅 epoch。
func (v *View) Epoch() uint64 { return v.epoch }

// Seq 返回已应用的最新 seq。
func (v *View) Seq() uint64 { return v.seq }

// Terminal 取一条记录。
func (v *View) Terminal(addr runtime.TerminalAddress) (runtime.TerminalRecord, bool) {
	rec, ok := v.terminals[addr]
	if !ok {
		return runtime.TerminalRecord{}, false
	}
	return rec.Clone(), true
}

// Terminals 返回全部记录的副本，按地址排序。
func (v *View) Terminals() []runtime.TerminalRecord {
	out := make([]runtime.TerminalRecord, 0, len(v.terminals))
	for _, rec := range v.terminals {
		out = append(out, rec.Clone())
	}
	sortRecords(out)
	return out
}

// Apply 应用一条事件。seq 不大于当前 seq 的事件被忽略：它们已经包含在
// 上一次快照或已应用的事件里。返回是否发生了改变。
func (v *View) Apply(ev runtime.Event) bool {
	if ev.Seq <= v.seq {
		v.ignored++
		return false
	}
	v.seq = ev.Seq
	switch ev.Type {
	case runtime.EventCreated, runtime.EventRestarted:
		payload, ok := ev.Payload.(runtime.CreatedPayload)
		if !ok {
			return false
		}
		// 远端重连后的 created 是同一终端的新全记录：按地址替换，不新建 Run。
		v.terminals[payload.Record.Address] = payload.Record.Clone()
		v.applied++
		return true
	case runtime.EventLost:
		payload, ok := ev.Payload.(runtime.LostPayload)
		if !ok {
			return false
		}
		rec, ok := v.terminals[ev.Terminal]
		if !ok {
			return false
		}
		// 记录仍是 live：程序丢失，等待 keep 的新 shell。
		rec.Reason = payload.Reason
		rec.ExitCode = payload.ExitCode
		rec.Signal = payload.Signal
		rec.FinishedMs = payload.FinishedMs
		rec.Pid = nil
		rec.Foreground = nil
		v.terminals[ev.Terminal] = rec
		v.applied++
		return true
	case runtime.EventFinished:
		payload, ok := ev.Payload.(runtime.FinishedPayload)
		if !ok {
			return false
		}
		rec, ok := v.terminals[ev.Terminal]
		if !ok {
			return false
		}
		rec.State = runtime.TerminalFinished
		rec.Reason = payload.Reason
		rec.ExitCode = payload.ExitCode
		rec.Signal = payload.Signal
		rec.FinishedMs = payload.FinishedMs
		rec.Foreground = nil
		v.terminals[ev.Terminal] = rec
		v.applied++
		return true
	case runtime.EventKeep:
		payload, ok := ev.Payload.(runtime.KeepPayload)
		if !ok {
			return false
		}
		rec, ok := v.terminals[ev.Terminal]
		if !ok {
			return false
		}
		rec.Keep = payload.Keep
		v.terminals[ev.Terminal] = rec
		v.applied++
		return true
	case runtime.EventRemoved:
		delete(v.terminals, ev.Terminal)
		v.applied++
		return true
	case runtime.EventStatus:
		payload, ok := ev.Payload.(runtime.StatusPayload)
		if !ok {
			return false
		}
		rec, ok := v.terminals[ev.Terminal]
		if !ok {
			return false
		}
		rec.Status = payload.Status
		rec.Reported = payload.Reported
		if payload.Records != nil {
			rec.Records = payload.Records
		}
		if payload.StatusMs != nil {
			// 旧对端会省略 status_ms：此时保留已知时间，不把它清零。
			rec.StatusMs = payload.StatusMs
		}
		v.terminals[ev.Terminal] = rec
		v.applied++
		return true
	case runtime.EventTurn:
		payload, ok := ev.Payload.(runtime.TurnPayload)
		if !ok {
			return false
		}
		rec, ok := v.terminals[ev.Terminal]
		if !ok {
			return false
		}
		rec.Turn = payload.Turn
		v.terminals[ev.Terminal] = rec
		v.applied++
		return true
	case runtime.EventTitle:
		payload, ok := ev.Payload.(runtime.TitlePayload)
		if !ok {
			return false
		}
		rec, ok := v.terminals[ev.Terminal]
		if !ok {
			return false
		}
		rec.Title = payload.Title
		v.terminals[ev.Terminal] = rec
		v.applied++
		return true
	case runtime.EventLabels:
		payload, ok := ev.Payload.(runtime.LabelsPayload)
		if !ok {
			return false
		}
		if payload.Record != nil {
			// 新匹配到本订阅过滤的终端：整条加入。
			v.terminals[payload.Record.Address] = payload.Record.Clone()
			v.applied++
			return true
		}
		rec, ok := v.terminals[ev.Terminal]
		if !ok {
			return false
		}
		rec.Labels = payload.Labels
		v.terminals[ev.Terminal] = rec
		v.applied++
		return true
	case runtime.EventSize:
		payload, ok := ev.Payload.(runtime.SizePayload)
		if !ok {
			return false
		}
		rec, ok := v.terminals[ev.Terminal]
		if !ok {
			return false
		}
		rec.Cols = payload.Cols
		rec.Rows = payload.Rows
		v.terminals[ev.Terminal] = rec
		v.applied++
		return true
	case runtime.EventForeground:
		payload, ok := ev.Payload.(runtime.ForegroundPayload)
		if !ok {
			return false
		}
		rec, ok := v.terminals[ev.Terminal]
		if !ok {
			return false
		}
		rec.Foreground = payload.Foreground
		v.terminals[ev.Terminal] = rec
		v.applied++
		return true
	default:
		// doc 事件与未知事件不改变终端记录。
		v.applied++
		return false
	}
}

// Replace 用 missed 快照替换当前视图，并丢弃 seq 不大于快照的事件。
// 缺失的历史标为未知：不得据旧记录推断中间发生过什么。
func (v *View) Replace(epoch uint64, snap runtime.Snapshot) {
	v.epoch = epoch
	v.seq = snap.Seq
	v.terminals = make(map[runtime.TerminalAddress]runtime.TerminalRecord, len(snap.Terminals))
	for _, rec := range snap.Terminals {
		v.terminals[rec.Address] = rec.Clone()
	}
}

// Applied 返回已应用事件数。
func (v *View) Applied() int { return v.applied }

// Ignored 返回因 seq 落后而忽略的事件数。
func (v *View) Ignored() int { return v.ignored }

func sortRecords(records []runtime.TerminalRecord) {
	// 插入排序足够：终端数量很小，且避免引入额外依赖。
	for i := 1; i < len(records); i++ {
		for j := i; j > 0 && records[j].Address < records[j-1].Address; j-- {
			records[j], records[j-1] = records[j-1], records[j]
		}
	}
}
