package httpapi

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/acceptance"
	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/preflight"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// ---------------------------------------------------------------------------
// Shared guards: the task revision a page was built against
// ---------------------------------------------------------------------------

// requireTaskIfMatch enforces the optimistic concurrency rule of §4.1: a state
// changing action on a task names the revision it was read at, a missing header
// is 428 and an old revision is 412. There is no force flag.
func (s *Server) requireTaskIfMatch(task *sqlite.Task, in idemInput) *apiError {
	if in.ifMatch == nil {
		return newError(http.StatusPreconditionRequired, CodePreconditionRequired,
			"该动作必须带 If-Match（任务修订）").with("current_revision", task.Revision)
	}
	if *in.ifMatch != task.Revision {
		return newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
			"任务修订已变化，请重新读取后重试").
			with("current_revision", task.Revision).with("provided_revision", *in.ifMatch)
	}
	return nil
}

// guardAcceptedTask refuses a scope or candidate change once a task is accepted.
// The only way forward is an explicit reopen, which keeps every old snapshot
// (§7.3, §7.4).
func (s *Server) guardAcceptedTask(task *sqlite.Task, action string) *apiError {
	if task.State == "accepted" || task.State == "archived" {
		return newError(http.StatusConflict, CodeRequireReopen,
			"任务已验收，"+action+"前必须显式重开").
			with("state", task.State).with("task_revision", task.Revision)
	}
	return nil
}

// bumpTaskRevision advances the task revision by one and records the revision
// snapshot. Every dependent change (candidate, evidence, conflict, delivery)
// goes through it so an open page is detectable instead of silently stale.
func (s *Server) bumpTaskRevision(ctx context.Context, tx *sql.Tx, taskID, actorID, reason string, now int64) (*sqlite.Task, *apiError) {
	current, err := s.deps.Store.Task(ctx, tx, taskID)
	if err != nil {
		return nil, storeError(err)
	}
	if err := s.deps.Store.TouchTaskRevision(ctx, tx, taskID, current.Revision, now); err != nil {
		if errors.Is(err, sqlite.ErrStaleRevision) {
			return nil, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
				"任务修订已变化，请重新读取后重试")
		}
		return nil, storeError(err)
	}
	updated, err := s.deps.Store.Task(ctx, tx, taskID)
	if err != nil {
		return nil, storeError(err)
	}
	if apiErr := s.appendTaskRevision(ctx, tx, *updated, actorID, reason, now); apiErr != nil {
		return nil, apiErr
	}
	return updated, nil
}

// ---------------------------------------------------------------------------
// Acceptance facts
// ---------------------------------------------------------------------------

// effectiveRequiredRepos is the required repository input set of one item
// revision. A code item of a single repository project defaults to that
// repository (§7.3 "单仓默认关联当前仓库"); a multi repository project keeps the
// requirement exactly as it was saved, so an unset one is reported instead of
// being guessed.
func (s *Server) effectiveRequiredRepos(ctx context.Context, q sqlite.Querier, task sqlite.Task, item sqlite.AcceptanceItemRevision) ([]string, *apiError) {
	repos := nonNilStrings(item.RequiredRepos)
	if item.InputKind != "code" || len(repos) > 0 {
		return repos, nil
	}
	defaults, basis := s.defaultRequiredRepos(ctx, q, task.ID, task.ProjectID)
	if basis == "unavailable" {
		return repos, newError(http.StatusServiceUnavailable, CodeStoreFault,
			"无法读取项目的仓库配置")
	}
	if basis == "single_repo_default" {
		return defaults, nil
	}
	return repos, nil
}

// loadAcceptanceFacts reads the acceptance relevant state of one task. It only
// reads: the rules themselves live in internal/acceptance.
func (s *Server) loadAcceptanceFacts(ctx context.Context, q sqlite.Querier, task sqlite.Task) (acceptance.Facts, *apiError) {
	facts := acceptance.Facts{
		TaskID: task.ID, TaskRevision: task.Revision, ScopeRevision: task.ScopeRevision,
		TaskState: task.State, Materials: map[string]acceptance.MaterialRef{},
	}
	rows, err := s.deps.Store.ListAcceptanceItems(ctx, q, task.ID)
	if err != nil {
		return facts, storeError(err)
	}
	stableKeys := map[string]string{}
	for _, row := range rows {
		stableKeys[row.ID] = row.StableKey
	}
	items, err := s.deps.Store.AcceptanceItems(ctx, q, task.ID)
	if err != nil {
		return facts, storeError(err)
	}
	for _, item := range items {
		requiredRepos, apiErr := s.effectiveRequiredRepos(ctx, q, task, item)
		if apiErr != nil {
			return facts, apiErr
		}
		facts.Items = append(facts.Items, acceptance.ScopeItem{
			ItemID: item.ItemID, StableKey: stableKeys[item.ItemID], Revision: item.Revision,
			Text: item.Text, Required: item.Required, VerificationMethod: item.VerificationMethod,
			InputKind:         item.InputKind,
			RequiredRepos:     requiredRepos,
			RequiredMaterials: nonNilStrings(item.RequiredMaterials),
		})
		for _, materialID := range item.RequiredMaterials {
			if _, done := facts.Materials[materialID]; done {
				continue
			}
			material, err := s.deps.Store.Material(ctx, q, materialID)
			if err != nil {
				if errors.Is(err, sqlite.ErrNotFound) {
					continue
				}
				return facts, storeError(err)
			}
			version, err := s.deps.Store.MaterialVersion(ctx, q, material.ID, material.CurrentRevision)
			if err != nil {
				if errors.Is(err, sqlite.ErrNotFound) {
					continue
				}
				return facts, storeError(err)
			}
			facts.Materials[material.ID] = acceptance.MaterialRef{
				MaterialID: material.ID, Revision: version.Revision, Digest: version.ContentDigest,
			}
		}
	}

	assignments, err := s.deps.Store.ListAssignments(ctx, q, task.ID)
	if err != nil {
		return facts, storeError(err)
	}
	for _, a := range assignments {
		facts.Assignments = append(facts.Assignments, acceptance.AssignmentRef{
			ID: a.ID, Revision: a.Revision, Required: a.Required,
			ReviewState: a.ReviewState, HasBinding: a.BindingID != nil,
			CurrentDeliveryID: a.CurrentDeliveryID,
		})
	}

	set, entries, err := s.deps.Store.CurrentCandidateSet(ctx, q, task.ID)
	switch {
	case errors.Is(err, sqlite.ErrNotFound):
	case err != nil:
		return facts, storeError(err)
	default:
		facts.CandidateSet = set.Revision
		for _, entry := range entries {
			if entry.Candidate == nil {
				continue
			}
			cand := acceptance.CandidateRef{
				RepoID: entry.RepoID, CandidateID: entry.Candidate.ID,
				Revision:  entry.Candidate.Revision,
				Algorithm: entry.Candidate.CommitAlgorithm, OID: entry.Candidate.CommitOID,
				Origin:     entry.Candidate.Origin,
				ReviewDue:  entry.Candidate.ReviewDue,
				ReviewNote: entry.Candidate.ReviewNote,
				Sources:    []acceptance.SourceRef{},
			}
			for _, src := range entry.Sources {
				cand.Sources = append(cand.Sources, acceptance.SourceRef{
					DeliveryID: src.DeliveryID, Adoption: src.Adoption,
					Reason: src.Reason, ReviewRef: src.ReviewRef,
				})
			}
			facts.Candidates = append(facts.Candidates, cand)
		}
	}

	evidence, err := s.deps.Store.ListEvidenceByTask(ctx, q, task.ID)
	if err != nil {
		return facts, storeError(err)
	}
	for _, ev := range evidence {
		ref := acceptance.EvidenceRef{
			ID: ev.ID, Result: ev.Result, Method: ev.VerificationMethod, SourceKind: ev.SourceKind,
			Validity: ev.Validity, ConfirmedBy: ev.ConfirmedBy, ConfirmedAt: ev.ConfirmedAt,
			Items: []acceptance.EvidenceItemRef{}, Repos: []acceptance.EvidenceRepoRef{},
			Materials: []acceptance.EvidenceMaterialRef{},
		}
		if ev.SupersedesID != nil {
			ref.SupersedesID = *ev.SupersedesID
		}
		itemInputs, err := s.deps.Store.EvidenceItemInputs(ctx, q, ev.ID)
		if err != nil {
			return facts, storeError(err)
		}
		for _, in := range itemInputs {
			ref.Items = append(ref.Items, acceptance.EvidenceItemRef{
				ItemID: in.ItemID, ItemRevision: in.ItemRevision,
			})
		}
		repoInputs, err := s.deps.Store.EvidenceRepoInputs(ctx, q, ev.ID)
		if err != nil {
			return facts, storeError(err)
		}
		for _, in := range repoInputs {
			proofOK := false
			if in.AvailabilityCheckID != nil {
				check, err := s.deps.Store.AcceptanceCheckByID(ctx, q, *in.AvailabilityCheckID)
				if err != nil && !errors.Is(err, sqlite.ErrNotFound) {
					return facts, storeError(err)
				}
				if check != nil {
					proofOK = check.Source == sqlite.SourceNodeObserved &&
						check.Result == sqlite.AvailabilityAvailable &&
						check.CommitOID == in.CommitOID
				}
			}
			ref.Repos = append(ref.Repos, acceptance.EvidenceRepoRef{
				RepoID: in.RepoID, Algorithm: in.CommitAlgorithm, OID: in.CommitOID,
				Pinned: in.Pinned, ProofOK: proofOK, Note: in.Note,
			})
		}
		materialInputs, err := s.deps.Store.EvidenceMaterialInputs(ctx, q, ev.ID)
		if err != nil {
			return facts, storeError(err)
		}
		for _, in := range materialInputs {
			ref.Materials = append(ref.Materials, acceptance.EvidenceMaterialRef{
				MaterialID: in.MaterialID, Revision: in.MaterialRevision, Digest: in.ContentDigest,
			})
		}
		facts.Evidence = append(facts.Evidence, ref)
	}

	conflicts, err := s.deps.Store.ListEvidenceConflictsByTask(ctx, q, task.ID)
	if err != nil {
		return facts, storeError(err)
	}
	for _, c := range conflicts {
		members, err := s.deps.Store.EvidenceConflictMembers(ctx, q, c.ID)
		if err != nil {
			return facts, storeError(err)
		}
		reviews, err := s.deps.Store.EvidenceConflictReviews(ctx, q, c.ID)
		if err != nil {
			return facts, storeError(err)
		}
		ref := acceptance.ConflictRef{
			ID: c.ID, ItemID: c.ItemID, ItemRevision: c.ItemRevision, ScopeRef: c.ScopeRef,
			State: c.State, Members: members, Reviews: []acceptance.ConflictReviewRef{},
		}
		for _, r := range reviews {
			review := acceptance.ConflictReviewRef{
				ID: r.ID, Decision: r.Decision, Reason: r.Reason, ReviewerID: r.ReviewerID,
				ReviewedAt: r.ReviewedAt,
			}
			if r.ReplacementID != nil {
				review.ReplacementID = *r.ReplacementID
			}
			ref.Reviews = append(ref.Reviews, review)
		}
		facts.Conflicts = append(facts.Conflicts, ref)
	}

	executionFacts, apiErr := s.loadExecutionFacts(ctx, q, task.ID)
	if apiErr != nil {
		return facts, apiErr
	}
	facts.TerminalBlocks = executionFacts.TerminalBlocks
	facts.UnknownExecutions = executionFacts.UnknownExecutions
	return facts, nil
}

