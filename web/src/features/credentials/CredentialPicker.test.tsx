import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState, type ComponentProps } from "react";
import { describe, expect, it, vi } from "vitest";

import { LuWuClient } from "../../api/client";
import type {
  GitKnownHostsView,
  ManagedCredentialsView,
  ManagedSSHKeyView,
  ManagedTokenView,
} from "../../api/client";
import { CredentialPicker } from "./CredentialPicker";
import { CredentialsManagerDrawer } from "./CredentialsManagerDrawer";

const defaultKey: ManagedSSHKeyView = {
  name: "luwu-default",
  public_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIdefaultKeyMaterial luwu-default",
  fingerprint: "SHA256:defaultfingerprint0000000000000000000000000000",
  authorized_keys_cmd:
    "mkdir -p ~/.ssh && grep -qxF 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIdefaultKeyMaterial luwu-default' ~/.ssh/authorized_keys || echo 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIdefaultKeyMaterial luwu-default' >> ~/.ssh/authorized_keys",
  managed: true,
};

const githubToken: ManagedTokenView = { name: "github_ro", username: "x-access-token" };

function credentials(over: Partial<ManagedCredentialsView> = {}): ManagedCredentialsView {
  return {
    enabled: true,
    keys: [defaultKey],
    tokens: [githubToken],
    ...over,
  };
}

/** makeClient 造一个实现了受管凭据接口的客户端替身；每个方法可单独覆盖。 */
function makeClient(overrides: Partial<Record<string, unknown>> = {}) {
  const client = {
    getManagedCredentials: vi.fn(async () => credentials()),
    createManagedSSHKey: vi.fn(async (name: string): Promise<ManagedSSHKeyView> => ({
      ...defaultKey,
      name,
      public_key: `ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI${name} ${name}`,
      fingerprint: `SHA256:fingerprint-${name}`,
      authorized_keys_cmd: `echo 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI${name}' >> ~/.ssh/authorized_keys`,
    })),
    saveManagedToken: vi.fn(async (input: { name: string; username: string }): Promise<ManagedTokenView> => ({
      name: input.name,
      username: input.username,
    })),
    ...overrides,
  };
  return client as unknown as LuWuClient & Record<string, ReturnType<typeof vi.fn>>;
}

/** Harness 受控包装：把 onChange 写回 value，方便断言选中后输入框跟着变。 */
function Harness(props: ComponentProps<typeof CredentialPicker>) {
  const [value, setValue] = useState(props.value);
  return <CredentialPicker {...props} value={value} onChange={(next) => setValue(next)} />;
}

describe("CredentialPicker 优雅降级", () => {
  it("旧测试替身没有 getManagedCredentials 时静默退化为普通受控输入框，不出现快捷区", () => {
    const onChange = vi.fn();
    // 旧替身：只有旧的几个方法，没有受管凭据接口。
    const legacy = { listRepositories: vi.fn(async () => []) } as unknown as LuWuClient;
    render(<CredentialPicker client={legacy} value="agent" onChange={onChange} mode="ssh" />);

    const input = screen.getByLabelText("凭据引用") as HTMLInputElement;
    expect(input.value).toBe("agent");
    expect(input.placeholder).toContain("agent");
    expect(screen.queryByRole("button", { name: /新建 SSH 钥匙/ })).toBeNull();
    expect(screen.queryByRole("button", { name: "luwu-default（默认钥匙）" })).toBeNull();

    fireEvent.change(input, { target: { value: "deploy_key" } });
    expect(onChange).toHaveBeenCalledWith("deploy_key");
  });

  it("降级后的输入框仍正常受控：改一次，value 跟着变", () => {
    const legacy = {} as unknown as LuWuClient;
    render(<Harness client={legacy} value="" onChange={() => undefined} mode="auto" />);
    const input = screen.getByLabelText("凭据引用") as HTMLInputElement;
    fireEvent.change(input, { target: { value: "github_ro" } });
    expect(input.value).toBe("github_ro");
  });
});

