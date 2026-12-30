// Package gitops runs the structured Git operations of the control service:
// fixed argv, no shell, no remote, no automatic commit or push.
//
// It composes the operations §6.1 lists under PrepareWorktree and
// InspectVersion: every call is an argv list built here from validated inputs,
// the main copy is only ever read, and each attempt gets its own branch and
// worktree directory. What a node reports back is checked against the same
// structured questions, so a plan can never be accepted on the strength of a
// path name alone.
//
// Two things are decided here and not left to git: the environment a command
// runs in (see gitEnv — nothing this process inherited may point a command at
// another repository, index or working tree, and nothing may make it wait for
// a person), and whether a path or a branch name is usable at all (see
// branchProblem and checkWorktreePath).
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
	"unicode/utf8"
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
	// ErrWorktreeDirty means the worktree still holds uncommitted or untracked
	// changes: it is not cleaned and the scene is kept as it is.
	ErrWorktreeDirty = errors.New("gitops: worktree has uncommitted or untracked changes")
	// ErrGitUnavailable means the git binary could not be started.
	ErrGitUnavailable = errors.New("gitops: git is unavailable")
)

// problem is one refusal with a stable reason code beside the sentence. The
// code is what a record can carry and a test can compare; the sentence is for
// the person reading the evidence. It wraps the sentinel callers classify by,
// so errors.Is(err, ErrPathRefused) keeps working.
type problem struct {
	code string
	with error
	msg  string
}

func (p *problem) Error() string { return p.with.Error() + ": " + p.msg }
func (p *problem) Unwrap() error { return p.with }

// refused is a path, branch or request field this package will not use.
func refused(code, format string, args ...any) error {
	return &problem{code: code, with: ErrPathRefused, msg: fmt.Sprintf(format, args...)}
}

// problemCode is the reason code of an error, or "" when it carries none.
func problemCode(err error) string {
	var p *problem
	if errors.As(err, &p) {
		return p.code
	}
	return ""
}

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
	// No terminal is attached and none may be opened: stdin stays on the null
	// device, and the environment carries nothing that makes git ask a person
	// for anything (see gitEnv).
	cmd.Stdin = nil
	cmd.Env = gitEnv(os.Environ())
	// A hook or a helper that outlives git must not hold the pipes open: once
	// the command has ended, or its time is up, Wait returns anyway instead of
	// waiting for a process this package never started.
	cmd.WaitDelay = waitDelay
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

// waitDelay bounds how long one command's pipes may stay open after git itself
// has ended or its time is up.
const waitDelay = 2 * time.Second

// gitEnv is the environment every git command runs with: this process's own
// environment with everything git reads as a redirection or as a prompt
// removed, plus the settings that make a command behave the same for every
// caller.
//
// Inheriting a redirection is the dangerous part. GIT_DIR, GIT_COMMON_DIR,
// GIT_WORK_TREE, GIT_INDEX_FILE, GIT_OBJECT_DIRECTORY and
// GIT_ALTERNATE_OBJECT_DIRECTORIES each send a command at another repository,
// working tree, index or object store than the one this attempt is about, and
// git reports success either way: the worktree would be created in someone
// else's repository and every word of the evidence would be true of the wrong
// place. GIT_CEILING_DIRECTORIES and GIT_DISCOVERY_ACROSS_FILESYSTEM change
// which repository is found at all, and GIT_CONFIG_COUNT with its
// GIT_CONFIG_KEY_*/GIT_CONFIG_VALUE_* pairs injects configuration nothing else
// in the record shows. So every GIT_* variable is dropped, and the ones this
// package needs are set again from scratch.
//
// Inheriting a credential path is the other: GIT_ASKPASS, SSH_ASKPASS and a
// user's credential helper would have git try to ask for a password, and the
// control service has no terminal to ask on — the command would not fail, it
// would wait until its time was up.
//
// What is set again, and why:
//
//	GIT_TERMINAL_PROMPT=0   a credential operation fails instead of prompting
//	GCM_INTERACTIVE=never   no credential manager may open its own prompt
//	GIT_CONFIG_NOSYSTEM=1   the machine's /etc/gitconfig does not decide
//	GIT_CONFIG_GLOBAL=null  the user's gitconfig does not decide: a core.hooksPath,
//	                        core.fsmonitor, core.sshCommand or credential.helper
//	                        there is not part of the repository being read
//	GIT_OPTIONAL_LOCKS=0    reading `git status` must not refresh and rewrite the
//	                        main copy's index: the main copy is only ever read
//	LC_ALL=C                one output language, so the output parses the same
//
// Duplicates are never left behind: os/exec would keep the last value of a key,
// which would make the answer depend on the order these settings are appended.
func gitEnv(parent []string) []string {
	env := make([]string, 0, len(parent)+6)
	for _, kv := range parent {
		key, _, _ := strings.Cut(kv, "=")
		switch {
		case hasPrefixFold(key, "GIT_"):
		case strings.EqualFold(key, "SSH_ASKPASS"), strings.EqualFold(key, "SSH_ASKPASS_REQUIRE"):
		case strings.EqualFold(key, "LC_ALL"), strings.EqualFold(key, "LANGUAGE"):
		default:
			env = append(env, kv)
		}
	}
	return append(env,
		"GIT_TERMINAL_PROMPT=0",
		"GCM_INTERACTIVE=never",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_OPTIONAL_LOCKS=0",
		"LC_ALL=C",
	)
}

