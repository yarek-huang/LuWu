package preflight_test

import (
	"strings"
	"testing"

	"github.com/yarek-huang/LuWu/internal/preflight"
)

const (
	sha1A   = "1111111111111111111111111111111111111111"
	sha1B   = "2222222222222222222222222222222222222222"
	sha256A = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

func TestCanonicalPathRules(t *testing.T) {
	t.Run("normalizes separators and trailing slashes", func(t *testing.T) {
		got, err := preflight.Canonical("/srv//luwu/repo/")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "/srv/luwu/repo" {
			t.Fatalf("canonical = %q", got)
		}
	})
	t.Run("refuses a relative path", func(t *testing.T) {
		if _, err := preflight.Canonical("srv/luwu"); err != preflight.ErrNotAbsolute {
			t.Fatalf("err = %v, want ErrNotAbsolute", err)
		}
	})
	t.Run("refuses ambiguous segments instead of resolving them", func(t *testing.T) {
		for _, raw := range []string{"/srv/luwu/../etc", "/srv/./luwu", "/srv/luwu/.."} {
			if _, err := preflight.Canonical(raw); err != preflight.ErrAmbiguousSegment {
				t.Fatalf("%q: err = %v, want ErrAmbiguousSegment", raw, err)
			}
		}
	})
	t.Run("windows drive paths keep their root", func(t *testing.T) {
		got, err := preflight.Canonical(`c:\Users\luwu\repo`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "C:/Users/luwu/repo" {
			t.Fatalf("canonical = %q", got)
		}
	})
}

func TestWithinComparesWholeSegments(t *testing.T) {
	if preflight.Within("/srv/luwu", "/srv/luwu-2/repo", "linux") {
		t.Fatal("a shared string prefix must not count as inside the root")
	}
	if !preflight.Within("/srv/luwu", "/srv/luwu/repo", "linux") {
		t.Fatal("a real child must count as inside the root")
	}
	if !preflight.Within("/srv/luwu", "/srv/luwu", "linux") {
		t.Fatal("the root itself must count as inside")
	}
}

func TestPathKeyFoldsCaseOnlyWhereTheNodeDoes(t *testing.T) {
	if preflight.Key("/srv/LuWu", "linux") != "/srv/LuWu" {
		t.Fatal("a case sensitive node must keep the spelling")
	}
	if preflight.Key("/srv/LuWu", "darwin") != "/srv/luwu" {
		t.Fatal("a case insensitive node must fold the path")
	}
	if preflight.Key("/srv/LuWu", "windows") != "/srv/luwu" {
		t.Fatal("windows paths fold case")
	}
	if preflight.Key("/srv/LuWu", "unknown") != "/srv/LuWu" {
		t.Fatal("an unknown node must not be assumed case insensitive")
	}
}

func TestParseOIDRefusesIncompleteIDs(t *testing.T) {
	cases := []struct {
		algorithm string
		value     string
		ok        bool
	}{
		{"sha1", sha1A, true},
		{"sha-1", sha1A, true},
		{"sha256", sha256A, true},
		{"sha1", sha256A, false},
		{"sha256", sha1A, false},
		{"sha1", sha1A[:39], false},
		{"sha1", strings.Repeat("z", 40), false},
		{"md5", sha1A, false},
	}
	for _, c := range cases {
		oid, err := preflight.ParseOID(c.algorithm, c.value)
		if c.ok && err != nil {
			t.Fatalf("%s/%s: unexpected error %v", c.algorithm, c.value, err)
		}
		if !c.ok && err == nil {
			t.Fatalf("%s/%s: expected a rejection, got %+v", c.algorithm, c.value, oid)
		}
	}
}

func TestCyclePathFindsCyclesAndLeavesDiamondsAlone(t *testing.T) {
	t.Run("no cycle", func(t *testing.T) {
		edges := map[string][]string{"a": {"b"}, "b": {"c"}}
		if got := preflight.CyclePath("a", edges); len(got) != 0 {
			t.Fatalf("cycle = %v, want none", got)
		}
	})
	t.Run("self dependency", func(t *testing.T) {
		edges := map[string][]string{"a": {"a"}}
		if got := preflight.CyclePath("a", edges); len(got) != 2 {
			t.Fatalf("cycle = %v, want [a a]", got)
		}
	})
	t.Run("two step cycle", func(t *testing.T) {
		edges := map[string][]string{"a": {"b"}, "b": {"a"}}
		got := preflight.CyclePath("a", edges)
		if len(got) == 0 || got[0] != "a" || got[len(got)-1] != "a" {
			t.Fatalf("cycle = %v, want a path from a back to a", got)
		}
	})
	t.Run("diamond is not a cycle", func(t *testing.T) {
		edges := map[string][]string{"a": {"b", "c"}, "b": {"d"}, "c": {"d"}}
		if got := preflight.CyclePath("a", edges); len(got) != 0 {
			t.Fatalf("cycle = %v, want none", got)
		}
	})
}

// baseInput is a valid, ready assembly. Each test changes one thing.
func baseInput() preflight.Input {
	content := []byte("the project conventions")
	return preflight.Input{
		Now:       1_700_000_000_000,
		ProjectID: "proj-1",
		Task: preflight.TaskInput{
			ID: "task-1", Title: "交付登录", Goal: "实现并验证登录流程", State: "draft", Revision: 1,
		},
		Acceptance: []preflight.AcceptanceInput{{
			ItemID: "item-1", Revision: 1, Text: "登录接口测试通过", Required: true,
			VerificationMethod: "automated_test", InputKind: "code", RequiredRepos: []string{"repo-1"},
		}},
		Assignment: preflight.AssignmentInput{
			ID: "asg-1", Revision: 1, Required: true, Goal: "实现后端登录接口", ReviewState: "none",
		},
		Bot: preflight.BotInput{ID: "bot-1", Name: "后端 Bot", Enabled: true, MaxConcurrency: 2},
		BotVersion: &preflight.BotVersionInput{
			ID: "bv-1", Number: 1, Role: "backend", Scope: []string{"src/**"},
			AllowedTools: []string{"claude-code"}, ContentDigest: strings.Repeat("c", 64),
			Tool:       preflight.ToolChoice{Name: "claude-code", Mode: preflight.DefaultToolMode},
			CostSource: preflight.CostSource{Category: preflight.CostSubscription, Known: true},
			Budget: preflight.BudgetConfig{
				InputLimitBytes: 4096, ReservedOutputBytes: 512, ReservedSystemBytes: 512,
			},
			Materials: []preflight.BotMaterial{{MaterialID: "mat-1", Required: true, Ordinal: 1}},
		},
		Materials: []preflight.MaterialInput{{
			MaterialID: "mat-1", Name: "conventions", SourceRef: "docs/conventions.md",
			Sensitivity: "normal", Revision: 2, ContentDigest: strings.Repeat("d", 64),
			BlobRef: "blobs/sha256/" + strings.Repeat("d", 64), ByteSize: int64(len(content)),
			Content: content, Required: true, Authorized: true, Ordinal: 1,
		}},
		Node: &preflight.NodeInput{
			ID: "node-1", DisplayName: "构建机", OS: "linux", AllowedRoot: "/srv/luwu",
			IdentityState: "confirmed",
			Endpoints:     []preflight.EndpointSection{{EndpointID: "ep-1", ConnectionRef: "ssh:host-a", State: "verified"}},
			Capability: &preflight.CapabilitySection{
				SnapshotID: "cap-1", Source: preflight.SourceNodeObserved, Trusted: true,
				ConnectionRef: "ssh:host-a", Generation: 1, Version: "0.1.23",
				Decision: "degraded", Degradations: []string{"version_not_pinned:0.1.23"},
				Tools:      []preflight.ToolObservation{{Name: "claude-code", Version: "2.1.0", Available: true}},
				ObservedAt: 1_700_000_000_000,
			},
		},
		Binding: &preflight.BindingInput{
			ID: "bind-1", Revision: 1, RepoID: "repo-1", LogicalKey: "backend",
			CanonicalPath: "/srv/luwu/backend", PathKey: "/srv/luwu/backend", State: "confirmed",
			ObservedHead: sha1A,
		},
		OccupiedPaths: []preflight.PathRow{{
			BindingID: "bind-1", RepoID: "repo-1",
			CanonicalPath: "/srv/luwu/backend", PathKey: "/srv/luwu/backend",
		}},
		Baseline: preflight.OID{Algorithm: preflight.AlgorithmSHA1, Value: sha1A},
	}
}

func blockerCodes(plan preflight.Plan) []string {
	out := make([]string, 0, len(plan.Blockers))
	for _, b := range plan.Blockers {
		out = append(out, b.Code)
	}
	return out
}

func warningCodes(plan preflight.Plan) []string {
	out := make([]string, 0, len(plan.Warnings))
	for _, w := range plan.Warnings {
		out = append(out, w.Code)
	}
	return out
}

func TestBuildProducesAReadyPlanWithEveryShownInput(t *testing.T) {
	plan, snapshot := preflight.Build(baseInput())
	if !plan.Ready() {
		t.Fatalf("verdict = %s, blockers = %v", plan.Verdict, blockerCodes(plan))
	}
	if plan.Tool.Availability != preflight.ToolAvailable || plan.Tool.Source != preflight.SourceNodeObserved {
		t.Fatalf("tool = %+v", plan.Tool)
	}
	if plan.Tool.Version != "2.1.0" {
		t.Fatalf("tool version = %q", plan.Tool.Version)
	}
	if plan.CostSource.Category != preflight.CostSubscription || !plan.CostSource.Known {
		t.Fatalf("cost source = %+v", plan.CostSource)
	}
	if len(plan.Materials) != 1 || !plan.Materials[0].Included {
		t.Fatalf("materials = %+v", plan.Materials)
	}
	if plan.Worktree == nil || !plan.Worktree.InsideRoot {
		t.Fatalf("worktree = %+v", plan.Worktree)
	}
	// The template sits under the node's allowed root, not inside the main
	// copy: a directory inside the main copy shows up in its own status.
	if plan.Worktree.OutsideMain != true {
		t.Fatalf("worktree must sit outside the main copy: %+v", plan.Worktree)
	}
	if !strings.HasPrefix(plan.Worktree.PathTemplate, "/srv/luwu/.luwu/worktrees/") {
		t.Fatalf("worktree path = %q", plan.Worktree.PathTemplate)
	}
	if plan.Budget.AvailableInputBytes != 4096-512-512 {
		t.Fatalf("budget = %+v", plan.Budget)
	}
	if plan.Budget.RenderedBytes <= 0 || plan.Budget.OverByBytes != 0 {
		t.Fatalf("budget = %+v", plan.Budget)
	}
	if plan.Confirmation.AutoDispatch {
		t.Fatal("a preflight never authorises automatic dispatch")
	}
	if len(plan.Omissions) != 0 {
		t.Fatalf("omissions = %+v", plan.Omissions)
	}
	if snapshot.RenderedDigest != plan.RenderedDigest || len(snapshot.Materials) != 1 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if snapshot.Materials[0].MaterialRevision != 2 || !snapshot.Materials[0].Included {
		t.Fatalf("snapshot material = %+v", snapshot.Materials[0])
	}
}

// #105: Soul（原「约定」/conventions）渲染成独立的 `# soul` 段落并按原样保留多行内容；
// 没有 Soul 的文档不出现该段落，其它章节结构不变。
func TestSoulRendersAsItsOwnMultiLineSection(t *testing.T) {
	in := baseInput()
	in.BotVersion.Conventions = "## 做事原则\n- 先读懂任务与验收标准，再动手\n- 交付前说明改了什么\n"
	plan, snapshot := preflight.Build(in)
	if !plan.Ready() {
		t.Fatalf("verdict = %s, blockers = %v", plan.Verdict, blockerCodes(plan))
	}
	if plan.Bot.Conventions != in.BotVersion.Conventions {
		t.Fatalf("plan bot conventions = %q", plan.Bot.Conventions)
	}
	body := string(snapshot.Rendered)
	want := "\n# soul\n## 做事原则\n- 先读懂任务与验收标准，再动手\n- 交付前说明改了什么\n\n# tool\n"
	if !strings.Contains(body, want) {
		t.Fatalf("rendered context is missing the multi-line # soul section:\n%s", body)
	}
	if strings.Contains(body, "conventions:") {
		t.Fatalf("the old inline conventions line must be gone:\n%s", body)
	}

	plain, plainSnapshot := preflight.Build(baseInput())
	if !plain.Ready() {
		t.Fatalf("verdict = %s, blockers = %v", plain.Verdict, blockerCodes(plain))
	}
	if strings.Contains(string(plainSnapshot.Rendered), "# soul") {
		t.Fatalf("a bot without soul must not get a # soul section:\n%s", plainSnapshot.Rendered)
	}
}

func TestClientSelfReportLeavesTheToolUnverified(t *testing.T) {
	in := baseInput()
	in.Node.Capability = nil
	in.Node.IdentityState = "unverified"
	in.Node.SelfReport = &preflight.CapabilitySection{
		SnapshotID: "cap-report", Source: preflight.SourceClientReport, Trusted: false,
		ConnectionRef: "ssh:host-a", Decision: "unavailable",
		Tools:      []preflight.ToolObservation{{Name: "claude-code", Version: "2.1.0", Available: true}},
		ReportedBy: "actor-1", ObservedAt: 1_700_000_000_000,
	}
	plan, _ := preflight.Build(in)
	if plan.Tool.Availability == preflight.ToolAvailable {
		t.Fatal("a client claim must not make a tool available")
	}
	if plan.Tool.Availability != preflight.ToolUnverified || plan.Tool.Source != preflight.SourceClientReport {
		t.Fatalf("tool = %+v", plan.Tool)
	}
	codes := strings.Join(blockerCodes(plan), ",")
	if !strings.Contains(codes, preflight.BlockerToolUnverified) {
		t.Fatalf("blockers = %s", codes)
	}
	if !strings.Contains(codes, preflight.BlockerNodeIdentityUnknown) {
		t.Fatalf("blockers = %s", codes)
	}
}

func TestBuildOmitsOptionalMaterialsAndBlocksOnRequiredOnes(t *testing.T) {
	t.Run("an optional material that does not fit is listed, not dropped", func(t *testing.T) {
		in := baseInput()
		in.Materials = append(in.Materials, preflight.MaterialInput{
			MaterialID: "mat-2", Name: "handover", Sensitivity: "normal", Revision: 1,
			ContentDigest: strings.Repeat("e", 64), BlobRef: "blobs/sha256/" + strings.Repeat("e", 64),
			ByteSize: 4000, Content: []byte(strings.Repeat("x", 4000)),
			Required: false, Authorized: true, Ordinal: 2,
		})
		plan, _ := preflight.Build(in)
		if !plan.Ready() {
			t.Fatalf("an optional omission must not block: %v", blockerCodes(plan))
		}
		if len(plan.Omissions) != 1 || plan.Omissions[0].MaterialID != "mat-2" {
			t.Fatalf("omissions = %+v", plan.Omissions)
		}
		if plan.Omissions[0].Reason != preflight.OmitBudget {
			t.Fatalf("omission reason = %q", plan.Omissions[0].Reason)
		}
		if plan.Materials[1].Included {
			t.Fatal("the omitted material must not be marked included")
		}
		if !strings.Contains(strings.Join(warningCodes(plan), ","), preflight.WarningOptionalOmitted) {
			t.Fatalf("warnings = %v", warningCodes(plan))
		}
	})
	t.Run("a required material that does not fit blocks", func(t *testing.T) {
		in := baseInput()
		in.Materials[0].ByteSize = 8000
		in.Materials[0].Content = []byte(strings.Repeat("x", 8000))
		plan, _ := preflight.Build(in)
		if plan.Verdict != preflight.VerdictBlocked {
			t.Fatalf("verdict = %s", plan.Verdict)
		}
		if !strings.Contains(strings.Join(blockerCodes(plan), ","), preflight.BlockerRequiredOverBudget) {
			t.Fatalf("blockers = %v", blockerCodes(plan))
		}
		if len(plan.Omissions) != 1 || !plan.Omissions[0].Required {
			t.Fatalf("omissions = %+v", plan.Omissions)
		}
		if plan.Materials[0].Included || plan.Materials[0].OmissionReason != preflight.OmitBudget {
			t.Fatalf("material = %+v", plan.Materials[0])
		}
	})
}

func TestSensitiveMaterialNeedsAuthorizationOfThatExactVersion(t *testing.T) {
	in := baseInput()
	in.Materials[0].Sensitivity = "sensitive"
	in.Materials[0].Authorized = false
	in.Materials[0].Content = nil
	plan, _ := preflight.Build(in)
	if plan.Verdict != preflight.VerdictBlocked {
		t.Fatalf("verdict = %s", plan.Verdict)
	}
	if !strings.Contains(strings.Join(blockerCodes(plan), ","), preflight.BlockerSensitiveMaterial) {
		t.Fatalf("blockers = %v", blockerCodes(plan))
	}
	if len(plan.Sensitive) != 1 || plan.Sensitive[0].Authorized {
		t.Fatalf("sensitive = %+v", plan.Sensitive)
	}
	if plan.Materials[0].Included {
		t.Fatal("unauthorised sensitive content must not be included")
	}
	if plan.Omissions[0].Reason != preflight.OmitUnauthorized {
		t.Fatalf("omission = %+v", plan.Omissions[0])
	}

	authorized := in
	authorized.Materials = []preflight.MaterialInput{in.Materials[0]}
	authorized.Materials[0].Authorized = true
	authorized.Materials[0].Content = []byte("secret runbook")
	plan2, _ := preflight.Build(authorized)
	if !plan2.Ready() {
		t.Fatalf("blockers = %v", blockerCodes(plan2))
	}
	if !plan2.Materials[0].Included {
		t.Fatal("authorised sensitive content must be included")
	}
}

func TestDigestIsStableAndSensitiveToEveryShownChange(t *testing.T) {
	base, _ := preflight.Build(baseInput())
	digest := base.MustDigest()
	if digest == "" {
		t.Fatal("empty digest")
	}
	if strings.Contains(digest, " ") {
		t.Fatalf("digest is not canonical: %q", digest)
	}

	again, _ := preflight.Build(baseInput())
	if again.MustDigest() != digest {
		t.Fatal("the same inputs must produce the same digest")
	}

	t.Run("a new material revision changes the digest", func(t *testing.T) {
		in := baseInput()
		in.Materials[0].Revision = 3
		in.Materials[0].ContentDigest = strings.Repeat("f", 64)
		plan, _ := preflight.Build(in)
		if plan.MustDigest() == digest {
			t.Fatal("a material version change must change the digest")
		}
		if len(preflight.Diff(base.Digested(), plan.Digested())) == 0 {
			t.Fatal("the change must be reported")
		}
	})

	t.Run("a new bot version changes the digest", func(t *testing.T) {
		in := baseInput()
		in.BotVersion.ID = "bv-2"
		in.BotVersion.Number = 2
		in.BotVersion.CostSource = preflight.CostSource{Category: preflight.CostAPIKey, Known: true}
		plan, _ := preflight.Build(in)
		if plan.MustDigest() == digest {
			t.Fatal("a bot version change must change the digest")
		}
		changes := preflight.Diff(base.Digested(), plan.Digested())
		fields := map[string]bool{}
		for _, c := range changes {
			fields[c.Field] = true
		}
		if !fields["bot"] || !fields["cost_source"] {
			t.Fatalf("changes = %+v", changes)
		}
	})

	t.Run("the credential identity stays outside the digest", func(t *testing.T) {
		stamped := base.WithIdentity("pf-1", base.AssembledAt+300_000)
		if stamped.MustDigest() != digest {
			t.Fatal("stamping a preflight id must not change the plan digest")
		}
		if stamped.PreflightID != "pf-1" || stamped.Confirmation.PlanDigest != digest {
			t.Fatalf("stamped plan = %+v", stamped.Confirmation)
		}
	})
}

func TestBuildBlocksOnlyTheAffectedAssignment(t *testing.T) {
	t.Run("an out of bounds binding blocks the code assignment", func(t *testing.T) {
		in := baseInput()
		in.Node.AllowedRoot = "/srv/luwu-other"
		plan, _ := preflight.Build(in)
		if !strings.Contains(strings.Join(blockerCodes(plan), ","), preflight.BlockerBindingOutOfBounds) {
			t.Fatalf("blockers = %v", blockerCodes(plan))
		}
	})
	t.Run("a material review without a binding is not blocked by node checks", func(t *testing.T) {
		in := baseInput()
		in.Binding = nil
		in.Node = nil
		in.Acceptance = []preflight.AcceptanceInput{{
			ItemID: "item-1", Revision: 1, Text: "评审设计文档", Required: true,
			VerificationMethod: "manual_review", InputKind: "material",
		}}
		in.Materials[0].Required = true
		plan, _ := preflight.Build(in)
		if !plan.Ready() {
			t.Fatalf("blockers = %v", blockerCodes(plan))
		}
		if plan.Worktree != nil || plan.Node != nil {
			t.Fatal("a material review has no node and no worktree")
		}
	})
	t.Run("an unmet prerequisite blocks and a satisfied one does not", func(t *testing.T) {
		in := baseInput()
		in.Prerequisites = []preflight.PrerequisiteInput{{
			Kind: "upstream_delivered", UpstreamAssignmentID: "asg-0",
			Satisfied: false, Reason: "上游分工还没有已登记的交付", Source: preflight.SourceNone,
		}}
		plan, _ := preflight.Build(in)
		if plan.Verdict != preflight.VerdictBlocked {
			t.Fatal("an unmet prerequisite must block")
		}
		in.Prerequisites[0].Satisfied = true
		in.Prerequisites[0].Evidence = "delivery:del-1@sha1:" + sha1B
		plan2, _ := preflight.Build(in)
		if !plan2.Ready() {
			t.Fatalf("blockers = %v", blockerCodes(plan2))
		}
		if plan2.Prerequisites[0].Evidence == "" {
			t.Fatal("the satisfying evidence must be shown")
		}
	})
	t.Run("a stored cycle blocks the assignment", func(t *testing.T) {
		in := baseInput()
		in.Cycle = []string{"asg-1", "asg-2", "asg-1"}
		plan, _ := preflight.Build(in)
		if !strings.Contains(strings.Join(blockerCodes(plan), ","), preflight.BlockerDependencyCycle) {
			t.Fatalf("blockers = %v", blockerCodes(plan))
		}
	})
}

func TestMatrixOfBlockersIsExhaustive(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*preflight.Input)
		code   string
	}{
		{"cancelled task", func(in *preflight.Input) { in.Task.State = "cancelled" }, preflight.BlockerTaskNotStartable},
		{"no required acceptance item", func(in *preflight.Input) {
			in.Acceptance = []preflight.AcceptanceInput{{ItemID: "i", Revision: 1, Text: "x", Required: false, InputKind: "code"}}
		}, preflight.BlockerTaskNoAcceptance},
		{"bot disabled", func(in *preflight.Input) { in.Bot.Enabled = false }, preflight.BlockerBotDisabled},
		{"bot archived", func(in *preflight.Input) { in.Bot.Archived = true }, preflight.BlockerBotArchived},
		{"bot without a version", func(in *preflight.Input) { in.BotVersion = nil }, preflight.BlockerBotNoVersion},
		{"tool not allowed", func(in *preflight.Input) { in.BotVersion.AllowedTools = []string{"codex"} }, preflight.BlockerToolNotAllowed},
		{"tool unavailable", func(in *preflight.Input) {
			in.Node.Capability.Tools = []preflight.ToolObservation{{Name: "claude-code", Available: false}}
		}, preflight.BlockerToolUnavailable},
		{"code assignment without a binding", func(in *preflight.Input) { in.Binding = nil }, preflight.BlockerBindingRequired},
		{"binding not confirmed", func(in *preflight.Input) { in.Binding.State = "pending" }, preflight.BlockerBindingUnconfirmed},
		{"capability rejected", func(in *preflight.Input) { in.Node.Capability.Decision = "rejected" }, preflight.BlockerCapabilityRejected},
		{"baseline incomplete", func(in *preflight.Input) {
			in.Baseline = preflight.OID{Algorithm: preflight.AlgorithmSHA1, Value: "abc"}
		}, preflight.BlockerBaselineInvalid},
		{"sensitive material unauthorised", func(in *preflight.Input) {
			in.Materials[0].Sensitivity = "sensitive"
			in.Materials[0].Authorized = false
			in.Materials[0].Content = nil
		}, preflight.BlockerSensitiveMaterial},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := baseInput()
			c.mutate(&in)
			plan, _ := preflight.Build(in)
			if plan.Verdict != preflight.VerdictBlocked {
				t.Fatalf("verdict = %s", plan.Verdict)
			}
			found := false
			for _, code := range blockerCodes(plan) {
				if code == c.code {
					found = true
				}
			}
			if !found {
				t.Fatalf("blockers = %v, want %s", blockerCodes(plan), c.code)
			}
		})
	}
}

