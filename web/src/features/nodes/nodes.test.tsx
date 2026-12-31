import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type {
  CapabilityView,
  LuWuClient,
  ManagedNodesView,
  NodeView,
  ProvisionJobView,
} from "../../api/client";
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

const job = (over: Partial<ProvisionJobView> = {}): ProvisionJobView => ({
  id: "job-1",
  node_id: "node-1",
  state: "failed",
  steps: [{ name: "probe", state: "failed", detail: "后台会话 holder 未运行" }],
  kind: "node_provision",
  error: "装配中止：下载运行组件超时",
  created_at: 5,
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

/** 主从双栏默认自动选中第一台机器：等详情标题出现即可。 */
async function waitDetail(name = "本机") {
  await waitFor(() => expect(screen.getByRole("heading", { name })).toBeTruthy());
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

const managedView = (over: Partial<ManagedNodesView> = {}): ManagedNodesView => ({
  enabled: true,
  profiles: [],
  jobs: [],
  packages: ["hc", "git", "codex"],
  package_details: [],
  ...over,
});

describe("节点页（#103 节点页大减法）", () => {
  it("列表行只留名称 + 状态胶囊 + 工具标签 + 机器地址：没有 UUID、修订徽标与「查看节点」按钮，且默认选中第一台", async () => {
    const remote = node({
      id: "node-2",
      display_name: "远端机",
      identity_state: "confirmed",
      os: "darwin",
      allowed_root: "/Users/ci",
      trusted_capability_snapshot_id: "snap-2",
      endpoints: [{ id: "ep-2", connection_ref: "tcp://10.0.0.2:7000", state: "verified", revision: 1 }],
    });
    const client = makeClient({
      listNodes: vi.fn(async () => [node(), remote]),
      listNodeCapabilities: vi.fn(async (id: string) =>
        id === "node-2"
          ? [
              capability({
                id: "cap-2",
                node_id: "node-2",
                // 服务端顺序：不可用的在前；界面把已确认可用的排前面。
                tools: [
                  { name: "codex", version: "0.9.0", available: false },
                  { name: "pi", version: "0.42.0", available: true },
                  { name: "claude", version: "2.1.4", available: true },
                ],
              }),
            ]
          : [capability()],
      ),
    });
    render(<NodesPage client={client} />);
    await waitDetail();

    const list = await screen.findByLabelText("节点列表");
    const rows = within(list).getAllByRole("listitem");
    expect(rows).toHaveLength(2);

    const first = rows[0]!;
    expect(first.textContent).toContain("本机");
    expect(first.textContent).toContain("待确认");
    expect(first.textContent).toContain("✓ codex");
    expect(first.textContent).toContain("unix:///run/luwu.sock");
    // 列表行不再出现 UUID、修订徽标与「查看节点」按钮。
    expect(within(first).queryByText("node-1")).toBeNull();
    expect(first.textContent).not.toContain("修订");
    expect(within(first).queryByRole("button")).toBeNull();
    expect(within(list).queryByRole("button", { name: "查看节点" })).toBeNull();

    const second = rows[1]!;
    expect(second.textContent).toContain("远端机");
    expect(second.textContent).toContain("可以干活");
    expect(second.textContent).toContain("tcp://10.0.0.2:7000");
    const tags = second.textContent ?? "";
    expect(tags.indexOf("✓ pi")).toBeGreaterThan(-1);
    expect(tags.indexOf("✓ claude")).toBeGreaterThan(-1);
    expect(tags.indexOf("✓ pi")).toBeLessThan(tags.indexOf("✕ codex"));
    expect(tags.indexOf("✓ claude")).toBeLessThan(tags.indexOf("✕ codex"));

    // 列表加载后默认选中第一台机器，详情落到它；工具小标签的胶囊语义也在行内。
    expect(first.className).toContain("row--selected");
    expect(within(first).getByText("待确认")).toBeTruthy();
    await waitDetail("本机");
  });

  it("零数据空状态：只见「还没有机器」+「接入第一台机器」，没有托管接入区块、受管软件包表格与任务记录入口", async () => {
    const client = makeClient({
      listNodes: vi.fn(async () => []),
      getManagedNodes: vi.fn(async () => managedView()),
      getManagedCredentials: vi.fn(async () => ({ keys: [], tokens: [] })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("还没有机器")).toBeTruthy());
    expect(screen.getByRole("button", { name: "接入第一台机器" })).toBeTruthy();

    // 首屏没有托管接入区、受管软件包列表，也没有 6 行空行。
    expect(screen.queryByLabelText("托管接入")).toBeNull();
    expect(screen.queryByLabelText("受管软件包")).toBeNull();
    expect(screen.queryByLabelText("受管软件包列表")).toBeNull();
    expect(screen.queryByText("任务记录")).toBeNull();
    expect(screen.queryByRole("listitem")).toBeNull();

    // 运维工具菜单里也没有「任务记录」常驻入口。
    fireEvent.click(screen.getByRole("button", { name: /运维工具/ }));
    const menu = screen.getByRole("menu", { name: "运维工具" });
    expect(menu.textContent).not.toContain("任务记录");
    expect(menu.textContent).not.toContain("装配任务日志");
  });

  it("未确认节点详情：人话原因 + 唯一的「一键检查并修复」，没有检查方式下拉与自报字段", async () => {
    const client = makeClient({
      listNodeCapabilities: vi.fn(async () => [
        capability({ degradations: ["holder_not_running"], decision: "unavailable" }),
      ]),
    });
    render(<NodesPage client={client} />);
    await waitDetail();

    const notice = await screen.findByRole("note", { name: "未确认原因" });
    await waitFor(() => expect(notice.textContent).toContain("后台会话（holder）未运行"));
    expect(screen.getByRole("button", { name: "一键检查并修复" })).toBeTruthy();
    // 自报永远不可能解除阻断：界面不再提供检查方式下拉与自报字段。
    expect(screen.queryByLabelText("检查方式")).toBeNull();
    expect(screen.queryByLabelText("自报的版本")).toBeNull();
    expect(screen.queryByLabelText("自报的代号")).toBeNull();
    expect(screen.queryByLabelText("自报的工具")).toBeNull();
    expect(screen.queryByRole("combobox", { name: "检查方式" })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "一键检查并修复" }));
    await waitFor(() => expect(client.nodeCheck).toHaveBeenCalledWith("node-1", { mode: "probe" }));

    const result = await screen.findByLabelText("检查结果");
    expect(result.getAttribute("role")).toBe("region");
    expect(within(result).getByText(/节点观测（可信）/)).toBeTruthy();
    expect(within(result).getByText(/身份 已确认/)).toBeTruthy();
    expect(within(result).getByText("codex 1.2：可用")).toBeTruthy();
    expect(result.querySelector(".tick--ok")).toBeTruthy();
    // 检查后刷新：Agent 工具与节点状态来自服务端刷新。
    await waitFor(() => expect((client.listNodes as ReturnType<typeof vi.fn>).mock.calls.length).toBeGreaterThanOrEqual(2));
  });

  it("接入失败就地长在节点详情：失败原因 + 展开失败日志 + 重试接入；页面与菜单没有「任务记录」", async () => {
    const retryProvisionJob = vi.fn(async () => job({ state: "running" }));
    const client = makeClient({
      listNodes: vi.fn(async () => [node()]),
      getManagedNodes: vi.fn(async () =>
        managedView({
          jobs: [
            job({
              id: "job-9",
              error: "装配中止：从镜像站下载运行组件超时",
              steps: [
                { name: "verify_host_key", state: "succeeded" },
                { name: "bootstrap", state: "failed", detail: "下载超时（curl exit 28）" },
              ],
            }),
          ],
        }),
      ),
      retryProvisionJob,
    });
    render(<NodesPage client={client} />);
    await waitDetail();

    const list = await screen.findByLabelText("节点列表");
    await waitFor(() => expect(within(list).getByText("接入失败")).toBeTruthy());

    const alert = screen.getByRole("alert", { name: "接入失败" });
    expect(alert.textContent).toContain("装配中止：从镜像站下载运行组件超时");

    // 失败日志默认收起，点「展开失败日志」才出现步骤明细。
    expect(screen.queryByLabelText("失败日志")).toBeNull();
    fireEvent.click(within(alert).getByRole("button", { name: "展开失败日志" }));
    const log = screen.getByLabelText("失败日志");
    expect(log.textContent).toContain("verify_host_key");
    expect(log.textContent).toContain("下载超时（curl exit 28）");
    expect(log.textContent).toContain("错误：装配中止");

    fireEvent.click(within(alert).getByRole("button", { name: "重试接入" }));
    await waitFor(() => expect(retryProvisionJob).toHaveBeenCalledWith("job-9"));

    // 失败就地展示，不再有全局任务列表可翻。
    expect(screen.queryByText("任务记录")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /运维工具/ }));
    const menu = screen.getByRole("menu", { name: "运维工具" });
    expect(menu.textContent).not.toContain("任务记录");
    expect(menu.textContent).not.toContain("装配任务日志");
  });

  it("运维工具菜单收着钥匙与主机信任、受管软件包缓存与手工登记入口；主按钮是「+ 接入机器」", async () => {
    const getManagedCredentials = vi.fn(async () => ({ keys: [], tokens: [] }));
    const client = makeClient({
      getManagedNodes: vi.fn(async () =>
        managedView({
          package_details: [
            { name: "hc", arch: "amd64", version: "0.1.23", available: true, source: "remote" },
          ],
        }),
      ),
      getManagedCredentials,
      getGitKnownHosts: vi.fn(async () => ({ hosts: [] })),
    });
    render(<NodesPage client={client} />);
    await waitDetail();

    const primary = screen.getByRole("button", { name: "+ 接入机器" });
    expect(primary.className).toContain("button--primary");
    expect(screen.queryByRole("button", { name: "登记节点" })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: /运维工具/ }));
    const menu = screen.getByRole("menu", { name: "运维工具" });
    expect(within(menu).getByRole("menuitem", { name: "钥匙与主机信任" })).toBeTruthy();
    expect(within(menu).getByRole("menuitem", { name: "受管软件包缓存（URL / SHA-256）" })).toBeTruthy();
    expect(within(menu).getByRole("menuitem", { name: "手工登记已有入口…" })).toBeTruthy();

    // 受管软件包缓存收进抽屉：目录逐条来自服务端，不再恒铺 6 行空行。
    fireEvent.click(within(menu).getByRole("menuitem", { name: "受管软件包缓存（URL / SHA-256）" }));
    const packagesDrawer = screen.getByRole("dialog", { name: "受管软件包缓存" });
    const pkgList = within(packagesDrawer).getByLabelText("受管软件包列表");
    expect(within(pkgList).getAllByRole("listitem")).toHaveLength(1);
    expect(pkgList.textContent).toContain("hc（主机控制器）");
    fireEvent.click(within(packagesDrawer).getByRole("button", { name: "关闭" }));

    // 钥匙与主机信任打开凭据管理抽屉（读受管凭据与 Git 主机信任）。
    fireEvent.click(screen.getByRole("button", { name: /运维工具/ }));
    fireEvent.click(
      within(screen.getByRole("menu", { name: "运维工具" })).getByRole("menuitem", {
        name: "钥匙与主机信任",
      }),
    );
    await waitFor(() => expect(getManagedCredentials).toHaveBeenCalled());

    // 手工登记已有入口…：手工路径降级进菜单，机器地址 placeholder 给 ssh:// 示例。
    fireEvent.click(screen.getByRole("button", { name: /运维工具/ }));
    fireEvent.click(
      within(screen.getByRole("menu", { name: "运维工具" })).getByRole("menuitem", {
        name: "手工登记已有入口…",
      }),
    );
    const drawer = screen.getByRole("dialog", { name: "手工登记已有入口" });
    expect((within(drawer).getByLabelText("机器地址") as HTMLInputElement).placeholder).toBe(
      "例如：ssh://user@host:22",
    );
  });

  it("托管未启用时退回手工登记：主按钮是「登记节点」，菜单只留手工登记入口", async () => {
    const client = makeClient({ getManagedNodes: vi.fn(async () => managedView({ enabled: false })) });
    render(<NodesPage client={client} />);
    await waitDetail();
    expect(screen.getByRole("button", { name: "登记节点" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "+ 接入机器" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /运维工具/ }));
    const menu = screen.getByRole("menu", { name: "运维工具" });
    expect(within(menu).queryByRole("menuitem", { name: "钥匙与主机信任" })).toBeNull();
    expect(within(menu).queryByRole("menuitem", { name: "受管软件包缓存（URL / SHA-256）" })).toBeNull();
    expect(within(menu).getByRole("menuitem", { name: "手工登记已有入口…" })).toBeTruthy();
  });

  it("从外部定位：initialNodeId 自动选中目标节点并高亮；整行点击后通知外壳当前节点", async () => {
    const remote = node({
      id: "node-2",
      display_name: "远端机",
      identity_state: "confirmed",
      endpoints: [{ id: "ep-2", connection_ref: "tcp://10.0.0.2:7000", state: "verified", revision: 1 }],
    });
    const onNodeFocus = vi.fn();
    const client = makeClient({ listNodes: vi.fn(async () => [node(), remote]) });
    render(<NodesPage client={client} initialNodeId="node-2" onNodeFocus={onNodeFocus} />);
    await waitDetail("远端机");

    const rows = within(screen.getByLabelText("节点列表")).getAllByRole("listitem");
    expect(rows[1]!.className).toContain("row--selected");
    expect(rows[1]!.getAttribute("data-located")).toBe("true");
    expect(rows[0]!.className).not.toContain("row--selected");
    expect(rows[0]!.getAttribute("data-located")).toBeNull();
    expect(onNodeFocus).not.toHaveBeenCalled();

    fireEvent.click(within(rows[0]!).getByText("本机"));
    await waitDetail("本机");
    expect(onNodeFocus).toHaveBeenCalledWith("node-1");
  });

  it("搜索按名称或机器地址过滤，无匹配有交代，清空后恢复；整行点击与 ArrowDown / ArrowUp 切换选中", async () => {
    const remote = node({
      id: "node-2",
      display_name: "远端机",
      identity_state: "confirmed",
      os: "darwin",
      allowed_root: "/Users/ci",
      endpoints: [{ id: "ep-2", connection_ref: "tcp://10.0.0.2:7000", state: "verified", revision: 1 }],
    });
    const client = makeClient({ listNodes: vi.fn(async () => [node(), remote]) });
    render(<NodesPage client={client} />);
    await waitDetail();

    const search = screen.getByLabelText("搜索节点");
    fireEvent.change(search, { target: { value: "远端" } });
    let list = screen.getByLabelText("节点列表");
    expect(within(list).getByText("远端机")).toBeTruthy();
    expect(within(list).queryByText("本机")).toBeNull();
    expect(within(list).getByText("可以干活")).toBeTruthy();
    expect(list.textContent).toContain("tcp://10.0.0.2:7000");

    fireEvent.change(search, { target: { value: "/srv/luwu" } });
    list = screen.getByLabelText("节点列表");
    expect(within(list).getByText("本机")).toBeTruthy();
    expect(within(list).queryByText("远端机")).toBeNull();

    fireEvent.change(search, { target: { value: "不存在的机器" } });
    expect(screen.getByText("没有匹配的机器")).toBeTruthy();
    expect(screen.queryByLabelText("节点列表")).toBeNull();

    fireEvent.change(search, { target: { value: "" } });
    const rows = within(screen.getByLabelText("节点列表")).getAllByRole("listitem");
    expect(rows[0]!.getAttribute("data-selectable-row")).toBe("true");
    expect(rows[0]!.getAttribute("tabIndex")).toBe("0");

    rows[0]!.focus();
    fireEvent.keyDown(rows[0]!, { key: "ArrowDown" });
    await waitDetail("远端机");
    expect(document.activeElement).toBe(rows[1]);
    expect(rows[1]!.className).toContain("row--selected");

    fireEvent.keyDown(rows[1]!, { key: "ArrowUp" });
    await waitDetail("本机");
    expect(document.activeElement).toBe(rows[0]);
  });

  it("详情 4 项人话事实 + 技术详情折叠 + Agent 工具平铺卡片", async () => {
    const client = makeClient({
      listNodes: vi.fn(async () => [
        node({ identity_state: "confirmed", trusted_capability_snapshot_id: "cap-snap-1", revision: 4 }),
      ]),
      listNodeCapabilities: vi.fn(async () => [
        capability({
          tools: [
            { name: "pi", version: "0.42.0", available: true },
            { name: "codex", version: "", available: false },
          ],
          auth: [{ name: "pi-auth", present: true, detail: "mode=0600" }],
        }),
      ]),
    });
    render(<NodesPage client={client} />);
    await waitDetail();

    // 4 项人话事实：机器地址、工作目录（Agent 代码落盘位置）、操作系统、身份确认。
    const facts = screen.getByText("工作目录（Agent 代码落盘位置）").closest(".facts")!;
    const factLabels = Array.from(facts.querySelectorAll("dt")).map((dt) => dt.textContent);
    expect(factLabels).toEqual(["机器地址", "工作目录（Agent 代码落盘位置）", "操作系统", "身份确认"]);
    expect(facts.textContent).toContain("unix:///run/luwu.sock");
    expect(facts.textContent).toContain("/srv/luwu");
    expect(facts.textContent).toContain("linux");
    expect(facts.textContent).toContain("已通过可信观测确认");
    // UUID / 修订 / 快照都不在首屏事实里。
    expect(facts.textContent).not.toContain("node-1");
    expect(facts.textContent).not.toContain("修订");

    // 技术详情默认折叠：节点 ID / 修订 / 快照都在里面。
    const tech = screen.getByText("技术详情（节点 ID、修订）").closest("details") as HTMLDetailsElement;
    expect(tech.open).toBe(false);
    expect(within(tech).getByText("node-1")).toBeTruthy();
    expect(within(tech).getByText("4")).toBeTruthy();
    expect(within(tech).getByText("cap-snap-1")).toBeTruthy();
    expect(screen.queryByText("可信能力快照")).toBeTruthy();

    // Agent 工具直接平铺成卡片，不再藏在「能力快照记录」页签里。
    const tools = await waitFor(() => {
      const section = screen.getByLabelText("Agent 工具");
      return section;
    });
    await waitFor(() => expect(within(tools).getByText("pi")).toBeTruthy());
    expect(tools.textContent).toContain("可用");
    expect(tools.textContent).toContain("版本 0.42.0");
    expect(tools.textContent).toContain("pi 凭据文件：已找到凭据");
    expect(tools.textContent).toContain("codex");
    expect(tools.textContent).toContain("未安装");
    expect(tools.textContent).toContain("如需使用，请先在节点安装后重新检查");
    // 已确认的机器给「重新检查」；不再有「能力快照记录」页签切换。
    expect(screen.getByRole("button", { name: "重新检查" })).toBeTruthy();
    expect(screen.queryByRole("navigation", { name: "节点子视图" })).toBeNull();
  });

  it("详情与机器的关键标识都带一键复制，复制内容与显示一致", async () => {
    const writeText = vi.fn(async () => undefined);
    const client = makeClient({
      listNodes: vi.fn(async () => [node({ trusted_capability_snapshot_id: "cap-snap-1" })]),
    });

    await withClipboard({ writeText }, async () => {
      render(<NodesPage client={client} />);
      await waitDetail();

      fireEvent.click(screen.getByRole("button", { name: "复制机器地址" }));
      expect(writeText).toHaveBeenLastCalledWith("unix:///run/luwu.sock");
      fireEvent.click(screen.getByRole("button", { name: "复制工作目录" }));
      expect(writeText).toHaveBeenLastCalledWith("/srv/luwu");
      fireEvent.click(screen.getByRole("button", { name: "复制节点 ID" }));
      expect(writeText).toHaveBeenLastCalledWith("node-1");
      fireEvent.click(screen.getByRole("button", { name: "复制可信能力快照 ID" }));
      expect(writeText).toHaveBeenLastCalledWith("cap-snap-1");

      const endpointSection = screen.getByLabelText("机器地址");
      fireEvent.click(
        within(endpointSection).getByRole("button", { name: "复制机器地址 unix:///run/luwu.sock" }),
      );
      expect(writeText).toHaveBeenLastCalledWith("unix:///run/luwu.sock");
    });
  });

  it("手工登记已有入口走抽屉提交四个字段，成功后收起并自动选中新节点", async () => {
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
    await waitDetail();

    // 渐进式披露：首屏不铺登记表单，手工登记在「运维工具 ▾」菜单里。
    expect(screen.queryByLabelText("节点显示名")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /运维工具/ }));
    fireEvent.click(
      within(screen.getByRole("menu", { name: "运维工具" })).getByRole("menuitem", {
        name: "手工登记已有入口…",
      }),
    );
    const drawer = screen.getByRole("dialog", { name: "手工登记已有入口" });
    fireEvent.change(within(drawer).getByLabelText("节点显示名"), { target: { value: "远端机" } });
    fireEvent.change(within(drawer).getByLabelText("工作目录"), { target: { value: "/srv/luwu" } });
    fireEvent.change(within(drawer).getByLabelText("操作系统"), { target: { value: "darwin" } });
    fireEvent.change(within(drawer).getByLabelText("机器地址"), {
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
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "手工登记已有入口" })).toBeNull());
    await waitFor(() => expect(client.listNodes).toHaveBeenCalledTimes(2));
    // 登记成功后自动选中新节点，右侧详情落到它。
    await waitDetail("远端机");
  });

  it("手工登记抽屉可用 ESC 关闭且不发请求，重开不残留草稿（有输入时先弹脏表单确认条）", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitDetail();

    const openDrawer = () => {
      fireEvent.click(screen.getByRole("button", { name: /运维工具/ }));
      fireEvent.click(
        within(screen.getByRole("menu", { name: "运维工具" })).getByRole("menuitem", {
          name: "手工登记已有入口…",
        }),
      );
    };

    openDrawer();
    const drawer = screen.getByRole("dialog", { name: "手工登记已有入口" });
    fireEvent.change(within(drawer).getByLabelText("节点显示名"), { target: { value: "写了一半" } });
    fireEvent.keyDown(document, { key: "Escape" });

    // 已输入未提交：Escape 不直接丢弃草稿，先出现「表单有未保存的改动」确认条（#72 P1-04）。
    expect(screen.getByRole("dialog", { name: "手工登记已有入口" })).toBeTruthy();
    expect(screen.getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(screen.getByRole("button", { name: "放弃更改并关闭" }));

    expect(screen.queryByRole("dialog", { name: "手工登记已有入口" })).toBeNull();
    expect(client.createNode).not.toHaveBeenCalled();

    openDrawer();
    expect((screen.getByLabelText("节点显示名") as HTMLInputElement).value).toBe("");
  });

  it("追加机器地址走弹窗：ESC 关闭不发请求（有输入时先确认放弃），提交后收起并刷新节点", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitDetail();
    await waitFor(() => expect(screen.getByLabelText("机器地址")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "追加机器地址" }));
    let dialog = screen.getByRole("dialog", { name: "追加机器地址" });
    fireEvent.change(within(dialog).getByLabelText("新的机器地址"), {
      target: { value: "tcp://10.0.0.2:7000" },
    });
    fireEvent.keyDown(document, { key: "Escape" });
    // 已输入未提交：先出现脏表单确认条，确认放弃后才关闭（#72 P1-04）。
    expect(screen.getByRole("dialog", { name: "追加机器地址" })).toBeTruthy();
    expect(screen.getByRole("alert").textContent).toContain("表单有未保存的改动");
    fireEvent.click(screen.getByRole("button", { name: "放弃更改并关闭" }));
    expect(screen.queryByRole("dialog", { name: "追加机器地址" })).toBeNull();
    expect(client.addNodeEndpoint).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "追加机器地址" }));
    dialog = screen.getByRole("dialog", { name: "追加机器地址" });
    expect((within(dialog).getByLabelText("新的机器地址") as HTMLInputElement).value).toBe("");
    fireEvent.change(within(dialog).getByLabelText("新的机器地址"), {
      target: { value: "tcp://10.0.0.2:7000" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "追加机器地址" }));

    await waitFor(() => expect(client.addNodeEndpoint).toHaveBeenCalledWith("node-1", "tcp://10.0.0.2:7000"));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "追加机器地址" })).toBeNull());
    await waitFor(() => expect(client.listNodes).toHaveBeenCalledTimes(2));
  });

  it("检查结果里展示 CLI 探测：claude 可用、pi 不可用；服务端没报的 CLI 不出现", async () => {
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
    await waitDetail();
    fireEvent.click(screen.getByRole("button", { name: "一键检查并修复" }));

    const result = await screen.findByLabelText("检查结果");
    const list = within(result).getByLabelText("CLI 探测");
    expect(list.textContent).toContain("Claude Code（claude）");
    expect(list.textContent).toContain("版本 2.0.1");
    expect(list.textContent).toContain("可用");
    expect(list.textContent).toContain("claude 凭据文件：已找到凭据");
    expect(list.textContent).toContain("Pi（pi）");
    expect(list.textContent).toContain("不可用");
    expect(list.textContent).toContain("认证：未报告");
    expect(within(list).queryByText("Codex（codex）")).toBeNull();
  });

  it("检查记录收进折叠区：可信「节点观测」与「客户端自报」分开标记", async () => {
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
    await waitDetail();

    const summary = await screen.findByText("检查记录（2 条）");
    const details = summary.closest("details") as HTMLDetailsElement;
    expect(details.open).toBe(false);
    fireEvent.click(summary);
    expect(details.open).toBe(true);

    const section = await screen.findByLabelText("能力快照记录");
    await waitFor(() => expect(within(section).getAllByText("节点观测").length).toBeGreaterThan(0));
    expect(within(section).getByText("客户端自报")).toBeTruthy();
    expect(within(section).getByText("git")).toBeTruthy();
    expect(within(section).getByText("no_tty")).toBeTruthy();
    expect(section.querySelectorAll(".tick--ok").length).toBe(1);
  });
});

