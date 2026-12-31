import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import type {
  AcceptanceReviewView,
  AssignmentView,
  BindingView,
  BlockView,
  BotView,
  FactView,
  FactsView,
  InboxItem,
  LuWuClient,
  NodeView,
  PreflightView,
  ProjectView,
  RepositoryView,
  RunView,
  TaskView,
  TerminalSessionView,
} from "../../api/client";
import { EventBusProvider, type EventSocketLike } from "../events/eventBus";
import { TaskDetailPage } from "./TaskDetailPage";
import { TasksPage } from "./TasksPage";

// 记录 xterm 终端实例的创建与销毁：#54 的不断连断言就靠它看出 <TerminalPane>
// 有没有被卸载（dispose 未被调用、也没有重复取票）。
const xtermSpy = vi.hoisted(() => ({ created: 0, disposed: 0 }));

beforeEach(() => {
  xtermSpy.created = 0;
  xtermSpy.disposed = 0;
});

/** withNavigatorClipboard 临时替换 navigator.clipboard，结束后还原（与 controls.test.tsx 同款）。 */
function withNavigatorClipboard<T>(value: unknown, run: () => T): T {
  const original = Object.getOwnPropertyDescriptor(navigator, "clipboard");
  const restore = () => {
    if (original) Object.defineProperty(navigator, "clipboard", original);
    else delete (navigator as unknown as { clipboard?: unknown }).clipboard;
  };
  Object.defineProperty(navigator, "clipboard", { value, configurable: true });
  try {
    const result = run();
    if (result && typeof (result as { then?: unknown }).then === "function") {
      return (result as unknown as Promise<unknown>).finally(restore) as unknown as T;
    }
    restore();
    return result;
  } catch (err) {
    restore();
    throw err;
  }
}

