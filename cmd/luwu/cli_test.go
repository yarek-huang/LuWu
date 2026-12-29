package main

// These tests cover the local CLI paths that talk to a data directory instead
// of a node: the loopback admin channel (bootstrap / session revoke-all /
// password) and the offline fallbacks. Nothing here starts `luwu serve`; where
// "the service is running" matters, a control service is opened in process and
// served on a loopback listener with the same admin file `luwu serve` writes.

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/app/control"
	"github.com/yarek-huang/LuWu/internal/httpapi"
)

// withStdin feeds the password commands from a string instead of a terminal.
func withStdin(t *testing.T, input string) {
	t.Helper()
	previous := stdin
	stdin = strings.NewReader(input)
	t.Cleanup(func() { stdin = previous })
}

// startControl opens a control service on dataDir and serves it on a loopback
// listener, writing the admin file the local CLI reads.
func startControl(t *testing.T, dataDir, secret string) (*control.Control, string) {
	t.Helper()
	ctrl, err := control.Open(context.Background(), control.Config{
		DataDir:            dataDir,
		CredentialSink:     io.Discard,
		SessionTTL:         time.Hour,
		IdleTTL:            time.Hour,
		BootstrapTTL:       10 * time.Minute,
		LocalAdminSecret:   secret,
		PasswordIterations: 2000,
	})
	if err != nil {
		t.Fatalf("open control: %v", err)
	}
	t.Cleanup(func() { _ = ctrl.Close() })
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	server := &http.Server{Handler: ctrl.Handler()}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	if err := control.WriteAdminFile(dataDir, listener.Addr().String(), secret, os.Getpid()); err != nil {
		t.Fatalf("write admin file: %v", err)
	}
	return ctrl, "http://" + listener.Addr().String()
}

// TestPasswordCommandsNeverAcceptACommandLinePassword: a password on the
// command line would end up in the shell history and the process list, so the
// flag does not exist and the parser refuses it.
func TestPasswordCommandsNeverAcceptACommandLinePassword(t *testing.T) {
	dataDir := t.TempDir()
	for _, args := range [][]string{
		{"password", "set", "--data-dir", dataDir, "--password", "secret-value-x"},
		{"password", "set", "--data-dir", dataDir, "--password=secret-value-x"},
	} {
		var stdout, stderr strings.Builder
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("%v: exit code = %d, want 2 (stderr=%q)", args, code, stderr.String())
		}
		if strings.Contains(stdout.String(), "secret-value-x") {
			t.Errorf("%v: stdout echoes the password", args)
		}
	}
}

