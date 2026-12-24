// Package gitops runs the structured Git operations of the control service:
// fixed argv, no shell, no remote, no automatic commit or push.
//
// It composes the operations §6.1 lists under PrepareWorktree and
// InspectVersion: every call is an argv list built here from validated inputs,
// the main copy is only ever read, and each attempt gets its own branch and
// worktree directory. What a node reports back is checked against the same
// structured questions, so a plan can never be accepted on the strength of a
// path name alone.
package gitops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// WorktreeContainer 是允许根目录下承载各次尝试工作树的受管子目录。它必须在主副本
// 之外：工作树建在主副本里面时，主副本的 git status 会多出服务自己造的目录，
// 于是“主副本有没有被改动”这件事再也没法用原始 status 直接回答，只能靠过滤——
// 而过滤会把真正的脏状态一起藏掉。
const WorktreeContainer = ".luwu"

// Errors returned by the operations. None of them is recoverable by guessing:
// an unknown state keeps the scene as it is.
var (
	// ErrNotARepository means the main copy is not a Git work tree.
	ErrNotARepository = errors.New("gitops: not a git repository")
	// ErrBaselineMissing means the wanted commit object does not exist in the
	// main copy, or is not a commit.
	ErrBaselineMissing = errors.New("gitops: baseline commit is not available")
	// ErrPathRefused means the requested worktree directory is outside the
	// allowed root, already exists non-empty, or resolves through a symlink
	// that leaves the root.
	ErrPathRefused = errors.New("gitops: worktree path refused")
	// ErrBranchTaken means the branch name already exists in the repository.
	ErrBranchTaken = errors.New("gitops: branch already exists")
	// ErrVerificationFailed means the scene did not verify as the worktree this
	// attempt created; the scene is kept, never deleted.
	ErrVerificationFailed = errors.New("gitops: worktree verification failed")
	// ErrGitUnavailable means the git binary could not be started.
	ErrGitUnavailable = errors.New("gitops: git is unavailable")
)

// Result is one command result. Stdout and Stderr are bounded by the runner.
type Result struct {
	Argv     []string
	Stdout   string
	Stderr   string
	ExitCode int
}

// Runner executes one fixed argv command in a directory. It never goes through
// a shell, so no input can become a command.
type Runner interface {
	Run(ctx context.Context, dir string, argv []string) (Result, error)
}

// Executor is the real runner: os/exec with the argv as given, a minimal
// environment and a timeout.
type Executor struct {
	// Bin is the git executable; empty means "git" from PATH.
	Bin string
	// Timeout bounds one command; defaults to 30 seconds.
	Timeout time.Duration
	// Now stamps results; defaults to time.Now.
	Now func() time.Time
}

// Run executes one command. A non-zero exit code is not an error: it is part of
// the result the caller interprets. Only failing to start git is an error.
func (e Executor) Run(ctx context.Context, dir string, argv []string) (Result, error) {
	bin := e.Bin
	if bin == "" {
		bin = "git"
	}
	timeout := e.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(cctx, bin, argv...)
	if dir != "" {
		cmd.Dir = dir
	}
	// Git must behave the same for every caller and touch no network and no
	// prompt: no terminal interaction, no credential helper, no shared config
	// that could redirect the operation.
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_ASKPASS=true",
		"LC_ALL=C",
	)
	var stdout, stderr boundedBuffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	res := Result{Argv: slices.Clone(argv), Stdout: stdout.String(), Stderr: stderr.String()}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		return res, fmt.Errorf("%w: %v", ErrGitUnavailable, err)
	}
	return res, nil
}

// maxOutput bounds one command's captured output.
const maxOutput = 1 << 20

