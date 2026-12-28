// 管理页面共用的小件：表单字段、错误提示、键值对、一次性动作的忙/错状态，
// 以及全局共用的模态框 / 抽屉 / 确认框 / 分段页签 / 主题模式。
//
// 视觉沿用值班台的设计系统（见 design-system/luwu/MASTER.md）：纸面承载记录，
// 颜色只用于区分事实。这里不做任何业务判断，也不吞掉服务端返回的错误码——
// 界面上要能看出是哪一条被拒了。

import {
  useCallback,
  useEffect,
  useRef,
  useState,
  type ReactNode,
} from "react";

import { IconCheck, IconCopy, IconDesktop, IconMoon, IconSun, IconX } from "./icons";

/** describeError 把服务端错误信封变成一行中文，保留错误码。 */
export function describeError(err: unknown): string {
  const failure = err as { error?: { message?: string; code?: string }; message?: string };
  if (failure?.error?.message) {
    return failure.error.code ? `${failure.error.message}（${failure.error.code}）` : failure.error.message;
  }
  if (failure?.message) return failure.message;
  return String(err);
}

export function Field(props: { label: string; hint?: string; children: ReactNode }): JSX.Element {
  return (
    <label className="field">
      <span className="field__label">{props.label}</span>
      {props.children}
      {props.hint && <span className="field__hint">{props.hint}</span>}
    </label>
  );
}

export function TextInput(
  props: React.InputHTMLAttributes<HTMLInputElement> & { mono?: boolean },
): JSX.Element {
  const { mono, className, ...rest } = props;
  return <input {...rest} className={["input", mono ? "mono" : "", className ?? ""].join(" ").trim()} />;
}

export function TextArea(props: React.TextareaHTMLAttributes<HTMLTextAreaElement>): JSX.Element {
  const { className, ...rest } = props;
  return <textarea {...rest} className={["input", className ?? ""].join(" ").trim()} />;
}

export function Select(props: React.SelectHTMLAttributes<HTMLSelectElement>): JSX.Element {
  const { className, children, ...rest } = props;
  return (
    <select {...rest} className={["input", className ?? ""].join(" ").trim()}>
      {children}
    </select>
  );
}

/** Alert 显示一条失败原因；空字符串不渲染，避免占位。 */
export function Alert(props: { message?: string | null }): JSX.Element | null {
  if (!props.message) return null;
  return (
    <p role="alert" className="alert">
      {props.message}
    </p>
  );
}

/** Facts 是只读的键值对：字段缺失时显示「—」，不替服务端猜值。 */
export function Facts(props: { rows: [string, ReactNode][] }): JSX.Element {
  return (
    <dl className="facts">
      {props.rows.map(([key, value]) => (
        <div key={key} style={{ display: "contents" }}>
          <dt>{key}</dt>
          <dd>{value === undefined || value === null || value === "" ? "—" : value}</dd>
        </div>
      ))}
    </dl>
  );
}

export type Action = {
  busy: boolean;
  error: string | null;
  /** run 执行一次写操作；成功返回 true，失败把原因留在 error 里。 */
  run: (fn: () => Promise<void>) => Promise<boolean>;
  clear: () => void;
};

/** useAction 管一次写操作的忙与错，避免每个按钮各写一遍 try/catch。 */
export function useAction(): Action {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const run = useCallback(async (fn: () => Promise<void>) => {
    setBusy(true);
    setError(null);
    try {
      await fn();
      return true;
    } catch (err) {
      setError(describeError(err));
      return false;
    } finally {
      setBusy(false);
    }
  }, []);
  const clear = useCallback(() => setError(null), []);
  return { busy, error, run, clear };
}

