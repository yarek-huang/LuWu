package managedssh

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// This file is the managed directory's keyring: the SSH keys the operator can
// hand to a node's authorized_keys, the write-only git tokens, and the
// git_known_hosts file that pins the public hosts the control service may
// clone from (GitHub, Gitee and whatever the operator confirmed by hand).
//
// Everything here is standard library only: an OpenSSH Ed25519 key pair is a
// short, fixed wire format (PROTOCOL.key) and writing it directly keeps the
// managed directory free of external dependencies and of any call to
// ssh-keygen. Private key material is written once and never returned,
// logged or embedded in an error: the only things this file reports back are
// public keys, fingerprints and user names.

// Names of the files and directories this file owns inside the managed
// directory DIR.
const (
	// TokensDir holds the write-only git tokens: one 0600 file per name, the
	// first line a user name and the second a token. The token line is never
	// read back out of this package.
	TokensDir = "tokens"
	// GitKnownHostsFile is the dedicated known_hosts for git hosts. ssh is
	// pointed at it with UserKnownHostsFile and its entries are what makes a
	// git clone to a public host non-interactive.
	GitKnownHostsFile = "git_known_hosts"
	// DefaultKeyName is the key BootstrapDir creates when the managed
	// directory has none yet, so a fresh service can reach its first node
	// without any hand-made key.
	DefaultKeyName = "luwu-default"
)

// maxTokenFileBytes is the bound on one token file, the same bound the git
// credential reader applies: a token file is a user name and a token, not a
// document.
const maxTokenFileBytes = 8192

// maxKeyFileBytes bounds how much of a key file is read to derive its public
// half. An Ed25519 OpenSSH private key is a few hundred bytes; a larger file
// is not one and is not read further.
const maxKeyFileBytes = 64 * 1024

// maxKnownHostsBytes bounds git_known_hosts. It holds a handful of host keys.
const maxKnownHostsBytes = 256 * 1024

// maxPubFileBytes bounds one .pub file.
const maxPubFileBytes = 8 * 1024

// SSHKeyInfo describes one key file under DIR/keys: what a browser needs to
// show the operator the public half and the one command that installs it on a
// node. The private half is never part of it.
type SSHKeyInfo struct {
	Name              string `json:"name"`
	PublicKey         string `json:"public_key"`
	Fingerprint       string `json:"fingerprint"`
	AuthorizedKeysCmd string `json:"authorized_keys_cmd"`
	Managed           bool   `json:"managed"`
}

// TokenInfo describes one token file under DIR/tokens by its name and its
// user name only. The token itself is write-only: nothing in this package
// reads it back to a caller.
type TokenInfo struct {
	Name     string `json:"name"`
	Username string `json:"username"`
}

// BuiltinGitKnownHosts returns the authoritative public host keys of the
// mainstream git hosts the control service clones from out of the box. Each
// line is a known_hosts entry: pattern, algorithm, key. The values are the
// published official fingerprints of GitHub (github.com and its 443 SSH port)
// and Gitee.
func BuiltinGitKnownHosts() []string {
	return []string{
		"github.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl",
		"github.com ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBEmKSENjQEezOmxkZMy7opKgwFB9nkt5YRrYMjNuG5N87uRgg6CLrbo5wAdT/y6v0mKV0U2w0WZ2YB/++Tpockg=",
		"github.com ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQCj7ndNxQowgcQnjshcLrqPEiiphnt+VTTvDP6mHBL9j1aNUkY4Ue1gvwnGLVlOhGeYrnZaMgRK6+PKCUXaDbC7qtbW8gIkhL7aGCsOr/C56SJMy/BCZfxd1nWzAOxSDPgVsmerOBYfNqltV9/hWCqBywINIR+5dIg6JTJ72pcEpEjcYgXkE2YEFXV1JHnsKgbLWNlhScqb2UmyRkQyytRLtL+38TGxkxCflmO+5Z8CSSNY7GidjMIZ7Q4zMjA2n1nGrlTDkzwDCsw+wqFPGQA179cnfGWOWRVruj16z6XyvxvjJwbz0wQZ75XK5tKSb7FNyeIEs4TT4jk+S4dhPeAUC5y+bDYirYgM4GC7uEnztnZyaVWQ7B381AK4Qdrwt51ZqExKbQpTUNn+EjqoTwvqNj4kqx5QUCI0ThS/YkOxJCXmPUWZbhjpCg56i+2aB6CmK2JGhn57K5mj0MNdBXA4/WnwH6XoPWJzK5Nyu2zB3nAZp+S5hpQs+p1vN1/wsjk=",
		"[ssh.github.com]:443 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl",
		"[ssh.github.com]:443 ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBEmKSENjQEezOmxkZMy7opKgwFB9nkt5YRrYMjNuG5N87uRgg6CLrbo5wAdT/y6v0mKV0U2w0WZ2YB/++Tpockg=",
		"gitee.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEKxHSJ7084RmkJ4YdEi5tngynE8aZe2uEoVVsB/OvYN",
		"gitee.com ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBMuEoYdx6to5oxR60IWj8uoe1aI0X1fKOHWOtLqTg1tsLT1iFwXV5JmFjU46EzeMBV/6EmI1uaRI6HiEPtPtJHE=",
	}
}