describe("CredentialPicker 受管 SSH 钥匙", () => {
  it("加载受管钥匙后展示默认钥匙与 agent 芯片；选中后展示指纹、公钥与节点免密授权命令", async () => {
    const client = makeClient();
    render(<Harness client={client} value="" onChange={() => undefined} mode="ssh" usageTarget="node" />);

    const chip = await screen.findByRole("button", { name: "luwu-default（默认钥匙）" });
    expect(screen.getByRole("button", { name: "agent" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /保存 HTTPS 令牌/ })).toBeNull();

    fireEvent.click(chip);
    expect((screen.getByLabelText("凭据引用") as HTMLInputElement).value).toBe("luwu-default");

    const card = screen.getByRole("region", { name: "SSH 公钥与免密授权" });
    expect(within(card).getByText(defaultKey.fingerprint)).toBeTruthy();
    expect(within(card).getByText(defaultKey.public_key)).toBeTruthy();
    expect(within(card).getByRole("button", { name: "复制 SSH 公钥" })).toBeTruthy();
    expect(within(card).getByText("复制公钥")).toBeTruthy();
    expect(within(card).getByRole("button", { name: "复制节点免密授权命令" })).toBeTruthy();
    expect(within(card).getByText(defaultKey.authorized_keys_cmd)).toBeTruthy();
    expect(card.textContent).toContain("在目标节点终端执行即可免密登录");

    // 手敲引用名同样受控，并且命中钥匙时卡片随之出现。
    fireEvent.change(screen.getByLabelText("凭据引用"), { target: { value: "agent" } });
    expect(screen.queryByRole("region", { name: "SSH 公钥与免密授权" })).toBeNull();
  });

  it("usageTarget=git 时不展示节点授权命令，改为提示把公钥加到 Deploy Keys", async () => {
    const client = makeClient();
    render(<Harness client={client} value="luwu-default" onChange={() => undefined} mode="ssh" usageTarget="git" />);

    const card = await screen.findByRole("region", { name: "SSH 公钥与免密授权" });
    expect(card.textContent).toContain("Deploy Keys");
    expect(card.textContent).toContain("无需在节点配置 Git 密钥");
    expect(within(card).queryByRole("button", { name: "复制节点免密授权命令" })).toBeNull();
    expect(within(card).getByRole("button", { name: "复制 SSH 公钥" })).toBeTruthy();
  });

  it("新建 SSH 钥匙：校验名称与脏表单守卫，生成后自动选中并展示新公钥", async () => {
    const client = makeClient();
    render(<Harness client={client} value="" onChange={() => undefined} mode="ssh" usageTarget="git" />);
    await screen.findByRole("button", { name: "luwu-default（默认钥匙）" });

    fireEvent.click(screen.getByRole("button", { name: /新建 SSH 钥匙/ }));
    const dialog = screen.getByRole("dialog", { name: "新建 SSH 钥匙" });
    const input = within(dialog).getByLabelText("钥匙名称") as HTMLInputElement;
    const submit = within(dialog).getByRole("button", { name: "生成钥匙" }) as HTMLButtonElement;
    expect(submit.disabled).toBe(true);

    // 保留名 agent 与非法规格都被拦住。
    fireEvent.change(input, { target: { value: "agent" } });
    expect(submit.disabled).toBe(true);
    expect(dialog.textContent).toContain("agent 是内建的 SSH Agent 引用");
    fireEvent.change(input, { target: { value: "bad/name" } });
    expect(submit.disabled).toBe(true);

    fireEvent.change(input, { target: { value: "github-deploy" } });
    expect(submit.disabled).toBe(false);

    // 脏表单守卫：Escape 只展开确认条，不直接丢输入。
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.getByRole("dialog", { name: "新建 SSH 钥匙" })).toBeTruthy();
    expect(within(dialog).getByText("表单有未保存的改动")).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "继续编辑" }));
    expect(within(dialog).queryByText("表单有未保存的改动")).toBeNull();

    fireEvent.click(submit);
    await waitFor(() => expect(client.createManagedSSHKey).toHaveBeenCalledWith("github-deploy"));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "新建 SSH 钥匙" })).toBeNull());

    expect((screen.getByLabelText("凭据引用") as HTMLInputElement).value).toBe("github-deploy");
    const card = screen.getByRole("region", { name: "SSH 公钥与免密授权" });
    expect(
      within(card).getByText("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIgithub-deploy github-deploy"),
    ).toBeTruthy();
    expect(within(card).getByRole("button", { name: "复制 SSH 公钥" })).toBeTruthy();
    // 新钥匙同时进入快捷芯片列表。
    expect(screen.getByRole("button", { name: "github-deploy" })).toBeTruthy();
  });
});

describe("CredentialPicker 保存 HTTPS 令牌", () => {
  it("令牌只写不回显：保存后自动选中，弹窗关闭且页面不含明文", async () => {
    const secret = "ghp_thisIsSecretTokenMaterial0123456789";
    const client = makeClient({
      getManagedCredentials: vi.fn(async () => credentials({ tokens: [] })),
    });
    render(<Harness client={client} value="" onChange={() => undefined} mode="token" />);

    fireEvent.click(await screen.findByRole("button", { name: /保存 HTTPS 令牌/ }));
    expect(screen.queryByRole("button", { name: /新建 SSH 钥匙/ })).toBeNull();

    const dialog = screen.getByRole("dialog", { name: "保存 HTTPS 令牌" });
    const secretInput = within(dialog).getByLabelText("只读访问令牌") as HTMLInputElement;
    expect(secretInput.type).toBe("password");

    fireEvent.change(within(dialog).getByLabelText("令牌引用名"), { target: { value: " github_ro " } });
    fireEvent.change(within(dialog).getByLabelText("令牌用户名"), { target: { value: " x-access-token " } });
    fireEvent.change(secretInput, { target: { value: secret } });
    fireEvent.click(within(dialog).getByRole("button", { name: "保存令牌" }));

    await waitFor(() =>
      expect(client.saveManagedToken).toHaveBeenCalledWith({
        name: "github_ro",
        username: "x-access-token",
        token: secret,
      }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "保存 HTTPS 令牌" })).toBeNull());

    // 自动回填选中，快捷芯片只显示引用名与用户名。
    expect((screen.getByLabelText("凭据引用") as HTMLInputElement).value).toBe("github_ro");
    expect(screen.getByRole("button", { name: "github_ro (x-access-token)" })).toBeTruthy();
    // 界面不回显令牌正文，也不残留密码输入框。
    expect(document.body.textContent ?? "").not.toContain(secret);
    expect(document.querySelector('input[type="password"]')).toBeNull();
  });

  it("未填全时保存按钮禁用；脏表单按 Escape 先确认再放弃", async () => {
    const client = makeClient({
      getManagedCredentials: vi.fn(async () => credentials({ tokens: [] })),
    });
    render(<Harness client={client} value="" onChange={() => undefined} mode="token" />);
    fireEvent.click(await screen.findByRole("button", { name: /保存 HTTPS 令牌/ }));
    const dialog = screen.getByRole("dialog", { name: "保存 HTTPS 令牌" });
    const save = within(dialog).getByRole("button", { name: "保存令牌" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);

    fireEvent.change(within(dialog).getByLabelText("令牌引用名"), { target: { value: "github_ro" } });
    fireEvent.keyDown(document, { key: "Escape" });
    expect(within(dialog).getByText("表单有未保存的改动")).toBeTruthy();

    fireEvent.click(within(dialog).getByRole("button", { name: "放弃更改并关闭" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "保存 HTTPS 令牌" })).toBeNull());
    expect(client.saveManagedToken).not.toHaveBeenCalled();
  });
});

