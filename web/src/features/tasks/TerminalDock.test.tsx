// 常驻终端停靠栏（#70）：可拖拽分隔条的无障碍语义、键盘步进、localStorage 持久化、
// 指针拖拽、富状态会话标签与业务事件驱动的静默重读。
//
// 终端会话的绑定隔离安全性仍由 link.test.tsx 的 10 项断言守住；这里只测新增的
// 尺寸调节与事件驱动行为，不改动绑定隔离逻辑。

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import type { FactView, FactsView, LuWuClient, TerminalSessionView } from "../../api/client";
import { EventBusProvider, type EventSocketLike } from "../events/eventBus";
import { TerminalDock } from "./TerminalDock";

const xtermSpy = vi.hoisted(() => ({
  created: 0,
  fits: 0,
  /** 每次 new Terminal(options) 的选项：读屏模式等开关在这里核对。 */
  options: [] as Record<string, unknown>[],
}));

vi.mock("@xterm/xterm", () => ({
  Terminal: class {
    constructor(options?: Record<string, unknown>) {
      xtermSpy.created += 1;
      xtermSpy.options.push(options ?? {});
    }
    loadAddon(): void {}
    open(): void {}
    reset(): void {}
    write(): void {}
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
    fit(): void {
      xtermSpy.fits += 1;
    }
  },
}));
vi.mock("@xterm/xterm/css/xterm.css", () => ({}));

const fact = (status: string, extra: Partial<FactView> = {}): FactView => ({
  status,
  source: "node_observed",
  stale: false,
  ...extra,
});

const facts: FactsView = {
  connection: fact("online"),
  process: fact("running"),
  agent: fact("idle"),
  delivery: fact("none"),
};

function sessionView(
  id: string,
  name: string,
  taskId: string,
  pending = 0,
  processStatus = "running",
): TerminalSessionView {
  return {
    session_id: id,
    display_name: name,
    node_label: "本机",
    node_trusted: true,
    isolated: false,
    interactive: true,
    cols: 120,
    rows: 32,
    facts: { ...facts, process: fact(processStatus) },
    control: { writable: false, control_epoch: 0 },
    pending_blocks: pending,
    blocks: [],
    binding: {
      session_id: id,
      run_id: `run-${id}`,
      assignment_id: "asg-1",
      task_id: taskId,
      node_id: "node-1",
      process_address: "p1",
      bound_at: 1,
    },
  };
}

function dockClient(views: Record<string, TerminalSessionView>) {
  const getTerminalSession = vi.fn(async (id: string) => views[id]);
  const raw = {
    getTerminalSession,
    getFacts: vi.fn(async () => ({ facts, history: [] })),
    listTerminalSessions: vi.fn(async () => Object.values(views)),
    terminalTicket: vi.fn(() => new Promise(() => undefined)),
    takeControl: vi.fn(),
    releaseControl: vi.fn(),
  };
  return { client: raw as unknown as LuWuClient, getTerminalSession };
}

/** 给分隔条的拖拽数学一个确定的容器尺寸（jsdom 里默认全是 0）。 */
function sizeWrapper(container: HTMLElement, width: number, height: number): void {
  const wrap = container.querySelector(".workbench-with-dock") as HTMLElement | null;
  if (!wrap) throw new Error("找不到 .workbench-with-dock");
  wrap.getBoundingClientRect = () =>
    ({ width, height, top: 0, left: 0, right: width, bottom: height, x: 0, y: 0, toJSON: () => ({}) }) as DOMRect;
}

/** 指针事件在 jsdom 里不一定有 PointerEvent 构造器：统一发带坐标的 MouseEvent。 */
function pointer(target: Window | Element, type: string, coords: { clientX?: number; clientY?: number }): void {
  const event = new MouseEvent(type, {
    bubbles: true,
    cancelable: true,
    clientX: coords.clientX ?? 0,
    clientY: coords.clientY ?? 0,
  });
  fireEvent(target, event);
}

class FakeEventSocket implements EventSocketLike {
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
}

beforeEach(() => {
  localStorage.clear();
  xtermSpy.created = 0;
  xtermSpy.fits = 0;
  xtermSpy.options = [];
});

