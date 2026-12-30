package httpapi

// Wave 3（#96）的运行控制入口：停止执行、工作树检查与安全清理。
//
// 这三个端点只是把 #94 已经写好的业务层暴露成浏览器契约，自己不判断“是否已
// 停住/是否可清理”：判定全在 dispatch 包里。HTTP 层只做三件事：
//
//   - 权限与请求信封：会话、Origin、CSRF；写动作的 Idempotency-Key 与 If-Match；
//   - 结果形状：响应 data 平铺，错误按 dispatch 拒绝原因映射成状态码；
//   - 顺序：恢复只读先拒绝、修订不符先拒绝，任何节点动作都在写事务之外发生。
//
// 注意停止与清理的节点动作由 dispatch.Service 自己完成（含它自己的写事务），
// 所以这里不把它塞进 runIdempotent 的事务里，而是像 reconcile 的观测那样先做
// 节点调用（同一 key 已存结果时跳过），再把结果交给 runIdempotent 记下来。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/yarek-huang/LuWu/internal/dispatch"
	"github.com/yarek-huang/LuWu/internal/gitops"
	"github.com/yarek-huang/LuWu/internal/managedssh"
	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// 运行控制端点自己的错误码。它们只属于这个特性，不进 errors.go 的通用词汇表。
const (
	// CodeInvalidAction: 停止动作不是 interrupt 或 terminate（422）。
	CodeInvalidAction = "INVALID_ACTION"
	// CodeWorktreeUnavailable: 工作树的节点侧动作没有完成（节点不可达、工作树
	// 动作没有路由、或节点侧 git 核验失败），调用方可以稍后重试或去检查节点。
	CodeWorktreeUnavailable = "WORKTREE_UNAVAILABLE"
)

// stopRunBody 是一次停止执行的请求体。
type stopRunBody struct {
	Action string `json:"action"`
	Reason string `json:"reason"`
}

// stopRunView 是 POST /runs/{id}/stop 的响应 data（#97 契约，平铺）。
//
// State 只按服务端给出的字面值呈现（requested / pending / confirmed）；
// released 才是唯一能说明“这次调用是否释放了执行”的字段：停止意图 pending
// 或 interrupt 都如实返回 released=false，绝不把“请求已记录”当停止事实。
type stopRunView struct {
	RunID          string `json:"run_id"`
	StopIntentID   string `json:"stop_intent_id"`
	Action         string `json:"action"`
	State          string `json:"state"`
	Released       bool   `json:"released"`
	ReleaseProofID string `json:"release_proof_id,omitempty"`
	Detail         string `json:"detail,omitempty"`
	// AlreadyEnded 为真表示这次停止请求前执行就已经结束：没有写新的停止意图，
	// 也没有任何待确认的动作（避免界面把它说成「仍占用分工」）。
	AlreadyEnded bool `json:"already_ended,omitempty"`
}

