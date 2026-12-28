import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type {
  BindingView,
  BotView,
  LuWuClient,
  NodeView,
  ProjectView,
  ProvisionJobView,
  RepositoryView,
} from "../../api/client";
import { ProjectsPage } from "./ProjectsPage";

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

const bot: BotView = {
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
      budget: {
        input_limit_bytes: 200000,
        reserved_output_bytes: 40000,
        reserved_system_bytes: 20000,
      },
      materials: [],
    },
    content_digest: "abcdef0123456789abcdef0123456789",
    created_by: "act-1",
    created_at: 1,
  },
  created_at: 1,
  updated_at: 1,
};

const job = (over: Partial<ProvisionJobView> = {}): ProvisionJobView => ({
  id: "job-1",
  node_id: "node-1",
  kind: "repo_distribution",
  state: "running",
  steps: [
    { name: "resolve", state: "succeeded", detail: "已解析到 main" },
    { name: "fetch", state: "running", detail: "正在从远程来源取仓库" },
  ],
  created_at: Date.UTC(2026, 2, 1, 12, 0, 0),
  ...over,
});

/** 没有分发接口的客户端：这就是旧服务或未启用托管时的样子。 */
function makeLegacyClient() {
  return {
    listProjects: vi.fn(async () => ({ projects: [project()], workspaceId: "ws-1" })),
    listRepositories: vi.fn(async () => [repository()]),
    listBindings: vi.fn(async () => [binding()]),
    listBots: vi.fn(async () => [bot]),
    listNodes: vi.fn(async () => [node]),
  } as unknown as LuWuClient;
}

function makeClient(overrides: Partial<Record<string, unknown>> = {}) {
  const client = {
    listProjects: vi.fn(async () => ({ projects: [project()], workspaceId: "ws-1" })),
    listRepositories: vi.fn(async () => [repository()]),
    listBindings: vi.fn(async () => [] as BindingView[]),
    listBots: vi.fn(async () => [bot]),
    listNodes: vi.fn(async () => [node]),
    distributeRepository: vi.fn(async () => job()),
    getProvisionJob: vi.fn(async () => job({ state: "succeeded" })),
    cancelProvisionJob: vi.fn(async () => job({ state: "cancelled" })),
    retryProvisionJob: vi.fn(async () => job({ id: "job-2", state: "queued" })),
    confirmBinding: vi.fn(async () => binding({ state: "confirmed" })),
    createBinding: vi.fn(async () => binding({ id: "bind-2" })),
    ...overrides,
  } as unknown as LuWuClient;
  return client as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
}

/** 进入第一个项目并停在逻辑仓库页签。 */
async function openRepos(client: LuWuClient) {
  render(<ProjectsPage client={client} />);
  await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
  fireEvent.click(screen.getByRole("button", { name: "查看项目" }));
  await waitFor(() => expect(screen.getByRole("heading", { name: "控制面" })).toBeTruthy());
  await waitFor(() => expect(screen.getByLabelText("逻辑仓库")).toBeTruthy());
}

/** 从仓库行打开分发抽屉。 */
async function openDistributionDrawer() {
  const repos = screen.getByLabelText("逻辑仓库");
  fireEvent.click(within(repos).getByRole("button", { name: /分发到节点/ }));
  return screen.getByRole("dialog", { name: "分发到节点：luwu-core" });
}

/** 填好分发表单的五个字段。 */
function fillDistribution(
  drawer: HTMLElement,
  values: {
    node?: string;
    path?: string;
    remote?: string;
    ref?: string;
    credential?: string;
  } = {},
) {
  fireEvent.change(within(drawer).getByLabelText("分发到节点"), {
    target: { value: values.node ?? "node-1" },
  });
  fireEvent.change(within(drawer).getByLabelText("节点上的路径"), {
    target: { value: values.path ?? "/srv/luwu/core" },
  });
  fireEvent.change(within(drawer).getByLabelText("远程来源"), {
    target: { value: values.remote ?? "git@github.com:org/luwu.git" },
  });
  fireEvent.change(within(drawer).getByLabelText("引用（ref）"), {
    target: { value: values.ref ?? "main" },
  });
  if (values.credential !== undefined) {
    fireEvent.change(within(drawer).getByLabelText("凭据引用"), {
      target: { value: values.credential },
    });
  }
}

