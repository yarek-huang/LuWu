package runtime

import "fmt"

// Incarnation 标记同一个终端地址下的一次终端实例。
//
// 首站运行时的地址是“在这台 core 上永远指向这个终端”，因此地址本身不区分实例：
// core 状态被清空后地址可能被复用，keep 丢失程序后同一地址会原地换成新 shell。
// 实例只能由运行时核心 id、创建时间与 pid 共同标识。
type Incarnation struct {
	CoreID    string
	Address   TerminalAddress
	CreatedMs int64
	Pid       int
}

// IncarnationOf 从终端记录推导实例标识。pid 缺失（记录丢失或刚被清空）时为 0，
// 此时无法用 pid 区分新旧实例。
func IncarnationOf(coreID string, rec TerminalRecord) Incarnation {
	inc := Incarnation{CoreID: coreID, Address: rec.Address, CreatedMs: rec.CreatedMs}
	if rec.Pid != nil {
		inc.Pid = *rec.Pid
	}
	return inc
}

// String 返回可用于日志与调试的短标识。
func (i Incarnation) String() string {
	return fmt.Sprintf("core=%s addr=%s created=%d pid=%d", i.CoreID, i.Address, i.CreatedMs, i.Pid)
}

// SameProcess 报告两个实例是否可能指向同一个正在运行的程序。
// 创建时间与 pid 均一致时认为仍是原进程；任一缺失或不同都不认为相同。
func (i Incarnation) SameProcess(other Incarnation) bool {
	if i.CoreID == "" || other.CoreID == "" || i.CoreID != other.CoreID {
		return false
	}
	if i.Address != other.Address {
		return false
	}
	if i.CreatedMs == 0 || other.CreatedMs == 0 || i.CreatedMs != other.CreatedMs {
		return false
	}
	if i.Pid == 0 || other.Pid == 0 {
		// pid 缺失时仍可能同一程序，但不足以证明；由调用方按 unknown 处理。
		return false
	}
	return i.Pid == other.Pid
}

// ReattachKind 是重新附加时对现场的判定。
type ReattachKind string

const (
	// ReattachOriginalProcess 表示附加回原来的编码程序进程。
	ReattachOriginalProcess ReattachKind = "original_process"
	// ReattachReplaceShell 表示 keep 已经起了新 shell；原编码程序已丢失。
	ReattachReplaceShell ReattachKind = "replace_shell"
	// ReattachGone 表示终端已经以确定结果结束，不能再附加。
	ReattachGone ReattachKind = "gone"
	// ReattachUnknown 表示证据不足，必须先核清再操作。
	ReattachUnknown ReattachKind = "unknown"
)

// ReattachOutcome 是对“重新附加是否回到原进程”的结论。
type ReattachOutcome struct {
	Kind ReattachKind
	// AgentSurvived 表示原编码程序仍在运行。任何 keep 新 shell 的情况都必须为 false，
	// 并且不得展示为“已恢复原程序”。
	AgentSurvived bool
	// ScreenMayBeIncomplete 表示 core 崩溃后屏幕历史可能缺失（screen=inexact）。
	// 它不改变进程身份结论。
	ScreenMayBeIncomplete bool
	// Reasons 是人可读的判定依据，用于审计与最小复现。
	Reasons []string
}

// ClassifyReattach 判定一次重新附加的现场。
//
// before 是断链前最后观测到的记录，after 是恢复后取到的记录，
// events 是断链期间收到的相关事件（可为空：断链时事件也会丢）。
// 规则：
//   - 期间出现 lost/restarted，或记录表现出不同的创建时间/pid，就是 keep 的新 shell；
//   - 记录已经 finished，就不能再附加；
//   - 进程身份要素缺失（pid、创建时间或核心 id）时结论为 unknown。
func ClassifyReattach(before TerminalRecord, coreIDBefore string, after TerminalRecord, coreIDAfter string, events []Event) ReattachOutcome {
	out := ReattachOutcome{ScreenMayBeIncomplete: after.Screen == ScreenInexact}

	if after.State == TerminalFinished {
		out.Kind = ReattachGone
		out.Reasons = append(out.Reasons, "record_finished:"+after.Reason)
		return out
	}
	if after.Reason == ReasonSignaled || after.Reason == ReasonHolderLost {
		// keep 等待新 shell：原程序已丢失，记录仍是 live。
		out.Kind = ReattachReplaceShell
		out.Reasons = append(out.Reasons, "record_waiting_for_new_shell:"+after.Reason)
		return out
	}

	sawLost, sawRestarted := false, false
	for _, ev := range events {
		if ev.Terminal != after.Address {
			continue
		}
		switch ev.Type {
		case EventLost:
			sawLost = true
		case EventRestarted:
			sawRestarted = true
		}
	}
	if sawRestarted {
		out.Kind = ReattachReplaceShell
		out.Reasons = append(out.Reasons, "event_restarted")
		return out
	}
	if sawLost {
		// 收到 lost 但没有收到 restarted：原程序已丢失，新 shell 还没起来。
		out.Kind = ReattachReplaceShell
		out.Reasons = append(out.Reasons, "event_lost")
		return out
	}

	if coreIDBefore != "" && coreIDAfter != "" && coreIDBefore != coreIDAfter {
		out.Kind = ReattachUnknown
		out.Reasons = append(out.Reasons, "core_instance_changed")
		return out
	}

	beforeInc := IncarnationOf(coreIDBefore, before)
	afterInc := IncarnationOf(coreIDAfter, after)
	switch {
	case beforeInc.CreatedMs != 0 && afterInc.CreatedMs != 0 && beforeInc.CreatedMs != afterInc.CreatedMs:
		out.Kind = ReattachReplaceShell
		out.Reasons = append(out.Reasons, "created_ms_changed")
		return out
	case beforeInc.Pid != 0 && afterInc.Pid != 0 && beforeInc.Pid != afterInc.Pid:
		out.Kind = ReattachReplaceShell
		out.Reasons = append(out.Reasons, "pid_changed")
		return out
	case !beforeInc.SameProcess(afterInc):
		out.Kind = ReattachUnknown
		out.Reasons = append(out.Reasons, "incarnation_elements_missing")
		return out
	}

	out.Kind = ReattachOriginalProcess
	out.AgentSurvived = true
	out.Reasons = append(out.Reasons, "same_incarnation")
	return out
}
