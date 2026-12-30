package dispatch

import (
	"context"
	"errors"
	"testing"

	"github.com/yarek-huang/LuWu/internal/gitops"
	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// finishedRecordOf builds the finished terminal record bound to the run's receipt.
func finishedRecordOf(t *testing.T, f *testFixture, runID string) runtime.TerminalRecord {
	t.Helper()
	_, created, pid := receiptOf(t, f, runID)
	rec := termRecord(runID, created, pid, runtime.TerminalFinished, true)
	rec.Reason = runtime.ReasonKilled
	exit := 0
	rec.ExitCode = &exit
	return rec
}

func cleanResidual() *fakeWorkspaces {
	return &fakeWorkspaces{
		status: gitops.WorktreeStatus{Checked: true, Dirty: false, HeadOID: "0123456789012345678901234567890123456789"},
	}
}

// stopping returns a fake node and fake stop port set up so that a terminate
// call really finishes the bound record on the node.
func stopping(t *testing.T, f *testFixture, runID string) (*fakeNode, *fakeStop) {
	t.Helper()
	node := newFakeNode(f.identity)
	node.setRecords(liveRecordOf(t, f, runID, true))
	stop := &fakeStop{result: runtime.StopResult{
		Stopped: true,
		Record:  runtime.TerminalRecord{Address: fixtureTermAddr, State: runtime.TerminalFinished},
	}}
	stop.beforeReturn = func() {
		node.setRecords(finishedRecordOf(t, f, runID))
	}
	return node, stop
}

// TestStopRunReleasesOnlyWithATrustedStopFact：运行时给出可信的结束记录，核对规则
// 通过之后才写 proven_ended 记录并在同一事务里释放 Run（active=0、release_proof）；
// 停止意图变为 confirmed，Bot 本地调度名额随之释放，审计有记录。
func TestStopRunReleasesOnlyWithATrustedStopFact(t *testing.T) {
	ctx := context.Background()
	f := newTestFixture(t)
	runID, _ := f.seedRun(runSpec{Attempt: true})
	node, stop := stopping(t, f, runID)
	svc := f.service(node, cleanResidual(), Options{Stop: stop})

	before, err := f.store.CountBotSlots(ctx, f.store.Read(), f.botID)
	if err != nil || before != 1 {
		t.Fatalf("停止前 Bot 名额 = %d（err=%v），期望 1", before, err)
	}

	out, err := svc.StopRun(ctx, StopRunIn{
		ActorID: f.actorID, RunID: runID, Action: StopActionTerminate,
		Reason: "用户要求停止这条执行", RequestID: "req-stop-1",
	})
	if err != nil {
		t.Fatalf("StopRun: %v", err)
	}
	if !out.Stopped || !out.Released || out.Active {
		t.Fatalf("可信停止之后应释放执行: %+v", out)
	}
	if out.State != sqlite.StopStateConfirmed || out.Conclusion != sqlite.ReconcileConclusionEnded {
		t.Fatalf("停止结论 = %+v", out)
	}
	if out.TerminalAddress != fixtureTermAddr || out.ReleaseProofID == "" {
		t.Fatalf("停止证据缺失: %+v", out)
	}
	if stop.callCount() != 1 {
		t.Fatalf("StopAndInspect 调用次数 = %d，期望 1", stop.callCount())
	}
	if len(stop.targets) != 1 || string(stop.targets[0].Address) != fixtureTermAddr {
		t.Fatalf("停止目标 = %+v，期望绑定回执地址 %s", stop.targets, fixtureTermAddr)
	}

	run := f.readRun(runID)
	if run.Active || run.Phase != sqlite.RunPhaseEnded {
		t.Fatalf("释放后的执行 = active=%v phase=%s", run.Active, run.Phase)
	}
	if run.ReleaseProofID == nil || *run.ReleaseProofID != out.ReleaseProofID {
		t.Fatalf("release_proof_id = %v，期望 %s", run.ReleaseProofID, out.ReleaseProofID)
	}
	rec, err := f.store.LatestReconciliation(ctx, f.store.Read(), runID)
	if err != nil {
		t.Fatalf("read reconciliation: %v", err)
	}
	if rec.Action != "proven_ended" || rec.Conclusion == nil || *rec.Conclusion != sqlite.ReconcileConclusionEnded {
		t.Fatalf("reconciliation 记录 = action=%s conclusion=%v", rec.Action, rec.Conclusion)
	}
	if rec.EvidenceSource == "" || rec.TerminalAddress != fixtureTermAddr {
		t.Fatalf("reconciliation 证据 = source=%q address=%q", rec.EvidenceSource, rec.TerminalAddress)
	}
	stops, err := f.store.ListStopIntentsForRun(ctx, f.store.Read(), runID)
	if err != nil || len(stops) != 1 {
		t.Fatalf("stop intents = %d（err=%v），期望 1", len(stops), err)
	}
	if stops[0].State != sqlite.StopStateConfirmed || stops[0].Action != sqlite.StopTerminate {
		t.Fatalf("停止意图 = %+v", stops[0])
	}
	after, err := f.store.CountBotSlots(ctx, f.store.Read(), f.botID)
	if err != nil || after != 0 {
		t.Fatalf("释放后 Bot 名额 = %d（err=%v），期望 0", after, err)
	}
	audits, err := f.store.AuditEvents(ctx, f.store.Read(), auditActionRunStop, 10)
	if err != nil || len(audits) == 0 {
		t.Fatalf("缺少 run.stop 审计记录: n=%d err=%v", len(audits), err)
	}
}

// TestStopRunKeepsTheRunActiveWithoutATrustedFact：没有可信的结束/停止事实时
// （回执失败、节点说还没停、身份不连续、中断请求），执行保持 active=1、停止意图
// 保持 pending，不写任何 reconciliation 记录，也绝不释放名额。
func TestStopRunKeepsTheRunActiveWithoutATrustedFact(t *testing.T) {
	cases := []struct {
		name  string
		build func(t *testing.T, f *testFixture, runID string) (*fakeNode, *fakeStop, StopRunIn)
		want  string
	}{
		{
			name: "node call failed",
			build: func(t *testing.T, f *testFixture, runID string) (*fakeNode, *fakeStop, StopRunIn) {
				node := newFakeNode(f.identity)
				node.setRecords(liveRecordOf(t, f, runID, true))
				stop := &fakeStop{err: errors.New("connection reset")}
				return node, stop, StopRunIn{ActorID: f.actorID, RunID: runID, Action: StopActionTerminate, Reason: "停止"}
			},
			want: "未取得节点回执",
		},
		{
			name: "node answered but did not stop",
			build: func(t *testing.T, f *testFixture, runID string) (*fakeNode, *fakeStop, StopRunIn) {
				node := newFakeNode(f.identity)
				node.setRecords(liveRecordOf(t, f, runID, true))
				stop := &fakeStop{result: runtime.StopResult{Stopped: false, Record: runtime.TerminalRecord{
					Address: fixtureTermAddr, State: runtime.TerminalLive,
				}}}
				return node, stop, StopRunIn{ActorID: f.actorID, RunID: runID, Action: StopActionTerminate, Reason: "停止"}
			},
			want: "未报告进程已结束",
		},
		{
			name: "record finished but node process identity changed",
			build: func(t *testing.T, f *testFixture, runID string) (*fakeNode, *fakeStop, StopRunIn) {
				node := newFakeNode(f.identity)
				node.setRecords(liveRecordOf(t, f, runID, true))
				stop := &fakeStop{result: runtime.StopResult{
					Stopped: true,
					Record:  runtime.TerminalRecord{Address: fixtureTermAddr, State: runtime.TerminalFinished},
				}}
				stop.beforeReturn = func() {
					node.setRecords(finishedRecordOf(t, f, runID))
					// core 进程换过了：结束记录不再是这次启动的现场。
					changed := f.identity
					changed.CorePid = f.identity.CorePid + 1
					node.mu.Lock()
					node.identity = changed
					node.mu.Unlock()
				}
				return node, stop, StopRunIn{ActorID: f.actorID, RunID: runID, Action: StopActionTerminate, Reason: "停止"}
			},
			want: "核对未通过",
		},
		{
			name: "interrupt is an input action, not a stop fact",
			build: func(t *testing.T, f *testFixture, runID string) (*fakeNode, *fakeStop, StopRunIn) {
				node := newFakeNode(f.identity)
				node.setRecords(liveRecordOf(t, f, runID, true))
				stop := &fakeStop{}
				return node, stop, StopRunIn{ActorID: f.actorID, RunID: runID, Action: StopActionInterrupt, Reason: "先中断当前 turn"}
			},
			want: "中断请求已发出",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newTestFixture(t)
			runID, _ := f.seedRun(runSpec{Attempt: true})
			node, stop, in := tc.build(t, f, runID)
			svc := f.service(node, cleanResidual(), Options{Stop: stop})

			out, err := svc.StopRun(ctx, in)
			if err != nil {
				t.Fatalf("StopRun: %v", err)
			}
			if out.Stopped || out.Released || !out.Active {
				t.Fatalf("没有可信事实时不能释放执行: %+v", out)
			}
			if out.State != sqlite.StopStatePending {
				t.Fatalf("停止意图状态 = %q，期望 pending", out.State)
			}
			if out.Detail == "" {
				t.Fatal("应给出可读的未确认原因")
			}
			run := f.readRun(runID)
			if !run.Active || run.ReleaseProofID != nil {
				t.Fatalf("执行被错误释放: active=%v proof=%v", run.Active, run.ReleaseProofID)
			}
			if _, err := f.store.LatestReconciliation(ctx, f.store.Read(), runID); !errors.Is(err, sqlite.ErrNotFound) {
				t.Fatalf("不可信的结果不能写 reconciliation 记录: err=%v", err)
			}
			stops, err := f.store.ListStopIntentsForRun(ctx, f.store.Read(), runID)
			if err != nil || len(stops) != 1 {
				t.Fatalf("stop intents = %d（err=%v），期望 1", len(stops), err)
			}
			if stops[0].State != sqlite.StopStatePending {
				t.Fatalf("停止意图状态 = %q，期望 pending", stops[0].State)
			}
			slots, err := f.store.CountBotSlots(ctx, f.store.Read(), f.botID)
			if err != nil || slots != 1 {
				t.Fatalf("Bot 名额 = %d（err=%v），期望仍占 1", slots, err)
			}
			if tc.name == "interrupt is an input action, not a stop fact" && stop.interruptCalls != 1 {
				t.Fatalf("Interrupt 调用次数 = %d，期望 1", stop.interruptCalls)
			}
		})
	}
}

