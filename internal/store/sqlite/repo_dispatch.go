package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Run phases of the control service (§5.1). They are the progress the control
// service knows about, never a process fact.
const (
	RunPhaseReserved           = "reserved"
	RunPhasePreparing          = "preparing"
	RunPhasePrepared           = "prepared"
	RunPhaseSendClaimed        = "send_claimed"
	RunPhaseAcknowledged       = "acknowledged"
	RunPhasePreparationBlocked = "preparation_blocked"
	RunPhaseLaunchUnknown      = "launch_unknown"
	RunPhaseReconciling        = "reconciling"
	RunPhaseStopPending        = "stop_pending"
	RunPhaseEnded              = "ended"
)

// Launch attempt outcomes. `claimed` means the single send claim is recorded;
// it never means the program failed to start.
const (
	AttemptClaimed      = "claimed"
	AttemptAcknowledged = "acknowledged"
	AttemptUnknown      = "unknown"
)

// Worktree states.
const (
	WorktreePreparing          = "preparing"
	WorktreePrepared           = "prepared"
	WorktreePreparationBlocked = "preparation_blocked"
	WorktreeKept               = "kept"
)

// Reconciliation conclusions and actions.
const (
	ReconcileConclusionNotStarted = "not_started"
	ReconcileConclusionEnded      = "ended"
	ReconcileConclusionUnknown    = "unknown"
	ReconcileConclusionAssociated = "associated"
)

// Dispatch task decision actions.
const (
	DispatchDecisionCancel  = "cancel"
	DispatchDecisionReopen  = "reopen"
	DispatchDecisionArchive = "archive"
)

// Stop intent actions and states.
const (
	StopInterrupt = "interrupt"
	StopTerminate = "terminate"

	StopStateRequested = "requested"
	StopStatePending   = "pending"
	StopStateConfirmed = "confirmed"
)

// Run is one actual attempt of one assignment. Everything it was started with
// is frozen in its rows; a retry creates another run.
type Run struct {
	ID                string
	ProjectID         string
	TaskID            string
	AssignmentID      string
	AttemptNo         int64
	DispatchRequestID string
	InitiatorActorID  string
	BotID             string
	BotVersionID      string
	BindingID         *string
	NodeID            *string
	RepoID            *string
	BaselineAlgorithm string
	BaselineOID       string
	SnapshotID        string
	Active            bool
	Phase             string
	Isolated          bool
	ReleaseProofID    *string
	Revision          int64
	CreatedAt         int64
	UpdatedAt         int64
}

// RunSnapshot is the fixed input set a run was dispatched with.
type RunSnapshot struct {
	ID             string
	RunID          string
	SnapshotID     string
	ConfigJSON     string
	ManifestJSON   string
	RenderedDigest string
	BudgetJSON     string
	OmissionsJSON  string
	CreatedAt      int64
}

// LaunchIntent is what will be started, fixed before any node work.
type LaunchIntent struct {
	ID         string
	RunID      string
	NodeID     string
	ArgvJSON   string
	Cwd        string
	LabelsJSON string
	Keep       bool
	CreatedAt  int64
}

// LaunchAttempt is the single send claim of one intent together with the
// receipt facts, if any arrived.
type LaunchAttempt struct {
	ID             string
	IntentID       string
	RunID          string
	ClaimedAt      int64
	IdentityJSON   string
	RequestJSON    string
	SentAt         *int64
	Outcome        string
	ReceiptAddress string
	ReceiptCreated *int64
	ReceiptPid     *int64
	ReceiptJSON    string
	Detail         string
}

// Worktree is the branch and directory one attempt owns.
type Worktree struct {
	ID                string
	RunID             string
	NodeID            string
	ProjectID         string
	RepoID            string
	Branch            string
	CanonicalPath     string
	PathKey           string
	BaselineAlgorithm string
	BaselineOID       string
	HeadAlgorithm     *string
	HeadOID           *string
	State             string
	Detail            string
	CreatedAt         int64
	UpdatedAt         int64
	// HeadCheckedAt is when an inspection last observed the worktree's HEAD
	// (0013). nil means HEAD has never been re-confirmed after preparation.
	HeadCheckedAt *int64
	// CleanedAt is when a safe cleanup removed the directory (0013). nil means
	// the scene has never been cleaned and is still kept.
	CleanedAt *int64
	// CleanupDetail is the one line note of the last cleanup attempt; a refused
	// cleanup leaves its reason here without setting CleanedAt.
	CleanupDetail string
	// CleanupResultJSON is the gitops.CleanupResult of the last successful
	// cleanup, as JSON; "{}" until one happened.
	CleanupResultJSON string
}

// ReconciliationRecord is one recorded reconciliation of a run.
type ReconciliationRecord struct {
	ID              string
	RunID           string
	Action          string
	Conclusion      *string
	EvidenceSource  string
	TerminalAddress string
	Incarnation     string
	Candidates      int64
	ReasonsJSON     string
	ObservedAt      int64
	RecordedBy      *string
	RecordedAt      int64
}

