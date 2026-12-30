import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type { CapabilityView, LuWuClient, NodeView } from "../../api/client";
import { NodesPage } from "./NodesPage";

const node = (over: Partial<NodeView> = {}): NodeView => ({
  id: "node-1",
  workspace_id: "ws-1",
  display_name: "本机",
  identity_state: "unverified",
  os: "linux",
  allowed_root: "/srv/luwu",
  trusted_capability_snapshot_id: null,
  revision: 2,
  created_at: Date.UTC(2026, 2, 1, 12, 0, 0),
  updated_at: Date.UTC(2026, 2, 1, 12, 0, 0),
  endpoints: [{ id: "ep-1", connection_ref: "unix:///run/luwu.sock", state: "pending", revision: 1 }],
  ...over,
});

const capability = (over: Partial<CapabilityView> = {}): CapabilityView => ({
  id: "cap-1",
  node_id: "node-1",
  source: "node_observed",
  trusted: true,
  connection_ref: "unix:///run/luwu.sock",
  connection_epoch: "epoch-1",
  generation: 7,
  version: "0.4.0",
  decision: "available",
  result: "ok",
  schema_matches: true,
  missing: [],
  degradations: [],
  tools: [{ name: "codex", version: "1.2", available: true }],
  observed_at: Date.UTC(2026, 2, 1, 12, 5, 0),
  recorded_at: Date.UTC(2026, 2, 1, 12, 5, 0),
  ...over,
});

function makeClient(overrides: Partial<Record<string, unknown>> = {}) {
  const client = {
    listNodes: vi.fn(async () => [node()]),
    createNode: vi.fn(async () => node({ id: "node-2", display_name: "远端机", revision: 1 })),
    addNodeEndpoint: vi.fn(async () => ({
      id: "ep-2",
      connection_ref: "tcp://10.0.0.2:7000",
      state: "pending",
      revision: 1,
    })),
    nodeCheck: vi.fn(async () => ({
      check: capability(),
      trusted: true,
      identity_state: "confirmed",
    })),
    listNodeCapabilities: vi.fn(async () => [capability()]),
    ...overrides,
  } as unknown as LuWuClient;
  return client as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
}

/** 进入某个节点的详情（主从双栏默认不自动选中，需要点一下「查看节点」）。 */
async function openFirstNode() {
  fireEvent.click(screen.getByRole("button", { name: "查看节点" }));
  await waitFor(() => expect(screen.getByLabelText("检查方式")).toBeTruthy());
}

/** withClipboard 临时挂一个剪贴板替身，结束后原样还原。 */
async function withClipboard<T>(value: unknown, run: () => Promise<T>): Promise<T> {
  const original = Object.getOwnPropertyDescriptor(navigator, "clipboard");
  Object.defineProperty(navigator, "clipboard", { value, configurable: true });
  try {
    return await run();
  } finally {
    if (original) Object.defineProperty(navigator, "clipboard", original);
    else delete (navigator as unknown as { clipboard?: unknown }).clipboard;
  }
}

