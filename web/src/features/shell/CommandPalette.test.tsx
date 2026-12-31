// ⌘K 命令面板（#66）用例：
//   * 打开时跨全部项目安全读取任务与 Bot，meta 标出所属项目名，执行时带上项目切换；
//   * 多关键词按空白拆分后全部命中才保留；
//   * 只有真正执行非 keepOpen 条目才写 localStorage 的最近访问（MRU），
//     搜索词为空时在最上方展示「最近访问」分组，方向键与 Enter 按最终扁平顺序工作；
//   * 没有项目列表时退回当前项目读取（向后兼容），接口缺失或报错静默降级。

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { BotView, LuWuClient, NodeView, ProjectView, TaskView } from "../../api/client";
import { ModalDialog } from "../ui/controls";
import { CommandPalette, type CommandPaletteProps } from "./CommandPalette";

afterEach(() => {
  window.localStorage.clear();
});

function makeProject(id: string, name: string): ProjectView {
  return {
    id,
    workspace_id: "ws-1",
    owner_actor_id: "act-1",
    name,
    revision: 1,
    created_at: 1,
    updated_at: 1,
  };
}

function makeTask(id: string, projectId: string, title: string): TaskView {
  return {
    id,
    project_id: projectId,
    title,
    goal: "",
    state: "draft",
    revision: 1,
    acceptance_items: [],
    assignments: [],
  } as unknown as TaskView;
}

function makeBot(id: string, projectId: string, name: string, tool: string, role = ""): BotView {
  return {
    id,
    project_id: projectId,
    name,
    enabled: true,
    max_concurrency: 1,
    revision: 1,
    current_version: {
      id: `${id}-v1`,
      bot_id: id,
      number: 1,
      config: { role, tool: { name: tool, mode: "default" } },
      content_digest: "digest",
      created_by: "act-1",
      created_at: 1,
    },
    created_at: 1,
    updated_at: 1,
  } as unknown as BotView;
}

function makeClient(options: {
  tasks?: Record<string, TaskView[]>;
  bots?: Record<string, BotView[]>;
  nodes?: NodeView[];
  failBots?: boolean;
  failTasks?: boolean;
} = {}) {
  const listTasks = vi.fn(async (projectId: string) => {
    if (options.failTasks) throw new Error("listTasks unavailable");
    return options.tasks?.[projectId] ?? [];
  });
  const listBots = vi.fn(async (projectId: string) => {
    if (options.failBots) throw new Error("listBots unavailable");
    return options.bots?.[projectId] ?? [];
  });
  const client = {
    inbox: vi.fn(async () => ({ items: [], cursor: 0 })),
    listNodes: vi.fn(async () => options.nodes ?? []),
    listTerminalSessions: vi.fn(async () => []),
    listTasks,
    listBots,
  } as unknown as LuWuClient;
  return { client, listTasks, listBots };
}

function baseProps(overrides: Partial<CommandPaletteProps> = {}): CommandPaletteProps {
  return {
    client: makeClient().client,
    open: true,
    onClose: vi.fn(),
    projects: [makeProject("p1", "控制面"), makeProject("p2", "数据面")],
    activeProjectId: "p1",
    pendingCount: 0,
    themeMode: "light",
    collapsed: false,
    onNavigate: vi.fn(),
    onSwitchProject: vi.fn(),
    onQuickCreateProject: vi.fn(),
    onThemeChange: vi.fn(),
    onToggleSidebar: vi.fn(),
    ...overrides,
  };
}

function paletteDialog(): HTMLElement {
  return screen.getByRole("dialog", { name: "命令面板" });
}

function searchInput(): HTMLInputElement {
  return within(paletteDialog()).getByLabelText("搜索与命令") as HTMLInputElement;
}

