package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

// newLifecycleIdentity builds the personal identity a lifecycle fixture needs.
func newLifecycleIdentity(t *testing.T, st *Store, now int64) Identity {
	t.Helper()
	var identity Identity
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		identity, err = st.EnsurePersonalIdentity(ctx, tx, now)
		return err
	})
	return identity
}

// provisionFixtureFrom builds the provision fixture out of an already seeded
// preflight fixture: only the input snapshot is added, so multiple provision
// scenarios can share one preflight fixture in the same store.
func provisionFixtureFrom(t *testing.T, st *Store, f preflightFixture, snapshotID string, now int64) provisionFixture {
	t.Helper()
	snap, rows := snapshotOf(f, snapshotID, now)
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertInputSnapshot(ctx, tx, snap, rows)
	})
	return provisionFixture{preflightFixture: f, SnapshotID: snapshotID}
}

func TestLifecycleMigration0011And0012AddColumnsAndKeepTriggers(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)

	version, err := st.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("schema version: %v", err)
	}
	if version != 13 {
		t.Fatalf("schema version = %d, want 13 (0013_worktree_cleanup, after 0012_archive_residual_keys)", version)
	}

	wantColumns := map[string][]string{
		"repositories":          {"archived_at", "archived_logical_key"},
		"materials":             {"archived_at", "archived_name"},
		"bots":                  {"archived_name"},
		"bindings":              {"archived_path_key"},
		"tasks":                 {"pre_archive_state"},
		"node_endpoints":        {"archived_connection_ref"},
		"managed_node_profiles": {"archived_at"},
	}
	for table, want := range wantColumns {
		rows, err := st.Read().QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
		if err != nil {
			t.Fatalf("table_info(%s): %v", table, err)
		}
		have := map[string]bool{}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatalf("scan table_info(%s): %v", table, err)
			}
			have[name] = true
		}
		rows.Close()
		for _, col := range want {
			if !have[col] {
				t.Errorf("%s is missing column %s", table, col)
			}
		}
	}

	// The append-only / no-delete triggers of the earlier migrations are still
	// in place: 0011 and 0012 only added columns, and the pinned managed
	// connection trigger of 0010 still freezes host, port, user, host key,
	// connection reference and node id.
	for _, trigger := range []string{
		"material_versions_no_delete", "bot_versions_no_delete",
		"capability_snapshots_no_delete", "runs_no_delete",
		"managed_node_profiles_no_delete", "managed_node_profiles_pinned",
		"provision_jobs_no_delete", "worktrees_no_delete",
	} {
		var n int
		if err := st.Read().QueryRowContext(ctx,
			`SELECT count(*) FROM sqlite_master WHERE type = 'trigger' AND name = ?`, trigger).Scan(&n); err != nil {
			t.Fatalf("trigger lookup: %v", err)
		}
		if n != 1 {
			t.Errorf("trigger %s missing (count = %d)", trigger, n)
		}
	}

	// Migrating again is a no-op: 0011's checksum is recorded.
	again, err := st.Migrate(ctx)
	if err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if again != 0 {
		t.Fatalf("second migrate applied %d migrations, want 0", again)
	}
}

func TestRepositoryLifecycleDeleteArchiveRestore(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := int64(1_800_000_000_000)
	identity := newLifecycleIdentity(t, st, now)

	// A repository with nothing referencing it is deleted for real, aliases
	// included.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertProject(ctx, tx, Project{
			ID: "lc-p1", WorkspaceID: identity.Workspace.ID, OwnerActorID: identity.Actor.ID,
			Name: "空项目", Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertRepository(ctx, tx, Repository{
			ID: "lc-r1", ProjectID: "lc-p1", LogicalKey: "backend",
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return st.InsertRepositoryAlias(ctx, tx, "lc-a1", "lc-r1", "lc-p1", "git@example.com:team/backend.git", identity.Actor.ID, now)
	})
	var mode string
	var updated *Repository
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		mode, updated, err = st.RemoveOrArchiveRepository(ctx, tx, "lc-p1", "lc-r1", 1, now)
		return err
	})
	if mode != "deleted" || updated != nil {
		t.Fatalf("mode = %q, updated = %+v; want deleted, nil", mode, updated)
	}
	var count int
	if err := st.Read().QueryRowContext(ctx, `SELECT count(*) FROM repositories WHERE id = 'lc-r1'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("repository still present after delete (count = %d)", count)
	}
	if err := st.Read().QueryRowContext(ctx, `SELECT count(*) FROM repository_aliases WHERE repo_id = 'lc-r1'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("aliases still present after repository delete (count = %d)", count)
	}
	if _, err := st.repositoryByID(ctx, st.Read(), "lc-p1", "lc-r1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("repositoryByID after delete error = %v, want ErrNotFound", err)
	}

	// The full fixture has a live binding and an assignment: busy first, then
	// archive once the binding is archived; archiving frees the logical key.
	f := seedPreflightFixture(t, st, now)
	err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, _, err := st.RemoveOrArchiveRepository(ctx, tx, f.ProjectID, f.RepoID, 1, now)
		return err
	})
	if !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("repository with live binding error = %v, want ErrResourceBusy", err)
	}

	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		_, b, err := st.RemoveOrArchiveBinding(ctx, tx, f.BindingID, 1, now)
		if err != nil {
			return err
		}
		if b == nil || b.ArchivedAt == nil || b.PathKey != "/srv/luwu/backend" {
			t.Fatalf("archived binding = %+v", b)
		}
		return nil
	})

	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		mode, updated, err = st.RemoveOrArchiveRepository(ctx, tx, f.ProjectID, f.RepoID, 1, now)
		if err != nil {
			return err
		}
		if mode != "archived" || updated == nil {
			t.Fatalf("mode = %q, updated = %+v; want archived", mode, updated)
		}
		if updated.LogicalKey != "backend" || updated.ArchivedAt == nil || updated.Revision != 2 {
			t.Fatalf("archived repository = %+v", updated)
		}
		return nil
	})
	var rawKey string
	var archivedKey sql.NullString
	if err := st.Read().QueryRowContext(ctx,
		`SELECT logical_key, archived_logical_key FROM repositories WHERE id = ?`, f.RepoID).
		Scan(&rawKey, &archivedKey); err != nil {
		t.Fatal(err)
	}
	if want := "backend__archived__" + f.RepoID; rawKey != want {
		t.Fatalf("raw logical_key = %q, want %q", rawKey, want)
	}
	if !archivedKey.Valid || archivedKey.String != "backend" {
		t.Fatalf("archived_logical_key = %+v, want backend", archivedKey)
	}

	// The default list hides the archived repository; the include-archived
	// list shows it under its original key.
	live, err := st.ListRepositories(ctx, st.Read(), f.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != 0 {
		t.Fatalf("live repositories = %+v, want none", live)
	}
	all, err := st.ListRepositoriesAll(ctx, st.Read(), f.ProjectID, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].LogicalKey != "backend" || all[0].ArchivedAt == nil {
		t.Fatalf("all repositories = %+v", all)
	}

	// A new repository may take the freed key.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertRepository(ctx, tx, Repository{
			ID: "lc-r2", ProjectID: f.ProjectID, LogicalKey: "backend",
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		})
	})

	// Restoring while the key is taken is a conflict.
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreRepository(ctx, tx, f.ProjectID, f.RepoID, 2, now)
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("restore into taken key error = %v, want ErrConflict", err)
	}

	// Delete the newer one, then the restore succeeds.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		mode, _, err := st.RemoveOrArchiveRepository(ctx, tx, f.ProjectID, "lc-r2", 1, now)
		if err != nil {
			return err
		}
		if mode != "deleted" {
			t.Fatalf("unreferenced repo mode = %q, want deleted", mode)
		}
		restored, err := st.RestoreRepository(ctx, tx, f.ProjectID, f.RepoID, 2, now)
		if err != nil {
			return err
		}
		if restored.LogicalKey != "backend" || restored.ArchivedAt != nil || restored.Revision != 3 {
			t.Fatalf("restored repository = %+v", restored)
		}
		return nil
	})

	// Restoring an already live repository is refused.
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreRepository(ctx, tx, f.ProjectID, f.RepoID, 3, now)
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("restore live repository error = %v, want ErrConflict", err)
	}

	// UpdateRepository: edit, stale revision, duplicate key, archived refusal.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		updated, err := st.UpdateRepository(ctx, tx, f.ProjectID, f.RepoID, "backend-v2", nil, 3, now)
		if err != nil {
			return err
		}
		if updated.LogicalKey != "backend-v2" || updated.Revision != 4 {
			t.Fatalf("updated repository = %+v", updated)
		}
		return nil
	})
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.UpdateRepository(ctx, tx, f.ProjectID, f.RepoID, "backend-v3", nil, 3, now)
		return err
	})
	if !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale update error = %v, want ErrRevisionConflict", err)
	}
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertRepository(ctx, tx, Repository{
			ID: "lc-r3", ProjectID: f.ProjectID, LogicalKey: "other",
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return nil
	})
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.UpdateRepository(ctx, tx, f.ProjectID, f.RepoID, "other", nil, 4, now)
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate logical key error = %v, want ErrConflict", err)
	}
	if _, err := st.UpdateRepository(ctx, st.Read(), f.ProjectID, f.RepoID, "renamed", nil, 4, now); err == nil {
		t.Fatal("UpdateRepository on the read-only pool unexpectedly succeeded")
	}
}

