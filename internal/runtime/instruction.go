package runtime

import (
	"context"
	"sync"
	"time"
)

// 首条任务指令的投递 (§6.1 「首条任务指令如何送达」)。
//
// 这一段与启动发送刻意分开：进程启动、会话就绪、指令投递、开始工作各自留证据，
// 任何一项都不能单独证明交付已通过。因此“启动过一次”绝不是“首条输入发过一次”，
// 两者各有各的持久 claim 与各自的唯一入口。

// InstructionRequest 是一次首条任务指令的投递请求。
//
// Target 是启动回执绑定的那个会话：地址、创建时间与 pid 一起指向一个具体进程，
// 换过进程的同地址会话不算同一个目标。
type InstructionRequest struct {
	RunID  string
	Node   NodeID
	Target ReceiptIdentity
	// Text 是这条指令的正文。它来自预检冻结的渲染上下文，不重新拼装。
	Text string
	// Digest 是正文的 sha256。日志与核对记录只写摘要，不写正文。
	Digest string
}

// InstructionReceipt 是投递回执。
//
// Sent 只说明运行时的输入路径接收了这次投递，不说明 Agent 已经收到或已经开始
// 工作；Started 与 Turn 可空，空值表示运行时没有上报，不能读成“没有开始”。
type InstructionReceipt struct {
	Sent     bool
	Started  *bool
	Turn     *uint64
	Reason   string
	Received time.Time
}

// InstructionSender 是一次投递调用的抽象。实现不得包含任何重试。
type InstructionSender func(ctx context.Context, req InstructionRequest) (InstructionReceipt, error)

// InstructionRuntime 是首条任务指令的投递接口。
//
// 它与 DispatchRuntime 分开：派发只需要“启动一次”，投递需要“往已核实的会话发一条
// 输入”，两件事的权限不能共用一个方法。
type InstructionRuntime interface {
	// DeliverInstructionOnce 向已核实的会话投递一次首条指令。实现不得重试。
	DeliverInstructionOnce(ctx context.Context, req InstructionRequest) (InstructionReceipt, error)
}

// ReadinessVerdict 是“现在能不能投递首条指令”的观测结论。
type ReadinessVerdict string

const (
	// ReadinessReady 表示目标会话已核实就绪，可以投递。
	ReadinessReady ReadinessVerdict = "ready"
	// ReadinessNotReady 表示没有可核实的就绪依据，不得投递。
	ReadinessNotReady ReadinessVerdict = "not_ready"
	// ReadinessAlreadyDelivered 表示模板启动已经带走了首条消息：普通输入路径
	// 不得再发一份。
	ReadinessAlreadyDelivered ReadinessVerdict = "already_delivered"
)

// Readiness 是一次就绪判断的结论与依据。依据逐条列出，供人工核对时看。
type Readiness struct {
	Verdict ReadinessVerdict
	Reasons []string
}

// Ready 表示现在可以投递首条指令。
func (r Readiness) Ready() bool { return r.Verdict == ReadinessReady }

