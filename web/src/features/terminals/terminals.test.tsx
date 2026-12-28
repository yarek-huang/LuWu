// 终端页（#55）：会话清单整行点击 / 键盘切换、绑定关系芯片与跨对象节点速览。
//
// 左列会话清单整行可点、可 ArrowUp/ArrowDown 切换，右侧挂只读终端面板；
// 绑定会话在详情头部展示任务与节点芯片（点节点芯片滑出节点速览抽屉，
// 可就地发起观测检查），行内「打开任务」把 task_id 与 session_id 交给上层；
// 未绑定会话明确标「未绑定任务」且没有「打开任务」按钮。
// xterm 需要 canvas，jsdom 里没有，与 nav.test.tsx 一样用替身。

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { CapabilityView, LuWuClient, NodeView, TerminalSessionView } from "../../api/client";
import { TerminalsPage } from "./TerminalsPage";

vi.mock("@xterm/xterm", () => ({
  Terminal: class {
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
    fit(): void {}
  },
}));
vi.mock("@xterm/xterm/css/xterm.css", () => ({}));

const facts = {
  connection: { status: "online", stale: false },
  process: { status: "running", stale: false },
  agent: { status: "blocked", stale: false },
  delivery: { status: "none", stale: false },
};

const boundSession = (over: Partial<TerminalSessionView> = {}): TerminalSessionView => ({
  session_id: "ses-t1",
  display_name: "值班终端",
  node_label: "本机",
  node_trusted: true,
  isolated: false,
  interactive: true,
  cols: 120,
  rows: 32,
  facts,
  control: { writable: false, control_epoch: 0 },
  pending_blocks: 0,
  binding: {
    session_id: "ses-t1",
    run_id: "run-1",
    assignment_id: "asg-1",
    task_id: "task-9",
    node_id: "node-1",
    process_address: "p1",
    bound_at: 1,
  },
  ...over,
});

const unboundSession = (over: Partial<TerminalSessionView> = {}): TerminalSessionView => ({
  session_id: "ses-t2",
  display_name: "备用终端",
  node_label: "本机",
  node_trusted: true,
  isolated: false,
  interactive: true,
  cols: 120,
  rows: 32,
  facts,
  control: { writable: false, control_epoch: 0 },
  pending_blocks: 0,
  ...over,
});

const node: NodeView = {
  id: "node-1",
  workspace_id: "ws-1",
  display_name: "本机",
  identity_state: "unverified",
  os: "linux",
  allowed_root: "/srv/luwu",
  revision: 1,
  created_at: 1,
  updated_at: 1,
  endpoints: [{ id: "ep-1", connection_ref: "unix:///run/luwu.sock", state: "pending", revision: 1 }],
};

const capability: CapabilityView = {
  id: "cap-1",
  node_id: "node-1",
  source: "node_observed",
  trusted: true,
  connection_ref: "unix:///run/luwu.sock",
  connection_epoch: "epoch-1",
  generation: 3,
  version: "0.4.0",
  decision: "available",
  result: "ok",
  schema_matches: true,
  missing: [],
  degradations: [],
  tools: [{ name: "codex", version: "1.2", available: true }],
  observed_at: 1,
  recorded_at: 1,
};

