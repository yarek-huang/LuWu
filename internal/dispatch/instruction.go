package dispatch

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// 首条任务指令的投递 (§6.1 「首条任务指令如何送达」)。
//
// 这一段刻意与启动发送分开，因为“启动过一次”不是“首条输入发过一次”：进程启动、
// 会话就绪、指令投递、开始工作各自留证据，任何一项都不能单独证明交付已通过。
// 因此这里有自己的持久 claim（`run_instruction_deliveries.run_id UNIQUE`）、自己的
// 唯一入口（`runtime.InstructionGate`）和自己的故障结论。
//
// 规则：
//   - 只有观测到目标会话就绪，才写下 claim 并投递一次；
//   - 没就绪、任务已取消、执行已隔离、模板已经带走首条消息，都只留下一条就绪
//     核对记录，不写 claim、不发任何字节；
//   - 回执丢失、控制服务重启、就绪状态反复变化，都不会让这次执行再投递一次：
//     claim 一旦写下就不再是“可以再发一次”的状态。

// 本地拒绝原因。它们只说明这次没有投递的原因，不代表任何远端事实。
const (
	InstructionRefuseNotActive      = "run_not_active"
	InstructionRefuseIsolated       = "run_isolated"
	InstructionRefuseTaskCancelled  = "task_cancelled_or_archived"
	InstructionRefuseStopIntent     = "stop_intent_pending"
	InstructionRefuseNotLaunched    = "launch_not_acknowledged"
	InstructionRefuseNoSession      = "no_verified_session"
	InstructionRefuseNoContent      = "instruction_content_unavailable"
	InstructionRefuseContentChanged = "instruction_content_digest_mismatch"
	InstructionRefuseNodeUnreached  = "node_unreachable"
	InstructionRefuseNoTransport    = "node_runtime_has_no_instruction_transport"
	InstructionRefuseAlreadyClaimed = "instruction_already_claimed"
)

// InstructionOutcome 是一次首条指令投递尝试的结果。
//
// Claimed 只在这一次调用写下唯一 claim 时为真；State 是投递记录的状态，
// 空表示还没有投递记录。Verdict 与 Reasons 是就绪判断，Refused 是本地拒绝。
type InstructionOutcome struct {
	RunID          string
	Claimed        bool
	AlreadyClaimed bool
	State          string
	Verdict        string
	Reasons        []string
	Refused        string
	Sent           bool
	Started        *bool
	Turn           *uint64
	Address        string
	Detail         string
}

// NeedsRetry 报告这次投递尝试之后是否值得在后台继续等就绪。
//
// 只有“还没有 claim、也没到不必再试”的观测才值得等：会话尚未就绪、节点暂时
// 不可达、还没有绑定会话都属于这一类。已经写下 claim、模板已经带走首条消息，
// 或本地已经明确拒绝（执行结束、被隔离、任务取消、有待处理的停止意图），都
// 不再重试——那几种情况下再试只会重复同一条拒绝记录，绝不会多投递一次。
func (o InstructionOutcome) NeedsRetry() bool {
	if o.Claimed || o.AlreadyClaimed {
		return false
	}
	if o.Verdict == string(runtime.ReadinessAlreadyDelivered) {
		return false
	}
	return !terminalInstructionRefusal(o.Refused)
}

// terminalInstructionRefusal 报告一个本地拒绝原因是否表示“永远不必再试”。
func terminalInstructionRefusal(refused string) bool {
	switch refused {
	case InstructionRefuseNotActive, InstructionRefuseIsolated,
		InstructionRefuseTaskCancelled, InstructionRefuseStopIntent,
		InstructionRefuseAlreadyClaimed:
		return true
	}
	return false
}

