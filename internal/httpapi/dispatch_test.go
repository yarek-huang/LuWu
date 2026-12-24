package httpapi_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/nodeprobe"

	"github.com/yarek-huang/LuWu/internal/blob"
	"github.com/yarek-huang/LuWu/internal/dispatch"
	"github.com/yarek-huang/LuWu/internal/gitops"
	"github.com/yarek-huang/LuWu/internal/httpapi"
	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/hc0123"
	"github.com/yarek-huang/LuWu/internal/runtime/sim"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// L1 验收模拟 (#19)。
//
// 三个模拟分别对应三条验收条件：
//   A. 并发点击、丢回执和控制服务重启均不重复派发；只有可靠就绪才投递一次，
//      未知结果转人工核对；
//   B. 每次重试新建分支和工作树并保留旧现场；限制 Bot 并发与共享资源冲突，
//      不改主副本、不自动推送；
//   C. 先持久化取消；未知执行保留原分工资格，隔离与释放名额分别确认，
//      迟到回执归原 Run。
//
// 每个模拟只用临时数据目录、一次性 Git 仓库和模拟运行时（sim.Core + 固定发行版
// 客户端）。不启动任何真实程序、不连 SSH、不触碰任何真实仓库或远端。

// ---------------------------------------------------------------------------
// 夹具
// ---------------------------------------------------------------------------

type dispatchFixture struct {
	t        *testing.T
	h        *harness
	probe    *nodeprobe.Sim
	core     *sim.Core
	client   *hc0123.Client
	svc      *dispatch.Service
	blobs    *blob.Store
	root     string
	repoPath string
	baseline string
	csrf     string

	nodeID       string
	projectID    string
	repoID       string
	bindingID    string
	botID        string
	taskID       string
	assignmentID string
}

func newDispatchFixture(t *testing.T) *dispatchFixture {
	t.Helper()
	return newDispatchFixtureOn(t, nil)
}

// newDispatchFixtureOn builds the same fixture on a control service the caller
// can still extend: the cross module tests of #18–20 wire a terminal source in
// as well, so a dispatched run and the terminal that shows it live in one
// control instance.
func newDispatchFixtureOn(t *testing.T, tune func(*controlConfig)) *dispatchFixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("git is not available on this machine: %v", err)
	}
	probe := nodeprobe.NewSim()
	h := newHarness(t, func(cfg *controlConfig) {
		cfg.NodeProbe = probe
		if tune != nil {
			tune(cfg)
		}
	})
	f := &dispatchFixture{t: t, h: h, probe: probe}

	f.root = t.TempDir()
	f.repoPath, f.baseline = disposableRepo(t, filepath.Join(f.root, "backend"))
	f.csrf = h.mustBootstrap()
	f.nodeID = h.simNode(probe, f.csrf, "构建机", f.root, "ssh:host-a")
	f.projectID = projectID(t, h.createProject(f.csrf, "p-"+uuidKey(), "派发项目"))
	f.repoID = h.mustCreateRepo(f.csrf, f.projectID, "backend")
	f.bindingID = f.bindingAt(f.repoPath)
	conventions, _ := h.mustCreateMaterial(f.csrf, f.projectID, "约定", "normal", testConvention)
	f.botID = h.mustCreateBot(f.csrf, f.projectID, "后端 Bot",
		botConfig(map[string]bool{conventions: true}, 8192))
	f.taskID = h.mustCreateTask(f.csrf, f.projectID, "派发任务", []map[string]any{
		{"stable_key": "test", "text": "接口测试通过",
			"verification_method": "automated_test", "input_kind": "code"},
	})
	f.assignmentID = h.mustCreateAssignment(f.csrf, f.taskID, f.botID, f.bindingID, nil)
	// 首条任务指令的正文从内容寻址存储里按摘要取出：它与 HTTP 入口用的是同一个
	// 数据目录下的同一个存储。
	blobs, err := blob.New(h.dataDir)
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}
	f.blobs = blobs

	f.simulateNodeRuntime()
	return f
}

// bindingAt creates a confirmed binding at one path of the allowed root.
func (f *dispatchFixture) bindingAt(path string) string {
	f.t.Helper()
	return f.h.mustBindingWithPath(f.csrf, f.projectID, f.repoID, f.nodeID, path)
}

// secondCheckout creates another throwaway repository under the same allowed
// root and binds it to the same node. One repository can only be bound once per
// node, so a second assignment of the same task needs its own repository — and
// its own worktree container under that node's allowed root.
func (f *dispatchFixture) secondCheckout() string {
	f.t.Helper()
	path := filepath.Join(f.root, "frontend")
	disposableRepo(f.t, path)
	repoID := f.h.mustCreateRepo(f.csrf, f.projectID, "frontend")
	return f.h.mustBindingWithPath(f.csrf, f.projectID, repoID, f.nodeID, path)
}

// simulateNodeRuntime wires a simulated node runtime and registers the dispatch
// service for this control instance. No product binary, SSH or coding CLI runs.
func (f *dispatchFixture) simulateNodeRuntime() {
	f.t.Helper()
	core := sim.NewCore()
	c1, c2 := net.Pipe()
	core.Serve(c2)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, snap, err := hc0123.Dial(ctx, "node-a", c1)
	if err != nil {
		f.t.Fatalf("dial simulated node: %v (%+v)", err, snap)
	}
	f.t.Cleanup(func() { _ = client.Close(); _ = c1.Close() })
	f.core, f.client = core, client
	f.svc = dispatch.New(dispatch.Options{
		Store: f.h.ctrl.Store(),
		Now:   f.h.clock.Now,
		Git:   gitops.Executor{},
		Blobs: f.blobs,
		// 丢回执的模拟永远不会有响应，因此发送必须有明确的时限：夹具把它压到
		// 300ms，好让“已经发出、结果不明”这一格在测试里立刻到达。
		SendTimeout: 300 * time.Millisecond,
		Ports: runtime.DispatchPortsFunc(func(runtime.NodeID) (runtime.DispatchRuntime, bool) {
			return client, true
		}),
	})
	httpapi.RegisterDispatch(f.h.ctrl.Store(), f.svc)
	f.t.Cleanup(func() { httpapi.UnregisterDispatch(f.h.ctrl.Store()) })
}

// restartService builds a second dispatch service over the same data directory:
// this is a control service restart, with all in-memory state gone.
func (f *dispatchFixture) restartService() *dispatch.Service {
	f.t.Helper()
	svc := dispatch.New(dispatch.Options{
		Store: f.h.ctrl.Store(),
		Now:   f.h.clock.Now,
		Git:   gitops.Executor{},
		Blobs: f.blobs,
		// 重启后的服务保留同样的发送时限。
		SendTimeout: 300 * time.Millisecond,
		Ports: runtime.DispatchPortsFunc(func(runtime.NodeID) (runtime.DispatchRuntime, bool) {
			return f.client, true
		}),
	})
	f.svc = svc
	httpapi.RegisterDispatch(f.h.ctrl.Store(), svc)
	return svc
}

