// 任务工作台：一个任务的分工、派发、交付、运行与验收都在这里收口。
//
// 三个分区用分段页签切换：分工推进（含每条分工的生命周期步进器）、人工验收、
// 任务风险操作（取消任务，物理隔离在危险区里）。新建分工不再常驻大表单，而是
// 右上角按钮打开的抽屉；抽屉里缺 Bot 或绑定时就地补齐并自动回填，不再把人打发
// 去项目页折返。终端与四类状态交给常驻的 <TerminalDock> 承载：在任务列表右侧
// 打开工作台时默认带停靠栏（边看终端边推进分工）；在任务详情页内嵌时由页面的
// 停靠栏统一承载（`hideTerminalDock`），不会重复挂两个。
//
// 实体不再只显示裸 ID：任务、项目是实体芯片 + 一键复制，分工里的 Bot 与绑定
// 解析成可读名，点击芯片直接滑出 <EntityPeekDrawer> 就地速览。
// 所有写动作都走既有接口，带上页面读到的修订。

import { useCallback, useEffect, useRef, useState } from "react";

import type {
  AcceptanceReviewView,
  BindingView,
  BotView,
  LuWuClient,
  NodeView,
  RepositoryView,
  TaskView,
  TaskCancelView,
} from "../../api/client";
import { useBusinessEvents } from "../events/eventBus";
import { EntityPeekDrawer, type PeekTarget } from "../peek/EntityPeekDrawer";
import {
  Alert,
  CheckField,
  ConfirmDialog,
  CopyButton,
  Drawer,
  EntityChip,
  Facts,
  Field,
  SegmentedTabs,
  Select,
  TextArea,
  TextInput,
  describeError,
  useAction,
} from "../ui/controls";
import { IconPlus } from "../ui/icons";
import { AcceptancePanel, VERIFICATION_METHOD_LABELS, taskStateLabel } from "./AcceptancePanel";
import {
  AssignmentPanel,
  PrerequisiteEditor,
  prerequisiteDraftComplete,
  prerequisiteInputOf,
  reviewStateLabel,
  type PrerequisiteDraft,
} from "./AssignmentPanel";
import { BindingQuickCreateDialog, BotQuickCreateDialog } from "./QuickCreateDrawers";
import { CopyTaskStructureDrawer } from "./QuickRunDrawer";
import { TerminalDock } from "./TerminalDock";

export type TaskWorkbenchProps = {
  client: LuWuClient;
  taskId: string;
  /** 打开任务详情页（终端与四类状态在那里）。 */
  onOpenDetail?: (taskId: string) => void;
  /** 任务详情页已经挂了常驻停靠栏：这里不再重复挂一个。 */
  hideTerminalDock?: boolean;
  /** 待处理阻塞变化时通知外壳刷新角标。 */
  onPendingBlocksChanged?: () => void;
  /**
   * 任务所属项目是否已归档（#89）：归档项目下的既有任务同样按逻辑删除对待，
   * 工作台 / 分工 / 验收的写入口全收起，只留只读与查看。
   */
  projectArchived?: boolean;
  /** 工作台写动作或事件刷新之后通知外层（任务页左列据此同步刷新， #98）。 */
  onChanged?: () => void;
  /** 外层能把指定任务设为当前任务时（复制任务结构成功后「打开新任务」， #98）。 */
  onOpenTask?: (taskId: string) => void;
};

type WorkbenchTab = "assignments" | "acceptance" | "cancel";

/**
 * acceptanceCapsuleText 汇总「必需验收 M/K 已满足」：K 来自任务的必需验收项，
 * M 来自验收视图里这些项的已满足判定；读不到验收视图时只如实报项数，不猜结论。
 */
export function acceptanceCapsuleText(task: TaskView, review?: AcceptanceReviewView | null): string {
  const required = task.acceptance_items.filter((item) => item.required);
  if (!review) return `必需验收 ${required.length} 项`;
  const satisfied = new Map<string, boolean>();
  for (const item of review.review?.items ?? []) satisfied.set(item.item_id, item.satisfied === true);
  const done = required.filter((item) => satisfied.get(item.item_id) === true).length;
  return `必需验收 ${done}/${required.length} 已满足`;
}

/** AcceptanceCapsule 是顶部内聚的验收项概览胶囊（任务详情与工作台共用）。 */
export function AcceptanceCapsule(props: { task: TaskView; review?: AcceptanceReviewView | null }): JSX.Element {
  const { task, review } = props;
  const required = task.acceptance_items.filter((item) => item.required);
  const satisfied = new Map<string, boolean>();
  for (const item of review?.review?.items ?? []) satisfied.set(item.item_id, item.satisfied === true);
  const done = required.filter((item) => satisfied.get(item.item_id) === true).length;
  const allDone = Boolean(review) && required.length > 0 && done === required.length;
  return (
    <span
      className={`badge acceptance-capsule${allDone ? " badge--ok" : ""}`}
      title="必需验收项按验收视图汇总：已满足 / 必需项总数"
    >
      <span className={`tick tick--${allDone ? "ok" : review ? "pending" : "off"}`} aria-hidden="true" />
      <span>{acceptanceCapsuleText(task, review)}</span>
    </span>
  );
}

