// 统一凭据选择器（#78）：手敲凭据引用 + 受管 SSH 钥匙 / HTTPS 令牌快捷选择。
//
// 边界：
//   * 界面只收发凭据「引用名」——私钥与令牌正文从不读取、从不回显、从不进请求体；
//   * 旧测试替身（或老服务）没实现 getManagedCredentials 时，静默退化成普通
//     Field + TextInput，既有的 getByLabelText 与请求体保持 100% 不变；
//   * 新建 SSH 钥匙与保存 HTTPS 令牌都走 ModalDialog，脏表单先确认再放弃；
//   * 选中的钥匙把公钥、指纹与授权方式摆在眼前，复制由 CopyButton 完成。

import { useCallback, useEffect, useState, type CSSProperties } from "react";

import type {
  LuWuClient,
  ManagedCredentialsView,
  ManagedSSHKeyView,
  ManagedTokenView,
} from "../../api/client";
import {
  Alert,
  CopyButton,
  describeError,
  Field,
  ModalDialog,
  TextInput,
  useAction,
  type InfoContent,
} from "../ui/controls";
import { IconKey, IconLock, IconPlus } from "../ui/icons";

export type CredentialPickerMode = "ssh" | "token" | "auto";

export type CredentialPickerProps = {
  client: LuWuClient;
  value: string;
  onChange: (next: string) => void;
  /** ssh = 节点接入或 SSH 仓库；token = HTTPS/HTTP 仓库；auto = 同时展示或按 remoteKind 提示（含留空/公开选项） */
  mode: CredentialPickerMode;
  /** 字段标签；默认「凭据引用」。 */
  label?: string;
  /** 传给底层 TextInput 的 aria-label；不传时沿用 label（节点页传「凭据引用」）。 */
  inputAriaLabel?: string;
  hint?: string;
  info?: InfoContent;
  placeholder?: string;
  /** 仓库分发时公开 HTTPS / 离线来源允许留空：给一个「留空（公开/离线）」快捷芯片。 */
  allowEmpty?: boolean;
  disabled?: boolean;
  /** 节点场景显示「复制节点免密授权命令」，Git 仓库场景突出「复制公钥（贴入 Deploy Keys）」。 */
  usageTarget?: "node" | "git";
};

const DEFAULT_LABEL = "凭据引用";
const DEFAULT_KEY_NAME = "luwu-default";
const AGENT_REF = "agent";
/** 托管钥匙 / 令牌引用名就是目录里的文件名：不允许路径分隔符，最长 64 字符。 */
const KEY_NAME_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;

const DEFAULT_PLACEHOLDERS: Record<CredentialPickerMode, string> = {
  ssh: "例如：agent 或 deploy_key",
  token: "例如：github_ro",
  auto: "SSH：agent 或 deploy_key；HTTPS：github_ro；公开来源留空",
};

const STACK: CSSProperties = { display: "flex", flexDirection: "column", gap: 8 };
const FORM_STACK: CSSProperties = { display: "flex", flexDirection: "column", gap: 12 };
const ACTION_ROW: CSSProperties = { display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" };
const VALUE_BLOCK: CSSProperties = { display: "flex", flexDirection: "column", gap: 4 };
const MONO_WRAP: CSSProperties = {
  margin: 0,
  fontFamily: "var(--mono)",
  fontSize: 12,
  lineHeight: 1.5,
  overflowWrap: "anywhere",
  wordBreak: "break-all",
};
const KEY_CARD: CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 10,
  padding: "12px 14px",
  border: "1px solid var(--border-subtle)",
  borderRadius: 6,
  background: "var(--surface-card)",
};

const KEY_NAME_INFO: InfoContent = {
  summary:
    "钥匙名称就是凭据引用名：生成后在托管目录里对应 keys/<名称>，节点与仓库的凭据引用填这个名字即可。",
  constraints: [
    "只能包含字母、数字、点、下划线和连字符，以字母或数字开头，最长 64 个字符",
    "agent 是内建的 SSH Agent 引用，不能用作钥匙名称",
    "私钥留在中央服务托管目录，界面只显示公钥与指纹",
  ],
  examples: [{ label: "Git 仓库只读公钥", value: "github-deploy" }],
};