// DeliverFirstInstruction 在能验证目标会话就绪时自动投递一次首条任务指令。
//
// 它可以在同一次执行上被反复调用：一旦投递 claim 写下，之后的每一次调用都只是
// 读出记录，绝不发送；没有写 claim 的调用只留下就绪核对记录，因此“为什么没有发”
// 始终可回答，而“再发一次”在存储与内存两层都不存在。
func (s *Service) DeliverFirstInstruction(ctx context.Context, runID string) (InstructionOutcome, error) {
	out := InstructionOutcome{RunID: runID}
	run, err := s.deps.Store.Run(ctx, s.deps.Store.Read(), runID)
	if err != nil {
		return out, err
	}
	if err := s.restoreInstructionGate(ctx, *run); err != nil {
		return out, err
	}

	// 已经写下投递 claim：这次执行永远不再投递。重启、重复点击、就绪状态变化
	// 都只走到这一句。
	if existing, err := s.deps.Store.InstructionDeliveryForRun(ctx, s.deps.Store.Read(), runID); err == nil {
		out.AlreadyClaimed = true
		out.State = existing.State
		out.Address = existing.TargetAddress
		out.Detail = existing.Detail
		return out, nil
	} else if !errors.Is(err, sqlite.ErrNotFound) {
		return out, err
	}

	// 本地拒绝：取消先落库（停止意图已经在库里），隔离撤销输入权，这两种情况下
	// 排队中的首条指令必须被撤销，绝不能投递。
	if refused := s.instructionRefusal(ctx, s.deps.Store.Read(), *run); refused != "" {
		s.recordInstructionCheck(ctx, *run, sqlite.InstructionCheck{
			ID: uuid.NewString(), RunID: run.ID, NodeID: deref(run.NodeID),
			Verdict: sqlite.InstructionVerdictNotReady, Stage: sqlite.InstructionStageRefuse,
			RefusedBy: refused, ReasonsJSON: reasonsJSON([]string{refused}), ObservedAt: s.nowMS(),
		})
		out.Refused = refused
		return out, nil
	}

	// 当前没有投递 claim，因此也没有在途操作：可以先确认“读不到就绪依据”，
	// 再决定是否写下唯一 claim。
	readiness, reason, err := s.instructionReadiness(ctx, *run)
	if err != nil {
		return out, err
	}
	if reason != "" {
		// 观测本身没成（节点不可达、没有可信会话、内容不可用）：不是“没就绪”，
		// 而是没有依据；同样不写 claim。
		s.recordInstructionCheck(ctx, *run, sqlite.InstructionCheck{
			ID: uuid.NewString(), RunID: run.ID, NodeID: deref(run.NodeID),
			Verdict: sqlite.InstructionVerdictNotReady, Stage: sqlite.InstructionStageRefuse,
			RefusedBy: reason, ReasonsJSON: reasonsJSON([]string{reason}), ObservedAt: s.nowMS(),
		})
		out.Refused = reason
		return out, nil
	}
	if verdict := verdictOf(readiness.Verdict); verdict != sqlite.InstructionVerdictReady {
		// 未就绪 / 模板已带走首条消息：只记录观测到的事实，不写 claim、不发字节。
		s.recordInstructionCheck(ctx, *run, sqlite.InstructionCheck{
			ID: uuid.NewString(), RunID: run.ID, NodeID: deref(run.NodeID),
			Verdict: verdict, Stage: sqlite.InstructionStageObserve,
			ReasonsJSON: reasonsJSON(readiness.Reasons), ObservedAt: s.nowMS(),
		})
		out.Verdict, out.Reasons = string(readiness.Verdict), readiness.Reasons
		return out, nil
	}
	out.Verdict, out.Reasons = string(readiness.Verdict), readiness.Reasons

	delivery, target, text, refusal, err := s.instructionClaim(ctx, *run, readiness, out.Reasons)
	if err != nil {
		return out, err
	}
	if refusal != "" {
		return out, nil
	}

	return s.instructionSend(ctx, *run, delivery, target, text, out)
}