// HostKeyFingerprint checks one host public key line and returns its OpenSSH
// SHA-256 fingerprint. The key line takes the same forms ParseHostKey accepts.
func HostKeyFingerprint(hostKey string) (string, error) {
	canonical, err := ParseHostKey(hostKey)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(canonical)
	blob, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil {
		return "", fmt.Errorf("managedssh: 主机公钥 %s 的 base64 部分无法解码", fields[0])
	}
	return fingerprintOfBlob(blob), nil
}

// fingerprintOfBlob is the OpenSSH SHA256 fingerprint of one key blob: the
// base64 of the SHA-256 of the decoded public key bytes, without padding.
func fingerprintOfBlob(blob []byte) string {
	sum := sha256.Sum256(blob)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// encodeSSHString appends one SSH wire string: a big-endian uint32 length and
// the bytes.
func encodeSSHString(dst []byte, b []byte) []byte {
	dst = binary.BigEndian.AppendUint32(dst, uint32(len(b)))
	return append(dst, b...)
}

// readSSHString reads one SSH wire string and returns it with the rest.
func readSSHString(src []byte) (value, rest []byte, ok bool) {
	if len(src) < 4 {
		return nil, nil, false
	}
	n := binary.BigEndian.Uint32(src[:4])
	src = src[4:]
	if uint64(n) > uint64(len(src)) {
		return nil, nil, false
	}
	return src[:n], src[n:], true
}

// ed25519PublicBlob is the ssh-ed25519 public key wire format: the algorithm
// name string and the 32 byte key string. It is what a fingerprint hashes and
// what base64 in a .pub file decodes to.
func ed25519PublicBlob(pub ed25519.PublicKey) []byte {
	out := make([]byte, 0, 4+len("ssh-ed25519")+4+ed25519.PublicKeySize)
	out = encodeSSHString(out, []byte("ssh-ed25519"))
	out = encodeSSHString(out, pub)
	return out
}

// encodeOpenSSHPrivateKey encodes one unencrypted Ed25519 key pair in the
// OpenSSH openssh-key-v1 PEM format ssh reads. The pair is stored in the clear
// in a 0600 file: the file's permissions are the protection, exactly as with
// any key file ssh-keygen writes without a passphrase.
func encodeOpenSSHPrivateKey(comment string, pub ed25519.PublicKey, priv ed25519.PrivateKey) ([]byte, error) {
	pubBlob := ed25519PublicBlob(pub)

	// The private section starts with a random check value written twice, so
	// a wrong passphrase or a truncated file is noticed; then the key; then
	// the comment; then the 1, 2, 3, ... padding that brings the section to a
	// multiple of the cipher block size (8 for the "none" cipher).
	var checkBytes [4]byte
	if _, err := rand.Read(checkBytes[:]); err != nil {
		return nil, fmt.Errorf("managedssh: 无法生成密钥校验值: %w", err)
	}
	check := binary.BigEndian.Uint32(checkBytes[:])

	var privSection []byte
	privSection = binary.BigEndian.AppendUint32(privSection, check)
	privSection = binary.BigEndian.AppendUint32(privSection, check)
	privSection = encodeSSHString(privSection, []byte("ssh-ed25519"))
	privSection = encodeSSHString(privSection, pub)
	privSection = encodeSSHString(privSection, priv)
	privSection = encodeSSHString(privSection, []byte(comment))
	for pad := byte(1); len(privSection)%8 != 0; pad++ {
		privSection = append(privSection, pad)
	}

	blob := []byte("openssh-key-v1\x00")
	blob = encodeSSHString(blob, []byte("none")) // ciphername
	blob = encodeSSHString(blob, []byte("none")) // kdfname
	blob = encodeSSHString(blob, nil)            // kdfoptions
	blob = binary.BigEndian.AppendUint32(blob, 1)
	blob = encodeSSHString(blob, pubBlob)
	blob = encodeSSHString(blob, privSection)

	return pem.EncodeToMemory(&pem.Block{Type: "OPENSSH PRIVATE KEY", Bytes: blob}), nil
}

// publicBlobFromOpenSSHPrivate extracts the public key blob out of an
// OpenSSH openssh-key-v1 private key. The public half is in the clear in the
// surrounding structure even for an encrypted key, so an externally staged key
// can be described without decrypting it. Only Ed25519 keys are understood.
func publicBlobFromOpenSSHPrivate(data []byte) ([]byte, bool) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "OPENSSH PRIVATE KEY" {
		return nil, false
	}
	const magic = "openssh-key-v1\x00"
	rest := block.Bytes
	if !bytes.HasPrefix(rest, []byte(magic)) {
		return nil, false
	}
	rest = rest[len(magic):]
	// ciphername, kdfname, kdfoptions
	for i := 0; i < 3; i++ {
		var ok bool
		if _, rest, ok = readSSHString(rest); !ok {
			return nil, false
		}
	}
	if len(rest) < 4 {
		return nil, false
	}
	numKeys := binary.BigEndian.Uint32(rest[:4])
	rest = rest[4:]
	if numKeys != 1 {
		return nil, false
	}
	pubBlob, _, ok := readSSHString(rest)
	if !ok {
		return nil, false
	}
	algo, pubRest, ok := readSSHString(pubBlob)
	if !ok || string(algo) != "ssh-ed25519" {
		return nil, false
	}
	key, afterKey, ok := readSSHString(pubRest)
	if !ok || len(key) != ed25519.PublicKeySize || len(afterKey) != 0 {
		return nil, false
	}
	return pubBlob, true
}

