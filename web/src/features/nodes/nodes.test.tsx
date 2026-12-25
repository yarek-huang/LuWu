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
    addNodeEndpoint: vi.fn(async () => ({ id: "ep-2", connection_ref: "tcp://10.0.0.2:7000", state: "pending", revision: 1 })),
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

describe("节点页", () => {
  it("列出节点与入口状态，登记节点时把四个字段交给服务端", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);

    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    expect(screen.getByText("未确认")).toBeTruthy();
    expect(screen.getByText(/unix:\/\/\/run\/luwu.sock（待核实）/)).toBeTruthy();

    fireEvent.change(screen.getByLabelText("节点显示名"), { target: { value: "远端机" } });
    fireEvent.change(screen.getByLabelText("允许的根目录"), { target: { value: "/srv/luwu" } });
    fireEvent.change(screen.getByLabelText("操作系统"), { target: { value: "darwin" } });
    fireEvent.change(screen.getByLabelText("连接地址"), { target: { value: "tcp://10.0.0.2:7000" } });
    fireEvent.click(screen.getByRole("button", { name: "登记节点" }));

    await waitFor(() =>
      expect(client.createNode).toHaveBeenCalledWith({
        display_name: "远端机",
        allowed_root: "/srv/luwu",
        os: "darwin",
        connection_ref: "tcp://10.0.0.2:7000",
      }),
    );
  });

  it("追加端点、发起观测检查并展示可信结论", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "查看节点" }));
    await waitFor(() => expect(screen.getByLabelText("端点")).toBeTruthy());

    fireEvent.change(screen.getByLabelText("新的连接地址"), { target: { value: "tcp://10.0.0.2:7000" } });
    fireEvent.click(screen.getByRole("button", { name: "追加端点" }));
    await waitFor(() => expect(client.addNodeEndpoint).toHaveBeenCalledWith("node-1", "tcp://10.0.0.2:7000"));

    fireEvent.click(screen.getByRole("button", { name: "发起检查" }));
    await waitFor(() =>
      expect(client.nodeCheck).toHaveBeenCalledWith("node-1", { mode: "probe" }),
    );
    const result = await screen.findByLabelText("检查结果");
    expect(within(result).getByText(/节点观测（可信）/)).toBeTruthy();
    expect(within(result).getByText(/身份 已确认/)).toBeTruthy();
    expect(within(result).getByText("codex 1.2：可用")).toBeTruthy();
  });

  it("客户端自报如实标为不可信，不当成确认", async () => {
    const client = makeClient({
      nodeCheck: vi.fn(async () => ({
        check: capability({ source: "client_report", trusted: false, decision: "unavailable", result: "unknown" }),
        trusted: false,
        identity_state: "unverified",
        note: "客户端自报只作记录；节点身份与工具可用性仍按未确认处理",
      })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "查看节点" }));
    await waitFor(() => expect(screen.getByLabelText("检查方式")).toBeTruthy());

    fireEvent.change(screen.getByLabelText("检查方式"), { target: { value: "self_report" } });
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
  });

  it("能力记录按观测逐条列出，缺失与降级都显示", async () => {
    const client = makeClient({
      listNodeCapabilities: vi.fn(async () => [
        capability({ id: "cap-1", missing: ["git"], degradations: ["no_tty"] }),
        capability({ id: "cap-2", source: "client_report", trusted: false, decision: "unavailable", result: "unknown" }),
      ]),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "查看节点" }));

    const section = await screen.findByLabelText("能力");
    await waitFor(() => expect(within(section).getAllByText("节点观测").length).toBeGreaterThan(0));
    expect(within(section).getByText("客户端自报")).toBeTruthy();
    expect(within(section).getByText("git")).toBeTruthy();
    expect(within(section).getByText("no_tty")).toBeTruthy();
  });

  it("没有节点时给出下一步，而不是空白", async () => {
    const client = makeClient({ listNodes: vi.fn(async () => []) });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("还没有节点")).toBeTruthy());
    expect(screen.getByText(/先登记一个节点和它的第一个入口/)).toBeTruthy();
  });
});
