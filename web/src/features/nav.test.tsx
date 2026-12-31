import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { LuWuClient } from "../api/client";
import { App } from "../App";
import { clearToasts } from "./ui/controls";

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

/** statusTexts 列出外壳里所有 role="status" 节点的文本（#71 起同步刻度也是 status）。 */
function statusTexts(): string[] {
  return screen.getAllByRole("status").map((node) => node.textContent ?? "");
}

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
  act(() => {
    clearToasts();
  });
  delete document.documentElement.dataset.theme;
  window.localStorage.clear();
  window.history.replaceState({}, "", "/");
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
    await waitFor(() =>
      expect(statusTexts().some((text) => text.includes("待处理阻塞 2 条"))).toBe(true),
    );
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
    // 只读徽标本身不是 role=status，不排在「已登录口令」等状态播报里
    // （#71 起顶栏的 role="status" 只有同步刻度这一枚）。
    const readOnlyBadge = screen.getByText("只读恢复模式");
    expect(readOnlyBadge.closest('[role="status"]')).toBeNull();
    expect(screen.getByRole("status").getAttribute("data-sync-mode")).toBe("polling");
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


function projectRows() {
  return [
    {
      id: "proj-1",
      workspace_id: "ws-1",
      owner_actor_id: "act-1",
      name: "控制面",
      revision: 1,
      created_at: 1,
      updated_at: 1,
    },
    {
      id: "proj-2",
      workspace_id: "ws-1",
      owner_actor_id: "act-1",
      name: "数据面",
      revision: 1,
      created_at: 1,
      updated_at: 1,
    },
  ];
}

function boundInboxItem(blockId: string, taskId: string) {
  const base = navInboxItem(blockId);
  return { ...base, session: { ...base.session, task_id: taskId } };
}

describe("两段式项目空间侧栏（#52）", () => {
  it("切换「当前项目」联动任务页，直达项目子入口，折叠/展开记忆到 localStorage，可快速新建项目", async () => {
    const projects = projectRows();
    const listProjects = vi.fn(async () => ({ projects: [...projects], workspaceId: "ws-1" }));
    const listTasks = vi.fn(async () => []);
    const createProject = vi.fn(async (name: string) => {
      const created = {
        id: "proj-3",
        workspace_id: "ws-1",
        owner_actor_id: "act-1",
        name,
        revision: 1,
        created_at: 1,
        updated_at: 1,
      };
      projects.push(created);
      return created;
    });
    const listRepositories = vi.fn(async () => []);
    const listBindings = vi.fn(async () => []);
    const listBots = vi.fn(async () => []);
    const client = shellClient({ listProjects, listTasks, createProject, listRepositories, listBindings, listBots });

    const view = render(<App client={client} />);
    const nav = await waitFor(() => screen.getByRole("navigation", { name: "主导航" }));
    const switcher = (await waitFor(() => screen.getByLabelText("当前项目"))) as HTMLSelectElement;
    await waitFor(() => expect(switcher.value).toBe("proj-1"));

    // 进入任务页：默认带着当前项目。
    fireEvent.click(within(nav).getByRole("button", { name: "任务" }));
    await waitFor(() => expect(listTasks).toHaveBeenCalledWith("proj-1"));
    await waitFor(() => expect(screen.getByRole("heading", { name: "任务" })).toBeTruthy());

    // 切换当前项目：任务页立即联动到新项目。
    fireEvent.change(switcher, { target: { value: "proj-2" } });
    await waitFor(() => expect(listTasks).toHaveBeenCalledWith("proj-2"));
    expect(window.localStorage.getItem("luwu.activeProjectId")).toBe("proj-2");

    // 项目内快捷子项：逻辑仓库 / 仓库绑定 / Bot 成员直达对应子页签。
    fireEvent.click(within(nav).getByRole("button", { name: "逻辑仓库" }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "项目" })).toBeTruthy());
    await waitFor(() => expect(listRepositories).toHaveBeenCalledWith("proj-2"));
    let subTabs = screen.getByRole("group", { name: "项目子视图" });
    expect(within(subTabs).getByRole("button", { name: /逻辑仓库/ }).getAttribute("aria-pressed")).toBe("true");

    fireEvent.click(within(nav).getByRole("button", { name: "仓库绑定" }));
    await waitFor(() =>
      expect(
        within(screen.getByRole("group", { name: "项目子视图" })).getByRole("button", { name: /仓库绑定/ }).getAttribute("aria-pressed"),
      ).toBe("true"),
    );

    fireEvent.click(within(nav).getByRole("button", { name: "Bot 成员" }));
    await waitFor(() => expect(listBots).toHaveBeenCalledWith("proj-2"));
    subTabs = screen.getByRole("group", { name: "项目子视图" });
    expect(within(subTabs).getByRole("button", { name: /Agent 预设/ }).getAttribute("aria-pressed")).toBe("true");

    // 折叠 / 展开侧栏：状态写入 localStorage。
    fireEvent.click(screen.getByRole("button", { name: "折叠侧边栏" }));
    expect(view.container.querySelector(".app-shell--collapsed")).toBeTruthy();
    expect(window.localStorage.getItem("luwu.sidebarCollapsed")).toBe("1");
    fireEvent.click(screen.getByRole("button", { name: "展开侧边栏" }));
    expect(view.container.querySelector(".app-shell--collapsed")).toBeNull();
    expect(window.localStorage.getItem("luwu.sidebarCollapsed")).toBe("0");

    // 重新挂载时从 localStorage 恢复折叠状态。
    view.unmount();
    window.localStorage.setItem("luwu.sidebarCollapsed", "1");
    const reopened = render(<App client={client} />);
    await waitFor(() => expect(reopened.container.querySelector(".app-shell--collapsed")).toBeTruthy());
    expect(screen.getByRole("button", { name: "展开侧边栏" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "展开侧边栏" }));
    expect(reopened.container.querySelector(".app-shell--collapsed")).toBeNull();

    // 快速新建项目：创建后自动切为当前项目。
    fireEvent.click(screen.getByRole("button", { name: "快速新建项目" }));
    const dialog = screen.getByRole("dialog", { name: "新建项目" });
    fireEvent.change(within(dialog).getByLabelText("项目名"), { target: { value: "新项目" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "创建项目" }));
    await waitFor(() => expect(createProject).toHaveBeenCalledWith("新项目"));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "新建项目" })).toBeNull());
    await waitFor(() => expect((screen.getByLabelText("当前项目") as HTMLSelectElement).value).toBe("proj-3"));
    expect(window.localStorage.getItem("luwu.activeProjectId")).toBe("proj-3");
  });

  it("外壳级收件箱轮询：切到节点页后待处理角标与读屏播报依然刷新", async () => {
    const intervals: { fn: () => void; ms: number }[] = [];
    const spy = vi.spyOn(window, "setInterval").mockImplementation(((handler: TimerHandler, timeout?: number) => {
      if (typeof handler === "function") intervals.push({ fn: handler as () => void, ms: timeout ?? 0 });
      return intervals.length;
    }) as unknown as typeof window.setInterval);
    let count = 1;
    const client = shellClient({
      inbox: vi.fn(async () => ({
        items: Array.from({ length: count }, (_, index) => navInboxItem(`blk-${index}`)),
        cursor: count,
      })),
      eventsAfter: vi.fn(async (after: number) => ({ kinds: [], cursor: after === 1 ? 2 : after })),
    });
    try {
      render(<App client={client} />);
      const nav = await waitFor(() => screen.getByRole("navigation", { name: "主导航" }));
      const inboxButton = within(nav).getByRole("button", { name: "收件箱" });
      await waitFor(() => expect(within(inboxButton).getByText("1")).toBeTruthy());

      // 切到节点页：收件箱页卸载了，但外壳的轮询还在。
      fireEvent.click(within(nav).getByRole("button", { name: "节点" }));
      await waitFor(() => expect(screen.getByRole("heading", { name: "节点" })).toBeTruthy());

      count = 2;
      const pollers = intervals.filter((interval) => interval.ms === 5000);
      expect(pollers.length).toBeGreaterThan(0);
      await act(async () => {
        for (const poller of pollers) poller.fn();
        await Promise.resolve();
      });
      await waitFor(() => expect(client.eventsAfter).toHaveBeenCalled());
      await waitFor(() => expect(within(inboxButton).getByText("2")).toBeTruthy());
      expect(statusTexts().some((text) => text.includes("待处理阻塞 2 条"))).toBe(true);
    } finally {
      spy.mockRestore();
    }
  });
});