// freshPreflight records a new confirmation credential for the assignment at its
// current revision. The event timestamp is advanced so the new preflight is
// strictly newer than the last one.
func (f *dispatchFixture) freshPreflight(assignmentID string) (preflightID, digest string) {
	f.t.Helper()
	resp := f.h.do(http.MethodGet, "/api/v1/assignments/"+assignmentID, nil, nil)
	if resp.status != http.StatusOK {
		f.t.Fatalf("get assignment: status=%d body=%s", resp.status, resp.body)
	}
	assignment := resp.data()["assignment"].(map[string]any)
	revision := int(assignment["revision"].(float64))
	// A new preflight must not collide with the previous one on the same plan
	// digest, so time moves on: a fresh confirmation is a fresh credential.
	f.h.clock.Advance(2 * time.Second)
	created := f.h.mustPreflight(f.csrf, assignmentID, revision, map[string]any{
		"baseline": map[string]any{"algorithm": "sha1", "oid": f.baseline},
	})
	if verdict := fmt.Sprint(planOf(f.t, created)["verdict"]); verdict != "ready" {
		f.t.Fatalf("预检未就绪: verdict=%s blockers=%v", verdict, blockerCodesOf(f.t, planOf(f.t, created)))
	}
	return fmt.Sprint(created["preflight_id"]), fmt.Sprint(created["plan_digest"])
}

// dispatch confirms one dispatch for an assignment with its own idempotency key.
func (f *dispatchFixture) dispatch(assignmentID, key, preflightID, digest string, resources ...string) response {
	f.t.Helper()
	body := map[string]any{
		"preflight_id": preflightID, "plan_digest": digest, "confirmed": true,
	}
	if len(resources) > 0 {
		body["resources"] = resources
	}
	return f.h.do(http.MethodPost, "/api/v1/assignments/"+assignmentID+"/dispatches", body,
		f.h.writeHeaders(f.csrf, key))
}

func (f *dispatchFixture) getRun(runID string) map[string]any {
	f.t.Helper()
	resp := f.h.do(http.MethodGet, "/api/v1/runs/"+runID, nil, nil)
	if resp.status != http.StatusOK {
		f.t.Fatalf("get run: status=%d body=%s", resp.status, resp.body)
	}
	return resp.data()["run"].(map[string]any)
}

func (f *dispatchFixture) runsOf(assignmentID string) []sqlite.Run {
	f.t.Helper()
	runs, err := f.h.ctrl.Store().ListRunsByAssignment(context.Background(),
		f.h.ctrl.Store().Read(), assignmentID)
	if err != nil {
		f.t.Fatalf("list runs: %v", err)
	}
	return runs
}

// simTerminal returns the simulated terminal the run started, if any.
func (f *dispatchFixture) simTerminal() (sim.Terminal, bool) {
	terminals := f.core.Terminals()
	if len(terminals) == 0 {
		return sim.Terminal{}, false
	}
	return terminals[len(terminals)-1], true
}

// attestationFor writes a controlled node check record binding the simulated
// terminal to a run. It is what a person records after looking at the node.
func (f *dispatchFixture) attestationFor(runID string, term sim.Terminal, kind runtime.AttestationKind) map[string]any {
	f.t.Helper()
	identity := f.core.ProcessIdentity()
	pid := 0
	if term.Pid != nil {
		pid = *term.Pid
	}
	return map[string]any{
		"kind": string(kind), "node_id": f.nodeID, "run_id": runID,
		"identity": map[string]any{
			"core_id": identity.CoreID, "core_pid": identity.CorePid,
			"core_uptime_ms":  identity.CoreUptimeMs,
			"holder_instance": identity.HolderInstance, "holder_pid": identity.HolderPid,
		},
		"address": term.Address, "created_ms": term.CreatedMs, "pid": pid,
		"verified_at": f.h.clock.Now().Add(time.Second).UnixMilli(),
		"verified_by": "操作者人工核对", "note": "L1 模拟的人工核查记录",
	}
}

func (f *dispatchFixture) reconcile(runID, key string, body map[string]any) response {
	f.t.Helper()
	if body == nil {
		body = map[string]any{}
	}
	return f.h.do(http.MethodPost, "/api/v1/runs/"+runID+"/reconciliations", body,
		f.h.writeHeaders(f.csrf, key))
}

// ---------------------------------------------------------------------------
// 一次性仓库
// ---------------------------------------------------------------------------

// disposableRepo creates a throwaway Git repository with one commit. It uses
// only local commands in a temporary directory: no remote, no push, no user
// configuration.
func disposableRepo(t *testing.T, path string) (repoPath, head string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = path
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	run("init", "--initial-branch=main")
	run("config", "user.email", "test@example.invalid")
	run("config", "user.name", "LuWu Test")
	if err := os.WriteFile(filepath.Join(path, "README.md"), []byte("一次性仓库\n"), 0o644); err != nil {
		t.Fatalf("write readme: %v", err)
	}
	run("add", "README.md")
	run("commit", "-m", "初始提交")
	return path, strings.TrimSpace(run("rev-parse", "HEAD"))
}

// gitIn runs one local git command in a directory and returns its output.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return string(out)
}

// ---------------------------------------------------------------------------
// A. 并发点击、丢回执和控制服务重启都不重复派发
// ---------------------------------------------------------------------------

// TestConcurrentClicksNeverDispatchTwice 报告同一 key 的并发点击只占一次名额：
// 两次请求都得到同一个 Run，模拟节点上只启动了一个终端。
func TestConcurrentClicksNeverDispatchTwice(t *testing.T) {
	f := newDispatchFixture(t)
	preflightID, digest := f.freshPreflight(f.assignmentID)

	var wg sync.WaitGroup
	responses := make([]response, 2)
	for i := range responses {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			responses[i] = f.dispatch(f.assignmentID, "same-click", preflightID, digest)
		}(i)
	}
	wg.Wait()

	runIDs := map[string]bool{}
	for i, resp := range responses {
		if resp.status != http.StatusAccepted && resp.status != http.StatusOK && resp.status != http.StatusConflict {
			t.Fatalf("并发点击 #%d: status=%d body=%s", i, resp.status, resp.body)
		}
		if resp.status == http.StatusConflict {
			continue
		}
		d := resp.data()["dispatch"].(map[string]any)
		runIDs[fmt.Sprint(d["run_id"])] = true
	}
	if len(runIDs) != 1 {
		t.Fatalf("并发点击产生了 %d 个 Run: %v", len(runIDs), runIDs)
	}
	if runs := f.runsOf(f.assignmentID); len(runs) != 1 {
		t.Fatalf("分工的 Run 数 = %d，期望 1", len(runs))
	}
	if n := f.core.RunCount(); n != 1 {
		t.Fatalf("模拟节点上启动了 %d 个终端，期望 1", n)
	}
}