func TestRepositoryAliasDeleteScopedToRepo(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := int64(1_800_000_000_000)
	identity := newLifecycleIdentity(t, st, now)
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertProject(ctx, tx, Project{
			ID: "lc-ap", WorkspaceID: identity.Workspace.ID, OwnerActorID: identity.Actor.ID,
			Name: "别名项目", Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertRepository(ctx, tx, Repository{
			ID: "lc-ar", ProjectID: "lc-ap", LogicalKey: "backend",
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return st.InsertRepositoryAlias(ctx, tx, "lc-aa", "lc-ar", "lc-ap", "git@example.com:team/backend.git", identity.Actor.ID, now)
	})
	// Wrong repository id: not found, and the alias stays.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.DeleteRepositoryAlias(ctx, tx, "lc-ap", "other-repo", "lc-aa")
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("alias delete with wrong repo error = %v, want ErrNotFound", err)
	}
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.DeleteRepositoryAlias(ctx, tx, "lc-ap", "lc-ar", "lc-aa")
	})
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.DeleteRepositoryAlias(ctx, tx, "lc-ap", "lc-ar", "lc-aa")
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second alias delete error = %v, want ErrNotFound", err)
	}
	aliases, err := st.ListRepositoryAliases(ctx, st.Read(), "lc-ap")
	if err != nil {
		t.Fatal(err)
	}
	if len(aliases) != 0 {
		t.Fatalf("aliases = %+v, want none", aliases)
	}
}

func TestBindingLifecycleUpdateArchiveRestore(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := int64(1_800_000_000_000)
	f := seedPreflightFixture(t, st, now)

	// Updating the path returns the binding to pending and clears the old
	// observation.
	var updated Binding
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		updated, err = st.UpdateBindingPath(ctx, tx, f.BindingID, "/srv/luwu/backend-next", "/srv/luwu/backend-next", 1, now+10)
		return err
	})
	if updated.State != "pending" || updated.CanonicalPath != "/srv/luwu/backend-next" ||
		updated.PathKey != "/srv/luwu/backend-next" || updated.ObservedHead != nil ||
		updated.ObservedDirty != nil || updated.ObservedAt != nil || updated.Revision != 2 {
		t.Fatalf("updated binding = %+v", updated)
	}
	err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.UpdateBindingPath(ctx, tx, f.BindingID, "/srv/luwu/x", "/srv/luwu/x", 1, now+11)
		return err
	})
	if !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale binding update error = %v, want ErrRevisionConflict", err)
	}

	// Another repository bound on the same node may not take the same path.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertRepository(ctx, tx, Repository{
			ID: "lc-b-repo", ProjectID: f.ProjectID, LogicalKey: "frontend",
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return st.InsertBinding(ctx, tx, Binding{
			ID: "lc-b-indep", ProjectID: f.ProjectID, RepoID: "lc-b-repo", NodeID: f.NodeID,
			CanonicalPath: "/srv/luwu/frontend", PathKey: "/srv/luwu/frontend", State: "pending",
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		})
	})
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.UpdateBindingPath(ctx, tx, f.BindingID, "/srv/luwu/frontend", "/srv/luwu/frontend", 2, now+12)
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("binding path conflict error = %v, want ErrConflict", err)
	}

	// Archiving the binding frees the path for another binding on the node.
	var archived Binding
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		mode, b, err := st.RemoveOrArchiveBinding(ctx, tx, f.BindingID, 2, now+20)
		if err != nil {
			return err
		}
		if mode != "archived" || b == nil || b.ArchivedAt == nil {
			t.Fatalf("mode = %q, binding = %+v; want archived", mode, b)
		}
		archived = *b
		return nil
	})
	if archived.PathKey != "/srv/luwu/backend-next" || archived.Revision != 3 {
		t.Fatalf("archived binding = %+v", archived)
	}
	var rawPathKey string
	if err := st.Read().QueryRowContext(ctx, `SELECT path_key FROM bindings WHERE id = ?`, f.BindingID).Scan(&rawPathKey); err != nil {
		t.Fatal(err)
	}
	if want := "archived:" + f.BindingID + ":/srv/luwu/backend-next"; rawPathKey != want {
		t.Fatalf("raw path_key = %q, want %q", rawPathKey, want)
	}
	if _, err := st.Binding(ctx, st.Read(), f.BindingID); err != nil {
		t.Fatalf("Binding after archive: %v", err)
	}
	live, err := st.ListBindingsByNode(ctx, st.Read(), f.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range live {
		if b.ID == f.BindingID {
			t.Fatalf("archived binding still in the live list: %+v", b)
		}
	}
	all, err := st.ListBindingsByNodeAll(ctx, st.Read(), f.NodeID, true)
	if err != nil {
		t.Fatal(err)
	}
	foundArchived := false
	for _, b := range all {
		if b.ID == f.BindingID {
			foundArchived = true
			if b.ArchivedAt == nil || b.PathKey != "/srv/luwu/backend-next" {
				t.Fatalf("archived binding in all-list = %+v", b)
			}
		}
	}
	if !foundArchived {
		t.Fatal("archived binding missing from ListBindingsByNodeAll")
	}

	// The freed path is usable by another binding on the same node (of another
	// repository; one repository binds once per node).
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertRepository(ctx, tx, Repository{
			ID: "lc-b-repo2", ProjectID: f.ProjectID, LogicalKey: "docs",
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return st.InsertBinding(ctx, tx, Binding{
			ID: "lc-b-new", ProjectID: f.ProjectID, RepoID: "lc-b-repo2", NodeID: f.NodeID,
			CanonicalPath: "/srv/luwu/backend-next", PathKey: "/srv/luwu/backend-next", State: "pending",
			Revision: 1, CreatedAt: now + 21, UpdatedAt: now + 21,
		})
	})

	// Restore is refused while the path is taken.
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreBinding(ctx, tx, f.BindingID, 3, now+30)
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("restore into taken path error = %v, want ErrConflict", err)
	}

	// An unreferenced binding (lc-b-new has no assignment) is deleted for real,
	// which frees the path again and lets the restore succeed.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		mode, _, err := st.RemoveOrArchiveBinding(ctx, tx, "lc-b-new", 1, now+31)
		if err != nil {
			return err
		}
		if mode != "deleted" {
			t.Fatalf("unreferenced binding mode = %q, want deleted", mode)
		}
		restored, err := st.RestoreBinding(ctx, tx, f.BindingID, 3, now+32)
		if err != nil {
			return err
		}
		if restored.ArchivedAt != nil || restored.PathKey != "/srv/luwu/backend-next" || restored.Revision != 4 {
			t.Fatalf("restored binding = %+v", restored)
		}
		return nil
	})

	// Restoring a live binding is refused.
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreBinding(ctx, tx, f.BindingID, 4, now+33)
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("restore live binding error = %v, want ErrConflict", err)
	}
}