const flush = async (): Promise<void> => {
  await act(async () => {
    for (let i = 0; i < 4; i += 1) await Promise.resolve();
  });
};

describe("常驻终端停靠栏的分隔条（#70）", () => {
  it("底部停靠与右侧分屏各有无障碍分隔条，并给出范围与当前值", async () => {
    const { client } = dockClient({ "ses-1": sessionView("ses-1", "本任务终端", "task-1") });
    render(
      <TerminalDock client={client} taskId="task-1" sessionId="ses-1">
        <p>主内容</p>
      </TerminalDock>,
    );
    await waitFor(() => expect(screen.getByText("本任务终端")).toBeTruthy());

    const bottom = screen.getByRole("separator", { name: "调整终端高度" });
    expect(bottom.getAttribute("aria-orientation")).toBe("horizontal");
    expect(bottom.getAttribute("aria-valuemin")).toBe("240");
    expect(bottom.getAttribute("aria-valuemax")).toBe("680");
    expect(bottom.getAttribute("aria-valuenow")).toBe("380");
    expect(bottom.getAttribute("tabindex")).toBe("0");

    fireEvent.click(screen.getByRole("button", { name: /右侧分屏/ }));
    const right = screen.getByRole("separator", { name: "调整终端宽度" });
    expect(right.getAttribute("aria-orientation")).toBe("vertical");
    expect(right.getAttribute("aria-valuemin")).toBe("32");
    expect(right.getAttribute("aria-valuemax")).toBe("65");
    expect(right.getAttribute("aria-valuenow")).toBe("46");
    expect(right.getAttribute("tabindex")).toBe("0");

    // 折叠终端与专注全屏不显示拖拽条。
    fireEvent.click(screen.getByRole("button", { name: /折叠终端/ }));
    expect(screen.queryByRole("separator")).toBeNull();
  });

  it("键盘步进：右侧分屏 ArrowLeft/Right 步进 2%，底部停靠 ArrowUp/Down 步进 24px，写入 localStorage 并触发 refit", async () => {
    const { client } = dockClient({ "ses-1": sessionView("ses-1", "本任务终端", "task-1") });
    render(
      <TerminalDock client={client} taskId="task-1" sessionId="ses-1">
        <p>主内容</p>
      </TerminalDock>,
    );
    await waitFor(() => expect(screen.getByText("本任务终端")).toBeTruthy());

    const bottom = screen.getByRole("separator", { name: "调整终端高度" });
    const fitsBefore = xtermSpy.fits;
    fireEvent.keyDown(bottom, { key: "ArrowUp" });
    expect(bottom.getAttribute("aria-valuenow")).toBe("404");
    expect(localStorage.getItem("luwu.dock.bottomPx")).toBe("404");
    expect(xtermSpy.fits).toBeGreaterThan(fitsBefore);

    fireEvent.keyDown(bottom, { key: "ArrowDown" });
    expect(bottom.getAttribute("aria-valuenow")).toBe("380");
    expect(localStorage.getItem("luwu.dock.bottomPx")).toBe("380");

    fireEvent.click(screen.getByRole("button", { name: /右侧分屏/ }));
    const right = screen.getByRole("separator", { name: "调整终端宽度" });
    const fitsBeforeRight = xtermSpy.fits;
    fireEvent.keyDown(right, { key: "ArrowLeft" });
    expect(right.getAttribute("aria-valuenow")).toBe("48");
    expect(localStorage.getItem("luwu.dock.rightPct")).toBe("48");
    expect(xtermSpy.fits).toBeGreaterThan(fitsBeforeRight);

    fireEvent.keyDown(right, { key: "ArrowRight" });
    expect(right.getAttribute("aria-valuenow")).toBe("46");
    expect(localStorage.getItem("luwu.dock.rightPct")).toBe("46");

    // 步进有上下界：一直按箭头键不会越出 32–65 与 240–680。
    for (let i = 0; i < 40; i += 1) fireEvent.keyDown(right, { key: "ArrowRight" });
    expect(right.getAttribute("aria-valuenow")).toBe("32");
    for (let i = 0; i < 40; i += 1) fireEvent.keyDown(right, { key: "ArrowLeft" });
    expect(right.getAttribute("aria-valuenow")).toBe("65");

    fireEvent.click(screen.getByRole("button", { name: /底部停靠/ }));
    const bottomAgain = screen.getByRole("separator", { name: "调整终端高度" });
    for (let i = 0; i < 40; i += 1) fireEvent.keyDown(bottomAgain, { key: "ArrowDown" });
    expect(bottomAgain.getAttribute("aria-valuenow")).toBe("240");
    for (let i = 0; i < 40; i += 1) fireEvent.keyDown(bottomAgain, { key: "ArrowUp" });
    expect(bottomAgain.getAttribute("aria-valuenow")).toBe("680");
  });

  it("从 localStorage 恢复上次的比例与高度", async () => {
    localStorage.setItem("luwu.dock.rightPct", "60");
    localStorage.setItem("luwu.dock.bottomPx", "520");
    const { client } = dockClient({ "ses-1": sessionView("ses-1", "本任务终端", "task-1") });
    const first = render(
      <TerminalDock client={client} taskId="task-1" sessionId="ses-1">
        <p>主内容</p>
      </TerminalDock>,
    );
    await waitFor(() => expect(first.getByText("本任务终端")).toBeTruthy());
    expect(first.getByRole("separator", { name: "调整终端高度" }).getAttribute("aria-valuenow")).toBe("520");
    first.unmount();

    // 存的越界值会被夹回合法范围，不会把布局撑坏。
    localStorage.setItem("luwu.dock.rightPct", "999");
    const { client: client2 } = dockClient({ "ses-1": sessionView("ses-1", "本任务终端", "task-1") });
    const second = render(
      <TerminalDock client={client2} taskId="task-1" sessionId="ses-1">
        <p>主内容二</p>
      </TerminalDock>,
    );
    await waitFor(() => expect(second.getByText("本任务终端")).toBeTruthy());
    fireEvent.click(second.getByRole("button", { name: /右侧分屏/ }));
    expect(second.getByRole("separator", { name: "调整终端宽度" }).getAttribute("aria-valuenow")).toBe("65");
  });

  it("指针拖拽：右侧分屏拖动改列宽比例，pointerup 才提交并触发 refit", async () => {
    const { client } = dockClient({ "ses-1": sessionView("ses-1", "本任务终端", "task-1") });
    const view = render(
      <TerminalDock client={client} taskId="task-1" sessionId="ses-1">
        <p>主内容</p>
      </TerminalDock>,
    );
    await waitFor(() => expect(view.getByText("本任务终端")).toBeTruthy());
    fireEvent.click(view.getByRole("button", { name: /右侧分屏/ }));
    sizeWrapper(view.container, 1000, 800);
    const right = view.getByRole("separator", { name: "调整终端宽度" });
    const fitsBefore = xtermSpy.fits;

    pointer(right, "pointerdown", { clientX: 500 });
    pointer(window, "pointermove", { clientX: 400 });
    // 分隔条向左拖 100px（容器宽 1000）→ 终端列宽 +10%：46 → 56。
    expect(right.getAttribute("aria-valuenow")).toBe("56");
    pointer(window, "pointermove", { clientX: 380 });
    expect(right.getAttribute("aria-valuenow")).toBe("58");
    pointer(window, "pointerup", { clientX: 380 });
    expect(localStorage.getItem("luwu.dock.rightPct")).toBe("58");
    expect(xtermSpy.fits).toBeGreaterThan(fitsBefore);

    // 拖出范围会被夹在 32–65 内。
    pointer(right, "pointerdown", { clientX: 500 });
    pointer(window, "pointermove", { clientX: 100 });
    expect(right.getAttribute("aria-valuenow")).toBe("65");
    pointer(window, "pointerup", { clientX: 100 });
    expect(localStorage.getItem("luwu.dock.rightPct")).toBe("65");
  });

  it("指针拖拽：底部停靠向上拖变高、向下拖变矮，范围 240–680px", async () => {
    const { client } = dockClient({ "ses-1": sessionView("ses-1", "本任务终端", "task-1") });
    const view = render(
      <TerminalDock client={client} taskId="task-1" sessionId="ses-1">
        <p>主内容</p>
      </TerminalDock>,
    );
    await waitFor(() => expect(view.getByText("本任务终端")).toBeTruthy());
    sizeWrapper(view.container, 1000, 800);
    const bottom = view.getByRole("separator", { name: "调整终端高度" });

    pointer(bottom, "pointerdown", { clientY: 400 });
    pointer(window, "pointermove", { clientY: 350 });
    expect(bottom.getAttribute("aria-valuenow")).toBe("430");
    pointer(window, "pointerup", { clientY: 350 });
    expect(localStorage.getItem("luwu.dock.bottomPx")).toBe("430");

    pointer(bottom, "pointerdown", { clientY: 400 });
    pointer(window, "pointermove", { clientY: 900 });
    expect(bottom.getAttribute("aria-valuenow")).toBe("240");
    pointer(window, "pointerup", { clientY: 900 });
    expect(localStorage.getItem("luwu.dock.bottomPx")).toBe("240");
  });
});