// handleStopRun 请求停止一次执行（terminate 终止进程，interrupt 只中断输入）。
//
// 停止意图先落库；只有运行时给出可信的结束事实、且核对通过时才会写释放证明并
// 释放执行。运行时端口未接线时如实返回 pending 与可读原因，不假装已经停住。
func (s *Server) handleStopRun(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	svc, apiErr := s.requireDispatch()
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	runID := r.PathValue("id")
	var req stopRunBody
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	prechecks := func() (int64, string, *apiError) {
		key := strings.TrimSpace(r.Header.Get(IdempotencyHeader))
		if key == "" {
			return 0, "", newError(http.StatusBadRequest, CodeIdempotencyKeyRequired,
				"写动作必须带 Idempotency-Key")
		}
		if len(key) > 200 {
			return 0, "", newError(http.StatusBadRequest, CodeInvalidRequest, "Idempotency-Key 过长")
		}
		ifMatch, matchErr := parseIfMatch(r)
		if matchErr != nil {
			return 0, "", matchErr
		}
		run, err := s.deps.Store.Run(r.Context(), s.deps.Store.Read(), runID)
		if err != nil {
			return 0, "", storeError(err)
		}
		if ifMatch == nil {
			return 0, "", newError(http.StatusPreconditionRequired, CodePreconditionRequired,
				"停止执行必须带 If-Match（执行修订）").with("current_revision", run.Revision)
		}
		// 恢复只读模式不向节点发停止请求：这是业务写入。
		if apiErr := s.writableNow(r.Context()); apiErr != nil {
			return 0, "", apiErr
		}
		// 归档任务（或归档父项目下的任务）不再接受写动作（#88/#89）。
		if _, err := s.liveTask(r.Context(), s.deps.Store.Read(), run.TaskID); err != nil {
			return 0, "", asAPIError(err)
		}
		return *ifMatch, key, nil
	}
	ifMatch, key, apiErr := prechecks()
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}

	// 同一 key 的重放不再调用节点：结果已经存在，交由 runIdempotent 回放。
	var out dispatch.StopRunOut
	if !s.hasStoredResult(r.Context(), sc.actorID, "run.stop", key) {
		expected := ifMatch
		res, err := svc.StopRun(r.Context(), dispatch.StopRunIn{
			ActorID: sc.actorID, RunID: runID, Action: req.Action, Reason: req.Reason,
			RequestID: requestID(r), IdempotencyKey: key, ExpectRevision: &expected,
		})
		if err != nil {
			writeError(w, r, stopError(err))
			return
		}
		out = res
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "run.stop", target: runID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			view := stopRunView{
				RunID: out.RunID, StopIntentID: out.StopIntentID, Action: out.Action,
				State: out.State, Released: out.Released,
				ReleaseProofID: out.ReleaseProofID, Detail: out.Detail,
				AlreadyEnded: out.AlreadyEnded,
			}
			if view.RunID == "" {
				view.RunID = runID
			}
			if view.State == "" {
				// 已结束的执行没有停止意图可报（没有写过停止请求）：这次调用不再
				// 改变任何状态，给出确定的字面值而不是空串。
				view.State = "confirmed"
			}
			if view.Action == "" {
				view.Action = strings.TrimSpace(req.Action)
			}
			revision := out.Revision
			return result{
				status:   http.StatusAccepted,
				data:     view,
				revision: &revision,
			}, nil
		})
}

// inspectWorktreeBody 是 worktree-inspect 的（可空）请求体：它不接收任何输入。
type inspectWorktreeBody struct{}

// inspectWorktreeRequest 是 worktree-inspect 的请求体字段形状。
type worktreeInspectView struct {
	CanonicalPath string   `json:"canonical_path"`
	Branch        string   `json:"branch,omitempty"`
	HeadOID       string   `json:"head_oid,omitempty"`
	HeadAlgorithm string   `json:"head_algorithm,omitempty"`
	HeadSubject   string   `json:"head_subject,omitempty"`
	Dirty         bool     `json:"dirty"`
	Entries       []string `json:"entries"`
	Checked       bool     `json:"checked"`
	ObservedAt    int64    `json:"observed_at"`
	State         string   `json:"state"`
	CleanedAt     *int64   `json:"cleaned_at,omitempty"`
	Cleaned       bool     `json:"cleaned"`
}

type runWorktreeInspectView struct {
	RunID    string              `json:"run_id"`
	Worktree worktreeInspectView `json:"worktree"`
}

