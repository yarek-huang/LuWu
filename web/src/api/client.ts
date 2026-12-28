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
  }[];
  created_at?: number;
  updated_at?: number;
};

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

export type RepositoryView = {
  id: string;
  project_id: string;
  logical_key: string;
  default_baseline?: string | null;
  revision: number;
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
  reported_by?: string | null;
  note?: string;
  observed_at: number;
  recorded_at: number;
};

export type NodeCheckResult = {
  check: CapabilityView;
  trusted: boolean;
  identity_state: string;
  note?: string;
};

// --------------------------------------------------- 托管接入与分发（#60）

/**
 * 托管接入的软件包项：服务端可能给出裸名字符串，也可能带描述的对象；
 * 前端只取名字，其余字段不参与判断（normalizePackages 归一）。
 */
export type ManagedPackageView =
  | string
  | { name?: string; package?: string; id?: string; label?: string; description?: string };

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
 */
export type ManagedNodesView = {
  enabled: boolean;
  profiles: ManagedNodeProfileView[];
  jobs: ProvisionJobView[];
  packages: string[];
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
export function normalizePackages(raw: ManagedPackageView[] | undefined): string[] {
  if (!Array.isArray(raw)) return [];
  const out: string[] = [];
  for (const item of raw) {
    const name =
      typeof item === "string" ? item : item?.name ?? item?.package ?? item?.id ?? item?.label ?? "";
    const trimmed = typeof name === "string" ? name.trim() : "";
    if (trimmed !== "" && !out.includes(trimmed)) out.push(trimmed);
  }
  return out;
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
  prerequisites: PrerequisiteView[];
  created_at: number;
  updated_at: number;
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
  worktree?: { branch: string; canonical_path: string; state: string; head_oid?: string; detail?: string };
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

// ------------------------------------------------------------- 交付与验收

export type DeliveryView = {
  id: string;
  assignment_id: string;
  task_id: string;
  repo_id: string;
  commit_algorithm: string;
  commit_oid: string;
  summary: string;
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

  async listProjects(): Promise<{ projects: ProjectView[]; workspaceId: string }> {
    const data = await this.request<{ projects: ProjectView[]; workspace_id: string }>("GET", "/api/v1/projects");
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

  async listRepositories(projectId: string): Promise<RepositoryView[]> {
    const data = await this.request<{ repositories: RepositoryView[] }>(
      "GET",
      `/api/v1/projects/${encodeURIComponent(projectId)}/repositories`,
    );
    return data.repositories ?? [];
  }

  async createRepository(projectId: string, logicalKey: string, defaultBaseline: string): Promise<RepositoryView> {
    const body: Record<string, unknown> = { logical_key: logicalKey };
    if (defaultBaseline.trim() !== "") body["default_baseline"] = defaultBaseline.trim();
    const data = await this.request<{ repository: RepositoryView }>(
      "POST",
      `/api/v1/projects/${encodeURIComponent(projectId)}/repositories`,
      body,
    );
    return data.repository;
  }

  // ------------------------------------------------------------------ 节点

  async listNodes(): Promise<NodeView[]> {
    const data = await this.request<{ nodes: NodeView[] }>("GET", "/api/v1/nodes");
    return data.nodes ?? [];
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
      packages?: ManagedPackageView[];
    }>("GET", "/api/v1/managed-nodes");
    return {
      enabled: data.enabled === true,
      profiles: Array.isArray(data.profiles) ? data.profiles : [],
      jobs: (Array.isArray(data.jobs) ? data.jobs : []).map(normalizeProvisionJob),
      packages: normalizePackages(data.packages),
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

  // ------------------------------------------------------------- 绑定与 Bot

  async listBindings(projectId: string): Promise<BindingView[]> {
    const data = await this.request<{ bindings: BindingView[] }>(
      "GET",
      `/api/v1/projects/${encodeURIComponent(projectId)}/bindings`,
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

  async listBots(projectId: string): Promise<BotView[]> {
    const data = await this.request<{ bots: BotView[] }>(
      "GET",
      `/api/v1/projects/${encodeURIComponent(projectId)}/bots`,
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
