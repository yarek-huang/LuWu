package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/dispatch"
	"github.com/yarek-huang/LuWu/internal/preflight"
	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// 派发、核对、取消、隔离与名额释放的端点 (§4.2、§5)。
//
// 事务边界是这里的重点：写动作的幂等记录与本地占位/记录在同一个写事务里完成，
// Git 与运行时 IO 一律在事务之外。没有接入节点运行时的构建不会假装能派发。

// dispatchBody 是一次已确认派发的请求体。`confirmed` 必须为真。
type dispatchBody struct {
	PreflightID string   `json:"preflight_id"`
	PlanDigest  string   `json:"plan_digest"`
	Confirmed   bool     `json:"confirmed"`
	Resources   []string `json:"resources"`
}

// retryBody 是一次重试的请求体：除了派发所需的确认之外，还要指明旧执行。
type retryBody struct {
	OldRunID    string   `json:"old_run_id"`
	PreflightID string   `json:"preflight_id"`
	PlanDigest  string   `json:"plan_digest"`
	Confirmed   bool     `json:"confirmed"`
	Resources   []string `json:"resources"`
}

// runView 是一个执行的完整只读视图：固定的输入、控制服务知道的阶段、现场和
// 每一次决定。它把四类事实分开呈现，不把进程退出当作交付结论。
type runView struct {
	RunID        string     `json:"run_id"`
	AssignmentID string     `json:"assignment_id"`
	TaskID       string     `json:"task_id"`
	AttemptNo    int64      `json:"attempt_no"`
	Active       bool       `json:"active"`
	Phase        string     `json:"phase"`
	Isolated     bool       `json:"isolated"`
	Revision     int64      `json:"revision"`
	BotID        string     `json:"bot_id"`
	BotVersionID string     `json:"bot_version_id"`
	BindingID    string     `json:"binding_id,omitempty"`
	NodeID       string     `json:"node_id,omitempty"`
	RepoID       string     `json:"repo_id,omitempty"`
	Baseline     runOIDView `json:"baseline"`
	SnapshotID   string     `json:"snapshot_id"`
	// ReleaseProofID 是释放这次执行所依据的核对记录。空字符串表示“还没有释放证明”：
	// 这个键始终出现，客户端不必把“字段缺失”当成“没有证明”来猜。
	ReleaseProofID string            `json:"release_proof_id"`
	CreatedAt      int64             `json:"created_at"`
	UpdatedAt      int64             `json:"updated_at"`
	Worktree       *runWorktreeView  `json:"worktree,omitempty"`
	Launch         *runLaunchView    `json:"launch,omitempty"`
	Instruction    *runInstruction   `json:"first_instruction,omitempty"`
	Reconciliation *runReconcileView `json:"latest_reconciliation,omitempty"`
	Isolation      *runIsolationView `json:"isolation,omitempty"`
	BotSlotRelease *runSlotView      `json:"bot_slot_release,omitempty"`
	StopIntents    []runStopView     `json:"stop_intents"`
	Resources      []string          `json:"declared_resources"`
}

type runOIDView struct {
	Algorithm string `json:"algorithm"`
	OID       string `json:"oid"`
}

type runWorktreeView struct {
	Branch        string `json:"branch"`
	CanonicalPath string `json:"canonical_path"`
	State         string `json:"state"`
	HeadOID       string `json:"head_oid,omitempty"`
	Detail        string `json:"detail,omitempty"`
	// CleanedAt / Cleaned 说明这棵树已经被安全清理过（#94/#101）：清理完成后
	// 工作树事实不再随目录存在，界面据此收起「清理工作树」入口。
	CleanedAt *int64 `json:"cleaned_at,omitempty"`
	Cleaned   bool   `json:"cleaned,omitempty"`
}

type runLaunchView struct {
	ClaimedAt int64  `json:"claimed_at"`
	SentAt    *int64 `json:"sent_at"`
	Outcome   string `json:"outcome"`
	// Keep 是固定值：首站不依赖自动 resume，不带原程序被新 shell 掩盖。
	Keep       bool   `json:"keep"`
	Address    string `json:"address,omitempty"`
	CreatedMs  *int64 `json:"created_ms,omitempty"`
	Pid        *int64 `json:"pid,omitempty"`
	Detail     string `json:"detail,omitempty"`
	HasRequest bool   `json:"request_recorded"`
}