describe("跨页跳转顶栏与地址栏历史栈（#52）", () => {
  it("从收件箱定位终端进任务详情：顶栏出现返回收件箱与层级面包屑，面包屑可跳转，popstate 回放历史", async () => {
    const boundSession = (sessionId: string) => ({
      session_id: sessionId,
      display_name: "值班终端",
      node_trusted: true,
      isolated: false,
      interactive: true,
      cols: 120,
      rows: 32,
      facts: navFacts,
      control: { writable: false, control_epoch: 0 },
      pending_blocks: 0,
      binding: {
        session_id: sessionId,
        run_id: "run-1",
        assignment_id: "asg-1",
        task_id: "task-9",
        node_id: "node-1",
        process_address: "p1",
        bound_at: 1,
      },
    });
    const client = shellClient({
      inbox: vi.fn(async () => ({ items: [boundInboxItem("blk-1", "task-9")], cursor: 1 })),
      listTerminalSessions: vi.fn(async () => [boundSession("ses-1")]),
      getTerminalSession: vi.fn(async (sessionId: string) => boundSession(sessionId)),
      getFacts: vi.fn(async () => ({ facts: navFacts, history: [] })),
      terminalTicket: vi.fn(() => new Promise(() => undefined)),
      takeControl: vi.fn(),
      releaseControl: vi.fn(),
    });
    render(<App client={client} />);
    await waitFor(() => expect(screen.getByText("agent_permission")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "定位终端" }));
    await waitFor(() => expect(screen.getByText("跨模块任务")).toBeTruthy());

    // 顶栏返回按钮与面包屑
    const back = screen.getByRole("button", { name: "返回收件箱" });
    expect(back).toBeTruthy();
    const crumbs = screen.getByRole("navigation", { name: "面包屑" });
    expect(within(crumbs).getByRole("button", { name: "前往收件箱" }).textContent).toBe("值班台");
    expect(within(crumbs).getByRole("button", { name: "前往任务" }).textContent).toBe("任务");
    expect(within(crumbs).getByText("任务详情")).toBeTruthy();
    // 地址栏同步 ?task=
    expect(window.location.search).toContain("task=task-9");

    // 一键返回收件箱：地址恢复为干净的 pathname，返回按钮消失。
    fireEvent.click(back);
    await waitFor(() => expect(screen.getByRole("heading", { name: "待处理" })).toBeTruthy());
    expect(screen.queryByRole("button", { name: "返回收件箱" })).toBeNull();
    expect(window.location.search).toBe("");

    // 浏览器后退 / 前进：popstate 按查询参数回到对应视图。
    window.history.replaceState({}, "", "/?task=task-9");
    await act(async () => {
      window.dispatchEvent(new PopStateEvent("popstate"));
    });
    await waitFor(() => expect(screen.getByText("跨模块任务")).toBeTruthy());

    // 面包屑父级可点击：任务详情 → 任务列表。
    const crumbsAgain = screen.getByRole("navigation", { name: "面包屑" });
    fireEvent.click(within(crumbsAgain).getByRole("button", { name: "前往任务" }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "任务" })).toBeTruthy());
    expect(window.location.search).toContain("view=tasks");
  });

  it("从终端打开任务：顶栏出现返回终端，点它一键回到终端页", async () => {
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
    };
    const client = shellClient({
      listTerminalSessions: vi.fn(async () => [terminalSession]),
      terminalTicket: vi.fn(() => new Promise(() => undefined)),
      getTerminalSession: vi.fn(async () => terminalSession),
      getFacts: vi.fn(async () => ({ facts: navFacts, history: [] })),
      takeControl: vi.fn(),
      releaseControl: vi.fn(),
    });
    render(<App client={client} />);
    await waitFor(() => expect(screen.getByRole("button", { name: "终端" })).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "终端" }));
    await waitFor(() => expect(screen.getByText("值班终端")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "打开任务" }));
    await waitFor(() => expect(screen.getByText("跨模块任务")).toBeTruthy());

    const back = screen.getByRole("button", { name: "返回终端" });
    const crumbs = screen.getByRole("navigation", { name: "面包屑" });
    expect(within(crumbs).getByText("任务详情")).toBeTruthy();
    fireEvent.click(back);
    await waitFor(() => expect(screen.getByRole("heading", { name: "终端" })).toBeTruthy());
    expect(screen.queryByRole("button", { name: "返回终端" })).toBeNull();
  });
});

