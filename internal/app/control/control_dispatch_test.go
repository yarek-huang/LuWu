package control_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/app/control"
	"github.com/yarek-huang/LuWu/internal/blob"
	"github.com/yarek-huang/LuWu/internal/dispatch"
	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// controlFakeNode 是控制服务启动维护测试用的假节点运行时：列表、身份与首条
// 指令投递的结果都由测试设定，不连任何真实节点。
type controlFakeNode struct {
	mu          sync.Mutex
	identity    runtime.NodeProcessIdentity
	records     []runtime.TerminalRecord
	delivered   []runtime.InstructionRequest
	instruction runtime.InstructionReceipt
}

func (n *controlFakeNode) StartOnce(ctx context.Context, req runtime.StartRequest) (runtime.StartReceipt, error) {
	return runtime.StartReceipt{}, nil
}

func (n *controlFakeNode) ListIncludingFinished(ctx context.Context, req runtime.ListRequest) ([]runtime.TerminalRecord, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]runtime.TerminalRecord, 0, len(n.records))
	out = append(out, n.records...)
	return out, nil
}

func (n *controlFakeNode) NodeIdentity(ctx context.Context) (runtime.NodeProcessIdentity, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.identity, nil
}

func (n *controlFakeNode) DeliverInstructionOnce(ctx context.Context, req runtime.InstructionRequest) (runtime.InstructionReceipt, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.delivered = append(n.delivered, req)
	out := n.instruction
	if out.Received.IsZero() {
		out.Received = time.Now().UTC()
	}
	return out, nil
}

func (n *controlFakeNode) deliverCount() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.delivered)
}

