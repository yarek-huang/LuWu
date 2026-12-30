package dispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/yarek-huang/LuWu/internal/gitops"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// TestInspectWorktreeWritesHeadsAndCheckedAtBack：检查读节点侧残留状态，把最新
// head_oid、算法与 checked_at 写回 worktrees 行，并原样返回观测到的事实。
func TestInspectWorktreeWritesHeadsAndCheckedAtBack(t *testing.T) {
	ctx := context.Background()
	f := newTestFixture(t)
	runID, wtPath := f.seedRun(runSpec{Attempt: true})
	head := strings.Repeat("c", 40)
	ws := &fakeWorkspaces{status: gitops.WorktreeStatus{
		Path: wtPath, Branch: "task/t1/a1/" + runID, HeadOID: head,
		HeadSubject: "第二个提交的标题", Dirty: false, Checked: true,
		ObservedAt: f.clock.Now(),
	}}
	svc := f.service(newFakeNode(f.identity), ws, Options{})

	inspection, err := svc.InspectWorktree(ctx, runID)
	if err != nil {
		t.Fatalf("InspectWorktree: %v", err)
	}
	if !inspection.Checked || inspection.Dirty {
		t.Fatalf("inspection = %+v，期望已核对且干净", inspection)
	}
	if inspection.HeadOID != head || inspection.HeadAlgorithm != "sha1" {
		t.Fatalf("HEAD = %s (%s)，期望 %s (sha1)", inspection.HeadOID, inspection.HeadAlgorithm, head)
	}
	if inspection.HeadSubject != "第二个提交的标题" {
		t.Fatalf("HeadSubject = %q", inspection.HeadSubject)
	}
	if inspection.Branch != "task/t1/a1/"+runID || inspection.CanonicalPath != wtPath {
		t.Fatalf("工作树标识 = branch=%q path=%q", inspection.Branch, inspection.CanonicalPath)
	}
	if inspection.CheckedAt != f.clock.Now().UnixMilli() {
		t.Fatalf("CheckedAt = %d，期望 %d", inspection.CheckedAt, f.clock.Now().UnixMilli())
	}
	if len(inspection.Entries) != 0 {
		t.Fatalf("干净工作树不应有脏条目: %v", inspection.Entries)
	}

	wt, err := f.store.WorktreeForRun(ctx, f.store.Read(), runID)
	if err != nil {
		t.Fatalf("read worktree: %v", err)
	}
	if wt.HeadOID == nil || *wt.HeadOID != head {
		t.Fatalf("写回的 head_oid = %v，期望 %s", wt.HeadOID, head)
	}
	if wt.HeadAlgorithm == nil || *wt.HeadAlgorithm != "sha1" {
		t.Fatalf("写回的 head_algorithm = %v，期望 sha1", wt.HeadAlgorithm)
	}
	if wt.HeadCheckedAt == nil || *wt.HeadCheckedAt != f.clock.Now().UnixMilli() {
		t.Fatalf("写回的 head_checked_at = %v", wt.HeadCheckedAt)
	}
	if wt.State != sqlite.WorktreePrepared {
		t.Fatalf("检查不应改工作树状态: %q", wt.State)
	}

	// 脏工作树的检查也如实返回条目。
	ws.setStatus(gitops.WorktreeStatus{
		Checked: true, Dirty: true, Entries: []string{"?? notes.txt", " M main.go"},
		HeadOID: head, ObservedAt: f.clock.Now(),
	})
	dirty, err := svc.InspectWorktree(ctx, runID)
	if err != nil {
		t.Fatalf("InspectWorktree dirty: %v", err)
	}
	if !dirty.Dirty || len(dirty.Entries) != 2 {
		t.Fatalf("脏条目 = %+v", dirty)
	}
}

