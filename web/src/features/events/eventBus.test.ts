import { act, render, waitFor } from "@testing-library/react";
import { createElement } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";

import {
  EVENTS_WS_PATH,
  EventBusProvider,
  EventStreamController,
  buildEventsWsUrl,
  useBusinessEvents,
  useEventStreamMode,
  type BusinessEventBatch,
  type EventAfterPage,
  type EventClientLike,
  type EventSocketLike,
  type EventStreamMode,
  type EventTicket,
} from "./eventBus";

/** FakeSocket 是 WebSocket 的最小替身：测试用 push 推服务端帧，用 serverClose / fail 模拟断线。 */
class FakeSocket implements EventSocketLike {
  readyState = 1;
  closed = false;
  onopen: ((ev: unknown) => void) | null = null;
  onmessage: ((ev: { data: unknown }) => void) | null = null;
  onclose: ((ev: unknown) => void) | null = null;
  onerror: ((ev: unknown) => void) | null = null;

  constructor(readonly url: string) {}

  close(): void {
    this.closed = true;
    this.readyState = 3;
  }

  push(frame: Record<string, unknown>): void {
    this.onmessage?.({ data: JSON.stringify(frame) });
  }

  /** serverClose / fail 模拟服务端或网络侧断开（不是客户端自己关的）。 */
  serverClose(): void {
    this.readyState = 3;
    this.onclose?.({});
  }

  fail(): void {
    this.onerror?.({});
  }
}

type Harness = {
  sockets: FakeSocket[];
  urls: string[];
  batches: BusinessEventBatch[];
  modes: EventStreamMode[];
  controller: EventStreamController;
  eventsTicket: ReturnType<typeof vi.fn>;
  eventsAfter: ReturnType<typeof vi.fn>;
};

function makeController(options: {
  eventsTicket?: ReturnType<typeof vi.fn>;
  eventsAfter?: ReturnType<typeof vi.fn>;
  pollIntervalMs?: number;
  retryDelaysMs?: readonly number[];
  cursorRef?: { readonly current: number };
  initialCursor?: number;
  factoryThrows?: boolean;
} = {}): Harness {
  const sockets: FakeSocket[] = [];
  const urls: string[] = [];
  const batches: BusinessEventBatch[] = [];
  const modes: EventStreamMode[] = [];
  const eventsTicket =
    options.eventsTicket ??
    vi.fn(async (_signal?: AbortSignal): Promise<EventTicket> => ({
      ticket: "tk-1",
      path: EVENTS_WS_PATH,
    }));
  const eventsAfter =
    options.eventsAfter ?? vi.fn(async (after: number): Promise<EventAfterPage> => ({ kinds: [], cursor: after }));
  const client: EventClientLike = { eventsTicket, eventsAfter };
  const controller = new EventStreamController({
    client,
    pollIntervalMs: options.pollIntervalMs,
    retryDelaysMs: options.retryDelaysMs,
    cursorRef: options.cursorRef,
    initialCursor: options.initialCursor,
    onBatch: (batch) => batches.push(batch),
    onMode: (mode) => modes.push(mode),
    socketFactory: (url) => {
      if (options.factoryThrows) throw new Error("socket unavailable");
      const socket = new FakeSocket(url);
      sockets.push(socket);
      urls.push(url);
      return socket;
    },
  });
  return { sockets, urls, batches, modes, controller, eventsTicket, eventsAfter };
}

