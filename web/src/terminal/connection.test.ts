import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  TerminalConnection,
  attachTimeoutMs,
  type ConnectionStatus,
  type SocketLike,
} from "./connection";
import { encodeBase64, type Chunk, type ControlState } from "./protocol";

const utf8 = (text: string): Uint8Array => new TextEncoder().encode(text);
const b64 = (text: string): string => encodeBase64(utf8(text));

/** fakeSocket 记录浏览器真正发出的帧，并让测试可以推入服务端消息。 */
class FakeSocket implements SocketLike {
  readyState = 1;
  sent: Record<string, unknown>[] = [];
  closed = false;
  onopen: ((ev: unknown) => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  onclose: ((ev: unknown) => void) | null = null;
  onerror: ((ev: unknown) => void) | null = null;

  /**
   * 已经排队的那一个事件：回调被摘掉之后，浏览器仍然会把它送到这里抓住的
   * 旧函数上。用它模拟「旧连接迟到的事件」。
   */
  private queued: {
    message: ((ev: { data: string }) => void) | null;
    close: ((ev: unknown) => void) | null;
    error: ((ev: unknown) => void) | null;
  } | null = null;

  send(data: string): void {
    this.sent.push(JSON.parse(data) as Record<string, unknown>);
  }

  close(): void {
    this.closed = true;
    this.readyState = 3;
    this.onclose?.({});
  }

  push(msg: Record<string, unknown>): void {
    this.onmessage?.({ data: JSON.stringify(msg) });
  }

  /** grab 抓住此刻注册的回调，之后再用它模拟迟到事件。 */
  grab(): void {
    this.queued = { message: this.onmessage, close: this.onclose, error: this.onerror };
  }

  deliverQueued(msg: Record<string, unknown>): void {
    this.queued?.message?.({ data: JSON.stringify(msg) });
  }

  closeQueued(): void {
    this.queued?.close?.({});
  }

  errorQueued(): void {
    this.queued?.error?.({});
  }
}

type Recorder = {
  outputs: Chunk[];
  screens: { chunk: Chunk; historyMissing: boolean }[];
  controls: ControlState[];
  refusals: [string, string][];
  closedReasons: string[];
  statuses: ConnectionStatus[];
  sockets: FakeSocket[];
  connection: TerminalConnection;
  socket: FakeSocket;
};

type BuildOptions = {
  now?: () => number;
  attachTimeoutMs?: number;
  ticketFetcher?: (signal: AbortSignal) => Promise<{ ticket?: string; path: string }>;
  socketFactory?: (url: string) => FakeSocket;
};

function build(opts: BuildOptions = {}): Recorder {
  const sockets: FakeSocket[] = [];
  const factory = opts.socketFactory ?? (() => new FakeSocket());
  const rec: Recorder = {
    outputs: [],
    screens: [],
    controls: [],
    refusals: [],
    closedReasons: [],
    statuses: [],
    sockets,
    socket: undefined as unknown as FakeSocket,
    connection: undefined as unknown as TerminalConnection,
  };
  rec.connection = new TerminalConnection(
    {
      sessionId: "ses-1",
      connectionId: "conn-a",
      ticketFetcher:
        opts.ticketFetcher ?? (async () => ({ ticket: "tkt", path: "/api/v1/terminals/ws?session_id=ses-1" })),
      wsUrlBuilder: (path) => `ws://127.0.0.1${path}`,
      socketFactory: (url) => {
        const socket = factory(url);
        sockets.push(socket);
        rec.socket = socket;
        return socket;
      },
      now: opts.now ?? (() => 1000),
      attachTimeoutMs: opts.attachTimeoutMs,
    },
    {
      onOutput: (chunk) => rec.outputs.push(chunk),
      onScreen: (chunk, historyMissing) => rec.screens.push({ chunk, historyMissing }),
      onControl: (state) => rec.controls.push(state),
      onFacts: () => undefined,
      onRefusal: (code, message) => rec.refusals.push([code, message]),
      onClosed: (reason) => rec.closedReasons.push(reason),
      onStatus: (status) => rec.statuses.push(status),
    },
  );
  return rec;
}

/** deferred 让测试决定一个承诺什么时候兑现（模拟迟到的响应）。 */
function deferred<T>(): { promise: Promise<T>; resolve: (v: T) => void } {
  let resolve: (v: T) => void = () => undefined;
  const promise = new Promise<T>((r) => {
    resolve = r;
  });
  return { promise, resolve };
}

describe("终端连接", () => {
  it("新附加从只读开始，首屏之后才按序收数据", async () => {
    const rec = build();
    await rec.connection.connect();
    rec.socket.push({ type: "attached", session_id: "ses-1", connection_id: "conn-a", stream_epoch: 1, writable: false, credit_bytes: 1024 });
    rec.socket.push({ type: "screen", session_id: "ses-1", offset: 0, length: 3, data: b64("中文") });

    expect(rec.connection.state.writable).toBe(false);
    expect(rec.screens).toHaveLength(1);
    expect(rec.screens[0]!.historyMissing).toBe(false);

    rec.socket.push({ type: "data", session_id: "ses-1", offset: 6, data: b64("后") });
    expect(rec.outputs).toHaveLength(1);
    expect(new TextDecoder().decode(rec.outputs[0]!.bytes)).toBe("后");
  });

  it("只读时不发送输入与自动回复，只回报原因", async () => {
    const rec = build();
    await rec.connection.connect();
    rec.socket.push({ type: "attached", session_id: "ses-1", connection_id: "conn-a", writable: false, credit_bytes: 1024 });
    rec.socket.push({ type: "screen", session_id: "ses-1", offset: 0, data: "" });

    expect(rec.connection.sendInput(utf8("不该发出"))).toBe(false);
    expect(rec.connection.sendAutoReply(utf8("\u001b[?1;2c"))).toBe(false);
    expect(rec.connection.interrupt()).toBe(false);
    expect(rec.socket.sent).toHaveLength(0);
    expect(rec.refusals.map(([code]) => code)).toContain("read_only");
  });

  it("接管后输入带着当前 epoch 发出", async () => {
    const rec = build();
    await rec.connection.connect();
    rec.socket.push({ type: "attached", session_id: "ses-1", connection_id: "conn-a", writable: false, credit_bytes: 1024 });
    rec.socket.push({ type: "screen", session_id: "ses-1", offset: 0, data: "" });
    rec.socket.push({ type: "control_changed", session_id: "ses-1", writable: true, control_epoch: 7, control_expires_at: 99999 });

    expect(rec.connection.sendInput(utf8("你好\r"))).toBe(true);
    const frame = rec.socket.sent.at(-1)!;
    expect(frame.type).toBe("input");
    expect(frame.control_epoch).toBe(7);
    expect(frame.connection_id).toBe("conn-a");
  });

  it("旧 epoch 的输入被服务端拒绝后不重试", async () => {
    const rec = build();
    await rec.connection.connect();
    rec.socket.push({ type: "attached", session_id: "ses-1", connection_id: "conn-a", writable: false, credit_bytes: 1024 });
    rec.socket.push({ type: "screen", session_id: "ses-1", offset: 0, data: "" });
    rec.socket.push({ type: "control_changed", session_id: "ses-1", writable: true, control_epoch: 7 });
    expect(rec.connection.sendInput(utf8("a"))).toBe(true);
    rec.socket.push({ type: "error", code: "control_epoch_revoked", message: "输入权已转移" });
    expect(rec.refusals.at(-1)?.[0]).toBe("control_epoch_revoked");
    // 没有自动重发。
    expect(rec.socket.sent.filter((m) => m.type === "input")).toHaveLength(1);
  });

  it("确认字节后发出 consumed，未确认就不再收更多", async () => {
    const rec = build();
    await rec.connection.connect();
    rec.socket.push({ type: "attached", session_id: "ses-1", connection_id: "conn-a", writable: false, credit_bytes: 4 });
    rec.socket.push({ type: "screen", session_id: "ses-1", offset: 0, data: "" });
    rec.socket.push({ type: "data", session_id: "ses-1", offset: 0, data: b64("abcd") });
    expect(rec.outputs).toHaveLength(1);

    // 额度已用尽：下一帧不被接受，也不产生新的 consumed。
    rec.socket.push({ type: "data", session_id: "ses-1", offset: 4, data: b64("efgh") });
    expect(rec.outputs).toHaveLength(1);
    expect(rec.refusals.at(-1)?.[0]).toBe("credit_exhausted");

    rec.connection.ackConsumed(4);
    const consumed = rec.socket.sent.filter((m) => m.type === "consumed");
    expect(consumed).toHaveLength(1);
    expect(consumed[0]!.bytes).toBe(4);

    // 确认之后额度回来了，挂起的那一帧接着按序写入。
    expect(rec.outputs).toHaveLength(2);
    expect(new TextDecoder().decode(rec.outputs[1]!.bytes)).toBe("efgh");
  });

  it("偏移缺口要求重绘，不把缺口当正常输出", async () => {
    const rec = build();
    await rec.connection.connect();
    rec.socket.push({ type: "attached", session_id: "ses-1", connection_id: "conn-a", writable: false, credit_bytes: 1024 });
    rec.socket.push({ type: "screen", session_id: "ses-1", offset: 0, data: b64("ab") });
    rec.socket.push({ type: "data", session_id: "ses-1", offset: 50, data: b64("cd") });
    expect(rec.outputs).toHaveLength(0);
    expect(rec.refusals.at(-1)?.[0]).toBe("offset_gap");
  });

  it("断线后重新连接从只读开始，不重放旧输出与输入", async () => {
    const ticket = vi.fn(async () => ({ ticket: "tkt-2", path: "/api/v1/terminals/ws?session_id=ses-1" }));
    const socket = new FakeSocket();
    const connection = new TerminalConnection(
      {
        sessionId: "ses-1",
        connectionId: "conn-a",
        ticketFetcher: ticket,
        wsUrlBuilder: (path) => `ws://127.0.0.1${path}`,
        socketFactory: () => socket,
        now: () => 1000,
      },
      {
        onOutput: () => undefined,
        onScreen: () => undefined,
        onControl: () => undefined,
        onFacts: () => undefined,
        onRefusal: () => undefined,
        onClosed: () => undefined,
        onStatus: () => undefined,
      },
    );
    await connection.connect();
    socket.push({ type: "attached", session_id: "ses-1", connection_id: "conn-a", writable: false, credit_bytes: 1024 });
    socket.push({ type: "screen", session_id: "ses-1", offset: 0, data: b64("旧画面") });
    socket.push({ type: "control_changed", session_id: "ses-1", writable: true, control_epoch: 3 });
    expect(connection.sendInput(utf8("断线前"))).toBe(true);

    socket.close();
    // 断线即撤销写权：重连前后都不能输入，旧输入不会自动重发。
    expect(connection.state.writable).toBe(false);
    await connection.connect();
    expect(connection.sendInput(utf8("重连后未经接管"))).toBe(false);
    expect(socket.sent.filter((m) => m.type === "input")).toHaveLength(1);
    expect(ticket).toHaveBeenCalledTimes(2);
  });

  it("自动答复能力未确认时不发送自动回复", async () => {
    const rec = build();
    await rec.connection.connect();
    rec.socket.push({ type: "attached", session_id: "ses-1", connection_id: "conn-a", writable: false, credit_bytes: 1024 });
    rec.socket.push({ type: "screen", session_id: "ses-1", offset: 0, data: "" });
    rec.socket.push({ type: "control_changed", session_id: "ses-1", writable: true, control_epoch: 4 });
    expect(rec.connection.sendAutoReply(utf8("\u001b[?1;2c"))).toBe(false);
    rec.connection.setAutomaticInput(true);
    expect(rec.connection.sendAutoReply(utf8("\u001b[?1;2c"))).toBe(true);
    expect(rec.socket.sent.at(-1)!.type).toBe("automatic_input");
  });

  it("会话结束的 close 消息把连接标成已断开", async () => {
    const rec = build();
    await rec.connection.connect();
    rec.socket.push({ type: "attached", session_id: "ses-1", connection_id: "conn-a", writable: false, credit_bytes: 1024 });
    rec.socket.push({ type: "close", session_id: "ses-1", reason: "exited" });
    expect(rec.closedReasons).toContain("exited");
    expect(rec.connection.connectionStatus).toBe("closed");
  });
});

describe("终端连接的等待上限", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("取票与附加的总等待超过上限就报可读的超时，并且只通知一次", async () => {
    const rec = build();
    await rec.connection.connect();
    expect(rec.sockets).toHaveLength(1);
    expect(rec.refusals).toHaveLength(0);

    // 差一毫秒还不算超时：上限是「到点」才到点。
    await vi.advanceTimersByTimeAsync(attachTimeoutMs - 1);
    expect(rec.refusals).toHaveLength(0);
    expect(rec.connection.connectionStatus).toBe("connecting");

    await vi.advanceTimersByTimeAsync(1);
    expect(rec.refusals).toHaveLength(1);
    const [code, message] = rec.refusals[0]!;
    expect(code).toBe("attach_timeout");
    // 用户看得懂：说了等了多久、点了什么能再试、重连从只读开始。
    expect(message).toContain("连接超时");
    expect(message).toContain("10 秒");
    expect(message).toContain("重新连接");
    expect(message).toContain("只读");
    expect(rec.connection.connectionStatus).toBe("closed");
    // 等附加的 socket 被关掉，不会留一条悬着的连接。
    expect(rec.socket.closed).toBe(true);

    // 超时之后不再有第二次通知：既不重复报超时，也不再补一条「已断开」。
    await vi.advanceTimersByTimeAsync(attachTimeoutMs * 3);
    expect(rec.refusals).toHaveLength(1);
    expect(rec.closedReasons).toHaveLength(0);
    // 没有自动重连、也没有自动重放：票据只取过一次。
    expect(rec.sockets).toHaveLength(1);
  });

  it("超时之后可以手动再连一次：新的票据、新的 socket、仍旧从只读开始", async () => {
    const rec = build();
    await rec.connection.connect();
    rec.socket.grab();
    await vi.advanceTimersByTimeAsync(attachTimeoutMs);
    expect(rec.connection.connectionStatus).toBe("closed");

    await rec.connection.connect();
    expect(rec.sockets).toHaveLength(2);
    rec.socket.push({ type: "attached", session_id: "ses-1", connection_id: "conn-a", writable: false, credit_bytes: 1024 });
    expect(rec.connection.connectionStatus).toBe("read_only");
    expect(rec.connection.sendInput(utf8("没接管就打字"))).toBe(false);
  });

  it("附加成功之后计时钟就停了：安静的终端不会被判成超时", async () => {
    const rec = build();
    await rec.connection.connect();
    rec.socket.push({ type: "attached", session_id: "ses-1", connection_id: "conn-a", writable: false, credit_bytes: 1024 });
    expect(rec.connection.isAttached).toBe(true);

    // 半天没有一帧输出：不是超时，也不是断开。
    await vi.advanceTimersByTimeAsync(attachTimeoutMs * 6);
    expect(rec.refusals).toHaveLength(0);
    expect(rec.closedReasons).toHaveLength(0);
    expect(rec.connection.connectionStatus).toBe("read_only");
    expect(rec.socket.closed).toBe(false);
  });

  it("取票本身不响应也在同一只计时钟里超时，迟到的票据不会再开 socket", async () => {
    const ticket = deferred<{ ticket?: string; path: string }>();
    const rec = build({ ticketFetcher: () => ticket.promise });
    const connecting = rec.connection.connect();
    await vi.advanceTimersByTimeAsync(attachTimeoutMs);
    expect(rec.refusals.map(([code]) => code)).toEqual(["attach_timeout"]);
    expect(rec.sockets).toHaveLength(0);

    // 票据在超时之后才回来：这一次尝试已经收尾，票不作数，也不会因此再开连接。
    ticket.resolve({ ticket: "tkt-late", path: "/api/v1/terminals/ws?session_id=ses-1" });
    await connecting;
    await vi.advanceTimersByTimeAsync(0);
    expect(rec.sockets).toHaveLength(0);
    expect(rec.refusals).toHaveLength(1);
    expect(rec.connection.connectionStatus).toBe("closed");
  });

  it("上限按「总时长」算：取票慢再加附加慢也一起被截住", async () => {
    const ticket = deferred<{ ticket?: string; path: string }>();
    const rec = build({ ticketFetcher: () => ticket.promise, attachTimeoutMs: 1000 });
    const connecting = rec.connection.connect();

    await vi.advanceTimersByTimeAsync(600);
    ticket.resolve({ ticket: "tkt", path: "/api/v1/terminals/ws?session_id=ses-1" });
    await vi.advanceTimersByTimeAsync(0);
    expect(rec.sockets).toHaveLength(1);
    await connecting;

    // 取票花掉的 600 毫秒没有把上限重新算一遍：再过 400 毫秒就到点。
    await vi.advanceTimersByTimeAsync(399);
    expect(rec.refusals).toHaveLength(0);
    await vi.advanceTimersByTimeAsync(1);
    expect(rec.refusals.map(([code]) => code)).toEqual(["attach_timeout"]);
    expect(rec.refusals[0]![1]).toContain("1 秒");
  });

  it("取票失败也只报告一次，并停在已断开", async () => {
    const rec = build({
      ticketFetcher: async () => {
        throw { error: { code: "UNAUTHENTICATED", message: "会话已失效" } };
      },
    });
    await rec.connection.connect();
    expect(rec.refusals).toHaveLength(1);
    expect(rec.refusals[0]![0]).toBe("ticket_failed");
    expect(rec.refusals[0]![1]).toContain("会话已失效");
    expect(rec.connection.connectionStatus).toBe("closed");

    // 失败之后计时钟也停了：不会再补一条超时。
    await vi.advanceTimersByTimeAsync(attachTimeoutMs * 2);
    expect(rec.refusals).toHaveLength(1);
  });
});

