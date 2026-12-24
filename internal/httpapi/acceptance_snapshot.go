package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"sort"

	"github.com/yarek-huang/LuWu/internal/acceptance"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// acceptanceSnapshot is what one acceptance froze (§7.4). It is stored as
// canonical JSON next to its digest, and the row is append only, so a later
// change of a scope, a candidate or a link cannot rewrite what was agreed.
type acceptanceSnapshot struct {
	Task            snapshotTask          `json:"task"`
	AcceptanceItems []snapshotItem        `json:"acceptance_items"`
	Assignments     []snapshotAssignment  `json:"assignments"`
	CandidateSet    *snapshotCandidateSet `json:"candidate_set"`
	Materials       []snapshotMaterial    `json:"materials"`
	Evidence        []snapshotEvidence    `json:"evidence"`
	Conflicts       []snapshotConflict    `json:"conflicts"`
	// TerminalBindings, TerminalBlocks and UnknownExecutions freeze the
	// execution side of the accepted moment: which terminal showed which
	// execution and that no blocker or unverified launch was left open.
	TerminalBindings  []snapshotTerminalBinding        `json:"terminal_bindings"`
	TerminalBlocks    []acceptance.TerminalBlockRef    `json:"terminal_blocks"`
	UnknownExecutions []acceptance.UnknownExecutionRef `json:"unknown_executions"`
	Review            snapshotReview                   `json:"review"`
	Decision          snapshotDecision                 `json:"decision"`
	ReopenChain       []map[string]any                 `json:"reopen_chain"`
	Coverage          map[string]any                   `json:"coverage"`
}

type snapshotTask struct {
	ID            string `json:"id"`
	ProjectID     string `json:"project_id"`
	OwnerActorID  string `json:"owner_actor_id"`
	Title         string `json:"title"`
	Goal          string `json:"goal"`
	Revision      int64  `json:"revision"`
	ScopeRevision int64  `json:"scope_revision"`
	State         string `json:"state"`
}