// instructionSend 投递一次并记录结果。
//
// 这是唯一可能把首条指令送出去的地方。调用前 claim 已经落库，因此这里只可能有
// 一次调用：内存入口拒绝第二次，存储的唯一索引也拒绝第二个 claim。
func (s *Service) instructionSend(ctx context.Context, run sqlite.Run,
	delivery sqlite.InstructionDelivery, target runtime.ReceiptIdentity, text string,
	out InstructionOutcome) (InstructionOutcome, error) {
	out.Claimed = true
	out.State = sqlite.InstructionStateClaimed
	out.Address = delivery.TargetAddress

	ports, ok := s.ports()
	if !ok {
		// 存储里已经有 claim，但这次进程拿不到运行时：如实留成 unknown，
		// 既不算没发，也不重发。
		return s.resolveInstruction(ctx, run, delivery.ID, sqlite.InstructionStateUnknown,
			"", "node runtime is not wired", s.nowMS(), out)
	}
	nodeRuntime, ok := ports.For(runtime.NodeID(delivery.NodeID))
	if !ok {
		return s.resolveInstruction(ctx, run, delivery.ID, sqlite.InstructionStateUnknown,
			"", "node runtime unavailable", s.nowMS(), out)
	}
	deliverer, ok := nodeRuntime.(runtime.InstructionRuntime)
	if !ok {
		return s.resolveInstruction(ctx, run, delivery.ID, sqlite.InstructionStateUnknown,
			"", "node runtime has no instruction transport", s.nowMS(), out)
	}

	if err := s.instructionGate.Claim(run.ID); err != nil {
		// 这个进程里已经投递过：这台机器不再发第二次。
		out.Detail = err.Error()
		return out, nil
	}

	req := runtime.InstructionRequest{
		RunID: run.ID, Node: runtime.NodeID(delivery.NodeID), Target: target,
		Text: text, Digest: delivery.ContentDigest,
	}
	// 与启动发送同样的理由：丢回执时对端永不回应，没有时限的调用会把整个步骤
	// 卡在“已经投递、结果不明”上。超时只得到 unknown，不会让远端更安全。
	sendCtx, cancel := context.WithTimeout(ctx, s.deps.SendTimeout)
	receipt, sendErr := s.instructionGate.DeliverOnce(sendCtx, req,
		func(ctx context.Context, req runtime.InstructionRequest) (runtime.InstructionReceipt, error) {
			return deliverer.DeliverInstructionOnce(ctx, req)
		})
	cancel()
	sentAt := s.nowMS()

	if sendErr != nil {
		// 明确的错误也可能是程序已经收到了：记成 unknown，绝不据此再投递一次。
		return s.resolveInstruction(ctx, run, delivery.ID, sqlite.InstructionStateUnknown,
			"", truncate(sendErr.Error()), sentAt, out)
	}
	out.Sent = true
	out.Started, out.Turn = receipt.Started, receipt.Turn
	if !receipt.Sent {
		// 运行时回了话，却没有说输入已经被接收：这一格仍然是“无法确认投递”，
		// 不按投递成功记，也不重发。
		return s.resolveInstruction(ctx, run, delivery.ID, sqlite.InstructionStateUnknown,
			instructionReceiptJSON(receipt, delivery.ContentDigest), "runtime_did_not_accept_input",
			sentAt, out)
	}
	return s.resolveInstruction(ctx, run, delivery.ID, sqlite.InstructionStateAcknowledged,
		instructionReceiptJSON(receipt, delivery.ContentDigest), receiptDetail(receipt), sentAt, out)
}

// resolveInstruction 记录一次投递调用的结果。sentAt 是那次投递调用结束的时刻。
func (s *Service) resolveInstruction(ctx context.Context, run sqlite.Run, deliveryID, state,
	receiptJSON, detail string, sentAt int64, out InstructionOutcome) (InstructionOutcome, error) {
	now := s.nowMS()
	err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := s.deps.Store.ResolveInstructionDelivery(ctx, tx, deliveryID, state,
			receiptJSON, detail, sentAt, now); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				// 已经记录过结果：不改写，也不再发一次。
				return nil
			}
			return err
		}
		kind := "run.instruction_unknown"
		if state == sqlite.InstructionStateAcknowledged {
			kind = "run.instruction_delivered"
		}
		_, eerr := s.deps.Store.AppendBusinessEvent(ctx, tx, kind, run.ID, map[string]any{
			"run_id": run.ID, "state": state, "detail": detail,
		}, now)
		return eerr
	})
	if err != nil {
		return out, err
	}
	out.State, out.Detail = state, detail
	s.deps.Logger.Log(ctx, slog.LevelInfo, "first_instruction_recorded",
		"run_id", run.ID, "state", state)
	return out, nil
}

