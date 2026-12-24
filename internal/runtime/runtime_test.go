package runtime

import (
	"context"
	"slices"
	"testing"
	"time"
)

func fullHello() HelloInfo {
	keeps := true
	return HelloInfo{
		Generation:              PinnedGeneration,
		Version:                 PinnedVersion,
		Methods:                 slices.Clone(RequiredMethods),
		Features:                []string{"automatic_input", "resize_notifications"},
		CoreID:                  "core-1",
		CoreName:                "host",
		Framed:                  true,
		KeepsRunningAfterLogout: &keeps,
		ObservedAt:              time.Unix(1798600000, 0).UTC(),
	}
}

// 验收 1：握手与能力核对。异常版本明确拒绝或标明降级。
func TestEvaluateHello(t *testing.T) {
	want := DefaultHelloExpectation()

	t.Run("fixed release is compatible", func(t *testing.T) {
		rep := EvaluateHello(fullHello(), want)
		if rep.Decision != Compatible {
			t.Fatalf("decision = %s, degradations=%v", rep.Decision, rep.Degradations)
		}
		if len(rep.Degradations) != 0 {
			t.Fatalf("unexpected degradations: %v", rep.Degradations)
		}
		if !rep.VersionVerified {
			t.Fatal("version should be verified")
		}
	})

	t.Run("other generation is rejected", func(t *testing.T) {
		h := fullHello()
		h.Generation = 2
		rep := EvaluateHello(h, want)
		if rep.Decision != Rejected {
			t.Fatalf("decision = %s, want rejected", rep.Decision)
		}
		if !slices.Contains(rep.Reasons, "unexpected_generation") {
			t.Fatalf("reasons = %v", rep.Reasons)
		}
	})

	t.Run("missing required method is rejected", func(t *testing.T) {
		h := fullHello()
		h.Methods = slices.DeleteFunc(h.Methods, func(m string) bool { return m == "terminal.attach" })
		rep := EvaluateHello(h, want)
		if rep.Decision != Rejected {
			t.Fatalf("decision = %s, want rejected", rep.Decision)
		}
		if !slices.Equal(rep.MissingMethods, []string{"terminal.attach"}) {
			t.Fatalf("missing = %v", rep.MissingMethods)
		}
	})

	t.Run("no framed mode is rejected", func(t *testing.T) {
		h := fullHello()
		h.Framed = false
		if rep := EvaluateHello(h, want); rep.Decision != Rejected {
			t.Fatalf("decision = %s, want rejected", rep.Decision)
		}
	})

	t.Run("same generation other patch is degraded not accepted silently", func(t *testing.T) {
		h := fullHello()
		h.Version = "0.1.24"
		rep := EvaluateHello(h, want)
		if rep.Decision != Degraded {
			t.Fatalf("decision = %s, want degraded", rep.Decision)
		}
		if rep.VersionVerified {
			t.Fatal("version must not be marked verified")
		}
		if !slices.Contains(rep.Degradations, "version_not_pinned:0.1.24") {
			t.Fatalf("degradations = %v", rep.Degradations)
		}
	})

	t.Run("unknown feature is degraded and recorded", func(t *testing.T) {
		h := fullHello()
		h.Features = append(h.Features, "size_control")
		rep := EvaluateHello(h, want)
		if rep.Decision != Degraded {
			t.Fatalf("decision = %s, want degraded", rep.Decision)
		}
		if !slices.Equal(rep.UnknownFeatures, []string{"size_control"}) {
			t.Fatalf("unknown features = %v", rep.UnknownFeatures)
		}
	})

	t.Run("unconfirmed features are degraded", func(t *testing.T) {
		h := fullHello()
		h.Features = nil
		rep := EvaluateHello(h, want)
		if rep.Decision != Degraded {
			t.Fatalf("decision = %s, want degraded", rep.Decision)
		}
		for _, d := range []string{"automatic_input_unconfirmed", "resize_notifications_unconfirmed"} {
			if !slices.Contains(rep.Degradations, d) {
				t.Fatalf("missing degradation %s in %v", d, rep.Degradations)
			}
		}
	})

	t.Run("unknown logout survival is never a pass", func(t *testing.T) {
		h := fullHello()
		h.KeepsRunningAfterLogout = nil
		rep := EvaluateHello(h, want)
		if rep.Decision != Degraded {
			t.Fatalf("decision = %s, want degraded", rep.Decision)
		}
		if !slices.Contains(rep.Degradations, "keeps_running_after_logout_unknown") {
			t.Fatalf("degradations = %v", rep.Degradations)
		}
	})

	t.Run("extension methods are recorded but grant nothing", func(t *testing.T) {
		h := fullHello()
		h.Methods = append(h.Methods, "stream.open")
		rep := EvaluateHello(h, want)
		if rep.Decision != Compatible {
			t.Fatalf("decision = %s, degradations=%v", rep.Decision, rep.Degradations)
		}
		if !slices.Equal(rep.ExtensionMethods, []string{"stream.open"}) {
			t.Fatalf("extension methods = %v", rep.ExtensionMethods)
		}
	})
}

