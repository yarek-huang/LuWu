package dispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/gitops"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// 工作树的检查与安全清理（#94）。
//
// 两者都只碰这一次尝试自己那棵树：路径与分支来自 worktrees 行，节点侧动作
// 经 Workspaces 交给节点上的 gitops（单机部署时就是本地的同一份 gitops）。
// 清理是唯一会删除目录的动作，它的前提全部是拒绝优先的：
//   - 执行已经不再活跃（有可信的释放证明），隔离与未知结果一律不动；
//   - 工作树存在并读得出状态，归属核对在节点侧 gitops 里再做一次；
//   - 工作区干净：有未提交或未跟踪的改动就保留现场，把脏条目列出来。
//
// 清理成功才写 cleaned_at 与清理结论；失败或被阻断只记录原因，绝不删除行。

// 本包写下的审计动作名。它们只是字符串，不放进 audit 包的常量表，避免为一个
// 波次改公共词汇表。
const (
	auditActionRunStop         = "run.stop"
	auditActionWorktreeCleanup = "worktree.cleanup"
)

// WorktreeInspection 是一次工作树检查观测到的事实。
type WorktreeInspection struct {
	RunID         string
	WorktreeID    string
	NodeID        string
	Branch        string
	CanonicalPath string
	BaselineOID   string
	// HeadOID 与 HeadAlgorithm 是这次观测到的 HEAD；读不出来时保留上一次的值。
	HeadOID       string
	HeadAlgorithm string
	// HeadSubject 是 HEAD 指向提交的标题；只作记录，读不到不影响 Checked。
	HeadSubject string
	// Dirty / Entries 是残留改动：未提交、未暂存或未跟踪的条目。
	Dirty   bool
	Entries []string
	// Checked 为假表示状态没有读成；未读成永远不是干净。
	Checked    bool
	ObservedAt time.Time
	// CheckedAt 是写回 worktrees.head_checked_at 的时刻（毫秒）。
	CheckedAt int64
	// CleanedAt 非空表示这棵树已经被安全清理过。
	CleanedAt         *int64
	CleanupDetail     string
	CleanupResultJSON string
}

// InspectWorktree 读一次执行工作树的现场并把最新事实写回 worktrees。
//
// 状态本身经 Workspaces.Residual（节点侧 gitops.CheckResidualWrites）取回：
// 节点不是本机时，那棵树只存在于节点上。最新 head_oid 与 head_algorithm 只在
// 状态读成（Checked）时才写回，head_checked_at 记下这次观测时刻；分支、路径与
// 基线是不可改的列，这里不碰。
func (s *Service) InspectWorktree(ctx context.Context, runID string) (WorktreeInspection, error) {
	var out WorktreeInspection
	run, err := s.deps.Store.Run(ctx, s.deps.Store.Read(), runID)
	if err != nil {
		return out, err
	}
	worktree, err := s.deps.Store.WorktreeForRun(ctx, s.deps.Store.Read(), run.ID)
	if err != nil {
		return out, err
	}

	now := s.deps.Now().UTC()
	status, serr := s.residualWrites(ctx, worktree.NodeID, worktree.CanonicalPath, now)
	if serr != nil {
		return out, serr
	}

	checkedAt := now.UnixMilli()
	headAlgorithm := ""
	headOID := strings.TrimSpace(status.HeadOID)
	if headOID != "" {
		headAlgorithm = oidAlgorithm(headOID, worktree.BaselineAlgorithm)
	}
	if status.Checked {
		// 只有读成了才写回：一份没读成的状态不是干净，也不是“HEAD 变了”。
		// 恢复只读副本（ModeRecovery）绝不写库：先读安装模式，只有活跃安装
		// 才写回头；只读副本上保持原 head_checked_at（没有就 0）。
		inst, ierr := s.deps.Store.Installation(ctx, s.deps.Store.Read())
		if ierr == nil && inst.Mode == sqlite.ModeActive {
			if werr := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
				return s.deps.Store.SetWorktreeHeads(ctx, tx, worktree.ID, headAlgorithm, headOID, checkedAt, checkedAt)
			}); werr != nil {
				return out, werr
			}
		} else {
			checkedAt = 0
			if worktree.HeadCheckedAt != nil {
				checkedAt = *worktree.HeadCheckedAt
			}
		}
	}

	out = WorktreeInspection{
		RunID: run.ID, WorktreeID: worktree.ID, NodeID: worktree.NodeID,
		Branch: worktree.Branch, CanonicalPath: worktree.CanonicalPath,
		BaselineOID: worktree.BaselineOID,
		HeadOID:     headOID, HeadAlgorithm: headAlgorithm,
		HeadSubject:   status.HeadSubject,
		Dirty:         status.Checked && status.Dirty,
		Entries:       status.Entries,
		Checked:       status.Checked,
		ObservedAt:    status.ObservedAt,
		CheckedAt:     checkedAt,
		CleanedAt:     worktree.CleanedAt,
		CleanupDetail: worktree.CleanupDetail, CleanupResultJSON: worktree.CleanupResultJSON,
	}
	if out.Entries == nil {
		out.Entries = []string{}
	}
	if out.ObservedAt.IsZero() {
		out.ObservedAt = now
	}
	if out.HeadOID == "" {
		if worktree.HeadOID != nil {
			out.HeadOID = *worktree.HeadOID
		}
		if worktree.HeadAlgorithm != nil {
			out.HeadAlgorithm = *worktree.HeadAlgorithm
		}
	}
	return out, nil
}

