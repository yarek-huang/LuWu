package dispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// 停止执行（POST /runs/{id}/stop 的业务层，§5.3）。
//
// 停止分两层，谁也不能代替谁：
//   - 停止意图先持久化（stop_intents）：它撤销排队中的首条指令，并让发送
//     claim 的事务重读后拒绝再来一次发送；
//   - 进程是否真的停下，只有运行时给出可信的观测记录才算数。节点不可达、没有
//     回执、记录绑定不到这次执行、身份连续核对不通过——都只是“未确认”，
//     执行继续 active=1、继续占着分工与 Bot 名额，绝不把“请求已发出”当停止事实。
//
// 只有后者成立时，才在同一个事务里写一条 reconciliation_records（action 为
// proven_ended、conclusion 为 ended，带证据来源）并释放 Run（active=0、
// release_proof_id 指向这条记录）。释放本身就把 Bot 本地调度名额还了回去：
// 名额按 active=1 且没有单独释放记录的执行计数。

// 停止动作。interrupt 只是输入动作（Ctrl+C，可能只中断当前 turn）；terminate
// 请求节点终止进程（terminal.kill）。
const (
	StopActionInterrupt = "interrupt"
	StopActionTerminate = "terminate"
)

// StopPort 是 StopRun 使用的节点运行时端口：按节点向运行时请求终止（或中断）
// 一个已绑定的终端，并取回节点观测到的记录。
//
// 它单独成一个接口，而不是加进 runtime.DispatchRuntime：派发只需要“启动一次”，
// “让进程停下”是另一项权限，不该因为能派发就顺手拥有。运行时给出的 StopResult
// 只是一条观测，是否构成停止事实由本包按核对规则判定。
type StopPort interface {
	// StopAndInspect 请求节点终止终端并返回观测到的记录。
	StopAndInspect(ctx context.Context, nodeID string, ref runtime.TerminalRef) (runtime.StopResult, error)
	// Interrupt 请求中断当前工作。它是输入动作，永远不是停止事实。
	Interrupt(ctx context.Context, nodeID string, ref runtime.TerminalRef, timeout time.Duration) (runtime.InterruptResult, error)
}

// stopRuntime 是节点运行时接口上可能同时存在的终止能力（例如 hc0123.Client）。
// 一个 DispatchRuntime 若实现了它，StopRun 不必额外接线也能走到节点。
type stopRuntime interface {
	StopAndInspect(ctx context.Context, ref runtime.TerminalRef) (runtime.StopResult, error)
	Interrupt(ctx context.Context, ref runtime.TerminalRef, timeout time.Duration) (runtime.InterruptResult, error)
}

// runtimeStopPort 把一个按节点绑定的运行时适配成 StopPort。
type runtimeStopPort struct {
	node string
	rt   stopRuntime
}

var _ StopPort = runtimeStopPort{}

func (p runtimeStopPort) StopAndInspect(ctx context.Context, nodeID string, ref runtime.TerminalRef) (runtime.StopResult, error) {
	return p.rt.StopAndInspect(ctx, ref)
}

func (p runtimeStopPort) Interrupt(ctx context.Context, nodeID string, ref runtime.TerminalRef, timeout time.Duration) (runtime.InterruptResult, error) {
	return p.rt.Interrupt(ctx, ref, timeout)
}

// StopRunIn 是一次停止执行的请求。
type StopRunIn struct {
	// ActorID 是发起停止的人。
	ActorID string
	// RunID 是要停下的执行。
	RunID string
	// Action 取 interrupt 或 terminate；空值按 terminate。
	Action string
	// Reason 是停止原因，必须记录。
	Reason string
	// RequestID 是审计用的请求身份（可空）。
	RequestID string
	// IdempotencyKey 是调用方给这次停止请求的幂等键。存储层没有为停止意图
	// 单独留幂等列：重复调用由状态本身保证幂等——已确认的停止直接返回、同
	// 动作的未确认意图复用同一行、写下的停止事实与释放只发生一次。
	IdempotencyKey string
	// ExpectRevision 是 If-Match 修订语义：给了就必须等于当前执行修订。
	ExpectRevision *int64
}

