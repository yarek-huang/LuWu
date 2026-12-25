// 任务页：按项目列任务、创建任务（含验收项），选中一个任务后进入工作台。
//
// 任务的读写都不离开既有接口：列表按项目取，创建必须至少有一个必需验收项
// （服务端会拒，这里把这条规则写在界面上，而不是等它报错）。

import { useCallback, useEffect, useRef, useState } from "react";

import type { LuWuClient, ProjectView, TaskView } from "../../api/client";
import { Alert, Field, Select, TextArea, TextInput, describeError, useAction } from "../ui/controls";
import { taskStateLabel } from "./AcceptancePanel";
import { TaskWorkbench } from "./TaskWorkbench";

export type TasksPageProps = {
  client: LuWuClient;
  /** 从项目页跳过来时预选这个项目。 */
  initialProjectId?: string;
  /** 打开任务详情页（终端与四类状态）。 */
  onOpenDetail?: (taskId: string) => void;
};

type ItemDraft = { stableKey: string; text: string; required: boolean; verificationMethod: string };

export function TasksPage(props: TasksPageProps): JSX.Element {
  const { client } = props;
  const [projects, setProjects] = useState<ProjectView[] | null>(null);
  const [projectId, setProjectId] = useState(props.initialProjectId ?? "");
  const [tasks, setTasks] = useState<TaskView[] | null>(null);
  const [selectedTaskId, setSelectedTaskId] = useState<string | null>(null);
  const [title, setTitle] = useState("");
  const [goal, setGoal] = useState("");
  const [items, setItems] = useState<ItemDraft[]>([
    { stableKey: "item-1", text: "", required: true, verificationMethod: "automated_test" },
  ]);
  const [loadError, setLoadError] = useState<string | null>(null);
  const create = useAction();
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

  return (
    <section aria-label="任务">
      <h2 className="page__title">任务</h2>
      <p className="label page__hint">
        任务至少要有一个必需的验收项。派发、交付与验收都在任务里收口，每一步都要人确认。
      </p>

      <Alert message={loadError} />

      {projects !== null && projects.length === 0 && (
        <div className="empty">
          <strong>还没有项目</strong>
          任务属于项目：先到项目页创建一个项目。
        </div>
      )}

      {projects !== null && projects.length > 0 && (
        <div className="form-row">
          <Field label="项目">
            <Select aria-label="任务所属项目" value={projectId} onChange={(ev) => setProjectId(ev.target.value)}>
              {projects.map((project) => (
                <option key={project.id} value={project.id}>
                  {project.name}
                </option>
              ))}
            </Select>
          </Field>
        </div>
      )}

      {projectId && (
        <form
          className="form-row"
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
              setTitle("");
              setGoal("");
              setItems([{ stableKey: "item-1", text: "", required: true, verificationMethod: "automated_test" }]);
              await refreshTasks();
              setSelectedTaskId(created.id);
            });
          }}
        >
          <Field label="任务标题">
            <TextInput aria-label="任务标题" value={title} onChange={(ev) => setTitle(ev.target.value)} />
          </Field>
          <Field label="目标">
            <TextArea aria-label="任务目标" rows={2} value={goal} onChange={(ev) => setGoal(ev.target.value)} />
          </Field>
          <fieldset className="itemset">
            <legend className="field__label">验收项</legend>
            {items.map((item, index) => (
              <div className="form-row" key={index}>
                <Field label="标识">
                  <TextInput
                    aria-label={`验收项 ${index + 1} 标识`}
                    mono
                    value={item.stableKey}
                    onChange={(ev) => setItems(replace(items, index, { ...item, stableKey: ev.target.value }))}
                  />
                </Field>
                <Field label="描述">
                  <TextInput
                    aria-label={`验收项 ${index + 1} 描述`}
                    value={item.text}
                    onChange={(ev) => setItems(replace(items, index, { ...item, text: ev.target.value }))}
                  />
                </Field>
                <Field label="验证方式">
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
                <label className="field field--check">
                  <input
                    type="checkbox"
                    aria-label={`验收项 ${index + 1} 必需`}
                    checked={item.required}
                    onChange={(ev) => setItems(replace(items, index, { ...item, required: ev.target.checked }))}
                  />
                  <span className="field__label">必需</span>
                </label>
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
          <button type="submit" className="button button--primary" disabled={create.busy}>
            创建任务
          </button>
        </form>
      )}
      <Alert message={create.error} />

      {tasks === null && projectId && <p className="label">正在读取任务……</p>}

      {tasks !== null && tasks.length === 0 && projectId && (
        <div className="empty">
          <strong>这个项目还没有任务</strong>
          用上面的表单创建第一个任务：标题、目标，以及至少一个必需的验收项。
        </div>
      )}

      {tasks !== null && tasks.length > 0 && (
        <ul className="rows">
          {tasks.map((task) => (
            <li className="row" key={task.id}>
              <div>
                <div className="row__headline">
                  <span className="row__title">{task.title}</span>
                  <span className="label">{taskStateLabel(task.state)}</span>
                  <span className="label mono">修订 {task.revision}</span>
                </div>
                <p className="label row__goal">{task.goal}</p>
                <p className="label mono row__id">{task.id}</p>
              </div>
              <div className="row__actions">
                <button
                  type="button"
                  className="button"
                  onClick={() => setSelectedTaskId(task.id)}
                  aria-current={selectedTaskId === task.id ? "true" : undefined}
                >
                  管理工作台
                </button>
                {props.onOpenDetail && (
                  <button type="button" className="button button--quiet" onClick={() => props.onOpenDetail?.(task.id)}>
                    详情与终端
                  </button>
                )}
              </div>
            </li>
          ))}
        </ul>
      )}

      {selectedTaskId && (
        <TaskWorkbench client={client} taskId={selectedTaskId} onOpenDetail={props.onOpenDetail} />
      )}
    </section>
  );
}

function replace(list: ItemDraft[], index: number, next: ItemDraft): ItemDraft[] {
  return list.map((item, at) => (at === index ? next : item));
}