// runInstruction 是首条任务指令的视图。它与启动分开呈现：进程启动、会话就绪、
// 指令投递、开始工作各自是独立的事实，任何一项都不能单独证明交付已通过。
type runInstruction struct {
	// Claimed 表示这次执行已经写下唯一的投递 claim：从此不会再投递第二次。
	Claimed bool `json:"claimed"`
	// State 是投递记录的状态（claimed / acknowledged / unknown），空表示还没有记录。
	State string `json:"state,omitempty"`
	// Address 是这次投递的目标会话。
	Address string `json:"target_address,omitempty"`
	// ContentDigest 是发出的正文摘要；正文本身不进视图也不进日志。
	ContentDigest string `json:"content_digest,omitempty"`
	ContentBytes  int64  `json:"content_bytes,omitempty"`
	// ReadyEvidence 是判断会话就绪时观测到的依据。
	ReadyEvidence string `json:"ready_evidence,omitempty"`
	ClaimedAt     int64  `json:"claimed_at,omitempty"`
	SentAt        *int64 `json:"sent_at,omitempty"`
	// WorkStarted 是运行时是否上报了“已开始工作”：nil 表示没有上报，
	// 不能读成“没有开始”，也不能据此自动补发。
	WorkStarted *bool  `json:"work_started_reported"`
	Detail      string `json:"detail,omitempty"`
	// LastCheck 是最近一次就绪核对：为什么没有投递。
	LastCheck *runInstructionCheck `json:"last_check,omitempty"`
}

type runInstructionCheck struct {
	Verdict     string   `json:"verdict"`
	Stage       string   `json:"stage"`
	RefusedBy   string   `json:"refused_by,omitempty"`
	Reasons     []string `json:"reasons"`
	ObservedAt  int64    `json:"observed_at"`
	RecordedAt  int64    `json:"recorded_at"`
	Instruction string   `json:"instruction_note,omitempty"`
}

type runReconcileView struct {
	RecordID       string   `json:"record_id"`
	Action         string   `json:"action"`
	Conclusion     string   `json:"conclusion"`
	EvidenceSource string   `json:"evidence_source"`
	Address        string   `json:"terminal_address,omitempty"`
	Incarnation    string   `json:"incarnation,omitempty"`
	Candidates     int64    `json:"candidates"`
	Reasons        []string `json:"reasons"`
	RecordedAt     int64    `json:"recorded_at"`
}

type runIsolationView struct {
	IsolationID       string `json:"isolation_id"`
	Reason            string `json:"reason"`
	RunRevision       int64  `json:"run_revision"`
	RecordedAt        int64  `json:"recorded_at"`
	InputRevoked      bool   `json:"input_revoked"`
	FinalStateUnknown bool   `json:"final_state_unknown"`
}

type runSlotView struct {
	ReleaseID   string `json:"release_id"`
	IsolationID string `json:"isolation_id"`
	Reason      string `json:"reason"`
	ReleasedAt  int64  `json:"released_at"`
}

type runStopView struct {
	StopID      string `json:"stop_id"`
	Action      string `json:"action"`
	State       string `json:"state"`
	Reason      string `json:"reason"`
	RequestedAt int64  `json:"requested_at"`
	Detail      string `json:"detail,omitempty"`
}

// handleDispatch reserves one run for a confirmed dispatch (§5.1 step 2).
//
// It never sends anything inside its transaction: the reservation is committed
// first, and only then does the caller's process drive the node operations. The
// response is 202: the intent is persisted, the remote side is not proven yet.
func (s *Server) handleDispatch(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	svc, apiErr := s.requireDispatch()
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	assignmentID := r.PathValue("id")
	var req dispatchBody
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	key := r.Header.Get(IdempotencyHeader)
	var created string
	s.runIdempotent(w, r, sc, idemRequest{operation: "dispatch.create", target: assignmentID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			assignment, err := s.deps.Store.Assignment(ctx, tx, assignmentID)
			if err != nil {
				return result{}, err
			}
			if in.ifMatch != nil && *in.ifMatch != assignment.Revision {
				return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
					"分工修订已变化，请重新读取后确认").
					with("current_revision", assignment.Revision).
					with("provided_revision", *in.ifMatch)
			}
			// Re-checking the preflight happens here, against current state: a
			// changed node, baseline, tool or context demands a new confirmation.
			if apiErr := s.recheckPreflightPlan(ctx, tx, assignment, req.PreflightID, req.PlanDigest); apiErr != nil {
				return result{}, apiErr
			}
			reserved, err := svc.ReserveIn(ctx, tx, dispatch.DispatchInput{
				ActorID: sc.actorID, AssignmentID: assignment.ID, PreflightID: req.PreflightID,
				PlanDigest: req.PlanDigest, Confirmed: req.Confirmed,
				RequestID: dispatch.DispatchRequestID(sc.actorID, key), Resources: req.Resources,
			})
			if err != nil {
				return result{}, dispatchHTTPError(err)
			}
			created = reserved.RunID
			return result{
				status:   http.StatusAccepted,
				data:     map[string]any{"dispatch": reservationView(reserved)},
				revision: &reserved.AssignmentRevision,
				location: "/api/v1/runs/" + reserved.RunID,
			}, nil
		})

	if created != "" {
		// Outside every transaction: prepare the worktree, claim the send, send
		// at most once. The outcome is visible through GET /runs/{id}.
		if _, err := svc.Drive(r.Context(), created); err != nil {
			s.deps.Logger.Warn("dispatch_drive_incomplete", "run_id", created, "reason", err.Error())
		}
	}
}