/** formatTime 显示本地时间到秒；没有时间戳时显示「—」。 */
export function formatTime(ms?: number | null): string {
  if (typeof ms !== "number" || !Number.isFinite(ms) || ms <= 0) return "—";
  const d = new Date(ms);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

// ------------------------------------------------------------------ 模态框

const FOCUSABLE =
  'input:not([disabled]):not([type="hidden"]), textarea:not([disabled]), select:not([disabled]), button:not([disabled]), a[href], [tabindex]:not([tabindex="-1"])';
const FORM_CONTROL =
  'input:not([disabled]):not([type="hidden"]), textarea:not([disabled]), select:not([disabled])';

/**
 * useDialogFocus 处理模态层打开时的焦点：
 *   * 打开时聚焦对话框内首个表单控件，没有才落到关闭按钮，再没有就落在对话框本身；
 *   * 键盘 Escape 关闭（只关最上面这一层，不冒泡给底下的页面）；
 *   * 关闭/卸载时把焦点还给打开前的那个元素。
 *
 * jsdom 对 <dialog>.showModal 支持不完整，所以模态层是普通的条件渲染 + role="dialog"。
 */
function useDialogFocus(open: boolean, onClose: () => void): React.RefObject<HTMLDivElement> {
  const ref = useRef<HTMLDivElement>(null);
  const closeRef = useRef(onClose);
  closeRef.current = onClose;

  useEffect(() => {
    if (!open) return;
    const previous = typeof document !== "undefined" ? (document.activeElement as HTMLElement | null) : null;
    const node = ref.current;
    if (node) {
      const target =
        node.querySelector<HTMLElement>(FORM_CONTROL) ??
        node.querySelector<HTMLElement>(FOCUSABLE) ??
        node;
      if (typeof target.focus === "function") target.focus();
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      event.stopPropagation();
      closeRef.current();
    };
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("keydown", onKeyDown);
      if (previous && typeof previous.focus === "function") previous.focus();
    };
  }, [open]);

  return ref;
}

export type ModalDialogProps = {
  open: boolean;
  title: string;
  subtitle?: string;
  onClose: () => void;
  children: ReactNode;
  footer?: ReactNode;
  danger?: boolean;
};

/** ModalDialog 是居中的模态层：sticky 页头、可滚动主体、sticky 页脚动作栏。 */
export function ModalDialog(props: ModalDialogProps): JSX.Element | null {
  const { open, title, subtitle, onClose, children, footer, danger } = props;
  const ref = useDialogFocus(open, onClose);
  if (!open) return null;
  return (
    <div
      className="modal-backdrop"
      role="presentation"
      onMouseDown={(event) => {
        if (event.target === event.currentTarget) onClose();
      }}
    >
      <div
        ref={ref}
        className={`modal${danger ? " modal--danger" : ""}`}
        role="dialog"
        aria-modal="true"
        aria-label={title}
        tabIndex={-1}
      >
        <header className="modal__head">
          <div className="modal__heading">
            <h2 className="modal__title">{title}</h2>
            {subtitle && <p className="modal__subtitle">{subtitle}</p>}
          </div>
          <button type="button" className="icon-button" aria-label="关闭" onClick={onClose}>
            <IconX size={16} />
          </button>
        </header>
        <div className="modal__body">{children}</div>
        {footer && <footer className="modal__foot">{footer}</footer>}
      </div>
    </div>
  );
}

export type DrawerProps = {
  open: boolean;
  title: string;
  subtitle?: string;
  onClose: () => void;
  children: ReactNode;
  footer?: ReactNode;
  width?: "md" | "lg";
};

/** Drawer 是从右侧滑出的抽屉，结构与 ModalDialog 一致。 */
export function Drawer(props: DrawerProps): JSX.Element | null {
  const { open, title, subtitle, onClose, children, footer, width = "md" } = props;
  const ref = useDialogFocus(open, onClose);
  if (!open) return null;
  return (
    <div
      className="drawer-backdrop"
      role="presentation"
      onMouseDown={(event) => {
        if (event.target === event.currentTarget) onClose();
      }}
    >
      <div
        ref={ref}
        className={`drawer drawer--${width}`}
        role="dialog"
        aria-modal="true"
        aria-label={title}
        tabIndex={-1}
      >
        <header className="drawer__head">
          <div className="modal__heading">
            <h2 className="modal__title">{title}</h2>
            {subtitle && <p className="modal__subtitle">{subtitle}</p>}
          </div>
          <button type="button" className="icon-button" aria-label="关闭抽屉" onClick={onClose}>
            <IconX size={16} />
          </button>
        </header>
        <div className="drawer__body">{children}</div>
        {footer && <footer className="drawer__foot">{footer}</footer>}
      </div>
    </div>
  );
}

export type ConfirmDialogProps = {
  open: boolean;
  title: string;
  description: ReactNode;
  confirmLabel: string;
  cancelLabel?: string;
  danger?: boolean;
  busy?: boolean;
  disabled?: boolean;
  onConfirm: () => void;
  onCancel: () => void;
  children?: ReactNode;
};