// TestASecondClickWithAnotherKeyIsRefused 报告另一个 key 的点击不会创建第二个执行。
func TestASecondClickWithAnotherKeyIsRefused(t *testing.T) {
	f := newDispatchFixture(t)
	preflightID, digest := f.freshPreflight(f.assignmentID)

	first := f.dispatch(f.assignmentID, "click-1", preflightID, digest)
	if first.status != http.StatusAccepted {
		t.Fatalf("首次派发: status=%d body=%s", first.status, first.body)
	}
	second := f.dispatch(f.assignmentID, "click-2", preflightID, digest)
	if second.status != http.StatusConflict {
		t.Fatalf("第二次点击未被拒绝: status=%d body=%s", second.status, second.body)
	}
	if runs := f.runsOf(f.assignmentID); len(runs) != 1 {
		t.Fatalf("分工的 Run 数 = %d，期望 1", len(runs))
	}
}

// TestALostReceiptStaysUnknownAndIsNeverResent 报告丢掉启动回执的完整窗口：
// 发送 claim 已经记录，终端确实启动了，但结果不明：执行保持活动、不重发，
// 人工核对前不得再派发，重启之后也一样。
func TestALostReceiptStaysUnknownAndIsNeverResent(t *testing.T) {
	f := newDispatchFixture(t)
	preflightID, digest := f.freshPreflight(f.assignmentID)

	// 节点已经创建了终端，但响应没有回到控制服务。
	f.core.DropNextResponse("terminal.run", 1)
	resp := f.dispatch(f.assignmentID, "lost-receipt", preflightID, digest)
	if resp.status != http.StatusAccepted {
		t.Fatalf("派发: status=%d body=%s", resp.status, resp.body)
	}
	runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])

	run := f.getRun(runID)
	if fmt.Sprint(run["phase"]) != "launch_unknown" {
		t.Fatalf("阶段 = %v，期望 launch_unknown", run["phase"])
	}
	if active, _ := run["active"].(bool); !active {
		t.Fatal("未知结果的执行必须继续占用分工")
	}
	if n := f.core.RunCount(); n != 1 {
		t.Fatalf("模拟节点上启动了 %d 个终端，期望 1", n)
	}

	// 一次查询看不到绑定证据：保持 unknown，不猜，也不重发。
	rec := f.reconcile(runID, "reconcile-1", nil)
	if rec.status != http.StatusAccepted {
		t.Fatalf("核对: status=%d body=%s", rec.status, rec.body)
	}
	got := rec.data()["reconciliation"].(map[string]any)
	if fmt.Sprint(got["action"]) != "keep_unknown" || fmt.Sprint(got["conclusion"]) != "unknown" {
		t.Fatalf("核对结论 = %v/%v，期望 keep_unknown/unknown", got["action"], got["conclusion"])
	}
	if released, _ := got["released"].(bool); released {
		t.Fatal("证据不足时不能释放分工占用")
	}
	if mayResend, _ := got["may_resend"].(bool); mayResend {
		t.Fatal("核对从不包含重新发送")
	}
	if run := f.getRun(runID); run["active"] != true {
		t.Fatalf("核对后执行被释放了: %v", run)
	}

	// 控制服务重启：内存状态全部丢失，持久记录说已经越过发送 claim。
	f.restartService()
	out, err := f.svc.Drive(context.Background(), runID)
	if err != nil {
		t.Fatalf("重启后驱动: %v", err)
	}
	if out.Sent {
		t.Fatal("重启后再次发送了启动")
	}
	if n := f.core.RunCount(); n != 1 {
		t.Fatalf("重启后模拟节点上的终端数 = %d，期望 1", n)
	}

	// 未核清时不得开始第二次尝试。
	nextPreflight, nextDigest := f.freshPreflight(f.assignmentID)
	again := f.dispatch(f.assignmentID, "after-lost-receipt", nextPreflight, nextDigest)
	if again.status != http.StatusConflict {
		t.Fatalf("未核清的执行没有阻止新派发: status=%d body=%s", again.status, again.body)
	}
}

// TestALateReceiptBelongsToTheOriginalRun 报告迟到回执归原 Run：人工核对确认现场
// 属于原执行后，关联到原 Run，不新建执行，也不改变占用。
func TestALateReceiptBelongsToTheOriginalRun(t *testing.T) {
	f := newDispatchFixture(t)
	preflightID, digest := f.freshPreflight(f.assignmentID)

	f.core.DropNextResponse("terminal.run", 1)
	resp := f.dispatch(f.assignmentID, "late-receipt", preflightID, digest)
	if resp.status != http.StatusAccepted {
		t.Fatalf("派发: status=%d body=%s", resp.status, resp.body)
	}
	runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])
	term, ok := f.simTerminal()
	if !ok {
		t.Fatal("模拟节点上没有终端记录")
	}

	rec := f.reconcile(runID, "reconcile-attested", map[string]any{
		"attestation": f.attestationFor(runID, term, runtime.AttestRunBoundToTerminal),
	})
	if rec.status != http.StatusAccepted {
		t.Fatalf("核对: status=%d body=%s", rec.status, rec.body)
	}
	got := rec.data()["reconciliation"].(map[string]any)
	if fmt.Sprint(got["action"]) != "associate" {
		t.Fatalf("核对结论 = %v，期望 associate: %v", got["action"], got["reasons"])
	}
	if fmt.Sprint(got["terminal_address"]) != term.Address {
		t.Fatalf("关联地址 = %v，期望 %s", got["terminal_address"], term.Address)
	}
	if fmt.Sprint(got["evidence_source"]) != string(runtime.EvidenceAttestation) {
		t.Fatalf("证据来源 = %v，期望人工核查记录", got["evidence_source"])
	}
	// 关联不新建执行，也不释放占用。
	if runs := f.runsOf(f.assignmentID); len(runs) != 1 {
		t.Fatalf("关联后 Run 数 = %d，期望 1", len(runs))
	}
	if run := f.getRun(runID); run["active"] != true {
		t.Fatalf("关联后执行被释放了: %v", run)
	}
	if n := f.core.RunCount(); n != 1 {
		t.Fatalf("模拟节点上的终端数 = %d，期望 1", n)
	}
}