describe("节点页", () => {
  it("列出节点与入口核实摘要，登记节点走抽屉提交四个字段，成功后收起并自动选中新节点", async () => {
    let created: NodeView | null = null;
    const client = makeClient({
      listNodes: vi.fn(async () => (created ? [node(), created] : [node()])),
      createNode: vi.fn(async (input: {
        display_name: string;
        allowed_root: string;
        os: string;
        connection_ref: string;
      }) => {
        created = node({
          id: "node-2",
          display_name: input.display_name,
          os: input.os,
          allowed_root: input.allowed_root,
          revision: 1,
          endpoints: [
            { id: "ep-9", connection_ref: input.connection_ref, state: "pending", revision: 1 },
          ],
        });
        return created;
      }),
    });
    render(<NodesPage client={client} />);

    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    expect(screen.getByText("未确认")).toBeTruthy();
    expect(screen.getByText(/unix:\/\/\/run\/luwu.sock（待核实）/)).toBeTruthy();
    // 渐进式披露：首屏不铺登记表单，只有「登记节点」入口。
    expect(screen.queryByLabelText("节点显示名")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "登记节点" }));
    const drawer = screen.getByRole("dialog", { name: "登记节点" });
    fireEvent.change(within(drawer).getByLabelText("节点显示名"), { target: { value: "远端机" } });
    fireEvent.change(within(drawer).getByLabelText("允许的根目录"), { target: { value: "/srv/luwu" } });
    fireEvent.change(within(drawer).getByLabelText("操作系统"), { target: { value: "darwin" } });
    fireEvent.change(within(drawer).getByLabelText("连接地址"), {
      target: { value: "tcp://10.0.0.2:7000" },
    });
    fireEvent.click(within(drawer).getByRole("button", { name: "登记节点" }));

    await waitFor(() =>
      expect(client.createNode).toHaveBeenCalledWith({
        display_name: "远端机",
        allowed_root: "/srv/luwu",
        os: "darwin",
        connection_ref: "tcp://10.0.0.2:7000",
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "登记节点" })).toBeNull());
    await waitFor(() => expect(client.listNodes).toHaveBeenCalledTimes(2));
    // 登记成功后自动选中新节点，右侧详情落到它。
    await waitFor(() => expect(screen.getByRole("heading", { name: "远端机" })).toBeTruthy());
  });

  it("登记节点抽屉可用 ESC 关闭且不发请求，重开不残留草稿（有输入时先弹脏表单确认条）", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "登记节点" }));
    const drawer = screen.getByRole("dialog", { name: "登记节点" });
    fireEvent.change(within(drawer).getByLabelText("节点显示名"), { target: { value: "写了一半" } });
    fireEvent.keyDown(document, { key: "Escape" });

    // 已输入未提交：Escape 不直接丢弃草稿，先出现「表单有未保存的改动」确认条（#72 P1-04）。
    expect(screen.getByRole("dialog", { name: "登记节点" })).toBeTruthy();
    expect(screen.getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(screen.getByRole("button", { name: "放弃更改并关闭" }));

    expect(screen.queryByRole("dialog", { name: "登记节点" })).toBeNull();
    expect(client.createNode).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "登记节点" }));
    expect((screen.getByLabelText("节点显示名") as HTMLInputElement).value).toBe("");
  });

  it("追加端点走弹窗：ESC 关闭不发请求（有输入时先确认放弃），提交后收起并刷新节点", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await openFirstNode();
    await waitFor(() => expect(screen.getByLabelText("端点")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "追加端点" }));
    let dialog = screen.getByRole("dialog", { name: "追加连接端点" });
    fireEvent.change(within(dialog).getByLabelText("新的连接地址"), {
      target: { value: "tcp://10.0.0.2:7000" },
    });
    fireEvent.keyDown(document, { key: "Escape" });
    // 已输入未提交：先出现脏表单确认条，确认放弃后才关闭（#72 P1-04）。
    expect(screen.getByRole("dialog", { name: "追加连接端点" })).toBeTruthy();
    expect(screen.getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(screen.getByRole("button", { name: "放弃更改并关闭" }));
    expect(screen.queryByRole("dialog", { name: "追加连接端点" })).toBeNull();
    expect(client.addNodeEndpoint).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "追加端点" }));
    dialog = screen.getByRole("dialog", { name: "追加连接端点" });
    expect((within(dialog).getByLabelText("新的连接地址") as HTMLInputElement).value).toBe("");
    fireEvent.change(within(dialog).getByLabelText("新的连接地址"), {
      target: { value: "tcp://10.0.0.2:7000" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "追加端点" }));

    await waitFor(() => expect(client.addNodeEndpoint).toHaveBeenCalledWith("node-1", "tcp://10.0.0.2:7000"));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "追加连接端点" })).toBeNull());
    await waitFor(() => expect(client.listNodes).toHaveBeenCalledTimes(2));
  });

  it("发起观测检查并展示可信结论：绿色刻度标出节点观测（可信）与身份已确认", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await openFirstNode();

    // 默认 probe：不展开任何自报字段。
    expect(screen.queryByLabelText("自报的版本")).toBeNull();
    expect(screen.queryByRole("note")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "发起检查" }));
    await waitFor(() => expect(client.nodeCheck).toHaveBeenCalledWith("node-1", { mode: "probe" }));

    const result = await screen.findByLabelText("检查结果");
    expect(within(result).getByText(/节点观测（可信）/)).toBeTruthy();
    expect(within(result).getByText(/身份 已确认/)).toBeTruthy();
    expect(within(result).getByText("codex 1.2：可用")).toBeTruthy();
    expect(result.querySelector(".tick--ok")).toBeTruthy();
    expect(within(result).queryByText(/客户端自报（不可信）/)).toBeNull();
  });

  it("客户端自报：动态展开琥珀提示框与自报字段，结果标为不可信，不当成确认", async () => {
    const client = makeClient({
      nodeCheck: vi.fn(async () => ({
        check: capability({
          source: "client_report",
          trusted: false,
          decision: "unavailable",
          result: "unknown",
        }),
        trusted: false,
        identity_state: "unverified",
        note: "客户端自报只作记录；节点身份与工具可用性仍按未确认处理",
      })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await openFirstNode();

    expect(screen.queryByLabelText("自报的版本")).toBeNull();
    fireEvent.change(screen.getByLabelText("检查方式"), { target: { value: "self_report" } });
    const warning = screen.getByRole("note");
    expect(warning.textContent).toContain("客户端自报只作记录");

    fireEvent.change(screen.getByLabelText("自报的版本"), { target: { value: "0.4.0" } });
    fireEvent.change(screen.getByLabelText("自报的代号"), { target: { value: "3" } });
    fireEvent.change(screen.getByLabelText("自报的工具"), { target: { value: "codex:1.2:y" } });
    fireEvent.click(screen.getByRole("button", { name: "发起检查" }));

    await waitFor(() =>
      expect(client.nodeCheck).toHaveBeenCalledWith("node-1", {
        mode: "self_report",
        self_report: {
          claimed_version: "0.4.0",
          claimed_generation: 3,
          claimed_tools: [{ name: "codex", version: "1.2", available: true }],
        },
      }),
    );
    const result = await screen.findByLabelText("检查结果");
    expect(within(result).getByText(/客户端自报（不可信）/)).toBeTruthy();
    expect(within(result).getByText("否（客户端自报）")).toBeTruthy();
    expect(within(result).getByText(/仍按未确认处理/)).toBeTruthy();
    // 不可信结果绝不写成已确认，也不用可信的绿色刻度。
    expect(within(result).queryByText(/已确认/)).toBeNull();
    expect(result.querySelector(".tick--ok")).toBeNull();
  });

  it("能力快照记录子页签逐条列出，可信「节点观测」与「客户端自报」分开标记，可切回端点页签", async () => {
    const client = makeClient({
      listNodeCapabilities: vi.fn(async () => [
        capability({ id: "cap-1", missing: ["git"], degradations: ["no_tty"] }),
        capability({
          id: "cap-2",
          source: "client_report",
          trusted: false,
          decision: "unavailable",
          result: "unknown",
        }),
      ]),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await openFirstNode();

    // 默认停在「端点与检查」；能力快照在另一个子页签里。
    expect(screen.queryByLabelText("能力快照记录")).toBeNull();
    expect(screen.getByLabelText("端点")).toBeTruthy();

    await waitFor(() =>
      expect(within(screen.getByRole("button", { name: /能力快照记录/ })).getByText("2")).toBeTruthy(),
    );
    fireEvent.click(screen.getByRole("button", { name: /能力快照记录/ }));
    expect(screen.queryByLabelText("端点")).toBeNull();

    const section = await screen.findByLabelText("能力快照记录");
    await waitFor(() => expect(within(section).getAllByText("节点观测").length).toBeGreaterThan(0));
    expect(within(section).getByText("客户端自报")).toBeTruthy();
    expect(within(section).getByText("git")).toBeTruthy();
    expect(within(section).getByText("no_tty")).toBeTruthy();
    // 不可信那条不带绿色刻度，可信那条带。
    expect(section.querySelectorAll(".tick--ok").length).toBe(1);

    // 切回端点与检查。
    fireEvent.click(screen.getByRole("button", { name: /端点与检查/ }));
    expect(screen.getByLabelText("端点")).toBeTruthy();
    expect(screen.queryByLabelText("能力快照记录")).toBeNull();
  });

  it("搜索按名称、根目录或入口过滤，无匹配有交代，清空后恢复并可切换选中节点", async () => {
    const client = makeClient({
      listNodes: vi.fn(async () => [
        node(),
        node({
          id: "node-2",
          display_name: "远端机",
          identity_state: "confirmed",
          os: "darwin",
          allowed_root: "/Users/ci",
          endpoints: [
            { id: "ep-2", connection_ref: "tcp://10.0.0.2:7000", state: "verified", revision: 1 },
          ],
        }),
      ]),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());

    const search = screen.getByLabelText("搜索节点");
    const list = screen.getByLabelText("节点列表");
    fireEvent.change(search, { target: { value: "远端" } });
    expect(within(list).getByText("远端机")).toBeTruthy();
    expect(within(list).queryByText("本机")).toBeNull();
    expect(within(list).getByText("已确认")).toBeTruthy();
    expect(within(list).getByText(/tcp:\/\/10\.0\.0\.2:7000（已核实）/)).toBeTruthy();

    // 根目录与入口也能匹配。
    fireEvent.change(search, { target: { value: "/srv/luwu" } });
    expect(within(list).getByText("本机")).toBeTruthy();
    expect(within(list).queryByText("远端机")).toBeNull();
    fireEvent.change(search, { target: { value: "unix:///run/luwu.sock" } });
    expect(within(list).getByText("本机")).toBeTruthy();

    fireEvent.change(search, { target: { value: "不存在的节点" } });
    expect(screen.getByText("没有匹配的节点")).toBeTruthy();
    expect(screen.queryByLabelText("节点列表")).toBeNull();

    fireEvent.change(search, { target: { value: "" } });
    const rows = within(screen.getByLabelText("节点列表")).getAllByRole("listitem");
    fireEvent.click(within(rows[0]!).getByRole("button", { name: "查看节点" }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());
    fireEvent.click(within(rows[1]!).getByRole("button", { name: "查看节点" }));
    await waitFor(() => expect(screen.getByRole("heading", { name: "远端机" })).toBeTruthy());
    expect(within(rows[1]!).getByRole("button", { name: "查看节点" }).getAttribute("aria-pressed")).toBe("true");
    expect(within(rows[0]!).getByRole("button", { name: "查看节点" }).getAttribute("aria-pressed")).toBe("false");
  });

  it("节点列表整行点击选中，ArrowDown / ArrowUp 在节点间切换", async () => {
    const client = makeClient({
      listNodes: vi.fn(async () => [
        node(),
        node({
          id: "node-2",
          display_name: "远端机",
          identity_state: "confirmed",
          os: "darwin",
          allowed_root: "/Users/ci",
          endpoints: [
            { id: "ep-2", connection_ref: "tcp://10.0.0.2:7000", state: "verified", revision: 1 },
          ],
        }),
      ]),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());

    const rows = within(screen.getByLabelText("节点列表")).getAllByRole("listitem");
    expect(rows[0]!.getAttribute("data-selectable-row")).toBe("true");
    expect(rows[0]!.className).toContain("row--selectable");
    expect(rows[0]!.getAttribute("tabIndex")).toBe("0");

    // 点整行标题区域就能选中。
    fireEvent.click(within(rows[0]!).getByText("本机"));
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());
    expect(rows[0]!.className).toContain("row--selected");

    rows[0]!.focus();
    fireEvent.keyDown(rows[0]!, { key: "ArrowDown" });
    await waitFor(() => expect(screen.getByRole("heading", { name: "远端机" })).toBeTruthy());
    expect(document.activeElement).toBe(rows[1]);
    expect(rows[1]!.className).toContain("row--selected");
    expect(rows[0]!.className).not.toContain("row--selected");

    fireEvent.keyDown(rows[1]!, { key: "ArrowUp" });
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());
    expect(document.activeElement).toBe(rows[0]);
  });

  it("节点详情与端点的关键标识都带一键复制，复制内容与显示一致", async () => {
    const writeText = vi.fn(async () => undefined);
    const client = makeClient({
      listNodes: vi.fn(async () => [node({ trusted_capability_snapshot_id: "cap-snap-1" })]),
    });

    await withClipboard({ writeText }, async () => {
      render(<NodesPage client={client} />);
      await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
      await openFirstNode();

      fireEvent.click(screen.getByRole("button", { name: "复制节点 ID" }));
      expect(writeText).toHaveBeenLastCalledWith("node-1");
      fireEvent.click(screen.getByRole("button", { name: "复制允许的根目录" }));
      expect(writeText).toHaveBeenLastCalledWith("/srv/luwu");
      fireEvent.click(screen.getByRole("button", { name: "复制可信能力快照 ID" }));
      expect(writeText).toHaveBeenLastCalledWith("cap-snap-1");

      const endpointSection = screen.getByLabelText("端点");
      fireEvent.click(within(endpointSection).getByRole("button", { name: "复制连接地址" }));
      expect(writeText).toHaveBeenLastCalledWith("unix:///run/luwu.sock");
      fireEvent.click(within(endpointSection).getByRole("button", { name: "复制端点 ID" }));
      expect(writeText).toHaveBeenLastCalledWith("ep-1");
    });
  });

  it("没有节点时给出下一步，而不是空白", async () => {
    const client = makeClient({ listNodes: vi.fn(async () => []) });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("还没有节点")).toBeTruthy());
    expect(screen.getByText(/先登记一个节点和它的第一个入口/)).toBeTruthy();
  });

  it("登记节点抽屉的字段 ⓘ 展示约束与示例，示例可复制；Escape 只关浮层不关抽屉", async () => {
    const writeText = vi.fn(async () => undefined);
    const client = makeClient();
    await withClipboard({ writeText }, async () => {
      render(<NodesPage client={client} />);
      await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
      fireEvent.click(screen.getByRole("button", { name: "登记节点" }));
      const drawer = screen.getByRole("dialog", { name: "登记节点" });

      // 允许的根目录：说明里给出绝对路径约束与三个平台的示例，示例旁可复制。
      fireEvent.click(within(drawer).getByRole("button", { name: "允许的根目录填写说明" }));
      let popover = screen.getByRole("region", { name: "允许的根目录填写说明" });
      expect(within(popover).getByText("节点上允许仓库副本存在的绝对路径；不能包含 . 或 .. 路径段。")).toBeTruthy();
      expect(within(popover).getByText("必须是绝对路径")).toBeTruthy();
      expect(within(popover).getByText("不能包含 . 或 .. 路径段")).toBeTruthy();
      expect(within(popover).getByText("/srv/luwu")).toBeTruthy();
      expect(within(popover).getByText("/Users/you/work")).toBeTruthy();
      expect(within(popover).getByText("D:/luwu")).toBeTruthy();
      fireEvent.click(within(popover).getByRole("button", { name: /复制示例.*\/srv\/luwu/ }));
      expect(writeText).toHaveBeenLastCalledWith("/srv/luwu");

      // 第一次 Escape 只收起浮层并把焦点还给 ⓘ，抽屉还在。
      fireEvent.keyDown(document, { key: "Escape" });
      expect(screen.queryByRole("region", { name: "允许的根目录填写说明" })).toBeNull();
      expect(screen.getByRole("dialog", { name: "登记节点" })).toBeTruthy();
      expect(document.activeElement).toBe(
        within(drawer).getByRole("button", { name: "允许的根目录填写说明" }),
      );

      // 连接地址：说明里给出 --runtime-config 约束、字符限制与示例。
      fireEvent.click(within(drawer).getByRole("button", { name: "连接地址填写说明" }));
      popover = screen.getByRole("region", { name: "连接地址填写说明" });
      expect(within(popover).getByText(/--runtime-config/)).toBeTruthy();
      expect(within(popover).getByText("不能为空，不超过 200 字符")).toBeTruthy();
      expect(within(popover).getByText("不能含空白或控制字符")).toBeTruthy();
      expect(within(popover).getByText("mac-mini")).toBeTruthy();
      expect(within(popover).getByText("local-1")).toBeTruthy();
      fireEvent.click(within(popover).getByRole("button", { name: /复制示例.*mac-mini/ }));
      expect(writeText).toHaveBeenLastCalledWith("mac-mini");

      // 字段本身仍有合理 placeholder，且原有输入框仍能按标签命中。
      expect((within(drawer).getByLabelText("允许的根目录") as HTMLInputElement).placeholder).toContain(
        "/srv/luwu",
      );
      expect((within(drawer).getByLabelText("连接地址") as HTMLInputElement).placeholder).toContain(
        "mac-mini",
      );
      expect(client.createNode).not.toHaveBeenCalled();
    });
  });

  it("发起检查分区的字段 ⓘ 说明观测与自报的可信差别，自报字段给出格式示例", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await openFirstNode();

    fireEvent.click(screen.getByRole("button", { name: "检查方式填写说明" }));
    const modePopover = screen.getByRole("region", { name: "检查方式填写说明" });
    expect(within(modePopover).getByText(/唯一可信来源/)).toBeTruthy();
    expect(within(modePopover).getByText(/永远标为不可信/)).toBeTruthy();
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("region", { name: "检查方式填写说明" })).toBeNull();

    fireEvent.change(screen.getByLabelText("检查方式"), { target: { value: "self_report" } });
    fireEvent.click(screen.getByRole("button", { name: "自报的工具填写说明" }));
    const toolsPopover = screen.getByRole("region", { name: "自报的工具填写说明" });
    expect(within(toolsPopover).getByText("每行一个工具，格式：名字:版本:可用(y/n)")).toBeTruthy();
    expect(within(toolsPopover).getByText("codex:1.2.0:y")).toBeTruthy();
    expect((screen.getByLabelText("自报的工具") as HTMLTextAreaElement).placeholder).toBe(
      "codex:1.2.0:y",
    );
  });
});

