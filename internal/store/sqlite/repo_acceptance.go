package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// RepoCandidate is one final candidate of one logical repository inside a task
// (§7.2). Rows are immutable history: a new candidate is a new revision.
type RepoCandidate struct {
	ID                    string
	TaskID                string
	ProjectID             string
	RepoID                string
	Revision              int64
	CommitAlgorithm       string
	CommitOID             string
	Origin                string
	ActorID               string
	LocationRef           string
	IntegrationDeliveryID *string
	ReviewDue             bool
	ReviewNote            string
	CreatedAt             int64
}

// Candidate origins (§7.2): a direct delivery, a human integration recorded by
// the operator, or an integration produced by a bot assignment.
const (
	OriginDirectDelivery    = "direct_delivery"
	OriginManualIntegration = "manual_integration"
	OriginBotIntegration    = "bot_integration"
)

// CandidateSource records which delivery a candidate was taken from and how
// much of it was adopted.
type CandidateSource struct {
	ID          string
	CandidateID string
	TaskID      string
	RepoID      string
	DeliveryID  string
	Adoption    string
	Reason      string
	ReviewRef   string
	CreatedAt   int64
}

// Adoption of one source delivery inside an integration candidate.
const (
	AdoptionFull    = "full"
	AdoptionPartial = "partial"
)

// CandidateSet is one revision of a task's final candidate list.
type CandidateSet struct {
	ID           string
	TaskID       string
	Revision     int64
	ActorID      string
	TaskRevision int64
	Reason       string
	CreatedAt    int64
}

// CandidateEntry is one repository's candidate inside a candidate set.
type CandidateEntry struct {
	SetID       string
	TaskID      string
	RepoID      string
	CandidateID string
	Candidate   *RepoCandidate
	Sources     []CandidateSource
}

// Evidence is one reviewable record: what was verified, against which fixed
// inputs, with which result. Only its validity projection may change.
type Evidence struct {
	ID                 string
	TaskID             string
	ProjectID          string
	SourceRunID        *string
	SourceKind         string
	VerificationMethod string
	CheckedObjectRef   string
	ConfirmedBy        string
	ConfirmedAt        int64
	Result             string
	Validity           string
	ReportBlobRef      string
	CommandsJSON       string
	EnvironmentJSON    string
	Notes              string
	SupersedesID       *string
	CreatedBy          string
	CreatedAt          int64
}

// EvidenceResult, validity and source vocabulary.
const (
	EvidencePass       = "pass"
	EvidenceFail       = "fail"
	EvidenceIncomplete = "incomplete"

	ValidityCurrent    = "current"
	ValidityStale      = "stale"
	ValidityUnverified = "unverified"

	SourceAutomationRun  = "automation_run"
	SourceHumanExecution = "human_execution"
	SourceHumanReview    = "human_review"
	SourceMixed          = "mixed"

	MethodAutomatedTest = "automated_test"
	MethodManualTest    = "manual_test"
	MethodManualReview  = "manual_review"
	MethodMixed         = "mixed"
)

// EvidenceRepoInput is one repository input of an evidence record.
type EvidenceRepoInput struct {
	EvidenceID          string
	TaskID              string
	RepoID              string
	ProjectID           string
	DeliveryID          *string
	CandidateID         *string
	CommitAlgorithm     string
	CommitOID           string
	TargetNodeID        *string
	AvailabilityCheckID *string
	Pinned              bool
	Note                string
}

// EvidenceItemInput names the acceptance item revision an evidence record
// answers.
type EvidenceItemInput struct {
	EvidenceID   string
	ItemID       string
	ItemRevision int64
	TaskID       string
}

// EvidenceMaterialInput is one fixed material version a review depended on.
type EvidenceMaterialInput struct {
	EvidenceID       string
	MaterialID       string
	MaterialRevision int64
	ProjectID        string
	ContentDigest    string
}

// EvidenceConflict is one unresolved (or resolved) contradiction between
// results for the same item, inputs and verification scope.
type EvidenceConflict struct {
	ID           string
	TaskID       string
	ItemID       string
	ItemRevision int64
	ScopeRef     string
	State        string
	CreatedAt    int64
	ResolvedAt   *int64
}

// Conflict states and resolutions.
const (
	ConflictOpen     = "open"
	ConflictResolved = "resolved"

	DecisionSupersededByRetest = "superseded_by_retest"
	DecisionEnvironmentIssue   = "environment_issue"
	DecisionNoLongerApplicable = "report_no_longer_applicable"
)

