// TaskFlow：任务页右侧的一屏式流程（#106）——发起第一单任务只需一次确认。
//
// 五段状态全部由服务端事实推导，不在前端编造结论：
//   准备中  自动做就绪检查 + 生成预检（对应原「查看就绪」「生成预检」），无需逐格点击；
//   待确认  只给一张人话确认卡：「在哪台机器的哪个目录、用哪个 Agent 预设执行」+ 唯一主按钮
//           「确认，开始运行」。不摆预检 ID / 计划摘要 / 基线 / 预设版本 / 预检变化；
//   运行中  确认后自动 dispatch（confirmed=true，带预检凭据与摘要）+ 投递首条指令
//           （带自动补投的既有接口），深色终端日志区 + 「停止」（走既有 StopRun）；
//   待验收  运行结束（run.active=false）后列出验收标准：验收通过 → 已完成；打回 → 待确认
//           （打回后清掉已用掉的预检，自动重新检查，再确认可跑下一轮，走既有 retry 接口）；
//   已完成  task.state === "accepted"。
//
// 阻断（NODE_IDENTITY_UNVERIFIED / TOOL_UNVERIFIED / BOT_DISABLED …）给出人话原因与
// 一键修复（节点观测 / 启用预设），修好后自动重查；不认识的码只如实显示，不编造动作。
// 首单默认只有一条执行安排，主流程里不出现「分工」层；多分工只在「技术详情」里留了
// 一个添加入口（`data-hook="add-assignment"`），复杂编排本轮不做。
//
// 所有写动作只走既有接口（createPreflight / dispatch / retryAssignment /
// deliverFirstInstruction / stopRun / decideAcceptance / nodeCheck / updateBot），
// 带页面读到的修订（If-Match）与幂等键（由 client 负责），不改任何后端契约。

import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import type {
  AcceptanceReviewView,
  AssignmentView,
  BindingView,
  BlockerView,
  BotView,
  DispatchView,
  FirstInstructionDeliveryView,
  LuWuClient,
  NodeView,
  PreflightView,
  RepositoryView,
  RunView,
  StopRunResult,
  TaskView,
  TerminalSessionView,
} from "../../api/client";
import { TerminalPane } from "../../terminal/TerminalPane";
import { useBusinessEvents } from "../events/eventBus";
import { Alert, describeError, useAction } from "../ui/controls";
import { firstInstructionReasonLabel } from "./AssignmentPanel";

/** FlowStage 是界面上的五段状态（外加准备中 / 已关闭）。 */
export type FlowStage = "loading" | "checking" | "blocked" | "confirm" | "starting" | "running" | "review" | "done" | "closed";

export type TaskFlowProps = {
  client: LuWuClient;
  taskId: string;
  /** 任务所属项目已归档：只读说明，不给写入口。 */
  projectArchived?: boolean;
  /** 打开详细工作台（完整的分工 / 证据 / 验收面板）。 */
  onOpenAdvanced?: () => void;
  /** 打开任务详情页（终端与四类状态）。 */
  onOpenDetail?: (taskId: string) => void;
  /** 写动作或事件刷新之后通知外层（任务列表同步刷新）。 */
  onChanged?: () => void;
  /** 预留钩子：多分工编排（本轮不做）。传了才渲染「添加分工」入口。 */
  onAddAssignment?: () => void;
};

/** 阻断码 → 人话原因。未收录的码不编造含义，回退到服务端给的 message。 */
const BLOCKER_TEXT: Record<string, string> = {
  TASK_NOT_STARTABLE: "这个任务现在的状态不能开始新的执行",
  TASK_HAS_NO_REQUIRED_ACCEPTANCE_ITEM: "任务还没有必需的验收标准",
  BOT_DISABLED: "选中的 Agent 预设已停用",
  BOT_ARCHIVED: "选中的 Agent 预设已归档",
  BOT_HAS_NO_VERSION: "选中的 Agent 预设还没有可用版本",
  TOOL_NOT_ALLOWED_FOR_BOT: "这个 Agent 预设不允许使用它配置的编程工具",
  TOOL_UNVERIFIED: "机器上的 Agent 工具还没核实可用",
  TOOL_UNAVAILABLE: "机器上找不到配置的 Agent 工具",
  BINDING_REQUIRED: "还没指定在哪台机器的哪个目录执行",
  BINDING_NOT_CONFIRMED: "目标目录还没人工核对确认",
  BINDING_PATH_OUT_OF_BOUNDS: "目标目录不在机器允许的范围内",
  BINDING_ARCHIVED: "目标目录（仓库绑定）已归档",
  NODE_ARCHIVED: "目标机器已归档",
  NODE_IDENTITY_UNVERIFIED: "还没核实这台机器的身份",
  NODE_CAPABILITY_REJECTED: "机器上报的能力信息还没被信任",
  WORKTREE_PATH_OCCUPIED: "目标工作树目录已被另一个执行占用",
  WORKTREE_PATH_OUT_OF_BOUNDS: "工作树目录超出机器允许的范围",
  WORKTREE_OVERLAPS_MAIN_COPY: "工作树目录和主副本重叠",
  PREREQUISITE_UNSATISFIED: "前置条件还没满足",
  DEPENDENCY_CYCLE: "前置条件形成了循环",
  SENSITIVE_MATERIAL_UNAUTHORIZED: "有敏感资料还没有授权读取",
  MATERIAL_NOT_AUTHORIZED: "有资料没有授权读取",
  MATERIAL_CONTENT_UNREADABLE: "有资料的内容读不出来",
  MATERIAL_ARCHIVED: "有资料已归档",
  REQUIRED_INPUT_OVER_BUDGET: "必需资料超出了上下文预算",
  BASELINE_INVALID: "仓库基线无效",
};

