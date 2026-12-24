// 一次终端连接的浏览器侧状态机：票据 → WebSocket → 首屏 → 输出/输入。
//
// 它只做三件事：把服务端消息变成按序的字节交给调用者、把消费结果变成
// consumed、把用户输入按当前控制 epoch 送出去。断线后重新连接拿的是一次新的
// 重绘，旧连接里没确认的字节和没送出的输入都不重放。

import {
  decodeBase64,
  ClientConsumed,
  ClientFocus,
  ClientResize,
  CreditWindow,
  MsgAttached,
  MsgClose,
  MsgControlChanged,
  MsgData,
  MsgError,
  MsgFacts,
  MsgScreen,
  OutputStream,
  buildInputFrame,
  allowsWrite,
  exceedsInputLimit,
  shouldForwardAutoReply,
  type Chunk,
  type ClientMessage,
  type ControlState,
  type ServerMessage,
} from "./protocol";

/** SocketLike 是 WebSocket 的最小面，测试可换成假实现。 */
export type SocketLike = {
  send(data: string): void;
  close(): void;
  onopen: ((ev: unknown) => void) | null;
  onmessage: ((ev: { data: string }) => void) | null;
  onclose: ((ev: unknown) => void) | null;
  onerror: ((ev: unknown) => void) | null;
  readyState: number;
};

export type ConnectionHandlers = {
  /** 一帧按序的输出字节，交给 xterm。 */
  onOutput: (chunk: Chunk) => void;
  /** 一次新的重绘：调用者应先清屏再写入，界面要说明这是重绘而非完整日志。 */
  onScreen: (chunk: Chunk, historyMissing: boolean) => void;
  onControl: (state: ControlState) => void;
  onFacts: (facts: unknown) => void;
  onRefusal: (code: string, message: string) => void;
  onClosed: (reason: string) => void;
  /** 连接状态变化，界面用它显示「只读/可写/已断开」。 */
  onStatus: (status: ConnectionStatus) => void;
};

export type ConnectionStatus = "connecting" | "attached" | "read_only" | "writable" | "closed";

export type ConnectionConfig = {
  sessionId: string;
  connectionId: string;
  /** ticketFetcher 走已有的票据接口，拿到一次性 ticket。 */
  ticketFetcher: () => Promise<{ ticket?: string; path: string }>;
  wsUrlBuilder: (path: string) => string;
  socketFactory: (url: string) => SocketLike;
  now: () => number;
  /** 当前终端是否确认过自动答复能力；未确认时自动回复不转发。 */
  automaticInput?: () => boolean;
  initialCredit?: number;
};

export class TerminalConnection {
  private socket: SocketLike | null = null;
  private readonly output = new OutputStream();
  private credit: CreditWindow;
  private control: ControlState;
  private status: ConnectionStatus = "connecting";
  private autoInput = false;
  /** 额度不够时先挂起的那一帧：等 xterm 确认后再写，不丢也不越界。 */
  private pendingFrame: ServerMessage | null = null;

  constructor(
    private readonly cfg: ConnectionConfig,
    private readonly handlers: ConnectionHandlers,
  ) {
    this.credit = new CreditWindow(cfg.initialCredit ?? 256 * 1024);
    this.control = {
      writable: false,
      controlEpoch: 0,
      connectionId: cfg.connectionId,
    };
  }

  get state(): ControlState {
    return this.control;
  }

  get connectionStatus(): ConnectionStatus {
    return this.status;
  }

  /** connect 取票并打开连接。每次重连都是一次全新附加，从只读开始。 */
  async connect(): Promise<void> {
    this.setStatus("connecting");
    this.output.reset();
    const ticket = await this.cfg.ticketFetcher();
    if (!ticket.ticket) throw new Error("服务端没有返回一次性票据");
    const url = this.cfg.wsUrlBuilder(
      `${ticket.path}${ticket.path.includes("?") ? "&" : "?"}ticket=${encodeURIComponent(ticket.ticket)}` +
        `&connection_id=${encodeURIComponent(this.cfg.connectionId)}`,
    );
    const socket = this.cfg.socketFactory(url);
    this.socket = socket;
    socket.onmessage = (ev) => this.handleMessage(ev.data);
    socket.onclose = () => {
      this.setStatus("closed");
      // 断线即撤销写权：重新连接后必须重新接管。
      this.control = { ...this.control, writable: false, controlEpoch: 0 };
      this.handlers.onControl(this.control);
      this.handlers.onClosed("disconnected");
    };
    socket.onerror = () => {
      this.handlers.onRefusal("socket_error", "终端连接出错");
    };
  }