describe("节点编辑（#68）", () => {
  it("节点详情头部提供「编辑节点」，修改显示名与工作目录后带修订保存并刷新", async () => {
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
    await waitDetail();

    fireEvent.click(screen.getByRole("button", { name: "编辑节点" }));
    const dialog = screen.getByRole("dialog", { name: "编辑节点" });
    const nameInput = within(dialog).getByLabelText("节点显示名") as HTMLInputElement;
    const rootInput = within(dialog).getByLabelText("工作目录") as HTMLInputElement;
    expect(nameInput.value).toBe("本机");
    expect(rootInput.value).toBe("/srv/luwu");

    // ⓘ 说明修改工作目录会让既有预检过期；第一次 Escape 只关浮层不关弹窗。
    fireEvent.click(within(dialog).getByRole("button", { name: "工作目录填写说明" }));
    const popover = screen.getByRole("region", { name: "工作目录填写说明" });
    expect(within(popover).getByText(/既有预检会变为过期/)).toBeTruthy();
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("region", { name: "工作目录填写说明" })).toBeNull();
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
    await waitDetail("构建机");
    expect(listNodes.mock.calls.length).toBeGreaterThanOrEqual(2);
    expect(screen.getByText("/srv/luwu-v2")).toBeTruthy();

    // 重开弹窗：预填刷新后的新值，不残留上次草稿。
    fireEvent.click(screen.getByRole("button", { name: "编辑节点" }));
    const reopened = screen.getByRole("dialog", { name: "编辑节点" });
    expect((within(reopened).getByLabelText("节点显示名") as HTMLInputElement).value).toBe("构建机");
    expect((within(reopened).getByLabelText("工作目录") as HTMLInputElement).value).toBe("/srv/luwu-v2");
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
    await waitDetail();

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
    await waitDetail();
    expect(screen.queryByRole("button", { name: "编辑节点" })).toBeNull();
  });
});

