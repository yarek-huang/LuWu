// 类型化 API 客户端：沿用 #14 已有的会话、Origin/CSRF、幂等键与统一错误信封，
// 不新造一套认证。前端只与本地控制服务通信，从不直接接触节点或运行时。

export type ApiError = {
  code: string;
  message: string;
  details?: Record<string, unknown>;
  retryable: boolean;
};

export class ApiFailure extends Error {
  readonly status: number;
  readonly error: ApiError;
  constructor(status: number, error: ApiError) {
    super(error.message);
    this.status = status;
    this.error = error;
  }
}

type Envelope<T> = {
  data: T;
  revision?: number;
  request_id: string;
  replayed?: boolean;
};

export type SessionInfo = {
  session_id: string;
  actor_id: string;
  csrf_token: string;
  expires_at: number;
  mode: string;
  read_only: boolean;
  /** 服务端是否启用了管理员登录口令；老桩数据未传时视为 false。 */
  password_enabled?: boolean;
};

/** 未登录时也能读到的登录方式摘要（GET /api/v1/session/methods）。 */
export type SessionMethods = {
  password_enabled: boolean;
  mode: string;
  read_only: boolean;
};

/** 实例健康报告（GET /api/v1/health）：不需要会话，也从不含凭据或业务数据。 */
export type HealthView = {
  status: string;
  mode: string;
  read_only: boolean;
  installation_id: string;
  schema_version: number;
  version: string;
  store_busy?: boolean;
  storage_fault?: boolean;
};

/** 退出恢复只读模式的结果（POST /api/v1/control/activation）。 */
export type InstallationActivationView = {
  installation_id: string;
  mode: string;
  read_only: boolean;
  activated_at: number;
};

export type FactView = {
  status: string;
  reason?: string;
  source?: string;
  incarnation?: string;
  observed_at?: number;
  stale: boolean;
};

export type FactsView = {
  connection: FactView;
  process: FactView;
  agent: FactView;
  delivery: FactView;
};

export type ControlView = {
  writable: boolean;
  connection_id?: string;
  control_epoch: number;
  expires_at?: number;
};

export type BlockView = {
  block_id: string;
  session_id: string;
  kind: string;
  occurrence: string;
  detail?: string;
  state: "open" | "read" | "resolved";
  occurrence_no: number;
  opened_at: number;
  read_at?: number;
  resolved_at?: number;
  resolved_by?: string;
  pending: boolean;
};

export type TerminalSessionView = {
  session_id: string;
  display_name: string;
  node_label?: string;
  node_trusted: boolean;
  isolated: boolean;
  interactive: boolean;
  cols: number;
  rows: number;
  facts: FactsView;
  control: ControlView;
  pending_blocks: number;
  blocks?: BlockView[];
  /** The execution this terminal is bound to, when it is bound to one. */
  binding?: TerminalBindingView;
};

/** A trusted binding of one terminal session to the execution it shows. */
export type TerminalBindingView = {
  session_id: string;
  run_id: string;
  assignment_id: string;
  task_id: string;
  node_id: string;
  process_address: string;
  bound_at: number;
};

export type InboxItem = {
  block: BlockView;
  session: {
    session_id: string;
    display_name: string;
    node_label?: string;
    facts: FactsView;
    control: ControlView;
    node_trusted: boolean;
    isolated: boolean;
    /**
     * The real ids of the execution the terminal is bound to. A session id is
     * never a task id: while a session is unbound these are absent and there is
     * no task to open.
     */
    run_id?: string;
    assignment_id?: string;
    task_id?: string;
  };
};

export type FactHistoryRecord = {
  id: number;
  kind: string;
  status: string;
  reason?: string;
  source: string;
  incarnation?: string;
  stale: boolean;
  observed_at: number;
  recorded_at: number;
  ignored_reason?: string;
};

export type ControlGrant = {
  session_id: string;
  connection_id: string;
  control_epoch: number;
  expires_at: number;
  previous_control_epoch?: number;
  note: string;
};

export type TaskView = {
  id: string;
  project_id: string;
  title: string;
  goal: string;
  state: string;
  revision: number;
  scope_revision?: number;
  acceptance_items: {
    item_id: string;
    stable_key: string;
    text: string;
    required: boolean;
    verification_method: string;
    revision?: number;
    input_kind?: string;
    required_repos?: string[];
    required_materials?: string[];
  }[];
  assignments: {
    id: string;
    bot_id: string;
    required: boolean;
    goal?: string;
    review_state?: string;
    binding_id?: string | null;
    expected_delivery?: string;
    revision?: number;
    /** 当前复核绑定的交付 ID；老服务端不返回时省略。 */
    current_delivery_id?: string | null;
  }[];
  /** 尚未确认结束的执行数（只读计数）；老服务端不返回时省略。 */
  active_run_count?: number;
  /** 归档时间（#80 生命周期）；未归档或老服务端不返回时省略。 */
  archived_at?: number | null;
  created_at?: number;
  updated_at?: number;
};

// --------------------------------------------------------------- 生命周期

/** 删除一个对象的实际结果：没有历史记录就直接删除，有历史记录就归档收起。 */
export type RemovalMode = "deleted" | "archived";

// --------------------------------------------------------------- 项目与仓库

/** 项目：名字、修订与归档时间都来自服务端，界面不改写。 */
export type ProjectView = {
  id: string;
  workspace_id: string;
  owner_actor_id: string;
  name: string;
  revision: number;
  created_at: number;
  updated_at: number;
  archived_at?: number | null;
};

/** 逻辑仓库的可信远端别名（#74）：同一个物理仓库可由来宾确认的多个远端地址指向。 */
export type RepositoryAliasView = {
  id: string;
  repo_id: string;
  project_id: string;
  trusted_remote: string;
  confirmed_by: string;
  confirmed_at: number;
};

export type RepositoryView = {
  id: string;
  project_id: string;
  logical_key: string;
  default_baseline?: string | null;
  /** 已登记的可信远端别名；老服务未返回时为空。 */
  aliases?: RepositoryAliasView[];
  revision: number;
  archived_at?: number | null;
  created_at: number;
  updated_at: number;
};

// ------------------------------------------------------------------- 节点

export type NodeEndpointView = {
  id: string;
  connection_ref: string;
  state: string;
  identity_evidence_ref?: string;
  verified_at?: number | null;
  revision: number;
};

export type NodeView = {
  id: string;
  workspace_id: string;
  display_name: string;
  identity_state: string;
  os: string;
  allowed_root: string;
  trusted_capability_snapshot_id?: string | null;
  revision: number;
  archived_at?: number | null;
  created_at: number;
  updated_at: number;
  endpoints: NodeEndpointView[];
};

export type ToolObservationView = {
  name: string;
  version: string;
  available: boolean;
  detail?: string;
};

/** 一次观测。`trusted` 只在节点自己上报观测时为真；客户端自报永远不可信。 */
export type CapabilityView = {
  id: string;
  node_id: string;
  source: string;
  trusted: boolean;
  connection_ref: string;
  connection_epoch: string;
  runtime_instance_ref?: string;
  generation: number;
  version: string;
  decision: string;
  result: string;
  schema_digest?: string;
  schema_matches: boolean;
  missing: string[];
  degradations: string[];
  tools: ToolObservationView[];
  /**
   * 本地认证检查（nodeagent inventory 的 auth：codex-login / codex-auth /
   * claude-auth / pi-auth，只报在不在、权限位对不对，不含凭据内容）。
   * 老服务端不返回时省略，界面按「未报告」呈现，不猜成已认证或未认证。
   */
  auth?: ToolAuthCheckView[];
  reported_by?: string | null;
  note?: string;
  observed_at: number;
  recorded_at: number;
};

/** 一条本地认证检查的观测：只说明有没有凭据 / 是否自报已登录，不含凭据内容。 */
export type ToolAuthCheckView = {
  name: string;
  present: boolean;
  detail?: string;
};

export type NodeCheckResult = {
  check: CapabilityView;
  trusted: boolean;
  identity_state: string;
  note?: string;
};

// --------------------------------------------------- 托管接入与分发（#60）

/**
 * 一个受管软件包的受管目录条目（GET /managed-nodes 的 packages 元素、以及
 * POST /managed-nodes/packages/fetch 的 package 字段）。
 *
 * `source` 区分来源：`manual` = 人工预置，`remote` = 经 HTTPS 拉取缓存；
 * 不可用的包两项都没有（服务端不写，界面也不补）。`available` 只有服务端明确给出
 * 布尔值时才呈现，缺字段就是「未报告」，不猜成可用或不可用。
 */
export type ManagedPackageView = {
  name: string;
  os?: string;
  arch?: string;
  version?: string;
  sha256?: string;
  path?: string;
  size?: number;
  available?: boolean;
  detail?: string;
  source?: string;
  source_url?: string;
  fetched_at?: number;
};

/** POST /managed-nodes/packages/fetch 的请求体：HTTPS 地址与期望摘要都必填。 */
export type ManagedPackageFetchInput = {
  name: string;
  arch: string;
  version: string;
  url: string;
  sha256: string;
};

/** 在线拉取受管包的回执：下载进受管目录后的包详情与来源。 */
export type ManagedPackageFetchResult = {
  package: ManagedPackageView;
  source_url: string;
  fetched_at: number;
  /** 服务端已有同一摘要的缓存文件，本次直接复用。 */
  reused: boolean;
};

/** 已托管节点的连接画像：字段原样来自服务端，界面不改写。 */
export type ManagedNodeProfileView = {
  node_id: string;
  host: string;
  port: number;
  user: string;
  credential_ref: string;
  host_key: string;
};

/** 一次装配 / 分发任务里的单步事实。 */
export type ProvisionStepView = {
  name: string;
  state: string;
  detail?: string;
};

/**
 * 装配与分发共用的任务。`kind` 是后端迁移定义里的任务种类
 * （node_provision / repo_distribution）；`type` 是老字段名，两者都按原样显示。
 *
 * `state` 与 `steps[].state` 都是服务端给的字面值
 * （queued / running / succeeded / failed / cancelled / unknown），界面只做展示映射，
 * 不认识或 unknown 就显示「状态未知」并给出核对路径，绝不推断成完成。
 */
export type ProvisionJobView = {
  id: string;
  node_id: string;
  state: string;
  steps: ProvisionStepView[];
  kind?: string;
  type?: string;
  error?: string | null;
  head?: string | null;
  dirty?: boolean | null;
  binding_id?: string | null;
  created_at?: number;
};

/**
 * GET /managed-nodes 的读模型。`enabled` 只有服务端明确给出 true 时才算启用：
 * 老服务没有这个接口或返回 false 时，页面保持纯手工登记的旧行为。
 *
 * `packages` 是去重后的包名清单（装配勾选用）；`package_details` 保留服务端给出的
 * 每一条目录项（含架构、版本、来源与是否可用），两者都来自同一次响应。
 */
export type ManagedNodesView = {
  enabled: boolean;
  profiles: ManagedNodeProfileView[];
  jobs: ProvisionJobView[];
  packages: string[];
  package_details?: ManagedPackageView[];
};

/** 首次扫描的结果：主机公钥与它的指纹，必须带外核对后才能继续。 */
export type ManagedNodeScanResult = {
  host_key: string;
  fingerprint: string;
};

/** 扫描入参：只带凭据引用，界面从不读取或发送密钥内容。 */
export type ManagedScanInput = {
  host: string;
  port: number;
  user: string;
  credential_ref: string;
};

export type NodeProvisionInput = ManagedScanInput & {
  host_key: string;
  packages: string[];
};

export type DistributionInput = {
  node_id: string;
  repo_id: string;
  path: string;
  remote: string;
  ref: string;
  credential_ref: string;
};

// ------------------------------------------- 托管凭据与 Git 主机信任（#75 #77 #78）

