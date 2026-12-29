package provision

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yarek-huang/LuWu/internal/gitops"
)

// GitError classifies a refusal of the central Git source. Every case stops the
// job: a remote that is not a trusted source, a commit that cannot be pinned or
// a bundle that cannot be verified is never sent anywhere.
var GitError = errors.New("provision: git source refused")

// maxBundleBytes bounds one bundle. A distribution is a repository copy, not a
// backup: something far larger than this is a mistake or a hostile remote.
const maxBundleBytes = 512 << 20

// What a bundle declares, and what the node builds the working branch out of.
//
// `git bundle create` needs a ref — a bare object id is refused by git itself —
// and the node only makes a working branch out of a refs/heads/* head
// (nodeagent.branchAtOID). Both sides therefore name one fixed branch: what
// this service writes into the bundle is what the node checks out, so "the
// pinned commit is the head of the branch that was asked for" is checkable and
// a bundle carrying any other name is refused instead of guessed at.
const (
	// PinBranch is the branch every bundle puts the pinned commit on.
	PinBranch = "luwu-baseline"
	// PinRef is that branch by its full ref name.
	PinRef = "refs/heads/" + PinBranch
)

// What the operator's managed directory (DIR) holds for Git. DIR is the one
// internal/managedssh owns — the directory service.go hands over as
// DirCredentialSource.Dir, which is managedssh.Manager.Dir() — and Git keeps its
// own host trust record and its own offline sources there rather than sharing
// the node SSH records: a host key trusted for a node is not thereby trusted for
// a Git server.
const (
	// KeysDir is where the operator stages an SSH identity file.
	KeysDir = "keys"
	// TokensDir is where the operator stages an HTTPS (or allow-listed HTTP)
	// credential file: line 1 is the username, line 2 is the token.
	TokensDir = "tokens"
	// GitKnownHosts is the only known_hosts a Git SSH transport is told about.
	GitKnownHosts = "git_known_hosts"
	// SourcesDir holds the local repositories an offline distribution reads.
	SourcesDir = "sources"
	// GitCABundle is the optional CA bundle for HTTPS fetches. When present it
	// *replaces* the system trust store for git, so it must hold the whole
	// chain (system roots + the operator's own CA).
	GitCABundle = "git_ca_bundle.pem"
	// agentCredential is the one credential reference that names no file: it is
	// the ssh-agent of the account this service runs as. It applies to SSH only.
	agentCredential = "agent"
	// maxTokenFileBytes bounds one token file. A token file holds a user name
	// and a personal access token, not a payload.
	maxTokenFileBytes = 8192
	// askpassTokenEnv names the resolved token file the askpass helper reads.
	askpassTokenEnv = "LUWU_GIT_ASKPASS_TOKEN_FILE"
)

// ---------------------------------------------------------------------------
// Repository sources
// ---------------------------------------------------------------------------

// remoteKind says how a validated source is reached. Every kind has its own
// transport allowlist and its own credential rule, and nothing outside these
// four is reachable.
type remoteKind int

const (
	// remoteHTTPS is an https:// URL. A credential reference names a token file
	// under DIR/tokens or is empty for an anonymous fetch.
	remoteHTTPS remoteKind = iota + 1
	// remoteSSH is an ssh:// URL or the scp-like user@host:path form. It is only
	// reachable through an explicit credential reference.
	remoteSSH
	// remoteLocal is an absolute path to a repository the operator staged under
	// DIR/sources, for a machine with no way out.
	remoteLocal
	// remoteHTTP is a plaintext http:// URL. It is refused by default and only
	// reachable when the operator allow-lists its exact host:port at startup.
	remoteHTTP
)

func (k remoteKind) String() string {
	switch k {
	case remoteHTTPS:
		return "https"
	case remoteSSH:
		return "ssh"
	case remoteLocal:
		return "local"
	case remoteHTTP:
		return "http"
	}
	return "unknown"
}

// allowProtocol is the one transport a command for this kind of source may use.
//
// It is the second half of the whitelist: the argv says what was asked for, and
// GIT_ALLOW_PROTOCOL says what git is allowed to do while answering. An https
// remote that redirects to file:// or ssh://, or a repository config that
// rewrites a URL into another transport, is refused by git itself before
// anything is read.
func (k remoteKind) allowProtocol() string {
	switch k {
	case remoteHTTPS:
		return "GIT_ALLOW_PROTOCOL=https"
	case remoteSSH:
		return "GIT_ALLOW_PROTOCOL=ssh"
	case remoteHTTP:
		return "GIT_ALLOW_PROTOCOL=http"
	}
	return "GIT_ALLOW_PROTOCOL=file"
}

// isHTTP reports whether the source is fetched over HTTP(S): the two kinds
// that can carry a credential reference naming a token file.
func (k remoteKind) isHTTP() bool { return k == remoteHTTPS || k == remoteHTTP }

// gitSource is one validated repository source: what git is given, and how it
// is reached.
type gitSource struct {
	// Value is the URL as written (https / ssh) or the resolved directory of an
	// offline repository.
	Value string
	Kind  remoteKind
	// CredentialRef is the trimmed credential reference of this fetch. It is
	// part of the cache key: one source fetched with two references, or without
	// one, must never share a bare mirror.
	CredentialRef string
	// secrets are credential values (a token file's username and token) that
	// must never appear in an error message or a step detail. They are scrubbed
	// out of git's own output before it is reported.
	secrets []string
}

// problem sanitizes one git failure's output for this source: credential
// values are scrubbed before the line is cut to size, so a truncated line
// cannot leak a prefix of a secret either.
func (src gitSource) problem(res gitops.Result) string {
	text := strings.TrimSpace(res.Stderr)
	if text == "" {
		text = strings.TrimSpace(res.Stdout)
	}
	for _, secret := range src.secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "***")
		}
	}
	if i := strings.IndexAny(text, "\r\n"); i >= 0 {
		text = text[:i]
	}
	if len(text) > 200 {
		text = text[:200]
	}
	if text == "" {
		return fmt.Sprintf("git 退出码 %d", res.ExitCode)
	}
	return text
}

// ValidateRemote checks the shape of a repository source before anything asks
// git for it.
//
// The rule is a whitelist, because git has more ways to run a program than it
// has ways to reach one: `ext::sh -c ...` and every other `helper::` form is a
// program git starts, and a remote beginning with `-` is read as an option by
// the transport. What is left is three shapes (plus the allow-listed plaintext
// HTTP described at ValidateRemoteWithHTTPAllowHosts):
//
//   - https:// — no userinfo, no query, no fragment. A credential inside a URL
//     ends up in the process table, in a log line and in the record, which is
//     exactly what an external credential reference exists to avoid, and a query
//     or fragment is where one gets smuggled past a naive check;
//   - ssh:// or the scp-like user@host:path form, which resolveSource only
//     accepts together with an explicit credential reference;
//   - an absolute local path, which resolveSource only accepts when it is a
//     directory the operator staged under DIR/sources.
//
// http, git and file are refused outright by default: an unauthenticated
// transport, or a URL that names a file on this machine, is not a source this
// service distributes from.
func ValidateRemote(remote string) (string, error) {
	return ValidateRemoteWithHTTPAllowHosts(remote, nil)
}

// ValidateRemoteWithHTTPAllowHosts is ValidateRemote with the operator's
// plaintext HTTP allow list applied. An http:// URL is accepted only when its
// canonical host:port (port 80 when the URL names none) matches one entry of
// allowHosts exactly: no wildcard, no subdomain match, no port shorthand.
func ValidateRemoteWithHTTPAllowHosts(remote string, allowHosts []string) (string, error) {
	src, err := parseRemoteWithAllowHosts(remote, allowHosts)
	if err != nil {
		return "", err
	}
	return src.Value, nil
}

// ParseHTTPAllowHosts validates the `--git-http-allow-host` values: each must
// be one exact host:port. Scheme, path, userinfo, query, fragment, whitespace
// and any wildcard are refused. Host names are lowercased and the port is
// normalized to a plain decimal so matching is a string equality on the
// canonical host:port.
func ParseHTTPAllowHosts(values []string) ([]string, error) {
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, raw := range values {
		canonical, ok := canonicalAllowHost(raw)
		if !ok {
			return nil, fmt.Errorf("--git-http-allow-host 的取值 %q 不是精确的 host:port（不接受 scheme、路径、通配符、userinfo 或空白）", raw)
		}
		if !seen[canonical] {
			seen[canonical] = true
			out = append(out, canonical)
		}
	}
	return out, nil
}

// canonicalAllowHost normalizes one allow-list entry or one URL host to the
// `host:port` spelling the equality check compares. A value that cannot be an
// exact host:port is refused.
func canonicalAllowHost(raw string) (string, bool) {
	if raw == "" || len(raw) > 300 {
		return "", false
	}
	for _, r := range raw {
		switch {
		case r <= 0x20, r == 0x7f:
			return "", false
		case r == '*', r == '/', r == '@', r == '?', r == '#', r == '\\':
			return "", false
		}
	}
	host, port, err := net.SplitHostPort(raw)
	if err != nil || host == "" {
		return "", false
	}
	if strings.HasPrefix(host, "-") || strings.HasPrefix(host, ".") {
		return "", false
	}
	if strings.ContainsAny(host, "[]") {
		return "", false
	}
	if strings.Contains(host, ":") {
		ip := net.ParseIP(host)
		if ip == nil {
			return "", false
		}
		// Canonicalize equivalent IPv6 spellings (for example
		// 0:0:0:0:0:0:0:1 and ::1) to one form so they compare equal.
		host = ip.String()
	}
	if len(port) == 0 || len(port) > 5 {
		return "", false
	}
	for i := 0; i < len(port); i++ {
		if port[i] < '0' || port[i] > '9' {
			return "", false
		}
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", false
	}
	return net.JoinHostPort(strings.ToLower(host), strconv.Itoa(n)), true
}

func parseRemote(remote string) (gitSource, error) {
	return parseRemoteWithAllowHosts(remote, nil)
}

