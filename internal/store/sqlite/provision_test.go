package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

// provisionFixture is everything a provision job and a dispatched run both
// need to exist: a project with a repository, a node with a verified endpoint
// and a confirmed binding, a bot with one version, a task with an assignment,
// and the input snapshot of the assignment.
type provisionFixture struct {
	preflightFixture
	SnapshotID string
	Workspace  string
}

// seedProvisionFixture writes the fixture rows through the public store API,
// so every row obeys the triggers the production path obeys.
func seedProvisionFixture(t *testing.T, st *Store, now int64) provisionFixture {
	t.Helper()
	ctx := context.Background()

	f := provisionFixture{preflightFixture: seedPreflightFixture(t, st, now), SnapshotID: "pv-snapshot"}
	if err := st.Read().QueryRowContext(ctx,
		`SELECT workspace_id FROM nodes WHERE id = ?`, f.NodeID).Scan(&f.Workspace); err != nil {
		t.Fatalf("read fixture workspace: %v", err)
	}

	snap, rows := snapshotOf(f.preflightFixture, f.SnapshotID, now)
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertInputSnapshot(ctx, tx, snap, rows)
	}); err != nil {
		t.Fatalf("insert fixture snapshot: %v", err)
	}
	return f
}

// runOf builds one active run of the fixture's assignment on its own node.
func runOf(f provisionFixture, id, dispatchRequestID string, attempt int64, now int64) Run {
	binding, node, repo := f.BindingID, f.NodeID, f.RepoID
	return Run{
		ID: id, ProjectID: f.ProjectID, TaskID: f.TaskID, AssignmentID: f.AssignmentID,
		AttemptNo: attempt, DispatchRequestID: dispatchRequestID, InitiatorActorID: f.ActorID,
		BotID: f.BotID, BotVersionID: f.BotVersionID, BindingID: &binding, NodeID: &node,
		RepoID: &repo, BaselineAlgorithm: "sha1", BaselineOID: strings.Repeat("b", 40),
		SnapshotID: f.SnapshotID, Active: true, Phase: RunPhaseReserved, Revision: 1,
		CreatedAt: now, UpdatedAt: now,
	}
}

// insertRunOf stores one active run of the fixture.
func insertRunOf(t *testing.T, st *Store, r Run) {
	t.Helper()
	if err := st.WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertRun(ctx, tx, r)
	}); err != nil {
		t.Fatalf("insert run %s: %v", r.ID, err)
	}
}

// releaseRunWithProof gives a run up the way the dispatch rules demand: a
// reconciliation record concluding that it ended, then the release itself.
func releaseRunWithProof(t *testing.T, st *Store, f provisionFixture, runID, proofID string, now int64) {
	t.Helper()
	conclusion := ReconcileConclusionEnded
	if err := st.WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertReconciliation(ctx, tx, ReconciliationRecord{
			ID: proofID, RunID: runID, Action: "proven_ended", Conclusion: &conclusion,
			EvidenceSource: "operator_note", ObservedAt: now, RecordedBy: &f.ActorID, RecordedAt: now,
		}); err != nil {
			return err
		}
		return st.ReleaseRun(ctx, tx, runID, proofID, now)
	}); err != nil {
		t.Fatalf("release run %s: %v", runID, err)
	}
}

// nodeProvisionJob is a blank node assembly of the node, queued and unfinished.
func nodeProvisionJob(id, nodeID, digest string, now int64) ProvisionJob {
	return ProvisionJob{
		ID: id, Kind: ProvKindNodeProvision, NodeID: nodeID, State: ProvQueued,
		PackagesJSON: `["git","ripgrep"]`, RequestDigest: digest,
		CreatedAt: now, UpdatedAt: now,
	}
}

// distributionJob is a distribution of the fixture's repository to a new path
// on the fixture's node, queued and unfinished.
func distributionJob(id string, f provisionFixture, now int64) ProvisionJob {
	project, repo := f.ProjectID, f.RepoID
	return ProvisionJob{
		ID: id, Kind: ProvKindRepoDistribution, NodeID: f.NodeID,
		ProjectID: &project, RepoID: &repo, State: ProvQueued,
		Path: "/srv/luwu/backend-next", Remote: "git@example.com:team/backend.git",
		Ref: "refs/heads/main", PackagesJSON: `[]`, RequestDigest: "digest-" + id,
		CreatedAt: now, UpdatedAt: now,
	}
}

// insertJobOf stores one provision job of the fixture.
func insertJobOf(t *testing.T, st *Store, j ProvisionJob) {
	t.Helper()
	if err := st.WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionJob(ctx, tx, j)
	}); err != nil {
		t.Fatalf("insert provision job %s: %v", j.ID, err)
	}
}

// mustRefuse runs one write in its own transaction and requires it to be
// rejected by a constraint with a message naming the reason. A refusal must
// leave nothing behind, so the same statement is rolled back on the way out.
func mustRefuse(t *testing.T, st *Store, want string, fn func(ctx context.Context, tx *sql.Tx) error) {
	t.Helper()
	err := st.WriteTx(context.Background(), fn)
	if err == nil {
		t.Fatalf("write succeeded, want a refusal mentioning %q", want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("refusal = %v, want it to mention %q", err, want)
	}
	if k := Classify(err); k != KindConstraint {
		t.Errorf("refusal %v classified as %v, want a constraint rejection", err, k)
	}
}

// mustConflict is mustRefuse for the store API, which reports a rejection as
// ErrConflict.
func mustConflict(t *testing.T, st *Store, want string, fn func(ctx context.Context, tx *sql.Tx) error) {
	t.Helper()
	err := st.WriteTx(context.Background(), fn)
	if err == nil {
		t.Fatalf("write succeeded, want ErrConflict mentioning %q", want)
	}
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("error = %v, want ErrConflict", err)
	}
	if want != "" && !strings.Contains(err.Error(), want) {
		t.Errorf("conflict = %v, want it to mention %q", err, want)
	}
}

