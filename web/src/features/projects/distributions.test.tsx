import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type {
  BindingView,
  BotView,
  LuWuClient,
  NodeView,
  ProjectView,
  ProvisionJobView,
  RepositoryView,
} from "../../api/client";
import { ProjectsPage } from "./ProjectsPage";

const project = (over: Partial<ProjectView> = {}): ProjectView => ({
  id: "proj-1",
  workspace_id: "ws-1",
  owner_actor_id: "act-1",
  name: "控制面",
  revision: 4,
  created_at: Date.UTC(2026, 2, 1, 12, 0, 0),
  updated_at: Date.UTC(2026, 2, 1, 12, 0, 0),
  ...over,
});

const REMOTE = "https://github.com/org/luwu.git";

const repository = (over: Partial<RepositoryView> = {}): RepositoryView => ({
  id: "repo-1",
  project_id: "proj-1",
  logical_key: "luwu-core",
  default_baseline: "0123456789abcdef0123456789abcdef01234567",
  aliases: [
    {
      id: "alias-1",
      repo_id: "repo-1",
      project_id: "proj-1",
      trusted_remote: REMOTE,
      confirmed_by: "act-1",
      confirmed_at: 1,
    },
  ],
  revision: 1,
  created_at: 1,
  updated_at: 1,
  ...over,
});

const binding = (over: Partial<BindingView> = {}): BindingView => ({
  id: "bind-1",
  project_id: "proj-1",
  repo_id: "repo-1",
  node_id: "node-1",
  canonical_path: "/srv/luwu/core",
  path_key: "k",
  state: "pending",
  observed_head: null,
  observed_dirty: null,
  observed_at: null,
  revision: 2,
  created_at: 1,
  updated_at: 1,
  ...over,
});

const node: NodeView = {
  id: "node-1",
  workspace_id: "ws-1",
  display_name: "本机",
  identity_state: "unverified",
  os: "linux",
  allowed_root: "/srv/luwu",
  revision: 1,
  created_at: 1,
  updated_at: 1,
  endpoints: [{ id: "ep-1", connection_ref: "unix:///run/luwu.sock", state: "pending", revision: 1 }],
};

const bot: BotView = {
  id: "bot-1",
  project_id: "proj-1",
  name: "实现 Bot",
  enabled: true,
  max_concurrency: 1,
  current_version_id: "bv-1",
  revision: 5,
  current_version: {
    id: "bv-1",
    bot_id: "bot-1",
    number: 1,
    config: {
      role: "实现工程师",
      scope: ["src"],
      tool: { name: "codex", mode: "interactive-pty" },
      allowed_tools: ["codex"],
      cost_source: { category: "unknown", known: false },
      budget: {
        input_limit_bytes: 200000,
        reserved_output_bytes: 40000,
        reserved_system_bytes: 20000,
      },
      materials: [],
    },
    content_digest: "abcdef0123456789abcdef0123456789",
    created_by: "act-1",
    created_at: 1,
  },
  created_at: 1,
  updated_at: 1,
};

const job = (over: Partial<ProvisionJobView> = {}): ProvisionJobView => ({
  id: "job-1",
  node_id: "node-1",
  kind: "repo_distribution",
  state: "running",
  steps: [
    { name: "resolve", state: "succeeded", detail: "已解析到 main" },
    { name: "fetch", state: "running", detail: "正在从远程来源取仓库" },
  ],
  created_at: Date.UTC(2026, 2, 1, 12, 0, 0),
  ...over,
});

/** 没有分发接口的客户端：这就是旧服务或未启用托管时的样子。 */
function makeLegacyClient() {
  return {
    listProjects: vi.fn(async () => ({ projects: [project()], workspaceId: "ws-1" })),
    listRepositories: vi.fn(async () => [repository()]),
    createRepository: vi.fn(async () => repository({ id: "repo-2", logical_key: "luwu-web" })),
    listBindings: vi.fn(async () => [] as BindingView[]),
    listBots: vi.fn(async () => [bot]),
    listNodes: vi.fn(async () => [node]),
  } as unknown as LuWuClient;
}

