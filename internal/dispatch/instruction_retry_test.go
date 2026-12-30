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

// receiptOf 取回一次执行写下的启动回执要素（地址、创建时间、pid），
// 用来构造与它匹配的终端记录。
func receiptOf(t *testing.T, f *testFixture, runID string) (addr string, created int64, pid int) {
	t.Helper()
	attempt, err := f.store.LaunchAttemptForRun(context.Background(), f.store.Read(), runID)
	if err != nil {
		t.Fatalf("read launch attempt: %v", err)
	}
	if attempt.ReceiptAddress == "" || attempt.ReceiptCreated == nil || attempt.ReceiptPid == nil {
		t.Fatalf("launch attempt has no complete receipt: %+v", attempt)
	}
	return attempt.ReceiptAddress, *attempt.ReceiptCreated, int(*attempt.ReceiptPid)
}

// liveRecordOf builds the live terminal record bound to the run's receipt.
func liveRecordOf(t *testing.T, f *testFixture, runID string, idle bool) runtime.TerminalRecord {
	t.Helper()
	_, created, pid := receiptOf(t, f, runID)
	rec := termRecord(runID, created, pid, runtime.TerminalLive, idle)
	rec.Address = runtime.TerminalAddress(fixtureTermAddr)
	return rec
}

func (f *testFixture) retryCount(svc *Service) int {
	svc.retryMu.Lock()
	defer svc.retryMu.Unlock()
	return len(svc.retries)
}

func fastRetry() InstructionRetryPolicy {
	return InstructionRetryPolicy{
		FirstDelay: 5 * time.Millisecond,
		MaxDelay:   10 * time.Millisecond,
		MaxTotal:   2 * time.Second,
	}
}

// TestFirstInstructionRetryClaimsOnceWhenTheSessionBecomesReady：第一次观测到
// 会话没就绪（not_ready）时不写 claim、不发任何字节；后台按退避反复观测，会话报出
// idle 之后写下唯一 claim、只投递一次，之后不再重试也不再发送。
func TestFirstInstructionRetryClaimsOnceWhenTheSessionBecomesReady(t *testing.T) {
	ctx := context.Background()
	f := newTestFixture(t)
	runID, _ := f.seedRun(runSpec{Attempt: true})
	node := newFakeNode(f.identity)
	// 刚拉起的会话没有任何状态上报：静默不是就绪。
	node.setRecords(liveRecordOf(t, f, runID, false))
	node.instructionReceipt = runtime.InstructionReceipt{Sent: true}
	svc := f.service(node, nil, Options{InstructionRetry: fastRetry()})

	out, err := svc.DeliverFirstInstruction(ctx, runID)
	if err != nil {
		t.Fatalf("first delivery attempt: %v", err)
	}
	if out.Claimed || out.Sent {
		t.Fatalf("not_ready 时必须零字节零 claim: %+v", out)
	}
	if out.Verdict != string(runtime.ReadinessNotReady) || !out.NeedsRetry() {
		t.Fatalf("第一次观测应得到 not_ready 且值得重试: %+v", out)
	}
	if _, err := f.store.InstructionDeliveryForRun(ctx, f.store.Read(), runID); !errors.Is(err, sqlite.ErrNotFound) {
		t.Fatalf("not_ready 时不能写下投递 claim: err=%v", err)
	}

	// 后台重试：同一执行只排一个 goroutine。
	if !svc.scheduleFirstInstructionRetry(runID) {
		t.Fatal("第一次调度应启动后台重试")
	}
	if svc.scheduleFirstInstructionRetry(runID) {
		t.Fatal("同一执行的第二次调度不应再起一个 goroutine")
	}

	// 会话仍未就绪：重试只留就绪核对记录，不写 claim、不发字节。
	waitFor(t, time.Second, "至少一次后台观测", func() bool {
		check, err := f.store.LatestInstructionCheck(ctx, f.store.Read(), runID)
		return err == nil && check.Verdict == sqlite.InstructionVerdictNotReady
	})
	if node.deliverCount() != 0 {
		t.Fatalf("未就绪时投递了 %d 次", node.deliverCount())
	}
	if _, err := f.store.InstructionDeliveryForRun(ctx, f.store.Read(), runID); !errors.Is(err, sqlite.ErrNotFound) {
		t.Fatalf("未就绪时写下了投递 claim: %v", err)
	}

	// 会话报出 idle：后台重试写下唯一 claim 并投递一次，然后退出。
	node.setRecords(liveRecordOf(t, f, runID, true))
	waitFor(t, 2*time.Second, "投递 claim 写下", func() bool {
		_, err := f.store.InstructionDeliveryForRun(ctx, f.store.Read(), runID)
		return err == nil
	})
	waitFor(t, 2*time.Second, "后台重试 goroutine 退出", func() bool {
		return f.retryCount(svc) == 0
	})

	delivery, err := f.store.InstructionDeliveryForRun(ctx, f.store.Read(), runID)
	if err != nil {
		t.Fatalf("read delivery claim: %v", err)
	}
	if delivery.State != sqlite.InstructionStateAcknowledged {
		t.Fatalf("投递状态 = %q，期望 acknowledged", delivery.State)
	}
	if node.deliverCount() != 1 {
		t.Fatalf("投递调用次数 = %d，期望恰好 1", node.deliverCount())
	}

	// 再等几轮退避时长：claim 已写下，不应再有观测或投递。
	time.Sleep(40 * time.Millisecond)
	if node.deliverCount() != 1 {
		t.Fatalf("claim 写下之后又投递了: count=%d", node.deliverCount())
	}
	again, err := svc.DeliverFirstInstruction(ctx, runID)
	if err != nil {
		t.Fatalf("deliver after claim: %v", err)
	}
	if !again.AlreadyClaimed || again.Claimed {
		t.Fatalf("已有 claim 时只能报告 already_claimed: %+v", again)
	}
	if node.deliverCount() != 1 {
		t.Fatalf("重复调用之后投递次数 = %d，期望 1", node.deliverCount())
	}
}

