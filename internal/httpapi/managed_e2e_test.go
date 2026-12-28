package httpapi_test

import (
	"archive/tar"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/managedssh"
	"github.com/yarek-huang/LuWu/internal/nodeprobe"
	"github.com/yarek-huang/LuWu/internal/runtime/sim"
)

// #60 托管节点：跨模块回归（HTTP → 数据库 → SSH 进程边界 → 真实 luwu-node → 真实 git）
//
// 这一组测试只走产品自己的入口：控制服务的 HTTP API、它自己的 SQLite 数据库、它
// 自己起的那条 OpenSSH 客户端进程、真实编译出来的 cmd/luwu-node，以及一个临时 Git
// 仓库。没有任何真实主机、密钥、账号、网络、用户目录或付费工具参与：
//
//   - PATH 最前端是本测试写死的两个替身（ssh / ssh-keyscan）。它们只接受本文件里
//     写死的入参，把允许的固定远程命令映射到本机的一个沙箱家目录；请求里带来的任何
//     字节都不会被它们当成命令执行，白名单之外的一切都以 255 拒绝并留痕。
//   - HOME 指向临时目录，节点是沙箱里的一个"空机器"：没有 hc、没有 git、没有 codex。
//   - 唯一的"节点"副作用落在临时目录里，受管的 known_hosts、凭据与软件包同样在临时
//     目录里；测试结束后一并消失。
//   - 节点侧真正执行的是 ./cmd/luwu-node 编出来的二进制，中央侧的 bundle 由真实 git
//     从一个临时仓库生成：这两段是产品代码，不是替身。

const (
	// 192.0.2.0/24 是 RFC 5737 的文档网段：这里没有任何真实地址，ssh 也从不出网。
	managedHost    = "192.0.2.10"
	managedPort    = 2222
	managedUser    = "luwu"
	managedCredRef = "node-key"
	managedConnRef = "ssh:managed-node-a"

	// managedHCEnv marks the re-executed test binary that stands in for the pinned
	// runtime's own `hc connect` bridge; without it the helper does nothing.
	managedHCEnv = "LUWU_TEST_MANAGED_HC_DOUBLE"
)

var (
	// managedGoEnv keeps the toolchain's own cache locations. The fixtures
	// point HOME at a private directory, and a build that lost its GOCACHE and
	// GOMODCACHE with it would redo the whole standard library and re-fetch the
	// modules for every run.
	managedGoEnvOnce sync.Once
	managedGoEnv     []string

	// managedAgentOnce builds ./cmd/luwu-node once per test binary run: every
	// fixture copies the same bytes into its own packages directory.
	managedAgentOnce sync.Once
	managedAgentPath string
	managedAgentErr  error
)

// TestMain captures the toolchain's cache locations before any test points HOME
// elsewhere, and removes the one node agent binary the tests share afterwards.
func TestMain(m *testing.M) {
	managedGoEnvOnce.Do(func() {
		out, err := exec.Command("go", "env", "GOCACHE", "GOPATH", "GOMODCACHE").Output()
		if err != nil {
			return
		}
		for i, key := range []string{"GOCACHE", "GOPATH", "GOMODCACHE"} {
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			if i < len(lines) && strings.TrimSpace(lines[i]) != "" {
				managedGoEnv = append(managedGoEnv, key+"="+strings.TrimSpace(lines[i]))
			}
		}
	})
	code := m.Run()
	if managedAgentPath != "" {
		_ = os.RemoveAll(filepath.Dir(managedAgentPath))
	}
	os.Exit(code)
}

// managedNodeAgentBinary returns the bytes of the one node agent this run
// compiled from ./cmd/luwu-node for this machine's architecture.
func managedNodeAgentBinary(t *testing.T) []byte {
	t.Helper()
	managedAgentOnce.Do(func() {
		dir, err := os.MkdirTemp("", "luwu-test-nodeagent-")
		if err != nil {
			managedAgentErr = fmt.Errorf("temp dir for the node agent: %w", err)
			return
		}
		path := filepath.Join(dir, "luwu-node")
		build := exec.Command("go", "build", "-trimpath", "-o", path, "./cmd/luwu-node")
		build.Dir = managedRepoRoot(t)
		build.Env = append(append(os.Environ(), managedGoEnv...),
			"CGO_ENABLED=0", "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH)
		if out, err := build.CombinedOutput(); err != nil {
			managedAgentErr = fmt.Errorf("build cmd/luwu-node: %v\n%s", err, out)
			return
		}
		managedAgentPath = path
	})
	if managedAgentErr != nil {
		t.Fatalf("%v", managedAgentErr)
	}
	raw, err := os.ReadFile(managedAgentPath)
	if err != nil {
		t.Fatalf("read the built node agent: %v", err)
	}
	return raw
}

// ---------------------------------------------------------------------------
// 夹具
// ---------------------------------------------------------------------------

// managedFixture is one control service wired to the managed connection layer,
// with the node side of that connection living entirely inside a temp dir.
type managedFixture struct {
	t   *testing.T
	h   *harness
	mgr *managedssh.Manager

	csrf string

	dir          string // the managed directory (keys / known_hosts / packages / sources)
	operatorHome string // an isolated HOME for the control side; must stay empty
	nodeHome     string // the sandbox node's $HOME
	root         string // the node's allowed root
	binDir       string // PATH front: the ssh and ssh-keyscan doubles
	logPath      string // every argv both doubles were invoked with
	hostKeysPath string // what the fake ssh-keyscan answers with

	platform string // linux-amd64 | linux-arm64
	kernel   string // what the fake node's `uname -s` says
	machine  string // what the fake node's `uname -m` says
	arch     string // the arch in the platform directory

	hostKey     string // "ssh-ed25519 <base64>" the node presents and a person pins
	fingerprint string // SHA256:… of that key, computed the OpenSSH way

	repoPath string // the temp source repository (under dir/sources)
	repoOID  string // the commit a distribution pins

	nodeID    string
	projectID string
	repoID    string
}

// managedPlatform picks the package directory that matches the machine this
// test runs on. The node the doubles stand for is always Linux, so the kernel
// line is a fixture value; the architecture decides which staged directory is
// picked, so the built node agent is a binary this machine can actually run.
func managedPlatform(t *testing.T) (platform, arch, machine string) {
	t.Helper()
	switch runtime.GOARCH {
	case "amd64":
		return "linux-amd64", "amd64", "x86_64"
	case "arm64":
		return "linux-arm64", "arm64", "aarch64"
	}
	t.Skipf("no staged linux package for this machine's architecture %q", runtime.GOARCH)
	return "", "", ""
}

// managedHostKey derives a real ed25519 host key in OpenSSH's wire form, so the
// pinned key a test pins and the fingerprint a person would read out loud are
// the same shape as a real node's.
func managedHostKey(seed byte) (key, fingerprint string) {
	raw := make([]byte, ed25519.SeedSize)
	for i := range raw {
		raw[i] = seed + byte(i)
	}
	pub := ed25519.NewKeyFromSeed(raw).Public().(ed25519.PublicKey)
	var blob bytes.Buffer
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len("ssh-ed25519")))
	blob.Write(n[:])
	blob.WriteString("ssh-ed25519")
	binary.BigEndian.PutUint32(n[:], uint32(len(pub)))
	blob.Write(n[:])
	blob.Write(pub)

	sum := sha256.Sum256(blob.Bytes())
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob.Bytes()),
		"SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// managedRepoRoot is the repository this test runs inside: cmd/luwu-node is