// EvidenceConflictReview is how a human resolved a conflict.
type EvidenceConflictReview struct {
	ID            string
	ConflictID    string
	Decision      string
	Reason        string
	ReviewerID    string
	ReviewedAt    int64
	ReplacementID *string
}

// EvidenceValidityChange records one validity projection move and its cause.
type EvidenceValidityChange struct {
	ID           string
	EvidenceID   string
	FromState    string
	ToState      string
	Cause        string
	TaskRevision int64
	CreatedAt    int64
}

// AcceptanceSnapshot is the immutable record of one acceptance decision.
type AcceptanceSnapshot struct {
	ID           string
	TaskID       string
	TaskRevision int64
	SnapshotJSON string
	Digest       string
	ReviewToken  string
	ActorID      string
	AcceptedAt   int64
}

// TaskDecision is one row of the task's decision history (accepted, rejected,
// reopened, cancelled, archived).
type TaskDecision struct {
	ID             string
	TaskID         string
	Action         string
	Reason         string
	RevisionBefore int64
	RevisionAfter  int64
	SnapshotID     *string
	ActorID        string
	CreatedAt      int64
}

// Task decision actions.
const (
	DecisionAccepted  = "accepted"
	DecisionRejected  = "rejected"
	DecisionReopened  = "reopened"
	DecisionCancelled = "cancelled"
	DecisionArchived  = "archived"
)

// ---------------------------------------------------------------------------
// Candidates
// ---------------------------------------------------------------------------

// InsertRepoCandidate stores one candidate revision.
func (s *Store) InsertRepoCandidate(ctx context.Context, q Querier, c RepoCandidate) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO repo_candidates (id, task_id, project_id, repo_id, revision, commit_algorithm,
		                              commit_oid, origin, actor_id, location_ref,
		                              integration_delivery_id, review_due, review_note, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.TaskID, c.ProjectID, c.RepoID, c.Revision, c.CommitAlgorithm, c.CommitOID,
		c.Origin, c.ActorID, c.LocationRef, c.IntegrationDeliveryID, boolToInt(c.ReviewDue),
		c.ReviewNote, c.CreatedAt)
	if err != nil {
		if isConstraintError(err, "repo_candidates.task_id", "repo_candidates.repo_id",
			"repo_candidates.commit_oid", "repo_candidates.integration_delivery") {
			return fmt.Errorf("%w: candidate %s@%d rejected: %v", ErrConflict, c.RepoID, c.Revision, err)
		}
		return fmt.Errorf("sqlite: insert repo candidate: %w", err)
	}
	return nil
}

// RepoCandidate loads one candidate.
func (s *Store) RepoCandidate(ctx context.Context, q Querier, id string) (*RepoCandidate, error) {
	row := q.QueryRowContext(ctx,
		`SELECT id, task_id, project_id, repo_id, revision, commit_algorithm, commit_oid, origin,
		        actor_id, location_ref, integration_delivery_id, review_due, review_note, created_at
		   FROM repo_candidates WHERE id = ?`, id)
	c, err := scanRepoCandidate(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read repo candidate: %w", err)
	}
	return c, nil
}

// LatestCandidateForRepo returns the newest candidate revision of one logical
// repository inside a task.
func (s *Store) LatestCandidateForRepo(ctx context.Context, q Querier, taskID, repoID string) (*RepoCandidate, error) {
	row := q.QueryRowContext(ctx,
		`SELECT id, task_id, project_id, repo_id, revision, commit_algorithm, commit_oid, origin,
		        actor_id, location_ref, integration_delivery_id, review_due, review_note, created_at
		   FROM repo_candidates
		  WHERE task_id = ? AND repo_id = ?
		  ORDER BY revision DESC LIMIT 1`, taskID, repoID)
	c, err := scanRepoCandidate(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read repo candidate: %w", err)
	}
	return c, nil
}

// NextCandidateRevision returns the next revision number of a repository's
// candidate line inside a task.
func (s *Store) NextCandidateRevision(ctx context.Context, q Querier, taskID, repoID string) (int64, error) {
	var next sql.NullInt64
	if err := q.QueryRowContext(ctx,
		`SELECT MAX(revision) + 1 FROM repo_candidates WHERE task_id = ? AND repo_id = ?`,
		taskID, repoID).Scan(&next); err != nil {
		return 0, fmt.Errorf("sqlite: read next candidate revision: %w", err)
	}
	if !next.Valid {
		return 1, nil
	}
	return next.Int64, nil
}

