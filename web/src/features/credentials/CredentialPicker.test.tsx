import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useState, type ComponentProps } from "react";
import { describe, expect, it, vi } from "vitest";

import { LuWuClient } from "../../api/client";
import type {
  ManagedCredentialsView,
  ManagedSSHKeyView,
  ManagedTokenView,
} from "../../api/client";
import { CredentialPicker } from "./CredentialPicker";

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