describe("⌘K 命令面板（#52）", () => {
  function paletteClient(extra: Partial<Record<string, unknown>> = {}) {
    return shellClient({
      listProjects: vi.fn(async () => ({ projects: projectRows(), workspaceId: "ws-1" })),
      listTasks: vi.fn(async () => []),
      listNodes: vi.fn(async () => []),
      listTerminalSessions: vi.fn(async () => []),
      ...extra,
    });
  }

  it("按钮与 Meta+K 打开，输入过滤后回车跳转，Escape 关闭并把焦点还给触发按钮", async () => {
    const client = paletteClient();
    render(<App client={client} />);
    const trigger = await waitFor(() => screen.getByRole("button", { name: "打开命令面板" }));
    trigger.focus();
    fireEvent.click(trigger);

    let dialog = screen.getByRole("dialog", { name: "命令面板" });
    let input = within(dialog).getByLabelText("搜索与命令");
    expect(document.activeElement).toBe(input);
    fireEvent.keyDown(input, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "命令面板" })).toBeNull();
    expect(document.activeElement).toBe(trigger);

    // Meta+K 打开
    fireEvent.keyDown(document, { key: "k", metaKey: true });
    dialog = screen.getByRole("dialog", { name: "命令面板" });
    input = within(dialog).getByLabelText("搜索与命令");
    expect(document.activeElement).toBe(input);

    // 关键词过滤 → 高亮首项 → 回车立即跳转
    fireEvent.change(input, { target: { value: "节点" } });
    await waitFor(() =>
      expect(within(dialog).getByRole("option", { name: /去节点/ }).getAttribute("aria-selected")).toBe("true"),
    );
    fireEvent.keyDown(input, { key: "ArrowDown" });
    fireEvent.keyDown(input, { key: "ArrowUp" });
    fireEvent.keyDown(input, { key: "Enter" });
    await waitFor(() => expect(screen.getByRole("heading", { name: "节点" })).toBeTruthy());
    expect(screen.queryByRole("dialog", { name: "命令面板" })).toBeNull();
    expect(window.location.search).toContain("view=nodes");
    // 跳到别的视图会记下来源：顶栏出现返回收件箱。
    expect(screen.getByRole("button", { name: "返回收件箱" })).toBeTruthy();
  });

  it("命令面板里能搜索项目与任务并直达，快捷动作可折叠侧栏、切换主题与快速新建项目", async () => {
    const task = {
      id: "task-1",
      project_id: "proj-1",
      title: "任务甲",
      goal: "目标",
      state: "draft",
      revision: 1,
      acceptance_items: [],
      assignments: [],
    };
    const client = paletteClient({ listTasks: vi.fn(async () => [task]) });
    render(<App client={client} />);
    await waitFor(() => expect(screen.getByRole("button", { name: "打开命令面板" })).toBeTruthy());

    fireEvent.keyDown(document, { key: "k", metaKey: true });
    let dialog = screen.getByRole("dialog", { name: "命令面板" });
    const input = within(dialog).getByLabelText("搜索与命令");

    // 搜索项目名并回车：切为当前项目。
    fireEvent.change(input, { target: { value: "数据面" } });
    await waitFor(() => expect(within(dialog).getByRole("option", { name: /切换到项目 数据面/ })).toBeTruthy());
    fireEvent.keyDown(input, { key: "Enter" });
    await waitFor(() => expect(window.localStorage.getItem("luwu.activeProjectId")).toBe("proj-2"));
    expect(screen.queryByRole("dialog", { name: "命令面板" })).toBeNull();

    // 活跃任务直达
    fireEvent.keyDown(document, { key: "k", metaKey: true });
    dialog = screen.getByRole("dialog", { name: "命令面板" });
    const input2 = within(dialog).getByLabelText("搜索与命令");
    await waitFor(() => expect(within(dialog).getByRole("option", { name: /任务甲/ })).toBeTruthy());
    fireEvent.change(input2, { target: { value: "任务甲" } });
    fireEvent.keyDown(input2, { key: "Enter" });
    await waitFor(() => expect(screen.getByText("跨模块任务")).toBeTruthy());

    // 快捷动作：折叠侧边栏（面板保持打开）
    fireEvent.keyDown(document, { key: "k", metaKey: true });
    dialog = screen.getByRole("dialog", { name: "命令面板" });
    const input3 = within(dialog).getByLabelText("搜索与命令");
    fireEvent.change(input3, { target: { value: "折叠侧边栏" } });
    fireEvent.keyDown(input3, { key: "Enter" });
    await waitFor(() => expect(document.querySelector(".app-shell--collapsed")).toBeTruthy());
    expect(screen.getByRole("dialog", { name: "命令面板" })).toBeTruthy();

    // 快捷动作：切换主题
    fireEvent.change(input3, { target: { value: "切换主题 · 暗色" } });
    fireEvent.keyDown(input3, { key: "Enter" });
    await waitFor(() => expect(document.documentElement.dataset.theme).toBe("dark"));

    // 快捷动作：快速新建项目（打开模态框）
    fireEvent.change(input3, { target: { value: "快速新建项目" } });
    fireEvent.keyDown(input3, { key: "Enter" });
    await waitFor(() => expect(screen.getByRole("dialog", { name: "新建项目" })).toBeTruthy());
    expect(screen.queryByRole("dialog", { name: "命令面板" })).toBeNull();
  });

  it("输入控件聚焦时不抢占 Ctrl+K / Ctrl+B，可写终端里也绝不拦截任何按键", async () => {
    const client = paletteClient();
    render(<App client={client} />);
    await waitFor(() => expect(screen.getByRole("button", { name: "项目" })).toBeTruthy());

    // 项目页里有真实输入框（搜索项目）
    fireEvent.click(screen.getByRole("button", { name: "项目" }));
    const search = await waitFor(() => screen.getByLabelText("搜索项目"));
    search.focus();
    expect(document.activeElement).toBe(search);
    expect(fireEvent.keyDown(search, { key: "k", ctrlKey: true })).toBe(true);
    expect(screen.queryByRole("dialog", { name: "命令面板" })).toBeNull();
    expect(fireEvent.keyDown(search, { key: "b", ctrlKey: true })).toBe(true);
    expect(document.querySelector(".app-shell--collapsed")).toBeNull();

    // 可写终端：Ctrl+K / Meta+K / 单键 / Escape 都归终端程序
    const term = document.createElement("div");
    term.className = "terminal terminal--writable";
    term.tabIndex = -1;
    document.body.appendChild(term);
    try {
      term.focus();
      expect(document.activeElement).toBe(term);
      expect(fireEvent.keyDown(term, { key: "k", ctrlKey: true })).toBe(true);
      expect(fireEvent.keyDown(term, { key: "k", metaKey: true })).toBe(true);
      expect(fireEvent.keyDown(term, { key: "Escape" })).toBe(true);
      expect(fireEvent.keyDown(term, { key: "j" })).toBe(true);
      expect(screen.queryByRole("dialog", { name: "命令面板" })).toBeNull();
      expect(document.querySelector(".app-shell--collapsed")).toBeNull();
    } finally {
      term.remove();
    }
  });

  it("输入法合成期间按 Enter / ArrowDown 不误触发命令跳转与高亮切换（#56）", async () => {
    const client = paletteClient();
    render(<App client={client} />);
    await waitFor(() => expect(screen.getByRole("button", { name: "打开命令面板" })).toBeTruthy());

    fireEvent.keyDown(document, { key: "k", metaKey: true });
    const dialog = screen.getByRole("dialog", { name: "命令面板" });
    const input = within(dialog).getByLabelText("搜索与命令");
    fireEvent.change(input, { target: { value: "节点" } });
    await waitFor(() => expect(within(dialog).getByRole("option", { name: /去节点/ })).toBeTruthy());

    // 拼音合成中敲回车：不跳转、面板保持打开，也不写入地址栏。
    fireEvent.keyDown(input, { key: "Enter", isComposing: true });
    expect(screen.getByRole("dialog", { name: "命令面板" })).toBeTruthy();
    expect(window.location.search).not.toContain("view=nodes");

    // 旧浏览器 / 部分输入法只上报 keyCode 229。
    fireEvent.keyDown(input, { key: "Enter", keyCode: 229 });
    expect(screen.getByRole("dialog", { name: "命令面板" })).toBeTruthy();
    expect(window.location.search).not.toContain("view=nodes");

    // 合成期间方向键也不移动高亮。
    fireEvent.change(input, { target: { value: "切换主题" } });
    await waitFor(() => expect(within(dialog).getAllByRole("option").length).toBeGreaterThan(1));
    const options = () => within(dialog).getAllByRole("option");
    const firstOption = options()[0] as HTMLElement;
    expect(firstOption.getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(input, { key: "ArrowDown", isComposing: true });
    expect(firstOption.getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(input, { key: "ArrowDown" });
    expect((options()[1] as HTMLElement).getAttribute("aria-selected")).toBe("true");

    // 合成结束后 Enter 正常执行。
    fireEvent.change(input, { target: { value: "节点" } });
    await waitFor(() => expect(within(dialog).getByRole("option", { name: /去节点/ })).toBeTruthy());
    fireEvent.keyDown(input, { key: "Enter" });
    await waitFor(() => expect(screen.getByRole("heading", { name: "节点" })).toBeTruthy());
    expect(screen.queryByRole("dialog", { name: "命令面板" })).toBeNull();
  });

  it("已有模态层打开时 ⌘K / Ctrl+K 不再叠开命令面板；Escape 只关栈顶那一层（#71 / P1-01）", async () => {
    const client = paletteClient();
    render(<App client={client} />);
    await waitFor(() => expect(screen.getByRole("button", { name: "打开命令面板" })).toBeTruthy());

    // 打开「新建项目」模态框（先把焦点放到触发按钮上，好验证关闭后的焦点归还）。
    const quickCreateTrigger = screen.getByRole("button", { name: "快速新建项目" });
    quickCreateTrigger.focus();
    fireEvent.click(quickCreateTrigger);
    const modal = screen.getByRole("dialog", { name: "新建项目" });
    const nameInput = within(modal).getByLabelText("项目名") as HTMLInputElement;
    expect(document.activeElement).toBe(nameInput);

    // 模态框开着时 ⌘K（焦点在 body）与 Ctrl+K（焦点在输入框）都不叠开命令面板。
    fireEvent.keyDown(document.body, { key: "k", metaKey: true });
    expect(screen.queryByRole("dialog", { name: "命令面板" })).toBeNull();
    fireEvent.keyDown(nameInput, { key: "k", ctrlKey: true });
    expect(screen.queryByRole("dialog", { name: "命令面板" })).toBeNull();
    expect(document.activeElement).toBe(nameInput);

    // Escape 只关栈顶的「新建项目」，不连带别的层。
    fireEvent.keyDown(nameInput, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "新建项目" })).toBeNull();
    expect(screen.queryByRole("dialog", { name: "命令面板" })).toBeNull();

    // 模态框关掉后 ⌘K 恢复可用：能正常打开命令面板。
    fireEvent.keyDown(document.body, { key: "k", metaKey: true });
    expect(screen.getByRole("dialog", { name: "命令面板" })).toBeTruthy();
  });
});

