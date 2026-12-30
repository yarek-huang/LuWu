package preflight

import "time"

// Verdicts of a preflight. `blocked` means at least one blocker is recorded;
// neither value authorises a start. Only a user confirming the plan does, and
// the dispatch itself happens in a later ticket.
const (
	VerdictReady   = "ready"
	VerdictBlocked = "blocked"
)

// Observation sources. The whole preflight depends on never confusing what a
// node actually reported with what a person typed in (§5.5, §7.1).
const (
	// SourceNodeObserved is a fact obtained by talking to the node's runtime.
	SourceNodeObserved = "node_observed"
	// SourceClientReport is what a person or a browser claimed about the node.
	// It is stored and displayed, and it never proves anything.
	SourceClientReport = "client_report"
	// SourceNone means there is no observation at all.
	SourceNone = "none"
)

// Blocker codes. Each one names a specific reason the assignment cannot go
// ahead; an unmet condition blocks only the assignment it belongs to.
const (
	BlockerTaskNotStartable    = "TASK_NOT_STARTABLE"
	BlockerTaskNoAcceptance    = "TASK_HAS_NO_REQUIRED_ACCEPTANCE_ITEM"
	BlockerBotDisabled         = "BOT_DISABLED"
	BlockerBotArchived         = "BOT_ARCHIVED"
	BlockerBotNoVersion        = "BOT_HAS_NO_VERSION"
	BlockerToolNotAllowed      = "TOOL_NOT_ALLOWED_FOR_BOT"
	BlockerToolUnverified      = "TOOL_UNVERIFIED"
	BlockerToolUnavailable     = "TOOL_UNAVAILABLE"
	BlockerBindingRequired     = "BINDING_REQUIRED"
	BlockerBindingUnconfirmed  = "BINDING_NOT_CONFIRMED"
	BlockerBindingOutOfBounds  = "BINDING_PATH_OUT_OF_BOUNDS"
	// BlockerNodeArchived, BlockerBindingArchived and BlockerMaterialArchived
	// are the archived objects of #88: an archived object is a deleted object,
	// so it is never an input a new distribution is derived from, even when
	// the row itself is still readable and its remaining fields look fine.
	BlockerNodeArchived        = "NODE_ARCHIVED"
	BlockerBindingArchived     = "BINDING_ARCHIVED"
	BlockerMaterialArchived    = "MATERIAL_ARCHIVED"
	BlockerNodeIdentityUnknown = "NODE_IDENTITY_UNVERIFIED"
	BlockerCapabilityRejected  = "NODE_CAPABILITY_REJECTED"
	BlockerPathOccupied        = "WORKTREE_PATH_OCCUPIED"
	BlockerWorktreeOutOfBounds = "WORKTREE_PATH_OUT_OF_BOUNDS"
	// BlockerWorktreeOverlapsMain is the target worktree sharing any part of the
	// main copy. A directory inside the main copy shows up in its own status, so
	// the main copy could no longer be read as untouched.
	BlockerWorktreeOverlapsMain = "WORKTREE_OVERLAPS_MAIN_COPY"
	BlockerPrerequisiteUnmet    = "PREREQUISITE_UNSATISFIED"
	BlockerDependencyCycle      = "DEPENDENCY_CYCLE"
	BlockerSensitiveMaterial    = "SENSITIVE_MATERIAL_UNAUTHORIZED"
	// BlockerMaterialNotAuthorized is a material the caller may not read at
	// all. A sensitive material carries its own code; this one is the same
	// refusal for a material that is not marked sensitive but was still not
	// authorised, so the renderer never has a reason to include a body.
	BlockerMaterialNotAuthorized = "MATERIAL_NOT_AUTHORIZED"
	BlockerRequiredOverBudget    = "REQUIRED_INPUT_OVER_BUDGET"
	BlockerMaterialUnreadable    = "MATERIAL_CONTENT_UNREADABLE"
	BlockerBaselineInvalid       = "BASELINE_INVALID"
)

