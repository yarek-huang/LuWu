package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/yarek-huang/LuWu/internal/audit"
)

func openTestStore(t *testing.T, tune func(*Config)) *Store {
	t.Helper()
	cfg := Config{Path: filepath.Join(t.TempDir(), "luwu.db")}
	if tune != nil {
		tune(&cfg)
	}
	st, err := Open(cfg)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func migrate(t *testing.T, st *Store) {
	t.Helper()
	n, err := st.Migrate(context.Background())
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if n == 0 {
		t.Fatalf("migrate applied 0 migrations on an empty database")
	}
}

func TestOpenAppliesPragmasOnEveryConnection(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)

	for _, pool := range []struct {
		name string
		q    Querier
	}{{"writer", st.write}, {"reader", st.read}} {
		var fk int
		if err := pool.q.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil {
			t.Fatalf("%s: read foreign_keys: %v", pool.name, err)
		}
		if fk != 1 {
			t.Errorf("%s: foreign_keys = %d, want 1", pool.name, fk)
		}
		var busy int
		if err := pool.q.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busy); err != nil {
			t.Fatalf("%s: read busy_timeout: %v", pool.name, err)
		}
		if busy != int(DefaultBusyTimeout.Milliseconds()) {
			t.Errorf("%s: busy_timeout = %d, want %d", pool.name, busy, DefaultBusyTimeout.Milliseconds())
		}
	}

	var journal string
	if err := st.write.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(journal, "wal") {
		t.Errorf("journal_mode = %q, want wal", journal)
	}
	var sync int
	if err := st.write.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&sync); err != nil {
		t.Fatal(err)
	}
	if sync != 2 {
		t.Errorf("synchronous = %d, want 2 (FULL)", sync)
	}

	// The read pool must refuse writes even if a caller tries.
	if _, err := st.read.ExecContext(ctx, `CREATE TABLE should_fail (id INTEGER PRIMARY KEY)`); err == nil {
		t.Error("read pool accepted a write; query_only=1 is not applied")
	}
}

func TestMigrateIsRepeatableOnEmptyDatabase(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)

	first, err := st.Migrate(ctx)
	if err != nil {
		t.Fatalf("first migrate: %v", err)
	}
	if first < 1 {
		t.Fatalf("first migrate applied %d migrations, want >= 1", first)
	}
	version, err := st.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("schema version: %v", err)
	}
	if version < 1 {
		t.Fatalf("schema version = %d, want >= 1", version)
	}

	second, err := st.Migrate(ctx)
	if err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if second != 0 {
		t.Errorf("second migrate applied %d migrations, want 0", second)
	}

	// The record count must not grow when nothing new was applied.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.EnsurePersonalIdentity(ctx, tx, st.NowMS())
		return err
	}); err != nil {
		t.Fatalf("identity: %v", err)
	}
	third, err := st.Migrate(ctx)
	if err != nil {
		t.Fatalf("third migrate: %v", err)
	}
	if third != 0 {
		t.Errorf("third migrate applied %d migrations, want 0", third)
	}
}

func TestMigrateRefusesModifiedAppliedMigration(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)

	original := fstest.MapFS{
		"0001_probe.sql": &fstest.MapFile{Data: []byte(`CREATE TABLE probe (id INTEGER PRIMARY KEY) STRICT;`)},
	}
	if _, err := st.MigrateFS(ctx, original); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	tampered := fstest.MapFS{
		"0001_probe.sql": &fstest.MapFile{Data: []byte(`CREATE TABLE probe (id INTEGER PRIMARY KEY, extra TEXT) STRICT;`)},
	}
	if _, err := st.MigrateFS(ctx, tampered); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("migrate with tampered SQL: err = %v, want ErrChecksumMismatch", err)
	}
}

func TestForeignKeysAreEnforcedInsideTransactions(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)

	now := st.NowMS()
	err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.EnsurePersonalIdentity(ctx, tx, now)
		return err
	})
	if err != nil {
		t.Fatalf("identity: %v", err)
	}

	// Unknown workspace: the single column FK must reject the insert.
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProject(ctx, tx, Project{
			ID: "p1", WorkspaceID: "does-not-exist", OwnerActorID: "nobody",
			Name: "cross project", Revision: 1, CreatedAt: now, UpdatedAt: now,
		})
	})
	if err == nil {
		t.Fatal("insert with unknown workspace succeeded; foreign keys are not enforced")
	}
	if Classify(err) != KindConstraint {
		t.Errorf("classified as %v, want constraint: %v", Classify(err), err)
	}

	// Nothing from the failed transaction may remain.
	if _, err := st.Project(ctx, st.read, "p1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("project p1 exists after a rejected insert: %v", err)
	}
}