const flush = async (): Promise<void> => {
  await Promise.resolve();
  await Promise.resolve();
};

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("eventBus 地址与取票握手", () => {
  it("buildEventsWsUrl 拼接同源 WS 地址：票据编码、携带 after，路径已带查询串时用 & 续接", () => {
    const sameOrigin = buildEventsWsUrl(EVENTS_WS_PATH, "a b&c", 12);
    expect(sameOrigin).toMatch(/^ws:\/\/[^/]+\/api\/v1\/events\/ws\?ticket=a%20b%26c&after=12$/);
    expect(buildEventsWsUrl("/api/v1/events/ws?x=1", "tk", 0)).toMatch(
      /\/api\/v1\/events\/ws\?x=1&ticket=tk&after=0$/,
    );
    expect(buildEventsWsUrl("wss://example.test/ws", "tk", 3)).toBe("wss://example.test/ws?ticket=tk&after=3");
    expect(buildEventsWsUrl("events/ws", "tk", -5)).toMatch(/\/events\/ws\?ticket=tk&after=0$/);
  });

  it("取票后连 /events/ws：ready 进 live 并同步游标，event 帧实时广播、推进游标，live 后不再轮询", async () => {
    vi.useFakeTimers();
    const h = makeController();
    h.controller.start();
    expect(h.controller.currentMode).toBe("reconnecting");
    expect(h.modes).toEqual(["reconnecting"]);

    await vi.advanceTimersByTimeAsync(0);
    expect(h.eventsTicket).toHaveBeenCalledTimes(1);
    expect(h.eventsTicket.mock.calls[0]?.[0]).toBeInstanceOf(AbortSignal);
    expect(h.sockets).toHaveLength(1);
    expect(h.urls[0]).toMatch(/^ws:\/\/[^/]+\/api\/v1\/events\/ws\?ticket=tk-1&after=0$/);

    // ready：游标只进不退，状态切 live。
    h.sockets[0]!.push({ type: "ready", cursor: 0 });
    expect(h.controller.currentMode).toBe("live");
    expect(h.controller.currentCursor).toBe(0);
    expect(h.batches).toHaveLength(0);

    // 服务端推一条业务事件：微任务后广播，游标推进到 seq。
    h.sockets[0]!.push({
      type: "event",
      seq: 4,
      event: { seq: 4, kind: "block.opened", object_id: "blk-1", payload: { kind: "agent_permission" }, created_at: 100 },
    });
    expect(h.batches).toHaveLength(0);
    await flush();
    expect(h.batches).toEqual([
      {
        cursor: 4,
        kinds: ["block.opened"],
        events: [
          { seq: 4, kind: "block.opened", object_id: "blk-1", payload: { kind: "agent_permission" }, created_at: 100 },
        ],
      },
    ]);
    expect(h.controller.currentCursor).toBe(4);

    // ready 之后兜底轮询已停：过 5 秒、10 秒都不会再调 eventsAfter。
    await vi.advanceTimersByTimeAsync(10000);
    expect(h.eventsAfter).not.toHaveBeenCalled();
    expect(h.controller.currentMode).toBe("live");

    // 迟到的旧游标 ready 不会把游标拉回去。
    h.sockets[0]!.push({ type: "ready", cursor: 1 });
    expect(h.controller.currentCursor).toBe(4);

    h.controller.stop();
  });

  it("同一宏任务内的突发连续事件帧合并成一次微任务广播（kind 去重、游标取最大）", async () => {
    vi.useFakeTimers();
    const h = makeController();
    h.controller.start();
    await vi.advanceTimersByTimeAsync(0);
    const socket = h.sockets[0]!;
    socket.push({ type: "ready", cursor: 0 });

    socket.push({ type: "event", seq: 5, event: { seq: 5, kind: "project.updated", object_id: "proj-1" } });
    socket.push({ type: "event", seq: 6, event: { seq: 6, kind: "block.opened", object_id: "blk-1" } });
    socket.push({ type: "event", seq: 7, event: { seq: 7, kind: "project.updated", object_id: "proj-2" } });
    // 还没到微任务：一帧都没广播出去。
    expect(h.batches).toHaveLength(0);

    await flush();
    expect(h.batches).toHaveLength(1);
    expect(h.batches[0]!.cursor).toBe(7);
    expect(h.batches[0]!.kinds).toEqual(["project.updated", "block.opened"]);
    expect(h.batches[0]!.events.map((ev) => ev.seq)).toEqual([5, 6, 7]);
    expect(h.controller.currentCursor).toBe(7);

    // 没有 event 体的帧与坏 JSON 都不作数。
    socket.push({ type: "event", seq: 8 });
    socket.onmessage?.({ data: "not json" });
    socket.onmessage?.({ data: 42 });
    await flush();
    expect(h.batches).toHaveLength(1);
    expect(h.controller.currentCursor).toBe(7);

    h.controller.stop();
  });

  it("取票失败 / 空票据 / 取票抛错都按断线退避，不打开 socket", async () => {
    vi.useFakeTimers();
    const eventsTicket = vi.fn(async (_signal?: AbortSignal): Promise<EventTicket> => {
      throw new Error("boom");
    });
    const h = makeController({ eventsTicket });
    h.controller.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(h.controller.currentMode).toBe("reconnecting");
    expect(h.sockets).toHaveLength(0);

    // 1000ms 后重试。
    await vi.advanceTimersByTimeAsync(999);
    expect(eventsTicket).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(eventsTicket).toHaveBeenCalledTimes(2);

    // 返回空票据同上，不建 socket。
    eventsTicket.mockImplementation(async () => ({ ticket: "", path: EVENTS_WS_PATH }));
    await vi.advanceTimersByTimeAsync(2000);
    expect(eventsTicket).toHaveBeenCalledTimes(3);
    expect(h.sockets).toHaveLength(0);
    expect(h.controller.currentMode).toBe("reconnecting");
    h.controller.stop();
  });
});