// hasPrefixFold is a case insensitive prefix test: environment names are case
// insensitive on Windows, and git reads GIT_DIR there as readily as GIT_dir.
func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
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

// subjectLine is the single-line commit subject read from git log: surrounding
// whitespace and any line break are trimmed, and a very long subject is cut by
// runes so a multi-byte character is never split in half.
func subjectLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	const maxSubject = 200
	if utf8.RuneCountInString(s) > maxSubject {
		s = string([]rune(s)[:maxSubject])
	}
	return s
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
	MainPath string
	// TopLevel is the root of the working tree the binding lives in. A binding
	// names a directory; the repository may be larger than that directory, and
	// the path rules need the whole working tree to know what is inside the
	// repository (see checkWorktreePath).
	TopLevel     string
	CommonDir    string
	HeadOID      string
	Branch       string
	Dirty        bool
	DirtyEntries []string
}

// InspectMain reads the main copy without writing to it.
//
// Writing is excluded in both directions: git runs without optional locks
// (see gitEnv), so the index refresh a plain `git status` would write back into
// the main copy does not happen here, and nothing else in this function writes.
//
// The status is the whole working tree's, not only the bound directory's: git
// reports every path of the tree whatever directory it runs in, which is what
// makes "did the main copy change?" answerable from the binding it was given.
func InspectMain(ctx context.Context, r Runner, mainPath string) (RepositoryState, error) {
	state := RepositoryState{MainPath: mainPath}
	res, err := git(ctx, r, mainPath, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(res.Stdout) != "true" {
		return state, ErrNotARepository
	}
	top, err := git(ctx, r, mainPath, "rev-parse", "--path-format=absolute", "--show-toplevel")
	if err != nil {
		return state, err
	}
	state.TopLevel = strings.TrimSpace(top.Stdout)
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
	// NodeOS selects the case folding rule of the path key, which the
	// conservative comparisons use (overlap, "same place"). The allowed-root
	// authorization is exact whatever this says: see withinExact.
	NodeOS string `json:"node_os"`
	// AllowedRoot is the node's allowed root directory.
	AllowedRoot string `json:"allowed_root"`
	// MainPath is the canonical path of the main copy (a binding).
	MainPath string `json:"main_path"`
	// WorktreePath is the directory to create for this attempt.
	WorktreePath string `json:"worktree_path"`
	// Branch is the new branch of this attempt.
	Branch string `json:"branch"`
	// BaselineOID is the complete commit the attempt starts from.
	BaselineOID string `json:"baseline_oid"`
	// BaselineAlgorithm is sha1 or sha256, matching the baseline length.
	BaselineAlgorithm string `json:"baseline_algorithm"`
}

// Prepared is what a worktree directory has to verify as before it may be
// treated as this attempt's own scene, and what was actually observed. The
// caller fills the expectation (Branch, CanonicalPath, HeadOID, MainHeadOID,
// MainDirty, MainDirtyEntries); VerifyWorktree fills the observation
// (CommonDir, HeadOID, ...).
type Prepared struct {
	Branch        string `json:"branch,omitempty"`
	CanonicalPath string `json:"canonical_path,omitempty"`
	PathKey       string `json:"path_key,omitempty"`
	HeadOID       string `json:"head_oid,omitempty"`
	CommonDir     string `json:"common_dir,omitempty"`
	MainHeadOID   string `json:"main_head_oid,omitempty"`
	MainDirty     bool   `json:"main_dirty,omitempty"`
	// MainDirtyEntries is the main copy's uncommitted entries as they were when
	// the attempt started. It is recorded as a list, not only as "was dirty",
	// because the same answer to "is it dirty" can hide one more uncommitted
	// file in the main copy: the boolean cannot tell those apart, the entries
	// can. Nil means the expectation was built without the list, and only the
	// boolean is compared.
	MainDirtyEntries []string `json:"main_dirty_entries,omitempty"`
}

// PrepareWorktree creates one branch and one worktree for one attempt.
//
// Order of the checks, all before anything is written:
//  1. the main copy is a Git work tree and the baseline object exists there and
//     really is a commit;
//  2. the wanted directory resolves inside the allowed root (symlinks are
//     resolved, so a link that leaves the root is refused), does not overlap the
//     main copy or the repository around it, and is either absent or empty — an
//     existing directory is never overwritten;
//  3. the branch name does not exist yet.
//
// After `git worktree add` the result is verified: common dir, HEAD and branch
// must all be the ones this attempt asked for, and the main copy's HEAD and
// uncommitted entries must be unchanged. A failure returns the evidence and
// never removes the directory.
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
	if main.TopLevel != "" {
		evidence = append(evidence, "main_top_level="+main.TopLevel)
	}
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
	// and it must not overlap the main copy or the repository in either
	// direction.
	target, err := checkWorktreePath(osPathView{}, req, main.TopLevel)
	if err != nil {
		evidence = append(evidence, "worktree_path_refused="+problemCode(err))
		return prepared, evidence, err
	}
	prepared.CanonicalPath = target.Canonical
	prepared.PathKey = target.Key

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
		target.Canonical, baseline); err != nil {
		evidence = append(evidence, "worktree_add_failed="+oneLine(err.Error()))
		return prepared, evidence, err
	}

	prepared.Branch = req.Branch
	prepared.MainHeadOID = main.HeadOID
	prepared.MainDirty = main.Dirty
	prepared.MainDirtyEntries = cloneEntries(main.DirtyEntries)
	want := Prepared{
		Branch: req.Branch, CanonicalPath: target.Canonical, HeadOID: baseline,
		MainHeadOID: main.HeadOID, MainDirty: main.Dirty,
		MainDirtyEntries: cloneEntries(main.DirtyEntries),
	}
	if err := VerifyWorktree(ctx, r, req.MainPath, want, &prepared, &evidence); err != nil {
		return prepared, evidence, err
	}
	return prepared, evidence, nil
}