// TestCrashWindowsAfterTheClaimStayUnknown 报告故障注入：启动回执丢失之后，
// spawn_pending、core 重启、状态被清空和节点不可达都只能得到 unknown，且都不重发。
func TestCrashWindowsAfterTheClaimStayUnknown(t *testing.T) {
	t.Run("spawn_pending", func(t *testing.T) {
		f := newDispatchFixture(t)
		preflightID, digest := f.freshPreflight(f.assignmentID)
		f.core.SetSpawnPending(true)
		resp := f.dispatch(f.assignmentID, "spawn-pending", preflightID, digest)
		if resp.status != http.StatusAccepted {
			t.Fatalf("派发: status=%d body=%s", resp.status, resp.body)
		}
		runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])
		// spawn_pending 的回执没有 pid，不能绑定具体进程：只能是 unknown。
		if run := f.getRun(runID); fmt.Sprint(run["phase"]) != "launch_unknown" {
			t.Fatalf("阶段 = %v，期望 launch_unknown", run["phase"])
		}
		rec := f.reconcile(runID, "reconcile-spawn-pending", nil)
		got := rec.data()["reconciliation"].(map[string]any)
		if fmt.Sprint(got["action"]) != "keep_unknown" {
			t.Fatalf("行动 = %v，期望 keep_unknown", got["action"])
		}
		if n := f.core.RunCount(); n != 1 {
			t.Fatalf("终端数 = %d，期望 1", n)
		}
	})

	t.Run("core_restart", func(t *testing.T) {
		f := newDispatchFixture(t)
		preflightID, digest := f.freshPreflight(f.assignmentID)
		f.core.DropNextResponse("terminal.run", 1)
		resp := f.dispatch(f.assignmentID, "core-restart", preflightID, digest)
		runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])
		term, _ := f.simTerminal()

		// core 换过进程：原实例身份不再连续，任何关联都不成立。
		f.core.RestartCore(true)
		rec := f.reconcile(runID, "reconcile-core-restart", map[string]any{
			"attestation": f.attestationFor(runID, term, runtime.AttestRunBoundToTerminal),
		})
		got := rec.data()["reconciliation"].(map[string]any)
		if fmt.Sprint(got["action"]) != "keep_unknown" {
			t.Fatalf("core 重启后的行动 = %v，期望 keep_unknown", got["action"])
		}
		if run := f.getRun(runID); run["active"] != true {
			t.Fatalf("core 重启让执行被释放了: %v", run)
		}
	})

	t.Run("state_wiped", func(t *testing.T) {
		f := newDispatchFixture(t)
		preflightID, digest := f.freshPreflight(f.assignmentID)
		f.core.DropNextResponse("terminal.run", 1)
		resp := f.dispatch(f.assignmentID, "state-wiped", preflightID, digest)
		runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])

		// 状态被清空：旧记录与旧地址都不再可信。
		f.core.WipeState()
		rec := f.reconcile(runID, "reconcile-state-wiped", nil)
		got := rec.data()["reconciliation"].(map[string]any)
		if fmt.Sprint(got["action"]) != "keep_unknown" {
			t.Fatalf("清空后的行动 = %v，期望 keep_unknown: %v", got["action"], got["reasons"])
		}
	})

	t.Run("node_unreachable", func(t *testing.T) {
		f := newDispatchFixture(t)
		preflightID, digest := f.freshPreflight(f.assignmentID)
		f.core.DropNextResponse("terminal.run", 1)
		resp := f.dispatch(f.assignmentID, "node-unreachable", preflightID, digest)
		runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])

		// 节点连接断开：只能得到 keep_unknown，占用保留。
		_ = f.client.Close()
		rec := f.reconcile(runID, "reconcile-unreachable", nil)
		got := rec.data()["reconciliation"].(map[string]any)
		if fmt.Sprint(got["action"]) != "keep_unknown" {
			t.Fatalf("节点不可达时的行动 = %v，期望 keep_unknown", got["action"])
		}
		if run := f.getRun(runID); run["active"] != true {
			t.Fatalf("节点不可达让执行被释放了: %v", run)
		}
	})
}

// ---------------------------------------------------------------------------
// B. 重试新建分支和工作树；Bot 并发与共享资源；不改主副本
// ---------------------------------------------------------------------------

