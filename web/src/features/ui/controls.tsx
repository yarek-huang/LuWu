// 管理页面共用的小件：表单字段、错误提示、键值对、一次性动作的忙/错状态，
// 以及全局共用的模态框 / 抽屉 / 确认框 / 分段页签 / 主题模式。
//
// 视觉沿用值班台的设计系统（见 design-system/luwu/MASTER.md）：纸面承载记录，
// 颜色只用于区分事实。这里不做任何业务判断，也不吞掉服务端返回的错误码——
// 界面上要能看出是哪一条被拒了。

import {
  Children,
  cloneElement,
  isValidElement,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
  type ReactElement,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";

import { IconCheck, IconCopy, IconDesktop, IconInfo, IconMoon, IconSun, IconX } from "./icons";

/** describeError 把服务端错误信封变成一行中文，保留错误码。 */
export function describeError(err: unknown): string {
  const failure = err as { error?: { message?: string; code?: string }; message?: string };
  if (failure?.error?.message) {
    return failure.error.code ? `${failure.error.message}（${failure.error.code}）` : failure.error.message;
  }
  if (failure?.message) return failure.message;
  return String(err);
}

// ------------------------------------------------------------ 字段帮助（#56）

export type InfoExample = { label?: string; value: string };

export type InfoContent =
  | string
  | {
      summary: string;
      constraints?: string[];
      examples?: InfoExample[];
    };

type NormalizedInfo = { summary: string; constraints: string[]; examples: InfoExample[] };

function normalizeInfo(info: InfoContent): NormalizedInfo {
  if (typeof info === "string") return { summary: info, constraints: [], examples: [] };
  return { summary: info.summary, constraints: info.constraints ?? [], examples: info.examples ?? [] };
}

const INFO_TIP_EVENT = "luwu:infotip-open";
const INFO_TIP_GAP = 6;
const INFO_TIP_VIEWPORT_MARGIN = 12;
const INFO_TIP_MAX_WIDTH = 328;
const INFO_TIP_MAX_HEIGHT = 360;

/**
 * InfoTip 是字段标题旁的 ⓘ 帮助按钮：点击展开说明浮层。
 *
 *   * 浮层通过 createPortal 挂到 document.body，position: fixed，按触发按钮的
 *     视口矩形定位——不受抽屉 / 模态框的 overflow 裁剪，也不撑动字段布局；
 *   * 同一页面互斥单开（window 事件 `luwu:infotip-open` 广播自己的 popover id）；
 *   * 浮层内可自由停留、选中文字与点击示例旁的复制按钮（WCAG 1.4.13）；
 *   * Escape 在 document 捕获阶段截停：只收起浮层，不会连带关掉底下的抽屉 / 模态框。
 */
export function InfoTip(props: { label: string; info: InfoContent; className?: string }): JSX.Element {
  const { label, info, className } = props;
  const [open, setOpen] = useState(false);
  const [position, setPosition] = useState<{ top: number; left: number } | null>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const popoverRef = useRef<HTMLDivElement>(null);
  // 每次打开只自动聚焦一次；之后滚动 / 窗口尺寸变化重算位置时不再抢回焦点。
  const focusPendingRef = useRef(false);
  const popoverId = `infotip-${useId().replace(/:/g, "")}`;
  const content = useMemo(() => normalizeInfo(info), [info]);

  // 收到别的 InfoTip 打开广播就收起自己：页面上同时最多只开一个帮助浮层。
  useEffect(() => {
    const onOtherOpen = (event: Event) => {
      if ((event as CustomEvent<string>).detail !== popoverId) setOpen(false);
    };
    window.addEventListener(INFO_TIP_EVENT, onOtherOpen);
    return () => window.removeEventListener(INFO_TIP_EVENT, onOtherOpen);
  }, [popoverId]);

  // 自己打开时广播，让其它已打开的浮层让位。
  useEffect(() => {
    if (!open) return;
    window.dispatchEvent(new CustomEvent(INFO_TIP_EVENT, { detail: popoverId }));
  }, [open, popoverId]);

  useEffect(() => {
    if (!open) return;
    const onMouseDown = (event: MouseEvent) => {
      const target = event.target as Node | null;
      if (target && triggerRef.current?.contains(target)) return;
      if (target && popoverRef.current?.contains(target)) return;
      setOpen(false);
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      const target = event.target as HTMLElement | null;
      if (target && typeof target.closest === "function" && target.closest(".terminal--writable")) return;
      event.preventDefault();
      event.stopPropagation();
      event.stopImmediatePropagation?.();
      setOpen(false);
      triggerRef.current?.focus();
    };
    document.addEventListener("mousedown", onMouseDown);
    // 捕获阶段：抢在 ModalDialog / Drawer 的冒泡阶段 Escape 监听之前截停。
    document.addEventListener("keydown", onKeyDown, true);
    return () => {
      document.removeEventListener("mousedown", onMouseDown);
      document.removeEventListener("keydown", onKeyDown, true);
    };
  }, [open]);

  useLayoutEffect(() => {
    if (!open) {
      setPosition(null);
      return;
    }
    const place = () => {
      const trigger = triggerRef.current;
      if (!trigger) return;
      const rect = trigger.getBoundingClientRect();
      const vw = window.innerWidth || 1024;
      const vh = window.innerHeight || 768;
      const width = Math.min(INFO_TIP_MAX_WIDTH, Math.max(0, vw - INFO_TIP_VIEWPORT_MARGIN * 2));
      let left = rect.left + rect.width / 2 - width / 2;
      if (left + width > vw - INFO_TIP_VIEWPORT_MARGIN) left = vw - INFO_TIP_VIEWPORT_MARGIN - width;
      if (left < INFO_TIP_VIEWPORT_MARGIN) left = INFO_TIP_VIEWPORT_MARGIN;

      const node = popoverRef.current;
      const measured = node ? node.offsetHeight : 0;
      const height = measured > 0 ? Math.min(measured, INFO_TIP_MAX_HEIGHT) : 0;
      const below = rect.bottom + INFO_TIP_GAP;
      const above = rect.top - INFO_TIP_GAP;
      const spaceBelow = vh - below - INFO_TIP_VIEWPORT_MARGIN;
      const spaceAbove = above - INFO_TIP_VIEWPORT_MARGIN;
      let top = below;
      // 下方放不下且上方更宽裕：翻到按钮上方弹出。
      if (height > 0 && spaceBelow < height && spaceAbove > spaceBelow) {
        top = above - height;
      }
      if (height > 0) {
        const maxTop = Math.max(INFO_TIP_VIEWPORT_MARGIN, vh - INFO_TIP_VIEWPORT_MARGIN - height);
        if (top < INFO_TIP_VIEWPORT_MARGIN) top = INFO_TIP_VIEWPORT_MARGIN;
        if (top > maxTop) top = maxTop;
      }
      setPosition((prev) => (prev && prev.top === top && prev.left === left ? prev : { top, left }));
    };
    place();
    window.addEventListener("resize", place);
    window.addEventListener("scroll", place, true);
    return () => {
      window.removeEventListener("resize", place);
      window.removeEventListener("scroll", place, true);
    };
  }, [open]);

  // 浮层挂在 body 末尾的 Portal 里，不在触发按钮的 DOM 顺序之后：打开时把焦点交给浮层，
  // 有示例就落到第一个复制按钮，没有就落到浮层本身（tabIndex=-1）。这样 Tab 能直接进入
  // 浮层内的交互元素，Escape 仍把焦点还给 ⓘ。
  useEffect(() => {
    if (!open || !position || !focusPendingRef.current) return;
    focusPendingRef.current = false;
    const node = popoverRef.current;
    if (!node || node.contains(document.activeElement)) return;
    const target = node.querySelector<HTMLElement>(
      'button:not([disabled]), a[href], input:not([disabled]), select:not([disabled]), textarea:not([disabled])',
    );
    (target ?? node).focus();
  }, [open, position]);

  return (
    <>
      <button
        ref={triggerRef}
        type="button"
        className={["info-tip__trigger", open ? "info-tip__trigger--open" : "", className ?? ""]
          .join(" ")
          .trim()}
        aria-label={`${label}填写说明`}
        aria-expanded={open}
        aria-controls={open ? popoverId : undefined}
        title={`查看「${label}」填写说明`}
        onClick={(ev) => {
          ev.stopPropagation();
          if (open) {
            setOpen(false);
            triggerRef.current?.focus();
            return;
          }
          focusPendingRef.current = true;
          setOpen(true);
        }}
      >
        <IconInfo size={13} />
      </button>
      {open &&
        typeof document !== "undefined" &&
        createPortal(
          <div
            ref={popoverRef}
            id={popoverId}
            className="info-tip__popover"
            role="region"
            aria-label={`${label}填写说明`}
            tabIndex={-1}
            style={position ? { top: position.top, left: position.left } : { top: 0, left: 0, visibility: "hidden" }}
            onMouseDown={(ev) => ev.stopPropagation()}
          >
            <div className="info-tip__head">
              <span className="info-tip__title">{label}</span>
            </div>
            <p className="info-tip__summary">{content.summary}</p>
            {content.constraints.length > 0 && (
              <ul className="info-tip__constraints">
                {content.constraints.map((item) => (
                  <li key={item}>{item}</li>
                ))}
              </ul>
            )}
            {content.examples.length > 0 && (
              <div className="info-tip__examples">
                <span className="info-tip__sublabel">填写示例</span>
                {content.examples.map((example, index) => (
                  <div className="info-tip__example" key={`${example.value}-${index}`}>
                    {example.label && <span className="info-tip__example-label">{example.label}</span>}
                    <code className="info-tip__code">{example.value}</code>
                    <CopyButton
                      value={example.value}
                      label={`复制示例 ${example.label ? `${example.label} ` : ""}${example.value}`}
                    />
                  </div>
                ))}
              </div>
            )}
          </div>,
          document.body,
        )}
    </>
  );
}

export function Field(props: {
  label: string;
  hint?: string;
  info?: InfoContent;
  children: ReactNode;
}): JSX.Element {
  const uid = useId().replace(/:/g, "");
  const hintId = `field-hint-${uid}`;

  if (props.info === undefined) {
    return (
      <label className="field">
        <span className="field__label">{props.label}</span>
        {props.children}
        {props.hint && <span className="field__hint">{props.hint}</span>}
      </label>
    );
  }

  // 带 InfoTip 的字段：HTML5 的 <label> 会把第一个可标记子元素（<button>）当成关联
  // 控件，所以不能在 <label> 里同时放 ⓘ 按钮和输入框。这里改用 htmlFor / id 绑定，
  // 把 id 注入到唯一的子控件上，保持「点标签聚焦输入框」与 getByLabelText 精确命中。
  const items = Children.toArray(props.children);
  const only =
    items.length === 1 && isValidElement(items[0]) ? (items[0] as ReactElement<Record<string, unknown>>) : null;

  if (only) {
    const ownId = typeof only.props.id === "string" && only.props.id !== "" ? only.props.id : undefined;
    const controlId = ownId ?? `field-${uid}`;
    const describedBy = only.props["aria-describedby"];
    const extra = props.hint && describedBy === undefined ? { "aria-describedby": hintId } : {};
    return (
      <div className="field">
        <div className="field__head">
          <label className="field__label" htmlFor={controlId}>
            {props.label}
          </label>
          <InfoTip label={props.label} info={props.info} />
        </div>
        {cloneElement(only, { id: controlId, ...extra })}
        {props.hint && (
          <span id={hintId} className="field__hint">
            {props.hint}
          </span>
        )}
      </div>
    );
  }

  return (
    <div className="field">
      <div className="field__head">
        <span className="field__label">{props.label}</span>
        <InfoTip label={props.label} info={props.info} />
      </div>
      {props.children}
      {props.hint && (
        <span id={hintId} className="field__hint">
          {props.hint}
        </span>
      )}
    </div>
  );
}

/** CheckField 是带 InfoTip 的复选框行：点 ⓘ 只开说明，不会顺带切换勾选态。 */
export function CheckField(props: {
  label: string;
  checked: boolean;
  onChange: (checked: boolean) => void;
  info?: InfoContent;
  disabled?: boolean;
  ariaLabel?: string;
}): JSX.Element {
  const id = `check-${useId().replace(/:/g, "")}`;
  return (
    <div className="field field--check">
      <input
        id={id}
        type="checkbox"
        checked={props.checked}
        disabled={props.disabled}
        aria-label={props.ariaLabel}
        onChange={(ev) => props.onChange(ev.target.checked)}
      />
      <label className="field__label" htmlFor={id}>
        {props.label}
      </label>
      {props.info && <InfoTip label={props.label} info={props.info} />}
    </div>
  );
}

export function TextInput(
  props: React.InputHTMLAttributes<HTMLInputElement> & { mono?: boolean },
): JSX.Element {
  const { mono, className, spellCheck, autoCorrect, autoCapitalize, ...rest } = props;
  // 等宽输入框填的是 ID / 路径 / 口令这类机器值：未显式指定时关掉拼写纠错与自动大写。
  return (
    <input
      {...rest}
      spellCheck={spellCheck ?? (mono ? false : undefined)}
      autoCorrect={autoCorrect ?? (mono ? "off" : undefined)}
      autoCapitalize={autoCapitalize ?? (mono ? "none" : undefined)}
      className={["input", mono ? "mono" : "", className ?? ""].join(" ").trim()}
    />
  );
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

// 活动模态层栈（#64）：按打开顺序 LIFO 入栈，永远只有栈顶响应 Escape / Tab 焦点环。
// 双层 Drawer + 子 ModalDialog 叠加时，Escape 只关最上层，底层抽屉与表单输入原样保留。
const dialogStack: symbol[] = [];

/** inWritableTerminal 判断元素是否位于可写终端内：终端里的 Escape 永远属于终端程序。 */
function inWritableTerminal(node: Element | null | undefined): boolean {
  if (!node || typeof node.closest !== "function") return false;
  return Boolean(node.closest(".terminal--writable"));
}

export type DialogFocus = {
  ref: React.RefObject<HTMLDivElement>;
  /** 脏表单放弃确认条是否展开。 */
  guarded: boolean;
  /** 请求关闭：脏表单先展示内联确认条，否则直接调用 onClose。 */
  requestClose: () => void;
  /** 收起确认条，回到编辑。 */
  keepEditing: () => void;
  /** 确认放弃更改并真正关闭。 */
  discardAndClose: () => void;
};

/**
 * useDialogFocus 处理模态层的焦点、键盘与脏表单防护：
 *   * 打开时把唯一 token 压入 LIFO 栈顶，聚焦对话框内首个表单控件，没有才落到关闭按钮，再没有就落在对话框本身；
 *   * 只有栈顶对话框响应 Escape / Tab：Escape 关闭栈顶并截停冒泡；Tab / Shift+Tab 在当前对话框的
 *     可聚焦元素之间首尾循环（焦点环锁定，不逃逸到遮罩背后的主页面）；
 *   * dirty 为 true 时，Escape / 点遮罩 / 点关闭按钮都不直接关闭，而是展开内联放弃确认条；
 *   * 关闭或卸载时出栈，并把焦点安全还给打开前的那个元素（仍在文档里时）。
 *
 * 导出给不走 ModalDialog / Drawer 外壳的模态层复用（如 ⌘K 命令面板，见 #71）：
 * 只要把返回的 ref 挂到 role="dialog" aria-modal="true" 的容器上，即接入同一套 LIFO 栈与焦点环。
 *
 * jsdom 对 <dialog>.showModal 支持不完整，所以模态层是普通的条件渲染 + role="dialog"。
 */
export function useDialogFocus(open: boolean, onClose: () => void, dirty = false): DialogFocus {
  const ref = useRef<HTMLDivElement>(null);
  const closeRef = useRef(onClose);
  closeRef.current = onClose;
  const dirtyRef = useRef(dirty);
  dirtyRef.current = dirty;
  const [guarded, setGuarded] = useState(false);
  const guardedRef = useRef(false);
  const lastFocusedRef = useRef<HTMLElement | null>(null);

  const setGuardedBoth = useCallback((next: boolean) => {
    guardedRef.current = next;
    setGuarded(next);
  }, []);

  // 弹窗关闭或表单不再脏时，自动收起确认条。
  useEffect(() => {
    if (!open || !dirty) setGuardedBoth(false);
  }, [open, dirty, setGuardedBoth]);

  const requestClose = useCallback(() => {
    if (dirtyRef.current) {
      lastFocusedRef.current =
        typeof document !== "undefined" ? (document.activeElement as HTMLElement | null) : null;
      setGuardedBoth(true);
      return;
    }
    closeRef.current();
  }, [setGuardedBoth]);

  const keepEditing = useCallback(() => {
    setGuardedBoth(false);
    const node = ref.current;
    const previous = lastFocusedRef.current;
    lastFocusedRef.current = null;
    if (
      previous &&
      previous.isConnected !== false &&
      typeof previous.focus === "function" &&
      (!node || node.contains(previous))
    ) {
      previous.focus();
      return;
    }
    if (node && typeof node.focus === "function") node.focus();
  }, [setGuardedBoth]);

  const discardAndClose = useCallback(() => {
    lastFocusedRef.current = null;
    setGuardedBoth(false);
    closeRef.current();
  }, [setGuardedBoth]);

  const requestCloseRef = useRef(requestClose);
  requestCloseRef.current = requestClose;
  const keepEditingRef = useRef(keepEditing);
  keepEditingRef.current = keepEditing;

  // 确认条展开时把键盘焦点放到「继续编辑」，让人可以直接键盘回应。
  useEffect(() => {
    if (!guarded) return;
    const node = ref.current;
    if (!node) return;
    const target = node.querySelector<HTMLElement>("[data-dirty-guard-keep]");
    if (target && typeof target.focus === "function") target.focus();
  }, [guarded]);

  useEffect(() => {
    if (!open) return;
    const token = Symbol("dialog");
    dialogStack.push(token);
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
      // 只由栈顶对话框处理键盘；下层对话框直接忽略，不误关底层。
      if (dialogStack[dialogStack.length - 1] !== token) return;
      const targetEl = event.target as Element | null;
      const activeEl =
        typeof document !== "undefined" ? (document.activeElement as Element | null) : null;
      if (inWritableTerminal(targetEl) || inWritableTerminal(activeEl)) return;
      if (event.key === "Tab") {
        const container = ref.current;
        if (!container) return;
        const focusables = Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE));
        if (focusables.length === 0) {
          event.preventDefault();
          if (typeof container.focus === "function") container.focus();
          return;
        }
        const first = focusables[0] as HTMLElement;
        const last = focusables[focusables.length - 1] as HTMLElement;
        const active =
          typeof document !== "undefined" ? (document.activeElement as HTMLElement | null) : null;
        const outside = !active || !container.contains(active);
        if (event.shiftKey) {
          if (outside || active === first || active === container) {
            event.preventDefault();
            last.focus();
          }
          return;
        }
        if (outside || active === last) {
          event.preventDefault();
          first.focus();
        }
        return;
      }
      if (event.key !== "Escape") return;
      event.stopPropagation();
      event.stopImmediatePropagation?.();
      if (guardedRef.current) {
        // 确认条已展开时再按 Escape = 继续编辑（留在对话框里，不丢输入）。
        keepEditingRef.current();
        return;
      }
      requestCloseRef.current();
    };
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("keydown", onKeyDown);
      const index = dialogStack.lastIndexOf(token);
      if (index >= 0) dialogStack.splice(index, 1);
      if (previous && previous.isConnected !== false && typeof previous.focus === "function") {
        previous.focus();
      }
    };
  }, [open]);

  return { ref, guarded, requestClose, keepEditing, discardAndClose };
}

