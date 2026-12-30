// Package dispatch 把持久化的派发意图接到运行时接口上：占位、工作树准备、唯一
// 发送 claim、回执关联、核对、取消、隔离和名额释放。
//
// 它守住 §5 的几条边界：
//   - 一个分工同时只有一个活动执行，未知结果的执行继续占用，不因超时、取消或
//     重试自动释放；
//   - 事务里只做本地校验和更新，Git 和运行时 IO 都在事务之外；
//   - 越过发送 claim 的执行最多发送一次，恢复流程只有查询和核对权限；
//   - 取消先持久化，隔离与释放 Bot 名额各自二次确认，互不代替。
package dispatch

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/blob"
	"github.com/yarek-huang/LuWu/internal/gitops"
	"github.com/yarek-huang/LuWu/internal/preflight"
	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// Refusal 是派发动作被拒绝的原因。它只描述本地拒绝，不代表任何远端事实。
type Refusal string

// 拒绝原因。API 层按它们给出错误码与状态码。
const (
	RefuseConfirmation      Refusal = "CONFIRMATION_REQUIRED"
	RefusePreflightUnusable Refusal = "PREFLIGHT_UNUSABLE"
	RefusePlanChanged       Refusal = "PLAN_CHANGED"
	RefuseTaskCancelled     Refusal = "TASK_CANCELLED"
	RefuseTaskArchived      Refusal = "TASK_ARCHIVED"
	// RefuseProjectArchived 是任务所属项目已归档：归档即逻辑删除，这个项目下的
	// 既有任务即使自己没被归档，也不能再派发新的执行。
	RefuseProjectArchived    Refusal = "PROJECT_ARCHIVED"
	RefuseBotDisabled        Refusal = "BOT_DISABLED"
	RefuseBotConcurrency     Refusal = "BOT_CONCURRENCY_LIMIT"
	RefuseActiveRun          Refusal = "ACTIVE_RUN_UNRESOLVED"
	RefuseResourceConflict   Refusal = "RESOURCE_CONFLICT"
	RefuseIsolationRequired  Refusal = "ISOLATION_REQUIRED"
	RefuseNotActive          Refusal = "RUN_NOT_ACTIVE"
	RefuseRunIsolated        Refusal = "RUN_ISOLATED"
	RefuseRevisionMismatch   Refusal = "REVISION_MISMATCH"
	RefuseReleaseProofNeeded Refusal = "RELEASE_PROOF_REQUIRED"
	RefuseNodeUnavailable    Refusal = "NODE_UNAVAILABLE"
	RefuseAlreadyCancelled   Refusal = "TASK_ALREADY_CANCELLED"

	// #94：停止执行、工作树检查与安全清理的本地拒绝原因。
	// RefuseInvalidAction 是停止动作不是 interrupt / terminate：不猜，直接拒绝。
	RefuseInvalidAction Refusal = "INVALID_ACTION"
	// RefuseStopPending 是这次执行已有停止意图：排队中的首条指令被撤销，也不再发送。
	RefuseStopPending Refusal = "STOP_INTENT_PENDING"
	// RefuseRunStillActive 是执行还没有可信的结束/未启动证明：工作树是现场，不清。
	RefuseRunStillActive Refusal = "RUN_STILL_ACTIVE"
	// RefuseWorktreeDirty 是工作树里还有未提交或未跟踪的改动：现场保留，不清。
	RefuseWorktreeDirty Refusal = "WORKTREE_DIRTY"
	// RefuseWorktreeUnverified 是工作树没有通过归属核对或读不出状态：不清。
	RefuseWorktreeUnverified Refusal = "WORKTREE_UNVERIFIED"
)

// Error 是一次本地拒绝，带具体对象 id，便于用户处理。
type Error struct {
	Refusal Refusal
	Message string
	Details map[string]any
}

// Error 实现 error。
func (e *Error) Error() string { return string(e.Refusal) + ": " + e.Message }

// With 追加一条细节。
func (e *Error) With(key string, value any) *Error {
	if e.Details == nil {
		e.Details = map[string]any{}
	}
	e.Details[key] = value
	return e
}

func refuse(kind Refusal, message string) *Error {
	return &Error{Refusal: kind, Message: message}
}

// IsRefusal 报告错误是否为某个拒绝原因。
func IsRefusal(err error, kind Refusal) bool {
	var e *Error
	return errors.As(err, &e) && e.Refusal == kind
}

// Options 是派发服务的协作者。
type Options struct {
	// Store 是唯一的持久存储。
	Store *sqlite.Store
	// Now 是时钟；为空时用 time.Now。
	Now func() time.Time
	// Git 是固定 argv 的 Git 执行器；为空时用 gitops.Executor。
	Git gitops.Runner
	// Ports 按节点给出运行时接口；未注册的节点按不可达处理。
	Ports runtime.DispatchPorts
	// Blobs 是内容寻址存储：首条任务指令的正文按预检冻结的摘要从这里取出，
	// 取到的字节必须与摘要一致。为空时不会投递任何指令。
	Blobs *blob.Store
	// Logger 记录脱敏的操作行；为空时丢弃。
	Logger *slog.Logger
	// SendTimeout 是一次节点调用的时限；为零时用 DefaultSendTimeout。
	//
	// 它必须存在：回执丢失时对端的响应永远不来，没有时限的调用会把整个派发
	// 卡在“已经发出、结果不明”这一格上，既拿不到 unknown，也无法核对。
	SendTimeout time.Duration
	// Workspaces 是节点侧工作树动作的入口。非空时，建立工作树与读残留改动都
	// 由节点去做，控制服务这一侧不碰那台机器的文件系统；为空时沿用本地 gitops，
	// 那是单机部署（控制服务与节点是同一台机器）的情形。
	//
	// 这两件事原本由 s.deps.Git 在本地做。一个由远程节点拥有的路径交给本地 git，
	// 就等于让一次远程操作写到了控制服务这台机器上的同名路径上——所以只要节点
	// 不是本机，就必须接上这个接口。
	Workspaces Workspaces
	// Stop 是 StopRun 终止远端进程用的节点运行时端口。为空时依次尝试由
	// Ports 给出的节点运行时（若它同时实现了 StopAndInspect 与 Interrupt）；
	// 都没有时 StopRun 只持久化停止意图并如实返回 node runtime unavailable，
	// 绝不把“请求已记录”当停止事实。
	Stop StopPort
	// InstructionRetry 是首条任务指令后台就绪重试的退避节奏；零值用
	// DefaultInstructionRetry。
	InstructionRetry InstructionRetryPolicy
}

// DefaultSendTimeout 是一次节点调用的默认时限。取值偏长：超时只会得到 unknown，
// 提前放弃不会让远端更安全，只会让用户更早需要人工核对。
const DefaultSendTimeout = 30 * time.Second

// Service 是派发用例的入口。
type Service struct {
	deps Options
	// gate 是唯一的启动发送入口。它只存在于进程内，重启后从持久记录恢复。
	gate *runtime.LaunchGate
	// instructionGate 是唯一的首条指令投递入口。它与 gate 分开：启动一次不等于
	// 首条输入发过一次，两者各有各的持久 claim。
	instructionGate *runtime.InstructionGate

	nodeMu    sync.Mutex
	nodeLocks map[runtime.NodeID]*sync.Mutex

	restoredMu sync.Mutex
	restored   map[string]bool

	// stopMu guards the stop port: it is wired once by the assembler after New
	// (control.Open) and read by every StopRun.
	stopMu sync.RWMutex
	stop   StopPort

	// 首条指令的后台就绪重试：每个等待中的 Run 一个 goroutine，加入时登记，
	// 退出时注销。retryCtx 由 Close 取消，retryWG 让 Close 等到全部退出。
	retryMu     sync.Mutex
	retryCtx    context.Context
	retryCancel context.CancelFunc
	retryWG     sync.WaitGroup
	retries     map[string]struct{}
	closing     bool
}

// New 创建派发服务。
func New(deps Options) *Service {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Git == nil {
		deps.Git = gitops.Executor{}
	}
	if deps.Logger == nil {
		deps.Logger = slog.New(slog.DiscardHandler)
	}
	if deps.SendTimeout <= 0 {
		deps.SendTimeout = DefaultSendTimeout
	}
	deps.InstructionRetry = deps.InstructionRetry.withDefaults()
	retryCtx, retryCancel := context.WithCancel(context.Background())
	return &Service{
		deps:            deps,
		gate:            runtime.NewLaunchGate(),
		instructionGate: runtime.NewInstructionGate(),
		nodeLocks:       map[runtime.NodeID]*sync.Mutex{},
		restored:        map[string]bool{},
		stop:            deps.Stop,
		retryCtx:        retryCtx,
		retryCancel:     retryCancel,
		retries:         map[string]struct{}{},
	}
}

// SetStopPort wires the stop port after construction. The assembler calls it
// before the service serves a request; a nil port leaves the service as it was.
func (s *Service) SetStopPort(port StopPort) {
	s.stopMu.Lock()
	defer s.stopMu.Unlock()
	if port != nil {
		s.stop = port
	}
}

func (s *Service) stopPort() StopPort {
	s.stopMu.RLock()
	defer s.stopMu.RUnlock()
	return s.stop
}

func (s *Service) nowMS() int64 { return s.deps.Now().UTC().UnixMilli() }