/** 任务编辑抽屉里的单条验收项草稿：保留既有输入范围，不因改名而丢失。 */
type TaskEditItem = {
  stable_key: string;
  text: string;
  required: boolean;
  verification_method: string;
  input_kind: string;
  required_repos: string[];
  required_materials: string[];
  isNew: boolean;
};

/** 新建分工抽屉的初始表单（#72 dirty 守卫的基准）。 */
const EMPTY_ASSIGNMENT_FORM = {
  botId: "",
  bindingId: "",
  goal: "",
  expectedDelivery: "",
  required: true,
};

/** 编辑任务抽屉的表单快照：由任务当前值生成，用于判定草稿是否偏离初始值。 */
type TaskEditDraft = {
  title: string;
  goal: string;
  reason: string;
  items: TaskEditItem[];
};

function editTaskDraftOf(task: TaskView): TaskEditDraft {
  return {
    title: task.title,
    goal: task.goal,
    reason: "",
    items: task.acceptance_items.map((item) => ({
      stable_key: item.stable_key,
      text: item.text,
      required: item.required,
      verification_method: item.verification_method || "automated_test",
      input_kind: item.input_kind || "code",
      required_repos: item.required_repos ?? [],
      required_materials: item.required_materials ?? [],
      isNew: false,
    })),
  };
}

