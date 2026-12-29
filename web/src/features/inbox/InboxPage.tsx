// 收件箱：待处理的阻塞，一条一行，右侧是能做的动作。
//
// 口径与后端一致：已读不解除阻塞（行仍在），解除后移出待处理，复发是新的
// 发生，因此会重新出现在这里并标出「第几次」。
//
// 解除阻塞不再走 window.prompt：点击后打开模态框，给出快捷原因芯片与原因
// 输入框（默认预填「已在终端里确认」），确认才调用 resolveBlock。模态框复用
// controls.tsx 的 BlockResolveDialog，与速览面板共用同一套交互。
//
// 整行可点：点一行（或行内「就地处理」）在右侧展开现场终端快处面板，不跳页面，
// 未绑定任务的终端一样能看只读画面并接管输入。快处栏解除成功后自动推进到下一条
// 待处理阻塞，连续解阻不用回到列表。

import { useCallback, useEffect, useId, useRef, useState } from "react";

import type { InboxItem, LuWuClient } from "../../api/client";
import { useBusinessEvents } from "../events/eventBus";
import { FactsSummary } from "../facts/FactsSummary";
import {
  BlockResolveDialog,
  InfoTip,
  describeError,
  handleSelectableRowClick,
  handleSelectableRowKeyDown,
  pushToast,
  type InfoContent,
} from "../ui/controls";
import { IconCheck, IconEye, IconTerminal } from "../ui/icons";
import { TriageDrawer } from "./TriageDrawer";

const TASK_FILTER_INFO: InfoContent = {
  summary: "按任务筛选待处理的阻塞；选「全部任务」时也包含未绑定任务的终端。",
};

// 全键盘心流的避让守卫：事件目标或当前焦点在可写终端、输入控件、信息浮层或
// 打开的模态层里时，本页的单键热键一律不触发。
function elementOf(target: EventTarget | null): Element | null {
  return typeof Element !== "undefined" && target instanceof Element ? target : null;
}

function insideClosest(el: Element | null, selector: string): boolean {
  return Boolean(el && typeof el.closest === "function" && el.closest(selector));
}

function isWritableTerminal(el: Element | null): boolean {
  return insideClosest(el, ".terminal--writable");
}

function isEditableElement(el: Element | null): boolean {
  if (!el) return false;
  const tag = el.tagName;
  if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return true;
  if ((el as HTMLElement).isContentEditable) return true;
  return insideClosest(el, '[contenteditable="true"]');
}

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
  /** 阻塞被解除 / 状态变化后通知外壳刷新待处理计数。 */
  onBlocksChanged?: () => void;
};

