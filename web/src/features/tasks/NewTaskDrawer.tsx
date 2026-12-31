// NewTaskDrawer：「新建任务」抽屉（#106）——发起第一单任务只在这里填四件事。
//
//   1. 任务标题
//   2. 要做什么（任务目标 / 默认执行安排要做的事）
//   3. 在哪执行：自动带出项目里已就绪的 仓库 → 机器 → 目录，Agent 预设可换
//   4. 验收标准：默认自动生成一条可检验的标准（项目自带测试全部通过），可改
//
// 不露出：前置条件、验收项标识（stable_key）、验证方式枚举、「期望交付」独立字段——
// 这些由这里按约定自动补齐（stable_key 固定 item-1、验证方式自动化测试、必需）。
// 提交时一次做完两件事：createTask（带那条默认验收标准）→ createAssignment（一条默认
// 执行安排：Bot = 所选 Agent 预设，binding = 自动带出的绑定，goal = 要做什么，required = true）。
// 任一步失败就地报错；任务已经建好时重试只补第二步，不重复建任务。
// 只走既有接口，不改动既有签名。

import { useCallback, useEffect, useState, type FormEvent } from "react";

import type { BindingView, BotView, LuWuClient, NodeView, RepositoryView, TaskView } from "../../api/client";
import { Alert, Drawer, Field, Select, TextArea, TextInput, describeError } from "../ui/controls";

/** 默认自动生成的必需验收标准：一句话可检验，用户可以改。 */
export const DEFAULT_ACCEPTANCE_TEXT = "项目自带测试全部通过";

export type NewTaskDrawerProps = {
  client: LuWuClient;
  open: boolean;
  /** 新任务归属的项目（当前项目）。 */
  projectId: string;
  /** 当前项目名，用于「在哪执行」一行说明。 */
  projectName?: string;
  onClose: () => void;
  /** 任务与默认执行安排都建好之后回调（任务页据此选中新任务、进入流程）。 */
  onCreated: (task: TaskView) => void | Promise<void>;
};

type Execution = {
  binding: BindingView | null;
  bot: BotView | null;
};

/** 已就绪的执行位置：优先挑已核对确认且未归档的绑定。 */
function pickBinding(list: BindingView[]): BindingView | null {
  const alive = list.filter((item) => item.archived_at == null);
  return alive.find((item) => item.state === "confirmed") ?? alive[0] ?? null;
}

/** 已就绪的 Agent 预设：优先挑启用且未归档的。 */
function pickBot(list: BotView[]): BotView | null {
  const alive = list.filter((item) => item.archived_at == null);
  return alive.find((item) => item.enabled !== false) ?? alive[0] ?? null;
}

