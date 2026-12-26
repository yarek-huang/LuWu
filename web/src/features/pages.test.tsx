import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type { FactView, FactsView, InboxItem, LuWuClient } from "../api/client";
import { InboxPage } from "./inbox/InboxPage";
import { TaskDetailPage } from "./tasks/TaskDetailPage";

// xterm 需要真实 canvas 与布局，jsdom 里没有：这里只验证页面把终端面板放进去
// 并把只读状态说清楚，渲染细节由协议与连接用例覆盖。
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

function inboxItem(overrides: Partial<InboxItem["block"]> = {}): InboxItem {
  return {
    block: {
      block_id: "blk-1",
      session_id: "ses-1",
      kind: "agent_permission",
      occurrence: "occ-1",
      detail: "等待权限确认",
      state: "open",
      occurrence_no: 1,
      opened_at: Date.UTC(2026, 2, 1, 12, 0, 0),
      pending: true,
      ...overrides,
    },
    session: {
      session_id: "ses-1",
      display_name: "中文任务终端",
      node_label: "本机",
      facts,
      control: { writable: false, control_epoch: 0 },
      node_trusted: true,
      isolated: false,
    },
  };
}

describe("收件箱", () => {
  it("列出待处理阻塞，四类状态都在，并说明已读不解除", async () => {
    const item = inboxItem();
    const client = {
      inbox: vi.fn(async () => ({ items: [item], cursor: 3 })),
      eventsAfter: vi.fn(async (after: number) => ({ kinds: [], cursor: after })),
      markBlockRead: vi.fn(async () => ({ block: { ...item.block, state: "read" as const }, still_pending: true })),
      resolveBlock: vi.fn(async () => ({ block: { ...item.block, state: "resolved" as const, pending: false } })),
    } as unknown as LuWuClient;

    render(<InboxPage client={client} />);

    await waitFor(() => expect(screen.getByText("agent_permission")).toBeTruthy());
    expect(screen.getByText("等待权限确认")).toBeTruthy();
    // 四类状态各自显示，等待人工不会被显示成「运行中」。
    expect(screen.getByText(/连接 在线/)).toBeTruthy();
    expect(screen.getByText(/进程 运行中/)).toBeTruthy();
    expect(screen.getByText(/Agent 等待人工/)).toBeTruthy();
    expect(screen.getByText(/交付 无/)).toBeTruthy();
    // 已读不解除：按钮文案与状态说明都如实。
    expect(screen.getByText("未读")).toBeTruthy();
    expect(screen.getByRole("button", { name: "标记已读" })).toBeTruthy();
    expect(screen.getByText(/只有确认它不再阻塞/)).toBeTruthy();
  });

  it("空的时候给出下一步，而不是一片空白", async () => {
    const client = {
      inbox: vi.fn(async () => ({ items: [], cursor: 0 })),
      eventsAfter: vi.fn(async (after: number) => ({ kinds: [], cursor: after })),
    } as unknown as LuWuClient;

    render(<InboxPage client={client} />);
    await waitFor(() => expect(screen.getByText("没有待处理的阻塞")).toBeTruthy());
    expect(screen.getByText(/复发会作为新的发生重新提醒/)).toBeTruthy();
  });

  it("复发显示为第几次发生", async () => {
    const item = inboxItem({ occurrence_no: 2, occurrence: "occ-2", state: "read" });
    const client = {
      inbox: vi.fn(async () => ({ items: [item], cursor: 9 })),
      eventsAfter: vi.fn(async (after: number) => ({ kinds: [], cursor: after })),
    } as unknown as LuWuClient;

    render(<InboxPage client={client} />);
    await waitFor(() => expect(screen.getByText("第 2 次发生")).toBeTruthy());
    expect(screen.getByText("已读，仍在待处理")).toBeTruthy();
  });
});