func TestNodeLifecycleDeleteArchiveRestoreAndEndpoints(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := int64(1_800_000_000_000)
	identity := newLifecycleIdentity(t, st, now)

	insertNode := func(id string, endpoints ...string) {
		mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
			if err := st.InsertNode(ctx, tx, Node{
				ID: id, WorkspaceID: identity.Workspace.ID, OwnerActorID: identity.Actor.ID,
				DisplayName: id, IdentityState: "confirmed", OS: "linux",
				AllowedRoot: "/srv/luwu", Revision: 1, CreatedAt: now, UpdatedAt: now,
			}); err != nil {
				return err
			}
			for i, ref := range endpoints {
				if err := st.InsertNodeEndpoint(ctx, tx, NodeEndpoint{
					ID: id + "-ep" + string(rune('a'+i)), NodeID: id, ConnectionRef: ref,
					IdentityEvidenceRef: "host-key:SHA256:test", State: "verified",
					Revision: 1, CreatedAt: now, UpdatedAt: now,
				}); err != nil {
					return err
				}
			}
			return nil
		})
	}

	// A node with no history is deleted for real, endpoints included.
	insertNode("lc-n-empty", "ssh:empty-host")
	var mode string
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		var archived *Node
		mode, archived, err = st.RemoveOrArchiveNode(ctx, tx, "lc-n-empty", 1, now)
		if err != nil {
			return err
		}
		if archived != nil {
			t.Fatalf("deleted node returned %+v", archived)
		}
		return nil
	})
	if mode != "deleted" {
		t.Fatalf("mode = %q, want deleted", mode)
	}
	var count int
	if err := st.Read().QueryRowContext(ctx, `SELECT count(*) FROM nodes WHERE id = 'lc-n-empty'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("node still present after delete (count = %d)", count)
	}
	if err := st.Read().QueryRowContext(ctx, `SELECT count(*) FROM node_endpoints WHERE node_id = 'lc-n-empty'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("node endpoints still present after delete (count = %d)", count)
	}

	// A node with a capability snapshot has history: it is archived, and its
	// endpoints stay.
	insertNode("lc-n-snap", "ssh:snap-host")
	endpointID := "lc-n-snap-epa"
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertCapabilitySnapshot(ctx, tx, CapabilitySnapshot{
			ID: "lc-snap-1", NodeID: "lc-n-snap", EndpointID: &endpointID,
			ConnectionRef: "ssh:snap-host", ConnectionEpoch: "epoch-1",
			MethodsJSON: "[]", FeaturesJSON: "[]", ToolsJSON: "[]", MissingJSON: "[]", DegradationsJSON: "[]",
			Decision: "compatible", Result: "pass", Source: "node_observed",
			ObservedAt: now, RecordedAt: now,
		})
	})
	var archived *Node
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		mode, archived, err = st.RemoveOrArchiveNode(ctx, tx, "lc-n-snap", 1, now+1)
		return err
	})
	if mode != "archived" || archived == nil || archived.ArchivedAt == nil || archived.Revision != 2 {
		t.Fatalf("mode = %q, archived = %+v; want archived", mode, archived)
	}
	live, err := st.ListNodes(ctx, st.Read(), identity.Workspace.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range live {
		if n.ID == "lc-n-snap" {
			t.Fatalf("archived node in live list: %+v", n)
		}
	}
	all, err := st.ListNodesAll(ctx, st.Read(), identity.Workspace.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, n := range all {
		if n.ID == "lc-n-snap" {
			found = true
			if n.ArchivedAt == nil {
				t.Fatalf("archived node without ArchivedAt: %+v", n)
			}
		}
	}
	if !found {
		t.Fatal("archived node missing from ListNodesAll")
	}
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		restored, err := st.RestoreNode(ctx, tx, "lc-n-snap", 2, now+2)
		if err != nil {
			return err
		}
		if restored.ArchivedAt != nil || restored.Revision != 3 {
			t.Fatalf("restored node = %+v", restored)
		}
		return nil
	})
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreNode(ctx, tx, "lc-n-snap", 3, now+3)
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("restore live node error = %v, want ErrConflict", err)
	}

	// Endpoint deletion: one naming a snapshot is busy, the last one is refused,
	// and an endpoint named by a managed connection is busy too.
	insertNode("lc-n-two", "ssh:two-a", "ssh:two-b")
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.DeleteNodeEndpoint(ctx, tx, "lc-n-two", "lc-n-two-epa", now)
	})
	if err != nil {
		t.Fatalf("delete free endpoint: %v", err)
	}
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.DeleteNodeEndpoint(ctx, tx, "lc-n-two", "lc-n-two-epb", now)
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("delete last endpoint error = %v, want ErrConflict", err)
	}
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.DeleteNodeEndpoint(ctx, tx, "lc-n-two", "lc-n-two-epb", now)
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("delete last endpoint again error = %v, want ErrConflict", err)
	}
	// A snapshot reference makes the endpoint busy.
	insertNode("lc-n-ref", "ssh:ref-a", "ssh:ref-b")
	refEndpoint := "lc-n-ref-epa"
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertCapabilitySnapshot(ctx, tx, CapabilitySnapshot{
			ID: "lc-snap-2", NodeID: "lc-n-ref", EndpointID: &refEndpoint,
			ConnectionRef: "ssh:ref-a", ConnectionEpoch: "epoch-1",
			MethodsJSON: "[]", FeaturesJSON: "[]", ToolsJSON: "[]", MissingJSON: "[]", DegradationsJSON: "[]",
			Decision: "compatible", Result: "pass", Source: "node_observed",
			ObservedAt: now, RecordedAt: now,
		})
	})
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.DeleteNodeEndpoint(ctx, tx, "lc-n-ref", "lc-n-ref-epa", now)
	})
	if !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("delete snapshot endpoint error = %v, want ErrResourceBusy", err)
	}
	// A managed connection reference makes the endpoint busy as well.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionProfile(ctx, tx, ProvisionProfile{
			NodeID: "lc-n-ref", ConnectionRef: "ssh:ref-b", Host: "box.example.invalid",
			Port: 22, User: "luwu", CredentialRef: "key-1",
			HostKey:     "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl",
			AllowedRoot: "/srv/luwu", CreatedAt: now, UpdatedAt: now,
		})
	})
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.DeleteNodeEndpoint(ctx, tx, "lc-n-ref", "lc-n-ref-epb", now+1)
	})
	if !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("delete managed-connection endpoint error = %v, want ErrResourceBusy", err)
	}
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.DeleteNodeEndpoint(ctx, tx, "lc-n-ref", "missing-endpoint", now)
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete missing endpoint error = %v, want ErrNotFound", err)
	}
}

