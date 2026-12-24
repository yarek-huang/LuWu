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
		RecordTrust: ClaimTrustLocalPersisted,
		Phase:       PhaseSendClaimed, SendClaimed: true,
		ClaimedAt: time.Unix(1798600000, 0).UTC(),
		Argv:      []string{"claude"}, Cwd: "/work/repo", Labels: map[string]string{"luwu.run": "run-1"},
	}

	calls := 0
	send := func(ctx context.Context, req StartRequest) (StartReceipt, error) {
		calls++
		return StartReceipt{Address: "t7", Identity: testIdentity()}, nil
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
		RunID: "run-2", Node: "node-a", RecordTrust: ClaimTrustLocalPersisted,
		ClaimedAt: time.Unix(1798600000, 0).UTC(),
		Phase:     PhasePrepared, SendClaimed: false,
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
	claim.Phase = PhaseSendClaimed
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

// 返修：发送入口（Claim/StartOnce）与恢复（Restore）都不接受零值、只有 ID、
// 来源不明或自相矛盾的记录；不可信的记录一旦出现，这次执行从此不再可发送。
func TestLaunchGateRefusesUntrustedRecords(t *testing.T) {
	ctx := context.Background()

	t.Run("claim refuses zero value and untrusted records", func(t *testing.T) {
		for _, c := range []LaunchClaim{
			{},
			{RunID: "run-x"},
			trustedClaimForTest("run-x", PhasePrepared, false),
		} {
			c.RecordTrust = ClaimTrustUnspecified
			if err := NewLaunchGate().Claim(c); !IsKind(err, ErrLuwuNotClaimed) {
				t.Fatalf("claim(%+v) err = %v, want not claimed", c, err)
			}
		}
		// 可信记录才建立发送资格。
		if err := NewLaunchGate().Claim(trustedClaimForTest("run-x", PhasePrepared, false)); err != nil {
			t.Fatalf("trusted claim: %v", err)
		}
	})

	t.Run("start once refuses a zero value claim", func(t *testing.T) {
		gate := NewLaunchGate()
		if err := gate.Claim(trustedClaimForTest("run-6", PhasePrepared, false)); err != nil {
			t.Fatalf("claim: %v", err)
		}
		calls := 0
		count := func(ctx context.Context, req StartRequest) (StartReceipt, error) {
			calls++
			return StartReceipt{}, nil
		}
		if _, err := gate.StartOnce(ctx, LaunchClaim{}, count); !IsKind(err, ErrLuwuNotClaimed) {
			t.Fatalf("err = %v, want not claimed", err)
		}
		// 只有 RunID 的记录同样不能驱动发送。
		if _, err := gate.StartOnce(ctx, LaunchClaim{RunID: "run-6"}, count); !IsKind(err, ErrLuwuNotClaimed) {
			t.Fatalf("err = %v, want not claimed", err)
		}
		// 阶段与标志自相矛盾的可信记录也不能发送。
		if _, err := gate.StartOnce(ctx, trustedClaimForTest("run-6", PhasePrepared, true), count); !IsKind(err, ErrLuwuNotClaimed) {
			t.Fatalf("err = %v, want not claimed", err)
		}
		// 阶段缺失或写坏同样算自相矛盾：不能读成“已越过发送”。
		if _, err := gate.StartOnce(ctx, trustedClaimForTest("run-6", "", true), count); !IsKind(err, ErrLuwuNotClaimed) {
			t.Fatalf("err = %v, want not claimed", err)
		}
		if _, err := gate.StartOnce(ctx, trustedClaimForTest("run-6", "half_written", true), count); !IsKind(err, ErrLuwuNotClaimed) {
			t.Fatalf("err = %v, want not claimed", err)
		}
		if calls != 0 {
			t.Fatalf("send called %d times, want 0", calls)
		}
	})

	t.Run("restore of a zero value record refuses and leaves nothing sendable", func(t *testing.T) {
		gate := NewLaunchGate()
		if err := gate.Restore(LaunchClaim{}); !IsKind(err, ErrLuwuNotClaimed) {
			t.Fatalf("err = %v, want not claimed", err)
		}
		calls := 0
		if _, err := gate.StartOnce(ctx, LaunchClaim{}, func(ctx context.Context, req StartRequest) (StartReceipt, error) {
			calls++
			return StartReceipt{}, nil
		}); !IsKind(err, ErrLuwuNotClaimed) {
			t.Fatalf("err = %v, want not claimed", err)
		}
		if calls != 0 {
			t.Fatalf("send called %d times, want 0", calls)
		}
	})

	t.Run("restore of an untrusted record blocks the run for good", func(t *testing.T) {
		gate := NewLaunchGate()
		// 持久记录只剩 RunID：来源已不可信，不能当成“还没发过”。
		if err := gate.Restore(LaunchClaim{RunID: "run-7"}); !IsKind(err, ErrLuwuNotClaimed) {
			t.Fatalf("err = %v, want not claimed", err)
		}
		calls := 0
		count := func(ctx context.Context, req StartRequest) (StartReceipt, error) {
			calls++
			return StartReceipt{}, nil
		}
		// 之后即便拿到一份字段齐全、已越过 claim 的记录，也不得发送。
		if err := gate.Claim(trustedClaimForTest("run-7", PhaseSendClaimed, true)); !IsKind(err, ErrLuwuAlreadyClaimed) {
			t.Fatalf("claim err = %v, want already claimed", err)
		}
		if _, err := gate.StartOnce(ctx, trustedClaimForTest("run-7", PhaseSendClaimed, true), count); !IsKind(err, ErrLuwuAlreadyClaimed) {
			t.Fatalf("err = %v, want already claimed", err)
		}
		if calls != 0 {
			t.Fatalf("send called %d times, want 0", calls)
		}
	})

	t.Run("restore of a contradictory record blocks the run for good", func(t *testing.T) {
		gate := NewLaunchGate()
		// 标志说没发过，阶段却已越过 send claim：记录自相矛盾。
		contradictory := trustedClaimForTest("run-8", PhaseSendClaimed, false)
		if err := gate.Restore(contradictory); !IsKind(err, ErrLuwuNotClaimed) {
			t.Fatalf("err = %v, want not claimed", err)
		}
		calls := 0
		count := func(ctx context.Context, req StartRequest) (StartReceipt, error) {
			calls++
			return StartReceipt{}, nil
		}
		if _, err := gate.StartOnce(ctx, trustedClaimForTest("run-8", PhaseSendClaimed, true), count); !IsKind(err, ErrLuwuAlreadyClaimed) {
			t.Fatalf("err = %v, want already claimed", err)
		}
		if calls != 0 {
			t.Fatalf("send called %d times, want 0", calls)
		}
	})

	t.Run("restore of a send-claimed record with no phase blocks the run for good", func(t *testing.T) {
		gate := NewLaunchGate()
		// 标志说已越过发送、阶段却没写下来：记录自相矛盾，按“可能已发送”处理。
		if err := gate.Restore(trustedClaimForTest("run-12", "", true)); !IsKind(err, ErrLuwuNotClaimed) {
			t.Fatalf("err = %v, want not claimed", err)
		}
		calls := 0
		count := func(ctx context.Context, req StartRequest) (StartReceipt, error) {
			calls++
			return StartReceipt{}, nil
		}
		if err := gate.Claim(trustedClaimForTest("run-12", PhaseSendClaimed, true)); !IsKind(err, ErrLuwuAlreadyClaimed) {
			t.Fatalf("claim err = %v, want already claimed", err)
		}
		if _, err := gate.StartOnce(ctx, trustedClaimForTest("run-12", PhaseSendClaimed, true), count); !IsKind(err, ErrLuwuAlreadyClaimed) {
			t.Fatalf("err = %v, want already claimed", err)
		}
		if calls != 0 {
			t.Fatalf("send called %d times, want 0", calls)
		}
	})

	t.Run("restore of a trusted pre-send record still allows one send", func(t *testing.T) {
		gate := NewLaunchGate()
		if err := gate.Restore(trustedClaimForTest("run-9", PhasePrepared, false)); err != nil {
			t.Fatalf("restore: %v", err)
		}
		calls := 0
		count := func(ctx context.Context, req StartRequest) (StartReceipt, error) {
			calls++
			return StartReceipt{Address: "t7", Identity: testIdentity()}, nil
		}
		ready := trustedClaimForTest("run-9", PhaseSendClaimed, true)
		if err := gate.Claim(ready); err != nil {
			t.Fatalf("claim: %v", err)
		}
		if _, err := gate.StartOnce(ctx, ready, count); err != nil {
			t.Fatalf("first send: %v", err)
		}
		if _, err := gate.StartOnce(ctx, ready, count); !IsKind(err, ErrLuwuAlreadyClaimed) {
			t.Fatalf("second send err = %v, want already claimed", err)
		}
		if calls != 1 {
			t.Fatalf("send called %d times, want 1", calls)
		}
	})

	t.Run("restore of a send-claimed record never sends again", func(t *testing.T) {
		gate := NewLaunchGate()
		sent := trustedClaimForTest("run-10", PhaseLaunchUnknown, true)
		if err := gate.Restore(sent); err != nil {
			t.Fatalf("restore: %v", err)
		}
		calls := 0
		if _, err := gate.StartOnce(ctx, sent, func(ctx context.Context, req StartRequest) (StartReceipt, error) {
			calls++
			return StartReceipt{}, nil
		}); !IsKind(err, ErrLuwuAlreadyClaimed) {
			t.Fatalf("err = %v, want already claimed", err)
		}
		if calls != 0 {
			t.Fatalf("send called %d times, want 0", calls)
		}
	})

	t.Run("bare zero value gate state stays untouched by a refused restore", func(t *testing.T) {
		// Restore 拒绝零值记录时，不能顺手把空 RunID 记成“已发送”。
		gate := NewLaunchGate()
		if err := gate.Restore(LaunchClaim{}); !IsKind(err, ErrLuwuNotClaimed) {
			t.Fatalf("err = %v, want not claimed", err)
		}
		// 一份全新的执行仍然可以正常取得资格并发送一次。
		fresh := trustedClaimForTest("run-11", PhaseSendClaimed, true)
		if err := gate.Claim(fresh); err != nil {
			t.Fatalf("claim: %v", err)
		}
		calls := 0
		if _, err := gate.StartOnce(ctx, fresh, func(ctx context.Context, req StartRequest) (StartReceipt, error) {
			calls++
			return StartReceipt{}, nil
		}); err != nil {
			t.Fatalf("send: %v", err)
		}
		if calls != 1 {
			t.Fatalf("send called %d times, want 1", calls)
		}
	})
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

func testIdentity() NodeProcessIdentity {
	return NodeProcessIdentity{
		CoreID:         "core-1",
		CorePid:        4242,
		CoreUptimeMs:   3600000, // core 已运行一小时
		HolderInstance: "holder-1",
		HolderPid:      4243,
	}
}

var reconcileObservedAt = time.Unix(1798600010, 0).UTC()

func claimForReconcile() LaunchClaim {
	sent := time.Unix(1798600000, 0).UTC()
	return LaunchClaim{
		RequestID: "req-1", RunID: "run-1", Node: "node-a",
		RecordTrust: ClaimTrustLocalPersisted,
		Phase:       PhaseLaunchUnknown, SendClaimed: true,
		ClaimedAt:      sent.Add(-time.Second),
		SentAt:         sent,
		Argv:           []string{"claude"},
		Cwd:            "/work/repo",
		Labels:         map[string]string{"luwu.run": "run-1"},
		IdentityAtSend: testIdentity(),
		Receipt: &ReceiptIdentity{
			Address: "t7", CreatedMs: sent.UnixMilli() + 500, Pid: 4242,
		},
	}
}

func boundRecordForTest(createdMs int64) TerminalRecord {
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

// observeForTest 构造一份证据齐全的观测：回执绑定、进程连续、残余写入已核对干净。
// 每个用例只改它关心的那一项，因此失败原因可以唯一归因。
func observeForTest(claim LaunchClaim) NodeObservation {
	return NodeObservation{
		Node: "node-a", Reachable: true,
		Identity:       testIdentity(),
		Terminals:      []TerminalRecord{boundRecordForTest(claim.Receipt.CreatedMs)},
		ResidualWrites: &ResidualWrites{Checked: true, ObservedAt: reconcileObservedAt},
		ObservedAt:     reconcileObservedAt,
	}
}

// 验收 2（负向）：任何一项可信独立证据缺失都必须是 keep_unknown，绝不关联、绝不重发。
func TestReconcileKeepsUnknown(t *testing.T) {
	claim := claimForReconcile()

	cases := []struct {
		name   string
		mutate func(*LaunchClaim, *NodeObservation)
		want   ReconcileAction
		reason string
	}{
		{
			// 唯一真正的“未启动”证明：可信完整、绑定 Run 与节点、字段自洽且仍停在发送之前的记录。
			name: "trusted self-consistent pre-send record is proven not started",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				c.SendClaimed = false
				c.Phase = PhasePrepared
				c.Receipt = nil
				c.SentAt = time.Time{}
			},
			want: ReconcileProvenNotStarted, reason: "sender_never_claimed",
		},
		{
			// 零值 LaunchClaim{} 不是“没有发送过的记录”，它是缺失的记录。
			name:   "zero value claim record is unknown, never proven not started",
			mutate: func(c *LaunchClaim, o *NodeObservation) { *c = LaunchClaim{} },
			want:   ReconcileKeepUnknown, reason: "claim_record_missing_run",
		},
		{
			name:   "claim record with only a run id is unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { *c = LaunchClaim{RunID: "run-1"} },
			want:   ReconcileKeepUnknown, reason: "claim_record_untrusted",
		},
		{
			// 来源不明的记录（未标 RecordTrust）即便字段齐全也不算证明。
			name:   "claim record without trust provenance is unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { c.RecordTrust = ClaimTrustUnspecified },
			want:   ReconcileKeepUnknown, reason: "claim_record_untrusted",
		},
		{
			name:   "claim record without a node is unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { c.Node = "" },
			want:   ReconcileKeepUnknown, reason: "claim_record_missing_node",
		},
		{
			name:   "claim record without a claim time is unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { c.ClaimedAt = time.Time{} },
			want:   ReconcileKeepUnknown, reason: "claim_record_missing_claim_time",
		},
		{
			// 标志说没发过、阶段却是 send_claimed：记录自相矛盾。
			name: "pre-send claim whose phase already passed the send is unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				c.SendClaimed = false
				c.Receipt = nil
				c.SentAt = time.Time{}
				c.Phase = PhaseSendClaimed
			},
			want: ReconcileKeepUnknown, reason: "claim_phase_contradicts_send_claim",
		},
		{
			// 阶段缺失（零值）同样不能读成“还在发送之前”。
			name: "pre-send claim without a phase is unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				c.SendClaimed = false
				c.Receipt = nil
				c.SentAt = time.Time{}
				c.Phase = ""
			},
			want: ReconcileKeepUnknown, reason: "claim_phase_contradicts_send_claim",
		},
		{
			// 没越过 send claim 却拿着回执：记录自相矛盾。
			name: "pre-send claim carrying a receipt is unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				c.SendClaimed = false
				c.Phase = PhasePrepared
				c.SentAt = time.Time{}
			},
			want: ReconcileKeepUnknown, reason: "claim_receipt_without_send_claim",
		},
		{
			// 没越过 send claim 却有发送时刻：记录自相矛盾。
			name: "pre-send claim carrying a send time is unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				c.SendClaimed = false
				c.Phase = PhasePrepared
				c.Receipt = nil
			},
			want: ReconcileKeepUnknown, reason: "claim_sent_at_without_send_claim",
		},
		{
			// 已越过 send claim、阶段却还停在发送之前：记录自相矛盾，不猜。
			name: "send-claimed record whose phase is still pre-send is unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				c.Phase = PhasePrepared
			},
			want: ReconcileKeepUnknown, reason: "claim_phase_contradicts_send_claim",
		},
		{
			name:   "send-claimed record without a phase is unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { c.Phase = "" },
			want:   ReconcileKeepUnknown, reason: "claim_phase_contradicts_send_claim",
		},
		{
			// 不认识的阶段同样不能读成“已发送”：写坏了的记录一律 unknown。
			name:   "send-claimed record with an unrecognised phase is unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { c.Phase = "half_written" },
			want:   ReconcileKeepUnknown, reason: "claim_phase_contradicts_send_claim",
		},
		{
			// 记录不可信时，即使已经声明越过 send claim 并握有回执也不关联。
			name:   "send-claimed record without trust provenance is unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { c.RecordTrust = ClaimTrustUnspecified },
			want:   ReconcileKeepUnknown, reason: "claim_record_untrusted",
		},
		{
			name:   "send-claimed record without a node is unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { c.Node = "" },
			want:   ReconcileKeepUnknown, reason: "claim_record_missing_node",
		},
		{
			name:   "unreachable node keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { o.Reachable = false },
			want:   ReconcileKeepUnknown, reason: "node_unreachable",
		},
		{
			// 观测必须来自发送的目标节点：别的节点的记录不能说明这次启动。
			name:   "observation from another node keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { o.Node = "node-b" },
			want:   ReconcileKeepUnknown, reason: "node_mismatch",
		},
		{
			// claim 没有绑定节点：记录不完整，先于节点比对就被拒。
			name:   "claim without node keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { c.Node = "" },
			want:   ReconcileKeepUnknown, reason: "claim_record_missing_node",
		},
		{
			// 空/丢失的 claim：发送时没有记下节点进程身份。
			name:   "empty claim identity keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { c.IdentityAtSend = NodeProcessIdentity{} },
			want:   ReconcileKeepUnknown, reason: "no_process_identity_at_send",
		},
		{
			name: "claim identity without holder keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				c.IdentityAtSend.HolderInstance = ""
			},
			want: ReconcileKeepUnknown, reason: "no_process_identity_at_send",
		},
		{
			name: "observation identity without holder keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				o.Identity.HolderPid = 0
			},
			want: ReconcileKeepUnknown, reason: "no_process_identity_at_observe",
		},
		{
			// CoreInfo.id 只在状态被清空时重置：变化说明旧记录与旧地址都不可信。
			name:   "state wiped (core id changed) keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { o.Identity.CoreID = "core-1-wiped" },
			want:   ReconcileKeepUnknown, reason: "state_wiped_core_id_changed",
		},
		{
			// CoreInfo.id 相同不代表同一个 core 进程：只认 server.status 的 pid。
			name:   "core process restarted (same core id, new pid) keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { o.Identity.CorePid = 5150 },
			want:   ReconcileKeepUnknown, reason: "core_process_changed",
		},
		{
			// uptime 不覆盖发送时刻：中间换过 core 进程。
			name:   "core uptime not covering the send keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { o.Identity.CoreUptimeMs = 1000 },
			want:   ReconcileKeepUnknown, reason: "core_uptime_does_not_cover_launch",
		},
		{
			name:   "unknown uptime keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { o.Identity.CoreUptimeMs = 0 },
			want:   ReconcileKeepUnknown, reason: "core_uptime_does_not_cover_launch",
		},
		{
			name:   "holder process changed keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { o.Identity.HolderInstance = "holder-2" },
			want:   ReconcileKeepUnknown, reason: "holder_process_changed",
		},
		{
			// 核心负例：argv、cwd、时间窗、标签全部吻合，但没有可信独立证据。
			name:   "argv cwd and time window alone never associate",
			mutate: func(c *LaunchClaim, o *NodeObservation) { c.Receipt = nil },
			want:   ReconcileKeepUnknown, reason: "no_binding_evidence",
		},
		{
			// 回执身份不全：不能绑定任何具体进程。
			name:   "incomplete receipt identity keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { c.Receipt.Pid = 0 },
			want:   ReconcileKeepUnknown, reason: "receipt_identity_incomplete",
		},
		{
			name:   "bound record missing keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) { o.Terminals = nil },
			want:   ReconcileKeepUnknown, reason: "bound_record_missing",
		},
		{
			// 同一地址下换了进程（keep 新 shell）：原进程已不在，但结束与残余写入未核实。
			name: "record identity mismatch keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				rec := boundRecordForTest(c.Receipt.CreatedMs + 1)
				pid := 5150
				rec.Pid = &pid
				o.Terminals = []TerminalRecord{rec}
			},
			want: ReconcileKeepUnknown, reason: "bound_record_identity_mismatch",
		},
		{
			name: "spawn_pending keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				o.Terminals[0].Reason = ReasonSpawnPending
			},
			want: ReconcileKeepUnknown, reason: "record_spawn_pending",
		},
		{
			name: "program lost awaiting a new shell keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				o.Terminals[0].Reason = ReasonHolderLost
			},
			want: ReconcileKeepUnknown, reason: "program_lost_awaiting_shell",
		},
		{
			name: "finished without residual write check keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				o.Terminals[0].State = TerminalFinished
				o.Terminals[0].Reason = ReasonExited
				o.ResidualWrites = nil
			},
			want: ReconcileKeepUnknown, reason: "residual_writes_not_checked",
		},
		{
			name: "finished with residual writes keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				o.Terminals[0].State = TerminalFinished
				o.Terminals[0].Reason = ReasonExited
				o.ResidualWrites.Dirty = true
				o.ResidualWrites.Paths = []string{"M main.go"}
			},
			want: ReconcileKeepUnknown, reason: "residual_writes_present",
		},
		{
			name: "finished but child terminal still live keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				o.Terminals[0].State = TerminalFinished
				o.Terminals[0].Reason = ReasonExited
				parent := TerminalAddress("t7")
				child := boundRecordForTest(c.Receipt.CreatedMs + 10)
				child.Address = "t8"
				child.Argv = []string{"bash"}
				child.Parent = &parent
				o.Terminals = append(o.Terminals, child)
			},
			want: ReconcileKeepUnknown, reason: "child_terminals_still_live",
		},
		{
			name: "finished but another terminal of the same run is live keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				o.Terminals[0].State = TerminalFinished
				o.Terminals[0].Reason = ReasonExited
				other := boundRecordForTest(c.Receipt.CreatedMs + 10)
				other.Address = "t9"
				other.Argv = []string{"bash"}
				o.Terminals = append(o.Terminals, other)
			},
			want: ReconcileKeepUnknown, reason: "same_run_terminal_still_live",
		},
		{
			// 发送错误码加空列表也不构成未启动证明。
			name: "launch error plus empty list never proves not started",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				o.Terminals = nil
				o.LaunchFailure = &LaunchFailure{Kind: ErrSpawnFailed, RunID: c.RunID}
			},
			want: ReconcileKeepUnknown, reason: "launch_error_recorded:spawn_failed",
		},
		{
			// 不同节点的人工核查记录不能用于关联。
			name: "attestation from another node keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				c.Receipt = nil
				o.Attestation = attestForTest(c, *o)
				o.Attestation.Node = "node-b"
			},
			want: ReconcileKeepUnknown, reason: "attestation_other_node",
		},
		{
			name: "attestation for another run keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				c.Receipt = nil
				o.Attestation = attestForTest(c, *o)
				o.Attestation.RunID = "run-2"
			},
			want: ReconcileKeepUnknown, reason: "attestation_other_run",
		},
		{
			name: "attestation before the send keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				c.Receipt = nil
				o.Attestation = attestForTest(c, *o)
				o.Attestation.VerifiedAt = c.SentAt.Add(-time.Hour)
			},
			want: ReconcileKeepUnknown, reason: "attestation_before_send",
		},
		{
			name: "attestation against another node process keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				c.Receipt = nil
				o.Attestation = attestForTest(c, *o)
				o.Attestation.Identity.CorePid = 9999
			},
			want: ReconcileKeepUnknown, reason: "attestation_identity_mismatch",
		},
		{
			name: "incomplete attestation keeps unknown",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				c.Receipt = nil
				o.Attestation = attestForTest(c, *o)
				o.Attestation.VerifiedAt = time.Time{}
			},
			want: ReconcileKeepUnknown, reason: "attestation_incomplete",
		},
		{
			// 检索线索指向另一个终端：不猜，转人工。
			name: "conflicting retrieval hint escalates to an operator",
			mutate: func(c *LaunchClaim, o *NodeObservation) {
				other := boundRecordForTest(c.Receipt.CreatedMs + 10)
				other.Address = "t9"
				o.Terminals = append(o.Terminals, other)
			},
			want: ReconcileAwaitOperator, reason: "conflicting_retrieval_hint",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := cloneClaimForTest(claim)
			o := observeForTest(c)
			tc.mutate(&c, &o)
			dec := Reconcile(c, o)
			if dec.Action != tc.want {
				t.Fatalf("action = %s, want %s (reasons=%v)", dec.Action, tc.want, dec.Reasons)
			}
			if !slices.Contains(dec.Reasons, tc.reason) {
				t.Fatalf("reasons = %v, want %q", dec.Reasons, tc.reason)
			}
			if dec.MayResend() {
				t.Fatal("reconcile must never permit a resend")
			}
			if tc.want == ReconcileKeepUnknown && dec.Evidence != EvidenceNone {
				t.Fatalf("keep_unknown must not claim evidence, got %s", dec.Evidence)
			}
			if tc.want == ReconcileKeepUnknown && dec.Address != "" {
				t.Fatalf("keep_unknown must not bind an address, got %s", dec.Address)
			}
		})
	}
}