describe("只读恢复模式诊断与显式激活舱（#64）", () => {
  const readOnlySession = {
    session_id: "ses-1",
    actor_id: "act-1",
    csrf_token: "csrf-1",
    expires_at: 1,
    mode: "active",
    read_only: true,
    password_enabled: true,
  };

  it("徽标可点开诊断弹窗：展示健康事实，勾选确认并填依据后才激活为可写", async () => {
    const health = vi.fn(async () => ({
      status: "ok",
      mode: "recovery",
      installation_id: "inst-restore-1",
      schema_version: 7,
      version: "0.2.1",
      storage_fault: false,
    }));
    const activateInstallation = vi.fn(async (_reason: string) => ({ read_only: false }));
    const client = shellClient({
      session: vi.fn(async () => readOnlySession),
      health,
      activateInstallation,
    });
    render(<App client={client} autoRestore />);

    const badge = await waitFor(() => screen.getByRole("button", { name: "只读恢复模式" }));
    expect(badge.className).toContain("badge--interactive");
    expect(badge.getAttribute("aria-haspopup")).toBe("dialog");

    fireEvent.click(badge);
    const dialog = await waitFor(() => screen.getByRole("dialog", { name: "只读恢复模式与实例状态" }));
    await waitFor(() => expect(health).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(within(dialog).getByText("inst-restore-1")).toBeTruthy());
    expect(within(dialog).getByText("ok")).toBeTruthy();
    expect(within(dialog).getByText("recovery")).toBeTruthy();
    expect(within(dialog).getByText("7")).toBeTruthy();
    expect(within(dialog).getByText("0.2.1")).toBeTruthy();
    expect(within(dialog).getByText("否")).toBeTruthy();

    const submit = within(dialog).getByRole("button", { name: "激活为可写模式" }) as HTMLButtonElement;
    expect(submit.disabled).toBe(true);

    // 只勾选不填依据：仍不可提交。
    fireEvent.click(within(dialog).getByLabelText("我已核对恢复副本状态，确认退出恢复只读模式"));
    expect(submit.disabled).toBe(true);

    fireEvent.change(within(dialog).getByLabelText("确认依据"), {
      target: { value: "已核对恢复副本数据完整" },
    });
    expect(submit.disabled).toBe(false);
    await act(async () => {
      fireEvent.click(submit);
      await new Promise((resolve) => setTimeout(resolve, 0));
    });

    await waitFor(() => expect(activateInstallation).toHaveBeenCalledWith("已核对恢复副本数据完整"));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    // 激活成功后解除只读徽标，并弹出操作回执。
    expect(screen.queryByRole("button", { name: "只读恢复模式" })).toBeNull();
    const rail = await waitFor(() => screen.getByRole("region", { name: "操作通知" }));
    expect(within(rail).getByText("已退出恢复只读模式，实例已切换为可写")).toBeTruthy();
  });

  it("客户端未接入 health / 激活接口：静默省略事实块，提交按钮禁用并给出提示", async () => {
    const client = shellClient({ session: vi.fn(async () => readOnlySession) });
    render(<App client={client} autoRestore />);

    const badge = await waitFor(() => screen.getByRole("button", { name: "只读恢复模式" }));
    fireEvent.click(badge);
    const dialog = screen.getByRole("dialog", { name: "只读恢复模式与实例状态" });
    expect(within(dialog).queryByText("安装 ID")).toBeNull();
    expect(
      within(dialog).getByText("当前客户端未接入激活接口，暂时无法在这里退出恢复只读模式。"),
    ).toBeTruthy();
    const submit = within(dialog).getByRole("button", { name: "激活为可写模式" }) as HTMLButtonElement;
    expect(submit.disabled).toBe(true);
    fireEvent.click(within(dialog).getByRole("button", { name: "暂不激活" }));
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("health 失败时给出错误提示，不阻塞关闭", async () => {
    const health = vi.fn(async () => {
      throw Object.assign(new Error("尚未初始化"), { error: { code: "INTERNAL", message: "尚未初始化" } });
    });
    const client = shellClient({ session: vi.fn(async () => readOnlySession), health });
    render(<App client={client} autoRestore />);

    const badge = await waitFor(() => screen.getByRole("button", { name: "只读恢复模式" }));
    fireEvent.click(badge);
    const dialog = screen.getByRole("dialog", { name: "只读恢复模式与实例状态" });
    await waitFor(() => expect(within(dialog).getByText(/尚未初始化/)).toBeTruthy());
    expect(within(dialog).queryByText("安装 ID")).toBeNull();
    fireEvent.click(within(dialog).getByRole("button", { name: "暂不激活" }));
    expect(screen.queryByRole("dialog")).toBeNull();
  });
});

// ------------------------------------------------------------------ #69 实时同步与快捷键速查

type FakeEventSocket = {
  url: string;
  closed: boolean;
  onopen: ((ev: unknown) => void) | null;
  onmessage: ((ev: { data: unknown }) => void) | null;
  onclose: ((ev: unknown) => void) | null;
  onerror: ((ev: unknown) => void) | null;
  close: () => void;
};

/** eventSocketHarness 记录 App 打开的每条业务事件流 socket，测试用它推服务端帧。 */
function eventSocketHarness() {
  const sockets: FakeEventSocket[] = [];
  const factory = (url: string): FakeEventSocket => {
    const socket: FakeEventSocket = {
      url,
      closed: false,
      onopen: null,
      onmessage: null,
      onclose: null,
      onerror: null,
      close: () => {
        socket.closed = true;
      },
    };
    sockets.push(socket);
    return socket;
  };
  return { sockets, factory };
}

function pushFrame(socket: FakeEventSocket, frame: Record<string, unknown>): void {
  act(() => {
    socket.onmessage?.({ data: JSON.stringify(frame) });
  });
}

describe("顶栏同步刻度与实时业务事件流（#69）", () => {
  it("替身客户端没有 eventsTicket 时静默走增量轮询：顶栏刻度显示「轮询」", async () => {
    const client = shellClient();
    render(<App client={client} />);
    const badge = await waitFor(() => screen.getByTitle("增量轮询同步中"));
    expect(badge.className).toContain("badge");
    expect(badge.getAttribute("data-sync-mode")).toBe("polling");
    expect(badge.textContent).toContain("轮询");
    expect(badge.querySelector(".tick--readonly")).toBeTruthy();
    // 节点页也保留同一枚刻度（它挂在顶栏，不属于任何子页面）。
    fireEvent.click(screen.getByRole("button", { name: "节点" }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "节点" })).toBeTruthy());
    expect(screen.getByTitle("增量轮询同步中")).toBeTruthy();
  });

  it("票据握手 ready 后刻度变「实时」，业务事件到达即刷新收件箱与项目列表；断线转「重连中」并关闭 socket", async () => {
    const harness = eventSocketHarness();
    const inbox = vi.fn(async () => ({ items: [], cursor: 0 }));
    const listProjects = vi.fn(async () => ({ projects: projectRows(), workspaceId: "ws-1" }));
    const eventsTicket = vi.fn(async () => ({
      ticket_id: "tk-1",
      ticket: "tk-1",
      kind: "events",
      expires_at: 1,
      path: "/api/v1/events/ws",
    }));
    const client = shellClient({ eventsTicket, inbox, listProjects });

    const view = render(<App client={client} eventSocketFactory={harness.factory as never} />);

    // 还没收到 ready：绝不冒充「实时」，而是「重连中」并已降级轮询。
    await waitFor(() => expect(screen.getByTitle("实时流重连中，已自动降级增量轮询")).toBeTruthy());
    expect(screen.getByTitle("实时流重连中，已自动降级增量轮询").getAttribute("data-sync-mode")).toBe("reconnecting");
    await waitFor(() => expect(harness.sockets).toHaveLength(1));
    expect(harness.sockets[0]!.url).toMatch(/\/api\/v1\/events\/ws\?ticket=tk-1&after=0$/);
    expect(eventsTicket).toHaveBeenCalledTimes(1);

    pushFrame(harness.sockets[0]!, { type: "ready", cursor: 0 });
    const live = await waitFor(() => screen.getByTitle("业务事件流实时连接中"));
    expect(live.getAttribute("data-sync-mode")).toBe("live");
    expect(live.textContent).toContain("实时");
    expect(live.querySelector(".tick--ok")).toBeTruthy();

    const inboxBefore = inbox.mock.calls.length;
    const projectsBefore = listProjects.mock.calls.length;
    // block.* 事件：只刷新收件箱角标，不刷项目列表。
    pushFrame(harness.sockets[0]!, {
      type: "event",
      seq: 1,
      event: { seq: 1, kind: "block.opened", object_id: "blk-1" },
    });
    await waitFor(() => expect(inbox.mock.calls.length).toBeGreaterThan(inboxBefore));
    expect(listProjects.mock.calls.length).toBe(projectsBefore);

    // project.* 事件：收件箱与项目列表都刷新。
    pushFrame(harness.sockets[0]!, {
      type: "event",
      seq: 2,
      event: { seq: 2, kind: "project.updated", object_id: "proj-1" },
    });
    await waitFor(() => expect(listProjects.mock.calls.length).toBeGreaterThan(projectsBefore));
    expect(inbox.mock.calls.length).toBeGreaterThan(inboxBefore);

    // 断线：刻度立刻转「重连中」，等待重连（退避 1s 后重新取票）。
    act(() => {
      harness.sockets[0]!.onclose?.({});
    });
    await waitFor(() => expect(screen.getByTitle("实时流重连中，已自动降级增量轮询")).toBeTruthy());
    expect(screen.getByTitle("实时流重连中，已自动降级增量轮询").querySelector(".tick--pending")).toBeTruthy();

    view.unmount();
    expect(harness.sockets[0]!.closed).toBe(true);
  });

  it("取票被拒（空票据）时不打开 socket，刻度停在「重连中」", async () => {
    const harness = eventSocketHarness();
    const eventsTicket = vi.fn(async () => ({ ticket_id: "tk-1", kind: "events", expires_at: 1, path: "/api/v1/events/ws" }));
    const client = shellClient({ eventsTicket });
    const view = render(<App client={client} eventSocketFactory={harness.factory as never} />);
    await waitFor(() => expect(eventsTicket).toHaveBeenCalled());
    await waitFor(() => expect(screen.getByTitle("实时流重连中，已自动降级增量轮询")).toBeTruthy());
    expect(harness.sockets).toHaveLength(0);
    view.unmount();
  });
});