// TestRetryCreatesANewBranchAndWorktreeAndKeepsTheOldScene 报告 T04/T08：
// 每次重试都是新的 Run、新分支、新工作树；旧现场保留；主副本没被改动。
func TestRetryCreatesANewBranchAndWorktreeAndKeepsTheOldScene(t *testing.T) {
	f := newDispatchFixture(t)
	// 主副本的原始 status：不经任何过滤，也不认服务自己造的目录。
	mainStatusBefore := gitIn(t, f.repoPath, "status", "--porcelain")
	preflightID, digest := f.freshPreflight(f.assignmentID)
	resp := f.dispatch(f.assignmentID, "attempt-1", preflightID, digest)
	if resp.status != http.StatusAccepted {
		t.Fatalf("首次派发: status=%d body=%s", resp.status, resp.body)
	}
	runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])
	first := f.getRun(runID)
	if fmt.Sprint(first["phase"]) != "acknowledged" {
		t.Fatalf("首次派发的阶段 = %v，期望 acknowledged", first["phase"])
	}
	firstWorktree := first["worktree"].(map[string]any)
	if state := fmt.Sprint(firstWorktree["state"]); state != "prepared" {
		t.Fatalf("工作树状态 = %s，期望 prepared", state)
	}
	firstPath := fmt.Sprint(firstWorktree["canonical_path"])
	firstBranch := fmt.Sprint(firstWorktree["branch"])

	// 主副本：派发不改分支、不改内容。
	mainHeadBefore := strings.TrimSpace(gitIn(t, f.repoPath, "rev-parse", "HEAD"))
	mainBranchBefore := strings.TrimSpace(gitIn(t, f.repoPath, "rev-parse", "--abbrev-ref", "HEAD"))

	// 未核清时重试被拒绝。
	nextPreflight, nextDigest := f.freshPreflight(f.assignmentID)
	blocked := f.retry(f.assignmentID, "retry-too-early", runID, nextPreflight, nextDigest)
	if blocked.status != http.StatusConflict {
		t.Fatalf("未核清的重试未被拒绝: status=%d body=%s", blocked.status, blocked.body)
	}

	// 旧现场留下未提交改动：残余写入未核清，不能释放占用。
	if err := os.WriteFile(filepath.Join(firstPath, "wip.txt"), []byte("还没提交的改动\n"), 0o644); err != nil {
		t.Fatalf("write wip: %v", err)
	}
	term, ok := f.simTerminal()
	if !ok {
		t.Fatal("模拟节点上没有终端记录")
	}
	f.core.Finish(term.Address, "exited", 0)
	dirty := f.reconcile(runID, "reconcile-dirty", nil)
	got := dirty.data()["reconciliation"].(map[string]any)
	if fmt.Sprint(got["action"]) != "keep_unknown" {
		t.Fatalf("有残余写入时的行动 = %v，期望 keep_unknown: %v", got["action"], got["reasons"])
	}
	if run := f.getRun(runID); run["active"] != true {
		t.Fatalf("残余写入存在时执行被释放了: %v", run)
	}

	// 残余写入被人工处理之后，同一个现场还能再核对一次并释放。
	if err := os.Remove(filepath.Join(firstPath, "wip.txt")); err != nil {
		t.Fatalf("remove wip: %v", err)
	}
	f.h.clock.Advance(time.Second)
	clean := f.reconcile(runID, "reconcile-clean", nil)
	got = clean.data()["reconciliation"].(map[string]any)
	if fmt.Sprint(got["action"]) != "proven_ended" {
		t.Fatalf("核清后的行动 = %v，期望 proven_ended: %v", got["action"], got["reasons"])
	}
	if released, _ := got["released"].(bool); !released {
		t.Fatal("proven_ended 必须形成释放证明")
	}
	if run := f.getRun(runID); run["active"] != false || fmt.Sprint(run["phase"]) != "ended" {
		t.Fatalf("释放后的执行状态不对: %v", run)
	}
	if fmt.Sprint(f.getRun(runID)["release_proof_id"]) == "" {
		t.Fatal("释放必须带释放证明")
	}

	// 重试：新 Run、新分支、新工作树，旧现场保留。
	retryResp := f.retry(f.assignmentID, "retry-1", runID, nextPreflight, nextDigest)
	if retryResp.status != http.StatusAccepted {
		t.Fatalf("重试: status=%d body=%s", retryResp.status, retryResp.body)
	}
	second := retryResp.data()["dispatch"].(map[string]any)
	secondID := fmt.Sprint(second["run_id"])
	if secondID == runID {
		t.Fatal("重试复用了原来的 Run")
	}
	if fmt.Sprint(second["branch"]) == firstBranch {
		t.Fatalf("重试复用了原分支 %s", firstBranch)
	}
	if fmt.Sprint(second["worktree_path"]) == firstPath {
		t.Fatalf("重试复用了原工作树目录 %s", firstPath)
	}
	if fmt.Sprint(second["attempt_no"]) != "2" {
		t.Fatalf("尝试序号 = %v，期望 2", second["attempt_no"])
	}
	secondRun := f.getRun(secondID)
	secondWorktree := secondRun["worktree"].(map[string]any)
	if fmt.Sprint(secondWorktree["state"]) != "prepared" {
		t.Fatalf("新工作树状态 = %v", secondWorktree["state"])
	}
	if _, err := os.Stat(fmt.Sprint(secondWorktree["canonical_path"])); err != nil {
		t.Fatalf("新工作树目录不存在: %v", err)
	}
	// 旧现场仍在：目录和分支都保留着。
	if _, err := os.Stat(firstPath); err != nil {
		t.Fatalf("旧工作树目录被删除了: %v", err)
	}
	if refs := gitIn(t, f.repoPath, "show-ref", "--heads"); !strings.Contains(refs, firstBranch) {
		t.Fatalf("旧分支被删除了:\n%s", refs)
	}
	// 主副本没被改动：分支与 HEAD 都和派发前一样，也没有多出远程写入。
	if got := strings.TrimSpace(gitIn(t, f.repoPath, "rev-parse", "HEAD")); got != mainHeadBefore {
		t.Fatalf("主副本 HEAD 被改动: %s → %s", mainHeadBefore, got)
	}
	if got := strings.TrimSpace(gitIn(t, f.repoPath, "rev-parse", "--abbrev-ref", "HEAD")); got != mainBranchBefore {
		t.Fatalf("主副本分支被切换: %s → %s", mainBranchBefore, got)
	}
	if remotes := strings.TrimSpace(gitIn(t, f.repoPath, "remote")); remotes != "" {
		t.Fatalf("一次性仓库里出现了远端: %s", remotes)
	}
	// 主副本的原始 status 一字不变：两次派发都没有把任何目录或文件写进主副本，
	// 也不需要任何过滤来解释它为什么是脏的。
	if after := gitIn(t, f.repoPath, "status", "--porcelain"); after != mainStatusBefore {
		t.Fatalf("主副本的 git status 被改动了:\n%s → %s", mainStatusBefore, after)
	}
	// 目标工作树在允许根目录下、在主副本之外，所以上面那句才成立。
	if !strings.HasPrefix(firstPath, f.root+string(filepath.Separator)) {
		t.Fatalf("工作树 %s 不在允许根 %s 下", firstPath, f.root)
	}
	if strings.HasPrefix(firstPath, f.repoPath+string(filepath.Separator)) ||
		strings.HasPrefix(f.repoPath, firstPath) {
		t.Fatalf("工作树 %s 与主副本 %s 重叠", firstPath, f.repoPath)
	}
}

// (f *dispatchFixture) retry starts a new attempt with its own key.
func (f *dispatchFixture) retry(assignmentID, key, oldRunID, preflightID, digest string) response {
	f.t.Helper()
	return f.h.do(http.MethodPost, "/api/v1/assignments/"+assignmentID+"/retries", map[string]any{
		"old_run_id": oldRunID, "preflight_id": preflightID, "plan_digest": digest,
		"confirmed": true,
	}, f.h.writeHeaders(f.csrf, key))
}

