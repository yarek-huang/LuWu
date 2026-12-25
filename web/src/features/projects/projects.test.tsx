import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type {
  BindingView,
  BotConfigView,
  BotView,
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

describe("项目页", () => {
  it("列出项目与修订，创建项目后重新读取列表", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);

    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    expect(screen.getByText("修订 4")).toBeTruthy();

    fireEvent.change(screen.getByLabelText("项目名"), { target: { value: "第二个项目" } });
    fireEvent.click(screen.getByRole("button", { name: "创建项目" }));

    await waitFor(() => expect(client.createProject).toHaveBeenCalledWith("第二个项目"));
    await waitFor(() => expect(client.listProjects).toHaveBeenCalledTimes(2));
  });

  it("改名把页面读到的修订交给服务端（If-Match）", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "改名" }));
    fireEvent.change(screen.getByLabelText("新的项目名"), { target: { value: "改名后的项目" } });
    fireEvent.click(screen.getByRole("button", { name: "保存改名" }));

    await waitFor(() => expect(client.renameProject).toHaveBeenCalledWith("proj-1", "改名后的项目", 4));
  });

  it("项目内列出并登记逻辑仓库、绑定与 Bot", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "查看项目" }));
    await waitFor(() => expect(screen.getAllByText("luwu-core").length).toBeGreaterThan(0));
    // 绑定区里显示的是人工可读的仓库标识，不是裸 id。
    const bindingSection = screen.getByLabelText("仓库绑定");
    expect(within(bindingSection).getAllByText("luwu-core").length).toBeGreaterThan(0);
    expect(within(bindingSection).getByText("/srv/luwu/core")).toBeTruthy();
    expect(screen.getByText("实现 Bot")).toBeTruthy();
    expect(screen.getByText(/第 1 版 · 实现工程师 · codex/)).toBeTruthy();

    fireEvent.change(screen.getByLabelText("逻辑仓库标识"), { target: { value: "luwu-web" } });
    fireEvent.click(screen.getByRole("button", { name: "登记仓库" }));
    await waitFor(() => expect(client.createRepository).toHaveBeenCalledWith("proj-1", "luwu-web", ""));

    fireEvent.change(screen.getByLabelText("绑定的逻辑仓库"), { target: { value: "repo-1" } });
    fireEvent.change(screen.getByLabelText("绑定的节点"), { target: { value: "node-1" } });
    fireEvent.change(screen.getByLabelText("绑定目录"), { target: { value: "/srv/luwu/web" } });
    fireEvent.click(screen.getByRole("button", { name: "登记绑定" }));
    await waitFor(() =>
      expect(client.createBinding).toHaveBeenCalledWith("proj-1", {
        repo_id: "repo-1",
        node_id: "node-1",
        path: "/srv/luwu/web",
        confirmed: false,
      }),
    );
  });

  it("确认绑定与新增 Bot 版本都带上修订", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "查看项目" }));
    await waitFor(() => expect(screen.getByText("/srv/luwu/core")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "确认绑定" }));
    fireEvent.change(screen.getByLabelText("确认的 HEAD"), { target: { value: "b".repeat(40) } });
    fireEvent.click(screen.getByRole("button", { name: "保存确认" }));
    await waitFor(() => expect(client.confirmBinding).toHaveBeenCalledWith("bind-1", "b".repeat(40), false, 2));

    // Bot 区里的「新增版本」按钮在 Bot 行上；打开后表单预填当前版本。
    const botSection = screen.getByLabelText("Bot");
    fireEvent.click(within(botSection).getByRole("button", { name: "新增版本" }));
    await waitFor(() => expect(screen.getByLabelText("实现 Bot 新版本 角色")).toBeTruthy());
    expect((screen.getByLabelText("实现 Bot 新版本 角色") as HTMLInputElement).value).toBe("实现工程师");
    fireEvent.click(within(botSection).getByRole("button", { name: "保存新版本" }));

    await waitFor(() => expect(client.createBotVersion).toHaveBeenCalled());
    const [botId, config, revision] = callsOf(client.createBotVersion)[0] as [string, BotConfigView, number];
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
  });

  it("创建 Bot 时把表单里的配置原样发出去", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "查看项目" }));
    await waitFor(() => expect(screen.getByText("实现 Bot")).toBeTruthy());

    fireEvent.change(screen.getByLabelText("Bot 名字"), { target: { value: "复核 Bot" } });
    fireEvent.change(screen.getByLabelText("新 Bot 角色"), { target: { value: "复核者" } });
    fireEvent.change(screen.getByLabelText("新 Bot 编程工具名"), { target: { value: "codex" } });
    fireEvent.change(screen.getByLabelText("新 Bot 成本来源"), { target: { value: "subscription" } });
    fireEvent.click(screen.getByRole("button", { name: "创建 Bot" }));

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
  });

  it("服务端拒绝时把原因显示出来", async () => {
    const client = makeClient({
      createProject: vi.fn(async () => {
        throw Object.assign(new Error("名字过长"), {
          error: { code: "INVALID_BODY", message: "name 过长", retryable: false },
        });
      }),
    });
    render(<ProjectsPage client={client} />);
    await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());

    fireEvent.change(screen.getByLabelText("项目名"), { target: { value: "超长名字" } });
    fireEvent.click(screen.getByRole("button", { name: "创建项目" }));

    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("name 过长"));
    expect(screen.getByRole("alert").textContent).toContain("INVALID_BODY");
  });
});
