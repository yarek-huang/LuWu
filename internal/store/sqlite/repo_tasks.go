package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Task is the whole acceptance unit: goal plus acceptance items. A task is
// never a single terminal run.
type Task struct {
	ID            string
	ProjectID     string
	OwnerActorID  string
	Title         string
	Goal          string
	State         string
	Revision      int64
	ScopeRevision int64
	CreatedAt     int64
	UpdatedAt     int64
	ArchivedAt    *int64
}

// TaskRevision is one immutable snapshot of a task's scope and acceptance
// items, kept so a later edit never rewrites what was agreed.
type TaskRevision struct {
	ID           string
	TaskID       string
	Revision     int64
	SnapshotJSON string
	Reason       string
	CreatedBy    string
	CreatedAt    int64
}

// AcceptanceItem is the stable identity of one acceptance requirement.
type AcceptanceItem struct {
	ID              string
	TaskID          string
	StableKey       string
	CurrentRevision int64
	RetiredAt       *int64
	CreatedAt       int64
}

// AcceptanceItemRevision is one immutable version of an acceptance item with
// the required inputs of that version.
type AcceptanceItemRevision struct {
	ID                 string
	ItemID             string
	TaskID             string
	Revision           int64
	Text               string
	Required           bool
	VerificationMethod string
	InputKind          string
	ChangeReason       string
	CreatedBy          string
	CreatedAt          int64
	RequiredRepos      []string
	RequiredMaterials  []string
}

// Assignment is a piece of work inside a task that can be owned and delivered
// separately. Retries create new runs, not new assignments.
type Assignment struct {
	ID                string
	TaskID            string
	ProjectID         string
	BotID             string
	BindingID         *string
	Required          bool
	Goal              string
	ExpectedDelivery  string
	Revision          int64
	CurrentDeliveryID *string
	ReviewState       string
	CreatedAt         int64
	UpdatedAt         int64
	RetiredAt         *int64
}

// AssignmentRevision is one immutable snapshot of an assignment.
type AssignmentRevision struct {
	ID           string
	AssignmentID string
	Revision     int64
	SnapshotJSON string
	Reason       string
	CreatedBy    string
	CreatedAt    int64
}

// Prerequisite is one start requirement of an assignment revision.
type Prerequisite struct {
	ID                   string
	AssignmentID         string
	AssignmentRevision   int64
	Kind                 string
	UpstreamAssignmentID *string
	DeliveryID           *string
	RequiredOID          *string
	TargetNodeID         *string
	Note                 string
	CreatedAt            int64
}

// Prerequisite kinds.
const (
	PrereqUpstreamDelivered = "upstream_delivered"
	PrereqDeliveryConfirmed = "delivery_confirmed"
	PrereqVersionAvailable  = "version_available"
)

// InsertTask stores a new task.
func (s *Store) InsertTask(ctx context.Context, q Querier, t Task) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO tasks (id, project_id, owner_actor_id, title, goal, state, revision,
		                    scope_revision, created_at, updated_at, archived_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.ProjectID, t.OwnerActorID, t.Title, t.Goal, t.State, t.Revision,
		t.ScopeRevision, t.CreatedAt, t.UpdatedAt, t.ArchivedAt)
	if err != nil {
		return fmt.Errorf("sqlite: insert task: %w", err)
	}
	return nil
}

// Task loads one task.
func (s *Store) Task(ctx context.Context, q Querier, id string) (*Task, error) {
	row := q.QueryRowContext(ctx, taskSelect+` WHERE id = ?`, id)
	t, err := scanTask(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read task: %w", err)
	}
	return t, nil
}

