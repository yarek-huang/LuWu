package gitops_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/gitops"
)

// newFixtureAtRoot 在指定根目录里建夹具：用于构造“允许根本身路径里带 .luwu”
// 这类布局（newFixture 的根固定是 t.TempDir()，做不出这种祖先）。
func newFixtureAtRoot(t *testing.T, root string) *fixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("git is not available on this machine: %v", err)
	}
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

// prepareCleanupWorktree 在允许根的 .luwu 工作树容器里建一棵尝试工作树，
// 返回它的路径与准备结论。
func (f *fixture) prepareCleanupWorktree(name, branch string) (string, gitops.Prepared) {
	f.t.Helper()
	worktree := filepath.Join(f.root, gitops.WorktreeContainer, "worktrees", name)
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		f.t.Fatalf("mkdir: %v", err)
	}
	prepared, _, err := f.prepare(worktree, branch)
	if err != nil {
		f.t.Fatalf("prepare %s: %v", name, err)
	}
	return worktree, prepared
}

// cleanupReq 是一次按准备结论拼出来的清理请求。
func (f *fixture) cleanupReq(worktree string, prepared gitops.Prepared) gitops.CleanupRequest {
	return gitops.CleanupRequest{
		NodeOS: "linux", AllowedRoot: f.root, MainPath: f.repo,
		WorktreePath: worktree, Branch: prepared.Branch,
		BaselineOID: f.head, BaselineAlgorithm: "sha1",
	}
}

func (f *fixture) branchExists(branch string) bool {
	f.t.Helper()
	for _, ref := range f.heads() {
		if ref == "refs/heads/"+branch {
			return true
		}
	}
	return false
}

func (f *fixture) worktreeListed(path string) bool {
	f.t.Helper()
	return strings.Contains(f.git("worktree", "list", "--porcelain"), "worktree "+path)
}

// TestCleanupWorktreeRemovesACleanWorktreeAndItsEmptyBranch：没有新提交的工作树清理
// 之后目录不在、分支删除、主副本原样；结果字段说清做了什么。
func TestCleanupWorktreeRemovesACleanWorktreeAndItsEmptyBranch(t *testing.T) {
	f := newFixture(t)
	worktree, prepared := f.prepareCleanupWorktree("run-1", "task/t1/a1/run-1")

	res, evidence, err := gitops.CleanupWorktree(f.ctx, f.run, f.cleanupReq(worktree, prepared))
	if err != nil {
		t.Fatalf("cleanup: %v (evidence=%v)", err, evidence)
	}
	if !res.Removed || res.AlreadyAbsent || !res.BranchDeleted {
		t.Fatalf("结果 = %+v，期望已移除并删除空分支", res)
	}
	if res.CanonicalPath != prepared.CanonicalPath || res.Branch != prepared.Branch || res.HeadOID != f.head {
		t.Fatalf("结果没有说清清理的是哪一棵: %+v", res)
	}
	if _, err := os.Lstat(worktree); !os.IsNotExist(err) {
		t.Fatalf("工作树目录还在: %v", err)
	}
	if f.branchExists("task/t1/a1/run-1") {
		t.Fatal("空分支没有被删除")
	}
	if f.worktreeListed(prepared.CanonicalPath) {
		t.Fatal("清理之后 worktree 登记还在")
	}
	// 主副本一动不动。
	after, err := gitops.InspectMain(f.ctx, f.run, f.repo)
	if err != nil {
		t.Fatalf("inspect main: %v", err)
	}
	if after.HeadOID != f.head || after.Branch != "main" || after.Dirty {
		t.Fatalf("主副本被清理改动了: %+v", after)
	}
	if _, err := os.Stat(filepath.Join(f.repo, "README.md")); err != nil {
		t.Fatalf("主副本的文件被删了: %v", err)
	}
}

