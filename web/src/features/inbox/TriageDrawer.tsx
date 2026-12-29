// 现场终端快处面板：在收件箱右侧直接看这个阻塞所在的终端，就地解除。
//
// 零跳转是这里的全部意义：不管这个终端有没有绑定任务，都能在这里看到只读画面，
// 需要时点「接管输入」回复 Agent，再按一个快捷原因解除阻塞——解除成功后自动推进
// 到下一条待处理阻塞，连续处置不用来回点列表。
//
// 面板不自己做授权判断，也不重复实现解除：终端面板沿用 TerminalPane（只读默认、
// 接管才可写），解除动作交给上层 InboxPage 去调用 resolveBlock 与刷新列表。

import { useEffect, useState, type CSSProperties } from "react";

import type { InboxItem, LuWuClient } from "../../api/client";
import { TerminalPane } from "../../terminal/TerminalPane";
import { FactsBlock } from "../facts/FactsSummary";
import {
  Alert,
  EntityChip,
  Field,
  RESOLVE_REASON_CHIPS,
  TextInput,
  type InfoContent,
} from "../ui/controls";
import { IconArrowRight, IconCheck, IconX } from "../ui/icons";

const DEFAULT_TRIAGE_REASON: string = RESOLVE_REASON_CHIPS[0];

const TRIAGE_REASON_INFO: InfoContent = {
  summary:
    "已读不会把阻塞移出待处理；只有确认它不再阻塞才在这里解除。解除会关闭本次发生，复发会记为新一次。",
  examples: [{ value: "已在终端里确认" }],
};

const SHORTCUT_HINT_STYLE: CSSProperties = { margin: 0, lineHeight: 1.6 };
const KBD_STYLE: CSSProperties = {
  display: "inline-block",
  padding: "0 4px",
  border: "1px solid var(--border-subtle)",
  borderRadius: "3px",
  background: "var(--surface-muted)",
  color: "var(--text-secondary)",
  fontFamily: "var(--mono)",
  fontSize: "11px",
  lineHeight: "1.5",
};

// 与 InboxPage 相同的避让守卫：可写终端、输入控件、信息浮层与打开的模态层里，
// 快处快捷键一律不拦截。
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

export type TriageDrawerProps = {
  client: LuWuClient;
  /** 当前正在快处的那一条阻塞。 */
  item: InboxItem;
  /** 绑定的任务标题：读到了就显示，读不到退回只显示任务 ID。 */
  taskTitle?: string | null;
  busy?: boolean;
  error?: string | null;
  onClose: () => void;
  onMarkRead: () => void;
  /** 确认解除：由上层调用 resolveBlock、刷新列表并推进到下一条。 */
  onResolve: (reason: string) => void | Promise<void>;
  /** 只有绑定了真实 task_id 时才会被调用：绝不拿 session_id 当 task_id。 */
  onLocate?: (taskId: string, sessionId: string) => void;
};

