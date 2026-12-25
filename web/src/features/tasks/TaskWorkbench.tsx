// 任务工作台：一个任务的分工、派发、交付、运行与验收都在这里收口。
//
// 终端与四类状态仍在「任务详情」页：这里不重复它，只做管理动作，并保留一个
// 入口跳过去。所有写动作都走既有接口，带上页面读到的修订。

import { useCallback, useEffect, useRef, useState } from "react";

import type { BindingView, BotView, LuWuClient, RepositoryView, TaskView, TaskCancelView } from "../../api/client";
import { Alert, Field, Facts, Select, TextInput, describeError, useAction } from "../ui/controls";
import { AcceptancePanel, taskStateLabel } from "./AcceptancePanel";
import { AssignmentPanel, reviewStateLabel } from "./AssignmentPanel";

export type TaskWorkbenchProps = {
  client: LuWuClient;
  taskId: string;
  /** 打开任务详情页（终端与四类状态在那里）。 */
  onOpenDetail?: (taskId: string) => void;
};

export function TaskWorkbench(props: TaskWorkbenchProps): JSX.Element {
  const { client, taskId } = props;
  const [task, setTask] = useState<TaskView | null>(null);
  const [bots, setBots] = useState<BotView[]>([]);
  const [bindings, setBindings] = useState<BindingView[]>([]);
  const [repositories, setRepositories] = useState<RepositoryView[]>([]);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [form, setForm] = useState({ botId: "", bindingId: "", goal: "", expectedDelivery: "", required: true });
  const [cancelReason, setCancelReason] = useState("");
  const [cancelled, setCancelled] = useState<TaskCancelView | null>(null);
  const loadRef = useRef(0);
  const createAssignment = useAction();
  const cancelAction = useAction();

  const refresh = useCallback(async () => {
    const ticket = ++loadRef.current;
    try {
      const loaded = await client.getTask(taskId);
      if (ticket !== loadRef.current) return;
      setTask(loaded);
      setLoadError(null);
      // 下拉里只放本项目的 Bot、绑定与仓库；读不到就留空，不猜。
      const [botList, bindingList, repoList] = await Promise.all([
        client.listBots(loaded.project_id).catch(() => [] as BotView[]),
        client.listBindings(loaded.project_id).catch(() => [] as BindingView[]),
        client.listRepositories(loaded.project_id).catch(() => [] as RepositoryView[]),
      ]);
      if (ticket !== loadRef.current) return;
      setBots(botList);
      setBindings(bindingList);
      setRepositories(repoList);
    } catch (err) {
      if (ticket !== loadRef.current) return;
      setLoadError(describeError(err));
    }
  }, [client, taskId]);

  useEffect(() => {
    setTask(null);
    setCancelled(null);
    void refresh();
    return () => {
      loadRef.current += 1;
    };
  }, [refresh]);

  if (loadError) {
    return (
      <p role="alert" className="alert">
        {loadError}
      </p>
    );
  }
  if (!task) return <p className="label">正在读取任务……</p>;

  return (
    <div className="panel" aria-label={`任务 ${task.title}`}>
      <div className="row__headline">
        <h3 className="panel__title">{task.title}</h3>
        <span className="label">{taskStateLabel(task.state)}</span>
        <span className="label mono">修订 {task.revision}</span>
      </div>
      <p className="task__goal">{task.goal}</p>
      <Facts
        rows={[
          ["任务 ID", <span className="mono">{task.id}</span>],
          ["项目", <span className="mono">{task.project_id}</span>],
        ]}
      />
      {props.onOpenDetail && (
        <div className="form-row">
          <button type="button" className="button button--quiet" onClick={() => props.onOpenDetail?.(task.id)}>
            打开任务详情与终端
          </button>
        </div>
      )}

      <section className="section" aria-label="验收项">
        <h4 className="section__title">验收项</h4>
        {task.acceptance_items.length === 0 ? (
          <p className="label">这个任务没有验收项。</p>
        ) : (
          <ul className="items">
            {task.acceptance_items.map((item) => (
              <li className="items__row" key={item.item_id}>
                <span className={`tick tick--${item.required ? "ok" : "off"}`} aria-hidden="true" />
                <span className="items__text">
                  {item.text}
                  <span className="label mono"> · {item.stable_key}</span>
                </span>
                <span className="items__method">
                  {item.required ? "必需" : "可选"} · {methodLabel(item.verification_method)}
                </span>
              </li>
            ))}
          </ul>
        )}
      </section>

      <section className="section" aria-label="分工">
        <h4 className="section__title">分工</h4>
        <form
          className="form-row"
          onSubmit={(ev) => {
            ev.preventDefault();
            if (!form.botId || !form.goal.trim()) return;
            void createAssignment.run(async () => {
              await client.createAssignment(task.id, {
                bot_id: form.botId,
                required: form.required,
                goal: form.goal.trim(),
                ...(form.bindingId ? { binding_id: form.bindingId } : {}),
                ...(form.expectedDelivery.trim() ? { expected_delivery: form.expectedDelivery.trim() } : {}),
              });
              setForm({ ...form, goal: "", expectedDelivery: "" });
              await refresh();
            });
          }}
        >
          <Field label="Bot">
            <Select aria-label="分工的 Bot" value={form.botId} onChange={(ev) => setForm({ ...form, botId: ev.target.value })}>
              <option value="">选择 Bot</option>
              {bots.map((bot) => (
                <option key={bot.id} value={bot.id}>
                  {bot.name}
                </option>
              ))}
            </Select>
          </Field>
          <Field label="绑定（可选）">
            <Select
              aria-label="分工的绑定"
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
          <Field label="这条分工要做什么">
            <TextInput aria-label="分工目标" value={form.goal} onChange={(ev) => setForm({ ...form, goal: ev.target.value })} />
          </Field>
          <Field label="期望交付（可选）">
            <TextInput
              aria-label="期望交付"
              value={form.expectedDelivery}
              onChange={(ev) => setForm({ ...form, expectedDelivery: ev.target.value })}
            />
          </Field>
          <label className="field field--check">
            <input
              type="checkbox"
              checked={form.required}
              onChange={(ev) => setForm({ ...form, required: ev.target.checked })}
            />
            <span className="field__label">必需分工</span>
          </label>
          <button type="submit" className="button button--primary" disabled={createAssignment.busy}>
            创建分工
          </button>
        </form>
        <Alert message={createAssignment.error} />
        {bots.length === 0 && <p className="label">这个项目还没有 Bot：先到项目页创建一个 Bot 及其版本。</p>}

        {task.assignments.length === 0 ? (
          <p className="label">这个任务还没有分工。</p>
        ) : (
          <ul className="rows">
            {task.assignments.map((assignment) => (
              <li className="row row--stack" key={assignment.id}>
                <div>
                  <div className="row__headline">
                    <span className="row__title">{assignment.goal ?? "（未填写目标）"}</span>
                    <span className="label">复核：{reviewStateLabel(assignment.review_state ?? "none")}</span>
                    {assignment.required === false && <span className="label">非必需</span>}
                  </div>
                  <AssignmentPanel
                    client={client}
                    assignmentId={assignment.id}
                    repositories={repositories}
                    bindings={bindings}
                    onChanged={refresh}
                  />
                </div>
              </li>
            ))}
          </ul>
        )}
      </section>

      <AcceptancePanel
        client={client}
        taskId={task.id}
        taskRevision={task.revision}
        taskState={task.state}
        onChanged={refresh}
      />

      <section className="section" aria-label="取消任务">
        <h4 className="section__title">取消任务</h4>
        <p className="label section__note">
          取消只结束「继续派发」的意图，并记下每条活跃执行的停止意图；它不会自己停掉远端进程，也不会释放或清理现场。
        </p>
        <form
          className="form-row"
          onSubmit={(ev) => {
            ev.preventDefault();
            if (!cancelReason.trim()) return;
            void cancelAction.run(async () => {
              const result = await client.cancelTask(task.id, cancelReason.trim(), task.revision);
              setCancelled(result);
              setCancelReason("");
              await refresh();
            });
          }}
        >
          <Field label="取消原因">
            <TextInput aria-label="取消原因" value={cancelReason} onChange={(ev) => setCancelReason(ev.target.value)} />
          </Field>
          <button type="submit" className="button" disabled={cancelAction.busy || !cancelReason.trim()}>
            取消任务
          </button>
        </form>
        <Alert message={cancelAction.error} />
        {cancelled && (
          <div className="result">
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
    </div>
  );
}

function methodLabel(method: string): string {
  switch (method) {
    case "automated_test":
    case "automated":
      return "自动化测试";
    case "manual_test":
    case "manual":
      return "人工测试";
    case "manual_review":
    case "review":
      return "人工评审";
    case "mixed":
      return "混合验证";
    default:
      return method;
  }
}
