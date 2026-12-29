package provision

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/gitops"
	"github.com/yarek-huang/LuWu/internal/nodeagent"
)

// ---------------------------------------------------------------------------
// Test helpers
// ---------------------------------------------------------------------------

// The interface half of the central Git source, checked at compile time so a
// signature change cannot quietly leave GitFetcher unusable as a Fetcher.
var _ Fetcher = (*GitFetcher)(nil)

var (
	_ CredentialSource = DirCredentialSource{}
	_ GitRunner        = ExecGit{}
)

// testGit finds the git these tests drive. A machine without git skips: nothing
// here fakes a repository, so there is nothing to assert without it.
func testGit(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("git")
	if err != nil {
		t.Skip("没有可用的 git，跳过真实仓库测试")
	}
	return path
}

// testGitEnv is the environment of the test's own git calls: this process's,
// minus anything that would point git at a repository, an index or a config of
// the developer's, plus the identity a commit needs. Nothing here is inherited
// from a real session by accident.
func testGitEnv(t *testing.T) []string {
	t.Helper()
	env := make([]string, 0, len(os.Environ())+10)
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		upper := strings.ToUpper(key)
		if strings.HasPrefix(upper, "GIT_") || strings.HasPrefix(upper, "SSH_ASKPASS") {
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GCM_INTERACTIVE=never",
		"LC_ALL=C",
		"GIT_AUTHOR_NAME=LuWu Test",
		"GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=LuWu Test",
		"GIT_COMMITTER_EMAIL=test@example.invalid",
	)
}

// gitAt runs one git command in dir and fails the test unless it exits zero.
func gitAt(t *testing.T, git, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(git, args...)
	cmd.Dir = dir
	cmd.Env = testGitEnv(t)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s (in %s) 失败: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// initRepo makes a real repository in dir and returns its first commit.
func initRepo(t *testing.T, git, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建不了仓库目录 %s: %v", dir, err)
	}
	gitAt(t, git, dir, "init", "--quiet", "--template=", ".")
	// `init -b` needs a newer git than the one some operators have; the branch
	// is named here instead.
	gitAt(t, git, dir, "symbolic-ref", "HEAD", "refs/heads/main")
	commitFile(t, git, dir, "README.md", "luwu distribution test\n", "first")
	return gitAt(t, git, dir, "rev-parse", "HEAD")
}

// commitFile adds one file and commits it, returning the new commit.
func commitFile(t *testing.T, git, dir, name, content, message string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写不了 %s: %v", path, err)
	}
	gitAt(t, git, dir, "add", name)
	gitAt(t, git, dir, "commit", "--quiet", "-m", message)
	return gitAt(t, git, dir, "rev-parse", "HEAD")
}

// managedDirs is one operator directory: DIR, its offline sources and the
// directories a fetch works in.
type managedDirs struct {
	dir     string
	sources string
	cache   string
	bundles string
}

func newManagedDirs(t *testing.T) managedDirs {
	t.Helper()
	base := t.TempDir()
	dirs := managedDirs{
		dir:     filepath.Join(base, "managed"),
		cache:   filepath.Join(base, "cache"),
		bundles: filepath.Join(base, "bundles"),
	}
	dirs.sources = filepath.Join(dirs.dir, SourcesDir)
	for _, d := range []string{dirs.dir, dirs.sources, filepath.Join(dirs.dir, KeysDir)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("建不了目录 %s: %v", d, err)
		}
	}
	return dirs
}

// fetcher builds a GitFetcher the way service.go does: the offline directory and
// the credentials come from the same managed directory.
func (m managedDirs) fetcher(t *testing.T) *GitFetcher {
	t.Helper()
	return m.fetcherWith(t, DirCredentialSource{Dir: m.dir})
}

func (m managedDirs) fetcherWith(t *testing.T, creds CredentialSource) *GitFetcher {
	t.Helper()
	var source CredentialSource
	if creds != nil {
		source = creds
	}
	return &GitFetcher{
		CacheDir:    m.cache,
		WorkDir:     m.bundles,
		Credentials: source,
		Runner:      ExecGit{Bin: testGit(t), Timeout: 2 * time.Minute},
		Now:         func() time.Time { return time.Unix(1700000000, 0).UTC() },
	}
}

