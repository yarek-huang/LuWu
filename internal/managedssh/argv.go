package managedssh

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// This file is the whole of what this package can ever run on a managed node:
// one fixed argv builder and five fixed remote commands.
//
// Nothing here takes a command from a caller. The remote command is one of the
// constants below, byte for byte, and the only values the ssh client receives
// are the host, the port, the login name, the identity file and the managed
// known_hosts — all of them checked by Register and again before use.

// The remote commands. Each is a complete literal: no field of any request, no
// path and no version is ever concatenated into a command line. Everything the
// node agent needs travels in the JSON body on stdin.
const (
	// cmdNodeAgent runs the node agent this service installed. The managed bin
	// directory is put on PATH first, so the agent finds the tools that live
	// next to it.
	cmdNodeAgent = `PATH="` + remoteBinDir + `:$PATH" exec "` + remoteNodeAgent + `"`

	// cmdHCConnect opens the pinned runtime's own byte bridge. It runs the hc
	// under the managed bin directory by its absolute path, so a node without
	// that release fails instead of quietly using whatever `hc` a system PATH
	// happens to offer. The directory is on PATH as well, because the release
	// looks for the tools it ships beside itself.
	cmdHCConnect = `PATH="` + remoteBinDir + `:$PATH" exec "` + remoteHCPath + `" connect`

	// cmdPlatform reads the node's kernel and machine, and nothing else.
	cmdPlatform = `uname -s; uname -m`

	// cmdReceive stages the node agent into a private temporary file under the
	// managed bin directory and prints that file's own digest. It changes
	// nothing that is already installed: the agent in place is untouched until
	// its replacement has been verified.
	cmdReceive = `set -eu
umask 077
` + remoteBinGuards + `
t="$b/.` + NodeAgentName + `.incoming"
rm -f "$t"
set -C
cat > "$t"
set +C
chmod 700 "$t"
if command -v sha256sum >/dev/null 2>&1; then sha256sum "$t"; else shasum -a 256 "$t"; fi`

	// cmdInstall moves the verified file into place with one rename, so a reader
	// sees either the previous agent or the new one — never half of either.
	cmdInstall = `set -eu
` + remoteBinGuards + `
mv -f "$b/.` + NodeAgentName + `.incoming" "$b/` + NodeAgentName + `"`

	// cmdDiscard removes a staged file whose digest did not match. It removes
	// the name, never what a name might point at: rm on a symbolic link removes
	// the link.
	cmdDiscard = `set -eu
rm -f "` + remoteBinDir + `/.` + NodeAgentName + `.incoming"`
)

// remoteBinGuards is the check every writing remote command runs before it
// touches the managed bin directory, and it defines `b` for what follows.
//
// The directory is on the node, where somebody else may have put a link in the
// way: a `bin` that is a symbolic link, or a path that leaves the login user's
// home directory, would make this service write wherever the link points. So
// the check comes before anything is created — an existing symbolic link is
// refused rather than followed — and afterwards the directory has to physically
// resolve inside $HOME and belong to the login user. Anything else ends the
// command with its own exit code; nothing is written.
const remoteBinGuards = `b="` + remoteBinDir + `"
p="` + remoteBinParent + `"
if [ -L "$b" ] || [ -L "$p" ]; then echo 'luwu: managed bin is a symbolic link' >&2; exit 4; fi
if [ -e "$b" ] && [ ! -d "$b" ]; then echo 'luwu: managed bin is not a directory' >&2; exit 4; fi
if [ -e "$p" ] && [ ! -d "$p" ]; then echo 'luwu: managed bin parent is not a directory' >&2; exit 4; fi
mkdir -p "$b"
home=$(cd "$HOME" && pwd -P)
real=$(cd "$b" && pwd -P)
case "$real" in "$home"/?*) ;; *) echo 'luwu: managed bin escapes the home directory' >&2; exit 5 ;; esac
if [ "$(id -u)" != "$(stat -c %u "$real" 2>/dev/null || echo unreadable)" ]; then echo 'luwu: managed bin is not owned by the login user' >&2; exit 6; fi`

// quoteOption quotes a value that goes inside one ssh -o option. The managed
// directory was checked by New and an identity file name by Profile, so neither
// can carry a quote or a newline; quoting is what keeps a space in a directory
// name from turning into a second option.
func quoteOption(value string) string {
	return `"` + value + `"`
}

// identityArgs says how the ssh client authenticates. There are two forms and
// only two: the ssh-agent of the account this service runs as, or one key file
// under the managed directory. The operator's own keys are never offered: with
// -F pinned to an empty device no identity file from a home directory exists,
// and the agent is explicitly disabled whenever a named key is used.
func (m *Manager) identityArgs(p Profile) ([]string, error) {
	if p.CredentialRef == agentCredential {
		return []string{
			"-o", "IdentitiesOnly=no",
			"-o", "IdentityAgent=SSH_AUTH_SOCK",
			"-o", "IdentityFile=none",
		}, nil
	}
	path, err := m.credentialFile(p.CredentialRef)
	if err != nil {
		return nil, err
	}
	return []string{
		"-o", "IdentitiesOnly=yes",
		"-o", "IdentityAgent=none",
		"-o", "IdentityFile=" + quoteOption(path),
	}, nil
}

