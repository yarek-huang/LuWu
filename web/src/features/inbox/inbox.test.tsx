// 收件箱现场终端快处（#53）用例：
//   * 整行可点 / 「就地处理」在右侧展开快处面板，面板里挂着真实终端面板；
//   * 未绑定任务的终端同样能就地看，但「定位终端」仍然不可点、绝不拿会话 id 当任务 id；
//   * 键盘 ArrowDown / ArrowUp 在阻塞行之间切换时，快处面板跟着换终端；
//   * 快处栏解除后自动推进到下一条，最后一条解除完收起面板回到空态；
//   * 任务过滤下拉读出可读任务标题，option.value 仍是真实 task_id。

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type { FactView, FactsView, InboxItem, LuWuClient } from "../../api/client";
import { InboxPage } from "./InboxPage";

// xterm 需要 canvas 与布局，jsdom 里没有：与 pages.test.tsx 相同的替身。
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

const fact = (status: string, extra: Partial<FactView> = {}): FactView => ({
  status,
  source: "node_observed",
  stale: false,
  ...extra,
});

const facts: FactsView = {
  connection: fact("online"),
  process: fact("running"),
  agent: fact("blocked", { reason: "permission", source: "program_report" }),
  delivery: fact("none", { source: "human" }),
};

function inboxItem(blockID: string, taskID?: string, overrides: Partial<InboxItem["block"]> = {}): InboxItem {
  return {
    block: {
      block_id: blockID,
      session_id: "ses-" + blockID,
      kind: "agent_permission",
      occurrence: "occ-" + blockID,
      detail: "等待权限确认 " + blockID,
      state: "open",
      occurrence_no: 1,
      opened_at: Date.UTC(2026, 2, 1, 12, 0, 0),
      pending: true,
      ...overrides,
    },
    session: {
      session_id: "ses-" + blockID,
      display_name: "终端 " + blockID,
      node_label: "本机",
      facts,
      control: { writable: false, control_epoch: 0 },
      node_trusted: true,
      isolated: false,
      ...(taskID
        ? { task_id: taskID, run_id: "run-" + blockID, assignment_id: "asg-" + blockID }
        : {}),
    },
  };
}

/**
 * inboxClient 建一个会真的「解除后消失」的收件箱替身：resolveBlock 把那条从列表里
 * 拿掉，下一次 inbox() 就返回剩下的；terminalTicket 永远挂着，不碰真实 WebSocket。
 */
function inboxClient(initial: InboxItem[]) {
  const store = { items: [...initial] };
  const inbox = vi.fn(async () => ({ items: [...store.items], cursor: 3 }));
  const resolveBlock = vi.fn(async (sessionId: string, blockId: string, reason: string) => {
    const found = store.items.find((item) => item.block.block_id === blockId);
    store.items = store.items.filter((item) => item.block.block_id !== blockId);
    return {
      block: {
        ...(found?.block ?? {
          block_id: blockId,
          session_id: sessionId,
          kind: "agent_permission",
          occurrence: "occ",
          state: "resolved" as const,
          occurrence_no: 1,
          opened_at: 0,
          pending: false,
        }),
        state: "resolved" as const,
        resolved_by: reason,
        pending: false,
      },
    };
  });
  const markBlockRead = vi.fn(async (_sessionId: string, blockId: string) => {
    const found = store.items.find((item) => item.block.block_id === blockId);
    if (!found) throw new Error("没有这条阻塞：" + blockId);
    return { block: { ...found.block, state: "read" as const }, still_pending: true };
  });
  // 取票请求永远挂着：只验证面板按哪个 session_id 去取票，不碰真实 WebSocket。
  const terminalTicket = vi.fn((_sessionId: string, _signal?: AbortSignal) =>
    new Promise<never>(() => undefined),
  );
  const eventsAfter = vi.fn(async (after: number) => ({ kinds: [], cursor: after }));
  const client = {
    inbox,
    eventsAfter,
    resolveBlock,
    markBlockRead,
    terminalTicket,
  } as unknown as LuWuClient;
  return { client, store, inbox, resolveBlock, markBlockRead, terminalTicket, eventsAfter };
}

/** withClipboard 临时挂一个剪贴板替身，结束后原样还原。 */
async function withClipboard<T>(value: unknown, run: () => Promise<T>): Promise<T> {
  const original = Object.getOwnPropertyDescriptor(navigator, "clipboard");
  Object.defineProperty(navigator, "clipboard", { value, configurable: true });
  try {
    return await run();
  } finally {
    if (original) Object.defineProperty(navigator, "clipboard", original);
    else delete (navigator as unknown as { clipboard?: unknown }).clipboard;
  }
}