func TestCapabilitySnapshotAllowsDispatch(t *testing.T) {
	rejected := CapabilitySnapshot{Report: CapabilityReport{Decision: Rejected}}
	if rejected.AllowsDispatch() {
		t.Fatal("rejected snapshot must not allow dispatch")
	}
	degraded := CapabilitySnapshot{
		Hello:  HelloInfo{Features: []string{"automatic_input"}},
		Report: CapabilityReport{Decision: Degraded},
	}
	if !degraded.AllowsDispatch() {
		t.Fatal("degraded snapshot should still allow dispatch")
	}
	if !degraded.AutomaticInputConfirmed() {
		t.Fatal("automatic_input should be confirmed")
	}
	if degraded.ResizeNotificationsConfirmed() {
		t.Fatal("resize_notifications was not declared")
	}
}

// 验收 2：唯一发送资格与自动重发禁令。
func TestLaunchGateSendsAtMostOnce(t *testing.T) {
	gate := NewLaunchGate()
	claim := LaunchClaim{
		RequestID: "req-1", RunID: "run-1", Node: "node-a",
		Phase: PhaseSendClaimed, SendClaimed: true,
		ClaimedAt: time.Unix(1798600000, 0).UTC(),
		Argv:      []string{"claude"}, Cwd: "/work/repo", Labels: map[string]string{"luwu.run": "run-1"},
	}

	calls := 0
	send := func(ctx context.Context, req StartRequest) (StartReceipt, error) {
		calls++
		return StartReceipt{Address: "t7", CoreID: "core-1"}, nil
	}

	if err := gate.Claim(claim); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if _, err := gate.StartOnce(context.Background(), claim, send); err != nil {
		t.Fatalf("first send: %v", err)
	}
	if _, err := gate.StartOnce(context.Background(), claim, send); !IsKind(err, ErrLuwuAlreadyClaimed) {
		t.Fatalf("second send err = %v, want already claimed", err)
	}
	if calls != 1 {
		t.Fatalf("send called %d times, want 1", calls)
	}
	if gate.Attempts(claim.RunID) != 1 {
		t.Fatalf("attempts = %d", gate.Attempts(claim.RunID))
	}
}

func TestLaunchGateRefusesUnclaimedAndRetriesNothing(t *testing.T) {
	gate := NewLaunchGate()
	claim := LaunchClaim{
		RunID: "run-2", Phase: PhasePrepared, SendClaimed: false,
		Argv: []string{"codex"},
	}
	if err := gate.Claim(claim); err != nil {
		t.Fatalf("claim: %v", err)
	}
	calls := 0
	send := func(ctx context.Context, req StartRequest) (StartReceipt, error) {
		calls++
		return StartReceipt{}, nil
	}
	if _, err := gate.StartOnce(context.Background(), claim, send); !IsKind(err, ErrLuwuNotClaimed) {
		t.Fatalf("err = %v, want not claimed", err)
	}
	if calls != 0 {
		t.Fatalf("send called %d times before claim, want 0", calls)
	}

	claim.SendClaimed = true
	ambig := func(ctx context.Context, req StartRequest) (StartReceipt, error) {
		calls++
		return StartReceipt{}, &Error{Kind: ErrLuwuTimeout, Message: "no receipt"}
	}
	_, err := gate.StartOnce(context.Background(), claim, ambig)
	if !IsAmbiguousLaunch(err) {
		t.Fatalf("err = %v, want ambiguous", err)
	}
	// 结果不明之后同样不得再发。
	if _, err := gate.StartOnce(context.Background(), claim, send); !IsKind(err, ErrLuwuAlreadyClaimed) {
		t.Fatalf("retry err = %v, want already claimed", err)
	}
	if calls != 1 {
		t.Fatalf("send called %d times, want 1", calls)
	}
}