type snapshotItem struct {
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

type snapshotAssignment struct {
	ID                string             `json:"id"`
	BotID             string             `json:"bot_id"`
	Required          bool               `json:"required"`
	Goal              string             `json:"goal"`
	ExpectedDelivery  string             `json:"expected_delivery"`
	Revision          int64              `json:"revision"`
	ReviewState       string             `json:"review_state"`
	CurrentDeliveryID *string            `json:"current_delivery_id"`
	Deliveries        []snapshotDelivery `json:"deliveries"`
}

type snapshotDelivery struct {
	ID              string                  `json:"id"`
	RepoID          string                  `json:"repo_id"`
	CommitAlgorithm string                  `json:"commit_algorithm"`
	CommitOID       string                  `json:"commit_oid"`
	Summary         string                  `json:"summary"`
	State           string                  `json:"state"`
	SourceRunID     *string                 `json:"source_run_id"`
	Review          *snapshotReviewDecision `json:"review"`
}

type snapshotReviewDecision struct {
	Decision           string `json:"decision"`
	ActorID            string `json:"actor_id"`
	TaskRevision       int64  `json:"task_revision"`
	AssignmentRevision int64  `json:"assignment_revision"`
	Reason             string `json:"reason"`
	CreatedAt          int64  `json:"created_at"`
}

type snapshotCandidateSet struct {
	ID           string                  `json:"id"`
	Revision     int64                   `json:"revision"`
	TaskRevision int64                   `json:"task_revision"`
	Reason       string                  `json:"reason"`
	Entries      []snapshotCandidateItem `json:"entries"`
}

type snapshotCandidateItem struct {
	RepoID                string                    `json:"repo_id"`
	CandidateID           string                    `json:"candidate_id"`
	Revision              int64                     `json:"revision"`
	CommitAlgorithm       string                    `json:"commit_algorithm"`
	CommitOID             string                    `json:"commit_oid"`
	Origin                string                    `json:"origin"`
	LocationRef           string                    `json:"location_ref"`
	IntegrationDeliveryID *string                   `json:"integration_delivery_id"`
	Sources               []snapshotCandidateSource `json:"sources"`
	Availability          []snapshotAvailability    `json:"availability_checks"`
}

type snapshotCandidateSource struct {
	DeliveryID string `json:"delivery_id"`
	Adoption   string `json:"adoption"`
	Reason     string `json:"reason"`
	ReviewRef  string `json:"review_ref"`
}

type snapshotAvailability struct {
	NodeID      string `json:"target_node_id"`
	Method      string `json:"method"`
	Result      string `json:"result"`
	Source      string `json:"source"`
	CommitOID   string `json:"commit_oid"`
	LocationRef string `json:"location_revision"`
	ProofRef    string `json:"proof_ref"`
	CheckedAt   int64  `json:"checked_at"`
}

type snapshotMaterial struct {
	MaterialID string `json:"material_id"`
	Revision   int64  `json:"material_revision"`
	Digest     string `json:"content_digest"`
}

type snapshotEvidence struct {
	ID                 string                      `json:"id"`
	SourceKind         string                      `json:"source_kind"`
	SourceRunID        *string                     `json:"source_run_id"`
	VerificationMethod string                      `json:"verification_method"`
	Result             string                      `json:"result"`
	Validity           string                      `json:"validity"`
	CheckedObjectRef   string                      `json:"checked_object_ref"`
	ConfirmedBy        string                      `json:"confirmed_by"`
	ConfirmedAt        int64                       `json:"confirmed_at"`
	ReportBlobRef      string                      `json:"report_blob_ref"`
	Commands           []string                    `json:"commands"`
	Environment        map[string]any              `json:"environment"`
	Notes              string                      `json:"notes"`
	SupersedesID       *string                     `json:"supersedes_id"`
	Items              []evidenceItemInputView     `json:"items"`
	RepoInputs         []map[string]any            `json:"repo_inputs"`
	Materials          []evidenceMaterialInputView `json:"materials"`
}

type snapshotConflict struct {
	ID           string                   `json:"id"`
	ItemID       string                   `json:"item_id"`
	ItemRevision int64                    `json:"item_revision"`
	ScopeRef     string                   `json:"scope_ref"`
	State        string                   `json:"state"`
	Members      []string                 `json:"members"`
	Reviews      []snapshotConflictReview `json:"reviews"`
}

type snapshotConflictReview struct {
	Decision      string  `json:"decision"`
	Reason        string  `json:"reason"`
	ReviewerID    string  `json:"reviewer_id"`
	ReviewedAt    int64   `json:"reviewed_at"`
	ReplacementID *string `json:"replacement_evidence_id"`
}

type snapshotReview struct {
	ReviewToken   string                    `json:"review_token"`
	Blockers      []acceptance.Blocker      `json:"blockers"`
	Items         []acceptance.ItemVerdict  `json:"item_verdicts"`
	StaleEvidence []string                  `json:"stale_evidence_ids"`
	ChangedInputs []acceptance.ChangedInput `json:"changed_inputs"`
	Sections      map[string]string         `json:"sections"`
}

type snapshotDecision struct {
	Action       string `json:"action"`
	ActorID      string `json:"actor_id"`
	Reason       string `json:"reason"`
	DecidedAt    int64  `json:"decided_at"`
	TaskRevision int64  `json:"task_revision"`
}

// buildAcceptanceSnapshot freezes the facts of the accepted moment: scope,
// candidates with their availability proof and adoption records, evidence with
// its fixed inputs and confirmer, conflict handling, the review that was shown
// and the whole decision chain.
func (s *Server) buildAcceptanceSnapshot(ctx context.Context, tx *sql.Tx, task sqlite.Task, facts acceptance.Facts, review acceptance.Review, actorID, reason string, now int64) (acceptanceSnapshot, *apiError) {
	snapshot := acceptanceSnapshot{
		Task: snapshotTask{
			ID: task.ID, ProjectID: task.ProjectID, OwnerActorID: task.OwnerActorID,
			Title: task.Title, Goal: task.Goal, Revision: task.Revision,
			ScopeRevision: task.ScopeRevision, State: "accepted",
		},
		AcceptanceItems: []snapshotItem{},
		Assignments:     []snapshotAssignment{},
		Materials:       []snapshotMaterial{},
		Evidence:        []snapshotEvidence{},
		Conflicts:       []snapshotConflict{},
		Decision: snapshotDecision{
			Action: sqlite.DecisionAccepted, ActorID: actorID, Reason: reason,
			DecidedAt: now, TaskRevision: task.Revision + 1,
		},
		Coverage: map[string]any{
			"reports_archived": true,
			"note":             "报告正文保存在本地受限 blob 目录并纳入备份；外部链接的长期可用性无法保证",
			"untested_items":   []string{},
		},
	}

	rows, err := s.deps.Store.ListAcceptanceItems(ctx, tx, task.ID)
	if err != nil {
		return snapshot, storeError(err)
	}
	keys := map[string]string{}
	for _, row := range rows {
		keys[row.ID] = row.StableKey
	}
	items, err := s.deps.Store.AcceptanceItems(ctx, tx, task.ID)
	if err != nil {
		return snapshot, storeError(err)
	}
	for _, item := range items {
		snapshot.AcceptanceItems = append(snapshot.AcceptanceItems, snapshotItem{
			ItemID: item.ItemID, StableKey: keys[item.ItemID], Revision: item.Revision,
			Text: item.Text, Required: item.Required, VerificationMethod: item.VerificationMethod,
			InputKind: item.InputKind, RequiredRepos: nonNilStrings(item.RequiredRepos),
			RequiredMaterials: nonNilStrings(item.RequiredMaterials),
		})
	}

	assignments, err := s.deps.Store.ListAssignments(ctx, tx, task.ID)
	if err != nil {
		return snapshot, storeError(err)
	}
	for _, a := range assignments {
		view := snapshotAssignment{
			ID: a.ID, BotID: a.BotID, Required: a.Required, Goal: a.Goal,
			ExpectedDelivery: a.ExpectedDelivery, Revision: a.Revision,
			ReviewState: a.ReviewState, CurrentDeliveryID: a.CurrentDeliveryID,
			Deliveries: []snapshotDelivery{},
		}
		deliveries, err := s.deps.Store.ListDeliveriesByAssignment(ctx, tx, a.ID)
		if err != nil {
			return snapshot, storeError(err)
		}
		for _, d := range deliveries {
			entry := snapshotDelivery{
				ID: d.ID, RepoID: d.RepoID, CommitAlgorithm: d.CommitAlgorithm, CommitOID: d.CommitOID,
				Summary: d.Summary, State: d.State, SourceRunID: d.SourceRunID,
			}
			latest, err := s.deps.Store.LatestDeliveryReview(ctx, tx, d.ID)
			if err != nil && !errors.Is(err, sqlite.ErrNotFound) {
				return snapshot, storeError(err)
			}
			if latest != nil {
				entry.Review = &snapshotReviewDecision{
					Decision: latest.Decision, ActorID: latest.ActorID,
					TaskRevision: latest.TaskRevision, AssignmentRevision: latest.AssignmentRevision,
					Reason: latest.Reason, CreatedAt: latest.CreatedAt,
				}
			}
			view.Deliveries = append(view.Deliveries, entry)
		}
		snapshot.Assignments = append(snapshot.Assignments, view)
	}

	set, entries, err := s.deps.Store.CurrentCandidateSet(ctx, tx, task.ID)
	switch {
	case errors.Is(err, sqlite.ErrNotFound):
	case err != nil:
		return snapshot, storeError(err)
	default:
		candidateSet := &snapshotCandidateSet{
			ID: set.ID, Revision: set.Revision, TaskRevision: set.TaskRevision,
			Reason: set.Reason, Entries: []snapshotCandidateItem{},
		}
		for _, entry := range entries {
			if entry.Candidate == nil {
				continue
			}
			item := snapshotCandidateItem{
				RepoID: entry.RepoID, CandidateID: entry.Candidate.ID,
				Revision: entry.Candidate.Revision, CommitAlgorithm: entry.Candidate.CommitAlgorithm,
				CommitOID: entry.Candidate.CommitOID, Origin: entry.Candidate.Origin,
				LocationRef:           entry.Candidate.LocationRef,
				IntegrationDeliveryID: entry.Candidate.IntegrationDeliveryID,
				Sources:               []snapshotCandidateSource{}, Availability: []snapshotAvailability{},
			}
			for _, src := range entry.Sources {
				item.Sources = append(item.Sources, snapshotCandidateSource{
					DeliveryID: src.DeliveryID, Adoption: src.Adoption,
					Reason: src.Reason, ReviewRef: src.ReviewRef,
				})
			}
			checks, apiErr := s.candidateAvailability(ctx, tx, entry.Candidate.ID)
			if apiErr != nil {
				return snapshot, apiErr
			}
			item.Availability = checks
			candidateSet.Entries = append(candidateSet.Entries, item)
		}
		snapshot.CandidateSet = candidateSet
	}

	materialIDs := make([]string, 0, len(facts.Materials))
	for materialID := range facts.Materials {
		materialIDs = append(materialIDs, materialID)
	}
	sort.Strings(materialIDs)
	// The execution side of the accepted moment: which terminal showed which
	// execution, and that nothing was left unresolved.
	snapshot.TerminalBindings = []snapshotTerminalBinding{}
	snapshot.TerminalBlocks = nonNilTerminalBlocks(facts.TerminalBlocks)
	snapshot.UnknownExecutions = nonNilUnknownExecutions(facts.UnknownExecutions)
	bindings, err := s.deps.Store.ListTerminalBindingsByTask(ctx, tx, task.ID)
	if err != nil {
		return snapshot, storeError(err)
	}
	for _, b := range bindings {
		snapshot.TerminalBindings = append(snapshot.TerminalBindings, snapshotTerminalBinding{
			SessionID: b.SessionID, RunID: b.RunID, AssignmentID: b.AssignmentID,
			TaskID: b.TaskID, NodeID: b.NodeID, ProcessAddress: b.ProcessAddress,
			BoundAt: b.BoundAt, LaunchAttemptID: b.LaunchAttemptID,
		})
	}

	for _, materialID := range materialIDs {
		material := facts.Materials[materialID]
		snapshot.Materials = append(snapshot.Materials, snapshotMaterial{
			MaterialID: materialID, Revision: material.Revision, Digest: material.Digest,
		})
	}

	evidenceList, err := s.deps.Store.ListEvidenceByTask(ctx, tx, task.ID)
	if err != nil {
		return snapshot, storeError(err)
	}
	for _, ev := range evidenceList {
		view, apiErr := s.evidenceViewOf(ctx, tx, ev)
		if apiErr != nil {
			return snapshot, apiErr
		}
		snapshot.Evidence = append(snapshot.Evidence, snapshotEvidence{
			ID: view.ID, SourceKind: view.SourceKind, SourceRunID: view.SourceRunID,
			VerificationMethod: view.VerificationMethod, Result: view.Result,
			Validity: view.Validity, CheckedObjectRef: view.CheckedObjectRef,
			ConfirmedBy: view.ConfirmedBy, ConfirmedAt: view.ConfirmedAt,
			ReportBlobRef: view.ReportBlobRef, Commands: view.Commands,
			Environment: view.Environment, Notes: view.Notes, SupersedesID: view.SupersedesID,
			Items: view.Items, RepoInputs: view.RepoInputs, Materials: view.Materials,
		})
	}

	conflicts, err := s.deps.Store.ListEvidenceConflictsByTask(ctx, tx, task.ID)
	if err != nil {
		return snapshot, storeError(err)
	}
	for _, c := range conflicts {
		members, err := s.deps.Store.EvidenceConflictMembers(ctx, tx, c.ID)
		if err != nil {
			return snapshot, storeError(err)
		}
		reviews, err := s.deps.Store.EvidenceConflictReviews(ctx, tx, c.ID)
		if err != nil {
			return snapshot, storeError(err)
		}
		entry := snapshotConflict{
			ID: c.ID, ItemID: c.ItemID, ItemRevision: c.ItemRevision, ScopeRef: c.ScopeRef,
			State: c.State, Members: members, Reviews: []snapshotConflictReview{},
		}
		for _, r := range reviews {
			entry.Reviews = append(entry.Reviews, snapshotConflictReview{
				Decision: r.Decision, Reason: r.Reason, ReviewerID: r.ReviewerID,
				ReviewedAt: r.ReviewedAt, ReplacementID: r.ReplacementID,
			})
		}
		snapshot.Conflicts = append(snapshot.Conflicts, entry)
	}

	decisions, err := s.deps.Store.TaskDecisions(ctx, tx, task.ID)
	if err != nil {
		return snapshot, storeError(err)
	}
	snapshot.ReopenChain = decisionViews(decisions)

	snapshot.Review = snapshotReview{
		ReviewToken: review.ReviewToken, Blockers: review.Blockers, Items: review.Items,
		StaleEvidence: nonNilStrings(review.StaleEvidence), ChangedInputs: review.ChangedInputs,
		Sections: review.Sections,
	}
	// The accepting decision is part of the decision chain of the snapshot.
	snapshot.ReopenChain = append(snapshot.ReopenChain, map[string]any{
		"action": sqlite.DecisionAccepted, "reason": reason, "actor_id": actorID,
		"revision_before": task.Revision, "revision_after": task.Revision + 1,
		"created_at": now, "snapshot_pending": true,
	})
	return snapshot, nil
}

// candidateAvailability lists the availability checks recorded for one
// candidate, newest first, so the snapshot shows what proved the object exists.
func (s *Server) candidateAvailability(ctx context.Context, q sqlite.Querier, candidateID string) ([]snapshotAvailability, *apiError) {
	rows, err := q.QueryContext(ctx,
		`SELECT target_node_id, method, result, source, commit_oid, location_revision, proof_ref, checked_at
		   FROM availability_checks WHERE candidate_id = ? ORDER BY checked_at DESC, rowid DESC`,
		candidateID)
	if err != nil {
		return nil, storeError(err)
	}
	defer rows.Close()
	out := []snapshotAvailability{}
	for rows.Next() {
		var a snapshotAvailability
		if err := rows.Scan(&a.NodeID, &a.Method, &a.Result, &a.Source, &a.CommitOID,
			&a.LocationRef, &a.ProofRef, &a.CheckedAt); err != nil {
			return nil, storeError(err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, storeError(err)
	}
	return out, nil
}

// snapshotTerminalBinding is one frozen binding of a terminal to an execution.
type snapshotTerminalBinding struct {
	SessionID       string `json:"session_id"`
	RunID           string `json:"run_id"`
	AssignmentID    string `json:"assignment_id"`
	TaskID          string `json:"task_id"`
	NodeID          string `json:"node_id"`
	ProcessAddress  string `json:"process_address"`
	LaunchAttemptID string `json:"launch_attempt_id"`
	BoundAt         int64  `json:"bound_at"`
}

// nonNilTerminalBlocks renders an empty execution section as an empty list
// rather than null: "no unresolved blocker" is a positive statement.
func nonNilTerminalBlocks(in []acceptance.TerminalBlockRef) []acceptance.TerminalBlockRef {
	if in == nil {
		return []acceptance.TerminalBlockRef{}
	}
	return in
}

// nonNilUnknownExecutions renders "no unverified launch" as an empty list.
func nonNilUnknownExecutions(in []acceptance.UnknownExecutionRef) []acceptance.UnknownExecutionRef {
	if in == nil {
		return []acceptance.UnknownExecutionRef{}
	}
	return in
}
