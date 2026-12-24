package gitops_test

import (
	"context"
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

func newFixture(t *testing.T) *fixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("git is not available on this machine: %v", err)
	}
	root := t.TempDir()
	repo := filepath.Join(root, "backend")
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
	cmd := exec.Command("git", args...)
	cmd.Dir = f.repo
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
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
	return gitops.PrepareWorktree(f.ctx, f.run, gitops.PrepareRequest{
		NodeOS: "linux", AllowedRoot: f.root, MainPath: f.repo,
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