/** ConfirmDialog 是一次需要人明确确认的动作：说明在正文，按钮在页脚。 */
export function ConfirmDialog(props: ConfirmDialogProps): JSX.Element | null {
  const {
    open,
    title,
    description,
    confirmLabel,
    cancelLabel = "取消",
    danger,
    busy,
    disabled,
    onConfirm,
    onCancel,
    children,
  } = props;
  const cancel = busy ? () => undefined : onCancel;
  return (
    <ModalDialog
      open={open}
      title={title}
      onClose={cancel}
      danger={danger}
      footer={
        <>
          <button type="button" className="button button--quiet" onClick={onCancel} disabled={busy}>
            {cancelLabel}
          </button>
          <button
            type="button"
            className={`button ${danger ? "button--danger" : "button--primary"}`}
            onClick={onConfirm}
            disabled={busy || disabled}
          >
            {confirmLabel}
          </button>
        </>
      }
    >
      <div className="confirm__description">{description}</div>
      {children}
    </ModalDialog>
  );
}

/** SegmentedTabs 是一排互斥的分段页签：选中项用 aria-pressed 标出，可附带计数。 */
export function SegmentedTabs<T extends string>(props: {
  label: string;
  value: T;
  options: { value: T; label: string; count?: number }[];
  onChange: (value: T) => void;
}): JSX.Element {
  return (
    <div className="segmented-tabs" role="group" aria-label={props.label}>
      {props.options.map((option) => {
        const active = option.value === props.value;
        return (
          <button
            key={option.value}
            type="button"
            className={`segmented-tabs__tab${active ? " segmented-tabs__tab--active" : ""}`}
            aria-pressed={active}
            onClick={() => props.onChange(option.value)}
          >
            <span>{option.label}</span>
            {typeof option.count === "number" && (
              <span className="segmented-tabs__count">{option.count}</span>
            )}
          </button>
        );
      })}
    </div>
  );
}

// ------------------------------------------------------------------ 主题模式

export type ThemeMode = "light" | "dark" | "system";

const THEME_STORAGE_KEY = "luwu.theme";

function isThemeMode(value: unknown): value is ThemeMode {
  return value === "light" || value === "dark" || value === "system";
}

function readStoredTheme(): ThemeMode {
  if (typeof window === "undefined") return "system";
  try {
    const raw = window.localStorage.getItem(THEME_STORAGE_KEY);
    if (isThemeMode(raw)) return raw;
  } catch {
    // 隐私模式或存储被禁用：退回跟随系统。
  }
  return "system";
}

function prefersDark(): boolean {
  if (typeof window === "undefined" || typeof window.matchMedia !== "function") return false;
  try {
    return window.matchMedia("(prefers-color-scheme: dark)").matches;
  } catch {
    return false;
  }
}

/** applyTheme 把主题写进 <html data-theme>：system 时移除属性，交给 CSS 媒体查询。 */
export function applyTheme(mode: ThemeMode): "light" | "dark" {
  if (typeof document === "undefined") return "light";
  const root = document.documentElement;
  if (mode === "light" || mode === "dark") {
    root.dataset.theme = mode;
    return mode;
  }
  delete root.dataset.theme;
  return prefersDark() ? "dark" : "light";
}

/**
 * useTheme 管整页的亮/暗/跟随系统：
 *   * 同步 document.documentElement.dataset.theme；
 *   * 切换时写入 localStorage（读写都 try/catch 保护，存不了就只对本次会话生效）；
 *   * system 模式下监听 prefers-color-scheme 变化。
 */
export function useTheme(): {
  mode: ThemeMode;
  resolved: "light" | "dark";
  setMode: (mode: ThemeMode) => void;
} {
  const [mode, setModeState] = useState<ThemeMode>(() => readStoredTheme());
  const [resolved, setResolved] = useState<"light" | "dark">(() => (readStoredTheme() === "dark" ? "dark" : "light"));

  useEffect(() => {
    setResolved(applyTheme(mode));
  }, [mode]);

  useEffect(() => {
    if (mode !== "system") return;
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") return;
    let media: MediaQueryList;
    try {
      media = window.matchMedia("(prefers-color-scheme: dark)");
    } catch {
      return;
    }
    const onChange = () => setResolved(applyTheme("system"));
    if (typeof media.addEventListener === "function") {
      media.addEventListener("change", onChange);
      return () => media.removeEventListener("change", onChange);
    }
    // 老 Safari 只有 addListener。
    if (typeof media.addListener === "function") {
      media.addListener(onChange);
      return () => media.removeListener(onChange);
    }
    return undefined;
  }, [mode]);

  const setMode = useCallback((next: ThemeMode) => {
    setModeState(next);
    try {
      window.localStorage.setItem(THEME_STORAGE_KEY, next);
    } catch {
      // 存不了就只在本次页面生效。
    }
  }, []);

  return { mode, resolved, setMode };
}

