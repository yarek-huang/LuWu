// 一条分工的工作台：就绪预演、预检、派发确认、交付登记与复核、运行状态、核对、
// 隔离与重试。
//
// 生命周期拆成四个阶段（步进器切换），一次只摊开当前这一步的表单，不再把派发、
// 交付、运行与高危处置全堆在一张长卡片里。高危操作（隔离、带预检重试）收进
// 「运行与核对」底部独立的危险区，并且各自要求显式确认。每一步仍然只走既有接口：
//   * 预检绑定到分工修订（If-Match），就绪只是提醒，不启动任何东西；
//   * 派发必须带预检凭据与计划摘要，且由人勾选确认；派发成功把 run_id 自动带进
//     「运行与核对」阶段；
//   * 隔离要第二次确认风险，隔离不释放名额、不清理现场；
//   * 重试只在旧执行已被证明结束之后成立，服务端自己会拒。

import { useCallback, useEffect, useRef, useState } from "react";

import type {
  AssignmentInput,
  AssignmentRunSummaryView,
  AssignmentView,
  BindingView,
  BlockerView,
  BotView,
  DeliveryView,
  DispatchView,
  FirstInstructionDeliveryView,
  IsolationResultView,
  LuWuClient,
  PreflightView,
  PrerequisiteInput,
  ReadinessView,
  ReconciliationView,
  RepositoryView,
  RunStopAction,
  RunView,
  RunWorktreeCleanupResult,
  RunWorktreeStatus,
  StopRunResult,
} from "../../api/client";
import { useBusinessEvents } from "../events/eventBus";
import type { PeekTarget } from "../peek/EntityPeekDrawer";
import {
  Alert,
  CheckField,
  ConfirmDialog,
  CopyButton,
  Drawer,
  EntityChip,
  Field,
  Facts,
  InfoTip,
  Select,
  TextArea,
  TextInput,
  describeError,
  formatTime,
  useAction,
} from "../ui/controls";

export type AssignmentPanelProps = {
  client: LuWuClient;
  assignmentId: string;
  /** 本项目 Bot 列表：把分工的 bot_id 解析成可读的 Bot 名字。 */
  bots: BotView[];
  repositories: RepositoryView[];
  bindings: BindingView[];
  /** 本任务的其他分工：给「分工前置条件」上游下拉提供候选。 */
  siblingAssignments?: { id: string; goal?: string; required?: boolean }[];
  /** 所属任务的状态：已归档的任务不允许再移除分工（#83）。 */
  taskState?: string;
  /**
   * 所属任务是否已归档（统一判据：state === "archived" || archived_at != null，#89）。
   * 传了就以它为准，没传时退回 taskState === "archived"。
   */
  taskArchived?: boolean;
  /** 所属项目是否已归档：归档项目下的既有任务同样只读（#89）。 */
  projectArchived?: boolean;
  /** 写动作成功后通知外层刷新任务（修订会变）。 */
  onChanged: () => Promise<void>;
  /** 点击 Bot / 绑定 / 节点芯片时就地滑出速览抽屉。 */
  onPeek?: (target: PeekTarget) => void;
};

type Step = 1 | 2 | 3 | 4;

const STEPS: { key: Step; label: string }[] = [
  { key: 1, label: "就绪与预检" },
  { key: 2, label: "派发确认" },
  { key: 3, label: "运行与核对" },
  { key: 4, label: "交付与复核" },
];

// 步进器里的阶段名是按钮：去掉原生按钮外观，让 .stepper__item 的排版接管。
const stepButtonStyle: React.CSSProperties = {
  display: "inline-flex",
  alignItems: "center",
  gap: 8,
  padding: 0,
  border: 0,
  background: "transparent",
  color: "inherit",
  font: "inherit",
  cursor: "pointer",
};

type DeliveryDraft = {
  id: string;
  summary: string;
  oid: string;
  reviewState: string | null;
  repoId?: string;
  state?: string;
  locationRef?: string;
};

/** 分工前置条件的编辑草稿：三类条件的字段各自独立，提交时按类型取舍。 */
export type PrerequisiteDraft = {
  kind: "upstream_delivered" | "delivery_confirmed" | "version_available";
  upstream_assignment_id?: string;
  delivery_id?: string;
  target_node_id?: string;
  required_oid?: string;
};

const PREREQ_KIND_OPTIONS: { value: PrerequisiteDraft["kind"]; label: string }[] = [
  { value: "upstream_delivered", label: "上游分工已交付（upstream_delivered）" },
  { value: "delivery_confirmed", label: "指定交付已获确认（delivery_confirmed）" },
  { value: "version_available", label: "目标节点可取得指定版本（version_available）" },
];

export function prerequisiteDraftsOf(view: AssignmentView): PrerequisiteDraft[] {
  return (view.prerequisites ?? []).map((p) => ({
    kind:
      p.kind === "delivery_confirmed" || p.kind === "version_available"
        ? (p.kind as PrerequisiteDraft["kind"])
        : "upstream_delivered",
    ...(p.upstream_assignment_id ? { upstream_assignment_id: p.upstream_assignment_id } : {}),
    ...(p.delivery_id ? { delivery_id: p.delivery_id } : {}),
    ...(p.target_node_id ? { target_node_id: p.target_node_id } : {}),
    ...(p.required_oid ? { required_oid: p.required_oid } : {}),
  }));
}

/** 一条前置条件是否填完整；不完整的行不提交，也不会被悄悄当成空条件发出去。 */
export function prerequisiteDraftComplete(p: PrerequisiteDraft): boolean {
  switch (p.kind) {
    case "upstream_delivered":
      return (p.upstream_assignment_id ?? "").trim() !== "";
    case "delivery_confirmed":
      return (p.delivery_id ?? "").trim() !== "";
    case "version_available": {
      const oid = (p.required_oid ?? "").trim();
      return (p.target_node_id ?? "").trim() !== "" && (oid.length === 40 || oid.length === 64);
    }
  }
}

/** 把编辑草稿转成 PATCH/POST 的 prerequisites 请求体，只带该类型用得到的字段。 */
export function prerequisiteInputOf(list: PrerequisiteDraft[]): PrerequisiteInput[] {
  return list.map((p) => {
    if (p.kind === "upstream_delivered") {
      return { kind: p.kind, upstream_assignment_id: (p.upstream_assignment_id ?? "").trim() };
    }
    if (p.kind === "delivery_confirmed") {
      return { kind: p.kind, delivery_id: (p.delivery_id ?? "").trim() };
    }
    return {
      kind: p.kind,
      target_node_id: (p.target_node_id ?? "").trim(),
      required_oid: (p.required_oid ?? "").trim().toLowerCase(),
    };
  });
}

/** 分工前置条件编辑区：可添加 / 删除三类前置条件，创建与编辑分工共用。 */
export function PrerequisiteEditor(props: {
  value: PrerequisiteDraft[];
  onChange: (next: PrerequisiteDraft[]) => void;
  siblings: { id: string; goal?: string }[];
  excludeAssignmentId?: string;
  disabled?: boolean;
}): JSX.Element {
  const { value, onChange, siblings, excludeAssignmentId, disabled } = props;
  const candidates = siblings.filter((sibling) => sibling.id !== excludeAssignmentId);
  const patch = (index: number, next: PrerequisiteDraft) =>
    onChange(value.map((item, at) => (at === index ? next : item)));
  return (
    <div className="field">
      <div className="field__head">
        <span className="field__label">分工前置条件（可选）</span>
      </div>
      <p className="label section__note">
        分工前置条件是启动要求，不是自动启动授权；满足条件后仍要人确认预检与派发。
      </p>
      {value.map((item, index) => (
        <div className="form-row" key={index} style={{ alignItems: "flex-end" }}>
          <Field
            label={`前置条件 ${index + 1} 类型`}
            info={{
              summary: "选择这条分工的前置条件类型。",
              constraints: [
                "upstream_delivered：上游分工已交付。",
                "delivery_confirmed：指定交付已获人工确认。",
                "version_available：目标节点可取得指定提交版本。",
              ],
            }}
          >
            <Select
              aria-label={`前置条件 ${index + 1} 类型`}
              value={item.kind}
              disabled={disabled}
              onChange={(ev) => patch(index, { kind: ev.target.value as PrerequisiteDraft["kind"] })}
            >
              {PREREQ_KIND_OPTIONS.map((option) => (
                <option key={option.value} value={option.value}>
                  {option.label}
                </option>
              ))}
            </Select>
          </Field>
          {item.kind === "upstream_delivered" && (
            <Field
              label={`前置条件 ${index + 1} 上游分工`}
              info={{
                summary: "从本任务已有的其他分工里选一个作为上游；它交付后这条条件才算满足。",
                constraints: ["不能选自己，分工之间不能形成循环依赖。"],
              }}
            >
              <Select
                aria-label={`前置条件 ${index + 1} 上游分工`}
                value={item.upstream_assignment_id ?? ""}
                disabled={disabled}
                onChange={(ev) => patch(index, { ...item, upstream_assignment_id: ev.target.value })}
              >
                <option value="">选择上游分工</option>
                {candidates.map((sibling) => (
                  <option key={sibling.id} value={sibling.id}>
                    {sibling.goal ? `${sibling.goal}（${sibling.id}）` : sibling.id}
                  </option>
                ))}
              </Select>
            </Field>
          )}
          {item.kind === "delivery_confirmed" && (
            <Field
              label={`前置条件 ${index + 1} 交付 ID`}
              info={{
                summary: "指定一个交付 ID：只有它被人工复核通过，这条条件才算满足。",
                examples: [{ label: "交付 ID", value: "del-1" }],
              }}
            >
              <TextInput
                aria-label={`前置条件 ${index + 1} 交付 ID`}
                mono
                value={item.delivery_id ?? ""}
                placeholder="例如：del-1"
                disabled={disabled}
                onChange={(ev) => patch(index, { ...item, delivery_id: ev.target.value })}
              />
            </Field>
          )}
          {item.kind === "version_available" && (
            <>
              <Field
                label={`前置条件 ${index + 1} 目标节点 ID`}
                info={{
                  summary: "要在哪个节点上能取得这个提交版本。",
                  examples: [{ label: "节点 ID", value: "node-1" }],
                }}
              >
                <TextInput
                  aria-label={`前置条件 ${index + 1} 目标节点 ID`}
                  mono
                  value={item.target_node_id ?? ""}
                  placeholder="例如：node-1"
                  disabled={disabled}
                  onChange={(ev) => patch(index, { ...item, target_node_id: ev.target.value })}
                />
              </Field>
              <Field
                label={`前置条件 ${index + 1} 提交 OID`}
                info={{
                  summary: "目标节点上应能取得的完整提交对象 ID。",
                  constraints: ["sha1 为 40 位，sha256 为 64 位；不要只写前几位。"],
                  examples: [{ label: "sha1 提交", value: "3f5c0a9e7b2d4c1f8a6e9d0b3c7f1a2e4d5b6c7d" }],
                }}
              >
                <TextInput
                  aria-label={`前置条件 ${index + 1} 提交 OID`}
                  mono
                  value={item.required_oid ?? ""}
                  placeholder="完整的 40/64 位提交 OID"
                  disabled={disabled}
                  onChange={(ev) => patch(index, { ...item, required_oid: ev.target.value })}
                />
              </Field>
            </>
          )}
          <button
            type="button"
            className="button button--sm button--quiet"
            aria-label={`删除前置条件 ${index + 1}`}
            disabled={disabled}
            onClick={() => onChange(value.filter((_, at) => at !== index))}
          >
            删除
          </button>
        </div>
      ))}
      <div className="form-row">
        <button
          type="button"
          className="button button--sm button--quiet"
          disabled={disabled}
          onClick={() => onChange([...value, { kind: "upstream_delivered" }])}
        >
          添加前置条件
        </button>
      </div>
    </div>
  );
}

/** 后端交付状态映射到页面显示的复核结论：未复核返回 null。 */
function reviewStateOfDeliveryState(state?: string): string | null {
  if (state === "confirmed") return "passed";
  if (state === "rejected") return "rejected";
  return null;
}

