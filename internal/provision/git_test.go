package provision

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
