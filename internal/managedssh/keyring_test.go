package managedssh

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestGenerateKeyWritesOpenSSHKeyPair: the generated pair has the right
// permissions and is a real OpenSSH Ed25519 key: ssh-keygen derives the same
// public key from the private half and reads the same SHA256 fingerprint.
func TestGenerateKeyWritesOpenSSHKeyPair(t *testing.T) {
	dir := t.TempDir()
	info, err := GenerateKey(dir, "luwu-test")
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	if info.Name != "luwu-test" || !info.Managed {
		t.Fatalf("info = %+v", info)
	}
	if !strings.HasPrefix(info.PublicKey, "ssh-ed25519 ") || !strings.HasSuffix(info.PublicKey, " luwu:luwu-test") {
		t.Fatalf("PublicKey = %q", info.PublicKey)
	}
	if !strings.HasPrefix(info.Fingerprint, "SHA256:") {
		t.Fatalf("Fingerprint = %q", info.Fingerprint)
	}
	if !strings.Contains(info.AuthorizedKeysCmd, info.PublicKey) ||
		!strings.Contains(info.AuthorizedKeysCmd, ">> ~/.ssh/authorized_keys") {
		t.Fatalf("AuthorizedKeysCmd = %q", info.AuthorizedKeysCmd)
	}
	if strings.Contains(info.AuthorizedKeysCmd, "\n") {
		t.Fatalf("AuthorizedKeysCmd contains a newline: %q", info.AuthorizedKeysCmd)
	}

	privPath := filepath.Join(dir, KeysDir, "luwu-test")
	pubPath := privPath + ".pub"
	privInfo, err := os.Stat(privPath)
	if err != nil {
		t.Fatalf("stat private key: %v", err)
	}
	if perm := privInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("private key permissions = %#o, want 0600", perm)
	}
	pubInfo, err := os.Stat(pubPath)
	if err != nil {
		t.Fatalf("stat public key: %v", err)
	}
	if perm := pubInfo.Mode().Perm(); perm != 0o644 {
		t.Fatalf("public key permissions = %#o, want 0644", perm)
	}
	pubBytes, err := os.ReadFile(pubPath)
	if err != nil {
		t.Fatalf("read public key: %v", err)
	}
	if string(pubBytes) != info.PublicKey+"\n" {
		t.Fatalf("public key file = %q, want %q", pubBytes, info.PublicKey+"\n")
	}
	privBytes, err := os.ReadFile(privPath)
	if err != nil {
		t.Fatalf("read private key: %v", err)
	}
	if !strings.HasPrefix(string(privBytes), "-----BEGIN OPENSSH PRIVATE KEY-----") {
		t.Fatalf("private key is not OpenSSH PEM: %q", privBytes[:min(len(privBytes), 60)])
	}

	// No key material may appear in the returned info's JSON beyond the public
	// half: the private key is never part of it.
	encoded, err := json.Marshal(info)
	if err != nil {
		t.Fatalf("marshal info: %v", err)
	}
	if strings.Contains(string(encoded), "PRIVATE KEY") {
		t.Fatalf("SSHKeyInfo leaks private key material: %s", encoded)
	}

	sshKeygen, lookErr := exec.LookPath("ssh-keygen")
	if lookErr != nil {
		t.Skip("ssh-keygen not available; skipping wire format cross-check")
	}
	out, err := exec.Command(sshKeygen, "-y", "-f", privPath).Output()
	if err != nil {
		t.Fatalf("ssh-keygen -y rejected the generated private key: %v", err)
	}
	derived := strings.Fields(string(out))
	if len(derived) < 2 {
		t.Fatalf("ssh-keygen -y output = %q", out)
	}
	want := strings.Fields(info.PublicKey)
	if derived[0] != want[0] || derived[1] != want[1] {
		t.Fatalf("ssh-keygen derived %v, info has %v", derived, want[:2])
	}
	fpOut, err := exec.Command(sshKeygen, "-lf", pubPath).Output()
	if err != nil {
		t.Fatalf("ssh-keygen -lf rejected the generated public key: %v", err)
	}
	if !strings.Contains(string(fpOut), info.Fingerprint) {
		t.Fatalf("ssh-keygen -lf = %q, want fingerprint %s", fpOut, info.Fingerprint)
	}
}