// handleRetry starts a new attempt after the previous one was proven over.
func (s *Server) handleRetry(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	svc, apiErr := s.requireDispatch()
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	assignmentID := r.PathValue("id")
	var req retryBody
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	key := r.Header.Get(IdempotencyHeader)
	var created string
	s.runIdempotent(w, r, sc, idemRequest{operation: "dispatch.retry", target: assignmentID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			assignment, err := s.deps.Store.Assignment(ctx, tx, assignmentID)
			if err != nil {
				return result{}, err
			}
			if in.ifMatch != nil && *in.ifMatch != assignment.Revision {
				return result{}, newError(http.StatusPreconditionFailed, CodeRevisionMismatch,
					"分工修订已变化，请重新读取后确认").
					with("current_revision", assignment.Revision).
					with("provided_revision", *in.ifMatch)
			}
			if apiErr := s.recheckPreflightPlan(ctx, tx, assignment, req.PreflightID, req.PlanDigest); apiErr != nil {
				return result{}, apiErr
			}
			reserved, err := svc.RetryIn(ctx, tx, dispatch.RetryInput{
				ActorID: sc.actorID, AssignmentID: assignment.ID, OldRunID: req.OldRunID,
				PreflightID: req.PreflightID, PlanDigest: req.PlanDigest, Confirmed: req.Confirmed,
				RequestID: dispatch.DispatchRequestID(sc.actorID, key), Resources: req.Resources,
			})
			if err != nil {
				return result{}, dispatchHTTPError(err)
			}
			created = reserved.RunID
			return result{
				status:   http.StatusAccepted,
				data:     map[string]any{"dispatch": reservationView(reserved)},
				revision: &reserved.AssignmentRevision,
				location: "/api/v1/runs/" + reserved.RunID,
			}, nil
		})

	if created != "" {
		if _, err := svc.Drive(r.Context(), created); err != nil {
			s.deps.Logger.Warn("retry_drive_incomplete", "run_id", created, "reason", err.Error())
		}
	}
}

// handleGetRun returns one run with its fixed inputs, its scene and every
// recorded decision. Read only: it never mutates anything.
func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	run, err := s.deps.Store.Run(ctx, s.deps.Store.Read(), r.PathValue("id"))
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	view, apiErr := s.runViewOf(ctx, s.deps.Store.Read(), *run)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	revision := run.Revision
	s.writeResult(w, r, result{
		status:   http.StatusOK,
		data:     map[string]any{"run": view},
		revision: &revision,
	}, false)
}

// reconcileBody is a reconciliation request. It carries no "force release"
// option: the only inputs are the observation scope and, when a person checked
// the node by hand, that controlled record.
type reconcileBody struct {
	Attestation *attestationBody `json:"attestation"`
}

type attestationBody struct {
	Kind       string           `json:"kind"`
	NodeID     string           `json:"node_id"`
	RunID      string           `json:"run_id"`
	Identity   nodeIdentityBody `json:"identity"`
	Address    string           `json:"address"`
	CreatedMs  int64            `json:"created_ms"`
	Pid        int              `json:"pid"`
	VerifiedAt int64            `json:"verified_at"`
	VerifiedBy string           `json:"verified_by"`
	Note       string           `json:"note"`
}

type nodeIdentityBody struct {
	CoreID         string `json:"core_id"`
	CorePid        int    `json:"core_pid"`
	CoreUptimeMs   int64  `json:"core_uptime_ms"`
	HolderInstance string `json:"holder_instance"`
	HolderPid      int    `json:"holder_pid"`
}

