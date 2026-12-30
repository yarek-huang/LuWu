package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Provision job kinds.
const (
	// ProvKindNodeProvision installs the packages a blank node needs and then
	// re-observes it.
	ProvKindNodeProvision = "node_provision"
	// ProvKindRepoDistribution brings one logical repository of a project to
	// one path on one node at a fixed commit.
	ProvKindRepoDistribution = "repo_distribution"
)

// Provision job states. `unknown` is the state of a job whose outcome was lost
// with the process that ran it: it is neither a success nor a failure, it
// keeps the node blocked, and it is only ever resolved from the control
// service's own records — never by replaying the remote write.
const (
	ProvQueued    = "queued"
	ProvRunning   = "running"
	ProvSucceeded = "succeeded"
	ProvFailed    = "failed"
	ProvCancelled = "cancelled"
	ProvUnknown   = "unknown"
)

// Provision step states.
const (
	StepPending   = "pending"
	StepRunning   = "running"
	StepSucceeded = "succeeded"
	StepFailed    = "failed"
	StepSkipped   = "skipped"
	StepCancelled = "cancelled"
)

// ProvisionProfile is the explicitly registered managed connection of one node.
//
// It exists only because a person registered a host, a port, an account and a
// host key they verified themselves. CredentialRef is a reference to a
// credential recorded outside this database — never a secret — and HostKey is
// the public host key, pinned so no job can be redirected to another machine.
//
// ArchivedAt marks the registration of an archived node: the row is never
// deleted (the record of what was trusted stays readable) and while it is
// archived it holds neither its connection reference nor its host and port, so
// another node can be registered there.
type ProvisionProfile struct {
	NodeID        string
	ConnectionRef string
	Host          string
	Port          int
	User          string
	CredentialRef string
	HostKey       string
	AllowedRoot   string
	CreatedAt     int64
	UpdatedAt     int64
	ArchivedAt    *int64
}

// ProvisionJob is one assembly or distribution job. Everything in the request
// half is frozen at insert: it says what was sent, to which node, at which
// commit, and by whom.
type ProvisionJob struct {
	ID            string
	Kind          string
	NodeID        string
	ProjectID     *string
	RepoID        *string
	State         string
	Error         string
	Head          *string
	Dirty         *bool
	BindingID     *string
	Path          string
	Remote        string
	Ref           string
	OID           string
	CredentialRef string
	PackagesJSON  string
	RequestDigest string
	RetryOf       *string
	CreatedBy     *string
	CreatedAt     int64
	StartedAt     *int64
	FinishedAt    *int64
	UpdatedAt     int64
}

// ProvisionStep is one step of a job, in execution order.
type ProvisionStep struct {
	JobID     string
	Ordinal   int
	Name      string
	State     string
	Detail    string
	CreatedAt int64
	UpdatedAt int64
}

// InsertProvisionProfile records the managed connection of a node. A second
// registration for the same node is a conflict: the connection is pinned, so
// replacing it is not an insert.
func (s *Store) InsertProvisionProfile(ctx context.Context, q Querier, p ProvisionProfile) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO managed_node_profiles
		   (node_id, connection_ref, host, port, ssh_user, credential_ref, host_key,
		    allowed_root, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.NodeID, p.ConnectionRef, p.Host, p.Port, p.User, p.CredentialRef, p.HostKey,
		p.AllowedRoot, p.CreatedAt, p.UpdatedAt)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert provision profile: %w", err)
	}
	return nil
}

// ProvisionProfile reads the managed connection of one node. It answers about
// the node's own registration, archived or not: a node keeps its record.
func (s *Store) ProvisionProfile(ctx context.Context, q Querier, nodeID string) (*ProvisionProfile, error) {
	row := q.QueryRowContext(ctx, provisionProfileSelect+` WHERE node_id = ?`, nodeID)
	p, err := scanProvisionProfile(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read provision profile: %w", err)
	}
	return p, nil
}

