package nodeagent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// worktreeFixture 是一棵已经分发好的现场：允许根里有一个主副本仓库，
// 它的 HEAD 就是要建工作树的基线。返回主副本路径与基线提交。
func worktreeFixture(t *testing.T, f *nodeFixture) (repo, head string) {
	t.Helper()
	src := f.newRepo(filepath.Join(f.root, "src"))
	head = f.commitFile(src, "README.md", "一次性仓库\n")
	bundle := f.bundleAt(src, "luwu-baseline", head)

	repo = filepath.Join(f.srv, "repos", "app")
	resp := f.handle(f.node(), Request{
		Action: ActionDistribute, Root: f.srv, Path: repo, OID: head, SHA256: sha256Hex(bundle),
	}, bundle)
	requireOK(t, resp)
	return repo, head
}

// TestPrepareRefusesARootThatIsNotTheAllowedRoot: 一次请求只能有一个根。中央
// （manager）把登记的那个根填在 req.Root 上，它必须与 prepare 计划里的允许根
// 是同一个；写错一个字符、或者带着点段，都在问 git 之前就拒绝。
func TestPrepareRefusesARootThatIsNotTheAllowedRoot(t *testing.T) {
	f := newFixture(t)
	n := f.node()
	repo, head := worktreeFixture(t, f)
	worktree := filepath.Join(f.srv, ".luwu", "runs", "run-1")
	mustMkdirAll(t, filepath.Dir(worktree), 0o755)

	// 真实呼叫的样子：req.Root 就是允许根。
	req := prepareRequest(f.srv, repo, worktree, "task/t1/a1/run1", head)
	req.Root = f.srv
	requireOK(t, f.handle(n, req, nil))

	t.Run("根不是允许根", func(t *testing.T) {
		other := filepath.Join(f.root, "elsewhere")
		mustMkdirAll(t, other, 0o755)
		req := prepareRequest(f.srv, repo, filepath.Join(f.srv, ".luwu", "runs", "run-2"),
			"task/t1/a1/run2", head)
		req.Root = other
		resp := f.handle(n, req, nil)
		requireCode(t, resp, CodeBadRequest)
		if resp.Prepared.CanonicalPath != "" || resp.Head != "" {
			t.Fatalf("被拒绝的建立工作树仍给出了结论: %+v", resp.Prepared)
		}
	})
	t.Run("根带点段", func(t *testing.T) {
		req := prepareRequest(f.srv, repo, filepath.Join(f.srv, ".luwu", "runs", "run-3"),
			"task/t1/a1/run3", head)
		req.Root = f.srv + "/repos/.."
		requireCode(t, f.handle(n, req, nil), CodeBadRequest)
	})
	// 两次拒绝都没有在允许根里建出任何东西：只有第一次成功的那棵。
	if names := entryNames(t, filepath.Join(f.srv, ".luwu", "runs")); len(names) != 1 || names[0] != "run-1" {
		t.Fatalf("被拒绝的请求在允许根里留下了东西: %v", names)
	}
}

// TestPrepareRefusesAMainCopyOutsideTheAllowedRoot: 主副本是别人机器上的东西，但
// 它在这台机器上的真实位置必须在允许根之内——连同它的 .git 元数据。根外的主副本
// 不是这次授权的现场，建出来的工作树会是别人仓库的一部分。
func TestPrepareRefusesAMainCopyOutsideTheAllowedRoot(t *testing.T) {
	f := newFixture(t)
	n := f.node()

	// 一个在允许根之外的仓库。
	outside := f.newRepo(filepath.Join(f.root, "outside-repo"))
	head := f.commitFile(outside, "README.md", "根外的仓库\n")

	worktree := filepath.Join(f.srv, ".luwu", "runs", "run-1")
	mustMkdirAll(t, filepath.Dir(worktree), 0o755)
	resp := f.handle(n, prepareRequest(f.srv, outside, worktree, "task/t1/a1/run1", head), nil)
	requireCode(t, resp, "outside-allowed-root")
	if resp.Prepared.CanonicalPath != "" || resp.Head != "" {
		t.Fatalf("被拒绝的建立工作树仍给出了结论: %+v", resp.Prepared)
	}
	if _, err := os.Lstat(worktree); !os.IsNotExist(err) {
		t.Fatalf("根外的主副本仍在允许根里建出了工作树: %v", err)
	}
}

// TestPrepareRefusesAMainCopyReachedThroughASymlink: 允许根里的一个链接指到根外
// 的仓库——解出来的真实路径已经在根外，于是这一次请求被拒绝，而不是跟着链接走。
func TestPrepareRefusesAMainCopyReachedThroughASymlink(t *testing.T) {
	f := newFixture(t)
	n := f.node()

	outside := f.newRepo(filepath.Join(f.root, "outside-repo"))
	head := f.commitFile(outside, "README.md", "根外的仓库\n")
	link := filepath.Join(f.srv, "main-link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatalf("建链接: %v", err)
	}

	worktree := filepath.Join(f.srv, ".luwu", "runs", "run-1")
	mustMkdirAll(t, filepath.Dir(worktree), 0o755)
	resp := f.handle(n, prepareRequest(f.srv, link, worktree, "task/t1/a1/run1", head), nil)
	requireCode(t, resp, "outside-allowed-root")
	if _, err := os.Lstat(worktree); !os.IsNotExist(err) {
		t.Fatalf("链接指向的根外仓库建出了工作树: %v", err)
	}
}

