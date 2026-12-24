package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// PairingCredential is a short lived, single use credential a logged in
// browser session issues so another end can pair with the service. Only the
// digest is persisted: the plain value is handed to the caller once and is
// never a column of this table.
type PairingCredential struct {
	ID              string
	InstallationID  string
	IssuedBySession string
	Hash            []byte
	CreatedAt       int64
	ExpiresAt       int64
	UsedAt          *int64
	UsedSessionID   *string
	RevokedAt       *int64
	RevokedReason   string
}

// InsertPairingCredential stores a freshly issued pairing credential. The
// partial unique index on (issued_by_session) makes a second open credential
// of the same session a constraint error, so the caller must retire the
// previous one in the same transaction.
func (s *Store) InsertPairingCredential(ctx context.Context, q Querier, c PairingCredential) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO pairing_credentials
		   (id, installation_id, issued_by_session, credential_hash, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		c.ID, c.InstallationID, c.IssuedBySession, c.Hash, c.CreatedAt, c.ExpiresAt)
	if err != nil {
		if isConstraintError(err, "pairing_credentials.credential_hash") {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert pairing credential: %w", err)
	}
	return nil
}

// PairingCredentialByHash looks a presented credential up by digest.
func (s *Store) PairingCredentialByHash(ctx context.Context, q Querier, hash []byte) (*PairingCredential, error) {
	var (
		c       PairingCredential
		used    sql.NullInt64
		session sql.NullString
		revoked sql.NullInt64
		reason  sql.NullString
	)
	err := q.QueryRowContext(ctx,
		`SELECT id, installation_id, issued_by_session, credential_hash, created_at, expires_at,
		        used_at, used_session_id, revoked_at, revoked_reason
		   FROM pairing_credentials WHERE credential_hash = ?`, hash).
		Scan(&c.ID, &c.InstallationID, &c.IssuedBySession, &c.Hash, &c.CreatedAt, &c.ExpiresAt,
			&used, &session, &revoked, &reason)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read pairing credential: %w", err)
	}
	if used.Valid {
		v := used.Int64
		c.UsedAt = &v
	}
	if session.Valid {
		v := session.String
		c.UsedSessionID = &v
	}
	if revoked.Valid {
		v := revoked.Int64
		c.RevokedAt = &v
	}
	c.RevokedReason = reason.String
	return &c, nil
}

// RevokeOpenPairingCredentials retires every unused credential of one issuing
// session. Logout and rotation call it so a credential that was handed out
// before the session ended cannot be redeemed afterwards, even before the
// redemption liveness check would notice.
func (s *Store) RevokeOpenPairingCredentials(ctx context.Context, q Querier, issuedBySession string, now int64, reason string) (int64, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE pairing_credentials SET revoked_at = ?, revoked_reason = ?
		  WHERE issued_by_session = ? AND used_at IS NULL AND revoked_at IS NULL`,
		now, reason, issuedBySession)
	if err != nil {
		return 0, fmt.Errorf("sqlite: revoke pairing credentials: %w", err)
	}
	return res.RowsAffected()
}

// RevokeAllPairingCredentials retires every unused pairing credential. A
// restored copy of the database must not honour credentials issued by the
// previous installation.
func (s *Store) RevokeAllPairingCredentials(ctx context.Context, q Querier, now int64, reason string) (int64, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE pairing_credentials SET revoked_at = ?, revoked_reason = ?
		  WHERE used_at IS NULL AND revoked_at IS NULL`, now, reason)
	if err != nil {
		return 0, fmt.Errorf("sqlite: revoke all pairing credentials: %w", err)
	}
	return res.RowsAffected()
}

// ConsumePairingCredential burns a pairing credential, but only for a session
// that is live and bound to the current installation.
//
// Like the WebSocket ticket handshake, the credential alone is not enough. It
// was issued by a session, so redemption reads that session in the same
// write transaction and refuses when it has been revoked (logout, rotation,
// restore), has expired, has gone idle, or belongs to a previous installation.
// A refusal never burns the credential; only the winning caller's conditional
// UPDATE sets used_at.
func (s *Store) ConsumePairingCredential(ctx context.Context, q Querier, c PairingConsumeRequest) (PairingRedemption, error) {
	var out PairingRedemption

	cred, err := s.PairingCredentialByHash(ctx, q, c.Hash)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			out.Rejection = PairingUnknown
			return out, nil
		}
		return out, err
	}
	out.Credential = cred

	switch {
	case cred.UsedAt != nil:
		out.Rejection = PairingSpent
	case cred.RevokedAt != nil:
		out.Rejection = PairingRevoked
	case c.Now >= cred.ExpiresAt:
		out.Rejection = PairingExpired
	}
	if out.Rejection != PairingAccepted {
		return out, nil
	}

	issuer, err := s.SessionByID(ctx, q, cred.IssuedBySession)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			out.Rejection = PairingIssuerGone
			return out, nil
		}
		return out, err
	}
	out.Issuer = issuer
	switch {
	case issuer.RevokedAt != nil:
		out.Rejection = PairingIssuerGone
	case c.Now >= issuer.ExpiresAt:
		out.Rejection = PairingIssuerGone
	case c.IdleTTLMS > 0 && c.Now-issuer.LastSeenAt >= c.IdleTTLMS:
		out.Rejection = PairingIssuerGone
	}
	if out.Rejection != PairingAccepted {
		return out, nil
	}

	inst, err := s.Installation(ctx, q)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			out.Rejection = PairingInstallationStale
			return out, nil
		}
		return out, err
	}
	out.Installation = inst
	if cred.InstallationID != inst.ID || issuer.InstallationID != inst.ID {
		out.Rejection = PairingInstallationStale
		return out, nil
	}

	// The conditional UPDATE is the single use gate: exactly one redeemer can
	// observe one affected row, no matter how many requests arrive at once.
	res, err := q.ExecContext(ctx,
		`UPDATE pairing_credentials SET used_at = ?, used_session_id = ?
		  WHERE id = ? AND used_at IS NULL AND revoked_at IS NULL AND expires_at > ?`,
		c.Now, c.SessionID, cred.ID, c.Now)
	if err != nil {
		return out, fmt.Errorf("sqlite: consume pairing credential: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return out, err
	}
	if n != 1 {
		out.Rejection = PairingSpent
		return out, nil
	}
	out.Consumed = true
	return out, nil
}

// PairingRejection names why a pairing credential was refused. The empty value
// means it was burned for a live issuing session.
type PairingRejection string

const (
	PairingAccepted PairingRejection = ""
	// The credential itself is unusable.
	PairingUnknown PairingRejection = "credential_unknown"
	PairingSpent   PairingRejection = "credential_spent"
	PairingExpired PairingRejection = "credential_expired"
	PairingRevoked PairingRejection = "credential_revoked"
	// The session that issued the credential is no longer live: it logged out,
	// was rotated, went idle or expired. Its unused credentials die with it.
	PairingIssuerGone PairingRejection = "issuer_session_gone"
	// The credential or its issuer belongs to a previous installation.
	PairingInstallationStale PairingRejection = "installation_stale"
)

// PairingConsumeRequest is the input of ConsumePairingCredential: the digest
// of the presented credential and the session the redemption will create.
type PairingConsumeRequest struct {
	Hash      []byte
	SessionID string
	Now       int64
	// IdleTTLMS is the idle window of the issuing session; 0 disables the check.
	IdleTTLMS int64
}

// PairingRedemption is the outcome of one redemption attempt.
type PairingRedemption struct {
	Credential   *PairingCredential
	Issuer       *Session
	Installation *Installation
	Rejection    PairingRejection
	Consumed     bool
}