// TestStopRunWithoutWiredRuntimeKeepsPending：没有接线的运行时端口（或没有绑定回执）
// 时，停止意图照常落库（它撤销排队中的首条指令），但执行不会被伪造停止。
func TestStopRunWithoutWiredRuntimeKeepsPending(t *testing.T) {
	ctx := context.Background()

	t.Run("no stop port", func(t *testing.T) {
		f := newTestFixture(t)
		runID, _ := f.seedRun(runSpec{Attempt: true})
		node := newFakeNode(f.identity)
		node.setRecords(liveRecordOf(t, f, runID, true))
		svc := f.service(node, cleanResidual(), Options{})
		out, err := svc.StopRun(ctx, StopRunIn{
			ActorID: f.actorID, RunID: runID, Action: StopActionTerminate, Reason: "停止",
		})
		if err != nil {
			t.Fatalf("StopRun: %v", err)
		}
		if out.Stopped || out.Released || !out.Active || out.State != sqlite.StopStatePending {
			t.Fatalf("没有运行时端口时只能保持 pending: %+v", out)
		}
		if !f.readRun(runID).Active {
			t.Fatal("执行被错误释放")
		}
	})

	t.Run("no bound receipt", func(t *testing.T) {
		f := newTestFixture(t)
		runID, _ := f.seedRun(runSpec{Phase: sqlite.RunPhasePrepared, PreSend: true})
		stop := &fakeStop{result: runtime.StopResult{Stopped: true}}
		svc := f.service(newFakeNode(f.identity), cleanResidual(), Options{Stop: stop})
		out, err := svc.StopRun(ctx, StopRunIn{
			ActorID: f.actorID, RunID: runID, Action: StopActionTerminate, Reason: "停止",
		})
		if err != nil {
			t.Fatalf("StopRun: %v", err)
		}
		if out.Stopped || out.Released || !out.Active || out.State != sqlite.StopStatePending {
			t.Fatalf("没有绑定回执时只能保持 pending: %+v", out)
		}
		if stop.callCount() != 0 {
			t.Fatalf("没有目标却调用了节点停止: %d", stop.callCount())
		}
		// 停止意图已经落库：它让发送 claim 的事务拒绝再来一次发送。
		stops, _ := f.store.ListStopIntentsForRun(ctx, f.store.Read(), runID)
		if len(stops) != 1 {
			t.Fatalf("停止意图未落库: %d", len(stops))
		}
	})
}