// nodeLock returns the per node mutex: sensitive writes of one node are
// serialized, while runs on other nodes stay parallel (§2.1).
func (s *Service) nodeLock(node string) *sync.Mutex {
	s.nodeMu.Lock()
	defer s.nodeMu.Unlock()
	key := runtime.NodeID(node)
	mu, ok := s.nodeLocks[key]
	if !ok {
		mu = &sync.Mutex{}
		s.nodeLocks[key] = mu
	}
	return mu
}

// DispatchInput 是一次用户确认过的派发请求。
type DispatchInput struct {
	// ActorID 是确认并派发的人。
	ActorID string
	// AssignmentID 是被派发的分工。
	AssignmentID string
	// PreflightID 与 PlanDigest 是用户确认的那一份预检，二者都要对上。
	PreflightID string
	PlanDigest  string
	// Confirmed 必须为真：没有确认就没有派发。
	Confirmed bool
	// RequestID 是这次派发请求的稳定身份。同一请求不会创建第二个 Run。
	RequestID string
	// Resources 是声明的共享资源键（端口、数据库、设备锁）。
	Resources []string
}

// Reservation 是占位事务提交后的 Run。它还没准备任何工作树，也还没发送。
type Reservation struct {
	RunID              string
	RequestID          string
	AssignmentID       string
	TaskID             string
	AttemptNo          int64
	Active             bool
	Phase              string
	BotID              string
	NodeID             string
	RepoID             string
	BindingID          string
	Branch             string
	WorktreePath       string
	BaselineAlgorithm  string
	BaselineOID        string
	SnapshotID         string
	Resources          []string
	TaskRevision       int64
	AssignmentRevision int64
}

// Reserve 在一个写事务里创建 Run、不可变快照、启动意图和工作树占位，抢占分工
// 执行资格与 Bot 本地调度名额，并消费预检 (§5.1 步骤 2)。
//
// 事务只做本地校验与更新：Git 和运行时 IO 都在事务之外由 Drive 完成。
func (s *Service) Reserve(ctx context.Context, in DispatchInput) (Reservation, error) {
	var out Reservation
	err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var rerr error
		out, rerr = s.ReserveIn(ctx, tx, in)
		return rerr
	})
	if err != nil {
		return Reservation{}, err
	}
	return out, nil
}

// ReserveIn 与 Reserve 相同，但在调用方已经打开的写事务里执行。它只做本地校验与更新：
// Git 与运行时 IO 由调用方在事务之外完成，绝不会出现在事务里。
func (s *Service) ReserveIn(ctx context.Context, tx *sql.Tx, in DispatchInput) (Reservation, error) {
	var out Reservation
	if !in.Confirmed {
		return out, refuse(RefuseConfirmation, "派发必须由用户确认")
	}
	if strings.TrimSpace(in.AssignmentID) == "" || strings.TrimSpace(in.PreflightID) == "" {
		return out, refuse(RefusePreflightUnusable, "派发需要具体分工和预检凭据")
	}
	if strings.TrimSpace(in.PlanDigest) == "" {
		return out, refuse(RefusePlanChanged, "派发必须带确认过的 plan_digest")
	}
	now := s.nowMS()

	assignment, err := s.deps.Store.Assignment(ctx, tx, in.AssignmentID)
	if err != nil {
		return out, err
	}
	if assignment.RetiredAt != nil {
		return out, refuse(RefuseActiveRun, "这条分工已经停用，不能派发").With("assignment_id", assignment.ID)
	}
	task, err := s.deps.Store.Task(ctx, tx, assignment.TaskID)
	if err != nil {
		return out, err
	}
	if refusal := taskStartable(task); refusal != nil {
		return out, refusal
	}
	if refusal, rerr := s.projectArchived(ctx, tx, task.ProjectID); rerr != nil || refusal != nil {
		return out, firstErr(rerr, refusal)
	}
	bot, err := s.deps.Store.Bot(ctx, tx, assignment.BotID)
	if err != nil {
		return out, err
	}
	if !bot.Enabled {
		return out, refuse(RefuseBotDisabled, "Bot 已停用，不能派发新执行").With("bot_id", bot.ID)
	}

	// Occupancy comes before the credential: a run of this assignment may still
	// be active, and the qualification stays occupied until a release proof
	// exists. Reading the scene first says what actually blocks the click; a
	// second click would otherwise be told its preflight credential is used up,
	// which hides the real answer and invites a new preflight that is refused
	// for the same reason.
	if active, err := s.deps.Store.ActiveRunForAssignment(ctx, tx, assignment.ID); err == nil {
		return out, refuse(RefuseActiveRun, "这条分工还有未核清的执行，不能派发新执行").
			With("assignment_id", assignment.ID).
			With("active_run_id", active.ID).
			With("phase", active.Phase).
			With("isolated", active.Isolated)
	} else if !errors.Is(err, sqlite.ErrNotFound) {
		return out, err
	}

	pre, err := s.deps.Store.Preflight(ctx, tx, in.PreflightID)
	if err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			return out, refuse(RefusePreflightUnusable, "预检凭据不存在").With("preflight_id", in.PreflightID)
		}
		return out, err
	}
	if refusal := s.recheckPreflight(ctx, tx, pre, assignment, task, bot, in, now); refusal != nil {
		return out, refusal
	}

	// Bot local scheduling slots: unknown, isolated and unconfirmed stops all
	// still count (§3.4).
	slots, err := s.deps.Store.CountBotSlots(ctx, tx, bot.ID)
	if err != nil {
		return out, err
	}
	if slots >= bot.MaxConcurrency {
		holders, herr := s.deps.Store.ListRunsHoldingBotSlot(ctx, tx, bot.ID)
		if herr != nil {
			return out, herr
		}
		ids := make([]string, 0, len(holders))
		for _, h := range holders {
			ids = append(ids, h.ID)
		}
		return out, refuse(RefuseBotConcurrency, "Bot 的本地调度名额已占满").
			With("bot_id", bot.ID).
			With("max_concurrency", bot.MaxConcurrency).
			With("active_slots", slots).
			With("occupying_run_ids", ids)
	}

	binding, refusal, err := s.bindingOf(ctx, tx, pre)
	if err != nil || refusal != nil {
		return out, firstErr(err, refusal)
	}
	node, err := s.deps.Store.Node(ctx, tx, binding.NodeID)
	if err != nil {
		return out, err
	}
	plan, err := decodePlan(pre.PlanJSON)
	if err != nil {
		return out, refuse(RefusePreflightUnusable, "预检记录无法解码").With("preflight_id", pre.ID)
	}
	if plan.Worktree == nil {
		return out, refuse(RefusePreflightUnusable, "预检没有给出工作树模板，不能派发").
			With("preflight_id", pre.ID)
	}

	runID := uuid.NewString()
	attemptNo, err := s.nextAttemptNo(ctx, tx, assignment.ID)
	if err != nil {
		return out, err
	}
	resources := normalizeResources(in.Resources)
	if refusal, err := s.checkResources(ctx, tx, binding.NodeID, resources); err != nil || refusal != nil {
		return out, firstErr(err, refusal)
	}

	branch := resolveTemplate(plan.Worktree.BranchTemplate, runID)
	worktreePath := resolveTemplate(plan.Worktree.PathTemplate, runID)
	argv := launchArgv(plan)

	run := sqlite.Run{
		ID: runID, ProjectID: assignment.ProjectID, TaskID: assignment.TaskID,
		AssignmentID: assignment.ID, AttemptNo: attemptNo,
		DispatchRequestID: in.RequestID, InitiatorActorID: in.ActorID,
		BotID: bot.ID, BotVersionID: pre.BotVersionID, BindingID: &binding.ID,
		NodeID: &node.ID, RepoID: &binding.RepoID,
		BaselineAlgorithm: pre.BaselineAlgorithm, BaselineOID: pre.BaselineOID,
		SnapshotID: pre.SnapshotID, Active: true, Phase: sqlite.RunPhaseReserved,
		Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.deps.Store.InsertRun(ctx, tx, run); err != nil {
		if errors.Is(err, sqlite.ErrConflict) {
			// The one_active_run index refused: another run got there first.
			return out, refuse(RefuseActiveRun, "这条分工已有活动执行，不能重复派发").
				With("assignment_id", assignment.ID)
		}
		return out, err
	}

	snap, err := s.deps.Store.InputSnapshot(ctx, tx, pre.SnapshotID)
	if err != nil {
		return out, err
	}
	if err := s.deps.Store.InsertRunSnapshot(ctx, tx, sqlite.RunSnapshot{
		ID: uuid.NewString(), RunID: runID, SnapshotID: pre.SnapshotID,
		ConfigJSON: snap.ConfigJSON, ManifestJSON: snap.ManifestJSON,
		RenderedDigest: snap.RenderedDigest, BudgetJSON: snap.BudgetJSON,
		OmissionsJSON: snap.OmissionsJSON, CreatedAt: now,
	}); err != nil {
		return out, err
	}

	argvJSON, _ := json.Marshal(argv)
	labelsJSON, _ := json.Marshal(map[string]string{correlationLabel: runID})
	if err := s.deps.Store.InsertLaunchIntent(ctx, tx, sqlite.LaunchIntent{
		ID: uuid.NewString(), RunID: runID, NodeID: node.ID, ArgvJSON: string(argvJSON),
		Cwd: worktreePath, LabelsJSON: string(labelsJSON), Keep: false, CreatedAt: now,
	}); err != nil {
		return out, err
	}

	pathKey := preflight.Key(worktreePath, node.OS)
	if err := s.deps.Store.InsertWorktree(ctx, tx, sqlite.Worktree{
		ID: uuid.NewString(), RunID: runID, NodeID: node.ID, ProjectID: assignment.ProjectID,
		RepoID: binding.RepoID, Branch: branch, CanonicalPath: worktreePath, PathKey: pathKey,
		BaselineAlgorithm: pre.BaselineAlgorithm, BaselineOID: pre.BaselineOID,
		State: sqlite.WorktreePreparing, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		if errors.Is(err, sqlite.ErrConflict) {
			return out, refuse(RefuseResourceConflict, "目标工作树目录已被另一个执行占用").
				With("canonical_path", worktreePath)
		}
		return out, err
	}

	for _, key := range resources {
		if err := s.deps.Store.InsertResourceClaim(ctx, tx, runID, node.ID, key, now); err != nil {
			return out, err
		}
	}

	// Consuming the preflight is the conditional update that makes a second
	// start with the same credential impossible.
	if err := s.deps.Store.ConsumePreflight(ctx, tx, pre.ID, in.RequestID, now); err != nil {
		if errors.Is(err, sqlite.ErrConflict) {
			return out, refuse(RefusePreflightUnusable, "预检凭据已被使用、已过期或不适用于派发").
				With("preflight_id", pre.ID)
		}
		return out, err
	}

	if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
		RequestID: in.RequestID, ActorID: in.ActorID, ObjectID: runID,
		Action: audit.ActionDispatchReserve, Result: audit.ResultOK,
		Summary: "派发占位 attempt " + strconv.FormatInt(attemptNo, 10) + " for 分工 " + assignment.ID,
	}, now); err != nil {
		return out, err
	}
	if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "run.reserved", runID, map[string]any{
		"run_id": runID, "assignment_id": assignment.ID, "attempt_no": attemptNo,
		"phase": sqlite.RunPhaseReserved, "active": true, "bot_id": bot.ID,
	}, now); err != nil {
		return out, err
	}

	out = Reservation{
		RunID: runID, RequestID: in.RequestID, AssignmentID: assignment.ID,
		TaskID: assignment.TaskID, AttemptNo: attemptNo, Active: true,
		Phase: sqlite.RunPhaseReserved, BotID: bot.ID, NodeID: node.ID,
		RepoID: binding.RepoID, BindingID: binding.ID, Branch: branch,
		WorktreePath: worktreePath, BaselineAlgorithm: pre.BaselineAlgorithm,
		BaselineOID: pre.BaselineOID, SnapshotID: pre.SnapshotID, Resources: resources,
		TaskRevision: task.Revision, AssignmentRevision: assignment.Revision,
	}
	return out, nil
}

