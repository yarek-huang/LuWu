package preflight

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/yarek-huang/LuWu/internal/gitops"
)

// allowedRootOf 给出节点允许根目录的可读副本；没有节点时为空。
func allowedRootOf(node *NodeInput) string {
	if node == nil {
		return ""
	}
	return node.AllowedRoot
}

// Input is everything the assembly may look at. The caller resolves the
// objects; nothing here reads storage, so the same assembly runs inside a
// write transaction and inside a read-only preview.
type Input struct {
	Now           int64
	ProjectID     string
	Task          TaskInput
	Acceptance    []AcceptanceInput
	Assignment    AssignmentInput
	Bot           BotInput
	BotVersion    *BotVersionInput
	Materials     []MaterialInput
	Prerequisites []PrerequisiteInput
	Cycle         []string
	Node          *NodeInput
	Binding       *BindingInput
	OccupiedPaths []PathRow
	Activity      []ActivityRow
	Baseline      OID
}

// TaskInput is the task the assignment belongs to.
type TaskInput struct {
	ID       string
	Title    string
	Goal     string
	State    string
	Revision int64
}

// AcceptanceInput is one acceptance item revision.
type AcceptanceInput struct {
	ItemID             string
	Revision           int64
	Text               string
	Required           bool
	VerificationMethod string
	InputKind          string
	RequiredRepos      []string
	RequiredMaterials  []string
}

// AssignmentInput is the work being previewed.
type AssignmentInput struct {
	ID               string
	Revision         int64
	Required         bool
	Goal             string
	ExpectedDelivery string
	ReviewState      string
}

// BotInput is the bot's current state.
type BotInput struct {
	ID               string
	Name             string
	Enabled          bool
	Archived         bool
	MaxConcurrency   int
	CurrentVersionID string
}

// ToolChoice is the tool a bot version prefers. A preflight never switches it.
type ToolChoice struct {
	Name string
	Mode string
}

// BudgetConfig is the tool limit of a bot version with the output and system
// margins reserved out of it.
type BudgetConfig struct {
	InputLimitBytes     int64 `json:"input_limit_bytes"`
	ReservedOutputBytes int64 `json:"reserved_output_bytes"`
	ReservedSystemBytes int64 `json:"reserved_system_bytes"`
}

// BotMaterial is one material a bot version selects.
type BotMaterial struct {
	MaterialID string
	Required   bool
	Ordinal    int
}

// BotVersionInput is an immutable bot version.
type BotVersionInput struct {
	ID            string
	Number        int64
	Role          string
	Scope         []string
	AllowedTools  []string
	Conventions   string
	Tool          ToolChoice
	CostSource    CostSource
	Budget        BudgetConfig
	ContentDigest string
	Materials     []BotMaterial
}

// MaterialInput is a material revision with the content the caller read from
// the local blob store. A sensitive material whose content the caller did not
// read keeps `Content` empty and is reported as unauthorised.
//
// `Archived` is the logical deletion of #88: an archived material is read as a
// name, a revision and a digest only. The caller does not open its body, and
// the assembly drops any that arrived, so a deleted material can neither be
// rendered nor silently reused by a new distribution.
type MaterialInput struct {
	MaterialID    string
	Name          string
	SourceRef     string
	Sensitivity   string
	Revision      int64
	ContentDigest string
	BlobRef       string
	ByteSize      int64
	Content       []byte
	ContentErr    string
	Required      bool
	Authorized    bool
	Archived      bool
	Ordinal       int
}

// PrerequisiteInput is one start requirement with its evaluation.
type PrerequisiteInput struct {
	Kind                 string
	UpstreamAssignmentID string
	DeliveryID           string
	RequiredOID          string
	TargetNodeID         string
	Satisfied            bool
	Evidence             string
	Reason               string
	Source               string
}

// NodeInput is the node and its entry points.
type NodeInput struct {
	ID            string
	DisplayName   string
	OS            string
	AllowedRoot   string
	IdentityState string
	Archived      bool
	Endpoints     []EndpointSection
	Capability    *CapabilitySection
	SelfReport    *CapabilitySection
}

// BindingInput is the checkout the assignment would write into. `Archived` is
// the logical deletion of #88: an archived checkout is a deleted one, so it
// cannot be the worktree base of a new distribution.
type BindingInput struct {
	ID            string
	Revision      int64
	RepoID        string
	LogicalKey    string
	CanonicalPath string
	PathKey       string
	State         string
	ObservedHead  string
	ObservedDirty *bool
	ObservedAt    int64
	Archived      bool
}

