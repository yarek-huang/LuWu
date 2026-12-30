// 任务详情：目标与验收项在上，常驻终端停靠栏在下方（可停靠 / 分屏 / 折叠 / 专注）。
//
// 页面上没有任何「自动通过」的暗示：进程退出、Agent 本轮结束、交付打回分属
// 不同的行；阻塞列表区分未读/已读/已解除，复发会显示是第几次。
//
// 左栏用分段页签切「概览与终端」与「分工与验收」：不离开详情页就能做完分工
// 预检、派发、交付复核与人工验收。终端与状态逻辑整个交给 <TerminalDock>，它位于
// 条件分支之外保持挂载——切到「分工与验收」或切换停靠形态都不会卸载终端面板，
// 连接与 epoch 不断。内嵌的 <TaskWorkbench hideTerminalDock /> 不再重复挂一个停靠栏。
//
// 终端会话的绑定隔离规则见 TerminalDock.tsx（link.test.tsx 的 10 项安全断言全在
// 那里守住：显式会话绑定不符时绝不展示、绝不借用本任务别的合法终端顶替）。

import { useCallback, useEffect, useRef, useState } from "react";

import type { AcceptanceReviewView, FactsView, LuWuClient, TaskView } from "../../api/client";
import { SegmentedTabs, describeError } from "../ui/controls";
import { taskStateLabel } from "./AcceptancePanel";
import { AcceptanceCapsule, TaskWorkbench } from "./TaskWorkbench";
import { TerminalDock } from "./TerminalDock";

export type TaskDetailPageProps = {
  client: LuWuClient;
  taskId: string;
  /** 这个任务所在的终端会话；没有会话时页面自动查找绑定到本任务的终端。 */
  sessionId?: string;
  /** 返回来源页（外壳在顶栏渲染返回按钮，这里预留给页内联动）。 */
  onBack?: () => void;
  /** 返回按钮的文案（如「收件箱」「终端」）。 */
  backLabel?: string;
  /** 阻塞状态变化后通知外壳刷新待处理计数。 */
  onPendingBlocksChanged?: () => void;
};

type DetailView = "overview" | "workbench";

export function TaskDetailPage(props: TaskDetailPageProps): JSX.Element {
  const { client, taskId, sessionId } = props;
  const [task, setTask] = useState<TaskView | null>(null);
  const [review, setReview] = useState<AcceptanceReviewView | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [view, setView] = useState<DetailView>("overview");
  // 所属项目已归档（#89）：嵌在详情页里的工作台也收起写入口。
  const [projectArchived, setProjectArchived] = useState(false);
  // 每次读取带一个序号：换了任务之后，晚到的旧响应不许再写回来。
  const loadRef = useRef(0);

  const loadTask = useCallback(async () => {
    const ticket = ++loadRef.current;
    setTask(null);
    setReview(null);
    setError(null);
    setProjectArchived(false);
    try {
      const loaded = await client.getTask(taskId);
      if (ticket !== loadRef.current) return;
      setTask(loaded);
      // 归档项目下的既有任务同样只读（#89）：读不到项目清单就按未归档处理，不误伤写入口。
      // 必须带 include_archived（#90）：不带参时后端只返回未归档项目，归档项目永远查不到，
      // owner?.archived_at 恒为 null，写入口就收不起来。
      if (typeof client.listProjects === "function") {
        try {
          const page = await client.listProjects(true);
          if (ticket !== loadRef.current) return;
          const owner = (page?.projects ?? []).find((item) => item.id === loaded.project_id);
          setProjectArchived(owner?.archived_at != null);
        } catch {
          if (ticket !== loadRef.current) return;
          setProjectArchived(false);
        }
      }
      // 验收项概览胶囊：验收视图读不到就只显示必需项数，不猜结论。
      if (typeof client.acceptanceReview === "function") {
        try {
          const loadedReview = await client.acceptanceReview(taskId);
          if (ticket !== loadRef.current) return;
          setReview(loadedReview ?? null);
        } catch {
          if (ticket !== loadRef.current) return;
          setReview(null);
        }
      }
    } catch (err) {
      if (ticket !== loadRef.current) return;
      setError(describeError(err));
    }
  }, [client, taskId]);

  useEffect(() => {
    setView("overview");
    void loadTask();
    return () => {
      // 卸载或换任务时作废在途请求。
      loadRef.current += 1;
    };
  }, [loadTask]);

  // 终端的读取与任务本身同时开始：停靠栏首帧就挂载，任务与会话并行读取、同批落地，
  // 不会因为「等任务出来才挂停靠栏」而多隔一帧。
  return (
    <TerminalDock
      client={client}
      taskId={taskId}
      sessionId={sessionId}
      onPendingBlocksChanged={props.onPendingBlocksChanged}
    >
      {error ? (
        <p role="alert" className="ledger__detail" style={{ color: "var(--brick)" }}>
          {error}
        </p>
      ) : !task ? (
        <p className="ledger__session loading-line">正在读取任务……</p>
      ) : (
        <>
          <div className="row__headline">
            <h2 className="task__title">{task.title}</h2>
            <span className="badge">{taskStateLabel(task.state)}</span>
            <AcceptanceCapsule task={task} review={review} />
            <span className="label mono">修订 {task.revision}</span>
          </div>
          <p className="task__goal">{task.goal}</p>

          <div className="form-row" style={{ marginTop: 12, marginBottom: 4 }}>
            <SegmentedTabs<DetailView>
              label="任务详情视图"
              value={view}
              onChange={setView}
              options={[
                { value: "overview", label: "概览与终端" },
                { value: "workbench", label: "分工与验收" },
              ]}
            />
          </div>

          {view === "overview" && (
            <section className="section" aria-label="验收项">
              <h3 className="section__title">验收项</h3>
              <ul className="items">
                {task.acceptance_items.map((item) => (
                  <li className="items__row" key={item.item_id}>
                    <span className={`tick tick--${item.required ? "ok" : "off"}`} aria-hidden="true" />
                    <span className="items__text">{item.text}</span>
                    <span className="items__method">
                      {item.required ? "必需" : "可选"} · {methodLabel(item.verification_method)}
                    </span>
                  </li>
                ))}
              </ul>
            </section>
          )}

          {/* 工作台自己不再挂停靠栏：终端停靠栏在页面上方这一层保持常驻，切页签不断连。 */}
          {view === "workbench" && (
            <TaskWorkbench client={client} taskId={taskId} hideTerminalDock projectArchived={projectArchived} />
          )}
        </>
      )}
    </TerminalDock>
  );
}

function methodLabel(method: string): string {
  switch (method) {
    case "automated":
    case "automated_test":
      return "自动化测试";
    case "manual":
    case "manual_test":
      return "人工测试";
    case "review":
    case "manual_review":
      return "人工评审";
    case "mixed":
      return "混合验证";
    default:
      return method;
  }
}

// FactsView 在这里只为类型齐备而引用，避免未使用告警。
export type { FactsView };