// loadExecutionFacts reads the execution side of one task: the unresolved
// blocking conditions of the terminals bound to its executions and the launches
// whose outcome was never verified.
//
// Only this task's own bindings are read, so an unrelated task's terminal or an
// unrelated task's unverified launch never appears in this task's facts. A
// blocker that was merely read is still counted: reading did not lift it.
func (s *Server) loadExecutionFacts(ctx context.Context, q sqlite.Querier, taskID string) (acceptance.Facts, *apiError) {
	var facts acceptance.Facts
	bindings, err := s.deps.Store.ListTerminalBindingsByTask(ctx, q, taskID)
	if err != nil {
		return facts, storeError(err)
	}
	for _, binding := range bindings {
		blocks, err := s.deps.Store.ListTerminalBlocks(ctx, q, binding.SessionID, false)
		if err != nil {
			return facts, storeError(err)
		}
		for _, blk := range blocks {
			if !blk.Pending() {
				// A resolved episode is history; only a recurrence would count,
				// and that is a new row of its own.
				continue
			}
			facts.TerminalBlocks = append(facts.TerminalBlocks, acceptance.TerminalBlockRef{
				SessionID: blk.SessionID, BlockID: blk.ID, RunID: binding.RunID,
				TaskID: binding.TaskID, Kind: blk.Kind, State: blk.State,
				Occurrence: blk.Occurrence, OpenedAt: blk.OpenedAt,
				OccurrenceNo: blk.OccurrenceNo,
			})
		}
	}

	runs, err := s.deps.Store.ListRunsByTask(ctx, q, taskID)
	if err != nil {
		return facts, storeError(err)
	}
	for _, run := range runs {
		attempt, err := s.deps.Store.LaunchAttemptForRun(ctx, q, run.ID)
		if err != nil {
			if errors.Is(err, sqlite.ErrNotFound) {
				continue
			}
			return facts, storeError(err)
		}
		if attempt.Outcome != sqlite.AttemptUnknown {
			continue
		}
		// An unknown send stays unknown until a reconciliation concludes it. A
		// conclusion that the program never started, or that it ended, closes
		// it; an unknown or associated conclusion does not.
		proof, err := s.deps.Store.LatestReconciliation(ctx, q, run.ID)
		if err != nil && !errors.Is(err, sqlite.ErrNotFound) {
			return facts, storeError(err)
		}
		if proof != nil && proof.Conclusion != nil &&
			(*proof.Conclusion == sqlite.ReconcileConclusionNotStarted ||
				*proof.Conclusion == sqlite.ReconcileConclusionEnded) {
			continue
		}
		nodeID := ""
		if run.NodeID != nil {
			nodeID = *run.NodeID
		}
		facts.UnknownExecutions = append(facts.UnknownExecutions, acceptance.UnknownExecutionRef{
			RunID: run.ID, AssignmentID: run.AssignmentID, AttemptID: attempt.ID,
			AttemptOutcome: attempt.Outcome, NodeID: nodeID, Phase: run.Phase,
		})
	}
	return facts, nil
}

// ---------------------------------------------------------------------------
// Evidence invalidation
// ---------------------------------------------------------------------------

// recomputeEvidenceValidity re-evaluates every evidence record of a task whose
// dependencies moved and marks it stale. A stale record never comes back: a
// replacement is a new record (§7.3). It returns the evidence ids it invalidated.
func (s *Server) recomputeEvidenceValidity(ctx context.Context, tx *sql.Tx, task sqlite.Task, cause string, now int64) ([]string, *apiError) {
	evidence, err := s.deps.Store.ListEvidenceByTask(ctx, tx, task.ID)
	if err != nil {
		return nil, storeError(err)
	}
	if len(evidence) == 0 {
		return nil, nil
	}
	candidates := map[string]string{}
	if _, entries, err := s.deps.Store.CurrentCandidateSet(ctx, tx, task.ID); err == nil {
		for _, entry := range entries {
			if entry.Candidate != nil {
				candidates[entry.RepoID] = entry.Candidate.CommitOID
			}
		}
	} else if !errors.Is(err, sqlite.ErrNotFound) {
		return nil, storeError(err)
	}
	itemRevisions := map[string]int64{}
	items, err := s.deps.Store.AcceptanceItems(ctx, tx, task.ID)
	if err != nil {
		return nil, storeError(err)
	}
	for _, item := range items {
		itemRevisions[item.ItemID] = item.Revision
	}

	var invalidated []string
	for _, ev := range evidence {
		if ev.Validity == sqlite.ValidityStale {
			continue
		}
		reasons := map[string]bool{}
		repoInputs, err := s.deps.Store.EvidenceRepoInputs(ctx, tx, ev.ID)
		if err != nil {
			return nil, storeError(err)
		}
		for _, in := range repoInputs {
			oid, ok := candidates[in.RepoID]
			if !ok {
				reasons["candidate_removed"] = true
				continue
			}
			if oid != in.CommitOID {
				reasons["candidate_changed"] = true
			}
		}
		itemInputs, err := s.deps.Store.EvidenceItemInputs(ctx, tx, ev.ID)
		if err != nil {
			return nil, storeError(err)
		}
		for _, in := range itemInputs {
			if current, ok := itemRevisions[in.ItemID]; ok && current != in.ItemRevision {
				reasons["item_revised"] = true
			}
		}
		materialInputs, err := s.deps.Store.EvidenceMaterialInputs(ctx, tx, ev.ID)
		if err != nil {
			return nil, storeError(err)
		}
		for _, in := range materialInputs {
			material, err := s.deps.Store.Material(ctx, tx, in.MaterialID)
			if err != nil {
				if errors.Is(err, sqlite.ErrNotFound) {
					reasons["material_removed"] = true
					continue
				}
				return nil, storeError(err)
			}
			if material.CurrentRevision != in.MaterialRevision {
				reasons["material_changed"] = true
			}
		}
		if len(reasons) == 0 {
			continue
		}
		if err := s.deps.Store.SetEvidenceValidity(ctx, tx, ev.ID, sqlite.ValidityStale); err != nil {
			return nil, storeError(err)
		}
		if err := s.deps.Store.InsertEvidenceValidityChange(ctx, tx, sqlite.EvidenceValidityChange{
			ID: uuid.NewString(), EvidenceID: ev.ID, FromState: ev.Validity,
			ToState: sqlite.ValidityStale, Cause: cause + ":" + strings.Join(sortedKeysOf(reasons), ","),
			TaskRevision: task.Revision, CreatedAt: now,
		}); err != nil {
			return nil, storeError(err)
		}
		invalidated = append(invalidated, ev.ID)
	}
	sort.Strings(invalidated)
	return invalidated, nil
}

func sortedKeysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------------------
// Acceptance input suggestions (§7.3)
// ---------------------------------------------------------------------------

// defaultRequiredRepos recommends the required repository inputs of a code
// acceptance item of this task: the only repository of the project, or the
// repositories the task's assignments are bound to. The recommendation never
// overwrites a saved requirement.
func (s *Server) defaultRequiredRepos(ctx context.Context, q sqlite.Querier, taskID, projectID string) ([]string, string) {
	repos, err := s.deps.Store.ListRepositories(ctx, q, projectID)
	if err != nil {
		return nil, "unavailable"
	}
	if len(repos) == 1 {
		return []string{repos[0].ID}, "single_repo_default"
	}
	assignments, err := s.deps.Store.ListAssignments(ctx, q, taskID)
	if err != nil {
		return nil, "unavailable"
	}
	seen := map[string]bool{}
	for _, a := range assignments {
		if a.BindingID == nil {
			continue
		}
		binding, err := s.deps.Store.Binding(ctx, q, *a.BindingID)
		if err != nil {
			continue
		}
		seen[binding.RepoID] = true
	}
	out := make([]string, 0, len(seen))
	for repoID := range seen {
		out = append(out, repoID)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil, "none"
	}
	return out, "assignment_bindings"
}

type suggestionView struct {
	ItemID             string   `json:"item_id"`
	StableKey          string   `json:"stable_key"`
	Revision           int64    `json:"revision"`
	VerificationMethod string   `json:"verification_method"`
	InputKind          string   `json:"input_kind"`
	RequiredRepos      []string `json:"required_repos"`
	RequiredMaterials  []string `json:"required_materials"`
	RecommendedRepos   []string `json:"recommended_repos"`
	Basis              string   `json:"basis"`
}

// handleAcceptanceInputSuggestions returns the per item recommendation and its
// basis. It never changes what is already saved (§4.2).
func (s *Server) handleAcceptanceInputSuggestions(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	q := s.deps.Store.Read()
	taskID := r.PathValue("id")
	task, err := s.deps.Store.Task(ctx, q, taskID)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	repos, basis := s.defaultRequiredRepos(ctx, q, task.ID, task.ProjectID)
	rows, err := s.deps.Store.ListAcceptanceItems(ctx, q, task.ID)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	keys := map[string]string{}
	for _, row := range rows {
		keys[row.ID] = row.StableKey
	}
	items, err := s.deps.Store.AcceptanceItems(ctx, q, task.ID)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	out := make([]suggestionView, 0, len(items))
	for _, item := range items {
		view := suggestionView{
			ItemID: item.ItemID, StableKey: keys[item.ItemID], Revision: item.Revision,
			VerificationMethod: item.VerificationMethod, InputKind: item.InputKind,
			RequiredRepos:     nonNilStrings(item.RequiredRepos),
			RequiredMaterials: nonNilStrings(item.RequiredMaterials),
			RecommendedRepos:  []string{}, Basis: basis,
		}
		if item.InputKind == "code" {
			view.RecommendedRepos = nonNilStrings(repos)
		} else {
			view.Basis = "material_input"
		}
		out = append(out, view)
	}
	revision := task.Revision
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data: map[string]any{
			"suggestions":   out,
			"task_revision": task.Revision,
			"basis":         basis,
		},
		revision: &revision,
	}, false)
}

// ---------------------------------------------------------------------------
// Candidate sets (§7.2)
// ---------------------------------------------------------------------------

type candidateSourceRequest struct {
	DeliveryID string `json:"delivery_id"`
	Adoption   string `json:"adoption"`
	Reason     string `json:"reason"`
	ReviewRef  string `json:"review_ref"`
}

type candidateEntryRequest struct {
	RepoID                string                   `json:"repo_id"`
	CommitAlgorithm       string                   `json:"commit_algorithm"`
	CommitOID             string                   `json:"commit_oid"`
	Origin                string                   `json:"origin"`
	LocationRef           string                   `json:"location_ref"`
	IntegrationDeliveryID string                   `json:"integration_delivery_id"`
	Sources               []candidateSourceRequest `json:"sources"`
}

type candidateSetRequest struct {
	Reason  string                  `json:"reason"`
	Entries []candidateEntryRequest `json:"entries"`
}