// TestBootstrapWithoutARunningServiceFailsClearly: no admin file means no
// service, and the command says so instead of printing a fake credential.
func TestBootstrapWithoutARunningServiceFailsClearly(t *testing.T) {
	var stdout, stderr strings.Builder
	code := run([]string{"bootstrap", "--data-dir", t.TempDir()}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if stdout.String() != "" {
		t.Errorf("stdout is not empty: %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "未在运行") {
		t.Errorf("stderr does not say the service is not running: %q", stderr.String())
	}
}

// TestPasswordSetAndClearOffline: with the service stopped the commands read
// the password from stdin, validate it, and write straight into the data
// directory.
func TestPasswordSetAndClearOffline(t *testing.T) {
	dir := t.TempDir()
	ctrl, err := control.Open(context.Background(), control.Config{DataDir: dir, CredentialSink: io.Discard})
	if err != nil {
		t.Fatalf("open control: %v", err)
	}
	inst := ctrl.Installation()
	if err := ctrl.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// Too short: refused with the usage exit code and nothing stored.
	withStdin(t, "short\n")
	var stdout, stderr strings.Builder
	if code := run([]string{"password", "set", "--data-dir", dir}, &stdout, &stderr); code != 2 {
		t.Fatalf("short password: exit code = %d, want 2 (stderr=%q)", code, stderr.String())
	}

	// A valid password with a trailing CRLF: the line ending is dropped.
	withStdin(t, "offline-cli-password\r\n")
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"password", "set", "--data-dir", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("password set: exit code = %d (stderr=%q)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "已写入数据目录") {
		t.Errorf("password set output = %q", stdout.String())
	}

	verify, err := control.Open(context.Background(), control.Config{DataDir: dir, CredentialSink: io.Discard})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	record, err := verify.Store().GetOperatorPassword(context.Background(), verify.Store().Read(), inst.ID)
	if err != nil {
		t.Fatalf("password record missing after offline set: %v", err)
	}
	if record.Iterations < 1000 || record.Algorithm != "pbkdf2-sha256" {
		t.Errorf("record algorithm=%q iterations=%d", record.Algorithm, record.Iterations)
	}
	if err := verify.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"password", "clear", "--data-dir", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("password clear: exit code = %d (stderr=%q)", code, stderr.String())
	}
	after, err := control.Open(context.Background(), control.Config{DataDir: dir, CredentialSink: io.Discard})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer after.Close()
	if _, err := after.Store().GetOperatorPassword(context.Background(), after.Store().Read(), inst.ID); err == nil {
		t.Error("the password record survived password clear")
	}
}

// TestLocalAdminCommandsAgainstARunningService drives the three online
// commands end to end against a control service served on a loopback listener.
func TestLocalAdminCommandsAgainstARunningService(t *testing.T) {
	dir := t.TempDir()
	const secret = "cli-test-admin-secret"
	_, baseURL := startControl(t, dir, secret)

	// luwu bootstrap prints a credential that really opens a session.
	var stdout, stderr strings.Builder
	if code := run([]string{"bootstrap", "--data-dir", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("bootstrap: exit code = %d (stderr=%q)", code, stderr.String())
	}
	line := strings.TrimSpace(stdout.String())
	prefix := "一次性引导凭据（有效期 30m0s，请粘贴到浏览器）："
	if !strings.HasPrefix(line, prefix) {
		t.Fatalf("bootstrap output = %q, want prefix %q", line, prefix)
	}
	token := strings.TrimPrefix(line, prefix)
	if token == "" {
		t.Fatal("bootstrap printed no credential")
	}
	cookie := bootstrapOverHTTP(t, baseURL, token)

	// luwu password set (online) is effective immediately.
	withStdin(t, "online-cli-password\n")
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"password", "set", "--data-dir", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("password set online: exit code = %d (stderr=%q)", code, stderr.String())
	}
	if resp := methodsOverHTTP(t, baseURL); resp != `true` {
		t.Errorf("methods after online password set reports password_enabled=%s", resp)
	}

	// luwu session revoke-all (online) kills the session that just opened.
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"session", "revoke-all", "--data-dir", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("session revoke-all online: exit code = %d (stderr=%q)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "已撤销全部会话（1 个）") {
		t.Errorf("revoke-all output = %q", stdout.String())
	}
	if status := sessionStatusOverHTTP(t, baseURL, cookie); status != http.StatusUnauthorized {
		t.Errorf("old cookie after online revoke-all: status=%d want 401", status)
	}

	// luwu password clear (online) removes it again.
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"password", "clear", "--data-dir", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("password clear online: exit code = %d (stderr=%q)", code, stderr.String())
	}
	if resp := methodsOverHTTP(t, baseURL); resp != `false` {
		t.Errorf("methods after online password clear reports password_enabled=%s", resp)
	}
	_ = secret
}

// bootstrapOverHTTP exchanges a credential for a session cookie and returns it.
func bootstrapOverHTTP(t *testing.T, baseURL, token string) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/v1/session/bootstrap",
		strings.NewReader(`{"token":"`+token+`"}`))
	if err != nil {
		t.Fatalf("build bootstrap request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", baseURL)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("bootstrap request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("bootstrap status=%d body=%s", resp.StatusCode, body)
	}
	head, _, _ := strings.Cut(resp.Header.Get("Set-Cookie"), ";")
	_, cookie, _ := strings.Cut(head, "=")
	if cookie == "" {
		t.Fatal("bootstrap set no session cookie")
	}
	return cookie
}

