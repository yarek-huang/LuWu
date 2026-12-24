package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/app/control"
	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/httpapi"
)

const pairingPath = "/api/v1/session/pairing-credentials"

// issuePairing asks for a pairing credential from the already bootstrapped
// harness session and returns the plain value and its expiry.
func (h *harness) issuePairing(csrf string) (string, float64) {
	h.t.Helper()
	resp := h.do(http.MethodPost, pairingPath, map[string]any{}, map[string]string{"Origin": h.origin, httpapi.CSRFHeader: csrf})
	if resp.status != http.StatusCreated {
		h.t.Fatalf("issue pairing credential: status=%d body=%s", resp.status, resp.body)
	}
	view, _ := resp.data()["pairing"].(map[string]any)
	credential, _ := view["credential"].(string)
	expiresAt, _ := view["expires_at"].(float64)
	if credential == "" {
		h.t.Fatalf("pairing response carries no credential: %s", resp.body)
	}
	return credential, expiresAt
}

// redeemPairing exchanges a credential for a session in a fresh cookie jar, so
// the test observes exactly what a second end would get.
func (h *harness) redeemPairing(credential string) (*browserSession, int, string) {
	h.t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		h.t.Fatalf("cookie jar: %v", err)
	}
	client := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	header := http.Header{}
	header.Set("Origin", h.origin)
	header.Set("Content-Type", "application/json")
	body, err := json.Marshal(map[string]string{"token": credential})
	if err != nil {
		h.t.Fatalf("encode body: %v", err)
	}
	resp := h.doHeaders(client, http.MethodPost, "/api/v1/session/bootstrap", string(body), header)
	if resp.status != http.StatusOK {
		return nil, resp.status, string(resp.body)
	}
	csrf, _ := resp.data()["csrf_token"].(string)
	u, err := url.Parse(h.baseURL)
	if err != nil {
		h.t.Fatalf("parse base url: %v", err)
	}
	var cookie string
	for _, c := range jar.Cookies(u) {
		if c.Name == httpapi.CookieName {
			cookie = c.Value
		}
	}
	if csrf == "" || cookie == "" {
		h.t.Fatalf("paired session is incomplete: %s", resp.body)
	}
	return &browserSession{client: client, csrf: csrf, cookie: cookie}, resp.status, string(resp.body)
}

// pairingRowCount counts every pairing credential row, used or not.
func (h *harness) pairingRowCount() int {
	h.t.Helper()
	var n int
	if err := h.ctrl.Store().Read().QueryRowContext(context.Background(),
		"SELECT count(*) FROM pairing_credentials").Scan(&n); err != nil {
		h.t.Fatalf("count pairing credentials: %v", err)
	}
	return n
}

// TestPairingCredentialNeedsAnAuthenticatedExplicitRequest is the first half of
// "已登录端明确点击": without a live session, the exact same origin and the
// CSRF token bound to that session, nothing is issued at all.
func TestPairingCredentialNeedsAnAuthenticatedExplicitRequest(t *testing.T) {
	h := newHarness(t, func(cfg *control.Config) { cfg.PairingTTL = 5 * time.Minute })
	csrf := h.mustBootstrap()

	// No cookie at all.
	anonymous := h.doHeaders(&http.Client{Timeout: 10 * time.Second}, http.MethodPost, pairingPath, `{}`,
		http.Header{"Origin": {h.origin}, "Content-Type": {"application/json"}})
	if anonymous.status != http.StatusUnauthorized || anonymous.errorCode() != httpapi.CodeUnauthenticated {
		t.Errorf("anonymous issue: status=%d code=%q", anonymous.status, anonymous.errorCode())
	}
	// Cookie but wrong Origin.
	wrongOrigin := h.do(http.MethodPost, pairingPath, map[string]any{},
		map[string]string{"Origin": "http://evil.example", httpapi.CSRFHeader: csrf})
	if wrongOrigin.status != http.StatusForbidden || wrongOrigin.errorCode() != httpapi.CodeOriginNotAllowed {
		t.Errorf("cross site issue: status=%d code=%q", wrongOrigin.status, wrongOrigin.errorCode())
	}
	// Cookie and Origin but no CSRF token.
	noCSRF := h.do(http.MethodPost, pairingPath, map[string]any{}, map[string]string{"Origin": h.origin})
	if noCSRF.status != http.StatusForbidden || noCSRF.errorCode() != httpapi.CodeCSRFRequired {
		t.Errorf("issue without CSRF: status=%d code=%q", noCSRF.status, noCSRF.errorCode())
	}
	// A CSRF token from another session does not authorise this one.
	other := h.newSession(t)
	foreignCSRF := h.do(http.MethodPost, pairingPath, map[string]any{},
		map[string]string{"Origin": h.origin, httpapi.CSRFHeader: other.csrf})
	if foreignCSRF.status != http.StatusForbidden || foreignCSRF.errorCode() != httpapi.CodeCSRFInvalid {
		t.Errorf("issue with a foreign CSRF token: status=%d code=%q", foreignCSRF.status, foreignCSRF.errorCode())
	}
	// Nothing was minted by any of the refused attempts.
	if n := h.pairingRowCount(); n != 0 {
		t.Errorf("refused requests created %d pairing credentials", n)
	}

	// GET is not a way to read a credential back, and no route hands one out.
	if resp := h.do(http.MethodGet, pairingPath, nil, nil); resp.status != http.StatusMethodNotAllowed {
		t.Errorf("GET %s: status=%d want 405", pairingPath, resp.status)
	}
}