// handleCreateCandidateSet records one revision of the task's final candidate
// list: one complete commit id per participating logical repository, with the
// source deliveries and how much of each was adopted. It never commits, pushes
// or merges anything itself, and a candidate whose source delivery changed
// waits for a human instead of switching version silently.
func (s *Server) handleCreateCandidateSet(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	taskID := r.PathValue("id")
	var req candidateSetRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	if len(req.Entries) == 0 {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"候选清单至少要有一个仓库的候选版本").with("field", "entries"))
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "candidate_set.create", target: taskID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		task, err := s.deps.Store.Task(ctx, tx, taskID)
		if err != nil {
			return result{}, err
		}
		if apiErr := s.requireTaskIfMatch(task, in); apiErr != nil {
			return result{}, apiErr
		}
		if apiErr := s.guardAcceptedTask(task, "更换候选版本"); apiErr != nil {
			return result{}, apiErr
		}
		now := s.nowMS()
		newRevision := task.Revision + 1
		setRevision, err := s.deps.Store.NextCandidateSetRevision(ctx, tx, task.ID)
		if err != nil {
			return result{}, err
		}
		set := sqlite.CandidateSet{
			ID: uuid.NewString(), TaskID: task.ID, Revision: setRevision, ActorID: sc.actorID,
			TaskRevision: newRevision, Reason: strings.TrimSpace(req.Reason), CreatedAt: now,
		}
		if err := s.deps.Store.InsertCandidateSet(ctx, tx, set); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusConflict, CodeConflict,
					"候选清单修订已变化，请重新读取后重试")
			}
			return result{}, err
		}

		seenRepos := map[string]bool{}
		entries := make([]candidateEntryView, 0, len(req.Entries))
		for _, entry := range req.Entries {
			repoID := strings.TrimSpace(entry.RepoID)
			if repoID == "" {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"候选条目需要 repo_id").with("field", "entries.repo_id")
			}
			if seenRepos[repoID] {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"同一仓库只能有一个候选条目").with("repo_id", repoID)
			}
			seenRepos[repoID] = true
			repo, err := s.repositoryInProject(ctx, tx, task.ProjectID, repoID)
			if err != nil {
				return result{}, err
			}
			oid, oidErr := preflight.ParseOID(entry.CommitAlgorithm, entry.CommitOID)
			if oidErr != nil {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"commit_oid 必须是完整的提交对象 ID").
					with("field", "entries.commit_oid").with("repo_id", repoID)
			}
			origin := strings.ToLower(strings.TrimSpace(entry.Origin))
			switch origin {
			case sqlite.OriginDirectDelivery, sqlite.OriginManualIntegration, sqlite.OriginBotIntegration:
			default:
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"origin 必须是 direct_delivery、manual_integration 或 bot_integration").
					with("field", "entries.origin").with("repo_id", repoID)
			}
			var integrationDeliveryID *string
			if id := strings.TrimSpace(entry.IntegrationDeliveryID); id != "" {
				delivery, err := s.deps.Store.Delivery(ctx, tx, id)
				if err != nil {
					return result{}, err
				}
				if delivery.TaskID != task.ID || delivery.RepoID != repo.ID {
					return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"集成交付必须属于同一任务和同一仓库").
						with("delivery_id", id).with("repo_id", repoID)
				}
				integrationDeliveryID = &delivery.ID
			}
			if origin == sqlite.OriginBotIntegration && integrationDeliveryID == nil {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"Bot 集成的候选必须关联集成分工的交付").
					with("field", "entries.integration_delivery_id").with("repo_id", repoID)
			}
			if origin == sqlite.OriginManualIntegration && integrationDeliveryID != nil {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"人工集成直接登记仓库候选，不关联 Bot 交付").
					with("field", "entries.integration_delivery_id").with("repo_id", repoID)
			}

			if origin != sqlite.OriginManualIntegration && len(entry.Sources) == 0 {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"候选必须保留来源交付：直接交付与 Bot 集成的候选都要指明来自哪份交付").
					with("field", "entries.sources").with("repo_id", repoID)
			}
			sources := make([]sqlite.CandidateSource, 0, len(entry.Sources))
			seenSources := map[string]bool{}
			for _, src := range entry.Sources {
				deliveryID := strings.TrimSpace(src.DeliveryID)
				if deliveryID == "" {
					return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"来源交付需要 delivery_id").with("repo_id", repoID)
				}
				if seenSources[deliveryID] {
					return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"同一来源交付只能登记一次").with("delivery_id", deliveryID)
				}
				seenSources[deliveryID] = true
				delivery, err := s.deps.Store.Delivery(ctx, tx, deliveryID)
				if err != nil {
					return result{}, err
				}
				if delivery.TaskID != task.ID || delivery.RepoID != repo.ID {
					return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"来源交付必须属于同一任务和同一仓库").
						with("delivery_id", deliveryID).with("repo_id", repoID)
				}
				adoption := strings.ToLower(strings.TrimSpace(src.Adoption))
				if adoption == "" {
					adoption = sqlite.AdoptionFull
				}
				if adoption != sqlite.AdoptionFull && adoption != sqlite.AdoptionPartial {
					return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"adoption 必须是 full 或 partial").
						with("field", "entries.sources.adoption").with("delivery_id", deliveryID)
				}
				reason := strings.TrimSpace(src.Reason)
				reviewRef := strings.TrimSpace(src.ReviewRef)
				if adoption == sqlite.AdoptionPartial && (reason == "" || reviewRef == "") {
					return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"部分采纳必须写明原因与复核依据").
						with("delivery_id", deliveryID).with("repo_id", repoID)
				}
				sources = append(sources, sqlite.CandidateSource{
					ID: uuid.NewString(), TaskID: task.ID, RepoID: repo.ID,
					DeliveryID: delivery.ID, Adoption: adoption, Reason: reason,
					ReviewRef: reviewRef, CreatedAt: now,
				})
			}

			if origin == sqlite.OriginBotIntegration && integrationDeliveryID != nil {
				named := false
				for _, src := range sources {
					if src.DeliveryID == *integrationDeliveryID {
						named = true
					}
				}
				if !named {
					return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"Bot 集成的候选必须把集成交付列在来源交付里").
						with("field", "entries.sources").with("delivery_id", *integrationDeliveryID)
				}
			}
			candidate, reused, apiErr := s.reusableOrNewCandidate(ctx, tx, task, repo.ID, sqlite.RepoCandidate{
				ID: uuid.NewString(), TaskID: task.ID, ProjectID: task.ProjectID, RepoID: repo.ID,
				CommitAlgorithm: oid.Algorithm, CommitOID: oid.Value, Origin: origin,
				ActorID: sc.actorID, LocationRef: strings.TrimSpace(entry.LocationRef),
				IntegrationDeliveryID: integrationDeliveryID, CreatedAt: now,
			}, sources)
			if apiErr != nil {
				return result{}, apiErr
			}
			if !reused {
				for i := range sources {
					sources[i].CandidateID = candidate.ID
					if err := s.deps.Store.InsertCandidateSource(ctx, tx, sources[i]); err != nil {
						if errors.Is(err, sqlite.ErrConflict) {
							return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
								"候选来源无法登记："+err.Error())
						}
						return result{}, err
					}
				}
			}
			if err := s.deps.Store.InsertCandidateEntry(ctx, tx, sqlite.CandidateEntry{
				SetID: set.ID, TaskID: task.ID, RepoID: repo.ID, CandidateID: candidate.ID,
			}); err != nil {
				if errors.Is(err, sqlite.ErrConflict) {
					return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"候选条目无法登记："+err.Error())
				}
				return result{}, err
			}
			entries = append(entries, candidateEntryView{
				RepoID: repo.ID, CandidateID: candidate.ID, Revision: candidate.Revision,
				CommitAlgorithm: candidate.CommitAlgorithm, CommitOID: candidate.CommitOID,
				Origin: candidate.Origin, LocationRef: candidate.LocationRef,
				Reused: reused, Sources: sourceViews(sources),
			})
		}

		// Coverage: every repository a required code item asks for must be in the
		// list, otherwise the list is not a final candidate list yet (§7.2).
		missing, apiErr := s.missingCandidateRepos(ctx, tx, task, seenRepos)
		if apiErr != nil {
			return result{}, apiErr
		}
		if len(missing) > 0 {
			return result{}, newError(http.StatusUnprocessableEntity, CodeMissingCandidate,
				"候选清单缺少必需验收项要求的仓库").with("missing_repos", missing)
		}

		if err := s.deps.Store.SetTaskCurrentCandidateSet(ctx, tx, task.ID, set.ID, task.Revision, now); err != nil {
			if errors.Is(err, sqlite.ErrStaleRevision) {
				return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
					"任务修订已变化，请重新读取后重试")
			}
			return result{}, err
		}
		updated, err := s.deps.Store.Task(ctx, tx, task.ID)
		if err != nil {
			return result{}, err
		}
		if apiErr := s.appendTaskRevision(ctx, tx, *updated, sc.actorID,
			firstNonEmpty(set.Reason, "更新候选清单"), now); apiErr != nil {
			return result{}, apiErr
		}
		invalidated, apiErr := s.recomputeEvidenceValidity(ctx, tx, *updated, "candidate_set", now)
		if apiErr != nil {
			return result{}, apiErr
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: task.ID,
			Action: audit.ActionCandidateSetCreate, Result: audit.ResultOK,
			Summary: "候选清单 revision=" + itoa(set.Revision) + " 仓库数=" + strconv.Itoa(len(entries)),
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "candidate_set.created", task.ID,
			map[string]any{
				"task_id": task.ID, "candidate_set_revision": set.Revision,
				"task_revision": updated.Revision, "invalidated_evidence_ids": nonNilStrings(invalidated),
			}, now); err != nil {
			return result{}, err
		}
		revision := updated.Revision
		return result{
			status: http.StatusCreated,
			data: map[string]any{"candidate_set": map[string]any{
				"id": set.ID, "task_id": task.ID, "revision": set.Revision,
				"task_revision": updated.Revision, "reason": set.Reason, "created_at": now,
				"entries": entries, "invalidated_evidence_ids": nonNilStrings(invalidated),
			}},
			revision: &revision,
		}, nil
	})
}

// reusableOrNewCandidate reuses the newest candidate of a repository when it
// already pins exactly the same version from exactly the same sources, and
// stores a new revision otherwise.
func (s *Server) reusableOrNewCandidate(ctx context.Context, tx *sql.Tx, task *sqlite.Task, repoID string, fresh sqlite.RepoCandidate, sources []sqlite.CandidateSource) (*sqlite.RepoCandidate, bool, *apiError) {
	latest, err := s.deps.Store.LatestCandidateForRepo(ctx, tx, task.ID, repoID)
	if err != nil && !errors.Is(err, sqlite.ErrNotFound) {
		return nil, false, storeError(err)
	}
	if latest != nil {
		existingSources, err := s.deps.Store.CandidateSources(ctx, tx, latest.ID)
		if err != nil {
			return nil, false, storeError(err)
		}
		if sameCandidate(*latest, fresh, existingSources, sources) {
			return latest, true, nil
		}
	}
	next, err := s.deps.Store.NextCandidateRevision(ctx, tx, task.ID, repoID)
	if err != nil {
		return nil, false, storeError(err)
	}
	fresh.Revision = next
	if err := s.deps.Store.InsertRepoCandidate(ctx, tx, fresh); err != nil {
		if errors.Is(err, sqlite.ErrConflict) {
			return nil, false, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"候选版本无法登记："+err.Error())
		}
		return nil, false, storeError(err)
	}
	return &fresh, false, nil
}

func sameCandidate(a, b sqlite.RepoCandidate, aSources, bSources []sqlite.CandidateSource) bool {
	if a.CommitAlgorithm != b.CommitAlgorithm || a.CommitOID != b.CommitOID || a.Origin != b.Origin {
		return false
	}
	if !sameStringPtr(a.IntegrationDeliveryID, b.IntegrationDeliveryID) {
		return false
	}
	if a.LocationRef != b.LocationRef {
		return false
	}
	if len(aSources) != len(bSources) {
		return false
	}
	byDelivery := map[string]string{}
	for _, src := range aSources {
		byDelivery[src.DeliveryID] = src.Adoption + "|" + src.Reason + "|" + src.ReviewRef
	}
	for _, src := range bSources {
		if got, ok := byDelivery[src.DeliveryID]; !ok || got != src.Adoption+"|"+src.Reason+"|"+src.ReviewRef {
			return false
		}
	}
	return true
}

func sameStringPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// missingCandidateRepos lists the repositories a required code acceptance item
// requires that the given candidate list does not cover.
func (s *Server) missingCandidateRepos(ctx context.Context, tx *sql.Tx, task *sqlite.Task, covered map[string]bool) ([]string, *apiError) {
	items, err := s.deps.Store.AcceptanceItems(ctx, tx, task.ID)
	if err != nil {
		return nil, storeError(err)
	}
	missing := map[string]bool{}
	for _, item := range items {
		if !item.Required || item.InputKind != "code" {
			continue
		}
		requiredRepos, apiErr := s.effectiveRequiredRepos(ctx, tx, *task, item)
		if apiErr != nil {
			return nil, apiErr
		}
		for _, repoID := range requiredRepos {
			if !covered[repoID] {
				missing[repoID] = true
			}
		}
	}
	out := make([]string, 0, len(missing))
	for repoID := range missing {
		out = append(out, repoID)
	}
	sort.Strings(out)
	return out, nil
}

type sourceView struct {
	DeliveryID string `json:"delivery_id"`
	Adoption   string `json:"adoption"`
	Reason     string `json:"reason,omitempty"`
	ReviewRef  string `json:"review_ref,omitempty"`
}

type candidateEntryView struct {
	RepoID          string       `json:"repo_id"`
	CandidateID     string       `json:"candidate_id"`
	Revision        int64        `json:"revision"`
	CommitAlgorithm string       `json:"commit_algorithm"`
	CommitOID       string       `json:"commit_oid"`
	Origin          string       `json:"origin"`
	LocationRef     string       `json:"location_ref,omitempty"`
	Reused          bool         `json:"reused"`
	Sources         []sourceView `json:"sources"`
}

func sourceViews(in []sqlite.CandidateSource) []sourceView {
	out := make([]sourceView, 0, len(in))
	for _, src := range in {
		out = append(out, sourceView{
			DeliveryID: src.DeliveryID, Adoption: src.Adoption, Reason: src.Reason,
			ReviewRef: src.ReviewRef,
		})
	}
	return out
}

// handleCandidateAvailabilityCheck records whether a candidate's commit really
// exists on a node. As for a delivery, a client claim is stored as a client
// report and never proves availability (§7.2).
func (s *Server) handleCandidateAvailabilityCheck(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	candidateID := r.PathValue("id")
	var req availabilityCheckRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	method, source, checkResult, apiErr := validateAvailabilityRequest(req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "candidate.availability_check", target: candidateID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		candidate, err := s.deps.Store.RepoCandidate(ctx, tx, candidateID)
		if err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.Node(ctx, tx, req.TargetNodeID); err != nil {
			return result{}, err
		}
		// The checked object is the candidate's version: a check about another
		// commit says nothing about this candidate.
		if _, oidErr := preflight.ParseOID(req.CommitAlgorithm, req.CommitOID); oidErr != nil {
			return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"commit_oid 必须是完整的提交对象 ID").with("field", "commit_oid")
		}
		if strings.ToLower(strings.TrimSpace(req.CommitOID)) != candidate.CommitOID {
			return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"可用性检查必须针对该候选的提交版本").
				with("field", "commit_oid").with("candidate_commit_oid", candidate.CommitOID)
		}
		now := s.nowMS()
		check := sqlite.AvailabilityCheck{
			ID: uuid.NewString(), CandidateID: &candidate.ID, TargetNodeID: req.TargetNodeID,
			CommitAlgorithm: candidate.CommitAlgorithm, CommitOID: candidate.CommitOID,
			LocationRevision: strings.TrimSpace(req.LocationRevision), Method: method,
			Result: checkResult, Source: source, ProofRef: strings.TrimSpace(req.ProofRef),
			RecordedBy: sc.actorID, CheckedAt: now,
		}
		if err := s.deps.Store.InsertAvailabilityCheck(ctx, tx, check); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"可用性检查无法记录："+err.Error())
			}
			return result{}, err
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: candidate.ID,
			Action: audit.ActionAvailabilityCheck, Result: audit.ResultOK,
			Summary: "候选可用性检查 " + checkResult + " (" + source + "/" + method + ")",
		}, now); err != nil {
			return result{}, err
		}
		return result{
			status: http.StatusCreated,
			data: map[string]any{"availability_check": map[string]any{
				"id": check.ID, "candidate_id": candidate.ID, "target_node_id": req.TargetNodeID,
				"commit_algorithm": candidate.CommitAlgorithm, "commit_oid": candidate.CommitOID,
				"method": method, "result": checkResult, "source": source, "checked_at": now,
				"proves_availability": source == sqlite.SourceNodeObserved && checkResult == sqlite.AvailabilityAvailable,
			}},
		}, nil
	})
}

// validateAvailabilityRequest shares the method/source/result rules between the
// delivery and the candidate availability endpoints.
func validateAvailabilityRequest(req availabilityCheckRequest) (method, source, result string, apiErr *apiError) {
	method = strings.ToLower(strings.TrimSpace(req.Method))
	source = strings.ToLower(strings.TrimSpace(req.Source))
	if source == "" {
		if method == sqlite.MethodClientClaim {
			source = sqlite.SourceClientReport
		} else {
			source = sqlite.SourceNodeObserved
		}
	}
	if method == sqlite.MethodClientClaim && source != sqlite.SourceClientReport {
		return "", "", "", newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"client_claim 只能作为 client_report 记录").with("field", "source")
	}
	if method != sqlite.MethodClientClaim && source != sqlite.SourceNodeObserved {
		return "", "", "", newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"只有节点观测可以作为可用性证据").with("field", "source")
	}
	result = strings.ToLower(strings.TrimSpace(req.Result))
	switch result {
	case "available", "blocked", "unknown":
	default:
		return "", "", "", newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"result 必须是 available、blocked 或 unknown").with("field", "result")
	}
	return method, source, result, nil
}

// ---------------------------------------------------------------------------
// Evidence (§7.3)
// ---------------------------------------------------------------------------

type evidenceItemInputRequest struct {
	ItemID       string `json:"item_id"`
	ItemRevision int64  `json:"item_revision"`
}

type evidenceRepoInputRequest struct {
	RepoID              string `json:"repo_id"`
	CandidateID         string `json:"candidate_id"`
	DeliveryID          string `json:"delivery_id"`
	CommitAlgorithm     string `json:"commit_algorithm"`
	CommitOID           string `json:"commit_oid"`
	TargetNodeID        string `json:"target_node_id"`
	AvailabilityCheckID string `json:"availability_check_id"`
	Pinned              *bool  `json:"pinned"`
	Note                string `json:"note"`
}

type evidenceMaterialInputRequest struct {
	MaterialID       string `json:"material_id"`
	MaterialRevision int64  `json:"material_revision"`
}

type createEvidenceRequest struct {
	SourceKind         string                         `json:"source_kind"`
	VerificationMethod string                         `json:"verification_method"`
	Result             string                         `json:"result"`
	CheckedObjectRef   string                         `json:"checked_object_ref"`
	Items              []evidenceItemInputRequest     `json:"items"`
	Repos              []evidenceRepoInputRequest     `json:"repos"`
	Materials          []evidenceMaterialInputRequest `json:"materials"`
	Commands           []string                       `json:"commands"`
	Environment        map[string]any                 `json:"environment"`
	Report             string                         `json:"report"`
	Notes              string                         `json:"notes"`
	SupersedesID       string                         `json:"supersedes_id"`
}