/**
 * 把服务端返回的 deliveries 合并进页面上的交付列表：按 id 去重，保留本轮新建
 * 但尚未被列表带回的条目；当前复核交付显示分工的 review_state。
 */
function mergeDeliveries(
  prev: DeliveryDraft[],
  loadedDeliveries: DeliveryView[],
  loaded: AssignmentView,
): DeliveryDraft[] {
  const prevById = new Map(prev.map((item) => [item.id, item]));
  const merged: DeliveryDraft[] = [];
  const seen = new Set<string>();
  for (const d of loadedDeliveries) {
    if (seen.has(d.id)) continue;
    seen.add(d.id);
    const existing = prevById.get(d.id);
    const bound = loaded.current_delivery_id === d.id && loaded.review_state && loaded.review_state !== "none";
    merged.push({
      id: d.id,
      summary: d.summary,
      oid: d.commit_oid,
      reviewState: bound ? loaded.review_state : existing?.reviewState ?? reviewStateOfDeliveryState(d.state),
      repoId: d.repo_id,
      state: d.state,
      locationRef: d.location_ref,
    });
  }
  for (const item of prev) {
    if (!seen.has(item.id)) merged.push(item);
  }
  return merged;
}

export function AssignmentPanel(props: AssignmentPanelProps): JSX.Element {
  const { client, assignmentId, bots, repositories, bindings, siblingAssignments, taskState, onChanged, onPeek } = props;
  const { taskArchived: archivedTaskProp, projectArchived: projectArchivedProp } = props;
  const [assignment, setAssignment] = useState<AssignmentView | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [readiness, setReadiness] = useState<ReadinessView | null>(null);
  const [preflight, setPreflight] = useState<PreflightView | null>(null);
  const [dispatchResult, setDispatchResult] = useState<DispatchView | null>(null);
  const [run, setRun] = useState<RunView | null>(null);
  const [reconciliation, setReconciliation] = useState<ReconciliationView | null>(null);
  const [isolation, setIsolation] = useState<IsolationResultView | null>(null);
  const [deliveries, setDeliveries] = useState<DeliveryDraft[]>([]);
  const [confirmed, setConfirmed] = useState(false);
  const [runId, setRunId] = useState("");
  const [deliveryForm, setDeliveryForm] = useState({ repoId: "", algorithm: "sha1", oid: "", summary: "", locationRef: "" });
  const [reviewForm, setReviewForm] = useState<{ deliveryId: string; decision: "pass" | "reject"; reason: string } | null>(null);
  const [manualDeliveryId, setManualDeliveryId] = useState("");
  const [isolateReason, setIsolateReason] = useState("");
  const [riskAcknowledged, setRiskAcknowledged] = useState(false);
  const [slotReleaseReason, setSlotReleaseReason] = useState("");
  const [slotReleaseAck, setSlotReleaseAck] = useState(false);
  const [slotReleased, setSlotReleased] = useState(false);
  const [editOpen, setEditOpen] = useState(false);
  const [editError, setEditError] = useState<string | null>(null);
  // 移除分工（#83）：确认后退役这条分工，历史执行记录保留可查。
  const [retireOpen, setRetireOpen] = useState(false);
  const retireAction = useAction();
  const [editForm, setEditForm] = useState<{
    botId: string;
    bindingId: string;
    goal: string;
    expectedDelivery: string;
    required: boolean;
    prerequisites: PrerequisiteDraft[];
  }>({ botId: "", bindingId: "", goal: "", expectedDelivery: "", required: true, prerequisites: [] });
  // 编辑分工抽屉打开时的表单快照：dirty = 任一输入偏离它（#72 P1-04）。
  const [editBaseline, setEditBaseline] = useState<typeof editForm | null>(null);
  // 当前展开的阶段；派发与预检成功后会推进到下一阶段。
  const [step, setStep] = useState<Step>(1);
  const [expanded, setExpanded] = useState(false);
  const stepSeeded = useRef(false);

  const readinessAction = useAction();
  const preflightAction = useAction();
  const dispatchAction = useAction();
  const deliveryAction = useAction();
  const reviewAction = useAction();
  const runAction = useAction();
  const reconcileAction = useAction();
  const isolateAction = useAction();
  const retryAction = useAction();
  const slotReleaseAction = useAction();
  const editAction = useAction();
  const probeAction = useAction();
  const botEnableAction = useAction();
  // 远端修订提示：编辑抽屉开着时收到事件不覆盖草稿，只亮这条提示，等用户自己点刷新。
  const [revisionBanner, setRevisionBanner] = useState(false);

  const refreshAssignment = useCallback(async () => {
    try {
      const loaded = await client.getAssignment(assignmentId);
      setAssignment(loaded);
      setLoadError(null);
      // 刷新后不丢历史：服务端带回的交付列表并入本地列表，按 id 去重。
      if (Array.isArray(loaded.deliveries) && loaded.deliveries.length > 0) {
        setDeliveries((prev) => mergeDeliveries(prev, loaded.deliveries ?? [], loaded));
      }
      // 历史尝试：未指定运行 ID 时自动选中活跃尝试，没有活跃尝试时取最新一条。
      const loadedRuns: AssignmentRunSummaryView[] = Array.isArray(loaded.runs) ? loaded.runs : [];
      const picked = loadedRuns.find((item) => item.active) ?? loadedRuns[loadedRuns.length - 1];
      if (picked) {
        setRunId((prev) => (prev.trim() !== "" ? prev : picked.run_id));
      }
      // 首次读到分工时决定默认阶段：已复核或有待复核交付落第 4 步，有活跃运行落第 3 步。
      if (!stepSeeded.current) {
        stepSeeded.current = true;
        const hasDeliveries = (loaded.deliveries?.length ?? 0) > 0;
        if ((loaded.review_state && loaded.review_state !== "none") || hasDeliveries) setStep(4);
        else if (loadedRuns.some((item) => item.active)) setStep(3);
      }
    } catch (err) {
      setLoadError(describeError(err));
    }
  }, [client, assignmentId]);

  useEffect(() => {
    setAssignment(null);
    setStep(1);
    setExpanded(false);
    setRunId("");
    setRun(null);
    setIsolation(null);
    setDeliveries([]);
    setSlotReleased(false);
    setReviewForm(null);
    stepSeeded.current = false;
    void refreshAssignment();
  }, [refreshAssignment]);

  const revision = assignment?.revision;
  const show = (key: Step) => expanded || step === key;
  const runs: AssignmentRunSummaryView[] = Array.isArray(assignment?.runs) ? assignment?.runs ?? [] : [];
  // 归档任务 = 逻辑删除（#88）：分工的写入口（编辑 / 预检 / 派发 / 隔离 / 重试 / 交付 / 复核）全部收起，
  // 只留只读查看与「查看就绪」「读取运行」「核对」这几条读路径。
  // 归档判据统一用父组件传下来的布尔（state === "archived" || archived_at != null，#89），
  // 没传时才退回 taskState；归档项目下的既有任务同样只读。
  const taskArchived = archivedTaskProp ?? taskState === "archived";
  const projectArchived = projectArchivedProp === true;
  /** writesClosed：任务或它的项目已归档时，分工只留只读与查看。 */
  const writesClosed = taskArchived || projectArchived;
  const canEditAssignment = typeof client.updateAssignment === "function" && !writesClosed;
  // 移除分工：任务未归档、分工没有活跃运行、且客户端实现了 retireAssignment 时才给入口（#83）。
  const hasActiveRun = runs.some((item) => item.active) || run?.active === true;
  const canRetireAssignment =
    typeof client.retireAssignment === "function" &&
    !writesClosed &&
    assignment !== null &&
    !hasActiveRun;
  const canReleaseBotSlot = typeof client.releaseBotSlot === "function";
  const runIsIsolated = run?.isolated === true || isolation !== null;
  const slotAlreadyReleased = slotReleased || isolation?.bot_slot_released === true || Boolean(run?.bot_slot_release);
  const showSlotRelease = runIsIsolated && !slotAlreadyReleased && canReleaseBotSlot;
  const reviewDeliveryListed = reviewForm ? deliveries.some((item) => item.id === reviewForm.deliveryId) : false;
  // 免手抄提交 OID（#98）：当前运行的工作树已有 head_oid 时一键带进交付登记。
  const worktreeHeadOid = run?.worktree?.head_oid?.trim() ?? "";
  const applyWorktreeHeadToDelivery = () => {
    if (worktreeHeadOid === "") return;
    const binding = bindings.find((item) => item.id === assignment?.binding_id);
    const repoId = binding?.repo_id ?? run?.repo_id ?? deliveryForm.repoId;
    setDeliveryForm((prev) => ({
      ...prev,
      oid: worktreeHeadOid,
      algorithm: worktreeHeadOid.length === 64 ? "sha256" : "sha1",
      ...(repoId ? { repoId } : {}),
    }));
  };

  const openEditAssignment = useCallback(() => {
    if (!assignment) return;
    editAction.clear();
    setEditError(null);
    const draft = {
      botId: assignment.bot_id,
      bindingId: assignment.binding_id ?? "",
      goal: assignment.goal,
      expectedDelivery: assignment.expected_delivery,
      required: assignment.required,
      prerequisites: prerequisiteDraftsOf(assignment),
    };
    setEditForm(draft);
    setEditBaseline(draft);
    setEditOpen(true);
  }, [assignment, editAction]);

  const closeEditAssignment = useCallback(() => {
    if (editAction.busy) return;
    // 显式放弃（或确认放弃更改）后复位到打开时的快照。
    if (editBaseline) setEditForm(editBaseline);
    setEditError(null);
    setEditOpen(false);
  }, [editAction.busy, editBaseline]);

  const editDirty =
    editBaseline !== null && JSON.stringify(editForm) !== JSON.stringify(editBaseline);

  /** 确认移除分工：只发一次退役请求，成功后刷新这条分工与所属任务。 */
  const submitRetire = () => {
    const current = assignment;
    if (!current || retireAction.busy) return;
    void retireAction.run(async () => {
      await client.retireAssignment(current.id, current.revision);
      setRetireOpen(false);
      await refreshAssignment();
      await onChanged();
    });
  };

  /** 生成 / 重新生成预检：顶部按钮、过期提示与可行动阻塞共用同一段逻辑。 */
  const generatePreflight = useCallback(async () => {
    if (revision === undefined) return;
    await preflightAction.run(async () => {
      const created = await client.createPreflight(assignmentId, {}, revision);
      setPreflight(created);
      setConfirmed(false);
      // 预检就绪：直接推进到派发确认，免得人再找下一步。
      setStep(2);
      await refreshAssignment();
      await onChanged();
    });
  }, [assignmentId, client, onChanged, preflightAction, refreshAssignment, revision]);

  /** 发起节点观测（probe），完成后重跑就绪预演让服务端重新判定。 */
  const probeNode = useCallback(
    async (nodeId: string) => {
      if (typeof client.nodeCheck !== "function") return;
      await probeAction.run(async () => {
        await client.nodeCheck(nodeId, { mode: "probe" });
        if (typeof client.assignmentReadiness === "function") {
          setReadiness(await client.assignmentReadiness(assignmentId));
        }
        await refreshAssignment();
        await onChanged();
      });
    },
    [assignmentId, client, onChanged, probeAction, refreshAssignment],
  );

  /** 就地启用 Bot：只影响未来派发，必须带页面读到的修订。 */
  const enableBot = useCallback(
    async (botId: string) => {
      if (typeof client.updateBot !== "function") return;
      const bot = bots.find((item) => item.id === botId);
      if (!bot) return;
      await botEnableAction.run(async () => {
        await client.updateBot(bot.id, { enabled: true }, bot.revision);
        if (typeof client.assignmentReadiness === "function") {
          setReadiness(await client.assignmentReadiness(assignmentId));
        }
        await refreshAssignment();
        await onChanged();
      });
    },
    [assignmentId, bots, botEnableAction, client, onChanged, refreshAssignment],
  );

  const nodeIdFor = useCallback(
    (blocker: BlockerView): string | null => {
      const fromDetails = blocker.details?.node_id;
      if (typeof fromDetails === "string" && fromDetails !== "") return fromDetails;
      const fromPlan = readiness?.plan?.node?.node_id ?? preflight?.plan?.node?.node_id;
      return typeof fromPlan === "string" && fromPlan !== "" ? fromPlan : null;
    },
    [preflight, readiness],
  );

  /**
   * blockerActions 把真实存在、可一键修复的阻塞码映射成动作；
   * 不认识的码一律不给动作，绝不编造一个修不了它的按钮。
   */
  const blockerActions = useCallback(
    (blocker: BlockerView): BlockerAction[] => {
      // 归档任务 = 逻辑删除（#88）：阻塞项旁的「一键修复」都是写入口，归档后一个都不给；
      // 归档项目下的既有任务同样不给（#89），所以统一用 writesClosed。
      if (writesClosed) return [];
      switch (blocker.code) {
        case "NODE_IDENTITY_UNVERIFIED": {
          const nodeId = nodeIdFor(blocker);
          if (nodeId && typeof client.nodeCheck === "function") {
            return [{ label: "发起节点观测", onClick: () => void probeNode(nodeId) }];
          }
          return [];
        }
        case "BINDING_NOT_CONFIRMED":
        case "BINDING_REQUIRED": {
          if (canEditAssignment) {
            return [{ label: "补绑或确认仓库", onClick: openEditAssignment }];
          }
          return [];
        }
        case "BOT_DISABLED": {
          const detailBot = blocker.details?.bot_id;
          const botId = typeof detailBot === "string" && detailBot !== "" ? detailBot : assignment?.bot_id;
          const bot = bots.find((item) => item.id === botId);
          if (bot && typeof client.updateBot === "function") {
            return [
              {
                label: "启用该 Bot",
                hint: "启用只影响未来派发：不会改变已经在进行的执行，也不代表自动派发。",
                onClick: () => void enableBot(bot.id),
              },
            ];
          }
          return [];
        }
        case "PREFLIGHT_UNUSABLE": {
          return [{ label: "重新生成预检", onClick: () => void generatePreflight() }];
        }
        default:
          return [];
      }
    },
    [assignment, bots, canEditAssignment, client, enableBot, generatePreflight, nodeIdFor, openEditAssignment, probeNode, writesClosed],
  );

  // 远端修订：编辑抽屉开着时不覆盖草稿，只在顶部亮提示；运行 / 分工事件到达且
  // 没有对话框时静默重读当前运行。
  const runIdRef = useRef(runId);
  runIdRef.current = runId;
  const editOpenRef = useRef(editOpen);
  editOpenRef.current = editOpen;

  const silentRunRefresh = useCallback(
    async (id: string) => {
      if (typeof client.getRun !== "function") return;
      try {
        setRun(await client.getRun(id));
      } catch {
        // 静默：事件驱动的重读失败不打断当前界面，下一次事件或手动「核对」再来。
      }
    },
    [client],
  );

  useBusinessEvents(() => {
    const id = runIdRef.current.trim();
    if (id === "") return;
    const dialogOpen =
      editOpenRef.current ||
      (typeof document !== "undefined" && Boolean(document.querySelector('[role="dialog"][aria-modal="true"]')));
    if (dialogOpen) {
      setRevisionBanner(true);
      return;
    }
    setRevisionBanner(false);
    void silentRunRefresh(id);
  }, ["run.", "assignment."]);

  return (
    <div className="assignment" role="region" aria-label={`分工 ${assignmentId}`}>
      {revisionBanner && (
        <div className="revision-banner" role="status">
          <span>服务端状态已更新 ·</span>
          <button
            type="button"
            className="button button--sm"
            onClick={() => {
              setRevisionBanner(false);
              const id = runIdRef.current.trim();
              if (id !== "") void silentRunRefresh(id);
              void refreshAssignment();
            }}
          >
            刷新最新状态
          </button>
        </div>
      )}
      <div className="row__headline">
        <span className="row__title">分工</span>
        <span className="label mono">{assignmentId}</span>
        {assignment && <span className="label">复核：{reviewStateLabel(assignment.review_state)}</span>}
        {revision !== undefined && <span className="label mono">修订 {revision}</span>}
        {assignment && canEditAssignment && (
          <button
            type="button"
            className="button button--sm button--quiet"
            onClick={openEditAssignment}
          >
            编辑分工
          </button>
        )}
        {canRetireAssignment && (
          <button
            type="button"
            className="button button--sm button--danger"
            onClick={() => {
              retireAction.clear();
              setRetireOpen(true);
            }}
          >
            移除分工
          </button>
        )}
      </div>
      <Alert message={loadError} />

      {assignment && (
        <Facts
          rows={[
            ["目标", assignment.goal],
            ["期望交付", assignment.expected_delivery || "—"],
            ["必需", assignment.required ? "是" : "否"],
            ["Bot", botRow(assignment, bots, onPeek)],
            ["绑定", assignment.binding_id ? bindingRow(assignment, bindings, onPeek) : "未绑定"],
            [
              "前置条件",
              assignment.prerequisites.length === 0
                ? "没有"
                : assignment.prerequisites
                    .map((p) =>
                      [
                        p.kind,
                        p.upstream_assignment_id ? `上游分工 ${p.upstream_assignment_id}` : "",
                        p.delivery_id ? `交付 ${p.delivery_id}` : "",
                        p.required_oid ? `提交 ${p.required_oid}` : "",
                        p.target_node_id ? `节点 ${p.target_node_id}` : "",
                      ]
                        .filter((part) => part !== "")
                        .join(" · "),
                    )
                    .join("；"),
            ],
          ]}
        />
      )}

      {/* ------------------------------------------------------ 生命周期步进器 */}
      <div
        style={{
          display: "flex",
          alignItems: "center",
          justifyContent: "space-between",
          gap: 12,
          flexWrap: "wrap",
          marginTop: 14,
        }}
      >
        <ol className="stepper" aria-label="分工生命周期" style={{ margin: 0 }}>
          {STEPS.map((item) => {
            const active = item.key === step;
            return (
              <li key={item.key} className="stepper__item" aria-current={active ? "step" : undefined}>
                <button
                  type="button"
                  aria-pressed={active}
                  onClick={() => setStep(item.key)}
                  style={stepButtonStyle}
                >
                  <span className="stepper__index" aria-hidden="true">
                    {item.key}
                  </span>
                  <span className="stepper__label">{item.label}</span>
                </button>
              </li>
            );
          })}
        </ol>
        <button
          type="button"
          className="button button--sm button--quiet"
          aria-pressed={expanded}
          onClick={() => setExpanded((value) => !value)}
        >
          {expanded ? "只看当前阶段" : "展开全部阶段"}
        </button>
      </div>

      {/* 派发结果（202）跨阶段可见：派发后自动进入「运行与核对」，这份凭据不消失。 */}
      {dispatchResult && (
        <div className="result" role="region" aria-label="派发结果">
          <p className="result__headline">已登记派发意图（202）· 远端尚未被证明</p>
          <Facts
            rows={[
              ["运行 ID", <EntityChip kind="run" id={dispatchResult.run_id} copyable />],
              [
                "请求 ID",
                <span className="entity-chip-group">
                  <span className="mono">{dispatchResult.request_id}</span>
                  <CopyButton value={dispatchResult.request_id} label="复制请求 ID" />
                </span>,
              ],
              ["第几次尝试", <span className="mono">{dispatchResult.attempt_no}</span>],
              ["阶段", dispatchResult.phase],
              ["分支", <span className="mono">{dispatchResult.branch}</span>],
              ["工作树", <span className="mono">{dispatchResult.worktree_path}</span>],
              ["基线", <span className="mono">{`${dispatchResult.baseline.algorithm} ${dispatchResult.baseline.oid}`}</span>],
              ["自动派发", dispatchResult.auto_dispatch ? "是" : "否"],
            ]}
          />
        </div>
      )}

      {/* ------------------------------------------------------ 阶段 1：就绪与预检 */}
      {show(1) && (
        <section className="section" aria-label="就绪与预检">
          <h4 className="section__title">1 · 就绪与预检</h4>
          <p className="label section__note">
            就绪预演只回答「现在预检会说什么」，不记录任何东西，也不会启动执行。预检把这一次装配的全部输入
            固定下来并给出确认凭据；它本身不派发，也不会自动开始。
          </p>
          {writesClosed && (
            <p className="label section__note" role="note">
              {taskArchived
                ? "任务已归档：分工只读，恢复任务后才能生成预检、派发、重试或登记交付。"
                : "项目已归档：分工只读，恢复项目后才能生成预检、派发、重试或登记交付。"}
            </p>
          )}
          <div className="form-row">
            <button
              type="button"
              className="button"
              disabled={readinessAction.busy}
              onClick={() =>
                void readinessAction.run(async () => {
                  setReadiness(await client.assignmentReadiness(assignmentId));
                })
              }
            >
              查看就绪
            </button>
            {!writesClosed && (
              <button
                type="button"
                className="button button--primary"
                disabled={preflightAction.busy || revision === undefined}
                onClick={() => void generatePreflight()}
              >
                生成预检
              </button>
            )}
          </div>
          <Alert message={readinessAction.error} />
          <Alert message={preflightAction.error} />
          <Alert message={probeAction.error} />
          <Alert message={botEnableAction.error} />
          {readiness && (
            <div className="result" role="region" aria-label="就绪预演结果">
              <p className="result__headline">
                结论 {readiness.verdict} · {readiness.ready ? "就绪" : "有阻塞"}
              </p>
              <p className="label">{readiness.note}</p>
              <BlockerList blockers={readiness.blockers} actions={blockerActions} />
            </div>
          )}
          {preflight && (
            <PreflightSummary
              client={client}
              preflight={preflight}
              projectId={assignment?.project_id}
              onRefresh={setPreflight}
              onPeek={onPeek}
              actions={blockerActions}
            />
          )}
        </section>
      )}

      {/* ------------------------------------------------------ 阶段 2：派发确认 */}
      {show(2) && (
        <section className="section" aria-label="派发确认">
          <h4 className="section__title">2 · 派发确认</h4>
          <p className="label section__note">
            派发只能用上一阶段那份预检凭据与它的计划摘要。计划或现场有任何变化，服务端会要求重新预检，不会替人换掉。
          </p>
          {!preflight ? (
            <div className="empty">
              <strong>先完成一次预检，才能确认派发</strong>
              回到「就绪与预检」生成预检；预检把这次装配固定下来，派发只能引用它。
            </div>
          ) : (
            <div className="result" role="region" aria-label="派发计划摘要">
              <p className="result__headline">
                待确认计划 · 预检 {preflight.verdict} ·{" "}
                {preflight.stale ? "已过期（现场已变化）" : preflight.expired ? "已失效" : "与确认时一致"}
              </p>
              {(preflight.stale || preflight.expired) && (
                <div className="form-row" style={{ alignItems: "center" }}>
                  <span className="label">现场已变化或预检失效：重新生成一份预检后才能按最新计划派发。</span>
                  {!writesClosed && (
                    <button
                      type="button"
                      className="button button--sm"
                      disabled={preflightAction.busy || revision === undefined}
                      onClick={() => void generatePreflight()}
                    >
                      重新生成预检
                    </button>
                  )}
                </div>
              )}
              <Facts
                rows={[
                  ["预检 ID", <IdWithCopy id={preflight.preflight_id} label="复制预检 ID" />],
                  ["计划摘要", <IdWithCopy id={preflight.plan_digest} label="复制计划摘要" />],
                  ["计划里的节点", planNodeRow(preflight.plan.node, onPeek)],
                  ["计划里的绑定", planBindingRow(preflight.plan.binding, assignment?.project_id, onPeek)],
                  [
                    "计划里的 Bot 版本",
                    preflight.plan.bot ? `第 ${preflight.plan.bot.version_number} 版（${preflight.plan.bot.role}）` : "计划里没有 Bot",
                  ],
                  ["基线", preflight.plan.baseline ? `${preflight.plan.baseline.algorithm} ${preflight.plan.baseline.oid}` : "—"],
                ]}
              />
              <BlockerList blockers={preflight.plan.blockers} actions={blockerActions} />
              {preflight.changes.length > 0 && (
                <ul className="blockers" aria-label="预检变化">
                  {preflight.changes.map((change, index) => (
                    <li key={`${change.section ?? change.path ?? "change"}-${index}`}>
                      <span className="label">变化</span> {change.section ?? change.path ?? "计划"}
                      {change.note ? ` — ${change.note}` : ""}
                    </li>
                  ))}
                </ul>
              )}
            </div>
          )}
          {!writesClosed && (
            <div className="form-row">
              <CheckField
                label="我已核对这份计划，确认派发"
                checked={confirmed}
                info={{
                  summary: "确认前先核对计划里的节点、绑定、Bot 版本、基线与阻塞项；勾选才允许派发。",
                }}
                onChange={setConfirmed}
              />
              <button
                type="button"
                className="button button--primary"
                disabled={dispatchAction.busy || !preflight || !confirmed || revision === undefined}
                onClick={() => {
                  if (!preflight || revision === undefined) return;
                  void dispatchAction.run(async () => {
                    const reserved = await client.dispatch(
                      assignmentId,
                      { preflight_id: preflight.preflight_id, plan_digest: preflight.plan_digest, confirmed: true },
                      revision,
                    );
                    setDispatchResult(reserved);
                    // 派发返回的 run_id 直接带进「运行与核对」，不用人抄写。
                    setRunId(reserved.run_id);
                    setStep(3);
                    await refreshAssignment();
                    await onChanged();
                  });
                }}
              >
                确认派发
              </button>
            </div>
          )}
          <Alert message={dispatchAction.error} />
        </section>
      )}

      {/* ------------------------------------------------------ 阶段 3：运行与核对 */}
      {show(3) && (
        <section className="section" aria-label="运行与核对">
          <h4 className="section__title">3 · 运行与核对</h4>
          <p className="label section__note">
            运行状态与核对结论分开读：核对只在服务端确认后才会说已释放。运行 ID 可由派发自动带入，也可以手动填写查看历史运行。
          </p>
          {runs.length > 0 && (
            <div role="group" aria-label="历史尝试" style={{ display: "flex", flexWrap: "wrap", gap: 8 }}>
              {runs.map((item) => {
                const active = runId === item.run_id;
                return (
                  <button
                    type="button"
                    key={item.run_id}
                    className={`button button--sm ${active ? "button--primary" : "button--quiet"}`}
                    aria-pressed={active}
                    onClick={() => {
                      runAction.clear();
                      setRunId(item.run_id);
                    }}
                  >
                    {`第 ${item.attempt_no} 次尝试 · ${item.phase}`}
                    {item.active ? " · 仍占用" : ""}
                    {item.isolated ? " · 已隔离" : ""}
                  </button>
                );
              })}
            </div>
          )}
          <div className="form-row">
            <Field
              label="运行 ID"
              info={{
                summary: "已派发成功的运行 ID 会自动带入；也可以粘贴历史 run_id 查看那一次运行。",
                examples: [{ label: "运行 ID", value: "run-1" }],
              }}
            >
              <TextInput
                aria-label="运行 ID"
                mono
                value={runId}
                placeholder="例如：run-1"
                onChange={(ev) => setRunId(ev.target.value)}
              />
            </Field>
            <button
              type="button"
              className="button"
              disabled={runAction.busy || !runId.trim()}
              onClick={() =>
                void runAction.run(async () => {
                  setRun(await client.getRun(runId.trim()));
                })
              }
            >
              读取运行
            </button>
            <button
              type="button"
              className="button"
              disabled={reconcileAction.busy || !runId.trim()}
              onClick={() =>
                void reconcileAction.run(async () => {
                  setReconciliation(await client.reconcileRun(runId.trim()));
                  setRun(await client.getRun(runId.trim()));
                })
              }
            >
              核对
            </button>
          </div>
          <Alert message={runAction.error} />
          <Alert message={reconcileAction.error} />

          {run && (
            <RunFacts
              client={client}
              run={run}
              writesClosed={writesClosed}
              onRunChange={setRun}
              onChanged={onChanged}
            />
          )}
          {reconciliation && (
            <div className="result" role="region" aria-label="核对结论">
              <p className="result__headline">
                核对结论 {reconciliation.action} · {reconciliation.conclusion}
              </p>
              <Facts
                rows={[
                  ["依据", reconciliation.evidence_source],
                  ["阶段", reconciliation.phase],
                  ["是否释放", reconciliation.released ? "已释放" : "未释放"],
                  ["候选数", <span className="mono">{reconciliation.candidates}</span>],
                  ["原因", reconciliation.reasons.length > 0 ? reconciliation.reasons.join("、") : "—"],
                  ["可重发", reconciliation.may_resend ? "是" : "否"],
                ]}
              />
            </div>
          )}

          {/* 高危操作独立收进底部危险区：隔离与带预检重试都会影响计费/现场。
              归档任务 = 逻辑删除（#88）：整块高危处置在归档后都不出现。 */}
          {!writesClosed && (
            <div className="danger-zone" role="region" style={{ marginTop: 14 }} aria-label="异常与风险处置">
              <h5 className="danger-zone__title">异常与风险处置（高危）</h5>
              <p className="label section__note">
                隔离只是收回输入权并记录处置结论：它不释放名额，也不清理现场。旧进程可能仍在远端运行并继续计费，
                必须勾选风险确认之后才能执行。
              </p>
              <form
                className="form-row"
                onSubmit={(ev) => {
                  ev.preventDefault();
                  if (!runId.trim() || !isolateReason.trim() || !riskAcknowledged) return;
                  void isolateAction.run(async () => {
                    const result = await client.isolateRun(runId.trim(), isolateReason.trim(), riskAcknowledged, run?.revision);
                    setIsolation(result);
                    setRun(await client.getRun(runId.trim()));
                  });
                }}
              >
                <Field
                  label="隔离原因"
                  info={{
                    summary: "写清为什么需要隔离这次执行（收回它的输入权）。",
                    constraints: [
                      "隔离只收回输入权并记录处置结论；不释放名额，也不清理现场。",
                      "旧进程可能仍在远端运行并继续计费。",
                    ],
                    examples: [{ label: "状态不明", value: "进程状态不明，先隔离再核对" }],
                  }}
                >
                  <TextInput
                    aria-label="隔离原因"
                    value={isolateReason}
                    placeholder="例如：进程状态不明，先隔离再核对"
                    onChange={(ev) => setIsolateReason(ev.target.value)}
                  />
                </Field>
                <CheckField
                  label="我知道旧进程可能仍在运行并继续计费"
                  checked={riskAcknowledged}
                  info={{
                    summary: "隔离不会停掉旧进程；勾选表示已知晓它可能仍在远端运行并继续计费。",
                  }}
                  onChange={setRiskAcknowledged}
                />
                <button
                  type="submit"
                  className="button button--danger"
                  disabled={isolateAction.busy || !runId.trim() || !riskAcknowledged}
                >
                  隔离这次执行
                </button>
              </form>
              <Alert message={isolateAction.error} />
              {isolation && (
                <div className="result" role="region" aria-label="隔离结果">
                  <p className="result__headline">已记录隔离 {isolation.isolation_id}</p>
                  <Facts
                    rows={[
                      ["输入已收回", isolation.input_revoked ? "是" : "否"],
                      ["分工仍占用", isolation.assignment_still_occupied ? "是" : "否"],
                      ["Bot 名额已释放", isolation.bot_slot_released ? "是" : "否"],
                      ["最终状态未知", isolation.final_state_unknown ? "是" : "否"],
                      ["记录时间", formatTime(isolation.recorded_at)],
                    ]}
                  />
                </div>
              )}

              {/* 隔离后独立释放 Bot 本地调度名额：与隔离本身分开确认，不释放原分工占用。 */}
              {showSlotRelease && (
                <div role="region" aria-label="释放 Bot 本地调度名额" style={{ marginTop: 12 }}>
                  <p className="label section__note">
                    隔离不会释放 Bot 本地调度名额。这里可以单独确认释放该名额：原分工仍然被占用，原进程也可能仍在远端运行并继续计费。
                  </p>
                  <form
                    className="form-row"
                    aria-label="释放 Bot 名额表单"
                    onSubmit={(ev) => {
                      ev.preventDefault();
                      if (!runId.trim() || !slotReleaseReason.trim() || !slotReleaseAck) return;
                      void slotReleaseAction.run(async () => {
                        await client.releaseBotSlot(runId.trim(), {
                          reason: slotReleaseReason.trim(),
                          billing_risk_acknowledged: true,
                        });
                        setSlotReleased(true);
                        setSlotReleaseReason("");
                        setSlotReleaseAck(false);
                        setRun(await client.getRun(runId.trim()));
                        await refreshAssignment();
                        await onChanged();
                      });
                    }}
                  >
                    <Field
                      label="名额释放原因"
                      info={{
                        summary: "写清为什么单独释放这个 Bot 本地调度名额。",
                        constraints: [
                          "释放只收回本地调度名额；原分工仍然被占用，不会因此允许重试。",
                          "原进程可能仍在远端运行并继续产生费用。",
                        ],
                        examples: [{ label: "确认释放", value: "已确认远端不再需要，单独释放名额" }],
                      }}
                    >
                      <TextInput
                        aria-label="名额释放原因"
                        value={slotReleaseReason}
                        placeholder="例如：已确认远端不再需要，单独释放名额"
                        onChange={(ev) => setSlotReleaseReason(ev.target.value)}
                      />
                    </Field>
                    <CheckField
                      label="我已知晓原进程仍可能在远端运行并继续产生费用"
                      ariaLabel="我已知晓原进程仍可能在远端运行并继续产生费用"
                      checked={slotReleaseAck}
                      info={{
                        summary: "释放名额不是停止证明；勾选表示已知晓原进程仍可能运行并产生费用。",
                      }}
                      onChange={setSlotReleaseAck}
                    />
                    <button
                      type="submit"
                      className="button button--danger"
                      disabled={slotReleaseAction.busy || !runId.trim() || !slotReleaseReason.trim() || !slotReleaseAck}
                    >
                      释放 Bot 名额
                    </button>
                  </form>
                  <Alert message={slotReleaseAction.error} />
                </div>
              )}

              <form
                className="form-row"
                onSubmit={(ev) => {
                  ev.preventDefault();
                  if (!preflight || !runId.trim()) return;
                  void retryAction.run(async () => {
                    const reserved = await client.retryAssignment(
                      assignmentId,
                      {
                        old_run_id: runId.trim(),
                        preflight_id: preflight.preflight_id,
                        plan_digest: preflight.plan_digest,
                        confirmed: true,
                      },
                      revision,
                    );
                    setDispatchResult(reserved);
                    setRunId(reserved.run_id);
                    setStep(3);
                    await refreshAssignment();
                    await onChanged();
                  });
                }}
              >
                <button type="submit" className="button" disabled={retryAction.busy || !preflight || !runId.trim()}>
                  以这份预检重试
                </button>
              </form>
              <p className="label section__note">
                {preflight
                  ? "带预检重试沿用上一阶段的预检凭据；只有旧执行已被证明结束时服务端才会放行，否则会拒绝。"
                  : "带预检重试需要先在「就绪与预检」生成预检。"}
              </p>
              <Alert message={retryAction.error} />
            </div>
          )}
        </section>
      )}

      {/* ------------------------------------------------------ 阶段 4：交付与复核 */}
      {show(4) && (
        <section className="section" aria-label="交付与复核">
          <h4 className="section__title">4 · 交付与复核</h4>
          <p className="label section__note">
            服务不会替你提交或推送：你自己发布版本，然后在这里登记提交号，再由人复核。
          </p>
          {writesClosed && (
            <p className="label section__note" role="note">
              {taskArchived
                ? "任务已归档：交付登记与复核都收起，既有交付仍然可以只读查看。"
                : "项目已归档：交付登记与复核都收起，既有交付仍然可以只读查看。"}
            </p>
          )}
          {!writesClosed && (
            <form
              className="form-row"
              aria-label="交付登记"
              onSubmit={(ev) => {
                ev.preventDefault();
                if (!deliveryForm.repoId || !deliveryForm.oid.trim() || !deliveryForm.summary.trim()) return;
                void deliveryAction.run(async () => {
                  const result = await client.createDelivery(assignmentId, {
                    repo_id: deliveryForm.repoId,
                    commit_algorithm: deliveryForm.algorithm,
                    commit_oid: deliveryForm.oid.trim(),
                    summary: deliveryForm.summary.trim(),
                    ...(deliveryForm.locationRef.trim() ? { location_ref: deliveryForm.locationRef.trim() } : {}),
                  });
                  setDeliveries((prev) => [
                    ...prev,
                    {
                      id: result.delivery.id,
                      summary: result.delivery.summary,
                      oid: result.delivery.commit_oid,
                      reviewState: null,
                    },
                  ]);
                  setDeliveryForm({ repoId: deliveryForm.repoId, algorithm: deliveryForm.algorithm, oid: "", summary: "", locationRef: "" });
                  await onChanged();
                });
              }}
            >
              <Field
                label="逻辑仓库"
                info={{
                  summary: "这次交付提交到哪个逻辑仓库。",
                }}
              >
                <Select
                  aria-label="交付的逻辑仓库"
                  value={deliveryForm.repoId}
                  onChange={(ev) => setDeliveryForm({ ...deliveryForm, repoId: ev.target.value })}
                >
                  <option value="">选择仓库</option>
                  {repositories.map((repo) => (
                    <option key={repo.id} value={repo.id}>
                      {repo.logical_key}
                    </option>
                  ))}
                </Select>
              </Field>
              <Field
                label="提交算法"
                info={{
                  summary: "提交对象 ID 使用的哈希算法，需与仓库的对象格式一致。",
                  constraints: [
                    "sha1：40 位十六进制，对应 SHA-1 仓库。",
                    "sha256：64 位十六进制，对应 SHA-256 仓库。",
                  ],
                }}
              >
                <Select
                  aria-label="提交算法"
                  value={deliveryForm.algorithm}
                  onChange={(ev) => setDeliveryForm({ ...deliveryForm, algorithm: ev.target.value })}
                >
                  <option value="sha1">sha1</option>
                  <option value="sha256">sha256</option>
                </Select>
              </Field>
              <Field
                label="提交对象 ID"
                info={{
                  summary: "完整的提交哈希；由你自己推送或发布之后取得，服务不代提交。",
                  constraints: ["填写完整哈希，不要只写前几位。", "长度随提交算法而定：sha1 为 40 位，sha256 为 64 位。"],
                  examples: [{ label: "sha1 提交", value: "3f5c0a9e7b2d4c1f8a6e9d0b3c7f1a2e4d5b6c7d" }],
                }}
              >
                <TextInput
                  aria-label="提交对象 ID"
                  mono
                  value={deliveryForm.oid}
                  placeholder="例如：3f5c0a9e7b2d4c1f8a6e9d0b3c7f1a2e4d5b6c7d"
                  onChange={(ev) => setDeliveryForm({ ...deliveryForm, oid: ev.target.value })}
                />
              </Field>
              <div className="form-row" style={{ alignItems: "center" }}>
                <button
                  type="button"
                  className="button button--sm"
                  disabled={worktreeHeadOid === ""}
                  onClick={applyWorktreeHeadToDelivery}
                >
                  从当前运行工作树带入提交
                </button>
                {worktreeHeadOid === "" && (
                  <span className="label">
                    当前运行还没有工作树提交：先到「运行与核对」点「刷新工作树」，或手动粘贴提交对象 ID。
                  </span>
                )}
              </div>
              <Field
                label="摘要"
                info={{
                  summary: "一句话说明这次交付改了什么。",
                  examples: [{ label: "改动", value: "实现任务工作台与验收面板" }],
                }}
              >
                <TextInput
                  aria-label="交付摘要"
                  value={deliveryForm.summary}
                  placeholder="例如：实现任务工作台与验收面板"
                  onChange={(ev) => setDeliveryForm({ ...deliveryForm, summary: ev.target.value })}
                />
              </Field>
              <Field
                label="位置引用（可选）"
                info={{
                  summary: "定位这次提交的位置信息，例如分支、PR 或目录；留空表示不提供。",
                  examples: [
                    { label: "分支", value: "refs/heads/feat/x" },
                    { label: "PR", value: "PR #12" },
                  ],
                }}
              >
                <TextInput
                  aria-label="位置引用"
                  mono
                  value={deliveryForm.locationRef}
                  placeholder="例如：refs/heads/feat/x"
                  onChange={(ev) => setDeliveryForm({ ...deliveryForm, locationRef: ev.target.value })}
                />
              </Field>
              <button type="submit" className="button" disabled={deliveryAction.busy}>
                登记交付
              </button>
            </form>
          )}
          <Alert message={deliveryAction.error} />

          {deliveries.length === 0 ? (
            <p className="label">
              还没有已登记的交付。刷新后服务端返回的交付会列在这里；老版本服务端不返回列表时，也可以直接用交付 ID 复核。
            </p>
          ) : (
            <ul className="rows">
              {deliveries.map((delivery) => (
                <li className="row" key={delivery.id}>
                  <div>
                    <div className="row__headline">
                      <span className="row__title mono">{delivery.id}</span>
                      <span className="label">{delivery.reviewState ? reviewStateLabel(delivery.reviewState) : "未复核"}</span>
                    </div>
                    <Facts
                      rows={[
                        ...(delivery.summary ? ([["摘要", delivery.summary]] as [string, React.ReactNode][]) : []),
                        ...(delivery.oid
                          ? ([["提交", <IdWithCopy id={delivery.oid} label="复制提交对象 ID" />]] as [string, React.ReactNode][])
                          : []),
                        ...(delivery.repoId ? ([["仓库", <span className="mono">{delivery.repoId}</span>]] as [string, React.ReactNode][]) : []),
                        ...(delivery.locationRef ? ([["位置引用", <span className="mono">{delivery.locationRef}</span>]] as [string, React.ReactNode][]) : []),
                      ]}
                    />
                    {reviewForm?.deliveryId === delivery.id && (
                      <form
                        className="form-row"
                        aria-label="交付复核"
                        onSubmit={(ev) => {
                          ev.preventDefault();
                          void reviewAction.run(async () => {
                            const result = await client.reviewDelivery(delivery.id, reviewForm.decision, reviewForm.reason.trim());
                            setDeliveries((prev) =>
                              prev.map((item) =>
                                item.id === delivery.id ? { ...item, reviewState: result.assignmentReviewState } : item,
                              ),
                            );
                            setReviewForm(null);
                            await refreshAssignment();
                            await onChanged();
                          });
                        }}
                      >
                        <Field
                          label="复核结论"
                          info={{
                            summary: "通过：进入下一步；打回：保留记录并退回上游重新预检或重试。",
                          }}
                        >
                          <Select
                            aria-label="复核结论"
                            value={reviewForm.decision}
                            onChange={(ev) =>
                              setReviewForm({ ...reviewForm, decision: ev.target.value as "pass" | "reject" })
                            }
                          >
                            <option value="pass">通过</option>
                            <option value="reject">打回</option>
                          </Select>
                        </Field>
                        <Field
                          label="复核理由"
                          info={{
                            summary: "说明通过或打回的原因，会随复核记录保留。",
                            examples: [{ label: "通过", value: "核对过改动与测试结果" }],
                          }}
                        >
                          <TextArea
                            aria-label="复核理由"
                            rows={2}
                            value={reviewForm.reason}
                            placeholder="例如：核对过改动与测试结果"
                            onChange={(ev) => setReviewForm({ ...reviewForm, reason: ev.target.value })}
                          />
                        </Field>
                        <button type="submit" className="button button--primary" disabled={reviewAction.busy}>
                          保存复核
                        </button>
                        <button type="button" className="button button--quiet" onClick={() => setReviewForm(null)}>
                          取消
                        </button>
                      </form>
                    )}
                    <Alert message={reviewForm?.deliveryId === delivery.id ? reviewAction.error : null} />
                  </div>
                  <div className="row__actions">
                    {!writesClosed && (
                      <button
                        type="button"
                        className="button"
                        onClick={() => {
                          reviewAction.clear();
                          setReviewForm({ deliveryId: delivery.id, decision: "pass", reason: "" });
                        }}
                      >
                        复核交付
                      </button>
                    )}
                  </div>
                </li>
              ))}
            </ul>
          )}

          {/* 不在列表里的交付（例如老服务端未返回 deliveries）：按交付 ID 直接复核。 */}
          {reviewForm && !reviewDeliveryListed && (
            <div className="result" role="region" aria-label="按交付 ID 复核表单">
              <p className="result__headline">
                复核交付 <span className="mono">{reviewForm.deliveryId}</span>
              </p>
              <form
                className="form-row"
                onSubmit={(ev) => {
                  ev.preventDefault();
                  void reviewAction.run(async () => {
                    const result = await client.reviewDelivery(
                      reviewForm.deliveryId,
                      reviewForm.decision,
                      reviewForm.reason.trim(),
                    );
                    setDeliveries((prev) =>
                      prev.some((item) => item.id === reviewForm.deliveryId)
                        ? prev.map((item) =>
                            item.id === reviewForm.deliveryId
                              ? { ...item, reviewState: result.assignmentReviewState }
                              : item,
                          )
                        : [
                            ...prev,
                            {
                              id: reviewForm.deliveryId,
                              summary: "",
                              oid: "",
                              reviewState: result.assignmentReviewState,
                            },
                          ],
                    );
                    setReviewForm(null);
                    setManualDeliveryId("");
                    await refreshAssignment();
                    await onChanged();
                  });
                }}
              >
                <Field
                  label="复核结论"
                  info={{
                    summary: "通过：进入下一步；打回：保留记录并退回上游重新预检或重试。",
                  }}
                >
                  <Select
                    aria-label="复核结论"
                    value={reviewForm.decision}
                    onChange={(ev) =>
                      setReviewForm({ ...reviewForm, decision: ev.target.value as "pass" | "reject" })
                    }
                  >
                    <option value="pass">通过</option>
                    <option value="reject">打回</option>
                  </Select>
                </Field>
                <Field
                  label="复核理由"
                  info={{
                    summary: "说明通过或打回的原因，会随复核记录保留。",
                    examples: [{ label: "通过", value: "核对过改动与测试结果" }],
                  }}
                >
                  <TextArea
                    aria-label="复核理由"
                    rows={2}
                    value={reviewForm.reason}
                    placeholder="例如：核对过改动与测试结果"
                    onChange={(ev) => setReviewForm({ ...reviewForm, reason: ev.target.value })}
                  />
                </Field>
                <button type="submit" className="button button--primary" disabled={reviewAction.busy}>
                  保存复核
                </button>
                <button type="button" className="button button--quiet" onClick={() => setReviewForm(null)}>
                  取消
                </button>
              </form>
              <Alert message={reviewAction.error} />
            </div>
          )}

          {!writesClosed && (
            <details style={{ marginTop: 12 }}>
              <summary className="label">按交付 ID 复核（兜底入口）</summary>
              <form
                className="form-row"
                aria-label="按交付 ID 复核"
                onSubmit={(ev) => {
                  ev.preventDefault();
                  if (!manualDeliveryId.trim()) return;
                  reviewAction.clear();
                  setReviewForm({ deliveryId: manualDeliveryId.trim(), decision: "pass", reason: "" });
                }}
              >
                <Field
                  label="交付 ID"
                  info={{
                    summary: "直接填写要复核的交付 ID：老版本服务端不返回交付列表时也能发起复核。",
                    examples: [{ label: "交付 ID", value: "del-1" }],
                  }}
                >
                  <TextInput
                    aria-label="交付 ID"
                    mono
                    value={manualDeliveryId}
                    placeholder="例如：del-1"
                    onChange={(ev) => setManualDeliveryId(ev.target.value)}
                  />
                </Field>
                <button type="submit" className="button" disabled={!manualDeliveryId.trim()}>
                  按这个交付 ID 复核
                </button>
              </form>
            </details>
          )}
        </section>
      )}

      {/* ------------------------------------------------------ 编辑分工（含补绑与前置条件） */}
      <Drawer
        open={editOpen}
        width="lg"
        title="编辑分工"
        subtitle={assignment ? `${assignment.id} · 修订 ${assignment.revision}` : undefined}
        onClose={closeEditAssignment}
        dirty={editDirty}
      >
        <form
          aria-label="编辑分工表单"
          style={{ display: "flex", flexDirection: "column", gap: 12 }}
          onSubmit={(ev) => {
            ev.preventDefault();
            if (!assignment || typeof client.updateAssignment !== "function") return;
            const incomplete = editForm.prerequisites.some((p) => !prerequisiteDraftComplete(p));
            if (incomplete) {
              setEditError("有前置条件还没填完整：上游分工、交付 ID、目标节点与 40/64 位提交 OID 都需要填写。");
              return;
            }
            setEditError(null);
            const input: AssignmentInput = {
              ...(editForm.botId ? { bot_id: editForm.botId } : {}),
              ...(editForm.bindingId ? { binding_id: editForm.bindingId } : {}),
              required: editForm.required,
              ...(editForm.goal.trim() ? { goal: editForm.goal.trim() } : {}),
              ...(editForm.expectedDelivery.trim() ? { expected_delivery: editForm.expectedDelivery.trim() } : {}),
              prerequisites: prerequisiteInputOf(editForm.prerequisites),
              reason: "工作台修订分工",
            };
            void editAction.run(async () => {
              await client.updateAssignment(assignment.id, input, assignment.revision);
              setEditOpen(false);
              await refreshAssignment();
              await onChanged();
            });
          }}
        >
          <Field
            label="Bot"
            info={{
              summary: "执行这条分工的 Bot，只能从本项目的 Bot 成员里选。",
            }}
          >
            <Select
              aria-label="编辑分工的 Bot"
              value={editForm.botId}
              onChange={(ev) => setEditForm({ ...editForm, botId: ev.target.value })}
            >
              <option value="">保持原 Bot</option>
              {bots.map((bot) => (
                <option key={bot.id} value={bot.id}>
                  {bot.name}
                </option>
              ))}
            </Select>
          </Field>
          <Field
            label="仓库绑定"
            hint="留空表示保持原绑定；原本未绑定的分工可以在这里补绑。"
            info={{
              summary: "这条分工在哪个已登记的仓库副本（绑定）上执行；留空表示保持原绑定，原本未绑定的可以在这里补绑。",
              constraints: ["只能选本项目的已登记绑定。"],
            }}
          >
            <Select
              aria-label="编辑分工的绑定"
              value={editForm.bindingId}
              onChange={(ev) => setEditForm({ ...editForm, bindingId: ev.target.value })}
            >
              <option value="">{assignment?.binding_id ? "保持原绑定" : "仍然不绑定"}</option>
              {bindings.map((binding) => (
                <option key={binding.id} value={binding.id}>
                  {binding.canonical_path}
                </option>
              ))}
            </Select>
          </Field>
          <Field
            label="这条分工要做什么"
            info={{
              summary: "交给该 Bot 的一段可交付目标，写清要完成什么。",
              examples: [{ label: "实现", value: "补上任务工作台的验收面板" }],
            }}
          >
            <TextInput
              aria-label="编辑分工目标"
              value={editForm.goal}
              placeholder="例如：补上任务工作台的验收面板"
              onChange={(ev) => setEditForm({ ...editForm, goal: ev.target.value })}
            />
          </Field>
          <Field
            label="期望交付（可选）"
            info={{
              summary: "对交付物的预期描述：期望的提交、报告或产物。",
            }}
          >
            <TextInput
              aria-label="编辑期望交付"
              value={editForm.expectedDelivery}
              placeholder="例如：一个通过全部测试的提交"
              onChange={(ev) => setEditForm({ ...editForm, expectedDelivery: ev.target.value })}
            />
          </Field>
          <CheckField
            label="必需分工"
            ariaLabel="编辑必需分工"
            checked={editForm.required}
            info={{
              summary: "必需分工全部复核通过之后，任务才允许验收通过。",
            }}
            onChange={(checked) => setEditForm({ ...editForm, required: checked })}
          />
          <PrerequisiteEditor
            value={editForm.prerequisites}
            onChange={(next) => setEditForm({ ...editForm, prerequisites: next })}
            siblings={siblingAssignments ?? []}
            excludeAssignmentId={assignmentId}
            disabled={editAction.busy}
          />
          <Alert message={editError} />
          <Alert message={editAction.error} />
          <div className="form-row">
            <button type="submit" className="button button--primary" disabled={editAction.busy}>
              保存分工
            </button>
            <button
              type="button"
              className="button button--quiet"
              disabled={editAction.busy}
              onClick={closeEditAssignment}
            >
              先不改
            </button>
          </div>
        </form>
      </Drawer>

      <ConfirmDialog
        open={retireOpen}
        danger
        title="移除分工"
        description="移除后这条分工从当前任务的分工列表退役，历史执行记录保留可查；不会停止远端进程，也不会清理任何现场。"
        confirmLabel="确认移除"
        cancelLabel="先不移除"
        busy={retireAction.busy}
        onCancel={() => {
          if (retireAction.busy) return;
          setRetireOpen(false);
          retireAction.clear();
        }}
        onConfirm={submitRetire}
      >
        <Alert message={retireAction.error} />
      </ConfirmDialog>
    </div>
  );
}

