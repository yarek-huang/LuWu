package httpapi_test

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/yarek-huang/LuWu/internal/app/control"
	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/httpapi"
)

// localAdminHeaders presents the shared secret of the loopback admin channel.
func localAdminHeaders() map[string]string {
	return map[string]string{httpapi.LocalAdminHeader: testAdminSecret}
}

// TestLocalAdminChannelRequiresTheSecret: without the secret — or with no
// secret configured at all — every local-admin route refuses exactly alike.
func TestLocalAdminChannelRequiresTheSecret(t *testing.T) {
	h := newHarness(t, nil)

	paths := map[string]string{
		"bootstrap":  "/api/v1/local-admin/bootstrap",
		"revoke-all": "/api/v1/local-admin/sessions/revoke-all",
		"password":   "/api/v1/local-admin/password",
	}
	csrf := h.mustBootstrap()
	for name, path := range paths {
		body := map[string]string{"action": "clear"}
		if name == "bootstrap" || name == "revoke-all" {
			body = nil
		}
		// No header at all.
		resp := h.do(http.MethodPost, path, body, nil)
		if resp.status != http.StatusUnauthorized || resp.errorCode() != httpapi.CodeLocalAdminRejected {
			t.Errorf("%s without a secret: status=%d code=%q", name, resp.status, resp.errorCode())
		}
		// A wrong secret.
		resp = h.do(http.MethodPost, path, body, map[string]string{httpapi.LocalAdminHeader: "not-the-secret"})
		if resp.status != http.StatusUnauthorized || resp.errorCode() != httpapi.CodeLocalAdminRejected {
			t.Errorf("%s with a wrong secret: status=%d code=%q", name, resp.status, resp.errorCode())
		}
		// A browser session plus a valid CSRF token is still not the secret.
		resp = h.do(http.MethodPost, path, body, h.writeHeaders(csrf, ""))
		if resp.status != http.StatusUnauthorized || resp.errorCode() != httpapi.CodeLocalAdminRejected {
			t.Errorf("%s with a browser session only: status=%d code=%q", name, resp.status, resp.errorCode())
		}
	}

	// A service started without a secret refuses even a caller that guesses
	// nothing: the channel does not exist then.
	closed := newHarness(t, func(c *controlConfig) { c.LocalAdminSecret = "" })
	resp := closed.do(http.MethodPost, "/api/v1/local-admin/bootstrap", nil, localAdminHeaders())
	if resp.status != http.StatusUnauthorized || resp.errorCode() != httpapi.CodeLocalAdminRejected {
		t.Fatalf("unconfigured local admin channel answered: status=%d code=%q", resp.status, resp.errorCode())
	}
}

// TestLocalAdminBootstrapIssuesAFreshCredential: the running service mints a
// short lived single use credential on demand, without a restart, and retires
// the previous unused one.
func TestLocalAdminBootstrapIssuesAFreshCredential(t *testing.T) {
	h := newHarness(t, nil)

	resp := h.do(http.MethodPost, "/api/v1/local-admin/bootstrap", nil, localAdminHeaders())
	if resp.status != http.StatusOK {
		t.Fatalf("local-admin bootstrap: status=%d body=%s", resp.status, resp.body)
	}
	token, _ := resp.data()["token"].(string)
	if token == "" {
		t.Fatalf("local-admin bootstrap returned no token: %s", resp.body)
	}
	expiresAt, _ := resp.data()["expires_at"].(float64)
	now := h.clock.Now().UTC().UnixMilli()
	if want := h.cfg.BootstrapTTL.Milliseconds(); int64(expiresAt)-now != want {
		t.Errorf("expires_at - now = %d ms, want %d", int64(expiresAt)-now, want)
	}

	// The credential opens a session from a browser that has no cookie.
	if opened, csrf := h.bootstrap(token); opened.status != http.StatusOK || csrf == "" {
		t.Fatalf("bootstrap with the issued credential: status=%d body=%s", opened.status, opened.body)
	}

	// Asking again retires the previous unused credential: only one is live.
	first := h.do(http.MethodPost, "/api/v1/local-admin/bootstrap", nil, localAdminHeaders())
	firstToken, _ := first.data()["token"].(string)
	second := h.do(http.MethodPost, "/api/v1/local-admin/bootstrap", nil, localAdminHeaders())
	secondToken, _ := second.data()["token"].(string)
	if firstToken == "" || secondToken == "" || firstToken == secondToken {
		t.Fatalf("two issuances: %q / %q", firstToken, secondToken)
	}
	if stale, _ := h.bootstrap(firstToken); stale.status != http.StatusUnauthorized {
		t.Errorf("the earlier credential still works: status=%d", stale.status)
	}
	if fresh, _ := h.bootstrap(secondToken); fresh.status != http.StatusOK {
		t.Errorf("the newest credential does not work: status=%d body=%s", fresh.status, fresh.body)
	}

	// The audit records the issuance without the credential itself.
	records, err := h.ctrl.Store().AuditEvents(context.Background(), h.ctrl.Store().Read(),
		audit.ActionSessionBootstrapIssue, 50)
	if err != nil {
		t.Fatalf("read audit events: %v", err)
	}
	if len(records) < 3 {
		t.Fatalf("audit has %d session.bootstrap_issue records, want at least 3", len(records))
	}
	for _, rec := range records {
		for _, secret := range []string{firstToken, secondToken, token} {
			if bytes.Contains([]byte(rec.Summary), []byte(secret)) {
				t.Errorf("audit summary leaks a bootstrap credential: %s", rec.Summary)
			}
		}
	}
	if bytes.Contains([]byte(h.logBuf.String()), []byte(secondToken)) {
		t.Error("the log leaks a bootstrap credential")
	}
}