// shellSingleQuote quotes one string for a POSIX shell inside single quotes.
func shellSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// authorizedKeysCmd is the one-liner that installs a public key on a node
// where the login user can reach ~/.ssh.
func authorizedKeysCmd(publicKey string) string {
	if publicKey == "" {
		return ""
	}
	return "mkdir -p ~/.ssh && chmod 700 ~/.ssh && printf '%s\\n' " +
		shellSingleQuote(publicKey) +
		" >> ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys"
}

// validateManagedDir checks a managed directory argument without touching the
// file system: non-empty, no surrounding whitespace, no character that could
// not be passed safely to a shell or an ssh -o option.
func validateManagedDir(dir string) (string, error) {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return "", errors.New("managedssh: 托管目录不能为空")
	}
	if trimmed != dir {
		return "", fmt.Errorf("managedssh: 托管目录 %q 两端不能有空白", dir)
	}
	for _, r := range dir {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\'' || r == '\n' {
			return "", fmt.Errorf("managedssh: 托管目录 %q 含无法安全使用的字符", dir)
		}
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("managedssh: 托管目录 %q 无法解析: %w", dir, err)
	}
	return abs, nil
}

// ensureManagedDir validates dir and makes sure it exists as a directory.
func ensureManagedDir(dir string) (string, error) {
	abs, err := validateManagedDir(dir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return "", fmt.Errorf("managedssh: 无法创建托管目录 %s: %w", abs, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("managedssh: 托管目录 %s 不可用: %w", abs, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("managedssh: %s 不是目录", abs)
	}
	return abs, nil
}

// ensurePrivateSubdir makes sure one 0700 subdirectory of the managed
// directory exists. An existing entry that is a symbolic link or not a
// directory is refused rather than followed: the managed directory writes
// here without asking again.
func ensurePrivateSubdir(abs, name string) (string, error) {
	path := filepath.Join(abs, name)
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("managedssh: %s 是符号链接，拒绝", path)
		}
		if !info.IsDir() {
			return "", fmt.Errorf("managedssh: %s 不是目录", path)
		}
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("managedssh: 无法查看 %s: %w", path, err)
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return "", fmt.Errorf("managedssh: 无法创建 %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o700); err != nil {
		return "", fmt.Errorf("managedssh: 无法设置 %s 的权限: %w", path, err)
	}
	return path, nil
}

// validateKeyName checks one key or token name: a safe file name that is not
// the reserved "agent" credential and not one of the directory's dot files.
func validateKeyName(kind, name string) error {
	if !keyNamePattern.MatchString(name) || name == agentCredential || strings.HasPrefix(name, ".") {
		return fmt.Errorf("managedssh: %s名 %q 不是安全文件名（字母数字开头，仅含字母数字 . _ -，不能是 agent）", kind, name)
	}
	return nil
}

// readBoundedRegularFile reads at most max bytes from path, refusing symbolic
// links and anything that is not a regular file. It reports whether the file
// exists (false, nil when it is simply absent).
func readBoundedRegularFile(path string, max int64) ([]byte, bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("managedssh: 无法查看 %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, false, fmt.Errorf("managedssh: %s 是符号链接，拒绝", path)
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("managedssh: %s 不是普通文件", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false, fmt.Errorf("managedssh: 无法打开 %s: %w", path, err)
	}
	defer f.Close()
	limited := io.LimitReader(f, max+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, true, fmt.Errorf("managedssh: 无法读取 %s: %w", path, err)
	}
	if int64(len(data)) > max {
		return nil, true, fmt.Errorf("managedssh: %s 超过 %d 字节", path, max)
	}
	return data, true, nil
}

// writeFileExclusive writes a new file in dir without ever replacing an
// existing one: the data lands in a temporary 0600 file and is linked to the
// final name, which the kernel refuses if that name already exists. On
// success no temporary file is left behind.
func writeFileExclusive(dir, name string, data []byte, perm os.FileMode) error {
	final := filepath.Join(dir, name)
	if _, err := os.Lstat(final); err == nil {
		return fmt.Errorf("managedssh: %s 已存在，拒绝覆盖", final)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("managedssh: 无法查看 %s: %w", final, err)
	}
	tmp, err := os.CreateTemp(dir, "."+name+".*")
	if err != nil {
		return fmt.Errorf("managedssh: 无法在 %s 创建临时文件: %w", dir, err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("managedssh: 无法设置 %s 的权限: %w", tmpName, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("managedssh: 无法写入 %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("managedssh: 无法落盘 %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("managedssh: 无法关闭 %s: %w", tmpName, err)
	}
	if err := os.Link(tmpName, final); err != nil {
		cleanup()
		if os.IsExist(err) {
			return fmt.Errorf("managedssh: %s 已存在，拒绝覆盖", final)
		}
		return fmt.Errorf("managedssh: 无法原子写入 %s: %w", final, err)
	}
	cleanup()
	return nil
}

// GenerateKey creates one Ed25519 key pair under DIR/keys: the OpenSSH
// private key in <name> (0600) and the public key in <name>.pub (0644). An
// existing private key of that name is never overwritten. The private key is
// not part of the returned value.
func GenerateKey(dir, name string) (SSHKeyInfo, error) {
	abs, err := validateManagedDir(dir)
	if err != nil {
		return SSHKeyInfo{}, err
	}
	if err := validateKeyName("密钥", name); err != nil {
		return SSHKeyInfo{}, err
	}
	abs, err = ensureManagedDir(abs)
	if err != nil {
		return SSHKeyInfo{}, err
	}
	keysDir, err := ensurePrivateSubdir(abs, KeysDir)
	if err != nil {
		return SSHKeyInfo{}, err
	}
	privPath := filepath.Join(keysDir, name)
	if _, err := os.Lstat(privPath); err == nil {
		return SSHKeyInfo{}, fmt.Errorf("managedssh: 密钥 %q 已存在，拒绝覆盖", name)
	} else if !os.IsNotExist(err) {
		return SSHKeyInfo{}, fmt.Errorf("managedssh: 无法查看 %s: %w", privPath, err)
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return SSHKeyInfo{}, fmt.Errorf("managedssh: 无法生成密钥: %w", err)
	}
	pubBlob := ed25519PublicBlob(pub)
	publicKey := "ssh-ed25519 " + base64.StdEncoding.EncodeToString(pubBlob) + " luwu:" + name
	privPEM, err := encodeOpenSSHPrivateKey("luwu:"+name, pub, priv)
	if err != nil {
		return SSHKeyInfo{}, err
	}
	if err := writeFileExclusive(keysDir, name, privPEM, 0o600); err != nil {
		return SSHKeyInfo{}, err
	}
	if err := writeFileAtomic(keysDir, name+".pub", []byte(publicKey+"\n"), 0o644); err != nil {
		return SSHKeyInfo{}, err
	}
	return SSHKeyInfo{
		Name:              name,
		PublicKey:         publicKey,
		Fingerprint:       fingerprintOfBlob(pubBlob),
		AuthorizedKeysCmd: authorizedKeysCmd(publicKey),
		Managed:           true,
	}, nil
}

// publicKeyFromPubFile reads one <name>.pub file and returns the public key
// line and its fingerprint. The comment is kept when the file carries one,
// and completed with the managed prefix when it does not.
func publicKeyFromPubFile(path, name string) (publicKey, fingerprint string, ok bool) {
	data, exists, err := readBoundedRegularFile(path, maxPubFileBytes)
	if err != nil || !exists {
		return "", "", false
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return "", "", false
	}
	canonical, err := ParseHostKey(fields[0] + " " + fields[1])
	if err != nil {
		return "", "", false
	}
	parts := strings.Fields(canonical)
	blob, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil {
		return "", "", false
	}
	comment := "luwu:" + name
	if len(fields) > 2 {
		comment = strings.Join(fields[2:], " ")
	}
	return parts[0] + " " + parts[1] + " " + comment, fingerprintOfBlob(blob), true
}

// publicKeyFromPrivateFile derives the public key from an externally staged
// OpenSSH Ed25519 private key. It never returns or embeds the private bytes.
func publicKeyFromPrivateFile(path, name string) (publicKey, fingerprint string, ok bool) {
	data, exists, err := readBoundedRegularFile(path, maxKeyFileBytes)
	if err != nil || !exists {
		return "", "", false
	}
	blob, ok := publicBlobFromOpenSSHPrivate(data)
	if !ok {
		return "", "", false
	}
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob) + " luwu:" + name, fingerprintOfBlob(blob), true
}

// ListKeys describes every key file under DIR/keys, sorted by name.
// A missing directory is an empty list, not an error. Only regular files with
// a safe key name count: .pub files, temporary files, symbolic links and the
// reserved "agent" entry are skipped. The private key is never read back into
// the returned value; when no .pub file exists the public half is derived from
// an OpenSSH Ed25519 private key, and if that is not possible the entry is
// reported with its name only. Managed is true only when a .pub file exists.
func ListKeys(dir string) ([]SSHKeyInfo, error) {
	abs, err := validateManagedDir(dir)
	if err != nil {
		return nil, err
	}
	keysDir := filepath.Join(abs, KeysDir)
	entries, err := os.ReadDir(keysDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []SSHKeyInfo{}, nil
		}
		return nil, fmt.Errorf("managedssh: 无法读取 %s: %w", keysDir, err)
	}
	out := make([]SSHKeyInfo, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".pub") {
			continue
		}
		if !keyNamePattern.MatchString(name) || name == agentCredential {
			continue
		}
		info, ierr := entry.Info()
		if ierr != nil || !info.Mode().IsRegular() {
			continue
		}
		item := SSHKeyInfo{Name: name}
		if pk, fp, ok := publicKeyFromPubFile(filepath.Join(keysDir, name+".pub"), name); ok {
			item.PublicKey = pk
			item.Fingerprint = fp
			item.AuthorizedKeysCmd = authorizedKeysCmd(pk)
			item.Managed = true
		} else if pk, fp, ok := publicKeyFromPrivateFile(filepath.Join(keysDir, name), name); ok {
			item.PublicKey = pk
			item.Fingerprint = fp
			item.AuthorizedKeysCmd = authorizedKeysCmd(pk)
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// checkTokenField checks one line of a token file: non-empty and free of
// control characters, including CR and LF.
func checkTokenField(label, value string) error {
	if value == "" {
		return fmt.Errorf("managedssh: %s不能为空", label)
	}
	for i := 0; i < len(value); i++ {
		if value[i] < 0x20 || value[i] == 0x7f {
			return fmt.Errorf("managedssh: %s不能含换行或控制字符", label)
		}
	}
	return nil
}

// SaveToken writes one write-only git token file under DIR/tokens: the first
// line the user name and the second line the token, 0600, replaced atomically
// when the same name already exists. The returned value carries the name and
// the user name only.
//
// The rules are the ones the git credential reader applies to a token file: a
// user name and a token, each non-empty, neither with a control character,
// the whole file at most 8192 bytes.
func SaveToken(dir, name, username, token string) (TokenInfo, error) {
	abs, err := validateManagedDir(dir)
	if err != nil {
		return TokenInfo{}, err
	}
	if err := validateKeyName("令牌", name); err != nil {
		return TokenInfo{}, err
	}
	// One stray trailing CR or LF is what a copy-paste leaves behind; it is
	// dropped. Anything inside stays and is rejected below.
	username = strings.Trim(username, "\r\n")
	token = strings.Trim(token, "\r\n")
	if err := checkTokenField("用户名", username); err != nil {
		return TokenInfo{}, err
	}
	if err := checkTokenField("令牌", token); err != nil {
		return TokenInfo{}, err
	}
	content := username + "\n" + token + "\n"
	if len(content) > maxTokenFileBytes {
		return TokenInfo{}, fmt.Errorf("managedssh: 令牌文件超过 %d 字节", maxTokenFileBytes)
	}
	abs, err = ensureManagedDir(abs)
	if err != nil {
		return TokenInfo{}, err
	}
	tokensDir, err := ensurePrivateSubdir(abs, TokensDir)
	if err != nil {
		return TokenInfo{}, err
	}
	if err := writeFileAtomic(tokensDir, name, []byte(content), 0o600); err != nil {
		return TokenInfo{}, err
	}
	return TokenInfo{Name: name, Username: username}, nil
}

// firstLineOf reads the first line of a file one byte at a time, so the second
// line is never read into this process at all.
func firstLineOf(f *os.File, max int) (string, error) {
	var line []byte
	buf := make([]byte, 1)
	for len(line) < max {
		n, err := f.Read(buf)
		if n == 1 {
			if buf[0] == '\n' {
				break
			}
			line = append(line, buf[0])
			continue
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return "", err
		}
	}
	return strings.TrimSuffix(string(line), "\r"), nil
}

// ListTokens describes every token file under DIR/tokens by its name and user
// name, sorted by name. The token line is never read: only the first line of
// each file is touched. A missing directory is an empty list.
func ListTokens(dir string) ([]TokenInfo, error) {
	abs, err := validateManagedDir(dir)
	if err != nil {
		return nil, err
	}
	tokensDir := filepath.Join(abs, TokensDir)
	entries, err := os.ReadDir(tokensDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []TokenInfo{}, nil
		}
		return nil, fmt.Errorf("managedssh: 无法读取 %s: %w", tokensDir, err)
	}
	out := make([]TokenInfo, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".pub") {
			continue
		}
		if !keyNamePattern.MatchString(name) || name == agentCredential {
			continue
		}
		info, ierr := entry.Info()
		if ierr != nil || !info.Mode().IsRegular() {
			continue
		}
		f, oerr := os.Open(filepath.Join(tokensDir, name))
		if oerr != nil {
			continue
		}
		username, lerr := firstLineOf(f, maxTokenFileBytes)
		_ = f.Close()
		if lerr != nil {
			continue
		}
		if checkTokenField("用户名", username) != nil {
			continue
		}
		out = append(out, TokenInfo{Name: name, Username: username})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// gitHostPattern validates the host and port arguments of the git host key
// operations and returns the known_hosts pattern they map to.
func gitHostPattern(host string, port int) (string, error) {
	if !hostPattern.MatchString(host) || strings.HasPrefix(host, "-") {
		return "", fmt.Errorf("managedssh: 主机名 %q 不合法", host)
	}
	if port == 0 {
		port = defaultSSHPort
	}
	if port < 1 || port > 65535 {
		return "", fmt.Errorf("managedssh: 端口 %d 超出范围（1..65535）", port)
	}
	return knownHostsPattern(host, port), nil
}

// splitKnownHostLines splits file content into lines without losing blank
// lines; a trailing newline does not produce an extra entry.
func splitKnownHostLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	text := strings.TrimSuffix(string(data), "\n")
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSuffix(line, "\r")
	}
	return lines
}

// joinKnownHostLines renders lines as one known_hosts file, each ending in a
// newline.
func joinKnownHostLines(lines []string) []byte {
	var sb strings.Builder
	for _, line := range lines {
		sb.WriteString(line)
		sb.WriteString("\n")
	}
	return []byte(sb.String())
}

// knownHostsLineParts splits one known_hosts line into its three fields,
// returning ok only for a plain "host algo key" line. Comments and blanks are
// not entries.
func knownHostsLineParts(line string) (pattern, algo, key string, ok bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", "", "", false
	}
	fields := strings.Fields(trimmed)
	if len(fields) != 3 {
		return "", "", "", false
	}
	return fields[0], fields[1], fields[2], true
}

// EnsureGitHostKey pins one git host's public key in DIR/git_known_hosts: a
// key the operator confirmed by hand, or the one used by an explicit trust
// prompt. Every other entry of the file is preserved.
//
// A same pattern and algorithm already pinned to the same key is left alone;
// a same pattern and algorithm pinned to a different key is replaced with the
// confirmed one; otherwise the line is appended. The file is written
// atomically with 0644 so it can be read by the tools that read it, and a
// symbolic link in its place is refused rather than followed.
func EnsureGitHostKey(dir, host string, port int, hostKey string) error {
	pattern, err := gitHostPattern(host, port)
	if err != nil {
		return err
	}
	canonical, err := ParseHostKey(hostKey)
	if err != nil {
		return err
	}
	algo := strings.Fields(canonical)[0]
	abs, err := ensureManagedDir(dir)
	if err != nil {
		return err
	}
	path := filepath.Join(abs, GitKnownHostsFile)
	existing, _, err := readBoundedRegularFile(path, maxKnownHostsBytes)
	if err != nil {
		return err
	}

	var outLines []string
	foundSame := false
	replaced := false
	for _, line := range splitKnownHostLines(existing) {
		p, a, k, ok := knownHostsLineParts(line)
		if ok && p == pattern && a == algo {
			if prev, perr := ParseHostKey(a + " " + k); perr == nil && prev == canonical {
				foundSame = true
				outLines = append(outLines, line)
				continue
			}
			if !replaced {
				outLines = append(outLines, pattern+" "+canonical)
				replaced = true
			}
			// Any further conflicting duplicate of the same pattern and
			// algorithm is dropped: one host, one key per algorithm.
			continue
		}
		outLines = append(outLines, line)
	}
	if foundSame && !replaced {
		return nil
	}
	if !replaced {
		outLines = append(outLines, pattern+" "+canonical)
	}
	return writeFileAtomic(abs, GitKnownHostsFile, joinKnownHostLines(outLines), 0o644)
}

// IsGitHostTrusted reports whether DIR/git_known_hosts already pins a valid
// public key for host on port, and returns that key line. A missing file
// means nothing is trusted yet: false with no error.
func IsGitHostTrusted(dir, host string, port int) (bool, string, error) {
	pattern, err := gitHostPattern(host, port)
	if err != nil {
		return false, "", err
	}
	abs, err := validateManagedDir(dir)
	if err != nil {
		return false, "", err
	}
	path := filepath.Join(abs, GitKnownHostsFile)
	data, exists, err := readBoundedRegularFile(path, maxKnownHostsBytes)
	if err != nil {
		return false, "", err
	}
	if !exists {
		return false, "", nil
	}
	for _, line := range splitKnownHostLines(data) {
		p, a, k, ok := knownHostsLineParts(line)
		if !ok || p != pattern {
			continue
		}
		canonical, perr := ParseHostKey(a + " " + k)
		if perr != nil {
			continue
		}
		return true, canonical, nil
	}
	return false, "", nil
}

// BootstrapDir prepares a managed directory for a first start: DIR, DIR/keys
// and DIR/tokens exist with 0700, the default key exists unless one is already
// there, and DIR/git_known_hosts carries the official public host keys of the
// mainstream git hosts next to whatever the operator already put in it. It is
// idempotent: running it again changes nothing.
func BootstrapDir(dir string) error {
	abs, err := ensureManagedDir(dir)
	if err != nil {
		return err
	}
	if err := os.Chmod(abs, 0o700); err != nil {
		return fmt.Errorf("managedssh: 无法设置 %s 的权限: %w", abs, err)
	}
	if _, err := ensurePrivateSubdir(abs, KeysDir); err != nil {
		return err
	}
	if _, err := ensurePrivateSubdir(abs, TokensDir); err != nil {
		return err
	}
	keyPath := filepath.Join(abs, KeysDir, DefaultKeyName)
	if _, err := os.Lstat(keyPath); err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("managedssh: 无法查看 %s: %w", keyPath, err)
		}
		if _, err := GenerateKey(abs, DefaultKeyName); err != nil {
			return err
		}
	}

	path := filepath.Join(abs, GitKnownHostsFile)
	existing, _, err := readBoundedRegularFile(path, maxKnownHostsBytes)
	if err != nil {
		return err
	}
	present := map[string]bool{}
	for _, line := range splitKnownHostLines(existing) {
		p, a, k, ok := knownHostsLineParts(line)
		if !ok {
			continue
		}
		if _, perr := ParseHostKey(a + " " + k); perr != nil {
			// Keep a line this package cannot parse, but do not let it
			// stand in for a builtin entry.
			continue
		}
		present[p+" "+a] = true
	}
	outLines := splitKnownHostLines(existing)
	added := false
	for _, builtin := range BuiltinGitKnownHosts() {
		p, a, k, ok := knownHostsLineParts(builtin)
		if !ok {
			continue
		}
		canonical, perr := ParseHostKey(a + " " + k)
		if perr != nil {
			continue
		}
		if present[p+" "+a] {
			continue
		}
		present[p+" "+a] = true
		outLines = append(outLines, p+" "+canonical)
		added = true
	}
	if !added {
		if _, statErr := os.Lstat(path); statErr == nil {
			return nil
		}
	}
	return writeFileAtomic(abs, GitKnownHostsFile, joinKnownHostLines(outLines), 0o644)
}