describe("节点编辑（#68）", () => {
  it("节点详情头部提供「编辑节点」，修改显示名与允许根目录后带修订保存并刷新", async () => {
    let store: NodeView[] = [node()];
    const listNodes = vi.fn(async () => store);
    const updateNode = vi.fn(
      async (nodeId: string, input: { display_name: string; allowed_root: string }, revision: number) => {
        const found = store.find((item) => item.id === nodeId)!;
        const next = {
          ...found,
          display_name: input.display_name,
          allowed_root: input.allowed_root,
          revision: revision + 1,
        };
        store = [next];
        return next;
      },
    );
    const client = makeClient({ listNodes, updateNode });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await openFirstNode();

    fireEvent.click(screen.getByRole("button", { name: "编辑节点" }));
    const dialog = screen.getByRole("dialog", { name: "编辑节点" });
    const nameInput = within(dialog).getByLabelText("节点显示名") as HTMLInputElement;
    const rootInput = within(dialog).getByLabelText("允许的根目录") as HTMLInputElement;
    expect(nameInput.value).toBe("本机");
    expect(rootInput.value).toBe("/srv/luwu");

    // ⓘ 说明修改允许根目录会让既有预检过期；第一次 Escape 只关浮层不关弹窗。
    fireEvent.click(within(dialog).getByRole("button", { name: "允许的根目录填写说明" }));
    const popover = screen.getByRole("region", { name: "允许的根目录填写说明" });
    expect(within(popover).getByText(/既有预检会变为过期/)).toBeTruthy();
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("region", { name: "允许的根目录填写说明" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "编辑节点" })).toBeTruthy();

    // 空显示名不能保存。
    fireEvent.change(nameInput, { target: { value: "   " } });
    expect(
      (within(dialog).getByRole("button", { name: "保存节点" }) as HTMLButtonElement).disabled,
    ).toBe(true);

    fireEvent.change(nameInput, { target: { value: "构建机" } });
    fireEvent.change(rootInput, { target: { value: "/srv/luwu-v2" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "保存节点" }));

    await waitFor(() =>
      expect(updateNode).toHaveBeenCalledWith(
        "node-1",
        { display_name: "构建机", allowed_root: "/srv/luwu-v2" },
        2,
      ),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "编辑节点" })).toBeNull());
    // 刷新后节点详情跟着显示新名字与新的允许根目录。
    await waitFor(() => expect(screen.getByRole("heading", { name: "构建机" })).toBeTruthy());
    expect(listNodes.mock.calls.length).toBeGreaterThanOrEqual(2);
    expect(screen.getByText("/srv/luwu-v2")).toBeTruthy();

    // 重开弹窗：预填刷新后的新值，不残留上次草稿。
    fireEvent.click(screen.getByRole("button", { name: "编辑节点" }));
    const reopened = screen.getByRole("dialog", { name: "编辑节点" });
    expect((within(reopened).getByLabelText("节点显示名") as HTMLInputElement).value).toBe("构建机");
    expect((within(reopened).getByLabelText("允许的根目录") as HTMLInputElement).value).toBe(
      "/srv/luwu-v2",
    );
  });

  it("服务端拒绝节点修改时在弹窗内显示错误码并保留输入", async () => {
    const client = makeClient({
      updateNode: vi.fn(async () => {
        throw Object.assign(new Error("修订已变化"), {
          error: { code: "REVISION_CONFLICT", message: "修订已变化", retryable: false },
        });
      }),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await openFirstNode();

    fireEvent.click(screen.getByRole("button", { name: "编辑节点" }));
    const dialog = screen.getByRole("dialog", { name: "编辑节点" });
    fireEvent.change(within(dialog).getByLabelText("节点显示名"), { target: { value: "构建机" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "保存节点" }));

    await waitFor(() => expect(within(dialog).getByRole("alert").textContent).toContain("修订已变化"));
    expect(within(dialog).getByRole("alert").textContent).toContain("REVISION_CONFLICT");
    expect(screen.getByRole("dialog", { name: "编辑节点" })).toBeTruthy();
    expect((within(dialog).getByLabelText("节点显示名") as HTMLInputElement).value).toBe("构建机");
  });

  it("客户端没有 updateNode 时不出现编辑节点入口（老替身保持原样）", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await openFirstNode();
    expect(screen.queryByRole("button", { name: "编辑节点" })).toBeNull();
  });
});

