package httpapi_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/httpapi"
	"github.com/yarek-huang/LuWu/internal/operatorauth"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// sessionCookieFrom pulls the session cookie value out of a response.
func sessionCookieFrom(t *testing.T, resp response) string {
	t.Helper()
	for _, raw := range resp.header.Values("Set-Cookie") {
		head, _, _ := strings.Cut(raw, ";")
		if name, value, ok := strings.Cut(head, "="); ok && name == httpapi.CookieName {
			return value
		}
	}
	return ""
}

// passwordHeaders is the Origin header for an unauthenticated password call.
func (h *harness) passwordHeaders() http.Header {
	header := http.Header{}
	header.Set("Origin", h.origin)
	header.Set("Content-Type", "application/json")
	return header
}

// bareClient has no cookie jar: the caller sees exactly the cookie the server
// set, if any.
func bareClient() *http.Client { return &http.Client{Timeout: 10 * time.Second} }

// setPassword sets (or replaces) the administrator password through the real
// API as the logged in session.
func (h *harness) setPassword(csrf, current, next string) response {
	h.t.Helper()
	return h.do(http.MethodPut, "/api/v1/session/password",
		map[string]string{"current_password": current, "new_password": next},
		h.writeHeaders(csrf, ""))
}

// passwordLogin posts a password to the unauthenticated login endpoint with a
// client that keeps no cookies.
func (h *harness) passwordLogin(password string) response {
	h.t.Helper()
	body := `{"password":` + quoteJSON(password) + `}`
	return h.doHeaders(bareClient(), http.MethodPost, "/api/v1/session/password", body, h.passwordHeaders())
}