// GitKnownHostEntry is one parsed line of DIR/git_known_hosts: which host and
// port the key belongs to, which algorithm it uses, the public key itself and
// its OpenSSH SHA-256 fingerprint. Builtin marks an entry whose pattern,
// algorithm and key match one of the official host keys shipped by
// BuiltinGitKnownHosts, so the UI can tell the operator what was always trusted
// from what they pinned themselves.
type GitKnownHostEntry struct {
	Pattern     string `json:"pattern"`     // 如 "github.com" 或 "[gitlab.corp.com]:2222"
	Host        string `json:"host"`        // 如 "github.com" 或 "gitlab.corp.com"
	Port        int    `json:"port"`        // 如 22 或 2222
	Algorithm   string `json:"algorithm"`   // 如 "ssh-ed25519"
	HostKey     string `json:"host_key"`    // 如 "ssh-ed25519 AAAA..."
	Fingerprint string `json:"fingerprint"` // 如 "SHA256:..."
	Builtin     bool   `json:"builtin"`     // 是否与 BuiltinGitKnownHosts() 中的某行完全一致
}

// splitKnownHostPattern reads a known_hosts host field back into its host and
// port: a bare host is the default port, and the bracketed form carries its
// own. ok is false for anything that is not one of those two shapes.
func splitKnownHostPattern(pattern string) (host string, port int, ok bool) {
	if strings.HasPrefix(pattern, "[") {
		end := strings.Index(pattern, "]:")
		if end < 2 {
			return "", 0, false
		}
		portText := pattern[end+2:]
		value, err := strconv.Atoi(portText)
		if err != nil || value < 1 || value > 65535 {
			return "", 0, false
		}
		return pattern[1:end], value, true
	}
	if strings.ContainsAny(pattern, "[]:") {
		return "", 0, false
	}
	return pattern, defaultSSHPort, true
}

