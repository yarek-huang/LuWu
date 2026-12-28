package nodeagent

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/gitops"
)

// nodeFixture 是一次节点侧询问要用到的整棵树，全部落在临时目录里：家目录、
// 允许根、源仓库、沙盒 PATH 与本机 git 的绝对路径。真实 $HOME、真实 codex、
// 真实网络一律不碰：探针只在这个沙盒里找工具，git 用的是本机那一个。
type nodeFixture struct {
	t      *testing.T
	root   string // 解析过链接的临时根（macOS 上 /var 是 /private/var 的链接）
	home   string // 这台"节点"的家目录
	srv    string // allowed_root
	gitBin string // 本机真实 git 的绝对路径
	ctx    context.Context
}

// nodeClock 是夹具的固定时钟：响应里的时间戳不该随跑测试的时刻变化。
var nodeClock = time.Date(2025, 3, 4, 5, 6, 7, 0, time.UTC)

func newFixture(t *testing.T) *nodeFixture {
	t.Helper()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skipf("这台机器上没有 git，跳过真实工作树测试: %v", err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("解析临时根: %v", err)
	}
	f := &nodeFixture{
		t: t, root: root, ctx: context.Background(),
		home:   filepath.Join(root, "home"),
		srv:    filepath.Join(root, "srv"),
		gitBin: gitBin,
	}
	mustMkdirAll(t, f.home, 0o755)
	mustMkdirAll(t, f.srv, 0o755)
	// PATH 收成沙盒里的一条：工具探针看不见这台机器上真实的 codex / hc，
	// 也就不会去跑它们。git 走夹具的绝对路径，不靠 PATH。
	mustMkdirAll(t, filepath.Join(root, "sandbox-bin"), 0o755)
	t.Setenv("PATH", filepath.Join(root, "sandbox-bin"))
	return f
}

// node 是一台把树放进临时目录的节点代理：家目录与 git 都指向夹具。
func (f *nodeFixture) node() *Node {
	return &Node{
		Home:   f.home,
		GitBin: f.gitBin,
		Now:    func() time.Time { return nodeClock },
	}
}

// fixtureEnv 是夹具自己那几条 git 命令的环境：丢掉任何继承来的 GIT_* 重定向，
// 并把 git 的全局配置指到 /dev/null，于是用户机器上写了什么都不会改变结论。
func fixtureEnv(home string) []string {
	env := make([]string, 0, len(os.Environ())+4)
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(strings.ToUpper(key), "GIT_") {
			continue
		}
		if strings.EqualFold(key, "HOME") {
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		"HOME="+home,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_TERMINAL_PROMPT=0",
	)
}