export function TriageDrawer(props: TriageDrawerProps): JSX.Element {
  const { client, item, busy, error, onResolve } = props;
  const block = item.block;
  const session = item.session;
  const read = block.state === "read";
  const [reason, setReason] = useState<string>(DEFAULT_TRIAGE_REASON);

  // 换到另一条阻塞时回到默认原因：上一条填过的原因不会带给下一条。
  useEffect(() => {
    setReason(DEFAULT_TRIAGE_REASON);
  }, [block.block_id]);

  const trimmed = reason.trim();
  const isBusy = Boolean(busy);

  // 快处展开期间的键盘流：1/2/3 切换快捷原因（输入框内不抢键）；
  // ⌘Enter / Ctrl+Enter 立即确认解除并推进下一条，输入框内同样生效，
  // 但可写终端与打开的模态层里绝不拦截。
  useEffect(() => {
    if (typeof window === "undefined") return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.isComposing) return;
      const target = elementOf(event.target);
      const active = elementOf(document.activeElement);
      if (isWritableTerminal(target) || isWritableTerminal(active)) return;
      if (document.querySelector('[role="dialog"][aria-modal="true"]')) return;
      const withModifier = event.metaKey || event.ctrlKey;
      if (event.key === "Enter") {
        if (!withModifier || event.altKey) return;
        event.preventDefault();
        if (trimmed === "" || isBusy) return;
        void onResolve(trimmed);
        return;
      }
      if (event.key !== "1" && event.key !== "2" && event.key !== "3") return;
      if (withModifier || event.altKey) return;
      if (isEditableElement(target) || isEditableElement(active)) return;
      if (
        insideClosest(target, ".info-tip__popover") ||
        insideClosest(active, ".info-tip__popover")
      ) {
        return;
      }
      const chip = RESOLVE_REASON_CHIPS[Number(event.key) - 1];
      if (!chip) return;
      event.preventDefault();
      setReason(chip);
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [trimmed, isBusy, onResolve]);

  return (
    <aside className="triage-panel" aria-label="现场终端快处">
      <header className="triage-panel__head">
        <span className={`tick tick--${read ? "pending" : "blocked"}`} aria-hidden="true" />
        <span className="ledger__kind">{block.kind}</span>
        <span className="ledger__session">{session.display_name}</span>
        {block.occurrence_no > 1 && (
          <span className="label mono">第 {block.occurrence_no} 次发生</span>
        )}
        <span
          className={
            read
              ? "ledger__state ledger__state--read"
              : "ledger__state ledger__state--unread"
          }
        >
          {read ? "已读，仍在待处理" : "未读"}
        </span>
        <EntityChip kind="session" id={block.session_id} name={session.display_name} copyable />
        {session.task_id ? (
          <>
            <EntityChip kind="task" id={session.task_id} name={props.taskTitle ?? undefined} copyable />
            <button
              type="button"
              className="button button--quiet"
              onClick={() => props.onLocate?.(session.task_id as string, block.session_id)}
            >
              <IconArrowRight size={14} />
              打开任务详情
            </button>
          </>
        ) : (
          <span className="badge">未绑定任务（仍可就地查看终端）</span>
        )}
        <button
          type="button"
          className="icon-button"
          aria-label="关闭快处面板"
          title="关闭快处面板"
          onClick={props.onClose}
        >
          <IconX size={16} />
        </button>
      </header>

      <div className="triage-panel__body">
        {block.detail && <p className="ledger__detail">{block.detail}</p>}
        <FactsBlock facts={session.facts} />
        <TerminalPane
          key={block.session_id}
          client={client}
          sessionId={block.session_id}
          displayName={session.display_name}
          control={session.control}
        />
      </div>

      <footer className="triage-panel__resolve">
        <div className="chip-row" role="group" aria-label="快捷原因">
          {RESOLVE_REASON_CHIPS.map((chip) => {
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
        <Field label="快处解除原因" info={TRIAGE_REASON_INFO}>
          <TextInput
            aria-label="快处解除原因"
            className="input--block"
            value={reason}
            placeholder="例如：已在终端里确认"
            onChange={(event) => setReason(event.target.value)}
          />
        </Field>
        <Alert message={error} />
        <div className="chip-row">
          {!read && (
            <button type="button" className="button" onClick={props.onMarkRead} disabled={isBusy}>
              标记已读
            </button>
          )}
          <button
            type="button"
            className="button button--primary"
            aria-label="快处确认解除"
            onClick={() => {
              if (trimmed === "" || isBusy) return;
              void props.onResolve(trimmed);
            }}
            disabled={isBusy || trimmed === ""}
          >
            <IconCheck size={14} />
            确认解除并下一条
          </button>
        </div>
        <p className="label triage-panel__shortcuts" style={SHORTCUT_HINT_STYLE}>
          快捷键：<kbd style={KBD_STYLE}>j</kbd>/<kbd style={KBD_STYLE}>k</kbd> 切换 · <kbd style={KBD_STYLE}>1</kbd>-<kbd style={KBD_STYLE}>3</kbd> 快捷原因 · <kbd style={KBD_STYLE}>m</kbd> 标记已读 · <kbd style={KBD_STYLE}>⌘Enter</kbd> 解除并下一条
        </p>
      </footer>
    </aside>
  );
}