func scanRepoCandidate(row scanner) (*RepoCandidate, error) {
	var (
		c     RepoCandidate
		integ sql.NullString
		due   int
	)
	if err := row.Scan(&c.ID, &c.TaskID, &c.ProjectID, &c.RepoID, &c.Revision, &c.CommitAlgorithm,
		&c.CommitOID, &c.Origin, &c.ActorID, &c.LocationRef, &integ, &due, &c.ReviewNote,
		&c.CreatedAt); err != nil {
		return nil, err
	}
	if integ.Valid {
		v := integ.String
		c.IntegrationDeliveryID = &v
	}
	c.ReviewDue = due == 1
	return &c, nil
}

// InsertCandidateSource binds a source delivery to a candidate.
func (s *Store) InsertCandidateSource(ctx context.Context, q Querier, src CandidateSource) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO candidate_sources (id, candidate_id, task_id, repo_id, delivery_id, adoption,
		                                reason, review_ref, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		src.ID, src.CandidateID, src.TaskID, src.RepoID, src.DeliveryID, src.Adoption,
		src.Reason, src.ReviewRef, src.CreatedAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: candidate source rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert candidate source: %w", err)
	}
	return nil
}

// CandidateSources lists the source deliveries of one candidate.
func (s *Store) CandidateSources(ctx context.Context, q Querier, candidateID string) ([]CandidateSource, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, candidate_id, task_id, repo_id, delivery_id, adoption, reason, review_ref, created_at
		   FROM candidate_sources WHERE candidate_id = ? ORDER BY created_at, id`, candidateID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list candidate sources: %w", err)
	}
	defer rows.Close()
	var out []CandidateSource
	for rows.Next() {
		var src CandidateSource
		if err := rows.Scan(&src.ID, &src.CandidateID, &src.TaskID, &src.RepoID, &src.DeliveryID,
			&src.Adoption, &src.Reason, &src.ReviewRef, &src.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	return out, rows.Err()
}

// MarkCandidatesReviewDue flags every candidate of a task whose sources name a
// delivery that is no longer the newest delivery of the changed assignment and
// repository, so a source change waits for a human re-confirmation instead of
// switching version silently (§7.2). A candidate that already includes the newest
// delivery is up to date and stays untouched.
func (s *Store) MarkCandidatesReviewDue(ctx context.Context, q Querier, taskID, assignmentID, repoID, note string) (int64, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE repo_candidates SET review_due = 1, review_note = ?
		  WHERE task_id = ? AND repo_id = ? AND review_due = 0
		    AND EXISTS (
		        SELECT 1 FROM candidate_sources src
		          JOIN deliveries d ON d.id = src.delivery_id
		         WHERE src.candidate_id = repo_candidates.id
		           AND d.assignment_id = ? AND d.repo_id = ?
		           AND d.rowid < (SELECT MAX(rowid) FROM deliveries
		                           WHERE assignment_id = ? AND repo_id = ?))`,
		note, taskID, repoID, assignmentID, repoID, assignmentID, repoID)
	if err != nil {
		return 0, fmt.Errorf("sqlite: mark candidates review due: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, nil
	}
	return n, nil
}

// InsertCandidateSet stores one revision of a task's candidate list.
func (s *Store) InsertCandidateSet(ctx context.Context, q Querier, set CandidateSet) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO candidate_sets (id, task_id, revision, actor_id, task_revision, reason, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		set.ID, set.TaskID, set.Revision, set.ActorID, set.TaskRevision, set.Reason, set.CreatedAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: candidate set %s@%d already exists", ErrConflict, set.TaskID, set.Revision)
		}
		return fmt.Errorf("sqlite: insert candidate set: %w", err)
	}
	return nil
}