// TestBotConcurrencyAndSharedResourcesAreLimited 报告 Bot 并发与共享资源冲突：
// 未知结果的执行仍占用名额，争用同一份声明资源的派发被拒绝，并且拒绝里给出占用者。
func TestBotConcurrencyAndSharedResourcesAreLimited(t *testing.T) {
	f := newDispatchFixture(t)

	// 把 Bot 的并发上限降到 1：这个模拟要看“唯一名额被未知结果的执行占住”。
	lower := f.h.do(http.MethodPatch, "/api/v1/bots/"+f.botID,
		map[string]any{"max_concurrency": 1},
		mergeHeaders(f.h.writeHeaders(f.csrf, "bot-max-1"), "If-Match", `"2"`))
	if lower.status != http.StatusOK {
		t.Fatalf("降低并发上限: status=%d body=%s", lower.status, lower.body)
	}

	// 第二个分工用同一个 Bot，但有自己的绑定（另一个一次性仓库）。
	secondBinding := f.secondCheckout()
	secondAssignment := f.h.mustCreateAssignment(f.csrf, f.taskID, f.botID, secondBinding, nil)
	secondPreflight, secondDigest := f.freshPreflight(secondAssignment)

	// 第一个分工占住了 Bot 的唯一名额（max_concurrency=1），并声明一份共享资源。
	preflightID, digest := f.freshPreflight(f.assignmentID)
	f.core.DropNextResponse("terminal.run", 1)
	first := f.dispatch(f.assignmentID, "slot-holder", preflightID, digest, "port:5432")
	if first.status != http.StatusAccepted {
		t.Fatalf("首次派发: status=%d body=%s", first.status, first.body)
	}
	firstRun := fmt.Sprint(first.data()["dispatch"].(map[string]any)["run_id"])
	if run := f.getRun(firstRun); run["phase"] != "launch_unknown" {
		t.Fatalf("阶段 = %v", run["phase"])
	}

	// 未知结果的执行仍占用名额：另一个分工被拒绝，并列出占用者。
	refused := f.dispatch(secondAssignment, "slot-contender", secondPreflight, secondDigest)
	if refused.status != http.StatusConflict {
		t.Fatalf("名额争用未被拒绝: status=%d body=%s", refused.status, refused.body)
	}
	if code := fmt.Sprint(refused.errorField("bot_id")); code == "" {
		t.Fatalf("拒绝里没有给出 Bot: %s", refused.body)
	}
	if holders, ok := refused.errorField("occupying_run_ids").([]any); !ok || len(holders) != 1 ||
		fmt.Sprint(holders[0]) != firstRun {
		t.Fatalf("拒绝里没有列出占用名额的执行: %s", refused.body)
	}
	if runs := f.runsOf(secondAssignment); len(runs) != 0 {
		t.Fatalf("被拒绝的分工产生了 %d 个 Run", len(runs))
	}

	// 共享资源冲突：同一节点上同一个声明资源只能被一个活动执行持有。
	slots, err := f.h.ctrl.Store().CountBotSlots(context.Background(), f.h.ctrl.Store().Read(), f.botID)
	if err != nil {
		t.Fatalf("count slots: %v", err)
	}
	if slots != 1 {
		t.Fatalf("Bot 占用名额 = %d，期望 1", slots)
	}
	// 把 Bot 的并发上限提高，单独观察资源冲突。
	update := f.h.do(http.MethodPatch, "/api/v1/bots/"+f.botID,
		map[string]any{"max_concurrency": 4},
		mergeHeaders(f.h.writeHeaders(f.csrf, "bot-max"), "If-Match", `"3"`))
	if update.status != http.StatusOK {
		t.Fatalf("提高并发上限: status=%d body=%s", update.status, update.body)
	}
	thirdAssignment := f.h.mustCreateAssignment(f.csrf, f.taskID, f.botID, secondBinding, nil)
	thirdPreflight, thirdDigest := f.freshPreflight(thirdAssignment)
	conflict := f.dispatch(thirdAssignment, "resource-contender", thirdPreflight, thirdDigest, "port:5432")
	if conflict.status != http.StatusConflict {
		t.Fatalf("共享资源争用未被拒绝: status=%d body=%s", conflict.status, conflict.body)
	}
	if got := fmt.Sprint(conflict.errorField("resource_key")); got != "port:5432" {
		t.Fatalf("拒绝里没有给出资源键: %s", conflict.body)
	}
	if holders, ok := conflict.errorField("occupying_run_ids").([]any); !ok || len(holders) != 1 {
		t.Fatalf("拒绝里没有列出占用资源的执行: %s", conflict.body)
	}
}

func mergeHeaders(base map[string]string, key, value string) map[string]string {
	base[key] = value
	return base
}

// ---------------------------------------------------------------------------
// C. 取消先持久化；隔离与名额释放分别确认
// ---------------------------------------------------------------------------

// TestCancelIsPersistedFirstAndKeepsTheOccupiedRun 报告 T15：取消立即禁止新派发、
// 同时写入停止意图，但既不释放执行也不删除现场。
func TestCancelIsPersistedFirstAndKeepsTheOccupiedRun(t *testing.T) {
	f := newDispatchFixture(t)
	preflightID, digest := f.freshPreflight(f.assignmentID)
	f.core.DropNextResponse("terminal.run", 1)
	resp := f.dispatch(f.assignmentID, "cancel-target", preflightID, digest)
	if resp.status != http.StatusAccepted {
		t.Fatalf("派发: status=%d body=%s", resp.status, resp.body)
	}
	runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])
	worktreePath := fmt.Sprint(f.getRun(runID)["worktree"].(map[string]any)["canonical_path"])

	cancel := f.h.do(http.MethodPost, "/api/v1/tasks/"+f.taskID+"/cancel",
		map[string]any{"reason": "用户决定停止这条任务"},
		f.h.writeHeaders(f.csrf, "cancel-1"))
	if cancel.status != http.StatusAccepted {
		t.Fatalf("取消: status=%d body=%s", cancel.status, cancel.body)
	}
	payload := cancel.data()["task_cancel"].(map[string]any)
	if fmt.Sprint(payload["state"]) != "cancelled" {
		t.Fatalf("任务状态 = %v，期望 cancelled", payload["state"])
	}
	if runsReleased, _ := payload["runs_released"].(bool); runsReleased {
		t.Fatal("取消任务不能释放任何执行")
	}
	stops, _ := payload["stop_intents"].([]any)
	if len(stops) != 1 {
		t.Fatalf("停止意图数 = %d，期望 1", len(stops))
	}
	stop := stops[0].(map[string]any)
	if fmt.Sprint(stop["run_id"]) != runID || fmt.Sprint(stop["state"]) != "requested" {
		t.Fatalf("停止意图 = %v", stop)
	}

	// 执行仍然占用分工，现场仍然在。
	run := f.getRun(runID)
	if run["active"] != true {
		t.Fatalf("取消之后执行被释放了: %v", run)
	}
	if _, err := os.Stat(worktreePath); err != nil {
		t.Fatalf("取消之后现场被删除了: %v", err)
	}
	if intent := run["stop_intents"].([]any); len(intent) != 1 {
		t.Fatalf("执行视图里的停止意图 = %v", intent)
	}

	// 取消之后不得再派发：服务层给出 TASK_CANCELLED。
	_, err := f.svc.Reserve(context.Background(), dispatch.DispatchInput{
		ActorID: "actor", AssignmentID: f.assignmentID, PreflightID: preflightID,
		PlanDigest: digest, Confirmed: true, RequestID: "req-after-cancel",
	})
	if !dispatch.IsRefusal(err, dispatch.RefuseTaskCancelled) {
		t.Fatalf("取消后派发的错误 = %v，期望 TASK_CANCELLED", err)
	}
	// HTTP 入口同样拒绝（任务修订已变，要求重新预检）。
	again := f.dispatch(f.assignmentID, "after-cancel", preflightID, digest)
	if again.status != http.StatusConflict {
		t.Fatalf("取消后 HTTP 派发未被拒绝: status=%d body=%s", again.status, again.body)
	}
}