// ---------------------------------------------------- 复制按钮与实体芯片

/** CopyButton 复制一段文本：点击后 1.5s 内切到「已复制」视觉态，尺寸不变。 */
export function CopyButton(props: { value: string; label?: string; className?: string }): JSX.Element {
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (timerRef.current !== null) window.clearTimeout(timerRef.current);
    };
  }, []);

  const label = props.label ?? "复制";

  const onClick = (event: React.MouseEvent<HTMLButtonElement>) => {
    // 复制按钮常嵌在可点整行里：别让点击冒泡成「选中这一行」。
    event.stopPropagation();
    try {
      const result = navigator.clipboard?.writeText?.(props.value);
      if (result && typeof result.catch === "function") {
        void result.catch(() => undefined);
      }
    } catch {
      // 没有剪贴板权限（或 jsdom 里没有实现）时仍然给出视觉确认，不抛错。
    }
    setCopied(true);
    if (timerRef.current !== null) window.clearTimeout(timerRef.current);
    timerRef.current = window.setTimeout(() => setCopied(false), 1500);
  };

  return (
    <button
      type="button"
      className={`copy-btn${copied ? " copy-btn--copied" : ""}${props.className ? ` ${props.className}` : ""}`}
      aria-label={label}
      title={copied ? "已复制" : label}
      onClick={onClick}
    >
      {copied ? <IconCheck size={12} /> : <IconCopy size={12} />}
    </button>
  );
}

export type EntityKind = "project" | "repo" | "binding" | "node" | "bot" | "task" | "session" | "run";

const ENTITY_KIND_LABELS: Record<EntityKind, string> = {
  project: "项目",
  repo: "逻辑仓库",
  binding: "绑定",
  node: "节点",
  bot: "Bot",
  task: "任务",
  session: "会话",
  run: "执行",
};

/** shortEntityId 把长 ID 截成前 8 位，完整 ID 仍放在 title 里。 */
export function shortEntityId(id: string): string {
  return id.length > 12 ? id.slice(0, 8) : id;
}

/**
 * EntityChip 展示一个可读的实体芯片：种类、名称（若不同于 ID）与短等宽 ID。
 * 传了 onPeek 时主体是按钮（打开速览），复制按钮作为兄弟节点并列渲染——
 * 绝不把 <button> 嵌进 <button>。
 */
export function EntityChip(props: {
  kind: EntityKind;
  id: string;
  name?: string | null;
  subtitle?: string | null;
  onPeek?: () => void;
  copyable?: boolean;
}): JSX.Element {
  const kindLabel = ENTITY_KIND_LABELS[props.kind];
  const showName = Boolean(props.name) && props.name !== props.id;
  const content = (
    <>
      <span className="entity-chip__kind">{kindLabel}</span>
      {showName && <span className="entity-chip__name">{props.name}</span>}
      <span className="entity-chip__id" title={props.id}>
        {shortEntityId(props.id)}
      </span>
    </>
  );

  return (
    <span className="entity-chip-group">
      {props.onPeek ? (
        <button
          type="button"
          className="entity-chip entity-chip--interactive"
          title={props.subtitle ?? `${kindLabel} · ${props.id}`}
          onClick={props.onPeek}
        >
          {content}
        </button>
      ) : (
        <span className="entity-chip" title={props.subtitle ?? `${kindLabel} · ${props.id}`}>
          {content}
        </span>
      )}
      {props.copyable && <CopyButton value={props.id} label={`复制 ${props.name ?? props.id} ID`} />}
    </span>
  );
}

// ------------------------------------------------------- 解除阻塞复用弹窗

/** RESOLVE_REASON_CHIPS 解除阻塞的快捷原因：第一条同时是默认预填值。 */
export const RESOLVE_REASON_CHIPS = ["已在终端里确认", "已补充权限", "人工处理完毕"] as const;

const DEFAULT_RESOLVE_REASON: string = RESOLVE_REASON_CHIPS[0];

/**
 * BlockResolveDialog 收件箱与速览面板共用的「解除阻塞」模态框。
 * 打开即预填默认原因；确认按钮在原因（去空白后）为空时不可点。
 */