// TestGenerateKeyRefusesOverwriteAndBadNames: an existing key is never
// replaced, and a name that could escape the directory, name the reserved
// agent credential or be hidden is refused.
func TestGenerateKeyRefusesOverwriteAndBadNames(t *testing.T) {
	dir := t.TempDir()
	if _, err := GenerateKey(dir, "keepme"); err != nil {
		t.Fatalf("first GenerateKey: %v", err)
	}
	before, err := os.ReadFile(filepath.Join(dir, KeysDir, "keepme"))
	if err != nil {
		t.Fatalf("read private key: %v", err)
	}
	if _, err := GenerateKey(dir, "keepme"); err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("second GenerateKey error = %v, want one mentioning 已存在", err)
	}
	after, err := os.ReadFile(filepath.Join(dir, KeysDir, "keepme"))
	if err != nil {
		t.Fatalf("read private key: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("refused GenerateKey modified the existing private key")
	}

	for _, name := range []string{"", "agent", "../escape", "a/b", ".hidden", "bad name", "a\nb", strings.Repeat("a", 65)} {
		if _, err := GenerateKey(dir, name); err == nil {
			t.Errorf("GenerateKey accepted invalid name %q", name)
		}
	}
	for _, badDir := range []string{"", "  ", dir + "/bad\"dir"} {
		if _, err := GenerateKey(badDir, "x"); err == nil {
			t.Errorf("GenerateKey accepted invalid dir %q", badDir)
		}
	}
}

