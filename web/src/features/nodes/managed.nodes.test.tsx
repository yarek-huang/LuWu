import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import { ApiFailure } from "../../api/client";
import type {
  CapabilityView,
  LuWuClient,
  ManagedNodesView,
  ManagedPackageView,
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
  node_id: "node-2",
  state: "running",
  kind: "node_provision",
  steps: [
    { name: "connect", state: "running", detail: "正在用凭据引用连接目标主机" },
    { name: "install", state: "pending" },
  ],
  created_at: Date.UTC(2026, 2, 1, 12, 0, 0),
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
    getManagedNodes: vi.fn(async (): Promise<ManagedNodesView> => ({
      enabled: true,
      profiles: [],
      jobs: [],
      packages: ["hc", "git", "codex"],
    })),
    scanManagedNode: vi.fn(async () => ({
      host_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample",
      fingerprint: "SHA256:abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG",
    })),
    provisionNode: vi.fn(async () => job()),
    getProvisionJob: vi.fn(async () => job({ state: "succeeded" })),
    cancelProvisionJob: vi.fn(async () => job({ state: "cancelled" })),
    retryProvisionJob: vi.fn(async () => job({ id: "job-2", state: "queued" })),
    ...overrides,
  } as unknown as LuWuClient;
  return client as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
}

/** openManagedDrawer 打开托管接入抽屉。 */
async function openManagedDrawer() {
  fireEvent.click(screen.getByRole("button", { name: /托管接入节点/ }));
  return screen.getByRole("dialog", { name: "托管接入节点" });
}

/** fillConnect 填好四个连接字段，但不扫描。 */
function fillConnect(
  drawer: HTMLElement,
  values: { host?: string; port?: string; user?: string; credential?: string } = {},
) {
  fireEvent.change(within(drawer).getByLabelText("SSH 主机"), {
    target: { value: values.host ?? "10.0.0.2" },
  });
  fireEvent.change(within(drawer).getByLabelText("SSH 端口"), {
    target: { value: values.port ?? "22" },
  });
  fireEvent.change(within(drawer).getByLabelText("SSH 用户"), {
    target: { value: values.user ?? "ubuntu" },
  });
  fireEvent.change(within(drawer).getByLabelText("凭据引用"), {
    target: { value: values.credential ?? "agent" },
  });
}

/** scanAndVerify 走完扫描与带外核对勾选。 */
async function scanAndVerify(drawer: HTMLElement) {
  fillConnect(drawer);
  fireEvent.click(within(drawer).getByRole("button", { name: /扫描主机公钥/ }));
  const section = await within(drawer).findByLabelText("主机公钥指纹");
  fireEvent.click(within(section).getByLabelText("我已带外核对指纹"));
  return section;
}