describe("任务详情", () => {
  const client = {
    getTask: vi.fn(async () => ({
      id: "task-1",
      project_id: "proj-1",
      title: "中文任务详情",
      goal: "把终端桥接成只读默认，需要时才可写。",
      state: "draft",
      revision: 2,
      acceptance_items: [
        { item_id: "item-1", stable_key: "k1", text: "旧输入权不得到达节点", required: true, verification_method: "automated" },
        { item_id: "item-2", stable_key: "k2", text: "已读不解除阻塞", required: false, verification_method: "manual" },
      ],
      assignments: [],
    })),
    getTerminalSession: vi.fn(async () => ({
      session_id: "ses-1",
      display_name: "中文任务终端",
      node_trusted: true,
      isolated: false,
      interactive: true,
      cols: 120,
      rows: 32,
      facts,
      control: { writable: false, control_epoch: 0 },
      // 真实绑定：任务详情只展示绑定到本任务的那个会话（0007）。
      binding: {
        session_id: "ses-1",
        run_id: "run-1",
        assignment_id: "asg-1",
        task_id: "task-1",
        node_id: "node-1",
        process_address: "t1",
        bound_at: 1,
      },
      pending_blocks: 1,
      blocks: [
        {
          block_id: "blk-1",
          session_id: "ses-1",
          kind: "agent_permission",
          occurrence: "occ-1",
          detail: "等待权限确认",
          state: "read" as const,
          occurrence_no: 1,
          opened_at: Date.UTC(2026, 2, 1, 12, 0, 0),
          pending: true,
        },
      ],
    })),
    getFacts: vi.fn(async () => ({
      facts,
      history: [
        {
          id: 1,
          kind: "process",
          status: "exited",
          reason: "exited",
          source: "node_observed",
          stale: false,
          observed_at: 1,
          recorded_at: Date.UTC(2026, 2, 1, 12, 1, 0),
        },
        {
          id: 2,
          kind: "process",
          status: "running",
          source: "node_observed",
          stale: false,
          observed_at: 1,
          recorded_at: Date.UTC(2026, 2, 1, 12, 2, 0),
          ignored_reason: "verified_end_is_final",
        },
      ],
    })),
    terminalTicket: vi.fn(async () => ({ ticket_id: "t1", kind: "terminal", expires_at: 0, path: "/api/v1/terminals/ws?session_id=ses-1" })),
    takeControl: vi.fn(),
    releaseControl: vi.fn(),
  } as unknown as LuWuClient;

  it("四类状态分行显示，交付不因进程结束而变成通过", async () => {
    render(<TaskDetailPage client={client} taskId="task-1" sessionId="ses-1" />);

    await waitFor(() => expect(screen.getByText("中文任务详情")).toBeTruthy());
    expect(screen.getByText("把终端桥接成只读默认，需要时才可写。")).toBeTruthy();
    expect(screen.getByText("旧输入权不得到达节点")).toBeTruthy();
    expect(screen.getByText(/必需 · 自动化测试/)).toBeTruthy();
    expect(screen.getByText(/可选 · 人工测试/)).toBeTruthy();

    // 四类状态分别成行；已核实的结束与交付结论互不代替。
    expect(screen.getByText("连接")).toBeTruthy();
    expect(screen.getByText("进程")).toBeTruthy();
    expect(screen.getByText("Agent")).toBeTruthy();
    expect(screen.getByText("交付")).toBeTruthy();
    expect(screen.queryByText(/交付 通过/)).toBeNull();
    expect(
      screen.getByText(/连接、进程、Agent 与交付分别记录：任何一项都不足以说明交付已通过/),
    ).toBeTruthy();
  });

  it("终端默认只读，接管按钮在拿到 epoch 前不可点", async () => {
    render(<TaskDetailPage client={client} taskId="task-1" sessionId="ses-1" />);
    await waitFor(() => expect(screen.getByText("只读")).toBeTruthy());
    const takeControl = screen.getByRole("button", { name: "接管输入" }) as HTMLButtonElement;
    expect(takeControl.disabled).toBe(true);
    // 界面明确说明重绘与日志的区别，不暗示无损日志。
    expect(screen.queryByText(/终端默认只读/)).toBeNull();
  });

  it("阻塞与状态历史分开，被拒绝的观测带原因留在历史里", async () => {
    render(<TaskDetailPage client={client} taskId="task-1" sessionId="ses-1" />);
    await waitFor(() => expect(screen.getByText("状态历史")).toBeTruthy());
    expect(screen.getByText(/已读，仍在待处理/)).toBeTruthy();
    expect(screen.getByText(/未采用：verified_end_is_final/)).toBeTruthy();
    expect(screen.queryByText(/已解除 0 条/)).toBeNull();
  });
});