// TestInspectWorktreeOnRecoveryCopyDoesNotWrite：恢复只读副本（安装处于
// ModeRecovery）上，检查只做只读观测，不写回 worktrees 的 head/checked_at。
func TestInspectWorktreeOnRecoveryCopyDoesNotWrite(t *testing.T) {
	ctx := context.Background()
	f := newTestFixture(t)
	runID, wtPath := f.seedRun(runSpec{Attempt: true})
	// 恢复副本：安装记录被新身份接管并锁为只读恢复模式。
	mustWriteTx(t, f.store, func(ctx context.Context, tx *sql.Tx) error {
		return f.store.TakeInstallation(ctx, tx, "install-recovery", f.clock.Now().UnixMilli())
	})
	head := strings.Repeat("d", 40)
	ws := &fakeWorkspaces{status: gitops.WorktreeStatus{
		Path: wtPath, Branch: "task/t1/a1/" + runID, HeadOID: head,
		HeadSubject: "只读副本上观测到的提交", Checked: true,
		ObservedAt: f.clock.Now(),
	}}
	svc := f.service(newFakeNode(f.identity), ws, Options{})

	inspection, err := svc.InspectWorktree(ctx, runID)
	if err != nil {
		t.Fatalf("InspectWorktree on recovery copy: %v", err)
	}
	if !inspection.Checked || inspection.HeadOID != head || inspection.HeadAlgorithm != "sha1" {
		t.Fatalf("只读观测结果 = %+v，期望带出观测到的 HEAD", inspection)
	}
	if inspection.CheckedAt != 0 {
		t.Fatalf("只读副本不应写回 checked_at，观测返回 %d", inspection.CheckedAt)
	}
	wt, err := f.store.WorktreeForRun(ctx, f.store.Read(), runID)
	if err != nil {
		t.Fatalf("read worktree: %v", err)
	}
	if wt.HeadOID != nil || wt.HeadCheckedAt != nil {
		t.Fatalf("只读副本上发生了写库：head_oid=%v head_checked_at=%v", wt.HeadOID, wt.HeadCheckedAt)
	}
}