  /** disconnect 主动断开；不保留未确认的输出，也不保留输入权。 */
  disconnect(): void {
    this.socket?.close();
    this.socket = null;
  }

  private setStatus(status: ConnectionStatus): void {
    this.status = status;
    this.handlers.onStatus(status);
  }

  private handleMessage(raw: string): void {
    let msg: ServerMessage;
    try {
      msg = JSON.parse(raw) as ServerMessage;
    } catch {
      this.handlers.onRefusal("bad_message", "服务端消息无法解析");
      return;
    }
    switch (msg.type) {
      case MsgAttached: {
        // 新附加一定从只读开始：服务端不会把上一窗口的输入权继承过来。
        const credit = msg.credit_bytes ?? this.cfg.initialCredit ?? 256 * 1024;
        this.credit.reset(credit);
        this.control = {
          writable: msg.writable === true,
          controlEpoch: msg.control_epoch ?? 0,
          connectionId: msg.connection_id ?? this.cfg.connectionId,
          expiresAt: msg.control_expires_at,
        };
        this.handlers.onControl(this.control);
        this.setStatus(this.control.writable ? "writable" : "read_only");
        if (msg.facts) this.handlers.onFacts(msg.facts);
        break;
      }
      case MsgScreen: {
        const { chunk, historyMissing } = this.output.applyScreen(msg);
        // 首屏的字节同样占额度：它也是要写进 xterm 的输出，也要等 ack 才返额。
        if (chunk.bytes.length > 0 && !this.credit.noteSent(chunk.bytes.length)) {
          this.handlers.onRefusal("credit_exhausted", "首屏超出初始额度");
        }
        this.handlers.onScreen(chunk, historyMissing);
        this.setStatus(this.control.writable ? "writable" : "read_only");
        break;
      }
      case MsgData: {
        // 额度用尽时节点本来就不该再发；真收到了就先挂起这一帧，等 xterm
        // 确认后再写，既不丢字节也不必重绘。
        const size = msg.data ? decodeBase64(msg.data).length : 0;
        if (this.credit.available < size) {
          if (this.pendingFrame) {
            this.handlers.onRefusal("credit_exhausted", "两帧都在等额度，正在重新取屏");
            this.requestRedraw();
            break;
          }
          this.pendingFrame = msg;
          this.handlers.onRefusal("credit_exhausted", "额度已用尽，等待确认后再继续");
          break;
        }
        this.deliverData(msg);
        break;
      }
      case MsgControlChanged: {
        this.control = {
          writable: msg.writable === true,
          controlEpoch: msg.control_epoch ?? 0,
          connectionId: this.control.connectionId,
          expiresAt: msg.control_expires_at,
        };
        this.handlers.onControl(this.control);
        if (this.status !== "closed") {
          this.setStatus(this.control.writable ? "writable" : "read_only");
        }
        break;
      }
      case MsgFacts:
        if (msg.facts) this.handlers.onFacts(msg.facts);
        break;
      case MsgClose:
        this.setStatus("closed");
        this.handlers.onClosed(msg.reason ?? "closed");
        break;
      case MsgError:
        this.handlers.onRefusal(msg.code ?? "denied", msg.message ?? "被拒绝");
        break;
      default:
        this.handlers.onRefusal("unknown_message", `未知消息类型：${msg.type}`);
    }
  }