// DeleteKey removes one managed key pair under DIR/keys: the private key and,
// when present, its .pub companion. The name follows the same rule as
// GenerateKey, the reserved "agent" credential is never touched, and a symbolic
// link in place of either file is refused rather than followed. A name with no
// private key is os.ErrNotExist wrapped, so a caller can tell "already gone"
// from a real failure.
func DeleteKey(dir, name string) error {
	abs, err := validateManagedDir(dir)
	if err != nil {
		return err
	}
	if err := validateKeyName("密钥", name); err != nil {
		return err
	}
	keysDir := filepath.Join(abs, KeysDir)
	privPath := filepath.Join(keysDir, name)
	pubPath := privPath + ".pub"
	privExists := false
	for i, path := range []string{privPath, pubPath} {
		info, err := os.Lstat(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("managedssh: 无法查看 %s: %w", path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("managedssh: %s 是符号链接，拒绝", path)
		}
		if info.IsDir() {
			return fmt.Errorf("managedssh: %s 不是普通文件", path)
		}
		if i == 0 {
			privExists = true
		}
	}
	if !privExists {
		return fmt.Errorf("managedssh: 密钥 %q 不存在: %w", name, os.ErrNotExist)
	}
	if err := os.Remove(privPath); err != nil {
		return fmt.Errorf("managedssh: 无法删除密钥 %s: %w", privPath, err)
	}
	if err := os.Remove(pubPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("managedssh: 无法删除公钥 %s: %w", pubPath, err)
	}
	return nil
}

// DeleteToken removes one write-only token file under DIR/tokens. The name rule
// is the one SaveToken applies, and a symbolic link in its place is refused
// rather than followed. A name that does not exist is os.ErrNotExist wrapped.
func DeleteToken(dir, name string) error {
	abs, err := validateManagedDir(dir)
	if err != nil {
		return err
	}
	if err := validateKeyName("令牌", name); err != nil {
		return err
	}
	path := filepath.Join(abs, TokensDir, name)
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("managedssh: 令牌 %q 不存在: %w", name, os.ErrNotExist)
		}
		return fmt.Errorf("managedssh: 无法查看 %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("managedssh: %s 是符号链接，拒绝", path)
	}
	if info.IsDir() {
		return fmt.Errorf("managedssh: %s 不是普通文件", path)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("managedssh: 无法删除令牌 %s: %w", path, err)
	}
	return nil
}