// InsertCandidateEntry adds one repository's candidate to a set.
func (s *Store) InsertCandidateEntry(ctx context.Context, q Querier, e CandidateEntry) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO candidate_entries (set_id, task_id, repo_id, candidate_id) VALUES (?, ?, ?, ?)`,
		e.SetID, e.TaskID, e.RepoID, e.CandidateID)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: candidate entry rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert candidate entry: %w", err)
	}
	return nil
}

// NextCandidateSetRevision returns the next revision of a task's candidate list.
func (s *Store) NextCandidateSetRevision(ctx context.Context, q Querier, taskID string) (int64, error) {
	var next sql.NullInt64
	if err := q.QueryRowContext(ctx,
		`SELECT MAX(revision) + 1 FROM candidate_sets WHERE task_id = ?`, taskID).Scan(&next); err != nil {
		return 0, fmt.Errorf("sqlite: read next candidate set revision: %w", err)
	}
	if !next.Valid {
		return 1, nil
	}
	return next.Int64, nil
}

// CurrentCandidateSet returns the task's current candidate list with its
// entries. It returns ErrNotFound when no list has been recorded yet.
func (s *Store) CurrentCandidateSet(ctx context.Context, q Querier, taskID string) (*CandidateSet, []CandidateEntry, error) {
	var set CandidateSet
	err := q.QueryRowContext(ctx,
		`SELECT id, task_id, revision, actor_id, task_revision, reason, created_at
		   FROM candidate_sets WHERE task_id = ? ORDER BY revision DESC LIMIT 1`, taskID).
		Scan(&set.ID, &set.TaskID, &set.Revision, &set.ActorID, &set.TaskRevision, &set.Reason, &set.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, fmt.Errorf("sqlite: read candidate set: %w", err)
	}
	entries, err := s.CandidateSetEntries(ctx, q, set.ID)
	if err != nil {
		return nil, nil, err
	}
	return &set, entries, nil
}

// CandidateSetEntries lists the entries of one candidate list, newest candidate
// data included so a review can show exactly what would be verified.
func (s *Store) CandidateSetEntries(ctx context.Context, q Querier, setID string) ([]CandidateEntry, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT set_id, task_id, repo_id, candidate_id FROM candidate_entries
		  WHERE set_id = ? ORDER BY repo_id`, setID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list candidate entries: %w", err)
	}
	defer rows.Close()
	var out []CandidateEntry
	for rows.Next() {
		var e CandidateEntry
		if err := rows.Scan(&e.SetID, &e.TaskID, &e.RepoID, &e.CandidateID); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		cand, err := s.RepoCandidate(ctx, q, out[i].CandidateID)
		if err != nil {
			return nil, err
		}
		sources, err := s.CandidateSources(ctx, q, cand.ID)
		if err != nil {
			return nil, err
		}
		out[i].Candidate = cand
		out[i].Sources = sources
	}
	return out, nil
}

// SetTaskCurrentCandidateSet points the task at its current candidate list.
func (s *Store) SetTaskCurrentCandidateSet(ctx context.Context, q Querier, taskID, setID string, expectRevision, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE tasks SET current_candidate_set_id = ?, revision = revision + 1, updated_at = ?
		  WHERE id = ? AND revision = ?`, setID, now, taskID, expectRevision)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: candidate set does not belong to this task", ErrConflict)
		}
		return fmt.Errorf("sqlite: set task candidate set: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("sqlite: set task candidate set: %w", err)
	}
	if n == 0 {
		return ErrStaleRevision
	}
	return nil
}

// ---------------------------------------------------------------------------
// Evidence
// ---------------------------------------------------------------------------

// InsertEvidence stores one evidence record together with its inputs. The
// caller inserts the inputs in the same transaction.
func (s *Store) InsertEvidence(ctx context.Context, q Querier, e Evidence) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO evidence (id, task_id, project_id, source_run_id, source_kind, verification_method,
		                       checked_object_ref, confirmed_by, confirmed_at, result, validity,
		                       report_blob_ref, commands_json, environment_json, notes, supersedes_id,
		                       created_by, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ID, e.TaskID, e.ProjectID, e.SourceRunID, e.SourceKind, e.VerificationMethod,
		e.CheckedObjectRef, e.ConfirmedBy, e.ConfirmedAt, e.Result, e.Validity, e.ReportBlobRef,
		e.CommandsJSON, e.EnvironmentJSON, e.Notes, e.SupersedesID, e.CreatedBy, e.CreatedAt)
	if err != nil {
		if isConstraintError(err, "evidence.task_id", "evidence.supersedes", "evidence.result",
			"evidence.validity", "evidence.verification_method", "evidence.source_kind") {
			return fmt.Errorf("%w: evidence rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert evidence: %w", err)
	}
	return nil
}

const evidenceColumns = `id, task_id, project_id, source_run_id, source_kind, verification_method,
	       checked_object_ref, confirmed_by, confirmed_at, result, validity, report_blob_ref,
	       commands_json, environment_json, notes, supersedes_id, created_by, created_at`

func scanEvidence(row scanner) (*Evidence, error) {
	var (
		e        Evidence
		runID    sql.NullString
		supersID sql.NullString
	)
	if err := row.Scan(&e.ID, &e.TaskID, &e.ProjectID, &runID, &e.SourceKind,
		&e.VerificationMethod, &e.CheckedObjectRef, &e.ConfirmedBy, &e.ConfirmedAt, &e.Result,
		&e.Validity, &e.ReportBlobRef, &e.CommandsJSON, &e.EnvironmentJSON, &e.Notes, &supersID,
		&e.CreatedBy, &e.CreatedAt); err != nil {
		return nil, err
	}
	if runID.Valid {
		v := runID.String
		e.SourceRunID = &v
	}
	if supersID.Valid {
		v := supersID.String
		e.SupersedesID = &v
	}
	return &e, nil
}

// EvidenceByID loads one evidence record.
func (s *Store) EvidenceByID(ctx context.Context, q Querier, id string) (*Evidence, error) {
	e, err := scanEvidence(q.QueryRowContext(ctx,
		`SELECT `+evidenceColumns+` FROM evidence WHERE id = ?`, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read evidence: %w", err)
	}
	return e, nil
}

// ListEvidenceByTask returns every evidence record of a task, oldest first so a
// review reads history in the order it happened.
func (s *Store) ListEvidenceByTask(ctx context.Context, q Querier, taskID string) ([]Evidence, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT `+evidenceColumns+` FROM evidence WHERE task_id = ? ORDER BY created_at, id`, taskID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list evidence: %w", err)
	}
	defer rows.Close()
	var out []Evidence
	for rows.Next() {
		e, err := scanEvidence(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

// SetEvidenceValidity moves the validity projection of one record. The content
// columns stay untouched: the table trigger refuses anything else.
func (s *Store) SetEvidenceValidity(ctx context.Context, q Querier, evidenceID, validity string) error {
	if _, err := q.ExecContext(ctx,
		`UPDATE evidence SET validity = ? WHERE id = ?`, validity, evidenceID); err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: validity change rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: set evidence validity: %w", err)
	}
	return nil
}

// InsertEvidenceRepoInput stores one repository input of an evidence record.
func (s *Store) InsertEvidenceRepoInput(ctx context.Context, q Querier, in EvidenceRepoInput) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO evidence_repo_inputs (evidence_id, task_id, repo_id, project_id, delivery_id,
		                                   candidate_id, commit_algorithm, commit_oid, target_node_id,
		                                   availability_check_id, pinned, note)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.EvidenceID, in.TaskID, in.RepoID, in.ProjectID, in.DeliveryID, in.CandidateID,
		in.CommitAlgorithm, in.CommitOID, in.TargetNodeID, in.AvailabilityCheckID,
		boolToInt(in.Pinned), in.Note)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: evidence repository input rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert evidence repo input: %w", err)
	}
	return nil
}