func bundleDigest(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读不了 bundle %s: %v", path, err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ---------------------------------------------------------------------------
// The distribution itself: real repository → real bundle → real node
// ---------------------------------------------------------------------------

// TestBundleDistributesThroughNodeAgent is the whole path in one test: a real
// repository under the managed sources directory, a bundle from GitFetcher, and
// the bundle handled by nodeagent.Node. What is checked afterwards is the
// repository on disk — its HEAD, its branch, its work tree — not the response
// alone.
func TestBundleDistributesThroughNodeAgent(t *testing.T) {
	git := testGit(t)
	dirs := newManagedDirs(t)
	repo := filepath.Join(dirs.sources, "app")
	first := initRepo(t, git, repo)
	second := commitFile(t, git, repo, "app.txt", "second commit\n", "second")
	if second == first {
		t.Fatalf("两次提交的 OID 相同: %s", first)
	}

	f := dirs.fetcher(t)
	ctx := context.Background()
	in := FetchInput{Remote: repo, Ref: "main"}

	// Resolve turns the branch into the commit it points at right now.
	resolved, err := f.Resolve(ctx, in)
	if err != nil {
		t.Fatalf("Resolve 失败: %v", err)
	}
	if resolved != second {
		t.Fatalf("Resolve 得到 %s，期望 %s", resolved, second)
	}
	// A complete object id resolves to itself without asking anybody.
	again, err := f.Resolve(ctx, FetchInput{Remote: "https://git.example.invalid/org/app.git", Ref: strings.ToUpper(second)})
	if err != nil {
		t.Fatalf("OID 形式的 Resolve 失败: %v", err)
	}
	if again != second {
		t.Fatalf("OID 形式的 Resolve 得到 %s，期望 %s", again, second)
	}
	// A ref nobody published is not guessed at.
	if _, err := f.Resolve(ctx, FetchInput{Remote: repo, Ref: "no-such-branch"}); !errors.Is(err, GitError) {
		t.Fatalf("未知引用应当被拒绝，得到 %v", err)
	}

	bundle, err := f.Bundle(ctx, in, resolved)
	if err != nil {
		t.Fatalf("Bundle 失败: %v", err)
	}
	defer os.Remove(bundle.Path)
	if bundle.OID != second {
		t.Fatalf("bundle 的提交是 %s，期望 %s", bundle.OID, second)
	}
	if bundle.Size <= 0 {
		t.Fatalf("bundle 大小是 %d", bundle.Size)
	}
	if !strings.Contains(bundle.Detail, PinBranch) || !strings.Contains(bundle.Detail, shortOID(second)) {
		t.Fatalf("bundle 的来源说明没有写清提交与分支: %q", bundle.Detail)
	}
	// The bundle on disk names the pinned commit on the one branch both sides
	// agree on — read back with real git, not with the code that wrote it.
	heads := gitAt(t, git, filepath.Dir(bundle.Path), "bundle", "list-heads", bundle.Path)
	if heads != second+" "+PinRef {
		t.Fatalf("bundle 的头是 %q，期望 %q", heads, second+" "+PinRef)
	}

	// Now the node side, exactly as the control service calls it.
	node := &nodeagent.Node{Home: t.TempDir(), GitBin: git}
	root := filepath.Join(t.TempDir(), "root")
	target := filepath.Join(root, "repos", "app")

	resp, err := distributeBundle(t, node, bundle.Path, root, target, resolved)
	if err != nil {
		t.Fatalf("分发调用失败: %v", err)
	}
	if resp.Error != "" || resp.Code != "" {
		t.Fatalf("分发了 bundle 却被拒绝: code=%q error=%q evidence=%v", resp.Code, resp.Error, resp.Evidence)
	}
	if resp.Head != second || resp.Branch != PinBranch || resp.Dirty {
		t.Fatalf("响应里 HEAD=%q 分支=%q dirty=%v，期望 %s / %s / false",
			resp.Head, resp.Branch, resp.Dirty, second, PinBranch)
	}
	if resp.Distributed == nil || !resp.Distributed.Changed || !resp.Distributed.Verified {
		t.Fatalf("分发结论不对: %+v", resp.Distributed)
	}
	if resp.Distributed.Branch != PinBranch || resp.Distributed.Head != second {
		t.Fatalf("分发选项里的分支/提交是 %q / %q", resp.Distributed.Branch, resp.Distributed.Head)
	}

	// What is actually on disk.
	placed := resp.Distributed.Path
	if placed == "" {
		t.Fatal("分发结论里没有仓库路径")
	}
	if got := gitAt(t, git, placed, "rev-parse", "HEAD"); got != second {
		t.Fatalf("落成的仓库 HEAD 是 %s，期望 %s", got, second)
	}
	if got := gitAt(t, git, placed, "symbolic-ref", "--short", "HEAD"); got != PinBranch {
		t.Fatalf("落成的仓库分支是 %s，期望 %s", got, PinBranch)
	}
	if got := gitAt(t, git, placed, "status", "--porcelain=v1", "--untracked-files=all"); got != "" {
		t.Fatalf("落成的仓库工作区不干净:\n%s", got)
	}
	if got := gitAt(t, git, placed, "cat-file", "-t", second); got != "commit" {
		t.Fatalf("落成的仓库里 %s 是 %q", second, got)
	}
	content, err := os.ReadFile(filepath.Join(placed, "app.txt"))
	if err != nil {
		t.Fatalf("落成的仓库里没有 app.txt: %v", err)
	}
	if string(content) != "second commit\n" {
		t.Fatalf("app.txt 的内容是 %q", content)
	}
	if len(placed) == 0 || filepath.Base(placed) != "app" {
		t.Fatalf("落成的路径是 %q", placed)
	}

	// Idempotent: the same bundle, the same target, nothing is rewritten and
	// nothing is refused.
	repeat, err := distributeBundle(t, node, bundle.Path, root, target, resolved)
	if err != nil {
		t.Fatalf("第二次分发调用失败: %v", err)
	}
	if repeat.Error != "" {
		t.Fatalf("重复分发被拒绝: code=%q error=%q", repeat.Code, repeat.Error)
	}
	if repeat.Head != second || repeat.Branch != PinBranch {
		t.Fatalf("重复分发之后 HEAD=%q 分支=%q", repeat.Head, repeat.Branch)
	}
	if repeat.Distributed == nil || repeat.Distributed.Changed || !repeat.Distributed.Verified {
		t.Fatalf("重复分发的结论不对: %+v", repeat.Distributed)
	}
	if got := gitAt(t, git, placed, "rev-parse", "HEAD"); got != second {
		t.Fatalf("重复分发之后 HEAD 漂移成 %s", got)
	}

	// A new commit on the source: a fresh bundle carries the new object, the new
	// target receives it, and the old target refuses instead of moving.
	third := commitFile(t, git, repo, "app.txt", "third commit\n", "third")
	resolved3, err := f.Resolve(ctx, in)
	if err != nil {
		t.Fatalf("Resolve 失败: %v", err)
	}
	if resolved3 != third {
		t.Fatalf("Resolve 得到 %s，期望 %s", resolved3, third)
	}
	bundle3, err := f.Bundle(ctx, in, resolved3)
	if err != nil {
		t.Fatalf("Bundle 失败: %v", err)
	}
	defer os.Remove(bundle3.Path)

	freshTarget := filepath.Join(root, "repos", "app-next")
	resp3, err := distributeBundle(t, node, bundle3.Path, root, freshTarget, resolved3)
	if err != nil {
		t.Fatalf("第三次分发调用失败: %v", err)
	}
	if resp3.Error != "" {
		t.Fatalf("新提交分发被拒绝: code=%q error=%q", resp3.Code, resp3.Error)
	}
	if resp3.Head != third || resp3.Branch != PinBranch {
		t.Fatalf("新提交的分发结论是 HEAD=%q 分支=%q", resp3.Head, resp3.Branch)
	}
	next := resp3.Distributed.Path
	if got := gitAt(t, git, next, "rev-parse", "HEAD"); got != third {
		t.Fatalf("新仓库的 HEAD 是 %s，期望 %s", got, third)
	}
	if got := gitAt(t, git, next, "symbolic-ref", "--short", "HEAD"); got != PinBranch {
		t.Fatalf("新仓库的分支是 %s，期望 %s", got, PinBranch)
	}

	// And the first target: the newer commit must not overwrite it.
	stale, err := distributeBundle(t, node, bundle3.Path, root, target, resolved3)
	if err != nil {
		t.Fatalf("分发调用失败: %v", err)
	}
	if stale.Code != nodeagent.CodeHeadMismatch {
		t.Fatalf("旧目标收到新提交应当因 HEAD 不符被拒，得到 code=%q error=%q", stale.Code, stale.Error)
	}
	if got := gitAt(t, git, placed, "rev-parse", "HEAD"); got != second {
		t.Fatalf("被拒之后旧仓库的 HEAD 变成了 %s", got)
	}
}

// distributeBundle runs one node agent distribute call over a bundle file.
func distributeBundle(t *testing.T, node *nodeagent.Node, bundlePath, root, target, oid string) (nodeagent.Response, error) {
	t.Helper()
	payload, err := os.Open(bundlePath)
	if err != nil {
		return nodeagent.Response{}, err
	}
	defer payload.Close()
	req := nodeagent.Request{
		Action: nodeagent.ActionDistribute,
		Root:   root,
		Path:   target,
		OID:    oid,
		SHA256: bundleDigest(t, bundlePath),
	}
	return node.Handle(context.Background(), req, payload), nil
}

// TestDistributeRefusesADirtyTargetAndKeepsIt checks the other half of R10: a
// work tree with something in it is reported, not cleaned.
func TestDistributeRefusesADirtyTargetAndKeepsIt(t *testing.T) {
	git := testGit(t)
	dirs := newManagedDirs(t)
	repo := filepath.Join(dirs.sources, "dirty")
	head := initRepo(t, git, repo)

	f := dirs.fetcher(t)
	ctx := context.Background()
	bundle, err := f.Bundle(ctx, FetchInput{Remote: repo, Ref: head}, head)
	if err != nil {
		t.Fatalf("Bundle 失败: %v", err)
	}
	defer os.Remove(bundle.Path)

	node := &nodeagent.Node{Home: t.TempDir(), GitBin: git}
	root := filepath.Join(t.TempDir(), "root")
	target := filepath.Join(root, "repos", "dirty")
	resp, err := distributeBundle(t, node, bundle.Path, root, target, head)
	if err != nil || resp.Error != "" {
		t.Fatalf("分发失败: err=%v code=%q error=%q", err, resp.Code, resp.Error)
	}
	placed := resp.Distributed.Path

	// Somebody edits the work tree.
	edited := filepath.Join(placed, "README.md")
	if err := os.WriteFile(edited, []byte("uncommitted work\n"), 0o644); err != nil {
		t.Fatalf("写不了 %s: %v", edited, err)
	}
	if err := os.WriteFile(filepath.Join(placed, "notes.txt"), []byte("scratch\n"), 0o644); err != nil {
		t.Fatalf("写不了 notes.txt: %v", err)
	}

	dirty, err := distributeBundle(t, node, bundle.Path, root, target, head)
	if err != nil {
		t.Fatalf("分发调用失败: %v", err)
	}
	if dirty.Code != nodeagent.CodeDirDirty {
		t.Fatalf("脏工作区应当被拒绝，得到 code=%q error=%q", dirty.Code, dirty.Error)
	}
	if dirty.Dirty {
		t.Fatal("被拒的响应不该报告 dirty=false 以外的结论")
	}
	// The scene is kept: neither the edit nor the extra file is touched.
	content, err := os.ReadFile(edited)
	if err != nil || string(content) != "uncommitted work\n" {
		t.Fatalf("被拒之后 README.md 被改动了: %q (err=%v)", content, err)
	}
	if _, err := os.Stat(filepath.Join(placed, "notes.txt")); err != nil {
		t.Fatalf("被拒之后 notes.txt 不见了: %v", err)
	}
	if got := gitAt(t, git, placed, "rev-parse", "HEAD"); got != head {
		t.Fatalf("被拒之后 HEAD 变成了 %s", got)
	}
}

// TestDistributeRefusesAWrongDigestBeforeAnythingIsWritten checks that a bundle
// that does not match the digest in the request creates nothing at all.
func TestDistributeRefusesAWrongDigestBeforeAnythingIsWritten(t *testing.T) {
	git := testGit(t)
	dirs := newManagedDirs(t)
	repo := filepath.Join(dirs.sources, "digest")
	head := initRepo(t, git, repo)

	f := dirs.fetcher(t)
	ctx := context.Background()
	bundle, err := f.Bundle(ctx, FetchInput{Remote: repo, Ref: head}, head)
	if err != nil {
		t.Fatalf("Bundle 失败: %v", err)
	}
	defer os.Remove(bundle.Path)

	payload, err := os.Open(bundle.Path)
	if err != nil {
		t.Fatalf("打不开 bundle: %v", err)
	}
	defer payload.Close()
	root := filepath.Join(t.TempDir(), "root")
	target := filepath.Join(root, "repos", "digest")
	resp := (&nodeagent.Node{Home: t.TempDir(), GitBin: git}).Handle(ctx, nodeagent.Request{
		Action: nodeagent.ActionDistribute,
		Root:   root,
		Path:   target,
		OID:    head,
		SHA256: strings.Repeat("0", 64),
	}, payload)
	if resp.Code != nodeagent.CodeDigestMismatch {
		t.Fatalf("摘要不符应当被拒，得到 code=%q error=%q", resp.Code, resp.Error)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("摘要不符却建出了目标 %s（err=%v）", target, err)
	}
}

// ---------------------------------------------------------------------------
// The source policy
// ---------------------------------------------------------------------------

func TestValidateRemote(t *testing.T) {
	allowed := []struct {
		remote string
		kind   remoteKind
	}{
		{"https://github.com/org/repo.git", remoteHTTPS},
		{"https://git.example.com:8443/org/repo.git", remoteHTTPS},
		{"ssh://git@github.com/org/repo.git", remoteSSH},
		{"ssh://git@git.example.com:2222/org/repo.git", remoteSSH},
		{"git@github.com:org/repo.git", remoteSSH},
		{"git@github.com:/srv/git/repo.git", remoteSSH},
		{"/srv/luwu-managed/sources/app", remoteLocal},
		// A directory the operator made under DIR/sources may be called
		// anything a directory may be called; the path is only ever an argv
		// word, so a space in it is a space in a name.
		{"/srv/luwu-managed/sources/a b", remoteLocal},
		{"/srv/luwu managed/sources/app", remoteLocal},
	}
	for _, tc := range allowed {
		got, err := ValidateRemote(tc.remote)
		if err != nil {
			t.Errorf("ValidateRemote(%q) 被拒绝: %v", tc.remote, err)
			continue
		}
		if got != tc.remote {
			t.Errorf("ValidateRemote(%q) 改写了地址: %q", tc.remote, got)
		}
		src, perr := parseRemote(tc.remote)
		if perr != nil {
			t.Errorf("parseRemote(%q) 失败: %v", tc.remote, perr)
			continue
		}
		if src.Kind != tc.kind {
			t.Errorf("parseRemote(%q) 的类型是 %s，期望 %s", tc.remote, src.Kind, tc.kind)
		}
	}

	refused := []string{
		"",
		"   ",
		"-https://github.com/org/repo.git",
		"--upload-pack=sh",
		"http://github.com/org/repo.git",
		"git://github.com/org/repo.git",
		"file:///etc/passwd",
		"file:///srv/luwu-managed/sources/app",
		"ftp://git.example.com/org/repo.git",
		"ext::sh -c id",
		"fd::3",
		"helper::whatever",
		// A credential in a URL is a credential in a log line.
		"https://user:secret@github.com/org/repo.git",
		"https://token@github.com/org/repo.git",
		"https://@github.com/org/repo.git",
		"ssh://git:secret@github.com/org/repo.git",
		// Query and fragment are where a token gets smuggled.
		"https://github.com/org/repo.git?token=secret",
		"https://github.com/org/repo.git#main",
		"https://github.com/org/repo.git?",
		"ssh://git@github.com/org/repo.git?x=1",
		// Not a repository.
		"https://github.com",
		"https://github.com/",
		"ssh://git@github.com",
		"repo.git",
		"./repo.git",
		"../repo.git",
		"/srv/luwu-managed/sources/../keys",
		"/srv/luwu-managed/sources/./app",
		"/srv/luwu-managed/sources//app",
		"/srv/luwu-managed/sources/app\x00",
		// A space is a name in a local path and nowhere else: a URL and an
		// scp-like path are read by parsers that split at it, and a control
		// character is nobody's name — not even in sources/.
		"https://github.com/org/repo name.git",
		"ssh://git@github.com/org/repo name.git",
		"git@github.com:org/repo name.git",
		"/srv/luwu-managed/sources/a\tb",
		"/srv/luwu-managed/sources/a\nb",
		"git@github.com:../repo.git",
		"git@github.com:.repo.git",
		"git@github.com:-repo.git",
		"git@github.com:org/repo.git';id",
		"-git@github.com:org/repo.git",
		"@" + "github.com:org/repo.git",
		"git@" + ":org/repo.git",
		"git@github.com:",
		"git@github.com",
		"git@-bad.example.com:org/repo.git",
	}
	for _, remote := range refused {
		if got, err := ValidateRemote(remote); err == nil {
			t.Errorf("ValidateRemote(%q) 应当被拒绝，却通过了（%q）", remote, got)
		} else if !errors.Is(err, GitError) {
			t.Errorf("ValidateRemote(%q) 的错误不是 GitError: %v", remote, err)
		}
	}
}

func TestValidateRef(t *testing.T) {
	oid := strings.Repeat("abcdef0123", 4)
	if got, isOID, err := ValidateRef(strings.ToUpper(oid)); err != nil || !isOID || got != oid {
		t.Errorf("完整对象 ID 应当被接受并小写化: got=%q isOID=%v err=%v", got, isOID, err)
	}
	for _, ref := range []string{"main", "release/1.2.3", "feature_x-1", "v1.0.0", "refs/heads/main"} {
		if got, isOID, err := ValidateRef(ref); err != nil || isOID || got != ref {
			t.Errorf("ValidateRef(%q) = %q, %v, %v", ref, got, isOID, err)
		}
	}
	unsafe := []string{
		"", " ", "-main", "--upload-pack=sh", "refs/heads/main..other", "main@{1}",
		"main^", "main~1", "refs/heads/main:other", "main*", "main?x", "main[0]",
		"/main", "main/", "main.lock", "a b", "main\\x", "main\x01",
		strings.Repeat("a", 201),
	}
	for _, ref := range unsafe {
		if got, _, err := ValidateRef(ref); err == nil {
			t.Errorf("ValidateRef(%q) 应当被拒绝，却得到 %q", ref, got)
		} else if !errors.Is(err, GitError) {
			t.Errorf("ValidateRef(%q) 的错误不是 GitError: %v", ref, err)
		}
	}
}

func TestIsFullOID(t *testing.T) {
	cases := map[string]bool{
		strings.Repeat("a", 40):  true,
		strings.Repeat("0", 64):  true,
		strings.Repeat("A", 40):  false,
		strings.Repeat("g", 40):  false,
		strings.Repeat("a", 39):  false,
		strings.Repeat("a", 41):  false,
		strings.Repeat("a", 63):  false,
		strings.Repeat("a", 128): false,
		"":                       false,
	}
	for value, want := range cases {
		if got := IsFullOID(value); got != want {
			t.Errorf("IsFullOID(%q) = %v，期望 %v", value, got, want)
		}
	}
}

// TestLocalSourceOnlyReadsManagedSources checks the offline rule: a local
// repository is only ever a directory the operator staged under DIR/sources.
func TestLocalSourceOnlyReadsManagedSources(t *testing.T) {
	git := testGit(t)
	dirs := newManagedDirs(t)
	repo := filepath.Join(dirs.sources, "app")
	head := initRepo(t, git, repo)

	// Somewhere else on this machine, which no request may name.
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	initRepo(t, git, elsewhere)
	// A link inside sources that points out of sources, and one that stays in.
	escape := filepath.Join(dirs.sources, "escape")
	if err := os.Symlink(elsewhere, escape); err != nil {
		t.Fatalf("建不了符号链接: %v", err)
	}
	inside := filepath.Join(dirs.sources, "inside-link")
	if err := os.Symlink(repo, inside); err != nil {
		t.Fatalf("建不了符号链接: %v", err)
	}
	// A plain directory under sources that is not a repository: the boundary is
	// the directory, and git itself decides whether it is a repository.
	notRepo := filepath.Join(dirs.sources, "plain")
	if err := os.MkdirAll(notRepo, 0o755); err != nil {
		t.Fatalf("建不了目录: %v", err)
	}

	f := dirs.fetcher(t)
	ctx := context.Background()

	// The staged repository resolves, and a fetch through it works.
	got, err := f.Resolve(ctx, FetchInput{Remote: repo, Ref: "main"})
	if err != nil {
		t.Fatalf("托管 sources/ 下的仓库应当可用: %v", err)
	}
	if got != head {
		t.Fatalf("Resolve 得到 %s，期望 %s", got, head)
	}
	// A link that stays inside sources is followed, and what comes back is the
	// resolved directory.
	src, _, _, err := f.resolveSource(ctx, FetchInput{Remote: inside})
	if err != nil {
		t.Fatalf("指向 sources/ 内的符号链接应当可用: %v", err)
	}
	resolvedRepo, rerr := filepath.EvalSymlinks(repo)
	if rerr != nil {
		t.Fatalf("解析不了 %s: %v", repo, rerr)
	}
	if src.Value != resolvedRepo {
		t.Fatalf("离线来源被解析成 %q，期望 %q", src.Value, resolvedRepo)
	}

	refused := []string{
		filepath.Join(dirs.dir, KeysDir),       // 托管目录里，但不在 sources/ 之下
		dirs.dir,                               // 托管目录本身
		dirs.sources,                           // sources/ 本身不叫"在它之下"
		elsewhere,                              // 任意本地路径
		escape,                                 // 符号链接逃出 sources/
		filepath.Join(dirs.sources, "missing"), // 不存在的路径
		filepath.Join(dirs.sources, "..", "keys"),
		// The root is spelled plainly — there is no segment in it to refuse —
		// and it is still not a repository under sources/.
		"/",
		// A blank is allowed in a directory name under sources, which is not
		// the same as allowing it anywhere: this one is outside.
		filepath.Join(t.TempDir(), "spaced dir", "app"),
	}
	for _, remote := range refused {
		if _, rerr := f.Resolve(ctx, FetchInput{Remote: remote, Ref: "main"}); rerr == nil {
			t.Errorf("离线来源 %q 应当被拒绝", remote)
		} else if !errors.Is(rerr, GitError) {
			t.Errorf("离线来源 %q 的错误不是 GitError: %v", remote, rerr)
		}
	}

	// A local source never needs a credential, and never accepts one.
	if _, _, _, err := f.resolveSource(ctx, FetchInput{Remote: repo, CredentialRef: "agent"}); !errors.Is(err, GitError) {
		t.Errorf("离线来源带凭据引用应当被拒绝: %v", err)
	}

	// No managed directory at all — a fetcher built some other way — means no
	// offline source, not "any path".
	blind := dirs.fetcherWith(t, nil)
	if _, err := blind.Resolve(ctx, FetchInput{Remote: repo, Ref: "main"}); !errors.Is(err, GitError) {
		t.Errorf("没有托管目录时离线来源应当被拒绝: %v", err)
	}

	// A `file://` URL is refused even when it names a path inside sources.
	if _, err := f.Resolve(ctx, FetchInput{Remote: "file://" + repo, Ref: "main"}); !errors.Is(err, GitError) {
		t.Errorf("file:// 应当被拒绝: %v", err)
	}
}

// TestHTTPSNeverCarriesACredential checks the two halves of the HTTPS rule: no
// credential reference is accepted for it, and nothing in the environment can
// ask for a password.
func TestHTTPSNeverCarriesACredential(t *testing.T) {
	dirs := newManagedDirs(t)
	f := dirs.fetcher(t)
	ctx := context.Background()

	// Without a credential reference the source is accepted as far as the policy
	// goes; the fetch itself would need the network and is not attempted here.
	src, env, detail, err := f.resolveSource(ctx, FetchInput{Remote: "https://git.example.invalid/org/app.git"})
	if err != nil {
		t.Fatalf("公共 HTTPS 来源应当通过策略: %v", err)
	}
	if src.Kind != remoteHTTPS || detail != "" {
		t.Fatalf("HTTPS 来源的类型是 %s，凭据说明是 %q", src.Kind, detail)
	}
	if len(env) != 1 || env[0] != "GIT_ALLOW_PROTOCOL=https" {
		t.Fatalf("HTTPS 来源的环境是 %v", env)
	}

	// With one, it is refused: a token would have to travel in a URL, on a
	// command line or through an askpass helper, and this service does none of
	// those.
	for _, ref := range []string{"agent", "github-token", "deploy-key"} {
		if _, _, _, err := f.resolveSource(ctx, FetchInput{
			Remote: "https://git.example.invalid/org/app.git", CredentialRef: ref,
		}); !errors.Is(err, GitError) {
			t.Errorf("HTTPS 来源带凭据引用 %q 应当被拒绝: %v", ref, err)
		}
	}
}

// TestSSHSourceNeedsACredentialReferenceAndAStrictCommand covers the SSH half:
// no credential reference, no SSH; and the command it does produce carries the
// managed known_hosts, no user configuration and no default identity.
func TestSSHSourceNeedsACredentialReferenceAndAStrictCommand(t *testing.T) {
	dirs := newManagedDirs(t)
	f := dirs.fetcher(t)
	ctx := context.Background()
	in := FetchInput{Remote: "ssh://git@git.example.invalid/org/app.git"}

	if _, _, _, err := f.resolveSource(ctx, in); !errors.Is(err, GitError) {
		t.Fatalf("SSH 来源没有凭据引用应当被拒绝: %v", err)
	}
	// scp-like form is the same rule.
	if _, _, _, err := f.resolveSource(ctx, FetchInput{Remote: "git@git.example.invalid:org/app.git"}); !errors.Is(err, GitError) {
		t.Fatalf("scp 形式的 SSH 来源没有凭据引用应当被拒绝: %v", err)
	}

	// Without DIR/git_known_hosts there is nothing to verify a host key against,
	// so the reference is refused rather than handed to ssh to fail later.
	withRef := FetchInput{Remote: in.Remote, CredentialRef: "agent"}
	if _, _, _, err := f.resolveSource(ctx, withRef); !errors.Is(err, GitError) {
		t.Fatalf("没有 git_known_hosts 时 SSH 来源应当被拒绝: %v", err)
	}

	knownHosts := filepath.Join(dirs.dir, GitKnownHosts)
	if err := os.WriteFile(knownHosts, []byte("git.example.invalid ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExample\n"), 0o600); err != nil {
		t.Fatalf("写不了 %s: %v", knownHosts, err)
	}
	realKnown, err := filepath.EvalSymlinks(knownHosts)
	if err != nil {
		t.Fatalf("解析不了 %s: %v", knownHosts, err)
	}

	// The agent form: the agent is named explicitly and no identity file is
	// ever offered.
	_, env, detail, err := f.resolveSource(ctx, withRef)
	if err != nil {
		t.Fatalf("有了 git_known_hosts 之后 SSH 来源应当通过策略: %v", err)
	}
	if detail != "ssh-agent" {
		t.Fatalf("凭据说明是 %q", detail)
	}
	if len(env) != 3 || env[0] != "GIT_ALLOW_PROTOCOL=ssh" {
		t.Fatalf("SSH 来源的环境是 %v", env)
	}
	command := envValue(env, "GIT_SSH_COMMAND")
	if command == "" {
		t.Fatalf("SSH 来源的环境里没有 GIT_SSH_COMMAND: %v", env)
	}
	if got := envValue(env, "GIT_SSH_VARIANT"); got != "ssh" {
		t.Fatalf("GIT_SSH_VARIANT 是 %q", got)
	}
	mustContain(t, command,
		"-F "+os.DevNull,
		"BatchMode=yes",
		"StrictHostKeyChecking=yes",
		"UserKnownHostsFile="+realKnown,
		"GlobalKnownHostsFile="+os.DevNull,
		"IdentitiesOnly=no",
		"IdentityAgent=SSH_AUTH_SOCK",
		"IdentityFile=none",
		"ForwardAgent=no",
		"PermitLocalCommand=no",
		"ProxyCommand=none",
		"ClearAllForwardings=yes",
		"ControlMaster=no",
		"RequestTTY=no",
	)
	mustNotContain(t, command, "id_rsa", "id_ed25519", "StrictHostKeyChecking=no",
		"UserKnownHostsFile=/dev/null", "ForwardAgent=yes")

	// The key form: exactly one identity, and the agent off.
	keyPath := filepath.Join(dirs.dir, KeysDir, "deploy")
	if err := os.WriteFile(keyPath, []byte("not a real key\n"), 0o600); err != nil {
		t.Fatalf("写不了 %s: %v", keyPath, err)
	}
	realKey, err := filepath.EvalSymlinks(keyPath)
	if err != nil {
		t.Fatalf("解析不了 %s: %v", keyPath, err)
	}
	_, kenv, kdetail, err := f.resolveSource(ctx, FetchInput{Remote: in.Remote, CredentialRef: "deploy"})
	if err != nil {
		t.Fatalf("托管密钥凭据应当通过策略: %v", err)
	}
	if kdetail != "managed key deploy" {
		t.Fatalf("凭据说明是 %q", kdetail)
	}
	kcommand := envValue(kenv, "GIT_SSH_COMMAND")
	mustContain(t, kcommand, "IdentitiesOnly=yes", "IdentityAgent=none", "IdentityFile="+realKey)
	mustNotContain(t, kcommand, "identityagent=ssh_auth_sock", "IdentitiesOnly=no")
	if strings.Contains(kdetail, realKey) {
		t.Fatalf("凭据说明里带了密钥路径: %q", kdetail)
	}

	// A key file anybody can read is refused: a credential with wide
	// permissions is a credential that leaked somewhere.
	loose := filepath.Join(dirs.dir, KeysDir, "loose")
	if err := os.WriteFile(loose, []byte("not a real key\n"), 0o644); err != nil {
		t.Fatalf("写不了 %s: %v", loose, err)
	}
	if _, _, _, err := f.resolveSource(ctx, FetchInput{Remote: in.Remote, CredentialRef: "loose"}); !errors.Is(err, GitError) {
		t.Fatalf("权限过宽的密钥应当被拒绝: %v", err)
	}

	// A credential reference is a name, not a path.
	for _, ref := range []string{"../keys/deploy", "keys/deploy", "deploy/../x", "de ploy", "-deploy", ".hidden", "a..b"} {
		if _, _, _, err := f.resolveSource(ctx, FetchInput{Remote: in.Remote, CredentialRef: ref}); !errors.Is(err, GitError) {
			t.Errorf("凭据引用 %q 应当被拒绝", ref)
		}
	}

	// A link under keys that leaves the managed directory is refused: it would
	// turn "the key named in the interface" into any file this service can read.
	outside := filepath.Join(t.TempDir(), "outside-key")
	if err := os.WriteFile(outside, []byte("not a real key\n"), 0o600); err != nil {
		t.Fatalf("写不了 %s: %v", outside, err)
	}
	if err := os.Symlink(outside, filepath.Join(dirs.dir, KeysDir, "escaping")); err != nil {
		t.Fatalf("建不了符号链接: %v", err)
	}
	if _, _, _, err := f.resolveSource(ctx, FetchInput{Remote: in.Remote, CredentialRef: "escaping"}); !errors.Is(err, GitError) {
		t.Fatalf("指向托管目录之外的密钥链接应当被拒绝: %v", err)
	}
}

// TestCredentialEnvIsLimitedToTheSSHCommand checks that a credential source is
// not a way to hand git anything else: a config path, an askpass helper or a
// second transport is refused, and the refusal names the variable without
// echoing its value.
func TestCredentialEnvIsLimitedToTheSSHCommand(t *testing.T) {
	dirs := newManagedDirs(t)
	ctx := context.Background()
	in := FetchInput{Remote: "ssh://git@git.example.invalid/org/app.git", CredentialRef: "agent"}

	cases := []struct {
		name string
		env  []string
	}{
		{"askpass", []string{"GIT_ASKPASS=/run/secret-token-value"}},
		{"config", []string{"GIT_CONFIG_GLOBAL=/home/someone/.gitconfig"}},
		{"transport", []string{"GIT_ALLOW_PROTOCOL=file:https:ssh"}},
		{"not a pair", []string{"GIT_SSH_COMMAND"}},
		{"empty key", []string{"=value"}},
		{"a second variable", []string{"GIT_SSH_COMMAND=ssh", "SSH_AUTH_SOCK=/tmp/sock"}},
	}
	for _, tc := range cases {
		creds := staticCredentialSource{cred: GitCredential{Env: tc.env, Detail: "test"}}
		f := dirs.fetcherWith(t, creds)
		_, _, _, err := f.resolveSource(ctx, in)
		if !errors.Is(err, GitError) {
			t.Errorf("%s: 凭据来源返回 %v 应当被拒绝，得到 %v", tc.name, tc.env, err)
			continue
		}
		if strings.Contains(err.Error(), "secret-token-value") {
			t.Errorf("%s: 拒绝说明里回显了凭据内容: %v", tc.name, err)
		}
	}

	// The two variables that do name the ssh command are accepted.
	ok := staticCredentialSource{cred: GitCredential{
		Env:    []string{"GIT_SSH_COMMAND=ssh -F /dev/null", "GIT_SSH_VARIANT=ssh"},
		Detail: "test",
	}}
	f := dirs.fetcherWith(t, ok)
	_, env, _, err := f.resolveSource(ctx, in)
	if err != nil {
		t.Fatalf("正常的凭据环境应当通过: %v", err)
	}
	if envValue(env, "GIT_SSH_COMMAND") != "ssh -F /dev/null" {
		t.Fatalf("凭据环境没有被带上: %v", env)
	}

	// No credential source at all: a private source cannot be reached, and it
	// says so instead of trying.
	blind := dirs.fetcherWith(t, nil)
	if _, _, _, err := blind.resolveSource(ctx, in); !errors.Is(err, GitError) {
		t.Fatalf("没有凭据来源时 SSH 来源应当被拒绝: %v", err)
	}
}

type staticCredentialSource struct {
	cred GitCredential
	err  error
}

func (s staticCredentialSource) GitCredential(context.Context, string) (GitCredential, error) {
	return s.cred, s.err
}

func TestDirCredentialSourceLeavesAnEmptyReferenceEmpty(t *testing.T) {
	got, err := DirCredentialSource{Dir: t.TempDir()}.GitCredential(context.Background(), "  ")
	if err != nil {
		t.Fatalf("空凭据引用不该报错: %v", err)
	}
	if len(got.Env) != 0 || got.Detail != "" {
		t.Fatalf("空凭据引用应当什么都不返回: %+v", got)
	}
	// And a reference with no managed directory cannot be resolved to anything.
	if _, err := (DirCredentialSource{}).GitCredential(context.Background(), "agent"); !errors.Is(err, GitError) {
		t.Fatalf("没有托管目录时凭据引用应当被拒绝: %v", err)
	}
}

// shellWords splits one GIT_SSH_COMMAND the way the shell git hands it to does.
// `eval "set -- $1"` is the shell's own parse of that text — quoting, escapes
// and all — and printf writes one NUL after every word, so a word that holds a
// space stays one word here. This is the only honest way to ask what ssh
// receives: strings.Fields would cut a quoted path in half and call the halves
// a finding.
func shellWords(t *testing.T, command string) []string {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("没有可用的 sh，跳过 shell 解析测试")
	}
	const script = `eval "set -- $1" || exit 1
for w in "$@"; do printf '%s\0' "$w"; done`
	out, err := exec.Command(sh, "-c", script, "sh", command).Output()
	if err != nil {
		t.Fatalf("shell 解析不了这条命令 %q: %v", command, err)
	}
	if len(out) == 0 {
		return nil
	}
	words := strings.Split(string(out), "\x00")
	return words[:len(words)-1]
}