/** 中央服务托管目录里的一把 SSH 钥匙：界面只看公钥与指纹，从不接触私钥。 */
export type ManagedSSHKeyView = {
  name: string;
  public_key: string;
  fingerprint: string;
  authorized_keys_cmd: string;
  managed: boolean;
};

/** 托管目录里的一条 HTTPS 令牌引用：只带回引用名与用户名，令牌正文永不回显。 */
export type ManagedTokenView = {
  name: string;
  username: string;
};

export type ManagedCredentialsView = {
  enabled: boolean;
  keys: ManagedSSHKeyView[];
  tokens: ManagedTokenView[];
};

/** 一次 Git 主机公钥扫描的结果：必须带外核对指纹后才能加入 known_hosts。 */
export type GitHostScanResult = {
  host: string;
  port: number;
  host_key: string;
  fingerprint: string;
  already_trusted: boolean;
};

export type GitHostTrustInput = {
  host: string;
  port: number;
  host_key: string;
};

/** 已信任 Git 主机的一条 known_hosts 记录（#81）。 */
export type GitKnownHostEntryView = {
  pattern: string;
  host: string;
  port: number;
  algorithm: string;
  host_key: string;
  fingerprint: string;
  builtin: boolean;
};

/** GET /api/v1/git-known-hosts 的读模型：enabled 只有服务端明确给出 true 才启用。 */
export type GitKnownHostsView = {
  enabled: boolean;
  hosts: GitKnownHostEntryView[];
};

export type RemoteRefView = {
  name: string;
  kind: "branch" | "tag";
  oid: string;
};

export type RemoteRefsResult = {
  remote: string;
  refs: RemoteRefView[];
};

/** normalizeProvisionJob 只补齐类型，不改写服务端给出的状态与步骤。 */
export function normalizeProvisionJob(raw: ProvisionJobView): ProvisionJobView {
  const rawSteps = Array.isArray(raw?.steps) ? raw.steps : [];
  return {
    ...raw,
    id: raw?.id ?? "",
    node_id: raw?.node_id ?? "",
    state: raw?.state ?? "",
    steps: rawSteps.map((step) => ({
      name: step?.name ?? "",
      state: step?.state ?? "",
      ...(step?.detail === undefined ? {} : { detail: step.detail }),
    })),
  };
}

/** normalizePackages 把服务端给出的软件包项归一成去重后的名字列表。 */
export function normalizePackages(raw: unknown): string[] {
  if (!Array.isArray(raw)) return [];
  const out: string[] = [];
  for (const item of raw) {
    const name = typeof item === "string" ? item : packageField(item, ["name", "package", "id", "label"]);
    const trimmed = typeof name === "string" ? name.trim() : "";
    if (trimmed !== "" && !out.includes(trimmed)) out.push(trimmed);
  }
  return out;
}

function packageField(raw: unknown, keys: string[]): string {
  if (raw === null || typeof raw !== "object") return "";
  const item = raw as Record<string, unknown>;
  for (const key of keys) {
    const value = item[key];
    if (typeof value === "string" && value.trim() !== "") return value;
  }
  return "";
}

/**
 * normalizeManagedPackage 把一条受管包目录项归一成 ManagedPackageView。
 * 服务端给出什么就保留什么：缺的字段不补默认值，字符串形态（老替身）只留下名字。
 */
export function normalizeManagedPackage(raw: unknown, fallbackName = ""): ManagedPackageView {
  if (typeof raw === "string") return { name: raw.trim() || fallbackName };
  const item = (raw !== null && typeof raw === "object" ? raw : {}) as Record<string, unknown>;
  const out: ManagedPackageView = {
    name: packageField(item, ["name", "package", "id", "label"]) || fallbackName,
  };
  const textFields: (keyof ManagedPackageView)[] = [
    "os",
    "arch",
    "version",
    "sha256",
    "path",
    "detail",
    "source",
    "source_url",
  ];
  for (const key of textFields) {
    const value = item[key];
    if (typeof value === "string") (out as Record<string, unknown>)[key] = value;
  }
  if (typeof item["size"] === "number") out.size = item["size"];
  if (typeof item["available"] === "boolean") out.available = item["available"];
  if (typeof item["fetched_at"] === "number") out.fetched_at = item["fetched_at"];
  return out;
}

/** normalizeManagedPackageList 保留服务端给出的每一条目录项（含不可用与旧字符串条目）。 */
export function normalizeManagedPackageList(raw: unknown): ManagedPackageView[] {
  if (!Array.isArray(raw)) return [];
  return raw.map((item) => normalizeManagedPackage(item));
}

// ------------------------------------------------------------- 绑定与 Bot

export type BindingView = {
  id: string;
  project_id: string;
  repo_id: string;
  node_id: string;
  canonical_path: string;
  path_key: string;
  state: string;
  observed_head?: string | null;
  observed_dirty?: boolean | null;
  observed_at?: number | null;
  revision: number;
  archived_at?: number | null;
  created_at: number;
  updated_at: number;
};

/** Bot 版本配置：字段与 preflight.BotConfig 一一对应。 */
export type BotConfigView = {
  role: string;
  scope: string[];
  tool: { name: string; mode: string };
  allowed_tools: string[];
  cost_source: { category: string; known: boolean; note?: string };
  budget: {
    input_limit_bytes: number;
    reserved_output_bytes: number;
    reserved_system_bytes: number;
  };
  conventions?: string;
  materials: { material_id: string; required: boolean; ordinal: number }[];
};

export type BotVersionView = {
  id: string;
  bot_id: string;
  number: number;
  config: BotConfigView;
  content_digest: string;
  created_by: string;
  created_at: number;
};

export type BotView = {
  id: string;
  project_id: string;
  name: string;
  enabled: boolean;
  max_concurrency: number;
  current_version_id?: string | null;
  revision: number;
  current_version?: BotVersionView;
  archived_at?: number | null;
  created_at: number;
  updated_at: number;
};

// ------------------------------------------------------------------- 分工

export type PrerequisiteView = {
  kind: string;
  upstream_assignment_id?: string | null;
  delivery_id?: string | null;
  required_oid?: string | null;
  target_node_id?: string | null;
  note?: string;
};

export type AssignmentView = {
  id: string;
  task_id: string;
  project_id: string;
  bot_id: string;
  binding_id?: string | null;
  required: boolean;
  goal: string;
  expected_delivery: string;
  revision: number;
  review_state: string;
  current_delivery_id?: string | null;
  prerequisites: PrerequisiteView[];
  /** 历史尝试摘要（含已结束的尝试）；老服务端不返回时省略。 */
  runs?: AssignmentRunSummaryView[];
  /** 已登记的交付摘要；老服务端不返回时省略。 */
  deliveries?: DeliveryView[];
  created_at: number;
  updated_at: number;
};

/** 分工的一条历史运行摘要（GET /assignments/{id} 的 runs 项）。 */
export type AssignmentRunSummaryView = {
  run_id: string;
  attempt_no: number;
  active: boolean;
  phase: string;
  isolated: boolean;
  bot_slot_released: boolean;
  created_at: number;
  updated_at: number;
};

/** 创建或修改分工的请求体；未提供的字段服务端保持原值。 */
export type AssignmentInput = {
  bot_id?: string;
  binding_id?: string;
  required?: boolean;
  goal?: string;
  expected_delivery?: string;
  prerequisites?: PrerequisiteInput[];
  reason?: string;
};

export type PrerequisiteInput = {
  kind: string;
  upstream_assignment_id?: string;
  delivery_id?: string;
  required_oid?: string;
  target_node_id?: string;
  note?: string;
};

/** 修改任务的请求体；未提供的字段服务端保持原值。 */
export type TaskUpdateInput = {
  title?: string;
  goal?: string;
  acceptance_items?: TaskAcceptanceItemInput[];
  reason?: string;
};

export type TaskAcceptanceItemInput = {
  stable_key: string;
  text: string;
  required?: boolean;
  verification_method: string;
  input_kind?: string;
  required_repos?: string[];
  required_materials?: string[];
  change_reason?: string;
};

// ---------------------------------------------------------- 预检与派发

export type BlockerView = { code: string; message: string; details?: Record<string, unknown> };

export type PreflightPrerequisiteView = {
  kind: string;
  satisfied: boolean;
  evidence?: string;
  reason: string;
  upstream_assignment_id?: string;
  delivery_id?: string;
  required_oid?: string;
  target_node_id?: string;
  source: string;
};

/** 预检计划里界面展示到的部分；字段缺失就按缺失显示，不补默认值。 */
export type PreflightPlanView = {
  preflight_id?: string;
  expires_at?: number;
  task_id: string;
  task_revision: number;
  assignment_id: string;
  assignment_revision: number;
  task?: { title: string; goal: string; state: string; revision: number };
  assignment?: { goal: string; expected_delivery: string; required: boolean; review_state: string };
  bot?: { bot_id: string; name: string; version_id: string; version_number: number; role: string; enabled: boolean };
  tool?: { name: string; mode: string; version?: string; availability?: string; source?: string };
  cost_source?: { category: string; known: boolean; note?: string };
  node?: { node_id: string; display_name: string; os: string; allowed_root: string; identity_state: string; identity_trusted: boolean } | null;
  binding?: { binding_id: string; repo_id: string; logical_key: string; canonical_path: string; state: string; inside_allowed_root: boolean } | null;
  baseline?: { algorithm: string; oid: string };
  prerequisites?: PreflightPrerequisiteView[];
  blockers: BlockerView[];
  warnings: BlockerView[];
  verdict: string;
  confirmation?: { required: boolean; auto_dispatch: boolean; items: string[]; plan_digest: string; expires_at: number; note: string };
};

export type PreflightChangeView = {
  path?: string;
  section?: string;
  before?: unknown;
  after?: unknown;
  note?: string;
};

export type PreflightView = {
  preflight_id: string;
  assignment_id: string;
  verdict: string;
  plan_digest: string;
  snapshot_id: string;
  expires_at: number;
  created_at: number;
  consumed_by_request?: string | null;
  expired: boolean;
  stale: boolean;
  reconfirmation_required: boolean;
  changes: PreflightChangeView[];
  auto_dispatch: boolean;
  plan: PreflightPlanView;
};

export type ReadinessView = {
  assignment_id: string;
  verdict: string;
  ready: boolean;
  auto_dispatch: boolean;
  requires_user_ok: boolean;
  note: string;
  blockers: BlockerView[];
  prerequisites: PreflightPrerequisiteView[];
  plan: PreflightPlanView;
};

export type DispatchView = {
  run_id: string;
  request_id: string;
  assignment_id: string;
  attempt_no: number;
  phase: string;
  active: boolean;
  bot_id: string;
  node_id: string;
  repo_id: string;
  branch: string;
  worktree_path: string;
  baseline: { algorithm: string; oid: string };
  snapshot_id: string;
  declared_resources: string[];
  auto_dispatch: boolean;
  confirmed: boolean;
};

export type RunStopView = {
  stop_id: string;
  action: string;
  state: string;
  reason: string;
  requested_at: number;
  detail?: string;
};