func TestIsAmbiguousLaunch(t *testing.T) {
	ambiguous := []error{
		&Error{Kind: ErrLuwuTimeout},
		&Error{Kind: ErrUnreachable},
		&Error{Kind: ErrLuwuStreamClosed},
		&Error{Kind: ErrLuwuDecode},
		// 未标准化错误按不明处理，避免把陌生错误当成“没启动”。
		errBare{},
	}
	definite := []error{
		&Error{Kind: ErrSpawnFailed},
		&Error{Kind: ErrInvalidParams},
		&Error{Kind: ErrNameTaken},
		&Error{Kind: ErrLuwuNotClaimed},
	}
	for _, err := range ambiguous {
		if !IsAmbiguousLaunch(err) {
			t.Errorf("%v should be ambiguous", err)
		}
	}
	for _, err := range definite {
		if IsAmbiguousLaunch(err) {
			t.Errorf("%v should be definite", err)
		}
	}
}

type errBare struct{}

func (errBare) Error() string { return "connection reset by peer" }

func claimForReconcile() LaunchClaim {
	return LaunchClaim{
		RequestID: "req-1", RunID: "run-1", Node: "node-a",
		Phase: PhaseLaunchUnknown, SendClaimed: true,
		ClaimedAt:    time.Unix(1798600000, 0).UTC(),
		Argv:         []string{"claude"},
		Cwd:          "/work/repo",
		Labels:       map[string]string{"luwu.run": "run-1"},
		CoreIDAtSend: "core-1",
	}
}

func candidateRecord(createdMs int64) TerminalRecord {
	pid := 4242
	return TerminalRecord{
		Address:   "t7",
		Labels:    map[string]string{"luwu.run": "run-1"},
		Argv:      []string{"claude"},
		Cwd:       "/work/repo",
		State:     TerminalLive,
		CreatedMs: createdMs,
		Pid:       &pid,
		Screen:    ScreenExact,
	}
}

