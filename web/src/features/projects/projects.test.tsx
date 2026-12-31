import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";

import type {
  BindingView,
  BotConfigView,
  BotView,
  CapabilityView,
  LuWuClient,
  MaterialInput,
  MaterialView,
  NodeView,
  ProjectView,
  RepositoryAliasView,
  RepositoryView,
} from "../../api/client";
import { BindingQuickCreateDialog, BotQuickCreateDialog } from "../tasks/QuickCreateDrawers";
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

/** Agent 预设表单的可访问名称（#105）：三个字节预算输入已从界面移除。 */
const BOT_CREATE_LABELS = [
  "预设名字",
  "角色",
  "编程工具",
  "Soul（行为设定）",
  "并发名额上限",
  "成本来源",
  "允许的工具",
  "作用域",
];

/** 已确认身份、带可信能力快照的节点：Agent 预设的「可用」与工具候选只认它。 */
const confirmedNode = (over: Partial<NodeView> = {}): NodeView => ({
  ...node,
  identity_state: "confirmed",
  trusted_capability_snapshot_id: "cap-1",
  ...over,
});

/** piCapability 是一份可信快照：只装了 pi（以及一个不可用的 broken）。 */
const piCapability: CapabilityView = {
  ...capability,
  id: "cap-pi",
  tools: [
    { name: "pi", version: "0.9", available: true },
    { name: "broken", version: "0.1", available: false },
  ],
};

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
    listNodeCapabilities: vi.fn(async () => [capability]),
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

  it("新建项目弹窗可用 ESC 关闭且不发请求，重开不残留草稿（有输入时先弹脏表单确认条）", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "新建项目" }));
    const dialog = screen.getByRole("dialog", { name: "新建项目" });
    fireEvent.change(within(dialog).getByLabelText("项目名"), { target: { value: "写了一半" } });
    fireEvent.keyDown(document, { key: "Escape" });

    // 已输入未提交：Escape 先展开「表单有未保存的改动」确认条（#72 P1-04）。
    expect(screen.getByRole("dialog", { name: "新建项目" })).toBeTruthy();
    expect(screen.getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(screen.getByRole("button", { name: "放弃更改并关闭" }));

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

  it("项目详情三个子页签（逻辑仓库 / 仓库绑定 / Agent 预设）切换并显示各自数量", async () => {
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
    expect(within(screen.getByRole("button", { name: /Agent 预设/ })).getByText("1")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /仓库绑定/ }));
    const bindingSection = screen.getByLabelText("仓库绑定");
    expect(screen.queryByLabelText("逻辑仓库")).toBeNull();
    // 绑定区里显示的是人工可读的仓库与节点名，不是裸 id。
    expect(within(bindingSection).getAllByText("luwu-core").length).toBeGreaterThan(0);
    expect(within(bindingSection).getByText("/srv/luwu/core")).toBeTruthy();
    expect(within(bindingSection).getByText("待确认")).toBeTruthy();
    expect(within(bindingSection).getByText("本机")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /Agent 预设/ }));
    const botSection = screen.getByLabelText("Agent 预设");
    expect(within(botSection).getAllByText("实现 Bot")[0]!).toBeTruthy();
    // 列表 + 详情：详情里显示角色与编程工具（不是版本号 / 摘要哈希）。
    const detail = within(botSection).getByLabelText("预设详情：实现 Bot");
    expect(within(detail).getByText("实现工程师")).toBeTruthy();
    expect(within(detail).getByText("codex")).toBeTruthy();
    expect(within(botSection).queryByText(/第 1 版/)).toBeNull();
    expect(within(botSection).queryByText(/修订/)).toBeNull();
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

  it("登记仓库绑定走抽屉：ESC 可关闭且不发请求（有输入时先确认放弃），提交后收起并刷新", async () => {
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
    // 已输入未提交：先展开脏表单确认条，确认放弃才关闭（#72 P1-04）。
    expect(screen.getByRole("dialog", { name: "登记仓库绑定" })).toBeTruthy();
    expect(screen.getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(screen.getByRole("button", { name: "放弃更改并关闭" }));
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

  it("编辑预设：抽屉预填当前配置，改 Soul 后保存走不可变版本并带上修订；界面不出现版本号 / 摘要", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /Agent 预设/ }));
    await waitFor(() => expect(screen.getAllByText("实现 Bot").length).toBeGreaterThan(0));

    const section = screen.getByLabelText("Agent 预设");
    expect(within(section).queryByRole("button", { name: "新增版本" })).toBeNull();
    expect(within(section).queryByText(/版本摘要/)).toBeNull();
    expect(within(section).queryByText(/修订 \d/)).toBeNull();

    fireEvent.click(within(section).getByRole("button", { name: "编辑" }));
    const drawer = screen.getByRole("dialog", { name: "实现 Bot · 编辑预设" });
    // 编辑抽屉只有配置项：预设名字与并发名额属于预设本体，仅新建时出现。
    expect(within(drawer).queryByLabelText("预设名字")).toBeNull();
    expect(within(drawer).queryByLabelText("并发名额上限")).toBeNull();
    expect((within(drawer).getByLabelText("角色") as HTMLInputElement).value).toBe("实现工程师");
    expect((within(drawer).getByLabelText("编程工具") as HTMLSelectElement).value).toBe("codex");
    expect((within(drawer).getByLabelText("作用域") as HTMLInputElement).value).toBe("src");
    expect((within(drawer).getByLabelText("Soul（行为设定）") as HTMLTextAreaElement).value).toBe("");

    fireEvent.change(within(drawer).getByLabelText("Soul（行为设定）"), {
      target: { value: "## 做事原则\n- 先补测试再交付" },
    });
    fireEvent.click(within(drawer).getByRole("button", { name: "保存" }));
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
      conventions: "## 做事原则\n- 先补测试再交付",
    });
    await waitFor(() => expect(screen.queryByRole("dialog", { name: /编辑预设/ })).toBeNull());
    await waitFor(() => expect(client.listBots).toHaveBeenCalledTimes(2));
  });

  it("新建预设抽屉：工具下拉只列已安装工具、Soul 多行可预览、没有字节预算输入", async () => {
    const client = makeClient({
      listNodes: vi.fn(async () => [confirmedNode()]),
      listNodeCapabilities: vi.fn(async () => [
        { ...piCapability, tools: [...piCapability.tools, { name: "goose", version: "0.5", available: true }] },
      ]),
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /Agent 预设/ }));
    await waitFor(() => expect(screen.getAllByText("实现 Bot").length).toBeGreaterThan(0));

    fireEvent.click(screen.getByRole("button", { name: /新建预设/ }));
    const drawer = screen.getByRole("dialog", { name: "新建 Agent 预设" });
    expect(within(drawer).getByRole("group", { name: "身份" })).toBeTruthy();
    expect(within(drawer).getByRole("group", { name: "编程工具" })).toBeTruthy();
    expect(within(drawer).getByRole("group", { name: "Soul（行为设定）" })).toBeTruthy();
    for (const label of BOT_CREATE_LABELS) {
      expect(within(drawer).getByLabelText(label)).toBeTruthy();
    }
    // 三个字节预算输入已从界面消失。
    expect(within(drawer).queryByLabelText("输入上限（字节）")).toBeNull();
    expect(within(drawer).queryByLabelText("预留输出（字节）")).toBeNull();
    expect(within(drawer).queryByLabelText("预留系统（字节）")).toBeNull();

    // 工具下拉只列已安装的可用工具（带可用机器），未安装的 codex / claude 与不可用的 broken 都不在。
    const toolSelect = within(drawer).getByLabelText("编程工具") as HTMLSelectElement;
    await waitFor(() => expect(toolSelect.value).toBe("pi"));
    const optionTexts = Array.from(toolSelect.querySelectorAll("option")).map((o) => o.textContent ?? "");
    expect(optionTexts.some((text) => text.includes("pi") && text.includes("本机"))).toBe(true);
    expect(optionTexts.some((text) => text.includes("goose"))).toBe(true);
    expect(optionTexts.some((text) => text.includes("codex"))).toBe(false);
    expect(optionTexts.some((text) => text.includes("claude"))).toBe(false);
    expect(optionTexts.some((text) => text.includes("broken"))).toBe(false);

    // 核心三项没填齐之前不给提交。
    const submit = within(drawer).getByRole("button", { name: "创建预设" }) as HTMLButtonElement;
    expect(submit.disabled).toBe(true);
    fireEvent.change(within(drawer).getByLabelText("预设名字"), { target: { value: "复核预设" } });
    expect(submit.disabled).toBe(true);
    fireEvent.change(within(drawer).getByLabelText("角色"), { target: { value: "复核者" } });
    expect(submit.disabled).toBe(false);
    fireEvent.change(toolSelect, { target: { value: "goose" } });
    fireEvent.change(within(drawer).getByLabelText("成本来源"), { target: { value: "subscription" } });

    // Soul 是多行 textarea，默认给了 Markdown 模板；预览渲染标题 / 列表 / 粗体 / 行内代码。
    const soul = within(drawer).getByLabelText("Soul（行为设定）") as HTMLTextAreaElement;
    expect(soul.tagName).toBe("TEXTAREA");
    expect(soul.value).toContain("## 做事原则");
    fireEvent.change(soul, {
      target: { value: "# 总则\n## 做事原则\n- **先读**任务与 `验收标准`\n### 交付\n- 说明改了什么" },
    });
    fireEvent.click(within(drawer).getByRole("button", { name: "预览 Markdown" }));
    const preview = within(drawer).getByLabelText("Soul Markdown 预览");
    expect(within(preview).getByText("总则")).toBeTruthy();
    expect(within(preview).getByText("先读")).toBeTruthy();
    expect(within(preview).getByText("验收标准").tagName).toBe("CODE");
    expect(within(preview).getByText("交付")).toBeTruthy();
    expect(within(preview).getByText("说明改了什么")).toBeTruthy();
    expect(preview.querySelectorAll("li")).toHaveLength(2);

    fireEvent.click(submit);
    await waitFor(() => expect(client.createBot).toHaveBeenCalled());
    const [projectId, input] = callsOf(client.createBot)[0] as [string, Record<string, unknown>];
    expect(projectId).toBe("proj-1");
    expect(input).toEqual({
      name: "复核预设",
      max_concurrency: 1,
      enabled: true,
      config: {
        role: "复核者",
        scope: [],
        tool: { name: "goose", mode: "interactive-pty" },
        allowed_tools: ["goose"],
        cost_source: { category: "subscription", known: true },
        budget: { input_limit_bytes: 200000, reserved_output_bytes: 40000, reserved_system_bytes: 20000 },
        materials: [],
        conventions: "# 总则\n## 做事原则\n- **先读**任务与 `验收标准`\n### 交付\n- 说明改了什么",
      },
    });
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "新建 Agent 预设" })).toBeNull());
    await waitFor(() => expect(client.listBots).toHaveBeenCalledTimes(2));
  });

  it("新建预设被服务端拒绝时，在抽屉内显示错误码并保留输入", async () => {
    const client = makeClient({
      listNodes: vi.fn(async () => [confirmedNode()]),
      listNodeCapabilities: vi.fn(async () => [piCapability]),
      createBot: vi.fn(async () => {
        throw Object.assign(new Error("配置非法"), {
          error: { code: "INVALID_BOT_CONFIG", message: "缺少角色", retryable: false },
        });
      }),
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /Agent 预设/ }));
    await waitFor(() => expect(screen.getAllByText("实现 Bot").length).toBeGreaterThan(0));

    fireEvent.click(screen.getByRole("button", { name: /新建预设/ }));
    const drawer = screen.getByRole("dialog", { name: "新建 Agent 预设" });
    fireEvent.change(within(drawer).getByLabelText("预设名字"), { target: { value: "缺配置预设" } });
    fireEvent.change(within(drawer).getByLabelText("角色"), { target: { value: "实现工程师" } });
    await waitFor(() =>
      expect((within(drawer).getByLabelText("编程工具") as HTMLSelectElement).value).toBe("pi"),
    );
    fireEvent.click(within(drawer).getByRole("button", { name: "创建预设" }));

    await waitFor(() => expect(within(drawer).getByRole("alert").textContent).toContain("缺少角色"));
    expect(within(drawer).getByRole("alert").textContent).toContain("INVALID_BOT_CONFIG");
    expect(screen.getByRole("dialog", { name: "新建 Agent 预设" })).toBeTruthy();
    expect((within(drawer).getByLabelText("预设名字") as HTMLInputElement).value).toBe("缺配置预设");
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
      within(subTabs).getByRole("button", { name: /Agent 预设/ }).getAttribute("aria-pressed"),
    ).toBe("true");
    await waitFor(() =>
      expect(within(screen.getByLabelText("Agent 预设")).getAllByText("实现 Bot")[0]!).toBeTruthy(),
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

      fireEvent.click(screen.getByRole("button", { name: /Agent 预设/ }));
      await waitFor(() => expect(screen.getAllByText("实现 Bot").length).toBeGreaterThan(0));
      fireEvent.click(screen.getByRole("button", { name: "复制预设 ID" }));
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

  it("新建预设抽屉的字段 ⓘ 展示说明与示例，抽屉内仍能按标签命中输入控件", async () => {
    const client = makeClient({
      listNodes: vi.fn(async () => [confirmedNode()]),
      listNodeCapabilities: vi.fn(async () => [piCapability]),
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /Agent 预设/ }));
    await waitFor(() => expect(screen.getAllByText("实现 Bot").length).toBeGreaterThan(0));

    fireEvent.click(screen.getByRole("button", { name: /新建预设/ }));
    const drawer = screen.getByRole("dialog", { name: "新建 Agent 预设" });

    fireEvent.click(within(drawer).getByRole("button", { name: "编程工具填写说明" }));
    const popover = screen.getByRole("region", { name: "编程工具填写说明" });
    expect(within(popover).getByText(/只列可信能力快照里 available=true 的工具/)).toBeTruthy();
    // 第一次 Escape 只关浮层，不关新建预设抽屉。
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("region", { name: "编程工具填写说明" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "新建 Agent 预设" })).toBeTruthy();

    // 其余字段的 ⓘ 也可用；并发名额说明给出正整数约束，成本来源说明「未知」不会记成零成本。
    fireEvent.click(within(drawer).getByRole("button", { name: "并发名额上限填写说明" }));
    expect(within(screen.getByRole("region", { name: "并发名额上限填写说明" })).getByText("正整数")).toBeTruthy();
    fireEvent.click(within(drawer).getByRole("button", { name: "成本来源填写说明" }));
    const costPopover = screen.getByRole("region", { name: "成本来源填写说明" });
    expect(within(costPopover).getByText(/不会记成零成本/)).toBeTruthy();
    fireEvent.click(within(drawer).getByRole("button", { name: "Soul（行为设定）填写说明" }));
    const soulPopover = screen.getByRole("region", { name: "Soul（行为设定）填写说明" });
    expect(within(soulPopover).getByText(/多行 Markdown/)).toBeTruthy();

    // 带 ⓘ 的字段不破坏 getByLabelText 命中输入控件。
    expect((within(drawer).getByLabelText("预设名字") as HTMLInputElement).placeholder).toContain("通用开发");
    expect(within(drawer).getByLabelText("Soul（行为设定）").tagName).toBe("TEXTAREA");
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

const material = (over: Partial<MaterialView> = {}): MaterialView => ({
  id: "mat-1",
  project_id: "proj-1",
  scope: "project",
  name: "接口约定",
  source_ref: "docs/contract.md",
  sensitivity: "normal",
  current_revision: 1,
  version: {
    revision: 1,
    content_digest: "a".repeat(64),
    byte_size: 120,
    blob_ref: "blob-1",
    note: "v1",
    confirmed_by: "act-1",
    created_at: 1,
    authorized: true,
  },
  created_at: 1,
  updated_at: 1,
  ...over,
});

describe("项目就绪跑道（#68）", () => {
  it("四步全缺时默认展开：给出计数摘要、刻度与就地动作按钮，可一键收起再展开", async () => {
    const client = makeClient({
      listNodes: vi.fn(async () => [node]),
      listRepositories: vi.fn(async () => [] as RepositoryView[]),
      listBindings: vi.fn(async () => [] as BindingView[]),
      listBots: vi.fn(async () => [] as BotView[]),
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();

    const section = await screen.findByLabelText("项目就绪进度");
    await waitFor(() => expect(within(section).getByText("已完成 0/4 步")).toBeTruthy());
    const steps = within(section).getByRole("list", { name: "就绪步骤" });
    const items = within(steps).getAllByRole("listitem");
    expect(items).toHaveLength(4);
    expect(steps.querySelectorAll(".tick--pending")).toHaveLength(4);
    expect(steps.querySelectorAll(".tick--ok")).toHaveLength(0);

    // 每一步都有计数摘要与可执行的就地动作 / 提示。
    expect(within(steps).getByText("0/1 台节点身份已确认")).toBeTruthy();
    expect(
      within(steps).getByText("到「节点」页发起观测检查并确认身份后，再刷新这里。"),
    ).toBeTruthy();
    expect(within(steps).getByText("还没有登记逻辑仓库")).toBeTruthy();
    expect(within(steps).getByText("还没有仓库绑定")).toBeTruthy();
    expect(within(steps).getByText("还没有 Bot")).toBeTruthy();

    // 一键就地动作：直接切到对应子页签。
    fireEvent.click(within(steps).getByRole("button", { name: "去登记仓库" }));
    expect(screen.getByRole("button", { name: /逻辑仓库/ }).getAttribute("aria-pressed")).toBe("true");
    fireEvent.click(within(steps).getByRole("button", { name: "去确认绑定" }));
    expect(screen.getByRole("button", { name: /仓库绑定/ }).getAttribute("aria-pressed")).toBe("true");
    expect(screen.getByLabelText("仓库绑定")).toBeTruthy();
    fireEvent.click(within(steps).getByRole("button", { name: "去准备 Bot" }));
    expect(screen.getByRole("button", { name: /Agent 预设/ }).getAttribute("aria-pressed")).toBe("true");
    expect(screen.getByLabelText("Agent 预设")).toBeTruthy();

    // 收起引导：步骤清单消失，按钮变成「展开就绪引导」；再点恢复。
    const collapse = within(section).getByRole("button", { name: "收起引导" });
    expect(collapse.getAttribute("aria-expanded")).toBe("true");
    fireEvent.click(collapse);
    expect(within(section).queryByRole("list", { name: "就绪步骤" })).toBeNull();
    const expand = within(section).getByRole("button", { name: "展开就绪引导" });
    expect(expand.getAttribute("aria-expanded")).toBe("false");
    fireEvent.click(expand);
    expect(within(section).getByRole("list", { name: "就绪步骤" })).toBeTruthy();
  });

  it("有节点但尚未观测确认时给出刷新动作，刷新会重新读取节点", async () => {
    let identity: string = "unverified";
    const listNodes = vi.fn(async () => [{ ...node, identity_state: identity }]);
    const client = makeClient({ listNodes });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();

    const section = await screen.findByLabelText("项目就绪进度");
    const steps = await within(section).findByRole("list", { name: "就绪步骤" });
    expect(within(steps).getByText("0/1 台节点身份已确认")).toBeTruthy();
    expect(
      within(steps).getByText("到「节点」页发起观测检查并确认身份后，再刷新这里。"),
    ).toBeTruthy();

    identity = "confirmed";
    const before = listNodes.mock.calls.length;
    fireEvent.click(within(steps).getByRole("button", { name: "刷新就绪状态" }));
    await waitFor(() => expect(listNodes.mock.calls.length).toBeGreaterThan(before));
    await waitFor(() => expect(within(section).getByText("1/1 台节点身份已确认")).toBeTruthy());
  });

  it("四步全齐时默认浓缩为一行带 .tick--ok 的摘要，可展开逐项查看", async () => {
    const client = makeClient({
      listNodes: vi.fn(async () => [{ ...node, identity_state: "confirmed" }]),
      listRepositories: vi.fn(async () => [repository()]),
      listBindings: vi.fn(async () => [binding({ state: "confirmed" })]),
      listBots: vi.fn(async () => [bot()]),
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();

    const section = await screen.findByLabelText("项目就绪进度");
    await waitFor(() =>
      expect(within(section).getByText(/四步就绪：可信节点、逻辑仓库、已确认绑定、可用 Bot 均已就绪/)).toBeTruthy(),
    );
    // 默认收起为一行摘要：带 .tick--ok，不展开步骤清单。
    expect(section.querySelector(".tick--ok")).toBeTruthy();
    expect(within(section).queryByRole("list", { name: "就绪步骤" })).toBeNull();
    const expand = within(section).getByRole("button", { name: "展开就绪引导" });
    expect(expand.getAttribute("aria-expanded")).toBe("false");

    fireEvent.click(expand);
    const steps = within(section).getByRole("list", { name: "就绪步骤" });
    expect(within(steps).getAllByRole("listitem")).toHaveLength(4);
    expect(steps.querySelectorAll(".tick--ok")).toHaveLength(4);
    expect(within(steps).queryByRole("button", { name: "去登记仓库" })).toBeNull();
    expect(within(steps).getByText("已确认 1/1 条绑定")).toBeTruthy();
    expect(within(steps).getByText("可用 Bot 1/1 个")).toBeTruthy();
  });

  it("只有部分就绪时展示已完成计数与未完成步骤的刻度", async () => {
    const client = makeClient({
      listNodes: vi.fn(async () => [{ ...node, identity_state: "confirmed" }]),
      listRepositories: vi.fn(async () => [repository()]),
      listBindings: vi.fn(async () => [binding({ state: "pending" })]),
      listBots: vi.fn(async () => [bot()]),
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();

    const section = await screen.findByLabelText("项目就绪进度");
    await waitFor(() => expect(within(section).getByText("已完成 3/4 步")).toBeTruthy());
    const steps = within(section).getByRole("list", { name: "就绪步骤" });
    expect(steps.querySelectorAll(".tick--ok")).toHaveLength(3);
    expect(steps.querySelectorAll(".tick--pending")).toHaveLength(1);
    expect(within(steps).getByText("已确认 0/1 条绑定")).toBeTruthy();
    expect(within(steps).getByRole("button", { name: "去确认绑定" })).toBeTruthy();
  });
});

describe("项目材料页签（#68）", () => {
  it("列出普通与敏感材料，支持登记、追加版本以及敏感材料授予 / 撤回读取授权", async () => {
    const store: MaterialView[] = [
      material(),
      material({
        id: "mat-2",
        name: "密钥清单",
        scope: "bot",
        sensitivity: "sensitive",
        current_revision: 2,
        version: {
          revision: 2,
          content_digest: "b".repeat(64),
          byte_size: 256,
          blob_ref: "blob-2",
          note: "第二次修订",
          confirmed_by: "act-1",
          created_at: 2,
          authorized: false,
        },
      }),
    ];
    const clone = (m: MaterialView): MaterialView => ({
      ...m,
      version: m.version ? { ...m.version } : m.version,
    });
    const listMaterials = vi.fn(async () => store.map(clone));
    const createMaterial = vi.fn(async (_projectId: string, input: MaterialInput) => {
      const created = material({
        id: "mat-3",
        name: input.name,
        scope: input.scope ?? "project",
        sensitivity: input.sensitivity ?? "normal",
        source_ref: input.source_ref ?? "",
        current_revision: 1,
        version: {
          revision: 1,
          content_digest: "c".repeat(64),
          byte_size: input.content.length,
          blob_ref: "blob-3",
          note: input.note ?? "",
          confirmed_by: "act-1",
          created_at: 3,
          authorized: input.sensitivity !== "sensitive",
        },
      });
      store.push(created);
      return clone(created);
    });
    const createMaterialVersion = vi.fn(
      async (materialId: string, input: { content: string; note?: string }, revision: number) => {
        const found = store.find((m) => m.id === materialId)!;
        found.current_revision = revision + 1;
        found.version = {
          revision: revision + 1,
          content_digest: "d".repeat(64),
          byte_size: input.content.length,
          blob_ref: "blob-4",
          note: input.note ?? "",
          confirmed_by: "act-1",
          created_at: 4,
          authorized: false,
        };
        return { materialId, currentRevision: revision + 1, version: found.version };
      },
    );
    const authorizeMaterialVersion = vi.fn(
      async (materialId: string, revision: number, input: { granted: boolean; reason?: string }) => {
        const found = store.find((m) => m.id === materialId)!;
        if (found.version) found.version.authorized = input.granted;
        return { material_id: materialId, revision, authorized: input.granted };
      },
    );
    const client = makeClient({
      listMaterials,
      createMaterial,
      createMaterialVersion,
      authorizeMaterialVersion,
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();

    // 第 4 个子页签带数量角标。
    const tabButton = await screen.findByRole("button", { name: /项目材料/ });
    await waitFor(() => expect(within(tabButton).getByText("2")).toBeTruthy());
    fireEvent.click(tabButton);
    const section = screen.getByLabelText("项目材料");

    const rows = within(section).getAllByRole("listitem");
    expect(rows).toHaveLength(2);
    // 普通材料：作用域、敏感度徽标、版本、摘要与字节数，默认可用。
    expect(within(rows[0]!).getByText("接口约定")).toBeTruthy();
    expect(within(rows[0]!).getByText("普通")).toBeTruthy();
    expect(within(rows[0]!).getByText("项目")).toBeTruthy();
    expect(within(rows[0]!).getByText("第 1 版")).toBeTruthy();
    expect(within(rows[0]!).getByText("a".repeat(64))).toBeTruthy();
    expect(within(rows[0]!).getByText("120 字节")).toBeTruthy();
    expect(within(rows[0]!).getByText("普通材料默认可用")).toBeTruthy();
    expect(within(rows[0]!).queryByRole("button", { name: "授予读取授权" })).toBeNull();
    expect(within(rows[0]!).queryByRole("button", { name: "撤回读取授权" })).toBeNull();
    expect(within(rows[0]!).getByRole("button", { name: "追加新版本" })).toBeTruthy();

    // 敏感材料：明确标出当前版本未授权，只给授予动作。
    expect(within(rows[1]!).getByText("密钥清单")).toBeTruthy();
    expect(within(rows[1]!).getByText("敏感")).toBeTruthy();
    expect(within(rows[1]!).getByText("Bot")).toBeTruthy();
    expect(within(rows[1]!).getByText("第 2 版")).toBeTruthy();
    expect(within(rows[1]!).getByText("b".repeat(64))).toBeTruthy();
    expect(within(rows[1]!).getByText("256 字节")).toBeTruthy();
    expect(within(rows[1]!).getByText("未授权")).toBeTruthy();
    expect(within(rows[1]!).getByRole("button", { name: "授予读取授权" })).toBeTruthy();
    expect(within(rows[1]!).queryByRole("button", { name: "撤回读取授权" })).toBeNull();

    // 登记材料：抽屉填六项（含正文 TextArea）→ createMaterial → 刷新列表。
    fireEvent.click(within(section).getByRole("button", { name: "登记材料" }));
    const drawer = screen.getByRole("dialog", { name: "登记材料" });
    expect(drawer.querySelector("textarea")).toBeTruthy();
    fireEvent.change(within(drawer).getByLabelText("材料名称"), { target: { value: "发布检查清单" } });
    fireEvent.change(within(drawer).getByLabelText("作用域"), { target: { value: "task" } });
    fireEvent.change(within(drawer).getByLabelText("敏感级别"), { target: { value: "sensitive" } });
    fireEvent.change(within(drawer).getByLabelText("来源引用"), { target: { value: "docs/release.md" } });
    fireEvent.change(within(drawer).getByLabelText("材料正文"), { target: { value: "先跑全仓测试" } });
    fireEvent.change(within(drawer).getByLabelText("备注"), { target: { value: "v1 手写" } });
    // 各字段带 ⓘ 说明。
    expect(within(drawer).getByRole("button", { name: "材料名称填写说明" })).toBeTruthy();
    expect(within(drawer).getByRole("button", { name: "敏感级别填写说明" })).toBeTruthy();
    expect(within(drawer).getByRole("button", { name: "材料正文填写说明" })).toBeTruthy();
    fireEvent.click(within(drawer).getByRole("button", { name: "登记材料" }));

    await waitFor(() =>
      expect(createMaterial).toHaveBeenCalledWith("proj-1", {
        name: "发布检查清单",
        scope: "task",
        sensitivity: "sensitive",
        source_ref: "docs/release.md",
        content: "先跑全仓测试",
        note: "v1 手写",
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "登记材料" })).toBeNull());
    await waitFor(() => expect(listMaterials).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(within(section).getAllByRole("listitem")).toHaveLength(3));

    // 追加新版本：说明旧授权不会自动延续，并带上页面读到的修订（If-Match）。
    const sensitiveRow = within(section)
      .getAllByRole("listitem")
      .find((li) => within(li).queryByText("密钥清单"))!;
    fireEvent.click(within(sensitiveRow).getByRole("button", { name: "追加新版本" }));
    const versionDialog = screen.getByRole("dialog", { name: "追加新版本：密钥清单" });
    expect(within(versionDialog).getByText(/旧版本上的读取授权不会自动延续/)).toBeTruthy();
    fireEvent.change(within(versionDialog).getByLabelText("新版本正文"), {
      target: { value: "新密钥清单正文" },
    });
    fireEvent.change(within(versionDialog).getByLabelText("版本备注"), {
      target: { value: "第 3 版补充" },
    });
    fireEvent.click(within(versionDialog).getByRole("button", { name: "保存新版本" }));

    await waitFor(() =>
      expect(createMaterialVersion).toHaveBeenCalledWith(
        "mat-2",
        { content: "新密钥清单正文", note: "第 3 版补充" },
        2,
      ),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "追加新版本：密钥清单" })).toBeNull());
    await waitFor(() => expect(listMaterials).toHaveBeenCalledTimes(3));

    // 新版本默认未授权：授予读取授权，只对当前版本生效。
    await waitFor(() => {
      const row = within(section)
        .getAllByRole("listitem")
        .find((li) => within(li).queryByText("密钥清单"))!;
      expect(within(row).getByText("第 3 版")).toBeTruthy();
      expect(within(row).getByText("未授权")).toBeTruthy();
    });
    let currentRow = within(section)
      .getAllByRole("listitem")
      .find((li) => within(li).queryByText("密钥清单"))!;
    fireEvent.click(within(currentRow).getByRole("button", { name: "授予读取授权" }));
    const grantDialog = screen.getByRole("dialog", { name: "授予读取授权：密钥清单" });
    expect(within(grantDialog).getByText(/追加新版本后需要重新授权/)).toBeTruthy();
    fireEvent.change(within(grantDialog).getByLabelText("授权依据"), {
      target: { value: "已核对脱敏范围" },
    });
    fireEvent.click(within(grantDialog).getByRole("button", { name: "确认授予" }));
    await waitFor(() =>
      expect(authorizeMaterialVersion).toHaveBeenCalledWith("mat-2", 3, {
        granted: true,
        reason: "已核对脱敏范围",
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "授予读取授权：密钥清单" })).toBeNull());
    await waitFor(() => expect(listMaterials).toHaveBeenCalledTimes(4));

    await waitFor(() => {
      const row = within(section)
        .getAllByRole("listitem")
        .find((li) => within(li).queryByText("密钥清单"))!;
      expect(within(row).getByText("已授权")).toBeTruthy();
    });

    // 撤回读取授权：同一版本可以撤回，撤回后回到未授权。
    currentRow = within(section)
      .getAllByRole("listitem")
      .find((li) => within(li).queryByText("密钥清单"))!;
    fireEvent.click(within(currentRow).getByRole("button", { name: "撤回读取授权" }));
    const revokeDialog = screen.getByRole("dialog", { name: "撤回读取授权：密钥清单" });
    fireEvent.change(within(revokeDialog).getByLabelText("授权依据"), {
      target: { value: "材料已作废" },
    });
    fireEvent.click(within(revokeDialog).getByRole("button", { name: "确认撤回" }));
    await waitFor(() =>
      expect(authorizeMaterialVersion).toHaveBeenCalledWith("mat-2", 3, {
        granted: false,
        reason: "材料已作废",
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "撤回读取授权：密钥清单" })).toBeNull());
    await waitFor(() => {
      const row = within(section)
        .getAllByRole("listitem")
        .find((li) => within(li).queryByText("密钥清单"))!;
      expect(within(row).getByText("未授权")).toBeTruthy();
    });
  });

  it("老替身客户端没有 listMaterials 时页签照常可用并显示 0，不报错", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();

    const tabButton = await screen.findByRole("button", { name: /项目材料/ });
    expect(within(tabButton).getByText("0")).toBeTruthy();
    fireEvent.click(tabButton);
    const section = screen.getByLabelText("项目材料");
    expect(within(section).getByText("这个项目还没有登记材料。")).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
  });
});

describe("Bot 维护与渐进式表单（#68）", () => {
  it("「更多 ▾」里的停用 / 启用与调整并发名额上限都带上修订；状态胶囊随已安装工具变化", async () => {
    let store: BotView[] = [bot()];
    const listBots = vi.fn(async () => store);
    const updateBot = vi.fn(
      async (botId: string, input: { enabled?: boolean; max_concurrency?: number }, revision: number) => {
        const found = store.find((b) => b.id === botId)!;
        const next = { ...found, ...input, revision: revision + 1 };
        store = [next];
        return next;
      },
    );
    // 已确认机器上只装了 pi：预设写的是 codex → 「无机器可用」。
    const client = makeClient({
      listBots,
      updateBot,
      listNodes: vi.fn(async () => [confirmedNode()]),
      listNodeCapabilities: vi.fn(async () => [piCapability]),
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /Agent 预设/ }));
    const section = await screen.findByLabelText("Agent 预设");
    await waitFor(() => expect(within(section).getAllByText("● 无机器可用").length).toBeGreaterThan(0));
    expect(within(section).getByText(/目前没有已确认的机器安装了这个工具/)).toBeTruthy();

    fireEvent.click(within(section).getByRole("button", { name: "更多 ▾" }));
    fireEvent.click(within(section).getByRole("menuitem", { name: "停用" }));
    await waitFor(() => expect(updateBot).toHaveBeenCalledWith("bot-1", { enabled: false }, 5));
    await waitFor(() => expect(within(section).getAllByText("已停用").length).toBeGreaterThan(0));

    fireEvent.click(within(section).getByRole("button", { name: "更多 ▾" }));
    fireEvent.click(within(section).getByRole("menuitem", { name: "启用" }));
    await waitFor(() => expect(updateBot).toHaveBeenCalledWith("bot-1", { enabled: true }, 6));
    await waitFor(() => expect(within(section).getAllByText("● 无机器可用").length).toBeGreaterThan(0));

    // 调整并发：只影响未来派发，正整数校验，保存带页面读到的修订。
    fireEvent.click(within(section).getByRole("button", { name: "更多 ▾" }));
    fireEvent.click(within(section).getByRole("menuitem", { name: "调整并发名额上限" }));
    const dialog = screen.getByRole("dialog", { name: "调整并发名额上限：实现 Bot" });
    expect(within(dialog).getByText(/只影响之后的新派发；已经占用名额的执行会继续占用/)).toBeTruthy();
    const input = within(dialog).getByLabelText("并发名额上限") as HTMLInputElement;
    expect(input.value).toBe("1");
    const save = within(dialog).getByRole("button", { name: "保存并发上限" }) as HTMLButtonElement;
    fireEvent.change(input, { target: { value: "0" } });
    expect(save.disabled).toBe(true);
    fireEvent.change(input, { target: { value: "3" } });
    expect(save.disabled).toBe(false);
    fireEvent.click(save);
    await waitFor(() => expect(updateBot).toHaveBeenCalledWith("bot-1", { max_concurrency: 3 }, 7));
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "调整并发名额上限：实现 Bot" })).toBeNull(),
    );
    await waitFor(() => expect(within(section).getByText("3")).toBeTruthy());
  });

  it("客户端没有 updateBot 时：不出现「更多 ▾」维护入口，编辑入口仍在", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /Agent 预设/ }));
    const section = await screen.findByLabelText("Agent 预设");
    await waitFor(() => expect(within(section).getAllByText("实现 Bot")[0]!).toBeTruthy());
    expect(within(section).queryByRole("button", { name: "更多 ▾" })).toBeNull();
    expect(within(section).queryByRole("button", { name: "停用" })).toBeNull();
    expect(within(section).queryByRole("button", { name: "启用" })).toBeNull();
    expect(within(section).getByRole("button", { name: "编辑" })).toBeTruthy();
  });

  it("新建预设抽屉：工具下拉只列可信快照的可用工具（不拼未安装预设），高级项默认收起", async () => {
    const probeCap: CapabilityView = {
      ...capability,
      id: "cap-snap",
      tools: [
        { name: "codex", version: "1.2", available: true },
        { name: "goose", version: "0.5", available: true },
        { name: "broken", version: "0.1", available: false },
        { name: "claude", version: "1", available: true },
      ],
    };
    const listNodeCapabilities = vi.fn(async () => [probeCap]);
    const client = makeClient({
      listNodes: vi.fn(async () => [confirmedNode({ trusted_capability_snapshot_id: "snap-1" })]),
      listNodeCapabilities,
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /Agent 预设/ }));
    await waitFor(() => expect(listNodeCapabilities).toHaveBeenCalledWith("node-1"));
    await waitFor(() => expect(screen.getAllByText("实现 Bot").length).toBeGreaterThan(0));

    fireEvent.click(screen.getByRole("button", { name: /新建预设/ }));
    const drawer = screen.getByRole("dialog", { name: "新建 Agent 预设" });

    // 高级项位于两个默认收起的 details 里，但依然可按标签访问。
    const detailsList = Array.from(drawer.querySelectorAll("details"));
    expect(detailsList.length).toBeGreaterThan(0);
    for (const details of detailsList) expect(details.open).toBe(false);
    expect(within(drawer).getByLabelText("预设名字")).toBeTruthy();
    expect(within(drawer).getByLabelText("角色")).toBeTruthy();
    expect(within(drawer).getByLabelText("编程工具")).toBeTruthy();
    expect(within(drawer).getByLabelText("Soul（行为设定）")).toBeTruthy();
    expect(within(drawer).getByLabelText("并发名额上限")).toBeTruthy();
    expect(within(drawer).getByLabelText("允许的工具")).toBeTruthy();

    // 只列探到的可用工具：codex / goose / claude 在；不可用的 broken 与没装过的 pi 都不在。
    const toolSelect = within(drawer).getByLabelText("编程工具") as HTMLSelectElement;
    await waitFor(() => expect(toolSelect.options.length).toBe(3));
    const optionTexts = Array.from(toolSelect.options).map((o) => o.textContent ?? "");
    expect(optionTexts[0]).toContain("codex");
    expect(optionTexts[0]).toContain("本机");
    expect(optionTexts.some((text) => text.includes("goose"))).toBe(true);
    expect(optionTexts.some((text) => text.includes("claude"))).toBe(true);
    expect(optionTexts.some((text) => text.includes("broken"))).toBe(false);
    expect(optionTexts.some((text) => text.includes("pi"))).toBe(false);

    // 折叠面板可点开，里面的高级项仍能编辑。
    const firstSummary = detailsList[0]!.querySelector("summary") as HTMLElement;
    fireEvent.click(firstSummary);
    expect(detailsList[0]!.open).toBe(true);

    // 新建仍可正常提交（核心项 + 默认 Soul 模板）：默认选中第一个已安装工具。
    fireEvent.change(within(drawer).getByLabelText("预设名字"), { target: { value: "芯片预设" } });
    fireEvent.change(within(drawer).getByLabelText("角色"), { target: { value: "实现工程师" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "创建预设" }));
    await waitFor(() => expect(client.createBot).toHaveBeenCalled());
    const [, input] = callsOf(client.createBot)[0] as [string, Record<string, unknown>];
    expect((input.config as BotConfigView).tool).toEqual({ name: "codex", mode: "interactive-pty" });
    expect((input.config as BotConfigView).allowed_tools).toEqual(["codex"]);
    expect((input.config as BotConfigView).conventions).toContain("## 做事原则");
  });

  it("就地新建 Bot 弹窗：打开即读节点工具观测，芯片点选填入工具名，默认 codex 命中", async () => {
    const listNodeCapabilities = vi.fn(async () => [
      { ...capability, tools: [{ name: "goose", version: "0.5", available: true }] },
    ]);
    const listNodes = vi.fn(async () => [{ ...node, trusted_capability_snapshot_id: "snap-1" }]);
    const client = { listNodes, listNodeCapabilities } as unknown as LuWuClient;
    render(
      <BotQuickCreateDialog
        client={client}
        projectId="proj-1"
        open
        onClose={vi.fn()}
        onCreated={vi.fn()}
      />,
    );
    const dialog = screen.getByRole("dialog", { name: "就地新建 Bot" });
    const chipGroup = await within(dialog).findByRole("group", { name: "候选编程工具" });
    await waitFor(() => expect(within(chipGroup).getByRole("button", { name: "goose" })).toBeTruthy());
    expect(listNodeCapabilities).toHaveBeenCalledWith("node-1");
    expect((within(dialog).getByLabelText("编程工具名") as HTMLInputElement).value).toBe("codex");
    expect(within(chipGroup).getByRole("button", { name: "codex" }).getAttribute("aria-pressed")).toBe("true");

    fireEvent.click(within(chipGroup).getByRole("button", { name: "goose" }));
    expect((within(dialog).getByLabelText("编程工具名") as HTMLInputElement).value).toBe("goose");
    expect(within(chipGroup).getByRole("button", { name: "goose" }).getAttribute("aria-pressed")).toBe("true");
  });
});