// xterm 需要 canvas 与布局，jsdom 里没有：与 pages.test.tsx / link.test.tsx 一样用替身。
vi.mock("@xterm/xterm", () => ({
  Terminal: class {
    constructor() {
      xtermSpy.created += 1;
    }
    loadAddon(): void {}
    open(): void {}
    reset(): void {}
    write(): void {}
    dispose(): void {
      xtermSpy.disposed += 1;
    }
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

const project: ProjectView = {
  id: "proj-1",
  workspace_id: "ws-1",
  owner_actor_id: "act-1",
  name: "控制面",
  revision: 4,
  created_at: 1,
  updated_at: 1,
};

const task = (over: Partial<TaskView> = {}): TaskView => ({
  id: "task-1",
  project_id: "proj-1",
  title: "把派发做成人工确认",
  goal: "派发只能由人确认，服务不自动开始。",
  state: "draft",
  revision: 3,
  scope_revision: 1,
  acceptance_items: [
    {
      item_id: "item-1",
      stable_key: "k1",
      text: "派发必须人工确认",
      required: true,
      verification_method: "automated_test",
      revision: 1,
    },
  ],
  assignments: [
    { id: "asg-1", bot_id: "bot-1", required: true, goal: "实现工作台", review_state: "none", revision: 2 },
  ],
  ...over,
});

const assignment = (over: Partial<AssignmentView> = {}): AssignmentView => ({
  id: "asg-1",
  task_id: "task-1",
  project_id: "proj-1",
  bot_id: "bot-1",
  binding_id: "bind-1",
  required: true,
  goal: "实现工作台",
  expected_delivery: "工作台提交",
  revision: 2,
  review_state: "none",
  prerequisites: [],
  created_at: 1,
  updated_at: 1,
  ...over,
});

const preflight = (over: Partial<PreflightView> = {}): PreflightView => ({
  preflight_id: "pf-1",
  assignment_id: "asg-1",
  verdict: "ready",
  plan_digest: "digest-1",
  snapshot_id: "snap-1",
  expires_at: Date.UTC(2026, 2, 1, 13, 0, 0),
  created_at: Date.UTC(2026, 2, 1, 12, 30, 0),
  consumed_by_request: null,
  expired: false,
  stale: false,
  reconfirmation_required: false,
  changes: [],
  auto_dispatch: false,
  plan: {
    task_id: "task-1",
    task_revision: 3,
    assignment_id: "asg-1",
    assignment_revision: 2,
    bot: { bot_id: "bot-1", name: "实现 Bot", version_id: "bv-1", version_number: 1, role: "实现工程师", enabled: true },
    baseline: { algorithm: "sha1", oid: "0".repeat(40) },
    blockers: [],
    warnings: [],
    verdict: "ready",
  },
  ...over,
});

const run: RunView = {
  run_id: "run-1",
  assignment_id: "asg-1",
  task_id: "task-1",
  attempt_no: 1,
  active: true,
  phase: "running",
  isolated: false,
  revision: 4,
  bot_id: "bot-1",
  bot_version_id: "bv-1",
  node_id: "node-1",
  repo_id: "repo-1",
  baseline: { algorithm: "sha1", oid: "0".repeat(40) },
  snapshot_id: "snap-1",
  release_proof_id: "",
  created_at: 1,
  updated_at: 1,
  stop_intents: [],
  declared_resources: [],
};

const review = (over: Partial<AcceptanceReviewView> = {}): AcceptanceReviewView => ({
  review: {
    task_id: "task-1",
    task_revision: 3,
    scope_revision: 1,
    candidate_set_revision: 1,
    items: [{ item_id: "item-1", revision: 1, required: true, satisfied: true, evidence_ids: ["ev-1"] }],
    blockers: [],
    acceptable: true,
    stale_evidence_ids: [],
    changed_inputs: [],
    review_token: "tok-1",
    sections: {},
  },
  review_token: "tok-1",
  task_revision: 3,
  task_state: "draft",
  snapshots: { count: 0, ids: [] },
  decisions: [],
  ...over,
});

function makeClient(overrides: Partial<Record<string, unknown>> = {}) {
  const client = {
    listProjects: vi.fn(async () => ({ projects: [project], workspaceId: "ws-1" })),
    listTasks: vi.fn(async () => [task()]),
    createTask: vi.fn(async () => task({ id: "task-2", title: "新任务", revision: 1 })),
    getTask: vi.fn(async () => task()),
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
    listBindings: vi.fn(async () => [
      {
        id: "bind-1",
        project_id: "proj-1",
        repo_id: "repo-1",
        node_id: "node-1",
        canonical_path: "/srv/luwu/core",
        path_key: "k",
        state: "confirmed",
        revision: 2,
        created_at: 1,
        updated_at: 1,
      },
    ]),
    listRepositories: vi.fn(async () => [
      { id: "repo-1", project_id: "proj-1", logical_key: "luwu-core", revision: 1, created_at: 1, updated_at: 1 },
    ]),
    createAssignment: vi.fn(async () => assignment({ id: "asg-2" })),
    getAssignment: vi.fn(async () => assignment()),
    assignmentReadiness: vi.fn(async () => ({
      assignment_id: "asg-1",
      verdict: "blocked",
      ready: false,
      auto_dispatch: false,
      requires_user_ok: true,
      note: "就绪只用于提醒；启动必须由用户确认，服务不会自动派发",
      blockers: [{ code: "BOT_DISABLED", message: "Bot 已停用" }],
      prerequisites: [],
      plan: preflight().plan,
    })),
    createPreflight: vi.fn(async () => preflight()),
    getPreflight: vi.fn(async () => preflight()),
    dispatch: vi.fn(async () => ({
      run_id: "run-1",
      request_id: "req-1",
      assignment_id: "asg-1",
      attempt_no: 1,
      phase: "reserved",
      active: true,
      bot_id: "bot-1",
      node_id: "node-1",
      repo_id: "repo-1",
      branch: "luwu/task-1",
      worktree_path: "/srv/luwu/worktrees/task-1",
      baseline: { algorithm: "sha1", oid: "0".repeat(40) },
      snapshot_id: "snap-1",
      declared_resources: [],
      auto_dispatch: false,
      confirmed: true,
    })),
    retryAssignment: vi.fn(async () => ({
      run_id: "run-2",
      request_id: "req-2",
      assignment_id: "asg-1",
      attempt_no: 2,
      phase: "reserved",
      active: true,
      bot_id: "bot-1",
      node_id: "node-1",
      repo_id: "repo-1",
      branch: "luwu/task-1",
      worktree_path: "/srv/luwu/worktrees/task-1",
      baseline: { algorithm: "sha1", oid: "0".repeat(40) },
      snapshot_id: "snap-1",
      declared_resources: [],
      auto_dispatch: false,
      confirmed: true,
    })),
    createDelivery: vi.fn(async () => ({
      delivery: {
        id: "del-1",
        assignment_id: "asg-1",
        task_id: "task-1",
        repo_id: "repo-1",
        commit_algorithm: "sha1",
        commit_oid: "c".repeat(40),
        summary: "实现工作台",
        state: "submitted",
        created_at: 1,
      },
      taskRevision: 4,
      invalidatedEvidenceIds: [],
    })),
    reviewDelivery: vi.fn(async () => ({
      review: {
        id: "dr-1",
        delivery_id: "del-1",
        decision: "pass",
        reason: "核对过",
        reviewed_by: "act-1",
        reviewed_at: 1,
        task_revision: 5,
        assignment_revision: 2,
      },
      assignmentReviewState: "passed",
      taskRevision: 5,
    })),
    getRun: vi.fn(async () => run),
    reconcileRun: vi.fn(async () => ({
      run_id: "run-1",
      action: "released",
      conclusion: "proven_over",
      evidence_source: "node_observation",
      reasons: ["进程已结束"],
      candidates: 0,
      active: false,
      phase: "ended",
      released: true,
      may_resend: false,
    })),
    isolateRun: vi.fn(async () => ({
      isolation_id: "iso-1",
      run_id: "run-1",
      reason: "进程状态不明",
      input_revoked: true,
      assignment_still_occupied: true,
      bot_slot_released: false,
      final_state_unknown: true,
      recorded_at: 1,
    })),
    cancelTask: vi.fn(async () => ({
      task_id: "task-1",
      state: "cancelled",
      revision_before: 3,
      revision_after: 4,
      active_run_ids: ["run-1"],
      stop_intents: [
        { stop_id: "stop-1", run_id: "run-1", action: "stop", state: "requested", reason: "用户取消", requested_at: 1 },
      ],
      runs_released: false,
      scene_deleted: false,
    })),
    acceptanceReview: vi.fn(async () => review()),
    decideAcceptance: vi.fn(async () => ({
      acceptance: {
        task_id: "task-1",
        task_revision: 4,
        reason: "核对过",
        snapshot_id: "snap-acc-1",
        accepted_by: "act-1",
        accepted_at: 1,
      },
      taskState: "accepted",
    })),
    reopenTask: vi.fn(async () => ({ task: task({ state: "draft", revision: 6 }), preservedSnapshotIds: ["snap-acc-1"] })),
    ...overrides,
  } as unknown as LuWuClient;
  return client as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
}

/** 打开选中任务的工作台面板（右侧主从详情区）。 */
async function openWorkbench(): Promise<HTMLElement> {
  fireEvent.click(await screen.findByRole("button", { name: "管理工作台" }));
  return screen.findByLabelText("任务 把派发做成人工确认");
}

describe("任务页", () => {
  it("按项目列任务，新建任务抽屉只填四件事：标题 / 要做什么 / 在哪执行 / 验收标准", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);

    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    expect(within(screen.getByRole("list")).getByText("草稿")).toBeTruthy();
    expect(screen.getByText("修订 3")).toBeTruthy();
    // 首屏不再常驻大表单：新建任务收进抽屉。
    expect(screen.queryByLabelText("任务标题")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "新建任务" }));
    const drawer = await screen.findByRole("dialog", { name: "新建任务" });
    // 不露出：验收项标识 stable_key、验证方式枚举、前置条件、期望交付独立字段。
    expect(within(drawer).queryByLabelText(/标识/)).toBeNull();
    expect(within(drawer).queryByLabelText(/验证方式/)).toBeNull();
    expect(within(drawer).queryByText(/前置条件/)).toBeNull();
    expect(within(drawer).queryByText(/期望交付/)).toBeNull();
    // 验收标准默认自动生成一条可检验的标准，可改。
    expect((within(drawer).getByLabelText("验收标准") as HTMLTextAreaElement).value).toBe("项目自带测试全部通过");

    fireEvent.change(within(drawer).getByLabelText("任务标题"), { target: { value: "新任务" } });
    fireEvent.change(within(drawer).getByLabelText("要做什么"), { target: { value: "先预检再派发" } });
    fireEvent.change(within(drawer).getByLabelText("验收标准"), { target: { value: "预检不过不许派发" } });
    // 在哪执行自动带出：仓库 → 机器 · 目录；Agent 预设默认选已启用的那个，可换。
    await waitFor(() =>
      expect(within(drawer).getByText(/luwu-core → node-1 · \/srv\/luwu\/core/)).toBeTruthy(),
    );
    expect((within(drawer).getByLabelText("Agent 预设") as HTMLSelectElement).value).toBe("bot-1");

    fireEvent.click(within(drawer).getByRole("button", { name: "创建任务" }));

    await waitFor(() =>
      expect(client.createTask).toHaveBeenCalledWith("proj-1", {
        title: "新任务",
        goal: "先预检再派发",
        acceptance_items: [
          { stable_key: "item-1", text: "预检不过不许派发", required: true, verification_method: "automated_test" },
        ],
      }),
    );
    // 默认执行安排：预设 = 所选 Agent 预设，绑定 = 自动带出的仓库绑定，目标 = 要做什么，必需。
    await waitFor(() =>
      expect(client.createAssignment).toHaveBeenCalledWith("task-2", {
        bot_id: "bot-1",
        required: true,
        goal: "先预检再派发",
        binding_id: "bind-1",
      }),
    );
    // 创建成功后抽屉自动关闭，并自动选中新建的任务（进入一屏式流程，自动开始检查）。
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "新建任务" })).toBeNull());
    await waitFor(() => expect(client.getTask).toHaveBeenCalledWith("task-2"));
  });

  it("项目没有任务时给空态与新建任务快捷按钮", async () => {
    const client = makeClient({ listTasks: vi.fn(async () => []) });
    render(<TasksPage client={client} />);

    await waitFor(() => expect(screen.getByText("还没有任务")).toBeTruthy());
    // 工具栏与空态各有一个「新建任务」。
    const buttons = screen.getAllByRole("button", { name: "新建任务" });
    expect(buttons.length).toBe(2);
    fireEvent.click(buttons[1]!);
    expect(await screen.findByRole("dialog", { name: "新建任务" })).toBeTruthy();
  });

  it("任务状态筛选按状态收窄列表，任务行的「详情与终端」把任务 id 交给详情页", async () => {
    const onOpenDetail = vi.fn();
    const client = makeClient({
      listTasks: vi.fn(async () => [
        task({ id: "task-1", title: "草稿里的任务", state: "draft" }),
        task({ id: "task-2", title: "已验收的任务", state: "accepted" }),
      ]),
    });
    render(<TasksPage client={client} onOpenDetail={onOpenDetail} />);

    await waitFor(() => expect(screen.getByText("草稿里的任务")).toBeTruthy());
    expect(screen.getByText("已验收的任务")).toBeTruthy();
    fireEvent.change(screen.getByLabelText("任务状态筛选"), { target: { value: "accepted" } });
    await waitFor(() => expect(screen.queryByText("草稿里的任务")).toBeNull());
    expect(screen.getByText("已验收的任务")).toBeTruthy();

    fireEvent.change(screen.getByLabelText("任务状态筛选"), { target: { value: "" } });
    await waitFor(() => expect(screen.getByText("草稿里的任务")).toBeTruthy());
    fireEvent.click(screen.getAllByRole("button", { name: "详情与终端" })[0]!);
    expect(onOpenDetail).toHaveBeenCalledWith("task-1");
  });

  it("分工创建（抽屉）后可以预演就绪、生成预检，只有勾选确认才能派发", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());

    const panel = await openWorkbench();

    // 新建分工收进抽屉：Bot 来自本项目，目标必填。
    fireEvent.click(within(panel).getByRole("button", { name: "新建分工" }));
    const drawer = await screen.findByRole("dialog", { name: "创建分工" });
    fireEvent.change(within(drawer).getByLabelText("分工的 Bot"), { target: { value: "bot-1" } });
    fireEvent.change(within(drawer).getByLabelText("这条分工要做什么"), { target: { value: "补上验收面板" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "创建分工" }));
    await waitFor(() =>
      expect(client.createAssignment).toHaveBeenCalledWith("task-1", {
        bot_id: "bot-1",
        required: true,
        goal: "补上验收面板",
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "创建分工" })).toBeNull());

    const assignmentPanel = await screen.findByLabelText("分工 asg-1");

    // 就绪只是提醒：显示阻塞，不出现任何「已派发」的暗示。
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "查看就绪" }));
    await waitFor(() => expect(within(assignmentPanel).getByText(/结论 blocked/)).toBeTruthy());
    expect(within(assignmentPanel).getByText("BOT_DISABLED")).toBeTruthy();
    expect(within(assignmentPanel).getByText(/服务不会自动派发/)).toBeTruthy();

    // 预检带分工修订（If-Match）。
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "生成预检" }));
    await waitFor(() => expect(client.createPreflight).toHaveBeenCalledWith("asg-1", {}, 2));
    // 预检完成后自动推进到「派发确认」，计划摘要就在眼前。
    const planBox = await within(assignmentPanel).findByLabelText("派发计划摘要");
    expect(within(planBox).getByText("digest-1")).toBeTruthy();
    expect(within(assignmentPanel).getByText(/与确认时一致/)).toBeTruthy();

    // 切回第一阶段也能看到完整的预检结果（可点击步进器任意切换）。
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "就绪与预检" }));
    const preflightBox = await within(assignmentPanel).findByLabelText("预检结果");
    expect(within(preflightBox).getByText("digest-1")).toBeTruthy();
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "派发确认" }));

    // 没勾确认之前不能派发。
    const dispatchButton = within(assignmentPanel).getByRole("button", { name: "确认派发" }) as HTMLButtonElement;
    expect(dispatchButton.disabled).toBe(true);
    fireEvent.click(within(assignmentPanel).getByLabelText("我已核对这份计划，确认派发"));
    await waitFor(() => expect(dispatchButton.disabled).toBe(false));
    fireEvent.click(dispatchButton);

    await waitFor(() =>
      expect(client.dispatch).toHaveBeenCalledWith(
        "asg-1",
        { preflight_id: "pf-1", plan_digest: "digest-1", confirmed: true },
        2,
      ),
    );
    expect(await within(assignmentPanel).findByText(/已登记派发意图（202）/)).toBeTruthy();
    expect(within(assignmentPanel).getByText("luwu/task-1")).toBeTruthy();
  });

  it("分工四阶段步进器可切换查看，派发成功自动把 run_id 带入运行核对阶段", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    await openWorkbench();
    const assignmentPanel = await screen.findByLabelText("分工 asg-1");

    // 初始停在第一步：其它阶段的表单不占屏幕。
    expect(within(assignmentPanel).getByRole("button", { name: "就绪与预检" }).getAttribute("aria-pressed")).toBe(
      "true",
    );
    expect(within(assignmentPanel).queryByLabelText("运行 ID")).toBeNull();
    expect(within(assignmentPanel).queryByLabelText("交付的仓库")).toBeNull();

    // 点击步进器直接切到任意阶段。
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "运行与核对" }));
    expect(within(assignmentPanel).getByLabelText("运行 ID")).toBeTruthy();
    expect(within(assignmentPanel).queryByRole("button", { name: "生成预检" })).toBeNull();

    // 没有预检时「派发确认」给出前置引导并禁用提交。
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "派发确认" }));
    expect(within(assignmentPanel).getByText(/先完成一次预检/)).toBeTruthy();
    expect((within(assignmentPanel).getByRole("button", { name: "确认派发" }) as HTMLButtonElement).disabled).toBe(
      true,
    );

    // 预检 → 派发成功 → 自动落在「运行与核对」，运行 ID 已自动带入。
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "就绪与预检" }));
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "生成预检" }));
    await within(assignmentPanel).findByLabelText("派发计划摘要");
    fireEvent.click(within(assignmentPanel).getByLabelText("我已核对这份计划，确认派发"));
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "确认派发" }));
    await waitFor(() => expect(client.dispatch).toHaveBeenCalled());

    await waitFor(() =>
      expect((within(assignmentPanel).getByLabelText("运行 ID") as HTMLInputElement).value).toBe("run-1"),
    );
    expect(within(assignmentPanel).getByRole("button", { name: "运行与核对" }).getAttribute("aria-pressed")).toBe(
      "true",
    );
    expect(within(assignmentPanel).getByRole("button", { name: "运行与核对" }).getAttribute("aria-pressed")).toBe(
      "true",
    );

    // 展开全部阶段后四个阶段同时可读。
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "展开全部阶段" }));
    expect(within(assignmentPanel).getByText("1 · 就绪与预检")).toBeTruthy();
    expect(within(assignmentPanel).getByLabelText("运行 ID")).toBeTruthy();
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "只看当前阶段" }));
    expect(within(assignmentPanel).queryByText("1 · 就绪与预检")).toBeNull();
  });

  it("交付登记与复核分开，复核结论发给交付接口", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    await openWorkbench();
    const assignmentPanel = await screen.findByLabelText("分工 asg-1");

    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "交付与复核" }));
    fireEvent.change(within(assignmentPanel).getByLabelText("交付的仓库"), { target: { value: "repo-1" } });
    fireEvent.change(within(assignmentPanel).getByLabelText("提交对象 ID"), { target: { value: "c".repeat(40) } });
    fireEvent.change(within(assignmentPanel).getByLabelText("交付摘要"), { target: { value: "实现工作台" } });
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "登记交付" }));

    await waitFor(() =>
      expect(client.createDelivery).toHaveBeenCalledWith("asg-1", {
        repo_id: "repo-1",
        commit_algorithm: "sha1",
        commit_oid: "c".repeat(40),
        summary: "实现工作台",
      }),
    );

    await waitFor(() => expect(within(assignmentPanel).getByText("del-1")).toBeTruthy());
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "复核交付" }));
    fireEvent.change(within(assignmentPanel).getByLabelText("复核理由"), { target: { value: "核对过" } });
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "保存复核" }));

    await waitFor(() => expect(client.reviewDelivery).toHaveBeenCalledWith("del-1", "pass", "核对过"));
  });

  it("运行状态、核对与隔离都要人显式确认，隔离不假装释放名额", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    await openWorkbench();
    const assignmentPanel = await screen.findByLabelText("分工 asg-1");

    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "运行与核对" }));
    fireEvent.change(within(assignmentPanel).getByLabelText("运行 ID"), { target: { value: "run-1" } });
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "读取运行" }));
    const runBox = await within(assignmentPanel).findByLabelText("运行状态");
    expect(within(runBox).getByText(/第 1 次尝试 · 阶段 running · 仍占用/)).toBeTruthy();
    expect(within(runBox).getByText("还没有释放证明")).toBeTruthy();

    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "核对" }));
    await waitFor(() => expect(client.reconcileRun).toHaveBeenCalledWith("run-1"));
    expect(await within(assignmentPanel).findByText(/核对结论 released · proven_over/)).toBeTruthy();

    // 高危操作在独立的危险区里；没有勾风险确认之前不能隔离。
    const danger = within(assignmentPanel).getByLabelText("异常与风险处置");
    fireEvent.change(within(danger).getByLabelText("隔离原因"), { target: { value: "进程状态不明" } });
    const isolateButton = within(danger).getByRole("button", { name: "隔离这次执行" }) as HTMLButtonElement;
    expect(isolateButton.disabled).toBe(true);
    fireEvent.click(within(danger).getByLabelText("我知道旧进程可能仍在运行并继续计费"));
    await waitFor(() => expect(isolateButton.disabled).toBe(false));
    fireEvent.click(isolateButton);

    await waitFor(() => expect(client.isolateRun).toHaveBeenCalledWith("run-1", "进程状态不明", true, 4));
    expect(await within(assignmentPanel).findByText("已记录隔离 iso-1")).toBeTruthy();

    // 带预检重试：只有拿到预检后才可提交。
    expect((within(danger).getByRole("button", { name: "以这份预检重试" }) as HTMLButtonElement).disabled).toBe(true);
    expect(within(danger).getByText(/需要先在「就绪与预检」生成预检/)).toBeTruthy();
  });

  it("带预检重试用同一份预检凭据，成功后自动带入新的运行 ID", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    await openWorkbench();
    const assignmentPanel = await screen.findByLabelText("分工 asg-1");

    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "生成预检" }));
    await within(assignmentPanel).findByLabelText("派发计划摘要");
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "运行与核对" }));
    fireEvent.change(within(assignmentPanel).getByLabelText("运行 ID"), { target: { value: "run-1" } });
    const danger = within(assignmentPanel).getByLabelText("异常与风险处置");
    fireEvent.click(within(danger).getByRole("button", { name: "以这份预检重试" }));

    await waitFor(() =>
      expect(client.retryAssignment).toHaveBeenCalledWith(
        "asg-1",
        { old_run_id: "run-1", preflight_id: "pf-1", plan_digest: "digest-1", confirmed: true },
        2,
      ),
    );
    await waitFor(() =>
      expect((within(assignmentPanel).getByLabelText("运行 ID") as HTMLInputElement).value).toBe("run-2"),
    );
  });

  it("验收通过带 review_token，打回与重开都要写原因", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    const panel = await openWorkbench();

    fireEvent.click(within(panel).getByRole("button", { name: "人工验收" }));
    const acceptance = await within(panel).findByLabelText("验收");

    await waitFor(() => expect(within(acceptance).getByText(/验收条件已满足/)).toBeTruthy());
    expect(within(acceptance).getByText("tok-1")).toBeTruthy();

    fireEvent.click(within(acceptance).getByRole("button", { name: "验收通过" }));
    await waitFor(() =>
      expect(client.decideAcceptance).toHaveBeenCalledWith(
        "task-1",
        { decision: "pass", reason: "", review_token: "tok-1" },
        3,
      ),
    );

    // 打回必须写原因：没写时按钮不可点。
    const rejectButton = within(acceptance).getByRole("button", { name: "打回" }) as HTMLButtonElement;
    expect(rejectButton.disabled).toBe(true);
    fireEvent.change(within(acceptance).getByLabelText("验收说明"), { target: { value: "验收项未覆盖" } });
    await waitFor(() => expect(rejectButton.disabled).toBe(false));
    fireEvent.click(rejectButton);
    await waitFor(() =>
      expect(client.decideAcceptance).toHaveBeenCalledWith(
        "task-1",
        { decision: "reject", reason: "验收项未覆盖" },
        3,
      ),
    );
  });

  it("已验收的任务才显示重开，重开要说明原因", async () => {
    const client = makeClient({
      getTask: vi.fn(async () => task({ state: "accepted", revision: 7 })),
      acceptanceReview: vi.fn(async () => review({ task_state: "accepted", task_revision: 7 })),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    const panel = await openWorkbench();

    fireEvent.click(within(panel).getByRole("button", { name: "人工验收" }));
    const reopen = await within(panel).findByRole("button", { name: "显式重开" });
    fireEvent.change(within(panel).getByLabelText("重开原因"), { target: { value: "漏了一个验收项" } });
    fireEvent.click(reopen);

    await waitFor(() => expect(client.reopenTask).toHaveBeenCalledWith("task-1", "漏了一个验收项", 7));
    expect(await within(panel).findByText(/已重开，任务状态 草稿，保留快照 1 份/)).toBeTruthy();
  });

  it("取消任务在危险区里，写明停止意图与「不释放现场」并要二次确认", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    const panel = await openWorkbench();

    fireEvent.click(within(panel).getByRole("button", { name: "任务风险操作（取消任务）" }));
    fireEvent.change(within(panel).getByLabelText("取消原因"), { target: { value: "不再需要" } });
    fireEvent.click(within(panel).getByRole("button", { name: "取消任务" }));

    // 二次确认之后才真正发出取消。
    expect(client.cancelTask).not.toHaveBeenCalled();
    const confirm = await screen.findByRole("dialog", { name: "确认取消这个任务？" });
    fireEvent.click(within(confirm).getByRole("button", { name: "确认取消" }));

    await waitFor(() => expect(client.cancelTask).toHaveBeenCalledWith("task-1", "不再需要", 3));
    expect(await within(panel).findByText(/已记下取消 · 任务状态 已取消/)).toBeTruthy();
    expect(within(panel).getByText("stop（requested）")).toBeTruthy();
    expect(within(panel).getByText(/它不会自己停掉远端进程/)).toBeTruthy();
    // 取消结果里执行已释放与现场已删除都如实写「否」。
    expect(within(panel).getAllByText("否").length).toBe(2);
  });

  it("服务端拒绝派发时把原因与错误码显示出来", async () => {
    const client = makeClient({
      dispatch: vi.fn(async () => {
        throw Object.assign(new Error("计划已变化"), {
          error: { code: "PLAN_CHANGED", message: "计划已变化，请重新确认", retryable: false },
        });
      }),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    await openWorkbench();
    const assignmentPanel = await screen.findByLabelText("分工 asg-1");

    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "生成预检" }));
    await waitFor(() => expect(within(assignmentPanel).getByLabelText("派发计划摘要")).toBeTruthy());
    fireEvent.click(within(assignmentPanel).getByLabelText("我已核对这份计划，确认派发"));
    await waitFor(() =>
      expect((within(assignmentPanel).getByRole("button", { name: "确认派发" }) as HTMLButtonElement).disabled).toBe(
        false,
      ),
    );
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "确认派发" }));

    await waitFor(() => expect(within(assignmentPanel).getByRole("alert").textContent).toContain("计划已变化"));
    expect(within(assignmentPanel).getByRole("alert").textContent).toContain("PLAN_CHANGED");
  });
});

