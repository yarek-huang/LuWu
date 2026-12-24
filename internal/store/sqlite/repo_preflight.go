package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// InputSnapshot is the immutable input set behind one preflight: the fixed
// configuration, the manifest of material versions, the budget and the
// omissions. Later edits to a bot, a material or an assignment never rewrite
// it; the rows are append only.
type InputSnapshot struct {
	ID                 string
	ProjectID          string
	TaskID             string
	AssignmentID       string
	AssignmentRevision int64
	TaskRevision       int64
	BotID              string
	BotVersionID       string
	ConfigJSON         string
	ManifestJSON       string
	RenderedDigest     string
	RenderedBytes      int64
	BudgetJSON         string
	OmissionsJSON      string
	CreatedAt          int64
}

// SnapshotMaterial is one material version frozen into a snapshot.
type SnapshotMaterial struct {
	ID               string
	SnapshotID       string
	Ordinal          int
	SourceRef        string
	SourceRevision   int64
	MaterialID       string
	MaterialRevision int64
	ContentDigest    string
	BlobRef          string
	ByteSize         int64
	RenderedBytes    int64
	Required         bool
	Sensitivity      string
	Authorized       bool
	Included         bool
	OmissionReason   string
}

// Preflight is the immutable confirmation credential of one assembly.
// `ConsumedByRequest` is the only column a later dispatch may set, and only
// once: a stale or expired preflight is replaced, never revived.
type Preflight struct {
	ID                   string
	ProjectID            string
	TaskID               string
	AssignmentID         string
	AssignmentRevision   int64
	TaskRevision         int64
	BotID                string
	BotVersionID         string
	BindingID            *string
	BindingRevision      *int64
	NodeID               *string
	CapabilitySnapshotID *string
	SnapshotID           string
	BaselineAlgorithm    string
	BaselineOID          string
	Verdict              string
	PlanJSON             string
	PlanDigest           string
	ExpiresAt            int64
	ConsumedByRequest    *string
	CreatedBy            string
	CreatedAt            int64
}

// InsertInputSnapshot stores a snapshot and its material rows. Both tables are
// append only, so a partial write cannot be completed later: the caller runs
// this inside the same transaction as the preflight that references it.
func (s *Store) InsertInputSnapshot(ctx context.Context, q Querier, snap InputSnapshot, materials []SnapshotMaterial) error {
	if _, err := q.ExecContext(ctx,
		`INSERT INTO input_snapshots
		   (id, project_id, task_id, assignment_id, assignment_revision, task_revision,
		    bot_id, bot_version_id, config_json, manifest_json, rendered_digest, rendered_bytes,
		    budget_json, omissions_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		snap.ID, snap.ProjectID, snap.TaskID, snap.AssignmentID, snap.AssignmentRevision,
		snap.TaskRevision, snap.BotID, snap.BotVersionID, snap.ConfigJSON, snap.ManifestJSON,
		snap.RenderedDigest, snap.RenderedBytes, snap.BudgetJSON, snap.OmissionsJSON, snap.CreatedAt); err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: input snapshot rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert input snapshot: %w", err)
	}
	for _, m := range materials {
		if err := s.insertSnapshotMaterial(ctx, q, m); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) insertSnapshotMaterial(ctx context.Context, q Querier, m SnapshotMaterial) error {
	booleans := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO context_materials
		   (id, snapshot_id, ordinal, source_ref, source_revision, material_id, material_revision,
		    content_digest, blob_ref, byte_size, rendered_bytes, required, sensitivity, authorized,
		    included, omission_reason)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.SnapshotID, m.Ordinal, m.SourceRef, m.SourceRevision, m.MaterialID,
		m.MaterialRevision, m.ContentDigest, m.BlobRef, m.ByteSize, m.RenderedBytes,
		booleans(m.Required), m.Sensitivity, booleans(m.Authorized), booleans(m.Included),
		m.OmissionReason)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: material %s@%d cannot be frozen: %v", ErrConflict, m.MaterialID, m.MaterialRevision, err)
		}
		return fmt.Errorf("sqlite: insert context material: %w", err)
	}
	return nil
}

// InputSnapshot loads one snapshot.
func (s *Store) InputSnapshot(ctx context.Context, q Querier, id string) (*InputSnapshot, error) {
	var snap InputSnapshot
	err := q.QueryRowContext(ctx,
		`SELECT id, project_id, task_id, assignment_id, assignment_revision, task_revision,
		        bot_id, bot_version_id, config_json, manifest_json, rendered_digest, rendered_bytes,
		        budget_json, omissions_json, created_at
		   FROM input_snapshots WHERE id = ?`, id).
		Scan(&snap.ID, &snap.ProjectID, &snap.TaskID, &snap.AssignmentID, &snap.AssignmentRevision,
			&snap.TaskRevision, &snap.BotID, &snap.BotVersionID, &snap.ConfigJSON, &snap.ManifestJSON,
			&snap.RenderedDigest, &snap.RenderedBytes, &snap.BudgetJSON, &snap.OmissionsJSON, &snap.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read input snapshot: %w", err)
	}
	return &snap, nil
}

// SnapshotMaterials returns the frozen material rows of a snapshot.
func (s *Store) SnapshotMaterials(ctx context.Context, q Querier, snapshotID string) ([]SnapshotMaterial, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, snapshot_id, ordinal, source_ref, source_revision, material_id, material_revision,
		        content_digest, blob_ref, byte_size, rendered_bytes, required, sensitivity, authorized,
		        included, omission_reason
		   FROM context_materials WHERE snapshot_id = ? ORDER BY ordinal ASC`, snapshotID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list snapshot materials: %w", err)
	}
	defer rows.Close()
	var out []SnapshotMaterial
	for rows.Next() {
		var (
			m                              SnapshotMaterial
			required, authorized, included int
		)
		if err := rows.Scan(&m.ID, &m.SnapshotID, &m.Ordinal, &m.SourceRef, &m.SourceRevision,
			&m.MaterialID, &m.MaterialRevision, &m.ContentDigest, &m.BlobRef, &m.ByteSize,
			&m.RenderedBytes, &required, &m.Sensitivity, &authorized, &included, &m.OmissionReason); err != nil {
			return nil, err
		}
		m.Required = required == 1
		m.Authorized = authorized == 1
		m.Included = included == 1
		out = append(out, m)
	}
	return out, rows.Err()
}

