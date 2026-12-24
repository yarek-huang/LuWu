package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

// preflightFixture is the smallest set of rows a snapshot and a preflight need:
// a project with one repository bound on one node, a bot with one version, a
// task with one code acceptance item and an assignment that uses them.
type preflightFixture struct {
	ProjectID    string
	RepoID       string
	NodeID       string
	BindingID    string
	MaterialID   string
	BotID        string
	BotVersionID string
	TaskID       string
	ItemID       string
	AssignmentID string
	ActorID      string
}

// seedPreflightFixture writes the rows through the public store API, so the
// fixture obeys every trigger the production path obeys.
func seedPreflightFixture(t *testing.T, st *Store, now int64) preflightFixture {
	t.Helper()
	ctx := context.Background()

	var identity Identity
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		identity, err = st.EnsurePersonalIdentity(ctx, tx, now)
		return err
	}); err != nil {
		t.Fatalf("identity: %v", err)
	}

	f := preflightFixture{
		ProjectID: "pf-project", RepoID: "pf-repo", NodeID: "pf-node", BindingID: "pf-binding",
		MaterialID: "pf-material", BotID: "pf-bot", BotVersionID: "pf-bot-v1",
		TaskID: "pf-task", ItemID: "pf-item", AssignmentID: "pf-assignment",
		ActorID: identity.Actor.ID,
	}
	digest := strings.Repeat("a", 64)
	head := strings.Repeat("b", 40)

	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertProject(ctx, tx, Project{
			ID: f.ProjectID, WorkspaceID: identity.Workspace.ID, OwnerActorID: identity.Actor.ID,
			Name: "预检项目", Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertRepository(ctx, tx, Repository{
			ID: f.RepoID, ProjectID: f.ProjectID, LogicalKey: "backend",
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertNode(ctx, tx, Node{
			ID: f.NodeID, WorkspaceID: identity.Workspace.ID, OwnerActorID: identity.Actor.ID,
			DisplayName: "构建机", IdentityState: "confirmed", OS: "linux",
			AllowedRoot: "/srv/luwu", Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertNodeEndpoint(ctx, tx, NodeEndpoint{
			ID: "pf-endpoint", NodeID: f.NodeID, ConnectionRef: "ssh:host-a",
			IdentityEvidenceRef: "host-key:SHA256:test", State: "verified",
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertBinding(ctx, tx, Binding{
			ID: f.BindingID, ProjectID: f.ProjectID, RepoID: f.RepoID, NodeID: f.NodeID,
			CanonicalPath: "/srv/luwu/backend", PathKey: "/srv/luwu/backend", State: "confirmed",
			ObservedHead: &head, Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertMaterial(ctx, tx, Material{
			ID: f.MaterialID, ProjectID: f.ProjectID, Scope: "project", Name: "约定",
			SourceRef: "docs/约定.md", Sensitivity: "normal", CurrentRevision: 1,
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertMaterialVersion(ctx, tx, MaterialVersion{
			ID: "pf-material-v1", MaterialID: f.MaterialID, ProjectID: f.ProjectID, Revision: 1,
			ContentDigest: digest, ByteSize: 12, BlobRef: "blob:pf-material-v1",
			Note: "初始版本", ConfirmedBy: identity.Actor.ID, CreatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertBot(ctx, tx, Bot{
			ID: f.BotID, ProjectID: f.ProjectID, Name: "后端 Bot", Enabled: true,
			MaxConcurrency: 2, Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertBotVersion(ctx, tx, BotVersion{
			ID: f.BotVersionID, BotID: f.BotID, ProjectID: f.ProjectID, Number: 1,
			ConfigJSON: `{"role":"backend"}`, ContentDigest: digest,
			CreatedBy: identity.Actor.ID, CreatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertBotVersionMaterial(ctx, tx, f.BotVersionID, f.ProjectID, f.MaterialID, true, 1); err != nil {
			return err
		}
		if err := st.SetBotCurrentVersion(ctx, tx, f.BotID, f.BotVersionID, now); err != nil {
			return err
		}
		if err := st.InsertTask(ctx, tx, Task{
			ID: f.TaskID, ProjectID: f.ProjectID, OwnerActorID: identity.Actor.ID,
			Title: "任务", Goal: "实现并通过验收", State: "in_progress",
			Revision: 1, ScopeRevision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertAcceptanceItem(ctx, tx, AcceptanceItem{
			ID: f.ItemID, TaskID: f.TaskID, StableKey: "test", CurrentRevision: 1, CreatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.InsertAcceptanceItemRevision(ctx, tx, AcceptanceItemRevision{
			ID: "pf-item-r1", ItemID: f.ItemID, TaskID: f.TaskID, Revision: 1,
			Text: "接口测试通过", Required: true, VerificationMethod: "automated_test",
			InputKind: "code", CreatedBy: identity.Actor.ID, CreatedAt: now,
		}); err != nil {
			return err
		}
		bindingID := f.BindingID
		return st.InsertAssignment(ctx, tx, Assignment{
			ID: f.AssignmentID, TaskID: f.TaskID, ProjectID: f.ProjectID, BotID: f.BotID,
			BindingID: &bindingID, Required: true, Goal: "实现后端登录接口",
			ExpectedDelivery: "登录接口和测试", Revision: 1, ReviewState: "none",
			CreatedAt: now, UpdatedAt: now,
		})
	}); err != nil {
		t.Fatalf("seed fixture: %v", err)
	}
	return f
}

// snapshotOf builds the snapshot and material rows of one preflight.
func snapshotOf(f preflightFixture, id string, now int64) (InputSnapshot, []SnapshotMaterial) {
	snap := InputSnapshot{
		ID: id, ProjectID: f.ProjectID, TaskID: f.TaskID, AssignmentID: f.AssignmentID,
		AssignmentRevision: 1, TaskRevision: 1, BotID: f.BotID, BotVersionID: f.BotVersionID,
		ConfigJSON: `{"role":"backend"}`, ManifestJSON: `{"materials":[]}`,
		RenderedDigest: strings.Repeat("c", 64), RenderedBytes: 128,
		BudgetJSON: `{"input_limit_bytes":8192}`, OmissionsJSON: `[]`, CreatedAt: now,
	}
	rows := []SnapshotMaterial{{
		ID: id + "-m1", SnapshotID: id, Ordinal: 1, SourceRef: "docs/约定.md", SourceRevision: 1,
		MaterialID: f.MaterialID, MaterialRevision: 1, ContentDigest: strings.Repeat("a", 64),
		BlobRef: "blob:pf-material-v1", ByteSize: 12, RenderedBytes: 12,
		Required: true, Sensitivity: "normal", Authorized: true, Included: true,
	}}
	return snap, rows
}

func preflightOf(f preflightFixture, id, snapshotID, verdict string, now, expiresAt int64) Preflight {
	bindingID := f.BindingID
	bindingRev := int64(1)
	nodeID := f.NodeID
	return Preflight{
		ID: id, ProjectID: f.ProjectID, TaskID: f.TaskID, AssignmentID: f.AssignmentID,
		AssignmentRevision: 1, TaskRevision: 1, BotID: f.BotID, BotVersionID: f.BotVersionID,
		BindingID: &bindingID, BindingRevision: &bindingRev, NodeID: &nodeID,
		SnapshotID: snapshotID, BaselineAlgorithm: "sha1", BaselineOID: strings.Repeat("b", 40),
		Verdict: verdict, PlanJSON: `{"verdict":"` + verdict + `"}`, PlanDigest: strings.Repeat("d", 64),
		ExpiresAt: expiresAt, CreatedBy: f.ActorID, CreatedAt: now,
	}
}

// TestSnapshotRowsAreAppendOnly pins the immutability of the input snapshot:
// the exact input the user confirmed can never be rewritten, so a later bot,
// material or assignment edit cannot change what was shown (§7.1).
func TestSnapshotRowsAreAppendOnly(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)

	now := st.NowMS()
	f := seedPreflightFixture(t, st, now)
	snap, rows := snapshotOf(f, "pf-snapshot", now)

	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertInputSnapshot(ctx, tx, snap, rows); err != nil {
			return err
		}
		return st.InsertPreflight(ctx, tx, preflightOf(f, "pf-1", snap.ID, "ready", now, now+300000))
	}); err != nil {
		t.Fatalf("insert snapshot and preflight: %v", err)
	}

	cases := []struct {
		name string
		sql  string
		want string
	}{
		{"snapshot config", `UPDATE input_snapshots SET config_json = '{}' WHERE id = 'pf-snapshot'`, "append only"},
		{"snapshot digest", `UPDATE input_snapshots SET rendered_digest = '` + strings.Repeat("e", 64) + `' WHERE id = 'pf-snapshot'`, "append only"},
		{"snapshot delete", `DELETE FROM input_snapshots WHERE id = 'pf-snapshot'`, "append only"},
		{"material row", `UPDATE context_materials SET authorized = 0 WHERE snapshot_id = 'pf-snapshot'`, "append only"},
		{"material bucket", `UPDATE context_materials SET omission_reason = 'budget' WHERE snapshot_id = 'pf-snapshot'`, "append only"},
		{"material delete", `DELETE FROM context_materials WHERE snapshot_id = 'pf-snapshot'`, "append only"},
		{"preflight plan", `UPDATE preflights SET plan_json = '{}' WHERE id = 'pf-1'`, "immutable"},
		{"preflight verdict", `UPDATE preflights SET verdict = 'blocked' WHERE id = 'pf-1'`, "immutable"},
		{"preflight digest", `UPDATE preflights SET plan_digest = '` + strings.Repeat("f", 64) + `' WHERE id = 'pf-1'`, "immutable"},
		{"preflight expiry", `UPDATE preflights SET expires_at = expires_at + 1 WHERE id = 'pf-1'`, "immutable"},
		{"preflight delete", `DELETE FROM preflights WHERE id = 'pf-1'`, "cannot be deleted"},
	}
	for _, c := range cases {
		err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, c.sql)
			return err
		})
		if err == nil {
			t.Fatalf("%s: %s succeeded; the row is not immutable", c.name, c.sql)
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error = %v, want it to mention %q", c.name, err, c.want)
		}
	}

	// Nothing above changed what was recorded.
	stored, err := st.InputSnapshot(ctx, st.read, "pf-snapshot")
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	if stored.ConfigJSON != snap.ConfigJSON || stored.RenderedDigest != snap.RenderedDigest {
		t.Errorf("snapshot changed: %+v", stored)
	}
	storedRows, err := st.SnapshotMaterials(ctx, st.read, "pf-snapshot")
	if err != nil {
		t.Fatalf("read snapshot materials: %v", err)
	}
	if len(storedRows) != 1 || !storedRows[0].Authorized || !storedRows[0].Included {
		t.Errorf("snapshot materials changed: %+v", storedRows)
	}
	// The snapshot keeps the material version it was assembled from even after
	// the material moved on.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertMaterialVersion(ctx, tx, MaterialVersion{
			ID: "pf-material-v2", MaterialID: f.MaterialID, ProjectID: f.ProjectID, Revision: 2,
			ContentDigest: strings.Repeat("1", 64), ByteSize: 20, BlobRef: "blob:pf-material-v2",
			Note: "更新", ConfirmedBy: f.ActorID, CreatedAt: now + 1,
		}); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE materials SET current_revision = 2, updated_at = ? WHERE id = ?`,
			now+1, f.MaterialID)
		return err
	}); err != nil {
		t.Fatalf("new material version: %v", err)
	}
	after, err := st.SnapshotMaterials(ctx, st.read, "pf-snapshot")
	if err != nil {
		t.Fatalf("read snapshot materials: %v", err)
	}
	if len(after) != 1 || after[0].MaterialRevision != 1 || after[0].ContentDigest != strings.Repeat("a", 64) {
		t.Errorf("the snapshot followed the material to a new version: %+v", after)
	}
}

// TestPreflightCredentialIsConsumedOnlyOnce pins the conditional update behind
// the single use credential: one consumed preflight can never authorise a
// second start, and an expired or blocked one can never authorise any (§4.2).
func TestPreflightCredentialIsConsumedOnlyOnce(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)

	now := st.NowMS()
	f := seedPreflightFixture(t, st, now)

	ready, expired, blocked := 0, 1, 2
	ids := []string{"pf-ready", "pf-expired", "pf-blocked"}
	verdicts := []string{"ready", "ready", "blocked"}
	expiries := []int64{now + 300000, now - 1, now + 300000}
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for i, id := range ids {
			snap, rows := snapshotOf(f, "snap-"+id, now)
			if err := st.InsertInputSnapshot(ctx, tx, snap, rows); err != nil {
				return err
			}
			record := preflightOf(f, id, snap.ID, verdicts[i], now, expiries[i])
			record.PlanDigest = strings.Repeat(string(rune('1'+i)), 64)
			if err := st.InsertPreflight(ctx, tx, record); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("insert preflights: %v", err)
	}

	consume := func(id, requestID string) error {
		return st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			return st.ConsumePreflight(ctx, tx, id, requestID, now)
		})
	}

	if err := consume(ids[ready], "req-1"); err != nil {
		t.Fatalf("first consumption: %v", err)
	}
	stored, err := st.Preflight(ctx, st.read, ids[ready])
	if err != nil {
		t.Fatalf("read consumed preflight: %v", err)
	}
	if stored.ConsumedByRequest == nil || *stored.ConsumedByRequest != "req-1" {
		t.Fatalf("consumed_by_request = %v, want req-1", stored.ConsumedByRequest)
	}

	// The same credential never authorises a second start, whatever the
	// request is called.
	if err := consume(ids[ready], "req-2"); !errors.Is(err, ErrConflict) {
		t.Errorf("second consumption error = %v, want ErrConflict", err)
	}
	stored, err = st.Preflight(ctx, st.read, ids[ready])
	if err != nil {
		t.Fatalf("read consumed preflight: %v", err)
	}
	if stored.ConsumedByRequest == nil || *stored.ConsumedByRequest != "req-1" {
		t.Errorf("a refused consumption rewrote consumed_by_request: %v", stored.ConsumedByRequest)
	}

	// A consumed row is frozen from then on.
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE preflights SET consumed_by_request = 'req-3' WHERE id = ?`, ids[ready])
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Errorf("rewriting a consumed preflight error = %v, want the immutable trigger", err)
	}

	// An expired credential and a blocked one cannot be consumed at all.
	for _, i := range []int{expired, blocked} {
		if err := consume(ids[i], "req-"+ids[i]); !errors.Is(err, ErrConflict) {
			t.Errorf("%s: consumption error = %v, want ErrConflict", ids[i], err)
		}
		after, err := st.Preflight(ctx, st.read, ids[i])
		if err != nil {
			t.Fatalf("read %s: %v", ids[i], err)
		}
		if after.ConsumedByRequest != nil {
			t.Errorf("%s: refused consumption still stamped %v", ids[i], *after.ConsumedByRequest)
		}
	}
}

// TestPreflightReferencesStayInsideOneProject pins the composite foreign keys
// around the snapshot and the credential: a preflight can never freeze a
// version the object it names does not own, and a material row can never name
// a material version that does not exist.
func TestPreflightReferencesStayInsideOneProject(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)

	now := st.NowMS()
	f := seedPreflightFixture(t, st, now)

	snap, rows := snapshotOf(f, "snap-cross", now)
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertInputSnapshot(ctx, tx, snap, rows)
	}); err != nil {
		t.Fatalf("valid snapshot: %v", err)
	}

	// A material row that names a version which does not exist is refused.
	badSnap := snap
	badSnap.ID = "snap-bad"
	badRows := append([]SnapshotMaterial(nil), rows...)
	badRows[0].ID = "snap-bad-m1"
	badRows[0].SnapshotID = badSnap.ID
	badRows[0].MaterialRevision = 9
	err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertInputSnapshot(ctx, tx, badSnap, badRows)
	})
	if err == nil {
		t.Fatal("a snapshot froze a material version that does not exist")
	}
	if !errors.Is(err, ErrConflict) {
		t.Errorf("frozen material error = %v, want ErrConflict", err)
	}

	// A second bot of the same project: a preflight of the first bot may not
	// name the second bot's version.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertBot(ctx, tx, Bot{
			ID: "pf-bot-2", ProjectID: f.ProjectID, Name: "另一个 Bot", Enabled: true,
			MaxConcurrency: 1, Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return st.InsertBotVersion(ctx, tx, BotVersion{
			ID: "pf-bot-2-v1", BotID: "pf-bot-2", ProjectID: f.ProjectID, Number: 1,
			ConfigJSON: `{"role":"review"}`, ContentDigest: strings.Repeat("a", 64),
			CreatedBy: f.ActorID, CreatedAt: now,
		})
	}); err != nil {
		t.Fatalf("second bot: %v", err)
	}

	wrong := preflightOf(f, "pf-wrong-bot", snap.ID, "ready", now, now+300000)
	wrong.BotVersionID = "pf-bot-2-v1"
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertPreflight(ctx, tx, wrong)
	})
	if err == nil {
		t.Fatal("a preflight named another bot's version")
	}
	if !errors.Is(err, ErrConflict) {
		t.Errorf("cross bot version error = %v, want ErrConflict", err)
	}

	// The matching pair is accepted, so the refusal above was about ownership
	// and not about the row shape.
	if err := st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertPreflight(ctx, tx, preflightOf(f, "pf-good", snap.ID, "ready", now, now+300000))
	}); err != nil {
		t.Fatalf("valid preflight rejected: %v", err)
	}
}