// recheckPreflight 在占位事务内重新核对预检引用的每一个前提 (§5.1 步骤 4、§4.2)。
// 节点、基线、工具或上下文在确认之后有任何变化，都要求重新预检，绝不静默沿用。
func (s *Service) recheckPreflight(ctx context.Context, q sqlite.Querier, pre *sqlite.Preflight,
	assignment *sqlite.Assignment, task *sqlite.Task, bot *sqlite.Bot, in DispatchInput, now int64) *Error {
	if pre.AssignmentID != assignment.ID {
		return refuse(RefusePreflightUnusable, "预检不属于这条分工").
			With("preflight_id", pre.ID).With("assignment_id", assignment.ID)
	}
	if pre.PlanDigest != in.PlanDigest {
		return refuse(RefusePlanChanged, "提供 plan_digest 与预检不一致，请重新确认计划").
			With("preflight_id", pre.ID).With("expected_digest", pre.PlanDigest).
			With("provided_digest", in.PlanDigest)
	}
	if pre.Verdict != "ready" {
		return refuse(RefusePreflightUnusable, "预检结论不是 ready，不能派发").
			With("preflight_id", pre.ID).With("verdict", pre.Verdict)
	}
	if pre.ExpiresAt <= now {
		return refuse(RefusePreflightUnusable, "预检凭据已过期，请重新预检").
			With("preflight_id", pre.ID).With("expires_at", pre.ExpiresAt)
	}
	if pre.ConsumedByRequest != nil && *pre.ConsumedByRequest != in.RequestID {
		return refuse(RefusePreflightUnusable, "预检凭据已被另一个派发请求使用").
			With("preflight_id", pre.ID).With("consumed_by_request", *pre.ConsumedByRequest)
	}
	if task.Revision != pre.TaskRevision {
		return refuse(RefusePlanChanged, "任务修订已变化，请重新预检").
			With("task_revision", task.Revision).With("preflight_task_revision", pre.TaskRevision)
	}
	if assignment.Revision != pre.AssignmentRevision {
		return refuse(RefusePlanChanged, "分工修订已变化，请重新预检").
			With("assignment_revision", assignment.Revision).
			With("preflight_assignment_revision", pre.AssignmentRevision)
	}
	if bot.CurrentVersionID == nil || *bot.CurrentVersionID != pre.BotVersionID {
		return refuse(RefusePlanChanged, "Bot 当前版本与预检记录不同，请重新预检").
			With("bot_version_id", pre.BotVersionID)
	}
	// The node's capability snapshot is what the preflight trusted. A newer
	// observation means the node may no longer be the one that was confirmed.
	if pre.NodeID == nil {
		return refuse(RefusePreflightUnusable, "预检没有指定节点，不能派发").With("preflight_id", pre.ID)
	}
	node, err := s.deps.Store.Node(ctx, q, *pre.NodeID)
	if err != nil {
		return refuse(RefusePreflightUnusable, "预检指定的节点不可用").
			With("node_id", *pre.NodeID)
	}
	if node.ArchivedAt != nil {
		return refuse(RefusePreflightUnusable, "节点已归档，不能派发").With("node_id", node.ID)
	}
	if pre.CapabilitySnapshotID != nil && (node.CapabilitySnapshotID == nil ||
		*node.CapabilitySnapshotID != *pre.CapabilitySnapshotID) {
		return refuse(RefusePlanChanged, "节点的能力快照已变化，请重新预检").
			With("node_id", node.ID).With("capability_snapshot_id", *pre.CapabilitySnapshotID)
	}
	if pre.BindingID != nil && pre.BindingRevision != nil {
		binding, berr := s.deps.Store.Binding(ctx, q, *pre.BindingID)
		if berr != nil {
			return refuse(RefusePreflightUnusable, "预检指定的绑定不可用").
				With("binding_id", *pre.BindingID)
		}
		if binding.Revision != *pre.BindingRevision {
			return refuse(RefusePlanChanged, "绑定修订已变化，请重新预检").
				With("binding_id", binding.ID).With("binding_revision", binding.Revision).
				With("preflight_binding_revision", *pre.BindingRevision)
		}
	}
	return nil
}

// bindingOf 要求这次派发有绑定：代码执行必须有明确的仓库和节点 (§7.3)。
func (s *Service) bindingOf(ctx context.Context, q sqlite.Querier, pre *sqlite.Preflight) (*sqlite.Binding, *Error, error) {
	if pre.BindingID == nil {
		return nil, refuse(RefusePreflightUnusable, "预检没有绑定仓库与节点，不能派发"), nil
	}
	binding, err := s.deps.Store.Binding(ctx, q, *pre.BindingID)
	if err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			return nil, refuse(RefusePreflightUnusable, "预检指定的绑定不存在").
				With("binding_id", *pre.BindingID), nil
		}
		return nil, nil, err
	}
	if binding.ArchivedAt != nil {
		return nil, refuse(RefusePreflightUnusable, "绑定已归档，不能派发").
			With("binding_id", binding.ID), nil
	}
	return binding, nil, nil
}

// checkResources 拒绝与活动执行争用同一个声明共享资源的派发。
func (s *Service) checkResources(ctx context.Context, q sqlite.Querier, nodeID string, keys []string) (*Error, error) {
	for _, key := range keys {
		holders, err := s.deps.Store.ResourceClaimHolders(ctx, q, nodeID, key)
		if err != nil {
			return nil, err
		}
		if len(holders) == 0 {
			continue
		}
		ids := make([]string, 0, len(holders))
		for _, h := range holders {
			ids = append(ids, h.ID)
		}
		return refuse(RefuseResourceConflict, "声明的共享资源已被活动执行占用").
			With("resource_key", key).With("node_id", nodeID).With("occupying_run_ids", ids), nil
	}
	return nil, nil
}

func (s *Service) nextAttemptNo(ctx context.Context, q sqlite.Querier, assignmentID string) (int64, error) {
	runs, err := s.deps.Store.ListRunsByAssignment(ctx, q, assignmentID)
	if err != nil {
		return 0, err
	}
	var max int64
	for _, r := range runs {
		if r.AttemptNo > max {
			max = r.AttemptNo
		}
	}
	return max + 1, nil
}

func taskStartable(task *sqlite.Task) *Error {
	switch task.State {
	case "cancelled":
		return refuse(RefuseTaskCancelled, "任务已取消，禁止后续派发").
			With("task_id", task.ID).With("state", task.State)
	case "archived":
		return refuse(RefuseTaskArchived, "任务已归档，不能派发").
			With("task_id", task.ID).With("state", task.State)
	}
	if task.ArchivedAt != nil {
		return refuse(RefuseTaskArchived, "任务已归档，不能派发").
			With("task_id", task.ID).With("archived_at", *task.ArchivedAt)
	}
	return nil
}

