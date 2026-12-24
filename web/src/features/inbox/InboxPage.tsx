// 收件箱：待处理的阻塞，一条一行，右侧是能做的动作。
//
// 口径与后端一致：已读不解除阻塞（行仍在），解除后移出待处理，复发是新的
// 发生，因此会重新出现在这里并标出「第几次」。

import { useCallback, useEffect, useState } from "react";

import type { InboxItem, LuWuClient } from "../../api/client";
import { FactsSummary } from "../facts/FactsSummary";

export type InboxPageProps = {
  client: LuWuClient;
  onLocate?: (sessionId: string) => void;
};

export function InboxPage(props: InboxPageProps): JSX.Element {
  const { client } = props;
  const [items, setItems] = useState<InboxItem[] | null>(null);
  const [cursor, setCursor] = useState(0);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);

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

  const resolve = useCallback(
    async (item: InboxItem) => {
      const reason = window.prompt("说明这件事为什么不阻塞了：", "已在终端里确认");
      if (!reason) return;
      setBusy(item.block.block_id);
      try {
        await client.resolveBlock(item.block.session_id, item.block.block_id, reason);
        await refresh();
      } catch (err) {
        setError(describe(err));
      } finally {
        setBusy(null);
      }
    },
    [client, refresh],
  );

  return (
    <section aria-label="收件箱">
      <h2 className="masthead__title" style={{ fontSize: 20, marginBottom: 6 }}>
        待处理
      </h2>
      <p className="label" style={{ marginTop: 0, marginBottom: 18, maxWidth: "60ch" }}>
        每一条都是某个终端里等待人处理的原因。看一眼会记成已读，但不会把它移走；只有确认它不再阻塞，才从这里消失。
      </p>

      {error && (
        <p role="alert" className="ledger__detail" style={{ color: "var(--brick)" }}>
          {error}
        </p>
      )}

      {items === null && <p className="ledger__session">正在读取待处理……</p>}

      {items !== null && items.length === 0 && (
        <div className="empty">
          <strong>没有待处理的阻塞</strong>
          终端里没有等待人工的原因。阻塞解除后从这里移出，复发会作为新的发生重新提醒。
        </div>
      )}

      {items !== null && items.length > 0 && (
        <ul className="ledger">
          {items.map((item) => {
            const block = item.block;
            const read = block.state === "read";
            return (
              <li className="ledger__row" key={block.block_id}>
                <div>
                  <div className="ledger__headline">
                    <span className={`tick tick--${read ? "pending" : "blocked"}`} aria-hidden="true" />
                    <span className="ledger__kind">{block.kind}</span>
                    <span className="ledger__session">{item.session.display_name}</span>
                    {block.occurrence_no > 1 && (
                      <span className="label mono">第 {block.occurrence_no} 次发生</span>
                    )}
                  </div>
                  {block.detail && <p className="ledger__detail">{block.detail}</p>}
                  <div className="ledger__meta">
                    <span className="mono">{formatTime(block.opened_at)}</span>
                    <span>{read ? "已读，仍在待处理" : "未读"}</span>
                    <FactsSummary facts={item.session.facts} />
                  </div>
                </div>
                <div className="ledger__actions">
                  <button
                    type="button"
                    className="button button--quiet"
                    onClick={() => props.onLocate?.(block.session_id)}
                  >
                    定位终端
                  </button>
                  <button
                    type="button"
                    className="button"
                    onClick={() => void markRead(item)}
                    disabled={busy === block.block_id || read}
                  >
                    {read ? "已读" : "标记已读"}
                  </button>
                  <button
                    type="button"
                    className="button button--primary"
                    onClick={() => void resolve(item)}
                    disabled={busy === block.block_id}
                  >
                    解除阻塞
                  </button>
                </div>
              </li>
            );
          })}
        </ul>
      )}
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