// TestListKeysDescribesManagedAndExternalKeys: a managed key is reported from
// its .pub file, an external key with only a private half is reported with its
// derived public key, and nothing skips the filter (dot files, .pub, symlinks,
// reserved names) shows up. The private bytes never leave the call.
func TestListKeysDescribesManagedAndExternalKeys(t *testing.T) {
	dir := t.TempDir()
	empty, err := ListKeys(dir)
	if err != nil || len(empty) != 0 {
		t.Fatalf("ListKeys on missing dir = %v, %v; want empty, nil", empty, err)
	}

	generated, err := GenerateKey(dir, "beta")
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	if _, err := GenerateKey(dir, "alpha"); err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	keysDir := filepath.Join(dir, KeysDir)

	// An external key: private half only, no .pub. Its public half is
	// derived, and Managed stays false.
	tmpKeys := t.TempDir()
	if _, err := GenerateKey(tmpKeys, "ext"); err != nil {
		t.Fatalf("GenerateKey external: %v", err)
	}
	extPriv, err := os.ReadFile(filepath.Join(tmpKeys, KeysDir, "ext"))
	if err != nil {
		t.Fatalf("read external key: %v", err)
	}
	if err := os.WriteFile(filepath.Join(keysDir, "extkey"), extPriv, 0o600); err != nil {
		t.Fatalf("stage external key: %v", err)
	}
	// An unparseable private key with no .pub: reported by name only.
	if err := os.WriteFile(filepath.Join(keysDir, "opaque"), []byte("not a key\n"), 0o600); err != nil {
		t.Fatalf("stage opaque key: %v", err)
	}
	// Entries the listing must skip.
	if err := os.WriteFile(filepath.Join(keysDir, ".tmp123"), []byte("x"), 0o600); err != nil {
		t.Fatalf("stage temp: %v", err)
	}
	if err := os.WriteFile(filepath.Join(keysDir, "agent"), []byte("x"), 0o600); err != nil {
		t.Fatalf("stage agent: %v", err)
	}
	if err := os.Symlink(filepath.Join(keysDir, "beta"), filepath.Join(keysDir, "link")); err != nil {
		t.Fatalf("stage symlink: %v", err)
	}
	if err := os.Mkdir(filepath.Join(keysDir, "subdir"), 0o700); err != nil {
		t.Fatalf("stage dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(keysDir, "beta.pub"), []byte(generated.PublicKey+"\n"), 0o644); err != nil {
		t.Fatalf("rewrite pub: %v", err)
	}

	keys, err := ListKeys(dir)
	if err != nil {
		t.Fatalf("ListKeys: %v", err)
	}
	names := make([]string, 0, len(keys))
	for _, k := range keys {
		names = append(names, k.Name)
	}
	if got, want := strings.Join(names, ","), "alpha,beta,extkey,opaque"; got != want {
		t.Fatalf("ListKeys names = %q, want %q", got, want)
	}
	byName := map[string]SSHKeyInfo{}
	for _, k := range keys {
		byName[k.Name] = k
	}
	if k := byName["beta"]; !k.Managed || k.PublicKey != generated.PublicKey || k.Fingerprint != generated.Fingerprint {
		t.Fatalf("beta = %+v, want %+v", k, generated)
	}
	if k := byName["extkey"]; k.Managed || !strings.HasPrefix(k.PublicKey, "ssh-ed25519 ") ||
		!strings.HasPrefix(k.Fingerprint, "SHA256:") || k.AuthorizedKeysCmd == "" {
		t.Fatalf("extkey = %+v", k)
	}
	if k := byName["opaque"]; k.Managed || k.PublicKey != "" || k.Fingerprint != "" || k.AuthorizedKeysCmd != "" {
		t.Fatalf("opaque = %+v", k)
	}
	for _, k := range keys {
		if k.Name == "beta" && k.PublicKey == "" {
			t.Fatal("managed key has no public key")
		}
	}
	// The listing must never carry private bytes.
	encoded, err := json.Marshal(keys)
	if err != nil {
		t.Fatalf("marshal keys: %v", err)
	}
	if strings.Contains(string(encoded), "PRIVATE KEY") {
		t.Fatalf("ListKeys leaks private key material: %s", encoded)
	}
	privBytes, err := os.ReadFile(filepath.Join(keysDir, "beta"))
	if err != nil {
		t.Fatalf("read beta private key: %v", err)
	}
	if strings.Contains(string(encoded), string(bytes.SplitN(privBytes, []byte("\n"), 3)[1])) {
		t.Fatal("ListKeys leaks the private key body")
	}
}

// TestSaveAndListTokens: a token file is written 0600 with the user name on
// line one and the token on line two, listing returns only the user name, and
// bad content is refused.
func TestSaveAndListTokens(t *testing.T) {
	dir := t.TempDir()
	empty, err := ListTokens(dir)
	if err != nil || len(empty) != 0 {
		t.Fatalf("ListTokens on missing dir = %v, %v; want empty, nil", empty, err)
	}

	const secret = "ghp_super_secret_token_value"
	info, err := SaveToken(dir, "github", "luwu-bot\n", secret+"\r\n")
	if err != nil {
		t.Fatalf("SaveToken: %v", err)
	}
	if info != (TokenInfo{Name: "github", Username: "luwu-bot"}) {
		t.Fatalf("SaveToken info = %+v", info)
	}
	tokenPath := filepath.Join(dir, TokensDir, "github")
	st, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("token permissions = %#o, want 0600", perm)
	}
	raw, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	if string(raw) != "luwu-bot\n"+secret+"\n" {
		t.Fatalf("token file = %q", raw)
	}
	dirInfo, err := os.Stat(filepath.Join(dir, TokensDir))
	if err != nil {
		t.Fatalf("stat tokens dir: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("tokens dir permissions = %#o, want 0700", perm)
	}

	// Update the same name: the file is replaced, not appended.
	if _, err := SaveToken(dir, "github", "luwu-bot2", "second-secret"); err != nil {
		t.Fatalf("SaveToken update: %v", err)
	}
	raw, _ = os.ReadFile(tokenPath)
	if string(raw) != "luwu-bot2\nsecond-secret\n" {
		t.Fatalf("updated token file = %q", raw)
	}
	if _, err := SaveToken(dir, "gitee", "gitee-user", "gitee-secret"); err != nil {
		t.Fatalf("SaveToken gitee: %v", err)
	}

	tokens, err := ListTokens(dir)
	if err != nil {
		t.Fatalf("ListTokens: %v", err)
	}
	if len(tokens) != 2 || tokens[0] != (TokenInfo{Name: "gitee", Username: "gitee-user"}) ||
		tokens[1] != (TokenInfo{Name: "github", Username: "luwu-bot2"}) {
		t.Fatalf("ListTokens = %+v", tokens)
	}
	encoded, err := json.Marshal(tokens)
	if err != nil {
		t.Fatalf("marshal tokens: %v", err)
	}
	if strings.Contains(string(encoded), "secret") {
		t.Fatalf("ListTokens leaks a token: %s", encoded)
	}

	bad := []struct{ name, user, token string }{
		{"agent", "u", "t"},
		{"../x", "u", "t"},
		{"", "u", "t"},
		{"x", "", "t"},
		{"x", "u", ""},
		{"x", "u\nser", "t"},
		{"x", "u", "to\nken"},
		{"x", "u", "to\rken"},
		{"x", "u\x00", "t"},
		{"x", "u", "t\x1b"},
		{"x", "u", "t\x7f"},
		{"x", "u", "t\rrest"},
		{"x", strings.Repeat("u", 5000), strings.Repeat("t", 4000)},
	}
	for _, c := range bad {
		if _, err := SaveToken(dir, c.name, c.user, c.token); err == nil {
			t.Errorf("SaveToken accepted invalid input name=%q user=%q token=%q", c.name, c.user, c.token)
		}
	}
}

// TestBootstrapDirIdempotentAndTrustsGitHosts: the first bootstrap creates the
// directories, the default key and the git host keys; the GitHub ed25519 key
// is trusted on port 22 under the published fingerprint; a second bootstrap
// leaves everything alone and keeps a user-confirmed host key.
func TestBootstrapDirIdempotentAndTrustsGitHosts(t *testing.T) {
	dir := t.TempDir()
	if err := BootstrapDir(dir); err != nil {
		t.Fatalf("BootstrapDir: %v", err)
	}
	for _, sub := range []string{"", KeysDir, TokensDir} {
		st, err := os.Stat(filepath.Join(dir, sub))
		if err != nil || !st.IsDir() {
			t.Fatalf("dir %q missing: %v", sub, err)
		}
		if perm := st.Mode().Perm(); perm != 0o700 {
			t.Fatalf("dir %q permissions = %#o, want 0700", sub, perm)
		}
	}
	keyPath := filepath.Join(dir, KeysDir, DefaultKeyName)
	privBefore, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("default key missing: %v", err)
	}
	st, err := os.Stat(filepath.Join(dir, GitKnownHostsFile))
	if err != nil {
		t.Fatalf("git_known_hosts missing: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o644 {
		t.Fatalf("git_known_hosts permissions = %#o, want 0644", perm)
	}

	trusted, pinned, err := IsGitHostTrusted(dir, "github.com", 22)
	if err != nil || !trusted {
		t.Fatalf("github.com:22 trusted = %v, %v", trusted, err)
	}
	if fp, ferr := HostKeyFingerprint(pinned); ferr != nil || fp != "SHA256:+DiY3wvvV6TuJJhbpZisF/zLDA0zPMSvHdkr4UvCOqU" {
		t.Fatalf("github.com ed25519 fingerprint = %q, %v", fp, ferr)
	}
	trusted, _, err = IsGitHostTrusted(dir, "gitee.com", 22)
	if err != nil || !trusted {
		t.Fatalf("gitee.com:22 trusted = %v, %v", trusted, err)
	}
	trusted, _, err = IsGitHostTrusted(dir, "ssh.github.com", 443)
	if err != nil || !trusted {
		t.Fatalf("ssh.github.com:443 trusted = %v, %v", trusted, err)
	}
	if trusted, _, err := IsGitHostTrusted(dir, "example.invalid", 22); err != nil || trusted {
		t.Fatalf("unknown host trusted = %v, %v", trusted, err)
	}
	if trusted, _, err := IsGitHostTrusted(t.TempDir(), "github.com", 22); err != nil || trusted {
		t.Fatalf("missing file trusted = %v, %v", trusted, err)
	}

	// A host key the operator confirmed by hand, then a second bootstrap: the
	// custom entry survives and the default key is untouched.
	customKey := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	if err := EnsureGitHostKey(dir, "git.internal.example", 2222, customKey); err != nil {
		t.Fatalf("EnsureGitHostKey custom: %v", err)
	}
	trusted, pinned, err = IsGitHostTrusted(dir, "git.internal.example", 2222)
	if err != nil || !trusted || pinned != customKey {
		t.Fatalf("custom host trusted = %v, %q, %v", trusted, pinned, err)
	}

	if err := BootstrapDir(dir); err != nil {
		t.Fatalf("second BootstrapDir: %v", err)
	}
	privAfter, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read default key: %v", err)
	}
	if !bytes.Equal(privBefore, privAfter) {
		t.Fatal("second BootstrapDir changed the default key")
	}
	trusted, pinned, err = IsGitHostTrusted(dir, "git.internal.example", 2222)
	if err != nil || !trusted || pinned != customKey {
		t.Fatalf("after second bootstrap custom host trusted = %v, %q, %v", trusted, pinned, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, GitKnownHostsFile))
	if err != nil {
		t.Fatalf("read git_known_hosts: %v", err)
	}
	if n := strings.Count(string(raw), "github.com ssh-ed25519 "); n != 1 {
		t.Fatalf("github.com ssh-ed25519 appears %d times after second bootstrap", n)
	}

	keys, err := ListKeys(dir)
	if err != nil {
		t.Fatalf("ListKeys after bootstrap: %v", err)
	}
	if len(keys) != 1 || keys[0].Name != DefaultKeyName || !keys[0].Managed || keys[0].PublicKey == "" {
		t.Fatalf("keys after bootstrap = %+v", keys)
	}
}

