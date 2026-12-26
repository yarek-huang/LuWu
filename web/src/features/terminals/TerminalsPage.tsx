// 终端会话总览：把所有活跃或未绑定的终端列在一张主从表里。
//
// 左列是会话清单（名称、会话号、待处理阻塞数、四类状态）；右列选中后挂
// TerminalPane 只读查看，或跳到该终端绑定的任务。未绑定的会话没有可跳转
// 的任务——会话号不是任务号，不拿它去猜。
//
// 服务端未提供 /terminal-sessions（或替身客户端没实现）时降级为空列表，
// 不报错也不卡住。

import { useCallback, useEffect, useState } from "react";

import type { LuWuClient, TerminalSessionView } from "../../api/client";
import { FactsBlock, FactsSummary } from "../facts/FactsSummary";
import { TerminalPane } from "../../terminal/TerminalPane";
import { Alert, describeError } from "../ui/controls";
import { IconArrowRight, IconRefresh, IconTerminal } from "../ui/icons";

export type TerminalsPageProps = {
  client: LuWuClient;
  /** 打开该终端绑定的任务（带 sessionId 定位到对应终端）。 */
  onOpenTask?: (taskId: string, sessionId: string) => void;
};

export function TerminalsPage(props: TerminalsPageProps): JSX.Element {
  const { client, onOpenTask } = props;
  const [sessions, setSessions] = useState<TerminalSessionView[] | null>(null);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  const refresh = useCallback(async () => {
    try {
      const list = (await client.listTerminalSessions?.()) ?? [];
      setSessions(list);
      setError(null);
    } catch (err) {
      setSessions([]);
      setError(describeError(err));
    }
  }, [client]);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  const selected = (sessions ?? []).find((s) => s.session_id === selectedId) ?? null;

  return (
    <section aria-label="终端会话总览">
      <div className="page__head">
        <div>
          <h2 className="page__title">终端</h2>
          <p className="label page__hint">
            本机登记的全部终端会话。默认只读：先看画面，需要输入时再接管；看某个终端所属的任务请用「打开任务」。
          </p>
        </div>
        <button type="button" className="button button--sm" onClick={() => void refresh()}>
          <IconRefresh size={14} />
          刷新会话
        </button>
      </div>

      {error && <Alert message={error} />}

      {sessions === null && <p className="label">正在读取终端会话……</p>}

      {sessions !== null && sessions.length === 0 && (
        <div className="empty">
          <strong>还没有终端会话</strong>
          任务派发到执行节点并启动终端后，会话会出现在这里。
        </div>
      )}

      {sessions !== null && sessions.length > 0 && (
        <div className="master-detail">
          <ul className="rows master-detail__list" aria-label="终端会话">
            {sessions.map((session) => {
              const boundTask = session.binding?.task_id;
              const active = session.session_id === selectedId;
              return (
                <li className="row row--stack master-detail__item" key={session.session_id}>
                  <div>
                    <div className="row__headline">
                      <span className="row__title">{session.display_name}</span>
                      {session.pending_blocks > 0 && (
                        <span className="badge badge--warning">待处理 {session.pending_blocks}</span>
                      )}
                      {!session.node_trusted && <span className="badge badge--danger">节点未确认</span>}
                    </div>
                    <p className="label mono row__id">{session.session_id}</p>
                    <div className="terminal-meta">
                      {session.node_label && <span className="label">{session.node_label}</span>}
                      <FactsSummary facts={session.facts} />
                    </div>
                  </div>
                  <div className="row__actions">
                    <button
                      type="button"
                      className="button button--sm"
                      aria-pressed={active}
                      onClick={() => setSelectedId(session.session_id)}
                    >
                      <IconTerminal size={14} />
                      查看终端
                    </button>
                    {boundTask && (
                      <button
                        type="button"
                        className="button button--sm button--primary"
                        disabled={!onOpenTask}
                        onClick={() => onOpenTask?.(boundTask, session.session_id)}
                      >
                        打开任务
                        <IconArrowRight size={14} />
                      </button>
                    )}
                  </div>
                </li>
              );
            })}
          </ul>

          <div className="master-detail__detail">
            {selected ? (
              <>
                <div className="panel__head">
                  <h3 className="section__title">{selected.display_name}</h3>
                  <p className="label mono">{selected.session_id}</p>
                </div>
                <FactsBlock facts={selected.facts} />
                <div className="detail__terminal">
                  <TerminalPane
                    client={client}
                    sessionId={selected.session_id}
                    displayName={selected.display_name}
                    control={selected.control}
                  />
                </div>
              </>
            ) : (
              <div className="empty">
                <strong>选一个终端查看</strong>
                从左侧选择终端会话，查看只读画面与四类状态。
              </div>
            )}
          </div>
        </div>
      )}
    </section>
  );
}
