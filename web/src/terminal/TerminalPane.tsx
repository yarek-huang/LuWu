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

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";

import type { LuWuClient } from "../api/client";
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
};

type Notice = { kind: "info" | "refused"; text: string };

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
  // connection_id 一个会话一个：换了会话就是另一条连接，旧连接号不再复用，
  // 服务端也就不会把上一条连接的写权算到这一条头上。
  const connectionId = useMemo(() => `conn-${Math.random().toString(36).slice(2, 10)}`, [sessionId]);

  const [status, setStatus] = useState<ConnectionStatus>("connecting");
  const [state, setState] = useState<ControlState>({
    writable: false,
    controlEpoch: control.control_epoch,
    connectionId,
  });
  // 面板一挂上就在取票、开连接：这时说「正在连接」，不假装已经是只读。
  const [notice, setNotice] = useState<Notice>(connectingNotice);
  const [busy, setBusy] = useState(false);
  // 换会话那一帧里上一条连接的写权还没被清掉：连接号对不上就按只读看
  // （服务端会把我们送上去的 connection_id 原样回报回来，见 attached）。
  const live = state.connectionId === connectionId ? state : { writable: false, controlEpoch: 0, connectionId };

  // xterm 实例：字节按序写入，写完后才 ack 给服务端。
  useEffect(() => {
    const host = hostRef.current;
    if (!host) return;
    const term = new Terminal({
      fontFamily: '"SFMono-Regular", Menlo, Consolas, "PingFang SC", monospace',
      fontSize: 13,
      lineHeight: 1.25,
      cursorBlink: false,
      disableStdin: true,
      convertEol: false,
      theme: {
        background: "#111823",
        foreground: "#e8e2ce",
        cursor: "#e8e2ce",
        selectionBackground: "#2b3a55",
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

    const conn = new TerminalConnection(
      {
        sessionId,
        connectionId,
        ticketFetcher: async () => {
          const ticket = await client.terminalTicket(sessionId);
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
        setNotice({ kind: "refused", text: "当前是只读，接管输入后才能输入。" });
      }
    });
    const resizeSub = term.onResize(({ cols, rows }) => conn.sendResize(cols, rows));

    // 一条新连接从只读开始：上一条连接的写权、epoch、状态与那句通知都不带过来。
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
      setBusy(true);
      try {
        const grant = await client.takeControl(
          sessionId,
          connectionId,
          live.controlEpoch || control.control_epoch,
          takeover,
        );
        connRef.current?.applyControl({
          writable: true,
          controlEpoch: grant.control_epoch,
          expiresAt: grant.expires_at,
        });
        setNotice({ kind: "info", text: `${grant.note}。现在可以输入。` });
      } catch (err) {
        const failure = err as { error?: { code?: string; message?: string } };
        setNotice({
          kind: "refused",
          text: `${failure.error?.message ?? "接管失败"}（${failure.error?.code ?? "ERROR"}）`,
        });
      } finally {
        setBusy(false);
      }
    },
    [client, connectionId, control.control_epoch, live.controlEpoch, sessionId],
  );

  const release = useCallback(async () => {
    setBusy(true);
    try {
      await client.releaseControl(sessionId, connectionId);
      connRef.current?.applyControl({ writable: false, controlEpoch: 0, expiresAt: undefined });
      setNotice({ kind: "info", text: "已释放输入权，回到只读。" });
    } catch (err) {
      const failure = err as { error?: { message?: string } };
      setNotice({ kind: "refused", text: failure.error?.message ?? "释放失败" });
    } finally {
      setBusy(false);
    }
  }, [client, connectionId, sessionId]);

  const reconnect = useCallback(() => {
    // 手动重试：一次全新附加，从只读开始；这里不自动重连，也不重放。
    // 失败与超时由连接报告成一句可读的错误。
    void connRef.current?.connect();
  }, []);

  const writable = live.writable && status === "writable";

  return (
    <section className="section" aria-label="终端">
      <div className="terminal">
        <div className="terminal__bar">
          <div className="terminal__who">
            <span className="tick tick--ok" aria-hidden="true" />
            <span>{displayName}</span>
            <span className={`terminal__mode${writable ? " terminal__mode--writable" : ""}`}>
              {writable ? `可写 · epoch ${live.controlEpoch}` : "只读"}
            </span>
          </div>
          <div className="terminal__actions">
            <button
              type="button"
              className="terminal__button"
              onClick={() => void takeControl(false)}
              disabled={busy || writable || live.controlEpoch === 0}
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
        <div
          className={`terminal__notice${notice.kind === "refused" ? " terminal__notice--refused" : ""}`}
          role="status"
        >
          {notice.text}
        </div>
      </div>
    </section>
  );
}

function wsOrigin(): string {
  if (typeof window === "undefined") return "ws://127.0.0.1";
  const proto = window.location.protocol === "https:" ? "wss:" : "ws:";
  return `${proto}//${window.location.host}`;
}