describe("盲审修复（二）#72：节点表单的脏守卫与 region 角色", () => {
  it("编辑节点弹窗：改了显示名后 Escape 先弹确认条，放弃后复位", async () => {
    const updateNode = vi.fn(async () => node());
    const client = makeClient({ updateNode });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await openFirstNode();

    fireEvent.click(screen.getByRole("button", { name: "编辑节点" }));
    let dialog = screen.getByRole("dialog", { name: "编辑节点" });
    fireEvent.change(within(dialog).getByLabelText("节点显示名"), { target: { value: "改了一半" } });
    fireEvent.keyDown(document, { key: "Escape" });
    expect(within(dialog).getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(within(dialog).getByRole("button", { name: "放弃更改并关闭" }));
    expect(screen.queryByRole("dialog", { name: "编辑节点" })).toBeNull();
    expect(updateNode).not.toHaveBeenCalled();

    // 放弃后复位到节点当前值；没改动时 Escape 直接关闭。
    fireEvent.click(screen.getByRole("button", { name: "编辑节点" }));
    dialog = screen.getByRole("dialog", { name: "编辑节点" });
    expect((within(dialog).getByLabelText("节点显示名") as HTMLInputElement).value).toBe("本机");
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: "编辑节点" })).toBeNull();
  });

  it("检查结果块与托管任务块用 role=region 承载 aria-label（P2-06）", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await openFirstNode();
    fireEvent.click(screen.getByRole("button", { name: "发起检查" }));
    const result = await screen.findByLabelText("检查结果");
    expect(result.getAttribute("role")).toBe("region");
  });
});