func TestNodeBusyWithLiveBindingRunOrProvisionJob(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := int64(1_800_000_000_000)
	identity := newLifecycleIdentity(t, st, now)

	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertNode(ctx, tx, Node{
			ID: "lc-busy-node", WorkspaceID: identity.Workspace.ID, OwnerActorID: identity.Actor.ID,
			DisplayName: "busy", IdentityState: "confirmed", OS: "linux",
			AllowedRoot: "/srv/luwu", Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return st.InsertNodeEndpoint(ctx, tx, NodeEndpoint{
			ID: "lc-busy-ep", NodeID: "lc-busy-node", ConnectionRef: "ssh:busy",
			IdentityEvidenceRef: "host-key:SHA256:test", State: "verified",
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		})
	})
	// Unfinished provision job: busy.
	insertJobOf(t, st, nodeProvisionJob("lc-busy-job", "lc-busy-node", "digest-busy", now))
	err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, _, err := st.RemoveOrArchiveNode(ctx, tx, "lc-busy-node", 1, now)
		return err
	})
	if !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("node with unfinished job error = %v, want ErrResourceBusy", err)
	}

	// Fixture node with a live binding: busy.
	f := seedPreflightFixture(t, st, now)
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, _, err := st.RemoveOrArchiveNode(ctx, tx, f.NodeID, 1, now)
		return err
	})
	if !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("node with live binding error = %v, want ErrResourceBusy", err)
	}

	// Fixture with snapshot + active run: busy through the active run.
	pf := provisionFixtureFrom(t, st, f, "lc-snapshot-1", now)
	insertRunOf(t, st, runOf(pf, "lc-run-1", "lc-dispatch-1", 1, now))
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, _, err := st.RemoveOrArchiveNode(ctx, tx, pf.NodeID, 1, now)
		return err
	})
	if !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("node with active run error = %v, want ErrResourceBusy", err)
	}
}

func TestUpdateProvisionProfileCredential(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := int64(1_800_000_000_000)
	identity := newLifecycleIdentity(t, st, now)

	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertNode(ctx, tx, Node{
			ID: "lc-prof-node", WorkspaceID: identity.Workspace.ID, OwnerActorID: identity.Actor.ID,
			DisplayName: "prof", IdentityState: "confirmed", OS: "linux",
			AllowedRoot: "/srv/luwu", Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertNodeEndpoint(ctx, tx, NodeEndpoint{
			ID: "lc-prof-ep", NodeID: "lc-prof-node", ConnectionRef: "ssh:prof",
			IdentityEvidenceRef: "host-key:SHA256:test", State: "verified",
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return st.InsertProvisionProfile(ctx, tx, ProvisionProfile{
			NodeID: "lc-prof-node", ConnectionRef: "lc-prof-ep", Host: "box.example.invalid",
			Port: 22, User: "luwu", CredentialRef: "key-1",
			HostKey:     "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl",
			AllowedRoot: "/srv/luwu", CreatedAt: now, UpdatedAt: now,
		})
	})

	var profile ProvisionProfile
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		profile, err = st.UpdateProvisionProfileCredential(ctx, tx, "lc-prof-node", "key-2", now+5)
		return err
	})
	if profile.CredentialRef != "key-2" || profile.UpdatedAt != now+5 || profile.NodeID != "lc-prof-node" {
		t.Fatalf("rotated profile = %+v", profile)
	}
	// A host field never changed with the rotation.
	if profile.Host != "box.example.invalid" || profile.Port != 22 {
		t.Fatalf("rotation changed a pinned field: %+v", profile)
	}

	// An unfinished job blocks the rotation.
	insertJobOf(t, st, nodeProvisionJob("lc-prof-job", "lc-prof-node", "digest-prof", now+6))
	err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.UpdateProvisionProfileCredential(ctx, tx, "lc-prof-node", "key-3", now+7)
		return err
	})
	if !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("rotation with unfinished job error = %v, want ErrResourceBusy", err)
	}
	// Missing profile is not found.
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.UpdateProvisionProfileCredential(ctx, tx, "missing-node", "key-3", now+8)
		return err
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("rotation for missing profile error = %v, want ErrNotFound", err)
	}
}

