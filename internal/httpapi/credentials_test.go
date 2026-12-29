package httpapi_test

// Security and contract tests of the managed credential and Git trust
// endpoints (#75, #77): the keyring, the write-only token store, the Git host
// key scan and trust calls, and the remote ref probe.
//
// Nothing here reaches a real host: the managed connection layer is a real
// internal/managedssh manager whose process starter is the stub of
// provision_test.go, so a scan or a trust refusal is a count in this file. The
// off-line ref probe drives a real local git repository, and the one probe that
// passes the trust gate dials a loopback port nothing listens on, so it fails
// as a closed port and never leaves the machine.

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/managedssh"
)

// credKey points at a fresh Idempotency-Key for one credential write.
func credKey(kind string) string { return kind + "-" + uuidKey() }

// managedCredentialsView reads GET /api/v1/managed-credentials.
func (s *managedTestSetup) managedCredentialsView(t *testing.T) response {
	t.Helper()
	return s.h.do(http.MethodGet, "/api/v1/managed-credentials", nil, nil)
}

// credentialWrite sends one managed credential write with the session's CSRF
// token, Origin and a fresh Idempotency-Key.
func (s *managedTestSetup) credentialWrite(path string, body any) response {
	s.h.t.Helper()
	return s.h.do(http.MethodPost, path, body, s.h.writeHeaders(s.csrf, credKey("cred")))
}

// auditSummariesWithText returns every audit summary (or object id) that
// contains the needle, so a test can prove a secret is not in the trail.
func (h *harness) auditRowsWithText(t *testing.T, needle string) []string {
	t.Helper()
	rows, err := h.ctrl.Store().Read().QueryContext(context.Background(),
		`SELECT COALESCE(object_id, '') || ' ' || summary FROM audit_events`)
	if err != nil {
		t.Fatalf("query audit_events: %v", err)
	}
	defer rows.Close()
	var hits []string
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			t.Fatalf("scan audit row: %v", err)
		}
		if strings.Contains(text, needle) {
			hits = append(hits, text)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate audit_events: %v", err)
	}
	return hits
}

// operationRowsWithText returns every operation_requests row whose recorded
// result, digest or target contains the needle.
func (h *harness) operationRowsWithText(t *testing.T, needle string) []string {
	t.Helper()
	rows, err := h.ctrl.Store().Read().QueryContext(context.Background(),
		`SELECT result_json || ' ' || payload_digest || ' ' || COALESCE(target_id, '') || ' ' || key
		   FROM operation_requests`)
	if err != nil {
		t.Fatalf("query operation_requests: %v", err)
	}
	defer rows.Close()
	var hits []string
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			t.Fatalf("scan operation row: %v", err)
		}
		if strings.Contains(text, needle) {
			hits = append(hits, text)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate operation_requests: %v", err)
	}
	return hits
}

// TestManagedCredentialsAreOffWithoutAManagedLayer is the default state of a
// build with no managed connection layer: the read says disabled with empty
// lists, and every write answers 503 rather than pretending to work.
func TestManagedCredentialsAreOffWithoutAManagedLayer(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	project := projectID(t, h.createProject(csrf, "cred-off-"+uuidKey(), "凭据关闭"))

	view := h.do(http.MethodGet, "/api/v1/managed-credentials", nil, nil)
	if view.status != http.StatusOK {
		t.Fatalf("managed credentials: status=%d body=%s", view.status, view.body)
	}
	if enabled, _ := view.data()["enabled"].(bool); enabled {
		t.Fatalf("a build without a managed connection layer says enabled: %s", view.body)
	}
	for _, key := range []string{"keys", "tokens"} {
		items, ok := view.data()[key].([]any)
		if !ok || len(items) != 0 {
			t.Fatalf("%s is not an empty list on a disabled service: %s", key, view.body)
		}
	}

	writes := []struct {
		what string
		path string
		body any
	}{
		{"create ssh key", "/api/v1/managed-credentials/ssh-keys", map[string]any{"name": "deploy"}},
		{"save token", "/api/v1/managed-credentials/tokens",
			map[string]any{"name": "github", "username": "bot", "token": "secret-value"}},
		{"scan host", "/api/v1/git-known-hosts/scan", map[string]any{"host": "127.0.0.1", "port": 22}},
		{"trust host", "/api/v1/git-known-hosts",
			map[string]any{"host": "127.0.0.1", "port": 22, "host_key": managedTestHostKey}},
		{"list refs", "/api/v1/projects/" + project + "/distributions/refs",
			map[string]any{"remote": "ssh://git@127.0.0.1/org/app.git", "credential_ref": "agent"}},
	}
	for _, w := range writes {
		resp := h.do(http.MethodPost, w.path, w.body, h.writeHeaders(csrf, credKey("off")))
		if resp.status != http.StatusServiceUnavailable || resp.errorCode() != "PROVISION_UNAVAILABLE" {
			t.Fatalf("%s on a disabled service: status=%d body=%s", w.what, resp.status, resp.body)
		}
	}
}

