// Package managedssh is the control service's own SSH client for managed nodes:
// a node that has nothing on it but SSH, reached with a fixed argv, a pinned
// host key and a credential the operator staged in the managed directory.
//
// Nothing here reads the operator's own SSH configuration or home directory: no
// ~/.ssh/config, no default identity file, no operator known_hosts. Every input
// comes from a Profile this service registered, every credential is an external
// reference (a key file under DIR/keys or the ssh-agent), and every remote
// command is a fixed literal of this package. No request field is ever
// concatenated into an argv or a remote command line: a path, a package name or
// a host key the browser typed can only travel inside the JSON body the node
// agent reads on stdin.
//
// Layout of the managed directory:
//
//	DIR/keys/<safe name>                     operator staged credentials
//	DIR/known_hosts                          the only known_hosts this package reads
//	DIR/packages/linux-<arch>/luwu-node      the staged node agent
//	DIR/packages/linux-<arch>/luwu-node.sha256
//
// The directory is the whole of what this package owns. It writes nothing
// outside it, and it never touches ~/.ssh.
package managedssh

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Names of what a managed directory holds.
const (
	// KeysDir is where the operator stages the credentials a Profile names.
	KeysDir = "keys"
	// KnownHostsFile is the dedicated known_hosts of managed nodes. It is
	// written by Register and is the only one the ssh client is told about:
	// the operator's own known_hosts is never consulted, so a host key trusted
	// for a terminal session is not silently trusted for a managed node.
	KnownHostsFile = "known_hosts"
	// PackagesDir is where the operator stages the node agent per platform.
	PackagesDir = "packages"
	// NodeAgentName is the file name of the staged node agent.
	NodeAgentName = "luwu-node"
	// CheckSuffix is the digest file that goes with a staged package.
	CheckSuffix = ".sha256"
)

// Platform directories of a staged package. They are named after the platform
// the binary runs on, never after the machine this service happens to run on.
const (
	PlatformLinuxAMD64 = "linux-amd64"
	PlatformLinuxARM64 = "linux-arm64"
)

// Where the node agent lives on a managed node. The path is written with `$HOME`
// on purpose: the remote command that runs it is a fixed literal that the remote
// shell expands, so nothing is interpolated into a command line on this side.
const (
	remoteBinDir    = "$HOME/.local/share/luwu/bin"
	remoteBinParent = "$HOME/.local/share/luwu"
	remoteNodeAgent = remoteBinDir + "/" + NodeAgentName
	// remoteHCPath is the managed release's own hc. A managed connection runs
	// this path, never a `hc` that happens to be on the node's PATH.
	remoteHCPath = remoteBinDir + "/hc"
)

// agentCredential is the one CredentialRef that is not a key file: it means the
// ssh-agent of the account this service runs as.
const agentCredential = "agent"

// defaultSSHPort is the port a Profile leaves unset.
const defaultSSHPort = 22

// maxConnectionRefLen matches the bound the browser entry applies to a
// connection reference.
const maxConnectionRefLen = 200

// maxRootLen bounds the allowed root a profile may name.
const maxRootLen = 4096

// Profile is one managed node: which node, which connection reference it is
// registered under, how to reach it and what the operator verified about it.
//
// Every field is checked by Register; a Profile that does not hold up is
// refused rather than normalised into something else.
type Profile struct {
	// NodeID is the one node this profile is for. One node has one profile.
	NodeID string
	// ConnectionRef is the connection reference the control service knows this
	// node by. One reference names one node.
	ConnectionRef string
	// Host is the host name or IPv4 address to reach. It is a bare host: no
	// user, no port, no alias, and nothing that could read as an ssh option.
	Host string
	// User is the remote login name.
	User string
	// CredentialRef is an external credential reference: `agent` for the
	// ssh-agent, or a key name under DIR/keys. No other form is accepted, and
	// no credential ever travels inside a Profile.
	CredentialRef string
	// HostKey is the host public key the operator verified out of band, in
	// OpenSSH's own form with no host name in front of it:
	//
	//	ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI...
	//
	// It is the only host key this profile trusts; it is written to the managed
	// known_hosts and checked by ssh with StrictHostKeyChecking=yes.
	HostKey string
	// Root is the node's allowed root directory: the one place on that node
	// this service may prepare a worktree in. It must be an absolute path.
	Root string
	// Port is the SSH port. Zero means 22.
	Port int
}

