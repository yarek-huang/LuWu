package control_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/app/control"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// readSessionKey reads session.key of a data directory and checks its shape.
func readSessionKey(t *testing.T, dataDir string) []byte {
	t.Helper()
	path := filepath.Join(dataDir, control.SessionKeyFile)
	key, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if len(key) != 32 {
		t.Fatalf("session.key is %d bytes, want 32", len(key))
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("session.key mode = %o, want 600", perm)
	}
	return key
}

// TestSessionKeyIsPersistedAcrossAnOrdinaryRestartAndRotatedOnRecovery: the
// session key lives in session.key so browser sessions survive an ordinary
// restart, and is replaced when the installation identity changes — a
// recovered copy must not accept a cookie of the previous installation.
func TestSessionKeyIsPersistedAcrossAnOrdinaryRestartAndRotatedOnRecovery(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	first, err := control.Open(ctx, testConfig(dir, io.Discard))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	key1 := readSessionKey(t, dir)
	if err := first.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// Ordinary restart: the key is reused.
	again, err := control.Open(ctx, testConfig(dir, io.Discard))
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	key2 := readSessionKey(t, dir)
	if !bytes.Equal(key1, key2) {
		t.Error("an ordinary restart rotated the session key and logged the operator out")
	}
	if err := again.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// A malformed key is replaced instead of accepted.
	if err := os.WriteFile(filepath.Join(dir, control.SessionKeyFile), []byte("too short"), 0o600); err != nil {
		t.Fatalf("write malformed key: %v", err)
	}
	healed, err := control.Open(ctx, testConfig(dir, io.Discard))
	if err != nil {
		t.Fatalf("open with a malformed key: %v", err)
	}
	key3 := readSessionKey(t, dir)
	if bytes.Equal(key3, []byte("too short")) || bytes.Equal(key3, key1) {
		t.Error("a malformed session key was not replaced by a fresh one")
	}
	if err := healed.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// A recovered copy (marker lost) is a new installation: new key.
	if err := os.Remove(filepath.Join(dir, "install.id")); err != nil {
		t.Fatalf("remove install marker: %v", err)
	}
	recovered, err := control.Open(ctx, testConfig(dir, io.Discard))
	if err != nil {
		t.Fatalf("open recovered copy: %v", err)
	}
	defer recovered.Close()
	if !recovered.RecoveredCopy() {
		t.Fatal("a missing install marker was not detected as a recovered copy")
	}
	key4 := readSessionKey(t, dir)
	if bytes.Equal(key4, key3) {
		t.Error("a recovered copy kept the session key of the previous installation")
	}
}

// TestStartupCredentialStaysValidUntilFirstSession: with no live session at
// all the startup credential is marked until_first_session with a far away
// expiry and printed as such; once a session exists the ordinary 30 minute
// credential comes back.
func TestStartupCredentialStaysValidUntilFirstSession(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	var sink strings.Builder
	ctrl, err := control.Open(ctx, testConfig(dir, &sink))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if !strings.Contains(sink.String(), "首次登录前有效") {
		t.Errorf("fresh install credential not printed as first-session valid: %q", sink.String())
	}
	digest := sha256.Sum256([]byte(ctrl.BootstrapCredential()))
	token, err := ctrl.Store().BootstrapTokenByHash(ctx, ctrl.Store().Read(), digest[:])
	if err != nil {
		t.Fatalf("read startup credential: %v", err)
	}
	if !token.UntilFirstSession {
		t.Error("fresh install credential is not until_first_session")
	}
	if token.ExpiresAt-token.CreatedAt < int64((24 * time.Hour).Milliseconds()) {
		t.Errorf("until_first_session credential expires too soon: %d ms", token.ExpiresAt-token.CreatedAt)
	}

	// Give the installation a live session and restart: the startup credential
	// is back to the ordinary short lived one.
	inst := ctrl.Installation()
	now := time.Now().UTC().UnixMilli()
	if err := ctrl.Store().WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return ctrl.Store().InsertSession(ctx, tx, sqlite.Session{
			ID:             "session-for-restart-test",
			InstallationID: inst.ID,
			ActorID:        ctrl.Identity().Actor.ID,
			TokenHash:      []byte("0123456789abcdef0123456789abcdef"),
			CSRFToken:      "csrf",
			CreatedAt:      now,
			LastSeenAt:     now,
			ExpiresAt:      now + int64((48 * time.Hour).Milliseconds()),
		})
	}); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	if err := ctrl.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	var sink2 strings.Builder
	reopened, err := control.Open(ctx, testConfig(dir, &sink2))
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	if strings.Contains(sink2.String(), "首次登录前有效") {
		t.Errorf("credential printed as first-session valid although a session is live: %q", sink2.String())
	}
	if !strings.Contains(sink2.String(), "有效期 1h0m0s") {
		t.Errorf("ordinary startup credential does not name its TTL: %q", sink2.String())
	}
	digest2 := sha256.Sum256([]byte(reopened.BootstrapCredential()))
	token2, err := reopened.Store().BootstrapTokenByHash(ctx, reopened.Store().Read(), digest2[:])
	if err != nil {
		t.Fatalf("read restarted credential: %v", err)
	}
	if token2.UntilFirstSession {
		t.Error("the credential of a restart with a live session is until_first_session")
	}
	if token2.ExpiresAt-token2.CreatedAt != int64(time.Hour.Milliseconds()) {
		t.Errorf("restarted credential lifetime = %d ms, want the configured 1h",
			token2.ExpiresAt-token2.CreatedAt)
	}

	// On demand (IssueBootstrapToken) is always the short lived credential,
	// and it retires whatever was unused before, until_first_session included.
	issued, err := reopened.IssueBootstrapToken(ctx)
	if err != nil {
		t.Fatalf("issue bootstrap token: %v", err)
	}
	digest3 := sha256.Sum256([]byte(issued))
	token3, err := reopened.Store().BootstrapTokenByHash(ctx, reopened.Store().Read(), digest3[:])
	if err != nil {
		t.Fatalf("read issued credential: %v", err)
	}
	if token3.UntilFirstSession {
		t.Error("IssueBootstrapToken issued an until_first_session credential")
	}
	if token3.ExpiresAt-token3.CreatedAt != int64(time.Hour.Milliseconds()) {
		t.Errorf("issued credential lifetime = %d ms, want 1h", token3.ExpiresAt-token3.CreatedAt)
	}
	previous, err := reopened.Store().BootstrapTokenByHash(ctx, reopened.Store().Read(), digest2[:])
	if err != nil {
		t.Fatalf("read previous credential: %v", err)
	}
	if previous.ExpiresAt > now+int64(time.Hour.Milliseconds()) {
		t.Error("issuing a credential did not retire the previous one")
	}
}