describe("任务详情的多终端自动挂载", () => {
  const fact = (status: string, extra: Partial<FactView> = {}): FactView => ({
    status,
    source: "node_observed",
    stale: false,
    ...extra,
  });

  const terminalFacts: FactsView = {
    connection: fact("online"),
    process: fact("running"),
    agent: fact("idle"),
    delivery: fact("none"),
  };

  const sessionView = (id: string, name: string, taskId?: string, pending = 0): TerminalSessionView => ({
    session_id: id,
    display_name: name,
    node_label: "本机",
    node_trusted: true,
    isolated: false,
    interactive: true,
    cols: 120,
    rows: 32,
    facts: terminalFacts,
    control: { writable: false, control_epoch: 0 },
    pending_blocks: pending,
    blocks: [],
    ...(taskId
      ? {
          binding: {
            session_id: id,
            run_id: `run-${id}`,
            assignment_id: "asg-1",
            task_id: taskId,
            node_id: "node-1",
            process_address: "p1",
            bound_at: 1,
          },
        }
      : {}),
  });

  function terminalClient(views: Record<string, TerminalSessionView>) {
    const client = {
      getTask: vi.fn(async () => task({ id: "task-1" })),
      listTerminalSessions: vi.fn(async () => Object.values(views)),
      getTerminalSession: vi.fn(async (id: string) => views[id]),
      getFacts: vi.fn(async () => ({
        facts: terminalFacts,
        history: [
          {
            id: 1,
            kind: "process",
            status: "running",
            source: "node_observed",
            stale: false,
            recorded_at: 1,
          },
        ],
      })),
      terminalTicket: vi.fn(() => new Promise(() => undefined)),
      takeControl: vi.fn(),
      releaseControl: vi.fn(),
    } as unknown as LuWuClient;
    return client as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
  }

  it("未传 sessionId 时自动发现并挂载绑定到本任务的终端，多个绑定终端可切换", async () => {
    const views: Record<string, TerminalSessionView> = {
      "ses-1": sessionView("ses-1", "本任务终端一", "task-1", 2),
      "ses-2": sessionView("ses-2", "本任务终端二", "task-1"),
      "ses-other": sessionView("ses-other", "别的任务终端", "task-2"),
      "ses-free": sessionView("ses-free", "未绑定终端"),
    };
    const client = terminalClient(views);
    render(<TaskDetailPage client={client} taskId="task-1" />);

    // 自动发现：读取列表，并激活第一个严格绑定到本任务的会话。
    await waitFor(() => expect(within(screen.getByLabelText("终端")).getByText("本任务终端一")).toBeTruthy());
    expect(client.listTerminalSessions).toHaveBeenCalled();
    expect(client.getTerminalSession).toHaveBeenCalledWith("ses-1");
    expect(client.getFacts).toHaveBeenCalledWith("ses-1");
    // 四类状态与阻塞来自激活的会话。
    expect(screen.getByText("四类状态")).toBeTruthy();
    expect(screen.getByText("阻塞")).toBeTruthy();
    expect(within(screen.getByLabelText("终端")).getByText("本任务终端一")).toBeTruthy();

    // 别的任务与未绑定的终端不展示，也不被挂载。
    expect(screen.queryByText("别的任务终端")).toBeNull();
    expect(screen.queryByText("未绑定终端")).toBeNull();

    // 多个绑定会话：终端上方给切换芯片，点一下换终端。
    const switcher = screen.getByRole("group", { name: "本任务的终端会话" });
    const first = within(switcher).getByRole("button", { name: /本任务终端一/ });
    const second = within(switcher).getByRole("button", { name: /本任务终端二/ });
    expect(first.getAttribute("aria-pressed")).toBe("true");
    expect(second.getAttribute("aria-pressed")).toBe("false");
    expect(within(first).getByText("2")).toBeTruthy();
    expect(within(second).queryByText("2")).toBeNull();

    fireEvent.click(second);
    await waitFor(() => expect(client.getTerminalSession).toHaveBeenCalledWith("ses-2"));
    await waitFor(() => expect(client.getFacts).toHaveBeenCalledWith("ses-2"));
    await waitFor(() =>
      expect(within(screen.getByLabelText("终端")).getByText("本任务终端二")).toBeTruthy(),
    );
    expect(within(switcher).getByRole("button", { name: /本任务终端二/ }).getAttribute("aria-pressed")).toBe(
      "true",
    );
  });

  it("自动发现只认绑定到本任务的会话：别的任务与未绑定终端都不挂载", async () => {
    const views: Record<string, TerminalSessionView> = {
      "ses-other": sessionView("ses-other", "别的任务终端", "task-2"),
      "ses-free": sessionView("ses-free", "未绑定终端"),
    };
    const client = terminalClient(views);
    render(<TaskDetailPage client={client} taskId="task-1" />);

    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    await waitFor(() => expect(client.listTerminalSessions).toHaveBeenCalled());
    await waitFor(() => expect(screen.getByText("这个任务还没有终端会话")).toBeTruthy());
    // 列表里虽然有会话，但没有一个严格绑定到本任务：不取会话、不读四类状态、不挂终端。
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(client.getTerminalSession).not.toHaveBeenCalled();
    expect(client.getFacts).not.toHaveBeenCalled();
    expect(client.terminalTicket).not.toHaveBeenCalled();
    expect(screen.queryByText("别的任务终端")).toBeNull();
    expect(screen.queryByText("未绑定终端")).toBeNull();
    expect(screen.queryByText("四类状态")).toBeNull();
    expect(screen.queryByText("状态历史")).toBeNull();
  });

  it("显式传入的会话校验失败时不借用本任务别的合法终端", async () => {
    const views: Record<string, TerminalSessionView> = {
      "ses-good": sessionView("ses-good", "本任务的另一终端", "task-1"),
      "ses-bad": sessionView("ses-bad", "别的任务终端", "task-2"),
    };
    const client = terminalClient(views);
    render(<TaskDetailPage client={client} taskId="task-1" sessionId="ses-bad" />);

    await waitFor(() => expect(client.getTerminalSession).toHaveBeenCalledWith("ses-bad"));
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(client.getFacts).not.toHaveBeenCalled();
    expect(client.terminalTicket).not.toHaveBeenCalled();
    expect(client.listTerminalSessions).not.toHaveBeenCalled();
    expect(screen.queryByText("别的任务终端")).toBeNull();
    expect(screen.queryByText("本任务的另一终端")).toBeNull();
    expect(screen.queryByText("四类状态")).toBeNull();
    expect(screen.queryByRole("group", { name: "本任务的终端会话" })).toBeNull();
  });

  it("任务详情页内切到「分工与验收」可直接操作工作台，无需退回任务列表", async () => {
    const client = makeClient();
    render(<TaskDetailPage client={client} taskId="task-1" />);

    await waitFor(() => expect(screen.getByText("这个任务还没有终端会话")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "分工与验收" }));

    const panel = await screen.findByLabelText("任务 把派发做成人工确认");
    await waitFor(() => expect(client.getTask).toHaveBeenCalledWith("task-1"));
    // 工作台里的「新建分工」抽屉在详情页内也能用。
    fireEvent.click(within(panel).getByRole("button", { name: "新建分工" }));
    expect(await screen.findByRole("dialog", { name: "创建分工" })).toBeTruthy();
  });

  it("所属项目已归档：详情页带 include_archived 读项目，嵌在页里的工作台收起写入口（#90）", async () => {
    const archived = { ...project, id: "proj-9", name: "旧项目", archived_at: Date.UTC(2026, 2, 2, 12, 0, 0) };
    // 真实契约：不带 include_archived 时后端只返回未归档项目。mock 按参数返回，
    // 一旦详情页退回 listProjects()，下面「项目已归档」的判定就会失败。
    const listProjects = vi.fn(async (includeArchived?: boolean) => ({
      projects: includeArchived ? [project, archived] : [project],
      workspaceId: "ws-1",
    }));
    const client = makeClient({
      listProjects,
      getTask: vi.fn(async () => task({ project_id: "proj-9" })),
      updateTask: vi.fn(async () => task()),
    });
    render(<TaskDetailPage client={client} taskId="task-1" />);

    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    await waitFor(() => expect(listProjects).toHaveBeenCalledWith(true));

    fireEvent.click(screen.getByRole("button", { name: "分工与验收" }));
    const panel = await screen.findByLabelText("任务 把派发做成人工确认");
    expect(within(panel).queryByRole("button", { name: /新建分工/ })).toBeNull();
    expect(within(panel).queryByRole("button", { name: "编辑任务" })).toBeNull();
    expect(within(panel).getByText(/项目已归档：这个任务的分工与验收都是只读/)).toBeTruthy();
  });
});

// --------------------------------------------------------------------------- #54

describe("常驻终端停靠栏（#54）", () => {
  const dockFact = (status: string, extra: Partial<FactView> = {}): FactView => ({
    status,
    source: "node_observed",
    stale: false,
    ...extra,
  });

  const dockFacts: FactsView = {
    connection: dockFact("online"),
    process: dockFact("running"),
    agent: dockFact("idle"),
    delivery: dockFact("none"),
  };

  const dockSession = (over: Partial<TerminalSessionView> = {}): TerminalSessionView => ({
    session_id: "ses-1",
    display_name: "本任务终端",
    node_label: "本机",
    node_trusted: true,
    isolated: false,
    interactive: true,
    cols: 120,
    rows: 32,
    facts: dockFacts,
    control: { writable: false, control_epoch: 0 },
    pending_blocks: 0,
    blocks: [],
    binding: {
      session_id: "ses-1",
      run_id: "run-1",
      assignment_id: "asg-1",
      task_id: "task-1",
      node_id: "node-1",
      process_address: "p1",
      bound_at: 1,
    },
    ...over,
  });

  const dockBlock = (over: Partial<BlockView> = {}): BlockView => ({
    block_id: "blk-1",
    session_id: "ses-1",
    kind: "agent_permission",
    occurrence: "occ-1",
    detail: "等待权限确认",
    state: "open",
    occurrence_no: 1,
    opened_at: 1,
    pending: true,
    ...over,
  });

  function dockClient(overrides: Record<string, unknown> = {}) {
    const client = {
      getTask: vi.fn(async () => task({ id: "task-1" })),
      listTerminalSessions: vi.fn(async () => [dockSession()]),
      getTerminalSession: vi.fn(async () => dockSession()),
      getFacts: vi.fn(async () => ({ facts: dockFacts, history: [] })),
      // 票据永不返回：不断连断言只看有没有重复取票，不需要真的开 WebSocket。
      terminalTicket: vi.fn(() => new Promise(() => undefined)),
      takeControl: vi.fn(),
      releaseControl: vi.fn(),
      ...overrides,
    } as unknown as LuWuClient;
    return client as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
  }

  it("切到「分工与验收」时终端保持挂载：不 dispose、不重复取票", async () => {
    const client = dockClient();
    render(<TaskDetailPage client={client} taskId="task-1" sessionId="ses-1" />);

    await waitFor(() => expect(screen.getByLabelText("终端")).toBeTruthy());
    await waitFor(() => expect(client.terminalTicket).toHaveBeenCalledTimes(1));
    expect(xtermSpy.created).toBe(1);
    expect(xtermSpy.disposed).toBe(0);
    expect(screen.getByText("四类状态")).toBeTruthy();

    // 切到「分工与验收」：工作台渲染出来，终端停靠栏仍在，终端面板没被卸载。
    fireEvent.click(screen.getByRole("button", { name: "分工与验收" }));
    expect(await screen.findByLabelText("任务 把派发做成人工确认")).toBeTruthy();
    expect(screen.getByLabelText("终端")).toBeTruthy();
    expect(screen.getByText("四类状态")).toBeTruthy();
    expect(xtermSpy.disposed).toBe(0);
    expect(xtermSpy.created).toBe(1);
    expect(client.terminalTicket).toHaveBeenCalledTimes(1);

    // 切回概览也一样。
    fireEvent.click(screen.getByRole("button", { name: "概览与终端" }));
    expect(screen.getByLabelText("终端")).toBeTruthy();
    expect(xtermSpy.disposed).toBe(0);
    expect(xtermSpy.created).toBe(1);
    expect(client.terminalTicket).toHaveBeenCalledTimes(1);
  });

  it("任务页工作台自带的停靠栏：在工作台里切换人工验收 / 风险操作 / 停靠形态都不卸载终端", async () => {
    const client = makeClient({
      listTerminalSessions: vi.fn(async () => [dockSession()]),
      getTerminalSession: vi.fn(async () => dockSession()),
      getFacts: vi.fn(async () => ({ facts: dockFacts, history: [] })),
      terminalTicket: vi.fn(() => new Promise(() => undefined)),
    });
    const { container } = render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "管理工作台" }));
    const panel = await screen.findByLabelText("任务 把派发做成人工确认");
    await waitFor(() => expect(screen.getByLabelText("终端")).toBeTruthy());
    await waitFor(() => expect(client.terminalTicket).toHaveBeenCalledTimes(1));
    expect(xtermSpy.created).toBe(1);

    // 工作台里的三个分区来回切：停靠栏在右侧保持挂载，终端不断连。
    fireEvent.click(within(panel).getByRole("button", { name: "人工验收" }));
    expect(await within(panel).findByLabelText("验收")).toBeTruthy();
    expect(screen.getByLabelText("终端")).toBeTruthy();
    expect(xtermSpy.disposed).toBe(0);

    fireEvent.click(within(panel).getByRole("button", { name: "任务风险操作（取消任务）" }));
    expect(await within(panel).findByText(/取消任务（不会释放或清理现场）/)).toBeTruthy();
    expect(screen.getByLabelText("终端")).toBeTruthy();

    // 停靠形态切换同样只换类名。
    const modeGroup = screen.getByRole("group", { name: "终端停靠位置" });
    fireEvent.click(within(modeGroup).getByRole("button", { name: "右侧分屏" }));
    expect((container.querySelector(".workbench-with-dock") as HTMLElement).className).toContain(
      "workbench-with-dock--right",
    );
    fireEvent.click(within(modeGroup).getByRole("button", { name: "折叠终端" }));
    expect((container.querySelector(".terminal-dock") as HTMLElement).className).toContain(
      "terminal-dock--minimized",
    );
    expect(screen.getByLabelText("终端")).toBeTruthy();
    expect(xtermSpy.created).toBe(1);
    expect(xtermSpy.disposed).toBe(0);
    expect(client.terminalTicket).toHaveBeenCalledTimes(1);
  });

  it("四档停靠形态可切换，折叠与专注全屏都不卸载终端；只读 Escape 退出、可写时不拦截", async () => {
    const client = dockClient();
    const { container } = render(<TaskDetailPage client={client} taskId="task-1" sessionId="ses-1" />);
    await waitFor(() => expect(screen.getByLabelText("终端")).toBeTruthy());
    await waitFor(() => expect(client.terminalTicket).toHaveBeenCalledTimes(1));

    const workspace = container.querySelector(".workbench-with-dock") as HTMLElement;
    expect(workspace).toBeTruthy();
    expect(workspace.className).not.toContain("workbench-with-dock--right");
    const modeGroup = screen.getByRole("group", { name: "终端停靠位置" });
    const dockOf = () => container.querySelector(".terminal-dock") as HTMLElement;

    fireEvent.click(within(modeGroup).getByRole("button", { name: "右侧分屏" }));
    expect(workspace.className).toContain("workbench-with-dock--right");
    expect(xtermSpy.disposed).toBe(0);

    fireEvent.click(within(modeGroup).getByRole("button", { name: "折叠终端" }));
    expect(dockOf().className).toContain("terminal-dock--minimized");
    // 折叠只是藏起画布区：终端组件仍在 DOM 里。
    expect(screen.getByLabelText("终端")).toBeTruthy();
    expect(xtermSpy.disposed).toBe(0);
    expect(xtermSpy.created).toBe(1);

    fireEvent.click(within(modeGroup).getByRole("button", { name: "专注全屏" }));
    expect(dockOf().className).toContain("terminal-dock--focus");
    expect(screen.getByRole("button", { name: "退出停靠全屏" })).toBeTruthy();

    // 只读态：Escape 回到「底部停靠」。
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(dockOf().className).not.toContain("terminal-dock--focus"));
    expect(dockOf().className).not.toContain("terminal-dock--minimized");

    // 可写终端：Escape 属于终端程序，界面绝不截走。
    fireEvent.click(within(modeGroup).getByRole("button", { name: "专注全屏" }));
    const terminalEl = container.querySelector(".terminal") as HTMLElement;
    terminalEl.classList.add("terminal--writable");
    fireEvent.keyDown(document, { key: "Escape" });
    expect(dockOf().className).toContain("terminal-dock--focus");
    terminalEl.classList.remove("terminal--writable");
    fireEvent.keyDown(document, { key: "Escape" });
    await waitFor(() => expect(dockOf().className).not.toContain("terminal-dock--focus"));

    // 「退出停靠全屏」按钮同样回到「底部停靠」。
    fireEvent.click(within(modeGroup).getByRole("button", { name: "专注全屏" }));
    fireEvent.click(screen.getByRole("button", { name: "退出停靠全屏" }));
    expect(dockOf().className).not.toContain("terminal-dock--focus");
    expect(xtermSpy.disposed).toBe(0);
    expect(xtermSpy.created).toBe(1);
    expect(client.terminalTicket).toHaveBeenCalledTimes(1);
  });

  it("待处理阻塞可在任务内就地解除：调用 resolveBlock 并通知外壳刷新角标", async () => {
    const pending = dockBlock();
    let blocks: BlockView[] = [pending];
    const getTerminalSession = vi.fn(async () =>
      dockSession({ blocks: [...blocks], pending_blocks: blocks.filter((b) => b.pending).length }),
    );
    const getFacts = vi.fn(async () => ({ facts: dockFacts, history: [] }));
    const resolveBlock = vi.fn(async () => {
      blocks = [dockBlock({ state: "resolved", pending: false })];
      return { block: blocks[0] };
    });
    const client = dockClient({ getTerminalSession, getFacts, resolveBlock });
    const onPendingBlocksChanged = vi.fn();
    render(
      <TaskDetailPage
        client={client}
        taskId="task-1"
        sessionId="ses-1"
        onPendingBlocksChanged={onPendingBlocksChanged}
      />,
    );

    await waitFor(() => expect(screen.getByText(/agent_permission/)).toBeTruthy());
    expect(getTerminalSession).toHaveBeenCalledTimes(1);
    expect(getFacts).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByRole("button", { name: "解除阻塞" }));
    const dialog = await screen.findByRole("dialog", { name: "解除阻塞" });
    fireEvent.change(within(dialog).getByLabelText("解除阻塞原因"), { target: { value: "已在终端里确认" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "确认解除" }));

    await waitFor(() => expect(resolveBlock).toHaveBeenCalledWith("ses-1", "blk-1", "已在终端里确认"));
    // 成功后重新读取本会话的终端与四类状态，把阻塞列表更新掉。
    await waitFor(() => expect(getTerminalSession).toHaveBeenCalledTimes(2));
    expect(getFacts).toHaveBeenCalledTimes(2);
    await waitFor(() => expect(onPendingBlocksChanged).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "解除阻塞" })).toBeNull());
    expect(screen.getByText(/已解除 1 条，保留在历史里/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "解除阻塞" })).toBeNull();
    // 解除阻塞不是卸载终端：连接与终端实例都还在。
    expect(xtermSpy.disposed).toBe(0);
  });

  it("待处理阻塞可就地标记已读，已读不解除阻塞", async () => {
    const pending = dockBlock();
    let blocks: BlockView[] = [pending];
    const markBlockRead = vi.fn(async () => {
      blocks = [dockBlock({ state: "read", pending: true })];
      return { block: blocks[0], still_pending: true };
    });
    const client = dockClient({
      getTerminalSession: vi.fn(async () => dockSession({ blocks: [...blocks], pending_blocks: 1 })),
      getFacts: vi.fn(async () => ({ facts: dockFacts, history: [] })),
      markBlockRead,
      resolveBlock: vi.fn(async () => ({ block: blocks[0] })),
    });
    render(<TaskDetailPage client={client} taskId="task-1" sessionId="ses-1" />);

    await waitFor(() => expect(screen.getByText("未读")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "标记已读" }));
    await waitFor(() => expect(markBlockRead).toHaveBeenCalledWith("ses-1", "blk-1"));
    await waitFor(() => expect(screen.getByText("已读，仍在待处理")).toBeTruthy());
    const readButton = screen.getByRole("button", { name: "已读" }) as HTMLButtonElement;
    expect(readButton.disabled).toBe(true);
    // 已读不解除：阻塞仍在待处理里，解除按钮还在。
    expect(screen.getByRole("button", { name: "解除阻塞" })).toBeTruthy();
  });
});