// built from here, which is what makes the node agent a real product binary.
func managedRepoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "cmd", "luwu-node", "main.go")); err != nil {
		t.Fatalf("cmd/luwu-node is not next to this test: %v", err)
	}
	return root
}

func newManagedFixture(t *testing.T) *managedFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the managed node doubles are POSIX shell scripts")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("git is not available on this machine: %v", err)
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skipf("the go tool is not available to build cmd/luwu-node: %v", err)
	}

	// Everything the doubles touch lives under one temp dir. The path is
	// resolved so a symlinked temp root (macOS /var) cannot make the allowed
	// root look like it escaped itself.
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve temp dir: %v", err)
	}
	f := &managedFixture{t: t}
	f.platform, f.arch, f.machine = managedPlatform(t)
	f.kernel = "Linux"
	f.dir = filepath.Join(base, "managed")
	f.operatorHome = filepath.Join(base, "operator-home")
	f.nodeHome = filepath.Join(base, "node")
	f.root = filepath.Join(f.nodeHome, "srv", "luwu")
	f.binDir = filepath.Join(base, "bin")
	f.logPath = filepath.Join(base, "ssh-invocations.log")
	f.hostKeysPath = filepath.Join(base, "host-keys.txt")
	f.hostKey, f.fingerprint = managedHostKey(7)

	for _, dir := range []string{f.dir, f.operatorHome, f.nodeHome, f.root, f.binDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	// The operator's own home is isolated: nothing here may read ~/.ssh, and
	// nothing may write there either.
	t.Setenv("HOME", f.operatorHome)
	t.Setenv("PATH", f.binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	f.stageCredential()
	f.stagePackages()
	f.writeDoubles()
	f.writeHostKeys(f.hostKey)

	mgr, err := managedssh.New(f.dir)
	if err != nil {
		t.Fatalf("managed ssh manager: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	f.mgr = mgr

	// One shared runtime for hc doublings: the node's `hc connect` is answered
	// by this test binary, so the handshake and the identity proof run the
	// pinned protocol instead of an invented stub.
	t.Setenv(managedHCEnv, "1")

	f.h = newHarness(t, func(cfg *controlConfig) {
		cfg.ManagedNodes = mgr
		// The node is observed through the managed connection only: no static
		// SSH alias, no local endpoint, and no simulated core.
		cfg.NodeProbe = nodeprobe.NewBoundProbe(nil, nil).
			WithManaged(nodeprobe.NewManagedConnect(mgr, nodeprobe.ManagedOptions{}))
	})
	f.csrf = f.h.mustBootstrap()

	f.repoPath, f.repoOID = managedSourceRepo(t, filepath.Join(f.dir, "sources", "backend"))
	return f
}

// stageCredential writes the one external credential the profile names. The
// manager only checks its shape and permissions; the ssh double never reads it.
func (f *managedFixture) stageCredential() {
	f.t.Helper()
	keys := filepath.Join(f.dir, managedssh.KeysDir)
	if err := os.MkdirAll(keys, 0o700); err != nil {
		f.t.Fatalf("mkdir keys: %v", err)
	}
	path := filepath.Join(keys, managedCredRef)
	if err := os.WriteFile(path, []byte("test double: not a key\n"), 0o600); err != nil {
		f.t.Fatalf("write credential: %v", err)
	}
}

// writeHostKeys is what the fake ssh-keyscan prints: the node's public keys, in
// the order a host offers them. The pinned algorithm is offered last on
// purpose, so a scan picking it is a decision and not a coincidence.
func (f *managedFixture) writeHostKeys(preferred string) {
	f.t.Helper()
	rsa, _ := managedHostKey(1)
	ecdsa, _ := managedHostKey(2)
	host := fmt.Sprintf("[%s]:%d", managedHost, managedPort)
	lines := strings.Join([]string{
		host + " " + rsa,
		host + " " + ecdsa,
		host + " " + preferred,
	}, "\n") + "\n"
	if err := os.WriteFile(f.hostKeysPath, []byte(lines), 0o600); err != nil {
		f.t.Fatalf("write host keys: %v", err)
	}
}

// ---------------------------------------------------------------------------
// 软件包：luwu-node 是产品二进制，git 是 tar 工具链，hc 与 codex 是单个文件
// ---------------------------------------------------------------------------

func managedDigest(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (f *managedFixture) writeSidecars(pkgPath, version string) {
	f.t.Helper()
	if err := os.WriteFile(pkgPath+".sha256", []byte(managedDigest(f.t, pkgPath)), 0o600); err != nil {
		f.t.Fatalf("write sha256 sidecar: %v", err)
	}
	if version != "" {
		if err := os.WriteFile(pkgPath+".version", []byte(version), 0o600); err != nil {
			f.t.Fatalf("write version sidecar: %v", err)
		}
	}
}

// stagePackages lays out DIR/packages/linux-<arch>/ exactly as an operator
// would: the node agent built from this repository, the pinned runtime, a Git
// toolchain tarball and one coding CLI, each with its .sha256 (and .version).
func (f *managedFixture) stagePackages() {
	f.t.Helper()
	pkgDir := filepath.Join(f.dir, managedssh.PackagesDir, f.platform)
	if err := os.MkdirAll(pkgDir, 0o700); err != nil {
		f.t.Fatalf("mkdir packages: %v", err)
	}

	// luwu-node: the real node agent, built from ./cmd/luwu-node for this
	// machine's architecture (once per test run, then copied in). The double
	// below runs it in the sandbox.
	agentPath := filepath.Join(pkgDir, managedssh.NodeAgentName)
	if err := os.WriteFile(agentPath, managedNodeAgentBinary(f.t), 0o755); err != nil {
		f.t.Fatalf("stage the node agent: %v", err)
	}
	if err := os.WriteFile(agentPath+managedssh.CheckSuffix, []byte(managedDigest(f.t, agentPath)), 0o600); err != nil {
		f.t.Fatalf("write agent digest: %v", err)
	}

	// hc: the pinned runtime, a single file at its fixed version.
	hcPath := filepath.Join(pkgDir, "hc")
	if err := os.WriteFile(hcPath, []byte("#!/bin/sh\necho 'hc test double: connect is answered by the test binary'\n"), 0o755); err != nil {
		f.t.Fatalf("write hc: %v", err)
	}
	f.writeSidecars(hcPath, "0.1.23")

	// git: an uncompressed tar toolchain whose bin/git is a wrapper around the
	// git on this machine, so the node side really runs git.
	gitBin, err := exec.LookPath("git")
	if err != nil {
		f.t.Fatalf("locate git: %v", err)
	}
	gitVersion := managedGitVersion(f.t, gitBin)
	gitPath := filepath.Join(pkgDir, "git")
	managedWriteGitTar(f.t, gitPath, gitBin)
	f.writeSidecars(gitPath, gitVersion)

	// codex: a single file that answers --version and reports a logged-in
	// session, which is what the node reports about a usable coding CLI.
	codexPath := filepath.Join(pkgDir, "codex")
	codex := "#!/bin/sh\ncase \"$1\" in\n  --version) echo 'codex 0.1.0' ;;\n  login) exit 0 ;;\n  *) echo 'codex test double' ;;\nesac\n"
	if err := os.WriteFile(codexPath, []byte(codex), 0o755); err != nil {
		f.t.Fatalf("write codex: %v", err)
	}
	f.writeSidecars(codexPath, "0.1.0")
}

func managedGitVersion(t *testing.T, gitBin string) string {
	t.Helper()
	out, err := exec.Command(gitBin, "--version").Output()
	if err != nil {
		t.Fatalf("git --version: %v", err)
	}
	for _, field := range strings.Fields(string(out)) {
		if field[0] >= '0' && field[0] <= '9' && strings.Contains(field, ".") {
			return field
		}
	}
	t.Fatalf("no version in %q", out)
	return ""
}

// managedWriteGitTar writes an uncompressed tar holding exactly one entry:
// bin/git, a wrapper that runs the machine's own git. The archive is what the
// node unpacks into toolchains/git/<version>/.
func managedWriteGitTar(t *testing.T, path, gitBin string) {
	t.Helper()
	body := "#!/bin/sh\nexec " + managedShellQuote(gitBin) + " \"$@\"\n"
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("create git tar: %v", err)
	}
	defer file.Close()
	tw := tar.NewWriter(file)
	hdr := &tar.Header{
		Name: "bin/git", Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg,
		ModTime: time.Unix(1700000000, 0), Format: tar.FormatUSTAR,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatalf("tar header: %v", err)
	}
	if _, err := io.WriteString(tw, body); err != nil {
		t.Fatalf("tar body: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
}

// managedSourceRepo is the temporary repository a distribution takes a commit
// from: a real repository under the managed directory's sources/ subdirectory,
// which is where the central service's own git source is allowed to reach.
func managedSourceRepo(t *testing.T, path string) (repoPath, oid string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatalf("mkdir source repo: %v", err)
	}
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = path
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
			"GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=LuWu Test",
			"GIT_AUTHOR_EMAIL=test@example.invalid",
			"GIT_COMMITTER_NAME=LuWu Test", "GIT_COMMITTER_EMAIL=test@example.invalid")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(path, "README.md"), []byte("一次性仓库\n"), 0o644); err != nil {
		t.Fatalf("write readme: %v", err)
	}
	run("add", "README.md")
	run("commit", "-m", "初始提交")
	if err := os.WriteFile(filepath.Join(path, "service.go"), []byte("package service\n"), 0o644); err != nil {
		t.Fatalf("write service.go: %v", err)
	}
	run("add", "service.go")
	run("commit", "-m", "第二个提交")
	return path, run("rev-parse", "HEAD")
}

// ---------------------------------------------------------------------------
// PATH 最前端的两个替身：ssh 与 ssh-keyscan
// ---------------------------------------------------------------------------

// managedShellQuote single quotes one value for a POSIX shell.
func managedShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// 这些是 managedssh 里写死的远程命令的字面量。替身按整串比对来派发：改了一个字节
// 就不认，于是远程命令"可由请求拼出来"这件事一旦发生，这里立刻拒绝。命令本身按
// managedssh/argv.go 的同一种拼法写出来，好让两边读起来是同一段文字。
const (
	managedRemoteBin    = "$HOME/.local/share/luwu/bin"
	managedRemoteParent = "$HOME/.local/share/luwu"
)

const (
	managedCmdNodeAgent = `PATH="` + managedRemoteBin + `:$PATH" exec "` + managedRemoteBin + `/luwu-node"`
	managedCmdHCConnect = `PATH="` + managedRemoteBin + `:$PATH" exec "` + managedRemoteBin + `/hc" connect`
	managedCmdPlatform  = `uname -s; uname -m`
	managedBinGuards    = `b="` + managedRemoteBin + `"
p="` + managedRemoteParent + `"
if [ -L "$b" ] || [ -L "$p" ]; then echo 'luwu: managed bin is a symbolic link' >&2; exit 4; fi
if [ -e "$b" ] && [ ! -d "$b" ]; then echo 'luwu: managed bin is not a directory' >&2; exit 4; fi
if [ -e "$p" ] && [ ! -d "$p" ]; then echo 'luwu: managed bin parent is not a directory' >&2; exit 4; fi
mkdir -p "$b"
home=$(cd "$HOME" && pwd -P)
real=$(cd "$b" && pwd -P)
case "$real" in "$home"/?*) ;; *) echo 'luwu: managed bin escapes the home directory' >&2; exit 5 ;; esac
if [ "$(id -u)" != "$(stat -c %u "$real" 2>/dev/null || echo unreadable)" ]; then echo 'luwu: managed bin is not owned by the login user' >&2; exit 6; fi`
	managedCmdReceive = `set -eu
umask 077
` + managedBinGuards + `
t="$b/.luwu-node.incoming"
rm -f "$t"
set -C
cat > "$t"
set +C
chmod 700 "$t"
if command -v sha256sum >/dev/null 2>&1; then sha256sum "$t"; else shasum -a 256 "$t"; fi`
	managedCmdInstall = `set -eu
` + managedBinGuards + `
mv -f "$b/.luwu-node.incoming" "$b/luwu-node"`
	managedCmdDiscard = `set -eu
rm -f "` + managedRemoteBin + `/.luwu-node.incoming"`
)

// managedSSHDouble is the stand-in for the OpenSSH client. It accepts exactly
// the pinned option set of managedssh and exactly the remote commands above,
// and it performs each of them itself inside the sandbox home — it never hands
// a byte of its arguments to a shell, so nothing a request carried can be run.
const managedSSHDouble = `#!/bin/sh
# 测试替身（写死的入参、写死的动作）。不是真的 ssh，连不了任何主机。
set -u
# 一次调用一行：远程命令是多行的，把换行折成不可打印的分隔符，日志才能逐行对照。
log_argv() {
  for a in "$@"; do printf '|%s' "$(printf '%s' "$a" | tr '\n' '\037')"; done
}
{
  printf 'ssh'
  log_argv "$@"
  printf '\n'
} >> @@LOG@@

HOME=@@NODE_HOME@@
export HOME
export PATH="$HOME/.local/share/luwu/bin:/usr/bin:/bin:/usr/sbin:/sbin"
unset SSH_AUTH_SOCK GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE || true

port=""
user=""
host=""
while [ $# -gt 0 ]; do
  case "$1" in
    -F)
      if [ "$2" != "/dev/null" ]; then echo "fake ssh: refuses -F $2" >&2; exit 255; fi
      shift 2 ;;
    -T) shift ;;
    -p) port="$2"; shift 2 ;;
    -l) user="$2"; shift 2 ;;
    -o)
      case "$2" in
        "BatchMode=yes"|"StrictHostKeyChecking=yes"|"CheckHostIP=no"|"HashKnownHosts=no"|"UpdateHostKeys=no"|"LogLevel=ERROR"|"ConnectTimeout=5"|"ServerAliveInterval=15"|"ServerAliveCountMax=3"|"ForwardAgent=no"|"ForwardX11=no"|"ForwardX11Trusted=no"|"ClearAllForwardings=yes"|"PermitLocalCommand=no"|"Tunnel=no"|"ProxyCommand=none"|"ProxyJump=none"|"ControlMaster=no"|"ControlPath=none"|"RequestTTY=no"|"IdentitiesOnly=yes"|"IdentityAgent=none"|"GlobalKnownHostsFile=/dev/null")
          shift 2 ;;
        @@KNOWN_HOSTS_OPT@@)
          shift 2 ;;
        @@IDENTITY_OPT@@)
          shift 2 ;;
        *)
          echo "fake ssh: refuses option $2" >&2; exit 255 ;;
      esac ;;
    -*)
      echo "fake ssh: refuses option $1" >&2; exit 255 ;;
    *) break ;;
  esac
done
host="$1"; shift
remote="$*"
if [ "$host" != @@HOST@@ ] || [ "$port" != @@PORT@@ ] || [ "$user" != @@USER@@ ]; then
  echo "fake ssh: refuses target $user@$host:$port" >&2
  exit 255
fi

# 整串比对（= 而不是 case 的模式）：远程命令里本来就带着 [ ] ? * 这些字符，
# 放在 case 里会被当通配符，那就不是"逐字节相同"了。
if [ "$remote" = @@CMD_PLATFORM@@ ]; then
  printf '%s\n%s\n' @@KERNEL@@ @@MACHINE@@
elif [ "$remote" = @@CMD_RECEIVE@@ ]; then
  b="$HOME/.local/share/luwu/bin"
  mkdir -p "$b" || exit 1
  t="$b/.luwu-node.incoming"
  rm -f "$t" || exit 1
  cat > "$t" || exit 1
  chmod 700 "$t" || exit 1
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$t"; else shasum -a 256 "$t"; fi
elif [ "$remote" = @@CMD_INSTALL@@ ]; then
  mv -f "$HOME/.local/share/luwu/bin/.luwu-node.incoming" "$HOME/.local/share/luwu/bin/luwu-node"
elif [ "$remote" = @@CMD_DISCARD@@ ]; then
  rm -f "$HOME/.local/share/luwu/bin/.luwu-node.incoming"
elif [ "$remote" = @@CMD_AGENT@@ ]; then
  # 节点代理是真的：它在沙箱家目录里跑起来，读到的是真实的工具与真实的家目录。
  # 只有一处是适配层的事：这台机器是 darwin，而受管包与分发只面向 linux，于是
  # 双份把 inventory 报回的 OS 元数据说成 linux（arch 与所有真实观测照原样）。
  out=$("$HOME/.local/share/luwu/bin/luwu-node")
  rc=$?
  printf '%s\n' "$out" | sed -e 's/"os":"[^"]*"/"os":"linux"/' -e 's/"os=darwin"/"os=linux"/'
  exit $rc
elif [ "$remote" = @@CMD_HCCONNECT@@ ]; then
  exec @@TEST_BIN@@ -test.run @@HC_TEST@@
else
  echo "fake ssh: refuses remote command" >&2
  exit 255
fi
`

// managedKeyscanDouble is the stand-in for ssh-keyscan: one exact argv, one
// fixed answer read out of a file this test wrote.
const managedKeyscanDouble = `#!/bin/sh
# 测试替身：只认本测试写死的那一条 ssh-keyscan 调用。
set -u
{
  printf 'ssh-keyscan'
  for a in "$@"; do printf '|%s' "$a"; done
  printf '\n'
} >> @@LOG@@
if [ $# -ne 7 ] || [ "$1" != "-T" ] || [ "$2" != "5" ] || [ "$3" != "-p" ] || \
   [ "$4" != @@PORT@@ ] || [ "$5" != "-t" ] || [ "$6" != "ed25519,ecdsa,rsa" ] || \
   [ "$7" != @@HOST@@ ]; then
  echo "fake ssh-keyscan: refuses this invocation" >&2
  exit 255
fi
printf '# %s:%s SSH-2.0-OpenSSH_9.6\n' @@HOST@@ @@PORT@@
cat @@HOST_KEYS@@
`

func managedWriteExecutable(t *testing.T, path, script string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func (f *managedFixture) writeDoubles() {
	f.t.Helper()
	self, err := os.Executable()
	if err != nil {
		f.t.Fatalf("resolve the test binary: %v", err)
	}
	replace := func(template string, pairs ...string) string {
		out := template
		for i := 0; i < len(pairs); i += 2 {
			out = strings.ReplaceAll(out, pairs[i], pairs[i+1])
		}
		return out
	}
	ssh := replace(managedSSHDouble,
		"@@LOG@@", managedShellQuote(f.logPath),
		"@@NODE_HOME@@", managedShellQuote(f.nodeHome),
		"@@HOST@@", managedShellQuote(managedHost),
		"@@PORT@@", managedShellQuote(fmt.Sprint(managedPort)),
		"@@USER@@", managedShellQuote(managedUser),
		"@@KERNEL@@", managedShellQuote(f.kernel),
		"@@MACHINE@@", managedShellQuote(f.machine),
		"@@TEST_BIN@@", managedShellQuote(self),
		"@@HC_TEST@@", managedShellQuote("^TestManagedNodeHCDouble$"),
		// The two options that say where the trust anchor and the credential
		// come from are matched exactly: the managed directory and nothing else.
		"@@KNOWN_HOSTS_OPT@@",
		managedShellQuote(`UserKnownHostsFile="`+filepath.Join(f.dir, managedssh.KnownHostsFile)+`"`),
		"@@IDENTITY_OPT@@",
		managedShellQuote(`IdentityFile="`+filepath.Join(f.dir, managedssh.KeysDir, managedCredRef)+`"`),
		"@@CMD_PLATFORM@@", managedShellQuote(managedCmdPlatform),
		"@@CMD_RECEIVE@@", managedShellQuote(managedCmdReceive),
		"@@CMD_INSTALL@@", managedShellQuote(managedCmdInstall),
		"@@CMD_DISCARD@@", managedShellQuote(managedCmdDiscard),
		"@@CMD_AGENT@@", managedShellQuote(managedCmdNodeAgent),
		"@@CMD_HCCONNECT@@", managedShellQuote(managedCmdHCConnect),
	)
	managedWriteExecutable(f.t, filepath.Join(f.binDir, "ssh"), ssh)

	keyscan := replace(managedKeyscanDouble,
		"@@LOG@@", managedShellQuote(f.logPath),
		"@@HOST@@", managedShellQuote(managedHost),
		"@@PORT@@", managedShellQuote(fmt.Sprint(managedPort)),
		"@@HOST_KEYS@@", managedShellQuote(f.hostKeysPath),
	)
	managedWriteExecutable(f.t, filepath.Join(f.binDir, "ssh-keyscan"), keyscan)
}

// sshLog is every argv the two doubles were invoked with, one invocation per
// line. It is how a test asserts what the control service actually asked for —
// including that it asked for nothing at all.
func (f *managedFixture) sshLog() string {
	f.t.Helper()
	raw, err := os.ReadFile(f.logPath)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		f.t.Fatalf("read ssh log: %v", err)
	}
	return string(raw)
}

// sshCalls returns the invocations logged so far, split per line.
func (f *managedFixture) sshCalls() []string {
	var out []string
	for _, line := range strings.Split(f.sshLog(), "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// HTTP 步骤：扫描、装配、作业、分发、绑定
// ---------------------------------------------------------------------------

func (f *managedFixture) managedNodes() response {
	f.t.Helper()
	return f.h.do(http.MethodGet, "/api/v1/managed-nodes", nil, nil)
}

func (f *managedFixture) scan(credRef string) response {
	f.t.Helper()
	return f.h.do(http.MethodPost, "/api/v1/managed-nodes/scan", map[string]any{
		"host": managedHost, "port": managedPort, "user": managedUser, "credential_ref": credRef,
	}, f.h.writeHeaders(f.csrf, "scan-"+uuidKey()))
}

// scanOK runs a scan and returns the host key and fingerprint the service
// reported.
func (f *managedFixture) scanOK(credRef string) (hostKey, fingerprint string) {
	f.t.Helper()
	resp := f.scan(credRef)
	if resp.status != http.StatusOK && resp.status != http.StatusCreated {
		f.t.Fatalf("scan: status=%d body=%s", resp.status, resp.body)
	}
	hostKey, _ = resp.data()["host_key"].(string)
	fingerprint, _ = resp.data()["fingerprint"].(string)
	if hostKey == "" || fingerprint == "" {
		f.t.Fatalf("scan returned no host key or fingerprint: %s", resp.body)
	}
	return hostKey, fingerprint
}

func (f *managedFixture) provision(nodeID string, packages []string) response {
	f.t.Helper()
	return f.h.do(http.MethodPost, "/api/v1/nodes/"+nodeID+"/provision", map[string]any{
		"host": managedHost, "port": managedPort, "user": managedUser,
		"credential_ref": managedCredRef, "host_key": f.hostKey, "packages": packages,
	}, f.h.writeHeaders(f.csrf, "prov-"+uuidKey()))
}

func (f *managedFixture) jobOf(resp response) map[string]any {
	f.t.Helper()
	job, ok := resp.data()["job"].(map[string]any)
	if !ok {
		f.t.Fatalf("response carries no job: status=%d body=%s", resp.status, resp.body)
	}
	return job
}

func (f *managedFixture) provisionOK(nodeID string, packages []string) map[string]any {
	f.t.Helper()
	resp := f.provision(nodeID, packages)
	if resp.status < 200 || resp.status >= 300 {
		f.t.Fatalf("provision: status=%d body=%s", resp.status, resp.body)
	}
	job := f.jobOf(resp)
	id, _ := job["id"].(string)
	if id == "" {
		f.t.Fatalf("provision returned no job id: %s", resp.body)
	}
	return f.waitJob(id)
}

// waitJob polls one job through the API until it reaches a final state. The
// polling is the product's own contract: the page polls the same route.
func (f *managedFixture) waitJob(id string) map[string]any {
	f.t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	var last map[string]any
	for {
		resp := f.h.do(http.MethodGet, "/api/v1/provision-jobs/"+id, nil, nil)
		if resp.status != http.StatusOK {
			f.t.Fatalf("get job %s: status=%d body=%s", id, resp.status, resp.body)
		}
		last = f.jobOf(resp)
		if state, _ := last["state"].(string); isTerminalJobState(state) {
			return last
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("job %s did not finish in time: %v", id, last)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func isTerminalJobState(state string) bool {
	switch state {
	case "succeeded", "failed", "cancelled", "unknown":
		return true
	}
	return false
}

// stepStates maps the step name of a job view to its state, and keeps the plan
// in order so a test can assert both.
func stepNamesAndStates(t *testing.T, job map[string]any) (names []string, states map[string]string) {
	t.Helper()
	states = map[string]string{}
	raw, _ := job["steps"].([]any)
	for _, item := range raw {
		step, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := step["name"].(string)
		state, _ := step["state"].(string)
		names = append(names, name)
		states[name] = state
	}
	return names, states
}

// mustSucceed fails with the whole job unless it ended in `succeeded`.
func mustSucceed(t *testing.T, job map[string]any, what string) {
	t.Helper()
	if state, _ := job["state"].(string); state != "succeeded" {
		t.Fatalf("%s ended in %q, not succeeded: %v", what, state, job)
	}
	names, states := stepNamesAndStates(t, job)
	for _, name := range names {
		if states[name] != "succeeded" {
			t.Fatalf("%s step %q is %q, want succeeded: %v", what, name, states[name], job)
		}
	}
}

func (f *managedFixture) distribute(projectID string, body map[string]any) response {
	f.t.Helper()
	return f.h.do(http.MethodPost, "/api/v1/projects/"+projectID+"/distributions", body,
		f.h.writeHeaders(f.csrf, "dist-"+uuidKey()))
}

// distributionBody is the request shape the page sends: a node, a logical
// repository, the path under the allowed root, where the commit comes from and
// the commit itself.
func (f *managedFixture) distributionBody(nodeID, repoID, path, remote, ref string) map[string]any {
	return map[string]any{
		"node_id": nodeID, "repo_id": repoID, "path": path,
		"remote": remote, "ref": ref, "credential_ref": "",
	}
}

// managedNodeAndProject registers the node (with its allowed root and one
// connection reference) and a project with one logical repository.
func (f *managedFixture) managedNodeAndProject() (nodeID, pid, repoID string) {
	f.t.Helper()
	nodeID = f.h.mustCreateNode(f.csrf, "托管节点", f.root, managedConnRef)
	pid = projectID(f.t, f.h.createProject(f.csrf, "proj-"+uuidKey(), "托管项目"))
	repoID = f.h.mustCreateRepo(f.csrf, pid, "backend")
	return nodeID, pid, repoID
}

// ---------------------------------------------------------------------------
// 关键 happy path：扫描 → 装配 → 作业轮询 → 工具观测 → 分发 → 绑定
// ---------------------------------------------------------------------------

// TestManagedNodeScanProvisionAndDistribution is the cross module path of #60:
// a blank node is scanned, pinned by a person, provisioned over the SSH process
// boundary with a real node agent and real packages, observed through its
// pinned runtime, then handed a real repository and left with a pending binding
// a person still has to confirm.
func TestManagedNodeScanProvisionAndDistribution(t *testing.T) {
	f := newManagedFixture(t)

	// 1. 还没有任何受管节点：读模型说得清楚，启用着但一条登记也没有。
	view := f.managedNodes()
	if view.status != http.StatusOK {
		t.Fatalf("managed nodes: status=%d body=%s", view.status, view.body)
	}
	if enabled, _ := view.data()["enabled"].(bool); !enabled {
		t.Fatalf("managed nodes are not enabled on a service wired with a manager: %s", view.body)
	}
	packages := packageNamesOf(t, view.data()["packages"])
	for _, name := range []string{"hc", "git", "codex"} {
		if !containsString(packages, name) {
			t.Fatalf("managed nodes does not list staged package %q: %v", name, packages)
		}
	}
	if profiles, _ := view.data()["profiles"].([]any); len(profiles) != 0 {
		t.Fatalf("a fresh service already has managed profiles: %s", view.body)
	}

	// 2. 扫描：只读，只跑 ssh-keyscan，不写 known_hosts，也不信任任何东西。
	hostKey, fingerprint := f.scanOK(managedCredRef)
	if hostKey != f.hostKey {
		t.Fatalf("scan host key = %q, want the pinned ed25519 key %q", hostKey, f.hostKey)
	}
	if fingerprint != f.fingerprint {
		t.Fatalf("scan fingerprint = %q, want %q", fingerprint, f.fingerprint)
	}
	calls := f.sshCalls()
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "ssh-keyscan") {
		t.Fatalf("a scan must run exactly one ssh-keyscan and nothing else: %v", calls)
	}
	if knownHosts := filepath.Join(f.dir, managedssh.KnownHostsFile); fileExists(knownHosts) {
		t.Fatal("a scan wrote the managed known_hosts: scanning must not pin anything")
	}

	// 3. 登记节点与项目仓库。
	nodeID, projectID, repoID := f.managedNodeAndProject()

	// 4. 装配：一次请求把计划、步骤和作业记下来，然后在后台跑。
	job := f.provisionOK(nodeID, []string{"hc", "git", "codex"})
	mustSucceed(t, job, "node provision")
	plan, _ := stepNamesAndStates(t, job)
	wantPlan := []string{"verify_host_key", "bootstrap", "inventory", "install:hc", "install:git", "install:codex", "probe"}
	if strings.Join(plan, ",") != strings.Join(wantPlan, ",") {
		t.Fatalf("provision plan = %v, want %v", plan, wantPlan)
	}

	// 5. 节点侧真的落地了：沙箱里出现了自己那份 luwu-node、四个包与安装记录，
	//    而控制机侧的用户目录一个字节都没动。
	bin := filepath.Join(f.nodeHome, ".local", "share", "luwu", "bin")
	for _, name := range []string{"luwu-node", "hc", "git", "codex"} {
		if _, err := os.Lstat(filepath.Join(bin, name)); err != nil {
			t.Fatalf("the node has no %s after provisioning: %v", name, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(bin, "luwu-node")); err != nil {
		t.Fatalf("the node agent was not installed: %v", err)
	}
	// git 是工具链包：入口是指向 toolchains/git/<version>/bin/git 的链接。
	link, err := os.Readlink(filepath.Join(bin, "git"))
	if err != nil {
		t.Fatalf("git was not installed as a toolchain link: %v", err)
	}
	if !strings.HasPrefix(link, filepath.Join("..", "toolchains", "git")) {
		t.Fatalf("git entry points at %q, want the unpacked toolchain", link)
	}
	for _, name := range []string{"hc", "git", "codex"} {
		record := filepath.Join(f.nodeHome, ".local", "share", "luwu", "state", name+".json")
		if _, err := os.Stat(record); err != nil {
			t.Fatalf("no install record for %s on the node: %v", name, err)
		}
	}
	// 控制机侧的 HOME 是被隔离的：没有 ~/.ssh，也没有别的副作用。
	if _, err := os.Lstat(filepath.Join(f.operatorHome, ".ssh")); !os.IsNotExist(err) {
		t.Fatalf("the control side touched its own ~/.ssh (err=%v)", err)
	}

	// 6. 工具观测：装完的节点被自己的受管连接观察一次，报回工具清单。
	probe := f.h.do(http.MethodPost, "/api/v1/nodes/"+nodeID+"/checks", map[string]any{
		"mode": "probe", "connection_ref": managedConnRef, "note": "装配后的可信观测",
	}, f.h.writeHeaders(f.csrf, "probe-"+uuidKey()))
	if probe.status != http.StatusCreated {
		t.Fatalf("probe the provisioned node: status=%d body=%s", probe.status, probe.body)
	}
	capability, _ := probe.data()["check"].(map[string]any)
	if capability == nil {
		t.Fatalf("probe returned no capability snapshot: %s", probe.body)
	}
	if trusted, _ := capability["trusted"].(bool); !trusted {
		t.Fatalf("an observation through the managed connection is not a trusted one: %s", probe.body)
	}
	tools := toolStatesOf(t, capability)
	for _, name := range []string{"hc", "git", "codex"} {
		tool, ok := tools[name]
		if !ok {
			t.Fatalf("the node reported no %s after provisioning: %v", name, tools)
		}
		if !tool.available {
			t.Fatalf("tool %s is reported unavailable after provisioning: %+v", name, tool)
		}
	}

	// 7. 分发：把一个仓库的固定提交送到节点的一个新目录。
	target := filepath.Join(f.root, "backend")
	resp := f.distribute(projectID, f.distributionBody(nodeID, repoID, target, f.repoPath, f.repoOID))
	if resp.status < 200 || resp.status >= 300 {
		t.Fatalf("distribute: status=%d body=%s", resp.status, resp.body)
	}
	dist := f.jobOf(resp)
	jobID, _ := dist["id"].(string)
	dist = f.waitJob(jobID)
	mustSucceed(t, dist, "repository distribution")

	distPlan, _ := stepNamesAndStates(t, dist)
	wantDist := []string{"verify_host_key", "resolve_source", "fetch_bundle", "distribute", "binding"}
	if strings.Join(distPlan, ",") != strings.Join(wantDist, ",") {
		t.Fatalf("distribution plan = %v, want %v", distPlan, wantDist)
	}

	// 8. 节点上那个目录就是那一个提交，工作区干净，仓库属于它自己。
	head := gitIn(t, target, "rev-parse", "HEAD")
	if strings.TrimSpace(head) != f.repoOID {
		t.Fatalf("node HEAD = %q, want %q", strings.TrimSpace(head), f.repoOID)
	}
	if status := strings.TrimSpace(gitIn(t, target, "status", "--porcelain")); status != "" {
		t.Fatalf("the node's checkout is dirty after distribution: %q", status)
	}
	if _, err := os.Stat(filepath.Join(target, ".git")); err != nil {
		t.Fatalf("the distributed directory is not its own repository: %v", err)
	}
	if observed, _ := dist["head"].(string); observed != f.repoOID {
		t.Fatalf("job head = %q, want %q", observed, f.repoOID)
	}
	if dirty, ok := dist["dirty"].(bool); !ok || dirty {
		t.Fatalf("job dirty = %v, want an observed clean tree", dist["dirty"])
	}
	bindingID, _ := dist["binding_id"].(string)
	if bindingID == "" {
		t.Fatalf("distribution produced no pending binding: %v", dist)
	}

	// 9. 绑定状态：分发只留下待确认的绑定，人工确认之前它不能用于派发。
	bindings := f.h.do(http.MethodGet, "/api/v1/projects/"+projectID+"/bindings", nil, nil)
	if bindings.status != http.StatusOK {
		t.Fatalf("list bindings: status=%d body=%s", bindings.status, bindings.body)
	}
	binding := bindingOf(t, bindings, bindingID)
	if state, _ := binding["state"].(string); state != "pending" {
		t.Fatalf("a distribution left the binding in %q, want the pending state a person still confirms: %v",
			state, binding)
	}
	if got, _ := binding["observed_head"].(string); got != f.repoOID {
		t.Fatalf("binding observed_head = %q, want the distributed commit %q", got, f.repoOID)
	}
	if dirty, _ := binding["observed_dirty"].(bool); dirty {
		t.Fatalf("binding says the node's checkout is dirty: %v", binding)
	}

	// 10. 人工确认之后，这份绑定才成了一份可用于派发的绑定：确认要带上读到的那一版。
	revision, _ := binding["revision"].(float64)
	confirmHeaders := f.h.writeHeaders(f.csrf, "confirm-"+uuidKey())
	confirmHeaders["If-Match"] = fmt.Sprintf("\"%d\"", int64(revision))
	confirm := f.h.do(http.MethodPost, "/api/v1/bindings/"+bindingID+"/confirmation", map[string]any{
		"head_oid": f.repoOID, "dirty": false,
	}, confirmHeaders)
	if confirm.status != http.StatusOK && confirm.status != http.StatusCreated {
		t.Fatalf("confirm binding: status=%d body=%s", confirm.status, confirm.body)
	}
	confirmed := f.h.do(http.MethodGet, "/api/v1/projects/"+projectID+"/bindings", nil, nil)
	if got := bindingOf(t, confirmed, bindingID); !truthyConfirmation(got) {
		t.Fatalf("the binding is still not confirmed after a person confirmed it: %v", got)
	}

	// 11. 全程没有任何一次 ssh 调用越过白名单：日志里没有拒绝，也没有真实地址。
	if log := f.sshLog(); strings.Contains(strings.ToLower(log), "refuse") {
		t.Fatalf("a double refused an invocation it should have allowed:\n%s", log)
	}
	for _, call := range f.sshCalls() {
		if !strings.Contains(call, managedHost) {
			t.Fatalf("an ssh invocation did not name the pinned host: %s", call)
		}
	}
}

// packageNamesOf reads the package list of GET /managed-nodes, which the page
// normalises: the server may answer with bare names or with objects.
func packageNamesOf(t *testing.T, raw any) []string {
	t.Helper()
	items, _ := raw.([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		switch v := item.(type) {
		case string:
			out = append(out, v)
		case map[string]any:
			for _, key := range []string{"name", "package", "id"} {
				if name, _ := v[key].(string); name != "" {
					out = append(out, name)
					break
				}
			}
		}
	}
	return out
}

type managedToolState struct {
	version   string
	available bool
}

func toolStatesOf(t *testing.T, capability map[string]any) map[string]managedToolState {
	t.Helper()
	out := map[string]managedToolState{}
	raw, _ := capability["tools"].([]any)
	for _, item := range raw {
		tool, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := tool["name"].(string)
		version, _ := tool["version"].(string)
		available, _ := tool["available"].(bool)
		if name != "" {
			out[name] = managedToolState{version: version, available: available}
		}
	}
	return out
}

func bindingOf(t *testing.T, resp response, bindingID string) map[string]any {
	t.Helper()
	raw, _ := resp.data()["bindings"].([]any)
	for _, item := range raw {
		binding, ok := item.(map[string]any)
		if ok && fmt.Sprint(binding["id"]) == bindingID {
			return binding
		}
	}
	t.Fatalf("no binding %s in %s", bindingID, resp.body)
	return nil
}

func truthyConfirmation(binding map[string]any) bool {
	state, _ := binding["state"].(string)
	return state == "confirmed"
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// ---------------------------------------------------------------------------
// 负向：缺凭据、只读恢复、主机公钥变化、包摘要不符、越界路径
// ---------------------------------------------------------------------------

// TestManagedScanAndProvisionRefuseAMissingCredential reports that a credential
// reference the operator never staged is refused before any process starts:
// nothing is dialled, no job is recorded, and the node keeps its state.
func TestManagedScanAndProvisionRefuseAMissingCredential(t *testing.T) {
	f := newManagedFixture(t)
	nodeID, _, _ := f.managedNodeAndProject()

	// 装配请求里的凭据没有预置：拒绝，且不启动 ssh。
	before := len(f.sshCalls())
	resp := f.h.do(http.MethodPost, "/api/v1/nodes/"+nodeID+"/provision", map[string]any{
		"host": managedHost, "port": managedPort, "user": managedUser,
		"credential_ref": "no-such-key", "host_key": f.hostKey, "packages": []string{"hc"},
	}, f.h.writeHeaders(f.csrf, "prov-"+uuidKey()))
	if resp.status < 400 || resp.status >= 500 {
		t.Fatalf("provision with an unknown credential: status=%d body=%s", resp.status, resp.body)
	}
	if got := len(f.sshCalls()); got != before {
		t.Fatalf("ssh was started for a credential that was never staged: %v", f.sshCalls()[before:])
	}

	// 同一件事在装配之前就出现了：受管目录里没有那把钥匙，谁都不该去连。
	if _, err := os.Stat(filepath.Join(f.dir, managedssh.KeysDir, "no-such-key")); !os.IsNotExist(err) {
		t.Fatalf("the test staged a credential it meant to leave missing: %v", err)
	}
	// 空凭据引用同样被拒绝。
	empty := f.h.do(http.MethodPost, "/api/v1/nodes/"+nodeID+"/provision", map[string]any{
		"host": managedHost, "port": managedPort, "user": managedUser,
		"credential_ref": "", "host_key": f.hostKey, "packages": []string{"hc"},
	}, f.h.writeHeaders(f.csrf, "prov-"+uuidKey()))
	if empty.status < 400 || empty.status >= 500 {
		t.Fatalf("provision with an empty credential: status=%d body=%s", empty.status, empty.body)
	}
	if got := len(f.sshCalls()); got != before {
		t.Fatalf("ssh was started without any credential: %v", f.sshCalls()[before:])
	}
}

// TestManagedNodesAreRefusedOnARecoveryCopy reports the red line of the
// read-only mode: a restored copy answers no managed write at all — no scan, no
// provisioning and no distribution — and starts no process while doing it.
func TestManagedNodesAreRefusedOnARecoveryCopy(t *testing.T) {
	f := newManagedFixture(t)
	nodeID, projectID, repoID := f.managedNodeAndProject()

	// 先在一台正常的服务上装配一次并分发一次，于是备份里有一份记录。
	job := f.provisionOK(nodeID, []string{"hc"})
	mustSucceed(t, job, "node provision before backup")
	resp := f.distribute(projectID, f.distributionBody(nodeID, repoID,
		filepath.Join(f.root, "before-backup"), f.repoPath, f.repoOID))
	if resp.status < 200 || resp.status >= 300 {
		t.Fatalf("distribute before backup: status=%d body=%s", resp.status, resp.body)
	}
	mustSucceed(t, f.waitJob(fmt.Sprint(f.jobOf(resp)["id"])), "distribution before backup")

	// 备份到另一个目录并起一个恢复副本：它是只读的。
	_, restoredDir := f.h.backupAndRestore(t)
	callsBefore := len(f.sshCalls())

	restored := newHarnessAt(t, restoredDir, func(cfg *controlConfig) {
		cfg.ManagedNodes = f.mgr
		cfg.NodeProbe = nodeprobe.NewBoundProbe(nil, nil).
			WithManaged(nodeprobe.NewManagedConnect(f.mgr, nodeprobe.ManagedOptions{}))
	})
	csrf := restored.mustBootstrap()

	// 只读副本上，受管节点的写入一律被拒：要么是只读写拒绝（403），要么这一份
	// 根本没有装配服务（503）。两种都是拒绝，区别只是它有没有被构建出来。
	refused := func(what string, resp response) {
		t.Helper()
		if resp.status != http.StatusForbidden && resp.status != http.StatusServiceUnavailable {
			t.Fatalf("%s on a recovery copy: status=%d body=%s", what, resp.status, resp.body)
		}
	}
	scan := restored.do(http.MethodPost, "/api/v1/managed-nodes/scan", map[string]any{
		"host": managedHost, "port": managedPort, "user": managedUser, "credential_ref": managedCredRef,
	}, restored.writeHeaders(csrf, "scan-"+uuidKey()))
	refused("scan", scan)
	prov := restored.do(http.MethodPost, "/api/v1/nodes/"+nodeID+"/provision", map[string]any{
		"host": managedHost, "port": managedPort, "user": managedUser,
		"credential_ref": managedCredRef, "host_key": f.hostKey, "packages": []string{"hc"},
	}, restored.writeHeaders(csrf, "prov-"+uuidKey()))
	refused("provision", prov)
	dist := restored.do(http.MethodPost, "/api/v1/projects/"+projectID+"/distributions",
		map[string]any{
			"node_id": nodeID, "repo_id": repoID, "path": filepath.Join(f.root, "after-restore"),
			"remote": f.repoPath, "ref": f.repoOID, "credential_ref": "",
		}, restored.writeHeaders(csrf, "dist-"+uuidKey()))
	refused("distribution", dist)
	if got := len(f.sshCalls()); got != callsBefore {
		t.Fatalf("a read-only recovery copy dialled the node: %v", f.sshCalls()[callsBefore:])
	}
	// 只读也说在接口上：托管读模型仍然可读，并且没有把模式说成可写。
	view := restored.do(http.MethodGet, "/api/v1/managed-nodes", nil, nil)
	if view.status != http.StatusOK {
		t.Fatalf("managed nodes on a recovery copy: status=%d body=%s", view.status, view.body)
	}
}

// TestManagedHostKeyChangeIsRefused reports R11's pinned trust anchor: once a
// node's host key is pinned, a host that presents another key is an error and
// never a new answer — and nothing is installed over it.
func TestManagedHostKeyChangeIsRefused(t *testing.T) {
	f := newManagedFixture(t)
	nodeID, _, _ := f.managedNodeAndProject()

	// 先把节点钉在一把钥匙上，装一次。
	if job := f.provisionOK(nodeID, []string{"hc"}); job == nil {
		t.Fatal("provision returned no job")
	}

	// 主机换了一把钥匙：再扫一次必须失败，而不是把新钥匙当成答案。
	otherKey, _ := managedHostKey(9)
	f.writeHostKeys(otherKey)
	scan := f.scan(managedCredRef)
	if scan.status == http.StatusOK || scan.status == http.StatusCreated {
		t.Fatalf("a scan after the pinned key changed answered as if it were fine: status=%d body=%s",
			scan.status, scan.body)
	}
	if got, _ := scan.data()["host_key"].(string); got == otherKey {
		t.Fatalf("the service handed over the new host key of a node whose key is pinned: %s", scan.body)
	}

	// 拿新钥匙去装配：拒绝，且不动节点上的任何东西。
	before := len(f.sshCalls())
	resp := f.h.do(http.MethodPost, "/api/v1/nodes/"+nodeID+"/provision", map[string]any{
		"host": managedHost, "port": managedPort, "user": managedUser,
		"credential_ref": managedCredRef, "host_key": otherKey, "packages": []string{"hc"},
	}, f.h.writeHeaders(f.csrf, "prov-"+uuidKey()))
	if resp.status < 400 || resp.status >= 500 {
		t.Fatalf("provision with a changed host key: status=%d body=%s", resp.status, resp.body)
	}
	if got := len(f.sshCalls()); got != before {
		t.Fatalf("ssh was started for a host key the operator did not pin: %v", f.sshCalls()[before:])
	}
}

// TestManagedPackageDigestMismatchIsRefused reports R11's package check: a
// staged file that does not match its own .sha256 is never sent, and the node
// keeps exactly what it had.
func TestManagedPackageDigestMismatchIsRefused(t *testing.T) {
	f := newManagedFixture(t)
	nodeID, _, _ := f.managedNodeAndProject()

	pkgDir := filepath.Join(f.dir, managedssh.PackagesDir, f.platform)
	codexPath := filepath.Join(pkgDir, "codex")
	// 让暂存的包与它的摘要对不上：把摘要改掉一个字节。
	sumPath := codexPath + ".sha256"
	original, err := os.ReadFile(sumPath)
	if err != nil {
		t.Fatalf("read codex digest: %v", err)
	}
	tampered := []byte(strings.Replace(string(original), string(original[0]), "0", 1))
	if string(tampered) == string(original) {
		tampered = []byte("0" + string(original[1:]))
	}
	if err := os.WriteFile(sumPath, tampered, 0o600); err != nil {
		t.Fatalf("tamper digest: %v", err)
	}
	t.Cleanup(func() { _ = os.WriteFile(sumPath, original, 0o600) })

	// 读模型已经如实说明这个包不可用：不替换、不猜一个摘要。
	view := f.managedNodes()
	if view.status != http.StatusOK {
		t.Fatalf("managed nodes: status=%d body=%s", view.status, view.body)
	}
	if text := string(view.body); !strings.Contains(text, "codex") {
		t.Fatalf("managed nodes says nothing about the staged packages: %s", view.body)
	}

	// 装配：要么在提交前就被拒绝，要么作业在装上它之前失败——哪一种都不许把
	// 这个包落到节点上。
	resp := f.provision(nodeID, []string{"codex"})
	if resp.status >= 400 && resp.status < 500 {
		return
	}
	if resp.status < 200 || resp.status >= 300 {
		t.Fatalf("provision with a tampered package: status=%d body=%s", resp.status, resp.body)
	}
	job := f.waitJob(fmt.Sprint(f.jobOf(resp)["id"]))
	if state, _ := job["state"].(string); state == "succeeded" {
		t.Fatalf("a package that does not match its digest was installed: %v", job)
	}
	if _, err := os.Lstat(filepath.Join(f.nodeHome, ".local", "share", "luwu", "bin", "codex")); !os.IsNotExist(err) {
		t.Fatalf("the tampered package landed on the node (err=%v)", err)
	}
}

// TestManagedDistributionOutsideTheAllowedRootIsRefused reports that a
// distribution can only land inside the node's allowed root: a path that
// escapes it is refused by the node itself, and nothing is created there.
func TestManagedDistributionOutsideTheAllowedRootIsRefused(t *testing.T) {
	f := newManagedFixture(t)
	nodeID, projectID, repoID := f.managedNodeAndProject()

	if job := f.provisionOK(nodeID, []string{"hc"}); job == nil {
		t.Fatal("provision returned no job")
	}

	outside := filepath.Join(f.nodeHome, "outside-root", "backend")
	resp := f.distribute(projectID, f.distributionBody(nodeID, repoID, outside, f.repoPath, f.repoOID))
	if resp.status >= 400 && resp.status < 500 {
		// 提交前就拒绝也是拒绝：节点上不该出现任何东西。
		if _, err := os.Lstat(outside); !os.IsNotExist(err) {
			t.Fatalf("a refused distribution still created %s (err=%v)", outside, err)
		}
		return
	}
	if resp.status < 200 || resp.status >= 300 {
		t.Fatalf("distribution outside the root: status=%d body=%s", resp.status, resp.body)
	}
	job := f.waitJob(fmt.Sprint(f.jobOf(resp)["id"]))
	if state, _ := job["state"].(string); state == "succeeded" {
		t.Fatalf("a distribution outside the allowed root succeeded: %v", job)
	}
	if _, err := os.Lstat(outside); !os.IsNotExist(err) {
		t.Fatalf("a refused distribution created %s (err=%v)", outside, err)
	}
}

// ---------------------------------------------------------------------------
// 替身进程：`hc connect` 的答案
// ---------------------------------------------------------------------------

// TestManagedNodeHCDouble is not a test of its own: it is the process the ssh
// double starts for `hc connect`. It serves the pinned release's simulated
// core on stdin/stdout, so the handshake and the identity proof in an
// observation run the real protocol rather than an invented stub. Without the
// marker variable it does nothing.
func TestManagedNodeHCDouble(t *testing.T) {
	if os.Getenv(managedHCEnv) != "1" {
		return
	}
	// Only the double process may use this marker: a normal run of the suite
	// never sets it, and the helper exits before the framework prints anything.
	//
	// Serve answers on a goroutine of its own and returns at once, so the
	// process waits for the connection to be closed instead of exiting out
	// from under the handshake — an exit here would reach the control side as
	// an EOF in the middle of the protocol.
	pipe := &managedPipe{Reader: os.Stdin, Writer: os.Stdout, closed: make(chan struct{})}
	sim.NewCore().Serve(pipe)
	<-pipe.closed
	os.Exit(0)
}

// managedPipe is the pair the simulated core serves on: it has no deadline, and
// its Close is the one word the core says when the connection is over.
type managedPipe struct {
	io.Reader
	io.Writer

	closed   chan struct{}
	closeOne sync.Once
}

func (p *managedPipe) Close() error {
	p.closeOne.Do(func() { close(p.closed) })
	return nil
}