// handleReconcile observes the node and records the conclusion (§5.2). The
// observation happens outside the write transaction; only the recording and the
// release it justifies run inside it.
func (s *Server) handleReconcile(w http.ResponseWriter, r *http.Request) {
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
	var req reconcileBody
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	key := r.Header.Get(IdempotencyHeader)
	attestation := attestationOf(req.Attestation)

	// A stored result means this is a replay: do not observe the node again.
	var obs runtime.NodeObservation
	haveObs := false
	if !s.hasStoredResult(r.Context(), sc.actorID, "run.reconcile", key) {
		var oerr error
		obs, oerr = svc.Observe(r.Context(), runID, attestation)
		if oerr != nil {
			writeError(w, r, dispatchError(oerr))
			return
		}
		haveObs = true
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "run.reconcile", target: runID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			if !haveObs {
				// The replayable observation was captured before; a first run
				// always has it.
				return result{}, newError(http.StatusInternalServerError, CodeInternal,
					"核对观测缺失")
			}
			res, err := svc.ReconcileIn(ctx, tx, dispatch.ReconcileInput{
				ActorID: sc.actorID, RunID: runID, Attestation: attestation,
			}, obs, newID())
			if err != nil {
				return result{}, dispatchHTTPError(err)
			}
			run, err := s.deps.Store.Run(ctx, tx, runID)
			if err != nil {
				return result{}, err
			}
			revision := run.Revision
			return result{
				status: http.StatusAccepted,
				data: map[string]any{"reconciliation": map[string]any{
					"run_id": res.RunID, "action": res.Action, "conclusion": res.Conclusion,
					"evidence_source": res.EvidenceSource, "terminal_address": res.Address,
					"incarnation": res.Incarnation, "reasons": res.Reasons,
					"candidates": res.Candidates, "active": res.Active, "phase": res.Phase,
					"released": res.Released, "may_resend": false,
				}},
				revision: &revision,
			}, nil
		})
}

// isolationBody is a request to isolate an execution. The risk must be
// acknowledged a second time: the old process may still run and bill.
type isolationBody struct {
	Reason           string `json:"reason"`
	RiskAcknowledged bool   `json:"risk_acknowledged"`
}

// handleIsolate records the isolation of one run (§5.4). It revokes input and
// forbids automatic cleanup, and it keeps the assignment occupied and the bot
// slot held.
func (s *Server) handleIsolate(w http.ResponseWriter, r *http.Request) {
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
	var req isolationBody
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	s.runIdempotent(w, r, sc, idemRequest{operation: "run.isolate", target: runID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			iso, err := svc.IsolateIn(ctx, tx, dispatch.IsolateInput{
				ActorID: sc.actorID, RunID: runID, Reason: req.Reason,
				RiskAcknowledged: req.RiskAcknowledged, ExpectRevision: in.ifMatch,
			})
			if err != nil {
				return result{}, dispatchHTTPError(err)
			}
			run, err := s.deps.Store.Run(ctx, tx, runID)
			if err != nil {
				return result{}, err
			}
			revision := run.Revision
			return result{
				status: http.StatusCreated,
				data: map[string]any{"isolation": map[string]any{
					"isolation_id": iso.ID, "run_id": iso.RunID, "reason": iso.Reason,
					"input_revoked": true, "assignment_still_occupied": true,
					"bot_slot_released": false, "final_state_unknown": true,
					"recorded_at": iso.RecordedAt,
				}},
				revision: &revision,
			}, nil
		})
}

// slotReleaseBody is a request to free one run's bot slot. It carries its own
// confirmation, separate from the isolation's.
type slotReleaseBody struct {
	Reason                  string `json:"reason"`
	BillingRiskAcknowledged bool   `json:"billing_risk_acknowledged"`
}

// handleBotSlotRelease frees the bot local scheduling slot of one isolated run.
// It never releases the run or the assignment.
func (s *Server) handleBotSlotRelease(w http.ResponseWriter, r *http.Request) {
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
	var req slotReleaseBody
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	s.runIdempotent(w, r, sc, idemRequest{operation: "run.bot_slot_release", target: runID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			rel, err := svc.ReleaseBotSlotIn(ctx, tx, dispatch.SlotReleaseInput{
				ActorID: sc.actorID, RunID: runID, Reason: req.Reason,
				BillingRiskAcknowledged: req.BillingRiskAcknowledged,
			})
			if err != nil {
				return result{}, dispatchHTTPError(err)
			}
			run, err := s.deps.Store.Run(ctx, tx, runID)
			if err != nil {
				return result{}, err
			}
			revision := run.Revision
			return result{
				status: http.StatusCreated,
				data: map[string]any{"bot_slot_release": map[string]any{
					"release_id": rel.ID, "run_id": rel.RunID, "isolation_id": rel.IsolationID,
					"reason": rel.Reason, "released_at": rel.ReleasedAt,
					"assignment_still_occupied": true, "old_process_risk": true,
				}},
				revision: &revision,
			}, nil
		})
}

// cancelBody is a request to cancel a task. Cancel ends the intent to keep
// dispatching; it does not stop any remote process by itself.
type cancelBody struct {
	Reason string `json:"reason"`
}

