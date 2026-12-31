import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import { ApiFailure } from "../../api/client";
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
  node_id: "node-2",
  state: "running",
  kind: "node_provision",
  steps: [
    { name: "verify_host_key", state: "succeeded" },
    { name: "bootstrap", state: "running", detail: "正在安装运行环境" },
    { name: "probe", state: "pending" },
  ],
  created_at: Date.UTC(2026, 2, 1, 12, 0, 0),
  ...over,
});

const profile = (nodeId = "node-1", host = "10.0.0.2") => ({
  node_id: nodeId,
  host,
  port: 22,
  user: "ubuntu",
  credential_ref: "agent",
  host_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample",
});

const managedView = (over: Partial<ManagedNodesView> = {}): ManagedNodesView => ({
  enabled: true,
  profiles: [],
  jobs: [],
  packages: ["hc", "git", "codex"],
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
    getManagedNodes: vi.fn(async (): Promise<ManagedNodesView> => managedView()),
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

/** openManagedDrawer 点「+ 接入机器」打开两步抽屉。 */
async function openManagedDrawer() {
  fireEvent.click(await screen.findByRole("button", { name: "+ 接入机器" }));
  return screen.getByRole("dialog", { name: "接入机器" });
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
  fireEvent.change(within(drawer).getByLabelText("登录用户"), {
    target: { value: values.user ?? "ubuntu" },
  });
  fireEvent.change(within(drawer).getByLabelText("凭据引用"), {
    target: { value: values.credential ?? "agent" },
  });
}

/** scanAndVerify 走完第 1 步扫描，并进入第 2 步勾选「指纹无误，信任这台机器」。 */
async function scanAndVerify(drawer: HTMLElement) {
  fillConnect(drawer);
  fireEvent.click(within(drawer).getByRole("button", { name: "连接并扫描指纹" }));
  const section = await within(drawer).findByLabelText("核对指纹");
  fireEvent.click(within(section).getByLabelText("指纹无误，信任这台机器"));
  return section;
}

describe("节点页：未启用托管接入时保持手工登记", () => {
  it("服务端明确 enabled=false 时不出现「+ 接入机器」与受管菜单项，主按钮是手工登记", async () => {
    const client = makeClient({
      getManagedNodes: vi.fn(async () => managedView({ enabled: false, packages: [] })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());
    await waitFor(() => expect(client.getManagedNodes).toHaveBeenCalled());

    expect(screen.queryByRole("button", { name: "+ 接入机器" })).toBeNull();
    expect(screen.getByRole("button", { name: "登记节点" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: /运维工具/ }));
    const menu = screen.getByRole("menu", { name: "运维工具" });
    expect(within(menu).queryByRole("menuitem", { name: "受管软件包缓存（URL / SHA-256）" })).toBeNull();
  });

  it("读不到托管状态（请求失败或旧服务没有这个接口）时同样退回手工登记", async () => {
    const failing = makeClient({
      getManagedNodes: vi.fn(async () => {
        throw new Error("404 not found");
      }),
    });
    const { unmount } = render(<NodesPage client={failing} />);
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());
    expect(screen.queryByRole("button", { name: "+ 接入机器" })).toBeNull();
    unmount();

    const legacy = {
      listNodes: vi.fn(async () => [node()]),
      createNode: vi.fn(),
      addNodeEndpoint: vi.fn(),
      nodeCheck: vi.fn(),
      listNodeCapabilities: vi.fn(async () => []),
    } as unknown as LuWuClient;
    render(<NodesPage client={legacy} />);
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());
    expect(screen.queryByRole("button", { name: "+ 接入机器" })).toBeNull();
    expect(screen.getByRole("button", { name: "登记节点" })).toBeTruthy();
  });
});

describe("节点页：「+ 接入机器」两步抽屉（#103）", () => {
  it("第 1 步连接信息 → 扫描指纹 → 第 2 步勾选信任并确认接入：自动建节点、装配全部受管组件并在抽屉看进度", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());

    const drawer = await openManagedDrawer();
    // 两步步骤条：第 1 步「连接信息」在第 2 步「核对指纹并接入」旁边。
    const stepper = within(drawer).getByRole("list", { name: "接入机器步骤" });
    expect(within(stepper).getAllByRole("listitem").map((item) => item.textContent)).toEqual([
      "1连接信息",
      "2核对指纹并接入",
    ]);
    // 第 1 步还没有指纹也没有「确认接入」。
    expect(within(drawer).queryByRole("button", { name: "确认接入" })).toBeNull();

    fillConnect(drawer);
    fireEvent.click(within(drawer).getByRole("button", { name: "连接并扫描指纹" }));
    await waitFor(() =>
      expect(client.scanManagedNode).toHaveBeenCalledWith({
        host: "10.0.0.2",
        port: 22,
        user: "ubuntu",
        credential_ref: "agent",
      }),
    );

    // 第 2 步：展示主机指纹；未勾选信任前不能确认接入。
    const section = await within(drawer).findByLabelText("核对指纹");
    expect(section.textContent).toContain("SHA256:abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG");
    expect(section.textContent).toContain("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample");
    const confirm = within(drawer).getByRole("button", { name: "确认接入" }) as HTMLButtonElement;
    expect(confirm.disabled).toBe(true);

    // 高级设置默认折叠并自动填好（显示名由主机 IP 推导、工作目录默认 /srv/luwu）。
    const advanced = within(drawer).getByText("高级设置（已自动填好）").closest("details") as HTMLDetailsElement;
    expect(advanced.open).toBe(false);
    expect((within(advanced).getByLabelText("显示名称") as HTMLInputElement).value).toBe("node-2");
    expect((within(advanced).getByLabelText("工作目录") as HTMLInputElement).value).toBe("/srv/luwu");

    fireEvent.click(within(section).getByLabelText("指纹无误，信任这台机器"));
    expect((within(drawer).getByRole("button", { name: "确认接入" }) as HTMLButtonElement).disabled).toBe(false);
    fireEvent.click(within(drawer).getByRole("button", { name: "确认接入" }));

    await waitFor(() =>
      expect(client.createNode).toHaveBeenCalledWith({
        display_name: "node-2",
        allowed_root: "/srv/luwu",
        os: "linux",
        connection_ref: "ssh://ubuntu@10.0.0.2:22",
      }),
    );
    await waitFor(() =>
      expect(client.provisionNode).toHaveBeenCalledWith("node-2", {
        host: "10.0.0.2",
        port: 22,
        user: "ubuntu",
        credential_ref: "agent",
        host_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample",
        packages: ["hc", "git", "codex"],
      }),
    );

    // 进度就在抽屉里：接入进度面板显示服务端步骤状态。
    const panel = await within(drawer).findByRole("region", { name: "接入进度" });
    expect(panel.textContent).toContain("正在安装运行环境");
    expect(panel.textContent).toContain("bootstrap");
  });

  it("高级设置可以改名与工作目录：提交时按填写的值建节点", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());
    const drawer = await openManagedDrawer();
    await scanAndVerify(drawer);

    fireEvent.change(within(drawer).getByLabelText("显示名称"), { target: { value: "构建机" } });
    fireEvent.change(within(drawer).getByLabelText("工作目录"), { target: { value: "/opt/luwu" } });
    fireEvent.click(within(drawer).getByRole("button", { name: "确认接入" }));
    await waitFor(() =>
      expect(client.createNode).toHaveBeenCalledWith({
        display_name: "构建机",
        allowed_root: "/opt/luwu",
        os: "linux",
        connection_ref: "ssh://ubuntu@10.0.0.2:22",
      }),
    );
  });

  it("连接信息一改，上一次扫描就作废：必须重新扫描并核对才能接入", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());
    const drawer = await openManagedDrawer();
    await scanAndVerify(drawer);

    // 回到第 1 步改连接信息：扫描结论与勾选一起作废。
    fireEvent.click(within(drawer).getByRole("button", { name: "上一步" }));
    fireEvent.change(within(drawer).getByLabelText("SSH 主机"), { target: { value: "10.0.0.9" } });
    expect(within(drawer).queryByRole("button", { name: "确认接入" })).toBeNull();
    expect(within(drawer).queryByText("高级设置（已自动填好）")).toBeNull();

    fireEvent.click(within(drawer).getByRole("button", { name: "连接并扫描指纹" }));
    const section = await within(drawer).findByLabelText("核对指纹");
    const box = within(section).getByLabelText("指纹无误，信任这台机器") as HTMLInputElement;
    expect(box.checked).toBe(false);
    expect((within(drawer).getByRole("button", { name: "确认接入" }) as HTMLButtonElement).disabled).toBe(true);
    expect(client.createNode).not.toHaveBeenCalled();
  });

  it("粘贴 user@host:port 自动拆填用户、主机与端口；凭据引用可点选受管 SSH 钥匙", async () => {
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
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());

    const drawer = await openManagedDrawer();
    const keyButton = await within(drawer).findByRole("button", {
      name: "luwu-default（默认钥匙）",
    });
    fireEvent.click(keyButton);

    // 点选钥匙后凭据引用回填钥匙名，并展示节点上可执行的免密授权命令。
    expect((within(drawer).getByLabelText("凭据引用") as HTMLInputElement).value).toBe("luwu-default");
    const keyCard = within(drawer).getByLabelText("SSH 公钥与免密授权");
    expect(keyCard.textContent).toContain("authorized_keys");
    expect(within(keyCard).getByRole("button", { name: "复制节点免密授权命令" })).toBeTruthy();

    // 粘贴 user@host:port：一次拆填用户、主机与端口。
    fireEvent.change(within(drawer).getByLabelText("SSH 主机"), {
      target: { value: "ubuntu@10.0.0.9:2222" },
    });
    expect((within(drawer).getByLabelText("SSH 主机") as HTMLInputElement).value).toBe("10.0.0.9");
    expect((within(drawer).getByLabelText("登录用户") as HTMLInputElement).value).toBe("ubuntu");
    expect((within(drawer).getByLabelText("SSH 端口") as HTMLInputElement).value).toBe("2222");

    // ssh:// 前缀同样支持；普通主机名保持原样输入。
    fireEvent.change(within(drawer).getByLabelText("SSH 主机"), {
      target: { value: "ssh://admin@build.example.com" },
    });
    expect((within(drawer).getByLabelText("SSH 主机") as HTMLInputElement).value).toBe("build.example.com");
    expect((within(drawer).getByLabelText("登录用户") as HTMLInputElement).value).toBe("admin");
    fireEvent.change(within(drawer).getByLabelText("SSH 主机"), { target: { value: "10.0.0.2" } });
    expect((within(drawer).getByLabelText("SSH 主机") as HTMLInputElement).value).toBe("10.0.0.2");
    expect((within(drawer).getByLabelText("登录用户") as HTMLInputElement).value).toBe("admin");

    // 只收凭据引用：连接表单里没有粘贴私钥正文的地方。
    expect(within(drawer).queryAllByLabelText(/私钥/)).toHaveLength(0);
  });

  it("装配任务在跑时可以「取消接入」，只发任务 id", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());
    const drawer = await openManagedDrawer();
    await scanAndVerify(drawer);
    fireEvent.click(within(drawer).getByRole("button", { name: "确认接入" }));

    const panel = await within(drawer).findByRole("region", { name: "接入进度" });
    fireEvent.click(within(panel).getByRole("button", { name: "取消接入" }));
    await waitFor(() => expect(client.cancelProvisionJob).toHaveBeenCalledWith("job-1"));
    expect(client.cancelProvisionJob).toHaveBeenCalledTimes(1);
  });

  it("装配失败时抽屉里可以「重试接入」，重试只发任务 id", async () => {
    const client = makeClient({
      provisionNode: vi.fn(async () => job({ state: "failed", error: "下载运行组件超时" })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());
    const drawer = await openManagedDrawer();
    await scanAndVerify(drawer);
    fireEvent.click(within(drawer).getByRole("button", { name: "确认接入" }));

    const panel = await within(drawer).findByRole("region", { name: "接入进度" });
    expect(panel.textContent).toContain("下载运行组件超时");
    fireEvent.click(within(panel).getByRole("button", { name: "重试接入" }));
    await waitFor(() => expect(client.retryProvisionJob).toHaveBeenCalledWith("job-1"));
    expect(client.retryProvisionJob).toHaveBeenCalledTimes(1);
  });

  it("任务状态未知时给出核对路径，不显示成完成也不自动重试", async () => {
    const client = makeClient({
      provisionNode: vi.fn(async () => job({ state: "unknown" })),
      getProvisionJob: vi.fn(async () => job({ state: "unknown" })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());
    const drawer = await openManagedDrawer();
    await scanAndVerify(drawer);
    fireEvent.click(within(drawer).getByRole("button", { name: "确认接入" }));

    const panel = await within(drawer).findByRole("region", { name: "接入进度" });
    expect(panel.textContent).toContain("状态未知，需要核对");
    expect(within(panel).queryByRole("button", { name: "重试接入" })).toBeNull();
    fireEvent.click(within(panel).getByRole("button", { name: "重新核对状态" }));
    await waitFor(() => expect(client.getProvisionJob).toHaveBeenCalledWith("job-1"));

    // 状态未知的作业占着节点锁：先核对，再显式勾选第二道确认才允许结束，且不给重试。
    fireEvent.click(within(panel).getByLabelText("我已在目标节点上核对过实际结果"));
    fireEvent.click(within(panel).getByRole("button", { name: "已核对，结束此作业" }));
    await waitFor(() => expect(client.cancelProvisionJob).toHaveBeenCalledWith("job-1"));
  });

  it("认证被阻塞时说清楚下一步，不自动重试", async () => {
    const client = makeClient({
      provisionNode: vi.fn(async () =>
        job({
          state: "failed",
          error: "permission denied (publickey)",
          steps: [{ name: "verify_host_key", state: "failed", detail: "认证失败：publickey denied" }],
        }),
      ),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());
    const drawer = await openManagedDrawer();
    await scanAndVerify(drawer);
    fireEvent.click(within(drawer).getByRole("button", { name: "确认接入" }));

    const panel = await within(drawer).findByRole("region", { name: "接入进度" });
    const blocked = await within(panel).findByLabelText("认证被阻塞");
    expect(blocked.textContent).toContain("publickey denied");
    expect(blocked.textContent).toContain("authorized_keys");
    expect(client.retryProvisionJob).not.toHaveBeenCalled();
  });
});

describe("节点页：钥匙与主机信任入口（#83）收进运维工具菜单", () => {
  it("菜单里点「钥匙与主机信任」打开管理抽屉", async () => {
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
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: /运维工具/ }));
    fireEvent.click(
      within(screen.getByRole("menu", { name: "运维工具" })).getByRole("menuitem", {
        name: "钥匙与主机信任",
      }),
    );
    const drawer = await screen.findByRole("dialog", { name: "SSH 钥匙与 Git 主机信任" });
    expect(await within(drawer).findByText("luwu-default（默认钥匙）")).toBeTruthy();
    expect(within(drawer).getByText("github_ro")).toBeTruthy();
    const hostList = await within(drawer).findByLabelText("已信任 Git 主机列表");
    expect(within(hostList).getByText("github.com:22").closest("li")?.textContent).toContain("内置官方");
  });

  it("客户端没有 getManagedCredentials 时菜单不出现「钥匙与主机信任」", async () => {
    const client = makeClient();
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());
    await waitFor(() => expect(client.getManagedNodes).toHaveBeenCalled());
    expect(screen.getByRole("button", { name: "+ 接入机器" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: /运维工具/ }));
    const menu = screen.getByRole("menu", { name: "运维工具" });
    expect(within(menu).queryByRole("menuitem", { name: "钥匙与主机信任" })).toBeNull();
    expect(within(menu).getByRole("menuitem", { name: "手工登记已有入口…" })).toBeTruthy();
  });
});

