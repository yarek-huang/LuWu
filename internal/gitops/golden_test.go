package gitops

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 合成 golden：本票新增的规则（分支名、对象 ID、路径判定、命令环境、请求校验）
// 各有一组写死的输入，输出逐行冻结在 testdata/gitops-golden.jsonl 里。
//
// 这些用例描述的是「树」而不是磁盘上的目录：pathView 让同一套路径规则可以在
// 任何一台机器上按三种节点的操作系统检查一遍，包括这台机器上没有的布局
// （符号链接逃逸、同名不同大小写、目录里已有文件）。没有真实仓库、没有网络、
// 没有用户配置。
//
// 规则有意改动时用 GITOPS_GOLDEN_UPDATE=1 go test ./internal/gitops/... 重新生成，
// 然后把 diff 逐行读一遍：golden 的价值就在于「输出变了必须是看见的」。

const goldenFile = "testdata/gitops-golden.jsonl"

// fakeTree 是一棵描述出来的文件系统：目录（带条目数）、普通文件与符号链接。
// 它回答与磁盘同一组问题（pathView），所以规则不需要为测试开另一条分支。
type fakeTree struct {
	dirs  map[string]int
	files map[string]bool
	links map[string]string
}

func newFakeTree() fakeTree {
	return fakeTree{dirs: map[string]int{}, files: map[string]bool{}, links: map[string]string{}}
}

func (t fakeTree) dir(p string, entries int) fakeTree { t.dirs[p] = entries; return t }
func (t fakeTree) file(p string) fakeTree             { t.files[p] = true; return t }
func (t fakeTree) link(p, to string) fakeTree         { t.links[p] = to; return t }

func (t fakeTree) present(p string) bool {
	if _, ok := t.dirs[p]; ok {
		return true
	}
	if t.files[p] {
		return true
	}
	_, ok := t.links[p]
	return ok
}

// Resolve 跟着最长已存在前缀上的链接走，剩下的部分原样接上——与磁盘上
// resolveExisting 的做法一致。
func (t fakeTree) Resolve(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	cur := string(filepath.Separator)
	parts := strings.Split(strings.TrimPrefix(abs, cur), cur)
	for i, name := range parts {
		next := filepath.Join(cur, name)
		if to, ok := t.links[next]; ok {
			cur = to
			continue
		}
		if t.present(next) {
			cur = next
			continue
		}
		return filepath.Join(append([]string{cur}, parts[i:]...)...), nil
	}
	return cur, nil
}

// Look 不跟随最后一层链接：链接不是目录，即使它指向一个目录。
func (t fakeTree) Look(p string) (found, error) {
	if n, ok := t.dirs[p]; ok {
		return found{Dir: true, Entries: n}, nil
	}
	if t.files[p] {
		return found{}, nil
	}
	if _, ok := t.links[p]; ok {
		return found{}, nil
	}
	return found{Absent: true}, nil
}

// tree 是标准的合成布局：允许根 /Users/x/root 下面放着主副本 backend（非空）、
// 工作树容器 worktrees，以及一个指向根外的符号链接 escape。
func tree() fakeTree {
	return newFakeTree().
		dir("/Users", 1).
		dir("/Users/x", 3).
		dir("/Users/x/other", 1).
		dir("/Users/x/root", 4).
		dir("/Users/x/root/backend", 8).
		dir("/Users/x/root/backend/sub", 2).
		dir("/Users/x/root/worktrees", 3).
		dir("/Users/x/root/worktrees/taken", 2).
		dir("/Users/x/root/worktrees/empty", 0).
		file("/Users/x/root/worktrees/afile").
		link("/Users/x/root/escape", "/Users/x/other").
		link("/Users/x/root/inside", "/Users/x/root/worktrees").
		link("/Users/x/root/worktrees/alink", "/Users/x/root/worktrees/empty")
}