// Warning codes. A warning is displayed and recorded, it does not block.
const (
	WarningCostSourceUnknown  = "COST_SOURCE_UNKNOWN"
	WarningToolVersionUnknown = "TOOL_VERSION_UNKNOWN"
	WarningSameRepoActivity   = "SAME_REPO_ACTIVITY"
	WarningCapabilityDegraded = "NODE_CAPABILITY_DEGRADED"
	WarningOptionalOmitted    = "OPTIONAL_INPUT_OMITTED"
	WarningSelfReportIgnored  = "CLIENT_REPORT_NOT_PROOF"
)

// Blocker is one reason an assignment cannot proceed. `Details` carries the
// concrete object ids so a person can act on it.
type Blocker struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// Warning is a fact the user must see but which does not block.
type Warning struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// Omission is one input that was not rendered. Every omission is listed: a
// required input is never dropped silently, it blocks instead (§7.1).
type Omission struct {
	MaterialID string `json:"material_id"`
	Name       string `json:"name,omitempty"`
	Revision   int64  `json:"revision"`
	Required   bool   `json:"required"`
	Reason     string `json:"reason"`
	ByteSize   int64  `json:"byte_size"`
	Impact     string `json:"impact"`
}

// Omission reasons.
const (
	OmitBudget       = "budget"
	OmitUnauthorized = "sensitive_unauthorized"
	OmitNoContent    = "no_content"
	// OmitArchived is a material that is logically deleted: its body is never
	// read, so it can only be listed as omitted.
	OmitArchived = "archived"
)

// TaskSection is the goal and acceptance scope the work is judged by.
type TaskSection struct {
	TaskID   string              `json:"task_id"`
	Title    string              `json:"title"`
	Goal     string              `json:"goal"`
	State    string              `json:"state"`
	Revision int64               `json:"revision"`
	Items    []AcceptanceSection `json:"acceptance_items"`
}

// AcceptanceSection is one acceptance item revision with its required inputs.
type AcceptanceSection struct {
	ItemID             string   `json:"item_id"`
	Revision           int64    `json:"revision"`
	Text               string   `json:"text"`
	Required           bool     `json:"required"`
	VerificationMethod string   `json:"verification_method"`
	InputKind          string   `json:"input_kind"`
	RequiredRepos      []string `json:"required_repos"`
	RequiredMaterials  []string `json:"required_materials"`
}

// AssignmentSection is the piece of work being prepared.
type AssignmentSection struct {
	AssignmentID     string `json:"assignment_id"`
	Revision         int64  `json:"revision"`
	Required         bool   `json:"required"`
	Goal             string `json:"goal"`
	ExpectedDelivery string `json:"expected_delivery"`
	ReviewState      string `json:"review_state"`
}

// BotSection is the frozen bot version this plan was assembled from.
type BotSection struct {
	BotID         string   `json:"bot_id"`
	Name          string   `json:"name"`
	VersionID     string   `json:"version_id"`
	VersionNumber int64    `json:"version_number"`
	ContentDigest string   `json:"content_digest"`
	Enabled       bool     `json:"enabled"`
	Role          string   `json:"role"`
	Scope         []string `json:"scope"`
	AllowedTools  []string `json:"allowed_tools"`
	Conventions   string   `json:"conventions,omitempty"`
}

// Tool is the actual coding program of the plan. `Availability` is only ever
// `available` when the node itself reported the tool; a client report leaves it
// unverified and the preflight blocks rather than switching tools silently.
type Tool struct {
	Name         string `json:"name"`
	Mode         string `json:"mode"`
	Version      string `json:"version"`
	Availability string `json:"availability"`
	Source       string `json:"source"`
	Detail       string `json:"detail,omitempty"`
}

// Tool availability values.
const (
	ToolAvailable   = "available"
	ToolUnavailable = "unavailable"
	ToolUnverified  = "unverified"
)

// CostSource is who pays for the run. An unknown category is shown as unknown
// and is never guessed from the tool name.
type CostSource struct {
	Category string `json:"category"`
	Known    bool   `json:"known"`
	Note     string `json:"note,omitempty"`
}