// ListTasks returns the tasks of a project.
func (s *Store) ListTasks(ctx context.Context, q Querier, projectID string) ([]Task, error) {
	rows, err := q.QueryContext(ctx,
		taskSelect+` WHERE project_id = ? ORDER BY created_at ASC, id ASC`, projectID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list tasks: %w", err)
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

const taskSelect = `SELECT id, project_id, owner_actor_id, title, goal, state, revision,
	scope_revision, created_at, updated_at, archived_at FROM tasks`

func scanTask(row scanner) (*Task, error) {
	var (
		t        Task
		archived sql.NullInt64
	)
	if err := row.Scan(&t.ID, &t.ProjectID, &t.OwnerActorID, &t.Title, &t.Goal, &t.State,
		&t.Revision, &t.ScopeRevision, &t.CreatedAt, &t.UpdatedAt, &archived); err != nil {
		return nil, err
	}
	if archived.Valid {
		v := archived.Int64
		t.ArchivedAt = &v
	}
	return &t, nil
}

// UpdateTask advances a task's revision with new goal text.
func (s *Store) UpdateTask(ctx context.Context, q Querier, id, title, goal string, expectRevision, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE tasks SET title = ?, goal = ?, revision = revision + 1, scope_revision = scope_revision + 1,
		        updated_at = ?
		  WHERE id = ? AND revision = ?`, title, goal, now, id, expectRevision)
	if err != nil {
		return fmt.Errorf("sqlite: update task: %w", err)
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

// SetTaskState changes the task state and advances the revision.
func (s *Store) SetTaskState(ctx context.Context, q Querier, id, state string, expectRevision, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE tasks SET state = ?, revision = revision + 1, updated_at = ? WHERE id = ? AND revision = ?`,
		state, now, id, expectRevision)
	if err != nil {
		return fmt.Errorf("sqlite: set task state: %w", err)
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

// InsertTaskRevision appends one task revision snapshot.
func (s *Store) InsertTaskRevision(ctx context.Context, q Querier, r TaskRevision) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO task_revisions (id, task_id, revision, snapshot_json, reason, created_by, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.TaskID, r.Revision, r.SnapshotJSON, r.Reason, r.CreatedBy, r.CreatedAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: task revision %d already exists", ErrConflict, r.Revision)
		}
		return fmt.Errorf("sqlite: insert task revision: %w", err)
	}
	return nil
}

// InsertAcceptanceItem stores a new acceptance item.
func (s *Store) InsertAcceptanceItem(ctx context.Context, q Querier, item AcceptanceItem) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO acceptance_items (id, task_id, stable_key, current_revision, retired_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		item.ID, item.TaskID, item.StableKey, item.CurrentRevision, item.RetiredAt, item.CreatedAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: acceptance item %q already exists", ErrConflict, item.StableKey)
		}
		return fmt.Errorf("sqlite: insert acceptance item: %w", err)
	}
	return nil
}