func mustWrite(t *testing.T, st *Store, fn func(ctx context.Context, tx *sql.Tx) error) {
	t.Helper()
	if err := st.WriteTx(context.Background(), fn); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// jobState reads the state of one job and the note recorded with it.
func jobState(t *testing.T, st *Store, id string) (state, note string) {
	t.Helper()
	if err := st.Read().QueryRowContext(context.Background(),
		`SELECT state, error FROM provision_jobs WHERE id = ?`, id).Scan(&state, &note); err != nil {
		t.Fatalf("read job %s state: %v", id, err)
	}
	return state, note
}

// TestProvisionMigrationIsAppliedAndRepeatable pins that the real migration
// set of this build is applied, that 0010 created every object the store, the
// nodes API and the runners depend on, and that applying it twice changes
// nothing.
func TestProvisionMigrationIsAppliedAndRepeatable(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)

	version, err := st.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("schema version: %v", err)
	}
	if version < 10 {
		t.Fatalf("schema version = %d, want at least 10 (0010_managed_nodes)", version)
	}

	var name string
	if err := st.Read().QueryRowContext(ctx,
		`SELECT name FROM schema_migrations WHERE version = 10`).Scan(&name); err != nil {
		t.Fatalf("read migration 10 record: %v", err)
	}
	if name != "managed_nodes" {
		t.Errorf("migration 10 name = %q, want managed_nodes", name)
	}

	objects := map[string]string{
		"managed_node_profiles":                    "table",
		"provision_jobs":                           "table",
		"provision_job_steps":                      "table",
		"managed_node_profile_by_ref":              "index",
		"one_unfinished_provision_job_per_node":    "index",
		"provision_jobs_by_node":                   "index",
		"provision_jobs_by_project":                "index",
		"provision_jobs_by_retry":                  "index",
		"managed_node_profiles_pinned":             "trigger",
		"managed_node_profiles_no_delete":          "trigger",
		"provision_jobs_node_has_no_active_run":    "trigger",
		"runs_node_assembly_unreleased":            "trigger",
		"runs_node_assembly_unreleased_repoint":    "trigger",
		"provision_jobs_request_frozen":            "trigger",
		"provision_jobs_oid_pinned_once":           "trigger",
		"provision_jobs_terminal_is_final":         "trigger",
		"provision_jobs_no_rewind":                 "trigger",
		"provision_jobs_unknown_is_never_replayed": "trigger",
		"provision_jobs_distribution_same_project": "trigger",
		"provision_jobs_no_delete":                 "trigger",
		"provision_job_steps_frozen":               "trigger",
		"provision_job_steps_final":                "trigger",
		"provision_job_steps_no_rewind":            "trigger",
		"provision_job_steps_no_delete":            "trigger",
	}
	rows, err := st.Read().QueryContext(ctx, `SELECT name, type FROM sqlite_master WHERE name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatalf("read sqlite_master: %v", err)
	}
	defer rows.Close()
	found := map[string]string{}
	for rows.Next() {
		var n, ty string
		if err := rows.Scan(&n, &ty); err != nil {
			t.Fatal(err)
		}
		found[n] = ty
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for want, kind := range objects {
		got, ok := found[want]
		if !ok {
			t.Errorf("%s %q was not created by the migration", kind, want)
			continue
		}
		if got != kind {
			t.Errorf("%q is a %s, want a %s", want, got, kind)
		}
	}

	// Migrating again must be a no-op: the checksum of 0010 in the record has
	// to match the embedded file, and nothing may be re-applied.
	applied, err := st.Migrate(ctx)
	if err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if applied != 0 {
		t.Errorf("second migrate applied %d migrations, want 0", applied)
	}

	problems, err := IntegrityCheck(ctx, st.read)
	if err != nil {
		t.Fatalf("integrity check: %v", err)
	}
	if len(problems) != 1 || problems[0] != "ok" {
		t.Errorf("integrity_check = %v, want [ok]", problems)
	}
	violations, err := ForeignKeyViolations(ctx, st.read)
	if err != nil {
		t.Fatalf("foreign key check: %v", err)
	}
	if len(violations) != 0 {
		t.Errorf("foreign_key_check reported %v", violations)
	}
}

// TestManagedProfilePinsOneHostConnection pins the registration itself: one
// pinned host connection per node, one node per connection address, a
// fingerprint that can never be blank, and a row that never moves and is never
// deleted.
func TestManagedProfilePinsOneHostConnection(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := st.NowMS()
	f := seedProvisionFixture(t, st, now)

	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertNode(ctx, tx, Node{
			ID: "pv-node-b", WorkspaceID: f.Workspace, OwnerActorID: f.ActorID,
			DisplayName: "构建机 B", IdentityState: "confirmed", OS: "linux",
			AllowedRoot: "/srv/luwu", Revision: 1, CreatedAt: now, UpdatedAt: now,
		})
	}); err != nil {
		t.Fatalf("seed second node: %v", err)
	}

	profile := ProvisionProfile{
		NodeID: f.NodeID, ConnectionRef: "ssh://builder@10.0.0.2:2222",
		Host: "10.0.0.2", Port: 2222, User: "builder", CredentialRef: "cred:builder",
		HostKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample", AllowedRoot: "/srv/luwu",
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionProfile(ctx, tx, profile)
	}); err != nil {
		t.Fatalf("insert managed profile: %v", err)
	}

	stored, err := st.ProvisionProfile(ctx, st.read, f.NodeID)
	if err != nil {
		t.Fatalf("read managed profile: %v", err)
	}
	if stored.ConnectionRef != profile.ConnectionRef || stored.Host != profile.Host ||
		stored.Port != profile.Port || stored.User != profile.User ||
		stored.HostKey != profile.HostKey || stored.AllowedRoot != profile.AllowedRoot ||
		stored.CredentialRef != profile.CredentialRef {
		t.Errorf("stored profile = %+v, want %+v", stored, profile)
	}

	// One managed connection per node: a second registration of the same node
	// is a conflict, not an edit.
	second := profile
	second.ConnectionRef = "ssh://builder@10.0.0.3:2222"
	second.Host = "10.0.0.3"
	mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionProfile(ctx, tx, second)
	})

	// One node per verified address: the same connection_ref may not be pinned
	// to a second node either.
	other := profile
	other.NodeID = "pv-node-b"
	mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionProfile(ctx, tx, other)
	})

	// The fingerprint is required: there is no trust-on-first-use row.
	fingerprintless := profile
	fingerprintless.NodeID = "pv-node-b"
	fingerprintless.ConnectionRef = "ssh://builder@10.0.0.4:2222"
	fingerprintless.HostKey = "  "
	mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionProfile(ctx, tx, fingerprintless)
	})

	// The port has to be a real port.
	badPort := profile
	badPort.NodeID = "pv-node-b"
	badPort.ConnectionRef = "ssh://builder@10.0.0.5:2222"
	badPort.Port = 70000
	mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionProfile(ctx, tx, badPort)
	})

	// The node has to exist: a managed connection is registered for a known
	// node, never for a host nobody recorded.
	orphan := profile
	orphan.NodeID = "does-not-exist"
	orphan.ConnectionRef = "ssh://builder@10.0.0.6:2222"
	mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionProfile(ctx, tx, orphan)
	})

	// The pinned connection never changes in place. A different machine behind
	// the same node or the same connection address is a conflict for a person.
	for _, c := range []struct {
		name string
		sql  string
	}{
		{"host", `UPDATE managed_node_profiles SET host = '10.9.9.9' WHERE node_id = '` + f.NodeID + `'`},
		{"port", `UPDATE managed_node_profiles SET port = 2200 WHERE node_id = '` + f.NodeID + `'`},
		{"user", `UPDATE managed_node_profiles SET ssh_user = 'root' WHERE node_id = '` + f.NodeID + `'`},
		{"host key", `UPDATE managed_node_profiles SET host_key = 'ssh-ed25519 AAAAsomeoneelse' WHERE node_id = '` + f.NodeID + `'`},
		{"connection ref", `UPDATE managed_node_profiles SET connection_ref = 'ssh://builder@10.0.0.9:2222' WHERE node_id = '` + f.NodeID + `'`},
		{"root", `UPDATE managed_node_profiles SET allowed_root = '/' WHERE node_id = '` + f.NodeID + `'`},
		{"node", `UPDATE managed_node_profiles SET node_id = 'pv-node-b' WHERE node_id = '` + f.NodeID + `'`},
		{"created at", `UPDATE managed_node_profiles SET created_at = created_at - 1 WHERE node_id = '` + f.NodeID + `'`},
		{"delete", `DELETE FROM managed_node_profiles WHERE node_id = '` + f.NodeID + `'`},
	} {
		err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, c.sql)
			return err
		})
		if err == nil {
			t.Errorf("%s: %s succeeded; the managed connection is not pinned", c.name, c.sql)
			continue
		}
		if Classify(err) != KindConstraint {
			t.Errorf("%s: %v classified as %v, want a constraint rejection", c.name, err, Classify(err))
		}
	}

	// Which credential the connection names is the one thing a person may
	// change, and it stays a reference.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.SetProvisionCredentialRef(ctx, tx, f.NodeID, "cred:builder-2", now+1)
	}); err != nil {
		t.Fatalf("change credential ref: %v", err)
	}
	updated, err := st.ProvisionProfile(ctx, st.read, f.NodeID)
	if err != nil {
		t.Fatalf("read profile after credential change: %v", err)
	}
	if updated.CredentialRef != "cred:builder-2" {
		t.Errorf("credential_ref = %q, want cred:builder-2", updated.CredentialRef)
	}
	if updated.Host != profile.Host || updated.HostKey != profile.HostKey {
		t.Errorf("changing the credential ref moved the pin: %+v", updated)
	}
}

// TestActiveRunRefusesProvisionJob is the first half of the node lock: a node
// with an active run refuses a new assembly or distribution, and the refusal
// lifts only when the run has really been released.
func TestActiveRunRefusesProvisionJob(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := st.NowMS()
	f := seedProvisionFixture(t, st, now)

	insertRunOf(t, st, runOf(f, "pv-run", "pv-dispatch-1", 1, now))

	// An assembly on the node of the active run is refused, and so is a
	// distribution: both write to the machine an agent is reading.
	mustConflict(t, st, "active run", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionJob(ctx, tx, nodeProvisionJob("pv-job-1", f.NodeID, "digest-1", now))
	})
	mustConflict(t, st, "active run", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionJob(ctx, tx, distributionJob("pv-job-2", f, now))
	})

	// A node without an active run is unaffected.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertNode(ctx, tx, Node{
			ID: "pv-node-idle", WorkspaceID: f.Workspace, OwnerActorID: f.ActorID,
			DisplayName: "空闲机", IdentityState: "confirmed", OS: "linux",
			AllowedRoot: "/srv/luwu", Revision: 1, CreatedAt: now, UpdatedAt: now,
		})
	}); err != nil {
		t.Fatalf("seed idle node: %v", err)
	}
	insertJobOf(t, st, nodeProvisionJob("pv-job-idle", "pv-node-idle", "digest-idle", now))

	// Nothing of the two refused submissions was recorded.
	jobs, err := st.ListProvisionJobs(ctx, st.read, 50)
	if err != nil {
		t.Fatalf("list provision jobs: %v", err)
	}
	for _, j := range jobs {
		if j.ID == "pv-job-1" || j.ID == "pv-job-2" {
			t.Errorf("job %s exists although its submission was refused", j.ID)
		}
	}

	// Once the run carries a release proof it no longer holds the node.
	releaseRunWithProof(t, st, f, "pv-run", "pv-recon-1", now+1)
	insertJobOf(t, st, nodeProvisionJob("pv-job-3", f.NodeID, "digest-3", now+2))
}

// TestUnfinishedAssemblyBlocksActiveRun is the second half of the lock: while a
// node's assembly is queued, running or of unknown outcome, no new active run
// may be dispatched to that node — and a run that is only pointed at the node
// later is refused the same way.
func TestUnfinishedAssemblyBlocksActiveRun(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := st.NowMS()
	f := seedProvisionFixture(t, st, now)

	insertJobOf(t, st, nodeProvisionJob("pv-job-1", f.NodeID, "digest-1", now))

	// queued: the dispatch is refused.
	mustConflict(t, st, "unfinished provision job", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertRun(ctx, tx, runOf(f, "pv-run", "pv-dispatch-1", 1, now))
	})

	// running: still refused.
	if ok, err := startJob(st, ctx, "pv-job-1", now+1); err != nil || !ok {
		t.Fatalf("start job = %v, %v; want true, nil", ok, err)
	}
	mustConflict(t, st, "unfinished provision job", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertRun(ctx, tx, runOf(f, "pv-run", "pv-dispatch-1", 1, now+1))
	})

	// A run reserved for another node may not be repointed at the blocked one
	// either.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertNode(ctx, tx, Node{
			ID: "pv-node-idle", WorkspaceID: f.Workspace, OwnerActorID: f.ActorID,
			DisplayName: "空闲机", IdentityState: "confirmed", OS: "linux",
			AllowedRoot: "/srv/luwu", Revision: 1, CreatedAt: now, UpdatedAt: now,
		})
	}); err != nil {
		t.Fatalf("seed idle node: %v", err)
	}
	idle := "pv-node-idle"
	run := runOf(f, "pv-run-idle", "pv-dispatch-idle", 1, now)
	run.NodeID = &idle
	insertRunOf(t, st, run)
	mustRefuse(t, st, "unfinished provision job", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE runs SET node_id = ? WHERE id = ?`, f.NodeID, "pv-run-idle")
		return err
	})

	// The job finishes and the node is free again for a dispatch.
	if ok, err := finishJob(st, ctx, "pv-job-1", ProvRunning, ProvSucceeded, "", now+2); err != nil || !ok {
		t.Fatalf("finish job = %v, %v; want true, nil", ok, err)
	}
	// The run of the idle node is given up first: one assignment carries one
	// active run, and that is a different rule than the node lock under test.
	releaseRunWithProof(t, st, f, "pv-run-idle", "pv-recon-idle", now+3)
	insertRunOf(t, st, runOf(f, "pv-run", "pv-dispatch-1", 2, now+4))
}