// projectArchived 报告任务所属的项目是否已归档，归档时给出拒绝。
//
// 归档即逻辑删除（#88）：项目归档后，它下面的既有任务、分工、绑定都还在表里，
// 但它们属于一个已删除的父级，不能再派发新的执行。这道检查放在 ReserveIn 里，
// RetryIn 复用同一条路径，所以重试也一并被拦住。
func (s *Service) projectArchived(ctx context.Context, q sqlite.Querier, projectID string) (*Error, error) {
	project, err := s.deps.Store.Project(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	if project.ArchivedAt != nil {
		return refuse(RefuseProjectArchived, "项目已归档，不能派发").
			With("project_id", project.ID).With("archived_at", *project.ArchivedAt), nil
	}
	return nil, nil
}

// Outcome 是 Drive 一次的结果：控制服务知道的进度，以及回执给出的事实。
type Outcome struct {
	RunID   string
	Phase   string
	Active  bool
	Address string
	Sent    bool
	Detail  string
}

// Drive 完成一次占位之后的全部步骤：准备工作树、重核前提、取得唯一发送 claim、
// 最多发送一次并记录回执；启动拿到回执之后，再按就绪观测投递一次首条任务指令。
//
// 它可以在任何阶段被中断：每一步都先把自己的进度写进事务，恢复时只看持久记录。
// 已经越过发送 claim 的执行不会再发送，无论上一次的结果是错误、超时还是不明。
//
// 启动与首条指令是两件事：启动成功不等于会话已就绪，也不等于指令已经送达。
// 因此投递只在这里按观测结果做一次，未就绪就只留下一条核对记录。
func (s *Service) Drive(ctx context.Context, runID string) (Outcome, error) {
	out := Outcome{RunID: runID}
	run, err := s.deps.Store.Run(ctx, s.deps.Store.Read(), runID)
	if err != nil {
		return out, err
	}
	out.Phase, out.Active = run.Phase, run.Active

	if err := s.restoreGate(ctx, *run); err != nil {
		return out, err
	}
	if err := s.restoreInstructionGate(ctx, *run); err != nil {
		return out, err
	}

	switch run.Phase {
	case sqlite.RunPhaseReserved, sqlite.RunPhasePreparing:
		if err := s.prepare(ctx, run); err != nil {
			out.Phase, out.Active, out.Detail = s.phaseOf(ctx, runID), true, err.Error()
			return out, err
		}
		run, err = s.deps.Store.Run(ctx, s.deps.Store.Read(), runID)
		if err != nil {
			return out, err
		}
		out.Phase = run.Phase
	}

	if run.Phase != sqlite.RunPhasePrepared {
		out.Detail = "phase " + run.Phase + " is not prepared"
		return out, nil
	}
	sent, phase, address, detail := s.claimAndSend(ctx, run)
	out.Sent, out.Phase, out.Address, out.Detail = sent, phase, address, detail
	out.Active = true

	if phase != sqlite.RunPhaseAcknowledged {
		// 连启动都没有确定回执：没有可核实的会话，谈不上投递首条指令。
		return out, nil
	}
	outcome, err := s.DeliverFirstInstruction(ctx, runID)
	if err != nil {
		// 投递步骤自己的失败不改变已经记录的事实：它不会退回去再发一次启动，
		// 也不会因为这一步出错就把执行释放掉。就绪状态随时会变，后台按退避继续
		// 观测，直到写下唯一 claim、执行结束或超时。
		s.deps.Logger.Log(ctx, slog.LevelWarn, "first_instruction_step_failed", "run_id", runID,
			"reason", err.Error())
		s.scheduleFirstInstructionRetry(runID)
		return out, nil
	}
	if outcome.NeedsRetry() {
		// 真实 CLI 刚拉起时通常还没报出 idle：这一次只有观测，没有投递。
		// 后台就绪重试会反复用同一个入口再试，claim 一旦写下就立刻停止。
		s.scheduleFirstInstructionRetry(runID)
	}
	return out, nil
}

func (s *Service) phaseOf(ctx context.Context, runID string) string {
	run, err := s.deps.Store.Run(ctx, s.deps.Store.Read(), runID)
	if err != nil {
		return ""
	}
	return run.Phase
}

// prepare 创建这一次尝试自己的工作树。节点侧写操作按节点串行化，Git 在事务之外
// 运行；失败时保留现场并把它标为 preparation_blocked，不删除、不覆盖 (§5.1)。
func (s *Service) prepare(ctx context.Context, run *sqlite.Run) error {
	now := s.nowMS()
	worktree, err := s.deps.Store.WorktreeForRun(ctx, s.deps.Store.Read(), run.ID)
	if err != nil {
		return err
	}
	binding, err := s.deps.Store.Binding(ctx, s.deps.Store.Read(), deref(run.BindingID))
	if err != nil {
		return err
	}
	node, err := s.deps.Store.Node(ctx, s.deps.Store.Read(), deref(run.NodeID))
	if err != nil {
		return err
	}

	if run.Phase == sqlite.RunPhaseReserved {
		if err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			_, err := s.deps.Store.SetRunPhase(ctx, tx, run.ID,
				sqlite.RunPhaseReserved, sqlite.RunPhasePreparing, now)
			return err
		}); err != nil {
			return err
		}
	}

	// One node's sensitive writes are serialized: two attempts cannot race on
	// the same Git metadata or the same directory.
	mu := s.nodeLock(node.ID)
	mu.Lock()
	defer mu.Unlock()

	req := gitops.PrepareRequest{
		NodeOS: node.OS, AllowedRoot: node.AllowedRoot, MainPath: binding.CanonicalPath,
		WorktreePath: worktree.CanonicalPath, Branch: worktree.Branch,
		BaselineOID: worktree.BaselineOID, BaselineAlgorithm: worktree.BaselineAlgorithm,
	}
	// 工作树落在节点上，不在控制服务这台机器上。接了 Workspaces 就由节点侧去做：
	// 请求里的路径是一个节点路径，交给本机 git 就可能写到本机的同名目录里。
	// 没有接口时仍是本机 gitops——单机部署里控制服务与节点是同一台机器。
	prepared, evidence, perr := s.prepareWorktree(ctx, node.ID, req)
	note := strings.Join(evidence, "; ")

	if perr != nil {
		if err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			if werr := s.deps.Store.SetWorktreeState(ctx, tx, worktree.ID,
				sqlite.WorktreePreparationBlocked, "", "", truncate(perr.Error()), now); werr != nil {
				return werr
			}
			if _, cerr := s.deps.Store.MoveRunPhaseAny(ctx, tx, run.ID,
				[]string{sqlite.RunPhaseReserved, sqlite.RunPhasePreparing},
				sqlite.RunPhasePreparationBlocked, now); cerr != nil {
				return cerr
			}
			return nil
		}); err != nil {
			return err
		}
		s.deps.Logger.Log(ctx, slog.LevelWarn, "worktree_preparation_blocked",
			"run_id", run.ID, "reason", truncate(perr.Error()))
		return perr
	}

	return s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if werr := s.deps.Store.SetWorktreeState(ctx, tx, worktree.ID, sqlite.WorktreePrepared,
			worktree.BaselineAlgorithm, prepared.HeadOID, note, now); werr != nil {
			return werr
		}
		ok, cerr := s.deps.Store.MoveRunPhaseAny(ctx, tx, run.ID,
			[]string{sqlite.RunPhaseReserved, sqlite.RunPhasePreparing},
			sqlite.RunPhasePrepared, now)
		if cerr != nil {
			return cerr
		}
		if !ok {
			// The run moved on (for instance it was cancelled): keep the
			// worktree record and say so instead of pretending it is prepared.
			return nil
		}
		if _, eerr := s.deps.Store.AppendBusinessEvent(ctx, tx, "run.prepared", run.ID, map[string]any{
			"run_id": run.ID, "phase": sqlite.RunPhasePrepared,
			"worktree_path": worktree.CanonicalPath, "branch": worktree.Branch,
		}, now); eerr != nil {
			return eerr
		}
		return nil
	})
}

// prepareWorktree 在节点上建立这次尝试的工作树。
//
// 接了 Workspaces 就交给它：建立工作树是节点上的写操作，路径也是节点上的路径，
// 由节点自己用同一份 gitops 规则判定。没接就是单机部署，本机 gitops 直接做。
func (s *Service) prepareWorktree(ctx context.Context, nodeID string, req gitops.PrepareRequest) (gitops.Prepared, []string, error) {
	if s.deps.Workspaces != nil {
		return s.deps.Workspaces.Prepare(ctx, nodeID, req)
	}
	return gitops.PrepareWorktree(ctx, s.deps.Git, req)
}

// residualWrites 读一次尝试工作树的残留改动。
//
// 与 prepareWorktree 同理：有 Workspaces 就在节点上读那棵树，控制服务这一侧的
// 文件系统一个字节都不碰。
func (s *Service) residualWrites(ctx context.Context, nodeID, path string, at time.Time) (gitops.WorktreeStatus, error) {
	if s.deps.Workspaces != nil {
		return s.deps.Workspaces.Residual(ctx, nodeID, path, at)
	}
	return gitops.CheckResidualWrites(ctx, s.deps.Git, path, at)
}