export type RunView = {
  run_id: string;
  assignment_id: string;
  task_id: string;
  attempt_no: number;
  active: boolean;
  phase: string;
  isolated: boolean;
  revision: number;
  bot_id: string;
  bot_version_id: string;
  binding_id?: string;
  node_id?: string;
  repo_id?: string;
  baseline: { algorithm: string; oid: string };
  snapshot_id: string;
  release_proof_id: string;
  created_at: number;
  updated_at: number;
  worktree?: {
    branch: string;
    canonical_path: string;
    state: string;
    head_oid?: string;
    detail?: string;
    cleaned_at?: number | null;
    cleaned?: boolean;
  };
  launch?: {
    claimed_at: number;
    sent_at?: number | null;
    outcome: string;
    keep: boolean;
    address?: string;
    created_ms?: number | null;
    pid?: number | null;
    detail?: string;
    request_recorded: boolean;
  };
  first_instruction?: {
    claimed: boolean;
    state?: string;
    target_address?: string;
    content_digest?: string;
    content_bytes?: number;
    ready_evidence?: string;
    claimed_at?: number;
    sent_at?: number | null;
    work_started_reported?: boolean | null;
    detail?: string;
    last_check?: { verdict: string; stage: string; refused_by?: string; reasons: string[]; observed_at: number; recorded_at: number; instruction_note?: string };
  };
  latest_reconciliation?: {
    record_id: string;
    action: string;
    conclusion: string;
    evidence_source: string;
    terminal_address?: string;
    incarnation?: string;
    candidates: number;
    reasons: string[];
    recorded_at: number;
  };
  isolation?: {
    isolation_id: string;
    reason: string;
    run_revision: number;
    recorded_at: number;
    input_revoked: boolean;
    final_state_unknown: boolean;
  };
  bot_slot_release?: { release_id: string; isolation_id: string; reason: string; released_at: number };
  stop_intents: RunStopView[];
  declared_resources: string[];
};

export type ReconciliationView = {
  run_id: string;
  action: string;
  conclusion: string;
  evidence_source: string;
  terminal_address?: string;
  incarnation?: string;
  reasons: string[];
  candidates: number;
  active: boolean;
  phase: string;
  released: boolean;
  may_resend: boolean;
};

export type IsolationResultView = {
  isolation_id: string;
  run_id: string;
  reason: string;
  input_revoked: boolean;
  assignment_still_occupied: boolean;
  bot_slot_released: boolean;
  final_state_unknown: boolean;
  recorded_at: number;
};

export type TaskCancelView = {
  task_id: string;
  state: string;
  revision_before: number;
  revision_after: number;
  active_run_ids: string[];
  stop_intents: (RunStopView & { run_id: string })[];
  runs_released: boolean;
  scene_deleted: boolean;
};

// ------------------------------------------------- 运行停止与工作树控制（#96）

/** 一次运行停止请求的动作：terminate 终止进程，interrupt 只中断当前输入。 */
export type RunStopAction = "terminate" | "interrupt";

/**
 * POST /runs/{id}/stop 的回执。`state` 只按服务端给出的字面值呈现
 * （requested / pending / confirmed）；`released` 才是唯一能说明是否已释放的字段，
 * 回执本身不代表远端进程已经停手。
 */
export type StopRunResult = {
  run_id: string;
  stop_intent_id: string;
  action: string;
  state: string;
  released: boolean;
  release_proof_id?: string;
  detail?: string;
  /** 为真表示这次请求前执行就已结束：没有写新的停止意图，也没有待确认动作。 */
  already_ended?: boolean;
};

/** 一次运行工作树的现场状态（worktree-inspect 的 worktree 字段）。 */
export type RunWorktreeStatus = {
  canonical_path: string;
  branch?: string;
  head_oid?: string;
  head_algorithm?: string;
  head_subject?: string;
  dirty: boolean;
  entries: string[];
  checked: boolean;
  observed_at: number;
  state: string;
  cleaned_at?: number;
  cleaned?: boolean;
};

/** POST /runs/{id}/worktree-inspect 的读模型：只报告现场，不做任何清理。 */
export type RunWorktreeInspect = {
  run_id: string;
  worktree: RunWorktreeStatus;
};

/** POST /runs/{id}/worktree-cleanup 的结果：是否真的清掉了、分支是否也删了。 */
export type RunWorktreeCleanupResult = {
  run_id: string;
  cleaned: boolean;
  canonical_path: string;
  branch?: string;
  head_oid?: string;
  branch_deleted?: boolean;
  detail?: string;
};

/**
 * POST /runs/{id}/first-instruction-deliveries 的回执（#98）：`verdict` 与
 * `reasons` 是服务端给出的就绪判断，`refused_by` 是本地拒绝原因，`detail`
 * 是补充说明。`claimed` 为真表示这次写下了唯一的投递 claim。
 */
export type FirstInstructionDeliveryView = {
  run_id: string;
  claimed: boolean;
  already_claimed?: boolean;
  state?: string;
  verdict: string;
  reasons: string[];
  refused_by?: string;
  sent?: boolean;
  work_started_reported?: boolean | null;
  target_address?: string;
  detail?: string;
  may_redeliver?: boolean;
};

/** deliverFirstInstruction 的返回值：回执，以及服务端顺手带回的最新运行视图。 */
export type DeliverFirstInstructionResult = {
  run?: RunView;
  delivery: FirstInstructionDeliveryView;
};

// ------------------------------------------------------------- 交付与验收

export type DeliveryView = {
  id: string;
  assignment_id: string;
  task_id: string;
  repo_id: string;
  commit_algorithm: string;
  commit_oid: string;
  summary: string;
  /** 交付位置引用（分支、PR 或目录），可选。 */
  location_ref?: string;
  state: string;
  created_at: number;
};

export type DeliveryReviewView = {
  id: string;
  delivery_id: string;
  decision: string;
  reason: string;
  reviewed_by: string;
  reviewed_at: number;
  task_revision: number;
  assignment_revision: number;
};

export type AcceptanceItemVerdictView = {
  item_id: string;
  revision: number;
  required: boolean;
  satisfied: boolean;
  evidence_ids: string[];
  missing_repos?: string[];
};

export type AcceptanceReviewBodyView = {
  task_id: string;
  task_revision: number;
  scope_revision: number;
  candidate_set_revision: number;
  items: AcceptanceItemVerdictView[];
  blockers: BlockerView[];
  acceptable: boolean;
  stale_evidence_ids: string[];
  changed_inputs: { repo_id?: string; material_id?: string; item_id?: string; before: string; after: string; reason: string }[];
  review_token: string;
  sections: Record<string, string>;
};

export type TaskDecisionView = {
  id: string;
  action: string;
  reason: string;
  revision_before: number;
  revision_after: number;
  snapshot_id?: string | null;
  actor_id: string;
  created_at: number;
};

export type AcceptanceReviewView = {
  review: AcceptanceReviewBodyView;
  review_token: string;
  task_revision: number;
  task_state: string;
  snapshots: { count: number; ids: string[] };
  decisions: TaskDecisionView[];
  /** 当前候选版本清单读模型；老服务端不返回时省略。 */
  candidates?: CandidateView[];
  /** 验收证据摘要读模型；老服务端不返回时省略。 */
  evidence?: EvidenceSummaryView[];
  /** 尚未解决的证据冲突；老服务端不返回时省略。 */
  open_conflicts?: EvidenceConflictView[];
  /** 任务关联的可用性检查清单（#96）；老服务端不返回时省略。 */
  availability_checks?: AvailabilityCheckView[];
};

/** 候选版本的一个来源交付。 */
export type CandidateSourceView = {
  delivery_id: string;
  adoption: string;
  reason?: string;
  review_ref?: string;
};

/** 任务最终候选版本清单里一个逻辑仓库的候选（GET acceptance-review 的 candidates 项）。 */
export type CandidateView = {
  repo_id: string;
  candidate_id: string;
  revision: number;
  commit_algorithm: string;
  commit_oid: string;
  origin: string;
  review_due: boolean;
  review_note?: string;
  sources: CandidateSourceView[];
};

export type EvidenceItemRefView = { item_id: string; item_revision: number };

export type EvidenceRepoRefView = {
  repo_id: string;
  commit_algorithm: string;
  commit_oid: string;
  pinned: boolean;
  proof_ok: boolean;
  note?: string;
};

export type EvidenceMaterialRefView = {
  material_id: string;
  material_revision: number;
  content_digest: string;
};

/** 验收证据摘要（GET acceptance-review 的 evidence 项）。 */
export type EvidenceSummaryView = {
  id: string;
  result: string;
  verification_method: string;
  source_kind: string;
  validity: string;
  confirmed_by: string;
  confirmed_at: number;
  supersedes_id?: string;
  items: EvidenceItemRefView[];
  repos: EvidenceRepoRefView[];
  materials: EvidenceMaterialRefView[];
};

/** 证据冲突读模型：未解决冲突与复核结果共用同一形状。 */
export type EvidenceConflictView = {
  id: string;
  item_id: string;
  item_revision: number;
  scope_ref: string;
  state: string;
  members: string[];
  resolved_at?: number;
  review?: {
    id: string;
    decision: string;
    reason: string;
    reviewer_id: string;
    reviewed_at: number;
    replacement_evidence_id?: string | null;
  };
};

/** 验收输入建议（GET /tasks/{id}/acceptance-input-suggestions）。 */
export type AcceptanceInputSuggestionView = {
  item_id: string;
  stable_key: string;
  revision: number;
  verification_method: string;
  input_kind: string;
  required_repos: string[];
  required_materials: string[];
  recommended_repos: string[];
  basis: string;
};

export type CandidateEntryInput = {
  repo_id: string;
  commit_algorithm: string;
  commit_oid: string;
  origin: string;
  location_ref?: string;
  integration_delivery_id?: string;
  sources?: { delivery_id: string; adoption: string; reason?: string; review_ref?: string }[];
};

export type CandidateSetInput = {
  reason?: string;
  entries: CandidateEntryInput[];
};

export type CandidateEntryView = {
  repo_id: string;
  candidate_id: string;
  revision: number;
  commit_algorithm: string;
  commit_oid: string;
  origin: string;
  location_ref?: string;
  reused?: boolean;
  sources: CandidateSourceView[];
};

export type CandidateSetView = {
  id: string;
  task_id: string;
  revision: number;
  task_revision: number;
  reason: string;
  created_at: number;
  entries: CandidateEntryView[];
  invalidated_evidence_ids?: string[];
};

export type AvailabilityCheckInput = {
  target_node_id: string;
  commit_algorithm: string;
  commit_oid: string;
  location_revision?: string;
  method: string;
  result: string;
  proof_ref?: string;
  source?: string;
};

export type AvailabilityCheckView = {
  id: string;
  delivery_id?: string;
  candidate_id?: string;
  target_node_id: string;
  commit_algorithm: string;
  commit_oid: string;
  method: string;
  result: string;
  source: string;
  checked_at: number;
  proves_availability: boolean;
};

export type EvidenceInput = {
  source_kind: string;
  verification_method: string;
  result: string;
  checked_object_ref?: string;
  items: { item_id: string; item_revision?: number }[];
  repos?: {
    repo_id: string;
    candidate_id?: string;
    delivery_id?: string;
    commit_algorithm: string;
    commit_oid: string;
    target_node_id?: string;
    availability_check_id?: string;
    pinned?: boolean;
    note?: string;
  }[];
  materials?: { material_id: string; material_revision: number }[];
  commands?: string[];
  environment?: Record<string, unknown>;
  report?: string;
  notes?: string;
  supersedes_id?: string;
};

/** 证据记录（POST /tasks/{id}/evidence 的 evidence 字段）。 */
export type EvidenceView = {
  id: string;
  task_id: string;
  source_run_id?: string | null;
  source_kind: string;
  verification_method: string;
  checked_object_ref: string;
  result: string;
  validity: string;
  confirmed_by: string;
  confirmed_at: number;
  report_blob_ref?: string;
  commands?: string[];
  environment?: Record<string, unknown>;
  notes?: string;
  supersedes_id?: string | null;
  items: EvidenceItemRefView[];
  repo_inputs?: Record<string, unknown>[];
  materials: EvidenceMaterialRefView[];
  validity_changes?: Record<string, unknown>[];
  created_at?: number;
};

export type ConflictReviewInput = {
  decision: string;
  reason: string;
  replacement_evidence_id?: string;
};

