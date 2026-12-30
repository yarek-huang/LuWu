// 任务页：按项目列任务、创建任务（含验收项），右侧主从工作台里推进选中任务。
//
// 首屏不再常驻大表单：新建任务收进右上角按钮打开的抽屉。列表与工作台并排
// （.master-detail），每条任务都能直接进「详情与终端」。任务的读写都不离开
// 既有接口：创建必须至少有一个必需验收项（服务端会拒，这里把这条规则写在界面上，
// 而不是等它报错）。

import { useCallback, useEffect, useRef, useState } from "react";

import type { InboxItem, LuWuClient, ProjectView, TaskView } from "../../api/client";
import {
  Alert,
  CheckField,
  Drawer,
  Field,
  ModalDialog,
  Select,
  TextArea,
  TextInput,
  describeError,
  handleSelectableRowClick,
  handleSelectableRowKeyDown,
  useAction,
} from "../ui/controls";
import { VERIFICATION_METHOD_LABELS, taskStateLabel } from "./AcceptancePanel";
import { QuickRunDrawer } from "./QuickRunDrawer";
import { TaskWorkbench } from "./TaskWorkbench";

export type TasksPageProps = {
  client: LuWuClient;
  /** 从项目页跳过来时预选这个项目。 */
  initialProjectId?: string;
  /** 回到这个页面时恢复上次选中的任务。 */
  initialTaskId?: string | null;
  /** 打开任务详情页（终端与四类状态）。 */
  onOpenDetail?: (taskId: string) => void;
  /** 记住当前选中的任务，供外壳切页回来时恢复。 */
  onSelectTask?: (taskId: string | null) => void;
  /** 用户在本页切换项目时通知外壳同步「当前项目」。 */
  onProjectChange?: (projectId: string) => void;
  /** 待处理阻塞变化时通知外壳刷新角标。 */
  onPendingBlocksChanged?: () => void;
};

type ItemDraft = { stableKey: string; text: string; required: boolean; verificationMethod: string };

const EMPTY_FORM = {
  title: "",
  goal: "",
  items: [{ stableKey: "item-1", text: "", required: true, verificationMethod: "automated_test" }] as ItemDraft[],
};

const STATE_FILTERS: { value: string; label: string }[] = [
  { value: "", label: "全部" },
  { value: "draft", label: "草稿" },
  { value: "accepted", label: "已验收" },
  { value: "rejected", label: "已打回" },
  { value: "cancelled", label: "已取消" },
  { value: "archived", label: "已归档" },
];

type SituationFilter = "" | "blocked" | "running" | "review";

const SITUATION_FILTERS: { value: SituationFilter; label: string }[] = [
  { value: "", label: "全部" },
  { value: "blocked", label: "有阻塞" },
  { value: "running", label: "执行中" },
  { value: "review", label: "待复核" },
];

/** 必需分工里还有未复核（review_state !== "passed"）的，就算待复核。 */
function needsReview(task: TaskView): boolean {
  return task.assignments.some((item) => item.required && (item.review_state ?? "none") !== "passed");
}

/** SituationBadges 在服务端状态徽标旁并列显示真实正交的执行态势。 */
function SituationBadges(props: { task: TaskView; pendingBlocks: number }): JSX.Element {
  const { task, pendingBlocks } = props;
  const activeRuns = typeof task.active_run_count === "number" ? task.active_run_count : 0;
  const totalAssignments = task.assignments.length;
  const passedAssignments = task.assignments.filter((item) => item.review_state === "passed").length;
  const requiredItems = task.acceptance_items.filter((item) => item.required).length;
  return (
    <>
      {activeRuns > 0 && (
        <span className="badge badge--situation" title={`活跃执行 ${activeRuns} 个`}>
          <span className="tick tick--ok" aria-hidden="true" />
          <span>{`${activeRuns} 执行中`}</span>
        </span>
      )}
      {totalAssignments > 0 && (
        <span className="badge badge--situation" title="已通过复核的分工数 / 分工总数">
          <span>{`分工 ${passedAssignments}/${totalAssignments} 已过`}</span>
        </span>
      )}
      <span className="badge badge--situation" title="任务里的必需验收项数">
        <span>{`必需验收 ${requiredItems} 项`}</span>
      </span>
      {pendingBlocks > 0 && (
        <span className="badge badge--danger badge--situation" title={`关联的待解阻塞 ${pendingBlocks} 条`}>
          <span>{`${pendingBlocks} 待解阻塞`}</span>
        </span>
      )}
    </>
  );
}