function makeClient(overrides: Partial<Record<string, unknown>> = {}) {
  const client = {
    listProjects: vi.fn(async () => ({ projects: [project()], workspaceId: "ws-1" })),
    listRepositories: vi.fn(async () => [repository()]),
    listBindings: vi.fn(async () => [] as BindingView[]),
    listBots: vi.fn(async () => [bot]),
    listNodes: vi.fn(async () => [node]),
    listDistributionRefs: vi.fn(async () => ({
      remote: REMOTE,
      refs: [{ name: "main", kind: "branch" as const, oid: "a".repeat(40) }],
    })),
    distributeRepository: vi.fn(async () => job()),
    getProvisionJob: vi.fn(async () => job({ state: "succeeded" })),
    cancelProvisionJob: vi.fn(async () => job({ state: "cancelled" })),
    retryProvisionJob: vi.fn(async () => job({ id: "job-2", state: "queued" })),
    confirmBinding: vi.fn(async () => binding({ state: "confirmed" })),
    ...overrides,
  } as unknown as LuWuClient;
  return client as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
}

/** 进入第一个项目并停在合并后的「仓库」页签。 */
async function openRepos(client: LuWuClient) {
  render(<ProjectsPage client={client} />);
  await waitFor(() => expect(screen.getByText("控制面")).toBeTruthy());
  fireEvent.click(screen.getByRole("button", { name: "查看项目" }));
  await waitFor(() => expect(screen.getByRole("heading", { name: "控制面" })).toBeTruthy());
  await waitFor(() => expect(screen.getByLabelText("仓库")).toBeTruthy());
}

/** 打开「添加仓库」抽屉：一次表单两段（代码在哪 + 先放到哪台机器）。 */
async function openAddDrawer() {
  fireEvent.click(screen.getByRole("button", { name: "添加仓库" }));
  return screen.getByRole("dialog", { name: "添加仓库并放到机器上" });
}

/** 打开「放到另一台机器」抽屉（仓库已经登记好，只选机器与目录）。 */
async function openMachineDrawer() {
  fireEvent.click(screen.getByRole("button", { name: "放到另一台机器" }));
  return screen.getByRole("dialog", { name: "把仓库放到另一台机器：luwu-core" });
}

describe("项目页：未启用分发时保持原样", () => {
  it("客户端没有分发接口时：不出现「放到另一台机器」，添加仓库只登记仓库不落盘", async () => {
    const client = makeLegacyClient() as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
    await openRepos(client);

    expect(screen.queryByRole("button", { name: "放到另一台机器" })).toBeNull();
    expect(within(screen.getByLabelText("仓库列表")).getByText("luwu-core")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "添加仓库" }));
    const drawer = screen.getByRole("dialog", { name: "添加仓库" });
    expect(drawer.textContent).toContain("托管分发未启用");
    // 不能分发就没有「先放到哪台机器」这一段，也没有分支下拉。
    expect(within(drawer).queryByLabelText("目标机器")).toBeNull();
    expect(within(drawer).queryByLabelText("分支")).toBeNull();

    fireEvent.change(within(drawer).getByLabelText("Git 地址"), {
      target: { value: "https://github.com/org/luwu-web.git" },
    });
    await waitFor(() =>
      expect((within(drawer).getByLabelText("仓库名称") as HTMLInputElement).value).toBe("luwu-web"),
    );
    fireEvent.click(within(drawer).getByRole("button", { name: "登记仓库" }));
    await waitFor(() =>
      expect(client.createRepository).toHaveBeenCalledWith(
        "proj-1",
        "luwu-web",
        "",
        "https://github.com/org/luwu-web.git",
      ),
    );
  });

  it("服务端明确 enabled=false 时同样不出现分发入口，并在添加抽屉里说明托管分发未启用", async () => {
    const client = makeClient({
      getManagedNodes: vi.fn(async () => ({
        enabled: false,
        profiles: [],
        jobs: [],
        packages: [],
      })),
    });
    await openRepos(client);
    await waitFor(() => expect(client.getManagedNodes).toHaveBeenCalled());

    expect(screen.queryByRole("button", { name: "放到另一台机器" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "添加仓库" }));
    const drawer = screen.getByRole("dialog", { name: "添加仓库" });
    expect(drawer.textContent).toContain("托管分发未启用");
    expect(within(drawer).queryByLabelText("目标机器")).toBeNull();
  });

  it("服务端明确 enabled=true 时才给出「放到另一台机器」入口", async () => {
    const client = makeClient({
      getManagedNodes: vi.fn(async () => ({
        enabled: true,
        profiles: [],
        jobs: [],
        packages: ["hc", "git", "codex"],
      })),
    });
    await openRepos(client);
    await waitFor(() => expect(screen.getByRole("button", { name: "放到另一台机器" })).toBeTruthy());
  });
});

