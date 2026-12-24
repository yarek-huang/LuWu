package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Delivery is a candidate piece of work for one assignment, pinned to a
// complete commit id. This build stores only what the prerequisites of an
// assignment need; candidate sets, evidence, reviews and acceptance build on it.
type Delivery struct {
	ID              string
	AssignmentID    string
	TaskID          string
	ProjectID       string
	RepoID          string
	SourceRunID     *string
	CommitAlgorithm string
	CommitOID       string
	Summary         string
	LocationRef     string
	State           string
	CreatedBy       string
	CreatedAt       int64
}

// DeliveryReview is one immutable review decision on a specific delivery.
type DeliveryReview struct {
	ID                 string
	DeliveryID         string
	Decision           string
	ActorID            string
	TaskRevision       int64
	AssignmentRevision int64
	Reason             string
	CreatedAt          int64
}

// AvailabilityCheck records whether a commit really exists on a target node.
// `client_claim` is kept for the record and never satisfies a prerequisite.
type AvailabilityCheck struct {
	ID               string
	DeliveryID       *string
	CandidateID      *string
	TargetNodeID     string
	CommitAlgorithm  string
	CommitOID        string
	LocationRevision string
	Method           string
	Result           string
	Source           string
	ProofRef         string
	RecordedBy       string
	CheckedAt        int64
}

// Availability check methods and sources.
const (
	MethodNodeGitCatFile  = "node_git_cat_file"
	MethodOperatorAttest  = "operator_attestation"
	MethodClientClaim     = "client_claim"
	SourceNodeObserved    = "node_observed"
	SourceClientReport    = "client_report"
	AvailabilityAvailable = "available"
)

// InsertDelivery stores a delivery. The object id is a complete hex id: a short
// id or a malformed one is refused by the table constraint.
func (s *Store) InsertDelivery(ctx context.Context, q Querier, d Delivery) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO deliveries (id, assignment_id, task_id, project_id, repo_id, source_run_id,
		                         commit_algorithm, commit_oid, summary, location_ref, state,
		                         created_by, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.AssignmentID, d.TaskID, d.ProjectID, d.RepoID, d.SourceRunID,
		d.CommitAlgorithm, d.CommitOID, d.Summary, d.LocationRef, d.State, d.CreatedBy, d.CreatedAt)
	if err != nil {
		if isConstraintError(err, "deliveries") && isConstraintError(err, "check") {
			return fmt.Errorf("%w: commit object id is not a complete id of its algorithm", ErrConflict)
		}
		if isConstraintError(err, "foreign key") {
			return fmt.Errorf("%w: assignment or repository does not belong to this project", ErrConflict)
		}
		return fmt.Errorf("sqlite: insert delivery: %w", err)
	}
	return nil
}

// Delivery loads one delivery.
func (s *Store) Delivery(ctx context.Context, q Querier, id string) (*Delivery, error) {
	var (
		d     Delivery
		runID sql.NullString
	)
	err := q.QueryRowContext(ctx,
		`SELECT id, assignment_id, task_id, project_id, repo_id, source_run_id, commit_algorithm,
		        commit_oid, summary, location_ref, state, created_by, created_at
		   FROM deliveries WHERE id = ?`, id).
		Scan(&d.ID, &d.AssignmentID, &d.TaskID, &d.ProjectID, &d.RepoID, &runID,
			&d.CommitAlgorithm, &d.CommitOID, &d.Summary, &d.LocationRef, &d.State, &d.CreatedBy, &d.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read delivery: %w", err)
	}
	if runID.Valid {
		v := runID.String
		d.SourceRunID = &v
	}
	return &d, nil
}

