package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// lifecycle.go implements the v0.2.4 lifecycle closure: the edit, hard delete,
// soft archive and restore primitives every object of the control service
// shares. The rules are the same everywhere:
//
//   - a row nothing references is deleted for real;
//   - a row history still needs is archived in place: its live unique key moves
//     aside into the matching archived_* column (so the name, the path or the
//     directory lock is free again for something new), ArchivedAt is set and
//     the revision advances. Display reads put the original value back;
//   - a row still occupied by an active run, an unfinished provision job, a
//     live binding or a downstream prerequisite reports ErrResourceBusy;
//   - a stale revision reports ErrRevisionConflict and a taken name or key
//     reports ErrConflict.
//
// The delete-or-archive decision is never a guess about what might reference a
// row: a physical delete is attempted inside a savepoint and SQLite's own
// foreign key enforcement decides. A rejected delete rolls back to the
// savepoint and the row is archived instead, so a reference added by a later
// table can never slip past a hand maintained list.
//
// Callers pass the write transaction they already hold; every method is a
// short sequence inside that transaction.

// errArchiveInstead tells deleteOrArchiveSavepoint that an object still has
// children a hard delete must not touch, so the attempt is rolled back and the
// object is archived instead.
var errArchiveInstead = errors.New("sqlite: keep as archive")

// existsRow runs one `SELECT EXISTS(...)` probe and reports whether it matched.
func existsRow(ctx context.Context, q Querier, query string, args ...any) (bool, error) {
	var found int
	if err := q.QueryRowContext(ctx, query, args...).Scan(&found); err != nil {
		return false, fmt.Errorf("sqlite: existence probe: %w", err)
	}
	return found != 0, nil
}

// deleteOrArchiveSavepoint runs attempt inside a savepoint. A successful
// attempt is kept and reports (true, nil). An attempt blocked by a foreign key
// reference, or one that returns errArchiveInstead, is rolled back to the
// savepoint and reports (false, nil): the caller archives instead. Any other
// failure is rolled back and returned.
func deleteOrArchiveSavepoint(ctx context.Context, q Querier, savepoint string, attempt func() error) (bool, error) {
	if _, err := q.ExecContext(ctx, "SAVEPOINT "+savepoint); err != nil {
		return false, fmt.Errorf("sqlite: create savepoint %s: %w", savepoint, err)
	}
	err := attempt()
	if err == nil {
		if _, rerr := q.ExecContext(ctx, "RELEASE "+savepoint); rerr != nil {
			return false, fmt.Errorf("sqlite: release savepoint %s: %w", savepoint, rerr)
		}
		return true, nil
	}
	if _, rerr := q.ExecContext(ctx, "ROLLBACK TO "+savepoint); rerr != nil {
		return false, fmt.Errorf("sqlite: rollback savepoint %s after %v: %w", savepoint, err, rerr)
	}
	if _, rerr := q.ExecContext(ctx, "RELEASE "+savepoint); rerr != nil {
		return false, fmt.Errorf("sqlite: release savepoint %s: %w", savepoint, rerr)
	}
	if errors.Is(err, errArchiveInstead) || isConstraintError(err, "foreign key") {
		return false, nil
	}
	return false, err
}

// ---------------------------------------------------------------------------
// Archive-aware list queries (the default List* methods hide archived rows)
// ---------------------------------------------------------------------------

// ListProjectsAll returns the projects of a workspace. When includeArchived is
// false only live projects are returned, which is what ListProjects does.
func (s *Store) ListProjectsAll(ctx context.Context, q Querier, workspaceID string, includeArchived bool) ([]Project, error) {
	query := `SELECT id, workspace_id, owner_actor_id, name, revision, created_at, updated_at, archived_at
	            FROM projects WHERE workspace_id = ?`
	if !includeArchived {
		query += ` AND archived_at IS NULL`
	}
	query += ` ORDER BY created_at ASC, id ASC`
	rows, err := q.QueryContext(ctx, query, workspaceID)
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

// ListNodesAll returns the nodes of a workspace, archived ones included when
// includeArchived is true.
func (s *Store) ListNodesAll(ctx context.Context, q Querier, workspaceID string, includeArchived bool) ([]Node, error) {
	query := `SELECT id, workspace_id, owner_actor_id, display_name, identity_state, os,
	                 allowed_root, capability_snapshot_id, revision, created_at, updated_at, archived_at
	            FROM nodes WHERE workspace_id = ?`
	if !includeArchived {
		query += ` AND archived_at IS NULL`
	}
	query += ` ORDER BY created_at ASC, id ASC`
	rows, err := q.QueryContext(ctx, query, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list nodes: %w", err)
	}
	defer rows.Close()
	var out []Node
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *n)
	}
	return out, rows.Err()
}

const repositorySelect = `SELECT id, project_id, COALESCE(archived_logical_key, logical_key),
	default_baseline, revision, created_at, updated_at, archived_at FROM repositories`

func scanRepository(row scanner) (*Repository, error) {
	var (
		r        Repository
		base     sql.NullString
		archived sql.NullInt64
	)
	if err := row.Scan(&r.ID, &r.ProjectID, &r.LogicalKey, &base, &r.Revision, &r.CreatedAt, &r.UpdatedAt, &archived); err != nil {
		return nil, err
	}
	if base.Valid {
		v := base.String
		r.DefaultBaseline = &v
	}
	if archived.Valid {
		v := archived.Int64
		r.ArchivedAt = &v
	}
	return &r, nil
}

