// #98 任务与验收工作台减摩闭环：RunFacts 运行控制、免手抄提交 OID、可用性检查下拉、
// 快速运行、复制任务结构与验收面板的事件刷新。全部用替身 client，不依赖真实后端。
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import {
  ApiFailure,
  type AcceptanceReviewView,
  type AssignmentView,
  type AvailabilityCheckView,
  type BindingView,
  type BotView,
  type CandidateView,
  type DeliveryView,
  type LuWuClient,
  type ProjectView,
  type RepositoryView,
  type RunView,
  type TaskView,
} from "../../api/client";
import { EventBusProvider, type EventSocketLike } from "../events/eventBus";
import { clearToasts } from "../ui/controls";
import { AcceptancePanel } from "./AcceptancePanel";
import {
  AssignmentPanel,
  RunFacts,
  firstInstructionReasonLabel,
  stopActionLabel,
} from "./AssignmentPanel";
import { TaskWorkbench } from "./TaskWorkbench";
import { TasksPage } from "./TasksPage";

beforeEach(() => {
  clearToasts();
});

/** callsOf 读替身函数的调用次数（类型擦除，避免把 LuWuClient 方法断言成 vi.fn）。 */
function callsOf(fn: unknown): number {
  return (fn as { mock?: { calls: unknown[] } }).mock?.calls.length ?? 0;
}

const OID_A = "a".repeat(40);
const OID_SHA256 = "b".repeat(64);
const OID_C = "c".repeat(40);

// --------------------------------------------------------------- 公共替身

function runOf(over: Partial<RunView> = {}): RunView {
  return {
    run_id: "run-1",
    assignment_id: "asg-1",
    task_id: "task-1",
    attempt_no: 1,
    active: true,
    phase: "running",
    isolated: false,
    revision: 7,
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
    worktree: { branch: "luwu/task-1", canonical_path: "/srv/luwu/worktrees/run-1", state: "ready" },
    ...over,
  };
}

function runFactsClient(overrides: Partial<Record<string, unknown>> = {}) {
  return {
    inspectRunWorktree: vi.fn(async () => ({
      run_id: "run-1",
      worktree: {
        canonical_path: "/srv/luwu/worktrees/run-1",
        branch: "luwu/task-1",
        head_oid: OID_A,
        head_algorithm: "sha1",
        head_subject: "feat: 完成运行控制",
        dirty: true,
        entries: ["M web/src/a.ts", "?? tmp.txt"],
        checked: true,
        observed_at: 1_700_000_000_000,
        state: "ready",
      },
    })),
    stopRun: vi.fn(async () => ({
      run_id: "run-1",
      stop_intent_id: "stop-1",
      action: "terminate",
      state: "pending",
      released: false,
      detail: "等待节点确认进程已结束",
    })),
    cleanupRunWorktree: vi.fn(async () => ({
      run_id: "run-1",
      cleaned: true,
      canonical_path: "/srv/luwu/worktrees/run-1",
      branch: "luwu/task-1",
      head_oid: OID_A,
      branch_deleted: true,
      detail: "已删除工作树与分支",
    })),
    deliverFirstInstruction: vi.fn(async () => ({
      delivery: {
        run_id: "run-1",
        claimed: false,
        already_claimed: false,
        state: "",
        verdict: "not_ready",
        reasons: ["status_not_reported", "session_not_live:exited"],
        refused_by: "",
        sent: false,
        work_started_reported: null,
        target_address: "node-1:pty/1",
        detail: "目标会话未自报就绪状态",
        may_redeliver: false,
      },
    })),
    getRun: vi.fn(async () => runOf({ revision: 8 })),
    ...overrides,
  } as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
}

// ------------------------------------------------------------ RunFacts

