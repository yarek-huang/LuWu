package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// TestReconcileActiveOnceRecordsKeepUnknownAndKeepsRunActive：启动自动核对只记录
// 观测到的事实；节点不可达时结论是 keep_unknown，执行保持 active=1，不释放。
func TestReconcileActiveOnceRecordsKeepUnknownAndKeepsRunActive(t *testing.T) {
	ctx := context.Background()
	f := newTestFixture(t)
	runID, _ := f.seedRun(runSpec{Attempt: true})
	node := newFakeNode(f.identity)
	node.setListErr(errors.New("ssh: node unreachable"))
	svc := f.service(node, cleanResidual(), Options{})

	results, err := svc.ReconcileActiveOnce(ctx)
	if err != nil {
		t.Fatalf("ReconcileActiveOnce: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("核对结果条数 = %d，期望 1", len(results))
	}
	res := results[0]
	if res.RunID != runID || res.Action != "keep_unknown" || res.Conclusion != sqlite.ReconcileConclusionUnknown {
		t.Fatalf("核对结论 = %+v，期望 keep_unknown/unknown", res)
	}
	if res.Released || !res.Active {
		t.Fatalf("unknown 不能释放执行: %+v", res)
	}
	if run := f.readRun(runID); !run.Active || run.ReleaseProofID != nil {
		t.Fatalf("unknown 之后执行被释放: active=%v proof=%v", run.Active, run.ReleaseProofID)
	}
	rec, err := f.store.LatestReconciliation(ctx, f.store.Read(), runID)
	if err != nil {
		t.Fatalf("启动核对应产出核对记录: %v", err)
	}
	if rec.Action != "keep_unknown" || rec.Conclusion == nil || *rec.Conclusion != sqlite.ReconcileConclusionUnknown {
		t.Fatalf("核对记录 = action=%s conclusion=%v", rec.Action, rec.Conclusion)
	}
	if rec.RecordedBy != nil {
		t.Fatalf("自动核对没有操作人，recorded_by 应为空: %q", *rec.RecordedBy)
	}
}

// TestReconcileActiveOnceReleasesOnlyProvenRunsAndSkipsIsolated：可信的结束/未启动
// 证明才释放；隔离的执行整轮跳过，仍占着分工且没有核对记录。
func TestReconcileActiveOnceReleasesOnlyProvenRunsAndSkipsIsolated(t *testing.T) {
	ctx := context.Background()
	f := newTestFixture(t)
	endedRun, _ := f.seedRun(runSpec{Attempt: true})
	isoRun, _ := f.seedRun(runSpec{Attempt: true})
	f.isolateRun(isoRun)
	neverSent, _ := f.seedRun(runSpec{Phase: sqlite.RunPhasePrepared, PreSend: true})

	node := newFakeNode(f.identity)
	node.setRecords(finishedRecordOf(t, f, endedRun))
	svc := f.service(node, cleanResidual(), Options{})

	results, err := svc.ReconcileActiveOnce(ctx)
	if err != nil {
		t.Fatalf("ReconcileActiveOnce: %v", err)
	}
	byRun := map[string]ReconcileResult{}
	for _, r := range results {
		byRun[r.RunID] = r
	}
	if len(byRun) != 2 {
		t.Fatalf("核对结果 = %d 条（%v），期望 2 条（不含隔离执行）", len(byRun), results)
	}

	ended, ok := byRun[endedRun]
	if !ok || ended.Action != "proven_ended" || ended.Conclusion != sqlite.ReconcileConclusionEnded || !ended.Released {
		t.Fatalf("已结束的执行 = %+v", ended)
	}
	run := f.readRun(endedRun)
	if run.Active || run.Phase != sqlite.RunPhaseEnded || run.ReleaseProofID == nil {
		t.Fatalf("proven_ended 之后执行未释放: active=%v phase=%s proof=%v", run.Active, run.Phase, run.ReleaseProofID)
	}
	rec, err := f.store.LatestReconciliation(ctx, f.store.Read(), endedRun)
	if err != nil || rec.Action != "proven_ended" {
		t.Fatalf("proven_ended 记录缺失: rec=%+v err=%v", rec, err)
	}
	if rec.RecordedBy != nil {
		t.Fatalf("自动核对的 recorded_by 应为空: %q", *rec.RecordedBy)
	}

	notStarted, ok := byRun[neverSent]
	if !ok || notStarted.Action != "proven_not_started" ||
		notStarted.Conclusion != sqlite.ReconcileConclusionNotStarted || !notStarted.Released {
		t.Fatalf("未越过发送 claim 的执行 = %+v", notStarted)
	}
	if run := f.readRun(neverSent); run.Active {
		t.Fatal("proven_not_started 之后执行仍未释放")
	}

	iso := f.readRun(isoRun)
	if !iso.Active || !iso.Isolated {
		t.Fatalf("隔离的执行必须保持占用: active=%v isolated=%v", iso.Active, iso.Isolated)
	}
	if _, err := f.store.LatestReconciliation(ctx, f.store.Read(), isoRun); !errors.Is(err, sqlite.ErrNotFound) {
		t.Fatalf("隔离的执行不应被自动核对写入记录: err=%v", err)
	}
}

// TestResumeFirstInstructionRetriesRebuildsWaitingRuns：重启后按库里的状态重建
// 首条指令就绪重试：只调度“活跃、已 acknowledged、没有 claim、没有停止意图”的执行。
func TestResumeFirstInstructionRetriesRebuildsWaitingRuns(t *testing.T) {
	ctx := context.Background()
	f := newTestFixture(t)
	waiting, _ := f.seedRun(runSpec{Attempt: true})
	claimed, _ := f.seedRun(runSpec{Attempt: true, DeliveryState: sqlite.InstructionStateUnknown})
	stopped, _ := f.seedRun(runSpec{Attempt: true})
	notAcknowledged, _ := f.seedRun(runSpec{Phase: sqlite.RunPhasePrepared, PreSend: true})
	mustWriteTx(t, f.store, func(ctx context.Context, tx *sql.Tx) error {
		return f.store.InsertStopIntent(ctx, tx, sqlite.StopIntent{
			ID: "stop-" + stopped, RunID: stopped, Action: sqlite.StopInterrupt, Reason: "取消任务",
			State: sqlite.StopStateRequested, RequestedBy: f.actorID, RequestedAt: f.clock.Now().UnixMilli(),
		})
	})

	node := newFakeNode(f.identity)
	node.setRecords(liveRecordOf(t, f, waiting, false))
	node.instructionReceipt = runtime.InstructionReceipt{Sent: true}
	svc := f.service(node, nil, Options{InstructionRetry: fastRetry()})

	scheduled, err := svc.ResumeFirstInstructionRetries(ctx)
	if err != nil {
		t.Fatalf("ResumeFirstInstructionRetries: %v", err)
	}
	if scheduled != 1 {
		t.Fatalf("调度的执行数 = %d，期望 1（只有 %s）", scheduled, waiting)
	}
	if f.retryCount(svc) != 1 {
		t.Fatalf("重试 goroutine = %d，期望 1", f.retryCount(svc))
	}

	// 会话报出 idle 之后只给等待中的那一条写下 claim。
	node.setRecords(liveRecordOf(t, f, waiting, true))
	waitFor(t, 2*time.Second, "等待中的执行写下 claim", func() bool {
		_, err := f.store.InstructionDeliveryForRun(ctx, f.store.Read(), waiting)
		return err == nil
	})
	waitFor(t, 2*time.Second, "重试 goroutine 退出", func() bool {
		return f.retryCount(svc) == 0
	})
	if node.deliverCount() != 1 {
		t.Fatalf("投递次数 = %d，期望 1", node.deliverCount())
	}
	if _, err := f.store.InstructionDeliveryForRun(ctx, f.store.Read(), claimed); err != nil {
		t.Fatalf("已有 claim 的执行记录被改动: %v", err)
	}
	if _, err := f.store.InstructionDeliveryForRun(ctx, f.store.Read(), stopped); !errors.Is(err, sqlite.ErrNotFound) {
		t.Fatalf("有停止意图的执行不应被投递: %v", err)
	}
	if _, err := f.store.InstructionDeliveryForRun(ctx, f.store.Read(), notAcknowledged); !errors.Is(err, sqlite.ErrNotFound) {
		t.Fatalf("未 acknowledged 的执行不应被投递: %v", err)
	}
}
