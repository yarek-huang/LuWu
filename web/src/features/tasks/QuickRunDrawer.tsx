// 两个减摩抽屉（#98）：
//   * QuickRunDrawer「快速运行」：选项目 / 绑定 / Bot，填标题、目标、预期交付，一次提交
//     先 createTask（带一条默认必需验收项）再 createAssignment；任一步失败就地报错并停在
//     那一步，任务已经建好时重试只补分工，不会重复建任务。
//   * CopyTaskStructureDrawer「复制任务结构」：以当前任务为模板新建一个任务并复制它的分工
//     结构（Bot、绑定、目标、expected_delivery、必需标记与三类前置条件），不复制验收结论、
//     执行记录、交付与会话。客户端缺某个接口时降级并明说缺了什么。
//
// 所有写动作只走既有接口；被复制的对象都是新建的，模板任务本身不会被改动。

import { useCallback, useEffect, useState, type FormEvent } from "react";

import type {
  AssignmentView,
  BindingView,
  BotView,
  LuWuClient,
  PrerequisiteInput,
  ProjectView,
  TaskView,
} from "../../api/client";
import {
  Alert,
  Drawer,
  Facts,
  Field,
  Select,
  TextArea,
  TextInput,
  describeError,
  useAction,
} from "../ui/controls";

/** 快速运行默认的必需验收项：一句话就能判定，用户可以在抽屉里改。 */
export const QUICK_RUN_DEFAULT_ACCEPTANCE = "结果满足目标";

export type QuickRunDrawerProps = {
  client: LuWuClient;
  open: boolean;
  /** 当前选中的项目（默认值）。 */
  projectId: string;
  /** 可选的未归档项目。 */
  projects: ProjectView[];
  onClose: () => void;
  /**
   * 任务与分工都建好之后回调：新任务、所属项目。由任务页负责切换项目 / 选中新任务 / 关抽屉。
   */
  onCreated: (task: TaskView, projectId: string) => void | Promise<void>;
};

