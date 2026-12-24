package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Terminal session, fact and blocker persistence for the browser terminal
// bridge. Raw terminal output is deliberately absent here: the bridge keeps it
// in a bounded in-memory buffer, and only the observations a later reader has
// to be able to check are stored (§3.2).

// TerminalSession is one interactive entry point the bridge can attach to.
// Runs are not modeled yet, so the session is named by whoever wires a terminal
// source in; it exists to give facts and blocks a stable owner.
type TerminalSession struct {
	ID           string
	DisplayName  string
	NodeLabel    string
	RegisteredAt int64
}

// Kinds of terminal facts. The four are kept apart on purpose: a connection
// outage says nothing about the process, an exited process says nothing about
// delivery, and an agent self report says nothing about either.
const (
	FactConnection = "connection"
	FactProcess    = "process"
	FactAgent      = "agent"
	FactDelivery   = "delivery"
)

// TerminalFact is the current projection of one kind of fact for a session.
type TerminalFact struct {
	SessionID   string
	Kind        string
	Status      string
	Reason      string
	Source      string
	Incarnation string
	Stale       bool
	ObservedAt  int64
	Revision    int64
}

// TerminalFactRecord is one appended history row. A record the monotonic guard
// refused keeps its reason in IgnoredReason and is not the current projection.
type TerminalFactRecord struct {
	ID int64
	TerminalFact
	RecordedAt    int64
	IgnoredReason string
}

// Blocker states. `read` is still pending: reading a blocker does not lift it.
const (
	BlockOpen     = "open"
	BlockRead     = "read"
	BlockResolved = "resolved"
)

// TerminalBlock is one episode in which a session was blocked. Repeated
// reports of the same episode collapse onto one row; a recurrence after a
// resolution is a new occurrence and therefore a new row.
type TerminalBlock struct {
	ID           string
	SessionID    string
	Kind         string
	Occurrence   string
	Detail       string
	State        string
	OccurrenceNo int
	OpenedAt     int64
	ReadAt       *int64
	ResolvedAt   *int64
	ResolvedBy   *string
}

// Pending reports whether the block still sits in the inbox. A read blocker is
// still pending.
func (b TerminalBlock) Pending() bool { return b.State == BlockOpen || b.State == BlockRead }

// RegisterTerminalSession records a session if it is not known yet. Repeating
// the call keeps the first row, so a re-registered source does not rewrite the
// session it already owns.
func (s *Store) RegisterTerminalSession(ctx context.Context, q Querier, ses TerminalSession) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO terminal_sessions (id, display_name, node_label, registered_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT (id) DO NOTHING`,
		ses.ID, ses.DisplayName, ses.NodeLabel, ses.RegisteredAt)
	if err != nil {
		return fmt.Errorf("sqlite: register terminal session: %w", err)
	}
	return nil
}

// TerminalSessionByID loads one registered session.
func (s *Store) TerminalSessionByID(ctx context.Context, q Querier, id string) (*TerminalSession, error) {
	var ses TerminalSession
	err := q.QueryRowContext(ctx,
		`SELECT id, display_name, node_label, registered_at FROM terminal_sessions WHERE id = ?`, id).
		Scan(&ses.ID, &ses.DisplayName, &ses.NodeLabel, &ses.RegisteredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("sqlite: read terminal session: %w", err)
	}
	return &ses, nil
}

// ListTerminalSessions returns every registered session, oldest first.
func (s *Store) ListTerminalSessions(ctx context.Context, q Querier) ([]TerminalSession, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, display_name, node_label, registered_at
		   FROM terminal_sessions ORDER BY registered_at ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list terminal sessions: %w", err)
	}
	defer rows.Close()
	var out []TerminalSession
	for rows.Next() {
		var ses TerminalSession
		if err := rows.Scan(&ses.ID, &ses.DisplayName, &ses.NodeLabel, &ses.RegisteredAt); err != nil {
			return nil, err
		}
		out = append(out, ses)
	}
	return out, rows.Err()
}

// TerminalFacts returns the current projection of every kind recorded for a
// session. A kind with no observation yet is simply absent: it is not filled in
// with a guess.
func (s *Store) TerminalFacts(ctx context.Context, q Querier, sessionID string) (map[string]TerminalFact, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT session_id, kind, status, reason, source, incarnation, stale, observed_at, revision
		   FROM terminal_facts WHERE session_id = ? ORDER BY kind ASC`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: read terminal facts: %w", err)
	}
	defer rows.Close()
	out := map[string]TerminalFact{}
	for rows.Next() {
		var f TerminalFact
		var stale int
		if err := rows.Scan(&f.SessionID, &f.Kind, &f.Status, &f.Reason, &f.Source,
			&f.Incarnation, &stale, &f.ObservedAt, &f.Revision); err != nil {
			return nil, err
		}
		f.Stale = stale == 1
		out[f.Kind] = f
	}
	return out, rows.Err()
}