export function TaskWorkbench(props: TaskWorkbenchProps): JSX.Element {
  const { client, taskId } = props;
  const [task, setTask] = useState<TaskView | null>(null);
  const [bots, setBots] = useState<BotView[]>([]);
  const [bindings, setBindings] = useState<BindingView[]>([]);
  const [repositories, setRepositories] = useState<RepositoryView[]>([]);
  const [nodes, setNodes] = useState<NodeView[]>([]);
  const [acceptanceReview, setAcceptanceReview] = useState<AcceptanceReviewView | null>(null);
  const [revisionBanner, setRevisionBanner] = useState(false);
  const [optionsReady, setOptionsReady] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [tab, setTab] = useState<WorkbenchTab>("assignments");
  const [createOpen, setCreateOpen] = useState(false);
  const [form, setForm] = useState(EMPTY_ASSIGNMENT_FORM);
  const [createPrereqs, setCreatePrereqs] = useState<PrerequisiteDraft[]>([]);
  const [createPrereqError, setCreatePrereqError] = useState<string | null>(null);
  const [editTaskOpen, setEditTaskOpen] = useState(false);
  const [editTaskError, setEditTaskError] = useState<string | null>(null);
  const [editTaskForm, setEditTaskForm] = useState<TaskEditDraft>({ title: "", goal: "", reason: "", items: [] });
  const [editTaskBaseline, setEditTaskBaseline] = useState<TaskEditDraft | null>(null);
  const [botQuickOpen, setBotQuickOpen] = useState(false);
  const [bindingQuickOpen, setBindingQuickOpen] = useState(false);
  const [peekTarget, setPeekTarget] = useState<PeekTarget | null>(null);
  const [cancelReason, setCancelReason] = useState("");
  const [confirmCancel, setConfirmCancel] = useState(false);
  const [cancelled, setCancelled] = useState<TaskCancelView | null>(null);
  const [confirmArchive, setConfirmArchive] = useState(false);
  const [copyOpen, setCopyOpen] = useState(false);
  const loadRef = useRef(0);
  // 外层通知（任务页左列同步刷新）：用 ref 传，避免改写 refresh 的依赖把整页反复重载。
  const onChangedRef = useRef(props.onChanged);
  onChangedRef.current = props.onChanged;
  const createAssignment = useAction();
  const cancelAction = useAction();
  const editTaskAction = useAction();
  const archiveAction = useAction();
  const restoreTaskAction = useAction();

  const refresh = useCallback(async () => {
    const ticket = ++loadRef.current;
    try {
      const loaded = await client.getTask(taskId);
      if (ticket !== loadRef.current) return;
      setTask(loaded);
      setLoadError(null);
      // 下拉里只放本项目的 Bot、绑定与仓库；没有该方法或读失败就留空，不猜。
      // 节点清单与验收视图是工作台的透传上下文：读不到就降级为空，不阻塞主流程。
      const [botList, bindingList, repoList, nodeList, reviewView] = await Promise.all([
        typeof client.listBots === "function"
          ? client.listBots(loaded.project_id).catch(() => [] as BotView[])
          : Promise.resolve([] as BotView[]),
        typeof client.listBindings === "function"
          ? client.listBindings(loaded.project_id).catch(() => [] as BindingView[])
          : Promise.resolve([] as BindingView[]),
        typeof client.listRepositories === "function"
          ? client.listRepositories(loaded.project_id).catch(() => [] as RepositoryView[])
          : Promise.resolve([] as RepositoryView[]),
        typeof client.listNodes === "function"
          ? client.listNodes().catch(() => [] as NodeView[])
          : Promise.resolve([] as NodeView[]),
        typeof client.acceptanceReview === "function"
          ? client.acceptanceReview(taskId).catch(() => null)
          : Promise.resolve(null),
      ]);
      if (ticket !== loadRef.current) return;
      setBots(botList ?? []);
      setBindings(bindingList ?? []);
      setRepositories(repoList ?? []);
      setNodes(nodeList ?? []);
      setAcceptanceReview(reviewView ?? null);
      setOptionsReady(true);
      // 写动作与事件刷新都在这里收口：顺带通知外层（任务页左列据此同步刷新，#98）。
      onChangedRef.current?.();
    } catch (err) {
      if (ticket !== loadRef.current) return;
      setLoadError(describeError(err));
    }
  }, [client, taskId]);

  useEffect(() => {
    setTask(null);
    setCancelled(null);
    setOptionsReady(false);
    setTab("assignments");
    setPeekTarget(null);
    setBotQuickOpen(false);
    setBindingQuickOpen(false);
    setEditTaskOpen(false);
    setCopyOpen(false);
    setCreatePrereqs([]);
    setCreatePrereqError(null);
    setNodes([]);
    setAcceptanceReview(null);
    setRevisionBanner(false);
    void refresh();
    return () => {
      loadRef.current += 1;
    };
  }, [refresh]);

  /** 是否有打开的模态层（抽屉 / 对话框）：有它时不后台刷新，只提示有远端修订。 */
  const anyDialogOpen = useCallback(
    () => typeof document !== "undefined" && Boolean(document.querySelector('[role="dialog"][aria-modal="true"]')),
    [],
  );

  // 业务事件驱动：任务 / 分工 / 交付 / 候选 / 证据有变化时静默刷新。
  // 若有抽屉或对话框开着（用户正在填表），不覆盖草稿——只在顶部亮一条修订提示，
  // 等用户自己点「刷新最新状态」。
  useBusinessEvents(() => {
    if (anyDialogOpen()) {
      setRevisionBanner(true);
      return;
    }
    setRevisionBanner(false);
    void refresh();
  }, ["task.", "assignment.", "delivery.", "candidate", "evidence"]);

  const resetCreateForm = useCallback(() => {
    setForm(EMPTY_ASSIGNMENT_FORM);
    setCreatePrereqs([]);
    setCreatePrereqError(null);
  }, []);

  const openCreate = useCallback(() => {
    createAssignment.clear();
    resetCreateForm();
    setCreateOpen(true);
  }, [createAssignment, resetCreateForm]);

  const closeCreate = useCallback(() => {
    if (createAssignment.busy) return;
    // 显式放弃（或确认放弃更改）后把草稿复位，下次打开是干净的表单。
    resetCreateForm();
    setCreateOpen(false);
  }, [createAssignment.busy, resetCreateForm]);

  // 创建分工的脏态：任一输入偏离初始值（Bot / 绑定 / 目标 / 期望交付 / 必需分工 / 前置条件）。
  const createDirty =
    form.botId !== EMPTY_ASSIGNMENT_FORM.botId ||
    form.bindingId !== EMPTY_ASSIGNMENT_FORM.bindingId ||
    form.goal !== EMPTY_ASSIGNMENT_FORM.goal ||
    form.expectedDelivery !== EMPTY_ASSIGNMENT_FORM.expectedDelivery ||
    form.required !== EMPTY_ASSIGNMENT_FORM.required ||
    createPrereqs.length > 0;

  const openEditTask = useCallback(() => {
    if (!task) return;
    editTaskAction.clear();
    setEditTaskError(null);
    const draft = editTaskDraftOf(task);
    setEditTaskForm(draft);
    setEditTaskBaseline(draft);
    setEditTaskOpen(true);
  }, [task, editTaskAction]);

  const closeEditTask = useCallback(() => {
    if (editTaskAction.busy) return;
    // 显式放弃（或确认放弃更改）后复位到打开时的任务快照。
    if (editTaskBaseline) setEditTaskForm(editTaskBaseline);
    setEditTaskError(null);
    setEditTaskOpen(false);
  }, [editTaskAction.busy, editTaskBaseline]);

  const editTaskDirty =
    editTaskBaseline !== null && JSON.stringify(editTaskForm) !== JSON.stringify(editTaskBaseline);

  if (loadError) {
    return (
      <p role="alert" className="alert">
        {loadError}
      </p>
    );
  }
  if (!task) return <p className="label loading-line">正在读取任务……</p>;

  const canCreateBot = typeof client.createBot === "function";
  const canCreateBinding = typeof client.createBinding === "function";
  // 归档任务 = 逻辑删除（#88）：状态为 archived 或带归档时间都按已删除对待，写入口全收起。
  const archivedTask = task.state === "archived" || task.archived_at != null;
  // 归档项目下的既有任务同样不可写（#89）：父级项目归档即逻辑删除，写入口一并收起。
  const projectArchived = props.projectArchived === true;
  /** writesClosed：任务或它的项目已归档时，工作台只留只读与查看。 */
  const writesClosed = archivedTask || projectArchived;
  const readOnlyNote = archivedTask
    ? "任务已归档：分工与验收都是只读，恢复任务后才能新建分工、派发、预检或验收。"
    : projectArchived
      ? "项目已归档：这个任务的分工与验收都是只读，恢复项目后才能新建分工、派发、预检或验收。"
      : null;
  const canEditTask =
    typeof client.updateTask === "function" && task.state !== "accepted" && !writesClosed;
  // 归档任务：只在客户端实现了 archiveTask、任务尚未归档、且没有活跃执行时给出入口（#83）。
  const canArchiveTask =
    typeof client.archiveTask === "function" && !writesClosed && (task.active_run_count ?? 0) === 0;
  const canRestoreTask = typeof client.restoreTask === "function" && archivedTask;
  // 复制任务结构（#98）：归档（逻辑删除）后不提供；只新建对象，不动模板任务。
  const canCopyStructure = !writesClosed && typeof client.createTask === "function";

  const submitRestoreTask = () => {
    if (restoreTaskAction.busy) return;
    void restoreTaskAction.run(async () => {
      await client.restoreTask(task.id, task.revision);
      await refresh();
    });
  };

  const submitArchiveTask = () => {
    if (archiveAction.busy) return;
    void archiveAction.run(async () => {
      await client.archiveTask(task.id, task.revision);
      setConfirmArchive(false);
      await refresh();
    });
  };

  const panel = (
    <div className="panel" role="region" aria-label={`任务 ${task.title}`}>
      {revisionBanner && (
        <div className="revision-banner" role="status">
          <span>服务端状态已更新 ·</span>
          <button
            type="button"
            className="button button--sm"
            onClick={() => {
              setRevisionBanner(false);
              void refresh();
            }}
          >
            刷新最新状态
          </button>
        </div>
      )}
      <div className="panel__head">
        <div style={{ minWidth: 0 }}>
          <div className="row__headline">
            <h3 className="panel__title">{task.title}</h3>
            <span className="badge">{taskStateLabel(task.state)}</span>
            <AcceptanceCapsule task={task} review={acceptanceReview} />
            <span className="label mono">修订 {task.revision}</span>
            {canEditTask && (
              <button type="button" className="button button--sm button--quiet" onClick={openEditTask}>
                编辑任务
              </button>
            )}
          </div>
          <p className="task__goal">{task.goal}</p>
        </div>
        <div className="row__actions">
          {canRestoreTask && (
            <button
              type="button"
              className="button button--primary"
              disabled={restoreTaskAction.busy}
              onClick={() => void submitRestoreTask()}
            >
              恢复任务（取消归档）
            </button>
          )}
          {canCopyStructure && (
            <button
              type="button"
              className="button button--quiet"
              onClick={() => {
                editTaskAction.clear();
                setCopyOpen(true);
              }}
            >
              复制任务结构
            </button>
          )}
          {props.onOpenDetail && (
            <button type="button" className="button button--quiet" onClick={() => props.onOpenDetail?.(task.id)}>
              打开任务详情与终端
            </button>
          )}
        </div>
      </div>
      <Facts
        rows={[
          ["任务 ID", <EntityChip kind="task" id={task.id} copyable />],
          ["项目", <EntityChip kind="project" id={task.project_id} copyable />],
        ]}
      />
      <Alert message={restoreTaskAction.error} />

      <div className="form-row" style={{ marginTop: 12, alignItems: "center" }}>
        <SegmentedTabs<WorkbenchTab>
          label="任务工作台分区"
          value={tab}
          onChange={setTab}
          options={[
            { value: "assignments", label: "分工推进", count: task.assignments.length },
            { value: "acceptance", label: "人工验收" },
            { value: "cancel", label: "任务风险操作（取消任务）" },
          ]}
        />
      </div>

      {/* ------------------------------------------------------ 分工推进 */}
      {tab === "assignments" && (
        <section className="section" aria-label="分工">
          <div className="panel__head">
            <h4 className="section__title">分工</h4>
            {/* 归档任务 = 逻辑删除（#88）：不再给「新建分工」入口，只留既有分工的只读查看。 */}
            {!writesClosed && (
              <button type="button" className="button button--primary" onClick={openCreate}>
                <IconPlus size={14} />
                新建分工
              </button>
            )}
          </div>
          {readOnlyNote && (
            <p className="label section__note" role="note">
              {readOnlyNote}
            </p>
          )}
          {!writesClosed && optionsReady && bots.length === 0 && (
            <p className="label">这个项目还没有 Bot：点「新建分工」里的「就地新建 Bot」直接建一个。</p>
          )}

          {task.assignments.length === 0 ? (
            <p className="label">这个任务还没有分工。</p>
          ) : (
            <ul className="rows">
              {task.assignments.map((assignment) => (
                <li className="row row--stack" key={assignment.id}>
                  <div>
                    <div className="row__headline">
                      <span className="row__title">{assignment.goal ?? "（未填写目标）"}</span>
                      <span className="label mono">{assignment.id}</span>
                      <CopyButton value={assignment.id} label={`复制分工 ${assignment.id} 的 ID`} />
                      <span className="label">复核：{reviewStateLabel(assignment.review_state ?? "none")}</span>
                      {assignment.required === false && <span className="label">非必需</span>}
                    </div>
                    <AssignmentPanel
                      client={client}
                      assignmentId={assignment.id}
                      bots={bots}
                      repositories={repositories}
                      bindings={bindings}
                      siblingAssignments={task.assignments}
                      taskState={task.state}
                      taskArchived={archivedTask}
                      projectArchived={projectArchived}
                      onChanged={refresh}
                      onPeek={setPeekTarget}
                    />
                  </div>
                </li>
              ))}
            </ul>
          )}

          <Drawer
            open={createOpen}
            width="lg"
            title="创建分工"
            subtitle={task.title}
            onClose={closeCreate}
            dirty={createDirty}
          >
            <form
              aria-label="创建分工表单"
              style={{ display: "flex", flexDirection: "column", gap: 12 }}
              onSubmit={(ev) => {
                ev.preventDefault();
                if (!form.botId || !form.goal.trim()) return;
                if (createPrereqs.some((p) => !prerequisiteDraftComplete(p))) {
                  setCreatePrereqError("有前置条件还没填完整：上游分工、交付 ID、目标节点与 40/64 位提交 OID 都需要填写。");
                  return;
                }
                setCreatePrereqError(null);
                void createAssignment.run(async () => {
                  await client.createAssignment(task.id, {
                    bot_id: form.botId,
                    required: form.required,
                    goal: form.goal.trim(),
                    ...(form.bindingId ? { binding_id: form.bindingId } : {}),
                    ...(form.expectedDelivery.trim() ? { expected_delivery: form.expectedDelivery.trim() } : {}),
                    ...(createPrereqs.length > 0 ? { prerequisites: prerequisiteInputOf(createPrereqs) } : {}),
                  });
                  resetCreateForm();
                  setCreateOpen(false);
                  await refresh();
                });
              }}
            >
              {bots.length === 0 && (
                <p className="label">
                  这个项目还没有 Bot：点下面「就地新建 Bot」建一个，建好会自动回填到 Bot 下拉框。
                </p>
              )}
              <div className="form-row" style={{ alignItems: "flex-end" }}>
                <Field
                  label="Bot"
                  info={{
                    summary: "执行这条分工的 Bot，只能从本项目的 Agent 预设里选。",
                    constraints: ["列表为空时点旁边「就地新建 Bot」，建好会自动回填到这里。"],
                  }}
                >
                  <Select
                    aria-label="分工的 Bot"
                    value={form.botId}
                    onChange={(ev) => setForm({ ...form, botId: ev.target.value })}
                  >
                    <option value="">选择 Bot</option>
                    {bots.map((bot) => (
                      <option key={bot.id} value={bot.id}>
                        {bot.name}
                      </option>
                    ))}
                  </Select>
                </Field>
                {canCreateBot && (
                  <button
                    type="button"
                    className="button button--sm button--quiet"
                    onClick={() => setBotQuickOpen(true)}
                  >
                    <IconPlus size={14} />
                    就地新建 Bot
                  </button>
                )}
              </div>
              <div className="form-row" style={{ alignItems: "flex-end" }}>
                <Field
                  label="绑定（可选）"
                  info={{
                    summary: "这条分工在哪个已登记的仓库副本（绑定）上执行。",
                    constraints: ["留空表示先不指定仓库副本，预检前再补。"],
                    examples: [{ label: "已登记绑定", value: "/srv/luwu/core" }],
                  }}
                >
                  <Select
                    value={form.bindingId}
                    onChange={(ev) => setForm({ ...form, bindingId: ev.target.value })}
                  >
                    <option value="">不绑定</option>
                    {bindings.map((binding) => (
                      <option key={binding.id} value={binding.id}>
                        {binding.canonical_path}
                      </option>
                    ))}
                  </Select>
                </Field>
                {canCreateBinding && (
                  <button
                    type="button"
                    className="button button--sm button--quiet"
                    onClick={() => setBindingQuickOpen(true)}
                  >
                    <IconPlus size={14} />
                    就地登记绑定
                  </button>
                )}
              </div>
              <Field
                label="这条分工要做什么"
                info={{
                  summary: "交给该 Bot 的一段可交付目标，写清要完成什么。",
                  examples: [{ label: "实现", value: "补上任务工作台的验收面板" }],
                }}
              >
                <TextInput
                  value={form.goal}
                  placeholder="例如：补上任务工作台的验收面板"
                  onChange={(ev) => setForm({ ...form, goal: ev.target.value })}
                />
              </Field>
              <Field
                label="期望交付（可选）"
                info={{
                  summary: "对交付物的预期描述：期望的提交、报告或产物。",
                  examples: [
                    { label: "提交", value: "一个通过全部测试的提交" },
                    { label: "报告", value: "一份说明改动范围的交付摘要" },
                  ],
                }}
              >
                <TextInput
                  value={form.expectedDelivery}
                  placeholder="例如：一个通过全部测试的提交"
                  onChange={(ev) => setForm({ ...form, expectedDelivery: ev.target.value })}
                />
              </Field>
              <CheckField
                label="必需分工"
                ariaLabel="必需分工"
                checked={form.required}
                info={{
                  summary: "必需分工全部复核通过之后，任务才允许验收通过。",
                }}
                onChange={(checked) => setForm({ ...form, required: checked })}
              />
              <PrerequisiteEditor
                value={createPrereqs}
                onChange={setCreatePrereqs}
                siblings={task.assignments}
                disabled={createAssignment.busy}
              />
              <Alert message={createPrereqError} />
              <Alert message={createAssignment.error} />
              <div className="form-row">
                <button type="submit" className="button button--primary" disabled={createAssignment.busy}>
                  创建分工
                </button>
                <button
                  type="button"
                  className="button button--quiet"
                  disabled={createAssignment.busy}
                  onClick={closeCreate}
                >
                  先不创建
                </button>
              </div>
            </form>
          </Drawer>

        </section>
      )}

      {/* ------------------------------------------------------ 人工验收 */}
      {tab === "acceptance" && (
        <AcceptancePanel
          client={client}
          taskId={task.id}
          taskRevision={task.revision}
          taskState={task.state}
          taskArchived={archivedTask}
          projectArchived={projectArchived}
          onChanged={refresh}
          task={task}
          repositories={repositories}
          nodes={nodes}
          onGoAssignments={() => setTab("assignments")}
        />
      )}

      {/* ------------------------------------------------------ 风险操作 */}
      {tab === "cancel" && (
        <section className="section" aria-label="取消任务">
          {typeof client.archiveTask === "function" && !writesClosed && (
            <section className="section" aria-label="归档任务">
              <h4 className="section__title">归档任务（从列表收起，历史保留）</h4>
              <p className="label section__note">
                归档后任务从任务列表的「全部」视图收起，可在「已归档」筛选里找回并恢复；不会删除现场文件或历史记录。
              </p>
              {canArchiveTask ? (
                <div className="form-row">
                  <button
                    type="button"
                    className="button"
                    disabled={archiveAction.busy}
                    onClick={() => {
                      archiveAction.clear();
                      setConfirmArchive(true);
                    }}
                  >
                    归档任务
                  </button>
                </div>
              ) : (
                <p className="label">任务还有活跃执行：先结束或核对运行后才能归档。</p>
              )}
              <Alert message={archiveAction.error} />
            </section>
          )}

          {archivedTask && typeof client.restoreTask === "function" && (
            <p className="label section__note">
              这个任务已归档：可在工作台头部点「恢复任务（取消归档）」重新启用。
            </p>
          )}

          {projectArchived && !archivedTask && (
            <p className="label section__note" role="note">
              项目已归档：归档任务与取消任务都已收起，这个任务只读；恢复项目后才能继续写入。
            </p>
          )}

          <ConfirmDialog
            open={confirmArchive}
            title="归档任务"
            description="归档后任务从任务列表的「全部」视图收起，历史记录与验收快照保留可查，不会删除任何现场文件；之后可在「已归档」筛选里找回并恢复。"
            confirmLabel="确认归档"
            cancelLabel="先不归档"
            busy={archiveAction.busy}
            onCancel={() => {
              if (archiveAction.busy) return;
              setConfirmArchive(false);
              archiveAction.clear();
            }}
            onConfirm={submitArchiveTask}
          >
            <Alert message={archiveAction.error} />
          </ConfirmDialog>

          {/* 归档任务 = 逻辑删除（#88）：取消任务是写入口，归档后连表单一起收起。 */}
          {!writesClosed && (
            <div className="danger-zone">
              <h4 className="danger-zone__title">取消任务（不会释放或清理现场）</h4>
              <p className="label section__note">
                取消只结束「继续派发」的意图，并记下每条活跃执行的停止意图；它不会自己停掉远端进程，也不会释放或清理现场。
              </p>
              <form
                className="form-row"
                onSubmit={(ev) => {
                  ev.preventDefault();
                  if (!cancelReason.trim()) return;
                  setConfirmCancel(true);
                }}
              >
                <Field
                  label="取消原因"
                  info={{
                    summary: "记录为什么取消这个任务。",
                    constraints: [
                      "取消只结束继续派发的意图，并登记停止意图；不会自动停掉远端进程。",
                      "不释放名额，也不清理现场；旧进程可能仍在运行并继续计费。",
                    ],
                    examples: [{ label: "不再需要", value: "需求已由另一个任务覆盖" }],
                  }}
                >
                  <TextInput
                    aria-label="取消原因"
                    value={cancelReason}
                    placeholder="例如：需求已由另一个任务覆盖"
                    onChange={(ev) => setCancelReason(ev.target.value)}
                  />
                </Field>
                <button
                  type="submit"
                  className="button button--danger"
                  disabled={cancelAction.busy || !cancelReason.trim()}
                >
                  取消任务
                </button>
              </form>
              <Alert message={cancelAction.error} />
            </div>
          )}

          <ConfirmDialog
            open={confirmCancel}
            danger
            title="确认取消这个任务？"
            description="取消只登记停止意图；它不会自动停掉远端进程，也不会释放名额或删除现场。"
            confirmLabel="确认取消"
            cancelLabel="先不取消"
            busy={cancelAction.busy}
            onCancel={() => setConfirmCancel(false)}
            onConfirm={() =>
              void cancelAction.run(async () => {
                const result = await client.cancelTask(task.id, cancelReason.trim(), task.revision);
                setCancelled(result);
                setCancelReason("");
                setConfirmCancel(false);
                await refresh();
              })
            }
          />

          {cancelled && (
            <div className="result" role="region" aria-label="取消结果">
              <p className="result__headline">
                已记下取消 · 任务状态 {taskStateLabel(cancelled.state)} · 修订 {cancelled.revision_before} →{" "}
                {cancelled.revision_after}
              </p>
              <Facts
                rows={[
                  ["活跃执行", cancelled.active_run_ids.length > 0 ? cancelled.active_run_ids.join("、") : "没有"],
                  [
                    "停止意图",
                    cancelled.stop_intents.length === 0
                      ? "没有"
                      : cancelled.stop_intents.map((stop) => `${stop.action}（${stop.state}）`).join("；"),
                  ],
                  ["执行已释放", cancelled.runs_released ? "是" : "否"],
                  ["现场已删除", cancelled.scene_deleted ? "是" : "否"],
                ]}
              />
            </div>
          )}
        </section>
      )}

          {/* 编辑任务与验收项：已验收 / 已归档的任务不提供入口，调整范围须先显式重开。 */}
          <Drawer
            open={editTaskOpen}
            width="lg"
            title="编辑任务"
            subtitle={task.title}
            onClose={closeEditTask}
            dirty={editTaskDirty}
          >
            <form
              aria-label="编辑任务表单"
              style={{ display: "flex", flexDirection: "column", gap: 12 }}
              onSubmit={(ev) => {
                ev.preventDefault();
                if (typeof client.updateTask !== "function") return;
                const title = editTaskForm.title.trim();
                if (!title) {
                  setEditTaskError("任务标题不能为空。");
                  return;
                }
                for (const item of editTaskForm.items) {
                  if (!item.text.trim()) {
                    setEditTaskError("每条验收项都需要填写描述。");
                    return;
                  }
                  if (item.isNew && !item.stable_key.trim()) {
                    setEditTaskError("新增的验收项需要填写标识（stable_key）。");
                    return;
                  }
                }
                const keys = editTaskForm.items.map((item) => item.stable_key.trim());
                if (new Set(keys).size !== keys.length) {
                  setEditTaskError("验收项标识（stable_key）不能重复。");
                  return;
                }
                setEditTaskError(null);
                const input = {
                  title,
                  goal: editTaskForm.goal.trim(),
                  acceptance_items: editTaskForm.items.map((item) => ({
                    stable_key: item.stable_key.trim(),
                    text: item.text.trim(),
                    required: item.required,
                    verification_method: item.verification_method,
                    ...(item.input_kind ? { input_kind: item.input_kind } : {}),
                    ...(item.required_repos.length > 0 ? { required_repos: item.required_repos } : {}),
                    ...(item.required_materials.length > 0 ? { required_materials: item.required_materials } : {}),
                  })),
                  reason: editTaskForm.reason.trim() || "工作台修订任务",
                };
                void editTaskAction.run(async () => {
                  await client.updateTask(task.id, input, task.revision);
                  setEditTaskOpen(false);
                  await refresh();
                });
              }}
            >
              <Field
                label="任务标题"
                info={{
                  summary: "任务的简短标题，用来在任务列表里辨认。",
                  examples: [{ label: "标题", value: "把派发做成人工确认" }],
                }}
              >
                <TextInput
                  aria-label="任务标题"
                  value={editTaskForm.title}
                  onChange={(ev) => setEditTaskForm({ ...editTaskForm, title: ev.target.value })}
                />
              </Field>
              <Field
                label="任务目标"
                info={{
                  summary: "这个任务要整体达到什么目标。",
                }}
              >
                <TextInput
                  aria-label="任务目标"
                  value={editTaskForm.goal}
                  onChange={(ev) => setEditTaskForm({ ...editTaskForm, goal: ev.target.value })}
                />
              </Field>
              <div>
                <div className="field__head">
                  <span className="field__label">验收项</span>
                </div>
                {editTaskForm.items.map((item, index) => (
                  <div key={`${item.stable_key}-${index}`} className="form-row" style={{ alignItems: "flex-end" }}>
                    {item.isNew ? (
                      <Field
                        label={`验收项 ${index + 1} 标识`}
                        info={{
                          summary: "验收项的稳定 key：同一标识的改动会生成新的修订。",
                          examples: [{ label: "标识", value: "item-1" }],
                        }}
                      >
                        <TextInput
                          aria-label={`验收项 ${index + 1} 标识`}
                          mono
                          value={item.stable_key}
                          placeholder="例如：item-1"
                          onChange={(ev) =>
                            setEditTaskForm({
                              ...editTaskForm,
                              items: editTaskForm.items.map((row, at) =>
                                at === index ? { ...row, stable_key: ev.target.value } : row,
                              ),
                            })
                          }
                        />
                      </Field>
                    ) : (
                      <span className="label mono">{item.stable_key}</span>
                    )}
                    <Field
                      label={`验收项 ${index + 1} 描述`}
                      info={{
                        summary: "一条可判断是否满足的验收要求。",
                      }}
                    >
                      <TextInput
                        aria-label={`验收项 ${index + 1} 描述`}
                        value={item.text}
                        onChange={(ev) =>
                          setEditTaskForm({
                            ...editTaskForm,
                            items: editTaskForm.items.map((row, at) =>
                              at === index ? { ...row, text: ev.target.value } : row,
                            ),
                          })
                        }
                      />
                    </Field>
                    <Field
                      label={`验收项 ${index + 1} 验证方式`}
                      info={{
                        summary: "如何验证这条验收项：自动化测试、人工测试、人工评审或混合。",
                      }}
                    >
                      <Select
                        aria-label={`验收项 ${index + 1} 验证方式`}
                        value={item.verification_method}
                        onChange={(ev) =>
                          setEditTaskForm({
                            ...editTaskForm,
                            items: editTaskForm.items.map((row, at) =>
                              at === index ? { ...row, verification_method: ev.target.value } : row,
                            ),
                          })
                        }
                      >
                        {Object.entries(VERIFICATION_METHOD_LABELS).map(([value, label]) => (
                          <option key={value} value={value}>
                            {label}
                          </option>
                        ))}
                      </Select>
                    </Field>
                    <CheckField
                      label={`验收项 ${index + 1} 必需`}
                      ariaLabel={`验收项 ${index + 1} 必需`}
                      checked={item.required}
                      info={{
                        summary: "必需验收项不满足时，任务不能通过验收。",
                      }}
                      onChange={(checked) =>
                        setEditTaskForm({
                          ...editTaskForm,
                          items: editTaskForm.items.map((row, at) =>
                            at === index ? { ...row, required: checked } : row,
                          ),
                        })
                      }
                    />
                    {item.isNew && (
                      <button
                        type="button"
                        className="button button--sm button--quiet"
                        aria-label={`删除验收项 ${index + 1}`}
                        onClick={() =>
                          setEditTaskForm({
                            ...editTaskForm,
                            items: editTaskForm.items.filter((_, at) => at !== index),
                          })
                        }
                      >
                        删除
                      </button>
                    )}
                  </div>
                ))}
                <div className="form-row">
                  <button
                    type="button"
                    className="button button--sm button--quiet"
                    onClick={() =>
                      setEditTaskForm({
                        ...editTaskForm,
                        items: [
                          ...editTaskForm.items,
                          {
                            stable_key: "",
                            text: "",
                            required: true,
                            verification_method: "automated_test",
                            input_kind: "code",
                            required_repos: [],
                            required_materials: [],
                            isNew: true,
                          },
                        ],
                      })
                    }
                  >
                    添加验收项
                  </button>
                </div>
              </div>
              <Field
                label="修订说明"
                info={{
                  summary: "说明这次修订的原因，会随任务修订记录保留。",
                  examples: [{ label: "修订说明", value: "补充一条验收项" }],
                }}
              >
                <TextArea
                  aria-label="修订说明"
                  rows={2}
                  value={editTaskForm.reason}
                  placeholder="例如：补充一条验收项"
                  onChange={(ev) => setEditTaskForm({ ...editTaskForm, reason: ev.target.value })}
                />
              </Field>
              <Alert message={editTaskError} />
              <Alert message={editTaskAction.error} />
              <div className="form-row">
                <button type="submit" className="button button--primary" disabled={editTaskAction.busy}>
                  保存任务
                </button>
                <button
                  type="button"
                  className="button button--quiet"
                  disabled={editTaskAction.busy}
                  onClick={closeEditTask}
                >
                  先不改
                </button>
              </div>
            </form>
          </Drawer>

      {/* 缺前置资源就地补齐：建好的 Bot / 绑定自动回填进分工表单。 */}
      <BotQuickCreateDialog
        client={client}
        projectId={task.project_id}
        open={botQuickOpen}
        onClose={() => setBotQuickOpen(false)}
        onCreated={async (created) => {
          setBotQuickOpen(false);
          await refresh();
          setBots((prev) => (prev.some((bot) => bot.id === created.id) ? prev : [...prev, created]));
          setForm((prev) => ({ ...prev, botId: created.id }));
        }}
      />
      <BindingQuickCreateDialog
        client={client}
        projectId={task.project_id}
        open={bindingQuickOpen}
        repositories={repositories}
        onClose={() => setBindingQuickOpen(false)}
        onRepositoryCreated={(repo) =>
          setRepositories((prev) => (prev.some((item) => item.id === repo.id) ? prev : [...prev, repo]))
        }
        onCreated={async (created) => {
          setBindingQuickOpen(false);
          await refresh();
          setBindings((prev) => (prev.some((item) => item.id === created.id) ? prev : [...prev, created]));
          setForm((prev) => ({ ...prev, bindingId: created.id }));
        }}
      />

      {/* 复制任务结构（#98）：新建一个任务并复制分工结构，不复制验收结论 / 执行记录 / 交付。 */}
      {canCopyStructure && (
        <CopyTaskStructureDrawer
          client={client}
          open={copyOpen}
          task={task}
          onClose={() => setCopyOpen(false)}
          onOpenTask={
            props.onOpenTask
              ? (taskId) => {
                  setCopyOpen(false);
                  props.onOpenTask?.(taskId);
                }
              : undefined
          }
        />
      )}

      <EntityPeekDrawer
        client={client}
        target={peekTarget}
        onClose={() => setPeekTarget(null)}
        onChanged={refresh}
      />
    </div>
  );

  if (props.hideTerminalDock) return panel;
  return (
    <TerminalDock client={client} taskId={task.id} onPendingBlocksChanged={props.onPendingBlocksChanged}>
      {panel}
    </TerminalDock>
  );
}