describe("就地补齐前置资源并自动回填（#54）", () => {
  const createdBot: BotView = {
    id: "bot-new",
    project_id: "proj-1",
    name: "新 Bot",
    enabled: true,
    max_concurrency: 1,
    revision: 1,
    created_at: 1,
    updated_at: 1,
  };
  const createdRepo: RepositoryView = {
    id: "repo-new",
    project_id: "proj-1",
    logical_key: "luwu-new",
    revision: 1,
    created_at: 1,
    updated_at: 1,
  };
  const createdBinding: BindingView = {
    id: "bind-new",
    project_id: "proj-1",
    repo_id: "repo-new",
    node_id: "node-1",
    canonical_path: "/srv/luwu/new",
    path_key: "k-new",
    state: "pending",
    revision: 1,
    created_at: 1,
    updated_at: 1,
  };
  const nodeView: NodeView = {
    id: "node-1",
    workspace_id: "ws-1",
    display_name: "本机节点",
    identity_state: "trusted",
    os: "linux",
    allowed_root: "/srv",
    revision: 1,
    created_at: 1,
    updated_at: 1,
    endpoints: [],
  };

  it("创建分工缺 Bot 时就地新建 Bot，建好自动回填 Bot 并成功提交分工", async () => {
    let botStore: BotView[] = [];
    const createBot = vi.fn(async () => {
      botStore = [createdBot];
      return createdBot;
    });
    const client = makeClient({
      listBots: vi.fn(async () => [...botStore]),
      createBot,
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    const panel = await openWorkbench();

    fireEvent.click(within(panel).getByRole("button", { name: "新建分工" }));
    const drawer = await screen.findByRole("dialog", { name: "创建分工" });
    // 没有 Bot 时给出就地入口，而不是让人跑去项目页。
    expect(within(drawer).getByText(/这个项目还没有 Bot/)).toBeTruthy();
    fireEvent.click(within(drawer).getByRole("button", { name: /就地新建 Bot/ }));
    const botDialog = await screen.findByRole("dialog", { name: "就地新建 Bot" });
    fireEvent.change(within(botDialog).getByLabelText("Bot 名字"), { target: { value: "新 Bot" } });
    fireEvent.change(within(botDialog).getByLabelText("Bot 角色"), { target: { value: "实现工程师" } });
    // 工具名与并发上限有默认值：默认 codex / 1。
    expect((within(botDialog).getByLabelText("编程工具名") as HTMLInputElement).value).toBe("codex");
    expect((within(botDialog).getByLabelText("并发名额上限") as HTMLInputElement).value).toBe("1");
    fireEvent.click(within(botDialog).getByRole("button", { name: "创建 Bot" }));

    await waitFor(() =>
      expect(createBot).toHaveBeenCalledWith("proj-1", {
        name: "新 Bot",
        max_concurrency: 1,
        enabled: true,
        config: {
          role: "实现工程师",
          scope: ["."],
          tool: { name: "codex", mode: "interactive-pty" },
          allowed_tools: ["codex"],
          cost_source: { category: "subscription", known: true },
          budget: { input_limit_bytes: 200000, reserved_output_bytes: 40000, reserved_system_bytes: 20000 },
          materials: [],
        },
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "就地新建 Bot" })).toBeNull());
    // 新 Bot 自动回填进「创建分工」的 Bot 下拉框。
    await waitFor(() =>
      expect((within(drawer).getByLabelText("分工的 Bot") as HTMLSelectElement).value).toBe("bot-new"),
    );

    fireEvent.change(within(drawer).getByLabelText("这条分工要做什么"), { target: { value: "新建 Bot 后分工" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "创建分工" }));
    await waitFor(() =>
      expect(client.createAssignment).toHaveBeenCalledWith("task-1", {
        bot_id: "bot-new",
        required: true,
        goal: "新建 Bot 后分工",
      }),
    );
  });

  it("就地新建 Bot 的默认工具优先取探测到的第一个可用工具（#105 对齐），探测不到才用 codex", async () => {
    const client = makeClient({
      listBots: vi.fn(async () => []),
      listNodes: vi.fn(async () => [{ ...nodeView, trusted_capability_snapshot_id: "snap-1" }]),
      listNodeCapabilities: vi.fn(async () => [
        {
          id: "cap-1",
          node_id: "node-1",
          source: "node_observed",
          trusted: true,
          connection_ref: "unix:///run/luwu.sock",
          connection_epoch: "epoch-1",
          generation: 1,
          version: "0.4.0",
          decision: "available",
          result: "ok",
          schema_matches: true,
          missing: [],
          degradations: [],
          tools: [
            { name: "codex", version: "1", available: false },
            { name: "pi", version: "1", available: true },
          ],
          observed_at: 1,
          recorded_at: 1,
        },
      ]),
      createBot: vi.fn(async () => createdBot),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    const panel = await openWorkbench();

    fireEvent.click(within(panel).getByRole("button", { name: "新建分工" }));
    const drawer = await screen.findByRole("dialog", { name: "创建分工" });
    fireEvent.click(within(drawer).getByRole("button", { name: /就地新建 Bot/ }));
    const botDialog = await screen.findByRole("dialog", { name: "就地新建 Bot" });
    // 已探测到可用工具 pi：默认工具换成 pi，不可用的 codex 不会成为默认。
    await waitFor(() =>
      expect((within(botDialog).getByLabelText("编程工具名") as HTMLInputElement).value).toBe("pi"),
    );
    expect(within(botDialog).getByRole("button", { name: "pi" }).getAttribute("aria-pressed")).toBe("true");
  });

  it("创建分工缺绑定时就地登记绑定（含就地建仓库），建好自动回填并提交分工", async () => {
    let bindingStore: BindingView[] = [];
    let repoStore: RepositoryView[] = [];
    const createRepository = vi.fn(async (_projectId: string, logicalKey: string) => {
      repoStore = [{ ...createdRepo, logical_key: logicalKey }];
      return repoStore[0];
    });
    const createBinding = vi.fn(async () => {
      bindingStore = [createdBinding];
      return createdBinding;
    });
    const client = makeClient({
      listBindings: vi.fn(async () => [...bindingStore]),
      listRepositories: vi.fn(async () => [...repoStore]),
      listNodes: vi.fn(async () => [nodeView]),
      createRepository,
      createBinding,
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    const panel = await openWorkbench();

    fireEvent.click(within(panel).getByRole("button", { name: "新建分工" }));
    const drawer = await screen.findByRole("dialog", { name: "创建分工" });
    // 默认 Bot 下拉里有 Bot：这次只补绑定。
    fireEvent.change(within(drawer).getByLabelText("分工的 Bot"), { target: { value: "bot-1" } });

    fireEvent.click(within(drawer).getByRole("button", { name: /就地登记绑定/ }));
    const bindingDialog = await screen.findByRole("dialog", { name: "就地登记绑定" });

    // 还没有仓库：在弹窗里先建一个仓库，建好即选中。
    fireEvent.change(within(bindingDialog).getByLabelText("仓库标识"), { target: { value: "luwu-new" } });
    fireEvent.click(within(bindingDialog).getByRole("button", { name: "登记仓库" }));
    await waitFor(() => expect(createRepository).toHaveBeenCalledWith("proj-1", "luwu-new", ""));
    await waitFor(() =>
      expect((within(bindingDialog).getByLabelText("绑定的仓库") as HTMLSelectElement).value).toBe("repo-new"),
    );

    // 节点清单来自 listNodes()。
    await waitFor(() => expect(within(bindingDialog).getByText("本机节点")).toBeTruthy());
    fireEvent.change(within(bindingDialog).getByLabelText("绑定的节点"), { target: { value: "node-1" } });
    fireEvent.change(within(bindingDialog).getByLabelText("节点上的目录"), { target: { value: "/srv/luwu/new" } });
    fireEvent.click(within(bindingDialog).getByRole("button", { name: "登记绑定" }));

    await waitFor(() =>
      expect(createBinding).toHaveBeenCalledWith("proj-1", {
        repo_id: "repo-new",
        node_id: "node-1",
        path: "/srv/luwu/new",
        confirmed: false,
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "就地登记绑定" })).toBeNull());
    // 新绑定自动回填进「创建分工」的绑定下拉框。
    await waitFor(() =>
      expect((within(drawer).getByLabelText("绑定（可选）") as HTMLSelectElement).value).toBe("bind-new"),
    );

    fireEvent.change(within(drawer).getByLabelText("这条分工要做什么"), { target: { value: "绑定补齐后分工" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "创建分工" }));
    await waitFor(() =>
      expect(client.createAssignment).toHaveBeenCalledWith("task-1", {
        bot_id: "bot-1",
        required: true,
        goal: "绑定补齐后分工",
        binding_id: "bind-new",
      }),
    );
  });

  it("还没有项目时在任务页就地新建第一个项目并自动切为当前项目", async () => {
    let projectStore: ProjectView[] = [];
    const created: ProjectView = { ...project, id: "proj-new", name: "新项目", revision: 1 };
    const createProject = vi.fn(async (name: string) => {
      projectStore = [{ ...created, name }];
      return projectStore[0];
    });
    const listTasks = vi.fn(async () => [] as TaskView[]);
    const client = makeClient({
      listProjects: vi.fn(async () => ({ projects: [...projectStore], workspaceId: "ws-1" })),
      createProject,
      listTasks,
    });
    const onProjectChange = vi.fn();
    render(<TasksPage client={client} onProjectChange={onProjectChange} />);

    await waitFor(() => expect(screen.getByText("还没有项目")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "新建第一个项目" }));
    const dialog = await screen.findByRole("dialog", { name: "新建项目" });
    fireEvent.change(within(dialog).getByLabelText("项目名"), { target: { value: "新项目" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "创建项目" }));

    await waitFor(() => expect(createProject).toHaveBeenCalledWith("新项目"));
    await waitFor(() => expect(onProjectChange).toHaveBeenCalledWith("proj-new"));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "新建项目" })).toBeNull());
    // 新项目自动成为当前项目，任务列表直接指向它。
    expect(listTasks).toHaveBeenCalledWith("proj-new");
    expect((screen.getByLabelText("任务所属项目") as HTMLSelectElement).value).toBe("proj-new");
    await waitFor(() => expect(screen.getByText("还没有任务")).toBeTruthy());
  });
});