describe("节点页：已托管机器的就地维护（更换凭据 / 重新装配）", () => {
  it("详情里可「更换凭据」：选 SSH 钥匙提交后调 updateManagedNodeCredential 并刷新", async () => {
    const updateManagedNodeCredential = vi.fn(async (nodeId: string, credentialRef: string) => ({
      ...profile(nodeId),
      credential_ref: credentialRef,
    }));
    const getManagedNodes = vi.fn(async (): Promise<ManagedNodesView> =>
      managedView({ profiles: [profile()] }),
    );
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
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());

    fireEvent.click(await screen.findByRole("button", { name: "更换凭据" }));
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

  it("客户端没有 updateManagedNodeCredential 时不出现「更换凭据」，「重新装配」照旧", async () => {
    const client = makeClient({
      getManagedNodes: vi.fn(async () => managedView({ profiles: [profile()] })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());
    expect(screen.queryByRole("button", { name: "更换凭据" })).toBeNull();
    expect(screen.getByRole("button", { name: "重新装配" })).toBeTruthy();
  });

  it("「重新装配」带上已有连接信息打开「接入机器」：扫描并核对后只装配现有节点，不新建节点", async () => {
    const client = makeClient({
      getManagedNodes: vi.fn(async () => managedView({ profiles: [profile()] })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "重新装配" }));
    const drawer = screen.getByRole("dialog", { name: "接入机器" });
    expect((within(drawer).getByLabelText("SSH 主机") as HTMLInputElement).value).toBe("10.0.0.2");
    expect((within(drawer).getByLabelText("登录用户") as HTMLInputElement).value).toBe("ubuntu");
    expect((within(drawer).getByLabelText("凭据引用") as HTMLInputElement).value).toBe("agent");

    fireEvent.click(within(drawer).getByRole("button", { name: "连接并扫描指纹" }));
    const section = await within(drawer).findByLabelText("核对指纹");
    expect(within(drawer).getByText("装配目标").closest(".facts")?.textContent).toContain("本机");
    fireEvent.click(within(section).getByLabelText("指纹无误，信任这台机器"));
    fireEvent.click(within(drawer).getByRole("button", { name: "确认接入" }));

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

  it("归档机器的详情不给「更换凭据」「重新装配」这些写入口", async () => {
    const archived = node({ archived_at: 1700000000000 });
    const client = makeClient({
      listNodes: vi.fn(async () => [archived]),
      getManagedNodes: vi.fn(async () => managedView({ profiles: [profile()] })),
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());
    expect(screen.queryByRole("button", { name: "更换凭据" })).toBeNull();
    expect(screen.queryByRole("button", { name: "重新装配" })).toBeNull();
  });
});

describe("节点页：受管软件包缓存（#97）收进运维工具菜单", () => {
  it("从菜单打开「受管软件包缓存」抽屉：目录逐条来自服务端，可从 HTTPS 拉取并校验", async () => {
    const fetchManagedPackage = vi.fn(async () => ({
      package: {
        name: "hc",
        arch: "amd64",
        version: "0.1.24",
        available: true,
        source: "remote",
        source_url: "https://downloads.example.org/hc",
        fetched_at: 1000,
      },
      source_url: "https://downloads.example.org/hc",
      fetched_at: 1000,
      reused: false,
    }));
    const client = makeClient({
      getManagedNodes: vi.fn(async () =>
        managedView({
          package_details: [
            { name: "hc", arch: "amd64", version: "0.1.23", available: true, source: "manual" },
          ],
        }),
      ),
      fetchManagedPackage,
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());

    // 首屏不再铺受管软件包表格。
    expect(screen.queryByLabelText("受管软件包")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /运维工具/ }));
    fireEvent.click(
      within(screen.getByRole("menu", { name: "运维工具" })).getByRole("menuitem", {
        name: "受管软件包缓存（URL / SHA-256）",
      }),
    );
    const drawer = screen.getByRole("dialog", { name: "受管软件包缓存" });
    const list = within(drawer).getByLabelText("受管软件包列表");
    expect(within(list).getAllByRole("listitem")).toHaveLength(1);
    expect(list.textContent).toContain("hc（主机控制器）");
    expect(list.textContent).toContain("手工预置");

    fireEvent.click(within(list).getByRole("button", { name: "从 URL 下载并校验" }));
    const dialog = screen.getByRole("dialog", { name: "从 URL 下载并校验受管包" });
    fireEvent.change(within(dialog).getByLabelText("包版本"), { target: { value: "0.1.24" } });
    fireEvent.change(within(dialog).getByLabelText("包 HTTPS URL"), {
      target: { value: "https://downloads.example.org/hc" },
    });
    fireEvent.change(within(dialog).getByLabelText("包 SHA-256"), {
      target: { value: "a".repeat(64) },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "下载并校验" }));
    await waitFor(() =>
      expect(fetchManagedPackage).toHaveBeenCalledWith({
        name: "hc",
        arch: "amd64",
        version: "0.1.24",
        url: "https://downloads.example.org/hc",
        sha256: "a".repeat(64),
      }),
    );
    const result = await within(drawer).findByRole("status", { name: "受管包拉取结果" });
    expect(result.textContent).toContain("SHA-256 已由服务端核对");
  });

  it("服务端 422 时把服务端说明显示在表单处，不吞掉", async () => {
    const fetchManagedPackage = vi.fn(async () => {
      throw new ApiFailure(422, {
        code: "INVALID_INPUT",
        message: "摘要与下载内容不符",
        retryable: false,
      });
    });
    const client = makeClient({
      getManagedNodes: vi.fn(async () =>
        managedView({
          package_details: [
            { name: "git", arch: "amd64", version: "0.1.0", available: false, source: "manual" },
          ],
        }),
      ),
      fetchManagedPackage,
    });
    render(<NodesPage client={client} />);
    await waitFor(() => expect(screen.getByRole("heading", { name: "本机" })).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: /运维工具/ }));
    fireEvent.click(
      within(screen.getByRole("menu", { name: "运维工具" })).getByRole("menuitem", {
        name: "受管软件包缓存（URL / SHA-256）",
      }),
    );
    const drawer = screen.getByRole("dialog", { name: "受管软件包缓存" });
    fireEvent.click(within(drawer).getByRole("button", { name: "从 URL 下载并校验" }));
    const dialog = screen.getByRole("dialog", { name: "从 URL 下载并校验受管包" });
    fireEvent.change(within(dialog).getByLabelText("包版本"), { target: { value: "0.1.0" } });
    fireEvent.change(within(dialog).getByLabelText("包 HTTPS URL"), {
      target: { value: "https://downloads.example.org/git" },
    });
    fireEvent.change(within(dialog).getByLabelText("包 SHA-256"), {
      target: { value: "b".repeat(64) },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "下载并校验" }));
    await waitFor(() =>
      expect(within(dialog).getByRole("alert").textContent).toContain("摘要与下载内容不符"),
    );
    expect(screen.getByRole("dialog", { name: "从 URL 下载并校验受管包" })).toBeTruthy();
  });
});