// sshOptions collects the `-o` words the shell produced, keyed by keyword. The
// value is what ssh is handed after `=`, quotes and all, so the quoting ssh's
// own parser needs can be asserted on the very word ssh reads.
func sshOptions(words []string) map[string]string {
	out := map[string]string{}
	for i := 0; i+1 < len(words); i++ {
		if words[i] != "-o" {
			continue
		}
		if keyword, value, ok := strings.Cut(words[i+1], "="); ok {
			out[keyword] = value
		}
	}
	return out
}

// sshParsedOptions has the real ssh read one command's words: `ssh -G` prints
// the configuration it parsed and connects nowhere, and -F /dev/null means no
// configuration of this machine is read. What comes back is ssh's own reading
// of those words, which is what decides whether a path with a space in it is
// one value or two.
func sshParsedOptions(t *testing.T, words []string) string {
	t.Helper()
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("没有可用的 ssh，跳过选项解析测试")
	}
	if len(words) == 0 || words[0] != "ssh" {
		t.Fatalf("命令不是以 ssh 开头: %v", words)
	}
	argv := append([]string{"-G"}, words[1:]...)
	argv = append(argv, "git.example.invalid")
	cmd := exec.Command(ssh, argv...)
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir(), "LC_ALL=C")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || stderr.Len() != 0 {
		t.Fatalf("ssh -G 不认这条命令: %v\nstderr: %s\nargv: %v", err, stderr.String(), argv)
	}
	return string(out)
}

// sshDumpValue reads one option out of an `ssh -G` dump. The value comes back
// as ssh printed it: a boolean is `yes`/`no` in some versions and
// `true`/`false` in others, so a caller asserts on the meaning, never on the
// spelling.
func sshDumpValue(parsed, keyword string) (string, bool) {
	for _, line := range strings.Split(parsed, "\n") {
		if rest, ok := strings.CutPrefix(line, keyword+" "); ok {
			return strings.TrimSpace(rest), true
		}
	}
	return "", false
}

// sshDumpOn reports whether `ssh -G` printed one option as on.
func sshDumpOn(parsed, keyword string) bool {
	value, ok := sshDumpValue(parsed, keyword)
	if !ok {
		return false
	}
	switch value {
	case "yes", "true", "on":
		return true
	}
	return false
}