// quoteJSON is a tiny string encoder for the one value tests put in a body.
func quoteJSON(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// TestSessionMethodsReportsPasswordState covers the unauthenticated method
// probe the login screen asks before it has a session.
func TestSessionMethodsReportsPasswordState(t *testing.T) {
	h := newHarness(t, nil)

	resp := h.do(http.MethodGet, "/api/v1/session/methods", nil, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("methods: status=%d body=%s", resp.status, resp.body)
	}
	if got, _ := resp.data()["password_enabled"].(bool); got {
		t.Error("a fresh installation reports a password")
	}
	if got, _ := resp.data()["mode"].(string); got != "active" {
		t.Errorf("mode = %q, want active", got)
	}
	if got, _ := resp.data()["read_only"].(bool); got {
		t.Error("a fresh installation reports read_only")
	}

	csrf := h.mustBootstrap()
	if got, _ := h.do(http.MethodGet, "/api/v1/session", nil, nil).data()["password_enabled"].(bool); got {
		t.Error("session view reports a password before one was set")
	}
	set := h.setPassword(csrf, "", "correct horse battery")
	if set.status != http.StatusOK {
		t.Fatalf("set password: status=%d body=%s", set.status, set.body)
	}
	if got, _ := set.data()["password_enabled"].(bool); !got {
		t.Errorf("set password did not report password_enabled: %s", set.body)
	}
	if got, _ := set.data()["updated_at"].(float64); got <= 0 {
		t.Errorf("set password did not report updated_at: %s", set.body)
	}

	after := h.do(http.MethodGet, "/api/v1/session/methods", nil, nil)
	if got, _ := after.data()["password_enabled"].(bool); !got {
		t.Errorf("methods after setting a password: %s", after.body)
	}
	info := h.do(http.MethodGet, "/api/v1/session", nil, nil)
	if got, _ := info.data()["password_enabled"].(bool); !got {
		t.Errorf("session view after setting a password: %s", info.body)
	}
}

// TestPasswordLoginCreatesASessionAndClosesTheFirstSessionCredential covers the
// whole point of the optional password: a fresh installation whose startup
// credential is still open ("首次登录前有效") closes that door behind the
// first session, whichever way the session was opened.
func TestPasswordLoginCreatesASessionAndClosesTheFirstSessionCredential(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	const password = "correct horse battery"
	if set := h.setPassword(csrf, "", password); set.status != http.StatusOK {
		t.Fatalf("set password: status=%d body=%s", set.status, set.body)
	}
	if resp := h.do(http.MethodDelete, "/api/v1/session", nil, h.writeHeaders(csrf, "")); resp.status != http.StatusOK {
		t.Fatalf("logout: status=%d body=%s", resp.status, resp.body)
	}

	// An ordinary restart with no live session: the service prints a credential
	// that stays valid until the first session exists.
	if err := h.ctrl.Close(); err != nil {
		t.Fatalf("close control: %v", err)
	}
	restarted := newHarnessAt(t, h.dataDir, nil)
	if !strings.Contains(restarted.credBuf.String(), "首次登录前有效") {
		t.Fatalf("startup credential was not printed as first-session valid: %q", restarted.credBuf.String())
	}
	freshDigest := sha256.Sum256([]byte(restarted.bootCred))
	token, err := restarted.ctrl.Store().BootstrapTokenByHash(context.Background(),
		restarted.ctrl.Store().Read(), freshDigest[:])
	if err != nil {
		t.Fatalf("read startup credential: %v", err)
	}
	if !token.UntilFirstSession {
		t.Error("the startup credential of an installation with no session is not until_first_session")
	}
	if token.ExpiresAt-token.CreatedAt < int64((24 * time.Hour).Milliseconds()) {
		t.Errorf("the startup credential expires too soon: %d ms", token.ExpiresAt-token.CreatedAt)
	}

	login := restarted.passwordLogin(password)
	if login.status != http.StatusOK {
		t.Fatalf("password login: status=%d body=%s", login.status, login.body)
	}
	cookie := sessionCookieFrom(t, login)
	if cookie == "" {
		t.Fatal("password login set no session cookie")
	}
	setCookie := login.header.Get("Set-Cookie")
	for _, want := range []string{"HttpOnly", "SameSite=Strict", "Path=/"} {
		if !strings.Contains(setCookie, want) {
			t.Errorf("password login cookie missing %q: %s", want, setCookie)
		}
	}
	if got, _ := login.data()["password_enabled"].(bool); !got {
		t.Errorf("password login did not report password_enabled: %s", login.body)
	}
	if csrf, _ := login.data()["csrf_token"].(string); csrf == "" {
		t.Errorf("password login returned no CSRF token: %s", login.body)
	}

	// The session works.
	info := restarted.do(http.MethodGet, "/api/v1/session", nil,
		map[string]string{"Cookie": httpapi.CookieName + "=" + cookie})
	if info.status != http.StatusOK {
		t.Fatalf("session after password login: status=%d body=%s", info.status, info.body)
	}

	// The credential that was open until the first session is closed now.
	if resp, _ := restarted.bootstrap(restarted.bootCred); resp.status != http.StatusUnauthorized {
		t.Fatalf("first-session credential after password login: status=%d body=%s", resp.status, resp.body)
	}
	closed, err := restarted.ctrl.Store().BootstrapTokenByHash(context.Background(),
		restarted.ctrl.Store().Read(), freshDigest[:])
	if err != nil {
		t.Fatalf("read closed credential: %v", err)
	}
	if closed.ExpiresAt > restarted.clock.Now().UTC().UnixMilli() {
		t.Error("the first-session credential was not expired by the first password login")
	}
}

// TestPasswordLoginThrottlesGuessesButNeverBlocksBootstrap: five wrong guesses
// open a 60 second cooldown; inside it every password attempt answers 429 with
// retry_after_ms, while the bootstrap credential keeps working — the operator
// is never locked out by somebody else's guesses.
func TestPasswordLoginThrottlesGuessesButNeverBlocksBootstrap(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	const password = "correct horse battery"
	if set := h.setPassword(csrf, "", password); set.status != http.StatusOK {
		t.Fatalf("set password: status=%d body=%s", set.status, set.body)
	}

	for i := 0; i < 5; i++ {
		resp := h.passwordLogin("wrong-password-" + strings.Repeat("x", i))
		if resp.status != http.StatusUnauthorized || resp.errorCode() != httpapi.CodePasswordRejected {
			t.Fatalf("wrong guess %d: status=%d code=%q body=%s", i, resp.status, resp.errorCode(), resp.body)
		}
		if len(resp.header.Values("Set-Cookie")) != 0 {
			t.Fatalf("wrong guess %d set a cookie", i)
		}
	}

	limited := h.passwordLogin("another-wrong-one")
	if limited.status != http.StatusTooManyRequests || limited.errorCode() != httpapi.CodeRateLimited {
		t.Fatalf("throttled guess: status=%d code=%q body=%s", limited.status, limited.errorCode(), limited.body)
	}
	errObj, _ := limited.json["error"].(map[string]any)
	if retryable, _ := errObj["retryable"].(bool); !retryable {
		t.Errorf("429 is not marked retryable: %s", limited.body)
	}
	if got, _ := limited.errorField("retry_after_ms").(float64); got <= 0 {
		t.Errorf("429 carries no retry_after_ms: %s", limited.body)
	}
	// Even the right password waits out the cooldown.
	if cooling := h.passwordLogin(password); cooling.status != http.StatusTooManyRequests {
		t.Fatalf("correct password during cooldown: status=%d body=%s", cooling.status, cooling.body)
	}

	// The bootstrap credential is a different door: it still opens a session.
	credential, err := h.ctrl.IssueBootstrapToken(context.Background())
	if err != nil {
		t.Fatalf("issue bootstrap credential: %v", err)
	}
	if resp, csrfOut := h.bootstrap(credential); resp.status != http.StatusOK || csrfOut == "" {
		t.Fatalf("bootstrap during password cooldown: status=%d body=%s", resp.status, resp.body)
	}

	// After the cooldown the password works again and the failure streak is
	// cleared.
	h.clock.Advance(passwordCooldownForTest)
	ok := h.passwordLogin(password)
	if ok.status != http.StatusOK {
		t.Fatalf("password after cooldown: status=%d body=%s", ok.status, ok.body)
	}

	// A success wiped the window: four more failures do not throttle.
	for i := 0; i < 4; i++ {
		if resp := h.passwordLogin("nope-" + strings.Repeat("y", i)); resp.status != http.StatusUnauthorized {
			t.Fatalf("failure %d after a success: status=%d want 401", i, resp.status)
		}
	}
	if resp := h.passwordLogin(password); resp.status != http.StatusOK {
		t.Fatalf("fifth attempt after a success was throttled: status=%d body=%s", resp.status, resp.body)
	}
}

// passwordCooldownForTest is the 60 second cooldown of the password limiter,
// plus one second of margin.
const passwordCooldownForTest = 61 * time.Second

// TestPasswordSetValidatesSessionOriginCSRFAndLength covers the admission chain
// and the length rule of PUT /api/v1/session/password.
func TestPasswordSetValidatesSessionOriginCSRFAndLength(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()

	// No session: the guard refuses before looking at the body.
	header := h.passwordHeaders()
	header.Set(httpapi.CSRFHeader, csrf)
	noSession := h.doHeaders(bareClient(), http.MethodPut, "/api/v1/session/password",
		`{"current_password":"","new_password":"1234567890"}`, header)
	if noSession.status != http.StatusUnauthorized || noSession.errorCode() != httpapi.CodeUnauthenticated {
		t.Fatalf("set password without a session: status=%d code=%q", noSession.status, noSession.errorCode())
	}

	// Missing Origin.
	noOrigin := h.do(http.MethodPut, "/api/v1/session/password",
		map[string]string{"current_password": "", "new_password": "1234567890"},
		map[string]string{httpapi.CSRFHeader: csrf})
	if noOrigin.status != http.StatusForbidden || noOrigin.errorCode() != httpapi.CodeOriginRequired {
		t.Fatalf("set password without Origin: status=%d code=%q", noOrigin.status, noOrigin.errorCode())
	}
	// Wrong CSRF.
	if wrong := h.setPassword("not-the-csrf", "", "1234567890"); wrong.status != http.StatusForbidden ||
		wrong.errorCode() != httpapi.CodeCSRFInvalid {
		t.Fatalf("set password with a wrong CSRF: status=%d code=%q", wrong.status, wrong.errorCode())
	}

	for name, candidate := range map[string]string{
		"too short":     "123456789",
		"blank":         "          ",
		"too long":      strings.Repeat("a", 257),
		"only newlines": "\n\n\n\n\n\n\n\n\n\n",
	} {
		resp := h.setPassword(csrf, "", candidate)
		if resp.status != http.StatusUnprocessableEntity || resp.errorCode() != httpapi.CodeInvalidBody {
			t.Errorf("%s: status=%d code=%q body=%s", name, resp.status, resp.errorCode(), resp.body)
		}
	}
	// Nothing was stored by any refused attempt.
	if got, _ := h.do(http.MethodGet, "/api/v1/session/methods", nil, nil).data()["password_enabled"].(bool); got {
		t.Error("a refused new password was stored")
	}

	// The boundary is accepted: exactly 10 runes, and spaces inside count.
	if resp := h.setPassword(csrf, "", "  spaced  p"); resp.status != http.StatusOK {
		t.Fatalf("10 character password: status=%d body=%s", resp.status, resp.body)
	}
}

// TestPasswordReplaceAndClearRequireTheCurrentPassword pins that a stolen
// session cookie alone cannot swap or remove the password.
func TestPasswordReplaceAndClearRequireTheCurrentPassword(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	const first = "first-password-1"
	const second = "second-password-2"
	if set := h.setPassword(csrf, "", first); set.status != http.StatusOK {
		t.Fatalf("set password: status=%d body=%s", set.status, set.body)
	}

	// Replace with an empty or wrong current password: refused.
	for _, current := range []string{"", "not-the-current-one"} {
		resp := h.setPassword(csrf, current, second)
		if resp.status != http.StatusUnauthorized || resp.errorCode() != httpapi.CodePasswordRejected {
			t.Fatalf("replace with current=%q: status=%d code=%q body=%s", current, resp.status, resp.errorCode(), resp.body)
		}
	}
	if got, _ := h.do(http.MethodGet, "/api/v1/session", nil, nil).data()["password_enabled"].(bool); !got {
		t.Error("password vanished after a refused replace")
	}

	// Replace with the right current password.
	if resp := h.setPassword(csrf, first, second); resp.status != http.StatusOK {
		t.Fatalf("replace: status=%d body=%s", resp.status, resp.body)
	}
	if old := h.passwordLogin(first); old.status != http.StatusUnauthorized {
		t.Errorf("old password still logs in: status=%d", old.status)
	}
	if now := h.passwordLogin(second); now.status != http.StatusOK {
		t.Fatalf("new password does not log in: status=%d body=%s", now.status, now.body)
	}

	// Clear with a wrong current password: refused.
	wrongClear := h.do(http.MethodPost, "/api/v1/session/password/clear",
		map[string]string{"current_password": "nope"}, h.writeHeaders(csrf, ""))
	if wrongClear.status != http.StatusUnauthorized || wrongClear.errorCode() != httpapi.CodePasswordRejected {
		t.Fatalf("clear with a wrong current password: status=%d code=%q", wrongClear.status, wrongClear.errorCode())
	}

	// Clear with the right one.
	cleared := h.do(http.MethodPost, "/api/v1/session/password/clear",
		map[string]string{"current_password": second}, h.writeHeaders(csrf, ""))
	if cleared.status != http.StatusOK {
		t.Fatalf("clear: status=%d body=%s", cleared.status, cleared.body)
	}
	if got, _ := cleared.data()["password_enabled"].(bool); got {
		t.Errorf("clear reported password_enabled=true: %s", cleared.body)
	}
	if gone := h.passwordLogin(second); gone.status != http.StatusUnauthorized {
		t.Errorf("cleared password still logs in: status=%d", gone.status)
	}
	// Clearing nothing is an explicit refusal, not a silent success.
	again := h.do(http.MethodPost, "/api/v1/session/password/clear",
		map[string]string{"current_password": second}, h.writeHeaders(csrf, ""))
	if again.status != http.StatusUnauthorized || again.errorCode() != httpapi.CodePasswordRejected {
		t.Fatalf("clear with no password set: status=%d code=%q body=%s", again.status, again.errorCode(), again.body)
	}
}

// TestRecoveryCopyRefusesPasswordLoginEvenWithARow pins that a read-only
// recovery copy never honours a password — not even one whose row somehow
// survived the restore. The row is planted directly to make the assertion
// about the mode check, not about the restore's cleanup.
func TestRecoveryCopyRefusesPasswordLoginEvenWithARow(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	const password = "recovery-copy-pass"
	if set := h.setPassword(csrf, "", password); set.status != http.StatusOK {
		t.Fatalf("set password: status=%d body=%s", set.status, set.body)
	}
	_, target := h.backupAndRestore(t)
	restored := newHarnessAt(t, target, nil)

	// Plant a valid record for the restored installation, as if the restore
	// had not cleared it: the mode alone must refuse it.
	restoredInst := restored.ctrl.Installation()
	salt, hash, err := operatorauth.Hash(password, 2000)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	now := restored.clock.Now().UTC().UnixMilli()
	if err := restored.ctrl.Store().WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		return restored.ctrl.Store().UpsertOperatorPassword(ctx, tx, sqlite.OperatorPassword{
			InstallationID: restoredInst.ID, Algorithm: operatorauth.Algorithm, Iterations: 2000,
			Salt: salt, Hash: hash, CreatedAt: now, UpdatedAt: now,
		})
	}); err != nil {
		t.Fatalf("plant password row: %v", err)
	}

	methods := restored.do(http.MethodGet, "/api/v1/session/methods", nil, nil)
	if got, _ := methods.data()["password_enabled"].(bool); got {
		t.Errorf("recovery copy reports password_enabled: %s", methods.body)
	}
	if got, _ := methods.data()["mode"].(string); got != "recovery" {
		t.Errorf("recovery copy mode = %q, want recovery", got)
	}
	if got, _ := methods.data()["read_only"].(bool); !got {
		t.Errorf("recovery copy read_only = false: %s", methods.body)
	}
	if resp := restored.passwordLogin(password); resp.status != http.StatusUnauthorized ||
		resp.errorCode() != httpapi.CodePasswordRejected {
		t.Errorf("password login on a recovery copy: status=%d code=%q", resp.status, resp.errorCode())
	}

	// Setting and clearing from inside the copy are refused as read-only.
	restoredCSRF := restored.mustBootstrap()
	if resp := restored.setPassword(restoredCSRF, password, "another-password"); resp.status != http.StatusForbidden ||
		resp.errorCode() != httpapi.CodeRecoveryReadOnly {
		t.Errorf("set password on a recovery copy: status=%d code=%q", resp.status, resp.errorCode())
	}
	clear := restored.do(http.MethodPost, "/api/v1/session/password/clear",
		map[string]string{"current_password": password}, restored.writeHeaders(restoredCSRF, ""))
	if clear.status != http.StatusForbidden || clear.errorCode() != httpapi.CodeRecoveryReadOnly {
		t.Errorf("clear password on a recovery copy: status=%d code=%q", clear.status, clear.errorCode())
	}
}

