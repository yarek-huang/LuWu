// Package acceptance holds the rules that decide whether a task may be accepted:
// required inputs, candidate coverage, verification method compatibility,
// evidence validity and conflicts (§7.3, §7.4).
//
// Nothing here touches the store, the network or the clock. The caller loads the
// current facts and asks for a Review; the review is a pure function of those
// facts, so the same state always produces the same blockers and the same
// review token. That is what makes a stale page detectable instead of a matter
// of guessing which fields a page happened to send.
package acceptance

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
)

// Blocker codes returned to the client.
const (
	BlockerNoRequiredItem       = "NO_REQUIRED_ACCEPTANCE_ITEM"
	BlockerNoRequiredAssignment = "NO_REQUIRED_ASSIGNMENT"
	BlockerItemInputIncomplete  = "ITEM_INPUT_INCOMPLETE"
	BlockerMissingCandidate     = "MISSING_REPO_CANDIDATE"
	BlockerCandidateReviewDue   = "CANDIDATE_SOURCE_CHANGED"
	BlockerMissingMaterial      = "MISSING_MATERIAL_VERSION"
	BlockerMissingEvidence      = "MISSING_EVIDENCE"
	BlockerEvidenceStale        = "EVIDENCE_STALE"
	BlockerEvidenceFailed       = "EVIDENCE_FAILED"
	BlockerEvidenceUnverified   = "EVIDENCE_UNVERIFIED"
	BlockerAutomatedRequired    = "AUTOMATED_REQUIRED"
	BlockerMissingRepoInput     = "MISSING_REPO_INPUT"
	BlockerWrongRepoInput       = "WRONG_REPO_INPUT"
	BlockerEvidenceConflict     = "EVIDENCE_CONFLICT"
	BlockerAssignmentNotPassed  = "ASSIGNMENT_DELIVERY_NOT_CONFIRMED"
	BlockerTaskNotAcceptable    = "TASK_STATE_NOT_ACCEPTABLE"
	// BlockerTerminalUnresolved is a terminal that is bound to one of this
	// task's executions and still carries an unresolved blocking condition. A
	// block that was only read is still unresolved.
	BlockerTerminalUnresolved = "TERMINAL_BLOCK_UNRESOLVED"
	// BlockerExecutionUnknown is a launch whose outcome was never verified.
	BlockerExecutionUnknown = "EXECUTION_OUTCOME_UNKNOWN"
)

// verification methods of an acceptance item and of an evidence record.
const (
	MethodAutomatedTest = "automated_test"
	MethodManualTest    = "manual_test"
	MethodManualReview  = "manual_review"
	MethodMixed         = "mixed"

	SourceAutomationRun  = "automation_run"
	SourceHumanExecution = "human_execution"
	SourceHumanReview    = "human_review"
	SourceMixed          = "mixed"

	ValidityCurrent    = "current"
	ValidityStale      = "stale"
	ValidityUnverified = "unverified"

	ResultPass       = "pass"
	ResultFail       = "fail"
	ResultIncomplete = "incomplete"

	ConflictOpen = "open"
)

// ScopeItem is one acceptance item revision together with its required inputs.
type ScopeItem struct {
	ItemID             string   `json:"item_id"`
	StableKey          string   `json:"stable_key"`
	Revision           int64    `json:"revision"`
	Text               string   `json:"text"`
	Required           bool     `json:"required"`
	VerificationMethod string   `json:"verification_method"`
	InputKind          string   `json:"input_kind"`
	RequiredRepos      []string `json:"required_repos"`
	RequiredMaterials  []string `json:"required_materials"`
}

// AssignmentRef is the acceptance relevant part of one assignment.
type AssignmentRef struct {
	ID          string `json:"id"`
	Revision    int64  `json:"revision"`
	Required    bool   `json:"required"`
	ReviewState string `json:"review_state"`
	// HasBinding separates code work from a material or design review: a review
	// assignment has no repository, so it is confirmed by the material evidence
	// and never has to invent a delivery or a run (§7.3).
	HasBinding        bool    `json:"has_binding"`
	CurrentDeliveryID *string `json:"current_delivery_id,omitempty"`
}

// SourceRef is one source delivery of a candidate.
type SourceRef struct {
	DeliveryID string `json:"delivery_id"`
	Adoption   string `json:"adoption"`
	Reason     string `json:"reason,omitempty"`
	ReviewRef  string `json:"review_ref,omitempty"`
}

// CandidateRef is one repository's candidate in the current candidate list.
type CandidateRef struct {
	RepoID      string      `json:"repo_id"`
	CandidateID string      `json:"candidate_id"`
	Revision    int64       `json:"revision"`
	Algorithm   string      `json:"commit_algorithm"`
	OID         string      `json:"commit_oid"`
	Origin      string      `json:"origin"`
	ReviewDue   bool        `json:"review_due"`
	ReviewNote  string      `json:"review_note,omitempty"`
	Sources     []SourceRef `json:"sources"`
}

// EvidenceItemRef names one acceptance item revision an evidence answers.
type EvidenceItemRef struct {
	ItemID       string `json:"item_id"`
	ItemRevision int64  `json:"item_revision"`
}