describe("整行操控与跨对象速览（#54）", () => {
  it("任务列表整行可点、可键盘选中：点击行即打开工作台并通知外壳", async () => {
    const onSelectTask = vi.fn();
    const client = makeClient();
    render(<TasksPage client={client} onSelectTask={onSelectTask} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());

    const row = screen.getByText("把派发做成人工确认").closest("li") as HTMLElement;
    expect(row.className).toContain("row--selectable");
    expect(row.getAttribute("data-selectable-row")).toBe("true");
    expect(row.tabIndex).toBe(0);

    fireEvent.click(screen.getByText("把派发做成人工确认"));
    expect(onSelectTask).toHaveBeenCalledWith("task-1");
    expect(await screen.findByLabelText("任务 把派发做成人工确认")).toBeTruthy();
    expect(row.className).toContain("row--selected");

    // 行内「管理工作台」按钮只触发一次选中，不会因冒泡重复触发。
    onSelectTask.mockClear();
    fireEvent.click(within(row).getByRole("button", { name: "管理工作台" }));
    expect(onSelectTask).toHaveBeenCalledTimes(1);
    expect(onSelectTask).toHaveBeenCalledWith("task-1");

    // 键盘 Enter / 空格同样能选中这一行。
    onSelectTask.mockClear();
    fireEvent.keyDown(row, { key: "Enter" });
    expect(onSelectTask).toHaveBeenCalledWith("task-1");
    onSelectTask.mockClear();
    fireEvent.keyDown(row, { key: " " });
    expect(onSelectTask).toHaveBeenCalledWith("task-1");
  });

  it("点击分工中的 Bot 与绑定芯片，就地滑出速览抽屉（显示可读名而不是裸 ID）", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    await openWorkbench();
    const assignmentPanel = await screen.findByLabelText("分工 asg-1");

    // Bot 芯片带可读的 Bot 名字；点击滑出 Bot 速览。
    const botChip = within(assignmentPanel).getByTitle("Bot · 实现 Bot");
    fireEvent.click(botChip);
    const botPeek = await screen.findByRole("dialog", { name: "Bot 速览" });
    await waitFor(() => expect(within(botPeek).getByText("已启用")).toBeTruthy());
    // 速览里显示的是可读的 Bot 名字，而不是只有裸 id。
    expect(within(botPeek).getAllByText("实现 Bot").length).toBeGreaterThan(0);
    fireEvent.click(within(botPeek).getByRole("button", { name: "关闭" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Bot 速览" })).toBeNull());

    // 绑定芯片把 binding_id 解析成目录路径；点击滑出绑定速览。
    const bindingChip = within(assignmentPanel).getByTitle("/srv/luwu/core · 已确认");
    fireEvent.click(bindingChip);
    const bindingPeek = await screen.findByRole("dialog", { name: "绑定速览" });
    await waitFor(() => expect(within(bindingPeek).getByText("/srv/luwu/core")).toBeTruthy());
    expect(within(bindingPeek).getByText("confirmed")).toBeTruthy();
  });

  it("预检计划里的节点芯片点击后滑出节点速览", async () => {
    const nodeView: NodeView = {
      id: "node-1",
      workspace_id: "ws-1",
      display_name: "本机节点",
      identity_state: "trusted",
      os: "linux",
      allowed_root: "/srv",
      revision: 1,
      created_at: 1,
      updated_at: 1,
      endpoints: [],
    };
    const base = preflight();
    const withNode = preflight({
      plan: {
        ...base.plan,
        node: {
          node_id: "node-1",
          display_name: "本机节点",
          os: "linux",
          allowed_root: "/srv",
          identity_state: "trusted",
          identity_trusted: true,
        },
      },
    });
    const client = makeClient({
      listNodes: vi.fn(async () => [nodeView]),
      createPreflight: vi.fn(async () => withNode),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    await openWorkbench();
    const assignmentPanel = await screen.findByLabelText("分工 asg-1");

    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "生成预检" }));
    const planBox = await within(assignmentPanel).findByLabelText("派发计划摘要");
    fireEvent.click(within(planBox).getByTitle("节点 · 本机节点"));

    const nodePeek = await screen.findByRole("dialog", { name: "节点速览" });
    await waitFor(() => expect(within(nodePeek).getByText("这个节点还没有登记端点。")).toBeTruthy());
    expect(within(nodePeek).getByText("身份确认状态")).toBeTruthy();
  });
});

// --------------------------------------------------------------------------- #58

describe("任务、分工与人工验收表单 InfoTip 填写说明（#58）", () => {
  it("创建分工抽屉：Bot 与必需分工说明可展开，点 ⓘ 不切换必需分工勾选态", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    const panel = await openWorkbench();

    fireEvent.click(within(panel).getByRole("button", { name: "新建分工" }));
    const drawer = await screen.findByRole("dialog", { name: "创建分工" });

    for (const label of ["Bot", "绑定（可选）", "这条分工要做什么", "期望交付（可选）", "必需分工"]) {
      expect(within(drawer).getByRole("button", { name: `${label}填写说明` })).toBeTruthy();
    }

    fireEvent.click(within(drawer).getByRole("button", { name: "Bot填写说明" }));
    const botInfo = screen.getByRole("region", { name: "Bot填写说明" });
    expect(within(botInfo).getByText(/只能从本项目的 Agent 预设里选/)).toBeTruthy();

    // 必需分工是带 InfoTip 的 CheckField：点 ⓘ 只展开说明，不切勾选态。
    const required = within(drawer).getByLabelText("必需分工") as HTMLInputElement;
    expect(required.checked).toBe(true);
    fireEvent.click(within(drawer).getByRole("button", { name: "必需分工填写说明" }));
    expect(screen.queryByRole("region", { name: "Bot填写说明" })).toBeNull();
    expect(screen.getByRole("region", { name: "必需分工填写说明" })).toBeTruthy();
    expect(required.checked).toBe(true);

    // Escape 只关浮层，抽屉仍在。
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("region", { name: "必需分工填写说明" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "创建分工" })).toBeTruthy();
    expect(required.checked).toBe(true);
    // 点复选框本身仍然可以切换。
    fireEvent.click(required);
    expect(required.checked).toBe(false);
  });

  it("分工阶段 3/4：隔离原因与提交对象 ID 等说明可展开，示例可复制", async () => {
    const writeText = vi.fn(async () => undefined);
    const client = makeClient();
    await withNavigatorClipboard({ writeText }, async () => {
      render(<TasksPage client={client} />);
      await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
      await openWorkbench();
      const assignmentPanel = await screen.findByLabelText("分工 asg-1");

      // 阶段 3：运行 ID 与隔离原因都有说明。
      fireEvent.click(within(assignmentPanel).getByRole("button", { name: "运行与核对" }));
      expect(within(assignmentPanel).getByRole("button", { name: "运行 ID填写说明" })).toBeTruthy();
      const danger = within(assignmentPanel).getByLabelText("异常与风险处置");
      fireEvent.click(within(danger).getByRole("button", { name: "隔离原因填写说明" }));
      const isolateInfo = screen.getByRole("region", { name: "隔离原因填写说明" });
      expect(within(isolateInfo).getByText(/不释放名额，也不清理现场/)).toBeTruthy();
      expect(within(isolateInfo).getByText(/旧进程可能仍在远端运行并继续计费/)).toBeTruthy();
      fireEvent.keyDown(document, { key: "Escape" });
      expect(screen.queryByRole("region", { name: "隔离原因填写说明" })).toBeNull();
      expect(within(danger).getByLabelText("隔离原因")).toBeTruthy();

      // 阶段 4：交付登记各字段的说明。
      fireEvent.click(within(assignmentPanel).getByRole("button", { name: "交付与复核" }));
      for (const label of ["仓库", "提交算法", "提交对象 ID", "摘要", "位置引用（可选）"]) {
        expect(within(assignmentPanel).getByRole("button", { name: `${label}填写说明` })).toBeTruthy();
      }
      fireEvent.click(within(assignmentPanel).getByRole("button", { name: "提交对象 ID填写说明" }));
      const oidInfo = screen.getByRole("region", { name: "提交对象 ID填写说明" });
      expect(within(oidInfo).getByText("3f5c0a9e7b2d4c1f8a6e9d0b3c7f1a2e4d5b6c7d")).toBeTruthy();
      fireEvent.click(
        within(oidInfo).getByRole("button", { name: "复制示例 sha1 提交 3f5c0a9e7b2d4c1f8a6e9d0b3c7f1a2e4d5b6c7d" }),
      );
      expect(writeText).toHaveBeenCalledWith("3f5c0a9e7b2d4c1f8a6e9d0b3c7f1a2e4d5b6c7d");
      fireEvent.keyDown(document, { key: "Escape" });

      // 登记一条交付后打开复核表单：复核结论与复核理由都有说明。
      fireEvent.change(within(assignmentPanel).getByLabelText("交付的仓库"), { target: { value: "repo-1" } });
      fireEvent.change(within(assignmentPanel).getByLabelText("提交对象 ID"), { target: { value: "c".repeat(40) } });
      fireEvent.change(within(assignmentPanel).getByLabelText("交付摘要"), { target: { value: "实现工作台" } });
      fireEvent.click(within(assignmentPanel).getByRole("button", { name: "登记交付" }));
      await waitFor(() => expect(within(assignmentPanel).getByText("del-1")).toBeTruthy());
      fireEvent.click(within(assignmentPanel).getByRole("button", { name: "复核交付" }));
      expect(within(assignmentPanel).getByRole("button", { name: "复核结论填写说明" })).toBeTruthy();
      expect(within(assignmentPanel).getByRole("button", { name: "复核理由填写说明" })).toBeTruthy();
      fireEvent.click(within(assignmentPanel).getByRole("button", { name: "复核结论填写说明" }));
      const reviewInfo = screen.getByRole("region", { name: "复核结论填写说明" });
      expect(within(reviewInfo).getByText(/通过：进入下一步/)).toBeTruthy();
    });
  });

  it("人工验收：验收说明说明可展开且仍命中输入框，验收令牌与重开原因也有说明", async () => {
    const client = makeClient({
      getTask: vi.fn(async () => task({ state: "accepted", revision: 7 })),
      acceptanceReview: vi.fn(async () => review({ task_state: "accepted", task_revision: 7 })),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    const panel = await openWorkbench();

    fireEvent.click(within(panel).getByRole("button", { name: "人工验收" }));
    const acceptance = await within(panel).findByLabelText("验收");
    await waitFor(() => expect(within(acceptance).getByText(/验收条件已满足/)).toBeTruthy());

    // 验收说明：ⓘ 可展开，getByLabelText("验收说明") 仍命中输入框。
    const reasonInput = within(acceptance).getByLabelText("验收说明") as HTMLInputElement;
    expect(reasonInput.tagName).toBe("INPUT");
    fireEvent.click(within(acceptance).getByRole("button", { name: "验收说明填写说明" }));
    const info = screen.getByRole("region", { name: "验收说明填写说明" });
    expect(within(info).getByText(/打回时必填/)).toBeTruthy();
    expect(within(info).getByText(/review_token/)).toBeTruthy();
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("region", { name: "验收说明填写说明" })).toBeNull();

    // 验收令牌旁的 ⓘ 也说明令牌用途。
    fireEvent.click(within(acceptance).getByRole("button", { name: "验收令牌填写说明" }));
    expect(screen.getByRole("region", { name: "验收令牌填写说明" })).toBeTruthy();
    fireEvent.keyDown(document, { key: "Escape" });

    // 重开原因：说明可展开，原输入框仍可命中。
    fireEvent.click(within(acceptance).getByRole("button", { name: "重开原因填写说明" }));
    const reopenInfo = screen.getByRole("region", { name: "重开原因填写说明" });
    expect(within(reopenInfo).getByText(/历史验收快照会保留/)).toBeTruthy();
    fireEvent.keyDown(document, { key: "Escape" });
    expect(within(acceptance).getByLabelText("重开原因").tagName).toBe("INPUT");
  });
});

// --------------------------------------------------------------------------- #65