func TestCompositeForeignKeyRejectsCrossProjectAlias(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)

	now := st.NowMS()
	var identity Identity
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		identity, err = st.EnsurePersonalIdentity(ctx, tx, now)
		return err
	}); err != nil {
		t.Fatalf("identity: %v", err)
	}

	var projectA, projectB Repository
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for _, p := range []Project{
			{ID: "proj-a", WorkspaceID: identity.Workspace.ID, OwnerActorID: identity.Actor.ID, Name: "A", Revision: 1, CreatedAt: now, UpdatedAt: now},
			{ID: "proj-b", WorkspaceID: identity.Workspace.ID, OwnerActorID: identity.Actor.ID, Name: "B", Revision: 1, CreatedAt: now, UpdatedAt: now},
		} {
			if err := st.InsertProject(ctx, tx, p); err != nil {
				return err
			}
		}
		return st.InsertRepository(ctx, tx, Repository{
			ID: "repo-a", ProjectID: "proj-a", LogicalKey: "backend",
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		})
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	_ = projectA
	_ = projectB

	// The repository exists, but in another project: the composite FK must
	// reject an alias that points at project B while naming repo-a.
	err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertRepositoryAlias(ctx, tx, "alias-1", "repo-a", "proj-b", "git@example.com:a/b.git", identity.Actor.ID, now)
	})
	if err == nil {
		t.Fatal("cross project alias insert succeeded; the composite foreign key is missing")
	}
	if !errors.Is(err, ErrConflict) {
		t.Errorf("cross project alias error = %v, want ErrConflict", err)
	}

	// The correct pair is accepted.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertRepositoryAlias(ctx, tx, "alias-2", "repo-a", "proj-a", "git@example.com:a/b.git", identity.Actor.ID, now)
	}); err != nil {
		t.Fatalf("valid alias rejected: %v", err)
	}
}

func TestWriteTxRollsBackWholeTransactionOnFailure(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)

	now := st.NowMS()
	var identity Identity
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		identity, err = st.EnsurePersonalIdentity(ctx, tx, now)
		return err
	}); err != nil {
		t.Fatalf("identity: %v", err)
	}

	boom := errors.New("boom after partial write")
	err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertProject(ctx, tx, Project{
			ID: "p-partial", WorkspaceID: identity.Workspace.ID, OwnerActorID: identity.Actor.ID,
			Name: "partial", Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.AppendAudit(ctx, tx, audit.Event{
			RequestID: "req-1", ActorID: identity.Actor.ID, ObjectID: "p-partial",
			Action: audit.ActionProjectCreate, Result: audit.ResultOK, Summary: "project created",
		}, now); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("write error = %v, want the injected failure", err)
	}

	if _, err := st.Project(ctx, st.read, "p-partial"); !errors.Is(err, ErrNotFound) {
		t.Errorf("project survived a rolled back transaction: %v", err)
	}
	records, err := st.AuditEvents(ctx, st.read, "", 50)
	if err != nil {
		t.Fatalf("audit events: %v", err)
	}
	if len(records) != 0 {
		t.Errorf("audit rows survived a rolled back transaction: %d", len(records))
	}
}

func TestWriteTxRetriesBusyAndReportsStoreBusy(t *testing.T) {
	ctx := context.Background()

	// Contention: a second connection holds an IMMEDIATE transaction for the
	// whole budget, so every attempt hits SQLITE_BUSY. The store must give up
	// within its budget and never claim success.
	//
	// The write budget also bounds migration, and writing every migration under
	// synchronous(FULL) easily exceeds the 300ms budget under test on a slow
	// runner. So the file is created and migrated with the default budget, and
	// only then reopened with the contended-writer tuning; the busy timeout is
	// baked into the connection pragmas, so it cannot be changed in place.
	seed := openTestStore(t, nil)
	migrate(t, seed)
	path := seed.Path()
	if err := seed.Close(); err != nil {
		t.Fatalf("close migrated store: %v", err)
	}

	st := openTestStore(t, func(c *Config) {
		c.Path = path
		c.BusyTimeout = 20 * time.Millisecond
		c.WriteAttempts = 3
		c.WriteBudget = 300 * time.Millisecond
	})

	blocker, err := Open(Config{Path: st.Path(), BusyTimeout: 20 * time.Millisecond})
	if err != nil {
		t.Fatalf("open blocker: %v", err)
	}
	defer blocker.Close()

	tx, err := blocker.write.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("blocker begin: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE schema_migrations SET name = name`); err != nil {
		t.Fatalf("blocker write: %v", err)
	}

	start := time.Now()
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO business_events (kind, payload_json, created_at) VALUES ('x', '{}', 1)`)
		return err
	})
	elapsed := time.Since(start)
	if !errors.Is(err, ErrStoreBusy) {
		t.Fatalf("write error = %v, want ErrStoreBusy", err)
	}
	if elapsed > 2*time.Second {
		t.Errorf("busy write took %v, want it bounded by the configured budget", elapsed)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("blocker rollback: %v", err)
	}

	// After the blocker releases, the very same write must succeed and produce
	// exactly one row: no retry may have duplicated it.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO business_events (kind, payload_json, created_at) VALUES ('x', '{}', 1)`)
		return err
	}); err != nil {
		t.Fatalf("write after contention: %v", err)
	}
	var count int
	if err := st.read.QueryRowContext(ctx, `SELECT count(*) FROM business_events`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("business_events rows = %d, want 1 (retries must not duplicate writes)", count)
	}
}