describe("项目页：未启用分发时保持原样", () => {
  it("客户端没有分发接口时，仓库行不出现分发入口，原有登记与绑定行为不变", async () => {
    const client = makeLegacyClient();
    await openRepos(client);

    expect(screen.queryByRole("button", { name: /分发到节点/ })).toBeNull();
    const repos = screen.getByLabelText("逻辑仓库");
    expect(within(repos).getByText("luwu-core")).toBeTruthy();
    expect(within(repos).getByRole("button", { name: "登记仓库" })).toBeTruthy();
    // 手工绑定子页签照旧可用。
    fireEvent.click(screen.getByRole("button", { name: /仓库绑定/ }));
    await waitFor(() => expect(screen.getByLabelText("仓库绑定")).toBeTruthy());
  });

  it("服务端明确 enabled=false 时不出现分发入口：托管路径没启用就保持旧的仓库行", async () => {
    const client = makeClient({
      getManagedNodes: vi.fn(async () => ({
        enabled: false,
        profiles: [],
        jobs: [],
        packages: [],
      })),
    });
    await openRepos(client);
    await waitFor(() => expect(client.getManagedNodes).toHaveBeenCalled());

    expect(screen.queryByRole("button", { name: /分发到节点/ })).toBeNull();
    expect(within(screen.getByLabelText("逻辑仓库")).getByText("luwu-core")).toBeTruthy();
  });

  it("服务端明确 enabled=true 时仓库行才给出分发入口", async () => {
    const client = makeClient({
      getManagedNodes: vi.fn(async () => ({
        enabled: true,
        profiles: [],
        jobs: [],
        packages: ["hc", "git", "codex"],
      })),
    });
    await openRepos(client);
    await waitFor(() => expect(screen.getByRole("button", { name: /分发到节点/ })).toBeTruthy());
  });
});

