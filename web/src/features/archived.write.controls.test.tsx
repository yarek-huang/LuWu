import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type {
  BindingView,
  CapabilityView,
  LuWuClient,
  ManagedNodesView,
  MaterialView,
  NodeView,
  ProjectView,
  TaskView,
} from "../api/client";
import { NodesPage } from "./nodes/NodesPage";
import { ProjectsPage } from "./projects/ProjectsPage";
import { TasksPage } from "./tasks/TasksPage";

// 归档 = 逻辑删除（#88）：归档对象在界面里要几乎等于已删除——除了只读查看与「恢复」，
// 归档对象（及其归档父级下）不出现任何写控件。这个文件是这条原则的回归网。

const ARCHIVED_AT = Date.UTC(2026, 2, 2, 12, 0, 0);

const node = (over: Partial<NodeView> = {}): NodeView => ({
  id: "node-1",
  workspace_id: "ws-1",
  display_name: "本机",
  identity_state: "unverified",
  os: "linux",
  allowed_root: "/srv/luwu",
  trusted_capability_snapshot_id: null,
  revision: 2,
  created_at: Date.UTC(2026, 2, 1, 12, 0, 0),
  updated_at: Date.UTC(2026, 2, 1, 12, 0, 0),
  endpoints: [
    { id: "ep-1", connection_ref: "unix:///run/luwu.sock", state: "pending", revision: 1 },
    { id: "ep-2", connection_ref: "tcp://10.0.0.2:7000", state: "pending", revision: 1 },
  ],
  ...over,
});

const capability = (over: Partial<CapabilityView> = {}): CapabilityView => ({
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
  ...over,
});

const managedWith = (nodeId: string): ManagedNodesView => ({
  enabled: true,
  profiles: [
    {
      node_id: nodeId,
      host: "10.0.0.2",
      port: 22,
      user: "ubuntu",
      credential_ref: "agent",
      host_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample",
    },
  ],
  jobs: [],
  packages: ["hc", "git", "codex"],
});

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

const material = (over: Partial<MaterialView> = {}): MaterialView => ({
  id: "mat-1",
  project_id: "proj-1",
  name: "接口约定",
  scope: "project",
  sensitivity: "normal",
  source_ref: "",
  current_revision: 1,
  created_at: 1,
  updated_at: 1,
  version: {
    revision: 1,
    content_digest: "sha256:abc",
    byte_size: 128,
    blob_ref: "blobs/abc",
    confirmed_by: "actor-1",
    created_at: 1,
    authorized: true,
    note: "",
  },
  ...over,
});

const task = (over: Partial<TaskView> = {}): TaskView => ({
  id: "task-1",
  project_id: "proj-1",
  title: "把派发做成人工确认",
  goal: "预检不过不许派发",
  state: "draft",
  revision: 3,
  acceptance_items: [
    { item_id: "item-1", stable_key: "item-1", text: "预检不过不许派发", required: true, verification_method: "automated_test" },
  ],
  assignments: [{ id: "asg-1", bot_id: "bot-1", required: true, goal: "实现工作台", review_state: "none", revision: 2 }],
  active_run_count: 0,
  created_at: 1,
  updated_at: 1,
  ...over,
});