// handleCancelTask persists the cancel decision and the stop intents of every
// active run in one transaction (§5.3). Nothing is released or cleaned up.
func (s *Server) handleCancelTask(w http.ResponseWriter, r *http.Request) {
	r, sc, ok := s.guard(w, r)
	if !ok {
		return
	}
	svc, apiErr := s.requireDispatch()
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	taskID := r.PathValue("id")
	var req cancelBody
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	s.runIdempotent(w, r, sc, idemRequest{operation: "task.cancel", target: taskID}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			if _, err := s.liveTask(ctx, tx, taskID); err != nil {
				return result{}, err
			}
			res, err := svc.CancelTaskIn(ctx, tx, dispatch.CancelInput{
				ActorID: sc.actorID, TaskID: taskID, Reason: req.Reason,
				ExpectRevision: in.ifMatch,
			})
			if err != nil {
				return result{}, dispatchHTTPError(err)
			}
			stops := make([]map[string]any, 0, len(res.StopIntents))
			for _, in := range res.StopIntents {
				stops = append(stops, map[string]any{
					"stop_id": in.ID, "run_id": in.RunID, "action": in.Action,
					"state": in.State, "reason": in.Reason,
				})
			}
			revision := res.RevisionAfter
			return result{
				status: http.StatusAccepted,
				data: map[string]any{"task_cancel": map[string]any{
					"task_id": res.TaskID, "state": "cancelled",
					"revision_before": res.RevisionBefore, "revision_after": res.RevisionAfter,
					"active_run_ids": res.ActiveRunIDs, "stop_intents": stops,
					"runs_released": false, "scene_deleted": false,
				}},
				revision: &revision,
			}, nil
		})
}

// requireDispatch returns the dispatch service of this instance, or the error a
// build without a node runtime must answer with.
func (s *Server) requireDispatch() (*dispatch.Service, *apiError) {
	svc := s.dispatchService()
	if svc == nil {
		return nil, newError(http.StatusServiceUnavailable, CodeCapabilityUnavailable,
			"本构建没有接入节点运行时，无法派发或核对")
	}
	return svc, nil
}

// recheckPreflightPlan re-assembles the plan from current state and compares it
// with the one the user confirmed. Any difference requires a new preflight: the
// service never silently switches the node, the baseline, the tool or the
// context (§4.2, §7.1).
func (s *Server) recheckPreflightPlan(ctx context.Context, q sqlite.Querier,
	assignment *sqlite.Assignment, preflightID, planDigest string) *apiError {
	if preflightID == "" || planDigest == "" {
		return newError(http.StatusUnprocessableEntity, CodeInvalidBody,
			"派发必须带 preflight_id 与 plan_digest")
	}
	record, err := s.deps.Store.Preflight(ctx, q, preflightID)
	if err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			return newError(http.StatusUnprocessableEntity, CodePreflightUnusable,
				"预检凭据不存在").with("preflight_id", preflightID)
		}
		return storeError(err)
	}
	if record.AssignmentID != assignment.ID {
		return newError(http.StatusUnprocessableEntity, CodePreflightUnusable,
			"预检不属于这条分工").with("preflight_id", preflightID)
	}
	if record.PlanDigest != planDigest {
		return newError(http.StatusConflict, CodePlanChanged,
			"提供的 plan_digest 与预检记录不一致，请重新确认计划").
			with("preflight_id", preflightID).
			with("expected_digest", record.PlanDigest).
			with("provided_digest", planDigest)
	}
	if record.Verdict != "ready" {
		return newError(http.StatusUnprocessableEntity, CodePreflightUnusable,
			"预检结论不是 ready，不能派发").with("preflight_id", preflightID)
	}
	var plan preflight.Plan
	if uerr := json.Unmarshal([]byte(record.PlanJSON), &plan); uerr != nil {
		return newError(http.StatusInternalServerError, CodeInternal, "预检记录无法解码")
	}
	current, apiErr := s.assemble(ctx, q, assignment, assembleOptions{
		baseline:     &baselineRequest{Algorithm: record.BaselineAlgorithm, OID: record.BaselineOID},
		botVersionID: record.BotVersionID,
	})
	if apiErr != nil {
		return apiErr
	}
	changes := preflight.Diff(plan.Digested(), current.plan.Digested())
	if len(changes) > 0 {
		return newError(http.StatusConflict, CodePlanChanged,
			"计划在确认之后发生了变化，请重新预检并确认").
			with("preflight_id", preflightID).with("changes", changes)
	}
	return nil
}

// hasStoredResult reports whether a key already has a stored result, so a
// replay does not repeat a node observation.
func (s *Server) hasStoredResult(ctx context.Context, actorID, operation, key string) bool {
	if key == "" {
		return false
	}
	_, err := s.deps.Store.OperationRequest(ctx, s.deps.Store.Read(), actorID, operation, key)
	return err == nil
}