func parseRemoteWithAllowHosts(remote string, allowHosts []string) (gitSource, error) {
	value := strings.TrimSpace(remote)
	if value == "" {
		return gitSource{}, fmt.Errorf("%w: 远端地址不能为空", GitError)
	}
	if len(value) > 500 {
		return gitSource{}, fmt.Errorf("%w: 远端地址过长", GitError)
	}
	if strings.HasPrefix(value, "-") {
		return gitSource{}, fmt.Errorf("%w: 远端地址不能以 - 开头", GitError)
	}
	if strings.ContainsRune(value, 0) {
		return gitSource{}, fmt.Errorf("%w: 远端地址不能含 NUL", GitError)
	}
	// A control character is never part of an address, and neither is a blank —
	// except in one place: an absolute path is a directory name the operator
	// made under DIR/sources, a name with a space is a name like any other, and
	// the path is only ever handed to git as one argv word, never to a shell or
	// to a remote command. A URL, an scp-like path and every other form stays
	// strict: a blank there is the beginning of a second argument.
	local := strings.HasPrefix(value, "/")
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return gitSource{}, fmt.Errorf("%w: 远端地址不能含控制字符", GitError)
		}
		if r == ' ' && !local {
			return gitSource{}, fmt.Errorf("%w: 远端地址不能含空白", GitError)
		}
	}
	if i, helper := remoteHelperPrefix(value); helper {
		// `ext::`, `fd::`, `foo::` are remote helpers: a helper name is a
		// program git starts. None of them is a repository source.
		return gitSource{}, fmt.Errorf("%w: 远端地址不能用 remote helper 形式（%q）", GitError, value[:i])
	}
	if strings.Contains(value, "://") {
		u, err := url.Parse(value)
		if err != nil {
			return gitSource{}, fmt.Errorf("%w: 远端地址不是合法 URL", GitError)
		}
		// `?` and `#` are read as delimiters by every URL parser, including the
		// one inside git's own helper. Checked on the raw value too, so a
		// malformed URL that happened to parse is still refused.
		if strings.ContainsAny(value, "?#") {
			return gitSource{}, fmt.Errorf("%w: 远端地址不能带 query 或 fragment", GitError)
		}
		switch strings.ToLower(u.Scheme) {
		case "https":
			if u.User != nil {
				return gitSource{}, fmt.Errorf("%w: 远端地址不能带用户名或口令，凭据只能走 credential_ref", GitError)
			}
			if u.Host == "" {
				return gitSource{}, fmt.Errorf("%w: 远端地址缺少主机", GitError)
			}
			if u.Path == "" || u.Path == "/" {
				return gitSource{}, fmt.Errorf("%w: 远端地址缺少仓库路径", GitError)
			}
			return gitSource{Value: value, Kind: remoteHTTPS}, nil
		case "ssh":
			if u.User != nil {
				if _, hasPassword := u.User.Password(); hasPassword {
					// A password in a URL is a credential in the process table.
					// The login name is not a credential: it is what ssh needs to
					// know who to log in as.
					return gitSource{}, fmt.Errorf("%w: SSH 地址不能带口令，凭据只能走 credential_ref", GitError)
				}
			}
			if u.Host == "" {
				return gitSource{}, fmt.Errorf("%w: 远端地址缺少主机", GitError)
			}
			if u.Path == "" || u.Path == "/" {
				return gitSource{}, fmt.Errorf("%w: 远端地址缺少仓库路径", GitError)
			}
			return gitSource{Value: value, Kind: remoteSSH}, nil
		case "http":
			if u.User != nil {
				return gitSource{}, fmt.Errorf("%w: 明文 HTTP 地址不能带用户名或口令，凭据只能走 credential_ref", GitError)
			}
			if u.Host == "" {
				return gitSource{}, fmt.Errorf("%w: 远端地址缺少主机", GitError)
			}
			if u.Path == "" || u.Path == "/" {
				return gitSource{}, fmt.Errorf("%w: 远端地址缺少仓库路径", GitError)
			}
			canonical, ok := canonicalURLHost(u)
			if !ok {
				return gitSource{}, fmt.Errorf("%w: 明文 HTTP 地址的主机或端口不合法", GitError)
			}
			for _, allowed := range allowHosts {
				if normalized, aok := canonicalAllowHost(allowed); aok && normalized == canonical {
					return gitSource{Value: value, Kind: remoteHTTP}, nil
				}
			}
			return gitSource{}, fmt.Errorf("%w: 明文 HTTP 来源未获放行：只有启动时通过 --git-http-allow-host 精确放行的 host:port 才可用", GitError)
		case "git", "file":
			return gitSource{}, fmt.Errorf("%w: 不支持的远端协议 %q：只有 HTTPS、带凭据引用的 SSH 和托管目录 sources/ 下的离线仓库", GitError, u.Scheme)
		default:
			return gitSource{}, fmt.Errorf("%w: 不支持的远端协议 %q", GitError, u.Scheme)
		}
	}
	if strings.HasPrefix(value, "/") {
		if err := checkPlainPath(value); err != nil {
			return gitSource{}, err
		}
		return gitSource{Value: value, Kind: remoteLocal}, nil
	}
	// scp-like `user@host:path`. It cannot carry a password, and it is the one
	// form the SSH transport needs beside an ssh:// URL.
	if _, _, ok := splitScp(value); ok {
		return gitSource{Value: value, Kind: remoteSSH}, nil
	}
	return gitSource{}, fmt.Errorf("%w: 远端地址必须是 HTTPS 地址、SSH 地址或托管目录 sources/ 下的绝对路径", GitError)
}

