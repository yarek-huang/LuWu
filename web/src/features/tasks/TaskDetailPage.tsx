// 任务详情：目标与验收项在左，四类状态、阻塞与历史在右，终端在左下的深色面。
//
// 页面上没有任何「自动通过」的暗示：进程退出、Agent 本轮结束、交付打回分属
// 不同的行；阻塞列表区分未读/已读/已解除，复发会显示是第几次。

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
import { FactsBlock, statusText } from "../facts/FactsSummary";

export type TaskDetailPageProps = {
  client: LuWuClient;
  taskId: string;
  /** 这个任务所在的终端会话；没有会话时页面只展示任务本身。 */
  sessionId?: string;
};

export function TaskDetailPage(props: TaskDetailPageProps): JSX.Element {
  const { client, taskId, sessionId } = props;
  const [task, setTask] = useState<TaskView | null>(null);
  const [session, setSession] = useState<TerminalSessionView | null>(null);
  const [history, setHistory] = useState<FactHistoryRecord[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [conversationOpen, setConversationOpen] = useState(false);
  // 每次读取带一个序号：换了任务或会话之后，晚到的旧响应不许再写回来。
  const loadRef = useRef(0);

  const refresh = useCallback(async () => {
    const ticket = ++loadRef.current;
    // 先清掉上一个任务的终端与历史，避免换任务时把旧终端当成本任务的。
    setTask(null);
    setSession(null);
    setHistory([]);
    setError(null);
    try {
      const loaded = await client.getTask(taskId);
      if (ticket !== loadRef.current) return;
      setTask(loaded);
      if (!sessionId) return;
      const view = await client.getTerminalSession(sessionId);
      if (ticket !== loadRef.current) return;
      // 只有「绑定的就是本任务」且「取到的就是请求的那个会话」才展示。
      // 未绑定的会话与绑定到别的任务的会话都不属于这个任务：不展示、不读它的
      // 四类状态与阻塞，也不挂载终端面板（不会为一个不属于这里的终端开连接）。
      const bound = view.binding?.task_id;
      if (bound !== taskId || view.session_id !== sessionId) {
        setSession(null);
        setHistory([]);
        return;
      }
      const facts = await client.getFacts(sessionId);
      if (ticket !== loadRef.current) return;
      setSession(view);
      setHistory(facts.history);
    } catch (err) {
      if (ticket !== loadRef.current) return;
      setError(describe(err));
    }
  }, [client, sessionId, taskId]);

  useEffect(() => {
    void refresh();
    return () => {
      // 卸载或换任务时作废在途请求。
      loadRef.current += 1;
    };
  }, [refresh]);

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

  // 未绑定执行的会话没有 task_id 可比对：它仍然展示，但不属于任何任务的执行。
  const pendingBlocks = (session?.blocks ?? []).filter((b) => b.pending);
  const resolvedBlocks = (session?.blocks ?? []).filter((b) => !b.pending);

  return (
    <div className="detail">
      <div>
        <h2 className="task__title">{task.title}</h2>
        <p className="task__goal">{task.goal}</p>

        <section className="section" aria-label="验收项">
          <h3 className="section__title">验收项</h3>
          <ul className="items">
            {task.acceptance_items.map((item) => (
              <li className="items__row" key={item.item_id}>
                <span className={`tick tick--${item.required ? "ok" : "off"}`} aria-hidden="true" />
                <span className="items__text">{item.text}</span>
                <span className="items__method">{item.required ? "必需" : "可选"} · {methodLabel(item.verification_method)}</span>
              </li>
            ))}
          </ul>
        </section>

        {sessionId && session && session.binding?.task_id === taskId && (
          <TerminalPane
            client={client}
            sessionId={sessionId}
            displayName={session.display_name}
            control={session.control}
            automaticInput={false}
          />
        )}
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
                  <BlockRow key={block.block_id} block={block} sessionId={sessionId!} />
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

        {!sessionId && (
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

function formatTime(ms: number): string {
  const d = new Date(ms);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function describe(err: unknown): string {
  const failure = err as { error?: { message?: string; code?: string }; message?: string };
  if (failure?.error?.message) return `${failure.error.message}（${failure.error.code ?? ""}）`;
  if (failure?.message) return failure.message;
  return String(err);
}

// FactsView 在这里只为类型齐备而引用，避免未使用告警。
export type { FactsView };