function PreflightSummary(props: {
  client: LuWuClient;
  preflight: PreflightView;
  projectId?: string;
  onRefresh: (next: PreflightView) => void;
  onPeek?: (target: PeekTarget) => void;
  actions?: (blocker: BlockerView) => BlockerAction[];
}): JSX.Element {
  const { client, preflight, projectId, onRefresh, onPeek, actions } = props;
  const action = useAction();
  const plan = preflight.plan;
  return (
    <div className="result" role="region" aria-label="预检结果">
      <p className="result__headline">
        预检 {preflight.verdict} · {preflight.stale ? "已过期（现场已变化）" : preflight.expired ? "已失效" : "与确认时一致"}
      </p>
      <Facts
        rows={[
          ["预检 ID", <IdWithCopy id={preflight.preflight_id} label="复制预检 ID" />],
          ["计划摘要", <IdWithCopy id={preflight.plan_digest} label="复制计划摘要" />],
          ["到期时间", formatTime(preflight.expires_at)],
          ["需要重新确认", preflight.reconfirmation_required ? "是" : "否"],
          ["自动派发", preflight.auto_dispatch ? "是" : "否"],
          ["已用于请求", preflight.consumed_by_request ? <span className="mono">{preflight.consumed_by_request}</span> : "还没有"],
          ["计划里的节点", planNodeRow(plan.node, onPeek)],
          ["计划里的绑定", planBindingRow(plan.binding, projectId, onPeek)],
          ["计划里的 Bot 版本", plan.bot ? `第 ${plan.bot.version_number} 版（${plan.bot.role}）` : "计划里没有 Bot"],
          ["基线", plan.baseline ? `${plan.baseline.algorithm} ${plan.baseline.oid}` : "—"],
        ]}
      />
      <BlockerList blockers={plan.blockers} actions={actions} />
      {plan.warnings.length > 0 && (
        <ul className="blockers">
          {plan.warnings.map((warning, index) => (
            <li key={`${warning.code}-${index}`}>
              <span className="label">提醒</span> {warning.code} — {warning.message}
            </li>
          ))}
        </ul>
      )}
      {preflight.changes.length > 0 && (
        <ul className="blockers">
          {preflight.changes.map((change, index) => (
            <li key={`${change.section ?? change.path ?? "change"}-${index}`}>
              <span className="label">变化</span> {change.section ?? change.path ?? "计划"}
              {change.note ? ` — ${change.note}` : ""}
            </li>
          ))}
        </ul>
      )}
      <div className="form-row">
        <button
          type="button"
          className="button button--quiet"
          disabled={action.busy}
          onClick={() =>
            void action.run(async () => {
              onRefresh(await client.getPreflight(preflight.preflight_id));
            })
          }
        >
          重新读取预检
        </button>
      </div>
      <Alert message={action.error} />
    </div>
  );
}

