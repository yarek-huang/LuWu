package sim_test

import (
	"context"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/hc0123"
	"github.com/yarek-huang/LuWu/internal/runtime/sim"
)

// harness 把模拟 core、固定发行版客户端与发送入口连起来。
type harness struct {
	t      *testing.T
	core   *sim.Core
	client *hc0123.Client
	gate   *runtime.LaunchGate
}

func newHarness(t *testing.T, opts ...sim.Option) *harness {
	t.Helper()
	core := sim.NewCore(opts...)
	c1, c2 := net.Pipe()
	core.Serve(c2)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, snap, err := hc0123.Dial(ctx, "node-a", c1)
	if err != nil {
		t.Fatalf("dial: %v (report=%+v)", err, snap.Report)
	}
	t.Cleanup(func() { _ = client.Close(); _ = c1.Close() })

	return &harness{t: t, core: core, client: client, gate: runtime.NewLaunchGate()}
}

func (h *harness) ctx() context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	h.t.Cleanup(cancel)
	return ctx
}

func (h *harness) claim(runID string, argv []string, cwd string) runtime.LaunchClaim {
	return runtime.LaunchClaim{
		RequestID: "req-" + runID, RunID: runID, Node: "node-a",
		RecordTrust: runtime.ClaimTrustLocalPersisted,
		Phase:       runtime.PhaseSendClaimed, SendClaimed: true,
		ClaimedAt:      time.Now().Add(-time.Second),
		SentAt:         time.Now(),
		Argv:           argv,
		Cwd:            cwd,
		Labels:         map[string]string{"luwu.run": runID},
		IdentityAtSend: h.core.ProcessIdentity(),
	}
}

// observe 用 terminal.list {all:true} 取证，构造核对输入。
func (h *harness) observe(reachable bool) runtime.NodeObservation {
	obs := runtime.NodeObservation{Node: "node-a", Reachable: reachable, ObservedAt: time.Now()}
	if !reachable {
		return obs
	}
	id, err := h.client.NodeIdentity(h.ctx())
	if err != nil {
		obs.Reachable = false
		return obs
	}
	obs.Identity = id
	// 残余写入由 gitops 核对（#18/#19）；模拟端把它记为已核对干净。
	obs.ResidualWrites = &runtime.ResidualWrites{Checked: true, ObservedAt: obs.ObservedAt}
	recs, err := h.client.ListIncludingFinished(h.ctx(), runtime.ListRequest{Node: "node-a"})
	if err != nil {
		obs.Reachable = false
		return obs
	}
	obs.Terminals = recs
	return obs
}