describe("项目材料子导航与地址栏双向同步（#69）", () => {
  function materialsClient() {
    return shellClient({
      listProjects: vi.fn(async () => ({ projects: projectRows(), workspaceId: "ws-1" })),
      listTasks: vi.fn(async () => []),
      listRepositories: vi.fn(async () => []),
      listBindings: vi.fn(async () => []),
      listBots: vi.fn(async () => []),
    });
  }

  it("?view=projects&tab=materials 直达项目材料子入口：侧栏高亮、面包屑与当前项目已同步", async () => {
    window.history.replaceState({}, "", "/?view=projects&project=proj-1&tab=materials");
    const client = materialsClient();
    render(<App client={client} />);
    const nav = await waitFor(() => screen.getByRole("navigation", { name: "主导航" }));
    const materials = await waitFor(() => within(nav).getByRole("button", { name: "项目材料" }));
    await waitFor(() => expect(materials.getAttribute("aria-current")).toBe("page"));
    expect(materials.className).toContain("nav-item--scoped");
    expect(materials.className).toContain("nav-item--current");
    const crumbs = screen.getByRole("navigation", { name: "面包屑" });
    expect(within(crumbs).getByText("项目材料")).toBeTruthy();
    expect(screen.getByRole("heading", { name: "项目" })).toBeTruthy();
  });

  it("侧栏点「项目材料」把地址栏写成 tab=materials，切去别的子入口再点回来、popstate 回放都同步", async () => {
    const client = materialsClient();
    render(<App client={client} />);
    const nav = await waitFor(() => screen.getByRole("navigation", { name: "主导航" }));
    const materials = await waitFor(() => within(nav).getByRole("button", { name: "项目材料" }));
    await waitFor(() => expect(within(nav).getByRole("button", { name: "逻辑仓库" })).toBeTruthy());

    fireEvent.click(materials);
    await waitFor(() => expect(window.location.search).toContain("view=projects"));
    expect(window.location.search).toContain("tab=materials");
    expect(materials.getAttribute("aria-current")).toBe("page");
    expect(within(screen.getByRole("navigation", { name: "面包屑" })).getByText("项目材料")).toBeTruthy();

    // 切去「仓库绑定」：当前高亮离开项目材料，地址栏换成 tab=bindings。
    fireEvent.click(within(nav).getByRole("button", { name: "仓库绑定" }));
    await waitFor(() => expect(window.location.search).toContain("tab=bindings"));
    expect(materials.getAttribute("aria-current")).toBeNull();

    // 切回「项目材料」：地址栏重新写成 tab=materials。
    fireEvent.click(materials);
    await waitFor(() => expect(window.location.search).toContain("tab=materials"));
    expect(materials.getAttribute("aria-current")).toBe("page");

    // 浏览器后退 / 前进：popstate 按查询参数回放。
    window.history.replaceState({}, "", "/?view=projects&project=proj-1&tab=repos");
    await act(async () => {
      window.dispatchEvent(new PopStateEvent("popstate"));
    });
    await waitFor(() => expect(window.location.search).toContain("tab=repos"));
    window.history.replaceState({}, "", "/?view=projects&project=proj-1&tab=materials");
    await act(async () => {
      window.dispatchEvent(new PopStateEvent("popstate"));
    });
    await waitFor(() => expect(materials.getAttribute("aria-current")).toBe("page"));
  });
});