// EvidenceRepoRef is one repository input of an evidence record.
type EvidenceRepoRef struct {
	RepoID    string `json:"repo_id"`
	Algorithm string `json:"commit_algorithm"`
	OID       string `json:"commit_oid"`
	Pinned    bool   `json:"pinned"`
	// ProofOK reports whether the input rests on a trusted node observation of
	// the object at the target node (§7.2). A claim is never proof.
	ProofOK bool   `json:"proof_ok"`
	Note    string `json:"note,omitempty"`
}

// EvidenceMaterialRef is one fixed material version an evidence depended on.
type EvidenceMaterialRef struct {
	MaterialID string `json:"material_id"`
	Revision   int64  `json:"material_revision"`
	Digest     string `json:"content_digest"`
}

// EvidenceRef is the acceptance relevant part of one evidence record.
type EvidenceRef struct {
	ID           string                `json:"id"`
	Result       string                `json:"result"`
	Method       string                `json:"verification_method"`
	SourceKind   string                `json:"source_kind"`
	Validity     string                `json:"validity"`
	ConfirmedBy  string                `json:"confirmed_by"`
	ConfirmedAt  int64                 `json:"confirmed_at"`
	SupersedesID string                `json:"supersedes_id,omitempty"`
	Items        []EvidenceItemRef     `json:"items"`
	Repos        []EvidenceRepoRef     `json:"repos"`
	Materials    []EvidenceMaterialRef `json:"materials"`
}

// ConflictReviewRef is one human resolution of a conflict.
type ConflictReviewRef struct {
	ID            string `json:"id"`
	Decision      string `json:"decision"`
	Reason        string `json:"reason"`
	ReviewerID    string `json:"reviewer_id"`
	ReviewedAt    int64  `json:"reviewed_at"`
	ReplacementID string `json:"replacement_id,omitempty"`
}

// ConflictRef is one evidence conflict with its members and reviews.
type ConflictRef struct {
	ID           string              `json:"id"`
	ItemID       string              `json:"item_id"`
	ItemRevision int64               `json:"item_revision"`
	ScopeRef     string              `json:"scope_ref"`
	State        string              `json:"state"`
	Members      []string            `json:"members"`
	Reviews      []ConflictReviewRef `json:"reviews"`
}

// MaterialRef is one material at its current revision.
type MaterialRef struct {
	MaterialID string `json:"material_id"`
	Revision   int64  `json:"material_revision"`
	Digest     string `json:"content_digest"`
}

// TerminalBlockRef is one unresolved blocking condition of a terminal that is
// bound to an execution of this task. A read block is still unresolved: reading
// it did not lift the condition, only a human resolution does.
type TerminalBlockRef struct {
	SessionID    string `json:"session_id"`
	BlockID      string `json:"block_id"`
	RunID        string `json:"run_id"`
	TaskID       string `json:"task_id"`
	Kind         string `json:"kind"`
	State        string `json:"state"`
	Occurrence   string `json:"occurrence"`
	OpenedAt     int64  `json:"opened_at"`
	OccurrenceNo int    `json:"occurrence_no"`
}

// UnknownExecutionRef is one launch whose outcome was never verified. A send
// that may or may not have started is not a finished execution, so it blocks
// acceptance until a reconciliation concludes it.
type UnknownExecutionRef struct {
	RunID          string `json:"run_id"`
	AssignmentID   string `json:"assignment_id"`
	AttemptID      string `json:"attempt_id"`
	AttemptOutcome string `json:"attempt_outcome"`
	NodeID         string `json:"node_id,omitempty"`
	Phase          string `json:"phase"`
}

// Facts is everything the rules need about one task at one moment.
type Facts struct {
	TaskID        string
	TaskRevision  int64
	ScopeRevision int64
	TaskState     string
	Items         []ScopeItem
	Assignments   []AssignmentRef
	CandidateSet  int64
	Candidates    []CandidateRef
	Materials     map[string]MaterialRef
	Evidence      []EvidenceRef
	Conflicts     []ConflictRef
	// TerminalBlocks and UnknownExecutions carry the execution side of the
	// task: an unresolved terminal blocker or an unverified launch keeps the
	// task from being accepted no matter how complete the evidence is.
	TerminalBlocks    []TerminalBlockRef
	UnknownExecutions []UnknownExecutionRef
}