// git 在 dir 里跑本机 git，失败即终止测试。
func (f *nodeFixture) git(dir string, args ...string) string {
	f.t.Helper()
	out, err := f.gitTry(dir, args...)
	if err != nil {
		f.t.Fatalf("git %s（在 %s）: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return out
}

// gitTry 跑本机 git，把失败交回给调用方（用于"这件事本来就该失败"的场合）。
func (f *nodeFixture) gitTry(dir string, args ...string) (string, error) {
	f.t.Helper()
	cmd := exec.Command(f.gitBin, args...)
	cmd.Dir = dir
	cmd.Env = fixtureEnv(f.home)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// newRepo 建一个一次性源仓库：模板留空，提交身份写死，不依赖任何用户配置。
func (f *nodeFixture) newRepo(dir string) string {
	f.t.Helper()
	mustMkdirAll(f.t, dir, 0o755)
	f.git(dir, "init", "--quiet", "--initial-branch=main", "--template=")
	f.git(dir, "config", "user.email", "node-test@example.invalid")
	f.git(dir, "config", "user.name", "LuWu Node Test")
	f.git(dir, "config", "commit.gpgsign", "false")
	return dir
}

// commitFile 写一个文件并提交，返回新的 HEAD。
func (f *nodeFixture) commitFile(repo, name, content string) string {
	f.t.Helper()
	mustWriteFile(f.t, filepath.Join(repo, name), content, 0o644)
	f.git(repo, "add", name)
	f.git(repo, "commit", "--quiet", "-m", "add "+name)
	return strings.TrimSpace(f.git(repo, "rev-parse", "HEAD"))
}

// bundleAt 把 repo 里的 oid 放到 refs/heads/<branch> 上，打成 bundle 返回。
//
// 中央送来的 bundle 就是用这个固定分支指着一个提交的，于是这里照同样的形状造。
func (f *nodeFixture) bundleAt(repo, branch, oid string) []byte {
	f.t.Helper()
	f.git(repo, "branch", "-f", branch, oid)
	path := filepath.Join(f.root, "bundle-"+strings.ReplaceAll(branch, "/", "-")+"-"+oid[:8]+".bundle")
	f.git(repo, "bundle", "create", path, "refs/heads/"+branch)
	raw, err := os.ReadFile(path)
	if err != nil {
		f.t.Fatalf("读 bundle %s: %v", path, err)
	}
	return raw
}

// handle 跑一次请求。负载用一个空读取器兜底：不读负载的动作不该被它影响。
func (f *nodeFixture) handle(n *Node, req Request, payload []byte) Response {
	f.t.Helper()
	return n.Handle(f.ctx, req, bytes.NewReader(payload))
}

// requireOK 要求这次响应是成功，并且把现场连同证据一起说出来。
func requireOK(t *testing.T, resp Response) {
	t.Helper()
	if resp.Error != "" || resp.Code != "" {
		t.Fatalf("期望成功，实际 %s / %s\n证据: %v", resp.Code, resp.Error, resp.Evidence)
	}
}

// requireCode 要求这次响应带着指定的原因码（码是给机器分支的，判定只看它）。
func requireCode(t *testing.T, resp Response, want string) {
	t.Helper()
	if resp.Code != want {
		t.Fatalf("期望原因码 %s，实际 %q（%s）\n证据: %v", want, resp.Code, resp.Error, resp.Evidence)
	}
	if resp.Error == "" {
		t.Fatalf("原因码 %s 没有带上给人读的说明", want)
	}
}

// responseText 把一份响应的线上形状（中央真正读到的那一行 JSON）摊成若干行，
// 用于核对凭据这类内容有没有漏出去：判定不看字段名，只看写出去的每个字节。
func responseText(t *testing.T, resp Response) []string {
	t.Helper()
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("序列化响应: %v", err)
	}
	return strings.Split(string(raw), "\n")
}

// sha256Hex 算一段字节的摘要，和节点核对的写法一致。
func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// tarEntry 是一条归档条目：只有名字、权限位与内容，造不出别的类型。
type tarEntry struct {
	name string
	mode int64
	body string
}

// tarArchive 把条目打成 tar 字节（不带目录条目，目录由解包方自己建）。
func tarArchive(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		mode := e.mode
		if mode == 0 {
			mode = 0o755
		}
		hdr := &tar.Header{
			Name:     e.name,
			Mode:     mode,
			Size:     int64(len(e.body)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("写 tar 头 %s: %v", e.name, err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatalf("写 tar 内容 %s: %v", e.name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("收尾 tar: %v", err)
	}
	return buf.Bytes()
}

// script 是一个可执行脚本的内容：替身工具用它回答写死的 argv。
func script(body string) string { return "#!/bin/sh\n" + body + "\n" }

func mustMkdirAll(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(dir, mode); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
}

func mustWriteFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	mustMkdirAll(t, filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// entryNames 列出一个目录下的名字（排序后），用于核对"留下了什么"。
func entryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// prepareRequest 是一次正常的建立工作树请求：主副本是已经分发下来的仓库。
func prepareRequest(allowedRoot, mainPath, worktreePath, branch, baseline string) Request {
	return Request{
		Action: ActionPrepare,
		Prepare: gitops.PrepareRequest{
			AllowedRoot:       allowedRoot,
			MainPath:          mainPath,
			WorktreePath:      worktreePath,
			Branch:            branch,
			BaselineOID:       baseline,
			BaselineAlgorithm: "sha1",
		},
	}
}