// Build assembles the plan and the immutable snapshot behind it.
//
// Ordering follows §7.1: goal and acceptance items, the assignment, the
// confirmed bot role, the fixed material versions, then the activity around
// them. Every omitted input is listed; a required input that does not fit
// blocks instead of being truncated.
func Build(in Input) (Plan, Snapshot) {
	plan := Plan{
		TaskID:             in.Task.ID,
		TaskRevision:       in.Task.Revision,
		AssignmentID:       in.Assignment.ID,
		AssignmentRevision: in.Assignment.Revision,
		Baseline:           in.Baseline,
		AssembledAt:        in.Now,
	}

	plan.Task = TaskSection{
		TaskID:   in.Task.ID,
		Title:    in.Task.Title,
		Goal:     in.Task.Goal,
		State:    in.Task.State,
		Revision: in.Task.Revision,
	}
	requiredItems := 0
	for _, item := range in.Acceptance {
		plan.Task.Items = append(plan.Task.Items, AcceptanceSection{
			ItemID:             item.ItemID,
			Revision:           item.Revision,
			Text:               item.Text,
			Required:           item.Required,
			VerificationMethod: item.VerificationMethod,
			InputKind:          item.InputKind,
			RequiredRepos:      nonNil(item.RequiredRepos),
			RequiredMaterials:  nonNil(item.RequiredMaterials),
		})
		if item.Required {
			requiredItems++
		}
	}
	plan.Assignment = AssignmentSection{
		AssignmentID:     in.Assignment.ID,
		Revision:         in.Assignment.Revision,
		Required:         in.Assignment.Required,
		Goal:             in.Assignment.Goal,
		ExpectedDelivery: in.Assignment.ExpectedDelivery,
		ReviewState:      in.Assignment.ReviewState,
	}

	plan.Bot = BotSection{
		BotID:        in.Bot.ID,
		Name:         in.Bot.Name,
		Enabled:      in.Bot.Enabled,
		Role:         "",
		Scope:        []string{},
		AllowedTools: []string{},
	}
	if in.BotVersion != nil {
		plan.Bot.VersionID = in.BotVersion.ID
		plan.Bot.VersionNumber = in.BotVersion.Number
		plan.Bot.ContentDigest = in.BotVersion.ContentDigest
		plan.Bot.Role = in.BotVersion.Role
		plan.Bot.Scope = nonNil(in.BotVersion.Scope)
		plan.Bot.AllowedTools = nonNil(in.BotVersion.AllowedTools)
		plan.Bot.Conventions = in.BotVersion.Conventions
	}

	// --- task level blockers -------------------------------------------
	if why := taskNotStartable(in.Task.State); why != "" {
		plan.addBlocker(BlockerTaskNotStartable, "任务状态不允许启动新的分工", map[string]any{
			"task_state": in.Task.State, "reason": why,
		})
	}
	if requiredItems == 0 {
		plan.addBlocker(BlockerTaskNoAcceptance, "任务没有必需的验收项，无法作为完整验收单位执行", nil)
	}

	// --- bot level ------------------------------------------------------
	switch {
	case in.Bot.Archived:
		plan.addBlocker(BlockerBotArchived, "Bot 已归档，不能用于新的分发", map[string]any{"bot_id": in.Bot.ID})
	case !in.Bot.Enabled:
		plan.addBlocker(BlockerBotDisabled, "Bot 已停用，不能用于新的分发", map[string]any{"bot_id": in.Bot.ID})
	}
	if in.BotVersion == nil {
		plan.addBlocker(BlockerBotNoVersion, "Bot 还没有版本，无法装配上下文", map[string]any{"bot_id": in.Bot.ID})
	}

	// --- tool and cost source -------------------------------------------
	if in.BotVersion != nil {
		plan.Tool = buildTool(*in.BotVersion, in.Node)
		plan.CostSource = in.BotVersion.CostSource
		if plan.CostSource.Category == "" {
			plan.CostSource.Category = CostUnknown
		}
		if plan.CostSource.Category == CostUnknown || !plan.CostSource.Known {
			plan.CostSource.Known = false
			plan.CostSource.Category = CostUnknown
			plan.addWarning(WarningCostSourceUnknown,
				"费用来源未知；请确认由谁付费后再启动", map[string]any{"tool": plan.Tool.Name})
		}
		if !slices.Contains(in.BotVersion.AllowedTools, plan.Tool.Name) {
			plan.addBlocker(BlockerToolNotAllowed, "Bot 的允许工具列表不包含所选工具",
				map[string]any{"tool": plan.Tool.Name, "allowed_tools": nonNil(in.BotVersion.AllowedTools)})
		}
		if in.Node != nil && in.Binding != nil {
			switch plan.Tool.Availability {
			case ToolUnavailable:
				plan.addBlocker(BlockerToolUnavailable, "节点观测显示工具不可用", map[string]any{
					"tool": plan.Tool.Name, "source": plan.Tool.Source, "detail": plan.Tool.Detail,
				})
			case ToolUnverified:
				plan.addBlocker(BlockerToolUnverified, "工具可用性没有节点观测证据，不能按已确认处理", map[string]any{
					"tool": plan.Tool.Name, "source": plan.Tool.Source, "detail": plan.Tool.Detail,
				})
			}
		}
	}

	// --- node, binding, worktree ----------------------------------------
	plan.Node = buildNode(in.Node)
	plan.Binding = buildBinding(in.Binding, in.Node)
	plan.Worktree = buildWorktree(in)

	// Archived node and archived binding are logical deletions (#88): the rows
	// stay readable for the archive detail and the restore call, and nothing
	// else. Their other checks below still run, so the plan shows every
	// condition rather than only the first one.
	if in.Node != nil && in.Node.Archived {
		plan.addBlocker(BlockerNodeArchived, "节点已归档，不能用于新的分发",
			map[string]any{"node_id": in.Node.ID})
	}
	if in.Binding != nil && in.Binding.Archived {
		plan.addBlocker(BlockerBindingArchived, "绑定已归档，不能用于新的分发",
			map[string]any{"binding_id": in.Binding.ID, "repo_id": in.Binding.RepoID})
	}
	if plan.Worktree != nil {
		// The target worktree has to be inside the allowed root and outside the
		// main copy. Both are refusals rather than repairs: a worktree inside
		// the main copy shows up in its own `git status`, which is exactly the
		// evidence that the main copy was left alone.
		if !plan.Worktree.InsideRoot {
			plan.addBlocker(BlockerWorktreeOutOfBounds,
				"目标工作树不在节点允许的根目录内",
				map[string]any{
					"path_template": plan.Worktree.PathTemplate,
					"allowed_root":  allowedRootOf(in.Node),
				})
		}
		if !plan.Worktree.OutsideMain {
			plan.addBlocker(BlockerWorktreeOverlapsMain,
				"目标工作树与主副本重叠，无法用主副本自己的状态证明它没有被改动",
				map[string]any{
					"path_template": plan.Worktree.PathTemplate,
					"repo_root":     plan.Worktree.RepoRoot,
				})
		}
	}

	needsCode := assignmentNeedsCode(in.Acceptance)
	if in.Binding == nil {
		if needsCode {
			plan.addBlocker(BlockerBindingRequired,
				"代码执行的分工必须有本节点的仓库绑定", map[string]any{"assignment_id": in.Assignment.ID})
		}
	} else if in.Node != nil {
		if in.Binding.State != "confirmed" {
			plan.addBlocker(BlockerBindingUnconfirmed,
				"绑定还没有经过人工确认，不能按其路径准备现场",
				map[string]any{"binding_id": in.Binding.ID})
		}
		if !plan.Binding.InsideRoot {
			plan.addBlocker(BlockerBindingOutOfBounds,
				"绑定路径不在节点允许的根目录内",
				map[string]any{
					"binding_path": in.Binding.CanonicalPath,
					"allowed_root": in.Node.AllowedRoot,
				})
		}
		if in.Node.IdentityState != "confirmed" || in.Node.Capability == nil {
			plan.addBlocker(BlockerNodeIdentityUnknown,
				"节点身份没有可信观测证据，相关操作暂停",
				map[string]any{"node_id": in.Node.ID, "identity_state": in.Node.IdentityState})
		}
		if in.Node.Capability != nil && in.Node.Capability.Decision == "rejected" {
			plan.addBlocker(BlockerCapabilityRejected,
				"节点握手的代际或必需方法不满足首站要求",
				map[string]any{
					"snapshot_id": in.Node.Capability.SnapshotID,
					"missing":     in.Node.Capability.Missing,
				})
		}
		if in.Node.Capability != nil && in.Node.Capability.Decision == "degraded" {
			plan.addWarning(WarningCapabilityDegraded, "节点能力存在已记录的降级项",
				map[string]any{"degradations": in.Node.Capability.Degradations})
		}
	}

	// --- baseline --------------------------------------------------------
	if needsCode || in.Baseline.Algorithm != "" || in.Baseline.Value != "" {
		if !in.Baseline.Valid() {
			plan.addBlocker(BlockerBaselineInvalid,
				"基线必须是完整的提交对象 ID（SHA-1 40 位或 SHA-256 64 位）", nil)
		}
	}

	// --- resources shared by every entry point of the node ---------------
	plan.Resource = buildResource(in, plan.Binding, plan.Worktree)

	// --- prerequisites ---------------------------------------------------
	for _, pre := range in.Prerequisites {
		plan.Prerequisites = append(plan.Prerequisites, PrerequisiteSection{
			Kind:               pre.Kind,
			Satisfied:          pre.Satisfied,
			Evidence:           pre.Evidence,
			Reason:             pre.Reason,
			UpstreamAssignment: pre.UpstreamAssignmentID,
			DeliveryID:         pre.DeliveryID,
			RequiredOID:        pre.RequiredOID,
			TargetNodeID:       pre.TargetNodeID,
			Source:             pre.Source,
		})
		if !pre.Satisfied {
			plan.addBlocker(BlockerPrerequisiteUnmet, "分工的前置条件尚未满足",
				map[string]any{
					"kind": pre.Kind, "upstream_assignment_id": pre.UpstreamAssignmentID,
					"delivery_id": pre.DeliveryID, "required_oid": pre.RequiredOID,
					"target_node_id": pre.TargetNodeID, "reason": pre.Reason,
				})
		}
	}
	if len(in.Cycle) > 0 {
		plan.addBlocker(BlockerDependencyCycle, "分工之间存在循环依赖，无法确定启动顺序",
			map[string]any{"cycle": in.Cycle})
	}

	// --- materials, budget and omissions ---------------------------------
	budgetConfig := BudgetConfig{}
	if in.BotVersion != nil {
		budgetConfig = in.BotVersion.Budget
	}
	var rendered []byte
	plan.Materials, plan.Sensitive, plan.Omissions, plan.Budget, rendered =
		assembleMaterials(in, &plan, budgetConfig)

	// --- activity --------------------------------------------------------
	plan.Activity = in.Activity
	if len(in.Activity) > 0 {
		plan.addWarning(WarningSameRepoActivity, "同一仓库还有其它分工，共享端口、数据库等资源需要自行协调",
			map[string]any{"assignments": activityIDs(in.Activity)})
	}

	// --- verdict ---------------------------------------------------------
	plan.Verdict = VerdictReady
	if len(plan.Blockers) > 0 {
		plan.Verdict = VerdictBlocked
	}
	plan.RenderedBytes = int64(len(rendered))
	sum := sha256.Sum256(rendered)
	plan.RenderedDigest = hex.EncodeToString(sum[:])

	plan.Confirmation = Confirmation{
		Required:     true,
		AutoDispatch: false,
		Items:        confirmationItems(plan),
		Note:         "预检只描述观测时刻；用户确认后才会请求启动，本服务不会自动派发",
	}

	snapshot := buildSnapshot(in, plan)
	// The rendered document itself is handed back with the snapshot: the
	// caller stores exactly these bytes, so the archived context is what the
	// digest names instead of a restatement of it.
	snapshot.Rendered = rendered
	plan.ConfigDigest = digestOf(snapshot.ConfigJSON)
	plan.ManifestDigest = digestOf(snapshot.ManifestJSON)
	return plan, snapshot
}

