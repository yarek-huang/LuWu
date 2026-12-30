// 终端面板：xterm.js 生命周期与输入权边界。
//
// 面板自己不做授权判断——每一帧输入都走 TerminalConnection，只读时不发送；
// 接管由用户点「接管输入」触发，成功后服务端给出新 epoch。断线重连拿的是一次
// 新的重绘，界面会说明这不是完整日志。
//
// 面板自己也不计时：连接从取票到附加的总上限在 TerminalConnection 里。这里只把
// 超时当成一句可读的错误显示出来，并让「重新连接」重新可点——不自动重连，也不
// 重放断线前的输出与输入。写 xterm 的回调带着本次附加的代号，卸载或换了连接之后
// 迟到的回调一律不再 ack。
//
// 接管/释放的应答同样带身份：发出时记下「哪一条连接（实例）、哪一轮附加（epoch）、
// 第几次请求」，回来时三者有一个变了就不作数——旧授权不会写进新连接，断线也不会
// 自动得到授权。每一次手动重试换一个新的 connection_id，服务端就不会把上一条连接
// 的写权算到这一条头上。

import { useCallback, useEffect, useRef, useState } from "react";
import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";

import type { LuWuClient } from "../api/client";
import { describeError } from "../features/ui/controls";
import {
  TerminalConnection,
  type ConnectionStatus,
  type SocketLike,
} from "./connection";
import type { ControlState } from "./protocol";

export type TerminalPaneProps = {
  client: LuWuClient;
  sessionId: string;
  displayName: string;
  /** 服务端当前控制状态，用于显示与接管时的 expected_epoch。 */
  control: { writable: boolean; control_epoch: number; connection_id?: string };
  /** 终端是否确认过自动答复能力。 */
  automaticInput?: boolean;
  now?: () => number;
  /** 测试注入点：替换真实 WebSocket。 */
  socketFactory?: (url: string) => SocketLike;
  /**
   * 停靠栏尺寸变化后递增，让 xterm 重新适配列宽行数；绝不通过换 key 重挂面板
   * （那会断开 WebSocket 与 epoch）。
   */
  refitKey?: number;
};

type Notice = {
  kind: "info" | "refused";
  text: string;
  /** 可选跟进动作（如只读输入被拒时的「立即接管输入」）；绝不自动执行，必须用户点击。 */
  action?: { label: string; run: () => void };
};

/** 视口高度档位：标准 380px / 加高 560px / 专注全屏（固定覆盖层）。 */
type Viewport = "standard" | "tall" | "focus";

const VIEWPORTS: { key: Viewport; label: string }[] = [
  { key: "standard", label: "标准" },
  { key: "tall", label: "加高" },
  { key: "focus", label: "专注全屏" },
];

// 几句固定的通知：说的是同一件事，就用同一个对象——重复设成同一句不会重渲染，
// 也就不会重复通知。
const connectingNotice: Notice = { kind: "info", text: "正在连接终端……" };
const readOnlyNotice: Notice = { kind: "info", text: "只读：先看，需要输入时再接管。" };
const redrawNotice: Notice = {
  kind: "info",
  text: "重绘：缓冲已丢弃部分历史，下面是当前画面，不是完整日志。",
};
const closedNotice: Notice = {
  kind: "info",
  text: "连接已断开。重新连接只取一次新的画面，不重放断线前的输出与输入。",
};

// 读屏镜像（#73 P1-07）：xterm 画布不进无障碍树，这里旁路记下最近若干行可读文本，
// 放进 aria-live 区域播报。不改连接、epoch 与接管逻辑，只读这些字节的副本。
const MIRROR_MAX_LINES = 20;
const MIRROR_MAX_CHARS = 2000;
const MIRROR_BUF_CHARS = 8000;

