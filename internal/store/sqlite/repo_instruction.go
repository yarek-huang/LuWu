package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// States of the single first-instruction delivery claim of a run.
//
// `claimed` means the claim exists and the one delivery call was made. It never
// means the Agent received anything. `acknowledged` means the runtime returned a
// receipt; `unknown` means the claim exists and no usable receipt came back —
// which is never read as "not sent".
const (
	InstructionStateClaimed      = "claimed"
	InstructionStateAcknowledged = "acknowledged"
	InstructionStateUnknown      = "unknown"
)

// Stages and verdicts of a readiness check. A check never sends anything: it
// records what was observed, so "why nothing was sent" stays answerable.
const (
	InstructionStageObserve = "observe"
	InstructionStageDeliver = "deliver"
	InstructionStageRefuse  = "refuse"

	InstructionVerdictReady            = "ready"
	InstructionVerdictNotReady         = "not_ready"
	InstructionVerdictAlreadyDelivered = "already_delivered"
)

// InstructionDelivery is the single delivery claim of one run's first task
// instruction together with the receipt facts, if any arrived.
type InstructionDelivery struct {
	ID            string
	RunID         string
	NodeID        string
	State         string
	TargetAddress string
	TargetCreated int64
	TargetPid     int64
	ContentDigest string
	ContentBytes  int64
	ReadyEvidence string
	ClaimedAt     int64
	SentAt        *int64
	ReceiptJSON   string
	Detail        string
	RecordedAt    int64
	UpdatedAt     int64
}

// InstructionCheck is one recorded readiness observation of a run.
type InstructionCheck struct {
	ID          string
	RunID       string
	NodeID      string
	Verdict     string
	Stage       string
	RefusedBy   string
	ReasonsJSON string
	ObservedAt  int64
	RecordedAt  int64
}

// InsertInstructionDelivery writes the single delivery claim of a run. A second
// claim for the same run is refused by `run_id UNIQUE`, not by a preceding read.
func (s *Store) InsertInstructionDelivery(ctx context.Context, q Querier, d InstructionDelivery) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO run_instruction_deliveries
		   (id, run_id, node_id, state, target_address, target_created, target_pid,
		    content_digest, content_bytes, ready_evidence, claimed_at, sent_at,
		    receipt_json, detail, recorded_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.RunID, d.NodeID, d.State, d.TargetAddress, d.TargetCreated, d.TargetPid,
		d.ContentDigest, d.ContentBytes, d.ReadyEvidence, d.ClaimedAt, d.SentAt,
		d.ReceiptJSON, d.Detail, d.RecordedAt, d.UpdatedAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: first instruction already claimed for this run: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert instruction delivery: %w", err)
	}
	return nil
}

const instructionDeliverySelect = `SELECT id, run_id, node_id, state, target_address,
	target_created, target_pid, content_digest, content_bytes, ready_evidence,
	claimed_at, sent_at, receipt_json, detail, recorded_at, updated_at
	FROM run_instruction_deliveries`

// InstructionDeliveryForRun loads the delivery claim of a run, if it exists.
func (s *Store) InstructionDeliveryForRun(ctx context.Context, q Querier, runID string) (*InstructionDelivery, error) {
	var d InstructionDelivery
	err := q.QueryRowContext(ctx, instructionDeliverySelect+` WHERE run_id = ?`, runID).
		Scan(&d.ID, &d.RunID, &d.NodeID, &d.State, &d.TargetAddress, &d.TargetCreated,
			&d.TargetPid, &d.ContentDigest, &d.ContentBytes, &d.ReadyEvidence,
			&d.ClaimedAt, &d.SentAt, &d.ReceiptJSON, &d.Detail, &d.RecordedAt, &d.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read instruction delivery: %w", err)
	}
	return &d, nil
}

// ResolveInstructionDelivery records the outcome of the one delivery call. The
// state only ever moves forward: once resolved, the migration's trigger refuses
// a second state.
func (s *Store) ResolveInstructionDelivery(ctx context.Context, q Querier, id, state, receiptJSON, detail string, sentAt, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE run_instruction_deliveries
		    SET state = ?, receipt_json = ?, detail = ?, sent_at = COALESCE(sent_at, ?), updated_at = ?
		  WHERE id = ? AND state = ?`,
		state, receiptJSON, detail, sentAt, now, id, InstructionStateClaimed)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: instruction delivery outcome rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: resolve instruction delivery: %w", err)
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

// InsertInstructionCheck appends one readiness observation.
func (s *Store) InsertInstructionCheck(ctx context.Context, q Querier, c InstructionCheck) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO run_instruction_checks
		   (id, run_id, node_id, verdict, stage, refused_by, reasons_json, observed_at, recorded_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.RunID, c.NodeID, c.Verdict, c.Stage, c.RefusedBy, c.ReasonsJSON,
		c.ObservedAt, c.RecordedAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: instruction check rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert instruction check: %w", err)
	}
	return nil
}

// LatestInstructionCheck returns the newest readiness observation of a run.
func (s *Store) LatestInstructionCheck(ctx context.Context, q Querier, runID string) (*InstructionCheck, error) {
	var c InstructionCheck
	err := q.QueryRowContext(ctx,
		`SELECT id, run_id, node_id, verdict, stage, refused_by, reasons_json, observed_at, recorded_at
		   FROM run_instruction_checks WHERE run_id = ?
		  ORDER BY recorded_at DESC, rowid DESC LIMIT 1`, runID).
		Scan(&c.ID, &c.RunID, &c.NodeID, &c.Verdict, &c.Stage, &c.RefusedBy, &c.ReasonsJSON,
			&c.ObservedAt, &c.RecordedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read instruction check: %w", err)
	}
	return &c, nil
}
