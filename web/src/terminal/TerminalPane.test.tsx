// 终端面板的时序用例：连接从取票到附加的总上限、超时后的手动重试、附加成功
// 之后的安静终端、卸载与换会话的清理，以及迟到回调不落到新的一轮上。
//
// 时间全部走 vitest 的假时钟：没有真实等待，也没有真实 WebSocket。

import { act, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { LuWuClient, StreamTicket } from "../api/client";
import { TerminalPane } from "./TerminalPane";
import { attachTimeoutMs, type SocketLike } from "./connection";

// xterm 需要真实 canvas 与布局，jsdom 里没有：这里用一个只记录写入的替身，
// 并且可以决定写入回调是立刻执行（自动确认）还是留给测试晚点再调。
const xterm = vi.hoisted(() => ({
  autoAck: true,
  pending: [] as (() => void)[],
  writes: 0,
  resets: 0,
}));

vi.mock("@xterm/xterm", () => ({
  Terminal: class {
    loadAddon(): void {}
    open(): void {}
    reset(): void {
      xterm.resets += 1;
    }
    write(_data: Uint8Array, cb?: () => void): void {
      xterm.writes += 1;
      if (xterm.autoAck) cb?.();
      else if (cb) xterm.pending.push(cb);
    }
    dispose(): void {}
    onData(): { dispose: () => void } {
      return { dispose: () => undefined };
    }
    onResize(): { dispose: () => void } {
      return { dispose: () => undefined };
    }
  },
}));
vi.mock("@xterm/addon-fit", () => ({
  FitAddon: class {
    fit(): void {}
  },
}));
vi.mock("@xterm/xterm/css/xterm.css", () => ({}));

/** fakeSocket 只记录发出与关闭，并让测试推入服务端消息。 */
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

  consumed(): Record<string, unknown>[] {
    return this.sent.filter((m) => m.type === "consumed");
  }
}

type PaneFixture = {
  client: LuWuClient;
  tickets: ReturnType<typeof vi.fn>;
  sockets: FakeSocket[];
  urls: string[];
  socketFactory: (url: string) => SocketLike;
};

const ticket = (sessionId: string, key: string): StreamTicket => ({
  ticket_id: key,
  ticket: `ticket-${key}`,
  kind: "terminal",
  expires_at: 0,
  path: `/api/v1/terminals/ws?session_id=${sessionId}`,
});

function fixture(ticketFetcher?: (sessionId: string) => Promise<StreamTicket>): PaneFixture {
  const sockets: FakeSocket[] = [];
  const urls: string[] = [];
  const tickets = vi.fn(ticketFetcher ?? (async (sessionId: string) => ticket(sessionId, "a")));
  const client = {
    terminalTicket: tickets,
    takeControl: vi.fn(),
    releaseControl: vi.fn(async () => undefined),
  } as unknown as LuWuClient;
  return {
    client,
    tickets,
    sockets,
    urls,
    socketFactory: (url: string) => {
      const socket = new FakeSocket();
      sockets.push(socket);
      urls.push(url);
      return socket;
    },
  };
}

/** deferred 让测试决定一个承诺什么时候兑现（模拟迟到的响应）。 */
function deferred<T>(): { promise: Promise<T>; resolve: (v: T) => void } {
  let resolve: (v: T) => void = () => undefined;
  const promise = new Promise<T>((r) => {
    resolve = r;
  });
  return { promise, resolve };
}

/** settle 把微任务队列跑干净：取票与打开 socket 都是异步的。 */
async function settle(): Promise<void> {
  await act(async () => {
    for (let i = 0; i < 5; i += 1) await Promise.resolve();
  });
}

/** advance 推进假时钟，并把推进期间发生的状态更新收进 act。 */
async function advance(ms: number): Promise<void> {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}

/** connectionIdIn 取出 URL 里的连接号：一个会话一个，换会话就换。 */
function connectionIdIn(url: string): string {
  return new URL(url).searchParams.get("connection_id") ?? "";
}

function pane(f: PaneFixture, sessionId: string): JSX.Element {
  return (
    <TerminalPane
      client={f.client}
      sessionId={sessionId}
      displayName="中文任务终端"
      control={{ writable: false, control_epoch: 0 }}
      socketFactory={f.socketFactory}
    />
  );
}

const notice = (): string => screen.getByRole("status").textContent ?? "";