// TestRestartLeavesUnknownJobBlockingTheNode pins the restart rule: a job a
// process died on becomes `unknown`, unknown counts as unfinished, and nothing
// pushes that job back into execution. The node stays blocked until a person
// resolves the job in the control records.
func TestRestartLeavesUnknownJobBlockingTheNode(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := st.NowMS()
	f := seedProvisionFixture(t, st, now)

	insertJobOf(t, st, nodeProvisionJob("pv-job-1", f.NodeID, "digest-1", now))
	if ok, err := startJob(st, ctx, "pv-job-1", now+1); err != nil || !ok {
		t.Fatalf("start job = %v, %v; want true, nil", ok, err)
	}

	// The control service restarts and reconciles what it left unfinished.
	var changed []string
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		changed, err = st.MarkInterruptedProvisionJobsUnknown(ctx, tx, "服务重启时作业未结束", now+2)
		return err
	}); err != nil {
		t.Fatalf("mark interrupted jobs unknown: %v", err)
	}
	if len(changed) != 1 || changed[0] != "pv-job-1" {
		t.Fatalf("changed = %v, want [pv-job-1]", changed)
	}
	state, note := jobState(t, st, "pv-job-1")
	if state != ProvUnknown {
		t.Fatalf("state = %q, want %q", state, ProvUnknown)
	}
	if note == "" {
		t.Error("the unknown job was recorded without telling a person why")
	}

	// The unknown job still holds the node: a new submission, a retry next to
	// it and a dispatch to the node are all refused.
	mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionJob(ctx, tx, nodeProvisionJob("pv-job-2", f.NodeID, "digest-2", now+3))
	})
	retry := nodeProvisionJob("pv-job-retry", f.NodeID, "digest-1", now+3)
	retry.RetryOf = &[]string{"pv-job-1"}[0]
	mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionJob(ctx, tx, retry)
	})
	mustConflict(t, st, "unfinished provision job", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertRun(ctx, tx, runOf(f, "pv-run", "pv-dispatch-1", 1, now+3))
	})

	// Nothing replays the unknown job against the node.
	mustRefuse(t, st, "resolved in the control records only", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE provision_jobs SET state = 'running' WHERE id = 'pv-job-1'`)
		return err
	})
	mustRefuse(t, st, "resolved in the control records only", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE provision_jobs SET state = 'queued' WHERE id = 'pv-job-1'`)
		return err
	})

	// A person resolves it after looking at the node; the node is released then.
	if ok, err := finishJob(st, ctx, "pv-job-1", ProvUnknown, ProvCancelled, "人工核对后取消", now+4); err != nil || !ok {
		t.Fatalf("resolve unknown job = %v, %v; want true, nil", ok, err)
	}
	if state, _ := jobState(t, st, "pv-job-1"); state != ProvCancelled {
		t.Fatalf("state = %q, want %q", state, ProvCancelled)
	}

	// The retry is a new row and the node takes it once the old job is
	// resolved; the lock then belongs to the retry, not to the resolved job.
	insertJobOf(t, st, retry)
	mustConflict(t, st, "unfinished provision job", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertRun(ctx, tx, runOf(f, "pv-run", "pv-dispatch-1", 1, now+5))
	})
	if ok, err := finishJob(st, ctx, "pv-job-retry", ProvQueued, ProvCancelled, "改为人工处理", now+6); err != nil || !ok {
		t.Fatalf("cancel retry = %v, %v; want true, nil", ok, err)
	}
	insertRunOf(t, st, runOf(f, "pv-run", "pv-dispatch-1", 1, now+7))
}