// TestPrepareRefusesGitMetadataOutsideTheAllowedRoot: 主副本自己在允许根里，但它的
// .git 在根外——一个指到根外的链接，或一个写着根外 gitdir 的文件。元数据在根外，
// 接下来的 git 就会在根外写，所以两种都拒绝。
func TestPrepareRefusesGitMetadataOutsideTheAllowedRoot(t *testing.T) {
	f := newFixture(t)
	n := f.node()

	// 一个留在允许根之外的真实仓库目录，只把它的 .git 搬过去。
	outside := f.newRepo(filepath.Join(f.root, "outside-repo"))
	head := f.commitFile(outside, "README.md", "根外的仓库\n")
	worktree := filepath.Join(f.srv, ".luwu", "runs", "run-1")
	mustMkdirAll(t, filepath.Dir(worktree), 0o755)

	t.Run("gitdir 是一个指到根外的链接", func(t *testing.T) {
		repo := filepath.Join(f.srv, "repo-link")
		mustMkdirAll(t, repo, 0o755)
		mustWriteFile(t, filepath.Join(repo, "README.md"), "根外的仓库\n", 0o644)
		if err := os.Symlink(outside+"/.git", filepath.Join(repo, ".git")); err != nil {
			t.Fatalf("建链接: %v", err)
		}
		resp := f.handle(n, prepareRequest(f.srv, repo, worktree, "task/t1/a1/run1", head), nil)
		requireCode(t, resp, "outside-allowed-root")
	})
	t.Run("gitdir 文件指到根外", func(t *testing.T) {
		repo := filepath.Join(f.srv, "repo-gitdir")
		mustMkdirAll(t, repo, 0o755)
		mustWriteFile(t, filepath.Join(repo, "README.md"), "根外的仓库\n", 0o644)
		mustWriteFile(t, filepath.Join(repo, ".git"), "gitdir: "+filepath.Join(outside, ".git")+"\n", 0o644)
		resp := f.handle(n, prepareRequest(f.srv, repo, worktree, "task/t1/a1/run1", head), nil)
		requireCode(t, resp, "outside-allowed-root")
	})
	if _, err := os.Lstat(worktree); !os.IsNotExist(err) {
		t.Fatalf("根外的 git 元数据仍建出了工作树: %v", err)
	}
}

// TestPrepareRefusesPathDotSegments: 点段在进入 gitops 之前就拒绝。filepath.Abs 会
// 把 ".." 清掉，一个写着往外爬的请求会被"修好"了再拿去授权，所以这里按原样看每一段。
func TestPrepareRefusesPathDotSegments(t *testing.T) {
	f := newFixture(t)
	n := f.node()
	repo, head := worktreeFixture(t, f)
	worktree := filepath.Join(f.srv, ".luwu", "runs", "run-1")
	mustMkdirAll(t, filepath.Dir(worktree), 0o755)

	cases := []struct {
		name string
		req  Request
	}{
		{"允许根带 .. 段", prepareRequest(f.srv+"/repos/..", repo, worktree, "task/t1/a1/run1", head)},
		{"主副本带 .. 段", prepareRequest(f.srv, f.srv+"/repos/../repos/app", worktree, "task/t1/a1/run1", head)},
		{"工作树带 . 段", prepareRequest(f.srv, repo, f.srv+"/./.luwu/runs/run-1", "task/t1/a1/run1", head)},
		{"工作树带 .. 段", prepareRequest(f.srv, repo, f.srv+"/.luwu/runs/../runs/run-1", "task/t1/a1/run1", head)},
		{"主副本是相对路径", prepareRequest(f.srv, "repos/app", worktree, "task/t1/a1/run1", head)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			requireCode(t, f.handle(n, c.req, nil), CodeBadRequest)
		})
	}
	if _, err := os.Lstat(worktree); !os.IsNotExist(err) {
		t.Fatalf("带点段的请求建出了工作树: %v", err)
	}
}

// TestMainGitMetadataFindsTheRepositoryLayer: 元数据在仓库自己那一层。主副本可以是
// 仓库里的一个子目录（绑定可能只命名仓库里的一块），于是往上找；.git 是指针文件时
// 按它写的 gitdir 解，相对写法相对的是那个 .git 文件所在的目录。
func TestMainGitMetadataFindsTheRepositoryLayer(t *testing.T) {
	f := newFixture(t)
	repo := f.newRepo(filepath.Join(f.srv, "repos", "app"))
	f.commitFile(repo, "README.md", "仓库\n")

	// 主副本是仓库里的一个子目录：元数据仍在仓库那一层。
	sub := filepath.Join(repo, "backend")
	mustMkdirAll(t, sub, 0o755)
	meta, err := mainGitMetadata(sub)
	if err != nil {
		t.Fatalf("子目录下的元数据找不到: %v", err)
	}
	if meta != filepath.Join(repo, ".git") {
		t.Fatalf("元数据 = %q，期望 %q", meta, filepath.Join(repo, ".git"))
	}

	// 指针文件：gitdir 相对 .git 所在的目录。
	pointer := filepath.Join(f.srv, "repo-pointer")
	mustMkdirAll(t, pointer, 0o755)
	mustWriteFile(t, filepath.Join(pointer, ".git"),
		"gitdir: ../repos/app/.git\n", 0o644)
	meta, err = mainGitMetadata(pointer)
	if err != nil {
		t.Fatalf("指针文件里的 gitdir 解不开: %v", err)
	}
	if meta != filepath.Join(repo, ".git") {
		t.Fatalf("元数据 = %q，期望 %q", meta, filepath.Join(repo, ".git"))
	}

	// 没有一点 .git：这不是仓库，交给 gitops 同一句话拒绝。
	plain := filepath.Join(f.srv, "plain")
	mustMkdirAll(t, plain, 0o755)
	if _, err := mainGitMetadata(plain); err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Fatalf("没有 .git 的目录报的错 = %v", err)
	}
}