// TestCleanupRunWorktreeRefusesDirtyAndActiveRuns：未结束的执行、脏工作树、
// 没有通过归属核对的现场，一律不清任何东西，现场保留、原因可读。
func TestCleanupRunWorktreeRefusesDirtyAndActiveRuns(t *testing.T) {
	ctx := context.Background()

	t.Run("active run is refused", func(t *testing.T) {
		f := newTestFixture(t)
		runID, _ := f.seedRun(runSpec{Attempt: true})
		ws := &fakeWorkspaces{status: gitops.WorktreeStatus{Checked: true}}
		svc := f.service(newFakeNode(f.identity), ws, Options{})
		_, err := svc.CleanupRunWorktree(ctx, WorktreeCleanupIn{
			ActorID: f.actorID, RunID: runID, Reason: "清理",
		})
		if !IsRefusal(err, RefuseRunStillActive) {
			t.Fatalf("未结束执行应被拒绝为 RUN_STILL_ACTIVE: err=%v", err)
		}
		if ws.calls() != 0 {
			t.Fatalf("未结束执行不应调用清理: %d", ws.calls())
		}
	})

	t.Run("dirty worktree is refused with its entries", func(t *testing.T) {
		f := newTestFixture(t)
		runID, _ := f.seedRun(runSpec{Attempt: true})
		f.releaseRun(runID)
		ws := &fakeWorkspaces{status: gitops.WorktreeStatus{
			Checked: true, Dirty: true, Entries: []string{"?? scratch.txt"},
		}}
		svc := f.service(newFakeNode(f.identity), ws, Options{})
		_, err := svc.CleanupRunWorktree(ctx, WorktreeCleanupIn{
			ActorID: f.actorID, RunID: runID, Reason: "清理",
		})
		if !IsRefusal(err, RefuseWorktreeDirty) {
			t.Fatalf("脏工作树应被拒绝为 WORKTREE_DIRTY: err=%v", err)
		}
		var refusal *Error
		if errors.As(err, &refusal) {
			entries, _ := refusal.Details["dirty_entries"].([]string)
			if len(entries) != 1 || entries[0] != "?? scratch.txt" {
				t.Fatalf("阻断原因未列出脏条目: %+v", refusal.Details)
			}
		}
		if ws.calls() != 0 {
			t.Fatalf("脏工作树不应调用清理: %d", ws.calls())
		}
		wt, err := f.store.WorktreeForRun(ctx, f.store.Read(), runID)
		if err != nil {
			t.Fatalf("read worktree: %v", err)
		}
		if wt.CleanedAt != nil {
			t.Fatalf("被阻断的清理不应置 cleaned_at: %v", *wt.CleanedAt)
		}
		if !strings.Contains(wt.CleanupDetail, "scratch.txt") {
			t.Fatalf("阻断原因未写回 cleanup_detail: %q", wt.CleanupDetail)
		}
	})

	t.Run("unchecked or unverified worktree is refused", func(t *testing.T) {
		f := newTestFixture(t)
		runID, _ := f.seedRun(runSpec{Attempt: true})
		f.releaseRun(runID)

		// 状态没读成：未读成永远不是干净。
		ws := &fakeWorkspaces{status: gitops.WorktreeStatus{Checked: false}}
		svc := f.service(newFakeNode(f.identity), ws, Options{})
		if _, err := svc.CleanupRunWorktree(ctx, WorktreeCleanupIn{
			ActorID: f.actorID, RunID: runID, Reason: "清理",
		}); !IsRefusal(err, RefuseWorktreeUnverified) {
			t.Fatalf("未读成状态应被拒绝为 WORKTREE_UNVERIFIED: %v", err)
		}
		if ws.calls() != 0 {
			t.Fatalf("未读成状态不应调用清理: %d", ws.calls())
		}

		// 归属核对失败：节点报 ErrVerificationFailed。
		ws = &fakeWorkspaces{residualErr: gitops.ErrVerificationFailed}
		svc = f.service(newFakeNode(f.identity), ws, Options{})
		if _, err := svc.CleanupRunWorktree(ctx, WorktreeCleanupIn{
			ActorID: f.actorID, RunID: runID, Reason: "清理",
		}); !IsRefusal(err, RefuseWorktreeUnverified) {
			t.Fatalf("归属核对失败应被拒绝为 WORKTREE_UNVERIFIED: %v", err)
		}
		if ws.calls() != 0 {
			t.Fatalf("归属核对失败不应调用清理: %d", ws.calls())
		}

		// 清理本身报 ErrWorktreeDirty：阻断并保留现场。
		ws = &fakeWorkspaces{
			status:     gitops.WorktreeStatus{Checked: true},
			cleanupErr: gitops.ErrWorktreeDirty,
		}
		svc = f.service(newFakeNode(f.identity), ws, Options{})
		if _, err := svc.CleanupRunWorktree(ctx, WorktreeCleanupIn{
			ActorID: f.actorID, RunID: runID, Reason: "清理",
		}); !IsRefusal(err, RefuseWorktreeDirty) {
			t.Fatalf("清理报脏应被拒绝为 WORKTREE_DIRTY: %v", err)
		}
		wt, _ := f.store.WorktreeForRun(ctx, f.store.Read(), runID)
		if wt.CleanedAt != nil {
			t.Fatal("被拒绝的清理不应置 cleaned_at")
		}

		// 清理报 ErrVerificationFailed：阻断，不置 cleaned_at。
		ws = &fakeWorkspaces{
			status:     gitops.WorktreeStatus{Checked: true},
			cleanupErr: gitops.ErrVerificationFailed,
		}
		svc = f.service(newFakeNode(f.identity), ws, Options{})
		if _, err := svc.CleanupRunWorktree(ctx, WorktreeCleanupIn{
			ActorID: f.actorID, RunID: runID, Reason: "清理",
		}); !IsRefusal(err, RefuseWorktreeUnverified) {
			t.Fatalf("清理报核对失败应被拒绝为 WORKTREE_UNVERIFIED: %v", err)
		}
		wt, _ = f.store.WorktreeForRun(ctx, f.store.Read(), runID)
		if wt.CleanedAt != nil {
			t.Fatal("被拒绝的清理不应置 cleaned_at")
		}
	})

	t.Run("cleanup needs a reason", func(t *testing.T) {
		f := newTestFixture(t)
		runID, _ := f.seedRun(runSpec{Attempt: true})
		f.releaseRun(runID)
		svc := f.service(newFakeNode(f.identity), &fakeWorkspaces{}, Options{})
		if _, err := svc.CleanupRunWorktree(ctx, WorktreeCleanupIn{
			ActorID: f.actorID, RunID: runID, Reason: " ",
		}); !IsRefusal(err, RefuseConfirmation) {
			t.Fatalf("缺少原因应被拒绝为 CONFIRMATION_REQUIRED: %v", err)
		}
	})
}