// StopRunOut 是一次停止请求的结果。
//
// Stopped 只在拿到可信的结束/停止事实时为真；Released 表示这次调用写下了
// 释放证明并把执行置为 active=0。两者都为假时执行仍然 active=1 且占着名额。
type StopRunOut struct {
	RunID           string
	StopIntentID    string
	Action          string
	State           string
	Stopped         bool
	Released        bool
	AlreadyEnded    bool
	Conclusion      string
	EvidenceSource  string
	TerminalAddress string
	ReleaseProofID  string
	Detail          string
	Active          bool
	Phase           string
	Revision        int64
}

// StopRun 请求停止一次执行：先持久化停止意图，再委托运行时端口终止进程，
// 只有可信的结束事实才释放执行。
func (s *Service) StopRun(ctx context.Context, in StopRunIn) (StopRunOut, error) {
	var out StopRunOut
	action := strings.TrimSpace(in.Action)
	if action == "" {
		action = StopActionTerminate
	}
	if action != StopActionInterrupt && action != StopActionTerminate {
		return out, refuse(RefuseInvalidAction, "停止动作只能是 interrupt 或 terminate").
			With("action", in.Action)
	}
	if strings.TrimSpace(in.Reason) == "" {
		return out, refuse(RefuseConfirmation, "停止执行必须记录原因")
	}

	run, err := s.deps.Store.Run(ctx, s.deps.Store.Read(), in.RunID)
	if err != nil {
		return out, err
	}
	if !run.Active {
		// 已经结束：幂等返回，不再向节点发任何请求。
		return s.stopRunAlreadyEnded(ctx, *run, action), nil
	}
	if run.Isolated {
		return out, refuse(RefuseRunIsolated, "执行已隔离，不能停止或重放输入").With("run_id", run.ID)
	}
	if in.ExpectRevision != nil && *in.ExpectRevision != run.Revision {
		return out, refuse(RefuseRevisionMismatch, "执行修订已变化，请重新读取后确认").
			With("current_revision", run.Revision).
			With("provided_revision", *in.ExpectRevision)
	}

	now := s.nowMS()
	var (
		intent            sqlite.StopIntent
		confirmedExisting bool
		endedInTx         bool
		endedRun          sqlite.Run
	)
	err = s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		cur, rerr := s.deps.Store.Run(ctx, tx, in.RunID)
		if rerr != nil {
			return rerr
		}
		if !cur.Active {
			endedInTx, endedRun = true, *cur
			return nil
		}
		if cur.Isolated {
			return refuse(RefuseRunIsolated, "执行已隔离，不能停止或重放输入").With("run_id", cur.ID)
		}
		if in.ExpectRevision != nil && *in.ExpectRevision != cur.Revision {
			return refuse(RefuseRevisionMismatch, "执行修订已变化，请重新读取后确认").
				With("current_revision", cur.Revision).
				With("provided_revision", *in.ExpectRevision)
		}
		stops, serr := s.deps.Store.ListStopIntentsForRun(ctx, tx, cur.ID)
		if serr != nil {
			return serr
		}
		for i := len(stops) - 1; i >= 0; i-- {
			if stops[i].State == sqlite.StopStateConfirmed {
				// A stop fact is already recorded: return it, never call the node again.
				intent = stops[i]
				confirmedExisting = true
				return nil
			}
		}
		for _, si := range stops {
			if si.State != sqlite.StopStateConfirmed && si.Action == action {
				intent = si
				break
			}
		}
		if intent.ID == "" {
			intent = sqlite.StopIntent{
				ID: uuid.NewString(), RunID: cur.ID, Action: action, Reason: in.Reason,
				State: sqlite.StopStateRequested, RequestedBy: in.ActorID, RequestedAt: now,
				Detail: "停止意图已记录；远端是否停止要等运行时的观测记录",
			}
			if ierr := s.deps.Store.InsertStopIntent(ctx, tx, intent); ierr != nil {
				return ierr
			}
			if _, eerr := s.deps.Store.AppendBusinessEvent(ctx, tx, "run.stop_requested", cur.ID,
				map[string]any{
					"run_id": cur.ID, "stop_intent_id": intent.ID, "action": action,
					"reason": in.Reason,
				}, now); eerr != nil {
				return eerr
			}
		}
		// 越过发送 claim 的执行进入 stop_pending：记录说正在停止它。发送之前的
		// 执行没有进程可停，停止意图本身就是那道闸（发送 claim 的事务会重读它）。
		if afterSendForStop(cur.Phase) && cur.Phase != sqlite.RunPhaseStopPending && cur.Phase != sqlite.RunPhaseEnded {
			if _, merr := s.deps.Store.SetRunPhase(ctx, tx, cur.ID, cur.Phase, sqlite.RunPhaseStopPending, now); merr != nil {
				return merr
			}
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	if endedInTx {
		return s.stopRunAlreadyEnded(ctx, endedRun, action), nil
	}

	if fresh, ferr := s.deps.Store.Run(ctx, s.deps.Store.Read(), run.ID); ferr == nil {
		run = fresh
	}
	out.RunID, out.StopIntentID, out.Action, out.State = run.ID, intent.ID, intent.Action, intent.State
	out.Active, out.Phase, out.Revision = true, run.Phase, run.Revision
	if confirmedExisting {
		if fresh, ferr := s.deps.Store.Run(ctx, s.deps.Store.Read(), run.ID); ferr == nil {
			out.Active, out.Phase, out.Revision = fresh.Active, fresh.Phase, fresh.Revision
		}
		out.State = sqlite.StopStateConfirmed
		out.Stopped = true
		out.Conclusion = sqlite.ReconcileConclusionEnded
		out.Detail = intent.Detail
		return out, nil
	}

	// 目标是启动回执绑定的那个会话：地址、创建时间、pid 一起指向具体进程。
	target, haveTarget := s.stopTargetOf(ctx, *run)
	if !haveTarget {
		return s.finishStopUnconfirmed(ctx, in, *run, intent,
			"这次执行没有绑定的会话（未取得确定回执），无法向节点请求停止", out)
	}
	nodeID := deref(run.NodeID)
	port := s.stopPortFor(nodeID)
	if port == nil {
		return s.finishStopUnconfirmed(ctx, in, *run, intent,
			"节点运行时没有接线停止动作；停止意图保持 pending", out)
	}

	callCtx, cancel := context.WithTimeout(ctx, s.deps.SendTimeout)
	defer cancel()

	if action == StopActionInterrupt {
		_, ierr := port.Interrupt(callCtx, nodeID, target, s.deps.SendTimeout)
		detail := "中断请求已发出；中断只是输入动作，不是停止事实"
		if ierr != nil {
			detail = "中断请求未送达：" + truncate(ierr.Error())
		}
		return s.finishStopUnconfirmed(ctx, in, *run, intent, detail, out)
	}

	result, serr := port.StopAndInspect(callCtx, nodeID, target)
	if serr != nil {
		// 传输失败或超时：可能停下来了也可能没有，没有可信记录就保持 pending。
		return s.finishStopUnconfirmed(ctx, in, *run, intent,
			"终止请求未取得节点回执："+truncate(serr.Error()), out)
	}
	if !result.Stopped || result.Record.State != runtime.TerminalFinished {
		return s.finishStopUnconfirmed(ctx, in, *run, intent,
			"节点未报告进程已结束（state="+string(result.Record.State)+"）；停止意图保持 pending", out)
	}

	// 节点说绑定的记录结束了。这句话是一份观测，不是结论：按与人工核对完全
	// 相同的规则再核一遍（身份连续、绑定吻合、没有其他 live 终端、残余写入已
	// 核对且干净），通过之后才写 proven_ended 记录并释放。
	obs := s.observe(ctx, s.deps.Store.Read(), run, nil)
	claim, cerr := s.claimOf(ctx, s.deps.Store.Read(), *run)
	if cerr != nil {
		return s.finishStopUnconfirmed(ctx, in, *run, intent,
			"核对依据读取失败："+truncate(cerr.Error()), out)
	}
	decision := runtime.Reconcile(claim, obs)
	if decision.Action != runtime.ReconcileProvenEnded {
		return s.finishStopUnconfirmed(ctx, in, *run, intent,
			"节点报告结束但核对未通过（"+strings.Join(decision.Reasons, ",")+"）；保持 pending", out)
	}
	return s.finishStopConfirmed(ctx, in, *run, intent, decision, obs)
}

// afterSendForStop 报告阶段是否已经越过发送 claim：只有这时才有进程可停、
// 才需要把阶段推到 stop_pending。
func afterSendForStop(phase string) bool {
	switch phase {
	case sqlite.RunPhaseSendClaimed, sqlite.RunPhaseAcknowledged,
		sqlite.RunPhaseLaunchUnknown, sqlite.RunPhaseReconciling, sqlite.RunPhaseStopPending:
		return true
	}
	return false
}

// stopTargetOf 从启动回执里取出这次执行绑定的终端引用。回执缺失、不是确定
// 回执或身份要素不全时返回 false：没有可指向的目标，就没有可发出的停止。
func (s *Service) stopTargetOf(ctx context.Context, run sqlite.Run) (runtime.TerminalRef, bool) {
	attempt, err := s.deps.Store.LaunchAttemptForRun(ctx, s.deps.Store.Read(), run.ID)
	if err != nil || attempt == nil {
		return runtime.TerminalRef{}, false
	}
	if attempt.Outcome != sqlite.AttemptAcknowledged {
		return runtime.TerminalRef{}, false
	}
	if attempt.ReceiptAddress == "" || attempt.ReceiptCreated == nil || attempt.ReceiptPid == nil {
		return runtime.TerminalRef{}, false
	}
	id := runtime.ReceiptIdentity{
		Address:   runtime.TerminalAddress(attempt.ReceiptAddress),
		CreatedMs: *attempt.ReceiptCreated,
		Pid:       int(*attempt.ReceiptPid),
	}
	if !id.Complete() {
		return runtime.TerminalRef{}, false
	}
	return runtime.TerminalRef{Node: runtime.NodeID(deref(run.NodeID)), Address: id.Address}, true
}

// stopPortFor 找出这个节点的停止端口：显式接线的优先，其次是节点运行时本身
// 同时实现了终止与中断能力的情形。
func (s *Service) stopPortFor(nodeID string) StopPort {
	if port := s.stopPort(); port != nil {
		return port
	}
	ports, ok := s.ports()
	if !ok {
		return nil
	}
	rt, ok := ports.For(runtime.NodeID(nodeID))
	if !ok {
		return nil
	}
	sr, ok := rt.(stopRuntime)
	if !ok {
		return nil
	}
	return runtimeStopPort{node: nodeID, rt: sr}
}

// finishStopConfirmed 记录可信的结束事实并释放执行：reconciliation 记录、
// active=0 与 release_proof 在同一个事务里写下，停止意图同时变为 confirmed。
func (s *Service) finishStopConfirmed(ctx context.Context, in StopRunIn, run sqlite.Run,
	intent sqlite.StopIntent, decision runtime.ReconcileDecision, obs runtime.NodeObservation) (StopRunOut, error) {
	now := s.nowMS()
	recordID := uuid.NewString()
	conclusion := sqlite.ReconcileConclusionEnded
	reasonsJSON, _ := json.Marshal(decision.Reasons)
	detail := "节点终止并核实结束：" + strings.Join(decision.Reasons, ",")
	var recordedBy *string
	if strings.TrimSpace(in.ActorID) != "" {
		recordedBy = &in.ActorID
	}
	requestID := in.RequestID
	if requestID == "" {
		requestID = in.IdempotencyKey
	}

	out := StopRunOut{
		RunID: run.ID, StopIntentID: intent.ID, Action: intent.Action,
		Stopped: true, Conclusion: conclusion,
		EvidenceSource:  string(decision.Evidence),
		TerminalAddress: string(decision.Address),
		ReleaseProofID:  recordID,
	}
	err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := s.deps.Store.InsertReconciliation(ctx, tx, sqlite.ReconciliationRecord{
			ID: recordID, RunID: run.ID, Action: string(decision.Action),
			Conclusion: &conclusion, EvidenceSource: string(decision.Evidence),
			TerminalAddress: string(decision.Address), Incarnation: decision.Incarnation.String(),
			Candidates: int64(decision.Candidates), ReasonsJSON: string(reasonsJSON),
			ObservedAt: obs.ObservedAt.UTC().UnixMilli(), RecordedBy: recordedBy, RecordedAt: now,
		}); err != nil {
			return err
		}
		released := true
		if rerr := s.deps.Store.ReleaseRun(ctx, tx, run.ID, recordID, now); rerr != nil {
			if errors.Is(rerr, sqlite.ErrConflict) {
				again, gerr := s.deps.Store.Run(ctx, tx, run.ID)
				if gerr != nil {
					return gerr
				}
				if again.Active {
					return rerr
				}
				released = false
			} else {
				return rerr
			}
		}
		if serr := s.deps.Store.SetStopIntentState(ctx, tx, intent.ID,
			sqlite.StopStateConfirmed, detail); serr != nil && !errors.Is(serr, sqlite.ErrConflict) {
			return serr
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID, ActorID: in.ActorID, ObjectID: run.ID,
			Action: auditActionRunStop, Result: audit.ResultOK,
			Summary: "停止执行并核实结束（" + intent.Action + "）：写入释放证明并释放执行",
		}, now); err != nil {
			return err
		}
		if _, eerr := s.deps.Store.AppendBusinessEvent(ctx, tx, "run.stopped", run.ID, map[string]any{
			"run_id": run.ID, "stop_intent_id": intent.ID, "action": intent.Action,
			"running_status_released": released, "release_proof_id": recordID,
			"conclusion": conclusion, "evidence_source": string(decision.Evidence),
		}, now); eerr != nil {
			return eerr
		}
		updated, uerr := s.deps.Store.Run(ctx, tx, run.ID)
		if uerr != nil {
			return uerr
		}
		out.Released = released
		out.Active, out.Phase, out.Revision = updated.Active, updated.Phase, updated.Revision
		return nil
	})
	if err != nil {
		return StopRunOut{}, err
	}
	out.State = sqlite.StopStateConfirmed
	out.Detail = detail
	return out, nil
}