describe("⌘K 命令面板跨项目检索与最近访问（#66）", () => {
  it("跨全部项目读取任务与 Bot：meta 标出项目名，跨项目任务直达并同步切换项目", async () => {
    const { client, listTasks, listBots } = makeClient({
      tasks: {
        p1: [makeTask("task-a", "p1", "实现登录校验")],
        p2: [makeTask("task-b", "p2", "实现数据面同步")],
      },
      bots: {
        p1: [makeBot("bot-a", "p1", "审查员", "claude-code", "审阅")],
        p2: [makeBot("bot-b", "p2", "实现员", "codex", "实现")],
      },
    });
    const onNavigate = vi.fn();
    const onClose = vi.fn();
    render(<CommandPalette {...baseProps({ client, onNavigate, onClose })} />);

    const dialog = paletteDialog();
    await waitFor(() =>
      expect(within(dialog).getByRole("option", { name: /任务 · 实现登录校验/ })).toBeTruthy(),
    );
    expect(listTasks).toHaveBeenCalledWith("p1");
    expect(listTasks).toHaveBeenCalledWith("p2");
    expect(listBots).toHaveBeenCalledWith("p1");
    expect(listBots).toHaveBeenCalledWith("p2");

    const taskA = within(dialog).getByRole("option", { name: /实现登录校验/ });
    expect(taskA.textContent).toContain("控制面");
    expect(taskA.textContent).toContain("task-a");
    const taskB = within(dialog).getByRole("option", { name: /实现数据面同步/ });
    expect(taskB.textContent).toContain("数据面");
    expect(taskB.textContent).toContain("task-b");

    // Bot 条目带项目名与工具名。
    const botA = within(dialog).getByRole("option", { name: /Bot · 审查员/ });
    expect(botA.textContent).toContain("控制面");
    expect(botA.textContent).toContain("claude-code");
    const botB = within(dialog).getByRole("option", { name: /Bot · 实现员/ });
    expect(botB.textContent).toContain("数据面");
    expect(botB.textContent).toContain("codex");

    // 搜「数据面 任务」：多关键词同时命中，只剩数据面项目下的任务。
    const input = searchInput();
    fireEvent.change(input, { target: { value: "数据面 任务" } });
    await waitFor(() => expect(within(dialog).getAllByRole("option").length).toBe(1));
    expect(within(dialog).getByRole("option", { name: /实现数据面同步/ })).toBeTruthy();

    // Enter 直达跨项目任务，并把项目 id 交给外壳切换当前项目。
    fireEvent.keyDown(input, { key: "Enter" });
    expect(onNavigate).toHaveBeenCalledWith({ name: "task", taskId: "task-b" }, "p2");
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("Bot 条目支持角色与工具名搜索，执行后跳到对应项目的 Agent 预设页", async () => {
    const { client } = makeClient({
      tasks: { p1: [makeTask("task-a", "p1", "实现登录校验")] },
      bots: {
        p1: [makeBot("bot-a", "p1", "审查员", "claude-code", "审阅")],
        p2: [makeBot("bot-b", "p2", "实现员", "codex", "实现")],
      },
    });
    const onNavigate = vi.fn();
    render(<CommandPalette {...baseProps({ client, onNavigate })} />);
    const dialog = paletteDialog();
    await waitFor(() =>
      expect(within(dialog).getByRole("option", { name: /Bot · 实现员/ })).toBeTruthy(),
    );

    // 多关键词：工具名 + 角色名同时命中。
    const input = searchInput();
    fireEvent.change(input, { target: { value: "实现 codex" } });
    await waitFor(() => expect(within(dialog).getAllByRole("option").length).toBe(1));
    expect(within(dialog).getByRole("option", { name: /Bot · 实现员/ })).toBeTruthy();
    fireEvent.keyDown(input, { key: "Enter" });
    expect(onNavigate).toHaveBeenCalledWith({ name: "projects", tab: "bots" }, "p2");

    // 「bot codex」同样精准命中；不匹配的多关键词给出空态。
    fireEvent.change(input, { target: { value: "bot codex" } });
    await waitFor(() => expect(within(dialog).getAllByRole("option").length).toBe(1));
    fireEvent.change(input, { target: { value: "控制面 不存在词" } });
    await waitFor(() =>
      expect(within(dialog).getByText("没有匹配「控制面 不存在词」的结果")).toBeTruthy(),
    );
    expect(within(dialog).queryAllByRole("option").length).toBe(0);
  });

  it("挂载与仅打开面板不写 localStorage；只有执行非 keepOpen 条目才记入最近访问", async () => {
    const { client } = makeClient();
    const props = baseProps({ client });
    render(<CommandPalette {...props} />);
    const dialog = paletteDialog();
    await waitFor(() => expect(within(dialog).getByRole("option", { name: /去收件箱/ })).toBeTruthy());
    expect(window.localStorage.getItem("luwu.cmdkRecent")).toBeNull();

    // keepOpen 条目（折叠侧栏）不记入最近访问。
    const input = searchInput();
    fireEvent.change(input, { target: { value: "折叠侧边栏" } });
    fireEvent.keyDown(input, { key: "Enter" });
    expect(props.onToggleSidebar).toHaveBeenCalledTimes(1);
    expect(window.localStorage.getItem("luwu.cmdkRecent")).toBeNull();

    // 执行跳转项「去节点」→ 记入最近访问，id 去重。
    fireEvent.change(input, { target: { value: "去节点" } });
    fireEvent.keyDown(input, { key: "Enter" });
    expect(props.onNavigate).toHaveBeenCalledWith({ name: "nodes" }, undefined);
    expect(window.localStorage.getItem("luwu.cmdkRecent")).toBe(JSON.stringify(["view:nodes"]));

    // 再执行「去终端」→ 最近访问置顶。
    fireEvent.change(input, { target: { value: "去终端" } });
    fireEvent.keyDown(input, { key: "Enter" });
    expect(window.localStorage.getItem("luwu.cmdkRecent")).toBe(
      JSON.stringify(["view:terminals", "view:nodes"]),
    );
  });

  it("搜索词为空时在最上方展示「最近访问」分组，方向键与 Enter 按最终扁平顺序工作", async () => {
    window.localStorage.setItem(
      "luwu.cmdkRecent",
      JSON.stringify(["view:nodes", "view:terminals"]),
    );
    const { client } = makeClient();
    const onNavigate = vi.fn();
    render(<CommandPalette {...baseProps({ client, onNavigate })} />);
    const dialog = paletteDialog();

    await waitFor(() => expect(within(dialog).getByRole("group", { name: "最近访问" })).toBeTruthy());
    const recent = within(dialog).getByRole("group", { name: "最近访问" });
    const recentOptions = within(recent).getAllByRole("option");
    expect(recentOptions.map((option) => option.querySelector(".cmdk__label")?.textContent)).toEqual([
      "去节点",
      "去终端",
    ]);
    // 下方原分组仍保留这些条目（两处同名，key 互不冲突）。
    expect(within(dialog).getAllByRole("option", { name: /去节点/ }).length).toBe(2);
    // 默认高亮落在最终扁平列表的第一项（最近访问里的第一条）。
    expect(recentOptions[0]?.getAttribute("aria-selected")).toBe("true");

    const input = searchInput();
    // 方向键按扁平顺序移动：第 0 项是最近访问的「去节点」，第 1 项是「去终端」。
    fireEvent.keyDown(input, { key: "ArrowDown" });
    expect(recentOptions[1]?.getAttribute("aria-selected")).toBe("true");
    fireEvent.keyDown(input, { key: "Enter" });
    expect(onNavigate).toHaveBeenCalledWith({ name: "terminals" }, undefined);
    expect(window.localStorage.getItem("luwu.cmdkRecent")).toBe(
      JSON.stringify(["view:terminals", "view:nodes"]),
    );

    // 输入搜索词后不再显示最近访问分组。
    fireEvent.change(input, { target: { value: "节点" } });
    await waitFor(() => expect(within(dialog).queryByRole("group", { name: "最近访问" })).toBeNull());
  });

  it("最近访问读写被截到最多 5 条并去重，坏数据与隐私模式失败不影响面板", async () => {
    window.localStorage.setItem(
      "luwu.cmdkRecent",
      JSON.stringify([
        "view:nodes",
        "view:inbox",
        "view:nodes",
        "view:terminals",
        "view:projects",
        "action:new-project",
        "action:toggle-sidebar",
      ]),
    );
    const { client } = makeClient();
    render(<CommandPalette {...baseProps({ client })} />);
    const dialog = paletteDialog();
    await waitFor(() => expect(within(dialog).getByRole("group", { name: "最近访问" })).toBeTruthy());
    const recent = within(dialog).getByRole("group", { name: "最近访问" });
    const labels = within(recent)
      .getAllByRole("option")
      .map((option) => option.querySelector(".cmdk__label")?.textContent);
    expect(labels).toEqual(["去节点", "去收件箱", "去终端", "去项目", "快速新建项目"]);

    // 坏数据（非数组 / 非法 JSON）静默当作没有最近访问。
    window.localStorage.setItem("luwu.cmdkRecent", "{not-json");
    const broken = render(<CommandPalette {...baseProps({ client, open: true })} />);
    const dialogs = screen.getAllByRole("dialog", { name: "命令面板" });
    expect(within(dialogs[dialogs.length - 1] as HTMLElement).queryByRole("group", { name: "最近访问" })).toBeNull();
    broken.unmount();
  });

  it("没有项目列表时退回当前项目读取任务与 Bot（向后兼容），接口缺失或报错静默降级", async () => {
    const { client, listTasks, listBots } = makeClient({
      tasks: { p1: [makeTask("task-a", "p1", "回退任务")] },
      bots: { p1: [makeBot("bot-a", "p1", "回退 Bot", "codex", "实现")] },
      failBots: true,
    });
    render(
      <CommandPalette {...baseProps({ client, projects: [], activeProjectId: "p1" })} />,
    );
    const dialog = paletteDialog();
    await waitFor(() => expect(within(dialog).getByRole("option", { name: /回退任务/ })).toBeTruthy());
    expect(listTasks).toHaveBeenCalledWith("p1");
    expect(listBots).toHaveBeenCalledWith("p1");
    // listBots 报错时静默降级：任务照常展示，不出现 Bot 条目。
    expect(within(dialog).queryByRole("option", { name: /Bot · 回退 Bot/ })).toBeNull();

    // 客户端完全没有 listTasks / listBots 能力时也不崩，页面与动作条目照常可用。
    const bare = {
      inbox: vi.fn(async () => ({ items: [], cursor: 0 })),
    } as unknown as LuWuClient;
    render(<CommandPalette {...baseProps({ client: bare, projects: [], activeProjectId: "p1" })} />);
    const dialogs = screen.getAllByRole("dialog", { name: "命令面板" });
    const last = dialogs[dialogs.length - 1] as HTMLElement;
    await waitFor(() => expect(within(last).getByRole("option", { name: /去收件箱/ })).toBeTruthy());
    expect(within(last).queryByRole("option", { name: /回退任务/ })).toBeNull();
  });

  it("任务缺少 project_id 时用读取时的项目 id 兜底，执行时仍能切到正确项目", async () => {
    const { client } = makeClient({
      tasks: { p2: [makeTask("task-x", "", "无归属字段")] },
      bots: {},
    });
    const onNavigate = vi.fn();
    render(<CommandPalette {...baseProps({ client, onNavigate, activeProjectId: "p1" })} />);
    const dialog = paletteDialog();
    await waitFor(() =>
      expect(within(dialog).getByRole("option", { name: /无归属字段/ })).toBeTruthy(),
    );
    const option = within(dialog).getByRole("option", { name: /无归属字段/ });
    expect(option.textContent).toContain("数据面");
    fireEvent.change(searchInput(), { target: { value: "无归属字段" } });
    fireEvent.keyDown(searchInput(), { key: "Enter" });
    expect(onNavigate).toHaveBeenCalledWith({ name: "task", taskId: "task-x" }, "p2");
  });

  it("归档任务不进默认搜索结果；归档节点与 Bot 同样不出现（#95）", async () => {
    const nodeView: NodeView = {
      id: "node-live",
      workspace_id: "ws-1",
      display_name: "在岗节点",
      identity_state: "confirmed",
      os: "linux",
      allowed_root: "/srv/luwu",
      revision: 1,
      created_at: 1,
      updated_at: 1,
      endpoints: [],
    };
    const archivedTask: TaskView = { ...makeTask("task-arch", "p1", "归档任务"), state: "archived" };
    const archivedAtTask: TaskView = {
      ...makeTask("task-arch-at", "p1", "带归档时间的任务"),
      archived_at: 5,
    };
    const archivedBot: BotView = {
      ...makeBot("bot-arch", "p1", "归档 Bot", "codex", "实现"),
      archived_at: 3,
    };
    const { client } = makeClient({
      tasks: { p1: [makeTask("task-live", "p1", "在办任务"), archivedTask, archivedAtTask] },
      bots: { p1: [makeBot("bot-a", "p1", "在岗 Bot", "codex", "实现"), archivedBot] },
      nodes: [nodeView, { ...nodeView, id: "node-arch", display_name: "归档节点", archived_at: 4 }],
    });
    render(<CommandPalette {...baseProps({ client })} />);
    const dialog = paletteDialog();
    await waitFor(() => expect(within(dialog).getByRole("option", { name: /在办任务/ })).toBeTruthy());
    expect(within(dialog).getByRole("option", { name: /在岗节点/ })).toBeTruthy();
    expect(within(dialog).getByRole("option", { name: /Bot · 在岗 Bot/ })).toBeTruthy();

    // 归档 = 逻辑删除：默认搜索结果里不出现归档任务 / 节点 / Bot。
    expect(within(dialog).queryByRole("option", { name: /任务 · 归档任务/ })).toBeNull();
    expect(within(dialog).queryByRole("option", { name: /带归档时间的任务/ })).toBeNull();
    expect(within(dialog).queryByRole("option", { name: /节点 · 归档节点/ })).toBeNull();
    expect(within(dialog).queryByRole("option", { name: /Bot · 归档 Bot/ })).toBeNull();

    // 按关键词搜也搜不到归档任务。
    fireEvent.change(searchInput(), { target: { value: "归档任务" } });
    expect(within(dialog).queryByRole("option", { name: /任务 · 归档任务/ })).toBeNull();
  });
});

describe("命令面板接入模态栈（#71 / P1-01）", () => {
  it("打开后焦点在搜索框；Tab / Shift+Tab 在面板内首尾循环不逃逸；关闭后焦点回到打开前的元素", async () => {
    const { client } = makeClient();
    const onClose = vi.fn();
    const outside = document.createElement("button");
    outside.textContent = "页面外层按钮";
    document.body.appendChild(outside);
    outside.focus();

    const view = render(<CommandPalette {...baseProps({ client, onClose })} />);
    const dialog = paletteDialog();
    const input = searchInput();
    await waitFor(() => expect(within(dialog).getByRole("option", { name: /去收件箱/ })).toBeTruthy());

    // 初始焦点在搜索框（容器内首个表单控件）。
    expect(document.activeElement).toBe(input);
    // 保留既有结构契约：cmdk-backdrop / cmdk / cmdk__* 类名与 dialog / listbox / option 角色。
    expect(dialog.className).toBe("cmdk");
    expect(dialog.getAttribute("aria-modal")).toBe("true");
    expect(dialog.closest(".cmdk-backdrop")).toBeTruthy();
    expect(within(dialog).getByRole("listbox", { name: "命令结果" })).toBeTruthy();

    const options = within(dialog).getAllByRole("option");
    const last = options[options.length - 1] as HTMLElement;

    // 最后一项按 Tab：环绕回搜索框，不逃逸到遮罩背后的页面。
    last.focus();
    expect(document.activeElement).toBe(last);
    fireEvent.keyDown(last, { key: "Tab" });
    expect(document.activeElement).toBe(input);

    // 搜索框按 Shift+Tab：环绕到最后一项。
    input.focus();
    fireEvent.keyDown(input, { key: "Tab", shiftKey: true });
    expect(document.activeElement).toBe(last);

    // 焦点在面板内的选项上按 Escape：由模态栈请求关闭。
    fireEvent.keyDown(last, { key: "Escape" });
    expect(onClose).toHaveBeenCalledTimes(1);

    // 真正关闭（open → false）后，焦点自动回到打开面板前的那个元素。
    view.rerender(<CommandPalette {...baseProps({ client, onClose, open: false })} />);
    expect(screen.queryByRole("dialog", { name: "命令面板" })).toBeNull();
    expect(document.activeElement).toBe(outside);

    view.unmount();
    outside.remove();
  });

  it("与 ModalDialog 共用 LIFO 模态栈：命令面板在栈顶时 Escape 只关它，底层弹窗原样保留", async () => {
    const { client } = makeClient();
    const onPaletteClose = vi.fn();
    const onModalClose = vi.fn();
    render(
      <div>
        <ModalDialog open title="底层弹窗" onClose={onModalClose}>
          <button type="button">底层按钮</button>
        </ModalDialog>
        <CommandPalette {...baseProps({ client, onClose: onPaletteClose })} />
      </div>,
    );
    const palette = paletteDialog();
    await waitFor(() => expect(within(palette).getByRole("option", { name: /去收件箱/ })).toBeTruthy());

    // 焦点在面板内的选项上（不走输入框自己的 Escape 分支），交给模态栈判定栈顶。
    const option = within(palette).getAllByRole("option")[0] as HTMLElement;
    option.focus();
    expect(document.activeElement).toBe(option);
    fireEvent.keyDown(option, { key: "Escape" });

    expect(onPaletteClose).toHaveBeenCalledTimes(1);
    expect(onModalClose).not.toHaveBeenCalled();
    expect(screen.getByRole("dialog", { name: "底层弹窗" })).toBeTruthy();
  });
});