// buildTool decides the tool section. Only a node observation of the tool
// counts as `available`.
func buildTool(v BotVersionInput, node *NodeInput) Tool {
	tool := Tool{Name: v.Tool.Name, Mode: v.Tool.Mode, Availability: ToolUnverified, Source: SourceNone}
	if node != nil && node.Capability != nil {
		for _, obs := range node.Capability.Tools {
			if obs.Name != tool.Name {
				continue
			}
			tool.Source = SourceNodeObserved
			tool.Version = obs.Version
			if obs.Available {
				tool.Availability = ToolAvailable
			} else {
				tool.Availability = ToolUnavailable
				tool.Detail = obs.Detail
			}
			break
		}
		if tool.Source == SourceNone {
			tool.Source = SourceNodeObserved
			tool.Detail = "节点观测没有报告这个工具"
			tool.Availability = ToolUnavailable
		}
		if tool.Version == "" {
			return tool
		}
		return tool
	}
	if node != nil && node.SelfReport != nil {
		// A client report is kept for the record and shown as the source, but
		// it leaves availability unverified: it proves nothing (§5.5).
		for _, obs := range node.SelfReport.Tools {
			if obs.Name != tool.Name {
				continue
			}
			tool.Source = SourceClientReport
			tool.Version = obs.Version
			tool.Detail = "只有客户端自报，未取得节点观测"
			break
		}
		if tool.Source == SourceNone {
			tool.Source = SourceClientReport
			tool.Detail = "客户端自报未提及这个工具"
		}
	}
	return tool
}