// pathCases 是路径判定的输入：节点操作系统、允许根、绑定、仓库顶层与目标目录。
func pathCases() []struct {
	name, nodeOS, root, main, top, worktree string
} {
	return []struct{ name, nodeOS, root, main, top, worktree string }{
		{"absent", "linux", "/Users/x/root", "/Users/x/root/backend", "/Users/x/root/backend", "/Users/x/root/worktrees/run-1"},
		{"empty-dir", "linux", "/Users/x/root", "/Users/x/root/backend", "/Users/x/root/backend", "/Users/x/root/worktrees/empty"},
		{"trailing-slash", "linux", "/Users/x/root", "/Users/x/root/backend", "/Users/x/root/backend", "/Users/x/root/worktrees/run-1/"},
		{"not-empty", "linux", "/Users/x/root", "/Users/x/root/backend", "/Users/x/root/backend", "/Users/x/root/worktrees/taken"},
		{"file-at-path", "linux", "/Users/x/root", "/Users/x/root/backend", "/Users/x/root/backend", "/Users/x/root/worktrees/afile"},
		{"link-at-path", "linux", "/Users/x/root", "/Users/x/root/backend", "/Users/x/root/backend", "/Users/x/root/worktrees/alink"},
		{"link-inside-root", "linux", "/Users/x/root", "/Users/x/root/backend", "/Users/x/root/backend", "/Users/x/root/inside/run-1"},
		{"link-escapes-root", "linux", "/Users/x/root", "/Users/x/root/backend", "/Users/x/root/backend", "/Users/x/root/escape/run-1"},
		{"outside-root", "linux", "/Users/x/root", "/Users/x/root/backend", "/Users/x/root/backend", "/Users/x/other/run-1"},
		{"prefix-trap", "linux", "/Users/x/root", "/Users/x/root/backend", "/Users/x/root/backend", "/Users/x/root-2/run-1"},
		{"allowed-root-itself", "linux", "/Users/x/root", "/Users/x/root/backend", "/Users/x/root/backend", "/Users/x/root"},
		{"filesystem-root", "linux", "/Users/x/root", "/Users/x/root/backend", "/Users/x/root/backend", "/"},
		{"inside-main-copy", "linux", "/Users/x/root", "/Users/x/root/backend", "/Users/x/root/backend", "/Users/x/root/backend/.luwu/worktrees/run-1"},
		{"main-copy-inside-worktree", "linux", "/Users/x/root", "/Users/x/root/worktrees/backend", "/Users/x/root/worktrees/backend", "/Users/x/root/worktrees"},
		{"in-repository-outside-binding", "linux", "/Users/x/root", "/Users/x/root/backend/sub", "/Users/x/root/backend", "/Users/x/root/backend/elsewhere/run-1"},
		{"bound-subdirectory-is-not-the-repository", "linux", "/Users/x/root", "/Users/x/root/backend/sub", "/Users/x/root/backend", "/Users/x/root/worktrees/run-1"},
		// 授权：包含关系精确到组件，不折大小写。节点的文件系统折大小写不等于两个写法是
		// 一个地方——Mac 与 Windows 都可能区分大小写，/Users/x/Root 与 /Users/x/root 可以是
		// 两个真实目录，折了就等于凭猜测扩大允许根。
		{"darwin-differing-case-root-is-not-authorized", "darwin", "/Users/x/Root", "/Users/x/Root/Backend", "/Users/x/Root/Backend", "/Users/x/root/worktrees/run-1"},
		{"windows-differing-case-root-is-not-authorized", "windows", "/Users/x/ROOT", "/Users/x/ROOT/backend", "/Users/x/ROOT/backend", "/Users/x/root/Worktrees/Run-1"},
		{"linux-two-spellings-are-two-places", "linux", "/Users/x/Root", "/Users/x/Root/Backend", "/Users/x/Root/Backend", "/Users/x/root/worktrees/run-1"},
		{"unknown-os-is-case-sensitive", "plan9", "/Users/x/Root", "/Users/x/Root/Backend", "/Users/x/Root/Backend", "/Users/x/root/worktrees/run-1"},
		{"darwin-differing-case-prefix-trap", "darwin", "/Users/x/Root", "/Users/x/Root/Backend", "/Users/x/Root/Backend", "/Users/x/root-2/worktrees/run-1"},
		{"windows-differing-case-component", "windows", "/Users/x/Root", "/Users/x/Root/Backend", "/Users/x/Root/Backend", "/users/x/Root/worktrees/run-1"},
		// 授权精确，但通过之后的重叠判定仍按保守规则：折了大小写算重叠就拒绝，
		// 两个写法在折大小写的节点上可能是同一个地方。
		{"darwin-main-copy-spelled-differently", "darwin", "/Users/x/Root", "/Users/x/root/Backend", "/Users/x/Root/Backend", "/Users/x/Root/Backend/run-1"},
		{"windows-main-copy-spelled-differently", "windows", "/Users/x/ROOT", "/Users/x/root/Backend", "/Users/x/ROOT/Backend", "/Users/x/ROOT/Backend/run-1"},
		{"darwin-repository-spelled-differently", "darwin", "/Users/x/Root", "/Users/x/Root/Backend/sub", "/Users/x/root/Backend", "/Users/x/Root/Backend/elsewhere/run-1"},
		// 授权与重叠都过了之后，折大小写的比较键照旧只用于比较，规范路径保留磁盘上的写法。
		{"darwin-exact-spelling-inside-root", "darwin", "/Users/x/root", "/Users/x/root/backend", "/Users/x/root/backend", "/Users/x/root/worktrees/run-1"},
		{"windows-exact-spelling-inside-root", "windows", "/Users/x/ROOT", "/Users/x/ROOT/backend", "/Users/x/ROOT/backend", "/Users/x/ROOT/Worktrees/Run-1"},
	}
}