// TestEnsureGitHostKeyReplacesConflictingKeyAndRefusesSymlink: confirming a new
// key for a host replaces the one same algorithm and leaves the other
// algorithms alone; a symbolic link in the file's place is refused.
func TestEnsureGitHostKeyReplacesConflictingKeyAndRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	if err := BootstrapDir(dir); err != nil {
		t.Fatalf("BootstrapDir: %v", err)
	}
	original, err := os.ReadFile(filepath.Join(dir, GitKnownHostsFile))
	if err != nil {
		t.Fatalf("read git_known_hosts: %v", err)
	}
	// Same key again is a no-op.
	if err := EnsureGitHostKey(dir, "github.com", 22, BuiltinGitKnownHosts()[0]); err != nil {
		t.Fatalf("idempotent EnsureGitHostKey: %v", err)
	}
	same, _ := os.ReadFile(filepath.Join(dir, GitKnownHostsFile))
	if !bytes.Equal(original, same) {
		t.Fatal("idempotent EnsureGitHostKey rewrote the file")
	}

	newKey := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	if err := EnsureGitHostKey(dir, "github.com", 22, newKey); err != nil {
		t.Fatalf("replace EnsureGitHostKey: %v", err)
	}
	trusted, pinned, err := IsGitHostTrusted(dir, "github.com", 22)
	if err != nil || !trusted || pinned != newKey {
		t.Fatalf("after replace: trusted=%v pinned=%q err=%v", trusted, pinned, err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, GitKnownHostsFile))
	if strings.Contains(string(raw), "github.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl") {
		t.Fatal("conflicting github.com ssh-ed25519 line was not replaced")
	}
	if !strings.Contains(string(raw), "github.com ecdsa-sha2-nistp256 ") {
		t.Fatal("replacing one algorithm dropped another")
	}
	if strings.Count(string(raw), "github.com ssh-ed25519 ") != 1 {
		t.Fatal("replacement duplicated the github.com ssh-ed25519 line")
	}

	for _, bad := range []struct {
		host string
		port int
		key  string
	}{
		{"", 22, newKey},
		{"bad host", 22, newKey},
		{"-oProxyCommand=x", 22, newKey},
		{"github.com", 70000, newKey},
		{"github.com", -1, newKey},
		{"github.com", 22, "not-a-key"},
	} {
		if err := EnsureGitHostKey(dir, bad.host, bad.port, bad.key); err == nil {
			t.Errorf("EnsureGitHostKey accepted host=%q port=%d key=%q", bad.host, bad.port, bad.key)
		}
	}

	// A symbolic link where git_known_hosts should be is refused, not followed.
	linkDir := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte(""), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.Symlink(target, filepath.Join(linkDir, GitKnownHostsFile)); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if err := EnsureGitHostKey(linkDir, "github.com", 22, newKey); err == nil {
		t.Fatal("EnsureGitHostKey followed a symbolic link")
	}
	if _, _, err := IsGitHostTrusted(linkDir, "github.com", 22); err == nil {
		t.Fatal("IsGitHostTrusted followed a symbolic link")
	}
}