export function TasksPage(props: TasksPageProps): JSX.Element {
  const { client } = props;
  const [projects, setProjects] = useState<ProjectView[] | null>(null);
  const [projectId, setProjectId] = useState(props.initialProjectId ?? "");
  const [stateFilter, setStateFilter] = useState("");
  const [situationFilter, setSituationFilter] = useState<SituationFilter>("");
  const [listCollapsed, setListCollapsed] = useState(false);
  const [inboxItems, setInboxItems] = useState<InboxItem[]>([]);
  const [tasks, setTasks] = useState<TaskView[] | null>(null);
  const [selectedTaskId, setSelectedTaskId] = useState<string | null>(null);
  const [createOpen, setCreateOpen] = useState(false);
  const [title, setTitle] = useState(EMPTY_FORM.title);
  const [goal, setGoal] = useState(EMPTY_FORM.goal);
  const [items, setItems] = useState<ItemDraft[]>(EMPTY_FORM.items);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [projectCreateOpen, setProjectCreateOpen] = useState(false);
  const [newProjectName, setNewProjectName] = useState("");
  const [quickOpen, setQuickOpen] = useState(false);
  const create = useAction();
  const createProject = useAction();
  const loadRef = useRef(0);
  // 快速运行建好任务后要选中的任务：可能同时切了项目，等新项目的任务列表加载完再落选。
  const pendingSelectRef = useRef<string | null>(null);

  useEffect(() => {
    void (async () => {
      try {
        // 归档项目 = 逻辑删除（#90）：项目清单必须带上已归档项目（include_archived=1），
        // 否则真实后端只返回未归档项目，当前项目一旦归档就判定不出来，写入口会留在界面上。
        const page = await client.listProjects(true);
        const list = page.projects ?? [];
        setProjects(list);
        // 没指定项目时默认选第一个未归档项目：不替人挑一个归档项目来写。
        setProjectId(
          (current) =>
            current || props.initialProjectId || list.find((item) => item.archived_at == null)?.id || "",
        );
      } catch (err) {
        setLoadError(describeError(err));
      }
    })();
  }, [client, props.initialProjectId]);

  /** 选中一条任务：记在本地并通知外壳记住（切页回来能恢复）。 */
  const selectTask = useCallback(
    (taskId: string) => {
      setSelectedTaskId(taskId);
      props.onSelectTask?.(taskId);
    },
    [props.onSelectTask],
  );

  // 空项目就地新建：建好之后项目列表刷新、自动设为当前 projectId，直接可以分派任务。
  const submitProject = useCallback(() => {
    const name = newProjectName.trim();
    if (name === "" || typeof client.createProject !== "function") return;
    void createProject.run(async () => {
      const created = await client.createProject(name);
      // 与首屏同一条口径：项目清单带上已归档项目，别把归档项目从列表里挤掉（#90）。
      const page = await client.listProjects(true);
      const list = (page.projects ?? []).filter((item) => item.id !== created.id);
      setProjects([...list, created]);
      setProjectId(created.id);
      setNewProjectName("");
      setProjectCreateOpen(false);
      props.onProjectChange?.(created.id);
    });
  }, [client, createProject, newProjectName, props.onProjectChange]);

  // 外壳切了「当前项目」：任务页立即联动到那个项目的任务。
  useEffect(() => {
    if (!props.initialProjectId) return;
    setProjectId((current) => (current === props.initialProjectId ? current : props.initialProjectId ?? current));
  }, [props.initialProjectId]);

  const refreshTasks = useCallback(async () => {
    if (!projectId) {
      setTasks([]);
      return;
    }
    const ticket = ++loadRef.current;
    try {
      const list = await client.listTasks(projectId);
      if (ticket !== loadRef.current) return;
      setTasks(list);
      setLoadError(null);
      // 待解阻塞数：按收件箱快照里的 session.task_id 精确关联到任务；读不到就不显示
      // 阻塞徽标，也绝不把未绑定会话的阻塞猜到任何任务上。
      if (typeof client.inbox === "function") {
        let items: InboxItem[] = [];
        try {
          const page = await client.inbox();
          items = Array.isArray(page?.items) ? page.items : [];
        } catch {
          items = [];
        }
        if (ticket !== loadRef.current) return;
        setInboxItems(items);
      }
    } catch (err) {
      if (ticket !== loadRef.current) return;
      setLoadError(describeError(err));
    }
  }, [client, projectId]);

  useEffect(() => {
    setTasks(null);
    setSelectedTaskId(pendingSelectRef.current);
    void refreshTasks().finally(() => {
      pendingSelectRef.current = null;
    });
    return () => {
      loadRef.current += 1;
    };
  }, [refreshTasks]);

  // 回到任务页时恢复上次选中的任务（只在它仍属于当前列表时）。
  useEffect(() => {
    if (!props.initialTaskId || selectedTaskId !== null) return;
    if (!tasks) return;
    if (tasks.some((task) => task.id === props.initialTaskId)) {
      setSelectedTaskId(props.initialTaskId);
    }
  }, [props.initialTaskId, selectedTaskId, tasks]);

  const resetCreateForm = useCallback(() => {
    setTitle(EMPTY_FORM.title);
    setGoal(EMPTY_FORM.goal);
    setItems(EMPTY_FORM.items);
  }, []);

  const openCreate = useCallback(() => {
    create.clear();
    resetCreateForm();
    setCreateOpen(true);
  }, [create, resetCreateForm]);

  const closeCreate = useCallback(() => {
    if (create.busy) return;
    // 显式放弃（或确认放弃更改）后把草稿复位，下次打开是干净的表单。
    resetCreateForm();
    setCreateOpen(false);
  }, [create.busy, resetCreateForm]);

  // 快速运行建好任务与分工后：切到目标项目（如需）并选中新任务（#98）。
  const handleQuickRunCreated = useCallback(
    async (created: TaskView, targetProjectId: string) => {
      setQuickOpen(false);
      if (targetProjectId !== projectId) {
        pendingSelectRef.current = created.id;
        setProjectId(targetProjectId);
        props.onProjectChange?.(targetProjectId);
        return;
      }
      setSelectedTaskId(created.id);
      props.onSelectTask?.(created.id);
      await refreshTasks();
    },
    [projectId, props.onProjectChange, props.onSelectTask, refreshTasks],
  );

  // 工作台里换了任务（复制任务结构后「打开新任务」）：选中它并刷新左列（#98）。
  const handleOpenTask = useCallback(
    (nextTaskId: string) => {
      setSelectedTaskId(nextTaskId);
      props.onSelectTask?.(nextTaskId);
      void refreshTasks();
    },
    [props.onSelectTask, refreshTasks],
  );

  // 新建任务抽屉的脏态：任一输入偏离初始值（标题 / 目标 / 任一验收项字段）。
  const createDirty =
    title !== EMPTY_FORM.title ||
    goal !== EMPTY_FORM.goal ||
    JSON.stringify(items) !== JSON.stringify(EMPTY_FORM.items);

  const closeProjectCreate = useCallback(() => {
    if (createProject.busy) return;
    setNewProjectName("");
    setProjectCreateOpen(false);
  }, [createProject.busy]);

  /** pendingBlocksFor 只数绑定了该任务、且仍然待处理的阻塞。 */
  const pendingBlocksFor = (taskId: string): number =>
    inboxItems.filter((item) => item?.block?.pending === true && item?.session?.task_id === taskId).length;

  const matchesSituation = (task: TaskView): boolean => {
    switch (situationFilter) {
      case "blocked":
        return pendingBlocksFor(task.id) > 0;
      case "running":
        return (task.active_run_count ?? 0) > 0;
      case "review":
        return needsReview(task);
      default:
        return true;
    }
  };

  // 「全部」视图自动收起已归档任务（历史保留，可在状态筛选选「已归档」找回）；
  // 选中具体状态（含「已归档」）时按状态精确筛选（#83）。
  const archivedCount = (tasks ?? []).filter((task) => task.state === "archived").length;
  const visibleTasks = (tasks ?? []).filter((task) => {
    if (stateFilter !== "") {
      if (task.state !== stateFilter) return false;
    } else if (task.state === "archived") {
      return false;
    }
    return matchesSituation(task);
  });
  // 项目清单含已归档项目（#90）。下拉只列未归档项目，再把当前这个归档项目补进去
  // （带「已归档」标注）：既不让归档项目铺满下拉，也不至于在看归档项目时选不中它。
  const allProjects = projects ?? [];
  const selectorProjects = allProjects.filter((item) => item.archived_at == null || item.id === projectId);
  const hasProjects = selectorProjects.length > 0;
  // 归档项目 = 逻辑删除（#89）：项目归档后，其下既有任务在工作台里也只有只读与查看，
  // 「新建任务」随之收起；判据只看项目清单里的 archived_at，未归档项目行为不变。
  const projectArchived = allProjects.some((item) => item.id === projectId && item.archived_at != null);

  // 当前项目归档后就地收起「新建任务」与「快速运行」抽屉：切到归档项目时不该继续往它里面写。
  useEffect(() => {
    if (projectArchived) {
      setCreateOpen(false);
      setQuickOpen(false);
    }
  }, [projectArchived]);

  return (
    <section aria-label="任务">
      <div className="page__head">
        <div>
          <h2 className="page__title">任务</h2>
          <p className="label page__hint">
            任务至少要有一个必需的验收项。派发、交付与验收都在任务里收口，每一步都要人确认。
          </p>
        </div>
        {hasProjects && (
          <div className="form-row" style={{ alignItems: "flex-end" }}>
            <Field label="项目">
              <span className="entity-chip-group">
                <Select
                  aria-label="任务所属项目"
                  value={projectId}
                  onChange={(ev) => {
                    setProjectId(ev.target.value);
                    props.onProjectChange?.(ev.target.value);
                  }}
                >
                  {selectorProjects.map((project) => (
                    <option key={project.id} value={project.id}>
                      {project.archived_at != null ? `${project.name}（已归档）` : project.name}
                    </option>
                  ))}
                </Select>
                {/* 当前项目已归档就在选择器旁标明：展开下拉才看得到的标注不算看得见。 */}
                {projectArchived && <span className="badge badge--warning">已归档</span>}
              </span>
            </Field>
            <Field label="状态筛选">
              <Select
                aria-label="任务状态筛选"
                value={stateFilter}
                onChange={(ev) => setStateFilter(ev.target.value)}
              >
                {STATE_FILTERS.map((option) => (
                  <option key={option.value} value={option.value}>
                    {option.label}
                  </option>
                ))}
              </Select>
            </Field>
            <div
              className="chip-row"
              role="group"
              aria-label="态势筛选"
              style={{ alignItems: "center", alignSelf: "flex-end" }}
            >
              {SITUATION_FILTERS.map((option) => {
                const active = situationFilter === option.value;
                return (
                  <button
                    key={option.value}
                    type="button"
                    className={`chip${active ? " chip--active" : ""}`}
                    aria-pressed={active}
                    onClick={() => setSituationFilter(option.value)}
                  >
                    {option.label}
                  </button>
                );
              })}
            </div>
            <button
              type="button"
              className="button button--quiet"
              aria-expanded={!listCollapsed}
              onClick={() => setListCollapsed((value) => !value)}
            >
              {listCollapsed ? "展开任务列表" : "收起任务列表"}
            </button>
            {!projectArchived && (
              <button type="button" className="button" onClick={() => setQuickOpen(true)}>
                快速运行
              </button>
            )}
            {!projectArchived && (
              <button type="button" className="button button--primary" onClick={openCreate}>
                新建任务
              </button>
            )}
          </div>
        )}
      </div>

      {projectArchived && (
        <p className="label section__note" role="note">
          当前项目已归档（归档即逻辑删除）：任务只读，新建任务与工作台写入口都已收起；恢复项目后才能继续写入。
        </p>
      )}

      <Alert message={loadError} />

      {projects !== null && !hasProjects && (
        <div className="empty">
          {allProjects.length > 0 ? (
            <>
              <strong>没有进行中的项目</strong>
              这里的项目都已归档：归档项目在任务页不出现，也不接受新任务。到项目页打开「显示已归档」恢复项目后，它的任务才会重新出现。
            </>
          ) : (
            <>
              <strong>还没有项目</strong>
              任务属于项目：{typeof client.createProject === "function" ? "先在这里新建第一个项目，建好就能直接分派任务。" : "先到项目页创建一个项目。"}
            </>
          )}
          {typeof client.createProject === "function" && (
            <div className="form-row" style={{ marginTop: 10 }}>
              <button
                type="button"
                className="button button--primary"
                onClick={() => {
                  createProject.clear();
                  setNewProjectName("");
                  setProjectCreateOpen(true);
                }}
              >
                {allProjects.length > 0 ? "新建项目" : "新建第一个项目"}
              </button>
            </div>
          )}
        </div>
      )}

      {hasProjects && (
        <div
          className={`master-detail${listCollapsed ? " master-detail--collapsed" : ""}`}
          style={{ marginTop: 16 }}
        >
          {!listCollapsed && (
            <div>
              {tasks === null && projectId && <p className="label loading-line">正在读取任务……</p>}

              {tasks !== null && tasks.length === 0 && projectId && (
                <div className="empty">
                  <strong>这个项目还没有任务</strong>
                  {projectArchived ? (
                    "项目已归档：这个项目下的任务是只读的，恢复项目后才能新建任务。"
                  ) : (
                    <>
                      用「新建任务」创建第一个任务：标题、目标，以及至少一个必需的验收项。
                      <div className="form-row" style={{ marginTop: 10 }}>
                        <button type="button" className="button button--primary" onClick={openCreate}>
                          新建任务
                        </button>
                      </div>
                    </>
                  )}
                </div>
              )}

              {tasks !== null &&
                tasks.length > 0 &&
                visibleTasks.length === 0 &&
                !(stateFilter === "" && archivedCount > 0) && (
                  <p className="label">没有符合当前筛选的任务。</p>
                )}

              {tasks !== null && stateFilter === "" && archivedCount > 0 && (
                <p className="label" role="note">
                  另有 {archivedCount} 个已归档任务已收起：在状态筛选里选「已归档」可查看并恢复。
                </p>
              )}

              {tasks !== null && tasks.length > 0 && visibleTasks.length > 0 && (
                <ul className="rows master-detail__list" style={{ marginTop: 0 }}>
                  {visibleTasks.map((task) => {
                    const selected = selectedTaskId === task.id;
                    return (
                      <li
                        className={`row row--stack row--selectable${selected ? " row--selected" : ""}`}
                        key={task.id}
                        tabIndex={0}
                        data-selectable-row="true"
                        aria-current={selected ? "true" : undefined}
                        onClick={(ev) => handleSelectableRowClick(ev, () => selectTask(task.id))}
                        onKeyDown={(ev) => handleSelectableRowKeyDown(ev, () => selectTask(task.id))}
                      >
                        <div>
                          <div className="row__headline">
                            <span className="row__title">{task.title}</span>
                            <span className="badge">{taskStateLabel(task.state)}</span>
                            <SituationBadges task={task} pendingBlocks={pendingBlocksFor(task.id)} />
                            <span className="label mono">修订 {task.revision}</span>
                          </div>
                          <p className="label row__goal">{task.goal}</p>
                          <p className="label mono row__id">{task.id}</p>
                        </div>
                        <div className="row__actions">
                          <button
                            type="button"
                            className="button button--sm"
                            aria-current={selected ? "true" : undefined}
                            onClick={() => selectTask(task.id)}
                          >
                            管理工作台
                          </button>
                          {props.onOpenDetail && (
                            <button
                              type="button"
                              className="button button--sm button--quiet"
                              onClick={() => props.onOpenDetail?.(task.id)}
                            >
                              详情与终端
                            </button>
                          )}
                        </div>
                      </li>
                    );
                  })}
                </ul>
              )}
            </div>
          )}

          <div className="master-detail__detail">
            {listCollapsed && (
              <div className="dock-quickswitch">
                <span className="label">快速切换任务</span>
                <Select
                  aria-label="快速切换任务"
                  value={selectedTaskId ?? ""}
                  onChange={(ev) => {
                    if (ev.target.value) selectTask(ev.target.value);
                  }}
                >
                  <option value="">选择一个任务</option>
                  {visibleTasks.map((task) => (
                    <option key={task.id} value={task.id}>
                      {task.title}
                    </option>
                  ))}
                </Select>
              </div>
            )}
            {selectedTaskId ? (
              <TaskWorkbench
                client={client}
                taskId={selectedTaskId}
                projectArchived={projectArchived}
                onOpenDetail={props.onOpenDetail}
                onPendingBlocksChanged={props.onPendingBlocksChanged}
                onChanged={() => void refreshTasks()}
                onOpenTask={handleOpenTask}
              />
            ) : (
              <div className="empty">
                <strong>选一个任务开始</strong>
                点左侧的任务行（或「管理工作台」）：分工预检、派发确认、交付复核与人工验收都在这里收口，右侧常驻终端停靠栏可以直接边看终端边推进。
              </div>
            )}
          </div>
        </div>
      )}

      {!projectArchived && (
        <QuickRunDrawer
          client={client}
          open={quickOpen}
          projectId={projectId}
          projects={selectorProjects}
          onClose={() => setQuickOpen(false)}
          onCreated={handleQuickRunCreated}
        />
      )}

      <ModalDialog
        open={projectCreateOpen}
        title="新建项目"
        subtitle="项目是任务、Bot 与绑定的归属；建好后自动切换为当前项目。"
        onClose={closeProjectCreate}
        dirty={newProjectName !== ""}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeProjectCreate}
              disabled={createProject.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={submitProject}
              disabled={createProject.busy || newProjectName.trim() === ""}
            >
              创建项目
            </button>
          </>
        }
      >
        <form
          aria-label="新建项目表单"
          onSubmit={(ev) => {
            ev.preventDefault();
            submitProject();
          }}
        >
          <Field
            label="项目名"
            info={{
              summary: "项目的显示名称；任务、Bot 与绑定都归属于项目，建好后会自动切换为当前项目。",
              examples: [
                { label: "英文", value: "UAV Platform" },
                { label: "中文", value: "LuWu 控制面" },
              ],
            }}
          >
            <TextInput
              aria-label="项目名"
              value={newProjectName}
              placeholder="例如：LuWu 控制面"
              onChange={(ev) => setNewProjectName(ev.target.value)}
            />
          </Field>
        </form>
        <Alert message={createProject.error} />
      </ModalDialog>

      <Drawer
        open={createOpen}
        width="lg"
        title="新建任务"
        subtitle="先写标题与目标，再列出至少一个必需的验收项。"
        onClose={closeCreate}
        dirty={createDirty}
      >
        <form
          aria-label="新建任务表单"
          style={{ display: "flex", flexDirection: "column", gap: 12 }}
          onSubmit={(ev) => {
            ev.preventDefault();
            if (!title.trim() || !goal.trim()) return;
            void create.run(async () => {
              const created = await client.createTask(projectId, {
                title: title.trim(),
                goal: goal.trim(),
                acceptance_items: items
                  .filter((item) => item.text.trim() !== "")
                  .map((item) => ({
                    stable_key: item.stableKey.trim(),
                    text: item.text.trim(),
                    required: item.required,
                    verification_method: item.verificationMethod,
                  })),
              });
              resetCreateForm();
              setCreateOpen(false);
              await refreshTasks();
              setSelectedTaskId(created.id);
              props.onSelectTask?.(created.id);
            });
          }}
        >
          <Field
            label="任务标题"
            info={{
              summary: "一句话概括这次要交付的需求；会显示在任务列表与工作台顶部。",
              constraints: ["写清要做什么，不写实现步骤。"],
              examples: [
                { label: "交付需求", value: "把派发做成人工确认" },
                { label: "界面改动", value: "任务页支持按状态筛选" },
              ],
            }}
          >
            <TextInput
              aria-label="任务标题"
              value={title}
              placeholder="例如：把派发做成人工确认"
              onChange={(ev) => setTitle(ev.target.value)}
            />
          </Field>
          <Field
            label="目标"
            info={{
              summary: "这次任务要达成的可验收结果；描述做完之后世界是什么样，不要写成命令或步骤。",
              constraints: ["写成可复查的结果描述，而不是要去执行的命令。"],
              examples: [{ label: "结果描述", value: "派发只能由人确认，服务不自动开始。" }],
            }}
          >
            <TextArea
              aria-label="任务目标"
              rows={2}
              value={goal}
              placeholder="例如：派发只能由人确认，服务不自动开始。"
              onChange={(ev) => setGoal(ev.target.value)}
            />
          </Field>
          <fieldset className="itemset">
            <legend className="field__label">验收项</legend>
            {items.map((item, index) => (
              <div className="form-row" key={index}>
                <Field
                  label="标识"
                  info={{
                    summary: "验收项在任务内的稳定 key，用于证据与判定对齐；创建后尽量不要改。",
                    constraints: ["仅允许字母、数字与短横线（-）。", "同一任务内不重复。"],
                    examples: [
                      { label: "默认", value: "item-1" },
                      { label: "验收点", value: "ac-1" },
                    ],
                  }}
                >
                  <TextInput
                    aria-label={`验收项 ${index + 1} 标识`}
                    mono
                    value={item.stableKey}
                    placeholder="例如：item-1"
                    onChange={(ev) => setItems(replace(items, index, { ...item, stableKey: ev.target.value }))}
                  />
                </Field>
                <Field
                  label="描述"
                  info={{
                    summary: "可复查的一句话结论：满足什么条件算通过。",
                    examples: [{ label: "可复查结论", value: "有权限的用户能看到订单状态" }],
                  }}
                >
                  <TextInput
                    aria-label={`验收项 ${index + 1} 描述`}
                    value={item.text}
                    placeholder="例如：有权限的用户能看到订单状态"
                    onChange={(ev) => setItems(replace(items, index, { ...item, text: ev.target.value }))}
                  />
                </Field>
                <Field
                  label="验证方式"
                  info={{
                    summary: "这一项准备用什么方式验证；判定时按对应方式收集证据。",
                    constraints: [
                      "自动化测试：由测试用例或脚本给出通过/失败。",
                      "人工测试：由人按步骤实际操作确认。",
                      "人工评审：由人审阅改动、文档或产物。",
                      "混合验证：以上多种方式组合使用。",
                    ],
                  }}
                >
                  <Select
                    aria-label={`验收项 ${index + 1} 验证方式`}
                    value={item.verificationMethod}
                    onChange={(ev) =>
                      setItems(replace(items, index, { ...item, verificationMethod: ev.target.value }))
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
                  label="必需"
                  ariaLabel={`验收项 ${index + 1} 必需`}
                  checked={item.required}
                  info={{
                    summary: "必需项全部通过才允许任务验收通过；勾掉后成为可选项，只作提示。",
                  }}
                  onChange={(checked) => setItems(replace(items, index, { ...item, required: checked }))}
                />
                <button
                  type="button"
                  className="button button--quiet"
                  onClick={() => setItems(items.filter((_, at) => at !== index))}
                  disabled={items.length === 1}
                >
                  删除这一项
                </button>
              </div>
            ))}
            <button
              type="button"
              className="button button--quiet"
              onClick={() =>
                setItems([
                  ...items,
                  {
                    stableKey: `item-${items.length + 1}`,
                    text: "",
                    required: true,
                    verificationMethod: "automated_test",
                  },
                ])
              }
            >
              增加验收项
            </button>
          </fieldset>
          <Alert message={create.error} />
          <div className="form-row">
            <button type="submit" className="button button--primary" disabled={create.busy}>
              创建任务
            </button>
            <button type="button" className="button button--quiet" onClick={closeCreate} disabled={create.busy}>
              先不创建
            </button>
          </div>
        </form>
      </Drawer>
    </section>
  );
}

function replace(list: ItemDraft[], index: number, next: ItemDraft): ItemDraft[] {
  return list.map((item, at) => (at === index ? next : item));
}
