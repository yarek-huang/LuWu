package managedssh

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestArgvIsPinnedAndCarriesNothingFromTheRequest is the shape of what this
// package is willing to run: the operator's own ssh configuration is not read,
// nothing is forwarded, nothing local is executed, the host key is checked
// against the managed known_hosts only, and the remote command is one literal.
func TestArgvIsPinnedAndCarriesNothingFromTheRequest(t *testing.T) {
	m, _, dir := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")

	argv, err := m.argv(p, cmdNodeAgent)
	if err != nil {
		t.Fatalf("argv: %v", err)
	}
	if argv[0] != defaultSSHBinary {
		t.Fatalf("binary = %q", argv[0])
	}
	// -F pinned to the null device: no ~/.ssh/config, so no ProxyCommand, no
	// LocalCommand and no IdentityFile of the operator can act here.
	if !hasFlag(argv, "-F") || argv[indexOf(argv, "-F")+1] != os.DevNull {
		t.Fatalf("argv does not pin the configuration file: %v", argv)
	}
	for _, want := range [][2]string{
		{"BatchMode", "yes"},
		{"StrictHostKeyChecking", "yes"},
		{"GlobalKnownHostsFile", os.DevNull},
		{"UpdateHostKeys", "no"},
		{"ForwardAgent", "no"},
		{"ForwardX11", "no"},
		{"ClearAllForwardings", "yes"},
		{"PermitLocalCommand", "no"},
		{"Tunnel", "no"},
		{"ProxyCommand", "none"},
		{"ProxyJump", "none"},
		{"ControlMaster", "no"},
		{"ControlPath", "none"},
		{"RequestTTY", "no"},
	} {
		if !hasOption(argv, want[0], want[1]) {
			t.Errorf("argv is missing -o %s=%s: %v", want[0], want[1], argv)
		}
	}
	if !hasFlag(argv, "-T") {
		t.Error("argv does not ask for a byte channel (-T)")
	}
	// The managed known_hosts is the only one read.
	known, ok := optionValue(argv, "UserKnownHostsFile")
	if !ok {
		t.Fatal("argv does not name a known_hosts file")
	}
	if known != filepath.Join(dir, KnownHostsFile) {
		t.Fatalf("known_hosts = %q, want the managed one under %q", known, dir)
	}
	// Port, user and host are the last positional values before the command.
	n := len(argv)
	if argv[n-1] != cmdNodeAgent {
		t.Fatalf("remote command = %q", argv[n-1])
	}
	if argv[n-2] != "box.example.invalid" {
		t.Fatalf("host = %q", argv[n-2])
	}
	if !hasFlag(argv, "-l") || argv[indexOf(argv, "-l")+1] != "deploy" {
		t.Fatalf("user is not pinned: %v", argv)
	}
	if !hasFlag(argv, "-p") || argv[indexOf(argv, "-p")+1] != "2222" {
		t.Fatalf("port is not pinned: %v", argv)
	}
	// An agent credential offers the agent and no identity file at all.
	if !hasOption(argv, "IdentityAgent", "SSH_AUTH_SOCK") || !hasOption(argv, "IdentityFile", "none") {
		t.Fatalf("agent credential argv = %v", argv)
	}
}

// TestArgvWithAKeyOffersOnlyThatKey: a named credential is one staged file, and
// the agent is switched off so nothing else can answer for the login. A space in
// the managed directory's path stays one option value.
func TestArgvWithAKeyOffersOnlyThatKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "managed dir")
	m, err := New(dir)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	key := writeKey(t, dir, "deploy", 0o600)

	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	p.CredentialRef = "deploy"
	argv, err := m.argv(p, cmdNodeAgent)
	if err != nil {
		t.Fatalf("argv: %v", err)
	}
	if !hasOption(argv, "IdentitiesOnly", "yes") {
		t.Error("a named key does not pin IdentitiesOnly=yes")
	}
	if !hasOption(argv, "IdentityAgent", "none") {
		t.Error("a named key leaves the agent on")
	}
	got, ok := optionValue(argv, "IdentityFile")
	if !ok || got != resolved(t, key) {
		t.Fatalf("IdentityFile = %q (%v), want %q", got, ok, resolved(t, key))
	}
	if !hasOption(argv, "UserKnownHostsFile", filepath.Join(dir, KnownHostsFile)) {
		t.Fatalf("known_hosts did not keep the quoted path: %v", argv)
	}
}

// TestRemoteCommandsAreLiterals: what runs on the node is a constant of this
// package. Nothing derived from a profile or a request is ever put on a command
// line, and every command that writes checks the managed directory first.
func TestRemoteCommandsAreLiterals(t *testing.T) {
	cmds := map[string]string{
		"node agent": cmdNodeAgent,
		"hc connect": cmdHCConnect,
		"platform":   cmdPlatform,
		"receive":    cmdReceive,
		"install":    cmdInstall,
		"discard":    cmdDiscard,
	}
	for name, cmd := range cmds {
		if strings.ContainsAny(cmd, "\r") {
			t.Errorf("%s carries a carriage return", name)
		}
		if strings.Contains(cmd, "%!") {
			t.Errorf("%s looks like a formatting accident: %q", name, cmd)
		}
	}
	// The managed release is run by its absolute path, so a node without it
	// fails instead of using whatever hc a system PATH offers.
	if !strings.Contains(cmdHCConnect, `exec "`+remoteHCPath+`" connect`) {
		t.Errorf("hc connect does not run the managed release by path: %q", cmdHCConnect)
	}
	if !strings.Contains(cmdHCConnect, `PATH="`+remoteBinDir+`:$PATH"`) {
		t.Errorf("hc connect does not put the managed bin directory on PATH: %q", cmdHCConnect)
	}
	if !strings.Contains(cmdNodeAgent, `exec "`+remoteNodeAgent+`"`) {
		t.Errorf("the node agent is not run by its installed path: %q", cmdNodeAgent)
	}
	// Both writing commands refuse a symbolic link before creating anything.
	for _, cmd := range []string{cmdReceive, cmdInstall} {
		if !strings.Contains(cmd, `if [ -L "$b" ] || [ -L "$p" ]`) {
			t.Errorf("a writing command does not refuse a symbolic link first: %q", cmd)
		}
		if strings.Index(cmd, `[ -L "$b" ]`) > strings.Index(cmd, `mkdir -p "$b"`) {
			t.Errorf("a writing command creates the directory before checking it: %q", cmd)
		}
		if !strings.Contains(cmd, `case "$real" in "$home"/?*)`) {
			t.Errorf("a writing command does not check the directory stays inside $HOME: %q", cmd)
		}
	}
	// Staging is exclusive: cat with noclobber creates the file, so an existing
	// name — a link included — fails instead of being written through.
	if !strings.Contains(cmdReceive, "set -C\ncat > \"$t\"\nset +C") {
		t.Errorf("staging is not exclusive: %q", cmdReceive)
	}
}