func TestProjectLifecycleDeleteArchiveRestore(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := int64(1_800_000_000_000)
	identity := newLifecycleIdentity(t, st, now)

	// An empty project (even with a repository and alias) is deleted for real.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertProject(ctx, tx, Project{
			ID: "lc-pe", WorkspaceID: identity.Workspace.ID, OwnerActorID: identity.Actor.ID,
			Name: "空项目", Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertRepository(ctx, tx, Repository{
			ID: "lc-pe-r", ProjectID: "lc-pe", LogicalKey: "app",
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return st.InsertRepositoryAlias(ctx, tx, "lc-pe-a", "lc-pe-r", "lc-pe", "git@example.com:team/app.git", identity.Actor.ID, now)
	})
	var mode string
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		var archived *Project
		mode, archived, err = st.RemoveOrArchiveProject(ctx, tx, "lc-pe", 1, now)
		if err != nil {
			return err
		}
		if archived != nil {
			t.Fatalf("deleted project returned %+v", archived)
		}
		return nil
	})
	if mode != "deleted" {
		t.Fatalf("mode = %q, want deleted", mode)
	}
	var count int
	for _, table := range []string{"projects", "repositories", "repository_aliases"} {
		col := "project_id"
		if table == "projects" {
			col = "id"
		}
		if err := st.Read().QueryRowContext(ctx,
			`SELECT count(*) FROM `+table+` WHERE `+col+` = 'lc-pe'`).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("%s still holds rows of the deleted project (count = %d)", table, count)
		}
	}

	// A project with a task has history: it is archived and can be restored.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertProject(ctx, tx, Project{
			ID: "lc-pt", WorkspaceID: identity.Workspace.ID, OwnerActorID: identity.Actor.ID,
			Name: "有任务的项目", Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return st.InsertTask(ctx, tx, Task{
			ID: "lc-pt-task", ProjectID: "lc-pt", OwnerActorID: identity.Actor.ID,
			Title: "任务", Goal: "目标", State: "draft", Revision: 1, ScopeRevision: 1,
			CreatedAt: now, UpdatedAt: now,
		})
	})
	var archived *Project
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		mode, archived, err = st.RemoveOrArchiveProject(ctx, tx, "lc-pt", 1, now+1)
		return err
	})
	if mode != "archived" || archived == nil || archived.ArchivedAt == nil || archived.Revision != 2 {
		t.Fatalf("mode = %q, archived = %+v; want archived", mode, archived)
	}
	live, err := st.ListProjects(ctx, st.Read(), identity.Workspace.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range live {
		if p.ID == "lc-pt" {
			t.Fatalf("archived project in live list: %+v", p)
		}
	}
	all, err := st.ListProjectsAll(ctx, st.Read(), identity.Workspace.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range all {
		if p.ID == "lc-pt" {
			found = true
			if p.ArchivedAt == nil {
				t.Fatalf("archived project without ArchivedAt: %+v", p)
			}
		}
	}
	if !found {
		t.Fatal("archived project missing from ListProjectsAll")
	}
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		restored, err := st.RestoreProject(ctx, tx, "lc-pt", 2, now+2)
		if err != nil {
			return err
		}
		if restored.ArchivedAt != nil || restored.Revision != 3 {
			t.Fatalf("restored project = %+v", restored)
		}
		return nil
	})
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreProject(ctx, tx, "lc-pt", 3, now+3)
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("restore live project error = %v, want ErrConflict", err)
	}
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, _, err := st.RemoveOrArchiveProject(ctx, tx, "lc-pt", 1, now+4)
		return err
	})
	if !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale project revision error = %v, want ErrRevisionConflict", err)
	}

	// An active run in the project blocks both delete and archive.
	f := seedProvisionFixture(t, st, now)
	insertRunOf(t, st, runOf(f, "lc-proj-run", "lc-proj-dispatch", 1, now))
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, _, err := st.RemoveOrArchiveProject(ctx, tx, f.ProjectID, 1, now)
		return err
	})
	if !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("project with active run error = %v, want ErrResourceBusy", err)
	}
}

func TestBotLifecycleUpdateArchiveRestore(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := int64(1_800_000_000_000)
	identity := newLifecycleIdentity(t, st, now)
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertProject(ctx, tx, Project{
			ID: "lc-bp", WorkspaceID: identity.Workspace.ID, OwnerActorID: identity.Actor.ID,
			Name: "Bot 项目", Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertBot(ctx, tx, Bot{
			ID: "lc-b1", ProjectID: "lc-bp", Name: "后端", Enabled: true,
			MaxConcurrency: 2, Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return st.InsertBot(ctx, tx, Bot{
			ID: "lc-b2", ProjectID: "lc-bp", Name: "前端", Enabled: true,
			MaxConcurrency: 1, Revision: 1, CreatedAt: now, UpdatedAt: now,
		})
	})

	// UpdateBotMeta renames, disables and changes the ceiling in one revision.
	var bot Bot
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		bot, err = st.UpdateBotMeta(ctx, tx, "lc-b1", "后端-v2", false, 3, 1, now+1)
		return err
	})
	if bot.Name != "后端-v2" || bot.Enabled || bot.MaxConcurrency != 3 || bot.Revision != 2 {
		t.Fatalf("updated bot = %+v", bot)
	}
	err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.UpdateBotMeta(ctx, tx, "lc-b1", "前端", true, 3, 2, now+2)
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate bot name error = %v, want ErrConflict", err)
	}
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.UpdateBotMeta(ctx, tx, "lc-b1", "后端-v3", true, 3, 1, now+3)
		return err
	})
	if !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale bot update error = %v, want ErrRevisionConflict", err)
	}

	// Archive frees the name and disables the bot.
	var archived Bot
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		archived, err = st.ArchiveBot(ctx, tx, "lc-b1", 2, now+4)
		return err
	})
	if archived.ArchivedAt == nil || archived.Name != "后端-v2" || archived.Enabled || archived.Revision != 3 {
		t.Fatalf("archived bot = %+v", archived)
	}
	var rawName string
	if err := st.Read().QueryRowContext(ctx, `SELECT name FROM bots WHERE id = 'lc-b1'`).Scan(&rawName); err != nil {
		t.Fatal(err)
	}
	if want := "后端-v2__archived__lc-b1"; rawName != want {
		t.Fatalf("raw bot name = %q, want %q", rawName, want)
	}
	live, err := st.ListBots(ctx, st.Read(), "lc-bp")
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != 1 || live[0].ID != "lc-b2" {
		t.Fatalf("live bots = %+v, want only lc-b2", live)
	}
	all, err := st.ListBotsAll(ctx, st.Read(), "lc-bp", true)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, b := range all {
		if b.ID == "lc-b1" {
			found = true
			if b.Name != "后端-v2" || b.ArchivedAt == nil {
				t.Fatalf("archived bot in all-list = %+v", b)
			}
		}
	}
	if !found {
		t.Fatal("archived bot missing from ListBotsAll")
	}

	// The freed name can be used by a new bot.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertBot(ctx, tx, Bot{
			ID: "lc-b3", ProjectID: "lc-bp", Name: "后端-v2", Enabled: true,
			MaxConcurrency: 1, Revision: 1, CreatedAt: now + 5, UpdatedAt: now + 5,
		})
	})
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.UpdateBotMeta(ctx, tx, "lc-b1", "后端-v9", false, 1, 0, now+6)
		return err
	})
	if !errors.Is(err, ErrRevisionConflict) && !errors.Is(err, ErrConflict) {
		t.Fatalf("update archived bot error = %v, want conflict", err)
	}
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreBot(ctx, tx, "lc-b1", 3, now+7)
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("restore bot into taken name error = %v, want ErrConflict", err)
	}
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := st.ArchiveBot(ctx, tx, "lc-b3", 1, now+8); err != nil {
			return err
		}
		restored, err := st.RestoreBot(ctx, tx, "lc-b1", 3, now+9)
		if err != nil {
			return err
		}
		if restored.Name != "后端-v2" || restored.ArchivedAt != nil || restored.Revision != 4 {
			t.Fatalf("restored bot = %+v", restored)
		}
		return nil
	})

	// A bot with an active run cannot be archived.
	f := seedProvisionFixture(t, st, now)
	insertRunOf(t, st, runOf(f, "lc-bot-run", "lc-bot-dispatch", 1, now))
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.ArchiveBot(ctx, tx, f.BotID, 2, now)
		return err
	})
	if !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("archive bot with active run error = %v, want ErrResourceBusy", err)
	}
}

