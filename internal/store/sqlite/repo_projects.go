package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Project is the stable project identity inside a workspace. `name` is not an
// identity: renaming a project never merges or splits projects.
type Project struct {
	ID           string
	WorkspaceID  string
	OwnerActorID string
	Name         string
	Revision     int64
	CreatedAt    int64
	UpdatedAt    int64
	ArchivedAt   *int64
}

// Repository is a logical repository inside a project.
type Repository struct {
	ID              string
	ProjectID       string
	LogicalKey      string
	DefaultBaseline *string
	Revision        int64
	CreatedAt       int64
	UpdatedAt       int64
	ArchivedAt      *int64
}

// InsertProject stores a new project at revision 1.
func (s *Store) InsertProject(ctx context.Context, q Querier, p Project) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO projects (id, workspace_id, owner_actor_id, name, revision, created_at, updated_at, archived_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.WorkspaceID, p.OwnerActorID, p.Name, p.Revision, p.CreatedAt, p.UpdatedAt, p.ArchivedAt)
	if err != nil {
		return fmt.Errorf("sqlite: insert project: %w", err)
	}
	return nil
}

// Project loads one project.
func (s *Store) Project(ctx context.Context, q Querier, id string) (*Project, error) {
	var (
		p        Project
		archived sql.NullInt64
	)
	err := q.QueryRowContext(ctx,
		`SELECT id, workspace_id, owner_actor_id, name, revision, created_at, updated_at, archived_at
		   FROM projects WHERE id = ?`, id).
		Scan(&p.ID, &p.WorkspaceID, &p.OwnerActorID, &p.Name, &p.Revision, &p.CreatedAt, &p.UpdatedAt, &archived)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read project: %w", err)
	}
	if archived.Valid {
		v := archived.Int64
		p.ArchivedAt = &v
	}
	return &p, nil
}

// ListProjects returns every project of a workspace ordered by creation time.
func (s *Store) ListProjects(ctx context.Context, q Querier, workspaceID string) ([]Project, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, workspace_id, owner_actor_id, name, revision, created_at, updated_at, archived_at
		   FROM projects WHERE workspace_id = ? AND archived_at IS NULL
		  ORDER BY created_at ASC, id ASC`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list projects: %w", err)
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		var (
			p        Project
			archived sql.NullInt64
		)
		if err := rows.Scan(&p.ID, &p.WorkspaceID, &p.OwnerActorID, &p.Name, &p.Revision,
			&p.CreatedAt, &p.UpdatedAt, &archived); err != nil {
			return nil, err
		}
		if archived.Valid {
			v := archived.Int64
			p.ArchivedAt = &v
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// UpdateProjectName renames a project and advances its revision. The revision
// comparison is repeated in the WHERE clause so a concurrent writer that got
// between the read and the write is rejected with ErrStaleRevision.
func (s *Store) UpdateProjectName(ctx context.Context, q Querier, id, name string, expectRevision, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE projects SET name = ?, revision = revision + 1, updated_at = ?
		  WHERE id = ? AND revision = ?`, name, now, id, expectRevision)
	if err != nil {
		return fmt.Errorf("sqlite: update project: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrStaleRevision
	}
	return nil
}

// InsertRepository stores a logical repository. A duplicate logical key inside
// one project is a conflict, not a silent merge.
func (s *Store) InsertRepository(ctx context.Context, q Querier, r Repository) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO repositories (id, project_id, logical_key, default_baseline, revision, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.ProjectID, r.LogicalKey, r.DefaultBaseline, r.Revision, r.CreatedAt, r.UpdatedAt)
	if err != nil {
		if isConstraintError(err, "repositories.project_id", "repositories.logical_key") {
			return fmt.Errorf("%w: logical key %q already exists in this project", ErrConflict, r.LogicalKey)
		}
		if isConstraintError(err, "repositories.project_id", "foreign key") {
			return fmt.Errorf("%w: project does not exist", ErrNotFound)
		}
		return fmt.Errorf("sqlite: insert repository: %w", err)
	}
	return nil
}

// ListRepositories returns the live (not archived) logical repositories of a
// project. An archived repository is hidden here; ListRepositoriesAll shows it
// with its original logical key and ArchivedAt set.
func (s *Store) ListRepositories(ctx context.Context, q Querier, projectID string) ([]Repository, error) {
	return s.ListRepositoriesAll(ctx, q, projectID, false)
}