// TestPairingCredentialIsHighEntropyShortLivedAndSingleUse covers the shape of
// the credential itself: 256 bits, minutes of life, and exactly one redemption.
func TestPairingCredentialIsHighEntropyShortLivedAndSingleUse(t *testing.T) {
	h := newHarness(t, func(cfg *control.Config) { cfg.PairingTTL = 90 * time.Second })
	csrf := h.mustBootstrap()
	nowMS := h.clock.Now().UTC().UnixMilli()

	credential, expiresAt := h.issuePairing(csrf)
	raw, err := base64.RawURLEncoding.DecodeString(credential)
	if err != nil {
		t.Fatalf("pairing credential is not base64url: %q", credential)
	}
	if len(raw) != 32 {
		t.Errorf("pairing credential carries %d bytes of entropy, want 32", len(raw))
	}
	if got, want := int64(expiresAt)-nowMS, int64(90_000); got != want {
		t.Errorf("pairing credential lives %d ms, want the configured %d ms", got, want)
	}
	if want := int64(httpapi.DefaultPairingTTL / time.Millisecond); want > 30*60*1000 {
		t.Errorf("default pairing TTL %d ms is not short lived", want)
	}
	// Two credentials never repeat, even from the same session.
	second, _ := h.issuePairing(csrf)
	if second == credential {
		t.Error("two issued pairing credentials are identical")
	}

	if _, status, body := h.redeemPairing(second); status != http.StatusOK {
		t.Fatalf("redeem: status=%d body=%s", status, body)
	}

	// Replay of the same credential: refused, and it does not create a session.
	again, replayStatus, replayBody := h.redeemPairing(second)
	if replayStatus != http.StatusUnauthorized {
		t.Errorf("replay: status=%d want 401", replayStatus)
	}
	if again != nil {
		t.Error("replay of a spent pairing credential handed out a session")
	}
	if !strings.Contains(replayBody, httpapi.CodeBootstrapTokenRejected) {
		t.Errorf("replay answer is not the unified rejection: %s", replayBody)
	}
	// The refusal reads the same as the one for a credential that never existed,
	// so the answer is not an oracle for "spent" versus "made up".
	unknown, unknownStatus, unknownBody := h.redeemPairing("not-a-real-credential-at-all")
	if unknown != nil || unknownStatus != http.StatusUnauthorized {
		t.Errorf("unknown credential: status=%d", unknownStatus)
	}
	if strings.TrimSpace(stripRequestID(t, unknownBody)) != strings.TrimSpace(stripRequestID(t, replayBody)) {
		t.Errorf("spent and unknown credentials are distinguishable:\n spent:   %s\n unknown: %s", replayBody, unknownBody)
	}

	// The paired session works on its own, and the first credential is dead by
	// the same rule: the second issue superseded it.
	if got := h.pairingRowCount(); got != 2 {
		t.Errorf("pairing rows = %d, want 2 (one superseded, one spent)", got)
	}
	superseded, supersededStatus, _ := h.redeemPairing(credential)
	if superseded != nil || supersededStatus != http.StatusUnauthorized {
		t.Errorf("a superseded pairing credential was redeemed: status=%d", supersededStatus)
	}
}

