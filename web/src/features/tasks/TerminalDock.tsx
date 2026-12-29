// 常驻终端停靠栏：任务页面与任务工作台共用的终端、四类状态、阻塞与状态历史。
//
// 终端会话的绑定隔离是硬边界（见 link.test.tsx）：
//   * 显式传了 sessionId 时，只有「取到的就是那个会话」且「绑定的就是本任务」才
//     读四类状态、才挂载终端面板；未绑定 / 绑到别处一律不挂、不读、不借用别的
//     会话顶替，也不从 listTerminalSessions 里借一个合法终端来顶；
//   * 没传 sessionId 时，用 listTerminalSessions 过滤出严格绑定到本任务的会话，
//     再逐个经 getTerminalSession 核实绑定后才激活第一个；
//   * 换了任务或会话就立刻清空旧会话与历史，用递增 loadRef 丢弃晚到响应。
//
// 停靠栏有四档形态：底部停靠 / 右侧分屏 / 折叠终端 / 专注全屏。
// 折叠与专注都只是给外层换类名（隐藏画布区的 display: none），绝不卸载
// <TerminalPane>：WebSocket 连接与控制 epoch 在切换中保持不断。
// 专注全屏下只读态按 Escape 退出；可写（.terminal--writable）时 Escape 归终端程序。
//
// 待处理阻塞可以就地处理：标记已读（已读不解除阻塞）与解除阻塞（BlockResolveDialog，
// 填写原因后调用 resolveBlock 并重读本会话），解除后通知外壳刷新收件箱角标。

import {
  useCallback,
  useEffect,
  useRef,
  useState,
  type CSSProperties,
  type KeyboardEvent as ReactKeyboardEvent,
  type PointerEvent as ReactPointerEvent,
  type ReactNode,
} from "react";

import type { BlockView, FactHistoryRecord, LuWuClient, TerminalSessionView } from "../../api/client";
import { TerminalPane } from "../../terminal/TerminalPane";
import { useBusinessEvents } from "../events/eventBus";
import { FactsBlock, FactsSummary, statusText, tickOf } from "../facts/FactsSummary";
import { BlockResolveDialog, describeError, formatTime, useAction } from "../ui/controls";
import { IconArrowsIn, IconArrowsOut, IconDockBottom, IconDockRight, IconMinimize } from "../ui/icons";

// 分屏比例与底部停靠高度的范围与持久化键；localStorage 读写全包 try/catch，
// 存不了就只在本次会话生效。
const RIGHT_PCT_KEY = "luwu.dock.rightPct";
const RIGHT_PCT_MIN = 32;
const RIGHT_PCT_MAX = 65;
const RIGHT_PCT_DEFAULT = 46;
const RIGHT_PCT_STEP = 2;
const BOTTOM_PX_KEY = "luwu.dock.bottomPx";
const BOTTOM_PX_MIN = 240;
const BOTTOM_PX_MAX = 680;
const BOTTOM_PX_DEFAULT = 380;
const BOTTOM_PX_STEP = 24;

// 分隔条的命中区（WCAG 2.2 · 2.5.8 最小 24×24）：视觉上仍是 10px 的细条（背景只画
// 在 content-box），命中区用透明内边距扩到 24px，再用负外边距把版面占位收回 10px。
const GUTTER_HIT_VERTICAL: CSSProperties = {
  position: "relative",
  width: 24,
  padding: "0 7px",
  marginLeft: -7,
  marginRight: -7,
  backgroundClip: "content-box",
  justifySelf: "center",
};

const GUTTER_HIT_HORIZONTAL: CSSProperties = {
  position: "relative",
  height: 24,
  padding: "7px 0",
  marginTop: -7,
  marginBottom: -7,
  backgroundClip: "content-box",
  alignSelf: "center",
};

function clampNumber(value: number, min: number, max: number): number {
  if (!Number.isFinite(value)) return min;
  return Math.min(max, Math.max(min, Math.round(value)));
}

