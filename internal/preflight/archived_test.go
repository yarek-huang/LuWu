package preflight_test

// Regression tests for #89 (review of #88): an archived node, an archived
// binding and an archived material are logically deleted objects, so the
// assembly must refuse them as inputs of a new distribution instead of reading
// the rest of their fields as if they were still live.

import (
	"strings"
	"testing"

	"github.com/yarek-huang/LuWu/internal/preflight"
)

// archivedInput is a complete, ready-to-assemble input: node, binding and one
// material are all present and healthy, so the only blocker a subtest sees is
// the archive mark it sets itself.
func archivedInput() preflight.Input {
	return preflight.Input{
		Now:        1700000000000,
		ProjectID:  "proj-1",
		Task:       preflight.TaskInput{ID: "task-1", Title: "任务", Goal: "目标", State: "open", Revision: 1},
		Acceptance: []preflight.AcceptanceInput{{ItemID: "item-1", Revision: 1, Text: "单测通过", Required: true, VerificationMethod: "automated_test", InputKind: "code"}},
		Assignment: preflight.AssignmentInput{ID: "asg-1", Revision: 1, Required: true, Goal: "实现"},
		Bot:        preflight.BotInput{ID: "bot-1", Name: "Bot", Enabled: true, MaxConcurrency: 1},
		BotVersion: &preflight.BotVersionInput{
			ID: "bv-1", Number: 1, Role: "backend", AllowedTools: []string{"claude-code"},
			Tool:       preflight.ToolChoice{Name: "claude-code", Mode: "interactive-pty"},
			CostSource: preflight.CostSource{Category: preflight.CostSubscription, Known: true},
			Budget:     preflight.BudgetConfig{InputLimitBytes: 8192, ReservedOutputBytes: 512, ReservedSystemBytes: 256},
		},
		Node: &preflight.NodeInput{
			ID: "node-1", DisplayName: "构建机", OS: "linux", AllowedRoot: "/srv/luwu",
			IdentityState: "confirmed",
			Capability: &preflight.CapabilitySection{
				SnapshotID: "cap-1", Source: preflight.SourceNodeObserved, Trusted: true,
				Decision: "accepted", SchemaMatches: true,
				Tools: []preflight.ToolObservation{{Name: "claude-code", Version: "2.1.0", Available: true}},
			},
		},
		Binding: &preflight.BindingInput{
			ID: "bind-1", Revision: 1, RepoID: "repo-1", LogicalKey: "backend",
			CanonicalPath: "/srv/luwu/backend", PathKey: "/srv/luwu/backend", State: "confirmed",
		},
		Baseline: preflight.OID{Algorithm: preflight.AlgorithmSHA1, Value: sha1A},
		Materials: []preflight.MaterialInput{{
			MaterialID: "mat-1", Name: "约定", SourceRef: "material:mat-1", Sensitivity: "normal",
			Revision: 1, ContentDigest: strings.Repeat("d", 64), ByteSize: 12,
			Content: []byte("约定正文内容"), Required: true, Authorized: true, Ordinal: 1,
		}},
	}
}

func hasBlocker(plan preflight.Plan, code string) (preflight.Blocker, bool) {
	for _, b := range plan.Blockers {
		if b.Code == code {
			return b, true
		}
	}
	return preflight.Blocker{}, false
}

func TestArchivedObjectsBlockTheAssembly(t *testing.T) {
	t.Run("the live input assembles ready", func(t *testing.T) {
		plan, _ := preflight.Build(archivedInput())
		if !plan.Ready() || len(plan.Blockers) != 0 {
			t.Fatalf("verdict=%s blockers=%v", plan.Verdict, plan.Blockers)
		}
	})

	t.Run("an archived node blocks with NODE_ARCHIVED", func(t *testing.T) {
		in := archivedInput()
		in.Node.Archived = true
		plan, _ := preflight.Build(in)
		blocker, ok := hasBlocker(plan, preflight.BlockerNodeArchived)
		if !ok {
			t.Fatalf("blockers = %v", plan.Blockers)
		}
		if plan.Ready() || plan.Verdict != preflight.VerdictBlocked {
			t.Fatalf("verdict = %s, an archived node must not be ready", plan.Verdict)
		}
		if !strings.Contains(blocker.Message, "节点已归档") {
			t.Fatalf("blocker message = %q", blocker.Message)
		}
		if blocker.Details["node_id"] != "node-1" {
			t.Fatalf("blocker details = %v", blocker.Details)
		}
	})

	t.Run("an archived binding blocks with BINDING_ARCHIVED", func(t *testing.T) {
		in := archivedInput()
		in.Binding.Archived = true
		plan, _ := preflight.Build(in)
		blocker, ok := hasBlocker(plan, preflight.BlockerBindingArchived)
		if !ok {
			t.Fatalf("blockers = %v", plan.Blockers)
		}
		if plan.Ready() || plan.Verdict != preflight.VerdictBlocked {
			t.Fatalf("verdict = %s, an archived binding must not be ready", plan.Verdict)
		}
		if !strings.Contains(blocker.Message, "绑定已归档") {
			t.Fatalf("blocker message = %q", blocker.Message)
		}
		if blocker.Details["binding_id"] != "bind-1" {
			t.Fatalf("blocker details = %v", blocker.Details)
		}
	})

	t.Run("an archived material blocks with MATERIAL_ARCHIVED and its body is not rendered", func(t *testing.T) {
		in := archivedInput()
		in.Materials[0].Archived = true
		in.Materials[0].Content = []byte("这段正文绝不能进入渲染文档")
		plan, snapshot := preflight.Build(in)
		blocker, ok := hasBlocker(plan, preflight.BlockerMaterialArchived)
		if !ok {
			t.Fatalf("blockers = %v", plan.Blockers)
		}
		if plan.Ready() || plan.Verdict != preflight.VerdictBlocked {
			t.Fatalf("verdict = %s, an archived material must not be ready", plan.Verdict)
		}
		if !strings.Contains(blocker.Message, "材料已归档") {
			t.Fatalf("blocker message = %q", blocker.Message)
		}
		if strings.Contains(string(snapshot.Rendered), "这段正文绝不能进入渲染文档") {
			t.Fatal("the body of an archived material reached the rendered document")
		}
		omitted := false
		for _, o := range plan.Omissions {
			if o.MaterialID == "mat-1" && o.Reason == preflight.OmitArchived {
				omitted = true
			}
		}
		if !omitted {
			t.Fatalf("omissions = %v, want the archived material listed as archived", plan.Omissions)
		}
	})
}