function makeClient(overrides: Partial<Record<string, unknown>> = {}) {
  const client = {
    // 节点
    listNodes: vi.fn(async () => [node()]),
    addNodeEndpoint: vi.fn(async () => ({ id: "ep-3", connection_ref: "tcp://10.0.0.9:7000", state: "pending", revision: 1 })),
    deleteNodeEndpoint: vi.fn(async () => undefined),
    nodeCheck: vi.fn(async () => ({ check: capability(), trusted: true, identity_state: "confirmed" })),
    listNodeCapabilities: vi.fn(async () => [capability()]),
    getManagedNodes: vi.fn(async () => managedWith("node-1")),
    updateManagedNodeCredential: vi.fn(async () => undefined),
    // 项目
    listProjects: vi.fn(async () => ({ projects: [project()], workspaceId: "ws-1" })),
    listRepositories: vi.fn(async () => [
      {
        id: "repo-1",
        project_id: "proj-1",
        logical_key: "luwu-core",
        default_baseline: "0123456789abcdef0123456789abcdef01234567",
        revision: 1,
        created_at: 1,
        updated_at: 1,
      },
    ]),
    listBindings: vi.fn(async () => [binding()]),
    listBots: vi.fn(async () => [
      {
        id: "bot-1",
        project_id: "proj-1",
        name: "实现 Bot",
        enabled: true,
        max_concurrency: 1,
        revision: 5,
        created_at: 1,
        updated_at: 1,
      },
    ]),
    listMaterials: vi.fn(async () => [material()]),
    // 客户端能力：这些方法存在与否决定各页签的写入口与「显示已归档」开关出不出来。
    createRepository: vi.fn(async () => ({ id: "repo-2" })),
    updateRepository: vi.fn(async () => ({ id: "repo-1" })),
    removeRepository: vi.fn(async () => ({ mode: "archived" })),
    restoreRepository: vi.fn(async () => ({ id: "repo-1" })),
    createRepositoryAlias: vi.fn(async () => ({ id: "alias-2" })),
    deleteRepositoryAlias: vi.fn(async () => undefined),
    distributeRepository: vi.fn(async () => ({ job_id: "job-1" })),
    createBinding: vi.fn(async () => binding({ id: "bind-2" })),
    updateBindingPath: vi.fn(async () => binding()),
    removeBinding: vi.fn(async () => ({ mode: "archived" })),
    restoreBinding: vi.fn(async () => binding()),
    confirmBinding: vi.fn(async () => binding({ state: "confirmed" })),
    createBot: vi.fn(async () => ({ id: "bot-2" })),
    createBotVersion: vi.fn(async () => ({ version: {}, currentVersionId: "bv-2" })),
    updateBot: vi.fn(async () => ({ id: "bot-1" })),
    archiveBot: vi.fn(async () => undefined),
    restoreBot: vi.fn(async () => ({ id: "bot-1" })),
    createMaterial: vi.fn(async () => ({ id: "mat-2" })),
    createMaterialVersion: vi.fn(async () => ({ id: "mat-1" })),
    authorizeMaterialVersion: vi.fn(async () => ({ id: "mat-1" })),
    updateMaterial: vi.fn(async () => ({ id: "mat-1" })),
    archiveMaterial: vi.fn(async () => undefined),
    restoreMaterial: vi.fn(async () => ({ id: "mat-1" })),
    // 任务
    listTasks: vi.fn(async () => [task()]),
    getTask: vi.fn(async () => task()),
    getAssignment: vi.fn(async () => ({
      id: "asg-1",
      task_id: "task-1",
      project_id: "proj-1",
      bot_id: "bot-1",
      required: true,
      goal: "实现工作台",
      expected_delivery: "",
      review_state: "none",
      prerequisites: [],
      revision: 2,
      runs: [],
      created_at: 1,
      updated_at: 1,
    })),
    ...overrides,
  } as unknown as LuWuClient;
  return client as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
}

/** openNodeDetail 进入第一个节点的详情（主从双栏默认不自动选中）。 */
async function openNodeDetail() {
  fireEvent.click(screen.getByRole("button", { name: "查看节点" }));
  await screen.findByLabelText("端点");
}

/** openProject 进入第一个项目的详情。 */
async function openProject() {
  fireEvent.click(await screen.findByRole("button", { name: "查看项目" }));
  await screen.findByLabelText("逻辑仓库");
}

describe("归档节点 = 逻辑删除（#88）：节点详情的写控件收起", () => {
  it("归档节点的端点与检查区不出现「追加端点」「发起检查」，只留只读端点清单", async () => {
    const client = makeClient({ listNodes: vi.fn(async () => [node({ archived_at: ARCHIVED_AT })]) });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByRole("button", { name: "查看节点" })).toBeTruthy());
    await openNodeDetail();

    expect(screen.getByText(/节点已归档：端点与检查都只读/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "追加端点" })).toBeNull();
    expect(screen.queryByRole("button", { name: "发起检查" })).toBeNull();
    // 只读清单还在：两条端点照旧列出来。
    expect(screen.getByText("tcp://10.0.0.2:7000")).toBeTruthy();
  });

  it("未归档节点的端点与检查区照旧有「追加端点」「发起检查」", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByRole("button", { name: "查看节点" })).toBeTruthy());
    await openNodeDetail();

    expect(screen.getByRole("button", { name: "追加端点" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "发起检查" })).toBeTruthy();
  });

  it("归档节点的托管画像行不出现「更换凭据」「重新装配」", async () => {
    const client = makeClient({ listNodes: vi.fn(async () => [node({ archived_at: ARCHIVED_AT })]) });
    render(<NodesPage client={client} />);
    const managed = await screen.findByLabelText("托管接入");
    const row = within(managed).getByText("已托管").closest("li")!;

    expect(row.textContent).toContain("10.0.0.2:22");
    expect(within(row).queryByRole("button", { name: "更换凭据" })).toBeNull();
    expect(within(row).queryByRole("button", { name: "重新装配" })).toBeNull();
  });

  it("未归档节点的托管画像行照旧有「更换凭据」「重新装配」", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    const managed = await screen.findByLabelText("托管接入");
    const row = within(managed).getByText("已托管").closest("li")!;

    expect(within(row).getByRole("button", { name: "更换凭据" })).toBeTruthy();
    expect(within(row).getByRole("button", { name: "重新装配" })).toBeTruthy();
  });
});