// EvidenceRepoInputs lists the repository inputs of one evidence record.
func (s *Store) EvidenceRepoInputs(ctx context.Context, q Querier, evidenceID string) ([]EvidenceRepoInput, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT evidence_id, task_id, repo_id, project_id, delivery_id, candidate_id,
		        commit_algorithm, commit_oid, target_node_id, availability_check_id, pinned, note
		   FROM evidence_repo_inputs WHERE evidence_id = ? ORDER BY repo_id`, evidenceID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list evidence repo inputs: %w", err)
	}
	defer rows.Close()
	var out []EvidenceRepoInput
	for rows.Next() {
		var (
			in                       EvidenceRepoInput
			deliv, cand, node, check sql.NullString
			pinned                   int
		)
		if err := rows.Scan(&in.EvidenceID, &in.TaskID, &in.RepoID, &in.ProjectID, &deliv, &cand,
			&in.CommitAlgorithm, &in.CommitOID, &node, &check, &pinned, &in.Note); err != nil {
			return nil, err
		}
		in.DeliveryID = nullString(deliv)
		in.CandidateID = nullString(cand)
		in.TargetNodeID = nullString(node)
		in.AvailabilityCheckID = nullString(check)
		in.Pinned = pinned == 1
		out = append(out, in)
	}
	return out, rows.Err()
}

// InsertEvidenceItemInput binds an evidence record to one acceptance item
// revision.
func (s *Store) InsertEvidenceItemInput(ctx context.Context, q Querier, in EvidenceItemInput) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO evidence_item_inputs (evidence_id, item_id, item_revision, task_id)
		 VALUES (?, ?, ?, ?)`, in.EvidenceID, in.ItemID, in.ItemRevision, in.TaskID)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: evidence item input rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert evidence item input: %w", err)
	}
	return nil
}