// claimAndSend 取得唯一发送 claim 并最多发送一次。
//
// 返回的三个值分别是：是否真的调用过发送入口、结束时的阶段、以及回执地址。
func (s *Service) claimAndSend(ctx context.Context, run *sqlite.Run) (sent bool, phase, address, detail string) {
	now := s.nowMS()
	intent, err := s.deps.Store.LaunchIntentForRun(ctx, s.deps.Store.Read(), run.ID)
	if err != nil {
		return false, run.Phase, "", "launch intent missing"
	}
	ports, ok := s.ports()
	if !ok {
		return false, run.Phase, "", "node runtime is not wired"
	}
	nodeRuntime, ok := ports.For(runtime.NodeID(intent.NodeID))
	if !ok {
		return false, run.Phase, "", "node runtime unavailable"
	}

	// Observe the node process identity before the claim: reconciliation needs
	// it, and it can only be recorded before the send.
	identityCtx, cancelIdentity := context.WithTimeout(ctx, s.deps.SendTimeout)
	identity, idErr := nodeRuntime.NodeIdentity(identityCtx)
	cancelIdentity()
	identityJSON := ""
	if idErr == nil && identity.Complete() {
		if raw, merr := json.Marshal(identity); merr == nil {
			identityJSON = string(raw)
		}
	}

	var argv []string
	var labels map[string]string
	_ = json.Unmarshal([]byte(intent.ArgvJSON), &argv)
	_ = json.Unmarshal([]byte(intent.LabelsJSON), &labels)

	claim := runtime.LaunchClaim{
		RequestID: run.DispatchRequestID, RunID: run.ID, Node: runtime.NodeID(intent.NodeID),
		RecordTrust: runtime.ClaimTrustLocalPersisted, Phase: runtime.PhaseSendClaimed,
		SendClaimed: true, ClaimedAt: s.deps.Now().UTC(), SentAt: s.deps.Now().UTC(),
		Argv: argv, Cwd: intent.Cwd, Labels: labels, IdentityAtSend: identity,
	}

	// The claim transaction re-checks every premise inside the same serialized
	// write that records the claim, so a cancel that landed in between wins.
	attemptID := uuid.NewString()
	var refusal *Error
	if err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		current, rerr := s.deps.Store.Run(ctx, tx, run.ID)
		if rerr != nil {
			return rerr
		}
		if !current.Active {
			refusal = refuse(RefuseNotActive, "执行已经结束，不再发送")
			return refusal
		}
		if current.Isolated {
			refusal = refuse(RefuseRunIsolated, "执行已隔离，不再发送")
			return refusal
		}
		task, terr := s.deps.Store.Task(ctx, tx, current.TaskID)
		if terr != nil {
			return terr
		}
		if r := taskStartable(task); r != nil {
			refusal = r
			return r
		}
		binding, berr := s.deps.Store.Binding(ctx, tx, deref(current.BindingID))
		if berr != nil {
			return berr
		}
		if binding.ArchivedAt != nil {
			refusal = refuse(RefusePreflightUnusable, "绑定已归档，不能发送")
			return refusal
		}
		// 停止意图先落库：取消或 StopRun 记下的停止意图在同一个事务里重读，
		// 一个已经要被停下的执行不会再取得发送资格。
		stops, serr := s.deps.Store.ListStopIntentsForRun(ctx, tx, current.ID)
		if serr != nil {
			return serr
		}
		if len(stops) > 0 {
			refusal = refuse(RefuseStopPending, "执行已有停止意图，不再发送")
			return refusal
		}
		worktree, werr := s.deps.Store.WorktreeForRun(ctx, tx, current.ID)
		if werr != nil {
			return werr
		}
		if worktree.State != sqlite.WorktreePrepared {
			refusal = refuse(RefusePreflightUnusable, "工作树还没有核实为本次尝试所有，不能发送").
				With("worktree_state", worktree.State)
			return refusal
		}
		moved, cerr := s.deps.Store.SetRunPhase(ctx, tx, current.ID,
			sqlite.RunPhasePrepared, sqlite.RunPhaseSendClaimed, now)
		if cerr != nil {
			return cerr
		}
		if !moved {
			refusal = refuse(RefuseNotActive, "执行阶段已经变化，没有取得发送资格").
				With("phase", current.Phase)
			return refusal
		}
		requestJSON, _ := json.Marshal(map[string]any{
			"argv": argv, "cwd": intent.Cwd, "labels": labels, "keep": false,
			"rm": false, "wait": false, "no_parent": true,
		})
		if aerr := s.deps.Store.InsertLaunchAttempt(ctx, tx, sqlite.LaunchAttempt{
			ID: attemptID, IntentID: intent.ID, RunID: current.ID, ClaimedAt: now,
			IdentityJSON: identityJSON, RequestJSON: string(requestJSON),
			Outcome: sqlite.AttemptClaimed,
		}); aerr != nil {
			if errors.Is(aerr, sqlite.ErrConflict) {
				// UNIQUE(intent_id): the claim already exists, so this is not the
				// first sender. Never send.
				refusal = refuse(RefuseNotActive, "本次启动的发送资格已经被记录过")
				return refusal
			}
			return aerr
		}
		return nil
	}); err != nil {
		if refusal != nil {
			return false, s.phaseOf(ctx, run.ID), "", refusal.Message
		}
		return false, s.phaseOf(ctx, run.ID), "", err.Error()
	}

	// The gate is the single in-process entry: it refuses a second call for the
	// same claim and never retries.
	if err := s.gate.Claim(claim); err != nil {
		return false, s.phaseOf(ctx, run.ID), "", err.Error()
	}
	claim.ClaimedAt = s.deps.Now().UTC()
	claim.SentAt = s.deps.Now().UTC()

	// One bounded call. A dropped receipt never answers, so without the deadline
	// the caller would wait for as long as the connection lives, and the run
	// would sit in send_claimed with no conclusion instead of being recorded as
	// unknown for manual reconciliation. Timing out changes nothing about the
	// remote side: it is reported as unknown, never as "did not start".
	sendCtx, cancelSend := context.WithTimeout(ctx, s.deps.SendTimeout)
	receipt, sendErr := s.gate.StartOnce(sendCtx, claim, func(ctx context.Context, req runtime.StartRequest) (runtime.StartReceipt, error) {
		return nodeRuntime.StartOnce(ctx, req)
	})
	cancelSend()
	sentAt := s.nowMS()
	if err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return s.deps.Store.RecordSendTime(ctx, tx, attemptID, sentAt)
	}); err != nil {
		s.deps.Logger.Log(ctx, slog.LevelError, "send_time_not_recorded", "run_id", run.ID)
	}

	if sendErr != nil {
		// A claimed send whose outcome is unclear keeps the run active and
		// launches nobody again, whatever the error says.
		_, _ = s.resolveAttempt(ctx, run, attemptID, sqlite.AttemptUnknown, "", nil, nil, "", truncate(sendErr.Error()),
			sqlite.RunPhaseSendClaimed, sqlite.RunPhaseLaunchUnknown)
		return true, sqlite.RunPhaseLaunchUnknown, "", truncate(sendErr.Error())
	}

	bindingID := bindingFrom(receipt)
	if bindingID == nil {
		// A receipt without the identity needed to bind it to a concrete process
		// cannot be trusted: unknown, and the scene stays as it is.
		_, _ = s.resolveAttempt(ctx, run, attemptID, sqlite.AttemptUnknown, string(receipt.Address), nil, nil,
			receiptJSON(receipt), "receipt_identity_incomplete",
			sqlite.RunPhaseSendClaimed, sqlite.RunPhaseLaunchUnknown)
		return true, sqlite.RunPhaseLaunchUnknown, string(receipt.Address), "receipt_identity_incomplete"
	}
	if _, err := s.resolveAttempt(ctx, run, attemptID, sqlite.AttemptAcknowledged,
		string(receipt.Address), &bindingID.CreatedMs, pidPtr(bindingID.Pid), receiptJSON(receipt), "",
		sqlite.RunPhaseSendClaimed, sqlite.RunPhaseAcknowledged); err != nil {
		return true, s.phaseOf(ctx, run.ID), string(receipt.Address), err.Error()
	}
	return true, sqlite.RunPhaseAcknowledged, string(receipt.Address), ""
}

// resolveAttempt 记录一次发送的结果并把阶段推进到对应位置。
func (s *Service) resolveAttempt(ctx context.Context, run *sqlite.Run, attemptID, outcome, address string,
	created, pid *int64, receiptJSON, detail, fromPhase, toPhase string) (bool, error) {
	now := s.nowMS()
	err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := s.deps.Store.ResolveLaunchAttempt(ctx, tx, attemptID, outcome, address,
			created, pid, receiptJSON, detail); err != nil && !errors.Is(err, sqlite.ErrConflict) {
			return err
		}
		if _, err := s.deps.Store.SetRunPhase(ctx, tx, run.ID, fromPhase, toPhase, now); err != nil {
			return err
		}
		kind := "run.acknowledged"
		if outcome != sqlite.AttemptAcknowledged {
			kind = "run.launch_unknown"
		}
		_, err := s.deps.Store.AppendBusinessEvent(ctx, tx, kind, run.ID, map[string]any{
			"run_id": run.ID, "phase": toPhase, "outcome": outcome, "detail": detail,
		}, now)
		return err
	})
	return err == nil, err
}

func (s *Service) ports() (runtime.DispatchPorts, bool) {
	if s.deps.Ports == nil {
		return nil, false
	}
	return s.deps.Ports, true
}

