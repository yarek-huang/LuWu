import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type {
  AcceptanceReviewView,
  AssignmentView,
  LuWuClient,
  PreflightView,
  ProjectView,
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

describe("任务页", () => {
  it("按项目列任务，创建任务时把验收项一起发出去", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);

    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    expect(screen.getByText("草稿")).toBeTruthy();
    expect(screen.getByText("修订 3")).toBeTruthy();

    fireEvent.change(screen.getByLabelText("任务标题"), { target: { value: "新任务" } });
    fireEvent.change(screen.getByLabelText("任务目标"), { target: { value: "先预检再派发" } });
    fireEvent.change(screen.getByLabelText("验收项 1 描述"), { target: { value: "预检不过不许派发" } });
    fireEvent.click(screen.getByRole("button", { name: "创建任务" }));

    await waitFor(() =>
      expect(client.createTask).toHaveBeenCalledWith("proj-1", {
        title: "新任务",
        goal: "先预检再派发",
        acceptance_items: [
          { stable_key: "item-1", text: "预检不过不许派发", required: true, verification_method: "automated_test" },
        ],
      }),
    );
  });

  it("分工创建后可以预演就绪、生成预检，只有勾选确认才能派发", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "管理工作台" }));
    const panel = await screen.findByLabelText("任务 把派发做成人工确认");

    // 创建分工：Bot 来自本项目，目标必填。
    fireEvent.change(within(panel).getByLabelText("分工的 Bot"), { target: { value: "bot-1" } });
    fireEvent.change(within(panel).getByLabelText("分工目标"), { target: { value: "补上验收面板" } });
    fireEvent.click(within(panel).getByRole("button", { name: "创建分工" }));
    await waitFor(() =>
      expect(client.createAssignment).toHaveBeenCalledWith("task-1", {
        bot_id: "bot-1",
        required: true,
        goal: "补上验收面板",
      }),
    );

    const assignmentPanel = await screen.findByLabelText("分工 asg-1");

    // 就绪只是提醒：显示阻塞，不出现任何「已派发」的暗示。
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "查看就绪" }));
    await waitFor(() => expect(within(assignmentPanel).getByText(/结论 blocked/)).toBeTruthy());
    expect(within(assignmentPanel).getByText("BOT_DISABLED")).toBeTruthy();
    expect(within(assignmentPanel).getByText(/服务不会自动派发/)).toBeTruthy();

    // 预检带分工修订（If-Match）。
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "生成预检" }));
    await waitFor(() => expect(client.createPreflight).toHaveBeenCalledWith("asg-1", {}, 2));
    const preflightBox = await within(assignmentPanel).findByLabelText("预检结果");
    expect(within(preflightBox).getByText("digest-1")).toBeTruthy();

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

  it("交付登记与复核分开，复核结论发给交付接口", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "管理工作台" }));
    const assignmentPanel = await screen.findByLabelText("分工 asg-1");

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
    fireEvent.click(screen.getByRole("button", { name: "管理工作台" }));
    const assignmentPanel = await screen.findByLabelText("分工 asg-1");

    fireEvent.change(within(assignmentPanel).getByLabelText("运行 ID"), { target: { value: "run-1" } });
    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "读取运行" }));
    const runBox = await within(assignmentPanel).findByLabelText("运行状态");
    expect(within(runBox).getByText(/第 1 次尝试 · 阶段 running · 仍占用/)).toBeTruthy();
    expect(within(runBox).getByText("还没有释放证明")).toBeTruthy();

    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "核对" }));
    await waitFor(() => expect(client.reconcileRun).toHaveBeenCalledWith("run-1"));
    expect(await within(assignmentPanel).findByText(/核对结论 released · proven_over/)).toBeTruthy();

    // 没有勾风险确认之前不能隔离。
    fireEvent.change(within(assignmentPanel).getByLabelText("隔离原因"), { target: { value: "进程状态不明" } });
    const isolateButton = within(assignmentPanel).getByRole("button", { name: "隔离这次执行" }) as HTMLButtonElement;
    expect(isolateButton.disabled).toBe(true);
    fireEvent.click(within(assignmentPanel).getByLabelText("我知道旧进程可能仍在运行并继续计费"));
    await waitFor(() => expect(isolateButton.disabled).toBe(false));
    fireEvent.click(isolateButton);

    await waitFor(() => expect(client.isolateRun).toHaveBeenCalledWith("run-1", "进程状态不明", true, 4));
    expect(await within(assignmentPanel).findByText("已记录隔离 iso-1")).toBeTruthy();
  });

  it("验收通过带 review_token，打回与重开都要写原因", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "管理工作台" }));
    const panel = await screen.findByLabelText("任务 把派发做成人工确认");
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
    fireEvent.click(screen.getByRole("button", { name: "管理工作台" }));
    const panel = await screen.findByLabelText("任务 把派发做成人工确认");

    const reopen = await within(panel).findByRole("button", { name: "显式重开" });
    fireEvent.change(within(panel).getByLabelText("重开原因"), { target: { value: "漏了一个验收项" } });
    fireEvent.click(reopen);

    await waitFor(() => expect(client.reopenTask).toHaveBeenCalledWith("task-1", "漏了一个验收项", 7));
    expect(await within(panel).findByText(/已重开，任务状态 草稿，保留快照 1 份/)).toBeTruthy();
  });

  it("取消任务写明停止意图与「不释放现场」", async () => {
    const client = makeClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "管理工作台" }));
    const panel = await screen.findByLabelText("任务 把派发做成人工确认");

    fireEvent.change(within(panel).getByLabelText("取消原因"), { target: { value: "不再需要" } });
    fireEvent.click(within(panel).getByRole("button", { name: "取消任务" }));

    await waitFor(() => expect(client.cancelTask).toHaveBeenCalledWith("task-1", "不再需要", 3));
    expect(await within(panel).findByText(/已记下取消 · 任务状态 已取消/)).toBeTruthy();
    expect(within(panel).getByText("stop（requested）")).toBeTruthy();
    expect(within(panel).getByText(/它不会自己停掉远端进程/)).toBeTruthy();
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
    fireEvent.click(screen.getByRole("button", { name: "管理工作台" }));
    const assignmentPanel = await screen.findByLabelText("分工 asg-1");

    fireEvent.click(within(assignmentPanel).getByRole("button", { name: "生成预检" }));
    await waitFor(() => expect(within(assignmentPanel).getByLabelText("预检结果")).toBeTruthy());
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