describe("eventBus 断线重连与轮询兜底", () => {
  it("WS 断开后按 1s 退避重连，同一连接迟到的 onclose 不重复排重连，期间 eventsAfter 兜底轮询推进游标", async () => {
    vi.useFakeTimers();
    const eventsAfter = vi.fn(async (after: number): Promise<EventAfterPage> => {
      if (after < 10) return { kinds: ["block.resolved"], cursor: 10 };
      return { kinds: [], cursor: after };
    });
    const h = makeController({ eventsAfter });
    h.controller.start();
    await vi.advanceTimersByTimeAsync(0);
    const first = h.sockets[0]!;
    first.push({ type: "ready", cursor: 0 });
    first.push({ type: "event", seq: 2, event: { seq: 2, kind: "block.opened" } });
    await flush();
    expect(h.controller.currentCursor).toBe(2);
    expect(h.controller.currentMode).toBe("live");

    // 服务端断开（onerror）：状态立刻置为 reconnecting，旧连接被摘掉回调并关闭。
    first.fail();
    expect(h.controller.currentMode).toBe("reconnecting");
    expect(first.closed).toBe(true);
    expect(first.onmessage).toBeNull();
    // 同一连接迟到的 onclose：这一代已作废，不重复排重连。
    first.onclose?.({});
    await vi.advanceTimersByTimeAsync(999);
    expect(h.eventsTicket).toHaveBeenCalledTimes(1);

    // 兜底轮询：5 秒一次，用最新游标读增量，派发 kinds 批次（events 为空）。
    expect(h.eventsAfter).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1);
    expect(h.eventsTicket).toHaveBeenCalledTimes(2);
    expect(h.sockets).toHaveLength(2);
    await vi.advanceTimersByTimeAsync(3999);
    expect(h.eventsAfter).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1);
    expect(h.eventsAfter).toHaveBeenCalledWith(2);
    expect(h.batches[h.batches.length - 1]).toEqual({ cursor: 10, kinds: ["block.resolved"], events: [] });
    expect(h.controller.currentCursor).toBe(10);

    h.controller.stop();
  });

  it("退避节拍精确为 1000 → 2000 → 5000 → 5000，新连接 ready 后恢复 live 且停止兜底轮询", async () => {
    vi.useFakeTimers();
    const eventsAfter = vi.fn(async (after: number): Promise<EventAfterPage> => ({ kinds: [], cursor: after }));
    const eventsTicket = vi.fn(async (_signal?: AbortSignal): Promise<EventTicket> => ({
      ticket: `tk-${eventsTicket.mock.calls.length}`,
      path: EVENTS_WS_PATH,
    }));
    const h = makeController({ eventsTicket, eventsAfter });
    h.controller.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(eventsTicket).toHaveBeenCalledTimes(1);
    h.sockets[0]!.push({ type: "ready", cursor: 0 });

    // 第一条连接断开，立刻排 1000ms 后的重连。
    h.sockets[0]!.serverClose();
    await vi.advanceTimersByTimeAsync(999);
    expect(eventsTicket).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(eventsTicket).toHaveBeenCalledTimes(2);
    expect(h.sockets).toHaveLength(2);
    expect(h.sockets[1]!.url).toMatch(/ticket=tk-2/);

    // 第二条连接失败（onerror）：下一次是 2000ms 后。
    h.sockets[1]!.fail();
    await vi.advanceTimersByTimeAsync(1999);
    expect(eventsTicket).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(1);
    expect(eventsTicket).toHaveBeenCalledTimes(3);

    // 第三条也失败：下一次 5000ms（上限）。
    h.sockets[2]!.fail();
    await vi.advanceTimersByTimeAsync(4999);
    expect(eventsTicket).toHaveBeenCalledTimes(3);
    await vi.advanceTimersByTimeAsync(1);
    expect(eventsTicket).toHaveBeenCalledTimes(4);

    // 第四条还失败：仍是 5000ms 上限，不再增长。
    h.sockets[3]!.fail();
    await vi.advanceTimersByTimeAsync(4999);
    expect(eventsTicket).toHaveBeenCalledTimes(4);
    await vi.advanceTimersByTimeAsync(1);
    expect(eventsTicket).toHaveBeenCalledTimes(5);
    expect(h.sockets).toHaveLength(5);

    // 第五条收到 ready：恢复 live，兜底轮询停掉，退避计数清零。
    h.sockets[4]!.push({ type: "ready", cursor: 10 });
    expect(h.controller.currentMode).toBe("live");
    const afterCount = eventsAfter.mock.calls.length;
    await vi.advanceTimersByTimeAsync(60000);
    expect(eventsAfter.mock.calls.length).toBe(afterCount);
    expect(h.controller.currentCursor).toBe(10);

    // 退避计数已清零：再次断开重新从 1000ms 起算。
    h.sockets[4]!.serverClose();
    await vi.advanceTimersByTimeAsync(1000);
    expect(eventsTicket).toHaveBeenCalledTimes(6);
    expect(h.controller.currentMode).toBe("reconnecting");

    h.controller.stop();
  });

  it("重连用最新游标取票（after=最新游标），断线期间轮询推进的游标不会重读旧事件", async () => {
    vi.useFakeTimers();
    const cursorRef = { current: 0 };
    const eventsAfter = vi.fn(async (after: number): Promise<EventAfterPage> => ({ kinds: ["block.opened"], cursor: after + 3 }));
    const h = makeController({ eventsAfter, cursorRef, pollIntervalMs: 1000, retryDelaysMs: [1500] });
    h.controller.start();
    await vi.advanceTimersByTimeAsync(0);
    h.sockets[0]!.push({ type: "ready", cursor: 0 });
    h.sockets[0]!.push({ type: "event", seq: 2, event: { seq: 2, kind: "block.opened" } });
    await flush();
    expect(h.controller.currentCursor).toBe(2);

    h.sockets[0]!.serverClose();
    // 兜底轮询（1000ms）把游标推到 5。
    await vi.advanceTimersByTimeAsync(1000);
    expect(eventsAfter).toHaveBeenCalledWith(2);
    expect(h.controller.currentCursor).toBe(5);

    // 1500ms 退避到点：重连 URL 带最新游标 after=5（不是断线时的 2）。
    await vi.advanceTimersByTimeAsync(500);
    expect(h.sockets).toHaveLength(2);
    expect(h.sockets[1]!.url).toMatch(/after=5$/);
    h.controller.stop();
  });

  it("外壳游标（cursorRef）领先时取票握手与兜底轮询都以它为下限，不重读旧事件", async () => {
    vi.useFakeTimers();
    const cursorRef = { current: 42 };
    const eventsAfter = vi.fn(async (after: number): Promise<EventAfterPage> => ({ kinds: [], cursor: after }));
    const h = makeController({ eventsAfter, cursorRef, retryDelaysMs: [1000] });
    h.controller.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(h.urls[0]).toMatch(/after=42$/);
    h.sockets[0]!.push({ type: "ready", cursor: 42 });
    h.sockets[0]!.serverClose();

    // 断线后的兜底轮询（5000ms）带外壳游标 42：没有新事件就不派发。
    await vi.advanceTimersByTimeAsync(1000);
    expect(h.sockets).toHaveLength(2);
    expect(h.sockets[1]!.url).toMatch(/after=42$/);
    await vi.advanceTimersByTimeAsync(4000);
    expect(eventsAfter).toHaveBeenCalledWith(42);
    expect(h.batches).toHaveLength(0);
    h.controller.stop();
  });
});

