package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Node is one machine that can execute work. Its identity is independent of
// any entry point address: the same node may be reachable through several
// verified entry points, and they all share its path protection, resource
// checks and identity state (§5.5).
type Node struct {
	ID                   string
	WorkspaceID          string
	OwnerActorID         string
	DisplayName          string
	IdentityState        string
	OS                   string
	AllowedRoot          string
	CapabilitySnapshotID *string
	Revision             int64
	CreatedAt            int64
	UpdatedAt            int64
	ArchivedAt           *int64
}

// NodeEndpoint is one entry point of a node. An address belongs to exactly one
// live node: sharing it between two live nodes is refused, never merged. An
// archived node keeps its endpoint rows and reports the address it was
// registered with, while the address itself is free for another node.
type NodeEndpoint struct {
	ID                  string
	NodeID              string
	ConnectionRef       string
	IdentityEvidenceRef string
	State               string
	VerifiedAt          *int64
	Revision            int64
	CreatedAt           int64
	UpdatedAt           int64
}

// CapabilitySnapshot is an append-only observation of a node. Source is the
// distinction the preflight depends on: `node_observed` was produced by the
// node's runtime, `client_report` was typed in by a person and proves nothing.
type CapabilitySnapshot struct {
	ID                 string
	NodeID             string
	EndpointID         *string
	ConnectionRef      string
	ConnectionEpoch    string
	RuntimeInstanceRef string
	Generation         int64
	Version            string
	MethodsJSON        string
	FeaturesJSON       string
	ToolsJSON          string
	SchemaDigest       string
	SchemaMatches      bool
	Decision           string
	MissingJSON        string
	DegradationsJSON   string
	Result             string
	Source             string
	ReportedBy         *string
	Note               string
	ObservedAt         int64
	RecordedAt         int64
}

// InsertNode stores a new node at revision 1.
func (s *Store) InsertNode(ctx context.Context, q Querier, n Node) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO nodes (id, workspace_id, owner_actor_id, display_name, identity_state, os,
		                    allowed_root, capability_snapshot_id, revision, created_at, updated_at, archived_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		n.ID, n.WorkspaceID, n.OwnerActorID, n.DisplayName, n.IdentityState, n.OS,
		n.AllowedRoot, n.CapabilitySnapshotID, n.Revision, n.CreatedAt, n.UpdatedAt, n.ArchivedAt)
	if err != nil {
		return fmt.Errorf("sqlite: insert node: %w", err)
	}
	return nil
}

// Node loads one node.
func (s *Store) Node(ctx context.Context, q Querier, id string) (*Node, error) {
	row := q.QueryRowContext(ctx,
		`SELECT id, workspace_id, owner_actor_id, display_name, identity_state, os,
		        allowed_root, capability_snapshot_id, revision, created_at, updated_at, archived_at
		   FROM nodes WHERE id = ?`, id)
	n, err := scanNode(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read node: %w", err)
	}
	return n, nil
}

// ListNodes returns the live (not archived) nodes of a workspace.
// ListNodesAll shows archived nodes too when includeArchived is true.
func (s *Store) ListNodes(ctx context.Context, q Querier, workspaceID string) ([]Node, error) {
	return s.ListNodesAll(ctx, q, workspaceID, false)
}

type scanner interface{ Scan(dest ...any) error }

func scanNode(row scanner) (*Node, error) {
	var (
		n        Node
		capID    sql.NullString
		archived sql.NullInt64
	)
	if err := row.Scan(&n.ID, &n.WorkspaceID, &n.OwnerActorID, &n.DisplayName, &n.IdentityState,
		&n.OS, &n.AllowedRoot, &capID, &n.Revision, &n.CreatedAt, &n.UpdatedAt, &archived); err != nil {
		return nil, err
	}
	if capID.Valid {
		v := capID.String
		n.CapabilitySnapshotID = &v
	}
	if archived.Valid {
		v := archived.Int64
		n.ArchivedAt = &v
	}
	return &n, nil
}