// branchCases 是分支名规则的输入：本服务自己拼出来的形状，以及每一类必须被
// 拒绝的形状。
func branchCases() []string {
	long := "task/" + strings.Repeat("x", 256)
	return []string{
		"task/1a2b3c4d/9z8y7x6w/run-1",
		"task/t1/a1/run-1",
		"release-1.2/x",
		"",
		"HEAD",
		"@",
		"-task/run-1",
		"/task/run-1",
		"task/run-1/",
		"task//run-1",
		"task/.hidden",
		"task/run-1.",
		"task/run-1.lock",
		"task/run..1",
		"task/run 1",
		"task/run\x011",
		"task/run~1",
		"task/run^1",
		"task/run:1",
		"task/run*1",
		"task/run?1",
		"task/run\\1",
		"task/@{-1",
		"task/运行",
		long,
		"task/run.lock/child",
	}
}

// oidCases 是对象 ID 规则：完整长度与实际对象类型有关，短写与大小写都不接受。
func oidCases() []struct{ algorithm, oid string } {
	return []struct{ algorithm, oid string }{
		{"sha1", strings.Repeat("a", 40)},
		{"sha1", strings.Repeat("A", 40)},
		{"sha1", strings.Repeat("a", 39)},
		{"sha1", strings.Repeat("a", 41)},
		{"sha1", strings.Repeat("g", 40)},
		{"sha1", ""},
		{"sha256", strings.Repeat("b", 64)},
		{"sha256", strings.Repeat("a", 40)},
		{"sha1", strings.Repeat("b", 64)},
		{"", strings.Repeat("a", 40)},
		{"md5", strings.Repeat("a", 40)},
	}
}

// requestCases 是请求校验：缺字段、坏分支、不完整或不对齐的对象 ID。
func requestCases() []struct {
	name string
	req  PrepareRequest
} {
	good := PrepareRequest{
		NodeOS: "linux", AllowedRoot: "/Users/x/root", MainPath: "/Users/x/root/backend",
		WorktreePath: "/Users/x/root/worktrees/run-1", Branch: "task/t1/a1/run-1",
		BaselineOID: strings.Repeat("a", 40), BaselineAlgorithm: "sha1",
	}
	return []struct {
		name string
		req  PrepareRequest
	}{
		{"complete", good},
		{"sha256", func() PrepareRequest {
			r := good
			r.BaselineOID = strings.Repeat("b", 64)
			r.BaselineAlgorithm = "sha256"
			return r
		}()},
		{"no-main-copy", func() PrepareRequest { r := good; r.MainPath = "  "; return r }()},
		{"no-allowed-root", func() PrepareRequest { r := good; r.AllowedRoot = ""; return r }()},
		{"no-worktree-directory", func() PrepareRequest { r := good; r.WorktreePath = ""; return r }()},
		{"no-branch", func() PrepareRequest { r := good; r.Branch = ""; return r }()},
		{"branch-trailing-slash", func() PrepareRequest { r := good; r.Branch = "task/t1/"; return r }()},
		{"branch-empty-component", func() PrepareRequest { r := good; r.Branch = "task//run-1"; return r }()},
		{"branch-option-like", func() PrepareRequest { r := good; r.Branch = "--force"; return r }()},
		{"baseline-short", func() PrepareRequest { r := good; r.BaselineOID = "abc123"; return r }()},
		{"baseline-algorithm-mismatch", func() PrepareRequest { r := good; r.BaselineAlgorithm = "sha256"; return r }()},
		{"baseline-unknown-algorithm", func() PrepareRequest { r := good; r.BaselineAlgorithm = "md5"; return r }()},
	}
}

// envCases 是命令环境的输入：父进程环境里带着各种重定向与凭据交互变量。
func envParent() []string {
	return []string{
		"PATH=/usr/bin:/bin",
		"HOME=/Users/x",
		"TERM=xterm-256color",
		"GIT_DIR=/other/.git",
		"GIT_WORK_TREE=/other",
		"GIT_COMMON_DIR=/other/.git",
		"GIT_INDEX_FILE=/other/.git/index",
		"GIT_OBJECT_DIRECTORY=/other/.git/objects",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=/other/.git/objects",
		"GIT_CEILING_DIRECTORIES=/Users/x",
		"GIT_DISCOVERY_ACROSS_FILESYSTEM=1",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=core.bare",
		"GIT_CONFIG_VALUE_0=true",
		"GIT_ASKPASS=/bin/false",
		"git_namespace=evil",
		"SSH_ASKPASS=/bin/false",
		"SSH_ASKPASS_REQUIRE=force",
		"LC_ALL=en_US.UTF-8",
		"LANGUAGE=zh_CN",
	}
}

