package managedssh

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestProfileRefusesWhatItCannotUse covers the fields a profile may carry. Each
// of these is a shape that would otherwise reach ssh's own command line or the
// managed directory as a path, so each is refused where it is registered.
func TestProfileRefusesWhatItCannotUse(t *testing.T) {
	base := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if _, err := base.normalized(); err != nil {
		t.Fatalf("the base profile must be usable: %v", err)
	}

	cases := []struct {
		name string
		edit func(*Profile)
		want string
	}{
		{"主机是 ssh 选项", func(p *Profile) { p.Host = "-oProxyCommand=sh" }, "主机名"},
		{"主机带用户", func(p *Profile) { p.Host = "root@box" }, "主机名"},
		{"主机带端口", func(p *Profile) { p.Host = "box:22" }, "主机名"},
		{"主机带通配符", func(p *Profile) { p.Host = "*.example.invalid" }, "主机名"},
		{"主机只有空白", func(p *Profile) { p.Host = " " }, "主机名"},
		{"用户名带空格", func(p *Profile) { p.User = "de ploy" }, "用户名"},
		{"用户名是选项", func(p *Profile) { p.User = "-lroot" }, "用户名"},
		{"凭据是路径", func(p *Profile) { p.CredentialRef = "../keys/id" }, "凭据引用"},
		{"凭据是绝对路径", func(p *Profile) { p.CredentialRef = "/etc/shadow" }, "凭据引用"},
		{"凭据是内联私钥", func(p *Profile) { p.CredentialRef = "-----BEGIN" }, "凭据引用"},
		{"凭据为空", func(p *Profile) { p.CredentialRef = "" }, "凭据引用"},
		{"主机公钥是弱算法", func(p *Profile) { p.HostKey = "ssh-dss AAAAB3NzaC1kc3MAAACBAP" }, "算法"},
		{"主机公钥只有一段", func(p *Profile) { p.HostKey = "ssh-ed25519" }, "主机公钥"},
		{"主机公钥不是 base64", func(p *Profile) { p.HostKey = "ssh-ed25519 !!!not-base64!!!" }, "base64"},
		{"根目录是相对路径", func(p *Profile) { p.Root = "srv/luwu" }, "绝对路径"},
		{"根目录带点段", func(p *Profile) { p.Root = "/srv/luwu/../etc" }, ".."},
		{"根目录为空", func(p *Profile) { p.Root = "" }, "根目录"},
		{"端口越界", func(p *Profile) { p.Port = 70000 }, "端口"},
		{"端口是负的", func(p *Profile) { p.Port = -1 }, "端口"},
		{"节点标识是空的", func(p *Profile) { p.NodeID = "" }, "节点标识"},
		{"连接引用带空格", func(p *Profile) { p.ConnectionRef = "managed node" }, "连接引用"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := base
			tc.edit(&p)
			_, err := p.normalized()
			if err == nil {
				t.Fatalf("%+v 被接受了", p)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

// TestProfileFillsTheDefaultPort: an operator who did not write a port means the
// SSH port, and the known_hosts entry follows the port that is actually used.
func TestProfileFillsTheDefaultPort(t *testing.T) {
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	p.Port = 0
	norm, err := p.normalized()
	if err != nil {
		t.Fatalf("normalized: %v", err)
	}
	if norm.Port != defaultSSHPort {
		t.Fatalf("port = %d, want %d", norm.Port, defaultSSHPort)
	}
	if got := knownHostsPattern("box.example.invalid", 22); got != "box.example.invalid" {
		t.Fatalf("known_hosts host = %q", got)
	}
	if got := knownHostsPattern("box.example.invalid", 2222); got != "[box.example.invalid]:2222" {
		t.Fatalf("known_hosts host on a port = %q", got)
	}
}

// TestParseHostKeyTakesAWholeLineAndDropsTheHost: an operator pastes what their
// own ssh printed. The host name in front of the key is dropped; the key is
// checked exactly as a bare line.
func TestParseHostKeyTakesAWholeLineAndDropsTheHost(t *testing.T) {
	got, err := ParseHostKey("box.example.invalid " + testHostKey)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got != testHostKey {
		t.Fatalf("host key = %q, want %q", got, testHostKey)
	}
	// The canonical form is what Register stores, so two spellings of the same
	// key are the same pin.
	norm, err := ParseHostKey("  " + testHostKey + "  ")
	if err != nil || norm != testHostKey {
		t.Fatalf("parse with spaces = %q (%v)", norm, err)
	}
}

// TestScanTargetNeedsOnlyHostAndPort: a profile that has not been completed yet
// can still be scanned, because a scan happens before there is anything to pin.
func TestScanTargetNeedsOnlyHostAndPort(t *testing.T) {
	p := Profile{Host: "box.example.invalid"}
	host, port, err := p.scanTarget()
	if err != nil {
		t.Fatalf("scan target: %v", err)
	}
	if host != "box.example.invalid" || port != defaultSSHPort {
		t.Fatalf("scan target = %s:%d", host, port)
	}
	if _, _, err := (Profile{Host: "-oProxyCommand=sh"}).scanTarget(); err == nil {
		t.Fatal("a host that reads as an ssh option was scanned")
	}
}

// TestCredentialFileRefusesALinkOutOfTheManagedDirectory: a key under DIR/keys
// that resolves outside it is exactly the shape that turns "one staged key" into
// "any file this service can read".
func TestCredentialFileRefusesALinkOutOfTheManagedDirectory(t *testing.T) {
	m, _, dir := testManager(t)
	writeKey(t, dir, "good", 0o600)

	outside := filepath.Join(t.TempDir(), "escape")
	if err := os.WriteFile(outside, []byte("not a key of ours"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	link := filepath.Join(dir, KeysDir, "escaping")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := m.credentialFile("escaping"); err == nil {
		t.Fatal("a credential link out of the managed directory was used")
	} else if !strings.Contains(err.Error(), "托管目录之外") {
		t.Fatalf("error = %v", err)
	}

	// A link that stays inside the directory is followed, and the file it
	// resolves to is what ssh is given.
	inside := filepath.Join(dir, KeysDir, "aliased")
	if err := os.Symlink(filepath.Join(dir, KeysDir, "good"), inside); err != nil {
		t.Fatalf("symlink inside: %v", err)
	}
	path, err := m.credentialFile("aliased")
	if err != nil {
		t.Fatalf("an in-directory link was refused: %v", err)
	}
	if path != resolved(t, filepath.Join(dir, KeysDir, "good")) {
		t.Fatalf("resolved path = %q", path)
	}
}

// TestCredentialFileRefusesALooseKey: a key the whole machine can read is not a
// credential an operator staged.
func TestCredentialFileRefusesALooseKey(t *testing.T) {
	m, _, dir := testManager(t)
	writeKey(t, dir, "loose", 0o644)
	if _, err := m.credentialFile("loose"); err == nil {
		t.Fatal("a world readable key was accepted")
	} else if !strings.Contains(err.Error(), "权限") {
		t.Fatalf("error = %v", err)
	}
	if _, err := m.credentialFile("absent"); err == nil {
		t.Fatal("a missing key was accepted")
	}
}