function panel(): HTMLElement {
  return screen.getByRole("complementary", { name: "现场终端快处" });
}

/** firstTriageButton 取列表里第一条的「就地处理」按钮。 */
function firstTriageButton(): HTMLElement {
  const button = screen.getAllByRole("button", { name: "就地处理" })[0];
  if (!button) throw new Error("没有找到「就地处理」按钮");
  return button;
}

/** optionAt 取下拉里第 index 个 option（取不到就让测试直接失败）。 */
function optionAt(select: HTMLSelectElement, index: number): HTMLOptionElement {
  const option = select.options.item(index);
  if (!option) throw new Error(`下拉里没有第 ${index} 个选项`);
  return option;
}

describe("收件箱现场终端快处面板", () => {
  it("点「就地处理」或整行都能打开右侧面板，并在面板里挂载该会话的终端与四类状态", async () => {
    const item = inboxItem("blk-a", "task-9");
    const { client, terminalTicket } = inboxClient([item]);

    const { container } = render(<InboxPage client={client} />);
    await waitFor(() => expect(screen.getByText("agent_permission")).toBeTruthy());
    // 初始不自动展开右侧面板。
    expect(screen.queryByRole("complementary", { name: "现场终端快处" })).toBeNull();

    // 「就地处理」按钮打开快处面板。
    const openBtn = screen.getByRole("button", { name: "就地处理" });
    expect(openBtn.getAttribute("aria-pressed")).toBe("false");
    fireEvent.click(openBtn);
    await waitFor(() => expect(panel()).toBeTruthy());
    expect(openBtn.getAttribute("aria-pressed")).toBe("true");
    expect(container.querySelector(".triage-layout")).toBeTruthy();

    const aside = panel();
    // 头部：阻塞类型、会话名、会话芯片与任务芯片。
    expect(within(aside).getByText("agent_permission")).toBeTruthy();
    expect(within(aside).getAllByText(/终端 blk-a/).length).toBeGreaterThan(0);
    expect(within(aside).getByTitle("会话 · ses-blk-a")).toBeTruthy();
    expect(within(aside).getByTitle("任务 · task-9")).toBeTruthy();
    // 四类状态在面板里完整展示。
    expect(within(aside).getByText("连接")).toBeTruthy();
    expect(within(aside).getByText("进程")).toBeTruthy();
    expect(within(aside).getByText("Agent")).toBeTruthy();
    expect(within(aside).getByText("交付")).toBeTruthy();
    // 终端面板真的挂上了：按这个会话去取票。
    expect(within(aside).getByRole("button", { name: "接管输入" })).toBeTruthy();
    await waitFor(() => expect(terminalTicket).toHaveBeenCalled());
    expect(terminalTicket.mock.calls[0]?.[0]).toBe("ses-blk-a");

    // 再点一次「就地处理」收起面板。
    fireEvent.click(openBtn);
    await waitFor(() =>
      expect(screen.queryByRole("complementary", { name: "现场终端快处" })).toBeNull(),
    );

    // 点整行同样打开。
    const row = container.querySelector('[data-selectable-row="true"]') as HTMLElement;
    fireEvent.click(row);
    await waitFor(() => expect(panel()).toBeTruthy());
    expect(row.className).toContain("row--selected");
    expect(row.className).toContain("row--selectable");

    // 「关闭快处面板」收起。
    fireEvent.click(within(panel()).getByRole("button", { name: "关闭快处面板" }));
    await waitFor(() =>
      expect(screen.queryByRole("complementary", { name: "现场终端快处" })).toBeNull(),
    );
  });

  it("未绑定任务的终端也能就地看终端，但「定位终端」仍不可点，绝不调用 onLocate", async () => {
    const item = inboxItem("blk-b");
    const { client, terminalTicket } = inboxClient([item]);
    const onLocate = vi.fn();

    render(<InboxPage client={client} onLocate={onLocate} />);
    await waitFor(() => expect(screen.getByText("agent_permission")).toBeTruthy());

    const locate = screen.getByRole("button", { name: "定位终端" }) as HTMLButtonElement;
    expect(locate.disabled).toBe(true);
    expect(locate.title).toBe("该终端尚未绑定到执行，没有可跳转的任务");

    fireEvent.click(screen.getByRole("button", { name: "就地处理" }));
    await waitFor(() => expect(panel()).toBeTruthy());

    const aside = panel();
    expect(within(aside).getByText("未绑定任务（仍可就地查看终端）")).toBeTruthy();
    expect(within(aside).queryByRole("button", { name: "打开任务详情" })).toBeNull();
    // 终端照常挂载，按该会话取票。
    await waitFor(() => expect(terminalTicket).toHaveBeenCalled());
    expect(terminalTicket.mock.calls[0]?.[0]).toBe("ses-blk-b");

    // 行内「定位终端」依旧不可点，点了也不会拿会话 id 当任务 id 去跳。
    expect(locate.disabled).toBe(true);
    fireEvent.click(locate);
    expect(onLocate).not.toHaveBeenCalled();
  });

  it("已绑定任务的终端在面板里能打开任务详情，用的是真实 task_id", async () => {
    const item = inboxItem("blk-a", "task-9");
    const { client } = inboxClient([item]);
    const onLocate = vi.fn();

    render(<InboxPage client={client} onLocate={onLocate} />);
    await waitFor(() => expect(screen.getByText("agent_permission")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "就地处理" }));
    await waitFor(() => expect(panel()).toBeTruthy());

    fireEvent.click(within(panel()).getByRole("button", { name: "打开任务详情" }));
    expect(onLocate).toHaveBeenCalledWith("task-9", "ses-blk-a");
    expect(onLocate).not.toHaveBeenCalledWith("ses-blk-a", "ses-blk-a");
  });

  it("键盘 ArrowDown / ArrowUp 在阻塞行之间切换时，右侧快处面板同步切到对应终端", async () => {
    const first = inboxItem("blk-1", "task-1");
    const second = inboxItem("blk-2", "task-2");
    const { client, terminalTicket } = inboxClient([first, second]);

    const { container } = render(<InboxPage client={client} />);
    await waitFor(() => expect(screen.getByText("终端 blk-1")).toBeTruthy());

    const found = Array.from(
      container.querySelectorAll<HTMLElement>('[data-selectable-row="true"]'),
    );
    expect(found.length).toBe(2);
    const [rowOne, rowTwo] = found as [HTMLElement, HTMLElement];

    // 从第一行按 ArrowDown：焦点与快处面板都落到第二行。
    rowOne.focus();
    fireEvent.keyDown(rowOne, { key: "ArrowDown" });
    await waitFor(() => expect(panel()).toBeTruthy());
    expect(within(panel()).getByTitle("会话 · ses-blk-2")).toBeTruthy();
    expect(rowTwo.className).toContain("row--selected");
    expect(document.activeElement).toBe(rowTwo);
    await waitFor(() =>
      expect(terminalTicket.mock.calls.some((call) => call[0] === "ses-blk-2")).toBe(true),
    );

    // ArrowUp 回到第一行，面板跟着换回第一个终端。
    fireEvent.keyDown(rowTwo, { key: "ArrowUp" });
    await waitFor(() => expect(within(panel()).getByTitle("会话 · ses-blk-1")).toBeTruthy());
    expect(rowOne.className).toContain("row--selected");
    await waitFor(() =>
      expect(terminalTicket.mock.calls.some((call) => call[0] === "ses-blk-1")).toBe(true),
    );

    // Enter 选中当前行；Space 也一样。
    fireEvent.keyDown(rowTwo, { key: "Enter" });
    await waitFor(() => expect(within(panel()).getByTitle("会话 · ses-blk-2")).toBeTruthy());
  });

  it("快处栏选芯片后解除：调用 resolveBlock 与 onBlocksChanged，自动推进到下一条；最后一条解除后面板收起回到空态", async () => {
    const first = inboxItem("blk-1", "task-1");
    const second = inboxItem("blk-2", "task-2");
    const { client, resolveBlock, inbox } = inboxClient([first, second]);
    const onBlocksChanged = vi.fn();

    render(<InboxPage client={client} onBlocksChanged={onBlocksChanged} />);
    await waitFor(() => expect(screen.getByText("终端 blk-1")).toBeTruthy());

    fireEvent.click(firstTriageButton());
    await waitFor(() => expect(panel()).toBeTruthy());

    const aside = panel();
    const reason = within(aside).getByLabelText("快处解除原因") as HTMLInputElement;
    // 默认预填第一条快捷原因。
    expect(reason.value).toBe("已在终端里确认");
    expect(
      within(aside).getByRole("button", { name: "已在终端里确认" }).getAttribute("aria-pressed"),
    ).toBe("true");

    // 切换芯片同步填入输入框。
    fireEvent.click(within(aside).getByRole("button", { name: "已补充权限" }));
    expect(reason.value).toBe("已补充权限");
    expect(
      within(aside).getByRole("button", { name: "已补充权限" }).getAttribute("aria-pressed"),
    ).toBe("true");
    expect(resolveBlock).not.toHaveBeenCalled();

    // 清空原因时主按钮不可点。
    fireEvent.change(reason, { target: { value: "   " } });
    expect(
      (within(aside).getByRole("button", { name: "快处确认解除" }) as HTMLButtonElement).disabled,
    ).toBe(true);
    fireEvent.change(reason, { target: { value: "已补充权限" } });

    const inboxCallsBefore = inbox.mock.calls.length;
    fireEvent.click(within(aside).getByRole("button", { name: "快处确认解除" }));

    await waitFor(() =>
      expect(resolveBlock).toHaveBeenCalledWith("ses-blk-1", "blk-1", "已补充权限"),
    );
    await waitFor(() => expect(onBlocksChanged).toHaveBeenCalledTimes(1));
    // 解除后刷新了列表。
    await waitFor(() => expect(inbox.mock.calls.length).toBeGreaterThan(inboxCallsBefore));

    // 自动推进到剩下的那一条：面板换成第二个终端，输入框回到默认原因。
    await waitFor(() => expect(within(panel()).getByTitle("会话 · ses-blk-2")).toBeTruthy());
    expect(
      (within(panel()).getByLabelText("快处解除原因") as HTMLInputElement).value,
    ).toBe("已在终端里确认");
    // 被解除的那一行已经移出列表。
    expect(screen.queryByText("终端 blk-1")).toBeNull();

    // 最后一条：原地确认解除后列表已空，面板收起并显示空态。
    fireEvent.click(within(panel()).getByRole("button", { name: "快处确认解除" }));
    await waitFor(() => expect(resolveBlock).toHaveBeenCalledWith("ses-blk-2", "blk-2", "已在终端里确认"));
    await waitFor(() => expect(onBlocksChanged).toHaveBeenCalledTimes(2));
    await waitFor(() =>
      expect(screen.queryByRole("complementary", { name: "现场终端快处" })).toBeNull(),
    );
    expect(screen.getByText("没有待处理的阻塞")).toBeTruthy();
    expect(resolveBlock).toHaveBeenCalledTimes(2);
  });

  it("快处栏解除失败时在面板里报错、保留已填原因，不误推进", async () => {
    const first = inboxItem("blk-1", "task-1");
    const second = inboxItem("blk-2", "task-2");
    const { client, resolveBlock } = inboxClient([first, second]);
    resolveBlock.mockRejectedValueOnce(
      Object.assign(new Error("unavailable"), {
        error: { code: "INTERNAL", message: "服务端暂时不可用" },
      }),
    );

    render(<InboxPage client={client} />);
    await waitFor(() => expect(screen.getByText("终端 blk-1")).toBeTruthy());
    fireEvent.click(firstTriageButton());
    await waitFor(() => expect(panel()).toBeTruthy());

    const aside = panel();
    fireEvent.change(within(aside).getByLabelText("快处解除原因"), {
      target: { value: "人工处理完毕" },
    });
    fireEvent.click(within(aside).getByRole("button", { name: "快处确认解除" }));

    await waitFor(() =>
      expect(within(panel()).getByRole("alert").textContent).toContain("服务端暂时不可用（INTERNAL）"),
    );
    // 还在第一条上，原因没被清掉。
    expect(within(panel()).getByTitle("会话 · ses-blk-1")).toBeTruthy();
    expect(
      (within(panel()).getByLabelText("快处解除原因") as HTMLInputElement).value,
    ).toBe("人工处理完毕");
  });

  it("面板里未读的阻塞可以就地标记已读", async () => {
    const item = inboxItem("blk-1", "task-1");
    const { client, markBlockRead } = inboxClient([item]);

    render(<InboxPage client={client} />);
    await waitFor(() => expect(screen.getByText("agent_permission")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "就地处理" }));
    await waitFor(() => expect(panel()).toBeTruthy());

    const readBtn = within(panel()).getByRole("button", { name: "标记已读" });
    fireEvent.click(readBtn);
    await waitFor(() => expect(markBlockRead).toHaveBeenCalledWith("ses-blk-1", "blk-1"));
  });
});