describe("终端连接的旧尝试隔离", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("上一次迟到的票据不开 socket，也不改动新的一次连接", async () => {
    const first = deferred<{ ticket?: string; path: string }>();
    let call = 0;
    const rec = build({
      ticketFetcher: () => {
        call += 1;
        if (call === 1) return first.promise;
        return Promise.resolve({ ticket: "tkt-2", path: "/api/v1/terminals/ws?session_id=ses-1" });
      },
    });

    const stale = rec.connection.connect();
    await vi.advanceTimersByTimeAsync(0);
    expect(rec.sockets).toHaveLength(0);

    // 还没等第一张票回来，用户就点了重新连接：第二张票先到了。
    await rec.connection.connect();
    expect(rec.sockets).toHaveLength(1);
    const live = rec.socket;

    first.resolve({ ticket: "tkt-1", path: "/api/v1/terminals/ws?session_id=ses-1" });
    await stale;
    await vi.advanceTimersByTimeAsync(0);
    // 旧票被丢掉：没有第二个 socket，也没有多出来的通知。
    expect(rec.sockets).toHaveLength(1);
    expect(rec.refusals).toHaveLength(0);

    live.push({ type: "attached", session_id: "ses-1", connection_id: "conn-a", writable: false, credit_bytes: 1024 });
    expect(rec.connection.connectionStatus).toBe("read_only");
  });

  it("旧 socket 迟到的消息、关闭与出错都不作数", async () => {
    const rec = build();
    await rec.connection.connect();
    const old = rec.socket;
    old.grab();
    old.push({ type: "attached", session_id: "ses-1", connection_id: "conn-a", writable: false, credit_bytes: 1024 });
    old.push({ type: "screen", session_id: "ses-1", offset: 0, data: "" });

    // 换一次连接：旧 socket 被摘回调并关掉。
    await rec.connection.connect();
    expect(old.closed).toBe(true);
    const live = rec.socket;
    expect(live).not.toBe(old);
    const statusesBefore = rec.statuses.length;
    const controlsBefore = rec.controls.length;

    // 旧 socket 排队的事件随后才到：附加、消息、出错、关闭，一个都不作数。
    old.deliverQueued({ type: "attached", session_id: "ses-1", connection_id: "conn-a", writable: true, control_epoch: 9, credit_bytes: 1024 });
    old.deliverQueued({ type: "screen", session_id: "ses-1", offset: 0, data: b64("旧画面") });
    old.deliverQueued({ type: "data", session_id: "ses-1", offset: 6, data: b64("旧输出") });
    old.errorQueued();
    old.closeQueued();
    expect(rec.screens).toHaveLength(1);
    expect(rec.outputs).toHaveLength(0);
    expect(rec.controls).toHaveLength(controlsBefore);
    expect(rec.statuses).toHaveLength(statusesBefore);
    expect(rec.closedReasons).toHaveLength(0);
    expect(rec.refusals).toHaveLength(0);
    // 新的那一次连接还在等附加，没有被旧连接的关闭带偏。
    expect(rec.connection.connectionStatus).toBe("connecting");
    expect(rec.connection.isAttached).toBe(false);

    live.push({ type: "attached", session_id: "ses-1", connection_id: "conn-a", writable: false, credit_bytes: 1024 });
    expect(rec.connection.connectionStatus).toBe("read_only");
    expect(rec.connection.state.writable).toBe(false);
  });

  it("一次尝试只通知一次结束：出错之后跟着来的关闭不再重复通知", async () => {
    const rec = build();
    await rec.connection.connect();
    const socket = rec.socket;
    socket.grab();
    socket.onerror?.({});
    expect(rec.refusals.map(([code]) => code)).toEqual(["socket_error"]);
    expect(rec.connection.connectionStatus).toBe("closed");
    // 我们关掉的 socket 不产生「已断开」，浏览器随后送到的 close 也不产生。
    socket.closeQueued();
    expect(rec.closedReasons).toHaveLength(0);
    expect(rec.refusals).toHaveLength(1);
    // 超时的计时钟也停了。
    await vi.advanceTimersByTimeAsync(attachTimeoutMs * 2);
    expect(rec.refusals).toHaveLength(1);
  });

  it("旧附件的写入回调不记账也不确认", async () => {
    const rec = build();
    await rec.connection.connect();
    rec.socket.push({ type: "attached", session_id: "ses-1", connection_id: "conn-a", writable: false, credit_bytes: 1024 });
    rec.socket.push({ type: "screen", session_id: "ses-1", offset: 0, data: "" });
    rec.socket.push({ type: "data", session_id: "ses-1", offset: 0, data: b64("abcd") });
    const oldEpoch = rec.connection.attachEpoch;
    rec.connection.ackConsumed(4, oldEpoch);
    expect(rec.socket.sent.filter((m) => m.type === "consumed")).toHaveLength(1);

    // 重连之后是另一次附加：代号变了。
    await rec.connection.connect();
    rec.socket.push({ type: "attached", session_id: "ses-1", connection_id: "conn-a", writable: false, credit_bytes: 1024 });
    rec.socket.push({ type: "screen", session_id: "ses-1", offset: 0, data: "" });
    rec.socket.push({ type: "data", session_id: "ses-1", offset: 0, data: b64("wxyz") });
    const newEpoch = rec.connection.attachEpoch;
    expect(newEpoch).not.toBe(oldEpoch);

    // 上一轮迟到的那一次确认：不返额、不发 consumed。
    rec.connection.ackConsumed(4, oldEpoch);
    expect(rec.socket.sent.filter((m) => m.type === "consumed")).toHaveLength(0);
    // 这一轮的确认照常。
    rec.connection.ackConsumed(4, newEpoch);
    expect(rec.socket.sent.filter((m) => m.type === "consumed")).toHaveLength(1);
  });

  it("断开即作废在途的取票与附加，之后迟到的结果都不进来", async () => {
    const ticket = deferred<{ ticket?: string; path: string }>();
    const rec = build({ ticketFetcher: () => ticket.promise });
    const connecting = rec.connection.connect();
    rec.connection.disconnect();
    expect(rec.connection.connectionStatus).toBe("closed");

    ticket.resolve({ ticket: "tkt", path: "/api/v1/terminals/ws?session_id=ses-1" });
    await connecting;
    await vi.advanceTimersByTimeAsync(attachTimeoutMs * 2);
    expect(rec.sockets).toHaveLength(0);
    // 主动断开不是失败，也不是「已断开」：一条通知都不补。
    expect(rec.refusals).toHaveLength(0);
    expect(rec.closedReasons).toHaveLength(0);
  });

  it("状态只在真的变了才通知", async () => {
    const rec = build();
    await rec.connection.connect();
    rec.socket.push({ type: "attached", session_id: "ses-1", connection_id: "conn-a", writable: false, credit_bytes: 1024 });
    // 首屏与后续输出都不该再重复报同一条状态。
    rec.socket.push({ type: "screen", session_id: "ses-1", offset: 0, data: "" });
    rec.socket.push({ type: "screen", session_id: "ses-1", offset: 0, data: "" });
    rec.socket.push({ type: "control_changed", session_id: "ses-1", writable: true, control_epoch: 2 });
    rec.socket.push({ type: "control_changed", session_id: "ses-1", writable: true, control_epoch: 2 });
    expect(rec.statuses).toEqual(["read_only", "writable"]);

    rec.socket.push({ type: "close", session_id: "ses-1", reason: "exited" });
    expect(rec.statuses).toEqual(["read_only", "writable", "closed"]);
    // 撤销写权也只通知一次控制状态。
    expect(rec.controls.at(-1)!.writable).toBe(false);
    expect(rec.controls.at(-1)!.controlEpoch).toBe(0);
  });
});