/** 材料（GET /projects/{id}/materials）：内容本身不经接口回传。 */
export type MaterialVersionView = {
  revision: number;
  content_digest: string;
  byte_size: number;
  blob_ref: string;
  note?: string;
  confirmed_by: string;
  created_at: number;
  authorized: boolean;
};

export type MaterialView = {
  id: string;
  project_id: string;
  scope: string;
  name: string;
  source_ref?: string;
  sensitivity: string;
  current_revision: number;
  version?: MaterialVersionView | null;
  archived_at?: number | null;
  created_at: number;
  updated_at: number;
};

export type MaterialInput = {
  name: string;
  scope?: string;
  sensitivity?: string;
  source_ref?: string;
  content: string;
  note?: string;
};

export type MaterialAuthorizationView = {
  material_id: string;
  revision: number;
  authorized: boolean;
  content_digest?: string;
  authorized_by?: string;
};

/** 隔离后独立确认释放 Bot 本地调度名额的结果。 */
export type BotSlotReleaseView = {
  release_id: string;
  run_id: string;
  isolation_id: string;
  reason: string;
  released_at: number;
  assignment_still_occupied?: boolean;
  old_process_risk?: boolean;
};

export type AcceptanceDecisionView = {
  task_id: string;
  task_revision: number;
  decision?: string;
  reason: string;
  snapshot_id?: string | null;
  accepted_by?: string;
  decided_by?: string;
  accepted_at?: number;
  decided_at?: number;
  digest?: string;
  review_token?: string;
};

export type StreamTicket = {
  ticket_id: string;
  ticket?: string;
  kind: string;
  expires_at: number;
  path: string;
};

/** 另一端的配对凭据：一次性、短期有效，只经正文传回，绝不放链接里。 */
export type PairingCredential = {
  credential_id: string;
  credential: string;
  issued_by_session: string;
  issued_at: number;
  expires_at: number;
  transport: string;
};

export type ClientOptions = {
  // baseUrl 默认为同源；测试里可以换成假服务。
  baseUrl?: string;
  fetchImpl?: typeof fetch;
};

export class LuWuClient {
  private csrf = "";
  private readonly baseUrl: string;
  private readonly fetchImpl: typeof fetch;

  constructor(opts: ClientOptions = {}) {
    this.baseUrl = opts.baseUrl ?? "";
    this.fetchImpl = opts.fetchImpl ?? ((...args) => fetch(...args));
  }

  setCSRF(token: string): void {
    this.csrf = token;
  }

  /** bootstrap 用一次性引导凭据换取 HttpOnly 会话 Cookie 与 CSRF 令牌。 */
  async bootstrap(token: string): Promise<SessionInfo> {
    const data = await this.request<{ session_id: string; actor_id: string; csrf_token: string; expires_at: number; mode: string; read_only: boolean }>(
      "POST",
      "/api/v1/session/bootstrap",
      { token },
      { idempotent: false, csrf: false },
    );
    this.csrf = data.csrf_token;
    return data;
  }

  /**
   * session 读取当前会话，刷新页面后据此恢复（GET /api/v1/session）。
   * Cookie 是 HttpOnly，脚本只拿得到 CSRF 令牌。
   */
  async session(): Promise<SessionInfo> {
    const data = await this.request<SessionInfo>("GET", "/api/v1/session", undefined, { csrf: false });
    this.csrf = data.csrf_token;
    return data;
  }

  /** logout 只注销本端会话；另一端的会话不受影响（独立退出）。 */
  async logout(): Promise<void> {
    await this.request("DELETE", "/api/v1/session", undefined, { csrf: true, idempotent: false });
    this.csrf = "";
  }

  /** sessionMethods 读取登录方式摘要（未登录可调，不带 CSRF、不带幂等键）。 */
  async sessionMethods(): Promise<SessionMethods> {
    return this.request<SessionMethods>("GET", "/api/v1/session/methods", undefined, { csrf: false });
  }

  /** health 读取实例健康报告：不需要会话，不带 CSRF 与幂等键。 */
  async health(): Promise<HealthView> {
    return this.request<HealthView>("GET", "/api/v1/health", undefined, { csrf: false });
  }

  /**
   * activateInstallation 退出恢复只读模式：必须显式确认并写明依据，
   * 服务端把这次确认记进审计，且只有处于恢复模式时才接受。
   */
  async activateInstallation(reason: string): Promise<InstallationActivationView> {
    return this.request<InstallationActivationView>("POST", "/api/v1/control/activation", {
      confirm: true,
      reason,
    });
  }

  /**
   * loginWithPassword 用管理员口令换取会话：与 bootstrap 一样拿回 CSRF 令牌；
   * 不做幂等去重，也不带 CSRF（此时还没有会话）。
   */
  async loginWithPassword(password: string): Promise<SessionInfo> {
    const data = await this.request<SessionInfo>(
      "POST",
      "/api/v1/session/password",
      { password },
      { idempotent: false, csrf: false },
    );
    this.csrf = data.csrf_token;
    return data;
  }

  /**
   * setPassword 设置或修改管理员登录口令。首次设置只传新口令；修改已有口令时
   * 同时传当前口令。已登录的写动作，带 CSRF，不走幂等键。
   */
  async setPassword(
    newPassword: string,
    currentPassword?: string,
  ): Promise<{ password_enabled: boolean; updated_at: number }> {
    const body = currentPassword
      ? { current_password: currentPassword, new_password: newPassword }
      : { new_password: newPassword };
    return this.request<{ password_enabled: boolean; updated_at: number }>(
      "PUT",
      "/api/v1/session/password",
      body,
      { idempotent: false },
    );
  }

  /** clearPassword 清除管理员登录口令，退回纯凭据登录。 */
  async clearPassword(currentPassword: string): Promise<{ password_enabled: boolean }> {
    return this.request<{ password_enabled: boolean }>(
      "POST",
      "/api/v1/session/password/clear",
      { current_password: currentPassword },
      { idempotent: false },
    );
  }

  /**
   * issuePairingCredential 由已登录的一端显式点击后，为另一端签发一次性配对
   * 凭据。凭据只出现在这次响应里：不进 URL、不进日志、库里只留摘要。
   */
  async issuePairingCredential(): Promise<PairingCredential> {
    const data = await this.request<{ pairing: PairingCredential }>(
      "POST",
      "/api/v1/session/pairing-credentials",
      {},
      { idempotent: false },
    );
    return data.pairing;
  }

  async listTerminalSessions(): Promise<TerminalSessionView[]> {
    const data = await this.request<{ sessions: TerminalSessionView[] }>("GET", "/api/v1/terminal-sessions");
    return data.sessions ?? [];
  }

  async getTerminalSession(sessionId: string): Promise<TerminalSessionView> {
    const data = await this.request<{ session: TerminalSessionView }>(
      "GET",
      `/api/v1/terminal-sessions/${encodeURIComponent(sessionId)}`,
    );
    return data.session;
  }

  async getFacts(sessionId: string): Promise<{ facts: FactsView; history: FactHistoryRecord[] }> {
    const data = await this.request<{ facts: { session_id: string; facts: FactsView; history: FactHistoryRecord[] } }>(
      "GET",
      `/api/v1/terminal-sessions/${encodeURIComponent(sessionId)}/facts`,
    );
    return { facts: data.facts.facts, history: data.facts.history ?? [] };
  }

  async inbox(): Promise<{ items: InboxItem[]; cursor: number }> {
    const data = await this.request<{ items: InboxItem[]; cursor: number }>("GET", "/api/v1/inbox");
    return { items: data.items ?? [], cursor: data.cursor ?? 0 };
  }

  /** 标记已读：已读不解除阻塞，接口也会如实回答它仍在待处理里。 */
  async markBlockRead(sessionId: string, blockId: string): Promise<{ block: BlockView; still_pending: boolean }> {
    return this.request(
      "POST",
      `/api/v1/terminal-sessions/${encodeURIComponent(sessionId)}/blocks/${encodeURIComponent(blockId)}/read`,
      {},
    );
  }

  async resolveBlock(sessionId: string, blockId: string, reason: string): Promise<{ block: BlockView }> {
    return this.request(
      "POST",
      `/api/v1/terminal-sessions/${encodeURIComponent(sessionId)}/blocks/${encodeURIComponent(blockId)}/resolve`,
      { reason },
    );
  }

  async takeControl(sessionId: string, connectionId: string, expectedEpoch: number, takeover: boolean): Promise<ControlGrant> {
    const data = await this.request<{ control: ControlGrant }>(
      "POST",
      `/api/v1/terminal-sessions/${encodeURIComponent(sessionId)}/control`,
      { connection_id: connectionId, expected_epoch: expectedEpoch, takeover },
      { idempotent: false },
    );
    return data.control;
  }

  async releaseControl(sessionId: string, connectionId: string): Promise<void> {
    await this.request(
      "DELETE",
      `/api/v1/terminal-sessions/${encodeURIComponent(sessionId)}/control?connection_id=${encodeURIComponent(connectionId)}`,
      undefined,
      { idempotent: false },
    );
  }

  /**
   * terminalTicket 为一次终端连接取一张一次性票据。signal 是可选的取消信道：
   * 连接等不到票时（超时、断开）会 abort 它，请求本身就此取消，而不是把结果
   * 拿回来再丢掉。
   */
  async terminalTicket(sessionId: string, signal?: AbortSignal): Promise<StreamTicket> {
    const data = await this.request<{ ticket: StreamTicket }>(
      "POST",
      "/api/v1/streams/tickets",
      { kind: "terminal", session_id: sessionId },
      { signal },
    );
    return data.ticket;
  }

  /** eventsTicket 为业务事件流取一张一次性票据；signal 用于取消等待。 */
  async eventsTicket(signal?: AbortSignal): Promise<StreamTicket> {
    const data = await this.request<{ ticket: StreamTicket }>(
      "POST",
      "/api/v1/streams/tickets",
      { kind: "events" },
      { signal },
    );
    return data.ticket;
  }

  async getTask(taskId: string): Promise<TaskView> {
    const data = await this.request<{ task: TaskView }>("GET", `/api/v1/tasks/${encodeURIComponent(taskId)}`);
    return data.task;
  }

  /** events 用已有业务事件游标读增量，不把运行时 seq 当持久游标。 */
  async eventsAfter(after: number): Promise<{ kinds: string[]; cursor: number }> {
    const data = await this.request<{ events: { seq: number; kind: string }[]; cursor: number }>(
      "GET",
      `/api/v1/events?after=${after}&limit=200`,
    );
    return { kinds: (data.events ?? []).map((e) => e.kind), cursor: data.cursor ?? after };
  }

  // ------------------------------------------------------------------ 项目

  async listProjects(includeArchived = false): Promise<{ projects: ProjectView[]; workspaceId: string }> {
    const query = includeArchived ? "?include_archived=1" : "";
    const data = await this.request<{ projects: ProjectView[]; workspace_id: string }>(
      "GET",
      `/api/v1/projects${query}`,
    );
    return { projects: data.projects ?? [], workspaceId: data.workspace_id ?? "" };
  }

  async createProject(name: string): Promise<ProjectView> {
    const data = await this.request<{ project: ProjectView }>("POST", "/api/v1/projects", { name });
    return data.project;
  }

  /** renameProject 改项目名：必须带上页面读到的修订，服务端不认盲写。 */
  async renameProject(projectId: string, name: string, revision: number): Promise<ProjectView> {
    const data = await this.request<{ project: ProjectView }>(
      "PATCH",
      `/api/v1/projects/${encodeURIComponent(projectId)}`,
      { name },
      { ifMatch: revision },
    );
    return data.project;
  }