/** blockerHumanText 给出阻断项的人话原因；未收录的码回退服务端 message，不编造。 */
export function blockerHumanText(blocker: BlockerView): string {
  const known = BLOCKER_TEXT[blocker.code];
  if (known) return known;
  return blocker.message?.trim() || blocker.code;
}

/** stageLabel 是五段状态的中文短标签。 */
export function stageLabel(stage: FlowStage): string {
  switch (stage) {
    case "checking":
      return "准备中";
    case "blocked":
      return "需要先处理";
    case "confirm":
      return "待确认";
    case "starting":
      return "启动中";
    case "running":
      return "运行中";
    case "review":
      return "待验收";
    case "done":
      return "已完成";
    case "closed":
      return "已关闭";
    default:
      return "";
  }
}

/** latestRunOf 从执行摘要里挑出「此刻」那一次：有活跃执行就是它，否则取尝试序号最大的。 */
function pickRunSummary<T extends { run_id: string; active: boolean; attempt_no?: number }>(runs: T[]): T | null {
  if (runs.length === 0) return null;
  const active = runs.find((item) => item.active);
  if (active) return active;
  return [...runs].sort((a, b) => (b.attempt_no ?? 0) - (a.attempt_no ?? 0))[0] ?? null;
}

/** deliveredOf 判断首条指令是否已经发出去（只看服务端给出的字段，不猜）。 */
function deliveredOf(run: RunView | null, delivery: FirstInstructionDeliveryView | null): boolean {
  if (delivery?.sent === true) return true;
  const fi = run?.first_instruction;
  if (!fi) return false;
  if (fi.sent_at != null) return true;
  // 服务端给出的投递记录状态只有 claimed / acknowledged / unknown：
  // 只有 acknowledged 才说明这条指令已被确认收到。
  return fi.state === "acknowledged";
}

/** runLogLines 把运行的现场翻译成几行可读日志（不编造工具输出，只报服务端事实）。 */
export function runLogLines(
  run: RunView | null,
  delivery: FirstInstructionDeliveryView | null,
  botName: string,
  toolName: string,
): string[] {
  if (!run) return [];
  const lines: string[] = [];
  const branch = run.worktree?.branch ? `（分支 ${run.worktree.branch}）` : "";
  lines.push(`[luwu] 第 ${run.attempt_no} 次执行${run.worktree?.canonical_path ? ` · ${run.worktree.canonical_path}` : ""}${branch}`);
  if (deliveredOf(run, delivery)) {
    lines.push(`[luwu] 首条指令已投递，交给「${botName}」`);
  } else if (run.first_instruction?.claimed) {
    const reasons = run.first_instruction.last_check?.reasons ?? [];
    const why = reasons.map(firstInstructionReasonLabel).filter((text) => text !== "").join("、");
    lines.push(`[luwu] 首条指令已登记投递，等待会话就绪${why ? `：${why}` : ""}`);
  } else {
    const reasons = delivery?.reasons ?? run.first_instruction?.last_check?.reasons ?? [];
    const why = reasons.map(firstInstructionReasonLabel).filter((text) => text !== "").join("、");
    lines.push(`[luwu] 首条指令尚未投递${why ? `：${why}` : ""}`);
  }
  const started = delivery?.work_started_reported === true || run.first_instruction?.work_started_reported === true;
  if (started) lines.push(`[${toolName || "agent"}] Agent 已开始工作`);
  if (run.isolated) lines.push("[luwu] 这次执行已被隔离：现场保留，等人工核对");
  if (!run.active) lines.push("[luwu] 本轮工作结束，停下来等你验收");
  return lines;
}

const LOG_STYLE: React.CSSProperties = {
  background: "var(--terminal-bg)",
  color: "var(--terminal-ink)",
  border: "1px solid var(--terminal-rule)",
  borderRadius: 8,
  padding: "12px 14px",
  fontFamily: "var(--mono)",
  fontSize: 12,
  lineHeight: 1.7,
  minHeight: 150,
  maxHeight: 360,
  overflow: "auto",
  whiteSpace: "pre-wrap",
  margin: 0,
};