// TestFirstInstructionRetryDoesNotRunAfterTheClaimExists：已经有投递 claim 的执行
// 不会被重建重试，哪怕会话恰好报出 idle，也不会再投递一次。
func TestFirstInstructionRetryDoesNotRunAfterTheClaimExists(t *testing.T) {
	ctx := context.Background()
	f := newTestFixture(t)
	runID, _ := f.seedRun(runSpec{Attempt: true, DeliveryState: sqlite.InstructionStateAcknowledged})
	node := newFakeNode(f.identity)
	node.setRecords(liveRecordOf(t, f, runID, true))
	node.instructionReceipt = runtime.InstructionReceipt{Sent: true}
	svc := f.service(node, nil, Options{InstructionRetry: fastRetry()})

	// session 已 acknowledged、无 claim 的扫描不包含这一条。
	runs, err := f.store.RunsAwaitingFirstInstruction(ctx, f.store.Read())
	if err != nil {
		t.Fatalf("list awaiting: %v", err)
	}
	for _, r := range runs {
		if r.ID == runID {
			t.Fatalf("已写下 claim 的执行不应出现在待投递列表: %s", runID)
		}
	}
	scheduled, err := svc.ResumeFirstInstructionRetries(ctx)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if scheduled != 0 {
		t.Fatalf("resume 调度了 %d 条，期望 0", scheduled)
	}
	if node.deliverCount() != 0 {
		t.Fatalf("重复投递了 %d 次", node.deliverCount())
	}
}

// TestFirstInstructionRetryStopsOnClose：Close 立即取消并等待后台 goroutine 退出；
// 关闭之后再就绪也不会投递，也不会再有 goroutine 或 claim 留下。
func TestFirstInstructionRetryStopsOnClose(t *testing.T) {
	ctx := context.Background()
	f := newTestFixture(t)
	runID, _ := f.seedRun(runSpec{Attempt: true})
	node := newFakeNode(f.identity)
	node.setRecords(liveRecordOf(t, f, runID, false))
	// 退避拉长：关闭前不会自然重试，于是“关闭后不再尝试”是被取消证明的。
	svc := f.service(node, nil, Options{InstructionRetry: InstructionRetryPolicy{
		FirstDelay: 500 * time.Millisecond, MaxDelay: time.Second, MaxTotal: time.Hour,
	}})
	if !svc.scheduleFirstInstructionRetry(runID) {
		t.Fatal("调度失败")
	}
	if f.retryCount(svc) != 1 {
		t.Fatalf("retry goroutines = %d，期望 1", f.retryCount(svc))
	}

	closed := make(chan error, 1)
	go func() {
		cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		closed <- svc.Close(cctx)
	}()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close 没有等待后台 goroutine 退出")
	}
	if !svc.Closed() {
		t.Fatal("Close 之后 Closed() 应为真")
	}
	if f.retryCount(svc) != 0 {
		t.Fatalf("Close 之后仍有 %d 个重试 goroutine", f.retryCount(svc))
	}
	if svc.scheduleFirstInstructionRetry(runID) {
		t.Fatal("关闭的服务不应再调度重试")
	}

	// 关闭之后再就绪：没有 claim、没有投递。
	node.setRecords(liveRecordOf(t, f, runID, true))
	time.Sleep(40 * time.Millisecond)
	if node.deliverCount() != 0 {
		t.Fatalf("Close 之后仍投递了 %d 次", node.deliverCount())
	}
	if _, err := f.store.InstructionDeliveryForRun(ctx, f.store.Read(), runID); !errors.Is(err, sqlite.ErrNotFound) {
		t.Fatalf("Close 之后写下了 claim: %v", err)
	}
}