describe("收件箱解除阻塞（不用 window.prompt）", () => {
  /** 把 window.prompt 换成会记录调用的替身；返回恢复函数。 */
  function blockPrompt(): { calls: ReturnType<typeof vi.fn>; restore: () => void } {
    const original = window.prompt;
    const calls = vi.fn(() => "不应调用");
    window.prompt = calls as unknown as typeof window.prompt;
    return {
      calls,
      restore: () => {
        window.prompt = original;
      },
    };
  }

  it("打开模态框即可用默认原因确认；快捷原因芯片会填入输入框", async () => {
    const item = inboxItem();
    const inbox = vi.fn(async () => ({ items: [item], cursor: 3 }));
    const resolveBlock = vi.fn(async () => ({
      block: { ...item.block, state: "resolved" as const, pending: false },
    }));
    const client = {
      inbox,
      eventsAfter: vi.fn(async (after: number) => ({ kinds: [], cursor: after })),
      resolveBlock,
    } as unknown as LuWuClient;
    const onPendingCount = vi.fn();
    const prompt = blockPrompt();
    try {
      render(<InboxPage client={client} onPendingCount={onPendingCount} />);
      await waitFor(() => expect(screen.getByText("agent_permission")).toBeTruthy());
      await waitFor(() => expect(onPendingCount).toHaveBeenCalledWith(1));

      fireEvent.click(screen.getByRole("button", { name: "解除阻塞" }));
      const dialog = screen.getByRole("dialog", { name: "解除阻塞" });
      const reason = within(dialog).getByLabelText("解除阻塞原因") as HTMLInputElement;
      expect(reason.value).toBe("已在终端里确认");
      expect(
        within(dialog).getByRole("button", { name: "已在终端里确认" }).getAttribute("aria-pressed"),
      ).toBe("true");

      fireEvent.click(within(dialog).getByRole("button", { name: "已补充权限" }));
      expect(reason.value).toBe("已补充权限");
      expect(
        within(dialog).getByRole("button", { name: "已补充权限" }).getAttribute("aria-pressed"),
      ).toBe("true");
      expect(resolveBlock).not.toHaveBeenCalled();

      fireEvent.click(within(dialog).getByRole("button", { name: "确认解除" }));
      await waitFor(() => expect(resolveBlock).toHaveBeenCalledWith("ses-1", "blk-1", "已补充权限"));
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      expect(prompt.calls).not.toHaveBeenCalled();
    } finally {
      prompt.restore();
    }
  });

  it("原因清空后确认按钮不可点；取消关闭且不调用 resolveBlock", async () => {
    const item = inboxItem();
    const resolveBlock = vi.fn();
    const client = {
      inbox: vi.fn(async () => ({ items: [item], cursor: 3 })),
      eventsAfter: vi.fn(async (after: number) => ({ kinds: [], cursor: after })),
      resolveBlock,
    } as unknown as LuWuClient;
    const prompt = blockPrompt();
    try {
      render(<InboxPage client={client} />);
      await waitFor(() => expect(screen.getByText("agent_permission")).toBeTruthy());

      fireEvent.click(screen.getByRole("button", { name: "解除阻塞" }));
      const dialog = screen.getByRole("dialog", { name: "解除阻塞" });
      const reason = within(dialog).getByLabelText("解除阻塞原因") as HTMLInputElement;
      fireEvent.change(reason, { target: { value: "   " } });
      expect((within(dialog).getByRole("button", { name: "确认解除" }) as HTMLButtonElement).disabled).toBe(true);

      fireEvent.click(within(dialog).getByRole("button", { name: "取消" }));
      expect(screen.queryByRole("dialog")).toBeNull();
      expect(resolveBlock).not.toHaveBeenCalled();
      expect(prompt.calls).not.toHaveBeenCalled();
    } finally {
      prompt.restore();
    }
  });

  it("解除失败时在模态框里显示错误并保留已填原因", async () => {
    const item = inboxItem();
    const resolveBlock = vi.fn(async () => {
      throw Object.assign(new Error("unavailable"), {
        error: { code: "INTERNAL", message: "服务端暂时不可用", retryable: true },
      });
    });
    const client = {
      inbox: vi.fn(async () => ({ items: [item], cursor: 3 })),
      eventsAfter: vi.fn(async (after: number) => ({ kinds: [], cursor: after })),
      resolveBlock,
    } as unknown as LuWuClient;
    const prompt = blockPrompt();
    try {
      render(<InboxPage client={client} />);
      await waitFor(() => expect(screen.getByText("agent_permission")).toBeTruthy());

      fireEvent.click(screen.getByRole("button", { name: "解除阻塞" }));
      const dialog = screen.getByRole("dialog", { name: "解除阻塞" });
      fireEvent.change(within(dialog).getByLabelText("解除阻塞原因"), {
        target: { value: "人工处理完毕" },
      });
      fireEvent.click(within(dialog).getByRole("button", { name: "确认解除" }));

      await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("服务端暂时不可用（INTERNAL）"));
      expect(screen.getByRole("dialog", { name: "解除阻塞" })).toBeTruthy();
      expect((within(dialog).getByLabelText("解除阻塞原因") as HTMLInputElement).value).toBe("人工处理完毕");
      expect(prompt.calls).not.toHaveBeenCalled();
    } finally {
      prompt.restore();
    }
  });

  it("行内四类事实用紧凑四格呈现，过期事实标出已过期", async () => {
    const item = inboxItem();
    item.session.facts = {
      ...facts,
      process: fact("running", { stale: true }),
    };
    const client = {
      inbox: vi.fn(async () => ({ items: [item], cursor: 1 })),
      eventsAfter: vi.fn(async (after: number) => ({ kinds: [], cursor: after })),
    } as unknown as LuWuClient;
    render(<InboxPage client={client} />);
    await waitFor(() => expect(screen.getByText(/进程 运行中/)).toBeTruthy());
    expect(screen.getByText(/连接 在线/)).toBeTruthy();
    expect(screen.getByText("（已过期）")).toBeTruthy();
  });

  it("已读的阻塞行使用不同的行级标记与状态文案", async () => {
    const item = inboxItem({ state: "read" });
    const client = {
      inbox: vi.fn(async () => ({ items: [item], cursor: 1 })),
      eventsAfter: vi.fn(async (after: number) => ({ kinds: [], cursor: after })),
    } as unknown as LuWuClient;
    const { container } = render(<InboxPage client={client} />);
    await waitFor(() => expect(screen.getByText("已读，仍在待处理")).toBeTruthy());
    expect(container.querySelector(".ledger__row--read")).toBeTruthy();
    expect(container.querySelector(".ledger__row--unread")).toBeNull();
    expect(screen.getByRole("button", { name: "已读" })).toBeTruthy();
  });
});