// TestProvisionJobOIDIsPinnedOnce pins the commit of a distribution: the object
// id is written once, from empty to a complete id, and from then on nothing
// changes it — not a second pin, not a direct update, not an empty value.
func TestProvisionJobOIDIsPinnedOnce(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := st.NowMS()
	f := seedProvisionFixture(t, st, now)

	insertJobOf(t, st, distributionJob("pv-job-1", f, now))
	oid := strings.Repeat("a", 40)
	other := strings.Repeat("c", 40)

	// An empty object id may not be pinned to something that is not a complete
	// object id.
	mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
		return st.PinProvisionOID(ctx, tx, "pv-job-1", strings.Repeat("a", 39), now+1)
	})
	mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
		return st.PinProvisionOID(ctx, tx, "pv-job-1", strings.ToUpper(strings.Repeat("a", 64)), now+1)
	})

	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.PinProvisionOID(ctx, tx, "pv-job-1", oid, now+1)
	}); err != nil {
		t.Fatalf("pin oid: %v", err)
	}
	job, err := st.ProvisionJob(ctx, st.read, "pv-job-1")
	if err != nil {
		t.Fatalf("read job: %v", err)
	}
	if job.OID != oid {
		t.Fatalf("oid = %q, want %q", job.OID, oid)
	}

	// A second pin is refused: the commit of a job is decided once.
	mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
		return st.PinProvisionOID(ctx, tx, "pv-job-1", other, now+2)
	})
	for _, c := range []struct {
		name string
		sql  string
	}{
		{"another commit", `UPDATE provision_jobs SET oid = '` + other + `' WHERE id = 'pv-job-1'`},
		{"an emptied oid", `UPDATE provision_jobs SET oid = '' WHERE id = 'pv-job-1'`},
	} {
		mustRefuse(t, st, "pinned commit never changes", func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, c.sql)
			return err
		})
	}

	// A job submitted with the commit already named keeps it.
	if ok, err := finishJob(st, ctx, "pv-job-1", ProvQueued, ProvCancelled, "改由人工处理", now+2); err != nil || !ok {
		t.Fatalf("cancel job = %v, %v; want true, nil", ok, err)
	}
	named := distributionJob("pv-job-2", f, now+3)
	named.OID = oid
	insertJobOf(t, st, named)
	mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
		return st.PinProvisionOID(ctx, tx, "pv-job-2", other, now+4)
	})
	mustRefuse(t, st, "pinned commit never changes", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE provision_jobs SET oid = ? WHERE id = 'pv-job-2'`, other)
		return err
	})
	if ok, err := finishJob(st, ctx, "pv-job-2", ProvQueued, ProvCancelled, "改由人工处理", now+5); err != nil || !ok {
		t.Fatalf("cancel named job = %v, %v; want true, nil", ok, err)
	}

	// The table itself refuses an object id that is not a complete one, so a
	// pin can never store something a fetch could misread.
	for _, bad := range []string{
		strings.Repeat("a", 39), strings.Repeat("a", 41), strings.Repeat("A", 40), strings.Repeat("g", 40),
	} {
		broken := distributionJob("pv-job-bad", f, now+6)
		broken.OID = bad
		mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
			return st.InsertProvisionJob(ctx, tx, broken)
		})
	}
}

// TestProvisionJobRequestIsFrozenAndFinishedIsFinal pins the job record: what
// was sent never changes, a finished job never moves again, and a request that
// cannot be a real one is refused at insert.
func TestProvisionJobRequestIsFrozenAndFinishedIsFinal(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := st.NowMS()
	f := seedProvisionFixture(t, st, now)

	insertJobOf(t, st, distributionJob("pv-job-1", f, now))
	if ok, err := startJob(st, ctx, "pv-job-1", now+1); err != nil || !ok {
		t.Fatalf("start job = %v, %v; want true, nil", ok, err)
	}

	// The request half of the row is frozen.
	for _, c := range []struct {
		name string
		sql  string
	}{
		{"kind", `UPDATE provision_jobs SET kind = 'node_provision' WHERE id = 'pv-job-1'`},
		{"node", `UPDATE provision_jobs SET node_id = 'pv-node-idle' WHERE id = 'pv-job-1'`},
		{"project", `UPDATE provision_jobs SET project_id = NULL WHERE id = 'pv-job-1'`},
		{"repo", `UPDATE provision_jobs SET repo_id = NULL WHERE id = 'pv-job-1'`},
		{"path", `UPDATE provision_jobs SET path = '/srv/luwu/elsewhere' WHERE id = 'pv-job-1'`},
		{"remote", `UPDATE provision_jobs SET remote = 'git@example.com:team/other.git' WHERE id = 'pv-job-1'`},
		{"ref", `UPDATE provision_jobs SET ref = 'refs/heads/other' WHERE id = 'pv-job-1'`},
		{"credential", `UPDATE provision_jobs SET credential_ref = 'cred:other' WHERE id = 'pv-job-1'`},
		{"packages", `UPDATE provision_jobs SET packages_json = '["x"]' WHERE id = 'pv-job-1'`},
		{"digest", `UPDATE provision_jobs SET request_digest = 'digest-other' WHERE id = 'pv-job-1'`},
		{"created at", `UPDATE provision_jobs SET created_at = created_at - 1 WHERE id = 'pv-job-1'`},
	} {
		mustRefuse(t, st, "request is frozen", func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, c.sql)
			return err
		})
	}

	// A running job is never pushed back to queued to be executed twice.
	mustRefuse(t, st, "cannot go back to queued", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE provision_jobs SET state = 'queued' WHERE id = 'pv-job-1'`)
		return err
	})

	// A final state needs the moment it was reached.
	mustRefuse(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE provision_jobs SET state = 'succeeded' WHERE id = 'pv-job-1'`)
		return err
	})
	if ok, err := finishJob(st, ctx, "pv-job-1", ProvRunning, ProvFailed, "目标目录越界", now+2); err != nil || !ok {
		t.Fatalf("finish job = %v, %v; want true, nil", ok, err)
	}

	// A finished job is history: its state, its failure note and its end time
	// stay as recorded, and nothing deletes it.
	mustRefuse(t, st, "a finished provision job never changes again", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`UPDATE provision_jobs SET state = 'cancelled', finished_at = ? WHERE id = 'pv-job-1'`, now+3)
		return err
	})
	mustRefuse(t, st, "a finished provision job never changes again", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE provision_jobs SET error = 'x' WHERE id = 'pv-job-1'`)
		return err
	})
	mustRefuse(t, st, "provision jobs are never deleted", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM provision_jobs WHERE id = 'pv-job-1'`)
		return err
	})
	if state, note := jobState(t, st, "pv-job-1"); state != ProvFailed || note != "目标目录越界" {
		t.Errorf("finished job = (%q, %q), want (%q, %q)", state, note, ProvFailed, "目标目录越界")
	}

	// The history of a node keeps every finished job; only an unfinished one is
	// exclusive. A retry is a new row, never a rewind of the failed one.
	insertJobOf(t, st, distributionJob("pv-job-2", f, now+4))
	if ok, err := finishJob(st, ctx, "pv-job-2", ProvQueued, ProvCancelled, "人工取消", now+5); err != nil || !ok {
		t.Fatalf("cancel job = %v, %v; want true, nil", ok, err)
	}
	insertJobOf(t, st, distributionJob("pv-job-3", f, now+6))

	// Requests that cannot be real are refused at insert.
	for _, c := range []struct {
		name string
		job  ProvisionJob
	}{
		{"an assembly with a project", func() ProvisionJob {
			j := nodeProvisionJob("pv-bad-1", f.NodeID, "digest-bad", now+7)
			j.ProjectID = &f.ProjectID
			return j
		}()},
		{"an assembly that installs nothing", func() ProvisionJob {
			j := nodeProvisionJob("pv-bad-2", f.NodeID, "digest-bad", now+7)
			j.PackagesJSON = `[]`
			return j
		}()},
		{"a distribution without a path", func() ProvisionJob {
			j := distributionJob("pv-bad-3", f, now+7)
			j.Path = "  "
			return j
		}()},
		{"a distribution without a commit name", func() ProvisionJob {
			j := distributionJob("pv-bad-4", f, now+7)
			j.Ref = ""
			return j
		}()},
		{"a distribution without a request digest", func() ProvisionJob {
			j := distributionJob("pv-bad-5", f, now+7)
			j.RequestDigest = ""
			return j
		}()},
		{"an unfinished job of a final state", func() ProvisionJob {
			j := distributionJob("pv-bad-6", f, now+7)
			j.State = ProvSucceeded
			return j
		}()},
		{"a step-free job state", func() ProvisionJob {
			j := distributionJob("pv-bad-7", f, now+7)
			j.State = "assembling"
			return j
		}()},
		{"a job that names an observation of the wrong shape", func() ProvisionJob {
			j := distributionJob("pv-bad-8", f, now+7)
			short := "abc123"
			j.Head = &short
			return j
		}()},
	} {
		mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
			return st.InsertProvisionJob(ctx, tx, c.job)
		})
		_ = c.name
	}

	// Everything refused above stayed out of the record.
	rows, err := st.Read().QueryContext(ctx, `SELECT id FROM provision_jobs WHERE id LIKE 'pv-bad-%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		t.Errorf("refused job %s was recorded", id)
	}
}

