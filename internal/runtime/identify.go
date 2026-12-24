package runtime

import "fmt"

// Incarnation 标记同一个终端地址下的一次终端进程实例。
//
// 首站运行时的地址是“在这台 core 上永远指向这个终端”，因此地址本身不区分实例：
// 状态被清空后地址可能被复用，keep 丢失程序后同一地址会原地换成新 shell。
//
// 实例必须由节点进程（core 与 holder）与终端进程（创建时间与 pid）共同标识。
// 注意 CoreInfo.id 是“永久随机 id，只在状态被清空时重置”，它相同不代表同一个 core 进程，
// 所以这里同时保留 CorePid：core 进程换过就说明这次核对没有独立证据。
type Incarnation struct {
	CoreID         string
	CorePid        int
	HolderInstance string
	HolderPid      int
	Address        TerminalAddress
	CreatedMs      int64
	Pid            int
}

// IncarnationOf 从节点进程身份与终端记录推导实例标识。
// 记录缺少 pid 时 Pid 为 0，此时无法用 pid 区分新旧进程。
func IncarnationOf(id NodeProcessIdentity, rec TerminalRecord) Incarnation {
	inc := Incarnation{
		CoreID:         id.CoreID,
		CorePid:        id.CorePid,
		HolderInstance: id.HolderInstance,
		HolderPid:      id.HolderPid,
		Address:        rec.Address,
		CreatedMs:      rec.CreatedMs,
	}
	if rec.Pid != nil {
		inc.Pid = *rec.Pid
	}
	return inc
}

// String 返回可用于日志与调试的短标识。
func (i Incarnation) String() string {
	return fmt.Sprintf("core=%s/%d holder=%s/%d addr=%s created=%d pid=%d",
		i.CoreID, i.CorePid, i.HolderInstance, i.HolderPid, i.Address, i.CreatedMs, i.Pid)
}

// Complete 报告实例要素是否齐全。缺任何一项都不足以核对身份。
func (i Incarnation) Complete() bool {
	return i.CoreID != "" && i.CorePid > 0 && i.HolderInstance != "" && i.HolderPid > 0 &&
		i.Address != "" && i.CreatedMs > 0 && i.Pid > 0
}

// SameProcess 报告两个实例是否可能指向同一个正在运行的进程。
// 任一要素缺失或不一致都不认为相同。
func (i Incarnation) SameProcess(other Incarnation) bool {
	if !i.Complete() || !other.Complete() {
		return false
	}
	return i.CoreID == other.CoreID && i.CorePid == other.CorePid &&
		i.HolderInstance == other.HolderInstance && i.HolderPid == other.HolderPid &&
		i.Address == other.Address && i.CreatedMs == other.CreatedMs && i.Pid == other.Pid
}

// ReattachKind 是重新附加时对现场的判定。
type ReattachKind string

const (
	// ReattachOriginalProcess 表示有独立证据证明附加回原来的编码程序进程。
	ReattachOriginalProcess ReattachKind = "original_process"
	// ReattachReplaceShell 表示已确认原编码程序被替换成了新 shell。
	ReattachReplaceShell ReattachKind = "replace_shell"
	// ReattachAwaitingShell 表示原编码程序已丢失，但还没有确认新 shell 就绪。
	ReattachAwaitingShell ReattachKind = "awaiting_shell"
	// ReattachGone 表示终端已经以确定结果结束，且身份一致，不能再附加。
	ReattachGone ReattachKind = "gone"
	// ReattachUnknown 表示证据不足，必须先核清再操作。
	ReattachUnknown ReattachKind = "unknown"
)

// ReattachOutcome 是对“重新附加是否回到原进程”的结论。
type ReattachOutcome struct {
	Kind ReattachKind
	// AgentSurvived 表示原编码程序仍在运行。只有 ReattachOriginalProcess 才为 true；
	// keep 新 shell 的情况必须为 false，并且不得展示为“已恢复原程序”。
	AgentSurvived bool
	// ScreenMayBeIncomplete 表示 core 崩溃后屏幕历史可能缺失（screen=inexact）。
	// 它不改变进程身份结论。
	ScreenMayBeIncomplete bool
	// Reasons 是人可读的判定依据，用于审计与最小复现。
	Reasons []string
}

// ObservedTerminal 是一条带节点进程身份证据的终端观测。
// 只给记录不给身份，就无法核对“这是不是同一个节点进程上的同一个终端进程”。
type ObservedTerminal struct {
	Record   TerminalRecord
	Identity NodeProcessIdentity
}