describe("分工运行与交付持久读模型、编辑与名额释放（#65）", () => {
  it("刷新后自动还原历史运行：落第 3 步、带出活跃 run_id 并列出历史尝试", async () => {
    const client = makeClient({
      getAssignment: vi.fn(async () =>
        assignment({
          runs: [
            {
              run_id: "run-1",
              attempt_no: 1,
              active: true,
              phase: "running",
              isolated: false,
              bot_slot_released: false,
              created_at: 1,
              updated_at: 2,
            },
          ],
        }),
      ),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    await openWorkbench();
    const assignmentPanel = await screen.findByLabelText("分工 asg-1");

    await waitFor(() =>
      expect(within(assignmentPanel).getByRole("button", { name: "运行与核对" }).getAttribute("aria-pressed")).toBe(
        "true",
      ),
    );
    expect((within(assignmentPanel).getByLabelText("运行 ID") as HTMLInputElement).value).toBe("run-1");
    const history = within(assignmentPanel).getByRole("group", { name: "历史尝试" });
    expect(within(history).getByRole("button", { name: /第 1 次尝试 · running/ })).toBeTruthy();
  });

  it("刷新后落第 4 步并列出服务端返回的交付，当前复核交付显示复核结论", async () => {
    const client = makeClient({
      getAssignment: vi.fn(async () =>
        assignment({
          review_state: "passed",
          current_delivery_id: "del-9",
          deliveries: [
            {
              id: "del-9",
              assignment_id: "asg-1",
              task_id: "task-1",
              repo_id: "repo-1",
              commit_algorithm: "sha1",
              commit_oid: "c".repeat(40),
              summary: "刷新后的交付摘要",
              location_ref: "refs/heads/feat",
              state: "confirmed",
              created_at: 5,
            },
          ],
        }),
      ),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    await openWorkbench();
    const assignmentPanel = await screen.findByLabelText("分工 asg-1");

    await waitFor(() =>
      expect(within(assignmentPanel).getByRole("button", { name: "交付与复核" }).getAttribute("aria-pressed")).toBe(
        "true",
      ),
    );
    expect(within(assignmentPanel).getByText("del-9")).toBeTruthy();
    expect(within(assignmentPanel).getByText("刷新后的交付摘要")).toBeTruthy();
    expect(within(assignmentPanel).getByText("refs/heads/feat")).toBeTruthy();
    expect(within(assignmentPanel).getAllByText("已通过").length).toBeGreaterThan(0);
  });

  it("按交付 ID 复核兜底入口：不需要服务端返回交付列表也能发起复核", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    await openWorkbench();
    const assignmentPanel = await screen.findByLabelText("分工 asg-1");

    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "交付与复核" }));
    fireEvent.click(within(assignmentPanel).getByText("按交付 ID 复核（兜底入口）"));
    fireEvent.change(within(assignmentPanel).getByLabelText("交付 ID"), { target: { value: "del-9" } });
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "按这个交付 ID 复核" }));

    const manualForm = await within(assignmentPanel).findByLabelText("按交付 ID 复核表单");
    fireEvent.change(within(manualForm).getByLabelText("复核理由"), { target: { value: "核对过" } });
    fireEvent.click(within(manualForm).getByRole("button", { name: "保存复核" }));

    await waitFor(() => expect(client.reviewDelivery).toHaveBeenCalledWith("del-9", "pass", "核对过"));
  });

  it("编辑分工可补绑仓库并配置前置条件，带 If-Match 修订提交", async () => {
    const updateAssignment = vi.fn(async () => assignment({ revision: 3, binding_id: "bind-1" }));
    const client = makeClient({
      updateAssignment,
      getAssignment: vi.fn(async () => assignment({ binding_id: null })),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    await openWorkbench();
    const assignmentPanel = await screen.findByLabelText("分工 asg-1");
    await waitFor(() => expect(within(assignmentPanel).getByText("未绑定")).toBeTruthy());

    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "编辑分工" }));
    const drawer = await screen.findByRole("dialog", { name: "编辑分工" });

    fireEvent.change(within(drawer).getByLabelText("编辑分工的绑定"), { target: { value: "bind-1" } });
    fireEvent.change(within(drawer).getByLabelText("编辑分工目标"), { target: { value: "补绑后继续" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "添加前置条件" }));
    fireEvent.change(within(drawer).getByLabelText("前置条件 1 类型"), { target: { value: "delivery_confirmed" } });
    fireEvent.change(within(drawer).getByLabelText("前置条件 1 交付 ID"), { target: { value: "del-1" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "保存分工" }));

    await waitFor(() =>
      expect(updateAssignment).toHaveBeenCalledWith(
        "asg-1",
        {
          bot_id: "bot-1",
          binding_id: "bind-1",
          required: true,
          goal: "补绑后继续",
          expected_delivery: "工作台提交",
          prerequisites: [{ kind: "delivery_confirmed", delivery_id: "del-1" }],
          reason: "工作台修订分工",
        },
        2,
      ),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "编辑分工" })).toBeNull());
  });

  it("创建分工可配置上游分工前置条件，未配置时不额外发送字段", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    const panel = await openWorkbench();

    fireEvent.click(within(panel).getByRole("button", { name: "新建分工" }));
    const drawer = await screen.findByRole("dialog", { name: "创建分工" });
    fireEvent.change(within(drawer).getByLabelText("分工的 Bot"), { target: { value: "bot-1" } });
    fireEvent.change(within(drawer).getByLabelText("这条分工要做什么"), { target: { value: "补上验收面板" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "添加前置条件" }));
    fireEvent.change(within(drawer).getByLabelText("前置条件 1 上游分工"), { target: { value: "asg-1" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "创建分工" }));

    await waitFor(() =>
      expect(client.createAssignment).toHaveBeenCalledWith("task-1", {
        bot_id: "bot-1",
        required: true,
        goal: "补上验收面板",
        prerequisites: [{ kind: "upstream_delivered", upstream_assignment_id: "asg-1" }],
      }),
    );
  });

  it("编辑任务可修订标题、目标与验收项，带 If-Match 提交；已验收任务不给入口", async () => {
    const updateTask = vi.fn(async () => task({ revision: 4, title: "改过的标题" }));
    const client = makeClient({ updateTask });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    const panel = await openWorkbench();

    fireEvent.click(within(panel).getByRole("button", { name: "编辑任务" }));
    const drawer = await screen.findByRole("dialog", { name: "编辑任务" });
    fireEvent.change(within(drawer).getByLabelText("任务标题"), { target: { value: "改过的标题" } });
    fireEvent.change(within(drawer).getByLabelText("任务目标"), { target: { value: "新目标" } });
    fireEvent.change(within(drawer).getByLabelText("验收项 1 描述"), { target: { value: "改过的验收项" } });
    fireEvent.change(within(drawer).getByLabelText("修订说明"), { target: { value: "补充验收项" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "保存任务" }));

    await waitFor(() =>
      expect(updateTask).toHaveBeenCalledWith(
        "task-1",
        {
          title: "改过的标题",
          goal: "新目标",
          acceptance_items: [
            {
              stable_key: "k1",
              text: "改过的验收项",
              required: true,
              verification_method: "automated_test",
              input_kind: "code",
            },
          ],
          reason: "补充验收项",
        },
        3,
      ),
    );
  });

  it("已验收任务不提供编辑任务入口", async () => {
    const client = makeClient({
      getTask: vi.fn(async () => task({ state: "accepted", revision: 7 })),
      updateTask: vi.fn(async () => task()),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    const panel = await openWorkbench();
    expect(within(panel).queryByRole("button", { name: "编辑任务" })).toBeNull();
  });

  it("隔离后独立释放 Bot 本地调度名额：必须写原因并勾选计费风险确认", async () => {
    const releaseBotSlot = vi.fn(async () => ({
      release_id: "rel-1",
      run_id: "run-1",
      isolation_id: "iso-1",
      reason: "已确认释放",
      released_at: 3,
      assignment_still_occupied: true,
      old_process_risk: true,
    }));
    const getRun = vi.fn(async () => ({ ...run, isolated: true }));
    const client = makeClient({ releaseBotSlot, getRun });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    await openWorkbench();
    const assignmentPanel = await screen.findByLabelText("分工 asg-1");

    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "运行与核对" }));
    fireEvent.change(within(assignmentPanel).getByLabelText("运行 ID"), { target: { value: "run-1" } });
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "读取运行" }));
    await within(assignmentPanel).findByLabelText("运行状态");

    const slotBlock = await within(assignmentPanel).findByLabelText("释放 Bot 本地调度名额");
    const releaseButton = within(slotBlock).getByRole("button", { name: "释放 Bot 名额" }) as HTMLButtonElement;
    fireEvent.change(within(slotBlock).getByLabelText("名额释放原因"), { target: { value: "已确认释放" } });
    expect(releaseButton.disabled).toBe(true);
    fireEvent.click(within(slotBlock).getByLabelText("我已知晓原进程仍可能在远端运行并继续产生费用"));
    await waitFor(() => expect(releaseButton.disabled).toBe(false));
    fireEvent.click(releaseButton);

    await waitFor(() =>
      expect(releaseBotSlot).toHaveBeenCalledWith("run-1", {
        reason: "已确认释放",
        billing_risk_acknowledged: true,
      }),
    );
    // 释放后刷新运行与分工：占用的 getRun 次数从 1 变 2。
    await waitFor(() => expect(getRun).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(within(assignmentPanel).queryByRole("button", { name: "释放 Bot 名额" })).toBeNull());
  });
});

// --------------------------------------------------------------------------- #
// #70：多维执行态势胶囊、态势筛选、全宽编排、事件驱动与可行动阻塞
// --------------------------------------------------------------------------- #

const situationFact = (status: string, extra: Partial<FactView> = {}): FactView => ({
  status,
  source: "node_observed",
  stale: false,
  ...extra,
});

const situationFacts: FactsView = {
  connection: situationFact("online"),
  process: situationFact("running"),
  agent: situationFact("blocked", { source: "program_report" }),
  delivery: situationFact("none", { source: "human" }),
};

function inboxItemOf(blockId: string, taskId?: string, pending = true): InboxItem {
  return {
    block: {
      block_id: blockId,
      session_id: `ses-${blockId}`,
      kind: "agent_permission",
      occurrence: `occ-${blockId}`,
      detail: "等待权限确认",
      state: "open",
      occurrence_no: 1,
      opened_at: 1,
      pending,
    },
    session: {
      session_id: `ses-${blockId}`,
      display_name: `终端 ${blockId}`,
      node_label: "本机",
      facts: situationFacts,
      control: { writable: false, control_epoch: 0 },
      node_trusted: true,
      isolated: false,
      ...(taskId ? { task_id: taskId, run_id: `run-${blockId}`, assignment_id: "asg-1" } : {}),
    },
  };
}

/** FakeEventSocket 是最小的事件流 WebSocket 替身：测试推事件帧进 Provider。 */
class FakeEventSocket implements EventSocketLike {
  readyState = 1;
  closed = false;
  onopen: ((ev: unknown) => void) | null = null;
  onmessage: ((ev: { data: unknown }) => void) | null = null;
  onclose: ((ev: unknown) => void) | null = null;
  onerror: ((ev: unknown) => void) | null = null;

  constructor(readonly url: string) {}

  close(): void {
    this.closed = true;
    this.readyState = 3;
  }

  push(frame: Record<string, unknown>): void {
    this.onmessage?.({ data: JSON.stringify(frame) });
  }
}

function eventBusHarness() {
  const sockets: FakeEventSocket[] = [];
  const bus = {
    eventsTicket: vi.fn(async () => ({ ticket: "tk-1", path: "/api/v1/events/ws" })),
    eventsAfter: vi.fn(async (after: number) => ({ kinds: [], cursor: after })),
  };
  const socketFactory = (url: string) => {
    const socket = new FakeEventSocket(url);
    sockets.push(socket);
    return socket;
  };
  return { sockets, bus, socketFactory };
}

async function flushEvents(): Promise<void> {
  await act(async () => {
    for (let i = 0; i < 4; i += 1) await Promise.resolve();
  });
}

describe("任务列表的多维执行态势与态势筛选（#70）", () => {
  it("任务行并列显示真实正交执行态势：执行中、分工复核进度、必需验收项与精确关联的待解阻塞", async () => {
    const first = task({
      id: "task-1",
      title: "任务甲",
      active_run_count: 2,
      acceptance_items: [
        { item_id: "item-1", stable_key: "k1", text: "a", required: true, verification_method: "automated_test" },
        { item_id: "item-2", stable_key: "k2", text: "b", required: true, verification_method: "manual_test" },
        { item_id: "item-3", stable_key: "k3", text: "c", required: false, verification_method: "manual_test" },
      ],
      assignments: [
        { id: "asg-1", bot_id: "bot-1", required: true, goal: "一", review_state: "passed", revision: 1 },
        { id: "asg-2", bot_id: "bot-1", required: true, goal: "二", review_state: "none", revision: 1 },
      ],
    });
    const second = task({
      id: "task-2",
      title: "任务乙",
      active_run_count: 0,
      acceptance_items: [
        { item_id: "item-1", stable_key: "k1", text: "x", required: true, verification_method: "automated_test" },
      ],
      assignments: [],
    });
    const client = makeClient({
      listTasks: vi.fn(async () => [first, second]),
      inbox: vi.fn(async () => ({
        items: [
          inboxItemOf("blk-1", "task-1", true),
          inboxItemOf("blk-2", "task-1", false), // 已解除的不算
          inboxItemOf("blk-3", undefined, true), // 未绑定的会话不猜给任何任务
        ],
        cursor: 3,
      })),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("任务甲")).toBeTruthy());
    const row = screen.getByText("任务甲").closest("li") as HTMLElement;
    await waitFor(() => expect(within(row).getByText("1 待解阻塞")).toBeTruthy());

    // 服务端状态文案不改，态势徽标并列在其旁。
    expect(within(row).getByText("草稿")).toBeTruthy();
    expect(within(row).getByText("2 执行中").closest(".badge")?.querySelector(".tick--ok")).toBeTruthy();
    expect(within(row).getByText("分工 1/2 已过")).toBeTruthy();
    expect(within(row).getByText("必需验收 2 项")).toBeTruthy();
    expect(within(row).getByText("1 待解阻塞").closest(".badge")?.className).toContain("badge--danger");

    // 另一条任务：未绑定会话的阻塞不会被算到它头上；没有分工就不显示复核进度。
    const other = screen.getByText("任务乙").closest("li") as HTMLElement;
    expect(within(other).queryByText(/待解阻塞/)).toBeNull();
    expect(within(other).queryByText(/执行中/)).toBeNull();
    expect(within(other).queryByText(/分工 /)).toBeNull();
    expect(within(other).getByText("必需验收 1 项")).toBeTruthy();
  });

  it("态势筛选芯片与状态筛选可叠加：全部 / 有阻塞 / 执行中 / 待复核", async () => {
    const blocked = task({
      id: "task-1",
      title: "有阻塞任务",
      active_run_count: 2,
      assignments: [
        { id: "asg-1", bot_id: "bot-1", required: true, goal: "g", review_state: "passed", revision: 1 },
      ],
    });
    const waitingReview = task({
      id: "task-2",
      title: "待复核任务",
      active_run_count: 0,
      assignments: [{ id: "asg-2", bot_id: "bot-1", required: true, goal: "g", review_state: "none", revision: 1 }],
    });
    const client = makeClient({
      listTasks: vi.fn(async () => [blocked, waitingReview]),
      inbox: vi.fn(async () => ({ items: [inboxItemOf("blk-1", "task-1", true)], cursor: 1 })),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("有阻塞任务")).toBeTruthy());
    await waitFor(() =>
      expect(within(screen.getByText("有阻塞任务").closest("li") as HTMLElement).getByText("1 待解阻塞")).toBeTruthy(),
    );

    const group = screen.getByRole("group", { name: "态势筛选" });
    const chip = (label: string) => within(group).getByRole("button", { name: label });
    expect(chip("全部").getAttribute("aria-pressed")).toBe("true");

    fireEvent.click(chip("有阻塞"));
    expect(chip("有阻塞").getAttribute("aria-pressed")).toBe("true");
    expect(screen.getByText("有阻塞任务")).toBeTruthy();
    expect(screen.queryByText("待复核任务")).toBeNull();

    fireEvent.click(chip("待复核"));
    expect(screen.queryByText("有阻塞任务")).toBeNull();
    expect(screen.getByText("待复核任务")).toBeTruthy();

    fireEvent.click(chip("执行中"));
    expect(screen.getByText("有阻塞任务")).toBeTruthy();
    expect(screen.queryByText("待复核任务")).toBeNull();

    // 与状态筛选叠加：状态选「已验收」时两条都是草稿，一律不显示。
    fireEvent.change(screen.getByLabelText("任务状态筛选"), { target: { value: "accepted" } });
    expect(screen.queryByText("有阻塞任务")).toBeNull();
    expect(screen.getByText("没有符合当前筛选的任务。")).toBeTruthy();

    // 状态回到全部，态势筛选仍然保留。
    fireEvent.change(screen.getByLabelText("任务状态筛选"), { target: { value: "" } });
    expect(screen.getByText("有阻塞任务")).toBeTruthy();
    expect(screen.queryByText("待复核任务")).toBeNull();
  });
});