// RepositoryAlias is one human confirmed remote alias of a logical repository.
type RepositoryAlias struct {
	ID            string
	RepoID        string
	ProjectID     string
	TrustedRemote string
	ConfirmedBy   string
	ConfirmedAt   int64
}

// ListRepositoryAliases returns every confirmed alias of a project ordered by
// confirmation time, then id. The empty result is a non-nil empty slice.
func (s *Store) ListRepositoryAliases(ctx context.Context, q Querier, projectID string) ([]RepositoryAlias, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, repo_id, project_id, trusted_remote, confirmed_by, confirmed_at
		   FROM repository_aliases WHERE project_id = ? ORDER BY confirmed_at ASC, id ASC`, projectID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list repository aliases: %w", err)
	}
	defer rows.Close()
	out := []RepositoryAlias{}
	for rows.Next() {
		var a RepositoryAlias
		if err := rows.Scan(&a.ID, &a.RepoID, &a.ProjectID, &a.TrustedRemote, &a.ConfirmedBy, &a.ConfirmedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// ReleaseArchivedRepositoryAliases drops the alias rows one trusted remote
// still holds for archived logical repositories of a project, and reports the
// repositories it released the remote from so a caller can leave an audit
// trace.
//
// An archived logical repository keeps its history, its bindings and its
// distributions, but it no longer owns a remote: the unique index
// one_repository_per_remote (project_id, trusted_remote) is there to keep two
// live logical repositories of one project from sharing a remote, not to let an
// archived one hold that remote forever (#85). Only rows whose owner repository
// has archived_at set are removed; a live owner is never touched.
func (s *Store) ReleaseArchivedRepositoryAliases(ctx context.Context, q Querier, projectID, remote string) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT ra.repo_id
		   FROM repository_aliases ra
		   JOIN repositories r ON r.id = ra.repo_id AND r.project_id = ra.project_id
		  WHERE ra.project_id = ? AND ra.trusted_remote = ? AND r.archived_at IS NOT NULL
		  ORDER BY ra.confirmed_at ASC, ra.id ASC`, projectID, remote)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list released repository aliases: %w", err)
	}
	released := []string{}
	for rows.Next() {
		var repoID string
		if err := rows.Scan(&repoID); err != nil {
			rows.Close()
			return nil, err
		}
		released = append(released, repoID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(released) == 0 {
		return released, nil
	}
	if _, err := q.ExecContext(ctx,
		`DELETE FROM repository_aliases
		  WHERE project_id = ? AND trusted_remote = ?
		    AND repo_id IN (SELECT id FROM repositories WHERE project_id = ? AND archived_at IS NOT NULL)`,
		projectID, remote, projectID); err != nil {
		return nil, fmt.Errorf("sqlite: release archived repository aliases: %w", err)
	}
	return released, nil
}

// InsertRepositoryAlias records a human confirmed remote alias. The composite
// foreign key (repo_id, project_id) rejects an alias that claims a different
// project than the one that owns the repository.
//
// Alias rows an archived repository of the same project still holds for this
// remote are released first, in the caller's transaction, so an archived
// logical repository cannot keep a remote occupied: the unique index
// one_repository_per_remote refuses two live repositories of one project that
// claim the same remote, and that refusal is unchanged (fork never merges by
// name or by remote, §3.2).
func (s *Store) InsertRepositoryAlias(ctx context.Context, q Querier, id, repoID, projectID, remote, confirmedBy string, now int64) error {
	if _, err := s.ReleaseArchivedRepositoryAliases(ctx, q, projectID, remote); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO repository_aliases (id, repo_id, project_id, trusted_remote, confirmed_by, confirmed_at)
		 VALUES (?, ?, ?, ?, ?, ?)`, id, repoID, projectID, remote, confirmedBy, now)
	if err != nil {
		if isConstraintError(err, "foreign key") {
			return fmt.Errorf("%w: repository %s does not belong to project %s", ErrConflict, repoID, projectID)
		}
		if isConstraintError(err) {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert repository alias: %w", err)
	}
	return nil
}
