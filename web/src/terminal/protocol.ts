// 终端流协议：浏览器侧的消息类型、偏移连续性与 credit 记账。
//
// 规则来自方案 §6.2：
//   * 输出按 offset 顺序交给 xterm，字节流不在任意 UTF-8 分片处重新编码；
//   * credit 按「已写入 xterm 的实际字节数」确认，不按 UTF-16 字符数；
//   * 消费端不确认就不再返额，缓冲不会无限增长；
//   * 只读窗口的自动回复一律不转发；旧 epoch 的输入不得到达节点；
//   * 重连只拿一次新的重绘（screen），不重放断线前的输出，也不重放输入。

export const MsgAttached = "attached";
export const MsgScreen = "screen";
export const MsgData = "data";
export const MsgControlChanged = "control_changed";
export const MsgFacts = "facts";
export const MsgClose = "close";
export const MsgError = "error";

export const ClientConsumed = "consumed";
export const ClientInput = "input";
export const ClientAutoInput = "automatic_input";
export const ClientResize = "resize";
export const ClientFocus = "focus";
export const ClientInterrupt = "interrupt";

export type ServerMessage = {
  type: string;
  session_id?: string;
  connection_id?: string;
  stream_epoch?: number;
  control_epoch?: number;
  writable?: boolean;
  mode?: string;
  control_expires_at?: number;
  cols?: number;
  rows?: number;
  credit_bytes?: number;
  offset?: number;
  length?: number;
  /** base64 编码的原始字节。 */
  data?: string;
  history_missing?: boolean;
  reason?: string;
  code?: string;
  message?: string;
  facts?: unknown;
};

export type ClientMessage = {
  type: string;
  session_id: string;
  connection_id: string;
  stream_epoch?: number;
  control_epoch?: number;
  bytes?: number;
  data?: string;
  cols?: number;
  rows?: number;
  focused?: boolean;
};

/** 一帧输出的解码结果：字节与它的绝对偏移。 */
export type Chunk = {
  offset: number;
  bytes: Uint8Array;
};

/** decodeBase64 把服务端的原始字节还原成 xterm 接受的字节数组。 */
export function decodeBase64(text: string): Uint8Array {
  const binary = atob(text);
  const out = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i += 1) out[i] = binary.charCodeAt(i);
  return out;
}

/** encodeBase64 把用户输入编码成原始字节，中文等多字节字符按原样送出不重编码。 */
export function encodeBase64(bytes: Uint8Array): string {
  let binary = "";
  const step = 0x8000;
  for (let i = 0; i < bytes.length; i += step) {
    binary += String.fromCharCode(...bytes.subarray(i, i + step));
  }
  return btoa(binary);
}

/**
 * OutputStream 负责把服务端的分帧变成按序的字节，并守住偏移连续这条不变量。
 *
 * 只要下一帧的 offset 不等于上一帧末尾，就说明中间缺了字节：这时不猜、不
 * 拼接，而是要求一次重绘（requestRedraw），把缺口交给 screen 补上。
 */
export class OutputStream {
  private expected = 0;
  private started = false;
  private redrawPending = false;

  /** 已完成消费的字节数，用于 credit 记账。 */
  consumedBytes = 0;

  /** 是否已经收到过首屏。 */
  get ready(): boolean {
    return this.started;
  }

  /** 当前期待的下一个偏移。 */
  get nextOffset(): number {
    return this.expected;
  }

  /** 首屏：重绘会重置偏移基准，因为 screen 是一份新的当前画面。 */
  applyScreen(msg: ServerMessage): { chunk: Chunk; historyMissing: boolean } {
    const bytes = msg.data ? decodeBase64(msg.data) : new Uint8Array(0);
    const offset = msg.offset ?? 0;
    this.started = true;
    this.redrawPending = false;
    this.expected = offset + bytes.length;
    return { chunk: { offset, bytes }, historyMissing: msg.history_missing === true };
  }

  /**
   * 普通数据帧。返回 null 表示这帧被丢弃并要求重绘：偏移不连续时不把缺口
   * 当成正常输出交给 xterm。
   */
  applyData(msg: ServerMessage): Chunk | null {
    const bytes = msg.data ? decodeBase64(msg.data) : new Uint8Array(0);
    const offset = msg.offset ?? this.expected;
    if (!this.started) {
      // 没有首屏就来数据：同样要求重绘，而不是把数据当成完整画面。
      this.redrawPending = true;
      return null;
    }
    if (offset !== this.expected) {
      this.redrawPending = true;
      return null;
    }
    this.expected = offset + bytes.length;
    return { offset, bytes };
  }