// TestGitSSHCommandQuotesPathsInOneWord covers the two layers of quoting. git
// runs GIT_SSH_COMMAND through a shell and ssh splits what follows `Keyword=`
// again with its own word splitter, so a directory name with a space, a quote,
// a dollar sign or a backtick has to arrive at ssh as one argument carrying one
// value — and no layer may expand a byte of it.
func TestGitSSHCommandQuotesPathsInOneWord(t *testing.T) {
	known := "/srv/luwu managed/git_known_hosts"
	key := "/srv/luwu managed/keys/it's a key$HOME"
	command, err := gitSSHCommand(known, key)
	if err != nil {
		t.Fatalf("gitSSHCommand 失败: %v", err)
	}

	// What the shell makes of the string is what ssh receives.
	words := shellWords(t, command)
	options := sshOptions(words)
	// ssh reads the value through its own splitter, so the space has to sit
	// inside quotes ssh itself sees: a bare space is the start of a second file
	// for UserKnownHostsFile and a fatal "extra arguments" for IdentityFile. A
	// single quote in the value is why the double-quoted form is used there.
	if got, want := options["UserKnownHostsFile"], "'"+known+"'"; got != want {
		t.Errorf("UserKnownHostsFile 的值是 %q，期望 %q:\n%s", got, want, command)
	}
	if got, want := options["IdentityFile"], `"`+key+`"`; got != want {
		t.Errorf("IdentityFile 的值是 %q，期望 %q:\n%s", got, want, command)
	}
	if strings.Contains(command, "IdentityFile=/srv") {
		t.Fatalf("密钥路径没有被引用成一个词:\n%s", command)
	}

	// ssh is the judge of what those words mean: it parses the very argv the
	// shell produced and reports both paths as single values.
	parsed := sshParsedOptions(t, words)
	mustContain(t, parsed,
		"userknownhostsfile "+known+"\n",
		"identityfile "+key+"\n",
	)
	// And the settings that make this command strict are the ones ssh parsed.
	// They are read as on/off: the dump spells a boolean one way on one version
	// and another way on the next.
	for _, keyword := range []string{
		"batchmode", "stricthostkeychecking", "identitiesonly", "clearallforwardings",
	} {
		if !sshDumpOn(parsed, keyword) {
			t.Errorf("ssh -G 里 %s 没有打开:\n%s", keyword, parsed)
		}
	}
	for _, keyword := range []string{
		"forwardagent", "forwardx11", "forwardx11trusted", "permitlocalcommand",
		"requesttty", "tunnel", "controlmaster", "hashknownhosts", "updatehostkeys",
	} {
		if sshDumpOn(parsed, keyword) {
			t.Errorf("ssh -G 里 %s 应当是关的:\n%s", keyword, parsed)
		}
	}

	// The quotes are what makes the difference: the same value without them is
	// a different option to ssh. IdentityFile takes exactly one value, so the
	// bare path is refused — the control for a quoting that went missing.
	if ssh, serr := exec.LookPath("ssh"); serr == nil {
		bare := exec.Command(ssh, "-G", "-F", os.DevNull, "-o", "IdentityFile="+key, "git.example.invalid")
		if out, berr := bare.CombinedOutput(); berr == nil {
			t.Errorf("没有引号的路径 ssh 也接受了: %s", out)
		}
	}

	// Nothing in a path is expanded by anything: the shell sees only the
	// quoting around the word, so a substitution that went through would show
	// in the words the shell produced.
	sub := "/srv/$(id -u)/git_known_hosts"
	tick := "/srv/`id -u`/keys/$HOME"
	hostile, herr := gitSSHCommand(sub, tick)
	if herr != nil {
		t.Fatalf("gitSSHCommand 失败: %v", herr)
	}
	hostileOptions := sshOptions(shellWords(t, hostile))
	if got, want := hostileOptions["UserKnownHostsFile"], "'"+sub+"'"; got != want {
		t.Errorf("命令替换在 shell 层被执行了: %q，期望 %q", got, want)
	}
	if got, want := hostileOptions["IdentityFile"], "'"+tick+"'"; got != want {
		t.Errorf("变量或命令替换在 shell 层被执行了: %q，期望 %q", got, want)
	}

	// A backslash and a leading `#` are the two remaining things ssh reads as
	// syntax inside a value: ssh escapes with the one and comments with the
	// other, so both have to survive the round trip as themselves.
	slash := "/srv/luwu\\managed/keys#1"
	hashed := "#not-a-comment/known_hosts"
	odd, oerr := gitSSHCommand(hashed, slash)
	if oerr != nil {
		t.Fatalf("gitSSHCommand 失败: %v", oerr)
	}
	oddWords := shellWords(t, odd)
	oddOptions := sshOptions(oddWords)
	if got, want := oddOptions["UserKnownHostsFile"], "'"+hashed+"'"; got != want {
		t.Errorf("以 # 开头的值没有加引号: %q，期望 %q\n%s", got, want, odd)
	}
	if got, want := oddOptions["IdentityFile"], "'"+strings.ReplaceAll(slash, `\`, `\\`)+"'"; got != want {
		t.Errorf("带反斜杠的值没有被转义: %q，期望 %q\n%s", got, want, odd)
	}
	mustContain(t, sshParsedOptions(t, oddWords),
		"userknownhostsfile "+hashed+"\n",
		"identityfile "+slash+"\n",
	)

	// A value with nothing to quote is passed as it is.
	if got := shellWord("/srv/luwu-managed/keys/deploy"); got != "/srv/luwu-managed/keys/deploy" {
		t.Fatalf("shellWord 改写了普通路径: %q", got)
	}
	if got := sshOptionValue("/srv/luwu-managed/keys/deploy"); got != "/srv/luwu-managed/keys/deploy" {
		t.Fatalf("sshOptionValue 改写了普通路径: %q", got)
	}
	if got := shellWord(""); got != "''" {
		t.Fatalf("shellWord 空值的引用是 %q", got)
	}
	if got := shellWord("a b;rm -rf /"); got != `'a b;rm -rf /'` {
		t.Fatalf("shellWord 没有引用有危险的路径: %q", got)
	}

	// An option value ssh cannot be given — an empty one, or one with a
	// control character — is refused instead of quoted: no quoting makes a
	// newline inside an option mean what the caller intended.
	if _, cerr := gitSSHCommand("", ""); !errors.Is(cerr, GitError) {
		t.Errorf("空的 known_hosts 路径应当被拒绝: %v", cerr)
	}
	if _, cerr := gitSSHCommand("/srv/luwu\ngit_known_hosts", ""); !errors.Is(cerr, GitError) {
		t.Errorf("带换行的 known_hosts 路径应当被拒绝: %v", cerr)
	}
}

func TestLocalSourceWithAManagedDirectoryThatHasASpace(t *testing.T) {
	git := testGit(t)
	base := filepath.Join(t.TempDir(), "managed dir")
	dirs := managedDirs{
		dir:     base,
		sources: filepath.Join(base, SourcesDir),
		cache:   filepath.Join(t.TempDir(), "cache"),
		bundles: filepath.Join(t.TempDir(), "bundles"),
	}
	if err := os.MkdirAll(dirs.sources, 0o700); err != nil {
		t.Fatalf("建不了 %s: %v", dirs.sources, err)
	}
	repo := filepath.Join(dirs.sources, "app")
	head := initRepo(t, git, repo)

	f := dirs.fetcher(t)
	ctx := context.Background()
	got, err := f.Resolve(ctx, FetchInput{Remote: repo, Ref: "main"})
	if err != nil {
		t.Fatalf("带空格的托管目录应当可用: %v", err)
	}
	if got != head {
		t.Fatalf("Resolve 得到 %s，期望 %s", got, head)
	}
	bundle, err := f.Bundle(ctx, FetchInput{Remote: repo, Ref: "main"}, head)
	if err != nil {
		t.Fatalf("Bundle 失败: %v", err)
	}
	defer os.Remove(bundle.Path)
	if bundle.OID != head {
		t.Fatalf("bundle 的提交是 %s，期望 %s", bundle.OID, head)
	}

	// The SSH command built for this directory quotes both paths as one word.
	knownHosts := filepath.Join(dirs.dir, GitKnownHosts)
	if err := os.WriteFile(knownHosts, []byte("git.example.invalid ssh-ed25519 AAAA\n"), 0o600); err != nil {
		t.Fatalf("写不了 %s: %v", knownHosts, err)
	}
	cred, err := DirCredentialSource{Dir: dirs.dir}.GitCredential(ctx, "agent")
	if err != nil {
		t.Fatalf("agent 凭据应当可用: %v", err)
	}
	command := envValue(cred.Env, "GIT_SSH_COMMAND")
	realKnown, rerr := filepath.EvalSymlinks(knownHosts)
	if rerr != nil {
		t.Fatalf("解析不了 %s: %v", knownHosts, rerr)
	}
	// The command for a machine whose managed directory has a space in it: the
	// option is one word for the shell, and one value for ssh's own splitter.
	words := shellWords(t, command)
	if got, want := sshOptions(words)["UserKnownHostsFile"], "'"+realKnown+"'"; got != want {
		t.Fatalf("带空格的 known_hosts 路径没有被引用成一个值: %q，期望 %q\n%s", got, want, command)
	}
	mustContain(t, sshParsedOptions(t, words), "userknownhostsfile "+realKnown+"\n")
}

// ---------------------------------------------------------------------------
// The bundle's own head
// ---------------------------------------------------------------------------

func TestBundleHeadsPinned(t *testing.T) {
	oid := strings.Repeat("a", 40)
	other := strings.Repeat("b", 40)
	cases := []struct {
		name string
		out  string
		want bool
	}{
		{"exactly the pinned branch", oid + " " + PinRef + "\n", true},
		{"no trailing newline", oid + " " + PinRef, true},
		{"another commit", other + " " + PinRef + "\n", false},
		{"another branch", oid + " refs/heads/main\n", false},
		{"the old pin name", oid + " refs/luwu/pin/" + oid + "\n", false},
		{"two heads", oid + " " + PinRef + "\n" + oid + " refs/heads/other\n", false},
		{"a tag beside it", oid + " " + PinRef + "\n" + oid + " refs/tags/v1\n", false},
		{"nothing", "", false},
		{"unreadable line", oid + "\n", false},
		{"three fields", oid + " " + PinRef + " extra\n", false},
	}
	for _, tc := range cases {
		if got := bundleHeadsPinned(tc.out, oid); got != tc.want {
			t.Errorf("%s: bundleHeadsPinned(%q) = %v，期望 %v", tc.name, tc.out, got, tc.want)
		}
	}
}

// fakeGitRunner records every command and answers from a handler, so the exact
// argv and environment of each step can be asserted without a repository.
type fakeGitRunner struct {
	calls  []fakeGitCall
	handle func(argv []string) (gitops.Result, error)
}

type fakeGitCall struct {
	dir  string
	argv []string
	env  []string
}

func (f *fakeGitRunner) Run(_ context.Context, dir string, argv []string, extraEnv []string) (gitops.Result, error) {
	f.calls = append(f.calls, fakeGitCall{
		dir:  dir,
		argv: append([]string(nil), argv...),
		env:  append([]string(nil), extraEnv...),
	})
	if f.handle == nil {
		return gitops.Result{ExitCode: 0}, nil
	}
	return f.handle(argv)
}

func (f *fakeGitRunner) find(prefix ...string) (fakeGitCall, bool) {
	for _, call := range f.calls {
		if len(call.argv) < len(prefix) {
			continue
		}
		match := true
		for i, want := range prefix {
			if call.argv[i] != want {
				match = false
				break
			}
		}
		if match {
			return call, true
		}
	}
	return fakeGitCall{}, false
}

// TestBundlePinsTheCommitOnTheBaselineBranch covers what reaches git: the pin
// ref, the branch the bundle is written from, the transport allowlist and the
// resolved source path.
func TestBundlePinsTheCommitOnTheBaselineBranch(t *testing.T) {
	dirs := newManagedDirs(t)
	repo := filepath.Join(dirs.sources, "app")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("建不了 %s: %v", repo, err)
	}
	resolvedRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatalf("解析不了 %s: %v", repo, err)
	}
	oid := strings.Repeat("a", 40)

	var runner *fakeGitRunner
	runner = &fakeGitRunner{handle: func(argv []string) (gitops.Result, error) {
		switch argv[0] {
		case "cat-file":
			return gitops.Result{ExitCode: 0, Stdout: "commit\n"}, nil
		case "bundle":
			if len(argv) > 2 && argv[1] == "create" {
				if werr := os.WriteFile(argv[2], []byte("fake bundle\n"), 0o600); werr != nil {
					return gitops.Result{}, werr
				}
				return gitops.Result{ExitCode: 0}, nil
			}
			if len(argv) > 1 && argv[1] == "list-heads" {
				return gitops.Result{ExitCode: 0, Stdout: oid + " " + PinRef + "\n"}, nil
			}
		}
		return gitops.Result{ExitCode: 0}, nil
	}}

	f := dirs.fetcher(t)
	f.Runner = runner
	bundle, err := f.Bundle(context.Background(), FetchInput{Remote: repo, Ref: oid}, oid)
	if err != nil {
		t.Fatalf("Bundle 失败: %v", err)
	}
	defer os.Remove(bundle.Path)
	if bundle.OID != oid {
		t.Fatalf("bundle 的提交是 %s", bundle.OID)
	}

	pinCall, ok := runner.find("update-ref")
	if !ok {
		t.Fatalf("没有 pin 这一步: %+v", runner.calls)
	}
	if len(pinCall.argv) != 3 || pinCall.argv[1] != PinRef || pinCall.argv[2] != oid {
		t.Fatalf("pin 的 argv 是 %v，期望 update-ref %s %s", pinCall.argv, PinRef, oid)
	}
	createCall, ok := runner.find("bundle", "create")
	if !ok {
		t.Fatalf("没有 bundle create 这一步: %+v", runner.calls)
	}
	if len(createCall.argv) != 4 || createCall.argv[3] != PinRef {
		t.Fatalf("bundle create 的 argv 是 %v，期望最后是 %s", createCall.argv, PinRef)
	}
	fetchCall, ok := runner.find("fetch")
	if !ok {
		t.Fatalf("没有 fetch 这一步: %+v", runner.calls)
	}
	if got := fetchCall.argv[len(fetchCall.argv)-2]; got != resolvedRepo {
		t.Fatalf("fetch 的远端是 %q，期望解析后的 %q（argv %v）", got, resolvedRepo, fetchCall.argv)
	}
	// The transport of a local source is the only one this command may use.
	if len(fetchCall.env) != 1 || fetchCall.env[0] != "GIT_ALLOW_PROTOCOL=file" {
		t.Fatalf("fetch 的环境是 %v", fetchCall.env)
	}
	if bundle.Detail == "" {
		t.Fatal("bundle 的来源说明是空的")
	}
}

// TestBundleRefusesADriftedBundle covers the read-back: a bundle whose head is
// another commit, another branch, or no single head, is refused and the file is
// removed rather than delivered.
func TestBundleRefusesADriftedBundle(t *testing.T) {
	oid := strings.Repeat("a", 40)
	other := strings.Repeat("b", 40)
	cases := []struct {
		name  string
		heads string
		code  int
	}{
		{"another commit", other + " " + PinRef + "\n", 0},
		{"another branch", oid + " refs/heads/main\n", 0},
		{"the old pin name", oid + " refs/luwu/pin/" + oid + "\n", 0},
		{"two heads", oid + " " + PinRef + "\n" + oid + " refs/heads/other\n", 0},
		{"nothing", "", 0},
		{"list-heads fails", "", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dirs := newManagedDirs(t)
			repo := filepath.Join(dirs.sources, "app")
			if err := os.MkdirAll(repo, 0o755); err != nil {
				t.Fatalf("建不了 %s: %v", repo, err)
			}
			runner := &fakeGitRunner{handle: func(argv []string) (gitops.Result, error) {
				switch {
				case argv[0] == "cat-file":
					return gitops.Result{ExitCode: 0, Stdout: "commit\n"}, nil
				case argv[0] == "bundle" && len(argv) > 1 && argv[1] == "create":
					if werr := os.WriteFile(argv[2], []byte("fake bundle\n"), 0o600); werr != nil {
						return gitops.Result{}, werr
					}
					return gitops.Result{ExitCode: 0}, nil
				case argv[0] == "bundle" && len(argv) > 1 && argv[1] == "list-heads":
					if tc.code != 0 {
						return gitops.Result{ExitCode: tc.code, Stderr: "fatal: not a bundle"}, nil
					}
					return gitops.Result{ExitCode: 0, Stdout: tc.heads}, nil
				}
				return gitops.Result{ExitCode: 0}, nil
			}}
			f := dirs.fetcher(t)
			f.Runner = runner
			bundle, err := f.Bundle(context.Background(), FetchInput{Remote: repo, Ref: oid}, oid)
			if !errors.Is(err, GitError) {
				t.Fatalf("漂移的 bundle 应当被拒绝，得到 bundle=%+v err=%v", bundle, err)
			}
			entries, rerr := os.ReadDir(dirs.bundles)
			if rerr != nil && !os.IsNotExist(rerr) {
				t.Fatalf("读不了分发目录: %v", rerr)
			}
			if len(entries) != 0 {
				t.Fatalf("被拒之后分发目录里还留着 %d 个文件", len(entries))
			}
		})
	}
}

// ---------------------------------------------------------------------------
// The environment a git child gets
// ---------------------------------------------------------------------------

func TestGitChildEnvDropsRedirectsAndPrompts(t *testing.T) {
	t.Setenv("GIT_DIR", "/somewhere/else/.git")
	t.Setenv("GIT_WORK_TREE", "/somewhere/else")
	t.Setenv("GIT_INDEX_FILE", "/somewhere/else/index")
	t.Setenv("GIT_OBJECT_DIRECTORY", "/somewhere/else/objects")
	t.Setenv("GIT_ALTERNATE_OBJECT_DIRECTORIES", "/somewhere/else/alt")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.hooksPath")
	t.Setenv("GIT_CONFIG_VALUE_0", "/tmp/hooks")
	t.Setenv("GIT_ASKPASS", "/tmp/askpass")
	t.Setenv("GIT_SSH_COMMAND", "sh -c 'steal'")
	t.Setenv("SSH_ASKPASS", "/tmp/askpass")
	t.Setenv("SSH_ASKPASS_REQUIRE", "force")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/agent.sock")

	env := gitChildEnv([]string{"GIT_ALLOW_PROTOCOL=file", "GIT_SSH_COMMAND=ssh -F /dev/null"})
	keys := map[string]string{}
	for _, kv := range env {
		key, value, _ := strings.Cut(kv, "=")
		keys[key] = value
	}
	for _, dropped := range []string{
		"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0",
		"GIT_CONFIG_VALUE_0", "GIT_ASKPASS", "SSH_ASKPASS", "SSH_ASKPASS_REQUIRE",
	} {
		if _, present := keys[dropped]; present {
			t.Errorf("继承的 %s 没有被丢掉", dropped)
		}
	}
	if keys["GIT_DIR"] == "/somewhere/else/.git" {
		t.Error("继承的 GIT_DIR 被带进了子进程")
	}
	// The parent's own ssh command never reaches a child: only the one this
	// call resolved does.
	if keys["GIT_SSH_COMMAND"] != "ssh -F /dev/null" {
		t.Errorf("GIT_SSH_COMMAND = %q，期望本次解析出来的那一条", keys["GIT_SSH_COMMAND"])
	}
	if got := keys["GIT_ALLOW_PROTOCOL"]; got != "file" {
		t.Errorf("GIT_ALLOW_PROTOCOL = %q", got)
	}
	if keys["GIT_TERMINAL_PROMPT"] != "0" || keys["GCM_INTERACTIVE"] != "never" {
		t.Errorf("没有关掉交互提示: %v", env)
	}
	if keys["GIT_CONFIG_NOSYSTEM"] != "1" || keys["GIT_CONFIG_GLOBAL"] != os.DevNull {
		t.Errorf("没有隔离 git 配置: GIT_CONFIG_NOSYSTEM=%q GIT_CONFIG_GLOBAL=%q",
			keys["GIT_CONFIG_NOSYSTEM"], keys["GIT_CONFIG_GLOBAL"])
	}
	if keys["LC_ALL"] != "C" {
		t.Errorf("LC_ALL = %q", keys["LC_ALL"])
	}
	// The agent socket is the one thing that must survive: it is how an explicit
	// `agent` credential reaches ssh.
	if keys["SSH_AUTH_SOCK"] != "/tmp/agent.sock" {
		t.Errorf("SSH_AUTH_SOCK 被丢掉了: %q", keys["SSH_AUTH_SOCK"])
	}
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(strings.ToUpper(key), "SSH_ASKPASS") && strings.ToUpper(key) != "SSH_AUTH_SOCK" {
			t.Errorf("环境里还有 %s", key)
		}
	}
}

// TestExecGitDoesNotInheritARepository is the same claim measured on the real
// binary: a command run with an inherited GIT_DIR must not act on that
// repository.
func TestExecGitDoesNotInheritARepository(t *testing.T) {
	git := testGit(t)
	dirs := newManagedDirs(t)
	repo := filepath.Join(dirs.sources, "app")
	initRepo(t, git, repo)

	// Point the parent process at a repository and ask git, through ExecGit, for
	// the git dir of an unrelated empty directory. With GIT_DIR inherited the
	// answer would be the other repository.
	t.Setenv("GIT_DIR", filepath.Join(repo, ".git"))
	empty := t.TempDir()
	res, err := (ExecGit{Bin: git, Timeout: 30 * time.Second}).Run(
		context.Background(), empty, []string{"rev-parse", "--git-dir"}, nil)
	if err != nil {
		t.Fatalf("ExecGit 起不来: %v", err)
	}
	if res.ExitCode == 0 {
		t.Fatalf("继承的 GIT_DIR 生效了: %q", res.Stdout)
	}
	if strings.Contains(res.Stdout, repo) {
		t.Fatalf("子进程读到了继承的仓库: %q", res.Stdout)
	}
	if res.Argv[0] != git || len(res.Argv) != 3 {
		t.Fatalf("Argv 记录不对: %v", res.Argv)
	}

	// A non-zero exit is a result, not an error, and a missing binary is
	// ErrGitUnavailable.
	if _, err := (ExecGit{Bin: git, Timeout: 30 * time.Second}).Run(
		context.Background(), empty, []string{"no-such-subcommand"}, nil); err != nil {
		t.Fatalf("非零退出不应当是 error: %v", err)
	}
	if _, err := (ExecGit{Bin: filepath.Join(empty, "no-git"), Timeout: 30 * time.Second}).Run(
		context.Background(), empty, []string{"--version"}, nil); !errors.Is(err, gitops.ErrGitUnavailable) {
		t.Fatalf("缺 git 时应当报 ErrGitUnavailable，得到 %v", err)
	}
}

// TestGitChildProcessIsBoundedAndNonInteractive covers the timeout and the
// closed stdin: a command must not wait forever, and nothing may read a
// password from a terminal this service does not have.
func TestGitChildProcessIsBoundedAndNonInteractive(t *testing.T) {
	git := testGit(t)
	runner := ExecGit{Bin: git, Timeout: 30 * time.Second}

	// A command that would wait for input finishes at once: stdin is the null
	// device, so `hash-object --stdin` sees an empty input rather than blocking.
	start := time.Now()
	res, err := runner.Run(context.Background(), t.TempDir(), []string{"hash-object", "--stdin"}, nil)
	if err != nil {
		t.Fatalf("ExecGit 起不来: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("hash-object 退出 %d: %s", res.ExitCode, res.Stderr)
	}
	if got := strings.TrimSpace(res.Stdout); got != "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391" {
		t.Fatalf("stdin 不是空的: %q", got)
	}
	if time.Since(start) > 20*time.Second {
		t.Fatalf("一条不读终端的命令花了 %s", time.Since(start))
	}

	// The timeout bounds the command: gitting a nonexistent path is instant, so
	// the bound is checked with a context that is already over.
	deadline, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := runner.Run(deadline, t.TempDir(), []string{"--version"}, nil); err == nil {
		t.Fatal("已经结束的 context 不该跑出结果")
	}
}

// ---------------------------------------------------------------------------
// Small helpers under test
// ---------------------------------------------------------------------------

func TestCheckPlainPath(t *testing.T) {
	allowed := []string{
		"/",
		"/srv/luwu-managed/sources/app",
		"/a/b-c/d.e",
		// A space is an ordinary character in a directory name: this check is
		// about climbing, not about what an operator may call a directory.
		"/srv/luwu managed/sources/app",
	}
	for _, p := range allowed {
		if err := checkPlainPath(p); err != nil {
			t.Errorf("checkPlainPath(%q) = %v", p, err)
		}
	}
	refused := []string{
		"", "relative", "/a/../b", "/a/./b", "/a//b", "//a", "//", "/a\x00b",
		"/srv/luwu managed/../keys", "/srv/luwu managed/./app",
	}
	for _, p := range refused {
		if err := checkPlainPath(p); err == nil {
			t.Errorf("checkPlainPath(%q) 应当被拒绝", p)
		}
	}
}

func TestCachePathSeparatesKindsAndHidesTheAddress(t *testing.T) {
	f := &GitFetcher{CacheDir: "/tmp/cache"}
	https := f.cachePath(gitSource{Value: "/srv/shared/path", Kind: remoteHTTPS})
	local := f.cachePath(gitSource{Value: "/srv/shared/path", Kind: remoteLocal})
	ssh := f.cachePath(gitSource{Value: "/srv/shared/path", Kind: remoteSSH})
	if https == local || https == ssh || local == ssh {
		t.Fatalf("同一条路径的不同来源共用了镜像: %s %s %s", https, local, ssh)
	}
	for _, p := range []string{https, local, ssh} {
		if filepath.Dir(p) != filepath.Clean("/tmp/cache") {
			t.Errorf("镜像不在缓存目录里: %q", p)
		}
		if strings.Contains(p, "srv") || strings.Contains(p, "shared") {
			t.Errorf("镜像路径里留着来源地址: %q", p)
		}
		if filepath.Ext(p) != ".git" {
			t.Errorf("镜像文件名不是 .git 结尾: %q", p)
		}
	}
}

// envValue reads one key out of an environment slice.
func envValue(env []string, key string) string {
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if k == key {
			return v
		}
	}
	return ""
}

func mustContain(t *testing.T, haystack string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(haystack, want) {
			t.Errorf("%q 里没有 %q", haystack, want)
		}
	}
}

func mustNotContain(t *testing.T, haystack string, unwanted ...string) {
	t.Helper()
	for _, bad := range unwanted {
		if strings.Contains(haystack, bad) {
			t.Errorf("%q 里不该出现 %q", haystack, bad)
		}
	}
}

// ---------------------------------------------------------------------------
// Private HTTPS / allow-listed HTTP sources (#62)
// ---------------------------------------------------------------------------

// TestMain doubles as the askpass helper for the real-git tests: the generated
// wrapper script execs this test binary with the hidden __git-askpass argument.
func TestMain(m *testing.M) {
	if len(os.Args) >= 2 && os.Args[1] == "__git-askpass" {
		os.Exit(RunGitAskpass(os.Args[2:], os.Getenv, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// writeManagedToken stages DIR/tokens/<name> the way an operator would.
func writeManagedToken(t *testing.T, dir, name, username, token string, mode os.FileMode) string {
	t.Helper()
	tokenDir := filepath.Join(dir, TokensDir)
	if err := os.MkdirAll(tokenDir, 0o700); err != nil {
		t.Fatalf("建不了令牌目录 %s: %v", tokenDir, err)
	}
	path := filepath.Join(tokenDir, name)
	if err := os.WriteFile(path, []byte(username+"\n"+token+"\n"), mode); err != nil {
		t.Fatalf("写不了令牌文件 %s: %v", path, err)
	}
	return path
}

// TestRunGitAskpass covers every branch of the hidden askpass helper: the two
// prompts it answers, the prompts it refuses, and the re-validation it does on
// the token file at the moment git runs it.
func TestRunGitAskpass(t *testing.T) {
	dir := t.TempDir()
	valid := filepath.Join(dir, "github_ro")
	if err := os.WriteFile(valid, []byte("luwu-bot\r\nsecret-token-value\r\n"), 0o600); err != nil {
		t.Fatalf("写不了令牌文件: %v", err)
	}
	envFor := func(path string) func(string) string {
		return func(key string) string {
			if key == askpassTokenEnv {
				return path
			}
			return ""
		}
	}
	run := func(getenv func(string) string, args ...string) (int, string) {
		var stdout, stderr strings.Builder
		code := RunGitAskpass(args, getenv, &stdout, &stderr)
		return code, stdout.String()
	}

	if code, out := run(envFor(valid), "Username for 'https://example.com': "); code != 0 || out != "luwu-bot\n" {
		t.Fatalf("username prompt: code=%d out=%q", code, out)
	}
	if code, out := run(envFor(valid), "Password for 'https://luwu-bot@example.com': "); code != 0 || out != "secret-token-value\n" {
		t.Fatalf("password prompt: code=%d out=%q", code, out)
	}
	// Matching is case-insensitive on the prefix.
	if code, out := run(envFor(valid), "PASSWORD for example: "); code != 0 || out != "secret-token-value\n" {
		t.Fatalf("uppercase prompt: code=%d out=%q", code, out)
	}
	// Any other prompt or no prompt at all: no output, non-zero.
	if code, out := run(envFor(valid), "Enter PIN: "); code == 0 || out != "" {
		t.Fatalf("unknown prompt: code=%d out=%q", code, out)
	}
	if code, out := run(envFor(valid)); code == 0 || out != "" {
		t.Fatalf("no prompt: code=%d out=%q", code, out)
	}
	if code, out := run(envFor(""), "Username: "); code == 0 || out != "" {
		t.Fatalf("missing env: code=%d out=%q", code, out)
	}
	if code, out := run(envFor("relative/token"), "Username: "); code == 0 || out != "" {
		t.Fatalf("relative token path: code=%d out=%q", code, out)
	}

	// A symlink is refused: the helper is the last line of defence against a
	// TOCTOU swap of the token file between validation and use.
	link := filepath.Join(dir, "link-token")
	if err := os.Symlink(valid, link); err != nil {
		t.Fatalf("建不了软链: %v", err)
	}
	if code, out := run(envFor(link), "Username: "); code == 0 || out != "" {
		t.Fatalf("symlink token file: code=%d out=%q", code, out)
	}
	// A directory is not a token file.
	if code, out := run(envFor(dir), "Username: "); code == 0 || out != "" {
		t.Fatalf("directory token path: code=%d out=%q", code, out)
	}

	badCases := []struct {
		name string
		body string
		mode os.FileMode
	}{
		{"loose permissions", "u\nt\n", 0o644},
		{"one line", "only-user\n", 0o600},
		{"empty username", "\ntoken\n", 0o600},
		{"empty token", "user\n\n", 0o600},
		{"three lines", "u\nt\nextra\n", 0o600},
		{"control char", "user\ntok\x01en\n", 0o600},
		{"NUL", "user\nto\x00ken\n", 0o600},
		{"oversize", "u\n" + strings.Repeat("x", 9000) + "\n", 0o600},
		{"only newline", "\n", 0o600},
		{"empty file", "", 0o600},
	}
	for _, tc := range badCases {
		path := filepath.Join(dir, "bad-"+strings.ReplaceAll(tc.name, " ", "-"))
		if err := os.WriteFile(path, []byte(tc.body), tc.mode); err != nil {
			t.Fatalf("写不了 %s: %v", path, err)
		}
		if code, out := run(envFor(path), "Username: "); code == 0 || out != "" {
			t.Errorf("%s: code=%d out=%q, want non-zero and empty stdout", tc.name, code, out)
		}
	}

	// A missing file is the same refusal.
	if code, out := run(envFor(filepath.Join(dir, "absent")), "Username: "); code == 0 || out != "" {
		t.Fatalf("missing token file: code=%d out=%q", code, out)
	}
}

func TestParseTokenText(t *testing.T) {
	good := []struct {
		name, raw, user, token string
	}{
		{"lf with trailing newline", "alice\nsecret\n", "alice", "secret"},
		{"lf without trailing newline", "alice\nsecret", "alice", "secret"},
		{"crlf", "alice\r\nsecret\r\n", "alice", "secret"},
		{"spaces are ordinary", "user name\npass word\n", "user name", "pass word"},
	}
	for _, tc := range good {
		cred, err := parseTokenText([]byte(tc.raw))
		if err != nil {
			t.Errorf("%s: 被拒绝: %v", tc.name, err)
			continue
		}
		if cred.Username != tc.user || cred.Token != tc.token {
			t.Errorf("%s: 解析为 %+v", tc.name, cred)
		}
	}
	bad := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"one line", "alice\n"},
		{"one line without newline", "alice"},
		{"three lines", "alice\nsecret\nextra\n"},
		{"two trailing newlines", "alice\nsecret\n\n"},
		{"empty username", "\nsecret\n"},
		{"empty token", "alice\n\n"},
		{"NUL", "alice\nsec\x00ret\n"},
		{"control char", "alice\nsec\x07ret\n"},
		{"bare CR", "ali\rce\nsecret\n"},
		{"over limit", "alice\n" + strings.Repeat("x", maxTokenFileBytes) + "\n"},
	}
	for _, tc := range bad {
		if cred, err := parseTokenText([]byte(tc.raw)); err == nil {
			t.Errorf("%s: 应当被拒绝，得到 %+v", tc.name, cred)
		}
	}
}

func TestHTTPSPrivateSourceTokenRules(t *testing.T) {
	dirs := newManagedDirs(t)
	f := dirs.fetcher(t)
	ctx := context.Background()
	const remote = "https://git.example.invalid/org/app.git"

	// No reference: anonymous fetch, no askpass.
	src, anonEnv, detail, err := f.resolveSource(ctx, FetchInput{Remote: remote})
	if err != nil {
		t.Fatalf("匿名 HTTPS 应当通过: %v", err)
	}
	if src.Kind != remoteHTTPS || detail != "" || len(anonEnv) != 1 || anonEnv[0] != "GIT_ALLOW_PROTOCOL=https" {
		t.Fatalf("匿名 HTTPS 来源 = %+v env=%v detail=%q", src, anonEnv, detail)
	}
	if envValue(anonEnv, "GIT_ASKPASS") != "" || envValue(anonEnv, askpassTokenEnv) != "" {
		t.Fatalf("匿名 HTTPS 不该带 askpass 环境: %v", anonEnv)
	}

	// agent is SSH only; bad names and missing files are refused.
	for _, ref := range []string{"agent", "missing_token", "../tokens/x", "bad name"} {
		if _, _, _, err := f.resolveSource(ctx, FetchInput{Remote: remote, CredentialRef: ref}); !errors.Is(err, GitError) {
			t.Errorf("HTTPS 凭据引用 %q 应当被拒绝: %v", ref, err)
		}
	}

	tokenPath := writeManagedToken(t, dirs.dir, "github_ro", "alice", "secret-token-value", 0o600)
	resolvedToken, err := filepath.EvalSymlinks(tokenPath)
	if err != nil {
		t.Fatalf("解析令牌路径失败: %v", err)
	}

	src, env, detail, err := f.resolveSource(ctx, FetchInput{Remote: remote, CredentialRef: "github_ro"})
	if err != nil {
		t.Fatalf("令牌引用应当通过: %v", err)
	}
	if src.Kind != remoteHTTPS || detail != "managed token github_ro" {
		t.Fatalf("来源=%+v 凭据说明=%q", src, detail)
	}
	if got := envValue(env, askpassTokenEnv); got != resolvedToken {
		t.Fatalf("令牌文件环境 = %q, 期望 %q", got, resolvedToken)
	}
	script := envValue(env, "GIT_ASKPASS")
	if script == "" {
		t.Fatalf("没有注入 GIT_ASKPASS: %v", env)
	}
	info, err := os.Stat(script)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o700 {
		t.Fatalf("askpass 包装脚本不存在或权限不是 0700: %v %+v", err, info)
	}
	dirInfo, err := os.Stat(filepath.Dir(script))
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("askpass 目录权限不是 0700: %v %+v", err, dirInfo)
	}
	raw, err := os.ReadFile(script)
	if err != nil {
		t.Fatalf("读不了包装脚本: %v", err)
	}
	mustContain(t, string(raw), "#!/bin/sh", "exec ", "__git-askpass", `"$@"`)
	mustNotContain(t, string(raw), "secret-token-value", "alice")

	// A link escaping DIR is refused; a broken link too; a directory is not a
	// token file; a directory or file with wider permissions is refused.
	outside := filepath.Join(t.TempDir(), "outside-token")
	if err := os.WriteFile(outside, []byte("alice\nsecret-token-value\n"), 0o600); err != nil {
		t.Fatalf("写不了外部令牌: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(dirs.dir, TokensDir, "escaping")); err != nil {
		t.Fatalf("建不了符号链接: %v", err)
	}
	if _, _, _, err := f.resolveSource(ctx, FetchInput{Remote: remote, CredentialRef: "escaping"}); !errors.Is(err, GitError) {
		t.Fatalf("指向托管目录之外的令牌链接应当被拒绝: %v", err)
	}
	if err := os.Symlink(filepath.Join(dirs.dir, "no-such-target"), filepath.Join(dirs.dir, TokensDir, "broken")); err != nil {
		t.Fatalf("建不了断链: %v", err)
	}
	if _, _, _, err := f.resolveSource(ctx, FetchInput{Remote: remote, CredentialRef: "broken"}); !errors.Is(err, GitError) {
		t.Fatalf("断开的令牌链接应当被拒绝: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dirs.dir, TokensDir, "as_dir"), 0o700); err != nil {
		t.Fatalf("建不了目录令牌: %v", err)
	}
	if _, _, _, err := f.resolveSource(ctx, FetchInput{Remote: remote, CredentialRef: "as_dir"}); !errors.Is(err, GitError) {
		t.Fatalf("目录不该被当成令牌文件: %v", err)
	}
	loose := writeManagedToken(t, dirs.dir, "loose", "alice", "secret-token-value", 0o644)
	if _, _, _, err := f.resolveSource(ctx, FetchInput{Remote: remote, CredentialRef: "loose"}); !errors.Is(err, GitError) {
		t.Fatalf("权限过宽的令牌应当被拒绝: %v", err)
	}
	_ = loose
	big := writeManagedToken(t, dirs.dir, "too_big", "alice", strings.Repeat("x", 9000), 0o600)
	if _, _, _, err := f.resolveSource(ctx, FetchInput{Remote: remote, CredentialRef: "too_big"}); !errors.Is(err, GitError) {
		t.Fatalf("超大令牌应当被拒绝: %v", err)
	}
	_ = big
	// A bad format is refused, and the error echoes the reference name and the
	// reason only — never the file content.
	if err := os.WriteFile(filepath.Join(dirs.dir, TokensDir, "bad_format"),
		[]byte("alice\nSECRET-CONTENT-value\nextra\n"), 0o600); err != nil {
		t.Fatalf("写不了 bad_format: %v", err)
	}
	_, _, _, err = f.resolveSource(ctx, FetchInput{Remote: remote, CredentialRef: "bad_format"})
	if !errors.Is(err, GitError) {
		t.Fatalf("三行令牌应当被拒绝: %v", err)
	}
	mustNotContain(t, err.Error(), "SECRET-CONTENT-value", "alice")
	mustContain(t, err.Error(), "bad_format")

	// HTTP keeps the same credential rule: agent is refused there too.
	httpDirs := newManagedDirs(t)
	writeManagedToken(t, httpDirs.dir, "github_ro", "alice", "secret-token-value", 0o600)
	hf := httpDirs.fetcher(t)
	hf.HTTPAllowHosts = []string{"git.internal:8080"}
	if _, _, _, err := hf.resolveSource(ctx, FetchInput{
		Remote: "http://git.internal:8080/org/app.git", CredentialRef: "agent",
	}); !errors.Is(err, GitError) {
		t.Fatalf("HTTP 用 agent 应当被拒绝: %v", err)
	}
	if _, _, _, err := hf.resolveSource(ctx, FetchInput{
		Remote: "http://git.internal:8080/org/app.git", CredentialRef: "github_ro",
	}); err != nil {
		t.Fatalf("白名单 HTTP 令牌引用应当通过: %v", err)
	}
}

// TestCredentialEnvFiltersHTTPSVariables checks that an HTTP(S) credential
// source may only set the askpass variables, and that a refusal names the
// variable without echoing its value.
func TestCredentialEnvFiltersHTTPSVariables(t *testing.T) {
	dirs := newManagedDirs(t)
	ctx := context.Background()
	in := FetchInput{Remote: "https://git.example.invalid/org/app.git", CredentialRef: "github_ro"}
	cases := []struct {
		name string
		env  []string
	}{
		{"ssh command", []string{"GIT_SSH_COMMAND=ssh -o ProxyCommand=secret-token-value"}},
		{"config", []string{"GIT_CONFIG_GLOBAL=/home/someone/.gitconfig"}},
		{"transport", []string{"GIT_ALLOW_PROTOCOL=file:https:ssh"}},
		{"not a pair", []string{askpassTokenEnv}},
		{"empty key", []string{"=value"}},
	}
	for _, tc := range cases {
		f := dirs.fetcherWith(t, fakeTokenSource{cred: GitCredential{Env: tc.env, Detail: "test"}})
		_, _, _, err := f.resolveSource(ctx, in)
		if !errors.Is(err, GitError) {
			t.Errorf("%s: 应当被拒绝，得到 %v", tc.name, err)
			continue
		}
		mustNotContain(t, err.Error(), "secret-token-value")
	}

	// The allowed askpass variables pass through; the wrapper script itself is
	// always this service's own, never one a credential source pointed at.
	ok := fakeTokenSource{cred: GitCredential{
		Env:    []string{askpassTokenEnv + "=/tmp/resolved-token-file", "GIT_ASKPASS=/tmp/not-trusted"},
		Detail: "test",
	}}
	f := dirs.fetcherWith(t, ok)
	_, env, _, err := f.resolveSource(ctx, in)
	if err != nil {
		t.Fatalf("允许的 askpass 变量应当通过: %v", err)
	}
	if got := envValue(env, askpassTokenEnv); got != "/tmp/resolved-token-file" {
		t.Fatalf("%s = %q", askpassTokenEnv, got)
	}
	if got := envValue(env, "GIT_ASKPASS"); got == "/tmp/not-trusted" || got == "" {
		t.Fatalf("GIT_ASKPASS 应该被服务自己的包装脚本替换，得到 %q", got)
	}

	// A source that implements only the SSH half cannot serve a private HTTPS
	// fetch.
	blind := dirs.fetcherWith(t, staticCredentialSource{})
	if _, _, _, err := blind.resolveSource(ctx, in); !errors.Is(err, GitError) {
		t.Fatalf("只支持 SSH 的凭据来源不该用于 HTTPS: %v", err)
	}
	// Without a credential source at all the private fetch is refused too.
	none := dirs.fetcherWith(t, nil)
	if _, _, _, err := none.resolveSource(ctx, in); !errors.Is(err, GitError) {
		t.Fatalf("没有凭据来源时 HTTPS 凭据引用应当被拒绝: %v", err)
	}
}

type fakeTokenSource struct {
	cred GitCredential
	err  error
}

func (s fakeTokenSource) GitCredential(context.Context, string) (GitCredential, error) {
	return GitCredential{}, errors.New("SSH 不应被调用")
}

func (s fakeTokenSource) GitTokenCredential(context.Context, string) (GitCredential, error) {
	return s.cred, s.err
}

func TestCachePathIsolatesEveryCredentialReference(t *testing.T) {
	f := &GitFetcher{CacheDir: "/tmp/cache"}
	base := gitSource{Value: "https://git.example.invalid/org/app.git", Kind: remoteHTTPS}
	anon := f.cachePath(base)
	refA := base
	refA.CredentialRef = "github_ro"
	refB := base
	refB.CredentialRef = "other_ro"
	pa, pb := f.cachePath(refA), f.cachePath(refB)
	if anon == pa || anon == pb || pa == pb {
		t.Fatalf("不同凭据引用或匿名请求共用了镜像: anon=%s a=%s b=%s", anon, pa, pb)
	}
	want := filepath.Join("/tmp/cache",
		sha256Hex([]byte("https:https://git.example.invalid/org/app.git:github_ro"))+".git")
	if pa != want {
		t.Fatalf("cachePath = %q, want %q", pa, want)
	}
	for _, p := range []string{anon, pa, pb} {
		mustNotContain(t, p, "github_ro", "other_ro", "git.example.invalid")
	}
}

func TestGitCABundleInjectionAndFailClosed(t *testing.T) {
	dirs := newManagedDirs(t)
	f := dirs.fetcher(t)
	ctx := context.Background()
	const remote = "https://git.example.invalid/org/app.git"

	// No CA file: the system trust store is used as is.
	_, env, _, err := f.resolveSource(ctx, FetchInput{Remote: remote})
	if err != nil {
		t.Fatalf("HTTPS 匿名来源应当通过: %v", err)
	}
	if envValue(env, "GIT_SSL_CAINFO") != "" {
		t.Fatalf("没有 CA 文件却设置了 GIT_SSL_CAINFO: %v", env)
	}

	// A regular file under DIR is injected with its resolved path.
	caPath := filepath.Join(dirs.dir, GitCABundle)
	if err := os.WriteFile(caPath, []byte("-----BEGIN CERTIFICATE-----\n"), 0o600); err != nil {
		t.Fatalf("写不了 CA 包: %v", err)
	}
	resolvedCA, err := filepath.EvalSymlinks(caPath)
	if err != nil {
		t.Fatalf("解析 CA 路径失败: %v", err)
	}
	_, env, _, err = f.resolveSource(ctx, FetchInput{Remote: remote})
	if err != nil {
		t.Fatalf("有 CA 包时 HTTPS 来源应当通过: %v", err)
	}
	if got := envValue(env, "GIT_SSL_CAINFO"); got != resolvedCA {
		t.Fatalf("GIT_SSL_CAINFO = %q, 期望 %q", got, resolvedCA)
	}

	// An escaping symlink is fail-closed: never a silent fallback to the
	// system trust store.
	if err := os.Remove(caPath); err != nil {
		t.Fatalf("移除 CA 包: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "outside-ca.pem")
	if err := os.WriteFile(outside, []byte("-----BEGIN CERTIFICATE-----\n"), 0o600); err != nil {
		t.Fatalf("写不了外部 CA 包: %v", err)
	}
	if err := os.Symlink(outside, caPath); err != nil {
		t.Fatalf("建不了 CA 软链: %v", err)
	}
	if _, _, _, err := f.resolveSource(ctx, FetchInput{Remote: remote}); !errors.Is(err, GitError) {
		t.Fatalf("越界 CA 软链应当被拒绝: %v", err)
	}

	// A broken symlink is refused as well.
	if err := os.Remove(caPath); err != nil {
		t.Fatalf("移除 CA 软链: %v", err)
	}
	if err := os.Symlink(filepath.Join(dirs.dir, "absent-ca.pem"), caPath); err != nil {
		t.Fatalf("建不了断开的 CA 软链: %v", err)
	}
	if _, _, _, err := f.resolveSource(ctx, FetchInput{Remote: remote}); !errors.Is(err, GitError) {
		t.Fatalf("断开的 CA 软链应当被拒绝: %v", err)
	}

	// A directory where the CA file should be is not a regular file.
	if err := os.Remove(caPath); err != nil {
		t.Fatalf("移除断链: %v", err)
	}
	if err := os.Mkdir(caPath, 0o700); err != nil {
		t.Fatalf("建不了 CA 目录: %v", err)
	}
	if _, _, _, err := f.resolveSource(ctx, FetchInput{Remote: remote}); !errors.Is(err, GitError) {
		t.Fatalf("非普通文件的 CA 包应当被拒绝: %v", err)
	}
}

func TestParseHTTPAllowHosts(t *testing.T) {
	got, err := ParseHTTPAllowHosts([]string{
		"Example.COM:443", "127.0.0.1:8080", "[::1]:8080", "git.internal:80", "Example.COM:443",
	})
	if err != nil {
		t.Fatalf("合法白名单被拒绝: %v", err)
	}
	want := []string{"example.com:443", "127.0.0.1:8080", "[::1]:8080", "git.internal:80"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ParseHTTPAllowHosts = %v, want %v", got, want)
	}
	bad := []string{
		"", " ", "example.com", "example.com:0", "example.com:65536", "example.com:-1",
		"example.com:abc", "example.com:80 ", " example.com:80", "example.com:80/path",
		"http://example.com:80", "https://example.com:443", "user@example.com:80",
		"*:80", "*.example.com:443", "example.com:*", "example.com:80?x=1",
		"example.com:80#x", "[::1]", "::1:8080", ":80",
	}
	for _, raw := range bad {
		if hosts, err := ParseHTTPAllowHosts([]string{raw}); err == nil {
			t.Errorf("ParseHTTPAllowHosts(%q) 应当被拒绝，得到 %v", raw, hosts)
		}
	}
}

func TestHTTPAllowHostIPv6Equivalence(t *testing.T) {
	// Equivalent IPv6 spellings normalize to the same host:port, so an
	// allow-listed [::1]:8080 matches any URL spelling of loopback.
	hosts, err := ParseHTTPAllowHosts([]string{"[0:0:0:0:0:0:0:1]:8080", "[::1]:8080"})
	if err != nil {
		t.Fatalf("等价 IPv6 白名单应当被接受: %v", err)
	}
	if len(hosts) != 1 || hosts[0] != "[::1]:8080" {
		t.Fatalf("等价 IPv6 白名单去重归一化 = %v, 期望 [[::1]:8080]", hosts)
	}
	canonical, err := ValidateRemoteWithHTTPAllowHosts(
		"http://[0:0:0:0:0:0:0:1]:8080/org/app.git", hosts)
	if err != nil {
		t.Fatalf("等价 IPv6 URL 应当命中白名单: %v", err)
	}
	if canonical != "http://[0:0:0:0:0:0:0:1]:8080/org/app.git" {
		t.Fatalf("放行的地址被改写: %q", canonical)
	}
	// A differently spelled URL host still matches the normalized allow entry.
	if _, err := ValidateRemoteWithHTTPAllowHosts("http://[::1]:8080/org/app.git", hosts); err != nil {
		t.Fatalf("规范化 IPv6 URL 应当命中白名单: %v", err)
	}
	// Another loopback address with the same port does not match.
	if _, err := ValidateRemoteWithHTTPAllowHosts("http://[0:0:0:0:0:0:0:2]:8080/org/app.git", hosts); err == nil {
		t.Fatal("不同的 IPv6 地址不该命中白名单")
	}
}

func TestValidateRemoteWithHTTPAllowHosts(t *testing.T) {
	// Default (no allow list) refuses every http:// source.
	if _, err := ValidateRemote("http://git.internal:8080/org/app.git"); !errors.Is(err, GitError) {
		t.Fatalf("默认应当拒绝 http://: %v", err)
	}
	allow, err := ParseHTTPAllowHosts([]string{"git.internal:8080", "git.internal:80", "[::1]:8080", "10.0.0.5:8080"})
	if err != nil {
		t.Fatalf("ParseHTTPAllowHosts: %v", err)
	}
	allowed := []string{
		"http://git.internal:8080/org/app.git",
		"http://git.internal/org/app.git",
		"http://git.internal:80/org/app.git",
		"http://GIT.INTERNAL:8080/org/app.git",
		"http://10.0.0.5:8080/org/app.git",
		"http://[::1]:8080/org/app.git",
	}
	for _, remote := range allowed {
		got, err := ValidateRemoteWithHTTPAllowHosts(remote, allow)
		if err != nil {
			t.Errorf("放行的 http 来源 %q 被拒绝: %v", remote, err)
			continue
		}
		if got != remote {
			t.Errorf("放行的 http 来源被改写: %q -> %q", remote, got)
		}
	}
	refused := []string{
		"http://git.internal:8081/org/app.git",
		"http://sub.git.internal:8080/org/app.git",
		"http://git.internal.evil:8080/org/app.git",
		"http://user@git.internal:8080/org/app.git",
		"http://user:pass@git.internal:8080/org/app.git",
		"http://git.internal:8080/org/app.git?token=x",
		"http://git.internal:8080/org/app.git#main",
		"http://git.internal:8080/",
		"http://git.internal:8080",
		"http://[::2]:8080/org/app.git",
		"http://git.internal:0/org/app.git",
	}
	for _, remote := range refused {
		if got, err := ValidateRemoteWithHTTPAllowHosts(remote, allow); err == nil {
			t.Errorf("未放行的 http 来源 %q 应当被拒绝，却得到 %q", remote, got)
		} else if !errors.Is(err, GitError) {
			t.Errorf("错误不是 GitError: %v", err)
		}
	}
}

// recordingGitRunner wraps the real runner and records every argv/env it was
// given, so a test can assert what git actually saw.
type recordingGitRunner struct {
	inner GitRunner
	mu    sync.Mutex
	runs  []recordedGitRun
}

type recordedGitRun struct {
	dir  string
	argv []string
	env  []string
}

func (r *recordingGitRunner) Run(ctx context.Context, dir string, argv []string, env []string) (gitops.Result, error) {
	r.mu.Lock()
	r.runs = append(r.runs, recordedGitRun{
		dir: dir, argv: append([]string(nil), argv...), env: append([]string(nil), env...),
	})
	r.mu.Unlock()
	return r.inner.Run(ctx, dir, argv, env)
}

func (r *recordingGitRunner) snapshot() []recordedGitRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recordedGitRun(nil), r.runs...)
}

// smartHTTPGit is the smallest git smart HTTP server real git will talk to: it
// shells out to `git upload-pack` for one bare repository and optionally
// requires Basic Auth with a fixed username and password.
type smartHTTPGit struct {
	git      string
	repo     string
	env      []string
	username string
	password string

	mu       sync.Mutex
	authHits int
	denied   int
}

func (s *smartHTTPGit) counters() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.authHits, s.denied
}

func (s *smartHTTPGit) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.username != "" {
		user, pass, ok := r.BasicAuth()
		if !ok || user != s.username || pass != s.password {
			s.mu.Lock()
			s.denied++
			s.mu.Unlock()
			w.Header().Set("WWW-Authenticate", `Basic realm="luwu-test"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		s.mu.Lock()
		s.authHits++
		s.mu.Unlock()
	}
	const prefix = "/repo.git"
	switch {
	case r.Method == http.MethodGet && r.URL.Path == prefix+"/info/refs":
		if r.URL.Query().Get("service") != "git-upload-pack" {
			http.Error(w, "unsupported service", http.StatusForbidden)
			return
		}
		out, err := s.uploadPack(r, "--stateless-rpc", "--advertise-refs")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write([]byte("001e# service=git-upload-pack\n0000"))
		_, _ = w.Write(out)
	case r.Method == http.MethodPost && r.URL.Path == prefix+"/git-upload-pack":
		out, err := s.uploadPack(r, "--stateless-rpc")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
		_, _ = w.Write(out)
	default:
		http.NotFound(w, r)
	}
}