// handleCreateEvidence records one reviewable record: what was verified, with
// which fixed inputs, by which verification method and who confirmed it. A pure
// human record needs no invented run or session; an automated requirement can
// never be satisfied by a manual record.
func (s *Server) handleCreateEvidence(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	taskID := r.PathValue("id")
	var req createEvidenceRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	sourceKind := strings.ToLower(strings.TrimSpace(req.SourceKind))
	method := strings.ToLower(strings.TrimSpace(req.VerificationMethod))
	evidenceResult := strings.ToLower(strings.TrimSpace(req.Result))
	if apiErr := validateEvidenceShape(sourceKind, method, evidenceResult, len(req.Items)); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "evidence.create", target: taskID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		task, err := s.deps.Store.Task(ctx, tx, taskID)
		if err != nil {
			return result{}, err
		}
		if task.State == "archived" {
			return result{}, newError(http.StatusConflict, CodeRequireReopen,
				"任务已归档，不能再追加证据").with("state", task.State)
		}
		now := s.nowMS()

		// Items: an evidence record answers the exact item revision it was
		// written against. An old revision is refused instead of being silently
		// reinterpreted against the new one (§7.3).
		currentItems := map[string]sqlite.AcceptanceItemRevision{}
		items, err := s.deps.Store.AcceptanceItems(ctx, tx, task.ID)
		if err != nil {
			return result{}, err
		}
		for _, item := range items {
			currentItems[item.ItemID] = item
		}
		itemInputs := make([]sqlite.EvidenceItemInput, 0, len(req.Items))
		seenItems := map[string]bool{}
		for _, in := range req.Items {
			itemID := strings.TrimSpace(in.ItemID)
			if itemID == "" {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"证据需要指明验收项").with("field", "items.item_id")
			}
			if seenItems[itemID] {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"同一验收项只能登记一次").with("item_id", itemID)
			}
			seenItems[itemID] = true
			current, ok := currentItems[itemID]
			if !ok {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"验收项不属于该任务").with("item_id", itemID)
			}
			if in.ItemRevision != 0 && in.ItemRevision != current.Revision {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"证据必须引用当前验收项修订").
					with("item_id", itemID).with("current_revision", current.Revision).
					with("provided_revision", in.ItemRevision)
			}
			itemInputs = append(itemInputs, sqlite.EvidenceItemInput{
				ItemID: itemID, ItemRevision: current.Revision, TaskID: task.ID,
			})
		}

		// Repository inputs: one complete commit id each, bound to a candidate of
		// the current list or to a delivery. Nothing is inferred from what a
		// report happens to mention.
		repoInputs := make([]sqlite.EvidenceRepoInput, 0, len(req.Repos))
		repoOIDs := map[string]string{}
		seenRepos := map[string]bool{}
		unverifiedCause := ""
		for _, in := range req.Repos {
			repoID := strings.TrimSpace(in.RepoID)
			if repoID == "" {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"仓库输入需要 repo_id").with("field", "repos.repo_id")
			}
			if seenRepos[repoID] {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"同一仓库只能有一个输入版本").with("repo_id", repoID).with(
					"note", "首版单仓单版本")
			}
			seenRepos[repoID] = true
			repo, err := s.repositoryInProject(ctx, tx, task.ProjectID, repoID)
			if err != nil {
				return result{}, err
			}
			oid, oidErr := preflight.ParseOID(in.CommitAlgorithm, in.CommitOID)
			if oidErr != nil {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"commit_oid 必须是完整的提交对象 ID").
					with("field", "repos.commit_oid").with("repo_id", repoID)
			}
			candidateID := strings.TrimSpace(in.CandidateID)
			deliveryID := strings.TrimSpace(in.DeliveryID)
			if (candidateID == "") == (deliveryID == "") {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"仓库输入必须且只能关联一个候选或一份交付").
					with("repo_id", repoID)
			}
			input := sqlite.EvidenceRepoInput{
				TaskID: task.ID, RepoID: repo.ID, ProjectID: task.ProjectID,
				CommitAlgorithm: oid.Algorithm, CommitOID: oid.Value,
				Note: strings.TrimSpace(in.Note), Pinned: true,
			}
			if in.Pinned != nil {
				input.Pinned = *in.Pinned
			}
			if !input.Pinned && unverifiedCause == "" {
				unverifiedCause = "input_unpinned"
			}
			if candidateID != "" {
				candidate, err := s.deps.Store.RepoCandidate(ctx, tx, candidateID)
				if err != nil {
					return result{}, err
				}
				if candidate.TaskID != task.ID || candidate.RepoID != repo.ID {
					return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"候选必须属于该任务和该仓库").
						with("candidate_id", candidateID).with("repo_id", repoID)
				}
				if candidate.CommitOID != oid.Value {
					return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"证据引用的版本与候选版本不一致").
						with("candidate_id", candidateID).with("candidate_commit_oid", candidate.CommitOID).
						with("provided_commit_oid", oid.Value)
				}
				input.CandidateID = &candidate.ID
			} else {
				delivery, err := s.deps.Store.Delivery(ctx, tx, deliveryID)
				if err != nil {
					return result{}, err
				}
				if delivery.TaskID != task.ID || delivery.RepoID != repo.ID {
					return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"交付必须属于该任务和该仓库").
						with("delivery_id", deliveryID).with("repo_id", repoID)
				}
				if delivery.CommitOID != oid.Value {
					return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"证据引用的版本与交付版本不一致").
						with("delivery_id", deliveryID).with("delivery_commit_oid", delivery.CommitOID).
						with("provided_commit_oid", oid.Value)
				}
				input.DeliveryID = &delivery.ID
			}
			nodeID := strings.TrimSpace(in.TargetNodeID)
			if nodeID != "" {
				if _, err := s.deps.Store.Node(ctx, tx, nodeID); err != nil {
					return result{}, err
				}
				input.TargetNodeID = &nodeID
			}
			check, apiErr := s.resolveAvailabilityProof(ctx, tx, in, oid, nodeID)
			if apiErr != nil {
				return result{}, apiErr
			}
			if check != nil {
				input.AvailabilityCheckID = &check.ID
			}
			if input.AvailabilityCheckID == nil && unverifiedCause == "" {
				unverifiedCause = "availability_unproven"
			}
			repoInputs = append(repoInputs, input)
			repoOIDs[repo.ID] = oid.Value
		}

		// Material inputs pin the exact material version a review depended on.
		materialInputs := make([]sqlite.EvidenceMaterialInput, 0, len(req.Materials))
		materialRevisions := map[string]int64{}
		seenMaterials := map[string]bool{}
		for _, in := range req.Materials {
			materialID := strings.TrimSpace(in.MaterialID)
			if materialID == "" {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"材料输入需要 material_id").with("field", "materials.material_id")
			}
			if seenMaterials[materialID] {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"同一材料只能固定一个版本").with("material_id", materialID)
			}
			seenMaterials[materialID] = true
			material, err := s.deps.Store.Material(ctx, tx, materialID)
			if err != nil {
				return result{}, err
			}
			if material.ProjectID != task.ProjectID {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"材料不属于该任务所在的项目").with("material_id", materialID)
			}
			revision := in.MaterialRevision
			if revision == 0 {
				revision = material.CurrentRevision
			}
			version, err := s.deps.Store.MaterialVersion(ctx, tx, material.ID, revision)
			if err != nil {
				if errors.Is(err, sqlite.ErrNotFound) {
					return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"材料版本不存在").with("material_id", materialID).with("revision", revision)
				}
				return result{}, err
			}
			materialInputs = append(materialInputs, sqlite.EvidenceMaterialInput{
				MaterialID: material.ID, MaterialRevision: version.Revision,
				ProjectID: material.ProjectID, ContentDigest: version.ContentDigest,
			})
			materialRevisions[material.ID] = version.Revision
		}

		// Report content is kept in the local restricted blob store, so the
		// record can be re-read even if an external link dies (§7.1).
		reportRef := ""
		if strings.TrimSpace(req.Report) != "" {
			_, ref, _, err := s.putContent(req.Report)
			if err != nil {
				return result{}, err
			}
			reportRef = ref
		}
		if reportRef == "" && (method == sqlite.MethodAutomatedTest || method == sqlite.MethodMixed) &&
			unverifiedCause == "" {
			unverifiedCause = "report_required"
		}

		commands := req.Commands
		if commands == nil {
			commands = []string{}
		}
		commandsJSON, err := json.Marshal(commands)
		if err != nil {
			return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody, "commands 无法编码")
		}
		environment := req.Environment
		if environment == nil {
			environment = map[string]any{}
		}
		environmentJSON, err := json.Marshal(environment)
		if err != nil {
			return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody, "environment 无法编码")
		}

		var supersedesID *string
		if id := strings.TrimSpace(req.SupersedesID); id != "" {
			old, err := s.deps.Store.EvidenceByID(ctx, tx, id)
			if err != nil {
				return result{}, err
			}
			if old.TaskID != task.ID {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"被替代的证据必须属于同一任务").with("supersedes_id", id)
			}
			supersedesID = &old.ID
		}

		// Validity: an unfixed input or an unproven availability keeps the record
		// out of acceptance. A record about an older version is stale at once.
		validity := sqlite.ValidityCurrent
		if unverifiedCause != "" {
			validity = sqlite.ValidityUnverified
		} else {
			if stale, apiErr := s.evidenceIsStale(ctx, tx, task, repoOIDs, materialRevisions); apiErr != nil {
				return result{}, apiErr
			} else if stale {
				validity = sqlite.ValidityStale
			}
		}

		evidence := sqlite.Evidence{
			ID: uuid.NewString(), TaskID: task.ID, ProjectID: task.ProjectID,
			SourceKind: sourceKind, VerificationMethod: method,
			CheckedObjectRef: strings.TrimSpace(req.CheckedObjectRef),
			ConfirmedBy:      sc.actorID, ConfirmedAt: now, Result: evidenceResult, Validity: validity,
			ReportBlobRef: reportRef, CommandsJSON: string(commandsJSON),
			EnvironmentJSON: string(environmentJSON), Notes: strings.TrimSpace(req.Notes),
			SupersedesID: supersedesID, CreatedBy: sc.actorID, CreatedAt: now,
		}
		if err := s.deps.Store.InsertEvidence(ctx, tx, evidence); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"证据无法登记："+err.Error())
			}
			return result{}, err
		}
		for i := range repoInputs {
			repoInputs[i].EvidenceID = evidence.ID
			if err := s.deps.Store.InsertEvidenceRepoInput(ctx, tx, repoInputs[i]); err != nil {
				if errors.Is(err, sqlite.ErrConflict) {
					return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"仓库输入无法登记："+err.Error())
				}
				return result{}, err
			}
		}
		for i := range itemInputs {
			itemInputs[i].EvidenceID = evidence.ID
			if err := s.deps.Store.InsertEvidenceItemInput(ctx, tx, itemInputs[i]); err != nil {
				if errors.Is(err, sqlite.ErrConflict) {
					return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"验收项输入无法登记："+err.Error())
				}
				return result{}, err
			}
		}
		for i := range materialInputs {
			materialInputs[i].EvidenceID = evidence.ID
			if err := s.deps.Store.InsertEvidenceMaterialInput(ctx, tx, materialInputs[i]); err != nil {
				if errors.Is(err, sqlite.ErrConflict) {
					return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
						"材料输入无法登记："+err.Error())
				}
				return result{}, err
			}
		}
		if err := s.deps.Store.InsertEvidenceValidityChange(ctx, tx, sqlite.EvidenceValidityChange{
			ID: uuid.NewString(), EvidenceID: evidence.ID, FromState: "new", ToState: validity,
			Cause: firstNonEmpty(unverifiedCause, "recorded"), TaskRevision: task.Revision, CreatedAt: now,
		}); err != nil {
			return result{}, err
		}

		conflictIDs, apiErr := s.openOrJoinConflict(ctx, tx, task, evidence, itemInputs, repoOIDs, materialRevisions, now)
		if apiErr != nil {
			return result{}, apiErr
		}
		updated, apiErr := s.bumpTaskRevision(ctx, tx, task.ID, sc.actorID, "登记证据", now)
		if apiErr != nil {
			return result{}, apiErr
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: evidence.ID,
			Action: audit.ActionEvidenceCreate, Result: audit.ResultOK,
			Summary: "登记证据 " + method + "/" + evidenceResult + " validity=" + validity,
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "evidence.recorded", evidence.ID,
			map[string]any{
				"evidence_id": evidence.ID, "task_id": task.ID, "result": evidenceResult,
				"validity": validity, "conflict_ids": nonNilStrings(conflictIDs),
			}, now); err != nil {
			return result{}, err
		}
		view, apiErr := s.evidenceViewOf(ctx, tx, evidence)
		if apiErr != nil {
			return result{}, apiErr
		}
		revision := updated.Revision
		return result{
			status: http.StatusCreated,
			data: map[string]any{
				"evidence":      view,
				"conflict_ids":  nonNilStrings(conflictIDs),
				"task_revision": updated.Revision,
			},
			revision: &revision,
			location: "/api/v1/tasks/" + task.ID + "/evidence",
		}, nil
	})
}

// validateEvidenceShape checks the vocabulary of a request before any write.
func validateEvidenceShape(sourceKind, method, result string, itemCount int) *apiError {
	switch sourceKind {
	case sqlite.SourceAutomationRun, sqlite.SourceHumanExecution, sqlite.SourceHumanReview, sqlite.SourceMixed:
	default:
		return newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"source_kind 必须是 automation_run、human_execution、human_review 或 mixed").
			with("field", "source_kind")
	}
	switch method {
	case sqlite.MethodAutomatedTest, sqlite.MethodManualTest, sqlite.MethodManualReview, sqlite.MethodMixed:
	default:
		return newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"verification_method 取值不受支持").with("field", "verification_method")
	}
	switch result {
	case sqlite.EvidencePass, sqlite.EvidenceFail, sqlite.EvidenceIncomplete:
	default:
		return newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"result 必须是 pass、fail 或 incomplete").with("field", "result")
	}
	// The source and the method have to agree: a record cannot claim a bot run
	// produced a human review.
	compatible := false
	switch sourceKind {
	case sqlite.SourceAutomationRun:
		compatible = method == sqlite.MethodAutomatedTest || method == sqlite.MethodMixed
	case sqlite.SourceHumanExecution:
		compatible = method == sqlite.MethodManualTest || method == sqlite.MethodMixed
	case sqlite.SourceHumanReview:
		compatible = method == sqlite.MethodManualReview || method == sqlite.MethodMixed
	case sqlite.SourceMixed:
		compatible = method == sqlite.MethodMixed
	}
	if !compatible {
		return newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"source_kind 与 verification_method 不一致").
			with("source_kind", sourceKind).with("verification_method", method)
	}
	if itemCount == 0 {
		return newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"证据至少要回答一个验收项").with("field", "items")
	}
	return nil
}

// resolveAvailabilityProof finds the node observation that proves the commit
// exists on the target node. A claim is never accepted as proof (§7.2).
func (s *Server) resolveAvailabilityProof(ctx context.Context, tx *sql.Tx, in evidenceRepoInputRequest, oid preflight.OID, nodeID string) (*sqlite.AvailabilityCheck, *apiError) {
	if id := strings.TrimSpace(in.AvailabilityCheckID); id != "" {
		check, err := s.deps.Store.AcceptanceCheckByID(ctx, tx, id)
		if err != nil {
			if errors.Is(err, sqlite.ErrNotFound) {
				return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"可用性检查不存在").with("availability_check_id", id)
			}
			return nil, storeError(err)
		}
		if check.CommitOID != oid.Value {
			return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"可用性检查的提交版本与证据输入不一致").with("availability_check_id", id)
		}
		if nodeID != "" && check.TargetNodeID != nodeID {
			return nil, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
				"可用性检查的目标节点与证据输入不一致").with("availability_check_id", id)
		}
		if check.Source != sqlite.SourceNodeObserved || check.Result != sqlite.AvailabilityAvailable {
			// Recorded as a fact, but it proves nothing: the caller marks the
			// evidence unverified instead of trusting it.
			return nil, nil
		}
		return check, nil
	}
	if nodeID == "" {
		return nil, nil
	}
	check, err := s.deps.Store.NodeObservedAvailability(ctx, tx, nodeID, oid.Value)
	if err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			return nil, nil
		}
		return nil, storeError(err)
	}
	return check, nil
}