// finishStopUnconfirmed 记录“请求已送达但还没有停止事实”：停止意图保持
// pending，执行保持 active=1，不写任何 reconciliation 记录。
func (s *Service) finishStopUnconfirmed(ctx context.Context, in StopRunIn, run sqlite.Run,
	intent sqlite.StopIntent, detail string, out StopRunOut) (StopRunOut, error) {
	now := s.nowMS()
	requestID := in.RequestID
	if requestID == "" {
		requestID = in.IdempotencyKey
	}
	err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if serr := s.deps.Store.SetStopIntentState(ctx, tx, intent.ID,
			sqlite.StopStatePending, detail); serr != nil && !errors.Is(serr, sqlite.ErrConflict) {
			return serr
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID, ActorID: in.ActorID, ObjectID: run.ID,
			Action: auditActionRunStop, Result: audit.ResultOK,
			Summary: "停止请求未确认（保持 pending）：" + truncate(detail),
		}, now); err != nil {
			return err
		}
		if _, eerr := s.deps.Store.AppendBusinessEvent(ctx, tx, "run.stop_unconfirmed", run.ID,
			map[string]any{
				"run_id": run.ID, "stop_intent_id": intent.ID, "action": intent.Action,
				"detail": detail, "staying_active": true,
			}, now); eerr != nil {
			return eerr
		}
		updated, uerr := s.deps.Store.Run(ctx, tx, run.ID)
		if uerr != nil {
			return uerr
		}
		out.Active, out.Phase, out.Revision = updated.Active, updated.Phase, updated.Revision
		return nil
	})
	if err != nil {
		return StopRunOut{}, err
	}
	out.State = sqlite.StopStatePending
	out.Detail = detail
	out.Stopped = false
	out.Released = false
	return out, nil
}

