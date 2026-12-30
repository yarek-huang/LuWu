package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

// archiveKeysHostKey is a syntactically valid ed25519 host key; nothing is ever
// dialled, only the pinned columns are checked.
const archiveKeysHostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"

// insertArchiveKeysNode writes one node with one entry point.
func insertArchiveKeysNode(t *testing.T, st *Store, ws, actor, id, connRef string, now int64) {
	t.Helper()
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		if err := st.InsertNode(ctx, tx, Node{
			ID: id, WorkspaceID: ws, OwnerActorID: actor, DisplayName: id,
			IdentityState: "confirmed", OS: "linux", AllowedRoot: "/srv/luwu",
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return st.InsertNodeEndpoint(ctx, tx, NodeEndpoint{
			ID: id + "-ep", NodeID: id, ConnectionRef: connRef,
			IdentityEvidenceRef: "host-key:SHA256:test", State: "verified",
			Revision: 1, CreatedAt: now, UpdatedAt: now,
		})
	})
}

// archiveKeysSnapshot gives a node the history that makes RemoveOrArchiveNode
// archive it instead of deleting it.
func archiveKeysSnapshot(t *testing.T, st *Store, nodeID, endpointID, connRef string, now int64) {
	t.Helper()
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertCapabilitySnapshot(ctx, tx, CapabilitySnapshot{
			ID: "snap-" + nodeID, NodeID: nodeID, EndpointID: &endpointID,
			ConnectionRef: connRef, ConnectionEpoch: "epoch-1",
			MethodsJSON: "[]", FeaturesJSON: "[]", ToolsJSON: "[]",
			MissingJSON: "[]", DegradationsJSON: "[]",
			Decision: "compatible", Result: "pass", Source: "node_observed",
			ObservedAt: now, RecordedAt: now,
		})
	})
}

// insertArchiveKeysProfile records the managed connection of a node.
func insertArchiveKeysProfile(t *testing.T, st *Store, nodeID, connRef, host string, port int, now int64) {
	t.Helper()
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionProfile(ctx, tx, ProvisionProfile{
			NodeID: nodeID, ConnectionRef: connRef, Host: host, Port: port, User: "luwu",
			CredentialRef: "key-1", HostKey: archiveKeysHostKey, AllowedRoot: "/srv/luwu",
			CreatedAt: now, UpdatedAt: now,
		})
	})
}

// archiveNode archives a node that has history.
func archiveNode(t *testing.T, st *Store, nodeID string, expectRev, now int64) {
	t.Helper()
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		mode, _, err := st.RemoveOrArchiveNode(ctx, tx, nodeID, expectRev, now)
		if err != nil {
			return err
		}
		if mode != "archived" {
			t.Fatalf("RemoveOrArchiveNode(%s) mode = %q, want archived", nodeID, mode)
		}
		return nil
	})
}