/** 一键选用 / 新建 Agent 预设时预填的 Soul 默认模板（与页面一致）。 */
const DEFAULT_SOUL_TEXT = [
  "## 做事原则",
  "- 先读懂任务与验收标准，再动手",
  "- 改动前先跑测试，交付前说明改了什么、为什么",
  "- 遇到不确定的地方先问，不要硬猜",
].join("\n");

describe("Agent 预设（#105）", () => {
  it("无预设时展示已安装工具的一键选用卡，点「就用 pi 开始」创建默认预设并刷新", async () => {
    const listBots = vi.fn(async () => [] as BotView[]);
    const createBot = vi.fn(async () => bot({ id: "bot-new", name: "通用开发 · pi" }));
    const client = makeClient({
      listBots,
      createBot,
      listNodes: vi.fn(async () => [confirmedNode()]),
      listNodeCapabilities: vi.fn(async () => [
        {
          ...piCapability,
          tools: [...piCapability.tools, { name: "goose", version: "0.5", available: true }],
        },
      ]),
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /Agent 预设/ }));
    const section = await screen.findByLabelText("Agent 预设");

    const toolList = await within(section).findByRole("list", { name: "已安装的 Agent 工具" });
    const cards = within(toolList).getAllByRole("listitem");
    expect(cards).toHaveLength(2);
    expect(within(cards[0]!).getByText("pi")).toBeTruthy();
    expect(within(cards[0]!).getByText("可用机器：本机")).toBeTruthy();
    expect(within(cards[1]!).getByText("goose")).toBeTruthy();
    // 没有预设时不再渲染空的预设列表，也不摆出未安装的工具。
    expect(screen.queryByRole("list", { name: "Agent 预设列表" })).toBeNull();
    expect(within(toolList).queryByText(/codex|claude|broken/)).toBeNull();

    fireEvent.click(within(cards[0]!).getByRole("button", { name: "就用 pi 开始" }));
    await waitFor(() => expect(createBot).toHaveBeenCalled());
    const [projectId, input] = callsOf(createBot)[0] as [string, Record<string, unknown>];
    expect(projectId).toBe("proj-1");
    expect(input).toEqual({
      name: "通用开发 · pi",
      max_concurrency: 1,
      enabled: true,
      config: {
        role: "通用开发工程师",
        scope: [],
        tool: { name: "pi", mode: "interactive-pty" },
        allowed_tools: ["pi"],
        cost_source: { category: "unknown", known: false },
        budget: {
          input_limit_bytes: 200000,
          reserved_output_bytes: 40000,
          reserved_system_bytes: 20000,
        },
        materials: [],
        conventions: DEFAULT_SOUL_TEXT,
      },
    });
    await waitFor(() => expect(listBots).toHaveBeenCalledTimes(2));
  });

  it("冷启动：无已确认机器提示去节点页接入；有机器但没探测到工具提示重新检查", async () => {
    const listBots = vi.fn(async () => [] as BotView[]);
    const noMachine = makeClient({ listBots, listNodes: vi.fn(async () => [node]) });
    const first = render(<ProjectsPage client={noMachine} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /Agent 预设/ }));
    const section = await screen.findByLabelText("Agent 预设");
    expect(within(section).getByText("还没有可用机器")).toBeTruthy();
    expect(within(section).queryByRole("list", { name: "已安装的 Agent 工具" })).toBeNull();
    first.unmount();

    const noTool = makeClient({
      listBots,
      listNodes: vi.fn(async () => [confirmedNode()]),
      listNodeCapabilities: vi.fn(async () => [{ ...capability, tools: [] }]),
    });
    render(<ProjectsPage client={noTool} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /Agent 预设/ }));
    const section2 = await screen.findByLabelText("Agent 预设");
    await waitFor(() =>
      expect(within(section2).getByText("机器上还没探测到可用的 Agent 工具")).toBeTruthy(),
    );
    expect(within(section2).getByText(/重新检查/)).toBeTruthy();
    expect(within(section2).queryByRole("button", { name: /就用 .* 开始/ })).toBeNull();
  });

  it("预设的「可用」随已确认机器的工具安装情况变化，并列出已安装机器", async () => {
    const base = bot();
    const piBot = bot({
      id: "bot-pi",
      name: "通用开发 · pi",
      current_version: {
        ...base.current_version!,
        config: {
          ...base.current_version!.config,
          role: "通用开发工程师",
          tool: { name: "pi", mode: "interactive-pty" },
          allowed_tools: ["pi"],
        },
      },
    });
    const client = makeClient({
      listBots: vi.fn(async () => [bot(), piBot]),
      listNodes: vi.fn(async () => [confirmedNode()]),
      listNodeCapabilities: vi.fn(async () => [piCapability]),
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /Agent 预设/ }));
    const section = await screen.findByLabelText("Agent 预设");
    const list = await within(section).findByRole("list", { name: "Agent 预设列表" });
    await waitFor(() =>
      expect(within(list).getAllByRole("listitem")[1]!.textContent).toContain("● 可用"),
    );
    const rows = within(list).getAllByRole("listitem");
    expect(within(rows[0]!).getByText("● 无机器可用")).toBeTruthy();
    expect(within(rows[1]!).getByText("● 可用")).toBeTruthy();
    // 列表项：名称 + 状态胶囊 + 角色 + 工具。
    expect(within(rows[1]!).getByText("通用开发 · pi")).toBeTruthy();
    expect(rows[1]!.textContent).toContain("通用开发工程师");

    fireEvent.click(rows[1]!);
    const detail = await within(section).findByLabelText("预设详情：通用开发 · pi");
    expect(within(detail).getByText("已安装在：本机")).toBeTruthy();
    expect(within(detail).getByText("编程工具")).toBeTruthy();
  });
});