// seedActiveRun writes one active, acknowledged run with its complete row
// chain into the control store and returns its id, the node identity it was
// launched under and the terminal record bound to its receipt.
func seedActiveRun(t *testing.T, st *sqlite.Store, dataDir string, now time.Time) (runID string, node *controlFakeNode) {
	t.Helper()
	ctx := context.Background()
	nowMS := now.UTC().UnixMilli()
	identity := runtime.NodeProcessIdentity{
		CoreID: "core-control", CorePid: 700, CoreUptimeMs: 24 * 3600 * 1000,
		HolderInstance: "holder-control", HolderPid: 701,
	}
	runID = "run-control-1"

	blobs, err := blob.New(dataDir)
	if err != nil {
		t.Fatalf("blob store: %v", err)
	}
	renderedText := "任务：实现并通过验收\n"
	digest, _, _, err := blobs.Put([]byte(renderedText))
	if err != nil {
		t.Fatalf("put rendered text: %v", err)
	}

	identityRaw, _ := json.Marshal(identity)
	identityJSON := string(identityRaw)
	pid := 4242
	createdMs := nowMS - 29_000
	claimedAt := nowMS - 30_000
	nodeID := "node-control-1"
	bindingID := "binding-control-1"
	repoID := "repo-control-1"
	projectID := "project-control-1"
	botID := "bot-control-1"
	botVersionID := "bot-version-control-1"
	taskID := "task-control-1"
	assignmentID := "assign-control-1"
	snapshotID := "snap-control-1"
	worktreePath := "/srv/luwu/.luwu/" + runID
	headOID := strings.Repeat("b", 40)

	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		identityRow, err := st.EnsurePersonalIdentity(ctx, tx, nowMS)
		if err != nil {
			return err
		}
		if err := st.InsertProject(ctx, tx, sqlite.Project{
			ID: projectID, WorkspaceID: identityRow.Workspace.ID, OwnerActorID: identityRow.Actor.ID,
			Name: "控制服务项目", Revision: 1, CreatedAt: nowMS, UpdatedAt: nowMS,
		}); err != nil {
			return err
		}
		if err := st.InsertRepository(ctx, tx, sqlite.Repository{
			ID: repoID, ProjectID: projectID, LogicalKey: "backend",
			Revision: 1, CreatedAt: nowMS, UpdatedAt: nowMS,
		}); err != nil {
			return err
		}
		if err := st.InsertNode(ctx, tx, sqlite.Node{
			ID: nodeID, WorkspaceID: identityRow.Workspace.ID, OwnerActorID: identityRow.Actor.ID,
			DisplayName: "构建机", IdentityState: "confirmed", OS: "linux",
			AllowedRoot: "/srv/luwu", Revision: 1, CreatedAt: nowMS, UpdatedAt: nowMS,
		}); err != nil {
			return err
		}
		if err := st.InsertBinding(ctx, tx, sqlite.Binding{
			ID: bindingID, ProjectID: projectID, RepoID: repoID, NodeID: nodeID,
			CanonicalPath: "/srv/luwu/backend", PathKey: "/srv/luwu/backend",
			State: "confirmed", ObservedHead: &headOID, Revision: 1, CreatedAt: nowMS, UpdatedAt: nowMS,
		}); err != nil {
			return err
		}
		if err := st.InsertBot(ctx, tx, sqlite.Bot{
			ID: botID, ProjectID: projectID, Name: "后端 Bot", Enabled: true,
			MaxConcurrency: 2, Revision: 1, CreatedAt: nowMS, UpdatedAt: nowMS,
		}); err != nil {
			return err
		}
		if err := st.InsertBotVersion(ctx, tx, sqlite.BotVersion{
			ID: botVersionID, BotID: botID, ProjectID: projectID, Number: 1,
			ConfigJSON: `{"role":"backend"}`, ContentDigest: strings.Repeat("a", 64),
			CreatedBy: identityRow.Actor.ID, CreatedAt: nowMS,
		}); err != nil {
			return err
		}
		if err := st.SetBotCurrentVersion(ctx, tx, botID, botVersionID, nowMS); err != nil {
			return err
		}
		if err := st.InsertTask(ctx, tx, sqlite.Task{
			ID: taskID, ProjectID: projectID, OwnerActorID: identityRow.Actor.ID,
			Title: "控制服务任务", Goal: "实现并通过验收", State: "in_progress",
			Revision: 1, ScopeRevision: 1, CreatedAt: nowMS, UpdatedAt: nowMS,
		}); err != nil {
			return err
		}
		if err := st.InsertAssignment(ctx, tx, sqlite.Assignment{
			ID: assignmentID, TaskID: taskID, ProjectID: projectID, BotID: botID,
			BindingID: &bindingID, Required: true, Goal: "实现接口",
			ExpectedDelivery: "代码与测试", Revision: 1, ReviewState: "none",
			CreatedAt: nowMS, UpdatedAt: nowMS,
		}); err != nil {
			return err
		}
		if err := st.InsertInputSnapshot(ctx, tx, sqlite.InputSnapshot{
			ID: snapshotID, ProjectID: projectID, TaskID: taskID, AssignmentID: assignmentID,
			AssignmentRevision: 1, TaskRevision: 1, BotID: botID, BotVersionID: botVersionID,
			ConfigJSON: `{"role":"backend"}`, ManifestJSON: `{}`, RenderedDigest: digest,
			RenderedBytes: int64(len(renderedText)), BudgetJSON: `{}`, OmissionsJSON: `[]`,
			CreatedAt: nowMS,
		}, nil); err != nil {
			return err
		}
		if err := st.InsertRun(ctx, tx, sqlite.Run{
			ID: runID, ProjectID: projectID, TaskID: taskID, AssignmentID: assignmentID,
			AttemptNo: 1, DispatchRequestID: "req-" + runID, InitiatorActorID: identityRow.Actor.ID,
			BotID: botID, BotVersionID: botVersionID, BindingID: &bindingID,
			NodeID: &nodeID, RepoID: &repoID, BaselineAlgorithm: "sha1", BaselineOID: headOID,
			SnapshotID: snapshotID, Active: true, Phase: sqlite.RunPhaseAcknowledged,
			Revision: 1, CreatedAt: claimedAt, UpdatedAt: claimedAt,
		}); err != nil {
			return err
		}
		if err := st.InsertRunSnapshot(ctx, tx, sqlite.RunSnapshot{
			ID: "rs-" + runID, RunID: runID, SnapshotID: snapshotID,
			ConfigJSON: `{"role":"backend"}`, ManifestJSON: `{}`,
			RenderedDigest: digest, BudgetJSON: `{}`, OmissionsJSON: `[]`, CreatedAt: claimedAt,
		}); err != nil {
			return err
		}
		if err := st.InsertLaunchIntent(ctx, tx, sqlite.LaunchIntent{
			ID: "li-" + runID, RunID: runID, NodeID: nodeID, ArgvJSON: `["claude"]`,
			Cwd: worktreePath, LabelsJSON: `{"luwu.run":"` + runID + `"}`, CreatedAt: claimedAt,
		}); err != nil {
			return err
		}
		if err := st.InsertWorktree(ctx, tx, sqlite.Worktree{
			ID: "wt-" + runID, RunID: runID, NodeID: nodeID, ProjectID: projectID, RepoID: repoID,
			Branch: "task/t1/a1/" + runID, CanonicalPath: worktreePath, PathKey: worktreePath,
			BaselineAlgorithm: "sha1", BaselineOID: headOID, State: sqlite.WorktreePrepared,
			CreatedAt: claimedAt, UpdatedAt: claimedAt,
		}); err != nil {
			return err
		}
		receiptCreated := createdMs
		receiptPid := int64(pid)
		return st.InsertLaunchAttempt(ctx, tx, sqlite.LaunchAttempt{
			ID: "la-" + runID, IntentID: "li-" + runID, RunID: runID,
			ClaimedAt: claimedAt, IdentityJSON: identityJSON, RequestJSON: `{}`,
			SentAt: &claimedAt, Outcome: sqlite.AttemptAcknowledged,
			ReceiptAddress: "t7", ReceiptCreated: &receiptCreated, ReceiptPid: &receiptPid,
			ReceiptJSON: `{}`,
		})
	})
	if err != nil {
		t.Fatalf("seed run: %v", err)
	}

	node = &controlFakeNode{
		identity: identity,
		records: []runtime.TerminalRecord{{
			Address: "t7", Labels: map[string]string{"luwu.run": runID},
			State: runtime.TerminalLive, CreatedMs: createdMs, Pid: &pid,
			Reported: true, Status: &runtime.StatusReport{State: "idle"},
		}},
		instruction: runtime.InstructionReceipt{Sent: true},
	}
	return runID, node
}

