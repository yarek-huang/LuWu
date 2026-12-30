package managedssh

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yarek-huang/LuWu/internal/gitops"
	"github.com/yarek-huang/LuWu/internal/nodeagent"
	"github.com/yarek-huang/LuWu/internal/preflight"
)

// defaultWorkspacesTimeout bounds one node agent call made for the dispatcher.
// A worktree checkout on a real repository is slower than a probe, and a call
// that never ends would hold the node's lock for every other attempt.
const defaultWorkspacesTimeout = 2 * time.Minute

// ErrNoWorkspaceRoute means a node's workspace cannot be reached safely: it is
// neither on this machine nor has a registered managed connection. Nothing is
// done on the control machine in its place.
var ErrNoWorkspaceRoute = errors.New("managedssh: 这个节点的工作树操作既不在本机也没有托管连接")

// ErrBadReceipt means the node answered, and its answer does not describe what
// was asked for: an empty receipt, another commit, another branch, another
// path, or a residual status that was never read. It is a refusal, not a
// transport failure — the worktree it would have described cannot be verified,
// so it is not treated as this attempt's own.
var ErrBadReceipt = errors.New("managedssh: 节点回执与请求不符")

// WorkspacesOptions configures the dispatcher's workspace port.
type WorkspacesOptions struct {
	// Manager reaches the managed nodes. Left nil no managed node is reached.
	Manager *Manager
	// Local are the node ids whose workspace lives on this machine: the nodes
	// the operator bound to a local endpoint. They are the only nodes this port
	// touches locally.
	Local []string
	// Git is the fixed argv git runner used for a local node. The zero value is
	// gitops.Executor.
	Git gitops.Runner
	// Timeout bounds one node agent call. Zero means defaultWorkspacesTimeout.
	Timeout time.Duration
}

// Workspaces is the dispatcher's workspace port: it prepares one attempt's
// worktree on the node that attempt runs on and reads back what an attempt left
// behind.
//
// A managed node is reached through Manager.Call — the node agent runs git there
// — and a node whose workspace is on this machine reuses the same gitops code
// the dispatcher used to run itself. A node that is neither is refused: a
// static remote node with no agent on it has no secure proxy, and preparing its
// worktree on the control machine would silently operate on a path that is not
// the node's.
type Workspaces struct {
	opt   WorkspacesOptions
	local map[string]bool
}

// NewWorkspaces builds the workspace port. It dials nothing: a call is what
// reaches a node.
func NewWorkspaces(opts WorkspacesOptions) *Workspaces {
	local := make(map[string]bool, len(opts.Local))
	for _, node := range opts.Local {
		if node != "" {
			local[node] = true
		}
	}
	if opts.Timeout <= 0 {
		opts.Timeout = defaultWorkspacesTimeout
	}
	return &Workspaces{opt: opts, local: local}
}

// IsLocal reports whether one node's workspace is on this machine. A node that
// is not in it is never operated on locally.
func (w *Workspaces) IsLocal(nodeID string) bool {
	if w == nil {
		return false
	}
	return w.local[nodeID]
}

// Prepare creates one attempt's worktree on the node it belongs to and returns
// what has to be verified about it, together with the evidence the node
// produced.
//
// The dispatcher calls this with the node the attempt runs on: a managed node
// runs the node agent's own prepare, a local node runs gitops here, and a node
// with neither is refused with ErrNoWorkspaceRoute instead of running on the
// control machine.
//
// A managed node's answer is checked against the request before it is handed
// back: an answer that does not name this attempt's commit, branch and path is
// a refusal, not a prepared worktree (see checkPrepared).
func (w *Workspaces) Prepare(ctx context.Context, nodeID string, req gitops.PrepareRequest) (gitops.Prepared, []string, error) {
	var prepared gitops.Prepared
	if w == nil {
		return prepared, nil, ErrNoWorkspaceRoute
	}
	if nodeID == "" {
		return prepared, nil, errors.New("managedssh: 准备工作树必须指明节点")
	}
	if w.local[nodeID] {
		return gitops.PrepareWorktree(ctx, w.git(), req)
	}
	prof, ok := w.managedProfile(nodeID)
	if !ok {
		return prepared, nil, fmt.Errorf("%w: 节点 %q", ErrNoWorkspaceRoute, nodeID)
	}
	callCtx, cancel := context.WithTimeout(ctx, w.opt.Timeout)
	defer cancel()
	resp, err := w.opt.Manager.Call(callCtx, prof, nodeagent.Request{
		Action:  ActionPrepare,
		Root:    prof.Root,
		Prepare: req,
	}, nil)
	if err != nil {
		// A refusal the node reported goes back in the shape the dispatcher
		// classifies: the reason code it sent becomes the gitops sentinel it
		// was made from. Anything else is a transport failure and stays one.
		if resp.Code != "" || resp.Error != "" {
			return resp.Prepared, resp.Evidence, nodeFailureOf(resp)
		}
		return resp.Prepared, resp.Evidence, err
	}
	if verr := checkPrepared(req, resp.Prepared); verr != nil {
		// A receipt that does not describe the request is not handed back as a
		// conclusion; only the evidence the node gave travels with the refusal.
		return gitops.Prepared{}, resp.Evidence, verr
	}
	return resp.Prepared, resp.Evidence, nil
}