// TestHostKeyFingerprint: the fingerprint helper hashes the decoded key bytes
// (the same thing ssh-keygen hashes) and rejects anything ParseHostKey rejects.
func TestHostKeyFingerprint(t *testing.T) {
	key := BuiltinGitKnownHosts()[0]
	fp, err := HostKeyFingerprint(key)
	if err != nil {
		t.Fatalf("HostKeyFingerprint: %v", err)
	}
	blob, _ := base64.StdEncoding.DecodeString(strings.Fields(key)[2])
	sum := sha256.Sum256(blob)
	if want := "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]); fp != want {
		t.Fatalf("fingerprint = %q, want %q", fp, want)
	}
	if _, err := HostKeyFingerprint("ssh-ed25519 !!!"); err == nil {
		t.Fatal("HostKeyFingerprint accepted invalid base64")
	}
	if _, err := HostKeyFingerprint("ssh-dss AAA"); err == nil {
		t.Fatal("HostKeyFingerprint accepted ssh-dss")
	}
}

// TestAuthorizedKeysCmdQuotesPublicKey: a single quote in a public key cannot
// break out of the printf argument.
func TestAuthorizedKeysCmdQuotesPublicKey(t *testing.T) {
	cmd := authorizedKeysCmd("ssh-ed25519 AAA'evil comment")
	if strings.Contains(cmd, "'ssh-ed25519 AAA'evil comment'") {
		t.Fatalf("single quote not escaped: %q", cmd)
	}
	if !strings.Contains(cmd, `'ssh-ed25519 AAA'\''evil comment'`) {
		t.Fatalf("escaped key not found: %q", cmd)
	}
}

