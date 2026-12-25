// 一次终端连接的浏览器侧状态机：票据 → WebSocket → 首屏 → 输出/输入。
//
// 它只做三件事：把服务端消息变成按序的字节交给调用者、把消费结果变成
// consumed、把用户输入按当前控制 epoch 送出去。断线后重新连接拿的是一次新的
// 重绘，旧连接里没确认的字节和没送出的输入都不重放。
//
// 获取连接（取票 → 打开 socket → 收到 attached）有总时长上限：一次尝试只有一只
// 计时钟，超时不自动重试也不自动重连，只给一句可读的错误，重试要用户再显式点
// 一次。附加成功的那一刻计时钟就停了——安静的终端（很久没有输出）不是超时。
//
// 每一次尝试有代号 attempt，每一次附加有代号 epoch：旧尝试迟到的票据、旧 socket
// 的消息与关闭事件、旧附件的 xterm 写入回调，都因为代号过期而被丢掉。于是一次
// 尝试只会通知一次结束，也没有谁会把断线前的字节或输入重放一遍。
//
// 还在等的取票请求不是「回来再丢」而是**真的取消**：每次尝试有一个 AbortController，
// 到上限、断开或换了尝试就 abort，票据请求本身随之作废。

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

/** attachTimeoutMs 是一次连接从取票到收到附加确认的总上限（默认 10 秒）。 */
export const attachTimeoutMs = 10_000;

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
  /**
   * ticketFetcher 走已有的票据接口，拿到一次性 ticket。
   *
   * signal 是这一次尝试的取消信道：等不到票时（到上限、断开、又换了一次连接）
   * 会 abort 它。实现应当把它交给 fetch——真的把请求取消掉，而不是把结果拿回来
   * 再丢掉。不接受参数的实现照样能用，只是取消不到底。
   */
  ticketFetcher: (signal: AbortSignal) => Promise<{ ticket?: string; path: string }>;
  wsUrlBuilder: (path: string) => string;
  socketFactory: (url: string) => SocketLike;
  now: () => number;
  /** 当前终端是否确认过自动答复能力；未确认时自动回复不转发。 */
  automaticInput?: () => boolean;
  initialCredit?: number;
  /** 取票到附加的总上限；不给就用 attachTimeoutMs。 */
  attachTimeoutMs?: number;
};

/**
 * EndNote 是一次尝试结束时唯一的通知内容：要么是一次拒绝（超时、取票失败、
 * socket 出错），要么是一次断开。两者不会同时发生——先到的那一个收尾，之后
 * 同一尝试的其他事件都因为代号过期而被丢掉。
 */
type EndNote = { closed: string } | { code: string; message: string };

export class TerminalConnection {
  private socket: SocketLike | null = null;
  private readonly output = new OutputStream();
  private credit: CreditWindow;
  private control: ControlState;
  private status: ConnectionStatus = "connecting";
  private autoInput = false;
  /** 额度不够时先挂起的那一帧：等 xterm 确认后再写，不丢也不越界。 */
  private pendingFrame: ServerMessage | null = null;

  /** attempt 是「这一次获取连接」的代号：换一次就 +1，旧尝试的回调一律作废。 */
  private attempt = 0;
  /** epoch 是「这一次附加」的代号：渲染回调拿着它，附加换了它就不作数。 */
  private epoch = 0;
  /** 等附加的计时钟；附加一到就停，安静终端不会被它判成超时。 */
  private watchdog: ReturnType<typeof setTimeout> | null = null;
  /** ticketAbort 是这一次尝试的取票取消器：尝试一结束就 abort，别让请求悬着。 */
  private ticketAbort: AbortController | null = null;
  private attached = false;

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

  /** attachEpoch 是当前附件的代号：调用者写 xterm 之前取，回调里带回来确认。 */
  get attachEpoch(): number {
    return this.epoch;
  }

  /** isAttached 表示这一次尝试已经收到过 attached——安静不等于没连上。 */
  get isAttached(): boolean {
    return this.attached;
  }