// ListAcceptanceItems returns the stable rows of a task's acceptance items.
func (s *Store) ListAcceptanceItems(ctx context.Context, q Querier, taskID string) ([]AcceptanceItem, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, task_id, stable_key, current_revision, retired_at, created_at
		   FROM acceptance_items WHERE task_id = ? ORDER BY stable_key ASC, id ASC`, taskID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list acceptance item rows: %w", err)
	}
	defer rows.Close()
	var out []AcceptanceItem
	for rows.Next() {
		var (
			item    AcceptanceItem
			retired sql.NullInt64
		)
		if err := rows.Scan(&item.ID, &item.TaskID, &item.StableKey, &item.CurrentRevision,
			&retired, &item.CreatedAt); err != nil {
			return nil, err
		}
		if retired.Valid {
			v := retired.Int64
			item.RetiredAt = &v
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// InsertAcceptanceItemRevision appends one immutable item revision and records
// its required inputs.
func (s *Store) InsertAcceptanceItemRevision(ctx context.Context, q Querier, rev AcceptanceItemRevision) error {
	required := 0
	if rev.Required {
		required = 1
	}
	if _, err := q.ExecContext(ctx,
		`INSERT INTO acceptance_item_revisions
		   (id, item_id, task_id, revision, text, required, verification_method, input_kind,
		    change_reason, created_by, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rev.ID, rev.ItemID, rev.TaskID, rev.Revision, rev.Text, required, rev.VerificationMethod,
		rev.InputKind, rev.ChangeReason, rev.CreatedBy, rev.CreatedAt); err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: acceptance item revision %d already exists", ErrConflict, rev.Revision)
		}
		return fmt.Errorf("sqlite: insert acceptance item revision: %w", err)
	}
	projectID, err := s.projectOfTask(ctx, q, rev.TaskID)
	if err != nil {
		return err
	}
	for _, repoID := range rev.RequiredRepos {
		if _, err := q.ExecContext(ctx,
			`INSERT INTO acceptance_item_repos (item_id, item_revision, task_id, project_id, repo_id)
			 VALUES (?, ?, ?, ?, ?)`, rev.ItemID, rev.Revision, rev.TaskID, projectID, repoID); err != nil {
			if isConstraintError(err, "foreign key") {
				return fmt.Errorf("%w: repository %s does not belong to this project", ErrConflict, repoID)
			}
			return fmt.Errorf("sqlite: insert acceptance item repository: %w", err)
		}
	}
	for _, materialID := range rev.RequiredMaterials {
		if _, err := q.ExecContext(ctx,
			`INSERT INTO acceptance_item_materials (item_id, item_revision, task_id, project_id, material_id)
			 VALUES (?, ?, ?, ?, ?)`, rev.ItemID, rev.Revision, rev.TaskID, projectID, materialID); err != nil {
			if isConstraintError(err, "foreign key") {
				return fmt.Errorf("%w: material %s does not belong to this project", ErrConflict, materialID)
			}
			return fmt.Errorf("sqlite: insert acceptance item material: %w", err)
		}
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE acceptance_items SET current_revision = ? WHERE id = ? AND current_revision <= ?`,
		rev.Revision, rev.ItemID, rev.Revision); err != nil {
		return fmt.Errorf("sqlite: advance acceptance item revision: %w", err)
	}
	return nil
}

func (s *Store) projectOfTask(ctx context.Context, q Querier, taskID string) (string, error) {
	var projectID string
	if err := q.QueryRowContext(ctx, `SELECT project_id FROM tasks WHERE id = ?`, taskID).Scan(&projectID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("sqlite: read task project: %w", err)
	}
	return projectID, nil
}

// AcceptanceItems returns the current revisions of a task's acceptance items
// with their required inputs. A retired item is returned with Required=false so
// the report can show the change instead of hiding it.
func (s *Store) AcceptanceItems(ctx context.Context, q Querier, taskID string) ([]AcceptanceItemRevision, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT r.id, r.item_id, r.task_id, r.revision, r.text, r.required, r.verification_method,
		        r.input_kind, r.change_reason, r.created_by, r.created_at
		   FROM acceptance_items i
		   JOIN acceptance_item_revisions r
		     ON r.item_id = i.id AND r.revision = i.current_revision
		  WHERE i.task_id = ? AND i.retired_at IS NULL
		  ORDER BY i.stable_key ASC, i.id ASC`, taskID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list acceptance items: %w", err)
	}
	defer rows.Close()
	var out []AcceptanceItemRevision
	for rows.Next() {
		var (
			rev      AcceptanceItemRevision
			required int
		)
		if err := rows.Scan(&rev.ID, &rev.ItemID, &rev.TaskID, &rev.Revision, &rev.Text, &required,
			&rev.VerificationMethod, &rev.InputKind, &rev.ChangeReason, &rev.CreatedBy, &rev.CreatedAt); err != nil {
			return nil, err
		}
		rev.Required = required == 1
		out = append(out, rev)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		repos, err := s.acceptanceItemRepos(ctx, q, out[i].ItemID, out[i].Revision)
		if err != nil {
			return nil, err
		}
		materials, err := s.acceptanceItemMaterials(ctx, q, out[i].ItemID, out[i].Revision)
		if err != nil {
			return nil, err
		}
		out[i].RequiredRepos = repos
		out[i].RequiredMaterials = materials
	}
	return out, nil
}