describe("#98 RunFacts：运行现场与运行控制", () => {
  it("工作树行展示分支与提交 OID（带复制按钮）；刷新工作树展示最新现场并回填 run view", async () => {
    const client = runFactsClient();
    const onRunChange = vi.fn();
    const run = runOf({
      worktree: { branch: "luwu/task-1", canonical_path: "/srv/luwu/worktrees/run-1", state: "ready", head_oid: OID_C },
    });
    render(<RunFacts client={client} run={run} onRunChange={onRunChange} onChanged={vi.fn(async () => {})} />);

    const status = screen.getByLabelText("运行状态");
    expect(within(status).getByText("luwu/task-1")).toBeTruthy();
    expect(within(status).getByText(OID_C)).toBeTruthy();
    expect(within(status).getByRole("button", { name: "复制工作树提交 OID" })).toBeTruthy();

    fireEvent.click(within(status).getByRole("button", { name: "刷新工作树" }));
    await waitFor(() => expect(client.inspectRunWorktree).toHaveBeenCalledWith("run-1"));

    const scene = await screen.findByLabelText("工作树现场");
    expect(within(scene).getByText("feat: 完成运行控制")).toBeTruthy();
    expect(within(scene).getByText("有（2 项）")).toBeTruthy();
    expect(within(scene).getByText(/M web\/src\/a\.ts/)).toBeTruthy();
    expect(within(scene).getAllByText(OID_A).length).toBeGreaterThan(0);
    expect(within(scene).getByText(/观测时间/)).toBeTruthy();

    // 回填到本地 run view：后续「带入交付」可直接用最新 head_oid。
    expect(onRunChange).toHaveBeenCalledTimes(1);
    const merged = onRunChange.mock.calls[0]?.[0] as RunView;
    expect(merged.worktree?.head_oid).toBe(OID_A);
    expect(merged.worktree?.branch).toBe("luwu/task-1");
  });

  it("停止运行只对活跃运行显示：选动作、填原因、带运行修订调 stopRun，未释放时明确提示仍占用分工", async () => {
    const client = runFactsClient();
    const onChanged = vi.fn(async () => {});
    const onRunChange = vi.fn();
    render(<RunFacts client={client} run={runOf({ revision: 7 })} onRunChange={onRunChange} onChanged={onChanged} />);

    const status = screen.getByLabelText("运行状态");
    fireEvent.click(within(status).getByRole("button", { name: "停止运行" }));
    const actionSelect = within(status).getByLabelText("停止动作") as HTMLSelectElement;
    // 默认 terminate；两种动作的文案都说明区别。
    expect(actionSelect.value).toBe("terminate");
    expect(within(status).getByText(/不会等它把当前回合做完/)).toBeTruthy();
    fireEvent.change(actionSelect, { target: { value: "interrupt" } });
    expect(within(status).getByText(/Ctrl\+C 中断请求/)).toBeTruthy();

    fireEvent.change(within(status).getByLabelText("停止原因"), { target: { value: "方向已改，先停下来" } });
    fireEvent.click(within(status).getByRole("button", { name: "确认停止" }));

    await waitFor(() =>
      expect(client.stopRun).toHaveBeenCalledWith("run-1", {
        action: "interrupt",
        reason: "方向已改，先停下来",
        revision: 7,
      }),
    );
    const result = await screen.findByLabelText("停止结果");
    expect(within(result).getAllByText(/pending/).length).toBeGreaterThan(0);
    expect(within(result).getByText("等待节点确认进程已结束")).toBeTruthy();
    expect(within(result).getByText(/尚未确认停止，仍占用分工/)).toBeTruthy();
    expect(onChanged).toHaveBeenCalled();
    expect(onRunChange).toHaveBeenCalled();
  });

  it("停止运行被 409 拒绝时在操作处就地显示错误，不出停止结果", async () => {
    const client = runFactsClient({
      stopRun: vi.fn(async () => {
        throw new ApiFailure(409, { code: "REVISION_CONFLICT", message: "运行修订已变化，请重新读取", retryable: false });
      }),
    });
    render(<RunFacts client={client} run={runOf()} />);
    const status = screen.getByLabelText("运行状态");
    fireEvent.click(within(status).getByRole("button", { name: "停止运行" }));
    fireEvent.change(within(status).getByLabelText("停止原因"), { target: { value: "停下来" } });
    fireEvent.click(within(status).getByRole("button", { name: "确认停止" }));

    expect(await within(status).findByText(/运行修订已变化，请重新读取（REVISION_CONFLICT）/)).toBeTruthy();
    expect(screen.queryByLabelText("停止结果")).toBeNull();
    // 表单还在，用户可以改原因后重试。
    expect(within(status).getByRole("button", { name: "确认停止" })).toBeTruthy();
  });

  it("清理工作树只在运行不再活跃（或有释放证明）且有工作树时显示；409 details 完整展示", async () => {
    const client = runFactsClient({
      cleanupRunWorktree: vi.fn(async () => {
        throw new ApiFailure(409, {
          code: "WORKTREE_DIRTY",
          message: "工作树有未提交改动，不能清理",
          details: { dirty_files: ["M web/src/a.ts", "?? tmp.txt"], active_runs: ["run-1"] },
          retryable: false,
        });
      }),
    });
    const active = runOf({ active: true, release_proof_id: "" });
    const { rerender } = render(<RunFacts client={client} run={active} />);
    expect(screen.queryByRole("button", { name: "清理工作树" })).toBeNull();

    // 运行已不再活跃：清理入口出现。
    rerender(<RunFacts client={client} run={runOf({ active: false, revision: 9 })} />);
    fireEvent.click(screen.getByRole("button", { name: "清理工作树" }));
    fireEvent.change(screen.getByLabelText("清理原因"), { target: { value: "运行已确认结束" } });
    fireEvent.click(screen.getByRole("button", { name: "确认清理工作树" }));

    await waitFor(() =>
      expect(client.cleanupRunWorktree).toHaveBeenCalledWith("run-1", { reason: "运行已确认结束", revision: 9 }),
    );
    const alerts = await screen.findAllByText(/工作树有未提交改动，不能清理（WORKTREE_DIRTY）/);
    expect(alerts.length).toBeGreaterThan(0);
    const text = alerts[0]!.textContent ?? "";
    expect(text).toContain("dirty_files：M web/src/a.ts、?? tmp.txt");
    expect(text).toContain("active_runs：run-1");
    expect(screen.queryByLabelText("工作树清理结果")).toBeNull();
  });

  it("清理工作树成功时展示 cleaned 与 branch_deleted；只有释放证明的运行也给清理入口", async () => {
    const client = runFactsClient();
    // 仍活跃但有释放证明：按服务端字段给出清理入口。
    const { rerender } = render(<RunFacts client={client} run={runOf({ active: true, release_proof_id: "proof-1" })} />);
    expect(screen.getByRole("button", { name: "清理工作树" })).toBeTruthy();

    rerender(<RunFacts client={client} run={runOf({ active: false })} />);
    fireEvent.click(screen.getByRole("button", { name: "清理工作树" }));
    fireEvent.change(screen.getByLabelText("清理原因"), { target: { value: "收尾" } });
    fireEvent.click(screen.getByRole("button", { name: "确认清理工作树" }));

    const result = await screen.findByLabelText("工作树清理结果");
    expect(within(result).getByText(/工作树清理 已完成/)).toBeTruthy();
    expect(within(result).getAllByText(/分支已删除/).length).toBeGreaterThan(0);
    expect(within(result).getByText(/已删除工作树与分支/)).toBeTruthy();
  });

  it("没有工作树的运行不显示可清理：清理入口需要存在工作树", () => {
    const client = runFactsClient();
    render(<RunFacts client={client} run={runOf({ active: false, worktree: undefined })} />);
    expect(screen.queryByRole("button", { name: "清理工作树" })).toBeNull();
  });

  it("首条指令未投递时可投递 / 重试，并展示 verdict、可读的未就绪原因与 detail", async () => {
    const client = runFactsClient();
    const { rerender } = render(<RunFacts client={client} run={runOf()} />);
    expect(screen.getByRole("button", { name: "投递首条指令" })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "投递首条指令" }));
    await waitFor(() => expect(client.deliverFirstInstruction).toHaveBeenCalledWith("run-1"));
    const result = await screen.findByLabelText("首条指令投递结果");
    expect(within(result).getAllByText(/not_ready/).length).toBeGreaterThan(0);
    expect(within(result).getByText(/会话还没有自报状态；目标会话已不在运行（exited）/)).toBeTruthy();
    expect(within(result).getByText("目标会话未自报就绪状态")).toBeTruthy();
    expect(within(result).getByText("node-1:pty/1")).toBeTruthy();

    // 已有投递记录但未 claim：按钮变成「重试投递」。
    rerender(<RunFacts client={client} run={runOf({ first_instruction: { claimed: false, state: "not_ready" } })} />);
    expect(screen.getByRole("button", { name: "重试投递" })).toBeTruthy();

    // 已 claim：不再给投递按钮。
    rerender(<RunFacts client={client} run={runOf({ first_instruction: { claimed: true, state: "claimed" } })} />);
    expect(screen.queryByRole("button", { name: /投递/ })).toBeNull();
  });

  it("归档（writesClosed）时运行控制收起，只留只读现场", () => {
    const client = runFactsClient();
    render(<RunFacts client={client} run={runOf({ active: false })} writesClosed />);
    expect(screen.queryByRole("button", { name: "刷新工作树" })).toBeNull();
    expect(screen.queryByRole("button", { name: "停止运行" })).toBeNull();
    expect(screen.queryByRole("button", { name: "清理工作树" })).toBeNull();
    expect(screen.queryByRole("button", { name: /投递/ })).toBeNull();
    expect(screen.getByText(/任务或项目已归档：运行现场只读/)).toBeTruthy();
  });

  it("原因码与动作文案：未知码原样保留，不编造含义", () => {
    expect(firstInstructionReasonLabel("status_not_reported")).toBe("会话还没有自报状态");
    expect(firstInstructionReasonLabel("agent_waiting_for_person:login")).toBe(
      "Agent 正在等人工处理（登录 / 目录信任 / 权限确认）（login）",
    );
    expect(firstInstructionReasonLabel("some_new_code")).toBe("some_new_code");
    expect(stopActionLabel("terminate")).toContain("强制终止进程");
    expect(stopActionLabel("interrupt")).toContain("Ctrl+C");
  });

  it("已清理的工作树显示「已清理」，且不再出现清理工作树按钮（刷新页面后同样成立）", () => {
    const client = runFactsClient();
    render(
      <RunFacts
        client={client}
        run={runOf({
          active: false,
          worktree: {
            branch: "luwu/task-1",
            canonical_path: "/srv/luwu/worktrees/run-1",
            state: "prepared",
            cleaned: true,
            cleaned_at: 1_700_000_000_000,
          },
        })}
      />,
    );
    const status = screen.getByLabelText("运行状态");
    expect(within(status).getByText(/已清理/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "清理工作树" })).toBeNull();
  });

  it("停止回执 already_ended=true 时显示执行此前已结束，不再提示仍占用分工", async () => {
    const client = runFactsClient({
      stopRun: vi.fn(async () => ({
        run_id: "run-1",
        stop_intent_id: "",
        action: "terminate",
        state: "confirmed",
        released: false,
        already_ended: true,
        detail: "执行此前已结束",
      })),
    });
    render(<RunFacts client={client} run={runOf()} />);
    const status = screen.getByLabelText("运行状态");
    fireEvent.click(within(status).getByRole("button", { name: "停止运行" }));
    fireEvent.change(within(status).getByLabelText("停止原因"), { target: { value: "再停一次" } });
    fireEvent.click(within(status).getByRole("button", { name: "确认停止" }));

    const result = await screen.findByLabelText("停止结果");
    expect(within(result).getAllByText(/执行此前已结束（无需再停止）/).length).toBeGreaterThan(0);
    expect(within(result).queryByText(/尚未确认停止，仍占用分工/)).toBeNull();
  });

  it("刷新工作树读到已清理时合并 cleaned/cleaned_at 并收起清理入口", async () => {
    const client = runFactsClient({
      inspectRunWorktree: vi.fn(async () => ({
        run_id: "run-1",
        worktree: {
          canonical_path: "/srv/luwu/worktrees/run-1",
          branch: "luwu/task-1",
          dirty: false,
          entries: [],
          checked: false,
          observed_at: 1_700_000_000_000,
          state: "prepared",
          cleaned: true,
          cleaned_at: 1_700_000_000_000,
        },
      })),
    });
    const onRunChange = vi.fn();
    render(<RunFacts client={client} run={runOf({ active: false })} onRunChange={onRunChange} />);
    expect(screen.getByRole("button", { name: "清理工作树" })).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "刷新工作树" }));
    await waitFor(() => expect(onRunChange).toHaveBeenCalled());
    const merged = onRunChange.mock.calls[0]?.[0] as RunView;
    expect(merged.worktree?.cleaned).toBe(true);
    expect(merged.worktree?.cleaned_at).toBe(1_700_000_000_000);
    await waitFor(() => expect(screen.queryByRole("button", { name: "清理工作树" })).toBeNull());
  });

  it("刷新工作树在途时 run 被并发刷新：回来后合并的是最新 run，不被旧快照覆盖", async () => {
    let resolveInspect: (value: unknown) => void = () => {};
    const pending = new Promise((resolve) => {
      resolveInspect = resolve;
    });
    const client = runFactsClient({
      inspectRunWorktree: vi.fn(() => pending),
    });
    const onRunChange = vi.fn();
    const { rerender } = render(
      <RunFacts client={client} run={runOf({ revision: 7 })} onRunChange={onRunChange} />,
    );
    fireEvent.click(screen.getByRole("button", { name: "刷新工作树" }));

    // 在途期间外层把 run 刷新到了更新的修订。
    rerender(<RunFacts client={client} run={runOf({ revision: 12, phase: "ended" })} onRunChange={onRunChange} />);

    await act(async () => {
      resolveInspect({
        run_id: "run-1",
        worktree: {
          canonical_path: "/srv/luwu/worktrees/run-1",
          branch: "luwu/task-1",
          head_oid: OID_A,
          head_algorithm: "sha1",
          dirty: false,
          entries: [],
          checked: true,
          observed_at: 1_700_000_000_000,
          state: "ready",
        },
      });
      await pending;
    });

    await waitFor(() => expect(onRunChange).toHaveBeenCalled());
    const merged = onRunChange.mock.calls[0]?.[0] as RunView;
    expect(merged.revision).toBe(12);
    expect(merged.phase).toBe("ended");
    expect(merged.worktree?.head_oid).toBe(OID_A);
  });
});