describe("CredentialPicker 留空选项", () => {
  it("allowEmpty 提供「留空（公开/离线）」芯片，点击后清空引用名", async () => {
    const client = makeClient();
    render(<Harness client={client} value="github_ro" onChange={() => undefined} mode="auto" allowEmpty />);
    await screen.findByRole("button", { name: "github_ro (x-access-token)" });

    const empty = screen.getByRole("button", { name: "留空（公开/离线）" });
    expect(empty.getAttribute("aria-pressed")).toBe("false");
    fireEvent.click(empty);
    expect((screen.getByLabelText("凭据引用") as HTMLInputElement).value).toBe("");
    expect(empty.getAttribute("aria-pressed")).toBe("true");
  });
});

// ------------------------------------------------------------ 客户端契约

type Call = { url: string; init: RequestInit & { headers: Record<string, string> } };

function fakeFetch(responses: unknown[], calls: Call[]): typeof fetch {
  return (async (url: string, init: RequestInit) => {
    calls.push({ url: String(url), init: init as Call["init"] });
    const data = responses[Math.min(calls.length - 1, responses.length - 1)];
    return {
      ok: true,
      status: 200,
      text: async () => JSON.stringify({ data, request_id: "req-1" }),
    } as unknown as Response;
  }) as unknown as typeof fetch;
}

function clientWith(responses: unknown[]): { client: LuWuClient; calls: Call[] } {
  const calls: Call[] = [];
  const client = new LuWuClient({ fetchImpl: fakeFetch(responses, calls) });
  client.setCSRF("csrf-1");
  return { client, calls };
}

describe("LuWuClient 的仓库与托管凭据契约", () => {
  it("createRepository 只传三个参数时不发送 trusted_remote，请求体与旧行为完全一致", async () => {
    const { client, calls } = clientWith([{ repository: { id: "repo-1", logical_key: "luwu-cli" } }]);
    await client.createRepository("proj-1", "luwu-cli", "");

    expect(calls[0]?.url).toBe("/api/v1/projects/proj-1/repositories");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBe("csrf-1");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
    const body = JSON.parse(String(calls[0]?.init.body));
    expect(body).toEqual({ logical_key: "luwu-cli" });
    expect(body).not.toHaveProperty("default_baseline");
    expect(body).not.toHaveProperty("trusted_remote");
  });

  it("createRepository 传 trustedRemote 时才附带去空白的 trusted_remote", async () => {
    const { client, calls } = clientWith([{ repository: { id: "repo-1" } }]);
    await client.createRepository(
      "proj-1",
      "luwu-cli",
      "0123456789abcdef0123456789abcdef01234567",
      "  https://github.com/acme/app.git  ",
    );

    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({
      logical_key: "luwu-cli",
      default_baseline: "0123456789abcdef0123456789abcdef01234567",
      trusted_remote: "https://github.com/acme/app.git",
    });
  });

  it("createRepository 第四个参数为空串时同样不发 trusted_remote", async () => {
    const { client, calls } = clientWith([{ repository: { id: "repo-1" } }]);
    await client.createRepository("proj-1", "luwu-cli", "", "   ");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ logical_key: "luwu-cli" });
  });

  it("createRepositoryAlias 走仓库别名接口并带幂等键", async () => {
    const alias = {
      id: "alias-1",
      repo_id: "repo-1",
      project_id: "proj-1",
      trusted_remote: "https://github.com/acme/app.git",
      confirmed_by: "actor-1",
      confirmed_at: 1700000000,
    };
    const { client, calls } = clientWith([{ alias }]);
    const got = await client.createRepositoryAlias("proj-1", "repo-1", " https://github.com/acme/app.git ");

    expect(calls[0]?.url).toBe("/api/v1/projects/proj-1/repositories/repo-1/aliases");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBe("csrf-1");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({
      trusted_remote: "https://github.com/acme/app.git",
    });
    expect(got).toEqual(alias);
  });

  it("getManagedCredentials 读 /api/v1/managed-credentials 并把缺失的数组归一为空数组", async () => {
    const { client, calls } = clientWith([{ enabled: true }]);
    const got = await client.getManagedCredentials();

    expect(calls[0]?.url).toBe("/api/v1/managed-credentials");
    expect(calls[0]?.init.method).toBe("GET");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toBeUndefined();
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBe("csrf-1");
    expect(got).toEqual({ enabled: true, keys: [], tokens: [] });
  });

  it("createManagedSSHKey 与 saveManagedToken 写对路径、修剪名字并取回嵌套结果", async () => {
    const newKey: ManagedSSHKeyView = { ...defaultKey, name: "github-deploy" };
    const savedToken: ManagedTokenView = { name: "github_ro", username: "x-access-token" };
    const { client, calls } = clientWith([{ key: newKey }, { token: savedToken }]);

    const key = await client.createManagedSSHKey("  github-deploy  ");
    expect(calls[0]?.url).toBe("/api/v1/managed-credentials/ssh-keys");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ name: "github-deploy" });
    expect(key).toEqual(newKey);

    const token = await client.saveManagedToken({
      name: " github_ro ",
      username: " x-access-token ",
      token: "raw-secret-not-trimmed",
    });
    expect(calls[1]?.url).toBe("/api/v1/managed-credentials/tokens");
    expect(JSON.parse(String(calls[1]?.init.body))).toEqual({
      name: "github_ro",
      username: "x-access-token",
      token: "raw-secret-not-trimmed",
    });
    expect(token).toEqual(savedToken);
  });

  it("Git 主机扫描与信任走 known-hosts 接口，分发引用探测走 distributions/refs", async () => {
    const scan = {
      host: "github.com",
      port: 22,
      host_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIhostKey",
      fingerprint: "SHA256:hostfingerprint",
      already_trusted: false,
    };
    const { client, calls } = clientWith([
      scan,
      { ...scan, already_trusted: true, trusted: true },
      { remote: "git@github.com:acme/app.git", refs: [{ name: "main", kind: "branch", oid: "a".repeat(40) }] },
    ]);

    const scanned = await client.scanGitKnownHost({ remote: "git@github.com:acme/app.git" });
    expect(calls[0]?.url).toBe("/api/v1/git-known-hosts/scan");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ remote: "git@github.com:acme/app.git" });
    expect(scanned).toEqual(scan);

    const trusted = await client.trustGitKnownHost({
      host: "github.com",
      port: 22,
      host_key: scan.host_key,
    });
    expect(calls[1]?.url).toBe("/api/v1/git-known-hosts");
    expect(JSON.parse(String(calls[1]?.init.body))).toEqual({
      host: "github.com",
      port: 22,
      host_key: scan.host_key,
    });
    expect(trusted.trusted).toBe(true);

    const refs = await client.listDistributionRefs("proj 1", {
      remote: "git@github.com:acme/app.git",
      credential_ref: "github-deploy",
    });
    expect(calls[2]?.url).toBe("/api/v1/projects/proj%201/distributions/refs");
    expect(JSON.parse(String(calls[2]?.init.body))).toEqual({
      remote: "git@github.com:acme/app.git",
      credential_ref: "github-deploy",
    });
    expect(refs.refs).toHaveLength(1);
    expect(refs.refs[0]?.name).toBe("main");
    expect(refs.refs[0]?.kind).toBe("branch");
  });
});