// TestControlStartupReconcilesActiveRunsAndRebuildsInstructionRetry：重启后的
// 控制服务在后台对存量的活跃执行做一轮自动核对（只记录核对事实、不释放未知
// 结论），并为等首条指令的执行重建就绪重试；Open 立即返回，Close 取消并等待。
func TestControlStartupReconcilesActiveRunsAndRebuildsInstructionRetry(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	first, err := control.Open(ctx, testConfig(dir, io.Discard))
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	runID, node := seedActiveRun(t, first.Store(), dir, time.Now().UTC())
	if err := first.Close(); err != nil {
		t.Fatalf("close first: %v", err)
	}

	cfg := testConfig(dir, io.Discard)
	cfg.Dispatch = func(store *sqlite.Store, blobs *blob.Store) *dispatch.Service {
		return dispatch.New(dispatch.Options{
			Store: store, Blobs: blobs,
			Ports: runtime.DispatchPortsFunc(func(runtime.NodeID) (runtime.DispatchRuntime, bool) {
				return node, true
			}),
			InstructionRetry: dispatch.InstructionRetryPolicy{
				FirstDelay: 5 * time.Millisecond, MaxDelay: 10 * time.Millisecond, MaxTotal: 2 * time.Second,
			},
		})
	}
	ctrl, err := control.Open(ctx, cfg)
	if err != nil {
		t.Fatalf("reopen with dispatch: %v", err)
	}
	defer func() {
		if cerr := ctrl.Close(); cerr != nil {
			t.Errorf("close: %v", cerr)
		}
	}()

	done := ctrl.DispatchScanDone()
	if done == nil {
		t.Fatal("接入了派发服务却没有启动扫描完成通道")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("启动维护没有在时限内完成")
	}

	// 自动核对留下了一条记录：绑定的记录仍然 live，结论是 associated，
	// 执行不被释放（只有可信证明才释放）。
	store := ctrl.Store()
	run, err := store.Run(ctx, store.Read(), runID)
	if err != nil {
		t.Fatalf("read run: %v", err)
	}
	if !run.Active || run.Phase != sqlite.RunPhaseAcknowledged {
		t.Fatalf("自动核对后执行 = active=%v phase=%s", run.Active, run.Phase)
	}
	rec, err := store.LatestReconciliation(ctx, store.Read(), runID)
	if err != nil {
		t.Fatalf("启动核对应写下核对记录: %v", err)
	}
	if rec.Action != "associate" || rec.Conclusion == nil || *rec.Conclusion != sqlite.ReconcileConclusionAssociated {
		t.Fatalf("核对记录 = action=%s conclusion=%v，期望 associate/associated", rec.Action, rec.Conclusion)
	}
	if rec.RecordedBy != nil {
		t.Fatalf("自动核对的 recorded_by 应为空: %q", *rec.RecordedBy)
	}

	// 就绪：重建的首条指令重试写下唯一 claim 并只投递一次。
	deadline := time.Now().Add(3 * time.Second)
	var delivery *sqlite.InstructionDelivery
	for time.Now().Before(deadline) {
		d, derr := store.InstructionDeliveryForRun(ctx, store.Read(), runID)
		if derr == nil {
			delivery = d
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if delivery == nil {
		t.Fatal("重启后重建的首条指令重试没有写下 claim")
	}
	if delivery.State != sqlite.InstructionStateAcknowledged {
		t.Fatalf("投递状态 = %q，期望 acknowledged", delivery.State)
	}
	if node.deliverCount() != 1 {
		t.Fatalf("投递次数 = %d，期望 1", node.deliverCount())
	}
	// 投递重复稳定：再等几轮退避时长也仍然只有一条。
	time.Sleep(40 * time.Millisecond)
	if node.deliverCount() != 1 {
		t.Fatalf("claim 之后的投递次数 = %d，期望 1", node.deliverCount())
	}
}

// TestControlWithoutDispatchHasNoStartupScan：没有接入派发服务时不做任何扫描，
// 也没有扫描完成通道。
func TestControlWithoutDispatchHasNoStartupScan(t *testing.T) {
	ctrl, err := control.Open(context.Background(), testConfig(t.TempDir(), io.Discard))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = ctrl.Close() }()
	if ctrl.DispatchScanDone() != nil {
		t.Fatal("没有派发服务时不应有启动扫描通道")
	}
}

// TestControlCloseStopsDispatchGoroutines：Close 取消重试并等待它们退出，
// 之后释放数据库与目录锁；重复 Close 是安全的。
func TestControlCloseStopsDispatchGoroutines(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	first, err := control.Open(ctx, testConfig(dir, io.Discard))
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	seedActiveRun(t, first.Store(), dir, time.Now().UTC())
	if err := first.Close(); err != nil {
		t.Fatalf("close first: %v", err)
	}

	fake := &controlFakeNode{}
	cfg := testConfig(dir, io.Discard)
	cfg.Dispatch = func(store *sqlite.Store, blobs *blob.Store) *dispatch.Service {
		return dispatch.New(dispatch.Options{
			Store: store, Blobs: blobs,
			Ports: runtime.DispatchPortsFunc(func(runtime.NodeID) (runtime.DispatchRuntime, bool) {
				return fake, true
			}),
			// 会话永远不就绪：重试 goroutine 会一直等下去，直到 Close 取消。
			InstructionRetry: dispatch.InstructionRetryPolicy{
				FirstDelay: 200 * time.Millisecond, MaxDelay: 200 * time.Millisecond, MaxTotal: time.Hour,
			},
		})
	}
	ctrl, err := control.Open(ctx, cfg)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if done := ctrl.DispatchScanDone(); done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("启动扫描没有完成")
		}
	}
	// 让重试 goroutine 真的进入等待（它只会等下一次退避，不会自己结束）。
	time.Sleep(250 * time.Millisecond)
	start := time.Now()
	if err := ctrl.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Close 等待后台 goroutine 超时: %s", elapsed)
	}
	if err := ctrl.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
}