/** 首条指令投递的未就绪原因码 → 可读文案；未收录的码原样显示，不编造含义。 */
const FIRST_INSTRUCTION_REASON_LABELS: Record<string, string> = {
  agent_reported_idle: "Agent 已自报空闲",
  agent_not_idle: "Agent 当前不空闲（忙碌或已结束）",
  agent_waiting_for_person: "Agent 正在等人工处理（登录 / 目录信任 / 权限确认）",
  status_not_reported: "会话还没有自报状态",
  target_session_identity_incomplete: "启动回执缺少完整的会话身份",
  target_session_address_changed: "目标会话地址已变化",
  target_session_created_at_changed: "目标会话创建时间已变化",
  target_session_process_changed: "目标会话的进程已更换",
  session_not_live: "目标会话已不在运行",
  session_reason: "目标会话异常（启动中或原程序不在）",
  template_already_delivered: "模板启动时已经带走首条消息",
  template_first_message_not_sent: "模板首条消息未确认发出",
  bound_record_missing: "查不到启动回执绑定的会话记录",
  no_reason: "未说明原因",
  run_not_active: "运行已不再活跃",
  run_isolated: "运行已被隔离",
  task_cancelled_or_archived: "任务已取消或已归档",
  stop_intent_pending: "已有停止意图等待确认",
  launch_not_acknowledged: "启动尚未被确认",
  no_verified_session: "没有可核实的会话",
  instruction_content_unavailable: "取不到首条指令正文",
  instruction_content_digest_mismatch: "首条指令正文摘要不一致",
  node_unreachable: "节点不可达",
  node_runtime_has_no_instruction_transport: "节点运行时不支持首条指令投递",
  instruction_already_claimed: "这条运行已经写过投递记录",
};