// TestProvisionDistributionStaysInsideItsWorkspace pins that a distribution
// names a repository of the node's own project workspace: a job can never be
// sent to a machine of another workspace.
func TestProvisionDistributionStaysInsideItsWorkspace(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := st.NowMS()
	f := seedProvisionFixture(t, st, now)

	// A second workspace with its own node. The personal install has exactly
	// one workspace, so the rows are written directly.
	const otherNode = "pv-node-other-workspace"
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO actors (id, display_name, created_at) VALUES ('pv-actor-b', '另一个人', ?)`, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO workspaces (id, owner_actor_id, kind, display_name, created_at)
			 VALUES ('pv-workspace-b', 'pv-actor-b', 'personal', '另一个工作区', ?)`, now); err != nil {
			return err
		}
		return st.InsertNode(ctx, tx, Node{
			ID: otherNode, WorkspaceID: "pv-workspace-b", OwnerActorID: "pv-actor-b",
			DisplayName: "别人的机器", IdentityState: "confirmed", OS: "linux",
			AllowedRoot: "/srv/luwu", Revision: 1, CreatedAt: now, UpdatedAt: now,
		})
	}); err != nil {
		t.Fatalf("seed other workspace: %v", err)
	}

	// The repository exists, but on a node outside its workspace.
	crossed := distributionJob("pv-job-crossed", f, now)
	crossed.NodeID = otherNode
	mustConflict(t, st, "must belong to the project workspace", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionJob(ctx, tx, crossed)
	})

	// An assembly names no repository, so it is not this rule that decides it:
	// a node of another workspace is simply a different machine.
	insertJobOf(t, st, nodeProvisionJob("pv-job-own", otherNode, "digest-own", now))

	// The repository of another project is refused the same way.
	var foreign Project
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		foreign = Project{
			ID: "pv-project-b", WorkspaceID: f.Workspace, OwnerActorID: f.ActorID,
			Name: "另一个项目", Revision: 1, CreatedAt: now, UpdatedAt: now,
		}
		return st.InsertProject(ctx, tx, foreign)
	}); err != nil {
		t.Fatalf("seed other project: %v", err)
	}
	misnamed := distributionJob("pv-job-misnamed", f, now)
	misnamed.ProjectID = &foreign.ID
	mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionJob(ctx, tx, misnamed)
	})
}

