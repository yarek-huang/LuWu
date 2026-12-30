package httpapi_test

// Wave 3（#96）后端测试：运行停止、工作树检查/清理、受管包在线拉取、验收读模型
// 里的可用性检查，以及两处恢复只读/前置条件的守卫。
//
// 全部走真实 HTTP 栈（会话、Origin、CSRF、幂等键、If-Match），节点是 L1 的模拟
// 运行时（internal/runtime/sim），仓库是临时目录里的一次性 Git 仓库。不启动产品
// 二进制、不连 SSH、不跑真实程序。

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/blob"
	"github.com/yarek-huang/LuWu/internal/dispatch"
	"github.com/yarek-huang/LuWu/internal/gitops"
	"github.com/yarek-huang/LuWu/internal/httpapi"
	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/terminal/simterm"
)

// ---------------------------------------------------------------------------
// Fixtures
// ---------------------------------------------------------------------------

// startRun dispatches one attempt whose receipt is acknowledged.
func (f *dispatchFixture) startRun(key string) string {
	f.t.Helper()
	preflightID, digest := f.freshPreflight(f.assignmentID)
	resp := f.dispatch(f.assignmentID, key, preflightID, digest)
	if resp.status != http.StatusAccepted {
		f.t.Fatalf("dispatch: status=%d body=%s", resp.status, resp.body)
	}
	return fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])
}

// runRevision reads the current run revision as an If-Match header value.
func (f *dispatchFixture) runRevision(runID string) string {
	f.t.Helper()
	run := f.getRun(runID)
	rev, ok := run["revision"].(float64)
	if !ok {
		f.t.Fatalf("run has no revision: %v", run)
	}
	return fmt.Sprintf(`"%d"`, int64(rev))
}

func (f *dispatchFixture) stopRun(runID, key, ifMatch, action, reason string) response {
	f.t.Helper()
	headers := f.h.writeHeaders(f.csrf, key)
	if ifMatch != "" {
		headers["If-Match"] = ifMatch
	}
	return f.h.do(http.MethodPost, "/api/v1/runs/"+runID+"/stop",
		map[string]any{"action": action, "reason": reason}, headers)
}

func (f *dispatchFixture) inspectWorktree(runID, key string) response {
	f.t.Helper()
	return f.h.do(http.MethodPost, "/api/v1/runs/"+runID+"/worktree-inspect",
		map[string]any{}, f.h.writeHeaders(f.csrf, key))
}

func (f *dispatchFixture) cleanupWorktree(runID, key, ifMatch, reason string) response {
	f.t.Helper()
	headers := f.h.writeHeaders(f.csrf, key)
	if ifMatch != "" {
		headers["If-Match"] = ifMatch
	}
	return f.h.do(http.MethodPost, "/api/v1/runs/"+runID+"/worktree-cleanup",
		map[string]any{"reason": reason}, headers)
}

// replaceService registers a different dispatch service on this fixture's store
// (the same store the HTTP entry reads), as a production wiring change would.
func (f *dispatchFixture) replaceService(opts dispatch.Options) *dispatch.Service {
	f.t.Helper()
	if opts.Store == nil {
		opts.Store = f.h.ctrl.Store()
	}
	if opts.Now == nil {
		opts.Now = f.h.clock.Now
	}
	if opts.Git == nil {
		opts.Git = gitops.Executor{}
	}
	if opts.SendTimeout == 0 {
		opts.SendTimeout = 300 * time.Millisecond
	}
	svc := dispatch.New(opts)
	httpapi.RegisterDispatch(f.h.ctrl.Store(), svc)
	f.t.Cleanup(func() { httpapi.UnregisterDispatch(f.h.ctrl.Store()) })
	return svc
}

// dispatchOnlyRuntime is a node runtime with only the three dispatch methods:
// it offers no stop capability, which is the shape of a build whose stop port
// was not wired.
type dispatchOnlyRuntime struct{}

func (dispatchOnlyRuntime) StartOnce(context.Context, runtime.StartRequest) (runtime.StartReceipt, error) {
	return runtime.StartReceipt{}, errors.New("测试替身不启动")
}

func (dispatchOnlyRuntime) ListIncludingFinished(context.Context, runtime.ListRequest) ([]runtime.TerminalRecord, error) {
	return nil, errors.New("测试替身不列终端")
}

func (dispatchOnlyRuntime) NodeIdentity(context.Context) (runtime.NodeProcessIdentity, error) {
	return runtime.NodeProcessIdentity{}, errors.New("测试替身不观测")
}

// recordingStopPort is a wired dispatch.StopPort that remembers what it saw.
type recordingStopPort struct {
	mu          sync.Mutex
	stops       int
	interrupts  int
	nodeID      string
	ref         runtime.TerminalRef
	stopErr     error
	interruptOK bool
}

var _ dispatch.StopPort = (*recordingStopPort)(nil)

func (p *recordingStopPort) StopAndInspect(_ context.Context, nodeID string, ref runtime.TerminalRef) (runtime.StopResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stops++
	p.nodeID, p.ref = nodeID, ref
	return runtime.StopResult{}, p.stopErr
}

func (p *recordingStopPort) Interrupt(_ context.Context, nodeID string, ref runtime.TerminalRef, _ time.Duration) (runtime.InterruptResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.interrupts++
	p.nodeID, p.ref = nodeID, ref
	return runtime.InterruptResult{Outcome: "interrupted", Key: "ctrl-c"}, nil
}

// failingWorkspaces is a workspace port whose Residual always fails the way a
// node that cannot be reached would.
type failingWorkspaces struct {
	residualErr error
	cleanupErr  error
}

var _ dispatch.Workspaces = failingWorkspaces{}

func (w failingWorkspaces) Prepare(context.Context, string, gitops.PrepareRequest) (gitops.Prepared, []string, error) {
	return gitops.Prepared{}, nil, w.residualErr
}

func (w failingWorkspaces) Residual(context.Context, string, string, time.Time) (gitops.WorktreeStatus, error) {
	return gitops.WorktreeStatus{}, w.residualErr
}

func (w failingWorkspaces) Cleanup(context.Context, string, gitops.CleanupRequest) (gitops.CleanupResult, []string, error) {
	return gitops.CleanupResult{}, nil, w.cleanupErr
}

// ---------------------------------------------------------------------------
// A. POST /runs/{id}/stop
// ---------------------------------------------------------------------------