// evidenceIsStale reports whether the recorded inputs already differ from the
// current candidate list or material revisions.
func (s *Server) evidenceIsStale(ctx context.Context, tx *sql.Tx, task *sqlite.Task, repoOIDs map[string]string, materialRevisions map[string]int64) (bool, *apiError) {
	if _, entries, err := s.deps.Store.CurrentCandidateSet(ctx, tx, task.ID); err == nil {
		candidates := map[string]string{}
		for _, entry := range entries {
			if entry.Candidate != nil {
				candidates[entry.RepoID] = entry.Candidate.CommitOID
			}
		}
		for repoID, oid := range repoOIDs {
			if current, ok := candidates[repoID]; !ok || current != oid {
				return true, nil
			}
		}
	} else if !errors.Is(err, sqlite.ErrNotFound) {
		return false, storeError(err)
	} else if len(repoOIDs) > 0 {
		// A code report written before any candidate list exists cannot be
		// matched to the version the task will verify.
		return true, nil
	}
	for materialID, revision := range materialRevisions {
		material, err := s.deps.Store.Material(ctx, tx, materialID)
		if err != nil {
			if errors.Is(err, sqlite.ErrNotFound) {
				return true, nil
			}
			return false, storeError(err)
		}
		if material.CurrentRevision != revision {
			return true, nil
		}
	}
	return false, nil
}

// openOrJoinConflict records a contradiction: the same item revision, the same
// input scope, two different results. Every member stays readable and an open
// conflict blocks acceptance (§7.3).
func (s *Server) openOrJoinConflict(ctx context.Context, tx *sql.Tx, task *sqlite.Task, evidence sqlite.Evidence, itemInputs []sqlite.EvidenceItemInput, repoOIDs map[string]string, materialRevisions map[string]int64, now int64) ([]string, *apiError) {
	if evidence.Validity != sqlite.ValidityCurrent {
		return nil, nil
	}
	if evidence.Result != sqlite.EvidencePass && evidence.Result != sqlite.EvidenceFail {
		return nil, nil
	}
	scopeRef := acceptance.ScopeRefOf(repoOIDs, materialRevisions)
	var conflictIDs []string
	for _, item := range itemInputs {
		open, err := s.deps.Store.OpenEvidenceConflict(ctx, tx, item.ItemID, item.ItemRevision, scopeRef)
		if err != nil && !errors.Is(err, sqlite.ErrNotFound) {
			return nil, storeError(err)
		}
		if open != nil {
			members, err := s.deps.Store.EvidenceConflictMembers(ctx, tx, open.ID)
			if err != nil {
				return nil, storeError(err)
			}
			// A report that supersedes one of the members is the retest a human
			// may name as the replacement: it does not join the conflict, and it
			// does not resolve it either (§7.3).
			if evidence.SupersedesID != nil && containsString(members, *evidence.SupersedesID) {
				conflictIDs = append(conflictIDs, open.ID)
				continue
			}
			if !containsString(members, evidence.ID) {
				if err := s.deps.Store.InsertEvidenceConflictMember(ctx, tx, open.ID, evidence.ID, now); err != nil {
					return nil, storeError(err)
				}
			}
			conflictIDs = append(conflictIDs, open.ID)
			continue
		}
		members, apiErr := s.conflictingMembers(ctx, tx, task, item, scopeRef, evidence, repoOIDs, materialRevisions)
		if apiErr != nil {
			return nil, apiErr
		}
		if len(members) == 0 {
			continue
		}
		conflict := sqlite.EvidenceConflict{
			ID: uuid.NewString(), TaskID: task.ID, ItemID: item.ItemID,
			ItemRevision: item.ItemRevision, ScopeRef: scopeRef, State: sqlite.ConflictOpen,
			CreatedAt: now,
		}
		if err := s.deps.Store.InsertEvidenceConflict(ctx, tx, conflict); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				// Another transaction opened it first; join that one.
				again, err2 := s.deps.Store.OpenEvidenceConflict(ctx, tx, item.ItemID, item.ItemRevision, scopeRef)
				if err2 != nil || again == nil {
					return nil, newError(http.StatusConflict, CodeConflict, "证据冲突无法登记，请重试")
				}
				if err := s.deps.Store.InsertEvidenceConflictMember(ctx, tx, again.ID, evidence.ID, now); err != nil {
					return nil, storeError(err)
				}
				conflictIDs = append(conflictIDs, again.ID)
				continue
			}
			return nil, storeError(err)
		}
		for _, memberID := range members {
			if err := s.deps.Store.InsertEvidenceConflictMember(ctx, tx, conflict.ID, memberID, now); err != nil {
				return nil, storeError(err)
			}
		}
		conflictIDs = append(conflictIDs, conflict.ID)
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "evidence.conflict_opened", conflict.ID,
			map[string]any{
				"conflict_id": conflict.ID, "task_id": task.ID, "item_id": item.ItemID,
				"scope_ref": scopeRef, "members": members,
			}, now); err != nil {
			return nil, storeError(err)
		}
	}
	return conflictIDs, nil
}

// conflictingMembers lists the evidence records that contradict the new one:
// same item revision, same scope, a different result, still usable.
func (s *Server) conflictingMembers(ctx context.Context, tx *sql.Tx, task *sqlite.Task, item sqlite.EvidenceItemInput, scopeRef string, evidence sqlite.Evidence, repoOIDs map[string]string, materialRevisions map[string]int64) ([]string, *apiError) {
	all, err := s.deps.Store.ListEvidenceByTask(ctx, tx, task.ID)
	if err != nil {
		return nil, storeError(err)
	}
	members := []string{evidence.ID}
	for _, other := range all {
		if other.ID == evidence.ID {
			continue
		}
		if other.Validity != sqlite.ValidityCurrent {
			continue
		}
		if other.Result == evidence.Result {
			continue
		}
		if other.Result != sqlite.EvidencePass && other.Result != sqlite.EvidenceFail {
			continue
		}
		// A record that has been replaced by another report is no longer a live
		// contradiction (§7.3 "可修复后按新版本复测").
		superseded, apiErr := s.isSuperseded(ctx, tx, task.ID, other.ID)
		if apiErr != nil {
			return nil, apiErr
		}
		if superseded {
			continue
		}
		items, err := s.deps.Store.EvidenceItemInputs(ctx, tx, other.ID)
		if err != nil {
			return nil, storeError(err)
		}
		names := false
		for _, in := range items {
			if in.ItemID == item.ItemID && in.ItemRevision == item.ItemRevision {
				names = true
			}
		}
		if !names {
			continue
		}
		repoInputs, err := s.deps.Store.EvidenceRepoInputs(ctx, tx, other.ID)
		if err != nil {
			return nil, storeError(err)
		}
		otherRepos := map[string]string{}
		for _, in := range repoInputs {
			otherRepos[in.RepoID] = in.CommitOID
		}
		materialInputs, err := s.deps.Store.EvidenceMaterialInputs(ctx, tx, other.ID)
		if err != nil {
			return nil, storeError(err)
		}
		otherMaterials := map[string]int64{}
		for _, in := range materialInputs {
			otherMaterials[in.MaterialID] = in.MaterialRevision
		}
		if acceptance.ScopeRefOf(otherRepos, otherMaterials) != scopeRef {
			continue
		}
		members = append(members, other.ID)
	}
	if len(members) < 2 {
		return nil, nil
	}
	sort.Strings(members)
	return members, nil
}

// isSuperseded reports whether another live report already replaced the given
// evidence record. A replacement never resolves a conflict on its own.
func (s *Server) isSuperseded(ctx context.Context, tx *sql.Tx, taskID, evidenceID string) (bool, *apiError) {
	all, err := s.deps.Store.ListEvidenceByTask(ctx, tx, taskID)
	if err != nil {
		return false, storeError(err)
	}
	for _, ev := range all {
		if ev.SupersedesID != nil && *ev.SupersedesID == evidenceID && ev.Validity == sqlite.ValidityCurrent {
			return true, nil
		}
	}
	return false, nil
}

type evidenceView struct {
	ID                 string                       `json:"id"`
	TaskID             string                       `json:"task_id"`
	SourceRunID        *string                      `json:"source_run_id"`
	SourceKind         string                       `json:"source_kind"`
	VerificationMethod string                       `json:"verification_method"`
	CheckedObjectRef   string                       `json:"checked_object_ref"`
	Result             string                       `json:"result"`
	Validity           string                       `json:"validity"`
	ConfirmedBy        string                       `json:"confirmed_by"`
	ConfirmedAt        int64                        `json:"confirmed_at"`
	ReportBlobRef      string                       `json:"report_blob_ref,omitempty"`
	Commands           []string                     `json:"commands"`
	Environment        map[string]any               `json:"environment"`
	Notes              string                       `json:"notes,omitempty"`
	SupersedesID       *string                      `json:"supersedes_id,omitempty"`
	Items              []evidenceItemInputView      `json:"items"`
	Repos              []sqlite.EvidenceRepoInput   `json:"-"`
	RepoInputs         []map[string]any             `json:"repo_inputs"`
	Materials          []evidenceMaterialInputView  `json:"materials"`
	ValidityChanges    []evidenceValidityChangeView `json:"validity_changes"`
	CreatedAt          int64                        `json:"created_at"`
}

type evidenceItemInputView struct {
	ItemID       string `json:"item_id"`
	ItemRevision int64  `json:"item_revision"`
}

type evidenceMaterialInputView struct {
	MaterialID       string `json:"material_id"`
	MaterialRevision int64  `json:"material_revision"`
	ContentDigest    string `json:"content_digest"`
}

type evidenceValidityChangeView struct {
	FromState    string `json:"from_state"`
	ToState      string `json:"to_state"`
	Cause        string `json:"cause"`
	TaskRevision int64  `json:"task_revision"`
	CreatedAt    int64  `json:"created_at"`
}