// TestProvisionStepsMoveForwardOnce pins the step record: the plan of a job is
// appended in order, a step keeps its job, its ordinal and its name, a finished
// step is left alone and no step is ever deleted.
func TestProvisionStepStatesMoveForwardOnce(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := st.NowMS()
	f := seedProvisionFixture(t, st, now)

	insertJobOf(t, st, nodeProvisionJob("pv-job-1", f.NodeID, "digest-1", now))
	steps := []ProvisionStep{
		{JobID: "pv-job-1", Ordinal: 1, Name: "verify_host_key", State: StepPending, CreatedAt: now, UpdatedAt: now},
		{JobID: "pv-job-1", Ordinal: 2, Name: "bootstrap", State: StepPending, CreatedAt: now, UpdatedAt: now},
		{JobID: "pv-job-1", Ordinal: 3, Name: "probe", State: StepPending, CreatedAt: now, UpdatedAt: now},
	}
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionSteps(ctx, tx, steps)
	}); err != nil {
		t.Fatalf("insert steps: %v", err)
	}

	// The plan is read back in execution order.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.UpdateProvisionStep(ctx, tx, "pv-job-1", 1, StepRunning, "", now+1)
	}); err != nil {
		t.Fatalf("mark step running: %v", err)
	}
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.UpdateProvisionStep(ctx, tx, "pv-job-1", 1, StepSucceeded, "节点主机指纹已核对", now+2)
	}); err != nil {
		t.Fatalf("mark step succeeded: %v", err)
	}
	read, err := st.ProvisionJobSteps(ctx, st.read, "pv-job-1")
	if err != nil {
		t.Fatalf("read steps: %v", err)
	}
	if len(read) != 3 {
		t.Fatalf("steps = %d, want 3", len(read))
	}
	for i, want := range []string{"verify_host_key", "bootstrap", "probe"} {
		if read[i].Ordinal != i+1 || read[i].Name != want {
			t.Errorf("step %d = (%d, %q), want (%d, %q)", i, read[i].Ordinal, read[i].Name, i+1, want)
		}
	}
	if read[0].State != StepSucceeded || read[0].Detail != "节点主机指纹已核对" {
		t.Errorf("first step = (%q, %q), want (%q, %q)",
			read[0].State, read[0].Detail, StepSucceeded, "节点主机指纹已核对")
	}
	if read[1].State != StepPending || read[2].State != StepPending {
		t.Errorf("later steps moved with the first one: %+v", read)
	}

	// A finished step never changes again and a step never goes back to pending.
	mustRefuse(t, st, "a finished provision step never changes again", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE provision_job_steps SET state = 'failed' WHERE job_id = 'pv-job-1' AND ordinal = 1`)
		return err
	})
	mustRefuse(t, st, "a finished provision step never changes again", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE provision_job_steps SET detail = 'x' WHERE job_id = 'pv-job-1' AND ordinal = 1`)
		return err
	})
	mustRefuse(t, st, "cannot go back to pending", func(ctx context.Context, tx *sql.Tx) error {
		// Step two is entered first, so the rewind it must never make is a real
		// move from running back to pending.
		if _, err := tx.ExecContext(ctx,
			`UPDATE provision_job_steps SET state = 'running' WHERE job_id = 'pv-job-1' AND ordinal = 2`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`UPDATE provision_job_steps SET state = 'pending' WHERE job_id = 'pv-job-1' AND ordinal = 2`)
		return err
	})
	for _, c := range []struct {
		name string
		sql  string
		want string
	}{
		{"ordinal", `UPDATE provision_job_steps SET ordinal = 9 WHERE job_id = 'pv-job-1' AND ordinal = 2`,
			"keeps its job, order and name"},
		{"name", `UPDATE provision_job_steps SET name = 'other' WHERE job_id = 'pv-job-1' AND ordinal = 2`,
			"keeps its job, order and name"},
		{"job", `UPDATE provision_job_steps SET job_id = 'pv-job-other' WHERE job_id = 'pv-job-1' AND ordinal = 2`,
			"keeps its job, order and name"},
		{"delete", `DELETE FROM provision_job_steps WHERE job_id = 'pv-job-1' AND ordinal = 2`,
			"provision job steps are never deleted"},
	} {
		mustRefuse(t, st, c.want, func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, c.sql)
			return err
		})
		_ = c.name
	}

	// The plan of a job is one row per ordinal and one row per name, and a step
	// belongs to a job that exists.
	mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionSteps(ctx, tx, []ProvisionStep{
			{JobID: "pv-job-1", Ordinal: 1, Name: "verify_host_key_again", State: StepPending, CreatedAt: now, UpdatedAt: now},
		})
	})
	mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionSteps(ctx, tx, []ProvisionStep{
			{JobID: "pv-job-1", Ordinal: 4, Name: "probe", State: StepPending, CreatedAt: now, UpdatedAt: now},
		})
	})
	mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionSteps(ctx, tx, []ProvisionStep{
			{JobID: "pv-job-1", Ordinal: 0, Name: "zeroth", State: StepPending, CreatedAt: now, UpdatedAt: now},
		})
	})
	mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionSteps(ctx, tx, []ProvisionStep{
			{JobID: "pv-job-missing", Ordinal: 1, Name: "probe", State: StepPending, CreatedAt: now, UpdatedAt: now},
		})
	})

	// Another job keeps its own plan: the same ordinals and names are free.
	if ok, err := finishJob(st, ctx, "pv-job-1", ProvQueued, ProvCancelled, "换成新的一次装配", now+2); err != nil || !ok {
		t.Fatalf("cancel job = %v, %v; want true, nil", ok, err)
	}
	insertJobOf(t, st, nodeProvisionJob("pv-job-2", f.NodeID, "digest-2", now+3))
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionSteps(ctx, tx, []ProvisionStep{
			{JobID: "pv-job-2", Ordinal: 1, Name: "verify_host_key", State: StepPending, CreatedAt: now + 3, UpdatedAt: now + 3},
		})
	}); err != nil {
		t.Fatalf("insert steps of a second job: %v", err)
	}
}

