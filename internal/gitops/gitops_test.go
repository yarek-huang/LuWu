package gitops_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/gitops"
)

// 一次性仓库夹具：每个测试在临时目录里新建一个只有一次提交的仓库。
// 它不接触任何真实仓库、远端或用户配置。

type fixture struct {
	t    *testing.T
	root string
	repo string
	head string
	ctx  context.Context
	run  gitops.Runner
}

// fixtureEnv 是夹具自己那几条 git 命令用的环境：不读系统与用户的 git 配置
// （~/ 下的、/etc 下的都不读，所以用户机器上写了什么都不会改变这里的结论），
// 也不继承任何 GIT_* 重定向。
func fixtureEnv() []string {
	env := make([]string, 0, 8)
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(strings.ToUpper(key), "GIT_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0")
}

func newFixture(t *testing.T) *fixture {
	return newFixtureAt(t, "backend")
}

// newFixtureAt 在临时根目录下的相对路径上建仓库：需要“主副本在更深一层”
// 的布局（例如主副本落在某个目录里面）时用它。
func newFixtureAt(t *testing.T, rel string) *fixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("git is not available on this machine: %v", err)
	}
	root := t.TempDir()
	repo := filepath.Join(root, rel)
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	f := &fixture{t: t, root: root, repo: repo, ctx: context.Background(), run: gitops.Executor{}}
	f.git("init", "--initial-branch=main")
	f.git("config", "user.email", "test@example.invalid")
	f.git("config", "user.name", "LuWu Test")
	f.write("README.md", "一次性仓库\n")
	f.git("add", "README.md")
	f.git("commit", "-m", "初始提交")
	f.head = strings.TrimSpace(f.git("rev-parse", "HEAD"))
	return f
}

func (f *fixture) git(args ...string) string {
	f.t.Helper()
	return f.gitIn(f.repo, args...)
}