describe("eventBus 无 eventsTicket 时静默降级为轮询", () => {
  it("替身客户端只有 eventsAfter：不取票、不碰 socket、5 秒一次增量轮询并派发 kinds", async () => {
    vi.useFakeTimers();
    const batches: BusinessEventBatch[] = [];
    const modes: EventStreamMode[] = [];
    const eventsAfter = vi.fn(async (after: number): Promise<EventAfterPage> =>
      after === 0 ? { kinds: ["block.opened", "block.opened", "project.updated"], cursor: 7 } : { kinds: [], cursor: after },
    );
    const socketFactory = vi.fn((url: string) => new FakeSocket(url));
    const controller = new EventStreamController({
      client: { eventsAfter },
      onBatch: (batch) => batches.push(batch),
      onMode: (mode) => modes.push(mode),
      socketFactory,
    });

    controller.start();
    expect(controller.currentMode).toBe("polling");
    // 已经处于 polling：不重复通知模式变化。
    expect(modes).toEqual([]);
    expect(socketFactory).not.toHaveBeenCalled();
    // 第一次轮询在 5 秒后（与升级前外壳的 setInterval 节拍一致）。
    await vi.advanceTimersByTimeAsync(4999);
    expect(eventsAfter).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1);
    expect(eventsAfter).toHaveBeenCalledWith(0);
    expect(batches).toEqual([{ cursor: 7, kinds: ["block.opened", "project.updated"], events: [] }]);
    expect(controller.currentCursor).toBe(7);

    // 游标没再推进：不重复派发；下一次轮询带新游标。
    await vi.advanceTimersByTimeAsync(5000);
    expect(eventsAfter).toHaveBeenLastCalledWith(7);
    expect(batches).toHaveLength(1);
    expect(socketFactory).not.toHaveBeenCalled();

    controller.stop();
  });

  it("eventsAfter 抛错静默吞掉，下一轮照常重试", async () => {
    vi.useFakeTimers();
    const eventsAfter = vi.fn(async (after: number): Promise<EventAfterPage> => ({ kinds: [], cursor: after }));
    eventsAfter.mockRejectedValueOnce(new Error("network")).mockResolvedValueOnce({ kinds: ["block.resolved"], cursor: 3 });
    const batches: BusinessEventBatch[] = [];
    const controller = new EventStreamController({
      client: { eventsAfter },
      onBatch: (batch) => batches.push(batch),
    });
    controller.start();
    await vi.advanceTimersByTimeAsync(5000);
    expect(eventsAfter).toHaveBeenCalledTimes(1);
    expect(batches).toHaveLength(0);
    expect(controller.currentMode).toBe("polling");
    await vi.advanceTimersByTimeAsync(5000);
    expect(eventsAfter).toHaveBeenCalledTimes(2);
    expect(batches).toEqual([{ cursor: 3, kinds: ["block.resolved"], events: [] }]);
    controller.stop();
  });

  it("环境里没有 WebSocket：即便有 eventsTicket 也不取票，静默轮询", async () => {
    vi.useFakeTimers();
    const original = (globalThis as { WebSocket?: unknown }).WebSocket;
    (globalThis as { WebSocket?: unknown }).WebSocket = undefined;
    try {
      const eventsTicket = vi.fn(async (): Promise<EventTicket> => ({ ticket: "tk", path: EVENTS_WS_PATH }));
      const eventsAfter = vi.fn(async (after: number): Promise<EventAfterPage> => ({ kinds: [], cursor: after }));
      const batches: BusinessEventBatch[] = [];
      const controller = new EventStreamController({
        client: { eventsTicket, eventsAfter },
        onBatch: (batch) => batches.push(batch),
      });
      controller.start();
      expect(controller.currentMode).toBe("polling");
      await vi.advanceTimersByTimeAsync(5000);
      expect(eventsTicket).not.toHaveBeenCalled();
      expect(eventsAfter).toHaveBeenCalledWith(0);
      controller.stop();
    } finally {
      (globalThis as { WebSocket?: unknown }).WebSocket = original;
    }
  });
});