// ListGitKnownHosts parses DIR/git_known_hosts into its entries: every line
// that is a valid "pattern algorithm key" triple with a supported host key
// algorithm, in file order. Comments, blanks and lines this package cannot
// parse are skipped. A missing file is an empty list, not an error.
func ListGitKnownHosts(dir string) ([]GitKnownHostEntry, error) {
	abs, err := validateManagedDir(dir)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(abs, GitKnownHostsFile)
	data, exists, err := readBoundedRegularFile(path, maxKnownHostsBytes)
	if err != nil {
		return nil, err
	}
	out := []GitKnownHostEntry{}
	if !exists {
		return out, nil
	}
	builtins := map[string]bool{}
	for _, line := range BuiltinGitKnownHosts() {
		p, a, k, ok := knownHostsLineParts(line)
		if !ok {
			continue
		}
		canonical, perr := ParseHostKey(a + " " + k)
		if perr != nil {
			continue
		}
		builtins[p+" "+canonical] = true
	}
	for _, line := range splitKnownHostLines(data) {
		p, a, k, ok := knownHostsLineParts(line)
		if !ok {
			continue
		}
		canonical, perr := ParseHostKey(a + " " + k)
		if perr != nil {
			continue
		}
		host, port, ok := splitKnownHostPattern(p)
		if !ok {
			continue
		}
		fingerprint, ferr := HostKeyFingerprint(canonical)
		if ferr != nil {
			continue
		}
		algo := strings.Fields(canonical)[0]
		out = append(out, GitKnownHostEntry{
			Pattern:     p,
			Host:        host,
			Port:        port,
			Algorithm:   algo,
			HostKey:     canonical,
			Fingerprint: fingerprint,
			Builtin:     builtins[p+" "+algo+" "+strings.Fields(canonical)[1]],
		})
	}
	return out, nil
}