func buildNode(node *NodeInput) *NodeSection {
	if node == nil {
		return nil
	}
	sec := &NodeSection{
		NodeID:        node.ID,
		DisplayName:   node.DisplayName,
		OS:            node.OS,
		AllowedRoot:   node.AllowedRoot,
		IdentityState: node.IdentityState,
		Trusted:       node.IdentityState == "confirmed" && node.Capability != nil,
		Endpoints:     node.Endpoints,
		Capability:    node.Capability,
		SelfReport:    node.SelfReport,
	}
	if sec.Endpoints == nil {
		sec.Endpoints = []EndpointSection{}
	}
	return sec
}

func buildBinding(binding *BindingInput, node *NodeInput) *BindingSection {
	if binding == nil {
		return nil
	}
	sec := &BindingSection{
		BindingID:     binding.ID,
		Revision:      binding.Revision,
		RepoID:        binding.RepoID,
		LogicalKey:    binding.LogicalKey,
		CanonicalPath: binding.CanonicalPath,
		PathKey:       binding.PathKey,
		State:         binding.State,
		ObservedHead:  binding.ObservedHead,
		ObservedDirty: binding.ObservedDirty,
		ObservedAt:    binding.ObservedAt,
		InsideRoot:    true,
	}
	if node != nil {
		sec.InsideRoot = Within(node.AllowedRoot, binding.CanonicalPath, node.OS)
	}
	return sec
}