// TestStopRunNeedsATrustedEndToRelease: interrupt 只把意图置为 pending；terminate
// 拿到可信结束事实并核对通过才 confirmed + released + 释放证明。同 key 重放原样
// 回放，不再碰节点；同 key 异参是 409 幂等冲突；已结束的执行幂等返回。
func TestStopRunNeedsATrustedEndToRelease(t *testing.T) {
	f := newDispatchFixture(t)
	runID := f.startRun("stop-run-1")
	if run := f.getRun(runID); fmt.Sprint(run["phase"]) != "acknowledged" {
		t.Fatalf("phase = %v, want acknowledged", run["phase"])
	}

	// interrupt 只是输入动作：回执如实说 pending，执行仍占用、没有释放证明。
	interrupt := f.stopRun(runID, "stop-interrupt", f.runRevision(runID), "interrupt", "只中断当前输入")
	if interrupt.status != http.StatusAccepted {
		t.Fatalf("interrupt: status=%d body=%s", interrupt.status, interrupt.body)
	}
	data := interrupt.data()
	if fmt.Sprint(data["run_id"]) != runID || fmt.Sprint(data["action"]) != "interrupt" {
		t.Fatalf("interrupt reply = %v", data)
	}
	if fmt.Sprint(data["state"]) != "pending" {
		t.Fatalf("interrupt state = %v, want pending", data["state"])
	}
	if released, _ := data["released"].(bool); released {
		t.Fatalf("interrupt must never release the run: %v", data)
	}
	if fmt.Sprint(data["stop_intent_id"]) == "" {
		t.Fatalf("interrupt reply has no stop_intent_id: %v", data)
	}
	if !strings.Contains(fmt.Sprint(data["detail"]), "中断") {
		t.Fatalf("interrupt detail = %v", data["detail"])
	}
	if run := f.getRun(runID); run["active"] != true {
		t.Fatalf("interrupt released the run: %v", run)
	}
	if intents := f.getRun(runID)["stop_intents"].([]any); len(intents) != 1 {
		t.Fatalf("stop intents after interrupt = %v, want 1", intents)
	}

	// terminate：节点终止并核实结束才确认、写释放证明并释放执行。
	terminateRev := f.runRevision(runID)
	terminate := f.stopRun(runID, "stop-terminate", terminateRev, "terminate", "用户确认终止")
	if terminate.status != http.StatusAccepted {
		t.Fatalf("terminate: status=%d body=%s", terminate.status, terminate.body)
	}
	data = terminate.data()
	if fmt.Sprint(data["state"]) != "confirmed" {
		t.Fatalf("terminate state = %v, want confirmed: %v", data["state"], data)
	}
	if released, _ := data["released"].(bool); !released {
		t.Fatalf("terminate did not release the run: %v", data)
	}
	if fmt.Sprint(data["action"]) != "terminate" {
		t.Fatalf("terminate action = %v", data["action"])
	}
	proofID := fmt.Sprint(data["release_proof_id"])
	if proofID == "" {
		t.Fatalf("terminate reply has no release_proof_id: %v", data)
	}
	run := f.getRun(runID)
	if run["active"] != false || fmt.Sprint(run["phase"]) != "ended" {
		t.Fatalf("run after terminate = active:%v phase:%v", run["active"], run["phase"])
	}
	if fmt.Sprint(run["release_proof_id"]) != proofID {
		t.Fatalf("run release proof = %v, want %s", run["release_proof_id"], proofID)
	}
	if intents := run["stop_intents"].([]any); len(intents) != 2 {
		t.Fatalf("stop intents after terminate = %v, want 2", intents)
	}

	// 同 key 同请求的重放：原样回放已存结果（200 + Idempotent-Replay），不再碰节点。
	replay := f.stopRun(runID, "stop-terminate", terminateRev, "terminate", "用户确认终止")
	if replay.status != http.StatusOK {
		t.Fatalf("replay: status=%d body=%s", replay.status, replay.body)
	}
	if replay.header.Get(httpapi.ReplayHeader) != "true" {
		t.Fatalf("replay header = %q", replay.header.Get(httpapi.ReplayHeader))
	}
	if fmt.Sprint(replay.data()["state"]) != "confirmed" ||
		fmt.Sprint(replay.data()["release_proof_id"]) != proofID {
		t.Fatalf("replay data = %v", replay.data())
	}
	if intents := f.getRun(runID)["stop_intents"].([]any); len(intents) != 2 {
		t.Fatalf("a replay created another stop intent: %v", intents)
	}

	// 同 key 异参：409 幂等冲突。
	conflict := f.stopRun(runID, "stop-terminate", terminateRev, "terminate", "换了原因")
	if conflict.status != http.StatusConflict || conflict.errorCode() != httpapi.CodeIdempotencyConflict {
		t.Fatalf("same key other body: status=%d body=%s", conflict.status, conflict.body)
	}

	// 已结束的执行：幂等返回，不再调用节点，released=false。
	ended := f.stopRun(runID, "stop-after-ended", f.runRevision(runID), "terminate", "再停一次")
	if ended.status != http.StatusAccepted {
		t.Fatalf("stop after ended: status=%d body=%s", ended.status, ended.body)
	}
	if released, _ := ended.data()["released"].(bool); released {
		t.Fatalf("stopping an ended run did not release anything: %v", ended.data())
	}
	if fmt.Sprint(ended.data()["state"]) != "confirmed" {
		t.Fatalf("stop after ended state = %v", ended.data()["state"])
	}
}

// TestStopRunRefusals covers the refusal matrix: 428 (no If-Match), 412 (stale
// revision), 422 (bad action / missing reason), 400 (no Idempotency-Key), 404
// (unknown run) and 409 (isolated run). None of them leaves a stop intent.
func TestStopRunRefusals(t *testing.T) {
	f := newDispatchFixture(t)
	runID := f.startRun("stop-refuse-1")
	rev := f.runRevision(runID)

	noMatch := f.stopRun(runID, "refuse-1", "", "terminate", "无修订")
	if noMatch.status != http.StatusPreconditionRequired || noMatch.errorCode() != httpapi.CodePreconditionRequired {
		t.Fatalf("missing If-Match: status=%d body=%s", noMatch.status, noMatch.body)
	}
	if noMatch.errorField("current_revision") == nil {
		t.Fatalf("missing If-Match carries no current_revision: %s", noMatch.body)
	}

	stale := f.stopRun(runID, "refuse-2", `"999"`, "terminate", "旧修订")
	if stale.status != http.StatusPreconditionFailed || stale.errorCode() != httpapi.CodeRevisionMismatch {
		t.Fatalf("stale revision: status=%d body=%s", stale.status, stale.body)
	}
	if fmt.Sprint(stale.errorField("current_revision")) == "" {
		t.Fatalf("stale revision carries no current_revision: %s", stale.body)
	}

	badAction := f.stopRun(runID, "refuse-3", rev, "kill", "不支持的动作")
	if badAction.status != http.StatusUnprocessableEntity || badAction.errorCode() != httpapi.CodeInvalidAction {
		t.Fatalf("invalid action: status=%d body=%s", badAction.status, badAction.body)
	}
	if fmt.Sprint(badAction.errorField("action")) != "kill" {
		t.Fatalf("invalid action details = %s", badAction.body)
	}

	noReason := f.stopRun(runID, "refuse-4", rev, "terminate", "   ")
	if noReason.status != http.StatusUnprocessableEntity {
		t.Fatalf("missing reason: status=%d body=%s", noReason.status, noReason.body)
	}

	noKey := f.stopRun(runID, "", rev, "terminate", "没有幂等键")
	if noKey.status != http.StatusBadRequest || noKey.errorCode() != httpapi.CodeIdempotencyKeyRequired {
		t.Fatalf("missing key: status=%d body=%s", noKey.status, noKey.body)
	}

	missing := f.stopRun("run-missing", "refuse-5", `"1"`, "terminate", "不存在")
	if missing.status != http.StatusNotFound {
		t.Fatalf("unknown run: status=%d body=%s", missing.status, missing.body)
	}

	isolated := f.h.do(http.MethodPost, "/api/v1/runs/"+runID+"/isolations",
		map[string]any{"reason": "无法核清原进程", "risk_acknowledged": true},
		f.h.writeHeaders(f.csrf, "stop-refuse-iso"))
	if isolated.status != http.StatusCreated {
		t.Fatalf("isolate: status=%d body=%s", isolated.status, isolated.body)
	}
	refused := f.stopRun(runID, "refuse-6", f.runRevision(runID), "terminate", "隔离后停止")
	if refused.status != http.StatusConflict || refused.errorCode() != httpapi.CodeConflict {
		t.Fatalf("isolated run stop: status=%d body=%s", refused.status, refused.body)
	}

	if intents := f.getRun(runID)["stop_intents"].([]any); len(intents) != 0 {
		t.Fatalf("a refused stop request left stop intents: %v", intents)
	}
}

// TestStopRunWithoutAWiredPortStaysPending: 运行时没有接线停止动作时如实 pending
// 并说明原因，执行保持 active；绝不把“请求已记录”当停止事实。
func TestStopRunWithoutAWiredPortStaysPending(t *testing.T) {
	f := newDispatchFixture(t)
	runID := f.startRun("stop-no-port-1")

	f.replaceService(dispatch.Options{
		Blobs: f.blobs,
		Ports: runtime.DispatchPortsFunc(func(runtime.NodeID) (runtime.DispatchRuntime, bool) {
			return dispatchOnlyRuntime{}, true
		}),
	})

	resp := f.stopRun(runID, "no-port-1", f.runRevision(runID), "terminate", "停掉它")
	if resp.status != http.StatusAccepted {
		t.Fatalf("stop without port: status=%d body=%s", resp.status, resp.body)
	}
	data := resp.data()
	if fmt.Sprint(data["state"]) != "pending" {
		t.Fatalf("state = %v, want pending", data["state"])
	}
	if released, _ := data["released"].(bool); released {
		t.Fatalf("released without a stop fact: %v", data)
	}
	if !strings.Contains(fmt.Sprint(data["detail"]), "没有接线停止动作") {
		t.Fatalf("detail = %v", data["detail"])
	}
	run := f.getRun(runID)
	if run["active"] != true {
		t.Fatalf("run released without a stop fact: %v", run)
	}
	intents := run["stop_intents"].([]any)
	if len(intents) != 1 || fmt.Sprint(intents[0].(map[string]any)["state"]) != "pending" {
		t.Fatalf("stop intents = %v", intents)
	}
}