// cloneEntries copies a status list, keeping "clean" (an empty list) distinct
// from "not recorded" (nil).
func cloneEntries(entries []string) []string {
	out := make([]string, len(entries))
	copy(out, entries)
	return out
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
	if want.MainDirtyEntries != nil && !slices.Equal(main.DirtyEntries, want.MainDirtyEntries) {
		// "Dirty" is still true, and the main copy has gained or lost an
		// uncommitted entry: the old conclusion no longer describes it.
		add("main_dirty_entries_changed=" + fmt.Sprint(len(main.DirtyEntries)))
		return fmt.Errorf("%w: the main copy's uncommitted entries changed", ErrVerificationFailed)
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
		observed.MainDirtyEntries = cloneEntries(main.DirtyEntries)
	}
	add("worktree_head=" + head)
	add("worktree_branch=" + want.Branch)
	add("common_dir=" + common)
	return nil
}

// WorktreeStatus is the residual-write check of one worktree: what is modified,
// staged, untracked or ignored inside the attempt's own directory.
type WorktreeStatus struct {
	Path    string `json:"path,omitempty"`
	Branch  string `json:"branch,omitempty"`
	HeadOID string `json:"head_oid,omitempty"`
	// HeadSubject is the one-line subject of the commit HEAD points at. It is
	// an observation for the record: a failure to read it leaves it empty and
	// does not make the status unchecked.
	HeadSubject string    `json:"head_subject,omitempty"`
	Dirty       bool      `json:"dirty,omitempty"`
	Entries     []string  `json:"entries,omitempty"`
	Checked     bool      `json:"checked,omitempty"`
	ObservedAt  time.Time `json:"observed_at,omitempty"`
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
		if status.HeadOID != "" {
			// The subject is recorded beside the OID so a person reading the
			// evidence can tell which commit an attempt stopped at. A failed
			// read leaves it empty: it is an observation, not a verdict.
			if sub, serr := r.Run(ctx, path, []string{"log", "-1", "--format=%s", "HEAD"}); serr == nil && sub.ExitCode == 0 {
				status.HeadSubject = subjectLine(sub.Stdout)
			}
		}
	}
	if branch, berr := r.Run(ctx, path, []string{"symbolic-ref", "--short", "HEAD"}); berr == nil && branch.ExitCode == 0 {
		status.Branch = strings.TrimSpace(branch.Stdout)
	}
	return status, nil
}

// CleanupRequest is one worktree to clean up: the attempt's own directory,
// after its outcome has been decided. Every field is checked again before
// anything is removed — the cleanup trusts the request no more than prepare did.
type CleanupRequest struct {
	// NodeOS selects the case folding rule of the path comparisons, as in
	// PrepareRequest. The allowed-root authorization stays exact.
	NodeOS string `json:"node_os,omitempty"`
	// AllowedRoot is the node's allowed root directory.
	AllowedRoot string `json:"allowed_root"`
	// MainPath is the canonical path of the main copy (a binding).
	MainPath string `json:"main_path"`
	// WorktreePath is the worktree directory to remove.
	WorktreePath string `json:"worktree_path"`
	// Branch is the branch the attempt ran on.
	Branch string `json:"branch"`
	// BaselineOID is the commit the attempt started from, when known. Only a
	// worktree still standing on it has its branch removed.
	BaselineOID string `json:"baseline_oid,omitempty"`
	// BaselineAlgorithm is sha1 or sha256, matching the baseline length.
	BaselineAlgorithm string `json:"baseline_algorithm,omitempty"`
}