// instructionReadiness 观测目标会话并给出就绪判断。
//
// 返回的 reason 非空表示观测本身没有做成（节点不可达、没有可信会话、内容不可用），
// 与“观测到了但没就绪”是两件事：前者没有依据，后者有依据说不能投递。
func (s *Service) instructionReadiness(ctx context.Context, run sqlite.Run) (runtime.Readiness, string, error) {
	target, text, reason, err := s.instructionTarget(ctx, run)
	if err != nil || reason != "" {
		return runtime.Readiness{}, reason, err
	}
	_ = text

	ports, ok := s.ports()
	if !ok {
		return runtime.Readiness{}, InstructionRefuseNodeUnreached, nil
	}
	nodeRuntime, ok := ports.For(runtime.NodeID(deref(run.NodeID)))
	if !ok {
		return runtime.Readiness{}, InstructionRefuseNodeUnreached, nil
	}
	if _, ok := nodeRuntime.(runtime.InstructionRuntime); !ok {
		return runtime.Readiness{}, InstructionRefuseNoTransport, nil
	}
	listCtx, cancel := context.WithTimeout(ctx, s.deps.SendTimeout)
	records, lerr := nodeRuntime.ListIncludingFinished(listCtx, runtime.ListRequest{
		Node: runtime.NodeID(deref(run.NodeID)),
	})
	cancel()
	if lerr != nil {
		// 节点不可达：没有现场依据，不说未就绪，也不投递。
		return runtime.Readiness{}, InstructionRefuseNodeUnreached, nil
	}
	rec, found := findTerminal(records, target.Address)
	if !found {
		// 回执绑定的记录查不到：可能记录被清空。没有依据可以往哪里发。
		return runtime.Readiness{
			Verdict: runtime.ReadinessNotReady, Reasons: []string{"bound_record_missing"},
		}, "", nil
	}
	return runtime.SessionReadiness(rec, target), "", nil
}

// instructionTarget 给出这次执行的首条指令要发给谁、发什么。
//
// 目标是启动回执绑定的那个会话（地址 + 创建时间 + pid）；正文来自预检冻结的渲染
// 上下文，按摘要从内容寻址存储里取，取到的字节必须与冻结的摘要一致。
func (s *Service) instructionTarget(ctx context.Context, run sqlite.Run) (runtime.ReceiptIdentity, string, string, error) {
	attempt, err := s.deps.Store.LaunchAttemptForRun(ctx, s.deps.Store.Read(), run.ID)
	if err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			return runtime.ReceiptIdentity{}, "", InstructionRefuseNotLaunched, nil
		}
		return runtime.ReceiptIdentity{}, "", "", err
	}
	if attempt.Outcome != sqlite.AttemptAcknowledged {
		return runtime.ReceiptIdentity{}, "", InstructionRefuseNotLaunched, nil
	}
	if attempt.ReceiptAddress == "" || attempt.ReceiptCreated == nil || attempt.ReceiptPid == nil {
		return runtime.ReceiptIdentity{}, "", InstructionRefuseNoSession, nil
	}
	target := runtime.ReceiptIdentity{
		Address:   runtime.TerminalAddress(attempt.ReceiptAddress),
		CreatedMs: *attempt.ReceiptCreated,
		Pid:       int(*attempt.ReceiptPid),
	}
	if !target.Complete() {
		return runtime.ReceiptIdentity{}, "", InstructionRefuseNoSession, nil
	}

	snapshot, err := s.deps.Store.RunSnapshot(ctx, s.deps.Store.Read(), run.ID)
	if err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			return runtime.ReceiptIdentity{}, "", InstructionRefuseNoContent, nil
		}
		return runtime.ReceiptIdentity{}, "", "", err
	}
	if s.deps.Blobs == nil {
		return runtime.ReceiptIdentity{}, "", InstructionRefuseNoContent, nil
	}
	text, err := s.deps.Blobs.Get(snapshot.RenderedDigest)
	if err != nil {
		// 冻结的渲染上下文读不出来（或内容与摘要不符）：没有正文就没有可投递的指令。
		return runtime.ReceiptIdentity{}, "", InstructionRefuseNoContent, nil
	}
	sum := sha256.Sum256(text)
	if hex.EncodeToString(sum[:]) != snapshot.RenderedDigest {
		return runtime.ReceiptIdentity{}, "", InstructionRefuseContentChanged, nil
	}
	return target, string(text), "", nil
}