describe("项目页：分发到节点", () => {
  it("仓库行给出分发入口；字段没填齐时不能提交，提交后带上 server 要的六项", async () => {
    const client = makeClient();
    await openRepos(client);

    const drawer = await openDistributionDrawer();
    const start = within(drawer).getByRole("button", { name: "开始分发" }) as HTMLButtonElement;
    expect(start.disabled).toBe(true);

    fillDistribution(drawer);
    expect(start.disabled).toBe(false);
    fireEvent.click(start);

    await waitFor(() =>
      expect(client.distributeRepository).toHaveBeenCalledWith("proj-1", {
        node_id: "node-1",
        repo_id: "repo-1",
        path: "/srv/luwu/core",
        remote: "git@github.com:org/luwu.git",
        ref: "main",
        credential_ref: "",
      }),
    );
  });

  it("选中节点后展示它会用到的根目录与第一个连接地址", async () => {
    const client = makeClient();
    await openRepos(client);

    const drawer = await openDistributionDrawer();
    fireEvent.change(within(drawer).getByLabelText("分发到节点"), {
      target: { value: "node-1" },
    });
    expect(drawer.textContent).toContain("/srv/luwu");
    expect(drawer.textContent).toContain("unix:///run/luwu.sock");
  });

  it("提交后看服务端给的任务与步骤日志，进行中可以取消（只发请求，结论仍按服务端状态）", async () => {
    const client = makeClient();
    await openRepos(client);

    const drawer = await openDistributionDrawer();
    fillDistribution(drawer);
    fireEvent.click(within(drawer).getByRole("button", { name: "开始分发" }));

    const panel = await within(drawer).findByRole("region", { name: "分发步骤日志" });
    expect(within(panel).getByText("resolve")).toBeTruthy();
    expect(within(panel).getByText("已解析到 main")).toBeTruthy();
    expect(within(panel).getByText("正在从远程来源取仓库")).toBeTruthy();

    fireEvent.click(within(panel).getByRole("button", { name: "取消分发" }));
    await waitFor(() => expect(client.cancelProvisionJob).toHaveBeenCalledWith("job-1"));
    // 回执是服务端给的「已取消」，界面不自己把状态写成功。
    await waitFor(() =>
      expect(
        within(screen.getByRole("region", { name: "分发步骤日志" })).getByText("已取消"),
      ).toBeTruthy(),
    );
  });

  it("分发失败后可以重试；失败原因原样显示在任务卡上", async () => {
    const client = makeClient({
      distributeRepository: vi.fn(async () =>
        job({ state: "failed", error: "远端目录不在允许的根目录内", steps: [] }),
      ),
    });
    await openRepos(client);

    const drawer = await openDistributionDrawer();
    fillDistribution(drawer);
    fireEvent.click(within(drawer).getByRole("button", { name: "开始分发" }));

    const panel = await within(drawer).findByRole("region", { name: "分发步骤日志" });
    expect(within(panel).getByText("远端目录不在允许的根目录内")).toBeTruthy();
    fireEvent.click(within(panel).getByRole("button", { name: /重试分发/ }));
    await waitFor(() => expect(client.retryProvisionJob).toHaveBeenCalledWith("job-1"));
  });

  it("成功之后展示观测证据，并复用现有的人工确认绑定走 If-Match 确认", async () => {
    const head = "a".repeat(40);
    const confirmed = binding({
      id: "bind-9",
      state: "confirmed",
      observed_head: head,
      observed_dirty: true,
      revision: 8,
    });
    let saved = false;
    const client = makeClient({
      listBindings: vi.fn(async () => [saved ? confirmed : binding({ id: "bind-9", revision: 7 })]),
      distributeRepository: vi.fn(async () =>
        job({
          state: "succeeded",
          head,
          dirty: true,
          binding_id: "bind-9",
          steps: [{ name: "observe", state: "succeeded", detail: "节点报回 HEAD" }],
        }),
      ),
      confirmBinding: vi.fn(async () => {
        saved = true;
        return confirmed;
      }),
    });
    await openRepos(client);

    const drawer = await openDistributionDrawer();
    fillDistribution(drawer);
    fireEvent.click(within(drawer).getByRole("button", { name: "开始分发" }));

    const evidence = await within(drawer).findByLabelText("分发结果观测");
    expect(evidence.textContent).toContain(head);
    expect(evidence.textContent).toContain("有");
    expect(evidence.textContent).toContain("bind-9");

    fireEvent.click(within(evidence).getByRole("button", { name: "确认绑定" }));
    const dialog = screen.getByRole("dialog", { name: "人工确认仓库绑定" });
    expect((within(dialog).getByLabelText("确认的 HEAD") as HTMLInputElement).value).toBe(head);
    expect(
      (within(dialog).getByLabelText("工作区有未提交改动") as HTMLInputElement).checked,
    ).toBe(true);

    fireEvent.click(within(dialog).getByRole("button", { name: "保存确认" }));
    await waitFor(() =>
      expect(client.confirmBinding).toHaveBeenCalledWith("bind-9", head, true, 7),
    );
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "人工确认仓库绑定" })).toBeNull(),
    );
  });

  it("人工确认弹窗上按 ESC 只关弹窗，不连分发抽屉一起关掉", async () => {
    const client = makeClient({
      listBindings: vi.fn(async () => [binding({ id: "bind-9", revision: 7 })]),
      distributeRepository: vi.fn(async () =>
        job({ state: "succeeded", head: "b".repeat(40), dirty: false, binding_id: "bind-9", steps: [] }),
      ),
    });
    await openRepos(client);

    const drawer = await openDistributionDrawer();
    fillDistribution(drawer);
    fireEvent.click(within(drawer).getByRole("button", { name: "开始分发" }));
    const evidence = await within(drawer).findByLabelText("分发结果观测");
    fireEvent.click(within(evidence).getByRole("button", { name: "确认绑定" }));
    expect(screen.getByRole("dialog", { name: "人工确认仓库绑定" })).toBeTruthy();

    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "人工确认仓库绑定" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "分发到节点：luwu-core" })).toBeTruthy();
  });

  it("状态未知的分发作业只给核对与显式确认后的结束，不给重试", async () => {
    const client = makeClient({
      distributeRepository: vi.fn(async () => job({ state: "unknown", steps: [] })),
    });
    await openRepos(client);

    const drawer = await openDistributionDrawer();
    fillDistribution(drawer);
    fireEvent.click(within(drawer).getByRole("button", { name: "开始分发" }));

    const panel = await within(drawer).findByRole("region", { name: "分发步骤日志" });
    expect(within(panel).getByText("状态未知，需要核对")).toBeTruthy();
    expect(within(panel).queryByRole("button", { name: /重试分发/ })).toBeNull();
    // 状态未知不等于成功：不展示观测证据，也不给确认绑定。
    expect(within(drawer).queryByLabelText("分发结果观测")).toBeNull();

    const resolve = within(panel).getByRole("button", {
      name: "已核对，结束此作业",
    }) as HTMLButtonElement;
    expect(resolve.disabled).toBe(true);
    fireEvent.click(within(panel).getByLabelText("我已在目标节点上核对过实际结果"));
    fireEvent.click(resolve);
    await waitFor(() => expect(client.cancelProvisionJob).toHaveBeenCalledWith("job-1"));
    expect(client.getProvisionJob).not.toHaveBeenCalled();
  });

  it("凭据说明与占位符写清 SSH / 私有 HTTPS / 留空规则，不再出现旧写法", async () => {
    const client = makeClient();
    await openRepos(client);
    const drawer = await openDistributionDrawer();

    fireEvent.click(within(drawer).getByRole("button", { name: "凭据引用填写说明" }));
    const tip = await screen.findByRole("region", { name: "凭据引用填写说明" });
    expect(tip.textContent).toContain("deploy_key");
    expect(tip.textContent).toContain("github_ro");
    expect(tip.textContent).toContain("agent");
    expect(tip.textContent).toContain("留空");
    expect(tip.textContent).not.toContain("key:deploy");
    expect(tip.textContent).not.toContain("token:github");

    const input = within(drawer).getByLabelText("凭据引用") as HTMLInputElement;
    expect(input.placeholder).toContain("deploy_key");
    expect(input.placeholder).toContain("github_ro");
    expect(input.placeholder).not.toContain("agent:default");

    fireEvent.click(within(drawer).getByRole("button", { name: "远程来源填写说明" }));
    const remoteTip = await screen.findByRole("region", { name: "远程来源填写说明" });
    expect(remoteTip.textContent).toContain("--git-http-allow-host");
    expect(remoteTip.textContent).toContain("明文 HTTP");
  });

  it("远端地址填 http:// 时就地警告明文 HTTP 仅限白名单放行的内网", async () => {
    const client = makeClient();
    await openRepos(client);
    const drawer = await openDistributionDrawer();

    const remoteInput = within(drawer).getByLabelText("远程来源");
    fireEvent.change(remoteInput, {
      target: { value: "http://git.internal:8080/org/luwu.git" },
    });
    const warning = within(drawer).getByRole("alert");
    expect(warning.textContent).toContain("明文 HTTP");
    expect(warning.textContent).toContain("--git-http-allow-host");
    expect(warning.textContent).toContain("明文传输");
    expect(warning.textContent).toContain("受信任内网");

    fireEvent.change(remoteInput, {
      target: { value: "https://github.com/org/luwu.git" },
    });
    expect(within(drawer).queryByRole("alert")).toBeNull();
  });
});