// methodsOverHTTP returns the raw password_enabled flag of the methods probe.
func methodsOverHTTP(t *testing.T, baseURL string) string {
	t.Helper()
	resp, err := http.Get(baseURL + "/api/v1/session/methods")
	if err != nil {
		t.Fatalf("methods request: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	text := string(body)
	switch {
	case strings.Contains(text, `"password_enabled":true`):
		return "true"
	case strings.Contains(text, `"password_enabled":false`):
		return "false"
	}
	return text
}

// sessionStatusOverHTTP asks /api/v1/session with a cookie and returns the
// status code.
func sessionStatusOverHTTP(t *testing.T, baseURL, cookie string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+"/api/v1/session", nil)
	if err != nil {
		t.Fatalf("build session request: %v", err)
	}
	req.Header.Set("Cookie", httpapi.CookieName+"="+cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("session request: %v", err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

// TestSessionRevokeAllOfflineRevokesAndRemovesTheKey: with the service stopped
// the command takes the data directory lock, revokes directly and discards the
// session key.
func TestSessionRevokeAllOfflineRevokesAndRemovesTheKey(t *testing.T) {
	dir := t.TempDir()
	ctrl, err := control.Open(context.Background(), control.Config{DataDir: dir, CredentialSink: io.Discard})
	if err != nil {
		t.Fatalf("open control: %v", err)
	}
	if err := ctrl.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, control.SessionKeyFile)); err != nil {
		t.Fatalf("session.key missing: %v", err)
	}

	var stdout, stderr strings.Builder
	if code := run([]string{"session", "revoke-all", "--data-dir", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("offline revoke-all: exit code = %d (stderr=%q)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "已离线撤销全部会话") {
		t.Errorf("offline revoke-all output = %q", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(dir, control.SessionKeyFile)); !os.IsNotExist(err) {
		t.Error("offline revoke-all left session.key behind")
	}
}

// TestSessionAndPasswordSubcommandsRejectUnknownOnes keeps a typo from being
// treated as something else.
func TestSessionAndPasswordSubcommandsRejectUnknownOnes(t *testing.T) {
	for _, args := range [][]string{
		{"session"},
		{"session", "nope", "--data-dir", t.TempDir()},
		{"password"},
		{"password", "rotate", "--data-dir", t.TempDir()},
	} {
		var stdout, stderr strings.Builder
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("%v: exit code = %d, want 2", args, code)
		}
	}
}

// TestServeRejectsInvalidGitHTTPAllowHost: --git-http-allow-host takes exact
// host:port entries; anything else stops the service with the usage exit code
// before it opens a data directory.
func TestServeRejectsInvalidGitHTTPAllowHost(t *testing.T) {
	bad := []string{
		"*", "*:80", "*.example.com:443", "http://example.com:80",
		"example.com", "example.com:0", "example.com:65536",
		"example.com:80/path", "user@example.com:80", " example.com:80",
	}
	for _, value := range bad {
		var stdout, stderr strings.Builder
		code := run([]string{"serve", "--data-dir", t.TempDir(), "--git-http-allow-host", value},
			&stdout, &stderr)
		if code != 2 {
			t.Errorf("--git-http-allow-host %q: exit code = %d, want 2 (stderr=%q)",
				value, code, stderr.String())
		}
		if !strings.Contains(stderr.String(), "git-http-allow-host") {
			t.Errorf("--git-http-allow-host %q: stderr = %q", value, stderr.String())
		}
	}
}

// TestServeAcceptsGitHTTPAllowHost: valid exact host:port values pass flag
// validation (including repeated flags and IPv6 literals); the run then stops
// at the missing runtime configuration, which proves the flags were accepted.
func TestServeAcceptsGitHTTPAllowHost(t *testing.T) {
	var stdout, stderr strings.Builder
	code := run([]string{
		"serve", "--data-dir", t.TempDir(),
		"--git-http-allow-host", "127.0.0.1:8080",
		"--git-http-allow-host", "[::1]:9090",
		"--runtime-config", filepath.Join(t.TempDir(), "absent.json"),
	}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stderr=%q)", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "运行时配置") {
		t.Fatalf("serve stopped before the runtime config check: stderr=%q", stderr.String())
	}
}

// TestGitAskpassSubcommand: the hidden __git-askpass subcommand answers git's
// username/password prompts from the token file and is not advertised in the
// user-visible usage.
func TestGitAskpassSubcommand(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "github_ro")
	if err := os.WriteFile(tokenFile, []byte("luwu-bot\ntoken-value-123\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	t.Setenv("LUWU_GIT_ASKPASS_TOKEN_FILE", tokenFile)

	var stdout, stderr strings.Builder
	if code := run([]string{"__git-askpass", "Username for 'https://example.com': "},
		&stdout, &stderr); code != 0 || stdout.String() != "luwu-bot\n" {
		t.Fatalf("username prompt: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"__git-askpass", "Password for 'https://example.com': "},
		&stdout, &stderr); code != 0 || stdout.String() != "token-value-123\n" {
		t.Fatalf("password prompt: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"__git-askpass", "Enter PIN: "}, &stdout, &stderr); code == 0 || stdout.String() != "" {
		t.Fatalf("unknown prompt: code=%d stdout=%q", code, stdout.String())
	}

	var usageText strings.Builder
	usage(&usageText)
	if strings.Contains(usageText.String(), "__git-askpass") {
		t.Fatalf("usage advertises the hidden askpass subcommand: %q", usageText.String())
	}
	if !strings.Contains(usageText.String(), "--git-http-allow-host") {
		t.Fatalf("usage does not mention --git-http-allow-host: %q", usageText.String())
	}
}

// TestServeRejectsDisableManagedNodesWithManagedDir: turning managed nodes off
// while also naming a managed directory is a contradiction; the service stops
// with the usage exit code before opening anything.
func TestServeRejectsDisableManagedNodesWithManagedDir(t *testing.T) {
	for _, extra := range [][]string{
		{"--disable-managed-nodes", "--managed-nodes-dir", t.TempDir()},
		{"--managed-nodes-dir", t.TempDir(), "--disable-managed-nodes"},
	} {
		args := append([]string{"serve", "--data-dir", t.TempDir()}, extra...)
		var stdout, stderr strings.Builder
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Fatalf("%v: exit code = %d, want 2 (stderr=%q)", extra, code, stderr.String())
		}
		if !strings.Contains(stderr.String(), "--disable-managed-nodes") ||
			!strings.Contains(stderr.String(), "--managed-nodes-dir") {
			t.Fatalf("%v: stderr does not name both flags: %q", extra, stderr.String())
		}
	}
}

// TestUsageMentionsDisableManagedNodes: the flag that turns managed nodes off
// is part of the serve usage text.
func TestUsageMentionsDisableManagedNodes(t *testing.T) {
	var usageText strings.Builder
	usage(&usageText)
	if !strings.Contains(usageText.String(), "--disable-managed-nodes") {
		t.Fatalf("usage does not mention --disable-managed-nodes: %q", usageText.String())
	}
	if !strings.Contains(usageText.String(), "--managed-nodes-dir") {
		t.Fatalf("usage does not mention --managed-nodes-dir: %q", usageText.String())
	}
}

// TestServeDisableManagedNodesIsAccepted: with --disable-managed-nodes the
// flag passes validation and the run stops at the runtime configuration check,
// like any other accepted serve option.
func TestServeDisableManagedNodesIsAccepted(t *testing.T) {
	var stdout, stderr strings.Builder
	dataDir := t.TempDir()
	code := run([]string{
		"serve", "--data-dir", dataDir,
		"--disable-managed-nodes",
		"--runtime-config", filepath.Join(t.TempDir(), "absent.json"),
	}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stderr=%q)", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "运行时配置") {
		t.Fatalf("serve stopped before the runtime config check: stderr=%q", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(dataDir, "managed")); !os.IsNotExist(err) {
		t.Fatalf("--disable-managed-nodes still created the managed directory: %v", err)
	}
}
