// 实时业务事件流总线：后端一次性票据 WebSocket（/api/v1/events/ws）实时推送，
// 任何一步不可用（替身客户端没有 eventsTicket、环境没有 WebSocket、取票失败、
// 握手被拒、连接断开）都无缝降级到既有的增量轮询 client.eventsAfter(cursor)，
// 外壳与各子页面共用同一份游标与同一条订阅通道。
//
// 协议严格对齐 internal/httpapi/streams.go：
//   取票  POST /api/v1/streams/tickets { kind: "events" } → { ticket: { ticket, path } }
//   握手  ws(s)://<host><path>?ticket=<ticket>&after=<cursor>
//   帧    { type: "ready", cursor }                       连接就绪，游标只进不退
//         { type: "event", seq, event: { seq, kind, object_id?, payload?, created_at? } }
//
// 断线重连按 1s → 2s → 5s（上限）指数退避；等待重连期间兜底轮询一直开着，
// 所以断线不会漏事件。同一宏任务里连续到达的事件帧合并成一次微任务广播，
// 一次突发只触发一次重刷。卸载 / 禁用时立刻 abort 在途取票、关闭 socket、
// 清掉全部定时器与微任务队列。

import {
  createContext,
  createElement,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactElement,
  type ReactNode,
} from "react";

export type EventStreamMode = "live" | "polling" | "reconnecting";

export type BusinessEvent = {
  seq?: number;
  kind: string;
  object_id?: string;
  payload?: Record<string, unknown>;
  created_at?: number;
};

export type BusinessEventBatch = {
  cursor: number;
  kinds: string[];
  events: BusinessEvent[];
};

export type EventTicket = {
  ticket?: string;
  path?: string;
};

export type EventAfterPage = {
  kinds?: string[];
  cursor?: number;
};

/** EventClientLike 只描述事件总线用到的两个方法：替身客户端缺哪个就走降级路径。 */
export type EventClientLike = {
  eventsTicket?: (signal?: AbortSignal) => Promise<EventTicket>;
  eventsAfter?: (after: number) => Promise<EventAfterPage>;
};

/** EventSocketLike 是 WebSocket 的最小面，测试可换成假实现。 */
export type EventSocketLike = {
  close(): void;
  onopen: ((ev: unknown) => void) | null;
  onmessage: ((ev: { data: unknown }) => void) | null;
  onclose: ((ev: unknown) => void) | null;
  onerror: ((ev: unknown) => void) | null;
  readyState?: number;
};

export type EventSocketFactory = (url: string) => EventSocketLike;

export const EVENTS_WS_PATH = "/api/v1/events/ws";
export const DEFAULT_POLL_INTERVAL_MS = 5000;
export const DEFAULT_RETRY_DELAYS_MS: readonly number[] = [1000, 2000, 5000];

export type EventStreamOptions = {
  client: EventClientLike | null | undefined;
  onBatch: (batch: BusinessEventBatch) => void;
  onMode?: (mode: EventStreamMode) => void;
  socketFactory?: EventSocketFactory;
  pollIntervalMs?: number;
  retryDelaysMs?: readonly number[];
  initialCursor?: number;
  /** cursorRef 指向外壳已知的事件游标（如收件箱读取到的 cursor）：作为轮询 / 重连的游标下限。 */
  cursorRef?: { readonly current: number };
};

function nonNegative(value: unknown): number {
  return typeof value === "number" && Number.isFinite(value) && value > 0 ? Math.trunc(value) : 0;
}

function finiteNumber(value: unknown): number | null {
  return typeof value === "number" && Number.isFinite(value) ? value : null;
}

function positiveOr(value: number | undefined, fallback: number): number {
  return typeof value === "number" && Number.isFinite(value) && value > 0 ? value : fallback;
}

function scheduleMicrotask(fn: () => void): void {
  if (typeof queueMicrotask === "function") queueMicrotask(fn);
  else void Promise.resolve().then(fn);
}

