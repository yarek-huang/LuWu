import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { LuWuClient } from "../api/client";
import { App } from "../App";

// 这一组用例只验证统一导航：四个页签都在，切换会真的换页面；收件箱与任务详情
// 的既有行为保留（地址栏带 ?task= 直接进任务详情，导航里多出任务详情页签）。
// xterm 需要 canvas，jsdom 里没有，与其它用例一样用替身。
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

function shellClient(overrides: Partial<Record<string, unknown>> = {}) {
  const client = {
    setCSRF: vi.fn(),
    session: vi.fn(async () => ({
      session_id: "ses-1",
      actor_id: "act-1",
      csrf_token: "csrf-1",
      expires_at: 1,
      mode: "active",
      read_only: false,
    })),
    logout: vi.fn(async () => undefined),
    issuePairingCredential: vi.fn(),
    inbox: vi.fn(async () => ({ items: [], cursor: 0 })),
    eventsAfter: vi.fn(async (after: number) => ({ kinds: [], cursor: after })),
    listProjects: vi.fn(async () => ({ projects: [], workspaceId: "ws-1" })),
    listNodes: vi.fn(async () => []),
    getTask: vi.fn(async () => ({
      id: "task-9",
      project_id: "proj-1",
      title: "跨模块任务",
      goal: "导航不改变任务详情的既有行为。",
      state: "draft",
      revision: 1,
      acceptance_items: [],
      assignments: [],
    })),
    ...overrides,
  } as unknown as LuWuClient;
  return client as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
}

describe("统一导航", () => {
  it("四个页签都在，切换会真的换页面", async () => {
    const client = shellClient();
    render(<App client={client} />);

    await waitFor(() => expect(screen.getByRole("button", { name: "收件箱" })).toBeTruthy());
    expect(screen.getByRole("button", { name: "项目" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "节点" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "任务" })).toBeTruthy();
    // 收件箱仍是落地页。
    expect(screen.getByRole("heading", { name: "待处理" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "任务详情" })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "项目" }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "项目" })).toBeTruthy());
    expect(client.listProjects).toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "节点" }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "节点" })).toBeTruthy());
    expect(client.listNodes).toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "任务" }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "任务" })).toBeTruthy());
    expect(screen.getByText("还没有项目")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "收件箱" }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "待处理" })).toBeTruthy());
  });

  it("地址栏带 ?task= 时直接进任务详情，导航里出现任务详情页签", async () => {
    window.history.replaceState({}, "", "/?task=task-9");
    const client = shellClient();
    render(<App client={client} />);

    await waitFor(() => expect(screen.getByText("跨模块任务")).toBeTruthy());
    expect(screen.getByRole("button", { name: "任务详情" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "收件箱" })).toBeTruthy();
    window.history.replaceState({}, "", "/");
  });

  it("从项目页跳任务页会带上那个项目", async () => {
    const client = shellClient({
      listProjects: vi.fn(async () => ({
        projects: [
          {
            id: "proj-1",
            workspace_id: "ws-1",
            owner_actor_id: "act-1",
            name: "控制面",
            revision: 1,
            created_at: 1,
            updated_at: 1,
          },
        ],
        workspaceId: "ws-1",
      })),
      listTasks: vi.fn(async () => []),
    });
    render(<App client={client} />);
    await waitFor(() => expect(screen.getByRole("button", { name: "项目" })).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "项目" }));
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "看任务" }));

    await waitFor(() => expect(client.listTasks).toHaveBeenCalledWith("proj-1"));
    expect(screen.getByRole("heading", { name: "任务" })).toBeTruthy();
  });
});

const navFacts = {
  connection: { status: "online", stale: false },
  process: { status: "running", stale: false },
  agent: { status: "blocked", stale: false },
  delivery: { status: "none", stale: false },
};

function navInboxItem(blockId: string) {
  return {
    block: {
      block_id: blockId,
      session_id: "ses-1",
      kind: "agent_permission",
      occurrence: "occ-1",
      detail: "等待权限确认",
      state: "open" as const,
      occurrence_no: 1,
      opened_at: 1,
      pending: true,
    },
    session: {
      session_id: "ses-1",
      display_name: "值班终端",
      facts: navFacts,
      control: { writable: false, control_epoch: 0 },
      node_trusted: true,
      isolated: false,
    },
  };
}

afterEach(() => {
  delete document.documentElement.dataset.theme;
  window.localStorage.clear();
});