export function InboxPage(props: InboxPageProps): JSX.Element {
  const { client, onPendingCount, onBlocksChanged } = props;
  const filterId = `inbox-task-filter-${useId().replace(/:/g, "")}`;
  const [items, setItems] = useState<InboxItem[] | null>(null);
  // 按真实 task_id 过滤：只看某个任务的阻塞，或看全部未绑定任务之外的所有项。
  const [taskFilter, setTaskFilter] = useState<string>("");
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  // 正在解除的那一条：非空时打开解除阻塞模态框。
  const [resolving, setResolving] = useState<InboxItem | null>(null);
  // 右侧快处面板正在处理的那条阻塞；初始为 null，不自动展开，页面初始 DOM 保持原样。
  const [triageBlockId, setTriageBlockId] = useState<string | null>(null);
  // j/k 选中后的读屏播报文本（只在有播报时挂 role=status，避免空状态区占位）。
  const [announce, setAnnounce] = useState("");
  // 任务标题缓存：只用于把下拉选项写得更可读，读不到就退回只显示任务 ID。
  const [taskTitles, setTaskTitles] = useState<Record<string, string>>({});
  const requestedTaskIds = useRef<Set<string>>(new Set());

  const refresh = useCallback(async (): Promise<InboxItem[] | null> => {
    try {
      const page = await client.inbox();
      setItems(page.items);
      setError(null);
      return page.items;
    } catch (err) {
      setError(describeError(err));
      return null;
    }
  }, [client]);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  // 待处理总数交给外壳：空列表是 0，还没读到时先不动。
  useEffect(() => {
    if (items !== null) onPendingCount?.(items.length);
  }, [items, onPendingCount]);

  // 阻塞 / 终端有业务事件就重读一次列表：只走 EventBus 这一条事件通道（不再自带
  // 5 秒 eventsAfter 轮询）。没有 Provider 时订阅是安全的空操作，仍只加载一次。
  useBusinessEvents(() => {
    void refresh();
  }, ["block.", "terminal."]);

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

  // 下拉选项的可读增强：真实 taskId 不变，只把任务标题补进文案里。后台静默读取，
  // 读不到（没有 getTask、被拒、断网）就只显示任务 ID，不打扰当前视图。
  const taskIdsKey = taskOptions.map((option) => option.taskId).join("\u0000");
  useEffect(() => {
    const getTask = client.getTask;
    if (typeof getTask !== "function") return;
    const ids = taskIdsKey ? taskIdsKey.split("\u0000") : [];
    for (const id of ids) {
      if (requestedTaskIds.current.has(id)) continue;
      requestedTaskIds.current.add(id);
      void Promise.resolve()
        .then(() => getTask.call(client, id))
        .then((task) => {
          const title = typeof task?.title === "string" ? task.title.trim() : "";
          if (!title) return;
          setTaskTitles((prev) => (prev[id] === title ? prev : { ...prev, [id]: title }));
        })
        .catch(() => {
          /* 读不到标题就退回只显示任务 ID */
        });
    }
  }, [client, taskIdsKey]);

  // 快处面板当前要处理的那一条：必须是「当前可见列表」里的一条，被过滤掉、
  // 已解除或已消失时自动当没有选中，面板收起。
  const triageItem =
    triageBlockId === null
      ? null
      : visible.find((item) => item.block.block_id === triageBlockId) ?? null;

  useEffect(() => {
    if (triageBlockId === null || items === null) return;
    if (!visible.some((item) => item.block.block_id === triageBlockId)) {
      setTriageBlockId(null);
    }
  }, [items, triageBlockId, visible]);

  // 选中某一条：打开它的快处面板（键盘 Enter/Space 走这里，已经选中也保持打开）。
  const selectTriage = useCallback((blockId: string) => {
    setError(null);
    setTriageBlockId(blockId);
  }, []);

  // 把 DOM 焦点移到某条阻塞行：j/k 选中后焦点跟着走（读屏与键盘用户都知道选的是哪条）。
  const focusRow = useCallback((blockId: string) => {
    if (typeof document === "undefined") return;
    const rows = document.querySelectorAll<HTMLElement>(".ledger__row[data-block-id]");
    for (const row of Array.from(rows)) {
      if (row.getAttribute("data-block-id") === blockId && typeof row.focus === "function") {
        row.focus();
        return;
      }
    }
  }, []);

  // 点行或「就地处理」：同一条再点一次收起，别的行就切过去。
  const toggleOrSelectTriage = useCallback((blockId: string) => {
    setError(null);
    setTriageBlockId((prev) => (prev === blockId ? null : blockId));
  }, []);

  const closeTriage = useCallback(() => {
    setError(null);
    setTriageBlockId(null);
  }, []);

  const markRead = useCallback(
    async (item: InboxItem) => {
      setBusy(item.block.block_id);
      try {
        await client.markBlockRead(item.block.session_id, item.block.block_id);
        await refresh();
        onBlocksChanged?.();
      } catch (err) {
        setError(describeError(err));
      } finally {
        setBusy(null);
      }
    },
    [client, onBlocksChanged, refresh],
  );

  // 打开解除阻塞面板：默认原因由 BlockResolveDialog 预填好，点一下「确认解除」就行。
  const openResolve = useCallback((item: InboxItem) => {
    setError(null);
    setResolving(item);
  }, []);

  const closeResolve = useCallback(() => {
    if (busy !== null) return;
    setResolving(null);
    setError(null);
  }, [busy]);

  const confirmResolve = useCallback(
    async (reason: string) => {
      if (!resolving) return;
      const trimmed = reason.trim();
      if (!trimmed) return;
      const item = resolving;
      setBusy(item.block.block_id);
      setError(null);
      try {
        await client.resolveBlock(item.block.session_id, item.block.block_id, trimmed);
        setResolving(null);
        await refresh();
        onBlocksChanged?.();
      } catch (err) {
        setError(describeError(err));
      } finally {
        setBusy(null);
      }
    },
    [client, onBlocksChanged, refresh, resolving],
  );

  const resolveBusy = resolving !== null && busy === resolving.block.block_id;
  const triageBusy = triageItem !== null && busy === triageItem.block.block_id;

  // 快处栏解除：解除前先记下当前下标与下一条候选（下一条优先，没有就上一条），
  // 解除并刷新后自动推进到它；列表已空就收起面板回到空态。
  const confirmTriageResolve = useCallback(
    async (reason: string) => {
      if (!triageItem) return;
      const trimmed = reason.trim();
      if (!trimmed) return;
      const target = triageItem.block;
      const idx = visible.findIndex((item) => item.block.block_id === target.block_id);
      const nextCandidateId =
        (idx >= 0 ? visible[idx + 1]?.block.block_id : undefined) ??
        (idx >= 0 ? visible[idx - 1]?.block.block_id : undefined) ??
        null;
      setBusy(target.block_id);
      setError(null);
      try {
        await client.resolveBlock(target.session_id, target.block_id, trimmed);
        const remaining = await refresh();
        onBlocksChanged?.();
        // 刷新后只剩候选还在列表里才推进过去；列表已空（或候选也被别人处理了）就收起。
        let next: string | null = null;
        if (nextCandidateId) {
          if (remaining === null) next = nextCandidateId; // 刷新失败：先推进过去，下一次轮询再校正
          else if (remaining.some((item) => item.block.block_id === nextCandidateId)) next = nextCandidateId;
        }
        setTriageBlockId(next);
      } catch (err) {
        setError(describeError(err));
      } finally {
        setBusy(null);
      }
    },
    [client, onBlocksChanged, refresh, triageItem, visible],
  );

  // 高频值班键盘流：j/k 在可见待处理阻塞间切换并展开快处面板，m 标记已读。
  // 用 ref 读取最新列表与状态，监听器只挂一次；可写终端、输入控件、信息浮层、
  // 打开的模态层里一律不拦截。1/2/3 与 ⌘Enter 由展开的 TriageDrawer 负责。
  const keyboardRef = useRef({
    visible,
    triageBlockId,
    triageItem,
    busy,
    selectTriage,
    focusRow,
    markRead,
  });
  keyboardRef.current = {
    visible,
    triageBlockId,
    triageItem,
    busy,
    selectTriage,
    focusRow,
    markRead,
  };

  useEffect(() => {
    if (typeof window === "undefined") return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.isComposing) return;
      if (event.key !== "j" && event.key !== "k" && event.key !== "m") return;
      if (event.metaKey || event.ctrlKey || event.altKey) return;
      const target = elementOf(event.target);
      const active = elementOf(document.activeElement);
      if (isWritableTerminal(target) || isWritableTerminal(active)) return;
      if (document.querySelector('[role="dialog"][aria-modal="true"]')) return;
      if (isEditableElement(target) || isEditableElement(active)) return;
      if (
        insideClosest(target, ".info-tip__popover") ||
        insideClosest(active, ".info-tip__popover")
      ) {
        return;
      }
      const state = keyboardRef.current;
      if (state.visible.length === 0) return;

      if (event.key === "j" || event.key === "k") {
        const currentIndex =
          state.triageBlockId === null
            ? -1
            : state.visible.findIndex((item) => item.block.block_id === state.triageBlockId);
        let nextIndex: number;
        if (currentIndex < 0) nextIndex = 0;
        else if (event.key === "j") nextIndex = Math.min(currentIndex + 1, state.visible.length - 1);
        else nextIndex = Math.max(currentIndex - 1, 0);
        const nextItem = state.visible[nextIndex];
        if (!nextItem) return;
        event.preventDefault();
        state.selectTriage(nextItem.block.block_id);
        // 焦点跟到新选中的那一行，并播报「已选中第 N 条」。
        state.focusRow(nextItem.block.block_id);
        setAnnounce(
          `已选中第 ${nextIndex + 1} 条：${nextItem.block.kind} · ${nextItem.session.display_name}`,
        );
        return;
      }

      // m：快处面板已展开时作用于当前选中的阻塞；否则作用于焦点所在的那一行。
      let targetItem: InboxItem | null = state.triageItem;
      if (!targetItem) {
        const row =
          (active && typeof active.closest === "function" ? active.closest(".ledger__row") : null) ??
          (target && typeof target.closest === "function" ? target.closest(".ledger__row") : null);
        const blockId = row instanceof Element ? row.getAttribute("data-block-id") : null;
        if (blockId) {
          targetItem = state.visible.find((item) => item.block.block_id === blockId) ?? null;
        }
      }
      if (!targetItem) {
        // 没有选中项：别静默吞掉这次按键，明说先选中一条阻塞。
        pushToast({ kind: "info", text: "先选中一条阻塞再按 m" });
        return;
      }
      if (targetItem.block.state === "read") return;
      if (state.busy !== null) return;
      event.preventDefault();
      void state.markRead(targetItem);
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, []);

  return (
    <section aria-label="收件箱">
      <h2 className="page__title">待处理</h2>
      <p className="label page__hint">
        每一条都是某个终端里等待人处理的原因。看一眼会记成已读，但不会把它移走；只有确认它不再阻塞，才从这里消失。
      </p>

      {announce && (
        <p className="sr-only" role="status">
          {announce}
        </p>
      )}

      {error && !resolving && triageItem === null && (
        <p role="alert" className="ledger__detail ledger__error">
          {error}
        </p>
      )}

      {items === null && <p className="ledger__session loading-line">正在读取待处理……</p>}

      {items !== null && taskOptions.length > 0 && (
        <div className="ledger__filter">
          <span className="field__head">
            <label htmlFor={filterId}>只看任务</label>
            <InfoTip label="只看任务" info={TASK_FILTER_INFO} />
          </span>
          <select
            id={filterId}
            className="input input--sm"
            value={taskFilter}
            onChange={(event) => setTaskFilter(event.target.value)}
          >
            <option value="">全部任务</option>
            {taskOptions.map((option) => {
              const title = taskTitles[option.taskId];
              return (
                <option key={option.taskId} value={option.taskId}>
                  {title ? `${title} · ${option.taskId}` : option.taskId}
                </option>
              );
            })}
          </select>
        </div>
      )}

      {items !== null && visible.length === 0 && (
        <div className="empty">
          <strong>没有待处理的阻塞</strong>
          终端里没有等待人工的原因。阻塞解除后从这里移出，复发会作为新的发生重新提醒。
        </div>
      )}

      {items !== null && visible.length > 0 && (
        <div className={triageItem ? "triage-layout" : undefined}>
          <ul className="ledger">
            {visible.map((item) => {
              const block = item.block;
              const read = block.state === "read";
              const rowBusy = busy === block.block_id;
              const selected = triageBlockId === block.block_id;
              return (
                <li
                  className={`ledger__row ${read ? "ledger__row--read" : "ledger__row--unread"} row--selectable${
                    selected ? " row--selected" : ""
                  }`}
                  key={block.block_id}
                  tabIndex={0}
                  data-selectable-row="true"
                  data-block-id={block.block_id}
                  onClick={(event) =>
                    handleSelectableRowClick(event, () => toggleOrSelectTriage(block.block_id))
                  }
                  onKeyDown={(event) =>
                    handleSelectableRowKeyDown(event, () => selectTriage(block.block_id))
                  }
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
                      aria-pressed={selected}
                      onClick={() => toggleOrSelectTriage(block.block_id)}
                    >
                      <IconEye size={14} />
                      就地处理
                    </button>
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
          {triageItem && (
            <TriageDrawer
              client={client}
              item={triageItem}
              taskTitle={triageItem.session.task_id ? taskTitles[triageItem.session.task_id] : undefined}
              busy={triageBusy}
              error={error}
              onClose={closeTriage}
              onMarkRead={() => void markRead(triageItem)}
              onResolve={confirmTriageResolve}
              onLocate={props.onLocate}
            />
          )}
        </div>
      )}

      <BlockResolveDialog
        open={resolving !== null}
        subtitle={
          resolving
            ? `${resolving.block.kind} · ${resolving.session.display_name}`
            : undefined
        }
        detail={resolving?.block.detail}
        busy={resolveBusy}
        error={resolving ? error : null}
        onClose={closeResolve}
        onConfirm={confirmResolve}
      />
    </section>
  );
}

function formatTime(ms: number): string {
  const d = new Date(ms);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}