/** buildEventsWsUrl 把票据、路径与游标拼成同源 WS 地址；path 已带查询串时用 & 续接。 */
export function buildEventsWsUrl(path: string, ticket: string, after: number): string {
  const query = `ticket=${encodeURIComponent(ticket)}&after=${nonNegative(after)}`;
  const trimmed = path.trim();
  const sep = trimmed.includes("?") ? "&" : "?";
  if (/^wss?:\/\//i.test(trimmed)) return `${trimmed}${sep}${query}`;
  const normalized = trimmed.startsWith("/") ? trimmed : `/${trimmed}`;
  let base = "";
  if (typeof window !== "undefined" && window.location) {
    const proto = window.location.protocol === "https:" ? "wss:" : "ws:";
    base = `${proto}//${window.location.host}`;
  }
  return `${base}${normalized}${sep}${query}`;
}

/** normalizeEvent 把服务端帧里的 event 收敛成标准业务事件；缺 kind 的帧不作数。 */
function normalizeEvent(raw: unknown, seqHint: number | null): BusinessEvent | null {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  const r = raw as Record<string, unknown>;
  if (typeof r.kind !== "string" || r.kind === "") return null;
  const event: BusinessEvent = { kind: r.kind };
  const seq = finiteNumber(r.seq) ?? seqHint;
  if (seq !== null) event.seq = seq;
  if (typeof r.object_id === "string") event.object_id = r.object_id;
  if (r.payload && typeof r.payload === "object" && !Array.isArray(r.payload)) {
    event.payload = r.payload as Record<string, unknown>;
  }
  const created = finiteNumber(r.created_at);
  if (created !== null) event.created_at = created;
  return event;
}

type PendingBatch = {
  cursor: number;
  kinds: string[];
  seenKinds: Set<string>;
  events: BusinessEvent[];
};

export class EventStreamController {
  private readonly client: EventClientLike | null;
  private readonly pollIntervalMs: number;
  private readonly retryDelaysMs: readonly number[];

  private stopped = true;
  private mode: EventStreamMode = "polling";
  private cursor = 0;
  /** generation 是「这一次连接」的代号：换代之后旧连接迟到的回调一律作废。 */
  private generation = 0;
  private polling = false;
  private pollTimer: ReturnType<typeof setInterval> | null = null;
  private pollInFlight = false;
  private retryAttempt = 0;
  private retryTimer: ReturnType<typeof setTimeout> | null = null;
  private ticketAbort: AbortController | null = null;
  private socket: EventSocketLike | null = null;
  private pending: PendingBatch | null = null;
  private flushQueued = false;

  constructor(private readonly options: EventStreamOptions) {
    this.client = options.client ?? null;
    this.pollIntervalMs = positiveOr(options.pollIntervalMs, DEFAULT_POLL_INTERVAL_MS);
    this.retryDelaysMs =
      options.retryDelaysMs && options.retryDelaysMs.length > 0
        ? options.retryDelaysMs
        : DEFAULT_RETRY_DELAYS_MS;
  }

  get currentMode(): EventStreamMode {
    return this.mode;
  }

  get currentCursor(): number {
    return this.cursor;
  }

  /** start 开始同步：有票据与 WebSocket 就走实时流（同时先开兜底轮询），否则静默走增量轮询。 */
  start(): void {
    if (!this.stopped) return;
    this.stopped = false;
    this.cursor = nonNegative(this.options.initialCursor);
    this.retryAttempt = 0;
    const client = this.client;
    const hasTicket = Boolean(client && typeof client.eventsTicket === "function");
    const factory = hasTicket ? this.resolveSocketFactory() : null;
    if (!client || !hasTicket || !factory) {
      // 替身客户端没有 eventsTicket，或环境里没有 WebSocket：不取票、不报错，直接轮询。
      this.startPolling();
      this.setMode("polling");
      return;
    }
    // 兜底轮询先开着：握手期间与任何一次断线期间都不会漏事件，收到 ready 即停。
    this.startPolling();
    this.setMode("reconnecting");
    this.connect();
  }

  /** stop 彻底收尾：作废在途取票、关 socket、清掉所有定时器与待广播批次。 */
  stop(): void {
    this.stopped = true;
    this.generation += 1;
    this.abortTicket();
    this.detachSocket();
    this.stopPolling();
    this.clearRetry();
    this.pending = null;
    this.flushQueued = false;
    this.pollInFlight = false;
    this.retryAttempt = 0;
  }

  private resolveSocketFactory(): EventSocketFactory | null {
    if (this.options.socketFactory) return this.options.socketFactory;
    const ctor = (globalThis as { WebSocket?: new (url: string) => unknown }).WebSocket;
    if (typeof ctor !== "function") return null;
    return (url: string) => new ctor(url) as unknown as EventSocketLike;
  }

  private setMode(next: EventStreamMode): void {
    if (this.mode === next) return;
    this.mode = next;
    this.options.onMode?.(next);
  }

  /** effectiveCursor 取本控制器游标与外壳游标的较大者：不重读外壳已经反映过的事件。 */
  private effectiveCursor(): number {
    const hint = this.options.cursorRef?.current;
    return Math.max(this.cursor, nonNegative(hint));
  }

  private connect(): void {
    if (this.stopped) return;
    const client = this.client;
    const factory = this.resolveSocketFactory();
    if (!client || typeof client.eventsTicket !== "function" || !factory) {
      this.startPolling();
      this.setMode("polling");
      return;
    }
    const gen = ++this.generation;
    this.abortTicket();
    const abort = new AbortController();
    this.ticketAbort = abort;
    let request: Promise<EventTicket>;
    try {
      request = Promise.resolve(client.eventsTicket(abort.signal));
    } catch {
      this.ticketAbort = null;
      this.beginReconnect(gen);
      return;
    }
    void request.then(
      (ticket) => {
        if (this.stopped || gen !== this.generation) return;
        this.ticketAbort = null;
        const credential = ticket && typeof ticket.ticket === "string" ? ticket.ticket : "";
        if (credential === "") {
          // 服务端没给票据（已消费 / 过期 / 被拒）：按断线处理，等退避后再取新票。
          this.beginReconnect(gen);
          return;
        }
        const path = ticket && typeof ticket.path === "string" && ticket.path.trim() !== "" ? ticket.path : EVENTS_WS_PATH;
        this.openSocket(gen, factory, buildEventsWsUrl(path, credential, this.effectiveCursor()));
      },
      () => {
        if (this.stopped || gen !== this.generation) return;
        this.ticketAbort = null;
        this.beginReconnect(gen);
      },
    );
  }

  private openSocket(gen: number, factory: EventSocketFactory, url: string): void {
    let socket: EventSocketLike;
    try {
      socket = factory(url);
    } catch {
      this.beginReconnect(gen);
      return;
    }
    this.socket = socket;
    socket.onmessage = (event) => {
      if (this.stopped || gen !== this.generation) return;
      this.handleMessage(event?.data);
    };
    const drop = () => {
      if (this.stopped || gen !== this.generation) return;
      this.beginReconnect(gen);
    };
    socket.onerror = drop;
    socket.onclose = drop;
  }

  private handleMessage(raw: unknown): void {
    if (typeof raw !== "string") return;
    let frame: unknown;
    try {
      frame = JSON.parse(raw);
    } catch {
      return;
    }
    if (!frame || typeof frame !== "object") return;
    const msg = frame as { type?: unknown; seq?: unknown; cursor?: unknown; event?: unknown };
    if (msg.type === "ready") {
      const cursor = finiteNumber(msg.cursor);
      if (cursor !== null) this.cursor = Math.max(this.cursor, cursor);
      this.onLive();
      return;
    }
    if (msg.type === "event") {
      const seq = finiteNumber(msg.seq);
      const event = normalizeEvent(msg.event, seq);
      if (!event) return;
      const advance = seq ?? finiteNumber(event.seq);
      if (advance !== null) this.cursor = Math.max(this.cursor, advance);
      this.enqueue(event);
      return;
    }
    // 其它帧（错误说明等）不改变游标，由服务端关流触发重连。
  }

  /** onLive 收到 ready 帧：停兜底轮询、退避清零、状态置 live。 */
  private onLive(): void {
    this.stopPolling();
    this.clearRetry();
    this.retryAttempt = 0;
    this.setMode("live");
  }

  /** beginReconnect 断线收尾：作废这一代连接、开着兜底轮询、按指数退避预约下一次取票。 */
  private beginReconnect(gen: number): void {
    if (this.stopped || gen !== this.generation) return;
    this.generation += 1;
    this.abortTicket();
    this.detachSocket();
    if (this.stopped) return;
    this.startPolling();
    this.setMode("reconnecting");
    const delays = this.retryDelaysMs;
    const delay = delays[Math.min(this.retryAttempt, delays.length - 1)] ?? DEFAULT_POLL_INTERVAL_MS;
    this.retryAttempt += 1;
    this.clearRetry();
    this.retryTimer = setTimeout(() => {
      this.retryTimer = null;
      if (this.stopped) return;
      this.connect();
    }, delay);
  }

  private abortTicket(): void {
    const abort = this.ticketAbort;
    this.ticketAbort = null;
    if (abort && !abort.signal.aborted) abort.abort();
  }

  private detachSocket(): void {
    const socket = this.socket;
    this.socket = null;
    if (!socket) return;
    socket.onopen = null;
    socket.onmessage = null;
    socket.onclose = null;
    socket.onerror = null;
    try {
      socket.close();
    } catch {
      // 已经关掉或从未连上：关闭失败不影响状态。
    }
  }

  private clearRetry(): void {
    if (this.retryTimer === null) return;
    clearTimeout(this.retryTimer);
    this.retryTimer = null;
  }

  private startPolling(): void {
    if (this.stopped || this.polling) return;
    const client = this.client;
    if (!client || typeof client.eventsAfter !== "function") return;
    this.polling = true;
    this.pollTimer = setInterval(() => {
      void this.pollOnce();
    }, this.pollIntervalMs);
  }

  private stopPolling(): void {
    this.polling = false;
    if (this.pollTimer === null) return;
    clearInterval(this.pollTimer);
    this.pollTimer = null;
  }

  private async pollOnce(): Promise<void> {
    if (this.stopped || !this.polling || this.pollInFlight) return;
    const client = this.client;
    if (!client || typeof client.eventsAfter !== "function") return;
    const asked = this.effectiveCursor();
    this.pollInFlight = true;
    try {
      const page = await client.eventsAfter(asked);
      // 等响应期间停了轮询（连上了实时流 / 已卸载）：结果作废，不补发。
      if (this.stopped || !this.polling) return;
      const cursor = page ? finiteNumber(page.cursor) : null;
      if (cursor === null || cursor <= asked) return;
      this.cursor = Math.max(this.cursor, cursor);
      const kinds = Array.isArray(page?.kinds)
        ? page.kinds.filter((kind): kind is string => typeof kind === "string" && kind !== "")
        : [];
      this.emit({ cursor: this.cursor, kinds: uniqueKinds(kinds), events: [] });
    } catch {
      // 静默容错：读不到就保持当前游标，下一轮再试。
    } finally {
      this.pollInFlight = false;
    }
  }

  private enqueue(event: BusinessEvent): void {
    if (!this.pending) {
      this.pending = { cursor: this.cursor, kinds: [], seenKinds: new Set<string>(), events: [] };
    }
    const batch = this.pending;
    batch.cursor = Math.max(batch.cursor, this.cursor);
    batch.events.push(event);
    if (!batch.seenKinds.has(event.kind)) {
      batch.seenKinds.add(event.kind);
      batch.kinds.push(event.kind);
    }
    if (this.flushQueued) return;
    this.flushQueued = true;
    scheduleMicrotask(() => this.flush());
  }

  private flush(): void {
    this.flushQueued = false;
    const batch = this.pending;
    this.pending = null;
    if (this.stopped || !batch) return;
    if (batch.events.length === 0 && batch.kinds.length === 0) return;
    this.emit({ cursor: batch.cursor, kinds: batch.kinds, events: batch.events });
  }

  private emit(batch: BusinessEventBatch): void {
    if (this.stopped) return;
    this.options.onBatch(batch);
  }
}

function uniqueKinds(kinds: string[]): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const kind of kinds) {
    if (seen.has(kind)) continue;
    seen.add(kind);
    out.push(kind);
  }
  return out;
}

