package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// BootstrapToken is a single use credential exchanged for a browser session.
// Only the digest is persisted.
type BootstrapToken struct {
	ID             string
	InstallationID string
	Hash           []byte
	CreatedAt      int64
	ExpiresAt      int64
	UsedAt         *int64
	UsedSessionID  *string
}

// InsertBootstrapToken stores a freshly generated bootstrap credential.
func (s *Store) InsertBootstrapToken(ctx context.Context, q Querier, t BootstrapToken) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO session_bootstrap_tokens (id, installation_id, token_hash, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?)`, t.ID, t.InstallationID, t.Hash, t.CreatedAt, t.ExpiresAt)
	if err != nil {
		return fmt.Errorf("sqlite: insert bootstrap token: %w", err)
	}
	return nil
}

// BootstrapTokenByHash looks a credential up by digest.
func (s *Store) BootstrapTokenByHash(ctx context.Context, q Querier, hash []byte) (*BootstrapToken, error) {
	var (
		t    BootstrapToken
		used sql.NullInt64
		sess sql.NullString
	)
	err := q.QueryRowContext(ctx,
		`SELECT id, installation_id, token_hash, created_at, expires_at, used_at, used_session_id
		   FROM session_bootstrap_tokens WHERE token_hash = ?`, hash).
		Scan(&t.ID, &t.InstallationID, &t.Hash, &t.CreatedAt, &t.ExpiresAt, &used, &sess)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read bootstrap token: %w", err)
	}
	if used.Valid {
		v := used.Int64
		t.UsedAt = &v
	}
	if sess.Valid {
		v := sess.String
		t.UsedSessionID = &v
	}
	return &t, nil
}

// ConsumeBootstrapToken marks the credential used. The conditional UPDATE is
// the single use gate: exactly one caller can observe one affected row, no
// matter how many requests arrive at the same time.
func (s *Store) ConsumeBootstrapToken(ctx context.Context, q Querier, id string, now int64, sessionID string) (bool, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE session_bootstrap_tokens
		    SET used_at = ?, used_session_id = ?
		  WHERE id = ? AND used_at IS NULL AND expires_at > ?`, now, sessionID, id, now)
	if err != nil {
		return false, fmt.Errorf("sqlite: consume bootstrap token: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// ExpireOpenBootstrapTokens invalidates every unused credential. Used when a
// restored copy must not honour credentials issued by the previous install.
func (s *Store) ExpireOpenBootstrapTokens(ctx context.Context, q Querier, now int64) (int64, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE session_bootstrap_tokens SET expires_at = ? WHERE used_at IS NULL AND expires_at > ?`, now, now)
	if err != nil {
		return 0, fmt.Errorf("sqlite: expire bootstrap tokens: %w", err)
	}
	return res.RowsAffected()
}

// Session is a browser session. The cookie value is stored as a digest only.
type Session struct {
	ID             string
	InstallationID string
	ActorID        string
	TokenHash      []byte
	CSRFToken      string
	CreatedAt      int64
	LastSeenAt     int64
	ExpiresAt      int64
	RevokedAt      *int64
	RevokedReason  string
}

// InsertSession stores a new browser session.
func (s *Store) InsertSession(ctx context.Context, q Querier, sess Session) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO browser_sessions
		   (id, installation_id, actor_id, token_hash, csrf_token, created_at, last_seen_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		sess.ID, sess.InstallationID, sess.ActorID, sess.TokenHash, sess.CSRFToken,
		sess.CreatedAt, sess.LastSeenAt, sess.ExpiresAt)
	if err != nil {
		if isConstraintError(err, "browser_sessions.token_hash") {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert session: %w", err)
	}
	return nil
}

// SessionByTokenHash resolves the cookie digest to a session.
func (s *Store) SessionByTokenHash(ctx context.Context, q Querier, hash []byte) (*Session, error) {
	var (
		sess    Session
		revoked sql.NullInt64
		reason  sql.NullString
	)
	err := q.QueryRowContext(ctx,
		`SELECT id, installation_id, actor_id, token_hash, csrf_token, created_at, last_seen_at,
		        expires_at, revoked_at, revoked_reason
		   FROM browser_sessions WHERE token_hash = ?`, hash).
		Scan(&sess.ID, &sess.InstallationID, &sess.ActorID, &sess.TokenHash, &sess.CSRFToken,
			&sess.CreatedAt, &sess.LastSeenAt, &sess.ExpiresAt, &revoked, &reason)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read session: %w", err)
	}
	if revoked.Valid {
		v := revoked.Int64
		sess.RevokedAt = &v
	}
	sess.RevokedReason = reason.String
	return &sess, nil
}

// TouchSession records activity so idle expiry works.
func (s *Store) TouchSession(ctx context.Context, q Querier, id string, now int64) error {
	_, err := q.ExecContext(ctx, `UPDATE browser_sessions SET last_seen_at = ? WHERE id = ?`, now, id)
	if err != nil {
		return fmt.Errorf("sqlite: touch session: %w", err)
	}
	return nil
}

// RevokeSession ends one session. The cookie stays invalid even if it is sent
// again, because every lookup checks revoked_at.
func (s *Store) RevokeSession(ctx context.Context, q Querier, id string, now int64, reason string) (bool, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE browser_sessions SET revoked_at = ?, revoked_reason = ? WHERE id = ? AND revoked_at IS NULL`,
		now, reason, id)
	if err != nil {
		return false, fmt.Errorf("sqlite: revoke session: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// RevokeAllSessions ends every live session. A restored copy of the database
// must invalidate the sessions the previous installation handed out.
func (s *Store) RevokeAllSessions(ctx context.Context, q Querier, now int64, reason string) (int64, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE browser_sessions SET revoked_at = ?, revoked_reason = ? WHERE revoked_at IS NULL`, now, reason)
	if err != nil {
		return 0, fmt.Errorf("sqlite: revoke all sessions: %w", err)
	}
	return res.RowsAffected()
}

// Ticket is a single use WebSocket handshake credential.
type Ticket struct {
	ID               string
	BrowserSessionID string
	Kind             string
	TargetID         *string
	Hash             []byte
	CreatedAt        int64
	ExpiresAt        int64
	ConsumedAt       *int64
}

// InsertTicket stores a freshly issued ticket.
func (s *Store) InsertTicket(ctx context.Context, q Querier, t Ticket) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO ws_tickets (id, browser_session_id, kind, target_id, ticket_hash, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.BrowserSessionID, t.Kind, t.TargetID, t.Hash, t.CreatedAt, t.ExpiresAt)
	if err != nil {
		return fmt.Errorf("sqlite: insert ticket: %w", err)
	}
	return nil
}

// TicketByHash resolves a presented ticket.
func (s *Store) TicketByHash(ctx context.Context, q Querier, hash []byte) (*Ticket, error) {
	var (
		t        Ticket
		target   sql.NullString
		consumed sql.NullInt64
	)
	err := q.QueryRowContext(ctx,
		`SELECT id, browser_session_id, kind, target_id, ticket_hash, created_at, expires_at, consumed_at
		   FROM ws_tickets WHERE ticket_hash = ?`, hash).
		Scan(&t.ID, &t.BrowserSessionID, &t.Kind, &target, &t.Hash, &t.CreatedAt, &t.ExpiresAt, &consumed)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read ticket: %w", err)
	}
	if target.Valid {
		v := target.String
		t.TargetID = &v
	}
	if consumed.Valid {
		v := consumed.Int64
		t.ConsumedAt = &v
	}
	return &t, nil
}

// ConsumeTicket marks a ticket used. Like the bootstrap token, the conditional
// UPDATE is what makes the ticket single use under concurrency.
func (s *Store) ConsumeTicket(ctx context.Context, q Querier, id string, now int64) (bool, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE ws_tickets SET consumed_at = ? WHERE id = ? AND consumed_at IS NULL AND expires_at > ?`, now, id, now)
	if err != nil {
		return false, fmt.Errorf("sqlite: consume ticket: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// RevokeAllTickets invalidates every ticket, used or not.
func (s *Store) RevokeAllTickets(ctx context.Context, q Querier, now int64) (int64, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE ws_tickets SET consumed_at = ? WHERE consumed_at IS NULL`, now)
	if err != nil {
		return 0, fmt.Errorf("sqlite: revoke tickets: %w", err)
	}
	return res.RowsAffected()
}

// RevokeSessionTickets invalidates every unconsumed ticket of one session.
func (s *Store) RevokeSessionTickets(ctx context.Context, q Querier, browserSessionID string, now int64) (int64, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE ws_tickets SET consumed_at = ? WHERE browser_session_id = ? AND consumed_at IS NULL`,
		now, browserSessionID)
	if err != nil {
		return 0, fmt.Errorf("sqlite: revoke session tickets: %w", err)
	}
	return res.RowsAffected()
}

// SessionByID loads one session row.
func (s *Store) SessionByID(ctx context.Context, q Querier, id string) (*Session, error) {
	var (
		sess    Session
		revoked sql.NullInt64
		reason  sql.NullString
	)
	err := q.QueryRowContext(ctx,
		`SELECT id, installation_id, actor_id, token_hash, csrf_token, created_at, last_seen_at,
		        expires_at, revoked_at, revoked_reason
		   FROM browser_sessions WHERE id = ?`, id).
		Scan(&sess.ID, &sess.InstallationID, &sess.ActorID, &sess.TokenHash, &sess.CSRFToken,
			&sess.CreatedAt, &sess.LastSeenAt, &sess.ExpiresAt, &revoked, &reason)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read session: %w", err)
	}
	if revoked.Valid {
		v := revoked.Int64
		sess.RevokedAt = &v
	}
	sess.RevokedReason = reason.String
	return &sess, nil
}
