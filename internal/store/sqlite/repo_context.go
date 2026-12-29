package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Material is a project, bot or task document whose content lives in the local
// blob store. The row keeps identity, scope and the current revision only.
type Material struct {
	ID              string
	ProjectID       string
	Scope           string
	Name            string
	SourceRef       string
	Sensitivity     string
	CurrentRevision int64
	CreatedAt       int64
	UpdatedAt       int64
	ArchivedAt      *int64
}

// MaterialVersion is one fixed version of a material. Rows are append only, so
// a version a snapshot references can never be rewritten.
type MaterialVersion struct {
	ID            string
	MaterialID    string
	ProjectID     string
	Revision      int64
	ContentDigest string
	ByteSize      int64
	BlobRef       string
	Note          string
	ConfirmedBy   string
	CreatedAt     int64
}

// MaterialAuthorization is the explicit user decision that lets a sensitive
// material version be read into a context. It is bound to the exact version,
// so a new version starts unauthorised again.
type MaterialAuthorization struct {
	ID               string
	MaterialID       string
	MaterialRevision int64
	ContentDigest    string
	ActorID          string
	Reason           string
	AuthorizedAt     int64
	RevokedAt        *int64
}

// Binding is a logical repository checked out at one place on one node.
type Binding struct {
	ID            string
	ProjectID     string
	RepoID        string
	NodeID        string
	CanonicalPath string
	PathKey       string
	State         string
	ObservedHead  *string
	ObservedDirty *bool
	ObservedAt    *int64
	Revision      int64
	CreatedAt     int64
	UpdatedAt     int64
	ArchivedAt    *int64
}

// InsertMaterial stores a new material at revision 1 (the version row is added
// by InsertMaterialVersion in the same transaction).
func (s *Store) InsertMaterial(ctx context.Context, q Querier, m Material) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO materials (id, project_id, scope, name, source_ref, sensitivity,
		                        current_revision, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.ProjectID, m.Scope, m.Name, m.SourceRef, m.Sensitivity,
		m.CurrentRevision, m.CreatedAt, m.UpdatedAt)
	if err != nil {
		if isConstraintError(err, "materials.project_id", "materials.name") {
			return fmt.Errorf("%w: material %q already exists in this project", ErrConflict, m.Name)
		}
		return fmt.Errorf("sqlite: insert material: %w", err)
	}
	return nil
}

// materialSelect projects the display name: an archived material keeps its
// original name in archived_name and its live name column carries a suffix.
const materialSelect = `SELECT id, project_id, scope, COALESCE(archived_name, name), source_ref,
	sensitivity, current_revision, created_at, updated_at, archived_at FROM materials`

func scanMaterial(row scanner) (*Material, error) {
	var (
		m        Material
		archived sql.NullInt64
	)
	if err := row.Scan(&m.ID, &m.ProjectID, &m.Scope, &m.Name, &m.SourceRef, &m.Sensitivity,
		&m.CurrentRevision, &m.CreatedAt, &m.UpdatedAt, &archived); err != nil {
		return nil, err
	}
	if archived.Valid {
		v := archived.Int64
		m.ArchivedAt = &v
	}
	return &m, nil
}