describe("全宽编排模式与验收概览胶囊（#70）", () => {
  it("收起任务列表切到全宽编排，工作台顶部用「快速切换任务」下拉切换；展开后列表与整行语义原样回来", async () => {
    const first = task({ id: "task-1", title: "任务甲" });
    const second = task({ id: "task-2", title: "任务乙", goal: "乙任务的目标" });
    const getTask = vi.fn(async (id: string) => (id === "task-2" ? second : first));
    const client = makeClient({ listTasks: vi.fn(async () => [first, second]), getTask });
    const view = render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("任务甲")).toBeTruthy());
    const rowA = screen.getByText("任务甲").closest("li") as HTMLElement;
    fireEvent.click(within(rowA).getByRole("button", { name: "管理工作台" }));
    await screen.findByLabelText("任务 任务甲");

    const collapse = screen.getByRole("button", { name: "收起任务列表" });
    expect(collapse.getAttribute("aria-expanded")).toBe("true");
    fireEvent.click(collapse);

    expect(view.container.querySelector(".master-detail")?.className).toContain("master-detail--collapsed");
    // 左侧列表列隐藏。
    expect(screen.queryByRole("button", { name: "管理工作台" })).toBeNull();
    const expand = screen.getByRole("button", { name: "展开任务列表" });
    expect(expand.getAttribute("aria-expanded")).toBe("false");

    // 工作台顶部快速切换器列出全部可见任务，onChange 即切换选中任务。
    const quick = screen.getByLabelText("快速切换任务") as HTMLSelectElement;
    expect(Array.from(quick.options).map((option) => option.textContent)).toEqual([
      "选择一个任务",
      "任务甲",
      "任务乙",
    ]);
    fireEvent.change(quick, { target: { value: "task-2" } });
    await waitFor(() => expect(screen.getByText("乙任务的目标")).toBeTruthy());
    expect(getTask).toHaveBeenLastCalledWith("task-2");

    // 展开：列表列回来，整行选中与按钮语义不变。
    fireEvent.click(screen.getByRole("button", { name: "展开任务列表" }));
    expect(view.container.querySelector(".master-detail")?.className).not.toContain("master-detail--collapsed");
    expect(screen.getAllByRole("button", { name: "管理工作台" })).toHaveLength(2);
    expect(screen.queryByLabelText("快速切换任务")).toBeNull();
  });

  it("工作台顶部显示验收项概览胶囊：必需验收 M/K 已满足；读不到验收视图时只显示项数", async () => {
    const client = makeClient({
      acceptanceReview: vi.fn(async () =>
        review({
          review: {
            ...review().review,
            items: [
              { item_id: "item-1", revision: 1, required: true, satisfied: true, evidence_ids: ["ev-1"] },
              { item_id: "item-2", revision: 1, required: true, satisfied: false, evidence_ids: [] },
            ],
          },
        }),
      ),
      getTask: vi.fn(async () =>
        task({
          acceptance_items: [
            { item_id: "item-1", stable_key: "k1", text: "a", required: true, verification_method: "automated_test" },
            { item_id: "item-2", stable_key: "k2", text: "b", required: true, verification_method: "manual_test" },
            { item_id: "item-3", stable_key: "k3", text: "c", required: false, verification_method: "manual_test" },
          ],
        }),
      ),
    });
    const view = render(<TasksPage client={client} />);
    await openWorkbench();
    expect(await screen.findByText("必需验收 1/2 已满足")).toBeTruthy();
    view.unmount();

    // 验收视图读不到（抛错）：只显示必需项数，不猜结论。
    const failing = makeClient({
      acceptanceReview: vi.fn(async () => {
        throw new Error("验收视图不可用");
      }),
    });
    render(<TasksPage client={failing} />);
    const panel = await openWorkbench();
    expect(await within(panel).findByText("必需验收 1 项")).toBeTruthy();
  });

  it("工作台把 task / repositories / nodes 透传给验收面板，验收面板不再重复读取", async () => {
    const nodeView: NodeView = {
      id: "node-1",
      workspace_id: "ws-1",
      display_name: "本机节点",
      identity_state: "trusted",
      os: "linux",
      allowed_root: "/srv",
      revision: 1,
      created_at: 1,
      updated_at: 1,
      endpoints: [],
    };
    const getTask = vi.fn(async () => task());
    const listRepositories = vi.fn(async () => [
      { id: "repo-1", project_id: "proj-1", logical_key: "luwu-core", revision: 1, created_at: 1, updated_at: 1 },
    ]);
    const listNodes = vi.fn(async () => [nodeView]);
    const client = makeClient({ getTask, listRepositories, listNodes });
    render(<TasksPage client={client} />);
    await openWorkbench();
    await waitFor(() => expect(listNodes).toHaveBeenCalledTimes(1));
    const getTaskCalls = getTask.mock.calls.length;
    const repoCalls = listRepositories.mock.calls.length;
    const nodeCalls = listNodes.mock.calls.length;

    fireEvent.click(screen.getByRole("button", { name: /人工验收/ }));
    await screen.findByText("验收条件已满足");
    // AcceptancePanel 拿到 task / repositories / nodes 后不再自己去读它们。
    expect(getTask.mock.calls.length).toBe(getTaskCalls);
    expect(listRepositories.mock.calls.length).toBe(repoCalls);
    expect(listNodes.mock.calls.length).toBe(nodeCalls);
  });
});

describe("实时事件驱动工作台与修订横幅（#70）", () => {
  it("业务事件到达时静默刷新工作台；编辑中收到事件只出修订横幅、不覆盖草稿", async () => {
    const getTask = vi.fn(async () => task());
    const client = makeClient({ updateTask: vi.fn(async () => task()), getTask });
    const { sockets, bus, socketFactory } = eventBusHarness();
    render(
      <EventBusProvider client={bus} socketFactory={socketFactory} pollIntervalMs={60_000}>
        <TasksPage client={client} />
      </EventBusProvider>,
    );
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    await openWorkbench();
    await waitFor(() => expect(sockets).toHaveLength(1));
    await act(async () => {
      sockets[0]!.push({ type: "ready", cursor: 0 });
    });

    const before = getTask.mock.calls.length;
    await act(async () => {
      sockets[0]!.push({ type: "event", seq: 1, event: { seq: 1, kind: "assignment.updated" } });
      await flushEvents();
    });
    await waitFor(() => expect(getTask.mock.calls.length).toBeGreaterThan(before));

    // 打开「编辑任务」抽屉开始输入。
    fireEvent.click(screen.getByRole("button", { name: "编辑任务" }));
    const titleInput = screen.getByLabelText("任务标题") as HTMLInputElement;
    fireEvent.change(titleInput, { target: { value: "我改了一半的标题" } });
    expect(titleInput.value).toBe("我改了一半的标题");
    const whileEditing = getTask.mock.calls.length;

    await act(async () => {
      sockets[0]!.push({ type: "event", seq: 2, event: { seq: 2, kind: "task.updated" } });
      await flushEvents();
    });
    // 只亮横幅，不后台刷新、不覆盖草稿。
    await waitFor(() => expect(screen.getByText("服务端状态已更新 ·")).toBeTruthy());
    expect(getTask.mock.calls.length).toBe(whileEditing);
    expect((screen.getByLabelText("任务标题") as HTMLInputElement).value).toBe("我改了一半的标题");

    // 点击横幅上的按钮才刷新，并收起横幅。
    fireEvent.click(screen.getByRole("button", { name: "刷新最新状态" }));
    await waitFor(() => expect(getTask.mock.calls.length).toBeGreaterThan(whileEditing));
    await waitFor(() => expect(screen.queryByText("服务端状态已更新 ·")).toBeNull());
  });

  it("分工面板收到 run 事件时静默重读当前运行；编辑抽屉开着时只出横幅不覆盖", async () => {
    const getRun = vi.fn(async () => run);
    const client = makeClient({
      getRun,
      updateAssignment: vi.fn(async () => assignment()),
      getAssignment: vi.fn(async () =>
        assignment({
          runs: [
            {
              run_id: "run-1",
              attempt_no: 1,
              active: true,
              phase: "running",
              isolated: false,
              bot_slot_released: false,
              created_at: 1,
              updated_at: 1,
            },
          ],
        }),
      ),
    });
    const { sockets, bus, socketFactory } = eventBusHarness();
    render(
      <EventBusProvider client={bus} socketFactory={socketFactory} pollIntervalMs={60_000}>
        <TasksPage client={client} />
      </EventBusProvider>,
    );
    await openWorkbench();
    await screen.findByLabelText("分工 asg-1");
    await waitFor(() => expect(sockets).toHaveLength(1));
    await act(async () => {
      sockets[0]!.push({ type: "ready", cursor: 0 });
    });
    // 运行 ID 从历史尝试里自动带出后，run 事件会静默重读 getRun。
    const before = getRun.mock.calls.length;
    await act(async () => {
      sockets[0]!.push({ type: "event", seq: 1, event: { seq: 1, kind: "run.phase_changed" } });
      await flushEvents();
    });
    await waitFor(() => expect(getRun.mock.calls.length).toBeGreaterThan(before));

    // 打开编辑分工抽屉、改目标；此时再来 run 事件只亮横幅。
    fireEvent.click(within(screen.getByLabelText("分工 asg-1")).getByRole("button", { name: "编辑分工" }));
    const goal = screen.getByLabelText("编辑分工目标") as HTMLInputElement;
    fireEvent.change(goal, { target: { value: "我改了一半的分工目标" } });
    const whileEditing = getRun.mock.calls.length;
    await act(async () => {
      sockets[0]!.push({ type: "event", seq: 2, event: { seq: 2, kind: "run.phase_changed" } });
      await flushEvents();
    });
    await waitFor(() => expect(screen.getAllByText("服务端状态已更新 ·").length).toBeGreaterThan(0));
    expect(getRun.mock.calls.length).toBe(whileEditing);
    expect((screen.getByLabelText("编辑分工目标") as HTMLInputElement).value).toBe("我改了一半的分工目标");
  });
});

describe("可行动的阻塞项（#70）", () => {
  it("分工就绪阻塞给出就地修复按钮：节点观测、补绑或确认仓库、启用 Bot；未知码不给动作", async () => {
    const bot: BotView = {
      id: "bot-1",
      project_id: "proj-1",
      name: "实现 Bot",
      enabled: false,
      max_concurrency: 1,
      revision: 5,
      created_at: 1,
      updated_at: 1,
    };
    const nodeCheck = vi.fn(async () => ({}));
    const updateBot = vi.fn(async () => ({ ...bot, enabled: true, revision: 6 }));
    const updateAssignment = vi.fn(async () => assignment());
    const assignmentReadiness = vi.fn(async () => ({
      assignment_id: "asg-1",
      verdict: "blocked",
      ready: false,
      auto_dispatch: false,
      requires_user_ok: true,
      note: "就绪只用于提醒；启动必须由用户确认，服务不会自动派发",
      blockers: [
        { code: "NODE_IDENTITY_UNVERIFIED", message: "节点身份没有可信观测证据", details: { node_id: "node-1" } },
        { code: "BINDING_NOT_CONFIRMED", message: "绑定还没有经过人工确认" },
        { code: "BOT_DISABLED", message: "Bot 已停用", details: { bot_id: "bot-1" } },
        { code: "SOME_FUTURE_CODE", message: "未来才有的阻塞" },
      ],
      prerequisites: [],
      plan: preflight().plan,
    }));
    const client = makeClient({
      assignmentReadiness,
      nodeCheck,
      updateBot,
      updateAssignment,
      listBots: vi.fn(async () => [bot]),
    });
    render(<TasksPage client={client} />);
    await openWorkbench();
    const panel = await screen.findByLabelText("分工 asg-1");
    fireEvent.click(within(panel).getByRole("button", { name: "查看就绪" }));
    const blockers = await within(panel).findByLabelText("阻塞项");

    // 未知阻塞码不显示任何动作按钮。
    const unknown = within(blockers).getByText("SOME_FUTURE_CODE").closest("li") as HTMLElement;
    expect(within(unknown).queryByRole("button")).toBeNull();

    // 节点身份未确认 → 发起节点观测：probe 后重跑就绪。
    const nodeRow = within(blockers).getByText("NODE_IDENTITY_UNVERIFIED").closest("li") as HTMLElement;
    fireEvent.click(within(nodeRow).getByRole("button", { name: "发起节点观测" }));
    await waitFor(() => expect(nodeCheck).toHaveBeenCalledWith("node-1", { mode: "probe" }));
    await waitFor(() => expect(assignmentReadiness).toHaveBeenCalledTimes(2));

    // Bot 已停用 → 启用该 Bot（带修订），并带只影响未来派发的说明。
    const botRow = within(blockers).getByText("BOT_DISABLED").closest("li") as HTMLElement;
    expect(within(botRow).getByRole("button", { name: "启用该 Bot填写说明" })).toBeTruthy();
    fireEvent.click(within(botRow).getByRole("button", { name: "启用该 Bot" }));
    await waitFor(() => expect(updateBot).toHaveBeenCalledWith("bot-1", { enabled: true }, 5));

    // 绑定未确认 → 打开「编辑分工」抽屉补绑 / 确认仓库。
    const bindRow = within(blockers).getByText("BINDING_NOT_CONFIRMED").closest("li") as HTMLElement;
    fireEvent.click(within(bindRow).getByRole("button", { name: "补绑或确认仓库" }));
    expect(await screen.findByRole("dialog", { name: "编辑分工" })).toBeTruthy();
  });

  it("验收阻塞给出就地修复按钮：装配候选、登记证据、裁决冲突、去复核交付", async () => {
    const createCandidateSet = vi.fn();
    const createEvidence = vi.fn();
    const reviewEvidenceConflict = vi.fn();
    const baseReview = review();
    const blockedReview = review({
      review: {
        ...baseReview.review,
        acceptable: false,
        blockers: [
          { code: "MISSING_REPO_CANDIDATE", message: "缺少仓库候选" },
          { code: "MISSING_EVIDENCE", message: "缺少验收证据" },
          { code: "EVIDENCE_CONFLICT", message: "存在未决证据冲突" },
          { code: "ASSIGNMENT_DELIVERY_NOT_CONFIRMED", message: "必需分工尚未复核通过" },
        ],
      },
      open_conflicts: [
        { id: "conf-1", item_id: "item-1", item_revision: 1, scope_ref: "scope-1", state: "open", members: ["ev-1", "ev-2"] },
      ],
    });
    const client = makeClient({
      acceptanceReview: vi.fn(async () => blockedReview),
      createCandidateSet,
      createEvidence,
      reviewEvidenceConflict,
    });
    render(<TasksPage client={client} />);
    await openWorkbench();
    fireEvent.click(screen.getByRole("button", { name: /人工验收/ }));
    await screen.findByText("仍有阻塞，不能通过");

    const blockers = screen.getAllByLabelText("阻塞项").find((el) => within(el).queryByText("MISSING_REPO_CANDIDATE"));
    expect(blockers).toBeTruthy();
    const list = blockers as HTMLElement;

    // 缺候选集 → 装配抽屉。
    const candidateRow = within(list).getByText("MISSING_REPO_CANDIDATE").closest("li") as HTMLElement;
    fireEvent.click(within(candidateRow).getByRole("button", { name: "装配候选版本清单" }));
    const candidateDialog = await screen.findByRole("dialog", { name: "装配候选版本清单" });
    fireEvent.click(within(candidateDialog).getByRole("button", { name: "关闭抽屉" }));

    // 缺证据 → 登记证据抽屉。
    const evidenceRow = within(list).getByText("MISSING_EVIDENCE").closest("li") as HTMLElement;
    fireEvent.click(within(evidenceRow).getByRole("button", { name: "登记验收证据" }));
    const evidenceDialog = await screen.findByRole("dialog", { name: "登记验收证据" });
    fireEvent.click(within(evidenceDialog).getByRole("button", { name: "关闭抽屉" }));

    // 未决冲突 → 聚焦到冲突区（第一个可操作控件是「裁决冲突」）。
    const conflictRow = within(list).getByText("EVIDENCE_CONFLICT").closest("li") as HTMLElement;
    fireEvent.click(within(conflictRow).getByRole("button", { name: "去裁决冲突" }));
    expect(document.activeElement?.textContent).toContain("裁决冲突");

    // 必需分工未复核 → 切回分工推进页签。
    const reviewRow = within(list).getByText("ASSIGNMENT_DELIVERY_NOT_CONFIRMED").closest("li") as HTMLElement;
    fireEvent.click(within(reviewRow).getByRole("button", { name: "去复核交付" }));
    expect(await screen.findByLabelText("分工 asg-1")).toBeTruthy();
    expect(screen.queryByLabelText("验收")).toBeNull();
  });
});