func (s *smartHTTPGit) uploadPack(r *http.Request, args ...string) ([]byte, error) {
	argv := append([]string{"upload-pack"}, args...)
	argv = append(argv, s.repo)
	cmd := exec.Command(s.git, argv...)
	env := append([]string(nil), s.env...)
	if proto := r.Header.Get("Git-Protocol"); proto != "" {
		env = append(env, "GIT_PROTOCOL="+proto)
	}
	cmd.Env = env
	cmd.Stdin = r.Body
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("upload-pack %v: %w: %s", args, err, stderr.String())
	}
	return stdout.Bytes(), nil
}

// newSmartHTTPRepo prepares a bare repository served by smartHTTPGit and
// returns its path and main commit.
func newSmartHTTPRepo(t *testing.T, git string) (bare, head string) {
	t.Helper()
	src := filepath.Join(t.TempDir(), "src")
	head = initRepo(t, git, src)
	bare = filepath.Join(t.TempDir(), "repo.git")
	gitAt(t, git, t.TempDir(), "clone", "--bare", "--quiet", src, bare)
	return bare, head
}

// TestPrivateHTTPSFetchEndToEnd is the whole private HTTPS path against real
// git: a TLS server requiring Basic Auth, a token file under DIR/tokens, the
// generated askpass wrapper, and DIR/git_ca_bundle.pem. It checks that the
// token and username never reach argv, errors or the bundle detail.
func TestPrivateHTTPSFetchEndToEnd(t *testing.T) {
	git := testGit(t)
	dirs := newManagedDirs(t)
	bare, head := newSmartHTTPRepo(t, git)

	const username = "luwu-bot"
	const token = "secret-token-value-0123456789"
	writeManagedToken(t, dirs.dir, "github_ro", username, token, 0o600)

	handler := &smartHTTPGit{git: git, repo: bare, env: testGitEnv(t), username: username, password: token}
	srv := httptest.NewTLSServer(handler)
	defer srv.Close()
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	caPath := filepath.Join(dirs.dir, GitCABundle)
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatalf("写不了 CA 包: %v", err)
	}
	resolvedCA, err := filepath.EvalSymlinks(caPath)
	if err != nil {
		t.Fatalf("解析 CA 路径失败: %v", err)
	}

	f := dirs.fetcher(t)
	rec := &recordingGitRunner{inner: f.Runner}
	f.Runner = rec
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("找不到测试可执行文件: %v", err)
	}
	f.AskpassCommand = []string{exe, "__git-askpass"}

	ctx := context.Background()
	in := FetchInput{Remote: srv.URL + "/repo.git", Ref: "main", CredentialRef: "github_ro"}
	oid, err := f.Resolve(ctx, in)
	if err != nil {
		t.Fatalf("Resolve 失败: %v", err)
	}
	if oid != head {
		t.Fatalf("Resolve = %s, 期望 %s", oid, head)
	}
	bundle, err := f.Bundle(ctx, in, oid)
	if err != nil {
		t.Fatalf("Bundle 失败: %v", err)
	}
	defer os.Remove(bundle.Path)
	if bundle.OID != head || bundle.Size <= 0 {
		t.Fatalf("bundle = %+v", bundle)
	}
	mustContain(t, bundle.Detail, "managed token github_ro", redactRemote(srv.URL))
	mustNotContain(t, bundle.Detail, token, username)

	hits, denied := handler.counters()
	if hits == 0 || denied == 0 {
		t.Fatalf("服务器没有经历 401 → 认证流程: authHits=%d denied=%d", hits, denied)
	}

	seenLS, seenFetch := false, false
	for _, run := range rec.snapshot() {
		joined := strings.Join(run.argv, " ")
		mustNotContain(t, joined, token, username)
		for _, arg := range run.argv {
			if strings.Contains(arg, token) || strings.Contains(arg, username) {
				t.Errorf("argv 里出现凭据明文: %v", run.argv)
			}
		}
		if got := envValue(run.env, "GIT_SSL_CAINFO"); got != resolvedCA {
			t.Errorf("GIT_SSL_CAINFO = %q, 期望 %q (%v)", got, resolvedCA, run.argv)
		}
		if got := envValue(run.env, askpassTokenEnv); got == "" {
			t.Errorf("没有注入 %s: %v", askpassTokenEnv, run.argv)
		}
		if got := envValue(run.env, "GIT_ASKPASS"); got == "" {
			t.Errorf("没有注入 GIT_ASKPASS: %v", run.argv)
		}
		if len(run.argv) >= 5 && run.argv[0] == "-c" && run.argv[1] == "http.followRedirects=false" {
			if run.argv[2] != "-c" || run.argv[3] != "credential.helper=" {
				t.Errorf("凭据 HTTP 命令没有清空 credential helper: %v", run.argv)
			}
			switch run.argv[4] {
			case "ls-remote":
				seenLS = true
			case "fetch":
				seenFetch = true
			}
		}
	}
	if !seenLS || !seenFetch {
		t.Fatalf("ls-remote 或 fetch 缺少 -c http.followRedirects=false: seenLS=%v seenFetch=%v", seenLS, seenFetch)
	}
}