// CSI（ESC [ … 终止字节）、OSC（ESC ] … BEL / ST）与其它两字节转义序列。
const ANSI_SEQUENCE = /\u001b\][^\u0007\u001b]*(?:\u0007|\u001b\\)|\u001b\[[0-?]*[ -/]*[@-~]|\u001b[@-Z\\-_]/g;

/** stripAnsiText 剥掉 ANSI 控制序列与控制字符，只留下人能读的文字。 */
function stripAnsiText(raw: string): string {
  return raw
    .replace(ANSI_SEQUENCE, "")
    .replace(/\r\n?/g, "\n")
    .replace(/[\u0000-\u0008\u000b-\u001f\u007f]/g, "");
}

/** tailLines 只保留最近若干行并限制总长，供读屏摘要区播报。 */
function tailLines(buffer: string): string {
  const joined = buffer.split("\n").slice(-MIRROR_MAX_LINES).join("\n").trim();
  return joined.length > MIRROR_MAX_CHARS ? joined.slice(-MIRROR_MAX_CHARS) : joined;
}

/** describeFailure 走统一的 describeError（保留错误码）；信封缺内容时退回通用说明。 */
function describeFailure(err: unknown, fallback: string): string {
  const text = describeError(err).trim();
  return text === "" || text === "[object Object]" ? fallback : text;
}

export function TerminalPane(props: TerminalPaneProps): JSX.Element {
  const { client, sessionId, displayName, control } = props;
  const now = props.now ?? (() => Date.now());
  // 时钟通过 ref 读：调用方默认每次渲染都给一个新函数，若把它放进 effect 依赖，
  // 每次渲染都会重跑 effect、重开连接、再触发状态更新，形成无限循环。
  const nowRef = useRef(now);
  nowRef.current = now;
  // 同理，服务端报的 epoch 也通过 ref 读：它变了只该更新展示，不该重开连接。
  const controlEpochRef = useRef(control.control_epoch);
  controlEpochRef.current = control.control_epoch;

  const hostRef = useRef<HTMLDivElement | null>(null);
  const termRef = useRef<Terminal | null>(null);
  const fitRef = useRef<FitAddon | null>(null);
  const connRef = useRef<TerminalConnection | null>(null);
  // 在途的接管/释放请求的序号：换了连接、断了线、或者又点了一次，旧请求就作废。
  // 它也是一个 ref——请求的应答回来时对比的是「此刻」的那一个，不是渲染时抓到的。
  const requestSeqRef = useRef(0);

  // 每一次「获取连接」都是一条新的连接：换会话是另一条，手动重试也是另一条。
  // connection_id 由浏览器生成、服务端按它记账（见 attached 原样回报），复用旧号
  // 就可能把上一条连接的写权算到这一条头上——所以重试不复用旧号，而是新开一个。
  const [retry, setRetry] = useState(0);
  const [issued, setIssued] = useState(() => ({ sessionId, retry, id: newConnectionId() }));
  if (issued.sessionId !== sessionId || issued.retry !== retry) {
    // 换会话或点了重试：这一帧就换成另一个连接号，下一帧的 effect 按它重建连接。
    setIssued({ sessionId, retry, id: newConnectionId() });
  }
  const connectionId = issued.id;

  const [status, setStatus] = useState<ConnectionStatus>("connecting");
  const [state, setState] = useState<ControlState>({
    writable: false,
    controlEpoch: control.control_epoch,
    connectionId,
  });
  // 面板一挂上就在取票、开连接：这时说「正在连接」，不假装已经是只读。
  const [notice, setNotice] = useState<Notice>(connectingNotice);
  const [busy, setBusy] = useState(false);
  const [viewport, setViewport] = useState<Viewport>("standard");
  // 读屏镜像区的内容：最近若干行去 ANSI 的可读文本（只用于 aria-live，不参与终端逻辑）。
  const [mirror, setMirror] = useState("");
  const mirrorBufRef = useRef("");
  // 换会话那一帧里上一条连接的写权还没被清掉：连接号对不上就按只读看
  // （服务端会把我们送上去的 connection_id 原样回报回来，见 attached）。
  const live: ControlState =
    state.connectionId === connectionId ? state : { writable: false, controlEpoch: 0, connectionId };
  // 接管/释放的回调在 xterm 的事件里被引用；用 ref 指向「此刻」的那一个，
  // 不把 takeControl 塞进建连 effect 的依赖里（那会每次渲染重开连接）。
  const takeControlRef = useRef<(takeover: boolean) => void>(() => undefined);

  // xterm 实例：字节按序写入，写完后才 ack 给服务端。
  useEffect(() => {
    const host = hostRef.current;
    if (!host) return;
    const term = new Terminal({
      fontFamily: '"JetBrains Mono", ui-monospace, "SFMono-Regular", "Menlo", "Consolas", "PingFang SC", monospace',
      fontSize: 13,
      lineHeight: 1.25,
      cursorBlink: false,
      disableStdin: true,
      convertEol: false,
      // 读屏模式：xterm 把缓冲区与辅助文本暴露进无障碍树（#73 P1-07）。
      screenReaderMode: true,
      theme: {
        // 与 styles.css 的 --terminal-* 令牌一致：明暗主题下都是同一块深色专注面。
        background: "#0B101B",
        foreground: "#E6EDF3",
        cursor: "#E6EDF3",
        selectionBackground: "#27344D",
      },
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(host);
    try {
      fit.fit();
    } catch {
      // 没有布局的测试环境里 fit 可能无测量可用，忽略即可。
    }
    termRef.current = term;
    fitRef.current = fit;
    // 卸载（或换会话）之后，xterm 迟到的写入回调一律不再作数。
    let disposed = false;

    // 读屏镜像：解的是一份副本（流式解码跨帧的多字节字符），只更新 aria-live 文本；
    // 换会话 / 重连时清空，免得把上一条会话的输出当成这一条的。
    const mirrorDecoder = new TextDecoder();
    mirrorBufRef.current = "";
    setMirror("");
    const writeMirror = (bytes: Uint8Array, reset: boolean) => {
      if (reset) mirrorBufRef.current = "";
      if (bytes.length > 0) {
        const text = stripAnsiText(mirrorDecoder.decode(bytes, { stream: true }));
        mirrorBufRef.current = reset ? text : mirrorBufRef.current + text;
        if (mirrorBufRef.current.length > MIRROR_BUF_CHARS) {
          mirrorBufRef.current = mirrorBufRef.current.slice(-MIRROR_BUF_CHARS);
        }
      }
      setMirror(tailLines(mirrorBufRef.current));
    };

    const conn = new TerminalConnection(
      {
        sessionId,
        connectionId,
        ticketFetcher: async (signal) => {
          // 取消信道一路交给 fetch：超时、断开或换了连接时，请求本身就被取消，
          // 而不是等它回来再把结果丢掉。
          const ticket = await client.terminalTicket(sessionId, signal);
          return { ticket: ticket.ticket, path: ticket.path };
        },
        wsUrlBuilder: (path) => `${wsOrigin()}${path}`,
        socketFactory: props.socketFactory ?? ((url: string) => new WebSocket(url) as unknown as SocketLike),
        now: () => nowRef.current(),
        automaticInput: () => props.automaticInput === true,
      },
      {
        onScreen: (chunk, historyMissing) => {
          if (disposed) return;
          writeMirror(chunk.bytes, true);
          term.reset();
          if (chunk.bytes.length > 0) {
            // 字节按原样写入 xterm：UTF-8 的多字节序列不会在中间被重编码。
            // 代号取在写入之前：回调迟到（附加已换了一轮）就不会 ack 错的一轮。
            const epoch = conn.attachEpoch;
            term.write(chunk.bytes, () => {
              if (disposed) return;
              conn.ackConsumed(chunk.bytes.length, epoch);
            });
          }
          setNotice(historyMissing ? redrawNotice : readOnlyNotice);
        },
        onOutput: (chunk) => {
          if (disposed) return;
          writeMirror(chunk.bytes, false);
          const epoch = conn.attachEpoch;
          term.write(chunk.bytes, () => {
            if (disposed) return;
            conn.ackConsumed(chunk.bytes.length, epoch);
          });
        },
        onControl: (next) => {
          if (disposed) return;
          setState(next);
        },
        onFacts: () => undefined,
        onRefusal: (code, message) => {
          if (disposed) return;
          setNotice({ kind: "refused", text: `${message}（${code}）` });
        },
        onClosed: () => {
          if (disposed) return;
          setNotice(closedNotice);
        },
        onStatus: (next) => {
          if (disposed) return;
          setStatus(next);
          if (next === "closed") {
            // 断了：在途的接管/释放都不再作数（续上要用户重新接管，断线不会自己
            // 得到旧授权），按钮也立刻回到可点的状态。
            requestSeqRef.current += 1;
            setBusy(false);
          }
          // 连接期间说清楚在等什么：超时会自己变成一句可读的错误。
          if (next === "connecting") setNotice(connectingNotice);
          // 附加成功就把「正在连接」换成只读说明；已经显示的错误与断开说明不动。
          else if (next !== "closed") setNotice((prev) => (prev === connectingNotice ? readOnlyNotice : prev));
        },
      },
    );
    connRef.current = conn;

    // 自动回复（设备属性等）只在可写且服务端确认过能力时才送出；只读窗口不发。
    const dataSub = term.onData((data) => {
      const bytes = new TextEncoder().encode(data);
      if (data.startsWith("\u001b[")) {
        conn.sendAutoReply(bytes);
        return;
      }
      const sent = conn.sendInput(bytes);
      if (!sent) {
        // 只读被拒：给出「立即接管输入」按钮，但绝不自动接管——仍要用户显式点击。
        setNotice({
          kind: "refused",
          text: "当前是只读，接管输入后才能输入。",
          action: { label: "立即接管输入", run: () => void takeControlRef.current(false) },
        });
      }
    });
    const resizeSub = term.onResize(({ cols, rows }) => conn.sendResize(cols, rows));

    // 一条新连接从只读开始：上一条连接的写权、epoch、状态与那句通知都不带过来。
    // 在途的接管/释放也一并作废：它们的应答回来时已经对不上这一条连接了。
    requestSeqRef.current += 1;
    setBusy(false);
    setState({ writable: false, controlEpoch: controlEpochRef.current, connectionId });
    setStatus("connecting");
    setNotice(connectingNotice);

    // connect 不抛出：取票失败、socket 出错与超时都经 onRefusal 报告一次。
    void conn.connect();

    return () => {
      disposed = true;
      dataSub.dispose();
      resizeSub.dispose();
      // 断开即作废在途的取票与附加：迟到的票据与 socket 事件都不会再进来，
      // 也不会因为卸载而报超时。
      conn.disconnect();
      term.dispose();
      termRef.current = null;
      connRef.current = null;
    };
    // sessionId 变了就是另一个终端：重新建立连接。时钟走 ref，不在这里。
  }, [client, sessionId, connectionId, props.socketFactory, props.automaticInput]);

  const takeControl = useCallback(
    async (takeover: boolean) => {
      const conn = connRef.current;
      if (!conn) return;
      if (conn.connectionStatus === "closed") {
        // 断线之后不替用户续授权：断线拿不回旧授权，要用户先「重新连接」。
        setNotice({ kind: "refused", text: "连接已断开：点「重新连接」拿到新的连接后再接管输入。" });
        return;
      }
      // 发出时记下这一条连接、这一轮附加与这一次请求：应答回来时三者有一个变了，
      // 它就属于已经作废的一轮。
      const sent: SentRequest = { conn, attachEpoch: conn.attachEpoch, seq: (requestSeqRef.current += 1) };
      const current = (): boolean => stillLive(sent, connRef.current, requestSeqRef.current);
      setBusy(true);
      try {
        const grant = await client.takeControl(sessionId, connectionId, live.controlEpoch, takeover);
        // 迟到的旧授权：连接或附加已经换了，绝不写进新的一轮。
        if (!current()) return;
        conn.applyControl({
          writable: true,
          controlEpoch: grant.control_epoch,
          expiresAt: grant.expires_at,
        });
        setNotice({ kind: "info", text: `${grant.note}。现在可以输入。` });
      } catch (err) {
        if (!current()) return;
        setNotice({ kind: "refused", text: describeFailure(err, "接管失败") });
      } finally {
        // 只有还是最后一次请求才由它复位 busy：换连接那一帧已经复位过了。
        if (requestSeqRef.current === sent.seq) setBusy(false);
      }
    },
    [client, connectionId, control.control_epoch, live.controlEpoch, sessionId],
  );
  takeControlRef.current = (takeover: boolean) => void takeControl(takeover);

  const release = useCallback(async () => {
    const conn = connRef.current;
    if (!conn) return;
    const sent: SentRequest = { conn, attachEpoch: conn.attachEpoch, seq: (requestSeqRef.current += 1) };
    const current = (): boolean => stillLive(sent, connRef.current, requestSeqRef.current);
    setBusy(true);
    try {
      await client.releaseControl(sessionId, connectionId);
      // 迟到的释放应答同样不作数：它说的是上一条连接的那一轮授权。
      if (!current()) return;
      conn.applyControl({ writable: false, controlEpoch: 0, expiresAt: undefined });
      setNotice({ kind: "info", text: "已释放输入权，回到只读。" });
    } catch (err) {
      if (!current()) return;
      setNotice({ kind: "refused", text: describeFailure(err, "释放失败") });
    } finally {
      if (requestSeqRef.current === sent.seq) setBusy(false);
    }
  }, [client, connectionId, sessionId]);

  const reconnect = useCallback(() => {
    // 手动重试：换一个新的连接号，一次全新附加，从只读开始；这里不自动重连，也不
    // 重放。换号是必要的——服务端按 connection_id 记账，复用旧号可能让旧授权落到
    // 这条新连接上。失败与超时由连接报告成一句可读的错误。
    setRetry((n) => n + 1);
  }, []);

  const writable = live.writable && status === "writable";
  // #95：已收到服务端 attached 控制帧（状态离开 connecting 且未断开）才允许接管。
  // 全新终端从未被接管过，服务端报的 epoch 就是 0（TakeControl 也按 expectedEpoch=0 授权），
  // 不能再拿 epoch===0 当禁用条件；这里只看「控制帧到了没有」。
  const controlObserved = status === "read_only" || status === "writable";

  // 读屏聚焦到终端的隐藏输入框时，说清这是哪个会话、现在是只读还是可写（#73 P1-07）。
  useEffect(() => {
    const textarea = hostRef.current?.querySelector(".xterm-helper-textarea");
    if (!textarea) return;
    textarea.setAttribute("aria-label", `终端会话 ${displayName}，${writable ? "可写" : "只读"}`);
  }, [displayName, writable, connectionId]);

  // 每次切换视口档位都重新量一次：xterm 只在布局变化后才知道新的 cols/rows。
  useEffect(() => {
    try {
      fitRef.current?.fit();
    } catch {
      // 布局尚未就绪（或测试环境无测量）时忽略，下一次切换再试。
    }
  }, [viewport]);

  // 停靠栏分隔条拖动 / 键盘调节后，refitKey 变化只重新 fit 一次；不重建连接。
  useEffect(() => {
    try {
      fitRef.current?.fit();
    } catch {
      // 布局尚未就绪时忽略，下一次尺寸变化再试。
    }
  }, [props.refitKey]);

  // 专注全屏下 Escape 退出——但只在只读时：可写时 ESC 属于终端程序
  // （vim / claude / codex 都用它），界面不能截走。
  useEffect(() => {
    if (viewport !== "focus") return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      if (writable) return;
      setViewport("standard");
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, [viewport, writable]);

  return (
    <section className="section" aria-label="终端">
      <div
        className={`terminal terminal--${viewport}${writable ? " terminal--writable" : ""}${
          notice.kind === "refused" ? " terminal--refused" : ""
        }`}
      >
        <div className="terminal__bar">
          <div className="terminal__who">
            <span
              className={`tick ${writable ? "tick--ok" : "tick--readonly"}`}
              aria-hidden="true"
            />
            <span>{displayName}</span>
            <span
              className={`terminal__mode${writable ? " terminal__mode--writable" : " terminal__mode--readonly"}`}
            >
              {writable ? `可写 · epoch ${live.controlEpoch}` : "只读"}
            </span>
            {writable && typeof live.expiresAt === "number" && live.expiresAt > 0 && (
              <span className="terminal__expiry label">{`输入权 ${clockOf(live.expiresAt)} 到期`}</span>
            )}
          </div>
          <div className="terminal__view" role="group" aria-label="视口高度">
            {VIEWPORTS.map((option) => (
              <button
                key={option.key}
                type="button"
                className={`terminal__button terminal__button--view${
                  viewport === option.key ? " terminal__button--active" : ""
                }`}
                aria-pressed={viewport === option.key}
                onClick={() => setViewport(option.key)}
              >
                {option.label}
              </button>
            ))}
            {viewport === "focus" && (
              <button
                type="button"
                className="terminal__button"
                onClick={() => setViewport("standard")}
              >
                退出全屏
              </button>
            )}
          </div>
          <div className="terminal__actions">
            <button
              type="button"
              className="terminal__button"
              onClick={() => void takeControl(false)}
              disabled={busy || writable || !controlObserved}
            >
              接管输入
            </button>
            <button
              type="button"
              className="terminal__button"
              onClick={() => void takeControl(true)}
              disabled={busy || writable}
            >
              强制接管
            </button>
            <button
              type="button"
              className="terminal__button"
              onClick={() => void release()}
              disabled={busy || !writable}
            >
              释放输入权
            </button>
            <button
              type="button"
              className="terminal__button"
              onClick={reconnect}
              disabled={busy || status === "connecting"}
            >
              重新连接
            </button>
          </div>
        </div>
        <div className="terminal__surface" ref={hostRef} />
        {/* 读屏镜像：xterm 画布不进无障碍树，这里播报最近若干行可读输出（#73 P1-07）。 */}
        <div
          className="sr-only"
          role="log"
          aria-live="polite"
          aria-atomic="false"
          aria-label="终端最近输出"
        >
          {mirror}
        </div>
        <div
          className={`terminal__notice${notice.kind === "refused" ? " terminal__notice--refused" : ""}`}
          role="status"
        >
          <span>{notice.text}</span>
          {notice.action && (
            <button
              type="button"
              className="button button--sm terminal__notice-action"
              disabled={busy || writable}
              onClick={() => notice.action?.run()}
            >
              {notice.action.label}
            </button>
          )}
        </div>
      </div>
    </section>
  );
}

/** clockOf 把到期时间戳（毫秒）显示成本地 HH:mm。 */
function clockOf(ms: number): string {
  const d = new Date(ms);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function wsOrigin(): string {
  if (typeof window === "undefined") return "ws://127.0.0.1";
  const proto = window.location.protocol === "https:" ? "wss:" : "ws:";
  return `${proto}//${window.location.host}`;
}

/** SentRequest 是一次接管/释放发出时的身份：哪一条连接、哪一轮附加、第几次请求。 */
type SentRequest = { conn: TerminalConnection; attachEpoch: number; seq: number };

/**
 * stillLive 回答一次接管/释放的应答还算不算数：连接实例要是当前那一条、附加代号
 * 要是发出时的那一轮、请求序号要是最后一次，而且这条连接还没断。
 *
 * 任何一条不成立，回来的授权都属于已经作废的一轮：不写进新的一条连接，不顶掉这
 * 一轮的通知，也不让 busy 卡在一个已经没人等的请求上。
 */
function stillLive(sent: SentRequest, current: TerminalConnection | null, latestSeq: number): boolean {
  return (
    current === sent.conn &&
    sent.conn.attachEpoch === sent.attachEpoch &&
    sent.conn.connectionStatus !== "closed" &&
    latestSeq === sent.seq
  );
}

/** newConnectionId 每次获取连接新开一个连接号：旧号不复用，服务端就不会认错人。 */
function newConnectionId(): string {
  return `conn-${Math.random().toString(36).slice(2, 10)}`;
}