describe("归档项目 = 逻辑删除（#88）：各页签的写入口收起", () => {
  it("归档项目下仓库与绑定页签不出现写按钮，「显示已归档」开关保留", async () => {
    const client = makeClient({
      listProjects: vi.fn(async () => ({
        projects: [project({ archived_at: ARCHIVED_AT })],
        workspaceId: "ws-1",
      })),
    });
    render(<ProjectsPage client={client} />);
    await openProject();

    // 仓库页签：没有登记 / 编辑 / 移除，也没有分发入口；只读开关还在。
    expect(screen.getByRole("button", { name: "显示已归档" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /登记仓库/ })).toBeNull();
    expect(screen.queryByRole("button", { name: "编辑仓库" })).toBeNull();
    expect(screen.queryByRole("button", { name: "移除仓库" })).toBeNull();
    expect(screen.queryByRole("button", { name: /分发到节点/ })).toBeNull();
    expect(screen.queryByRole("button", { name: "改名" })).toBeNull();

    // 绑定页签：登记 / 确认 / 修改目录 / 解除绑定都收起，只读清单与开关保留。
    fireEvent.click(screen.getByRole("button", { name: /仓库绑定/ }));
    const bindingsSection = await screen.findByLabelText("仓库绑定");
    expect(within(bindingsSection).getByRole("button", { name: "显示已归档" })).toBeTruthy();
    expect(within(bindingsSection).queryByRole("button", { name: /登记绑定/ })).toBeNull();
    expect(within(bindingsSection).queryByRole("button", { name: "确认绑定" })).toBeNull();
    expect(within(bindingsSection).queryByRole("button", { name: "修改目录" })).toBeNull();
    expect(within(bindingsSection).queryByRole("button", { name: "解除绑定" })).toBeNull();
    expect(within(bindingsSection).getByText("/srv/luwu/core")).toBeTruthy();
  });

  it("归档项目下 Bot 与材料页签不出现写按钮，「显示已归档」开关保留", async () => {
    const client = makeClient({
      listProjects: vi.fn(async () => ({
        projects: [project({ archived_at: ARCHIVED_AT })],
        workspaceId: "ws-1",
      })),
    });
    render(<ProjectsPage client={client} />);
    await openProject();

    fireEvent.click(screen.getByRole("button", { name: /Agent 预设/ }));
    const botSection = await screen.findByLabelText("Agent 预设");
    expect(within(botSection).getByRole("button", { name: "显示已归档" })).toBeTruthy();
    expect(within(botSection).queryByRole("button", { name: /新建预设/ })).toBeNull();
    expect(within(botSection).queryByRole("button", { name: "编辑" })).toBeNull();
    expect(within(botSection).queryByRole("button", { name: "更多 ▾" })).toBeNull();
    expect(within(botSection).getAllByText("实现 Bot")[0]!).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /项目材料/ }));
    const materialSection = await screen.findByLabelText("项目材料");
    expect(within(materialSection).getByRole("button", { name: "显示已归档" })).toBeTruthy();
    expect(within(materialSection).queryByRole("button", { name: /登记材料/ })).toBeNull();
    expect(within(materialSection).queryByRole("button", { name: "追加新版本" })).toBeNull();
    expect(within(materialSection).queryByRole("button", { name: "编辑材料" })).toBeNull();
    expect(within(materialSection).queryByRole("button", { name: "归档材料" })).toBeNull();
    expect(within(materialSection).getByText("接口约定")).toBeTruthy();
  });

  it("未归档项目的仓库、绑定、Bot、材料页签照旧有写入口", async () => {
    const client = makeClient();
    render(<ProjectsPage client={client} />);
    await openProject();

    expect(screen.getByRole("button", { name: "改名" })).toBeTruthy();
    expect(screen.getByRole("button", { name: /登记仓库/ })).toBeTruthy();
    expect(screen.getByRole("button", { name: "编辑仓库" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "移除仓库" })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /仓库绑定/ }));
    const bindingsSection = await screen.findByLabelText("仓库绑定");
    expect(within(bindingsSection).getByRole("button", { name: /登记绑定/ })).toBeTruthy();
    expect(within(bindingsSection).getByRole("button", { name: "确认绑定" })).toBeTruthy();
    expect(within(bindingsSection).getByRole("button", { name: "解除绑定" })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /Agent 预设/ }));
    const botSection = await screen.findByLabelText("Agent 预设");
    expect(within(botSection).getByRole("button", { name: /新建预设/ })).toBeTruthy();
    expect(within(botSection).getByRole("button", { name: "编辑" })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: /项目材料/ }));
    const materialSection = await screen.findByLabelText("项目材料");
    expect(within(materialSection).getByRole("button", { name: /登记材料/ })).toBeTruthy();
    expect(within(materialSection).getByRole("button", { name: "追加新版本" })).toBeTruthy();
  });
});