// Cost source categories.
const (
	CostSubscription = "subscription"
	CostAPIKey       = "api_key"
	CostLocal        = "local"
	CostUnknown      = "unknown"
)

// MaterialSection is one material of the assembled context. Sensitive material
// content is never copied into the plan; only its digest, size and the
// authorisation state are shown.
type MaterialSection struct {
	MaterialID     string `json:"material_id"`
	Name           string `json:"name"`
	Revision       int64  `json:"revision"`
	SourceRef      string `json:"source_ref"`
	ContentDigest  string `json:"content_digest"`
	ByteSize       int64  `json:"byte_size"`
	RenderedBytes  int64  `json:"rendered_bytes"`
	Required       bool   `json:"required"`
	Sensitivity    string `json:"sensitivity"`
	Authorized     bool   `json:"authorized"`
	Included       bool   `json:"included"`
	OmissionReason string `json:"omission_reason,omitempty"`
	Ordinal        int    `json:"ordinal"`
}

// Budget is the pre-rendered input allowance. Reserved output and system
// margins come out of the tool limit, so a required input that no longer fits
// is visible as `over_by_bytes`.
type Budget struct {
	InputLimitBytes     int64 `json:"input_limit_bytes"`
	ReservedOutputBytes int64 `json:"reserved_output_bytes"`
	ReservedSystemBytes int64 `json:"reserved_system_bytes"`
	AvailableInputBytes int64 `json:"available_input_bytes"`
	RenderedBytes       int64 `json:"rendered_bytes"`
	RemainingBytes      int64 `json:"remaining_bytes"`
	OverByBytes         int64 `json:"over_by_bytes"`
}

// PrerequisiteSection is one start requirement with the evidence that
// satisfies it. Satisfied prerequisites are a reminder, not a start
// authorisation.
type PrerequisiteSection struct {
	Kind               string `json:"kind"`
	Satisfied          bool   `json:"satisfied"`
	Evidence           string `json:"evidence,omitempty"`
	Reason             string `json:"reason"`
	UpstreamAssignment string `json:"upstream_assignment_id,omitempty"`
	DeliveryID         string `json:"delivery_id,omitempty"`
	RequiredOID        string `json:"required_oid,omitempty"`
	TargetNodeID       string `json:"target_node_id,omitempty"`
	// Source records where satisfiability came from: an observation of the
	// node, or nothing at all when the prerequisite is unmet.
	Source string `json:"source"`
}

// EndpointSection is one entry point of the node. Several entry points belong
// to the same node and share its path protection and resource checks.
type EndpointSection struct {
	EndpointID          string `json:"endpoint_id"`
	ConnectionRef       string `json:"connection_ref"`
	State               string `json:"state"`
	VerifiedAt          int64  `json:"verified_at,omitempty"`
	IdentityEvidenceRef string `json:"identity_evidence_ref,omitempty"`
}

// ToolObservation is one coding program a node reported or a client claimed.
type ToolObservation struct {
	Name      string `json:"name"`
	Version   string `json:"version"`
	Available bool   `json:"available"`
	Detail    string `json:"detail,omitempty"`
}

// CapabilitySection is the observation backing the node section.
type CapabilitySection struct {
	SnapshotID         string            `json:"snapshot_id"`
	Source             string            `json:"source"`
	Trusted            bool              `json:"trusted"`
	ConnectionRef      string            `json:"connection_ref"`
	RuntimeInstanceRef string            `json:"runtime_instance_ref,omitempty"`
	Generation         int64             `json:"generation"`
	Version            string            `json:"version"`
	Decision           string            `json:"decision"`
	SchemaDigest       string            `json:"schema_digest,omitempty"`
	SchemaMatches      bool              `json:"schema_matches"`
	Missing            []string          `json:"missing"`
	Degradations       []string          `json:"degradations"`
	Tools              []ToolObservation `json:"tools"`
	ObservedAt         int64             `json:"observed_at"`
	ReportedBy         string            `json:"reported_by,omitempty"`
	Note               string            `json:"note,omitempty"`
}

