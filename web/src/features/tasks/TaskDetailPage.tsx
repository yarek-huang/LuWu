// 任务详情：目标与验收项在左，四类状态、阻塞与历史在右，终端在左下的深色面。
//
// 页面上没有任何「自动通过」的暗示：进程退出、Agent 本轮结束、交付打回分属
// 不同的行；阻塞列表区分未读/已读/已解除，复发会显示是第几次。
//
// 终端会话的自动发现与绑定隔离：
//   * 显式传了 sessionId 时，沿用严格校验——只有「取到的就是那个会话」且
//     「绑定的就是本任务」才挂载，未绑定/绑到别处一律不挂、不读四类状态，
//     也不借用别的会话顶替；
//   * 没传 sessionId 时（从任务列表进来、或地址栏只带 ?task=），用
//     listTerminalSessions 找出严格绑定到本 taskId 的会话并激活第一个；
//   * 多个绑定到本任务的会话在终端上方给一排切换芯片。
//
// 左栏用分段页签切「概览与终端」与「分工与验收」：不离开详情页就能做完分工
// 预检、派发、交付复核与人工验收。

import { useCallback, useEffect, useRef, useState } from "react";

import type {
  BlockView,
  FactHistoryRecord,
  FactsView,
  LuWuClient,
  TaskView,
  TerminalSessionView,
} from "../../api/client";
import { TerminalPane } from "../../terminal/TerminalPane";
import { SegmentedTabs, describeError, formatTime } from "../ui/controls";
import { FactsBlock, statusText } from "../facts/FactsSummary";
import { taskStateLabel } from "./AcceptancePanel";
import { TaskWorkbench } from "./TaskWorkbench";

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

/** 找出严格绑定到本任务的终端会话；替身客户端没实现该方法时返回空列表。 */
async function listBoundSessions(client: LuWuClient, taskId: string): Promise<TerminalSessionView[]> {
  try {
    if (typeof client.listTerminalSessions !== "function") return [];
    const list = await client.listTerminalSessions();
    if (!Array.isArray(list)) return [];
    return list.filter((item): item is TerminalSessionView =>
      Boolean(item) && typeof item.session_id === "string" && item.binding?.task_id === taskId,
    );
  } catch {
    return [];
  }
}