// boundedBuffer keeps at most maxOutput bytes, so a huge status listing cannot
// exhaust the control service.
type boundedBuffer struct {
	buf []byte
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if room := maxOutput - len(b.buf); room > 0 {
		if len(p) > room {
			b.buf = append(b.buf, p[:room]...)
		} else {
			b.buf = append(b.buf, p...)
		}
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string { return string(b.buf) }

// git runs one git command and fails unless it exited zero.
func git(ctx context.Context, r Runner, dir string, argv ...string) (Result, error) {
	res, err := r.Run(ctx, dir, argv)
	if err != nil {
		return res, err
	}
	if res.ExitCode != 0 {
		return res, fmt.Errorf("gitops: git %s: %s", strings.Join(argv, " "), oneLine(res.Stderr))
	}
	return res, nil
}

func oneLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// Repository state as read from the main copy. A dirty main copy is recorded
// but never cleaned, stashed or committed: the worktree is created from the
// fixed baseline commit, so uncommitted work in the main copy cannot leak into
// it, and the main copy itself is never modified.
type RepositoryState struct {
	MainPath     string
	CommonDir    string
	HeadOID      string
	Branch       string
	Dirty        bool
	DirtyEntries []string
}

// InspectMain reads the main copy without writing to it.
func InspectMain(ctx context.Context, r Runner, mainPath string) (RepositoryState, error) {
	state := RepositoryState{MainPath: mainPath}
	res, err := git(ctx, r, mainPath, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(res.Stdout) != "true" {
		return state, ErrNotARepository
	}
	common, err := git(ctx, r, mainPath, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return state, err
	}
	state.CommonDir = strings.TrimSpace(common.Stdout)
	if head, herr := git(ctx, r, mainPath, "rev-parse", "--verify", "HEAD^{commit}"); herr == nil {
		state.HeadOID = strings.TrimSpace(head.Stdout)
	}
	if branch, berr := git(ctx, r, mainPath, "symbolic-ref", "--short", "HEAD"); berr == nil {
		state.Branch = strings.TrimSpace(branch.Stdout)
	}
	status, serr := git(ctx, r, mainPath, "status", "--porcelain=v1", "--untracked-files=all")
	if serr != nil {
		return state, serr
	}
	for _, line := range strings.Split(status.Stdout, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		// Every entry is reported, including anything the service itself put
		// there: filtering an entry out of this list would make the answer to
		// "did the main copy change?" depend on who is asking.
		state.DirtyEntries = append(state.DirtyEntries, line)
	}
	state.Dirty = len(state.DirtyEntries) > 0
	return state, nil
}

// PrepareRequest is one worktree to create. Every field was validated before:
// the path is built from the allowed root and the run id, the branch name from
// the task/assignment/run ids, and the baseline is a complete commit object id.
type PrepareRequest struct {
	// NodeOS selects the case folding rule of the path key.
	NodeOS string
	// AllowedRoot is the node's allowed root directory.
	AllowedRoot string
	// MainPath is the canonical path of the main copy (a binding).
	MainPath string
	// WorktreePath is the directory to create for this attempt.
	WorktreePath string
	// Branch is the new branch of this attempt.
	Branch string
	// BaselineOID is the complete commit the attempt starts from.
	BaselineOID string
	// BaselineAlgorithm is sha1 or sha256, matching the baseline length.
	BaselineAlgorithm string
}

// Prepared is what a worktree directory has to verify as before it may be
// treated as this attempt's own scene, and what was actually observed. The
// caller fills the expectation (Branch, CanonicalPath, HeadOID, MainHeadOID,
// MainDirty); VerifyWorktree fills the observation (CommonDir, HeadOID, ...).
type Prepared struct {
	Branch        string
	CanonicalPath string
	PathKey       string
	HeadOID       string
	CommonDir     string
	MainHeadOID   string
	MainDirty     bool
}

// PrepareWorktree creates one branch and one worktree for one attempt.
//
// Order of the checks, all before anything is written:
//  1. the main copy is a Git work tree and the baseline object exists there and
//     really is a commit;
//  2. the wanted directory resolves inside the allowed root (symlinks are
//     resolved, so a link that leaves the root is refused) and is either absent
//     or empty — an existing directory is never overwritten;
//  3. the branch name does not exist yet.
//
// After `git worktree add` the result is verified: common dir, HEAD and branch
// must all be the ones this attempt asked for, and the main copy's HEAD and
// dirty state must be unchanged. A failure returns the evidence and never
// removes the directory.
func PrepareWorktree(ctx context.Context, r Runner, req PrepareRequest) (Prepared, []string, error) {
	var prepared Prepared
	var evidence []string

	if err := validatePrepare(req); err != nil {
		return prepared, evidence, err
	}
	main, err := InspectMain(ctx, r, req.MainPath)
	if err != nil {
		return prepared, evidence, err
	}
	evidence = append(evidence, "main_head="+main.HeadOID, "main_branch="+main.Branch,
		"main_dirty="+boolText(main.Dirty))
	if main.Dirty {
		// Kept for the record only: the main copy is not touched, and the
		// worktree is created from the baseline commit, not from this state.
		evidence = append(evidence, "main_dirty_entries="+fmt.Sprint(len(main.DirtyEntries)))
	}

	// The baseline must be a commit object in this repository.
	kindRes, err := r.Run(ctx, req.MainPath, []string{"cat-file", "-t", req.BaselineOID})
	if err != nil {
		return prepared, evidence, err
	}
	if kindRes.ExitCode != 0 || strings.TrimSpace(kindRes.Stdout) != "commit" {
		evidence = append(evidence, "baseline_object="+oneLine(kindRes.Stdout+kindRes.Stderr))
		return prepared, evidence, ErrBaselineMissing
	}
	oidRes, err := git(ctx, r, req.MainPath, "rev-parse", "--verify", req.BaselineOID+"^{commit}")
	if err != nil {
		return prepared, evidence, ErrBaselineMissing
	}
	baseline := strings.TrimSpace(oidRes.Stdout)
	if baseline != req.BaselineOID {
		evidence = append(evidence, "baseline_resolved="+baseline)
		return prepared, evidence, ErrBaselineMissing
	}

	// The directory must stay inside the allowed root after resolving links,
	// and it must not overlap the main copy in either direction.
	canonicalPath, pathKey, err := checkWorktreePath(req.AllowedRoot, req.MainPath, req.WorktreePath, req.NodeOS)
	if err != nil {
		return prepared, evidence, err
	}
	prepared.CanonicalPath = canonicalPath
	prepared.PathKey = pathKey

	// An existing branch is never reused: every attempt gets its own.
	branchRes, err := r.Run(ctx, req.MainPath, []string{"show-ref", "--verify", "--quiet",
		"refs/heads/" + req.Branch})
	if err != nil {
		return prepared, evidence, err
	}
	if branchRes.ExitCode == 0 {
		return prepared, evidence, ErrBranchTaken
	}

	if _, err := git(ctx, r, req.MainPath, "worktree", "add", "--no-track", "-b", req.Branch,
		canonicalPath, baseline); err != nil {
		evidence = append(evidence, "worktree_add_failed="+oneLine(err.Error()))
		return prepared, evidence, err
	}

	prepared.Branch = req.Branch
	prepared.MainHeadOID = main.HeadOID
	prepared.MainDirty = main.Dirty
	want := Prepared{
		Branch: req.Branch, CanonicalPath: canonicalPath, HeadOID: baseline,
		MainHeadOID: main.HeadOID, MainDirty: main.Dirty,
	}
	if err := VerifyWorktree(ctx, r, req.MainPath, want, &prepared, &evidence); err != nil {
		return prepared, evidence, err
	}
	return prepared, evidence, nil
}

// VerifyWorktree re-checks an existing directory against what this attempt
// asked for. It is used after `git worktree add` and again whenever a
// preparation receipt was lost: only a scene that verifies as this attempt's own
// worktree may be treated as prepared. A scene that does not verify is kept.
func VerifyWorktree(ctx context.Context, r Runner, mainPath string,
	want Prepared, observed *Prepared, evidence *[]string) error {
	add := func(s string) {
		if evidence != nil {
			*evidence = append(*evidence, s)
		}
	}
	main, err := InspectMain(ctx, r, mainPath)
	if err != nil {
		return err
	}
	if main.HeadOID != want.MainHeadOID {
		add("main_head_changed=" + main.HeadOID)
		return fmt.Errorf("%w: the main copy moved", ErrVerificationFailed)
	}
	if main.Dirty != want.MainDirty {
		add("main_dirty_changed=" + boolText(main.Dirty))
		return fmt.Errorf("%w: the main copy's working state changed", ErrVerificationFailed)
	}

	commonRes, err := r.Run(ctx, want.CanonicalPath, []string{"rev-parse", "--path-format=absolute", "--git-common-dir"})
	if err != nil {
		return err
	}
	if commonRes.ExitCode != 0 {
		add("worktree_common_dir_missing")
		return fmt.Errorf("%w: the directory is not a worktree", ErrVerificationFailed)
	}
	common := strings.TrimSpace(commonRes.Stdout)
	if common != main.CommonDir {
		add("worktree_common_dir=" + common)
		return fmt.Errorf("%w: the directory belongs to another repository", ErrVerificationFailed)
	}

	headRes, err := r.Run(ctx, want.CanonicalPath, []string{"rev-parse", "--verify", "HEAD^{commit}"})
	if err != nil {
		return err
	}
	if headRes.ExitCode != 0 {
		add("worktree_head_missing")
		return fmt.Errorf("%w: the worktree has no HEAD", ErrVerificationFailed)
	}
	head := strings.TrimSpace(headRes.Stdout)
	if want.HeadOID != "" && head != want.HeadOID {
		add("worktree_head=" + head)
		return fmt.Errorf("%w: the worktree HEAD is not the baseline", ErrVerificationFailed)
	}

	branchRes, err := r.Run(ctx, want.CanonicalPath, []string{"symbolic-ref", "--short", "HEAD"})
	if err != nil {
		return err
	}
	if branchRes.ExitCode != 0 || strings.TrimSpace(branchRes.Stdout) != want.Branch {
		add("worktree_branch=" + strings.TrimSpace(branchRes.Stdout))
		return fmt.Errorf("%w: the worktree is on another branch", ErrVerificationFailed)
	}

	if observed != nil {
		observed.CommonDir = common
		observed.HeadOID = head
		observed.Branch = want.Branch
		observed.CanonicalPath = want.CanonicalPath
		observed.MainHeadOID = main.HeadOID
		observed.MainDirty = main.Dirty
	}
	add("worktree_head=" + head)
	add("worktree_branch=" + want.Branch)
	add("common_dir=" + common)
	return nil
}

// WorktreeStatus is the residual-write check of one worktree: what is modified,
// staged, untracked or ignored inside the attempt's own directory.
type WorktreeStatus struct {
	Path       string
	Branch     string
	HeadOID    string
	Dirty      bool
	Entries    []string
	Checked    bool
	ObservedAt time.Time
}

// CheckResidualWrites reads the attempt's worktree without changing it. A
// non-empty status means the attempt left work behind, which is kept and shown;
// it is never cleaned automatically.
func CheckResidualWrites(ctx context.Context, r Runner, path string, now time.Time) (WorktreeStatus, error) {
	status := WorktreeStatus{Path: path, ObservedAt: now}
	res, err := r.Run(ctx, path, []string{"status", "--porcelain=v1", "--untracked-files=all"})
	if err != nil {
		return status, err
	}
	if res.ExitCode != 0 {
		return status, fmt.Errorf("%w: %s", ErrVerificationFailed, oneLine(res.Stderr))
	}
	status.Checked = true
	for _, line := range strings.Split(res.Stdout, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		status.Entries = append(status.Entries, line)
	}
	status.Dirty = len(status.Entries) > 0
	if head, herr := r.Run(ctx, path, []string{"rev-parse", "--verify", "HEAD^{commit}"}); herr == nil && head.ExitCode == 0 {
		status.HeadOID = strings.TrimSpace(head.Stdout)
	}
	if branch, berr := r.Run(ctx, path, []string{"symbolic-ref", "--short", "HEAD"}); berr == nil && branch.ExitCode == 0 {
		status.Branch = strings.TrimSpace(branch.Stdout)
	}
	return status, nil
}

// CommitExists reports whether a complete commit object exists in a repository,
// and whether it really is a commit. It never fetches: an unavailable object is
// reported as missing, and the user decides how to publish it.
func CommitExists(ctx context.Context, r Runner, path, oid string) (bool, string, error) {
	kindRes, err := r.Run(ctx, path, []string{"cat-file", "-t", oid})
	if err != nil {
		return false, "", err
	}
	if kindRes.ExitCode != 0 {
		return false, oneLine(kindRes.Stderr), nil
	}
	kind := strings.TrimSpace(kindRes.Stdout)
	return kind == "commit", kind, nil
}

// validatePrepare refuses an incomplete request before anything is asked of git.
func validatePrepare(req PrepareRequest) error {
	switch {
	case strings.TrimSpace(req.MainPath) == "":
		return fmt.Errorf("%w: no main copy given", ErrPathRefused)
	case strings.TrimSpace(req.AllowedRoot) == "":
		return fmt.Errorf("%w: no allowed root given", ErrPathRefused)
	case strings.TrimSpace(req.WorktreePath) == "":
		return fmt.Errorf("%w: no worktree directory given", ErrPathRefused)
	case strings.TrimSpace(req.Branch) == "":
		return fmt.Errorf("%w: no branch given", ErrPathRefused)
	case !validBranch(req.Branch):
		return fmt.Errorf("%w: %q is not a usable branch name", ErrPathRefused, req.Branch)
	}
	if !validOID(req.BaselineAlgorithm, req.BaselineOID) {
		return ErrBaselineMissing
	}
	return nil
}

// validBranch accepts the branch names this service builds and nothing else: no
// leading dash (which git would read as an option), no whitespace, no path
// escapes.
func validBranch(name string) bool {
	if name == "" || strings.HasPrefix(name, "-") || strings.Contains(name, "..") {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '/' || r == '-' || r == '_' || r == '.':
		default:
			return false
		}
	}
	return true
}

func validOID(algorithm, oid string) bool {
	switch algorithm {
	case "sha1":
		return len(oid) == 40 && isHex(oid)
	case "sha256":
		return len(oid) == 64 && isHex(oid)
	}
	return false
}

func isHex(s string) bool {
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f':
		default:
			return false
		}
	}
	return len(s) > 0
}