// stopRunAlreadyEnded 给出已结束执行的幂等结果：不再调用节点，不改变任何状态。
func (s *Service) stopRunAlreadyEnded(ctx context.Context, run sqlite.Run, action string) StopRunOut {
	out := StopRunOut{
		RunID: run.ID, Action: action, Active: false, Phase: run.Phase,
		Revision: run.Revision, AlreadyEnded: true,
		Detail: "执行已经结束，无需再停止",
	}
	if run.ReleaseProofID != nil {
		out.ReleaseProofID = *run.ReleaseProofID
		if rec, err := s.deps.Store.LatestReconciliation(ctx, s.deps.Store.Read(), run.ID); err == nil {
			if rec.Conclusion != nil {
				out.Conclusion = *rec.Conclusion
			}
			out.EvidenceSource = rec.EvidenceSource
			out.TerminalAddress = rec.TerminalAddress
		}
	}
	out.Stopped = out.Conclusion == sqlite.ReconcileConclusionEnded
	if stops, err := s.deps.Store.ListStopIntentsForRun(ctx, s.deps.Store.Read(), run.ID); err == nil {
		for i := len(stops) - 1; i >= 0; i-- {
			if stops[i].State == sqlite.StopStateConfirmed {
				out.StopIntentID, out.State, out.Action = stops[i].ID, stops[i].State, stops[i].Action
				if stops[i].Detail != "" {
					out.Detail = stops[i].Detail
				}
				break
			}
		}
	}
	return out
}