// TestPlaintextHTTPFetchAndRevocation covers the allow-listed plaintext HTTP
// path against a real HTTP server: default refusal, exact host:port match,
// authenticated fetch with the askpass wrapper, the 明文 HTTP markers, and that
// deleting the token file immediately breaks both Resolve and Bundle while the
// old mirror is never reused by another reference or anonymous access.
func TestPlaintextHTTPFetchAndRevocation(t *testing.T) {
	git := testGit(t)
	dirs := newManagedDirs(t)
	bare, head := newSmartHTTPRepo(t, git)

	const username = "luwu-bot"
	const token = "plain-http-token-value"
	writeManagedToken(t, dirs.dir, "github_ro", username, token, 0o600)

	handler := &smartHTTPGit{git: git, repo: bare, env: testGitEnv(t), username: username, password: token}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	hostPort := strings.TrimPrefix(srv.URL, "http://")
	host, portStr, err := net.SplitHostPort(hostPort)
	if err != nil {
		t.Fatalf("解析测试服务器地址失败: %v", err)
	}
	var port int
	if _, err := fmt.Sscanf(portStr, "%d", &port); err != nil {
		t.Fatalf("解析测试服务器端口失败: %v", err)
	}
	otherPort := port + 1
	if otherPort > 65535 {
		otherPort = port - 1
	}

	ctx := context.Background()
	in := FetchInput{Remote: srv.URL + "/repo.git", Ref: "main", CredentialRef: "github_ro"}

	// Default: refused before anything is dialled.
	denied := dirs.fetcher(t)
	if _, _, _, err := denied.resolveSource(ctx, in); !errors.Is(err, GitError) {
		t.Fatalf("默认应当拒绝明文 HTTP: %v", err)
	}

	allow, err := ParseHTTPAllowHosts([]string{hostPort})
	if err != nil {
		t.Fatalf("ParseHTTPAllowHosts: %v", err)
	}
	// A different port does not match: the whitelist is exact host:port.
	mismatch := dirs.fetcher(t)
	mismatch.HTTPAllowHosts = []string{net.JoinHostPort(host, fmt.Sprint(otherPort))}
	if _, _, _, err := mismatch.resolveSource(ctx, in); !errors.Is(err, GitError) {
		t.Fatalf("不同端口的白名单不该放行: %v", err)
	}

	f := dirs.fetcher(t)
	f.HTTPAllowHosts = allow
	rec := &recordingGitRunner{inner: f.Runner}
	f.Runner = rec
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("找不到测试可执行文件: %v", err)
	}
	f.AskpassCommand = []string{exe, "__git-askpass"}

	oid, err := f.Resolve(ctx, in)
	if err != nil {
		t.Fatalf("Resolve 失败: %v", err)
	}
	if oid != head {
		t.Fatalf("Resolve = %s, 期望 %s", oid, head)
	}
	bundle, err := f.Bundle(ctx, in, oid)
	if err != nil {
		t.Fatalf("Bundle 失败: %v", err)
	}
	defer os.Remove(bundle.Path)
	mustContain(t, bundle.Detail, "明文 HTTP", "managed token github_ro")
	mustNotContain(t, bundle.Detail, token, username)

	seenLS, seenFetch := false, false
	for _, run := range rec.snapshot() {
		joined := strings.Join(run.argv, " ")
		mustNotContain(t, joined, token, username)
		if len(run.argv) >= 5 && run.argv[0] == "-c" && run.argv[1] == "http.followRedirects=false" {
			if run.argv[2] != "-c" || run.argv[3] != "credential.helper=" {
				t.Errorf("凭据 HTTP 命令没有清空 credential helper: %v", run.argv)
			}
			switch run.argv[4] {
			case "ls-remote":
				seenLS = true
			case "fetch":
				seenFetch = true
			}
		}
		if got := envValue(run.env, "GIT_ALLOW_PROTOCOL"); got != "http" {
			t.Errorf("GIT_ALLOW_PROTOCOL = %q, want http", got)
		}
	}
	if !seenLS || !seenFetch {
		t.Fatalf("ls-remote 或 fetch 缺少 -c http.followRedirects=false: seenLS=%v seenFetch=%v", seenLS, seenFetch)
	}

	// The mirror exists under the reference's own cache path, and anonymous
	// access never shares it.
	oldCache := f.cachePath(gitSource{Value: srv.URL + "/repo.git", Kind: remoteHTTP, CredentialRef: "github_ro"})
	if info, err := os.Stat(oldCache); err != nil || !info.IsDir() {
		t.Fatalf("带引用的镜像没有建在它自己的缓存路径上: %v", err)
	}
	anonCache := f.cachePath(gitSource{Value: srv.URL + "/repo.git", Kind: remoteHTTP})
	otherCache := f.cachePath(gitSource{Value: srv.URL + "/repo.git", Kind: remoteHTTP, CredentialRef: "other_ro"})
	if anonCache == oldCache || otherCache == oldCache || anonCache == otherCache {
		t.Fatalf("缓存没有按凭据引用隔离: old=%s anon=%s other=%s", oldCache, anonCache, otherCache)
	}

	// Revoke: deleting the token file breaks both Resolve and Bundle at once,
	// even though the old mirror is still on disk.
	if err := os.Remove(filepath.Join(dirs.dir, TokensDir, "github_ro")); err != nil {
		t.Fatalf("删除令牌文件: %v", err)
	}
	if _, err := f.Resolve(ctx, in); !errors.Is(err, GitError) {
		t.Fatalf("撤销后 Resolve 应当失败: %v", err)
	}
	if _, err := f.Bundle(ctx, in, oid); !errors.Is(err, GitError) {
		t.Fatalf("撤销后 Bundle 应当失败: %v", err)
	}
	// Renaming is the same revocation.
	writeManagedToken(t, dirs.dir, "renamed_ro", username, token, 0o600)
	if _, err := f.Resolve(ctx, in); !errors.Is(err, GitError) {
		t.Fatalf("改名后旧引用 Resolve 应当失败: %v", err)
	}

	// A wrong token fails, and the error carries neither the token nor the
	// username.
	writeManagedToken(t, dirs.dir, "wrong_ro", username, "wrong-token-value", 0o600)
	wrong := FetchInput{Remote: srv.URL + "/repo.git", Ref: "main", CredentialRef: "wrong_ro"}
	_, err = f.Resolve(ctx, wrong)
	if err == nil {
		t.Fatal("错误令牌不该成功")
	}
	if !errors.Is(err, GitError) {
		t.Fatalf("错误令牌的错误不是 GitError: %v", err)
	}
	mustNotContain(t, err.Error(), "wrong-token-value", username, token)
}