/** BindingHarness 让「已登记 / 已确认」的 onCreated 像真实外层一样关掉弹窗。 */
function BindingHarness(props: {
  client: LuWuClient;
  onCreated: (binding: BindingView) => void;
  onClose?: () => void;
}): JSX.Element {
  const [open, setOpen] = useState(true);
  return (
    <BindingQuickCreateDialog
      client={props.client}
      projectId="proj-1"
      open={open}
      repositories={[repository()]}
      onClose={() => {
        props.onClose?.();
        setOpen(false);
      }}
      onCreated={(created) => {
        props.onCreated(created);
        setOpen(false);
      }}
    />
  );
}

describe("就地登记绑定两步连贯确认（#68）", () => {
  const pendingCreated = (over: Partial<BindingView> = {}): BindingView =>
    binding({
      id: "bind-new",
      state: "pending",
      observed_head: "d".repeat(40),
      observed_dirty: true,
      observed_at: 10,
      revision: 3,
      ...over,
    });

  it("登记成功后原地进入第 2 步：预填观测值，核对后确认并回填已确认绑定", async () => {
    const created = pendingCreated();
    const confirmed = binding({ ...created, state: "confirmed", revision: 4 });
    const createBinding = vi.fn(async () => created);
    const confirmBinding = vi.fn(async () => confirmed);
    const listNodes = vi.fn(async () => [node]);
    const client = { createBinding, confirmBinding, listNodes } as unknown as LuWuClient;
    const onCreated = vi.fn();
    render(<BindingHarness client={client} onCreated={onCreated} />);

    const step1 = screen.getByRole("dialog", { name: "就地登记绑定" });
    await waitFor(() => expect(within(step1).getByText("本机")).toBeTruthy());
    fireEvent.change(within(step1).getByLabelText("绑定的逻辑仓库"), { target: { value: "repo-1" } });
    fireEvent.change(within(step1).getByLabelText("绑定的节点"), { target: { value: "node-1" } });
    fireEvent.change(within(step1).getByLabelText("节点上的目录"), {
      target: { value: "/srv/luwu/new" },
    });
    fireEvent.click(within(step1).getByRole("button", { name: "登记绑定" }));

    await waitFor(() =>
      expect(createBinding).toHaveBeenCalledWith("proj-1", {
        repo_id: "repo-1",
        node_id: "node-1",
        path: "/srv/luwu/new",
        confirmed: false,
      }),
    );
    const step2 = await screen.findByRole("dialog", {
      name: "就地登记绑定 · 第 2 步：人工核对并确认绑定（可选）",
    });
    await waitFor(() => expect(within(step2).getByText("bind-new")).toBeTruthy());
    const headInput = within(step2).getByLabelText("确认的 HEAD") as HTMLInputElement;
    expect(headInput.value).toBe("d".repeat(40));
    expect((within(step2).getByLabelText("工作区有未提交改动") as HTMLInputElement).checked).toBe(true);

    // 不是 40 / 64 位十六进制提交 ID 时主按钮不可点。
    const confirmButton = within(step2).getByRole("button", {
      name: "核对无误，确认绑定并回填",
    }) as HTMLButtonElement;
    fireEvent.change(headInput, { target: { value: "not-an-oid" } });
    expect(confirmButton.disabled).toBe(true);
    fireEvent.change(headInput, { target: { value: "e".repeat(40) } });
    expect(confirmButton.disabled).toBe(false);
    // 人工把未提交改动改回 false：以人工核对结果为准。
    fireEvent.click(within(step2).getByLabelText("工作区有未提交改动"));
    fireEvent.click(confirmButton);

    await waitFor(() =>
      expect(confirmBinding).toHaveBeenCalledWith("bind-new", "e".repeat(40), false, 3),
    );
    await waitFor(() => expect(onCreated).toHaveBeenCalledWith(confirmed));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(createBinding).toHaveBeenCalledTimes(1);
  });

  it("第 2 步可暂不确认，直接把第 1 步的待确认绑定回填给分工", async () => {
    const created = pendingCreated({ observed_head: null, observed_dirty: null });
    const createBinding = vi.fn(async () => created);
    const confirmBinding = vi.fn(async () => binding({ ...created, state: "confirmed" }));
    const listNodes = vi.fn(async () => [node]);
    const client = { createBinding, confirmBinding, listNodes } as unknown as LuWuClient;
    const onCreated = vi.fn();
    render(<BindingHarness client={client} onCreated={onCreated} />);

    const step1 = screen.getByRole("dialog", { name: "就地登记绑定" });
    await waitFor(() => expect(within(step1).getByText("本机")).toBeTruthy());
    fireEvent.change(within(step1).getByLabelText("绑定的逻辑仓库"), { target: { value: "repo-1" } });
    fireEvent.change(within(step1).getByLabelText("绑定的节点"), { target: { value: "node-1" } });
    fireEvent.change(within(step1).getByLabelText("节点上的目录"), {
      target: { value: "/srv/luwu/new" },
    });
    fireEvent.click(within(step1).getByRole("button", { name: "登记绑定" }));

    const step2 = await screen.findByRole("dialog", {
      name: "就地登记绑定 · 第 2 步：人工核对并确认绑定（可选）",
    });
    // 没有观测值：预填为空，主按钮不可点，但可以跳过确认。
    expect((within(step2).getByLabelText("确认的 HEAD") as HTMLInputElement).value).toBe("");
    expect(
      (within(step2).getByRole("button", { name: "核对无误，确认绑定并回填" }) as HTMLButtonElement)
        .disabled,
    ).toBe(true);
    expect(
      (within(step2).getByLabelText("工作区有未提交改动") as HTMLInputElement).checked,
    ).toBe(false);

    fireEvent.click(within(step2).getByRole("button", { name: "暂不确认，直接使用待确认绑定" }));
    await waitFor(() => expect(onCreated).toHaveBeenCalledWith(created));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(confirmBinding).not.toHaveBeenCalled();
  });

  it("客户端没有 confirmBinding 时保持原行为：登记成功即回填并关闭，不出现第 2 步", async () => {
    const created = pendingCreated();
    const createBinding = vi.fn(async () => created);
    const listNodes = vi.fn(async () => [node]);
    const client = { createBinding, listNodes } as unknown as LuWuClient;
    const onCreated = vi.fn();
    render(<BindingHarness client={client} onCreated={onCreated} />);

    const step1 = screen.getByRole("dialog", { name: "就地登记绑定" });
    await waitFor(() => expect(within(step1).getByText("本机")).toBeTruthy());
    fireEvent.change(within(step1).getByLabelText("绑定的逻辑仓库"), { target: { value: "repo-1" } });
    fireEvent.change(within(step1).getByLabelText("绑定的节点"), { target: { value: "node-1" } });
    fireEvent.change(within(step1).getByLabelText("节点上的目录"), {
      target: { value: "/srv/luwu/new" },
    });
    fireEvent.click(within(step1).getByRole("button", { name: "登记绑定" }));

    await waitFor(() => expect(onCreated).toHaveBeenCalledWith(created));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(
      screen.queryByRole("dialog", { name: /第 2 步/ }),
    ).toBeNull();
  });
});

