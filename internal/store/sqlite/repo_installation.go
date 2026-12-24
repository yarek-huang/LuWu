package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// InstallMode is the write authority of this control installation.
type InstallMode string

const (
	// ModeActive may write. A fresh install starts here.
	ModeActive InstallMode = "active"
	// ModeRecovery is the read-only recovery guard: a copied or restored
	// database never inherits write authority (§11.3).
	ModeRecovery InstallMode = "recovery"
)

// Installation is the single row describing this control installation.
type Installation struct {
	ID          string
	Mode        InstallMode
	CreatedAt   int64
	ActivatedAt *int64
	UpdatedAt   int64
}

// Actor is a local actor. The personal edition has exactly one.
type Actor struct {
	ID          string
	DisplayName string
	CreatedAt   int64
}

// Workspace is the ownership boundary of a project.
type Workspace struct {
	ID           string
	OwnerActorID string
	Kind         string
	DisplayName  string
	CreatedAt    int64
}

// Identity is the personal actor and its single workspace.
type Identity struct {
	Actor     Actor
	Workspace Workspace
}

// Installation returns the control installation row, or ErrNotFound when the
// database is empty.
func (s *Store) Installation(ctx context.Context, q Querier) (*Installation, error) {
	var (
		in      Installation
		mode    string
		actv    sql.NullInt64
		created int64
		updated int64
		ignored int
	)
	row := q.QueryRowContext(ctx,
		`SELECT singleton, installation_id, mode, created_at, activated_at, updated_at FROM installation WHERE singleton = 1`)
	if err := row.Scan(&ignored, &in.ID, &mode, &created, &actv, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read installation: %w", err)
	}
	in.Mode = InstallMode(mode)
	in.CreatedAt = created
	in.UpdatedAt = updated
	if actv.Valid {
		v := actv.Int64
		in.ActivatedAt = &v
	}
	return &in, nil
}

// InsertInstallation writes the installation row for a brand new database.
func (s *Store) InsertInstallation(ctx context.Context, q Querier, id string, mode InstallMode, now int64) error {
	var activated any
	if mode == ModeActive {
		activated = now
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO installation (singleton, installation_id, mode, created_at, activated_at, updated_at)
		 VALUES (1, ?, ?, ?, ?, ?)`, id, string(mode), now, activated, now)
	if err != nil {
		return fmt.Errorf("sqlite: insert installation: %w", err)
	}
	return nil
}

// TakeInstallation assigns a new identity to an existing database that was
// restored or copied. The new installation starts in recovery mode: it is a
// different installation and must not inherit write authority.
func (s *Store) TakeInstallation(ctx context.Context, q Querier, newID string, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE installation
		    SET installation_id = ?, mode = 'recovery', activated_at = NULL, updated_at = ?
		  WHERE singleton = 1`, newID, now)
	if err != nil {
		return fmt.Errorf("sqlite: take installation: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	return nil
}

// ActivateInstallation leaves recovery mode after an explicit user decision.
func (s *Store) ActivateInstallation(ctx context.Context, q Querier, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE installation
		    SET mode = 'active', activated_at = ?, updated_at = ?
		  WHERE singleton = 1 AND mode = 'recovery'`, now, now)
	if err != nil {
		return fmt.Errorf("sqlite: activate installation: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	return nil
}

// EnsurePersonalIdentity creates the personal actor and workspace once and
// returns them on every later call.
func (s *Store) EnsurePersonalIdentity(ctx context.Context, q Querier, now int64) (Identity, error) {
	var id Identity
	err := q.QueryRowContext(ctx,
		`SELECT a.id, a.display_name, a.created_at, w.id, w.kind, w.display_name, w.created_at
		   FROM actors a JOIN workspaces w ON w.owner_actor_id = a.id
		  ORDER BY a.created_at ASC, a.id ASC LIMIT 1`).
		Scan(&id.Actor.ID, &id.Actor.DisplayName, &id.Actor.CreatedAt,
			&id.Workspace.ID, &id.Workspace.Kind, &id.Workspace.DisplayName, &id.Workspace.CreatedAt)
	if err == nil {
		id.Workspace.OwnerActorID = id.Actor.ID
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Identity{}, fmt.Errorf("sqlite: read personal identity: %w", err)
	}

	id.Actor = Actor{ID: uuid.NewString(), DisplayName: "个人", CreatedAt: now}
	id.Workspace = Workspace{
		ID:           uuid.NewString(),
		OwnerActorID: id.Actor.ID,
		Kind:         "personal",
		DisplayName:  "个人空间",
		CreatedAt:    now,
	}
	if _, err := q.ExecContext(ctx,
		`INSERT INTO actors (id, display_name, created_at) VALUES (?, ?, ?)`,
		id.Actor.ID, id.Actor.DisplayName, id.Actor.CreatedAt); err != nil {
		return Identity{}, fmt.Errorf("sqlite: insert actor: %w", err)
	}
	if _, err := q.ExecContext(ctx,
		`INSERT INTO workspaces (id, owner_actor_id, kind, display_name, created_at) VALUES (?, ?, ?, ?, ?)`,
		id.Workspace.ID, id.Workspace.OwnerActorID, id.Workspace.Kind, id.Workspace.DisplayName, id.Workspace.CreatedAt); err != nil {
		return Identity{}, fmt.Errorf("sqlite: insert workspace: %w", err)
	}
	return id, nil
}