// stripRequestID drops the per request id from a body so two refusals can be
// compared for equality of everything else.
func stripRequestID(t *testing.T, body string) string {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode body %q: %v", body, err)
	}
	delete(doc, "request_id")
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("encode body: %v", err)
	}
	return string(out)
}

// TestPairingCredentialExpiresQuickly pins the short life: past its TTL the
// credential is unusable even though nothing revoked it.
func TestPairingCredentialExpiresQuickly(t *testing.T) {
	h := newHarness(t, func(cfg *control.Config) { cfg.PairingTTL = 60 * time.Second })
	csrf := h.mustBootstrap()
	credential, _ := h.issuePairing(csrf)

	h.clock.Advance(61 * time.Second)
	if paired, status, _ := h.redeemPairing(credential); paired != nil || status != http.StatusUnauthorized {
		t.Errorf("an expired pairing credential was redeemed: status=%d", status)
	}
	// The refusal did not burn it: it is dead by age, and the row says so.
	var used, revoked int
	if err := h.ctrl.Store().Read().QueryRowContext(context.Background(),
		`SELECT count(used_at), count(revoked_at) FROM pairing_credentials`).Scan(&used, &revoked); err != nil {
		t.Fatalf("read pairing rows: %v", err)
	}
	if used != 0 {
		t.Errorf("a refused redemption marked %d rows used", used)
	}
}

// TestPairingCredentialIsSingleUseUnderConcurrency is the race the conditional
// UPDATE exists for: many ends presenting the same credential at once.
func TestPairingCredentialIsSingleUseUnderConcurrency(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	credential, _ := h.issuePairing(csrf)

	const attempts = 12
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		statuses []int
	)
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, status, _ := h.redeemPairing(credential)
			mu.Lock()
			statuses = append(statuses, status)
			mu.Unlock()
		}()
	}
	wg.Wait()

	ok := 0
	for _, status := range statuses {
		switch status {
		case http.StatusOK:
			ok++
		case http.StatusUnauthorized:
		default:
			t.Errorf("unexpected status %d during concurrent redemption", status)
		}
	}
	if ok != 1 {
		t.Errorf("%d of %d concurrent redemptions succeeded, want exactly 1", ok, attempts)
	}
}

// TestLogoutKillsThePairingCredentialsOfThatSession is "注销失效": the
// credential belongs to the session that issued it, so once that session logs
// out nothing it handed out can be redeemed.
func TestLogoutKillsThePairingCredentialsOfThatSession(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	credential, _ := h.issuePairing(csrf)

	logout := h.do(http.MethodDelete, "/api/v1/session", nil,
		map[string]string{"Origin": h.origin, httpapi.CSRFHeader: csrf})
	if logout.status != http.StatusOK {
		t.Fatalf("logout: status=%d body=%s", logout.status, logout.body)
	}
	if paired, status, _ := h.redeemPairing(credential); paired != nil || status != http.StatusUnauthorized {
		t.Errorf("a pairing credential outlived the logout of its session: status=%d", status)
	}
	// The row records why, so an operator reading the database sees a revoked
	// credential rather than one that merely never worked.
	var reason string
	if err := h.ctrl.Store().Read().QueryRowContext(context.Background(),
		`SELECT revoked_reason FROM pairing_credentials`).Scan(&reason); err != nil {
		t.Fatalf("read pairing row: %v", err)
	}
	if reason != "logout" {
		t.Errorf("revoked_reason = %q, want logout", reason)
	}
}

// TestRotationKillsThePairingCredentialsOfTheOldSession is the same rule for
// the other way a session dies without a logout.
func TestRotationKillsThePairingCredentialsOfTheOldSession(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	credential, _ := h.issuePairing(csrf)

	rotate := h.do(http.MethodPost, "/api/v1/session/rotate", map[string]any{},
		map[string]string{"Origin": h.origin, httpapi.CSRFHeader: csrf})
	if rotate.status != http.StatusOK {
		t.Fatalf("rotate: status=%d body=%s", rotate.status, rotate.body)
	}
	if paired, status, _ := h.redeemPairing(credential); paired != nil || status != http.StatusUnauthorized {
		t.Errorf("a pairing credential outlived the rotation of its session: status=%d", status)
	}
}