// ClassifyReattach 判定一次重新附加的现场。
//
// before 是断链前最后观测到的记录与节点进程身份，after 是恢复后取到的记录与身份，
// events 是断链期间收到的相关事件（可为空：断链时事件也会丢）。
//
// 规则：
//   - 地址不同：地址在这台 core 上永久指向一个终端，不同地址就是不同终端 → unknown；
//   - 任一身份要素缺失，或 core 进程、holder 进程、状态被清空 → unknown；
//   - 记录已 finished：只有身份一致才能说原程序结束，身份不明 → unknown；
//   - 收到 restarted，或创建的进程要素（创建时间、pid）已经变了 → replace_shell；
//   - 只收到 lost，或记录 reason=signaled/holder_lost 仍在等新 shell → awaiting_shell；
//   - 其余要素全同 → original_process。
func ClassifyReattach(before ObservedTerminal, after ObservedTerminal, events []Event) ReattachOutcome {
	out := ReattachOutcome{ScreenMayBeIncomplete: after.Record.Screen == ScreenInexact}

	b, a := before.Record, after.Record
	if b.Address == "" || a.Address == "" || b.Address != a.Address {
		// 不同地址是另一个终端，与“是否还是原进程”无关。
		out.Kind = ReattachUnknown
		out.Reasons = append(out.Reasons, "address_mismatch")
		return out
	}
	if !before.Identity.Complete() || !after.Identity.Complete() {
		out.Kind = ReattachUnknown
		out.Reasons = append(out.Reasons, "node_process_identity_missing")
		return out
	}
	switch {
	case before.Identity.CoreID != after.Identity.CoreID:
		out.Kind = ReattachUnknown
		out.Reasons = append(out.Reasons, "state_wiped_core_id_changed")
		return out
	case before.Identity.CorePid != after.Identity.CorePid:
		// core 进程换过：无法从记录单独证明是同一个进程（holder 语义仍未实机核对）。
		out.Kind = ReattachUnknown
		out.Reasons = append(out.Reasons, "core_process_changed")
		return out
	case before.Identity.HolderInstance != after.Identity.HolderInstance ||
		before.Identity.HolderPid != after.Identity.HolderPid:
		out.Kind = ReattachUnknown
		out.Reasons = append(out.Reasons, "holder_process_changed")
		return out
	}

	beforeInc := IncarnationOf(before.Identity, b)
	afterInc := IncarnationOf(after.Identity, a)
	samePid := afterInc.Pid != 0 && afterInc.Pid == beforeInc.Pid
	sameCreated := afterInc.CreatedMs != 0 && afterInc.CreatedMs == beforeInc.CreatedMs

	if a.State == TerminalFinished {
		if !afterInc.Complete() || !beforeInc.Complete() || !samePid || !sameCreated {
			// 已结束但身份不明：不能说这就是原程序结束了。
			out.Kind = ReattachUnknown
			out.Reasons = append(out.Reasons, "finished_identity_unproven")
			return out
		}
		out.Kind = ReattachGone
		out.Reasons = append(out.Reasons, "record_finished:"+reasonText(a.Reason))
		return out
	}

	sawLost, sawRestarted := false, false
	for _, ev := range events {
		if ev.Terminal != a.Address {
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
	switch {
	case afterInc.CreatedMs != 0 && beforeInc.CreatedMs != 0 && afterInc.CreatedMs != beforeInc.CreatedMs:
		out.Kind = ReattachReplaceShell
		out.Reasons = append(out.Reasons, "created_ms_changed")
		return out
	case afterInc.Pid != 0 && beforeInc.Pid != 0 && afterInc.Pid != beforeInc.Pid:
		out.Kind = ReattachReplaceShell
		out.Reasons = append(out.Reasons, "pid_changed")
		return out
	}
	if a.Reason == ReasonSignaled || a.Reason == ReasonHolderLost {
		// keep 等待新 shell：记录仍是 live，但原程序已经不在。
		out.Kind = ReattachAwaitingShell
		out.Reasons = append(out.Reasons, "record_waiting_for_new_shell:"+a.Reason)
		return out
	}
	if sawLost {
		// 只看到 lost：原程序确实丢了，但不能据此认定新 shell 已经就绪。
		out.Kind = ReattachAwaitingShell
		out.Reasons = append(out.Reasons, "event_lost_without_restarted")
		return out
	}
	if !beforeInc.Complete() || !afterInc.Complete() || !samePid || !sameCreated {
		out.Kind = ReattachUnknown
		out.Reasons = append(out.Reasons, "incarnation_elements_missing")
		return out
	}

	out.Kind = ReattachOriginalProcess
	out.AgentSurvived = true
	out.Reasons = append(out.Reasons, "same_incarnation")
	return out
}
