// 收件箱：待处理的阻塞，一条一行，右侧是能做的动作。
//
// 口径与后端一致：已读不解除阻塞（行仍在），解除后移出待处理，复发是新的
// 发生，因此会重新出现在这里并标出「第几次」。
//
// 解除阻塞不再走 window.prompt：点击后打开模态框，给出快捷原因芯片与原因
// 输入框（默认预填「已在终端里确认」），确认才调用 resolveBlock。

import { useCallback, useEffect, useState } from "react";

import type { InboxItem, LuWuClient } from "../../api/client";
import { FactsSummary } from "../facts/FactsSummary";
import { Alert, ModalDialog, TextInput } from "../ui/controls";
import { IconCheck, IconTerminal } from "../ui/icons";

export type InboxPageProps = {
  client: LuWuClient;
  /**
   * Locating a terminal opens the task its execution belongs to, with the
   * session in view. It is only offered when the session is bound: a session id
   * is not a task id, so an unbound terminal has no task to open.
   */
  onLocate?: (taskId: string, sessionId: string) => void;
  /** 待处理总数变化时通知外壳（侧边栏角标与读屏播报）。 */
  onPendingCount?: (count: number) => void;
};

const RESOLVE_CHIPS = ["已在终端里确认", "已补充权限", "人工处理完毕"] as const;
const DEFAULT_RESOLVE_REASON = RESOLVE_CHIPS[0];