export function BlockResolveDialog(props: {
  open: boolean;
  subtitle?: string;
  detail?: string;
  busy?: boolean;
  error?: string | null;
  onClose: () => void;
  onConfirm: (reason: string) => void | Promise<void>;
}): JSX.Element | null {
  const [reason, setReason] = useState<string>(DEFAULT_RESOLVE_REASON);

  useEffect(() => {
    if (props.open) setReason(DEFAULT_RESOLVE_REASON);
  }, [props.open]);

  const busy = Boolean(props.busy);
  const trimmed = reason.trim();

  return (
    <ModalDialog
      open={props.open}
      title="解除阻塞"
      subtitle={props.subtitle}
      onClose={busy ? () => undefined : props.onClose}
      footer={
        <>
          <button type="button" className="button button--quiet" onClick={props.onClose} disabled={busy}>
            取消
          </button>
          <button
            type="button"
            className="button button--primary"
            onClick={() => {
              if (trimmed === "") return;
              void props.onConfirm(trimmed);
            }}
            disabled={busy || trimmed === ""}
          >
            确认解除
          </button>
        </>
      }
    >
      {props.open && (
        <>
          {props.detail && <p className="modal__hint">{props.detail}</p>}
          <p className="modal__hint">
            说明这件事为什么不阻塞了；解除后这条会从待处理移出，复发会作为新的发生重新提醒。
          </p>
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
          <Alert message={props.error} />
        </>
      )}
    </ModalDialog>
  );
}

// ----------------------------------------------------- 整行可点主从列表

const ROW_INTERACTIVE = "button, a, input, select, textarea, label";

/**
 * handleSelectableRowClick 让整行都能点选：点到行内的嵌套交互元素（按钮、链接、
 * 输入框等）时直接忽略，交给它自己的处理器，避免一次点击触发两次。
 */
export function handleSelectableRowClick(event: React.MouseEvent<HTMLElement>, onSelect: () => void): void {
  const target = event.target as HTMLElement | null;
  if (target && target !== event.currentTarget && typeof target.closest === "function") {
    const nested = target.closest(ROW_INTERACTIVE);
    if (nested && nested !== event.currentTarget) return;
  }
  onSelect();
}

/**
 * handleSelectableRowKeyDown 给整行可点列表补键盘操作：Enter/Space 选中当前行；
 * ArrowDown/ArrowUp 把焦点移到同列表里下一行/上一行并触发它的点击（从而选中）。
 * 只处理行自身获得焦点时的按键，不拦截行内控件的键盘行为。
 */
export function handleSelectableRowKeyDown(event: React.KeyboardEvent<HTMLElement>, onSelect: () => void): void {
  if (event.target !== event.currentTarget) return;
  if (event.key === "Enter" || event.key === " " || event.key === "Spacebar") {
    event.preventDefault();
    onSelect();
    return;
  }
  if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
  const current = event.currentTarget;
  const list =
    typeof current.closest === "function"
      ? current.closest("[role='listbox'], ul, ol, .rows, [data-selectable-list]")
      : null;
  const container = list ?? current.parentElement;
  if (!container) return;
  const rows = Array.from(container.querySelectorAll<HTMLElement>('[data-selectable-row="true"]'));
  const index = rows.indexOf(current);
  if (index < 0) return;
  const next = rows[event.key === "ArrowDown" ? index + 1 : index - 1];
  if (!next) return;
  event.preventDefault();
  if (typeof next.focus === "function") next.focus();
  if (typeof next.click === "function") next.click();
}

/** ThemeSwitcher 是顶栏里的主题三态按钮组（亮色 / 暗色 / 跟随系统）。 */
export function ThemeSwitcher(props: {
  mode: ThemeMode;
  onChange: (mode: ThemeMode) => void;
}): JSX.Element {
  const options: { value: ThemeMode; label: string; icon: JSX.Element }[] = [
    { value: "light", label: "亮色", icon: <IconSun size={14} /> },
    { value: "dark", label: "暗色", icon: <IconMoon size={14} /> },
    { value: "system", label: "跟随系统", icon: <IconDesktop size={14} /> },
  ];
  return (
    <div className="theme-switch" role="group" aria-label="外观主题">
      {options.map((option) => {
        const active = props.mode === option.value;
        return (
          <button
            key={option.value}
            type="button"
            className={`theme-switch__button${active ? " theme-switch__button--active" : ""}`}
            aria-label={option.label}
            aria-pressed={active}
            title={option.label}
            onClick={() => props.onChange(option.value)}
          >
            {option.icon}
            <span className="theme-switch__label" aria-hidden="true">
              {option.label}
            </span>
          </button>
        );
      })}
    </div>
  );
}
