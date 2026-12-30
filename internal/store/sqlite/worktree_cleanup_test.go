package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

// worktreeOf builds the worktree row of one run of the provision fixture.
func worktreeOf(f provisionFixture, runID string, now int64) Worktree {
	return Worktree{
		ID: "wt-" + runID, RunID: runID, NodeID: f.NodeID, ProjectID: f.ProjectID,
		RepoID: f.RepoID, Branch: "task/t1/a1/" + runID,
		CanonicalPath: "/srv/luwu/.luwu/" + runID, PathKey: "/srv/luwu/.luwu/" + runID,
		BaselineAlgorithm: "sha1", BaselineOID: strings.Repeat("b", 40),
		State: WorktreePrepared, CreatedAt: now, UpdatedAt: now,
	}
}

// TestWorktreeInspectionAndCleanupColumns covers migration 0013: an inspection
// records the observed HEAD and when it looked, a cleanup records what it
// concluded, and neither ever deletes a row or rewrites the fixed identity.
func TestWorktreeInspectionAndCleanupColumns(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := st.NowMS()
	f := seedProvisionFixture(t, st, now)
	insertRunOf(t, st, runOf(f, "run-wt", "req-wt", 1, now))
	wt := worktreeOf(f, "run-wt", now)
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertWorktree(ctx, tx, wt)
	})

	read := func() *Worktree {
		t.Helper()
		got, err := st.WorktreeForRun(ctx, st.Read(), "run-wt")
		if err != nil {
			t.Fatalf("read worktree: %v", err)
		}
		return got
	}
	got := read()
	if got.HeadCheckedAt != nil || got.CleanedAt != nil {
		t.Fatalf("新工作树不应带检查或清理时间: %+v", got)
	}
	if got.CleanupDetail != "" || got.CleanupResultJSON != "{}" {
		t.Fatalf("新工作树的清理列应为空与 {}: detail=%q json=%q", got.CleanupDetail, got.CleanupResultJSON)
	}

	// An inspection writes the head and when it looked.
	head := strings.Repeat("c", 40)
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.SetWorktreeHeads(ctx, tx, wt.ID, "sha1", head, now+5, now+5)
	})
	got = read()
	if got.HeadOID == nil || *got.HeadOID != head {
		t.Fatalf("head_oid = %v，期望 %s", got.HeadOID, head)
	}
	if got.HeadAlgorithm == nil || *got.HeadAlgorithm != "sha1" {
		t.Fatalf("head_algorithm = %v，期望 sha1", got.HeadAlgorithm)
	}
	if got.HeadCheckedAt == nil || *got.HeadCheckedAt != now+5 {
		t.Fatalf("head_checked_at = %v，期望 %d", got.HeadCheckedAt, now+5)
	}

	// An inspection that could not read HEAD keeps the previous value but moves
	// the checked time.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.SetWorktreeHeads(ctx, tx, wt.ID, "", "", now+9, now+9)
	})
	got = read()
	if got.HeadOID == nil || *got.HeadOID != head {
		t.Fatalf("空 HEAD 覆盖了上一次观测: %v", got.HeadOID)
	}
	if got.HeadCheckedAt == nil || *got.HeadCheckedAt != now+9 {
		t.Fatalf("head_checked_at = %v，期望 %d", got.HeadCheckedAt, now+9)
	}

	// A cleanup note alone does not mark the scene cleaned.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.RecordWorktreeCleanupNote(ctx, tx, wt.ID, "工作树有未提交改动：?? a.txt", now+11)
	})
	got = read()
	if got.CleanupDetail != "工作树有未提交改动：?? a.txt" {
		t.Fatalf("cleanup_detail = %q", got.CleanupDetail)
	}
	if got.CleanedAt != nil {
		t.Fatalf("只记备注不应置 cleaned_at: %v", *got.CleanedAt)
	}

	// A successful cleanup records when and what; a repeat keeps the first time.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.MarkWorktreeCleaned(ctx, tx, wt.ID, now+20, "安全清理完成：目录已移除",
			`{"canonical_path":"/srv/luwu/.luwu/run-wt","removed":true}`, now+20)
	})
	got = read()
	if got.CleanedAt == nil || *got.CleanedAt != now+20 {
		t.Fatalf("cleaned_at = %v，期望 %d", got.CleanedAt, now+20)
	}
	if !strings.Contains(got.CleanupResultJSON, `"removed":true`) {
		t.Fatalf("cleanup_result_json = %q", got.CleanupResultJSON)
	}
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.MarkWorktreeCleaned(ctx, tx, wt.ID, now+99, "第二次清理", `{"removed":true}`, now+99)
	})
	got = read()
	if got.CleanedAt == nil || *got.CleanedAt != now+20 {
		t.Fatalf("重复清理改写了第一次 cleaned_at: %v，期望 %d", got.CleanedAt, now+20)
	}
	if got.CleanupDetail != "第二次清理" {
		t.Fatalf("cleanup_detail = %q，期望第二次的备注", got.CleanupDetail)
	}

	// The row is never deleted and its fixed identity never changes.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM worktrees WHERE id = ?`, wt.ID)
		return err
	}); err == nil {
		t.Fatal("worktrees 行被删除了（worktrees_no_delete 触发器应拒绝）")
	}
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE worktrees SET branch = 'other' WHERE id = ?`, wt.ID)
		return err
	}); err == nil {
		t.Fatal("工作树分支被改写了（worktrees_identity_is_fixed 触发器应拒绝）")
	}
	got = read()
	if got.Branch != "task/t1/a1/run-wt" {
		t.Fatalf("branch = %q", got.Branch)
	}

	// Unknown worktree ids are reported as not found, not silently ignored.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.SetWorktreeHeads(ctx, tx, "missing", "sha1", head, now, now)
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetWorktreeHeads(missing) = %v，期望 ErrNotFound", err)
	}
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.MarkWorktreeCleaned(ctx, tx, "missing", now, "x", "{}", now)
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("MarkWorktreeCleaned(missing) = %v，期望 ErrNotFound", err)
	}
}

// TestActiveRunsForReconcileAndRunsAwaitingFirstInstruction covers the two
// lists the restarted control service reads: every active run, and the active
// acknowledged runs that still have no first-instruction claim.
func TestActiveRunsForReconcileAndRunsAwaitingFirstInstruction(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := st.NowMS()
	f := seedProvisionFixture(t, st, now)

	// One active run of the fixture's assignment.
	run := runOf(f, "run-a", "req-a", 1, now)
	run.Phase = RunPhaseAcknowledged
	insertRunOf(t, st, run)

	active, err := st.ActiveRunsForReconcile(ctx, st.Read())
	if err != nil {
		t.Fatalf("active runs: %v", err)
	}
	if len(active) != 1 || active[0].ID != "run-a" {
		t.Fatalf("active runs = %+v，期望只有 run-a", active)
	}

	// A run acknowledged without a launch attempt is not waiting for its first
	// instruction: only a confirmed receipt can be delivered to.
	if list, err := st.RunsAwaitingFirstInstruction(ctx, st.Read()); err != nil {
		t.Fatalf("awaiting (no attempt): %v", err)
	} else if len(list) != 0 {
		t.Fatalf("没有确定回执的执行不应在待投递列表: %+v", list)
	}

	// Record the launch intent and a confirmed receipt: now it is waiting.
	claimedAt := now - 1000
	createdMs := now - 900
	pid := int64(4242)
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertLaunchIntent(ctx, tx, LaunchIntent{
			ID: "li-a", RunID: "run-a", NodeID: f.NodeID, ArgvJSON: `["claude"]`,
			Cwd: "/srv/luwu/.luwu/run-a", LabelsJSON: `{}`, CreatedAt: claimedAt,
		}); err != nil {
			return err
		}
		return st.InsertLaunchAttempt(ctx, tx, LaunchAttempt{
			ID: "la-a", IntentID: "li-a", RunID: "run-a", ClaimedAt: claimedAt,
			IdentityJSON: `{"CoreID":"core-a"}`, RequestJSON: `{}`, SentAt: &claimedAt,
			Outcome: AttemptAcknowledged, ReceiptAddress: "t7",
			ReceiptCreated: &createdMs, ReceiptPid: &pid,
		})
	})
	list, err := st.RunsAwaitingFirstInstruction(ctx, st.Read())
	if err != nil {
		t.Fatalf("awaiting: %v", err)
	}
	if len(list) != 1 || list[0].ID != "run-a" {
		t.Fatalf("待投递列表 = %+v，期望只有 run-a", list)
	}

	// A delivery claim takes it off the list, for good.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertInstructionDelivery(ctx, tx, InstructionDelivery{
			ID: "del-a", RunID: "run-a", NodeID: f.NodeID, State: InstructionStateClaimed,
			TargetAddress: "t7", TargetCreated: createdMs, TargetPid: pid,
			ContentDigest: strings.Repeat("a", 64), ContentBytes: 12,
			ClaimedAt: now, RecordedAt: now, UpdatedAt: now,
		})
	})
	if list, err := st.RunsAwaitingFirstInstruction(ctx, st.Read()); err != nil {
		t.Fatalf("awaiting after claim: %v", err)
	} else if len(list) != 0 {
		t.Fatalf("已有 claim 的执行仍在待投递列表: %+v", list)
	}

	// Releasing the run takes it off the active list, and a second attempt of
	// the assignment becomes the one active run.
	releaseRunWithProof(t, st, f, "run-a", "proof-a", now+1)
	run2 := runOf(f, "run-b", "req-b", 2, now+2)
	run2.Phase = RunPhaseAcknowledged
	insertRunOf(t, st, run2)
	active, err = st.ActiveRunsForReconcile(ctx, st.Read())
	if err != nil {
		t.Fatalf("active runs after release: %v", err)
	}
	if len(active) != 1 || active[0].ID != "run-b" {
		t.Fatalf("active runs = %+v，期望只有 run-b", active)
	}
}

// TestRunsAwaitingFirstInstructionSkipsStopIntentsAndIsolatedRuns: a stop
// intent revokes the queued instruction and an isolated run revoked input, so
// neither is rebuilt as a waiting run after a restart.
func TestRunsAwaitingFirstInstructionSkipsStopIntentsAndIsolatedRuns(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := st.NowMS()
	f := seedProvisionFixture(t, st, now)

	run := runOf(f, "run-s", "req-s", 1, now)
	run.Phase = RunPhaseAcknowledged
	insertRunOf(t, st, run)
	claimedAt := now - 1000
	createdMs := now - 900
	pid := int64(4242)
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertLaunchIntent(ctx, tx, LaunchIntent{
			ID: "li-s", RunID: "run-s", NodeID: f.NodeID, ArgvJSON: `["claude"]`,
			Cwd: "/srv/luwu/.luwu/run-s", LabelsJSON: `{}`, CreatedAt: claimedAt,
		}); err != nil {
			return err
		}
		return st.InsertLaunchAttempt(ctx, tx, LaunchAttempt{
			ID: "la-s", IntentID: "li-s", RunID: "run-s", ClaimedAt: claimedAt,
			RequestJSON: `{}`, SentAt: &claimedAt, Outcome: AttemptAcknowledged,
			ReceiptAddress: "t7", ReceiptCreated: &createdMs, ReceiptPid: &pid,
		})
	})
	if list, err := st.RunsAwaitingFirstInstruction(ctx, st.Read()); err != nil || len(list) != 1 {
		t.Fatalf("待投递列表 = %d（err=%v），期望 1", len(list), err)
	}

	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertStopIntent(ctx, tx, StopIntent{
			ID: "si-s", RunID: "run-s", Action: StopTerminate, Reason: "取消",
			State: StopStateRequested, RequestedBy: f.ActorID, RequestedAt: now,
		})
	})
	if list, err := st.RunsAwaitingFirstInstruction(ctx, st.Read()); err != nil || len(list) != 0 {
		t.Fatalf("有停止意图的执行仍在待投递列表: n=%d err=%v", len(list), err)
	}

	// Isolated runs are excluded too.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		cur, err := st.Run(ctx, tx, "run-s")
		if err != nil {
			return err
		}
		return st.MarkRunIsolated(ctx, tx, "run-s", cur.Revision, now)
	}); err != nil {
		t.Fatalf("isolate: %v", err)
	}
	if list, err := st.RunsAwaitingFirstInstruction(ctx, st.Read()); err != nil || len(list) != 0 {
		t.Fatalf("隔离的执行仍在待投递列表: n=%d err=%v", len(list), err)
	}

	// A missing run id surfaces ErrNotFound from WorktreeByRunForUpdate.
	if _, err := st.WorktreeByRunForUpdate(ctx, st.Read(), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("WorktreeByRunForUpdate(missing) = %v，期望 ErrNotFound", err)
	}
}