describe("值班台工作台外壳", () => {
  it("侧栏主导航包含终端入口，品牌区可读，主题三态切换写入 data-theme", async () => {
    const client = shellClient();
    render(<App client={client} />);
    const nav = await waitFor(() => screen.getByRole("navigation", { name: "主导航" }));
    expect(within(nav).getByRole("button", { name: "收件箱" })).toBeTruthy();
    expect(within(nav).getByRole("button", { name: "项目" })).toBeTruthy();
    expect(within(nav).getByRole("button", { name: "节点" })).toBeTruthy();
    expect(within(nav).getByRole("button", { name: "任务" })).toBeTruthy();
    expect(within(nav).getByRole("button", { name: "终端" })).toBeTruthy();
    expect(screen.getByRole("heading", { name: "LuWu 值班台" })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "暗色" }));
    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(window.localStorage.getItem("luwu.theme")).toBe("dark");

    fireEvent.click(screen.getByRole("button", { name: "亮色" }));
    expect(document.documentElement.dataset.theme).toBe("light");

    fireEvent.click(screen.getByRole("button", { name: "跟随系统" }));
    expect(document.documentElement.dataset.theme).toBeUndefined();
  });

  it("收件箱待处理计数进入侧栏角标与读屏状态，按钮名称仍是精确的「收件箱」", async () => {
    const client = shellClient({
      inbox: vi.fn(async () => ({ items: [navInboxItem("blk-1"), navInboxItem("blk-2")], cursor: 2 })),
    });
    render(<App client={client} />);
    const nav = await waitFor(() => screen.getByRole("navigation", { name: "主导航" }));
    const inboxButton = within(nav).getByRole("button", { name: "收件箱" });
    await waitFor(() => expect(within(inboxButton).getByText("2")).toBeTruthy());
    await waitFor(() => expect(screen.getByRole("status").textContent).toContain("待处理阻塞 2 条"));
  });

  it("只读恢复模式在顶栏显示醒目徽标，并隐藏口令管理入口", async () => {
    const client = shellClient({
      session: vi.fn(async () => ({
        session_id: "ses-1",
        actor_id: "act-1",
        csrf_token: "csrf-1",
        expires_at: 1,
        mode: "active",
        read_only: true,
        password_enabled: true,
      })),
    });
    render(<App client={client} autoRestore />);
    await waitFor(() => expect(screen.getByText("只读恢复模式")).toBeTruthy());
    expect(screen.queryByRole("button", { name: /口令/ })).toBeNull();
    // 只读徽标不是 role=status，不排在「已登录口令」等状态播报里。
    expect(screen.queryByRole("status")).toBeNull();
  });

  it("终端页列出席位：可只读查看终端，也可跳到绑定任务", async () => {
    const terminalSession = {
      session_id: "ses-t1",
      display_name: "值班终端",
      node_label: "本机",
      node_trusted: true,
      isolated: false,
      interactive: true,
      cols: 120,
      rows: 32,
      facts: navFacts,
      control: { writable: false, control_epoch: 0 },
      pending_blocks: 1,
      binding: {
        session_id: "ses-t1",
        run_id: "run-1",
        assignment_id: "asg-1",
        task_id: "task-9",
        node_id: "node-1",
        process_address: "p1",
        bound_at: 1,
      },
    };
    const terminalTicket = vi.fn(() => new Promise(() => undefined));
    const client = shellClient({
      listTerminalSessions: vi.fn(async () => [terminalSession]),
      terminalTicket,
      getTerminalSession: vi.fn(async () => terminalSession),
      getFacts: vi.fn(async () => ({ facts: navFacts, history: [] })),
      takeControl: vi.fn(),
      releaseControl: vi.fn(),
    });
    render(<App client={client} />);
    await waitFor(() => expect(screen.getByRole("button", { name: "终端" })).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "终端" }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "终端" })).toBeTruthy());
    await waitFor(() => expect(screen.getByText("值班终端")).toBeTruthy());
    expect(screen.getByText("待处理 1")).toBeTruthy();
    expect(screen.getByText("选一个终端查看")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "查看终端" }));
    await waitFor(() => expect(terminalTicket).toHaveBeenCalledWith("ses-t1", expect.any(AbortSignal)));
    expect(screen.getByText("只读")).toBeTruthy();
    expect(screen.getByText("正在连接终端……")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "打开任务" }));
    await waitFor(() => expect(client.getTask).toHaveBeenCalledWith("task-9"));
    await waitFor(() => expect(screen.getByText("跨模块任务")).toBeTruthy());
    expect(screen.getByRole("button", { name: "任务详情" })).toBeTruthy();
  });

  it("替身客户端没有 listTerminalSessions 时终端页优雅降级为空列表", async () => {
    const client = shellClient();
    render(<App client={client} />);
    await waitFor(() => expect(screen.getByRole("button", { name: "终端" })).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "终端" }));
    await waitFor(() => expect(screen.getByText("还没有终端会话")).toBeTruthy());
  });
});