describe("eventBus 卸载清理", () => {
  it("stop：abort 在途取票、迟到的票据不建 socket，清掉所有定时器", async () => {
    vi.useFakeTimers();
    let resolveTicket: (ticket: EventTicket) => void = () => undefined;
    const signals: (AbortSignal | undefined)[] = [];
    const eventsTicket = vi.fn((signal?: AbortSignal) => {
      signals.push(signal);
      return new Promise<EventTicket>((resolve) => {
        resolveTicket = resolve;
      });
    });
    const eventsAfter = vi.fn(async (after: number): Promise<EventAfterPage> => ({ kinds: ["block.opened"], cursor: after + 1 }));
    const sockets: FakeSocket[] = [];
    const batches: BusinessEventBatch[] = [];
    const controller = new EventStreamController({
      client: { eventsTicket, eventsAfter },
      onBatch: (batch) => batches.push(batch),
      socketFactory: (url) => {
        const socket = new FakeSocket(url);
        sockets.push(socket);
        return socket;
      },
    });
    controller.start();
    expect(signals).toHaveLength(1);
    expect(signals[0]?.aborted).toBe(false);
    // 轮询兜底定时器已开。
    expect(vi.getTimerCount()).toBeGreaterThan(0);

    controller.stop();
    expect(signals[0]?.aborted).toBe(true);
    expect(vi.getTimerCount()).toBe(0);

    // 迟到的票据：不再建 socket，也不再派发。
    resolveTicket({ ticket: "late-ticket", path: EVENTS_WS_PATH });
    await vi.advanceTimersByTimeAsync(60000);
    expect(sockets).toHaveLength(0);
    expect(eventsAfter).not.toHaveBeenCalled();
    expect(batches).toHaveLength(0);
  });

  it("stop：关闭已连上的 socket、摘掉回调、清掉散落定时器，旧连接迟到的帧与断线都被忽略", async () => {
    vi.useFakeTimers();
    const h = makeController();
    h.controller.start();
    await vi.advanceTimersByTimeAsync(0);
    const socket = h.sockets[0]!;
    const lateMessage = socket.onmessage;
    const lateClose = socket.onclose;
    socket.push({ type: "ready", cursor: 0 });
    expect(h.controller.currentMode).toBe("live");

    h.controller.stop();
    expect(socket.closed).toBe(true);
    expect(socket.onmessage).toBeNull();
    expect(socket.onclose).toBeNull();
    expect(socket.onerror).toBeNull();
    expect(vi.getTimerCount()).toBe(0);

    lateMessage?.({ data: JSON.stringify({ type: "event", seq: 9, event: { seq: 9, kind: "block.opened" } }) });
    lateClose?.({});
    await flush();
    await vi.advanceTimersByTimeAsync(60000);
    expect(h.batches).toHaveLength(0);
    expect(h.eventsAfter).not.toHaveBeenCalled();
    expect(h.eventsTicket).toHaveBeenCalledTimes(1);
  });

  it("socketFactory 抛错也走退避重连，不打断调用方", async () => {
    vi.useFakeTimers();
    const h = makeController({ factoryThrows: true });
    expect(() => h.controller.start()).not.toThrow();
    await vi.advanceTimersByTimeAsync(0);
    expect(h.controller.currentMode).toBe("reconnecting");
    expect(h.sockets).toHaveLength(0);
    h.controller.stop();
    expect(vi.getTimerCount()).toBe(0);
  });
});