describe("节点页生命周期操作闭环（#83）", () => {
  it("默认只调 listNodes() 不带参；「显示已归档」打开后才带 true 并给归档节点加徽标", async () => {
    const archivedNode = node({
      id: "node-2",
      display_name: "归档机",
      archived_at: 1700000000000,
      endpoints: [{ id: "ep-2", connection_ref: "tcp://10.0.0.9:7000", state: "verified", revision: 1 }],
    });
    const listNodes = vi.fn(async (includeArchived?: boolean) =>
      includeArchived ? [node(), archivedNode] : [node()],
    );
    const client = makeClient({ listNodes });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());

    // 默认关闭：首屏只调 listNodes()，不带任何参数，归档节点不显示。
    expect(listNodes.mock.calls[0]).toEqual([]);
    expect(screen.queryByText("归档机")).toBeNull();
    const toggle = screen.getByRole("button", { name: "显示已归档" });
    expect(toggle.getAttribute("aria-pressed")).toBe("false");

    fireEvent.click(toggle);
    await waitFor(() => expect(listNodes).toHaveBeenCalledWith(true));
    const archivedRow = (await screen.findByText("归档机")).closest("li");
    if (!archivedRow) throw new Error("缺少归档节点行");
    expect(archivedRow.textContent).toContain("已归档");
    expect(screen.getByRole("button", { name: "显示已归档" }).getAttribute("aria-pressed")).toBe("true");
  });

  it("移除节点要二次确认并带修订调 removeNode，确认后刷新节点列表", async () => {
    const removeNode = vi.fn(async () => ({ mode: "archived", node_id: "node-1", node: node({ archived_at: 1 }) }));
    const listNodes = vi.fn(async () => [node()]);
    const client = makeClient({ removeNode, listNodes });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await openFirstNode();

    fireEvent.click(screen.getByRole("button", { name: "移除节点" }));
    const dialog = screen.getByRole("dialog", { name: "移除节点" });
    expect(dialog.textContent).toContain("未产生观测快照或作业记录的节点将直接彻底删除");
    expect(dialog.textContent).toContain("不会删除节点磁盘上的任何文件");

    // 取消不发请求。
    fireEvent.click(within(dialog).getByRole("button", { name: "先不移除" }));
    expect(removeNode).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "移除节点" }));
    fireEvent.click(within(screen.getByRole("dialog", { name: "移除节点" })).getByRole("button", { name: "确认移除" }));
    await waitFor(() => expect(removeNode).toHaveBeenCalledWith("node-1", 2));
    await waitFor(() => expect(listNodes.mock.calls.length).toBeGreaterThanOrEqual(2));
    // 归档结果如实回显：已有历史记录 → 归档收起，不是彻底删除。
    expect(await screen.findByText(/已转为归档收起/)).toBeTruthy();
  });

  it("已归档节点详情给「恢复节点」而不是「移除节点」，点击调 restoreNode 并刷新", async () => {
    const archived = node({ archived_at: 1700000000000 });
    const restoreNode = vi.fn(async () => node({ revision: 3, archived_at: null }));
    const listNodes = vi.fn(async () => [archived]);
    const client = makeClient({ restoreNode, listNodes });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    // 归档节点没有检查区（#88），不能用 openFirstNode 等「检查方式」。
    fireEvent.click(screen.getByRole("button", { name: "查看节点" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "恢复节点" })).toBeTruthy());

    expect(screen.queryByRole("button", { name: "移除节点" })).toBeNull();
    const restore = screen.getByRole("button", { name: "恢复节点" });
    fireEvent.click(restore);
    await waitFor(() => expect(restoreNode).toHaveBeenCalledWith("node-1", 2));
    await waitFor(() => expect(listNodes.mock.calls.length).toBeGreaterThanOrEqual(2));
  });

  it("节点有多个端点时可移除多余端点（二次确认），只有一个端点时不出现移除入口", async () => {
    const multi = node({
      endpoints: [
        { id: "ep-1", connection_ref: "unix:///run/luwu.sock", state: "verified", revision: 1 },
        { id: "ep-2", connection_ref: "tcp://10.0.0.2:7000", state: "pending", revision: 1 },
      ],
    });
    const deleteNodeEndpoint = vi.fn(async () =>
      node({ endpoints: [{ id: "ep-1", connection_ref: "unix:///run/luwu.sock", state: "verified", revision: 1 }] }),
    );
    const client = makeClient({
      listNodes: vi.fn(async () => [multi]),
      deleteNodeEndpoint,
    });
    const { unmount } = render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await openFirstNode();

    fireEvent.click(screen.getByRole("button", { name: "移除端点 tcp://10.0.0.2:7000" }));
    const dialog = screen.getByRole("dialog", { name: "移除端点" });
    expect(dialog.textContent).toContain("tcp://10.0.0.2:7000");
    fireEvent.click(within(dialog).getByRole("button", { name: "确认移除" }));
    await waitFor(() => expect(deleteNodeEndpoint).toHaveBeenCalledWith("node-1", "ep-2"));
    // 确认操作完成后列表刷新（刷新后该节点只剩一个端点）。
    await waitFor(() => expect(client.listNodes).toHaveBeenCalledTimes(2));
    unmount();

    // 只有一个端点时不出现移除入口（默认替身节点只有一个端点）。
    const single = makeClient({
      deleteNodeEndpoint: vi.fn(async () => node()),
    });
    render(<NodesPage client={single} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await openFirstNode();
    expect(screen.queryByRole("button", { name: /移除端点/ })).toBeNull();
  });

  it("客户端没有 removeNode / restoreNode 时不出现对应入口（老替身保持原样）", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await openFirstNode();
    expect(screen.queryByRole("button", { name: "移除节点" })).toBeNull();
    expect(screen.queryByRole("button", { name: "恢复节点" })).toBeNull();
  });
});