// instructionClaim 在一个写事务里重核前提并写下唯一的投递 claim。
//
// 事务里重核是必须的：取消与隔离都可能在观测之后、写 claim 之前落地。只有在
// claim 真的写下的情况下它才返回 delivery，调用方据此最多投递一次。
func (s *Service) instructionClaim(ctx context.Context, run sqlite.Run, readiness runtime.Readiness,
	reasons []string) (sqlite.InstructionDelivery, runtime.ReceiptIdentity, string, string, error) {
	target, text, reason, err := s.instructionTarget(ctx, run)
	if err != nil || reason != "" {
		return sqlite.InstructionDelivery{}, runtime.ReceiptIdentity{}, "", reason, err
	}
	now := s.nowMS()
	delivery := sqlite.InstructionDelivery{
		ID: uuid.NewString(), RunID: run.ID, NodeID: deref(run.NodeID),
		State:         sqlite.InstructionStateClaimed,
		TargetAddress: string(target.Address), TargetCreated: target.CreatedMs,
		TargetPid: int64(target.Pid),
		// 正文留在内容寻址存储里，记录里只有摘要与长度。
		ContentDigest: sha256Hex(text), ContentBytes: int64(len(text)),
		ReadyEvidence: strings.Join(readiness.Reasons, ","),
		ClaimedAt:     now, RecordedAt: now, UpdatedAt: now,
	}
	var refused string
	if err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		current, rerr := s.deps.Store.Run(ctx, tx, run.ID)
		if rerr != nil {
			return rerr
		}
		if r := s.instructionRefusal(ctx, tx, *current); r != "" {
			refused = r
			return nil
		}
		if ierr := s.deps.Store.InsertInstructionDelivery(ctx, tx, delivery); ierr != nil {
			if errors.Is(ierr, sqlite.ErrConflict) {
				// UNIQUE(run_id)：claim 已经存在，这不是第一个投递者。绝不投递。
				refused = InstructionRefuseAlreadyClaimed
				return nil
			}
			return ierr
		}
		_, eerr := s.deps.Store.AppendBusinessEvent(ctx, tx, "run.instruction_claimed", run.ID,
			map[string]any{
				"run_id": run.ID, "address": string(target.Address),
				"content_digest": delivery.ContentDigest, "content_bytes": delivery.ContentBytes,
				"ready_evidence": delivery.ReadyEvidence,
			}, now)
		return eerr
	}); err != nil {
		return sqlite.InstructionDelivery{}, runtime.ReceiptIdentity{}, "", "", err
	}
	if refused != "" {
		s.recordInstructionCheck(ctx, run, sqlite.InstructionCheck{
			ID: uuid.NewString(), RunID: run.ID, NodeID: delivery.NodeID,
			Verdict: sqlite.InstructionVerdictNotReady, Stage: sqlite.InstructionStageRefuse,
			RefusedBy: refused, ReasonsJSON: reasonsJSON(reasons), ObservedAt: now,
		})
		return sqlite.InstructionDelivery{}, runtime.ReceiptIdentity{}, "", refused, nil
	}
	s.recordInstructionCheck(ctx, run, sqlite.InstructionCheck{
		ID: uuid.NewString(), RunID: run.ID, NodeID: delivery.NodeID,
		Verdict: sqlite.InstructionVerdictReady, Stage: sqlite.InstructionStageDeliver,
		ReasonsJSON: reasonsJSON(reasons), ObservedAt: now,
	})
	return delivery, target, text, "", nil
}

// instructionRefusal 报告这次执行现在不能投递首条指令的本地原因。
//
// 停止意图先落库：任务取消之后排队中的首条指令必须被撤销，绝不投递。隔离撤销
// 输入权，理由相同。
func (s *Service) instructionRefusal(ctx context.Context, q sqlite.Querier, run sqlite.Run) string {
	if !run.Active {
		return InstructionRefuseNotActive
	}
	if run.Isolated {
		return InstructionRefuseIsolated
	}
	// 停止意图先落库：取消任务时会同时写入任务状态与停止意图，先看停止意图能给出
	// 更准确的原因——排队中的这条输入是被撤销的，而不是“任务不存在”。
	stops, err := s.deps.Store.ListStopIntentsForRun(ctx, q, run.ID)
	if err != nil {
		return InstructionRefuseStopIntent
	}
	if len(stops) > 0 {
		return InstructionRefuseStopIntent
	}
	task, err := s.deps.Store.Task(ctx, q, run.TaskID)
	if err != nil {
		return InstructionRefuseTaskCancelled
	}
	if taskStartable(task) != nil {
		return InstructionRefuseTaskCancelled
	}
	return ""
}