// TestStopRunUsesTheWiredStopPort: 接了端口就走端口（terminate → StopAndInspect，
// interrupt → Interrupt），调用目标就是这次执行绑定的节点与终端。
func TestStopRunUsesTheWiredStopPort(t *testing.T) {
	f := newDispatchFixture(t)
	runID := f.startRun("stop-port-1")
	port := &recordingStopPort{stopErr: errors.New("节点回执丢失")}
	f.replaceService(dispatch.Options{Blobs: f.blobs, Stop: port})

	terminate := f.stopRun(runID, "port-1", f.runRevision(runID), "terminate", "终止进程")
	if terminate.status != http.StatusAccepted {
		t.Fatalf("terminate: status=%d body=%s", terminate.status, terminate.body)
	}
	if fmt.Sprint(terminate.data()["state"]) != "pending" {
		t.Fatalf("state = %v, want pending", terminate.data()["state"])
	}
	if !strings.Contains(fmt.Sprint(terminate.data()["detail"]), "终止请求未取得节点回执") {
		t.Fatalf("detail = %v", terminate.data()["detail"])
	}
	port.mu.Lock()
	stops, interruptCount, nodeID, ref := port.stops, port.interrupts, port.nodeID, port.ref
	port.mu.Unlock()
	if stops != 1 || interruptCount != 0 {
		t.Fatalf("stop calls = %d, interrupt calls = %d", stops, interruptCount)
	}
	if nodeID != f.nodeID || ref.Address == "" {
		t.Fatalf("stop target = node %q ref %+v", nodeID, ref)
	}

	interrupt := f.stopRun(runID, "port-2", f.runRevision(runID), "interrupt", "中断输入")
	if interrupt.status != http.StatusAccepted {
		t.Fatalf("interrupt: status=%d body=%s", interrupt.status, interrupt.body)
	}
	if !strings.Contains(fmt.Sprint(interrupt.data()["detail"]), "中断请求已发出") {
		t.Fatalf("detail = %v", interrupt.data()["detail"])
	}
	port.mu.Lock()
	stops, interruptCount = port.stops, port.interrupts
	port.mu.Unlock()
	if stops != 1 || interruptCount != 1 {
		t.Fatalf("stop calls = %d, interrupt calls = %d", stops, interruptCount)
	}
}

// ---------------------------------------------------------------------------
// B / C. worktree-inspect & worktree-cleanup
// ---------------------------------------------------------------------------

// TestInspectWorktreeReportsLiveState: 检查只报告现场——路径、分支、HEAD、脏条目
// 与清理标记；客户端统一为 POST 带 Idempotency-Key 也必须被接受（忽略）。
func TestInspectWorktreeReportsLiveState(t *testing.T) {
	f := newDispatchFixture(t)
	runID := f.startRun("inspect-1")
	run := f.getRun(runID)
	worktree := run["worktree"].(map[string]any)
	path := fmt.Sprint(worktree["canonical_path"])
	branch := fmt.Sprint(worktree["branch"])

	resp := f.inspectWorktree(runID, "inspect-key-1")
	if resp.status != http.StatusOK {
		t.Fatalf("inspect: status=%d body=%s", resp.status, resp.body)
	}
	if fmt.Sprint(resp.data()["run_id"]) != runID {
		t.Fatalf("run_id = %v", resp.data()["run_id"])
	}
	wt, ok := resp.data()["worktree"].(map[string]any)
	if !ok {
		t.Fatalf("no worktree in %s", resp.body)
	}
	if fmt.Sprint(wt["canonical_path"]) != path || fmt.Sprint(wt["branch"]) != branch {
		t.Fatalf("worktree = %v, want path %s branch %s", wt, path, branch)
	}
	if fmt.Sprint(wt["head_oid"]) == "" || fmt.Sprint(wt["head_algorithm"]) != "sha1" {
		t.Fatalf("head = %v / %v", wt["head_oid"], wt["head_algorithm"])
	}
	if fmt.Sprint(wt["head_subject"]) == "" {
		t.Fatalf("head_subject is empty: %v", wt)
	}
	if dirty, _ := wt["dirty"].(bool); dirty {
		t.Fatalf("fresh worktree reported dirty: %v", wt)
	}
	if entries, ok := wt["entries"].([]any); !ok || len(entries) != 0 {
		t.Fatalf("fresh worktree entries = %v", wt["entries"])
	}
	if checked, _ := wt["checked"].(bool); !checked {
		t.Fatalf("checked = %v, want true", wt["checked"])
	}
	if observed, _ := wt["observed_at"].(float64); observed <= 0 {
		t.Fatalf("observed_at = %v", wt["observed_at"])
	}
	if fmt.Sprint(wt["state"]) != "prepared" {
		t.Fatalf("state = %v, want prepared", wt["state"])
	}
	if cleaned, _ := wt["cleaned"].(bool); cleaned {
		t.Fatalf("fresh worktree reported cleaned: %v", wt)
	}
	if _, present := wt["cleaned_at"]; present {
		t.Fatalf("fresh worktree carries cleaned_at: %v", wt)
	}

	// 空请求体也被接受：POST 没有输入字段，空体等同于 {}。
	empty := f.h.do(http.MethodPost, "/api/v1/runs/"+runID+"/worktree-inspect", nil, f.h.writeHeaders(f.csrf, ""))
	if empty.status != http.StatusOK {
		t.Fatalf("inspect with empty body: status=%d body=%s", empty.status, empty.body)
	}

	// 写一个未跟踪文件：检查如实报告 dirty 与条目。
	if err := os.WriteFile(filepath.Join(path, "wip.txt"), []byte("未提交的改动\n"), 0o644); err != nil {
		t.Fatalf("write wip: %v", err)
	}
	dirtyResp := f.inspectWorktree(runID, "inspect-key-2")
	if dirtyResp.status != http.StatusOK {
		t.Fatalf("inspect dirty: status=%d body=%s", dirtyResp.status, dirtyResp.body)
	}
	wt = dirtyResp.data()["worktree"].(map[string]any)
	if dirty, _ := wt["dirty"].(bool); !dirty {
		t.Fatalf("dirty worktree not reported: %v", wt)
	}
	if entries := stringList(wt["entries"]); !containsAll(entries, "?? wip.txt") {
		t.Fatalf("entries = %v, want the untracked file", entries)
	}

	// 不存在的执行 → 404。
	missing := f.inspectWorktree("run-missing", "inspect-key-3")
	if missing.status != http.StatusNotFound {
		t.Fatalf("inspect unknown run: status=%d body=%s", missing.status, missing.body)
	}
}