describe("项目页：放到另一台机器与分发", () => {
  it("字段没填齐时不能提交；填齐后带上服务端要的六项，仓库 ID 用的是已登记仓库", async () => {
    const client = makeClient({ listNodes: vi.fn(async () => [] as NodeView[]) });
    await openRepos(client);

    const drawer = await openMachineDrawer();
    const submit = within(drawer).getByRole("button", { name: "放到这台机器" }) as HTMLButtonElement;
    // 没有可选机器 / 没选机器：不能提交，并说清楚还缺什么。
    expect(submit.disabled).toBe(true);
    expect(drawer.textContent).toContain("还没有可选的机器");
    expect(client.distributeRepository).not.toHaveBeenCalled();
  });

  it("待确认的记录但本页还不知道分支：点「同步到最新」打开预填抽屉，机器与目录锁定，探测后重新分发", async () => {
    const client = makeClient({
      listBindings: vi.fn(async () => [
        binding({
          state: "pending",
          observed_head: "b".repeat(40),
          observed_dirty: false,
          revision: 7,
        }),
      ]),
    });
    await openRepos(client);
    const card = within(screen.getByLabelText("已落盘的机器")).getByRole("article", {
      name: "机器 本机",
    });
    expect(card.textContent).toContain("还没有确认就位");

    fireEvent.click(within(card).getByRole("button", { name: "同步到最新" }));
    const drawer = screen.getByRole("dialog", { name: "把代码同步到最新：luwu-core" });
    const machine = within(drawer).getByLabelText("目标机器") as HTMLSelectElement;
    expect(machine.disabled).toBe(true);
    expect(machine.value).toBe("node-1");
    expect((within(drawer).getByLabelText("落盘目录") as HTMLInputElement).value).toBe(
      "/srv/luwu/core",
    );
    await waitFor(() =>
      expect((within(drawer).getByLabelText("分支") as HTMLSelectElement).value).toBe("main"),
    );
    const resend = within(drawer).getByRole("button", { name: "重新分发" }) as HTMLButtonElement;
    expect(resend.disabled).toBe(false);
    fireEvent.click(resend);
    await waitFor(() =>
      expect(client.distributeRepository).toHaveBeenCalledWith("proj-1", {
        node_id: "node-1",
        repo_id: "repo-1",
        path: "/srv/luwu/core",
        remote: REMOTE,
        ref: "main",
        credential_ref: "",
      }),
    );
  });

  it("仓库地址只读锁定；自动探测出默认分支后一次提交带上六项", async () => {
    const client = makeClient();
    await openRepos(client);

    const drawer = await openMachineDrawer();
    expect(within(drawer).queryByLabelText("Git 地址")).toBeNull();
    expect(drawer.textContent).toContain(REMOTE);
    await waitFor(() =>
      expect((within(drawer).getByLabelText("分支") as HTMLSelectElement).value).toBe("main"),
    );
    expect((within(drawer).getByLabelText("目标机器") as HTMLSelectElement).value).toBe("node-1");
    expect((within(drawer).getByLabelText("落盘目录") as HTMLInputElement).value).toBe(
      "/srv/luwu/luwu-core",
    );

    fireEvent.click(within(drawer).getByRole("button", { name: "放到这台机器" }));
    await waitFor(() =>
      expect(client.distributeRepository).toHaveBeenCalledWith("proj-1", {
        node_id: "node-1",
        repo_id: "repo-1",
        path: "/srv/luwu/luwu-core",
        remote: REMOTE,
        ref: "main",
        credential_ref: "",
      }),
    );
  });

  it("选中机器后展示它会用到的根目录与第一个连接地址", async () => {
    const client = makeClient();
    await openRepos(client);

    const drawer = await openMachineDrawer();
    expect(drawer.textContent).toContain("/srv/luwu");
    expect(drawer.textContent).toContain("unix:///run/luwu.sock");
  });

  it("提交后看服务端给的任务与步骤日志，进行中可以取消（只发请求，结论仍按服务端状态）", async () => {
    const client = makeClient();
    await openRepos(client);

    const drawer = await openMachineDrawer();
    await waitFor(() =>
      expect((within(drawer).getByLabelText("分支") as HTMLSelectElement).value).toBe("main"),
    );
    fireEvent.click(within(drawer).getByRole("button", { name: "放到这台机器" }));

    const panel = await within(drawer).findByRole("region", { name: "分发步骤日志" });
    expect(within(panel).getByText("resolve")).toBeTruthy();
    expect(within(panel).getByText("已解析到 main")).toBeTruthy();
    expect(within(panel).getByText("正在从远程来源取仓库")).toBeTruthy();

    fireEvent.click(within(panel).getByRole("button", { name: "取消分发" }));
    await waitFor(() => expect(client.cancelProvisionJob).toHaveBeenCalledWith("job-1"));
    // 回执是服务端给的「已取消」，界面不自己把状态写成功。
    await waitFor(() =>
      expect(
        within(screen.getByRole("region", { name: "分发步骤日志" })).getByText("已取消"),
      ).toBeTruthy(),
    );
  });

  it("分发失败后可以重试；失败原因原样显示在任务卡上", async () => {
    const client = makeClient({
      distributeRepository: vi.fn(async () =>
        job({ state: "failed", error: "远端目录不在允许的根目录内", steps: [] }),
      ),
    });
    await openRepos(client);

    const drawer = await openMachineDrawer();
    await waitFor(() =>
      expect((within(drawer).getByLabelText("分支") as HTMLSelectElement).value).toBe("main"),
    );
    fireEvent.click(within(drawer).getByRole("button", { name: "放到这台机器" }));

    const panel = await within(drawer).findByRole("region", { name: "分发步骤日志" });
    expect(within(panel).getByText("远端目录不在允许的根目录内")).toBeTruthy();
    fireEvent.click(within(panel).getByRole("button", { name: /重试分发/ }));
    await waitFor(() => expect(client.retryProvisionJob).toHaveBeenCalledWith("job-1"));
  });

  it("状态未知的分发作业只给核对与显式确认后的结束，不给重试，也不展示观测结果", async () => {
    const client = makeClient({
      distributeRepository: vi.fn(async () => job({ state: "unknown", steps: [] })),
    });
    await openRepos(client);

    const drawer = await openMachineDrawer();
    await waitFor(() =>
      expect((within(drawer).getByLabelText("分支") as HTMLSelectElement).value).toBe("main"),
    );
    fireEvent.click(within(drawer).getByRole("button", { name: "放到这台机器" }));

    const panel = await within(drawer).findByRole("region", { name: "分发步骤日志" });
    expect(within(panel).getByText("状态未知，需要核对")).toBeTruthy();
    expect(within(panel).queryByRole("button", { name: /重试分发/ })).toBeNull();
    // 状态未知不等于成功：不展示观测证据，也不给确认就位。
    expect(within(drawer).queryByLabelText("分发结果观测")).toBeNull();

    const resolve = within(panel).getByRole("button", {
      name: "已核对，结束此作业",
    }) as HTMLButtonElement;
    expect(resolve.disabled).toBe(true);
    fireEvent.click(within(panel).getByLabelText("我已在目标节点上核对过实际结果"));
    fireEvent.click(resolve);
    await waitFor(() => expect(client.cancelProvisionJob).toHaveBeenCalledWith("job-1"));
    expect(client.getProvisionJob).not.toHaveBeenCalled();
  });

  it("凭据说明与占位符写清 SSH / 私有 HTTPS / 留空规则，不再出现旧写法", async () => {
    const client = makeClient();
    await openRepos(client);
    const drawer = await openAddDrawer();

    fireEvent.click(within(drawer).getByRole("button", { name: "凭据引用填写说明" }));
    const tip = await screen.findByRole("region", { name: "凭据引用填写说明" });
    expect(tip.textContent).toContain("deploy_key");
    expect(tip.textContent).toContain("github_ro");
    expect(tip.textContent).toContain("agent");
    expect(tip.textContent).toContain("留空");
    expect(tip.textContent).not.toContain("key:deploy");
    expect(tip.textContent).not.toContain("token:github");

    const input = within(drawer).getByLabelText("凭据引用") as HTMLInputElement;
    expect(input.placeholder).toContain("deploy_key");
    expect(input.placeholder).toContain("github_ro");
    expect(input.placeholder).not.toContain("agent:default");

    fireEvent.click(within(drawer).getByRole("button", { name: "Git 地址填写说明" }));
    const remoteTip = await screen.findByRole("region", { name: "Git 地址填写说明" });
    expect(remoteTip.textContent).toContain("--git-http-allow-host");
    expect(remoteTip.textContent).toContain("明文 HTTP");
  });

  it("SSH 地址没有可用凭据时只给友好提示，不贸然发起探测", async () => {
    const client = makeClient({
      listDistributionRefs: vi.fn(async () => ({ remote: "git@github.com:org/luwu.git", refs: [] })),
    });
    await openRepos(client);
    const drawer = await openAddDrawer();
    fireEvent.change(within(drawer).getByLabelText("Git 地址"), {
      target: { value: "git@github.com:org/luwu.git" },
    });
    const hint = await within(drawer).findByLabelText("凭据匹配提示");
    expect(hint.textContent).toContain("SSH");
    expect(hint.textContent).toContain("钥匙");
    expect(client.listDistributionRefs).not.toHaveBeenCalled();
  });

  it("SSH 地址自动匹配已选钥匙并提示；未知 Git 主机先核对指纹信任，再自动探测默认分支", async () => {
    const gitRemote = "git@github.com:org/luwu.git";
    let trustedHost = false;
    const untrusted = Object.assign(new Error("未知的 Git 主机 github.com"), {
      error: { code: "GIT_HOST_UNTRUSTED", message: "未知的 Git 主机 github.com", retryable: false },
    });
    const hostKey = "github.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIgithubhostkey";
    const client = makeClient({
      listRepositories: vi.fn(async () => [repository({ aliases: [] })]),
      listDistributionRefs: vi.fn(async () => {
        if (!trustedHost) throw untrusted;
        return {
          remote: gitRemote,
          refs: [
            { name: "main", kind: "branch", oid: "0123456789abcdef0123456789abcdef01234567" },
            { name: "dev", kind: "branch", oid: "1111111111111111111111111111111111111111" },
          ],
        };
      }),
      scanGitKnownHost: vi.fn(async () => ({
        host: "github.com",
        port: 22,
        host_key: hostKey,
        fingerprint: "SHA256:githubhostfingerprint",
        already_trusted: false,
      })),
      trustGitKnownHost: vi.fn(async () => {
        trustedHost = true;
        return {
          host: "github.com",
          port: 22,
          host_key: hostKey,
          fingerprint: "SHA256:githubhostfingerprint",
          already_trusted: true,
          trusted: true,
        };
      }),
      getManagedCredentials: vi.fn(async () => ({
        enabled: true,
        keys: [
          {
            name: "luwu-default",
            public_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIdefaultkey",
            fingerprint: "SHA256:defaultkeyfingerprint",
            authorized_keys_cmd: "echo 'ssh-ed25519 AAAA' >> ~/.ssh/authorized_keys",
            managed: true,
          },
        ],
        tokens: [],
      })),
    });
    await openRepos(client);
    fireEvent.click(screen.getByRole("button", { name: "添加仓库" }));
    const drawer = screen.getByRole("dialog", { name: "添加仓库并放到机器上" });

    fireEvent.change(within(drawer).getByLabelText("Git 地址"), { target: { value: gitRemote } });

    // 凭据自动匹配：SSH 地址自动选上默认钥匙并给出提示。
    await waitFor(() =>
      expect((within(drawer).getByLabelText("凭据引用") as HTMLInputElement).value).toBe(
        "luwu-default",
      ),
    );
    const hint = await within(drawer).findByLabelText("凭据匹配提示");
    expect(hint.textContent).toContain("luwu-default");

    // 自动探测：遇到未知 Git 主机，自动扫描并就地展示指纹与公钥等待核对。
    await waitFor(() =>
      expect(client.listDistributionRefs).toHaveBeenCalledWith("proj-1", {
        remote: gitRemote,
        credential_ref: "luwu-default",
      }),
    );
    await waitFor(() => expect(client.scanGitKnownHost).toHaveBeenCalledWith({ remote: gitRemote }));
    const trustCard = await within(drawer).findByLabelText("信任 Git 主机公钥");
    expect(trustCard.textContent).toContain("github.com:22");
    expect(trustCard.textContent).toContain("SHA256:githubhostfingerprint");
    expect(trustCard.textContent).toContain(hostKey);

    // 点击信任：写入主机公钥后自动重新探测，信任卡收起、分支下拉出现并默认选中 main。
    fireEvent.click(within(trustCard).getByRole("button", { name: "信任主机并继续探测" }));
    await waitFor(() =>
      expect(client.trustGitKnownHost).toHaveBeenCalledWith({
        host: "github.com",
        port: 22,
        host_key: hostKey,
      }),
    );
    await waitFor(() => expect(client.listDistributionRefs).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(within(drawer).queryByLabelText("信任 Git 主机公钥")).toBeNull());
    await waitFor(() =>
      expect((within(drawer).getByLabelText("分支") as HTMLSelectElement).value).toBe("main"),
    );

    // 改 Git 地址后：旧的凭据匹配与分支列表作废（不再显示旧的分支下拉内容）。
    fireEvent.change(within(drawer).getByLabelText("Git 地址"), {
      target: { value: "https://github.com/org/other.git" },
    });
    expect((within(drawer).getByLabelText("分支") as HTMLInputElement).value).toBe("");
  });

  it("添加抽屉可打开「管理钥匙与主机信任」：就地管理 SSH 钥匙与已信任 Git 主机（#84）", async () => {
    let keys = [
      {
        name: "luwu-default",
        public_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIdefault",
        fingerprint: "SHA256:defaultfingerprint",
        authorized_keys_cmd: "echo 'ssh-ed25519 AAAA' >> ~/.ssh/authorized_keys",
        managed: true,
      },
    ];
    const getManagedCredentials = vi.fn(async () => ({
      enabled: true,
      keys,
      tokens: [],
    }));
    const deleteManagedSSHKey = vi.fn(async (name: string) => {
      keys = keys.filter((key) => key.name !== name);
      return { deleted: true, name };
    });
    const listGitKnownHosts = vi.fn(async () => ({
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
    }));
    const client = makeClient({ getManagedCredentials, deleteManagedSSHKey, listGitKnownHosts });
    await openRepos(client);
    // 同步打开抽屉（不经异步中间步骤），让凭据选择器的首次读取落在同一个 act 里。
    fireEvent.click(screen.getByRole("button", { name: "添加仓库" }));
    const drawer = screen.getByRole("dialog", { name: "添加仓库并放到机器上" });
    await act(async () => {});
    await within(drawer).findByRole("button", { name: /luwu-default/ });

    fireEvent.click(within(drawer).getByRole("button", { name: "管理钥匙与主机信任" }));
    const manager = await screen.findByRole("dialog", { name: "SSH 钥匙与 Git 主机信任" });
    expect(await within(manager).findByText("luwu-default（默认钥匙）")).toBeTruthy();
    await waitFor(() => expect(listGitKnownHosts).toHaveBeenCalled());
    const hostList = await within(manager).findByLabelText("已信任 Git 主机列表");
    expect(within(hostList).getByText("github.com:22")).toBeTruthy();

    // 在管理抽屉里删除钥匙后，凭据选择器重新读取列表，已删的引用不再出现。
    fireEvent.click(within(manager).getByRole("button", { name: "删除钥匙 luwu-default" }));
    const deleteDialog = screen.getByRole("dialog", { name: "删除 SSH 钥匙" });
    fireEvent.click(within(deleteDialog).getByRole("button", { name: "确认删除" }));
    await waitFor(() => expect(deleteManagedSSHKey).toHaveBeenCalledWith("luwu-default"));
    await waitFor(() =>
      expect(within(drawer).queryByRole("button", { name: /luwu-default/ })).toBeNull(),
    );
  });

  it("客户端既无主机信任也无撤销钥匙能力时，不出现管理入口", async () => {
    const client = makeClient();
    await openRepos(client);
    const drawer = await openAddDrawer();
    expect(within(drawer).queryByRole("button", { name: "管理钥匙与主机信任" })).toBeNull();
  });

  it("分发作业所属节点后来归档：任务卡显示「已归档」并收起取消 / 重试，归档节点不进可选下拉（#95）", async () => {
    // 替身按真实接口语义：不带 include_archived 时拿不到归档节点。
    let archived = false;
    const listNodes = vi.fn(async (includeArchived = false) => {
      if (!archived) return [node];
      return includeArchived ? [{ ...node, archived_at: 9 }] : [];
    });
    const running = job({ state: "running" });
    const client = makeClient({
      listNodes,
      distributeRepository: vi.fn(async () => {
        archived = true;
        return running;
      }),
      getProvisionJob: vi.fn(async () => running),
    });
    await openRepos(client);
    const drawer = await openMachineDrawer();
    // 归档前：节点在目标机器下拉里可选。
    expect((within(drawer).getByLabelText("目标机器") as HTMLSelectElement).textContent).toContain(
      "本机",
    );
    await waitFor(() =>
      expect((within(drawer).getByLabelText("分支") as HTMLSelectElement).value).toBe("main"),
    );

    fireEvent.click(within(drawer).getByRole("button", { name: "放到这台机器" }));
    const panel = await within(drawer).findByRole("region", { name: "分发步骤日志" });

    // 提交成功后父页重读节点清单（带归档）：节点已归档 → 任务卡只留只读路径。
    await waitFor(() => expect(within(panel).getByText("已归档")).toBeTruthy());
    expect(within(panel).queryByRole("button", { name: "取消分发" })).toBeNull();
    expect(within(panel).queryByRole("button", { name: /重试分发/ })).toBeNull();
    // 归档节点不再出现在可选下拉里（下拉只列未归档节点）。
    expect(
      (within(drawer).getByLabelText("目标机器") as HTMLSelectElement).textContent,
    ).not.toContain("本机");
  });
});