describe("盲审修复（二）#72：项目材料表单的脏守卫", () => {
  it("登记材料 / 追加新版本 / 授权弹窗：键入后 Escape 先弹确认条，放弃后复位", async () => {
    const sensitive = material({
      id: "mat-2",
      name: "密钥清单",
      scope: "bot",
      sensitivity: "sensitive",
      current_revision: 2,
      version: {
        revision: 2,
        content_digest: "b".repeat(64),
        byte_size: 256,
        blob_ref: "blob-2",
        note: "第二次修订",
        confirmed_by: "act-1",
        created_at: 2,
        authorized: false,
      },
    });
    const listMaterials = vi.fn(async () => [material(), sensitive]);
    const createMaterial = vi.fn();
    const createMaterialVersion = vi.fn();
    const authorizeMaterialVersion = vi.fn();
    const client = makeClient({
      listMaterials,
      createMaterial,
      createMaterialVersion,
      authorizeMaterialVersion,
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();

    const tabButton = await screen.findByRole("button", { name: /项目材料/ });
    fireEvent.click(tabButton);
    const section = await screen.findByLabelText("项目材料");

    // 1) 登记材料抽屉：填了名称后 Escape 先弹确认条，放弃后关闭且草稿复位。
    fireEvent.click(within(section).getByRole("button", { name: "登记材料" }));
    let drawer = screen.getByRole("dialog", { name: "登记材料" });
    fireEvent.change(within(drawer).getByLabelText("材料名称"), { target: { value: "写了一半" } });
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.getByRole("dialog", { name: "登记材料" })).toBeTruthy();
    expect(within(drawer).getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(within(drawer).getByRole("button", { name: "放弃更改并关闭" }));
    expect(screen.queryByRole("dialog", { name: "登记材料" })).toBeNull();
    expect(createMaterial).not.toHaveBeenCalled();

    fireEvent.click(within(section).getByRole("button", { name: "登记材料" }));
    drawer = screen.getByRole("dialog", { name: "登记材料" });
    expect((within(drawer).getByLabelText("材料名称") as HTMLInputElement).value).toBe("");
    // 没改动就 Esc 直接关，不误弹确认条。
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "登记材料" })).toBeNull();

    // 2) 追加新版本弹窗。
    const sensitiveRow = within(section)
      .getAllByRole("listitem")
      .find((li) => within(li).queryByText("密钥清单"))!;
    fireEvent.click(within(sensitiveRow).getByRole("button", { name: "追加新版本" }));
    const versionDialog = screen.getByRole("dialog", { name: "追加新版本：密钥清单" });
    fireEvent.change(within(versionDialog).getByLabelText("新版本正文"), { target: { value: "新版本正文" } });
    fireEvent.keyDown(document, { key: "Escape" });
    expect(within(versionDialog).getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(within(versionDialog).getByRole("button", { name: "放弃更改并关闭" }));
    expect(screen.queryByRole("dialog", { name: "追加新版本：密钥清单" })).toBeNull();
    expect(createMaterialVersion).not.toHaveBeenCalled();

    // 3) 授予读取授权弹窗。
    fireEvent.click(within(sensitiveRow).getByRole("button", { name: "授予读取授权" }));
    const grantDialog = screen.getByRole("dialog", { name: "授予读取授权：密钥清单" });
    fireEvent.change(within(grantDialog).getByLabelText("授权依据"), { target: { value: "已核对脱敏范围" } });
    fireEvent.keyDown(document, { key: "Escape" });
    expect(within(grantDialog).getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(within(grantDialog).getByRole("button", { name: "放弃更改并关闭" }));
    expect(screen.queryByRole("dialog", { name: "授予读取授权：密钥清单" })).toBeNull();
    expect(authorizeMaterialVersion).not.toHaveBeenCalled();
  });
});

describe("项目页：#74 逻辑仓库远程来源", () => {
  it("登记逻辑仓库选填默认远程来源：填了才带第四个参数；该项纳入脏表单守卫", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    await waitFor(() => expect(screen.getByLabelText("逻辑仓库")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "登记仓库" }));
    const dialog = screen.getByRole("dialog", { name: "登记逻辑仓库" });
    fireEvent.change(within(dialog).getByLabelText("逻辑仓库标识"), { target: { value: "luwu-cli" } });
    fireEvent.change(within(dialog).getByLabelText("默认远程来源"), {
      target: { value: " git@github.com:org/luwu.git " },
    });

    // 只填远程来源也属于未保存改动：Escape 先弹确认条，而不是直接丢弃。
    fireEvent.keyDown(document, { key: "Escape" });
    expect(within(dialog).getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(within(dialog).getByRole("button", { name: "继续编辑" }));

    fireEvent.click(within(dialog).getByRole("button", { name: "登记仓库" }));
    await waitFor(() =>
      expect(client.createRepository).toHaveBeenCalledWith(
        "proj-1",
        "luwu-cli",
        "",
        "git@github.com:org/luwu.git",
      ),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "登记逻辑仓库" })).toBeNull());

    // 重新打开：远程来源不残留上次草稿。
    fireEvent.click(screen.getByRole("button", { name: "登记仓库" }));
    const again = screen.getByRole("dialog", { name: "登记逻辑仓库" });
    expect((within(again).getByLabelText("默认远程来源") as HTMLInputElement).value).toBe("");
  });

  it("仓库行展示已登记远程来源并可追加别名；逻辑仓库速览也列出远程来源", async () => {
    const firstAlias = {
      id: "alias-1",
      repo_id: "repo-1",
      project_id: "proj-1",
      trusted_remote: "git@github.com:org/luwu.git",
      confirmed_by: "act-1",
      confirmed_at: 1,
    };
    const base = repository({ aliases: [firstAlias] });
    let repos = [base];
    const client = makeClient({
      listRepositories: vi.fn(async () => repos),
      createRepositoryAlias: vi.fn(async (_projectId: string, _repoId: string, trustedRemote: string) => {
        const created = {
          id: "alias-2",
          repo_id: "repo-1",
          project_id: "proj-1",
          trusted_remote: trustedRemote,
          confirmed_by: "act-1",
          confirmed_at: 2,
        };
        repos = [{ ...base, aliases: [firstAlias, created] }];
        return created;
      }),
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    await waitFor(() => expect(screen.getByLabelText("逻辑仓库")).toBeTruthy());

    const reposSection = screen.getByLabelText("逻辑仓库");
    await waitFor(() => expect(within(reposSection).getByText("git@github.com:org/luwu.git")).toBeTruthy());
    expect(
      within(reposSection).getByRole("button", { name: "复制远程来源 git@github.com:org/luwu.git" }),
    ).toBeTruthy();

    // 打开追加别名弹窗：没输入就 Escape 直接关，不留脏态。
    fireEvent.click(within(reposSection).getByRole("button", { name: "添加远程来源" }));
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "添加远程来源" })).toBeNull();

    fireEvent.click(within(reposSection).getByRole("button", { name: "添加远程来源" }));
    const dialog = screen.getByRole("dialog", { name: "添加远程来源" });
    fireEvent.change(within(dialog).getByLabelText("可信远程来源"), {
      target: { value: " https://github.com/org/luwu.git " },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "保存远程来源" }));

    await waitFor(() =>
      expect(client.createRepositoryAlias).toHaveBeenCalledWith(
        "proj-1",
        "repo-1",
        "https://github.com/org/luwu.git",
      ),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "添加远程来源" })).toBeNull());
    await waitFor(() =>
      expect(
        within(screen.getByLabelText("逻辑仓库")).getByText("https://github.com/org/luwu.git"),
      ).toBeTruthy(),
    );

    // 逻辑仓库速览抽屉也展示远程来源。
    fireEvent.click(screen.getByRole("button", { name: /仓库绑定/ }));
    await waitFor(() => expect(screen.getByLabelText("仓库绑定")).toBeTruthy());
    const bindingSection = screen.getByLabelText("仓库绑定");
    const repoChip = within(bindingSection)
      .getAllByRole("button", { name: /逻辑仓库.*luwu-core/ })
      .find((button) => button.className.includes("entity-chip"))!;
    fireEvent.click(repoChip);
    const repoDrawer = await screen.findByRole("dialog", { name: "逻辑仓库速览" });
    await waitFor(() => expect(within(repoDrawer).getByText("远程来源")).toBeTruthy());
    expect(repoDrawer.textContent).toContain("git@github.com:org/luwu.git");
    expect(repoDrawer.textContent).toContain("https://github.com/org/luwu.git");
  });
});

