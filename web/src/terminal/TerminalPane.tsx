// 终端面板：xterm.js 生命周期与输入权边界。
//
// 面板自己不做授权判断——每一帧输入都走 TerminalConnection，只读时不发送；
// 接管由用户点「接管输入」触发，成功后服务端给出新 epoch。断线重连拿的是一次
// 新的重绘，界面会说明这不是完整日志。

import { useCallback, useEffect, useRef, useState } from "react";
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

export function TerminalPane(props: TerminalPaneProps): JSX.Element {
  const { client, sessionId, displayName, control } = props;
  const now = props.now ?? (() => Date.now());
  // 时钟通过 ref 读：调用方默认每次渲染都给一个新函数，若把它放进 effect 依赖，
  // 每次渲染都会重跑 effect、重开连接、再触发状态更新，形成无限循环。
  const nowRef = useRef(now);
  nowRef.current = now;

  const hostRef = useRef<HTMLDivElement | null>(null);
  const termRef = useRef<Terminal | null>(null);
  const fitRef = useRef<FitAddon | null>(null);
  const connRef = useRef<TerminalConnection | null>(null);
  const connectionIdRef = useRef<string>(`conn-${Math.random().toString(36).slice(2, 10)}`);

  const [status, setStatus] = useState<ConnectionStatus>("connecting");
  const [state, setState] = useState<ControlState>({
    writable: false,
    controlEpoch: control.control_epoch,
    connectionId: connectionIdRef.current,
  });
  const [notice, setNotice] = useState<Notice>({
    kind: "info",
    text: "只读：先看，需要输入时再接管。",
  });
  const [busy, setBusy] = useState(false);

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

    const conn = new TerminalConnection(
      {
        sessionId,
        connectionId: connectionIdRef.current,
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
          term.reset();
          if (chunk.bytes.length > 0) {
            // 字节按原样写入 xterm：UTF-8 的多字节序列不会在中间被重编码。
            term.write(chunk.bytes, () => conn.ackConsumed(chunk.bytes.length));
          }
          setNotice(
            historyMissing
              ? { kind: "info", text: "重绘：缓冲已丢弃部分历史，下面是当前画面，不是完整日志。" }
              : { kind: "info", text: "只读：先看，需要输入时再接管。" },
          );
        },
        onOutput: (chunk) => {
          term.write(chunk.bytes, () => conn.ackConsumed(chunk.bytes.length));
        },
        onControl: (next) => setState(next),
        onFacts: () => undefined,
        onRefusal: (code, message) => setNotice({ kind: "refused", text: `${message}（${code}）` }),
        onClosed: () => setNotice({ kind: "info", text: "连接已断开。重新连接只取一次新的画面，不重放断线前的输出与输入。" }),
        onStatus: (next) => setStatus(next),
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

    void conn.connect().catch((err: unknown) => {
      setNotice({ kind: "refused", text: `连接失败：${describe(err)}` });
      setStatus("closed");
    });

    return () => {
      dataSub.dispose();
      resizeSub.dispose();
      conn.disconnect();
      term.dispose();
      termRef.current = null;
      connRef.current = null;
    };
    // sessionId 变了就是另一个终端：重新建立连接。时钟走 ref，不在这里。
  }, [client, sessionId, props.socketFactory, props.automaticInput]);

  const takeControl = useCallback(
    async (takeover: boolean) => {
      setBusy(true);
      try {
        const grant = await client.takeControl(
          sessionId,
          connectionIdRef.current,
          state.controlEpoch || control.control_epoch,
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
    [client, control.control_epoch, sessionId, state.controlEpoch],
  );

  const release = useCallback(async () => {
    setBusy(true);
    try {
      await client.releaseControl(sessionId, connectionIdRef.current);
      connRef.current?.applyControl({ writable: false, controlEpoch: 0, expiresAt: undefined });
      setNotice({ kind: "info", text: "已释放输入权，回到只读。" });
    } catch (err) {
      const failure = err as { error?: { message?: string } };
      setNotice({ kind: "refused", text: failure.error?.message ?? "释放失败" });
    } finally {
      setBusy(false);
    }
  }, [client, sessionId]);

  const reconnect = useCallback(() => {
    setStatus("connecting");
    void connRef.current?.connect().catch((err: unknown) => {
      setNotice({ kind: "refused", text: `重连失败：${describe(err)}` });
    });
  }, []);

  const writable = state.writable && status === "writable";

  return (
    <section className="section" aria-label="终端">
      <div className="terminal">
        <div className="terminal__bar">
          <div className="terminal__who">
            <span className="tick tick--ok" aria-hidden="true" />
            <span>{displayName}</span>
            <span className={`terminal__mode${writable ? " terminal__mode--writable" : ""}`}>
              {writable ? `可写 · epoch ${state.controlEpoch}` : "只读"}
            </span>
          </div>
          <div className="terminal__actions">
            <button
              type="button"
              className="terminal__button"
              onClick={() => void takeControl(false)}
              disabled={busy || writable || state.controlEpoch === 0}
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
            <button type="button" className="terminal__button" onClick={reconnect} disabled={busy}>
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

function describe(err: unknown): string {
  if (err instanceof Error) return err.message;
  return String(err);
}