// trustedClaimForTest 构造一条可信完整的启动资格记录，用于发送入口与恢复的正反例。
func trustedClaimForTest(runID string, phase LaunchPhase, sendClaimed bool) LaunchClaim {
	return LaunchClaim{
		RequestID: "req-" + runID, RunID: runID, Node: "node-a",
		RecordTrust: ClaimTrustLocalPersisted,
		Phase:       phase, SendClaimed: sendClaimed,
		ClaimedAt: time.Unix(1798600000, 0).UTC(),
		Argv:      []string{"claude"}, Cwd: "/work/repo",
		Labels: map[string]string{correlationLabel: runID},
	}
}

// 返修（负向）：零值、只有 RunID、来源不明或自相矛盾的记录，
// 在观测给到最有利的形态时也绝不能被读成“未启动”。
func TestReconcileNeverProvesNotStartedWithoutTrustedRecord(t *testing.T) {
	bound := claimForReconcile() // 已越过 send claim，且带着回执与发送时刻
	sent := bound.SentAt

	corrupt := []struct {
		name  string
		claim LaunchClaim
	}{
		{name: "zero value claim", claim: LaunchClaim{}},
		{name: "only a run id", claim: LaunchClaim{RunID: bound.RunID}},
		{
			name: "run id and send time but no provenance",
			claim: LaunchClaim{
				RunID: bound.RunID, Node: bound.Node, ClaimedAt: sent,
				Phase: PhasePrepared, Argv: bound.Argv, Cwd: bound.Cwd,
				Labels: bound.Labels,
			},
		},
		{
			name: "provenance but no node",
			claim: LaunchClaim{
				RunID: bound.RunID, RecordTrust: ClaimTrustLocalPersisted,
				ClaimedAt: sent, Phase: PhasePrepared, Argv: bound.Argv, Cwd: bound.Cwd,
			},
		},
		{
			name: "provenance but no claim time",
			claim: LaunchClaim{
				RunID: bound.RunID, Node: bound.Node, RecordTrust: ClaimTrustLocalPersisted,
				Phase: PhasePrepared, Argv: bound.Argv, Cwd: bound.Cwd,
			},
		},
		{
			name: "trusted pre-send record that still carries the receipt",
			claim: func() LaunchClaim {
				c := cloneClaimForTest(bound)
				c.SendClaimed = false
				c.Phase = PhasePrepared
				return c
			}(),
		},
		{
			name: "trusted pre-send record that still carries the send time",
			claim: func() LaunchClaim {
				c := cloneClaimForTest(bound)
				c.SendClaimed = false
				c.Phase = PhasePrepared
				c.Receipt = nil
				return c
			}(),
		},
		{
			name: "trusted pre-send flag with a send_claimed phase",
			claim: LaunchClaim{
				RunID: bound.RunID, Node: bound.Node, RecordTrust: ClaimTrustLocalPersisted,
				ClaimedAt: sent, Phase: PhaseSendClaimed, Argv: bound.Argv, Cwd: bound.Cwd,
			},
		},
		{
			name: "trusted pre-send flag with no phase at all",
			claim: LaunchClaim{
				RunID: bound.RunID, Node: bound.Node, RecordTrust: ClaimTrustLocalPersisted,
				ClaimedAt: sent, Argv: bound.Argv, Cwd: bound.Cwd,
			},
		},
		{
			// 声明越过 send claim，却连阶段都没写下来：写了一半的记录。
			name: "send-claimed record with no phase at all",
			claim: LaunchClaim{
				RunID: bound.RunID, Node: bound.Node, RecordTrust: ClaimTrustLocalPersisted,
				ClaimedAt: sent, SentAt: sent, SendClaimed: true,
				Argv: bound.Argv, Cwd: bound.Cwd, Labels: bound.Labels,
				IdentityAtSend: bound.IdentityAtSend, Receipt: bound.Receipt,
			},
		},
		{
			// 记录写着还在发送之前，却已经带着发送之后的阶段与身份。
			name: "trusted pre-send record with a launch_unknown phase",
			claim: LaunchClaim{
				RunID: bound.RunID, Node: bound.Node, RecordTrust: ClaimTrustLocalPersisted,
				ClaimedAt: sent, Phase: PhaseLaunchUnknown, Argv: bound.Argv, Cwd: bound.Cwd,
			},
		},
	}

	for _, tc := range corrupt {
		t.Run(tc.name, func(t *testing.T) {
			// 观测给到最有利的形态：节点可达、身份齐全、绑定记录 live、残余写入干净。
			dec := Reconcile(tc.claim, observeForTest(bound))
			if dec.Action == ReconcileProvenNotStarted {
				t.Fatalf("corrupt record must not prove not started: %+v", dec)
			}
			if dec.Action != ReconcileKeepUnknown {
				t.Fatalf("action = %s, reasons = %v", dec.Action, dec.Reasons)
			}
			if dec.Evidence != EvidenceNone || dec.Address != "" {
				t.Fatalf("unknown must not claim evidence or bind an address: %+v", dec)
			}
			if dec.MayResend() {
				t.Fatal("unknown must never permit a resend")
			}
		})
	}
}