/** DialogDirtyGuard 是脏表单的内联放弃确认条：头部下方固定条，不抖布局。 */
function DialogDirtyGuard(props: {
  guarded: boolean;
  onKeepEditing: () => void;
  onDiscard: () => void;
}): JSX.Element | null {
  if (!props.guarded) return null;
  return (
    <div className="dialog-dirty-guard" role="alert">
      <span className="dialog-dirty-guard__text">表单有未保存的改动</span>
      <div className="dialog-dirty-guard__actions">
        <button
          type="button"
          className="button button--sm button--quiet"
          data-dirty-guard-keep="true"
          onClick={props.onKeepEditing}
        >
          继续编辑
        </button>
        <button type="button" className="button button--danger button--sm" onClick={props.onDiscard}>
          放弃更改并关闭
        </button>
      </div>
    </div>
  );
}

export type ModalDialogProps = {
  open: boolean;
  title: string;
  subtitle?: string;
  onClose: () => void;
  children: ReactNode;
  footer?: ReactNode;
  danger?: boolean;
  /** 表单有未保存改动：Escape / 点遮罩 / 关闭按钮先展示内联放弃确认条。 */
  dirty?: boolean;
};

/** ModalDialog 是居中的模态层：sticky 页头、可滚动主体、sticky 页脚动作栏。 */
export function ModalDialog(props: ModalDialogProps): JSX.Element | null {
  const { open, title, subtitle, onClose, children, footer, danger, dirty } = props;
  const focus = useDialogFocus(open, onClose, dirty ?? false);
  if (!open) return null;
  return (
    <div
      className="modal-backdrop"
      role="presentation"
      onMouseDown={(event) => {
        if (event.target === event.currentTarget) focus.requestClose();
      }}
    >
      <div
        ref={focus.ref}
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
          <button type="button" className="icon-button" aria-label="关闭" onClick={focus.requestClose}>
            <IconX size={16} />
          </button>
        </header>
        <DialogDirtyGuard
          guarded={focus.guarded}
          onKeepEditing={focus.keepEditing}
          onDiscard={focus.discardAndClose}
        />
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
  /** 表单有未保存改动：Escape / 点遮罩 / 关闭按钮先展示内联放弃确认条。 */
  dirty?: boolean;
};

/** Drawer 是从右侧滑出的抽屉，结构与 ModalDialog 一致。 */
export function Drawer(props: DrawerProps): JSX.Element | null {
  const { open, title, subtitle, onClose, children, footer, width = "md", dirty } = props;
  const focus = useDialogFocus(open, onClose, dirty ?? false);
  if (!open) return null;
  return (
    <div
      className="drawer-backdrop"
      role="presentation"
      onMouseDown={(event) => {
        if (event.target === event.currentTarget) focus.requestClose();
      }}
    >
      <div
        ref={focus.ref}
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
          <button type="button" className="icon-button" aria-label="关闭抽屉" onClick={focus.requestClose}>
            <IconX size={16} />
          </button>
        </header>
        <DialogDirtyGuard
          guarded={focus.guarded}
          onKeepEditing={focus.keepEditing}
          onDiscard={focus.discardAndClose}
        />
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

// ---------------------------------------------------- 非侵入式操作回执轨（#64）

export type ToastKind = "ok" | "info" | "warning";

export type ToastInput = {
  kind?: ToastKind;
  text: string;
  /** 覆盖默认 3200ms 的自动收起时长。 */
  durationMs?: number;
};

export type Toast = {
  id: string;
  kind: ToastKind;
  text: string;
  durationMs: number;
};

const TOAST_DEFAULT_DURATION = 3200;
const TOAST_MAX = 4;

// 回执队列只活在内存里：不写 localStorage，也不落任何持久存储。
let toastItems: Toast[] = [];
let toastSeq = 0;
const toastListeners = new Set<() => void>();

function emitToasts(): void {
  for (const listener of toastListeners) listener();
}

function subscribeToasts(listener: () => void): () => void {
  toastListeners.add(listener);
  return () => {
    toastListeners.delete(listener);
  };
}

function getToastSnapshot(): Toast[] {
  return toastItems;
}

/** pushToast 推送一条操作回执；不抢焦点、不写本地存储，返回回执 id。 */
export function pushToast(input: ToastInput): string {
  const id = `toast-${++toastSeq}`;
  const durationMs =
    typeof input.durationMs === "number" && Number.isFinite(input.durationMs) && input.durationMs > 0
      ? input.durationMs
      : TOAST_DEFAULT_DURATION;
  const next: Toast = { id, kind: input.kind ?? "info", text: input.text, durationMs };
  toastItems = [...toastItems, next].slice(-TOAST_MAX);
  emitToasts();
  return id;
}

/** dismissToast 收起一条回执（点关闭按钮或到时自动收起）。 */
export function dismissToast(id: string): void {
  if (!toastItems.some((item) => item.id === id)) return;
  toastItems = toastItems.filter((item) => item.id !== id);
  emitToasts();
}

/** clearToasts 清空所有回执（退出登录或测试收尾时用）。 */
export function clearToasts(): void {
  if (toastItems.length === 0) return;
  toastItems = [];
  emitToasts();
}

const TOAST_TICK: Record<ToastKind, string> = {
  ok: "tick--ok",
  info: "tick--readonly",
  warning: "tick--pending",
};

/** ToastRailItem 是一条回执：悬停或键盘焦点落入时暂停自动收起倒计时，离开后接着走。 */
function ToastRailItem(props: { toast: Toast }): JSX.Element {
  const { toast } = props;
  const [paused, setPaused] = useState(false);
  const remainingRef = useRef(toast.durationMs);

  useEffect(() => {
    if (paused) return;
    const startedAt = Date.now();
    const handle = window.setTimeout(() => {
      dismissToast(toast.id);
    }, remainingRef.current);
    return () => {
      window.clearTimeout(handle);
      const elapsed = Date.now() - startedAt;
      remainingRef.current = Math.max(0, remainingRef.current - elapsed);
    };
  }, [paused, toast.id]);

  const onBlurCapture = (event: React.FocusEvent<HTMLDivElement>) => {
    const next = event.relatedTarget as Node | null;
    if (next && event.currentTarget.contains(next)) return;
    setPaused(false);
  };

  return (
    <div
      className={`toast toast--${toast.kind}`}
      onMouseEnter={() => setPaused(true)}
      onMouseLeave={() => setPaused(false)}
      onFocusCapture={() => setPaused(true)}
      onBlurCapture={onBlurCapture}
    >
      <span className={`tick ${TOAST_TICK[toast.kind]}`} aria-hidden="true" />
      <span className="toast__text">{toast.text}</span>
      <button
        type="button"
        className="icon-button toast__close"
        aria-label="关闭通知"
        title="关闭通知"
        onClick={() => dismissToast(toast.id)}
      >
        <IconX size={14} />
      </button>
    </div>
  );
}

/** toastOrdinal 取回执的自增序号（id 形如 `toast-7`）：只用来让播报区每次都有 DOM 变化。 */
function toastOrdinal(id: string): string {
  return id.startsWith("toast-") ? id.slice("toast-".length) : id;
}

/**
 * ToastHost 挂在已登录工作台外壳末尾：
 *   * 常驻一个 .sr-only 的 aria-live="polite" 播报区，读屏能听到最新一条回执；
 *   * 播报文本后附一段不可见序号「（通知 N）」：连续两条相同文案（如两次「已复制」）
 *     对应的节点文本仍会变化，读屏才能重播第二次（#71 / P2-01）；
 *   * 有活跃回执时渲染 .toast-rail（role="region" aria-label="操作通知"）；
 *   * 不抢焦点、不写本地存储。
 */
export function ToastHost(): JSX.Element {
  const toasts = useSyncExternalStore(subscribeToasts, getToastSnapshot, getToastSnapshot);
  const latest = toasts[toasts.length - 1];
  return (
    <>
      <div className="sr-only" aria-live="polite" aria-atomic="true">
        {latest && (
          <>
            {latest.text}
            <span className="sr-only">（通知 {toastOrdinal(latest.id)}）</span>
          </>
        )}
      </div>
      {toasts.length > 0 && (
        <div className="toast-rail" role="region" aria-label="操作通知">
          {toasts.map((toast) => (
            <ToastRailItem key={toast.id} toast={toast} />
          ))}
        </div>
      )}
    </>
  );
}

// -------------------------------------------------- 账本骨架占位（#64）

/** SkeletonRows 是账本 / 列表的加载骨架：脉动线条仅作占位，prefers-reduced-motion 下静止。 */
export function SkeletonRows(props: { rows?: number; label?: string }): JSX.Element {
  const count = Math.max(1, Math.round(props.rows ?? 3));
  const label = props.label ?? "正在读取";
  return (
    <div className="skeleton-rows" role="status" aria-busy="true" aria-label={label}>
      {Array.from({ length: count }, (_, index) => (
        <span
          key={index}
          className="skeleton-line"
          style={{ width: `${100 - (index % 3) * 12}%` }}
          aria-hidden="true"
        />
      ))}
    </div>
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
          <Field
            label="解除阻塞原因"
            info={{
              summary:
                "说明人工完成了什么处置使该终端不再等待；解除后移出待处理，后续若再次阻塞会记为新一次发生。",
              examples: [
                { label: "权限放行", value: "已在终端里确认" },
                { label: "配置补齐", value: "已补充权限并继续运行" },
              ],
            }}
          >
            <TextInput
              aria-label="解除阻塞原因"
              className="input--block"
              value={reason}
              placeholder="例如：已在终端里确认"
              onChange={(ev) => setReason(ev.target.value)}
            />
          </Field>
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