// runViewOf assembles the read view of one run.
func (s *Server) runViewOf(ctx context.Context, q sqlite.Querier, run sqlite.Run) (runView, *apiError) {
	view := runView{
		RunID: run.ID, AssignmentID: run.AssignmentID, TaskID: run.TaskID,
		AttemptNo: run.AttemptNo, Active: run.Active, Phase: run.Phase,
		Isolated: run.Isolated, Revision: run.Revision, BotID: run.BotID,
		BotVersionID: run.BotVersionID, SnapshotID: run.SnapshotID,
		Baseline:  runOIDView{Algorithm: run.BaselineAlgorithm, OID: run.BaselineOID},
		CreatedAt: run.CreatedAt, UpdatedAt: run.UpdatedAt,
		StopIntents: []runStopView{}, Resources: []string{},
	}
	if run.BindingID != nil {
		view.BindingID = *run.BindingID
	}
	if run.NodeID != nil {
		view.NodeID = *run.NodeID
	}
	if run.RepoID != nil {
		view.RepoID = *run.RepoID
	}
	if run.ReleaseProofID != nil {
		view.ReleaseProofID = *run.ReleaseProofID
	}
	if worktree, err := s.deps.Store.WorktreeForRun(ctx, q, run.ID); err == nil {
		w := runWorktreeView{
			Branch: worktree.Branch, CanonicalPath: worktree.CanonicalPath,
			State: worktree.State, Detail: worktree.Detail,
		}
		if worktree.HeadOID != nil {
			w.HeadOID = *worktree.HeadOID
		}
		if worktree.CleanedAt != nil {
			w.CleanedAt = worktree.CleanedAt
			w.Cleaned = true
		}
		view.Worktree = &w
	}
	if intent, err := s.deps.Store.LaunchIntentForRun(ctx, q, run.ID); err == nil {
		view.Launch = &runLaunchView{Keep: intent.Keep}
	}
	if attempt, err := s.deps.Store.LaunchAttemptForRun(ctx, q, run.ID); err == nil {
		if view.Launch == nil {
			view.Launch = &runLaunchView{Keep: false}
		}
		view.Launch.ClaimedAt = attempt.ClaimedAt
		view.Launch.SentAt = attempt.SentAt
		view.Launch.Outcome = attempt.Outcome
		view.Launch.Address = attempt.ReceiptAddress
		view.Launch.CreatedMs = attempt.ReceiptCreated
		view.Launch.Pid = attempt.ReceiptPid
		view.Launch.Detail = attempt.Detail
		view.Launch.HasRequest = attempt.RequestJSON != ""
	}
	if delivery, err := s.deps.Store.InstructionDeliveryForRun(ctx, q, run.ID); err == nil {
		view.Instruction = &runInstruction{
			Claimed: true, State: delivery.State, Address: delivery.TargetAddress,
			ContentDigest: delivery.ContentDigest, ContentBytes: delivery.ContentBytes,
			ReadyEvidence: delivery.ReadyEvidence, ClaimedAt: delivery.ClaimedAt,
			SentAt: delivery.SentAt, Detail: delivery.Detail,
		}
		view.Instruction.WorkStarted = workStartedOf(delivery.ReceiptJSON)
	}
	if check, err := s.deps.Store.LatestInstructionCheck(ctx, q, run.ID); err == nil {
		if view.Instruction == nil {
			view.Instruction = &runInstruction{}
		}
		view.Instruction.LastCheck = &runInstructionCheck{
			Verdict: check.Verdict, Stage: check.Stage, RefusedBy: check.RefusedBy,
			Reasons:    jsonStrings(check.ReasonsJSON),
			ObservedAt: check.ObservedAt, RecordedAt: check.RecordedAt,
		}
	}
	if rec, err := s.deps.Store.LatestReconciliation(ctx, q, run.ID); err == nil {
		view.Reconciliation = &runReconcileView{
			RecordID: rec.ID, Action: rec.Action, EvidenceSource: rec.EvidenceSource,
			Address: rec.TerminalAddress, Incarnation: rec.Incarnation,
			Candidates: rec.Candidates, Reasons: jsonStrings(rec.ReasonsJSON),
			RecordedAt: rec.RecordedAt,
		}
		if rec.Conclusion != nil {
			view.Reconciliation.Conclusion = *rec.Conclusion
		}
	}
	if iso, err := s.deps.Store.IsolationForRun(ctx, q, run.ID); err == nil {
		view.Isolation = &runIsolationView{
			IsolationID: iso.ID, Reason: iso.Reason, RunRevision: iso.RunRevision,
			RecordedAt: iso.RecordedAt, InputRevoked: true, FinalStateUnknown: true,
		}
	}
	if rel, err := s.deps.Store.BotSlotReleaseForRun(ctx, q, run.ID); err == nil {
		view.BotSlotRelease = &runSlotView{
			ReleaseID: rel.ID, IsolationID: rel.IsolationID, Reason: rel.Reason,
			ReleasedAt: rel.ReleasedAt,
		}
	}
	if stops, err := s.deps.Store.ListStopIntentsForRun(ctx, q, run.ID); err == nil {
		for _, in := range stops {
			view.StopIntents = append(view.StopIntents, runStopView{
				StopID: in.ID, Action: in.Action, State: in.State, Reason: in.Reason,
				RequestedAt: in.RequestedAt, Detail: in.Detail,
			})
		}
	}
	if claims, err := s.deps.Store.ResourceClaimsForRun(ctx, q, run.ID); err == nil && len(claims) > 0 {
		view.Resources = claims
	}
	return view, nil
}

