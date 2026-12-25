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
  acceptance_items: {
    item_id: string;
    stable_key: string;
    text: string;
    required: boolean;
    verification_method: string;
  }[];
  assignments: {
    id: string;
    bot_id: string;
    required: boolean;
    goal?: string;
    review_state?: string;
  }[];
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

  private async request<T>(
    method: string,
    path: string,
    body?: unknown,
    opts: { idempotent?: boolean; csrf?: boolean; signal?: AbortSignal } = {},
  ): Promise<T> {
    const headers: Record<string, string> = { Accept: "application/json" };
    if (body !== undefined) headers["Content-Type"] = "application/json";
    if (opts.csrf !== false && this.csrf) headers["X-LuWu-CSRF"] = this.csrf;
    if (opts.idempotent !== false && method !== "GET") {
      headers["Idempotency-Key"] = nextIdempotencyKey();
    }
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