// canonicalURLHost is the `host:port` spelling of an http:// URL: the host is
// lowercased and an omitted port is the scheme default 80. It is what the exact
// match against the allow list compares.
func canonicalURLHost(u *url.URL) (string, bool) {
	host := u.Hostname()
	if host == "" || strings.ContainsAny(host, "*@/\\?#") || strings.HasPrefix(host, "-") {
		return "", false
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	if len(port) > 5 {
		return "", false
	}
	for i := 0; i < len(port); i++ {
		if port[i] < '0' || port[i] > '9' {
			return "", false
		}
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", false
	}
	if strings.Contains(host, ":") {
		ip := net.ParseIP(host)
		if ip == nil {
			return "", false
		}
		// Canonicalize equivalent IPv6 spellings to one form so they compare
		// equal to the allow-list entry.
		host = ip.String()
	}
	return net.JoinHostPort(strings.ToLower(host), strconv.Itoa(n)), true
}

// remoteHelperPrefix finds a `name::` remote helper outside an IPv6 literal:
// `::` inside `[...]` is part of an IPv6 host, not a helper separator.
func remoteHelperPrefix(value string) (int, bool) {
	depth := 0
	for i := 0; i+1 < len(value); i++ {
		switch value[i] {
		case '[':
			depth++
		case ']':
			if depth > 0 {
				depth--
			}
		}
		if depth == 0 && value[i] == ':' && value[i+1] == ':' {
			return i, i > 0
		}
	}
	return 0, false
}

// splitScp splits the scp-like `user@host:path` form.
//
// It is deliberately narrow. git hands this path to ssh as part of a remote
// command, so a quote, a backslash, a blank or a shell metacharacter in it is
// refused here rather than escaped later, and the host may not begin with a dash
// or it would read as an option.
func splitScp(value string) (host, path string, ok bool) {
	at := strings.Index(value, "@")
	if at <= 0 {
		return "", "", false
	}
	user := value[:at]
	rest := value[at+1:]
	colon := strings.Index(rest, ":")
	if colon <= 0 {
		return "", "", false
	}
	host, path = rest[:colon], rest[colon+1:]
	if !safeLoginName(user) || !safeHostName(host) || !safeScpPath(path) {
		return "", "", false
	}
	return host, path, true
}

// ParseSSHHostPort extracts the SSH host and port of a validated SSH remote:
// `ssh://[user@]host[:port]/path` or the scp-like `user@host:path` form. An
// omitted port is 22 and an IPv6 host loses its square brackets. Anything
// that is not an SSH remote — HTTPS, plaintext HTTP, a local path, a malformed
// value — is not one, and returns ok=false rather than a guess.
func ParseSSHHostPort(remote string) (host string, port int, ok bool) {
	value := strings.TrimSpace(remote)
	if value == "" {
		return "", 0, false
	}
	if strings.Contains(value, "://") {
		u, err := url.Parse(value)
		if err != nil || !strings.EqualFold(u.Scheme, "ssh") {
			return "", 0, false
		}
		if _, err := parseRemote(value); err != nil {
			return "", 0, false
		}
		host = u.Hostname()
		if host == "" {
			return "", 0, false
		}
		if strings.Contains(host, ":") {
			if net.ParseIP(host) == nil {
				return "", 0, false
			}
		} else if !safeHostName(host) {
			return "", 0, false
		}
		port = 22
		if p := u.Port(); p != "" {
			n, err := strconv.Atoi(p)
			if err != nil || n < 1 || n > 65535 {
				return "", 0, false
			}
			port = n
		}
		return strings.ToLower(host), port, true
	}
	if _, err := parseRemote(value); err != nil {
		return "", 0, false
	}
	host, _, ok = splitScp(value)
	if !ok || host == "" {
		return "", 0, false
	}
	return strings.ToLower(host), 22, true
}

func safeLoginName(user string) bool {
	if user == "" || len(user) > 64 || strings.HasPrefix(user, "-") {
		return false
	}
	for _, r := range user {
		switch {
		case isAlphaNum(r):
		case r == '.' || r == '_' || r == '-':
		default:
			return false
		}
	}
	return true
}

func safeHostName(host string) bool {
	if host == "" || len(host) > 253 || strings.HasPrefix(host, "-") {
		return false
	}
	for _, r := range host {
		switch {
		case isAlphaNum(r):
		case r == '.' || r == '-' || r == '_':
		default:
			return false
		}
	}
	return true
}

func safeScpPath(path string) bool {
	if path == "" || len(path) > 400 {
		return false
	}
	// A path that starts with a dot is relative to the remote home directory
	// and is not a repository anybody named; one that starts with a dash would
	// arrive at the remote command as an option.
	if strings.HasPrefix(path, ".") || strings.HasPrefix(path, "-") {
		return false
	}
	for _, r := range path {
		switch {
		case isAlphaNum(r):
		case r == '.' || r == '_' || r == '-' || r == '/' || r == '~' || r == '+' || r == '@':
		default:
			return false
		}
	}
	return true
}

func isAlphaNum(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

// checkPlainPath says whether a path is spelled plainly: absolute, with no empty
// component and no "." or ".." segment.
//
// A path that climbs is refused rather than cleaned. filepath.Clean turns
// /a/../b into /b, so the authorization below would then judge a different path
// than the one that was written, and a request that climbed out of the managed
// directory would arrive at the check looking like one that had never left it.
func checkPlainPath(p string) error {
	if p == "" {
		return fmt.Errorf("%w: 路径不能为空", GitError)
	}
	if strings.ContainsRune(p, 0) {
		return fmt.Errorf("%w: 路径里有 NUL 字节", GitError)
	}
	if !filepath.IsAbs(p) {
		return fmt.Errorf("%w: 路径 %q 不是绝对路径", GitError, p)
	}
	if p == string(filepath.Separator) {
		// The root is spelled plainly and has no segment to refuse. Whether it
		// is allowed is the caller's question, and every caller answers no: it
		// is not inside DIR/sources and it is not inside DIR.
		return nil
	}
	for i, part := range strings.Split(p, string(filepath.Separator)) {
		if i == 0 {
			continue
		}
		switch part {
		case "":
			return fmt.Errorf("%w: 路径 %q 有空段", GitError, p)
		case ".", "..":
			return fmt.Errorf("%w: 路径 %q 带 %q 段", GitError, p, part)
		}
	}
	return nil
}

// IsFullOID reports whether a value is a complete commit object id.
func IsFullOID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

// ValidateRef checks the commit a distribution names. It is either a complete
// object id — the preferred form, because it cannot move — or the name of a
// branch/tag the resolve step turns into one before anything is fetched.
//
// A ref name is checked narrowly: git interprets a lot of syntax in a ref
// (`@{...}`, `^`, `~`, `:`, a leading `-`), and none of it belongs in a value
// that is compared against a record.
func ValidateRef(ref string) (string, bool, error) {
	value := strings.TrimSpace(ref)
	if value == "" {
		return "", false, fmt.Errorf("%w: 必须给出提交或引用", GitError)
	}
	if len(value) > 200 {
		return "", false, fmt.Errorf("%w: 提交或引用过长", GitError)
	}
	if strings.HasPrefix(value, "-") {
		return "", false, fmt.Errorf("%w: 提交或引用不能以 - 开头", GitError)
	}
	for _, r := range value {
		if r < 0x21 || r == 0x7f {
			return "", false, fmt.Errorf("%w: 提交或引用不能含空白或控制字符", GitError)
		}
	}
	lower := strings.ToLower(value)
	if IsFullOID(lower) {
		return lower, true, nil
	}
	if strings.Contains(value, "..") || strings.Contains(value, "@{") ||
		strings.ContainsAny(value, "^~:?*[\\ ") || strings.HasPrefix(value, "/") ||
		strings.HasSuffix(value, "/") || strings.HasSuffix(value, ".lock") {
		return "", false, fmt.Errorf("%w: 引用名含 Git 语法字符 %q", GitError, value)
	}
	for _, r := range value {
		switch {
		case isAlphaNum(r):
		case r == '/' || r == '.' || r == '_' || r == '-':
		default:
			return "", false, fmt.Errorf("%w: 引用名含不允许的字符 %q", GitError, rune(r))
		}
	}
	return value, false, nil
}

// ---------------------------------------------------------------------------
// The managed directory
// ---------------------------------------------------------------------------

// managedDir is the operator's managed directory (DIR), when this fetcher can
// see it.
//
// DIR is the one place the credentials, the Git host trust record and the
// offline sources live, and the credential source is the single value service.go
// hands over that names it: DirCredentialSource{Dir: Manager.Dir()}. A caller
// that installs some other CredentialSource does not thereby gain an offline
// source, and no request field can name a directory of its own.
func (f *GitFetcher) managedDir() string {
	switch source := f.Credentials.(type) {
	case DirCredentialSource:
		return strings.TrimSpace(source.Dir)
	case *DirCredentialSource:
		if source != nil {
			return strings.TrimSpace(source.Dir)
		}
	}
	return ""
}

// managedDirReal resolves DIR itself to a physical directory. Its errors are
// plain: the caller is the one that decides they are a refusal of a source.
func managedDirReal(dir string) (string, error) {
	value := strings.TrimSpace(dir)
	if value == "" {
		return "", errors.New("没有配置托管目录")
	}
	if !filepath.IsAbs(value) {
		return "", fmt.Errorf("托管目录 %q 不是绝对路径", value)
	}
	resolved, err := filepath.EvalSymlinks(value)
	if err != nil {
		return "", errors.New("托管目录不可用")
	}
	if info, serr := os.Stat(resolved); serr != nil || !info.IsDir() {
		return "", fmt.Errorf("托管目录 %q 不是目录", value)
	}
	return resolved, nil
}

// within reports whether one resolved path is inside a resolved directory. Both
// are physical paths already, so this is a comparison of whole path elements:
// /srv/luwu/keys-old is not inside /srv/luwu/keys.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// managedFile resolves one file the operator staged under DIR.
//
// The result is resolved through any symbolic link and compared with the
// resolved managed directory afterwards: a link under DIR that points elsewhere
// would turn "the key named in the interface" into any file this service can
// read, so an escaping link is refused rather than followed. A link that stays
// inside DIR is followed, and what was checked is then what is used.
func managedFile(dir string, parts ...string) (resolved string, err error) {
	realDir, err := managedDirReal(dir)
	if err != nil {
		return "", err
	}
	name := filepath.Join(parts...)
	path := filepath.Join(append([]string{realDir}, parts...)...)
	if _, lerr := os.Lstat(path); lerr != nil {
		return "", fmt.Errorf("读不到 %s", name)
	}
	resolved, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("%s 是断开的符号链接", name)
	}
	if !within(realDir, resolved) {
		return "", fmt.Errorf("%s 指向托管目录之外，拒绝", name)
	}
	return resolved, nil
}

// localSource resolves an offline repository source: an absolute path that is a
// directory under the operator's DIR/sources.
//
// The directory is the operator's own preparation, not a request field, and both
// sides are resolved before they are compared, so a symbolic link inside sources
// that points outside it is refused instead of followed. What comes back is the
// resolved directory, so what was authorized is what git is given.
func localSource(value, dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", fmt.Errorf("%w: 没有托管目录，离线本地来源不可用", GitError)
	}
	if err := checkPlainPath(value); err != nil {
		return "", err
	}
	realDir, err := managedDirReal(dir)
	if err != nil {
		return "", fmt.Errorf("%w: 离线本地来源不可用: %v", GitError, err)
	}
	sources, err := filepath.EvalSymlinks(filepath.Join(realDir, SourcesDir))
	if err != nil {
		return "", fmt.Errorf("%w: 托管目录里没有 %s/，离线本地来源不可用", GitError, SourcesDir)
	}
	if info, serr := os.Stat(sources); serr != nil || !info.IsDir() {
		return "", fmt.Errorf("%w: 托管目录里的 %s 不是目录", GitError, SourcesDir)
	}
	if !within(realDir, sources) {
		return "", fmt.Errorf("%w: 托管目录里的 %s 指向托管目录之外，拒绝", GitError, SourcesDir)
	}
	resolved, err := filepath.EvalSymlinks(value)
	if err != nil {
		return "", fmt.Errorf("%w: 离线来源 %q 不可用", GitError, value)
	}
	if !within(sources, resolved) {
		return "", fmt.Errorf("%w: 离线来源 %q 不在托管目录的 %s/ 之下，拒绝", GitError, value, SourcesDir)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("%w: 离线来源 %q 不是目录", GitError, value)
	}
	return resolved, nil
}

// ---------------------------------------------------------------------------
// Credentials
// ---------------------------------------------------------------------------

// GitCredential is what a credential reference resolves to: the environment a
// git child needs to authenticate, and a description of where it came from. It
// is never a value this package stores, logs or puts in a request.
type GitCredential struct {
	Env    []string
	Detail string
	// secrets are values (a token file's username and token) the caller must
	// scrub from any git output it reports. They are never logged themselves.
	secrets []string
}

// CredentialSource resolves an external credential reference for a Git
// operation. An implementation reads the credential where the operator put it
// (a key file under the managed directory, an agent) and hands back only what
// the child process needs.
type CredentialSource interface {
	GitCredential(ctx context.Context, ref string) (GitCredential, error)
}

// TokenCredentialSource is the HTTP(S) half of a credential source: it
// resolves a reference to the token file the askpass helper reads. A source
// that only implements CredentialSource can still serve SSH, but a private
// HTTPS fetch is refused with a clear message instead of falling back.
type TokenCredentialSource interface {
	GitTokenCredential(ctx context.Context, ref string) (GitCredential, error)
}

// DirCredentialSource resolves a reference against the managed directory (DIR):
//
//   - for SSH, `agent` means the ssh-agent of the account this service runs as,
//     and any other reference names a key file under DIR/keys. Whatever the
//     reference, the ssh command it produces is this service's own — see
//     gitSSHCommand;
//   - for HTTPS (and allow-listed plaintext HTTP), a reference names a token
//     file under DIR/tokens: line 1 is the username, line 2 is the token. Only
//     the file path is handed to the git child; the askpass helper reads it.
type DirCredentialSource struct {
	// Dir is the managed directory: the same one internal/managedssh owns, so
	// the operator prepares one directory and LuWu owns the whole of it.
	Dir string
}