// TestFirstInstructionRetryStopsWhenTheRunIsStopped：有停止意图的执行不再等待
// 首条指令——一次拒绝就停，不会留下一个空转的 goroutine。
func TestFirstInstructionRetryStopsWhenTheRunIsStopped(t *testing.T) {
	ctx := context.Background()
	f := newTestFixture(t)
	runID, _ := f.seedRun(runSpec{Attempt: true})
	node := newFakeNode(f.identity)
	node.setRecords(liveRecordOf(t, f, runID, true))
	node.instructionReceipt = runtime.InstructionReceipt{Sent: true}
	svc := f.service(node, nil, Options{InstructionRetry: fastRetry()})

	// 停止意图先落库（取消任务时就是这样写的）。
	mustWriteTx(t, f.store, func(ctx context.Context, tx *sql.Tx) error {
		return f.store.InsertStopIntent(ctx, tx, sqlite.StopIntent{
			ID: "stop-1", RunID: runID, Action: sqlite.StopInterrupt, Reason: "取消任务",
			State: sqlite.StopStateRequested, RequestedBy: f.actorID,
			RequestedAt: f.clock.Now().UnixMilli(),
		})
	})

	if !svc.scheduleFirstInstructionRetry(runID) {
		t.Fatal("调度失败")
	}
	waitFor(t, 2*time.Second, "重试因停止意图退出", func() bool {
		return f.retryCount(svc) == 0
	})
	if node.deliverCount() != 0 {
		t.Fatalf("有停止意图时仍投递了 %d 次", node.deliverCount())
	}
	if _, err := f.store.InstructionDeliveryForRun(ctx, f.store.Read(), runID); !errors.Is(err, sqlite.ErrNotFound) {
		t.Fatalf("有停止意图时写下了 claim: %v", err)
	}
	check, err := f.store.LatestInstructionCheck(ctx, f.store.Read(), runID)
	if err != nil {
		t.Fatalf("read instruction check: %v", err)
	}
	if check.RefusedBy != InstructionRefuseStopIntent {
		t.Fatalf("拒绝原因 = %q，期望 %q", check.RefusedBy, InstructionRefuseStopIntent)
	}
}

// TestDriveSchedulesReadinessRetryAfterAcknowledgement：启动拿到确定回执之后，
// Drive 只按就绪观测投递一次；没就绪就把重试交给后台，会话报出 idle 之后恰好
// 投递一次。这是“真实 CLI 刚拉起还没 idle”的主航道。
func TestDriveSchedulesReadinessRetryAfterAcknowledgement(t *testing.T) {
	ctx := context.Background()
	f := newTestFixture(t)
	runID, _ := f.seedRun(runSpec{Phase: sqlite.RunPhasePrepared, PreSend: true})

	createdMs := f.clock.Now().UnixMilli()
	pid := fixtureTermPid
	node := newFakeNode(f.identity)
	node.startReceipt = runtime.StartReceipt{
		Address: fixtureTermAddr,
		Record: runtime.TerminalRecord{
			Address: fixtureTermAddr, CreatedMs: createdMs, Pid: &pid, State: runtime.TerminalLive,
		},
	}
	node.setRecords(runtime.TerminalRecord{
		Address: fixtureTermAddr, Labels: map[string]string{"luwu.run": runID},
		State: runtime.TerminalLive, CreatedMs: createdMs, Pid: &pid,
	})
	node.instructionReceipt = runtime.InstructionReceipt{Sent: true}
	svc := f.service(node, nil, Options{InstructionRetry: fastRetry()})

	out, err := svc.Drive(ctx, runID)
	if err != nil {
		t.Fatalf("drive: %v", err)
	}
	if !out.Sent || out.Phase != sqlite.RunPhaseAcknowledged {
		t.Fatalf("Drive 结果 = %+v，期望已发送并 acknowledged", out)
	}
	if node.startCalls != 1 {
		t.Fatalf("启动发送次数 = %d，期望 1", node.startCalls)
	}
	if node.deliverCount() != 0 {
		t.Fatalf("会话未就绪时投递了 %d 次", node.deliverCount())
	}
	if run := f.readRun(runID); run.Phase != sqlite.RunPhaseAcknowledged || !run.Active {
		t.Fatalf("Drive 之后执行状态 = phase=%s active=%v", run.Phase, run.Active)
	}

	// 真实 CLI 报出 idle：后台重试写下唯一 claim 并投递一次。
	ready := runtime.TerminalRecord{
		Address: fixtureTermAddr, Labels: map[string]string{"luwu.run": runID},
		State: runtime.TerminalLive, CreatedMs: createdMs, Pid: &pid,
		Reported: true, Status: &runtime.StatusReport{State: "idle"},
	}
	node.setRecords(ready)
	waitFor(t, 2*time.Second, "投递 claim 写下", func() bool {
		_, err := f.store.InstructionDeliveryForRun(ctx, f.store.Read(), runID)
		return err == nil
	})
	waitFor(t, 2*time.Second, "重试 goroutine 退出", func() bool {
		return f.retryCount(svc) == 0
	})
	if node.deliverCount() != 1 {
		t.Fatalf("投递次数 = %d，期望 1", node.deliverCount())
	}
	if node.startCalls != 1 {
		t.Fatalf("首条指令投递之后启动发送又发生了: %d", node.startCalls)
	}
	delivery, err := f.store.InstructionDeliveryForRun(ctx, f.store.Read(), runID)
	if err != nil {
		t.Fatalf("read claim: %v", err)
	}
	if delivery.TargetAddress != fixtureTermAddr {
		t.Fatalf("投递目标 = %q，期望 %q", delivery.TargetAddress, fixtureTermAddr)
	}
}