// restoreInstructionGate 把持久记录读回内存入口：控制服务重启后没有内存状态，
// 因此已经写下投递 claim 的执行必须按“已经投递过”恢复，从此不再投递。
func (s *Service) restoreInstructionGate(ctx context.Context, run sqlite.Run) error {
	s.restoredMu.Lock()
	key := "instruction:" + run.ID
	if s.restored[key] {
		s.restoredMu.Unlock()
		return nil
	}
	s.restored[key] = true
	s.restoredMu.Unlock()

	_, err := s.deps.Store.InstructionDeliveryForRun(ctx, s.deps.Store.Read(), run.ID)
	claimed := err == nil
	s.instructionGate.Restore(run.ID, claimed)
	return nil
}

// recordInstructionCheck 追加一条就绪核对记录。它不改任何状态，也不发任何字节：
// 它只回答“为什么这次没有投递”。
func (s *Service) recordInstructionCheck(ctx context.Context, run sqlite.Run, check sqlite.InstructionCheck) {
	now := s.nowMS()
	if check.RecordedAt == 0 {
		check.RecordedAt = now
	}
	if err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := s.deps.Store.InsertInstructionCheck(ctx, tx, check); err != nil {
			return err
		}
		_, eerr := s.deps.Store.AppendBusinessEvent(ctx, tx, "run.instruction_checked", run.ID,
			map[string]any{
				"run_id": run.ID, "verdict": check.Verdict, "stage": check.Stage,
				"refused_by": check.RefusedBy, "reasons": check.ReasonsJSON,
			}, now)
		return eerr
	}); err != nil {
		s.deps.Logger.Log(ctx, slog.LevelWarn, "instruction_check_not_recorded",
			"run_id", run.ID, "reason", err.Error())
	}
}

// verdictOf 把就绪结论映射到存储里的取值。
func verdictOf(verdict runtime.ReadinessVerdict) string {
	switch verdict {
	case runtime.ReadinessReady:
		return sqlite.InstructionVerdictReady
	case runtime.ReadinessAlreadyDelivered:
		return sqlite.InstructionVerdictAlreadyDelivered
	default:
		return sqlite.InstructionVerdictNotReady
	}
}

func findTerminal(records []runtime.TerminalRecord, address runtime.TerminalAddress) (runtime.TerminalRecord, bool) {
	for _, rec := range records {
		if rec.Address == address {
			return rec, true
		}
	}
	return runtime.TerminalRecord{}, false
}

func reasonsJSON(reasons []string) string {
	if reasons == nil {
		reasons = []string{}
	}
	raw, err := json.Marshal(reasons)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// instructionReceiptJSON 记录回执里能被核对的事实。正文不进日志也不进记录，
// 只有摘要；started 与 turn 可空，空值就是“没有上报”而不是“没有开始”。
func instructionReceiptJSON(r runtime.InstructionReceipt, digest string) string {
	payload := map[string]any{
		"sent": r.Sent, "started": r.Started, "turn": r.Turn, "reason": r.Reason,
		"content_digest": digest, "received_ms": r.Received.UTC().UnixMilli(),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	return string(raw)
}

// receiptDetail 用一句话说明回执给出了什么、没给出什么。
func receiptDetail(r runtime.InstructionReceipt) string {
	parts := []string{"input_accepted"}
	switch {
	case r.Started == nil:
		// 已发，缺少开始工作的依据：不能读成“没有开始”，也不能自动补发。
		parts = append(parts, "work_started_not_reported")
	case *r.Started:
		parts = append(parts, "work_started_reported")
	default:
		parts = append(parts, "work_not_started_reported")
	}
	if r.Reason != "" {
		parts = append(parts, "reason:"+r.Reason)
	}
	return strings.Join(slices.Compact(parts), ",")
}