// CleanupResult is what a cleanup observed and did. Removed is true both when
// the directory was removed now and when it was already absent (the cleanup is
// idempotent); AlreadyAbsent tells the two apart.
type CleanupResult struct {
	CanonicalPath string `json:"canonical_path"`
	Branch        string `json:"branch"`
	HeadOID       string `json:"head_oid,omitempty"`
	Removed       bool   `json:"removed"`
	AlreadyAbsent bool   `json:"already_absent,omitempty"`
	BranchDeleted bool   `json:"branch_deleted,omitempty"`
}

// CleanupWorktree removes one attempt's worktree after the attempt is over.
//
// It is the only operation in this package that deletes a directory, so every
// check is a refusal first: the directory has to sit inside the allowed root,
// inside the worktree container (.luwu), clear of the main copy and the
// repository around it; it has to be a real directory (not a symlink); it has
// to belong to the same repository as the main copy and stand on the branch
// the request names; and it has to be clean — any staged, unstaged or untracked
// entry keeps the scene with ErrWorktreeDirty. Nothing is ever removed with
// --force, and a scene that does not verify is kept, never deleted.
//
// The branch is removed only when the attempt produced no commit of its own
// (its HEAD is still the baseline): a commit that was recorded as a delivery
// must stay reachable through its branch, or git gc could collect it.
func CleanupWorktree(ctx context.Context, r Runner, req CleanupRequest) (CleanupResult, []string, error) {
	var result CleanupResult
	var evidence []string
	add := func(lines ...string) { evidence = append(evidence, lines...) }

	if err := validateCleanup(req); err != nil {
		return result, evidence, err
	}
	main, err := InspectMain(ctx, r, req.MainPath)
	if err != nil {
		return result, evidence, err
	}
	add("main_head="+main.HeadOID, "main_branch="+main.Branch)
	if main.CommonDir != "" {
		add("common_dir=" + main.CommonDir)
	}
	// The main copy has to be inside the allowed root: a cleanup request must
	// not be a way to reach a repository nobody authorized.
	if _, _, perr := AllowedDirPath(req.NodeOS, req.AllowedRoot, req.MainPath); perr != nil {
		add("main_path_refused=" + problemCode(perr))
		return result, evidence, perr
	}
	root, rerr := resolveExisting(req.AllowedRoot)
	if rerr != nil {
		return result, evidence, refused("allowed-root-unresolved", "allowed root %q cannot be resolved: %v",
			req.AllowedRoot, rerr)
	}
	if main.TopLevel != "" && !withinExact(root, main.TopLevel) {
		add("main_top_level_refused=" + main.TopLevel)
		return result, evidence, refused("outside-allowed-root",
			"the repository %q is outside the allowed root", main.TopLevel)
	}

	// The worktree directory must be strictly inside the allowed root, must not
	// overlap the main copy or the repository around it, and must live inside
	// the worktree container under that root: a directory without .luwu among
	// its components relative to the root is refused, so a mistaken request can
	// never remove someone's main copy, and a root whose own ancestors happen
	// to be named .luwu does not widen the rule. The container directory itself
	// is refused too.
	target, err := checkDirPath(osPathView{}, PrepareRequest{
		NodeOS: req.NodeOS, AllowedRoot: req.AllowedRoot, MainPath: req.MainPath,
		WorktreePath: req.WorktreePath,
	}, main.TopLevel)
	if err != nil {
		add("worktree_path_refused=" + problemCode(err))
		return result, evidence, err
	}
	rel, relErr := filepath.Rel(root, target.Canonical)
	if relErr != nil || !hasPathComponent(rel, WorktreeContainer) ||
		filepath.Base(target.Canonical) == WorktreeContainer {
		add("worktree_path_refused=not-in-worktree-container")
		return result, evidence, refused("not-in-worktree-container",
			"%q is not inside a %s worktree directory under the allowed root", req.WorktreePath, WorktreeContainer)
	}
	result.CanonicalPath = target.Canonical
	result.Branch = req.Branch
	add("worktree_path=" + target.Canonical)

	info, lerr := os.Lstat(target.Canonical)
	switch {
	case os.IsNotExist(lerr):
		// The directory is already gone: prune the stale registration in the
		// main copy and answer the same way a second time would. The branch is
		// left alone: without the scene there is no proof of what it holds.
		if _, perr := git(ctx, r, req.MainPath, "worktree", "prune"); perr != nil {
			add("worktree_prune_failed=" + oneLine(perr.Error()))
			return result, evidence, perr
		}
		result.Removed = true
		result.AlreadyAbsent = true
		add("worktree_absent=true", "worktree_pruned=true")
		return result, evidence, nil
	case lerr != nil:
		return result, evidence, refused("worktree-path-unreadable", "%q cannot be examined: %v", target.Canonical, lerr)
	case info.Mode()&os.ModeSymlink != 0:
		add("worktree_path_refused=symlink")
		return result, evidence, refused("worktree-is-symlink", "%q is a symbolic link", req.WorktreePath)
	case !info.IsDir():
		add("worktree_path_refused=exists-not-a-directory")
		return result, evidence, refused("exists-not-a-directory", "%q exists and is not a directory", target.Canonical)
	}

	// Ownership: the directory must be a worktree of the very repository the
	// main copy belongs to, standing on the branch this attempt ran on.
	commonRes, err := r.Run(ctx, target.Canonical, []string{"rev-parse", "--path-format=absolute", "--git-common-dir"})
	if err != nil {
		return result, evidence, err
	}
	if commonRes.ExitCode != 0 {
		add("worktree_common_dir_missing")
		return result, evidence, fmt.Errorf("%w: the directory is not a worktree", ErrVerificationFailed)
	}
	common := strings.TrimSpace(commonRes.Stdout)
	if common != main.CommonDir {
		add("worktree_common_dir=" + common)
		return result, evidence, fmt.Errorf("%w: the directory belongs to another repository", ErrVerificationFailed)
	}
	branchRes, err := r.Run(ctx, target.Canonical, []string{"symbolic-ref", "--short", "HEAD"})
	if err != nil {
		return result, evidence, err
	}
	if branchRes.ExitCode != 0 {
		// 读不出符号引用（例如 detached HEAD）：无法证明它站在请求的分支上，
		// 与 VerifyWorktree 一样拒绝清理。
		add("worktree_branch_unresolved=true")
		return result, evidence, fmt.Errorf("%w: the worktree is not on a named branch", ErrVerificationFailed)
	}
	if branch := strings.TrimSpace(branchRes.Stdout); branch != req.Branch {
		add("worktree_branch=" + branch)
		return result, evidence, fmt.Errorf("%w: the worktree is on another branch", ErrVerificationFailed)
	}

	// Cleanliness: anything left behind — staged, unstaged or untracked — keeps
	// the scene. The status is also the source of the HEAD the branch decision
	// below is made from.
	status, serr := CheckResidualWrites(ctx, r, target.Canonical, time.Now().UTC())
	if serr != nil {
		add("worktree_status_failed=" + oneLine(serr.Error()))
		return result, evidence, serr
	}
	if !status.Checked {
		add("worktree_status_unchecked=true")
		return result, evidence, fmt.Errorf("%w: the worktree status was not read", ErrVerificationFailed)
	}
	if status.Dirty {
		add("worktree_dirty=true", "worktree_entries="+fmt.Sprint(len(status.Entries)))
		return result, evidence, fmt.Errorf("%w: %d entries left behind", ErrWorktreeDirty, len(status.Entries))
	}
	result.HeadOID = status.HeadOID
	add("worktree_head="+status.HeadOID, "worktree_dirty=false")

	// Never --force: the directory was verified clean above, and git itself
	// refuses anything else.
	if _, err := git(ctx, r, req.MainPath, "worktree", "remove", target.Canonical); err != nil {
		add("worktree_remove_failed=" + oneLine(err.Error()))
		return result, evidence, err
	}
	result.Removed = true
	add("worktree_removed=true")

	if req.BaselineOID != "" && status.HeadOID == req.BaselineOID {
		// No new commit was made on this branch: deleting it loses nothing.
		if _, berr := git(ctx, r, req.MainPath, "branch", "-d", req.Branch); berr != nil {
			// The worktree is gone; a branch that could not be removed stays
			// and is reported, not hidden.
			add("branch_delete_failed=" + oneLine(berr.Error()))
		} else {
			result.BranchDeleted = true
			add("branch_deleted=true")
		}
	} else if status.HeadOID != "" {
		// The attempt committed on its branch: the branch stays so the commit
		// a delivery recorded cannot be collected.
		add("branch_kept=" + status.HeadOID)
	}
	return result, evidence, nil
}