// TestDeleteKeyRemovesPairAndRefusesBadNames: deleting a managed key removes
// both halves, a second delete reports os.ErrNotExist, the reserved "agent"
// name is refused and a symbolic link is never followed.
func TestDeleteKeyRemovesPairAndRefusesBadNames(t *testing.T) {
	dir := t.TempDir()
	if _, err := GenerateKey(dir, "luwu-del"); err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	if err := DeleteKey(dir, "luwu-del"); err != nil {
		t.Fatalf("DeleteKey: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, KeysDir, "luwu-del")); !os.IsNotExist(err) {
		t.Fatalf("private key still present: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, KeysDir, "luwu-del.pub")); !os.IsNotExist(err) {
		t.Fatalf("public key still present: %v", err)
	}
	if err := DeleteKey(dir, "luwu-del"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("second DeleteKey error = %v, want os.ErrNotExist", err)
	}
	if err := DeleteKey(dir, "agent"); err == nil {
		t.Fatal("DeleteKey accepted the reserved agent name")
	}
	if err := DeleteKey(dir, "../evil"); err == nil {
		t.Fatal("DeleteKey accepted an unsafe name")
	}

	// A symbolic link under keys/ is refused rather than followed.
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, KeysDir, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := DeleteKey(dir, "linked"); err == nil {
		t.Fatal("DeleteKey followed a symbolic link")
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "keep" {
		t.Fatalf("outside file was touched: data=%q err=%v", data, err)
	}
}

// TestDeleteTokenRemovesFileAndRefusesBadNames: deleting a token removes its
// file, reports os.ErrNotExist when it is gone already, and never follows a
// symbolic link.
func TestDeleteTokenRemovesFileAndRefusesBadNames(t *testing.T) {
	dir := t.TempDir()
	if _, err := SaveToken(dir, "ci-token", "git", "secret-token-value"); err != nil {
		t.Fatalf("SaveToken: %v", err)
	}
	if err := DeleteToken(dir, "ci-token"); err != nil {
		t.Fatalf("DeleteToken: %v", err)
	}
	tokens, err := ListTokens(dir)
	if err != nil {
		t.Fatalf("ListTokens: %v", err)
	}
	if len(tokens) != 0 {
		t.Fatalf("tokens after delete = %+v, want none", tokens)
	}
	if err := DeleteToken(dir, "ci-token"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("second DeleteToken error = %v, want os.ErrNotExist", err)
	}
	if err := DeleteToken(dir, "agent"); err == nil {
		t.Fatal("DeleteToken accepted the reserved agent name")
	}

	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, TokensDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, TokensDir, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := DeleteToken(dir, "linked"); err == nil {
		t.Fatal("DeleteToken followed a symbolic link")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("outside file was removed: %v", err)
	}
}

// TestListAndRemoveGitKnownHosts: bootstrapped builtin entries are listed with
// the builtin mark, a hand-pinned host shows its own mark and port, and removal
// drops all algorithms or just one without touching anything else.
func TestListAndRemoveGitKnownHosts(t *testing.T) {
	dir := t.TempDir()
	if err := BootstrapDir(dir); err != nil {
		t.Fatalf("BootstrapDir: %v", err)
	}
	hc, err := GenerateKey(dir, "host-pin")
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	hcFields := strings.Fields(hc.PublicKey)
	if err := EnsureGitHostKey(dir, "gitlab.example.com", 2222, hcFields[0]+" "+hcFields[1]); err != nil {
		t.Fatalf("EnsureGitHostKey: %v", err)
	}

	entries, err := ListGitKnownHosts(dir)
	if err != nil {
		t.Fatalf("ListGitKnownHosts: %v", err)
	}
	if len(entries) != len(BuiltinGitKnownHosts())+1 {
		t.Fatalf("entry count = %d, want %d", len(entries), len(BuiltinGitKnownHosts())+1)
	}
	var custom *GitKnownHostEntry
	builtins := 0
	for i := range entries {
		e := entries[i]
		if e.Builtin {
			builtins++
		}
		if e.Host == "gitlab.example.com" {
			custom = &entries[i]
		}
		if e.Fingerprint == "" || !strings.HasPrefix(e.Fingerprint, "SHA256:") {
			t.Fatalf("entry %+v has no fingerprint", e)
		}
	}
	if builtins != len(BuiltinGitKnownHosts()) {
		t.Fatalf("builtin entries = %d, want %d", builtins, len(BuiltinGitKnownHosts()))
	}
	if custom == nil {
		t.Fatal("custom host entry missing")
	}
	if custom.Builtin || custom.Port != 2222 || custom.Pattern != "[gitlab.example.com]:2222" ||
		custom.Algorithm != "ssh-ed25519" || custom.Fingerprint != hc.Fingerprint {
		t.Fatalf("custom entry = %+v", custom)
	}

	// Removing every algorithm of github.com on the default port drops its
	// three builtin lines (port 0 means 22).
	removed, err := RemoveGitKnownHost(dir, "github.com", 0, "")
	if err != nil {
		t.Fatalf("RemoveGitKnownHost github.com: %v", err)
	}
	if removed != 3 {
		t.Fatalf("removed = %d, want 3", removed)
	}
	removed, err = RemoveGitKnownHost(dir, "github.com", 22, "")
	if err != nil {
		t.Fatalf("RemoveGitKnownHost github.com again: %v", err)
	}
	if removed != 0 {
		t.Fatalf("second removed = %d, want 0", removed)
	}

	// One algorithm only: ssh.github.com:443 keeps its ed25519 line.
	removed, err = RemoveGitKnownHost(dir, "ssh.github.com", 443, "ecdsa-sha2-nistp256")
	if err != nil {
		t.Fatalf("RemoveGitKnownHost ssh.github.com: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want 1", removed)
	}
	entries, err = ListGitKnownHosts(dir)
	if err != nil {
		t.Fatalf("ListGitKnownHosts after remove: %v", err)
	}
	foundSSH := false
	for _, e := range entries {
		if e.Host == "github.com" {
			t.Fatalf("github.com still present: %+v", e)
		}
		if e.Host == "ssh.github.com" && e.Port == 443 {
			foundSSH = true
			if e.Algorithm != "ssh-ed25519" {
				t.Fatalf("ssh.github.com left algorithm = %s, want ssh-ed25519", e.Algorithm)
			}
		}
	}
	if !foundSSH {
		t.Fatal("ssh.github.com ed25519 entry was removed with the ecdsa one")
	}
	if _, err := os.Stat(filepath.Join(dir, GitKnownHostsFile)); err != nil {
		t.Fatalf("known hosts file missing: %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, GitKnownHostsFile))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o644 {
		t.Fatalf("known hosts permissions = %#o, want 0644", perm)
	}

	// The custom host entry is still there, and can be removed on its port.
	removed, err = RemoveGitKnownHost(dir, "gitlab.example.com", 2222, "ssh-ed25519")
	if err != nil {
		t.Fatalf("RemoveGitKnownHost custom: %v", err)
	}
	if removed != 1 {
		t.Fatalf("custom removed = %d, want 1", removed)
	}
}

// TestListGitKnownHostsMissingFileAndRawCustomLine: a missing file is an empty
// non-nil list, and a custom single-host line without brackets reads as port 22.
func TestListGitKnownHostsMissingFileAndRawCustomLine(t *testing.T) {
	dir := t.TempDir()
	entries, err := ListGitKnownHosts(dir)
	if err != nil {
		t.Fatalf("ListGitKnownHosts missing: %v", err)
	}
	if entries == nil || len(entries) != 0 {
		t.Fatalf("entries = %#v, want non-nil empty", entries)
	}
	if removed, err := RemoveGitKnownHost(dir, "github.com", 22, ""); err != nil || removed != 0 {
		t.Fatalf("RemoveGitKnownHost missing file = %d, %v; want 0, nil", removed, err)
	}

	hc, err := GenerateKey(dir, "raw-pin")
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	fields := strings.Fields(hc.PublicKey)
	raw := "git.internal.example " + fields[0] + " " + fields[1] + "\n# a comment\n\n"
	if err := os.WriteFile(filepath.Join(dir, GitKnownHostsFile), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err = ListGitKnownHosts(dir)
	if err != nil {
		t.Fatalf("ListGitKnownHosts raw: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %+v, want 1", entries)
	}
	if e := entries[0]; e.Host != "git.internal.example" || e.Port != 22 || e.Builtin || e.Pattern != "git.internal.example" {
		t.Fatalf("entry = %+v", e)
	}
}