  /**
   * connect 取票并打开连接。每次重连都是一次全新附加，从只读开始。
   *
   * 它不抛出：失败、超时、socket 出错都经 onRefusal 报告一次并把状态转成
   * closed。重试只由调用者显式再调一次 connect——这里不自动重连，也不重放。
   */
  async connect(): Promise<void> {
    const { attempt, signal } = this.beginAttempt();
    try {
      const ticket = await this.cfg.ticketFetcher(signal);
      // 迟到的票据：这期间可能已经断开、换了会话或又重连了一次，票不作数。
      if (attempt !== this.attempt) return;
      if (!ticket.ticket) {
        this.endAttempt(attempt, { code: "no_ticket", message: "服务端没有返回一次性票据" });
        return;
      }
      const url = this.cfg.wsUrlBuilder(
        `${ticket.path}${ticket.path.includes("?") ? "&" : "?"}ticket=${encodeURIComponent(ticket.ticket)}` +
          `&connection_id=${encodeURIComponent(this.cfg.connectionId)}`,
      );
      this.openSocket(attempt, url);
    } catch (err) {
      // 这一次尝试已经作废（超时、断开、又重连了一次）才失败的取票，不补报：
      // 收尾的那一件事已经通知过了；取消只是把请求收好。
      if (attempt !== this.attempt || signal.aborted) return;
      // 取票失败（网络、401、被服务端拒绝）同样只在这次尝试还新鲜时报告一次。
      this.endAttempt(attempt, { code: "ticket_failed", message: `取票失败：${describe(err)}` });
    }
  }

  /** disconnect 主动断开；不保留未确认的输出，也不保留输入权。 */
  disconnect(): void {
    // 调用者自己要断开：作废这一次尝试并收好 socket，但不再发一条「结束」通知——
    // 是调用者自己关的，界面不需要被告知两遍；也不自动重连。
    this.attempt += 1;
    this.stopWatchdog();
    this.abortTicket();
    this.detachSocket();
    this.attached = false;
    this.epoch += 1;
    this.pendingFrame = null;
    this.revokeControl();
    this.setStatus("closed");
  }

  /** beginAttempt 丢掉上一次尝试的 socket 与计时钟，开一次新的尝试。 */
  private beginAttempt(): { attempt: number; signal: AbortSignal } {
    this.stopWatchdog();
    // 上一次尝试还在等的票已经没人要了：取消它，而不是让请求继续挂着。
    this.abortTicket();
    this.detachSocket();
    this.pendingFrame = null;
    this.attached = false;
    this.output.reset();
    // 重连从只读开始：上一次的写权与旧 epoch 不带过来。
    this.revokeControl();
    this.attempt += 1;
    // 旧附件的渲染回调立刻作废，不再碰这一轮的 credit。
    this.epoch += 1;
    const controller = new AbortController();
    this.ticketAbort = controller;
    this.setStatus("connecting");
    this.startWatchdog(this.attempt);
    return { attempt: this.attempt, signal: controller.signal };
  }

  /**
   * abortTicket 取消这一次尝试还在等的取票请求。到上限、断开或换了尝试时调用：
   * 取消的是请求本身，不只是把回来的结果丢掉。
   */
  private abortTicket(): void {
    const controller = this.ticketAbort;
    this.ticketAbort = null;
    if (!controller || controller.signal.aborted) return;
    controller.abort();
  }

  /**
   * startWatchdog 起一只计时钟，覆盖取票、打开 socket 与等 attached 的**总**时长：
   * 三个阶段的时限不各自重算，否则总等待就没有上限。
   */
  private startWatchdog(attempt: number): void {
    this.stopWatchdog();
    const limit = this.cfg.attachTimeoutMs ?? attachTimeoutMs;
    this.watchdog = setTimeout(() => {
      this.watchdog = null;
      // 已经附加、已经收尾或已经开了新的一次连接：这都不是超时。
      if (attempt !== this.attempt || this.attached) return;
      this.endAttempt(attempt, {
        code: "attach_timeout",
        message:
          `连接超时：${describeWait(limit)}内没有完成取票、打开连接与附加。` +
          "可以点「重新连接」手动再试一次；重连从只读开始，不重放之前的输出与输入。",
      });
    }, limit);
  }

  private stopWatchdog(): void {
    if (this.watchdog === null) return;
    clearTimeout(this.watchdog);
    this.watchdog = null;
  }

  /**
   * detachSocket 先摘回调再关：这次关闭是清理，不是状态事件。回调摘掉之后，
   * 浏览器已经排队的旧事件也落不到这里。
   */
  private detachSocket(): void {
    const socket = this.socket;
    this.socket = null;
    if (!socket) return;
    socket.onopen = null;
    socket.onmessage = null;
    socket.onclose = null;
    socket.onerror = null;
    try {
      socket.close();
    } catch {
      // 已经关掉或从未连上：关闭失败不影响状态。
    }
  }