  /** deliverData 在额度允许时把一帧按序交给调用者。 */
  private deliverData(msg: ServerMessage): void {
    const chunk = this.output.applyData(msg);
    if (!chunk) {
      // 偏移不连续：不猜、不拼，直接要求一次重绘。
      this.handlers.onRefusal("offset_gap", "输出来自不同的一段，正在重新取屏");
      this.requestRedraw();
      return;
    }
    if (!this.credit.noteSent(chunk.bytes.length)) {
      this.handlers.onRefusal("credit_exhausted", "额度已用尽，等待确认后再继续");
      return;
    }
    this.handlers.onOutput(chunk);
  }

  private requestRedraw(): void {
    // 重绘就是重新附加：拿一次新的 screen，而不是把缺口补上。
    this.pendingFrame = null;
    this.output.reset();
    this.disconnect();
    void this.connect();
  }

  /**
   * ackConsumed 在 xterm.write 的回调里调用，把已写入的字节数确认为 consumed。
   * 只有确认过的字节才换回新的 credit。
   */
  ackConsumed(bytes: number): void {
    const n = this.credit.ack(bytes);
    if (n <= 0) return;
    this.output.noteConsumed(n);
    this.send({
      type: ClientConsumed,
      session_id: this.cfg.sessionId,
      connection_id: this.cfg.connectionId,
      bytes: n,
    });
    const waiting = this.pendingFrame;
    if (waiting && this.credit.available > 0) {
      this.pendingFrame = null;
      this.deliverData(waiting);
    }
  }

  /** sendInput 送出用户输入。只读或 epoch 过期时不发，只回报原因。 */
  sendInput(bytes: Uint8Array): boolean {
    if (bytes.length === 0) return false;
    if (exceedsInputLimit(bytes)) {
      this.handlers.onRefusal("input_too_large", "单次输入超过上限，请分片粘贴");
      return false;
    }
    if (!allowsWrite(this.control, this.cfg.now())) {
      this.handlers.onRefusal("read_only", "当前是只读，接管输入后才能输入");
      return false;
    }
    this.send(buildInputFrame(this.cfg.sessionId, this.control, bytes));
    return true;
  }

  /** sendAutoReply 送出 xterm 的自动回复；只读窗口一律不发。 */
  sendAutoReply(bytes: Uint8Array): boolean {
    const allowed = shouldForwardAutoReply(
      this.control,
      { automaticInput: this.autoInput || (this.cfg.automaticInput?.() ?? false) },
      this.cfg.now(),
    );
    if (!allowed) return false;
    this.send(buildInputFrame(this.cfg.sessionId, this.control, bytes, "automatic_input"));
    return true;
  }

  /** interrupt 走与输入相同的授权判断：只读时不发。 */
  interrupt(): boolean {
    if (!allowsWrite(this.control, this.cfg.now())) {
      this.handlers.onRefusal("read_only", "当前是只读，不能发送中断");
      return false;
    }
    this.send({
      type: "interrupt",
      session_id: this.cfg.sessionId,
      connection_id: this.cfg.connectionId,
      control_epoch: this.control.controlEpoch,
    });
    return true;
  }

  sendResize(cols: number, rows: number): boolean {
    if (!allowsWrite(this.control, this.cfg.now())) return false;
    this.send({
      type: ClientResize,
      session_id: this.cfg.sessionId,
      connection_id: this.cfg.connectionId,
      control_epoch: this.control.controlEpoch,
      cols,
      rows,
    });
    return true;
  }

  sendFocus(focused: boolean): boolean {
    if (!allowsWrite(this.control, this.cfg.now())) return false;
    this.send({
      type: ClientFocus,
      session_id: this.cfg.sessionId,
      connection_id: this.cfg.connectionId,
      control_epoch: this.control.controlEpoch,
      focused,
    });
    return true;
  }

  /** applyControl 在接管/释放成功后更新本地视图。 */
  applyControl(state: Partial<ControlState>): void {
    this.control = { ...this.control, ...state };
    this.handlers.onControl(this.control);
    if (this.status !== "closed") {
      this.setStatus(this.control.writable ? "writable" : "read_only");
    }
  }

  setAutomaticInput(v: boolean): void {
    this.autoInput = v;
  }

  private send(msg: ClientMessage): void {
    if (!this.socket || this.socket.readyState !== 1) return;
    this.socket.send(JSON.stringify(msg));
  }
}