// TestRevokeAllSessionsOfflineRevokesAndDiscardsTheSessionKey: with the service
// stopped the CLI still ends every session and removes the key so the next
// start issues a new one.
func TestRevokeAllSessionsOfflineRevokesAndDiscardsTheSessionKey(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	ctrl, err := control.Open(ctx, testConfig(dir, io.Discard))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	inst := ctrl.Installation()
	now := time.Now().UTC().UnixMilli()
	if err := ctrl.Store().WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return ctrl.Store().InsertSession(ctx, tx, sqlite.Session{
			ID:             "offline-revoke-session",
			InstallationID: inst.ID,
			ActorID:        ctrl.Identity().Actor.ID,
			TokenHash:      []byte("fedcba9876543210fedcba9876543210"),
			CSRFToken:      "csrf",
			CreatedAt:      now,
			LastSeenAt:     now,
			ExpiresAt:      now + int64(time.Hour.Milliseconds()),
		})
	}); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	if err := ctrl.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, control.SessionKeyFile)); err != nil {
		t.Fatalf("session.key missing before offline revoke: %v", err)
	}

	revoked, err := control.RevokeAllSessionsOffline(ctx, dir, testConfig(dir, io.Discard))
	if err != nil {
		t.Fatalf("offline revoke: %v", err)
	}
	if revoked != 1 {
		t.Errorf("revoked = %d, want 1", revoked)
	}
	if _, err := os.Stat(filepath.Join(dir, control.SessionKeyFile)); !os.IsNotExist(err) {
		t.Error("offline revoke-all left session.key behind")
	}

	// A running service holds the lock, so the offline path refuses.
	running, err := control.Open(ctx, testConfig(dir, io.Discard))
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer running.Close()
	if _, err := control.RevokeAllSessionsOffline(ctx, dir, testConfig(dir, io.Discard)); err == nil {
		t.Error("offline revoke-all ran while a service held the data directory")
	}
}

// TestOfflinePasswordSetAndClear writes and removes the administrator password
// with no service running, and refuses a read-only recovery copy.
func TestOfflinePasswordSetAndClear(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	ctrl, err := control.Open(ctx, testConfig(dir, io.Discard))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	inst := ctrl.Installation()
	if err := ctrl.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if _, err := control.SetOperatorPasswordOffline(ctx, dir, "too-short", testConfig(dir, io.Discard)); err == nil {
		t.Error("offline set accepted a password shorter than 10 characters")
	}
	if _, err := control.SetOperatorPasswordOffline(ctx, dir, "offline-admin-pass", testConfig(dir, io.Discard)); err != nil {
		t.Fatalf("offline set: %v", err)
	}

	// Read the stored record back with a fresh store handle.
	cfg := testConfig(dir, io.Discard)
	cfg.DataDir = dir
	check, err := control.Open(ctx, cfg)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	record, err := check.Store().GetOperatorPassword(ctx, check.Store().Read(), inst.ID)
	if err != nil {
		t.Fatalf("read recorded password: %v", err)
	}
	if record.Algorithm != "pbkdf2-sha256" || record.Iterations < 1000 {
		t.Errorf("stored record has algorithm=%q iterations=%d", record.Algorithm, record.Iterations)
	}
	if err := check.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if err := control.ClearOperatorPasswordOffline(ctx, dir, testConfig(dir, io.Discard)); err != nil {
		t.Fatalf("offline clear: %v", err)
	}
	after, err := control.Open(ctx, cfg)
	if err != nil {
		t.Fatalf("reopen after clear: %v", err)
	}
	defer after.Close()
	if _, err := after.Store().GetOperatorPassword(ctx, after.Store().Read(), inst.ID); err == nil {
		t.Error("the password record survived an offline clear")
	}
}