describe("? 快捷键速查弹窗（#69）", () => {
  it("顶栏按钮与 ? 键都能打开速查面板，四组快捷键齐全，Escape 关闭并把焦点还给触发按钮", async () => {
    const client = shellClient();
    render(<App client={client} />);
    const trigger = await waitFor(() => screen.getByRole("button", { name: "键盘快捷键速查" }));
    expect(trigger.getAttribute("title")).toBe("键盘快捷键速查（?）");

    trigger.focus();
    fireEvent.click(trigger);
    const dialog = screen.getByRole("dialog", { name: "键盘快捷键速查" });
    expect(within(dialog).getByRole("heading", { name: "全局外壳" })).toBeTruthy();
    expect(within(dialog).getByRole("heading", { name: "主从列表" })).toBeTruthy();
    expect(within(dialog).getByRole("heading", { name: "收件箱与快处" })).toBeTruthy();
    expect(within(dialog).getByRole("heading", { name: "终端安全边界" })).toBeTruthy();
    for (const text of [
      "打开命令面板",
      "折叠或展开侧边栏",
      "打开键盘快捷键速查",
      "关闭当前最上层浮层或弹窗",
      "切换行并跟随详情",
      "选中当前行",
      "上下切换阻塞并展开快处",
      "选择快捷解除原因",
      "标记已读",
      "确认解除并自动推进下一条",
    ]) {
      expect(within(dialog).getByText(text)).toBeTruthy();
    }
    // 终端安全红线：可写终端里的一切按键归终端程序。
    expect(
      within(dialog).getByText("可写终端（已接管输入）内的一切按键（含 Esc、?、Ctrl+K）100% 归终端程序所有，界面绝不拦截。"),
    ).toBeTruthy();
    // 按键用 <kbd> 标出，零 Emoji。
    expect(within(dialog).getAllByText("⌘K").length).toBeGreaterThan(0);
    expect(dialog.querySelectorAll("kbd").length).toBeGreaterThan(8);

    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "键盘快捷键速查" })).toBeNull();
    expect(document.activeElement).toBe(trigger);

    // 全局 `?` 键直接打开；焦点在 body 时也能呼出。
    (document.activeElement as HTMLElement | null)?.blur();
    const ev = fireEvent.keyDown(document.body, { key: "?" });
    expect(ev).toBe(false);
    expect(screen.getByRole("dialog", { name: "键盘快捷键速查" })).toBeTruthy();
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "键盘快捷键速查" })).toBeNull();
  });

  it("输入框、帮助浮层与可写终端里按 ? 不误触发", async () => {
    const client = shellClient();
    render(<App client={client} />);
    await waitFor(() => expect(screen.getByRole("button", { name: "打开命令面板" })).toBeTruthy());

    // 输入控件：`?` 是控件自己的字符。
    const input = document.createElement("input");
    document.body.appendChild(input);
    input.focus();
    expect(document.activeElement).toBe(input);
    expect(fireEvent.keyDown(input, { key: "?" })).toBe(true);
    expect(screen.queryByRole("dialog", { name: "键盘快捷键速查" })).toBeNull();

    const textarea = document.createElement("textarea");
    document.body.appendChild(textarea);
    textarea.focus();
    expect(fireEvent.keyDown(textarea, { key: "?" })).toBe(true);

    // contenteditable 同理。
    const editable = document.createElement("div");
    editable.setAttribute("contenteditable", "true");
    editable.tabIndex = -1;
    document.body.appendChild(editable);
    editable.focus();
    expect(fireEvent.keyDown(editable, { key: "?" })).toBe(true);

    // 字段帮助浮层（.info-tip__popover）里按 ? 不抢。
    const popover = document.createElement("div");
    popover.className = "info-tip__popover";
    popover.tabIndex = -1;
    document.body.appendChild(popover);
    popover.focus();
    expect(fireEvent.keyDown(popover, { key: "?" })).toBe(true);

    // 可写终端：一切按键 100% 归终端程序所有。
    const term = document.createElement("div");
    term.className = "terminal terminal--writable";
    term.tabIndex = -1;
    document.body.appendChild(term);
    try {
      term.focus();
      expect(document.activeElement).toBe(term);
      expect(fireEvent.keyDown(term, { key: "?" })).toBe(true);
      expect(screen.queryByRole("dialog", { name: "键盘快捷键速查" })).toBeNull();
    } finally {
      input.remove();
      textarea.remove();
      editable.remove();
      popover.remove();
      term.remove();
    }
  });

  it("已有模态层（命令面板）打开时按 ? 不叠加速查弹窗", async () => {
    const client = shellClient({
      listProjects: vi.fn(async () => ({ projects: projectRows(), workspaceId: "ws-1" })),
      listTasks: vi.fn(async () => []),
    });
    render(<App client={client} />);
    await waitFor(() => expect(screen.getByRole("button", { name: "打开命令面板" })).toBeTruthy());

    fireEvent.keyDown(document, { key: "k", metaKey: true });
    expect(screen.getByRole("dialog", { name: "命令面板" })).toBeTruthy();
    // 等命令面板自己的异步数据加载落定，免得断言之后才来一次状态更新。
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
    });

    // 焦点在命令面板输入框里、或直接落在 body 上：都不该叠开速查弹窗。
    fireEvent.keyDown(document.body, { key: "?" });
    expect(screen.queryByRole("dialog", { name: "键盘快捷键速查" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "命令面板" })).toBeTruthy();
  });
});