// gitIn 在指定目录里跑夹具的 git。夹具的命令一律不带外部环境（见 fixtureEnv）。
func (f *fixture) gitIn(dir string, args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = fixtureEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func (f *fixture) write(name, content string) {
	f.t.Helper()
	path := filepath.Join(f.repo, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		f.t.Fatalf("write %s: %v", name, err)
	}
}

func (f *fixture) prepare(worktree, branch string) (gitops.Prepared, []string, error) {
	return f.prepareFrom(f.repo, worktree, branch)
}

// prepareFrom 用指定的主副本来准备：绑定的可能是克隆里的一个目录。
func (f *fixture) prepareFrom(main, worktree, branch string) (gitops.Prepared, []string, error) {
	return gitops.PrepareWorktree(f.ctx, f.run, gitops.PrepareRequest{
		NodeOS: "linux", AllowedRoot: f.root, MainPath: main,
		WorktreePath: worktree, Branch: branch,
		BaselineOID: f.head, BaselineAlgorithm: "sha1",
	})
}

// TestPrepareWorktreeCreatesAnOwnBranchAndKeepsTheMainCopy 是一次成功准备：
// 新分支、新目录、完整基线，主副本一动不动，脏改动既不进新树也不被清理。
func TestPrepareWorktreeCreatesAnOwnBranchAndKeepsTheMainCopy(t *testing.T) {
	f := newFixture(t)

	// 主副本留有未提交改动：它必须被记录、保留，而且不能进入这次尝试的树。
	f.write("main-only.txt", "主副本的未提交改动\n")
	before, err := gitops.InspectMain(f.ctx, f.run, f.repo)
	if err != nil {
		t.Fatalf("inspect main: %v", err)
	}
	if !before.Dirty || len(before.DirtyEntries) != 1 {
		t.Fatalf("脏状态未被观测到: %+v", before)
	}

	worktree := filepath.Join(f.root, "worktrees", "run-1")
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	prepared, evidence, err := f.prepare(worktree, "task/t1/a1/run1")
	if err != nil {
		t.Fatalf("prepare worktree: %v (evidence=%v)", err, evidence)
	}
	if prepared.HeadOID != f.head {
		t.Fatalf("工作树 HEAD = %s，期望基线 %s", prepared.HeadOID, f.head)
	}
	if prepared.Branch != "task/t1/a1/run1" {
		t.Fatalf("分支 = %s", prepared.Branch)
	}
	if prepared.CommonDir != before.CommonDir {
		t.Fatalf("工作树 common dir = %s，期望 %s", prepared.CommonDir, before.CommonDir)
	}

	// 新树里只有基线的文件，主副本的未提交改动不在其中。
	if _, err := os.Stat(filepath.Join(worktree, "main-only.txt")); !os.IsNotExist(err) {
		t.Fatalf("主副本的未提交改动进入了新工作树: %v", err)
	}
	if _, err := os.Stat(filepath.Join(worktree, "README.md")); err != nil {
		t.Fatalf("新工作树缺少基线文件: %v", err)
	}

	// 主副本的 HEAD 与脏改动都保持原状：没有清理，也没有提交。
	after, err := gitops.InspectMain(f.ctx, f.run, f.repo)
	if err != nil {
		t.Fatalf("inspect main again: %v", err)
	}
	if after.HeadOID != before.HeadOID || after.Branch != before.Branch {
		t.Fatalf("主副本被改动了: %+v → %+v", before, after)
	}
	if !after.Dirty || len(after.DirtyEntries) != len(before.DirtyEntries) {
		t.Fatalf("主副本的脏改动被清理了: %+v", after)
	}
	if _, err := os.Stat(filepath.Join(f.repo, "main-only.txt")); err != nil {
		t.Fatalf("主副本的未提交文件被删除了: %v", err)
	}
	// 证据里留着主副本的脏状态。
	joined := strings.Join(evidence, ";")
	if !strings.Contains(joined, "main_dirty=true") || !strings.Contains(joined, "worktree_head="+f.head) {
		t.Fatalf("证据不完整: %s", joined)
	}
}

// TestPrepareWorktreeRefusesAnExistingDirectoryAndKeepsIt 报告已有目录不覆盖。
func TestPrepareWorktreeRefusesAnExistingDirectoryAndKeepsIt(t *testing.T) {
	f := newFixture(t)
	worktree := filepath.Join(f.root, "worktrees", "run-1")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "keep.txt"), []byte("已有内容\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	_, _, err := f.prepare(worktree, "task/t1/a1/run1")
	if !errors.Is(err, gitops.ErrPathRefused) {
		t.Fatalf("err = %v，期望 ErrPathRefused", err)
	}
	// 那个目录仍然原样留着。
	body, rerr := os.ReadFile(filepath.Join(worktree, "keep.txt"))
	if rerr != nil || string(body) != "已有内容\n" {
		t.Fatalf("已有目录被改动了: %v %q", rerr, body)
	}
}

// TestPrepareWorktreeRefusesAPathOutsideTheAllowedRoot 报告越界与符号链接逃逸。
func TestPrepareWorktreeRefusesAPathOutsideTheAllowedRoot(t *testing.T) {
	f := newFixture(t)
	outside := t.TempDir()

	// 路径本身在根之外。
	if _, _, err := f.prepare(filepath.Join(outside, "run-1"), "task/t1/a1/run1"); !errors.Is(err, gitops.ErrPathRefused) {
		t.Fatalf("根外路径的 err = %v，期望 ErrPathRefused", err)
	}
	// 根内的符号链接指向根外：字符串前缀看起来在根内，解析后不在，必须拒绝。
	link := filepath.Join(f.root, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	if _, _, err := f.prepare(filepath.Join(link, "run-1"), "task/t1/a1/run1"); !errors.Is(err, gitops.ErrPathRefused) {
		t.Fatalf("符号链接逃逸的 err = %v，期望 ErrPathRefused", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "run-1")); !os.IsNotExist(err) {
		t.Fatal("越界目录被创建了")
	}
}

// TestPrepareWorktreeRefusesATakenBranchAndAMissingBaseline 报告分支与基线前提。
func TestPrepareWorktreeRefusesATakenBranchAndAMissingBaseline(t *testing.T) {
	f := newFixture(t)
	worktree := filepath.Join(f.root, "worktrees", "run-1")
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// 分支已经存在：不复用。
	f.git("branch", "task/t1/a1/run1")
	if _, _, err := f.prepare(worktree, "task/t1/a1/run1"); !errors.Is(err, gitops.ErrBranchTaken) {
		t.Fatalf("err = %v，期望 ErrBranchTaken", err)
	}
	// 基线对象不存在：不猜，也不 fetch。
	missing := gitops.PrepareRequest{
		NodeOS: "linux", AllowedRoot: f.root, MainPath: f.repo,
		WorktreePath: worktree, Branch: "task/t1/a1/run2",
		BaselineOID: strings.Repeat("a", 40), BaselineAlgorithm: "sha1",
	}
	if _, _, err := gitops.PrepareWorktree(f.ctx, f.run, missing); !errors.Is(err, gitops.ErrBaselineMissing) {
		t.Fatalf("err = %v，期望 ErrBaselineMissing", err)
	}
	// 不完整的 OID 直接拒绝。
	short := missing
	short.BaselineOID = "abc123"
	if _, _, err := gitops.PrepareWorktree(f.ctx, f.run, short); !errors.Is(err, gitops.ErrBaselineMissing) {
		t.Fatalf("短 OID 的 err = %v，期望 ErrBaselineMissing", err)
	}
	// 以选项形式给的“分支名”不接受。
	opts := missing
	opts.Branch = "--force"
	if _, _, err := gitops.PrepareWorktree(f.ctx, f.run, opts); !errors.Is(err, gitops.ErrPathRefused) {
		t.Fatalf("选项式分支名的 err = %v，期望 ErrPathRefused", err)
	}
}

// TestVerifyWorktreeRefusesAnotherRepositoryAndKeepsTheScene 报告归属核对：
// 只有能核实为本次尝试自己那棵树时才算准备好，别的仓库或别的分支一律拒绝。
func TestVerifyWorktreeRefusesAnotherRepositoryAndKeepsTheScene(t *testing.T) {
	f := newFixture(t)
	worktree := filepath.Join(f.root, "worktrees", "run-1")
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	prepared, _, err := f.prepare(worktree, "task/t1/a1/run1")
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}

	want := gitops.Prepared{
		Branch: "task/t1/a1/run1", CanonicalPath: worktree, HeadOID: f.head,
		MainHeadOID: prepared.MainHeadOID, MainDirty: prepared.MainDirty,
	}
	var observed gitops.Prepared
	var evidence []string
	if err := gitops.VerifyWorktree(f.ctx, f.run, f.repo, want, &observed, &evidence); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if observed.CommonDir == "" || observed.HeadOID != f.head {
		t.Fatalf("核对结果不完整: %+v", observed)
	}

	// 期望的分支不同：拒绝，并且现场保持原状。
	wrongBranch := want
	wrongBranch.Branch = "task/t1/a1/other"
	if err := gitops.VerifyWorktree(f.ctx, f.run, f.repo, wrongBranch, nil, nil); !errors.Is(err, gitops.ErrVerificationFailed) {
		t.Fatalf("err = %v，期望 ErrVerificationFailed", err)
	}
	// 期望的基线不同：拒绝。
	wrongHead := want
	wrongHead.HeadOID = strings.Repeat("b", 40)
	if err := gitops.VerifyWorktree(f.ctx, f.run, f.repo, wrongHead, nil, nil); !errors.Is(err, gitops.ErrVerificationFailed) {
		t.Fatalf("err = %v，期望 ErrVerificationFailed", err)
	}
	// 主副本在准备之后被改动了：不能再用旧结论。
	f.write("later.txt", "准备之后主副本又多了一个文件\n")
	if err := gitops.VerifyWorktree(f.ctx, f.run, f.repo, want, nil, nil); !errors.Is(err, gitops.ErrVerificationFailed) {
		t.Fatalf("err = %v，期望 ErrVerificationFailed", err)
	}
	// 现场没有被删除。
	if _, err := os.Stat(worktree); err != nil {
		t.Fatalf("核对失败后现场被删除: %v", err)
	}
}

// TestResidualWritesAreReportedAndNeverCleaned 报告残余写入核对：
// 有未提交改动就是有残余，未核对不等于干净。
func TestResidualWritesAreReportedAndNeverCleaned(t *testing.T) {
	f := newFixture(t)
	worktree := filepath.Join(f.root, "worktrees", "run-1")
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if _, _, err := f.prepare(worktree, "task/t1/a1/run1"); err != nil {
		t.Fatalf("prepare: %v", err)
	}

	clean, err := gitops.CheckResidualWrites(f.ctx, f.run, worktree, time.Now())
	if err != nil {
		t.Fatalf("check clean: %v", err)
	}
	if !clean.Checked || clean.Dirty || clean.Branch != "task/t1/a1/run1" {
		t.Fatalf("干净现场被误报: %+v", clean)
	}

	if err := os.WriteFile(filepath.Join(worktree, "wip.txt"), []byte("还没提交\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	dirty, err := gitops.CheckResidualWrites(f.ctx, f.run, worktree, time.Now())
	if err != nil {
		t.Fatalf("check dirty: %v", err)
	}
	if !dirty.Checked || !dirty.Dirty || len(dirty.Entries) == 0 {
		t.Fatalf("残余写入没有被报告: %+v", dirty)
	}
	// 核对不会清理它。
	if _, err := os.Stat(filepath.Join(worktree, "wip.txt")); err != nil {
		t.Fatalf("残余写入被自动清理了: %v", err)
	}
}

// TestCommitExistsReportsTheRealObjectType 报告版本获取只认真正的 commit 对象。
func TestCommitExistsReportsTheRealObjectType(t *testing.T) {
	f := newFixture(t)
	ok, kind, err := gitops.CommitExists(f.ctx, f.run, f.repo, f.head)
	if err != nil || !ok || kind != "commit" {
		t.Fatalf("commit exists = %v %q %v", ok, kind, err)
	}
	tree := strings.TrimSpace(f.git("rev-parse", "HEAD^{tree}"))
	ok, kind, err = gitops.CommitExists(f.ctx, f.run, f.repo, tree)
	if err != nil || ok || kind != "tree" {
		t.Fatalf("tree object = %v %q %v，期望不是 commit", ok, kind, err)
	}
	ok, _, err = gitops.CommitExists(f.ctx, f.run, f.repo, strings.Repeat("c", 40))
	if err != nil || ok {
		t.Fatalf("不存在的对象被认成了 commit: %v %v", ok, err)
	}
}

// TestTwoAttemptsGetIndependentBranchesAndDirectories 报告同一仓库并行尝试各自
// 拿到独立的分支与目录，互不覆盖 (§5, T08)。
func TestTwoAttemptsGetIndependentBranchesAndDirectories(t *testing.T) {
	f := newFixture(t)
	for _, run := range []string{"run-1", "run-2"} {
		dir := filepath.Join(f.root, "worktrees", run)
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if _, _, err := f.prepare(dir, "task/t1/a1/"+run); err != nil {
			t.Fatalf("prepare %s: %v", run, err)
		}
	}
	// 两次准备都指向同一个主副本，但分支与目录不同。
	list := f.git("worktree", "list", "--porcelain")
	branches := 0
	for _, line := range strings.Split(list, "\n") {
		if strings.HasPrefix(line, "branch refs/heads/task/t1/a1/") {
			branches++
		}
	}
	if branches != 2 {
		t.Fatalf("并行尝试的分支数 = %d，期望 2\n%s", branches, list)
	}
	// 主副本的分支没有被切走。
	if branch := strings.TrimSpace(f.git("rev-parse", "--abbrev-ref", "HEAD")); branch != "main" {
		t.Fatalf("主副本分支 = %s，期望 main", branch)
	}
}

// ---------------------------------------------------------------------------
// #39 · 预检与回归：环境隔离、分支名、路径与未提交内容保护
// ---------------------------------------------------------------------------

// heads 列出仓库里现有的分支（只读，用夹具自己的干净环境）。
func (f *fixture) heads() []string {
	f.t.Helper()
	out := f.git("for-each-ref", "--format=%(refname)", "refs/heads")
	var names []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			names = append(names, line)
		}
	}
	return names
}

// indexSum 是主副本索引文件的指纹：用它判断「读」有没有变成「写」。
func (f *fixture) indexSum() string {
	f.t.Helper()
	body, err := os.ReadFile(filepath.Join(f.repo, ".git", "index"))
	if err != nil {
		f.t.Fatalf("read index: %v", err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// TestInspectMainDoesNotWriteToTheMainCopy 报告「只读」是字面意思：
// 普通 `git status` 会把刷新后的 stat 缓存写回主副本的索引，于是读取本身成了
// 一次写入；这里即使文件的 mtime 已经变了、内容没变，索引也不许动。
func TestInspectMainDoesNotWriteToTheMainCopy(t *testing.T) {
	f := newFixture(t)

	// 内容不变、mtime 变了：这正是 `git status` 会顺手刷新索引的时刻。
	path := filepath.Join(f.repo, "README.md")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	before := f.indexSum()
	state, err := gitops.InspectMain(f.ctx, f.run, f.repo)
	if err != nil {
		t.Fatalf("inspect main: %v", err)
	}
	if state.Dirty {
		t.Fatalf("内容没变却报脏: %v", state.DirtyEntries)
	}
	if after := f.indexSum(); after != before {
		t.Fatal("读取主副本时改写了它的索引")
	}

	// 一次完整准备同样只读主副本。
	worktree := filepath.Join(f.root, "worktrees", "run-1")
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if _, _, err := f.prepare(worktree, "task/t1/a1/run1"); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if after := f.indexSum(); after != before {
		t.Fatal("准备工作树时改写了主副本的索引")
	}
}

// TestExecutorIgnoresInheritedGitRedirection 报告非交互环境隔离：
// 进程环境里带着 GIT_DIR / GIT_WORK_TREE / GIT_INDEX_FILE 等重定向时，
// 本包的命令仍然只认这一次调用给的目录，不认别人的仓库、别人的索引。
func TestExecutorIgnoresInheritedGitRedirection(t *testing.T) {
	f := newFixture(t)

	// 另一个仓库：继承的重定向会把它当成操作对象。
	other := filepath.Join(f.root, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	f.gitIn(other, "init", "--initial-branch=main")
	f.gitIn(other, "config", "user.email", "test@example.invalid")
	f.gitIn(other, "config", "user.name", "LuWu Test")
	if err := os.WriteFile(filepath.Join(other, "other-only.txt"), []byte("别人的仓库\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	f.gitIn(other, "add", "other-only.txt")
	f.gitIn(other, "commit", "-m", "另一个仓库")
	otherGit := filepath.Join(other, ".git")

	// 全部重定向变量指向那个仓库，外加一条从环境注入的配置。
	t.Setenv("GIT_DIR", otherGit)
	t.Setenv("GIT_WORK_TREE", other)
	t.Setenv("GIT_COMMON_DIR", otherGit)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(otherGit, "index"))
	t.Setenv("GIT_OBJECT_DIRECTORY", filepath.Join(otherGit, "objects"))
	t.Setenv("GIT_ALTERNATE_OBJECT_DIRECTORIES", filepath.Join(otherGit, "objects"))
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.bare")
	t.Setenv("GIT_CONFIG_VALUE_0", "true")
	t.Setenv("GIT_ASKPASS", "/bin/false")
	t.Setenv("SSH_ASKPASS", "/bin/false")
	t.Setenv("SSH_ASKPASS_REQUIRE", "force")

	state, err := gitops.InspectMain(f.ctx, f.run, f.repo)
	if err != nil {
		t.Fatalf("inspect main: %v", err)
	}
	if state.HeadOID != f.head {
		t.Fatalf("读到的是别的仓库的 HEAD: %s，期望 %s", state.HeadOID, f.head)
	}
	top, terr := filepath.EvalSymlinks(f.repo)
	if terr != nil {
		t.Fatalf("resolve repo: %v", terr)
	}
	if state.TopLevel != top {
		t.Fatalf("顶层 = %s，期望 %s", state.TopLevel, top)
	}

	worktree := filepath.Join(f.root, "worktrees", "run-1")
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	prepared, evidence, err := f.prepare(worktree, "task/t1/a1/run1")
	if err != nil {
		t.Fatalf("prepare worktree: %v (evidence=%v)", err, evidence)
	}
	if prepared.HeadOID != f.head {
		t.Fatalf("工作树 HEAD = %s，期望 %s", prepared.HeadOID, f.head)
	}
	// 新树里是这一次的主副本内容，不是别人的。
	if _, err := os.Stat(filepath.Join(worktree, "README.md")); err != nil {
		t.Fatalf("新工作树缺少主副本的基线文件: %v", err)
	}
	if _, err := os.Stat(filepath.Join(worktree, "other-only.txt")); !os.IsNotExist(err) {
		t.Fatalf("新工作树里出现了另一个仓库的文件: %v", err)
	}
	// 另一个仓库没有被写：没有新分支，也没有工作树登记。
	if _, err := os.Stat(filepath.Join(otherGit, "worktrees")); !os.IsNotExist(err) {
		t.Fatalf("别人的仓库里多了工作树登记: %v", err)
	}
	if _, err := os.Stat(filepath.Join(otherGit, "refs", "heads", "task")); !os.IsNotExist(err) {
		t.Fatalf("别人的仓库里多了分支: %v", err)
	}
}

// TestPrepareWorktreeRefusesUnusableBranchNames 报告分支名按 ref 组件判定：
// 空组件、开头结尾的斜杠、以点开头、以 .lock 结尾、结尾的点、双点、保留名、
// 开头的短横、以及允许字母表之外的字节都在动手之前就被拒绝，且什么都不留下。
func TestPrepareWorktreeRefusesUnusableBranchNames(t *testing.T) {
	f := newFixture(t)
	base := filepath.Join(f.root, "worktrees", "run-1")
	if err := os.MkdirAll(filepath.Dir(base), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	before := f.heads()

	cases := []struct {
		name   string
		branch string
	}{
		{"空组件", "task//run-1"},
		{"结尾斜杠", "task/t1/a1/run-1/"},
		{"开头斜杠", "/task/t1/a1/run-1"},
		{"组件以点开头", "task/.hidden"},
		{"组件以点结尾", "task/run-1."},
		{"组件以 lock 结尾", "task/run-1.lock"},
		{"双点", "task/run..1"},
		{"保留名 HEAD", "HEAD"},
		{"保留名 @", "@"},
		{"开头的短横", "-task/run-1"},
		{"空格", "task/run 1"},
		{"控制字节", "task/run\x011"},
		{"波浪号", "task/run~1"},
		{"冒号", "task/run:1"},
		{"非 ASCII", "task/运行"},
		{"超长组件", "task/" + strings.Repeat("x", 256)},
	}
	for _, c := range cases {
		dir := filepath.Join(base, "x")
		if _, _, err := f.prepare(dir, c.branch); !errors.Is(err, gitops.ErrPathRefused) {
			t.Fatalf("%s（%q）的 err = %v，期望 ErrPathRefused", c.name, c.branch, err)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("%s（%q）被拒绝后仍然建了目录", c.name, c.branch)
		}
		if after := f.heads(); len(after) != len(before) {
			t.Fatalf("%s（%q）被拒绝后仍然留下了分支: %v", c.name, c.branch, after)
		}
	}

	// 允许的那一类（本服务自己按 task/assignment/run 拼出来的形状）照样通过。
	if _, _, err := f.prepare(filepath.Join(base, "ok"), "task/1a2b3c4d/9z8y7x6w/run-1"); err != nil {
		t.Fatalf("合法分支被拒绝: %v", err)
	}
}

// TestPrepareWorktreeRefusesAPathOverlappingTheRepository 报告路径保护的两个方向：
// 工作树不能落在主副本或它所在的仓库里面，反过来那个目录也不能把主副本包进去。
// 两个方向都会让「主副本有没有被改动」再也没法用它自己的 status 回答。
func TestPrepareWorktreeRefusesAPathOverlappingTheRepository(t *testing.T) {
	// 方向一：工作树在主副本里面。
	f := newFixture(t)
	inside := filepath.Join(f.repo, ".luwu", "worktrees", "run-1")
	if err := os.MkdirAll(filepath.Dir(inside), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if _, _, err := f.prepare(inside, "task/t1/a1/run1"); !errors.Is(err, gitops.ErrPathRefused) {
		t.Fatalf("主副本内路径的 err = %v，期望 ErrPathRefused", err)
	}
	if _, err := os.Stat(inside); !os.IsNotExist(err) {
		t.Fatal("主副本里被建了工作树")
	}

	// 方向二：那个目录会把主副本包进去（主副本在更深一层）。
	deep := newFixtureAt(t, filepath.Join("projects", "backend"))
	outer := filepath.Join(deep.root, "projects")
	if _, _, err := deep.prepare(outer, "task/t1/a1/run1"); !errors.Is(err, gitops.ErrPathRefused) {
		t.Fatalf("包住主副本的路径 err = %v，期望 ErrPathRefused", err)
	}
	if _, err := os.Stat(outer); err != nil {
		t.Fatalf("已有目录被删掉了: %v", err)
	}
	// 同一个仓库里、但不在绑定的子目录下的位置同样被拒绝：那是仓库的工作区。
	inClone := filepath.Join(deep.repo, "sub", "run-1")
	if _, _, err := deep.prepare(inClone, "task/t1/a1/run1"); !errors.Is(err, gitops.ErrPathRefused) {
		t.Fatalf("仓库工作区内的路径 err = %v，期望 ErrPathRefused", err)
	}
}

// TestInspectMainCoversTheWholeCloneNotJustTheBoundDirectory 报告「主副本」是整份克隆：
// 绑定指向的可能是克隆里的一个目录，而克隆里别处的未提交改动同样是主副本的改动，
// 落在那里的工作树也同样是落在这个仓库的工作区里面。
func TestInspectMainCoversTheWholeCloneNotJustTheBoundDirectory(t *testing.T) {
	f := newFixtureAt(t, filepath.Join("projects", "backend"))
	f.write("sub/keep.txt", "子目录里的文件\n")
	f.git("add", "sub/keep.txt")
	f.git("commit", "-m", "加一个子目录")
	f.head = strings.TrimSpace(f.git("rev-parse", "HEAD"))

	bound := filepath.Join(f.repo, "sub")
	clean, err := gitops.InspectMain(f.ctx, f.run, bound)
	if err != nil {
		t.Fatalf("inspect sub: %v", err)
	}
	if clean.Dirty {
		t.Fatalf("干净的主副本被报脏: %v", clean.DirtyEntries)
	}
	// 顶层是克隆的根，不是绑定的那个目录：路径规则要用它判断什么在仓库里面。
	top, terr := filepath.EvalSymlinks(f.repo)
	if terr != nil {
		t.Fatalf("resolve: %v", terr)
	}
	if clean.TopLevel != top {
		t.Fatalf("顶层 = %s，期望 %s", clean.TopLevel, top)
	}

	// 改动落在绑定目录之外：它仍然是主副本的改动。
	f.write("outside.txt", "绑定目录之外的未提交文件\n")
	dirty, err := gitops.InspectMain(f.ctx, f.run, bound)
	if err != nil {
		t.Fatalf("inspect sub again: %v", err)
	}
	if !dirty.Dirty || len(dirty.DirtyEntries) != 1 {
		t.Fatalf("绑定目录之外的改动没有被观测到: %+v", dirty)
	}
	if !strings.Contains(dirty.DirtyEntries[0], "outside.txt") {
		t.Fatalf("观测到的条目 = %v，期望指向 outside.txt", dirty.DirtyEntries)
	}

	// 绑定的只是克隆里的一个目录：克隆里别处的工作树仍然落在仓库的工作区里，
	// 会在仓库自己的 status 里出现，所以按仓库的顶层拒绝。
	inClone := filepath.Join(f.repo, "elsewhere", "run-1")
	if _, _, err := f.prepareFrom(bound, inClone, "task/t1/a1/run1"); !errors.Is(err, gitops.ErrPathRefused) {
		t.Fatalf("绑定目录之外的仓库内路径 err = %v，期望 ErrPathRefused", err)
	}
	if _, err := os.Stat(inClone); !os.IsNotExist(err) {
		t.Fatal("仓库工作区里被建了工作树")
	}
	// 克隆之外、允许根之内的位置照常可以。
	outside := filepath.Join(f.root, "worktrees", "run-1")
	if err := os.MkdirAll(filepath.Dir(outside), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if _, _, err := f.prepareFrom(bound, outside, "task/t1/a1/run1"); err != nil {
		t.Fatalf("克隆之外的准备失败: %v", err)
	}
}

// TestVerifyWorktreeNoticesOneMoreUncommittedFile 报告未提交内容的指纹：
// 主副本本来就有未提交改动时，「还是脏的」不等于「什么都没变」——多出来的那条
// 未提交条目会让旧的结论作废。
func TestVerifyWorktreeNoticesOneMoreUncommittedFile(t *testing.T) {
	f := newFixture(t)
	f.write("main-only.txt", "主副本已有的未提交改动\n")
	worktree := filepath.Join(f.root, "worktrees", "run-1")
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	prepared, _, err := f.prepare(worktree, "task/t1/a1/run1")
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if len(prepared.MainDirtyEntries) != 1 {
		t.Fatalf("准备时没有记下主副本的未提交条目: %v", prepared.MainDirtyEntries)
	}
	want := gitops.Prepared{
		Branch: "task/t1/a1/run1", CanonicalPath: prepared.CanonicalPath, HeadOID: f.head,
		MainHeadOID: prepared.MainHeadOID, MainDirty: prepared.MainDirty,
		MainDirtyEntries: prepared.MainDirtyEntries,
	}
	if err := gitops.VerifyWorktree(f.ctx, f.run, f.repo, want, nil, nil); err != nil {
		t.Fatalf("verify: %v", err)
	}

	// 主副本仍然「是脏的」，但条目变了：旧结论作废，现场保留。
	f.write("second.txt", "准备之后多出来的未提交文件\n")
	var evidence []string
	err = gitops.VerifyWorktree(f.ctx, f.run, f.repo, want, nil, &evidence)
	if !errors.Is(err, gitops.ErrVerificationFailed) {
		t.Fatalf("err = %v，期望 ErrVerificationFailed", err)
	}
	if !strings.Contains(strings.Join(evidence, ";"), "main_dirty_entries_changed=") {
		t.Fatalf("证据里没有记下条目变化: %v", evidence)
	}
	if _, err := os.Stat(worktree); err != nil {
		t.Fatalf("核对失败后现场被删除: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.repo, "second.txt")); err != nil {
		t.Fatalf("主副本的未提交文件被删掉了: %v", err)
	}
}

// TestRetryNeverReusesABranchOrADirectory 报告重试规则：
// 同一个分支名不会被第二次用上，已有目录不会被接管，前一次现场原样留着，
// 换了分支与目录的新一次照常成功。
func TestRetryNeverReusesABranchOrADirectory(t *testing.T) {
	f := newFixture(t)
	first := filepath.Join(f.root, "worktrees", "run-1")
	second := filepath.Join(f.root, "worktrees", "run-2")
	if err := os.MkdirAll(filepath.Dir(second), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if _, _, err := f.prepare(first, "task/t1/a1/run-1"); err != nil {
		t.Fatalf("prepare first: %v", err)
	}

	// 同一个分支名换一个目录：拒绝，且不留下第二个目录。
	if _, _, err := f.prepare(second, "task/t1/a1/run-1"); !errors.Is(err, gitops.ErrBranchTaken) {
		t.Fatalf("重复分支名的 err = %v，期望 ErrBranchTaken", err)
	}
	if _, err := os.Stat(second); !os.IsNotExist(err) {
		t.Fatal("被拒绝的重试仍然建了目录")
	}

	// 同一个目录换一个分支名：目录已有内容，拒绝，也不动里面的东西。
	if _, _, err := f.prepare(first, "task/t1/a1/run-2"); !errors.Is(err, gitops.ErrPathRefused) {
		t.Fatalf("已有目录的 err = %v，期望 ErrPathRefused", err)
	}

	// 前一次现场原样留着：分支还是那个，文件还在。
	if _, err := os.Stat(filepath.Join(first, "README.md")); err != nil {
		t.Fatalf("第一次的现场被改动了: %v", err)
	}
	status, err := gitops.CheckResidualWrites(f.ctx, f.run, first, time.Now())
	if err != nil {
		t.Fatalf("residual writes: %v", err)
	}
	if status.Dirty || status.Branch != "task/t1/a1/run-1" {
		t.Fatalf("第一次的现场变了: %+v", status)
	}

	// 新的一次：新的分支 + 新的目录，成功。
	third := filepath.Join(f.root, "worktrees", "run-3")
	if _, _, err := f.prepare(third, "task/t1/a1/run-3"); err != nil {
		t.Fatalf("prepare third: %v", err)
	}
	// 三次尝试的分支各自独立，主副本仍在 main。
	branches := 0
	for _, line := range strings.Split(f.git("worktree", "list", "--porcelain"), "\n") {
		if strings.HasPrefix(line, "branch refs/heads/task/t1/a1/") {
			branches++
		}
	}
	if branches != 2 {
		t.Fatalf("工作树分支数 = %d，期望 2", branches)
	}
	if branch := strings.TrimSpace(f.git("rev-parse", "--abbrev-ref", "HEAD")); branch != "main" {
		t.Fatalf("主副本分支 = %s，期望 main", branch)
	}
}