/** QuickRunDrawer 是一步到位的「建任务 + 建一条分工」抽屉。 */
export function QuickRunDrawer(props: QuickRunDrawerProps): JSX.Element | null {
  const { client, open, projectId: defaultProjectId, projects, onClose, onCreated } = props;
  const [projectId, setProjectId] = useState(defaultProjectId);
  const [bindings, setBindings] = useState<BindingView[]>([]);
  const [bots, setBots] = useState<BotView[]>([]);
  const [bindingId, setBindingId] = useState("");
  const [botId, setBotId] = useState("");
  const [title, setTitle] = useState("");
  const [goal, setGoal] = useState("");
  const [expectedDelivery, setExpectedDelivery] = useState("");
  const [acceptanceText, setAcceptanceText] = useState(QUICK_RUN_DEFAULT_ACCEPTANCE);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // 已经建好的任务：第二步失败后重试只补分工，不重复建任务。
  const [createdTask, setCreatedTask] = useState<TaskView | null>(null);
  const [optionsError, setOptionsError] = useState<string | null>(null);
  // 打开时的初始快照：任一输入偏离它就算脏（Escape / 关闭先弹放弃确认）。
  const [initialSnapshot, setInitialSnapshot] = useState<string | null>(null);

  useEffect(() => {
    if (!open) return;
    setProjectId(defaultProjectId);
    setBindingId("");
    setBotId("");
    setTitle("");
    setGoal("");
    setExpectedDelivery("");
    setAcceptanceText(QUICK_RUN_DEFAULT_ACCEPTANCE);
    setBusy(false);
    setError(null);
    setOptionsError(null);
    setCreatedTask(null);
    setInitialSnapshot(
      JSON.stringify({
        projectId: defaultProjectId,
        bindingId: "",
        botId: "",
        title: "",
        goal: "",
        expectedDelivery: "",
        acceptanceText: QUICK_RUN_DEFAULT_ACCEPTANCE,
      }),
    );
  }, [open, defaultProjectId]);

  useEffect(() => {
    if (!open || !projectId) return;
    let alive = true;
    setOptionsError(null);
    void (async () => {
      const problems: string[] = [];
      try {
        const list = typeof client.listBindings === "function" ? await client.listBindings(projectId) : [];
        if (alive) setBindings(Array.isArray(list) ? list : []);
      } catch (err) {
        problems.push(`读取仓库绑定失败：${describeError(err)}`);
        if (alive) setBindings([]);
      }
      try {
        const list = typeof client.listBots === "function" ? await client.listBots(projectId) : [];
        const enabled = (Array.isArray(list) ? list : []).filter((bot) => bot.enabled !== false);
        if (alive) setBots(enabled);
      } catch (err) {
        problems.push(`读取 Bot 失败：${describeError(err)}`);
        if (alive) setBots([]);
      }
      if (alive && problems.length > 0) setOptionsError(problems.join("；"));
    })();
    return () => {
      alive = false;
    };
  }, [client, open, projectId]);

  const snapshot = JSON.stringify({ projectId, bindingId, botId, title, goal, expectedDelivery, acceptanceText });
  const dirty = initialSnapshot !== null && initialSnapshot !== snapshot && createdTask === null;

  const close = useCallback(() => {
    if (busy) return;
    setInitialSnapshot(null);
    onClose();
  }, [busy, onClose]);

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    if (busy) return;
    if (!projectId) {
      setError("先选择项目。");
      return;
    }
    if (!createdTask) {
      if (!title.trim()) {
        setError("先填任务标题。");
        return;
      }
      if (!goal.trim()) {
        setError("先填目标：要达成什么可验收的结果。");
        return;
      }
    }
    if (!botId) {
      setError("先选一个 Bot 来执行这条分工。");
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
                text: acceptanceText.trim() || QUICK_RUN_DEFAULT_ACCEPTANCE,
                required: true,
                verification_method: "automated_test",
              },
            ],
          });
          setCreatedTask(task);
        } catch (err) {
          setError(`第 1 步创建任务失败：${describeError(err)}`);
          setBusy(false);
          return;
        }
      }
      try {
        if (typeof client.createAssignment !== "function") throw new Error("当前客户端不支持创建分工");
        await client.createAssignment(task.id, {
          bot_id: botId,
          required: true,
          goal: goal.trim(),
          ...(bindingId ? { binding_id: bindingId } : {}),
          ...(expectedDelivery.trim() ? { expected_delivery: expectedDelivery.trim() } : {}),
        });
      } catch (err) {
        setError(
          `第 2 步创建分工失败：${describeError(err)}。任务已创建（${task.id} · ${task.title}），修正后重试只补分工，不会重复建任务。`,
        );
        setBusy(false);
        return;
      }
      setInitialSnapshot(null);
      setBusy(false);
      await onCreated(task, projectId);
    })();
  };

  if (!open) return null;

  return (
    <Drawer
      open
      width="lg"
      title="快速运行"
      subtitle="一次提交：新建任务 → 建一条分工 → 打开新任务（预检与派发仍需人工确认）"
      onClose={close}
      dirty={dirty}
    >
      <form
        aria-label="快速运行表单"
        style={{ display: "flex", flexDirection: "column", gap: 12 }}
        onSubmit={submit}
      >
        <p className="label section__note">
          这里只创建任务和一条分工，不会自动预检、派发或启动执行；预检与派发确认仍在分工的「运行与核对」里由人点头。
        </p>
        <Field label="项目" info={{ summary: "新任务归属的项目，默认是当前项目。" }}>
          <Select
            aria-label="快速运行项目"
            value={projectId}
            onChange={(ev) => {
              setProjectId(ev.target.value);
              setBindingId("");
              setBotId("");
            }}
          >
            <option value="">选择项目</option>
            {projects.map((project) => (
              <option key={project.id} value={project.id}>
                {project.name}
              </option>
            ))}
          </Select>
        </Field>
        {optionsError && (
          <p className="label" role="note">
            {optionsError}
          </p>
        )}
        <Field
          label="仓库绑定"
          info={{
            summary: "这条分工在哪个已登记的仓库副本（绑定）上执行。",
            constraints: ["只列出当前项目下的绑定；也可以先不绑定，预检前再补。"],
          }}
        >
          <Select aria-label="快速运行仓库绑定" value={bindingId} onChange={(ev) => setBindingId(ev.target.value)}>
            <option value="">不绑定仓库</option>
            {bindings.map((binding) => (
              <option key={binding.id} value={binding.id}>
                {binding.canonical_path}
                {binding.state === "confirmed" ? "" : "（待确认）"}
              </option>
            ))}
          </Select>
        </Field>
        <Field
          label="Bot"
          info={{
            summary: "执行这条分工的 Bot；只列出当前项目里已启用的 Bot。",
            constraints: ["列表为空时先到项目页启用或新建 Bot。"],
          }}
        >
          <Select aria-label="快速运行 Bot" value={botId} onChange={(ev) => setBotId(ev.target.value)}>
            <option value="">选择 Bot</option>
            {bots.map((bot) => (
              <option key={bot.id} value={bot.id}>
                {bot.name}
              </option>
            ))}
          </Select>
        </Field>
        <Field label="任务标题" info={{ summary: "一句话概括这次要交付的需求，会显示在任务列表里。" }}>
          <TextInput
            aria-label="快速运行标题"
            value={title}
            placeholder="例如：把派发做成人工确认"
            onChange={(ev) => setTitle(ev.target.value)}
          />
        </Field>
        <Field
          label="目标"
          info={{
            summary: "任务与这条分工都要达成的可验收结果；同时写进任务目标和分工目标。",
            examples: [{ label: "结果描述", value: "派发只能由人确认，服务不自动开始。" }],
          }}
        >
          <TextArea
            aria-label="快速运行目标"
            rows={2}
            value={goal}
            placeholder="例如：派发只能由人确认，服务不自动开始。"
            onChange={(ev) => setGoal(ev.target.value)}
          />
        </Field>
        <Field label="预期交付（可选）" info={{ summary: "对交付物的预期描述：期望的提交、报告或产物。" }}>
          <TextInput
            aria-label="快速运行预期交付"
            value={expectedDelivery}
            placeholder="例如：一个通过全部测试的提交"
            onChange={(ev) => setExpectedDelivery(ev.target.value)}
          />
        </Field>
        <Field
          label="默认必需验收项"
          info={{
            summary: "新任务至少要有一个必需的验收项；这里预填一条，创建后仍可在编辑任务里改。",
            constraints: ["标识固定为 item-1，验证方式为自动化测试，必需。"],
          }}
        >
          <TextInput
            aria-label="快速运行验收项"
            value={acceptanceText}
            placeholder={QUICK_RUN_DEFAULT_ACCEPTANCE}
            onChange={(ev) => setAcceptanceText(ev.target.value)}
          />
        </Field>
        <Alert message={error} />
        <div className="form-row">
          <button type="submit" className="button button--primary" disabled={busy}>
            {createdTask ? "重试创建分工" : "创建并打开"}
          </button>
          <button type="button" className="button button--quiet" disabled={busy} onClick={close}>
            先不创建
          </button>
        </div>
      </form>
    </Drawer>
  );
}

