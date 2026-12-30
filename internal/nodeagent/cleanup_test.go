package nodeagent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yarek-huang/LuWu/internal/gitops"
)

// cleanupRequest 是一次正常的清理请求：主副本是分发下来的仓库，工作树在允许根
// 的 .luwu 容器里。
func cleanupRequest(allowedRoot, mainPath, worktreePath, branch, baseline string) Request {
	return Request{
		Action: ActionCleanup,
		Cleanup: gitops.CleanupRequest{
			AllowedRoot:       allowedRoot,
			MainPath:          mainPath,
			WorktreePath:      worktreePath,
			Branch:            branch,
			BaselineOID:       baseline,
			BaselineAlgorithm: "sha1",
		},
	}
}

// preparedWorktree 分发一个仓库，并在允许根的 .luwu 容器里准备一棵尝试工作树。
func preparedWorktree(t *testing.T, f *nodeFixture) (repo, head, worktree, branch, canonical string) {
	t.Helper()
	repo, head = worktreeFixture(t, f)
	branch = "task/t1/a1/run1"
	worktree = filepath.Join(f.srv, ".luwu", "runs", "run-1")
	mustMkdirAll(t, filepath.Dir(worktree), 0o755)
	req := prepareRequest(f.srv, repo, worktree, branch, head)
	req.Root = f.srv
	resp := f.handle(f.node(), req, nil)
	requireOK(t, resp)
	return repo, head, worktree, branch, resp.Prepared.CanonicalPath
}