describe("常驻终端停靠栏的富状态会话标签与事件驱动（#70）", () => {
  it("多终端切换芯片带进程方刻度与待解阻塞数", async () => {
    const views = {
      "ses-1": sessionView("ses-1", "本任务终端一", "task-1", 2, "blocked"),
      "ses-2": sessionView("ses-2", "本任务终端二", "task-1", 0, "running"),
    };
    const { client } = dockClient(views);
    render(
      <TerminalDock client={client} taskId="task-1" sessionId="ses-1">
        <p>主内容</p>
      </TerminalDock>,
    );
    await waitFor(() => expect(screen.getByRole("group", { name: "本任务的终端会话" })).toBeTruthy());
    const switcher = screen.getByRole("group", { name: "本任务的终端会话" });
    const first = within(switcher).getByRole("button", { name: /本任务终端一/ });
    const second = within(switcher).getByRole("button", { name: /本任务终端二/ });

    // 进程 blocked → 刻度 tick--blocked；进程 running → tick--ok。
    expect(first.querySelector(".tick")?.className).toContain("tick--blocked");
    expect(second.querySelector(".tick")?.className).toContain("tick--ok");
    // 待解阻塞角标仍在。
    expect(within(first).getByText("2")).toBeTruthy();
    expect(within(second).queryByText("2")).toBeNull();
  });

  it("业务事件到达时静默重读当前会话，不重建终端、不翻 loading 文案", async () => {
    const views = { "ses-1": sessionView("ses-1", "本任务终端", "task-1") };
    const { client, getTerminalSession } = dockClient(views);
    const sockets: FakeEventSocket[] = [];
    const bus = {
      eventsTicket: vi.fn(async () => ({ ticket: "tk-1", path: "/api/v1/events/ws" })),
      eventsAfter: vi.fn(async (after: number) => ({ kinds: [], cursor: after })),
    };

    render(
      <EventBusProvider
        client={bus}
        socketFactory={(url: string) => {
          const socket = new FakeEventSocket(url);
          sockets.push(socket);
          return socket;
        }}
        pollIntervalMs={60_000}
      >
        <TerminalDock client={client} taskId="task-1" sessionId="ses-1">
          <p>主内容</p>
        </TerminalDock>
      </EventBusProvider>,
    );
    await waitFor(() => expect(screen.getByText("本任务终端")).toBeTruthy());
    await waitFor(() => expect(sockets).toHaveLength(1));
    const callsBefore = getTerminalSession.mock.calls.length;
    const createdBefore = xtermSpy.created;

    await act(async () => {
      sockets[0]!.push({ type: "ready", cursor: 0 });
    });
    await act(async () => {
      sockets[0]!.push({ type: "event", seq: 1, event: { seq: 1, kind: "fact.updated", object_id: "ses-1" } });
      await flush();
    });
    await waitFor(() => expect(getTerminalSession.mock.calls.length).toBeGreaterThan(callsBefore));
    // 静默：还是同一个终端实例，没有因为事件重开 WebSocket / 重挂 xterm。
    expect(xtermSpy.created).toBe(createdBefore);
    expect(screen.getByText("本任务终端")).toBeTruthy();
  });
});