// ListProvisionProfiles returns every registered managed connection, archived
// ones included under their ArchivedAt mark: the managed view has always listed
// a registration until the node list says otherwise.
func (s *Store) ListProvisionProfiles(ctx context.Context, q Querier) ([]ProvisionProfile, error) {
	rows, err := q.QueryContext(ctx, provisionProfileSelect+` ORDER BY created_at ASC, node_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list provision profiles: %w", err)
	}
	defer rows.Close()
	var out []ProvisionProfile
	for rows.Next() {
		p, err := scanProvisionProfile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// SetProvisionCredentialRef changes which external credential a managed
// connection names. Nothing else on the row may change: the pinned host, port,
// account and host key are enforced by a trigger.
func (s *Store) SetProvisionCredentialRef(ctx context.Context, q Querier, nodeID, credentialRef string, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE managed_node_profiles SET credential_ref = ?, updated_at = ? WHERE node_id = ?`,
		credentialRef, now, nodeID)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: update provision profile: %w", err)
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

const provisionProfileSelect = `SELECT node_id, connection_ref, host, port, ssh_user, credential_ref,
	host_key, allowed_root, created_at, updated_at, archived_at FROM managed_node_profiles`

func scanProvisionProfile(row scanner) (*ProvisionProfile, error) {
	var (
		p        ProvisionProfile
		archived sql.NullInt64
	)
	if err := row.Scan(&p.NodeID, &p.ConnectionRef, &p.Host, &p.Port, &p.User,
		&p.CredentialRef, &p.HostKey, &p.AllowedRoot, &p.CreatedAt, &p.UpdatedAt, &archived); err != nil {
		return nil, err
	}
	if archived.Valid {
		v := archived.Int64
		p.ArchivedAt = &v
	}
	return &p, nil
}

// InsertProvisionJob stores one job at state queued. The partial unique index
// on the node refuses a second unfinished job, so a concurrent submission for
// the same node surfaces as ErrConflict instead of two writers on one machine.
func (s *Store) InsertProvisionJob(ctx context.Context, q Querier, j ProvisionJob) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO provision_jobs
		   (id, kind, node_id, project_id, repo_id, state, error, head, dirty, binding_id,
		    path, remote, ref, oid, credential_ref, packages_json, request_digest,
		    retry_of, created_by, created_at, started_at, finished_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.ID, j.Kind, j.NodeID, j.ProjectID, j.RepoID, j.State, j.Error, j.Head, boolOrNil(j.Dirty),
		j.BindingID, j.Path, j.Remote, j.Ref, j.OID, j.CredentialRef, j.PackagesJSON,
		j.RequestDigest, j.RetryOf, j.CreatedBy, j.CreatedAt, j.StartedAt, j.FinishedAt, j.UpdatedAt)
	if err != nil {
		if isConstraintError(err, "provision_jobs.node_id") {
			return fmt.Errorf("%w: this node already has an unfinished provision job", ErrConflict)
		}
		if isConstraintError(err) {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: insert provision job: %w", err)
	}
	return nil
}

// InsertProvisionSteps writes the whole plan of one job. The steps are written
// with the job, so the plan a person sees is the plan that runs.
func (s *Store) InsertProvisionSteps(ctx context.Context, q Querier, steps []ProvisionStep) error {
	for _, step := range steps {
		if _, err := q.ExecContext(ctx,
			`INSERT INTO provision_job_steps (job_id, ordinal, name, state, detail, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			step.JobID, step.Ordinal, step.Name, step.State, step.Detail, step.CreatedAt, step.UpdatedAt); err != nil {
			if isConstraintError(err) {
				return fmt.Errorf("%w: %v", ErrConflict, err)
			}
			return fmt.Errorf("sqlite: insert provision step: %w", err)
		}
	}
	return nil
}

// ProvisionJob loads one job.
func (s *Store) ProvisionJob(ctx context.Context, q Querier, id string) (*ProvisionJob, error) {
	row := q.QueryRowContext(ctx, provisionJobSelect+` WHERE id = ?`, id)
	j, err := scanProvisionJob(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read provision job: %w", err)
	}
	return j, nil
}

// ListProvisionJobs returns the newest jobs first.
func (s *Store) ListProvisionJobs(ctx context.Context, q Querier, limit int) ([]ProvisionJob, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := q.QueryContext(ctx,
		provisionJobSelect+` ORDER BY created_at DESC, rowid DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list provision jobs: %w", err)
	}
	defer rows.Close()
	var out []ProvisionJob
	for rows.Next() {
		j, err := scanProvisionJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *j)
	}
	return out, rows.Err()
}

// ProvisionJobSteps returns the steps of one job in execution order.
func (s *Store) ProvisionJobSteps(ctx context.Context, q Querier, jobID string) ([]ProvisionStep, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT job_id, ordinal, name, state, detail, created_at, updated_at
		   FROM provision_job_steps WHERE job_id = ? ORDER BY ordinal ASC`, jobID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list provision steps: %w", err)
	}
	defer rows.Close()
	var out []ProvisionStep
	for rows.Next() {
		var st ProvisionStep
		if err := rows.Scan(&st.JobID, &st.Ordinal, &st.Name, &st.State, &st.Detail,
			&st.CreatedAt, &st.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// LatestProvisionJobForNode returns the newest job of one node, which is what
// the API uses to answer "where is this node's assembly?".
func (s *Store) LatestProvisionJobForNode(ctx context.Context, q Querier, nodeID string) (*ProvisionJob, error) {
	row := q.QueryRowContext(ctx,
		provisionJobSelect+` WHERE node_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1`, nodeID)
	j, err := scanProvisionJob(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("sqlite: read latest provision job: %w", err)
	}
	return j, nil
}

// StartProvisionJob moves a queued job to running. It reports false when the
// job was not queued any more (another worker took it, or it was cancelled), so
// a job is never executed twice.
func (s *Store) StartProvisionJob(ctx context.Context, q Querier, id string, now int64) (bool, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE provision_jobs SET state = 'running', started_at = COALESCE(started_at, ?), updated_at = ?
		  WHERE id = ? AND state = 'queued'`, now, now, id)
	if err != nil {
		return false, fmt.Errorf("sqlite: start provision job: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// FinishProvisionJob moves an unfinished job to its final state. `from` is the
// state the caller observed: a job that moved in the meantime (a cancel that
// landed first) is left as it is, so a late failure never erases a cancel.
func (s *Store) FinishProvisionJob(ctx context.Context, q Querier, id, from, to, errorText string, now int64) (bool, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE provision_jobs SET state = ?, error = ?, finished_at = ?, updated_at = ?
		  WHERE id = ? AND state = ?`, to, errorText, now, now, id, from)
	if err != nil {
		if isConstraintError(err) {
			return false, fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return false, fmt.Errorf("sqlite: finish provision job: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// MarkProvisionJobUnknown records that a job sent something to a node and never
// learned how it ended: the connection dropped, the call timed out, the job was
// cancelled while the write was in flight, or the process died.
//
// It is deliberately not FinishProvisionJob: a job whose remote write has an
// unknown outcome is neither a success nor a failure, and it must keep the node
// blocked through the partial unique index. Only a person resolves it — after
// checking what the node actually holds — by cancelling or retrying it.
func (s *Store) MarkProvisionJobUnknown(ctx context.Context, q Querier, id, from, errorText string, now int64) (bool, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE provision_jobs SET state = 'unknown', error = ?, updated_at = ?
		  WHERE id = ? AND state = ?`, errorText, now, id, from)
	if err != nil {
		if isConstraintError(err) {
			return false, fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return false, fmt.Errorf("sqlite: mark provision job unknown: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// PinProvisionOID writes the commit a distribution was resolved to. It only
// ever fills an empty column: a job that already names a commit keeps it, and
// the trigger refuses a second value.
func (s *Store) PinProvisionOID(ctx context.Context, q Querier, id, oid string, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE provision_jobs SET oid = ?, updated_at = ? WHERE id = ? AND oid = ''`, oid, now, id)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: pin provision oid: %w", err)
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

// RecordProvisionObservation stores what a job observed on the node: the HEAD
// it reports, whether its working tree is dirty, and the pending binding the
// distribution produced.
func (s *Store) RecordProvisionObservation(ctx context.Context, q Querier, id string, head *string, dirty *bool, bindingID *string, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE provision_jobs SET head = ?, dirty = ?, binding_id = ?, updated_at = ? WHERE id = ?`,
		head, boolOrNil(dirty), bindingID, now, id)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: record provision observation: %w", err)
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

// UpdateProvisionStep writes the state and the sanitized detail of one step.
func (s *Store) UpdateProvisionStep(ctx context.Context, q Querier, jobID string, ordinal int, state, detail string, now int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE provision_job_steps SET state = ?, detail = ?, updated_at = ?
		  WHERE job_id = ? AND ordinal = ?`, state, detail, now, jobID, ordinal)
	if err != nil {
		if isConstraintError(err) {
			return fmt.Errorf("%w: %v", ErrConflict, err)
		}
		return fmt.Errorf("sqlite: update provision step: %w", err)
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

// MarkInterruptedProvisionJobsUnknown records that a job was still unfinished
// when the control service stopped (or died). The outcome of the remote write
// is unknown, so the job becomes `unknown`: it keeps its node blocked and is
// never replayed against the node, because the service cannot know whether the
// last remote write landed. Only a person, reading what the node reports,
// resolves it (a retry re-observes the node first).
//
// It returns the ids it changed so the caller can audit them.
func (s *Store) MarkInterruptedProvisionJobsUnknown(ctx context.Context, q Querier, note string, now int64) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id FROM provision_jobs WHERE state IN ('queued', 'running') ORDER BY created_at ASC`)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list interrupted provision jobs: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(ids) == 0 {
		return nil, nil
	}
	changed := make([]string, 0, len(ids))
	for _, id := range ids {
		res, err := q.ExecContext(ctx,
			`UPDATE provision_jobs SET state = 'unknown', error = ?, updated_at = ?
			  WHERE id = ? AND state IN ('queued', 'running')`, note, now, id)
		if err != nil {
			if isConstraintError(err) {
				return nil, fmt.Errorf("%w: %v", ErrConflict, err)
			}
			return nil, fmt.Errorf("sqlite: mark provision job unknown: %w", err)
		}
		if n, err := res.RowsAffected(); err == nil && n > 0 {
			changed = append(changed, id)
		}
	}
	return changed, nil
}

// TrustedRemotesForRepo returns the remotes a person confirmed for one logical
// repository inside one project.
//
// A distribution only ever fetches from one of these: the remote in a job
// request is what somebody typed, and a repository that was never confirmed to
// live at that address is refused rather than fetched because it was asked for.
// The lookup keeps both the project and the repository in the predicate, so an
// alias confirmed for another project (or another repository of the same
// project) cannot authorise this fetch.
func (s *Store) TrustedRemotesForRepo(ctx context.Context, q Querier, projectID, repoID string) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT trusted_remote FROM repository_aliases
		  WHERE project_id = ? AND repo_id = ? ORDER BY confirmed_at ASC, id ASC`, projectID, repoID)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list trusted remotes: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var remote string
		if err := rows.Scan(&remote); err != nil {
			return nil, err
		}
		out = append(out, remote)
	}
	return out, rows.Err()
}

// ActiveRunCountForNode counts the active runs of one node. An active run is an
// execution that has not been confirmed finished: installing or re-installing
// the toolchain under it would change the scene a running agent is reading, so
// a node with an active run is refused.
func (s *Store) ActiveRunCountForNode(ctx context.Context, q Querier, nodeID string) (int64, error) {
	var n int64
	if err := q.QueryRowContext(ctx,
		`SELECT count(*) FROM runs WHERE node_id = ? AND active = 1`, nodeID).Scan(&n); err != nil {
		return 0, fmt.Errorf("sqlite: count active runs: %w", err)
	}
	return n, nil
}

const provisionJobSelect = `SELECT id, kind, node_id, project_id, repo_id, state, error, head,
	dirty, binding_id, path, remote, ref, oid, credential_ref, packages_json,
	request_digest, retry_of, created_by, created_at, started_at, finished_at, updated_at
	FROM provision_jobs`

func scanProvisionJob(row scanner) (*ProvisionJob, error) {
	var (
		j          ProvisionJob
		projectID  sql.NullString
		repoID     sql.NullString
		head       sql.NullString
		dirty      sql.NullInt64
		bindingID  sql.NullString
		retryOf    sql.NullString
		createdBy  sql.NullString
		startedAt  sql.NullInt64
		finishedAt sql.NullInt64
	)
	if err := row.Scan(&j.ID, &j.Kind, &j.NodeID, &projectID, &repoID, &j.State, &j.Error,
		&head, &dirty, &bindingID, &j.Path, &j.Remote, &j.Ref, &j.OID, &j.CredentialRef,
		&j.PackagesJSON, &j.RequestDigest, &retryOf, &createdBy, &j.CreatedAt, &startedAt,
		&finishedAt, &j.UpdatedAt); err != nil {
		return nil, err
	}
	j.ProjectID = nullString(projectID)
	j.RepoID = nullString(repoID)
	j.Head = nullString(head)
	j.BindingID = nullString(bindingID)
	j.RetryOf = nullString(retryOf)
	j.CreatedBy = nullString(createdBy)
	if dirty.Valid {
		v := dirty.Int64 != 0
		j.Dirty = &v
	}
	if startedAt.Valid {
		v := startedAt.Int64
		j.StartedAt = &v
	}
	if finishedAt.Valid {
		v := finishedAt.Int64
		j.FinishedAt = &v
	}
	return &j, nil
}

// boolOrNil renders an optional boolean as the INTEGER the STRICT table takes,
// keeping "not observed" (nil) distinct from false.
func boolOrNil(v *bool) any {
	if v == nil {
		return nil
	}
	if *v {
		return 1
	}
	return 0
}