// EvidenceItemInputs lists the acceptance item revisions an evidence answers.
func (s *Store) EvidenceItemInputs(ctx context.Context, q Querier, evidenceID string) ([]EvidenceItemInput, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT evidence_id, item_id, item_revision, task_id FROM evidence_item_inputs
		  WHERE evidence_id = ? ORDER BY item_id`, evidenceID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list evidence item inputs: %w", err)
	}
	defer rows.Close()
	var out []EvidenceItemInput
	for rows.Next() {
		var in EvidenceItemInput
		if err := rows.Scan(&in.EvidenceID, &in.ItemID, &in.ItemRevision, &in.TaskID); err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

// InsertEvidenceMaterialInput binds an evidence record to one fixed material
// version.
func (s *Store) InsertEvidenceMaterialInput(ctx context.Context, q Querier, in EvidenceMaterialInput) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO evidence_material_inputs (evidence_id, material_id, material_revision,
		                                       project_id, content_digest)
		 VALUES (?, ?, ?, ?, ?)`,
		in.EvidenceID, in.MaterialID, in.MaterialRevision, in.ProjectID, in.ContentDigest)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: evidence material input rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert evidence material input: %w", err)
	}
	return nil
}

// EvidenceMaterialInputs lists the material versions an evidence depended on.
func (s *Store) EvidenceMaterialInputs(ctx context.Context, q Querier, evidenceID string) ([]EvidenceMaterialInput, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT evidence_id, material_id, material_revision, project_id, content_digest
		   FROM evidence_material_inputs WHERE evidence_id = ? ORDER BY material_id`, evidenceID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list evidence material inputs: %w", err)
	}
	defer rows.Close()
	var out []EvidenceMaterialInput
	for rows.Next() {
		var in EvidenceMaterialInput
		if err := rows.Scan(&in.EvidenceID, &in.MaterialID, &in.MaterialRevision, &in.ProjectID,
			&in.ContentDigest); err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

// InsertEvidenceValidityChange appends one entry of the validity cause history.
func (s *Store) InsertEvidenceValidityChange(ctx context.Context, q Querier, c EvidenceValidityChange) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO evidence_validity_changes (id, evidence_id, from_state, to_state, cause,
		                                        task_revision, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.EvidenceID, c.FromState, c.ToState, c.Cause, c.TaskRevision, c.CreatedAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: validity change rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert validity change: %w", err)
	}
	return nil
}

// ValidityChanges lists the validity cause history of one evidence record.
func (s *Store) ValidityChanges(ctx context.Context, q Querier, evidenceID string) ([]EvidenceValidityChange, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, evidence_id, from_state, to_state, cause, task_revision, created_at
		   FROM evidence_validity_changes WHERE evidence_id = ? ORDER BY created_at, id`, evidenceID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list validity changes: %w", err)
	}
	defer rows.Close()
	var out []EvidenceValidityChange
	for rows.Next() {
		var c EvidenceValidityChange
		if err := rows.Scan(&c.ID, &c.EvidenceID, &c.FromState, &c.ToState, &c.Cause,
			&c.TaskRevision, &c.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Conflicts
// ---------------------------------------------------------------------------

// InsertEvidenceConflict opens one conflict for an item revision and scope.
func (s *Store) InsertEvidenceConflict(ctx context.Context, q Querier, c EvidenceConflict) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO evidence_conflicts (id, task_id, item_id, item_revision, scope_ref, state,
		                                 created_at, resolved_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.TaskID, c.ItemID, c.ItemRevision, c.ScopeRef, c.State, c.CreatedAt, c.ResolvedAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: conflict rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert evidence conflict: %w", err)
	}
	return nil
}

// EvidenceConflictByID loads one conflict.
func (s *Store) EvidenceConflictByID(ctx context.Context, q Querier, id string) (*EvidenceConflict, error) {
	var (
		c          EvidenceConflict
		resolvedAt sql.NullInt64
	)
	err := q.QueryRowContext(ctx,
		`SELECT id, task_id, item_id, item_revision, scope_ref, state, created_at, resolved_at
		   FROM evidence_conflicts WHERE id = ?`, id).
		Scan(&c.ID, &c.TaskID, &c.ItemID, &c.ItemRevision, &c.ScopeRef, &c.State, &c.CreatedAt, &resolvedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read evidence conflict: %w", err)
	}
	if resolvedAt.Valid {
		v := resolvedAt.Int64
		c.ResolvedAt = &v
	}
	return &c, nil
}

// OpenEvidenceConflict finds the open conflict of one item revision and scope.
func (s *Store) OpenEvidenceConflict(ctx context.Context, q Querier, itemID string, itemRevision int64, scopeRef string) (*EvidenceConflict, error) {
	var c EvidenceConflict
	err := q.QueryRowContext(ctx,
		`SELECT id, task_id, item_id, item_revision, scope_ref, state, created_at
		   FROM evidence_conflicts
		  WHERE item_id = ? AND item_revision = ? AND scope_ref = ? AND state = ?`,
		itemID, itemRevision, scopeRef, ConflictOpen).
		Scan(&c.ID, &c.TaskID, &c.ItemID, &c.ItemRevision, &c.ScopeRef, &c.State, &c.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read open conflict: %w", err)
	}
	return &c, nil
}

// ListEvidenceConflictsByTask returns every conflict of a task, oldest first.
func (s *Store) ListEvidenceConflictsByTask(ctx context.Context, q Querier, taskID string) ([]EvidenceConflict, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, task_id, item_id, item_revision, scope_ref, state, created_at, resolved_at
		   FROM evidence_conflicts WHERE task_id = ? ORDER BY created_at, id`, taskID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list evidence conflicts: %w", err)
	}
	defer rows.Close()
	var out []EvidenceConflict
	for rows.Next() {
		var (
			c          EvidenceConflict
			resolvedAt sql.NullInt64
		)
		if err := rows.Scan(&c.ID, &c.TaskID, &c.ItemID, &c.ItemRevision, &c.ScopeRef, &c.State,
			&c.CreatedAt, &resolvedAt); err != nil {
			return nil, err
		}
		if resolvedAt.Valid {
			v := resolvedAt.Int64
			c.ResolvedAt = &v
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// InsertEvidenceConflictMember adds one evidence record to a conflict.
func (s *Store) InsertEvidenceConflictMember(ctx context.Context, q Querier, conflictID, evidenceID string, now int64) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO evidence_conflict_members (conflict_id, evidence_id, added_at) VALUES (?, ?, ?)`,
		conflictID, evidenceID, now)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: conflict member rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert conflict member: %w", err)
	}
	return nil
}

