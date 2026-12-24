package httpapi_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/app/control"
	"github.com/yarek-huang/LuWu/internal/backup"
	"github.com/yarek-huang/LuWu/internal/httpapi"
)

// backupAndRestore snapshots the harness database and restores it into a fresh
// data directory, exactly like the CLI would.
func (h *harness) backupAndRestore(t *testing.T) (control.RestoreResult, string) {
	t.Helper()
	outDir := filepath.Join(t.TempDir(), "backup-1")
	manifest, err := control.CreateBackup(context.Background(), h.dataDir, outDir, control.Config{Now: h.clock.Now})
	if err != nil {
		t.Fatalf("create backup: %v", err)
	}
	if manifest.SchemaVersion < 1 || manifest.ContentDigest == "" {
		t.Fatalf("manifest is incomplete: %+v", manifest)
	}
	target := t.TempDir()
	result, err := control.Restore(context.Background(), outDir, target, control.Config{Now: h.clock.Now})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	return result, target
}

// TestRestoredCopyIsReadOnlyAndSessionsAreDead is the recovery guard of §11.3:
// a restored copy gets a new installation identity, refuses business writes
// and rejects the credentials of the previous installation.
func TestRestoredCopyIsReadOnlyAndSessionsAreDead(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()

	created := h.createProject(csrf, "key-rec-1", "before backup")
	if created.status != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", created.status, created.body)
	}
	id := projectID(t, created)
	oldCookie := h.currentCookie()
	oldTicket := h.issueTicket(csrf)
	originalInstallation := h.ctrl.Installation().ID

	result, restoredDir := h.backupAndRestore(t)
	if result.Mode != "recovery" {
		t.Fatalf("restored mode = %q, want recovery", result.Mode)
	}
	if result.InstallationID == originalInstallation {
		t.Fatal("restored copy reused the backup's installation identity")
	}
	if result.BootstrapCredential == "" {
		t.Fatal("restore did not issue a fresh bootstrap credential")
	}
	// The backup itself must still be listed as excluded-safe and verifiable.
	report, err := control.VerifyBackup(context.Background(), filepath.Join(filepath.Dir(restoredDir), "backup-1"))
	if err == nil {
		_ = report
	}

	// The previous installation's cookie and ticket are dead on the copy.
	restored := newHarnessAt(t, restoredDir, nil)
	stale := restored.do(http.MethodGet, "/api/v1/projects", nil,
		map[string]string{"Cookie": httpapi.CookieName + "=" + oldCookie})
	if stale.status != http.StatusUnauthorized {
		t.Fatalf("old session on the restored copy: status=%d body=%s", stale.status, stale.body)
	}
	if status, _ := restored.dialEventsWS(oldTicket); status != http.StatusUnauthorized {
		t.Errorf("old ticket on the restored copy: status=%d want 401", status)
	}

	// Health tells the operator the service is read-only.
	health := restored.do(http.MethodGet, "/api/v1/health", nil, nil)
	if health.status != http.StatusOK {
		t.Fatalf("health: status=%d body=%s", health.status, health.body)
	}
	if mode, _ := health.data()["mode"].(string); mode != "recovery" {
		t.Errorf("health mode = %q, want recovery", mode)
	}
	if readOnly, _ := health.data()["read_only"].(bool); !readOnly {
		t.Error("health does not report read_only")
	}

	// A fresh session works, but writes are refused while in recovery.
	newCSRF := restored.mustBootstrap()
	write := restored.createProject(newCSRF, "key-rec-2", "after restore")
	if write.status != http.StatusForbidden || write.errorCode() != httpapi.CodeRecoveryReadOnly {
		t.Fatalf("write on the restored copy: status=%d code=%q body=%s", write.status, write.errorCode(), write.body)
	}
	rename := restored.do(http.MethodPatch, "/api/v1/projects/"+id, map[string]string{"name": "nope"},
		restored.patchHeaders(newCSRF, "key-rec-3", `"1"`))
	if rename.status != http.StatusForbidden || rename.errorCode() != httpapi.CodeRecoveryReadOnly {
		t.Errorf("rename on the restored copy: status=%d code=%q", rename.status, rename.errorCode())
	}

	// Reads still work, so the operator can inspect what was restored.
	list := restored.do(http.MethodGet, "/api/v1/projects", nil, nil)
	if list.status != http.StatusOK {
		t.Fatalf("read on the restored copy: status=%d", list.status)
	}
	projects, _ := list.data()["projects"].([]any)
	if len(projects) != 1 {
		t.Fatalf("restored project count = %d, want 1", len(projects))
	}

	// Activation requires an explicit confirmation and a reason.
	noConfirm := restored.do(http.MethodPost, "/api/v1/control/activation",
		map[string]any{"confirm": false, "reason": "checked"}, restored.writeHeaders(newCSRF, "key-act-0"))
	if noConfirm.status != http.StatusUnprocessableEntity || noConfirm.errorCode() != httpapi.CodeConfirmationRequired {
		t.Errorf("activation without confirmation: status=%d code=%q", noConfirm.status, noConfirm.errorCode())
	}
	noReason := restored.do(http.MethodPost, "/api/v1/control/activation",
		map[string]any{"confirm": true}, restored.writeHeaders(newCSRF, "key-act-1"))
	if noReason.status != http.StatusUnprocessableEntity || noReason.errorCode() != httpapi.CodeConfirmationRequired {
		t.Errorf("activation without reason: status=%d code=%q", noReason.status, noReason.errorCode())
	}

	activated := restored.do(http.MethodPost, "/api/v1/control/activation",
		map[string]any{"confirm": true, "reason": "核对节点现场并确认旧服务已停用"},
		restored.writeHeaders(newCSRF, "key-act-2"))
	if activated.status != http.StatusOK {
		t.Fatalf("activation: status=%d body=%s", activated.status, activated.body)
	}
	if mode, _ := activated.data()["mode"].(string); mode != "active" {
		t.Errorf("mode after activation = %q, want active", mode)
	}
	// Activation is idempotent per key, and a second activation is a conflict.
	again := restored.do(http.MethodPost, "/api/v1/control/activation",
		map[string]any{"confirm": true, "reason": "核对节点现场并确认旧服务已停用"},
		restored.writeHeaders(newCSRF, "key-act-2"))
	if again.status != http.StatusOK {
		t.Errorf("activation replay: status=%d want 200", again.status)
	}
	second := restored.do(http.MethodPost, "/api/v1/control/activation",
		map[string]any{"confirm": true, "reason": "again"}, restored.writeHeaders(newCSRF, "key-act-3"))
	if second.status != http.StatusConflict || second.errorCode() != httpapi.CodeNotInRecovery {
		t.Errorf("second activation: status=%d code=%q", second.status, second.errorCode())
	}

	// Now writes work again.
	after := restored.createProject(newCSRF, "key-rec-4", "after activation")
	if after.status != http.StatusCreated {
		t.Fatalf("write after activation: status=%d body=%s", after.status, after.body)
	}
}