// 返修（正向）：只有可信完整、绑定 Run 与节点、字段自洽且仍停在发送之前的记录
// 才能给出“未启动”证明，而且它不需要任何节点观测。
func TestReconcileProvesNotStartedOnlyFromTrustedPreSendRecord(t *testing.T) {
	preSend := []LaunchPhase{PhaseReserved, PhasePreparing, PhasePrepared, PhasePreparationBlocked}
	for _, phase := range preSend {
		t.Run("trusted pre-send phase "+string(phase), func(t *testing.T) {
			c := trustedClaimForTest("run-1", phase, false)
			// 节点不可达也照样成立：这次执行从未取得发送资格，没有任何请求发出。
			dec := Reconcile(c, NodeObservation{Node: "node-a", ObservedAt: reconcileObservedAt})
			if dec.Action != ReconcileProvenNotStarted {
				t.Fatalf("action = %s, reasons = %v", dec.Action, dec.Reasons)
			}
			if dec.Evidence != EvidenceLocalSenderInvariant {
				t.Fatalf("evidence = %s", dec.Evidence)
			}
			if dec.RunID != "run-1" {
				t.Fatalf("run id = %s", dec.RunID)
			}
			if dec.MayResend() {
				t.Fatal("reconcile must never permit a resend, not even after a proven pre-send")
			}
		})
	}
}

