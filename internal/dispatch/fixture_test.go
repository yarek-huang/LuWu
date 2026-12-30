package dispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/blob"
	"github.com/yarek-huang/LuWu/internal/gitops"
	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// 派发服务单测的夹具：一个迁移好的临时库、一份内容寻址存储和一条完整可用的
// 派发记录链（身份、项目、仓库、节点、绑定、Bot、任务、分工、快照）。
// 它不启动任何服务，不用 SSH，也不跑 git：节点侧动作由 fakeWorkspaces 与
// fakeNode 提供，全部结论都在测试里显式设定。

const (
	fixtureNodeID     = "node-1"
	fixtureAllowedDir = "/srv/luwu"
	fixtureTermAddr   = "t7"
	fixtureTermPid    = 4242
)

// testClock 是可控时钟，时间只由测试推进。
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type testFixture struct {
	t     *testing.T
	store *sqlite.Store
	blobs *blob.Store
	clock *testClock

	actorID, workspaceID string
	projectID, repoID    string
	nodeID, bindingID    string
	botID, botVersionID  string
	taskID, assignmentID string
	snapshotID           string
	renderedDigest       string
	renderedText         string
	identity             runtime.NodeProcessIdentity
	seq                  int
}

func newTestFixture(t *testing.T) *testFixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := sqlite.Open(sqlite.Config{Path: filepath.Join(dir, "luwu.db")})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	blobs, err := blob.New(dir)
	if err != nil {
		t.Fatalf("blob store: %v", err)
	}

	clock := &testClock{t: time.Now().UTC().Truncate(time.Millisecond)}
	now := clock.Now().UnixMilli()
	f := &testFixture{
		t: t, store: st, blobs: blobs, clock: clock,
		projectID: "proj-1", repoID: "repo-1", nodeID: fixtureNodeID, bindingID: "binding-1",
		botID: "bot-1", botVersionID: "bot-v1", taskID: "task-1", assignmentID: "assign-1",
		snapshotID:   "snap-1",
		renderedText: "任务：实现并通过验收\n",
		identity: runtime.NodeProcessIdentity{
			CoreID: "core-a", CorePid: 900, CoreUptimeMs: 24 * 3600 * 1000,
			HolderInstance: "holder-a", HolderPid: 901,
		},
	}

	digest, _, _, err := blobs.Put([]byte(f.renderedText))
	if err != nil {
		t.Fatalf("put rendered text: %v", err)
	}
	f.renderedDigest = digest

	head := strings.Repeat("b", 40)
	mustWriteTx(t, st, func(ctx context.Context, tx *sql.Tx) error {
		// 正常安装启动时总会有一条安装记录（空库由 prepareInstallation 写入
		// active 模式）；夹具补齐它，让写路径的安装模式判断与真实库一致。
		return st.InsertInstallation(ctx, tx, "install-fixture", sqlite.ModeActive, now)
	})
	var ident sqlite.Identity
	mustWriteTx(t, st, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		ident, err = st.EnsurePersonalIdentity(ctx, tx, now)
		return err
	})
	f.actorID, f.workspaceID = ident.Actor.ID, ident.Workspace.ID

	mustWriteTx(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertProject(ctx, tx, sqlite.Project{
			ID: f.projectID, WorkspaceID: f.workspaceID, OwnerActorID: f.actorID,
			Name: "派发项目", Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertRepository(ctx, tx, sqlite.Repository{
			ID: f.repoID, ProjectID: f.projectID, LogicalKey: "backend",
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertNode(ctx, tx, sqlite.Node{
			ID: f.nodeID, WorkspaceID: f.workspaceID, OwnerActorID: f.actorID,
			DisplayName: "构建机", IdentityState: "confirmed", OS: "linux",
			AllowedRoot: fixtureAllowedDir, Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertBinding(ctx, tx, sqlite.Binding{
			ID: f.bindingID, ProjectID: f.projectID, RepoID: f.repoID, NodeID: f.nodeID,
			CanonicalPath: fixtureAllowedDir + "/backend", PathKey: fixtureAllowedDir + "/backend",
			State: "confirmed", ObservedHead: &head, Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertBot(ctx, tx, sqlite.Bot{
			ID: f.botID, ProjectID: f.projectID, Name: "后端 Bot", Enabled: true,
			MaxConcurrency: 2, Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertBotVersion(ctx, tx, sqlite.BotVersion{
			ID: f.botVersionID, BotID: f.botID, ProjectID: f.projectID, Number: 1,
			ConfigJSON: `{"role":"backend"}`, ContentDigest: strings.Repeat("a", 64),
			CreatedBy: f.actorID, CreatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.SetBotCurrentVersion(ctx, tx, f.botID, f.botVersionID, now); err != nil {
			return err
		}
		if err := st.InsertTask(ctx, tx, sqlite.Task{
			ID: f.taskID, ProjectID: f.projectID, OwnerActorID: f.actorID,
			Title: "派发任务", Goal: "实现并通过验收", State: "in_progress",
			Revision: 1, ScopeRevision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		bindingID := f.bindingID
		if err := st.InsertAssignment(ctx, tx, sqlite.Assignment{
			ID: f.assignmentID, TaskID: f.taskID, ProjectID: f.projectID, BotID: f.botID,
			BindingID: &bindingID, Required: true, Goal: "实现后端接口",
			ExpectedDelivery: "代码与测试", Revision: 1, ReviewState: "none",
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return st.InsertInputSnapshot(ctx, tx, sqlite.InputSnapshot{
			ID: f.snapshotID, ProjectID: f.projectID, TaskID: f.taskID,
			AssignmentID: f.assignmentID, AssignmentRevision: 1, TaskRevision: 1,
			BotID: f.botID, BotVersionID: f.botVersionID,
			ConfigJSON: `{"role":"backend"}`, ManifestJSON: `{"materials":[]}`,
			RenderedDigest: f.renderedDigest, RenderedBytes: int64(len(f.renderedText)),
			BudgetJSON: `{"input_limit_bytes":8192}`, OmissionsJSON: `[]`, CreatedAt: now,
		}, nil)
	})
	return f
}

func mustWriteTx(t *testing.T, st *sqlite.Store, fn func(ctx context.Context, tx *sql.Tx) error) {
	t.Helper()
	if err := st.WriteTx(context.Background(), fn); err != nil {
		t.Fatalf("write tx: %v", err)
	}
}

// runSpec 描述要写进库里的一次执行。零值字段按“已取得确定回执的活跃执行”补齐。
type runSpec struct {
	ID             string
	Phase          string
	Attempt        bool
	AttemptOutcome string
	ReceiptAddr    string
	ReceiptCreated int64
	ReceiptPid     int
	IdentityJSON   string
	WorktreeState  string
	// DeliveryState 非空时同时写下一条首条指令的投递 claim。
	DeliveryState string
	// PreSend 表示不写发送 claim，也不写回执（停在发送之前）。
	PreSend bool
}

// seedRun 写入一条执行及其不可变伴随记录（快照、启动意图、工作树、回执）。
// 它返回执行 id 与这次执行的工作树路径。
func (f *testFixture) seedRun(spec runSpec) (string, string) {
	f.t.Helper()
	if spec.ID == "" {
		f.seq++
		spec.ID = "run-" + itoa(f.seq)
	}
	if spec.Phase == "" {
		spec.Phase = sqlite.RunPhaseAcknowledged
	}
	if spec.WorktreeState == "" {
		spec.WorktreeState = sqlite.WorktreePrepared
	}
	now := f.clock.Now()
	nowMS := now.UnixMilli()
	created := nowMS - 60_000
	claimedAt := nowMS - 30_000
	receiptCreated := spec.ReceiptCreated
	if receiptCreated == 0 {
		receiptCreated = nowMS - 29_000
	}
	receiptAddr := spec.ReceiptAddr
	if receiptAddr == "" {
		receiptAddr = fixtureTermAddr
	}
	receiptPid := spec.ReceiptPid
	if receiptPid == 0 {
		receiptPid = fixtureTermPid
	}
	identityJSON := spec.IdentityJSON
	if identityJSON == "" {
		raw, _ := json.Marshal(f.identity)
		identityJSON = string(raw)
	}
	worktreePath := fixtureAllowedDir + "/.luwu/" + spec.ID
	branch := "task/t1/a1/" + spec.ID
	bindingID, nodeID, repoID := f.bindingID, f.nodeID, f.repoID
	headOID := strings.Repeat("b", 40)
	// Every run owns its own assignment: the one_active_run index allows one
	// active run per assignment, so two active runs in one fixture need two.
	assignmentID := "assign-" + spec.ID

	mustWriteTx(f.t, f.store, func(ctx context.Context, tx *sql.Tx) error {
		if err := f.store.InsertAssignment(ctx, tx, sqlite.Assignment{
			ID: assignmentID, TaskID: f.taskID, ProjectID: f.projectID, BotID: f.botID,
			BindingID: &bindingID, Required: true, Goal: "实现后端接口（" + spec.ID + "）",
			ExpectedDelivery: "代码与测试", Revision: 1, ReviewState: "none",
			CreatedAt: created, UpdatedAt: created,
		}); err != nil {
			return err
		}
		if err := f.store.InsertRun(ctx, tx, sqlite.Run{
			ID: spec.ID, ProjectID: f.projectID, TaskID: f.taskID, AssignmentID: assignmentID,
			AttemptNo: 1, DispatchRequestID: "req-" + spec.ID, InitiatorActorID: f.actorID,
			BotID: f.botID, BotVersionID: f.botVersionID, BindingID: &bindingID,
			NodeID: &nodeID, RepoID: &repoID, BaselineAlgorithm: "sha1", BaselineOID: headOID,
			SnapshotID: f.snapshotID, Active: true, Phase: spec.Phase, Revision: 1,
			CreatedAt: created, UpdatedAt: created,
		}); err != nil {
			return err
		}
		if err := f.store.InsertRunSnapshot(ctx, tx, sqlite.RunSnapshot{
			ID: "rs-" + spec.ID, RunID: spec.ID, SnapshotID: f.snapshotID,
			ConfigJSON: `{"role":"backend"}`, ManifestJSON: `{"materials":[]}`,
			RenderedDigest: f.renderedDigest, BudgetJSON: `{"input_limit_bytes":8192}`,
			OmissionsJSON: `[]`, CreatedAt: created,
		}); err != nil {
			return err
		}
		labels, _ := json.Marshal(map[string]string{"luwu.run": spec.ID})
		if err := f.store.InsertLaunchIntent(ctx, tx, sqlite.LaunchIntent{
			ID: "li-" + spec.ID, RunID: spec.ID, NodeID: nodeID, ArgvJSON: `["claude"]`,
			Cwd: worktreePath, LabelsJSON: string(labels), Keep: false, CreatedAt: created,
		}); err != nil {
			return err
		}
		if err := f.store.InsertWorktree(ctx, tx, sqlite.Worktree{
			ID: "wt-" + spec.ID, RunID: spec.ID, NodeID: nodeID, ProjectID: f.projectID,
			RepoID: repoID, Branch: branch, CanonicalPath: worktreePath, PathKey: worktreePath,
			BaselineAlgorithm: "sha1", BaselineOID: headOID, State: spec.WorktreeState,
			CreatedAt: created, UpdatedAt: created,
		}); err != nil {
			return err
		}
		if !spec.PreSend && (spec.Attempt || spec.AttemptOutcome != "") {
			outcome := spec.AttemptOutcome
			if outcome == "" {
				outcome = sqlite.AttemptAcknowledged
			}
			attempt := sqlite.LaunchAttempt{
				ID: "la-" + spec.ID, IntentID: "li-" + spec.ID, RunID: spec.ID,
				ClaimedAt: claimedAt, IdentityJSON: identityJSON, RequestJSON: "{}",
				SentAt: &claimedAt, Outcome: outcome, Detail: "",
			}
			if outcome == sqlite.AttemptAcknowledged {
				receiptPid64 := int64(receiptPid)
				attempt.ReceiptAddress = receiptAddr
				attempt.ReceiptCreated = &receiptCreated
				attempt.ReceiptPid = &receiptPid64
				attempt.ReceiptJSON = `{"address":"` + receiptAddr + `"}`
			}
			if err := f.store.InsertLaunchAttempt(ctx, tx, attempt); err != nil {
				return err
			}
		}
		if spec.DeliveryState != "" {
			delivery := sqlite.InstructionDelivery{
				ID: "del-" + spec.ID, RunID: spec.ID, NodeID: nodeID, State: spec.DeliveryState,
				TargetAddress: receiptAddr, TargetCreated: receiptCreated, TargetPid: int64(receiptPid),
				ContentDigest: f.renderedDigest, ContentBytes: int64(len(f.renderedText)),
				ReadyEvidence: "agent_reported_idle", ClaimedAt: nowMS, RecordedAt: nowMS, UpdatedAt: nowMS,
			}
			if spec.DeliveryState != sqlite.InstructionStateClaimed {
				// The schema requires sent_at once the delivery is resolved.
				delivery.SentAt = &nowMS
			}
			if err := f.store.InsertInstructionDelivery(ctx, tx, delivery); err != nil {
				return err
			}
		}
		return nil
	})
	return spec.ID, worktreePath
}

// releaseRun 给一条执行写下可信的结束证明并释放它（active=0、phase=ended）。
func (f *testFixture) releaseRun(runID string) string {
	f.t.Helper()
	proofID := "proof-" + runID
	now := f.clock.Now().UnixMilli()
	conclusion := sqlite.ReconcileConclusionEnded
	mustWriteTx(f.t, f.store, func(ctx context.Context, tx *sql.Tx) error {
		if err := f.store.InsertReconciliation(ctx, tx, sqlite.ReconciliationRecord{
			ID: proofID, RunID: runID, Action: "proven_ended", Conclusion: &conclusion,
			EvidenceSource: "receipt", ObservedAt: now, RecordedAt: now,
		}); err != nil {
			return err
		}
		return f.store.ReleaseRun(ctx, tx, runID, proofID, now)
	})
	return proofID
}

// isolateRun 给一条活跃执行写下隔离记录。
func (f *testFixture) isolateRun(runID string) {
	f.t.Helper()
	ctx := context.Background()
	now := f.clock.Now().UnixMilli()
	run, err := f.store.Run(ctx, f.store.Read(), runID)
	if err != nil {
		f.t.Fatalf("read run: %v", err)
	}
	mustWriteTx(f.t, f.store, func(ctx context.Context, tx *sql.Tx) error {
		if err := f.store.InsertIsolation(ctx, tx, sqlite.Isolation{
			ID: "iso-" + runID, RunID: runID, Reason: "需要隔离", RiskAcknowledged: true,
			RunRevision: run.Revision, ActorID: f.actorID, RecordedAt: now,
		}); err != nil {
			return err
		}
		return f.store.MarkRunIsolated(ctx, tx, runID, run.Revision, now)
	})
}

// service 建一个接到假节点上的派发服务。SendTimeout 压短，重试节奏由调用方给。
func (f *testFixture) service(node *fakeNode, ws *fakeWorkspaces, opts Options) *Service {
	opts.Store = f.store
	opts.Blobs = f.blobs
	opts.Now = f.clock.Now
	opts.SendTimeout = 200 * time.Millisecond
	if ws != nil {
		opts.Workspaces = ws
	}
	if node != nil {
		opts.Ports = runtime.DispatchPortsFunc(func(runtime.NodeID) (runtime.DispatchRuntime, bool) {
			return node, true
		})
	}
	svc := New(opts)
	f.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = svc.Close(ctx)
	})
	return svc
}

// fakeNode 是一台假的节点运行时：启动、列表、身份、首条指令投递与终止都能设结果。
type fakeNode struct {
	mu sync.Mutex

	identity    runtime.NodeProcessIdentity
	identityErr error

	startReceipt runtime.StartReceipt
	startErr     error
	startCalls   int

	records []runtime.TerminalRecord
	listErr error

	instructionReceipt runtime.InstructionReceipt
	instructionErr     error
	delivered          []runtime.InstructionRequest
	listCalls          int

	stopResult  runtime.StopResult
	stopErr     error
	stopCalls   int
	stopTargets []runtime.TerminalRef
	onStop      func()

	interruptErr   error
	interruptCalls int
}

func newFakeNode(identity runtime.NodeProcessIdentity) *fakeNode {
	return &fakeNode{identity: identity}
}

func (n *fakeNode) StartOnce(ctx context.Context, req runtime.StartRequest) (runtime.StartReceipt, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.startCalls++
	return n.startReceipt, n.startErr
}

func (n *fakeNode) ListIncludingFinished(ctx context.Context, req runtime.ListRequest) ([]runtime.TerminalRecord, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.listCalls++
	if n.listErr != nil {
		return nil, n.listErr
	}
	out := make([]runtime.TerminalRecord, 0, len(n.records))
	for _, r := range n.records {
		out = append(out, r.Clone())
	}
	return out, nil
}

func (n *fakeNode) NodeIdentity(ctx context.Context) (runtime.NodeProcessIdentity, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.identity, n.identityErr
}

func (n *fakeNode) DeliverInstructionOnce(ctx context.Context, req runtime.InstructionRequest) (runtime.InstructionReceipt, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.delivered = append(n.delivered, req)
	if n.instructionErr != nil {
		return runtime.InstructionReceipt{}, n.instructionErr
	}
	out := n.instructionReceipt
	if out.Received.IsZero() {
		out.Received = time.Now().UTC()
	}
	return out, nil
}

func (n *fakeNode) setRecords(records ...runtime.TerminalRecord) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.records = records
}

func (n *fakeNode) setListErr(err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.listErr = err
}

func (n *fakeNode) deliverCount() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.delivered)
}

// fakeStop 是 StopPort 的假实现：它能记录调用、模拟节点在停止后把记录改成已结束。
type fakeStop struct {
	mu sync.Mutex

	result  runtime.StopResult
	err     error
	calls   int
	targets []runtime.TerminalRef

	interruptResult runtime.InterruptResult
	interruptErr    error
	interruptCalls  int

	beforeReturn func()
}

func (s *fakeStop) StopAndInspect(ctx context.Context, nodeID string, ref runtime.TerminalRef) (runtime.StopResult, error) {
	s.mu.Lock()
	s.calls++
	s.targets = append(s.targets, ref)
	hook := s.beforeReturn
	res, err := s.result, s.err
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	return res, err
}

func (s *fakeStop) Interrupt(ctx context.Context, nodeID string, ref runtime.TerminalRef, timeout time.Duration) (runtime.InterruptResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.interruptCalls++
	return s.interruptResult, s.interruptErr
}

func (s *fakeStop) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// fakeWorkspaces 是节点侧工作树动作的假实现：残留状态与清理结果都由测试设定。
type fakeWorkspaces struct {
	mu sync.Mutex

	status      gitops.WorktreeStatus
	residualErr error

	cleanupResult   gitops.CleanupResult
	cleanupEvidence []string
	cleanupErr      error
	cleanupCalls    int
	lastCleanup     gitops.CleanupRequest
}

func (w *fakeWorkspaces) Prepare(ctx context.Context, nodeID string, req gitops.PrepareRequest) (gitops.Prepared, []string, error) {
	return gitops.Prepared{}, nil, errors.New("fakeWorkspaces: prepare is not used in these tests")
}

func (w *fakeWorkspaces) Residual(ctx context.Context, nodeID, path string, at time.Time) (gitops.WorktreeStatus, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.residualErr != nil {
		return gitops.WorktreeStatus{}, w.residualErr
	}
	st := w.status
	if st.Path == "" {
		st.Path = path
	}
	if st.ObservedAt.IsZero() {
		st.ObservedAt = at
	}
	return st, nil
}

func (w *fakeWorkspaces) Cleanup(ctx context.Context, nodeID string, req gitops.CleanupRequest) (gitops.CleanupResult, []string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.cleanupCalls++
	w.lastCleanup = req
	if w.cleanupErr != nil {
		return gitops.CleanupResult{}, w.cleanupEvidence, w.cleanupErr
	}
	out := w.cleanupResult
	if out.CanonicalPath == "" {
		out.CanonicalPath = req.WorktreePath
	}
	if out.Branch == "" {
		out.Branch = req.Branch
	}
	return out, w.cleanupEvidence, nil
}

func (w *fakeWorkspaces) setStatus(st gitops.WorktreeStatus) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.status = st
}

func (w *fakeWorkspaces) calls() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cleanupCalls
}

// termRecord 是一条绑定到给定回执的终端记录：live 或 finished，带或不带状态上报。
func termRecord(runID string, createdMs int64, pid int, state runtime.TerminalState, reportedIdle bool) runtime.TerminalRecord {
	rec := runtime.TerminalRecord{
		Address:   fixtureTermAddr,
		Labels:    map[string]string{"luwu.run": runID},
		State:     state,
		CreatedMs: createdMs,
		Pid:       &pid,
	}
	if reportedIdle {
		rec.Reported = true
		rec.Status = &runtime.StatusReport{State: "idle"}
	}
	return rec
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// activeRun reads one run straight from the store.
func (f *testFixture) readRun(runID string) *sqlite.Run {
	f.t.Helper()
	run, err := f.store.Run(context.Background(), f.store.Read(), runID)
	if err != nil {
		f.t.Fatalf("read run %s: %v", runID, err)
	}
	return run
}

// waitFor polls cond until it is true or the deadline passes.
func waitFor(t *testing.T, within time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s after %s", what, within)
}