// 验收 1：握手接线、能力协商与落幕时的明确拒绝。
func TestHandshakeOverWire(t *testing.T) {
	t.Run("fixed release reaches compatible snapshot", func(t *testing.T) {
		h := newHarness(t)
		snap := h.client.Capability()
		if len(snap.Hello.Methods) != len(sim.NewCore().MethodsForTest()) {
			t.Fatalf("methods = %d", len(snap.Hello.Methods))
		}
		if !snap.Hello.Framed {
			t.Fatal("connection must be framed after hello")
		}
		// 模拟端返回的 rpc.discover 不是固定发行版定义：只记录不一致，不当作一致。
		if snap.SchemaDigestMatches {
			t.Fatal("simulated schema must not match the pinned digest")
		}
		if snap.SchemaDigest == "" {
			t.Fatal("schema digest should be recorded")
		}
		if !snap.AllowsDispatch() {
			t.Fatalf("degradations = %v", snap.Report.Degradations)
		}
	})

	t.Run("other generation is rejected on dial", func(t *testing.T) {
		core := sim.NewCore(sim.WithGeneration(2))
		c1, c2 := net.Pipe()
		core.Serve(c2)
		defer func() { _ = c1.Close() }()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, snap, err := hc0123.Dial(ctx, "node-a", c1)
		if !runtime.IsKind(err, runtime.ErrLuwuIncompatible) {
			t.Fatalf("err = %v, want incompatible", err)
		}
		if snap.Report.Decision != runtime.Rejected {
			t.Fatalf("decision = %s", snap.Report.Decision)
		}
		if !slices.Contains(snap.Report.Reasons, "unexpected_generation") {
			t.Fatalf("reasons = %v", snap.Report.Reasons)
		}
	})

	t.Run("missing required method is rejected on dial", func(t *testing.T) {
		core := sim.NewCore(sim.WithoutMethods("terminal.attach"))
		c1, c2 := net.Pipe()
		core.Serve(c2)
		defer func() { _ = c1.Close() }()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, snap, err := hc0123.Dial(ctx, "node-a", c1)
		if !runtime.IsKind(err, runtime.ErrLuwuIncompatible) {
			t.Fatalf("err = %v, want incompatible", err)
		}
		if !slices.Equal(snap.Report.MissingMethods, []string{"terminal.attach"}) {
			t.Fatalf("missing = %v", snap.Report.MissingMethods)
		}
	})

	t.Run("unconfirmed feature is degraded and blocks kind 6", func(t *testing.T) {
		h := newHarness(t, sim.WithoutFeature("automatic_input"))
		snap := h.client.Capability()
		if snap.Report.Decision != runtime.Degraded {
			t.Fatalf("decision = %s", snap.Report.Decision)
		}
		if snap.AutomaticInputConfirmed() {
			t.Fatal("automatic_input must not be confirmed")
		}
		if !slices.Contains(snap.Report.Degradations, "automatic_input_unconfirmed") {
			t.Fatalf("degradations = %v", snap.Report.Degradations)
		}
	})
}