// oidAlgorithm 由摘要长度判断算法，长度不认识时退回基线算法（同一仓库的
// 对象格式由仓库决定，基线算法就是一个可信的缺省）。
func oidAlgorithm(oid, fallback string) string {
	switch len(oid) {
	case 40:
		return "sha1"
	case 64:
		return "sha256"
	}
	if fallback == "sha256" {
		return "sha256"
	}
	return "sha1"
}

// WorktreeCleanupIn 是一次安全清理请求。
type WorktreeCleanupIn struct {
	// ActorID 是发起清理的人。
	ActorID string
	// RunID 是要清理其工作树的执行。
	RunID string
	// Reason 是清理原因，必须记录。
	Reason string
	// RequestID 是审计用的请求身份（可空）。
	RequestID string
}

// WorktreeCleanupOut 是一次安全清理的结果。
type WorktreeCleanupOut struct {
	RunID         string
	WorktreeID    string
	NodeID        string
	Branch        string
	CanonicalPath string
	// Removed 为真表示目录已移除（或调用前就已不在）；BranchDeleted 表示这次
	// 一并删掉了尝试自己的分支（仅当它没有产生任何提交时才删）。
	Removed       bool
	AlreadyAbsent bool
	BranchDeleted bool
	HeadOID       string
	// CleanedAt 是 worktrees.cleaned_at（毫秒）；AlreadyCleaned 表示这棵树在
	// 这次调用之前就已经清理过，结果按记录返回。
	CleanedAt      int64
	AlreadyCleaned bool
	Detail         string
	Evidence       []string
	// CleanupResultJSON 是记录里存下的 gitops.CleanupResult。
	CleanupResultJSON string
	// DirtyEntries 列出阻断清理的脏条目（仅在被脏工作树阻断时有值）。
	DirtyEntries []string
	// RunActive / RunPhase 是清理后执行的占用状态（清理要求它已经不再活跃）。
	RunActive bool
	RunPhase  string
}