// AppendTerminalFact both appends the observation to the history and, when the
// caller did not mark it as refused, installs it as the current projection. The
// projection is never deleted, so a superseded status leaves its history behind.
func (s *Store) AppendTerminalFact(ctx context.Context, q Querier, f TerminalFact, recordedAt int64, ignoredReason string) error {
	stale := 0
	if f.Stale {
		stale = 1
	}
	if _, err := q.ExecContext(ctx,
		`INSERT INTO terminal_fact_history
		   (session_id, kind, status, reason, source, incarnation, stale, observed_at, recorded_at, ignored_reason)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		f.SessionID, f.Kind, f.Status, f.Reason, f.Source, f.Incarnation, stale,
		f.ObservedAt, recordedAt, ignoredReason); err != nil {
		return fmt.Errorf("sqlite: append terminal fact history: %w", err)
	}
	if ignoredReason != "" {
		return nil
	}
	if _, err := q.ExecContext(ctx,
		`INSERT INTO terminal_facts
		   (session_id, kind, status, reason, source, incarnation, stale, observed_at, revision)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (session_id, kind) DO UPDATE SET
		   status = excluded.status,
		   reason = excluded.reason,
		   source = excluded.source,
		   incarnation = excluded.incarnation,
		   stale = excluded.stale,
		   observed_at = excluded.observed_at,
		   revision = terminal_facts.revision + 1`,
		f.SessionID, f.Kind, f.Status, f.Reason, f.Source, f.Incarnation, stale, f.ObservedAt, f.Revision); err != nil {
		return fmt.Errorf("sqlite: upsert terminal fact: %w", err)
	}
	return nil
}

// TerminalFactHistory returns the appended observations of a session, oldest
// first. Refused observations are included: the record of what was refused is
// part of the history.
func (s *Store) TerminalFactHistory(ctx context.Context, q Querier, sessionID string, limit int) ([]TerminalFactRecord, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := q.QueryContext(ctx,
		`SELECT id, session_id, kind, status, reason, source, incarnation, stale,
		        observed_at, recorded_at, ignored_reason
		   FROM terminal_fact_history WHERE session_id = ? ORDER BY id ASC LIMIT ?`,
		sessionID, limit)
	if err != nil {
		return nil, fmt.Errorf("sqlite: read terminal fact history: %w", err)
	}
	defer rows.Close()
	var out []TerminalFactRecord
	for rows.Next() {
		var rec TerminalFactRecord
		var stale int
		if err := rows.Scan(&rec.ID, &rec.SessionID, &rec.Kind, &rec.Status, &rec.Reason,
			&rec.Source, &rec.Incarnation, &stale, &rec.ObservedAt, &rec.RecordedAt,
			&rec.IgnoredReason); err != nil {
			return nil, err
		}
		rec.Stale = stale == 1
		out = append(out, rec)
	}
	return out, rows.Err()
}

// OpenTerminalBlock records one blocking episode, deduplicated by
// (session, kind, occurrence). It reports whether the row was newly inserted:
// a repeated report of the same episode returns the existing row with
// created=false, so no second reminder is raised and nothing is overwritten.
func (s *Store) OpenTerminalBlock(ctx context.Context, q Querier, b TerminalBlock) (TerminalBlock, bool, error) {
	existing, err := s.TerminalBlockByOccurrence(ctx, q, b.SessionID, b.Kind, b.Occurrence)
	if err == nil {
		return *existing, false, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return TerminalBlock{}, false, err
	}
	var next int
	if err := q.QueryRowContext(ctx,
		`SELECT COALESCE(max(occurrence_no), 0) + 1 FROM terminal_blocks
		  WHERE session_id = ? AND kind = ?`, b.SessionID, b.Kind).Scan(&next); err != nil {
		return TerminalBlock{}, false, fmt.Errorf("sqlite: count terminal blocks: %w", err)
	}
	b.OccurrenceNo = next
	b.State = BlockOpen
	b.ReadAt, b.ResolvedAt, b.ResolvedBy = nil, nil, nil
	if _, err := q.ExecContext(ctx,
		`INSERT INTO terminal_blocks
		   (id, session_id, kind, occurrence, detail, state, occurrence_no, opened_at)
		 VALUES (?, ?, ?, ?, ?, 'open', ?, ?)`,
		b.ID, b.SessionID, b.Kind, b.Occurrence, b.Detail, b.OccurrenceNo, b.OpenedAt); err != nil {
		return TerminalBlock{}, false, fmt.Errorf("sqlite: insert terminal block: %w", err)
	}
	return b, true, nil
}

// TerminalBlockByOccurrence looks up the row a repeated report collapses onto:
// one blocking episode is one row, keyed by (session, kind, occurrence).
func (s *Store) TerminalBlockByOccurrence(ctx context.Context, q Querier, sessionID, kind, occurrence string) (*TerminalBlock, error) {
	row := q.QueryRowContext(ctx,
		`SELECT id, session_id, kind, occurrence, detail, state, occurrence_no,
		        opened_at, read_at, resolved_at, resolved_by
		   FROM terminal_blocks WHERE session_id = ? AND kind = ? AND occurrence = ?`,
		sessionID, kind, occurrence)
	b, err := scanTerminalBlock(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return b, err
}

// TerminalBlockByID loads one blocker.
func (s *Store) TerminalBlockByID(ctx context.Context, q Querier, id string) (*TerminalBlock, error) {
	row := q.QueryRowContext(ctx,
		`SELECT id, session_id, kind, occurrence, detail, state, occurrence_no,
		        opened_at, read_at, resolved_at, resolved_by
		   FROM terminal_blocks WHERE id = ?`, id)
	b, err := scanTerminalBlock(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return b, err
}

func scanTerminalBlock(row *sql.Row) (*TerminalBlock, error) {
	var b TerminalBlock
	var readAt, resolvedAt sql.NullInt64
	var resolvedBy sql.NullString
	if err := row.Scan(&b.ID, &b.SessionID, &b.Kind, &b.Occurrence, &b.Detail, &b.State,
		&b.OccurrenceNo, &b.OpenedAt, &readAt, &resolvedAt, &resolvedBy); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, sql.ErrNoRows
		}
		return nil, fmt.Errorf("sqlite: read terminal block: %w", err)
	}
	if readAt.Valid {
		v := readAt.Int64
		b.ReadAt = &v
	}
	if resolvedAt.Valid {
		v := resolvedAt.Int64
		b.ResolvedAt = &v
	}
	if resolvedBy.Valid {
		v := resolvedBy.String
		b.ResolvedBy = &v
	}
	return &b, nil
}

// ListTerminalBlocks returns the blocks of one session, oldest first. When
// pendingOnly is true the resolved episodes are left out; they stay in the
// table as history.
func (s *Store) ListTerminalBlocks(ctx context.Context, q Querier, sessionID string, pendingOnly bool) ([]TerminalBlock, error) {
	query := `SELECT id, session_id, kind, occurrence, detail, state, occurrence_no,
	                 opened_at, read_at, resolved_at, resolved_by
	            FROM terminal_blocks WHERE session_id = ?`
	if pendingOnly {
		query += ` AND state IN ('open', 'read')`
	}
	query += ` ORDER BY opened_at ASC, occurrence_no ASC`
	return s.queryTerminalBlocks(ctx, q, query, sessionID)
}

// ListPendingTerminalBlocks returns pending blocks across sessions, which is
// what the inbox shows. A read block is still pending: reading it does not lift
// it (§6.3, §8.2).
func (s *Store) ListPendingTerminalBlocks(ctx context.Context, q Querier, limit int) ([]TerminalBlock, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	return s.queryTerminalBlocks(ctx, q,
		`SELECT id, session_id, kind, occurrence, detail, state, occurrence_no,
		        opened_at, read_at, resolved_at, resolved_by
		   FROM terminal_blocks WHERE state IN ('open', 'read')
		  ORDER BY opened_at ASC, occurrence_no ASC LIMIT ?`, limit)
}

func (s *Store) queryTerminalBlocks(ctx context.Context, q Querier, query string, args ...any) ([]TerminalBlock, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list terminal blocks: %w", err)
	}
	defer rows.Close()
	var out []TerminalBlock
	for rows.Next() {
		var b TerminalBlock
		var readAt, resolvedAt sql.NullInt64
		var resolvedBy sql.NullString
		if err := rows.Scan(&b.ID, &b.SessionID, &b.Kind, &b.Occurrence, &b.Detail, &b.State,
			&b.OccurrenceNo, &b.OpenedAt, &readAt, &resolvedAt, &resolvedBy); err != nil {
			return nil, err
		}
		if readAt.Valid {
			v := readAt.Int64
			b.ReadAt = &v
		}
		if resolvedAt.Valid {
			v := resolvedAt.Int64
			b.ResolvedAt = &v
		}
		if resolvedBy.Valid {
			v := resolvedBy.String
			b.ResolvedBy = &v
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// MarkTerminalBlockRead records that a person looked at the blocker. The state
// moves from open to read and the block stays pending: reading is not lifting.
func (s *Store) MarkTerminalBlockRead(ctx context.Context, q Querier, id string, now int64) (*TerminalBlock, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE terminal_blocks SET state = 'read', read_at = ?
		  WHERE id = ? AND state = 'open'`, now, id)
	if err != nil {
		return nil, fmt.Errorf("sqlite: mark terminal block read: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	block, err := s.TerminalBlockByID(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if affected == 0 && block.State == BlockOpen {
		return nil, fmt.Errorf("%w: block state did not change", ErrStaleRevision)
	}
	return block, nil
}

// ResolveTerminalBlock lifts a blocker after a person confirmed the blocking
// condition ended. A resolved episode is final: a later recurrence is a new
// occurrence row, never a reopen of this one.
func (s *Store) ResolveTerminalBlock(ctx context.Context, q Querier, id, actorID string, now int64) (*TerminalBlock, error) {
	var resolvedBy any
	if actorID != "" {
		resolvedBy = actorID
	}
	res, err := q.ExecContext(ctx,
		`UPDATE terminal_blocks SET state = 'resolved', resolved_at = ?, resolved_by = ?
		  WHERE id = ? AND state IN ('open', 'read')`, now, resolvedBy, id)
	if err != nil {
		return nil, fmt.Errorf("sqlite: resolve terminal block: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	block, err := s.TerminalBlockByID(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if affected == 0 {
		return block, fmt.Errorf("%w: block is already resolved", ErrConflict)
	}
	return block, nil
}