// validateCleanup refuses an incomplete cleanup request before anything is
// asked of git or the disk.
func validateCleanup(req CleanupRequest) error {
	switch {
	case strings.TrimSpace(req.MainPath) == "":
		return refused("no-main-copy", "no main copy given")
	case strings.TrimSpace(req.AllowedRoot) == "":
		return refused("no-allowed-root", "no allowed root given")
	case strings.TrimSpace(req.WorktreePath) == "":
		return refused("no-worktree-directory", "no worktree directory given")
	case strings.TrimSpace(req.Branch) == "":
		return refused("no-branch", "no branch given")
	case !validBranch(req.Branch):
		return refused("branch-name", "%q is not a usable branch name (%s)", req.Branch, branchProblem(req.Branch))
	}
	return nil
}

// hasPathComponent reports whether one component of a canonical path is name.
func hasPathComponent(p, name string) bool {
	for _, c := range pathComponents(p) {
		if c == name {
			return true
		}
	}
	return false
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
		return refused("no-main-copy", "no main copy given")
	case strings.TrimSpace(req.AllowedRoot) == "":
		return refused("no-allowed-root", "no allowed root given")
	case strings.TrimSpace(req.WorktreePath) == "":
		return refused("no-worktree-directory", "no worktree directory given")
	case strings.TrimSpace(req.Branch) == "":
		return refused("no-branch", "no branch given")
	case !validBranch(req.Branch):
		return refused("branch-name", "%q is not a usable branch name (%s)", req.Branch, branchProblem(req.Branch))
	}
	if !validOID(req.BaselineAlgorithm, req.BaselineOID) {
		return &problem{code: "baseline-oid", with: ErrBaselineMissing,
			msg: fmt.Sprintf("%q is not a complete %s object id", req.BaselineOID, req.BaselineAlgorithm)}
	}
	return nil
}