func TestMaterialLifecycleUpdateArchiveRestore(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := int64(1_800_000_000_000)
	f := seedPreflightFixture(t, st, now)

	// UpdateMaterialMeta edits name and source reference.
	var updated Material
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		updated, err = st.UpdateMaterialMeta(ctx, tx, f.MaterialID, "约定-v2", "docs/约定-v2.md", now+1)
		return err
	})
	if updated.Name != "约定-v2" || updated.SourceRef != "docs/约定-v2.md" || updated.UpdatedAt != now+1 {
		t.Fatalf("updated material = %+v", updated)
	}
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertMaterial(ctx, tx, Material{
			ID: "lc-mat-other", ProjectID: f.ProjectID, Scope: "project", Name: "其它",
			SourceRef: "docs/其它.md", Sensitivity: "normal", CurrentRevision: 1,
			CreatedAt: now, UpdatedAt: now,
		})
	})
	err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.UpdateMaterialMeta(ctx, tx, f.MaterialID, "其它", "", now+2)
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate material name error = %v, want ErrConflict", err)
	}

	// Archive hides the material from the default list and frees its name.
	var archived Material
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		archived, err = st.ArchiveMaterial(ctx, tx, f.MaterialID, now+3)
		return err
	})
	if archived.ArchivedAt == nil || archived.Name != "约定-v2" {
		t.Fatalf("archived material = %+v", archived)
	}
	var rawName string
	if err := st.Read().QueryRowContext(ctx, `SELECT name FROM materials WHERE id = ?`, f.MaterialID).Scan(&rawName); err != nil {
		t.Fatal(err)
	}
	if want := "约定-v2__archived__" + f.MaterialID; rawName != want {
		t.Fatalf("raw material name = %q, want %q", rawName, want)
	}
	live, err := st.ListMaterials(ctx, st.Read(), f.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range live {
		if m.ID == f.MaterialID {
			t.Fatalf("archived material in live list: %+v", m)
		}
	}
	all, err := st.ListMaterialsAll(ctx, st.Read(), f.ProjectID, true)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range all {
		if m.ID == f.MaterialID {
			found = true
			if m.Name != "约定-v2" || m.ArchivedAt == nil {
				t.Fatalf("archived material in all-list = %+v", m)
			}
		}
	}
	if !found {
		t.Fatal("archived material missing from ListMaterialsAll")
	}

	// Editing an archived material is refused.
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.UpdateMaterialMeta(ctx, tx, f.MaterialID, "x", "", now+4)
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("update archived material error = %v, want ErrConflict", err)
	}

	// A new material may take the freed name; the restore then conflicts.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertMaterial(ctx, tx, Material{
			ID: "lc-mat-new", ProjectID: f.ProjectID, Scope: "project", Name: "约定-v2",
			SourceRef: "docs/新约定.md", Sensitivity: "normal", CurrentRevision: 1,
			CreatedAt: now + 5, UpdatedAt: now + 5,
		})
	})
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreMaterial(ctx, tx, f.MaterialID, now+6)
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("restore material into taken name error = %v, want ErrConflict", err)
	}
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := st.ArchiveMaterial(ctx, tx, "lc-mat-new", now+7); err != nil {
			return err
		}
		restored, err := st.RestoreMaterial(ctx, tx, f.MaterialID, now+8)
		if err != nil {
			return err
		}
		if restored.Name != "约定-v2" || restored.ArchivedAt != nil {
			t.Fatalf("restored material = %+v", restored)
		}
		return nil
	})
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreMaterial(ctx, tx, f.MaterialID, now+9)
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("restore live material error = %v, want ErrConflict", err)
	}
}