// restoreGate 把持久记录读回内存中的发送入口。控制服务重启后没有内存状态，因此
// 已经记录过发送 claim 的执行必须按“可能已发送”恢复，从此不再可发送。
func (s *Service) restoreGate(ctx context.Context, run sqlite.Run) error {
	s.restoredMu.Lock()
	if s.restored[run.ID] {
		s.restoredMu.Unlock()
		return nil
	}
	s.restored[run.ID] = true
	s.restoredMu.Unlock()

	claim, err := s.claimOf(ctx, s.deps.Store.Read(), run)
	if err != nil {
		return err
	}
	if err := s.gate.Restore(claim); err != nil {
		// A restore refusal is the conservative answer: the gate now treats this
		// run as possibly sent.
		s.deps.Logger.Log(ctx, slog.LevelInfo, "launch_gate_restored_conservative",
			"run_id", run.ID, "reason", err.Error())
	}
	return nil
}

// claimOf 从持久记录重建核对与发送入口使用的 claim。
//
// 记录缺失、字段不全或自相矛盾时返回的记录自身就不可信（RecordTrust 为空），
// 于是核对只会给出 unknown，而不会给出“未启动”。
func (s *Service) claimOf(ctx context.Context, q sqlite.Querier, run sqlite.Run) (runtime.LaunchClaim, error) {
	claim := runtime.LaunchClaim{
		RequestID: run.DispatchRequestID, RunID: run.ID,
		RecordTrust: runtime.ClaimTrustLocalPersisted, Phase: runtime.LaunchPhase(run.Phase),
		ClaimedAt: time.UnixMilli(run.CreatedAt).UTC(),
	}
	if run.NodeID != nil {
		claim.Node = runtime.NodeID(*run.NodeID)
	}
	intent, err := s.deps.Store.LaunchIntentForRun(ctx, q, run.ID)
	if err != nil {
		claim.RecordTrust = runtime.ClaimTrustUnspecified
		return claim, nil
	}
	_ = json.Unmarshal([]byte(intent.ArgvJSON), &claim.Argv)
	_ = json.Unmarshal([]byte(intent.LabelsJSON), &claim.Labels)
	claim.Cwd = intent.Cwd

	attempt, err := s.deps.Store.LaunchAttemptForRun(ctx, q, run.ID)
	if err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			return claim, nil
		}
		claim.RecordTrust = runtime.ClaimTrustUnspecified
		return claim, nil
	}
	claim.SendClaimed = true
	claim.ClaimedAt = time.UnixMilli(attempt.ClaimedAt).UTC()
	if attempt.SentAt != nil {
		claim.SentAt = time.UnixMilli(*attempt.SentAt).UTC()
	}
	if attempt.IdentityJSON != "" {
		var identity runtime.NodeProcessIdentity
		if jerr := json.Unmarshal([]byte(attempt.IdentityJSON), &identity); jerr == nil {
			claim.IdentityAtSend = identity
		}
	}
	if attempt.ReceiptAddress != "" && attempt.ReceiptCreated != nil && attempt.ReceiptPid != nil {
		claim.Receipt = &runtime.ReceiptIdentity{
			Address:   runtime.TerminalAddress(attempt.ReceiptAddress),
			CreatedMs: *attempt.ReceiptCreated, Pid: int(*attempt.ReceiptPid),
		}
	}
	return claim, nil
}

// ReconcileInput 是一次核对请求：只允许查询与核对，从不接受“强制释放”。
type ReconcileInput struct {
	ActorID string
	RunID   string
	// Attestation 是人工受控核对记录；没有人工核对时为空。
	Attestation *runtime.Attestation
}

// ReconcileResult 是一次核对的结果。
type ReconcileResult struct {
	RunID          string
	Action         string
	Conclusion     string
	EvidenceSource string
	Address        string
	Incarnation    string
	Reasons        []string
	Candidates     int
	Active         bool
	Phase          string
	Released       bool
}

// Reconcile 观测节点并把核对结论记下来 (§5.2)。
//
// 只有 proven_not_started 和 proven_ended 能形成释放证明；unknown 与人工核对
// 一律保持占用，并且从不包含“再发一次启动”。
func (s *Service) Reconcile(ctx context.Context, in ReconcileInput) (ReconcileResult, error) {
	var out ReconcileResult
	obs, err := s.Observe(ctx, in.RunID, in.Attestation)
	if err != nil {
		return out, err
	}
	err = s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var rerr error
		out, rerr = s.ReconcileIn(ctx, tx, in, obs, uuid.NewString())
		return rerr
	})
	if err != nil {
		return ReconcileResult{}, err
	}
	return out, nil
}

// Observe 取证：节点可达性、进程身份、含结束记录的完整列表、残余写入与人工核对。
// 它只读，不会创建或释放任何东西，因此在事务之外运行。
func (s *Service) Observe(ctx context.Context, runID string, attestation *runtime.Attestation) (runtime.NodeObservation, error) {
	run, err := s.deps.Store.Run(ctx, s.deps.Store.Read(), runID)
	if err != nil {
		return runtime.NodeObservation{}, err
	}
	if !run.Active {
		return runtime.NodeObservation{}, refuse(RefuseNotActive, "这次执行已经结束，无需再核对").
			With("run_id", run.ID)
	}
	return s.observe(ctx, s.deps.Store.Read(), run, attestation), nil
}

// ReconcileIn 在调用方的写事务里记录核对结论 (§5.2)。
//
// 只有 proven_not_started 和 proven_ended 能形成释放证明；unknown、关联和人工
// 核对一律保持分工占用，并且从不包含“再发一次启动”。
func (s *Service) ReconcileIn(ctx context.Context, tx *sql.Tx, in ReconcileInput,
	obs runtime.NodeObservation, recordID string) (ReconcileResult, error) {
	var out ReconcileResult
	run, err := s.deps.Store.Run(ctx, tx, in.RunID)
	if err != nil {
		return out, err
	}
	if !run.Active {
		return out, refuse(RefuseNotActive, "这次执行已经结束，无需再核对").
			With("run_id", run.ID)
	}
	claim, err := s.claimOf(ctx, tx, *run)
	if err != nil {
		return out, err
	}
	decision := runtime.Reconcile(claim, obs)

	now := s.nowMS()
	conclusion := conclusionOf(decision.Action)
	reasonsJSON, _ := json.Marshal(decision.Reasons)
	// An automatic check has no person behind it: ActorID empty leaves
	// recorded_by NULL instead of pointing at an actor that does not exist.
	var recordedBy *string
	if strings.TrimSpace(in.ActorID) != "" {
		recordedBy = &in.ActorID
	}
	if err := s.deps.Store.InsertReconciliation(ctx, tx, sqlite.ReconciliationRecord{
		ID: recordID, RunID: run.ID, Action: string(decision.Action),
		Conclusion: &conclusion, EvidenceSource: string(decision.Evidence),
		TerminalAddress: string(decision.Address), Incarnation: decision.Incarnation.String(),
		Candidates: int64(decision.Candidates), ReasonsJSON: string(reasonsJSON),
		ObservedAt: obs.ObservedAt.UTC().UnixMilli(), RecordedBy: recordedBy, RecordedAt: now,
	}); err != nil {
		return out, err
	}
	var released bool
	switch decision.Action {
	case runtime.ReconcileProvenNotStarted, runtime.ReconcileProvenEnded:
		if err := s.deps.Store.ReleaseRun(ctx, tx, run.ID, recordID, now); err != nil {
			return out, err
		}
		released = true
		if decision.Action == runtime.ReconcileProvenEnded {
			// 核对确认执行已经结束：同一次尝试上还挂着的停止意图一并确认，
			// 不让它们永远停在 requested / pending 上。
			intents, ierr := s.deps.Store.ListStopIntentsForRun(ctx, tx, run.ID)
			if ierr != nil {
				return out, ierr
			}
			for _, intent := range intents {
				if intent.State == sqlite.StopStateConfirmed {
					continue
				}
				if serr := s.deps.Store.SetStopIntentState(ctx, tx, intent.ID,
					sqlite.StopStateConfirmed, "经核对确认执行已结束"); serr != nil && !errors.Is(serr, sqlite.ErrConflict) {
					return out, serr
				}
			}
		}
	default:
		// Still unknown: keep the qualification, record that a check ran, and
		// hand the question to a person.
		if run.Phase == sqlite.RunPhaseLaunchUnknown {
			if _, perr := s.deps.Store.SetRunPhase(ctx, tx, run.ID,
				sqlite.RunPhaseLaunchUnknown, sqlite.RunPhaseReconciling, now); perr != nil {
				return out, perr
			}
		}
	}
	if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "run.reconciled", run.ID, map[string]any{
		"run_id": run.ID, "action": string(decision.Action), "conclusion": conclusion,
		"released": released, "reasons": decision.Reasons,
	}, now); err != nil {
		return out, err
	}
	updated, err := s.deps.Store.Run(ctx, tx, run.ID)
	if err != nil {
		return out, err
	}
	out = ReconcileResult{
		RunID: run.ID, Action: string(decision.Action), Conclusion: conclusion,
		EvidenceSource: string(decision.Evidence), Address: string(decision.Address),
		Incarnation: decision.Incarnation.String(), Reasons: decision.Reasons,
		Candidates: decision.Candidates, Active: updated.Active, Phase: updated.Phase,
		Released: released,
	}
	return out, nil
}