/** firstInstructionReasonLabel 把原因码翻成可读文案；码里的冒号后缀（状态 / 类型）括在后面。 */
export function firstInstructionReasonLabel(reason: string): string {
  const trimmed = reason.trim();
  if (trimmed === "") return "";
  const colon = trimmed.indexOf(":");
  const head = colon >= 0 ? trimmed.slice(0, colon) : trimmed;
  const tail = colon >= 0 ? trimmed.slice(colon + 1) : "";
  const label = FIRST_INSTRUCTION_REASON_LABELS[head];
  if (!label) return trimmed;
  return tail ? `${label}（${tail}）` : label;
}

/** stopActionLabel 说明两种停止动作的区别：terminate 强制终止进程，interrupt 只请求 Ctrl+C。 */
export function stopActionLabel(action: string): string {
  if (action === "terminate") return "强制终止进程（terminate）";
  if (action === "interrupt") return "请求 Ctrl+C 中断（interrupt）";
  return action;
}

/**
 * describeErrorDetails 与 describeError 同款，但把 ApiFailure.error.details 也展开出来：
 * 清理工作树被 409 拦住时，脏文件 / 活跃运行等原因都在 details 里，不能只给一句泛泛的失败。
 */
export function describeErrorDetails(err: unknown): string {
  const base = describeError(err);
  const details = (err as { error?: { details?: Record<string, unknown> } })?.error?.details;
  if (!details || typeof details !== "object") return base;
  const parts: string[] = [];
  for (const [key, value] of Object.entries(details)) {
    if (value === undefined || value === null || value === "") continue;
    if (Array.isArray(value)) {
      const items = value.map((item) => (typeof item === "string" ? item : JSON.stringify(item)));
      if (items.length > 0) parts.push(`${key}：${items.join("、")}`);
    } else if (typeof value === "object") {
      parts.push(`${key}：${JSON.stringify(value)}`);
    } else {
      parts.push(`${key}：${String(value)}`);
    }
  }
  return parts.length > 0 ? `${base}（${parts.join("；")}）` : base;
}

