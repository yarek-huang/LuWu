// 凭据与 Git 主机信任管理抽屉（#83）：集中管理 SSH 钥匙、HTTPS 令牌与已信任 Git 主机。
//
// 边界：
//   * 私钥与令牌正文从不读取、从不回显；界面只收发凭据「引用名」、公钥与指纹；
//   * 删除钥匙 / 撤销令牌走二次确认，失败原因如实留在弹窗里（例如钥匙仍被托管节点引用）；
//   * Git 主机必须「扫描 → 带外核对指纹 → 显式勾选 → 信任」，界面不自动信任任何公钥；
//   * 任何变更成功后回调 onChanged，让节点页等上层刷新自己的视图。

import { useCallback, useEffect, useState, type CSSProperties } from "react";

import type {
  GitHostScanResult,
  GitKnownHostEntryView,
  GitKnownHostsView,
  LuWuClient,
  ManagedCredentialsView,
  ManagedSSHKeyView,
  ManagedTokenView,
} from "../../api/client";
import {
  Alert,
  CheckField,
  ConfirmDialog,
  CopyButton,
  Drawer,
  Facts,
  Field,
  TextInput,
  describeError,
  useAction,
} from "../ui/controls";
import { IconKey, IconLock, IconPlus, IconShieldWarning } from "../ui/icons";
import { hasClientMethod } from "../ui/provision";
import { NewSSHKeyDialog, SaveTokenDialog } from "./CredentialPicker";

export type CredentialsManagerDrawerProps = {
  client: LuWuClient;
  open: boolean;
  onClose: () => void;
  /** 任何钥匙 / 令牌 / 主机信任变更成功后通知上层刷新。 */
  onChanged?: () => void | Promise<void>;
};

const DEFAULT_KEY_NAME = "luwu-default";