// ----------------------------------------------- AssignmentPanel：带入交付

const bot: BotView = {
  id: "bot-1",
  project_id: "proj-1",
  name: "实现 Bot",
  enabled: true,
  max_concurrency: 1,
  revision: 3,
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

const binding: BindingView = {
  id: "bind-1",
  project_id: "proj-1",
  repo_id: "repo-1",
  node_id: "node-1",
  canonical_path: "/srv/luwu/core",
  path_key: "k",
  state: "confirmed",
  revision: 1,
  created_at: 1,
  updated_at: 1,
};

function assignmentView(over: Partial<AssignmentView> = {}): AssignmentView {
  return {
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
    runs: [
      { run_id: "run-1", attempt_no: 1, active: true, phase: "running", isolated: false, bot_slot_released: false, created_at: 1, updated_at: 1 },
    ],
    deliveries: [],
    created_at: 1,
    updated_at: 1,
    ...over,
  };
}

/** loadRunIntoAssignmentPanel 打开分工面板，切到运行阶段读取运行，再切到交付阶段。 */
async function openDeliveryStage(client: LuWuClient): Promise<HTMLElement> {
  const onChanged = vi.fn(async () => {});
  render(
    <AssignmentPanel
      client={client}
      assignmentId="asg-1"
      bots={[bot]}
      repositories={[repository]}
      bindings={[binding]}
      onChanged={onChanged}
    />,
  );
  const panel = await screen.findByLabelText("分工 asg-1");
  await within(panel).findByText("实现工作台");
  fireEvent.click(within(panel).getByRole("button", { name: "运行与核对" }));
  fireEvent.click(within(panel).getByRole("button", { name: "读取运行" }));
  await within(panel).findByLabelText("运行状态");
  fireEvent.click(within(panel).getByRole("button", { name: "交付与复核" }));
  return panel;
}

describe("#98 免手抄提交 OID：登记交付从当前运行工作树带入", () => {
  it("一键带入 head_oid、提交算法并按绑定预选仓库；随后登记交付把值发给接口", async () => {
    const client = {
      getAssignment: vi.fn(async () => assignmentView()),
      getRun: vi.fn(async () => runOf({ worktree: { branch: "luwu/task-1", canonical_path: "/srv/wt", state: "ready", head_oid: OID_SHA256 } })),
      createDelivery: vi.fn(async () => ({
        delivery: {
          id: "del-1",
          assignment_id: "asg-1",
          task_id: "task-1",
          repo_id: "repo-1",
          commit_algorithm: "sha256",
          commit_oid: OID_SHA256,
          summary: "实现工作台",
          state: "submitted",
          created_at: 1,
        },
        taskRevision: 4,
        invalidatedEvidenceIds: [],
      })),
    } as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
    const panel = await openDeliveryStage(client);

    expect(within(panel).queryByText(/当前运行还没有工作树提交/)).toBeNull();
    fireEvent.click(within(panel).getByRole("button", { name: "从当前运行工作树带入提交" }));
    expect((within(panel).getByLabelText("提交对象 ID") as HTMLInputElement).value).toBe(OID_SHA256);
    expect((within(panel).getByLabelText("提交算法") as HTMLSelectElement).value).toBe("sha256");
    expect((within(panel).getByLabelText("交付的逻辑仓库") as HTMLSelectElement).value).toBe("repo-1");

    fireEvent.change(within(panel).getByLabelText("交付摘要"), { target: { value: "实现工作台" } });
    fireEvent.click(within(panel).getByRole("button", { name: "登记交付" }));
    await waitFor(() =>
      expect(client.createDelivery).toHaveBeenCalledWith("asg-1", {
        repo_id: "repo-1",
        commit_algorithm: "sha256",
        commit_oid: OID_SHA256,
        summary: "实现工作台",
      }),
    );
  });

  it("没有工作树 head_oid 时按钮禁用，并提示先点「刷新工作树」或手动粘贴", async () => {
    const client = {
      getAssignment: vi.fn(async () => assignmentView()),
      getRun: vi.fn(async () => runOf({ worktree: undefined })),
      createDelivery: vi.fn(),
    } as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
    const panel = await openDeliveryStage(client);

    const bring = within(panel).getByRole("button", { name: "从当前运行工作树带入提交" }) as HTMLButtonElement;
    expect(bring.disabled).toBe(true);
    expect(within(panel).getByText(/先到「运行与核对」点「刷新工作树」，或手动粘贴提交对象 ID/)).toBeTruthy();
  });
});

// ------------------------------------------------------- AcceptancePanel 替身

const taskFixture: TaskView = {
  id: "task-1",
  project_id: "proj-1",
  title: "多仓联测",
  goal: "多仓任务人工验收闭环",
  state: "draft",
  revision: 9,
  scope_revision: 1,
  acceptance_items: [
    {
      item_id: "item-auto",
      stable_key: "auto-pass",
      text: "自动化测试全部通过",
      required: true,
      verification_method: "automated_test",
      revision: 1,
    },
  ],
  assignments: [{ id: "asg-1", bot_id: "bot-1", required: true, goal: "实现联测", review_state: "passed" }],
};

const deliveryFixture: DeliveryView = {
  id: "del-1",
  assignment_id: "asg-1",
  task_id: "task-1",
  repo_id: "repo-1",
  commit_algorithm: "sha1",
  commit_oid: OID_C,
  summary: "实现联测",
  state: "passed",
  created_at: 1,
};

const candidateFixture: CandidateView = {
  repo_id: "repo-1",
  candidate_id: "cand-1",
  revision: 1,
  commit_algorithm: "sha1",
  commit_oid: OID_C,
  origin: "direct_delivery",
  review_due: false,
  sources: [{ delivery_id: "del-1", adoption: "full" }],
};

const availabilityCheckFixture: AvailabilityCheckView = {
  id: "chk-1",
  candidate_id: "cand-1",
  target_node_id: "node-1",
  commit_algorithm: "sha1",
  commit_oid: OID_C,
  method: "node_git_cat_file",
  result: "available",
  source: "node_observed",
  checked_at: 1_700_000_000_000,
  proves_availability: true,
};

function reviewView(over: Partial<AcceptanceReviewView> = {}): AcceptanceReviewView {
  return {
    review: {
      task_id: "task-1",
      task_revision: 9,
      scope_revision: 1,
      candidate_set_revision: 1,
      items: [{ item_id: "item-auto", revision: 1, required: true, satisfied: false, evidence_ids: [] }],
      blockers: [{ code: "ITEM_UNSATISFIED", message: "自动化测试项还没有有效证据" }],
      acceptable: false,
      stale_evidence_ids: [],
      changed_inputs: [],
      review_token: "tok-1",
      sections: {},
    },
    review_token: "tok-1",
    task_revision: 9,
    task_state: "draft",
    snapshots: { count: 0, ids: [] },
    decisions: [],
    candidates: [],
    evidence: [],
    open_conflicts: [],
    ...over,
  };
}

function acceptanceClient(overrides: Partial<Record<string, unknown>> = {}) {
  return {
    getTask: vi.fn(async () => taskFixture),
    listRepositories: vi.fn(async () => [repository]),
    listMaterials: vi.fn(async () => []),
    listNodes: vi.fn(async () => []),
    getAssignment: vi.fn(async () => assignmentView({ runs: [], deliveries: [deliveryFixture] })),
    acceptanceReview: vi.fn(async () => reviewView()),
    acceptanceInputSuggestions: vi.fn(async () => ({ suggestions: [], taskRevision: 9, basis: "docs" })),
    createCandidateSet: vi.fn(async () => ({
      id: "cs-1",
      task_id: "task-1",
      revision: 1,
      task_revision: 10,
      reason: "",
      created_at: 1,
      entries: [],
    })),
    createEvidence: vi.fn(async () => ({
      evidence: { id: "ev-1", task_id: "task-1" },
      conflictIds: [],
      taskRevision: 10,
    })),
    ...overrides,
  } as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
}

function renderAcceptance(client: LuWuClient, props: Partial<Parameters<typeof AcceptancePanel>[0]> = {}) {
  const onChanged = vi.fn(async () => {});
  const view = render(
    <AcceptancePanel
      client={client}
      taskId="task-1"
      taskRevision={9}
      taskState="draft"
      onChanged={onChanged}
      task={taskFixture}
      repositories={[repository]}
      nodes={[]}
      {...props}
    />,
  );
  return { onChanged, view };
}

describe("#98 验收证据抽屉：可用性检查下拉与回退", () => {
  it("availability_checks 非空时渲染下拉（对象 / 节点 / OID / 结果 / 时间），选择后提交该检查 ID", async () => {
    const client = acceptanceClient({
      acceptanceReview: vi.fn(async () =>
        reviewView({ availability_checks: [availabilityCheckFixture], candidates: [candidateFixture] }),
      ),
    });
    renderAcceptance(client);
    await screen.findByText("仍有阻塞，不能通过");

    fireEvent.click(screen.getByRole("button", { name: "登记验收证据" }));
    const drawer = await screen.findByRole("dialog", { name: "登记验收证据" });
    fireEvent.click(within(drawer).getByRole("checkbox", { name: /auto-pass/ }));
    fireEvent.change(within(drawer).getByLabelText("证据仓库 1 逻辑仓库"), { target: { value: "repo-1" } });

    const checkField = within(drawer).getByLabelText("证据仓库 1 可用性检查 ID") as HTMLSelectElement;
    expect(checkField.tagName).toBe("SELECT");
    const optionTexts = Array.from(checkField.options).map((option) => option.textContent ?? "");
    const chkOption = optionTexts.find((text) => text.includes("chk-1")) ?? "";
    expect(chkOption).toContain("对象 cand-1");
    expect(chkOption).toContain("节点 node-1");
    expect(chkOption).toContain(OID_C.slice(0, 12));
    expect(chkOption).toContain("可取得（available）");
    expect(chkOption).toContain("可作为证据");
    expect(chkOption).toMatch(/\d{2}-\d{2} \d{2}:\d{2}:\d{2}/);

    fireEvent.change(checkField, { target: { value: "chk-1" } });
    fireEvent.change(within(drawer).getByLabelText("复核报告正文"), { target: { value: "全部测试通过" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "提交验收证据" }));
    await waitFor(() =>
      expect(client.createEvidence).toHaveBeenCalledWith("task-1", {
        source_kind: "automation_run",
        verification_method: "automated_test",
        result: "pass",
        items: [{ item_id: "item-auto", item_revision: 1 }],
        repos: [
          {
            repo_id: "repo-1",
            candidate_id: "cand-1",
            commit_algorithm: "sha1",
            commit_oid: OID_C,
            availability_check_id: "chk-1",
          },
        ],
        report: "全部测试通过",
      }),
    );
  });

  it("没有可用性检查可选项时回退到文本输入", async () => {
    const client = acceptanceClient();
    renderAcceptance(client);
    await screen.findByText("仍有阻塞，不能通过");
    fireEvent.click(screen.getByRole("button", { name: "登记验收证据" }));
    const drawer = await screen.findByRole("dialog", { name: "登记验收证据" });
    const field = within(drawer).getByLabelText("证据仓库 1 可用性检查 ID") as HTMLInputElement;
    expect(field.tagName).toBe("INPUT");
    fireEvent.change(field, { target: { value: "chk-manual" } });
    expect(field.value).toBe("chk-manual");
  });
});

describe("#98 免手抄提交 OID：候选清单与验收证据从 Run 带入", () => {
  const runClient = (headOid: string) =>
    acceptanceClient({
      getAssignment: vi.fn(async () => assignmentView({ runs: [{ run_id: "run-1", attempt_no: 2, active: true, phase: "running", isolated: false, bot_slot_released: false, created_at: 1, updated_at: 1 }], deliveries: [deliveryFixture] })),
      getRun: vi.fn(async () =>
        runOf({ run_id: "run-1", attempt_no: 2, worktree: { branch: "luwu/task-1", canonical_path: "/srv/wt", state: "ready", head_oid: headOid } }),
      ),
    });

  it("候选版本清单：从 Run 带入一键填提交 OID 与算法（sha256 按长度判断）", async () => {
    const client = runClient(OID_SHA256);
    renderAcceptance(client);
    await screen.findByText("仍有阻塞，不能通过");

    fireEvent.click(screen.getByRole("button", { name: "装配候选版本清单" }));
    const drawer = await screen.findByRole("dialog", { name: "装配候选版本清单" });
    const bring = await within(drawer).findByLabelText("候选 1 从 Run 带入");
    const options = Array.from((bring as HTMLSelectElement).options).map((option) => option.textContent ?? "");
    expect(options.some((text) => text.includes("run-1") && text.includes("第 2 次尝试"))).toBe(true);
    fireEvent.change(bring, { target: { value: "run-1" } });

    expect((within(drawer).getByLabelText("候选 1 提交对象 ID") as HTMLInputElement).value).toBe(OID_SHA256);
    expect((within(drawer).getByLabelText("候选 1 提交算法") as HTMLSelectElement).value).toBe("sha256");
  });

  it("验收证据：从 Run 带入一键填提交 OID 与算法", async () => {
    const client = runClient(OID_A);
    renderAcceptance(client);
    await screen.findByText("仍有阻塞，不能通过");
    fireEvent.click(screen.getByRole("button", { name: "登记验收证据" }));
    const drawer = await screen.findByRole("dialog", { name: "登记验收证据" });
    const bring = await within(drawer).findByLabelText("证据仓库 1 从 Run 带入");
    fireEvent.change(bring, { target: { value: "run-1" } });

    expect((within(drawer).getByLabelText("证据仓库 1 提交对象 ID") as HTMLInputElement).value).toBe(OID_A);
  });
});

// --------------------------------------------------- AcceptancePanel 实时同步

class FakeEventSocket implements EventSocketLike {
  readyState = 1;
  onopen: ((ev: unknown) => void) | null = null;
  onmessage: ((ev: { data: unknown }) => void) | null = null;
  onclose: ((ev: unknown) => void) | null = null;
  onerror: ((ev: unknown) => void) | null = null;
  push(frame: Record<string, unknown>): void {
    this.onmessage?.({ data: JSON.stringify(frame) });
  }
  close(): void {
    this.readyState = 3;
  }
}

async function flushEvents(): Promise<void> {
  await act(async () => {
    for (let i = 0; i < 4; i += 1) await Promise.resolve();
  });
}

describe("#98 验收面板实时同步与令牌刷新", () => {
  it("task / evidence / conflict 类事件且属于当前任务时重读验收视图；别的任务的事件不触发", async () => {
    const sockets: FakeEventSocket[] = [];
    const bus = {
      eventsTicket: vi.fn(async () => ({ ticket: "tk-1", path: "/api/v1/events/ws" })),
      eventsAfter: vi.fn(async (after: number) => ({ kinds: [], cursor: after })),
    };
    let currentToken = "tok-1";
    const client = acceptanceClient({
      acceptanceReview: vi.fn(async () => reviewView({ review_token: currentToken })),
    });
    const onChanged = vi.fn(async () => {});
    render(
      <EventBusProvider
        client={bus}
        socketFactory={(url) => {
          const socket = new FakeEventSocket();
          sockets.push(socket);
          void url;
          return socket;
        }}
        pollIntervalMs={60_000}
      >
        <AcceptancePanel
          client={client}
          taskId="task-1"
          taskRevision={9}
          taskState="draft"
          onChanged={onChanged}
          task={taskFixture}
          repositories={[repository]}
        />
      </EventBusProvider>,
    );
    await screen.findByText("仍有阻塞，不能通过");
    await waitFor(() => expect(sockets).toHaveLength(1));
    sockets[0]!.push({ type: "ready", cursor: 0 });
    await flushEvents();

    const wantsRefresh = () => {
      currentToken = currentToken === "tok-1" ? "tok-2" : "tok-1";
      return callsOf(client.acceptanceReview);
    };
    const before = callsOf(client.acceptanceReview);
    expect(before).toBeGreaterThanOrEqual(1);

    // 属于别的任务的证据事件：不触发重读。
    sockets[0]!.push({
      type: "event",
      seq: 1,
      event: { seq: 1, kind: "evidence.recorded", object_id: "ev-9", payload: { task_id: "task-other" } },
    });
    await flushEvents();
    expect(callsOf(client.acceptanceReview)).toBe(before);

    // 属于本任务的证据事件：重读并拿到新令牌。
    const afterOther = wantsRefresh() - 1;
    sockets[0]!.push({
      type: "event",
      seq: 2,
      event: { seq: 2, kind: "evidence.recorded", object_id: "ev-9", payload: { task_id: "task-1" } },
    });
    await flushEvents();
    await waitFor(() => expect(callsOf(client.acceptanceReview)).toBeGreaterThan(afterOther));
    expect(await screen.findByText("tok-2")).toBeTruthy();

    // 任务本身的事件（object_id 就是任务 ID）：也重读。
    const afterEvidence = callsOf(client.acceptanceReview);
    sockets[0]!.push({
      type: "event",
      seq: 3,
      event: { seq: 3, kind: "task.accepted", object_id: "task-1" },
    });
    await flushEvents();
    await waitFor(() => expect(callsOf(client.acceptanceReview)).toBeGreaterThan(afterEvidence));
  });

  it("taskRevision 变化时自动重读验收视图刷新令牌，不让令牌静默过期", async () => {
    let token = "tok-9";
    const client = acceptanceClient({
      acceptanceReview: vi.fn(async () => reviewView({ review_token: token })),
    });
    const onChanged = vi.fn(async () => {});
    const { rerender } = render(
      <AcceptancePanel
        client={client}
        taskId="task-1"
        taskRevision={9}
        taskState="draft"
        onChanged={onChanged}
        task={taskFixture}
        repositories={[repository]}
      />,
    );
    await screen.findByText("tok-9");

    token = "tok-10";
    rerender(
      <AcceptancePanel
        client={client}
        taskId="task-1"
        taskRevision={10}
        taskState="draft"
        onChanged={onChanged}
        task={taskFixture}
        repositories={[repository]}
      />,
    );
    expect(await screen.findByText("tok-10")).toBeTruthy();
    expect(callsOf(client.acceptanceReview)).toBeGreaterThanOrEqual(2);
  });
});

// -------------------------------------------------------------- 任务页 / 工作台

const project: ProjectView = {
  id: "proj-1",
  workspace_id: "ws-1",
  owner_actor_id: "act-1",
  name: "控制面",
  revision: 4,
  created_at: 1,
  updated_at: 1,
};

function taskOf(over: Partial<TaskView> = {}): TaskView {
  return {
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
        input_kind: "code",
        revision: 1,
      },
    ],
    assignments: [
      { id: "asg-1", bot_id: "bot-1", required: true, goal: "实现工作台", review_state: "none", revision: 2 },
    ],
    created_at: 1,
    updated_at: 1,
    ...over,
  };
}

