package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// BootstrapToken is a single use credential exchanged for a browser session.
// Only the digest is persisted.
//
// UntilFirstSession marks a credential issued while the installation had no
// live session at all: it stays valid until it is used, and the moment any
// session is established (bootstrap or password) every unused one of them is
// retired (see ExpireFirstSessionBootstrapTokens). It is how an operator who
// is still setting up a fresh machine never gets locked out by the 30 minute
// window, without leaving a permanent door open.
type BootstrapToken struct {
	ID                string
	InstallationID    string
	Hash              []byte
	CreatedAt         int64
	ExpiresAt         int64
	UsedAt            *int64
	UsedSessionID     *string
	UntilFirstSession bool
}

// InsertBootstrapToken stores a freshly generated bootstrap credential.
func (s *Store) InsertBootstrapToken(ctx context.Context, q Querier, t BootstrapToken) error {
	until := 0
	if t.UntilFirstSession {
		until = 1
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO session_bootstrap_tokens
		   (id, installation_id, token_hash, created_at, expires_at, until_first_session)
		 VALUES (?, ?, ?, ?, ?, ?)`, t.ID, t.InstallationID, t.Hash, t.CreatedAt, t.ExpiresAt, until)
	if err != nil {
		return fmt.Errorf("sqlite: insert bootstrap token: %w", err)
	}
	return nil
}

// BootstrapTokenByHash looks a credential up by digest.
func (s *Store) BootstrapTokenByHash(ctx context.Context, q Querier, hash []byte) (*BootstrapToken, error) {
	var (
		t     BootstrapToken
		used  sql.NullInt64
		sess  sql.NullString
		until int
	)
	err := q.QueryRowContext(ctx,
		`SELECT id, installation_id, token_hash, created_at, expires_at, used_at, used_session_id,
		        until_first_session
		   FROM session_bootstrap_tokens WHERE token_hash = ?`, hash).
		Scan(&t.ID, &t.InstallationID, &t.Hash, &t.CreatedAt, &t.ExpiresAt, &used, &sess, &until)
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
	t.UntilFirstSession = until != 0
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

// ExpireFirstSessionBootstrapTokens retires every unused credential that was
// issued for an installation with no session yet. It runs in the same
// transaction that creates the first session (bootstrap or password), so the
// door that stayed open for the operator closes behind the first one through
// it: a credential printed at startup can no longer be replayed once the
// operator is logged in.
func (s *Store) ExpireFirstSessionBootstrapTokens(ctx context.Context, q Querier, now int64) (int64, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE session_bootstrap_tokens SET expires_at = ?
		  WHERE used_at IS NULL AND until_first_session = 1 AND expires_at > ?`, now, now)
	if err != nil {
		return 0, fmt.Errorf("sqlite: expire first session bootstrap tokens: %w", err)
	}
	return res.RowsAffected()
}

// CountLiveSessions counts the sessions of one installation that are still
// usable at now: not revoked, not past their expiry and, when idleTTLMS is
// positive, not idle past that window. A count of zero is what tells a
// starting service that nobody has logged in yet (see
// BootstrapToken.UntilFirstSession).
func (s *Store) CountLiveSessions(ctx context.Context, q Querier, installationID string, now, idleTTLMS int64) (int64, error) {
	query := `SELECT count(*) FROM browser_sessions
	           WHERE installation_id = ? AND revoked_at IS NULL AND expires_at > ?`
	args := []any{installationID, now}
	if idleTTLMS > 0 {
		query += ` AND last_seen_at + ? > ?`
		args = append(args, idleTTLMS, now)
	}
	var n int64
	if err := q.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("sqlite: count live sessions: %w", err)
	}
	return n, nil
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
	return s.ticketWhere(ctx, q, "ticket_hash = ?", hash)
}

// TicketByID loads one ticket row. A replay of a ticket request reads it to
// tell a still live ticket from one that was consumed or has expired.
func (s *Store) TicketByID(ctx context.Context, q Querier, id string) (*Ticket, error) {
	return s.ticketWhere(ctx, q, "id = ?", id)
}