function makeClient(overrides: Partial<Record<string, unknown>> = {}) {
  const client = {
    listTerminalSessions: vi.fn(async () => [boundSession(), unboundSession()]),
    // 票据请求挂起：只读终端面板停在「正在连接终端……」，证明面板已按会话挂载。
    terminalTicket: vi.fn(() => new Promise(() => undefined)),
    getTerminalSession: vi.fn(async (sessionId: string) =>
      sessionId === "ses-t1" ? boundSession() : unboundSession(),
    ),
    getFacts: vi.fn(async () => ({ facts, history: [] })),
    takeControl: vi.fn(),
    releaseControl: vi.fn(),
    listNodes: vi.fn(async () => [node]),
    listNodeCapabilities: vi.fn(async () => [capability]),
    nodeCheck: vi.fn(async () => ({
      check: capability,
      trusted: true,
      identity_state: "confirmed",
    })),
    ...overrides,
  } as unknown as LuWuClient;
  return client as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("终端页", () => {
  it("会话列表整行点击选中右侧挂载只读终端，ArrowDown / ArrowUp 切换会话", async () => {
    const client = makeClient();
    render(<TerminalsPage client={client} />);
    await waitFor(() => expect(screen.getByText("值班终端")).toBeTruthy());

    const rows = within(screen.getByLabelText("终端会话")).getAllByRole("listitem");
    expect(rows[0]!.getAttribute("data-selectable-row")).toBe("true");
    expect(rows[0]!.className).toContain("row--selectable");
    expect(rows[0]!.getAttribute("tabIndex")).toBe("0");
    expect(screen.getByText("选一个终端查看")).toBeTruthy();

    // 点整行标题区域就选中，右侧挂载只读终端面板。
    fireEvent.click(within(rows[0]!).getByText("值班终端"));
    await waitFor(() => expect(screen.getByRole("heading", { name: "值班终端" })).toBeTruthy());
    expect(rows[0]!.className).toContain("row--selected");
    await waitFor(() => expect(client.terminalTicket).toHaveBeenCalledWith("ses-t1", expect.any(AbortSignal)));
    expect(screen.getByText("只读")).toBeTruthy();
    expect(screen.getByText("正在连接终端……")).toBeTruthy();

    // 键盘：ArrowDown 切到下一个会话，右侧终端跟着换。
    rows[0]!.focus();
    fireEvent.keyDown(rows[0]!, { key: "ArrowDown" });
    await waitFor(() => expect(screen.getByRole("heading", { name: "备用终端" })).toBeTruthy());
    expect(document.activeElement).toBe(rows[1]);
    expect(rows[1]!.className).toContain("row--selected");
    expect(rows[0]!.className).not.toContain("row--selected");
    await waitFor(() => expect(client.terminalTicket).toHaveBeenCalledWith("ses-t2", expect.any(AbortSignal)));

    fireEvent.keyDown(rows[1]!, { key: "ArrowUp" });
    await waitFor(() => expect(screen.getByRole("heading", { name: "值班终端" })).toBeTruthy());
    expect(document.activeElement).toBe(rows[0]);

    // 行内「查看终端」按钮仍然可用，不会额外触发整行选中。
    fireEvent.click(within(rows[1]!).getByRole("button", { name: "查看终端" }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "备用终端" })).toBeTruthy());
  });

  it("绑定会话展示任务与节点芯片，点节点芯片滑出节点速览；打开任务带上 task_id 与 session_id", async () => {
    const onOpenTask = vi.fn();
    const client = makeClient();
    const { container } = render(<TerminalsPage client={client} onOpenTask={onOpenTask} />);
    await waitFor(() => expect(screen.getByText("值班终端")).toBeTruthy());

    const rows = within(screen.getByLabelText("终端会话")).getAllByRole("listitem");
    // 绑定会话行有「打开任务」；未绑定会话行没有。
    expect(within(rows[0]!).getByRole("button", { name: /打开任务/ })).toBeTruthy();
    expect(within(rows[1]!).queryByRole("button", { name: /打开任务/ })).toBeNull();
    expect(within(rows[1]!).getByText("未绑定任务")).toBeTruthy();
    expect(within(rows[0]!).queryByText("未绑定任务")).toBeNull();

    // 选中绑定会话：详情头部展示任务与节点芯片。
    fireEvent.click(within(rows[0]!).getByText("值班终端"));
    const detail = container.querySelector(".master-detail__detail") as HTMLElement;
    await waitFor(() => expect(within(detail).getByRole("heading", { name: "值班终端" })).toBeTruthy());
    expect(within(detail).getByText("任务")).toBeTruthy();
    expect(within(detail).getByText("task-9")).toBeTruthy();
    expect(within(detail).getByRole("button", { name: "复制 task-9 ID" })).toBeTruthy();
    expect(within(detail).getByRole("button", { name: "复制 本机 ID" })).toBeTruthy();
    expect(within(detail).queryByText("未绑定任务")).toBeNull();

    // 点节点芯片：滑出节点速览抽屉，就地看能力快照并发起观测检查。
    const nodeChip = within(detail)
      .getAllByRole("button", { name: /节点.*本机/ })
      .find((button) => button.className.includes("entity-chip"))!;
    fireEvent.click(nodeChip);
    const drawer = await screen.findByRole("dialog", { name: "节点速览" });
    await waitFor(() => expect(within(drawer).getByText("本机")).toBeTruthy());
    expect(client.listNodeCapabilities).toHaveBeenCalledWith("node-1");
    await waitFor(() => expect(within(drawer).getByText("cap-1")).toBeTruthy());

    fireEvent.click(within(drawer).getByRole("button", { name: "发起观测检查" }));
    await waitFor(() => expect(client.nodeCheck).toHaveBeenCalledWith("node-1", { mode: "probe" }));
    await waitFor(() => expect(within(drawer).getByText(/已发起观测检查/)).toBeTruthy());

    fireEvent.click(within(drawer).getByRole("button", { name: "关闭" }));
    expect(screen.queryByRole("dialog", { name: "节点速览" })).toBeNull();

    // 行内「打开任务」把任务号与会话号一起交给上层。
    fireEvent.click(within(rows[0]!).getByRole("button", { name: /打开任务/ }));
    expect(onOpenTask).toHaveBeenCalledTimes(1);
    expect(onOpenTask).toHaveBeenCalledWith("task-9", "ses-t1");
  });

  it("未绑定会话明确标「未绑定任务」，详情里没有任务芯片也没有「打开任务」", async () => {
    const onOpenTask = vi.fn();
    const client = makeClient();
    const { container } = render(<TerminalsPage client={client} onOpenTask={onOpenTask} />);
    await waitFor(() => expect(screen.getByText("备用终端")).toBeTruthy());

    const rows = within(screen.getByLabelText("终端会话")).getAllByRole("listitem");
    fireEvent.click(within(rows[1]!).getByText("备用终端"));
    const detail = container.querySelector(".master-detail__detail") as HTMLElement;
    await waitFor(() => expect(within(detail).getByRole("heading", { name: "备用终端" })).toBeTruthy());

    expect(within(detail).getByText("未绑定任务")).toBeTruthy();
    expect(within(detail).queryByRole("button", { name: /打开任务/ })).toBeNull();
    // 未绑定会话不展示任务芯片（没有可跳转的任务号）。
    expect(within(detail).queryByText(/task-/)).toBeNull();
    // 会话号仍可一键复制。
    expect(within(detail).getByRole("button", { name: "复制会话 ID" })).toBeTruthy();
    expect(within(rows[1]!).getByRole("button", { name: "复制会话 ID" })).toBeTruthy();
    expect(onOpenTask).not.toHaveBeenCalled();
  });

  it("会话号可一键复制，复制的是完整 session_id", async () => {
    const writeText = vi.fn(async () => undefined);
    const original = Object.getOwnPropertyDescriptor(navigator, "clipboard");
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    try {
      const client = makeClient();
      render(<TerminalsPage client={client} />);
      await waitFor(() => expect(screen.getByText("值班终端")).toBeTruthy());
      const rows = within(screen.getByLabelText("终端会话")).getAllByRole("listitem");
      fireEvent.click(within(rows[0]!).getByRole("button", { name: "复制会话 ID" }));
      expect(writeText).toHaveBeenLastCalledWith("ses-t1");
      // 复制按钮不冒泡成「选中这一行」。
      expect(screen.getByText("选一个终端查看")).toBeTruthy();
    } finally {
      if (original) Object.defineProperty(navigator, "clipboard", original);
      else delete (navigator as unknown as { clipboard?: unknown }).clipboard;
    }
  });

  it("没有终端会话时给出交代而不是空白", async () => {
    const client = makeClient({ listTerminalSessions: vi.fn(async () => []) });
    render(<TerminalsPage client={client} />);
    await waitFor(() => expect(screen.getByText("还没有终端会话")).toBeTruthy());
  });
});