// TestProvisionStoreReadsBackWhatTheSchemaStores exercises every statement of
// repo_provision.go against the real schema: the columns it writes are the
// columns the migration declares, and what it reads is what it wrote.
func TestProvisionStoreReadsBackWhatTheSchemaStores(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := st.NowMS()
	f := seedProvisionFixture(t, st, now)

	dirty := true
	head := strings.Repeat("c", 40)
	binding := f.BindingID

	// The assembly of the node runs to its end first: one node carries one
	// unfinished job, so the distribution can only be recorded afterwards.
	install := nodeProvisionJob("pv-job-install", f.NodeID, "digest-install", now)
	insertJobOf(t, st, install)
	if ok, err := startJob(st, ctx, "pv-job-install", now+1); err != nil || !ok {
		t.Fatalf("start assembly = %v, %v; want true, nil", ok, err)
	}
	if ok, err := startJob(st, ctx, "pv-job-install-again", now+1); err != nil || ok {
		t.Fatalf("start of a job that does not exist = %v, %v; want false, nil", ok, err)
	}
	if ok, err := finishJob(st, ctx, "pv-job-install", ProvRunning, ProvSucceeded, "", now+2); err != nil || !ok {
		t.Fatalf("finish assembly = %v, %v; want true, nil", ok, err)
	}

	dist := distributionJob("pv-job-dist", f, now+3)
	dist.OID = strings.Repeat("a", 40)
	insertJobOf(t, st, dist)
	if ok, err := startJob(st, ctx, "pv-job-dist", now+4); err != nil || !ok {
		t.Fatalf("start distribution = %v, %v; want true, nil", ok, err)
	}
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionSteps(ctx, tx, []ProvisionStep{
			{JobID: "pv-job-dist", Ordinal: 1, Name: "resolve_source", State: StepPending, CreatedAt: now + 3, UpdatedAt: now + 3},
			{JobID: "pv-job-dist", Ordinal: 2, Name: "distribute", State: StepPending, CreatedAt: now + 3, UpdatedAt: now + 3},
		})
	}); err != nil {
		t.Fatalf("insert distribution steps: %v", err)
	}
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.RecordProvisionObservation(ctx, tx, "pv-job-dist", &head, &dirty, &binding, now+5)
	}); err != nil {
		t.Fatalf("record observation: %v", err)
	}
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.UpdateProvisionStep(ctx, tx, "pv-job-dist", 1, StepSucceeded, "已解析到固定提交", now+6)
	}); err != nil {
		t.Fatalf("update step: %v", err)
	}

	job, err := st.ProvisionJob(ctx, st.read, "pv-job-dist")
	if err != nil {
		t.Fatalf("read distribution job: %v", err)
	}
	if job.Kind != ProvKindRepoDistribution || job.State != ProvRunning || job.NodeID != f.NodeID {
		t.Errorf("distribution job = %+v", job)
	}
	if job.StartedAt == nil || *job.StartedAt != now+4 {
		t.Errorf("distribution started_at = %v, want %d", job.StartedAt, now+4)
	}
	if job.ProjectID == nil || *job.ProjectID != f.ProjectID || job.RepoID == nil || *job.RepoID != f.RepoID {
		t.Errorf("distribution job project/repo = %+v, want %s/%s", job, f.ProjectID, f.RepoID)
	}
	if job.Path != "/srv/luwu/backend-next" || job.Remote == "" || job.Ref != "refs/heads/main" {
		t.Errorf("distribution request = (%q, %q, %q)", job.Path, job.Remote, job.Ref)
	}
	if job.OID != strings.Repeat("a", 40) {
		t.Errorf("distribution oid = %q, want the pinned commit", job.OID)
	}
	if job.Head == nil || *job.Head != head {
		t.Errorf("observed head = %v, want %q", job.Head, head)
	}
	if job.Dirty == nil || *job.Dirty != dirty {
		t.Errorf("observed dirty = %v, want %v", job.Dirty, dirty)
	}
	if job.BindingID == nil || *job.BindingID != binding {
		t.Errorf("observed binding = %v, want %q", job.BindingID, binding)
	}

	assembly, err := st.ProvisionJob(ctx, st.read, "pv-job-install")
	if err != nil {
		t.Fatalf("read assembly job: %v", err)
	}
	if assembly.State != ProvSucceeded || assembly.StartedAt == nil || *assembly.StartedAt != now+1 {
		t.Errorf("assembly job after its end = %+v", assembly)
	}
	if assembly.FinishedAt == nil || *assembly.FinishedAt != now+2 {
		t.Errorf("assembly finished_at = %v, want %d", assembly.FinishedAt, now+2)
	}
	if assembly.ProjectID != nil || assembly.RepoID != nil {
		t.Errorf("assembly job carries a project or repository: %+v", assembly)
	}
	if assembly.Head != nil || assembly.Dirty != nil {
		t.Errorf("assembly job reports an unobserved observation: %+v", assembly)
	}
	if assembly.PackagesJSON != `["git","ripgrep"]` {
		t.Errorf("assembly packages = %q", assembly.PackagesJSON)
	}

	latest, err := st.LatestProvisionJobForNode(ctx, st.read, f.NodeID)
	if err != nil {
		t.Fatalf("latest job of the node: %v", err)
	}
	if latest.ID == "" {
		t.Error("latest job of the node is empty")
	}
	jobs, err := st.ListProvisionJobs(ctx, st.read, 10)
	if err != nil {
		t.Fatalf("list provision jobs: %v", err)
	}
	if len(jobs) != 2 {
		t.Fatalf("jobs = %d, want 2", len(jobs))
	}
	if jobs[0].CreatedAt < jobs[1].CreatedAt {
		t.Errorf("jobs are not newest first: %d then %d", jobs[0].CreatedAt, jobs[1].CreatedAt)
	}

	steps, err := st.ProvisionJobSteps(ctx, st.read, "pv-job-dist")
	if err != nil {
		t.Fatalf("read distribution steps: %v", err)
	}
	if len(steps) != 2 || steps[0].State != StepSucceeded || steps[0].Detail != "已解析到固定提交" {
		t.Errorf("distribution steps = %+v", steps)
	}
	if steps[1].State != StepPending {
		t.Errorf("second step = %+v, want pending", steps[1])
	}

	// A run counting reads the same table the lock trigger reads.
	active, err := st.ActiveRunCountForNode(ctx, st.read, f.NodeID)
	if err != nil {
		t.Fatalf("count active runs: %v", err)
	}
	if active != 0 {
		t.Errorf("active runs = %d, want 0", active)
	}
	// The distribution ends before the node takes a dispatch again.
	if ok, err := finishJob(st, ctx, "pv-job-dist", ProvRunning, ProvSucceeded, "", now+7); err != nil || !ok {
		t.Fatalf("finish distribution = %v, %v; want true, nil", ok, err)
	}
	insertRunOf(t, st, runOf(f, "pv-run", "pv-dispatch-1", 1, now+8))
	active, err = st.ActiveRunCountForNode(ctx, st.read, f.NodeID)
	if err != nil {
		t.Fatalf("count active runs after dispatch: %v", err)
	}
	if active != 1 {
		t.Errorf("active runs = %d, want 1", active)
	}
}

// startJob moves a queued job to running in its own transaction, which is how
// the runner takes a job it owns.
func startJob(st *Store, ctx context.Context, id string, now int64) (bool, error) {
	var ok bool
	err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		ok, err = st.StartProvisionJob(ctx, tx, id, now)
		return err
	})
	return ok, err
}

// finishJob moves an unfinished job to its final state in its own transaction.
func finishJob(st *Store, ctx context.Context, id, from, to, note string, now int64) (bool, error) {
	var ok bool
	err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		ok, err = st.FinishProvisionJob(ctx, tx, id, from, to, note, now)
		return err
	})
	return ok, err
}