// TestManagedCredentialsAreReadOnlyOnARecoveryCopy is the read-only red line:
// a restored copy reports the managed credentials as disabled and answers each
// write with 403 RECOVERY_READ_ONLY, dialling and writing nothing.
func TestManagedCredentialsAreReadOnlyOnARecoveryCopy(t *testing.T) {
	s := newManagedTestSetup(t)
	_, restoredDir := s.h.backupAndRestore(t)
	ro := newHarnessAt(t, restoredDir, func(cfg *controlConfig) { cfg.ManagedNodes = s.mgr })
	csrf := ro.mustBootstrap()
	// A plain id is enough: the read-only guard refuses before the project
	// lookup, so nothing is created on the copy to have one.
	project := "proj-recovery-copy"
	callsBefore := s.ssh.count("")

	view := ro.do(http.MethodGet, "/api/v1/managed-credentials", nil, nil)
	if view.status != http.StatusOK {
		t.Fatalf("managed credentials on a recovery copy: status=%d body=%s", view.status, view.body)
	}
	if enabled, _ := view.data()["enabled"].(bool); enabled {
		t.Fatalf("a read-only recovery copy reports managed credentials as enabled: %s", view.body)
	}
	for _, key := range []string{"keys", "tokens"} {
		items, ok := view.data()[key].([]any)
		if !ok || len(items) != 0 {
			t.Fatalf("%s is not an empty list on a recovery copy: %s", key, view.body)
		}
	}

	writes := []struct {
		what string
		path string
		body any
	}{
		{"create ssh key", "/api/v1/managed-credentials/ssh-keys", map[string]any{"name": "deploy"}},
		{"save token", "/api/v1/managed-credentials/tokens",
			map[string]any{"name": "github", "username": "bot", "token": "secret-value"}},
		{"scan host", "/api/v1/git-known-hosts/scan", map[string]any{"host": "127.0.0.1", "port": 22}},
		{"trust host", "/api/v1/git-known-hosts",
			map[string]any{"host": "127.0.0.1", "port": 22, "host_key": managedTestHostKey}},
		{"list refs", "/api/v1/projects/" + project + "/distributions/refs",
			map[string]any{"remote": "ssh://git@127.0.0.1/org/app.git", "credential_ref": "agent"}},
	}
	for _, w := range writes {
		resp := ro.do(http.MethodPost, w.path, w.body, ro.writeHeaders(csrf, credKey("ro")))
		if resp.status != http.StatusForbidden || resp.errorCode() != "RECOVERY_READ_ONLY" {
			t.Fatalf("%s on a recovery copy: status=%d body=%s", w.what, resp.status, resp.body)
		}
	}
	if got := s.ssh.count(""); got != callsBefore {
		t.Fatalf("a read-only recovery copy started %d processes", got-callsBefore)
	}
}