// ListDeliveriesByAssignment returns the deliveries of an assignment, newest
// first.
func (s *Store) ListDeliveriesByAssignment(ctx context.Context, q Querier, assignmentID string) ([]Delivery, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, assignment_id, task_id, project_id, repo_id, source_run_id, commit_algorithm,
		        commit_oid, summary, location_ref, state, created_by, created_at
		   FROM deliveries WHERE assignment_id = ? ORDER BY created_at DESC, id DESC`, assignmentID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list deliveries: %w", err)
	}
	defer rows.Close()
	var out []Delivery
	for rows.Next() {
		var (
			d     Delivery
			runID sql.NullString
		)
		if err := rows.Scan(&d.ID, &d.AssignmentID, &d.TaskID, &d.ProjectID, &d.RepoID, &runID,
			&d.CommitAlgorithm, &d.CommitOID, &d.Summary, &d.LocationRef, &d.State, &d.CreatedBy, &d.CreatedAt); err != nil {
			return nil, err
		}
		if runID.Valid {
			v := runID.String
			d.SourceRunID = &v
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// InsertDeliveryReview appends a review decision and updates the delivery state.
func (s *Store) InsertDeliveryReview(ctx context.Context, q Querier, r DeliveryReview) error {
	if _, err := q.ExecContext(ctx,
		`INSERT INTO delivery_reviews (id, delivery_id, decision, actor_id, task_revision,
		                               assignment_revision, reason, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.DeliveryID, r.Decision, r.ActorID, r.TaskRevision, r.AssignmentRevision,
		r.Reason, r.CreatedAt); err != nil {
		return fmt.Errorf("sqlite: insert delivery review: %w", err)
	}
	state := "rejected"
	if r.Decision == "pass" {
		state = "confirmed"
	}
	if _, err := q.ExecContext(ctx, `UPDATE deliveries SET state = ? WHERE id = ?`, state, r.DeliveryID); err != nil {
		return fmt.Errorf("sqlite: update delivery state: %w", err)
	}
	return nil
}

// LatestDeliveryReview returns the newest review of one delivery.
func (s *Store) LatestDeliveryReview(ctx context.Context, q Querier, deliveryID string) (*DeliveryReview, error) {
	var r DeliveryReview
	err := q.QueryRowContext(ctx,
		`SELECT id, delivery_id, decision, actor_id, task_revision, assignment_revision, reason, created_at
		   FROM delivery_reviews WHERE delivery_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1`, deliveryID).
		Scan(&r.ID, &r.DeliveryID, &r.Decision, &r.ActorID, &r.TaskRevision, &r.AssignmentRevision,
			&r.Reason, &r.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read delivery review: %w", err)
	}
	return &r, nil
}

// InsertAvailabilityCheck records a check of a commit on a target node.
func (s *Store) InsertAvailabilityCheck(ctx context.Context, q Querier, c AvailabilityCheck) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO availability_checks (id, delivery_id, candidate_id, target_node_id, commit_algorithm,
		                                  commit_oid, location_revision, method, result, source,
		                                  proof_ref, recorded_by, checked_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.DeliveryID, c.CandidateID, c.TargetNodeID, c.CommitAlgorithm, c.CommitOID,
		c.LocationRevision, c.Method, c.Result, c.Source, c.ProofRef, c.RecordedBy, c.CheckedAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: availability check rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert availability check: %w", err)
	}
	return nil
}

// NodeObservedAvailability returns the newest check that actually proves a
// commit is obtainable on a node: a node observation with result available. A
// client claim is never returned, so it can never satisfy a prerequisite.
func (s *Store) NodeObservedAvailability(ctx context.Context, q Querier, nodeID, commitOID string) (*AvailabilityCheck, error) {
	var (
		c     AvailabilityCheck
		deliv sql.NullString
	)
	err := q.QueryRowContext(ctx,
		`SELECT id, delivery_id, target_node_id, commit_algorithm, commit_oid, location_revision,
		        method, result, source, proof_ref, recorded_by, checked_at
		   FROM availability_checks
		  WHERE target_node_id = ? AND commit_oid = ? AND source = ? AND result = ?
		  ORDER BY checked_at DESC, rowid DESC LIMIT 1`,
		nodeID, commitOID, SourceNodeObserved, AvailabilityAvailable).
		Scan(&c.ID, &deliv, &c.TargetNodeID, &c.CommitAlgorithm, &c.CommitOID, &c.LocationRevision,
			&c.Method, &c.Result, &c.Source, &c.ProofRef, &c.RecordedBy, &c.CheckedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read availability check: %w", err)
	}
	if deliv.Valid {
		v := deliv.String
		c.DeliveryID = &v
	}
	return &c, nil
}