// GitCredential implements CredentialSource (the SSH half).
func (s DirCredentialSource) GitCredential(_ context.Context, ref string) (GitCredential, error) {
	value := strings.TrimSpace(ref)
	if value == "" {
		return GitCredential{}, nil
	}
	// The host trust record comes first: without it there is nothing that says
	// which server this connection is to, and StrictHostKeyChecking=yes would
	// have nothing to check against.
	known, err := managedFile(s.Dir, GitKnownHosts)
	if err != nil {
		return GitCredential{}, fmt.Errorf("%w: SSH 主机密钥记录不可用: %v", GitError, err)
	}
	if value == agentCredential {
		command, cerr := gitSSHCommand(known, "")
		if cerr != nil {
			return GitCredential{}, cerr
		}
		return GitCredential{
			Env:    sshEnv(command),
			Detail: "ssh-agent",
		}, nil
	}
	path, err := managedKeyFile(s.Dir, value)
	if err != nil {
		return GitCredential{}, fmt.Errorf("%w: %v", GitError, err)
	}
	// The key file is read by ssh, not by this service: only its path is put in
	// the child's environment, and only inside a command ssh itself parses.
	command, err := gitSSHCommand(known, path)
	if err != nil {
		return GitCredential{}, err
	}
	return GitCredential{
		Env:    sshEnv(command),
		Detail: "managed key " + value,
	}, nil
}

// GitTokenCredential implements TokenCredentialSource (the HTTPS / HTTP half).
func (s DirCredentialSource) GitTokenCredential(_ context.Context, ref string) (GitCredential, error) {
	value := strings.TrimSpace(ref)
	if value == "" {
		return GitCredential{}, nil
	}
	if value == agentCredential {
		return GitCredential{}, fmt.Errorf("%w: agent 只能用于 SSH，不能用于 HTTPS/HTTP 凭据", GitError)
	}
	if !safeCredentialName(value) {
		return GitCredential{}, fmt.Errorf("%w: 凭据引用 %q 不是安全的名字", GitError, value)
	}
	path, cred, err := managedTokenFile(s.Dir, value)
	if err != nil {
		return GitCredential{}, fmt.Errorf("%w: 令牌凭据 %q 不可用: %v", GitError, value, err)
	}
	return GitCredential{
		Env:     []string{askpassTokenEnv + "=" + path},
		Detail:  "managed token " + value,
		secrets: []string{cred.Username, cred.Token},
	}, nil
}

// managedKeyFile resolves DIR/keys/<name> and checks what makes a usable SSH
// identity file: a plain named file inside DIR, regular, and readable by the
// service account only.
func managedKeyFile(dir, name string) (string, error) {
	if !safeCredentialName(name) {
		return "", fmt.Errorf("凭据引用 %q 不是安全的名字", name)
	}
	path, err := managedFile(dir, KeysDir, name)
	if err != nil {
		return "", fmt.Errorf("凭据 %q 不可用: %v", name, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("凭据 %q 读不到", name)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("凭据 %q 不是普通文件", name)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("凭据 %q 的权限过宽（需 0600）", name)
	}
	return path, nil
}

// tokenCredential is what a token file holds: the username on line 1 and the
// token on line 2. Neither value ever appears in an error, a log or an argv.
type tokenCredential struct {
	Username string
	Token    string
}

// managedTokenFile resolves DIR/tokens/<name> and validates it: inside DIR,
// regular, 0600, at most 8192 bytes, exactly two non-empty lines with no
// control characters. Errors name the reference and the reason only.
func managedTokenFile(dir, name string) (string, tokenCredential, error) {
	if !safeCredentialName(name) {
		return "", tokenCredential{}, fmt.Errorf("凭据引用 %q 不是安全的名字", name)
	}
	path, err := managedFile(dir, TokensDir, name)
	if err != nil {
		return "", tokenCredential{}, fmt.Errorf("令牌凭据 %q 不可用: %v", name, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", tokenCredential{}, fmt.Errorf("令牌凭据 %q 读不到", name)
	}
	if !info.Mode().IsRegular() {
		return "", tokenCredential{}, fmt.Errorf("令牌凭据 %q 不是普通文件", name)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", tokenCredential{}, fmt.Errorf("令牌凭据 %q 的权限过宽（需 0600）", name)
	}
	if info.Size() > maxTokenFileBytes {
		return "", tokenCredential{}, fmt.Errorf("令牌凭据 %q 过大（上限 %d 字节）", name, maxTokenFileBytes)
	}
	cred, rerr := readTokenFile(path)
	if rerr != nil {
		return "", tokenCredential{}, fmt.Errorf("令牌凭据 %q 格式不合法: %v", name, rerr)
	}
	return path, cred, nil
}

// readTokenFile reads a token file boundedly and parses it. The error never
// carries any part of the content.
func readTokenFile(path string) (tokenCredential, error) {
	file, err := os.Open(path)
	if err != nil {
		return tokenCredential{}, errors.New("读不到文件")
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxTokenFileBytes+1))
	if err != nil {
		return tokenCredential{}, errors.New("读取失败")
	}
	return parseTokenText(raw)
}

// parseTokenText is the token file format: CRLF is normalized to LF, exactly
// one trailing LF is dropped, and what remains must be exactly two lines: the
// username and the token. Both are non-empty and neither carries a NUL or any
// control character.
func parseTokenText(raw []byte) (tokenCredential, error) {
	if len(raw) > maxTokenFileBytes {
		return tokenCredential{}, fmt.Errorf("文件超过 %d 字节", maxTokenFileBytes)
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	text = strings.TrimSuffix(text, "\n")
	lines := strings.Split(text, "\n")
	if len(lines) != 2 {
		return tokenCredential{}, fmt.Errorf("必须恰好 2 行（第 1 行用户名、第 2 行令牌），实际 %d 行", len(lines))
	}
	for _, line := range lines {
		if line == "" {
			return tokenCredential{}, errors.New("用户名和令牌都不能为空")
		}
		for i := 0; i < len(line); i++ {
			if line[i] < 0x20 || line[i] == 0x7f {
				return tokenCredential{}, errors.New("不能含 NUL 或控制字符")
			}
		}
	}
	return tokenCredential{Username: lines[0], Token: lines[1]}, nil
}

// RunGitAskpass is the hidden `luwu __git-askpass` helper git runs as its
// GIT_ASKPASS program. It reads the token file named by
// LUWU_GIT_ASKPASS_TOKEN_FILE, re-validates it (an absolute, regular,
// non-symlink file with mode 0600 and at most 8192 bytes) and prints either
// the username or the token for the prompt git asked with. Any other prompt
// gets no output and a non-zero exit status.
func RunGitAskpass(args []string, getenv func(string) string, stdout, _ io.Writer) int {
	if getenv == nil || len(args) == 0 {
		return 1
	}
	path := getenv(askpassTokenEnv)
	cred, err := readAskpassTokenFile(path)
	if err != nil {
		return 1
	}
	prompt := strings.ToLower(args[0])
	switch {
	case strings.HasPrefix(prompt, "username"):
		fmt.Fprintln(stdout, cred.Username)
		return 0
	case strings.HasPrefix(prompt, "password"):
		fmt.Fprintln(stdout, cred.Token)
		return 0
	}
	return 1
}

// readAskpassTokenFile re-validates the token file at the moment the helper
// runs. os.Lstat rejects a symbolic link outright (a link that passed the
// earlier check could have been swapped for one that points elsewhere), and the
// opened file is compared with what was inspected before anything is read.
func readAskpassTokenFile(path string) (tokenCredential, error) {
	if path == "" || !filepath.IsAbs(path) {
		return tokenCredential{}, errors.New("令牌文件路径必须是绝对路径")
	}
	before, err := os.Lstat(path)
	if err != nil {
		return tokenCredential{}, errors.New("令牌文件不可用")
	}
	if before.Mode()&os.ModeSymlink != 0 {
		return tokenCredential{}, errors.New("令牌文件不能是符号链接")
	}
	if !before.Mode().IsRegular() {
		return tokenCredential{}, errors.New("令牌文件不是普通文件")
	}
	if before.Mode().Perm()&0o077 != 0 {
		return tokenCredential{}, errors.New("令牌文件权限过宽（需 0600）")
	}
	if before.Size() > maxTokenFileBytes {
		return tokenCredential{}, errors.New("令牌文件过大")
	}
	file, err := os.Open(path)
	if err != nil {
		return tokenCredential{}, errors.New("令牌文件不可用")
	}
	defer file.Close()
	after, err := file.Stat()
	if err != nil || after.Mode()&os.ModeSymlink != 0 || !after.Mode().IsRegular() || !os.SameFile(before, after) {
		return tokenCredential{}, errors.New("令牌文件在校验后发生了变化")
	}
	if after.Mode().Perm()&0o077 != 0 || after.Size() > maxTokenFileBytes {
		return tokenCredential{}, errors.New("令牌文件在校验后发生了变化")
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxTokenFileBytes+1))
	if err != nil {
		return tokenCredential{}, errors.New("令牌文件读取失败")
	}
	return parseTokenText(raw)
}

// sshEnv is the environment that points git at the one ssh command it may run.
//
// GIT_SSH_VARIANT is fixed to `ssh` so git takes OpenSSH's own argument forms
// instead of probing the command to guess which implementation it is.
func sshEnv(command string) []string {
	return []string{
		"GIT_SSH_VARIANT=ssh",
		"GIT_SSH_COMMAND=" + command,
	}
}

// gitSSHCommand builds the one ssh command git may run.
//
// The command travels in GIT_SSH_COMMAND, and git hands that string to a shell
// (`sh -c "ssh ... <args>"`), so the string has two readers and therefore two
// layers of quoting:
//
//	the shell   every word is shellWord-quoted, so a directory name with a
//	            space, a quote, a `$` or a backtick arrives as one argument and
//	            is expanded by nobody
//	ssh         what follows `Keyword=` is split again by ssh's own option
//	            parser, so a path with a space is sshOptionValue-quoted inside
//	            the word: `-o UserKnownHostsFile='/srv/a b/git_known_hosts'`
//
// A quote of one layer is an ordinary character to the other. The order is
// fixed: the value is quoted for ssh first, and the whole word is quoted for
// the shell afterwards, because the shell is the last thing the string passes
// through. What ssh finally reads as a value is one path, whatever the
// operator called the directory.
//
// Every option other than those two paths is a constant of this file.
//
// What is fixed here, and why:
//
//	-F /dev/null                    the operator's ~/.ssh/config decides nothing:
//	                                a ProxyCommand, a LocalCommand, a relaxed
//	                                StrictHostKeyChecking or an extra
//	                                IdentityFile there cannot act on this call
//	BatchMode=yes                   nobody is at the keyboard: no passphrase,
//	                                password or host key prompt
//	StrictHostKeyChecking=yes       a host key that is unknown or changed fails
//	UserKnownHostsFile=DIR/git_known_hosts
//	                                the only record read; GlobalKnownHostsFile=no
//	                                means no machine-wide record either
//	IdentitiesOnly / IdentityAgent  one named key and no agent, or the agent and
//	                                no identity file: ~/.ssh/id_* is never offered
//	ForwardAgent, ForwardX11, ClearAllForwardings, PermitLocalCommand, Tunnel,
//	ProxyCommand=none, ProxyJump=none
//	                                nothing is forwarded, tunnelled or executed
//	                                on either side
//	ControlMaster=no, ControlPath=none, RequestTTY=no
//	                                no shared master another session could use,
//	                                and no terminal
func gitSSHCommand(knownHosts, identity string) (string, error) {
	knownWord, err := sshOptionWord("UserKnownHostsFile", knownHosts)
	if err != nil {
		return "", err
	}
	words := []string{
		"ssh",
		"-F", os.DevNull,
		"-T",
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=yes",
		"-o", knownWord,
		"-o", "GlobalKnownHostsFile=" + os.DevNull,
		"-o", "CheckHostIP=no",
		"-o", "HashKnownHosts=no",
		"-o", "UpdateHostKeys=no",
		"-o", "LogLevel=ERROR",
		"-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-o", "ForwardAgent=no",
		"-o", "ForwardX11=no",
		"-o", "ForwardX11Trusted=no",
		"-o", "ClearAllForwardings=yes",
		"-o", "PermitLocalCommand=no",
		"-o", "Tunnel=no",
		"-o", "ProxyCommand=none",
		"-o", "ProxyJump=none",
		"-o", "ControlMaster=no",
		"-o", "ControlPath=none",
		"-o", "RequestTTY=no",
	}
	if identity == "" {
		words = append(words,
			"-o", "IdentitiesOnly=no",
			"-o", "IdentityAgent=SSH_AUTH_SOCK",
			"-o", "IdentityFile=none",
		)
	} else {
		identityWord, ierr := sshOptionWord("IdentityFile", identity)
		if ierr != nil {
			return "", ierr
		}
		words = append(words,
			"-o", "IdentitiesOnly=yes",
			"-o", "IdentityAgent=none",
			"-o", identityWord,
		)
	}
	quoted := make([]string, len(words))
	for i, word := range words {
		quoted[i] = shellWord(word)
	}
	return strings.Join(quoted, " "), nil
}

// sshOptionWord builds one `-o` argument: the keyword, `=`, and its value
// quoted the way ssh's own parser reads it.
//
// A value ssh cannot be given safely — an empty one, or one with a control
// character in it — is refused rather than quoted, because there is no quoting
// that makes a newline inside an option mean what the caller intended.
func sshOptionWord(keyword, value string) (string, error) {
	if value == "" {
		return "", fmt.Errorf("%w: SSH 选项 %s 没有取值", GitError, keyword)
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("%w: SSH 选项 %s 的取值含控制字符", GitError, keyword)
		}
	}
	return keyword + "=" + sshOptionValue(value), nil
}