const TOKEN_NAME_INFO: InfoContent = {
  summary:
    "令牌引用名对应托管目录里的 tokens/<名称>；分发私有 HTTPS 仓库时凭据引用填这个名字。",
  constraints: [
    "只能包含字母、数字、点、下划线和连字符，以字母或数字开头，最长 64 个字符",
    "只读令牌只写一次，保存后界面只显示引用名，无法再次读取正文",
  ],
  examples: [{ label: "GitHub 只读令牌", value: "github_ro" }],
};

const TOKEN_USER_INFO: InfoContent = {
  summary: "访问令牌对应的用户名。GitHub 的 fine-grained / classic 只读令牌填 x-access-token；GitLab 填 oauth2 或你的用户名。",
  examples: [{ label: "GitHub", value: "x-access-token" }],
};

const TOKEN_SECRET_INFO: InfoContent =
  "只写不回显：令牌正文只随这一次请求发给中央服务并写入 0600 的托管文件，界面与后续响应都不会再显示它。";

/** normalizeCredentials 兜底：服务端缺 keys / tokens 时按空数组处理。 */
function normalizeCredentials(
  raw: Partial<ManagedCredentialsView> | null | undefined,
): ManagedCredentialsView {
  return {
    enabled: raw?.enabled === true,
    keys: Array.isArray(raw?.keys) ? raw.keys : [],
    tokens: Array.isArray(raw?.tokens) ? raw.tokens : [],
  };
}

/** hasManagedCredentials 判断客户端（或旧测试替身）是否实现了受管凭据读接口。 */
function hasManagedCredentials(client: LuWuClient): boolean {
  return typeof (client as unknown as Record<string, unknown>).getManagedCredentials === "function";
}

/** keyLabel 把钥匙名显示成人话：luwu-default 标明是默认钥匙，其余原样。 */
function keyLabel(name: string): string {
  return name === DEFAULT_KEY_NAME ? `${name}（默认钥匙）` : name;
}

/** tokenLabel 把令牌引用显示成 name (username)，绝不带令牌正文。 */
function tokenLabel(token: ManagedTokenView): string {
  return token.username ? `${token.name} (${token.username})` : token.name;
}

/** validateKeyName 校验钥匙 / 引用名；合法时返回 null。 */
function validateKeyName(trimmed: string, existingNames: string[]): string | null {
  if (trimmed === "") return null;
  if (!KEY_NAME_PATTERN.test(trimmed)) {
    return "名称只能包含字母、数字、点、下划线和连字符，以字母或数字开头，最长 64 个字符。";
  }
  if (trimmed.toLowerCase() === AGENT_REF) {
    return "agent 是内建的 SSH Agent 引用，不能用作钥匙名称。";
  }
  if (existingNames.some((name) => name.toLowerCase() === trimmed.toLowerCase())) {
    return "托管目录里已有同名条目，请换一个名字。";
  }
  return null;
}