describe("收件箱任务过滤下拉的可读标题", () => {
  it("有 getTask 时选项展示任务标题，option.value 仍是真实 task_id", async () => {
    const bound = inboxItem("blk-a", "task-9");
    const unbound = inboxItem("blk-b");
    const { client } = inboxClient([bound, unbound]);
    const getTask = vi.fn(async (taskId: string) => ({
      id: taskId,
      project_id: "proj-1",
      title: "跨模块任务",
      goal: "",
      state: "draft",
      revision: 1,
      acceptance_items: [],
      assignments: [],
    }));
    (client as unknown as { getTask: unknown }).getTask = getTask;

    render(<InboxPage client={client} />);
    await waitFor(() => expect(screen.getByText("终端 blk-a")).toBeTruthy());

    const select = screen.getByLabelText("只看任务") as HTMLSelectElement;
    await waitFor(() => expect(optionAt(select, 1).textContent).toBe("跨模块任务 · task-9"));
    expect(optionAt(select, 1).value).toBe("task-9");
    expect(Array.from(select.options).map((option) => option.value)).toEqual(["", "task-9"]);
    expect(getTask).toHaveBeenCalledWith("task-9");
    expect(getTask).not.toHaveBeenCalledWith("ses-blk-a");

    // 标题补上之后过滤仍按真实 task_id 生效。
    fireEvent.change(select, { target: { value: "task-9" } });
    await waitFor(() => expect(screen.queryByText("终端 blk-b")).toBeNull());
    expect(screen.getByText("终端 blk-a")).toBeTruthy();
  });

  it("getTask 失败或不存在时退回只显示任务 ID，不影响过滤", async () => {
    const bound = inboxItem("blk-a", "task-9");
    const { client } = inboxClient([bound]);
    const getTask = vi.fn(async () => {
      throw new Error("not found");
    });
    (client as unknown as { getTask: unknown }).getTask = getTask;

    render(<InboxPage client={client} />);
    await waitFor(() => expect(screen.getByText("终端 blk-a")).toBeTruthy());
    const select = screen.getByLabelText("只看任务") as HTMLSelectElement;
    await waitFor(() => expect(getTask).toHaveBeenCalled());
    expect(optionAt(select, 1).textContent).toBe("task-9");
    expect(optionAt(select, 1).value).toBe("task-9");
  });

  it("只看任务下拉旁的 ⓘ 展开说明，select 的可访问名与过滤行为不变", async () => {
    const bound = inboxItem("blk-a", "task-9");
    const unbound = inboxItem("blk-b");
    const { client } = inboxClient([bound, unbound]);

    render(<InboxPage client={client} />);
    await waitFor(() => expect(screen.getByText("终端 blk-a")).toBeTruthy());
    const select = screen.getByLabelText("只看任务") as HTMLSelectElement;
    expect(select.tagName).toBe("SELECT");

    const trigger = screen.getByRole("button", { name: "只看任务填写说明" });
    fireEvent.click(trigger);
    const popover = screen.getByRole("region", { name: "只看任务填写说明" });
    expect(within(popover).getByText(/未绑定任务的终端/)).toBeTruthy();

    // 再点 ⓘ 收起浮层，下拉仍能按任务过滤。
    fireEvent.click(trigger);
    expect(screen.queryByRole("region", { name: "只看任务填写说明" })).toBeNull();
    fireEvent.change(select, { target: { value: "task-9" } });
    await waitFor(() => expect(screen.queryByText("终端 blk-b")).toBeNull());
    expect(screen.getByText("终端 blk-a")).toBeTruthy();
  });
});

