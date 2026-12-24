package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// TerminalBinding is the trusted link between a terminal session and the
// execution it shows: one run, its assignment, its task, the node it runs on
// and the process the acknowledged receipt named.
//
// The row is written by the control service only. A browser may at most name
// the session it is looking at; everything that makes this binding meaningful
// comes from the launch receipt of the run.
type TerminalBinding struct {
	SessionID       string
	RunID           string
	AssignmentID    string
	TaskID          string
	NodeID          string
	ProcessAddress  string
	ProcessCreated  *int64
	ProcessPID      *int64
	LaunchAttemptID string
	ReceiptJSON     string
	BoundAt         int64
}

const terminalBindingSelect = `SELECT session_id, run_id, assignment_id, task_id, node_id,
	process_address, process_created, process_pid, launch_attempt_id, receipt_json, bound_at
	FROM terminal_bindings`

// BindTerminalSession stores the binding. Both directions are one to one: a
// session shows at most one execution and an execution has at most one
// terminal. A repeat of the identical binding is a no-op; anything else that
// collides is a conflict, decided by the schema rather than by a prior read.
func (s *Store) BindTerminalSession(ctx context.Context, q Querier, b TerminalBinding) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO terminal_bindings
		   (session_id, run_id, assignment_id, task_id, node_id, process_address,
		    process_created, process_pid, launch_attempt_id, receipt_json, bound_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (session_id) DO NOTHING`,
		b.SessionID, b.RunID, b.AssignmentID, b.TaskID, b.NodeID, b.ProcessAddress,
		nullableInt(b.ProcessCreated), nullableInt(b.ProcessPID),
		b.LaunchAttemptID, b.ReceiptJSON, b.BoundAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: terminal binding rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: bind terminal session: %w", err)
	}
	return nil
}

// nullableInt turns an optional identity field into the column value.
func nullableInt(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

// TerminalBindingBySession loads the execution a session is bound to.
func (s *Store) TerminalBindingBySession(ctx context.Context, q Querier, sessionID string) (*TerminalBinding, error) {
	return scanTerminalBinding(q.QueryRowContext(ctx, terminalBindingSelect+` WHERE session_id = ?`, sessionID))
}

// TerminalBindingByRun loads the terminal of one run.
func (s *Store) TerminalBindingByRun(ctx context.Context, q Querier, runID string) (*TerminalBinding, error) {
	return scanTerminalBinding(q.QueryRowContext(ctx, terminalBindingSelect+` WHERE run_id = ?`, runID))
}

// ListTerminalBindingsByTask returns every binding of a task's runs, oldest
// first. Bindings of other tasks are simply not in the result, which is what
// keeps an unrelated task's terminal blocks out of this task's acceptance.
func (s *Store) ListTerminalBindingsByTask(ctx context.Context, q Querier, taskID string) ([]TerminalBinding, error) {
	rows, err := q.QueryContext(ctx,
		terminalBindingSelect+` WHERE task_id = ? ORDER BY bound_at ASC, session_id ASC`, taskID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list terminal bindings: %w", err)
	}
	defer rows.Close()
	var out []TerminalBinding
	for rows.Next() {
		var b TerminalBinding
		var created, pid sql.NullInt64
		if err := rows.Scan(&b.SessionID, &b.RunID, &b.AssignmentID, &b.TaskID, &b.NodeID,
			&b.ProcessAddress, &created, &pid, &b.LaunchAttemptID, &b.ReceiptJSON, &b.BoundAt); err != nil {
			return nil, err
		}
		if created.Valid {
			v := created.Int64
			b.ProcessCreated = &v
		}
		if pid.Valid {
			v := pid.Int64
			b.ProcessPID = &v
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ListRunsByTask returns every attempt of every assignment of a task, oldest
// first. Acceptance needs the whole history: an earlier attempt that ended as
// an unknown execution is still an unresolved unknown.
func (s *Store) ListRunsByTask(ctx context.Context, q Querier, taskID string) ([]Run, error) {
	rows, err := q.QueryContext(ctx,
		runSelect+` WHERE task_id = ? ORDER BY created_at ASC, rowid ASC`, taskID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list runs of task: %w", err)
	}
	defer rows.Close()
	return scanRuns(rows)
}

// scanTerminalBinding reads one binding row.
func scanTerminalBinding(row *sql.Row) (*TerminalBinding, error) {
	var b TerminalBinding
	var created, pid sql.NullInt64
	err := row.Scan(&b.SessionID, &b.RunID, &b.AssignmentID, &b.TaskID, &b.NodeID,
		&b.ProcessAddress, &created, &pid, &b.LaunchAttemptID, &b.ReceiptJSON, &b.BoundAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("sqlite: read terminal binding: %w", err)
	}
	if created.Valid {
		v := created.Int64
		b.ProcessCreated = &v
	}
	if pid.Valid {
		v := pid.Int64
		b.ProcessPID = &v
	}
	return &b, nil
}

// MatchesProcess reports whether the node and process identity a session
// reports is exactly the one the receipt named. An address alone is never
// enough: the same address on another node is a different execution.
func (b TerminalBinding) MatchesProcess(nodeID, address string, created, pid *int64) bool {
	if b.NodeID == "" || b.NodeID != nodeID {
		return false
	}
	if b.ProcessAddress == "" || b.ProcessAddress != address {
		return false
	}
	if !sameIdentity(b.ProcessCreated, created) || !sameIdentity(b.ProcessPID, pid) {
		return false
	}
	return true
}

// sameIdentity compares two optional identity values. A value the receipt did
// not name is never matched by a value the session invented.
func sameIdentity(bound, observed *int64) bool {
	if bound == nil || observed == nil {
		return bound == nil && observed == nil
	}
	return *bound == *observed
}