  /**
   * removeProject 移除项目（#81）：没有历史记录时彻底删除，有历史记录时归档收起。
   * 返回服务端实际给出的方式，界面按 mode 如实显示。
   */
  async removeProject(
    projectId: string,
    revision: number,
  ): Promise<{ mode: RemovalMode; project_id: string; project?: ProjectView }> {
    const data = await this.request<{ mode?: RemovalMode; project_id?: string; project?: ProjectView }>(
      "DELETE",
      `/api/v1/projects/${encodeURIComponent(projectId)}`,
      undefined,
      { ifMatch: revision },
    );
    return { mode: data.mode ?? "archived", project_id: data.project_id ?? projectId, ...(data.project ? { project: data.project } : {}) };
  }

  /** restoreProject 恢复已归档的项目：必须带上页面读到的修订。 */
  async restoreProject(projectId: string, revision: number): Promise<ProjectView> {
    const data = await this.request<{ project: ProjectView }>(
      "POST",
      `/api/v1/projects/${encodeURIComponent(projectId)}/restore`,
      {},
      { ifMatch: revision },
    );
    return data.project;
  }

  async listRepositories(projectId: string, includeArchived = false): Promise<RepositoryView[]> {
    const query = includeArchived ? "?include_archived=1" : "";
    const data = await this.request<{ repositories: RepositoryView[] }>(
      "GET",
      `/api/v1/projects/${encodeURIComponent(projectId)}/repositories${query}`,
    );
    return data.repositories ?? [];
  }

  async createRepository(
    projectId: string,
    logicalKey: string,
    defaultBaseline: string,
    trustedRemote = "",
  ): Promise<RepositoryView> {
    const body: Record<string, unknown> = { logical_key: logicalKey };
    if (defaultBaseline.trim() !== "") body["default_baseline"] = defaultBaseline.trim();
    // 第四个参数省略或为空时请求体保持原样（兼容既有调用与测试）。
    if (trustedRemote.trim() !== "") body["trusted_remote"] = trustedRemote.trim();
    const data = await this.request<{ repository: RepositoryView }>(
      "POST",
      `/api/v1/projects/${encodeURIComponent(projectId)}/repositories`,
      body,
    );
    return data.repository;
  }

  /** createRepositoryAlias 为已登记的仓库补一条经确认的可信远端别名（#74）。 */
  async createRepositoryAlias(
    projectId: string,
    repoId: string,
    trustedRemote: string,
  ): Promise<RepositoryAliasView> {
    const data = await this.request<{ alias: RepositoryAliasView }>(
      "POST",
      `/api/v1/projects/${encodeURIComponent(projectId)}/repositories/${encodeURIComponent(repoId)}/aliases`,
      { trusted_remote: trustedRemote.trim() },
    );
    return data.alias;
  }

  /** deleteRepositoryAlias 移除一条可信远端别名（#81）。 */
  async deleteRepositoryAlias(
    projectId: string,
    repoId: string,
    aliasId: string,
  ): Promise<{ deleted: boolean; alias_id: string }> {
    const data = await this.request<{ deleted?: boolean; alias_id?: string }>(
      "DELETE",
      `/api/v1/projects/${encodeURIComponent(projectId)}/repositories/${encodeURIComponent(repoId)}/aliases/${encodeURIComponent(aliasId)}`,
    );
    return { deleted: data.deleted === true, alias_id: data.alias_id ?? aliasId };
  }

  /** updateRepository 改逻辑仓库的 key 或默认基线：必须带页面读到的修订。 */
  async updateRepository(
    projectId: string,
    repoId: string,
    input: { logical_key: string; default_baseline?: string },
    revision: number,
  ): Promise<RepositoryView> {
    const data = await this.request<{ repository: RepositoryView }>(
      "PATCH",
      `/api/v1/projects/${encodeURIComponent(projectId)}/repositories/${encodeURIComponent(repoId)}`,
      input,
      { ifMatch: revision },
    );
    return data.repository;
  }

  /** removeRepository 移除逻辑仓库（#81）：无历史直接删除，有历史转为归档。 */
  async removeRepository(
    projectId: string,
    repoId: string,
    revision: number,
  ): Promise<{ mode: RemovalMode; repository_id: string; repository?: RepositoryView }> {
    const data = await this.request<{ mode?: RemovalMode; repository_id?: string; repository?: RepositoryView }>(
      "DELETE",
      `/api/v1/projects/${encodeURIComponent(projectId)}/repositories/${encodeURIComponent(repoId)}`,
      undefined,
      { ifMatch: revision },
    );
    return {
      mode: data.mode === "deleted" ? "deleted" : "archived",
      repository_id: data.repository_id ?? repoId,
      ...(data.repository ? { repository: data.repository } : {}),
    };
  }

  /** restoreRepository 恢复已归档的逻辑仓库：必须带页面读到的修订。 */
  async restoreRepository(projectId: string, repoId: string, revision: number): Promise<RepositoryView> {
    const data = await this.request<{ repository: RepositoryView }>(
      "POST",
      `/api/v1/projects/${encodeURIComponent(projectId)}/repositories/${encodeURIComponent(repoId)}/restore`,
      {},
      { ifMatch: revision },
    );
    return data.repository;
  }

  // ------------------------------------------------------------------ 节点

  async listNodes(includeArchived = false): Promise<NodeView[]> {
    const query = includeArchived ? "?include_archived=1" : "";
    const data = await this.request<{ nodes: NodeView[] }>("GET", `/api/v1/nodes${query}`);
    return data.nodes ?? [];
  }

  /**
   * removeNode 移除节点（#80）：没有历史记录时彻底删除，有历史记录时归档收起。
   * 节点磁盘上的任何文件都不会被动。
   */
  async removeNode(
    nodeId: string,
    revision: number,
  ): Promise<{ mode: RemovalMode; node_id: string; node?: NodeView }> {
    const data = await this.request<{ mode?: RemovalMode; node_id?: string; node?: NodeView }>(
      "DELETE",
      `/api/v1/nodes/${encodeURIComponent(nodeId)}`,
      undefined,
      { ifMatch: revision },
    );
    return {
      mode: data.mode === "deleted" ? "deleted" : "archived",
      node_id: data.node_id ?? nodeId,
      ...(data.node ? { node: data.node } : {}),
    };
  }

  /** restoreNode 恢复已归档的节点：必须带页面读到的修订。 */
  async restoreNode(nodeId: string, revision: number): Promise<NodeView> {
    const data = await this.request<{ node: NodeView }>(
      "POST",
      `/api/v1/nodes/${encodeURIComponent(nodeId)}/restore`,
      {},
      { ifMatch: revision },
    );
    return data.node;
  }

  /** deleteNodeEndpoint 移除一个多余的连接端点（#81）；节点至少要保留一个入口。 */
  async deleteNodeEndpoint(nodeId: string, endpointId: string): Promise<NodeView> {
    const data = await this.request<{ node: NodeView }>(
      "DELETE",
      `/api/v1/nodes/${encodeURIComponent(nodeId)}/endpoints/${encodeURIComponent(endpointId)}`,
    );
    return data.node;
  }

  /** updateManagedNodeCredential 为已托管节点更换凭据引用（#81）；只发引用名，不发密钥。 */
  async updateManagedNodeCredential(
    nodeId: string,
    credentialRef: string,
  ): Promise<ManagedNodeProfileView> {
    const data = await this.request<{ profile: ManagedNodeProfileView }>(
      "PATCH",
      `/api/v1/nodes/${encodeURIComponent(nodeId)}/managed-profile`,
      { credential_ref: credentialRef.trim() },
    );
    return data.profile;
  }

  async createNode(input: {
    display_name: string;
    allowed_root: string;
    os: string;
    connection_ref: string;
  }): Promise<NodeView> {
    const data = await this.request<{ node: NodeView }>("POST", "/api/v1/nodes", input);
    return data.node;
  }

  async addNodeEndpoint(nodeId: string, connectionRef: string): Promise<NodeEndpointView> {
    const data = await this.request<{ endpoint: NodeEndpointView }>(
      "POST",
      `/api/v1/nodes/${encodeURIComponent(nodeId)}/endpoints`,
      { connection_ref: connectionRef },
    );
    return data.endpoint;
  }

  /**
   * nodeCheck 发起一次检查。`probe` 让节点自己观测（唯一能确认身份与能力的
   * 来源）；`self_report` 只记下客户端自报，永远标为不可信。
   */
  async nodeCheck(
    nodeId: string,
    input: {
      mode: "probe" | "self_report";
      endpoint_id?: string;
      connection_ref?: string;
      note?: string;
      self_report?: {
        claimed_version: string;
        claimed_generation: number;
        claimed_tools: { name: string; version: string; available: boolean }[];
        note?: string;
      };
    },
  ): Promise<NodeCheckResult> {
    return this.request<NodeCheckResult>("POST", `/api/v1/nodes/${encodeURIComponent(nodeId)}/checks`, input);
  }

  async listNodeCapabilities(nodeId: string): Promise<CapabilityView[]> {
    const data = await this.request<{ capabilities: CapabilityView[] }>(
      "GET",
      `/api/v1/nodes/${encodeURIComponent(nodeId)}/capabilities`,
    );
    return data.capabilities ?? [];
  }

  /** updateNode 修改节点显示名或允许根目录；必须带页面读到的修订。 */
  async updateNode(
    nodeId: string,
    input: { display_name: string; allowed_root: string },
    revision: number,
  ): Promise<NodeView> {
    const data = await this.request<{ node: NodeView }>(
      "PATCH",
      `/api/v1/nodes/${encodeURIComponent(nodeId)}`,
      input,
      { ifMatch: revision },
    );
    return data.node;
  }

  // --------------------------------------------------------- 托管接入与分发

  /**
   * managedNodes 读托管接入的当前状态。只有服务端明确回 enabled: true 才算启用；
   * 缺字段或读不到时都按未启用处理，页面保持纯手工登记的旧行为。
   */
  async getManagedNodes(): Promise<ManagedNodesView> {
    const data = await this.request<{
      enabled?: boolean;
      profiles?: ManagedNodeProfileView[];
      jobs?: ProvisionJobView[];
      packages?: unknown;
    }>("GET", "/api/v1/managed-nodes");
    return {
      enabled: data.enabled === true,
      profiles: Array.isArray(data.profiles) ? data.profiles : [],
      jobs: (Array.isArray(data.jobs) ? data.jobs : []).map(normalizeProvisionJob),
      packages: normalizePackages(data.packages),
      package_details: normalizeManagedPackageList(data.packages),
    };
  }

  /**
   * fetchManagedPackage 让中央服务按 HTTPS 地址下载一个受管软件包，核对 SHA-256 后
   * 写入受管包目录缓存（#96）。只发 URL 与期望摘要，不发任何凭据；回执里的
   * `reused` 说明服务端已有同一摘要的缓存、本次直接复用。
   */
  async fetchManagedPackage(input: ManagedPackageFetchInput): Promise<ManagedPackageFetchResult> {
    const data = await this.request<{
      package?: unknown;
      source_url?: string;
      fetched_at?: number;
      reused?: boolean;
    }>("POST", "/api/v1/managed-nodes/packages/fetch", {
      name: input.name,
      arch: input.arch,
      version: input.version,
      url: input.url,
      sha256: input.sha256,
    });
    return {
      package: normalizeManagedPackage(data?.package, input.name),
      source_url: data?.source_url ?? "",
      fetched_at: typeof data?.fetched_at === "number" ? data.fetched_at : 0,
      reused: data?.reused === true,
    };
  }

  /**
   * scanManagedNode 让中央服务连一次目标主机并取回主机公钥与指纹。
   * 这里只发送凭据引用，界面从不读取、也不发送任何私钥内容。
   */
  async scanManagedNode(input: ManagedScanInput): Promise<ManagedNodeScanResult> {
    const data = await this.request<{ host_key?: string; fingerprint?: string }>(
      "POST",
      "/api/v1/managed-nodes/scan",
      input,
    );
    return { host_key: data.host_key ?? "", fingerprint: data.fingerprint ?? "" };
  }