// RemoveGitKnownHost removes pinned public host keys of one host and port from
// DIR/git_known_hosts. port 0 is the default SSH port 22. With an empty
// algorithm every key line of that host:port is removed; with an algorithm only
// the lines of that algorithm are. Every other line of the file is preserved,
// and the file is written back atomically with 0644 only when something was
// removed. The return value is the number of lines removed (0: nothing matched).
func RemoveGitKnownHost(dir, host string, port int, algorithm string) (int, error) {
	pattern, err := gitHostPattern(host, port)
	if err != nil {
		return 0, err
	}
	abs, err := validateManagedDir(dir)
	if err != nil {
		return 0, err
	}
	path := filepath.Join(abs, GitKnownHostsFile)
	data, exists, err := readBoundedRegularFile(path, maxKnownHostsBytes)
	if err != nil {
		return 0, err
	}
	if !exists {
		return 0, nil
	}
	removed := 0
	outLines := make([]string, 0)
	for _, line := range splitKnownHostLines(data) {
		p, a, _, ok := knownHostsLineParts(line)
		if ok && p == pattern && (algorithm == "" || a == algorithm) {
			removed++
			continue
		}
		outLines = append(outLines, line)
	}
	if removed == 0 {
		return 0, nil
	}
	if err := writeFileAtomic(abs, GitKnownHostsFile, joinKnownHostLines(outLines), 0o644); err != nil {
		return 0, err
	}
	return removed, nil
}