// buildWorktree shows where the run's own checkout would live. The run scoped
// segment is resolved at dispatch, so the plan shows a template rather than a
// path that does not exist yet.
//
// The template sits under the node's allowed root and outside the main copy.
// Both conditions are structural, not cosmetic: a directory inside the main copy
// appears in its own `git status`, so the main copy could no longer be read as
// untouched without filtering out the service's own entries; and a directory
// outside the allowed root is not the node's to write.
func buildWorktree(in Input) *WorktreeSection {
	if in.Binding == nil || in.Node == nil {
		return nil
	}
	root := strings.TrimSuffix(in.Node.AllowedRoot, "/")
	template := root + "/" + gitops.WorktreeContainer + "/worktrees/{run_id}"
	return &WorktreeSection{
		RepoRoot:       in.Binding.CanonicalPath,
		PathTemplate:   template,
		BranchTemplate: fmt.Sprintf("task/%s/%s/{run_id}", shortID(in.Task.ID), shortID(in.Assignment.ID)),
		InsideRoot:     Within(in.Node.AllowedRoot, template, in.Node.OS),
		OutsideMain:    !Overlaps(in.Binding.CanonicalPath, template, in.Node.OS),
		PathKeyPrefix:  Key(template, in.Node.OS),
		BaselineOID:    in.Baseline.Value,
		BaselineAlgo:   in.Baseline.Algorithm,
		Note:           "目标工作树在派发时按稳定 Run ID 创建；预检不创建任何目录",
	}
}

func buildResource(in Input, binding *BindingSection, worktree *WorktreeSection) ResourceSection {
	res := ResourceSection{
		Endpoints:     []string{},
		OccupiedPaths: in.OccupiedPaths,
		BotSlots: BotSlots{
			MaxConcurrency: in.Bot.MaxConcurrency,
			Note:           "本版本尚无 Run，活动名额未统计；占用计算在派发工单落地",
		},
	}
	if res.OccupiedPaths == nil {
		res.OccupiedPaths = []PathRow{}
	}
	if in.Node != nil {
		res.NodeID = in.Node.ID
		for _, e := range in.Node.Endpoints {
			res.Endpoints = append(res.Endpoints, e.ConnectionRef)
		}
	}
	// The planned worktree must not sit inside a path that another binding of
	// the same node already occupies.
	if worktree != nil && in.Node != nil {
		for _, occupied := range in.OccupiedPaths {
			if binding != nil && occupied.BindingID == binding.BindingID {
				continue
			}
			if Within(occupied.CanonicalPath, worktree.PathTemplate, in.Node.OS) ||
				Within(worktree.PathTemplate, occupied.CanonicalPath, in.Node.OS) {
				res.PathConflict = true
			}
		}
	}
	return res
}