function readStoredNumber(key: string, fallback: number, min: number, max: number): number {
  try {
    if (typeof localStorage === "undefined") return fallback;
    const raw = localStorage.getItem(key);
    if (raw === null) return fallback;
    const parsed = Number(raw);
    if (!Number.isFinite(parsed)) return fallback;
    return clampNumber(parsed, min, max);
  } catch {
    return fallback;
  }
}

function writeStoredNumber(key: string, value: number): void {
  try {
    if (typeof localStorage !== "undefined") localStorage.setItem(key, String(value));
  } catch {
    // 存不了（隐私模式 / 配额满）就只在本次会话生效，不报错。
  }
}

/** processTick 取进程状态的方刻度；读数缺失时按未上报处理，不猜。 */
function processTick(item: TerminalSessionView): string {
  const fact = item.facts?.process;
  if (!fact) return "pending";
  try {
    return tickOf("process", fact);
  } catch {
    return "pending";
  }
}

export type DockMode = "bottom" | "right" | "minimized" | "focus";

export type TerminalDockProps = {
  client: LuWuClient;
  taskId: string;
  /** 这个任务所在的终端会话；没有时自动查找严格绑定到本任务的终端。 */
  sessionId?: string;
  /** 待处理阻塞变化后通知外壳刷新角标。 */
  onPendingBlocksChanged?: () => void;
  /** 停靠栏左侧的主内容（任务详情或任务工作台）。 */
  children?: ReactNode;
};

const DOCK_MODES: { key: DockMode; label: string; icon: JSX.Element }[] = [
  { key: "bottom", label: "底部停靠", icon: <IconDockBottom size={13} /> },
  { key: "right", label: "右侧分屏", icon: <IconDockRight size={13} /> },
  { key: "minimized", label: "折叠终端", icon: <IconMinimize size={13} /> },
  { key: "focus", label: "专注全屏", icon: <IconArrowsOut size={13} /> },
];

/** 找出严格绑定到本任务的终端会话；替身客户端没实现该方法时返回空列表。 */
async function listBoundSessions(client: LuWuClient, taskId: string): Promise<TerminalSessionView[]> {
  try {
    if (typeof client.listTerminalSessions !== "function") return [];
    const list = await client.listTerminalSessions();
    if (!Array.isArray(list)) return [];
    return list.filter(
      (item): item is TerminalSessionView =>
        Boolean(item) && typeof item.session_id === "string" && item.binding?.task_id === taskId,
    );
  } catch {
    return [];
  }
}