// TestManagedSSHKeyCreateAndList covers the keyring: a generated key reports
// its public half and fingerprint, an existing name is a conflict instead of an
// overwrite, and the key shows up in the managed list.
func TestManagedSSHKeyCreateAndList(t *testing.T) {
	s := newManagedTestSetup(t)

	resp := s.credentialWrite("/api/v1/managed-credentials/ssh-keys", map[string]any{"name": "deploy"})
	if resp.status != http.StatusCreated {
		t.Fatalf("create ssh key: status=%d body=%s", resp.status, resp.body)
	}
	key, ok := resp.data()["key"].(map[string]any)
	if !ok {
		t.Fatalf("create ssh key returned no key: %s", resp.body)
	}
	if name, _ := key["name"].(string); name != "deploy" {
		t.Fatalf("key name = %q, want deploy: %s", name, resp.body)
	}
	publicKey, _ := key["public_key"].(string)
	if !strings.HasPrefix(publicKey, "ssh-ed25519 ") {
		t.Fatalf("public_key is not an ed25519 key: %s", resp.body)
	}
	fingerprint, _ := key["fingerprint"].(string)
	if !strings.HasPrefix(fingerprint, "SHA256:") {
		t.Fatalf("fingerprint = %q, want SHA256: prefix: %s", fingerprint, resp.body)
	}
	cmd, _ := key["authorized_keys_cmd"].(string)
	if !strings.Contains(cmd, "authorized_keys") || !strings.Contains(cmd, publicKey) {
		t.Fatalf("authorized_keys_cmd does not install the public key: %q", cmd)
	}
	if managed, _ := key["managed"].(bool); !managed {
		t.Fatalf("generated key is not marked managed: %s", resp.body)
	}
	if strings.Contains(string(resp.body), "OPENSSH PRIVATE KEY") {
		t.Fatalf("the response carries the private key: %s", resp.body)
	}
	// The private half lives in its 0600 file and nowhere else.
	info, err := os.Stat(filepath.Join(s.dir, managedssh.KeysDir, "deploy"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("private key file: err=%v info=%v", err, info)
	}

	// Same name again, fresh key: conflict, never an overwrite.
	again := s.credentialWrite("/api/v1/managed-credentials/ssh-keys", map[string]any{"name": "deploy"})
	if again.status != http.StatusConflict || again.errorCode() != "CREDENTIAL_EXISTS" {
		t.Fatalf("duplicate ssh key: status=%d body=%s", again.status, again.body)
	}
	if got := again.errorField("name"); got != "deploy" {
		t.Fatalf("duplicate ssh key details.name = %v, want deploy", got)
	}

	// Reserved and malformed names are refused as bad bodies.
	for _, name := range []string{"agent", "bad name", "-lead", ""} {
		bad := s.credentialWrite("/api/v1/managed-credentials/ssh-keys", map[string]any{"name": name})
		if bad.status != http.StatusUnprocessableEntity || bad.errorCode() != "INVALID_BODY" {
			t.Fatalf("name %q: status=%d body=%s", name, bad.status, bad.body)
		}
		if got := bad.errorField("field"); got != "name" {
			t.Fatalf("name %q details.field = %v, want name", name, got)
		}
	}

	// A write without an Idempotency-Key is refused as such.
	noKey := s.h.do(http.MethodPost, "/api/v1/managed-credentials/ssh-keys",
		map[string]any{"name": "another"}, s.h.writeHeaders(s.csrf, ""))
	if noKey.status != http.StatusBadRequest || noKey.errorCode() != "IDEMPOTENCY_KEY_REQUIRED" {
		t.Fatalf("ssh key without idempotency key: status=%d body=%s", noKey.status, noKey.body)
	}

	view := s.managedCredentialsView(t)
	if view.status != http.StatusOK {
		t.Fatalf("managed credentials: status=%d body=%s", view.status, view.body)
	}
	if enabled, _ := view.data()["enabled"].(bool); !enabled {
		t.Fatalf("an active service with a managed layer says enabled:false: %s", view.body)
	}
	listed := false
	rawKeys, _ := view.data()["keys"].([]any)
	for _, item := range rawKeys {
		entry, _ := item.(map[string]any)
		if name, _ := entry["name"].(string); name == "deploy" {
			listed = true
			if got, _ := entry["fingerprint"].(string); got != fingerprint {
				t.Fatalf("listed fingerprint = %q, want %q", got, fingerprint)
			}
		}
	}
	if !listed {
		t.Fatalf("generated key does not appear in GET /managed-credentials: %s", view.body)
	}

	summaries := s.auditSummaries("provision.ssh_key_create")
	// The audit layer redacts a high-entropy run such as a SHA-256 fingerprint
	// before storing the summary; what the handler submits is asserted here.
	wantSummary := audit.Redact("生成受管 SSH 钥匙 deploy (" + fingerprint + ")")
	if len(summaries) != 1 || summaries[0] != wantSummary ||
		!strings.Contains(summaries[0], "deploy") {
		t.Fatalf("ssh key create audit = %q, want %q", summaries, wantSummary)
	}
}

// TestManagedTokenIsWriteOnly saves a token and proves the secret appears in no
// response, no audit row and no idempotency record — only its 0600 file.
func TestManagedTokenIsWriteOnly(t *testing.T) {
	s := newManagedTestSetup(t)
	secret := "ghp_writeOnlySecretValue0123456789"

	// The trailing CR/LF a copy-paste leaves behind is dropped; the value
	// itself is stored as given.
	saveBody := map[string]any{"name": "github", "username": " octobot ", "token": secret + "\r\n"}
	resp := s.h.do(http.MethodPost, "/api/v1/managed-credentials/tokens", saveBody,
		s.h.writeHeaders(s.csrf, "token-save-1"))
	if resp.status != http.StatusCreated {
		t.Fatalf("save token: status=%d body=%s", resp.status, resp.body)
	}
	token, ok := resp.data()["token"].(map[string]any)
	if !ok {
		t.Fatalf("save token returned no token view: %s", resp.body)
	}
	if name, _ := token["name"].(string); name != "github" {
		t.Fatalf("token name = %q, want github: %s", name, resp.body)
	}
	if username, _ := token["username"].(string); username != "octobot" {
		t.Fatalf("token username = %q, want octobot: %s", username, resp.body)
	}
	if strings.Contains(string(resp.body), secret) {
		t.Fatalf("the response echoes the token: %s", resp.body)
	}

	// The token file is the one place the value lives: 0600, user name then token.
	path := filepath.Join(s.dir, managedssh.TokensDir, "github")
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("token file: err=%v info=%v", err, info)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read token file: %v", err)
	}
	if want := "octobot\n" + secret + "\n"; string(content) != want {
		t.Fatalf("token file content = %q, want two lines with the trimmed token", string(content))
	}

	// A replay of the same request is answered from the record, still without
	// the secret.
	replay := s.h.do(http.MethodPost, "/api/v1/managed-credentials/tokens", saveBody,
		s.h.writeHeaders(s.csrf, "token-save-1"))
	if replay.status != http.StatusOK || replay.header.Get("Idempotent-Replay") != "true" {
		t.Fatalf("replay token save: status=%d replay=%q body=%s",
			replay.status, replay.header.Get("Idempotent-Replay"), replay.body)
	}
	if strings.Contains(string(replay.body), secret) {
		t.Fatalf("the response echoes the token: %s", replay.body)
	}

	// The list carries the name and user name only.
	view := s.managedCredentialsView(t)
	if view.status != http.StatusOK {
		t.Fatalf("managed credentials: status=%d body=%s", view.status, view.body)
	}
	if strings.Contains(string(view.body), secret) {
		t.Fatalf("GET /managed-credentials echoes the token: %s", view.body)
	}
	rawTokens, _ := view.data()["tokens"].([]any)
	found := false
	for _, item := range rawTokens {
		entry, _ := item.(map[string]any)
		if name, _ := entry["name"].(string); name == "github" {
			found = true
			if username, _ := entry["username"].(string); username != "octobot" {
				t.Fatalf("listed token username = %q, want octobot", username)
			}
		}
	}
	if !found {
		t.Fatalf("saved token does not appear in GET /managed-credentials: %s", view.body)
	}

	// The secret is in no audit row and in no idempotency record.
	if hits := s.h.auditRowsWithText(t, secret); len(hits) != 0 {
		t.Fatalf("audit rows carry the token: %v", hits)
	}
	if hits := s.h.operationRowsWithText(t, secret); len(hits) != 0 {
		t.Fatalf("idempotency rows carry the token: %v", hits)
	}
	summaries := s.auditSummaries("provision.token_save")
	if len(summaries) < 1 || summaries[0] != "保存受管令牌 github (用户 octobot)" {
		t.Fatalf("token save audit = %v", summaries)
	}
	if strings.Contains(strings.Join(summaries, "\n"), secret) {
		t.Fatalf("token save audit summary carries the token: %v", summaries)
	}

	// Input rules: every rejected field is named, and none of the rejections
	// echoes the value.
	badCases := []struct {
		what  string
		body  map[string]any
		field string
	}{
		{"empty username", map[string]any{"name": "github", "username": "", "token": secret}, "username"},
		{"username newline", map[string]any{"name": "github", "username": "octo\nbot", "token": secret}, "username"},
		{"empty token", map[string]any{"name": "github", "username": "octobot", "token": ""}, "token"},
		{"token newline inside", map[string]any{"name": "github", "username": "octobot", "token": "ghp_a\nb"}, "token"},
		{"token control char", map[string]any{"name": "github", "username": "octobot", "token": "ghp_a\x00b"}, "token"},
		{"reserved name", map[string]any{"name": "agent", "username": "octobot", "token": secret}, "name"},
		{"bad name", map[string]any{"name": "bad name", "username": "octobot", "token": secret}, "name"},
	}
	for _, c := range badCases {
		bad := s.credentialWrite("/api/v1/managed-credentials/tokens", c.body)
		if bad.status != http.StatusUnprocessableEntity || bad.errorCode() != "INVALID_BODY" {
			t.Fatalf("%s: status=%d body=%s", c.what, bad.status, bad.body)
		}
		if got := bad.errorField("field"); got != c.field {
			t.Fatalf("%s: details.field = %v, want %s", c.what, got, c.field)
		}
		if strings.Contains(string(bad.body), secret) {
			t.Fatalf("%s: the error echoes the token: %s", c.what, bad.body)
		}
	}
}

