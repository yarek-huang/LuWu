// 终端面板的时序用例：连接从取票到附加的总上限、超时后的手动重试、附加成功
// 之后的安静终端、卸载与换会话的清理，以及迟到回调不落到新的一轮上。
//
// 时间全部走 vitest 的假时钟：没有真实等待，也没有真实 WebSocket。

import { act, fireEvent, render, screen } from "@testing-library/react";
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
  fit: 0,
  /** 最近一次注册的 onData 回调：测试用它模拟「只读时用户敲了键」。 */
  dataHandler: null as ((data: string) => void) | null,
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
    onData(cb: (data: string) => void): { dispose: () => void } {
      xterm.dataHandler = cb;
      return { dispose: () => undefined };
    }
    onResize(): { dispose: () => void } {
      return { dispose: () => undefined };
    }
  },
}));
vi.mock("@xterm/addon-fit", () => ({
  FitAddon: class {
    fit(): void {
      xterm.fit += 1;
    }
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
  /** 接管输入的接口替身：默认给一个 epoch 7 的授权。 */
  grant: ReturnType<typeof vi.fn>;
  /** 释放输入权的接口替身。 */
  drop: ReturnType<typeof vi.fn>;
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

function fixture(ticketFetcher?: (sessionId: string, signal?: AbortSignal) => Promise<StreamTicket>): PaneFixture {
  const sockets: FakeSocket[] = [];
  const urls: string[] = [];
  const tickets = vi.fn(ticketFetcher ?? (async (sessionId: string) => ticket(sessionId, "a")));
  const grant = vi.fn(async (_sessionId: string, connectionId: string) => ({
    session_id: "ses-1",
    connection_id: connectionId,
    control_epoch: 7,
    expires_at: 99_999,
    note: "已接管输入",
  }));
  const drop = vi.fn(async () => undefined);
  const client = {
    terminalTicket: tickets,
    takeControl: grant,
    releaseControl: drop,
  } as unknown as LuWuClient;
  return {
    client,
    tickets,
    grant,
    drop,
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
    expect(f.tickets).toHaveBeenLastCalledWith("ses-2", expect.any(AbortSignal));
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

describe("终端面板的接管与释放边界", () => {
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

  it("接管应答在换会话之后才回来：不写进新连接，busy 也复位", async () => {
    const pending = deferred<Awaited<ReturnType<LuWuClient["takeControl"]>>>();
    const f = fixture();
    f.grant.mockImplementation(() => pending.promise);
    const view = render(pane(f, "ses-1"));
    await settle();
    await act(async () => {
      f.sockets[0]!.push({ type: "attached", session_id: "ses-1", writable: false, control_epoch: 1, credit_bytes: 1024 });
    });

    const takeover = screen.getByRole("button", { name: "接管输入" }) as HTMLButtonElement;
    expect(takeover.disabled).toBe(false);
    await act(async () => {
      takeover.click();
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(f.grant).toHaveBeenCalledTimes(1);
    // 在途：接管/释放的按钮都不给重复点。
    expect((screen.getByRole("button", { name: "强制接管" }) as HTMLButtonElement).disabled).toBe(true);

    view.rerender(pane(f, "ses-2"));
    await settle();
    // 换了会话就是在途请求作废：按钮立刻回到可点的状态。
    expect((screen.getByRole("button", { name: "强制接管" }) as HTMLButtonElement).disabled).toBe(false);
    expect(screen.getByText("只读")).toBeTruthy();

    // 旧会话的那一张授权现在才回来：不写进这条新连接，也不顶掉这一轮的通知。
    await act(async () => {
      pending.resolve({
        session_id: "ses-1",
        connection_id: "conn-old",
        control_epoch: 9,
        expires_at: 99_999,
        note: "已接管输入",
      });
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(screen.queryByText(/可写/)).toBeNull();
    expect(screen.getByText("只读")).toBeTruthy();
    expect(notice()).toContain("正在连接终端");
    // 新连接一帧都没发：旧授权没有变成任何一帧输入。
    expect(f.sockets[1]!.sent).toHaveLength(0);
  });

  it("释放应答在断开之后才回来：不盖掉断开说明，也不假装刚释放过", async () => {
    const pending = deferred<undefined>();
    const f = fixture();
    f.drop.mockImplementation(() => pending.promise);
    render(pane(f, "ses-1"));
    await settle();
    await act(async () => {
      f.sockets[0]!.push({ type: "attached", session_id: "ses-1", writable: true, control_epoch: 3, credit_bytes: 1024 });
    });
    expect(screen.getByText(/可写 · epoch 3/)).toBeTruthy();

    await act(async () => {
      (screen.getByRole("button", { name: "释放输入权" }) as HTMLButtonElement).click();
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(f.drop).toHaveBeenCalledTimes(1);

    // 释放还没回来，连接就断了：授权随即撤销，busy 也复位。
    await act(async () => {
      f.sockets[0]!.push({ type: "close", session_id: "ses-1", reason: "exited" });
    });
    expect(screen.getByText("只读")).toBeTruthy();
    expect(notice()).toContain("连接已断开");
    expect((screen.getByRole("button", { name: "强制接管" }) as HTMLButtonElement).disabled).toBe(false);

    // 迟到的释放应答：不改这一轮的通知，也不把「已释放」写到断开之后。
    await act(async () => {
      pending.resolve(undefined);
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(notice()).toContain("连接已断开");
    expect(notice()).not.toContain("已释放输入权");
    expect(screen.getByText("只读")).toBeTruthy();
  });

  it("手动重试换一个新的连接号：重试后仍是只读，接管挂在新的连接上", async () => {
    const f = fixture();
    render(pane(f, "ses-1"));
    await settle();
    await act(async () => {
      f.sockets[0]!.push({ type: "attached", session_id: "ses-1", writable: false, credit_bytes: 1024 });
      f.sockets[0]!.push({
        type: "control_changed",
        session_id: "ses-1",
        writable: true,
        control_epoch: 4,
        control_expires_at: 99_999,
      });
    });
    expect(screen.getByText(/可写 · epoch 4/)).toBeTruthy();
    const before = connectionIdIn(f.urls[0]!);

    await act(async () => {
      (screen.getByRole("button", { name: "重新连接" }) as HTMLButtonElement).click();
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(f.sockets).toHaveLength(2);
    const after = connectionIdIn(f.urls[1]!);
    // 重试不复用旧连接号：服务端按号记账，复用就可能把旧授权算到这条新连接上。
    expect(after).not.toBe(before);
    expect(after).not.toBe("");
    // 重试从只读开始：上一条连接的写权不带过来。
    expect(screen.getByText("只读")).toBeTruthy();
    expect(screen.queryByText(/可写/)).toBeNull();
    expect((screen.getByRole("button", { name: "释放输入权" }) as HTMLButtonElement).disabled).toBe(true);
    expect(f.sockets[1]!.sent).toHaveLength(0);

    // 附加之后接管：带走的是新连接号。
    await act(async () => {
      f.sockets[1]!.push({ type: "attached", session_id: "ses-1", writable: false, control_epoch: 1, credit_bytes: 1024 });
    });
    await act(async () => {
      (screen.getByRole("button", { name: "接管输入" }) as HTMLButtonElement).click();
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(f.grant).toHaveBeenCalledTimes(1);
    expect(f.grant.mock.calls[0]![1]).toBe(after);
    expect(screen.getByText(/可写 · epoch 7/)).toBeTruthy();
  });

  it("卸载就取消在途的取票：signal 被 abort，不只是忽略结果", async () => {
    const signals: AbortSignal[] = [];
    const f = fixture((_sessionId, signal) => {
      signals.push(signal!);
      return new Promise<StreamTicket>(() => undefined);
    });
    const view = render(pane(f, "ses-1"));
    await settle();
    expect(signals).toHaveLength(1);
    expect(signals[0]!.aborted).toBe(false);

    view.unmount();
    // 取消的是请求本身：不是等它回来再把结果丢掉。
    expect(signals[0]!.aborted).toBe(true);
  });
});

describe("终端面板的视口档位与专注全屏", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    xterm.autoAck = true;
    xterm.pending = [];
    xterm.writes = 0;
    xterm.resets = 0;
    xterm.fit = 0;
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("切换档位重新适配；只读时 Escape 可退出专注全屏", async () => {
    const f = fixture();
    const view = render(pane(f, "ses-1"));
    await settle();
    await act(async () => {
      f.sockets[0]!.push({ type: "attached", session_id: "ses-1", writable: false, credit_bytes: 1024 });
    });
    const terminal = (): HTMLElement => view.container.querySelector(".terminal") as HTMLElement;
    expect(terminal().className).toContain("terminal--standard");
    expect(screen.getByRole("button", { name: "标准" }).getAttribute("aria-pressed")).toBe("true");
    expect(screen.getByText("只读")).toBeTruthy();

    xterm.fit = 0;
    fireEvent.click(screen.getByRole("button", { name: "加高" }));
    await act(async () => {
      await Promise.resolve();
    });
    // 每次切换档位都重新量一次布局并 fit。
    expect(xterm.fit).toBeGreaterThan(0);
    expect(terminal().className).toContain("terminal--tall");
    expect(screen.getByRole("button", { name: "加高" }).getAttribute("aria-pressed")).toBe("true");

    fireEvent.click(screen.getByRole("button", { name: "专注全屏" }));
    await act(async () => {
      await Promise.resolve();
    });
    expect(terminal().className).toContain("terminal--focus");
    expect(screen.getByRole("button", { name: "专注全屏" }).getAttribute("aria-pressed")).toBe("true");
    expect(screen.getByRole("button", { name: "退出全屏" })).toBeTruthy();

    // 只读态：Escape 退出全屏。
    await act(async () => {
      fireEvent.keyDown(document, { key: "Escape" });
    });
    expect(terminal().className).toContain("terminal--standard");
    expect(terminal().className).not.toContain("terminal--focus");
    expect(screen.queryByRole("button", { name: "退出全屏" })).toBeNull();
  });

  it("可写态下 Escape 交给终端程序不退出全屏；点「退出全屏」才恢复", async () => {
    const f = fixture();
    const view = render(pane(f, "ses-1"));
    await settle();
    fireEvent.click(screen.getByRole("button", { name: "专注全屏" }));
    await act(async () => {
      f.sockets[0]!.push({ type: "attached", session_id: "ses-1", writable: false, control_epoch: 1, credit_bytes: 1024 });
      f.sockets[0]!.push({
        type: "control_changed",
        session_id: "ses-1",
        writable: true,
        control_epoch: 4,
        control_expires_at: 99_999,
      });
    });
    const terminal = (): HTMLElement => view.container.querySelector(".terminal") as HTMLElement;
    expect(screen.getByText(/可写 · epoch 4/)).toBeTruthy();
    expect(terminal().className).toContain("terminal--focus");
    expect(terminal().className).toContain("terminal--writable");

    await act(async () => {
      fireEvent.keyDown(document, { key: "Escape" });
    });
    // ESC 没有被界面吞掉：仍停留在全屏（vim / claude / codex 需要它）。
    expect(terminal().className).toContain("terminal--focus");

    fireEvent.click(screen.getByRole("button", { name: "退出全屏" }));
    await act(async () => {
      await Promise.resolve();
    });
    expect(terminal().className).not.toContain("terminal--focus");
    expect(terminal().className).toContain("terminal--standard");
  });

  it("可写态呈现醒目的可写边框与徽标，只读态保持克制的「只读」", async () => {
    const f = fixture();
    const view = render(pane(f, "ses-1"));
    await settle();
    const terminal = (): HTMLElement => view.container.querySelector(".terminal") as HTMLElement;
    expect(terminal().className).not.toContain("terminal--writable");
    expect(screen.getByText("只读")).toBeTruthy();

    await act(async () => {
      f.sockets[0]!.push({ type: "attached", session_id: "ses-1", writable: false, control_epoch: 1, credit_bytes: 1024 });
      f.sockets[0]!.push({
        type: "control_changed",
        session_id: "ses-1",
        writable: true,
        control_epoch: 2,
        control_expires_at: 99_999,
      });
    });
    expect(screen.getByText(/可写 · epoch 2/)).toBeTruthy();
    expect(terminal().className).toContain("terminal--writable");
  });
});

describe("终端面板的接管引导与重新适配（#70）", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    xterm.autoAck = true;
    xterm.pending = [];
    xterm.writes = 0;
    xterm.resets = 0;
    xterm.fit = 0;
    xterm.dataHandler = null;
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("只读时按键被拒只给「立即接管输入」按钮，绝不自动接管；点击才调用 takeControl(false)", async () => {
    const f = fixture();
    render(pane(f, "ses-1"));
    await settle();
    await act(async () => {
      f.sockets[0]!.push({ type: "attached", session_id: "ses-1", writable: false, control_epoch: 1, credit_bytes: 1024 });
    });
    xterm.fit = 0;

    await act(async () => {
      xterm.dataHandler?.("ls\r");
      await Promise.resolve();
    });
    // 只读被拒：通知栏出现接管引导，但一个请求都还没发——不自动越权接管。
    expect(notice()).toContain("当前是只读");
    const takeOver = screen.getByRole("button", { name: "立即接管输入" }) as HTMLButtonElement;
    expect(f.grant).not.toHaveBeenCalled();

    await act(async () => {
      takeOver.click();
      await Promise.resolve();
    });
    expect(f.grant).toHaveBeenCalledTimes(1);
    expect(f.grant.mock.calls[0]?.[0]).toBe("ses-1");
    // 第四个参数是 takeover：false —— 走普通接管而不是强制抢占。
    expect(f.grant.mock.calls[0]?.[3]).toBe(false);
  });

  it("refitKey 变化只让 xterm 重新 fit，不重建连接（不重复取票）", async () => {
    const f = fixture();
    const control = { writable: false, control_epoch: 0 };
    const view = render(
      <TerminalPane
        client={f.client}
        sessionId="ses-1"
        displayName="中文任务终端"
        control={control}
        socketFactory={f.socketFactory}
        refitKey={0}
      />,
    );
    await settle();
    expect(f.tickets).toHaveBeenCalledTimes(1);
    xterm.fit = 0;

    view.rerender(
      <TerminalPane
        client={f.client}
        sessionId="ses-1"
        displayName="中文任务终端"
        control={control}
        socketFactory={f.socketFactory}
        refitKey={1}
      />,
    );
    await act(async () => {
      await Promise.resolve();
    });
    expect(xterm.fit).toBeGreaterThan(0);
    // 连接没有重建：票据与 socket 都还是原来那一条。
    expect(f.tickets).toHaveBeenCalledTimes(1);
    expect(f.sockets).toHaveLength(1);
    expect(f.sockets[0]!.closed).toBe(false);
  });

  it("可写态有 expires_at 时顶栏显示「输入权 HH:mm 到期」", async () => {
    const f = fixture();
    const expires = new Date(2026, 11, 29, 14, 35, 0).getTime();
    render(pane(f, "ses-1"));
    await settle();
    await act(async () => {
      f.sockets[0]!.push({
        type: "attached",
        session_id: "ses-1",
        writable: true,
        control_epoch: 3,
        control_expires_at: expires,
        credit_bytes: 1024,
      });
    });
    expect(screen.getByText("输入权 14:35 到期")).toBeTruthy();
  });
});