// Material loads one material.
func (s *Store) Material(ctx context.Context, q Querier, id string) (*Material, error) {
	m, err := scanMaterial(q.QueryRowContext(ctx, materialSelect+` WHERE id = ?`, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read material: %w", err)
	}
	return m, nil
}

// ListMaterials returns the live (not archived) materials of a project.
// ListMaterialsAll shows archived materials too, under their original name.
func (s *Store) ListMaterials(ctx context.Context, q Querier, projectID string) ([]Material, error) {
	return s.ListMaterialsAll(ctx, q, projectID, false)
}

// InsertMaterialVersion appends a version and points the material at it.
func (s *Store) InsertMaterialVersion(ctx context.Context, q Querier, v MaterialVersion) error {
	if _, err := q.ExecContext(ctx,
		`INSERT INTO material_versions (id, material_id, project_id, revision, content_digest,
		                                byte_size, blob_ref, note, confirmed_by, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		v.ID, v.MaterialID, v.ProjectID, v.Revision, v.ContentDigest,
		v.ByteSize, v.BlobRef, v.Note, v.ConfirmedBy, v.CreatedAt); err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: material version %s@%d already exists", ErrConflict, v.MaterialID, v.Revision)
		}
		return fmt.Errorf("sqlite: insert material version: %w", err)
	}
	res, err := q.ExecContext(ctx,
		`UPDATE materials SET current_revision = ?, updated_at = ? WHERE id = ? AND current_revision <= ?`,
		v.Revision, v.CreatedAt, v.MaterialID, v.Revision)
	if err != nil {
		return fmt.Errorf("sqlite: advance material revision: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("%w: material %s is already past revision %d", ErrStaleRevision, v.MaterialID, v.Revision)
	}
	return nil
}

// MaterialVersion loads one fixed version of a material.
func (s *Store) MaterialVersion(ctx context.Context, q Querier, materialID string, revision int64) (*MaterialVersion, error) {
	var v MaterialVersion
	err := q.QueryRowContext(ctx,
		`SELECT id, material_id, project_id, revision, content_digest, byte_size, blob_ref, note, confirmed_by, created_at
		   FROM material_versions WHERE material_id = ? AND revision = ?`, materialID, revision).
		Scan(&v.ID, &v.MaterialID, &v.ProjectID, &v.Revision, &v.ContentDigest, &v.ByteSize,
			&v.BlobRef, &v.Note, &v.ConfirmedBy, &v.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read material version: %w", err)
	}
	return &v, nil
}

// AuthorizeMaterialVersion records the explicit user authorisation for one
// sensitive material version. Re-authorising a previously revoked version is
// one row with a new decision time, and it is separately audited.
func (s *Store) AuthorizeMaterialVersion(ctx context.Context, q Querier, a MaterialAuthorization) error {
	existing, err := s.MaterialAuthorization(ctx, q, a.MaterialID, a.MaterialRevision)
	switch {
	case err == nil:
		if existing.RevokedAt == nil {
			return fmt.Errorf("%w: material version already authorised", ErrConflict)
		}
		_, err = q.ExecContext(ctx,
			`UPDATE material_authorizations
			    SET actor_id = ?, reason = ?, authorized_at = ?, revoked_at = NULL
			  WHERE material_id = ? AND material_revision = ? AND revoked_at IS NOT NULL`,
			a.ActorID, a.Reason, a.AuthorizedAt, a.MaterialID, a.MaterialRevision)
		if err != nil {
			return fmt.Errorf("sqlite: re-authorise material version: %w", err)
		}
		return nil
	case errors.Is(err, ErrNotFound):
	default:
		return err
	}
	if _, err := q.ExecContext(ctx,
		`INSERT INTO material_authorizations
		   (id, material_id, material_revision, content_digest, actor_id, reason, authorized_at, revoked_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, NULL)`,
		a.ID, a.MaterialID, a.MaterialRevision, a.ContentDigest, a.ActorID, a.Reason, a.AuthorizedAt); err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: authorise material version: %w", err)
	}
	return nil
}

// RevokeMaterialAuthorization withdraws the authorisation. The row is kept so
// the history of the decision stays readable.
func (s *Store) RevokeMaterialAuthorization(ctx context.Context, q Querier, materialID string, revision, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE material_authorizations SET revoked_at = ?
		  WHERE material_id = ? AND material_revision = ? AND revoked_at IS NULL`,
		now, materialID, revision)
	if err != nil {
		return fmt.Errorf("sqlite: revoke material authorisation: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// MaterialAuthorization returns the authorisation row of one material version,
// whether or not it is currently live.
func (s *Store) MaterialAuthorization(ctx context.Context, q Querier, materialID string, revision int64) (*MaterialAuthorization, error) {
	var (
		a       MaterialAuthorization
		revoked sql.NullInt64
	)
	err := q.QueryRowContext(ctx,
		`SELECT id, material_id, material_revision, content_digest, actor_id, reason, authorized_at, revoked_at
		   FROM material_authorizations WHERE material_id = ? AND material_revision = ?`, materialID, revision).
		Scan(&a.ID, &a.MaterialID, &a.MaterialRevision, &a.ContentDigest, &a.ActorID, &a.Reason,
			&a.AuthorizedAt, &revoked)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read material authorisation: %w", err)
	}
	if revoked.Valid {
		v := revoked.Int64
		a.RevokedAt = &v
	}
	return &a, nil
}

// InsertBinding registers the checkout of a logical repository on a node.
// UNIQUE(node_id, path_key) is what makes two entry points of the same node
// share one path: the path key is computed from the node's case rules, never
// from the entry point that asked.
func (s *Store) InsertBinding(ctx context.Context, q Querier, b Binding) error {
	var dirty any
	if b.ObservedDirty != nil {
		if *b.ObservedDirty {
			dirty = 1
		} else {
			dirty = 0
		}
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO bindings (id, project_id, repo_id, node_id, canonical_path, path_key, state,
		                       observed_head, observed_dirty, observed_at, revision, created_at, updated_at, archived_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		b.ID, b.ProjectID, b.RepoID, b.NodeID, b.CanonicalPath, b.PathKey, b.State,
		b.ObservedHead, dirty, b.ObservedAt, b.Revision, b.CreatedAt, b.UpdatedAt, b.ArchivedAt)
	if err != nil {
		switch {
		case isConstraintError(err, "bindings.node_id", "bindings.path_key"):
			return fmt.Errorf("%w: path %q is already bound on this node", ErrConflict, b.CanonicalPath)
		case isConstraintError(err, "bindings.project_id", "bindings.repo_id", "bindings.node_id"):
			return fmt.Errorf("%w: this repository is already bound on this node", ErrConflict)
		case isConstraintError(err, "binding node must belong"):
			return fmt.Errorf("%w: node and project are in different workspaces", ErrConflict)
		case isConstraintError(err, "foreign key"):
			return fmt.Errorf("%w: repository or node does not exist", ErrNotFound)
		}
		return fmt.Errorf("sqlite: insert binding: %w", err)
	}
	return nil
}

// Binding loads one binding.
func (s *Store) Binding(ctx context.Context, q Querier, id string) (*Binding, error) {
	row := q.QueryRowContext(ctx, bindingSelect+` WHERE id = ?`, id)
	b, err := scanBinding(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read binding: %w", err)
	}
	return b, nil
}

// ListBindingsByNode returns every live binding on a node. It is the shared
// occupancy of all entry points of that node.
func (s *Store) ListBindingsByNode(ctx context.Context, q Querier, nodeID string) ([]Binding, error) {
	rows, err := q.QueryContext(ctx,
		bindingSelect+` WHERE node_id = ? AND archived_at IS NULL ORDER BY created_at ASC, id ASC`, nodeID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list bindings: %w", err)
	}
	defer rows.Close()
	var out []Binding
	for rows.Next() {
		b, err := scanBinding(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

// ListBindingsByProject returns the bindings of a project.
func (s *Store) ListBindingsByProject(ctx context.Context, q Querier, projectID string) ([]Binding, error) {
	rows, err := q.QueryContext(ctx,
		bindingSelect+` WHERE project_id = ? AND archived_at IS NULL ORDER BY created_at ASC, id ASC`, projectID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list bindings: %w", err)
	}
	defer rows.Close()
	var out []Binding
	for rows.Next() {
		b, err := scanBinding(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

// bindingSelect projects the display path key: an archived binding keeps its
// original path_key in archived_path_key while the live column carries a
// placeholder that frees UNIQUE(node_id, path_key).
const bindingSelect = `SELECT id, project_id, repo_id, node_id, canonical_path, COALESCE(archived_path_key, path_key), state,
	observed_head, observed_dirty, observed_at, revision, created_at, updated_at, archived_at FROM bindings`

func scanBinding(row scanner) (*Binding, error) {
	var (
		b        Binding
		head     sql.NullString
		dirty    sql.NullInt64
		observed sql.NullInt64
		archived sql.NullInt64
	)
	if err := row.Scan(&b.ID, &b.ProjectID, &b.RepoID, &b.NodeID, &b.CanonicalPath, &b.PathKey,
		&b.State, &head, &dirty, &observed, &b.Revision, &b.CreatedAt, &b.UpdatedAt, &archived); err != nil {
		return nil, err
	}
	if head.Valid {
		v := head.String
		b.ObservedHead = &v
	}
	if dirty.Valid {
		v := dirty.Int64 == 1
		b.ObservedDirty = &v
	}
	if observed.Valid {
		v := observed.Int64
		b.ObservedAt = &v
	}
	if archived.Valid {
		v := archived.Int64
		b.ArchivedAt = &v
	}
	return &b, nil
}

// ConfirmBinding records the manual repository confirmation together with the
// observed HEAD and dirty state. Nothing here guesses: the values are what the
// operator confirmed, and a later observation supersedes them.
func (s *Store) ConfirmBinding(ctx context.Context, q Querier, id, head string, dirty bool, now int64) error {
	d := 0
	if dirty {
		d = 1
	}
	res, err := q.ExecContext(ctx,
		`UPDATE bindings
		    SET state = 'confirmed', observed_head = ?, observed_dirty = ?, observed_at = ?,
		        revision = revision + 1, updated_at = ?
		  WHERE id = ? AND archived_at IS NULL`, head, d, now, now, id)
	if err != nil {
		return fmt.Errorf("sqlite: confirm binding: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