// NodeSection is the node the work would run on, with every entry point and
// the identity state observed for it.
type NodeSection struct {
	NodeID        string             `json:"node_id"`
	DisplayName   string             `json:"display_name"`
	OS            string             `json:"os"`
	AllowedRoot   string             `json:"allowed_root"`
	IdentityState string             `json:"identity_state"`
	Trusted       bool               `json:"identity_trusted"`
	Endpoints     []EndpointSection  `json:"endpoints"`
	Capability    *CapabilitySection `json:"capability"`
	SelfReport    *CapabilitySection `json:"latest_self_report"`
}

// BindingSection is the logical repository checkout on that node.
type BindingSection struct {
	BindingID     string `json:"binding_id"`
	Revision      int64  `json:"revision"`
	RepoID        string `json:"repo_id"`
	LogicalKey    string `json:"logical_key"`
	CanonicalPath string `json:"canonical_path"`
	PathKey       string `json:"path_key"`
	State         string `json:"state"`
	InsideRoot    bool   `json:"inside_allowed_root"`
	ObservedHead  string `json:"observed_head,omitempty"`
	ObservedDirty *bool  `json:"observed_dirty,omitempty"`
	ObservedAt    int64  `json:"observed_at,omitempty"`
}

// WorktreeSection shows where the run's own checkout would be created. The
// run scoped segment is resolved at dispatch, so the plan shows a template.
type WorktreeSection struct {
	RepoRoot       string `json:"repo_root"`
	PathTemplate   string `json:"path_template"`
	BranchTemplate string `json:"branch_template"`
	InsideRoot     bool   `json:"inside_allowed_root"`
	// OutsideMain 为假表示目标工作树与主副本重叠：它在主副本里面，或主副本在它
	// 里面。两种情况下主副本的 status 都无法再自证没有被改动，因此不能派发。
	OutsideMain   bool   `json:"outside_main_copy"`
	PathKeyPrefix string `json:"path_key_prefix"`
	BaselineOID   string `json:"baseline_oid"`
	BaselineAlgo  string `json:"baseline_algorithm"`
	Note          string `json:"note,omitempty"`
}

// ActivityRow is another assignment working on the same repository or node.
// It is shown, never merged and never blocking (§5 "展示同仓活动").
type ActivityRow struct {
	AssignmentID string `json:"assignment_id"`
	BotID        string `json:"bot_id"`
	RepoID       string `json:"repo_id"`
	NodeID       string `json:"node_id,omitempty"`
	BindingPath  string `json:"binding_path,omitempty"`
	Note         string `json:"note,omitempty"`
}

// ResourceSection is the occupancy that is shared by every entry point of the
// same node: bound paths, other assignments on that repository, and the bot's
// local dispatch slots.
type ResourceSection struct {
	NodeID        string    `json:"node_id,omitempty"`
	Endpoints     []string  `json:"entry_points"`
	OccupiedPaths []PathRow `json:"occupied_paths"`
	PathConflict  bool      `json:"path_conflict"`
	BotSlots      BotSlots  `json:"bot_slots"`
}

// PathRow is one path already bound on the node.
type PathRow struct {
	BindingID     string `json:"binding_id"`
	RepoID        string `json:"repo_id"`
	CanonicalPath string `json:"canonical_path"`
	PathKey       string `json:"path_key"`
}

// BotSlots is the bot's local dispatch allowance. This build has no runs yet,
// so the active count is left null instead of claiming zero.
type BotSlots struct {
	MaxConcurrency int    `json:"max_concurrency"`
	Active         *int   `json:"active"`
	Available      *int   `json:"available"`
	Note           string `json:"note,omitempty"`
}

// Confirmation is what the user is being asked to confirm. It always says that
// nothing is dispatched automatically.
type Confirmation struct {
	Required     bool     `json:"required"`
	AutoDispatch bool     `json:"auto_dispatch"`
	Items        []string `json:"items"`
	PlanDigest   string   `json:"plan_digest"`
	ExpiresAt    int64    `json:"expires_at"`
	Note         string   `json:"note"`
}

