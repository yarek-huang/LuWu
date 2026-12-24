package runtime

import "time"

// 四类事实必须分别保存与呈现。把它们压成一个“状态”会在断链、未上报或 keep 新 shell
// 之后给出错误结论：离线不等于执行失败，本轮结束不等于交付通过。

// ConnectionStatus 是节点可达性的观测结论。
type ConnectionStatus string

const (
	// ConnectionOnline 表示近期观测到有效流量或心跳。
	ConnectionOnline ConnectionStatus = "online"
	// ConnectionReconnecting 表示连接已失效但仍在重试；远端进程状态未知。
	ConnectionReconnecting ConnectionStatus = "reconnecting"
	// ConnectionOffline 表示当前没有可用连接。它不说明远端进程已结束。
	ConnectionOffline ConnectionStatus = "offline"
	// ConnectionUnknown 表示尚未完成首次观测。
	ConnectionUnknown ConnectionStatus = "unknown"
)

// ConnectionState 是连接状态事实，总是带观测时间。
type ConnectionState struct {
	Status     ConnectionStatus
	ObservedAt time.Time
}

// ProcessStatus 是执行程序自身的启动、存活、退出或停止事实。
type ProcessStatus string

const (
	// ProcessPreparing 表示控制服务正在准备现场，尚未取得发送资格。
	ProcessPreparing ProcessStatus = "preparing"
	// ProcessLaunchUnknown 表示已经可能发出启动，但缺少可核实的回执。必须保持占用。
	ProcessLaunchUnknown ProcessStatus = "launch_unknown"
	// ProcessRunning 表示已核实在运行。
	ProcessRunning ProcessStatus = "running"
	// ProcessExited 表示已核实程序自行退出。
	ProcessExited ProcessStatus = "exited"
	// ProcessStopped 表示已核实程序被停止。
	ProcessStopped ProcessStatus = "stopped"
	// ProcessUnknown 表示无法核实。停止请求已发送、终端记录消失或列表为空都不够。
	ProcessUnknown ProcessStatus = "unknown"
)

// ProcessState 是进程状态事实。它不能由 Agent 自报状态或连接状态推导。
type ProcessState struct {
	Status     ProcessStatus
	Reason     string
	ExitCode   *int
	Signal     *int
	ObservedAt time.Time
}

// Ambiguous 报告进程是否仍可能占用分工执行资格。
// 只有可信的未启动或结束证明才能解除占据，其余情况一律继续占用。
func (p ProcessState) Ambiguous() bool {
	switch p.Status {
	case ProcessExited, ProcessStopped:
		return false
	default:
		return true
	}
}

// AgentStatus 是编码程序自报的工作状态。
type AgentStatus string

const (
	// AgentUnreported 表示程序从未上报。不得擅自映射为 idle 或 done。
	AgentUnreported AgentStatus = "unreported"
	// AgentWorking 表示程序自报正在工作。
	AgentWorking AgentStatus = "working"
	// AgentBlocked 表示程序自报等待人工（权限、提问或认证）。
	AgentBlocked AgentStatus = "blocked"
	// AgentTurnDone 表示程序自报本轮结束。它不等于程序退出或交付通过。
	AgentTurnDone AgentStatus = "turn_done"
	// AgentIdle 表示程序自报空闲。
	AgentIdle AgentStatus = "idle"
	// AgentError 表示程序自报错误。
	AgentError AgentStatus = "error"
)

// AgentState 是 Agent 状态事实。Source 区分程序上报与人工标记；
// 人工标记不冒充程序事件，也不覆盖历史。
type AgentState struct {
	Status     AgentStatus
	Kind       string
	Message    string
	Source     string
	ReportedAt time.Time
	// Stale 表示观测已经过期，不构成当前成功的依据。
	Stale bool
}

// DeliveryStatus 是交付结论，与连接、进程和 Agent 状态分别表达。
type DeliveryStatus string

const (
	DeliveryNone     DeliveryStatus = "none"
	DeliveryReview   DeliveryStatus = "review"
	DeliveryPass     DeliveryStatus = "pass"
	DeliveryRejected DeliveryStatus = "rejected"
	DeliveryStale    DeliveryStatus = "stale"
)

// DeliveryState 是交付事实。退出码为零或终端状态都不等同于交付通过。
type DeliveryState struct {
	Status DeliveryStatus
}

// Facts 是单个执行的四类事实快照。
type Facts struct {
	Connection ConnectionState
	Process    ProcessState
	Agent      AgentState
	Delivery   DeliveryState
}

// AgentFromRecord 把终端记录里的自报状态归一化为 Agent 事实。
// 记录里没有上报时为 unreported，而不是 idle 或 done。
func AgentFromRecord(rec TerminalRecord, observedAt time.Time) AgentState {
	if !rec.Reported || rec.Status == nil {
		return AgentState{Status: AgentUnreported, Source: "runtime", ReportedAt: observedAt}
	}
	st := AgentState{
		Status:     agentStatusOf(rec.Status.State),
		Kind:       rec.Status.Kind,
		Message:    rec.Status.Msg,
		Source:     "program_report",
		ReportedAt: observedAt,
	}
	if rec.StatusMs != nil {
		st.ReportedAt = time.UnixMilli(*rec.StatusMs).UTC()
	}
	return st
}

func agentStatusOf(state string) AgentStatus {
	switch state {
	case "working":
		return AgentWorking
	case "blocked":
		return AgentBlocked
	case "done":
		return AgentTurnDone
	case "idle":
		return AgentIdle
	case "error":
		return AgentError
	default:
		// 未知取值保留原词含义，按未上报处理，不猜测为成功。
		return AgentUnreported
	}
}

// ProcessFromRecord 从终端记录推导进程事实。
// 注意 finished 记录才是可信的结束观测；live 记录在 keep 等待新 shell 时
// 仍可能是 live/reason=signaled，此时原程序已丢失，不能算运行中。
func ProcessFromRecord(rec TerminalRecord, observedAt time.Time) ProcessState {
	st := ProcessState{Reason: rec.Reason, ExitCode: rec.ExitCode, Signal: rec.Signal, ObservedAt: observedAt}
	switch {
	case rec.State == TerminalFinished:
		if rec.Reason == ReasonKilled {
			st.Status = ProcessStopped
		} else {
			st.Status = ProcessExited
		}
	case rec.Reason == ReasonSpawnPending:
		// 初次启动超时仍保留占位，原程序可能已经在运行。
		st.Status = ProcessLaunchUnknown
	case rec.Reason == ReasonSignaled || rec.Reason == ReasonHolderLost:
		// keep 丢失原程序、等待新 shell：原程序已经不在。
		st.Status = ProcessUnknown
	default:
		st.Status = ProcessRunning
	}
	return st
}
