import { describe, expect, it, vi } from "vitest";

import { TerminalConnection, type SocketLike } from "./connection";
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
}

type Recorder = {
  outputs: Chunk[];
  screens: { chunk: Chunk; historyMissing: boolean }[];
  controls: ControlState[];
  refusals: [string, string][];
  closedReasons: string[];
  connection: TerminalConnection;
  socket: FakeSocket;
};

function build(now = () => 1000): Recorder {
  const socket = new FakeSocket();
  const rec: Recorder = {
    outputs: [],
    screens: [],
    controls: [],
    refusals: [],
    closedReasons: [],
    socket,
    connection: undefined as unknown as TerminalConnection,
  };
  rec.connection = new TerminalConnection(
    {
      sessionId: "ses-1",
      connectionId: "conn-a",
      ticketFetcher: async () => ({ ticket: "tkt", path: "/api/v1/terminals/ws?session_id=ses-1" }),
      wsUrlBuilder: (path) => `ws://127.0.0.1${path}`,
      socketFactory: () => socket,
      now,
    },
    {
      onOutput: (chunk) => rec.outputs.push(chunk),
      onScreen: (chunk, historyMissing) => rec.screens.push({ chunk, historyMissing }),
      onControl: (state) => rec.controls.push(state),
      onFacts: () => undefined,
      onRefusal: (code, message) => rec.refusals.push([code, message]),
      onClosed: (reason) => rec.closedReasons.push(reason),
      onStatus: () => undefined,
    },
  );
  return rec;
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