// 验收 1：终端帧与流控。
func TestAttachFramesAndFlowControl(t *testing.T) {
	h := newHarness(t)
	ctx := h.ctx()

	rec, err := h.client.StartOnce(ctx, runtime.StartRequest{
		Node: "node-a", Argv: []string{"claude"}, Cwd: "/work/repo",
		Labels: map[string]string{"luwu.run": "run-1"}, NoParent: true,
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	obs, err := h.client.AttachObserved(ctx, runtime.AttachRequest{
		Terminal: rec.Address, Cols: 100, Rows: 30, ResizeNotifications: true,
	})
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	if obs.Mode() != runtime.AttachModeObserved {
		t.Fatalf("mode = %s", obs.Mode())
	}
	// 只读附加没有输入权，也不得改尺寸。
	if err := obs.WriteInput([]byte("rm -rf /\n")); !runtime.IsKind(err, runtime.ErrLuwuInputNotPermitted) {
		t.Fatalf("observed write err = %v", err)
	}
	if err := obs.Resize(80, 24); !runtime.IsKind(err, runtime.ErrLuwuInputNotPermitted) {
		t.Fatalf("observed resize err = %v", err)
	}
	if err := obs.Focus(true); !runtime.IsKind(err, runtime.ErrLuwuInputNotPermitted) {
		t.Fatalf("observed focus err = %v", err)
	}

	// 首屏到达，字节保持原有顺序。
	buf := make([]byte, 256)
	n, err := obs.Read(buf)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if n == 0 {
		t.Fatal("expected first paint")
	}
	// 消费确认按字节计。
	if err := obs.Consume(n); err != nil {
		t.Fatalf("consume: %v", err)
	}

	// 慢消费者：viewer 不返 credit 时 core 不会越界发送，且 channel 0 不被阻塞。
	big := make([]byte, 512*1024)
	for i := range big {
		big[i] = 'x'
	}
	h.core.SendOutput(string(rec.Address), big)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, pending, _ := h.core.StreamStats(); pending > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, pending, _ := h.core.StreamStats(); pending == 0 {
		t.Fatal("output beyond credit should stay pending on the core side")
	}
	// channel 0 仍然可用。
	if _, err := h.client.GetTerminal(ctx, runtime.TerminalRef{Node: "node-a", Address: rec.Address}); err != nil {
		t.Fatalf("terminal.get after stalled stream: %v", err)
	}

	_ = obs.Close()
}

// 验收 1：事件、心跳与 missed 缺口。
func TestEventsHeartbeatAndMissed(t *testing.T) {
	h := newHarness(t)
	ctx := h.ctx()

	if _, err := h.client.StartOnce(ctx, runtime.StartRequest{
		Node: "node-a", Argv: []string{"claude"}, Cwd: "/work/repo",
		Labels: map[string]string{"luwu.run": "run-1"}, NoParent: true,
	}); err != nil {
		t.Fatalf("start: %v", err)
	}

	sub, err := h.client.SubscribeSnapshot(ctx, runtime.SubscribeRequest{Node: "node-a"})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if len(sub.Snapshot().Terminals) != 1 {
		t.Fatalf("snapshot terminals = %d", len(sub.Snapshot().Terminals))
	}

	h.core.ReportStatus("t1", "working", "")
	h.core.SendHeartbeat()

	sawStatus, sawHeartbeat := false, false
	for i := 0; i < 4 && !(sawStatus && sawHeartbeat); i++ {
		d, err := sub.Next(ctx)
		if err != nil {
			t.Fatalf("next: %v", err)
		}
		switch d.Kind {
		case runtime.DeliveryEvent:
			if d.Event.Type == runtime.EventStatus {
				sawStatus = true
			}
		case runtime.DeliveryHeartbeat:
			sawHeartbeat = true
		}
	}
	if !sawStatus || !sawHeartbeat {
		t.Fatalf("status=%v heartbeat=%v", sawStatus, sawHeartbeat)
	}

	// missed：必须用新快照替换视图，并丢弃 seq 不大于快照的事件。
	h.core.SendMissed()
	d, err := sub.Next(ctx)
	if err != nil {
		t.Fatalf("next missed: %v", err)
	}
	for d.Kind != runtime.DeliveryMissed {
		d, err = sub.Next(ctx)
		if err != nil {
			t.Fatalf("next: %v", err)
		}
	}
	if d.Snapshot == nil {
		t.Fatal("missed must carry a snapshot")
	}
	if snap := sub.Snapshot(); snap.Epoch < 2 {
		t.Fatalf("missed should start a new epoch, got %d", snap.Epoch)
	}
	if got := sub.Snapshot().Seq; got != d.Snapshot.Seq {
		t.Fatalf("snapshot seq = %d, want %d", got, d.Snapshot.Seq)
	}
}

// 验收 2：启动回执丢失时关联原 Run，绝不自动重发。
func TestLostReceiptAssociatesInsteadOfResending(t *testing.T) {
	h := newHarness(t)
	claim := h.claim("run-1", []string{"claude"}, "/work/repo")
	if err := h.gate.Claim(claim); err != nil {
		t.Fatalf("claim: %v", err)
	}

	// 模拟端照常启动，但不回响应。
	h.core.DropNextResponse("terminal.run", 1)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := h.gate.StartOnce(ctx, claim, h.client.StartOnce)
	if err == nil {
		t.Fatal("expected a timeout without a receipt")
	}
	if !runtime.IsAmbiguousLaunch(err) {
		t.Fatalf("err = %v, want ambiguous", err)
	}
	if h.core.RunCount() != 1 {
		t.Fatalf("run count = %d, want 1 (core did start the program)", h.core.RunCount())
	}

	// 恢复流程只有查询权限。回执已丢失，又没有人工核查记录：
	// 即使 argv、目录、时间窗与标签全部吻合，也不能关联原 Run。
	obs := h.observe(true)
	dec := runtime.Reconcile(claim, obs)
	if dec.Action != runtime.ReconcileKeepUnknown {
		t.Fatalf("action = %s, reasons = %v", dec.Action, dec.Reasons)
	}
	if !slices.Contains(dec.Reasons, "no_binding_evidence") {
		t.Fatalf("reasons = %v", dec.Reasons)
	}
	if dec.MayResend() {
		t.Fatal("reconcile must never permit a resend")
	}

	// 按受控核对流程补上节点核查记录（独立证据）后，才关联原 Run，不新建执行。
	obs.Attestation = attestFromHarness(obs, claim)
	dec = runtime.Reconcile(claim, obs)
	if dec.Action != runtime.ReconcileAssociate {
		t.Fatalf("action = %s, reasons = %v", dec.Action, dec.Reasons)
	}
	if dec.Evidence != runtime.EvidenceAttestation {
		t.Fatalf("evidence = %s", dec.Evidence)
	}
	if dec.Address != "t1" {
		t.Fatalf("address = %s", dec.Address)
	}
	if dec.MayResend() {
		t.Fatal("reconcile must never permit a resend")
	}

	// 再次尝试发送必须被发送入口拒绝，观测到的启动次数仍是一次。
	if _, err := h.gate.StartOnce(ctx, claim, h.client.StartOnce); !runtime.IsKind(err, runtime.ErrLuwuAlreadyClaimed) {
		t.Fatalf("second send err = %v", err)
	}
	if h.gate.Attempts(claim.RunID) != 1 {
		t.Fatalf("attempts = %d, want 1", h.gate.Attempts(claim.RunID))
	}
	if h.core.RunCount() != 1 {
		t.Fatalf("run count = %d, want 1", h.core.RunCount())
	}
}

// 验收 2：记录丢失与运行时实例变化时保留 unknown。
func TestRecordLossKeepsUnknown(t *testing.T) {
	h := newHarness(t)
	claim := h.claim("run-2", []string{"claude"}, "/work/repo")
	if err := h.gate.Claim(claim); err != nil {
		t.Fatalf("claim: %v", err)
	}

	h.core.DropNextResponse("terminal.run", 1)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := h.gate.StartOnce(ctx, claim, h.client.StartOnce); err == nil {
		t.Fatal("expected a timeout without a receipt")
	}

	// 记录丢失：list 为空，但原进程可能仍在运行。
	h.core.WipeRecords()
	obs := h.observe(true)
	if len(obs.Terminals) != 0 {
		t.Fatalf("terminals = %d, want 0", len(obs.Terminals))
	}
	dec := runtime.Reconcile(claim, obs)
	if dec.Action != runtime.ReconcileKeepUnknown {
		t.Fatalf("action = %s, reasons = %v", dec.Action, dec.Reasons)
	}
	if dec.MayResend() {
		t.Fatal("an empty list must never permit a resend")
	}
	if h.core.RunCount() != 1 {
		t.Fatalf("run count = %d, want 1", h.core.RunCount())
	}

	// core 重启并保留记录：按固定发行版 CoreInfo 语义，core.id 是“永久随机 id，
	// 只在状态被清空时重置”，所以重启不改变它；但 core 进程 pid 换过，同样不能关联。
	h2 := newHarness(t)
	claim2 := h2.claim("run-3", []string{"claude"}, "/work/repo")
	if err := h2.gate.Claim(claim2); err != nil {
		t.Fatalf("claim: %v", err)
	}
	h2.core.DropNextResponse("terminal.run", 1)
	ctx2, cancel2 := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel2()
	if _, err := h2.gate.StartOnce(ctx2, claim2, h2.client.StartOnce); err == nil {
		t.Fatal("expected a timeout without a receipt")
	}
	h2.core.RestartCore(true)
	obs2 := h2.observe(true)
	if obs2.Identity.CoreID != claim2.IdentityAtSend.CoreID {
		t.Fatal("CoreInfo.id must survive a core restart; only wiping state resets it")
	}
	if obs2.Identity.CorePid == claim2.IdentityAtSend.CorePid {
		t.Fatal("core pid must change after a core restart")
	}
	dec2 := runtime.Reconcile(claim2, obs2)
	if dec2.Action != runtime.ReconcileKeepUnknown {
		t.Fatalf("action = %s, reasons = %v", dec2.Action, dec2.Reasons)
	}
	if !slices.Contains(dec2.Reasons, "core_process_changed") {
		t.Fatalf("reasons = %v", dec2.Reasons)
	}
	if dec2.MayResend() {
		t.Fatal("instance change must never permit a resend")
	}

	// 状态被清空：core.id 换新，旧地址与旧记录都不可信。
	h3 := newHarness(t)
	claim3 := h3.claim("run-3b", []string{"claude"}, "/work/repo")
	if err := h3.gate.Claim(claim3); err != nil {
		t.Fatalf("claim: %v", err)
	}
	h3.core.WipeState()
	obs3 := h3.observe(true)
	dec3 := runtime.Reconcile(claim3, obs3)
	if dec3.Action != runtime.ReconcileKeepUnknown {
		t.Fatalf("action = %s, reasons = %v", dec3.Action, dec3.Reasons)
	}
	if !slices.Contains(dec3.Reasons, "state_wiped_core_id_changed") {
		t.Fatalf("reasons = %v", dec3.Reasons)
	}
}

// attestFromHarness 模拟人工按受控核对流程写下的节点核查记录（独立证据）。
func attestFromHarness(obs runtime.NodeObservation, claim runtime.LaunchClaim) *runtime.Attestation {
	rec := obs.Terminals[0]
	pid := 0
	if rec.Pid != nil {
		pid = *rec.Pid
	}
	return &runtime.Attestation{
		Kind: runtime.AttestRunBoundToTerminal, Node: claim.Node, RunID: claim.RunID,
		Identity: obs.Identity,
		Address:  rec.Address, CreatedMs: rec.CreatedMs, Pid: pid,
		VerifiedAt: time.Now(), VerifiedBy: "operator", Note: "holder 现场核对",
	}
}

// 验收 2：控制服务重启后仍然不重发，并保留占用。
func TestControlServiceRestartNeverResends(t *testing.T) {
	h := newHarness(t)
	claim := h.claim("run-4", []string{"claude"}, "/work/repo")
	if err := h.gate.Claim(claim); err != nil {
		t.Fatalf("claim: %v", err)
	}
	h.core.DropNextResponse("terminal.run", 1)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := h.gate.StartOnce(ctx, claim, h.client.StartOnce); err == nil {
		t.Fatal("expected a timeout without a receipt")
	}

	// 控制服务重启：内存中的发送入口丢失，状态从持久记录恢复。
	restarted := runtime.NewLaunchGate()
	if err := restarted.Restore(claim); err != nil {
		t.Fatalf("restore after restart: %v", err)
	}
	// 持久阶段是 launch_unknown 且已经越过 claim：不得回到可发送。
	if _, err := restarted.StartOnce(ctx, claim, h.client.StartOnce); !runtime.IsKind(err, runtime.ErrLuwuAlreadyClaimed) {
		t.Fatalf("start after restart err = %v, want already claimed", err)
	}
	if h.core.RunCount() != 1 {
		t.Fatalf("run count = %d, want 1 after control restart", h.core.RunCount())
	}

	// 重启后仍可按现场核对原 Run：先因缺独立证据保留 unknown，补上核查记录后关联。
	obs := h.observe(true)
	if dec := runtime.Reconcile(claim, obs); dec.Action != runtime.ReconcileKeepUnknown {
		t.Fatalf("action = %s, reasons = %v", dec.Action, dec.Reasons)
	}
	obs.Attestation = attestFromHarness(obs, claim)
	dec := runtime.Reconcile(claim, obs)
	if dec.Action != runtime.ReconcileAssociate {
		t.Fatalf("action = %s, reasons = %v", dec.Action, dec.Reasons)
	}

	// 标志与阶段自相矛盾的恢复记录同样不得发送：入口按“可能已发送”占住资格。
	contradictory := h.claim("run-4b", []string{"codex"}, "/work/repo2")
	contradictory.Phase = runtime.PhasePrepared
	if err := restarted.Restore(contradictory); !runtime.IsKind(err, runtime.ErrLuwuNotClaimed) {
		t.Fatalf("restore of a contradictory record err = %v, want not claimed", err)
	}
	if _, err := restarted.StartOnce(h.ctx(), contradictory, h.client.StartOnce); err == nil {
		t.Fatal("contradictory record must not send")
	}
	if h.core.RunCount() != 1 {
		t.Fatalf("run count = %d, want 1 after a refused send", h.core.RunCount())
	}

	// 未越过 claim 的执行在重启后才允许首次发送，且只发一次。
	// 记录必须是可信完整的本地持久记录：零值或只剩 RunID 的恢复记录只能是 unknown。
	fresh := runtime.LaunchClaim{
		RequestID: "req-run-5", RunID: "run-5", Node: "node-a",
		RecordTrust: runtime.ClaimTrustLocalPersisted,
		Phase:       runtime.PhasePrepared, SendClaimed: false,
		ClaimedAt: time.Now(),
		Argv:      []string{"codex"}, Cwd: "/work/repo2",
		Labels: map[string]string{"luwu.run": "run-5"},
	}
	if dec := runtime.Reconcile(fresh, obs); dec.Action != runtime.ReconcileProvenNotStarted {
		t.Fatalf("pre-claim reconcile = %s", dec.Action)
	}
	if err := restarted.Claim(fresh); err != nil {
		t.Fatalf("claim fresh: %v", err)
	}
	fresh.SendClaimed = true
	// 与真实发送入口一致：越过 send claim 的同一次写入会推进阶段，
	// 标志与阶段必须自洽，否则记录自相矛盾、入口拒绝发送。
	fresh.Phase = runtime.PhaseSendClaimed
	fresh.IdentityAtSend = h.core.ProcessIdentity()
	if _, err := restarted.StartOnce(h.ctx(), fresh, h.client.StartOnce); err != nil {
		t.Fatalf("first send after restart: %v", err)
	}
	if h.core.RunCount() != 2 {
		t.Fatalf("run count = %d, want 2", h.core.RunCount())
	}
}

// 验收 3：区分原进程重新附加与 keep 产生的新 shell。
func TestKeepNewShellIsNotTheOriginalProcess(t *testing.T) {
	h := newHarness(t)
	ctx := h.ctx()

	rec, err := h.client.StartOnce(ctx, runtime.StartRequest{
		Node: "node-a", Argv: []string{"claude"}, Cwd: "/work/repo",
		Labels: map[string]string{"luwu.run": "run-1"}, NoParent: true,
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	before := runtime.ObservedTerminal{Record: rec.Record, Identity: h.core.ProcessIdentity()}

	// 1) 原进程仍在，节点进程身份连续：附加回到同一实例。
	cur, err := h.client.GetTerminal(ctx, runtime.TerminalRef{Node: "node-a", Address: "t1"})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	out := runtime.ClassifyReattach(before,
		runtime.ObservedTerminal{Record: cur, Identity: h.core.ProcessIdentity()}, nil)
	if out.Kind != runtime.ReattachOriginalProcess || !out.AgentSurvived {
		t.Fatalf("outcome = %+v", out)
	}

	// 2) keep 丢失原程序：记录仍 live，但程序已不在；此时只算等待新 shell。
	h.core.LoseProgram("t1")
	lost, err := h.client.GetTerminal(ctx, runtime.TerminalRef{Node: "node-a", Address: "t1"})
	if err != nil {
		t.Fatalf("get after loss: %v", err)
	}
	if lost.State != runtime.TerminalLive {
		t.Fatalf("lost record state = %s, want live", lost.State)
	}
	out = runtime.ClassifyReattach(before,
		runtime.ObservedTerminal{Record: lost, Identity: h.core.ProcessIdentity()}, nil)
	if out.Kind != runtime.ReattachAwaitingShell || out.AgentSurvived {
		t.Fatalf("after loss outcome = %+v", out)
	}

	// 3) keep 起了新 shell：地址相同，实例不同，不得显示为原 Agent 恢复。
	h.core.SpawnReplacement("t1", 5150)
	shell, err := h.client.GetTerminal(ctx, runtime.TerminalRef{Node: "node-a", Address: "t1"})
	if err != nil {
		t.Fatalf("get after restart: %v", err)
	}
	out = runtime.ClassifyReattach(before,
		runtime.ObservedTerminal{Record: shell, Identity: h.core.ProcessIdentity()}, nil)
	if out.Kind != runtime.ReattachReplaceShell || out.AgentSurvived {
		t.Fatalf("after replacement outcome = %+v", out)
	}
	if shell.CreatedMs == before.Record.CreatedMs {
		t.Fatal("new shell must have a different creation time in the fixture")
	}
	if shell.Address != before.Record.Address {
		t.Fatal("address is reused for the new shell")
	}

	// 4) 事件法：lost+restarted 判定新 shell；只 lost 只能算等待，不得说成已换壳。
	id := h.core.ProcessIdentity()
	blind := runtime.TerminalRecord{Address: "t1", State: runtime.TerminalLive}
	blindObs := runtime.ObservedTerminal{Record: blind, Identity: id}
	out = runtime.ClassifyReattach(blindObs, blindObs, []runtime.Event{
		{Seq: 1, Type: runtime.EventLost, Terminal: "t1"},
		{Seq: 2, Type: runtime.EventRestarted, Terminal: "t1"},
	})
	if out.Kind != runtime.ReattachReplaceShell || out.AgentSurvived {
		t.Fatalf("event based outcome = %+v", out)
	}
	out = runtime.ClassifyReattach(blindObs, blindObs, []runtime.Event{
		{Seq: 1, Type: runtime.EventLost, Terminal: "t1"},
	})
	if out.Kind != runtime.ReattachAwaitingShell || out.AgentSurvived {
		t.Fatalf("lost only outcome = %+v", out)
	}
}

// 验收 3：core 重启保留程序，但 core.id 不变而 core 进程换过，因此只能按 unknown 处理。
func TestCoreCrashKeepsProcessButMarksHistory(t *testing.T) {
	h := newHarness(t)
	ctx := h.ctx()

	rec, err := h.client.StartOnce(ctx, runtime.StartRequest{
		Node: "node-a", Argv: []string{"claude"}, Cwd: "/work/repo", NoParent: true,
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	before := runtime.ObservedTerminal{Record: rec.Record, Identity: h.core.ProcessIdentity()}

	h.core.RestartCore(true)
	after, err := h.client.GetTerminal(ctx, runtime.TerminalRef{Node: "node-a", Address: "t1"})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if after.Screen != runtime.ScreenInexact {
		t.Fatalf("screen = %s, want inexact", after.Screen)
	}
	identityAfter := h.core.ProcessIdentity()
	if identityAfter.CoreID != before.Identity.CoreID {
		t.Fatal("CoreInfo.id must survive a core restart")
	}
	if identityAfter.CorePid == before.Identity.CorePid {
		t.Fatal("core pid must change after the restart")
	}
	out := runtime.ClassifyReattach(before,
		runtime.ObservedTerminal{Record: after, Identity: identityAfter}, nil)
	if out.Kind != runtime.ReattachUnknown {
		t.Fatalf("outcome = %+v", out)
	}
	if out.AgentSurvived {
		t.Fatal("a changed core process cannot prove the agent survived")
	}
	if !out.ScreenMayBeIncomplete {
		t.Fatal("inexact screen must be reported")
	}
}