// observe 取证：节点可达性、进程身份、含结束记录的完整列表、残余写入与人工核对。
// 它只记录事实，判决留给 runtime.Reconcile。
func (s *Service) observe(ctx context.Context, q sqlite.Querier, run *sqlite.Run, attestation *runtime.Attestation) runtime.NodeObservation {
	obs := runtime.NodeObservation{
		Reachable: false, Attestation: attestation, ObservedAt: s.deps.Now().UTC(),
	}
	if run.NodeID != nil {
		obs.Node = runtime.NodeID(*run.NodeID)
	}
	ports, ok := s.ports()
	if !ok {
		return obs
	}
	nodeRuntime, ok := ports.For(obs.Node)
	if !ok {
		return obs
	}
	identity, err := nodeRuntime.NodeIdentity(ctx)
	if err != nil {
		return obs
	}
	obs.Identity = identity
	records, err := nodeRuntime.ListIncludingFinished(ctx, runtime.ListRequest{Node: obs.Node})
	if err != nil {
		return obs
	}
	obs.Reachable = true
	obs.Terminals = records

	// Residual writes are checked in this attempt's own worktree. A failure to
	// check leaves the answer unset, and unset is never clean.
	//
	// The worktree is the node's directory, not this machine's: with Workspaces
	// wired in, the check is the node's own git status. Reading it here instead
	// would answer a question about a path that only exists on the node.
	if worktree, werr := s.deps.Store.WorktreeForRun(ctx, q, run.ID); werr == nil {
		status, serr := s.residualWrites(ctx, string(obs.Node), worktree.CanonicalPath, obs.ObservedAt)
		if serr == nil && status.Checked {
			obs.ResidualWrites = &runtime.ResidualWrites{
				Checked: true, Dirty: status.Dirty, Paths: status.Entries,
				ObservedAt: status.ObservedAt,
			}
		}
	}
	return obs
}

func conclusionOf(action runtime.ReconcileAction) string {
	switch action {
	case runtime.ReconcileProvenNotStarted:
		return sqlite.ReconcileConclusionNotStarted
	case runtime.ReconcileProvenEnded:
		return sqlite.ReconcileConclusionEnded
	case runtime.ReconcileAssociate:
		return sqlite.ReconcileConclusionAssociated
	default:
		return sqlite.ReconcileConclusionUnknown
	}
}

// CancelInput 是取消任务的请求。
type CancelInput struct {
	ActorID        string
	TaskID         string
	Reason         string
	ExpectRevision *int64
}

// CancelResult 是取消的结果：任务修订、被记录停止意图的执行，以及仍是活动的执行。
type CancelResult struct {
	TaskID         string
	RevisionBefore int64
	RevisionAfter  int64
	StopIntents    []sqlite.StopIntent
	ActiveRunIDs   []string
}

// CancelTask 先持久化取消决定，同时为每个活动执行写入停止意图 (§5.3)。
//
// 它不结束任何执行、不释放任何名额、不删除任何现场：远端进程是否停止要另外
// 核对，unknown 的执行继续占用分工。
func (s *Service) CancelTask(ctx context.Context, in CancelInput) (CancelResult, error) {
	var out CancelResult
	err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var rerr error
		out, rerr = s.CancelTaskIn(ctx, tx, in)
		return rerr
	})
	if err != nil {
		return CancelResult{}, err
	}
	return out, nil
}

// CancelTaskIn 与 CancelTask 相同，但在调用方已经打开的写事务里执行。它只做本地校验与更新：
// Git 与运行时 IO 由调用方在事务之外完成，绝不会出现在事务里。
func (s *Service) CancelTaskIn(ctx context.Context, tx *sql.Tx, in CancelInput) (CancelResult, error) {
	var out CancelResult
	if strings.TrimSpace(in.Reason) == "" {
		return out, refuse(RefuseConfirmation, "取消必须记录原因")
	}
	now := s.nowMS()
	task, err := s.deps.Store.Task(ctx, tx, in.TaskID)
	if err != nil {
		return out, err
	}
	if task.State == "cancelled" {
		return out, refuse(RefuseAlreadyCancelled, "任务已经取消").
			With("task_id", task.ID).With("revision", task.Revision)
	}
	if in.ExpectRevision != nil && *in.ExpectRevision != task.Revision {
		return out, refuse(RefuseRevisionMismatch, "任务修订已变化，请重新读取后确认").
			With("current_revision", task.Revision).
			With("provided_revision", *in.ExpectRevision)
	}
	if err := s.deps.Store.SetTaskState(ctx, tx, task.ID, "cancelled", task.Revision, now); err != nil {
		if errors.Is(err, sqlite.ErrStaleRevision) {
			return out, refuse(RefuseRevisionMismatch, "任务修订已变化，请重新读取后确认")
		}
		return out, err
	}
	before, after := task.Revision, task.Revision+1
	if err := s.deps.Store.InsertDispatchTaskDecision(ctx, tx, sqlite.DispatchTaskDecision{
		ID: uuid.NewString(), TaskID: task.ID, Action: sqlite.DispatchDecisionCancel,
		Reason: in.Reason, RevisionBefore: before, RevisionAfter: after,
		ActorID: in.ActorID, RecordedAt: now,
	}); err != nil {
		return out, err
	}
	runs, err := s.deps.Store.ListActiveRunsByTask(ctx, tx, task.ID)
	if err != nil {
		return out, err
	}
	for _, run := range runs {
		intent := sqlite.StopIntent{
			ID: uuid.NewString(), RunID: run.ID, Action: sqlite.StopTerminate,
			Reason: "task_cancelled", State: sqlite.StopStateRequested,
			RequestedBy: in.ActorID, RequestedAt: now,
			Detail: "取消任务时写入的停止意图；远端是否已停止需要另行核对",
		}
		if err := s.deps.Store.InsertStopIntent(ctx, tx, intent); err != nil {
			return out, err
		}
		out.StopIntents = append(out.StopIntents, intent)
		out.ActiveRunIDs = append(out.ActiveRunIDs, run.ID)
	}
	if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
		RequestID: in.ActorID, ActorID: in.ActorID, ObjectID: task.ID,
		Action: audit.ActionTaskCancel, Result: audit.ResultOK,
		Summary: "取消任务，写入 " + strconv.Itoa(len(runs)) + " 条停止意图",
	}, now); err != nil {
		return out, err
	}
	if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "task.cancelled", task.ID, map[string]any{
		"task_id": task.ID, "revision": after, "active_run_ids": out.ActiveRunIDs,
		"stop_intents": len(out.StopIntents),
	}, now); err != nil {
		return out, err
	}
	out.TaskID, out.RevisionBefore, out.RevisionAfter = task.ID, before, after
	return out, nil
}

// IsolateInput 是隔离执行的请求。它必须二次确认仍然存在的风险。
type IsolateInput struct {
	ActorID string
	RunID   string
	Reason  string
	// RiskAcknowledged 是“已知最终状态未知、原进程可能仍在运行并计费”的二次确认。
	RiskAcknowledged bool
	ExpectRevision   *int64
}

// Isolate 记录隔离决定：撤销输入权、保留历史与分工占用、不释放 Bot 名额 (§5.4)。
func (s *Service) Isolate(ctx context.Context, in IsolateInput) (sqlite.Isolation, error) {
	var out sqlite.Isolation
	err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var rerr error
		out, rerr = s.IsolateIn(ctx, tx, in)
		return rerr
	})
	if err != nil {
		return sqlite.Isolation{}, err
	}
	return out, nil
}

// IsolateIn 与 Isolate 相同，但在调用方已经打开的写事务里执行。它只做本地校验与更新：
// Git 与运行时 IO 由调用方在事务之外完成，绝不会出现在事务里。
func (s *Service) IsolateIn(ctx context.Context, tx *sql.Tx, in IsolateInput) (sqlite.Isolation, error) {
	var out sqlite.Isolation
	if !in.RiskAcknowledged {
		return out, refuse(RefuseConfirmation, "隔离需要二次确认：原进程可能仍在运行并计费")
	}
	if strings.TrimSpace(in.Reason) == "" {
		return out, refuse(RefuseConfirmation, "隔离必须记录原因")
	}
	now := s.nowMS()
	run, err := s.deps.Store.Run(ctx, tx, in.RunID)
	if err != nil {
		return out, err
	}
	if !run.Active {
		return out, refuse(RefuseNotActive, "执行已经结束，无需隔离").With("run_id", run.ID)
	}
	if existing, err := s.deps.Store.IsolationForRun(ctx, tx, run.ID); err == nil {
		// Already isolated: the same decision is returned, not repeated.
		out = *existing
		return out, nil
	} else if !errors.Is(err, sqlite.ErrNotFound) {
		return out, err
	}
	if in.ExpectRevision != nil && *in.ExpectRevision != run.Revision {
		return out, refuse(RefuseRevisionMismatch, "执行修订已变化，请重新读取后确认").
			With("current_revision", run.Revision).
			With("provided_revision", *in.ExpectRevision)
	}
	iso := sqlite.Isolation{
		ID: uuid.NewString(), RunID: run.ID, Reason: in.Reason,
		RiskAcknowledged: in.RiskAcknowledged, RunRevision: run.Revision,
		ActorID: in.ActorID, RecordedAt: now,
	}
	if err := s.deps.Store.InsertIsolation(ctx, tx, iso); err != nil {
		return out, err
	}
	if err := s.deps.Store.MarkRunIsolated(ctx, tx, run.ID, run.Revision, now); err != nil {
		if errors.Is(err, sqlite.ErrConflict) {
			return out, refuse(RefuseRevisionMismatch, "执行修订已变化，请重新读取后确认")
		}
		return out, err
	}
	if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
		RequestID: in.ActorID, ActorID: in.ActorID, ObjectID: run.ID,
		Action: audit.ActionRunIsolate, Result: audit.ResultOK,
		Summary: "隔离执行：撤销输入、保留分工占用与 Bot 名额",
	}, now); err != nil {
		return out, err
	}
	if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "run.isolated", run.ID, map[string]any{
		"run_id": run.ID, "isolation_id": iso.ID, "input_revoked": true,
		"assignment_still_occupied": true, "bot_slot_released": false,
		"final_state_unknown": true,
	}, now); err != nil {
		return out, err
	}
	out = iso
	return out, nil
}