describe("终端连接的取票取消", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("到上限就取消在途的取票：signal 被 abort，也不补报一条取票失败", async () => {
    const signals: AbortSignal[] = [];
    const rec = build({
      ticketFetcher: (signal) => {
        signals.push(signal);
        return new Promise((_resolve, reject) => {
          signal.addEventListener("abort", () => reject(new DOMException("取票被取消", "AbortError")));
        });
      },
    });
    const connecting = rec.connection.connect();
    expect(signals).toHaveLength(1);
    expect(signals[0]!.aborted).toBe(false);

    await vi.advanceTimersByTimeAsync(attachTimeoutMs);
    // 真的把请求取消了，不只是回来之后丢掉结果。
    expect(signals[0]!.aborted).toBe(true);
    await connecting;
    await vi.advanceTimersByTimeAsync(0);
    // 取消引起的失败不补报：这一次尝试已经用一条超时通知收尾了。
    expect(rec.refusals.map(([code]) => code)).toEqual(["attach_timeout"]);
    expect(rec.sockets).toHaveLength(0);
  });

  it("断开与换一次连接都取消上一次还在等的取票", async () => {
    const signals: AbortSignal[] = [];
    const rec = build({
      ticketFetcher: (signal) => {
        signals.push(signal);
        return new Promise(() => undefined);
      },
    });
    void rec.connection.connect();
    await vi.advanceTimersByTimeAsync(0);
    expect(signals).toHaveLength(1);

    // 又点了一次连接：上一次的票没人要了，请求当场取消。
    void rec.connection.connect();
    await vi.advanceTimersByTimeAsync(0);
    expect(signals).toHaveLength(2);
    expect(signals[0]!.aborted).toBe(true);
    expect(signals[1]!.aborted).toBe(false);

    // 主动断开：还在等的那一张也取消，而且一条通知都不补。
    rec.connection.disconnect();
    expect(signals[1]!.aborted).toBe(true);
    await vi.advanceTimersByTimeAsync(attachTimeoutMs * 2);
    expect(rec.refusals).toHaveLength(0);
    expect(rec.sockets).toHaveLength(0);
  });
});