export function CredentialPicker(props: CredentialPickerProps): JSX.Element {
  const {
    client,
    value,
    onChange,
    mode,
    label = DEFAULT_LABEL,
    inputAriaLabel,
    hint,
    info,
    placeholder,
    allowEmpty = false,
    disabled = false,
    usageTarget,
  } = props;
  const ariaLabel = inputAriaLabel ?? label;
  const effectivePlaceholder = placeholder ?? DEFAULT_PLACEHOLDERS[mode];
  const supported = hasManagedCredentials(client);

  const [creds, setCreds] = useState<ManagedCredentialsView | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [sshDialogOpen, setSshDialogOpen] = useState(false);
  const [tokenDialogOpen, setTokenDialogOpen] = useState(false);

  useEffect(() => {
    if (!supported) return;
    let alive = true;
    void (async () => {
      try {
        const raw = await client.getManagedCredentials();
        if (!alive) return;
        setCreds(normalizeCredentials(raw));
        setLoadError(null);
      } catch (err) {
        if (!alive) return;
        setLoadError(describeError(err));
      }
    })();
    return () => {
      alive = false;
    };
  }, [client, supported]);

  // reloadWith 在新建钥匙 / 保存令牌后刷新列表：重新读服务端，并把刚创建的条目并进去，
  // 这样即使服务端列表滞后或刷新失败，当前界面也能立刻看到新条目。
  const reloadWith = useCallback(
    async (merge: (next: ManagedCredentialsView) => ManagedCredentialsView) => {
      try {
        const fetched = normalizeCredentials(await client.getManagedCredentials());
        setCreds({ ...merge(fetched), enabled: true });
        setLoadError(null);
      } catch (err) {
        setLoadError(describeError(err));
        setCreds((prev) => {
          const base: ManagedCredentialsView = prev ?? { enabled: true, keys: [], tokens: [] };
          return { ...merge(base), enabled: true };
        });
      }
    },
    [client],
  );

  const handleKeyCreated = useCallback(
    async (created: ManagedSSHKeyView) => {
      await reloadWith((next) => ({
        ...next,
        keys: next.keys.some((key) => key.name === created.name) ? next.keys : [...next.keys, created],
      }));
      onChange(created.name);
    },
    [reloadWith, onChange],
  );

  const handleTokenSaved = useCallback(
    async (saved: ManagedTokenView) => {
      await reloadWith((next) => ({
        ...next,
        tokens: next.tokens.some((token) => token.name === saved.name) ? next.tokens : [...next.tokens, saved],
      }));
      onChange(saved.name);
    },
    [reloadWith, onChange],
  );

  // 旧测试替身没实现受管凭据接口：静默退化成普通输入框，不报错也不打断旧表单。
  if (!supported) {
    return (
      <Field label={label} hint={hint} info={info}>
        <TextInput
          aria-label={ariaLabel}
          mono
          placeholder={effectivePlaceholder}
          value={value}
          disabled={disabled}
          onChange={(ev) => onChange(ev.target.value)}
        />
      </Field>
    );
  }

  const showChips = creds !== null && creds.enabled === true;
  const keys = showChips && creds ? creds.keys : [];
  const tokens = showChips && creds ? creds.tokens : [];
  const showSSH = mode === "ssh" || mode === "auto";
  const showToken = mode === "token" || mode === "auto";
  const trimmedValue = value.trim();
  const selectedKey = showSSH
    ? keys.find((key) => key.name === trimmedValue && (key.public_key ?? "").trim() !== "") ?? null
    : null;
  const selectedToken = showToken ? tokens.find((token) => token.name === trimmedValue) ?? null : null;

  return (
    <div style={STACK}>
      <Field label={label} hint={hint} info={info}>
        <TextInput
          aria-label={ariaLabel}
          mono
          placeholder={effectivePlaceholder}
          value={value}
          disabled={disabled}
          onChange={(ev) => onChange(ev.target.value)}
        />
      </Field>

      {showChips && showSSH && (
        <div className="chip-row" role="group" aria-label="受管 SSH 钥匙">
          {keys.map((key) => (
            <button
              key={key.name}
              type="button"
              className="chip"
              aria-pressed={trimmedValue === key.name}
              disabled={disabled}
              onClick={() => onChange(key.name)}
            >
              {keyLabel(key.name)}
            </button>
          ))}
          {!keys.some((key) => key.name === AGENT_REF) && (
            <button
              type="button"
              className="chip"
              aria-pressed={trimmedValue === AGENT_REF}
              disabled={disabled}
              onClick={() => onChange(AGENT_REF)}
            >
              {AGENT_REF}
            </button>
          )}
          <button
            type="button"
            className="chip"
            disabled={disabled}
            onClick={() => setSshDialogOpen(true)}
          >
            <IconPlus size={12} />
            新建 SSH 钥匙
          </button>
        </div>
      )}

      {showChips && showToken && (
        <div className="chip-row" role="group" aria-label="已保存的 HTTPS 令牌">
          {tokens.map((token) => (
            <button
              key={token.name}
              type="button"
              className="chip"
              aria-pressed={trimmedValue === token.name}
              disabled={disabled}
              onClick={() => onChange(token.name)}
            >
              {tokenLabel(token)}
            </button>
          ))}
          <button
            type="button"
            className="chip"
            disabled={disabled}
            onClick={() => setTokenDialogOpen(true)}
          >
            <IconPlus size={12} />
            保存 HTTPS 令牌
          </button>
        </div>
      )}

      {showChips && allowEmpty && (
        <div className="chip-row" role="group" aria-label="公开或离线来源">
          <button
            type="button"
            className="chip"
            aria-pressed={trimmedValue === ""}
            disabled={disabled}
            onClick={() => onChange("")}
          >
            留空（公开/离线）
          </button>
        </div>
      )}

      {selectedKey && (
        <section style={KEY_CARD} aria-label="SSH 公钥与免密授权">
          <div className="field__head" style={{ marginBottom: 0 }}>
            <span className="field__label">
              <IconKey size={14} /> {keyLabel(selectedKey.name)}
            </span>
          </div>

          <div style={VALUE_BLOCK}>
            <span className="label">指纹</span>
            <code className="mono" style={MONO_WRAP}>
              {selectedKey.fingerprint}
            </code>
          </div>

          <div style={VALUE_BLOCK}>
            <span className="label">SSH 公钥</span>
            <code className="mono" style={MONO_WRAP}>
              {selectedKey.public_key}
            </code>
            <div style={ACTION_ROW}>
              <CopyButton value={selectedKey.public_key} label="复制 SSH 公钥" />
              <span className="label">复制公钥</span>
            </div>
          </div>

          {usageTarget !== "git" && selectedKey.authorized_keys_cmd.trim() !== "" && (
            <div style={VALUE_BLOCK}>
              <span className="label">在目标节点终端执行即可免密登录。</span>
              <code className="mono" style={MONO_WRAP}>
                {selectedKey.authorized_keys_cmd}
              </code>
              <div style={ACTION_ROW}>
                <CopyButton
                  value={selectedKey.authorized_keys_cmd}
                  label="复制节点免密授权命令"
                />
                <span className="label">复制节点免密授权命令</span>
              </div>
            </div>
          )}

          {usageTarget === "git" && (
            <p className="label" style={{ margin: 0 }}>
              复制此公钥添加到 GitHub / GitLab 仓库的 Deploy Keys（只读）即可拉取，无需在节点配置 Git 密钥。
            </p>
          )}
        </section>
      )}

      {selectedToken && (
        <p className="label" style={{ display: "flex", alignItems: "center", gap: 6, margin: 0 }}>
          <IconLock size={12} />
          已选保存的令牌 {selectedToken.name}（用户名 {selectedToken.username}）；令牌正文只保存在服务端，不会回显。
        </p>
      )}

      <Alert message={loadError ? `读取托管凭据失败：${loadError}` : null} />

      {sshDialogOpen && (
        <NewSSHKeyDialog
          client={client}
          existingNames={keys.map((key) => key.name)}
          onClose={() => setSshDialogOpen(false)}
          onCreated={handleKeyCreated}
        />
      )}

      {tokenDialogOpen && (
        <SaveTokenDialog
          client={client}
          existingNames={tokens.map((token) => token.name)}
          onClose={() => setTokenDialogOpen(false)}
          onSaved={handleTokenSaved}
        />
      )}
    </div>
  );
}