// TestArchivedNodeReleasesEndpointAddress is issue #87 (1): archiving a node
// frees the entry point addresses it held, so a new node can register the same
// address — while an address a live node holds still refuses a second one, and
// restoring an archived node whose address was taken is a conflict.
func TestArchivedNodeReleasesEndpointAddress(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := int64(1_800_000_000_000)
	identity := newLifecycleIdentity(t, st, now)
	ws, actor := identity.Workspace.ID, identity.Actor.ID
	const addr = "ssh:box.example:22"

	insertArchiveKeysNode(t, st, ws, actor, "ak-a", addr, now)
	archiveKeysSnapshot(t, st, "ak-a", "ak-a-ep", addr, now)
	archiveNode(t, st, "ak-a", 1, now+1)

	// The archived node still reports the address it was registered with …
	eps, err := st.ListNodeEndpoints(ctx, st.Read(), "ak-a")
	if err != nil {
		t.Fatalf("list archived node endpoints: %v", err)
	}
	if len(eps) != 1 || eps[0].ConnectionRef != addr {
		t.Fatalf("archived node endpoints = %+v, want the original address %q", eps, addr)
	}
	// … while the live column carries a placeholder that frees the unique index.
	var live, archived sql.NullString
	if err := st.Read().QueryRowContext(ctx,
		`SELECT connection_ref, archived_connection_ref FROM node_endpoints WHERE id = 'ak-a-ep'`).
		Scan(&live, &archived); err != nil {
		t.Fatalf("read archived endpoint row: %v", err)
	}
	if live.String == addr {
		t.Fatalf("archived endpoint still holds the live address %q", live.String)
	}
	if !archived.Valid || archived.String != addr {
		t.Fatalf("archived_connection_ref = %v, want %q", archived, addr)
	}

	// A new node can register the same address now.
	insertArchiveKeysNode(t, st, ws, actor, "ak-b", addr, now+2)
	// A third node trying it while ak-b holds it is still a conflict.
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertNodeEndpoint(ctx, tx, NodeEndpoint{
			ID: "ak-c-ep", NodeID: "ak-c", ConnectionRef: addr,
			State: "pending", Revision: 1, CreatedAt: now, UpdatedAt: now,
		})
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("insert endpoint for a taken address = %v, want ErrConflict", err)
	}

	// Restoring the archived node while another node holds the address is a
	// conflict that says which address and why.
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreNode(ctx, tx, "ak-a", 2, now+3)
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("restore with a taken address = %v, want ErrConflict", err)
	}
	if !strings.Contains(err.Error(), "连接地址 "+addr+" 已被另一个节点占用，不能恢复该节点") {
		t.Fatalf("restore conflict message = %q", err.Error())
	}
	// The refusal left the node archived and its endpoint released.
	if n, err := st.Node(ctx, st.Read(), "ak-a"); err != nil || n.ArchivedAt == nil {
		t.Fatalf("refused restore changed the node: %+v (err=%v)", n, err)
	}

	// A node whose address nobody took restores, address and all.
	insertArchiveKeysNode(t, st, ws, actor, "ak-free", "ssh:free.example:22", now+4)
	archiveKeysSnapshot(t, st, "ak-free", "ak-free-ep", "ssh:free.example:22", now+4)
	archiveNode(t, st, "ak-free", 1, now+5)
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		restored, err := st.RestoreNode(ctx, tx, "ak-free", 2, now+6)
		if err != nil {
			return err
		}
		if restored.ArchivedAt != nil {
			t.Fatalf("restored node still archived: %+v", restored)
		}
		return nil
	})
	eps, err = st.ListNodeEndpoints(ctx, st.Read(), "ak-free")
	if err != nil {
		t.Fatalf("list restored node endpoints: %v", err)
	}
	if len(eps) != 1 || eps[0].ConnectionRef != "ssh:free.example:22" {
		t.Fatalf("restored node endpoints = %+v, want the original address", eps)
	}
	if err := st.Read().QueryRowContext(ctx,
		`SELECT connection_ref, archived_connection_ref FROM node_endpoints WHERE id = 'ak-free-ep'`).
		Scan(&live, &archived); err != nil {
		t.Fatalf("read restored endpoint row: %v", err)
	}
	if live.String != "ssh:free.example:22" || archived.Valid {
		t.Fatalf("restored endpoint row = (%q, %v), want the address and no archive value", live.String, archived)
	}
	// The address is occupied again, so another node cannot take it.
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertNodeEndpoint(ctx, tx, NodeEndpoint{
			ID: "ak-take-ep", NodeID: "ak-a", ConnectionRef: "ssh:free.example:22",
			State: "pending", Revision: 1, CreatedAt: now, UpdatedAt: now,
		})
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("insert endpoint for a restored address = %v, want ErrConflict", err)
	}
}

