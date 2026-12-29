// 全局 `?` 快捷键速查：把外壳、主从列表、收件箱快处与终端安全边界四组快捷键
// 一次讲清。只读说明，不含任何可执行动作；零 Emoji，按键用 <kbd> 标出。
// 复用 controls.tsx 的 ModalDialog（模态栈 + Escape 关闭 + 焦点还给打开前的元素）。

import { Fragment, type CSSProperties } from "react";

import { ModalDialog } from "../ui/controls";

type ShortcutRow = { keys: string[]; label: string };

type ShortcutGroup = {
  title: string;
  rows: ShortcutRow[];
  /** note 是这一组的整段说明（终端安全边界用）。 */
  note?: string;
};

const SHORTCUT_GROUPS: ShortcutGroup[] = [
  {
    title: "全局外壳",
    rows: [
      { keys: ["⌘K", "Ctrl+K"], label: "打开命令面板" },
      { keys: ["⌘B", "Ctrl+B"], label: "折叠或展开侧边栏" },
      { keys: ["?"], label: "打开键盘快捷键速查" },
      { keys: ["Esc"], label: "关闭当前最上层浮层或弹窗" },
    ],
  },
  {
    title: "主从列表",
    rows: [
      { keys: ["↑", "↓"], label: "切换行并跟随详情" },
      { keys: ["Enter", "Space"], label: "选中当前行" },
    ],
  },
  {
    title: "收件箱与快处",
    rows: [
      { keys: ["j", "k"], label: "上下切换阻塞并展开快处" },
      { keys: ["1", "2", "3"], label: "选择快捷解除原因" },
      { keys: ["m"], label: "标记已读" },
      { keys: ["⌘Enter", "Ctrl+Enter"], label: "确认解除并自动推进下一条" },
    ],
  },
  {
    title: "终端安全边界",
    rows: [],
    note: "可写终端（已接管输入）内的一切按键（含 Esc、?、Ctrl+K）100% 归终端程序所有，界面绝不拦截。",
  },
];

const KBD_STYLE: CSSProperties = {
  display: "inline-block",
  padding: "1px 5px",
  border: "1px solid var(--border-subtle)",
  borderRadius: 3,
  background: "var(--surface-muted)",
  color: "var(--text-primary)",
  fontFamily: "var(--mono)",
  fontSize: 11.5,
  lineHeight: 1.5,
};

const KEY_CELL_STYLE: CSSProperties = {
  display: "inline-flex",
  alignItems: "center",
  flexWrap: "wrap",
  gap: 4,
  flex: "none",
  minWidth: 136,
};

const ROW_STYLE: CSSProperties = {
  display: "flex",
  alignItems: "baseline",
  gap: 10,
  fontSize: 13,
  lineHeight: 1.5,
};

const GROUP_STYLE: CSSProperties = { marginTop: 14 };

const GROUP_TITLE_STYLE: CSSProperties = { margin: "0 0 6px", fontSize: 13 };

const LIST_STYLE: CSSProperties = {
  listStyle: "none",
  margin: 0,
  padding: 0,
  display: "grid",
  gap: 6,
};

export function ShortcutHelpDialog(props: { open: boolean; onClose: () => void }): JSX.Element {
  return (
    <ModalDialog
      open={props.open}
      title="键盘快捷键速查"
      subtitle="按键在全局生效；焦点位于输入控件、可写终端或已打开的模态层时不拦截。"
      onClose={props.onClose}
      footer={
        <button type="button" className="button button--quiet" onClick={props.onClose}>
          关闭
        </button>
      }
    >
      {SHORTCUT_GROUPS.map((group) => (
        <section key={group.title} style={GROUP_STYLE} aria-label={group.title}>
          <h3 className="section__title" style={GROUP_TITLE_STYLE}>
            {group.title}
          </h3>
          {group.rows.length > 0 && (
            <ul style={LIST_STYLE}>
              {group.rows.map((row) => (
                <li key={row.label} style={ROW_STYLE}>
                  <span style={KEY_CELL_STYLE}>
                    {row.keys.map((key, index) => (
                      <Fragment key={key}>
                        {index > 0 && (
                          <span aria-hidden="true" style={{ color: "var(--text-muted)" }}>
                            /
                          </span>
                        )}
                        <kbd style={KBD_STYLE}>{key}</kbd>
                      </Fragment>
                    ))}
                  </span>
                  <span>{row.label}</span>
                </li>
              ))}
            </ul>
          )}
          {group.note && (
            <p className="modal__hint" style={{ maxWidth: "none" }}>
              {group.note}
            </p>
          )}
        </section>
      ))}
    </ModalDialog>
  );
}