// normalizeEnv 把平台相关的空设备路径换成占位符，让 golden 在任何平台上都一样。
func normalizeEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		out = append(out, strings.ReplaceAll(kv, os.DevNull, "@NULL@"))
	}
	return out
}

type goldenCase struct {
	name string
	out  any
}

func goldenCases() []goldenCase {
	cases := []goldenCase{
		{name: "env/drops-redirection-and-credential-variables", out: map[string]any{
			"env": normalizeEnv(gitEnv(envParent())),
		}},
		{name: "env/empty-parent-still-gets-the-isolation", out: map[string]any{
			"env": normalizeEnv(gitEnv(nil)),
		}},
	}
	for _, name := range branchCases() {
		cases = append(cases, goldenCase{
			name: "branch/" + printable(name),
			out:  map[string]any{"problem": branchProblem(name), "valid": validBranch(name)},
		})
	}
	for _, c := range oidCases() {
		cases = append(cases, goldenCase{
			name: "oid/" + c.algorithm + "/" + printable(c.oid),
			out:  map[string]any{"valid": validOID(c.algorithm, c.oid)},
		})
	}
	for _, c := range pathCases() {
		req := PrepareRequest{NodeOS: c.nodeOS, AllowedRoot: c.root, MainPath: c.main, WorktreePath: c.worktree}
		target, err := checkWorktreePath(tree(), req, c.top)
		out := map[string]any{"ok": err == nil}
		if err != nil {
			out["code"] = problemCode(err)
		} else {
			out["canonical"] = target.Canonical
			out["key"] = target.Key
		}
		cases = append(cases, goldenCase{name: "path/" + c.name, out: out})
	}
	for _, c := range requestCases() {
		err := validatePrepare(c.req)
		out := map[string]any{"code": problemCode(err), "ok": err == nil}
		if err != nil {
			out["baseline_missing"] = errors.Is(err, ErrBaselineMissing)
			out["path_refused"] = errors.Is(err, ErrPathRefused)
		}
		cases = append(cases, goldenCase{name: "request/" + c.name, out: out})
	}
	return cases
}

// printable 把输入里的控制字节与空串写成可读的用例名。
func printable(s string) string {
	switch {
	case s == "":
		return "(empty)"
	case strings.ContainsAny(s, "\x00\x01\x02\x03\x04\x05\x06\x07\x08\t\n"):
		return strings.Map(func(r rune) rune {
			if r < 0x20 {
				return '?'
			}
			return r
		}, s)
	case len(s) > 48:
		return s[:20] + "…len" + itoa(len(s))
	}
	return s
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

// TestGolden 把每条规则的输出与 testdata 里冻结的输出逐行比较。
func TestGolden(t *testing.T) {
	var lines []string
	for _, c := range goldenCases() {
		body, err := json.Marshal(c.out)
		if err != nil {
			t.Fatalf("%s: marshal: %v", c.name, err)
		}
		lines = append(lines, c.name+"\t"+string(body))
	}
	got := strings.Join(lines, "\n") + "\n"

	if os.Getenv("GITOPS_GOLDEN_UPDATE") == "1" {
		if err := os.MkdirAll(filepath.Dir(goldenFile), 0o755); err != nil {
			t.Fatalf("mkdir testdata: %v", err)
		}
		if err := os.WriteFile(goldenFile, []byte(got), 0o644); err != nil {
			t.Fatalf("write golden: %v", err)
		}
		t.Logf("golden updated: %d cases", len(lines))
		return
	}

	frozen, err := os.ReadFile(goldenFile)
	if err != nil {
		t.Fatalf("read golden: %v（规则确有改动时用 GITOPS_GOLDEN_UPDATE=1 重新生成，并把 diff 读一遍）", err)
	}
	if string(frozen) == got {
		return
	}
	frozenLines := strings.Split(strings.TrimRight(string(frozen), "\n"), "\n")
	for i := range lines {
		if i >= len(frozenLines) {
			t.Errorf("第 %d 行起 golden 里没有：%s", i+1, lines[i])
			break
		}
		if lines[i] != frozenLines[i] {
			t.Errorf("第 %d 行与 golden 不同\n  实际：%s\n  冻结：%s", i+1, lines[i], frozenLines[i])
		}
	}
	if len(lines) != len(frozenLines) {
		t.Errorf("用例数 %d，golden 里 %d", len(lines), len(frozenLines))
	}
}