/** useDetailedAction 与 useAction 同形，但失败时把服务端 details 一并留在 error 里。 */
function useDetailedAction() {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const run = useCallback(async (fn: () => Promise<void>) => {
    setBusy(true);
    setError(null);
    try {
      await fn();
      return true;
    } catch (err) {
      setError(describeErrorDetails(err));
      return false;
    } finally {
      setBusy(false);
    }
  }, []);
  const clear = useCallback(() => setError(null), []);
  return { busy, error, run, clear };
}

/** mergeRunWorktree 把「刷新工作树」读到的现场回填进本地 run view，供「带入交付」复用。 */
export function mergeRunWorktree(
  prev: RunView["worktree"],
  status: RunWorktreeStatus,
): NonNullable<RunView["worktree"]> {
  const cleanedAt = status.cleaned_at ?? prev?.cleaned_at ?? null;
  const cleaned = Boolean(
    status.cleaned || status.cleaned_at != null || prev?.cleaned || prev?.cleaned_at != null,
  );
  return {
    branch: status.branch ?? prev?.branch ?? "",
    canonical_path: status.canonical_path || prev?.canonical_path || "",
    state: status.state || prev?.state || "",
    ...(status.head_oid ? { head_oid: status.head_oid } : prev?.head_oid ? { head_oid: prev.head_oid } : {}),
    ...(cleanedAt != null ? { cleaned_at: cleanedAt } : {}),
    ...(cleaned ? { cleaned: true } : {}),
  };
}