describe("节点页：未启用托管接入时保持原样", () => {
  it("服务端明确 enabled=false 时不出现托管入口，手工登记一行都不变", async () => {
    const client = makeClient({
      getManagedNodes: vi.fn(async () => ({
        enabled: false,
        profiles: [],
        jobs: [],
        packages: [],
      })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await waitFor(() => expect(client.getManagedNodes).toHaveBeenCalled());

    expect(screen.queryByRole("button", { name: /托管接入节点/ })).toBeNull();
    expect(screen.queryByLabelText("托管接入")).toBeNull();
    expect(screen.getByText(/节点按人工登记：服务不会扫描、探测或安装任何东西/)).toBeTruthy();
    expect(screen.getByRole("button", { name: /登记节点/ })).toBeTruthy();
  });

  it("读不到托管状态（请求失败或旧服务没有这个接口）时也不出现托管入口", async () => {
    const failing = makeClient({
      getManagedNodes: vi.fn(async () => {
        throw new Error("404 not found");
      }),
    });
    const { unmount } = render(<NodesPage client={failing} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    expect(screen.queryByRole("button", { name: /托管接入节点/ })).toBeNull();
    expect(screen.queryByLabelText("托管接入")).toBeNull();
    unmount();

    // 旧客户端根本没有 getManagedNodes：连请求都不会发。
    const legacy = {
      listNodes: vi.fn(async () => [node()]),
      createNode: vi.fn(),
      addNodeEndpoint: vi.fn(),
      nodeCheck: vi.fn(),
      listNodeCapabilities: vi.fn(async () => []),
    } as unknown as LuWuClient;
    render(<NodesPage client={legacy} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    expect(screen.queryByRole("button", { name: /托管接入节点/ })).toBeNull();
  });
});

describe("节点页：托管接入（显式启用）", () => {
  it("扫描展示主机公钥指纹，未勾选带外核对就不能装配；装配新建节点并显示步骤状态", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());

    let drawer = await openManagedDrawer();
    fillConnect(drawer, { host: "10.0.0.2", port: "2222", user: "ubuntu" });
    fireEvent.click(within(drawer).getByRole("button", { name: /扫描主机公钥/ }));

    await waitFor(() =>
      expect(client.scanManagedNode).toHaveBeenCalledWith({
        host: "10.0.0.2",
        port: 2222,
        user: "ubuntu",
        credential_ref: "agent",
      }),
    );

    const fingerprint = await within(drawer).findByLabelText("主机公钥指纹");
    expect(fingerprint.textContent).toContain("SHA256:abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG");
    expect(fingerprint.textContent).toContain("带外核对");

    // 扫描到了不等于核对过了：没勾选之前装配段与装配按钮都不出现。
    expect(within(drawer).queryByRole("button", { name: "装配" })).toBeNull();
    fireEvent.click(within(fingerprint).getByLabelText("我已带外核对指纹"));

    const provisionSection = await within(drawer).findByLabelText("装配受管软件");
    expect((within(provisionSection).getByLabelText("连接地址") as HTMLInputElement).value).toBe(
      "ssh://ubuntu@10.0.0.2:2222",
    );
    fireEvent.change(within(provisionSection).getByLabelText("节点显示名"), {
      target: { value: "远端机" },
    });
    fireEvent.change(within(provisionSection).getByLabelText("允许的根目录"), {
      target: { value: "/srv/luwu" },
    });
    fireEvent.click(within(provisionSection).getByRole("button", { name: "装配" }));

    await waitFor(() =>
      expect(client.createNode).toHaveBeenCalledWith({
        display_name: "远端机",
        allowed_root: "/srv/luwu",
        os: "linux",
        connection_ref: "ssh://ubuntu@10.0.0.2:2222",
      }),
    );
    await waitFor(() =>
      expect(client.provisionNode).toHaveBeenCalledWith("node-2", {
        host: "10.0.0.2",
        port: 2222,
        user: "ubuntu",
        credential_ref: "agent",
        host_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample",
        packages: ["hc", "git", "codex"],
      }),
    );

    const panel = await screen.findByRole("region", { name: "装配步骤日志" });
    // 任务本身与进行中的那一步都写着「进行中」。
    expect(within(panel).getAllByText("进行中")).toHaveLength(2);
    expect(within(panel).getByText("connect")).toBeTruthy();
    expect(within(panel).getByText("正在用凭据引用连接目标主机")).toBeTruthy();
    expect(within(panel).getByText("待开始")).toBeTruthy();
  });

  it("连接信息一改，上一次扫描就作废，必须重新扫描并核对", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());

    const drawer = await openManagedDrawer();
    await scanAndVerify(drawer);
    expect(within(drawer).getByLabelText("装配受管软件")).toBeTruthy();

    fireEvent.change(within(drawer).getByLabelText("SSH 主机"), {
      target: { value: "10.0.0.9" },
    });
    expect(within(drawer).queryByLabelText("主机公钥指纹")).toBeNull();
    expect(within(drawer).queryByLabelText("装配受管软件")).toBeNull();
    expect(within(drawer).queryByRole("button", { name: "装配" })).toBeNull();
  });

  it("装配现有节点复用已登记节点：不新建节点，只对选中的节点发起装配", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());

    const drawer = await openManagedDrawer();
    await scanAndVerify(drawer);

    fireEvent.click(
      within(within(drawer).getByLabelText("装配受管软件")).getByRole("button", {
        name: "装配现有节点",
      }),
    );
    const provisionSection = within(drawer).getByLabelText("装配受管软件");
    fireEvent.change(within(provisionSection).getByLabelText("装配到已有节点"), {
      target: { value: "node-1" },
    });
    // 选中节点后展示它已登记的根目录与第一个连接地址，让人知道装配会落到哪里。
    expect(provisionSection.textContent).toContain("/srv/luwu");
    expect(provisionSection.textContent).toContain("unix:///run/luwu.sock");

    fireEvent.click(within(provisionSection).getByRole("button", { name: "装配" }));

    await waitFor(() =>
      expect(client.provisionNode).toHaveBeenCalledWith("node-1", {
        host: "10.0.0.2",
        port: 22,
        user: "ubuntu",
        credential_ref: "agent",
        host_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample",
        packages: ["hc", "git", "codex"],
      }),
    );
    expect(client.createNode).not.toHaveBeenCalled();
  });

  it("一个受管软件都不选就不能装配，提交时只带勾选的项目", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());

    const drawer = await openManagedDrawer();
    await scanAndVerify(drawer);
    const provisionSection = within(drawer).getByLabelText("装配受管软件");

    fireEvent.change(within(provisionSection).getByLabelText("节点显示名"), {
      target: { value: "远端机" },
    });
    fireEvent.change(within(provisionSection).getByLabelText("允许的根目录"), {
      target: { value: "/srv/luwu" },
    });

    // 默认全选三项；全部取消后装配按钮锁住。
    fireEvent.click(within(provisionSection).getByLabelText("hc（主机控制器）"));
    fireEvent.click(within(provisionSection).getByLabelText("git（版本控制）"));
    fireEvent.click(within(provisionSection).getByLabelText("codex（编码程序）"));
    const assemble = within(provisionSection).getByRole("button", { name: "装配" });
    expect((assemble as HTMLButtonElement).disabled).toBe(true);
    expect(provisionSection.textContent).toContain("还没有选择任何受管软件");

    // 只勾回 git：提交时只带这一项。
    fireEvent.click(within(provisionSection).getByLabelText("git（版本控制）"));
    expect((assemble as HTMLButtonElement).disabled).toBe(false);
    fireEvent.click(assemble);
    await waitFor(() =>
      expect(client.provisionNode).toHaveBeenCalledWith("node-2", expect.objectContaining({ packages: ["git"] })),
    );
  });

  it("连接表单只收凭据引用：四个字段里没有装私钥正文的地方，说明也写明不粘贴", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());

    const drawer = await openManagedDrawer();
    // 连接信息只有主机、端口、用户与凭据引用四个输入框，没有私钥文本框。
    expect(within(drawer).getAllByRole("textbox")).toHaveLength(4);
    expect(drawer.textContent).toContain("不要粘贴私钥");

    fireEvent.click(within(drawer).getByRole("button", { name: "凭据引用填写说明" }));
    const tip = await screen.findByRole("region", { name: "凭据引用填写说明" });
    expect(tip.textContent).toContain("绝不粘贴私钥正文");
    expect(tip.textContent).toContain("agent");
    expect(tip.textContent).toContain("deploy_key");
    expect(tip.textContent).not.toContain("agent:default");
    expect(tip.textContent).not.toContain("key:deploy");
    expect(
      (within(drawer).getByLabelText("凭据引用") as HTMLInputElement).placeholder,
    ).toContain("deploy_key");

    // 扫描请求里只有连接信息与凭据引用，没有任何其它字段。
    fillConnect(drawer, { credential: "agent" });
    fireEvent.click(within(drawer).getByRole("button", { name: /扫描主机公钥/ }));
    await waitFor(() =>
      expect(client.scanManagedNode).toHaveBeenCalledWith({
        host: "10.0.0.2",
        port: 22,
        user: "ubuntu",
        credential_ref: "agent",
      }),
    );
  });

  it("任务在跑时可以取消；失败与取消之后可以重试，重试只发空对象", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());

    const drawer = await openManagedDrawer();
    await scanAndVerify(drawer);
    const provisionSection = within(drawer).getByLabelText("装配受管软件");
    fireEvent.change(within(provisionSection).getByLabelText("节点显示名"), {
      target: { value: "远端机" },
    });
    fireEvent.change(within(provisionSection).getByLabelText("允许的根目录"), {
      target: { value: "/srv/luwu" },
    });
    fireEvent.click(within(provisionSection).getByRole("button", { name: "装配" }));

    const panel = await screen.findByRole("region", { name: "装配步骤日志" });
    fireEvent.click(within(panel).getByRole("button", { name: "取消装配" }));
    await waitFor(() => expect(client.cancelProvisionJob).toHaveBeenCalledWith("job-1"));

    // 服务端回的是「已取消」：这时才出现重试。
    await waitFor(() =>
      expect(within(screen.getByRole("region", { name: "装配步骤日志" })).getByText("已取消")).toBeTruthy(),
    );
    fireEvent.click(
      within(screen.getByRole("region", { name: "装配步骤日志" })).getByRole("button", { name: /重试装配/ }),
    );
    await waitFor(() => expect(client.retryProvisionJob).toHaveBeenCalledWith("job-1"));
  });

  it("任务状态未知时给出核对路径，不显示成完成也不自动重试", async () => {
    const client = makeClient({
      provisionNode: vi.fn(async () => job({ state: "unknown", steps: [] })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());

    const drawer = await openManagedDrawer();
    await scanAndVerify(drawer);
    const provisionSection = within(drawer).getByLabelText("装配受管软件");
    fireEvent.change(within(provisionSection).getByLabelText("节点显示名"), {
      target: { value: "远端机" },
    });
    fireEvent.change(within(provisionSection).getByLabelText("允许的根目录"), {
      target: { value: "/srv/luwu" },
    });
    fireEvent.click(within(provisionSection).getByRole("button", { name: "装配" }));

    const panel = await screen.findByRole("region", { name: "装配步骤日志" });
    expect(within(panel).getByText("状态未知，需要核对")).toBeTruthy();
    expect(within(panel).queryByRole("button", { name: /重试装配/ })).toBeNull();
    expect(within(panel).queryByText("已完成")).toBeNull();

    fireEvent.click(within(panel).getByRole("button", { name: /重新核对状态/ }));
    await waitFor(() => expect(client.getProvisionJob).toHaveBeenCalledWith("job-1"));
  });

  it("认证被阻塞时说清楚下一步，不自动重试", async () => {
    const client = makeClient({
      provisionNode: vi.fn(async () =>
        job({
          state: "failed",
          error: "ssh: handshake failed: Permission denied (publickey)",
          steps: [{ name: "connect", state: "failed", detail: "Permission denied (publickey)" }],
        }),
      ),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());

    const drawer = await openManagedDrawer();
    await scanAndVerify(drawer);
    const provisionSection = within(drawer).getByLabelText("装配受管软件");
    fireEvent.change(within(provisionSection).getByLabelText("节点显示名"), {
      target: { value: "远端机" },
    });
    fireEvent.change(within(provisionSection).getByLabelText("允许的根目录"), {
      target: { value: "/srv/luwu" },
    });
    fireEvent.click(within(provisionSection).getByRole("button", { name: "装配" }));

    const blocked = await screen.findByLabelText("认证被阻塞");
    expect(blocked.textContent).toContain("authorized_keys");
    expect(client.retryProvisionJob).not.toHaveBeenCalled();
    expect(client.provisionNode).toHaveBeenCalledTimes(1);
  });

  it("已托管的连接画像与任务记录来自服务端，可直接取消或重试", async () => {
    const client = makeClient({
      getManagedNodes: vi.fn(async () => ({
        enabled: true,
        profiles: [
          {
            node_id: "node-1",
            host: "10.0.0.2",
            port: 22,
            user: "ubuntu",
            credential_ref: "agent",
            host_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample",
          },
        ],
        // 任务挂在当前列出的节点上：托管接入区只列出可见节点的任务（#86）。
        jobs: [job({ id: "job-9", node_id: "node-1", state: "failed", error: "远端装配失败", steps: [] })],
        packages: ["hc", "git", "codex"],
      })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getAllByText("本机").length).toBeGreaterThan(0));

    const managed = await screen.findByLabelText("托管接入");
    const row = within(managed).getByText("已托管").closest("li")!;
    expect(row.textContent).toContain("10.0.0.2:22");
    expect(row.textContent).toContain("ubuntu");
    expect(row.textContent).toContain("agent");
    expect(within(managed).getByText("远端装配失败")).toBeTruthy();

    fireEvent.click(within(managed).getByRole("button", { name: /重试装配/ }));
    await waitFor(() => expect(client.retryProvisionJob).toHaveBeenCalledWith("job-9"));

    // 从画像点「重新装配」会把连接信息带进抽屉，不用从头再填。
    fireEvent.click(within(managed).getByRole("button", { name: "重新装配" }));
    const drawer = screen.getByRole("dialog", { name: "托管接入节点" });
    expect((within(drawer).getByLabelText("SSH 主机") as HTMLInputElement).value).toBe("10.0.0.2");
    expect((within(drawer).getByLabelText("SSH 用户") as HTMLInputElement).value).toBe("ubuntu");
    // 带进来的连接信息仍需重新扫描并带外核对，界面不会沿用上一次的信任。
    expect(within(drawer).queryByLabelText("主机公钥指纹")).toBeNull();
    expect(within(drawer).queryByRole("button", { name: "装配" })).toBeNull();
  });

  it("状态未知的作业占着节点锁：先核对，再显式勾选第二道确认才允许结束，且不给重试", async () => {
    const client = makeClient({
      getManagedNodes: vi.fn(async () => ({
        enabled: true,
        profiles: [],
        jobs: [job({ id: "job-7", node_id: "node-1", state: "unknown", steps: [] })],
        packages: ["hc", "git", "codex"],
      })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());

    const managed = await screen.findByLabelText("托管接入");
    const panel = within(managed).getByRole("region", { name: "托管任务 job-7" });
    expect(within(panel).getByText("状态未知，需要核对")).toBeTruthy();
    expect(panel.textContent).toContain("作业锁");
    // 未知作业没有「重试装配」这条捷径。
    expect(within(panel).queryByRole("button", { name: /重试装配/ })).toBeNull();

    const resolve = within(panel).getByRole("button", {
      name: "已核对，结束此作业",
    }) as HTMLButtonElement;
    expect(resolve.disabled).toBe(true);
    fireEvent.click(within(panel).getByLabelText("我已在目标节点上核对过实际结果"));
    expect(resolve.disabled).toBe(false);
    fireEvent.click(resolve);

    await waitFor(() => expect(client.cancelProvisionJob).toHaveBeenCalledWith("job-7"));
    expect(client.retryProvisionJob).not.toHaveBeenCalled();
  });

  it("装配进行中遇到未知状态：抽屉里也只给核对与结束，不给重试", async () => {
    const client = makeClient({
      provisionNode: vi.fn(async () => job({ state: "unknown", steps: [] })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());

    const drawer = await openManagedDrawer();
    await scanAndVerify(drawer);
    const provisionSection = within(drawer).getByLabelText("装配受管软件");
    fireEvent.change(within(provisionSection).getByLabelText("节点显示名"), {
      target: { value: "远端机" },
    });
    fireEvent.change(within(provisionSection).getByLabelText("允许的根目录"), {
      target: { value: "/srv/luwu" },
    });
    fireEvent.click(within(provisionSection).getByRole("button", { name: "装配" }));

    const panel = await screen.findByRole("region", { name: "装配步骤日志" });
    expect(within(panel).queryByRole("button", { name: /重试装配/ })).toBeNull();
    fireEvent.click(within(panel).getByLabelText("我已在目标节点上核对过实际结果"));
    fireEvent.click(within(panel).getByRole("button", { name: "已核对，结束此作业" }));
    await waitFor(() => expect(client.cancelProvisionJob).toHaveBeenCalledWith("job-1"));
  });

  it("凭据引用接入受管 SSH 钥匙：点选 luwu-default 看到免密授权命令；粘贴 user@host:port 自动拆填", async () => {
    const client = makeClient({
      getManagedCredentials: vi.fn(async () => ({
        enabled: true,
        keys: [
          {
            name: "luwu-default",
            public_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIdefaultkey",
            fingerprint: "SHA256:defaultkeyfingerprint",
            authorized_keys_cmd:
              "mkdir -p ~/.ssh && echo 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIdefaultkey' >> ~/.ssh/authorized_keys",
            managed: true,
          },
        ],
        tokens: [],
      })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());

    // 点开抽屉后立刻进入 findByRole（不先 await 中间步骤），避免替身 Promise 在 act 之外落地。
    fireEvent.click(screen.getByRole("button", { name: /托管接入节点/ }));
    const drawer = screen.getByRole("dialog", { name: "托管接入节点" });
    const keyButton = await within(drawer).findByRole("button", {
      name: "luwu-default（默认钥匙）",
    });
    fireEvent.click(keyButton);

    // 点选钥匙后凭据引用回填钥匙名，并展示节点上可执行的免密授权命令。
    expect((within(drawer).getByLabelText("凭据引用") as HTMLInputElement).value).toBe("luwu-default");
    const keyCard = within(drawer).getByLabelText("SSH 公钥与免密授权");
    expect(keyCard.textContent).toContain("authorized_keys");
    expect(within(keyCard).getByRole("button", { name: "复制节点免密授权命令" })).toBeTruthy();

    // 粘贴 user@host:port：一次拆填用户名、主机与端口。
    fireEvent.change(within(drawer).getByLabelText("SSH 主机"), {
      target: { value: "ubuntu@10.0.0.9:2222" },
    });
    expect((within(drawer).getByLabelText("SSH 主机") as HTMLInputElement).value).toBe("10.0.0.9");
    expect((within(drawer).getByLabelText("SSH 用户") as HTMLInputElement).value).toBe("ubuntu");
    expect((within(drawer).getByLabelText("SSH 端口") as HTMLInputElement).value).toBe("2222");

    // ssh:// 前缀同样支持；普通主机名保持原样输入。
    fireEvent.change(within(drawer).getByLabelText("SSH 主机"), {
      target: { value: "ssh://admin@build.example.com" },
    });
    expect((within(drawer).getByLabelText("SSH 主机") as HTMLInputElement).value).toBe("build.example.com");
    expect((within(drawer).getByLabelText("SSH 用户") as HTMLInputElement).value).toBe("admin");
    fireEvent.change(within(drawer).getByLabelText("SSH 主机"), {
      target: { value: "10.0.0.2" },
    });
    expect((within(drawer).getByLabelText("SSH 主机") as HTMLInputElement).value).toBe("10.0.0.2");
    expect((within(drawer).getByLabelText("SSH 用户") as HTMLInputElement).value).toBe("admin");
  });
});

describe("节点页：凭据与 Git 主机信任入口（#83）", () => {
  it("托管启用且客户端有 getManagedCredentials 时，页头「钥匙与主机信任」打开管理抽屉", async () => {
    const client = makeClient({
      getManagedCredentials: vi.fn(async () => ({
        enabled: true,
        keys: [
          {
            name: "luwu-default",
            public_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIdefault",
            fingerprint: "SHA256:defaultfingerprint",
            authorized_keys_cmd: "echo 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIdefault' >> ~/.ssh/authorized_keys",
            managed: true,
          },
        ],
        tokens: [{ name: "github_ro", username: "x-access-token" }],
      })),
      listGitKnownHosts: vi.fn(async () => ({
        enabled: true,
        hosts: [
          {
            pattern: "github.com",
            host: "github.com",
            port: 22,
            algorithm: "ssh-ed25519",
            host_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIgithub",
            fingerprint: "SHA256:githubbuiltin",
            builtin: true,
          },
        ],
      })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: /钥匙与主机信任/ }));
    const drawer = await screen.findByRole("dialog", { name: "SSH 钥匙与 Git 主机信任" });
    expect(await within(drawer).findByText("luwu-default（默认钥匙）")).toBeTruthy();
    expect(within(drawer).getByText("github_ro")).toBeTruthy();
    const hostList = await within(drawer).findByLabelText("已信任 Git 主机列表");
    expect(within(hostList).getByText("github.com:22").closest("li")?.textContent).toContain("内置官方");
  });

  it("客户端没有 getManagedCredentials 时不出现「钥匙与主机信任」入口", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByText("本机")).toBeTruthy());
    await waitFor(() => expect(client.getManagedNodes).toHaveBeenCalled());
    expect(screen.getByRole("button", { name: /托管接入节点/ })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /钥匙与主机信任/ })).toBeNull();
  });

  it("已托管连接画像可「更换凭据」：选 SSH 钥匙提交后调 updateManagedNodeCredential 并刷新", async () => {
    const updateManagedNodeCredential = vi.fn(async (nodeId: string, credentialRef: string) => ({
      node_id: nodeId,
      host: "10.0.0.2",
      port: 22,
      user: "ubuntu",
      credential_ref: credentialRef,
      host_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample",
    }));
    const getManagedNodes = vi.fn(async (): Promise<ManagedNodesView> => ({
      enabled: true,
      profiles: [
        {
          node_id: "node-1",
          host: "10.0.0.2",
          port: 22,
          user: "ubuntu",
          credential_ref: "agent",
          host_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample",
        },
      ],
      jobs: [],
      packages: ["hc", "git", "codex"],
    }));
    const client = makeClient({
      getManagedNodes,
      updateManagedNodeCredential,
      getManagedCredentials: vi.fn(async () => ({
        enabled: true,
        keys: [
          {
            name: "luwu-default",
            public_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIdefault",
            fingerprint: "SHA256:defaultfingerprint",
            authorized_keys_cmd: "echo key >> ~/.ssh/authorized_keys",
            managed: true,
          },
        ],
        tokens: [],
      })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getAllByText("本机").length).toBeGreaterThan(0));

    const managed = await screen.findByLabelText("托管接入");
    fireEvent.click(within(managed).getByRole("button", { name: "更换凭据" }));
    const dialog = screen.getByRole("dialog", { name: "更换凭据" });
    const input = within(dialog).getByLabelText("凭据引用") as HTMLInputElement;
    expect(input.value).toBe("agent");
    // 受管钥匙芯片可点选；只发引用名，不读取或发送私钥。
    fireEvent.click(await within(dialog).findByRole("button", { name: "luwu-default（默认钥匙）" }));
    expect((within(dialog).getByLabelText("凭据引用") as HTMLInputElement).value).toBe("luwu-default");
    fireEvent.click(within(dialog).getByRole("button", { name: "保存凭据" }));

    await waitFor(() => expect(updateManagedNodeCredential).toHaveBeenCalledWith("node-1", "luwu-default"));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "更换凭据" })).toBeNull());
    await waitFor(() => expect(getManagedNodes.mock.calls.length).toBeGreaterThanOrEqual(2));
  });

  it("客户端没有 updateManagedNodeCredential 时，已托管画像不出现「更换凭据」", async () => {
    const client = makeClient({
      getManagedNodes: vi.fn(async () => ({
        enabled: true,
        profiles: [
          {
            node_id: "node-1",
            host: "10.0.0.2",
            port: 22,
            user: "ubuntu",
            credential_ref: "agent",
            host_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample",
          },
        ],
        jobs: [],
        packages: ["hc", "git", "codex"],
      })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getAllByText("本机").length).toBeGreaterThan(0));
    const managed = await screen.findByLabelText("托管接入");
    expect(within(managed).queryByRole("button", { name: "更换凭据" })).toBeNull();
    expect(within(managed).getByRole("button", { name: "重新装配" })).toBeTruthy();
  });
});

describe("节点页：托管接入区的行跟随节点归档状态（#86）", () => {
  const archivedNode = () =>
    node({
      id: "node-2",
      display_name: "归档机",
      archived_at: 1700000000000,
      endpoints: [{ id: "ep-2", connection_ref: "tcp://10.0.0.9:7000", state: "verified", revision: 1 }],
    });

  const profile = (nodeId: string, host: string) => ({
    node_id: nodeId,
    host,
    port: 22,
    user: "ubuntu",
    credential_ref: "agent",
    host_key: `ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI${host}`,
  });

  /** nodeLabelFact 读画像行里「节点」这一项的值：节点名解析不出来时会退成节点 ID。 */
  const nodeLabelFact = (row: HTMLElement): string | null =>
    within(row).getByText("节点").nextElementSibling?.textContent ?? null;

  it("默认不列出已归档节点的画像与任务；点「显示已归档」后出现并带已归档徽标、节点名可解析", async () => {
    const listNodes = vi.fn(async (includeArchived?: boolean) =>
      includeArchived ? [node(), archivedNode()] : [node()],
    );
    const client = makeClient({
      listNodes,
      getManagedNodes: vi.fn(async (): Promise<ManagedNodesView> => ({
        enabled: true,
        profiles: [profile("node-1", "10.0.0.2"), profile("node-2", "10.0.0.9")],
        jobs: [job({ id: "job-8", node_id: "node-2", state: "succeeded", steps: [] })],
        packages: ["hc", "git", "codex"],
      })),
    });
    render(<NodesPage client={client} />);

    const managed = await screen.findByLabelText("托管接入");
    // 默认视图：未归档节点的画像照常列出，归档节点的画像与任务都不列出。
    await waitFor(() => expect(within(managed).getByText("10.0.0.2:22")).toBeTruthy());
    expect(within(managed).queryByText("10.0.0.9:22")).toBeNull();
    expect(within(managed).queryByRole("region", { name: "托管任务 job-8" })).toBeNull();
    // 收起了多少条要讲清楚，不装作一条记录都没有。
    expect(managed.textContent).toContain("另有 2 条记录所属的节点已归档");

    fireEvent.click(screen.getByRole("button", { name: "显示已归档" }));
    await waitFor(() => expect(listNodes).toHaveBeenCalledWith(true));

    const archivedRow = (await within(managed).findByText("10.0.0.9:22")).closest("li");
    if (!archivedRow) throw new Error("缺少归档节点的托管画像行");
    expect(archivedRow.textContent).toContain("已托管");
    expect(archivedRow.textContent).toContain("已归档");
    // 归档节点回到节点清单后，画像里的节点名解析成显示名而不是节点 ID。
    expect(nodeLabelFact(archivedRow)).toBe("归档机");
    // 未归档节点的画像不受影响，也不带「已归档」。
    expect(within(managed).getByText("10.0.0.2:22").closest("li")?.textContent).not.toContain("已归档");

    const panel = within(managed).getByRole("region", { name: "托管任务 job-8" });
    expect(panel.textContent).toContain("已归档");
    expect(managed.textContent).not.toContain("另有 2 条记录所属的节点已归档");
  });

  it("记录全部属于归档节点时，收起后只说明收起条数，不装作没有记录", async () => {
    const client = makeClient({
      getManagedNodes: vi.fn(async (): Promise<ManagedNodesView> => ({
        enabled: true,
        profiles: [profile("node-2", "10.0.0.9")],
        jobs: [],
        packages: ["hc", "git", "codex"],
      })),
    });
    render(<NodesPage client={client} />);

    const managed = await screen.findByLabelText("托管接入");
    await waitFor(() => expect(managed.textContent).toContain("另有 1 条记录所属的节点已归档"));
    // 收起的记录不装作一条都没有：这时不再显示「还没有托管接入的记录」。
    expect(managed.textContent).not.toContain("还没有托管接入的记录");
    expect(within(managed).queryByText("10.0.0.9:22")).toBeNull();
    expect(within(managed).queryByLabelText("托管节点")).toBeNull();
  });

  it("归档节点恢复后（重新读到清单）画像按未归档样式重新出现，不再带已归档徽标", async () => {
    // 服务端恢复节点后 archived_at 被清掉，节点回到默认可见清单里。
    let restored = false;
    const listNodes = vi.fn(async (includeArchived?: boolean) => {
      const second = restored
        ? { ...archivedNode(), archived_at: null, display_name: "修好的机器" }
        : archivedNode();
      return includeArchived || restored ? [node(), second] : [node()];
    });
    const client = makeClient({
      listNodes,
      getManagedNodes: vi.fn(async (): Promise<ManagedNodesView> => ({
        enabled: true,
        profiles: [profile("node-2", "10.0.0.9")],
        jobs: [],
        packages: ["hc", "git", "codex"],
      })),
    });
    render(<NodesPage client={client} />);

    const managed = await screen.findByLabelText("托管接入");
    await waitFor(() => expect(managed.textContent).toContain("另有 1 条记录所属的节点已归档"));

    // 打开「显示已归档」：归档节点的画像出现并带徽标、节点名解析成显示名。
    fireEvent.click(screen.getByRole("button", { name: "显示已归档" }));
    const archivedRow = (await within(managed).findByText("10.0.0.9:22")).closest("li");
    if (!archivedRow) throw new Error("缺少归档节点的托管画像行");
    expect(archivedRow.textContent).toContain("已归档");
    expect(nodeLabelFact(archivedRow)).toBe("归档机");

    // 节点恢复后再重读节点清单（收起开关同样会重读）：画像按未归档样式出现，徽标消失。
    restored = true;
    fireEvent.click(screen.getByRole("button", { name: "显示已归档" }));
    await waitFor(() => expect(within(managed).getByText("10.0.0.9:22")).toBeTruthy());
    const row = within(managed).getByText("10.0.0.9:22").closest("li");
    if (!row) throw new Error("缺少恢复后的托管画像行");
    expect(row.textContent).not.toContain("已归档");
    expect(nodeLabelFact(row)).toBe("修好的机器");
  });
});

// ------------------------------------------------------ 受管软件包与多 CLI（#97）

const packageView = (over: Partial<ManagedPackageView> = {}): ManagedPackageView => ({
  name: "hc",
  os: "linux",
  arch: "amd64",
  version: "0.1.23",
  sha256: "a".repeat(64),
  available: true,
  ...over,
});

describe("节点页：受管软件包在线拉取缓存（#97）", () => {
  it("从 URL 下载并校验：表单只发地址与摘要，成功后刷新目录并显示在线缓存来源、URL 与抓取时间", async () => {
    const sha = "b".repeat(64);
    const url = "https://downloads.example.org/hc-0.1.23-linux-amd64";
    const fetchedAt = Date.UTC(2026, 11, 30, 6, 10, 0);
    let fetched = false;
    const getManagedNodes = vi.fn(async (): Promise<ManagedNodesView> => {
      const rows = fetched
        ? [
            packageView({
              sha256: sha,
              available: true,
              source: "remote",
              source_url: url,
              fetched_at: fetchedAt,
            }),
            packageView({ name: "git", available: false, version: "", sha256: "", detail: "预置包文件不存在" }),
          ]
        : [
            packageView({ available: false, version: "", sha256: "", detail: "预置包文件不存在" }),
            packageView({ name: "git", available: false, version: "", sha256: "", detail: "预置包文件不存在" }),
          ];
      return { enabled: true, profiles: [], jobs: [], packages: ["hc", "git"], package_details: rows };
    });
    const fetchManagedPackage = vi.fn(async (input: { name: string; arch: string; version: string; url: string; sha256: string }) => {
      fetched = true;
      return {
        package: packageView({
          sha256: input.sha256,
          available: true,
          source: "remote",
          source_url: input.url,
          fetched_at: fetchedAt,
        }),
        source_url: input.url,
        fetched_at: fetchedAt,
        reused: false,
      };
    });
    const client = makeClient({ getManagedNodes, fetchManagedPackage });
    render(<NodesPage client={client} />);

    const section = await screen.findByLabelText("受管软件包");
    const hcRow = within(section).getByText("hc（主机控制器）").closest("li");
    if (!hcRow) throw new Error("缺少 hc 受管包行");
    // 未缓存前：不可用、来源未报告。
    expect(hcRow.textContent).toContain("不可用");
    expect(hcRow.textContent).toContain("未报告");

    fireEvent.click(within(hcRow).getByRole("button", { name: "从 URL 下载并校验" }));
    const dialog = screen.getByRole("dialog", { name: "从 URL 下载并校验受管包" });
    // 名称由这一行固定（表单里没有可改的名称控件），架构、版本、URL、SHA-256 可填。
    expect(within(dialog).queryByLabelText("包名称")).toBeNull();
    expect(dialog.textContent).toContain("目标包：hc（主机控制器）（hc）");
    expect(within(dialog).getByLabelText("包架构")).toBeTruthy();
    fireEvent.change(within(dialog).getByLabelText("包版本"), { target: { value: "0.1.23" } });
    fireEvent.change(within(dialog).getByLabelText("包 HTTPS URL"), { target: { value: url } });
    fireEvent.change(within(dialog).getByLabelText("包 SHA-256"), { target: { value: sha } });
    fireEvent.click(within(dialog).getByRole("button", { name: "下载并校验" }));

    await waitFor(() =>
      expect(fetchManagedPackage).toHaveBeenCalledWith({
        name: "hc",
        arch: "amd64",
        version: "0.1.23",
        url,
        sha256: sha,
      }),
    );
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "从 URL 下载并校验受管包" })).toBeNull(),
    );

    const status = await screen.findByRole("status", { name: "受管包拉取结果" });
    expect(status.textContent).toContain("SHA-256 已由服务端核对");
    expect(status.textContent).toContain("非复用");
    expect(status.textContent).toContain(url);

    await waitFor(() => expect(getManagedNodes).toHaveBeenCalledTimes(2));
    const refreshed = within(screen.getByLabelText("受管软件包")).getByText("hc（主机控制器）").closest("li");
    expect(refreshed?.textContent).toContain("在线缓存");
    expect(refreshed?.textContent).toContain(url);
    expect(refreshed?.textContent).toContain("可用");
  });

  it("422 被拒时把服务端说明与错误码显示在表单处，不关闭表单也不显示成功结果", async () => {
    const fetchManagedPackage = vi.fn(async () => {
      throw new ApiFailure(422, {
        code: "INVALID_PACKAGE_URL",
        message: "URL 必须是 https:// 且不含账号信息",
        retryable: false,
      });
    });
    const client = makeClient({
      getManagedNodes: vi.fn(async (): Promise<ManagedNodesView> => ({
        enabled: true,
        profiles: [],
        jobs: [],
        packages: ["hc"],
        package_details: [packageView({ available: false, version: "", sha256: "" })],
      })),
      fetchManagedPackage,
    });
    render(<NodesPage client={client} />);

    const section = await screen.findByLabelText("受管软件包");
    fireEvent.click(within(section).getByRole("button", { name: "从 URL 下载并校验" }));
    const dialog = screen.getByRole("dialog", { name: "从 URL 下载并校验受管包" });
    fireEvent.change(within(dialog).getByLabelText("包版本"), { target: { value: "0.1.23" } });
    fireEvent.change(within(dialog).getByLabelText("包 HTTPS URL"), {
      target: { value: "https://downloads.example.org/hc" },
    });
    fireEvent.change(within(dialog).getByLabelText("包 SHA-256"), { target: { value: "c".repeat(64) } });
    fireEvent.click(within(dialog).getByRole("button", { name: "下载并校验" }));

    const alert = await within(dialog).findByRole("alert");
    expect(alert.textContent).toContain("URL 必须是 https:// 且不含账号信息");
    expect(alert.textContent).toContain("INVALID_PACKAGE_URL");
    expect(screen.getByRole("dialog", { name: "从 URL 下载并校验受管包" })).toBeTruthy();
    expect(screen.queryByRole("status", { name: "受管包拉取结果" })).toBeNull();
  });

  it("服务端已有同一摘要的缓存时如实提示 reused（直接复用），不谎称重新下载", async () => {
    const url = "https://downloads.example.org/git-2.45.0-linux-arm64";
    const sha = "d".repeat(64);
    const fetchedAt = Date.UTC(2026, 11, 30, 6, 20, 0);
    const fetchManagedPackage = vi.fn(async () => ({
      package: packageView({
        name: "git",
        arch: "arm64",
        version: "2.45.0",
        sha256: sha,
        available: true,
        source: "remote",
        source_url: url,
        fetched_at: fetchedAt,
      }),
      source_url: url,
      fetched_at: fetchedAt,
      reused: true,
    }));
    const client = makeClient({
      getManagedNodes: vi.fn(async (): Promise<ManagedNodesView> => ({
        enabled: true,
        profiles: [],
        jobs: [],
        packages: ["git"],
        package_details: [packageView({ name: "git", arch: "arm64", available: false, version: "", sha256: "" })],
      })),
      fetchManagedPackage,
    });
    render(<NodesPage client={client} />);

    const section = await screen.findByLabelText("受管软件包");
    fireEvent.click(within(section).getByRole("button", { name: "从 URL 下载并校验" }));
    const dialog = screen.getByRole("dialog", { name: "从 URL 下载并校验受管包" });
    fireEvent.change(within(dialog).getByLabelText("包版本"), { target: { value: "2.45.0" } });
    fireEvent.change(within(dialog).getByLabelText("包 HTTPS URL"), { target: { value: url } });
    fireEvent.change(within(dialog).getByLabelText("包 SHA-256"), { target: { value: sha } });
    fireEvent.click(within(dialog).getByRole("button", { name: "下载并校验" }));

    const status = await screen.findByRole("status", { name: "受管包拉取结果" });
    expect(status.textContent).toContain("reused");
    expect(status.textContent).toContain("直接复用");
    expect(status.textContent).not.toContain("非复用");
    expect(fetchManagedPackage).toHaveBeenCalledWith({
      name: "git",
      arch: "arm64",
      version: "2.45.0",
      url,
      sha256: sha,
    });
  });

  it("受管层未启用（enabled=false）时不出现受管软件包区块", async () => {
    const client = makeClient({
      getManagedNodes: vi.fn(async (): Promise<ManagedNodesView> => ({
        enabled: false,
        profiles: [],
        jobs: [],
        packages: [],
      })),
      fetchManagedPackage: vi.fn(),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(client.getManagedNodes).toHaveBeenCalled());
    expect(screen.queryByLabelText("受管软件包")).toBeNull();
  });

  it("恢复只读模式下禁用在线拉取入口并说明原因", async () => {
    const client = makeClient({
      health: vi.fn(async () => ({
        status: "ok",
        mode: "recovery",
        read_only: true,
        installation_id: "inst-1",
        schema_version: 12,
        version: "0.2.5",
      })),
      getManagedNodes: vi.fn(async (): Promise<ManagedNodesView> => ({
        enabled: true,
        profiles: [],
        jobs: [],
        packages: ["hc"],
        package_details: [packageView()],
      })),
      fetchManagedPackage: vi.fn(),
    });
    render(<NodesPage client={client} />);

    const section = await screen.findByLabelText("受管软件包");
    await waitFor(() => expect(section.textContent).toContain("受管包在线拉取已禁用"));
    expect(within(section).queryByRole("button", { name: "从 URL 下载并校验" })).toBeNull();
    expect(section.textContent).toContain("恢复只读模式");
  });

  it("老服务端只给包名清单（无 package_details）时按 3 包 × 2 架构列出空行，客户端没有拉取方法时不给入口", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);

    const section = await screen.findByLabelText("受管软件包");
    expect(within(section).getAllByRole("listitem")).toHaveLength(6);
    expect(within(section).queryByRole("button", { name: "从 URL 下载并校验" })).toBeNull();
    expect(section.textContent).toContain("当前客户端不支持受管包在线拉取");
  });

  it("受管节点上的观测结果也按数组展示 claude / pi 与认证检查（不外挂白名单）", async () => {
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
    fireEvent.click(screen.getByRole("button", { name: "查看节点" }));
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

    // 认证检查汇总行与 CLI 行都来自服务端的 auth 数组。
    const section = screen.getByLabelText("能力快照记录");
    expect(section.textContent).toContain("认证检查");
  });
});