export function NewTaskDrawer(props: NewTaskDrawerProps): JSX.Element | null {
  const { client, open, projectId, projectName, onClose, onCreated } = props;
  const [title, setTitle] = useState("");
  const [goal, setGoal] = useState("");
  const [acceptance, setAcceptance] = useState(DEFAULT_ACCEPTANCE_TEXT);
  const [botId, setBotId] = useState("");
  const [bots, setBots] = useState<BotView[]>([]);
  const [bindings, setBindings] = useState<BindingView[]>([]);
  const [repositories, setRepositories] = useState<RepositoryView[]>([]);
  const [nodes, setNodes] = useState<NodeView[]>([]);
  const [optionsReady, setOptionsReady] = useState(false);
  const [optionsError, setOptionsError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // 已经建好的任务：第二步（默认执行安排）失败后重试只补第二步，不重复建任务。
  const [createdTask, setCreatedTask] = useState<TaskView | null>(null);

  useEffect(() => {
    if (!open) return;
    setTitle("");
    setGoal("");
    setAcceptance(DEFAULT_ACCEPTANCE_TEXT);
    setBotId("");
    setBusy(false);
    setError(null);
    setOptionsError(null);
    setOptionsReady(false);
    setCreatedTask(null);
  }, [open]);

  // 打开抽屉时读出「在哪执行」要用的四份清单：绑定、预设、仓库、机器。
  // 读不到就降级为空并在抽屉里说明，不阻塞填写。
  useEffect(() => {
    if (!open || !projectId) return;
    let alive = true;
    const problems: string[] = [];
    void (async () => {
      const [bindingList, botList, repoList, nodeList] = await Promise.all([
        typeof client.listBindings === "function"
          ? client.listBindings(projectId).catch((err) => {
              problems.push(`读取落盘记录失败：${describeError(err)}`);
              return [] as BindingView[];
            })
          : Promise.resolve([] as BindingView[]),
        typeof client.listBots === "function"
          ? client.listBots(projectId).catch((err) => {
              problems.push(`读取 Agent 预设失败：${describeError(err)}`);
              return [] as BotView[];
            })
          : Promise.resolve([] as BotView[]),
        typeof client.listRepositories === "function"
          ? client.listRepositories(projectId).catch(() => [] as RepositoryView[])
          : Promise.resolve([] as RepositoryView[]),
        typeof client.listNodes === "function"
          ? client.listNodes().catch(() => [] as NodeView[])
          : Promise.resolve([] as NodeView[]),
      ]);
      if (!alive) return;
      const aliveBindings = (Array.isArray(bindingList) ? bindingList : []).filter((item) => item?.archived_at == null);
      const aliveBots = (Array.isArray(botList) ? botList : []).filter((item) => item?.archived_at == null);
      setBindings(aliveBindings);
      setBots(aliveBots);
      setRepositories(Array.isArray(repoList) ? repoList : []);
      setNodes(Array.isArray(nodeList) ? nodeList : []);
      setOptionsReady(true);
      // 自动带出：默认选已启用的预设，用户只管换预设。
      const bot = pickBot(aliveBots);
      setBotId((current) => current || bot?.id || "");
      if (problems.length > 0) setOptionsError(problems.join("；"));
    })();
    return () => {
      alive = false;
    };
  }, [client, open, projectId]);

  // 脏态：填过任何一项（标题 / 要做什么 / 改过验收标准）就算有未保存输入。
  const dirty = createdTask === null && (title !== "" || goal !== "" || acceptance !== DEFAULT_ACCEPTANCE_TEXT);

  const close = useCallback(() => {
    if (busy) return;
    onClose();
  }, [busy, onClose]);

  const execution: Execution = {
    binding: pickBinding(bindings),
    bot: bots.find((item) => item.id === botId) ?? pickBot(bots),
  };

  const repoName = execution.binding
    ? repositories.find((item) => item.id === execution.binding?.repo_id)?.logical_key ?? execution.binding.repo_id
    : "";
  const nodeName = execution.binding
    ? nodes.find((item) => item.id === execution.binding?.node_id)?.display_name ?? execution.binding.node_id
    : "";

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    if (busy) return;
    if (!createdTask) {
      if (!title.trim()) {
        setError("先填任务标题。");
        return;
      }
      if (!goal.trim()) {
        setError("先说清要做什么。");
        return;
      }
    }
    if (!execution.bot) {
      setError("这个项目还没有可用的 Agent 预设：先到项目页新建或启用一个。");
      return;
    }
    setError(null);
    setBusy(true);
    void (async () => {
      let task = createdTask;
      if (!task) {
        try {
          if (typeof client.createTask !== "function") throw new Error("当前客户端不支持创建任务");
          task = await client.createTask(projectId, {
            title: title.trim(),
            goal: goal.trim(),
            acceptance_items: [
              {
                stable_key: "item-1",
                text: acceptance.trim() || DEFAULT_ACCEPTANCE_TEXT,
                required: true,
                verification_method: "automated_test",
              },
            ],
          });
          setCreatedTask(task);
        } catch (err) {
          setError(`创建任务失败：${describeError(err)}`);
          setBusy(false);
          return;
        }
      }
      try {
        if (typeof client.createAssignment !== "function") throw new Error("当前客户端不支持创建默认执行安排");
        const bot = execution.bot;
        if (!bot) throw new Error("没有可用的 Agent 预设");
        await client.createAssignment(task.id, {
          bot_id: bot.id,
          required: true,
          goal: goal.trim(),
          ...(execution.binding ? { binding_id: execution.binding.id } : {}),
        });
      } catch (err) {
        setError(
          `任务已创建（${task.title}），但默认执行安排没建成：${describeError(err)}。修正后重试只补这一步，不会重复建任务。`,
        );
        setBusy(false);
        return;
      }
      setBusy(false);
      await onCreated(task);
    })();
  };

  if (!open) return null;

  const whereText = execution.binding
    ? `${repoName} → ${nodeName} · ${execution.binding.canonical_path}`
    : optionsReady
      ? "还没有可用的 仓库 → 机器 → 目录：到项目页添加仓库并确认就位后会在这里自动带出。"
      : "正在读取可用的 仓库 → 机器 → 目录……";

  return (
    <Drawer
      open
      width="md"
      title="新建任务"
      subtitle="说清楚要做什么，确认一次，Agent 就在你的机器上开工。"
      onClose={close}
      dirty={dirty}
    >
      <form
        aria-label="新建任务表单"
        style={{ display: "flex", flexDirection: "column", gap: 12 }}
        onSubmit={submit}
      >
        <Field label="任务标题">
          <TextInput
            aria-label="任务标题"
            value={title}
            placeholder="例如：把派发做成人工确认"
            onChange={(ev) => setTitle(ev.target.value)}
          />
        </Field>
        <Field label="要做什么">
          <TextArea
            aria-label="要做什么"
            rows={3}
            value={goal}
            placeholder="例如：派发只能由人确认，服务不自动开始。"
            onChange={(ev) => setGoal(ev.target.value)}
          />
        </Field>
        <div className="field">
          <span className="field__label">在哪执行</span>
          <p className="label" style={{ margin: "4px 0 8px" }}>
            {projectName ? `${projectName} · ` : ""}
            {whereText}
          </p>
          <label className="field__label" htmlFor="new-task-agent-preset">
            Agent 预设
          </label>
          <Select
            id="new-task-agent-preset"
            aria-label="Agent 预设"
            value={execution.bot?.id ?? ""}
            onChange={(ev) => setBotId(ev.target.value)}
            disabled={!optionsReady || bots.length === 0}
          >
            {bots.length === 0 && <option value="">还没有可用的 Agent 预设</option>}
            {bots.map((bot) => (
              <option key={bot.id} value={bot.id}>
                {bot.name}
                {bot.enabled === false ? "（已停用）" : ""}
              </option>
            ))}
          </Select>
        </div>
        <Field label="验收标准" hint="默认自动生成一条可检验的标准，可以直接改。">
          <TextArea
            aria-label="验收标准"
            rows={2}
            value={acceptance}
            placeholder={DEFAULT_ACCEPTANCE_TEXT}
            onChange={(ev) => setAcceptance(ev.target.value)}
          />
        </Field>
        {optionsError && (
          <p className="label" role="note">
            {optionsError}
          </p>
        )}
        <Alert message={error} />
        <div className="form-row">
          <button type="submit" className="button button--primary" disabled={busy}>
            {createdTask ? "重试创建执行安排" : "创建任务"}
          </button>
          <button type="button" className="button button--quiet" disabled={busy} onClick={close}>
            先不创建
          </button>
        </div>
      </form>
    </Drawer>
  );
}