/** NewSSHKeyDialog 在托管目录生成一把新 SSH 钥匙；成功后自动选中并关闭（管理抽屉复用）。 */
export function NewSSHKeyDialog(props: {
  client: LuWuClient;
  existingNames: string[];
  onClose: () => void;
  onCreated: (key: ManagedSSHKeyView) => Promise<void>;
}): JSX.Element {
  const { client, existingNames, onClose, onCreated } = props;
  const [name, setName] = useState("");
  const action = useAction();
  const trimmed = name.trim();
  const fieldError = validateKeyName(trimmed, existingNames);
  const valid = trimmed !== "" && fieldError === null;

  const submit = async () => {
    if (!valid || action.busy) return;
    const ok = await action.run(async () => {
      const created = await client.createManagedSSHKey(trimmed);
      await onCreated(created);
    });
    if (ok) onClose();
  };

  return (
    <ModalDialog
      open
      title="新建 SSH 钥匙"
      subtitle="中央服务在托管目录生成一对新的 SSH 密钥；私钥留在服务端，界面只显示公钥与指纹。"
      onClose={onClose}
      dirty={name !== ""}
      footer={
        <>
          <button type="button" className="button button--quiet" onClick={onClose} disabled={action.busy}>
            取消
          </button>
          <button
            type="button"
            className="button button--primary"
            onClick={() => void submit()}
            disabled={action.busy || !valid}
          >
            生成钥匙
          </button>
        </>
      }
    >
      <form
        style={FORM_STACK}
        onSubmit={(ev) => {
          ev.preventDefault();
          void submit();
        }}
      >
        <Field label="钥匙名称" info={KEY_NAME_INFO}>
          <TextInput
            aria-label="钥匙名称"
            mono
            placeholder="例如：github-deploy"
            value={name}
            disabled={action.busy}
            onChange={(ev) => setName(ev.target.value)}
          />
        </Field>
      </form>
      <Alert message={fieldError ?? action.error} />
    </ModalDialog>
  );
}