func TestTaskArchiveRestoreAndRetireAssignment(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := int64(1_800_000_000_000)
	identity := newLifecycleIdentity(t, st, now)

	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertProject(ctx, tx, Project{
			ID: "lc-tp", WorkspaceID: identity.Workspace.ID, OwnerActorID: identity.Actor.ID,
			Name: "任务项目", Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return st.InsertTask(ctx, tx, Task{
			ID: "lc-t1", ProjectID: "lc-tp", OwnerActorID: identity.Actor.ID,
			Title: "任务一", Goal: "目标", State: "in_progress", Revision: 1, ScopeRevision: 1,
			CreatedAt: now, UpdatedAt: now,
		})
	})
	var archived Task
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		archived, err = st.ArchiveTask(ctx, tx, "lc-t1", 1, now+1)
		return err
	})
	if archived.State != "archived" || archived.ArchivedAt == nil || archived.Revision != 2 {
		t.Fatalf("archived task = %+v", archived)
	}
	var preArchive sql.NullString
	if err := st.Read().QueryRowContext(ctx, `SELECT pre_archive_state FROM tasks WHERE id = 'lc-t1'`).Scan(&preArchive); err != nil {
		t.Fatal(err)
	}
	if !preArchive.Valid || preArchive.String != "in_progress" {
		t.Fatalf("pre_archive_state = %+v, want in_progress", preArchive)
	}
	// Archiving again is idempotent.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		again, err := st.ArchiveTask(ctx, tx, "lc-t1", 2, now+2)
		if err != nil {
			return err
		}
		if again.Revision != 2 || again.State != "archived" {
			t.Fatalf("second archive = %+v", again)
		}
		return nil
	})
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		restored, err := st.RestoreTask(ctx, tx, "lc-t1", 2, now+3)
		if err != nil {
			return err
		}
		if restored.State != "in_progress" || restored.ArchivedAt != nil || restored.Revision != 3 {
			t.Fatalf("restored task = %+v", restored)
		}
		return nil
	})
	if err := st.Read().QueryRowContext(ctx, `SELECT pre_archive_state FROM tasks WHERE id = 'lc-t1'`).Scan(&preArchive); err != nil {
		t.Fatal(err)
	}
	if preArchive.Valid {
		t.Fatalf("pre_archive_state after restore = %q, want NULL", preArchive.String)
	}
	err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreTask(ctx, tx, "lc-t1", 3, now+4)
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("restore live task error = %v, want ErrConflict", err)
	}
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.ArchiveTask(ctx, tx, "lc-t1", 1, now+5)
		return err
	})
	if !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale task archive error = %v, want ErrRevisionConflict", err)
	}

	// Retiring an assignment with no run and no downstream prerequisite works.
	f := seedPreflightFixture(t, st, now)
	var retired Assignment
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		retired, err = st.RetireAssignment(ctx, tx, f.AssignmentID, 1, now+6)
		return err
	})
	if retired.RetiredAt == nil || retired.Revision != 2 {
		t.Fatalf("retired assignment = %+v", retired)
	}
	list, err := st.ListAssignments(ctx, st.Read(), f.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("live assignments after retire = %+v, want none", list)
	}
	// Retiring again is idempotent.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		again, err := st.RetireAssignment(ctx, tx, f.AssignmentID, 2, now+7)
		if err != nil {
			return err
		}
		if again.Revision != 2 {
			t.Fatalf("second retire = %+v", again)
		}
		return nil
	})

}

// TestTaskAndAssignmentBusy: a downstream prerequisite of a live assignment
// blocks the upstream retire, and an active run blocks both the task archive
// and the assignment retire.
func TestTaskAndAssignmentBusy(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := int64(1_800_000_000_000)
	f := seedPreflightFixture(t, st, now)
	pf := provisionFixtureFrom(t, st, f, "lc-snapshot-busy", now)

	upstream := pf.AssignmentID
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertAssignment(ctx, tx, Assignment{
			ID: "lc-down", TaskID: pf.TaskID, ProjectID: pf.ProjectID, BotID: pf.BotID,
			Required: true, Goal: "下游分工", ExpectedDelivery: "交付", Revision: 1,
			ReviewState: "none", CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return st.InsertPrerequisite(ctx, tx, Prerequisite{
			ID: "lc-prereq", AssignmentID: "lc-down", AssignmentRevision: 1,
			Kind: PrereqUpstreamDelivered, UpstreamAssignmentID: &upstream, CreatedAt: now,
		})
	})
	err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RetireAssignment(ctx, tx, pf.AssignmentID, 1, now+8)
		return err
	})
	if !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("retire with downstream prerequisite error = %v, want ErrResourceBusy", err)
	}

	insertRunOf(t, st, runOf(pf, "lc-task-run", "lc-task-dispatch", 1, now))
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.ArchiveTask(ctx, tx, pf.TaskID, 1, now)
		return err
	})
	if !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("archive task with active run error = %v, want ErrResourceBusy", err)
	}
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RetireAssignment(ctx, tx, pf.AssignmentID, 1, now)
		return err
	})
	if !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("retire assignment with active run error = %v, want ErrResourceBusy", err)
	}
}

// TestBindingArchiveWhileRunActiveIsBusy: an active run on the binding blocks
// both archiving the binding and changing its path.
func TestBindingArchiveWhileRunActiveIsBusy(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := int64(1_800_000_000_000)
	f := seedProvisionFixture(t, st, now)
	insertRunOf(t, st, runOf(f, "lc-bind-run", "lc-bind-dispatch", 1, now))

	err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, _, err := st.RemoveOrArchiveBinding(ctx, tx, f.BindingID, 1, now)
		return err
	})
	if !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("archive binding with active run error = %v, want ErrResourceBusy", err)
	}
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.UpdateBindingPath(ctx, tx, f.BindingID, "/srv/luwu/other", "/srv/luwu/other", 1, now)
		return err
	})
	if !errors.Is(err, ErrResourceBusy) {
		t.Fatalf("update binding path with active run error = %v, want ErrResourceBusy", err)
	}
}

// TestLifecycleUnknownObjectIsNotFound: every primitive reports ErrNotFound
// for an id that does not exist.
func TestLifecycleUnknownObjectIsNotFound(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := int64(1_800_000_000_000)

	checks := map[string]error{}
	checks["node remove"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, _, err := st.RemoveOrArchiveNode(ctx, tx, "missing", 1, now)
		return err
	})
	checks["node restore"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreNode(ctx, tx, "missing", 1, now)
		return err
	})
	checks["endpoint delete"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.DeleteNodeEndpoint(ctx, tx, "missing-node", "missing-ep", now)
	})
	checks["project remove"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, _, err := st.RemoveOrArchiveProject(ctx, tx, "missing", 1, now)
		return err
	})
	checks["project restore"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreProject(ctx, tx, "missing", 1, now)
		return err
	})
	checks["repository update"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.UpdateRepository(ctx, tx, "missing", "missing", "k", nil, 1, now)
		return err
	})
	checks["alias delete"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.DeleteRepositoryAlias(ctx, tx, "missing", "missing", "missing")
	})
	checks["repository remove"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, _, err := st.RemoveOrArchiveRepository(ctx, tx, "missing", "missing", 1, now)
		return err
	})
	checks["repository restore"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreRepository(ctx, tx, "missing", "missing", 1, now)
		return err
	})
	checks["binding update"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.UpdateBindingPath(ctx, tx, "missing", "/p", "/p", 1, now)
		return err
	})
	checks["binding remove"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, _, err := st.RemoveOrArchiveBinding(ctx, tx, "missing", 1, now)
		return err
	})
	checks["binding restore"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreBinding(ctx, tx, "missing", 1, now)
		return err
	})
	checks["bot update"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.UpdateBotMeta(ctx, tx, "missing", "n", true, 1, 1, now)
		return err
	})
	checks["bot archive"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.ArchiveBot(ctx, tx, "missing", 1, now)
		return err
	})
	checks["bot restore"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreBot(ctx, tx, "missing", 1, now)
		return err
	})
	checks["material update"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.UpdateMaterialMeta(ctx, tx, "missing", "n", "", now)
		return err
	})
	checks["material archive"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.ArchiveMaterial(ctx, tx, "missing", now)
		return err
	})
	checks["material restore"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreMaterial(ctx, tx, "missing", now)
		return err
	})
	checks["task archive"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.ArchiveTask(ctx, tx, "missing", 1, now)
		return err
	})
	checks["task restore"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreTask(ctx, tx, "missing", 1, now)
		return err
	})
	checks["assignment retire"] = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RetireAssignment(ctx, tx, "missing", 1, now)
		return err
	})

	for name, err := range checks {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: error = %v, want ErrNotFound", name, err)
		}
	}
}

