package runtime

import (
	"context"
	"slices"
	"sync"
	"time"
)

// LaunchPhase 是控制服务知道的启动进度，不是进程事实。
// send_claimed 表示“可能已发送”，绝不等于“尚未启动”。
type LaunchPhase string

const (
	PhaseReserved           LaunchPhase = "reserved"
	PhasePreparing          LaunchPhase = "preparing"
	PhasePrepared           LaunchPhase = "prepared"
	PhaseSendClaimed        LaunchPhase = "send_claimed"
	PhaseAcknowledged       LaunchPhase = "acknowledged"
	PhasePreparationBlocked LaunchPhase = "preparation_blocked"
	PhaseLaunchUnknown      LaunchPhase = "launch_unknown"
	PhaseReconciling        LaunchPhase = "reconciling"
	PhaseStopPending        LaunchPhase = "stop_pending"
	PhaseEnded              LaunchPhase = "ended"
)

// LaunchClaim 是一次派发的唯一启动资格及关联要素。
type LaunchClaim struct {
	RequestID string
	RunID     string
	Node      NodeID
	Phase     LaunchPhase
	// SendClaimed 为真表示唯一的发送入口已经把本执行从 prepared 换到 send_claimed。
	// 一旦为真，任何恢复流程都不得把它变回可发送。
	SendClaimed bool
	ClaimedAt   time.Time
	// 启动参数，用于把现场记录重新关联到这次请求。
	Argv   []string
	Cwd    string
	Labels map[string]string
	// CoreIDAtSend 是发送时的运行时实例 id。为空表示当时未能记录，恢复时只能按 unknown 处理。
	CoreIDAtSend string
	// Address 是回执中给出的终端地址；回执丢失时为空。
	Address TerminalAddress
}

// Sender 是唯一一次启动发送的抽象。实现不得包含网络重试。
type Sender func(ctx context.Context, req StartRequest) (StartReceipt, error)

// StartRequest 是一次启动的固定参数。首站建议 keep=false、rm=false、wait=false、
// no_parent=true：不从控制服务继承终端父子身份，也不依赖自动 resume。
type StartRequest struct {
	Node     NodeID
	Argv     []string
	Cwd      string
	Env      map[string]string
	Labels   map[string]string
	Name     string
	On       string
	Keep     bool
	Remove   bool
	Wait     bool
	NoParent bool
}

// StartReceipt 是节点给出的启动回执。地址与记录只说明终端存在，
// 不说明编码程序已经开始工作。
type StartReceipt struct {
	Address  TerminalAddress
	Record   TerminalRecord
	CoreID   string
	Received time.Time
	// FirstMessage 只在模板启动时提供。
	FirstMessage *FirstMessage
}

// LaunchGate 是唯一的启动发送入口。
//
// 它实现两条不变量：
//  1. 未越过 send claim 的执行不能发送；
//  2. 越过 claim 的执行最多发送一次，无论上一次是成功、失败还是结果不明。
//
// 这里牺牲的是“结果不明时继续派发”的可用性，不是换取分布式 exactly-once 的承诺：
// 上游 hc 没有业务 idempotency_key，标签、live name 唯一和 spawn_pending 都不构成持久幂等。
type LaunchGate struct {
	mu       sync.Mutex
	claimed  map[string]bool
	sent     map[string]bool
	attempts map[string]int
}

// NewLaunchGate 创建发送入口。
func NewLaunchGate() *LaunchGate {
	return &LaunchGate{
		claimed:  make(map[string]bool),
		sent:     make(map[string]bool),
		attempts: make(map[string]int),
	}
}