export function InboxPage(props: InboxPageProps): JSX.Element {
  const { client, onPendingCount } = props;
  const [items, setItems] = useState<InboxItem[] | null>(null);
  // 按真实 task_id 过滤：只看某个任务的阻塞，或看全部未绑定任务之外的所有项。
  const [taskFilter, setTaskFilter] = useState<string>("");
  const [cursor, setCursor] = useState(0);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  // 正在解除的那一条：非空时打开解除阻塞模态框。
  const [resolving, setResolving] = useState<InboxItem | null>(null);
  const [reason, setReason] = useState<string>(DEFAULT_RESOLVE_REASON);

  const refresh = useCallback(async () => {
    try {
      const page = await client.inbox();
      setItems(page.items);
      setCursor(page.cursor);
      setError(null);
    } catch (err) {
      setError(describe(err));
    }
  }, [client]);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  // 待处理总数交给外壳：空列表是 0，还没读到时先不动。
  useEffect(() => {
    if (items !== null) onPendingCount?.(items.length);
  }, [items, onPendingCount]);

  // 业务事件有新增就刷新一次：只按服务端游标读增量，不猜。
  useEffect(() => {
    let stop = false;
    const timer = window.setInterval(() => {
      if (stop) return;
      void client
        .eventsAfter(cursor)
        .then((page) => {
          if (stop) return;
          if (page.cursor !== cursor) void refresh();
        })
        .catch(() => {
          /* 事件流暂时读不到时保持当前视图，下一次再试 */
        });
    }, 5000);
    return () => {
      stop = true;
      window.clearInterval(timer);
    };
  }, [client, cursor, refresh]);

  // 每个任务一行：task_id 来自终端绑定的执行，未绑定的会话没有任务可比对，
  // 因此它们只在「全部任务」里出现，也永远不会被当作某个任务的终端。
  const taskOptions = Array.from(
    new Set(
      (items ?? [])
        .map((item) => item.session.task_id)
        .filter((id): id is string => typeof id === "string" && id.length > 0),
    ),
  )
    .sort()
    .map((taskId) => ({ taskId }));
  const visible = (items ?? []).filter(
    (item) => !taskFilter || item.session.task_id === taskFilter,
  );

  const markRead = useCallback(
    async (item: InboxItem) => {
      setBusy(item.block.block_id);
      try {
        await client.markBlockRead(item.block.session_id, item.block.block_id);
        await refresh();
      } catch (err) {
        setError(describe(err));
      } finally {
        setBusy(null);
      }
    },
    [client, refresh],
  );

  // 打开解除阻塞面板：默认原因预填好，点一下「确认解除」就行，也能自行改。
  const openResolve = useCallback((item: InboxItem) => {
    setError(null);
    setReason(DEFAULT_RESOLVE_REASON);
    setResolving(item);
  }, []);

  const closeResolve = useCallback(() => {
    if (busy !== null) return;
    setResolving(null);
    setReason(DEFAULT_RESOLVE_REASON);
    setError(null);
  }, [busy]);

  const confirmResolve = useCallback(async () => {
    if (!resolving) return;
    const trimmed = reason.trim();
    if (!trimmed) return;
    const item = resolving;
    setBusy(item.block.block_id);
    setError(null);
    try {
      await client.resolveBlock(item.block.session_id, item.block.block_id, trimmed);
      setResolving(null);
      setReason(DEFAULT_RESOLVE_REASON);
      await refresh();
    } catch (err) {
      setError(describe(err));
    } finally {
      setBusy(null);
    }
  }, [client, reason, refresh, resolving]);

  const resolveBusy = resolving !== null && busy === resolving.block.block_id;

  return (
    <section aria-label="收件箱">
      <h2 className="page__title">待处理</h2>
      <p className="label page__hint">
        每一条都是某个终端里等待人处理的原因。看一眼会记成已读，但不会把它移走；只有确认它不再阻塞，才从这里消失。
      </p>

      {error && !resolving && (
        <p role="alert" className="ledger__detail ledger__error">
          {error}
        </p>
      )}

      {items === null && <p className="ledger__session">正在读取待处理……</p>}

      {items !== null && taskOptions.length > 0 && (
        <label className="ledger__filter">
          只看任务
          <select
            className="input input--sm"
            value={taskFilter}
            onChange={(event) => setTaskFilter(event.target.value)}
          >
            <option value="">全部任务</option>
            {taskOptions.map((option) => (
              <option key={option.taskId} value={option.taskId}>
                {option.taskId}
              </option>
            ))}
          </select>
        </label>
      )}

      {items !== null && visible.length === 0 && (
        <div className="empty">
          <strong>没有待处理的阻塞</strong>
          终端里没有等待人工的原因。阻塞解除后从这里移出，复发会作为新的发生重新提醒。
        </div>
      )}

      {items !== null && visible.length > 0 && (
        <ul className="ledger">
          {visible.map((item) => {
            const block = item.block;
            const read = block.state === "read";
            const rowBusy = busy === block.block_id;
            return (
              <li
                className={`ledger__row ${read ? "ledger__row--read" : "ledger__row--unread"}`}
                key={block.block_id}
              >
                <div>
                  <div className="ledger__headline">
                    <span
                      className={`tick tick--${read ? "pending" : "blocked"}`}
                      aria-hidden="true"
                    />
                    <span className="ledger__kind">{block.kind}</span>
                    <span className="ledger__session">{item.session.display_name}</span>
                    {block.occurrence_no > 1 && (
                      <span className="label mono">第 {block.occurrence_no} 次发生</span>
                    )}
                  </div>
                  {block.detail && <p className="ledger__detail">{block.detail}</p>}
                  <div className="ledger__meta">
                    <span className="mono">{formatTime(block.opened_at)}</span>
                    <span className={read ? "ledger__state ledger__state--read" : "ledger__state ledger__state--unread"}>
                      {read ? "已读，仍在待处理" : "未读"}
                    </span>
                    <FactsSummary facts={item.session.facts} />
                  </div>
                </div>
                <div className="ledger__actions">
                  <button
                    type="button"
                    className="button button--quiet"
                    onClick={() =>
                      item.session.task_id &&
                      props.onLocate?.(item.session.task_id, block.session_id)
                    }
                    disabled={!item.session.task_id}
                    title={
                      item.session.task_id
                        ? "打开该终端所属的任务"
                        : "该终端尚未绑定到执行，没有可跳转的任务"
                    }
                  >
                    <IconTerminal size={14} />
                    定位终端
                  </button>
                  <button
                    type="button"
                    className="button"
                    onClick={() => void markRead(item)}
                    disabled={rowBusy || read}
                  >
                    {read ? "已读" : "标记已读"}
                  </button>
                  <button
                    type="button"
                    className="button button--primary"
                    aria-haspopup="dialog"
                    onClick={() => openResolve(item)}
                    disabled={rowBusy}
                  >
                    <IconCheck size={14} />
                    解除阻塞
                  </button>
                </div>
              </li>
            );
          })}
        </ul>
      )}

      <ModalDialog
        open={resolving !== null}
        title="解除阻塞"
        subtitle={
          resolving
            ? `${resolving.block.kind} · ${resolving.session.display_name}`
            : undefined
        }
        onClose={closeResolve}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeResolve}
              disabled={resolveBusy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void confirmResolve()}
              disabled={resolveBusy || reason.trim() === ""}
            >
              确认解除
            </button>
          </>
        }
      >
        {resolving && (
          <>
            {resolving.block.detail && (
              <p className="modal__hint">{resolving.block.detail}</p>
            )}
            <p className="modal__hint">
              说明这件事为什么不阻塞了；解除后这条会从待处理移出，复发会作为新的发生重新提醒。
            </p>
            <div className="chip-row" role="group" aria-label="快捷原因">
              {RESOLVE_CHIPS.map((chip) => {
                const active = reason === chip;
                return (
                  <button
                    key={chip}
                    type="button"
                    className={`chip${active ? " chip--active" : ""}`}
                    aria-pressed={active}
                    onClick={() => setReason(chip)}
                  >
                    {chip}
                  </button>
                );
              })}
            </div>
            <label className="field">
              <span className="field__label">解除原因</span>
              <TextInput
                aria-label="解除阻塞原因"
                className="input--block"
                value={reason}
                placeholder="例如：已在终端里确认"
                onChange={(ev) => setReason(ev.target.value)}
              />
            </label>
            {error && <Alert message={error} />}
          </>
        )}
      </ModalDialog>
    </section>
  );
}

function formatTime(ms: number): string {
  const d = new Date(ms);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

function describe(err: unknown): string {
  const failure = err as { error?: { message?: string; code?: string }; message?: string };
  if (failure?.error?.message) return `${failure.error.message}（${failure.error.code ?? ""}）`;
  if (failure?.message) return failure.message;
  return String(err);
}