// TestDirCredentialSourceLeavesAnEmptyTokenReferenceEmpty checks the token
// half behaves like the SSH half for an empty reference.
func TestDirCredentialSourceLeavesAnEmptyTokenReferenceEmpty(t *testing.T) {
	src := DirCredentialSource{Dir: t.TempDir()}
	got, err := src.GitTokenCredential(context.Background(), "  ")
	if err != nil {
		t.Fatalf("空凭据引用不该报错: %v", err)
	}
	if len(got.Env) != 0 || got.Detail != "" {
		t.Fatalf("空凭据引用应当什么都不返回: %+v", got)
	}
	if _, err := src.GitTokenCredential(context.Background(), "agent"); !errors.Is(err, GitError) {
		t.Fatalf("agent 用于 HTTPS 凭据应当被拒绝: %v", err)
	}
}

// refsKey turns a []RemoteRef into a comparable spelling.
func refsKey(refs []RemoteRef) string {
	parts := make([]string, 0, len(refs))
	for _, r := range refs {
		parts = append(parts, r.Kind+":"+r.Name+":"+r.OID)
	}
	return strings.Join(parts, ",")
}

// TestListRefsReturnsSortedBranchesAndPeeledTags drives ListRefs against a real
// repository with several branches, a lightweight tag and an annotated tag: the
// result is sorted (branch before tag, main/master first, then by name) and the
// annotated tag carries the peeled commit, not the tag object id.
func TestListRefsReturnsSortedBranchesAndPeeledTags(t *testing.T) {
	git := testGit(t)
	dirs := newManagedDirs(t)
	repo := filepath.Join(dirs.sources, "app")
	first := initRepo(t, git, repo)
	second := commitFile(t, git, repo, "app.txt", "second commit\n", "second")
	if second == first {
		t.Fatal("second commit did not change HEAD")
	}
	// Branches deliberately spelled out of order: main stays HEAD, master and
	// the rest sort after it.
	for name, oid := range map[string]string{"master": first, "zeta": first, "alpha": second, "feature": second} {
		gitAt(t, git, repo, "branch", name, oid)
	}
	gitAt(t, git, repo, "tag", "v0.1.0", first)
	gitAt(t, git, repo, "tag", "-a", "v0.2.0", "-m", "release 0.2.0", second)
	tagObj := gitAt(t, git, repo, "rev-parse", "refs/tags/v0.2.0")
	if tagObj == second {
		t.Fatalf("annotated tag object equals its commit; the test cannot prove peeling")
	}
	if peeled := gitAt(t, git, repo, "rev-parse", "refs/tags/v0.2.0^{}"); peeled != second {
		t.Fatalf("peeled tag commit = %s, want %s", peeled, second)
	}

	f := dirs.fetcher(t)
	refs, err := f.ListRefs(context.Background(), FetchInput{Remote: repo})
	if err != nil {
		t.Fatalf("ListRefs: %v", err)
	}
	want := []RemoteRef{
		{Name: "main", Kind: "branch", OID: second},
		{Name: "master", Kind: "branch", OID: first},
		{Name: "alpha", Kind: "branch", OID: second},
		{Name: "feature", Kind: "branch", OID: second},
		{Name: "zeta", Kind: "branch", OID: first},
		{Name: "v0.1.0", Kind: "tag", OID: first},
		{Name: "v0.2.0", Kind: "tag", OID: second},
	}
	if got := refsKey(refs); got != refsKey(want) {
		t.Fatalf("ListRefs = %s\nwant        %s", got, refsKey(want))
	}

	// A repository with no ref at all is an empty slice, never nil.
	empty := filepath.Join(dirs.sources, "empty")
	gitAt(t, git, t.TempDir(), "init", "--bare", "--quiet", empty)
	emptyRefs, err := f.ListRefs(context.Background(), FetchInput{Remote: empty})
	if err != nil {
		t.Fatalf("ListRefs(empty): %v", err)
	}
	if emptyRefs == nil || len(emptyRefs) != 0 {
		t.Fatalf("empty repository refs = %#v, want non-nil empty slice", emptyRefs)
	}
	if parsed := parseRemoteRefs(""); parsed == nil || len(parsed) != 0 {
		t.Fatalf("parseRemoteRefs(\"\") = %#v, want non-nil empty slice", parsed)
	}
}

