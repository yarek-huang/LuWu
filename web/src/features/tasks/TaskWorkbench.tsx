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

import type { BindingView, BotView, LuWuClient, RepositoryView, TaskView, TaskCancelView } from "../../api/client";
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
  TextInput,
  describeError,
  useAction,
} from "../ui/controls";
import { IconPlus } from "../ui/icons";
import { AcceptancePanel, taskStateLabel } from "./AcceptancePanel";
import { AssignmentPanel, reviewStateLabel } from "./AssignmentPanel";
import { BindingQuickCreateDialog, BotQuickCreateDialog } from "./QuickCreateDrawers";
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
};

type WorkbenchTab = "assignments" | "acceptance" | "cancel";

export function TaskWorkbench(props: TaskWorkbenchProps): JSX.Element {
  const { client, taskId } = props;
  const [task, setTask] = useState<TaskView | null>(null);
  const [bots, setBots] = useState<BotView[]>([]);
  const [bindings, setBindings] = useState<BindingView[]>([]);
  const [repositories, setRepositories] = useState<RepositoryView[]>([]);
  const [optionsReady, setOptionsReady] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [tab, setTab] = useState<WorkbenchTab>("assignments");
  const [createOpen, setCreateOpen] = useState(false);
  const [form, setForm] = useState({ botId: "", bindingId: "", goal: "", expectedDelivery: "", required: true });
  const [botQuickOpen, setBotQuickOpen] = useState(false);
  const [bindingQuickOpen, setBindingQuickOpen] = useState(false);
  const [peekTarget, setPeekTarget] = useState<PeekTarget | null>(null);
  const [cancelReason, setCancelReason] = useState("");
  const [confirmCancel, setConfirmCancel] = useState(false);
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
      // 下拉里只放本项目的 Bot、绑定与仓库；没有该方法或读失败就留空，不猜。
      const [botList, bindingList, repoList] = await Promise.all([
        typeof client.listBots === "function"
          ? client.listBots(loaded.project_id).catch(() => [] as BotView[])
          : Promise.resolve([] as BotView[]),
        typeof client.listBindings === "function"
          ? client.listBindings(loaded.project_id).catch(() => [] as BindingView[])
          : Promise.resolve([] as BindingView[]),
        typeof client.listRepositories === "function"
          ? client.listRepositories(loaded.project_id).catch(() => [] as RepositoryView[])
          : Promise.resolve([] as RepositoryView[]),
      ]);
      if (ticket !== loadRef.current) return;
      setBots(botList ?? []);
      setBindings(bindingList ?? []);
      setRepositories(repoList ?? []);
      setOptionsReady(true);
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
    void refresh();
    return () => {
      loadRef.current += 1;
    };
  }, [refresh]);

  const openCreate = useCallback(() => {
    createAssignment.clear();
    setCreateOpen(true);
  }, [createAssignment]);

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

  const panel = (
    <div className="panel" aria-label={`任务 ${task.title}`}>
      <div className="panel__head">
        <div style={{ minWidth: 0 }}>
          <div className="row__headline">
            <h3 className="panel__title">{task.title}</h3>
            <span className="badge">{taskStateLabel(task.state)}</span>
            <span className="label mono">修订 {task.revision}</span>
          </div>
          <p className="task__goal">{task.goal}</p>
        </div>
        <div className="row__actions">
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
            <button type="button" className="button button--primary" onClick={openCreate}>
              <IconPlus size={14} />
              新建分工
            </button>
          </div>
          {optionsReady && bots.length === 0 && (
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
            onClose={() => {
              if (!createAssignment.busy) setCreateOpen(false);
            }}
          >
            <form
              aria-label="创建分工表单"
              style={{ display: "flex", flexDirection: "column", gap: 12 }}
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
                  setForm({ botId: form.botId, bindingId: form.bindingId, goal: "", expectedDelivery: "", required: true });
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
                    summary: "执行这条分工的 Bot，只能从本项目的 Bot 成员里选。",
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
                  aria-label="分工目标"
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
                  aria-label="期望交付"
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
              <Alert message={createAssignment.error} />
              <div className="form-row">
                <button type="submit" className="button button--primary" disabled={createAssignment.busy}>
                  创建分工
                </button>
                <button
                  type="button"
                  className="button button--quiet"
                  disabled={createAssignment.busy}
                  onClick={() => setCreateOpen(false)}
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
          onChanged={refresh}
        />
      )}

      {/* ------------------------------------------------------ 风险操作 */}
      {tab === "cancel" && (
        <section className="section" aria-label="取消任务">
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
            <div className="result" aria-label="取消结果">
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