// sshOptionValue quotes one option value for ssh's own word splitter.
//
// ssh does not take everything after `Keyword=` as one opaque string. A space
// ends the value — `UserKnownHostsFile=/srv/a b/kh` is two files and
// `IdentityFile=/srv/a b/kh` is a fatal "extra arguments" — and a quote or a
// backslash is read as quoting or as an escape, and a `#` at the start of a
// value is read as a comment. A value that contains any of them therefore
// carries the quotes ssh needs, and only then: single quotes when the value has
// no single quote of its own, double quotes when it does.
//
// A backslash is doubled in both forms, because ssh escapes with it inside its
// quotes too: a single trailing backslash would otherwise swallow the closing
// quote and the option would end as "invalid quotes". Nothing else in the value
// means anything to ssh, and the shell never sees the value outside the
// shellWord quoting around the whole argument.
func sshOptionValue(value string) string {
	needsQuoting := false
	for _, r := range value {
		if r == ' ' || r == '\t' || r == '\'' || r == '"' || r == '\\' || r == '#' {
			needsQuoting = true
			break
		}
	}
	if !needsQuoting {
		return value
	}
	if !strings.Contains(value, "'") {
		return "'" + strings.ReplaceAll(value, `\`, `\\`) + "'"
	}
	escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value)
	return `"` + escaped + `"`
}

// shellWord quotes one value so a shell reads it as exactly one word.
//
// A value of letters, digits and the punctuation that has no meaning to a shell
// is left as it is; anything else — a space, a quote, a `$` in a directory name
// — is wrapped in single quotes, with each single quote inside it closed,
// escaped with a backslash and reopened. Single quotes are the one form a shell
// does not expand, so the path ssh receives is the path that was checked, byte
// for byte.
func shellWord(value string) string {
	if value == "" {
		return "''"
	}
	safe := true
	for _, r := range value {
		switch {
		case isAlphaNum(r):
		case r == '/' || r == '.' || r == '_' || r == '-' || r == '+' || r == '=' || r == ':' || r == ',' || r == '@' || r == '%':
		default:
			safe = false
		}
	}
	if safe {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func safeCredentialName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for i, r := range name {
		switch {
		case isAlphaNum(r):
		case i > 0 && (r == '.' || r == '_' || r == '-'):
		default:
			return false
		}
	}
	return !strings.Contains(name, "..")
}

// ---------------------------------------------------------------------------
// Running git
// ---------------------------------------------------------------------------

// GitRunner runs one fixed argv command. It never goes through a shell: argv is
// a list built here from validated values, so no branch name, remote or path
// can become a command.
type GitRunner interface {
	Run(ctx context.Context, dir string, argv []string, extraEnv []string) (gitops.Result, error)
}

// ExecGit is the real runner: os/exec with the argv as given, a scrubbed
// environment, no terminal and a timeout.
type ExecGit struct {
	// Bin is the git executable; empty means "git" from PATH.
	Bin string
	// Timeout bounds one command; defaults to 60 seconds.
	Timeout time.Duration
}

// Run executes one command. A non-zero exit code is part of the result; only
// failing to start git is an error.
func (e ExecGit) Run(ctx context.Context, dir string, argv []string, extraEnv []string) (gitops.Result, error) {
	bin := e.Bin
	if bin == "" {
		bin = "git"
	}
	timeout := e.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, bin, argv...)
	cmd.Dir = dir
	cmd.Env = gitChildEnv(extraEnv)
	// No terminal is attached and none may be opened: stdin stays on the null
	// device, so nothing can wait for an answer nobody is there to give.
	cmd.Stdin = nil
	// A hook or a helper that outlives git must not hold the pipes open: once
	// the command has ended, or its time is up, Wait returns anyway.
	cmd.WaitDelay = waitDelay
	res := gitops.Result{Argv: append([]string{bin}, argv...)}
	var stdout, stderr boundedBuffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	res.Stdout = stdout.String()
	res.Stderr = stderr.String()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		return res, fmt.Errorf("%w: %v", gitops.ErrGitUnavailable, err)
	}
	return res, nil
}

// waitDelay bounds how long one command's pipes may stay open after git itself
// has ended or its time is up.
const waitDelay = 2 * time.Second

// gitChildEnv is the environment every git child gets: this process's own,
// minus everything git reads as a redirection or as a prompt, plus the fixed
// settings that make one command behave the same for every caller, plus the
// credentials of this one call.
//
// An inherited GIT_DIR / GIT_WORK_TREE / GIT_INDEX_FILE points a command at
// another repository; an inherited GIT_CONFIG_COUNT with its KEY/VALUE pairs
// injects configuration nothing in the record shows; an inherited askpass or
// credential helper makes git wait for a person this service has no terminal
// for. All of them are dropped — every GIT_* variable is, and the ones this
// package needs are set again from scratch.
func gitChildEnv(extra []string) []string {
	parent := os.Environ()
	env := make([]string, 0, len(parent)+len(extra)+8)
	replace := map[string]bool{}
	for _, kv := range extra {
		key, _, _ := strings.Cut(kv, "=")
		replace[strings.ToUpper(key)] = true
	}
	for _, kv := range parent {
		key, _, _ := strings.Cut(kv, "=")
		upper := strings.ToUpper(key)
		switch {
		case strings.HasPrefix(upper, "GIT_"):
			// Rebuilt below.
		case strings.HasPrefix(upper, "LUWU_GIT_ASKPASS_"):
			// Rebuilt below: only the token file of this one call may reach
			// the askpass helper.
		case upper == "SSH_ASKPASS", upper == "SSH_ASKPASS_REQUIRE":
		case upper == "LC_ALL", upper == "LANGUAGE":
		case replace[upper]:
		default:
			env = append(env, kv)
		}
	}
	env = append(env,
		"GIT_TERMINAL_PROMPT=0",
		"GCM_INTERACTIVE=never",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"LC_ALL=C",
	)
	env = append(env, extra...)
	return env
}

// boundedBuffer keeps at most maxGitOutput bytes of one command's output.
type boundedBuffer struct {
	buf []byte
}

const maxGitOutput = 1 << 20

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if room := maxGitOutput - len(b.buf); room > 0 {
		if len(p) > room {
			b.buf = append(b.buf, p[:room]...)
		} else {
			b.buf = append(b.buf, p...)
		}
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string { return string(b.buf) }

// ---------------------------------------------------------------------------
// The central Git source
// ---------------------------------------------------------------------------

// FetchInput is one distribution's Git source: a trusted remote, the commit to
// bring over and the credential reference to reach it with.
type FetchInput struct {
	Remote        string
	Ref           string
	CredentialRef string
}

// Bundle is a verified bundle holding exactly one pinned commit.
type Bundle struct {
	// Path is the bundle file. The caller removes it when the job is done.
	Path string
	// Size is the bundle's size in bytes.
	Size int64
	// OID is the commit the bundle carries, which is the one that was pinned.
	OID string
	// Detail records where the commit came from, for the audit trail.
	Detail string
}

// Fetcher turns a trusted remote plus a pinned commit into a bundle.
type Fetcher interface {
	// Resolve turns a ref name into the commit it points at right now. A ref
	// that is already a complete object id resolves to itself without asking
	// anybody.
	Resolve(ctx context.Context, in FetchInput) (string, error)
	// Bundle fetches the pinned commit and writes a bundle holding it.
	Bundle(ctx context.Context, in FetchInput, oid string) (Bundle, error)
}

// The two kinds of reference a remote advertises that this service lists.
const (
	refKindBranch = "branch"
	refKindTag    = "tag"
)

// RemoteRef is one branch or tag a remote advertises. Name has the
// refs/heads/ or refs/tags/ prefix stripped, Kind is "branch" or "tag", and OID
// is the full object id — for an annotated tag it is the commit the tag peels
// to, not the tag object itself.
type RemoteRef struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	OID  string `json:"oid"`
}

// RefLister is the optional half of a Fetcher that can list what a remote
// advertises. It is separate from Fetcher so a fetcher that only resolves and
// bundles stays usable.
type RefLister interface {
	ListRefs(ctx context.Context, in FetchInput) ([]RemoteRef, error)
}

// GitFetcher is the central Git source: a bare mirror per trusted remote under
// the data directory, and one bundle per distribution.
//
// It never pushes, never writes to the node, never runs a shell and never puts
// a credential in a command line: what it hands on is a bundle file, and the
// node receives it as the payload of one node agent call.
type GitFetcher struct {
	// CacheDir holds one bare mirror per source.
	CacheDir string
	// WorkDir holds the bundles while they are being delivered.
	WorkDir string
	// Runner runs git; defaults to ExecGit.
	Runner GitRunner
	// Credentials resolves a credential reference; defaults to
	// DirCredentialSource over the managed directory. Its Dir is also where the
	// offline sources and the Git host trust record are looked for: there is
	// one managed directory, and no second way to name it.
	Credentials CredentialSource
	// MaxBundleBytes bounds one bundle; defaults to maxBundleBytes.
	MaxBundleBytes int64
	// Now is the clock, for the bundle file name.
	Now func() time.Time
	// HTTPAllowHosts is the operator's plaintext HTTP allow list: exact,
	// normalized host:port strings (see ParseHTTPAllowHosts). Empty refuses
	// every http:// source.
	HTTPAllowHosts []string
	// AskpassDir holds the generated GIT_ASKPASS wrapper script; defaults to
	// filepath.Join(WorkDir, "askpass").
	AskpassDir string
	// AskpassCommand is the command the wrapper script execs with git's prompt
	// arguments; defaults to [os.Executable(), "__git-askpass"]. It is a field
	// so tests can point the wrapper at a test binary.
	AskpassCommand []string

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func (f *GitFetcher) runner() GitRunner {
	if f.Runner == nil {
		f.Runner = ExecGit{}
	}
	return f.Runner
}

func (f *GitFetcher) limit() int64 {
	if f.MaxBundleBytes <= 0 {
		return maxBundleBytes
	}
	return f.MaxBundleBytes
}

// lockFor serializes the operations of one cache repository: two jobs may
// fetch from the same source at the same time, and a bare mirror shared between
// two concurrent fetches is a race.
func (f *GitFetcher) lockFor(key string) *sync.Mutex {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.locks == nil {
		f.locks = map[string]*sync.Mutex{}
	}
	if m, ok := f.locks[key]; ok {
		return m
	}
	m := &sync.Mutex{}
	f.locks[key] = m
	return m
}

func (f *GitFetcher) cachePath(src gitSource) string {
	// The kind is part of the name: the same digest of an https URL and of a
	// local path names two different sources, and two sources must never share
	// one object store. The credential reference is part of it as well: two
	// references (or anonymous access) to one URL never share a bare mirror,
	// so revoking one reference cannot leave its objects behind for another.
	sum := sha256Hex([]byte(src.Kind.String() + ":" + src.Value + ":" + strings.TrimSpace(src.CredentialRef)))
	return filepath.Join(f.CacheDir, sum+".git")
}

// resolveSource turns a fetch input into what git is given: a validated source
// and the environment one command may carry — the transport allowlist of that
// kind and, for HTTP(S), the optional CA bundle and credential of the named
// reference.
//
// The four kinds differ in more than a string:
//
//   - https: an empty credential reference is an anonymous fetch. Otherwise the
//     reference names a token file under DIR/tokens (never the string "agent"),
//     and the token reaches git only through the askpass wrapper — never through
//     the URL, argv or a log line;
//   - http: the same credential rule, reachable only when the operator
//     allow-listed its exact host:port at startup;
//   - ssh: a credential reference is required. The command it resolves to is
//     this service's own, never the operator's ssh configuration and never a
//     default identity file;
//   - local: the path must be a repository the operator staged under
//     DIR/sources. It is resolved through every symbolic link first and refused
//     if it lands anywhere else.
func (f *GitFetcher) resolveSource(ctx context.Context, in FetchInput) (gitSource, []string, string, error) {
	src, err := parseRemoteWithAllowHosts(in.Remote, f.HTTPAllowHosts)
	if err != nil {
		return gitSource{}, nil, "", err
	}
	credRef := strings.TrimSpace(in.CredentialRef)
	src.CredentialRef = credRef
	switch src.Kind {
	case remoteLocal:
		if credRef != "" {
			return gitSource{}, nil, "", fmt.Errorf("%w: 离线本地来源不接受凭据引用", GitError)
		}
		local, lerr := localSource(src.Value, f.managedDir())
		if lerr != nil {
			return gitSource{}, nil, "", lerr
		}
		src.Value = local
		return src, []string{src.Kind.allowProtocol()}, "", nil
	case remoteSSH:
		if credRef == "" {
			return gitSource{}, nil, "", fmt.Errorf("%w: SSH 来源必须给出 credential_ref", GitError)
		}
		credEnv, detail, secrets, cerr := f.credentialEnv(ctx, src.Kind, credRef)
		if cerr != nil {
			return gitSource{}, nil, "", cerr
		}
		src.secrets = secrets
		return src, append([]string{src.Kind.allowProtocol()}, credEnv...), detail, nil
	case remoteHTTPS, remoteHTTP:
		env := []string{src.Kind.allowProtocol()}
		if src.Kind == remoteHTTPS {
			caEnv, caErr := f.caBundleEnv()
			if caErr != nil {
				return gitSource{}, nil, "", caErr
			}
			env = append(env, caEnv...)
		}
		if credRef == "" {
			return src, env, "", nil
		}
		if credRef == agentCredential {
			return gitSource{}, nil, "", fmt.Errorf("%w: agent 只能用于 SSH 凭据；%s 来源请填写 %s/ 下的令牌文件名或留空匿名拉取", GitError, src.Kind, TokensDir)
		}
		credEnv, detail, secrets, cerr := f.credentialEnv(ctx, src.Kind, credRef)
		if cerr != nil {
			return gitSource{}, nil, "", cerr
		}
		env = append(env, credEnv...)
		src.secrets = secrets
		return src, env, detail, nil
	}
	return gitSource{}, nil, "", fmt.Errorf("%w: 不支持的来源类型", GitError)
}

// caBundleEnv is the GIT_SSL_CAINFO of a managed custom CA bundle, when the
// operator put one under DIR/git_ca_bundle.pem.
//
// A missing file means the system trust store is used as is. Anything else — a
// broken link, a link that escapes DIR, a directory, an unreadable entry — is
// a refusal: silently falling back to the system store after a CA was staged
// would authenticate against a trust set nobody chose.
func (f *GitFetcher) caBundleEnv() ([]string, error) {
	dir := f.managedDir()
	if dir == "" {
		return nil, nil
	}
	realDir, err := managedDirReal(dir)
	if err != nil {
		return nil, fmt.Errorf("%w: 自定义 CA 包不可检查：%v", GitError, err)
	}
	path := filepath.Join(realDir, GitCABundle)
	if _, lerr := os.Lstat(path); lerr != nil {
		if os.IsNotExist(lerr) {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: 自定义 CA 包 %s 不可用", GitError, GitCABundle)
	}
	resolved, err := managedFile(dir, GitCABundle)
	if err != nil {
		return nil, fmt.Errorf("%w: 自定义 CA 包 %s 不可用: %v", GitError, GitCABundle, err)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: 自定义 CA 包 %s 不是普通文件", GitError, GitCABundle)
	}
	return []string{"GIT_SSL_CAINFO=" + resolved}, nil
}

// credentialEnv resolves a credential reference into the environment of one
// command.
//
// What a CredentialSource hands back is checked before it is used, and the
// allowed names depend on the kind of source: SSH may only set the two
// variables that name the ssh command, HTTP(S) only the askpass and token
// file variables. A credential is not allowed to point git at another config,
// add an ssh command, set a transport option or name a second transport — the
// rest of the environment is built by gitChildEnv and nothing else. The check
// names the variable and never echoes its value, so a secret cannot reach a
// log through a refusal.
func (f *GitFetcher) credentialEnv(ctx context.Context, kind remoteKind, ref string) ([]string, string, []string, error) {
	source := f.Credentials
	if source == nil {
		return nil, "", nil, fmt.Errorf("%w: 私有来源需要外部凭据引用，但没有可用的凭据来源", GitError)
	}
	var (
		cred GitCredential
		err  error
	)
	if kind.isHTTP() {
		tokens, ok := source.(TokenCredentialSource)
		if !ok {
			return nil, "", nil, fmt.Errorf("%w: 这个凭据来源不支持 HTTPS/HTTP 令牌引用", GitError)
		}
		cred, err = tokens.GitTokenCredential(ctx, ref)
	} else {
		cred, err = source.GitCredential(ctx, ref)
	}
	if err != nil {
		return nil, "", nil, err
	}
	env := make([]string, 0, len(cred.Env))
	for _, kv := range cred.Env {
		key, _, ok := strings.Cut(kv, "=")
		if !ok || key == "" {
			return nil, "", nil, fmt.Errorf("%w: 凭据来源返回了不可解析的环境项", GitError)
		}
		if kind.isHTTP() {
			switch key {
			case "GIT_ASKPASS", askpassTokenEnv:
			default:
				return nil, "", nil, fmt.Errorf("%w: HTTP(S) 凭据来源只能设置 askpass 变量（收到 %q）", GitError, key)
			}
		} else {
			switch key {
			case "GIT_SSH_COMMAND", "GIT_SSH_VARIANT":
			default:
				return nil, "", nil, fmt.Errorf("%w: 凭据来源只能设置 SSH 命令（收到 %q）", GitError, key)
			}
		}
		env = append(env, kv)
	}
	if kind.isHTTP() {
		tokenFile := ""
		for _, kv := range env {
			if key, value, _ := strings.Cut(kv, "="); key == askpassTokenEnv {
				tokenFile = value
			}
		}
		if tokenFile == "" {
			return nil, "", nil, fmt.Errorf("%w: HTTP(S) 凭据来源没有给出令牌文件", GitError)
		}
		script, serr := f.ensureAskpassScript()
		if serr != nil {
			return nil, "", nil, serr
		}
		// The askpass wrapper is this service's own script: any GIT_ASKPASS a
		// credential source returned is replaced rather than trusted.
		filtered := make([]string, 0, len(env)+1)
		for _, kv := range env {
			if key, _, _ := strings.Cut(kv, "="); key == "GIT_ASKPASS" {
				continue
			}
			filtered = append(filtered, kv)
		}
		env = append(filtered, "GIT_ASKPASS="+script)
	}
	return env, cred.Detail, cred.secrets, nil
}

// PlaintextHTTPNote is the marker every step detail, bundle detail and audit
// summary of a plaintext HTTP fetch carries.
const PlaintextHTTPNote = "明文 HTTP：凭据与代码明文传输"

// IsPlaintextHTTP reports whether a validated remote is an http:// URL.
func IsPlaintextHTTP(remote string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(remote)), "http://")
}

// httpGuardArgs are the `-c` options placed before a subcommand of a
// credentialed HTTP(S) fetch: redirects are never followed (a redirect would
// carry the Authorization header or re-point the fetch at another host), and
// any credential helper is cleared so only our askpass answers.
func httpGuardArgs(src gitSource) []string {
	if !src.Kind.isHTTP() || strings.TrimSpace(src.CredentialRef) == "" {
		return nil
	}
	return []string{"-c", "http.followRedirects=false", "-c", "credential.helper="}
}

func withHTTPGuard(src gitSource, args []string) []string {
	guard := httpGuardArgs(src)
	if len(guard) == 0 {
		return args
	}
	out := make([]string, 0, len(guard)+len(args))
	out = append(out, guard...)
	out = append(out, args...)
	return out
}

// askpassDir is where the GIT_ASKPASS wrapper script lives.
func (f *GitFetcher) askpassDir() string {
	if dir := strings.TrimSpace(f.AskpassDir); dir != "" {
		return dir
	}
	if strings.TrimSpace(f.WorkDir) == "" {
		return ""
	}
	return filepath.Join(f.WorkDir, "askpass")
}

// ensureAskpassScript writes the wrapper script git runs as GIT_ASKPASS. It
// execs the service command with the hidden __git-askpass subcommand and
// passes git's own prompt arguments through, so the token never appears on a
// command line. The write is atomic: a temp file is chmod'ed 0700 and renamed
// over the final path.
func (f *GitFetcher) ensureAskpassScript() (string, error) {
	dir := f.askpassDir()
	if dir == "" {
		return "", fmt.Errorf("%w: 没有可写的工作目录，无法生成 askpass 包装脚本", GitError)
	}
	command := f.AskpassCommand
	if len(command) == 0 {
		exe, err := os.Executable()
		if err != nil || strings.TrimSpace(exe) == "" {
			return "", fmt.Errorf("%w: 无法定位当前可执行文件，不能生成 askpass 包装脚本", GitError)
		}
		command = []string{exe, "__git-askpass"}
	}
	words := make([]string, 0, len(command)+1)
	for _, w := range command {
		if w == "" || strings.ContainsRune(w, 0) {
			return "", fmt.Errorf("%w: askpass 命令不可用", GitError)
		}
		words = append(words, shellWord(w))
	}
	words = append(words, `"$@"`)
	content := "#!/bin/sh\nexec " + strings.Join(words, " ") + "\n"

	// Two concurrent fetches may need the same wrapper script. The lock
	// serializes the check-and-write; an already identical wrapper (regular
	// file, not a symlink, mode 0700, same bytes) is reused as is.
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("%w: 无法创建 askpass 目录", GitError)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", fmt.Errorf("%w: 无法设置 askpass 目录权限", GitError)
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("%w: askpass 目录不可用", GitError)
	}
	path := filepath.Join(absDir, "luwu-git-askpass")
	if info, lerr := os.Lstat(path); lerr == nil {
		if info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() &&
			info.Mode().Perm() == 0o700 && info.Size() == int64(len(content)) {
			if raw, rerr := os.ReadFile(path); rerr == nil && string(raw) == content {
				return path, nil
			}
		}
	}
	tmp, err := os.CreateTemp(absDir, ".luwu-git-askpass-*")
	if err != nil {
		return "", fmt.Errorf("%w: 无法写入 askpass 包装脚本", GitError)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		cleanup()
		return "", fmt.Errorf("%w: 无法写入 askpass 包装脚本", GitError)
	}
	if err := tmp.Chmod(0o700); err != nil {
		_ = tmp.Close()
		cleanup()
		return "", fmt.Errorf("%w: 无法设置 askpass 包装脚本权限", GitError)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return "", fmt.Errorf("%w: 无法写入 askpass 包装脚本", GitError)
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return "", fmt.Errorf("%w: 无法落盘 askpass 包装脚本", GitError)
	}
	return path, nil
}

// Resolve turns the requested ref into the one commit this job will carry.
func (f *GitFetcher) Resolve(ctx context.Context, in FetchInput) (string, error) {
	ref, isOID, err := ValidateRef(in.Ref)
	if err != nil {
		return "", err
	}
	if isOID {
		// Nothing to ask: the caller named the commit, and it is pinned.
		return ref, nil
	}
	src, env, _, err := f.resolveSource(ctx, in)
	if err != nil {
		return "", err
	}
	dir, err := f.prepareCache(ctx, src, env)
	if err != nil {
		return "", err
	}
	lock := f.lockFor(dir)
	lock.Lock()
	defer lock.Unlock()

	// Ask which commit the name points at. The patterns are fixed strings built
	// from a validated ref, so nothing here can be read as an option.
	patterns := []string{ref, "refs/heads/" + ref, "refs/tags/" + ref, "refs/tags/" + ref + "^{}"}
	argv := append(withHTTPGuard(src, []string{"ls-remote", "--", src.Value}), patterns...)
	res, err := f.runner().Run(ctx, dir, argv, env)
	if err != nil {
		return "", fmt.Errorf("%w: 无法读取远端引用: %v", GitError, err)
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("%w: 无法读取远端引用: %s", GitError, src.problem(res))
	}
	return pickResolved(ref, res.Stdout)
}

// pickResolved reads ls-remote output and picks the one commit the requested
// name stands for. Two different commits for one name is an ambiguity this
// service refuses rather than guesses.
func pickResolved(ref, out string) (string, error) {
	var heads, peeled, others []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		oid, name := strings.ToLower(fields[0]), fields[1]
		if !IsFullOID(oid) {
			continue
		}
		switch name {
		case "refs/heads/" + ref:
			heads = append(heads, oid)
		case "refs/tags/" + ref + "^{}":
			peeled = append(peeled, oid)
		case "refs/tags/" + ref:
			others = append(others, oid)
		}
	}
	for _, set := range [][]string{heads, peeled, others} {
		unique := uniqueStrings(set)
		if len(unique) == 1 {
			return unique[0], nil
		}
		if len(unique) > 1 {
			return "", fmt.Errorf("%w: 引用 %q 指向多个提交，无法固定", GitError, ref)
		}
	}
	return "", fmt.Errorf("%w: 远端没有引用 %q", GitError, ref)
}

// ListRefs asks a trusted remote for the branches and tags it advertises
// without fetching any object.
//
// It goes through the same source validation, transport allowlist, host trust
// record and credential reference as Resolve: the command is the same `git
// ls-remote` Resolve runs, only without naming a ref. A remote that cannot be
// listed is refused for the same reasons a fetch from it would be.
func (f *GitFetcher) ListRefs(ctx context.Context, in FetchInput) ([]RemoteRef, error) {
	src, env, _, err := f.resolveSource(ctx, FetchInput{Remote: in.Remote, CredentialRef: in.CredentialRef})
	if err != nil {
		return nil, err
	}
	dir, err := f.prepareCache(ctx, src, env)
	if err != nil {
		return nil, err
	}
	lock := f.lockFor(dir)
	lock.Lock()
	defer lock.Unlock()

	// --heads --tags is the narrow command: the remote's notes, replace refs
	// and other namespaces are not candidate refs for a distribution.
	argv := withHTTPGuard(src, []string{"ls-remote", "--heads", "--tags", "--", src.Value})
	res, err := f.runner().Run(ctx, dir, argv, env)
	if err != nil {
		return nil, fmt.Errorf("%w: 无法读取远端引用: %v", GitError, err)
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("%w: 无法读取远端引用: %s", GitError, src.problem(res))
	}
	return parseRemoteRefs(res.Stdout), nil
}

// parseRemoteRefs reads `git ls-remote --heads --tags` output.
//
// A tag appears twice when it is annotated: the tag object and its peeled
// `^{}` commit. The peeled commit is what a pin can name, so it replaces the
// tag object id and each tag is reported once. A line whose object id is not a
// full commit/object id is dropped rather than guessed at.
//
// Branches sort before tags. Inside a kind main comes first, then master, then
// the rest in name order.
func parseRemoteRefs(out string) []RemoteRef {
	branches := map[string]string{}
	tags := map[string]string{}
	peeled := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		oid, name := strings.ToLower(fields[0]), fields[1]
		if !IsFullOID(oid) {
			continue
		}
		switch {
		case strings.HasPrefix(name, "refs/heads/"):
			ref := strings.TrimPrefix(name, "refs/heads/")
			if ref != "" {
				branches[ref] = oid
			}
		case strings.HasPrefix(name, "refs/tags/"):
			ref := strings.TrimPrefix(name, "refs/tags/")
			if ref == "" {
				continue
			}
			if base, isPeeled := strings.CutSuffix(ref, "^{}"); isPeeled {
				if base != "" {
					peeled[base] = oid
				}
				continue
			}
			tags[ref] = oid
		}
	}
	refs := make([]RemoteRef, 0, len(branches)+len(tags))
	for _, name := range sortedRefNames(branches) {
		refs = append(refs, RemoteRef{Name: name, Kind: refKindBranch, OID: branches[name]})
	}
	for _, name := range sortedRefNames(tags) {
		oid := tags[name]
		if commit, ok := peeled[name]; ok {
			oid = commit
		}
		refs = append(refs, RemoteRef{Name: name, Kind: refKindTag, OID: oid})
	}
	return refs
}

// sortedRefNames orders the names of one kind: main first, then master, then
// the rest lexicographically.
func sortedRefNames(refs map[string]string) []string {
	names := make([]string, 0, len(refs))
	for name := range refs {
		names = append(names, name)
	}
	rank := func(name string) int {
		switch name {
		case "main":
			return 0
		case "master":
			return 1
		}
		return 2
	}
	sort.Slice(names, func(i, j int) bool {
		if ri, rj := rank(names[i]), rank(names[j]); ri != rj {
			return ri < rj
		}
		return names[i] < names[j]
	})
	return names
}

func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range in {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// Bundle fetches one pinned commit from a trusted remote and writes a bundle
// that holds exactly that commit, on the pinned branch.
func (f *GitFetcher) Bundle(ctx context.Context, in FetchInput, oid string) (Bundle, error) {
	pinned := strings.ToLower(strings.TrimSpace(oid))
	if !IsFullOID(pinned) {
		return Bundle{}, fmt.Errorf("%w: %q 不是完整的提交对象 ID", GitError, oid)
	}
	src, env, credDetail, err := f.resolveSource(ctx, in)
	if err != nil {
		return Bundle{}, err
	}
	dir, err := f.prepareCache(ctx, src, env)
	if err != nil {
		return Bundle{}, err
	}
	lock := f.lockFor(dir)
	lock.Lock()
	defer lock.Unlock()

	if err := f.fetchCommit(ctx, dir, src, pinned, env); err != nil {
		return Bundle{}, err
	}
	// The bundle names the pinned commit on the one branch both sides agree on.
	// `bundle create` needs a ref — a bare object id is refused by git itself —
	// and a ref this service owns is what makes the node's result checkable.
	if res, err := f.runner().Run(ctx, dir, []string{"update-ref", PinRef, pinned}, env); err != nil {
		return Bundle{}, fmt.Errorf("%w: 无法固定提交: %v", GitError, err)
	} else if res.ExitCode != 0 {
		return Bundle{}, fmt.Errorf("%w: 无法固定提交: %s", GitError, src.problem(res))
	}
	if err := os.MkdirAll(f.WorkDir, 0o700); err != nil {
		return Bundle{}, fmt.Errorf("%w: 无法创建分发目录", GitError)
	}
	name, err := randomName()
	if err != nil {
		return Bundle{}, fmt.Errorf("%w: 无法命名 bundle", GitError)
	}
	path := filepath.Join(f.WorkDir, name+".bundle")
	if res, err := f.runner().Run(ctx, dir, []string{"bundle", "create", path, PinRef}, env); err != nil {
		return Bundle{}, fmt.Errorf("%w: 无法生成 bundle: %v", GitError, err)
	} else if res.ExitCode != 0 {
		_ = os.Remove(path)
		return Bundle{}, fmt.Errorf("%w: 无法生成 bundle: %s", GitError, src.problem(res))
	}
	// What is about to be sent must be what was pinned: the bundle's own head is
	// read back before the file leaves this function, and both the commit and
	// the branch have to be the ones this service pinned.
	res, err := f.runner().Run(ctx, dir, []string{"bundle", "list-heads", path}, env)
	if err != nil {
		_ = os.Remove(path)
		return Bundle{}, fmt.Errorf("%w: 无法核对 bundle: %v", GitError, err)
	}
	if res.ExitCode != 0 || !bundleHeadsPinned(res.Stdout, pinned) {
		_ = os.Remove(path)
		return Bundle{}, fmt.Errorf("%w: bundle 的提交或分支与固定的不一致", GitError)
	}
	info, err := os.Stat(path)
	if err != nil {
		_ = os.Remove(path)
		return Bundle{}, fmt.Errorf("%w: 无法读取 bundle", GitError)
	}
	if info.Size() > f.limit() {
		_ = os.Remove(path)
		return Bundle{}, fmt.Errorf("%w: bundle 超过大小上限（%d 字节）", GitError, info.Size())
	}
	detail := "bundle " + shortOID(pinned) + " " + PinBranch + " 来自 " +
		redactRemote(src.Value) + credentialDetail(credDetail)
	if src.Kind == remoteHTTP {
		detail += "（" + PlaintextHTTPNote + "）"
	}
	return Bundle{
		Path: path, Size: info.Size(), OID: pinned, Detail: detail,
	}, nil
}

// fetchCommit brings the pinned commit into the mirror.
//
// It first asks for the object itself, which a server that allows it answers in
// one round trip; when that is refused it fetches every published branch and tag
// and looks for the object locally. Either way the object must be there and must
// be a commit before anything else happens.
func (f *GitFetcher) fetchCommit(ctx context.Context, dir string, src gitSource, oid string, env []string) error {
	res, err := f.runner().Run(ctx, dir, withHTTPGuard(src,
		[]string{"fetch", "--no-tags", "--quiet", "--", src.Value, oid}), env)
	if err != nil {
		return fmt.Errorf("%w: 无法从远端取提交: %v", GitError, err)
	}
	if res.ExitCode != 0 {
		res, err = f.runner().Run(ctx, dir, withHTTPGuard(src, []string{
			"fetch", "--no-tags", "--quiet", "--", src.Value,
			"+refs/heads/*:refs/luwu/heads/*",
			"+refs/tags/*:refs/luwu/tags/*",
		}), env)
		if err != nil {
			return fmt.Errorf("%w: 无法从远端取提交: %v", GitError, err)
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("%w: 无法从远端取提交: %s", GitError, src.problem(res))
		}
	}
	kind, err := f.runner().Run(ctx, dir, []string{"cat-file", "-t", oid}, env)
	if err != nil {
		return fmt.Errorf("%w: 无法核对提交: %v", GitError, err)
	}
	if kind.ExitCode != 0 || strings.TrimSpace(kind.Stdout) != "commit" {
		return fmt.Errorf("%w: 远端没有提交 %s", GitError, shortOID(oid))
	}
	return nil
}

// prepareCache makes sure the bare mirror of one source exists.
func (f *GitFetcher) prepareCache(ctx context.Context, src gitSource, env []string) (string, error) {
	if strings.TrimSpace(f.CacheDir) == "" {
		return "", fmt.Errorf("%w: 没有配置 Git 缓存目录", GitError)
	}
	dir := f.cachePath(src)
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return dir, nil
	}
	if err := os.MkdirAll(f.CacheDir, 0o700); err != nil {
		return "", fmt.Errorf("%w: 无法创建 Git 缓存目录", GitError)
	}
	lock := f.lockFor(dir)
	lock.Lock()
	defer lock.Unlock()
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return dir, nil
	}
	if res, err := f.runner().Run(ctx, f.CacheDir,
		[]string{"init", "--bare", "--quiet", dir}, env); err != nil {
		return "", fmt.Errorf("%w: 无法建立镜像: %v", GitError, err)
	} else if res.ExitCode != 0 {
		return "", fmt.Errorf("%w: 无法建立镜像: %s", GitError, src.problem(res))
	}
	return dir, nil
}

// bundleHeadsPinned reads `git bundle list-heads` output and says whether the
// bundle declares exactly one head: the pinned commit on the pinned branch.
//
// Both halves are checked. A bundle whose head is another commit is not the
// distribution that was asked for, and a bundle whose commit sits on some other
// branch would reach the node as a second branch — or as a name it refuses —
// so neither drift is allowed to leave this service.
func bundleHeadsPinned(out, oid string) bool {
	var heads []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return false
		}
		heads = append(heads, strings.ToLower(fields[0])+" "+fields[1])
	}
	if len(heads) != 1 {
		return false
	}
	return heads[0] == oid+" "+PinRef
}

func gitProblem(res gitops.Result) string {
	text := strings.TrimSpace(res.Stderr)
	if text == "" {
		text = strings.TrimSpace(res.Stdout)
	}
	if i := strings.IndexAny(text, "\r\n"); i >= 0 {
		text = text[:i]
	}
	if len(text) > 200 {
		text = text[:200]
	}
	if text == "" {
		return fmt.Sprintf("git 退出码 %d", res.ExitCode)
	}
	return text
}

// redactRemote hides nothing of a validated source — it has no credential in it
// by construction — but it does shorten it so a step detail stays readable.
func redactRemote(remote string) string {
	if len(remote) <= 80 {
		return remote
	}
	return remote[:77] + "..."
}

func credentialDetail(detail string) string {
	if detail == "" {
		return ""
	}
	return "（凭据来源：" + detail + "）"
}

func shortOID(oid string) string {
	if len(oid) > 12 {
		return oid[:12]
	}
	return oid
}

// sha256Hex names one bare mirror after its source: a source may be a long path
// with characters no file system wants, and a digest names it without keeping
// any part of it.
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func randomName() (string, error) {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