// TestCleanupWorktreeRequiresAReleasedRunAndCleanTree: 活跃 → 409；脏 → 409 并列出
// 脏条目；干净且已结束 → 200，真的删目录与未产生提交的分支；再清理一次幂等。
func TestCleanupWorktreeRequiresAReleasedRunAndCleanTree(t *testing.T) {
	f := newDispatchFixture(t)
	runID := f.startRun("cleanup-1")
	worktree := f.getRun(runID)["worktree"].(map[string]any)
	path := fmt.Sprint(worktree["canonical_path"])
	branch := fmt.Sprint(worktree["branch"])

	// 运行仍活跃：409，错误里给出阶段与活跃状态，现场保留。
	active := f.cleanupWorktree(runID, "cleanup-active", f.runRevision(runID), "清理活跃执行的工作树")
	if active.status != http.StatusConflict || active.errorCode() != httpapi.CodeConflict {
		t.Fatalf("cleanup active: status=%d body=%s", active.status, active.body)
	}
	if fmt.Sprint(active.errorField("phase")) != "acknowledged" {
		t.Fatalf("cleanup active phase = %v: %s", active.errorField("phase"), active.body)
	}
	if on, _ := active.errorField("active").(bool); !on {
		t.Fatalf("cleanup active did not say active: %s", active.body)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("a refused cleanup removed the worktree: %v", err)
	}

	// 结束执行并核对：可信结束 → 释放。
	term, ok := f.simTerminal()
	if !ok {
		t.Fatal("simulated node has no terminal record")
	}
	f.core.Finish(term.Address, "exited", 0)
	f.h.clock.Advance(time.Second)
	rec := f.reconcile(runID, "cleanup-reconcile", nil)
	if got := rec.data()["reconciliation"].(map[string]any); fmt.Sprint(got["action"]) != "proven_ended" {
		t.Fatalf("reconcile = %v, want proven_ended", got)
	}

	// 修订不符 → 412；缺 If-Match → 428；缺幂等键 → 400。
	stale := f.cleanupWorktree(runID, "cleanup-stale", `"999"`, "旧修订")
	if stale.status != http.StatusPreconditionFailed || stale.errorCode() != httpapi.CodeRevisionMismatch {
		t.Fatalf("stale cleanup: status=%d body=%s", stale.status, stale.body)
	}
	noMatch := f.cleanupWorktree(runID, "cleanup-nomatch", "", "无修订")
	if noMatch.status != http.StatusPreconditionRequired || noMatch.errorCode() != httpapi.CodePreconditionRequired {
		t.Fatalf("cleanup without If-Match: status=%d body=%s", noMatch.status, noMatch.body)
	}
	noKey := f.cleanupWorktree(runID, "", f.runRevision(runID), "无幂等键")
	if noKey.status != http.StatusBadRequest || noKey.errorCode() != httpapi.CodeIdempotencyKeyRequired {
		t.Fatalf("cleanup without key: status=%d body=%s", noKey.status, noKey.body)
	}

	// 脏工作树：409，dirty_entries 列出条目，现场保留，不置 cleaned_at。
	if err := os.WriteFile(filepath.Join(path, "wip.txt"), []byte("未提交的改动\n"), 0o644); err != nil {
		t.Fatalf("write wip: %v", err)
	}
	dirty := f.cleanupWorktree(runID, "cleanup-dirty", f.runRevision(runID), "清理前未核对")
	if dirty.status != http.StatusConflict || dirty.errorCode() != httpapi.CodeConflict {
		t.Fatalf("cleanup dirty: status=%d body=%s", dirty.status, dirty.body)
	}
	if entries := stringList(dirty.errorField("dirty_entries")); !containsAll(entries, "?? wip.txt") {
		t.Fatalf("dirty_entries = %v: %s", entries, dirty.body)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("a dirty refusal removed the worktree: %v", err)
	}
	store := f.h.ctrl.Store()
	wt, err := store.WorktreeForRun(context.Background(), store.Read(), runID)
	if err != nil {
		t.Fatalf("read worktree: %v", err)
	}
	if wt.CleanedAt != nil {
		t.Fatalf("a dirty refusal marked the worktree cleaned: %d", *wt.CleanedAt)
	}
	if wt.CleanupDetail == "" {
		t.Fatal("a dirty refusal recorded no cleanup detail")
	}

	// 清除现场后再清理：200，目录与分支都真的没了。
	if err := os.Remove(filepath.Join(path, "wip.txt")); err != nil {
		t.Fatalf("remove wip: %v", err)
	}
	cleaned := f.cleanupWorktree(runID, "cleanup-ok", f.runRevision(runID), "现场已核对后清理")
	if cleaned.status != http.StatusOK {
		t.Fatalf("cleanup: status=%d body=%s", cleaned.status, cleaned.body)
	}
	data := cleaned.data()
	if ok, _ := data["cleaned"].(bool); !ok {
		t.Fatalf("cleaned = %v, want true: %s", data["cleaned"], cleaned.body)
	}
	if fmt.Sprint(data["run_id"]) != runID || fmt.Sprint(data["canonical_path"]) != path {
		t.Fatalf("cleanup reply = %v", data)
	}
	if fmt.Sprint(data["branch"]) != branch {
		t.Fatalf("cleanup branch = %v, want %s", data["branch"], branch)
	}
	if fmt.Sprint(data["head_oid"]) == "" {
		t.Fatalf("cleanup reply has no head_oid: %v", data)
	}
	if !strings.Contains(fmt.Sprint(data["detail"]), "安全清理完成") {
		t.Fatalf("cleanup detail = %v", data["detail"])
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("worktree directory still exists: %v", err)
	}
	if refs := gitIn(t, f.repoPath, "show-ref", "--heads"); strings.Contains(refs, "refs/heads/"+branch) {
		t.Fatalf("the attempt branch was not deleted:\n%s", refs)
	}
	wt, err = store.WorktreeForRun(context.Background(), store.Read(), runID)
	if err != nil {
		t.Fatalf("read worktree: %v", err)
	}
	if wt.CleanedAt == nil {
		t.Fatal("a successful cleanup did not set cleaned_at")
	}

	// 再次清理：幂等返回记录里的结论，不再碰节点。
	again := f.cleanupWorktree(runID, "cleanup-again", f.runRevision(runID), "再清理一次")
	if again.status != http.StatusOK {
		t.Fatalf("second cleanup: status=%d body=%s", again.status, again.body)
	}
	if ok, _ := again.data()["cleaned"].(bool); !ok || fmt.Sprint(again.data()["canonical_path"]) != path {
		t.Fatalf("second cleanup = %v", again.data())
	}

	// 同 key 重放：200 + Idempotent-Replay，结果一样。
	replay := f.cleanupWorktree(runID, "cleanup-ok", f.runRevision(runID), "现场已核对后清理")
	if replay.status != http.StatusOK || replay.header.Get(httpapi.ReplayHeader) != "true" {
		t.Fatalf("cleanup replay: status=%d headers=%v body=%s", replay.status, replay.header, replay.body)
	}
	if ok, _ := replay.data()["cleaned"].(bool); !ok {
		t.Fatalf("cleanup replay data = %v", replay.data())
	}
}

