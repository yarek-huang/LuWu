// #106 发起第一单任务：一个对话框、一次确认、自动跑起来。
//
// 这一组用例守的是新版任务页的主流程：
//   任务页只有「+ 新建任务」主入口（没有「快速运行」）；
//   选中任务自动检查 → 待确认只给一张人话确认卡与「确认，开始运行」；
//   确认后自动 dispatch + 投递首条指令 → 运行中（终端日志 + 停止）；
//   运行结束 → 待验收（验收通过 → 已完成；打回 → 待确认，再确认走既有 retry 接口）；
//   阻断给人话原因 + 一键修复；主流程不出现「分工」概念，多分工只留钩子。
// 全部用替身 client，不依赖真实后端；状态变化都来自替身服务端的公开事实。

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type {
  AcceptanceReviewView,
  AssignmentView,
  BindingView,
  BlockerView,
  BotView,
  LuWuClient,
  NodeView,
  PreflightView,
  ProjectView,
  RepositoryView,
  RunView,
  TaskView,
} from "../../api/client";
import { TasksPage } from "./TasksPage";

const project: ProjectView = {
  id: "proj-1",
  workspace_id: "ws-1",
  owner_actor_id: "act-1",
  name: "控制面",
  revision: 4,
  created_at: 1,
  updated_at: 1,
};

const bot = {
  id: "bot-1",
  project_id: "proj-1",
  name: "通用开发",
  enabled: true,
  max_concurrency: 1,
  revision: 2,
  current_version: {
    id: "bv-1",
    bot_id: "bot-1",
    number: 1,
    config: { tool: { name: "pi", mode: "interactive" } },
  },
  created_at: 1,
  updated_at: 1,
} as unknown as BotView;

const binding: BindingView = {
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
};

const repository: RepositoryView = {
  id: "repo-1",
  project_id: "proj-1",
  logical_key: "luwu-core",
  revision: 1,
  created_at: 1,
  updated_at: 1,
};

const node: NodeView = {
  id: "node-1",
  workspace_id: "ws-1",
  display_name: "little-nas",
  identity_state: "trusted",
  os: "linux",
  allowed_root: "/srv",
  revision: 1,
  created_at: 1,
  updated_at: 1,
  endpoints: [],
};

const TITLE = "给登录页加上记住我";
const GOAL = "勾选「记住我」后 7 天内免登录；不勾选保持原行为。";

const makeTask = (over: Partial<TaskView> = {}): TaskView => ({
  id: "task-1",
  project_id: "proj-1",
  title: TITLE,
  goal: GOAL,
  state: "draft",
  revision: 3,
  acceptance_items: [
    {
      item_id: "item-1",
      stable_key: "item-1",
      text: "项目自带测试全部通过",
      required: true,
      verification_method: "automated_test",
      revision: 1,
    },
  ],
  assignments: [
    {
      id: "asg-1",
      bot_id: "bot-1",
      required: true,
      goal: GOAL,
      binding_id: "bind-1",
      review_state: "none",
      revision: 2,
    },
  ],
  ...over,
});

const makeAssignment = (over: Partial<AssignmentView> = {}): AssignmentView => ({
  id: "asg-1",
  task_id: "task-1",
  project_id: "proj-1",
  bot_id: "bot-1",
  binding_id: "bind-1",
  required: true,
  goal: GOAL,
  expected_delivery: "",
  revision: 2,
  review_state: "none",
  prerequisites: [],
  runs: [],
  deliveries: [],
  created_at: 1,
  updated_at: 1,
  ...over,
});

const makeRun = (over: Partial<RunView> = {}): RunView => ({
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
  worktree: { branch: "luwu/task-1", canonical_path: "/srv/luwu/worktrees/task-1", state: "ready" },
  first_instruction: { claimed: true, sent_at: 10, state: "sent" },
  stop_intents: [],
  declared_resources: [],
  ...over,
});

const makePreflight = (): PreflightView => ({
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
    node: {
      node_id: "node-1",
      display_name: "little-nas",
      os: "linux",
      allowed_root: "/srv",
      identity_state: "trusted",
      identity_trusted: true,
    },
    binding: {
      binding_id: "bind-1",
      repo_id: "repo-1",
      logical_key: "luwu-core",
      canonical_path: "/srv/luwu/core",
      state: "confirmed",
      inside_allowed_root: true,
    },
    bot: { bot_id: "bot-1", name: "通用开发", version_id: "bv-1", version_number: 1, role: "通用开发工程师", enabled: true },
    baseline: { algorithm: "sha1", oid: "0".repeat(40) },
    blockers: [],
    warnings: [],
    verdict: "ready",
  },
});