// TestCleanupWorktreeKeepsTheBranchWhenTheAttemptCommitted：尝试产生了新提交时，
// 目录照样清理，但分支引用保留——已登记为交付的提交不能被 git gc 回收。
func TestCleanupWorktreeKeepsTheBranchWhenTheAttemptCommitted(t *testing.T) {
	f := newFixture(t)
	worktree, prepared := f.prepareCleanupWorktree("run-1", "task/t1/a1/run-1")

	// 在工作树里产生一个新提交（共享主副本的提交身份配置）。
	if err := os.WriteFile(filepath.Join(worktree, "delivery.txt"), []byte("交付\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	f.gitIn(worktree, "add", "delivery.txt")
	f.gitIn(worktree, "commit", "-m", "交付的提交")
	committed := strings.TrimSpace(f.gitIn(worktree, "rev-parse", "HEAD"))
	if committed == f.head {
		t.Fatal("工作树里没有产生新提交")
	}

	res, evidence, err := gitops.CleanupWorktree(f.ctx, f.run, f.cleanupReq(worktree, prepared))
	if err != nil {
		t.Fatalf("cleanup: %v (evidence=%v)", err, evidence)
	}
	if !res.Removed || res.AlreadyAbsent {
		t.Fatalf("结果 = %+v，期望已移除", res)
	}
	if res.BranchDeleted {
		t.Fatalf("产生了新提交却删除了分支: %+v", res)
	}
	if res.HeadOID != committed {
		t.Fatalf("HeadOID = %s，期望新提交 %s", res.HeadOID, committed)
	}
	if _, err := os.Lstat(worktree); !os.IsNotExist(err) {
		t.Fatalf("工作树目录还在: %v", err)
	}
	if !f.branchExists("task/t1/a1/run-1") {
		t.Fatal("有交付提交的分支被删除了")
	}
	if got := strings.TrimSpace(f.git("rev-parse", "refs/heads/task/t1/a1/run-1")); got != committed {
		t.Fatalf("保留的分支 = %s，期望 %s", got, committed)
	}
}

// TestCleanupWorktreeKeepsTheBranchWithoutABaseline：没给基线就无从证明没有新提交，
// 分支保留。
func TestCleanupWorktreeKeepsTheBranchWithoutABaseline(t *testing.T) {
	f := newFixture(t)
	worktree, prepared := f.prepareCleanupWorktree("run-1", "task/t1/a1/run-1")
	req := f.cleanupReq(worktree, prepared)
	req.BaselineOID = ""
	req.BaselineAlgorithm = ""

	res, evidence, err := gitops.CleanupWorktree(f.ctx, f.run, req)
	if err != nil {
		t.Fatalf("cleanup: %v (evidence=%v)", err, evidence)
	}
	if !res.Removed || res.BranchDeleted {
		t.Fatalf("结果 = %+v，期望移除但不删分支", res)
	}
	if !f.branchExists("task/t1/a1/run-1") {
		t.Fatal("没有基线时分支被删除了")
	}
}

// TestCleanupWorktreeRefusesADirtyWorktreeAndKeepsTheScene：有未提交、已暂存或未跟踪
// 的内容时以 ErrWorktreeDirty 拒绝，现场原样保留，分支也不动。
func TestCleanupWorktreeRefusesADirtyWorktreeAndKeepsTheScene(t *testing.T) {
	cases := []struct {
		name  string
		dirty func(f *fixture, worktree string)
	}{
		{"未跟踪文件", func(f *fixture, worktree string) {
			if err := os.WriteFile(filepath.Join(worktree, "wip.txt"), []byte("还没提交\n"), 0o644); err != nil {
				f.t.Fatalf("write: %v", err)
			}
		}},
		{"已暂存的文件", func(f *fixture, worktree string) {
			if err := os.WriteFile(filepath.Join(worktree, "staged.txt"), []byte("暂存\n"), 0o644); err != nil {
				f.t.Fatalf("write: %v", err)
			}
			f.gitIn(worktree, "add", "staged.txt")
		}},
		{"已修改的跟踪文件", func(f *fixture, worktree string) {
			if err := os.WriteFile(filepath.Join(worktree, "README.md"), []byte("改过了\n"), 0o644); err != nil {
				f.t.Fatalf("write: %v", err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			worktree, prepared := f.prepareCleanupWorktree("run-1", "task/t1/a1/run-1")
			tc.dirty(f, worktree)

			res, evidence, err := gitops.CleanupWorktree(f.ctx, f.run, f.cleanupReq(worktree, prepared))
			if !errors.Is(err, gitops.ErrWorktreeDirty) {
				t.Fatalf("err = %v，期望 ErrWorktreeDirty (evidence=%v)", err, evidence)
			}
			if res.Removed || res.BranchDeleted {
				t.Fatalf("被拒绝的清理给出了结论: %+v", res)
			}
			if _, serr := os.Stat(worktree); serr != nil {
				t.Fatalf("脏现场的目录被删了: %v", serr)
			}
			if !f.branchExists("task/t1/a1/run-1") {
				t.Fatal("脏现场的分支被删了")
			}
			if !f.worktreeListed(prepared.CanonicalPath) {
				t.Fatal("脏现场的 worktree 登记被移除了")
			}
			// 再读一次：脏内容还在，没有被清掉。
			status, serr := gitops.CheckResidualWrites(f.ctx, f.run, worktree, time.Now())
			if serr != nil || !status.Dirty {
				t.Fatalf("脏内容被清理了: %+v (%v)", status, serr)
			}
		})
	}
}

// TestCleanupWorktreeRefusesADirectoryOutsideTheWorktreeContainer：不含 .luwu 的目录
// 一律拒绝——包括主副本自己、允许根、以及根里别的目录——从根源杜绝误删。
func TestCleanupWorktreeRefusesADirectoryOutsideTheWorktreeContainer(t *testing.T) {
	f := newFixture(t)
	worktree, prepared := f.prepareCleanupWorktree("run-1", "task/t1/a1/run-1")

	// 根里一个普通目录，不是工作树。
	plain := filepath.Join(f.root, "plain")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(plain, "keep.txt"), []byte("留着\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	cases := []struct {
		name     string
		path     string
		wantCode string
	}{
		{"普通目录不含 .luwu", plain, "not-in-worktree-container"},
		{"主副本自己", f.repo, "overlaps-main-copy"},
		{"允许根自己", f.root, "allowed-root-itself"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := f.cleanupReq(worktree, prepared)
			req.WorktreePath = tc.path
			_, evidence, err := gitops.CleanupWorktree(f.ctx, f.run, req)
			if !errors.Is(err, gitops.ErrPathRefused) {
				t.Fatalf("err = %v，期望 ErrPathRefused (evidence=%v)", err, evidence)
			}
			if code := gitops.ProblemCode(err); code != tc.wantCode {
				t.Fatalf("原因码 = %q，期望 %q", code, tc.wantCode)
			}
		})
	}
	// 主副本与普通目录都原封不动，工作树也没有被顺手删掉。
	if _, err := os.Stat(filepath.Join(f.repo, "README.md")); err != nil {
		t.Fatalf("主副本被删了: %v", err)
	}
	if body, err := os.ReadFile(filepath.Join(plain, "keep.txt")); err != nil || string(body) != "留着\n" {
		t.Fatalf("普通目录被改动了: %v %q", err, body)
	}
	if _, err := os.Stat(worktree); err != nil {
		t.Fatalf("被拒绝的请求删掉了别的工作树: %v", err)
	}
}

// TestCleanupWorktreeRefusesAPathOutsideTheAllowedRootOrOverlapping：根外路径、与主
// 副本或仓库重叠的路径都在动磁盘之前拒绝。
func TestCleanupWorktreeRefusesAPathOutsideTheAllowedRootOrOverlapping(t *testing.T) {
	f := newFixture(t)
	worktree, prepared := f.prepareCleanupWorktree("run-1", "task/t1/a1/run-1")
	outside := t.TempDir()
	// 根外也造一个带 .luwu 组件的目录：只有 .luwu 不足以放行。
	outsideWt := filepath.Join(outside, ".luwu", "run-1")
	if err := os.MkdirAll(outsideWt, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	cases := []struct {
		name     string
		path     string
		wantCode string
	}{
		{"根外路径", outsideWt, "outside-allowed-root"},
		{"主副本里面的 .luwu 路径", filepath.Join(f.repo, ".luwu", "worktrees", "run-1"), "overlaps-main-copy"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := f.cleanupReq(worktree, prepared)
			req.WorktreePath = tc.path
			_, evidence, err := gitops.CleanupWorktree(f.ctx, f.run, req)
			if !errors.Is(err, gitops.ErrPathRefused) {
				t.Fatalf("err = %v，期望 ErrPathRefused (evidence=%v)", err, evidence)
			}
			if code := gitops.ProblemCode(err); code != tc.wantCode {
				t.Fatalf("原因码 = %q，期望 %q", code, tc.wantCode)
			}
		})
	}
	if _, err := os.Stat(outsideWt); err != nil {
		t.Fatalf("根外目录被删了: %v", err)
	}

	// 绑定的只是克隆里的一个目录：仓库里别处的 .luwu 路径仍然与仓库重叠，拒绝。
	deep := newFixtureAt(t, filepath.Join("projects", "backend"))
	deep.write("sub/keep.txt", "子目录里的文件\n")
	deep.git("add", "sub/keep.txt")
	deep.git("commit", "-m", "加一个子目录")
	deep.head = strings.TrimSpace(deep.git("rev-parse", "HEAD"))
	deepWt := filepath.Join(deep.root, gitops.WorktreeContainer, "worktrees", "run-1")
	if err := os.MkdirAll(filepath.Dir(deepWt), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	deepPrepared, _, derr := deep.prepareFrom(filepath.Join(deep.repo, "sub"), deepWt, "task/t1/a1/run-1")
	if derr != nil {
		t.Fatalf("prepare deep: %v", derr)
	}
	inClone := filepath.Join(deep.repo, "elsewhere", ".luwu", "run-1")
	req := gitops.CleanupRequest{
		NodeOS: "linux", AllowedRoot: deep.root, MainPath: filepath.Join(deep.repo, "sub"),
		WorktreePath: inClone, Branch: deepPrepared.Branch, BaselineOID: deep.head, BaselineAlgorithm: "sha1",
	}
	_, _, err := gitops.CleanupWorktree(deep.ctx, deep.run, req)
	if !errors.Is(err, gitops.ErrPathRefused) {
		t.Fatalf("err = %v，期望 ErrPathRefused", err)
	}
	if code := gitops.ProblemCode(err); code != "overlaps-repository" {
		t.Fatalf("原因码 = %q，期望 overlaps-repository", code)
	}
}

// TestCleanupWorktreeRequiresContainerUnderTheRoot：.luwu 必须是相对于允许根的
// 容器子目录——允许根自己的祖先碰巧叫 .luwu 不算数，.luwu 容器目录本身也不许删。
func TestCleanupWorktreeRequiresContainerUnderTheRoot(t *testing.T) {
	base := t.TempDir()
	// 允许根的祖先路径里带一个 .luwu：旧判据（整条绝对路径含 .luwu）会误放行。
	root := filepath.Join(base, gitops.WorktreeContainer, "allowed")
	f := newFixtureAtRoot(t, root)
	worktree, prepared := f.prepareCleanupWorktree("run-1", "task/t1/a1/run-1")

	plain := filepath.Join(f.root, "plain")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(plain, "keep.txt"), []byte("留着\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	container := filepath.Join(f.root, gitops.WorktreeContainer)

	cases := []struct {
		name string
		path string
	}{
		{"根祖先带 .luwu 但不在根下 .luwu 容器里", plain},
		{".luwu 容器目录本身", container},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := f.cleanupReq(worktree, prepared)
			req.WorktreePath = tc.path
			_, evidence, err := gitops.CleanupWorktree(f.ctx, f.run, req)
			if !errors.Is(err, gitops.ErrPathRefused) {
				t.Fatalf("err = %v，期望 ErrPathRefused (evidence=%v)", err, evidence)
			}
			if code := gitops.ProblemCode(err); code != "not-in-worktree-container" {
				t.Fatalf("原因码 = %q，期望 not-in-worktree-container", code)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(plain, "keep.txt")); err != nil {
		t.Fatalf("普通目录被删了: %v", err)
	}
	if _, err := os.Stat(worktree); err != nil {
		t.Fatalf("被拒绝的请求删掉了容器里的工作树: %v", err)
	}
	if _, err := os.Stat(container); err != nil {
		t.Fatalf(".luwu 容器目录被删了: %v", err)
	}
}

// TestCleanupWorktreeRefusesADetachedHead：detached HEAD 读不出分支名，无法证明
// 它站在请求的分支上，与核验一样以 ErrVerificationFailed 拒绝，现场保留。
func TestCleanupWorktreeRefusesADetachedHead(t *testing.T) {
	f := newFixture(t)
	worktree, prepared := f.prepareCleanupWorktree("run-1", "task/t1/a1/run-1")
	f.gitIn(worktree, "checkout", "--detach", "HEAD")

	_, evidence, err := gitops.CleanupWorktree(f.ctx, f.run, f.cleanupReq(worktree, prepared))
	if !errors.Is(err, gitops.ErrVerificationFailed) {
		t.Fatalf("err = %v，期望 ErrVerificationFailed (evidence=%v)", err, evidence)
	}
	if !strings.Contains(strings.Join(evidence, ";"), "worktree_branch_unresolved=true") {
		t.Fatalf("证据里没有记下分支读不出: %v", evidence)
	}
	if _, serr := os.Stat(worktree); serr != nil {
		t.Fatalf("detached HEAD 的现场被删了: %v", serr)
	}
	if !f.branchExists("task/t1/a1/run-1") {
		t.Fatal("detached HEAD 的分支被删了")
	}
}

// TestCleanupWorktreeRefusesASymlink：工作树路径本身是一条符号链接时拒绝，不跟随它。
func TestCleanupWorktreeRefusesASymlink(t *testing.T) {
	f := newFixture(t)
	worktree, prepared := f.prepareCleanupWorktree("run-1", "task/t1/a1/run-1")
	link := filepath.Join(f.root, gitops.WorktreeContainer, "worktrees", "link-1")
	if err := os.Symlink(worktree, link); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}

	req := f.cleanupReq(worktree, prepared)
	req.WorktreePath = link
	_, evidence, err := gitops.CleanupWorktree(f.ctx, f.run, req)
	if !errors.Is(err, gitops.ErrPathRefused) {
		t.Fatalf("err = %v，期望 ErrPathRefused (evidence=%v)", err, evidence)
	}
	if code := gitops.ProblemCode(err); code != "worktree-is-symlink" {
		t.Fatalf("原因码 = %q，期望 worktree-is-symlink", code)
	}
	// 链接与它指向的工作树都原样留着。
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("链接被删了: %v", err)
	}
	if _, err := os.Stat(filepath.Join(worktree, "README.md")); err != nil {
		t.Fatalf("链接指向的工作树被删了: %v", err)
	}
}

// TestCleanupWorktreeRefusesAnotherRepositoryOrAnotherBranch：归属对不上（别的仓库的
// 工作树，或站在别的分支上）时以 ErrVerificationFailed 拒绝，现场保留。
func TestCleanupWorktreeRefusesAnotherRepositoryOrAnotherBranch(t *testing.T) {
	f := newFixture(t)
	worktree, prepared := f.prepareCleanupWorktree("run-1", "task/t1/a1/run-1")

	t.Run("另一个仓库的工作树", func(t *testing.T) {
		// 同一个允许根里的第二个仓库，在 .luwu 里建它的工作树。
		other := filepath.Join(f.root, "other-repo")
		if err := os.MkdirAll(other, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		f.gitIn(other, "init", "--initial-branch=main")
		f.gitIn(other, "config", "user.email", "test@example.invalid")
		f.gitIn(other, "config", "user.name", "LuWu Test")
		if err := os.WriteFile(filepath.Join(other, "other.txt"), []byte("别的仓库\n"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		f.gitIn(other, "add", "other.txt")
		f.gitIn(other, "commit", "-m", "别的仓库的提交")
		otherHead := strings.TrimSpace(f.gitIn(other, "rev-parse", "HEAD"))
		otherWt := filepath.Join(f.root, gitops.WorktreeContainer, "worktrees", "other-run")
		f.gitIn(other, "worktree", "add", "--no-track", "-b", "task/t9/a9/run-9", otherWt, otherHead)

		// 用第一个仓库的主副本去清理：common dir 对不上。
		req := f.cleanupReq(otherWt, prepared)
		req.Branch = "task/t9/a9/run-9"
		req.BaselineOID = otherHead
		_, evidence, err := gitops.CleanupWorktree(f.ctx, f.run, req)
		if !errors.Is(err, gitops.ErrVerificationFailed) {
			t.Fatalf("err = %v，期望 ErrVerificationFailed (evidence=%v)", err, evidence)
		}
		if _, serr := os.Stat(filepath.Join(otherWt, "other.txt")); serr != nil {
			t.Fatalf("别的仓库的工作树被删了: %v", serr)
		}
		if !strings.Contains(strings.Join(evidence, ";"), "worktree_common_dir=") {
			t.Fatalf("证据里没有记下 common dir 不一致: %v", evidence)
		}
	})

	t.Run("站在别的分支上", func(t *testing.T) {
		req := f.cleanupReq(worktree, prepared)
		req.Branch = "task/t1/a1/other"
		_, evidence, err := gitops.CleanupWorktree(f.ctx, f.run, req)
		if !errors.Is(err, gitops.ErrVerificationFailed) {
			t.Fatalf("err = %v，期望 ErrVerificationFailed (evidence=%v)", err, evidence)
		}
		if _, serr := os.Stat(worktree); serr != nil {
			t.Fatalf("现场被删了: %v", serr)
		}
		if !f.branchExists("task/t1/a1/run-1") {
			t.Fatal("分支被删了")
		}
	})

	t.Run("不是 git 目录", func(t *testing.T) {
		plain := filepath.Join(f.root, gitops.WorktreeContainer, "worktrees", "not-a-repo")
		if err := os.MkdirAll(plain, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		req := f.cleanupReq(worktree, prepared)
		req.WorktreePath = plain
		_, _, err := gitops.CleanupWorktree(f.ctx, f.run, req)
		if !errors.Is(err, gitops.ErrVerificationFailed) {
			t.Fatalf("err = %v，期望 ErrVerificationFailed", err)
		}
		if _, serr := os.Stat(plain); serr != nil {
			t.Fatalf("不是仓库的目录被删了: %v", serr)
		}
	})
}

// TestCleanupWorktreeIsIdempotentWhenAlreadyAbsent：目录已经不在时做一次 prune 并幂等
// 返回 Removed + AlreadyAbsent；第二次清理给出同样的答案。
func TestCleanupWorktreeIsIdempotentWhenAlreadyAbsent(t *testing.T) {
	f := newFixture(t)
	worktree, prepared := f.prepareCleanupWorktree("run-1", "task/t1/a1/run-1")
	// 手工删掉目录，留下 .git/worktrees 里的陈旧登记。
	if err := os.RemoveAll(worktree); err != nil {
		t.Fatalf("removeall: %v", err)
	}
	if !f.worktreeListed(prepared.CanonicalPath) {
		t.Fatal("手工删除后登记应当还在（否则这条用例测不到 prune）")
	}

	for i := 0; i < 2; i++ {
		res, evidence, err := gitops.CleanupWorktree(f.ctx, f.run, f.cleanupReq(worktree, prepared))
		if err != nil {
			t.Fatalf("第 %d 次 cleanup: %v (evidence=%v)", i+1, err, evidence)
		}
		if !res.Removed || !res.AlreadyAbsent || res.BranchDeleted {
			t.Fatalf("第 %d 次结果 = %+v，期望 Removed+AlreadyAbsent", i+1, res)
		}
		if res.CanonicalPath != prepared.CanonicalPath || res.Branch != prepared.Branch {
			t.Fatalf("第 %d 次结果没有说清目录与分支: %+v", i+1, res)
		}
		if f.worktreeListed(prepared.CanonicalPath) {
			t.Fatalf("第 %d 次之后 worktree 登记还在", i+1)
		}
	}
	// 分支没有被"已经不在"的清理顺手删掉。
	if !f.branchExists("task/t1/a1/run-1") {
		t.Fatal("已经不在的清理删掉了分支")
	}
}

// TestCleanupWorktreeRefusesIncompleteRequests：缺字段、坏分支名、根外的主副本都在
// 动磁盘之前拒绝。
func TestCleanupWorktreeRefusesIncompleteRequests(t *testing.T) {
	f := newFixture(t)
	worktree, prepared := f.prepareCleanupWorktree("run-1", "task/t1/a1/run-1")
	good := f.cleanupReq(worktree, prepared)
	outsideRepo := newFixture(t) // 另一个夹具：它的主副本在另一个允许根里

	cases := []struct {
		name string
		req  gitops.CleanupRequest
	}{
		{"没有主副本", func() gitops.CleanupRequest { r := good; r.MainPath = " "; return r }()},
		{"没有允许根", func() gitops.CleanupRequest { r := good; r.AllowedRoot = ""; return r }()},
		{"没有工作树目录", func() gitops.CleanupRequest { r := good; r.WorktreePath = ""; return r }()},
		{"没有分支", func() gitops.CleanupRequest { r := good; r.Branch = ""; return r }()},
		{"坏分支名", func() gitops.CleanupRequest { r := good; r.Branch = "--force"; return r }()},
		{"带点段的分支名", func() gitops.CleanupRequest { r := good; r.Branch = "task//run"; return r }()},
		{"主副本在允许根之外", func() gitops.CleanupRequest {
			r := good
			r.MainPath = outsideRepo.repo
			return r
		}()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := gitops.CleanupWorktree(f.ctx, f.run, tc.req)
			if !errors.Is(err, gitops.ErrPathRefused) {
				t.Fatalf("err = %v，期望 ErrPathRefused", err)
			}
		})
	}
	if _, err := os.Stat(worktree); err != nil {
		t.Fatalf("被拒绝的请求删掉了工作树: %v", err)
	}
}

// recordingRunner 记下每一条 git 命令的 argv，再交给真实的执行器。
type recordingRunner struct {
	inner gitops.Runner
	mu    sync.Mutex
	calls [][]string
}

func (r *recordingRunner) Run(ctx context.Context, dir string, argv []string) (gitops.Result, error) {
	r.mu.Lock()
	r.calls = append(r.calls, append([]string(nil), argv...))
	r.mu.Unlock()
	return r.inner.Run(ctx, dir, argv)
}

// TestCleanupWorktreeNeverPassesForce：清理用的 argv 是写死的，永远不带 --force；
// 分支只用 -d 删除，从不 -D。
func TestCleanupWorktreeNeverPassesForce(t *testing.T) {
	f := newFixture(t)
	rec := &recordingRunner{inner: gitops.Executor{}}
	worktree := filepath.Join(f.root, gitops.WorktreeContainer, "worktrees", "run-1")
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	prepared, _, err := gitops.PrepareWorktree(f.ctx, rec, gitops.PrepareRequest{
		NodeOS: "linux", AllowedRoot: f.root, MainPath: f.repo,
		WorktreePath: worktree, Branch: "task/t1/a1/run-1",
		BaselineOID: f.head, BaselineAlgorithm: "sha1",
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	rec.calls = nil

	res, evidence, err := gitops.CleanupWorktree(f.ctx, rec, f.cleanupReq(worktree, prepared))
	if err != nil {
		t.Fatalf("cleanup: %v (evidence=%v)", err, evidence)
	}
	if !res.Removed || !res.BranchDeleted {
		t.Fatalf("结果 = %+v", res)
	}
	var sawRemove, sawBranchDelete bool
	for _, argv := range rec.calls {
		for _, a := range argv {
			if a == "--force" || a == "-f" || a == "-D" {
				t.Fatalf("清理命令带了强制参数: %v", argv)
			}
		}
		if len(argv) >= 2 && argv[0] == "worktree" && argv[1] == "remove" {
			sawRemove = true
		}
		if len(argv) >= 2 && argv[0] == "branch" && argv[1] == "-d" {
			sawBranchDelete = true
		}
	}
	if !sawRemove || !sawBranchDelete {
		t.Fatalf("没有看到预期的工作树移除与分支删除命令: %v", rec.calls)
	}
}

// TestResidualWritesReportTheHeadSubject：残留检查顺带记下 HEAD 的提交标题；
// 读不到标题不影响 Checked。
func TestResidualWritesReportTheHeadSubject(t *testing.T) {
	f := newFixture(t)
	worktree, _ := f.prepareCleanupWorktree("run-1", "task/t1/a1/run-1")

	status, err := gitops.CheckResidualWrites(f.ctx, f.run, worktree, time.Now())
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if !status.Checked || status.HeadSubject != "初始提交" {
		t.Fatalf("HeadSubject = %q，期望 初始提交（status=%+v）", status.HeadSubject, status)
	}

	// 工作树里提交一个新标题之后，标题跟着 HEAD 走。
	if err := os.WriteFile(filepath.Join(worktree, "next.txt"), []byte("下一行\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	f.gitIn(worktree, "add", "next.txt")
	f.gitIn(worktree, "commit", "-m", "第二个提交的标题")
	status, err = gitops.CheckResidualWrites(f.ctx, f.run, worktree, time.Now())
	if err != nil {
		t.Fatalf("check again: %v", err)
	}
	if status.HeadSubject != "第二个提交的标题" {
		t.Fatalf("HeadSubject = %q，期望 第二个提交的标题", status.HeadSubject)
	}
}