describe("盲审修复（二）#72：节点表单的脏守卫", () => {
  it("编辑节点弹窗：改了显示名后 Escape 先弹确认条，放弃后复位", async () => {
    const updateNode = vi.fn(async () => node());
    const client = makeClient({ updateNode });
    render(<NodesPage client={client} />);
    await waitDetail();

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
    await waitDetail();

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
    await waitDetail();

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
    await waitDetail();
    await waitFor(() => expect(screen.getByRole("button", { name: "恢复节点" })).toBeTruthy());

    expect(screen.queryByRole("button", { name: "移除节点" })).toBeNull();
    // 归档节点没有检查入口（#88），只留只读说明。
    expect(screen.getByText(/节点已归档：机器地址与检查都只读/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "一键检查并修复" })).toBeNull();

    const restore = screen.getByRole("button", { name: "恢复节点" });
    fireEvent.click(restore);
    await waitFor(() => expect(restoreNode).toHaveBeenCalledWith("node-1", 2));
    await waitFor(() => expect(listNodes.mock.calls.length).toBeGreaterThanOrEqual(2));
  });

  it("节点有多个机器地址时可移除多余地址（二次确认），只有一个地址时不出现移除入口", async () => {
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
    await waitDetail();

    fireEvent.click(screen.getByRole("button", { name: "移除机器地址 tcp://10.0.0.2:7000" }));
    const dialog = screen.getByRole("dialog", { name: "移除机器地址" });
    expect(dialog.textContent).toContain("tcp://10.0.0.2:7000");
    fireEvent.click(within(dialog).getByRole("button", { name: "确认移除" }));
    await waitFor(() => expect(deleteNodeEndpoint).toHaveBeenCalledWith("node-1", "ep-2"));
    // 确认操作完成后列表刷新（刷新后该节点只剩一个机器地址）。
    await waitFor(() => expect(client.listNodes).toHaveBeenCalledTimes(2));
    unmount();

    // 只有一个机器地址时不出现移除入口（默认替身节点只有一个地址）。
    const single = makeClient({
      deleteNodeEndpoint: vi.fn(async () => node()),
    });
    render(<NodesPage client={single} />);
    await waitDetail();
    expect(screen.queryByRole("button", { name: /移除机器地址/ })).toBeNull();
  });

  it("客户端没有 removeNode / restoreNode 时不出现对应入口（老替身保持原样）", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitDetail();
    expect(screen.queryByRole("button", { name: "移除节点" })).toBeNull();
    expect(screen.queryByRole("button", { name: "恢复节点" })).toBeNull();
  });
});