describe("收件箱快处解除原因的填写说明", () => {
  it("快处解除原因的 ⓘ 说明已读与解除的区别，示例可复制且不改输入框内容", async () => {
    const writeText = vi.fn(async () => undefined);
    const item = inboxItem("blk-1", "task-1");
    const { client } = inboxClient([item]);

    await withClipboard({ writeText }, async () => {
      render(<InboxPage client={client} />);
      await waitFor(() => expect(screen.getByText("agent_permission")).toBeTruthy());
      fireEvent.click(screen.getByRole("button", { name: "就地处理" }));
      await waitFor(() => expect(panel()).toBeTruthy());

      const aside = panel();
      const input = within(aside).getByLabelText("快处解除原因") as HTMLInputElement;
      expect(input.value).toBe("已在终端里确认");

      fireEvent.click(within(aside).getByRole("button", { name: "快处解除原因填写说明" }));
      const popover = screen.getByRole("region", { name: "快处解除原因填写说明" });
      expect(within(popover).getByText(/已读不会把阻塞移出待处理/)).toBeTruthy();
      expect(within(popover).getByText(/复发会记为新一次/)).toBeTruthy();
      expect(within(popover).getByText("已在终端里确认")).toBeTruthy();
      fireEvent.click(within(popover).getByRole("button", { name: /复制示例.*已在终端里确认/ }));
      expect(writeText).toHaveBeenLastCalledWith("已在终端里确认");

      // 浮层打开时输入框内容与可访问名都不受影响。
      expect(input.value).toBe("已在终端里确认");
      fireEvent.change(input, { target: { value: "人工确认解除" } });
      expect(input.value).toBe("人工确认解除");
    });
  });
});
