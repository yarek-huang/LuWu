import { describe, expect, it } from "vitest";

import {
  CreditWindow,
  OutputStream,
  allowsWrite,
  buildInputFrame,
  decodeBase64,
  encodeBase64,
  exceedsInputLimit,
  maxInputBytes,
  shouldForwardAutoReply,
  type ControlState,
} from "./protocol";

const utf8 = (text: string): Uint8Array => new TextEncoder().encode(text);
const b64 = (text: string): string => encodeBase64(utf8(text));

describe("输出流的偏移连续性", () => {
  it("首屏重置偏移基准，随后按序接收", () => {
    const stream = new OutputStream();
    const screen = stream.applyScreen({ type: "screen", offset: 100, length: 3, data: b64("中文") });
    expect(Array.from(screen.chunk.bytes)).toEqual(Array.from(utf8("中文")));
    expect(screen.historyMissing).toBe(false);
    expect(stream.nextOffset).toBe(100 + utf8("中文").length);

    const next = stream.applyData({ type: "data", offset: 106, data: b64("第二段") });
    expect(next).not.toBeNull();
    expect(stream.needsRedraw).toBe(false);
  });

  it("偏移不连续时不拼接，而是要求重绘", () => {
    const stream = new OutputStream();
    stream.applyScreen({ type: "screen", offset: 0, length: 1, data: b64("a") });
    // 缺了中间 5 个字节：这帧不能被当成正常输出交给 xterm。
    const gap = stream.applyData({ type: "data", offset: 6, data: b64("b") });
    expect(gap).toBeNull();
    expect(stream.needsRedraw).toBe(true);
  });

  it("没有首屏就来的数据要求重绘", () => {
    const stream = new OutputStream();
    expect(stream.applyData({ type: "data", offset: 0, data: b64("a") })).toBeNull();
    expect(stream.needsRedraw).toBe(true);
  });

  it("重绘带历史缺失时如实标记", () => {
    const stream = new OutputStream();
    const screen = stream.applyScreen({
      type: "screen",
      offset: 4096,
      data: b64("画面"),
      history_missing: true,
    });
    expect(screen.historyMissing).toBe(true);
  });

  it("字节按原始内容解码，中文不会被重新编码", () => {
    const bytes = utf8("你好，LuWu\r\n");
    expect(Array.from(decodeBase64(encodeBase64(bytes)))).toEqual(Array.from(bytes));
  });
});

describe("credit 记账", () => {
  it("未确认的字节不返额", () => {
    const credit = new CreditWindow(1024);
    expect(credit.noteSent(1024)).toBe(true);
    // 额度用完：下一帧不该被接受。
    expect(credit.noteSent(1)).toBe(false);
    expect(credit.available).toBe(0);

    // 只有 xterm.write 回调确认的字节才换回额度。
    expect(credit.ack(512)).toBe(512);
    expect(credit.available).toBe(512);
    expect(credit.pending).toBe(512);
  });

  it("按字节而不是按字符数确认", () => {
    const credit = new CreditWindow(1024);
    const bytes = utf8("中文四个字");
    credit.noteSent(bytes.length);
    // 5 个 UTF-16 字符、15 个字节：确认的是字节数。
    expect(bytes.length).toBe(15);
    expect(credit.ack(bytes.length)).toBe(15);
    expect(credit.available).toBe(1024);
  });

  it("多确认不会凭空增加额度", () => {
    const credit = new CreditWindow(64);
    credit.noteSent(16);
    expect(credit.ack(999)).toBe(16);
    expect(credit.available).toBe(64);
  });

  it("重连后重新开始一轮 credit", () => {
    const credit = new CreditWindow(1024);
    credit.noteSent(1024);
    credit.reset(256);
    expect(credit.available).toBe(256);
    expect(credit.pending).toBe(0);
  });
});

describe("输入权边界", () => {
  const readOnly: ControlState = { writable: false, controlEpoch: 0, connectionId: "conn-a" };
  const writer: ControlState = { writable: true, controlEpoch: 7, connectionId: "conn-a" };

  it("只读时任何输入都不发", () => {
    expect(allowsWrite(readOnly, 1000)).toBe(false);
  });

  it("可写且 epoch 有效才发", () => {
    expect(allowsWrite(writer, 1000)).toBe(true);
  });

  it("epoch 已过期的输入不发", () => {
    const aged: ControlState = { ...writer, expiresAt: 900 };
    expect(allowsWrite(aged, 1000)).toBe(false);
  });

  it("没有 epoch 的写权不发", () => {
    expect(allowsWrite({ ...writer, controlEpoch: 0 }, 1000)).toBe(false);
  });

  it("只读窗口的自动回复不转发", () => {
    expect(shouldForwardAutoReply(readOnly, { automaticInput: true }, 1000)).toBe(false);
  });

  it("未确认自动答复能力时可写窗口也不转发自动回复", () => {
    expect(shouldForwardAutoReply(writer, { automaticInput: false }, 1000)).toBe(false);
    expect(shouldForwardAutoReply(writer, { automaticInput: true }, 1000)).toBe(true);
  });

  it("输入帧带当前 connection_id 与 epoch", () => {
    const frame = buildInputFrame("ses-1", writer, utf8("你好"));
    expect(frame.type).toBe("input");
    expect(frame.connection_id).toBe("conn-a");
    expect(frame.control_epoch).toBe(7);
    expect(Array.from(decodeBase64(frame.data ?? ""))).toEqual(Array.from(utf8("你好")));
  });

  it("超过 64 KiB 的单次输入要提示分片", () => {
    expect(exceedsInputLimit(new Uint8Array(maxInputBytes))).toBe(false);
    expect(exceedsInputLimit(new Uint8Array(maxInputBytes + 1))).toBe(true);
  });
});