// 验收 2：回执丢失与记录丢失时，无法证明身份就保留 unknown 且禁止自动重发。
func TestReconcileKeepsUnknown(t *testing.T) {
	claim := claimForReconcile()
	now := time.Unix(1798600010, 0).UTC()

	t.Run("never claimed is proven not started", func(t *testing.T) {
		c := claim
		c.SendClaimed = false
		c.Phase = PhasePrepared
		dec := Reconcile(c, NodeObservation{Node: "node-a", Reachable: true, CoreID: "core-1"})
		if dec.Action != ReconcileProvenNotStarted {
			t.Fatalf("action = %s", dec.Action)
		}
		if dec.MayResend() {
			t.Fatal("reconcile must never permit a resend")
		}
	})

	t.Run("unreachable node keeps unknown", func(t *testing.T) {
		dec := Reconcile(claim, NodeObservation{Node: "node-a", Reachable: false})
		if dec.Action != ReconcileKeepUnknown {
			t.Fatalf("action = %s", dec.Action)
		}
		if !slices.Contains(dec.Reasons, "node_unreachable") {
			t.Fatalf("reasons = %v", dec.Reasons)
		}
	})

	t.Run("empty list alone never proves not started", func(t *testing.T) {
		dec := Reconcile(claim, NodeObservation{
			Node: "node-a", Reachable: true, CoreID: "core-1",
			Terminals: nil, ObservedAt: now,
		})
		if dec.Action != ReconcileKeepUnknown {
			t.Fatalf("action = %s", dec.Action)
		}
		if !slices.Contains(dec.Reasons, "no_matching_terminal") {
			t.Fatalf("reasons = %v", dec.Reasons)
		}
	})

	t.Run("runtime instance change keeps unknown", func(t *testing.T) {
		dec := Reconcile(claim, NodeObservation{
			Node: "node-a", Reachable: true, CoreID: "core-1-r",
			Terminals:  []TerminalRecord{candidateRecord(claim.ClaimedAt.UnixMilli() + 500)},
			ObservedAt: now,
		})
		if dec.Action != ReconcileKeepUnknown {
			t.Fatalf("action = %s", dec.Action)
		}
		if !slices.Contains(dec.Reasons, "runtime_instance_changed") {
			t.Fatalf("reasons = %v", dec.Reasons)
		}
	})

	t.Run("unordered args do not correlate", func(t *testing.T) {
		rec := candidateRecord(claim.ClaimedAt.UnixMilli() + 500)
		rec.Argv = []string{"claude", "--resume"}
		dec := Reconcile(claim, NodeObservation{
			Node: "node-a", Reachable: true, CoreID: "core-1",
			Terminals: []TerminalRecord{rec}, ObservedAt: now,
		})
		if dec.Action != ReconcileKeepUnknown {
			t.Fatalf("action = %s", dec.Action)
		}
	})

	t.Run("single correlated candidate associates the same run", func(t *testing.T) {
		rec := candidateRecord(claim.ClaimedAt.UnixMilli() + 500)
		dec := Reconcile(claim, NodeObservation{
			Node: "node-a", Reachable: true, CoreID: "core-1",
			Terminals: []TerminalRecord{rec}, ObservedAt: now,
		})
		if dec.Action != ReconcileAssociate {
			t.Fatalf("action = %s reasons=%v", dec.Action, dec.Reasons)
		}
		if dec.Address != "t7" || dec.Incarnation.Pid != 4242 {
			t.Fatalf("decision = %+v", dec)
		}
		if dec.MayResend() {
			t.Fatal("associating must not permit a resend")
		}
	})

	t.Run("two candidates need an operator", func(t *testing.T) {
		a := candidateRecord(claim.ClaimedAt.UnixMilli() + 500)
		b := candidateRecord(claim.ClaimedAt.UnixMilli() + 600)
		b.Address = "t8"
		dec := Reconcile(claim, NodeObservation{
			Node: "node-a", Reachable: true, CoreID: "core-1",
			Terminals: []TerminalRecord{a, b}, ObservedAt: now,
		})
		if dec.Action != ReconcileAwaitOperator {
			t.Fatalf("action = %s", dec.Action)
		}
	})

	t.Run("finished candidate proves an end but not a free slot", func(t *testing.T) {
		rec := candidateRecord(claim.ClaimedAt.UnixMilli() + 500)
		rec.State = TerminalFinished
		rec.Reason = ReasonExited
		dec := Reconcile(claim, NodeObservation{
			Node: "node-a", Reachable: true, CoreID: "core-1",
			Terminals: []TerminalRecord{rec}, ObservedAt: now,
		})
		if dec.Action != ReconcileProvenEnded {
			t.Fatalf("action = %s", dec.Action)
		}
	})

	t.Run("missing instance at send time keeps unknown", func(t *testing.T) {
		c := claim
		c.CoreIDAtSend = ""
		rec := candidateRecord(c.ClaimedAt.UnixMilli() + 500)
		dec := Reconcile(c, NodeObservation{
			Node: "node-a", Reachable: true, CoreID: "core-1",
			Terminals: []TerminalRecord{rec}, ObservedAt: now,
		})
		if dec.Action != ReconcileKeepUnknown {
			t.Fatalf("action = %s", dec.Action)
		}
		if !slices.Contains(dec.Reasons, "no_runtime_instance_recorded_at_send") {
			t.Fatalf("reasons = %v", dec.Reasons)
		}
	})
}