function tasksPageClient(overrides: Partial<Record<string, unknown>> = {}) {
  return {
    listProjects: vi.fn(async () => ({ projects: [project], workspaceId: "ws-1" })),
    listTasks: vi.fn(async () => [taskOf()]),
    getTask: vi.fn(async () => taskOf()),
    listBots: vi.fn(async () => [bot]),
    listBindings: vi.fn(async () => [binding]),
    listRepositories: vi.fn(async () => [repository]),
    listNodes: vi.fn(async () => []),
    acceptanceReview: vi.fn(async () => reviewView()),
    createTask: vi.fn(async () => taskOf({ id: "task-new", title: "新任务", revision: 1 })),
    createAssignment: vi.fn(async () => assignmentView({ id: "asg-new", runs: [], deliveries: [] })),
    getAssignment: vi.fn(async () => assignmentView({ runs: [], deliveries: [] })),
    updateTask: vi.fn(async () => taskOf({ revision: 4 })),
    ...overrides,
  } as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
}

describe("#98 快速运行", () => {
  it("选项目 / 绑定 / Bot，填标题、目标、预期交付，一次提交先建任务再建分工并打开新任务", async () => {
    const client = tasksPageClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "快速运行" }));
    const drawer = await screen.findByRole("dialog", { name: "快速运行" });
    await waitFor(() =>
      expect((within(drawer).getByLabelText("快速运行 Bot") as HTMLSelectElement).options.length).toBeGreaterThan(1),
    );
    expect((within(drawer).getByLabelText("快速运行项目") as HTMLSelectElement).value).toBe("proj-1");
    fireEvent.change(within(drawer).getByLabelText("快速运行仓库绑定"), { target: { value: "bind-1" } });
    fireEvent.change(within(drawer).getByLabelText("快速运行 Bot"), { target: { value: "bot-1" } });
    fireEvent.change(within(drawer).getByLabelText("快速运行标题"), { target: { value: "快速任务" } });
    fireEvent.change(within(drawer).getByLabelText("快速运行目标"), { target: { value: "一个结果" } });
    fireEvent.change(within(drawer).getByLabelText("快速运行预期交付"), { target: { value: "一个提交" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "创建并打开" }));

    await waitFor(() =>
      expect(client.createTask).toHaveBeenCalledWith("proj-1", {
        title: "快速任务",
        goal: "一个结果",
        acceptance_items: [{ stable_key: "item-1", text: "结果满足目标", required: true, verification_method: "automated_test" }],
      }),
    );
    await waitFor(() =>
      expect(client.createAssignment).toHaveBeenCalledWith("task-new", {
        bot_id: "bot-1",
        required: true,
        goal: "一个结果",
        binding_id: "bind-1",
        expected_delivery: "一个提交",
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "快速运行" })).toBeNull());
    // 成功后自动打开新任务（工作台读取它）。
    await waitFor(() => expect(client.getTask).toHaveBeenCalledWith("task-new"));
  });

  it("分工创建失败时停在第二步显示错误；重试只补分工，不重复建任务", async () => {
    const createAssignment = vi
      .fn()
      .mockRejectedValueOnce(new ApiFailure(409, { code: "BOT_CONFLICT", message: "Bot 已停用", retryable: false }))
      .mockResolvedValueOnce(assignmentView({ id: "asg-new", runs: [], deliveries: [] }));
    const client = tasksPageClient({ createAssignment });
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "快速运行" }));
    const drawer = await screen.findByRole("dialog", { name: "快速运行" });
    await waitFor(() =>
      expect((within(drawer).getByLabelText("快速运行 Bot") as HTMLSelectElement).options.length).toBeGreaterThan(1),
    );
    fireEvent.change(within(drawer).getByLabelText("快速运行 Bot"), { target: { value: "bot-1" } });
    fireEvent.change(within(drawer).getByLabelText("快速运行标题"), { target: { value: "快速任务" } });
    fireEvent.change(within(drawer).getByLabelText("快速运行目标"), { target: { value: "一个结果" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "创建并打开" }));

    expect(await within(drawer).findByText(/第 2 步创建分工失败：Bot 已停用（BOT_CONFLICT）/)).toBeTruthy();
    expect(within(drawer).getByText(/任务已创建（task-new · 新任务）/)).toBeTruthy();
    expect(screen.getByRole("dialog", { name: "快速运行" })).toBeTruthy();
    expect(client.createTask).toHaveBeenCalledTimes(1);

    fireEvent.click(within(drawer).getByRole("button", { name: "重试创建分工" }));
    await waitFor(() => expect(client.createAssignment).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "快速运行" })).toBeNull());
    expect(client.createTask).toHaveBeenCalledTimes(1);
  });
});