describe("终端停靠舱盲审修复（#73）", () => {
  it("P1-05：分隔条内「收窄 / 放宽」按钮不靠拖拽即可步进，aria-valuenow 同步并写入 localStorage", async () => {
    const { client } = dockClient({ "ses-1": sessionView("ses-1", "本任务终端", "task-1") });
    render(
      <TerminalDock client={client} taskId="task-1" sessionId="ses-1">
        <p>主内容</p>
      </TerminalDock>,
    );
    await waitFor(() => expect(screen.getByText("本任务终端")).toBeTruthy());

    const bottom = screen.getByRole("separator", { name: "调整终端高度" });
    // 命中区扩到 24px（视觉仍 10px：背景只画在 content-box）——合流补录后这组
    // 属性在 styles.css 的 `.dock-gutter--vertical / --horizontal` 类规则里，
    // 这里核对分隔条挂着对应的方向类（不再写内联样式）。
    expect(bottom.className).toContain("dock-gutter--horizontal");
    expect(bottom.getAttribute("style")).toBeNull();

    const taller = within(bottom).getByRole("button", { name: "放宽终端高度（分隔条上移）" });
    const shorter = within(bottom).getByRole("button", { name: "收窄终端高度（分隔条下移）" });
    // Label in Name：可访问名原样包含可见文字「放宽」「收窄」；目标是 24×24。
    expect(taller.textContent).toBe("放宽");
    expect(shorter.textContent).toBe("收窄");
    expect(taller.style.width).toBe("24px");
    expect(taller.style.height).toBe("24px");

    const fitsBefore = xtermSpy.fits;
    fireEvent.click(taller);
    expect(bottom.getAttribute("aria-valuenow")).toBe("404");
    expect(localStorage.getItem("luwu.dock.bottomPx")).toBe("404");
    expect(xtermSpy.fits).toBeGreaterThan(fitsBefore);

    fireEvent.click(shorter);
    expect(bottom.getAttribute("aria-valuenow")).toBe("380");
    expect(localStorage.getItem("luwu.dock.bottomPx")).toBe("380");

    // 右侧分屏：收窄 = 终端列变窄（比例减小），放宽 = 变大。
    fireEvent.click(screen.getByRole("button", { name: /右侧分屏/ }));
    const right = screen.getByRole("separator", { name: "调整终端宽度" });
    expect(right.className).toContain("dock-gutter--vertical");
    expect(right.getAttribute("style")).toBeNull();
    const narrower = within(right).getByRole("button", { name: "收窄终端宽度（分隔条右移）" });
    const wider = within(right).getByRole("button", { name: "放宽终端宽度（分隔条左移）" });
    fireEvent.click(narrower);
    expect(right.getAttribute("aria-valuenow")).toBe("44");
    expect(localStorage.getItem("luwu.dock.rightPct")).toBe("44");
    fireEvent.click(wider);
    expect(right.getAttribute("aria-valuenow")).toBe("46");

    // 点按步进同样有界：连点不会越出 32–65。
    for (let i = 0; i < 40; i += 1) fireEvent.click(narrower);
    expect(right.getAttribute("aria-valuenow")).toBe("32");
  });

  it("P1-05：按钮上按下指针不会被当成开始拖拽（单击只步进一次）", async () => {
    const { client } = dockClient({ "ses-1": sessionView("ses-1", "本任务终端", "task-1") });
    const view = render(
      <TerminalDock client={client} taskId="task-1" sessionId="ses-1">
        <p>主内容</p>
      </TerminalDock>,
    );
    await waitFor(() => expect(view.getByText("本任务终端")).toBeTruthy());
    fireEvent.click(view.getByRole("button", { name: /右侧分屏/ }));
    sizeWrapper(view.container, 1000, 800);
    const right = view.getByRole("separator", { name: "调整终端宽度" });
    const wider = within(right).getByRole("button", { name: "放宽终端宽度（分隔条左移）" });
    const before = right.getAttribute("aria-valuenow");

    pointer(wider, "pointerdown", { clientX: 500 });
    pointer(window, "pointermove", { clientX: 100 });
    expect(right.getAttribute("aria-valuenow")).toBe(before);
    pointer(window, "pointerup", { clientX: 100 });
    expect(right.getAttribute("aria-valuenow")).toBe(before);
  });

  it("P1-06：折叠态顶条常驻四格状态与待处理阻塞徽标（单会话也显示），终端不卸载", async () => {
    const { client } = dockClient({ "ses-1": sessionView("ses-1", "本任务终端", "task-1", 2) });
    const { container } = render(
      <TerminalDock client={client} taskId="task-1" sessionId="ses-1">
        <p>主内容</p>
      </TerminalDock>,
    );
    await waitFor(() => expect(screen.getByText("本任务终端")).toBeTruthy());
    const modeGroup = screen.getByRole("group", { name: "终端停靠位置" });
    const createdBefore = xtermSpy.created;

    fireEvent.click(within(modeGroup).getByRole("button", { name: "折叠终端" }));
    const dock = screen.getByRole("complementary", { name: "常驻终端停靠栏" });

    // 四格事实条：连接 / 进程 / Agent / 交付四类都在，不因折叠而消失。
    const strip = within(dock).getByRole("group", { name: "四类状态" });
    expect(strip.textContent).toContain("连接 在线");
    expect(strip.textContent).toContain("进程 运行中");
    expect(strip.textContent).toContain("Agent 空闲");
    expect(strip.textContent).toContain("交付 无");

    // 待处理阻塞徽标（单会话也显示）带 danger 语义。
    const badge = within(dock).getByText("待处理阻塞 2");
    expect(badge.className).toContain("badge--danger");

    // 状态详情整块仍在 DOM 里（不卸载），只是折叠时收起；终端也没有被重挂。
    expect((container.querySelector(".terminal-dock__status") as HTMLElement).style.display).toBe("none");
    expect(screen.getByLabelText("终端")).toBeTruthy();
    expect(xtermSpy.created).toBe(createdBefore);
  });

  it("P1-06：专注全屏下状态默认收起，可由顶条「显示状态 / 隐藏状态」呼出再收起", async () => {
    const { client } = dockClient({ "ses-1": sessionView("ses-1", "本任务终端", "task-1") });
    const { container } = render(
      <TerminalDock client={client} taskId="task-1" sessionId="ses-1">
        <p>主内容</p>
      </TerminalDock>,
    );
    await waitFor(() => expect(screen.getByText("本任务终端")).toBeTruthy());
    const modeGroup = screen.getByRole("group", { name: "终端停靠位置" });
    const status = () => container.querySelector(".terminal-dock__status") as HTMLElement;

    fireEvent.click(within(modeGroup).getByRole("button", { name: "专注全屏" }));
    expect(status().style.display).toBe("none");
    const toggle = within(modeGroup).getByRole("button", { name: "显示状态" });
    expect(toggle.getAttribute("aria-expanded")).toBe("false");

    fireEvent.click(toggle);
    expect(status().style.display).toBe("flex");
    expect(within(modeGroup).getByRole("button", { name: "隐藏状态" }).getAttribute("aria-expanded")).toBe("true");
    // 呼出后状态详情真的能看到。
    expect(within(status()).getByText("状态历史")).toBeTruthy();

    fireEvent.click(within(modeGroup).getByRole("button", { name: "隐藏状态" }));
    expect(status().style.display).toBe("none");

    // 呼出后再退出专注：离开后状态面板照常显示，再进专注仍默认收起。
    fireEvent.click(within(modeGroup).getByRole("button", { name: "显示状态" }));
    fireEvent.click(screen.getByRole("button", { name: "退出停靠全屏" }));
    expect(status().style.display).toBe("flex");
    fireEvent.click(within(modeGroup).getByRole("button", { name: "专注全屏" }));
    expect(status().style.display).toBe("none");
  });
});