// ------------------------------------------------------------ 复制任务结构

/** CopyStructureResult 是一次结构复制的落盘结果：新建的任务与逐项计数。 */
export type CopyStructureResult = {
  task: TaskView;
  /** 已复制到新任务的分工数。 */
  assignmentsCopied: number;
  /** 已复制的前置条件数。 */
  prerequisitesCopied: number;
  /** 降级或跳过的说明：缺哪个接口、跳过了什么；为空表示全部复制到位。 */
  notes: string[];
};

/**
 * mapPrerequisites 把模板分工的前置条件映射到新分工：上游分工按旧 ID → 新 ID 重映射，
 * 找不到对应新分工的上游条件直接跳过并记下原因（绝不把旧任务的分工 ID 带进新任务）。
 */
function mapPrerequisites(
  prerequisites: PrerequisiteInput[],
  idMap: Map<string, string>,
  skipNotes: string[],
): PrerequisiteInput[] {
  const out: PrerequisiteInput[] = [];
  for (const prereq of prerequisites) {
    const kind = prereq.kind;
    if (kind === "upstream_delivered") {
      const oldId = prereq.upstream_assignment_id?.trim() ?? "";
      const mapped = idMap.get(oldId);
      if (!mapped) {
        skipNotes.push(`跳过一条上游分工前置条件：找不到模板分工 ${oldId || "（空）"} 对应的新分工`);
        continue;
      }
      out.push({ kind, upstream_assignment_id: mapped });
      continue;
    }
    if (kind === "delivery_confirmed") {
      const deliveryId = prereq.delivery_id?.trim() ?? "";
      if (!deliveryId) continue;
      out.push({ kind, delivery_id: deliveryId });
      continue;
    }
    if (kind === "version_available") {
      const targetNodeId = prereq.target_node_id?.trim() ?? "";
      const requiredOid = prereq.required_oid?.trim().toLowerCase() ?? "";
      if (!targetNodeId || !requiredOid) continue;
      out.push({ kind, target_node_id: targetNodeId, required_oid: requiredOid });
    }
  }
  return out;
}