// SessionReadiness 判断一条终端记录能否证明“目标会话已就绪，可以接受首条指令”。
//
// 静默输出不能证明 Agent 就绪，所以这里的每一条依据都必须是观测到的事实：
//
//  1. 目标会话就是启动回执绑定的那个进程（地址 + 创建时间 + pid）；
//  2. 记录仍然 live，且没有 spawn_pending / holder_lost / signaled 这类“程序不在”的理由；
//  3. 模板没有已经带走首条消息（FirstMessage.sent 为真时普通输入路径不得再发一份）；
//  4. 程序自报了状态，且状态表明它在等输入（idle）。没有状态就是没有依据：
//     登录、目录信任或权限对话框都停在这一格，等待人工处理，不代答、不硬发。
func SessionReadiness(rec TerminalRecord, target ReceiptIdentity) Readiness {
	if !target.Complete() {
		return Readiness{Verdict: ReadinessNotReady, Reasons: []string{"target_session_identity_incomplete"}}
	}
	if rec.Address != target.Address {
		return Readiness{Verdict: ReadinessNotReady, Reasons: []string{"target_session_address_changed"}}
	}
	if rec.CreatedMs != target.CreatedMs {
		return Readiness{Verdict: ReadinessNotReady, Reasons: []string{"target_session_created_at_changed"}}
	}
	if rec.Pid == nil || *rec.Pid != target.Pid {
		// 同地址换了进程（keep 起了新 shell，或状态被清空后地址被复用）。
		return Readiness{Verdict: ReadinessNotReady, Reasons: []string{"target_session_process_changed"}}
	}
	if rec.State != TerminalLive {
		return Readiness{Verdict: ReadinessNotReady, Reasons: []string{"session_not_live:" + string(rec.State)}}
	}
	if rec.Reason != "" {
		// spawn_pending 保留占位、holder_lost / signaled 说明原程序不在了：
		// 两种情况下往这个终端写输入都可能落到别的地方。
		return Readiness{Verdict: ReadinessNotReady, Reasons: []string{"session_reason:" + rec.Reason}}
	}
	if fm := rec.FirstMsg; fm != nil {
		if fm.Sent {
			// 模板启动已经带着首条指令：普通输入路径不得再发一份。
			return Readiness{Verdict: ReadinessAlreadyDelivered,
				Reasons: []string{"template_already_delivered"}}
		}
		// 模板说没发，但可能是在途或已经失败：都不构成可以再发一次的依据。
		reason := fm.Reason
		if reason == "" {
			reason = "no_reason"
		}
		return Readiness{Verdict: ReadinessNotReady,
			Reasons: []string{"template_first_message_not_sent:" + reason}}
	}
	if rec.Status == nil || !rec.Reported {
		// 没有自报状态：静默输出不能证明 Agent 就绪。
		return Readiness{Verdict: ReadinessNotReady, Reasons: []string{"status_not_reported"}}
	}
	switch rec.Status.State {
	case "idle":
		return Readiness{Verdict: ReadinessReady, Reasons: []string{"agent_reported_idle"}}
	case "blocked":
		// 登录、目录信任或权限对话框：禁止代答或强制发送。
		kind := rec.Status.Kind
		if kind == "" {
			kind = "unspecified"
		}
		return Readiness{Verdict: ReadinessNotReady, Reasons: []string{"agent_waiting_for_person:" + kind}}
	default:
		// working / done / error：会话正在忙或已经出错，都不是“等待首条指令”。
		return Readiness{Verdict: ReadinessNotReady,
			Reasons: []string{"agent_not_idle:" + rec.Status.State}}
	}
}

// InstructionGate 是首条任务指令的唯一投递入口。
//
// 它与 LaunchGate 承担同一种不变量，但对象不同：一次执行的首条指令最多投递一次，
// 无论上一次是成功、错误还是回执不明。控制服务重启后内存状态消失，因此必须用
// Restore 显式声明持久记录写了什么——记录说已经投递过，就永远不再投递。
type InstructionGate struct {
	mu       sync.Mutex
	claimed  map[string]bool
	sent     map[string]bool
	attempts map[string]int
}

// NewInstructionGate 创建投递入口。
func NewInstructionGate() *InstructionGate {
	return &InstructionGate{
		claimed:  make(map[string]bool),
		sent:     make(map[string]bool),
		attempts: make(map[string]int),
	}
}

// Claim 记录一次投递资格。同一执行重复 claim 会被接受（恢复时会重新进入同一格），
// 但已经投递过的执行不能再取得资格。
func (g *InstructionGate) Claim(runID string) error {
	if runID == "" {
		return newError(ErrLuwuNotDelivered, "delivery claim without a run", nil)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sent[runID] {
		return newError(ErrLuwuDeliveryClaimed, "first instruction already delivered for run", nil)
	}
	g.claimed[runID] = true
	return nil
}

// Restore 从持久记录恢复一次执行：delivered 为真表示这次执行已经取得过投递资格，
// 于是从此不再可投递。重启不会把它变回“可以再发一次”。
func (g *InstructionGate) Restore(runID string, delivered bool) {
	if runID == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.claimed[runID] = true
	if delivered {
		g.sent[runID] = true
	}
}

// DeliverOnce 在资格已记录的前提下最多调用一次 send。它不重试、不在出错后重新投递；
// 调用方必须按结果是否明确来记录，而不是据此再发一次。
func (g *InstructionGate) DeliverOnce(ctx context.Context, req InstructionRequest, send InstructionSender) (InstructionReceipt, error) {
	g.mu.Lock()
	if g.sent[req.RunID] {
		g.mu.Unlock()
		return InstructionReceipt{}, newError(ErrLuwuDeliveryClaimed,
			"first instruction already delivered for run", nil)
	}
	if !g.claimed[req.RunID] {
		g.mu.Unlock()
		return InstructionReceipt{}, newError(ErrLuwuNotDelivered,
			"delivery claim not recorded", nil)
	}
	g.sent[req.RunID] = true
	g.attempts[req.RunID]++
	g.mu.Unlock()

	return send(ctx, req)
}

// Attempts 返回某次执行实际调用投递入口的次数。测试用它证明“投递至多一次”。
func (g *InstructionGate) Attempts(runID string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.attempts[runID]
}