export function TerminalDock(props: TerminalDockProps): JSX.Element {
  const { client, taskId, sessionId, children } = props;
  const [session, setSession] = useState<TerminalSessionView | null>(null);
  const [siblings, setSiblings] = useState<TerminalSessionView[]>([]);
  const [history, setHistory] = useState<FactHistoryRecord[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [mode, setMode] = useState<DockMode>("bottom");
  // 专注全屏下状态与阻塞默认收起，点顶条「显示状态」才展开（不整块删掉，只是可呼出）。
  const [showStatus, setShowStatus] = useState(false);
  const [resolveTarget, setResolveTarget] = useState<BlockView | null>(null);
  // 每次读取带一个序号：换了任务或会话之后，晚到的旧响应不许再写回来。
  const loadRef = useRef(0);
  const dockRef = useRef<HTMLElement | null>(null);
  const wrapRef = useRef<HTMLDivElement | null>(null);
  const blockAction = useAction();
  // 分屏比例（右列宽 %）与底部停靠高度（px）：写入 localStorage，受限时静默降级。
  const [rightPct, setRightPct] = useState<number>(() =>
    readStoredNumber(RIGHT_PCT_KEY, RIGHT_PCT_DEFAULT, RIGHT_PCT_MIN, RIGHT_PCT_MAX),
  );
  const [bottomPx, setBottomPx] = useState<number>(() =>
    readStoredNumber(BOTTOM_PX_KEY, BOTTOM_PX_DEFAULT, BOTTOM_PX_MIN, BOTTOM_PX_MAX),
  );
  // 尺寸提交（拖拽结束 / 键盘步进）后递增：只让 xterm 重新 fit，绝不重挂面板。
  const [refitKey, setRefitKey] = useState(0);

  const refresh = useCallback(async () => {
    const ticket = ++loadRef.current;
    // 先清掉上一个任务的终端与历史，避免换任务时把旧终端当成本任务的。
    setSession(null);
    setSiblings([]);
    setHistory([]);
    setError(null);
    try {
      if (sessionId) {
        const target = sessionId;
        const terminal = await client.getTerminalSession(target);
        if (ticket !== loadRef.current) return;
        // 只有「绑定的就是本任务」且「取到的就是请求的那个会话」才展示。
        // 未绑定的会话与绑定到别的任务的会话都不属于这个任务：不展示、不读它的
        // 四类状态与阻塞，也不挂载终端面板（不会为一个不属于这里的终端开连接），
        // 更不会从列表里借一个别的会话顶替。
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
    setResolveTarget(null);
    setMode("bottom");
    setShowStatus(false);
    blockAction.clear();
    void refresh();
    return () => {
      // 卸载或换任务时作废在途请求。
      loadRef.current += 1;
    };
    // blockAction 的 clear 是稳定回调；这里只关心任务与会话的变化。
    // eslint-disable-next-line react-hooks/exhaustive-deps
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

  /** 只重读当前这一个会话的四类状态、阻塞与历史（不重建终端连接）。 */
  const reloadActive = useCallback(
    async (activeId: string) => {
      const ticket = ++loadRef.current;
      try {
        const terminal = await client.getTerminalSession(activeId);
        if (ticket !== loadRef.current) return;
        if (!terminal || terminal.session_id !== activeId || terminal.binding?.task_id !== taskId) return;
        const facts = await client.getFacts(activeId);
        if (ticket !== loadRef.current) return;
        setSession(terminal);
        setHistory(facts.history ?? []);
        setError(null);
        const bound = await listBoundSessions(client, taskId);
        if (ticket !== loadRef.current) return;
        if (bound.length > 0) setSiblings(bound);
      } catch (err) {
        if (ticket !== loadRef.current) return;
        setError(describeError(err));
      }
    },
    [client, taskId],
  );

  // 会话的当前 id 走 ref：业务事件到达时读到的是「此刻」激活的会话，不是订阅时抓到的。
  const activeSessionRef = useRef<string | null>(null);
  activeSessionRef.current = session?.session_id ?? null;

  // 业务事件驱动：事实 / 阻塞 / 终端 / 运行有变化时静默重读当前会话（不重建终端连接、
  // 不翻 loading 文案、不改停靠形态，也不绕过 reloadActive 里的绑定核对）。
  useBusinessEvents(() => {
    const active = activeSessionRef.current;
    if (active) void reloadActive(active);
  }, ["fact.", "block.", "terminal.", "run."]);

  // 专注全屏下 Escape 退出——但只在只读时：可写（.terminal--writable）时 ESC
  // 属于终端程序（vim / claude / codex 都用它），界面绝不截走。
  useEffect(() => {
    if (mode !== "focus" || !session) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      const dock = dockRef.current;
      if (dock && dock.querySelector(".terminal--writable")) return;
      // 有模态层（如解除阻塞弹窗）开着时，Escape 先归模态层。
      if (typeof document !== "undefined" && document.querySelector('[role="dialog"][aria-modal="true"]')) return;
      setShowStatus(false);
      setMode("bottom");
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, [mode, session]);

  // ------------------------------------------------------ 可拖拽分隔条（比例）

  /** 拖拽右侧分屏宽度：pointermove 实时改比例，pointerup 才提交并触发 xterm 适配。 */
  const onPointerDownRight = useCallback(
    (event: ReactPointerEvent<HTMLDivElement>) => {
      if (typeof event.preventDefault === "function") event.preventDefault();
      const rect = wrapRef.current?.getBoundingClientRect();
      const size = rect && rect.width > 0 ? rect.width : 1000;
      const startX = event.clientX;
      const startPct = rightPct;
      let latest = startPct;
      const move = (ev: PointerEvent) => {
        latest = clampNumber(startPct + ((startX - ev.clientX) / size) * 100, RIGHT_PCT_MIN, RIGHT_PCT_MAX);
        setRightPct(latest);
      };
      const up = () => {
        if (typeof window !== "undefined") {
          window.removeEventListener("pointermove", move);
          window.removeEventListener("pointerup", up);
        }
        writeStoredNumber(RIGHT_PCT_KEY, latest);
        setRefitKey((n) => n + 1);
      };
      if (typeof window !== "undefined") {
        window.addEventListener("pointermove", move);
        window.addEventListener("pointerup", up);
      }
    },
    [rightPct],
  );

  /** 拖拽底部停靠高度：向上拖变高，向下拖变矮，240–680px。 */
  const onPointerDownBottom = useCallback(
    (event: ReactPointerEvent<HTMLDivElement>) => {
      if (typeof event.preventDefault === "function") event.preventDefault();
      const startY = event.clientY;
      const startPx = bottomPx;
      let latest = startPx;
      const move = (ev: PointerEvent) => {
        latest = clampNumber(startPx + (startY - ev.clientY), BOTTOM_PX_MIN, BOTTOM_PX_MAX);
        setBottomPx(latest);
      };
      const up = () => {
        if (typeof window !== "undefined") {
          window.removeEventListener("pointermove", move);
          window.removeEventListener("pointerup", up);
        }
        writeStoredNumber(BOTTOM_PX_KEY, latest);
        setRefitKey((n) => n + 1);
      };
      if (typeof window !== "undefined") {
        window.addEventListener("pointermove", move);
        window.addEventListener("pointerup", up);
      }
    },
    [bottomPx],
  );

  const commitRightPct = useCallback((next: number) => {
    const clamped = clampNumber(next, RIGHT_PCT_MIN, RIGHT_PCT_MAX);
    setRightPct(clamped);
    writeStoredNumber(RIGHT_PCT_KEY, clamped);
    setRefitKey((n) => n + 1);
  }, []);

  const commitBottomPx = useCallback((next: number) => {
    const clamped = clampNumber(next, BOTTOM_PX_MIN, BOTTOM_PX_MAX);
    setBottomPx(clamped);
    writeStoredNumber(BOTTOM_PX_KEY, clamped);
    setRefitKey((n) => n + 1);
  }, []);

  const onKeyDownRight = useCallback(
    (event: ReactKeyboardEvent<HTMLDivElement>) => {
      if (event.key === "ArrowLeft") {
        event.preventDefault();
        commitRightPct(rightPct + RIGHT_PCT_STEP);
      } else if (event.key === "ArrowRight") {
        event.preventDefault();
        commitRightPct(rightPct - RIGHT_PCT_STEP);
      } else if (event.key === "Home") {
        event.preventDefault();
        commitRightPct(RIGHT_PCT_MIN);
      } else if (event.key === "End") {
        event.preventDefault();
        commitRightPct(RIGHT_PCT_MAX);
      }
    },
    [commitRightPct, rightPct],
  );

  const onKeyDownBottom = useCallback(
    (event: ReactKeyboardEvent<HTMLDivElement>) => {
      if (event.key === "ArrowUp") {
        event.preventDefault();
        commitBottomPx(bottomPx + BOTTOM_PX_STEP);
      } else if (event.key === "ArrowDown") {
        event.preventDefault();
        commitBottomPx(bottomPx - BOTTOM_PX_STEP);
      } else if (event.key === "Home") {
        event.preventDefault();
        commitBottomPx(BOTTOM_PX_MIN);
      } else if (event.key === "End") {
        event.preventDefault();
        commitBottomPx(BOTTOM_PX_MAX);
      }
    },
    [bottomPx, commitBottomPx],
  );

  /** 切停靠形态：离开专注全屏就把状态面板收回，下次进入仍是收起的。 */
  const chooseMode = useCallback((next: DockMode) => {
    setMode(next);
    if (next !== "focus") setShowStatus(false);
  }, []);

  const minimized = mode === "minimized";
  const focused = mode === "focus";
  // 折叠只藏状态详情（顶条改显紧凑的四格状态与待处理阻塞徽标）；专注全屏下
  // 状态面板默认收起，由顶条「显示状态」按钮呼出。两种形态都不卸载终端。
  const showStatusPanel = minimized ? false : focused ? showStatus : true;

  const pendingBlocks = (session?.blocks ?? []).filter((b) => b.pending);
  const resolvedBlocks = (session?.blocks ?? []).filter((b) => !b.pending);
  // 折叠顶条的待处理阻塞数：以本会话重新读到的阻塞列表为准，列表还没到手时
  // 退回会话视图里服务端给的 pending_blocks（不把「未知」说成 0）。
  const pendingCount = Math.max(pendingBlocks.length, session?.pending_blocks ?? 0);
  const canMarkRead = typeof client.markBlockRead === "function";
  const canResolve = typeof client.resolveBlock === "function";

  const dockClass = [
    "terminal-dock",
    minimized ? "terminal-dock--minimized" : "",
    focused ? "terminal-dock--focus" : "",
  ]
    .filter(Boolean)
    .join(" ");

  // 右侧分屏用百分比列宽，底部停靠用像素高度；折叠与专注全屏不显示拖拽条。
  const wrapperStyle: CSSProperties | undefined =
    session && mode === "right"
      ? { gridTemplateColumns: `minmax(0, 1fr) 10px minmax(0, ${rightPct}%)` }
      : undefined;
  const dockStyle: CSSProperties | undefined =
    session && mode === "bottom" ? { height: bottomPx } : undefined;

  return (
    <div
      ref={wrapRef}
      className={`workbench-with-dock${mode === "right" ? " workbench-with-dock--right" : ""}`}
      data-dock-mode={mode}
      style={wrapperStyle}
    >
      <div className="workbench-with-dock__main" style={{ minWidth: 0 }}>
        {children}
      </div>

      {session && mode === "right" && (
        <div
          role="separator"
          aria-orientation="vertical"
          aria-label="调整终端宽度"
          aria-valuemin={RIGHT_PCT_MIN}
          aria-valuemax={RIGHT_PCT_MAX}
          aria-valuenow={rightPct}
          tabIndex={0}
          className="dock-gutter dock-gutter--vertical"
          style={GUTTER_HIT_VERTICAL}
          onPointerDown={onPointerDownRight}
          onKeyDown={onKeyDownRight}
        >
          <DockGutterButtons
            vertical
            steps={[
              {
                text: "收窄",
                ariaLabel: "收窄终端宽度（分隔条右移）",
                onClick: () => commitRightPct(rightPct - RIGHT_PCT_STEP),
              },
              {
                text: "放宽",
                ariaLabel: "放宽终端宽度（分隔条左移）",
                onClick: () => commitRightPct(rightPct + RIGHT_PCT_STEP),
              },
            ]}
          />
        </div>
      )}

      {session && mode === "bottom" && (
        <div
          role="separator"
          aria-orientation="horizontal"
          aria-label="调整终端高度"
          aria-valuemin={BOTTOM_PX_MIN}
          aria-valuemax={BOTTOM_PX_MAX}
          aria-valuenow={bottomPx}
          tabIndex={0}
          className="dock-gutter dock-gutter--horizontal"
          style={GUTTER_HIT_HORIZONTAL}
          onPointerDown={onPointerDownBottom}
          onKeyDown={onKeyDownBottom}
        >
          <DockGutterButtons
            steps={[
              {
                text: "收窄",
                ariaLabel: "收窄终端高度（分隔条下移）",
                onClick: () => commitBottomPx(bottomPx - BOTTOM_PX_STEP),
              },
              {
                text: "放宽",
                ariaLabel: "放宽终端高度（分隔条上移）",
                onClick: () => commitBottomPx(bottomPx + BOTTOM_PX_STEP),
              },
            ]}
          />
        </div>
      )}

      {session ? (
        <aside ref={dockRef} className={dockClass} aria-label="常驻终端停靠栏" style={dockStyle}>
          <div className="terminal-dock__toolbar" role="group" aria-label="终端停靠位置">
            {DOCK_MODES.map((item) => {
              const active = mode === item.key;
              return (
                <button
                  key={item.key}
                  type="button"
                  className={`terminal__button${active ? " terminal__button--active" : ""}`}
                  aria-pressed={active}
                  title={item.label}
                  onClick={() => chooseMode(item.key)}
                >
                  {item.icon}
                  <span>{item.label}</span>
                </button>
              );
            })}
            {focused && (
              <button
                type="button"
                className="terminal__button"
                aria-expanded={showStatus}
                title={showStatus ? "隐藏终端状态与阻塞" : "显示终端状态与阻塞"}
                onClick={() => setShowStatus((value) => !value)}
              >
                <span>{showStatus ? "隐藏状态" : "显示状态"}</span>
              </button>
            )}
            {focused && (
              <button
                type="button"
                className="terminal__button"
                title="退出停靠全屏"
                onClick={() => chooseMode("bottom")}
              >
                <IconArrowsIn size={13} />
                <span>退出停靠全屏</span>
              </button>
            )}
          </div>

          {minimized && (
            <div
              className="terminal-dock__summary"
              style={{
                display: "flex",
                alignItems: "center",
                flexWrap: "wrap",
                gap: "6px 10px",
                padding: "6px 10px",
                borderBottom: "1px solid var(--terminal-rule)",
                background: "var(--terminal-bg)",
                color: "var(--terminal-ink)",
                fontSize: 12.5,
              }}
            >
              <span
                className={`tick tick--${processTick(session)}`}
                aria-hidden="true"
              />
              <span>{session.display_name}</span>
              <FactsSummary facts={session.facts} />
              <span
                className={`badge${pendingCount > 0 ? " badge--danger" : ""}`}
                title={
                  pendingCount > 0 ? `待处理阻塞 ${pendingCount} 条` : "没有待处理阻塞"
                }
              >
                {pendingCount > 0 ? `待处理阻塞 ${pendingCount}` : "无待处理阻塞"}
              </span>
            </div>
          )}

          {siblings.length > 1 && (
            <div className="chip-row" role="group" aria-label="本任务的终端会话" style={{ padding: "6px 10px" }}>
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
                    <span
                      className={`tick tick--${processTick(item)}`}
                      aria-hidden="true"
                    />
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

          <TerminalPane
            key={session.session_id}
            client={client}
            sessionId={session.session_id}
            displayName={session.display_name}
            control={session.control}
            automaticInput={false}
            refitKey={refitKey}
          />

          <div
            className="terminal-dock__status"
            aria-label="终端状态与阻塞"
            style={
              showStatusPanel
                ? {
                    display: "flex",
                    flexDirection: "column",
                    gap: 12,
                    padding: "12px 14px",
                    background: "var(--surface-card)",
                    color: "var(--text-primary)",
                    borderTop: "1px solid var(--terminal-rule)",
                    ...(focused ? { maxHeight: "42vh", overflowY: "auto" } : null),
                  }
                : { display: "none" }
            }
          >
            <section className="section" aria-label="四类状态">
              <h3 className="section__title">四类状态</h3>
              <FactsBlock facts={session.facts} />
              <p className="label" style={{ marginTop: 8, maxWidth: "40ch" }}>
                连接、进程、Agent 与交付分别记录：任何一项都不足以说明交付已通过。
              </p>
            </section>

            <section className="section" aria-label="阻塞">
              <h3 className="section__title">阻塞</h3>
              {pendingBlocks.length === 0 && resolvedBlocks.length === 0 && (
                <p className="label">这个终端目前没有阻塞记录。</p>
              )}
              {pendingBlocks.length > 0 && (
                <ul className="items">
                  {pendingBlocks.map((block) => (
                    <li className="items__row" key={block.block_id}>
                      <span
                        className={`tick tick--${block.state === "read" ? "pending" : "blocked"}`}
                        aria-hidden="true"
                      />
                      <span className="items__text">
                        {block.kind}
                        {block.detail ? ` — ${block.detail}` : ""}
                        {block.occurrence_no > 1 && (
                          <span className="label mono"> · 第 {block.occurrence_no} 次发生</span>
                        )}
                      </span>
                      <span className="items__method">
                        {block.state === "read" ? "已读，仍在待处理" : "未读"}
                      </span>
                      {canMarkRead && (
                        <button
                          type="button"
                          className="button button--sm button--quiet"
                          disabled={block.state === "read" || blockAction.busy}
                          onClick={() => {
                            const active = session.session_id;
                            const target = block.block_id;
                            void blockAction.run(async () => {
                              await client.markBlockRead(active, target);
                              await reloadActive(active);
                              props.onPendingBlocksChanged?.();
                            });
                          }}
                        >
                          {block.state === "read" ? "已读" : "标记已读"}
                        </button>
                      )}
                      {canResolve && (
                        <button
                          type="button"
                          className="button button--sm"
                          onClick={() => {
                            blockAction.clear();
                            setResolveTarget(block);
                          }}
                        >
                          解除阻塞
                        </button>
                      )}
                    </li>
                  ))}
                </ul>
              )}
              {resolvedBlocks.length > 0 && (
                <p className="label" style={{ marginTop: 10 }}>
                  已解除 {resolvedBlocks.length} 条，保留在历史里。
                </p>
              )}
            </section>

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
                onClick={() => void reloadActive(session.session_id)}
              >
                刷新状态
              </button>
            </section>
          </div>
        </aside>
      ) : (
        <div className="empty" aria-label="常驻终端停靠栏">
          <strong>这个任务还没有终端会话</strong>
          运行建立后，终端、四类状态与阻塞会出现在这里。
        </div>
      )}

      {error && (
        <p role="alert" className="alert" style={{ gridColumn: "1 / -1" }}>
          {error}
        </p>
      )}

      <BlockResolveDialog
        open={resolveTarget !== null}
        subtitle={
          resolveTarget
            ? `${resolveTarget.kind}${resolveTarget.detail ? ` — ${resolveTarget.detail}` : ""}${
                resolveTarget.occurrence_no > 1 ? ` · 第 ${resolveTarget.occurrence_no} 次发生` : ""
              }`
            : undefined
        }
        detail={resolveTarget?.detail}
        busy={blockAction.busy}
        error={blockAction.error}
        onClose={() => {
          if (blockAction.busy) return;
          blockAction.clear();
          setResolveTarget(null);
        }}
        onConfirm={(reason) => {
          if (!resolveTarget || !session) return;
          const active = session.session_id;
          const target = resolveTarget.block_id;
          void blockAction.run(async () => {
            await client.resolveBlock(active, target, reason);
            setResolveTarget(null);
            await reloadActive(active);
            props.onPendingBlocksChanged?.();
          });
        }}
      />
    </div>
  );
}

type GutterStep = {
  /** 可见文字；aria-label 必须原样包含它（WCAG 2.5.3 Label in Name）。 */
  text: string;
  /** 带方向的完整可访问名，例如「收窄终端宽度（分隔条右移）」。 */
  ariaLabel: string;
  onClick: () => void;
};

/**
 * DockGutterButtons 给分隔条补一对「收窄 / 放宽」按钮：不靠拖拽、单指针点按就能
 * 调整尺寸（WCAG 2.2 · 2.5.7 Dragging Movements），步进与键盘方向键完全一致。
 * 按钮自己吃掉 pointerdown，免得按一下就被当成开始拖拽。
 */
function DockGutterButtons(props: { vertical?: boolean; steps: [GutterStep, GutterStep] }): JSX.Element {
  return (
    <div
      style={{
        position: "absolute",
        inset: 0,
        display: "flex",
        flexDirection: props.vertical ? "column" : "row",
        alignItems: "center",
        justifyContent: "center",
        gap: 4,
        pointerEvents: "none",
      }}
    >
      {props.steps.map((step) => (
        <button
          key={step.text}
          type="button"
          className="terminal__button terminal__button--view"
          aria-label={step.ariaLabel}
          title={step.ariaLabel}
          style={{
            pointerEvents: "auto",
            boxSizing: "border-box",
            width: 24,
            height: 24,
            minWidth: 24,
            minHeight: 24,
            padding: 0,
            fontSize: 11,
            lineHeight: 1,
            color: "var(--text-primary)",
            background: "var(--surface-card)",
            borderColor: "var(--border-strong)",
          }}
          onPointerDown={(event) => event.stopPropagation()}
          onClick={(event) => {
            event.stopPropagation();
            step.onClick();
          }}
        >
          {step.text}
        </button>
      ))}
    </div>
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