// TestArchivedNodeReleasesManagedConnection is issue #87 (2): the managed
// connection of an archived node keeps its record but holds neither its
// connection reference nor its host and port any more.
func TestArchivedNodeReleasesManagedConnection(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, nil)
	migrate(t, st)
	now := int64(1_800_000_000_000)
	identity := newLifecycleIdentity(t, st, now)
	ws, actor := identity.Workspace.ID, identity.Actor.ID
	const addr = "ssh:managed.example:2222"

	insertArchiveKeysNode(t, st, ws, actor, "ak-p1", addr, now)
	archiveKeysSnapshot(t, st, "ak-p1", "ak-p1-ep", addr, now)
	insertArchiveKeysProfile(t, st, "ak-p1", addr, "managed.example", 2222, now)
	archiveNode(t, st, "ak-p1", 1, now+1)

	// The archived registration is still readable, with its archive mark …
	stored, err := st.ProvisionProfile(ctx, st.Read(), "ak-p1")
	if err != nil {
		t.Fatalf("read archived provision profile: %v", err)
	}
	if stored.ArchivedAt == nil {
		t.Fatalf("archived node's managed connection has no archived_at: %+v", stored)
	}
	// … and is still listed under its own node (the view contract is unchanged).
	all, err := st.ListProvisionProfiles(ctx, st.Read())
	if err != nil {
		t.Fatalf("list provision profiles: %v", err)
	}
	listed := false
	for _, p := range all {
		if p.NodeID == "ak-p1" {
			listed = p.ArchivedAt != nil
		}
	}
	if !listed {
		t.Fatalf("archived registration is missing or unmarked in ListProvisionProfiles: %+v", all)
	}

	// Another node can register the same connection reference: the unique index
	// is partial now.
	insertArchiveKeysNode(t, st, ws, actor, "ak-p2", "ssh:managed-2.example:2222", now+2)
	insertArchiveKeysProfile(t, st, "ak-p2", addr, "managed.example", 2222, now+2)
	// A third node cannot take it while the second one is live.
	insertArchiveKeysNode(t, st, ws, actor, "ak-p3", "ssh:managed-3.example:2222", now+3)
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionProfile(ctx, tx, ProvisionProfile{
			NodeID: "ak-p3", ConnectionRef: addr, Host: "managed.example", Port: 2222,
			User: "luwu", CredentialRef: "key-1", HostKey: archiveKeysHostKey,
			AllowedRoot: "/srv/luwu", CreatedAt: now, UpdatedAt: now,
		})
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("register a live duplicate connection reference = %v, want ErrConflict", err)
	}

	// Restoring the archived node while another live registration holds the
	// connection reference is refused.
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreNode(ctx, tx, "ak-p1", 2, now+4)
		return err
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("restore with a taken connection reference = %v, want ErrConflict", err)
	}
	if !strings.Contains(err.Error(), "不能恢复该节点") {
		t.Fatalf("restore conflict message = %q", err.Error())
	}

	// A managed connection whose host and port another node took is refused
	// too, even when the connection reference itself is free.
	insertArchiveKeysNode(t, st, ws, actor, "ak-p4", "ssh:managed-4.example:2230", now+5)
	archiveKeysSnapshot(t, st, "ak-p4", "ak-p4-ep", "ssh:managed-4.example:2230", now+5)
	insertArchiveKeysProfile(t, st, "ak-p4", "ssh:managed-4.example:2230", "box2.example", 2230, now+5)
	archiveNode(t, st, "ak-p4", 1, now+6)
	insertArchiveKeysNode(t, st, ws, actor, "ak-p5", "ssh:managed-5.example:2230", now+7)
	insertArchiveKeysProfile(t, st, "ak-p5", "ssh:managed-5.example:2230", "box2.example", 2230, now+7)
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreNode(ctx, tx, "ak-p4", 2, now+8)
		return err
	})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "主机 box2.example:2230") {
		t.Fatalf("restore with a taken host and port = %v, want ErrConflict naming the host", err)
	}

	// A registration nobody took restores and holds its keys again.
	insertArchiveKeysNode(t, st, ws, actor, "ak-p6", "ssh:free-managed.example:2240", now+9)
	archiveKeysSnapshot(t, st, "ak-p6", "ak-p6-ep", "ssh:free-managed.example:2240", now+9)
	insertArchiveKeysProfile(t, st, "ak-p6", "ssh:free-managed.example:2240", "free.example", 2240, now+9)
	archiveNode(t, st, "ak-p6", 1, now+10)
	mustWrite(t, st, func(ctx context.Context, tx *sql.Tx) error {
		_, err := st.RestoreNode(ctx, tx, "ak-p6", 2, now+11)
		return err
	})
	back, err := st.ProvisionProfile(ctx, st.Read(), "ak-p6")
	if err != nil {
		t.Fatalf("read restored provision profile: %v", err)
	}
	if back.ArchivedAt != nil {
		t.Fatalf("restored managed connection still archived: %+v", back)
	}
	// It holds its connection reference again: another node cannot take it.
	insertArchiveKeysNode(t, st, ws, actor, "ak-p7", "ssh:managed-7.example:2240", now+12)
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return st.InsertProvisionProfile(ctx, tx, ProvisionProfile{
			NodeID: "ak-p7", ConnectionRef: "ssh:free-managed.example:2240", Host: "free.example",
			Port: 2240, User: "luwu", CredentialRef: "key-1", HostKey: archiveKeysHostKey,
			AllowedRoot: "/srv/luwu", CreatedAt: now, UpdatedAt: now,
		})
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("register a restored connection reference = %v, want ErrConflict", err)
	}
	// The pinned trigger still freezes the machine behind a registration: the
	// archive mark is the only column an archive changed.
	err = st.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`UPDATE managed_node_profiles SET host = '10.9.9.9' WHERE node_id = 'ak-p1'`)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "pinned") {
		t.Fatalf("changing the host of a registration = %v, want the pinned trigger to refuse", err)
	}
}