  /** provisionNode 对已有节点发起受管软件装配；节点必须已经登记过根目录与端点。 */
  async provisionNode(nodeId: string, input: NodeProvisionInput): Promise<ProvisionJobView> {
    const data = await this.request<{ job: ProvisionJobView }>(
      "POST",
      `/api/v1/nodes/${encodeURIComponent(nodeId)}/provision`,
      input,
    );
    return normalizeProvisionJob(data.job);
  }

  /** distributeRepository 把一个逻辑仓库分发到节点上，形成待人工确认的绑定。 */
  async distributeRepository(projectId: string, input: DistributionInput): Promise<ProvisionJobView> {
    const data = await this.request<{ job: ProvisionJobView }>(
      "POST",
      `/api/v1/projects/${encodeURIComponent(projectId)}/distributions`,
      input,
    );
    return normalizeProvisionJob(data.job);
  }

  /** getProvisionJob 轮询装配 / 分发任务的当前状态与步骤日志。 */
  async getProvisionJob(jobId: string): Promise<ProvisionJobView> {
    const data = await this.request<{ job: ProvisionJobView }>(
      "GET",
      `/api/v1/provision-jobs/${encodeURIComponent(jobId)}`,
    );
    return normalizeProvisionJob(data.job);
  }

  /**
   * cancelProvisionJob 请求取消一个任务。请求回执不等于远端已停手，界面仍按服务端
   * 返回的状态显示；响应里没带任务时就再读一次，不自行推断结果。
   */
  async cancelProvisionJob(jobId: string): Promise<ProvisionJobView> {
    const data = await this.request<{ job?: ProvisionJobView }>(
      "POST",
      `/api/v1/provision-jobs/${encodeURIComponent(jobId)}/cancel`,
      {},
    );
    if (data?.job) return normalizeProvisionJob(data.job);
    return this.getProvisionJob(jobId);
  }

  /** retryProvisionJob 请求重试一个已结束的任务；重试由服务端决定，不覆盖原任务记录。 */
  async retryProvisionJob(jobId: string): Promise<ProvisionJobView> {
    const data = await this.request<{ job?: ProvisionJobView }>(
      "POST",
      `/api/v1/provision-jobs/${encodeURIComponent(jobId)}/retry`,
      {},
    );
    if (data?.job) return normalizeProvisionJob(data.job);
    return this.getProvisionJob(jobId);
  }

  // ----------------------------------------- 托管凭据与 Git 主机信任（#75 #77 #78）

  /** getManagedCredentials 读托管目录里的 SSH 钥匙与 HTTPS 令牌引用；只回公钥与引用名。 */
  async getManagedCredentials(): Promise<ManagedCredentialsView> {
    const data = await this.request<{
      enabled?: boolean;
      keys?: ManagedSSHKeyView[];
      tokens?: ManagedTokenView[];
    }>("GET", "/api/v1/managed-credentials");
    return {
      enabled: data.enabled === true,
      keys: Array.isArray(data.keys) ? data.keys : [],
      tokens: Array.isArray(data.tokens) ? data.tokens : [],
    };
  }

  /** createManagedSSHKey 在托管目录生成一把新的 SSH 钥匙，返回公钥、指纹与授权命令。 */
  async createManagedSSHKey(name: string): Promise<ManagedSSHKeyView> {
    const data = await this.request<{ key: ManagedSSHKeyView }>(
      "POST",
      "/api/v1/managed-credentials/ssh-keys",
      { name: name.trim() },
    );
    return data.key;
  }

  /** saveManagedToken 保存一条 HTTPS 令牌引用；令牌正文只写一次，服务端不再回显。 */
  async saveManagedToken(input: { name: string; username: string; token: string }): Promise<ManagedTokenView> {
    const data = await this.request<{ token: ManagedTokenView }>(
      "POST",
      "/api/v1/managed-credentials/tokens",
      { name: input.name.trim(), username: input.username.trim(), token: input.token },
    );
    return data.token;
  }

  /** deleteManagedSSHKey 从托管目录撤销一把 SSH 钥匙（#81）；正被托管节点引用时由服务端拒绝。 */
  async deleteManagedSSHKey(name: string): Promise<{ deleted: boolean; name: string }> {
    const data = await this.request<{ deleted?: boolean; name?: string }>(
      "DELETE",
      `/api/v1/managed-credentials/ssh-keys/${encodeURIComponent(name)}`,
    );
    return { deleted: data.deleted === true, name: data.name ?? name };
  }

  /** deleteManagedToken 从托管目录撤销一条 HTTPS 令牌引用（#81）。 */
  async deleteManagedToken(name: string): Promise<{ deleted: boolean; name: string }> {
    const data = await this.request<{ deleted?: boolean; name?: string }>(
      "DELETE",
      `/api/v1/managed-credentials/tokens/${encodeURIComponent(name)}`,
    );
    return { deleted: data.deleted === true, name: data.name ?? name };
  }

  /** listGitKnownHosts 读取已信任的 Git 主机指纹清单（#81）；enabled 只在服务端明确给 true 时启用。 */
  async listGitKnownHosts(): Promise<GitKnownHostsView> {
    const data = await this.request<{ enabled?: boolean; hosts?: GitKnownHostEntryView[] }>(
      "GET",
      "/api/v1/git-known-hosts",
    );
    return {
      enabled: data.enabled === true,
      hosts: Array.isArray(data.hosts) ? data.hosts : [],
    };
  }

  /** removeGitKnownHost 从 known_hosts 移除一个主机的信任记录（#81）。 */
  async removeGitKnownHost(input: {
    host: string;
    port: number;
    algorithm?: string;
  }): Promise<{ removed: number; host: string; port: number }> {
    const data = await this.request<{ removed?: number; host?: string; port?: number }>(
      "POST",
      "/api/v1/git-known-hosts/remove",
      input,
    );
    return {
      removed: typeof data.removed === "number" ? data.removed : 0,
      host: data.host ?? input.host,
      port: data.port ?? input.port,
    };
  }

  /** scanGitKnownHost 扫描 Git 远端主机的公钥与指纹；必须带外核对后才能信任。 */
  async scanGitKnownHost(input: { remote?: string; host?: string; port?: number }): Promise<GitHostScanResult> {
    const data = await this.request<Partial<GitHostScanResult>>(
      "POST",
      "/api/v1/git-known-hosts/scan",
      input,
    );
    return {
      host: data.host ?? "",
      port: data.port ?? 0,
      host_key: data.host_key ?? "",
      fingerprint: data.fingerprint ?? "",
      already_trusted: data.already_trusted === true,
    };
  }

  /** trustGitKnownHost 把核对过的主机公钥写入 known_hosts。 */
  async trustGitKnownHost(input: GitHostTrustInput): Promise<GitHostScanResult & { trusted?: boolean }> {
    const data = await this.request<Partial<GitHostScanResult> & { trusted?: boolean }>(
      "POST",
      "/api/v1/git-known-hosts",
      input,
    );
    return {
      host: data.host ?? "",
      port: data.port ?? 0,
      host_key: data.host_key ?? "",
      fingerprint: data.fingerprint ?? "",
      already_trusted: data.already_trusted === true,
      ...(data.trusted === undefined ? {} : { trusted: data.trusted === true }),
    };
  }

  /** listDistributionRefs 让中央服务用给定凭据列一次远端分支与标签（只返回引用名与 OID）。 */
  async listDistributionRefs(
    projectId: string,
    input: { remote: string; credential_ref: string },
  ): Promise<RemoteRefsResult> {
    const data = await this.request<{ remote?: string; refs?: RemoteRefView[] }>(
      "POST",
      `/api/v1/projects/${encodeURIComponent(projectId)}/distributions/refs`,
      input,
    );
    return {
      remote: data.remote ?? input.remote,
      refs: Array.isArray(data.refs) ? data.refs : [],
    };
  }

  // ------------------------------------------------------------- 绑定与 Bot

  async listBindings(projectId: string, includeArchived = false): Promise<BindingView[]> {
    const query = includeArchived ? "?include_archived=1" : "";
    const data = await this.request<{ bindings: BindingView[] }>(
      "GET",
      `/api/v1/projects/${encodeURIComponent(projectId)}/bindings${query}`,
    );
    return data.bindings ?? [];
  }

  async createBinding(
    projectId: string,
    input: { repo_id: string; node_id: string; path: string; confirmed: boolean; head_oid?: string; dirty?: boolean },
  ): Promise<BindingView> {
    const data = await this.request<{ binding: BindingView }>(
      "POST",
      `/api/v1/projects/${encodeURIComponent(projectId)}/bindings`,
      input,
    );
    return data.binding;
  }

  async confirmBinding(bindingId: string, headOid: string, dirty: boolean, revision: number): Promise<BindingView> {
    const data = await this.request<{ binding: BindingView }>(
      "POST",
      `/api/v1/bindings/${encodeURIComponent(bindingId)}/confirmation`,
      { head_oid: headOid, dirty },
      { ifMatch: revision },
    );
    return data.binding;
  }

  /** updateBindingPath 改绑定的规范路径：必须带页面读到的绑定修订（#81）。 */
  async updateBindingPath(bindingId: string, path: string, revision: number): Promise<BindingView> {
    const data = await this.request<{ binding: BindingView }>(
      "PATCH",
      `/api/v1/bindings/${encodeURIComponent(bindingId)}`,
      { path: path.trim() },
      { ifMatch: revision },
    );
    return data.binding;
  }

  /** removeBinding 移除绑定（#81）：无历史直接删除，有历史转为归档。 */
  async removeBinding(
    bindingId: string,
    revision: number,
  ): Promise<{ mode: RemovalMode; binding_id: string; binding?: BindingView }> {
    const data = await this.request<{ mode?: RemovalMode; binding_id?: string; binding?: BindingView }>(
      "DELETE",
      `/api/v1/bindings/${encodeURIComponent(bindingId)}`,
      undefined,
      { ifMatch: revision },
    );
    return {
      mode: data.mode === "deleted" ? "deleted" : "archived",
      binding_id: data.binding_id ?? bindingId,
      ...(data.binding ? { binding: data.binding } : {}),
    };
  }

  /** restoreBinding 恢复已归档的绑定：必须带页面读到的绑定修订（#81）。 */
  async restoreBinding(bindingId: string, revision: number): Promise<BindingView> {
    const data = await this.request<{ binding: BindingView }>(
      "POST",
      `/api/v1/bindings/${encodeURIComponent(bindingId)}/restore`,
      {},
      { ifMatch: revision },
    );
    return data.binding;
  }

  async listBots(projectId: string, includeArchived = false): Promise<BotView[]> {
    const query = includeArchived ? "?include_archived=1" : "";
    const data = await this.request<{ bots: BotView[] }>(
      "GET",
      `/api/v1/projects/${encodeURIComponent(projectId)}/bots${query}`,
    );
    return data.bots ?? [];
  }

  async createBot(
    projectId: string,
    input: { name: string; max_concurrency: number; enabled: boolean; config: BotConfigView },
  ): Promise<BotView> {
    const data = await this.request<{ bot: BotView }>(
      "POST",
      `/api/v1/projects/${encodeURIComponent(projectId)}/bots`,
      input,
    );
    return data.bot;
  }

  /** createBotVersion 追加一个不可变版本：改动 Bot 永远是新增版本，不原地改写。 */
  async createBotVersion(
    botId: string,
    config: BotConfigView,
    revision: number,
  ): Promise<{ version: BotVersionView; currentVersionId: string | null }> {
    const data = await this.request<{ version: BotVersionView; current_version: string | null }>(
      "POST",
      `/api/v1/bots/${encodeURIComponent(botId)}/versions`,
      { config },
      { ifMatch: revision },
    );
    return { version: data.version, currentVersionId: data.current_version ?? null };
  }