// handleInspectWorktree 读一次执行工作树的现场并把最新事实写回工作树记录。
//
// 它是只读动作（只读观测，不删任何东西），因此恢复只读模式下也允许调用；它
// 没有必填请求体，也不需要幂等键——请求里若带了 Idempotency-Key 会被忽略
// （客户端统一为 POST 带键，这里接受但不使用）。
func (s *Server) handleInspectWorktree(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.guard(w, r)
	if !ok {
		return
	}
	svc, apiErr := s.requireDispatch()
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	var req inspectWorktreeBody
	if apiErr := s.decodeOptionalBody(w, r, &req); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	runID := r.PathValue("id")
	ctx := r.Context()
	if _, err := s.deps.Store.Run(ctx, s.deps.Store.Read(), runID); err != nil {
		writeError(w, r, storeError(err))
		return
	}
	worktree, err := s.deps.Store.WorktreeForRun(ctx, s.deps.Store.Read(), runID)
	if err != nil {
		writeError(w, r, worktreeError(err))
		return
	}
	insp, err := svc.InspectWorktree(ctx, runID)
	if err != nil {
		if worktree.CleanedAt == nil {
			writeError(w, r, worktreeError(err))
			return
		}
		// 这棵树已经被安全清理过：目录按设计不在了，读不出新现场不是节点故障。
		// 如实按记录回报告（checked=false：这次没有观测到现场），不当作干净或脏。
		view := runWorktreeInspectView{
			RunID:    runID,
			Worktree: cleanedWorktreeView(*worktree),
		}
		s.writeResult(w, r, result{status: http.StatusOK, data: view}, false)
		return
	}
	view := runWorktreeInspectView{
		RunID: runID,
		Worktree: worktreeInspectView{
			CanonicalPath: insp.CanonicalPath,
			Branch:        insp.Branch,
			HeadOID:       insp.HeadOID,
			HeadAlgorithm: insp.HeadAlgorithm,
			HeadSubject:   insp.HeadSubject,
			Dirty:         insp.Dirty,
			Entries:       insp.Entries,
			Checked:       insp.Checked,
			ObservedAt:    insp.ObservedAt.UnixMilli(),
			State:         worktree.State,
			CleanedAt:     insp.CleanedAt,
			Cleaned:       insp.CleanedAt != nil,
		},
	}
	if view.Worktree.Entries == nil {
		view.Worktree.Entries = []string{}
	}
	s.writeResult(w, r, result{status: http.StatusOK, data: view}, false)
}

// cleanedWorktreeView renders an already cleaned worktree from its record. It
// reports what the cleanup recorded instead of pretending to have observed a
// directory that no longer exists: checked is false and there are no entries.
func cleanedWorktreeView(w sqlite.Worktree) worktreeInspectView {
	view := worktreeInspectView{
		CanonicalPath: w.CanonicalPath, Branch: w.Branch, Entries: []string{},
		ObservedAt: *w.CleanedAt, State: w.State, CleanedAt: w.CleanedAt, Cleaned: true,
	}
	if w.HeadOID != nil {
		view.HeadOID = *w.HeadOID
	}
	if w.HeadAlgorithm != nil {
		view.HeadAlgorithm = *w.HeadAlgorithm
	}
	// 清理记录里有清理时的 HEAD：比行为空时用它。
	var result struct {
		HeadOID string `json:"head_oid"`
	}
	if w.CleanupResultJSON != "" {
		if json.Unmarshal([]byte(w.CleanupResultJSON), &result) == nil && result.HeadOID != "" {
			view.HeadOID = result.HeadOID
			if alg := oidAlgorithmForView(result.HeadOID); alg != "" {
				view.HeadAlgorithm = alg
			}
		}
	}
	return view
}

// oidAlgorithmForView infers the object format from the length of an OID.
func oidAlgorithmForView(oid string) string {
	switch len(oid) {
	case 40:
		return "sha1"
	case 64:
		return "sha256"
	}
	return ""
}

// worktreeCleanupBody 是 worktree-cleanup 的请求体。
type worktreeCleanupBody struct {
	Reason string `json:"reason"`
}

// worktreeCleanupView 是 POST /runs/{id}/worktree-cleanup 的响应 data（平铺）。
type worktreeCleanupView struct {
	RunID         string `json:"run_id"`
	Cleaned       bool   `json:"cleaned"`
	CanonicalPath string `json:"canonical_path"`
	Branch        string `json:"branch,omitempty"`
	HeadOID       string `json:"head_oid,omitempty"`
	BranchDeleted bool   `json:"branch_deleted,omitempty"`
	Detail        string `json:"detail,omitempty"`
}