// Isolation is the recorded decision to isolate an execution.
type Isolation struct {
	ID               string
	RunID            string
	Reason           string
	RiskAcknowledged bool
	RunRevision      int64
	ActorID          string
	RecordedAt       int64
}

// BotSlotRelease is the separately confirmed release of one run's bot slot.
type BotSlotRelease struct {
	ID                      string
	RunID                   string
	IsolationID             string
	Reason                  string
	BillingRiskAcknowledged bool
	ActorID                 string
	ReleasedAt              int64
}

// StopIntent is a persisted request to stop one execution. It is separate
// from whether the program actually stopped.
type StopIntent struct {
	ID          string
	RunID       string
	Action      string
	Reason      string
	State       string
	RequestedBy string
	RequestedAt int64
	Detail      string
}

// DispatchTaskDecision is one recorded dispatch-level decision about a task
// (cancel, reopen, archive). It is not the acceptance decision history: that is
// a different record with a different meaning, and it carries its own name.
type DispatchTaskDecision struct {
	ID             string
	TaskID         string
	Action         string
	Reason         string
	RevisionBefore int64
	RevisionAfter  int64
	ActorID        string
	RecordedAt     int64
}

// InsertRun stores a new run. A second active run of the same assignment is
// refused by the `one_active_run` index, not by a preceding read.
func (s *Store) InsertRun(ctx context.Context, q Querier, r Run) error {
	active := 0
	if r.Active {
		active = 1
	}
	isolated := 0
	if r.Isolated {
		isolated = 1
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO runs
		   (id, project_id, task_id, assignment_id, attempt_no, dispatch_request_id,
		    initiator_actor_id, bot_id, bot_version_id, binding_id, node_id, repo_id,
		    baseline_algorithm, baseline_oid, snapshot_id, active, phase, isolated,
		    release_proof_id, revision, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.ProjectID, r.TaskID, r.AssignmentID, r.AttemptNo, r.DispatchRequestID,
		r.InitiatorActorID, r.BotID, r.BotVersionID, r.BindingID, r.NodeID, r.RepoID,
		r.BaselineAlgorithm, r.BaselineOID, r.SnapshotID, active, r.Phase, isolated,
		r.ReleaseProofID, r.Revision, r.CreatedAt, r.UpdatedAt)
	if err != nil {
		if isConstraintError(err, "runs.assignment_id", "one_active_run") {
			return fmt.Errorf("%w: this assignment already has an active run", ErrConflict)
		}
		if isConstraintError(err) {
			return fmt.Errorf("%w: run rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert run: %w", err)
	}
	return nil
}

const runSelect = `SELECT id, project_id, task_id, assignment_id, attempt_no, dispatch_request_id,
	initiator_actor_id, bot_id, bot_version_id, binding_id, node_id, repo_id,
	baseline_algorithm, baseline_oid, snapshot_id, active, phase, isolated,
	release_proof_id, revision, created_at, updated_at FROM runs`

// Run loads one run.
func (s *Store) Run(ctx context.Context, q Querier, id string) (*Run, error) {
	r, err := scanRun(q.QueryRowContext(ctx, runSelect+` WHERE id = ?`, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read run: %w", err)
	}
	return r, nil
}

// RunByDispatchRequest finds the run reserved by one dispatch request.
func (s *Store) RunByDispatchRequest(ctx context.Context, q Querier, requestID string) (*Run, error) {
	r, err := scanRun(q.QueryRowContext(ctx, runSelect+` WHERE dispatch_request_id = ?`, requestID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read run by request: %w", err)
	}
	return r, nil
}

// ActiveRunForAssignment returns the active run of an assignment, if any.
func (s *Store) ActiveRunForAssignment(ctx context.Context, q Querier, assignmentID string) (*Run, error) {
	r, err := scanRun(q.QueryRowContext(ctx,
		runSelect+` WHERE assignment_id = ? AND active = 1`, assignmentID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read active run: %w", err)
	}
	return r, nil
}

// ListActiveRunsByTask returns every active run of a task. They are the runs a
// cancel has to record stop intents for.
func (s *Store) ListActiveRunsByTask(ctx context.Context, q Querier, taskID string) ([]Run, error) {
	rows, err := q.QueryContext(ctx,
		runSelect+` WHERE task_id = ? AND active = 1 ORDER BY created_at ASC, rowid ASC`, taskID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list active runs: %w", err)
	}
	defer rows.Close()
	return scanRuns(rows)
}

// ListRunsByAssignment returns every attempt of an assignment, oldest first.
func (s *Store) ListRunsByAssignment(ctx context.Context, q Querier, assignmentID string) ([]Run, error) {
	rows, err := q.QueryContext(ctx,
		runSelect+` WHERE assignment_id = ? ORDER BY attempt_no ASC`, assignmentID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list runs: %w", err)
	}
	defer rows.Close()
	return scanRuns(rows)
}

// CountBotSlots returns how many runs currently hold a local scheduling slot of
// one bot: active runs without a recorded slot release. Unknown, isolated and
// unconfirmed stops all still count (§3.4).
func (s *Store) CountBotSlots(ctx context.Context, q Querier, botID string) (int64, error) {
	var n int64
	err := q.QueryRowContext(ctx,
		`SELECT count(*) FROM runs r
		  WHERE r.bot_id = ? AND r.active = 1
		    AND NOT EXISTS (SELECT 1 FROM bot_slot_releases b WHERE b.run_id = r.id)`,
		botID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("sqlite: count bot slots: %w", err)
	}
	return n, nil
}

// ListRunsHoldingBotSlot returns the runs that hold a slot; they are what a
// concurrency refusal reports as the occupants.
func (s *Store) ListRunsHoldingBotSlot(ctx context.Context, q Querier, botID string) ([]Run, error) {
	rows, err := q.QueryContext(ctx,
		runSelect+` AS r
		  WHERE r.bot_id = ? AND r.active = 1
		    AND NOT EXISTS (SELECT 1 FROM bot_slot_releases b WHERE b.run_id = r.id)
		  ORDER BY r.created_at ASC, r.rowid ASC`, botID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list runs holding a bot slot: %w", err)
	}
	defer rows.Close()
	return scanRuns(rows)
}

// SetRunPhase moves a run from one phase to another as a conditional update.
// It reports ok=false when the run is no longer in the expected phase, which is
// how a cancelled or already claimed run refuses a later step.
func (s *Store) SetRunPhase(ctx context.Context, q Querier, id, from, to string, now int64) (bool, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE runs SET phase = ?, revision = revision + 1, updated_at = ? WHERE id = ? AND phase = ?`,
		to, now, id, from)
	if err != nil {
		if isConstraintError(err, "never goes back") {
			return false, fmt.Errorf("%w: %v", ErrConflict, err)
		}
		if isConstraintError(err) {
			return false, fmt.Errorf("%w: phase change rejected: %v", ErrConflict, err)
		}
		return false, fmt.Errorf("sqlite: set run phase: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// MoveRunPhaseAny moves a run to `to` from any of the phases in `from`.
func (s *Store) MoveRunPhaseAny(ctx context.Context, q Querier, id string, from []string, to string, now int64) (bool, error) {
	for _, candidate := range from {
		ok, err := s.SetRunPhase(ctx, q, id, candidate, to, now)
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

// ReleaseRun gives up the assignment qualification of a run. It requires a
// release proof: the trigger refuses the update otherwise.
func (s *Store) ReleaseRun(ctx context.Context, q Querier, id, proofID string, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE runs SET active = 0, release_proof_id = ?, phase = 'ended', revision = revision + 1,
		        updated_at = ?
		  WHERE id = ? AND active = 1`,
		proofID, now, id)
	if err != nil {
		if isConstraintError(err, "release proof") {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: release run: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrConflict
	}
	return nil
}

// MarkRunIsolated records the isolation flag. It never touches active, the
// release proof or the bot slot.
func (s *Store) MarkRunIsolated(ctx context.Context, q Querier, id string, expectRevision, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE runs SET isolated = 1, revision = revision + 1, updated_at = ?
		  WHERE id = ? AND revision = ? AND isolated = 0 AND active = 1`,
		now, id, expectRevision)
	if err != nil {
		return fmt.Errorf("sqlite: isolate run: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrConflict
	}
	return nil
}

// InsertRunSnapshot freezes the input set of one run.
func (s *Store) InsertRunSnapshot(ctx context.Context, q Querier, snap RunSnapshot) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO run_snapshots
		   (id, run_id, snapshot_id, config_json, manifest_json, rendered_digest,
		    budget_json, omissions_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		snap.ID, snap.RunID, snap.SnapshotID, snap.ConfigJSON, snap.ManifestJSON,
		snap.RenderedDigest, snap.BudgetJSON, snap.OmissionsJSON, snap.CreatedAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: run snapshot rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert run snapshot: %w", err)
	}
	return nil
}

// RunSnapshot loads the fixed input set of a run.
func (s *Store) RunSnapshot(ctx context.Context, q Querier, runID string) (*RunSnapshot, error) {
	var snap RunSnapshot
	err := q.QueryRowContext(ctx,
		`SELECT id, run_id, snapshot_id, config_json, manifest_json, rendered_digest,
		        budget_json, omissions_json, created_at
		   FROM run_snapshots WHERE run_id = ?`, runID).
		Scan(&snap.ID, &snap.RunID, &snap.SnapshotID, &snap.ConfigJSON, &snap.ManifestJSON,
			&snap.RenderedDigest, &snap.BudgetJSON, &snap.OmissionsJSON, &snap.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read run snapshot: %w", err)
	}
	return &snap, nil
}

// InsertLaunchIntent stores what one run will start.
func (s *Store) InsertLaunchIntent(ctx context.Context, q Querier, in LaunchIntent) error {
	keep := 0
	if in.Keep {
		keep = 1
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO launch_intents (id, run_id, node_id, argv_json, cwd, labels_json, keep, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		in.ID, in.RunID, in.NodeID, in.ArgvJSON, in.Cwd, in.LabelsJSON, keep, in.CreatedAt)
	if err != nil {
		if isConstraintError(err, "keep") {
			return fmt.Errorf("%w: the first release starts with keep=false only", ErrConflict)
		}
		if isConstraintError(err) {
			return fmt.Errorf("%w: launch intent rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert launch intent: %w", err)
	}
	return nil
}

// LaunchIntentForRun loads the intent of one run.
func (s *Store) LaunchIntentForRun(ctx context.Context, q Querier, runID string) (*LaunchIntent, error) {
	var in LaunchIntent
	var keep int
	err := q.QueryRowContext(ctx,
		`SELECT id, run_id, node_id, argv_json, cwd, labels_json, keep, created_at
		   FROM launch_intents WHERE run_id = ?`, runID).
		Scan(&in.ID, &in.RunID, &in.NodeID, &in.ArgvJSON, &in.Cwd, &in.LabelsJSON, &keep, &in.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read launch intent: %w", err)
	}
	in.Keep = keep == 1
	return &in, nil
}

// InsertLaunchAttempt records the single send claim. A second attempt for the
// same intent is refused by UNIQUE(intent_id).
func (s *Store) InsertLaunchAttempt(ctx context.Context, q Querier, a LaunchAttempt) error {
	sent := sql.NullInt64{}
	if a.SentAt != nil {
		sent = sql.NullInt64{Int64: *a.SentAt, Valid: true}
	}
	created := sql.NullInt64{}
	if a.ReceiptCreated != nil {
		created = sql.NullInt64{Int64: *a.ReceiptCreated, Valid: true}
	}
	pid := sql.NullInt64{}
	if a.ReceiptPid != nil {
		pid = sql.NullInt64{Int64: *a.ReceiptPid, Valid: true}
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO launch_attempts
		   (id, intent_id, run_id, claimed_at, identity_json, request_json, sent_at, outcome,
		    receipt_address, receipt_created, receipt_pid, receipt_json, detail)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.IntentID, a.RunID, a.ClaimedAt, a.IdentityJSON, a.RequestJSON, sent, a.Outcome,
		a.ReceiptAddress, created, pid, a.ReceiptJSON, a.Detail)
	if err != nil {
		if isConstraintError(err, "launch_attempts.intent_id") {
			return fmt.Errorf("%w: the send claim of this run is already recorded", ErrConflict)
		}
		if isConstraintError(err) {
			return fmt.Errorf("%w: launch attempt rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert launch attempt: %w", err)
	}
	return nil
}

// LaunchAttemptForRun loads the send claim of one run.
func (s *Store) LaunchAttemptForRun(ctx context.Context, q Querier, runID string) (*LaunchAttempt, error) {
	var a LaunchAttempt
	var sent, created, pid sql.NullInt64
	err := q.QueryRowContext(ctx,
		`SELECT id, intent_id, run_id, claimed_at, identity_json, request_json, sent_at, outcome,
		        receipt_address, receipt_created, receipt_pid, receipt_json, detail
		   FROM launch_attempts WHERE run_id = ?`, runID).
		Scan(&a.ID, &a.IntentID, &a.RunID, &a.ClaimedAt, &a.IdentityJSON, &a.RequestJSON, &sent,
			&a.Outcome, &a.ReceiptAddress, &created, &pid, &a.ReceiptJSON, &a.Detail)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read launch attempt: %w", err)
	}
	if sent.Valid {
		v := sent.Int64
		a.SentAt = &v
	}
	if created.Valid {
		v := created.Int64
		a.ReceiptCreated = &v
	}
	if pid.Valid {
		v := pid.Int64
		a.ReceiptPid = &v
	}
	return &a, nil
}

// RecordSendTime stores when the send actually left the control service.
func (s *Store) RecordSendTime(ctx context.Context, q Querier, attemptID string, sentAt int64) error {
	_, err := q.ExecContext(ctx,
		`UPDATE launch_attempts SET sent_at = ? WHERE id = ? AND sent_at IS NULL`, sentAt, attemptID)
	if err != nil {
		return fmt.Errorf("sqlite: record send time: %w", err)
	}
	return nil
}

// ResolveLaunchAttempt records the outcome of one send: acknowledged with a
// receipt, or unknown. The outcome never goes back to claimed.
func (s *Store) ResolveLaunchAttempt(ctx context.Context, q Querier, attemptID, outcome, address string,
	created, pid *int64, receiptJSON, detail string) error {
	var createdVal, pidVal sql.NullInt64
	if created != nil {
		createdVal = sql.NullInt64{Int64: *created, Valid: true}
	}
	if pid != nil {
		pidVal = sql.NullInt64{Int64: *pid, Valid: true}
	}
	res, err := q.ExecContext(ctx,
		`UPDATE launch_attempts
		    SET outcome = ?, receipt_address = ?, receipt_created = ?, receipt_pid = ?,
		        receipt_json = ?, detail = ?
		  WHERE id = ? AND outcome = 'claimed'`,
		outcome, address, createdVal, pidVal, receiptJSON, detail, attemptID)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: launch outcome rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: resolve launch attempt: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrConflict
	}
	return nil
}

// InsertWorktree records the branch and directory one attempt owns.
func (s *Store) InsertWorktree(ctx context.Context, q Querier, w Worktree) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO worktrees
		   (id, run_id, node_id, project_id, repo_id, branch, canonical_path, path_key,
		    baseline_algorithm, baseline_oid, head_algorithm, head_oid, state, detail,
		    created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		w.ID, w.RunID, w.NodeID, w.ProjectID, w.RepoID, w.Branch, w.CanonicalPath, w.PathKey,
		w.BaselineAlgorithm, w.BaselineOID, w.HeadAlgorithm, w.HeadOID, w.State, w.Detail,
		w.CreatedAt, w.UpdatedAt)
	if err != nil {
		if isConstraintError(err, "worktrees.node_id", "worktrees.path_key") {
			return fmt.Errorf("%w: this directory is already a worktree of another attempt", ErrConflict)
		}
		if isConstraintError(err) {
			return fmt.Errorf("%w: worktree rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert worktree: %w", err)
	}
	return nil
}

const worktreeSelect = `SELECT id, run_id, node_id, project_id, repo_id, branch, canonical_path, path_key,
	        baseline_algorithm, baseline_oid, head_algorithm, head_oid, state, detail,
	        created_at, updated_at, head_checked_at, cleaned_at, cleanup_detail,
	        cleanup_result_json
	   FROM worktrees`

// WorktreeForRun loads the worktree of one run.
func (s *Store) WorktreeForRun(ctx context.Context, q Querier, runID string) (*Worktree, error) {
	return s.worktreeWhere(ctx, q, ` WHERE run_id = ?`, runID)
}

// WorktreeByRunForUpdate loads the worktree of one run inside the caller's
// write transaction. SQLite serializes writers, so the read is already the
// latest committed row; the name states the intent at the call site.
func (s *Store) WorktreeByRunForUpdate(ctx context.Context, q Querier, runID string) (*Worktree, error) {
	return s.worktreeWhere(ctx, q, ` WHERE run_id = ?`, runID)
}

func (s *Store) worktreeWhere(ctx context.Context, q Querier, where string, arg any) (*Worktree, error) {
	var w Worktree
	var headAlgo, headOID sql.NullString
	var headChecked, cleaned sql.NullInt64
	err := q.QueryRowContext(ctx, worktreeSelect+where, arg).
		Scan(&w.ID, &w.RunID, &w.NodeID, &w.ProjectID, &w.RepoID, &w.Branch, &w.CanonicalPath,
			&w.PathKey, &w.BaselineAlgorithm, &w.BaselineOID, &headAlgo, &headOID, &w.State,
			&w.Detail, &w.CreatedAt, &w.UpdatedAt, &headChecked, &cleaned, &w.CleanupDetail,
			&w.CleanupResultJSON)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read worktree: %w", err)
	}
	if headAlgo.Valid {
		v := headAlgo.String
		w.HeadAlgorithm = &v
	}
	if headOID.Valid {
		v := headOID.String
		w.HeadOID = &v
	}
	if headChecked.Valid {
		v := headChecked.Int64
		w.HeadCheckedAt = &v
	}
	if cleaned.Valid {
		v := cleaned.Int64
		w.CleanedAt = &v
	}
	return &w, nil
}

// SetWorktreeHeads records the HEAD an inspection observed and when it looked.
// An empty headOID keeps the previous head value (an inspection that could not
// read HEAD is not a HEAD of zero); head_checked_at still moves. Only the
// observed head columns change: path, branch and baseline stay fixed.
func (s *Store) SetWorktreeHeads(ctx context.Context, q Querier, id, headAlgorithm, headOID string, checkedAt, now int64) error {
	var algo, oid sql.NullString
	if headOID != "" {
		algo = sql.NullString{String: headAlgorithm, Valid: true}
		oid = sql.NullString{String: headOID, Valid: true}
	}
	res, err := q.ExecContext(ctx,
		`UPDATE worktrees
		    SET head_algorithm = COALESCE(?, head_algorithm),
		        head_oid = COALESCE(?, head_oid),
		        head_checked_at = ?,
		        updated_at = ?
		  WHERE id = ?`,
		algo, oid, checkedAt, now, id)
	if err != nil {
		return fmt.Errorf("sqlite: update worktree heads: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// MarkWorktreeCleaned records that a safe cleanup removed the worktree (or
// found it already absent). It never deletes the row: the scene stays on the
// record with what the cleanup concluded. The first cleaned_at is kept; a
// repeated cleanup updates the note and the result only.
func (s *Store) MarkWorktreeCleaned(ctx context.Context, q Querier, id string, cleanedAt int64, detail, resultJSON string, now int64) error {
	if resultJSON == "" {
		resultJSON = "{}"
	}
	res, err := q.ExecContext(ctx,
		`UPDATE worktrees
		    SET cleaned_at = COALESCE(cleaned_at, ?),
		        cleanup_detail = ?,
		        cleanup_result_json = ?,
		        updated_at = ?
		  WHERE id = ?`,
		cleanedAt, detail, resultJSON, now, id)
	if err != nil {
		return fmt.Errorf("sqlite: mark worktree cleaned: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// RecordWorktreeCleanupNote records why a cleanup refused to touch the scene.
// It writes the note only: cleaned_at stays NULL, so the scene is still kept
// and a later, clean attempt is not mistaken for a repeat.
func (s *Store) RecordWorktreeCleanupNote(ctx context.Context, q Querier, id, detail string, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE worktrees SET cleanup_detail = ?, updated_at = ? WHERE id = ?`, detail, now, id)
	if err != nil {
		return fmt.Errorf("sqlite: record worktree cleanup note: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ActiveRunsForReconcile returns every active run, oldest first. They are the
// runs a restarted control service checks without being asked.
func (s *Store) ActiveRunsForReconcile(ctx context.Context, q Querier) ([]Run, error) {
	rows, err := q.QueryContext(ctx,
		runSelect+` WHERE active = 1 ORDER BY created_at ASC, rowid ASC`)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list active runs for reconcile: %w", err)
	}
	defer rows.Close()
	return scanRuns(rows)
}

// RunsAwaitingFirstInstruction returns the active runs whose launch was
// acknowledged and that still have no first-instruction delivery claim.
//
// A run with a stop intent is not waiting for its first instruction: the
// queued input is revoked, so it is left out rather than retried. An isolated
// run revoked input the same way and is left out too.
func (s *Store) RunsAwaitingFirstInstruction(ctx context.Context, q Querier) ([]Run, error) {
	rows, err := q.QueryContext(ctx,
		runSelect+` AS r
		  WHERE r.active = 1 AND r.phase = 'acknowledged' AND r.isolated = 0
		    AND EXISTS (SELECT 1 FROM launch_attempts a
		                 WHERE a.run_id = r.id AND a.outcome = 'acknowledged')
		    AND NOT EXISTS (SELECT 1 FROM run_instruction_deliveries d WHERE d.run_id = r.id)
		    AND NOT EXISTS (SELECT 1 FROM stop_intents si WHERE si.run_id = r.id)
		  ORDER BY r.created_at ASC, r.rowid ASC`)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list runs awaiting first instruction: %w", err)
	}
	defer rows.Close()
	return scanRuns(rows)
}

// SetWorktreeState records the preparation result. Path, branch and baseline
// stay fixed; only the state, the observed HEAD and the note change.
func (s *Store) SetWorktreeState(ctx context.Context, q Querier, id, state, headAlgorithm, headOID, detail string, now int64) error {
	var algo, oid sql.NullString
	if headOID != "" {
		algo = sql.NullString{String: headAlgorithm, Valid: true}
		oid = sql.NullString{String: headOID, Valid: true}
	}
	res, err := q.ExecContext(ctx,
		`UPDATE worktrees SET state = ?, head_algorithm = ?, head_oid = ?, detail = ?, updated_at = ?
		  WHERE id = ?`, state, algo, oid, detail, now, id)
	if err != nil {
		return fmt.Errorf("sqlite: update worktree: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// InsertReconciliation records one reconciliation conclusion. It is append only.
func (s *Store) InsertReconciliation(ctx context.Context, q Querier, rec ReconciliationRecord) error {
	var conclusion sql.NullString
	if rec.Conclusion != nil {
		conclusion = sql.NullString{String: *rec.Conclusion, Valid: true}
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO reconciliation_records
		   (id, run_id, action, conclusion, evidence_source, terminal_address, incarnation,
		    candidates, reasons_json, observed_at, recorded_by, recorded_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.ID, rec.RunID, rec.Action, conclusion, rec.EvidenceSource, rec.TerminalAddress,
		rec.Incarnation, rec.Candidates, rec.ReasonsJSON, rec.ObservedAt, rec.RecordedBy, rec.RecordedAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: reconciliation rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert reconciliation: %w", err)
	}
	return nil
}

// LatestReconciliation returns the newest reconciliation of a run.
func (s *Store) LatestReconciliation(ctx context.Context, q Querier, runID string) (*ReconciliationRecord, error) {
	var rec ReconciliationRecord
	var conclusion, recordedBy sql.NullString
	err := q.QueryRowContext(ctx,
		`SELECT id, run_id, action, conclusion, evidence_source, terminal_address, incarnation,
		        candidates, reasons_json, observed_at, recorded_by, recorded_at
		   FROM reconciliation_records WHERE run_id = ?
		  ORDER BY recorded_at DESC, rowid DESC LIMIT 1`, runID).
		Scan(&rec.ID, &rec.RunID, &rec.Action, &conclusion, &rec.EvidenceSource,
			&rec.TerminalAddress, &rec.Incarnation, &rec.Candidates, &rec.ReasonsJSON,
			&rec.ObservedAt, &recordedBy, &rec.RecordedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read reconciliation: %w", err)
	}
	if conclusion.Valid {
		v := conclusion.String
		rec.Conclusion = &v
	}
	if recordedBy.Valid {
		v := recordedBy.String
		rec.RecordedBy = &v
	}
	return &rec, nil
}

// InsertIsolation records the isolation decision. One isolation per run.
func (s *Store) InsertIsolation(ctx context.Context, q Querier, iso Isolation) error {
	risk := 0
	if iso.RiskAcknowledged {
		risk = 1
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO isolations (id, run_id, reason, risk_acknowledged, run_revision, actor_id, recorded_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		iso.ID, iso.RunID, iso.Reason, risk, iso.RunRevision, iso.ActorID, iso.RecordedAt)
	if err != nil {
		if isConstraintError(err, "isolations.run_id") {
			return fmt.Errorf("%w: this run is already isolated", ErrConflict)
		}
		if isConstraintError(err) {
			return fmt.Errorf("%w: isolation rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert isolation: %w", err)
	}
	return nil
}

// IsolationForRun loads the isolation record of a run.
func (s *Store) IsolationForRun(ctx context.Context, q Querier, runID string) (*Isolation, error) {
	var iso Isolation
	var risk int
	err := q.QueryRowContext(ctx,
		`SELECT id, run_id, reason, risk_acknowledged, run_revision, actor_id, recorded_at
		   FROM isolations WHERE run_id = ?`, runID).
		Scan(&iso.ID, &iso.RunID, &iso.Reason, &risk, &iso.RunRevision, &iso.ActorID, &iso.RecordedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read isolation: %w", err)
	}
	iso.RiskAcknowledged = risk == 1
	return &iso, nil
}

// InsertBotSlotRelease records the separately confirmed release of one bot slot.
func (s *Store) InsertBotSlotRelease(ctx context.Context, q Querier, rel BotSlotRelease) error {
	ack := 0
	if rel.BillingRiskAcknowledged {
		ack = 1
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO bot_slot_releases
		   (id, run_id, isolation_id, reason, billing_risk_acknowledged, actor_id, released_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		rel.ID, rel.RunID, rel.IsolationID, rel.Reason, ack, rel.ActorID, rel.ReleasedAt)
	if err != nil {
		if isConstraintError(err, "bot_slot_releases.run_id") {
			return fmt.Errorf("%w: the bot slot of this run is already released", ErrConflict)
		}
		if isConstraintError(err, "isolation record of the same run") {
			return fmt.Errorf("%w: a bot slot release needs an isolation record of the same run", ErrConflict)
		}
		if isConstraintError(err) {
			return fmt.Errorf("%w: bot slot release rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert bot slot release: %w", err)
	}
	return nil
}

// BotSlotReleaseForRun loads the slot release of a run.
func (s *Store) BotSlotReleaseForRun(ctx context.Context, q Querier, runID string) (*BotSlotRelease, error) {
	var rel BotSlotRelease
	var ack int
	err := q.QueryRowContext(ctx,
		`SELECT id, run_id, isolation_id, reason, billing_risk_acknowledged, actor_id, released_at
		   FROM bot_slot_releases WHERE run_id = ?`, runID).
		Scan(&rel.ID, &rel.RunID, &rel.IsolationID, &rel.Reason, &ack, &rel.ActorID, &rel.ReleasedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read bot slot release: %w", err)
	}
	rel.BillingRiskAcknowledged = ack == 1
	return &rel, nil
}

// InsertStopIntent records a persisted request to stop one execution.
func (s *Store) InsertStopIntent(ctx context.Context, q Querier, in StopIntent) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO stop_intents (id, run_id, action, reason, state, requested_by, requested_at, detail)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		in.ID, in.RunID, in.Action, in.Reason, in.State, in.RequestedBy, in.RequestedAt, in.Detail)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: stop intent rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert stop intent: %w", err)
	}
	return nil
}

// ListStopIntentsForRun returns every stop intent of a run, oldest first.
func (s *Store) ListStopIntentsForRun(ctx context.Context, q Querier, runID string) ([]StopIntent, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, run_id, action, reason, state, requested_by, requested_at, detail
		   FROM stop_intents WHERE run_id = ? ORDER BY requested_at ASC, rowid ASC`, runID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list stop intents: %w", err)
	}
	defer rows.Close()
	var out []StopIntent
	for rows.Next() {
		var in StopIntent
		if err := rows.Scan(&in.ID, &in.RunID, &in.Action, &in.Reason, &in.State,
			&in.RequestedBy, &in.RequestedAt, &in.Detail); err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

// SetStopIntentState moves a stop intent forward. A confirmed stop never goes
// back to pending: a receipt is not a stop fact, and a fact is not undone.
func (s *Store) SetStopIntentState(ctx context.Context, q Querier, id, state, detail string) error {
	res, err := q.ExecContext(ctx,
		`UPDATE stop_intents SET state = ?, detail = ? WHERE id = ? AND state <> 'confirmed'`,
		state, detail, id)
	if err != nil {
		return fmt.Errorf("sqlite: update stop intent: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrConflict
	}
	return nil
}

// InsertDispatchTaskDecision records a cancel, reopen or archive decision.
func (s *Store) InsertDispatchTaskDecision(ctx context.Context, q Querier, d DispatchTaskDecision) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO dispatch_task_decisions
		   (id, task_id, action, reason, revision_before, revision_after, actor_id, recorded_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.TaskID, d.Action, d.Reason, d.RevisionBefore, d.RevisionAfter, d.ActorID, d.RecordedAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: dispatch task decision rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert dispatch task decision: %w", err)
	}
	return nil
}

// LatestDispatchTaskDecision returns the newest dispatch-level decision about a
// task.
func (s *Store) LatestDispatchTaskDecision(ctx context.Context, q Querier, taskID string) (*DispatchTaskDecision, error) {
	var d DispatchTaskDecision
	err := q.QueryRowContext(ctx,
		`SELECT id, task_id, action, reason, revision_before, revision_after, actor_id, recorded_at
		   FROM dispatch_task_decisions WHERE task_id = ?
		  ORDER BY recorded_at DESC, rowid DESC LIMIT 1`, taskID).
		Scan(&d.ID, &d.TaskID, &d.Action, &d.Reason, &d.RevisionBefore, &d.RevisionAfter,
			&d.ActorID, &d.RecordedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read dispatch task decision: %w", err)
	}
	return &d, nil
}

// InsertResourceClaim records one declared shared resource of an active run.
func (s *Store) InsertResourceClaim(ctx context.Context, q Querier, runID, nodeID, key string, now int64) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO run_resource_claims (run_id, node_id, resource_key, declared_at)
		 VALUES (?, ?, ?, ?)`, runID, nodeID, key, now)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: resource claim rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert resource claim: %w", err)
	}
	return nil
}

// ResourceClaimHolders returns the active runs on a node that already hold one
// declared shared resource. It runs inside the reserving transaction, so a
// competing claim is re-read rather than remembered.
func (s *Store) ResourceClaimHolders(ctx context.Context, q Querier, nodeID, key string) ([]Run, error) {
	rows, err := q.QueryContext(ctx,
		runSelect+` AS r
		  WHERE r.id IN (SELECT c.run_id FROM run_resource_claims c
		                  WHERE c.node_id = ? AND c.resource_key = ?)
		    AND r.active = 1
		  ORDER BY r.created_at ASC, r.rowid ASC`, nodeID, key)
	if err != nil {
		return nil, fmt.Errorf("sqlite: read resource claim holders: %w", err)
	}
	defer rows.Close()
	return scanRuns(rows)
}

// ResourceClaimsForRun returns the resource keys a run declared.
func (s *Store) ResourceClaimsForRun(ctx context.Context, q Querier, runID string) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT resource_key FROM run_resource_claims WHERE run_id = ? ORDER BY resource_key ASC`, runID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list resource claims: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		out = append(out, key)
	}
	return out, rows.Err()
}

func scanRun(row scanner) (*Run, error) {
	var (
		r                            Run
		binding, node, repo, release sql.NullString
		active, isolated             int
	)
	if err := row.Scan(&r.ID, &r.ProjectID, &r.TaskID, &r.AssignmentID, &r.AttemptNo,
		&r.DispatchRequestID, &r.InitiatorActorID, &r.BotID, &r.BotVersionID, &binding, &node,
		&repo, &r.BaselineAlgorithm, &r.BaselineOID, &r.SnapshotID, &active, &r.Phase,
		&isolated, &release, &r.Revision, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	if binding.Valid {
		v := binding.String
		r.BindingID = &v
	}
	if node.Valid {
		v := node.String
		r.NodeID = &v
	}
	if repo.Valid {
		v := repo.String
		r.RepoID = &v
	}
	if release.Valid {
		v := release.String
		r.ReleaseProofID = &v
	}
	r.Active = active == 1
	r.Isolated = isolated == 1
	return &r, nil
}

func scanRuns(rows *sql.Rows) ([]Run, error) {
	var out []Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}