func (s *Server) evidenceViewOf(ctx context.Context, q sqlite.Querier, ev sqlite.Evidence) (evidenceView, *apiError) {
	view := evidenceView{
		ID: ev.ID, TaskID: ev.TaskID, SourceRunID: ev.SourceRunID, SourceKind: ev.SourceKind,
		VerificationMethod: ev.VerificationMethod, CheckedObjectRef: ev.CheckedObjectRef,
		Result: ev.Result, Validity: ev.Validity, ConfirmedBy: ev.ConfirmedBy,
		ConfirmedAt: ev.ConfirmedAt, ReportBlobRef: ev.ReportBlobRef, Notes: ev.Notes,
		SupersedesID: ev.SupersedesID, CreatedAt: ev.CreatedAt,
		Commands: []string{}, Environment: map[string]any{},
		Items: []evidenceItemInputView{}, RepoInputs: []map[string]any{},
		Materials: []evidenceMaterialInputView{}, ValidityChanges: []evidenceValidityChangeView{},
	}
	if err := json.Unmarshal([]byte(ev.CommandsJSON), &view.Commands); err != nil {
		view.Commands = []string{}
	}
	if err := json.Unmarshal([]byte(ev.EnvironmentJSON), &view.Environment); err != nil {
		view.Environment = map[string]any{}
	}
	items, err := s.deps.Store.EvidenceItemInputs(ctx, q, ev.ID)
	if err != nil {
		return view, storeError(err)
	}
	for _, in := range items {
		view.Items = append(view.Items, evidenceItemInputView{
			ItemID: in.ItemID, ItemRevision: in.ItemRevision,
		})
	}
	repos, err := s.deps.Store.EvidenceRepoInputs(ctx, q, ev.ID)
	if err != nil {
		return view, storeError(err)
	}
	for _, in := range repos {
		view.RepoInputs = append(view.RepoInputs, map[string]any{
			"repo_id": in.RepoID, "commit_algorithm": in.CommitAlgorithm, "commit_oid": in.CommitOID,
			"candidate_id": in.CandidateID, "delivery_id": in.DeliveryID,
			"target_node_id": in.TargetNodeID, "availability_check_id": in.AvailabilityCheckID,
			"pinned": in.Pinned, "note": in.Note,
		})
	}
	materials, err := s.deps.Store.EvidenceMaterialInputs(ctx, q, ev.ID)
	if err != nil {
		return view, storeError(err)
	}
	for _, in := range materials {
		view.Materials = append(view.Materials, evidenceMaterialInputView{
			MaterialID: in.MaterialID, MaterialRevision: in.MaterialRevision,
			ContentDigest: in.ContentDigest,
		})
	}
	changes, err := s.deps.Store.ValidityChanges(ctx, q, ev.ID)
	if err != nil {
		return view, storeError(err)
	}
	for _, ch := range changes {
		view.ValidityChanges = append(view.ValidityChanges, evidenceValidityChangeView{
			FromState: ch.FromState, ToState: ch.ToState, Cause: ch.Cause,
			TaskRevision: ch.TaskRevision, CreatedAt: ch.CreatedAt,
		})
	}
	return view, nil
}

// ---------------------------------------------------------------------------
// Evidence conflicts (§7.3)
// ---------------------------------------------------------------------------

type conflictReviewRequest struct {
	Decision              string `json:"decision"`
	Reason                string `json:"reason"`
	ReplacementEvidenceID string `json:"replacement_evidence_id"`
}

// handleConflictReview records a human resolution of a contradictory pair. Both
// reports, the reviewer, the time and the reason stay readable, and a resolution
// never turns into a forced pass: the item still needs current passing evidence.
func (s *Server) handleConflictReview(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	taskID := r.PathValue("id")
	conflictID := r.PathValue("cid")
	var req conflictReviewRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	decision := strings.ToLower(strings.TrimSpace(req.Decision))
	switch decision {
	case sqlite.DecisionSupersededByRetest, sqlite.DecisionEnvironmentIssue, sqlite.DecisionNoLongerApplicable:
	default:
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"decision 必须是 superseded_by_retest、environment_issue 或 report_no_longer_applicable").
			with("field", "decision"))
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody, "reason 不能为空").
			with("field", "reason"))
		return
	}
	if decision == sqlite.DecisionSupersededByRetest && strings.TrimSpace(req.ReplacementEvidenceID) == "" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"以复测替代必须指明替代证据").with("field", "replacement_evidence_id"))
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "evidence_conflict.review", target: taskID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		task, err := s.deps.Store.Task(ctx, tx, taskID)
		if err != nil {
			return result{}, err
		}
		if apiErr := s.requireTaskIfMatch(task, in); apiErr != nil {
			return result{}, apiErr
		}
		conflict, err := s.deps.Store.EvidenceConflictByID(ctx, tx, conflictID)
		if err != nil {
			return result{}, err
		}
		if conflict.TaskID != task.ID {
			return result{}, newError(http.StatusNotFound, CodeNotFound, "证据冲突不属于该任务")
		}
		if conflict.State != sqlite.ConflictOpen {
			return result{}, newError(http.StatusConflict, CodeConflict, "该证据冲突已经复核过").
				with("conflict_id", conflict.ID).with("state", conflict.State)
		}
		now := s.nowMS()
		var replacement *string
		if id := strings.TrimSpace(req.ReplacementEvidenceID); id != "" {
			replacementEvidence, err := s.deps.Store.EvidenceByID(ctx, tx, id)
			if err != nil {
				return result{}, err
			}
			if replacementEvidence.TaskID != task.ID {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"替代证据必须属于同一任务").with("replacement_evidence_id", id)
			}
			members, err := s.deps.Store.EvidenceConflictMembers(ctx, tx, conflict.ID)
			if err != nil {
				return result{}, err
			}
			if containsString(members, replacementEvidence.ID) {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"替代证据必须是冲突成员之外的新报告").with("replacement_evidence_id", id)
			}
			if replacementEvidence.Validity != sqlite.ValidityCurrent || replacementEvidence.Result != sqlite.EvidencePass {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"替代证据必须是当前有效的通过结果").
					with("replacement_evidence_id", id).
					with("validity", replacementEvidence.Validity).
					with("result", replacementEvidence.Result)
			}
			items, err := s.deps.Store.EvidenceItemInputs(ctx, tx, replacementEvidence.ID)
			if err != nil {
				return result{}, err
			}
			names := false
			for _, itemInput := range items {
				if itemInput.ItemID == conflict.ItemID {
					names = true
				}
			}
			if !names {
				return result{}, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
					"替代证据必须针对同一验收项").with("replacement_evidence_id", id)
			}
			replacement = &replacementEvidence.ID
		}
		review := sqlite.EvidenceConflictReview{
			ID: uuid.NewString(), ConflictID: conflict.ID, Decision: decision, Reason: reason,
			ReviewerID: sc.actorID, ReviewedAt: now, ReplacementID: replacement,
		}
		if err := s.deps.Store.InsertEvidenceConflictReview(ctx, tx, review); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusConflict, CodeConflict, "该证据冲突已经复核过")
			}
			return result{}, err
		}
		updated, apiErr := s.bumpTaskRevision(ctx, tx, task.ID, sc.actorID, "复核证据冲突", now)
		if apiErr != nil {
			return result{}, apiErr
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: conflict.ID,
			Action: audit.ActionConflictReview, Result: audit.ResultOK,
			Summary: "证据冲突复核 " + decision + "：" + reason,
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "evidence.conflict_resolved", conflict.ID,
			map[string]any{
				"conflict_id": conflict.ID, "task_id": task.ID, "decision": decision,
				"reviewer_id": sc.actorID,
			}, now); err != nil {
			return result{}, err
		}
		members, err := s.deps.Store.EvidenceConflictMembers(ctx, tx, conflict.ID)
		if err != nil {
			return result{}, err
		}
		revision := updated.Revision
		return result{
			status: http.StatusCreated,
			data: map[string]any{"conflict": map[string]any{
				"id": conflict.ID, "item_id": conflict.ItemID, "item_revision": conflict.ItemRevision,
				"scope_ref": conflict.ScopeRef, "state": sqlite.ConflictResolved,
				"members": members, "resolved_at": now,
				"review": map[string]any{
					"id": review.ID, "decision": decision, "reason": reason,
					"reviewer_id": sc.actorID, "reviewed_at": now,
					"replacement_evidence_id": replacement,
				},
			}},
			revision: &revision,
		}, nil
	})
}

// ---------------------------------------------------------------------------
// Acceptance review and the acceptance transaction (§7.4)
// ---------------------------------------------------------------------------

// handleAcceptanceReview renders the whole acceptance view plus the review
// token a submission has to quote.
func (s *Server) handleAcceptanceReview(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	q := s.deps.Store.Read()
	task, err := s.deps.Store.Task(ctx, q, r.PathValue("id"))
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	facts, apiErr := s.loadAcceptanceFacts(ctx, q, *task)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	review := acceptance.Evaluate(facts)
	snapshots, err := s.deps.Store.AcceptanceSnapshots(ctx, q, task.ID)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	decisions, err := s.deps.Store.TaskDecisions(ctx, q, task.ID)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	revision := task.Revision
	s.writeResult(w, r, result{
		status: http.StatusOK,
		data: map[string]any{
			"review":        review,
			"review_token":  review.ReviewToken,
			"task_revision": task.Revision,
			"task_state":    task.State,
			"snapshots": map[string]any{
				"count": len(snapshots),
				"ids":   snapshotIDs(snapshots),
			},
			"decisions": decisionViews(decisions),
			// Read models for a refreshing page: the current candidates, the
			// evidence records and the still open conflicts. They are derived
			// from the same facts the review was computed from, so a reloaded
			// page shows exactly what the token covers.
			"candidates":     acceptanceReviewCandidates(facts),
			"evidence":       acceptanceReviewEvidence(facts),
			"open_conflicts": acceptanceReviewOpenConflicts(facts),
		},
		revision: &revision,
	}, false)
}

// openConflictView is one still open evidence conflict of the task: the item
// revision and scope it belongs to and the reports that contradict each other.
type openConflictView struct {
	ID           string   `json:"id"`
	ItemID       string   `json:"item_id"`
	ItemRevision int64    `json:"item_revision"`
	ScopeRef     string   `json:"scope_ref"`
	State        string   `json:"state"`
	Members      []string `json:"members"`
}

// acceptanceReviewCandidates renders the current candidates in a stable order.
// An empty list is [] and never null, so a client can iterate it directly.
func acceptanceReviewCandidates(facts acceptance.Facts) []acceptance.CandidateRef {
	out := make([]acceptance.CandidateRef, 0, len(facts.Candidates))
	out = append(out, facts.Candidates...)
	return out
}

// acceptanceReviewEvidence renders the evidence records of the task (oldest
// first, the order they were recorded in).
func acceptanceReviewEvidence(facts acceptance.Facts) []acceptance.EvidenceRef {
	out := make([]acceptance.EvidenceRef, 0, len(facts.Evidence))
	out = append(out, facts.Evidence...)
	return out
}

// acceptanceReviewOpenConflicts lists only the conflicts that are still open:
// a resolved conflict is history and no longer blocks the acceptance.
func acceptanceReviewOpenConflicts(facts acceptance.Facts) []openConflictView {
	out := make([]openConflictView, 0)
	for _, c := range facts.Conflicts {
		if c.State != sqlite.ConflictOpen {
			continue
		}
		members := c.Members
		if members == nil {
			members = []string{}
		}
		out = append(out, openConflictView{
			ID: c.ID, ItemID: c.ItemID, ItemRevision: c.ItemRevision, ScopeRef: c.ScopeRef,
			State: c.State, Members: members,
		})
	}
	return out
}

type acceptanceRequest struct {
	Decision    string `json:"decision"`
	Reason      string `json:"reason"`
	ReviewToken string `json:"review_token"`
}