describe("#98 复制任务结构", () => {
  const templateTask = taskOf({
    assignments: [
      { id: "asg-1", bot_id: "bot-1", required: true, goal: "实现A", binding_id: "bind-1", expected_delivery: "提交A", review_state: "passed", revision: 2 },
      { id: "asg-2", bot_id: "bot-2", required: false, goal: "实现B", binding_id: null, review_state: "none", revision: 3 },
    ],
  });

  function copyClient(overrides: Partial<Record<string, unknown>> = {}) {
    const details: Record<string, AssignmentView> = {
      "asg-1": assignmentView({
        id: "asg-1",
        bot_id: "bot-1",
        binding_id: "bind-1",
        required: true,
        goal: "实现A",
        expected_delivery: "提交A",
        review_state: "passed",
        runs: [],
        deliveries: [deliveryFixture],
        revision: 2,
      }),
      "asg-2": assignmentView({
        id: "asg-2",
        bot_id: "bot-2",
        binding_id: null,
        required: false,
        goal: "实现B",
        expected_delivery: "",
        review_state: "none",
        runs: [],
        deliveries: [],
        prerequisites: [
          { kind: "upstream_delivered", upstream_assignment_id: "asg-1" },
          { kind: "delivery_confirmed", delivery_id: "del-1" },
          { kind: "version_available", target_node_id: "node-1", required_oid: OID_A },
        ],
        revision: 3,
      }),
    };
    let created = 0;
    const createAssignment = vi.fn(async (taskId: string, input: Record<string, unknown>) => {
      void taskId;
      void input;
      created += 1;
      return assignmentView({ id: `asg-new-${created}`, runs: [], deliveries: [], revision: 1 });
    });
    return {
      getTask: vi.fn(async () => templateTask),
      getAssignment: vi.fn(async (id: string) => {
        if (details[id]) return details[id]!;
        return assignmentView({ id, runs: [], deliveries: [], revision: 1 });
      }),
      createTask: vi.fn(async (projectId: string, input: { title: string }) => {
        void projectId;
        return taskOf({ id: "task-copy", title: input.title, revision: 1, assignments: [] });
      }),
      createAssignment,
      updateAssignment: vi.fn(async (id: string, input: Record<string, unknown>) =>
        assignmentView({ id, prerequisites: (input.prerequisites as AssignmentView["prerequisites"]) ?? [], revision: 2 }),
      ),
      listBots: vi.fn(async () => [bot]),
      listBindings: vi.fn(async () => [binding]),
      listRepositories: vi.fn(async () => [repository]),
      listNodes: vi.fn(async () => []),
      acceptanceReview: vi.fn(async () => reviewView()),
      ...overrides,
    } as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
  }

  it("新建任务并复制分工结构（Bot、绑定、目标、expected_delivery、必需标记、三类前置条件重映射），不带走结论与执行记录", async () => {
    const client = copyClient();
    render(<TaskWorkbench client={client} taskId="task-1" hideTerminalDock />);
    await screen.findByText("把派发做成人工确认");

    fireEvent.click(screen.getByRole("button", { name: "复制任务结构" }));
    const drawer = await screen.findByRole("dialog", { name: "复制任务结构" });
    const titleInput = within(drawer).getByLabelText("新任务标题") as HTMLInputElement;
    expect(titleInput.value).toBe("把派发做成人工确认（副本）");
    fireEvent.change(titleInput, { target: { value: "联测副本" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "创建副本任务" }));

    await waitFor(() =>
      expect(client.createTask).toHaveBeenCalledWith("proj-1", {
        title: "联测副本",
        goal: "派发只能由人确认，服务不自动开始。",
        acceptance_items: [
          { stable_key: "k1", text: "派发必须人工确认", required: true, verification_method: "automated_test", input_kind: "code" },
        ],
      }),
    );
    await waitFor(() => expect(client.createAssignment).toHaveBeenCalledTimes(2));
    expect(client.createAssignment).toHaveBeenNthCalledWith(1, "task-copy", {
      bot_id: "bot-1",
      required: true,
      goal: "实现A",
      binding_id: "bind-1",
      expected_delivery: "提交A",
    });
    expect(client.createAssignment).toHaveBeenNthCalledWith(2, "task-copy", {
      bot_id: "bot-2",
      required: false,
      goal: "实现B",
    });
    await waitFor(() => expect(client.updateAssignment).toHaveBeenCalledTimes(1));
    expect(client.updateAssignment).toHaveBeenCalledWith(
      "asg-new-2",
      {
        prerequisites: [
          { kind: "upstream_delivered", upstream_assignment_id: "asg-new-1" },
          { kind: "delivery_confirmed", delivery_id: "del-1" },
          { kind: "version_available", target_node_id: "node-1", required_oid: OID_A },
        ],
        reason: "从模板任务复制分工结构",
      },
      1,
    );

    const result = await screen.findByLabelText("复制结果");
    expect(within(result).getByText(/已创建新任务 联测副本/)).toBeTruthy();
    expect(within(result).getByText("2 条")).toBeTruthy();
    expect(within(result).getByText("3 条")).toBeTruthy();
    // 不复制交付 / 执行：客户端没有创建交付或运行的调用。
    expect((client as unknown as { createDelivery?: unknown }).createDelivery).toBeUndefined();
  });

  it("客户端没有创建分工接口时降级：只建任务，并明确告知分工没有复制", async () => {
    const client = copyClient();
    (client as unknown as Record<string, unknown>).createAssignment = undefined;
    render(<TaskWorkbench client={client} taskId="task-1" hideTerminalDock />);
    await screen.findByText("把派发做成人工确认");

    fireEvent.click(screen.getByRole("button", { name: "复制任务结构" }));
    const drawer = await screen.findByRole("dialog", { name: "复制任务结构" });
    fireEvent.change(within(drawer).getByLabelText("新任务标题"), { target: { value: "降级副本" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "创建副本任务" }));

    const result = await screen.findByLabelText("复制结果");
    expect(within(result).getByText(/已创建新任务 降级副本/)).toBeTruthy();
    expect(within(result).getByText(/当前客户端不支持创建分工：只新建了任务，分工结构没有复制。/)).toBeTruthy();
  });
});

describe("#98 任务页左列在工作台写操作后同步刷新", () => {
  it("工作台里保存任务修改后，任务页重新拉取任务列表", async () => {
    const client = tasksPageClient();
    render(<TasksPage client={client} />);
    await waitFor(() => expect(screen.getByText("把派发做成人工确认")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "管理工作台" }));
    const panel = await screen.findByLabelText("任务 把派发做成人工确认");
    const listCallsBefore = callsOf(client.listTasks);

    fireEvent.click(within(panel).getByRole("button", { name: "编辑任务" }));
    const drawer = await screen.findByRole("dialog", { name: "编辑任务" });
    fireEvent.change(within(drawer).getByLabelText("任务标题"), { target: { value: "改名后的任务" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "保存任务" }));

    await waitFor(() => expect(client.updateTask).toHaveBeenCalled());
    await waitFor(() => expect(callsOf(client.listTasks)).toBeGreaterThan(listCallsBefore));
  });
});