// ------------------------------------------------------------------ #71 外壳可达性收尾

describe("外壳无障碍：skip link 与同步刻度播报（#71）", () => {
  it("外壳最前是「跳到主内容」skip link：平时视觉隐藏、键盘聚焦时可见，激活后焦点交给 main", async () => {
    const client = shellClient();
    render(<App client={client} />);

    const main = await waitFor(() => screen.getByRole("main"));
    expect(main.id).toBe("workspace-content");
    expect(main.getAttribute("tabindex")).toBe("-1");

    const link = screen.getByRole("link", { name: "跳到主内容" });
    expect(link.getAttribute("href")).toBe("#workspace-content");
    // 外壳（.app-shell）的第一个元素就是它：登录后按 Tab 的第一站就是跳过导航。
    expect(link.className).toBe("skip-link");
    expect(link.parentElement?.className).toContain("app-shell");
    expect(link.parentElement?.firstElementChild).toBe(link);

    // 未聚焦时移出视口（视觉隐藏，读屏与键盘仍可达）。
    expect(link.style.position).toBe("absolute");
    expect(link.style.left).toBe("-9999px");

    // 键盘聚焦时浮到左上角可见。
    act(() => link.focus());
    expect(document.activeElement).toBe(link);
    expect(link.style.position).toBe("fixed");
    expect(link.style.left).toBe("12px");

    // 激活（点击 / 回车）不改地址栏 hash，直接把焦点交给主内容。
    const urlBefore = window.location.href;
    fireEvent.click(link);
    expect(document.activeElement).toBe(main);
    expect(window.location.href).toBe(urlBefore);
    // 失焦后重新视觉隐藏。
    expect(link.style.left).toBe("-9999px");
  });

  it("顶栏同步刻度带 role=status：从实时掉到重连中时，状态节点文本跟着变", async () => {
    const harness = eventSocketHarness();
    const eventsTicket = vi.fn(async () => ({
      ticket_id: "tk-1",
      ticket: "tk-1",
      kind: "events",
      expires_at: 1,
      path: "/api/v1/events/ws",
    }));
    const client = shellClient({ eventsTicket });
    render(<App client={client} eventSocketFactory={harness.factory as never} />);

    await waitFor(() => expect(harness.sockets).toHaveLength(1));
    const reconnecting = await waitFor(() => screen.getByTitle("实时流重连中，已自动降级增量轮询"));
    expect(reconnecting.getAttribute("role")).toBe("status");
    expect(statusTexts().some((text) => text.includes("重连中"))).toBe(true);

    pushFrame(harness.sockets[0]!, { type: "ready", cursor: 0 });
    const live = await waitFor(() => screen.getByTitle("业务事件流实时连接中"));
    expect(live.getAttribute("role")).toBe("status");
    expect(statusTexts().some((text) => text.includes("实时"))).toBe(true);
    expect(statusTexts().some((text) => text.includes("重连中"))).toBe(false);
  });
});