// handleAcceptance is the human acceptance transaction. Inside one immediate
// transaction it reloads the whole scope, recomputes the review, refuses a stale
// token, refuses any blocker, and on a pass writes the decision, the immutable
// snapshot, the task state and the audit record together (§7.4). It never
// trusts a client readiness flag and has no force option.
func (s *Server) handleAcceptance(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	taskID := r.PathValue("id")
	var req acceptanceRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	decision := strings.ToLower(strings.TrimSpace(req.Decision))
	if decision != "pass" && decision != "reject" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"decision 必须是 pass 或 reject").with("field", "decision"))
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if decision == "reject" && reason == "" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"打回必须说明原因").with("field", "reason"))
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "task.acceptance", target: taskID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		task, err := s.deps.Store.Task(ctx, tx, taskID)
		if err != nil {
			return result{}, err
		}
		if apiErr := s.requireTaskIfMatch(task, in); apiErr != nil {
			return result{}, apiErr
		}
		now := s.nowMS()
		if decision == "reject" {
			return s.rejectTask(ctx, r, sc, tx, task, reason, now)
		}

		facts, apiErr := s.loadAcceptanceFacts(ctx, tx, *task)
		if apiErr != nil {
			return result{}, apiErr
		}
		review := acceptance.Evaluate(facts)
		submitted := strings.TrimSpace(req.ReviewToken)
		if submitted == "" {
			return result{}, newError(http.StatusPreconditionRequired, CodePreconditionRequired,
				"验收必须带上 review_token（先读取验收视图）").
				with("review_token", review.ReviewToken)
		}
		if !acceptance.TokenMatches(review.ReviewToken, submitted) {
			return result{}, newError(http.StatusConflict, CodeReviewStale,
				"验收视图已变化，请重新读取后再次确认").
				with("changed_sections", nonNilStrings(acceptance.ChangedSections(review.ReviewToken, submitted))).
				with("current_review_token", review.ReviewToken).
				with("blockers", review.Blockers).
				with("stale_evidence_ids", nonNilStrings(review.StaleEvidence)).
				with("changed_inputs", review.ChangedInputs)
		}
		if !review.Acceptable {
			return result{}, newError(http.StatusUnprocessableEntity, primaryBlockerCode(review.Blockers),
				"验收条件尚未满足，不能通过").
				with("blockers", review.Blockers).
				with("stale_evidence_ids", nonNilStrings(review.StaleEvidence)).
				with("changed_inputs", review.ChangedInputs).
				with("review_token", review.ReviewToken)
		}

		snapshot, apiErr := s.buildAcceptanceSnapshot(ctx, tx, *task, facts, review, sc.actorID, reason, now)
		if apiErr != nil {
			return result{}, apiErr
		}
		raw, err := json.Marshal(snapshot)
		if err != nil {
			return result{}, newError(http.StatusInternalServerError, CodeInternal, "验收快照无法编码")
		}
		sum := sha256.Sum256(raw)
		digest := hex.EncodeToString(sum[:])
		newRevision := task.Revision + 1
		record := sqlite.AcceptanceSnapshot{
			ID: uuid.NewString(), TaskID: task.ID, TaskRevision: newRevision,
			SnapshotJSON: string(raw), Digest: digest, ReviewToken: review.ReviewToken,
			ActorID: sc.actorID, AcceptedAt: now,
		}
		if err := s.deps.Store.InsertAcceptanceSnapshot(ctx, tx, record); err != nil {
			if errors.Is(err, sqlite.ErrConflict) {
				return result{}, newError(http.StatusConflict, CodeConflict,
					"该修订已经生成过验收快照，请重新读取任务")
			}
			return result{}, err
		}
		if err := s.deps.Store.SetTaskState(ctx, tx, task.ID, "accepted", task.Revision, now); err != nil {
			if errors.Is(err, sqlite.ErrStaleRevision) {
				return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
					"任务修订已变化，请重新读取后重试")
			}
			return result{}, err
		}
		if err := s.deps.Store.InsertTaskDecision(ctx, tx, sqlite.TaskDecision{
			ID: uuid.NewString(), TaskID: task.ID, Action: sqlite.DecisionAccepted, Reason: reason,
			RevisionBefore: task.Revision, RevisionAfter: newRevision,
			SnapshotID: &record.ID, ActorID: sc.actorID, CreatedAt: now,
		}); err != nil {
			return result{}, err
		}
		updated, err := s.deps.Store.Task(ctx, tx, task.ID)
		if err != nil {
			return result{}, err
		}
		if apiErr := s.appendTaskRevision(ctx, tx, *updated, sc.actorID,
			firstNonEmpty(reason, "人工验收通过"), now); apiErr != nil {
			return result{}, apiErr
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: task.ID,
			Action: audit.ActionTaskAccept, Result: audit.ResultOK,
			Summary: "人工验收通过 snapshot=" + record.ID + " digest=" + digest[:12],
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "task.accepted", task.ID,
			map[string]any{
				"task_id": task.ID, "snapshot_id": record.ID, "digest": digest,
				"task_revision": newRevision,
			}, now); err != nil {
			return result{}, err
		}
		revision := updated.Revision
		return result{
			status: http.StatusCreated,
			data: map[string]any{
				"acceptance": map[string]any{
					"snapshot_id": record.ID, "task_id": task.ID, "task_revision": newRevision,
					"digest": digest, "review_token": review.ReviewToken,
					"accepted_by": sc.actorID, "accepted_at": now, "reason": reason,
				},
				"task_state": updated.State,
			},
			revision: &revision,
			location: "/api/v1/tasks/" + task.ID + "/acceptance-review",
		}, nil
	})
}

// rejectTask records a human rejection (打回). It needs no ready scope: the
// point is to say no, with a reason.
func (s *Server) rejectTask(ctx context.Context, r *http.Request, sc *sessionContext, tx *sql.Tx, task *sqlite.Task, reason string, now int64) (result, error) {
	if task.State == "accepted" || task.State == "archived" || task.State == "cancelled" {
		return result{}, newError(http.StatusConflict, CodeRequireReopen,
			"任务当前状态不允许打回").with("state", task.State)
	}
	if err := s.deps.Store.SetTaskState(ctx, tx, task.ID, "rejected", task.Revision, now); err != nil {
		if errors.Is(err, sqlite.ErrStaleRevision) {
			return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
				"任务修订已变化，请重新读取后重试")
		}
		return result{}, err
	}
	newRevision := task.Revision + 1
	if err := s.deps.Store.InsertTaskDecision(ctx, tx, sqlite.TaskDecision{
		ID: uuid.NewString(), TaskID: task.ID, Action: sqlite.DecisionRejected, Reason: reason,
		RevisionBefore: task.Revision, RevisionAfter: newRevision,
		ActorID: sc.actorID, CreatedAt: now,
	}); err != nil {
		return result{}, err
	}
	updated, err := s.deps.Store.Task(ctx, tx, task.ID)
	if err != nil {
		return result{}, err
	}
	if apiErr := s.appendTaskRevision(ctx, tx, *updated, sc.actorID, "人工验收打回："+reason, now); apiErr != nil {
		return result{}, apiErr
	}
	if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
		RequestID: requestID(r), ActorID: sc.actorID, ObjectID: task.ID,
		Action: audit.ActionTaskReject, Result: audit.ResultOK,
		Summary: "人工验收打回：" + reason,
	}, now); err != nil {
		return result{}, err
	}
	if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "task.rejected", task.ID,
		map[string]any{"task_id": task.ID, "task_revision": newRevision, "reason": reason}, now); err != nil {
		return result{}, err
	}
	revision := updated.Revision
	return result{
		status: http.StatusOK,
		data: map[string]any{
			"acceptance": map[string]any{
				"task_id": task.ID, "task_revision": newRevision, "decision": "reject",
				"reason": reason, "decided_by": sc.actorID, "decided_at": now,
				"snapshot_id": nil,
			},
			"task_state": updated.State,
		},
		revision: &revision,
	}, nil
}

// primaryBlockerCode picks the code a client should look at first. The example
// of §4.2 reports EVIDENCE_STALE with the changed inputs.
func primaryBlockerCode(blockers []acceptance.Blocker) string {
	order := []string{
		acceptance.BlockerEvidenceStale, acceptance.BlockerEvidenceConflict,
		acceptance.BlockerMissingCandidate, acceptance.BlockerCandidateReviewDue,
		acceptance.BlockerWrongRepoInput, acceptance.BlockerMissingRepoInput,
		acceptance.BlockerAutomatedRequired, acceptance.BlockerEvidenceFailed,
		acceptance.BlockerEvidenceUnverified, acceptance.BlockerAssignmentNotPassed,
		acceptance.BlockerMissingEvidence, acceptance.BlockerItemInputIncomplete,
		acceptance.BlockerMissingMaterial, acceptance.BlockerNoRequiredItem,
		acceptance.BlockerNoRequiredAssignment, acceptance.BlockerTaskNotAcceptable,
	}
	present := map[string]bool{}
	for _, b := range blockers {
		present[b.Code] = true
	}
	for _, code := range order {
		if present[code] {
			return code
		}
	}
	return CodeNotAcceptable
}

// handleReopen explicitly reopens an accepted task. Old snapshots stay; the
// scope can be revised again afterwards (§7.4).
func (s *Server) handleReopen(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	taskID := r.PathValue("id")
	var req struct {
		Reason string `json:"reason"`
	}
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		writeError(w, r, newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"重开必须说明原因").with("field", "reason"))
		return
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "task.reopen", target: taskID}, body, func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
		if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
			return result{}, apiErr
		}
		task, err := s.deps.Store.Task(ctx, tx, taskID)
		if err != nil {
			return result{}, err
		}
		if apiErr := s.requireTaskIfMatch(task, in); apiErr != nil {
			return result{}, apiErr
		}
		if task.State != "accepted" && task.State != "rejected" {
			return result{}, newError(http.StatusConflict, CodeConflict,
				"任务当前状态不需要重开").with("state", task.State)
		}
		now := s.nowMS()
		snapshots, err := s.deps.Store.AcceptanceSnapshots(ctx, tx, task.ID)
		if err != nil {
			return result{}, err
		}
		var lastSnapshot *string
		if n := len(snapshots); n > 0 {
			lastSnapshot = &snapshots[n-1].ID
		}
		if err := s.deps.Store.SetTaskState(ctx, tx, task.ID, "draft", task.Revision, now); err != nil {
			if errors.Is(err, sqlite.ErrStaleRevision) {
				return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
					"任务修订已变化，请重新读取后重试")
			}
			return result{}, err
		}
		newRevision := task.Revision + 1
		if err := s.deps.Store.InsertTaskDecision(ctx, tx, sqlite.TaskDecision{
			ID: uuid.NewString(), TaskID: task.ID, Action: sqlite.DecisionReopened, Reason: reason,
			RevisionBefore: task.Revision, RevisionAfter: newRevision,
			SnapshotID: lastSnapshot, ActorID: sc.actorID, CreatedAt: now,
		}); err != nil {
			return result{}, err
		}
		updated, err := s.deps.Store.Task(ctx, tx, task.ID)
		if err != nil {
			return result{}, err
		}
		if apiErr := s.appendTaskRevision(ctx, tx, *updated, sc.actorID, "显式重开："+reason, now); apiErr != nil {
			return result{}, apiErr
		}
		if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID(r), ActorID: sc.actorID, ObjectID: task.ID,
			Action: audit.ActionTaskReopen, Result: audit.ResultOK,
			Summary: "显式重开任务：" + reason,
		}, now); err != nil {
			return result{}, err
		}
		if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "task.reopened", task.ID,
			map[string]any{
				"task_id": task.ID, "task_revision": newRevision, "reason": reason,
				"preserved_snapshot_ids": snapshotIDs(snapshots),
			}, now); err != nil {
			return result{}, err
		}
		view, apiErr := s.taskViewOf(ctx, tx, *updated)
		if apiErr != nil {
			return result{}, apiErr
		}
		revision := updated.Revision
		return result{
			status: http.StatusOK,
			data: map[string]any{
				"task":                   view,
				"preserved_snapshot_ids": nonNilStrings(snapshotIDs(snapshots)),
			},
			revision: &revision,
		}, nil
	})
}

func snapshotIDs(in []sqlite.AcceptanceSnapshot) []string {
	out := make([]string, 0, len(in))
	for _, snap := range in {
		out = append(out, snap.ID)
	}
	return out
}

func decisionViews(in []sqlite.TaskDecision) []map[string]any {
	out := make([]map[string]any, 0, len(in))
	for _, d := range in {
		out = append(out, map[string]any{
			"id": d.ID, "action": d.Action, "reason": d.Reason,
			"revision_before": d.RevisionBefore, "revision_after": d.RevisionAfter,
			"snapshot_id": d.SnapshotID, "actor_id": d.ActorID, "created_at": d.CreatedAt,
		})
	}
	return out
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