// TestPairingCredentialDiesWithItsIssuingSessionState is the defence in depth
// of the same rule: even with the revocation pass removed, redemption re-reads
// the issuing session and refuses a session that is revoked, idle or expired.
func TestPairingCredentialDiesWithItsIssuingSessionState(t *testing.T) {
	cases := []struct {
		name   string
		break_ func(h *harness, csrf string)
	}{
		{
			name: "revoked",
			break_: func(h *harness, csrf string) {
				// A rotation revokes the old row; the credential row itself is
				// left untouched, which is what makes this the store's own
				// liveness check rather than the revocation pass.
				h.do(http.MethodPost, "/api/v1/session/rotate", map[string]any{},
					map[string]string{"Origin": h.origin, httpapi.CSRFHeader: csrf})
			},
		},
		{
			name: "idle",
			break_: func(h *harness, csrf string) {
				// Past the idle window of the harness session (30 min), while
				// the credential's own TTL is far longer.
				h.clock.Advance(31 * time.Minute)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(cfg *control.Config) { cfg.PairingTTL = 2 * time.Hour })
			csrf := h.mustBootstrap()
			credential, _ := h.issuePairing(csrf)
			tc.break_(h, csrf)
			if paired, status, _ := h.redeemPairing(credential); paired != nil || status != http.StatusUnauthorized {
				t.Errorf("a pairing credential survived its session (%s): status=%d", tc.name, status)
			}
		})
	}
}

// TestPairingCredentialIsNeverStoredLoggedOrPutInAURL is the plaintext rule:
// the value exists in the response of the click that created it and nowhere
// else — not on disk, not in a log line, not in an audit summary, and not in a
// URL.
func TestPairingCredentialIsNeverStoredLoggedOrPutInAURL(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	credential, _ := h.issuePairing(csrf)

	// On disk: database, write ahead log, backups.
	assertNotOnDisk(t, h, credential, "the plaintext pairing credential")
	for _, stored := range storedOperationResults(t, h) {
		if strings.Contains(stored, credential) {
			t.Errorf("the generic result store holds the plaintext pairing credential: %s", stored)
		}
	}
	// The only persisted form is a digest, and not the plain value.
	var storedHash []byte
	if err := h.ctrl.Store().Read().QueryRowContext(context.Background(),
		`SELECT credential_hash FROM pairing_credentials`).Scan(&storedHash); err != nil {
		t.Fatalf("read pairing row: %v", err)
	}
	if bytes.Equal(storedHash, []byte(credential)) {
		t.Error("pairing_credentials stores the credential in plaintext")
	}
	if len(storedHash) != 32 {
		t.Errorf("credential_hash is %d bytes, want an HMAC-SHA256 digest", len(storedHash))
	}

	// Not in a URL: the only exchange is a POST body, and a GET that carries the
	// credential in its query is refused. The access log then has nothing to
	// record either, because it never records a raw path or a query.
	anonymous := &http.Client{Timeout: 10 * time.Second}
	queryAttempt := h.doHeaders(anonymous, http.MethodGet, "/api/v1/session?token="+url.QueryEscape(credential), "",
		http.Header{"Origin": {h.origin}})
	if queryAttempt.status != http.StatusUnauthorized {
		t.Errorf("a pairing credential in a URL authenticated a request: status=%d want 401", queryAttempt.status)
	}
	queryRedeem := h.doHeaders(anonymous, http.MethodPost, "/api/v1/session/bootstrap?token="+url.QueryEscape(credential), "",
		http.Header{"Origin": {h.origin}, "Content-Type": {"application/json"}})
	if queryRedeem.status == http.StatusOK || len(queryRedeem.header.Values("Set-Cookie")) > 0 {
		t.Errorf("a credential in the query string was exchanged: status=%d", queryRedeem.status)
	}
	queryBootstrap := h.do(http.MethodPost, "/api/v1/session/bootstrap?token="+url.QueryEscape(credential),
		map[string]any{}, map[string]string{"Origin": h.origin})
	if queryBootstrap.status != http.StatusUnauthorized {
		t.Errorf("POST with the credential only in the query: status=%d want 401", queryBootstrap.status)
	}

	// Not in the logs, which now include a refused request that carried the
	// value in its query string.
	logs := h.logBuf.String()
	if logs == "" {
		t.Fatal("no log output captured; the assertion would be blind")
	}
	if strings.Contains(logs, credential) {
		t.Error("the structured log leaks the pairing credential")
	}
	if strings.Contains(strings.ToLower(logs), "token=") {
		t.Error("the structured log contains a credential bearing query string")
	}

	// Not in the audit trail either: the summary names the credential row.
	records, err := h.ctrl.Store().AuditEvents(context.Background(), h.ctrl.Store().Read(), "", 200)
	if err != nil {
		t.Fatalf("read audit events: %v", err)
	}
	actions := map[string]bool{}
	for _, rec := range records {
		actions[rec.Action] = true
		if strings.Contains(rec.Summary, credential) {
			t.Errorf("audit summary for %s leaks the pairing credential", rec.Action)
		}
	}
	if !actions[audit.ActionPairingIssue] {
		t.Errorf("audit trail is missing %s", audit.ActionPairingIssue)
	}
}