/** SaveTokenDialog 保存一条 HTTPS 令牌引用：令牌正文只写不回显（管理抽屉复用）。 */
export function SaveTokenDialog(props: {
  client: LuWuClient;
  existingNames: string[];
  onClose: () => void;
  onSaved: (token: ManagedTokenView) => Promise<void>;
}): JSX.Element {
  const { client, existingNames, onClose, onSaved } = props;
  const [name, setName] = useState("");
  const [username, setUsername] = useState("");
  const [token, setToken] = useState("");
  const action = useAction();
  const trimmedName = name.trim();
  const trimmedUser = username.trim();
  const nameError = validateKeyName(trimmedName, existingNames);
  const usernameError = username !== "" && trimmedUser === "" ? "用户名不能只填空白。" : null;
  const valid =
    trimmedName !== "" && trimmedUser !== "" && token !== "" && nameError === null && usernameError === null;
  const dirty = name !== "" || username !== "" || token !== "";

  const submit = async () => {
    if (!valid || action.busy) return;
    const ok = await action.run(async () => {
      const saved = await client.saveManagedToken({
        name: trimmedName,
        username: trimmedUser,
        token,
      });
      // 保存成功立刻清掉内存里的令牌正文，随后再交给上层刷新并选中。
      setToken("");
      await onSaved(saved);
    });
    if (ok) onClose();
  };

  return (
    <ModalDialog
      open
      title="保存 HTTPS 令牌"
      subtitle="令牌正文只写一次：写入托管目录 tokens/ 下的 0600 文件后，界面只保留引用名与用户名。"
      onClose={onClose}
      dirty={dirty}
      footer={
        <>
          <button type="button" className="button button--quiet" onClick={onClose} disabled={action.busy}>
            取消
          </button>
          <button
            type="button"
            className="button button--primary"
            onClick={() => void submit()}
            disabled={action.busy || !valid}
          >
            保存令牌
          </button>
        </>
      }
    >
      <form
        style={FORM_STACK}
        onSubmit={(ev) => {
          ev.preventDefault();
          void submit();
        }}
      >
        <Field label="令牌引用名" info={TOKEN_NAME_INFO}>
          <TextInput
            aria-label="令牌引用名"
            mono
            placeholder="例如：github_ro"
            value={name}
            disabled={action.busy}
            onChange={(ev) => setName(ev.target.value)}
          />
        </Field>
        <Field label="令牌用户名" info={TOKEN_USER_INFO}>
          <TextInput
            aria-label="令牌用户名"
            mono
            placeholder="例如：x-access-token"
            value={username}
            disabled={action.busy}
            onChange={(ev) => setUsername(ev.target.value)}
          />
        </Field>
        <Field label="只读访问令牌" hint="只写不回显：保存后界面与响应都不再显示令牌正文。" info={TOKEN_SECRET_INFO}>
          <TextInput
            aria-label="只读访问令牌"
            type="password"
            mono
            autoComplete="new-password"
            placeholder="贴入只读访问令牌"
            value={token}
            disabled={action.busy}
            onChange={(ev) => setToken(ev.target.value)}
          />
        </Field>
      </form>
      <Alert message={nameError ?? usernameError ?? action.error} />
    </ModalDialog>
  );
}