// ------------------------------------------------------------------ React 接线

type EventBusContextValue = {
  mode: EventStreamMode;
  subscribe: (listener: (batch: BusinessEventBatch) => void) => () => void;
};

// 未包在 Provider 内时（子组件单独在单测里渲染）：默认 polling、订阅是安全的空操作。
const EventBusContext = createContext<EventBusContextValue>({
  mode: "polling",
  subscribe: () => () => undefined,
});

export type EventBusProviderProps = {
  client: EventClientLike | null;
  children?: ReactNode;
  enabled?: boolean;
  socketFactory?: EventSocketFactory;
  pollIntervalMs?: number;
  retryDelaysMs?: readonly number[];
  cursorRef?: { readonly current: number };
  /** onBatch 是外壳自己的订阅入口：任何业务事件批次都会先到这里。 */
  onBatch?: (batch: BusinessEventBatch) => void;
};

/** EventBusProvider 拥有唯一的事件流控制器，并把连接状态与订阅通道下发给子页面。 */
export function EventBusProvider(props: EventBusProviderProps): ReactElement {
  const { client, enabled = true, socketFactory, pollIntervalMs, retryDelaysMs, cursorRef, children } = props;
  const [mode, setMode] = useState<EventStreamMode>("polling");
  const listenersRef = useRef(new Set<(batch: BusinessEventBatch) => void>());
  const onBatchRef = useRef(props.onBatch);
  onBatchRef.current = props.onBatch;

  const subscribe = useMemo(
    () => (listener: (batch: BusinessEventBatch) => void) => {
      const listeners = listenersRef.current;
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    [],
  );

  useEffect(() => {
    if (!enabled || !client) {
      setMode("polling");
      return;
    }
    const controller = new EventStreamController({
      client,
      socketFactory,
      pollIntervalMs,
      retryDelaysMs,
      cursorRef,
      onMode: (next) => setMode(next),
      onBatch: (batch) => {
        for (const listener of Array.from(listenersRef.current)) {
          try {
            listener(batch);
          } catch {
            // 单个订阅者出错不影响其它订阅者，也不影响外壳自己的刷新。
          }
        }
        try {
          onBatchRef.current?.(batch);
        } catch {
          // 外壳刷新失败不打断事件流。
        }
      },
    });
    controller.start();
    return () => {
      controller.stop();
      setMode("polling");
    };
  }, [client, enabled, socketFactory, pollIntervalMs, retryDelaysMs, cursorRef]);

  const value = useMemo<EventBusContextValue>(() => ({ mode, subscribe }), [mode, subscribe]);

  // 本文件是 .ts（不是 .tsx）：用 createElement 而不是 JSX 渲染 Provider。
  return createElement(EventBusContext.Provider, { value }, children ?? null);
}

/** useEventStreamMode 返回当前连接状态：live / polling / reconnecting。 */
export function useEventStreamMode(): EventStreamMode {
  return useContext(EventBusContext).mode;
}

/**
 * useBusinessEvents 订阅业务事件批次。prefixes 给出时只把 kind 匹配的批次交给回调：
 * 匹配规则是 kind === prefix 或 kind.startsWith(prefix)（如 ["project.", "block."]）。
 */
export function useBusinessEvents(
  onBatch: (batch: BusinessEventBatch) => void,
  prefixes?: string[],
): void {
  const handlerRef = useRef(onBatch);
  handlerRef.current = onBatch;
  const { subscribe } = useContext(EventBusContext);
  const prefixKey = prefixes && prefixes.length > 0 ? prefixes.join("\u0000") : "";

  useEffect(() => {
    const wanted = prefixKey === "" ? [] : prefixKey.split("\u0000");
    return subscribe((batch) => {
      if (wanted.length > 0) {
        const matched = batch.kinds.some((kind) =>
          wanted.some((prefix) => kind === prefix || kind.startsWith(prefix)),
        );
        if (!matched) return;
      }
      handlerRef.current(batch);
    });
  }, [subscribe, prefixKey]);
}