// SlotReleaseInput 是释放一个执行对应 Bot 本地调度名额的请求。
type SlotReleaseInput struct {
	ActorID string
	RunID   string
	Reason  string
	// BillingRiskAcknowledged 是“旧进程仍可能在运行并计费”的单独确认。
	BillingRiskAcknowledged bool
}

// ReleaseBotSlot 释放一个已隔离执行的 Bot 本地调度名额。
//
// 它不改 active、不写释放证明、不改变分工占用：迟到的结束证明只能结束原执行，
// 不能再返还一次名额 (§3.4)。
func (s *Service) ReleaseBotSlot(ctx context.Context, in SlotReleaseInput) (sqlite.BotSlotRelease, error) {
	var out sqlite.BotSlotRelease
	err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var rerr error
		out, rerr = s.ReleaseBotSlotIn(ctx, tx, in)
		return rerr
	})
	if err != nil {
		return sqlite.BotSlotRelease{}, err
	}
	return out, nil
}

// ReleaseBotSlotIn 与 ReleaseBotSlot 相同，但在调用方已经打开的写事务里执行。它只做本地校验与更新：
// Git 与运行时 IO 由调用方在事务之外完成，绝不会出现在事务里。
func (s *Service) ReleaseBotSlotIn(ctx context.Context, tx *sql.Tx, in SlotReleaseInput) (sqlite.BotSlotRelease, error) {
	var out sqlite.BotSlotRelease
	if !in.BillingRiskAcknowledged {
		return out, refuse(RefuseConfirmation, "释放名额需要单独确认：旧进程仍可能运行并产生费用")
	}
	if strings.TrimSpace(in.Reason) == "" {
		return out, refuse(RefuseConfirmation, "释放名额必须记录原因")
	}
	now := s.nowMS()
	run, err := s.deps.Store.Run(ctx, tx, in.RunID)
	if err != nil {
		return out, err
	}
	if !run.Active {
		return out, refuse(RefuseNotActive, "执行已经结束，名额不再占用").With("run_id", run.ID)
	}
	iso, err := s.deps.Store.IsolationForRun(ctx, tx, run.ID)
	if err != nil {
		if errors.Is(err, sqlite.ErrNotFound) {
			return out, refuse(RefuseIsolationRequired, "只有已隔离的执行才能单独确认释放名额").
				With("run_id", run.ID)
		}
		return out, err
	}
	if existing, err := s.deps.Store.BotSlotReleaseForRun(ctx, tx, run.ID); err == nil {
		out = *existing
		return out, nil
	} else if !errors.Is(err, sqlite.ErrNotFound) {
		return out, err
	}
	rel := sqlite.BotSlotRelease{
		ID: uuid.NewString(), RunID: run.ID, IsolationID: iso.ID, Reason: in.Reason,
		BillingRiskAcknowledged: in.BillingRiskAcknowledged, ActorID: in.ActorID,
		ReleasedAt: now,
	}
	if err := s.deps.Store.InsertBotSlotRelease(ctx, tx, rel); err != nil {
		return out, err
	}
	if err := s.deps.Store.AppendAudit(ctx, tx, audit.Event{
		RequestID: in.ActorID, ActorID: in.ActorID, ObjectID: run.ID,
		Action: audit.ActionBotSlotRelease, Result: audit.ResultOK,
		Summary: "单独确认释放 Bot 本地调度名额；原执行仍占用分工",
	}, now); err != nil {
		return out, err
	}
	if _, err := s.deps.Store.AppendBusinessEvent(ctx, tx, "run.bot_slot_released", run.ID, map[string]any{
		"run_id": run.ID, "isolation_id": iso.ID, "bot_slot_released": true,
		"assignment_still_occupied": true, "old_process_risk": true,
	}, now); err != nil {
		return out, err
	}
	out = rel
	return out, nil
}

// RetryInput 是一次重试：它复用派发路径，但先要求上一个执行已经核清。
type RetryInput struct {
	ActorID      string
	AssignmentID string
	OldRunID     string
	PreflightID  string
	PlanDigest   string
	Confirmed    bool
	RequestID    string
	Resources    []string
}

// Retry 在上一个执行已经结束或未启动的前提下创建新 Run、新分支和新工作树。
//
// 未核清时 409 拒绝；旧现场（分支、目录、未提交改动）保留，不搬进新树 (§5.3)。
func (s *Service) Retry(ctx context.Context, in RetryInput) (Reservation, error) {
	var out Reservation
	err := s.deps.Store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var rerr error
		out, rerr = s.RetryIn(ctx, tx, in)
		return rerr
	})
	if err != nil {
		return Reservation{}, err
	}
	return out, nil
}

// RetryIn 与 Retry 相同，但在调用方已经打开的写事务里执行。
func (s *Service) RetryIn(ctx context.Context, tx *sql.Tx, in RetryInput) (Reservation, error) {
	run, err := s.deps.Store.Run(ctx, tx, in.OldRunID)
	if err != nil {
		return Reservation{}, err
	}
	if run.AssignmentID != in.AssignmentID {
		return Reservation{}, refuse(RefuseActiveRun, "重试的旧执行不属于这条分工").
			With("run_id", run.ID).With("assignment_id", in.AssignmentID)
	}
	if run.Active || run.ReleaseProofID == nil {
		return Reservation{}, refuse(RefuseActiveRun, "旧执行还没有可信的结束或未启动证明，不能重试").
			With("run_id", run.ID).With("phase", run.Phase).With("active", run.Active)
	}
	proof, err := s.deps.Store.LatestReconciliation(ctx, tx, run.ID)
	if err != nil || proof.Conclusion == nil ||
		(*proof.Conclusion != sqlite.ReconcileConclusionNotStarted &&
			*proof.Conclusion != sqlite.ReconcileConclusionEnded) {
		return Reservation{}, refuse(RefuseReleaseProofNeeded, "重试需要上一个执行的可信释放证明").
			With("run_id", run.ID)
	}
	return s.ReserveIn(ctx, tx, DispatchInput{
		ActorID: in.ActorID, AssignmentID: in.AssignmentID, PreflightID: in.PreflightID,
		PlanDigest: in.PlanDigest, Confirmed: in.Confirmed, RequestID: in.RequestID,
		Resources: in.Resources,
	})
}

// correlationLabel 是检索标签键。它只作检索线索，不承担授权、费用或清理归属。
const correlationLabel = "luwu.run"

// DispatchRequestID 由发起人和幂等键派生出稳定的派发请求身份：同一个请求永远
// 指向同一个 Run。
func DispatchRequestID(actorID, key string) string {
	sum := sha256.Sum256([]byte(actorID + "\x00dispatch\x00" + key))
	return "req-" + hex.EncodeToString(sum[:16])
}

// resolveTemplate 把工作树模板里的 run 段换成稳定的 Run ID。
func resolveTemplate(template, runID string) string {
	out := strings.ReplaceAll(template, "{run_id}", runID)
	out = strings.ReplaceAll(out, "{run}", runID)
	out = strings.ReplaceAll(out, "{run_short}", shortID(runID))
	return out
}

// shortID 返回稳定的短标识：只用于分支名里的可读段，不承担身份。
func shortID(id string) string {
	clean := strings.ReplaceAll(id, "-", "")
	if len(clean) > 8 {
		clean = clean[:8]
	}
	return clean
}

// launchArgv 从冻结的计划里取出要启动的程序。首站固定交互 PTY 语义，不在这里
// 拼任何用户输入；计划里没有工具就直接拒绝，绝不偷偷换一个。
func launchArgv(plan preflight.Plan) []string {
	name := strings.TrimSpace(plan.Tool.Name)
	if name == "" {
		return nil
	}
	return []string{name}
}

func decodePlan(raw string) (preflight.Plan, error) {
	var plan preflight.Plan
	err := json.Unmarshal([]byte(raw), &plan)
	return plan, err
}

func normalizeResources(in []string) []string {
	var out []string
	for _, key := range in {
		key = strings.TrimSpace(key)
		if key == "" || slices.Contains(out, key) {
			continue
		}
		out = append(out, key)
	}
	slices.Sort(out)
	return out
}

func receiptJSON(r runtime.StartReceipt) string {
	raw, err := json.Marshal(map[string]any{
		"address": r.Address, "created_ms": r.Record.CreatedMs,
		"state": r.Record.State, "reason": r.Record.Reason,
	})
	if err != nil {
		return ""
	}
	return string(raw)
}

func pidPtr(v int) *int64 {
	if v == 0 {
		return nil
	}
	out := int64(v)
	return &out
}

func deref(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func truncate(s string) string {
	if len(s) > 400 {
		return s[:400]
	}
	return s
}

func firstErr(err error, refusal *Error) error {
	if err != nil {
		return err
	}
	if refusal != nil {
		return refusal
	}
	return nil
}

// bindingFrom 从回执里取出能绑定具体进程的身份要素。缺失时返回 nil。
func bindingFrom(r runtime.StartReceipt) *runtime.ReceiptIdentity {
	return runtime.ReceiptIdentityFrom(r)
}