// ------------------------------------------------ 凭据与 Git 主机信任管理抽屉（#83）

function knownHosts(over: Partial<GitKnownHostsView> = {}): GitKnownHostsView {
  return {
    enabled: true,
    hosts: [
      {
        pattern: "github.com",
        host: "github.com",
        port: 22,
        algorithm: "ssh-ed25519",
        host_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIgithubHostKey",
        fingerprint: "SHA256:githubBuiltinFingerprint000000000000000000000",
        builtin: true,
      },
      {
        pattern: "[git.example.com]:2222",
        host: "git.example.com",
        port: 2222,
        algorithm: "ssh-ed25519",
        host_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexampleHostKey",
        fingerprint: "SHA256:exampleManualFingerprint00000000000000000000",
        builtin: false,
      },
    ],
    ...over,
  };
}

describe("CredentialsManagerDrawer 凭据与 Git 主机信任管理（#83）", () => {
  it("分组展示 SSH 钥匙、HTTPS 令牌与已信任 Git 主机，标明内置官方 / 人工确认", async () => {
    const client = makeClient({
      listGitKnownHosts: vi.fn(async () => knownHosts()),
    });
    render(<CredentialsManagerDrawer client={client} open onClose={vi.fn()} />);

    const drawer = screen.getByRole("dialog", { name: "SSH 钥匙与 Git 主机信任" });
    // SSH 钥匙：名称、指纹、公钥与授权命令的复制按钮。
    expect(await within(drawer).findByText("luwu-default（默认钥匙）")).toBeTruthy();
    expect(within(drawer).getByText(defaultKey.fingerprint)).toBeTruthy();
    expect(within(drawer).getByRole("button", { name: "复制公钥" })).toBeTruthy();
    expect(within(drawer).getByRole("button", { name: "复制节点免密授权命令" })).toBeTruthy();

    // HTTPS 令牌：只显示引用名与用户名，注明只写不回显。
    expect(within(drawer).getByText("github_ro")).toBeTruthy();
    expect(within(drawer).getByText("用户名 x-access-token")).toBeTruthy();
    expect(within(drawer).getByText("只写不回显")).toBeTruthy();

    // Git 主机：内置官方 / 人工确认徽标、端口与指纹。
    const hostList = await within(drawer).findByLabelText("已信任 Git 主机列表");
    const builtinRow = within(hostList).getByText("github.com:22").closest("li");
    const manualRow = within(hostList).getByText("git.example.com:2222").closest("li");
    if (!builtinRow || !manualRow) throw new Error("缺少 Git 主机行");
    expect(builtinRow.textContent).toContain("内置官方");
    expect(builtinRow.textContent).toContain("ssh-ed25519");
    expect(builtinRow.textContent).toContain("SHA256:githubBuiltinFingerprint");
    expect(manualRow.textContent).toContain("人工确认");
    expect(manualRow.textContent).toContain("SHA256:exampleManualFingerprint");
  });

  it("删除 SSH 钥匙与撤销 HTTPS 令牌都要二次确认，确认后调接口并刷新列表", async () => {
    const getManagedCredentials = vi.fn(async () => credentials({ keys: [defaultKey], tokens: [githubToken] }));
    const deleteManagedSSHKey = vi.fn(async (name: string) => ({ deleted: true, name }));
    const deleteManagedToken = vi.fn(async (name: string) => ({ deleted: true, name }));
    const client = makeClient({
      getManagedCredentials,
      deleteManagedSSHKey,
      deleteManagedToken,
      listGitKnownHosts: vi.fn(async () => knownHosts()),
    });
    render(<CredentialsManagerDrawer client={client} open onClose={vi.fn()} />);
    const drawer = screen.getByRole("dialog", { name: "SSH 钥匙与 Git 主机信任" });

    // 取消不删。
    fireEvent.click(await within(drawer).findByRole("button", { name: "删除钥匙 luwu-default" }));
    const firstDialog = screen.getByRole("dialog", { name: "删除 SSH 钥匙" });
    expect(firstDialog.textContent).toContain("托管节点");
    expect(firstDialog.textContent).toContain("更换凭据");
    fireEvent.click(within(firstDialog).getByRole("button", { name: "先不删" }));
    expect(deleteManagedSSHKey).not.toHaveBeenCalled();

    // 确认删除后刷新列表，钥匙行消失。
    getManagedCredentials.mockImplementation(async () => credentials({ keys: [], tokens: [githubToken] }));
    fireEvent.click(within(drawer).getByRole("button", { name: "删除钥匙 luwu-default" }));
    const confirmDialog = screen.getByRole("dialog", { name: "删除 SSH 钥匙" });
    fireEvent.click(within(confirmDialog).getByRole("button", { name: "确认删除" }));
    await waitFor(() => expect(deleteManagedSSHKey).toHaveBeenCalledWith("luwu-default"));
    await waitFor(() => expect(within(drawer).queryByText("luwu-default（默认钥匙）")).toBeNull());
    expect(getManagedCredentials.mock.calls.length).toBeGreaterThanOrEqual(2);

    // 撤销令牌：确认后调 deleteManagedToken 并刷新。
    getManagedCredentials.mockImplementation(async () => credentials({ keys: [], tokens: [] }));
    fireEvent.click(within(drawer).getByRole("button", { name: "撤销令牌 github_ro" }));
    const revokeDialog = screen.getByRole("dialog", { name: "撤销 HTTPS 令牌" });
    fireEvent.click(within(revokeDialog).getByRole("button", { name: "确认撤销" }));
    await waitFor(() => expect(deleteManagedToken).toHaveBeenCalledWith("github_ro"));
    await waitFor(() => expect(within(drawer).queryByText("github_ro")).toBeNull());
  });

  it("在管理抽屉里新建 SSH 钥匙，生成后立即出现在钥匙列表", async () => {
    let keys: ManagedSSHKeyView[] = [defaultKey];
    const createManagedSSHKey = vi.fn(async (name: string) => {
      const created: ManagedSSHKeyView = {
        ...defaultKey,
        name,
        public_key: `ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI${name}`,
        fingerprint: `SHA256:${name}`,
      };
      keys = [...keys, created];
      return created;
    });
    const client = makeClient({
      getManagedCredentials: vi.fn(async () => credentials({ keys, tokens: [] })),
      createManagedSSHKey,
      listGitKnownHosts: vi.fn(async () => knownHosts()),
    });
    render(<CredentialsManagerDrawer client={client} open onClose={vi.fn()} />);
    const drawer = screen.getByRole("dialog", { name: "SSH 钥匙与 Git 主机信任" });

    fireEvent.click(await within(drawer).findByRole("button", { name: /新建 SSH 钥匙/ }));
    const dialog = screen.getByRole("dialog", { name: "新建 SSH 钥匙" });
    fireEvent.change(within(dialog).getByLabelText("钥匙名称"), { target: { value: "github-deploy" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "生成钥匙" }));

    await waitFor(() => expect(createManagedSSHKey).toHaveBeenCalledWith("github-deploy"));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "新建 SSH 钥匙" })).toBeNull());
    expect(await within(drawer).findByText("github-deploy")).toBeTruthy();
    expect(within(drawer).getByText("SHA256:github-deploy")).toBeTruthy();
  });

  it("Git 主机：扫描后必须勾选核对指纹才能信任；移除信任调 removeGitKnownHost", async () => {
    const scanResult = {
      host: "git.example.com",
      port: 2222,
      host_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAInewHostKey",
      fingerprint: "SHA256:newHostFingerprint0000000000000000000000000",
      already_trusted: false,
    };
    const listGitKnownHosts = vi.fn(async () => knownHosts());
    const scanGitKnownHost = vi.fn(async () => scanResult);
    const trustGitKnownHost = vi.fn(async () => ({ ...scanResult, already_trusted: true, trusted: true }));
    const removeGitKnownHost = vi.fn(async (input: { host: string; port: number; algorithm?: string }) => ({
      removed: 1,
      host: input.host,
      port: input.port,
    }));
    const client = makeClient({
      listGitKnownHosts,
      scanGitKnownHost,
      trustGitKnownHost,
      removeGitKnownHost,
    });
    render(<CredentialsManagerDrawer client={client} open onClose={vi.fn()} />);
    const drawer = screen.getByRole("dialog", { name: "SSH 钥匙与 Git 主机信任" });
    await within(drawer).findByLabelText("已信任 Git 主机列表");

    const scanButton = within(drawer).getByRole("button", { name: /扫描主机指纹/ }) as HTMLButtonElement;
    expect(scanButton.disabled).toBe(true);
    fireEvent.change(within(drawer).getByLabelText("Git 主机或 SSH URL"), {
      target: { value: "  git@git.example.com:acme/app.git  " },
    });
    expect(scanButton.disabled).toBe(false);
    fireEvent.click(scanButton);
    await waitFor(() =>
      expect(scanGitKnownHost).toHaveBeenCalledWith({ remote: "git@git.example.com:acme/app.git" }),
    );

    const scanSection = await within(drawer).findByLabelText("扫描到的 Git 主机指纹");
    expect(scanSection.textContent).toContain(scanResult.fingerprint);
    const trustButton = within(scanSection).getByRole("button", { name: "信任该主机" }) as HTMLButtonElement;
    // 没勾选带外核对之前不能信任。
    expect(trustButton.disabled).toBe(true);
    fireEvent.click(within(scanSection).getByLabelText("我已带外核对指纹"));
    expect(trustButton.disabled).toBe(false);
    fireEvent.click(trustButton);

    await waitFor(() =>
      expect(trustGitKnownHost).toHaveBeenCalledWith({
        host: "git.example.com",
        port: 2222,
        host_key: scanResult.host_key,
      }),
    );
    await waitFor(() => expect(within(drawer).queryByLabelText("扫描到的 Git 主机指纹")).toBeNull());
    expect(listGitKnownHosts.mock.calls.length).toBeGreaterThanOrEqual(2);

    fireEvent.click(within(drawer).getByRole("button", { name: "移除信任 git.example.com:2222" }));
    await waitFor(() =>
      expect(removeGitKnownHost).toHaveBeenCalledWith({
        host: "git.example.com",
        port: 2222,
        algorithm: "ssh-ed25519",
      }),
    );
  });
});