// ticketWhere is the shared single row read of ws_tickets.
func (s *Store) ticketWhere(ctx context.Context, q Querier, where string, arg any) (*Ticket, error) {
	var (
		t        Ticket
		target   sql.NullString
		consumed sql.NullInt64
	)
	err := q.QueryRowContext(ctx,
		`SELECT id, browser_session_id, kind, target_id, ticket_hash, created_at, expires_at, consumed_at
		   FROM ws_tickets WHERE `+where, arg).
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

// HandshakeRejection names why a WebSocket handshake was refused. The empty
// value means the ticket was burned for a live session and the stream may
// open.
type HandshakeRejection string

const (
	HandshakeAccepted HandshakeRejection = ""
	// The ticket itself is unusable.
	HandshakeTicketUnknown HandshakeRejection = "ticket_unknown"
	HandshakeTicketSpent   HandshakeRejection = "ticket_spent"
	HandshakeTicketExpired HandshakeRejection = "ticket_expired"
	HandshakeTicketKind    HandshakeRejection = "ticket_kind_mismatch"
	// HandshakeTicketTarget means the ticket was issued for another target
	// (another terminal session) than the one the handshake asked for.
	HandshakeTicketTarget HandshakeRejection = "ticket_target_mismatch"
	// The cookie the handshake carried does not prove the session that owns
	// the ticket.
	HandshakeSessionUnknown    HandshakeRejection = "session_unknown"
	HandshakeSessionMismatch   HandshakeRejection = "session_mismatch"
	HandshakeSessionRevoked    HandshakeRejection = "session_revoked"
	HandshakeSessionExpired    HandshakeRejection = "session_expired"
	HandshakeSessionIdle       HandshakeRejection = "session_idle"
	HandshakeInstallationStale HandshakeRejection = "installation_stale"
)

// TicketHandshakeRequest is the input of ConsumeTicketForSession: the ticket
// and the session cookie the handshake presented, never a plain credential.
type TicketHandshakeRequest struct {
	TicketHash []byte
	CookieHash []byte
	// Kind is the stream the caller wants; a ticket for another stream is
	// refused instead of being burned.
	Kind string
	// TargetID, when set, is the object the caller wants to reach. A ticket
	// issued for another target is refused and stays unburned.
	TargetID string
	Now      int64
	// IdleTTLMS is the idle window of a session; 0 disables the idle check.
	IdleTTLMS int64
}

// TicketHandshake is the outcome of one handshake attempt. Consumed is true
// only when this call burned the ticket.
type TicketHandshake struct {
	Ticket    *Ticket
	Session   *Session
	Rejection HandshakeRejection
	Consumed  bool
}

// ConsumeTicketForSession binds a stream handshake to the browser session that
// owns it and burns the ticket, all inside the caller's write transaction.
//
// The ticket alone is never enough. It travels in a URL and can outlive the
// page that asked for it, so the handshake must also present the session
// cookie the ticket was issued to: the digest has to resolve to the very same
// session, and that session has to be live — not revoked (logout, rotation,
// restore), not past its expiry and not past its idle window.
//
// Because the whole decision runs on one committed snapshot, a rotation, a
// logout or an idle timeout cannot slip between the checks and the burn: the
// conditional UPDATE and the session read see the same state. A refusal never
// consumes the ticket, so a hostile caller cannot spend somebody else's
// ticket, and the ticket stays usable by its real owner.
func (s *Store) ConsumeTicketForSession(ctx context.Context, q Querier, in TicketHandshakeRequest) (TicketHandshake, error) {
	var out TicketHandshake

	ticket, err := s.TicketByHash(ctx, q, in.TicketHash)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			out.Rejection = HandshakeTicketUnknown
			return out, nil
		}
		return out, err
	}
	out.Ticket = ticket

	sess, err := s.SessionByTokenHash(ctx, q, in.CookieHash)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			out.Rejection = HandshakeSessionUnknown
			return out, nil
		}
		return out, err
	}
	out.Session = sess

	switch {
	case ticket.ConsumedAt != nil:
		out.Rejection = HandshakeTicketSpent
	case in.Now >= ticket.ExpiresAt:
		out.Rejection = HandshakeTicketExpired
	case in.Kind != "" && ticket.Kind != in.Kind:
		out.Rejection = HandshakeTicketKind
	case in.TargetID != "" && (ticket.TargetID == nil || *ticket.TargetID != in.TargetID):
		out.Rejection = HandshakeTicketTarget
	case sess.ID != ticket.BrowserSessionID:
		// A ticket is worthless to any other session, even a live one.
		out.Rejection = HandshakeSessionMismatch
	case sess.RevokedAt != nil:
		out.Rejection = HandshakeSessionRevoked
	case in.Now >= sess.ExpiresAt:
		out.Rejection = HandshakeSessionExpired
	case in.IdleTTLMS > 0 && in.Now-sess.LastSeenAt >= in.IdleTTLMS:
		out.Rejection = HandshakeSessionIdle
	}
	if out.Rejection != HandshakeAccepted {
		return out, nil
	}

	inst, err := s.Installation(ctx, q)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			out.Rejection = HandshakeInstallationStale
			return out, nil
		}
		return out, err
	}
	if sess.InstallationID != inst.ID {
		// A restored copy cancels the sessions of the previous installation
		// even if a revocation did not reach this row.
		out.Rejection = HandshakeInstallationStale
		return out, nil
	}

	consumed, err := s.ConsumeTicket(ctx, q, ticket.ID, in.Now)
	if err != nil {
		return out, err
	}
	if !consumed {
		// The conditional UPDATE is the single use gate; losing it means a
		// concurrent handshake burned the ticket first.
		out.Rejection = HandshakeTicketSpent
		return out, nil
	}
	out.Consumed = true
	return out, nil
}

// SessionAlive reports whether a session that was valid when a stream opened
// is still valid: not revoked, not past its expiry, not idle and still bound
// to this installation. An open stream polls it so a logout, a rotation or an
// idle timeout ends the stream instead of letting it outlive its session.
func (s *Store) SessionAlive(ctx context.Context, q Querier, sessionID string, now, idleTTLMS int64) (bool, error) {
	sess, err := s.SessionByID(ctx, q, sessionID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if sess.RevokedAt != nil || now >= sess.ExpiresAt {
		return false, nil
	}
	if idleTTLMS > 0 && now-sess.LastSeenAt >= idleTTLMS {
		return false, nil
	}
	inst, err := s.Installation(ctx, q)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return sess.InstallationID == inst.ID, nil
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
