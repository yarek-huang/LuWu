package acceptance

import (
	"testing"
)

// completeFacts is a task that would be acceptable on its own: one required
// item, one required assignment with a passing delivery, one current candidate
// and one current passing evidence. The execution side is left to the caller.
func completeFacts() Facts {
	const (
		itemID     = "item-1"
		assignID   = "asg-1"
		candidate  = "cand-1"
		evidenceID = "ev-1"
	)
	facts := Facts{
		TaskID: "task-1", TaskRevision: 3, ScopeRevision: 2, TaskState: "open",
		Items: []ScopeItem{{
			ItemID: itemID, Revision: 1, Text: "实现并测试", Required: true,
			VerificationMethod: MethodAutomatedTest, InputKind: "code",
			RequiredRepos: []string{"repo-1"},
		}},
		Assignments: []AssignmentRef{{
			ID: assignID, Revision: 1, Required: true, ReviewState: "passed",
			HasBinding: true, CurrentDeliveryID: strPtr("del-1"),
		}},
		CandidateSet: 4,
		Candidates: []CandidateRef{{
			RepoID: "repo-1", CandidateID: candidate, Revision: 1,
			Algorithm: "sha1", OID: "a1b2c3", Origin: "delivery",
		}},
		Materials: map[string]MaterialRef{},
		Evidence: []EvidenceRef{{
			ID: evidenceID, Result: ResultPass, Method: MethodAutomatedTest,
			SourceKind: SourceAutomationRun, Validity: ValidityCurrent,
			ConfirmedBy: "actor-1", ConfirmedAt: 1000,
			Items:     []EvidenceItemRef{{ItemID: itemID, ItemRevision: 1}},
			Repos:     []EvidenceRepoRef{{RepoID: "repo-1", Algorithm: "sha1", OID: "a1b2c3", Pinned: true, ProofOK: true}},
			Materials: []EvidenceMaterialRef{},
		}},
	}
	return facts
}

func strPtr(s string) *string { return &s }

// codesOf reports the blocker codes of one review.
func codesOf(review Review) map[string]bool {
	out := map[string]bool{}
	for _, b := range review.Blockers {
		out[b.Code] = true
	}
	return out
}

// TestTerminalBlockIsUnresolvedUntilItIsResolved is the rule of §6.3 and #18:
// a terminal blocker of an execution of this task keeps the task from being
// accepted, and reading it does not lift it.
func TestTerminalBlockIsUnresolvedUntilItIsResolved(t *testing.T) {
	facts := completeFacts()
	base := Evaluate(facts)
	if !base.Acceptable {
		t.Fatalf("模板事实本应可验收，却被阻塞: %v", base.Blockers)
	}

	facts.TerminalBlocks = []TerminalBlockRef{{
		SessionID: "ses-1", BlockID: "blk-1", RunID: "run-1", TaskID: "task-1",
		Kind: "input_denied", State: "open", Occurrence: "occ-1",
		OpenedAt: 2000, OccurrenceNo: 1,
	}}
	open := Evaluate(facts)
	if open.Acceptable {
		t.Fatal("有未解除终端阻塞时不应可验收")
	}
	if !codesOf(open)[BlockerTerminalUnresolved] {
		t.Fatalf("缺少终端阻塞的错误码: %v", open.Blockers)
	}

	// Read, not resolved: the blocker is still there and the token of the
	// execution section did not move, because reading lifted nothing.
	facts.TerminalBlocks[0].State = "read"
	read := Evaluate(facts)
	if read.Acceptable || !codesOf(read)[BlockerTerminalUnresolved] {
		t.Fatalf("已读不解除阻塞，却被当成解除: %v", read.Blockers)
	}
	if read.Sections[SectionExecution] != open.Sections[SectionExecution] {
		t.Fatal("已读改变了执行段摘要；已读不解除，摘要不应移动")
	}

	// A resolution removes the blocker and moves the execution section.
	facts.TerminalBlocks = nil
	cleared := Evaluate(facts)
	if !cleared.Acceptable {
		t.Fatalf("阻塞解除后应可验收: %v", cleared.Blockers)
	}
	if cleared.Sections[SectionExecution] == open.Sections[SectionExecution] {
		t.Fatal("解除阻塞后执行段摘要未变化")
	}
	if cleared.ReviewToken == open.ReviewToken {
		t.Fatal("解除阻塞后 token 未变化")
	}
}

// TestUnverifiedLaunchBlocksAcceptance covers the unknown execution: a send
// whose outcome was never verified is not a finished execution.
func TestUnverifiedLaunchBlocksAcceptance(t *testing.T) {
	facts := completeFacts()
	facts.UnknownExecutions = []UnknownExecutionRef{{
		RunID: "run-1", AssignmentID: "asg-1", AttemptID: "att-1",
		AttemptOutcome: "unknown", NodeID: "node-1", Phase: "launch_unknown",
	}}
	review := Evaluate(facts)
	if review.Acceptable {
		t.Fatal("有未核实执行时不应可验收")
	}
	if !codesOf(review)[BlockerExecutionUnknown] {
		t.Fatalf("缺少未核实执行的错误码: %v", review.Blockers)
	}
	if review.Sections[SectionExecution] == Evaluate(completeFacts()).Sections[SectionExecution] {
		t.Fatal("未核实执行未进入 token 的执行段")
	}
}