// maxRefComponent is the longest single component a ref may have. A branch is
// stored as a path under refs/heads/, so a longer component is refused by the
// file system rather than by git — after the worktree directory has been made.
const maxRefComponent = 255

// branchProblem reports why a name cannot be the branch of an attempt; "" means
// it can.
//
// The rule is git's own rule for a ref name — the one `git check-ref-format`
// applies — with this service's narrower alphabet on top. Names are built here
// from task, assignment and run ids, so the alphabet only ever needs letters,
// digits and "/._". What matters is the part that is not about the alphabet:
// the name is checked component by component, because git judges a ref as a
// path, not as a string.
//
//   - "task//run" has an empty component, and git refuses it;
//   - "/task/run" and "task/run/" are the same thing spelled at the ends;
//   - ".task/run" and "task/run.lock" name refs git refuses to create, since a
//     component may not start with a dot or end in ".lock";
//   - "task/run." ends in a dot, and "task/.." or "a..b" carries two dots;
//   - "HEAD" and "@" are not names a branch may take;
//   - a leading dash is read as an option by anything that takes the name as an
//     argument, git included.
//
// Without these, a name like "task/run/" or "task//run" would be called into
// git's own hands: it fails after the request has been recorded, or — for a
// name that resolves to a different ref than the caller meant — it succeeds
// and the branch the receipt names is not the branch that exists.
//
// A name that is refused is refused, never repaired: two spellings of one name
// must not quietly become one branch.
func branchProblem(name string) string {
	switch {
	case name == "":
		return "empty"
	case name == "HEAD", name == "@":
		return "reserved-name"
	case strings.HasPrefix(name, "-"):
		return "leading-dash"
	case strings.HasPrefix(name, "/"):
		return "leading-slash"
	case strings.HasSuffix(name, "/"):
		return "trailing-slash"
	case strings.Contains(name, ".."):
		return "two-dots"
	}
	for _, part := range strings.Split(name, "/") {
		switch {
		case part == "":
			return "empty-component"
		case strings.HasPrefix(part, "."):
			return "component-starts-with-dot"
		case strings.HasSuffix(part, "."):
			return "component-ends-with-dot"
		case strings.HasSuffix(part, ".lock"):
			return "component-ends-with-lock"
		case len(part) > maxRefComponent:
			return "component-too-long"
		}
		for _, r := range part {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			case r == '-' || r == '_' || r == '.':
			default:
				return "byte-not-allowed"
			}
		}
	}
	return ""
}

// validBranch accepts the branch names this service builds and nothing else.
func validBranch(name string) bool { return branchProblem(name) == "" }

// ValidBranch is the same rule, exported for the callers that take a branch name
// from somewhere other than a template — a bundle's ref, for one. A name a
// worktree could not be created on is not a name this service will point HEAD
// at, whichever door it came in by.
func ValidBranch(name string) bool { return validBranch(name) }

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

// pathView is the file system the path rules read. Production reads the disk
// (osPathView); the golden cases describe a tree instead, so the rules can be
// exercised on layouts and on node platforms no single machine hosts.
type pathView interface {
	// Resolve names the real location of a path: the longest existing ancestor
	// is followed through symlinks and the remaining components are kept as
	// given. It fails when no ancestor exists at all.
	Resolve(p string) (string, error)
	// Look describes what is at a path, without following a final symlink —
	// a link is not a directory even when it points at one.
	Look(p string) (found, error)
}

// found is what a path is: absent, a directory with this many entries, or
// something that is not a directory.
type found struct {
	Absent  bool
	Dir     bool
	Entries int
}

// osPathView is the pathView over the real disk.
type osPathView struct{}

func (osPathView) Resolve(p string) (string, error) { return resolveExisting(p) }

func (osPathView) Look(p string) (found, error) {
	info, err := os.Lstat(p)
	switch {
	case os.IsNotExist(err):
		return found{Absent: true}, nil
	case err != nil:
		return found{}, err
	case !info.IsDir():
		return found{}, nil
	}
	entries, err := os.ReadDir(p)
	if err != nil {
		return found{}, err
	}
	return found{Dir: true, Entries: len(entries)}, nil
}

// worktreeTarget is the directory an attempt will get: the path as it really
// is, with links resolved, and its comparison key under the node's case rule.
type worktreeTarget struct {
	Canonical string
	Key       string
}