// freeClosedLoopbackPort returns a loopback port nothing listens on: it is
// bound once to let the kernel choose it, then released.
func freeClosedLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	return port
}

// TestGitHostScanTrustAndRefGate walks the SSH trust gate: an untrusted host is
// refused with 409 before anything is dialled, a scan reports the key without
// pinning it, an explicit trust pins the confirmed key, and only then does the
// probe reach git.
func TestGitHostScanTrustAndRefGate(t *testing.T) {
	s := newManagedTestSetup(t)
	port := freeClosedLoopbackPort(t)
	remote := fmt.Sprintf("ssh://git@127.0.0.1:%d/org/app.git", port)
	refsPath := "/api/v1/projects/" + s.proj + "/distributions/refs"
	refsBody := map[string]any{"remote": remote, "credential_ref": "agent"}

	// 1. Untrusted host: refused with 409 naming the host and port, and no
	// process is started.
	before := s.ssh.count("")
	refused := s.credentialWrite(refsPath, refsBody)
	if refused.status != http.StatusConflict || refused.errorCode() != "GIT_HOST_UNTRUSTED" {
		t.Fatalf("refs against an untrusted host: status=%d body=%s", refused.status, refused.body)
	}
	if got := refused.errorField("host"); got != "127.0.0.1" {
		t.Fatalf("untrusted details.host = %v, want 127.0.0.1: %s", got, refused.body)
	}
	if got := refused.errorField("port"); got != float64(port) {
		t.Fatalf("untrusted details.port = %v, want %d: %s", got, port, refused.body)
	}
	if got := s.ssh.count(""); got != before {
		t.Fatalf("the trust refusal dialled a host: %v", s.ssh.call(before, got))
	}

	// 2. Scan reports the key the "host" presents and its fingerprint, and
	// pins nothing: the gate still refuses after the scan.
	wantFingerprint, err := managedssh.HostKeyFingerprint(managedTestHostKey)
	if err != nil {
		t.Fatalf("fingerprint of test key: %v", err)
	}
	scan := s.credentialWrite("/api/v1/git-known-hosts/scan", map[string]any{"remote": remote})
	if scan.status != http.StatusOK {
		t.Fatalf("scan: status=%d body=%s", scan.status, scan.body)
	}
	data := scan.data()
	if got, _ := data["host"].(string); got != "127.0.0.1" {
		t.Fatalf("scan host = %q, want 127.0.0.1: %s", got, scan.body)
	}
	if got, _ := data["port"].(float64); int(got) != port {
		t.Fatalf("scan port = %v, want %d: %s", got, port, scan.body)
	}
	if got, _ := data["host_key"].(string); got != managedTestHostKey {
		t.Fatalf("scan host_key = %q, want the key the stub presented", got)
	}
	if got, _ := data["fingerprint"].(string); got != wantFingerprint {
		t.Fatalf("scan fingerprint = %q, want %q", got, wantFingerprint)
	}
	if already, _ := data["already_trusted"].(bool); already {
		t.Fatalf("a first scan says already_trusted: %s", scan.body)
	}
	stillRefused := s.credentialWrite(refsPath, refsBody)
	if stillRefused.status != http.StatusConflict || stillRefused.errorCode() != "GIT_HOST_UNTRUSTED" {
		t.Fatalf("a scan alone must not trust the host: status=%d body=%s",
			stillRefused.status, stillRefused.body)
	}

	// A scan by host and port, and the bad shapes.
	byHost := s.credentialWrite("/api/v1/git-known-hosts/scan",
		map[string]any{"host": "127.0.0.1", "port": port})
	if byHost.status != http.StatusOK {
		t.Fatalf("scan by host/port: status=%d body=%s", byHost.status, byHost.body)
	}
	if got, _ := byHost.data()["fingerprint"].(string); got != wantFingerprint {
		t.Fatalf("scan by host/port fingerprint = %q, want %q", got, wantFingerprint)
	}
	for _, c := range []struct {
		what  string
		body  map[string]any
		field string
	}{
		{"https remote", map[string]any{"remote": "https://git.example.test/org/app.git"}, "remote"},
		{"bad host", map[string]any{"host": "user@host"}, "host"},
		{"bad port", map[string]any{"host": "127.0.0.1", "port": 70000}, "port"},
	} {
		bad := s.credentialWrite("/api/v1/git-known-hosts/scan", c.body)
		if bad.status != http.StatusUnprocessableEntity || bad.errorCode() != "INVALID_BODY" {
			t.Fatalf("%s: status=%d body=%s", c.what, bad.status, bad.body)
		}
		if got := bad.errorField("field"); got != c.field {
			t.Fatalf("%s: details.field = %v, want %s", c.what, got, c.field)
		}
	}

	// A replay of a scan answers from its record and dials nothing again.
	scanKey := "scan-replay-1"
	scansBefore := s.ssh.count("keyscan")
	firstScan := s.h.do(http.MethodPost, "/api/v1/git-known-hosts/scan",
		map[string]any{"remote": remote}, s.h.writeHeaders(s.csrf, scanKey))
	if firstScan.status != http.StatusOK {
		t.Fatalf("scan with a fixed key: status=%d body=%s", firstScan.status, firstScan.body)
	}
	replayed := s.h.do(http.MethodPost, "/api/v1/git-known-hosts/scan",
		map[string]any{"remote": remote}, s.h.writeHeaders(s.csrf, scanKey))
	if replayed.status != http.StatusOK || replayed.header.Get("Idempotent-Replay") != "true" {
		t.Fatalf("scan replay: status=%d replay=%q body=%s",
			replayed.status, replayed.header.Get("Idempotent-Replay"), replayed.body)
	}
	if got := s.ssh.count("keyscan"); got != scansBefore+1 {
		t.Fatalf("scan replay started another scan: %d new processes", got-scansBefore-1)
	}

	// 3. Trust pins the key a person confirmed; the answer carries the
	// canonical key, its fingerprint and the trust flags.
	trust := s.credentialWrite("/api/v1/git-known-hosts", map[string]any{
		"host": "127.0.0.1", "port": port, "host_key": managedTestHostKey,
	})
	if trust.status != http.StatusOK {
		t.Fatalf("trust: status=%d body=%s", trust.status, trust.body)
	}
	tdata := trust.data()
	if got, _ := tdata["host_key"].(string); got != managedTestHostKey {
		t.Fatalf("trust host_key = %q, want the submitted key", got)
	}
	if got, _ := tdata["fingerprint"].(string); got != wantFingerprint {
		t.Fatalf("trust fingerprint = %q, want %q", got, wantFingerprint)
	}
	if trusted, _ := tdata["trusted"].(bool); !trusted {
		t.Fatalf("trust response says trusted:false: %s", trust.body)
	}
	if already, _ := tdata["already_trusted"].(bool); !already {
		t.Fatalf("trust response says already_trusted:false: %s", trust.body)
	}
	if trusted, pinned, terr := managedssh.IsGitHostTrusted(s.dir, "127.0.0.1", port); terr != nil || !trusted || pinned != managedTestHostKey {
		t.Fatalf("pinned host key: trusted=%v pinned=%q err=%v", trusted, pinned, terr)
	}

	// A malformed host key is refused and pins nothing.
	badKey := s.credentialWrite("/api/v1/git-known-hosts", map[string]any{
		"host": "127.0.0.1", "port": port, "host_key": "not a key",
	})
	if badKey.status != http.StatusUnprocessableEntity || badKey.errorCode() != "INVALID_BODY" {
		t.Fatalf("bad host_key: status=%d body=%s", badKey.status, badKey.body)
	}
	if got := badKey.errorField("field"); got != "host_key" {
		t.Fatalf("bad host_key details.field = %v, want host_key", got)
	}

	// A scan of the now-trusted host says already_trusted.
	rescan := s.credentialWrite("/api/v1/git-known-hosts/scan", map[string]any{"remote": remote})
	if rescan.status != http.StatusOK {
		t.Fatalf("rescan: status=%d body=%s", rescan.status, rescan.body)
	}
	if already, _ := rescan.data()["already_trusted"].(bool); !already {
		t.Fatalf("rescan of a trusted host says already_trusted:false: %s", rescan.body)
	}

	// 4. With the host trusted, the probe reaches git: it is no longer a 409,
	// and the closed loopback port answers as an unreachable remote.
	probe := s.credentialWrite(refsPath, refsBody)
	if probe.status != http.StatusBadGateway || probe.errorCode() != "GIT_REMOTE_UNREACHABLE" {
		t.Fatalf("probe after trust: status=%d body=%s", probe.status, probe.body)
	}
	if probe.errorCode() == "GIT_HOST_UNTRUSTED" {
		t.Fatalf("the probe is still refused as an untrusted host: %s", probe.body)
	}
}