func (s *Store) acceptanceItemRepos(ctx context.Context, q Querier, itemID string, revision int64) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT repo_id FROM acceptance_item_repos WHERE item_id = ? AND item_revision = ? ORDER BY repo_id`,
		itemID, revision)
	if err != nil {
		return nil, fmt.Errorf("sqlite: read acceptance item repositories: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *Store) acceptanceItemMaterials(ctx context.Context, q Querier, itemID string, revision int64) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT material_id FROM acceptance_item_materials WHERE item_id = ? AND item_revision = ? ORDER BY material_id`,
		itemID, revision)
	if err != nil {
		return nil, fmt.Errorf("sqlite: read acceptance item materials: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// InsertAssignment stores a new assignment at revision 1.
func (s *Store) InsertAssignment(ctx context.Context, q Querier, a Assignment) error {
	required := 0
	if a.Required {
		required = 1
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO assignments (id, task_id, project_id, bot_id, binding_id, required, goal,
		                          expected_delivery, revision, current_delivery_id, review_state,
		                          created_at, updated_at, retired_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.TaskID, a.ProjectID, a.BotID, a.BindingID, required, a.Goal,
		a.ExpectedDelivery, a.Revision, a.CurrentDeliveryID, a.ReviewState,
		a.CreatedAt, a.UpdatedAt, a.RetiredAt)
	if err != nil {
		if isConstraintError(err, "foreign key") {
			return fmt.Errorf("%w: task, bot or binding does not belong to this project", ErrConflict)
		}
		return fmt.Errorf("sqlite: insert assignment: %w", err)
	}
	return nil
}

// Assignment loads one assignment.
func (s *Store) Assignment(ctx context.Context, q Querier, id string) (*Assignment, error) {
	row := q.QueryRowContext(ctx, assignmentSelect+` WHERE id = ?`, id)
	a, err := scanAssignment(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read assignment: %w", err)
	}
	return a, nil
}

// ListAssignments returns the assignments of a task.
func (s *Store) ListAssignments(ctx context.Context, q Querier, taskID string) ([]Assignment, error) {
	rows, err := q.QueryContext(ctx,
		assignmentSelect+` WHERE task_id = ? AND retired_at IS NULL ORDER BY created_at ASC, id ASC`, taskID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list assignments: %w", err)
	}
	defer rows.Close()
	var out []Assignment
	for rows.Next() {
		a, err := scanAssignment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

const assignmentSelect = `SELECT id, task_id, project_id, bot_id, binding_id, required, goal,
	expected_delivery, revision, current_delivery_id, review_state, created_at, updated_at, retired_at
	FROM assignments`

func scanAssignment(row scanner) (*Assignment, error) {
	var (
		a         Assignment
		binding   sql.NullString
		current   sql.NullString
		required  int
		retiredAt sql.NullInt64
	)
	if err := row.Scan(&a.ID, &a.TaskID, &a.ProjectID, &a.BotID, &binding, &required, &a.Goal,
		&a.ExpectedDelivery, &a.Revision, &current, &a.ReviewState, &a.CreatedAt, &a.UpdatedAt, &retiredAt); err != nil {
		return nil, err
	}
	a.Required = required == 1
	if binding.Valid {
		v := binding.String
		a.BindingID = &v
	}
	if current.Valid {
		v := current.String
		a.CurrentDeliveryID = &v
	}
	if retiredAt.Valid {
		v := retiredAt.Int64
		a.RetiredAt = &v
	}
	return &a, nil
}

// UpdateAssignment changes the goal, expected delivery or binding of an
// assignment and advances its revision.
func (s *Store) UpdateAssignment(ctx context.Context, q Querier, a Assignment, expectRevision, now int64) error {
	required := 0
	if a.Required {
		required = 1
	}
	res, err := q.ExecContext(ctx,
		`UPDATE assignments
		    SET bot_id = ?, binding_id = ?, required = ?, goal = ?, expected_delivery = ?,
		        revision = revision + 1, updated_at = ?
		  WHERE id = ? AND revision = ? AND retired_at IS NULL`,
		a.BotID, a.BindingID, required, a.Goal, a.ExpectedDelivery, now, a.ID, expectRevision)
	if err != nil {
		if isConstraintError(err, "foreign key") {
			return fmt.Errorf("%w: bot or binding does not belong to this project", ErrConflict)
		}
		return fmt.Errorf("sqlite: update assignment: %w", err)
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

// InsertAssignmentRevision appends one immutable assignment snapshot.
func (s *Store) InsertAssignmentRevision(ctx context.Context, q Querier, r AssignmentRevision) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO assignment_revisions (id, assignment_id, revision, snapshot_json, reason, created_by, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.AssignmentID, r.Revision, r.SnapshotJSON, r.Reason, r.CreatedBy, r.CreatedAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: assignment revision %d already exists", ErrConflict, r.Revision)
		}
		return fmt.Errorf("sqlite: insert assignment revision: %w", err)
	}
	return nil
}

// InsertPrerequisite records one start requirement of an assignment revision.
// The triggers refuse a self reference, an upstream assignment of another task
// and a malformed object id.
func (s *Store) InsertPrerequisite(ctx context.Context, q Querier, p Prerequisite) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO assignment_prerequisites
		   (id, assignment_id, assignment_revision, kind, upstream_assignment_id, delivery_id,
		    required_oid, target_node_id, note, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.AssignmentID, p.AssignmentRevision, p.Kind, p.UpstreamAssignmentID,
		p.DeliveryID, p.RequiredOID, p.TargetNodeID, p.Note, p.CreatedAt)
	if err != nil {
		switch {
		case isConstraintError(err, "an assignment cannot depend on itself"):
			return fmt.Errorf("%w: an assignment cannot depend on itself", ErrConflict)
		case isConstraintError(err, "same task"):
			return fmt.Errorf("%w: upstream prerequisite must be an assignment of the same task", ErrConflict)
		case isConstraintError(err, "assignment_prerequisites"):
			return fmt.Errorf("%w: this prerequisite already exists", ErrConflict)
		default:
			return fmt.Errorf("sqlite: insert prerequisite: %w", err)
		}
	}
	return nil
}

// Prerequisites returns the start requirements of one assignment revision.
func (s *Store) Prerequisites(ctx context.Context, q Querier, assignmentID string, revision int64) ([]Prerequisite, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, assignment_id, assignment_revision, kind, upstream_assignment_id, delivery_id,
		        required_oid, target_node_id, note, created_at
		   FROM assignment_prerequisites
		  WHERE assignment_id = ? AND assignment_revision = ?
		  ORDER BY kind ASC, id ASC`, assignmentID, revision)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list prerequisites: %w", err)
	}
	defer rows.Close()
	var out []Prerequisite
	for rows.Next() {
		var (
			p                             Prerequisite
			upstream, delivery, oid, node sql.NullString
		)
		if err := rows.Scan(&p.ID, &p.AssignmentID, &p.AssignmentRevision, &p.Kind, &upstream,
			&delivery, &oid, &node, &p.Note, &p.CreatedAt); err != nil {
			return nil, err
		}
		if upstream.Valid {
			v := upstream.String
			p.UpstreamAssignmentID = &v
		}
		if delivery.Valid {
			v := delivery.String
			p.DeliveryID = &v
		}
		if oid.Valid {
			v := oid.String
			p.RequiredOID = &v
		}
		if node.Valid {
			v := node.String
			p.TargetNodeID = &v
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// AssignmentPrerequisiteEdges returns the upstream edges of every live
// assignment of a task. It feeds the cycle check that runs before a new
// prerequisite is stored and again when a preflight examines the graph.
func (s *Store) AssignmentPrerequisiteEdges(ctx context.Context, q Querier, taskID string) (map[string][]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT p.assignment_id, p.upstream_assignment_id
		   FROM assignment_prerequisites p
		   JOIN assignments a ON a.id = p.assignment_id
		  WHERE a.task_id = ? AND a.retired_at IS NULL
		    AND p.assignment_revision = a.revision
		    AND p.upstream_assignment_id IS NOT NULL`, taskID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: read prerequisite edges: %w", err)
	}
	defer rows.Close()
	edges := map[string][]string{}
	for rows.Next() {
		var from, to string
		if err := rows.Scan(&from, &to); err != nil {
			return nil, err
		}
		edges[from] = append(edges[from], to)
	}
	return edges, rows.Err()
}

// TouchTaskRevision advances only the task revision, without touching the goal
// or the acceptance scope. It is how a dependent change (a new candidate, a
// piece of evidence, a conflict review) makes an open page stale (§3.4).
func (s *Store) TouchTaskRevision(ctx context.Context, q Querier, id string, expectRevision, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE tasks SET revision = revision + 1, updated_at = ? WHERE id = ? AND revision = ?`,
		now, id, expectRevision)
	if err != nil {
		return fmt.Errorf("sqlite: touch task revision: %w", err)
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

// SetAssignmentReviewState records the human conclusion about an assignment's
// current delivery and advances the assignment revision, so the acceptance view
// names the exact revision a review was made against (§3.2 "复核绑定版本").
func (s *Store) SetAssignmentReviewState(ctx context.Context, q Querier, assignmentID, reviewState string, deliveryID *string, expectRevision, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE assignments
		    SET review_state = ?, current_delivery_id = ?, revision = revision + 1, updated_at = ?
		  WHERE id = ? AND revision = ? AND retired_at IS NULL`,
		reviewState, deliveryID, now, assignmentID, expectRevision)
	if err != nil {
		if isConstraintError(err, "foreign key") {
			return fmt.Errorf("%w: current delivery does not belong to this assignment", ErrConflict)
		}
		return fmt.Errorf("sqlite: set assignment review state: %w", err)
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
