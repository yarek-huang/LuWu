import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type {
  AcceptanceReviewView,
  AssignmentView,
  FactView,
  FactsView,
  LuWuClient,
  PreflightView,
  ProjectView,
  RunView,
  TaskView,
  TerminalSessionView,
} from "../../api/client";
import { TaskDetailPage } from "./TaskDetailPage";
import { TasksPage } from "./TasksPage";

// xterm 需要 canvas 与布局，jsdom 里没有：与 pages.test.tsx / link.test.tsx 一样用替身。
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
  it("按项目列任务，新建任务在抽屉里创建并把验收项一起发出去", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);

    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    expect(within(screen.getByRole("list")).getByText("草稿")).toBeTruthy();
    expect(screen.getByText("修订 3")).toBeTruthy();
    // 首屏不再常驻大表单：新建任务收进抽屉。
    expect(screen.queryByLabelText("任务标题")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "新建任务" }));
    const drawer = await screen.findByRole("dialog", { name: "新建任务" });
    fireEvent.change(within(drawer).getByLabelText("任务标题"), { target: { value: "新任务" } });
    fireEvent.change(within(drawer).getByLabelText("任务目标"), { target: { value: "先预检再派发" } });
    fireEvent.change(within(drawer).getByLabelText("验收项 1 描述"), { target: { value: "预检不过不许派发" } });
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
    // 创建成功后抽屉自动关闭，并自动选中新建的任务。
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "新建任务" })).toBeNull());
    await waitFor(() => expect(client.getTask).toHaveBeenCalledWith("task-2"));
  });

  it("项目没有任务时给空态与新建任务快捷按钮", async () => {
    const client = makeClient({ listTasks: vi.fn(async () => []) });
    render(<TasksPage client={client} />);

    await waitFor(() => expect(screen.getByText("这个项目还没有任务")).toBeTruthy());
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
    fireEvent.change(within(drawer).getByLabelText("分工目标"), { target: { value: "补上验收面板" } });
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
    expect(within(assignmentPanel).queryByLabelText("交付的逻辑仓库")).toBeNull();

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
    fireEvent.change(within(assignmentPanel).getByLabelText("交付的逻辑仓库"), { target: { value: "repo-1" } });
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
});
