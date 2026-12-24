// 应用外壳：先过一次性引导凭据换会话（沿用已有的 /session/bootstrap），
// 再在两个页面之间切换：收件箱与任务详情。

import { useCallback, useEffect, useMemo, useState } from "react";

import { LuWuClient } from "./api/client";
import { InboxPage } from "./features/inbox/InboxPage";
import { TaskDetailPage } from "./features/tasks/TaskDetailPage";

type Route = { name: "inbox" } | { name: "task"; taskId: string; sessionId?: string };

export function App(props: { client?: LuWuClient }): JSX.Element {
  const client = useMemo(() => props.client ?? new LuWuClient(), [props.client]);
  const [ready, setReady] = useState(() => props.client !== undefined);
  const [credential, setCredential] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [route, setRoute] = useState<Route>({ name: "inbox" });

  const bootstrap = useCallback(
    async (token: string) => {
      try {
        await client.bootstrap(token);
        setReady(true);
        setError(null);
      } catch (err) {
        const failure = err as { error?: { message?: string } };
        setError(failure.error?.message ?? "引导凭据无法使用");
      }
    },
    [client],
  );

  // 地址栏带 ?task=… 时直接进任务详情；带 ?session=… 时定位到对应终端。
  useEffect(() => {
    if (typeof window === "undefined") return;
    const params = new URLSearchParams(window.location.search);
    const taskId = params.get("task");
    if (taskId) {
      setRoute({ name: "task", taskId, sessionId: params.get("session") ?? undefined });
    }
  }, []);

  if (!ready) {
    return (
      <main className="shell">
        <header className="masthead">
          <h1 className="masthead__title">LuWu 值班台</h1>
          <p className="masthead__hint">
            在可信终端里取得一次性引导凭据，粘贴到下面换取本机会话。
          </p>
        </header>
        <form
          onSubmit={(ev) => {
            ev.preventDefault();
            void bootstrap(credential.trim());
          }}
          style={{ marginTop: 24, maxWidth: 520 }}
        >
          <label className="label" htmlFor="bootstrap">
            一次性引导凭据
          </label>
          <div style={{ display: "flex", gap: 10, marginTop: 6 }}>
            <input
              id="bootstrap"
              className="mono"
              value={credential}
              onChange={(ev) => setCredential(ev.target.value)}
              autoComplete="off"
              style={{
                flex: "1 1 auto",
                padding: "7px 10px",
                border: "1px solid var(--rule-strong)",
                background: "var(--paper-raised)",
              }}
            />
            <button type="submit" className="button button--primary">
              换取会话
            </button>
          </div>
          {error && (
            <p role="alert" style={{ color: "var(--brick)", marginTop: 10 }}>
              {error}
            </p>
          )}
        </form>
      </main>
    );
  }

  return (
    <main className="shell">
      <header className="masthead">
        <h1 className="masthead__title">LuWu 值班台</h1>
        <p className="masthead__hint">
          阻塞、四类状态与终端都来自本机控制服务；终端默认只读，接管输入才可写。
        </p>
      </header>

      <nav className="tabs">
        <button
          type="button"
          className="tab"
          aria-current={route.name === "inbox" ? "page" : undefined}
          onClick={() => setRoute({ name: "inbox" })}
        >
          收件箱
        </button>
        {route.name === "task" && (
          <button type="button" className="tab" aria-current="page">
            任务详情
          </button>
        )}
      </nav>

      {route.name === "inbox" ? (
        <InboxPage
          client={client}
          onLocate={(taskId, sessionId) => {
            // The task id comes from the session's binding, never from the
            // session id itself.
            setRoute({ name: "task", taskId, sessionId });
          }}
        />
      ) : (
        <TaskDetailPage client={client} taskId={route.taskId} sessionId={route.sessionId} />
      )}
    </main>
  );
}