describe("节点是全局机器：侧栏分组与 ?node= 直达（#103）", () => {
  const machineNode = (id: string, name: string) => ({
    id,
    workspace_id: "ws-1",
    display_name: name,
    identity_state: "confirmed",
    os: "linux",
    allowed_root: "/srv/luwu",
    trusted_capability_snapshot_id: null,
    revision: 1,
    created_at: 1,
    updated_at: 1,
    endpoints: [{ id: `ep-${id}`, connection_ref: `ssh://root@10.0.0.${id === "node-a" ? "1" : "2"}:22`, state: "verified", revision: 1 }],
  });

  it("侧栏分成「全局机器（接入一次，所有项目共享）」+「本项目就绪（2 步）」+「日常」，节点不在项目就绪里", async () => {
    const client = shellClient();
    render(<App client={client} />);
    const nav = await waitFor(() => screen.getByRole("navigation", { name: "主导航" }));
    const groups = Array.from(nav.querySelectorAll(".sidenav__group")).map((group) => ({
      title: group.querySelector(".sidenav__group-title")?.textContent ?? "",
      labels: Array.from(group.querySelectorAll(".nav-item__label")).map((label) => label.textContent),
    }));
    expect(groups.map((group) => group.title)).toEqual([
      "全局机器（接入一次，所有项目共享）",
      "本项目就绪（2 步）",
      "日常",
    ]);
    expect(groups[0]!.labels).toEqual(["节点"]);
    expect(groups[1]!.labels).not.toContain("节点");
    expect(groups[1]!.labels).not.toContain("可信节点");
    expect(groups[2]!.labels).toEqual(["任务", "收件箱", "终端"]);
  });

  it("?view=nodes&node=… 直达目标机器并高亮；点另一行把当前节点写回地址栏", async () => {
    window.history.replaceState({}, "", "/?view=nodes&node=node-b");
    const listNodes = vi.fn(async () => [machineNode("node-a", "机器甲"), machineNode("node-b", "机器乙")]);
    const client = shellClient({ listNodes, listNodeCapabilities: vi.fn(async () => []) });
    render(<App client={client} />);

    await waitFor(() => expect(screen.getByRole("heading", { name: "机器乙" })).toBeTruthy());
    const list = screen.getByLabelText("节点列表");
    const rows = within(list).getAllByRole("listitem");
    expect(rows[1]!.className).toContain("row--selected");
    expect(rows[1]!.getAttribute("data-located")).toBe("true");

    // 点另一行：详情跟随，地址栏的 node 参数跟着换，view 仍是 nodes。
    fireEvent.click(within(rows[0]!).getByText("机器甲"));
    await waitFor(() => expect(screen.getByRole("heading", { name: "机器甲" })).toBeTruthy());
    await waitFor(() => {
      const params = new URLSearchParams(window.location.search);
      expect(params.get("view")).toBe("nodes");
      expect(params.get("node")).toBe("node-a");
    });
  });
});
