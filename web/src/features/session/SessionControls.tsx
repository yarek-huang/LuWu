// 本端的会话操作：独立退出、为另一端签发一次性配对凭据，以及管理可选的管理员
// 登录口令（设置 / 修改 / 清除）。
//
// 两条硬规矩：
//   * 退出只注销本端会话（另一端的会话照常可用）；
//   * 配对凭据只在点击后由服务端现签一次，只显示在页面上让人复制——不生成
//     链接、不写进地址栏、不进 localStorage，服务端也只存摘要。
//
// 口令只在表单里停留到提交成功为止：成功后立即清空输入框，页面与存储都不留。

import { useCallback, useEffect, useState } from "react";

import type { LuWuClient, PairingCredential } from "../../api/client";

type PairingState =
  | { name: "idle" }
  | { name: "issuing" }
  | { name: "issued"; credential: PairingCredential }
  | { name: "failed"; message: string };

const MIN_PASSWORD_LENGTH = 10;

function errorMessageOf(err: unknown, fallback: string): string {
  const failure = err as { error?: { message?: string } };
  return failure.error?.message ?? fallback;
}

export function SessionControls(props: {
  client: LuWuClient;
  onLogout: () => void;
  readOnly?: boolean;
  passwordEnabled?: boolean;
  onPasswordChanged?: (enabled: boolean) => void;
}): JSX.Element {
  const { client, onLogout } = props;
  const readOnly = props.readOnly ?? false;
  const [pairing, setPairing] = useState<PairingState>({ name: "idle" });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // 口令面板：以外部传入的 passwordEnabled 为初值，父组件更新或本组件自己
  // 操作成功后都会同步，保证按钮文案与面板内容一致。
  const [enabled, setEnabled] = useState(props.passwordEnabled ?? false);
  useEffect(() => {
    setEnabled(props.passwordEnabled ?? false);
  }, [props.passwordEnabled]);

  const [panelOpen, setPanelOpen] = useState(false);
  const [currentPassword, setCurrentPassword] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [confirmPassword, setConfirmPassword] = useState("");
  const [passwordBusy, setPasswordBusy] = useState(false);
  const [passwordError, setPasswordError] = useState<string | null>(null);
  const [passwordNotice, setPasswordNotice] = useState<string | null>(null);

  const resetPasswordFields = useCallback(() => {
    setCurrentPassword("");
    setNewPassword("");
    setConfirmPassword("");
  }, []);

  const logout = useCallback(async () => {
    setBusy(true);
    setError(null);
    try {
      await client.logout();
      // 凭据只属于这一次页面会话：退出时一并从界面上抹掉。
      setPairing({ name: "idle" });
      setPanelOpen(false);
      resetPasswordFields();
      setPasswordError(null);
      setPasswordNotice(null);
      onLogout();
    } catch (err) {
      setError(errorMessageOf(err, "注销失败"));
    } finally {
      setBusy(false);
    }
  }, [client, onLogout, resetPasswordFields]);

  const issue = useCallback(async () => {
    setPairing({ name: "issuing" });
    setError(null);
    try {
      const credential = await client.issuePairingCredential();
      setPairing({ name: "issued", credential });
    } catch (err) {
      setPairing({ name: "failed", message: errorMessageOf(err, "签发配对凭据失败") });
    }
  }, [client]);

  const validateNewPassword = useCallback((): string | null => {
    if (newPassword.length < MIN_PASSWORD_LENGTH) {
      return `新口令至少需要 ${MIN_PASSWORD_LENGTH} 个字符`;
    }
    if (newPassword !== confirmPassword) {
      return "两次输入的口令不一致";
    }
    return null;
  }, [confirmPassword, newPassword]);

  // 首次设置口令：只传新口令；不带当前口令。
  const savePassword = useCallback(async () => {
    const invalid = validateNewPassword();
    if (invalid) {
      setPasswordError(invalid);
      return;
    }
    setPasswordBusy(true);
    setPasswordError(null);
    setPasswordNotice(null);
    try {
      await client.setPassword(newPassword);
      resetPasswordFields();
      setPanelOpen(false);
      setEnabled(true);
      setPasswordNotice("已启用登录口令");
      props.onPasswordChanged?.(true);
    } catch (err) {
      setPasswordError(errorMessageOf(err, "保存口令失败"));
    } finally {
      setPasswordBusy(false);
    }
  }, [client, newPassword, props, resetPasswordFields, validateNewPassword]);

  // 修改已有口令：当前口令 + 新口令一起交给服务端核对。
  const updatePassword = useCallback(async () => {
    const invalid = validateNewPassword();
    if (invalid) {
      setPasswordError(invalid);
      return;
    }
    if (currentPassword === "") {
      setPasswordError("请输入当前口令");
      return;
    }
    setPasswordBusy(true);
    setPasswordError(null);
    setPasswordNotice(null);
    try {
      await client.setPassword(newPassword, currentPassword);
      resetPasswordFields();
      setPanelOpen(false);
      setEnabled(true);
      setPasswordNotice("已更新登录口令");
      props.onPasswordChanged?.(true);
    } catch (err) {
      setPasswordError(errorMessageOf(err, "更新口令失败"));
    } finally {
      setPasswordBusy(false);
    }
  }, [client, currentPassword, newPassword, props, resetPasswordFields, validateNewPassword]);

  // 清除口令：退回纯一次性凭据登录。
  const clearPassword = useCallback(async () => {
    if (currentPassword === "") {
      setPasswordError("请输入当前口令");
      return;
    }
    setPasswordBusy(true);
    setPasswordError(null);
    setPasswordNotice(null);
    try {
      await client.clearPassword(currentPassword);
      resetPasswordFields();
      setPanelOpen(false);
      setEnabled(false);
      setPasswordNotice("已清除登录口令");
      props.onPasswordChanged?.(false);
    } catch (err) {
      setPasswordError(errorMessageOf(err, "清除口令失败"));
    } finally {
      setPasswordBusy(false);
    }
  }, [client, currentPassword, props, resetPasswordFields]);

  const inputStyle = {
    width: "100%",
    padding: "7px 10px",
    border: "1px solid var(--rule-strong)",
    background: "var(--paper-raised)",
  } as const;

  return (
    <section className="session-controls" aria-label="本端会话">
      <div style={{ display: "flex", gap: 10, alignItems: "center", flexWrap: "wrap" }}>
        <button type="button" className="button" onClick={() => void issue()} disabled={pairing.name === "issuing"}>
          生成配对凭据
        </button>
        {!readOnly && (
          <button
            type="button"
            className="button"
            aria-expanded={panelOpen}
            onClick={() => {
              setPanelOpen((open) => !open);
              setPasswordError(null);
            }}
          >
            {enabled ? "管理口令（已启用）" : "设置登录口令"}
          </button>
        )}
        <button type="button" className="button" onClick={() => void logout()} disabled={busy}>
          退出本端
        </button>
      </div>

      {passwordNotice && (
        <p role="status" style={{ marginTop: 10, color: "var(--ink-soft)" }}>
          {passwordNotice}
        </p>
      )}

      {!readOnly && panelOpen && (
        <div
          aria-label={enabled ? "管理登录口令" : "设置登录口令"}
          role="group"
          style={{
            marginTop: 12,
            padding: 14,
            maxWidth: 520,
            border: "1px solid var(--rule-strong)",
            background: "var(--paper-raised)",
          }}
        >
          {enabled ? (
            <>
              <label className="label" htmlFor="password-current">
                当前口令
              </label>
              <input
                id="password-current"
                type="password"
                autoComplete="current-password"
                value={currentPassword}
                onChange={(ev) => setCurrentPassword(ev.target.value)}
                style={{ ...inputStyle, marginTop: 6 }}
              />

              <label className="label" htmlFor="password-new" style={{ display: "block", marginTop: 12 }}>
                新口令
              </label>
              <input
                id="password-new"
                type="password"
                autoComplete="new-password"
                placeholder={`至少 ${MIN_PASSWORD_LENGTH} 个字符`}
                value={newPassword}
                onChange={(ev) => setNewPassword(ev.target.value)}
                style={{ ...inputStyle, marginTop: 6 }}
              />

              <label className="label" htmlFor="password-confirm" style={{ display: "block", marginTop: 12 }}>
                确认新口令
              </label>
              <input
                id="password-confirm"
                type="password"
                autoComplete="new-password"
                value={confirmPassword}
                onChange={(ev) => setConfirmPassword(ev.target.value)}
                style={{ ...inputStyle, marginTop: 6 }}
              />

              <div style={{ display: "flex", gap: 10, flexWrap: "wrap", marginTop: 14 }}>
                <button type="button" className="button button--primary" onClick={() => void updatePassword()} disabled={passwordBusy}>
                  更新口令
                </button>
                <button type="button" className="button" onClick={() => void clearPassword()} disabled={passwordBusy}>
                  清除口令（退回纯凭据登录）
                </button>
                <button
                  type="button"
                  className="button"
                  onClick={() => {
                    resetPasswordFields();
                    setPasswordError(null);
                    setPanelOpen(false);
                  }}
                  disabled={passwordBusy}
                >
                  取消
                </button>
              </div>
            </>
          ) : (
            <>
              <label className="label" htmlFor="password-new">
                新口令
              </label>
              <input
                id="password-new"
                type="password"
                autoComplete="new-password"
                placeholder={`至少 ${MIN_PASSWORD_LENGTH} 个字符`}
                value={newPassword}
                onChange={(ev) => setNewPassword(ev.target.value)}
                style={{ ...inputStyle, marginTop: 6 }}
              />

              <label className="label" htmlFor="password-confirm" style={{ display: "block", marginTop: 12 }}>
                确认新口令
              </label>
              <input
                id="password-confirm"
                type="password"
                autoComplete="new-password"
                value={confirmPassword}
                onChange={(ev) => setConfirmPassword(ev.target.value)}
                style={{ ...inputStyle, marginTop: 6 }}
              />

              <div style={{ display: "flex", gap: 10, flexWrap: "wrap", marginTop: 14 }}>
                <button type="button" className="button button--primary" onClick={() => void savePassword()} disabled={passwordBusy}>
                  保存口令
                </button>
                <button
                  type="button"
                  className="button"
                  onClick={() => {
                    resetPasswordFields();
                    setPasswordError(null);
                    setPanelOpen(false);
                  }}
                  disabled={passwordBusy}
                >
                  取消
                </button>
              </div>
            </>
          )}

          {passwordError && (
            <p role="alert" style={{ color: "var(--brick)", marginTop: 10 }}>
              {passwordError}
            </p>
          )}
        </div>
      )}

      {pairing.name === "issued" && (
        <div style={{ marginTop: 12 }}>
          <p className="masthead__hint" style={{ margin: 0 }}>
            把下面这串凭据交给你要接入的另一端（粘贴到它的引导框里）。它只能用一次，
            {new Date(pairing.credential.expires_at).toLocaleTimeString("zh-CN")} 失效；退出本端会让它立即作废。
          </p>
          <input
            className="mono"
            aria-label="一次性配对凭据"
            readOnly
            value={pairing.credential.credential}
            style={{
              marginTop: 6,
              width: "100%",
              padding: "7px 10px",
              border: "1px solid var(--rule-strong)",
              background: "var(--paper-raised)",
            }}
          />
          <p className="masthead__hint" style={{ marginTop: 6 }}>
            只显示这一次：服务端不保存明文，也不要把它放进链接或聊天记录里。
          </p>
        </div>
      )}

      {pairing.name === "failed" && (
        <p role="alert" style={{ color: "var(--brick)", marginTop: 10 }}>
          {pairing.message}
        </p>
      )}

      {error && (
        <p role="alert" style={{ color: "var(--brick)", marginTop: 10 }}>
          {error}
        </p>
      )}
    </section>
  );
}