// ----------------------------------------------------- #84 项目页生命周期闭环

const repoAlias = (over: Partial<RepositoryAliasView> = {}): RepositoryAliasView => ({
  id: "alias-1",
  repo_id: "repo-1",
  project_id: "proj-1",
  trusted_remote: "git@github.com:org/luwu.git",
  confirmed_by: "act-1",
  confirmed_at: 1,
  ...over,
});

describe("项目页生命周期闭环（#84）", () => {
  it("默认关闭「显示已归档」时：项目/仓库/绑定/Bot/材料列表方法都不带第二个参数", async () => {
    const listProjects = vi.fn(async () => ({ projects: [project()], workspaceId: "ws-1" }));
    const listRepositories = vi.fn(async () => [repository()]);
    const listBindings = vi.fn(async () => [binding()]);
    const listBots = vi.fn(async () => [bot()]);
    const listMaterials = vi.fn(async () => [material()]);
    const client = makeClient({
      listProjects,
      listRepositories,
      listBindings,
      listBots,
      listMaterials,
      removeProject: vi.fn(),
      updateRepository: vi.fn(),
      removeRepository: vi.fn(),
      updateBindingPath: vi.fn(),
      removeBinding: vi.fn(),
      archiveBot: vi.fn(),
      updateMaterial: vi.fn(),
      archiveMaterial: vi.fn(),
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    expect(callsOf(listProjects)[0]).toEqual([]);

    await openFirstProject();
    await waitFor(() => expect(callsOf(listRepositories).length).toBeGreaterThan(0));
    for (const call of callsOf(listRepositories)) expect(call).toEqual(["proj-1"]);
    for (const call of callsOf(listBindings)) expect(call).toEqual(["proj-1"]);
    for (const call of callsOf(listBots)) expect(call).toEqual(["proj-1"]);
    for (const call of callsOf(listMaterials)) expect(call).toEqual(["proj-1"]);
  });

  it("左栏「显示已归档」开启后调 listProjects(true) 并列出归档项目，再关回不带参", async () => {
    const listProjects = vi.fn(async (includeArchived?: boolean) => ({
      projects: includeArchived
        ? [
            project(),
            project({ id: "proj-2", name: "结算网关", revision: 1 }),
            project({ id: "proj-3", name: "归档项目", revision: 1, archived_at: 3 }),
          ]
        : [project(), project({ id: "proj-2", name: "结算网关", revision: 1 })],
      workspaceId: "ws-1",
    }));
    const client = makeClient({ listProjects, removeProject: vi.fn() });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    expect(listProjects).toHaveBeenCalledWith();

    fireEvent.click(screen.getByRole("button", { name: "显示已归档" }));
    await waitFor(() => expect(listProjects).toHaveBeenCalledWith(true));
    const list = screen.getByLabelText("项目列表");
    await waitFor(() => expect(within(list).getByText("归档项目")).toBeTruthy());
    expect(within(list).getByText("已归档")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "显示已归档" }));
    await waitFor(() => expect(listProjects).toHaveBeenLastCalledWith());
    await waitFor(() => expect(within(list).queryByText("归档项目")).toBeNull());
  });

  it("移除项目走确认弹窗：被服务端直接删除后选中移到剩余首个项目，并通知外壳刷新", async () => {
    const remaining = project({ id: "proj-2", name: "结算网关", revision: 1 });
    let removed = false;
    const listProjects = vi.fn(async () => ({
      projects: removed ? [remaining] : [project(), remaining],
      workspaceId: "ws-1",
    }));
    const removeProject = vi.fn(async () => {
      removed = true;
      return { mode: "deleted" as const, project_id: "proj-1" };
    });
    const onProjectsChanged = vi.fn();
    const onSelectProject = vi.fn();
    const client = makeClient({ listProjects, removeProject });
    render(
      <ProjectsPage
        client={client}
        onProjectsChanged={onProjectsChanged}
        onSelectProject={onSelectProject}
      />,
    );
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());

    fireEvent.click(screen.getAllByRole("button", { name: "查看项目" })[0]!);
    await waitFor(() => expect(screen.getByRole("heading", { name: "控制面" })).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "移除项目" }));
    const dialog = screen.getByRole("dialog", { name: "移除项目" });
    expect(dialog.textContent).toContain("无任务与历史记录的空项目将直接删除");
    expect(dialog.textContent).toContain("已有任务、Bot 或材料的项目将转为归档收起");
    fireEvent.click(within(dialog).getByRole("button", { name: "确认移除" }));

    await waitFor(() => expect(removeProject).toHaveBeenCalledWith("proj-1", 4));
    await waitFor(() => expect(screen.getByRole("heading", { name: "结算网关" })).toBeTruthy());
    await waitFor(() => expect(onProjectsChanged).toHaveBeenCalled());
    expect(onSelectProject).toHaveBeenLastCalledWith("proj-2");
  });

  it("已归档项目：详情头部显示已归档徽标与恢复项目按钮，恢复时带上页面读到的修订", async () => {
    const archived = project({ archived_at: 11 });
    const listProjects = vi.fn(async () => ({ projects: [archived], workspaceId: "ws-1" }));
    const restoreProject = vi.fn(async (_id: string, revision: number) =>
      project({ revision: revision + 1, archived_at: null }),
    );
    const onProjectsChanged = vi.fn();
    const client = makeClient({ listProjects, restoreProject });
    render(<ProjectsPage client={client} onProjectsChanged={onProjectsChanged} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());

    fireEvent.click(screen.getAllByRole("button", { name: "查看项目" })[0]!);
    await waitFor(() => expect(screen.getByRole("button", { name: "恢复项目" })).toBeTruthy());
    const header = screen.getByRole("heading", { name: "控制面" }).closest(".panel__head") as HTMLElement;
    expect(within(header).getByText("已归档")).toBeTruthy();
    expect(within(header).queryByRole("button", { name: "移除项目" })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "恢复项目" }));
    await waitFor(() => expect(restoreProject).toHaveBeenCalledWith("proj-1", 4));
    await waitFor(() => expect(onProjectsChanged).toHaveBeenCalled());
    await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(2));
  });

  it("编辑逻辑仓库：预填标识与默认基线、脏表单守卫，保存时带修订且可清空默认基线", async () => {
    const updateRepository = vi.fn(async () => repository({ logical_key: "luwu-core-next" }));
    const client = makeClient({ updateRepository });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    const section = await screen.findByLabelText("逻辑仓库");

    fireEvent.click(within(section).getByRole("button", { name: "编辑仓库" }));
    let dialog = screen.getByRole("dialog", { name: "编辑逻辑仓库" });
    expect((within(dialog).getByLabelText("逻辑仓库标识") as HTMLInputElement).value).toBe("luwu-core");
    expect((within(dialog).getByLabelText("默认基线") as HTMLInputElement).value).toBe(
      "0123456789abcdef0123456789abcdef01234567",
    );

    // 改了标识没保存：Escape 先弹确认条，放弃后不提交、不残留下次草稿。
    fireEvent.change(within(dialog).getByLabelText("逻辑仓库标识"), {
      target: { value: "luwu-core-next" },
    });
    fireEvent.keyDown(document, { key: "Escape" });
    expect(within(dialog).getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(within(dialog).getByRole("button", { name: "放弃更改并关闭" }));
    expect(screen.queryByRole("dialog", { name: "编辑逻辑仓库" })).toBeNull();
    expect(updateRepository).not.toHaveBeenCalled();

    fireEvent.click(within(section).getByRole("button", { name: "编辑仓库" }));
    dialog = screen.getByRole("dialog", { name: "编辑逻辑仓库" });
    expect((within(dialog).getByLabelText("逻辑仓库标识") as HTMLInputElement).value).toBe("luwu-core");
    fireEvent.change(within(dialog).getByLabelText("逻辑仓库标识"), {
      target: { value: " luwu-core-next " },
    });
    fireEvent.change(within(dialog).getByLabelText("默认基线"), { target: { value: "" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "保存修改" }));

    await waitFor(() =>
      expect(updateRepository).toHaveBeenCalledWith(
        "proj-1",
        "repo-1",
        { logical_key: "luwu-core-next", default_baseline: "" },
        1,
      ),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "编辑逻辑仓库" })).toBeNull());
    await waitFor(() => expect(client.listRepositories).toHaveBeenCalledTimes(2));
  });

  it("逻辑仓库：移除（带确认与修订）、显示已归档才传 true、已归档行只给恢复仓库", async () => {
    const archivedRepo = repository({
      id: "repo-arch",
      logical_key: "legacy-core",
      revision: 3,
      archived_at: 7,
    });
    const listRepositories = vi.fn(async (_projectId: string, includeArchived?: boolean) =>
      includeArchived ? [repository(), archivedRepo] : [repository()],
    );
    const removeRepository = vi.fn(async () => ({
      mode: "archived" as const,
      repository_id: "repo-1",
    }));
    const restoreRepository = vi.fn(async () => repository({ archived_at: null }));
    const client = makeClient({ listRepositories, removeRepository, restoreRepository });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    const section = await screen.findByLabelText("逻辑仓库");

    expect(callsOf(listRepositories).every((call) => call.length === 1)).toBe(true);
    expect(within(section).queryByText("legacy-core")).toBeNull();

    fireEvent.click(within(section).getByRole("button", { name: "显示已归档" }));
    await waitFor(() => expect(listRepositories).toHaveBeenCalledWith("proj-1", true));
    await waitFor(() => expect(within(section).getByText("legacy-core")).toBeTruthy());
    const archivedRow = within(section)
      .getAllByRole("listitem")
      .find((li) => within(li).queryByText("legacy-core"))!;
    expect(within(archivedRow).getByText("已归档")).toBeTruthy();
    expect(within(archivedRow).queryByRole("button", { name: "移除仓库" })).toBeNull();
    expect(within(archivedRow).queryByRole("button", { name: "编辑仓库" })).toBeNull();
    expect(within(archivedRow).queryByRole("button", { name: "添加远程来源" })).toBeNull();

    fireEvent.click(within(archivedRow).getByRole("button", { name: "恢复仓库" }));
    await waitFor(() => expect(restoreRepository).toHaveBeenCalledWith("proj-1", "repo-arch", 3));

    const activeRow = within(section)
      .getAllByRole("listitem")
      .find((li) => within(li).queryByText("luwu-core"))!;
    fireEvent.click(within(activeRow).getByRole("button", { name: "移除仓库" }));
    const dialog = screen.getByRole("dialog", { name: "移除逻辑仓库" });
    expect(dialog.textContent).toContain("直接删除");
    expect(dialog.textContent).toContain("归档");
    fireEvent.click(within(dialog).getByRole("button", { name: "确认移除" }));
    await waitFor(() => expect(removeRepository).toHaveBeenCalledWith("proj-1", "repo-1", 1));
  });

  it("仓库行可移除单条远程来源（带确认），成功后刷新仓库列表", async () => {
    const listRepositories = vi.fn(async () => [repository({ aliases: [repoAlias()] })]);
    const deleteRepositoryAlias = vi.fn(async () => ({ deleted: true, alias_id: "alias-1" }));
    const client = makeClient({ listRepositories, deleteRepositoryAlias });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    const section = await screen.findByLabelText("逻辑仓库");
    await waitFor(() => expect(within(section).getByText("git@github.com:org/luwu.git")).toBeTruthy());

    fireEvent.click(
      within(section).getByRole("button", { name: "移除远程来源 git@github.com:org/luwu.git" }),
    );
    const dialog = screen.getByRole("dialog", { name: "移除远程来源" });
    expect(dialog.textContent).toContain("git@github.com:org/luwu.git");
    fireEvent.click(within(dialog).getByRole("button", { name: "确认移除" }));

    await waitFor(() =>
      expect(deleteRepositoryAlias).toHaveBeenCalledWith("proj-1", "repo-1", "alias-1"),
    );
    await waitFor(() => expect(listRepositories).toHaveBeenCalledTimes(2));
  });

  it("仓库绑定：修改目录带脏守卫并带上修订，解除绑定与恢复、显示已归档", async () => {
    const archivedBinding = binding({
      id: "bind-arch",
      canonical_path: "/srv/luwu/old",
      state: "confirmed",
      revision: 6,
      archived_at: 9,
    });
    const listBindings = vi.fn(async (_projectId: string, includeArchived?: boolean) =>
      includeArchived ? [binding(), archivedBinding] : [binding()],
    );
    const updateBindingPath = vi.fn(async () => binding({ state: "pending", revision: 3 }));
    const removeBinding = vi.fn(async () => ({ mode: "archived" as const, binding_id: "bind-1" }));
    const restoreBinding = vi.fn(async () => binding({ archived_at: null }));
    const client = makeClient({ listBindings, updateBindingPath, removeBinding, restoreBinding });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /仓库绑定/ }));
    const section = await screen.findByLabelText("仓库绑定");

    // 未改动直接 Esc 关闭，不发请求。
    fireEvent.click(within(section).getByRole("button", { name: "修改目录" }));
    let dialog = screen.getByRole("dialog", { name: "修改绑定目录" });
    expect(dialog.textContent).toContain("待确认");
    expect(dialog.textContent).toContain("预检");
    expect((within(dialog).getByLabelText("新的绑定目录") as HTMLInputElement).value).toBe(
      "/srv/luwu/core",
    );
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "修改绑定目录" })).toBeNull();
    expect(updateBindingPath).not.toHaveBeenCalled();

    // 改了目录未保存：Esc 先弹确认条，放弃后丢弃草稿。
    fireEvent.click(within(section).getByRole("button", { name: "修改目录" }));
    dialog = screen.getByRole("dialog", { name: "修改绑定目录" });
    fireEvent.change(within(dialog).getByLabelText("新的绑定目录"), {
      target: { value: "/srv/luwu/core-v2" },
    });
    fireEvent.keyDown(document, { key: "Escape" });
    expect(within(dialog).getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(within(dialog).getByRole("button", { name: "放弃更改并关闭" }));
    expect(screen.queryByRole("dialog", { name: "修改绑定目录" })).toBeNull();

    fireEvent.click(within(section).getByRole("button", { name: "修改目录" }));
    dialog = screen.getByRole("dialog", { name: "修改绑定目录" });
    fireEvent.change(within(dialog).getByLabelText("新的绑定目录"), {
      target: { value: " /srv/luwu/core-v2 " },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "保存新目录" }));
    await waitFor(() =>
      expect(updateBindingPath).toHaveBeenCalledWith("bind-1", "/srv/luwu/core-v2", 2),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "修改绑定目录" })).toBeNull());

    fireEvent.click(within(section).getByRole("button", { name: "解除绑定" }));
    const removeDialog = screen.getByRole("dialog", { name: "解除仓库绑定" });
    expect(removeDialog.textContent).toContain("未被分工引用的绑定将直接删除");
    expect(removeDialog.textContent).toContain("不会删除节点磁盘上的代码目录");
    fireEvent.click(within(removeDialog).getByRole("button", { name: "确认解除" }));
    await waitFor(() => expect(removeBinding).toHaveBeenCalledWith("bind-1", 2));

    fireEvent.click(within(section).getByRole("button", { name: "显示已归档" }));
    await waitFor(() => expect(listBindings).toHaveBeenCalledWith("proj-1", true));
    await waitFor(() => expect(within(section).getByText("/srv/luwu/old")).toBeTruthy());
    const archivedRow = within(section)
      .getAllByRole("listitem")
      .find((li) => within(li).queryByText("/srv/luwu/old"))!;
    expect(within(archivedRow).getByText("已归档")).toBeTruthy();
    expect(within(archivedRow).queryByRole("button", { name: "确认绑定" })).toBeNull();
    expect(within(archivedRow).queryByRole("button", { name: "解除绑定" })).toBeNull();
    fireEvent.click(within(archivedRow).getByRole("button", { name: "恢复绑定" }));
    await waitFor(() => expect(restoreBinding).toHaveBeenCalledWith("bind-arch", 6));
  });

  it("预设：更多 ▾ 里改名只发 name 并带修订、归档与恢复、显示已归档才传 true", async () => {
    const archivedBot = bot({ id: "bot-arch", name: "旧预设", revision: 2, archived_at: 4 });
    const listBots = vi.fn(async (_projectId: string, includeArchived?: boolean) =>
      includeArchived ? [bot(), archivedBot] : [bot()],
    );
    const updateBot = vi.fn(async (_id: string, input: { name?: string }) =>
      bot({ name: input.name ?? "实现 Bot" }),
    );
    const archiveBot = vi.fn(async () => bot({ archived_at: 6 }));
    const restoreBot = vi.fn(async () => bot({ archived_at: null }));
    const client = makeClient({ listBots, updateBot, archiveBot, restoreBot });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /Agent 预设/ }));
    const section = await screen.findByLabelText("Agent 预设");
    await waitFor(() => expect(within(section).getAllByText("实现 Bot")[0]!).toBeTruthy());

    fireEvent.click(within(section).getByRole("button", { name: "更多 ▾" }));
    fireEvent.click(within(section).getByRole("menuitem", { name: "改名" }));
    let dialog = screen.getByRole("dialog", { name: "修改预设名字" });
    expect((within(dialog).getByLabelText("新的预设名字") as HTMLInputElement).value).toBe(
      "实现 Bot",
    );
    fireEvent.change(within(dialog).getByLabelText("新的预设名字"), {
      target: { value: "实现 Bot 二号" },
    });
    fireEvent.keyDown(document, { key: "Escape" });
    expect(within(dialog).getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(within(dialog).getByRole("button", { name: "放弃更改并关闭" }));
    expect(screen.queryByRole("dialog", { name: "修改预设名字" })).toBeNull();
    expect(updateBot).not.toHaveBeenCalled();

    fireEvent.click(within(section).getByRole("button", { name: "更多 ▾" }));
    fireEvent.click(within(section).getByRole("menuitem", { name: "改名" }));
    dialog = screen.getByRole("dialog", { name: "修改预设名字" });
    fireEvent.change(within(dialog).getByLabelText("新的预设名字"), {
      target: { value: " 实现 Bot 二号 " },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "保存名字" }));
    await waitFor(() => expect(updateBot).toHaveBeenCalledWith("bot-1", { name: "实现 Bot 二号" }, 5));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "修改预设名字" })).toBeNull());

    fireEvent.click(within(section).getByRole("button", { name: "更多 ▾" }));
    fireEvent.click(within(section).getByRole("menuitem", { name: "归档预设" }));
    const archiveDialog = screen.getByRole("dialog", { name: "归档预设" });
    fireEvent.click(within(archiveDialog).getByRole("button", { name: "确认归档" }));
    await waitFor(() => expect(archiveBot).toHaveBeenCalledWith("bot-1", 5));

    fireEvent.click(within(section).getByRole("button", { name: "显示已归档" }));
    await waitFor(() => expect(listBots).toHaveBeenCalledWith("proj-1", true));
    await waitFor(() => expect(within(section).getAllByText("旧预设")[0]!).toBeTruthy());
    const archivedRow = within(section)
      .getAllByRole("listitem")
      .find((li) => within(li).queryByText("旧预设"))!;
    expect(within(archivedRow).getByText("已归档")).toBeTruthy();
    // 选中归档预设：详情只给「恢复预设」，没有编辑 / 更多。
    fireEvent.click(archivedRow);
    const archivedDetail = await within(section).findByLabelText("预设详情：旧预设");
    expect(within(section).queryByRole("button", { name: "编辑" })).toBeNull();
    expect(within(section).queryByRole("button", { name: "更多 ▾" })).toBeNull();
    fireEvent.click(within(archivedDetail).getByRole("button", { name: "恢复预设" }));
    await waitFor(() => expect(restoreBot).toHaveBeenCalledWith("bot-arch", 2));
  });

  it("项目材料：编辑名称与来源引用、归档与恢复、显示已归档才传 true", async () => {
    const archivedMaterial = material({ id: "mat-arch", name: "旧材料", archived_at: 8 });
    const listMaterials = vi.fn(async (_projectId: string, includeArchived?: boolean) =>
      includeArchived ? [material(), archivedMaterial] : [material()],
    );
    const updateMaterial = vi.fn(async (_id: string, input: { name: string; source_ref?: string }) =>
      material({ name: input.name, source_ref: input.source_ref }),
    );
    const archiveMaterial = vi.fn(async () => material({ archived_at: 12 }));
    const restoreMaterial = vi.fn(async () => material({ archived_at: null }));
    const client = makeClient({ listMaterials, updateMaterial, archiveMaterial, restoreMaterial });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(await screen.findByRole("button", { name: /项目材料/ }));
    const section = await screen.findByLabelText("项目材料");
    await waitFor(() => expect(within(section).getByText("接口约定")).toBeTruthy());

    fireEvent.click(within(section).getByRole("button", { name: "编辑材料" }));
    let dialog = screen.getByRole("dialog", { name: "编辑材料信息" });
    expect((within(dialog).getByLabelText("材料名称") as HTMLInputElement).value).toBe("接口约定");
    expect((within(dialog).getByLabelText("来源引用") as HTMLInputElement).value).toBe(
      "docs/contract.md",
    );
    fireEvent.change(within(dialog).getByLabelText("材料名称"), {
      target: { value: "接口约定 v2" },
    });
    fireEvent.keyDown(document, { key: "Escape" });
    expect(within(dialog).getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(within(dialog).getByRole("button", { name: "放弃更改并关闭" }));
    expect(screen.queryByRole("dialog", { name: "编辑材料信息" })).toBeNull();
    expect(updateMaterial).not.toHaveBeenCalled();

    fireEvent.click(within(section).getByRole("button", { name: "编辑材料" }));
    dialog = screen.getByRole("dialog", { name: "编辑材料信息" });
    fireEvent.change(within(dialog).getByLabelText("材料名称"), { target: { value: " 接口约定 v2 " } });
    fireEvent.change(within(dialog).getByLabelText("来源引用"), { target: { value: " docs/v2.md " } });
    fireEvent.click(within(dialog).getByRole("button", { name: "保存修改" }));
    await waitFor(() =>
      expect(updateMaterial).toHaveBeenCalledWith("mat-1", {
        name: "接口约定 v2",
        source_ref: "docs/v2.md",
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "编辑材料信息" })).toBeNull());

    fireEvent.click(within(section).getByRole("button", { name: "归档材料" }));
    const archiveDialog = screen.getByRole("dialog", { name: "归档材料" });
    fireEvent.click(within(archiveDialog).getByRole("button", { name: "确认归档" }));
    await waitFor(() => expect(archiveMaterial).toHaveBeenCalledWith("mat-1"));

    fireEvent.click(within(section).getByRole("button", { name: "显示已归档" }));
    await waitFor(() => expect(listMaterials).toHaveBeenCalledWith("proj-1", true));
    await waitFor(() => expect(within(section).getByText("旧材料")).toBeTruthy());
    const archivedRow = within(section)
      .getAllByRole("listitem")
      .find((li) => within(li).queryByText("旧材料"))!;
    expect(within(archivedRow).getByText("已归档")).toBeTruthy();
    expect(within(archivedRow).queryByRole("button", { name: "追加新版本" })).toBeNull();
    expect(within(archivedRow).queryByRole("button", { name: "归档材料" })).toBeNull();
    fireEvent.click(within(archivedRow).getByRole("button", { name: "恢复材料" }));
    await waitFor(() => expect(restoreMaterial).toHaveBeenCalledWith("mat-arch"));
  });

  it("速览抽屉：归档的逻辑仓库额外显示「归档状态：已归档」一行", async () => {
    const listRepositories = vi.fn(async () => [repository({ archived_at: 5 })]);
    const client = makeClient({ listRepositories });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    await openFirstProject();
    fireEvent.click(screen.getByRole("button", { name: /仓库绑定/ }));
    const section = await screen.findByLabelText("仓库绑定");
    const chip = within(section)
      .getAllByRole("button", { name: /逻辑仓库.*luwu-core/ })
      .find((button) => button.className.includes("entity-chip"))!;
    fireEvent.click(chip);
    const drawer = await screen.findByRole("dialog", { name: "逻辑仓库速览" });
    await waitFor(() => expect(within(drawer).getByText("归档状态")).toBeTruthy());
    expect(within(drawer).getByText("已归档")).toBeTruthy();
  });
});