// EvidenceConflictMembers lists the evidence records of one conflict.
func (s *Store) EvidenceConflictMembers(ctx context.Context, q Querier, conflictID string) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT evidence_id FROM evidence_conflict_members WHERE conflict_id = ? ORDER BY added_at, evidence_id`,
		conflictID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list conflict members: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// InsertEvidenceConflictReview appends the human resolution of a conflict and
// closes it. Both happen in the same transaction.
func (s *Store) InsertEvidenceConflictReview(ctx context.Context, q Querier, r EvidenceConflictReview) error {
	if _, err := q.ExecContext(ctx,
		`INSERT INTO evidence_conflict_reviews (id, conflict_id, decision, reason, reviewer_id,
		                                        reviewed_at, replacement_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.ConflictID, r.Decision, r.Reason, r.ReviewerID, r.ReviewedAt, r.ReplacementID); err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: conflict review rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert conflict review: %w", err)
	}
	res, err := q.ExecContext(ctx,
		`UPDATE evidence_conflicts SET state = ?, resolved_at = ? WHERE id = ? AND state = ?`,
		ConflictResolved, r.ReviewedAt, r.ConflictID, ConflictOpen)
	if err != nil {
		return fmt.Errorf("sqlite: resolve conflict: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("sqlite: resolve conflict: %w", err)
	}
	if n == 0 {
		return ErrConflict
	}
	return nil
}

