// 本端的会话操作：独立退出，以及显式点击为另一端签发一次性配对凭据。
//
// 两条硬规矩：
//   * 退出只注销本端会话（另一端的会话照常可用）；
//   * 配对凭据只在点击后由服务端现签一次，只显示在页面上让人复制——不生成
//     链接、不写进地址栏、不进 localStorage，服务端也只存摘要。

import { useCallback, useState } from "react";

import type { LuWuClient, PairingCredential } from "../../api/client";

type PairingState =
  | { name: "idle" }
  | { name: "issuing" }
  | { name: "issued"; credential: PairingCredential }
  | { name: "failed"; message: string };

export function SessionControls(props: {
  client: LuWuClient;
  onLogout: () => void;
}): JSX.Element {
  const { client, onLogout } = props;
  const [pairing, setPairing] = useState<PairingState>({ name: "idle" });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const logout = useCallback(async () => {
    setBusy(true);
    setError(null);
    try {
      await client.logout();
      // 凭据只属于这一次页面会话：退出时一并从界面上抹掉。
      setPairing({ name: "idle" });
      onLogout();
    } catch (err) {
      const failure = err as { error?: { message?: string } };
      setError(failure.error?.message ?? "注销失败");
    } finally {
      setBusy(false);
    }
  }, [client, onLogout]);

  const issue = useCallback(async () => {
    setPairing({ name: "issuing" });
    setError(null);
    try {
      const credential = await client.issuePairingCredential();
      setPairing({ name: "issued", credential });
    } catch (err) {
      const failure = err as { error?: { message?: string } };
      setPairing({ name: "failed", message: failure.error?.message ?? "签发配对凭据失败" });
    }
  }, [client]);

  return (
    <section className="session-controls" aria-label="本端会话">
      <div style={{ display: "flex", gap: 10, alignItems: "center", flexWrap: "wrap" }}>
        <button type="button" className="button" onClick={() => void issue()} disabled={pairing.name === "issuing"}>
          生成配对凭据
        </button>
        <button type="button" className="button" onClick={() => void logout()} disabled={busy}>
          退出本端
        </button>
      </div>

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