// checkWorktreePath validates the target directory structurally: it must sit
// inside the allowed root, its existing ancestor must resolve (through
// symlinks) to a location still inside the root, it must not overlap the main
// copy or the repository around it, and the directory itself must be absent or
// empty. A plain string prefix comparison is not used: the resolved path is
// compared, so a symlink pointing outside is refused.
//
// The repository is checked in both directions: a worktree inside it would show
// up in its own `git status`, and a main copy inside the worktree would make
// that directory someone else's checkout. Overlap is refused rather than
// resolved. Both the bound directory and the working tree's root are compared:
// a binding may name a directory of a larger clone, and a worktree placed in
// that clone but outside the bound directory is still inside the repository.
//
// The two questions are answered by two different comparisons, and that is
// deliberate. "Is it inside the allowed root?" is an authorization: it is
// answered by withinExact, component by component with case told apart, because
// the node's case rule cannot be assumed — macOS and Windows can both be case
// sensitive, and /Users/A and /Users/a can be two different real directories.
// Folding case there would widen the allowed root on a guess about the node and
// hand out a directory nobody authorized. "Does it overlap the main copy or the
// repository?" is a conflict: it is answered conservatively by withinFolded, so
// two spellings that a case-folding node would treat as one place are refused
// rather than resolved. Neither answer is ever widened by an assumption; the
// declared node OS decides the folding, not the machine this happens to run on.
//
// The returned canonical path is the resolved parent joined with the final
// component, and the path key follows the node's case rule.
func checkWorktreePath(v pathView, req PrepareRequest, repoTop string) (worktreeTarget, error) {
	target, err := checkDirPath(v, req, repoTop)
	if err != nil {
		return target, err
	}

	// The directory must be absent or empty; an existing directory is never
	// taken over, and neither is a link someone left pointing at one.
	what, lookErr := v.Look(target.Canonical)
	switch {
	case lookErr != nil:
		return target, refused("worktree-path-unreadable", "%q cannot be examined: %v", target.Canonical, lookErr)
	case what.Absent:
	case !what.Dir:
		return target, refused("exists-not-a-directory", "%q exists and is not a directory", target.Canonical)
	case what.Entries > 0:
		return target, refused("not-empty", "%q is not empty", target.Canonical)
	}
	return target, nil
}

// checkDirPath is the structural half of checkWorktreePath: the part that
// decides whether this path may be used under this root at all, without asking
// what is already there. It is where the authorization, the resolved-parent
// rule and the overlap rules live, so that a caller which must accept a
// directory that already exists asks the same question about where a path may
// be, and answers "is something there?" itself.
func checkDirPath(v pathView, req PrepareRequest, repoTop string) (worktreeTarget, error) {
	var target worktreeTarget
	root, err := v.Resolve(req.AllowedRoot)
	if err != nil {
		return target, refused("allowed-root-unresolved", "allowed root %q cannot be resolved: %v",
			req.AllowedRoot, err)
	}
	abs, err := filepath.Abs(req.WorktreePath)
	if err != nil {
		return target, refused("worktree-path-unusable", "%v", err)
	}
	parent := filepath.Dir(abs)
	base := filepath.Base(abs)
	if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
		return target, refused("no-final-component", "%q has no usable final component", req.WorktreePath)
	}
	resolvedParent, err := v.Resolve(parent)
	if err != nil {
		return target, refused("parent-unresolved", "parent of %q cannot be resolved: %v",
			req.WorktreePath, err)
	}
	canonical := filepath.Join(resolvedParent, base)
	// The authorization is exact: a node that folds case in its file system is
	// not a promise that two spellings are one place, so the root is never
	// widened by that assumption.
	if !withinExact(root, canonical) {
		return target, refused("outside-allowed-root", "%q is outside the allowed root", req.WorktreePath)
	}
	if sameKey(root, canonical, req.NodeOS) {
		return target, refused("allowed-root-itself", "the allowed root itself is not a worktree")
	}

	// Neither a worktree inside the main copy nor a main copy inside the
	// worktree: both would make "did the main copy change?" unanswerable from
	// its own status.
	for _, other := range []struct {
		code string
		path string
	}{
		{"overlaps-main-copy", req.MainPath},
		{"overlaps-repository", repoTop},
	} {
		if strings.TrimSpace(other.path) == "" {
			continue
		}
		resolved, rerr := v.Resolve(other.path)
		if rerr != nil {
			return target, refused(other.code+"-unresolved", "%q cannot be resolved: %v", other.path, rerr)
		}
		if overlaps(resolved, canonical, req.NodeOS) {
			return target, refused(other.code, "%q overlaps %q", req.WorktreePath, other.path)
		}
	}

	return worktreeTarget{Canonical: canonical, Key: pathKey(canonical, req.NodeOS)}, nil
}

// AllowedDirPath is the authorization half of the worktree rule, exported for
// the callers that create a directory of their own under the same allowed root
// — a node agent placing a repository checkout, for one. It answers one
// question, "may this path be used at all?", and it is answered by the very
// code checkWorktreePath uses: the root is resolved, the parent is resolved
// through any links, the result must still be inside the root with case told
// apart, it must not be the root itself, and no component may climb. Repeating
// those rules elsewhere is how a second, slightly different answer gets made.
//
// It does not ask whether the directory is empty, and it does not take a main
// copy to overlap: a caller that may find a directory already there answers
// that itself, with its own question, and a caller with no repository around it
// has nothing to overlap. The returned canonical path is the resolved parent
// joined with the final component; the key follows the node's case rule and is
// only ever good for the conservative comparisons (see pathKey).
func AllowedDirPath(nodeOS, allowedRoot, path string) (canonical, key string, err error) {
	target, err := checkDirPath(osPathView{}, PrepareRequest{
		NodeOS: nodeOS, AllowedRoot: allowedRoot, WorktreePath: path,
	}, "")
	if err != nil {
		return "", "", err
	}
	return target.Canonical, target.Key, nil
}