// ListRepositoriesAll returns the logical repositories of a project, archived
// ones included (under their original logical key) when includeArchived is
// true.
func (s *Store) ListRepositoriesAll(ctx context.Context, q Querier, projectID string, includeArchived bool) ([]Repository, error) {
	query := repositorySelect + ` WHERE project_id = ?`
	if !includeArchived {
		query += ` AND archived_at IS NULL`
	}
	query += ` ORDER BY logical_key ASC, id ASC`
	rows, err := q.QueryContext(ctx, query, projectID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list repositories: %w", err)
	}
	defer rows.Close()
	var out []Repository
	for rows.Next() {
		r, err := scanRepository(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// repositoryByID reads one repository of a project under its display key.
func (s *Store) repositoryByID(ctx context.Context, q Querier, projectID, repoID string) (*Repository, error) {
	r, err := scanRepository(q.QueryRowContext(ctx, repositorySelect+` WHERE id = ? AND project_id = ?`, repoID, projectID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read repository: %w", err)
	}
	return r, nil
}

// ListBindingsAll returns the bindings of a project, archived ones included
// (under their original path key) when includeArchived is true.
func (s *Store) ListBindingsAll(ctx context.Context, q Querier, projectID string, includeArchived bool) ([]Binding, error) {
	return s.listBindings(ctx, q, `project_id = ?`, projectID, includeArchived)
}

// ListBindingsByNodeAll is ListBindingsAll scoped to one node.
func (s *Store) ListBindingsByNodeAll(ctx context.Context, q Querier, nodeID string, includeArchived bool) ([]Binding, error) {
	return s.listBindings(ctx, q, `node_id = ?`, nodeID, includeArchived)
}

func (s *Store) listBindings(ctx context.Context, q Querier, condition, id string, includeArchived bool) ([]Binding, error) {
	query := bindingSelect + ` WHERE ` + condition
	if !includeArchived {
		query += ` AND archived_at IS NULL`
	}
	query += ` ORDER BY created_at ASC, id ASC`
	rows, err := q.QueryContext(ctx, query, id)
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

// ListBotsAll returns the bots of a project, archived ones included (under
// their original name) when includeArchived is true.
func (s *Store) ListBotsAll(ctx context.Context, q Querier, projectID string, includeArchived bool) ([]Bot, error) {
	query := botSelect + ` WHERE project_id = ?`
	if !includeArchived {
		query += ` AND archived_at IS NULL`
	}
	query += ` ORDER BY created_at ASC, name ASC`
	rows, err := q.QueryContext(ctx, query, projectID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list bots: %w", err)
	}
	defer rows.Close()
	var out []Bot
	for rows.Next() {
		b, err := scanBot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

// ListMaterialsAll returns the materials of a project, archived ones included
// (under their original name) when includeArchived is true.
func (s *Store) ListMaterialsAll(ctx context.Context, q Querier, projectID string, includeArchived bool) ([]Material, error) {
	query := materialSelect + ` WHERE project_id = ?`
	if !includeArchived {
		query += ` AND archived_at IS NULL`
	}
	query += ` ORDER BY name ASC, id ASC`
	rows, err := q.QueryContext(ctx, query, projectID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list materials: %w", err)
	}
	defer rows.Close()
	var out []Material
	for rows.Next() {
		m, err := scanMaterial(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Nodes and endpoints
// ---------------------------------------------------------------------------

// RemoveOrArchiveNode deletes a node for real when nothing references it, and
// archives it otherwise. It refuses with ErrResourceBusy while the node has an
// active run, an unfinished provision job or a live binding.
//
// mode is "deleted" (no history: the node and its endpoints are gone) or
// "archived" (history keeps the node; updated points at the archived node).
func (s *Store) RemoveOrArchiveNode(ctx context.Context, q Querier, nodeID string, expectRev int64, now int64) (string, *Node, error) {
	n, err := s.Node(ctx, q, nodeID)
	if err != nil {
		return "", nil, err
	}
	if expectRev != n.Revision {
		return "", nil, ErrRevisionConflict
	}
	if n.ArchivedAt != nil {
		return "archived", n, nil
	}
	if busy, err := existsRow(ctx, q, `SELECT EXISTS(SELECT 1 FROM runs WHERE node_id = ? AND active = 1)`, nodeID); err != nil {
		return "", nil, err
	} else if busy {
		return "", nil, fmt.Errorf("%w: 节点上仍有活动运行，请等待运行结束或停止后再处理", ErrResourceBusy)
	}
	if busy, err := existsRow(ctx, q, `SELECT EXISTS(SELECT 1 FROM provision_jobs WHERE node_id = ? AND state IN ('queued', 'running', 'unknown'))`, nodeID); err != nil {
		return "", nil, err
	} else if busy {
		return "", nil, fmt.Errorf("%w: 节点上还有未完成的装配或分发作业", ErrResourceBusy)
	}
	if busy, err := existsRow(ctx, q, `SELECT EXISTS(SELECT 1 FROM bindings WHERE node_id = ? AND archived_at IS NULL)`, nodeID); err != nil {
		return "", nil, err
	} else if busy {
		return "", nil, fmt.Errorf("%w: 节点上仍有未归档的仓库绑定，请先解除或归档这些绑定", ErrResourceBusy)
	}

	deleted, err := deleteOrArchiveSavepoint(ctx, q, "luwu_delete_node", func() error {
		if _, err := q.ExecContext(ctx, `DELETE FROM node_endpoints WHERE node_id = ?`, nodeID); err != nil {
			return fmt.Errorf("sqlite: delete node endpoints: %w", err)
		}
		res, err := q.ExecContext(ctx, `DELETE FROM nodes WHERE id = ? AND revision = ?`, nodeID, expectRev)
		if err != nil {
			return fmt.Errorf("sqlite: delete node: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return ErrRevisionConflict
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	if deleted {
		return "deleted", nil, nil
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE nodes SET archived_at = ?, revision = revision + 1, updated_at = ? WHERE id = ? AND revision = ?`,
		now, now, nodeID, expectRev); err != nil {
		return "", nil, fmt.Errorf("sqlite: archive node: %w", err)
	}
	if err := archiveNodeResidualKeys(ctx, q, nodeID, now); err != nil {
		return "", nil, err
	}
	archived, err := s.Node(ctx, q, nodeID)
	if err != nil {
		return "", nil, err
	}
	return "archived", archived, nil
}

// archiveNodeResidualKeys releases the entry point addresses and the managed
// connection an archived node still held, so another node can take them.
//
// The archived rows stay exactly where they are — they are the history a person
// reads later — and their live unique keys move aside the way 0011 moves the
// keys of an archived repository, material, bot or binding: the original
// connection reference goes into archived_connection_ref and the live column
// takes a placeholder naming the row, so one_node_per_endpoint_address cannot
// collide with anything. The managed connection keeps its pinned columns
// untouched (the pinned trigger forbids changing them) and only takes an
// archive mark, which the partial unique index leaves out.
func archiveNodeResidualKeys(ctx context.Context, q Querier, nodeID string, now int64) error {
	if _, err := q.ExecContext(ctx,
		`UPDATE node_endpoints
		    SET archived_connection_ref = connection_ref,
		        connection_ref = 'archived:' || id || ':' || connection_ref
		  WHERE node_id = ? AND archived_connection_ref IS NULL`, nodeID); err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: archive node endpoints: %w", err)
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE managed_node_profiles SET archived_at = ?, updated_at = ?
		  WHERE node_id = ? AND archived_at IS NULL`, now, now, nodeID); err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: archive managed connection: %w", err)
	}
	return nil
}

// restoreNodeResidualKeys puts the entry point addresses and the managed
// connection of a node back in force. A key another live row took while the
// node was archived is a conflict: the node is not restored, and the reason
// says which address and which kind of occupant it is.
func restoreNodeResidualKeys(ctx context.Context, q Querier, nodeID string, now int64) error {
	rows, err := q.QueryContext(ctx,
		`SELECT archived_connection_ref FROM node_endpoints
		  WHERE node_id = ? AND archived_connection_ref IS NOT NULL`, nodeID)
	if err != nil {
		return fmt.Errorf("sqlite: read archived node endpoints: %w", err)
	}
	var archivedRefs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			rows.Close()
			return fmt.Errorf("sqlite: read archived node endpoint: %w", err)
		}
		archivedRefs = append(archivedRefs, ref)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, ref := range archivedRefs {
		taken, err := existsRow(ctx, q,
			`SELECT EXISTS(SELECT 1 FROM node_endpoints
			                WHERE connection_ref = ? AND archived_connection_ref IS NULL)`, ref)
		if err != nil {
			return err
		}
		if taken {
			return fmt.Errorf("%w: 连接地址 %s 已被另一个节点占用，不能恢复该节点", ErrConflict, ref)
		}
	}

	var (
		host     string
		port     int
		connRef  string
		archived bool
	)
	err = q.QueryRowContext(ctx,
		`SELECT connection_ref, host, port, archived_at IS NOT NULL FROM managed_node_profiles
		  WHERE node_id = ?`, nodeID).Scan(&connRef, &host, &port, &archived)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// The node was never managed: nothing to restore.
	case err != nil:
		return fmt.Errorf("sqlite: read managed connection: %w", err)
	case archived:
		taken, err := existsRow(ctx, q,
			`SELECT EXISTS(SELECT 1 FROM managed_node_profiles
			                WHERE connection_ref = ? AND node_id <> ? AND archived_at IS NULL)`,
			connRef, nodeID)
		if err != nil {
			return err
		}
		if taken {
			return fmt.Errorf("%w: 连接地址 %s 已被另一个节点的受管连接占用，不能恢复该节点", ErrConflict, connRef)
		}
		taken, err = existsRow(ctx, q,
			`SELECT EXISTS(SELECT 1 FROM managed_node_profiles
			                WHERE host = ? AND port = ? AND node_id <> ? AND archived_at IS NULL)`,
			host, port, nodeID)
		if err != nil {
			return err
		}
		if taken {
			return fmt.Errorf("%w: 主机 %s:%d 已被另一个节点的受管连接占用，不能恢复该节点",
				ErrConflict, host, port)
		}
	}

	if _, err := q.ExecContext(ctx,
		`UPDATE node_endpoints
		    SET connection_ref = archived_connection_ref, archived_connection_ref = NULL
		  WHERE node_id = ? AND archived_connection_ref IS NOT NULL`, nodeID); err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: 该节点的连接地址已被另一个节点占用，不能恢复该节点", ErrConflict)
		}
		return fmt.Errorf("sqlite: restore node endpoints: %w", err)
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE managed_node_profiles SET archived_at = NULL, updated_at = ?
		  WHERE node_id = ? AND archived_at IS NOT NULL`, now, nodeID); err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: 该节点的受管连接已被另一个节点占用，不能恢复该节点", ErrConflict)
		}
		return fmt.Errorf("sqlite: restore managed connection: %w", err)
	}
	return nil
}

// RestoreNode clears the archive mark of a node and puts the entry point
// addresses and the managed connection the archive released back in force. An
// address another live node took in the meantime refuses the restore with
// ErrConflict: the node is left archived rather than restored into a state
// where two nodes share one address.
func (s *Store) RestoreNode(ctx context.Context, q Querier, nodeID string, expectRev int64, now int64) (Node, error) {
	n, err := s.Node(ctx, q, nodeID)
	if err != nil {
		return Node{}, err
	}
	if n.ArchivedAt == nil {
		return Node{}, fmt.Errorf("%w: 节点未被归档", ErrConflict)
	}
	if expectRev != n.Revision {
		return Node{}, ErrRevisionConflict
	}
	if err := restoreNodeResidualKeys(ctx, q, nodeID, now); err != nil {
		return Node{}, err
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE nodes SET archived_at = NULL, revision = revision + 1, updated_at = ? WHERE id = ? AND revision = ?`,
		now, nodeID, expectRev); err != nil {
		return Node{}, fmt.Errorf("sqlite: restore node: %w", err)
	}
	restored, err := s.Node(ctx, q, nodeID)
	if err != nil {
		return Node{}, err
	}
	return *restored, nil
}

// DeleteNodeEndpoint removes one entry point of a node when it is safe to do
// so: the node keeps at least one endpoint, and an endpoint some capability
// snapshot or managed connection still names is refused with ErrResourceBusy.
func (s *Store) DeleteNodeEndpoint(ctx context.Context, q Querier, nodeID, endpointID string, now int64) error {
	// The display address: a managed connection names the address the endpoint
	// was registered with, which an archived node keeps in archived_connection_ref.
	var connectionRef string
	err := q.QueryRowContext(ctx,
		`SELECT COALESCE(archived_connection_ref, connection_ref) FROM node_endpoints WHERE id = ? AND node_id = ?`,
		endpointID, nodeID).
		Scan(&connectionRef)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("sqlite: read node endpoint: %w", err)
	}
	var total int64
	if err := q.QueryRowContext(ctx,
		`SELECT count(*) FROM node_endpoints WHERE node_id = ?`, nodeID).Scan(&total); err != nil {
		return fmt.Errorf("sqlite: count node endpoints: %w", err)
	}
	if total <= 1 {
		return fmt.Errorf("%w: 节点至少保留一个端点", ErrConflict)
	}
	if busy, err := existsRow(ctx, q,
		`SELECT EXISTS(SELECT 1 FROM capability_snapshots WHERE endpoint_id = ?)`, endpointID); err != nil {
		return err
	} else if busy {
		return fmt.Errorf("%w: 端点已被能力快照引用，不能删除", ErrResourceBusy)
	}
	if busy, err := existsRow(ctx, q,
		`SELECT EXISTS(SELECT 1 FROM managed_node_profiles WHERE node_id = ? AND connection_ref = ?)`,
		nodeID, connectionRef); err != nil {
		return err
	} else if busy {
		return fmt.Errorf("%w: 端点被托管连接引用，不能删除", ErrResourceBusy)
	}
	res, err := q.ExecContext(ctx, `DELETE FROM node_endpoints WHERE id = ? AND node_id = ?`, endpointID, nodeID)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: %v", ErrResourceBusy, err)
		}
		return fmt.Errorf("sqlite: delete node endpoint: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrNotFound
	}
	_ = now
	return nil
}

// UpdateProvisionProfileCredential rotates which external credential a managed
// node connection names. It is refused with ErrResourceBusy while the node has
// an unfinished provision job, so a job in flight never sees its credential
// change underneath it.
func (s *Store) UpdateProvisionProfileCredential(ctx context.Context, q Querier, nodeID, credentialRef string, now int64) (ProvisionProfile, error) {
	if _, err := s.ProvisionProfile(ctx, q, nodeID); err != nil {
		return ProvisionProfile{}, err
	}
	if busy, err := existsRow(ctx, q,
		`SELECT EXISTS(SELECT 1 FROM provision_jobs WHERE node_id = ? AND state IN ('queued', 'running', 'unknown'))`,
		nodeID); err != nil {
		return ProvisionProfile{}, err
	} else if busy {
		return ProvisionProfile{}, fmt.Errorf("%w: 节点还有未完成的装配或分发作业，暂不能轮换凭据", ErrResourceBusy)
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE managed_node_profiles SET credential_ref = ?, updated_at = ? WHERE node_id = ?`,
		credentialRef, now, nodeID); err != nil {
		if isConstraintError(err) {
			return ProvisionProfile{}, fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return ProvisionProfile{}, fmt.Errorf("sqlite: update provision profile credential: %w", err)
	}
	p, err := s.ProvisionProfile(ctx, q, nodeID)
	if err != nil {
		return ProvisionProfile{}, err
	}
	return *p, nil
}

// ---------------------------------------------------------------------------
// Projects
// ---------------------------------------------------------------------------

// RemoveOrArchiveProject deletes a project for real when it has no children,
// and archives it otherwise. An active run or an unfinished provision job in
// the project refuses the request with ErrResourceBusy.
func (s *Store) RemoveOrArchiveProject(ctx context.Context, q Querier, projectID string, expectRev int64, now int64) (string, *Project, error) {
	p, err := s.Project(ctx, q, projectID)
	if err != nil {
		return "", nil, err
	}
	if expectRev != p.Revision {
		return "", nil, ErrRevisionConflict
	}
	if p.ArchivedAt != nil {
		return "archived", p, nil
	}
	if busy, err := existsRow(ctx, q, `SELECT EXISTS(SELECT 1 FROM runs WHERE project_id = ? AND active = 1)`, projectID); err != nil {
		return "", nil, err
	} else if busy {
		return "", nil, fmt.Errorf("%w: 项目下仍有活动运行，请等待运行结束或停止", ErrResourceBusy)
	}
	if busy, err := existsRow(ctx, q, `SELECT EXISTS(SELECT 1 FROM provision_jobs WHERE project_id = ? AND state IN ('queued', 'running', 'unknown'))`, projectID); err != nil {
		return "", nil, err
	} else if busy {
		return "", nil, fmt.Errorf("%w: 项目下还有未完成的装配或分发作业", ErrResourceBusy)
	}

	deleted, err := deleteOrArchiveSavepoint(ctx, q, "luwu_delete_project", func() error {
		for _, probe := range []string{
			`SELECT EXISTS(SELECT 1 FROM tasks WHERE project_id = ?)`,
			`SELECT EXISTS(SELECT 1 FROM bots WHERE project_id = ?)`,
			`SELECT EXISTS(SELECT 1 FROM materials WHERE project_id = ?)`,
			`SELECT EXISTS(SELECT 1 FROM bindings WHERE project_id = ?)`,
			`SELECT EXISTS(SELECT 1 FROM provision_jobs WHERE project_id = ?)`,
		} {
			has, err := existsRow(ctx, q, probe, projectID)
			if err != nil {
				return err
			}
			if has {
				return errArchiveInstead
			}
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM repository_aliases WHERE project_id = ?`, projectID); err != nil {
			return fmt.Errorf("sqlite: delete project aliases: %w", err)
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM repositories WHERE project_id = ?`, projectID); err != nil {
			return fmt.Errorf("sqlite: delete project repositories: %w", err)
		}
		res, err := q.ExecContext(ctx, `DELETE FROM projects WHERE id = ? AND revision = ?`, projectID, expectRev)
		if err != nil {
			return fmt.Errorf("sqlite: delete project: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return ErrRevisionConflict
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	if deleted {
		return "deleted", nil, nil
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE projects SET archived_at = ?, revision = revision + 1, updated_at = ? WHERE id = ? AND revision = ?`,
		now, now, projectID, expectRev); err != nil {
		return "", nil, fmt.Errorf("sqlite: archive project: %w", err)
	}
	archived, err := s.Project(ctx, q, projectID)
	if err != nil {
		return "", nil, err
	}
	return "archived", archived, nil
}

// RestoreProject clears the archive mark of a project.
func (s *Store) RestoreProject(ctx context.Context, q Querier, projectID string, expectRev int64, now int64) (Project, error) {
	p, err := s.Project(ctx, q, projectID)
	if err != nil {
		return Project{}, err
	}
	if p.ArchivedAt == nil {
		return Project{}, fmt.Errorf("%w: 项目未被归档", ErrConflict)
	}
	if expectRev != p.Revision {
		return Project{}, ErrRevisionConflict
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE projects SET archived_at = NULL, revision = revision + 1, updated_at = ? WHERE id = ? AND revision = ?`,
		now, projectID, expectRev); err != nil {
		return Project{}, fmt.Errorf("sqlite: restore project: %w", err)
	}
	restored, err := s.Project(ctx, q, projectID)
	if err != nil {
		return Project{}, err
	}
	return *restored, nil
}

// ---------------------------------------------------------------------------
// Logical repositories and remote aliases
// ---------------------------------------------------------------------------

// UpdateRepository edits the logical key and default baseline of a live
// repository.
func (s *Store) UpdateRepository(ctx context.Context, q Querier, projectID, repoID, logicalKey string, defaultBaseline *string, expectRev int64, now int64) (Repository, error) {
	r, err := s.repositoryByID(ctx, q, projectID, repoID)
	if err != nil {
		return Repository{}, err
	}
	if r.ArchivedAt != nil {
		return Repository{}, fmt.Errorf("%w: 仓库已归档，请先恢复再修改", ErrConflict)
	}
	if expectRev != r.Revision {
		return Repository{}, ErrRevisionConflict
	}
	res, err := q.ExecContext(ctx,
		`UPDATE repositories
		    SET logical_key = ?, default_baseline = ?, revision = revision + 1, updated_at = ?
		  WHERE id = ? AND project_id = ? AND revision = ? AND archived_at IS NULL`,
		logicalKey, defaultBaseline, now, repoID, projectID, expectRev)
	if err != nil {
		if isConstraintError(err) {
			return Repository{}, fmt.Errorf("%w: 逻辑仓库键 %q 无效或已被同项目其他仓库占用", ErrConflict, logicalKey)
		}
		return Repository{}, fmt.Errorf("sqlite: update repository: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return Repository{}, err
	}
	if affected == 0 {
		return Repository{}, ErrRevisionConflict
	}
	updated, err := s.repositoryByID(ctx, q, projectID, repoID)
	if err != nil {
		return Repository{}, err
	}
	return *updated, nil
}

// DeleteRepositoryAlias removes one confirmed remote alias of a repository.
func (s *Store) DeleteRepositoryAlias(ctx context.Context, q Querier, projectID, repoID, aliasID string) error {
	res, err := q.ExecContext(ctx,
		`DELETE FROM repository_aliases WHERE id = ? AND project_id = ? AND repo_id = ?`,
		aliasID, projectID, repoID)
	if err != nil {
		return fmt.Errorf("sqlite: delete repository alias: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// RemoveOrArchiveRepository deletes a repository for real when nothing
// references it, and archives it otherwise. Archiving moves the logical key
// aside so a new repository of the same name can be created and the archived
// one keeps its original display key.
func (s *Store) RemoveOrArchiveRepository(ctx context.Context, q Querier, projectID, repoID string, expectRev int64, now int64) (string, *Repository, error) {
	r, err := s.repositoryByID(ctx, q, projectID, repoID)
	if err != nil {
		return "", nil, err
	}
	if expectRev != r.Revision {
		return "", nil, ErrRevisionConflict
	}
	if r.ArchivedAt != nil {
		return "archived", r, nil
	}
	if busy, err := existsRow(ctx, q,
		`SELECT EXISTS(SELECT 1 FROM provision_jobs WHERE repo_id = ? AND state IN ('queued', 'running', 'unknown'))`,
		repoID); err != nil {
		return "", nil, err
	} else if busy {
		return "", nil, fmt.Errorf("%w: 仓库还有未完成的分发作业", ErrResourceBusy)
	}
	if busy, err := existsRow(ctx, q,
		`SELECT EXISTS(SELECT 1 FROM bindings WHERE repo_id = ? AND archived_at IS NULL)`, repoID); err != nil {
		return "", nil, err
	} else if busy {
		return "", nil, fmt.Errorf("%w: 仓库仍有未归档的节点绑定，请先解除或归档这些绑定", ErrResourceBusy)
	}

	deleted, err := deleteOrArchiveSavepoint(ctx, q, "luwu_delete_repository", func() error {
		for _, probe := range []string{
			`SELECT EXISTS(SELECT 1 FROM bindings WHERE repo_id = ?)`,
			`SELECT EXISTS(SELECT 1 FROM provision_jobs WHERE repo_id = ?)`,
			`SELECT EXISTS(SELECT 1 FROM acceptance_item_repos WHERE repo_id = ?)`,
			`SELECT EXISTS(SELECT 1 FROM repo_candidates WHERE repo_id = ?)`,
			`SELECT EXISTS(SELECT 1 FROM candidate_sources WHERE repo_id = ?)`,
			`SELECT EXISTS(SELECT 1 FROM evidence_repo_inputs WHERE repo_id = ?)`,
			`SELECT EXISTS(SELECT 1 FROM worktrees WHERE repo_id = ?)`,
			`SELECT EXISTS(SELECT 1 FROM deliveries WHERE repo_id = ?)`,
		} {
			has, err := existsRow(ctx, q, probe, repoID)
			if err != nil {
				return err
			}
			if has {
				return errArchiveInstead
			}
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM repository_aliases WHERE repo_id = ?`, repoID); err != nil {
			return fmt.Errorf("sqlite: delete repository aliases: %w", err)
		}
		res, err := q.ExecContext(ctx,
			`DELETE FROM repositories WHERE id = ? AND project_id = ? AND revision = ?`,
			repoID, projectID, expectRev)
		if err != nil {
			return fmt.Errorf("sqlite: delete repository: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return ErrRevisionConflict
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	if deleted {
		return "deleted", nil, nil
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE repositories
		    SET archived_logical_key = logical_key,
		        logical_key = logical_key || '__archived__' || id,
		        archived_at = ?,
		        revision = revision + 1,
		        updated_at = ?
		  WHERE id = ? AND project_id = ? AND revision = ?`,
		now, now, repoID, projectID, expectRev); err != nil {
		if isConstraintError(err) {
			return "", nil, fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return "", nil, fmt.Errorf("sqlite: archive repository: %w", err)
	}
	archived, err := s.repositoryByID(ctx, q, projectID, repoID)
	if err != nil {
		return "", nil, err
	}
	return "archived", archived, nil
}

// RestoreRepository puts the original logical key back on an archived
// repository. When another live repository of the same project took that key
// in the meantime the restore is refused with ErrConflict.
func (s *Store) RestoreRepository(ctx context.Context, q Querier, projectID, repoID string, expectRev int64, now int64) (Repository, error) {
	r, err := s.repositoryByID(ctx, q, projectID, repoID)
	if err != nil {
		return Repository{}, err
	}
	if r.ArchivedAt == nil {
		return Repository{}, fmt.Errorf("%w: 仓库未被归档", ErrConflict)
	}
	if expectRev != r.Revision {
		return Repository{}, ErrRevisionConflict
	}
	var archivedKey sql.NullString
	if err := q.QueryRowContext(ctx,
		`SELECT archived_logical_key FROM repositories WHERE id = ? AND project_id = ?`, repoID, projectID).
		Scan(&archivedKey); err != nil {
		return Repository{}, fmt.Errorf("sqlite: read archived repository key: %w", err)
	}
	if archivedKey.Valid {
		taken, err := existsRow(ctx, q,
			`SELECT EXISTS(SELECT 1 FROM repositories
			                WHERE project_id = ? AND id <> ? AND archived_at IS NULL AND logical_key = ?)`,
			projectID, repoID, archivedKey.String)
		if err != nil {
			return Repository{}, err
		}
		if taken {
			return Repository{}, fmt.Errorf("%w: 同项目已有同名逻辑仓库 %q", ErrConflict, archivedKey.String)
		}
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE repositories
		    SET logical_key = COALESCE(archived_logical_key, logical_key),
		        archived_logical_key = NULL,
		        archived_at = NULL,
		        revision = revision + 1,
		        updated_at = ?
		  WHERE id = ? AND project_id = ? AND revision = ?`,
		now, repoID, projectID, expectRev); err != nil {
		if isConstraintError(err) {
			return Repository{}, fmt.Errorf("%w: 逻辑仓库键 %q 已被占用", ErrConflict, archivedKey.String)
		}
		return Repository{}, fmt.Errorf("sqlite: restore repository: %w", err)
	}
	restored, err := s.repositoryByID(ctx, q, projectID, repoID)
	if err != nil {
		return Repository{}, err
	}
	return *restored, nil
}

// ---------------------------------------------------------------------------
// Bindings
// ---------------------------------------------------------------------------

// UpdateBindingPath edits the checked out path of a binding in place. The
// binding returns to state 'pending' with its observation fields cleared, so a
// changed path is confirmed again by a person instead of inheriting the old
// path's confirmation. An archived binding is restored by the same edit.
//
// It is refused with ErrResourceBusy while a run of the binding is active or a
// provision job on the binding is unfinished.
func (s *Store) UpdateBindingPath(ctx context.Context, q Querier, bindingID, canonicalPath, pathKey string, expectRev int64, now int64) (Binding, error) {
	b, err := s.Binding(ctx, q, bindingID)
	if err != nil {
		return Binding{}, err
	}
	if expectRev != b.Revision {
		return Binding{}, ErrRevisionConflict
	}
	if busy, err := existsRow(ctx, q, `SELECT EXISTS(SELECT 1 FROM runs WHERE binding_id = ? AND active = 1)`, bindingID); err != nil {
		return Binding{}, err
	} else if busy {
		return Binding{}, fmt.Errorf("%w: 该绑定上仍有活动运行，不能修改路径", ErrResourceBusy)
	}
	if busy, err := existsRow(ctx, q,
		`SELECT EXISTS(SELECT 1 FROM provision_jobs WHERE binding_id = ? AND state IN ('queued', 'running', 'unknown'))`,
		bindingID); err != nil {
		return Binding{}, err
	} else if busy {
		return Binding{}, fmt.Errorf("%w: 该绑定上还有未完成的分发作业，不能修改路径", ErrResourceBusy)
	}
	res, err := q.ExecContext(ctx,
		`UPDATE bindings
		    SET canonical_path = ?, path_key = ?, state = 'pending',
		        observed_head = NULL, observed_dirty = NULL, observed_at = NULL,
		        archived_at = NULL, archived_path_key = NULL,
		        revision = revision + 1, updated_at = ?
		  WHERE id = ? AND revision = ?`,
		canonicalPath, pathKey, now, bindingID, expectRev)
	if err != nil {
		if isConstraintError(err) {
			return Binding{}, fmt.Errorf("%w: 该节点上已有路径 %q 的绑定", ErrConflict, canonicalPath)
		}
		return Binding{}, fmt.Errorf("sqlite: update binding path: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return Binding{}, err
	}
	if affected == 0 {
		return Binding{}, ErrRevisionConflict
	}
	updated, err := s.Binding(ctx, q, bindingID)
	if err != nil {
		return Binding{}, err
	}
	return *updated, nil
}

// RemoveOrArchiveBinding deletes a binding for real when no assignment, run or
// provision job names it, and archives it otherwise. Archiving moves the path
// key aside so UNIQUE(node_id, path_key) frees the directory for a new binding
// while the archived row keeps its original displayed path.
func (s *Store) RemoveOrArchiveBinding(ctx context.Context, q Querier, bindingID string, expectRev int64, now int64) (string, *Binding, error) {
	b, err := s.Binding(ctx, q, bindingID)
	if err != nil {
		return "", nil, err
	}
	if expectRev != b.Revision {
		return "", nil, ErrRevisionConflict
	}
	if b.ArchivedAt != nil {
		return "archived", b, nil
	}
	if busy, err := existsRow(ctx, q, `SELECT EXISTS(SELECT 1 FROM runs WHERE binding_id = ? AND active = 1)`, bindingID); err != nil {
		return "", nil, err
	} else if busy {
		return "", nil, fmt.Errorf("%w: 该绑定上仍有活动运行，不能删除或归档", ErrResourceBusy)
	}
	if busy, err := existsRow(ctx, q,
		`SELECT EXISTS(SELECT 1 FROM provision_jobs WHERE binding_id = ? AND state IN ('queued', 'running', 'unknown'))`,
		bindingID); err != nil {
		return "", nil, err
	} else if busy {
		return "", nil, fmt.Errorf("%w: 该绑定上还有未完成的分发作业，不能删除或归档", ErrResourceBusy)
	}

	deleted, err := deleteOrArchiveSavepoint(ctx, q, "luwu_delete_binding", func() error {
		for _, probe := range []string{
			`SELECT EXISTS(SELECT 1 FROM assignments WHERE binding_id = ?)`,
			`SELECT EXISTS(SELECT 1 FROM provision_jobs WHERE binding_id = ?)`,
			`SELECT EXISTS(SELECT 1 FROM runs WHERE binding_id = ?)`,
		} {
			has, err := existsRow(ctx, q, probe, bindingID)
			if err != nil {
				return err
			}
			if has {
				return errArchiveInstead
			}
		}
		res, err := q.ExecContext(ctx, `DELETE FROM bindings WHERE id = ? AND revision = ?`, bindingID, expectRev)
		if err != nil {
			return fmt.Errorf("sqlite: delete binding: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return ErrRevisionConflict
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	if deleted {
		return "deleted", nil, nil
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE bindings
		    SET archived_path_key = path_key,
		        path_key = 'archived:' || id || ':' || path_key,
		        archived_at = ?,
		        revision = revision + 1,
		        updated_at = ?
		  WHERE id = ? AND revision = ?`,
		now, now, bindingID, expectRev); err != nil {
		if isConstraintError(err) {
			return "", nil, fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return "", nil, fmt.Errorf("sqlite: archive binding: %w", err)
	}
	archived, err := s.Binding(ctx, q, bindingID)
	if err != nil {
		return "", nil, err
	}
	return "archived", archived, nil
}

// RestoreBinding puts the original path key back on an archived binding. When
// another live binding on the same node took that path in the meantime the
// restore is refused with ErrConflict.
func (s *Store) RestoreBinding(ctx context.Context, q Querier, bindingID string, expectRev int64, now int64) (Binding, error) {
	b, err := s.Binding(ctx, q, bindingID)
	if err != nil {
		return Binding{}, err
	}
	if b.ArchivedAt == nil {
		return Binding{}, fmt.Errorf("%w: 绑定未被归档", ErrConflict)
	}
	if expectRev != b.Revision {
		return Binding{}, ErrRevisionConflict
	}
	var archivedKey sql.NullString
	if err := q.QueryRowContext(ctx,
		`SELECT archived_path_key FROM bindings WHERE id = ?`, bindingID).Scan(&archivedKey); err != nil {
		return Binding{}, fmt.Errorf("sqlite: read archived binding path key: %w", err)
	}
	if archivedKey.Valid {
		taken, err := existsRow(ctx, q,
			`SELECT EXISTS(SELECT 1 FROM bindings
			                WHERE node_id = ? AND id <> ? AND archived_at IS NULL AND path_key = ?)`,
			b.NodeID, bindingID, archivedKey.String)
		if err != nil {
			return Binding{}, err
		}
		if taken {
			return Binding{}, fmt.Errorf("%w: 该节点上已有路径键 %q 的绑定", ErrConflict, archivedKey.String)
		}
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE bindings
		    SET path_key = COALESCE(archived_path_key, path_key),
		        archived_path_key = NULL,
		        archived_at = NULL,
		        revision = revision + 1,
		        updated_at = ?
		  WHERE id = ? AND revision = ?`,
		now, bindingID, expectRev); err != nil {
		if isConstraintError(err) {
			return Binding{}, fmt.Errorf("%w: 该节点上的目录已被其他绑定占用", ErrConflict)
		}
		return Binding{}, fmt.Errorf("sqlite: restore binding: %w", err)
	}
	restored, err := s.Binding(ctx, q, bindingID)
	if err != nil {
		return Binding{}, err
	}
	return *restored, nil
}

// ---------------------------------------------------------------------------
// Bots
// ---------------------------------------------------------------------------

// UpdateBotMeta edits a live bot's name, enabled flag and concurrency ceiling
// in one revision-guarded write. A name another live bot of the project
// already carries is refused with ErrConflict.
func (s *Store) UpdateBotMeta(ctx context.Context, q Querier, botID, name string, enabled bool, maxConcurrency int64, expectRev int64, now int64) (Bot, error) {
	b, err := s.Bot(ctx, q, botID)
	if err != nil {
		return Bot{}, err
	}
	if b.ArchivedAt != nil {
		return Bot{}, fmt.Errorf("%w: Bot 已归档，请先恢复再修改", ErrConflict)
	}
	if expectRev != b.Revision {
		return Bot{}, ErrRevisionConflict
	}
	flag := 0
	if enabled {
		flag = 1
	}
	res, err := q.ExecContext(ctx,
		`UPDATE bots
		    SET name = ?, enabled = ?, max_concurrency = ?, revision = revision + 1, updated_at = ?
		  WHERE id = ? AND revision = ? AND archived_at IS NULL`,
		name, flag, maxConcurrency, now, botID, expectRev)
	if err != nil {
		if isConstraintError(err) {
			return Bot{}, fmt.Errorf("%w: Bot 名称 %q 已被同项目其他 Bot 使用或并发上限无效", ErrConflict, name)
		}
		return Bot{}, fmt.Errorf("sqlite: update bot: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return Bot{}, err
	}
	if affected == 0 {
		return Bot{}, ErrRevisionConflict
	}
	updated, err := s.Bot(ctx, q, botID)
	if err != nil {
		return Bot{}, err
	}
	return *updated, nil
}

// ArchiveBot soft archives a bot: it is disabled, its name moves aside so a
// new bot of the same name can be created, and ArchivedAt is set. A bot with
// an active run refuses with ErrResourceBusy.
func (s *Store) ArchiveBot(ctx context.Context, q Querier, botID string, expectRev int64, now int64) (Bot, error) {
	b, err := s.Bot(ctx, q, botID)
	if err != nil {
		return Bot{}, err
	}
	if expectRev != b.Revision {
		return Bot{}, ErrRevisionConflict
	}
	if b.ArchivedAt != nil {
		return *b, nil
	}
	if busy, err := existsRow(ctx, q, `SELECT EXISTS(SELECT 1 FROM runs WHERE bot_id = ? AND active = 1)`, botID); err != nil {
		return Bot{}, err
	} else if busy {
		return Bot{}, fmt.Errorf("%w: Bot 仍有活动运行，不能归档", ErrResourceBusy)
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE bots
		    SET archived_name = name,
		        name = name || '__archived__' || id,
		        enabled = 0,
		        archived_at = ?,
		        revision = revision + 1,
		        updated_at = ?
		  WHERE id = ? AND revision = ? AND archived_at IS NULL`,
		now, now, botID, expectRev); err != nil {
		if isConstraintError(err) {
			return Bot{}, fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return Bot{}, fmt.Errorf("sqlite: archive bot: %w", err)
	}
	archived, err := s.Bot(ctx, q, botID)
	if err != nil {
		return Bot{}, err
	}
	return *archived, nil
}

// RestoreBot brings an archived bot back under its original name. A live bot
// of the project that took the name in the meantime refuses the restore with
// ErrConflict. The bot stays disabled: enabling it is a separate decision.
func (s *Store) RestoreBot(ctx context.Context, q Querier, botID string, expectRev int64, now int64) (Bot, error) {
	b, err := s.Bot(ctx, q, botID)
	if err != nil {
		return Bot{}, err
	}
	if b.ArchivedAt == nil {
		return Bot{}, fmt.Errorf("%w: Bot 未被归档", ErrConflict)
	}
	if expectRev != b.Revision {
		return Bot{}, ErrRevisionConflict
	}
	var archivedName sql.NullString
	if err := q.QueryRowContext(ctx,
		`SELECT archived_name FROM bots WHERE id = ?`, botID).Scan(&archivedName); err != nil {
		return Bot{}, fmt.Errorf("sqlite: read archived bot name: %w", err)
	}
	if archivedName.Valid {
		taken, err := existsRow(ctx, q,
			`SELECT EXISTS(SELECT 1 FROM bots
			                WHERE project_id = ? AND id <> ? AND archived_at IS NULL AND name = ?)`,
			b.ProjectID, botID, archivedName.String)
		if err != nil {
			return Bot{}, err
		}
		if taken {
			return Bot{}, fmt.Errorf("%w: 同项目已有同名 Bot %q", ErrConflict, archivedName.String)
		}
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE bots
		    SET name = COALESCE(archived_name, name),
		        archived_name = NULL,
		        archived_at = NULL,
		        revision = revision + 1,
		        updated_at = ?
		  WHERE id = ? AND revision = ?`,
		now, botID, expectRev); err != nil {
		if isConstraintError(err) {
			return Bot{}, fmt.Errorf("%w: Bot 名称 %q 已被占用", ErrConflict, archivedName.String)
		}
		return Bot{}, fmt.Errorf("sqlite: restore bot: %w", err)
	}
	restored, err := s.Bot(ctx, q, botID)
	if err != nil {
		return Bot{}, err
	}
	return *restored, nil
}

// ---------------------------------------------------------------------------
// Project materials
// ---------------------------------------------------------------------------

// UpdateMaterialMeta edits a live material's name and source reference.
func (s *Store) UpdateMaterialMeta(ctx context.Context, q Querier, materialID, name, sourceRef string, now int64) (Material, error) {
	m, err := s.Material(ctx, q, materialID)
	if err != nil {
		return Material{}, err
	}
	if m.ArchivedAt != nil {
		return Material{}, fmt.Errorf("%w: 材料已归档，请先恢复再修改", ErrConflict)
	}
	res, err := q.ExecContext(ctx,
		`UPDATE materials SET name = ?, source_ref = ?, updated_at = ? WHERE id = ? AND archived_at IS NULL`,
		name, sourceRef, now, materialID)
	if err != nil {
		if isConstraintError(err) {
			return Material{}, fmt.Errorf("%w: 材料名称 %q 已被同项目其他材料使用", ErrConflict, name)
		}
		return Material{}, fmt.Errorf("sqlite: update material: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return Material{}, err
	}
	if affected == 0 {
		return Material{}, ErrNotFound
	}
	updated, err := s.Material(ctx, q, materialID)
	if err != nil {
		return Material{}, err
	}
	return *updated, nil
}

// ArchiveMaterial soft archives a material: its name moves aside so a new
// material of the same name can be created, and ArchivedAt is set.
func (s *Store) ArchiveMaterial(ctx context.Context, q Querier, materialID string, now int64) (Material, error) {
	m, err := s.Material(ctx, q, materialID)
	if err != nil {
		return Material{}, err
	}
	if m.ArchivedAt != nil {
		return *m, nil
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE materials
		    SET archived_name = name,
		        name = name || '__archived__' || id,
		        archived_at = ?,
		        updated_at = ?
		  WHERE id = ? AND archived_at IS NULL`,
		now, now, materialID); err != nil {
		if isConstraintError(err) {
			return Material{}, fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return Material{}, fmt.Errorf("sqlite: archive material: %w", err)
	}
	archived, err := s.Material(ctx, q, materialID)
	if err != nil {
		return Material{}, err
	}
	return *archived, nil
}

// RestoreMaterial brings an archived material back under its original name. A
// live material of the project that took the name refuses the restore with
// ErrConflict.
func (s *Store) RestoreMaterial(ctx context.Context, q Querier, materialID string, now int64) (Material, error) {
	m, err := s.Material(ctx, q, materialID)
	if err != nil {
		return Material{}, err
	}
	if m.ArchivedAt == nil {
		return Material{}, fmt.Errorf("%w: 材料未被归档", ErrConflict)
	}
	var archivedName sql.NullString
	if err := q.QueryRowContext(ctx,
		`SELECT archived_name FROM materials WHERE id = ?`, materialID).Scan(&archivedName); err != nil {
		return Material{}, fmt.Errorf("sqlite: read archived material name: %w", err)
	}
	if archivedName.Valid {
		taken, err := existsRow(ctx, q,
			`SELECT EXISTS(SELECT 1 FROM materials
			                WHERE project_id = ? AND id <> ? AND archived_at IS NULL AND name = ?)`,
			m.ProjectID, materialID, archivedName.String)
		if err != nil {
			return Material{}, err
		}
		if taken {
			return Material{}, fmt.Errorf("%w: 同项目已有同名材料 %q", ErrConflict, archivedName.String)
		}
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE materials
		    SET name = COALESCE(archived_name, name),
		        archived_name = NULL,
		        archived_at = NULL,
		        updated_at = ?
		  WHERE id = ? AND archived_at IS NOT NULL`,
		now, materialID); err != nil {
		if isConstraintError(err) {
			return Material{}, fmt.Errorf("%w: 材料名称 %q 已被占用", ErrConflict, archivedName.String)
		}
		return Material{}, fmt.Errorf("sqlite: restore material: %w", err)
	}
	restored, err := s.Material(ctx, q, materialID)
	if err != nil {
		return Material{}, err
	}
	return *restored, nil
}

// ---------------------------------------------------------------------------
// Tasks and assignments
// ---------------------------------------------------------------------------

// ArchiveTask soft archives a task: its state moves to 'archived' and the
// state it had is kept in pre_archive_state so a restore puts it back. A task
// with an active run refuses with ErrResourceBusy.
func (s *Store) ArchiveTask(ctx context.Context, q Querier, taskID string, expectRev int64, now int64) (Task, error) {
	t, err := s.Task(ctx, q, taskID)
	if err != nil {
		return Task{}, err
	}
	if expectRev != t.Revision {
		return Task{}, ErrRevisionConflict
	}
	if t.ArchivedAt != nil || t.State == "archived" {
		return *t, nil
	}
	if busy, err := existsRow(ctx, q, `SELECT EXISTS(SELECT 1 FROM runs WHERE task_id = ? AND active = 1)`, taskID); err != nil {
		return Task{}, err
	} else if busy {
		return Task{}, fmt.Errorf("%w: 任务仍有活动运行，不能归档", ErrResourceBusy)
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE tasks
		    SET pre_archive_state = state,
		        state = 'archived',
		        archived_at = ?,
		        revision = revision + 1,
		        updated_at = ?
		  WHERE id = ? AND revision = ?`,
		now, now, taskID, expectRev); err != nil {
		if isConstraintError(err) {
			return Task{}, fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return Task{}, fmt.Errorf("sqlite: archive task: %w", err)
	}
	archived, err := s.Task(ctx, q, taskID)
	if err != nil {
		return Task{}, err
	}
	return *archived, nil
}

// RestoreTask brings an archived task back to the state it had before it was
// archived (or 'draft' when no pre-archive state was recorded).
func (s *Store) RestoreTask(ctx context.Context, q Querier, taskID string, expectRev int64, now int64) (Task, error) {
	t, err := s.Task(ctx, q, taskID)
	if err != nil {
		return Task{}, err
	}
	if t.ArchivedAt == nil && t.State != "archived" {
		return Task{}, fmt.Errorf("%w: 任务未被归档", ErrConflict)
	}
	if expectRev != t.Revision {
		return Task{}, ErrRevisionConflict
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE tasks
		    SET state = COALESCE(pre_archive_state, 'draft'),
		        pre_archive_state = NULL,
		        archived_at = NULL,
		        revision = revision + 1,
		        updated_at = ?
		  WHERE id = ? AND revision = ?`,
		now, taskID, expectRev); err != nil {
		if isConstraintError(err) {
			return Task{}, fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return Task{}, fmt.Errorf("sqlite: restore task: %w", err)
	}
	restored, err := s.Task(ctx, q, taskID)
	if err != nil {
		return Task{}, err
	}
	return *restored, nil
}

// RetireAssignment retires one assignment of a task. It refuses with
// ErrResourceBusy while the assignment has an active run, or while another
// live assignment's current revision still declares it as an upstream
// prerequisite (that dependency has to be removed first).
func (s *Store) RetireAssignment(ctx context.Context, q Querier, assignmentID string, expectRev int64, now int64) (Assignment, error) {
	a, err := s.Assignment(ctx, q, assignmentID)
	if err != nil {
		return Assignment{}, err
	}
	if expectRev != a.Revision {
		return Assignment{}, ErrRevisionConflict
	}
	if a.RetiredAt != nil {
		return *a, nil
	}
	if busy, err := existsRow(ctx, q,
		`SELECT EXISTS(SELECT 1 FROM runs WHERE assignment_id = ? AND active = 1)`, assignmentID); err != nil {
		return Assignment{}, err
	} else if busy {
		return Assignment{}, fmt.Errorf("%w: 分工仍有活动运行，不能退役", ErrResourceBusy)
	}
	if busy, err := existsRow(ctx, q,
		`SELECT EXISTS(
		     SELECT 1 FROM assignment_prerequisites p
		       JOIN assignments d ON d.id = p.assignment_id
		      WHERE p.upstream_assignment_id = ?
		        AND d.id <> ?
		        AND d.retired_at IS NULL
		        AND p.assignment_revision = d.revision)`,
		assignmentID, assignmentID); err != nil {
		return Assignment{}, err
	} else if busy {
		return Assignment{}, fmt.Errorf("%w: 其他未退役分工的当前前置依赖仍引用该分工，请先移除下游前置依赖", ErrResourceBusy)
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE assignments SET retired_at = ?, revision = revision + 1, updated_at = ?
		  WHERE id = ? AND revision = ?`,
		now, now, assignmentID, expectRev); err != nil {
		if isConstraintError(err) {
			return Assignment{}, fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return Assignment{}, fmt.Errorf("sqlite: retire assignment: %w", err)
	}
	retired, err := s.Assignment(ctx, q, assignmentID)
	if err != nil {
		return Assignment{}, err
	}
	return *retired, nil
}