// credTestGit returns the git binary, skipping the test when none is installed.
func credTestGit(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("git")
	if err != nil {
		t.Skip("没有可用的 git，跳过真实仓库探测测试")
	}
	return path
}

// credGitEnv is a clean environment for the test's own git calls: nothing that
// points at a repository, an index or a developer's config, plus a fixed
// identity a commit needs.
func credGitEnv() []string {
	env := make([]string, 0, len(os.Environ())+10)
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		upper := strings.ToUpper(key)
		if strings.HasPrefix(upper, "GIT_") || strings.HasPrefix(upper, "SSH_ASKPASS") {
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GCM_INTERACTIVE=never",
		"LC_ALL=C",
		"GIT_AUTHOR_NAME=LuWu Test",
		"GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=LuWu Test",
		"GIT_COMMITTER_EMAIL=test@example.invalid",
	)
}

// credGitAt runs one git command in dir and fails unless it exits zero.
func credGitAt(t *testing.T, git, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(git, args...)
	cmd.Dir = dir
	cmd.Env = credGitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s (in %s) 失败: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// credCommit adds one file to repo and commits it, returning the new commit.
func credCommit(t *testing.T, git, repo, name, content, message string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	credGitAt(t, git, repo, "add", name)
	credGitAt(t, git, repo, "commit", "--quiet", "-m", message)
	return credGitAt(t, git, repo, "rev-parse", "HEAD")
}

// TestDistributionRefsListsBranchesAndPeeledTags drives the ref probe against a
// real off-line repository under the managed directory: branches first, tags
// after, an annotated tag reported at the commit it peels to.
func TestDistributionRefsListsBranchesAndPeeledTags(t *testing.T) {
	git := credTestGit(t)
	s := newManagedTestSetup(t)
	sources := filepath.Join(s.dir, "sources")
	if err := os.MkdirAll(sources, 0o700); err != nil {
		t.Fatalf("sources dir: %v", err)
	}
	repo := filepath.Join(sources, "app")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("repo dir: %v", err)
	}
	credGitAt(t, git, repo, "init", "--quiet", "--template=.")
	credGitAt(t, git, repo, "symbolic-ref", "HEAD", "refs/heads/main")
	first := credCommit(t, git, repo, "README.md", "first\n", "first")
	second := credCommit(t, git, repo, "app.txt", "second\n", "second")
	credGitAt(t, git, repo, "tag", "v0.1.0", first)
	credGitAt(t, git, repo, "tag", "-a", "v0.2.0", "-m", "release 0.2.0", second)

	refsPath := "/api/v1/projects/" + s.proj + "/distributions/refs"
	resp := s.credentialWrite(refsPath, map[string]any{"remote": repo, "credential_ref": ""})
	if resp.status != http.StatusOK {
		t.Fatalf("list refs: status=%d body=%s", resp.status, resp.body)
	}
	cleaned, _ := resp.data()["remote"].(string)
	if !strings.HasSuffix(cleaned, string(filepath.Separator)+"app") {
		t.Fatalf("cleaned remote = %q, want a path to app", cleaned)
	}
	rawRefs, ok := resp.data()["refs"].([]any)
	if !ok {
		t.Fatalf("response has no refs list: %s", resp.body)
	}
	got := make([]string, 0, len(rawRefs))
	for _, item := range rawRefs {
		ref, _ := item.(map[string]any)
		name, _ := ref["name"].(string)
		kind, _ := ref["kind"].(string)
		oid, _ := ref["oid"].(string)
		got = append(got, fmt.Sprintf("%s/%s/%s", name, kind, oid))
	}
	want := []string{
		"main/branch/" + second,
		"v0.1.0/tag/" + first,
		"v0.2.0/tag/" + second,
	}
	if len(got) != len(want) {
		t.Fatalf("refs = %v\nwant  %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("refs[%d] = %s, want %s\nall: %v", i, got[i], want[i], got)
		}
	}

	summaries := s.auditSummaries("provision.distribution_refs")
	// The audit layer may redact a high-entropy run inside the path; what the
	// handler submits is compared through the same redaction.
	wantSummary := audit.Redact(fmt.Sprintf("探测远端引用 %s（%d 项）", cleaned, len(want)))
	if len(summaries) != 1 || !strings.Contains(summaries[0], "（3 项）") ||
		!strings.HasPrefix(summaries[0], "探测远端引用 ") ||
		summaries[0] != wantSummary {
		t.Fatalf("distribution refs audit = %q, want %q", summaries, wantSummary)
	}

	// Unknown project, invalid source and a missing credential reference are
	// refused as the API says, before anything is read.
	missing := s.credentialWrite("/api/v1/projects/no-such-project/distributions/refs",
		map[string]any{"remote": repo, "credential_ref": ""})
	if missing.status != http.StatusNotFound || missing.errorCode() != "NOT_FOUND" {
		t.Fatalf("refs for an unknown project: status=%d body=%s", missing.status, missing.body)
	}
	badRemote := s.credentialWrite(refsPath, map[string]any{"remote": "ext::sh -c evil", "credential_ref": ""})
	if badRemote.status != http.StatusUnprocessableEntity || badRemote.errorCode() != "INVALID_BODY" {
		t.Fatalf("refs with a remote helper: status=%d body=%s", badRemote.status, badRemote.body)
	}
	if got := badRemote.errorField("field"); got != "remote" {
		t.Fatalf("bad remote details.field = %v, want remote", got)
	}
	noCred := s.credentialWrite(refsPath, map[string]any{
		"remote": "ssh://git@127.0.0.1/org/app.git", "credential_ref": "",
	})
	if noCred.status != http.StatusUnprocessableEntity || noCred.errorCode() != "INVALID_BODY" {
		t.Fatalf("ssh refs without a credential reference: status=%d body=%s", noCred.status, noCred.body)
	}
	if got := noCred.errorField("field"); got != "credential_ref" {
		t.Fatalf("ssh refs without credential details.field = %v, want credential_ref", got)
	}

	// A write without an Idempotency-Key is refused as such.
	noKey := s.h.do(http.MethodPost, refsPath, map[string]any{"remote": repo, "credential_ref": ""},
		s.h.writeHeaders(s.csrf, ""))
	if noKey.status != http.StatusBadRequest || noKey.errorCode() != "IDEMPOTENCY_KEY_REQUIRED" {
		t.Fatalf("refs without idempotency key: status=%d body=%s", noKey.status, noKey.body)
	}
}