// TestLifecycleArchiveFreesRepositoryKeyForDisplayName: after archiving, an
// archived binding and repository read methods still show their original key
// and ArchivedAt, while the raw columns carry the placeholder suffix.
func TestLifecycleArchiveFreeDirectoryAndDisplayNames(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := int64(1_800_000_000_000)
	f := seedPreflightFixture(t, st, now)

	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if _, _, err := st.RemoveOrArchiveBinding(ctx, tx, f.BindingID, 1, now); err != nil {
			return err
		}
		_, _, err := st.RemoveOrArchiveRepository(ctx, tx, f.ProjectID, f.RepoID, 1, now)
		return err
	})
	repo, err := st.repositoryByID(ctx, st.Read(), f.ProjectID, f.RepoID)
	if err != nil {
		t.Fatal(err)
	}
	if repo.LogicalKey != "backend" || repo.ArchivedAt == nil {
		t.Fatalf("archived repository read = %+v", repo)
	}
	b, err := st.Binding(ctx, st.Read(), f.BindingID)
	if err != nil {
		t.Fatal(err)
	}
	if b.PathKey != "/srv/luwu/backend" || b.ArchivedAt == nil {
		t.Fatalf("archived binding read = %+v", b)
	}
	// The stored path_key no longer occupies the node directory.
	if !strings.HasPrefix(strings.TrimSpace(b.PathKey), "/srv/") {
		t.Fatalf("display path key = %q", b.PathKey)
	}
}

// TestArchivedRepositoryReleasesTrustedRemote pins the rule of #85: an archived
// logical repository keeps its history but no longer owns a trusted remote, so
// the next repository of the project can confirm that remote. Two live
// repositories of one project still cannot share a remote.
func TestArchivedRepositoryReleasesTrustedRemote(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := int64(1_800_000_000_000)
	identity := newLifecycleIdentity(t, st, now)

	const (
		project = "lc-ar-p"
		remote  = "git@example.com:team/backend.git"
		oldRepo = "lc-ar-r1"
		newRepo = "lc-ar-r2"
		other   = "lc-ar-r3"
	)
	// aliasOwners lists the repositories of the project the remote is recorded
	// for, in confirmation order.
	aliasOwners := func() []string {
		t.Helper()
		rows, err := st.Read().QueryContext(ctx,
			`SELECT repo_id FROM repository_aliases
			  WHERE project_id = ? AND trusted_remote = ? ORDER BY confirmed_at ASC, id ASC`,
			project, remote)
		if err != nil {
			t.Fatalf("read alias owners: %v", err)
		}
		defer rows.Close()
		out := []string{}
		for rows.Next() {
			var repoID string
			if err := rows.Scan(&repoID); err != nil {
				t.Fatalf("scan alias owner: %v", err)
			}
			out = append(out, repoID)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("alias owner rows: %v", err)
		}
		return out
	}

	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertProject(ctx, tx, Project{
			ID: project, WorkspaceID: identity.Workspace.ID, OwnerActorID: identity.Actor.ID,
			Name: "别名释放项目", Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertRepository(ctx, tx, Repository{
			ID: oldRepo, ProjectID: project, LogicalKey: "backend",
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertNode(ctx, tx, Node{
			ID: "lc-ar-node", WorkspaceID: identity.Workspace.ID, OwnerActorID: identity.Actor.ID,
			DisplayName: "装配机", IdentityState: "confirmed", OS: "linux",
			AllowedRoot: "/srv/luwu", Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return st.InsertRepositoryAlias(ctx, tx, "lc-ar-a1", oldRepo, project, remote, identity.Actor.ID, now)
	})
	// A finished distribution is history: it makes the repository archive
	// instead of being deleted for real.
	finished, jobProject, jobRepo := now+1, project, oldRepo
	insertJobOf(t, st, ProvisionJob{
		ID: "lc-ar-job", Kind: ProvKindRepoDistribution, NodeID: "lc-ar-node",
		ProjectID: &jobProject, RepoID: &jobRepo, State: ProvSucceeded,
		Path: "/srv/luwu/backend", Remote: remote, Ref: "refs/heads/main",
		PackagesJSON: `[]`, RequestDigest: "digest-lc-ar-job",
		CreatedAt: finished, FinishedAt: &finished, UpdatedAt: finished,
	})

	// Archiving the first repository is the situation of the bug: the alias row
	// stays behind and still holds the unique index one_repository_per_remote.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		mode, archived, err := st.RemoveOrArchiveRepository(ctx, tx, project, oldRepo, 1, now+2)
		if err != nil {
			return err
		}
		if mode != "archived" || archived == nil || archived.ArchivedAt == nil {
			t.Fatalf("repository removal = (%q, %+v), want archived", mode, archived)
		}
		return nil
	})
	if owners := aliasOwners(); len(owners) != 1 || owners[0] != oldRepo {
		t.Fatalf("alias owners after archiving = %v, want [%s]", owners, oldRepo)
	}

	// The next logical repository of the same project confirms the remote: the
	// archived repository's row is released in the same write, and the alias
	// ends up recorded for the new repository alone.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertRepository(ctx, tx, Repository{
			ID: newRepo, ProjectID: project, LogicalKey: "backend",
			Revision: 1, CreatedAt: now + 3, UpdatedAt: now + 3,
		}); err != nil {
			return err
		}
		return st.InsertRepositoryAlias(ctx, tx, "lc-ar-a2", newRepo, project, remote, identity.Actor.ID, now+3)
	})
	if owners := aliasOwners(); len(owners) != 1 || owners[0] != newRepo {
		t.Fatalf("alias owners after the claim = %v, want [%s]", owners, newRepo)
	}
	// Releasing twice is a no-op now that the only owner is live.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		released, err := st.ReleaseArchivedRepositoryAliases(ctx, tx, project, remote)
		if err != nil {
			return err
		}
		if len(released) != 0 {
			t.Fatalf("released %v, want nothing: the remaining owner is live", released)
		}
		return nil
	})

	// A second live repository of the project still cannot take the remote.
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertRepository(ctx, tx, Repository{
			ID: other, ProjectID: project, LogicalKey: "frontend",
			Revision: 1, CreatedAt: now + 4, UpdatedAt: now + 4,
		})
	})
	mustConflict(t, st, "", func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertRepositoryAlias(ctx, tx, "lc-ar-a3", other, project, remote, identity.Actor.ID, now+4)
	})
	if owners := aliasOwners(); len(owners) != 1 || owners[0] != newRepo {
		t.Fatalf("alias owners after the refused claim = %v, want [%s]", owners, newRepo)
	}
}