// branchExists 报告仓库里有没有这个分支（用夹具自己的干净 git 环境）。
func branchExists(t *testing.T, f *nodeFixture, repo, branch string) bool {
	t.Helper()
	_, err := f.gitTry(repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

// TestCleanupRemovesAPreparedWorktreeAndItsEmptyBranch：一次干净的尝试结束后，工作树
// 被移除、空分支被删，主副本原样，回执说清做了什么。
func TestCleanupRemovesAPreparedWorktreeAndItsEmptyBranch(t *testing.T) {
	f := newFixture(t)
	n := f.node()
	repo, head, worktree, branch, canonical := preparedWorktree(t, f)

	req := cleanupRequest(f.srv, repo, worktree, branch, head)
	req.Root = f.srv
	resp := f.handle(n, req, nil)
	requireOK(t, resp)
	if !resp.Cleaned.Removed || resp.Cleaned.AlreadyAbsent || !resp.Cleaned.BranchDeleted {
		t.Fatalf("清理结果 = %+v，期望已移除并删除空分支", resp.Cleaned)
	}
	if resp.Cleaned.CanonicalPath != canonical || resp.Cleaned.Branch != branch || resp.Cleaned.HeadOID != head {
		t.Fatalf("清理结果没有说清目录与分支: %+v", resp.Cleaned)
	}
	if resp.Head != head || resp.Branch != branch {
		t.Fatalf("响应没有回显清理后的 HEAD/分支: %+v", resp)
	}
	if _, err := os.Lstat(worktree); !os.IsNotExist(err) {
		t.Fatalf("工作树目录还在: %v", err)
	}
	if branchExists(t, f, repo, branch) {
		t.Fatal("空分支没有被删除")
	}
	if _, err := os.Stat(filepath.Join(repo, "README.md")); err != nil {
		t.Fatalf("主副本被删了: %v", err)
	}
}

// TestCleanupKeepsTheBranchWhenTheAttemptCommitted：产生了新提交的尝试，目录清理但
// 分支保留（已登记的交付提交不能被回收）。
func TestCleanupKeepsTheBranchWhenTheAttemptCommitted(t *testing.T) {
	f := newFixture(t)
	n := f.node()
	repo, head, worktree, branch, _ := preparedWorktree(t, f)
	f.git(repo, "config", "user.email", "node-test@example.invalid")
	f.git(repo, "config", "user.name", "LuWu Node Test")
	f.git(repo, "config", "commit.gpgsign", "false")

	mustWriteFile(t, filepath.Join(worktree, "delivery.txt"), "交付\n", 0o644)
	f.git(worktree, "add", "delivery.txt")
	f.git(worktree, "commit", "--quiet", "-m", "交付的提交")
	committed := strings.TrimSpace(f.git(worktree, "rev-parse", "HEAD"))
	if committed == head {
		t.Fatal("工作树里没有产生新提交")
	}

	resp := f.handle(n, cleanupRequest(f.srv, repo, worktree, branch, head), nil)
	requireOK(t, resp)
	if !resp.Cleaned.Removed || resp.Cleaned.BranchDeleted {
		t.Fatalf("清理结果 = %+v，期望移除但保留分支", resp.Cleaned)
	}
	if resp.Cleaned.HeadOID != committed {
		t.Fatalf("HeadOID = %s，期望新提交 %s", resp.Cleaned.HeadOID, committed)
	}
	if _, err := os.Lstat(worktree); !os.IsNotExist(err) {
		t.Fatalf("工作树目录还在: %v", err)
	}
	if !branchExists(t, f, repo, branch) {
		t.Fatal("有交付提交的分支被删除了")
	}
}

// TestCleanupRefusesADirtyWorktree：有未提交内容时以 worktree-dirty 拒绝，现场原样。
func TestCleanupRefusesADirtyWorktree(t *testing.T) {
	f := newFixture(t)
	n := f.node()
	repo, head, worktree, branch, _ := preparedWorktree(t, f)
	mustWriteFile(t, filepath.Join(worktree, "wip.txt"), "还没提交\n", 0o644)

	resp := f.handle(n, cleanupRequest(f.srv, repo, worktree, branch, head), nil)
	requireCode(t, resp, CodeWorktreeDirty)
	if resp.Cleaned.Removed || resp.Cleaned.BranchDeleted {
		t.Fatalf("被拒绝的清理给出了结论: %+v", resp.Cleaned)
	}
	if _, err := os.Stat(filepath.Join(worktree, "wip.txt")); err != nil {
		t.Fatalf("脏现场被清理了: %v", err)
	}
	if !branchExists(t, f, repo, branch) {
		t.Fatal("脏现场的分支被删了")
	}
}

// TestCleanupRefusesARootThatIsNotTheAllowedRoot：与 prepare 同一套根规则：req.Root 必须
// 与 cleanup 的允许根是同一个，点段在进入 git 之前就拒绝。
func TestCleanupRefusesARootThatIsNotTheAllowedRoot(t *testing.T) {
	f := newFixture(t)
	n := f.node()
	repo, head, worktree, branch, _ := preparedWorktree(t, f)

	other := filepath.Join(f.root, "elsewhere")
	mustMkdirAll(t, other, 0o755)

	t.Run("根不是允许根", func(t *testing.T) {
		req := cleanupRequest(f.srv, repo, worktree, branch, head)
		req.Root = other
		requireCode(t, f.handle(n, req, nil), CodeBadRequest)
	})
	t.Run("根带点段", func(t *testing.T) {
		req := cleanupRequest(f.srv, repo, worktree, branch, head)
		req.Root = f.srv + "/repos/.."
		requireCode(t, f.handle(n, req, nil), CodeBadRequest)
	})
	t.Run("允许根带点段", func(t *testing.T) {
		requireCode(t, f.handle(n, cleanupRequest(f.srv+"/repos/..", repo, worktree, branch, head), nil), CodeBadRequest)
	})
	t.Run("主副本是相对路径", func(t *testing.T) {
		requireCode(t, f.handle(n, cleanupRequest(f.srv, "repos/app", worktree, branch, head), nil), CodeBadRequest)
	})
	t.Run("工作树带点段", func(t *testing.T) {
		req := cleanupRequest(f.srv, repo, f.srv+"/.luwu/runs/../runs/run-1", branch, head)
		requireCode(t, f.handle(n, req, nil), CodeBadRequest)
	})
	// 全部被拒绝，工作树还在。
	if _, err := os.Stat(filepath.Join(worktree, "README.md")); err != nil {
		t.Fatalf("被拒绝的请求删掉了工作树: %v", err)
	}
}

// TestCleanupRefusesAMainCopyOutsideTheAllowedRoot：主副本（连同 .git 元数据）在根外
// 时拒绝。
func TestCleanupRefusesAMainCopyOutsideTheAllowedRoot(t *testing.T) {
	f := newFixture(t)
	n := f.node()
	repo, head, worktree, branch, _ := preparedWorktree(t, f)

	outside := f.newRepo(filepath.Join(f.root, "outside-repo"))
	outsideHead := f.commitFile(outside, "README.md", "根外的仓库\n")
	t.Run("主副本在根外", func(t *testing.T) {
		req := cleanupRequest(f.srv, outside, worktree, branch, outsideHead)
		resp := f.handle(n, req, nil)
		requireCode(t, resp, "outside-allowed-root")
		if resp.Cleaned.Removed {
			t.Fatalf("被拒绝的清理给出了结论: %+v", resp.Cleaned)
		}
	})
	t.Run("git 元数据在根外", func(t *testing.T) {
		linked := filepath.Join(f.srv, "repo-link")
		mustMkdirAll(t, linked, 0o755)
		mustWriteFile(t, filepath.Join(linked, "README.md"), "根外的仓库\n", 0o644)
		if err := os.Symlink(outside+"/.git", filepath.Join(linked, ".git")); err != nil {
			t.Fatalf("建链接: %v", err)
		}
		requireCode(t, f.handle(n, cleanupRequest(f.srv, linked, worktree, branch, head), nil), "outside-allowed-root")
	})
	if _, err := os.Stat(filepath.Join(worktree, "README.md")); err != nil {
		t.Fatalf("被拒绝的请求删掉了工作树: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "README.md")); err != nil {
		t.Fatalf("主副本被删了: %v", err)
	}
}

// TestCleanupRefusesAPathOutsideTheWorktreeContainer：不含 .luwu 的目录一律拒绝，
// 包括主副本自己；不会误删用户仓库。
func TestCleanupRefusesAPathOutsideTheWorktreeContainer(t *testing.T) {
	f := newFixture(t)
	n := f.node()
	repo, head, worktree, branch, _ := preparedWorktree(t, f)
	plain := filepath.Join(f.srv, "plain")
	mustMkdirAll(t, plain, 0o755)
	mustWriteFile(t, filepath.Join(plain, "keep.txt"), "留着\n", 0o644)

	t.Run("普通目录", func(t *testing.T) {
		requireCode(t, f.handle(n, cleanupRequest(f.srv, repo, plain, branch, head), nil),
			"not-in-worktree-container")
	})
	t.Run("主副本自己", func(t *testing.T) {
		requireCode(t, f.handle(n, cleanupRequest(f.srv, repo, repo, branch, head), nil),
			"overlaps-main-copy")
	})
	t.Run("根外路径", func(t *testing.T) {
		outside := filepath.Join(f.root, "elsewhere", ".luwu", "run-1")
		mustMkdirAll(t, outside, 0o755)
		requireCode(t, f.handle(n, cleanupRequest(f.srv, repo, outside, branch, head), nil),
			"outside-allowed-root")
	})
	if _, err := os.Stat(filepath.Join(plain, "keep.txt")); err != nil {
		t.Fatalf("普通目录被删了: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "README.md")); err != nil {
		t.Fatalf("主副本被删了: %v", err)
	}
	if _, err := os.Stat(filepath.Join(worktree, "README.md")); err != nil {
		t.Fatalf("别的工作树被删了: %v", err)
	}
}

// TestCleanupRefusesAnotherBranchOrAnotherRepository：归属对不上以 ownership-mismatch
// 拒绝，现场保留。
func TestCleanupRefusesAnotherBranchOrAnotherRepository(t *testing.T) {
	f := newFixture(t)
	n := f.node()
	repo, head, worktree, branch, _ := preparedWorktree(t, f)

	t.Run("站在别的分支上", func(t *testing.T) {
		req := cleanupRequest(f.srv, repo, worktree, "task/t1/a1/other", head)
		requireCode(t, f.handle(n, req, nil), CodeOwnership)
		if _, err := os.Stat(worktree); err != nil {
			t.Fatalf("现场被删了: %v", err)
		}
	})
	t.Run("别的仓库的 worktree 登记", func(t *testing.T) {
		// 目录在 .luwu 里，但不是这个仓库的工作树。
		stranger := filepath.Join(f.srv, ".luwu", "runs", "stranger")
		mustMkdirAll(t, stranger, 0o755)
		req := cleanupRequest(f.srv, repo, stranger, branch, head)
		requireCode(t, f.handle(n, req, nil), CodeOwnership)
		if _, err := os.Stat(stranger); err != nil {
			t.Fatalf("不是工作树的目录被删了: %v", err)
		}
	})
}

// TestCleanupRefusesASymlinkWorktree：工作树路径是符号链接时拒绝，不跟随。
func TestCleanupRefusesASymlinkWorktree(t *testing.T) {
	f := newFixture(t)
	n := f.node()
	repo, head, worktree, branch, _ := preparedWorktree(t, f)
	link := filepath.Join(f.srv, ".luwu", "runs", "link-1")
	if err := os.Symlink(worktree, link); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	requireCode(t, f.handle(n, cleanupRequest(f.srv, repo, link, branch, head), nil), "worktree-is-symlink")
	if _, err := os.Stat(filepath.Join(worktree, "README.md")); err != nil {
		t.Fatalf("链接指向的工作树被删了: %v", err)
	}
}

// TestCleanupIsIdempotentWhenAlreadyAbsent：目录已经不在时幂等返回 removed+already_absent。
func TestCleanupIsIdempotentWhenAlreadyAbsent(t *testing.T) {
	f := newFixture(t)
	n := f.node()
	repo, head, worktree, branch, canonical := preparedWorktree(t, f)
	if err := os.RemoveAll(worktree); err != nil {
		t.Fatalf("removeall: %v", err)
	}
	for i := 0; i < 2; i++ {
		resp := f.handle(n, cleanupRequest(f.srv, repo, worktree, branch, head), nil)
		requireOK(t, resp)
		if !resp.Cleaned.Removed || !resp.Cleaned.AlreadyAbsent || resp.Cleaned.BranchDeleted {
			t.Fatalf("第 %d 次清理结果 = %+v，期望 removed+already_absent", i+1, resp.Cleaned)
		}
		if resp.Cleaned.CanonicalPath != canonical || resp.Cleaned.Branch != branch {
			t.Fatalf("第 %d 次结果没有说清目录与分支: %+v", i+1, resp.Cleaned)
		}
	}
}