  /** 是否正在等一次重绘。 */
  get needsRedraw(): boolean {
    return this.redrawPending;
  }

  /** 记录已经写进 xterm 的字节数（只有这些字节才会换来新的 credit）。 */
  noteConsumed(bytes: number): void {
    this.consumedBytes += bytes;
  }

  /** 重连或收到新 screen 时重置状态：不重放旧的输出。 */
  reset(): void {
    this.started = false;
    this.redrawPending = false;
    this.expected = 0;
  }
}

/**
 * CreditWindow 是浏览器侧的 credit 记账：它只放行「节点已经给了额度」的输出，
 * 并且在 xterm 真的写完这些字节之后才生成一次 consumed。
 */
export class CreditWindow {
  private granted: number;
  private inFlight = 0;

  constructor(initial: number) {
    this.granted = initial;
  }

  get available(): number {
    return this.granted;
  }

  get pending(): number {
    return this.inFlight;
  }

  /** 收到一帧输出：额度不够就不该有这一帧。 */
  noteSent(bytes: number): boolean {
    if (bytes > this.granted) return false;
    this.granted -= bytes;
    this.inFlight += bytes;
    return true;
  }

  /**
   * xterm.write 的回调里调用：返回需要 ack 的字节数，并把额度还回窗口。
   * 未确认的字节不返额，这正是「未消费不继续返额」。
   */
  ack(bytes: number): number {
    const n = Math.min(bytes, this.inFlight);
    this.inFlight -= n;
    this.granted += n;
    return n;
  }

  /** 新的 screen / 重连会重新开始一轮 credit。 */
  reset(initial: number): void {
    this.granted = initial;
    this.inFlight = 0;
  }
}

/** 一段连接的控制状态，界面据此决定能不能输入。 */
export type ControlState = {
  writable: boolean;
  controlEpoch: number;
  connectionId: string;
  expiresAt?: number;
};

/**
 * allowsWrite 回答「这一帧输入现在能不能发出去」。
 *
 * 三条都要满足：本连接持有输入权、输入权未过期、输入权属于当前 epoch。
 * 只读窗口（没有授权）的输入与自动回复都不发。
 */
export function allowsWrite(state: ControlState, nowMs: number): boolean {
  if (!state.writable) return false;
  if (state.controlEpoch <= 0) return false;
  if (state.expiresAt !== undefined && nowMs >= state.expiresAt) return false;
  return true;
}

/**
 * shouldForwardAutoReply 回答 xterm 的自动回复能不能发。
 *
 * 只读窗口一律不发；只有当前可写连接、且服务端确认过自动答复能力时才可以由
 * 服务端放行。能力标志由服务端掌握，这里只负责不越界。
 */
export function shouldForwardAutoReply(
  state: ControlState,
  capabilities: { automaticInput: boolean },
  nowMs: number,
): boolean {
  if (!capabilities.automaticInput) return false;
  return allowsWrite(state, nowMs);
}

/**
 * buildInputFrame 组装一帧输入。bytes 来自 xterm 的 onData，中文等多字节
 * 内容按原样编码，不在中间切分。
 */
export function buildInputFrame(
  sessionId: string,
  state: ControlState,
  bytes: Uint8Array,
  kind: typeof ClientInput | typeof ClientAutoInput = ClientInput,
): ClientMessage {
  return {
    type: kind,
    session_id: sessionId,
    connection_id: state.connectionId,
    control_epoch: state.controlEpoch,
    data: encodeBase64(bytes),
  };
}

/** maxInputBytes 是单次输入/粘贴的上限（方案 §6.2，初值 64 KiB）。 */
export const maxInputBytes = 64 * 1024;

/** 输入是否超过单帧上限：超过时界面应提示要分片，而不是悄悄截断。 */
export function exceedsInputLimit(bytes: Uint8Array): boolean {
  return bytes.length > maxInputBytes;
}

/** Ctrl+C 在可写连接里作为输入送出；只读时不发，只提示。 */
export function interruptIntent(state: ControlState, nowMs: number): "send" | "hint" {
  return allowsWrite(state, nowMs) ? "send" : "hint";
}