const ACTION_ROW: CSSProperties = { display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" };
const MONO_WRAP: CSSProperties = {
  margin: 0,
  fontFamily: "var(--mono)",
  fontSize: 12,
  lineHeight: 1.5,
  overflowWrap: "anywhere",
  wordBreak: "break-all",
};
const FORM_STACK: CSSProperties = { display: "flex", flexDirection: "column", gap: 10 };

/** normalizeCredentials 兜底：服务端缺 keys / tokens 时按空数组处理。 */
function normalizeCredentials(raw: Partial<ManagedCredentialsView> | null | undefined): ManagedCredentialsView {
  return {
    enabled: raw?.enabled === true,
    keys: Array.isArray(raw?.keys) ? raw.keys : [],
    tokens: Array.isArray(raw?.tokens) ? raw.tokens : [],
  };
}

/** keyLabel 把钥匙名显示成人话：luwu-default 标明是默认钥匙，其余原样。 */
function keyLabel(name: string): string {
  return name === DEFAULT_KEY_NAME ? `${name}（默认钥匙）` : name;
}

/** hostPattern 给一条 known_hosts 记录一个可读的 sockaddr/pattern 摘要。 */
function hostPortLabel(host: string, port: number): string {
  return `${host}:${port}`;
}

export function CredentialsManagerDrawer(props: CredentialsManagerDrawerProps): JSX.Element | null {
  const { client, open, onClose, onChanged } = props;

  const [creds, setCreds] = useState<ManagedCredentialsView | null>(null);
  const [credsError, setCredsError] = useState<string | null>(null);
  const [hosts, setHosts] = useState<GitKnownHostsView | null>(null);
  const [hostsError, setHostsError] = useState<string | null>(null);

  const [newKeyOpen, setNewKeyOpen] = useState(false);
  const [tokenOpen, setTokenOpen] = useState(false);
  const [deletingKey, setDeletingKey] = useState<ManagedSSHKeyView | null>(null);
  const [revokingToken, setRevokingToken] = useState<ManagedTokenView | null>(null);

  const [remoteInput, setRemoteInput] = useState("");
  const [scan, setScan] = useState<GitHostScanResult | null>(null);
  const [scanVerified, setScanVerified] = useState(false);

  const keyDeleteAction = useAction();
  const tokenRevokeAction = useAction();
  const scanAction = useAction();
  const trustAction = useAction();
  const hostRemoveAction = useAction();

  const canManageCredentials = hasClientMethod(client, "getManagedCredentials");
  const canCreateKey = hasClientMethod(client, "createManagedSSHKey");
  const canSaveToken = hasClientMethod(client, "saveManagedToken");
  const canDeleteKey = hasClientMethod(client, "deleteManagedSSHKey");
  const canDeleteToken = hasClientMethod(client, "deleteManagedToken");
  const canListHosts = hasClientMethod(client, "listGitKnownHosts");
  const canScanHost = hasClientMethod(client, "scanGitKnownHost");
  const canTrustHost = hasClientMethod(client, "trustGitKnownHost");
  const canRemoveHost = hasClientMethod(client, "removeGitKnownHost");

  const loadCreds = useCallback(async () => {
    if (!canManageCredentials) {
      setCreds({ enabled: false, keys: [], tokens: [] });
      return;
    }
    try {
      setCreds(normalizeCredentials(await client.getManagedCredentials()));
      setCredsError(null);
    } catch (err) {
      setCredsError(describeError(err));
    }
  }, [client, canManageCredentials]);

  const loadHosts = useCallback(async () => {
    if (!canListHosts) {
      setHosts({ enabled: false, hosts: [] });
      return;
    }
    try {
      const raw = await client.listGitKnownHosts();
      setHosts({
        enabled: raw?.enabled === true,
        hosts: Array.isArray(raw?.hosts) ? raw.hosts : [],
      });
      setHostsError(null);
    } catch (err) {
      setHostsError(describeError(err));
    }
  }, [client, canListHosts]);

  // 打开时读取两类目录；重新打开时从服务端重新取，绝不沿用上一次的陈旧列表。
  useEffect(() => {
    if (!open) return;
    setCreds(null);
    setHosts(null);
    setScan(null);
    setScanVerified(false);
    setRemoteInput("");
    void loadCreds();
    void loadHosts();
  }, [open, loadCreds, loadHosts]);

  const notifyChanged = useCallback(async () => {
    try {
      await onChanged?.();
    } catch {
      // 上层刷新失败不影响抽屉里已经完成的操作。
    }
  }, [onChanged]);

  const afterKeyCreated = useCallback(
    async (created: ManagedSSHKeyView) => {
      await loadCreds();
      setCreds((prev) => {
        const base = prev ?? { enabled: true, keys: [], tokens: [] };
        return base.keys.some((key) => key.name === created.name)
          ? base
          : { ...base, keys: [...base.keys, created] };
      });
      await notifyChanged();
    },
    [loadCreds, notifyChanged],
  );

  const afterTokenSaved = useCallback(
    async (saved: ManagedTokenView) => {
      await loadCreds();
      setCreds((prev) => {
        const base = prev ?? { enabled: true, keys: [], tokens: [] };
        return base.tokens.some((token) => token.name === saved.name)
          ? base
          : { ...base, tokens: [...base.tokens, saved] };
      });
      await notifyChanged();
    },
    [loadCreds, notifyChanged],
  );

  const submitDeleteKey = () => {
    const target = deletingKey;
    if (!target || keyDeleteAction.busy) return;
    void keyDeleteAction.run(async () => {
      await client.deleteManagedSSHKey(target.name);
      setDeletingKey(null);
      await loadCreds();
      await notifyChanged();
    });
  };

  const submitRevokeToken = () => {
    const target = revokingToken;
    if (!target || tokenRevokeAction.busy) return;
    void tokenRevokeAction.run(async () => {
      await client.deleteManagedToken(target.name);
      setRevokingToken(null);
      await loadCreds();
      await notifyChanged();
    });
  };

  const submitScan = async () => {
    const remote = remoteInput.trim();
    if (remote === "" || scanAction.busy) return;
    await scanAction.run(async () => {
      const result = await client.scanGitKnownHost({ remote });
      setScan(result);
      setScanVerified(false);
    });
  };

  const submitTrust = async () => {
    if (!scan || !scanVerified || trustAction.busy) return;
    await trustAction.run(async () => {
      await client.trustGitKnownHost({ host: scan.host, port: scan.port, host_key: scan.host_key });
      setScan(null);
      setScanVerified(false);
      setRemoteInput("");
      await loadHosts();
      await notifyChanged();
    });
  };

  const removeHost = async (entry: GitKnownHostEntryView) => {
    if (hostRemoveAction.busy) return;
    await hostRemoveAction.run(async () => {
      await client.removeGitKnownHost({ host: entry.host, port: entry.port, algorithm: entry.algorithm });
      await loadHosts();
      await notifyChanged();
    });
  };

  const keys = creds?.keys ?? [];
  const tokens = creds?.tokens ?? [];
  const hostEntries = hosts?.hosts ?? [];

  return (
    <Drawer
      open={open}
      width="lg"
      title="SSH 钥匙与 Git 主机信任"
      subtitle="集中管理托管目录里的 SSH 钥匙、HTTPS 令牌与已信任的 Git 主机指纹；私钥与令牌正文永不回显。"
      onClose={onClose}
      footer={
        <button type="button" className="button button--quiet" onClick={onClose}>
          关闭
        </button>
      }
    >
      {/* ------------------------------------------------------ SSH 钥匙串 */}
      <section className="section" aria-label="SSH 钥匙串">
        <div className="panel__head">
          <h4 className="section__title">SSH 钥匙串</h4>
          {canCreateKey && canManageCredentials && (
            <button type="button" className="button button--sm" onClick={() => setNewKeyOpen(true)}>
              <IconPlus size={14} />
              新建 SSH 钥匙
            </button>
          )}
        </div>
        <p className="label section__note">
          私钥留在中央服务托管目录里，这里只显示公钥与指纹。节点接入或 SSH 仓库的凭据引用填钥匙名称即可；若要把公钥贴到节点或 Git 仓库，复制下面的公钥或免密授权命令。
        </p>
        <Alert message={credsError} />
        {creds === null ? (
          <p className="label loading-line">正在读取托管凭据……</p>
        ) : keys.length === 0 ? (
          <p className="label">还没有受管的 SSH 钥匙。</p>
        ) : (
          <ul className="rows" aria-label="SSH 钥匙列表">
            {keys.map((key) => (
              <li className="row row--stack" key={key.name}>
                <div>
                  <div className="row__headline">
                    <IconKey size={14} />
                    <span className="row__title">{keyLabel(key.name)}</span>
                    {key.managed && <span className="badge">托管</span>}
                  </div>
                  <Facts
                    rows={[
                      ["指纹", <span className="mono">{key.fingerprint}</span>],
                      ["SSH 公钥", <span className="mono" style={MONO_WRAP}>{key.public_key}</span>],
                      [
                        "节点免密授权命令",
                        key.authorized_keys_cmd.trim() !== "" ? (
                          <span className="mono" style={MONO_WRAP}>
                            {key.authorized_keys_cmd}
                          </span>
                        ) : (
                          "—"
                        ),
                      ],
                    ]}
                  />
                  <div style={ACTION_ROW}>
                    <CopyButton value={key.public_key} label="复制公钥" />
                    <CopyButton value={key.authorized_keys_cmd} label="复制节点免密授权命令" />
                    {canDeleteKey && (
                      <button
                        type="button"
                        className="button button--sm button--danger"
                        aria-label={`删除钥匙 ${key.name}`}
                        onClick={() => {
                          keyDeleteAction.clear();
                          setDeletingKey(key);
                        }}
                      >
                        删除钥匙
                      </button>
                    )}
                  </div>
                </div>
              </li>
            ))}
          </ul>
        )}
      </section>

      {/* ------------------------------------------------------ HTTPS 访问令牌 */}
      <section className="section" aria-label="HTTPS 访问令牌">
        <div className="panel__head">
          <h4 className="section__title">HTTPS 访问令牌</h4>
          {canSaveToken && canManageCredentials && (
            <button type="button" className="button button--sm" onClick={() => setTokenOpen(true)}>
              <IconPlus size={14} />
              保存 HTTPS 令牌
            </button>
          )}
        </div>
        <p className="label section__note">
          令牌正文只写一次、永不回显：这里只显示引用名与用户名。分发私有 HTTPS 仓库时凭据引用填令牌名称。
        </p>
        {creds === null ? (
          <p className="label loading-line">正在读取托管凭据……</p>
        ) : tokens.length === 0 ? (
          <p className="label">还没有保存的 HTTPS 令牌。</p>
        ) : (
          <ul className="rows" aria-label="HTTPS 令牌列表">
            {tokens.map((token) => (
              <li className="row" key={token.name}>
                <div>
                  <div className="row__headline">
                    <IconLock size={14} />
                    <span className="row__title">{token.name}</span>
                    <span className="label">用户名 {token.username || "—"}</span>
                    <span className="label">只写不回显</span>
                  </div>
                </div>
                {canDeleteToken && (
                  <div className="row__actions">
                    <button
                      type="button"
                      className="button button--sm button--danger"
                      aria-label={`撤销令牌 ${token.name}`}
                      onClick={() => {
                        tokenRevokeAction.clear();
                        setRevokingToken(token);
                      }}
                    >
                      撤销令牌
                    </button>
                  </div>
                )}
              </li>
            ))}
          </ul>
        )}
      </section>

      {/* ------------------------------------------------------ Git 主机信任 */}
      <section className="section" aria-label="已信任 Git 主机指纹">
        <h4 className="section__title">已信任 Git 主机指纹</h4>
        <p className="label section__note">
          这里列出 known_hosts 里已信任的 Git 主机指纹：内置官方条目随服务提供，人工确认条目来自你亲自核对过的扫描结果。指纹对不上就不要信任。
        </p>
        <Alert message={hostsError} />

        {canScanHost && (
          <form
            style={FORM_STACK}
            onSubmit={(ev) => {
              ev.preventDefault();
              void submitScan();
            }}
          >
            <Field label="Git 主机或 SSH URL" hint="填域名（如 github.com）或 SSH 地址（如 git@github.com:acme/app.git）">
              <TextInput
                aria-label="Git 主机或 SSH URL"
                mono
                placeholder="例如：github.com 或 git@github.com:acme/app.git"
                value={remoteInput}
                disabled={scanAction.busy}
                onChange={(ev) => setRemoteInput(ev.target.value)}
              />
            </Field>
            <div style={ACTION_ROW}>
              <button
                type="submit"
                className="button"
                disabled={scanAction.busy || remoteInput.trim() === ""}
              >
                <IconShieldWarning size={14} />
                扫描主机指纹
              </button>
            </div>
          </form>
        )}
        <Alert message={scanAction.error} />

        {scan && (
          <section className="section" aria-label="扫描到的 Git 主机指纹">
            <h4 className="section__title">核对主机指纹</h4>
            <p className="label section__note">
              这是扫描得到的主机公钥与指纹。请用带外渠道独立核对后再信任：界面不会自动信任这个公钥。
            </p>
            <Facts
              rows={[
                ["主机", <span className="mono">{hostPortLabel(scan.host, scan.port)}</span>],
                ["主机公钥", <span className="mono" style={MONO_WRAP}>{scan.host_key}</span>],
                ["指纹", <span className="mono" style={MONO_WRAP}>{scan.fingerprint}</span>],
              ]}
            />
            {scan.already_trusted ? (
              <p className="label" style={{ marginTop: 8 }}>
                该主机已在信任列表中，无需重复信任。
              </p>
            ) : (
              <>
                <div style={{ marginTop: 8 }}>
                  <CheckField
                    label="我已带外核对指纹"
                    checked={scanVerified}
                    disabled={trustAction.busy}
                    onChange={setScanVerified}
                  />
                </div>
                <div style={{ ...ACTION_ROW, marginTop: 8 }}>
                  <button
                    type="button"
                    className="button button--primary"
                    disabled={!scanVerified || trustAction.busy || !canTrustHost}
                    onClick={() => void submitTrust()}
                  >
                    信任该主机
                  </button>
                </div>
                <Alert message={trustAction.error} />
              </>
            )}
          </section>
        )}

        {hosts === null ? (
          <p className="label loading-line">正在读取已信任的 Git 主机……</p>
        ) : !hosts.enabled ? (
          <p className="label">当前服务未启用 Git 主机信任目录。</p>
        ) : hostEntries.length === 0 ? (
          <p className="label">还没有已信任的 Git 主机。</p>
        ) : (
          <ul className="rows" aria-label="已信任 Git 主机列表">
            {hostEntries.map((entry, index) => (
              <li className="row row--stack" key={`${entry.pattern}-${entry.algorithm}-${index}`}>
                <div>
                  <div className="row__headline">
                    <span className="row__title mono">{hostPortLabel(entry.host, entry.port)}</span>
                    {entry.builtin ? (
                      <span className="badge">内置官方</span>
                    ) : (
                      <span className="badge badge--warning">人工确认</span>
                    )}
                    <span className="label mono">{entry.algorithm}</span>
                  </div>
                  <Facts
                    rows={[
                      ["匹配模式", <span className="mono">{entry.pattern || "—"}</span>],
                      ["指纹", <span className="mono" style={MONO_WRAP}>{entry.fingerprint || "—"}</span>],
                    ]}
                  />
                </div>
                {canRemoveHost && (
                  <div className="row__actions">
                    <button
                      type="button"
                      className="button button--sm button--danger"
                      aria-label={`移除信任 ${entry.host}:${entry.port}`}
                      disabled={hostRemoveAction.busy}
                      onClick={() => void removeHost(entry)}
                    >
                      移除信任
                    </button>
                  </div>
                )}
              </li>
            ))}
          </ul>
        )}
        <Alert message={hostRemoveAction.error} />
      </section>

      {/* ------------------------------------------------------ 子弹窗 */}
      {newKeyOpen && (
        <NewSSHKeyDialog
          client={client}
          existingNames={keys.map((key) => key.name)}
          onClose={() => setNewKeyOpen(false)}
          onCreated={afterKeyCreated}
        />
      )}

      {tokenOpen && (
        <SaveTokenDialog
          client={client}
          existingNames={tokens.map((token) => token.name)}
          onClose={() => setTokenOpen(false)}
          onSaved={afterTokenSaved}
        />
      )}

      <ConfirmDialog
        open={deletingKey !== null}
        danger
        title="删除 SSH 钥匙"
        description={`删除「${deletingKey?.name ?? ""}」后，这把钥匙会从托管目录移除且无法恢复。若这把钥匙正被托管节点引用，需先为那些节点更换凭据再删除；服务端会拒绝仍被引用的删除。`}
        confirmLabel="确认删除"
        cancelLabel="先不删"
        busy={keyDeleteAction.busy}
        onCancel={() => {
          if (keyDeleteAction.busy) return;
          setDeletingKey(null);
          keyDeleteAction.clear();
        }}
        onConfirm={submitDeleteKey}
      >
        <Alert message={keyDeleteAction.error} />
      </ConfirmDialog>

      <ConfirmDialog
        open={revokingToken !== null}
        danger
        title="撤销 HTTPS 令牌"
        description={`撤销「${revokingToken?.name ?? ""}」后，托管目录里的令牌引用被移除；使用它的仓库分发会失败，直到重新保存令牌。令牌正文从未回显，也无法找回。`}
        confirmLabel="确认撤销"
        cancelLabel="先不撤销"
        busy={tokenRevokeAction.busy}
        onCancel={() => {
          if (tokenRevokeAction.busy) return;
          setRevokingToken(null);
          tokenRevokeAction.clear();
        }}
        onConfirm={submitRevokeToken}
      >
        <Alert message={tokenRevokeAction.error} />
      </ConfirmDialog>
    </Drawer>
  );
}