func TestWriteTxRetriesThenSucceedsWhenContentionClears(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, func(c *Config) {
		c.BusyTimeout = 30 * time.Millisecond
		c.WriteAttempts = 6
		c.WriteBudget = 3 * time.Second
	})
	migrate(t, st)

	blocker, err := Open(Config{Path: st.Path(), BusyTimeout: 30 * time.Millisecond})
	if err != nil {
		t.Fatalf("open blocker: %v", err)
	}
	defer blocker.Close()

	tx, err := blocker.write.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("blocker begin: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE schema_migrations SET name = name`); err != nil {
		t.Fatalf("blocker write: %v", err)
	}

	release := make(chan struct{})
	go func() {
		<-release
		_ = tx.Rollback()
	}()

	done := make(chan error, 1)
	go func() {
		done <- st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO business_events (kind, payload_json, created_at) VALUES ('retry', '{}', 1)`)
			return err
		})
	}()
	close(release)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("write did not succeed after the lock was released: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("write blocked past its budget")
	}

	var count int
	if err := st.read.QueryRowContext(ctx, `SELECT count(*) FROM business_events`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("business_events rows = %d, want 1", count)
	}
}

func TestStorageFaultLatchesReadOnlyMode(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)

	// A connection opened read-only on the same file reproduces the disk fault
	// family (SQLITE_READONLY) without touching the real storage.
	ro, err := sql.Open("sqlite", "file:"+filepath.ToSlash(st.Path())+"?mode=ro")
	if err != nil {
		t.Fatalf("open read only: %v", err)
	}
	defer ro.Close()

	_, writeErr := ro.ExecContext(ctx, `INSERT INTO business_events (kind, payload_json, created_at) VALUES ('x','{}',1)`)
	if writeErr == nil {
		t.Fatal("read only connection accepted a write")
	}
	if k := Classify(writeErr); k != KindStorageFault {
		t.Fatalf("Classify(read only write) = %v, want storage fault", k)
	}

	// The store must stop accepting writes once a fault is latched, while
	// reads keep working so the operator can inspect the situation.
	st.latchFault(writeErr)
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error { return nil }); !errors.Is(err, ErrStorageFault) {
		t.Fatalf("WriteTx after fault = %v, want ErrStorageFault", err)
	}
	if _, err := st.Installation(ctx, st.read); !errors.Is(err, ErrNotFound) {
		t.Errorf("reads must keep working during a storage fault, got %v", err)
	}

	// An operator probe clears the latch when the storage is healthy again.
	if err := st.ProbeWrite(ctx); err != nil {
		t.Fatalf("probe write: %v", err)
	}
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO business_events (kind, payload_json, created_at) VALUES ('after','{}',1)`)
		return err
	}); err != nil {
		t.Fatalf("write after recovery: %v", err)
	}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want Kind
	}{
		{"nil", nil, KindOther},
		{"busy sentinel", ErrStoreBusy, KindBusy},
		{"fault sentinel", ErrStorageFault, KindStorageFault},
		{"conflict sentinel", ErrConflict, KindConstraint},
		{"busy text", errors.New("database is locked (5) (SQLITE_BUSY)"), KindBusy},
		{"locked text", errors.New("database table is locked"), KindBusy},
		{"constraint text", errors.New("constraint failed: UNIQUE constraint failed: a.id (1555)"), KindConstraint},
		{"full text", errors.New("database or disk is full"), KindStorageFault},
		{"io text", errors.New("disk I/O error"), KindStorageFault},
		{"readonly text", errors.New("attempt to write a readonly database (8)"), KindStorageFault},
		{"other", errors.New("no such table: nope"), KindOther},
	}
	for _, tc := range cases {
		if got := Classify(tc.err); got != tc.want {
			t.Errorf("%s: Classify = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestDirLockIsExclusive(t *testing.T) {
	dir := t.TempDir()

	first, err := AcquireDirLock(dir)
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	second, err := AcquireDirLock(dir)
	if err == nil {
		second.Release()
		t.Fatal("second lock on the same data directory succeeded; single instance is not enforced")
	}
	if !errors.Is(err, ErrDataDirLocked) {
		t.Fatalf("second lock error = %v, want ErrDataDirLocked", err)
	}

	// Different data directories must not contend.
	other, err := AcquireDirLock(t.TempDir())
	if err != nil {
		t.Fatalf("lock on a different directory: %v", err)
	}
	other.Release()

	if err := first.Release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	// Releasing twice is harmless.
	if err := first.Release(); err != nil {
		t.Fatalf("second release: %v", err)
	}

	third, err := AcquireDirLock(dir)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	third.Release()
}

func TestVacuumIntoProducesVerifiableSnapshot(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)

	now := st.NowMS()
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		identity, err := st.EnsurePersonalIdentity(ctx, tx, now)
		if err != nil {
			return err
		}
		return st.InsertProject(ctx, tx, Project{
			ID: "p1", WorkspaceID: identity.Workspace.ID, OwnerActorID: identity.Actor.ID,
			Name: "snapshot", Revision: 1, CreatedAt: now, UpdatedAt: now,
		})
	}); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	snap := filepath.Join(dir, "snap1.db")
	if err := st.VacuumInto(ctx, snap); err != nil {
		t.Fatalf("vacuum into: %v", err)
	}
	// The snapshot must not be overwritten in place.
	if err := st.VacuumInto(ctx, snap); err == nil {
		t.Error("VACUUM INTO overwrote an existing snapshot")
	}

	snapStore, err := Open(Config{Path: snap})
	if err != nil {
		t.Fatalf("open snapshot: %v", err)
	}
	defer snapStore.Close()

	problems, err := IntegrityCheck(ctx, snapStore.read)
	if err != nil {
		t.Fatalf("integrity check: %v", err)
	}
	if len(problems) != 1 || problems[0] != "ok" {
		t.Errorf("integrity_check = %v, want [ok]", problems)
	}
	violations, err := ForeignKeyViolations(ctx, snapStore.read)
	if err != nil {
		t.Fatalf("foreign key check: %v", err)
	}
	if len(violations) != 0 {
		t.Errorf("foreign_key_check reported %v", violations)
	}
	p, err := snapStore.Project(ctx, snapStore.read, "p1")
	if err != nil {
		t.Fatalf("read project from snapshot: %v", err)
	}
	if p.Name != "snapshot" {
		t.Errorf("snapshot project name = %q", p.Name)
	}

	// Two snapshots of an unchanged database must carry identical content, so a
	// backup's content digest is a stable way to compare backups. The files
	// themselves differ: SQLite bumps the page header on every write.
	snapB := filepath.Join(dir, "snap2.db")
	if err := st.VacuumInto(ctx, snapB); err != nil {
		t.Fatalf("second vacuum into: %v", err)
	}
	snapBStore, err := Open(Config{Path: snapB})
	if err != nil {
		t.Fatalf("open second snapshot: %v", err)
	}
	defer snapBStore.Close()

	wantDigest, err := ContentDigest(ctx, snapStore.read)
	if err != nil {
		t.Fatalf("content digest: %v", err)
	}
	gotDigest, err := ContentDigest(ctx, snapBStore.read)
	if err != nil {
		t.Fatalf("content digest: %v", err)
	}
	if wantDigest != gotDigest {
		t.Errorf("content digest of two snapshots differ: %s vs %s", wantDigest, gotDigest)
	}

	// The live database has the same content as its snapshots.
	liveDigest, err := ContentDigest(ctx, st.read)
	if err != nil {
		t.Fatalf("live content digest: %v", err)
	}
	if liveDigest != wantDigest {
		t.Errorf("live content digest %s differs from snapshot %s", liveDigest, wantDigest)
	}

	// A snapshot plus a later write must change the content digest, otherwise
	// the check would be blind to real drift.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE projects SET name = 'changed' WHERE id = 'p1'`)
		return err
	}); err != nil {
		t.Fatalf("update: %v", err)
	}
	afterDigest, err := ContentDigest(ctx, st.read)
	if err != nil {
		t.Fatalf("content digest after write: %v", err)
	}
	if afterDigest == wantDigest {
		t.Error("content digest did not change after a real write")
	}
}

func TestTableCountDifferences(t *testing.T) {
	diffs := TableCountDifferences(
		map[string]int64{"a": 1, "b": 2, "c": 3},
		map[string]int64{"a": 1, "b": 5, "d": 7},
	)
	joined := strings.Join(diffs, "\n")
	for _, want := range []string{"b:", "c:", "d:"} {
		if !strings.Contains(joined, want) {
			t.Errorf("diffs missing %q:\n%s", want, joined)
		}
	}
	if len(diffs) != 3 {
		t.Errorf("diffs = %v, want 3 entries", diffs)
	}
}