// reservationView renders the acceptance of one dispatch.
func reservationView(res dispatch.Reservation) map[string]any {
	return map[string]any{
		"run_id": res.RunID, "request_id": res.RequestID, "assignment_id": res.AssignmentID,
		"attempt_no": res.AttemptNo, "phase": res.Phase, "active": res.Active,
		"bot_id": res.BotID, "node_id": res.NodeID, "repo_id": res.RepoID,
		"branch": res.Branch, "worktree_path": res.WorktreePath,
		"baseline": map[string]any{
			"algorithm": res.BaselineAlgorithm, "oid": res.BaselineOID,
		},
		"snapshot_id": res.SnapshotID, "declared_resources": res.Resources,
		"auto_dispatch": false, "confirmed": true,
	}
}

// dispatchError maps a dispatch refusal onto the API contract. Nothing about
// SQL text or file paths reaches the client.
func dispatchError(err error) *apiError {
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) {
		return storeError(err)
	}
	started := func(status int, code, message string) *apiError {
		apiErr := newError(status, code, message)
		for k, v := range refusal.Details {
			apiErr = apiErr.with(k, v)
		}
		return apiErr
	}
	switch refusal.Refusal {
	case dispatch.RefuseConfirmation:
		return started(http.StatusUnprocessableEntity, CodeConfirmationRequired, refusal.Message)
	case dispatch.RefusePreflightUnusable:
		return started(http.StatusUnprocessableEntity, CodePreflightUnusable, refusal.Message)
	case dispatch.RefusePlanChanged:
		return started(http.StatusConflict, CodePlanChanged, refusal.Message)
	case dispatch.RefuseTaskCancelled, dispatch.RefuseTaskArchived, dispatch.RefuseProjectArchived:
		return started(http.StatusConflict, CodeConflict, refusal.Message)
	case dispatch.RefuseBotDisabled, dispatch.RefuseBotConcurrency:
		return started(http.StatusConflict, CodeConflict, refusal.Message)
	case dispatch.RefuseActiveRun:
		return started(http.StatusConflict, CodeConflict, refusal.Message)
	case dispatch.RefuseResourceConflict:
		return started(http.StatusConflict, CodeConflict, refusal.Message)
	case dispatch.RefuseIsolationRequired:
		return started(http.StatusConflict, CodeConflict, refusal.Message)
	case dispatch.RefuseNotActive, dispatch.RefuseRunIsolated:
		return started(http.StatusConflict, CodeConflict, refusal.Message)
	case dispatch.RefuseRunStillActive, dispatch.RefuseStopPending,
		dispatch.RefuseWorktreeDirty, dispatch.RefuseWorktreeUnverified:
		return started(http.StatusConflict, CodeConflict, refusal.Message)
	case dispatch.RefuseInvalidAction:
		// 停止动作只能是 interrupt 或 terminate：请求本身不合法。
		return started(http.StatusUnprocessableEntity, CodeInvalidAction, refusal.Message)
	case dispatch.RefuseRevisionMismatch:
		return started(http.StatusPreconditionFailed, CodeRevisionMismatch, refusal.Message)
	case dispatch.RefuseReleaseProofNeeded:
		return started(http.StatusConflict, CodeConflict, refusal.Message)
	case dispatch.RefuseNodeUnavailable:
		return started(http.StatusServiceUnavailable, CodeCapabilityUnavailable, refusal.Message).
			retryable(true)
	case dispatch.RefuseAlreadyCancelled:
		return started(http.StatusConflict, CodeConflict, refusal.Message)
	default:
		return started(http.StatusConflict, CodeConflict, refusal.Message)
	}
}

// dispatchHTTPError maps a dispatch error onto an apiError that survives the
// idempotent write path: the write transaction returns it, and runIdempotent
// writes it out through errors.As(*apiError).
func dispatchHTTPError(err error) error {
	if err == nil {
		return nil
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		return apiErr
	}
	return dispatchError(err)
}

