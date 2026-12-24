package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/audit"
)

// OperationRequest is one persisted idempotency record. The stored response is
// replayed verbatim for a repeated key with the same payload digest.
type OperationRequest struct {
	ID            string
	ActorID       string
	Operation     string
	Key           string
	PayloadDigest string
	Status        int64
	ResultJSON    string
	TargetID      *string
	CreatedAt     int64
	UpdatedAt     int64
}

// OperationRequest looks up a recorded result by (actor, operation, key).
func (s *Store) OperationRequest(ctx context.Context, q Querier, actorID, operation, key string) (*OperationRequest, error) {
	var (
		rec    OperationRequest
		target sql.NullString
	)
	err := q.QueryRowContext(ctx,
		`SELECT id, actor_id, operation, key, payload_digest, status, result_json, target_id, created_at, updated_at
		   FROM operation_requests WHERE actor_id = ? AND operation = ? AND key = ?`, actorID, operation, key).
		Scan(&rec.ID, &rec.ActorID, &rec.Operation, &rec.Key, &rec.PayloadDigest, &rec.Status,
			&rec.ResultJSON, &target, &rec.CreatedAt, &rec.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read operation request: %w", err)
	}
	if target.Valid {
		v := target.String
		rec.TargetID = &v
	}
	return &rec, nil
}

// InsertOperationRequest persists the result of a successful operation.
func (s *Store) InsertOperationRequest(ctx context.Context, q Querier, rec OperationRequest) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO operation_requests
		   (id, actor_id, operation, key, payload_digest, status, result_json, target_id, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.ID, rec.ActorID, rec.Operation, rec.Key, rec.PayloadDigest, rec.Status, rec.ResultJSON,
		rec.TargetID, rec.CreatedAt, rec.UpdatedAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: idempotency key %q already recorded", ErrConflict, rec.Key)
		}
		return fmt.Errorf("sqlite: insert operation request: %w", err)
	}
	return nil
}

// BusinessEvent is one persisted business event for the event stream. The
// cursor is the service's own sequence, never a runtime sequence.
type BusinessEvent struct {
	Seq       int64
	Kind      string
	ObjectID  *string
	Payload   string
	CreatedAt int64
}

// AppendBusinessEvent records a business event and returns its cursor.
func (s *Store) AppendBusinessEvent(ctx context.Context, q Querier, kind, objectID string, payload any, now int64) (int64, error) {
	body := []byte("{}")
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return 0, fmt.Errorf("sqlite: encode business event: %w", err)
		}
		body = encoded
	}
	var object any
	if objectID != "" {
		object = objectID
	}
	res, err := q.ExecContext(ctx,
		`INSERT INTO business_events (kind, object_id, payload_json, created_at) VALUES (?, ?, ?, ?)`,
		kind, object, string(body), now)
	if err != nil {
		return 0, fmt.Errorf("sqlite: append business event: %w", err)
	}
	return res.LastInsertId()
}

// EventsAfter returns business events with a cursor greater than after.
func (s *Store) EventsAfter(ctx context.Context, q Querier, after int64, limit int) ([]BusinessEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := q.QueryContext(ctx,
		`SELECT seq, kind, object_id, payload_json, created_at
		   FROM business_events WHERE seq > ? ORDER BY seq ASC LIMIT ?`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("sqlite: read business events: %w", err)
	}
	defer rows.Close()
	var out []BusinessEvent
	for rows.Next() {
		var (
			ev     BusinessEvent
			object sql.NullString
		)
		if err := rows.Scan(&ev.Seq, &ev.Kind, &object, &ev.Payload, &ev.CreatedAt); err != nil {
			return nil, err
		}
		if object.Valid {
			v := object.String
			ev.ObjectID = &v
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// EventHighWater is the newest business event cursor, 0 when there is none.
func (s *Store) EventHighWater(ctx context.Context, q Querier) (int64, error) {
	return eventHighWater(ctx, q)
}

func eventHighWater(ctx context.Context, q Querier) (int64, error) {
	var seq sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT max(seq) FROM business_events`).Scan(&seq); err != nil {
		return 0, fmt.Errorf("sqlite: event high water: %w", err)
	}
	return seq.Int64, nil
}

// AppendAudit records one sanitized audit event.
func (s *Store) AppendAudit(ctx context.Context, q Querier, ev audit.Event, now int64) error {
	result := ev.Result
	switch result {
	case audit.ResultOK, audit.ResultDenied, audit.ResultFailed:
	default:
		result = audit.ResultFailed
	}
	var actor, object any
	if ev.ActorID != "" {
		actor = ev.ActorID
	}
	if ev.ObjectID != "" {
		object = ev.ObjectID
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO audit_events (id, request_id, actor_id, object_id, action, result, summary, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		uuid.NewString(), ev.RequestID, actor, object, ev.Action, result, audit.Redact(ev.Summary), now)
	if err != nil {
		return fmt.Errorf("sqlite: append audit: %w", err)
	}
	return nil
}

// AuditRecord is one stored audit row.
type AuditRecord struct {
	Seq       int64
	RequestID string
	ActorID   *string
	ObjectID  *string
	Action    string
	Result    string
	Summary   string
	CreatedAt int64
}

// AuditEvents returns audit rows in sequence order, filtered by action when it
// is not empty.
func (s *Store) AuditEvents(ctx context.Context, q Querier, action string, limit int) ([]AuditRecord, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	query := `SELECT seq, request_id, actor_id, object_id, action, result, summary, created_at FROM audit_events`
	var args []any
	if action != "" {
		query += ` WHERE action = ?`
		args = append(args, action)
	}
	query += ` ORDER BY seq ASC LIMIT ?`
	args = append(args, limit)

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite: read audit events: %w", err)
	}
	defer rows.Close()
	var out []AuditRecord
	for rows.Next() {
		var (
			rec    AuditRecord
			actor  sql.NullString
			object sql.NullString
		)
		if err := rows.Scan(&rec.Seq, &rec.RequestID, &actor, &object, &rec.Action, &rec.Result,
			&rec.Summary, &rec.CreatedAt); err != nil {
			return nil, err
		}
		if actor.Valid {
			v := actor.String
			rec.ActorID = &v
		}
		if object.Valid {
			v := object.String
			rec.ObjectID = &v
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// AuditHighWater is the newest audit sequence number, 0 when empty.
func (s *Store) AuditHighWater(ctx context.Context, q Querier) (int64, error) {
	return auditHighWater(ctx, q)
}

func auditHighWater(ctx context.Context, q Querier) (int64, error) {
	var seq sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT max(seq) FROM audit_events`).Scan(&seq); err != nil {
		return 0, fmt.Errorf("sqlite: audit high water: %w", err)
	}
	return seq.Int64, nil
}