// assembleMaterials renders the material section inside the budget. It returns
// the plain materials, the sensitive ones, the omissions, the budget report and
// the rendered document.
func assembleMaterials(in Input, plan *Plan, cfg BudgetConfig) (
	[]MaterialSection, []MaterialSection, []Omission, Budget, []byte,
) {
	budget := Budget{
		InputLimitBytes:     cfg.InputLimitBytes,
		ReservedOutputBytes: cfg.ReservedOutputBytes,
		ReservedSystemBytes: cfg.ReservedSystemBytes,
	}
	budget.AvailableInputBytes = cfg.InputLimitBytes - cfg.ReservedOutputBytes - cfg.ReservedSystemBytes
	if budget.AvailableInputBytes < 0 {
		budget.AvailableInputBytes = 0
	}

	fixed := renderFixed(*plan, in)
	doc := fixed
	used := int64(len(doc))

	materials := make([]MaterialSection, 0, len(in.Materials))
	sensitive := make([]MaterialSection, 0)
	omissions := make([]Omission, 0)
	visible := make([]int, 0, len(in.Materials))

	ordered := slices.Clone(in.Materials)
	slices.SortStableFunc(ordered, func(a, b MaterialInput) int {
		switch {
		case a.Ordinal < b.Ordinal:
			return -1
		case a.Ordinal > b.Ordinal:
			return 1
		default:
			return strings.Compare(a.MaterialID, b.MaterialID)
		}
	})

	for _, m := range ordered {
		sec := MaterialSection{
			MaterialID:    m.MaterialID,
			Name:          m.Name,
			Revision:      m.Revision,
			SourceRef:     m.SourceRef,
			ContentDigest: m.ContentDigest,
			ByteSize:      m.ByteSize,
			Required:      m.Required,
			Sensitivity:   m.Sensitivity,
			Authorized:    m.Authorized,
			Ordinal:       m.Ordinal,
		}
		// Track how far the inputs that could not be rendered exceed the
		// budget, so a blocked plan can say by how much.
		overBy := func(size int64) {
			if shortfall := size - (budget.AvailableInputBytes - used); shortfall > budget.OverByBytes {
				budget.OverByBytes = shortfall
			}
		}
		if m.Archived {
			// An archived material is a deleted one (#88). Its body is never
			// rendered, whatever the caller handed in: bytes that arrived for
			// a deleted material are dropped here, so the document cannot
			// carry them and the next distribution cannot be derived from it.
			m.Content = nil
			m.ContentErr = ""
			sec.OmissionReason = OmitArchived
			omissions = append(omissions, Omission{
				MaterialID: m.MaterialID, Name: m.Name, Revision: m.Revision,
				Required: m.Required, Reason: OmitArchived, ByteSize: m.ByteSize,
				Impact: "材料已归档，内容未读入上下文",
			})
			plan.addBlocker(BlockerMaterialArchived, "材料已归档，不能用于新的分发",
				map[string]any{
					"material_id": m.MaterialID, "revision": m.Revision,
					"name": m.Name, "required": m.Required,
				})
			materials = append(materials, sec)
			if m.Sensitivity == "sensitive" {
				sensitive = append(sensitive, sec)
			}
			continue
		}
		if !m.Authorized {
			// Authorisation is the gate, and it is structural: the flag is
			// read, no body is compared with anything. Bytes that reached this
			// input without an authorisation are dropped here, so the renderer
			// cannot put them in the document either, and the omission and the
			// blocker say so.
			m.Content = nil
			m.ContentErr = ""
			sec.OmissionReason = OmitUnauthorized
			code, message, impact := BlockerMaterialNotAuthorized,
				"材料未获授权读入，内容未进入上下文", "材料未获授权，内容未读入上下文"
			if m.Sensitivity == "sensitive" {
				code, message, impact = BlockerSensitiveMaterial,
					"敏感材料需要用户明确授权才能读入", "敏感材料未获授权，内容未读入上下文"
			}
			omissions = append(omissions, Omission{
				MaterialID: m.MaterialID, Name: m.Name, Revision: m.Revision,
				Required: m.Required, Reason: OmitUnauthorized, ByteSize: m.ByteSize,
				Impact: impact,
			})
			plan.addBlocker(code, message,
				map[string]any{
					"material_id": m.MaterialID, "revision": m.Revision,
					"name": m.Name, "required": m.Required,
				})
			materials = append(materials, sec)
			if m.Sensitivity == "sensitive" {
				sensitive = append(sensitive, sec)
			}
			continue
		}
		if len(m.Content) == 0 && m.ByteSize > 0 || m.ContentErr != "" {
			sec.OmissionReason = OmitNoContent
			omissions = append(omissions, Omission{
				MaterialID: m.MaterialID, Name: m.Name, Revision: m.Revision,
				Required: m.Required, Reason: OmitNoContent, ByteSize: m.ByteSize,
				Impact: "材料内容不可读取，无法装配",
			})
			plan.addBlocker(BlockerMaterialUnreadable, "材料内容不可读取，无法装配上下文",
				map[string]any{"material_id": m.MaterialID, "revision": m.Revision, "error": m.ContentErr})
			materials = append(materials, sec)
			if m.Sensitivity == "sensitive" {
				sensitive = append(sensitive, sec)
			}
			continue
		}

		body := renderMaterial(sec, m.Content)
		size := int64(len(body))
		if used+size <= budget.AvailableInputBytes {
			doc = append(doc, body...)
			used += size
			sec.Included = true
			sec.RenderedBytes = size
		} else {
			overBy(size)
			sec.OmissionReason = OmitBudget
			omissions = append(omissions, Omission{
				MaterialID: m.MaterialID, Name: m.Name, Revision: m.Revision,
				Required: m.Required, Reason: OmitBudget, ByteSize: m.ByteSize,
				Impact: "超出上下文预算，未渲染",
			})
			if m.Required {
				// A required input is never truncated silently: it blocks and
				// asks the user to shorten the material or raise the budget.
				plan.addBlocker(BlockerRequiredOverBudget,
					"必需材料放不进预算，需要精简材料或调整预算后再预检",
					map[string]any{
						"material_id": m.MaterialID, "revision": m.Revision,
						"required_bytes": size, "remaining_bytes": budget.AvailableInputBytes - used,
					})
			} else {
				plan.addWarning(WarningOptionalOmitted, "可选材料超出预算，已列入省略清单",
					map[string]any{"material_id": m.MaterialID, "revision": m.Revision})
			}
		}
		materials = append(materials, sec)
		if m.Sensitivity == "sensitive" {
			sensitive = append(sensitive, sec)
		}
	}
	_ = visible

	budget.RenderedBytes = used
	budget.RemainingBytes = budget.AvailableInputBytes - used
	if budget.RemainingBytes < 0 {
		if shortfall := -budget.RemainingBytes; shortfall > budget.OverByBytes {
			budget.OverByBytes = shortfall
		}
		budget.RemainingBytes = 0
	}
	return materials, sensitive, omissions, budget, doc
}