export type CopyTaskStructureDrawerProps = {
  client: LuWuClient;
  open: boolean;
  /** 模板任务（当前工作台的任务）。 */
  task: TaskView;
  onClose: () => void;
  /** 复制成功后可打开新任务（由任务页 / 工作台提供）。 */
  onOpenTask?: (taskId: string) => void;
};

/** CopyTaskStructureDrawer 以当前任务为模板新建任务，并复制它的分工结构（不复制结论与执行记录）。 */
export function CopyTaskStructureDrawer(props: CopyTaskStructureDrawerProps): JSX.Element | null {
  const { client, open, task, onClose, onOpenTask } = props;
  const [title, setTitle] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<CopyStructureResult | null>(null);
  const action = useAction();

  useEffect(() => {
    if (!open) return;
    setTitle(`${task.title}（副本）`);
    setError(null);
    setResult(null);
  }, [open, task.id, task.title]);

  if (!open) return null;

  const dirty = result === null && title !== `${task.title}（副本）`;
  const close = () => {
    if (action.busy) return;
    onClose();
  };

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    const nextTitle = title.trim();
    if (!nextTitle) {
      setError("新任务标题不能为空。");
      return;
    }
    setError(null);
    void action.run(async () => {
      if (typeof client.createTask !== "function") {
        setError("当前客户端不支持创建任务，无法复制任务结构。");
        return;
      }
      const notes: string[] = [];
      // 1. 新建任务：复制标题（用户可改）、目标与验收项结构（不复制任何验收结论）。
      const created = await client.createTask(task.project_id, {
        title: nextTitle,
        goal: task.goal,
        acceptance_items: task.acceptance_items.map((item) => ({
          stable_key: item.stable_key,
          text: item.text,
          required: item.required,
          verification_method: item.verification_method,
          ...(item.input_kind ? { input_kind: item.input_kind } : {}),
        })),
      });
      // 2. 逐条重建分工：Bot、绑定、目标、expected_delivery 与必需标记；不复制 run / 交付。
      const idMap = new Map<string, string>();
      const pendingPrereqs: { newId: string; revision: number; prerequisites: PrerequisiteInput[] }[] = [];
      let assignmentsCopied = 0;
      if (typeof client.createAssignment !== "function") {
        notes.push("当前客户端不支持创建分工：只新建了任务，分工结构没有复制。");
      } else {
        for (const summary of task.assignments) {
          let detail: AssignmentView | null = null;
          if (typeof client.getAssignment === "function") {
            try {
              detail = await client.getAssignment(summary.id);
            } catch {
              detail = null;
            }
          }
          const goal = detail?.goal ?? summary.goal ?? "";
          const bindingId = detail?.binding_id ?? summary.binding_id ?? "";
          const expectedDelivery = detail?.expected_delivery ?? summary.expected_delivery ?? "";
          const createdAssignment = await client.createAssignment(created.id, {
            bot_id: detail?.bot_id ?? summary.bot_id,
            required: detail?.required ?? summary.required,
            goal,
            ...(bindingId ? { binding_id: bindingId } : {}),
            ...(expectedDelivery ? { expected_delivery: expectedDelivery } : {}),
          });
          assignmentsCopied += 1;
          idMap.set(summary.id, createdAssignment.id);
          const prerequisites: PrerequisiteInput[] = (detail?.prerequisites ?? []).map((prereq) => ({
            kind: prereq.kind,
            ...(prereq.upstream_assignment_id ? { upstream_assignment_id: prereq.upstream_assignment_id } : {}),
            ...(prereq.delivery_id ? { delivery_id: prereq.delivery_id } : {}),
            ...(prereq.required_oid ? { required_oid: prereq.required_oid } : {}),
            ...(prereq.target_node_id ? { target_node_id: prereq.target_node_id } : {}),
            ...(prereq.note ? { note: prereq.note } : {}),
          }));
          if (prerequisites.length > 0) {
            pendingPrereqs.push({
              newId: createdAssignment.id,
              revision: createdAssignment.revision,
              prerequisites,
            });
          }
        }
      }
      // 3. 前置条件：全部新分工建好后再回填（上游分工可能排在后面创建）。
      let prerequisitesCopied = 0;
      if (pendingPrereqs.length > 0) {
        if (typeof client.updateAssignment !== "function") {
          notes.push("当前客户端不支持修订分工：前置条件没有复制。");
        } else {
          const skipNotes: string[] = [];
          for (const pending of pendingPrereqs) {
            const mapped = mapPrerequisites(pending.prerequisites, idMap, skipNotes);
            if (mapped.length === 0) continue;
            await client.updateAssignment(
              pending.newId,
              { prerequisites: mapped, reason: "从模板任务复制分工结构" },
              pending.revision,
            );
            prerequisitesCopied += mapped.length;
          }
          notes.push(...skipNotes);
        }
      }
      setResult({ task: created, assignmentsCopied, prerequisitesCopied, notes });
    });
  };

  return (
    <Drawer
      open
      width="lg"
      title="复制任务结构"
      subtitle={`模板：${task.title}`}
      onClose={close}
      dirty={dirty}
    >
      <form
        aria-label="复制任务结构表单"
        style={{ display: "flex", flexDirection: "column", gap: 12 }}
        onSubmit={submit}
      >
        <p className="label section__note">
          只复制结构：标题（可改）、目标、验收项、每条分工的 Bot / 绑定 / 目标 / expected_delivery / 必需标记与前置条件。
          不复制验收结论、执行记录、交付与会话；新任务是独立的草稿，需要重新预检、派发与验收。
        </p>
        {result === null && (
          <>
            <Field label="新任务标题" info={{ summary: "新任务的标题，默认在模板标题后加「（副本）」，可以改。" }}>
              <TextInput
                aria-label="新任务标题"
                value={title}
                placeholder="例如：把派发做成人工确认（副本）"
                onChange={(ev) => setTitle(ev.target.value)}
              />
            </Field>
            <Facts
              rows={[
                ["将复制验收项", `${task.acceptance_items.length} 项`],
                ["将复制分工", `${task.assignments.length} 条（含前置条件结构）`],
                ["不复制", "验收结论、执行记录、交付与会话"],
              ]}
            />
          </>
        )}
        <Alert message={error} />
        <Alert message={action.error} />
        {result && (
          <div className="result" role="region" aria-label="复制结果">
            <p className="result__headline">
              已创建新任务 {result.task.title}（<span className="mono">{result.task.id}</span>）
            </p>
            <Facts
              rows={[
                ["复制分工", `${result.assignmentsCopied} 条`],
                ["复制前置条件", `${result.prerequisitesCopied} 条`],
                ["降级 / 跳过", result.notes.length > 0 ? result.notes.join("；") : "无"],
              ]}
            />
            <div className="form-row">
              {onOpenTask && (
                <button type="button" className="button button--primary" onClick={() => onOpenTask(result.task.id)}>
                  打开新任务
                </button>
              )}
              <button type="button" className="button button--quiet" onClick={close}>
                关闭
              </button>
            </div>
            {!onOpenTask && (
              <p className="label">新任务已建好：回到任务列表刷新即可看到并打开它。</p>
            )}
          </div>
        )}
        {!result && (
          <div className="form-row">
            <button type="submit" className="button button--primary" disabled={action.busy}>
              创建副本任务
            </button>
            <button type="button" className="button button--quiet" disabled={action.busy} onClick={close}>
              先不复制
            </button>
          </div>
        )}
      </form>
    </Drawer>
  );
}