// 验收 3：区分原进程重新附加与 keep 产生的新 shell。
func TestClassifyReattach(t *testing.T) {
	before := candidateRecord(1798600000000)

	t.Run("same incarnation is the original process", func(t *testing.T) {
		after := before.Clone()
		out := ClassifyReattach(before, "core-1", after, "core-1", nil)
		if out.Kind != ReattachOriginalProcess || !out.AgentSurvived {
			t.Fatalf("outcome = %+v", out)
		}
	})

	t.Run("core crash keeps the process but history may be inexact", func(t *testing.T) {
		after := before.Clone()
		after.Screen = ScreenInexact
		out := ClassifyReattach(before, "core-1", after, "core-1", nil)
		if out.Kind != ReattachOriginalProcess {
			t.Fatalf("outcome = %+v", out)
		}
		if !out.ScreenMayBeIncomplete {
			t.Fatal("inexact screen must be reported")
		}
	})

	t.Run("lost event means the program is gone", func(t *testing.T) {
		after := before.Clone()
		ev := Event{Seq: 22, Type: EventLost, Terminal: "t7"}
		out := ClassifyReattach(before, "core-1", after, "core-1", []Event{ev})
		if out.Kind != ReattachReplaceShell || out.AgentSurvived {
			t.Fatalf("outcome = %+v", out)
		}
	})

	t.Run("restarted event is a new shell", func(t *testing.T) {
		after := before.Clone()
		newPid := 5150
		after.Pid = &newPid
		after.CreatedMs = 1798601000000
		ev := Event{Seq: 23, Type: EventRestarted, Terminal: "t7"}
		out := ClassifyReattach(before, "core-1", after, "core-1", []Event{ev})
		if out.Kind != ReattachReplaceShell || out.AgentSurvived {
			t.Fatalf("outcome = %+v", out)
		}
		if out.Reasons[0] != "event_restarted" {
			t.Fatalf("reasons = %v", out.Reasons)
		}
	})

	t.Run("pid change without events is still a new shell", func(t *testing.T) {
		after := before.Clone()
		newPid := 5150
		after.Pid = &newPid
		out := ClassifyReattach(before, "core-1", after, "core-1", nil)
		if out.Kind != ReattachReplaceShell || out.AgentSurvived {
			t.Fatalf("outcome = %+v", out)
		}
	})

	t.Run("record waiting for its new shell is not the original", func(t *testing.T) {
		after := before.Clone()
		after.Reason = ReasonHolderLost
		out := ClassifyReattach(before, "core-1", after, "core-1", nil)
		if out.Kind != ReattachReplaceShell || out.AgentSurvived {
			t.Fatalf("outcome = %+v", out)
		}
	})

	t.Run("finished record cannot be reattached", func(t *testing.T) {
		after := before.Clone()
		after.State = TerminalFinished
		after.Reason = ReasonExited
		out := ClassifyReattach(before, "core-1", after, "core-1", nil)
		if out.Kind != ReattachGone {
			t.Fatalf("outcome = %+v", out)
		}
	})

	t.Run("missing identity elements stay unknown", func(t *testing.T) {
		after := before.Clone()
		after.Pid = nil
		out := ClassifyReattach(before, "core-1", after, "core-1", nil)
		if out.Kind != ReattachUnknown {
			t.Fatalf("outcome = %+v", out)
		}
		if out.AgentSurvived {
			t.Fatal("unknown must never claim the agent survived")
		}
	})

	t.Run("changed runtime instance stays unknown", func(t *testing.T) {
		after := before.Clone()
		out := ClassifyReattach(before, "core-1", after, "core-1-r", nil)
		if out.Kind != ReattachUnknown {
			t.Fatalf("outcome = %+v", out)
		}
	})
}