// checkWorktreePath validates the target directory structurally: it must sit
// inside the allowed root, its existing ancestor must resolve (through
// symlinks) to a location still inside the root, it must not overlap the main
// copy, and the directory itself must be absent or empty. A plain string prefix
// comparison is not used: the resolved path is compared, so a symlink pointing
// outside is refused.
//
// The main copy is checked in both directions: a worktree inside it would show
// up in its status, and a main copy inside the worktree would make that
// directory someone else's checkout. Overlap is refused rather than resolved.
//
// The returned canonical path is the resolved parent joined with the final
// component, and the path key follows the node's case rule.
func checkWorktreePath(allowedRoot, mainPath, worktreePath, nodeOS string) (string, string, error) {
	root, err := resolveExisting(allowedRoot)
	if err != nil {
		return "", "", fmt.Errorf("%w: allowed root %q cannot be resolved: %v", ErrPathRefused, allowedRoot, err)
	}
	abs, err := filepath.Abs(worktreePath)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrPathRefused, err)
	}
	parent := filepath.Dir(abs)
	base := filepath.Base(abs)
	if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
		return "", "", fmt.Errorf("%w: %q has no usable final component", ErrPathRefused, worktreePath)
	}
	resolvedParent, err := resolveExisting(parent)
	if err != nil {
		return "", "", fmt.Errorf("%w: parent of %q cannot be resolved: %v", ErrPathRefused, worktreePath, err)
	}
	canonical := filepath.Join(resolvedParent, base)
	if !within(root, canonical) {
		return "", "", fmt.Errorf("%w: %q is outside the allowed root", ErrPathRefused, worktreePath)
	}
	if canonical == root {
		return "", "", fmt.Errorf("%w: the allowed root itself is not a worktree", ErrPathRefused)
	}

	// The attempt's directory and the main copy may not overlap: neither a
	// worktree inside the main copy nor a main copy inside the worktree. Both
	// would make "did the main copy change?" unanswerable from its own status.
	if strings.TrimSpace(mainPath) != "" {
		resolvedMain, merr := resolveExisting(mainPath)
		if merr != nil {
			return "", "", fmt.Errorf("%w: main copy %q cannot be resolved: %v", ErrPathRefused, mainPath, merr)
		}
		if overlaps(resolvedMain, canonical) {
			return "", "", fmt.Errorf("%w: %q overlaps the main copy %q",
				ErrPathRefused, worktreePath, mainPath)
		}
	}

	// The directory must be absent or empty; an existing directory is never
	// taken over.
	info, statErr := os.Lstat(canonical)
	switch {
	case statErr == nil:
		if !info.IsDir() {
			return "", "", fmt.Errorf("%w: %q exists and is not a directory", ErrPathRefused, canonical)
		}
		entries, readErr := os.ReadDir(canonical)
		if readErr != nil {
			return "", "", fmt.Errorf("%w: %q cannot be read: %v", ErrPathRefused, canonical, readErr)
		}
		if len(entries) > 0 {
			return "", "", fmt.Errorf("%w: %q is not empty", ErrPathRefused, canonical)
		}
	case os.IsNotExist(statErr):
	default:
		return "", "", fmt.Errorf("%w: %q cannot be examined: %v", ErrPathRefused, canonical, statErr)
	}
	return canonical, pathKey(canonical, nodeOS), nil
}

// resolveExisting resolves the longest existing ancestor of a path through
// symlinks, then re-attaches the remaining components. It fails when the path
// does not exist at all.
func resolveExisting(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	// Walk up until something exists, then re-attach the tail.
	var tail []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("%q does not exist", p)
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		resolved, err := filepath.EvalSymlinks(cur)
		if err != nil {
			continue
		}
		return filepath.Join(append([]string{resolved}, tail...)...), nil
	}
}

// within reports whether path is inside root (case folding is applied by pathKey
// where the node requires it, not here).
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// overlaps reports whether two canonical paths share any part: one is the other,
// or one contains the other.
func overlaps(a, b string) bool {
	if a == b {
		return true
	}
	return within(a, b) || within(b, a)
}

// pathKey folds the case of a path on nodes whose file system does not
// distinguish case, so two spellings of one directory cannot both be used.
func pathKey(canonical, nodeOS string) string {
	if nodeOS == "windows" || nodeOS == "darwin" {
		return strings.ToLower(canonical)
	}
	return canonical
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