// cloneClaimForTest 深拷贝 claim，避免一个用例改 Receipt 影响其他用例。
func cloneClaimForTest(in LaunchClaim) LaunchClaim {
	out := in
	if in.Receipt != nil {
		r := *in.Receipt
		out.Receipt = &r
	}
	return out
}

// attestForTest 构造一条合法的人工受控核查记录。
func attestForTest(claim *LaunchClaim, obs NodeObservation) *Attestation {
	rec := obs.Terminals[0]
	pid := 0
	if rec.Pid != nil {
		pid = *rec.Pid
	}
	return &Attestation{
		Kind: AttestRunBoundToTerminal, Node: claim.Node, RunID: claim.RunID,
		Identity: obs.Identity,
		Address:  rec.Address, CreatedMs: rec.CreatedMs, Pid: pid,
		VerifiedAt: claim.SentAt.Add(time.Second), VerifiedBy: "operator",
	}
}

// 验收 2（正向）：只有可信独立证据齐全时才能关联或认定结束。
func TestReconcileAssociatesOnlyWithTrustedEvidence(t *testing.T) {
	claim := claimForReconcile()

	t.Run("send receipt binds the live record", func(t *testing.T) {
		dec := Reconcile(claim, observeForTest(claim))
		if dec.Action != ReconcileAssociate {
			t.Fatalf("action = %s, reasons = %v", dec.Action, dec.Reasons)
		}
		if dec.Evidence != EvidenceSendReceipt {
			t.Fatalf("evidence = %s", dec.Evidence)
		}
		if dec.Address != "t7" || dec.Incarnation.Pid != 4242 || dec.Incarnation.CorePid != 4242 {
			t.Fatalf("decision = %+v", dec)
		}
		if dec.MayResend() {
			t.Fatal("associating must not permit a resend")
		}
	})

	t.Run("operator attestation binds when the receipt was lost", func(t *testing.T) {
		c := cloneClaimForTest(claim)
		c.Receipt = nil
		o := observeForTest(claim)
		o.Attestation = attestForTest(&c, o)
		dec := Reconcile(c, o)
		if dec.Action != ReconcileAssociate {
			t.Fatalf("action = %s, reasons = %v", dec.Action, dec.Reasons)
		}
		if dec.Evidence != EvidenceAttestation {
			t.Fatalf("evidence = %s", dec.Evidence)
		}
	})

	t.Run("finished record with clean residual writes proves the end", func(t *testing.T) {
		o := observeForTest(claim)
		o.Terminals[0].State = TerminalFinished
		o.Terminals[0].Reason = ReasonExited
		dec := Reconcile(claim, o)
		if dec.Action != ReconcileProvenEnded {
			t.Fatalf("action = %s, reasons = %v", dec.Action, dec.Reasons)
		}
		if dec.Evidence != EvidenceSendReceipt {
			t.Fatalf("evidence = %s", dec.Evidence)
		}
	})

	t.Run("attested program end proves the end of a finished record", func(t *testing.T) {
		c := cloneClaimForTest(claim)
		c.Receipt = nil
		o := observeForTest(claim)
		o.Terminals[0].State = TerminalFinished
		o.Terminals[0].Reason = ReasonKilled
		o.Attestation = attestForTest(&c, o)
		o.Attestation.Kind = AttestProgramEnded
		dec := Reconcile(c, o)
		if dec.Action != ReconcileProvenEnded {
			t.Fatalf("action = %s, reasons = %v", dec.Action, dec.Reasons)
		}
	})

	t.Run("an attested end contradicting a live record keeps unknown", func(t *testing.T) {
		c := cloneClaimForTest(claim)
		c.Receipt = nil
		o := observeForTest(claim)
		o.Attestation = attestForTest(&c, o)
		o.Attestation.Kind = AttestProgramEnded
		dec := Reconcile(c, o)
		if dec.Action != ReconcileKeepUnknown {
			t.Fatalf("action = %s, reasons = %v", dec.Action, dec.Reasons)
		}
		if !slices.Contains(dec.Reasons, "attestation_contradicts_live_record") {
			t.Fatalf("reasons = %v", dec.Reasons)
		}
	})

	t.Run("hints are recorded but never bind", func(t *testing.T) {
		c := cloneClaimForTest(claim)
		c.Receipt = nil
		o := observeForTest(claim)
		dec := Reconcile(c, o)
		if dec.Action != ReconcileKeepUnknown {
			t.Fatalf("action = %s", dec.Action)
		}
		if !slices.Contains(dec.Reasons, "retrieval_hints:1") {
			t.Fatalf("reasons = %v", dec.Reasons)
		}
	})
}