// Residual reads back what an attempt left in its worktree without changing it.
// A failure to read it leaves the status unchecked, and unchecked is never
// clean.
//
// What the node reports is checked before it is handed back: a status it never
// read, or one describing another directory, is a refusal (see checkStatus).
func (w *Workspaces) Residual(ctx context.Context, nodeID, path string, at time.Time) (gitops.WorktreeStatus, error) {
	var status gitops.WorktreeStatus
	if w == nil {
		return status, ErrNoWorkspaceRoute
	}
	if nodeID == "" {
		return status, errors.New("managedssh: 查残余写入必须指明节点")
	}
	if w.local[nodeID] {
		return gitops.CheckResidualWrites(ctx, w.git(), path, at)
	}
	prof, ok := w.managedProfile(nodeID)
	if !ok {
		return status, fmt.Errorf("%w: 节点 %q", ErrNoWorkspaceRoute, nodeID)
	}
	callCtx, cancel := context.WithTimeout(ctx, w.opt.Timeout)
	defer cancel()
	resp, err := w.opt.Manager.Call(callCtx, prof, nodeagent.Request{
		Action: ActionResidual,
		Root:   prof.Root,
		Path:   path,
		At:     at,
	}, nil)
	if err != nil {
		if resp.Code != "" || resp.Error != "" {
			return resp.Status, nodeFailureOf(resp)
		}
		return resp.Status, err
	}
	if verr := checkStatus(path, resp.Status); verr != nil {
		// A status about another directory is no status at all: it is not handed
		// back, so a refused receipt can never read as a checked one.
		return gitops.WorktreeStatus{}, verr
	}
	return resp.Status, nil
}

// Cleanup removes one attempt's worktree after the attempt is over. A local
// node runs gitops here; a managed node runs the agent's own cleanup and the
// receipt is checked before it is handed back (see checkCleaned). A node with
// neither route is refused with ErrNoWorkspaceRoute, never cleaned here.
//
// A refusal the node reported goes back in the shape the dispatcher
// classifies: a dirty worktree is gitops.ErrWorktreeDirty, a scene that did
// not verify is gitops.ErrVerificationFailed.
func (w *Workspaces) Cleanup(ctx context.Context, nodeID string, req gitops.CleanupRequest) (gitops.CleanupResult, []string, error) {
	var cleaned gitops.CleanupResult
	if w == nil {
		return cleaned, nil, ErrNoWorkspaceRoute
	}
	if nodeID == "" {
		return cleaned, nil, errors.New("managedssh: 清理工作树必须指明节点")
	}
	if w.local[nodeID] {
		return gitops.CleanupWorktree(ctx, w.git(), req)
	}
	prof, ok := w.managedProfile(nodeID)
	if !ok {
		return cleaned, nil, fmt.Errorf("%w: 节点 %q", ErrNoWorkspaceRoute, nodeID)
	}
	callCtx, cancel := context.WithTimeout(ctx, w.opt.Timeout)
	defer cancel()
	resp, err := w.opt.Manager.Call(callCtx, prof, nodeagent.Request{
		Action:  ActionCleanup,
		Root:    prof.Root,
		Cleanup: req,
	}, nil)
	if err != nil {
		if resp.Code != "" || resp.Error != "" {
			return resp.Cleaned, resp.Evidence, nodeFailureOf(resp)
		}
		return resp.Cleaned, resp.Evidence, err
	}
	if verr := checkCleaned(req, prof, resp.Cleaned); verr != nil {
		// A receipt that does not describe a removed worktree inside the
		// registered root is not handed back as a conclusion.
		return gitops.CleanupResult{}, resp.Evidence, verr
	}
	return resp.Cleaned, resp.Evidence, nil
}