describe("节点页：多 CLI 探测展示（#97）", () => {
  it("claude / pi 工具与 claude-auth / pi-auth 认证检查按工具数组呈现：可读名称、版本、可用状态与认证状态", async () => {
    const client = makeClient({
      listNodeCapabilities: vi.fn(async () => [
        capability({
          tools: [
            { name: "codex", version: "0.42.0", available: true },
            { name: "claude", version: "2.0.1", available: true },
            { name: "pi", version: "", available: false, detail: "path=none source=none" },
          ],
          auth: [
            { name: "codex-login", present: true, detail: "status=logged-in" },
            { name: "codex-auth", present: true },
            { name: "claude-auth", present: true, detail: "mode=0600" },
            { name: "pi-auth", present: false, detail: "missing" },
          ],
        }),
      ]),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await openFirstNode();
    fireEvent.click(screen.getByRole("button", { name: /能力快照记录/ }));

    const list = await screen.findByLabelText("CLI 探测");
    const rowOf = (label: string) => {
      const row = within(list).getByText(label).closest("li");
      if (!row) throw new Error(`缺少 CLI 行：${label}`);
      return row;
    };

    const claudeRow = rowOf("Claude Code（claude）");
    expect(claudeRow.textContent).toContain("可用");
    expect(claudeRow.textContent).toContain("版本 2.0.1");
    expect(claudeRow.textContent).toContain("claude 凭据文件：已找到凭据");
    expect(claudeRow.textContent).toContain("mode=0600");

    const codexRow = rowOf("Codex（codex）");
    expect(codexRow.textContent).toContain("版本 0.42.0");
    expect(codexRow.textContent).toContain("codex 登录状态：已登录");
    expect(codexRow.textContent).toContain("codex 凭据文件：已找到凭据");

    const piRow = rowOf("Pi（pi）");
    expect(piRow.textContent).toContain("不可用");
    expect(piRow.textContent).toContain("版本 未报告");
    expect(piRow.textContent).toContain("pi 凭据文件：未找到凭据");

    // 原有的「工具」汇总行保持原格式，不给老用例添乱。
    const section = screen.getByLabelText("能力快照记录");
    expect(section.textContent).toContain("claude 2.0.1：可用");
    expect(section.textContent).toContain("pi：不可用");
  });

  it("观测检查结果里也展示 CLI 探测：claude 可用、pi 不可用", async () => {
    const client = makeClient({
      nodeCheck: vi.fn(async () => ({
        check: capability({
          tools: [
            { name: "claude", version: "2.0.1", available: true },
            { name: "pi", version: "0.9.0", available: false },
          ],
          auth: [{ name: "claude-auth", present: true }],
        }),
        trusted: true,
        identity_state: "confirmed",
      })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await openFirstNode();
    fireEvent.click(screen.getByRole("button", { name: "发起检查" }));

    const result = await screen.findByLabelText("检查结果");
    const list = within(result).getByLabelText("CLI 探测");
    expect(list.textContent).toContain("Claude Code（claude）");
    expect(list.textContent).toContain("版本 2.0.1");
    expect(list.textContent).toContain("可用");
    expect(list.textContent).toContain("claude 凭据文件：已找到凭据");
    expect(list.textContent).toContain("Pi（pi）");
    expect(list.textContent).toContain("不可用");
    expect(list.textContent).toContain("认证：未报告");
    // 服务端没报 codex 的工具与认证，就不显示 codex 这一行。
    expect(within(list).queryByText("Codex（codex）")).toBeNull();
  });

  it("老服务端只报 tools 不带 auth 时：只列出返回的 CLI，认证写「未报告」，不出现认证检查汇总行", async () => {
    const client = makeClient({
      nodeCheck: vi.fn(async () => ({
        check: capability({ tools: [{ name: "claude", version: "2.0.1", available: true }] }),
        trusted: true,
        identity_state: "confirmed",
      })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await openFirstNode();
    fireEvent.click(screen.getByRole("button", { name: "发起检查" }));

    const result = await screen.findByLabelText("检查结果");
    const list = within(result).getByLabelText("CLI 探测");
    expect(within(list).getByText("Claude Code（claude）")).toBeTruthy();
    expect(list.textContent).toContain("版本 2.0.1");
    expect(list.textContent).toContain("认证：未报告");
    expect(within(list).queryByText("Pi（pi）")).toBeNull();
    expect(within(result).queryByText("认证检查")).toBeNull();
  });
});