describe("终端面板的连接等待", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    xterm.autoAck = true;
    xterm.pending = [];
    xterm.writes = 0;
    xterm.resets = 0;
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("取票、打开与附加超过上限后给出可读错误，手动重试可点", async () => {
    const f = fixture();
    render(pane(f, "ses-1"));
    await settle();

    expect(f.tickets).toHaveBeenCalledTimes(1);
    expect(f.sockets).toHaveLength(1);
    expect(notice()).toContain("正在连接终端");
    const retry = screen.getByRole("button", { name: "重新连接" }) as HTMLButtonElement;
    // 还在等的时候不给重复点：上限一到就会自己变成可重试的状态。
    expect(retry.disabled).toBe(true);

    await advance(attachTimeoutMs);
    expect(notice()).toContain("连接超时");
    // 错误要说清怎么办：点「重新连接」，而且重连从只读开始。
    expect(notice()).toContain("重新连接");
    expect(notice()).toContain("只读");
    expect(retry.disabled).toBe(false);
    expect(f.sockets[0]!.closed).toBe(true);
    // 没有自动重连：票据仍然只取过那一次。
    expect(f.tickets).toHaveBeenCalledTimes(1);

    await act(async () => {
      retry.click();
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(f.tickets).toHaveBeenCalledTimes(2);
    expect(f.sockets).toHaveLength(2);
    expect(notice()).toContain("正在连接终端");

    // 这一次附加上了：回到只读，而且安静多久都不会再被判成超时。
    await act(async () => {
      f.sockets[1]!.push({ type: "attached", session_id: "ses-1", writable: false, credit_bytes: 1024 });
    });
    expect(screen.getByText("只读")).toBeTruthy();
    expect(notice()).toContain("只读：先看");
    expect(retry.disabled).toBe(false);

    await advance(attachTimeoutMs * 5);
    expect(notice()).not.toContain("连接超时");
    expect(f.tickets).toHaveBeenCalledTimes(2);
  });

  it("附加成功之后安静很久，状态与输入权都不被改动", async () => {
    const f = fixture();
    render(pane(f, "ses-1"));
    await settle();
    await act(async () => {
      f.sockets[0]!.push({ type: "attached", session_id: "ses-1", writable: false, credit_bytes: 1024 });
      f.sockets[0]!.push({ type: "screen", session_id: "ses-1", offset: 0, data: "aGk=" });
    });
    expect(xterm.writes).toBe(1);

    await advance(attachTimeoutMs * 8);
    expect(notice()).not.toContain("连接超时");
    expect(screen.getByText("只读")).toBeTruthy();
    expect(f.sockets[0]!.closed).toBe(false);
    expect(screen.getByRole("button", { name: "重新连接" }).hasAttribute("disabled")).toBe(false);
  });

  it("卸载即作废这一条连接：迟到的票不再开 socket，也不再报超时", async () => {
    const first = deferred<StreamTicket>();
    const f = fixture(() => first.promise);
    const view = render(pane(f, "ses-1"));
    await settle();
    expect(f.sockets).toHaveLength(0);

    view.unmount();
    first.resolve(ticket("ses-1", "late"));
    await settle();
    await advance(attachTimeoutMs * 3);
    // 卸载之后既没有新 socket，也没有把超时错误塞回已经不在的界面上。
    expect(f.sockets).toHaveLength(0);
  });

  it("卸载时关掉还在等附加的 socket", async () => {
    const f = fixture();
    const view = render(pane(f, "ses-1"));
    await settle();
    expect(f.sockets).toHaveLength(1);
    expect(f.sockets[0]!.closed).toBe(false);

    view.unmount();
    expect(f.sockets[0]!.closed).toBe(true);
    await advance(attachTimeoutMs * 3);
    // 断开之后计时钟也停了：没有重连，也没有第二个 socket。
    expect(f.sockets).toHaveLength(1);
  });

  it("换会话就是换一条连接：旧 socket 被关掉，旧的连接号不再复用", async () => {
    let call = 0;
    const f = fixture(async (sessionId: string) => {
      call += 1;
      return ticket(sessionId, `t${call}`);
    });
    const view = render(pane(f, "ses-1"));
    await settle();
    expect(f.sockets).toHaveLength(1);

    view.rerender(pane(f, "ses-2"));
    await settle();
    expect(f.tickets).toHaveBeenLastCalledWith("ses-2");
    expect(f.sockets).toHaveLength(2);
    expect(f.sockets[0]!.closed).toBe(true);
    expect(f.urls[0]).toContain("session_id=ses-1");
    expect(f.urls[1]).toContain("session_id=ses-2");
    // 连接号一个会话一个：上一条连接的写权不会被算到这一条头上。
    expect(connectionIdIn(f.urls[0]!)).not.toBe(connectionIdIn(f.urls[1]!));
    expect(connectionIdIn(f.urls[1]!)).not.toBe("");
  });

  it("换会话后上一条连接的写权、通知都不带过来，新连接仍从只读开始", async () => {
    const f = fixture();
    const view = render(pane(f, "ses-1"));
    await settle();
    await act(async () => {
      f.sockets[0]!.push({ type: "attached", session_id: "ses-1", writable: false, credit_bytes: 1024 });
      f.sockets[0]!.push({
        type: "control_changed",
        session_id: "ses-1",
        writable: true,
        control_epoch: 5,
        control_expires_at: 99_999,
      });
    });
    expect(screen.getByText(/可写 · epoch 5/)).toBeTruthy();

    view.rerender(pane(f, "ses-2"));
    await settle();
    // 换了终端就是另一次附加：写权不继承，界面回到只读，通知也换成这一条连接的。
    expect(screen.getByText("只读")).toBeTruthy();
    expect(screen.queryByText(/可写/)).toBeNull();
    expect(notice()).toContain("正在连接终端");
    expect(f.sockets[0]!.closed).toBe(true);
    // 新连接在附加之前一帧都不发：旧 epoch 的输入不会跟过来。
    expect(f.sockets[1]!.sent).toHaveLength(0);
  });

  it("换会话之后，旧会话迟到的票据与旧 socket 的消息都不作数", async () => {
    const first = deferred<StreamTicket>();
    const f = fixture((sessionId: string) => (sessionId === "ses-1" ? first.promise : Promise.resolve(ticket(sessionId, "b"))));
    const view = render(pane(f, "ses-1"));
    await settle();
    expect(f.sockets).toHaveLength(0);

    view.rerender(pane(f, "ses-2"));
    await settle();
    expect(f.sockets).toHaveLength(1);

    await act(async () => {
      f.sockets[0]!.push({ type: "attached", session_id: "ses-2", writable: false, credit_bytes: 1024 });
    });
    expect(screen.getByText("只读")).toBeTruthy();

    // 旧会话的票现在才回来：不会为它开第二条连接，也不会改状态。
    first.resolve(ticket("ses-1", "a"));
    await settle();
    await advance(attachTimeoutMs * 2);
    expect(f.sockets).toHaveLength(1);
    expect(notice()).not.toContain("连接超时");
  });

  it("旧附件的写入回调不会确认到新的一轮", async () => {
    xterm.autoAck = false;
    const f = fixture();
    render(pane(f, "ses-1"));
    await settle();
    await act(async () => {
      f.sockets[0]!.push({ type: "attached", session_id: "ses-1", writable: false, credit_bytes: 1024 });
      f.sockets[0]!.push({ type: "screen", session_id: "ses-1", offset: 0, data: "aGk=" });
      f.sockets[0]!.push({ type: "data", session_id: "ses-1", offset: 2, data: "eW8=" });
    });
    expect(xterm.pending).toHaveLength(2);
    const staleCallbacks = xterm.pending.slice();

    // 重新连接：新的票据、新的 socket、新的一轮附加。
    await act(async () => {
      (screen.getByRole("button", { name: "重新连接" }) as HTMLButtonElement).click();
      await vi.advanceTimersByTimeAsync(0);
    });
    await act(async () => {
      f.sockets[1]!.push({ type: "attached", session_id: "ses-1", writable: false, credit_bytes: 1024 });
    });

    // 上一轮迟到的两个写入回调：不记账、也不确认到新的 socket 上。
    await act(async () => {
      for (const cb of staleCallbacks) cb();
    });
    expect(f.sockets[1]!.consumed()).toHaveLength(0);
    expect(f.sockets[0]!.consumed()).toHaveLength(0);

    // 这一轮自己的回调照常确认。
    await act(async () => {
      f.sockets[1]!.push({ type: "screen", session_id: "ses-1", offset: 0, data: "eW8=" });
    });
    await act(async () => {
      for (const cb of xterm.pending.slice(staleCallbacks.length)) cb();
    });
    expect(f.sockets[1]!.consumed()).toHaveLength(1);
    expect(f.sockets[1]!.consumed()[0]!.bytes).toBe(2);
  });
});
