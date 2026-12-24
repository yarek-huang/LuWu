package control_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/app/control"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

func testConfig(dataDir string, sink io.Writer) control.Config {
	return control.Config{
		DataDir:        dataDir,
		CredentialSink: sink,
		SessionTTL:     time.Hour,
		IdleTTL:        time.Hour,
		TicketTTL:      time.Minute,
		BootstrapTTL:   time.Hour,
	}
}

// TestOpenOnEmptyDataDirectoryInitialisesWritable covers criterion 1's "空库
// 初始化": migrations run once, the personal identity exists and a credential
// is issued to the trusted terminal.
func TestOpenOnEmptyDataDirectoryInitialisesWritable(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	var cred strings.Builder

	ctrl, err := control.Open(ctx, testConfig(dir, &cred))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer ctrl.Close()

	inst := ctrl.Installation()
	if inst.Mode != sqlite.ModeActive {
		t.Errorf("fresh install mode = %q, want active", inst.Mode)
	}
	if inst.ID == "" {
		t.Error("fresh install has no installation id")
	}
	if ctrl.Identity().Actor.ID == "" || ctrl.Identity().Workspace.ID == "" {
		t.Error("personal actor and workspace were not created")
	}
	if ctrl.BootstrapCredential() == "" {
		t.Error("no bootstrap credential was issued")
	}
	if !strings.Contains(cred.String(), ctrl.BootstrapCredential()) {
		t.Error("the bootstrap credential was not written to the trusted terminal sink")
	}

	version, err := ctrl.Store().SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("schema version: %v", err)
	}
	if version < 1 {
		t.Errorf("schema version = %d, want >= 1", version)
	}

	// The identity is created exactly once, even across restarts.
	identity := ctrl.Identity()
	if err := ctrl.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	var cred2 strings.Builder
	reopened, err := control.Open(ctx, testConfig(dir, &cred2))
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	if reopened.RecoveredCopy() {
		t.Error("a normal restart was mistaken for a recovered copy")
	}
	if reopened.Installation().ID != inst.ID {
		t.Errorf("installation id changed across a restart: %s -> %s", inst.ID, reopened.Installation().ID)
	}
	if reopened.Installation().Mode != sqlite.ModeActive {
		t.Errorf("mode after restart = %q, want active", reopened.Installation().Mode)
	}
	if reopened.Identity().Actor.ID != identity.Actor.ID {
		t.Error("restart created a second personal actor")
	}
	if reopened.BootstrapCredential() == "" {
		t.Error("restart did not issue a bootstrap credential")
	}
}

// TestSecondOpenOnSameDataDirectoryIsRefused covers the single instance mutex.
func TestSecondOpenOnSameDataDirectoryIsRefused(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	first, err := control.Open(ctx, testConfig(dir, io.Discard))
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	defer first.Close()

	var second *control.Control
	second, err = control.Open(ctx, testConfig(dir, io.Discard))
	if err == nil {
		second.Close()
		t.Fatal("second control instance on the same data directory started")
	}
	if !errors.Is(err, sqlite.ErrDataDirLocked) {
		t.Fatalf("second open error = %v, want ErrDataDirLocked", err)
	}

	// After a clean shutdown the lock is free again.
	if err := first.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	third, err := control.Open(ctx, testConfig(dir, io.Discard))
	if err != nil {
		t.Fatalf("open after close: %v", err)
	}
	third.Close()

	// A different data directory is independent.
	other, err := control.Open(ctx, testConfig(t.TempDir(), io.Discard))
	if err != nil {
		t.Fatalf("open other directory: %v", err)
	}
	other.Close()
}

// TestIssueBootstrapTokenInvalidatesThePreviousOne keeps exactly one live
// credential at a time.
func TestIssueBootstrapTokenInvalidatesThePreviousOne(t *testing.T) {
	ctx := context.Background()
	ctrl, err := control.Open(ctx, testConfig(t.TempDir(), io.Discard))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer ctrl.Close()

	first := ctrl.BootstrapCredential()
	second, err := ctrl.IssueBootstrapToken(ctx)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if second == first {
		t.Fatal("the new credential equals the old one")
	}

	// Only the newest credential resolves.
	if _, err := ctrl.Store().BootstrapTokenByHash(ctx, ctrl.Store().Read(), sha(second)); err != nil {
		t.Errorf("new credential not stored: %v", err)
	}
	old, err := ctrl.Store().BootstrapTokenByHash(ctx, ctrl.Store().Read(), sha(first))
	if err != nil {
		t.Fatalf("old credential row vanished: %v", err)
	}
	now := time.Now().UTC().UnixMilli()
	if old.ExpiresAt > now {
		t.Error("the previous credential is still valid after a new one was issued")
	}
}

// TestRestoreTargetMustBeEmpty keeps a restore from clobbering a live database.
func TestRestoreTargetMustBeEmpty(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ctrl, err := control.Open(ctx, testConfig(dataDir, io.Discard))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := ctrl.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	outDir := filepath.Join(t.TempDir(), "backup")
	if _, err := control.CreateBackup(ctx, dataDir, outDir, control.Config{}); err != nil {
		t.Fatalf("backup: %v", err)
	}
	if _, err := control.Restore(ctx, outDir, dataDir, control.Config{}); !errors.Is(err, control.ErrTargetNotEmpty) {
		t.Fatalf("restore into an occupied data directory: err = %v, want ErrTargetNotEmpty", err)
	}
	if _, err := control.Restore(ctx, filepath.Join(t.TempDir(), "missing"), t.TempDir(), control.Config{}); err == nil {
		t.Error("restore from a directory without a backup succeeded")
	}
}

func sha(plain string) []byte {
	sum := sha256.Sum256([]byte(plain))
	return sum[:]
}
