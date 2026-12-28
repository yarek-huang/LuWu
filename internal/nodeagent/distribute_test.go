package nodeagent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestBundleDistributePrepareResidualRoundTrip 走完整条链：一个真实的 bundle 落成
// 一个真实仓库，再从那个仓库建出一棵真实工作树，最后读那棵工作树的残留改动。
// 用到的只有本机 git 与临时目录，没有任何网络、远端或真实用户仓库。
func TestBundleDistributePrepareResidualRoundTrip(t *testing.T) {
	f := newFixture(t)
	n := f.node()

	src := f.newRepo(filepath.Join(f.root, "src"))
	head := f.commitFile(src, "README.md", "一次性仓库\n")
	bundle := f.bundleAt(src, "luwu-baseline", head)

	repo := filepath.Join(f.srv, "repos", "app")
	resp := f.handle(n, Request{
		Action: ActionDistribute, Root: f.srv, Path: repo, OID: head, SHA256: sha256Hex(bundle),
	}, bundle)
	requireOK(t, resp)
	if resp.Distributed == nil {
		t.Fatalf("分发没有给出结论: %+v", resp)
	}
	if resp.Distributed.Path != repo {
		t.Fatalf("分发落点 = %q，期望 %q", resp.Distributed.Path, repo)
	}
	if resp.Distributed.Head != head || resp.Distributed.Branch != "luwu-baseline" {
		t.Fatalf("分发结论不对: %+v", resp.Distributed)
	}
	if !resp.Distributed.Changed || !resp.Distributed.Verified {
		t.Fatalf("第一次分发应当是新建且核实通过的: %+v", resp.Distributed)
	}
	if resp.Head != head || resp.Branch != "luwu-baseline" || resp.Dirty {
		t.Fatalf("响应上的 HEAD/分支/脏状态不对: head=%s branch=%s dirty=%v",
			resp.Head, resp.Branch, resp.Dirty)
	}

	// 磁盘上：这是它自己的仓库，HEAD 就是那个提交，工作区干净，文件在，没有 remote。
	if got := strings.TrimSpace(f.git(repo, "rev-parse", "HEAD")); got != head {
		t.Fatalf("仓库 HEAD = %s，期望 %s", got, head)
	}
	if got := strings.TrimSpace(f.git(repo, "symbolic-ref", "--short", "HEAD")); got != "luwu-baseline" {
		t.Fatalf("仓库所在分支 = %s，期望 luwu-baseline", got)
	}
	if got := strings.TrimSpace(f.git(repo, "status", "--porcelain")); got != "" {
		t.Fatalf("工作区不干净: %s", got)
	}
	if got := strings.TrimSpace(f.git(repo, "remote")); got != "" {
		t.Fatalf("分发留下了 remote（它指向一个已经不存在的临时文件）: %s", got)
	}
	if _, err := os.Stat(filepath.Join(repo, "README.md")); err != nil {
		t.Fatalf("基线文件没有落进工作区: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil {
		t.Fatalf("分发出来的目录不是它自己的仓库: %v", err)
	}
	// 暂存目录不该留在允许根里。
	if names := entryNames(t, filepath.Join(f.srv, "repos")); len(names) != 1 || names[0] != "app" {
		t.Fatalf("允许根里留下了别的东西: %v", names)
	}

	// 从这里建工作树：主副本就是刚分下来的那个仓库。
	worktree := filepath.Join(f.srv, ".luwu", "runs", "run-1")
	mustMkdirAll(t, filepath.Dir(worktree), 0o755)
	presp := f.handle(n, prepareRequest(f.srv, repo, worktree, "task/t1/a1/run1", head), nil)
	requireOK(t, presp)
	if presp.Prepared.CanonicalPath != worktree {
		t.Fatalf("工作树规范路径 = %q，期望 %q", presp.Prepared.CanonicalPath, worktree)
	}
	if presp.Prepared.Branch != "task/t1/a1/run1" || presp.Prepared.HeadOID != head {
		t.Fatalf("工作树结论不对: %+v", presp.Prepared)
	}
	if presp.Prepared.CommonDir != filepath.Join(repo, ".git") {
		t.Fatalf("工作树的公共 git 目录 = %q，期望 %q", presp.Prepared.CommonDir, filepath.Join(repo, ".git"))
	}
	if presp.Head != head || presp.Branch != "task/t1/a1/run1" {
		t.Fatalf("prepare 响应上的 HEAD/分支不对: %s / %s", presp.Head, presp.Branch)
	}
	if _, err := os.Stat(filepath.Join(worktree, "README.md")); err != nil {
		t.Fatalf("工作树里没有基线文件: %v", err)
	}
	// 主副本没被这棵树动过：仍在原提交、仍然干净，也没有多出这棵树里的东西。
	if got := strings.TrimSpace(f.git(repo, "rev-parse", "HEAD")); got != head {
		t.Fatalf("建工作树把主副本的 HEAD 挪走了: %s", got)
	}
	if got := strings.TrimSpace(f.git(repo, "status", "--porcelain")); got != "" {
		t.Fatalf("建工作树把主副本弄脏了: %s", got)
	}
	if _, err := os.Stat(filepath.Join(worktree, ".git")); err != nil {
		t.Fatalf("工作树目录没有自己的 .git 文件: %v", err)
	}

	// 残留检查：干净时说得清楚，脏了也照实说，并且什么都不清理。
	at := time.Date(2025, 3, 4, 5, 6, 7, 0, time.UTC)
	rresp := f.handle(n, Request{Action: ActionResidual, Root: f.srv, Path: worktree, At: at}, nil)
	requireOK(t, rresp)
	if !rresp.Status.Checked || rresp.Status.Dirty || len(rresp.Status.Entries) != 0 {
		t.Fatalf("干净工作树的状态不对: %+v", rresp.Status)
	}
	if rresp.Status.HeadOID != head || rresp.Status.Branch != "task/t1/a1/run1" {
		t.Fatalf("残留检查读到的 HEAD/分支不对: %+v", rresp.Status)
	}
	if !rresp.Status.ObservedAt.Equal(at) {
		t.Fatalf("观测时刻 = %s，期望请求给出的 %s", rresp.Status.ObservedAt, at)
	}
	if rresp.Dirty || rresp.Head != head || rresp.Branch != "task/t1/a1/run1" {
		t.Fatalf("residual 响应上的摘要不对: %+v", rresp)
	}

	// 往工作树里放一个改动：照实报出来，不清理，也不影响主副本。
	mustWriteFile(t, filepath.Join(worktree, "dirty.txt"), "现场\n", 0o644)
	rresp = f.handle(n, Request{Action: ActionResidual, Root: f.srv, Path: worktree}, nil)
	requireOK(t, rresp)
	if !rresp.Status.Dirty || !rresp.Dirty {
		t.Fatalf("工作树里的改动没有被报成脏: %+v", rresp.Status)
	}
	if len(rresp.Status.Entries) != 1 || rresp.Status.Entries[0] != "?? dirty.txt" {
		t.Fatalf("残留条目 = %v，期望只有一条未跟踪的 dirty.txt", rresp.Status.Entries)
	}
	if _, err := os.Stat(filepath.Join(worktree, "dirty.txt")); err != nil {
		t.Fatalf("残留检查把现场清掉了: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "dirty.txt")); !os.IsNotExist(err) {
		t.Fatalf("工作树里的改动漏进了主副本: %v", err)
	}
	// 请求没给时刻时用自己的时钟。
	if !rresp.Status.ObservedAt.Equal(nodeClock) {
		t.Fatalf("观测时刻 = %s，期望本机时钟 %s", rresp.Status.ObservedAt, nodeClock)
	}
}

// TestRedistributeIsIdempotentAndLeavesTheSameRepository 是 R10 的幂等那一半：
// 同一个提交重复分发不重建仓库，也不改写里面的东西。
func TestRedistributeIsIdempotentAndKeepsTheSameRepository(t *testing.T) {
	f := newFixture(t)
	n := f.node()

	src := f.newRepo(filepath.Join(f.root, "src"))
	head := f.commitFile(src, "README.md", "一次性仓库\n")
	bundle := f.bundleAt(src, "luwu-baseline", head)

	repo := filepath.Join(f.srv, "repos", "app")
	req := Request{
		Action: ActionDistribute, Root: f.srv, Path: repo, OID: head, SHA256: sha256Hex(bundle),
	}
	first := f.handle(n, req, bundle)
	requireOK(t, first)
	if !first.Distributed.Changed {
		t.Fatalf("第一次分发应当报告新建: %+v", first.Distributed)
	}

	// 在仓库的 git 目录里放一个记号：重建出来的仓库不会有它。
	marker := filepath.Join(repo, ".git", "luwu-test-marker")
	mustWriteFile(t, marker, "keep\n", 0o644)

	second := f.handle(n, req, bundle)
	requireOK(t, second)
	if second.Distributed == nil {
		t.Fatalf("重复分发没有给出结论: %+v", second)
	}
	if second.Distributed.Changed {
		t.Fatalf("同一个提交的重复分发报告了 changed=true: %+v", second.Distributed)
	}
	if !second.Distributed.Verified {
		t.Fatalf("重复分发没有核实通过: %+v", second.Distributed)
	}
	if second.Distributed.Path != repo || second.Distributed.Head != head {
		t.Fatalf("重复分发的落点或提交变了: %+v", second.Distributed)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("重复分发把仓库重建了（记号不见了）: %v", err)
	}
	// 不留暂存目录。
	if names := entryNames(t, filepath.Join(f.srv, "repos")); len(names) != 1 || names[0] != "app" {
		t.Fatalf("重复分发在允许根里留下了别的东西: %v", names)
	}
	if got := strings.TrimSpace(f.git(repo, "status", "--porcelain")); got != "" {
		t.Fatalf("重复分发把工作区弄脏了: %s", got)
	}
}

// TestDistributeRefusesADirtyRepositoryAndKeepsTheScene 是 R10 的另一半：
// 仓库里有未提交的东西就拒绝，脏文件保留，不清理也不覆盖。
func TestDistributeRefusesADirtyRepositoryAndKeepsTheScene(t *testing.T) {
	cases := []struct {
		name  string
		dirty func(t *testing.T, repo string)
		check func(t *testing.T, repo string)
	}{
		{
			name: "多了一个未跟踪的文件",
			dirty: func(t *testing.T, repo string) {
				mustWriteFile(t, filepath.Join(repo, "notes.txt"), "手写的\n", 0o644)
			},
			check: func(t *testing.T, repo string) {
				raw, err := os.ReadFile(filepath.Join(repo, "notes.txt"))
				if err != nil || string(raw) != "手写的\n" {
					t.Fatalf("被拒绝之后脏文件没有原样留着: %q / %v", raw, err)
				}
			},
		},
		{
			name: "已跟踪的文件被改过",
			dirty: func(t *testing.T, repo string) {
				mustWriteFile(t, filepath.Join(repo, "README.md"), "改过的\n", 0o644)
			},
			check: func(t *testing.T, repo string) {
				raw, err := os.ReadFile(filepath.Join(repo, "README.md"))
				if err != nil || string(raw) != "改过的\n" {
					t.Fatalf("被拒绝之后工作区里的改动被覆盖或还原了: %q / %v", raw, err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			n := f.node()
			src := f.newRepo(filepath.Join(f.root, "src"))
			head := f.commitFile(src, "README.md", "一次性仓库\n")
			bundle := f.bundleAt(src, "luwu-baseline", head)

			repo := filepath.Join(f.srv, "repos", "app")
			req := Request{
				Action: ActionDistribute, Root: f.srv, Path: repo, OID: head, SHA256: sha256Hex(bundle),
			}
			requireOK(t, f.handle(n, req, bundle))

			tc.dirty(t, repo)
			resp := f.handle(n, req, bundle)
			requireCode(t, resp, CodeDirDirty)
			if resp.Distributed != nil {
				t.Fatalf("被拒绝的请求给出了分发结论: %+v", resp.Distributed)
			}
			tc.check(t, repo)
			if got := strings.TrimSpace(f.git(repo, "rev-parse", "HEAD")); got != head {
				t.Fatalf("被拒绝之后 HEAD 变了: %s", got)
			}
			// 没有因为这次拒绝多出一个暂存目录。
			if names := entryNames(t, filepath.Join(f.srv, "repos")); len(names) != 1 || names[0] != "app" {
				t.Fatalf("被拒绝之后允许根里多了东西: %v", names)
			}
		})
	}
}

// TestDistributeRefusesARepositoryAtAnotherCommit：目录在、也是我们的仓库，
// 但 HEAD 不是这次请求固定的提交，就拒绝，不重置、不覆盖。
func TestDistributeRefusesARepositoryAtAnotherCommit(t *testing.T) {
	f := newFixture(t)
	n := f.node()

	src := f.newRepo(filepath.Join(f.root, "src"))
	first := f.commitFile(src, "README.md", "第一版\n")
	bundleFirst := f.bundleAt(src, "luwu-baseline", first)
	second := f.commitFile(src, "second.txt", "第二版\n")
	bundleSecond := f.bundleAt(src, "luwu-baseline", second)
	if first == second {
		t.Fatalf("两次提交是同一个对象 id: %s", first)
	}

	repo := filepath.Join(f.srv, "repos", "app")
	requireOK(t, f.handle(n, Request{
		Action: ActionDistribute, Root: f.srv, Path: repo, OID: first, SHA256: sha256Hex(bundleFirst),
	}, bundleFirst))

	resp := f.handle(n, Request{
		Action: ActionDistribute, Root: f.srv, Path: repo, OID: second, SHA256: sha256Hex(bundleSecond),
	}, bundleSecond)
	requireCode(t, resp, CodeHeadMismatch)
	if got := strings.TrimSpace(f.git(repo, "rev-parse", "HEAD")); got != first {
		t.Fatalf("被拒绝之后 HEAD 被挪到了 %s，期望仍然是 %s", got, first)
	}
	if _, err := os.Stat(filepath.Join(repo, "second.txt")); !os.IsNotExist(err) {
		t.Fatalf("被拒绝之后工作区被换成了另一个提交: %v", err)
	}
}

// TestDistributeRefusesPathsOutsideTheAllowedRoot：越界、指向外面的链接、
// 写着往外爬的路径，一律拒绝，而且什么都不建。
func TestDistributeRefusesPathsOutsideTheAllowedRoot(t *testing.T) {
	f := newFixture(t)
	n := f.node()

	src := f.newRepo(filepath.Join(f.root, "src"))
	head := f.commitFile(src, "README.md", "一次性仓库\n")
	bundle := f.bundleAt(src, "luwu-baseline", head)

	outside := filepath.Join(f.root, "outside")
	mustMkdirAll(t, outside, 0o755)
	// 允许根里的一条链接，指向允许根之外。
	if err := os.Symlink(outside, filepath.Join(f.srv, "escape")); err != nil {
		t.Fatalf("建链接: %v", err)
	}
	// 目标位置本身就是一条链接。
	mustMkdirAll(t, filepath.Join(f.srv, "repos"), 0o755)
	if err := os.Symlink(outside, filepath.Join(f.srv, "repos", "linked-app")); err != nil {
		t.Fatalf("建链接: %v", err)
	}

	cases := []struct {
		name string
		path string
		code string
	}{
		{"路径不在允许根内", filepath.Join(outside, "app"), "outside-allowed-root"},
		{"父目录是指向外面的链接", filepath.Join(f.srv, "escape", "app"), "outside-allowed-root"},
		{"目标位置本身是链接", filepath.Join(f.srv, "repos", "linked-app"), CodePathRefused},
		{"带点段的路径", f.srv + "/repos/../../outside/app", CodeBadRequest},
		{"允许根本身", f.srv, "allowed-root-itself"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := f.handle(n, Request{
				Action: ActionDistribute, Root: f.srv, Path: tc.path, OID: head, SHA256: sha256Hex(bundle),
			}, bundle)
			requireCode(t, resp, tc.code)
			if resp.Distributed != nil {
				t.Fatalf("被拒绝的请求给出了分发结论: %+v", resp.Distributed)
			}
			// 允许根之外一个字节都没落地：那个目录里没有任何东西。
			if names := entryNames(t, outside); len(names) != 0 {
				t.Fatalf("允许根之外被写进了东西: %v", names)
			}
			// 链接还是链接，没有被替换成目录。
			for _, link := range []string{
				filepath.Join(f.srv, "escape"),
				filepath.Join(f.srv, "repos", "linked-app"),
			} {
				info, err := os.Lstat(link)
				if err != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("链接 %s 被动了: %v", link, err)
				}
			}
		})
	}
}

// TestDistributeRefusesBadBundlesAndBadPayloads：坏负载、错摘要、空负载、
// 里面没有这个提交的 bundle，都在建任何目录之前被拒绝。
func TestDistributeRefusesBadBundlesAndBadPayloads(t *testing.T) {
	f := newFixture(t)
	n := f.node()

	src := f.newRepo(filepath.Join(f.root, "src"))
	head := f.commitFile(src, "README.md", "一次性仓库\n")
	bundle := f.bundleAt(src, "luwu-baseline", head)

	repo := filepath.Join(f.srv, "repos", "app")
	req := func(oid, digest string) Request {
		return Request{Action: ActionDistribute, Root: f.srv, Path: repo, OID: oid, SHA256: digest}
	}

	// 不是 bundle 的字节：这台机器的 git 好好的，是这份负载不成立。
	resp := f.handle(n, req(head, ""), []byte("这不是一个 git bundle\n"))
	requireCode(t, resp, CodeBundleInvalid)

	// 摘要不符：什么都不做。
	resp = f.handle(n, req(head, strings.Repeat("0", 64)), bundle)
	requireCode(t, resp, CodeDigestMismatch)

	// 一个字节都没有。
	resp = f.handle(n, req(head, ""), nil)
	requireCode(t, resp, CodePayloadMissing)

	// bundle 里没有指向这个提交的分支头。
	resp = f.handle(n, req(strings.Repeat("a", 40), ""), bundle)
	requireCode(t, resp, CodeBundleInvalid)

	// object id 写法不对。
	resp = f.handle(n, req("not-an-oid", ""), bundle)
	requireCode(t, resp, CodeBadRequest)

	// 以上每一次拒绝之后，允许根里都没有建出任何东西。
	if names := entryNames(t, f.srv); len(names) != 0 {
		t.Fatalf("被拒绝的分发在允许根里留下了东西: %v", names)
	}
}

// TestDistributeReportsGitUnavailableWhenThereIsNoGit：本机没有可用的 git 时，
// 报的是 git 不可用，不是"这个 bundle 不成立"。
func TestDistributeReportsGitUnavailableWhenThereIsNoGit(t *testing.T) {
	f := newFixture(t)
	n := f.node()
	n.GitBin = filepath.Join(f.root, "no-such-git")

	src := f.newRepo(filepath.Join(f.root, "src"))
	head := f.commitFile(src, "README.md", "一次性仓库\n")
	bundle := f.bundleAt(src, "luwu-baseline", head)

	resp := f.handle(n, Request{
		Action: ActionDistribute, Root: f.srv, Path: filepath.Join(f.srv, "repos", "app"),
		OID: head, SHA256: sha256Hex(bundle),
	}, bundle)
	requireCode(t, resp, CodeGitUnavailable)
	if names := entryNames(t, f.srv); len(names) != 0 {
		t.Fatalf("没有 git 却在允许根里留下了东西: %v", names)
	}
}

// TestResidualRefusesAPathItCannotRead：越界的路径、指到别处的链接、
// 不是工作树的目录，都不是"干净"。
func TestResidualRefusesAPathItCannotRead(t *testing.T) {
	f := newFixture(t)
	n := f.node()

	src := f.newRepo(filepath.Join(f.root, "src"))
	head := f.commitFile(src, "README.md", "一次性仓库\n")
	bundle := f.bundleAt(src, "luwu-baseline", head)

	repo := filepath.Join(f.srv, "repos", "app")
	requireOK(t, f.handle(n, Request{
		Action: ActionDistribute, Root: f.srv, Path: repo, OID: head, SHA256: sha256Hex(bundle),
	}, bundle))

	worktree := filepath.Join(f.srv, ".luwu", "runs", "run-1")
	mustMkdirAll(t, filepath.Dir(worktree), 0o755)
	requireOK(t, f.handle(n, prepareRequest(f.srv, repo, worktree, "task/t1/a1/run1", head), nil))

	outside := filepath.Join(f.root, "outside")
	mustMkdirAll(t, outside, 0o755)
	if err := os.Symlink(worktree, filepath.Join(f.srv, "worktree-link")); err != nil {
		t.Fatalf("建链接: %v", err)
	}

	t.Run("路径不在允许根内", func(t *testing.T) {
		resp := f.handle(n, Request{Action: ActionResidual, Root: f.srv, Path: outside}, nil)
		requireCode(t, resp, "outside-allowed-root")
		if resp.Status.Checked {
			t.Fatalf("越界路径被当成了读过的现场: %+v", resp.Status)
		}
	})
	t.Run("路径是指向别处的链接", func(t *testing.T) {
		resp := f.handle(n, Request{
			Action: ActionResidual, Root: f.srv, Path: filepath.Join(f.srv, "worktree-link"),
		}, nil)
		requireCode(t, resp, CodePathRefused)
		if resp.Status.Checked {
			t.Fatalf("链接被当成了一棵读过的树: %+v", resp.Status)
		}
	})
	t.Run("目录在但不是工作树", func(t *testing.T) {
		plain := filepath.Join(f.srv, "plain")
		mustMkdirAll(t, plain, 0o755)
		mustWriteFile(t, filepath.Join(plain, "随手放的文件.txt"), "x\n", 0o644)
		resp := f.handle(n, Request{Action: ActionResidual, Root: f.srv, Path: plain}, nil)
		if resp.Error == "" || resp.Code == "" {
			t.Fatalf("不是工作树的目录被当成了读成的现场: %+v", resp)
		}
		if resp.Status.Checked || resp.Status.Dirty {
			t.Fatalf("没读成的状态不该被说成读过或干净: %+v", resp.Status)
		}
	})
	t.Run("带点段的路径", func(t *testing.T) {
		if err := os.MkdirAll(filepath.Join(f.srv, "sub"), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.Symlink(worktree, filepath.Join(f.srv, "sub", "link")); err != nil {
			t.Fatalf("建链接: %v", err)
		}
		resp := f.handle(n, Request{
			Action: ActionResidual, Root: f.srv, Path: f.srv + "/sub/../.luwu/runs/run-1",
		}, nil)
		requireCode(t, resp, CodeBadRequest)
	})
}