  private openSocket(attempt: number, url: string): void {
    let socket: SocketLike;
    try {
      socket = this.cfg.socketFactory(url);
    } catch (err) {
      this.endAttempt(attempt, { code: "socket_failed", message: `无法打开终端连接：${describe(err)}` });
      return;
    }
    this.socket = socket;
    socket.onmessage = (ev) => {
      if (!this.isCurrent(attempt, socket)) return;
      this.handleMessage(ev.data, attempt);
    };
    socket.onclose = () => {
      if (!this.isCurrent(attempt, socket)) return;
      this.endAttempt(attempt, { closed: "disconnected" });
    };
    socket.onerror = () => {
      if (!this.isCurrent(attempt, socket)) return;
      this.endAttempt(attempt, { code: "socket_error", message: "终端连接出错" });
    };
  }

  /** isCurrent 回答一个回调还能不能作数：尝试代号与 socket 都得是当前那一个。 */
  private isCurrent(attempt: number, socket: SocketLike): boolean {
    return attempt === this.attempt && socket === this.socket;
  }

  /**
   * endAttempt 收尾一次尝试：作废它的迟到事件、停表、关 socket、撤写权，并且
   * **只通知一次**。同一尝试之后到的 close/error/超时都因为代号过期而沉默。
   */
  private endAttempt(attempt: number, note: EndNote): void {
    if (attempt !== this.attempt) return;
    this.attempt += 1;
    this.stopWatchdog();
    // 这一次尝试已经收尾：还在等的票就此取消（超时的那一刻也一样）。
    this.abortTicket();
    this.detachSocket();
    this.attached = false;
    this.epoch += 1;
    this.pendingFrame = null;
    this.revokeControl();
    this.setStatus("closed");
    if ("closed" in note) this.handlers.onClosed(note.closed);
    else this.handlers.onRefusal(note.code, note.message);
  }

  /** revokeControl 断线或重连即撤销写权：重新连接后必须重新接管。 */
  private revokeControl(): void {
    if (!this.control.writable && this.control.controlEpoch === 0) return;
    this.control = { ...this.control, writable: false, controlEpoch: 0 };
    this.handlers.onControl(this.control);
  }

  /** setStatus 只在状态真的变了才通知：界面不会被同一条状态反复刷新。 */
  private setStatus(status: ConnectionStatus): void {
    if (this.status === status) return;
    this.status = status;
    this.handlers.onStatus(status);
  }

  private handleMessage(raw: string, attempt: number): void {
    let msg: ServerMessage;
    try {
      msg = JSON.parse(raw) as ServerMessage;
    } catch {
      this.handlers.onRefusal("bad_message", "服务端消息无法解析");
      return;
    }
    switch (msg.type) {
      case MsgAttached: {
        // 新的附加从这里开始：计时钟停表，之后安静多久都不是超时。
        this.attached = true;
        this.stopWatchdog();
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
        this.endAttempt(attempt, { closed: msg.reason ?? "closed" });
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
    // connect 不抛出：取票失败会在它自己的那一次尝试里报告。
    void this.connect();
  }

  /**
   * ackConsumed 在 xterm.write 的回调里调用，把已写入的字节数确认为 consumed。
   * 只有确认过的字节才换回新的 credit。
   *
   * epoch 是写 xterm 之前取的附件代号：回调来得晚（附加已经换了一轮）就一律
   * 不记账、不确认——那一批字节属于已经作废的附加。
   */
  ackConsumed(bytes: number, epoch: number = this.epoch): void {
    if (epoch !== this.epoch) return;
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
    // 没有附加成功的连接不送任何一帧：既不会重放，也不会发给已经作废的 socket。
    if (!this.attached) return;
    if (!this.socket || this.socket.readyState !== 1) return;
    this.socket.send(JSON.stringify(msg));
  }
}

/** describe 把取票或 socket 的错误说成一句用户能懂的话。 */
function describe(err: unknown): string {
  const failure = err as { error?: { message?: string; code?: string }; message?: string };
  if (failure?.error?.message) return `${failure.error.message}（${failure.error.code ?? ""}）`;
  if (failure?.message) return failure.message;
  return String(err);
}

/** describeWait 把上限说成「10 秒」这样的可读形式。 */
function describeWait(ms: number): string {
  if (ms >= 1000) return `${Math.round(ms / 100) / 10} 秒`;
  return `${ms} 毫秒`;
}