// TestWorktreeInspectReportsCleanedAndMapsNodeFailures: 清理后检查报告 cleaned，
// 节点不可达是 503，清理时节点核验失败是 409。
func TestWorktreeInspectReportsCleanedAndMapsNodeFailures(t *testing.T) {
	t.Run("inspect after cleanup reports cleaned", func(t *testing.T) {
		f := newDispatchFixture(t)
		runID := f.startRun("inspect-cleaned-1")
		path := fmt.Sprint(f.getRun(runID)["worktree"].(map[string]any)["canonical_path"])
		term, _ := f.simTerminal()
		f.core.Finish(term.Address, "exited", 0)
		f.h.clock.Advance(time.Second)
		if got := f.reconcile(runID, "inspect-cleaned-reconcile", nil).data()["reconciliation"].(map[string]any); fmt.Sprint(got["action"]) != "proven_ended" {
			t.Fatalf("reconcile = %v", got)
		}
		if resp := f.cleanupWorktree(runID, "inspect-cleaned-cleanup", f.runRevision(runID), "清理"); resp.status != http.StatusOK {
			t.Fatalf("cleanup: status=%d body=%s", resp.status, resp.body)
		}
		resp := f.inspectWorktree(runID, "inspect-cleaned-key")
		if resp.status != http.StatusOK {
			t.Fatalf("inspect: status=%d body=%s", resp.status, resp.body)
		}
		wt := resp.data()["worktree"].(map[string]any)
		// 目录已经移除：按清理记录回报告，cleaned=true 且 cleaned_at 有值；这次没有
		// 观测到新现场，checked=false，也不把缺失的目录读成干净或脏。
		if fmt.Sprint(wt["canonical_path"]) != path {
			t.Fatalf("canonical_path = %v, want %s", wt["canonical_path"], path)
		}
		if cleaned, _ := wt["cleaned"].(bool); !cleaned {
			t.Fatalf("cleaned = %v, want true", wt["cleaned"])
		}
		if wt["cleaned_at"] == nil {
			t.Fatalf("cleaned_at missing: %v", wt)
		}
		if checked, _ := wt["checked"].(bool); checked {
			t.Fatalf("checked = %v, want false for a removed worktree", wt["checked"])
		}
	})

	t.Run("inspect reports node unreachable as 503", func(t *testing.T) {
		f := newDispatchFixture(t)
		runID := f.startRun("inspect-unreachable-1")
		f.replaceService(dispatch.Options{
			Blobs: f.blobs,
			Workspaces: failingWorkspaces{residualErr: &runtime.Error{
				Kind: runtime.ErrUnreachable, Message: "node down",
			}},
		})
		resp := f.inspectWorktree(runID, "inspect-unreachable-key")
		if resp.status != http.StatusServiceUnavailable || resp.errorCode() != httpapi.CodeCapabilityUnavailable {
			t.Fatalf("inspect unreachable: status=%d body=%s", resp.status, resp.body)
		}
	})

	t.Run("cleanup reports an unverified worktree as 409", func(t *testing.T) {
		f := newDispatchFixture(t)
		runID := f.startRun("cleanup-verify-1")
		term, _ := f.simTerminal()
		f.core.Finish(term.Address, "exited", 0)
		f.h.clock.Advance(time.Second)
		if got := f.reconcile(runID, "cleanup-verify-reconcile", nil).data()["reconciliation"].(map[string]any); fmt.Sprint(got["action"]) != "proven_ended" {
			t.Fatalf("reconcile = %v", got)
		}
		f.replaceService(dispatch.Options{
			Blobs: f.blobs,
			Workspaces: failingWorkspaces{
				residualErr: fmt.Errorf("%w: worktree ownership mismatch", gitops.ErrVerificationFailed),
			},
		})
		resp := f.cleanupWorktree(runID, "cleanup-verify-key", f.runRevision(runID), "清理")
		if resp.status != http.StatusConflict || resp.errorCode() != httpapi.CodeConflict {
			t.Fatalf("cleanup unverified: status=%d body=%s", resp.status, resp.body)
		}
		if fmt.Sprint(resp.errorField("reason")) == "" {
			t.Fatalf("cleanup unverified has no reason detail: %s", resp.body)
		}
	})
}

// ---------------------------------------------------------------------------
// D. POST /managed-nodes/packages/fetch
// ---------------------------------------------------------------------------