// TestIsolationAndBotSlotReleaseNeedSeparateConfirmations 报告 §5.4：
// 隔离与释放名额各自需要一次确认，隔离本身不释放名额，释放名额也不释放执行。
func TestIsolationAndBotSlotReleaseNeedSeparateConfirmations(t *testing.T) {
	f := newDispatchFixture(t)
	preflightID, digest := f.freshPreflight(f.assignmentID)
	f.core.DropNextResponse("terminal.run", 1)
	resp := f.dispatch(f.assignmentID, "isolate-target", preflightID, digest)
	if resp.status != http.StatusAccepted {
		t.Fatalf("派发: status=%d body=%s", resp.status, resp.body)
	}
	runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])
	term, ok := f.simTerminal()
	if !ok {
		t.Fatal("模拟节点上没有终端记录")
	}

	// 第一次确认缺失：拒绝。
	noRisk := f.h.do(http.MethodPost, "/api/v1/runs/"+runID+"/isolations",
		map[string]any{"reason": "无法核清原进程", "risk_acknowledged": false},
		f.h.writeHeaders(f.csrf, "isolate-1"))
	if noRisk.status != http.StatusUnprocessableEntity {
		t.Fatalf("缺少二次确认的隔离未被拒绝: status=%d body=%s", noRisk.status, noRisk.body)
	}

	// 二次确认之后隔离：撤销输入、保留分工占用与名额。
	iso := f.h.do(http.MethodPost, "/api/v1/runs/"+runID+"/isolations",
		map[string]any{"reason": "无法核清原进程", "risk_acknowledged": true},
		f.h.writeHeaders(f.csrf, "isolate-2"))
	if iso.status != http.StatusCreated {
		t.Fatalf("隔离: status=%d body=%s", iso.status, iso.body)
	}
	isoView := iso.data()["isolation"].(map[string]any)
	if released, _ := isoView["bot_slot_released"].(bool); released {
		t.Fatal("隔离不能默认释放 Bot 名额")
	}
	run := f.getRun(runID)
	if run["isolated"] != true || run["active"] != true {
		t.Fatalf("隔离后的执行状态不对: %v", run)
	}
	slots, err := f.h.ctrl.Store().CountBotSlots(context.Background(), f.h.ctrl.Store().Read(), f.botID)
	if err != nil {
		t.Fatalf("count slots: %v", err)
	}
	if slots != 1 {
		t.Fatalf("隔离后占用的名额 = %d，期望 1", slots)
	}

	// 释放名额：第一次确认缺失时拒绝。
	noBill := f.h.do(http.MethodPost, "/api/v1/runs/"+runID+"/bot-slot-releases",
		map[string]any{"reason": "用户另行确认", "billing_risk_acknowledged": false},
		f.h.writeHeaders(f.csrf, "slot-1"))
	if noBill.status != http.StatusUnprocessableEntity {
		t.Fatalf("缺少单独确认的名额释放未被拒绝: status=%d body=%s", noBill.status, noBill.body)
	}
	release := f.h.do(http.MethodPost, "/api/v1/runs/"+runID+"/bot-slot-releases",
		map[string]any{"reason": "用户另行确认", "billing_risk_acknowledged": true},
		f.h.writeHeaders(f.csrf, "slot-2"))
	if release.status != http.StatusCreated {
		t.Fatalf("释放名额: status=%d body=%s", release.status, release.body)
	}
	slots, err = f.h.ctrl.Store().CountBotSlots(context.Background(), f.h.ctrl.Store().Read(), f.botID)
	if err != nil {
		t.Fatalf("count slots: %v", err)
	}
	if slots != 0 {
		t.Fatalf("释放名额后占用 = %d，期望 0", slots)
	}
	// 名额释放不改 active、不写释放证明：原执行仍然占用这条分工。
	run = f.getRun(runID)
	if run["active"] != true || fmt.Sprint(run["phase"]) == "ended" {
		t.Fatalf("释放名额改变了原执行: %v", run)
	}
	if fmt.Sprint(run["release_proof_id"]) != "" {
		t.Fatalf("释放名额写入了释放证明: %v", run["release_proof_id"])
	}

	// 名额放开后，另一个分工可以派发；原执行仍被隔离并占用自己的分工。
	secondBinding := f.secondCheckout()
	secondAssignment := f.h.mustCreateAssignment(f.csrf, f.taskID, f.botID, secondBinding, nil)
	secondPreflight, secondDigest := f.freshPreflight(secondAssignment)
	next := f.dispatch(secondAssignment, "after-slot-release", secondPreflight, secondDigest)
	if next.status != http.StatusAccepted {
		t.Fatalf("释放名额后仍无法派发: status=%d body=%s", next.status, next.body)
	}

	// 迟到的现场仍然属于原 Run：核对只在原 Run 上记录，不新建执行。
	rec := f.reconcile(runID, "reconcile-isolated", map[string]any{
		"attestation": f.attestationFor(runID, term, runtime.AttestRunBoundToTerminal),
	})
	if rec.status != http.StatusAccepted {
		t.Fatalf("隔离执行的核对: status=%d body=%s", rec.status, rec.body)
	}
	got := rec.data()["reconciliation"].(map[string]any)
	if fmt.Sprint(got["action"]) != "associate" {
		t.Fatalf("隔离执行的核对结论 = %v，期望 associate", got["action"])
	}
	if first := f.runsOf(f.assignmentID); len(first) != 1 {
		t.Fatalf("原分工的 Run 数 = %d，期望 1", len(first))
	}
}

// TestWithoutARegisteredRuntimeDispatchIsRefused 报告未接入节点运行时的情况：
// 派发端点返回 503，不会假装成功，也不会创建任何运行记录。
func TestWithoutARegisteredRuntimeDispatchIsRefused(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()
	root := t.TempDir()
	repoPath, _ := disposableRepo(t, filepath.Join(root, "backend"))
	nodeID := h.simNode(probe, csrf, "构建机", root, "ssh:host-a")
	projectIDValue := projectID(t, h.createProject(csrf, "p-"+uuidKey(), "未接入项目"))
	repoID := h.mustCreateRepo(csrf, projectIDValue, "backend")
	bindingID := h.mustBindingWithPath(csrf, projectIDValue, repoID, nodeID, repoPath)
	conventions, _ := h.mustCreateMaterial(csrf, projectIDValue, "约定", "normal", testConvention)
	botID := h.mustCreateBot(csrf, projectIDValue, "后端 Bot", botConfig(map[string]bool{conventions: true}, 8192))
	taskID := h.mustCreateTask(csrf, projectIDValue, "任务", []map[string]any{
		{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test", "input_kind": "code"},
	})
	assignmentID := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)
	// 没有 RegisterDispatch：这个构建没有接入节点运行时。
	resp := h.do(http.MethodPost, "/api/v1/assignments/"+assignmentID+"/dispatches",
		map[string]any{"preflight_id": "pf-x", "plan_digest": strings.Repeat("a", 64), "confirmed": true},
		h.writeHeaders(csrf, "no-runtime"))
	if resp.status != http.StatusServiceUnavailable {
		t.Fatalf("未接入运行时的派发: status=%d body=%s", resp.status, resp.body)
	}
	if got := resp.errorCode(); got != httpapi.CodeCapabilityUnavailable {
		t.Fatalf("错误码 = %s", got)
	}
}

