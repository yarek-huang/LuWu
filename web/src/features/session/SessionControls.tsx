// 本端的会话操作：独立退出、为另一端签发一次性配对凭据，以及管理可选的管理员
// 登录口令（设置 / 修改 / 清除）。
//
// 两条硬规矩：
//   * 退出只注销本端会话（另一端的会话照常可用）；
//   * 配对凭据只在点击后由服务端现签一次，只显示在页面上让人复制——不生成
//     链接、不写进地址栏、不进 localStorage，服务端也只存摘要。
//
// 口令只在表单里停留到提交成功为止：成功后立即清空输入框，页面与存储都不留。
// 口令表单与凭据展示都走 ModalDialog：不再用内联面板把顶栏撑变形；关闭凭据模态框
// 或退出本端都会立即丢弃内存里的明文凭据。

import { useCallback, useEffect, useState } from "react";

import type { LuWuClient, PairingCredential } from "../../api/client";
import { Alert, Field, InfoTip, ModalDialog, TextInput, type InfoContent } from "../ui/controls";
import { IconCopy, IconKey, IconLock, IconSignOut } from "../ui/icons";

type PairingState =
  | { name: "idle" }
  | { name: "issuing" }
  | { name: "issued"; credential: PairingCredential }
  | { name: "failed"; message: string };

const MIN_PASSWORD_LENGTH = 10;

const CURRENT_PASSWORD_INFO: InfoContent = {
  summary: "本端当前正在使用的管理员口令；修改或清除口令前先由服务端核对它来确认身份。",
  constraints: ["只随本次请求正文提交，不写入页面存储。"],
};

const NEW_PASSWORD_INFO: InfoContent = {
  summary: "设置为本端管理员登录的新口令；保存成功后输入框立即清空。",
  constraints: ["至少 10 个字符", "仅在提交前停留于当前表单，不写入 localStorage"],
};

const CONFIRM_PASSWORD_INFO: InfoContent = {
  summary: "再输入一次新口令，必须与上方输入完全一致，避免输错后无法登录。",
};