func TestUnknownCostSourceIsShownExplicitly(t *testing.T) {
	in := baseInput()
	in.BotVersion.CostSource = preflight.CostSource{Category: preflight.CostUnknown, Known: true}
	plan, _ := preflight.Build(in)
	if plan.CostSource.Known {
		t.Fatal("an unknown cost source must not be reported as known")
	}
	if plan.CostSource.Category != preflight.CostUnknown {
		t.Fatalf("category = %q", plan.CostSource.Category)
	}
	if !strings.Contains(strings.Join(warningCodes(plan), ","), preflight.WarningCostSourceUnknown) {
		t.Fatalf("warnings = %v", warningCodes(plan))
	}
	if !plan.Ready() {
		t.Fatalf("an unknown cost source is a warning, not a blocker: %v", blockerCodes(plan))
	}
}

func TestBotConfigValidation(t *testing.T) {
	valid := preflight.BotConfig{
		Role:         "backend",
		Tool:         preflight.ToolConfig{Name: "claude-code"},
		AllowedTools: []string{"claude-code"},
		Budget:       preflight.BudgetConfig{InputLimitBytes: 1024, ReservedOutputBytes: 128, ReservedSystemBytes: 128},
		Materials:    []preflight.BotMaterialConfig{{MaterialID: "mat-1", Required: true}},
	}
	valid.Normalize()
	if err := valid.Validate(); err != nil {
		t.Fatalf("a valid config was rejected: %v", err)
	}
	if valid.Tool.Mode != preflight.DefaultToolMode {
		t.Fatalf("mode = %q", valid.Tool.Mode)
	}
	if valid.CostSource.Category != preflight.CostUnknown || valid.CostSource.Known {
		t.Fatalf("cost source = %+v", valid.CostSource)
	}
	if valid.Materials[0].Ordinal != 1 {
		t.Fatalf("ordinal = %d", valid.Materials[0].Ordinal)
	}

	broken := []struct {
		name   string
		mutate func(*preflight.BotConfig)
	}{
		{"no role", func(c *preflight.BotConfig) { c.Role = "" }},
		{"no tool", func(c *preflight.BotConfig) { c.Tool.Name = "" }},
		{"unsupported mode", func(c *preflight.BotConfig) { c.Tool.Mode = "print" }},
		{"tool outside the allowed list", func(c *preflight.BotConfig) { c.AllowedTools = []string{"codex"} }},
		{"empty scope entry", func(c *preflight.BotConfig) { c.Scope = []string{" "} }},
		{"no budget", func(c *preflight.BotConfig) { c.Budget.InputLimitBytes = 0 }},
		{"budget leaves no room", func(c *preflight.BotConfig) { c.Budget.ReservedOutputBytes = 900 }},
		{"unknown cost category", func(c *preflight.BotConfig) { c.CostSource.Category = "gold" }},
		{"duplicated ordinal", func(c *preflight.BotConfig) {
			c.Materials = []preflight.BotMaterialConfig{
				{MaterialID: "mat-1", Ordinal: 1}, {MaterialID: "mat-2", Ordinal: 1},
			}
		}},
		{"same material twice", func(c *preflight.BotConfig) {
			c.Materials = []preflight.BotMaterialConfig{
				{MaterialID: "mat-1", Ordinal: 1}, {MaterialID: "mat-1", Ordinal: 2},
			}
		}},
	}
	for _, c := range broken {
		t.Run(c.name, func(t *testing.T) {
			cfg := valid
			c.mutate(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatal("expected a rejection")
			}
		})
	}
}
