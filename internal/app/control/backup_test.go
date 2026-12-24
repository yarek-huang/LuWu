package control_test

import (
	"context"
	"database/sql"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/yarek-huang/LuWu/internal/app/control"
	"github.com/yarek-huang/LuWu/internal/backup"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
	"github.com/yarek-huang/LuWu/migrations"
)

// TestBackupAndRestoreAcceptALegacySchemaWithoutObjects keeps a backup of a
// database that predates the material and snapshot tables (schema 0001)
// usable: it references no objects, so it needs no blob store, verifies, and
// restores onto the current schema.
func TestBackupAndRestoreAcceptALegacySchemaWithoutObjects(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	legacySQL, err := fs.ReadFile(migrations.FS, "0001_control_entry.sql")
	if err != nil {
		t.Fatalf("read 0001 migration: %v", err)
	}
	store, err := sqlite.Open(sqlite.Config{Path: filepath.Join(dataDir, control.DatabaseFileName)})
	if err != nil {
		t.Fatalf("open legacy store: %v", err)
	}
	if _, err := store.MigrateFS(ctx, fstest.MapFS{
		"0001_control_entry.sql": &fstest.MapFile{Data: legacySQL},
	}); err != nil {
		t.Fatalf("migrate to 0001: %v", err)
	}
	// A legacy installation is an ordinary one: it has its identity row, it
	// just has none of the material or snapshot tables.
	if err := store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return store.InsertInstallation(ctx, tx, "legacy-install", sqlite.ModeActive, 1)
	}); err != nil {
		store.Close()
		t.Fatalf("insert legacy installation: %v", err)
	}

	outDir := filepath.Join(t.TempDir(), "backup")
	manifest, err := backup.Create(ctx, store, outDir, backup.Options{AppVersion: "test"})
	if err != nil {
		store.Close()
		t.Fatalf("backup a legacy database: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close legacy store: %v", err)
	}
	if manifest.SchemaVersion != 1 {
		t.Fatalf("manifest schema version = %d, want 1", manifest.SchemaVersion)
	}
	if len(manifest.Blobs) != 0 {
		t.Fatalf("a legacy database recorded %d objects: %v", len(manifest.Blobs), manifest.Blobs)
	}

	report, err := backup.Verify(ctx, outDir)
	if err != nil {
		t.Fatalf("verify a legacy backup: %v", err)
	}
	if report.Blobs != 0 {
		t.Fatalf("verify checked %d objects, want 0", report.Blobs)
	}

	target := t.TempDir()
	result, err := control.Restore(ctx, outDir, target, control.Config{})
	if err != nil {
		t.Fatalf("restore a legacy backup: %v", err)
	}
	if result.Blobs != 0 {
		t.Fatalf("restore wrote %d objects, want 0", result.Blobs)
	}
	if _, err := os.Stat(filepath.Join(target, "blobs")); !os.IsNotExist(err) {
		t.Fatalf("a restore with no objects created a blob directory: %v", err)
	}

	// The restored copy is brought up to the current schema.
	restored, err := sqlite.Open(sqlite.Config{Path: filepath.Join(target, control.DatabaseFileName)})
	if err != nil {
		t.Fatalf("open restored store: %v", err)
	}
	defer restored.Close()
	version, err := restored.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("schema version: %v", err)
	}
	if version < 2 {
		t.Fatalf("restored schema version = %d, want the current schema", version)
	}

	// It is also a working control data directory.
	ctrl, err := control.Open(ctx, testConfig(target, io.Discard))
	if err != nil {
		t.Fatalf("open restored control: %v", err)
	}
	ctrl.Close()
}