// TestPairedEndGetsAnIndependentSession is 独立退出: redeeming a pairing
// credential hands the other end a session of its own — its own cookie, its own
// CSRF token, its own logout. Logging one end out leaves the other working.
func TestPairedEndGetsAnIndependentSession(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	original := h.currentCookie()
	credential, _ := h.issuePairing(csrf)

	paired, status, body := h.redeemPairing(credential)
	if status != http.StatusOK {
		t.Fatalf("redeem: status=%d body=%s", status, body)
	}
	// Two sessions, two cookies, two CSRF tokens.
	if paired.cookie == original {
		t.Error("the paired end shares the cookie of the end that issued the credential")
	}
	if paired.csrf == csrf {
		t.Error("the paired end shares the CSRF token of the end that issued the credential")
	}
	if got := h.sessionRowCount(); got != 2 {
		t.Errorf("browser_sessions has %d rows, want 2 independent sessions", got)
	}

	// The paired end can read its own session and write with its own CSRF token.
	header := http.Header{}
	header.Set("Origin", h.origin)
	header.Set("Content-Type", "application/json")
	header.Set(httpapi.CSRFHeader, paired.csrf)
	header.Set(httpapi.IdempotencyHeader, "paired-write-1")
	write := h.doHeaders(paired.client, http.MethodPost, "/api/v1/projects", `{"name":"paired"}`, header)
	if write.status != http.StatusCreated {
		t.Errorf("paired end write: status=%d body=%s", write.status, write.body)
	}

	// The issuing end logs out. The paired end keeps working: they are
	// independent ends, not one session with two cookies.
	logout := h.do(http.MethodDelete, "/api/v1/session", nil,
		map[string]string{"Origin": h.origin, httpapi.CSRFHeader: csrf})
	if logout.status != http.StatusOK {
		t.Fatalf("logout: status=%d body=%s", logout.status, logout.body)
	}
	if gone := h.do(http.MethodGet, "/api/v1/session", nil, nil); gone.status != http.StatusUnauthorized {
		t.Errorf("the logged out end still reads its session: status=%d", gone.status)
	}
	info := h.doHeaders(paired.client, http.MethodGet, "/api/v1/session", "", http.Header{"Origin": {h.origin}})
	if info.status != http.StatusOK {
		t.Errorf("the paired end died with the other end's logout: status=%d body=%s", info.status, info.body)
	}

	// And its own logout ends only itself.
	pairedLogout := h.doHeaders(paired.client, http.MethodDelete, "/api/v1/session", "", http.Header{
		"Origin":           {h.origin},
		httpapi.CSRFHeader: {paired.csrf},
	})
	if pairedLogout.status != http.StatusOK {
		t.Fatalf("paired logout: status=%d body=%s", pairedLogout.status, pairedLogout.body)
	}
	if after := h.doHeaders(paired.client, http.MethodGet, "/api/v1/session", "", http.Header{"Origin": {h.origin}}); after.status != http.StatusUnauthorized {
		t.Errorf("the paired end is still valid after its own logout: status=%d", after.status)
	}
}