// attestationOf converts the API shape into a controlled node check record.
func attestationOf(body *attestationBody) *runtime.Attestation {
	if body == nil {
		return nil
	}
	out := &runtime.Attestation{
		Kind: runtime.AttestationKind(body.Kind), Node: runtime.NodeID(body.NodeID),
		RunID: body.RunID, Address: runtime.TerminalAddress(body.Address),
		CreatedMs: body.CreatedMs, Pid: body.Pid, VerifiedBy: body.VerifiedBy,
		Note: body.Note,
		Identity: runtime.NodeProcessIdentity{
			CoreID: body.Identity.CoreID, CorePid: body.Identity.CorePid,
			CoreUptimeMs:   body.Identity.CoreUptimeMs,
			HolderInstance: body.Identity.HolderInstance, HolderPid: body.Identity.HolderPid,
		},
	}
	if body.VerifiedAt > 0 {
		out.VerifiedAt = timeFromMS(body.VerifiedAt)
	}
	return out
}

// workStartedOf 从投递回执里取出“运行时是否上报已经开始工作”。
// nil 表示没有上报：它不能被读成“没有开始”，也不构成自动补发的理由。
func workStartedOf(receiptJSON string) *bool {
	if receiptJSON == "" {
		return nil
	}
	var receipt struct {
		Started *bool `json:"started"`
	}
	if err := json.Unmarshal([]byte(receiptJSON), &receipt); err != nil {
		return nil
	}
	return receipt.Started
}

// handleDeliverInstruction 尝试投递一次首条任务指令 (§6.1)。
//
// 这是“未就绪时等人工接管、就绪后自动投递一次”的入口，不是重发入口：一次执行
// 已经写下投递 claim 之后，调用它只会读出记录，绝不发送第二次。因此它不需要
// 幂等键：幂等性来自存储里唯一的 claim，而不是来自重放缓存。
func (s *Server) handleDeliverInstruction(w http.ResponseWriter, r *http.Request) {
	r, _, ok := s.guard(w, r)
	if !ok {
		return
	}
	svc, apiErr := s.requireDispatch()
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	// 恢复只读模式不投递：它要写投递 claim，因此属于业务写入。
	inst, ierr := s.deps.Store.Installation(r.Context(), s.deps.Store.Read())
	if ierr != nil {
		writeError(w, r, storeError(ierr))
		return
	}
	if inst.Mode != sqlite.ModeActive {
		writeError(w, r, newError(http.StatusForbidden, CodeRecoveryReadOnly,
			"服务处于恢复只读模式，需由用户确认激活后才能写入").
			with("mode", string(inst.Mode)))
		return
	}
	runID := r.PathValue("id")
	var req struct{}
	if _, apiErr := s.decodeBody(w, r, &req); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	run, err := s.deps.Store.Run(r.Context(), s.deps.Store.Read(), runID)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	// 归档任务（或归档父项目下的任务）不再接受写动作（#88/#89）。
	if _, err := s.liveTask(r.Context(), s.deps.Store.Read(), run.TaskID); err != nil {
		writeError(w, r, asAPIError(err))
		return
	}

	// 观测与投递都在事务之外：DeliverFirstInstruction 自己在写事务里落 claim。
	out, err := svc.DeliverFirstInstruction(r.Context(), runID)
	if err != nil {
		writeError(w, r, dispatchError(err))
		return
	}
	run, err = s.deps.Store.Run(r.Context(), s.deps.Store.Read(), runID)
	if err != nil {
		writeError(w, r, storeError(err))
		return
	}
	view, apiErr := s.runViewOf(r.Context(), s.deps.Store.Read(), *run)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	revision := run.Revision
	// 202：这次调用写下了唯一的投递 claim（已投递或结果不明）。
	// 200：什么也没发，视图里的 first_instruction 说明原因。
	status := http.StatusOK
	if out.Claimed {
		status = http.StatusAccepted
	}
	s.writeResult(w, r, result{
		status: status,
		data: map[string]any{
			"run": view,
			"instruction_delivery": map[string]any{
				"run_id": out.RunID, "claimed": out.Claimed,
				"already_claimed": out.AlreadyClaimed, "state": out.State,
				"verdict": out.Verdict, "reasons": out.Reasons, "refused_by": out.Refused,
				"sent": out.Sent, "work_started_reported": out.Started,
				"target_address": out.Address, "detail": out.Detail,
				"may_redeliver": false,
			},
		},
		revision: &revision,
	}, false)
}

func jsonStrings(raw string) []string {
	var out []string
	if raw == "" {
		return []string{}
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return []string{}
	}
	if out == nil {
		return []string{}
	}
	return out
}

func newID() string { return uuid.NewString() }

// timeFromMS converts a stored UTC millisecond stamp.
func timeFromMS(ms int64) time.Time { return time.UnixMilli(ms).UTC() }