// renderFixed renders the sections that are always present. Their size counts
// against the budget before any material body.
func renderFixed(plan Plan, in Input) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# task\nid: %s\nrevision: %d\ntitle: %s\ngoal: %s\n\n",
		plan.Task.TaskID, plan.Task.Revision, oneLine(plan.Task.Title), plan.Task.Goal)
	b.WriteString("# acceptance\n")
	for _, item := range plan.Task.Items {
		fmt.Fprintf(&b, "- [%s] %s (method=%s kind=%s rev=%d",
			requiredMark(item.Required), oneLine(item.Text), item.VerificationMethod, item.InputKind, item.Revision)
		if len(item.RequiredRepos) > 0 {
			fmt.Fprintf(&b, " repos=%s", strings.Join(item.RequiredRepos, ","))
		}
		if len(item.RequiredMaterials) > 0 {
			fmt.Fprintf(&b, " materials=%s", strings.Join(item.RequiredMaterials, ","))
		}
		b.WriteString(")\n")
	}
	fmt.Fprintf(&b, "\n# assignment\nid: %s\nrevision: %d\nrequired: %t\ngoal: %s\nexpected_delivery: %s\n\n",
		plan.Assignment.AssignmentID, plan.Assignment.Revision, plan.Assignment.Required,
		plan.Assignment.Goal, plan.Assignment.ExpectedDelivery)
	fmt.Fprintf(&b, "# bot\nid: %s\nname: %s\nrole: %s\nscope: %s\nallowed_tools: %s\n",
		plan.Bot.BotID, plan.Bot.Name, plan.Bot.Role,
		strings.Join(plan.Bot.Scope, ","), strings.Join(plan.Bot.AllowedTools, ","))
	// #105: Soul（原「约定」/conventions）渲染成独立的 `# soul` 段落，按原样输出
	// 多行内容（保留 Markdown 的换行，只裁掉首尾空白）；没有 Soul 时整段省略，
	// 其余章节的结构与不带 Soul 的文档保持字节一致。
	if soul := strings.TrimSpace(strings.ReplaceAll(plan.Bot.Conventions, "\r\n", "\n")); soul != "" {
		fmt.Fprintf(&b, "\n# soul\n%s\n", soul)
	}
	fmt.Fprintf(&b, "\n# tool\nname: %s\nmode: %s\navailability: %s\nsource: %s\n",
		plan.Tool.Name, plan.Tool.Mode, plan.Tool.Availability, plan.Tool.Source)
	fmt.Fprintf(&b, "\n# cost_source\ncategory: %s\nknown: %t\n", plan.CostSource.Category, plan.CostSource.Known)
	if plan.Baseline.Valid() {
		fmt.Fprintf(&b, "\n# baseline\n%s\n", plan.Baseline.String())
	}
	if plan.Worktree != nil {
		fmt.Fprintf(&b, "\n# target_worktree\npath: %s\nbranch: %s\n", plan.Worktree.PathTemplate, plan.Worktree.BranchTemplate)
	}
	if plan.Node != nil {
		fmt.Fprintf(&b, "\n# node\nid: %s\nallowed_root: %s\nidentity: %s\n", plan.Node.NodeID, plan.Node.AllowedRoot, plan.Node.IdentityState)
	}
	if plan.Binding != nil {
		fmt.Fprintf(&b, "\n# binding\nrepo: %s\npath: %s\n", plan.Binding.LogicalKey, plan.Binding.CanonicalPath)
	}
	b.WriteString("\n# materials\n")
	for _, item := range plan.materialIndex(in) {
		fmt.Fprintf(&b, "- %s rev=%d digest=%s bytes=%d required=%t sensitivity=%s\n",
			item.name, item.revision, item.digest, item.bytes, item.required, item.sensitivity)
	}
	b.WriteString("\n")
	return []byte(b.String())
}