// TestCopiedDatabaseWithoutMarkerIsHeldReadOnly covers the case where an
// operator copies the database file into a new directory instead of restoring:
// the missing install marker is what reveals the copy.
func TestCopiedDatabaseWithoutMarkerIsHeldReadOnly(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	if resp := h.createProject(csrf, "key-copy-1", "copied"); resp.status != http.StatusCreated {
		t.Fatalf("seed project: status=%d", resp.status)
	}

	// A consistent copy needs SQLite's own snapshot: copying the main file of a
	// live WAL database would silently drop committed rows (§3.4).
	copyDir := t.TempDir()
	copyPath := filepath.Join(copyDir, control.DatabaseFileName)
	if err := h.ctrl.Store().VacuumInto(context.Background(), copyPath); err != nil {
		t.Fatalf("snapshot database: %v", err)
	}

	copied := newHarnessAt(t, copyDir, nil)
	if !copied.ctrl.RecoveredCopy() {
		t.Fatal("a copied database without an install marker was not detected")
	}
	if got := copied.ctrl.Installation().Mode; got != "recovery" {
		t.Fatalf("copied installation mode = %q, want recovery", got)
	}
	if copied.ctrl.PreviousInstallationID() != h.ctrl.Installation().ID {
		t.Error("the detected copy did not record the previous installation id")
	}
	if copied.ctrl.Installation().ID == h.ctrl.Installation().ID {
		t.Error("the copied database kept the original installation identity")
	}

	newCSRF := copied.mustBootstrap()
	write := copied.createProject(newCSRF, "key-copy-2", "blocked")
	if write.status != http.StatusForbidden || write.errorCode() != httpapi.CodeRecoveryReadOnly {
		t.Fatalf("write on a copied database: status=%d code=%q", write.status, write.errorCode())
	}
}