const makeReview = (over: Partial<AcceptanceReviewView> = {}): AcceptanceReviewView => ({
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

type Store = {
  task: TaskView;
  assignment: AssignmentView;
  run: RunView | null;
  readinessReady: boolean;
  readinessBlockers: BlockerView[];
  preflight: PreflightView;
  review: AcceptanceReviewView | null;
};

function makeStore(over: Partial<Store> = {}): Store {
  return {
    task: makeTask(),
    assignment: makeAssignment(),
    run: null,
    readinessReady: true,
    readinessBlockers: [],
    preflight: makePreflight(),
    review: makeReview(),
    ...over,
  };
}

/** makeFlowClient 是一个最小的替身服务端：状态都落在 store 上，写动作改变 store。 */
function makeFlowClient(store: Store, overrides: Partial<Record<string, unknown>> = {}) {
  let preflightSeq = 0;
  let runSeq = 1;
  const runActive = (runId: string, attemptNo: number) =>
    makeRun({ run_id: runId, attempt_no: attemptNo, active: true, phase: "reserved", revision: 4 });
  const client = {
    listProjects: vi.fn(async () => ({ projects: [project], workspaceId: "ws-1" })),
    listTasks: vi.fn(async () => [store.task]),
    getTask: vi.fn(async () => store.task),
    listBots: vi.fn(async () => [bot]),
    listBindings: vi.fn(async () => [binding]),
    listRepositories: vi.fn(async () => [repository]),
    listNodes: vi.fn(async () => [node]),
    getAssignment: vi.fn(async () => store.assignment),
    assignmentReadiness: vi.fn(async () => ({
      assignment_id: "asg-1",
      verdict: store.readinessReady ? "ready" : "blocked",
      ready: store.readinessReady,
      auto_dispatch: false,
      requires_user_ok: true,
      note: "就绪只用于提醒；启动必须由用户确认，服务不会自动派发",
      blockers: store.readinessBlockers,
      prerequisites: [],
      plan: store.preflight.plan,
    })),
    createPreflight: vi.fn(async () => {
      preflightSeq += 1;
      const created = { ...store.preflight, preflight_id: `pf-${preflightSeq}`, plan_digest: `digest-${preflightSeq}` };
      store.preflight = created;
      return created;
    }),
    dispatch: vi.fn(async () => {
      runSeq += 1;
      const created = runActive(`run-${runSeq}`, 1);
      store.run = created;
      store.assignment = {
        ...store.assignment,
        runs: [{ run_id: created.run_id, attempt_no: 1, active: true, phase: "reserved", isolated: false, bot_slot_released: false, created_at: 1, updated_at: 1 }],
      };
      return {
        run_id: created.run_id,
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
      };
    }),
    retryAssignment: vi.fn(async () => {
      const created = runActive(`run-${runSeq + 1}`, 2);
      runSeq += 1;
      store.run = created;
      store.assignment = {
        ...store.assignment,
        runs: [
          ...(store.assignment.runs ?? []),
          { run_id: created.run_id, attempt_no: 2, active: true, phase: "reserved", isolated: false, bot_slot_released: false, created_at: 2, updated_at: 2 },
        ],
      };
      return {
        run_id: created.run_id,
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
      };
    }),
    deliverFirstInstruction: vi.fn(async (runId: string) => ({
      ...(store.run ? { run: store.run } : {}),
      delivery: { run_id: runId, claimed: true, sent: true, verdict: "ready", reasons: [] },
    })),
    getRun: vi.fn(async () => store.run),
    stopRun: vi.fn(async (runId: string) => ({
      run_id: runId,
      stop_intent_id: "stop-1",
      action: "terminate",
      state: "confirmed",
      released: true,
    })),
    acceptanceReview: vi.fn(async () => store.review),
    decideAcceptance: vi.fn(async (taskId: string, input: { decision: "pass" | "reject"; reason: string }) => {
      const nextState = input.decision === "pass" ? "accepted" : "rejected";
      store.task = { ...store.task, state: nextState, revision: store.task.revision + 1 };
      return {
        acceptance: {
          task_id: taskId,
          task_revision: store.task.revision,
          reason: input.reason,
          snapshot_id: "snap-acc-1",
          accepted_by: "act-1",
          accepted_at: 1,
        },
        taskState: nextState,
      };
    }),
    nodeCheck: vi.fn(async () => ({})),
    updateBot: vi.fn(async () => bot),
    createTask: vi.fn(
      async (
        _projectId: string,
        input: { title: string; goal: string; acceptance_items: { text: string }[] },
      ) => {
        const created = makeTask({
          id: "task-new",
          title: input.title,
          goal: input.goal,
          revision: 1,
          assignments: [],
          acceptance_items: [
            {
              item_id: "item-1",
              stable_key: "item-1",
              text: input.acceptance_items[0]?.text ?? "",
              required: true,
              verification_method: "automated_test",
              revision: 1,
            },
          ],
        });
        store.task = created;
        return created;
      },
    ),
    createAssignment: vi.fn(
      async (
        taskId: string,
        input: { bot_id: string; binding_id?: string; goal: string; required: boolean },
      ) => {
        const created = makeAssignment({
          id: "asg-1",
          task_id: taskId,
          bot_id: input.bot_id,
          binding_id: input.binding_id ?? null,
          goal: input.goal,
          revision: 1,
        });
        store.assignment = created;
        store.task = {
          ...store.task,
          assignments: [
            {
              id: created.id,
              bot_id: created.bot_id,
              required: true,
              goal: created.goal,
              binding_id: created.binding_id,
              review_state: "none",
              revision: 1,
            },
          ],
        };
        return created;
      },
    ),
    ...overrides,
  } as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
  return { client };
}

/** openFlow 点左侧任务行打开一屏式流程（默认视图）。 */
async function openFlow(): Promise<HTMLElement> {
  fireEvent.click(await screen.findByText(TITLE));
  return screen.findByLabelText(`任务 ${TITLE}`);
}

describe("#106 发起第一单任务", () => {
  it("任务页只有一个「+ 新建任务」主入口：没有「快速运行」按钮", async () => {
    const store = makeStore();
    const { client } = makeFlowClient(store);
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText(TITLE)).toBeTruthy());

    expect(screen.getByRole("button", { name: "新建任务" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "快速运行" })).toBeNull();
  });

  it("从「新建任务」一路走：填四件事 → 自动建默认执行安排并检查 → 不用再点就进入「待确认」", async () => {
    const store = makeStore({ task: makeTask({ assignments: [] }) });
    const { client } = makeFlowClient(store);
    render(<TasksPage client={client} />);
    await waitFor(() => expect(client.listTasks).toHaveBeenCalled());

    fireEvent.click(screen.getByRole("button", { name: "新建任务" }));
    const drawer = await screen.findByRole("dialog", { name: "新建任务" });
    fireEvent.change(within(drawer).getByLabelText("任务标题"), { target: { value: "给登录页加上记住我" } });
    fireEvent.change(within(drawer).getByLabelText("要做什么"), { target: { value: GOAL } });
    // 在哪执行自动带出，不用手填；Agent 预设默认选已启用的那个。
    await waitFor(() =>
      expect(within(drawer).getByText(/luwu-core → little-nas · \/srv\/luwu\/core/)).toBeTruthy(),
    );
    expect((within(drawer).getByLabelText("Agent 预设") as HTMLSelectElement).value).toBe("bot-1");
    fireEvent.click(within(drawer).getByRole("button", { name: "创建任务" }));

    // 任务带一条默认自动生成的必需验收标准。
    await waitFor(() =>
      expect(client.createTask).toHaveBeenCalledWith("proj-1", {
        title: "给登录页加上记住我",
        goal: GOAL,
        acceptance_items: [
          {
            stable_key: "item-1",
            text: "项目自带测试全部通过",
            required: true,
            verification_method: "automated_test",
          },
        ],
      }),
    );
    // 自动建一条默认执行安排。
    await waitFor(() =>
      expect(client.createAssignment).toHaveBeenCalledWith("task-new", {
        bot_id: "bot-1",
        required: true,
        goal: GOAL,
        binding_id: "bind-1",
      }),
    );

    // 抽屉自动关闭、新任务自动选中；不用再点任何一步就自动检查并进入「待确认」。
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "新建任务" })).toBeNull());
    const flow = await screen.findByLabelText(`任务 给登录页加上记住我`);
    await waitFor(() => expect(within(flow).getByText("待确认")).toBeTruthy());
    expect(client.createPreflight).toHaveBeenCalledWith("asg-1", {}, 1);
    expect(within(flow).getByRole("button", { name: "确认，开始运行" })).toBeTruthy();
  });

  it("选中任务自动做就绪检查与预检，直接进入「待确认」：只有人话确认卡与「确认，开始运行」", async () => {
    const store = makeStore();
    const { client } = makeFlowClient(store);
    render(<TasksPage client={client} />);
    const flow = await openFlow();

    // 不需要用户逐格点击：就绪检查与预检自动发生。
    await waitFor(() => expect(client.assignmentReadiness).toHaveBeenCalledWith("asg-1"));
    await waitFor(() => expect(client.createPreflight).toHaveBeenCalledWith("asg-1", {}, 2));

    // 只展示一张人话确认卡。
    const card = await within(flow).findByLabelText("确认执行");
    expect(within(card).getByText(/完成后会停下来等你验收/).textContent).toBe(
      "将在 little-nas 的 /srv/luwu/core 目录，用「通用开发」执行。完成后会停下来等你验收。",
    );
    // 唯一主按钮。
    const buttons = within(card).getAllByRole("button");
    expect(buttons.map((button) => button.textContent)).toEqual(["确认，开始运行"]);
    expect(within(flow).getByText("待确认")).toBeTruthy();

    // 不展示工程字段：预检 ID / 计划摘要 / 基线 / 预检变化 / 四阶段步进器。
    expect(flow.textContent).not.toContain("pf-1");
    expect(flow.textContent).not.toContain("digest-1");
    expect(flow.textContent).not.toContain("预检 ID");
    expect(flow.textContent).not.toContain("计划摘要");
    expect(flow.textContent).not.toContain("基线");
    expect(flow.textContent).not.toContain("预检变化");
    expect(within(flow).queryByRole("button", { name: "就绪与预检" })).toBeNull();
  });

  it("点「确认，开始运行」自动派发并投递首条指令 → 运行中：终端日志与停止按钮", async () => {
    const store = makeStore();
    const { client } = makeFlowClient(store);
    render(<TasksPage client={client} />);
    const flow = await openFlow();

    fireEvent.click(await within(flow).findByRole("button", { name: "确认，开始运行" }));

    await waitFor(() =>
      expect(client.dispatch).toHaveBeenCalledWith(
        "asg-1",
        { preflight_id: "pf-1", plan_digest: "digest-1", confirmed: true },
        2,
      ),
    );
    await waitFor(() => expect(client.deliverFirstInstruction).toHaveBeenCalledWith("run-2"));

    // 状态「运行中」，可见终端日志与停止按钮。
    await waitFor(() => expect(within(flow).getByText("运行中")).toBeTruthy());
    const log = await within(flow).findByLabelText("终端日志");
    expect(log.textContent).toContain("[luwu] 首条指令已投递，交给「通用开发」");
    const stop = within(flow).getByRole("button", { name: "停止" });

    fireEvent.click(stop);
    await waitFor(() =>
      expect(client.stopRun).toHaveBeenCalledWith("run-2", {
        action: "terminate",
        reason: "在运行中点了停止",
        revision: 4,
      }),
    );
    // 停止回执如实显示（是否已释放以服务端为准）。
    expect(await within(flow).findByText("已停止运行。")).toBeTruthy();
  });

  it("运行结束进入「待验收」：验收通过带验收令牌 → 已完成", async () => {
    const ended = makeRun({ active: false, phase: "ended" });
    const store = makeStore({
      run: ended,
      assignment: makeAssignment({
        runs: [
          { run_id: "run-1", attempt_no: 1, active: false, phase: "ended", isolated: false, bot_slot_released: false, created_at: 1, updated_at: 1 },
        ],
      }),
    });
    const { client } = makeFlowClient(store);
    render(<TasksPage client={client} />);
    const flow = await openFlow();

    await waitFor(() => expect(within(flow).getByText("待验收")).toBeTruthy());
    // 显示验收标准。
    const criteria = within(flow).getByLabelText("验收标准");
    expect(within(criteria).getByText("项目自带测试全部通过")).toBeTruthy();
    expect(within(flow).getByRole("button", { name: "打回" })).toBeTruthy();

    fireEvent.click(within(flow).getByRole("button", { name: "验收通过" }));
    await waitFor(() =>
      expect(client.decideAcceptance).toHaveBeenCalledWith(
        "task-1",
        { decision: "pass", reason: "验收通过", review_token: "tok-1" },
        3,
      ),
    );
    await waitFor(() => expect(within(flow).getByText("已完成")).toBeTruthy());
    expect(within(flow).getByText("✓ 已完成，验收通过")).toBeTruthy();
  });

  it("待验收点「打回」→ 回到「待确认」；再确认走既有 retry 接口，不重发 dispatch", async () => {
    const ended = makeRun({ active: false, phase: "ended" });
    const store = makeStore({
      run: ended,
      assignment: makeAssignment({
        runs: [
          { run_id: "run-1", attempt_no: 1, active: false, phase: "ended", isolated: false, bot_slot_released: false, created_at: 1, updated_at: 1 },
        ],
      }),
    });
    const { client } = makeFlowClient(store);
    render(<TasksPage client={client} />);
    const flow = await openFlow();

    fireEvent.click(await within(flow).findByRole("button", { name: "打回" }));
    await waitFor(() =>
      expect(client.decideAcceptance).toHaveBeenCalledWith(
        "task-1",
        { decision: "reject", reason: "验收未通过：请按验收标准再改一轮" },
        3,
      ),
    );

    // 打回后回到「待确认」：自动重新检查、生成新的预检凭据，再给一次确认卡。
    await waitFor(() => expect(within(flow).getByText("待确认")).toBeTruthy());
    await waitFor(() => expect(client.createPreflight).toHaveBeenCalledTimes(1));
    const confirm = await within(flow).findByRole("button", { name: "确认，开始运行" });

    fireEvent.click(confirm);
    await waitFor(() =>
      expect(client.retryAssignment).toHaveBeenCalledWith(
        "asg-1",
        { old_run_id: "run-1", preflight_id: "pf-1", plan_digest: "digest-1", confirmed: true },
        2,
      ),
    );
    expect(client.dispatch).not.toHaveBeenCalled();
    await waitFor(() => expect(client.deliverFirstInstruction).toHaveBeenCalled());
    await waitFor(() => expect(within(flow).getByText("运行中")).toBeTruthy());
  });

  it("阻断时给人话原因与一键修复：节点观测、启用 Agent 预设，修好后自动重查进入待确认", async () => {
    const nodeBlocker: BlockerView = {
      code: "NODE_IDENTITY_UNVERIFIED",
      message: "节点身份未确认",
      details: { node_id: "node-1" },
    };
    const botBlocker: BlockerView = { code: "BOT_DISABLED", message: "Bot 已停用", details: { bot_id: "bot-1" } };
    const store = makeStore({ readinessReady: false, readinessBlockers: [nodeBlocker, botBlocker] });
    const { client } = makeFlowClient(store, {
      nodeCheck: vi.fn(async () => {
        // 节点观测之后身份问题消失，只剩 Bot 停用。
        store.readinessBlockers = [botBlocker];
        return {};
      }),
      updateBot: vi.fn(async () => {
        store.readinessBlockers = [];
        store.readinessReady = true;
        return bot;
      }),
    });

    render(<TasksPage client={client} />);
    const flow = await openFlow();

    // 人话原因 + 阻断码作为补充信息（不是唯一信息）。
    expect(await within(flow).findByText("还没核实这台机器的身份")).toBeTruthy();
    expect(within(flow).getByText("选中的 Agent 预设已停用")).toBeTruthy();
    expect(within(flow).getByText(/NODE_IDENTITY_UNVERIFIED/)).toBeTruthy();

    fireEvent.click(within(flow).getByRole("button", { name: "重新检查这台机器" }));
    await waitFor(() => expect(client.nodeCheck).toHaveBeenCalledWith("node-1", { mode: "probe" }));
    // 修好一个还剩另一个：仍在阻断，不再显示已修好的那一项。
    await waitFor(() => expect(within(flow).queryByText("还没核实这台机器的身份")).toBeNull());
    expect(within(flow).getByText("选中的 Agent 预设已停用")).toBeTruthy();

    fireEvent.click(within(flow).getByRole("button", { name: "启用这个 Agent 预设" }));
    await waitFor(() => expect(client.updateBot).toHaveBeenCalledWith("bot-1", { enabled: true }, 2));
    // 全部修好后自动重查并生成预检 → 待确认。
    await waitFor(() => expect(within(flow).getByText("待确认")).toBeTruthy());
    expect(within(flow).getByRole("button", { name: "确认，开始运行" })).toBeTruthy();
  });

  it("主流程不出现「分工」概念；「添加分工」只在技术详情里留钩子", async () => {
    const store = makeStore();
    const { client } = makeFlowClient(store);
    render(<TasksPage client={client} />);
    const flow = await openFlow();
    const card = await within(flow).findByLabelText("确认执行");
    expect(card.textContent).not.toContain("分工");

    // 钩子：只出现在折叠的技术详情里，带着 data-hook 标记。
    const hook = within(flow).getByRole("button", { name: "添加分工（后续版本）" });
    expect(hook.getAttribute("data-hook")).toBe("add-assignment");
    const details = hook.closest("details") as HTMLDetailsElement | null;
    expect(details).toBeTruthy();
    expect(details?.open).toBe(false);
  });
});