// ------------------------------------------------------- 生命周期客户端契约（#83）

describe("LuWuClient 生命周期契约（#83）", () => {
  it("列表方法默认 URL 不带查询串，includeArchived=true 时带 ?include_archived=1", async () => {
    const urls: string[] = [];
    const fetchImpl = (async (url: string) => {
      urls.push(String(url));
      return {
        ok: true,
        status: 200,
        text: async () =>
          JSON.stringify({
            data: {
              projects: [],
              workspace_id: "ws-1",
              nodes: [],
              repositories: [],
              bindings: [],
              bots: [],
              materials: [],
            },
            request_id: "req-1",
          }),
      } as unknown as Response;
    }) as unknown as typeof fetch;
    const client = new LuWuClient({ fetchImpl });

    await client.listProjects();
    await client.listNodes();
    await client.listRepositories("p1");
    await client.listBindings("p1");
    await client.listBots("p1");
    await client.listMaterials("p1");
    await client.listProjects(true);
    await client.listNodes(true);
    await client.listRepositories("p1", true);
    await client.listBindings("p1", true);
    await client.listBots("p1", true);
    await client.listMaterials("p1", true);

    expect(urls).toEqual([
      "/api/v1/projects",
      "/api/v1/nodes",
      "/api/v1/projects/p1/repositories",
      "/api/v1/projects/p1/bindings",
      "/api/v1/projects/p1/bots",
      "/api/v1/projects/p1/materials",
      "/api/v1/projects?include_archived=1",
      "/api/v1/nodes?include_archived=1",
      "/api/v1/projects/p1/repositories?include_archived=1",
      "/api/v1/projects/p1/bindings?include_archived=1",
      "/api/v1/projects/p1/bots?include_archived=1",
      "/api/v1/projects/p1/materials?include_archived=1",
    ]);
  });

  it("listGitKnownHosts 读 /api/v1/git-known-hosts 并归一缺省字段", async () => {
    const { client, calls } = clientWith([{ enabled: true }]);
    const got = await client.listGitKnownHosts();
    expect(calls[0]?.url).toBe("/api/v1/git-known-hosts");
    expect(calls[0]?.init.method).toBe("GET");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toBeUndefined();
    expect(got).toEqual({ enabled: true, hosts: [] });
  });

  type WriteCase = {
    label: string;
    response: unknown;
    run: (client: LuWuClient) => Promise<unknown>;
    method: "POST" | "PATCH" | "DELETE";
    url: string;
    ifMatch?: string;
    /** undefined 表示这个请求不带请求体。 */
    body?: Record<string, unknown>;
    check?: (result: unknown) => void;
  };

  it("全部生命周期写方法：方法、路径、If-Match、请求体与返回取值与后端契约一致", async () => {
    const cases: WriteCase[] = [
      {
        label: "removeNode 归档",
        response: { mode: "archived", node_id: "node-1", node: { id: "node-1", revision: 3 } },
        run: (c) => c.removeNode("node-1", 3),
        method: "DELETE",
        url: "/api/v1/nodes/node-1",
        ifMatch: "3",
        check: (r) => expect(r).toMatchObject({ mode: "archived", node_id: "node-1", node: { id: "node-1" } }),
      },
      {
        label: "removeNode 删除",
        response: { mode: "deleted", node_id: "node-1" },
        run: (c) => c.removeNode("node-1", 4),
        method: "DELETE",
        url: "/api/v1/nodes/node-1",
        ifMatch: "4",
        check: (r) => expect(r).toEqual({ mode: "deleted", node_id: "node-1" }),
      },
      {
        label: "restoreNode",
        response: { node: { id: "node-1", revision: 5 } },
        run: (c) => c.restoreNode("node-1", 4),
        method: "POST",
        url: "/api/v1/nodes/node-1/restore",
        ifMatch: "4",
        body: {},
        check: (r) => expect(r).toEqual({ id: "node-1", revision: 5 }),
      },
      {
        label: "deleteNodeEndpoint",
        response: { node: { id: "node-1", endpoints: [] } },
        run: (c) => c.deleteNodeEndpoint("node-1", "ep-2"),
        method: "DELETE",
        url: "/api/v1/nodes/node-1/endpoints/ep-2",
        check: (r) => expect(r).toEqual({ id: "node-1", endpoints: [] }),
      },
      {
        label: "updateManagedNodeCredential",
        response: { profile: { node_id: "node-1", credential_ref: "deploy_key" } },
        run: (c) => c.updateManagedNodeCredential("node-1", "  deploy_key  "),
        method: "PATCH",
        url: "/api/v1/nodes/node-1/managed-profile",
        body: { credential_ref: "deploy_key" },
        check: (r) => expect(r).toEqual({ node_id: "node-1", credential_ref: "deploy_key" }),
      },
      {
        label: "deleteManagedSSHKey",
        response: { deleted: true, name: "github deploy" },
        run: (c) => c.deleteManagedSSHKey("github deploy"),
        method: "DELETE",
        url: "/api/v1/managed-credentials/ssh-keys/github%20deploy",
        check: (r) => expect(r).toEqual({ deleted: true, name: "github deploy" }),
      },
      {
        label: "deleteManagedToken",
        response: { deleted: true, name: "github_ro" },
        run: (c) => c.deleteManagedToken("github_ro"),
        method: "DELETE",
        url: "/api/v1/managed-credentials/tokens/github_ro",
        check: (r) => expect(r).toEqual({ deleted: true, name: "github_ro" }),
      },
      {
        label: "removeGitKnownHost",
        response: { removed: 2, host: "github.com", port: 22 },
        run: (c) => c.removeGitKnownHost({ host: "github.com", port: 22, algorithm: "ssh-ed25519" }),
        method: "POST",
        url: "/api/v1/git-known-hosts/remove",
        body: { host: "github.com", port: 22, algorithm: "ssh-ed25519" },
        check: (r) => expect(r).toEqual({ removed: 2, host: "github.com", port: 22 }),
      },
      {
        label: "removeProject",
        response: { mode: "deleted", project_id: "proj-1" },
        run: (c) => c.removeProject("proj-1", 4),
        method: "DELETE",
        url: "/api/v1/projects/proj-1",
        ifMatch: "4",
        check: (r) => expect(r).toEqual({ mode: "deleted", project_id: "proj-1" }),
      },
      {
        label: "restoreProject",
        response: { project: { id: "proj-1", revision: 5 } },
        run: (c) => c.restoreProject("proj-1", 4),
        method: "POST",
        url: "/api/v1/projects/proj-1/restore",
        ifMatch: "4",
        body: {},
        check: (r) => expect(r).toEqual({ id: "proj-1", revision: 5 }),
      },
      {
        label: "updateRepository",
        response: { repository: { id: "repo-1", logical_key: "luwu-core" } },
        run: (c) =>
          c.updateRepository("proj-1", "repo-1", { logical_key: "luwu-core", default_baseline: "abc" }, 2),
        method: "PATCH",
        url: "/api/v1/projects/proj-1/repositories/repo-1",
        ifMatch: "2",
        body: { logical_key: "luwu-core", default_baseline: "abc" },
        check: (r) => expect(r).toEqual({ id: "repo-1", logical_key: "luwu-core" }),
      },
      {
        label: "removeRepository",
        response: { mode: "archived", repository_id: "repo-1", repository: { id: "repo-1" } },
        run: (c) => c.removeRepository("proj-1", "repo-1", 2),
        method: "DELETE",
        url: "/api/v1/projects/proj-1/repositories/repo-1",
        ifMatch: "2",
        check: (r) =>
          expect(r).toMatchObject({ mode: "archived", repository_id: "repo-1", repository: { id: "repo-1" } }),
      },
      {
        label: "restoreRepository",
        response: { repository: { id: "repo-1", revision: 3 } },
        run: (c) => c.restoreRepository("proj-1", "repo-1", 2),
        method: "POST",
        url: "/api/v1/projects/proj-1/repositories/repo-1/restore",
        ifMatch: "2",
        body: {},
        check: (r) => expect(r).toEqual({ id: "repo-1", revision: 3 }),
      },
      {
        label: "deleteRepositoryAlias",
        response: { deleted: true, alias_id: "alias-1" },
        run: (c) => c.deleteRepositoryAlias("proj-1", "repo-1", "alias-1"),
        method: "DELETE",
        url: "/api/v1/projects/proj-1/repositories/repo-1/aliases/alias-1",
        check: (r) => expect(r).toEqual({ deleted: true, alias_id: "alias-1" }),
      },
      {
        label: "updateBindingPath",
        response: { binding: { id: "bind-1", canonical_path: "/srv/luwu/core" } },
        run: (c) => c.updateBindingPath("bind-1", "  /srv/luwu/core  ", 2),
        method: "PATCH",
        url: "/api/v1/bindings/bind-1",
        ifMatch: "2",
        body: { path: "/srv/luwu/core" },
        check: (r) => expect(r).toEqual({ id: "bind-1", canonical_path: "/srv/luwu/core" }),
      },
      {
        label: "removeBinding",
        response: { mode: "archived", binding_id: "bind-1" },
        run: (c) => c.removeBinding("bind-1", 2),
        method: "DELETE",
        url: "/api/v1/bindings/bind-1",
        ifMatch: "2",
        check: (r) => expect(r).toEqual({ mode: "archived", binding_id: "bind-1" }),
      },
      {
        label: "restoreBinding",
        response: { binding: { id: "bind-1", revision: 3 } },
        run: (c) => c.restoreBinding("bind-1", 2),
        method: "POST",
        url: "/api/v1/bindings/bind-1/restore",
        ifMatch: "2",
        body: {},
        check: (r) => expect(r).toEqual({ id: "bind-1", revision: 3 }),
      },
      {
        label: "updateBot 只改启用（不带 name）",
        response: { bot: { id: "bot-1", enabled: true } },
        run: (c) => c.updateBot("bot-1", { enabled: true }, 5),
        method: "PATCH",
        url: "/api/v1/bots/bot-1",
        ifMatch: "5",
        body: { enabled: true },
        check: (r) => expect(r).toEqual({ id: "bot-1", enabled: true }),
      },
      {
        label: "updateBot 改名",
        response: { bot: { id: "bot-1", name: "新名字" } },
        run: (c) => c.updateBot("bot-1", { name: "新名字" }, 5),
        method: "PATCH",
        url: "/api/v1/bots/bot-1",
        ifMatch: "5",
        body: { name: "新名字" },
        check: (r) => expect(r).toEqual({ id: "bot-1", name: "新名字" }),
      },
      {
        label: "archiveBot",
        response: { bot: { id: "bot-1", archived_at: 1700000000 } },
        run: (c) => c.archiveBot("bot-1", 5),
        method: "DELETE",
        url: "/api/v1/bots/bot-1",
        ifMatch: "5",
        check: (r) => expect(r).toEqual({ id: "bot-1", archived_at: 1700000000 }),
      },
      {
        label: "restoreBot",
        response: { bot: { id: "bot-1", archived_at: null } },
        run: (c) => c.restoreBot("bot-1", 6),
        method: "POST",
        url: "/api/v1/bots/bot-1/restore",
        ifMatch: "6",
        body: {},
        check: (r) => expect(r).toEqual({ id: "bot-1", archived_at: null }),
      },
      {
        label: "updateMaterial",
        response: { material: { id: "mat-1", name: "设计稿" } },
        run: (c) => c.updateMaterial("mat-1", { name: "设计稿", source_ref: "docs/design.md" }),
        method: "PATCH",
        url: "/api/v1/materials/mat-1",
        body: { name: "设计稿", source_ref: "docs/design.md" },
        check: (r) => expect(r).toEqual({ id: "mat-1", name: "设计稿" }),
      },
      {
        label: "archiveMaterial",
        response: { material: { id: "mat-1", archived_at: 1700000000 } },
        run: (c) => c.archiveMaterial("mat-1"),
        method: "DELETE",
        url: "/api/v1/materials/mat-1",
        check: (r) => expect(r).toEqual({ id: "mat-1", archived_at: 1700000000 }),
      },
      {
        label: "restoreMaterial",
        response: { material: { id: "mat-1", archived_at: null } },
        run: (c) => c.restoreMaterial("mat-1"),
        method: "POST",
        url: "/api/v1/materials/mat-1/restore",
        body: {},
        check: (r) => expect(r).toEqual({ id: "mat-1", archived_at: null }),
      },
      {
        label: "archiveTask",
        response: { task: { id: "task-1", state: "archived" } },
        run: (c) => c.archiveTask("task-1", 3),
        method: "POST",
        url: "/api/v1/tasks/task-1/archive",
        ifMatch: "3",
        body: {},
        check: (r) => expect(r).toEqual({ id: "task-1", state: "archived" }),
      },
      {
        label: "restoreTask",
        response: { task: { id: "task-1", state: "draft" } },
        run: (c) => c.restoreTask("task-1", 4),
        method: "POST",
        url: "/api/v1/tasks/task-1/restore",
        ifMatch: "4",
        body: {},
        check: (r) => expect(r).toEqual({ id: "task-1", state: "draft" }),
      },
      {
        label: "retireAssignment",
        response: { retired: true, assignment_id: "asg-1" },
        run: (c) => c.retireAssignment("asg-1", 2),
        method: "DELETE",
        url: "/api/v1/assignments/asg-1",
        ifMatch: "2",
        check: (r) => expect(r).toEqual({ retired: true, assignment_id: "asg-1" }),
      },
    ];

    for (const item of cases) {
      const { client, calls } = clientWith([item.response]);
      const result = await item.run(client);
      expect(calls, item.label).toHaveLength(1);
      const call = calls[0];
      if (!call) throw new Error(`没有发出请求：${item.label}`);
      expect(call.url, item.label).toBe(item.url);
      expect(call.init.method, item.label).toBe(item.method);
      expect(call.init.headers["X-LuWu-CSRF"], item.label).toBe("csrf-1");
      expect(call.init.headers["Idempotency-Key"], item.label).toMatch(/^web-/);
      expect(call.init.headers["If-Match"], item.label).toBe(item.ifMatch);
      if (item.body === undefined) {
        expect(call.init.body, item.label).toBeUndefined();
      } else {
        expect(JSON.parse(String(call.init.body)), item.label).toEqual(item.body);
      }
      item.check?.(result);
    }
  });
});