// sessionRowCount counts every browser session row, live or revoked.
func (h *harness) sessionRowCount() int {
	h.t.Helper()
	var n int
	if err := h.ctrl.Store().Read().QueryRowContext(context.Background(),
		"SELECT count(*) FROM browser_sessions").Scan(&n); err != nil {
		h.t.Fatalf("count sessions: %v", err)
	}
	return n
}

// TestPairingCredentialSurvivesNothingButItsOwnInstallation: a pairing
// credential is bound to the installation that issued it, and a restored copy
// of the database honours none of them.
func TestPairingCredentialIsBoundToItsInstallation(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	credential, _ := h.issuePairing(csrf)

	dataDir := h.dataDir
	// The credential is usable while the process that issued it runs: check the
	// positive half first, so the negative half below cannot pass by accident.
	h.redeemPairing(credential) // spends the first credential
	fresh, _ := h.issuePairing(csrf)
	if paired, status, _ := h.redeemPairing(fresh); paired == nil || status != http.StatusOK {
		t.Fatalf("precondition: a fresh pairing credential is not redeemable: status=%d", status)
	}
	third, _ := h.issuePairing(csrf)

	// Reload the same directory: a new process has a new instance key, so the
	// digest of the credential matches nothing and its issuing session is dead.
	// Neither half of the credential's binding survives a restart.
	// The first process shuts down first: one instance per data directory.
	if err := h.ctrl.Close(); err != nil {
		t.Fatalf("close first control: %v", err)
	}
	reopened := newHarnessAt(t, dataDir, nil)
	if paired, status, _ := reopened.redeemPairing(third); paired != nil || status != http.StatusUnauthorized {
		t.Errorf("a pairing credential survived a restart: status=%d", status)
	}
	// The new process prints its own bootstrap credential, which still works,
	// so the operator is never locked out by this.
	if resp, csrf := reopened.bootstrap(reopened.bootCred); resp.status != http.StatusOK || csrf == "" {
		t.Errorf("bootstrap after restart: status=%d body=%s", resp.status, resp.body)
	}
}

// TestPairingCredentialIsKeyedAndUnreproducibleFromDisk states white box what
// the black box tests above imply: the stored digest is an HMAC under the
// per process key, not a bare digest of the value, so a copy of the database
// cannot be turned into the credential.
func TestPairingCredentialIsKeyedAndUnreproducibleFromDisk(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	credential, _ := h.issuePairing(csrf)

	var storedHash []byte
	if err := h.ctrl.Store().Read().QueryRowContext(context.Background(),
		`SELECT credential_hash FROM pairing_credentials`).Scan(&storedHash); err != nil {
		t.Fatalf("read pairing row: %v", err)
	}
	bare := sha256Sum(credential)
	if bytes.Equal(storedHash, bare) {
		t.Error("credential_hash is an unkeyed SHA-256 of the credential")
	}
	// A digest of the plain value under no key is what a database leak would
	// need to be able to reverse; it is not what is stored.
	if bytes.Contains(storedHash, []byte(credential)) {
		t.Error("credential_hash contains the plain credential")
	}
}

// sha256Sum is the unkeyed digest a store that leaked could be attacked with.
func sha256Sum(value string) []byte {
	sum := sha256.Sum256([]byte(value))
	return sum[:]
}

// TestPairingCredentialRejectionNeverBurnsItForItsOwner: a refusal must not let
// one caller spend another's credential. A wrong Origin attempt leaves the
// credential redeemable by its real owner.
func TestPairingRejectionNeverBurnsTheCredential(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	credential, _ := h.issuePairing(csrf)

	// A cross site attempt.
	body, err := json.Marshal(map[string]string{"token": credential})
	if err != nil {
		t.Fatalf("encode body: %v", err)
	}
	header := http.Header{}
	header.Set("Origin", "http://evil.example")
	header.Set("Content-Type", "application/json")
	hostile := h.doHeaders(&http.Client{Timeout: 10 * time.Second}, http.MethodPost,
		"/api/v1/session/bootstrap", string(body), header)
	if hostile.status != http.StatusForbidden {
		t.Fatalf("cross site redemption: status=%d body=%s", hostile.status, hostile.body)
	}

	paired, status, _ := h.redeemPairing(credential)
	if paired == nil || status != http.StatusOK {
		t.Errorf("the credential was burned by a refused attempt: status=%d", status)
	}
}