// TestLocalAdminRevokeAllKillsEverySessionAndRotatesTheKey: revoke-all ends
// every session and ticket, rotates session.key on disk, and leaves the old
// cookie worthless immediately — even one issued by this same process.
func TestLocalAdminRevokeAllKillsEverySessionAndRotatesTheKey(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	cookie := h.currentCookie()
	ticket := h.issueTicket(csrf)
	paired := h.newSession(t)

	keyBefore, err := os.ReadFile(filepath.Join(h.dataDir, control.SessionKeyFile))
	if err != nil {
		t.Fatalf("read session key: %v", err)
	}
	if len(keyBefore) != 32 {
		t.Fatalf("session.key is %d bytes, want 32", len(keyBefore))
	}
	if info, err := os.Stat(filepath.Join(h.dataDir, control.SessionKeyFile)); err != nil {
		t.Fatalf("stat session key: %v", err)
	} else if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("session.key mode = %o, want 600", perm)
	}

	resp := h.do(http.MethodPost, "/api/v1/local-admin/sessions/revoke-all", nil, localAdminHeaders())
	if resp.status != http.StatusOK {
		t.Fatalf("revoke-all: status=%d body=%s", resp.status, resp.body)
	}
	if got, _ := resp.data()["revoked_sessions"].(float64); int(got) < 2 {
		t.Errorf("revoked_sessions = %v, want at least 2", resp.data()["revoked_sessions"])
	}

	keyAfter, err := os.ReadFile(filepath.Join(h.dataDir, control.SessionKeyFile))
	if err != nil {
		t.Fatalf("read session key after revoke-all: %v", err)
	}
	if bytes.Equal(keyBefore, keyAfter) || len(keyAfter) != 32 {
		t.Error("revoke-all did not rotate session.key")
	}

	// The cookies and the ticket of both sessions are dead.
	for name, value := range map[string]string{"original": cookie, "paired": paired.cookie} {
		stale := h.do(http.MethodGet, "/api/v1/session", nil,
			map[string]string{"Cookie": httpapi.CookieName + "=" + value})
		if stale.status != http.StatusUnauthorized {
			t.Errorf("%s cookie after revoke-all: status=%d want 401", name, stale.status)
		}
	}
	if status, _ := h.dialEventsWS(ticket); status != http.StatusUnauthorized {
		t.Errorf("ticket after revoke-all: status=%d want 401", status)
	}

	// Unused bootstrap credentials are gone too, so a new one has to be asked
	// for over the same channel; it opens a fresh session.
	if stale, _ := h.bootstrap(h.bootCred); stale.status != http.StatusUnauthorized {
		t.Errorf("the startup credential survived revoke-all: status=%d", stale.status)
	}
	fresh := h.do(http.MethodPost, "/api/v1/local-admin/bootstrap", nil, localAdminHeaders())
	freshToken, _ := fresh.data()["token"].(string)
	if opened, _ := h.bootstrap(freshToken); opened.status != http.StatusOK {
		t.Fatalf("bootstrap after revoke-all: status=%d body=%s", opened.status, opened.body)
	}
}

