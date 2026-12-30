package managedssh

import (
	"github.com/yarek-huang/LuWu/internal/gitops"
	"github.com/yarek-huang/LuWu/internal/nodeagent"
)

// This file is how a refusal the node reported is put back into the shape the
// dispatcher classifies.
//
// The node runs the same gitops code the control service would have run, so the
// refusal it reports is the same refusal — only the value has crossed a process
// boundary as a reason code. Turning that code back into the sentinel it was
// made from is what keeps one classification for both paths: a worktree outside
// the allowed root is ErrPathRefused whether it was refused here or there.

// gitopsRefusals are the reason codes gitops itself attaches to a refusal it
// wraps in ErrPathRefused. They travel through the node agent's response as
// they are, so they are turned back into that same sentinel.
var gitopsRefusals = map[string]bool{
	"allowed-root-itself":       true,
	"allowed-root-unresolved":   true,
	"branch-name":               true,
	"exists-not-a-directory":    true,
	"no-allowed-root":           true,
	"no-branch":                 true,
	"no-final-component":        true,
	"no-main-copy":              true,
	"no-worktree-directory":     true,
	"not-empty":                 true,
	"not-in-worktree-container": true,
	"outside-allowed-root":      true,
	"parent-unresolved":         true,
	"worktree-is-symlink":       true,
	"worktree-path-unreadable":  true,
	"worktree-path-unusable":    true,
}

// nodeFailure is one refusal a managed node reported: the reason code it sent
// and the sentence that came with it, wrapped around the gitops sentinel the
// code means when there is one.
type nodeFailure struct {
	code string
	msg  string
	with error
}

func (e *nodeFailure) Error() string {
	if e.msg == "" {
		return "managedssh: 节点拒绝（" + e.code + "）"
	}
	return e.msg
}

// Unwrap exposes the gitops sentinel the code stands for, so errors.Is works
// the same way for a refusal that came from a node as for one made here.
func (e *nodeFailure) Unwrap() error { return e.with }

// nodeFailureOf turns one node response into the error the dispatcher expects.
func nodeFailureOf(resp nodeagent.Response) error {
	code := resp.Code
	return &nodeFailure{code: code, msg: resp.Error, with: sentinelForCode(code)}
}

// sentinelForCode maps a reported reason code back onto the gitops sentinel it
// was made from. A code with no sentinel behind it stays a plain refusal: nothing
// is guessed into a classification.
func sentinelForCode(code string) error {
	switch code {
	case "":
		return nil
	case nodeagent.CodeGitUnavailable:
		return gitops.ErrGitUnavailable
	// The node agent reports these by the names gitops uses for the sentinels
	// that carry no code of their own.
	case "branch-taken":
		return gitops.ErrBranchTaken
	case "baseline-missing", "baseline-oid":
		return gitops.ErrBaselineMissing
	case "not-a-repository":
		return gitops.ErrNotARepository
	// A request field the node refused is the same refusal gitops makes with
	// ErrPathRefused.
	case nodeagent.CodeBadRequest, nodeagent.CodePathRefused, nodeagent.CodePathNotEmpty:
		return gitops.ErrPathRefused
	// A worktree with uncommitted or untracked changes is not cleaned: the
	// scene is kept and the dispatcher sees the same refusal gitops makes.
	case nodeagent.CodeWorktreeDirty:
		return gitops.ErrWorktreeDirty
	// A scene that did not verify is kept, never deleted, and is not a path
	// refusal.
	case nodeagent.CodeHeadMismatch, nodeagent.CodeDirDirty, nodeagent.CodeOwnership:
		return gitops.ErrVerificationFailed
	}
	if gitopsRefusals[code] {
		return gitops.ErrPathRefused
	}
	return nil
}