  /** updateBot 切换 Bot 启用状态、调整并发名额上限或改名：只影响未来派发，必须带修订。 */
  async updateBot(
    botId: string,
    input: { enabled?: boolean; max_concurrency?: number; name?: string },
    revision: number,
  ): Promise<BotView> {
    const body: Record<string, unknown> = {};
    if (input.enabled !== undefined) body["enabled"] = input.enabled;
    if (input.max_concurrency !== undefined) body["max_concurrency"] = input.max_concurrency;
    // name 只在调用方提供时才发：既有调用（启用 / 名额）的请求体保持原样。
    if (input.name !== undefined) body["name"] = input.name;
    const data = await this.request<{ bot: BotView }>(
      "PATCH",
      `/api/v1/bots/${encodeURIComponent(botId)}`,
      body,
      { ifMatch: revision },
    );
    return data.bot;
  }

  /** archiveBot 归档一个 Bot（#81）；必须带页面读到的修订。 */
  async archiveBot(botId: string, revision: number): Promise<BotView> {
    const data = await this.request<{ bot: BotView }>(
      "DELETE",
      `/api/v1/bots/${encodeURIComponent(botId)}`,
      undefined,
      { ifMatch: revision },
    );
    return data.bot;
  }

  /** restoreBot 恢复已归档的 Bot（#81）；必须带页面读到的修订。 */
  async restoreBot(botId: string, revision: number): Promise<BotView> {
    const data = await this.request<{ bot: BotView }>(
      "POST",
      `/api/v1/bots/${encodeURIComponent(botId)}/restore`,
      {},
      { ifMatch: revision },
    );
    return data.bot;
  }

  // ---------------------------------------------------------------- 项目材料

  async listMaterials(projectId: string, includeArchived = false): Promise<MaterialView[]> {
    const query = includeArchived ? "?include_archived=1" : "";
    const data = await this.request<{ materials: MaterialView[] }>(
      "GET",
      `/api/v1/projects/${encodeURIComponent(projectId)}/materials${query}`,
    );
    return data.materials ?? [];
  }

  async createMaterial(projectId: string, input: MaterialInput): Promise<MaterialView> {
    const data = await this.request<{ material: MaterialView }>(
      "POST",
      `/api/v1/projects/${encodeURIComponent(projectId)}/materials`,
      input,
    );
    return data.material;
  }

  /** createMaterialVersion 追加一个新版本：必须带页面读到的材料修订。 */
  async createMaterialVersion(
    materialId: string,
    input: { content: string; note?: string },
    revision: number,
  ): Promise<{ materialId: string; currentRevision: number; version: MaterialVersionView }> {
    const data = await this.request<{
      material?: { id?: string; current_revision?: number };
      version: MaterialVersionView;
    }>(
      "POST",
      `/api/v1/materials/${encodeURIComponent(materialId)}/versions`,
      input,
      { ifMatch: revision },
    );
    return {
      materialId: data.material?.id ?? materialId,
      currentRevision: data.material?.current_revision ?? data.version.revision,
      version: data.version,
    };
  }

  /** authorizeMaterialVersion 授权或撤回某一个敏感材料版本的读取授权。 */
  async authorizeMaterialVersion(
    materialId: string,
    revision: number,
    input: { granted: boolean; reason?: string },
  ): Promise<MaterialAuthorizationView> {
    const body: Record<string, unknown> = { granted: input.granted };
    if (input.reason !== undefined) body["reason"] = input.reason;
    return this.request<MaterialAuthorizationView>(
      "POST",
      `/api/v1/materials/${encodeURIComponent(materialId)}/versions/${encodeURIComponent(String(revision))}/authorization`,
      body,
    );
  }

  /** updateMaterial 改材料名或来源引用（#81）；内容本身仍走新版本追加。 */
  async updateMaterial(
    materialId: string,
    input: { name: string; source_ref?: string },
  ): Promise<MaterialView> {
    const data = await this.request<{ material: MaterialView }>(
      "PATCH",
      `/api/v1/materials/${encodeURIComponent(materialId)}`,
      input,
    );
    return data.material;
  }

  /** archiveMaterial 归档一个材料（#81）。 */
  async archiveMaterial(materialId: string): Promise<MaterialView> {
    const data = await this.request<{ material: MaterialView }>(
      "DELETE",
      `/api/v1/materials/${encodeURIComponent(materialId)}`,
    );
    return data.material;
  }

  /** restoreMaterial 恢复已归档的材料（#81）。 */
  async restoreMaterial(materialId: string): Promise<MaterialView> {
    const data = await this.request<{ material: MaterialView }>(
      "POST",
      `/api/v1/materials/${encodeURIComponent(materialId)}/restore`,
      {},
    );
    return data.material;
  }

  // ------------------------------------------------------------------ 任务

  async listTasks(projectId: string): Promise<TaskView[]> {
    const data = await this.request<{ tasks: TaskView[] }>(
      "GET",
      `/api/v1/projects/${encodeURIComponent(projectId)}/tasks`,
    );
    return data.tasks ?? [];
  }

  async createTask(
    projectId: string,
    input: {
      title: string;
      goal: string;
      acceptance_items: {
        stable_key: string;
        text: string;
        required: boolean;
        verification_method: string;
        input_kind?: string;
      }[];
    },
  ): Promise<TaskView> {
    const data = await this.request<{ task: TaskView }>(
      "POST",
      `/api/v1/projects/${encodeURIComponent(projectId)}/tasks`,
      input,
    );
    return data.task;
  }

  /** updateTask 修订任务标题、目标或验收项：必须带页面读到的任务修订。 */
  async updateTask(taskId: string, input: TaskUpdateInput, revision: number): Promise<TaskView> {
    const data = await this.request<{ task: TaskView }>(
      "PATCH",
      `/api/v1/tasks/${encodeURIComponent(taskId)}`,
      input,
      { ifMatch: revision },
    );
    return data.task;
  }

  /** archiveTask 归档任务（#82）：从「全部」列表收起，历史保留；必须带页面读到的任务修订。 */
  async archiveTask(taskId: string, revision: number): Promise<TaskView> {
    const data = await this.request<{ task: TaskView }>(
      "POST",
      `/api/v1/tasks/${encodeURIComponent(taskId)}/archive`,
      {},
      { ifMatch: revision },
    );
    return data.task;
  }

  /** restoreTask 恢复已归档的任务（#82）；必须带页面读到的任务修订。 */
  async restoreTask(taskId: string, revision: number): Promise<TaskView> {
    const data = await this.request<{ task: TaskView }>(
      "POST",
      `/api/v1/tasks/${encodeURIComponent(taskId)}/restore`,
      {},
      { ifMatch: revision },
    );
    return data.task;
  }

  async createAssignment(
    taskId: string,
    input: {
      bot_id: string;
      binding_id?: string;
      required: boolean;
      goal: string;
      expected_delivery?: string;
      prerequisites?: {
        kind: string;
        upstream_assignment_id?: string;
        delivery_id?: string;
        required_oid?: string;
        target_node_id?: string;
        note?: string;
      }[];
    },
  ): Promise<AssignmentView> {
    const data = await this.request<{ assignment: AssignmentView }>(
      "POST",
      `/api/v1/tasks/${encodeURIComponent(taskId)}/assignments`,
      input,
    );
    return data.assignment;
  }

  /** updateAssignment 修订分工（含补绑仓库与替换前置条件）：必须带页面读到的修订。 */
  async updateAssignment(
    assignmentId: string,
    input: AssignmentInput,
    revision: number,
  ): Promise<AssignmentView> {
    const data = await this.request<{ assignment: AssignmentView }>(
      "PATCH",
      `/api/v1/assignments/${encodeURIComponent(assignmentId)}`,
      input,
      { ifMatch: revision },
    );
    return data.assignment;
  }

  /**
   * retireAssignment 让一条分工退役（#82）：从当前任务的分工列表移除，历史执行记录保留可查。
   * 必须带页面读到的分工修订；仍有活跃执行时由服务端拒绝。
   */
  async retireAssignment(
    assignmentId: string,
    revision: number,
  ): Promise<{ retired: boolean; assignment_id: string }> {
    const data = await this.request<{ retired?: boolean; assignment_id?: string }>(
      "DELETE",
      `/api/v1/assignments/${encodeURIComponent(assignmentId)}`,
      undefined,
      { ifMatch: revision },
    );
    return { retired: data.retired === true, assignment_id: data.assignment_id ?? assignmentId };
  }

  async getAssignment(assignmentId: string): Promise<AssignmentView> {
    const data = await this.request<{ assignment: AssignmentView }>(
      "GET",
      `/api/v1/assignments/${encodeURIComponent(assignmentId)}`,
    );
    return data.assignment;
  }

  /** assignmentReadiness 只是预演，不记录任何东西，也不会启动执行。 */
  async assignmentReadiness(assignmentId: string): Promise<ReadinessView> {
    const data = await this.request<{ readiness: ReadinessView }>(
      "GET",
      `/api/v1/assignments/${encodeURIComponent(assignmentId)}/readiness`,
    );
    return data.readiness;
  }

  /** createPreflight 记录一份计划与确认凭据；它不派发，也不启动任何程序。 */
  async createPreflight(
    assignmentId: string,
    input: { note?: string; bot_version_id?: string },
    revision: number,
  ): Promise<PreflightView> {
    const data = await this.request<{ preflight: PreflightView }>(
      "POST",
      `/api/v1/assignments/${encodeURIComponent(assignmentId)}/preflights`,
      input,
      { ifMatch: revision },
    );
    return data.preflight;
  }

  async getPreflight(preflightId: string): Promise<PreflightView> {
    const data = await this.request<{ preflight: PreflightView }>(
      "GET",
      `/api/v1/preflights/${encodeURIComponent(preflightId)}`,
    );
    return data.preflight;
  }

  /** dispatch 是一次已确认的派发：必须带预检凭据与摘要，且 confirmed 为真。 */
  async dispatch(
    assignmentId: string,
    input: { preflight_id: string; plan_digest: string; confirmed: boolean; resources?: string[] },
    revision?: number,
  ): Promise<DispatchView> {
    const data = await this.request<{ dispatch: DispatchView }>(
      "POST",
      `/api/v1/assignments/${encodeURIComponent(assignmentId)}/dispatches`,
      input,
      revision === undefined ? {} : { ifMatch: revision },
    );
    return data.dispatch;
  }

  async retryAssignment(
    assignmentId: string,
    input: {
      old_run_id: string;
      preflight_id: string;
      plan_digest: string;
      confirmed: boolean;
      resources?: string[];
    },
    revision?: number,
  ): Promise<DispatchView> {
    const data = await this.request<{ dispatch: DispatchView }>(
      "POST",
      `/api/v1/assignments/${encodeURIComponent(assignmentId)}/retries`,
      input,
      revision === undefined ? {} : { ifMatch: revision },
    );
    return data.dispatch;
  }

  async getRun(runId: string): Promise<RunView> {
    const data = await this.request<{ run: RunView }>("GET", `/api/v1/runs/${encodeURIComponent(runId)}`);
    return data.run;
  }

  /** reconcileRun 观察节点并记录结论；没有任何「强制释放」选项。 */
  async reconcileRun(runId: string): Promise<ReconciliationView> {
    const data = await this.request<{ reconciliation: ReconciliationView }>(
      "POST",
      `/api/v1/runs/${encodeURIComponent(runId)}/reconciliations`,
      {},
    );
    return data.reconciliation;
  }

  /** isolateRun 隔离一次执行：要再次确认风险，隔离不会自动清理也不会释放名额。 */
  async isolateRun(runId: string, reason: string, riskAcknowledged: boolean, revision?: number): Promise<IsolationResultView> {
    const data = await this.request<{ isolation: IsolationResultView }>(
      "POST",
      `/api/v1/runs/${encodeURIComponent(runId)}/isolations`,
      { reason, risk_acknowledged: riskAcknowledged },
      revision === undefined ? {} : { ifMatch: revision },
    );
    return data.isolation;
  }