// credentialFile resolves one credential reference to the file ssh may read.
//
// The check is done with Lstat, not Stat: a symbolic link under DIR/keys that
// resolves outside the managed keys directory is exactly the shape that turns
// "one staged key" into "any file this service can read", so an escaping link is
// refused. A link that stays inside the directory is followed and the resolved
// file is what ssh is given, so what was checked is what ssh reads.
func (m *Manager) credentialFile(ref string) (string, error) {
	keysDir := filepath.Join(m.dir, KeysDir)
	realKeys, err := filepath.EvalSymlinks(keysDir)
	if err != nil {
		return "", fmt.Errorf("managedssh: 托管凭据目录 %s 不可用: %w", keysDir, err)
	}
	if info, err := os.Stat(realKeys); err != nil || !info.IsDir() {
		return "", fmt.Errorf("managedssh: %s 不是托管凭据目录", keysDir)
	}
	path := filepath.Join(realKeys, ref)
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("managedssh: 读不到凭据 %s/%s: %w", KeysDir, ref, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		resolved, lerr := filepath.EvalSymlinks(path)
		if lerr != nil {
			return "", fmt.Errorf("managedssh: 凭据 %s/%s 是断开的符号链接: %w", KeysDir, ref, lerr)
		}
		if !within(realKeys, resolved) {
			return "", fmt.Errorf("managedssh: 凭据 %s/%s 指向托管目录之外，拒绝", KeysDir, ref)
		}
		path = resolved
		if info, err = os.Stat(path); err != nil {
			return "", fmt.Errorf("managedssh: 读不到凭据 %s/%s: %w", KeysDir, ref, err)
		}
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("managedssh: 凭据 %s/%s 不是普通文件", KeysDir, ref)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("managedssh: 凭据 %s/%s 权限 %#o 过宽，应为 0600", KeysDir, ref, perm)
	}
	return path, nil
}

// within says whether one resolved path is inside a resolved directory. Both
// are already physical paths, so this is a plain prefix check on whole path
// elements: /a/keys-old is not inside /a/keys.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// argv builds the one argv this package will ever run for one profile: the
// OpenSSH client, the pinned options, the credential, and one fixed remote
// command.
//
// Every element is either a constant of this file or a field that Register
// checked, and the remote command is a literal passed in by the caller from the
// constants above. There is no caller-supplied command, argument, path or port
// anywhere in it.
func (m *Manager) argv(p Profile, remote string) ([]string, error) {
	norm, err := p.normalized()
	if err != nil {
		return nil, err
	}
	ident, err := m.identityArgs(norm)
	if err != nil {
		return nil, err
	}
	if remote == "" {
		return nil, fmt.Errorf("managedssh: 节点 %q 的远程命令为空", norm.NodeID)
	}
	ssh, _ := m.bins()

	argv := []string{
		ssh,
		// The operator's own ssh configuration is not read at all: nothing in
		// it — a ProxyCommand, a LocalCommand, an IdentityFile, a relaxed
		// StrictHostKeyChecking — can act on this connection.
		"-F", os.DevNull,
		// A byte channel, not a terminal.
		"-T",
		// Nobody is at the keyboard: no password, passphrase or host key prompt.
		"-o", "BatchMode=yes",
		// A host key that is unknown or changed fails; it is never accepted.
		"-o", "StrictHostKeyChecking=yes",
		// The managed known_hosts is the only one read, and the only one
		// written: GlobalKnownHostsFile is a device that does not store.
		"-o", "UserKnownHostsFile=" + quoteOption(m.knownHostsPath()),
		"-o", "GlobalKnownHostsFile=" + os.DevNull,
		"-o", "CheckHostIP=no",
		"-o", "HashKnownHosts=no",
		"-o", "UpdateHostKeys=no",
		"-o", "LogLevel=ERROR",
		"-o", "ConnectTimeout=5",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		// No forwarding of anything: no agent, no display, no local port.
		"-o", "ForwardAgent=no",
		"-o", "ForwardX11=no",
		"-o", "ForwardX11Trusted=no",
		"-o", "ClearAllForwardings=yes",
		// Nothing is executed on this side, and no tunnel is stood up.
		"-o", "PermitLocalCommand=no",
		"-o", "Tunnel=no",
		"-o", "ProxyCommand=none",
		"-o", "ProxyJump=none",
		// The lifetime of this connection is its own, not a shared master's.
		"-o", "ControlMaster=no",
		"-o", "ControlPath=none",
		"-o", "RequestTTY=no",
	}
	argv = append(argv, ident...)
	argv = append(argv,
		"-p", strconv.Itoa(norm.Port),
		"-l", norm.User,
		// The host comes after the options and is the only positional value
		// before the command; checkHost keeps it from reading as one.
		norm.Host,
		remote,
	)
	return argv, nil
}