// ProblemCode is the stable reason code a refusal carries, or "" when the error
// did not come from this package's own rules. It is what a record can carry and
// a comparison can rely on: the sentence beside it is for a person.
func ProblemCode(err error) string { return problemCode(err) }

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

// foldCase reports whether a node with this OS compares paths without regard to
// case. An OS this package does not know is treated as case sensitive: assuming
// two spellings are one place would accept two places that really are different.
func foldCase(nodeOS string) bool {
	switch strings.ToLower(strings.TrimSpace(nodeOS)) {
	case "darwin", "windows":
		return true
	}
	return false
}

// pathKey is the comparison key of a path on a node: where the file system does
// not tell case apart, two spellings of one directory are one place, so the key
// folds the case. The canonical path itself is never folded — the directory
// keeps the spelling it has on disk.
//
// The key is for the conservative questions only (do these two paths name one
// place? do they overlap?). It is never the basis of the allowed-root
// authorization: that one is exact (see withinExact).
func pathKey(canonical, nodeOS string) string {
	if foldCase(nodeOS) {
		return strings.ToLower(canonical)
	}
	return canonical
}

// sameKey reports whether two canonical paths name the same place on a node
// with this OS.
func sameKey(a, b, nodeOS string) bool { return pathKey(a, nodeOS) == pathKey(b, nodeOS) }

// pathComponents splits a canonical path into its volume and its components, so
// two paths can be compared component by component with case told apart. The
// volume is kept as a component of its own: on Windows "C:" and "c:" are two
// spellings of a drive name, and this comparison does not assume they are the
// same drive. Empty components (a leading separator, a doubled one) and "."
// are dropped; ".." is kept as an ordinary component, so a path that climbs is
// never reported as being inside anything.
func pathComponents(p string) []string {
	vol := filepath.VolumeName(p)
	rest := strings.TrimPrefix(p, vol)
	comps := make([]string, 0, 8)
	if vol != "" {
		comps = append(comps, vol)
	}
	for _, c := range strings.Split(rest, string(filepath.Separator)) {
		if c == "" || c == "." {
			continue
		}
		comps = append(comps, c)
	}
	return comps
}

// withinExact reports whether path is root or lives inside it, compared
// component by component with case told apart.
//
// This is the comparison the allowed root is authorized with. It does not fold
// case and it does not go through filepath.Rel, for two separate reasons. A
// node whose file system folds case is not a promise that two spellings are one
// place: macOS and Windows can both be case sensitive, and /Users/A and
// /Users/a can be two different real directories — folding here would widen
// the allowed root and hand out a directory nobody authorized. And
// filepath.Rel cannot be trusted with the question even on a folding node,
// because on Windows it compares case-insensitively by itself: it would report
// a path as inside a root that only matches when case is ignored. Comparing
// the components here gives the same answer on every machine.
//
// A plain string prefix is not enough either: "/srv/luwu-2" has "/srv/luwu" as
// a prefix and is not inside it.
func withinExact(root, path string) bool {
	rootComps := pathComponents(root)
	pathComps := pathComponents(path)
	if len(pathComps) < len(rootComps) {
		return false
	}
	// A path that climbs is not inside anything: it is refused rather than
	// normalized, so a component list that still has ".." in it can never be
	// read as living under the root.
	for _, c := range pathComps {
		if c == ".." {
			return false
		}
	}
	for i, c := range rootComps {
		if pathComps[i] != c {
			return false
		}
	}
	return true
}

// withinFolded reports whether path is root or lives inside it, compared whole
// segments under the node's case rule. It is the conservative comparison: it
// answers "could these two be the same place on this node?", which is the right
// question for a conflict and the wrong one for an authorization (see
// withinExact). A plain string prefix is not enough: "/srv/luwu-2" has
// "/srv/luwu" as a prefix and is not inside it.
func withinFolded(root, path, nodeOS string) bool {
	rel, err := filepath.Rel(pathKey(root, nodeOS), pathKey(path, nodeOS))
	if err != nil {
		return false
	}
	switch rel {
	case ".", "":
		return true
	case "..":
		return false
	}
	if strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}

// overlaps reports whether two canonical paths share any part: one is the other,
// or one contains the other. Both directions are compared under the node's case
// rule, so two spellings that a folding node would treat as one place count as
// an overlap: a conflict is refused, never resolved by assuming they differ.
func overlaps(a, b, nodeOS string) bool {
	return withinFolded(a, b, nodeOS) || withinFolded(b, a, nodeOS)
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