/** AssignmentRef 是页面要用到的最小执行安排字段（完整视图或任务里的摘要都够用）。 */
type AssignmentRef = {
  id: string;
  bot_id: string;
  binding_id?: string | null;
  revision?: number;
};

export function TaskFlow(props: TaskFlowProps): JSX.Element {
  const { client, taskId } = props;
  const projectArchived = props.projectArchived === true;

  const [task, setTask] = useState<TaskView | null>(null);
  const [assignment, setAssignment] = useState<AssignmentView | null>(null);
  const [run, setRun] = useState<RunView | null>(null);
  const [preflight, setPreflight] = useState<PreflightView | null>(null);
  const [blockers, setBlockers] = useState<BlockerView[] | null>(null);
  const [review, setReview] = useState<AcceptanceReviewView | null>(null);
  const [delivery, setDelivery] = useState<FirstInstructionDeliveryView | null>(null);
  const [deliveryError, setDeliveryError] = useState<string | null>(null);
  const [stopResult, setStopResult] = useState<StopRunResult | null>(null);
  const [session, setSession] = useState<TerminalSessionView | null>(null);
  const [checkError, setCheckError] = useState<string | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [starting, setStarting] = useState(false);
  const [bots, setBots] = useState<BotView[]>([]);
  const [bindings, setBindings] = useState<BindingView[]>([]);
  const [repositories, setRepositories] = useState<RepositoryView[]>([]);
  const [nodes, setNodes] = useState<NodeView[]>([]);

  const loadRef = useRef(0);
  const checkRef = useRef(0);
  const checkingRef = useRef(false);
  const runIdRef = useRef<string | null>(null);
  const onChangedRef = useRef(props.onChanged);
  onChangedRef.current = props.onChanged;

  const startAction = useAction();
  const stopAction = useAction();
  const acceptAction = useAction();
  const rejectAction = useAction();
  const fixAction = useAction();
  const redeliverAction = useAction();

  // 执行安排：优先用完整视图（带 runs），读不到就用任务里的摘要。
  const ref: AssignmentRef | null = useMemo(() => {
    if (assignment) return { id: assignment.id, bot_id: assignment.bot_id, binding_id: assignment.binding_id, revision: assignment.revision };
    const first = task?.assignments?.[0];
    if (!first) return null;
    return { id: first.id, bot_id: first.bot_id, binding_id: first.binding_id, revision: first.revision };
  }, [assignment, task]);
  const refId = ref?.id ?? "";
  const refRevision = ref?.revision;

  const load = useCallback(async () => {
    const ticket = ++loadRef.current;
    try {
      const loadedTask = await client.getTask(taskId);
      if (ticket !== loadRef.current) return;
      const [botList, bindingList, repoList, nodeList] = await Promise.all([
        typeof client.listBots === "function"
          ? client.listBots(loadedTask.project_id).catch(() => [] as BotView[])
          : Promise.resolve([] as BotView[]),
        typeof client.listBindings === "function"
          ? client.listBindings(loadedTask.project_id).catch(() => [] as BindingView[])
          : Promise.resolve([] as BindingView[]),
        typeof client.listRepositories === "function"
          ? client.listRepositories(loadedTask.project_id).catch(() => [] as RepositoryView[])
          : Promise.resolve([] as RepositoryView[]),
        typeof client.listNodes === "function" ? client.listNodes().catch(() => [] as NodeView[]) : Promise.resolve([] as NodeView[]),
      ]);
      if (ticket !== loadRef.current) return;

      let asg: AssignmentView | null = null;
      const first = (loadedTask.assignments ?? [])[0];
      if (first && typeof client.getAssignment === "function") {
        try {
          asg = await client.getAssignment(first.id);
        } catch {
          asg = null;
        }
      }
      if (ticket !== loadRef.current) return;

      // 最新一次执行：有活跃的就是它，否则取尝试序号最大的那条历史。
      let runView: RunView | null = null;
      const summaries = Array.isArray(asg?.runs) ? asg?.runs ?? [] : [];
      const picked = pickRunSummary(summaries);
      const targetRunId = picked?.run_id ?? runIdRef.current ?? null;
      if (targetRunId && typeof client.getRun === "function") {
        try {
          runView = await client.getRun(targetRunId);
        } catch {
          runView = null;
        }
      }
      if (ticket !== loadRef.current) return;
      runIdRef.current = runView?.run_id ?? null;

      // 待验收时才读验收视图。打回后的状态（rejected）要重新检查，不读。
      const inReview =
        runView !== null &&
        !runView.active &&
        loadedTask.state !== "rejected" &&
        loadedTask.state !== "accepted" &&
        loadedTask.state !== "cancelled";
      let reviewView: AcceptanceReviewView | null = null;
      if (inReview && typeof client.acceptanceReview === "function") {
        try {
          reviewView = await client.acceptanceReview(taskId);
        } catch {
          reviewView = null;
        }
      }
      if (ticket !== loadRef.current) return;

      // 运行中才找绑定的终端会话（严格核对绑定到本任务）。
      let boundSession: TerminalSessionView | null = null;
      if (runView?.active && typeof client.listTerminalSessions === "function") {
        try {
          const sessions = await client.listTerminalSessions();
          const hit = (Array.isArray(sessions) ? sessions : []).find(
            (item) => item?.session_id && item.binding?.task_id === taskId,
          );
          if (hit && typeof client.getTerminalSession === "function") {
            const full = await client.getTerminalSession(hit.session_id);
            if (full?.session_id === hit.session_id && full.binding?.task_id === taskId) boundSession = full;
          }
        } catch {
          boundSession = null;
        }
      }
      if (ticket !== loadRef.current) return;

      setTask(loadedTask);
      setBots(Array.isArray(botList) ? botList : []);
      setBindings(Array.isArray(bindingList) ? bindingList : []);
      setRepositories(Array.isArray(repoList) ? repoList : []);
      setNodes(Array.isArray(nodeList) ? nodeList : []);
      setAssignment(asg);
      setRun(runView);
      setReview(reviewView);
      setSession(boundSession);
      setLoadError(null);
      onChangedRef.current?.();
    } catch (err) {
      if (ticket !== loadRef.current) return;
      setLoadError(describeError(err));
    }
  }, [client, taskId]);

  useEffect(() => {
    setTask(null);
    setAssignment(null);
    setRun(null);
    setPreflight(null);
    setBlockers(null);
    setReview(null);
    setDelivery(null);
    setDeliveryError(null);
    setStopResult(null);
    setSession(null);
    setCheckError(null);
    setLoadError(null);
    setStarting(false);
    runIdRef.current = null;
    checkingRef.current = false;
    checkRef.current += 1;
    void load();
    return () => {
      loadRef.current += 1;
      checkRef.current += 1;
      checkingRef.current = false;
    };
  }, [load]);

  // 业务事件到达时静默重读（运行 / 执行安排 / 任务 / 终端）。
  useBusinessEvents(() => {
    void load();
  }, ["run.", "assignment.", "task.", "terminal.", "fact."]);

  const writesClosed =
    projectArchived || task?.state === "archived" || task?.archived_at != null || task?.state === "cancelled" || task?.state === "accepted";
  const reviewStage =
    task !== null && task.state !== "rejected" && task.state !== "accepted" && run !== null && !run.active;
  const needsCheck =
    task !== null &&
    task.state !== "accepted" &&
    task.state !== "cancelled" &&
    task.state !== "archived" &&
    task.archived_at == null &&
    !projectArchived &&
    !starting &&
    refId !== "" &&
    !(run?.active === true) &&
    !reviewStage &&
    blockers === null &&
    preflight === null &&
    !checkError;

  // 自动检查：就绪预演 + 生成预检（只在「准备中」那一段发生，不重复建预检）。
  const runCheck = useCallback(async () => {
    if (refId === "" || checkingRef.current) return;
    checkingRef.current = true;
    const ticket = ++checkRef.current;
    setCheckError(null);
    try {
      let found: BlockerView[] = [];
      if (typeof client.assignmentReadiness === "function") {
        const readiness = await client.assignmentReadiness(refId);
        if (ticket !== checkRef.current) return;
        found = Array.isArray(readiness?.blockers) ? readiness.blockers : [];
        if (found.length === 0 && readiness && readiness.ready === false) {
          found = Array.isArray(readiness.plan?.blockers) ? readiness.plan.blockers : [];
          if (found.length === 0) found = [{ code: "NOT_READY", message: readiness.note || "环境还没准备好" }];
        }
      }
      if (found.length > 0) {
        setBlockers(found);
        return;
      }
      if (typeof client.createPreflight !== "function") {
        setCheckError("当前界面还不能生成执行计划：缺少预检接口。");
        return;
      }
      if (refRevision === undefined) {
        setCheckError("还没读到这次执行的修订，无法生成执行计划。");
        return;
      }
      const created = await client.createPreflight(refId, {}, refRevision);
      if (ticket !== checkRef.current) return;
      const pfBlockers = Array.isArray(created?.plan?.blockers) ? created.plan.blockers : [];
      if (pfBlockers.length > 0) {
        setBlockers(pfBlockers);
        return;
      }
      if (created?.verdict && created.verdict !== "ready") {
        setBlockers([{ code: "NOT_READY", message: `执行计划还没就绪（${created.verdict}）` }]);
        return;
      }
      setPreflight(created);
    } catch (err) {
      if (ticket === checkRef.current) setCheckError(describeError(err));
    } finally {
      if (ticket === checkRef.current) checkingRef.current = false;
    }
  }, [client, refId, refRevision]);

  useEffect(() => {
    if (!needsCheck) return;
    void runCheck();
  }, [needsCheck, runCheck]);

  // 运行中兜底轮询：即使业务事件没到，也能在两三秒内看到结束。
  useEffect(() => {
    if (run?.active !== true) return;
    const timer = setInterval(() => {
      void load();
    }, 2500);
    return () => clearInterval(timer);
  }, [run?.active, load]);

  const resetCheck = useCallback(() => {
    setBlockers(null);
    setPreflight(null);
    setCheckError(null);
  }, []);

  // ---- 现在处在哪一段：全部由服务端事实推导 ----
  const stage: FlowStage = (() => {
    if (!task) return "loading";
    if (task.state === "accepted") return "done";
    if (task.state === "cancelled" || task.state === "archived" || task.archived_at != null || projectArchived) return "closed";
    if (starting) return "starting";
    if (!ref) return "blocked";
    if (run?.active) return "running";
    if (run && !run.active && task.state !== "rejected") return "review";
    if (blockers !== null) return "blocked";
    if (preflight !== null) return "confirm";
    return "checking";
  })();

  // ---- 可读名字：仓库 → 机器 · 目录 与 Agent 预设 ----
  const binding = bindings.find((item) => item.id === ref?.binding_id) ?? null;
  const bot = bots.find((item) => item.id === ref?.bot_id) ?? null;
  const planNode = preflight?.plan?.node ?? null;
  const planBinding = preflight?.plan?.binding ?? null;
  const planBot = preflight?.plan?.bot ?? null;
  const repoLabel = (planBinding?.logical_key ?? repositories.find((item) => item.id === binding?.repo_id)?.logical_key ?? "").trim();
  const nodeName = (planNode?.display_name ?? nodes.find((item) => item.id === binding?.node_id)?.display_name ?? "").trim();
  const execPath = (planBinding?.canonical_path ?? binding?.canonical_path ?? "").trim();
  const botName = (planBot?.name ?? bot?.name ?? "").trim() || "Agent";
  const toolName = (bot?.current_version?.config?.tool?.name ?? "").trim();

  // ---- 动作 ----
  const start = () =>
    void startAction.run(async () => {
      if (!preflight || refId === "") return;
      const previous = run;
      setStarting(true);
      try {
        let reserved: DispatchView;
        if (previous) {
          // 打回后再跑一轮：旧执行已经结束，走既有「带预检重试」接口。
          reserved = await client.retryAssignment(
            refId,
            {
              old_run_id: previous.run_id,
              preflight_id: preflight.preflight_id,
              plan_digest: preflight.plan_digest,
              confirmed: true,
            },
            refRevision,
          );
        } else {
          reserved = await client.dispatch(
            refId,
            { preflight_id: preflight.preflight_id, plan_digest: preflight.plan_digest, confirmed: true },
            refRevision,
          );
        }
        // 预检凭据已用掉：清掉本地那份，避免再次派发拿旧凭据。
        setPreflight(null);
        setBlockers(null);
        setStopResult(null);
        setDelivery(null);
        setDeliveryError(null);
        runIdRef.current = reserved.run_id;
        // 投递首条指令：沿用既有的首条指令投递接口（被拒时如实说明，可手动重投）。
        if (typeof client.deliverFirstInstruction === "function") {
          try {
            const result = await client.deliverFirstInstruction(reserved.run_id);
            setDelivery(result.delivery);
            if (result.run) setRun(result.run);
          } catch (err) {
            setDeliveryError(describeError(err));
          }
        }
        await load();
      } finally {
        setStarting(false);
      }
    });

  const stop = () =>
    void stopAction.run(async () => {
      if (!run) return;
      const result = await client.stopRun(run.run_id, {
        action: "terminate",
        reason: "在运行中点了停止",
        revision: run.revision,
      });
      setStopResult(result);
      await load();
    });

  const redeliver = () =>
    void redeliverAction.run(async () => {
      if (!run || typeof client.deliverFirstInstruction !== "function") return;
      const result = await client.deliverFirstInstruction(run.run_id);
      setDelivery(result.delivery);
      setDeliveryError(null);
      if (result.run) setRun(result.run);
      await load();
    });

  const accept = () =>
    void acceptAction.run(async () => {
      if (!task) return;
      const token = review?.review_token ?? review?.review?.review_token ?? "";
      const result = await client.decideAcceptance(
        task.id,
        { decision: "pass", reason: "验收通过", ...(token ? { review_token: token } : {}) },
        task.revision,
      );
      setTask((prev) => (prev ? { ...prev, state: result.taskState || "accepted" } : prev));
      await load();
    });

  const reject = () =>
    void rejectAction.run(async () => {
      if (!task) return;
      await client.decideAcceptance(
        task.id,
        { decision: "reject", reason: "验收未通过：请按验收标准再改一轮" },
        task.revision,
      );
      // 打回 → 回到「待确认」：已用掉的预检与本次运行现场清空，自动重新检查。
      setPreflight(null);
      setBlockers(null);
      setCheckError(null);
      setReview(null);
      setRun(null);
      setStopResult(null);
      setDelivery(null);
      setDeliveryError(null);
      runIdRef.current = null;
      await load();
    });

  const nodeIdFor = useCallback(
    (blocker: BlockerView): string | null => {
      const fromDetails = blocker.details?.node_id;
      if (typeof fromDetails === "string" && fromDetails !== "") return fromDetails;
      if (planNode?.node_id) return planNode.node_id;
      return binding?.node_id ?? null;
    },
    [binding?.node_id, planNode?.node_id],
  );

  /** 一键修复：只给真实能修的动作；修完重新读一遍并重新检查。 */
  const fixesFor = (blocker: BlockerView): { label: string; run: () => void }[] => {
    if (writesClosed) return [];
    switch (blocker.code) {
      case "NODE_IDENTITY_UNVERIFIED":
      case "TOOL_UNVERIFIED":
      case "TOOL_UNAVAILABLE": {
        const nodeId = nodeIdFor(blocker);
        if (nodeId && typeof client.nodeCheck === "function") {
          return [
            {
              label: "重新检查这台机器",
              run: () =>
                void fixAction.run(async () => {
                  await client.nodeCheck(nodeId, { mode: "probe" });
                  await load();
                  resetCheck();
                }),
            },
          ];
        }
        return [];
      }
      case "BOT_DISABLED": {
        const detailBot = blocker.details?.bot_id;
        const botId = typeof detailBot === "string" && detailBot !== "" ? detailBot : ref?.bot_id ?? "";
        const target = bots.find((item) => item.id === botId);
        if (target && typeof client.updateBot === "function") {
          return [
            {
              label: "启用这个 Agent 预设",
              run: () =>
                void fixAction.run(async () => {
                  await client.updateBot(target.id, { enabled: true }, target.revision);
                  await load();
                  resetCheck();
                }),
            },
          ];
        }
        return [];
      }
      case "PREFLIGHT_UNUSABLE":
        return [{ label: "重新检查", run: resetCheck }];
      default:
        return [];
    }
  };

  if (loadError && !task) {
    return (
      <div className="panel" role="region" aria-label={`任务 ${taskId}`}>
        <Alert message={loadError} />
      </div>
    );
  }
  if (!task) {
    return <p className="label loading-line">正在读取任务……</p>;
  }

  const whereLine = [repoLabel, nodeName].filter((text) => text !== "").join(" → ");
  const logLines = runLogLines(run, delivery, botName, toolName);
  const firstInstructionNeedsDelivery = run !== null && run.first_instruction?.claimed !== true;
  const deliveryVerdictText = (() => {
    if (deliveryError) return `首条指令投递失败：${deliveryError}`;
    if (!delivery) return null;
    if (delivery.sent) return null;
    const reasons = (delivery.reasons ?? []).map(firstInstructionReasonLabel).filter((text) => text !== "").join("、");
    const verdict =
      delivery.verdict === "not_ready"
        ? "会话还没就绪"
        : delivery.verdict === "already_delivered"
          ? "模板启动时已经带走了首条消息"
          : delivery.verdict;
    const parts = [verdict, reasons].filter((text) => text && text !== "").join("：");
    return `首条指令还没投递：${parts || delivery.verdict || "原因待服务端确认"}`;
  })();

  const acceptable = review ? review.review?.acceptable !== false : true;
  const reviewBlockers = review?.review?.blockers ?? [];

  return (
    <div className="panel" role="region" aria-label={`任务 ${task.title}`}>
      <div className="panel__head">
        <div style={{ minWidth: 0 }}>
          <div className="row__headline">
            <h3 className="panel__title">{task.title}</h3>
            <span className="badge">{stageLabel(stage)}</span>
          </div>
          <p className="task__goal">{task.goal}</p>
        </div>
        {props.onOpenDetail && (
          <div className="row__actions">
            <button type="button" className="button button--quiet" onClick={() => props.onOpenDetail?.(task.id)}>
              详情与终端
            </button>
          </div>
        )}
      </div>

      {stage !== "closed" && stage !== "done" && (
        <dl className="facts">
          <div style={{ display: "contents" }}>
            <dt>在哪执行</dt>
            <dd>{whereLine !== "" || execPath !== "" ? `${whereLine}${execPath ? ` · ${execPath}` : ""}` : "还没带出执行位置（见下方提示）"}</dd>
          </div>
          <div style={{ display: "contents" }}>
            <dt>用哪个 Agent</dt>
            <dd>{botName}</dd>
          </div>
        </dl>
      )}

      {loadError && <Alert message={loadError} />}

      {/* ------------------------------------------------------ 准备中 */}
      {stage === "checking" && (
        <section className="section" aria-label="准备中">
          {checkError ? (
            <>
              <Alert message={checkError} />
              <button type="button" className="button" onClick={resetCheck}>
                重新检查
              </button>
            </>
          ) : (
            <p className="label loading-line" role="status">
              正在检查仓库、机器与 Agent 是否就绪，并生成执行计划…
            </p>
          )}
        </section>
      )}

      {/* ------------------------------------------------------ 阻断：人话原因 + 一键修复 */}
      {stage === "blocked" && (
        <section className="section" aria-label="开始前需要先处理">
          {!ref ? (
            <>
              <h4 className="section__title">这个任务还没有执行安排</h4>
              <p className="label section__note">先在详细工作台添加一条执行安排，再回来开始。</p>
              {props.onOpenAdvanced && (
                <button type="button" className="button" onClick={props.onOpenAdvanced}>
                  打开详细工作台
                </button>
              )}
            </>
          ) : (
            <>
              <h4 className="section__title">开始前需要先处理这几件事</h4>
              <ul className="blockers" aria-label="需要先处理的原因">
                {(blockers ?? []).map((blocker, index) => {
                  const human = blockerHumanText(blocker);
                  const fixes = fixesFor(blocker);
                  return (
                    <li key={`${blocker.code}-${index}`}>
                      <strong>{human}</strong>
                      {blocker.message && blocker.message !== human && (
                        <span className="label"> — {blocker.message}</span>
                      )}
                      <span className="label mono"> （{blocker.code}）</span>
                      {fixes.length > 0 && (
                        <span className="blockers__actions">
                          {fixes.map((fix) => (
                            <span className="blockers__action" key={fix.label}>
                              <button type="button" className="button button--sm" disabled={fixAction.busy} onClick={fix.run}>
                                {fix.label}
                              </button>
                            </span>
                          ))}
                        </span>
                      )}
                    </li>
                  );
                })}
              </ul>
              <Alert message={fixAction.error} />
              <div className="form-row">
                <button type="button" className="button" disabled={fixAction.busy} onClick={resetCheck}>
                  重新检查
                </button>
                {props.onOpenAdvanced && (
                  <button type="button" className="button button--quiet" onClick={props.onOpenAdvanced}>
                    打开详细工作台
                  </button>
                )}
              </div>
            </>
          )}
        </section>
      )}

      {/* ------------------------------------------------------ 启动中 */}
      {stage === "starting" && (
        <p className="label loading-line" role="status">
          正在开始运行……
        </p>
      )}

      {/* ------------------------------------------------------ 待确认：只有一张人话确认卡 */}
      {stage === "confirm" && (
        <section className="section" aria-label="确认执行">
          <div className="result">
            <p className="result__headline">环境已检查通过，确认后开始运行</p>
            <p>
              将在 <strong>{nodeName || "目标机器"}</strong> 的 <span className="mono">{execPath || "目标目录"}</span> 目录，用「
              {botName}」执行。完成后会停下来等你验收。
            </p>
            <div className="form-row" style={{ marginTop: 10 }}>
              <button type="button" className="button button--primary" disabled={startAction.busy} onClick={start}>
                确认，开始运行
              </button>
            </div>
          </div>
          <Alert message={startAction.error} />
          {startAction.error && (
            <div className="form-row">
              <button
                type="button"
                className="button button--quiet"
                onClick={() => {
                  startAction.clear();
                  resetCheck();
                }}
              >
                重新检查
              </button>
            </div>
          )}
        </section>
      )}

      {/* ------------------------------------------------------ 运行中 */}
      {stage === "running" && (
        <section className="section" aria-label="运行中">
          <div className="panel__head">
            <h4 className="section__title">终端</h4>
            <span className="label">Agent 正在{nodeName ? ` ${nodeName} ` : ""}工作；完成后会停下来等你验收</span>
          </div>
          <div role="log" aria-label="终端日志">
            {session ? (
              <TerminalPane
                key={session.session_id}
                client={client}
                sessionId={session.session_id}
                displayName={session.display_name}
                control={session.control}
                automaticInput={false}
              />
            ) : (
              <pre style={LOG_STYLE}>{logLines.join("\n") || "等待输出…"}</pre>
            )}
          </div>
          {deliveryVerdictText && (
            <p className="label" role="status">
              {deliveryVerdictText}
            </p>
          )}
          <Alert message={redeliverAction.error} />
          <div className="form-row" role="group" aria-label="运行控制" style={{ marginTop: 10 }}>
            <button type="button" className="button" disabled={stopAction.busy} onClick={stop}>
              停止
            </button>
            {firstInstructionNeedsDelivery && typeof client.deliverFirstInstruction === "function" && (
              <button type="button" className="button button--quiet" disabled={redeliverAction.busy} onClick={redeliver}>
                重新投递首条指令
              </button>
            )}
          </div>
          <Alert message={stopAction.error} />
          {stopResult && (
            <p className="label" role="status">
              {stopResult.already_ended
                ? "这次运行此前已经结束，没有新的停止请求。"
                : stopResult.released
                  ? "已停止运行。"
                  : "已请求停止；是否已释放以服务端核对结果为准。"}
            </p>
          )}
        </section>
      )}

      {/* ------------------------------------------------------ 待验收 */}
      {stage === "review" && (
        <section className="section" aria-label="验收">
          <h4 className="section__title">本轮已结束，等你验收</h4>
          <ul className="items" aria-label="验收标准">
            {task.acceptance_items.map((item) => (
              <li className="items__row" key={item.item_id}>
                <span className={`tick tick--${item.required ? "ok" : "off"}`} aria-hidden="true" />
                <span className="items__text">{item.text}</span>
                <span className="items__method">{item.required ? "必需" : "可选"}</span>
              </li>
            ))}
          </ul>
          {review && !acceptable && (
            <div role="note">
              <p className="label">还不能验收通过，先把下面这些处理好：</p>
              <ul className="blockers" aria-label="还不能通过的原因">
                {reviewBlockers.map((blocker, index) => (
                  <li key={`${blocker.code}-${index}`}>
                    <strong>{blockerHumanText(blocker)}</strong>
                    <span className="label"> — {blocker.message}</span>
                    <span className="label mono"> （{blocker.code}）</span>
                  </li>
                ))}
              </ul>
              {reviewBlockers.length === 0 && <p className="label">验收视图判定还没满足：{review.review?.acceptable === false ? "还有必需项未满足" : "原因见详细验收面板"}。</p>}
              {props.onOpenAdvanced && (
                <button type="button" className="button button--sm" onClick={props.onOpenAdvanced}>
                  去详细验收面板
                </button>
              )}
            </div>
          )}
          <div className="form-row" role="group" aria-label="验收决定" style={{ marginTop: 10 }}>
            <button
              type="button"
              className="button button--primary"
              disabled={acceptAction.busy || rejectAction.busy || (review !== null && !acceptable)}
              onClick={accept}
            >
              验收通过
            </button>
            <button type="button" className="button" disabled={acceptAction.busy || rejectAction.busy} onClick={reject}>
              打回
            </button>
          </div>
          <Alert message={acceptAction.error} />
          <Alert message={rejectAction.error} />
          {stopResult && (
            <p className="label" role="status">
              {stopResult.already_ended ? "这次运行此前已经结束。" : stopResult.released ? "已停止运行。" : "已请求停止。"}
            </p>
          )}
        </section>
      )}

      {/* ------------------------------------------------------ 已完成 */}
      {stage === "done" && (
        <section className="section" aria-label="已完成">
          <div className="result">
            <p className="result__headline">✓ 已完成，验收通过</p>
            <ul className="items" aria-label="验收标准">
              {task.acceptance_items.map((item) => (
                <li className="items__row" key={item.item_id}>
                  <span className="tick tick--ok" aria-hidden="true" />
                  <span className="items__text">{item.text}</span>
                  <span className="items__method">{item.required ? "必需" : "可选"}</span>
                </li>
              ))}
            </ul>
          </div>
        </section>
      )}

      {/* ------------------------------------------------------ 已关闭（取消 / 归档） */}
      {stage === "closed" && (
        <p className="label section__note" role="note">
          {task.state === "cancelled"
            ? "任务已取消：不能再开始新的执行。"
            : "任务或项目已归档：只读，恢复后才能继续。"}
        </p>
      )}

      {/* ------------------------------------------------------ 技术详情（折叠；工程字段与人话主流程分开） */}
      <details style={{ marginTop: 14 }}>
        <summary className="label">技术详情</summary>
        <dl className="facts">
          <div style={{ display: "contents" }}>
            <dt>任务 ID</dt>
            <dd className="mono">{task.id}</dd>
          </div>
        </dl>
        <div className="form-row" style={{ marginTop: 8 }}>
          {props.onOpenAdvanced && (
            <button type="button" className="button button--sm button--quiet" onClick={props.onOpenAdvanced}>
              打开详细工作台
            </button>
          )}
          <button
            type="button"
            className="button button--sm button--quiet"
            data-hook="add-assignment"
            disabled={!props.onAddAssignment}
            title="多分工编排将在后续版本支持"
            onClick={() => props.onAddAssignment?.()}
          >
            添加分工（后续版本）
          </button>
        </div>
      </details>
    </div>
  );
}
