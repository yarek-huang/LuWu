import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type {
  BindingView,
  BotConfigView,
  BotView,
  CapabilityView,
  LuWuClient,
  NodeView,
  ProjectView,
  RepositoryView,
} from "../../api/client";
import { ProjectsPage } from "./ProjectsPage";

/** callsOf 取一次替身调用的实参：类型上替身仍是 LuWuClient，实参要自己收窄。 */
function callsOf(fn: unknown): unknown[][] {
  return (fn as { mock: { calls: unknown[][] } }).mock.calls;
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

const project = (over: Partial<ProjectView> = {}): ProjectView => ({
  id: "proj-1",
  workspace_id: "ws-1",
  owner_actor_id: "act-1",
  name: "控制面",
  revision: 4,
  created_at: Date.UTC(2026, 2, 1, 12, 0, 0),
  updated_at: Date.UTC(2026, 2, 1, 12, 0, 0),
  ...over,
});

const repository = (over: Partial<RepositoryView> = {}): RepositoryView => ({
  id: "repo-1",
  project_id: "proj-1",
  logical_key: "luwu-core",
  default_baseline: "0123456789abcdef0123456789abcdef01234567",
  revision: 1,
  created_at: 1,
  updated_at: 1,
  ...over,
});

const binding = (over: Partial<BindingView> = {}): BindingView => ({
  id: "bind-1",
  project_id: "proj-1",
  repo_id: "repo-1",
  node_id: "node-1",
  canonical_path: "/srv/luwu/core",
  path_key: "k",
  state: "pending",
  observed_head: null,
  observed_dirty: null,
  observed_at: null,
  revision: 2,
  created_at: 1,
  updated_at: 1,
  ...over,
});

const bot = (over: Partial<BotView> = {}): BotView => ({
  id: "bot-1",
  project_id: "proj-1",
  name: "实现 Bot",
  enabled: true,
  max_concurrency: 1,
  current_version_id: "bv-1",
  revision: 5,
  current_version: {
    id: "bv-1",
    bot_id: "bot-1",
    number: 1,
    config: {
      role: "实现工程师",
      scope: ["src"],
      tool: { name: "codex", mode: "interactive-pty" },
      allowed_tools: ["codex"],
      cost_source: { category: "unknown", known: false },
      budget: { input_limit_bytes: 200000, reserved_output_bytes: 40000, reserved_system_bytes: 20000 },
      materials: [],
    },
    content_digest: "abcdef0123456789abcdef0123456789",
    created_by: "act-1",
    created_at: 1,
  },
  created_at: 1,
  updated_at: 1,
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

/** 11 个 Bot 配置项在创建抽屉里的可访问名称（分组见下）。 */
const BOT_CREATE_LABELS = [
  "Bot 名字",
  "并发名额上限",
  "角色",
  "约定（可选）",
  "编程工具名",
  "允许的工具",
  "作用域",
  "输入上限（字节）",
  "预留输出（字节）",
  "预留系统（字节）",
  "成本来源",
];

function makeClient(overrides: Partial<Record<string, unknown>> = {}) {
  const client = {
    listProjects: vi.fn(async () => ({ projects: [project()], workspaceId: "ws-1" })),
    createProject: vi.fn(async (name: string) => project({ id: "proj-2", name, revision: 1 })),
    renameProject: vi.fn(async (id: string, name: string) => project({ id, name, revision: 5 })),
    listRepositories: vi.fn(async () => [repository()]),
    createRepository: vi.fn(async () => repository({ id: "repo-2", logical_key: "luwu-web" })),
    listBindings: vi.fn(async () => [binding()]),
    createBinding: vi.fn(async () => binding({ id: "bind-2", state: "pending" })),
    confirmBinding: vi.fn(async () => binding({ state: "confirmed", observed_head: "a".repeat(40) })),
    listBots: vi.fn(async () => [bot()]),
    createBot: vi.fn(async () => bot({ id: "bot-2", name: "复核 Bot", revision: 1 })),
    createBotVersion: vi.fn(async () => ({ version: bot().current_version!, currentVersionId: "bv-2" })),
    listNodes: vi.fn(async () => [node]),
    ...overrides,
  } as unknown as LuWuClient;
  return client as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
}

/** 进入某个项目的详情（主从双栏默认不自动选中，需要点一下「查看项目」）。 */
async function openFirstProject() {
  fireEvent.click(screen.getByRole("button", { name: "查看项目" }));
  await waitFor(() => expect(screen.getByRole("heading", { name: "控制面" })).toBeTruthy());
}

describe("项目页", () => {
  it("列出项目与修订，新建项目走模态框并在提交后自动选中、收起", async () => {
    let created: ProjectView | null = null;
    const client = makeClient({
      listProjects: vi.fn(async () => ({
        projects: created ? [project(), created] : [project()],
        workspaceId: "ws-1",
      })),
      createProject: vi.fn(async (name: string) => {
        created = project({ id: "proj-2", name, revision: 1 });
        return created;
      }),
    });
    render(<ProjectsPage client={client} />);

    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    expect(screen.getByText("修订 4")).toBeTruthy();
    // 渐进式披露：首屏不铺表单，只有「新建项目」入口。
    expect(screen.queryByLabelText("项目名")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "新建项目" }));
    const dialog = screen.getByRole("dialog", { name: "新建项目" });
    fireEvent.change(within(dialog).getByLabelText("项目名"), { target: { value: "第二个项目" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "创建项目" }));

    await waitFor(() => expect(client.createProject).toHaveBeenCalledWith("第二个项目"));
    await waitFor(() => expect(client.listProjects).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "新建项目" })).toBeNull());

    // 新项目进入列表，并且自动选中：右侧详情切到它，行上的「查看项目」亮起。
    await waitFor(() => expect(screen.getByRole("heading", { name: "第二个项目" })).toBeTruthy());
    const row = within(screen.getByLabelText("项目列表"))
      .getByText("第二个项目")
      .closest("li")!;
    expect(within(row).getByRole("button", { name: "查看项目" }).getAttribute("aria-pressed")).toBe("true");
  });

  it("新建项目弹窗可用 ESC 关闭且不发请求，重开不残留草稿", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "新建项目" }));
    const dialog = screen.getByRole("dialog", { name: "新建项目" });
    fireEvent.change(within(dialog).getByLabelText("项目名"), { target: { value: "写了一半" } });
    fireEvent.keyDown(document, { key: "Escape" });

    expect(screen.queryByRole("dialog", { name: "新建项目" })).toBeNull();
    expect(client.createProject).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "新建项目" }));
    expect((screen.getByLabelText("项目名") as HTMLInputElement).value).toBe("");
  });

  it("改名走模态框，把页面读到的修订交给服务端（If-Match）并在成功后收起", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();

    fireEvent.click(screen.getByRole("button", { name: "改名" }));
    const dialog = screen.getByRole("dialog", { name: "修改项目名称" });
    expect((within(dialog).getByLabelText("新的项目名") as HTMLInputElement).value).toBe("控制面");
    fireEvent.change(within(dialog).getByLabelText("新的项目名"), {
      target: { value: "改名后的项目" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "保存改名" }));

    await waitFor(() =>
      expect(client.renameProject).toHaveBeenCalledWith("proj-1", "改名后的项目", 4),
    );
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "修改项目名称" })).toBeNull(),
    );
    await waitFor(() => expect(client.listProjects).toHaveBeenCalledTimes(2));
  });

  it("改名遇到 409 修订冲突时在弹窗内显示错误码，保留输入且不关闭", async () => {
    const client = makeClient({
      renameProject: vi.fn(async () => {
        throw Object.assign(new Error("修订已变化"), {
          error: { code: "REVISION_CONFLICT", message: "修订已变化", retryable: false },
        });
      }),
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();

    fireEvent.click(screen.getByRole("button", { name: "改名" }));
    const dialog = screen.getByRole("dialog", { name: "修改项目名称" });
    fireEvent.change(within(dialog).getByLabelText("新的项目名"), {
      target: { value: "改名后的项目" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "保存改名" }));

    await waitFor(() => expect(within(dialog).getByRole("alert").textContent).toContain("修订已变化"));
    expect(within(dialog).getByRole("alert").textContent).toContain("REVISION_CONFLICT");
    expect(screen.getByRole("dialog", { name: "修改项目名称" })).toBeTruthy();
    expect((within(dialog).getByLabelText("新的项目名") as HTMLInputElement).value).toBe(
      "改名后的项目",
    );
    expect(client.listProjects).toHaveBeenCalledTimes(1);
  });

  it("项目详情三个子页签（逻辑仓库 / 仓库绑定 / Bot 成员）切换并显示各自数量", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());

    // 主从双栏默认不自动选中，右侧给出选择提示。
    expect(screen.getByText("从左侧选择一个项目")).toBeTruthy();
    expect(screen.queryByLabelText("逻辑仓库")).toBeNull();

    await openFirstProject();
    await waitFor(() => expect(screen.getAllByText("luwu-core").length).toBeGreaterThan(0));

    // 默认停在逻辑仓库页签。
    expect(
      screen.getByRole("button", { name: /逻辑仓库/ }).getAttribute("aria-pressed"),
    ).toBe("true");
    expect(screen.getByLabelText("逻辑仓库")).toBeTruthy();
    expect(within(screen.getByRole("button", { name: /逻辑仓库/ })).getByText("1")).toBeTruthy();
    expect(within(screen.getByRole("button", { name: /仓库绑定/ })).getByText("1")).toBeTruthy();
    expect(within(screen.getByRole("button", { name: /Bot 成员/ })).getByText("1")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /仓库绑定/ }));
    const bindingSection = screen.getByLabelText("仓库绑定");
    expect(screen.queryByLabelText("逻辑仓库")).toBeNull();
    // 绑定区里显示的是人工可读的仓库与节点名，不是裸 id。
    expect(within(bindingSection).getAllByText("luwu-core").length).toBeGreaterThan(0);
    expect(within(bindingSection).getByText("/srv/luwu/core")).toBeTruthy();
    expect(within(bindingSection).getByText("待确认")).toBeTruthy();
    expect(within(bindingSection).getByText("本机")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /Bot 成员/ }));
    const botSection = screen.getByLabelText("Bot 成员");
    expect(within(botSection).getByText("实现 Bot")).toBeTruthy();
    expect(within(botSection).getByText(/第 1 版 · 实现工程师 · codex/)).toBeTruthy();
  });

  it("登记逻辑仓库走弹窗，提交后收起并刷新仓库列表", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    await waitFor(() => expect(screen.getByLabelText("逻辑仓库")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "登记仓库" }));
    const dialog = screen.getByRole("dialog", { name: "登记逻辑仓库" });
    fireEvent.change(within(dialog).getByLabelText("逻辑仓库标识"), {
      target: { value: "luwu-web" },
    });
    fireEvent.change(within(dialog).getByLabelText("默认基线"), {
      target: { value: "0123456789abcdef0123456789abcdef01234567" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "登记仓库" }));

    await waitFor(() =>
      expect(client.createRepository).toHaveBeenCalledWith(
        "proj-1",
        "luwu-web",
        "0123456789abcdef0123456789abcdef01234567",
      ),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "登记逻辑仓库" })).toBeNull());
    await waitFor(() => expect(client.listRepositories).toHaveBeenCalledTimes(2));

    // 默认基线是可选项：留空就原样传空串，不在前端补值。
    fireEvent.click(screen.getByRole("button", { name: "登记仓库" }));
    const again = screen.getByRole("dialog", { name: "登记逻辑仓库" });
    fireEvent.change(within(again).getByLabelText("逻辑仓库标识"), { target: { value: "luwu-cli" } });
    fireEvent.click(within(again).getByRole("button", { name: "登记仓库" }));
    await waitFor(() => expect(client.createRepository).toHaveBeenCalledWith("proj-1", "luwu-cli", ""));
  });

  it("登记仓库绑定走抽屉：ESC 可关闭且不发请求，提交后收起并刷新", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /仓库绑定/ }));
    await waitFor(() => expect(screen.getByLabelText("仓库绑定")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "登记绑定" }));
    let drawer = screen.getByRole("dialog", { name: "登记仓库绑定" });
    fireEvent.change(within(drawer).getByLabelText("绑定的逻辑仓库"), { target: { value: "repo-1" } });
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "登记仓库绑定" })).toBeNull();
    expect(client.createBinding).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "登记绑定" }));
    drawer = screen.getByRole("dialog", { name: "登记仓库绑定" });
    // 重新打开不残留上次草稿。
    expect((within(drawer).getByLabelText("绑定的逻辑仓库") as HTMLSelectElement).value).toBe("");
    fireEvent.change(within(drawer).getByLabelText("绑定的逻辑仓库"), { target: { value: "repo-1" } });
    fireEvent.change(within(drawer).getByLabelText("绑定的节点"), { target: { value: "node-1" } });
    fireEvent.change(within(drawer).getByLabelText("绑定目录"), { target: { value: "/srv/luwu/web" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "登记绑定" }));

    await waitFor(() =>
      expect(client.createBinding).toHaveBeenCalledWith("proj-1", {
        repo_id: "repo-1",
        node_id: "node-1",
        path: "/srv/luwu/web",
        confirmed: false,
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "登记仓库绑定" })).toBeNull());
    await waitFor(() => expect(client.listBindings).toHaveBeenCalledTimes(2));
  });

  it("确认绑定打开人工确认弹窗，保存时带上绑定修订与未提交改动标记", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /仓库绑定/ }));
    await waitFor(() => expect(screen.getByText("/srv/luwu/core")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "确认绑定" }));
    let dialog = screen.getByRole("dialog", { name: "人工确认仓库绑定" });
    expect((within(dialog).getByLabelText("确认的 HEAD") as HTMLInputElement).value).toBe("");
    fireEvent.change(within(dialog).getByLabelText("确认的 HEAD"), {
      target: { value: "b".repeat(40) },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "保存确认" }));

    await waitFor(() =>
      expect(client.confirmBinding).toHaveBeenCalledWith("bind-1", "b".repeat(40), false, 2),
    );
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "人工确认仓库绑定" })).toBeNull(),
    );
    await waitFor(() => expect(client.listBindings).toHaveBeenCalledTimes(2));

    // 第二次勾选「工作区有未提交改动」：dirty 原样为 true，修订仍取页面读到的值。
    fireEvent.click(screen.getByRole("button", { name: "确认绑定" }));
    dialog = screen.getByRole("dialog", { name: "人工确认仓库绑定" });
    fireEvent.change(within(dialog).getByLabelText("确认的 HEAD"), {
      target: { value: "c".repeat(40) },
    });
    fireEvent.click(within(dialog).getByLabelText("工作区有未提交改动"));
    fireEvent.click(within(dialog).getByRole("button", { name: "保存确认" }));
    await waitFor(() =>
      expect(client.confirmBinding).toHaveBeenCalledWith("bind-1", "c".repeat(40), true, 2),
    );
  });

  it("新增 Bot 版本在分组抽屉里预填当前版本，保存时带上 bot 修订", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /Bot 成员/ }));
    await waitFor(() => expect(screen.getByText("实现 Bot")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "新增版本" }));
    const drawer = screen.getByRole("dialog", { name: "实现 Bot · 新增不可变版本" });
    // 版本抽屉只有 9 个配置项：Bot 名字与并发名额属于 Bot 本体，仅创建时出现。
    expect(within(drawer).queryByLabelText("Bot 名字")).toBeNull();
    expect(within(drawer).queryByLabelText("并发名额上限")).toBeNull();
    expect((within(drawer).getByLabelText("角色") as HTMLInputElement).value).toBe("实现工程师");
    expect((within(drawer).getByLabelText("编程工具名") as HTMLInputElement).value).toBe("codex");
    expect((within(drawer).getByLabelText("作用域") as HTMLInputElement).value).toBe("src");

    fireEvent.click(within(drawer).getByRole("button", { name: "保存新版本" }));
    await waitFor(() => expect(client.createBotVersion).toHaveBeenCalled());
    const [botId, config, revision] = callsOf(client.createBotVersion)[0] as [
      string,
      BotConfigView,
      number,
    ];
    expect(botId).toBe("bot-1");
    expect(revision).toBe(5);
    expect(config).toEqual({
      role: "实现工程师",
      scope: ["src"],
      tool: { name: "codex", mode: "interactive-pty" },
      allowed_tools: ["codex"],
      cost_source: { category: "unknown", known: false },
      budget: { input_limit_bytes: 200000, reserved_output_bytes: 40000, reserved_system_bytes: 20000 },
      materials: [],
    });
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: /新增不可变版本/ })).toBeNull(),
    );
    await waitFor(() => expect(client.listBots).toHaveBeenCalledTimes(2));
  });

  it("创建 Bot 抽屉把 11 个配置项分三组，提交时把表单原样发给服务端并收起", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /Bot 成员/ }));
    await waitFor(() => expect(screen.getByText("实现 Bot")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "创建 Bot" }));
    const drawer = screen.getByRole("dialog", { name: "创建 Bot" });
    expect(within(drawer).getByRole("group", { name: "身份与调度" })).toBeTruthy();
    expect(within(drawer).getByRole("group", { name: "编程工具与作用域" })).toBeTruthy();
    expect(within(drawer).getByRole("group", { name: "上下文预算与成本" })).toBeTruthy();
    for (const label of BOT_CREATE_LABELS) {
      expect(within(drawer).getByLabelText(label)).toBeTruthy();
    }
    expect(within(within(drawer).getByRole("group", { name: "身份与调度" })).getByLabelText("并发名额上限")).toBeTruthy();

    fireEvent.change(within(drawer).getByLabelText("Bot 名字"), { target: { value: "复核 Bot" } });
    fireEvent.change(within(drawer).getByLabelText("角色"), { target: { value: "复核者" } });
    fireEvent.change(within(drawer).getByLabelText("编程工具名"), { target: { value: "codex" } });
    fireEvent.change(within(drawer).getByLabelText("成本来源"), { target: { value: "subscription" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "创建 Bot" }));

    await waitFor(() => expect(client.createBot).toHaveBeenCalled());
    const [projectId, input] = callsOf(client.createBot)[0] as [string, Record<string, unknown>];
    expect(projectId).toBe("proj-1");
    expect(input).toEqual({
      name: "复核 Bot",
      max_concurrency: 1,
      enabled: true,
      config: {
        role: "复核者",
        scope: [],
        tool: { name: "codex", mode: "interactive-pty" },
        allowed_tools: ["codex"],
        cost_source: { category: "subscription", known: true },
        budget: { input_limit_bytes: 200000, reserved_output_bytes: 40000, reserved_system_bytes: 20000 },
        materials: [],
      },
    });
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "创建 Bot" })).toBeNull());
    await waitFor(() => expect(client.listBots).toHaveBeenCalledTimes(2));
  });

  it("创建 Bot 被服务端拒绝时，在抽屉内显示错误码并保留输入", async () => {
    const client = makeClient({
      createBot: vi.fn(async () => {
        throw Object.assign(new Error("配置非法"), {
          error: { code: "INVALID_BOT_CONFIG", message: "缺少角色", retryable: false },
        });
      }),
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /Bot 成员/ }));
    await waitFor(() => expect(screen.getByText("实现 Bot")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "创建 Bot" }));
    const drawer = screen.getByRole("dialog", { name: "创建 Bot" });
    fireEvent.change(within(drawer).getByLabelText("Bot 名字"), { target: { value: "缺配置 Bot" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "创建 Bot" }));

    await waitFor(() => expect(within(drawer).getByRole("alert").textContent).toContain("缺少角色"));
    expect(within(drawer).getByRole("alert").textContent).toContain("INVALID_BOT_CONFIG");
    expect(screen.getByRole("dialog", { name: "创建 Bot" })).toBeTruthy();
    expect((within(drawer).getByLabelText("Bot 名字") as HTMLInputElement).value).toBe("缺配置 Bot");
  });

  it("服务端拒绝项目创建时，把原因与错误码显示在弹窗内", async () => {
    const client = makeClient({
      createProject: vi.fn(async () => {
        throw Object.assign(new Error("名字过长"), {
          error: { code: "INVALID_BODY", message: "name 过长", retryable: false },
        });
      }),
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "新建项目" }));
    const dialog = screen.getByRole("dialog", { name: "新建项目" });
    fireEvent.change(within(dialog).getByLabelText("项目名"), { target: { value: "超长名字" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "创建项目" }));

    await waitFor(() => expect(within(dialog).getByRole("alert").textContent).toContain("name 过长"));
    expect(within(dialog).getByRole("alert").textContent).toContain("INVALID_BODY");
    expect(screen.getByRole("dialog", { name: "新建项目" })).toBeTruthy();
  });

  it("搜索按项目名或 ID 过滤列表，归档徽标保留，无匹配与清空都有交代", async () => {
    const client = makeClient({
      listProjects: vi.fn(async () => ({
        projects: [
          project(),
          project({ id: "proj-2", name: "结算网关", revision: 1, archived_at: 1 }),
        ],
        workspaceId: "ws-1",
      })),
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());

    const list = screen.getByLabelText("项目列表");
    expect(within(list).getByText("已归档")).toBeTruthy();

    const search = screen.getByLabelText("搜索项目");
    fireEvent.change(search, { target: { value: "网关" } });
    expect(within(list).getByText("结算网关")).toBeTruthy();
    expect(within(list).queryByText("控制面")).toBeNull();

    fireEvent.change(search, { target: { value: "proj-1" } });
    expect(within(list).getByText("控制面")).toBeTruthy();
    expect(within(list).queryByText("结算网关")).toBeNull();

    fireEvent.change(search, { target: { value: "不存在的项目" } });
    expect(screen.getByText("没有匹配的项目")).toBeTruthy();
    expect(screen.queryByLabelText("项目列表")).toBeNull();

    fireEvent.change(search, { target: { value: "" } });
    const restored = screen.getByLabelText("项目列表");
    expect(within(restored).getByText("结算网关")).toBeTruthy();
    expect(within(restored).getByText("控制面")).toBeTruthy();
  });

  it("主从选中在两个项目间切换，右侧详情跟随，看任务带上所选项目 id", async () => {
    const onOpenTasks = vi.fn();
    const client = makeClient({
      listProjects: vi.fn(async () => ({
        projects: [project(), project({ id: "proj-2", name: "结算网关", revision: 1 })],
        workspaceId: "ws-1",
      })),
    });
    render(<ProjectsPage client={client} onOpenTasks={onOpenTasks} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    expect(screen.getByText("从左侧选择一个项目")).toBeTruthy();

    const rows = within(screen.getByLabelText("项目列表")).getAllByRole("listitem");
    fireEvent.click(within(rows[0]!).getByRole("button", { name: "查看项目" }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "控制面" })).toBeTruthy());
    expect(client.listRepositories).toHaveBeenCalledWith("proj-1");

    fireEvent.click(within(rows[1]!).getByRole("button", { name: "查看项目" }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "结算网关" })).toBeTruthy());
    expect(client.listRepositories).toHaveBeenCalledWith("proj-2");
    expect(within(rows[1]!).getByRole("button", { name: "查看项目" }).getAttribute("aria-pressed")).toBe("true");
    expect(within(rows[0]!).getByRole("button", { name: "查看项目" }).getAttribute("aria-pressed")).toBe("false");

    // 行上的「看任务」直接把那个项目的 id 交给上层（nav.test.tsx 依赖这条路径）。
    fireEvent.click(within(rows[1]!).getByRole("button", { name: "看任务" }));
    expect(onOpenTasks).toHaveBeenCalledWith("proj-2");
  });

  it("项目列表整行点击选中、ArrowDown / ArrowUp 键盘切换，并同步 onSelectProject", async () => {
    const onSelectProject = vi.fn();
    const client = makeClient({
      listProjects: vi.fn(async () => ({
        projects: [project(), project({ id: "proj-2", name: "结算网关", revision: 1 })],
        workspaceId: "ws-1",
      })),
    });
    render(<ProjectsPage client={client} onSelectProject={onSelectProject} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());

    const rows = within(screen.getByLabelText("项目列表")).getAllByRole("listitem");
    expect(rows[0]!.getAttribute("data-selectable-row")).toBe("true");
    expect(rows[0]!.className).toContain("row--selectable");
    expect(rows[0]!.getAttribute("tabIndex")).toBe("0");

    // 点整行标题区域（不是行内按钮）就能选中。
    fireEvent.click(within(rows[0]!).getByText("控制面"));
    await waitFor(() => expect(screen.getByRole("heading", { name: "控制面" })).toBeTruthy());
    expect(onSelectProject).toHaveBeenLastCalledWith("proj-1");
    expect(rows[0]!.className).toContain("row--selected");
    expect(rows[1]!.className).not.toContain("row--selected");

    // 键盘：ArrowDown 到下一行并选中，ArrowUp 回到上一行。
    rows[0]!.focus();
    fireEvent.keyDown(rows[0]!, { key: "ArrowDown" });
    await waitFor(() => expect(screen.getByRole("heading", { name: "结算网关" })).toBeTruthy());
    expect(document.activeElement).toBe(rows[1]);
    expect(onSelectProject).toHaveBeenLastCalledWith("proj-2");
    expect(rows[1]!.className).toContain("row--selected");
    expect(rows[0]!.className).not.toContain("row--selected");

    fireEvent.keyDown(rows[1]!, { key: "ArrowUp" });
    await waitFor(() => expect(onSelectProject).toHaveBeenLastCalledWith("proj-1"));
    expect(document.activeElement).toBe(rows[0]);
    await waitFor(() => expect(screen.getByRole("heading", { name: "控制面" })).toBeTruthy());
  });

  it("带 activeProjectId 与 initialTab 进入时直达该项目对应子页签", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} activeProjectId="proj-1" initialTab="bots" />);

    await waitFor(() => expect(screen.getByRole("heading", { name: "控制面" })).toBeTruthy());
    expect(client.listBots).toHaveBeenCalledWith("proj-1");
    const subTabs = await screen.findByRole("group", { name: "项目子视图" });
    expect(
      within(subTabs).getByRole("button", { name: /Bot 成员/ }).getAttribute("aria-pressed"),
    ).toBe("true");
    await waitFor(() =>
      expect(within(screen.getByLabelText("Bot 成员")).getByText("实现 Bot")).toBeTruthy(),
    );
    expect(screen.queryByLabelText("逻辑仓库")).toBeNull();
    expect(screen.queryByLabelText("仓库绑定")).toBeNull();
  });

  it("仓库绑定里点节点芯片滑出节点速览抽屉，可就地发起观测检查并刷新", async () => {
    const client = makeClient({
      listNodeCapabilities: vi.fn(async () => [capability]),
      nodeCheck: vi.fn(async () => ({
        check: capability,
        trusted: true,
        identity_state: "confirmed",
      })),
    });
    render(<ProjectsPage client={client} activeProjectId="proj-1" initialTab="bindings" />);

    await waitFor(() => expect(screen.getByText("/srv/luwu/core")).toBeTruthy());
    const bindingSection = screen.getByLabelText("仓库绑定");
    await waitFor(() => expect(within(bindingSection).getByText("本机")).toBeTruthy());

    const nodeChip = within(bindingSection)
      .getAllByRole("button", { name: /节点.*本机/ })
      .find((button) => button.className.includes("entity-chip"))!;
    fireEvent.click(nodeChip);

    const drawer = await screen.findByRole("dialog", { name: "节点速览" });
    await waitFor(() => expect(within(drawer).getByText("本机")).toBeTruthy());
    expect(client.listNodeCapabilities).toHaveBeenCalledWith("node-1");
    await waitFor(() => expect(within(drawer).getByText("cap-1")).toBeTruthy());
    expect(within(drawer).getByText("1 / 1 可用")).toBeTruthy();

    const bindingsBefore = callsOf(client.listBindings).length;
    fireEvent.click(within(drawer).getByRole("button", { name: "发起观测检查" }));
    await waitFor(() => expect(client.nodeCheck).toHaveBeenCalledWith("node-1", { mode: "probe" }));
    // 观测后速览重新读取，同时通知外层刷新（项目详情重新读绑定）。
    await waitFor(() => expect(callsOf(client.listBindings).length).toBeGreaterThan(bindingsBefore));
    await waitFor(() => expect(within(drawer).getByText(/已发起观测检查/)).toBeTruthy());

    fireEvent.click(within(drawer).getByRole("button", { name: "关闭" }));
    expect(screen.queryByRole("dialog", { name: "节点速览" })).toBeNull();

    // 仓库芯片同样能滑出逻辑仓库速览。
    const repoChip = within(bindingSection)
      .getAllByRole("button", { name: /逻辑仓库.*luwu-core/ })
      .find((button) => button.className.includes("entity-chip"))!;
    fireEvent.click(repoChip);
    const repoDrawer = await screen.findByRole("dialog", { name: "逻辑仓库速览" });
    await waitFor(() => expect(within(repoDrawer).getByText("luwu-core")).toBeTruthy());
    expect(within(repoDrawer).getByText("repo-1")).toBeTruthy();
  });

  it("项目详情的关键标识都带一键复制，复制内容与显示一致", async () => {
    const writeText = vi.fn(async () => undefined);
    const client = makeClient({
      listBindings: vi.fn(async () => [binding({ observed_head: "abc123def456" })]),
    });

    await withClipboard({ writeText }, async () => {
      render(<ProjectsPage client={client} />);
      await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
      await openFirstProject();
      await waitFor(() => expect(screen.getAllByText("luwu-core").length).toBeGreaterThan(0));

      fireEvent.click(screen.getByRole("button", { name: "复制项目 ID" }));
      expect(writeText).toHaveBeenLastCalledWith("proj-1");

      fireEvent.click(screen.getByRole("button", { name: "复制仓库 ID" }));
      expect(writeText).toHaveBeenLastCalledWith("repo-1");
      fireEvent.click(screen.getByRole("button", { name: "复制默认基线" }));
      expect(writeText).toHaveBeenLastCalledWith("0123456789abcdef0123456789abcdef01234567");

      fireEvent.click(screen.getByRole("button", { name: /仓库绑定/ }));
      await waitFor(() => expect(screen.getByText("/srv/luwu/core")).toBeTruthy());
      fireEvent.click(screen.getByRole("button", { name: "复制绑定路径" }));
      expect(writeText).toHaveBeenLastCalledWith("/srv/luwu/core");
      fireEvent.click(screen.getByRole("button", { name: "复制观测 HEAD" }));
      expect(writeText).toHaveBeenLastCalledWith("abc123def456");
      // 绑定里的仓库 / 节点芯片各带一枚复制按钮（EntityChip 自带）。
      fireEvent.click(screen.getByRole("button", { name: "复制 luwu-core ID" }));
      expect(writeText).toHaveBeenLastCalledWith("repo-1");
      fireEvent.click(screen.getByRole("button", { name: "复制 本机 ID" }));
      expect(writeText).toHaveBeenLastCalledWith("node-1");

      fireEvent.click(screen.getByRole("button", { name: /Bot 成员/ }));
      await waitFor(() => expect(screen.getByText("实现 Bot")).toBeTruthy());
      fireEvent.click(screen.getByRole("button", { name: "复制 Bot ID" }));
      expect(writeText).toHaveBeenLastCalledWith("bot-1");
    });
  });

  it("登记仓库与登记绑定的字段 ⓘ 展示约束与示例，示例旁复制按钮写入剪贴板", async () => {
    const writeText = vi.fn(async () => undefined);
    const client = makeClient();
    await withClipboard({ writeText }, async () => {
      render(<ProjectsPage client={client} />);
      await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
      await openFirstProject();
      await waitFor(() => expect(screen.getByLabelText("逻辑仓库")).toBeTruthy());

      // 登记逻辑仓库：标识与默认基线的说明、约束与示例。
      fireEvent.click(screen.getByRole("button", { name: "登记仓库" }));
      const repoDialog = screen.getByRole("dialog", { name: "登记逻辑仓库" });
      fireEvent.click(within(repoDialog).getByRole("button", { name: "逻辑仓库标识填写说明" }));
      let popover = screen.getByRole("region", { name: "逻辑仓库标识填写说明" });
      expect(within(popover).getByText("同一项目内唯一")).toBeTruthy();
      expect(within(popover).getByText("luwu-core")).toBeTruthy();
      fireEvent.click(within(popover).getByRole("button", { name: /复制示例.*luwu-core/ }));
      expect(writeText).toHaveBeenLastCalledWith("luwu-core");

      fireEvent.click(within(repoDialog).getByRole("button", { name: "默认基线（可选）填写说明" }));
      popover = screen.getByRole("region", { name: "默认基线（可选）填写说明" });
      expect(within(popover).getByText(/40 位十六进制/)).toBeTruthy();
      // 第一条说明浮层在点开第二个时自动收起。
      expect(screen.queryByRole("region", { name: "逻辑仓库标识填写说明" })).toBeNull();
      fireEvent.keyDown(document, { key: "Escape" });
      expect(screen.queryByRole("region", { name: "默认基线（可选）填写说明" })).toBeNull();
      expect(screen.getByRole("dialog", { name: "登记逻辑仓库" })).toBeTruthy();
      fireEvent.click(within(repoDialog).getByRole("button", { name: "取消" }));

      // 登记仓库绑定抽屉：三个字段的说明与目录示例。
      fireEvent.click(screen.getByRole("button", { name: /仓库绑定/ }));
      await waitFor(() => expect(screen.getByLabelText("仓库绑定")).toBeTruthy());
      fireEvent.click(screen.getByRole("button", { name: "登记绑定" }));
      const drawer = screen.getByRole("dialog", { name: "登记仓库绑定" });
      fireEvent.click(within(drawer).getByRole("button", { name: "节点上的目录填写说明" }));
      popover = screen.getByRole("region", { name: "节点上的目录填写说明" });
      expect(within(popover).getByText(/必须在节点的允许根目录内/)).toBeTruthy();
      expect(within(popover).getByText("/srv/luwu/core")).toBeTruthy();
      fireEvent.click(within(popover).getByRole("button", { name: /复制示例.*\/srv\/luwu\/core/ }));
      expect(writeText).toHaveBeenLastCalledWith("/srv/luwu/core");
      // 第一次 Escape 只关浮层，抽屉仍在。
      fireEvent.keyDown(document, { key: "Escape" });
      expect(screen.queryByRole("region", { name: "节点上的目录填写说明" })).toBeNull();
      expect(screen.getByRole("dialog", { name: "登记仓库绑定" })).toBeTruthy();
    });
  });

  it("人工确认绑定：「工作区有未提交改动」的 ⓘ 只开说明，不误切复选框", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /仓库绑定/ }));
    await waitFor(() => expect(screen.getByText("/srv/luwu/core")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "确认绑定" }));
    const dialog = screen.getByRole("dialog", { name: "人工确认仓库绑定" });
    const checkbox = within(dialog).getByLabelText("工作区有未提交改动") as HTMLInputElement;
    expect(checkbox.checked).toBe(false);

    fireEvent.click(within(dialog).getByRole("button", { name: "工作区有未提交改动填写说明" }));
    const popover = screen.getByRole("region", { name: "工作区有未提交改动填写说明" });
    expect(within(popover).getByText(/如实登记工作区是否有未提交改动/)).toBeTruthy();
    // 点 ⓘ 不会顺带切换勾选态；Escape 只关浮层不关弹窗，仍不勾选。
    expect(checkbox.checked).toBe(false);
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("region", { name: "工作区有未提交改动填写说明" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "人工确认仓库绑定" })).toBeTruthy();
    expect(checkbox.checked).toBe(false);

    // 复选框本身仍能正常勾选。
    fireEvent.click(checkbox);
    expect(checkbox.checked).toBe(true);
  });

  it("创建 Bot 抽屉的字段 ⓘ 展示说明与示例，抽屉内仍能按标签命中输入控件", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /Bot 成员/ }));
    await waitFor(() => expect(screen.getByText("实现 Bot")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "创建 Bot" }));
    const drawer = screen.getByRole("dialog", { name: "创建 Bot" });

    fireEvent.click(within(drawer).getByRole("button", { name: "编程工具名填写说明" }));
    const popover = screen.getByRole("region", { name: "编程工具名填写说明" });
    expect(within(popover).getByText("codex")).toBeTruthy();
    expect(within(popover).getByText("claude")).toBeTruthy();
    expect(within(popover).getByText("pi")).toBeTruthy();
    // 第一次 Escape 只关浮层，不关创建 Bot 抽屉。
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("region", { name: "编程工具名填写说明" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "创建 Bot" })).toBeTruthy();

    // 其余字段的 ⓘ 也可用；并发名额说明给出正整数约束，成本来源说明「未知」不会记成零成本。
    fireEvent.click(within(drawer).getByRole("button", { name: "并发名额上限填写说明" }));
    expect(within(screen.getByRole("region", { name: "并发名额上限填写说明" })).getByText("正整数")).toBeTruthy();
    fireEvent.click(within(drawer).getByRole("button", { name: "成本来源填写说明" }));
    const costPopover = screen.getByRole("region", { name: "成本来源填写说明" });
    expect(within(costPopover).getByText(/不会记成零成本/)).toBeTruthy();

    // 带 ⓘ 的字段不破坏 getByLabelText 命中输入控件。
    expect((within(drawer).getByLabelText("编程工具名") as HTMLInputElement).placeholder).toContain("codex");
    expect((within(drawer).getByLabelText("Bot 名字") as HTMLInputElement).placeholder).toContain("实现 Bot");
  });

  it("修改项目名称弹窗的「新的项目名」ⓘ 说明 If-Match 防覆盖，输入框仍可用", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();

    fireEvent.click(screen.getByRole("button", { name: "改名" }));
    const dialog = screen.getByRole("dialog", { name: "修改项目名称" });
    fireEvent.click(within(dialog).getByRole("button", { name: "新的项目名填写说明" }));
    const popover = screen.getByRole("region", { name: "新的项目名填写说明" });
    expect(within(popover).getByText(/If-Match/)).toBeTruthy();
    expect(within(popover).getByText(/修订冲突/)).toBeTruthy();

    const input = within(dialog).getByLabelText("新的项目名") as HTMLInputElement;
    fireEvent.change(input, { target: { value: "控制面 v2" } });
    expect(input.value).toBe("控制面 v2");
  });
});