  /**
   * stopRun 请求停止一次运行（#96）：terminate 终止进程，interrupt 只中断当前输入。
   * 必须带页面读到的运行修订（If-Match）；回执只是请求，是否已释放仍以服务端
   * 给出的 released 与后续状态为准。
   */
  async stopRun(
    runId: string,
    input: { action: RunStopAction; reason: string; revision?: number },
  ): Promise<StopRunResult> {
    const data = await this.request<StopRunResult>(
      "POST",
      `/api/v1/runs/${encodeURIComponent(runId)}/stop`,
      { action: input.action, reason: input.reason },
      input.revision === undefined ? {} : { ifMatch: input.revision },
    );
    return data;
  }

  /**
   * inspectRunWorktree 读取一次运行工作树的现场状态（#96）：只报告、不清理。
   * 不要求幂等键，也不带修订条件；命中不到工作树时由服务端以 404 说明。
   */
  async inspectRunWorktree(runId: string): Promise<RunWorktreeInspect> {
    const data = await this.request<RunWorktreeInspect>(
      "POST",
      `/api/v1/runs/${encodeURIComponent(runId)}/worktree-inspect`,
      {},
    );
    return data;
  }

  /**
   * cleanupRunWorktree 请求安全清理一次运行的工作树（#96）：必须带页面读到的
   * 运行修订（If-Match）；脏工作区或运行仍活跃时由服务端拒绝并说明原因。
   */
  async cleanupRunWorktree(
    runId: string,
    input: { reason: string; revision?: number },
  ): Promise<RunWorktreeCleanupResult> {
    const data = await this.request<RunWorktreeCleanupResult>(
      "POST",
      `/api/v1/runs/${encodeURIComponent(runId)}/worktree-cleanup`,
      { reason: input.reason },
      input.revision === undefined ? {} : { ifMatch: input.revision },
    );
    return data;
  }

  /**
   * releaseBotSlot 在隔离后单独确认释放该执行的 Bot 本地调度名额：
   * 它不释放原分工占用，也不释放执行本身，原进程仍可能在远端运行并计费。
   */
  async releaseBotSlot(
    runId: string,
    input: { reason: string; billing_risk_acknowledged: boolean },
  ): Promise<BotSlotReleaseView> {
    const data = await this.request<{ bot_slot_release: BotSlotReleaseView }>(
      "POST",
      `/api/v1/runs/${encodeURIComponent(runId)}/bot-slot-releases`,
      input,
    );
    return data.bot_slot_release;
  }

  /**
   * deliverFirstInstruction 请求服务端尝试投递一次首条任务指令（#98）：
   * 走既有写请求约定（CSRF + 幂等键），不带 If-Match。回执的 verdict / reasons /
   * detail 说明这次为什么发了或没发；一旦写下投递 claim，再调用只会读出记录，不会重发。
   */
  async deliverFirstInstruction(runId: string): Promise<DeliverFirstInstructionResult> {
    const data = await this.request<{ run?: RunView; instruction_delivery: FirstInstructionDeliveryView }>(
      "POST",
      `/api/v1/runs/${encodeURIComponent(runId)}/first-instruction-deliveries`,
      {},
    );
    return {
      ...(data.run ? { run: data.run } : {}),
      delivery: data.instruction_delivery,
    };
  }

  /** cancelTask 记下取消决定与停止意图；它不会自己停掉远端进程。 */
  async cancelTask(taskId: string, reason: string, revision: number): Promise<TaskCancelView> {
    const data = await this.request<{ task_cancel: TaskCancelView }>(
      "POST",
      `/api/v1/tasks/${encodeURIComponent(taskId)}/cancel`,
      { reason },
      { ifMatch: revision },
    );
    return data.task_cancel;
  }

  async createDelivery(
    assignmentId: string,
    input: {
      repo_id: string;
      commit_algorithm: string;
      commit_oid: string;
      summary: string;
      location_ref?: string;
    },
  ): Promise<{ delivery: DeliveryView; taskRevision: number | null; invalidatedEvidenceIds: string[] }> {
    const data = await this.request<{
      delivery: DeliveryView;
      task_revision?: number;
      invalidated_evidence_ids?: string[];
    }>("POST", `/api/v1/assignments/${encodeURIComponent(assignmentId)}/deliveries`, input);
    return {
      delivery: data.delivery,
      taskRevision: data.task_revision ?? null,
      invalidatedEvidenceIds: data.invalidated_evidence_ids ?? [],
    };
  }

  async reviewDelivery(
    deliveryId: string,
    decision: "pass" | "reject",
    reason: string,
  ): Promise<{ review: DeliveryReviewView; assignmentReviewState: string; taskRevision: number | null }> {
    const data = await this.request<{
      review: DeliveryReviewView;
      assignment_review_state: string;
      task_revision?: number;
    }>("POST", `/api/v1/deliveries/${encodeURIComponent(deliveryId)}/reviews`, { decision, reason });
    return {
      review: data.review,
      assignmentReviewState: data.assignment_review_state,
      taskRevision: data.task_revision ?? null,
    };
  }

  async acceptanceReview(taskId: string): Promise<AcceptanceReviewView> {
    return this.request<AcceptanceReviewView>(
      "GET",
      `/api/v1/tasks/${encodeURIComponent(taskId)}/acceptance-review`,
    );
  }

  /**
   * decideAcceptance 是人工验收：通过要带验收视图的 review_token，打回要说明
   * 原因。两者都必须带页面读到的任务修订。
   */
  async decideAcceptance(
    taskId: string,
    input: { decision: "pass" | "reject"; reason: string; review_token?: string },
    revision: number,
  ): Promise<{ acceptance: AcceptanceDecisionView; taskState: string }> {
    const data = await this.request<{ acceptance: AcceptanceDecisionView; task_state: string }>(
      "POST",
      `/api/v1/tasks/${encodeURIComponent(taskId)}/acceptance`,
      input,
      { ifMatch: revision },
    );
    return { acceptance: data.acceptance, taskState: data.task_state };
  }

  async reopenTask(taskId: string, reason: string, revision: number): Promise<{ task: TaskView; preservedSnapshotIds: string[] }> {
    const data = await this.request<{ task: TaskView; preserved_snapshot_ids?: string[] }>(
      "POST",
      `/api/v1/tasks/${encodeURIComponent(taskId)}/reopen`,
      { reason },
      { ifMatch: revision },
    );
    return { task: data.task, preservedSnapshotIds: data.preserved_snapshot_ids ?? [] };
  }

  /** acceptanceInputSuggestions 读取每条验收项的推荐输入与依据；不改动已保存的范围。 */
  async acceptanceInputSuggestions(
    taskId: string,
  ): Promise<{ suggestions: AcceptanceInputSuggestionView[]; taskRevision: number | null; basis: string }> {
    const data = await this.request<{
      suggestions?: AcceptanceInputSuggestionView[];
      task_revision?: number;
      basis?: string;
    }>("GET", `/api/v1/tasks/${encodeURIComponent(taskId)}/acceptance-input-suggestions`);
    return {
      suggestions: data.suggestions ?? [],
      taskRevision: data.task_revision ?? null,
      basis: data.basis ?? "",
    };
  }

  /** createCandidateSet 记录一版任务最终候选版本清单：必须带页面读到的任务修订。 */
  async createCandidateSet(taskId: string, input: CandidateSetInput, taskRevision: number): Promise<CandidateSetView> {
    const data = await this.request<{ candidate_set: CandidateSetView }>(
      "POST",
      `/api/v1/tasks/${encodeURIComponent(taskId)}/candidate-sets`,
      input,
      { ifMatch: taskRevision },
    );
    return data.candidate_set;
  }

  /** checkCandidateAvailability 记录某个候选版本在目标节点上是否可取得。 */
  async checkCandidateAvailability(
    candidateId: string,
    input: AvailabilityCheckInput,
  ): Promise<AvailabilityCheckView> {
    const data = await this.request<{ availability_check: AvailabilityCheckView }>(
      "POST",
      `/api/v1/candidates/${encodeURIComponent(candidateId)}/availability-checks`,
      input,
    );
    return data.availability_check;
  }

  /** checkDeliveryAvailability 记录某个交付版本在目标节点上是否可取得。 */
  async checkDeliveryAvailability(
    deliveryId: string,
    input: AvailabilityCheckInput,
  ): Promise<AvailabilityCheckView> {
    const data = await this.request<{ availability_check: AvailabilityCheckView }>(
      "POST",
      `/api/v1/deliveries/${encodeURIComponent(deliveryId)}/availability-checks`,
      input,
    );
    return data.availability_check;
  }

  /** createEvidence 登记一条验收证据，返回证据记录、新开的冲突 ID 与任务修订。 */
  async createEvidence(
    taskId: string,
    input: EvidenceInput,
  ): Promise<{ evidence: EvidenceView; conflictIds: string[]; taskRevision: number | null }> {
    const data = await this.request<{
      evidence: EvidenceView;
      conflict_ids?: string[];
      task_revision?: number;
    }>("POST", `/api/v1/tasks/${encodeURIComponent(taskId)}/evidence`, input);
    return {
      evidence: data.evidence,
      conflictIds: data.conflict_ids ?? [],
      taskRevision: data.task_revision ?? null,
    };
  }

  /** reviewEvidenceConflict 人工复核一条证据冲突：必须带页面读到的任务修订。 */
  async reviewEvidenceConflict(
    taskId: string,
    conflictId: string,
    input: ConflictReviewInput,
    taskRevision: number,
  ): Promise<EvidenceConflictView> {
    const data = await this.request<{ conflict: EvidenceConflictView }>(
      "POST",
      `/api/v1/tasks/${encodeURIComponent(taskId)}/evidence-conflicts/${encodeURIComponent(conflictId)}/reviews`,
      input,
      { ifMatch: taskRevision },
    );
    return data.conflict;
  }

  private async request<T>(
    method: string,
    path: string,
    body?: unknown,
    opts: { idempotent?: boolean; csrf?: boolean; signal?: AbortSignal; ifMatch?: number } = {},
  ): Promise<T> {
    const headers: Record<string, string> = { Accept: "application/json" };
    if (body !== undefined) headers["Content-Type"] = "application/json";
    if (opts.csrf !== false && this.csrf) headers["X-LuWu-CSRF"] = this.csrf;
    if (opts.idempotent !== false && method !== "GET") {
      headers["Idempotency-Key"] = nextIdempotencyKey();
    }
    // If-Match 只在调用方明确带上修订时才发：没有修订的写就是盲写，服务端会拒。
    if (opts.ifMatch !== undefined) headers["If-Match"] = String(opts.ifMatch);
    const resp = await this.fetchImpl(this.baseUrl + path, {
      method,
      headers,
      credentials: "same-origin",
      body: body === undefined ? undefined : JSON.stringify(body),
      signal: opts.signal,
    });
    const text = await resp.text();
    const parsed = text ? (JSON.parse(text) as Envelope<T> & { error?: ApiError }) : undefined;
    if (!resp.ok || (parsed && parsed.error)) {
      const error: ApiError = parsed?.error ?? {
        code: "NETWORK",
        message: `请求失败：${resp.status}`,
        retryable: true,
      };
      throw new ApiFailure(resp.status, error);
    }
    if (!parsed) throw new ApiFailure(resp.status, { code: "EMPTY", message: "响应为空", retryable: true });
    return parsed.data;
  }
}

let counter = 0;
/** nextIdempotencyKey 只在一次页面会话里递增；服务端按键去重。 */
export function nextIdempotencyKey(): string {
  counter += 1;
  return `web-${Date.now().toString(36)}-${counter}`;
}