// EvidenceConflictReviews lists the reviews of one conflict, oldest first.
func (s *Store) EvidenceConflictReviews(ctx context.Context, q Querier, conflictID string) ([]EvidenceConflictReview, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, conflict_id, decision, reason, reviewer_id, reviewed_at, replacement_id
		   FROM evidence_conflict_reviews WHERE conflict_id = ? ORDER BY reviewed_at, id`, conflictID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list conflict reviews: %w", err)
	}
	defer rows.Close()
	var out []EvidenceConflictReview
	for rows.Next() {
		var (
			r      EvidenceConflictReview
			replID sql.NullString
		)
		if err := rows.Scan(&r.ID, &r.ConflictID, &r.Decision, &r.Reason, &r.ReviewerID,
			&r.ReviewedAt, &replID); err != nil {
			return nil, err
		}
		r.ReplacementID = nullString(replID)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Acceptance snapshots and decisions
// ---------------------------------------------------------------------------

// InsertAcceptanceSnapshot stores the immutable record of one acceptance.
func (s *Store) InsertAcceptanceSnapshot(ctx context.Context, q Querier, snap AcceptanceSnapshot) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO acceptance_snapshots (id, task_id, task_revision, snapshot_json, digest,
		                                   review_token, actor_id, accepted_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		snap.ID, snap.TaskID, snap.TaskRevision, snap.SnapshotJSON, snap.Digest, snap.ReviewToken,
		snap.ActorID, snap.AcceptedAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: acceptance snapshot rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert acceptance snapshot: %w", err)
	}
	return nil
}

// AcceptanceSnapshotByID loads one acceptance snapshot.
func (s *Store) AcceptanceSnapshotByID(ctx context.Context, q Querier, id string) (*AcceptanceSnapshot, error) {
	var snap AcceptanceSnapshot
	err := q.QueryRowContext(ctx,
		`SELECT id, task_id, task_revision, snapshot_json, digest, review_token, actor_id, accepted_at
		   FROM acceptance_snapshots WHERE id = ?`, id).
		Scan(&snap.ID, &snap.TaskID, &snap.TaskRevision, &snap.SnapshotJSON, &snap.Digest,
			&snap.ReviewToken, &snap.ActorID, &snap.AcceptedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read acceptance snapshot: %w", err)
	}
	return &snap, nil
}

// AcceptanceSnapshots lists every snapshot of a task, oldest first. A reopen
// keeps them all (§7.4).
func (s *Store) AcceptanceSnapshots(ctx context.Context, q Querier, taskID string) ([]AcceptanceSnapshot, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, task_id, task_revision, snapshot_json, digest, review_token, actor_id, accepted_at
		   FROM acceptance_snapshots WHERE task_id = ? ORDER BY task_revision`, taskID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list acceptance snapshots: %w", err)
	}
	defer rows.Close()
	var out []AcceptanceSnapshot
	for rows.Next() {
		var snap AcceptanceSnapshot
		if err := rows.Scan(&snap.ID, &snap.TaskID, &snap.TaskRevision, &snap.SnapshotJSON,
			&snap.Digest, &snap.ReviewToken, &snap.ActorID, &snap.AcceptedAt); err != nil {
			return nil, err
		}
		out = append(out, snap)
	}
	return out, rows.Err()
}

// InsertTaskDecision appends one row of the task's decision history.
func (s *Store) InsertTaskDecision(ctx context.Context, q Querier, d TaskDecision) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO task_decisions (id, task_id, action, reason, revision_before, revision_after,
		                             snapshot_id, actor_id, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.TaskID, d.Action, d.Reason, d.RevisionBefore, d.RevisionAfter, d.SnapshotID,
		d.ActorID, d.CreatedAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: task decision rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert task decision: %w", err)
	}
	return nil
}

// TaskDecisions lists the decision history of a task, oldest first.
func (s *Store) TaskDecisions(ctx context.Context, q Querier, taskID string) ([]TaskDecision, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, task_id, action, reason, revision_before, revision_after, snapshot_id,
		        actor_id, created_at
		   FROM task_decisions WHERE task_id = ? ORDER BY created_at, id`, taskID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list task decisions: %w", err)
	}
	defer rows.Close()
	var out []TaskDecision
	for rows.Next() {
		var (
			d  TaskDecision
			sn sql.NullString
		)
		if err := rows.Scan(&d.ID, &d.TaskID, &d.Action, &d.Reason, &d.RevisionBefore,
			&d.RevisionAfter, &sn, &d.ActorID, &d.CreatedAt); err != nil {
			return nil, err
		}
		d.SnapshotID = nullString(sn)
		out = append(out, d)
	}
	return out, rows.Err()
}

// AcceptanceCheckByID loads one availability check, used to verify that an
// evidence input really rests on a node observation.
func (s *Store) AcceptanceCheckByID(ctx context.Context, q Querier, id string) (*AvailabilityCheck, error) {
	var (
		c     AvailabilityCheck
		deliv sql.NullString
		cand  sql.NullString
	)
	err := q.QueryRowContext(ctx,
		`SELECT id, delivery_id, candidate_id, target_node_id, commit_algorithm, commit_oid,
		        location_revision, method, result, source, proof_ref, recorded_by, checked_at
		   FROM availability_checks WHERE id = ?`, id).
		Scan(&c.ID, &deliv, &cand, &c.TargetNodeID, &c.CommitAlgorithm, &c.CommitOID,
			&c.LocationRevision, &c.Method, &c.Result, &c.Source, &c.ProofRef, &c.RecordedBy, &c.CheckedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read availability check: %w", err)
	}
	c.DeliveryID = nullString(deliv)
	c.CandidateID = nullString(cand)
	return &c, nil
}

func nullString(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	s := v.String
	return &s
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