type materialIndexRow struct {
	name        string
	revision    int64
	digest      string
	bytes       int64
	required    bool
	sensitivity string
}

// materialIndex is the fixed list of material names and versions. The bodies
// come after it, inside the budget.
func (p Plan) materialIndex(in Input) []materialIndexRow {
	rows := make([]materialIndexRow, 0, len(in.Materials))
	ordered := slices.Clone(in.Materials)
	slices.SortStableFunc(ordered, func(a, b MaterialInput) int {
		switch {
		case a.Ordinal < b.Ordinal:
			return -1
		case a.Ordinal > b.Ordinal:
			return 1
		default:
			return strings.Compare(a.MaterialID, b.MaterialID)
		}
	})
	for _, m := range ordered {
		rows = append(rows, materialIndexRow{
			name: m.Name, revision: m.Revision, digest: m.ContentDigest,
			bytes: m.ByteSize, required: m.Required, sensitivity: m.Sensitivity,
		})
	}
	return rows
}

func renderMaterial(sec MaterialSection, content []byte) []byte {
	header := fmt.Sprintf("\n## material %s (rev %d, digest %s, sensitivity %s)\n",
		sec.Name, sec.Revision, sec.ContentDigest, sec.Sensitivity)
	return append([]byte(header), append(content, '\n')...)
}

func confirmationItems(plan Plan) []string {
	items := []string{"tool", "cost_source", "materials", "budget", "target_worktree"}
	if len(plan.Sensitive) > 0 {
		items = append(items, "sensitive_materials")
	}
	if len(plan.Prerequisites) > 0 {
		items = append(items, "prerequisites")
	}
	return items
}

func assignmentNeedsCode(items []AcceptanceInput) bool {
	for _, item := range items {
		if item.InputKind == "code" {
			return true
		}
	}
	return false
}

func taskNotStartable(state string) string {
	switch state {
	case "cancelled":
		return "任务已取消，禁止后续派发"
	case "archived":
		return "任务已归档"
	case "accepted":
		return "任务已验收，需显式重开后再推进"
	default:
		return ""
	}
}

// (plan *Plan) helpers

func (p *Plan) addBlocker(code, message string, details map[string]any) {
	p.Blockers = append(p.Blockers, Blocker{Code: code, Message: message, Details: details})
}

func (p *Plan) addWarning(code, message string, details map[string]any) {
	p.Warnings = append(p.Warnings, Warning{Code: code, Message: message, Details: details})
}

func requiredMark(required bool) string {
	if required {
		return "required"
	}
	return "optional"
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func nonNil(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func activityIDs(rows []ActivityRow) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.AssignmentID)
	}
	return out
}

// shortID keeps a readable piece of a uuid for path and branch templates.
func shortID(id string) string {
	if len(id) >= 8 {
		return id[:8]
	}
	return id
}

func digestOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// SnapshotJSON encodes a value deterministically for the snapshot columns.
func SnapshotJSON(v any) string {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// BudgetConfigJSON renders the budget of a version with its JSON field names,
// so a stored config and a stored snapshot describe it the same way.
