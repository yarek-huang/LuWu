package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// OperatorPassword is the slow hash of the optional administrator password of
// one installation. Only the salt and the derived hash are stored; the
// password itself is never a column of any table.
type OperatorPassword struct {
	InstallationID string
	Algorithm      string
	Iterations     int
	Salt           []byte
	Hash           []byte
	CreatedAt      int64
	UpdatedAt      int64
}

// GetOperatorPassword reads the password record of one installation. A missing
// row (ErrNotFound) means no password is set: the printed bootstrap credential
// is then the only way in.
func (s *Store) GetOperatorPassword(ctx context.Context, q Querier, installationID string) (*OperatorPassword, error) {
	var p OperatorPassword
	err := q.QueryRowContext(ctx,
		`SELECT installation_id, algorithm, iterations, salt, password_hash, created_at, updated_at
		   FROM operator_passwords WHERE installation_id = ?`, installationID).
		Scan(&p.InstallationID, &p.Algorithm, &p.Iterations, &p.Salt, &p.Hash, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read operator password: %w", err)
	}
	return &p, nil
}

// UpsertOperatorPassword writes the password record of an installation,
// replacing any previous one. created_at of the first record is kept so the
// row still says when the password was first set.
func (s *Store) UpsertOperatorPassword(ctx context.Context, q Querier, p OperatorPassword) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO operator_passwords
		   (installation_id, algorithm, iterations, salt, password_hash, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (installation_id) DO UPDATE SET
		   algorithm     = excluded.algorithm,
		   iterations    = excluded.iterations,
		   salt          = excluded.salt,
		   password_hash = excluded.password_hash,
		   updated_at    = excluded.updated_at`,
		p.InstallationID, p.Algorithm, p.Iterations, p.Salt, p.Hash, p.CreatedAt, p.UpdatedAt)
	if err != nil {
		return fmt.Errorf("sqlite: upsert operator password: %w", err)
	}
	return nil
}

// DeleteOperatorPassword removes the password record of one installation. The
// boolean reports whether a record existed, so a caller can tell "cleared" from
// "there was nothing to clear".
func (s *Store) DeleteOperatorPassword(ctx context.Context, q Querier, installationID string) (bool, error) {
	res, err := q.ExecContext(ctx,
		`DELETE FROM operator_passwords WHERE installation_id = ?`, installationID)
	if err != nil {
		return false, fmt.Errorf("sqlite: delete operator password: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// DeleteAllOperatorPasswords removes every password record, whatever
// installation it belonged to. A restored or copied database gets a new
// installation identity, so the previous password must not be inherited: this
// pass makes that explicit instead of relying on the identity mismatch alone.
func (s *Store) DeleteAllOperatorPasswords(ctx context.Context, q Querier) (int64, error) {
	res, err := q.ExecContext(ctx, `DELETE FROM operator_passwords`)
	if err != nil {
		return 0, fmt.Errorf("sqlite: delete operator passwords: %w", err)
	}
	return res.RowsAffected()
}