export function TaskDetailPage(props: TaskDetailPageProps): JSX.Element {
  const { client, taskId, sessionId } = props;
  const [task, setTask] = useState<TaskView | null>(null);
  const [session, setSession] = useState<TerminalSessionView | null>(null);
  const [siblings, setSiblings] = useState<TerminalSessionView[]>([]);
  const [history, setHistory] = useState<FactHistoryRecord[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [view, setView] = useState<DetailView>("overview");
  const [conversationOpen, setConversationOpen] = useState(false);
  // 每次读取带一个序号：换了任务或会话之后，晚到的旧响应不许再写回来。
  const loadRef = useRef(0);

  useEffect(() => {
    setView("overview");
  }, [taskId]);

  const refresh = useCallback(async () => {
    const ticket = ++loadRef.current;
    // 先清掉上一个任务的终端与历史，避免换任务时把旧终端当成本任务的。
    setTask(null);
    setSession(null);
    setSiblings([]);
    setHistory([]);
    setError(null);
    try {
      const loaded = await client.getTask(taskId);
      if (ticket !== loadRef.current) return;
      setTask(loaded);

      if (sessionId) {
        const target = sessionId;
        const terminal = await client.getTerminalSession(target);
        if (ticket !== loadRef.current) return;
        // 只有「绑定的就是本任务」且「取到的就是请求的那个会话」才展示。
        // 未绑定的会话与绑定到别的任务的会话都不属于这个任务：不展示、不读它的
        // 四类状态与阻塞，也不挂载终端面板（不会为一个不属于这里的终端开连接）。
        if (!terminal || terminal.session_id !== target || terminal.binding?.task_id !== taskId) {
          setSession(null);
          setSiblings([]);
          setHistory([]);
          return;
        }
        const facts = await client.getFacts(target);
        if (ticket !== loadRef.current) return;
        setSession(terminal);
        setHistory(facts.history ?? []);
        // 显式会话校验合法之后，才找出同样严格绑定到本任务的兄弟会话用于切换。
        const bound = await listBoundSessions(client, taskId);
        if (ticket !== loadRef.current) return;
        const merged = bound.some((item) => item.session_id === terminal.session_id)
          ? bound
          : [terminal, ...bound];
        setSiblings(merged);
        return;
      }

      // 没传 sessionId：自动发现严格绑定到本 taskId 的终端，激活第一个。
      const bound = await listBoundSessions(client, taskId);
      if (ticket !== loadRef.current) return;
      setSiblings(bound);
      const first = bound[0];
      if (!first) return;
      const autoId = first.session_id;
      const terminal = await client.getTerminalSession(autoId);
      if (ticket !== loadRef.current) return;
      // 再次核实绑定：列表和会话视图都说是本任务才挂载。
      if (!terminal || terminal.session_id !== autoId || terminal.binding?.task_id !== taskId) {
        setSession(null);
        setHistory([]);
        return;
      }
      const facts = await client.getFacts(autoId);
      if (ticket !== loadRef.current) return;
      setSession(terminal);
      setHistory(facts.history ?? []);
    } catch (err) {
      if (ticket !== loadRef.current) return;
      setError(describeError(err));
    }
  }, [client, sessionId, taskId]);

  useEffect(() => {
    void refresh();
    return () => {
      // 卸载或换任务时作废在途请求。
      loadRef.current += 1;
    };
  }, [refresh]);

  /** 在本任务绑定的一组终端之间切换；仍然逐个核实绑定，绝不串号。 */
  const switchSession = useCallback(
    async (targetId: string) => {
      const ticket = ++loadRef.current;
      try {
        const terminal = await client.getTerminalSession(targetId);
        if (ticket !== loadRef.current) return;
        if (!terminal || terminal.session_id !== targetId || terminal.binding?.task_id !== taskId) return;
        const facts = await client.getFacts(targetId);
        if (ticket !== loadRef.current) return;
        setSession(terminal);
        setHistory(facts.history ?? []);
        setError(null);
      } catch (err) {
        if (ticket !== loadRef.current) return;
        setError(describeError(err));
      }
    },
    [client, taskId],
  );

  if (error) {
    return (
      <p role="alert" className="ledger__detail" style={{ color: "var(--brick)" }}>
        {error}
      </p>
    );
  }
  if (!task) {
    return <p className="ledger__session">正在读取任务……</p>;
  }

  const pendingBlocks = (session?.blocks ?? []).filter((b) => b.pending);
  const resolvedBlocks = (session?.blocks ?? []).filter((b) => !b.pending);

  return (
    <div className="detail">
      <div>
        <div className="row__headline">
          <h2 className="task__title">{task.title}</h2>
          <span className="badge">{taskStateLabel(task.state)}</span>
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
          <>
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

            {session && siblings.length > 1 && (
              <div className="chip-row" role="group" aria-label="本任务的终端会话" style={{ marginTop: 12 }}>
                {siblings.map((item) => {
                  const active = item.session_id === session.session_id;
                  return (
                    <button
                      key={item.session_id}
                      type="button"
                      className="chip"
                      aria-pressed={active}
                      onClick={() => void switchSession(item.session_id)}
                    >
                      <span>{item.display_name}</span>
                      {item.pending_blocks > 0 && (
                        <span
                          className="badge badge--warning"
                          style={{ marginLeft: 6 }}
                          title={`待处理阻塞 ${item.pending_blocks} 条`}
                        >
                          {item.pending_blocks}
                        </span>
                      )}
                    </button>
                  );
                })}
              </div>
            )}

            {session && (
              <TerminalPane
                key={session.session_id}
                client={client}
                sessionId={session.session_id}
                displayName={session.display_name}
                control={session.control}
                automaticInput={false}
              />
            )}
          </>
        )}

        {view === "workbench" && <TaskWorkbench client={client} taskId={taskId} />}
      </div>

      <aside>
        {session && (
          <section className="section" aria-label="四类状态">
            <h3 className="section__title">四类状态</h3>
            <FactsBlock facts={session.facts} />
            <p className="label" style={{ marginTop: 8, maxWidth: "40ch" }}>
              连接、进程、Agent 与交付分别记录：任何一项都不足以说明交付已通过。
            </p>
          </section>
        )}

        {session && (
          <section className="section" aria-label="阻塞">
            <h3 className="section__title">阻塞</h3>
            {pendingBlocks.length === 0 && resolvedBlocks.length === 0 && (
              <p className="label">这个终端目前没有阻塞记录。</p>
            )}
            {pendingBlocks.length > 0 && (
              <ul className="items">
                {pendingBlocks.map((block) => (
                  <BlockRow key={block.block_id} block={block} sessionId={session.session_id} />
                ))}
              </ul>
            )}
            {resolvedBlocks.length > 0 && (
              <p className="label" style={{ marginTop: 10 }}>
                已解除 {resolvedBlocks.length} 条，保留在历史里。
              </p>
            )}
          </section>
        )}

        {session && (
          <section className="section" aria-label="状态历史">
            <h3 className="section__title">状态历史</h3>
            <ul className="history">
              {history.map((rec) => (
                <li className="history__row" key={rec.id}>
                  <span className="history__time">{formatTime(rec.recorded_at)}</span>
                  <span>
                    {kindLabel(rec.kind)} {statusText(rec.status)}
                    {rec.source && <span className="four__source"> · {rec.source}</span>}
                    {rec.ignored_reason && (
                      <span className="history__ignored"> · 未采用：{rec.ignored_reason}</span>
                    )}
                  </span>
                </li>
              ))}
            </ul>
            <button
              type="button"
              className="button button--quiet"
              style={{ marginTop: 10 }}
              onClick={() => {
                setConversationOpen((v) => !v);
                void refresh();
              }}
            >
              {conversationOpen ? "收起刷新结果" : "刷新状态"}
            </button>
          </section>
        )}

        {!session && (
          <div className="empty">
            <strong>这个任务还没有终端会话</strong>
            运行建立后，终端、四类状态与阻塞会出现在这里。
          </div>
        )}
      </aside>
    </div>
  );
}

function BlockRow(props: { block: BlockView; sessionId: string }): JSX.Element {
  const { block } = props;
  return (
    <li className="items__row">
      <span className={`tick tick--${block.state === "read" ? "pending" : "blocked"}`} aria-hidden="true" />
      <span className="items__text">
        {block.kind}
        {block.detail ? ` — ${block.detail}` : ""}
        {block.occurrence_no > 1 && <span className="label mono"> · 第 {block.occurrence_no} 次发生</span>}
      </span>
      <span className="items__method">{block.state === "read" ? "已读，仍在待处理" : "未读"}</span>
    </li>
  );
}

function kindLabel(kind: string): string {
  switch (kind) {
    case "connection":
      return "连接";
    case "process":
      return "进程";
    case "agent":
      return "Agent";
    case "delivery":
      return "交付";
    default:
      return kind;
  }
}

function methodLabel(method: string): string {
  switch (method) {
    case "automated":
      return "自动化测试";
    case "manual":
      return "人工测试";
    case "review":
      return "人工评审";
    case "mixed":
      return "混合验证";
    default:
      return method;
  }
}

// FactsView 在这里只为类型齐备而引用，避免未使用告警。
export type { FactsView };