describe("盲审修复（二）#72：脏表单守卫、文案与可访问名称", () => {
  it("新建任务抽屉：输入后 Escape / 点遮罩先弹确认条，继续编辑保留输入，放弃后关闭并复位", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "新建任务" }));
    let drawer = await screen.findByRole("dialog", { name: "新建任务" });
    fireEvent.change(within(drawer).getByLabelText("任务标题"), { target: { value: "写了一半" } });
    fireEvent.keyDown(document, { key: "Escape" });
    // 有未保存输入：不直接关闭，先渲染「表单有未保存的改动」确认条。
    expect(screen.getByRole("dialog", { name: "新建任务" })).toBeTruthy();
    expect(within(drawer).getByRole("alert").textContent).toContain("表单有未保存的改动");
    expect(within(drawer).getByRole("button", { name: "放弃更改并关闭" }).className).toContain(
      "button--danger",
    );

    // 继续编辑：留在抽屉里，已键入内容原样保留。
    fireEvent.click(within(drawer).getByRole("button", { name: "继续编辑" }));
    expect((within(drawer).getByLabelText("任务标题") as HTMLInputElement).value).toBe("写了一半");

    // 点遮罩：同样先弹确认条，不丢输入。
    const backdrop = drawer.parentElement as HTMLElement;
    fireEvent.mouseDown(backdrop);
    expect(within(drawer).getByRole("alert").textContent).toContain("表单有未保存的改动");

    fireEvent.click(within(drawer).getByRole("button", { name: "放弃更改并关闭" }));
    expect(screen.queryByRole("dialog", { name: "新建任务" })).toBeNull();
    expect(client.createTask).not.toHaveBeenCalled();

    // 放弃后复位：重新打开是空表单；不脏时 Escape 直接关闭。
    fireEvent.click(screen.getByRole("button", { name: "新建任务" }));
    drawer = await screen.findByRole("dialog", { name: "新建任务" });
    expect((within(drawer).getByLabelText("任务标题") as HTMLInputElement).value).toBe("");
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "新建任务" })).toBeNull();
  });

  it("创建分工抽屉：label 与可访问名称一致（label in name），输入后 Escape 先确认，放弃后草稿复位", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    const panel = await openWorkbench();

    fireEvent.click(within(panel).getByRole("button", { name: "新建分工" }));
    const drawer = await screen.findByRole("dialog", { name: "创建分工" });
    // 可访问名称直接来自可见标签：不再被「分工的绑定 / 分工目标 / 期望交付」覆盖。
    expect((within(drawer).getByLabelText("绑定（可选）") as HTMLSelectElement).value).toBe("");
    expect(within(drawer).getByLabelText("这条分工要做什么")).toBeTruthy();
    expect(within(drawer).getByLabelText("期望交付（可选）")).toBeTruthy();
    expect(within(drawer).queryByLabelText("分工的绑定")).toBeNull();
    expect(within(drawer).queryByLabelText("分工目标")).toBeNull();
    expect(within(drawer).queryByLabelText("期望交付")).toBeNull();

    fireEvent.change(within(drawer).getByLabelText("这条分工要做什么"), { target: { value: "补上验收面板" } });
    fireEvent.keyDown(document, { key: "Escape" });
    expect(within(drawer).getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(within(drawer).getByRole("button", { name: "放弃更改并关闭" }));
    expect(screen.queryByRole("dialog", { name: "创建分工" })).toBeNull();
    expect(client.createAssignment).not.toHaveBeenCalled();

    fireEvent.click(within(panel).getByRole("button", { name: "新建分工" }));
    const again = await screen.findByRole("dialog", { name: "创建分工" });
    expect((within(again).getByLabelText("这条分工要做什么") as HTMLInputElement).value).toBe("");
  });

  it("编辑任务抽屉：验证方式显示中文文案，改动后 Escape 先确认，放弃后关闭", async () => {
    const updateTask = vi.fn(async () => task({ revision: 4 }));
    const client = makeClient({ updateTask });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    const panel = await openWorkbench();

    fireEvent.click(within(panel).getByRole("button", { name: "编辑任务" }));
    let drawer = await screen.findByRole("dialog", { name: "编辑任务" });
    const method = within(drawer).getByLabelText("验收项 1 验证方式") as HTMLSelectElement;
    expect(method.value).toBe("automated_test");
    expect(Array.from(method.options).map((option) => option.textContent)).toEqual([
      "自动化测试",
      "人工测试",
      "人工评审",
      "混合验证",
    ]);
    expect(within(drawer).queryByText("automated_test")).toBeNull();

    // 没改动就不脏：Escape 直接关闭，不弹确认条。
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "编辑任务" })).toBeNull();

    fireEvent.click(within(panel).getByRole("button", { name: "编辑任务" }));
    drawer = await screen.findByRole("dialog", { name: "编辑任务" });
    fireEvent.change(within(drawer).getByLabelText("任务标题"), { target: { value: "改了一半的标题" } });
    fireEvent.keyDown(document, { key: "Escape" });
    expect(within(drawer).getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(within(drawer).getByRole("button", { name: "放弃更改并关闭" }));
    expect(screen.queryByRole("dialog", { name: "编辑任务" })).toBeNull();
    expect(client.updateTask).not.toHaveBeenCalled();

    // 放弃后复位：重新打开仍是任务原始标题。
    fireEvent.click(within(panel).getByRole("button", { name: "编辑任务" }));
    drawer = await screen.findByRole("dialog", { name: "编辑任务" });
    expect((within(drawer).getByLabelText("任务标题") as HTMLInputElement).value).toBe(
      "把派发做成人工确认",
    );
  });

  it("编辑分工抽屉：改动后 Escape 先弹确认条，放弃后复位", async () => {
    const updateAssignment = vi.fn(async () => assignment());
    const client = makeClient({ updateAssignment });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    await openWorkbench();

    const assignmentPanel = await screen.findByLabelText("分工 asg-1");
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "编辑分工" }));
    const drawer = await screen.findByRole("dialog", { name: "编辑分工" });
    fireEvent.change(within(drawer).getByLabelText("编辑分工目标"), { target: { value: "改了一半" } });
    fireEvent.keyDown(document, { key: "Escape" });
    expect(within(drawer).getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(within(drawer).getByRole("button", { name: "放弃更改并关闭" }));
    expect(screen.queryByRole("dialog", { name: "编辑分工" })).toBeNull();
    expect(client.updateAssignment).not.toHaveBeenCalled();
  });

  it("工作台面板与结果块用 role=region 承载 aria-label，而不是裸 div（P2-06）", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    const panel = await openWorkbench();
    expect(panel.getAttribute("role")).toBe("region");
    expect(screen.getByRole("region", { name: "任务 把派发做成人工确认" })).toBe(panel);
    const assignment = await screen.findByLabelText("分工 asg-1");
    expect(assignment.getAttribute("role")).toBe("region");
  });
});

describe("盲审修复（二）#72：任务列表空态文案", () => {
  it("态势筛选筛空后提示「没有符合当前筛选的任务」", async () => {
    const client = makeClient({
      listTasks: vi.fn(async () => [task({ id: "task-1", title: "没有阻塞的任务", active_run_count: 0 })]),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("没有阻塞的任务")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "执行中" }));
    expect(screen.getByText("没有符合当前筛选的任务。")).toBeTruthy();
  });
});

describe("任务归档与分工移除闭环（#83）", () => {
  it("「全部」视图默认收起已归档任务，状态筛选选「已归档」即可查看", async () => {
    const client = makeClient({
      listTasks: vi.fn(async () => [
        task(),
        task({ id: "task-2", title: "已经归档的任务", state: "archived" }),
      ]),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());

    expect(screen.queryByText("已经归档的任务")).toBeNull();
    expect(screen.getByText(/另有 1 个已归档任务已收起/)).toBeTruthy();

    fireEvent.change(screen.getByLabelText("任务状态筛选"), { target: { value: "archived" } });
    await waitFor(() => expect(screen.getByText("已经归档的任务")).toBeTruthy());
    expect(screen.queryByText("把派发做成人工确认")).toBeNull();
    expect(screen.queryByText(/另有 1 个已归档任务已收起/)).toBeNull();
  });

  it("工作台风险操作区可归档任务：要二次确认，带修订调 archiveTask", async () => {
    const archiveTask = vi.fn(async () => task({ state: "archived", revision: 4 }));
    const getTask = vi.fn(async () => task());
    const client = makeClient({ archiveTask, getTask });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    const panel = await openWorkbench();

    fireEvent.click(within(panel).getByRole("button", { name: "任务风险操作（取消任务）" }));
    fireEvent.click(within(panel).getByRole("button", { name: "归档任务" }));
    const dialog = screen.getByRole("dialog", { name: "归档任务" });
    expect(dialog.textContent).toContain("从任务列表的「全部」视图收起");

    // 先取消：不发请求。
    fireEvent.click(within(dialog).getByRole("button", { name: "先不归档" }));
    expect(archiveTask).not.toHaveBeenCalled();

    fireEvent.click(within(panel).getByRole("button", { name: "归档任务" }));
    fireEvent.click(
      within(screen.getByRole("dialog", { name: "归档任务" })).getByRole("button", { name: "确认归档" }),
    );
    await waitFor(() => expect(archiveTask).toHaveBeenCalledWith("task-1", 3));
    await waitFor(() => expect(getTask.mock.calls.length).toBeGreaterThanOrEqual(2));
  });

  it("还有活跃执行的任务不提供「归档任务」入口", async () => {
    const client = makeClient({
      getTask: vi.fn(async () => task({ active_run_count: 2 })),
      archiveTask: vi.fn(async () => task()),
    });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    const panel = await openWorkbench();
    fireEvent.click(within(panel).getByRole("button", { name: "任务风险操作（取消任务）" }));

    expect(within(panel).queryByRole("button", { name: "归档任务" })).toBeNull();
    expect(within(panel).getByText(/任务还有活跃执行/)).toBeTruthy();
  });

  it("已归档任务在工作台醒目展示「恢复任务（取消归档）」，点击调 restoreTask 并刷新", async () => {
    const restoreTask = vi.fn(async () => task({ state: "draft", revision: 8 }));
    const getTask = vi.fn(async () => task({ state: "archived", revision: 7 }));
    const client = makeClient({ getTask, restoreTask });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    const panel = await openWorkbench();

    const restore = await within(panel).findByRole("button", { name: "恢复任务（取消归档）" });
    fireEvent.click(restore);
    await waitFor(() => expect(restoreTask).toHaveBeenCalledWith("task-1", 7));
    await waitFor(() => expect(getTask.mock.calls.length).toBeGreaterThanOrEqual(2));
  });

  it("分工可「移除分工」：二次确认后带修订调 retireAssignment 并刷新工作台", async () => {
    const retireAssignment = vi.fn(async () => ({ retired: true, assignment_id: "asg-1" }));
    const getAssignment = vi.fn(async () => assignment({ runs: [] }));
    const getTask = vi.fn(async () => task());
    const client = makeClient({ retireAssignment, getAssignment, getTask });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    const panel = await openWorkbench();
    const region = await within(panel).findByRole("region", { name: "分工 asg-1" });

    const remove = await within(region).findByRole("button", { name: "移除分工" });
    fireEvent.click(remove);
    const dialog = screen.getByRole("dialog", { name: "移除分工" });
    expect(dialog.textContent).toContain("历史执行记录保留可查");
    fireEvent.click(within(dialog).getByRole("button", { name: "确认移除" }));
    await waitFor(() => expect(retireAssignment).toHaveBeenCalledWith("asg-1", 2));
    await waitFor(() => expect(getTask.mock.calls.length).toBeGreaterThanOrEqual(2));
  });

  it("分工有活跃运行或任务已归档时不提供「移除分工」入口", async () => {
    const activeRuns = [
      {
        run_id: "run-1",
        attempt_no: 1,
        active: true,
        phase: "running",
        isolated: false,
        bot_slot_released: false,
        created_at: 1,
        updated_at: 1,
      },
    ];
    const retireAssignment = vi.fn(async () => ({ retired: true, assignment_id: "asg-1" }));
    const activeClient = makeClient({
      retireAssignment,
      getAssignment: vi.fn(async () => assignment({ runs: activeRuns })),
    });
    const first = render(<TasksPage client={activeClient} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    let panel = await openWorkbench();
    let region = await within(panel).findByRole("region", { name: "分工 asg-1" });
    await within(region).findByText("实现工作台");
    expect(within(region).queryByRole("button", { name: "移除分工" })).toBeNull();
    first.unmount();

    // 已归档任务同样不给移除分工入口（要在「已归档」筛选里才看得到它）。
    const archivedClient = makeClient({
      retireAssignment,
      listTasks: vi.fn(async () => [task({ state: "archived" })]),
      getTask: vi.fn(async () => task({ state: "archived" })),
      getAssignment: vi.fn(async () => assignment({ runs: [] })),
    });
    render(<TasksPage client={archivedClient} />);
    // 「全部」视图里已归档任务被收起，先切到「已归档」筛选。
    await waitFor(() => expect(screen.getByText(/另有 1 个已归档任务已收起/)).toBeTruthy());
    fireEvent.change(screen.getByLabelText("任务状态筛选"), { target: { value: "archived" } });
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    panel = await openWorkbench();
    region = await within(panel).findByRole("region", { name: "分工 asg-1" });
    await within(region).findByText("实现工作台");
    expect(within(region).queryByRole("button", { name: "移除分工" })).toBeNull();
  });
});