// InsertPreflight stores the confirmation credential.
func (s *Store) InsertPreflight(ctx context.Context, q Querier, p Preflight) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO preflights
		   (id, project_id, task_id, assignment_id, assignment_revision, task_revision, bot_id,
		    bot_version_id, binding_id, binding_revision, node_id, capability_snapshot_id,
		    snapshot_id, baseline_algorithm, baseline_oid, verdict, plan_json, plan_digest,
		    expires_at, consumed_by_request, created_by, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.ProjectID, p.TaskID, p.AssignmentID, p.AssignmentRevision, p.TaskRevision, p.BotID,
		p.BotVersionID, p.BindingID, p.BindingRevision, p.NodeID, p.CapabilitySnapshotID,
		p.SnapshotID, p.BaselineAlgorithm, p.BaselineOID, p.Verdict, p.PlanJSON, p.PlanDigest,
		p.ExpiresAt, p.ConsumedByRequest, p.CreatedBy, p.CreatedAt)
	if err != nil {
		if isConstraintError(err, "preflights.assignment_id", "preflights.plan_digest") {
			return fmt.Errorf("%w: an identical plan was already confirmed", ErrConflict)
		}
		if isConstraintError(err) {
			return fmt.Errorf("%w: preflight rejected: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert preflight: %w", err)
	}
	return nil
}

// Preflight loads one preflight.
func (s *Store) Preflight(ctx context.Context, q Querier, id string) (*Preflight, error) {
	row := q.QueryRowContext(ctx, preflightSelect+` WHERE id = ?`, id)
	p, err := scanPreflight(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read preflight: %w", err)
	}
	return p, nil
}

// LatestPreflightForAssignment returns the newest preflight of an assignment.
func (s *Store) LatestPreflightForAssignment(ctx context.Context, q Querier, assignmentID string) (*Preflight, error) {
	row := q.QueryRowContext(ctx,
		preflightSelect+` WHERE assignment_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1`, assignmentID)
	p, err := scanPreflight(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read latest preflight: %w", err)
	}
	return p, nil
}

// ConsumePreflight marks a preflight as used by one dispatch request. It is a
// conditional update: a preflight already consumed by another request, expired
// or blocked is refused, so the same credential can never authorise two starts.
func (s *Store) ConsumePreflight(ctx context.Context, q Querier, id, requestID string, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE preflights SET consumed_by_request = ?
		  WHERE id = ? AND consumed_by_request IS NULL AND expires_at > ? AND verdict = 'ready'`,
		requestID, id, now)
	if err != nil {
		if isConstraintError(err, "immutable") {
			return fmt.Errorf("%w: preflight is immutable except for the consuming request", ErrConflict)
		}
		return fmt.Errorf("sqlite: consume preflight: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrConflict
	}
	return nil
}

const preflightSelect = `SELECT id, project_id, task_id, assignment_id, assignment_revision, task_revision,
	bot_id, bot_version_id, binding_id, binding_revision, node_id, capability_snapshot_id,
	snapshot_id, baseline_algorithm, baseline_oid, verdict, plan_json, plan_digest, expires_at,
	consumed_by_request, created_by, created_at FROM preflights`

func scanPreflight(row scanner) (*Preflight, error) {
	var (
		p                    Preflight
		binding, node, cap   sql.NullString
		bindingRev, consumed sql.NullInt64
		consumedBy           sql.NullString
	)
	if err := row.Scan(&p.ID, &p.ProjectID, &p.TaskID, &p.AssignmentID, &p.AssignmentRevision,
		&p.TaskRevision, &p.BotID, &p.BotVersionID, &binding, &bindingRev, &node, &cap,
		&p.SnapshotID, &p.BaselineAlgorithm, &p.BaselineOID, &p.Verdict, &p.PlanJSON, &p.PlanDigest,
		&p.ExpiresAt, &consumedBy, &p.CreatedBy, &p.CreatedAt); err != nil {
		return nil, err
	}
	_ = consumed
	if binding.Valid {
		v := binding.String
		p.BindingID = &v
	}
	if bindingRev.Valid {
		v := bindingRev.Int64
		p.BindingRevision = &v
	}
	if node.Valid {
		v := node.String
		p.NodeID = &v
	}
	if cap.Valid {
		v := cap.String
		p.CapabilitySnapshotID = &v
	}
	if consumedBy.Valid {
		v := consumedBy.String
		p.ConsumedByRequest = &v
	}
	return &p, nil
}
