// 任务页：按项目列任务、创建任务（含验收项），右侧主从工作台里推进选中任务。
//
// 首屏不再常驻大表单：新建任务收进右上角按钮打开的抽屉。列表与工作台并排
// （.master-detail），每条任务都能直接进「详情与终端」。任务的读写都不离开
// 既有接口：创建必须至少有一个必需验收项（服务端会拒，这里把这条规则写在界面上，
// 而不是等它报错）。

import { useCallback, useEffect, useRef, useState } from "react";

import type { LuWuClient, ProjectView, TaskView } from "../../api/client";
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
import { taskStateLabel } from "./AcceptancePanel";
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
];

export function TasksPage(props: TasksPageProps): JSX.Element {
  const { client } = props;
  const [projects, setProjects] = useState<ProjectView[] | null>(null);
  const [projectId, setProjectId] = useState(props.initialProjectId ?? "");
  const [stateFilter, setStateFilter] = useState("");
  const [tasks, setTasks] = useState<TaskView[] | null>(null);
  const [selectedTaskId, setSelectedTaskId] = useState<string | null>(null);
  const [createOpen, setCreateOpen] = useState(false);
  const [title, setTitle] = useState(EMPTY_FORM.title);
  const [goal, setGoal] = useState(EMPTY_FORM.goal);
  const [items, setItems] = useState<ItemDraft[]>(EMPTY_FORM.items);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [projectCreateOpen, setProjectCreateOpen] = useState(false);
  const [newProjectName, setNewProjectName] = useState("");
  const create = useAction();
  const createProject = useAction();
  const loadRef = useRef(0);

  useEffect(() => {
    void (async () => {
      try {
        const page = await client.listProjects();
        setProjects(page.projects);
        setProjectId((current) => current || props.initialProjectId || page.projects[0]?.id || "");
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
      const page = await client.listProjects();
      const list = page.projects ?? [];
      setProjects(list.some((item) => item.id === created.id) ? list : [...list, created]);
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
    } catch (err) {
      if (ticket !== loadRef.current) return;
      setLoadError(describeError(err));
    }
  }, [client, projectId]);

  useEffect(() => {
    setTasks(null);
    setSelectedTaskId(null);
    void refreshTasks();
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
    setCreateOpen(true);
  }, [create]);

  const closeCreate = useCallback(() => {
    if (!create.busy) setCreateOpen(false);
  }, [create.busy]);

  const visibleTasks = (tasks ?? []).filter((task) => !stateFilter || task.state === stateFilter);
  const hasProjects = projects !== null && projects.length > 0;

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
              <Select
                aria-label="任务所属项目"
                value={projectId}
                onChange={(ev) => {
                  setProjectId(ev.target.value);
                  props.onProjectChange?.(ev.target.value);
                }}
              >
                {projects!.map((project) => (
                  <option key={project.id} value={project.id}>
                    {project.name}
                  </option>
                ))}
              </Select>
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
            <button type="button" className="button button--primary" onClick={openCreate}>
              新建任务
            </button>
          </div>
        )}
      </div>

      <Alert message={loadError} />

      {projects !== null && projects.length === 0 && (
        <div className="empty">
          <strong>还没有项目</strong>
          任务属于项目：{typeof client.createProject === "function" ? "先在这里新建第一个项目，建好就能直接分派任务。" : "先到项目页创建一个项目。"}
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
                新建第一个项目
              </button>
            </div>
          )}
        </div>
      )}

      {hasProjects && (
        <div className="master-detail" style={{ marginTop: 16 }}>
          <div>
            {tasks === null && projectId && <p className="label loading-line">正在读取任务……</p>}

            {tasks !== null && tasks.length === 0 && projectId && (
              <div className="empty">
                <strong>这个项目还没有任务</strong>
                用「新建任务」创建第一个任务：标题、目标，以及至少一个必需的验收项。
                <div className="form-row" style={{ marginTop: 10 }}>
                  <button type="button" className="button button--primary" onClick={openCreate}>
                    新建任务
                  </button>
                </div>
              </div>
            )}

            {tasks !== null && tasks.length > 0 && visibleTasks.length === 0 && (
              <p className="label">没有符合状态筛选的任务。</p>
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

          <div className="master-detail__detail">
            {selectedTaskId ? (
              <TaskWorkbench
                client={client}
                taskId={selectedTaskId}
                onOpenDetail={props.onOpenDetail}
                onPendingBlocksChanged={props.onPendingBlocksChanged}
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

      <ModalDialog
        open={projectCreateOpen}
        title="新建项目"
        subtitle="项目是任务、Bot 与绑定的归属；建好后自动切换为当前项目。"
        onClose={() => {
          if (!createProject.busy) setProjectCreateOpen(false);
        }}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={() => setProjectCreateOpen(false)}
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
                    <option value="automated_test">自动化测试</option>
                    <option value="manual_test">人工测试</option>
                    <option value="manual_review">人工评审</option>
                    <option value="mixed">混合验证</option>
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