// 验收 3：区分原进程重新附加与 keep 产生的新 shell。
func TestClassifyReattach(t *testing.T) {
	id := testIdentity()
	beforeRec := boundRecordForTest(1798600000000)
	before := ObservedTerminal{Record: beforeRec, Identity: id}

	t.Run("same incarnation is the original process", func(t *testing.T) {
		after := ObservedTerminal{Record: beforeRec.Clone(), Identity: id}
		out := ClassifyReattach(before, after, nil)
		if out.Kind != ReattachOriginalProcess || !out.AgentSurvived {
			t.Fatalf("outcome = %+v", out)
		}
	})

	t.Run("inexact screen still proves the original process", func(t *testing.T) {
		rec := beforeRec.Clone()
		rec.Screen = ScreenInexact
		out := ClassifyReattach(before, ObservedTerminal{Record: rec, Identity: id}, nil)
		if out.Kind != ReattachOriginalProcess {
			t.Fatalf("outcome = %+v", out)
		}
		if !out.ScreenMayBeIncomplete {
			t.Fatal("inexact screen must be reported")
		}
	})

	t.Run("another address is another terminal", func(t *testing.T) {
		rec := beforeRec.Clone()
		rec.Address = "t8"
		out := ClassifyReattach(before, ObservedTerminal{Record: rec, Identity: id}, nil)
		if out.Kind != ReattachUnknown || out.AgentSurvived {
			t.Fatalf("outcome = %+v", out)
		}
		if out.Reasons[0] != "address_mismatch" {
			t.Fatalf("reasons = %v", out.Reasons)
		}
	})

	t.Run("state wiped keeps unknown", func(t *testing.T) {
		other := id
		other.CoreID = "core-1-wiped"
		out := ClassifyReattach(before, ObservedTerminal{Record: beforeRec.Clone(), Identity: other}, nil)
		if out.Kind != ReattachUnknown {
			t.Fatalf("outcome = %+v", out)
		}
	})

	t.Run("core process changed keeps unknown", func(t *testing.T) {
		// core.id 不变（永久 id），但 core 进程换过 → 没有独立证据证明是同一进程。
		other := id
		other.CorePid = 5150
		out := ClassifyReattach(before, ObservedTerminal{Record: beforeRec.Clone(), Identity: other}, nil)
		if out.Kind != ReattachUnknown || out.AgentSurvived {
			t.Fatalf("outcome = %+v", out)
		}
		if out.Reasons[0] != "core_process_changed" {
			t.Fatalf("reasons = %v", out.Reasons)
		}
	})

	t.Run("holder process changed keeps unknown", func(t *testing.T) {
		other := id
		other.HolderInstance = "holder-2"
		out := ClassifyReattach(before, ObservedTerminal{Record: beforeRec.Clone(), Identity: other}, nil)
		if out.Kind != ReattachUnknown {
			t.Fatalf("outcome = %+v", out)
		}
	})

	t.Run("missing node process identity keeps unknown", func(t *testing.T) {
		out := ClassifyReattach(before, ObservedTerminal{Record: beforeRec.Clone()}, nil)
		if out.Kind != ReattachUnknown || out.AgentSurvived {
			t.Fatalf("outcome = %+v", out)
		}
	})

	t.Run("only lost means awaiting a new shell, not a new shell", func(t *testing.T) {
		ev := Event{Seq: 22, Type: EventLost, Terminal: "t7"}
		out := ClassifyReattach(before, ObservedTerminal{Record: beforeRec.Clone(), Identity: id}, []Event{ev})
		if out.Kind != ReattachAwaitingShell || out.AgentSurvived {
			t.Fatalf("outcome = %+v", out)
		}
	})

	t.Run("lost then restarted is a new shell", func(t *testing.T) {
		evs := []Event{
			{Seq: 22, Type: EventLost, Terminal: "t7"},
			{Seq: 23, Type: EventRestarted, Terminal: "t7"},
		}
		out := ClassifyReattach(before, ObservedTerminal{Record: beforeRec.Clone(), Identity: id}, evs)
		if out.Kind != ReattachReplaceShell || out.AgentSurvived {
			t.Fatalf("outcome = %+v", out)
		}
		if out.Reasons[0] != "event_restarted" {
			t.Fatalf("reasons = %v", out.Reasons)
		}
	})

	t.Run("events for another terminal are ignored", func(t *testing.T) {
		ev := Event{Seq: 22, Type: EventRestarted, Terminal: "t8"}
		out := ClassifyReattach(before, ObservedTerminal{Record: beforeRec.Clone(), Identity: id}, []Event{ev})
		if out.Kind != ReattachOriginalProcess {
			t.Fatalf("outcome = %+v", out)
		}
	})

	t.Run("pid change is a new shell", func(t *testing.T) {
		rec := beforeRec.Clone()
		newPid := 5150
		rec.Pid = &newPid
		out := ClassifyReattach(before, ObservedTerminal{Record: rec, Identity: id}, nil)
		if out.Kind != ReattachReplaceShell || out.AgentSurvived {
			t.Fatalf("outcome = %+v", out)
		}
	})

	t.Run("creation time change is a new shell", func(t *testing.T) {
		rec := beforeRec.Clone()
		rec.CreatedMs = 1798601000000
		out := ClassifyReattach(before, ObservedTerminal{Record: rec, Identity: id}, nil)
		if out.Kind != ReattachReplaceShell || out.AgentSurvived {
			t.Fatalf("outcome = %+v", out)
		}
	})

	t.Run("record waiting for its new shell is not the original", func(t *testing.T) {
		rec := beforeRec.Clone()
		rec.Reason = ReasonSignaled
		noPid := rec.Clone()
		noPid.Pid = nil
		out := ClassifyReattach(before, ObservedTerminal{Record: noPid, Identity: id}, nil)
		if out.Kind != ReattachAwaitingShell || out.AgentSurvived {
			t.Fatalf("outcome = %+v (reason=%s)", out, rec.Reason)
		}
	})

	t.Run("finished record with the same identity is gone", func(t *testing.T) {
		rec := beforeRec.Clone()
		rec.State = TerminalFinished
		rec.Reason = ReasonExited
		out := ClassifyReattach(before, ObservedTerminal{Record: rec, Identity: id}, nil)
		if out.Kind != ReattachGone || out.AgentSurvived {
			t.Fatalf("outcome = %+v", out)
		}
	})

	t.Run("finished record with unknown identity keeps unknown", func(t *testing.T) {
		rec := beforeRec.Clone()
		rec.State = TerminalFinished
		rec.Reason = ReasonExited
		rec.Pid = nil
		out := ClassifyReattach(before, ObservedTerminal{Record: rec, Identity: id}, nil)
		if out.Kind != ReattachUnknown || out.AgentSurvived {
			t.Fatalf("outcome = %+v", out)
		}
		if out.Reasons[0] != "finished_identity_unproven" {
			t.Fatalf("reasons = %v", out.Reasons)
		}
	})

	t.Run("finished record of another process keeps unknown", func(t *testing.T) {
		rec := beforeRec.Clone()
		rec.State = TerminalFinished
		rec.Reason = ReasonExited
		rec.CreatedMs = 1798601000000
		out := ClassifyReattach(before, ObservedTerminal{Record: rec, Identity: id}, nil)
		if out.Kind != ReattachUnknown {
			t.Fatalf("outcome = %+v", out)
		}
	})

	t.Run("missing pid stays unknown", func(t *testing.T) {
		rec := beforeRec.Clone()
		rec.Pid = nil
		out := ClassifyReattach(before, ObservedTerminal{Record: rec, Identity: id}, nil)
		if out.Kind != ReattachUnknown || out.AgentSurvived {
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