// Plan is the whole preview document. It is stored verbatim with the
// preflight, so a later change to a bot, a material or the node cannot rewrite
// what the user saw.
//
// `PreflightID` and `ExpiresAt` are the only fields outside the digest: they
// change on every re-run of the same content.
type Plan struct {
	PreflightID string `json:"preflight_id,omitempty"`
	ExpiresAt   int64  `json:"expires_at,omitempty"`

	TaskID             string `json:"task_id"`
	TaskRevision       int64  `json:"task_revision"`
	AssignmentID       string `json:"assignment_id"`
	AssignmentRevision int64  `json:"assignment_revision"`

	// Assembly order (§7.1): task and acceptance items, the assignment, the
	// confirmed bot role, the fixed material versions, then activity.
	Task          TaskSection           `json:"task"`
	Assignment    AssignmentSection     `json:"assignment"`
	Bot           BotSection            `json:"bot"`
	Materials     []MaterialSection     `json:"materials"`
	Sensitive     []MaterialSection     `json:"sensitive_materials"`
	Budget        Budget                `json:"budget"`
	Omissions     []Omission            `json:"omissions"`
	Tool          Tool                  `json:"tool"`
	CostSource    CostSource            `json:"cost_source"`
	Node          *NodeSection          `json:"node"`
	Binding       *BindingSection       `json:"binding"`
	Baseline      OID                   `json:"baseline"`
	Worktree      *WorktreeSection      `json:"target_worktree"`
	Prerequisites []PrerequisiteSection `json:"prerequisites"`
	Activity      []ActivityRow         `json:"same_repo_activity"`
	Resource      ResourceSection       `json:"resource"`
	Blockers      []Blocker             `json:"blockers"`
	Warnings      []Warning             `json:"warnings"`

	Verdict        string       `json:"verdict"`
	Confirmation   Confirmation `json:"confirmation"`
	RenderedDigest string       `json:"rendered_digest"`
	RenderedBytes  int64        `json:"rendered_bytes"`
	ConfigDigest   string       `json:"config_digest"`
	ManifestDigest string       `json:"manifest_digest"`
	AssembledAt    int64        `json:"assembled_at"`
}

// Ready reports whether the plan has no blockers.
func (p Plan) Ready() bool { return p.Verdict == VerdictReady }

// Snapshot is the immutable input set behind a plan: the fixed configuration,
// the manifest of material versions and the omissions.
type Snapshot struct {
	ID                 string
	ProjectID          string
	TaskID             string
	AssignmentID       string
	AssignmentRevision int64
	TaskRevision       int64
	BotID              string
	BotVersionID       string
	ConfigJSON         string
	ManifestJSON       string
	RenderedDigest     string
	RenderedBytes      int64
	BudgetJSON         string
	OmissionsJSON      string
	CreatedAt          int64
	Materials          []ContextMaterial
	// Rendered is the exact document `RenderedDigest` covers. It stays in
	// memory: the caller stores these bytes in the local blob store under
	// `RenderedBlobRef`, so a confirmed plan's input can be rebuilt byte for
	// byte and the stored context is the one the digest describes (§7.1).
	Rendered []byte
	// RenderedBlobRef is where `Rendered` lives in the content addressed blob
	// store. It is derived from the digest, so it never depends on a name, and
	// it is part of the manifest the plan digests.
	RenderedBlobRef string
}

// ContextMaterial is one row of the snapshot manifest.
type ContextMaterial struct {
	Ordinal          int
	SourceRef        string
	SourceRevision   int64
	MaterialID       string
	MaterialRevision int64
	ContentDigest    string
	BlobRef          string
	ByteSize         int64
	RenderedBytes    int64
	Required         bool
	Sensitivity      string
	Authorized       bool
	Included         bool
	OmissionReason   string
}

// Change is one difference between a stored plan and what would be assembled
// today. It is what turns "this preflight is stale" into something readable.
type Change struct {
	Field  string `json:"field"`
	Before string `json:"before"`
	After  string `json:"after"`
	Reason string `json:"reason"`
}

// Expiry is how long a preflight confirmation credential stays usable (§4.2
// "建议过期时间（初值 5 分钟）").
const Expiry = 5 * time.Minute