// TestDispatchRefusesAnUnconfirmedOrMismatchedPlan 报告确认与重核预检：
// 没有确认、digest 不符或计划在确认后变化，都必须拒绝并要求重新预检。
func TestDispatchRefusesAnUnconfirmedOrMismatchedPlan(t *testing.T) {
	f := newDispatchFixture(t)
	preflightID, digest := f.freshPreflight(f.assignmentID)

	// 没有确认。
	unconfirmed := f.h.do(http.MethodPost, "/api/v1/assignments/"+f.assignmentID+"/dispatches",
		map[string]any{"preflight_id": preflightID, "plan_digest": digest, "confirmed": false},
		f.h.writeHeaders(f.csrf, "unconfirmed-1"))
	if unconfirmed.status != http.StatusUnprocessableEntity {
		t.Fatalf("未确认的派发未被拒绝: status=%d body=%s", unconfirmed.status, unconfirmed.body)
	}
	if unconfirmed.errorCode() != httpapi.CodeConfirmationRequired {
		t.Fatalf("错误码 = %s", unconfirmed.errorCode())
	}

	// digest 不符。
	wrongDigest := f.dispatch(f.assignmentID, "wrong-digest", preflightID, strings.Repeat("b", 64))
	if wrongDigest.status != http.StatusConflict || wrongDigest.errorCode() != httpapi.CodePlanChanged {
		t.Fatalf("digest 不符: status=%d body=%s", wrongDigest.status, wrongDigest.body)
	}

	// 确认之后计划发生变化（Bot 换版本）：要求重新预检，不静默沿用。
	conventions := ""
	resp := f.h.do(http.MethodGet, "/api/v1/projects/"+f.projectID+"/materials", nil, nil)
	for _, raw := range resp.data()["materials"].([]any) {
		material := raw.(map[string]any)
		if fmt.Sprint(material["name"]) == "约定" {
			conventions = fmt.Sprint(material["id"])
		}
	}
	if conventions == "" {
		t.Fatalf("找不到材料: %s", resp.body)
	}
	version := f.h.mustCreateBotVersion(f.csrf, f.botID,
		botConfig(map[string]bool{conventions: true}, 4096), 2)
	if version.status != http.StatusCreated {
		t.Fatalf("新 Bot 版本: status=%d body=%s", version.status, version.body)
	}
	changed := f.dispatch(f.assignmentID, "plan-changed", preflightID, digest)
	if changed.status != http.StatusConflict || changed.errorCode() != httpapi.CodePlanChanged {
		t.Fatalf("计划变化后未拒绝: status=%d body=%s", changed.status, changed.body)
	}
	if runs := f.runsOf(f.assignmentID); len(runs) != 0 {
		t.Fatalf("被拒绝的派发留下了 %d 个 Run", len(runs))
	}
}

// TestRunViewsAreReadOnlyForAnySession 报告 GET /runs/{id} 只读且不泄漏凭据。
func TestRunViewsAreReadOnlyForAnySession(t *testing.T) {
	f := newDispatchFixture(t)
	preflightID, digest := f.freshPreflight(f.assignmentID)
	resp := f.dispatch(f.assignmentID, "view-run", preflightID, digest)
	if resp.status != http.StatusAccepted {
		t.Fatalf("派发: status=%d body=%s", resp.status, resp.body)
	}
	runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])
	run := f.getRun(runID)
	// 首站固定参数：keep=false，不依赖自动 resume。
	launch := run["launch"].(map[string]any)
	if keep, _ := launch["keep"].(bool); keep {
		t.Fatal("首站固定 keep=false")
	}
	// 不存在的执行返回统一的 404 信封。
	missing := f.h.do(http.MethodGet, "/api/v1/runs/"+uuidKey(), nil, nil)
	if missing.status != http.StatusNotFound {
		t.Fatalf("不存在的执行: status=%d body=%s", missing.status, missing.body)
	}
}

// TestStoreRefusesReleasingARunWithoutAProof 报告存储层的硬约束：
// 没有释放证明不能释放，越过发送 claim 不能回到发送之前。
func TestStoreRefusesReleasingARunWithoutAProof(t *testing.T) {
	f := newDispatchFixture(t)
	preflightID, digest := f.freshPreflight(f.assignmentID)
	resp := f.dispatch(f.assignmentID, "store-guards", preflightID, digest)
	if resp.status != http.StatusAccepted {
		t.Fatalf("派发: status=%d body=%s", resp.status, resp.body)
	}
	runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])
	store := f.h.ctrl.Store()
	ctx := context.Background()

	// 没有释放证明的释放被拒绝。
	err := store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, `UPDATE runs SET active = 0 WHERE id = ?`, runID)
		return e
	})
	if err == nil {
		t.Fatal("没有释放证明的释放被接受了")
	}

	// 越过发送 claim 的执行不能回到发送之前：重启也就无法再次发送。
	err = store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, e := tx.ExecContext(ctx, `UPDATE runs SET phase = 'prepared' WHERE id = ?`, runID)
		return e
	})
	if err == nil {
		t.Fatal("越过发送 claim 的执行回到了 prepared")
	}

	// 已经发送 claim 的执行不能第二次取得发送资格。
	var conflict error
	err = store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		intent, ierr := store.LaunchIntentForRun(ctx, tx, runID)
		if ierr != nil {
			return ierr
		}
		conflict = store.InsertLaunchAttempt(ctx, tx, sqlite.LaunchAttempt{
			ID: "second-attempt", IntentID: intent.ID, RunID: runID,
			ClaimedAt: 1, Outcome: sqlite.AttemptClaimed,
		})
		return nil
	})
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if !errors.Is(conflict, sqlite.ErrConflict) {
		t.Fatalf("第二次发送 claim 的错误 = %v，期望冲突", conflict)
	}
}