describe("eventBus React 接线（Provider 与订阅 Hook）", () => {
  it("没有 Provider 时 useEventStreamMode 默认 polling，useBusinessEvents 是安全空操作", () => {
    const onBatch = vi.fn();
    function Standalone(): ReturnType<typeof createElement> {
      useBusinessEvents(onBatch, ["project."]);
      const mode = useEventStreamMode();
      return createElement("span", { "data-testid": "mode" }, mode);
    }
    const view = render(createElement(Standalone));
    expect(view.getByTestId("mode").textContent).toBe("polling");
    expect(onBatch).not.toHaveBeenCalled();
    view.unmount();
  });

  it("Provider 下发连接状态与订阅通道：按前缀过滤、突发合并，卸载关闭 socket", async () => {
    const sockets: FakeSocket[] = [];
    const all: BusinessEventBatch[] = [];
    const projectOnly: BusinessEventBatch[] = [];
    const shell = vi.fn();
    const eventsTicket = vi.fn(async (_signal?: AbortSignal): Promise<EventTicket> => ({
      ticket: "tk-provider",
      path: EVENTS_WS_PATH,
    }));
    const eventsAfter = vi.fn(async (after: number): Promise<EventAfterPage> => ({ kinds: [], cursor: after }));

    function Probe(props: { sink: BusinessEventBatch[]; prefixes?: string[] }): ReturnType<typeof createElement> {
      useBusinessEvents((batch) => props.sink.push(batch), props.prefixes);
      const mode = useEventStreamMode();
      return createElement("span", { "data-testid": "mode" }, mode);
    }

    const view = render(
      createElement(
        EventBusProvider,
        {
          client: { eventsTicket, eventsAfter },
          onBatch: shell,
          socketFactory: (url: string) => {
            const socket = new FakeSocket(url);
            sockets.push(socket);
            return socket;
          },
        },
        createElement(Probe, { sink: all }),
        createElement(Probe, { sink: projectOnly, prefixes: ["project."] }),
      ),
    );

    // 挂载后立刻就进入握手（reconnecting），还没收到 ready 之前不冒充 live。
    expect(view.getAllByTestId("mode").map((node) => node.textContent)).toEqual(["reconnecting", "reconnecting"]);
    await waitFor(() => expect(sockets).toHaveLength(1));

    await act(async () => {
      sockets[0]!.push({ type: "ready", cursor: 0 });
    });
    await waitFor(() => expect(view.getAllByTestId("mode")[0]!.textContent).toBe("live"));
    expect(view.getAllByTestId("mode")[1]!.textContent).toBe("live");

    await act(async () => {
      sockets[0]!.push({ type: "event", seq: 1, event: { seq: 1, kind: "block.opened", object_id: "blk-1" } });
      sockets[0]!.push({ type: "event", seq: 2, event: { seq: 2, kind: "project.updated", object_id: "proj-1" } });
      await flush();
    });

    expect(shell).toHaveBeenCalledTimes(1);
    expect(shell.mock.calls[0]?.[0]?.cursor).toBe(2);
    expect(all).toHaveLength(1);
    expect(all[0]!.events.map((ev) => ev.kind)).toEqual(["block.opened", "project.updated"]);
    // 只关心 project. 的订阅者：只收到包含该前缀的那一批（同一批含 project.updated 也算命中）。
    expect(projectOnly).toHaveLength(1);

    await act(async () => {
      sockets[0]!.push({ type: "event", seq: 3, event: { seq: 3, kind: "block.resolved", object_id: "blk-1" } });
      await flush();
    });
    expect(all).toHaveLength(2);
    expect(projectOnly).toHaveLength(1);

    // 断开：状态变 reconnecting（子页面可据此提示）。
    await act(async () => {
      sockets[0]!.serverClose();
    });
    await waitFor(() => expect(view.getAllByTestId("mode")[0]!.textContent).toBe("reconnecting"));

    // 卸载：socket 关掉，不再取新票。
    const ticketsBeforeUnmount = eventsTicket.mock.calls.length;
    view.unmount();
    expect(sockets[0]!.closed).toBe(true);
    await waitFor(() => expect(sockets).toHaveLength(1));
    expect(eventsTicket.mock.calls.length).toBe(ticketsBeforeUnmount);
  });
});