describe("归档任务 = 逻辑删除（#88）：任务页的写操作收起", () => {
  it("归档任务的工作台不出现「新建分工」「编辑任务」「取消任务」，恢复入口保留", async () => {
    const client = makeClient({
      listTasks: vi.fn(async () => [task({ state: "archived", archived_at: ARCHIVED_AT, revision: 7 })]),
      getTask: vi.fn(async () => task({ state: "archived", archived_at: ARCHIVED_AT, revision: 7 })),
      restoreTask: vi.fn(async () => task({ state: "draft", revision: 8 })),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText(/另有 1 个已归档任务已收起/)).toBeTruthy());
    fireEvent.change(screen.getByLabelText("任务状态筛选"), { target: { value: "archived" } });
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());

    fireEvent.click(await screen.findByRole("button", { name: "管理工作台" }));
    const panel = await screen.findByLabelText("任务 把派发做成人工确认");

    expect(within(panel).queryByRole("button", { name: /新建分工/ })).toBeNull();
    expect(within(panel).queryByRole("button", { name: "编辑任务" })).toBeNull();
    expect(within(panel).getByText(/任务已归档：分工与验收都是只读/)).toBeTruthy();
    // 只读查看与恢复仍在。
    expect(within(panel).getByRole("button", { name: "恢复任务（取消归档）" })).toBeTruthy();

    // 风险操作页签：归档任务不给「取消任务」表单。
    fireEvent.click(within(panel).getByRole("button", { name: "任务风险操作（取消任务）" }));
    expect(within(panel).queryByLabelText("取消原因")).toBeNull();
    expect(within(panel).queryByRole("button", { name: "取消任务" })).toBeNull();

    // 人工验收页签：验收通过与打回都收起，只读重读仍可点。
    fireEvent.click(within(panel).getByRole("button", { name: "人工验收" }));
    expect(within(panel).queryByRole("button", { name: "验收通过" })).toBeNull();
    expect(within(panel).queryByRole("button", { name: "打回" })).toBeNull();
    expect(within(panel).getByRole("button", { name: "重新读取验收视图" })).toBeTruthy();
  });

  it("归档任务的分工面板不出现预检、派发、隔离与重试入口", async () => {
    const client = makeClient({
      listTasks: vi.fn(async () => [task({ state: "archived", archived_at: ARCHIVED_AT, revision: 7 })]),
      getTask: vi.fn(async () => task({ state: "archived", archived_at: ARCHIVED_AT, revision: 7 })),
      restoreTask: vi.fn(async () => task({ state: "draft", revision: 8 })),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText(/另有 1 个已归档任务已收起/)).toBeTruthy());
    fireEvent.change(screen.getByLabelText("任务状态筛选"), { target: { value: "archived" } });
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    fireEvent.click(await screen.findByRole("button", { name: "管理工作台" }));
    const panel = await screen.findByLabelText("任务 把派发做成人工确认");
    const region = await within(panel).findByRole("region", { name: "分工 asg-1" });
    await within(region).findByText("实现工作台");

    expect(within(region).queryByRole("button", { name: "编辑分工" })).toBeNull();
    expect(within(region).queryByRole("button", { name: "移除分工" })).toBeNull();
    expect(within(region).queryByRole("button", { name: "生成预检" })).toBeNull();
    expect(within(region).queryByRole("button", { name: "确认派发" })).toBeNull();
    expect(within(region).queryByLabelText("异常与风险处置")).toBeNull();
    expect(within(region).queryByRole("button", { name: "登记交付" })).toBeNull();
    // 读路径保留。
    expect(within(region).getByRole("button", { name: "查看就绪" })).toBeTruthy();
  });

  it("未归档任务的工作台照旧有「新建分工」「编辑任务」「取消任务」", async () => {
    const client = makeClient({
      updateTask: vi.fn(async () => task()),
      cancelTask: vi.fn(async () => ({
        task_id: "task-1",
        state: "cancelled",
        revision_before: 3,
        revision_after: 4,
        active_run_ids: [],
        stop_intents: [],
        runs_released: false,
        scene_deleted: false,
      })),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    fireEvent.click(await screen.findByRole("button", { name: "管理工作台" }));
    const panel = await screen.findByLabelText("任务 把派发做成人工确认");

    expect(within(panel).getByRole("button", { name: /新建分工/ })).toBeTruthy();
    expect(within(panel).getByRole("button", { name: "编辑任务" })).toBeTruthy();

    fireEvent.click(within(panel).getByRole("button", { name: "任务风险操作（取消任务）" }));
    expect(within(panel).getByLabelText("取消原因")).toBeTruthy();
  });
});

// ------------------------------------------------------------------ #89：审查补丁

const blockedReview = (taskState: string) => ({
  review: {
    task_id: "task-1",
    task_revision: 3,
    scope_revision: 1,
    candidate_set_revision: 1,
    items: [],
    blockers: [
      { code: "EVIDENCE_CONFLICT", message: "存在未决证据冲突" },
      { code: "ASSIGNMENT_DELIVERY_NOT_CONFIRMED", message: "必需分工尚未复核通过" },
    ],
    acceptable: false,
    stale_evidence_ids: [],
    changed_inputs: [],
    review_token: "tok-1",
    sections: {},
  },
  review_token: "tok-1",
  task_revision: 3,
  task_state: taskState,
  snapshots: { count: 0, ids: [] },
  decisions: [],
});

/** openAcceptanceTab 打开工作台的人工验收页签，返回验收区域。 */
async function openAcceptanceTab(panel: HTMLElement): Promise<HTMLElement> {
  fireEvent.click(within(panel).getByRole("button", { name: "人工验收" }));
  return (await within(panel).findByRole("region", { name: "验收视图" })) as HTMLElement;
}

describe("归档项目下的既有任务 = 逻辑删除（#89）：写入口跟着项目收起", () => {
  // 真实契约（#90）：不带 include_archived 时后端只返回未归档项目。mock 按参数返回，
  // 前端一旦退回 listProjects()，归档项目就读不到，下面的只读断言会立刻失败。
  const liveProject = () => project({ id: "proj-2", name: "联调项目" });
  const archivedProject = () => project({ id: "proj-1", name: "控制面（旧）", archived_at: ARCHIVED_AT });
  const olderArchived = () => project({ id: "proj-9", name: "更早的项目", archived_at: ARCHIVED_AT });
  const listProjectsByParam = () =>
    vi.fn(async (includeArchived?: boolean) => ({
      projects: includeArchived ? [liveProject(), archivedProject(), olderArchived()] : [liveProject()],
      workspaceId: "ws-1",
    }));

  it("当前项目已归档：工作台、分工与验收都只读，「新建任务」不出现（任务本身并未归档）", async () => {
    const client = makeClient({ listProjects: listProjectsByParam() });
    render(<TasksPage client={client} initialProjectId="proj-1" />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());

    // #90：项目清单必须带 include_archived，否则真实后端根本不返回归档项目，projectArchived 恒为 false。
    expect(client.listProjects).toHaveBeenCalledWith(true);
    expect(screen.getByText(/当前项目已归档/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "新建任务" })).toBeNull();

    // 项目选择器：只列未归档项目 + 当前这个归档项目（带「已归档」标注），别的归档项目不进下拉。
    const select = screen.getByLabelText("任务所属项目") as HTMLSelectElement;
    const options = within(select).getAllByRole("option") as HTMLOptionElement[];
    expect(options.map((option) => option.value)).toEqual(["proj-2", "proj-1"]);
    expect(options.map((option) => option.textContent)).toEqual(["联调项目", "控制面（旧）（已归档）"]);
    expect(within(select.parentElement as HTMLElement).getByText("已归档")).toBeTruthy();

    fireEvent.click(await screen.findByRole("button", { name: "管理工作台" }));
    const panel = await screen.findByLabelText("任务 把派发做成人工确认");

    expect(within(panel).queryByRole("button", { name: /新建分工/ })).toBeNull();
    expect(within(panel).queryByRole("button", { name: "编辑任务" })).toBeNull();
    expect(within(panel).getByText(/项目已归档：这个任务的分工与验收都是只读/)).toBeTruthy();
    // 任务本身没归档：不出现「恢复任务」，只读入口还在。
    expect(within(panel).queryByRole("button", { name: "恢复任务（取消归档）" })).toBeNull();

    const region = await within(panel).findByRole("region", { name: "分工 asg-1" });
    await within(region).findByText("实现工作台");
    expect(within(region).queryByRole("button", { name: "编辑分工" })).toBeNull();
    expect(within(region).queryByRole("button", { name: "移除分工" })).toBeNull();
    expect(within(region).queryByRole("button", { name: "生成预检" })).toBeNull();
    expect(within(region).queryByRole("button", { name: "确认派发" })).toBeNull();
    expect(within(region).queryByRole("button", { name: "登记交付" })).toBeNull();
    expect(within(region).getByRole("button", { name: "查看就绪" })).toBeTruthy();

    // 风险操作页签：归档任务与取消任务都收起。
    fireEvent.click(within(panel).getByRole("button", { name: "任务风险操作（取消任务）" }));
    expect(within(panel).queryByLabelText("取消原因")).toBeNull();

    // 人工验收页签：通过 / 打回收起，只读重读仍在。
    fireEvent.click(within(panel).getByRole("button", { name: "人工验收" }));
    expect(within(panel).queryByRole("button", { name: "验收通过" })).toBeNull();
    expect(within(panel).queryByRole("button", { name: "打回" })).toBeNull();
    expect(within(panel).getByRole("button", { name: "重新读取验收视图" })).toBeTruthy();
  });

  it("归档项目下验收阻塞不给「去裁决冲突」「去复核交付」", async () => {
    const client = makeClient({
      listProjects: listProjectsByParam(),
      acceptanceReview: vi.fn(async () => blockedReview("draft")),
    });
    render(<TasksPage client={client} initialProjectId="proj-1" />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    fireEvent.click(await screen.findByRole("button", { name: "管理工作台" }));
    const panel = await screen.findByLabelText("任务 把派发做成人工确认");
    const view = await openAcceptanceTab(panel);

    expect(within(view).getByText("EVIDENCE_CONFLICT")).toBeTruthy();
    expect(within(view).queryByRole("button", { name: "去裁决冲突" })).toBeNull();
    expect(within(view).queryByRole("button", { name: "去复核交付" })).toBeNull();
  });

  it("归档项目下已验收的任务不出现「显式重开」（重开也是写入口）", async () => {
    const client = makeClient({
      listProjects: listProjectsByParam(),
      listTasks: vi.fn(async () => [task({ state: "accepted", revision: 7 })]),
      getTask: vi.fn(async () => task({ state: "accepted", revision: 7 })),
      acceptanceReview: vi.fn(async () => blockedReview("accepted")),
      reopenTask: vi.fn(async () => ({ task: task({ state: "draft", revision: 8 }), preservedSnapshotIds: [] })),
    });
    render(<TasksPage client={client} initialProjectId="proj-1" />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    fireEvent.click(await screen.findByRole("button", { name: "管理工作台" }));
    const panel = await screen.findByLabelText("任务 把派发做成人工确认");
    await openAcceptanceTab(panel);

    expect(within(panel).queryByRole("button", { name: "显式重开" })).toBeNull();
    expect(within(panel).queryByLabelText("重开原因")).toBeNull();
  });

  it("未归档项目的已验收任务照旧有「显式重开」", async () => {
    const client = makeClient({
      listProjects: listProjectsByParam(),
      listTasks: vi.fn(async () => [task({ state: "accepted", revision: 7 })]),
      getTask: vi.fn(async () => task({ state: "accepted", revision: 7 })),
      acceptanceReview: vi.fn(async () => blockedReview("accepted")),
      reopenTask: vi.fn(async () => ({ task: task({ state: "draft", revision: 8 }), preservedSnapshotIds: [] })),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    fireEvent.click(await screen.findByRole("button", { name: "管理工作台" }));
    const panel = await screen.findByLabelText("任务 把派发做成人工确认");
    await openAcceptanceTab(panel);

    expect(within(panel).getByRole("button", { name: "显式重开" })).toBeTruthy();
  });

  it("未归档项目的既有任务照旧有「新建任务」与工作台写入口", async () => {
    const client = makeClient({
      listProjects: listProjectsByParam(),
      updateTask: vi.fn(async () => task()),
      updateAssignment: vi.fn(async () => ({ id: "asg-1" })),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());

    // 没指定当前项目时默认选第一个未归档项目，不替人挑归档项目。
    expect((screen.getByLabelText("任务所属项目") as HTMLSelectElement).value).toBe("proj-2");
    expect(screen.queryByText(/当前项目已归档/)).toBeNull();
    expect(screen.getByRole("button", { name: "新建任务" })).toBeTruthy();

    fireEvent.click(await screen.findByRole("button", { name: "管理工作台" }));
    const panel = await screen.findByLabelText("任务 把派发做成人工确认");
    expect(within(panel).getByRole("button", { name: "编辑任务" })).toBeTruthy();
    expect(within(panel).getByRole("button", { name: /新建分工/ })).toBeTruthy();

    const region = await within(panel).findByRole("region", { name: "分工 asg-1" });
    await within(region).findByText("实现工作台");
    // 「编辑分工」在分工行头部，不在面板 region 里。
    expect(within(panel).getByRole("button", { name: "编辑分工" })).toBeTruthy();
    expect(within(region).getByRole("button", { name: "生成预检" })).toBeTruthy();
  });
});

describe("统一归档判据（#89）：archived_at 也算归档，子组件用同一个布尔", () => {
  it("只有 archived_at、状态仍是 draft 的任务也按归档收起，验收阻塞不给修复入口", async () => {
    const client = makeClient({
      listTasks: vi.fn(async () => [task({ archived_at: ARCHIVED_AT, revision: 7 })]),
      getTask: vi.fn(async () => task({ archived_at: ARCHIVED_AT, revision: 7 })),
      restoreTask: vi.fn(async () => task({ state: "draft", revision: 8 })),
      acceptanceReview: vi.fn(async () => blockedReview("draft")),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    fireEvent.click(await screen.findByRole("button", { name: "管理工作台" }));
    const panel = await screen.findByLabelText("任务 把派发做成人工确认");

    expect(within(panel).queryByRole("button", { name: /新建分工/ })).toBeNull();
    expect(within(panel).queryByRole("button", { name: "编辑任务" })).toBeNull();
    expect(within(panel).getByRole("button", { name: "恢复任务（取消归档）" })).toBeTruthy();

    const region = await within(panel).findByRole("region", { name: "分工 asg-1" });
    await within(region).findByText("实现工作台");
    expect(within(region).queryByRole("button", { name: "生成预检" })).toBeNull();

    const view = await openAcceptanceTab(panel);
    expect(within(view).getByText("EVIDENCE_CONFLICT")).toBeTruthy();
    expect(within(view).queryByRole("button", { name: "去裁决冲突" })).toBeNull();
    expect(within(view).queryByRole("button", { name: "去复核交付" })).toBeNull();
    expect(within(panel).queryByRole("button", { name: "验收通过" })).toBeNull();
  });

  it("未归档任务（状态 draft、无 archived_at）的验收阻塞照旧有「去裁决冲突」「去复核交付」", async () => {
    const client = makeClient({
      acceptanceReview: vi.fn(async () => blockedReview("draft")),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    fireEvent.click(await screen.findByRole("button", { name: "管理工作台" }));
    const panel = await screen.findByLabelText("任务 把派发做成人工确认");
    const view = await openAcceptanceTab(panel);

    expect(within(view).getByRole("button", { name: "去裁决冲突" })).toBeTruthy();
    expect(within(view).getByRole("button", { name: "去复核交付" })).toBeTruthy();
  });
});
