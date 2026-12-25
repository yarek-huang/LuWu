// 应用外壳：先看这台浏览器是不是已经有会话（GET /session，刷新即恢复，不必
// 重新粘贴凭据）；没有才要求粘贴一次性凭据（引导凭据或另一端签发的配对凭据，
// 两者都走 /session/bootstrap 的正文）。之后在统一的导航里切换：收件箱、项目、
// 节点、任务，以及从收件箱或任务页打开的任务详情（终端与四类状态在那里）。

import { useCallback, useEffect, useMemo, useState } from "react";

import { LuWuClient } from "./api/client";
import { InboxPage } from "./features/inbox/InboxPage";
import { NodesPage } from "./features/nodes/NodesPage";
import { ProjectsPage } from "./features/projects/ProjectsPage";
import { SessionControls } from "./features/session/SessionControls";
import { TaskDetailPage } from "./features/tasks/TaskDetailPage";
import { TasksPage } from "./features/tasks/TasksPage";

type Route =
  | { name: "inbox" }
  | { name: "projects" }
  | { name: "nodes" }
  | { name: "tasks"; projectId?: string }
  | { name: "task"; taskId: string; sessionId?: string };

/** 页面处在哪个阶段：正在问服务端、未登录、已就绪。 */
type Auth = "checking" | "anonymous" | "ready";

export function App(props: { client?: LuWuClient; autoRestore?: boolean }): JSX.Element {
  const client = useMemo(() => props.client ?? new LuWuClient(), [props.client]);
  // 注入 client 的用例默认直接进入已就绪状态；autoRestore 显式打开时才去问
  // GET /session，用来验证刷新恢复这条路径。
  const autoRestore = props.autoRestore ?? props.client === undefined;
  const [auth, setAuth] = useState<Auth>(() => (props.client !== undefined && !props.autoRestore ? "ready" : "checking"));
  const [credential, setCredential] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [route, setRoute] = useState<Route>({ name: "inbox" });

  const bootstrap = useCallback(
    async (token: string) => {
      try {
        await client.bootstrap(token);
        setCredential("");
        setAuth("ready");
        setError(null);
      } catch (err) {
        const failure = err as { error?: { message?: string } };
        setError(failure.error?.message ?? "引导凭据无法使用");
      }
    },
    [client],
  );

  // 刷新恢复：Cookie 是 HttpOnly，服务端认它；页面只把 CSRF 令牌取回来。
  // 401 说明没有会话（或会话已失效），回到粘贴凭据的入口。
  useEffect(() => {
    if (!autoRestore) return;
    let cancelled = false;
    void (async () => {
      try {
        await client.session();
        if (!cancelled) setAuth("ready");
      } catch {
        if (!cancelled) setAuth("anonymous");
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [autoRestore, client]);

  // 地址栏带 ?task=… 时直接进任务详情；带 ?session=… 时定位到对应终端。
  useEffect(() => {
    if (typeof window === "undefined") return;
    const params = new URLSearchParams(window.location.search);
    const taskId = params.get("task");
    if (taskId) {
      setRoute({ name: "task", taskId, sessionId: params.get("session") ?? undefined });
    }
  }, []);

  if (auth === "checking") {
    return (
      <main className="shell">
        <header className="masthead">
          <h1 className="masthead__title">LuWu 值班台</h1>
          <p className="masthead__hint">正在确认本端会话…</p>
        </header>
      </main>
    );
  }

  if (auth !== "ready") {
    return (
      <main className="shell">
        <header className="masthead">
          <h1 className="masthead__title">LuWu 值班台</h1>
          <p className="masthead__hint">
            在可信终端里取得一次性引导凭据，或从已登录的另一端生成一次性配对凭据，
            粘贴到下面换取本机会话。凭据只能使用一次。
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
        <SessionControls
          client={client}
          onLogout={() => {
            setAuth("anonymous");
            setRoute({ name: "inbox" });
          }}
        />
      </header>

      <nav className="tabs" aria-label="主导航">
        <button
          type="button"
          className="tab"
          aria-current={route.name === "inbox" ? "page" : undefined}
          onClick={() => setRoute({ name: "inbox" })}
        >
          收件箱
        </button>
        <button
          type="button"
          className="tab"
          aria-current={route.name === "projects" ? "page" : undefined}
          onClick={() => setRoute({ name: "projects" })}
        >
          项目
        </button>
        <button
          type="button"
          className="tab"
          aria-current={route.name === "nodes" ? "page" : undefined}
          onClick={() => setRoute({ name: "nodes" })}
        >
          节点
        </button>
        <button
          type="button"
          className="tab"
          aria-current={route.name === "tasks" ? "page" : undefined}
          onClick={() => setRoute({ name: "tasks" })}
        >
          任务
        </button>
        {route.name === "task" && (
          <button type="button" className="tab" aria-current="page">
            任务详情
          </button>
        )}
      </nav>

      {route.name === "inbox" && (
        <InboxPage
          client={client}
          onLocate={(taskId, sessionId) => {
            // The task id comes from the session's binding, never from the
            // session id itself.
            setRoute({ name: "task", taskId, sessionId });
          }}
        />
      )}
      {route.name === "projects" && (
        <ProjectsPage client={client} onOpenTasks={(projectId) => setRoute({ name: "tasks", projectId })} />
      )}
      {route.name === "nodes" && <NodesPage client={client} />}
      {route.name === "tasks" && (
        <TasksPage
          client={client}
          initialProjectId={route.projectId}
          onOpenDetail={(taskId) => setRoute({ name: "task", taskId })}
        />
      )}
      {route.name === "task" && (
        <TaskDetailPage client={client} taskId={route.taskId} sessionId={route.sessionId} />
      )}
    </main>
  );
}