// handleCleanupWorktree 安全清理一次已结束执行的工作树。
//
// 只有执行已不再活跃（有可信释放证明）、工作树读得出且干净、归属核对通过时才
// 真的删除；脏工作区、运行仍活跃、归属不符统一 409，error.details 带原因（脏
// 条目在 dirty_entries 里）。恢复只读模式拒绝（403）。
func (s *Server) handleCleanupWorktree(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	svc, apiErr := s.requireDispatch()
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	runID := r.PathValue("id")
	var req worktreeCleanupBody
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	key := strings.TrimSpace(r.Header.Get(IdempotencyHeader))
	if key == "" {
		writeError(w, r, newError(http.StatusBadRequest, CodeIdempotencyKeyRequired,
			"写动作必须带 Idempotency-Key"))
		return
	}
	if len(key) > 200 {
		writeError(w, r, newError(http.StatusBadRequest, CodeInvalidRequest, "Idempotency-Key 过长"))
		return
	}
	ifMatch, apiErr := parseIfMatch(r)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	run, err := s.deps.Store.Run(r.Context(), s.deps.Store.Read(), runID)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	if ifMatch == nil {
		writeError(w, r, newError(http.StatusPreconditionRequired, CodePreconditionRequired,
			"清理工作树必须带 If-Match（执行修订）").with("current_revision", run.Revision))
		return
	}
	if *ifMatch != run.Revision {
		writeError(w, r, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
			"执行修订已变化，请重新读取后确认").
			with("current_revision", run.Revision).with("provided_revision", *ifMatch))
		return
	}
	if apiErr := s.writableNow(r.Context()); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	// 归档任务（或归档父项目下的任务）不再接受写动作（#88/#89）。
	if _, err := s.liveTask(r.Context(), s.deps.Store.Read(), run.TaskID); err != nil {
		writeError(w, r, asAPIError(err))
		return
	}

	// 同一 key 的重放不再碰工作树：结果已经存在，交由 runIdempotent 回放。
	var out dispatch.WorktreeCleanupOut
	if !s.hasStoredResult(r.Context(), sc.actorID, "run.worktree_cleanup", key) {
		res, err := svc.CleanupRunWorktree(r.Context(), dispatch.WorktreeCleanupIn{
			ActorID: sc.actorID, RunID: runID, Reason: req.Reason, RequestID: requestID(r),
		})
		if err != nil {
			writeError(w, r, worktreeError(err))
			return
		}
		out = res
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "run.worktree_cleanup", target: runID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			view := worktreeCleanupView{
				RunID: runID, Cleaned: out.Removed || out.AlreadyAbsent || out.AlreadyCleaned,
				CanonicalPath: out.CanonicalPath, Branch: out.Branch, HeadOID: out.HeadOID,
				BranchDeleted: out.BranchDeleted, Detail: out.Detail,
			}
			current, err := s.deps.Store.Run(ctx, tx, runID)
			if err != nil {
				return result{}, err
			}
			revision := current.Revision
			return result{status: http.StatusOK, data: view, revision: &revision}, nil
		})
}

// stopError 把停止请求的错误映射成 API 响应。非法动作是 422（dispatchError
// 已显式映射），隔离、状态冲突与修订不符沿用它的既有映射（409 / 412）。
func stopError(err error) *apiError { return dispatchError(err) }

// worktreeError 把工作树检查/清理的错误映射成 API 响应：dispatch 的拒绝（脏、
// 活跃、归属、释放证明）走 dispatchError 的 409；找不到执行/工作树 404；节点
// 不可达或没有工作树路由 503；其它节点侧动作失败 502。
func worktreeError(err error) *apiError {
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		return apiErr
	}
	var refusal *dispatch.Error
	if errors.As(err, &refusal) {
		return dispatchError(err)
	}
	switch {
	case errors.Is(err, sqlite.ErrNotFound):
		return newError(http.StatusNotFound, CodeNotFound, "执行或工作树不存在")
	case errors.Is(err, sqlite.ErrStoreBusy), errors.Is(err, sqlite.ErrStorageFault),
		errors.Is(err, sqlite.ErrCommitOutcomeUnknown):
		return storeError(err)
	case runtime.IsKind(err, runtime.ErrUnreachable), errors.Is(err, managedssh.ErrNoWorkspaceRoute):
		return newError(http.StatusServiceUnavailable, CodeCapabilityUnavailable,
			"节点不可达或没有工作树通道，无法完成工作树动作").retryable(true)
	case errors.Is(err, gitops.ErrVerificationFailed), errors.Is(err, gitops.ErrPathRefused):
		return newError(http.StatusBadGateway, CodeWorktreeUnavailable,
			"节点没有通过工作树核验").retryable(false)
	default:
		return newError(http.StatusBadGateway, CodeWorktreeUnavailable,
			"工作树的节点侧动作没有完成").retryable(true)
	}
}