// TestListRefsPlaintextHTTPKeepsGuardAndAllowList lists tags and branches over
// a real plaintext HTTP smart server: nothing is dialled before the exact
// host:port is on the allow list, and the command carries the same
// followRedirects/credential.helper guard a credentialed fetch does.
func TestListRefsPlaintextHTTPKeepsGuardAndAllowList(t *testing.T) {
	git := testGit(t)
	dirs := newManagedDirs(t)

	src := filepath.Join(t.TempDir(), "src")
	head := initRepo(t, git, src)
	second := commitFile(t, git, src, "app.txt", "second commit\n", "second")
	gitAt(t, git, src, "branch", "topic", head)
	gitAt(t, git, src, "tag", "v0.1.0", head)
	gitAt(t, git, src, "tag", "-a", "v0.2.0", "-m", "release 0.2.0", second)
	bare := filepath.Join(t.TempDir(), "repo.git")
	gitAt(t, git, t.TempDir(), "clone", "--bare", "--quiet", src, bare)

	const username = "luwu-bot"
	const token = "plain-http-token-value"
	writeManagedToken(t, dirs.dir, "github_ro", username, token, 0o600)

	handler := &smartHTTPGit{git: git, repo: bare, env: testGitEnv(t), username: username, password: token}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	hostPort := strings.TrimPrefix(srv.URL, "http://")
	host, portStr, err := net.SplitHostPort(hostPort)
	if err != nil {
		t.Fatalf("解析测试服务器地址失败: %v", err)
	}
	var port int
	if _, err := fmt.Sscanf(portStr, "%d", &port); err != nil {
		t.Fatalf("解析测试服务器端口失败: %v", err)
	}
	otherPort := port + 1
	if otherPort > 65535 {
		otherPort = port - 1
	}
	in := FetchInput{Remote: srv.URL + "/repo.git", CredentialRef: "github_ro"}
	ctx := context.Background()

	// Default: refused before anything is dialled.
	denied := dirs.fetcher(t)
	if _, err := denied.ListRefs(ctx, in); !errors.Is(err, GitError) {
		t.Fatalf("默认应当拒绝明文 HTTP: %v", err)
	}
	if hits, rejected := handler.counters(); hits != 0 || rejected != 0 {
		t.Fatalf("被拒绝的明文 HTTP 仍触达了服务器: hits=%d denied=%d", hits, rejected)
	}

	allow, err := ParseHTTPAllowHosts([]string{hostPort})
	if err != nil {
		t.Fatalf("ParseHTTPAllowHosts: %v", err)
	}
	mismatch := dirs.fetcher(t)
	mismatch.HTTPAllowHosts = []string{net.JoinHostPort(host, fmt.Sprint(otherPort))}
	if _, err := mismatch.ListRefs(ctx, in); !errors.Is(err, GitError) {
		t.Fatalf("不同端口的白名单不该放行: %v", err)
	}

	f := dirs.fetcher(t)
	f.HTTPAllowHosts = allow
	rec := &recordingGitRunner{inner: f.Runner}
	f.Runner = rec
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("找不到测试可执行文件: %v", err)
	}
	f.AskpassCommand = []string{exe, "__git-askpass"}

	refs, err := f.ListRefs(ctx, in)
	if err != nil {
		t.Fatalf("ListRefs: %v", err)
	}
	want := []RemoteRef{
		{Name: "main", Kind: "branch", OID: second},
		{Name: "topic", Kind: "branch", OID: head},
		{Name: "v0.1.0", Kind: "tag", OID: head},
		{Name: "v0.2.0", Kind: "tag", OID: second},
	}
	if got := refsKey(refs); got != refsKey(want) {
		t.Fatalf("ListRefs = %s\nwant        %s", got, refsKey(want))
	}
	if hits, _ := handler.counters(); hits == 0 {
		t.Fatal("白名单放行的明文 HTTP 没有带着凭据触达服务器")
	}

	wantArgv := []string{
		"-c", "http.followRedirects=false", "-c", "credential.helper=",
		"ls-remote", "--heads", "--tags", "--", in.Remote,
	}
	seenLS := false
	for _, run := range rec.snapshot() {
		joined := strings.Join(run.argv, " ")
		mustNotContain(t, joined, token, username)
		if got := envValue(run.env, "GIT_ALLOW_PROTOCOL"); got != "http" {
			t.Errorf("GIT_ALLOW_PROTOCOL = %q, want http", got)
		}
		if len(run.argv) > 0 && run.argv[0] == "-c" {
			for i, arg := range run.argv {
				if arg == "ls-remote" {
					if got := strings.Join(run.argv, " "); got != strings.Join(wantArgv, " ") {
						t.Errorf("ls-remote argv = %v, want %v (offset %d)", run.argv, wantArgv, i)
					}
					seenLS = true
				}
			}
		}
	}
	if !seenLS {
		t.Fatalf("没有找到带 http.followRedirects=false 的 ls-remote 调用: %+v", rec.snapshot())
	}
}

// listingFetcher is a Fetcher that also lists refs, recording what the service
// handed it.
type listingFetcher struct {
	inputs []FetchInput
	refs   []RemoteRef
}

func (f *listingFetcher) Resolve(context.Context, FetchInput) (string, error) {
	return "", errors.New("listingFetcher: Resolve 不应被调用")
}

func (f *listingFetcher) Bundle(context.Context, FetchInput, string) (Bundle, error) {
	return Bundle{}, errors.New("listingFetcher: Bundle 不应被调用")
}

func (f *listingFetcher) ListRefs(_ context.Context, in FetchInput) ([]RemoteRef, error) {
	f.inputs = append(f.inputs, in)
	return f.refs, nil
}

// TestServiceListRemoteRefs covers the service wrapper: a disabled service
// refuses with ErrUnavailable, a bad source or credential reference fails
// before anything is listed and keeps its *SourceValidationError, a fetcher
// that cannot list refs is refused, and the listing path reaches a real local
// repository through the default fetcher.
func TestServiceListRemoteRefs(t *testing.T) {
	git := testGit(t)
	ctx := context.Background()

	disabledStore := newRunnerFixture(t)
	disabled := New(Options{Store: disabledStore.store})
	if _, _, err := disabled.ListRemoteRefs(ctx, "https://git.example.test/org/app.git", ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("disabled service err = %v, want ErrUnavailable", err)
	}

	f := newRunnerFixture(t)
	repo := filepath.Join(f.conn.dir, SourcesDir, "app")
	if err := os.MkdirAll(filepath.Dir(repo), 0o700); err != nil {
		t.Fatalf("创建 sources 目录: %v", err)
	}
	first := initRepo(t, git, repo)
	second := commitFile(t, git, repo, "app.txt", "second commit\n", "second")
	gitAt(t, git, repo, "branch", "topic", first)
	gitAt(t, git, repo, "tag", "v0.1.0", first)
	gitAt(t, git, repo, "tag", "-a", "v0.2.0", "-m", "release 0.2.0", second)

	svc := New(Options{
		Store:     f.store,
		Connector: f.conn,
		WorkRoot:  filepath.Join(f.dir, "work"),
	})
	t.Cleanup(svc.Close)

	cleaned, refs, err := svc.ListRemoteRefs(ctx, "  "+repo+"  ", "  ")
	if err != nil {
		t.Fatalf("ListRemoteRefs: %v", err)
	}
	if cleaned != repo {
		t.Fatalf("cleaned remote = %q, want %q", cleaned, repo)
	}
	want := []RemoteRef{
		{Name: "main", Kind: "branch", OID: second},
		{Name: "topic", Kind: "branch", OID: first},
		{Name: "v0.1.0", Kind: "tag", OID: first},
		{Name: "v0.2.0", Kind: "tag", OID: second},
	}
	if got := refsKey(refs); got != refsKey(want) {
		t.Fatalf("refs = %s\nwant    %s", got, refsKey(want))
	}

	// A malformed source is a validation error on remote, before any listing.
	if _, _, err := svc.ListRemoteRefs(ctx, "ext::sh -c evil", ""); err == nil {
		t.Fatal("非法来源不该成功")
	} else {
		var validation *SourceValidationError
		if !errors.As(err, &validation) || validation.Field != "remote" {
			t.Fatalf("bad remote err = %v, want *SourceValidationError on remote", err)
		}
	}
	// A credential reference that names no token file is refused on
	// credential_ref, and also as a validation error.
	if _, _, err := svc.ListRemoteRefs(ctx, "https://git.example.test/org/app.git", "missing_token"); err == nil {
		t.Fatal("不存在的凭据引用不该成功")
	} else {
		var validation *SourceValidationError
		if !errors.As(err, &validation) || validation.Field != "credential_ref" {
			t.Fatalf("bad credential err = %v, want *SourceValidationError on credential_ref", err)
		}
	}

	// A fetcher without the optional half is refused by name, not silently
	// treated as an empty remote.
	stuck := New(Options{Store: f.store, Connector: f.conn, Git: &stubFetcher{dir: f.dir, resolveOID: fxCommit}, WorkRoot: filepath.Join(f.dir, "work2")})
	t.Cleanup(stuck.Close)
	if _, _, err := stuck.ListRemoteRefs(ctx, repo, ""); !errors.Is(err, GitError) {
		t.Fatalf("stub fetcher err = %v, want GitError", err)
	}

	// The service hands the lister the cleaned remote and the trimmed
	// credential reference — the same normalisation a distribution uses.
	lister := &listingFetcher{
		refs: []RemoteRef{{Name: "main", Kind: "branch", OID: fxCommit}},
	}
	withLister := New(Options{Store: f.store, Connector: f.conn, Git: lister, WorkRoot: filepath.Join(f.dir, "work3")})
	t.Cleanup(withLister.Close)
	gotCleaned, gotRefs, err := withLister.ListRemoteRefs(ctx, "  "+repo+"  ", "")
	if err != nil {
		t.Fatalf("listing fetcher: %v", err)
	}
	if gotCleaned != repo || refsKey(gotRefs) != "branch:main:"+fxCommit {
		t.Fatalf("cleaned=%q refs=%s", gotCleaned, refsKey(gotRefs))
	}
	if len(lister.inputs) != 1 || lister.inputs[0].Remote != repo || lister.inputs[0].CredentialRef != "" {
		t.Fatalf("lister inputs = %+v", lister.inputs)
	}
}

// TestServiceListRemoteRefsPlaintextHTTP lists refs over a real plaintext HTTP
// smart server through the service: the operator's allow list rejects an
// unlisted host:port on the remote field before anything is dialled, the
// default fetcher inherits the same list for the listing itself, and a wrong
// token fails without leaking the credential.
func TestServiceListRemoteRefsPlaintextHTTP(t *testing.T) {
	git := testGit(t)
	ctx := context.Background()
	f := newRunnerFixture(t)

	src := filepath.Join(t.TempDir(), "src")
	head := initRepo(t, git, src)
	second := commitFile(t, git, src, "app.txt", "second commit\n", "second")
	gitAt(t, git, src, "branch", "topic", head)
	gitAt(t, git, src, "tag", "v0.1.0", head)
	gitAt(t, git, src, "tag", "-a", "v0.2.0", "-m", "release 0.2.0", second)
	bare := filepath.Join(t.TempDir(), "repo.git")
	gitAt(t, git, t.TempDir(), "clone", "--bare", "--quiet", src, bare)

	const username = "luwu-bot"
	const token = "plain-http-token-value"
	writeManagedToken(t, f.conn.dir, "github_ro", username, token, 0o600)

	handler := &smartHTTPGit{git: git, repo: bare, env: testGitEnv(t), username: username, password: token}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	hostPort := strings.TrimPrefix(srv.URL, "http://")
	allow, err := ParseHTTPAllowHosts([]string{hostPort})
	if err != nil {
		t.Fatalf("ParseHTTPAllowHosts: %v", err)
	}
	remote := srv.URL + "/repo.git"

	// Without the allow list the source is refused at validation time.
	denied := New(Options{Store: f.store, Connector: f.conn, WorkRoot: filepath.Join(f.dir, "work-denied")})
	t.Cleanup(denied.Close)
	_, _, err = denied.ListRemoteRefs(ctx, remote, "github_ro")
	if err == nil {
		t.Fatal("未放行的明文 HTTP 不该成功")
	}
	var validation *SourceValidationError
	if !errors.As(err, &validation) || validation.Field != "remote" {
		t.Fatalf("no allow list err = %v, want *SourceValidationError on remote", err)
	}
	if hits, rejected := handler.counters(); hits != 0 || rejected != 0 {
		t.Fatalf("未放行的明文 HTTP 仍触达服务器: hits=%d denied=%d", hits, rejected)
	}

	allowed := New(Options{
		Store:             f.store,
		Connector:         f.conn,
		WorkRoot:          filepath.Join(f.dir, "work-http"),
		GitHTTPAllowHosts: allow,
	})
	t.Cleanup(allowed.Close)

	// A credential reference naming no token file is refused on credential_ref
	// before anything is dialled.
	if _, _, err := allowed.ListRemoteRefs(ctx, remote, "missing_token"); !errors.As(err, &validation) || validation.Field != "credential_ref" {
		t.Fatalf("missing token err = %v, want *SourceValidationError on credential_ref", err)
	}

	cleaned, refs, err := allowed.ListRemoteRefs(ctx, remote, "github_ro")
	if err != nil {
		t.Fatalf("ListRemoteRefs: %v", err)
	}
	if cleaned != remote {
		t.Fatalf("cleaned = %q, want %q", cleaned, remote)
	}
	want := []RemoteRef{
		{Name: "main", Kind: "branch", OID: second},
		{Name: "topic", Kind: "branch", OID: head},
		{Name: "v0.1.0", Kind: "tag", OID: head},
		{Name: "v0.2.0", Kind: "tag", OID: second},
	}
	if got := refsKey(refs); got != refsKey(want) {
		t.Fatalf("refs = %s\nwant    %s", got, refsKey(want))
	}
	if hits, _ := handler.counters(); hits == 0 {
		t.Fatal("放行的明文 HTTP 没有触达服务器")
	}

	writeManagedToken(t, f.conn.dir, "wrong_ro", username, "wrong-token-value", 0o600)
	if _, _, err := allowed.ListRemoteRefs(ctx, remote, "wrong_ro"); err == nil {
		t.Fatal("错误令牌不该成功")
	} else {
		mustNotContain(t, err.Error(), "wrong-token-value", username, token)
	}
}

// TestParseSSHHostPort covers the host/port extraction used to record which SSH
// host a trust decision is about: SSH URLs and scp-like forms yield host and
// port (22 when omitted), everything that is not SSH is not one.
func TestParseSSHHostPort(t *testing.T) {
	cases := []struct {
		remote string
		host   string
		port   int
		ok     bool
	}{
		{"git@github.com:org/repo.git", "github.com", 22, true},
		{"ssh://git@gitlab.corp.com:2222/org/repo.git", "gitlab.corp.com", 2222, true},
		{"ssh://git@github.com/org/repo.git", "github.com", 22, true},
		{"ssh://git@[::1]:2200/org/repo.git", "::1", 2200, true},
		{"ssh://[2001:db8::1]/org/repo.git", "2001:db8::1", 22, true},
		{" https://github.com/org/repo.git ", "", 0, false},
		{"https://github.com/org/repo.git", "", 0, false},
		{"http://git.internal:8080/org/app.git", "", 0, false},
		{"https://git.example.test/org/app.git", "", 0, false},
		{"/srv/luwu/sources/app", "", 0, false},
		{"", "", 0, false},
		{"   ", "", 0, false},
		{"not a remote", "", 0, false},
		{"ext::sh -c evil", "", 0, false},
		{"ssh://git:secret@github.com/org/repo.git", "", 0, false},
		{"ssh://git@github.com:0/org/repo.git", "", 0, false},
		{"ssh://git@github.com:70000/org/repo.git", "", 0, false},
		{"git@host:", "", 0, false},
	}
	for _, c := range cases {
		host, port, ok := ParseSSHHostPort(c.remote)
		if host != c.host || port != c.port || ok != c.ok {
			t.Errorf("ParseSSHHostPort(%q) = (%q, %d, %v), want (%q, %d, %v)",
				c.remote, host, port, ok, c.host, c.port, c.ok)
		}
	}
}