// CleanupRunWorktree 安全清理一次已结束执行的工作树。
//
// 只有执行已不再活跃（有可信释放证明）、工作树存在且干净时才真的删除目录与
// （未产生提交的）分支。脏工作树、读不出状态、归属核对失败都是可读的阻断：
// 现场原样保留，原因写回 worktrees 的 cleanup_detail，不置 cleaned_at。
func (s *Service) CleanupRunWorktree(ctx context.Context, in WorktreeCleanupIn) (WorktreeCleanupOut, error) {
	var out WorktreeCleanupOut
	if strings.TrimSpace(in.Reason) == "" {
		return out, refuse(RefuseConfirmation, "清理工作树必须记录原因")
	}
	run, err := s.deps.Store.Run(ctx, s.deps.Store.Read(), in.RunID)
	if err != nil {
		return out, err
	}
	if run.Active {
		return out, refuse(RefuseRunStillActive, "执行仍未结束，不能清理工作树").
			With("run_id", run.ID).With("phase", run.Phase).With("active", true)
	}
	if run.Isolated {
		return out, refuse(RefuseRunIsolated, "执行已隔离，工作树是现场，禁止自动清理").
			With("run_id", run.ID)
	}
	if run.ReleaseProofID == nil {
		return out, refuse(RefuseReleaseProofNeeded, "清理工作树需要执行的可信释放证明").
			With("run_id", run.ID)
	}
	proof, perr := s.deps.Store.LatestReconciliation(ctx, s.deps.Store.Read(), run.ID)
	if perr != nil || proof.Conclusion == nil ||
		(*proof.Conclusion != sqlite.ReconcileConclusionEnded &&
			*proof.Conclusion != sqlite.ReconcileConclusionNotStarted) {
		return out, refuse(RefuseReleaseProofNeeded, "清理工作树需要上一个执行的可信释放证明").
			With("run_id", run.ID)
	}

	worktree, err := s.deps.Store.WorktreeForRun(ctx, s.deps.Store.Read(), run.ID)
	if err != nil {
		return out, err
	}
	out.RunID, out.WorktreeID, out.NodeID = run.ID, worktree.ID, worktree.NodeID
	out.Branch, out.CanonicalPath = worktree.Branch, worktree.CanonicalPath

	if worktree.CleanedAt != nil {
		// 已经清理过：幂等返回记录里的结论，不再碰节点。
		out.CleanedAt, out.AlreadyCleaned = *worktree.CleanedAt, true
		out.Detail, out.CleanupResultJSON = worktree.CleanupDetail, worktree.CleanupResultJSON
		out.RunActive, out.RunPhase = run.Active, run.Phase
		var stored gitops.CleanupResult
		if json.Unmarshal([]byte(worktree.CleanupResultJSON), &stored) == nil {
			out.Removed, out.AlreadyAbsent, out.BranchDeleted = stored.Removed, stored.AlreadyAbsent, stored.BranchDeleted
			out.HeadOID = stored.HeadOID
			if stored.CanonicalPath != "" {
				out.CanonicalPath = stored.CanonicalPath
			}
			if stored.Branch != "" {
				out.Branch = stored.Branch
			}
		}
		return out, nil
	}

	node, err := s.deps.Store.Node(ctx, s.deps.Store.Read(), worktree.NodeID)
	if err != nil {
		return out, refuse(RefuseWorktreeUnverified, "找不到工作树所在的节点，无法核对归属").
			With("node_id", worktree.NodeID)
	}
	binding, berr := s.deps.Store.Binding(ctx, s.deps.Store.Read(), deref(run.BindingID))
	if berr != nil {
		return out, refuse(RefuseWorktreeUnverified, "找不到这次执行绑定的主副本，无法核对归属").
			With("binding_id", deref(run.BindingID))
	}

	now := s.deps.Now().UTC()
	nowMS := now.UnixMilli()

	// 先读一次现场：读不出状态或读不到成干净，都不往下走。
	status, serr := s.residualWrites(ctx, node.ID, worktree.CanonicalPath, now)
	if serr != nil {
		if errors.Is(serr, gitops.ErrVerificationFailed) || errors.Is(serr, gitops.ErrPathRefused) {
			s.noteCleanupRefusal(ctx, worktree.ID, "工作树核验失败："+truncate(serr.Error()), nowMS)
			return out, refuse(RefuseWorktreeUnverified, "工作树没有通过归属核对，现场保留").
				With("run_id", run.ID).With("path", worktree.CanonicalPath).With("reason", truncate(serr.Error()))
		}
		s.noteCleanupRefusal(ctx, worktree.ID, "读取工作树状态失败："+truncate(serr.Error()), nowMS)
		return out, serr
	}
	if status.Checked {
		headOID := strings.TrimSpace(status.HeadOID)
		algo := ""
		if headOID != "" {
			algo = oidAlgorithm(headOID, worktree.BaselineAlgorithm)
		}
		_ = s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			return s.deps.Store.SetWorktreeHeads(ctx, tx, worktree.ID, algo, headOID, nowMS, nowMS)
		})
	}
	if !status.Checked {
		s.noteCleanupRefusal(ctx, worktree.ID, "工作树状态没有读成，不能确认干净", nowMS)
		return out, refuse(RefuseWorktreeUnverified, "工作树状态没有读成，不能确认干净，现场保留").
			With("run_id", run.ID).With("path", worktree.CanonicalPath)
	}
	if status.Dirty {
		entries := append([]string{}, status.Entries...)
		s.noteCleanupRefusal(ctx, worktree.ID, "工作树有未提交或未跟踪的改动："+strings.Join(entries, "; "), nowMS)
		return out, refuse(RefuseWorktreeDirty, "工作树还有未提交或未跟踪的改动，现场保留").
			With("run_id", run.ID).With("path", worktree.CanonicalPath).With("dirty_entries", entries)
	}

	req := gitops.CleanupRequest{
		NodeOS: node.OS, AllowedRoot: node.AllowedRoot, MainPath: binding.CanonicalPath,
		WorktreePath: worktree.CanonicalPath, Branch: worktree.Branch,
		BaselineOID: worktree.BaselineOID, BaselineAlgorithm: worktree.BaselineAlgorithm,
	}
	cleaned, evidence, cerr := s.cleanupWorktree(ctx, node.ID, req)
	if cerr != nil {
		switch {
		case errors.Is(cerr, gitops.ErrWorktreeDirty):
			s.noteCleanupRefusal(ctx, worktree.ID, "清理被拒绝：工作树不干净", nowMS)
			return out, refuse(RefuseWorktreeDirty, "工作树还有未提交或未跟踪的改动，现场保留").
				With("run_id", run.ID).With("path", worktree.CanonicalPath).
				With("dirty_entries", status.Entries).With("reason", truncate(cerr.Error()))
		case errors.Is(cerr, gitops.ErrVerificationFailed), errors.Is(cerr, gitops.ErrPathRefused):
			s.noteCleanupRefusal(ctx, worktree.ID, "清理被拒绝："+truncate(cerr.Error()), nowMS)
			return out, refuse(RefuseWorktreeUnverified, "工作树没有通过归属核对，现场保留").
				With("run_id", run.ID).With("path", worktree.CanonicalPath).
				With("reason", truncate(cerr.Error())).With("evidence", evidence)
		default:
			s.noteCleanupRefusal(ctx, worktree.ID, "清理失败："+truncate(cerr.Error()), nowMS)
			return out, cerr
		}
	}

	resultJSONBytes, _ := json.Marshal(cleaned)
	resultJSON := string(resultJSONBytes)
	detail := "安全清理完成：目录已移除"
	if cleaned.AlreadyAbsent {
		detail = "安全清理完成：目录在清理前已不存在"
	}
	if cleaned.BranchDeleted {
		detail += "；分支已删除（尝试没有产生提交）"
	} else if cleaned.Branch != "" {
		detail += "；分支保留"
	}
	cleanedAt := nowMS

	requestID := in.RequestID
	err = s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		cur, rerr := s.deps.Store.Run(ctx, tx, run.ID)
		if rerr != nil {
			return rerr
		}
		if cur.Active {
			return refuse(RefuseRunStillActive, "执行又重新变为活跃，不能清理工作树").
				With("run_id", run.ID).With("phase", cur.Phase)
		}
		if merr := s.deps.Store.MarkWorktreeCleaned(ctx, tx, worktree.ID, cleanedAt, detail, resultJSON, cleanedAt); merr != nil {
			return merr
		}
		if aerr := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
			RequestID: requestID, ActorID: in.ActorID, ObjectID: run.ID,
			Action: auditActionWorktreeCleanup, Result: audit.ResultOK,
			Summary: "清理已结束执行的工作树 " + worktree.CanonicalPath + "（" + worktree.Branch + "）",
		}, cleanedAt); aerr != nil {
			return aerr
		}
		_, eerr := s.deps.Store.AppendBusinessEvent(ctx, tx, "worktree.cleaned", run.ID, map[string]any{
			"run_id": run.ID, "worktree_id": worktree.ID, "branch": worktree.Branch,
			"canonical_path": worktree.CanonicalPath, "removed": cleaned.Removed,
			"already_absent": cleaned.AlreadyAbsent, "branch_deleted": cleaned.BranchDeleted,
			"head_oid": cleaned.HeadOID,
		}, cleanedAt)
		return eerr
	})
	if err != nil {
		return out, err
	}

	out.Removed, out.AlreadyAbsent, out.BranchDeleted = cleaned.Removed, cleaned.AlreadyAbsent, cleaned.BranchDeleted
	out.HeadOID = cleaned.HeadOID
	out.CleanedAt, out.Detail, out.Evidence = cleanedAt, detail, evidence
	out.CleanupResultJSON = resultJSON
	out.RunActive = false
	if fresh, ferr := s.deps.Store.Run(ctx, s.deps.Store.Read(), run.ID); ferr == nil {
		out.RunActive, out.RunPhase = fresh.Active, fresh.Phase
	}
	return out, nil
}

// cleanupWorktree 在节点上清理一棵工作树：接了 Workspaces 就交给节点，
// 否则是单机部署，本机 gitops 直接做。
func (s *Service) cleanupWorktree(ctx context.Context, nodeID string, req gitops.CleanupRequest) (gitops.CleanupResult, []string, error) {
	if s.deps.Workspaces != nil {
		return s.deps.Workspaces.Cleanup(ctx, nodeID, req)
	}
	return gitops.CleanupWorktree(ctx, s.deps.Git, req)
}

// noteCleanupRefusal 记下一次被阻断的清理原因：只写备注，不置 cleaned_at，
// 不清任何东西。写失败只记日志——阻断本身已经由返回值告知调用方。
func (s *Service) noteCleanupRefusal(ctx context.Context, worktreeID, detail string, now int64) {
	if err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return s.deps.Store.RecordWorktreeCleanupNote(ctx, tx, worktreeID, truncate(detail), now)
	}); err != nil {
		s.deps.Logger.Log(ctx, slog.LevelWarn, "worktree_cleanup_note_not_recorded",
			"worktree_id", worktreeID, "reason", err.Error())
	}
}