// TestPasswordNeverReachesLogsOrAuditTrail: the password is a credential and
// must not show up in the structured log, the access log or the audit trail —
// neither as a value nor as a field.
func TestPasswordNeverReachesLogsOrAuditTrail(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	const password = "sup3r-secret-passphrase-46"
	const wrong = "wrong-guess-passphrase-46"

	if set := h.setPassword(csrf, "", password); set.status != http.StatusOK {
		t.Fatalf("set password: status=%d body=%s", set.status, set.body)
	}
	h.passwordLogin(wrong)
	h.passwordLogin(password)
	badReplace := h.setPassword(csrf, wrong, "an0ther-secret-passphrase")
	if badReplace.status != http.StatusUnauthorized {
		t.Fatalf("replace with wrong current: status=%d", badReplace.status)
	}
	clear := h.do(http.MethodPost, "/api/v1/session/password/clear",
		map[string]string{"current_password": password}, h.writeHeaders(csrf, ""))
	if clear.status != http.StatusOK {
		t.Fatalf("clear: status=%d body=%s", clear.status, clear.body)
	}

	logs := h.logBuf.String()
	if logs == "" {
		t.Fatal("no log output captured; the assertion would be blind")
	}
	for name, secret := range map[string]string{"password": password, "wrong guess": wrong} {
		if strings.Contains(logs, secret) {
			t.Errorf("structured log leaks the %s", name)
		}
	}
	if strings.Contains(strings.ToLower(logs), `"password"`) {
		t.Errorf("structured log contains a password field: %s", logs)
	}

	records, err := h.ctrl.Store().AuditEvents(context.Background(), h.ctrl.Store().Read(), "", 300)
	if err != nil {
		t.Fatalf("read audit events: %v", err)
	}
	actions := map[string]bool{}
	for _, rec := range records {
		actions[rec.Action] = true
		if strings.Contains(rec.Summary, password) || strings.Contains(rec.Summary, wrong) {
			t.Errorf("audit summary for %s leaks a password", rec.Action)
		}
		if strings.Contains(strings.ToLower(rec.Summary), "password") {
			t.Errorf("audit summary for %s carries a password field: %s", rec.Action, rec.Summary)
		}
	}
	for _, want := range []string{
		audit.ActionSessionPasswordSet,
		audit.ActionSessionPasswordLogin,
		audit.ActionSessionPasswordFailed,
		audit.ActionSessionPasswordClear,
	} {
		if !actions[want] {
			t.Errorf("audit trail has no %s record", want)
		}
	}
}