// stageManagedPackage writes a hand-staged package (the shape an operator would
// have copied in) and returns its SHA-256.
func stageManagedPackage(t *testing.T, dir, arch, name, version string, content []byte) string {
	t.Helper()
	pkgDir := filepath.Join(dir, "packages", "linux-"+arch)
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatalf("mkdir package dir: %v", err)
	}
	sum := sha256.Sum256(content)
	digest := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(pkgDir, name), content, 0o644); err != nil {
		t.Fatalf("write package: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, name+".version"), []byte(version+"\n"), 0o644); err != nil {
		t.Fatalf("write .version: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, name+".sha256"), []byte(digest+"  "+name+"\n"), 0o644); err != nil {
		t.Fatalf("write .sha256: %v", err)
	}
	return digest
}

func fetchBody(name, arch, version, url, digest string) map[string]any {
	return map[string]any{
		"name": name, "arch": arch, "version": version, "url": url, "sha256": digest,
	}
}

// TestFetchManagedPackageValidationAndReuse: 参数问题 422（带 field），受管层未
// 装配 503；已有同摘要的包直接复用（reused=true）不下载；同 key 重放回放。
func TestFetchManagedPackageValidationAndReuse(t *testing.T) {
	// 受管层未装配：503，什么也不下载。
	off := newHarness(t, nil)
	offCSRF := off.mustBootstrap()
	offResp := off.do(http.MethodPost, "/api/v1/managed-nodes/packages/fetch",
		fetchBody("codex", "amd64", "1.2.3", "https://example.invalid/codex", strings.Repeat("a", 64)),
		off.writeHeaders(offCSRF, "fetch-off-1"))
	if offResp.status != http.StatusServiceUnavailable || offResp.errorCode() != httpapi.CodeProvisionUnavailable {
		t.Fatalf("fetch without managed layer: status=%d body=%s", offResp.status, offResp.body)
	}

	s := newManagedTestSetup(t)
	digest := stageManagedPackage(t, s.dir, "amd64", "codex", "1.2.3", []byte("#!/bin/sh\necho codex\n"))
	url := "https://example.invalid/codex-1.2.3"

	// 缺幂等键 → 400，且什么也不做。
	noKey := s.h.do(http.MethodPost, "/api/v1/managed-nodes/packages/fetch",
		fetchBody("codex", "amd64", "1.2.3", url, digest), s.h.writeHeaders(s.csrf, ""))
	if noKey.status != http.StatusBadRequest || noKey.errorCode() != httpapi.CodeIdempotencyKeyRequired {
		t.Fatalf("fetch without key: status=%d body=%s", noKey.status, noKey.body)
	}

	// 参数不合法 → 422，并指出字段。
	badName := s.h.do(http.MethodPost, "/api/v1/managed-nodes/packages/fetch",
		fetchBody("nope", "amd64", "1.2.3", url, digest), s.h.writeHeaders(s.csrf, "fetch-bad-1"))
	if badName.status != http.StatusUnprocessableEntity || badName.errorCode() != httpapi.CodeInvalidBody ||
		fmt.Sprint(badName.errorField("field")) != "name" {
		t.Fatalf("bad name: status=%d body=%s", badName.status, badName.body)
	}
	badURL := s.h.do(http.MethodPost, "/api/v1/managed-nodes/packages/fetch",
		fetchBody("codex", "amd64", "1.2.3", "http://example.invalid/codex", digest),
		s.h.writeHeaders(s.csrf, "fetch-bad-2"))
	if badURL.status != http.StatusUnprocessableEntity || fmt.Sprint(badURL.errorField("field")) != "url" {
		t.Fatalf("bad url: status=%d body=%s", badURL.status, badURL.body)
	}
	badDigest := s.h.do(http.MethodPost, "/api/v1/managed-nodes/packages/fetch",
		fetchBody("codex", "amd64", "1.2.3", url, "zz"), s.h.writeHeaders(s.csrf, "fetch-bad-3"))
	if badDigest.status != http.StatusUnprocessableEntity || fmt.Sprint(badDigest.errorField("field")) != "sha256" {
		t.Fatalf("bad digest: status=%d body=%s", badDigest.status, badDigest.body)
	}

	// 已有同版本同摘要的包：直接复用，不下载。
	reused := s.h.do(http.MethodPost, "/api/v1/managed-nodes/packages/fetch",
		fetchBody("codex", "amd64", "1.2.3", url, digest), s.h.writeHeaders(s.csrf, "fetch-reuse-1"))
	if reused.status != http.StatusOK {
		t.Fatalf("fetch reuse: status=%d body=%s", reused.status, reused.body)
	}
	data := reused.data()
	if ok, _ := data["reused"].(bool); !ok {
		t.Fatalf("reused = %v, want true: %s", data["reused"], reused.body)
	}
	pkg, ok := data["package"].(map[string]any)
	if !ok || fmt.Sprint(pkg["name"]) != "codex" || fmt.Sprint(pkg["version"]) != "1.2.3" ||
		fmt.Sprint(pkg["sha256"]) != digest {
		t.Fatalf("package = %v", data["package"])
	}
	if available, _ := pkg["available"].(bool); !available {
		t.Fatalf("package not available: %v", pkg)
	}
	if _, present := data["source_url"]; !present {
		t.Fatalf("reply carries no source_url: %s", reused.body)
	}
	if _, present := data["fetched_at"]; !present {
		t.Fatalf("reply carries no fetched_at: %s", reused.body)
	}

	// 同 key 重放：200 + Idempotent-Replay，内容一致。
	replay := s.h.do(http.MethodPost, "/api/v1/managed-nodes/packages/fetch",
		fetchBody("codex", "amd64", "1.2.3", url, digest), s.h.writeHeaders(s.csrf, "fetch-reuse-1"))
	if replay.status != http.StatusOK || replay.header.Get(httpapi.ReplayHeader) != "true" {
		t.Fatalf("fetch replay: status=%d headers=%v body=%s", replay.status, replay.header, replay.body)
	}
	if ok, _ := replay.data()["reused"].(bool); !ok {
		t.Fatalf("fetch replay data = %v", replay.data())
	}

	// GET /managed-nodes 的 packages 仍是对象数组，形状不变。
	view := s.managedView()
	packages, ok := view["packages"].([]any)
	if !ok || len(packages) == 0 {
		t.Fatalf("packages is not an object list: %s", view)
	}
	if _, ok := packages[0].(map[string]any); !ok {
		t.Fatalf("packages element is not an object: %v", packages[0])
	}
}

// TestFetchManagedPackageMapsDownloadAndLocalFailures: 下载失败 502，受管包目录
// 不可用（符号链接）500。
func TestFetchManagedPackageMapsDownloadAndLocalFailures(t *testing.T) {
	s := newManagedTestSetup(t)
	digest := strings.Repeat("a", 64)

	// 不可达的 HTTPS 地址：下载失败 502，可重试。
	down := s.h.do(http.MethodPost, "/api/v1/managed-nodes/packages/fetch",
		fetchBody("codex", "amd64", "1.2.3", "https://127.0.0.1:1/codex", digest),
		s.h.writeHeaders(s.csrf, "fetch-down-1"))
	if down.status != http.StatusBadGateway || down.errorCode() != httpapi.CodePackageFetchFailed {
		t.Fatalf("download failure: status=%d body=%s", down.status, down.body)
	}
	if retryable, _ := down.json["error"].(map[string]any)["retryable"].(bool); !retryable {
		t.Fatalf("download failure should be retryable: %s", down.body)
	}

	// 受管包目录是符号链接：本地目录错误 500。
	s2 := newManagedTestSetup(t)
	if err := os.Symlink(t.TempDir(), filepath.Join(s2.dir, "packages")); err != nil {
		t.Fatalf("symlink packages: %v", err)
	}
	local := s2.h.do(http.MethodPost, "/api/v1/managed-nodes/packages/fetch",
		fetchBody("codex", "amd64", "1.2.3", "https://example.invalid/codex", digest),
		s2.h.writeHeaders(s2.csrf, "fetch-local-1"))
	if local.status != http.StatusInternalServerError || local.errorCode() != httpapi.CodeInternal {
		t.Fatalf("local dir failure: status=%d body=%s", local.status, local.body)
	}
}

// ---------------------------------------------------------------------------
// E. GET /tasks/{id}/acceptance-review 的 availability_checks
// ---------------------------------------------------------------------------

// TestAcceptanceReviewCarriesAvailabilityChecks: 任务相关（交付或候选）的可用性
// 检查列在响应 data 顶层 availability_checks，与 POST 回执同形；无则空数组；
// 别的任务的检查不会混进来。
func TestAcceptanceReviewCarriesAvailabilityChecks(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()
	seed := h.seedProject(probe, csrf, []string{"backend"})
	taskID, _ := h.mustTaskItems(csrf, seed.projectID, "可用性检查", []map[string]any{
		{"stable_key": "unit", "text": "后端单测通过", "verification_method": "automated_test",
			"input_kind": "code", "required_repos": []string{seed.repoIDs["backend"]}},
	})
	bindingID := h.bindingIDOf(csrf, seed.projectID, seed.repoIDs["backend"])
	assignmentID := h.mustCreateAssignment(csrf, taskID, seed.botID, bindingID, nil)
	deliveryID := h.mustCreateDelivery(csrf, assignmentID, seed.repoIDs["backend"], oidBackend1, "后端交付 B1")

	// 还没有检查：空数组，不是缺字段也不是 null。
	before := h.acceptanceView(csrf, taskID)
	checks, ok := before["availability_checks"].([]any)
	if !ok || len(checks) != 0 {
		t.Fatalf("availability_checks before any check = %v (present=%v)", before["availability_checks"], ok)
	}

	// 交付上的节点观测。
	created := h.do(http.MethodPost, "/api/v1/deliveries/"+deliveryID+"/availability-checks", map[string]any{
		"target_node_id": seed.nodeID, "commit_algorithm": "sha1", "commit_oid": oidBackend1,
		"method": "node_git_cat_file", "source": "node_observed", "result": "available",
		"proof_ref": "sim:git-cat-file", "location_revision": "rev-1",
	}, h.writeHeaders(csrf, "avail-review-1"))
	if created.status != http.StatusCreated {
		t.Fatalf("delivery availability: status=%d body=%s", created.status, created.body)
	}
	check := created.data()["availability_check"].(map[string]any)
	checkID := fmt.Sprint(check["id"])
	if proves, _ := check["proves_availability"].(bool); !proves {
		t.Fatalf("node observation must prove availability: %v", check)
	}

	// 候选上的节点观测：先复核交付，再建候选集。
	if resp := h.mustReviewDelivery(csrf, deliveryID, "pass", "交付核对通过"); resp.status != http.StatusCreated {
		t.Fatalf("review delivery: status=%d body=%s", resp.status, resp.body)
	}
	set := h.mustCandidateSet(csrf, taskID, h.taskRevisionOf(csrf, taskID), []map[string]any{
		h.mustCandidateSetEntry(seed.repoIDs["backend"], oidBackend1, "direct_delivery",
			[]map[string]any{{"delivery_id": deliveryID, "adoption": "full"}}),
	}, "候选")
	candidateID := candidateIDOf(t, set, seed.repoIDs["backend"])
	h.mustCandidateAvailable(csrf, candidateID, seed.nodeID, oidBackend1)

	after := h.acceptanceView(csrf, taskID)
	checks, ok = after["availability_checks"].([]any)
	if !ok || len(checks) != 2 {
		t.Fatalf("availability_checks = %v, want 2 entries", after["availability_checks"])
	}
	var deliveryCheck, candidateCheck map[string]any
	for _, raw := range checks {
		m := raw.(map[string]any)
		if fmt.Sprint(m["id"]) == checkID {
			deliveryCheck = m
		}
		if fmt.Sprint(m["candidate_id"]) == candidateID {
			candidateCheck = m
		}
	}
	if deliveryCheck == nil || candidateCheck == nil {
		t.Fatalf("availability_checks = %v", checks)
	}
	for _, field := range []string{"id", "target_node_id", "commit_algorithm", "commit_oid", "method", "result", "source", "checked_at", "proves_availability"} {
		if _, ok := deliveryCheck[field]; !ok {
			t.Fatalf("delivery check has no %s: %v", field, deliveryCheck)
		}
	}
	if fmt.Sprint(deliveryCheck["delivery_id"]) != deliveryID {
		t.Fatalf("delivery check delivery_id = %v", deliveryCheck["delivery_id"])
	}
	if _, ok := deliveryCheck["candidate_id"]; ok {
		t.Fatalf("delivery check carries candidate_id: %v", deliveryCheck)
	}
	if fmt.Sprint(candidateCheck["candidate_id"]) != candidateID {
		t.Fatalf("candidate check candidate_id = %v", candidateCheck["candidate_id"])
	}
	if _, ok := candidateCheck["delivery_id"]; ok {
		t.Fatalf("candidate check carries delivery_id: %v", candidateCheck)
	}
	if proves, _ := candidateCheck["proves_availability"].(bool); !proves {
		t.Fatalf("candidate check = %v", candidateCheck)
	}
	if fmt.Sprint(deliveryCheck["result"]) != "available" || fmt.Sprint(deliveryCheck["source"]) != "node_observed" {
		t.Fatalf("delivery check = %v", deliveryCheck)
	}

	// 另一个任务不带这任务的检查。
	otherTask := h.taskWithItems(csrf, seed.projectID, "另一任务", []map[string]any{
		{"stable_key": "other", "text": "别的验收项", "verification_method": "automated_test", "input_kind": "code"},
	})
	other := h.acceptanceView(csrf, otherTask)
	otherChecks, ok := other["availability_checks"].([]any)
	if !ok || len(otherChecks) != 0 {
		t.Fatalf("another task's availability_checks = %v", other["availability_checks"])
	}
}

// ---------------------------------------------------------------------------
// F1. PATCH /assignments/{id} 省略 prerequisites 保留既有前置条件
// ---------------------------------------------------------------------------

// TestPatchAssignmentWithoutPrerequisitesKeepsThem: 只改目标的 PATCH 不该静默
// 丢掉前置条件；只有显式传 [] 才清空。
func TestPatchAssignmentWithoutPrerequisitesKeepsThem(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()
	seed := h.seedProject(probe, csrf, []string{"backend"})
	taskID := h.mustCreateTask(csrf, seed.projectID, "前置条件", []map[string]any{
		{"stable_key": "unit", "text": "后端单测通过", "verification_method": "automated_test", "input_kind": "code"},
	})
	bindingID := h.bindingIDOf(csrf, seed.projectID, seed.repoIDs["backend"])
	upstream := h.mustCreateAssignment(csrf, taskID, seed.botID, bindingID, nil)
	assignment := h.mustCreateAssignment(csrf, taskID, seed.botID, bindingID, nil)

	patch := func(revision int, body map[string]any, key string) response {
		t.Helper()
		headers := h.writeHeaders(csrf, key)
		headers["If-Match"] = fmt.Sprintf(`"%d"`, revision)
		return h.do(http.MethodPatch, "/api/v1/assignments/"+assignment, body, headers)
	}
	prereqsOf := func(resp response) []any {
		t.Helper()
		view, ok := resp.data()["assignment"].(map[string]any)
		if !ok {
			t.Fatalf("response has no assignment: %s", resp.body)
		}
		raw, _ := view["prerequisites"].([]any)
		return raw
	}

	// 第一次：显式给出前置条件。
	withPrereq := patch(1, map[string]any{
		"goal": "改目标并加依赖", "reason": "加依赖",
		"prerequisites": []map[string]any{{"kind": "upstream_delivered", "upstream_assignment_id": upstream}},
	}, "asg-patch-1")
	if withPrereq.status != http.StatusOK {
		t.Fatalf("patch with prerequisites: status=%d body=%s", withPrereq.status, withPrereq.body)
	}
	if got := prereqsOf(withPrereq); len(got) != 1 {
		t.Fatalf("prerequisites = %v, want 1", got)
	}

	// 第二次：省略 prerequisites，只改目标 —— 前置条件必须保留。
	kept := patch(2, map[string]any{"goal": "只改目标", "reason": "只改目标"}, "asg-patch-2")
	if kept.status != http.StatusOK {
		t.Fatalf("patch without prerequisites: status=%d body=%s", kept.status, kept.body)
	}
	got := prereqsOf(kept)
	if len(got) != 1 {
		t.Fatalf("omitting prerequisites cleared them: %v", got)
	}
	entry := got[0].(map[string]any)
	if fmt.Sprint(entry["kind"]) != "upstream_delivered" || fmt.Sprint(entry["upstream_assignment_id"]) != upstream {
		t.Fatalf("kept prerequisite = %v", entry)
	}

	// 第三次：显式 [] —— 清空。
	cleared := patch(3, map[string]any{"goal": "清空依赖", "reason": "撤销依赖", "prerequisites": []map[string]any{}}, "asg-patch-3")
	if cleared.status != http.StatusOK {
		t.Fatalf("patch clearing prerequisites: status=%d body=%s", cleared.status, cleared.body)
	}
	if got := prereqsOf(cleared); len(got) != 0 {
		t.Fatalf("explicit [] did not clear prerequisites: %v", got)
	}

	// 第四次：再次省略 —— 空就是空，不会凭空长回来。
	stillEmpty := patch(4, map[string]any{"goal": "再加一句", "reason": "只改目标"}, "asg-patch-4")
	if stillEmpty.status != http.StatusOK {
		t.Fatalf("patch after clear: status=%d body=%s", stillEmpty.status, stillEmpty.body)
	}
	if got := prereqsOf(stillEmpty); len(got) != 0 {
		t.Fatalf("prerequisites came back: %v", got)
	}
}

// ---------------------------------------------------------------------------
// F2. 恢复只读：收件箱 read/resolve 与配对凭据创建补齐拦截
// ---------------------------------------------------------------------------

// TestRecoveryReadOnlyRefusesBlockMutationsAndPairing: 只读恢复副本上，标记阻塞
// 已读/解除阻塞与签发配对凭据都是写入，一律 403 RECOVERY_READ_ONLY。
func TestRecoveryReadOnlyRefusesBlockMutationsAndPairing(t *testing.T) {
	h, _, term := newTerminalHarness(t, nil)
	h.mustBootstrap()
	term.Block("agent_permission", "occ-1", "等待权限确认")
	waitFor(t, func() bool {
		resp := h.do(http.MethodGet, "/api/v1/inbox", nil, nil)
		items, _ := resp.data()["items"].([]any)
		return len(items) == 1
	})
	inbox := h.do(http.MethodGet, "/api/v1/inbox", nil, nil)
	blockID := inbox.data()["items"].([]any)[0].(map[string]any)["block"].(map[string]any)["block_id"].(string)

	_, restoredDir := h.backupAndRestore(t)
	ro := newHarnessAt(t, restoredDir, func(cfg *controlConfig) {
		cfg.TerminalSource = simterm.New()
	})
	roCSRF := ro.mustBootstrap()

	read := ro.do(http.MethodPost, "/api/v1/terminal-sessions/ses-1/blocks/"+blockID+"/read",
		map[string]any{}, ro.writeHeaders(roCSRF, "ro-read-1"))
	if read.status != http.StatusForbidden || read.errorCode() != httpapi.CodeRecoveryReadOnly {
		t.Fatalf("block read on a recovery copy: status=%d body=%s", read.status, read.body)
	}
	resolve := ro.do(http.MethodPost, "/api/v1/terminal-sessions/ses-1/blocks/"+blockID+"/resolve",
		map[string]string{"reason": "恢复副本上解除"}, ro.writeHeaders(roCSRF, "ro-resolve-1"))
	if resolve.status != http.StatusForbidden || resolve.errorCode() != httpapi.CodeRecoveryReadOnly {
		t.Fatalf("block resolve on a recovery copy: status=%d body=%s", resolve.status, resolve.body)
	}
	pairing := ro.do(http.MethodPost, "/api/v1/session/pairing-credentials", map[string]any{},
		map[string]string{"Origin": ro.origin, httpapi.CSRFHeader: roCSRF})
	if pairing.status != http.StatusForbidden || pairing.errorCode() != httpapi.CodeRecoveryReadOnly {
		t.Fatalf("pairing credential on a recovery copy: status=%d body=%s", pairing.status, pairing.body)
	}
}

// TestRunControlEndpointsOnAReadOnlyRecoveryCopy: 只读恢复副本上，停止与清理被拒
// 403，检查（只读观测）仍可用，受管包拉取也被拒 403。
func TestRunControlEndpointsOnAReadOnlyRecoveryCopy(t *testing.T) {
	f := newDispatchFixture(t)
	runID := f.startRun("recovery-1")
	_, restoredDir := f.h.backupAndRestore(t)

	ro := newHarnessAt(t, restoredDir, nil)
	// 恢复副本的时钟晚于备份里记录的时间，便于看出任何写库都会留下新的时间戳。
	ro.clock.Advance(time.Hour)
	blobs, err := blob.New(restoredDir)
	if err != nil {
		t.Fatalf("open blob store of the restored copy: %v", err)
	}
	svc := dispatch.New(dispatch.Options{
		Store: ro.ctrl.Store(), Now: ro.clock.Now, Git: gitops.Executor{}, Blobs: blobs,
		SendTimeout: 300 * time.Millisecond,
	})
	httpapi.RegisterDispatch(ro.ctrl.Store(), svc)
	t.Cleanup(func() { httpapi.UnregisterDispatch(ro.ctrl.Store()) })

	csrf := ro.mustBootstrap()
	runResp := ro.do(http.MethodGet, "/api/v1/runs/"+runID, nil, nil)
	if runResp.status != http.StatusOK {
		t.Fatalf("read run on the restored copy: status=%d body=%s", runResp.status, runResp.body)
	}
	run := runResp.data()["run"].(map[string]any)
	rev := fmt.Sprintf(`"%d"`, int64(run["revision"].(float64)))

	// 检查是只读观测：恢复只读下允许，且必须零写库——检查前后 worktrees 的
	// head_checked_at 原样不变（恢复副本上它是恢复前的旧值，这里是空）。
	readCheckedAt := func() sql.NullInt64 {
		t.Helper()
		var v sql.NullInt64
		if err := ro.ctrl.Store().Read().QueryRow(
			`SELECT head_checked_at FROM worktrees WHERE run_id = ?`, runID).Scan(&v); err != nil {
			t.Fatalf("read head_checked_at: %v", err)
		}
		return v
	}
	beforeCheckedAt := readCheckedAt()
	inspect := ro.do(http.MethodPost, "/api/v1/runs/"+runID+"/worktree-inspect",
		map[string]any{}, ro.writeHeaders(csrf, "ro-inspect-1"))
	if inspect.status != http.StatusOK {
		t.Fatalf("inspect on a recovery copy: status=%d body=%s", inspect.status, inspect.body)
	}
	wt, ok := inspect.data()["worktree"].(map[string]any)
	if !ok {
		t.Fatalf("inspect on a recovery copy returned no worktree: %s", inspect.body)
	}
	if checked, _ := wt["checked"].(bool); !checked {
		t.Fatalf("inspect on a recovery copy did not observe the worktree: %s", inspect.body)
	}
	if fmt.Sprint(wt["head_oid"]) == "" || fmt.Sprint(wt["canonical_path"]) == "" {
		t.Fatalf("inspect on a recovery copy lost the observed facts: %s", inspect.body)
	}
	if after := readCheckedAt(); after != beforeCheckedAt {
		t.Fatalf("inspect on a recovery copy wrote to the database: head_checked_at %v -> %v",
			beforeCheckedAt, after)
	}

	stopHeaders := ro.writeHeaders(csrf, "ro-stop-1")
	stopHeaders["If-Match"] = rev
	stop := ro.do(http.MethodPost, "/api/v1/runs/"+runID+"/stop",
		map[string]any{"action": "terminate", "reason": "恢复副本上停止"}, stopHeaders)
	if stop.status != http.StatusForbidden || stop.errorCode() != httpapi.CodeRecoveryReadOnly {
		t.Fatalf("stop on a recovery copy: status=%d body=%s", stop.status, stop.body)
	}

	cleanHeaders := ro.writeHeaders(csrf, "ro-clean-1")
	cleanHeaders["If-Match"] = rev
	clean := ro.do(http.MethodPost, "/api/v1/runs/"+runID+"/worktree-cleanup",
		map[string]any{"reason": "恢复副本上清理"}, cleanHeaders)
	if clean.status != http.StatusForbidden || clean.errorCode() != httpapi.CodeRecoveryReadOnly {
		t.Fatalf("cleanup on a recovery copy: status=%d body=%s", clean.status, clean.body)
	}

	fetch := ro.do(http.MethodPost, "/api/v1/managed-nodes/packages/fetch",
		fetchBody("codex", "amd64", "1.2.3", "https://example.invalid/codex", strings.Repeat("a", 64)),
		ro.writeHeaders(csrf, "ro-fetch-1"))
	if fetch.status != http.StatusForbidden || fetch.errorCode() != httpapi.CodeRecoveryReadOnly {
		t.Fatalf("packages fetch on a recovery copy: status=%d body=%s", fetch.status, fetch.body)
	}

	// 执行仍然 active：恢复副本上没有任何停止动作发生。
	if run := ro.do(http.MethodGet, "/api/v1/runs/"+runID, nil, nil).data()["run"].(map[string]any); run["active"] != true {
		t.Fatalf("a refused stop changed the restored run: %v", run)
	}
}

// TestRunControlWriteEndpointsRefuseArchivedTaskAndProject：归档任务（或归档父项目
// 下的任务）不再接受运行控制的写动作——停止、清理工作树、首条指令投递一律 409
// CONFLICT 并点名归档对象；只读的工作树检查仍可读（200）。
func TestRunControlWriteEndpointsRefuseArchivedTaskAndProject(t *testing.T) {
	cases := []struct {
		name     string
		archive  func(t *testing.T, f *dispatchFixture)
		wantText string
	}{
		{"任务已归档", func(t *testing.T, f *dispatchFixture) {
			taskURL := "/api/v1/tasks/" + f.taskID
			archived := f.h.lifeWrite(f.csrf, http.MethodPost, taskURL+"/archive", map[string]any{},
				revisionOf(t, f.h, taskURL))
			if archived.status != http.StatusOK {
				t.Fatalf("archive task: status=%d body=%s", archived.status, archived.body)
			}
		}, "任务已归档"},
		{"父项目已归档", func(t *testing.T, f *dispatchFixture) {
			archiveProjectForTest(t, f.h, f.csrf, f.projectID, "run control")
		}, "项目已归档"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDispatchFixture(t)
			runID := f.startRun("arch-control-" + uuidKey())
			// 任务与项目只有在没有活动执行时才允许归档：先把执行停住。
			stopped := f.stopRun(runID, "arch-control-stop-"+uuidKey(), f.runRevision(runID),
				"terminate", "归档前先停住")
			if stopped.status != http.StatusAccepted {
				t.Fatalf("stop before archive: status=%d body=%s", stopped.status, stopped.body)
			}
			if run := f.getRun(runID); run["active"] != false {
				t.Fatalf("run is still active after terminate: %v", run)
			}
			tc.archive(t, f)

			stop := f.stopRun(runID, "arch-control-stop2-"+uuidKey(), f.runRevision(runID),
				"terminate", "归档后再停")
			if stop.status != http.StatusConflict || stop.errorCode() != httpapi.CodeConflict {
				t.Fatalf("stop on an archived task: status=%d body=%s", stop.status, stop.body)
			}
			if !strings.Contains(string(stop.body), tc.wantText) {
				t.Fatalf("stop refusal does not name the archived object: %s", stop.body)
			}

			clean := f.cleanupWorktree(runID, "arch-control-clean-"+uuidKey(), f.runRevision(runID), "归档后清理")
			if clean.status != http.StatusConflict || clean.errorCode() != httpapi.CodeConflict {
				t.Fatalf("cleanup on an archived task: status=%d body=%s", clean.status, clean.body)
			}
			if !strings.Contains(string(clean.body), tc.wantText) {
				t.Fatalf("cleanup refusal does not name the archived object: %s", clean.body)
			}

			deliver := f.deliverInstruction(runID, "arch-control-deliver-"+uuidKey())
			if deliver.status != http.StatusConflict || deliver.errorCode() != httpapi.CodeConflict {
				t.Fatalf("deliver on an archived task: status=%d body=%s", deliver.status, deliver.body)
			}
			if !strings.Contains(string(deliver.body), tc.wantText) {
				t.Fatalf("deliver refusal does not name the archived object: %s", deliver.body)
			}

			// 只读的检查不受归档拦截：归档任务仍可查看工作树现场。
			inspect := f.inspectWorktree(runID, "arch-control-inspect-"+uuidKey())
			if inspect.status != http.StatusOK {
				t.Fatalf("inspect on an archived task: status=%d body=%s", inspect.status, inspect.body)
			}
			wt, ok := inspect.data()["worktree"].(map[string]any)
			if !ok {
				t.Fatalf("inspect on an archived task returned no worktree: %s", inspect.body)
			}
			if checked, _ := wt["checked"].(bool); !checked {
				t.Fatalf("inspect on an archived task did not observe the worktree: %s", inspect.body)
			}
		})
	}
}