// Claim 记录一次发送资格。同一执行重复 claim 会被接受（恢复时会重新进入同一阶段），
// 但已经发送过的执行不能再进入发送路径。
func (g *LaunchGate) Claim(claim LaunchClaim) error {
	if claim.RunID == "" {
		return newError(ErrLuwuNotClaimed, "run id required", nil)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sent[claim.RunID] {
		return newError(ErrLuwuAlreadyClaimed, "launch already sent for run", nil)
	}
	g.claimed[claim.RunID] = true
	return nil
}

// Restore 从持久记录恢复一次已越过发送 claim 的执行。
// 控制服务重启后不再有内存状态，因此必须显式声明“这一次已经发送过”，
// 否则新的发送入口会误以为可以首次发送。
func (g *LaunchGate) Restore(claim LaunchClaim) error {
	if claim.RunID == "" {
		return newError(ErrLuwuNotClaimed, "run id required", nil)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.claimed[claim.RunID] = true
	if claim.SendClaimed {
		g.sent[claim.RunID] = true
	}
	return nil
}

// StartOnce 在 claim 已记录的前提下最多调用一次 send。
// 它不重试、不在出错后重新发送；调用方必须按 IsAmbiguousLaunch 判断结果是否不明。
func (g *LaunchGate) StartOnce(ctx context.Context, claim LaunchClaim, send Sender) (StartReceipt, error) {
	g.mu.Lock()
	if g.sent[claim.RunID] {
		g.mu.Unlock()
		return StartReceipt{}, newError(ErrLuwuAlreadyClaimed, "launch already sent for run", nil)
	}
	if !claim.SendClaimed {
		g.mu.Unlock()
		return StartReceipt{}, newError(ErrLuwuNotClaimed, "phase has not reached send_claimed", nil)
	}
	if !g.claimed[claim.RunID] {
		g.mu.Unlock()
		return StartReceipt{}, newError(ErrLuwuNotClaimed, "claim not recorded", nil)
	}
	g.sent[claim.RunID] = true
	g.attempts[claim.RunID]++
	g.mu.Unlock()

	return send(ctx, StartRequest{
		Node:     claim.Node,
		Argv:     slices.Clone(claim.Argv),
		Cwd:      claim.Cwd,
		Labels:   cloneLabels(claim.Labels),
		Keep:     false,
		Remove:   false,
		Wait:     false,
		NoParent: true,
	})
}

// Attempts 返回某次执行实际调用发送入口的次数。测试用它证明“观测至多一次”。
func (g *LaunchGate) Attempts(runID string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.attempts[runID]
}

func cloneLabels(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// NodeObservation 是一次对节点的取证结果。
type NodeObservation struct {
	Node NodeID
	// Reachable 表示本次取证连上节点并完成了查询。false 时其余字段不可信。
	Reachable bool
	// CoreID 是节点当前运行时实例 id。core 状态被清空后会变化。
	CoreID string
	// Terminals 是含结束记录的完整列表（terminal.list all=true）。
	Terminals []TerminalRecord
	// LaunchFailure 是节点或人工给出的、可关联到此次启动的确定失败事实。
	// 首站 hc 没有业务请求 id，因此它只能来自发送调用本身的确定失败，
	// 或用户按受控核对流程提供的节点核查记录。
	LaunchFailure *LaunchFailure
	ObservedAt    time.Time
}

// LaunchFailure 是一次可关联到启动的确定失败或取消。
type LaunchFailure struct {
	Kind ErrorKind
	// Source 是 send_receipt 或 operator。
	Source  string
	RunID   string
	Message string
}

// ReconcileAction 是核对后允许的动作。
type ReconcileAction string

const (
	// ReconcileNone 表示还没有核对依据。
	ReconcileNone ReconcileAction = "none"
	// ReconcileAssociate 表示找到可关联现场：关联原 Run，不新建执行。
	ReconcileAssociate ReconcileAction = "associate"
	// ReconcileKeepUnknown 表示证据不足：保留 unknown 与分工占用，禁止自动重发。
	ReconcileKeepUnknown ReconcileAction = "keep_unknown"
	// ReconcileProvenNotStarted 表示得到可信未启动证明，可以结束旧尝试。
	ReconcileProvenNotStarted ReconcileAction = "proven_not_started"
	// ReconcileProvenEnded 表示已核实现场程序结束。解除占用前仍须核对原身份、
	// 子进程与相关写入、工作树现场。
	ReconcileProvenEnded ReconcileAction = "proven_ended"
	// ReconcileAwaitOperator 表示现场有多个候选或要素缺失，需要人工提供节点核查记录。
	ReconcileAwaitOperator ReconcileAction = "await_operator"
)

// ReconcileDecision 是核对结论。它从不包含“再发一次启动”。
type ReconcileDecision struct {
	Action ReconcileAction
	RunID  string
	// Address 与 Incarnation 只在成功关联候选时填充。
	Address     TerminalAddress
	Incarnation Incarnation
	// Candidates 是参与判断的现场记录数量。
	Candidates int
	// Reasons 是人可读的核对依据。
	Reasons []string
}

// MayResend 永远为假：恢复流程只有查询和核对权限，没有重新发送启动的权限。
func (ReconcileDecision) MayResend() bool { return false }

// Reconcile 根据 claim 与现场观测决定下一步。
//
// 判定顺序刻意保守：
//   - 未越过 send claim：本地发送器不变量即可证明未启动；
//   - 节点不可达、实例已变化、候选为空或候选不唯一：一律保留 unknown；
//   - 只有一个候选且参数、目录、时间窗全部吻合：关联原 Run；
//   - 候选已经 finished：结束事实成立，但解除占用还需现场核对。
func Reconcile(claim LaunchClaim, obs NodeObservation) ReconcileDecision {
	dec := ReconcileDecision{RunID: claim.RunID, Candidates: len(obs.Terminals)}

	if !claim.SendClaimed {
		dec.Action = ReconcileProvenNotStarted
		dec.Reasons = append(dec.Reasons, "sender_never_claimed")
		return dec
	}
	if !obs.Reachable {
		dec.Action = ReconcileKeepUnknown
		dec.Reasons = append(dec.Reasons, "node_unreachable")
		return dec
	}
	if claim.CoreIDAtSend == "" {
		dec.Action = ReconcileKeepUnknown
		dec.Reasons = append(dec.Reasons, "no_runtime_instance_recorded_at_send")
		return dec
	}
	if obs.CoreID != claim.CoreIDAtSend {
		// 实例已变化：地址与记录都可能被复用，旧现场无法与这次启动关联。
		dec.Action = ReconcileKeepUnknown
		dec.Reasons = append(dec.Reasons, "runtime_instance_changed")
		return dec
	}

	matches := correlateCandidates(claim, obs)
	if len(matches) == 0 {
		if f := obs.LaunchFailure; f != nil && f.Kind != "" && definiteFailure(f.Kind) && f.RunID == claim.RunID {
			dec.Action = ReconcileProvenNotStarted
			dec.Reasons = append(dec.Reasons, "definite_launch_failure:"+string(f.Kind))
			return dec
		}
		// 一次空列表不足以认定未启动：标签可被改写、记录可能已丢失。
		dec.Action = ReconcileKeepUnknown
		dec.Reasons = append(dec.Reasons, "no_matching_terminal")
		return dec
	}
	if len(matches) > 1 {
		dec.Action = ReconcileAwaitOperator
		dec.Reasons = append(dec.Reasons, "multiple_matching_terminals")
		return dec
	}

	rec := matches[0]
	dec.Address = rec.Address
	dec.Incarnation = IncarnationOf(obs.CoreID, rec)
	dec.Reasons = append(dec.Reasons, "argv_cwd_and_time_window_match")

	if rec.State == TerminalFinished {
		dec.Action = ReconcileProvenEnded
		dec.Reasons = append(dec.Reasons, "candidate_finished:"+rec.Reason)
		return dec
	}
	if _, ok := rec.LabelValue(correlationLabel); !ok {
		// 关联标签缺失但参数吻合：可能是被同一账户的客户端改写。
		dec.Reasons = append(dec.Reasons, "correlation_label_missing")
	}
	dec.Action = ReconcileAssociate
	return dec
}

// correlationLabel 是首站写入的检索标签键。它只作检索线索，
// 不承担授权、费用或清理归属的信任根。
const correlationLabel = "luwu.run"

// defaultSkew 是判断候选创建时间是否落在启动时间窗内的容差。
const defaultSkew = 60 * time.Second

// correlateCandidates 按 argv、cwd 与创建时间窗筛选可关联的终端记录。
// 标签只用于排序提示，不作为通过或不通过的充分条件。
func correlateCandidates(claim LaunchClaim, obs NodeObservation) []TerminalRecord {
	windowStart := claim.ClaimedAt.Add(-defaultSkew).UnixMilli()
	windowEnd := obs.ObservedAt.Add(defaultSkew).UnixMilli()
	if obs.ObservedAt.IsZero() {
		windowEnd = time.Now().Add(defaultSkew).UnixMilli()
	}

	var matches []TerminalRecord
	for _, rec := range obs.Terminals {
		if !slices.Equal(rec.Argv, claim.Argv) {
			continue
		}
		if claim.Cwd != "" && rec.Cwd != claim.Cwd {
			continue
		}
		if !claim.ClaimedAt.IsZero() && (rec.CreatedMs < windowStart || rec.CreatedMs > windowEnd) {
			continue
		}
		matches = append(matches, rec)
	}
	return matches
}

// definiteFailure 报告该错误类别是否构成“确定没有启动”的失败。
func definiteFailure(kind ErrorKind) bool {
	switch kind {
	case ErrSpawnFailed, ErrInvalidParams, ErrNameTaken, ErrInvalidTemplate, ErrMachineUnknown, ErrNotFound:
		return true
	default:
		return false
	}
}