export type RunFactsProps = {
  client: LuWuClient;
  run: RunView;
  /** 任务 / 项目已归档（逻辑删除）：只读展示，运行控制入口一个都不出现。 */
  writesClosed?: boolean;
  /** 刷新工作树、投递首条指令或停止之后把最新运行视图交回外层。 */
  onRunChange?: (next: RunView) => void;
  /** 写动作之后通知外层刷新分工（修订会变）。 */
  onChanged?: () => Promise<void>;
};

/**
 * RunFacts 展示一次运行的现场，并把运行控制收在同一块里：
 *   * 工作树行带分支与提交 OID（可复制），「刷新工作树」读回最新现场并回填本地 run；
 *   * 「停止运行」只对活跃运行给出：选动作、填原因、带运行修订调 stopRun；
 *   * 「清理工作树」只在运行已不活跃（或已有释放证明）、且有工作树时给出；
 *   * 首条指令未投递（未 claim）时可以「投递首条指令 / 重试投递」，结果按 verdict / reasons / detail 展示。
 */
export function RunFacts(props: RunFactsProps): JSX.Element {
  const { client, run, writesClosed = false, onRunChange, onChanged } = props;
  const [inspect, setInspect] = useState<RunWorktreeStatus | null>(null);
  const [stopOpen, setStopOpen] = useState(false);
  const [stopAction, setStopAction] = useState<RunStopAction>("terminate");
  const [stopReason, setStopReason] = useState("");
  const [stopResult, setStopResult] = useState<StopRunResult | null>(null);
  const [cleanupOpen, setCleanupOpen] = useState(false);
  const [cleanupReason, setCleanupReason] = useState("");
  const [cleanupResult, setCleanupResult] = useState<RunWorktreeCleanupResult | null>(null);
  const [deliveryResult, setDeliveryResult] = useState<FirstInstructionDeliveryView | null>(null);
  const inspectAction = useAction();
  const stopActionState = useAction();
  const cleanupAction = useDetailedAction();
  const deliverAction = useDetailedAction();

  // 换了运行（run_id 变了）：上一轮的现场读取与回执全部作废，避免张冠李戴。
  useEffect(() => {
    setInspect(null);
    setStopResult(null);
    setCleanupResult(null);
    setDeliveryResult(null);
    setStopOpen(false);
    setCleanupOpen(false);
  }, [run.run_id]);

  const worktree = run.worktree;
  const wtPath = worktree?.canonical_path ?? inspect?.canonical_path ?? "";
  const wtState = worktree?.state ?? inspect?.state ?? "";
  const wtBranch = worktree?.branch ?? inspect?.branch ?? "";
  const headOid = worktree?.head_oid ?? inspect?.head_oid ?? "";
  const worktreeKnown = Boolean(worktree || inspect);
  // 工作树已经安全清理过（清理回执、刷新后的 run view 或现场读取任意一处为真）：
  // 事实行明确标「已清理」，清理入口收起，不再重复渲染「清理工作树」。
  const isWorktreeCleaned = Boolean(
    worktree?.cleaned ||
      worktree?.cleaned_at != null ||
      inspect?.cleaned ||
      inspect?.cleaned_at != null ||
      cleanupResult?.cleaned,
  );
  const needsDelivery = run.first_instruction?.claimed !== true;
  const canInspect = typeof client.inspectRunWorktree === "function";
  const canStopRun = typeof client.stopRun === "function";
  const canCleanupRun = typeof client.cleanupRunWorktree === "function";
  const canDeliver = typeof client.deliverFirstInstruction === "function";
  const showStop = run.active && canStopRun;
  const showCleanup =
    (run.active === false || Boolean(run.release_proof_id)) &&
    worktreeKnown &&
    canCleanupRun &&
    !isWorktreeCleaned;

  const refreshRun = async () => {
    if (typeof client.getRun !== "function") return;
    try {
      onRunChange?.(await client.getRun(run.run_id));
    } catch {
      // 停止 / 清理之后的重读失败不覆盖回执：回执本身已经说明结果。
    }
  };

  // 在途的异步读取回来时要合并的是「此刻」的 run，而不是发起请求时闭包里那份
  // 旧快照——否则并发刷新得到的更新会被旧 run 覆盖。
  const runRef = useRef(run);
  runRef.current = run;

  const runInspect = () => {
    if (!canInspect || inspectAction.busy) return;
    void inspectAction.run(async () => {
      const result = await client.inspectRunWorktree(run.run_id);
      setInspect(result.worktree);
      const current = runRef.current;
      onRunChange?.({ ...current, worktree: mergeRunWorktree(current.worktree, result.worktree) });
    });
  };

  const submitStop = () => {
    const reason = stopReason.trim();
    if (!reason || stopActionState.busy || !canStopRun) return;
    void stopActionState.run(async () => {
      const result = await client.stopRun(run.run_id, { action: stopAction, reason, revision: run.revision });
      setStopResult(result);
      setStopReason("");
      setStopOpen(false);
      await refreshRun();
      await onChanged?.();
    });
  };

  const submitCleanup = () => {
    const reason = cleanupReason.trim();
    if (!reason || cleanupAction.busy || !canCleanupRun) return;
    void cleanupAction.run(async () => {
      const result = await client.cleanupRunWorktree(run.run_id, { reason, revision: run.revision });
      setCleanupResult(result);
      setCleanupReason("");
      setCleanupOpen(false);
      await refreshRun();
      await onChanged?.();
    });
  };

  const deliverFirstInstruction = () => {
    if (deliverAction.busy || !canDeliver) return;
    void deliverAction.run(async () => {
      const result = await client.deliverFirstInstruction(run.run_id);
      setDeliveryResult(result.delivery);
      if (result.run) onRunChange?.(result.run);
      await onChanged?.();
    });
  };

  return (
    <div className="result" role="region" aria-label="运行状态">
      <p className="result__headline">
        第 {run.attempt_no} 次尝试 · 阶段 {run.phase} · {run.active ? "仍占用" : "已不再活跃"}
        {run.isolated ? " · 已隔离" : ""}
      </p>
      <Facts
        rows={[
          ["运行 ID", <EntityChip kind="run" id={run.run_id} copyable />],
          ["修订", <span className="mono">{run.revision}</span>],
          ["Bot", <span className="mono">{run.bot_id}</span>],
          ["Bot 版本", <span className="mono">{run.bot_version_id}</span>],
          ["节点", run.node_id ? <span className="mono">{run.node_id}</span> : "—"],
          ["仓库", run.repo_id ? <span className="mono">{run.repo_id}</span> : "—"],
          ["基线", <span className="mono">{`${run.baseline.algorithm} ${run.baseline.oid}`}</span>],
          ["释放证明", run.release_proof_id ? <span className="mono">{run.release_proof_id}</span> : "还没有释放证明"],
          [
            "工作树",
            wtPath || wtBranch || headOid ? (
              <span>
                {wtPath ? <span className="mono">{wtPath}</span> : "—"}
                {wtState ? `（${wtState}）` : ""}
                {isWorktreeCleaned ? " · 已清理" : ""}
                <br />
                分支 <span className="mono">{wtBranch || "—"}</span> · 提交{" "}
                {headOid ? (
                  <IdWithCopy id={headOid} label="复制工作树提交 OID" />
                ) : (
                  "—（点「刷新工作树」读取）"
                )}
              </span>
            ) : (
              "—"
            ),
          ],
          ["启动结果", run.launch ? run.launch.outcome : "还没有启动记录"],
          [
            "首条指令",
            <span>
              {run.first_instruction
                ? `${run.first_instruction.claimed ? "已登记投递" : "未投递"}${run.first_instruction.state ? ` · ${run.first_instruction.state}` : ""}`
                : "还没有投递记录"}
              {!writesClosed && needsDelivery && canDeliver && (
                <>
                  {" "}
                  <button
                    type="button"
                    className="button button--sm"
                    disabled={deliverAction.busy}
                    onClick={deliverFirstInstruction}
                  >
                    {run.first_instruction ? "重试投递" : "投递首条指令"}
                  </button>
                </>
              )}
            </span>,
          ],
          [
            "最近核对",
            run.latest_reconciliation
              ? `${run.latest_reconciliation.action} · ${run.latest_reconciliation.conclusion}（${run.latest_reconciliation.evidence_source}）`
              : "还没有核对记录",
          ],
          ["隔离", run.isolation ? `${run.isolation.reason}（${formatTime(run.isolation.recorded_at)}）` : "未隔离"],
          [
            "停止意图",
            run.stop_intents.length === 0
              ? "没有"
              : run.stop_intents.map((stop) => `${stop.action}（${stop.state}）：${stop.reason}`).join("；"),
          ],
          ["声明资源", run.declared_resources.length > 0 ? run.declared_resources.join("、") : "—"],
        ]}
      />

      {/* 运行控制：归档（逻辑删除）后全部收起，只留只读现场。 */}
      {!writesClosed && (canInspect || showStop || showCleanup) && (
        <div className="form-row" role="group" aria-label="运行控制">
          {canInspect && (
            <button type="button" className="button button--sm" disabled={inspectAction.busy} onClick={runInspect}>
              刷新工作树
            </button>
          )}
          {showStop && (
            <button
              type="button"
              className="button button--sm button--danger"
              onClick={() => {
                stopActionState.clear();
                setStopOpen((value) => !value);
              }}
            >
              停止运行
            </button>
          )}
          {showCleanup && (
            <button
              type="button"
              className="button button--sm"
              onClick={() => {
                cleanupAction.clear();
                setCleanupOpen((value) => !value);
              }}
            >
              清理工作树
            </button>
          )}
        </div>
      )}
      <Alert message={inspectAction.error} />

      {inspect && (
        <div className="result" role="region" aria-label="工作树现场">
          <p className="result__headline">
            工作树现场 · {inspect.dirty ? `有未提交改动（${inspect.entries.length} 项）` : "工作区干净"}
          </p>
          <Facts
            rows={[
              ["路径", <span className="mono">{inspect.canonical_path}</span>],
              ["分支", <span className="mono">{inspect.branch || "—"}</span>],
              [
                "最新提交 OID",
                inspect.head_oid ? <IdWithCopy id={inspect.head_oid} label="复制工作树提交 OID" /> : "—",
              ],
              ["提交标题", inspect.head_subject || "—"],
              ["未提交改动", inspect.dirty ? `有（${inspect.entries.length} 项）` : "无"],
              ["改动条目", inspect.entries.length > 0 ? inspect.entries.join("、") : "—"],
              ["观测时间", formatTime(inspect.observed_at)],
            ]}
          />
        </div>
      )}

      {!writesClosed && showStop && stopOpen && (
        <form
          className="form-row"
          aria-label="停止运行表单"
          onSubmit={(ev) => {
            ev.preventDefault();
            submitStop();
          }}
        >
          <Field
            label="停止动作"
            info={{
              summary: "选择怎样请求停止这次运行。",
              constraints: [
                "terminate：强制终止进程，不等待当前回合做完。",
                "interrupt：只发 Ctrl+C 中断请求，让进程自己收尾。",
              ],
            }}
          >
            <Select
              aria-label="停止动作"
              value={stopAction}
              onChange={(ev) => setStopAction(ev.target.value as RunStopAction)}
            >
              <option value="terminate">强制终止进程（terminate）</option>
              <option value="interrupt">请求 Ctrl+C 中断（interrupt）</option>
            </Select>
          </Field>
          <Field
            label="停止原因"
            info={{
              summary: "记录为什么请求停止这次运行；会随停止意图保留。",
              examples: [{ label: "原因", value: "方向已改，先停下来" }],
            }}
          >
            <TextInput
              aria-label="停止原因"
              value={stopReason}
              placeholder="例如：方向已改，先停下来"
              onChange={(ev) => setStopReason(ev.target.value)}
            />
          </Field>
          <button type="submit" className="button button--danger" disabled={stopActionState.busy || !stopReason.trim()}>
            确认停止
          </button>
          <button
            type="button"
            className="button button--quiet"
            disabled={stopActionState.busy}
            onClick={() => setStopOpen(false)}
          >
            先不停止
          </button>
          <p className="label section__note" style={{ flexBasis: "100%" }}>
            {stopAction === "interrupt"
              ? "interrupt 只向进程发送 Ctrl+C 中断请求，让它自己收尾；进程不一定马上退出，是否释放仍以服务端核对结论为准。"
              : "terminate 会通知节点强制终止进程，不会等它把当前回合做完；是否释放仍以服务端核对结论为准。"}
          </p>
        </form>
      )}
      <Alert message={stopActionState.error} />
      {stopResult && (
        <div className="result" role="region" aria-label="停止结果">
          <p className="result__headline">
            {stopResult.already_ended
              ? `停止请求 ${stopResult.action} · 执行此前已结束（无需再停止）`
              : `停止请求 ${stopResult.action} · 状态 ${stopResult.state} · ${stopResult.released ? "已释放" : "尚未确认停止"}`}
          </p>
          <Facts
            rows={[
              ...(stopResult.already_ended
                ? ([["执行状态", "执行此前已结束（无需再停止）"]] as [string, React.ReactNode][])
                : []),
              ["停止意图", <span className="mono">{stopResult.stop_intent_id || "—"}</span>],
              ["动作", stopActionLabel(stopResult.action)],
              ["状态", stopResult.state],
              [
                "是否释放",
                stopResult.already_ended ? "此前已结束，无需再释放" : stopResult.released ? "已释放" : "未释放",
              ],
              ...(stopResult.release_proof_id
                ? ([["释放证明", <span className="mono">{stopResult.release_proof_id}</span>]] as [string, React.ReactNode][])
                : []),
              ["说明", stopResult.detail || "—"],
            ]}
          />
          {!stopResult.released && !stopResult.already_ended && (
            <p className="label" role="status">
              尚未确认停止，仍占用分工：回执只是请求，服务端核对确认结束之后才会释放。
            </p>
          )}
        </div>
      )}

      {!writesClosed && showCleanup && cleanupOpen && (
        <form
          className="form-row"
          aria-label="清理工作树表单"
          onSubmit={(ev) => {
            ev.preventDefault();
            submitCleanup();
          }}
        >
          <Field
            label="清理原因"
            info={{
              summary: "记录为什么清理这次运行的工作树；会随清理记录保留。",
              examples: [{ label: "原因", value: "运行已确认结束，清理现场" }],
            }}
          >
            <TextInput
              aria-label="清理原因"
              value={cleanupReason}
              placeholder="例如：运行已确认结束，清理现场"
              onChange={(ev) => setCleanupReason(ev.target.value)}
            />
          </Field>
          <button type="submit" className="button" disabled={cleanupAction.busy || !cleanupReason.trim()}>
            确认清理工作树
          </button>
          <button
            type="button"
            className="button button--quiet"
            disabled={cleanupAction.busy}
            onClick={() => setCleanupOpen(false)}
          >
            先不清理
          </button>
          <p className="label section__note" style={{ flexBasis: "100%" }}>
            只清理已结束运行的工作树：有未提交改动或仍有活跃执行时服务端会拒绝，并列出原因。
          </p>
        </form>
      )}
      <Alert message={cleanupAction.error} />
      {cleanupResult && (
        <div className="result" role="region" aria-label="工作树清理结果">
          <p className="result__headline">
            工作树清理 {cleanupResult.cleaned ? "已完成" : "未完成"} · 分支
            {cleanupResult.branch_deleted ? "已删除" : "保留"}
          </p>
          <Facts
            rows={[
              ["已清理", cleanupResult.cleaned ? "是" : "否"],
              ["工作树路径", <span className="mono">{cleanupResult.canonical_path}</span>],
              ["分支", <span className="mono">{cleanupResult.branch || "—"}</span>],
              ["分支已删除", cleanupResult.branch_deleted ? "是" : "否"],
              ["提交", cleanupResult.head_oid ? <IdWithCopy id={cleanupResult.head_oid} label="复制工作树提交 OID" /> : "—"],
              ["说明", cleanupResult.detail || "—"],
            ]}
          />
        </div>
      )}

      {writesClosed && (
        <p className="label section__note" role="note">
          任务或项目已归档：运行现场只读，停止、清理与首条指令投递都已收起。
        </p>
      )}

      <Alert message={deliverAction.error} />
      {deliveryResult && (
        <div className="result" role="region" aria-label="首条指令投递结果">
          <p className="result__headline">
            投递结论 {deliveryResult.verdict} · {deliveryResult.claimed ? "已登记投递" : "未登记投递"}
          </p>
          <Facts
            rows={[
              ["结论", deliveryResult.verdict],
              ["已登记投递", deliveryResult.claimed ? "是" : "否"],
              ["此前已登记", deliveryResult.already_claimed ? "是" : "否"],
              ["状态", deliveryResult.state || "—"],
              ["是否发出", deliveryResult.sent ? "已发出" : "未发出"],
              ["目标地址", deliveryResult.target_address || "—"],
              [
                "未就绪原因",
                deliveryResult.reasons.length > 0
                  ? deliveryResult.reasons.map(firstInstructionReasonLabel).join("；")
                  : "—",
              ],
              ...(deliveryResult.refused_by
                ? ([["本地拒绝", firstInstructionReasonLabel(deliveryResult.refused_by)]] as [string, React.ReactNode][])
                : []),
              ["说明", deliveryResult.detail || "—"],
            ]}
          />
        </div>
      )}
    </div>
  );
}