// UpdateNodePath changes the display name and the allowed root. The revision
// comparison is repeated in the WHERE clause, so a concurrent writer is
// rejected with ErrStaleRevision. Changing the root makes existing preflights
// stale: the plan is recomputed and compared, never patched.
func (s *Store) UpdateNodePath(ctx context.Context, q Querier, id, displayName, allowedRoot string, expectRevision, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE nodes SET display_name = ?, allowed_root = ?, revision = revision + 1, updated_at = ?
		  WHERE id = ? AND revision = ?`, displayName, allowedRoot, now, id, expectRevision)
	if err != nil {
		return fmt.Errorf("sqlite: update node: %w", err)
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

// SetNodeCapabilitySnapshot records which node observation may be presented as
// this node's capability, and confirms the identity when the observation
// proved it. The trigger refuses a snapshot of another node or a client report.
func (s *Store) SetNodeCapabilitySnapshot(ctx context.Context, q Querier, nodeID, snapshotID, identityState string, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE nodes SET capability_snapshot_id = ?, identity_state = ?, revision = revision + 1, updated_at = ?
		  WHERE id = ?`, snapshotID, identityState, now, nodeID)
	if err != nil {
		if isConstraintError(err, "capability snapshot") {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: set node capability snapshot: %w", err)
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

// InsertNodeEndpoint adds an entry point to a node. The same address used by
// another node is a conflict: an alias cannot be shared to bypass path
// protection or identity checks.
func (s *Store) InsertNodeEndpoint(ctx context.Context, q Querier, e NodeEndpoint) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO node_endpoints (id, node_id, connection_ref, identity_evidence_ref, state,
		                             verified_at, revision, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ID, e.NodeID, e.ConnectionRef, e.IdentityEvidenceRef, e.State,
		e.VerifiedAt, e.Revision, e.CreatedAt, e.UpdatedAt)
	if err != nil {
		if isConstraintError(err, "node_endpoints.connection_ref") {
			return fmt.Errorf("%w: entry point %q already belongs to a node", ErrConflict, e.ConnectionRef)
		}
		if isConstraintError(err, "node_endpoints.node_id") {
			return fmt.Errorf("%w: entry point %q already belongs to this node", ErrConflict, e.ConnectionRef)
		}
		return fmt.Errorf("sqlite: insert node endpoint: %w", err)
	}
	return nil
}

// NodeEndpointByAddress finds the live node that owns an entry point address.
//
// It answers about occupation, so it reads the live column: an archived node's
// entry point carries a placeholder there and its original address already
// belongs to whoever registered it next.
func (s *Store) NodeEndpointByAddress(ctx context.Context, q Querier, connectionRef string) (*NodeEndpoint, error) {
	row := q.QueryRowContext(ctx,
		endpointSelect+` WHERE connection_ref = ? AND archived_connection_ref IS NULL`, connectionRef)
	e, err := scanEndpoint(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read node endpoint: %w", err)
	}
	return e, nil
}

// ListNodeEndpoints returns every entry point of one node, under the address it
// was registered with: an archived node's endpoint keeps its original address
// in archived_connection_ref while the live column carries a placeholder.
func (s *Store) ListNodeEndpoints(ctx context.Context, q Querier, nodeID string) ([]NodeEndpoint, error) {
	rows, err := q.QueryContext(ctx,
		endpointSelect+` WHERE node_id = ? ORDER BY created_at ASC, conn_ref ASC`, nodeID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list node endpoints: %w", err)
	}
	defer rows.Close()
	var out []NodeEndpoint
	for rows.Next() {
		e, err := scanEndpoint(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

// endpointSelect projects the display connection reference: an archived node's
// entry point keeps its original address in archived_connection_ref while the
// live column carries a placeholder that frees one_node_per_endpoint_address.
const endpointSelect = `SELECT id, node_id, COALESCE(archived_connection_ref, connection_ref) AS conn_ref,
	identity_evidence_ref, state, verified_at, revision, created_at, updated_at
	FROM node_endpoints`

func scanEndpoint(row scanner) (*NodeEndpoint, error) {
	var (
		e        NodeEndpoint
		verified sql.NullInt64
	)
	if err := row.Scan(&e.ID, &e.NodeID, &e.ConnectionRef, &e.IdentityEvidenceRef, &e.State,
		&verified, &e.Revision, &e.CreatedAt, &e.UpdatedAt); err != nil {
		return nil, err
	}
	if verified.Valid {
		v := verified.Int64
		e.VerifiedAt = &v
	}
	return &e, nil
}

// VerifyNodeEndpoint records the identity evidence that confirmed an entry
// point. Only a node observation supplies such evidence.
func (s *Store) VerifyNodeEndpoint(ctx context.Context, q Querier, id, evidenceRef string, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE node_endpoints
		    SET state = 'verified', identity_evidence_ref = ?, verified_at = ?,
		        revision = revision + 1, updated_at = ?
		  WHERE id = ?`, evidenceRef, now, now, id)
	if err != nil {
		return fmt.Errorf("sqlite: verify node endpoint: %w", err)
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

// InsertCapabilitySnapshot appends one observation. The table is append only,
// so a mistaken report is superseded by a newer one instead of edited.
func (s *Store) InsertCapabilitySnapshot(ctx context.Context, q Querier, c CapabilitySnapshot) error {
	matches := 0
	if c.SchemaMatches {
		matches = 1
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO capability_snapshots
		   (id, node_id, endpoint_id, connection_ref, connection_epoch, runtime_instance_ref,
		    generation, version, methods_json, features_json, tools_json, schema_digest,
		    schema_matches, decision, missing_json, degradations_json, result, source,
		    reported_by, note, observed_at, recorded_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.NodeID, c.EndpointID, c.ConnectionRef, c.ConnectionEpoch, c.RuntimeInstanceRef,
		c.Generation, c.Version, c.MethodsJSON, c.FeaturesJSON, c.ToolsJSON, c.SchemaDigest,
		matches, c.Decision, c.MissingJSON, c.DegradationsJSON, c.Result, c.Source,
		c.ReportedBy, c.Note, c.ObservedAt, c.RecordedAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert capability snapshot: %w", err)
	}
	return nil
}

// CapabilitySnapshotByID loads one observation.
func (s *Store) CapabilitySnapshotByID(ctx context.Context, q Querier, id string) (*CapabilitySnapshot, error) {
	row := q.QueryRowContext(ctx, capabilitySnapshotSelect+` WHERE id = ?`, id)
	c, err := scanCapability(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read capability snapshot: %w", err)
	}
	return c, nil
}

// LatestCapabilitySnapshot returns the newest observation of one source. A
// node with no observation of that source reports ErrNotFound, which is what
// keeps a client report from standing in for a node observation.
func (s *Store) LatestCapabilitySnapshot(ctx context.Context, q Querier, nodeID, source string) (*CapabilitySnapshot, error) {
	row := q.QueryRowContext(ctx,
		capabilitySnapshotSelect+` WHERE node_id = ? AND source = ? ORDER BY recorded_at DESC, rowid DESC LIMIT 1`,
		nodeID, source)
	c, err := scanCapability(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read latest capability snapshot: %w", err)
	}
	return c, nil
}

// ListCapabilitySnapshots returns the observations of a node, newest first.
func (s *Store) ListCapabilitySnapshots(ctx context.Context, q Querier, nodeID string, limit int) ([]CapabilitySnapshot, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := q.QueryContext(ctx,
		capabilitySnapshotSelect+` WHERE node_id = ? ORDER BY recorded_at DESC, rowid DESC LIMIT ?`, nodeID, limit)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list capability snapshots: %w", err)
	}
	defer rows.Close()
	var out []CapabilitySnapshot
	for rows.Next() {
		c, err := scanCapability(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

const capabilitySnapshotSelect = `SELECT id, node_id, endpoint_id, connection_ref, connection_epoch,
	runtime_instance_ref, generation, version, methods_json, features_json, tools_json,
	schema_digest, schema_matches, decision, missing_json, degradations_json, result, source,
	reported_by, note, observed_at, recorded_at FROM capability_snapshots`

func scanCapability(row scanner) (*CapabilitySnapshot, error) {
	var (
		c        CapabilitySnapshot
		endpoint sql.NullString
		reporter sql.NullString
		matches  int
	)
	if err := row.Scan(&c.ID, &c.NodeID, &endpoint, &c.ConnectionRef, &c.ConnectionEpoch,
		&c.RuntimeInstanceRef, &c.Generation, &c.Version, &c.MethodsJSON, &c.FeaturesJSON,
		&c.ToolsJSON, &c.SchemaDigest, &matches, &c.Decision, &c.MissingJSON, &c.DegradationsJSON,
		&c.Result, &c.Source, &reporter, &c.Note, &c.ObservedAt, &c.RecordedAt); err != nil {
		return nil, err
	}
	c.SchemaMatches = matches == 1
	if endpoint.Valid {
		v := endpoint.String
		c.EndpointID = &v
	}
	if reporter.Valid {
		v := reporter.String
		c.ReportedBy = &v
	}
	return &c, nil
}
