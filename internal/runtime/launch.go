package runtime

import (
	"context"
	"slices"
	"strconv"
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

// ClaimTrust 说明一份启动资格记录自身的来源。
//
// 零值不是“这次执行没有发送过”的意思，而是“这份记录不可信”：它可能还没写、写了一半、
// 读不出来、只剩一个 id，或者本来就不是本地持久存储里的那一条。
// 核对与恢复都不许据此下的任何结论——尤其是“未启动”。
type ClaimTrust string

const (
	// ClaimTrustUnspecified 是零值：来源不明、缺失或损坏的记录。
	ClaimTrustUnspecified ClaimTrust = ""
	// ClaimTrustLocalPersisted 表示这是控制服务本地持久存储里完整写入的一条记录，
	// 由唯一写入者在进入阶段时一并落盘。只有它能作为本地不变量的依据。
	ClaimTrustLocalPersisted ClaimTrust = "local_persisted"
)

// LaunchClaim 是一次派发的唯一启动资格及关联要素。
//
// 它是核对（Reconcile）的全部输入之一，因此它记录的必须是证据，不是猜测：
// 发送时记录不了节点进程身份，恢复时就只能按 unknown 处理。
type LaunchClaim struct {
	RequestID string
	RunID     string
	Node      NodeID
	// RecordTrust 说明这份记录自身的来源。零值（缺失、零值结构、只有 id、损坏）
	// 时，任何判决都只能是 unknown。
	RecordTrust ClaimTrust
	Phase       LaunchPhase
	// SendClaimed 为真表示唯一的发送入口已经把本执行从 prepared 换到 send_claimed。
	// 一旦为真，任何恢复流程都不得把它变回可发送。
	SendClaimed bool
	ClaimedAt   time.Time
	// SentAt 是启动请求真正发出的时刻（越过 send_claimed 时写入）。
	// 它用来核对“被观测的 core 进程是否从发送起持续运行”。为空时退回 ClaimedAt。
	SentAt time.Time
	// 启动参数，用于检索与人工核对；它们不是身份证明。
	Argv   []string
	Cwd    string
	Labels map[string]string
	// IdentityAtSend 是发送时观测到的节点进程级身份证据（hello + server.status）。
	// 缺失或不全时，任何恢复结论都只能是 unknown。
	IdentityAtSend NodeProcessIdentity
	// Receipt 是发送入口收到的确定回执；回执没有到达时为空。
	// 它是回执路径上唯一能把这次启动绑定到具体终端记录的要素。
	Receipt *ReceiptIdentity
}

// SentTime 返回核对进程连续性时使用的下界。
func (c LaunchClaim) SentTime() time.Time {
	if !c.SentAt.IsZero() {
		return c.SentAt
	}
	return c.ClaimedAt
}

// claimIntegrity 报告这份记录本身是不是一条可信、完整的启动资格记录。
// 返回值第一位是不可信的原因，第二位表示“确实不可信”；调用方必须按 unknown 处理：
// 缺失、零值结构、只有 RunID、来源不明与写了一半的记录都在此列。
func claimIntegrity(claim LaunchClaim) (string, bool) {
	switch {
	case claim.RunID == "":
		return "claim_record_missing_run", true
	case claim.RecordTrust != ClaimTrustLocalPersisted:
		return "claim_record_untrusted", true
	case claim.Node == "":
		return "claim_record_missing_node", true
	case claim.ClaimedAt.IsZero():
		return "claim_record_missing_claim_time", true
	}
	return "", false
}

// preSendPhase 报告阶段是否还停在发送之前。
// 这些阶段都表示发起进程尚未取得发送资格，也尚未有任何可能的发送。
func preSendPhase(p LaunchPhase) bool {
	switch p {
	case PhaseReserved, PhasePreparing, PhasePrepared, PhasePreparationBlocked:
		return true
	}
	return false
}

// postSendPhase 报告阶段是否确实停在发送资格之后。
//
// 只有显式列出的阶段算数：空值与不认识的字符串表示记录写了一半或已经损坏，
// 既不能读成“仍在发送之前”，也不能读成“已经发送”。
func postSendPhase(p LaunchPhase) bool {
	switch p {
	case PhaseSendClaimed, PhaseAcknowledged, PhaseLaunchUnknown, PhaseReconciling,
		PhaseStopPending, PhaseEnded:
		return true
	}
	return false
}

// neverSendClaimedReason 报告 claim 是否构成“这次执行从未取得发送资格”的可信证明。
// 返回空字符串表示构成；非空表示缺证据或记录自相矛盾，此时只能 keep_unknown。
//
// 构成证明要求全部成立：记录可信完整并绑定 Run 与节点；没有越过 send claim；
// 阶段仍在发送之前；没有回执；没有发送时刻。任何一项缺失或矛盾都不构成“未启动”证明。
func neverSendClaimedReason(claim LaunchClaim) string {
	if reason, bad := claimIntegrity(claim); bad {
		return reason
	}
	if claim.SendClaimed {
		return "claim_send_already_claimed"
	}
	if !preSendPhase(claim.Phase) {
		return "claim_phase_contradicts_send_claim"
	}
	if claim.Receipt != nil {
		return "claim_receipt_without_send_claim"
	}
	if !claim.SentAt.IsZero() {
		return "claim_sent_at_without_send_claim"
	}
	return ""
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
	Identity NodeProcessIdentity
	Received time.Time
	// FirstMessage 只在模板启动时提供。
	FirstMessage *FirstMessage
}

// ReceiptIdentityFrom 从回执里取出可用于绑定的身份要素。
// 记录缺少创建时间或 pid 时返回 nil：这样的回执不能绑定任何具体进程。
func ReceiptIdentityFrom(r StartReceipt) *ReceiptIdentity {
	id := ReceiptIdentity{Address: r.Address, CreatedMs: r.Record.CreatedMs}
	if r.Record.Pid != nil {
		id.Pid = *r.Record.Pid
	}
	if !id.Complete() {
		return nil
	}
	return &id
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
//
// 它只接受可信完整的记录：来源不明、缺失或自相矛盾的 claim 不能建立发送资格。
func (g *LaunchGate) Claim(claim LaunchClaim) error {
	if reason, bad := claimIntegrity(claim); bad {
		return newError(ErrLuwuNotClaimed, "claim record is not trusted: "+reason, nil)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sent[claim.RunID] {
		return newError(ErrLuwuAlreadyClaimed, "launch already sent for run", nil)
	}
	g.claimed[claim.RunID] = true
	return nil
}

// Restore 从持久记录恢复一次执行。控制服务重启后不再有内存状态，
// 因此必须显式声明记录里写了什么，否则新的发送入口会误以为可以首次发送。
//
// 它按记录内容保守处理：
//   - 记录不可信或不完整（缺失、零值结构、只有 RunID、来源不明、写了一半）：
//     不能证明没有发送过，一律按“可能已发送”处理并返回错误，这次执行从此不再可发送；
//   - 记录可信且已越过 send claim：按“已发送”恢复，不再可发送；
//   - 记录可信、字段自洽且仍停在发送之前：这是唯一允许恢复后首次发送的情形。
func (g *LaunchGate) Restore(claim LaunchClaim) error {
	reason, bad := claimIntegrity(claim)
	g.mu.Lock()
	defer g.mu.Unlock()
	if claim.RunID != "" {
		g.claimed[claim.RunID] = true
	}
	if bad {
		if claim.RunID != "" {
			// 不可信的记录不能证明没有发送过：占住发送资格，避免任何自动重发。
			g.sent[claim.RunID] = true
		}
		return newError(ErrLuwuNotClaimed, "restore refused: "+reason, nil)
	}
	if claim.SendClaimed {
		g.sent[claim.RunID] = true
		if !postSendPhase(claim.Phase) {
			// 标志说已经越过发送，阶段却空着或停在发送之前：记录自相矛盾。
			// 仍然按“可能已发送”占住资格，并如实报告记录不可用。
			return newError(ErrLuwuNotClaimed, "restore refused: claim_phase_contradicts_send_claim", nil)
		}
		return nil
	}
	if r := neverSendClaimedReason(claim); r != "" {
		// 标志说没发过，别的字段却指向发送之后：记录自相矛盾，按可能已发送处理。
		g.sent[claim.RunID] = true
		return newError(ErrLuwuNotClaimed, "restore refused: "+r, nil)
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
	if reason, bad := claimIntegrity(claim); bad {
		g.mu.Unlock()
		return StartReceipt{}, newError(ErrLuwuNotClaimed, "claim record is not trusted: "+reason, nil)
	}
	if !claim.SendClaimed {
		g.mu.Unlock()
		return StartReceipt{}, newError(ErrLuwuNotClaimed, "phase has not reached send_claimed", nil)
	}
	if !postSendPhase(claim.Phase) {
		g.mu.Unlock()
		return StartReceipt{}, newError(ErrLuwuNotClaimed, "claim phase contradicts send claim", nil)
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
//
// 它只放事实：可达性、节点进程身份、含结束记录的完整列表、人工核查记录与残余写入核对。
// 判决由 Reconcile 做，观测阶段不做任何推断。
type NodeObservation struct {
	Node NodeID
	// Reachable 表示本次取证连上节点并完成了查询。false 时其余字段不可信。
	Reachable bool
	// Identity 是取证时节点侧 core 与 holder 的进程级身份证据。
	Identity NodeProcessIdentity
	// Terminals 是含结束记录的完整列表（terminal.list all=true）。
	Terminals []TerminalRecord
	// Attestation 是人工受控核对记录；没有人工核对时为空。
	Attestation *Attestation
	// ResidualWrites 是残余写入的核对结果；未核对时为 nil，nil 不等于干净。
	ResidualWrites *ResidualWrites
	// LaunchFailure 是发送调用返回的确定失败类别。它只用于记录与升级人工核对：
	// 错误码加一个空列表都不能证明程序没有启动。
	LaunchFailure *LaunchFailure
	ObservedAt    time.Time
}

// LaunchFailure 是一次启动发送调用返回的错误事实。
// 它不是未启动证明：错误可能发生在程序已创建之后，列表也可能已经丢失。
type LaunchFailure struct {
	Kind  ErrorKind
	RunID string
}

// ReconcileAction 是核对后允许的动作。
type ReconcileAction string

const (
	// ReconcileNone 表示还没有核对依据。
	ReconcileNone ReconcileAction = "none"
	// ReconcileAssociate 表示有可信独立证据把现场绑定到原 Run：关联原 Run，不新建执行。
	ReconcileAssociate ReconcileAction = "associate"
	// ReconcileKeepUnknown 表示证据不足：保留 unknown 与分工占用，禁止自动重发。
	ReconcileKeepUnknown ReconcileAction = "keep_unknown"
	// ReconcileProvenNotStarted 表示得到可信未启动证明，可以结束旧尝试。
	// 它只在记录可信完整、绑定 Run 与节点、字段自洽且仍停在发送之前时给出；
	// 缺失、零值、只有 RunID 或来源不明的记录永不给这一结论。
	ReconcileProvenNotStarted ReconcileAction = "proven_not_started"
	// ReconcileProvenEnded 表示已核实现场程序结束。解除占用前仍需核对原身份、
	// 子进程与相关写入、工作树现场。
	ReconcileProvenEnded ReconcileAction = "proven_ended"
	// ReconcileAwaitOperator 表示现场有互相矛盾的线索，需要人工提供节点核查记录。
	ReconcileAwaitOperator ReconcileAction = "await_operator"
)

// ReconcileDecision 是核对结论。它从不包含“再发一次启动”。
type ReconcileDecision struct {
	Action ReconcileAction
	RunID  string
	// Evidence 是这条结论所依赖的证据来源。keep_unknown 时恒为 EvidenceNone。
	Evidence EvidenceSource
	// Address 与 Incarnation 只在成功绑定到具体终端记录时填充。
	Address     TerminalAddress
	Incarnation Incarnation
	// Candidates 是本次观测到的终端记录数量。
	Candidates int
	// Reasons 是人可读的核对依据。
	Reasons []string
}

// MayResend 永远为假：恢复流程只有查询和核对权限，没有重新发送启动的权限。
func (ReconcileDecision) MayResend() bool { return false }

// Reconcile 根据 claim 与现场观测决定下一步。
//
// 判定顺序刻意保守，任何一项不成立就停在 keep_unknown：
//  0. 记录自身必须可信完整：缺失、零值结构、只有 RunID、来源不明或写了一半的记录
//     不构成任何证明，包括“未启动”；
//  1. 未越过 send claim：只有可信完整、字段自洽且仍停在发送之前的记录，才是
//     “这次执行从未取得发送资格”的证明（证据 = local_sender_invariant）；
//  2. 已声明越过 send claim，阶段却仍在发送之前或记录字段自相矛盾：一律 unknown；
//  3. 节点不可达、或观测不是来自发送的目标节点：没有现场依据；
//  4. 发送时或取证时的节点进程身份要素缺失（空/丢失的 claim）：一律 unknown；
//  5. 实例连续性：core.id 变化＝状态被清空；core pid 变化＝core 进程换过；
//     uptime 不覆盖发送时刻＝中间重启过；holder 进程变化＝原程序可能已被丢弃；
//  6. 绑定：只有确定回执或人工受控核查记录能把这次启动绑定到一个具体终端进程。
//     argv/cwd/时间窗/标签只是线索，只能把结论升级为 await_operator；
//  7. 结束：需要绑定的记录以确定结果结束（或有核查记录确认程序已结束）、
//     同一 Run 没有其他 live 终端、也没有子终端在跑，并且残余写入已核对且干净。
//
// 发送错误码从不构成未启动证明：错误可能发生在程序已创建之后。
func Reconcile(claim LaunchClaim, obs NodeObservation) ReconcileDecision {
	dec := ReconcileDecision{RunID: claim.RunID, Evidence: EvidenceNone, Candidates: len(obs.Terminals)}

	if reason, bad := claimIntegrity(claim); bad {
		// 记录本身不可信：零值 LaunchClaim{}、只有 RunID、来源不明或写了一半，
		// 都不能读成“没有发送过”。
		return keepUnknown(dec, reason)
	}
	if !claim.SendClaimed {
		if reason := neverSendClaimedReason(claim); reason != "" {
			return keepUnknown(dec, reason)
		}
		dec.Action = ReconcileProvenNotStarted
		dec.Evidence = EvidenceLocalSenderInvariant
		dec.Reasons = append(dec.Reasons, "sender_never_claimed")
		return dec
	}
	if !postSendPhase(claim.Phase) {
		// 已经声明越过 send claim，阶段却空着、损坏或停在发送之前：
		// 记录自相矛盾，既不能说未启动，也不能据此关联，不猜。
		return keepUnknown(dec, "claim_phase_contradicts_send_claim")
	}
	if !obs.Reachable {
		return keepUnknown(dec, "node_unreachable")
	}
	if claim.Node == "" || obs.Node != claim.Node {
		// 观测必须来自发送的目标节点：别的节点的记录不能说明这次启动。
		return keepUnknown(dec, "node_mismatch")
	}
	if !claim.IdentityAtSend.Complete() {
		return keepUnknown(dec, "no_process_identity_at_send")
	}
	if !obs.Identity.Complete() {
		return keepUnknown(dec, "no_process_identity_at_observe")
	}

	if obs.Identity.CoreID != claim.IdentityAtSend.CoreID {
		// CoreInfo.id 只在状态被清空时重置：变化说明旧记录与旧地址都不可信。
		return keepUnknown(dec, "state_wiped_core_id_changed")
	}
	if obs.Identity.CorePid != claim.IdentityAtSend.CorePid {
		return keepUnknown(dec, "core_process_changed")
	}
	if !obs.Identity.CoversSince(claim.SentTime(), obs.ObservedAt) {
		return keepUnknown(dec, "core_uptime_does_not_cover_launch")
	}
	if obs.Identity.HolderInstance != claim.IdentityAtSend.HolderInstance ||
		obs.Identity.HolderPid != claim.IdentityAtSend.HolderPid {
		return keepUnknown(dec, "holder_process_changed")
	}

	// 发送错误只作为记录：它和空列表一样不能证明程序没有启动，
	// 因此它在任何 keep_unknown 结论里都会被记下，但不改变判决。
	if f := obs.LaunchFailure; f != nil && f.Kind != "" && f.RunID == claim.RunID {
		dec.Reasons = append(dec.Reasons, "launch_error_recorded:"+string(f.Kind))
	}

	binding, source, why := bindingFor(claim, obs)
	if binding == nil {
		dec = annotateHints(dec, claim, obs, TerminalAddress(""))
		dec = keepUnknown(dec, why)
		// keepUnknown 只清理结论字段，已记录的检索线索与错误说明保留。
		return dec
	}

	rec, ok := boundRecord(obs, binding.Address)
	if !ok {
		// 绑定过（例如回执）却查不到记录：记录可能已被清空，既不是未启动也不是结束。
		return keepUnknown(dec, "bound_record_missing")
	}
	if !binding.Matches(rec) {
		// 同一地址下换过进程（keep 新 shell，或状态被清空后地址被复用）。
		return keepUnknown(dec, "bound_record_identity_mismatch")
	}

	dec.Address = rec.Address
	dec.Incarnation = IncarnationOf(obs.Identity, rec)

	if hints := hintRecords(claim, obs); len(hints) > 0 {
		conflict := false
		for _, h := range hints {
			if h.Address != rec.Address {
				conflict = true
			}
		}
		if conflict {
			// 检索线索指向了另一个终端：不猜，转人工核对。
			dec.Action = ReconcileAwaitOperator
			dec.Evidence = EvidenceNone
			dec.Reasons = append(dec.Reasons, "conflicting_retrieval_hint")
			return dec
		}
	}

	if rec.State == TerminalFinished {
		if reason, ok := endBlockers(claim, obs, rec); !ok {
			return keepUnknown(dec, reason)
		}
		dec.Action = ReconcileProvenEnded
		dec.Evidence = source
		dec.Reasons = append(dec.Reasons, "bound_record_finished:"+reasonText(rec.Reason))
		return dec
	}
	if rec.Reason == ReasonSpawnPending {
		// spawn_pending 保留占位，holder 可能仍在启动原程序。
		return keepUnknown(dec, "record_spawn_pending")
	}
	if rec.Reason == ReasonSignaled || rec.Reason == ReasonHolderLost {
		// keep 丢失了原程序、等待新 shell：原程序已经不在，但结束与残余写入都未核实。
		return keepUnknown(dec, "program_lost_awaiting_shell")
	}
	if a := obs.Attestation; a != nil && a.Kind == AttestProgramEnded && a.Complete() {
		// 人工核查记录说程序已结束，但记录仍是 live：两者矛盾，不猜。
		return keepUnknown(dec, "attestation_contradicts_live_record")
	}

	dec.Action = ReconcileAssociate
	dec.Evidence = source
	dec.Reasons = append(dec.Reasons, "bound_by_"+string(source))
	return dec
}

func keepUnknown(dec ReconcileDecision, reason string) ReconcileDecision {
	dec.Action = ReconcileKeepUnknown
	dec.Evidence = EvidenceNone
	dec.Address = ""
	dec.Incarnation = Incarnation{}
	dec.Reasons = append(dec.Reasons, reason)
	return dec
}

// annotateHints 只记录检索线索的数量与地址，绝不据此下结论。
func annotateHints(dec ReconcileDecision, claim LaunchClaim, obs NodeObservation, bound TerminalAddress) ReconcileDecision {
	hints := hintRecords(claim, obs)
	dec.Reasons = append(dec.Reasons, "retrieval_hints:"+strconv.Itoa(len(hints)))
	for _, h := range hints {
		if h.Address != bound {
			dec.Reasons = append(dec.Reasons, "hint_address:"+string(h.Address))
		}
	}
	return dec
}

// bindingFor 找出能把这次启动绑定到具体终端进程的可信独立证据。
// 返回 nil 时 why 说明缺什么。
func bindingFor(claim LaunchClaim, obs NodeObservation) (*ReceiptIdentity, EvidenceSource, string) {
	if r := claim.Receipt; r != nil {
		if !r.Complete() {
			return nil, EvidenceNone, "receipt_identity_incomplete"
		}
		return r, EvidenceSendReceipt, ""
	}
	a := obs.Attestation
	if a == nil {
		return nil, EvidenceNone, "no_binding_evidence"
	}
	if !a.Complete() {
		return nil, EvidenceNone, "attestation_incomplete"
	}
	if a.Node != claim.Node {
		return nil, EvidenceNone, "attestation_other_node"
	}
	if a.RunID != claim.RunID {
		return nil, EvidenceNone, "attestation_other_run"
	}
	if !a.VerifiedAt.After(claim.SentTime()) {
		// 核查必须发生在发送之后，否则它看到的不是这次启动的现场。
		return nil, EvidenceNone, "attestation_before_send"
	}
	if !a.Identity.SameNodeProcess(obs.Identity) {
		return nil, EvidenceNone, "attestation_identity_mismatch"
	}
	if a.Kind == AttestProgramEnded {
		// 只证明“这个地址上的程序已经结束”，地址由回执或另一条绑定给出；
		// 本函数是唯一绑定来源，因此这里仍然按同一条记录绑定。
		if rec, ok := boundRecord(obs, a.Address); !ok || rec.CreatedMs != a.CreatedMs ||
			rec.Pid == nil || *rec.Pid != a.Pid {
			return nil, EvidenceNone, "attestation_end_identity_mismatch"
		}
	}
	return &ReceiptIdentity{Address: a.Address, CreatedMs: a.CreatedMs, Pid: a.Pid}, EvidenceAttestation, ""
}

// endBlockers 报告“可以认定这次执行已结束”还缺什么。
func endBlockers(claim LaunchClaim, obs NodeObservation, rec TerminalRecord) (string, bool) {
	if rec.Reason == ReasonSpawnPending {
		return "record_spawn_pending", false
	}
	// 同一执行的其他 live 终端与子终端都必须先结束。
	for _, other := range obs.Terminals {
		if other.Address == rec.Address {
			continue
		}
		if other.State != TerminalLive {
			continue
		}
		if other.Parent != nil && *other.Parent == rec.Address {
			return "child_terminals_still_live", false
		}
		if v, ok := other.LabelValue(correlationLabel); ok && v == claim.RunID {
			return "same_run_terminal_still_live", false
		}
	}
	if !obs.ResidualWrites.Clean() {
		if obs.ResidualWrites == nil || !obs.ResidualWrites.Checked {
			return "residual_writes_not_checked", false
		}
		return "residual_writes_present", false
	}
	return "", true
}

// boundRecord 按地址取记录。地址在同一个 core 上永久指向一个终端，
// 因此按地址最多只能选出一条记录。
func boundRecord(obs NodeObservation, address TerminalAddress) (TerminalRecord, bool) {
	var found TerminalRecord
	n := 0
	for _, rec := range obs.Terminals {
		if rec.Address == address {
			found = rec
			n++
		}
	}
	if n != 1 {
		return TerminalRecord{}, false
	}
	return found, true
}

// correlationLabel 是首站写入的检索标签键。它只作检索线索，
// 不承担授权、费用或清理归属的信任根。
const correlationLabel = "luwu.run"

// defaultSkew 是判断候选创建时间是否落在启动时间窗内的容差。
const defaultSkew = 60 * time.Second

// hintRecords 返回与本次启动参数相近的终端记录，只用于提醒人工核对。
// 标签可被同账户客户端改写，argv 相同也不代表同一次启动，因此它不参与绑定。
func hintRecords(claim LaunchClaim, obs NodeObservation) []TerminalRecord {
	windowStart := claim.SentTime().Add(-defaultSkew).UnixMilli()
	windowEnd := obs.ObservedAt.Add(defaultSkew).UnixMilli()
	if obs.ObservedAt.IsZero() {
		windowEnd = time.Now().Add(defaultSkew).UnixMilli()
	}

	var hints []TerminalRecord
	for _, rec := range obs.Terminals {
		if !slices.Equal(rec.Argv, claim.Argv) {
			continue
		}
		if claim.Cwd != "" && rec.Cwd != claim.Cwd {
			continue
		}
		if !claim.SentTime().IsZero() && (rec.CreatedMs < windowStart || rec.CreatedMs > windowEnd) {
			continue
		}
		hints = append(hints, rec)
	}
	return hints
}

func reasonText(reason string) string {
	if reason == "" {
		return "unknown_reason"
	}
	return reason
}