/** BlockerAction 是阻塞码对应的一键修复入口；未知码不给动作。 */
export type BlockerAction = { label: string; onClick: () => void; hint?: string };

export function BlockerList(props: {
  blockers: BlockerView[];
  /** 可选：按阻塞码给出就地修复动作（默认无动作，既有调用点零变化）。 */
  actions?: (blocker: BlockerView) => BlockerAction[];
}): JSX.Element | null {
  if (props.blockers.length === 0) return null;
  return (
    <ul className="blockers" aria-label="阻塞项">
      {props.blockers.map((blocker, index) => {
        const actions = props.actions ? props.actions(blocker) : [];
        return (
          <li key={`${blocker.code}-${index}`}>
            <span className="label mono">{blocker.code}</span> {blocker.message}
            {actions.length > 0 && (
              <span className="blockers__actions">
                {actions.map((action) => (
                  <span className="blockers__action" key={action.label}>
                    <button type="button" className="button button--sm" onClick={action.onClick}>
                      {action.label}
                    </button>
                    {action.hint && <InfoTip label={action.label} info={action.hint} />}
                  </span>
                ))}
              </span>
            )}
          </li>
        );
      })}
    </ul>
  );
}

export function reviewStateLabel(state: string): string {
  switch (state) {
    case "none":
      return "未复核";
    case "passed":
      return "已通过";
    case "rejected":
      return "已打回";
    default:
      return state;
  }
}

/** IdWithCopy 显示一段等宽 ID，旁边带一键复制按钮。 */
function IdWithCopy(props: { id: string; label: string }): JSX.Element {
  return (
    <span className="entity-chip-group">
      <span className="mono">{props.id}</span>
      <CopyButton value={props.id} label={props.label} />
    </span>
  );
}

/** botRow 把分工里的 bot_id 解析成可读的 Bot 名字；点击芯片滑出 Bot 速览。 */
function botRow(assignment: AssignmentView, bots: BotView[], onPeek?: (target: PeekTarget) => void): JSX.Element {
  const found = bots.find((bot) => bot.id === assignment.bot_id);
  return (
    <EntityChip
      kind="bot"
      id={assignment.bot_id}
      name={found ? found.name : null}
      subtitle={found ? `Bot · ${found.name}` : undefined}
      copyable
      onPeek={
        onPeek
          ? () => onPeek({ kind: "bot", projectId: assignment.project_id, botId: assignment.bot_id })
          : undefined
      }
    />
  );
}

/** bindingRow 把 binding_id 解析成绑定目录与确认状态；点击芯片滑出绑定速览。 */
function bindingRow(
  assignment: AssignmentView,
  bindings: BindingView[],
  onPeek?: (target: PeekTarget) => void,
): JSX.Element {
  const found = bindings.find((binding) => binding.id === assignment.binding_id);
  const state = found ? (found.state === "confirmed" ? "已确认" : "待确认") : null;
  return (
    <EntityChip
      kind="binding"
      id={assignment.binding_id ?? ""}
      name={found ? found.canonical_path : null}
      subtitle={found ? `${found.canonical_path} · ${state}` : `绑定 ${assignment.binding_id}（本地列表里没有它）`}
      copyable
      onPeek={
        onPeek
          ? () => onPeek({ kind: "binding", projectId: assignment.project_id, bindingId: assignment.binding_id ?? "" })
          : undefined
      }
    />
  );
}

/** planNodeRow 显示预检计划里的节点芯片；点击滑出节点速览。 */
function planNodeRow(
  node: PreflightView["plan"]["node"],
  onPeek?: (target: PeekTarget) => void,
): JSX.Element | string {
  if (!node) return "计划里没有节点";
  return (
    <EntityChip
      kind="node"
      id={node.node_id}
      name={node.display_name}
      subtitle={`节点 · ${node.display_name}${node.identity_trusted ? "" : "（身份未确认）"}`}
      copyable
      onPeek={onPeek ? () => onPeek({ kind: "node", nodeId: node.node_id }) : undefined}
    />
  );
}

/** planBindingRow 显示预检计划里的绑定芯片；点击滑出绑定速览。 */
function planBindingRow(
  binding: PreflightView["plan"]["binding"],
  projectId: string | undefined,
  onPeek?: (target: PeekTarget) => void,
): JSX.Element | string {
  if (!binding) return "计划里没有绑定";
  return (
    <EntityChip
      kind="binding"
      id={binding.binding_id}
      name={binding.canonical_path}
      subtitle={`绑定 · ${binding.canonical_path}`}
      copyable
      onPeek={
        onPeek && projectId
          ? () => onPeek({ kind: "binding", projectId, bindingId: binding.binding_id })
          : undefined
      }
    />
  );
}