// Blocker is one reason a task cannot be accepted now.
type Blocker struct {
	Code    string         `json:"code"`
	ItemID  string         `json:"item_id,omitempty"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// ItemVerdict is the per item conclusion of the review.
type ItemVerdict struct {
	ItemID       string   `json:"item_id"`
	Revision     int64    `json:"revision"`
	Required     bool     `json:"required"`
	Satisfied    bool     `json:"satisfied"`
	EvidenceIDs  []string `json:"evidence_ids"`
	MissingRepos []string `json:"missing_repos,omitempty"`
}

// ChangedInput describes one dependency that moved after a report was written.
type ChangedInput struct {
	RepoID     string `json:"repo_id,omitempty"`
	MaterialID string `json:"material_id,omitempty"`
	ItemID     string `json:"item_id,omitempty"`
	Before     string `json:"before"`
	After      string `json:"after"`
	Reason     string `json:"reason"`
}

// Review is the whole acceptance view: what is missing, why, and a token that
// identifies this exact view.
type Review struct {
	TaskID        string         `json:"task_id"`
	TaskRevision  int64          `json:"task_revision"`
	ScopeRevision int64          `json:"scope_revision"`
	CandidateSet  int64          `json:"candidate_set_revision"`
	Candidates    []CandidateRef `json:"candidates"`
	Items         []ItemVerdict  `json:"items"`
	Blockers      []Blocker      `json:"blockers"`
	Acceptable    bool           `json:"acceptable"`
	StaleEvidence []string       `json:"stale_evidence_ids"`
	ChangedInputs []ChangedInput `json:"changed_inputs"`
	ReviewToken   string         `json:"review_token"`
	// Sections carries the per section digests so a rejected token can name what
	// moved instead of telling the user the page is merely old.
	Sections map[string]string `json:"sections"`
}

// TokenVersion prefixes every review token so a future format is recognisable.
const TokenVersion = "v1"

// section names included in the token.
const (
	SectionScope       = "scope"
	SectionAssignments = "assignments"
	SectionCandidates  = "candidates"
	SectionEvidence    = "evidence"
	SectionConflicts   = "conflicts"
	// SectionExecution covers the execution side: the unresolved terminal
	// blockers of this task's bound terminals and the launches whose outcome
	// was never verified. A block that only moved from open to read leaves this
	// section unchanged, because reading it did not lift anything.
	SectionExecution = "execution"
)

// SectionOrder is the fixed order of the token sections.
var SectionOrder = []string{SectionScope, SectionAssignments, SectionCandidates, SectionEvidence, SectionConflicts, SectionExecution}

// Evaluate computes the acceptance review of one task. The result is a pure
// function of facts: the same facts give the same token, which is what makes an
// old page detectable (§7.4).
func Evaluate(facts Facts) Review {
	review := Review{
		TaskID:        facts.TaskID,
		TaskRevision:  facts.TaskRevision,
		ScopeRevision: facts.ScopeRevision,
		CandidateSet:  facts.CandidateSet,
		Candidates:    sortedCandidates(facts.Candidates),
		Items:         []ItemVerdict{},
		Blockers:      []Blocker{},
		StaleEvidence: []string{},
		ChangedInputs: []ChangedInput{},
		Sections:      map[string]string{},
	}
	candByRepo := map[string]CandidateRef{}
	for _, c := range review.Candidates {
		candByRepo[c.RepoID] = c
	}

	if facts.TaskState == "accepted" {
		review.Blockers = append(review.Blockers, Blocker{
			Code:    BlockerTaskNotAcceptable,
			Message: "任务已验收，调整范围前必须先显式重开",
			Details: map[string]any{"state": facts.TaskState},
		})
	}

	requiredItems := 0
	for _, item := range facts.Items {
		if item.Required {
			requiredItems++
		}
	}
	if requiredItems == 0 {
		review.Blockers = append(review.Blockers, Blocker{
			Code:    BlockerNoRequiredItem,
			Message: "任务没有必需的验收项，不能通过验收",
		})
	}
	requiredAssignments := 0
	for _, a := range facts.Assignments {
		if a.Required {
			requiredAssignments++
		}
	}
	if requiredAssignments == 0 {
		review.Blockers = append(review.Blockers, Blocker{
			Code:    BlockerNoRequiredAssignment,
			Message: "任务没有必需的分工，不能通过验收",
		})
	}

	// Required assignments: each one needs a human confirmed delivery of the
	// version the task points at. A run exit code never stands in for that.
	for _, a := range facts.Assignments {
		if !a.Required || !a.HasBinding {
			// A material or design review has no repository and no delivery: the
			// record of it is the material evidence with its confirmer and time.
			continue
		}
		if a.ReviewState != "passed" || a.CurrentDeliveryID == nil {
			review.Blockers = append(review.Blockers, Blocker{
				Code:    BlockerAssignmentNotPassed,
				Message: "必需分工的交付尚未由人复核通过",
				Details: map[string]any{
					"assignment_id": a.ID, "review_state": a.ReviewState,
					"current_delivery_id": a.CurrentDeliveryID,
				},
			})
		}
	}

	// A candidate whose source delivery changed waits for a human
	// re-confirmation: the version is never switched automatically and the task
	// cannot be accepted on a candidate that is due review (§7.2).
	for _, c := range review.Candidates {
		if !c.ReviewDue {
			continue
		}
		review.Blockers = append(review.Blockers, Blocker{
			Code:    BlockerCandidateReviewDue,
			Message: "候选的来源交付已变化，需要人工重新确认后才能继续验收",
			Details: map[string]any{
				"repo_id": c.RepoID, "candidate_id": c.CandidateID,
				"commit_oid": c.OID, "review_note": c.ReviewNote,
			},
		})
	}

	// Open conflicts block the whole acceptance, whatever else is in place.
	for _, c := range sortedConflicts(facts.Conflicts) {
		if c.State != ConflictOpen {
			continue
		}
		review.Blockers = append(review.Blockers, Blocker{
			Code:    BlockerEvidenceConflict,
			Message: "该验收项存在尚未解决的证据冲突",
			ItemID:  c.ItemID,
			Details: map[string]any{
				"conflict_id": c.ID, "item_id": c.ItemID, "item_revision": c.ItemRevision,
				"scope_ref": c.ScopeRef, "members": c.Members,
			},
		})
	}

	// An unresolved terminal blocker of an execution of this task blocks the
	// acceptance: the execution is not in a state a person confirmed. A block
	// that was only read is still unresolved, and a block of another task's
	// terminal never appears in these facts at all.
	for _, tb := range sortedTerminalBlocks(facts.TerminalBlocks) {
		review.Blockers = append(review.Blockers, Blocker{
			Code:    BlockerTerminalUnresolved,
			Message: "该任务的终端仍有未解除的阻塞，不能验收",
			Details: map[string]any{
				"session_id": tb.SessionID, "block_id": tb.BlockID, "run_id": tb.RunID,
				"task_id": tb.TaskID, "kind": tb.Kind, "state": tb.State,
				"occurrence": tb.Occurrence, "opened_at": tb.OpenedAt,
			},
		})
	}

	// A launch whose outcome was never verified is not a finished execution: it
	// keeps the task from being accepted until a reconciliation concludes it.
	for _, ue := range sortedUnknownExecutions(facts.UnknownExecutions) {
		review.Blockers = append(review.Blockers, Blocker{
			Code:    BlockerExecutionUnknown,
			Message: "该任务仍有未核实的执行，不能验收",
			Details: map[string]any{
				"run_id": ue.RunID, "assignment_id": ue.AssignmentID,
				"attempt_id": ue.AttemptID, "attempt_outcome": ue.AttemptOutcome,
				"node_id": ue.NodeID, "phase": ue.Phase,
			},
		})
	}

	for _, item := range facts.Items {
		verdict := evaluateItem(item, facts, candByRepo, &review)
		review.Items = append(review.Items, verdict)
		if !item.Required {
			continue
		}
		if !verdict.Satisfied {
			review.Blockers = append(review.Blockers, itemBlockers(item, facts, candByRepo, verdict)...)
		}
	}

	sortBlockers(review.Blockers)
	review.Acceptable = len(review.Blockers) == 0
	review.ReviewToken, review.Sections = token(facts, review)
	return review
}

// evaluateItem decides whether one item is satisfied by current evidence of the
// right verification method covering every required input.
func evaluateItem(item ScopeItem, facts Facts, candByRepo map[string]CandidateRef, review *Review) ItemVerdict {
	verdict := ItemVerdict{
		ItemID: item.ItemID, Revision: item.Revision, Required: item.Required,
		EvidenceIDs: []string{},
	}
	missingRepos := missingCandidateRepos(item, candByRepo)
	verdict.MissingRepos = missingRepos

	for _, ev := range facts.Evidence {
		if !namesItem(ev, item) {
			continue
		}
		if ev.Validity == ValidityStale {
			review.StaleEvidence = append(review.StaleEvidence, ev.ID)
			review.ChangedInputs = append(review.ChangedInputs, changedInputsOf(ev, item, facts, candByRepo)...)
			continue
		}
		if ev.Validity != ValidityCurrent || ev.Result != ResultPass {
			continue
		}
		if !methodCovers(ev, item) {
			continue
		}
		if len(missingRepos) > 0 {
			continue
		}
		if !coversRequiredInputs(ev, item, candByRepo, facts.Materials) {
			continue
		}
		verdict.Satisfied = true
		verdict.EvidenceIDs = appendUnique(verdict.EvidenceIDs, ev.ID)
	}
	sort.Strings(verdict.EvidenceIDs)
	return verdict
}

// itemBlockers explains why an unsatisfied required item is unsatisfied. The
// codes are the ones §4.2 and §7.3 name, so a client can act on them.
func itemBlockers(item ScopeItem, facts Facts, candByRepo map[string]CandidateRef, verdict ItemVerdict) []Blocker {
	var out []Blocker
	if len(verdict.EvidenceIDs) == 0 && verdict.MissingRepos != nil {
		// Already reported through the candidate blocker below.
		_ = verdict.MissingRepos
	}
	if item.InputKind == "code" && len(item.RequiredRepos) == 0 {
		out = append(out, Blocker{
			Code:    BlockerItemInputIncomplete,
			ItemID:  item.ItemID,
			Message: "代码验收项必须固定必需的仓库输入",
			Details: map[string]any{"item_revision": item.Revision},
		})
		return out
	}
	if item.InputKind == "material" && len(item.RequiredMaterials) == 0 {
		out = append(out, Blocker{
			Code:    BlockerItemInputIncomplete,
			ItemID:  item.ItemID,
			Message: "材料评审项必须固定检查的材料版本",
			Details: map[string]any{"item_revision": item.Revision},
		})
		return out
	}
	for _, repoID := range item.RequiredRepos {
		if _, ok := candByRepo[repoID]; !ok {
			out = append(out, Blocker{
				Code:    BlockerMissingCandidate,
				ItemID:  item.ItemID,
				Message: "该验收项要求的仓库还没有最终候选版本",
				Details: map[string]any{"repo_id": repoID, "item_revision": item.Revision},
			})
			continue
		}
	}
	for _, materialID := range item.RequiredMaterials {
		if _, ok := facts.Materials[materialID]; !ok {
			out = append(out, Blocker{
				Code:    BlockerMissingMaterial,
				ItemID:  item.ItemID,
				Message: "该验收项要求的材料不存在",
				Details: map[string]any{"material_id": materialID},
			})
		}
	}
	if len(out) > 0 {
		return out
	}

	// Evidence exists for this item but cannot satisfy it: say which part fails
	// instead of a generic "not verified".
	var (
		staleIDs     []string
		manualOnly   bool
		failedIDs    []string
		unverifiedID []string
		missingRepo  map[string]bool
		wrongRepo    []ChangedInput
		fullCover    bool
	)
	missingRepo = map[string]bool{}
	for _, ev := range facts.Evidence {
		if !namesItem(ev, item) {
			continue
		}
		switch {
		case ev.Validity == ValidityStale:
			staleIDs = append(staleIDs, ev.ID)
			continue
		case ev.Validity == ValidityUnverified:
			unverifiedID = append(unverifiedID, ev.ID)
			continue
		case ev.Result == ResultFail:
			failedIDs = append(failedIDs, ev.ID)
			continue
		case ev.Result != ResultPass:
			continue
		}
		if !methodCovers(ev, item) {
			manualOnly = true
			continue
		}
		gaps, wrong := inputGaps(ev, item, candByRepo, facts.Materials)
		for _, g := range gaps {
			missingRepo[g] = true
		}
		wrongRepo = append(wrongRepo, wrong...)
		if len(gaps) == 0 && len(wrong) == 0 {
			fullCover = true
		}
	}

	if manualOnly && !fullCover {
		out = append(out, Blocker{
			Code:    BlockerAutomatedRequired,
			ItemID:  item.ItemID,
			Message: "该验收项要求自动化结果，人工确认不能替代",
			Details: map[string]any{
				"item_revision": item.Revision, "required_method": item.VerificationMethod,
			},
		})
	}
	if len(missingRepo) > 0 {
		repos := make([]string, 0, len(missingRepo))
		for r := range missingRepo {
			repos = append(repos, r)
		}
		sort.Strings(repos)
		out = append(out, Blocker{
			Code:    BlockerMissingRepoInput,
			ItemID:  item.ItemID,
			Message: "证据没有覆盖该验收项要求的全部仓库，漏仓的报告不满足要求",
			Details: map[string]any{"missing_repos": repos, "item_revision": item.Revision},
		})
	}
	if len(wrongRepo) > 0 {
		sortChangedInputs(wrongRepo)
		out = append(out, Blocker{
			Code:    BlockerWrongRepoInput,
			ItemID:  item.ItemID,
			Message: "证据验证的版本与当前候选版本不一致",
			Details: map[string]any{"changed_inputs": wrongRepo, "item_revision": item.Revision},
		})
	}
	if len(staleIDs) > 0 {
		sort.Strings(staleIDs)
		out = append(out, Blocker{
			Code:    BlockerEvidenceStale,
			ItemID:  item.ItemID,
			Message: "依赖的输入已变化，旧报告不再适用，需要按新版本复测",
			Details: map[string]any{"evidence_ids": staleIDs},
		})
	}
	if len(failedIDs) > 0 {
		sort.Strings(failedIDs)
		out = append(out, Blocker{
			Code:    BlockerEvidenceFailed,
			ItemID:  item.ItemID,
			Message: "该验收项的最近验证未通过",
			Details: map[string]any{"evidence_ids": failedIDs},
		})
	}
	if len(unverifiedID) > 0 && len(failedIDs) == 0 {
		sort.Strings(unverifiedID)
		out = append(out, Blocker{
			Code:    BlockerEvidenceUnverified,
			ItemID:  item.ItemID,
			Message: "证据的输入或依赖未固定，不能参与验收",
			Details: map[string]any{"evidence_ids": unverifiedID},
		})
	}
	if len(out) == 0 {
		out = append(out, Blocker{
			Code:    BlockerMissingEvidence,
			ItemID:  item.ItemID,
			Message: "该验收项缺少有效通过的证据",
			Details: map[string]any{"item_revision": item.Revision},
		})
	}
	return out
}

func namesItem(ev EvidenceRef, item ScopeItem) bool {
	for _, ref := range ev.Items {
		if ref.ItemID == item.ItemID && ref.ItemRevision == item.Revision {
			return true
		}
	}
	return false
}

// methodCovers reports whether an evidence record satisfies the verification
// method an item requires (§7.3 table). A purely manual record never covers an
// automated requirement.
func methodCovers(ev EvidenceRef, item ScopeItem) bool {
	switch item.VerificationMethod {
	case MethodAutomatedTest:
		if ev.Method != MethodAutomatedTest && ev.Method != MethodMixed {
			return false
		}
		return ev.SourceKind == SourceAutomationRun || ev.SourceKind == SourceMixed
	case MethodManualTest:
		return ev.Method == MethodManualTest || ev.Method == MethodMixed
	case MethodManualReview:
		return ev.Method == MethodManualReview || ev.Method == MethodMixed
	case MethodMixed:
		return ev.Method == MethodMixed
	default:
		return false
	}
}

// coversRequiredInputs reports whether an evidence record verifies exactly the
// inputs the item requires at the current versions.
func coversRequiredInputs(ev EvidenceRef, item ScopeItem, candByRepo map[string]CandidateRef, materials map[string]MaterialRef) bool {
	gaps, wrong := inputGaps(ev, item, candByRepo, materials)
	return len(gaps) == 0 && len(wrong) == 0
}

// inputGaps lists the required repositories the evidence misses and the inputs
// whose version differs from the current one.
func inputGaps(ev EvidenceRef, item ScopeItem, candByRepo map[string]CandidateRef, materials map[string]MaterialRef) (missing []string, wrong []ChangedInput) {
	verified := map[string]EvidenceRepoRef{}
	for _, r := range ev.Repos {
		verified[r.RepoID] = r
	}
	for _, repoID := range item.RequiredRepos {
		in, ok := verified[repoID]
		if !ok {
			missing = append(missing, repoID)
			continue
		}
		cand, hasCand := candByRepo[repoID]
		if !hasCand {
			missing = append(missing, repoID)
			continue
		}
		if in.Algorithm != cand.Algorithm || in.OID != cand.OID {
			wrong = append(wrong, ChangedInput{
				RepoID: repoID, Before: in.OID, After: cand.OID, Reason: "candidate_changed",
			})
		}
	}
	verifiedMaterials := map[string]EvidenceMaterialRef{}
	for _, m := range ev.Materials {
		verifiedMaterials[m.MaterialID] = m
	}
	for _, materialID := range item.RequiredMaterials {
		in, ok := verifiedMaterials[materialID]
		if !ok {
			missing = append(missing, "material:"+materialID)
			continue
		}
		cur, hasCur := materials[materialID]
		if !hasCur {
			missing = append(missing, "material:"+materialID)
			continue
		}
		if in.Revision != cur.Revision || in.Digest != cur.Digest {
			wrong = append(wrong, ChangedInput{
				MaterialID: materialID,
				Before:     itoa(in.Revision) + ":" + in.Digest,
				After:      itoa(cur.Revision) + ":" + cur.Digest,
				Reason:     "material_changed",
			})
		}
	}
	sort.Strings(missing)
	return missing, wrong
}

// changedInputsOf explains what moved under an already stale report.
func changedInputsOf(ev EvidenceRef, item ScopeItem, facts Facts, candByRepo map[string]CandidateRef) []ChangedInput {
	var out []ChangedInput
	for _, r := range ev.Repos {
		cand, ok := candByRepo[r.RepoID]
		if !ok {
			out = append(out, ChangedInput{
				RepoID: r.RepoID, Before: r.OID, After: "", Reason: "candidate_removed",
			})
			continue
		}
		if cand.Algorithm != r.Algorithm || cand.OID != r.OID {
			out = append(out, ChangedInput{
				RepoID: r.RepoID, Before: r.OID, After: cand.OID, Reason: "candidate_changed",
			})
		}
	}
	for _, m := range ev.Materials {
		cur, ok := facts.Materials[m.MaterialID]
		if !ok {
			continue
		}
		if cur.Revision != m.Revision || cur.Digest != m.Digest {
			out = append(out, ChangedInput{
				MaterialID: m.MaterialID,
				Before:     itoa(m.Revision) + ":" + m.Digest,
				After:      itoa(cur.Revision) + ":" + cur.Digest,
				Reason:     "material_changed",
			})
		}
	}
	for _, ref := range ev.Items {
		for _, it := range facts.Items {
			if it.ItemID == ref.ItemID && it.Revision != ref.ItemRevision {
				out = append(out, ChangedInput{
					ItemID: ref.ItemID, Before: itoa(ref.ItemRevision), After: itoa(it.Revision),
					Reason: "item_revised",
				})
			}
		}
	}
	sortChangedInputs(out)
	return out
}

func missingCandidateRepos(item ScopeItem, candByRepo map[string]CandidateRef) []string {
	var missing []string
	for _, repoID := range item.RequiredRepos {
		if _, ok := candByRepo[repoID]; !ok {
			missing = append(missing, repoID)
		}
	}
	sort.Strings(missing)
	return missing
}

// token builds the review token and the per section digests it is made of. Each
// section digest is short so the whole token stays one readable string, and a
// rejected token can name the sections that moved.
func token(facts Facts, review Review) (string, map[string]string) {
	sections := map[string]string{
		SectionScope:       digestOf(scopeSection(facts)),
		SectionAssignments: digestOf(assignmentsSection(facts)),
		SectionCandidates:  digestOf(candidatesSection(review)),
		SectionEvidence:    digestOf(evidenceSection(facts, review)),
		SectionConflicts:   digestOf(conflictsSection(facts)),
		SectionExecution:   digestOf(executionSection(facts)),
	}
	parts := make([]string, 0, len(SectionOrder))
	for _, name := range SectionOrder {
		parts = append(parts, sections[name])
	}
	return TokenVersion + ":" + strings.Join(parts, "."), sections
}

// TokenMatches compares a submitted token with the current one.
func TokenMatches(current, submitted string) bool {
	return strings.TrimSpace(submitted) != "" && subtleEqual(current, strings.TrimSpace(submitted))
}

// ChangedSections names the sections whose digest differs between two tokens of
// the same version. An unparseable token reports every section.
func ChangedSections(current, submitted string) []string {
	cur, curOK := splitToken(current)
	sub, subOK := splitToken(submitted)
	if !curOK || !subOK {
		return append([]string{}, SectionOrder...)
	}
	var changed []string
	for i, name := range SectionOrder {
		if i >= len(cur) || i >= len(sub) || cur[i] != sub[i] {
			changed = append(changed, name)
		}
	}
	return changed
}

func splitToken(tok string) ([]string, bool) {
	parts := strings.SplitN(tok, ":", 2)
	if len(parts) != 2 || parts[0] != TokenVersion {
		return nil, false
	}
	segs := strings.Split(parts[1], ".")
	if len(segs) != len(SectionOrder) {
		return nil, false
	}
	return segs, true
}

func subtleEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := 0; i < len(a); i++ {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}

func scopeSection(facts Facts) map[string]any {
	items := make([]map[string]any, 0, len(facts.Items))
	for _, it := range sortedItems(facts.Items) {
		items = append(items, map[string]any{
			"item_id": it.ItemID, "revision": it.Revision, "required": it.Required,
			"verification_method": it.VerificationMethod, "input_kind": it.InputKind,
			"required_repos":     sortedCopy(it.RequiredRepos),
			"required_materials": sortedCopy(it.RequiredMaterials),
		})
	}
	return map[string]any{
		"task_revision": facts.TaskRevision, "scope_revision": facts.ScopeRevision,
		"items": items,
	}
}

func assignmentsSection(facts Facts) map[string]any {
	rows := make([]map[string]any, 0, len(facts.Assignments))
	list := append([]AssignmentRef{}, facts.Assignments...)
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	for _, a := range list {
		rows = append(rows, map[string]any{
			"id": a.ID, "revision": a.Revision, "required": a.Required,
			"has_binding":  a.HasBinding,
			"review_state": a.ReviewState, "current_delivery_id": strOrEmpty(a.CurrentDeliveryID),
		})
	}
	return map[string]any{"assignments": rows}
}

func candidatesSection(review Review) map[string]any {
	rows := make([]map[string]any, 0, len(review.Candidates))
	for _, c := range review.Candidates {
		sources := make([]map[string]any, 0, len(c.Sources))
		for _, s := range sortedSources(c.Sources) {
			sources = append(sources, map[string]any{
				"delivery_id": s.DeliveryID, "adoption": s.Adoption, "review_ref": s.ReviewRef,
			})
		}
		rows = append(rows, map[string]any{
			"repo_id": c.RepoID, "candidate_id": c.CandidateID, "revision": c.Revision,
			"algorithm": c.Algorithm, "oid": c.OID, "origin": c.Origin,
			"review_due": c.ReviewDue, "sources": sources,
		})
	}
	return map[string]any{"candidate_set_revision": review.CandidateSet, "candidates": rows}
}

func evidenceSection(facts Facts, review Review) map[string]any {
	rows := make([]map[string]any, 0, len(facts.Evidence))
	byID := map[string]EvidenceRef{}
	for _, ev := range facts.Evidence {
		byID[ev.ID] = ev
	}
	for _, id := range sortedKeys(byID) {
		ev := byID[id]
		items := append([]EvidenceItemRef{}, ev.Items...)
		sort.Slice(items, func(i, j int) bool {
			if items[i].ItemID != items[j].ItemID {
				return items[i].ItemID < items[j].ItemID
			}
			return items[i].ItemRevision < items[j].ItemRevision
		})
		repos := append([]EvidenceRepoRef{}, ev.Repos...)
		sort.Slice(repos, func(i, j int) bool { return repos[i].RepoID < repos[j].RepoID })
		rows = append(rows, map[string]any{
			"id": ev.ID, "result": ev.Result, "method": ev.Method, "source_kind": ev.SourceKind,
			"validity": ev.Validity, "items": items, "repos": repos, "materials": ev.Materials,
			"supersedes_id": ev.SupersedesID,
		})
	}
	items := make([]map[string]any, 0, len(review.Items))
	for _, v := range review.Items {
		items = append(items, map[string]any{
			"item_id": v.ItemID, "revision": v.Revision, "satisfied": v.Satisfied,
			"evidence_ids": v.EvidenceIDs,
		})
	}
	return map[string]any{"evidence": rows, "verdicts": items}
}

func conflictsSection(facts Facts) map[string]any {
	rows := make([]map[string]any, 0, len(facts.Conflicts))
	for _, c := range sortedConflicts(facts.Conflicts) {
		reviews := make([]map[string]any, 0, len(c.Reviews))
		for _, r := range c.Reviews {
			reviews = append(reviews, map[string]any{
				"id": r.ID, "decision": r.Decision, "reviewer_id": r.ReviewerID,
				"reviewed_at": r.ReviewedAt, "replacement_id": r.ReplacementID,
			})
		}
		rows = append(rows, map[string]any{
			"id": c.ID, "item_id": c.ItemID, "item_revision": c.ItemRevision,
			"scope_ref": c.ScopeRef, "state": c.State, "members": sortedCopy(c.Members),
			"reviews": reviews,
		})
	}
	return map[string]any{"conflicts": rows}
}

// executionSection is the token section of the execution side. Only unresolved
// blockers and unverified launches are in it: a block that moved from open to
// read has the same unresolved state, so the digest does not move either.
func executionSection(facts Facts) map[string]any {
	blocks := make([]map[string]any, 0, len(facts.TerminalBlocks))
	for _, tb := range sortedTerminalBlocks(facts.TerminalBlocks) {
		blocks = append(blocks, map[string]any{
			"session_id": tb.SessionID, "block_id": tb.BlockID, "run_id": tb.RunID,
			"task_id": tb.TaskID, "kind": tb.Kind, "occurrence": tb.Occurrence,
			"opened_at": tb.OpenedAt, "occurrence_no": tb.OccurrenceNo,
		})
	}
	unknown := make([]map[string]any, 0, len(facts.UnknownExecutions))
	for _, ue := range sortedUnknownExecutions(facts.UnknownExecutions) {
		unknown = append(unknown, map[string]any{
			"run_id": ue.RunID, "assignment_id": ue.AssignmentID,
			"attempt_id": ue.AttemptID, "attempt_outcome": ue.AttemptOutcome,
			"node_id": ue.NodeID, "phase": ue.Phase,
		})
	}
	return map[string]any{"terminal_blocks": blocks, "unknown_executions": unknown}
}

// sortedTerminalBlocks orders unresolved terminal blockers deterministically.
func sortedTerminalBlocks(in []TerminalBlockRef) []TerminalBlockRef {
	out := append([]TerminalBlockRef{}, in...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].SessionID != out[j].SessionID {
			return out[i].SessionID < out[j].SessionID
		}
		return out[i].BlockID < out[j].BlockID
	})
	return out
}

// sortedUnknownExecutions orders unverified launches deterministically.
func sortedUnknownExecutions(in []UnknownExecutionRef) []UnknownExecutionRef {
	out := append([]UnknownExecutionRef{}, in...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].RunID != out[j].RunID {
			return out[i].RunID < out[j].RunID
		}
		return out[i].AttemptID < out[j].AttemptID
	})
	return out
}

// ScopeRefOf is the canonical scope key of one verification: the exact inputs a
// report claims to have verified. Two results for the same item and scope that
// disagree are a conflict.
func ScopeRefOf(repoOIDs map[string]string, materialRevisions map[string]int64) string {
	repos := make([]string, 0, len(repoOIDs))
	for repo := range repoOIDs {
		repos = append(repos, repo+"="+repoOIDs[repo])
	}
	sort.Strings(repos)
	mats := make([]string, 0, len(materialRevisions))
	for id, rev := range materialRevisions {
		mats = append(mats, id+"@"+itoa(rev))
	}
	sort.Strings(mats)
	return "repo[" + strings.Join(repos, ",") + "];material[" + strings.Join(mats, ",") + "]"
}

// DigestOf hashes a canonical JSON form of v. Structures handed to it must
// already be ordered deterministically; map keys are sorted by encoding/json.
func DigestOf(v any) string { return digestOf(v) }

func digestOf(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return "000000000000"
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])[:12]
}

func sortedCandidates(in []CandidateRef) []CandidateRef {
	out := append([]CandidateRef{}, in...)
	for i := range out {
		out[i].Sources = sortedSources(out[i].Sources)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RepoID < out[j].RepoID })
	return out
}

func sortedSources(in []SourceRef) []SourceRef {
	out := append([]SourceRef{}, in...)
	sort.Slice(out, func(i, j int) bool { return out[i].DeliveryID < out[j].DeliveryID })
	return out
}

func sortedItems(in []ScopeItem) []ScopeItem {
	out := append([]ScopeItem{}, in...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].StableKey != out[j].StableKey {
			return out[i].StableKey < out[j].StableKey
		}
		return out[i].ItemID < out[j].ItemID
	})
	for i := range out {
		out[i].RequiredRepos = sortedCopy(out[i].RequiredRepos)
		out[i].RequiredMaterials = sortedCopy(out[i].RequiredMaterials)
	}
	return out
}

func sortedConflicts(in []ConflictRef) []ConflictRef {
	out := append([]ConflictRef{}, in...)
	for i := range out {
		out[i].Members = sortedCopy(out[i].Members)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func sortedCopy(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

func sortedKeys(in map[string]EvidenceRef) []string {
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortBlockers(list []Blocker) {
	sort.Slice(list, func(i, j int) bool {
		if list[i].ItemID != list[j].ItemID {
			return list[i].ItemID < list[j].ItemID
		}
		if list[i].Code != list[j].Code {
			return list[i].Code < list[j].Code
		}
		return list[i].Message < list[j].Message
	})
}

func sortChangedInputs(list []ChangedInput) {
	sort.Slice(list, func(i, j int) bool {
		if list[i].RepoID != list[j].RepoID {
			return list[i].RepoID < list[j].RepoID
		}
		if list[i].MaterialID != list[j].MaterialID {
			return list[i].MaterialID < list[j].MaterialID
		}
		return list[i].ItemID < list[j].ItemID
	})
}

func appendUnique(list []string, v string) []string {
	for _, existing := range list {
		if existing == v {
			return list
		}
	}
	return append(list, v)
}

func strOrEmpty(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