const PAIRING_CREDENTIAL_INFO: InfoContent = {
  summary:
    "签发给另一端换取会话的一次性配对凭据：单次兑换即作废，超时自动失效；退出签发端会立即联动废止未使用的配对凭据。",
  constraints: ["服务端只存摘要、不保存明文，关闭本弹窗后无法再次查看。"],
};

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
  const [copied, setCopied] = useState(false);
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

  // 关闭凭据模态框即销毁内存里的明文凭据：不留在状态里等待下次打开。
  const closePairing = useCallback(() => {
    setPairing({ name: "idle" });
    setCopied(false);
  }, []);

  const closePasswordPanel = useCallback(() => {
    resetPasswordFields();
    setPasswordError(null);
    setPanelOpen(false);
  }, [resetPasswordFields]);

  const togglePasswordPanel = useCallback(() => {
    setPanelOpen((open) => {
      if (open) {
        resetPasswordFields();
        setPasswordError(null);
        return false;
      }
      // 同一时刻只留一个模态层：打开口令表单就丢掉已签发的凭据明文。
      setPairing({ name: "idle" });
      setCopied(false);
      setPasswordError(null);
      return true;
    });
  }, [resetPasswordFields]);

  const logout = useCallback(async () => {
    setBusy(true);
    setError(null);
    try {
      await client.logout();
      // 凭据只属于这一次页面会话：退出时一并从界面上抹掉。
      setPairing({ name: "idle" });
      setCopied(false);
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
    // 再次签发前先收起旧的凭据，也收起可能打开着的口令表单。
    setCopied(false);
    closePasswordPanel();
    setPairing({ name: "issuing" });
    setError(null);
    try {
      const credential = await client.issuePairingCredential();
      setPairing({ name: "issued", credential });
    } catch (err) {
      setPairing({ name: "failed", message: errorMessageOf(err, "签发配对凭据失败") });
    }
  }, [client, closePasswordPanel]);

  const copyCredential = useCallback(async () => {
    if (pairing.name !== "issued") return;
    const clipboard = typeof navigator !== "undefined" ? navigator.clipboard : undefined;
    if (!clipboard || typeof clipboard.writeText !== "function") {
      setCopied(false);
      return;
    }
    try {
      await clipboard.writeText(pairing.credential.credential);
      setCopied(true);
    } catch {
      setCopied(false);
    }
  }, [pairing]);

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

  const passwordFooter = enabled ? (
    <>
      <button
        type="button"
        className="button button--quiet"
        onClick={closePasswordPanel}
        disabled={passwordBusy}
      >
        取消
      </button>
      <button
        type="button"
        className="button button--danger"
        onClick={() => void clearPassword()}
        disabled={passwordBusy}
      >
        清除口令（退回纯凭据登录）
      </button>
      <button
        type="button"
        className="button button--primary"
        onClick={() => void updatePassword()}
        disabled={passwordBusy}
      >
        更新口令
      </button>
    </>
  ) : (
    <>
      <button
        type="button"
        className="button button--quiet"
        onClick={closePasswordPanel}
        disabled={passwordBusy}
      >
        取消
      </button>
      <button
        type="button"
        className="button button--primary"
        onClick={() => void savePassword()}
        disabled={passwordBusy}
      >
        保存口令
      </button>
    </>
  );

  // 口令表单脏态（#72 P1-04）：任一输入框有内容即 dirty；提交成功或显式放弃都会清空输入。
  const passwordDirty = currentPassword !== "" || newPassword !== "" || confirmPassword !== "";

  return (
    <section className="session-controls" aria-label="本端会话">
      <div className="session-controls__actions">
        <button
          type="button"
          className="button button--sm"
          aria-label="生成配对凭据"
          aria-haspopup="dialog"
          title="生成配对凭据"
          onClick={() => void issue()}
          disabled={pairing.name === "issuing"}
        >
          <IconKey size={14} />
          <span className="session-controls__label" aria-hidden="true">
            生成配对凭据
          </span>
        </button>
        {!readOnly && (
          <button
            type="button"
            className="button button--sm"
            aria-label={enabled ? "管理口令（已启用）" : "设置登录口令"}
            aria-haspopup="dialog"
            aria-expanded={panelOpen}
            title={enabled ? "管理口令（已启用）" : "设置登录口令"}
            onClick={togglePasswordPanel}
          >
            <IconLock size={14} />
            <span className="session-controls__label" aria-hidden="true">
              {enabled ? "管理口令（已启用）" : "设置登录口令"}
            </span>
          </button>
        )}
        <button
          type="button"
          className="button button--sm button--quiet"
          aria-label="退出本端"
          title="退出本端"
          onClick={() => void logout()}
          disabled={busy}
        >
          <IconSignOut size={14} />
          <span className="session-controls__label" aria-hidden="true">
            退出本端
          </span>
        </button>
      </div>

      {passwordNotice && (
        <p role="status" className="session-notice">
          {passwordNotice}
        </p>
      )}

      {pairing.name === "issuing" && (
        <p className="session-notice" aria-live="polite">
          正在签发一次性配对凭据……
        </p>
      )}

      {pairing.name === "failed" && <Alert message={pairing.message} />}

      {error && <Alert message={error} />}

      <ModalDialog
        open={!readOnly && panelOpen}
        title={enabled ? "管理登录口令" : "设置登录口令"}
        subtitle="口令只在本机表单里停留到提交成功为止，不写入页面存储。"
        onClose={closePasswordPanel}
        dirty={passwordDirty}
        footer={passwordFooter}
      >
        {enabled ? (
          <>
            <Field label="当前口令" info={CURRENT_PASSWORD_INFO}>
              <TextInput
                id="password-current"
                type="password"
                autoComplete="current-password"
                value={currentPassword}
                onChange={(ev) => setCurrentPassword(ev.target.value)}
              />
            </Field>
            <Field label="新口令" info={NEW_PASSWORD_INFO}>
              <TextInput
                id="password-new"
                type="password"
                autoComplete="new-password"
                placeholder={`至少 ${MIN_PASSWORD_LENGTH} 个字符`}
                value={newPassword}
                onChange={(ev) => setNewPassword(ev.target.value)}
              />
            </Field>
            <Field label="确认新口令" info={CONFIRM_PASSWORD_INFO}>
              <TextInput
                id="password-confirm"
                type="password"
                autoComplete="new-password"
                value={confirmPassword}
                onChange={(ev) => setConfirmPassword(ev.target.value)}
              />
            </Field>
          </>
        ) : (
          <>
            <Field label="新口令" info={NEW_PASSWORD_INFO}>
              <TextInput
                id="password-new"
                type="password"
                autoComplete="new-password"
                placeholder={`至少 ${MIN_PASSWORD_LENGTH} 个字符`}
                value={newPassword}
                onChange={(ev) => setNewPassword(ev.target.value)}
              />
            </Field>
            <Field label="确认新口令" info={CONFIRM_PASSWORD_INFO}>
              <TextInput
                id="password-confirm"
                type="password"
                autoComplete="new-password"
                value={confirmPassword}
                onChange={(ev) => setConfirmPassword(ev.target.value)}
              />
            </Field>
          </>
        )}
        {passwordError && <Alert message={passwordError} />}
      </ModalDialog>

      <ModalDialog
        open={pairing.name === "issued"}
        title="配对凭据已签发"
        subtitle="只显示这一次：服务端不保存明文，也不要把它放进链接或聊天记录里。"
        onClose={closePairing}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={() => void copyCredential()}
            >
              <IconCopy size={14} />
              复制凭据
            </button>
            <button type="button" className="button button--primary" onClick={closePairing}>
              我已保存，关闭
            </button>
          </>
        }
      >
        {pairing.name === "issued" && (
          <>
            <p className="modal__hint">
              把下面这串凭据交给你要接入的另一端（粘贴到它的引导框里）。它只能用一次，
              {new Date(pairing.credential.expires_at).toLocaleTimeString("zh-CN")} 失效；退出本端会让它立即作废。
            </p>
            <div className="field">
              <div className="field__head">
                <span className="field__label">一次性配对凭据</span>
                <InfoTip label="一次性配对凭据" info={PAIRING_CREDENTIAL_INFO} />
              </div>
              <input
                className="input input--block mono"
                aria-label="一次性配对凭据"
                readOnly
                value={pairing.credential.credential}
                onFocus={(ev) => ev.currentTarget.select()}
              />
            </div>
            {copied && <p className="modal__hint">已复制到剪贴板。</p>}
          </>
        )}
      </ModalDialog>
    </section>
  );
}