// The shapes these fields may take. Every one of them is deliberately narrower
// than "any string": ssh passes the host, the user and the port on its own
// command line, so none of them may begin with `-`, carry a `@`, a `:`, a
// separator or a newline.
var (
	nodeIDPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)
	hostPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`)
	userPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)
	keyNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// hostKeyAlgos are the host key algorithms this package is willing to pin.
// ssh-dss is left out on purpose: pinning an algorithm nobody should deploy is
// not a service being careful, it is a service making an old node look fine.
var hostKeyAlgos = map[string]bool{
	"ssh-ed25519":                        true,
	"ecdsa-sha2-nistp256":                true,
	"ecdsa-sha2-nistp384":                true,
	"ecdsa-sha2-nistp521":                true,
	"ssh-rsa":                            true,
	"rsa-sha2-256":                       true,
	"rsa-sha2-512":                       true,
	"sk-ssh-ed25519@openssh.com":         true,
	"sk-ecdsa-sha2-nistp256@openssh.com": true,
}

// preferredHostKeyOrder is how Scan picks one line when a host offers several
// algorithms. The choice is deterministic and the stronger key wins, so two
// scans of one host answer the same thing.
var preferredHostKeyOrder = []string{
	"ssh-ed25519",
	"ecdsa-sha2-nistp256",
	"ecdsa-sha2-nistp384",
	"ecdsa-sha2-nistp521",
	"sk-ssh-ed25519@openssh.com",
	"sk-ecdsa-sha2-nistp256@openssh.com",
	"rsa-sha2-512",
	"rsa-sha2-256",
	"ssh-rsa",
}

// normalized checks every field of a profile and returns it with the port
// filled in. The input is never repaired into something else: a field that does
// not hold up is an error, because a profile is what an operator authorised and
// a service that quietly edits it authorises something nobody wrote down.
func (p Profile) normalized() (Profile, error) {
	out := p
	if strings.TrimSpace(out.NodeID) != p.NodeID || !nodeIDPattern.MatchString(p.NodeID) {
		return Profile{}, fmt.Errorf("managedssh: %q 不是可登记的节点标识", p.NodeID)
	}
	if err := checkConnectionRef(p.ConnectionRef); err != nil {
		return Profile{}, err
	}
	if p.Host == "" || p.Host != strings.TrimSpace(p.Host) || !hostPattern.MatchString(p.Host) {
		return Profile{}, fmt.Errorf("managedssh: %q 不是可连接的主机名或 IPv4 地址", p.Host)
	}
	if !userPattern.MatchString(p.User) {
		return Profile{}, fmt.Errorf("managedssh: %q 不是可登录的远端用户名", p.User)
	}
	if err := checkCredentialRef(p.CredentialRef); err != nil {
		return Profile{}, err
	}
	key, err := ParseHostKey(p.HostKey)
	if err != nil {
		return Profile{}, err
	}
	out.HostKey = key
	if err := checkRoot(p.Root); err != nil {
		return Profile{}, err
	}
	switch {
	case p.Port == 0:
		out.Port = defaultSSHPort
	case p.Port < 1 || p.Port > 65535:
		return Profile{}, fmt.Errorf("managedssh: 端口 %d 不在 1 到 65535 之间", p.Port)
	}
	return out, nil
}

// scanTarget checks only what a host key scan needs: which host, which port. A
// scan happens before there is anything to trust, so a profile that has not been
// completed yet (no host key, no credential, no root) can still be scanned.
func (p Profile) scanTarget() (string, int, error) {
	if p.Host == "" || p.Host != strings.TrimSpace(p.Host) || !hostPattern.MatchString(p.Host) {
		return "", 0, fmt.Errorf("managedssh: %q 不是可连接的主机名或 IPv4 地址", p.Host)
	}
	switch {
	case p.Port == 0:
		return p.Host, defaultSSHPort, nil
	case p.Port < 1 || p.Port > 65535:
		return "", 0, fmt.Errorf("managedssh: 端口 %d 不在 1 到 65535 之间", p.Port)
	}
	return p.Host, p.Port, nil
}

// checkConnectionRef applies the shape the browser entry requires of a
// connection reference, so a registered node can always be matched to the
// endpoint a person registered by hand.
func checkConnectionRef(ref string) error {
	if ref == "" {
		return errors.New("managedssh: 连接引用不能为空")
	}
	if len(ref) > maxConnectionRefLen {
		return fmt.Errorf("managedssh: 连接引用 %q 过长", ref)
	}
	for _, r := range ref {
		if r < 0x21 || r == 0x7f {
			return fmt.Errorf("managedssh: 连接引用 %q 不能含空白或控制字符", ref)
		}
	}
	return nil
}

// checkCredentialRef accepts exactly two forms: the ssh-agent, or the safe name
// of one file under DIR/keys. A path, an absolute path, a `..` segment or an
// inline key is refused: the credential is a reference, never a value.
func checkCredentialRef(ref string) error {
	if ref == "" {
		return errors.New("managedssh: 凭据引用不能为空（用 agent 或 DIR/keys 下的文件名）")
	}
	if ref == agentCredential {
		return nil
	}
	if !keyNamePattern.MatchString(ref) {
		return fmt.Errorf("managedssh: 凭据引用 %q 不是 %s 下的安全文件名（也不能是 agent）", ref, KeysDir)
	}
	return nil
}

// checkRoot accepts one absolute path inside the node. It is never put on a
// command line — it travels in the JSON body — but it is still checked: a
// relative path, a control character or an unbounded string is not a root an
// operator wrote down.
func checkRoot(root string) error {
	if root == "" {
		return errors.New("managedssh: 节点允许根目录不能为空")
	}
	if len(root) > maxRootLen {
		return fmt.Errorf("managedssh: 节点允许根目录过长（%d 字节）", len(root))
	}
	if !strings.HasPrefix(root, "/") {
		return fmt.Errorf("managedssh: 节点允许根目录 %q 必须是绝对路径", root)
	}
	for _, r := range root {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("managedssh: 节点允许根目录 %q 含控制字符", root)
		}
	}
	if strings.Contains(root, "..") {
		return fmt.Errorf("managedssh: 节点允许根目录 %q 不能含 .. 路径段", root)
	}
	return nil
}

// ParseHostKey checks one host public key line and returns it in its canonical
// form: the algorithm and the key, one space between them, nothing else.
//
// The line is what an operator compared out of band, so the host name ssh-keyscan
// and ssh print in front of it is accepted and dropped: pasting a whole
// known_hosts line is a mistake a person makes, and dropping the host name is
// not the same as trusting a different key.
func ParseHostKey(line string) (string, error) {
	fields := strings.Fields(line)
	switch len(fields) {
	case 2:
	case 3:
		// A whole known_hosts line: host, algorithm, key. The host is dropped
		// and the key is checked exactly like a bare line.
		fields = fields[1:]
	default:
		return "", fmt.Errorf("managedssh: 主机公钥必须是「算法 base64」两段，得到 %d 段", len(fields))
	}
	algo, key := fields[0], fields[1]
	if !hostKeyAlgos[algo] {
		return "", fmt.Errorf("managedssh: 主机公钥算法 %q 不在受支持的公钥算法之内", algo)
	}
	if _, err := base64.StdEncoding.DecodeString(key); err != nil {
		return "", fmt.Errorf("managedssh: 主机公钥 %s 的 base64 部分无法解码", algo)
	}
	return algo + " " + key, nil
}

// knownHostsPattern is the host field of one known_hosts entry: a bare host on
// the default port, and OpenSSH's bracketed form on any other port.
func knownHostsPattern(host string, port int) string {
	if port == defaultSSHPort {
		return host
	}
	return fmt.Sprintf("[%s]:%d", host, port)
}

// HostKeyDigest is a short fingerprint of the pinned host key: what an audit
// line and an observation refer to. The key itself is not carried around where
// it does not have to be, and a fingerprint is enough to see that two
// observations were of the same pinned key.
func (p Profile) HostKeyDigest() string {
	key, err := ParseHostKey(p.HostKey)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(sum[:8])
}