// TestLocalAdminPasswordSetsAndClearsWithoutTheCurrentPassword: the server
// itself is the recovery path for a forgotten password.
func TestLocalAdminPasswordSetsAndClearsWithoutTheCurrentPassword(t *testing.T) {
	h := newHarness(t, nil)
	const password = "local-admin-set-pass"

	short := h.do(http.MethodPost, "/api/v1/local-admin/password",
		map[string]string{"action": "set", "password": "short"},
		map[string]string{httpapi.LocalAdminHeader: testAdminSecret, "Content-Type": "application/json"})
	if short.status != http.StatusUnprocessableEntity || short.errorCode() != httpapi.CodeInvalidBody {
		t.Fatalf("short password: status=%d code=%q body=%s", short.status, short.errorCode(), short.body)
	}

	set := h.do(http.MethodPost, "/api/v1/local-admin/password",
		map[string]string{"action": "set", "password": password}, localAdminHeaders())
	if set.status != http.StatusOK {
		t.Fatalf("local-admin set password: status=%d body=%s", set.status, set.body)
	}
	if got, _ := set.data()["password_enabled"].(bool); !got {
		t.Errorf("set did not report password_enabled: %s", set.body)
	}
	if got, _ := h.do(http.MethodGet, "/api/v1/session/methods", nil, nil).data()["password_enabled"].(bool); !got {
		t.Error("methods does not report the password set over the admin channel")
	}
	if resp := h.passwordLogin(password); resp.status != http.StatusOK {
		t.Fatalf("login with the admin-set password: status=%d body=%s", resp.status, resp.body)
	}

	badAction := h.do(http.MethodPost, "/api/v1/local-admin/password",
		map[string]string{"action": "rotate", "password": password}, localAdminHeaders())
	if badAction.status != http.StatusUnprocessableEntity {
		t.Errorf("unknown action: status=%d body=%s", badAction.status, badAction.body)
	}

	clear := h.do(http.MethodPost, "/api/v1/local-admin/password",
		map[string]string{"action": "clear"}, localAdminHeaders())
	if clear.status != http.StatusOK {
		t.Fatalf("local-admin clear password: status=%d body=%s", clear.status, clear.body)
	}
	if got, _ := clear.data()["password_enabled"].(bool); got {
		t.Errorf("clear reported password_enabled=true: %s", clear.body)
	}
	if resp := h.passwordLogin(password); resp.status != http.StatusUnauthorized {
		t.Errorf("login after the password was cleared: status=%d", resp.status)
	}
}

// TestLocalAdminRefusesPasswordChangesOnARecoveryCopy: a copy is for
// inspection; it must not become a way in.
func TestLocalAdminRefusesPasswordChangesOnARecoveryCopy(t *testing.T) {
	h := newHarness(t, nil)
	h.mustBootstrap()
	_, target := h.backupAndRestore(t)
	restored := newHarnessAt(t, target, nil)

	set := restored.do(http.MethodPost, "/api/v1/local-admin/password",
		map[string]string{"action": "set", "password": "recovery-admin-pass"}, localAdminHeaders())
	if set.status != http.StatusForbidden || set.errorCode() != httpapi.CodeRecoveryReadOnly {
		t.Fatalf("local-admin password set on a recovery copy: status=%d code=%q body=%s",
			set.status, set.errorCode(), set.body)
	}
	clear := restored.do(http.MethodPost, "/api/v1/local-admin/password",
		map[string]string{"action": "clear"}, localAdminHeaders())
	if clear.status != http.StatusForbidden || clear.errorCode() != httpapi.CodeRecoveryReadOnly {
		t.Errorf("local-admin password clear on a recovery copy: status=%d code=%q", clear.status, clear.errorCode())
	}
	// Bootstrap and revoke-all still work there: the operator has to be able
	// to get in and inspect the copy.
	cred := restored.do(http.MethodPost, "/api/v1/local-admin/bootstrap", nil, localAdminHeaders())
	if cred.status != http.StatusOK {
		t.Errorf("local-admin bootstrap on a recovery copy: status=%d body=%s", cred.status, cred.body)
	}
	revoke := restored.do(http.MethodPost, "/api/v1/local-admin/sessions/revoke-all", nil, localAdminHeaders())
	if revoke.status != http.StatusOK {
		t.Errorf("local-admin revoke-all on a recovery copy: status=%d body=%s", revoke.status, revoke.body)
	}
}

// TestBackupCarriesNeitherTheSessionKeyNorTheAdminFile: a backup is luwu.db,
// blobs and the manifest — nothing that would let a restored copy take over
// sessions or the admin channel.
func TestBackupCarriesNeitherTheSessionKeyNorTheAdminFile(t *testing.T) {
	h := newHarness(t, nil)
	h.mustBootstrap()
	key, err := os.ReadFile(filepath.Join(h.dataDir, control.SessionKeyFile))
	if err != nil {
		t.Fatalf("read session key: %v", err)
	}
	// The admin file only exists while `luwu serve` runs; plant one so the
	// scan proves the backup does not copy it either.
	admin := []byte(`{"listen":"127.0.0.1:7777","secret":"admin-secret-not-to-back-up","pid":1}`)
	if err := os.WriteFile(filepath.Join(h.dataDir, control.AdminFileName), admin, 0o600); err != nil {
		t.Fatalf("write admin file: %v", err)
	}

	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := control.CreateBackup(context.Background(), h.dataDir, backupDir,
		control.Config{Now: h.clock.Now}); err != nil {
		t.Fatalf("create backup: %v", err)
	}
	assertDirectoryHasNoSecret(t, backupDir, string(key), "the session key in a backup")
	assertDirectoryHasNoSecret(t, backupDir, "admin-secret-not-to-back-up", "the admin secret in a backup")

	err = filepath.WalkDir(backupDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		base := filepath.Base(path)
		if base == control.SessionKeyFile || base == control.AdminFileName {
			t.Errorf("backup contains %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk backup: %v", err)
	}
}