// checkCleaned compares the cleanup receipt a node sent with the request it
// answered. A receipt is a claim: it has to say the worktree was removed (or
// already absent), and the directory it names has to be a canonical path
// inside the node's registered root. A branch the receipt names, if any, has
// to be the branch the request named.
func checkCleaned(req gitops.CleanupRequest, prof Profile, got gitops.CleanupResult) error {
	if !got.Removed {
		return fmt.Errorf("%w: 节点没有报告工作树已移除", ErrBadReceipt)
	}
	if strings.TrimSpace(got.CanonicalPath) == "" {
		return fmt.Errorf("%w: 节点没有报告清理的目录", ErrBadReceipt)
	}
	landed, err := preflight.Canonical(got.CanonicalPath)
	if err != nil {
		return fmt.Errorf("%w: 节点报告的清理路径 %q 不是规范路径: %v",
			ErrBadReceipt, got.CanonicalPath, err)
	}
	root, err := preflight.Canonical(prof.Root)
	if err != nil {
		return fmt.Errorf("%w: 节点登记的根 %q 不是规范路径: %v", ErrBadReceipt, prof.Root, err)
	}
	if !preflight.Within(root, landed, req.NodeOS) {
		return fmt.Errorf("%w: 节点报告的清理路径 %q 不在节点根 %q 之内",
			ErrBadReceipt, got.CanonicalPath, root)
	}
	if got.Branch != "" && req.Branch != "" && got.Branch != req.Branch {
		return fmt.Errorf("%w: 节点报告的分支 %q 不是请求的 %q",
			ErrBadReceipt, got.Branch, req.Branch)
	}
	return nil
}

// checkPrepared compares the receipt a node sent with the plan it answered.
//
// A receipt is a claim, not a promise: the fields travel as decoded JSON, so a
// node answering a different question, an older agent, or nothing at all would
// otherwise read as "prepared". The commit, the branch and the directory all
// have to be the ones this request named, and the directory has to sit inside
// the allowed root the request named — the same three facts provision checks of
// a distributed repository.
func checkPrepared(req gitops.PrepareRequest, got gitops.Prepared) error {
	if strings.TrimSpace(got.CanonicalPath) == "" || strings.TrimSpace(got.Branch) == "" ||
		strings.TrimSpace(got.HeadOID) == "" {
		return fmt.Errorf("%w: 节点没有报告工作树的路径、分支与提交", ErrBadReceipt)
	}
	if got.Branch != req.Branch {
		return fmt.Errorf("%w: 节点报告的分支 %q 不是请求的 %q", ErrBadReceipt, got.Branch, req.Branch)
	}
	if !strings.EqualFold(strings.TrimSpace(got.HeadOID), strings.TrimSpace(req.BaselineOID)) {
		return fmt.Errorf("%w: 节点报告的提交 %s 不是请求的基线 %s",
			ErrBadReceipt, got.HeadOID, req.BaselineOID)
	}
	landed, err := preflight.Canonical(got.CanonicalPath)
	if err != nil {
		return fmt.Errorf("%w: 节点报告的工作树路径 %q 不是规范路径: %v",
			ErrBadReceipt, got.CanonicalPath, err)
	}
	root, err := preflight.Canonical(req.AllowedRoot)
	if err != nil {
		return fmt.Errorf("%w: 请求的允许根 %q 不是规范路径: %v", ErrBadReceipt, req.AllowedRoot, err)
	}
	if !preflight.Within(root, landed, req.NodeOS) {
		return fmt.Errorf("%w: 节点报告的工作树 %q 不在允许根 %q 之内",
			ErrBadReceipt, got.CanonicalPath, root)
	}
	asked, err := preflight.Canonical(req.WorktreePath)
	if err != nil {
		return fmt.Errorf("%w: 请求的工作树路径 %q 不是规范路径: %v",
			ErrBadReceipt, req.WorktreePath, err)
	}
	// The node's case rule decides whether two spellings are one place; two
	// spellings that a case sensitive node tells apart are told apart here too.
	if preflight.Key(landed, req.NodeOS) != preflight.Key(asked, req.NodeOS) {
		return fmt.Errorf("%w: 节点报告的工作树 %q 不是请求的 %q",
			ErrBadReceipt, got.CanonicalPath, req.WorktreePath)
	}
	return nil
}

// checkStatus compares the residual status a node sent with the directory it
// was asked to read. A status the node did not read is never clean, and a
// status about another directory is not this attempt's scene.
func checkStatus(path string, got gitops.WorktreeStatus) error {
	if !got.Checked {
		return fmt.Errorf("%w: 节点没有读成 %q 的状态", ErrBadReceipt, path)
	}
	reported, err := preflight.Canonical(got.Path)
	if err != nil {
		return fmt.Errorf("%w: 节点报告的状态路径 %q 不是规范路径: %v", ErrBadReceipt, got.Path, err)
	}
	asked, err := preflight.Canonical(path)
	if err != nil {
		return fmt.Errorf("%w: 请求的路径 %q 不是规范路径: %v", ErrBadReceipt, path, err)
	}
	if reported != asked {
		return fmt.Errorf("%w: 节点报告的状态路径 %q 不是请求的 %q", ErrBadReceipt, got.Path, path)
	}
	return nil
}

// managedProfile returns the registration of a managed node.
func (w *Workspaces) managedProfile(nodeID string) (Profile, bool) {
	if w.opt.Manager == nil {
		return Profile{}, false
	}
	return w.opt.Manager.Profile(nodeID)
}

func (w *Workspaces) git() gitops.Runner {
	if w.opt.Git != nil {
		return w.opt.Git
	}
	return gitops.Executor{}
}