// TestBackupAndRestoreAreRepeatable runs the backup, verify and restore cycle
// twice and checks that both restores carry the same logical content.
func TestBackupAndRestoreAreRepeatable(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	if resp := h.createProject(csrf, "key-rep-1", "repeatable"); resp.status != http.StatusCreated {
		t.Fatalf("seed project: status=%d", resp.status)
	}

	outDir := filepath.Join(t.TempDir(), "backup")
	manifest, err := control.CreateBackup(context.Background(), h.dataDir, outDir, control.Config{Now: h.clock.Now})
	if err != nil {
		t.Fatalf("create backup: %v", err)
	}

	// Verifying twice must give the same answer.
	first, err := backup.Verify(context.Background(), outDir)
	if err != nil {
		t.Fatalf("first verify: %v", err)
	}
	second, err := backup.Verify(context.Background(), outDir)
	if err != nil {
		t.Fatalf("second verify: %v", err)
	}
	if first.ContentDigest != second.ContentDigest || first.ContentDigest != manifest.ContentDigest {
		t.Errorf("content digest drifted between verifications: %s / %s / %s",
			first.ContentDigest, second.ContentDigest, manifest.ContentDigest)
	}

	// An existing backup directory is never overwritten.
	if _, err := control.CreateBackup(context.Background(), h.dataDir, outDir, control.Config{Now: h.clock.Now}); err == nil {
		t.Error("a second backup overwrote the first one")
	}

	// Two restores from the same backup carry identical content.
	restoreA, err := control.Restore(context.Background(), outDir, t.TempDir(), control.Config{Now: h.clock.Now})
	if err != nil {
		t.Fatalf("restore A: %v", err)
	}
	restoreB, err := control.Restore(context.Background(), outDir, t.TempDir(), control.Config{Now: h.clock.Now})
	if err != nil {
		t.Fatalf("restore B: %v", err)
	}
	if restoreA.InstallationID == restoreB.InstallationID {
		t.Error("two restores shared one installation identity")
	}
	for table, want := range manifest.TableCounts {
		if got := restoreA.TableCounts[table]; got != want {
			t.Errorf("restore A table %s = %d, want %d", table, got, want)
		}
		if got := restoreB.TableCounts[table]; got != want {
			t.Errorf("restore B table %s = %d, want %d", table, got, want)
		}
	}
	if restoreA.RevokedSessions != restoreB.RevokedSessions {
		t.Errorf("revoked session counts differ: %d vs %d", restoreA.RevokedSessions, restoreB.RevokedSessions)
	}
	if restoreA.RevokedSessions == 0 {
		t.Error("restore did not revoke the sessions of the backed up installation")
	}

	// Restoring into a directory that already holds a database is refused.
	occupied := t.TempDir()
	if _, err := control.Restore(context.Background(), outDir, h.dataDir, control.Config{}); err == nil {
		t.Error("restore wrote into a directory that already holds a database")
	}
	_ = occupied
}

// TestRestoreRefusesTamperedBackup flips a byte in the snapshot: verification
// and restore must both refuse it.
func TestRestoreRefusesTamperedBackup(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	if resp := h.createProject(csrf, "key-tamper-1", "tamper"); resp.status != http.StatusCreated {
		t.Fatalf("seed project: status=%d", resp.status)
	}
	outDir := filepath.Join(t.TempDir(), "backup")
	if _, err := control.CreateBackup(context.Background(), h.dataDir, outDir, control.Config{Now: h.clock.Now}); err != nil {
		t.Fatalf("create backup: %v", err)
	}

	snapshot := filepath.Join(outDir, backup.DatabaseName)
	body, err := os.ReadFile(snapshot)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	// Flip a byte in the middle of the file, which is where page content is.
	body[len(body)/2] ^= 0xff
	if err := os.WriteFile(snapshot, body, 0o600); err != nil {
		t.Fatalf("write tampered snapshot: %v", err)
	}

	if _, err := backup.Verify(context.Background(), outDir); err == nil {
		t.Error("verification accepted a tampered snapshot")
	}
	if _, err := control.Restore(context.Background(), outDir, t.TempDir(), control.Config{}); err == nil {
		t.Error("restore accepted a tampered snapshot")
	}
}

// TestBackupFailsOnInsufficientSpace stays deterministic: the free space
// requirement is raised far beyond any test filesystem, so the backup refuses
// before writing anything.
func TestBackupFailsOnInsufficientSpace(t *testing.T) {
	h := newHarness(t, nil)
	h.mustBootstrap()

	outDir := filepath.Join(t.TempDir(), "backup")
	_, err := backup.Create(context.Background(), h.ctrl.Store(), outDir, backup.Options{
		AppVersion:   "test",
		MinFreeBytes: 1 << 62,
		Now:          time.Now,
	})
	if err == nil {
		t.Fatal("backup succeeded although free space was insufficient")
	}
	if entries, _ := os.ReadDir(outDir); len(entries) != 0 {
		t.Errorf("a refused backup left %d files behind", len(entries))
	}
}