// TestStopRunRefusesIsolatedAndRepeatedCallsAreIdempotent：隔离的执行一律拒绝；
// 已结束的执行幂等返回；重复的停止调用复用同一条停止意图，确认之后不再调用节点。
func TestStopRunRefusesIsolatedAndRepeatedCallsAreIdempotent(t *testing.T) {
	ctx := context.Background()

	t.Run("isolated run is refused", func(t *testing.T) {
		f := newTestFixture(t)
		runID, _ := f.seedRun(runSpec{Attempt: true})
		f.isolateRun(runID)
		node, stop := stopping(t, f, runID)
		svc := f.service(node, cleanResidual(), Options{Stop: stop})
		_, err := svc.StopRun(ctx, StopRunIn{
			ActorID: f.actorID, RunID: runID, Action: StopActionTerminate, Reason: "停止",
		})
		if !IsRefusal(err, RefuseRunIsolated) {
			t.Fatalf("隔离执行的停止应被拒绝为 RUN_ISOLATED: err=%v", err)
		}
		if stop.callCount() != 0 {
			t.Fatalf("隔离执行不应调用节点停止: %d", stop.callCount())
		}
		if !f.readRun(runID).Active {
			t.Fatal("隔离执行被释放了")
		}
	})

	t.Run("already ended run is returned as ended", func(t *testing.T) {
		f := newTestFixture(t)
		runID, _ := f.seedRun(runSpec{Attempt: true})
		f.releaseRun(runID)
		stop := &fakeStop{result: runtime.StopResult{Stopped: true}}
		svc := f.service(newFakeNode(f.identity), cleanResidual(), Options{Stop: stop})
		out, err := svc.StopRun(ctx, StopRunIn{
			ActorID: f.actorID, RunID: runID, Action: StopActionTerminate, Reason: "停止",
		})
		if err != nil {
			t.Fatalf("StopRun: %v", err)
		}
		if out.Active || !out.AlreadyEnded || !out.Stopped || out.Released {
			t.Fatalf("已结束的执行应幂等返回: %+v", out)
		}
		if out.Conclusion != sqlite.ReconcileConclusionEnded {
			t.Fatalf("结论 = %q，期望 ended", out.Conclusion)
		}
		if stop.callCount() != 0 {
			t.Fatalf("已结束的执行不应调用节点停止: %d", stop.callCount())
		}
	})

	t.Run("repeated stop reuses the pending intent and confirms once", func(t *testing.T) {
		f := newTestFixture(t)
		runID, _ := f.seedRun(runSpec{Attempt: true})
		node, stop := stopping(t, f, runID)
		// 第一次：节点不可达，保持 pending。
		stop.err = errors.New("node unreachable")
		svc := f.service(node, cleanResidual(), Options{Stop: stop})

		first, err := svc.StopRun(ctx, StopRunIn{
			ActorID: f.actorID, RunID: runID, Action: StopActionTerminate, Reason: "停止",
		})
		if err != nil {
			t.Fatalf("first StopRun: %v", err)
		}
		if first.State != sqlite.StopStatePending {
			t.Fatalf("第一次状态 = %q，期望 pending", first.State)
		}

		// 第二次：节点可达并确认结束；复用同一条停止意图，不产生第二条。
		stop.mu.Lock()
		stop.err = nil
		stop.mu.Unlock()
		second, err := svc.StopRun(ctx, StopRunIn{
			ActorID: f.actorID, RunID: runID, Action: StopActionTerminate, Reason: "再试一次停止",
		})
		if err != nil {
			t.Fatalf("second StopRun: %v", err)
		}
		if !second.Stopped || !second.Released {
			t.Fatalf("第二次应确认并释放: %+v", second)
		}
		if second.StopIntentID != first.StopIntentID {
			t.Fatalf("重复停止产生了新的停止意图: %s -> %s", first.StopIntentID, second.StopIntentID)
		}
		stops, _ := f.store.ListStopIntentsForRun(ctx, f.store.Read(), runID)
		if len(stops) != 1 {
			t.Fatalf("停止意图条数 = %d，期望 1", len(stops))
		}
		if stop.callCount() != 2 {
			t.Fatalf("StopAndInspect 调用次数 = %d，期望 2", stop.callCount())
		}

		// 第三次：已确认并释放，幂等返回，不再调用节点。
		third, err := svc.StopRun(ctx, StopRunIn{
			ActorID: f.actorID, RunID: runID, Action: StopActionTerminate, Reason: "重复点击",
		})
		if err != nil {
			t.Fatalf("third StopRun: %v", err)
		}
		if third.Active || !third.AlreadyEnded || third.State != sqlite.StopStateConfirmed {
			t.Fatalf("第三次应幂等返回已确认: %+v", third)
		}
		if stop.callCount() != 2 {
			t.Fatalf("确认之后又调用了节点: %d", stop.callCount())
		}
	})

	t.Run("validation refusals", func(t *testing.T) {
		f := newTestFixture(t)
		runID, _ := f.seedRun(runSpec{Attempt: true})
		svc := f.service(newFakeNode(f.identity), cleanResidual(), Options{Stop: &fakeStop{}})

		if _, err := svc.StopRun(ctx, StopRunIn{
			ActorID: f.actorID, RunID: runID, Action: "kill", Reason: "停止",
		}); !IsRefusal(err, RefuseInvalidAction) {
			t.Fatalf("未知动作应被拒绝为 INVALID_ACTION: %v", err)
		}
		if _, err := svc.StopRun(ctx, StopRunIn{
			ActorID: f.actorID, RunID: runID, Action: StopActionTerminate, Reason: "  ",
		}); !IsRefusal(err, RefuseConfirmation) {
			t.Fatalf("缺少原因应被拒绝为 CONFIRMATION_REQUIRED: %v", err)
		}
		wrong := int64(99)
		if _, err := svc.StopRun(ctx, StopRunIn{
			ActorID: f.actorID, RunID: runID, Action: StopActionTerminate, Reason: "停止",
			ExpectRevision: &wrong,
		}); !IsRefusal(err, RefuseRevisionMismatch) {
			t.Fatalf("修订不符应被拒绝为 REVISION_MISMATCH: %v", err)
		}
	})
}