// 四类事实必须分得开。
func TestFactsStaySeparate(t *testing.T) {
	now := time.Unix(1798600000, 0).UTC()

	noReport := TerminalRecord{Address: "t7", State: TerminalLive, Reported: false}
	agent := AgentFromRecord(noReport, now)
	if agent.Status != AgentUnreported {
		t.Fatalf("unreported agent = %s, want unreported", agent.Status)
	}

	done := TerminalRecord{
		Address: "t7", State: TerminalLive, Reported: true, StatusMs: ptrInt64(1798600000000),
		Status: &StatusReport{State: "done"},
	}
	if got := AgentFromRecord(done, now); got.Status != AgentTurnDone {
		t.Fatalf("agent = %s", got.Status)
	}
	// 本轮结束不等于进程退出。
	if got := ProcessFromRecord(done, now); got.Status != ProcessRunning {
		t.Fatalf("process = %s, want running", got.Status)
	}

	finished := TerminalRecord{Address: "t7", State: TerminalFinished, Reason: ReasonExited}
	proc := ProcessFromRecord(finished, now)
	if proc.Status != ProcessExited || proc.Ambiguous() {
		t.Fatalf("process = %+v", proc)
	}

	// keep 等待新 shell：live 记录但原程序已不在。
	waiting := TerminalRecord{Address: "t7", State: TerminalLive, Reason: ReasonSignaled}
	if got := ProcessFromRecord(waiting, now); got.Status != ProcessUnknown {
		t.Fatalf("process = %s, want unknown", got.Status)
	}

	// spawn_pending 可能已经在运行。
	pending := TerminalRecord{Address: "t7", State: TerminalLive, Reason: ReasonSpawnPending}
	if got := ProcessFromRecord(pending, now); got.Status != ProcessLaunchUnknown || !got.Ambiguous() {
		t.Fatalf("process = %+v, want launch_unknown", got)
	}
}

func TestFlowWindow(t *testing.T) {
	w := NewFlowWindow()
	if w.Credit() != InitialCreditBytes {
		t.Fatalf("initial credit = %d", w.Credit())
	}
	// 按字节计费：一个 4 字节的中文字符算 4 字节。
	if err := w.Take(InitialCreditBytes); err != nil {
		t.Fatalf("take: %v", err)
	}
	if err := w.Take(1); err != ErrCreditExhausted {
		t.Fatalf("over-credit err = %v", err)
	}
	if w.Behind() != InitialCreditBytes {
		t.Fatalf("behind = %d", w.Behind())
	}
	w.Consume(InitialCreditBytes)
	w.Grant(InitialCreditBytes) // 额度恢复
	// viewer 提前授权但迟迟不消费：落后量持续累积，超过 4 MiB 时以重绘代替积压。
	for i := 0; i < 17; i++ { // 17 * 256 KiB = 4.25 MiB
		w.Grant(InitialCreditBytes)
		if err := w.Take(InitialCreditBytes); err != nil {
			t.Fatalf("take %d: %v", i, err)
		}
	}
	if !w.MustRepaint() {
		t.Fatalf("behind = %d, expected repaint threshold crossed", w.Behind())
	}
	w.Repaint()
	if w.Behind() != 0 || w.Credit() < InitialCreditBytes {
		t.Fatalf("after repaint: credit=%d behind=%d", w.Credit(), w.Behind())
	}
}

func TestQueueIsBounded(t *testing.T) {
	q := NewQueue()
	if err := q.Push(make([]byte, BridgeHighWaterBytes+1)); err != nil {
		t.Fatalf("push: %v", err)
	}
	if !q.AboveHighWater() {
		t.Fatal("queue should be above high water")
	}
	if err := q.Push(make([]byte, BridgeHardCapBytes)); err != ErrCreditExhausted {
		t.Fatalf("over hard cap err = %v", err)
	}
	if got := q.Pop(16); len(got) != 16 {
		t.Fatalf("pop = %d bytes", len(got))
	}
	q.Dropped()
	if q.Len() != 0 {
		t.Fatalf("len after drop = %d", q.Len())
	}
}

func TestTerminalRecordClone(t *testing.T) {
	pid := 4242
	rec := TerminalRecord{
		Address: "t7",
		Labels:  map[string]string{"a": "b"},
		Argv:    []string{"claude"},
		Pid:     &pid,
	}
	clone := rec.Clone()
	clone.Labels["a"] = "changed"
	*clone.Pid = 1
	if rec.Labels["a"] != "b" {
		t.Fatal("clone shares labels map")
	}
	if pid != 4242 {
		t.Fatal("clone shares pid pointer")
	}
}

func ptrInt64(v int64) *int64 { return &v }