// TestCleanupRunWorktreeCleansEndedRunAndRecordsIt：干净且已结束的执行才调用
// Cleanup，成功后写 cleaned_at、清理结论与审计；第二次调用幂等返回记录。
func TestCleanupRunWorktreeCleansEndedRunAndRecordsIt(t *testing.T) {
	ctx := context.Background()
	f := newTestFixture(t)
	runID, wtPath := f.seedRun(runSpec{Attempt: true})
	f.releaseRun(runID)
	ws := &fakeWorkspaces{
		status:          gitops.WorktreeStatus{Checked: true, Dirty: false, HeadOID: strings.Repeat("e", 40)},
		cleanupResult:   gitops.CleanupResult{Removed: true, BranchDeleted: true, HeadOID: strings.Repeat("e", 40)},
		cleanupEvidence: []string{"main_head=" + strings.Repeat("b", 40)},
	}
	svc := f.service(newFakeNode(f.identity), ws, Options{})

	out, err := svc.CleanupRunWorktree(ctx, WorktreeCleanupIn{
		ActorID: f.actorID, RunID: runID, Reason: "尝试结束后清理现场", RequestID: "req-clean-1",
	})
	if err != nil {
		t.Fatalf("CleanupRunWorktree: %v", err)
	}
	if !out.Removed || out.AlreadyCleaned || out.RunActive {
		t.Fatalf("清理结果 = %+v", out)
	}
	if out.CanonicalPath != wtPath {
		t.Fatalf("清理路径 = %q，期望 %q", out.CanonicalPath, wtPath)
	}
	if ws.calls() != 1 {
		t.Fatalf("Cleanup 调用次数 = %d，期望 1", ws.calls())
	}
	if ws.lastCleanup.WorktreePath != wtPath || ws.lastCleanup.Branch == "" ||
		ws.lastCleanup.MainPath == "" || ws.lastCleanup.AllowedRoot == "" ||
		ws.lastCleanup.BaselineOID == "" || ws.lastCleanup.NodeOS == "" {
		t.Fatalf("清理请求不完整: %+v", ws.lastCleanup)
	}

	wt, err := f.store.WorktreeForRun(ctx, f.store.Read(), runID)
	if err != nil {
		t.Fatalf("read worktree: %v", err)
	}
	if wt.CleanedAt == nil || *wt.CleanedAt != out.CleanedAt {
		t.Fatalf("cleaned_at = %v，期望 %d", wt.CleanedAt, out.CleanedAt)
	}
	if !strings.Contains(wt.CleanupDetail, "安全清理完成") {
		t.Fatalf("cleanup_detail = %q", wt.CleanupDetail)
	}
	var stored gitops.CleanupResult
	if err := json.Unmarshal([]byte(wt.CleanupResultJSON), &stored); err != nil {
		t.Fatalf("cleanup_result_json 无法解码: %v", err)
	}
	if !stored.Removed || !stored.BranchDeleted {
		t.Fatalf("cleanup_result_json = %+v", stored)
	}
	audits, err := f.store.AuditEvents(ctx, f.store.Read(), auditActionWorktreeCleanup, 10)
	if err != nil || len(audits) == 0 {
		t.Fatalf("缺少 worktree.cleanup 审计记录: n=%d err=%v", len(audits), err)
	}

	// 行没有被删除：现场记录仍在。
	run := f.readRun(runID)
	if run.Active {
		t.Fatal("已结束的执行不应被清理改动")
	}

	// 第二次清理：幂等返回记录里的结论，不再调用节点。
	again, err := svc.CleanupRunWorktree(ctx, WorktreeCleanupIn{
		ActorID: f.actorID, RunID: runID, Reason: "再次清理",
	})
	if err != nil {
		t.Fatalf("second cleanup: %v", err)
	}
	if !again.AlreadyCleaned || !again.Removed || again.CleanedAt != out.CleanedAt {
		t.Fatalf("第二次清理应幂等返回: %+v", again)
	}
	if ws.calls() != 1 {
		t.Fatalf("幂等清理又调用了节点: %d", ws.calls())
	}
}
