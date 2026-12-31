// 应用外壳：先看这台浏览器是不是已经有会话（GET /session，刷新即恢复，不必
// 重新粘贴凭据）；没有才要求粘贴一次性凭据（引导凭据或另一端签发的配对凭据，
// 两者都走 /session/bootstrap 的正文）。
//
// 已登录时是 App Shell：左侧两段式项目空间侧栏（全局值班：收件箱 / 节点 / 终端；
// 当前项目空间：项目切换器 + 任务 / 项目内子入口 / 项目）+ 顶栏（返回来源页、
// 层级面包屑、只读恢复模式徽标、⌘K 命令面板触发、主题切换与本端会话操作）+
// 主工作区。
//
// 路由状态与地址栏查询参数双向同步（历史栈可回跳）：?task=&session= 是任务详情
// 的深链，其余视图走 ?view=inbox|projects|nodes|tasks|terminals&project=&tab=；
// 回到默认收件箱时地址恢复为干净的 pathname。外壳的收件箱待处理计数与项目列表
// 走全站共享的实时业务事件总线（/api/v1/events/ws 一次性票据 WebSocket；替身
// 客户端或断线时无缝降级为 5 秒增量轮询），无论人在哪个页面，侧栏角标都保持
// 实时准确；`?` 打开全局快捷键速查。

import { Fragment, useCallback, useEffect, useMemo, useRef, useState, type CSSProperties } from "react";

import { LuWuClient, type ProjectView, type SessionInfo } from "./api/client";
import {
  EventBusProvider,
  useEventStreamMode,
  type BusinessEventBatch,
  type EventSocketFactory,
  type EventStreamMode,
} from "./features/events/eventBus";
import { InboxPage } from "./features/inbox/InboxPage";
import { NodesPage } from "./features/nodes/NodesPage";
import { ProjectsPage } from "./features/projects/ProjectsPage";
import { CommandPalette } from "./features/shell/CommandPalette";
import { ShortcutHelpDialog } from "./features/shell/ShortcutHelpDialog";
import { SessionControls } from "./features/session/SessionControls";
import { TaskDetailPage } from "./features/tasks/TaskDetailPage";
import { TasksPage } from "./features/tasks/TasksPage";
import { TerminalsPage } from "./features/terminals/TerminalsPage";
import {
  Alert,
  CheckField,
  Facts,
  Field,
  InfoTip,
  ModalDialog,
  SkeletonRows,
  TextInput,
  ThemeSwitcher,
  ToastHost,
  clearToasts,
  describeError,
  pushToast,
  shortEntityId,
  useTheme,
} from "./features/ui/controls";
import {
  IconArrowLeft,
  IconBot,
  IconCheckSquare,
  IconFolder,
  IconGitBranch,
  IconInbox,
  IconListChecks,
  IconLock,
  IconPlus,
  IconSearch,
  IconServer,
  IconSidebar,
  IconTerminal,
} from "./features/ui/icons";

export type ProjectTab = "repos" | "bindings" | "bots" | "materials";

export type Route =
  | { name: "inbox" }
  | { name: "projects"; tab?: ProjectTab }
  | { name: "nodes"; nodeId?: string }
  | { name: "tasks"; projectId?: string }
  | { name: "task"; taskId: string; sessionId?: string }
  | { name: "terminals" };

/** 页面处在哪个阶段：正在问服务端、未登录、已就绪。 */
type Auth = "checking" | "anonymous" | "ready";

/** 跨视图跳转时记下的来源，用于顶栏「← 返回…」。 */
type BackEntry = { route: Route; label: string };

const ROUTE_TITLES: Record<Route["name"], string> = {
  inbox: "收件箱",
  projects: "项目",
  nodes: "节点",
  tasks: "任务",
  task: "任务详情",
  terminals: "终端",
};

const TAB_LABELS: Record<ProjectTab, string> = {
  repos: "逻辑仓库",
  bindings: "仓库绑定",
  bots: "Bot 成员",
  materials: "项目材料",
};

const ACTIVE_PROJECT_KEY = "luwu.activeProjectId";
const SIDEBAR_COLLAPSED_KEY = "luwu.sidebarCollapsed";

function readStorage(key: string): string | null {
  if (typeof window === "undefined") return null;
  try {
    return window.localStorage.getItem(key);
  } catch {
    return null;
  }
}

function writeStorage(key: string, value: string | null): void {
  if (typeof window === "undefined") return;
  try {
    if (value === null) window.localStorage.removeItem(key);
    else window.localStorage.setItem(key, value);
  } catch {
    // 隐私模式或存储被禁用：只影响记忆，不影响本次会话。
  }
}

function isProjectTab(value: string | null): value is ProjectTab {
  return value === "repos" || value === "bindings" || value === "bots" || value === "materials";
}

function currentPathname(): string {
  if (typeof window === "undefined" || !window.location) return "/";
  return window.location.pathname || "/";
}

/** routeToUrl 把路由与当前项目写成地址栏查询参数；默认收件箱是干净的 pathname。 */
function routeToUrl(route: Route, activeProjectId: string): string {
  const base = currentPathname();
  const params = new URLSearchParams();
  if (route.name === "task") {
    params.set("task", route.taskId);
    if (route.sessionId) params.set("session", route.sessionId);
  } else if (route.name === "inbox") {
    return base;
  } else {
    params.set("view", route.name);
    if (activeProjectId) params.set("project", activeProjectId);
    if (route.name === "projects" && route.tab) params.set("tab", route.tab);
    // 节点页支持带节点参数直达（?view=nodes&node=…）：预检阻断的「发起节点观测」等跳转用。
    if (route.name === "nodes" && route.nodeId) params.set("node", route.nodeId);
  }
  const search = params.toString();
  return search ? `${base}?${search}` : base;
}

/** parseLocation 从查询参数解析路由：?task=&session= 优先，其次 ?view=。 */
function parseLocation(search: string): { route: Route; projectId?: string } | null {
  if (!search) return null;
  let params: URLSearchParams;
  try {
    params = new URLSearchParams(search);
  } catch {
    return null;
  }
  const projectId = params.get("project") ?? undefined;
  const taskId = params.get("task");
  if (taskId) {
    const sessionId = params.get("session") ?? undefined;
    return {
      route: sessionId ? { name: "task", taskId, sessionId } : { name: "task", taskId },
      ...(projectId ? { projectId } : {}),
    };
  }
  const view = params.get("view");
  switch (view) {
    case "inbox":
      return { route: { name: "inbox" }, ...(projectId ? { projectId } : {}) };
    case "projects": {
      const tab = params.get("tab");
      const route: Route = isProjectTab(tab) ? { name: "projects", tab } : { name: "projects" };
      return { route, ...(projectId ? { projectId } : {}) };
    }
    case "nodes": {
      const nodeId = params.get("node");
      const route: Route = nodeId ? { name: "nodes", nodeId } : { name: "nodes" };
      return { route, ...(projectId ? { projectId } : {}) };
    }
    case "tasks": {
      const route: Route = projectId ? { name: "tasks", projectId } : { name: "tasks" };
      return { route, ...(projectId ? { projectId } : {}) };
    }
    case "terminals":
      return { route: { name: "terminals" }, ...(projectId ? { projectId } : {}) };
    default:
      return null;
  }
}

function initialRoute(): Route {
  if (typeof window === "undefined") return { name: "inbox" };
  return parseLocation(window.location.search)?.route ?? { name: "inbox" };
}

function initialActiveProjectId(): string {
  if (typeof window === "undefined") return "";
  const fromUrl = parseLocation(window.location.search)?.projectId;
  if (fromUrl) return fromUrl;
  return readStorage(ACTIVE_PROJECT_KEY) ?? "";
}

export function App(props: {
  client?: LuWuClient;
  autoRestore?: boolean;
  /** eventSocketFactory 只在测试里注入假 WebSocket；不传就用浏览器的 WebSocket。 */
  eventSocketFactory?: EventSocketFactory;
}): JSX.Element {
  const client = useMemo(() => props.client ?? new LuWuClient(), [props.client]);
  // 注入 client 的用例默认直接进入已就绪状态；autoRestore 显式打开时才去问
  // GET /session，用来验证刷新恢复这条路径。
  const autoRestore = props.autoRestore ?? props.client === undefined;
  const [auth, setAuth] = useState<Auth>(() => (props.client !== undefined && !props.autoRestore ? "ready" : "checking"));
  const [credential, setCredential] = useState("");
  const [password, setPassword] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [passwordError, setPasswordError] = useState<string | null>(null);
  const [readOnly, setReadOnly] = useState(false);
  const [passwordEnabled, setPasswordEnabled] = useState(false);
  const [route, setRoute] = useState<Route>(() => initialRoute());
  const [backEntry, setBackEntry] = useState<BackEntry | null>(null);
  const [pendingCount, setPendingCount] = useState(0);
  const [projects, setProjects] = useState<ProjectView[]>([]);
  const [activeProjectId, setActiveProjectId] = useState<string>(() => initialActiveProjectId());
  const [projectTab, setProjectTab] = useState<ProjectTab | null>(() => {
    const initial = initialRoute();
    return initial.name === "projects" && initial.tab ? initial.tab : null;
  });
  const [lastTaskByProject, setLastTaskByProject] = useState<Record<string, string>>({});
  const [collapsed, setCollapsed] = useState<boolean>(() => readStorage(SIDEBAR_COLLAPSED_KEY) === "1");
  const [paletteOpen, setPaletteOpen] = useState(false);
  const [helpOpen, setHelpOpen] = useState(false);
  const [quickCreateOpen, setQuickCreateOpen] = useState(false);
  const [quickProjectName, setQuickProjectName] = useState("");
  const [quickCreateBusy, setQuickCreateBusy] = useState(false);
  const [quickCreateError, setQuickCreateError] = useState<string | null>(null);
  // 只读恢复模式诊断与显式激活舱（#64）：只通过可选方法守卫访问 client，不改 client.ts。
  const [recoveryOpen, setRecoveryOpen] = useState(false);
  const [recoveryHealth, setRecoveryHealth] = useState<Record<string, unknown> | null>(null);
  const [recoveryHealthError, setRecoveryHealthError] = useState<string | null>(null);
  const [recoveryHealthLoading, setRecoveryHealthLoading] = useState(false);
  const [recoveryConfirmed, setRecoveryConfirmed] = useState(false);
  const [recoveryReason, setRecoveryReason] = useState("");
  const [recoveryBusy, setRecoveryBusy] = useState(false);
  const [recoveryError, setRecoveryError] = useState<string | null>(null);
  const theme = useTheme();

  // 回调里要读最新值，又不想因此重新创建回调：放到 ref 上。
  const activeProjectIdRef = useRef(activeProjectId);
  activeProjectIdRef.current = activeProjectId;
  const routeRef = useRef(route);
  routeRef.current = route;
  const backEntryRef = useRef(backEntry);
  backEntryRef.current = backEntry;
  const projectTabRef = useRef<ProjectTab | null>(projectTab);
  projectTabRef.current = projectTab;
  const collapsedRef = useRef(collapsed);
  collapsedRef.current = collapsed;
  const inboxCursorRef = useRef(0);

  // 会话响应里带来只读标记与口令开关；老桩数据没带 password_enabled 时视为未启用。
  const applySession = useCallback((info: SessionInfo, fallbackPasswordEnabled = false) => {
    setReadOnly(Boolean(info.read_only));
    setPasswordEnabled(info.password_enabled ?? fallbackPasswordEnabled);
  }, []);

  const bootstrap = useCallback(
    async (token: string) => {
      try {
        const info = await client.bootstrap(token);
        applySession(info ?? ({} as SessionInfo), passwordEnabled);
        setCredential("");
        setAuth("ready");
        setError(null);
        setPasswordError(null);
      } catch (err) {
        const failure = err as { error?: { message?: string } };
        setError(failure.error?.message ?? "引导凭据无法使用");
      }
    },
    [applySession, client, passwordEnabled],
  );

  // 管理员口令换取会话：与一次性凭据一样拿到会话与 CSRF 令牌。
  const loginWithPassword = useCallback(
    async (secret: string) => {
      try {
        const info = await client.loginWithPassword(secret);
        applySession(info ?? ({} as SessionInfo), true);
        setPassword("");
        setAuth("ready");
        setPasswordError(null);
        setError(null);
      } catch (err) {
        const failure = err as { error?: { message?: string } };
        setPasswordError(failure.error?.message ?? "口令登录失败");
      }
    },
    [applySession, client],
  );

  // 刷新恢复：Cookie 是 HttpOnly，服务端认它；页面只把 CSRF 令牌取回来。
  // 401 说明没有会话（或会话已失效），回到粘贴凭据的入口。
  useEffect(() => {
    if (!autoRestore) return;
    let cancelled = false;
    void (async () => {
      try {
        const info = await client.session();
        if (!cancelled) {
          applySession(info ?? ({} as SessionInfo));
          setAuth("ready");
        }
      } catch {
        if (!cancelled) setAuth("anonymous");
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [applySession, autoRestore, client]);

  // 未登录时才问登录方式：老服务没有这个端点（或替身客户端没实现）时按
  // 未启用口令处理，界面只留一次性引导凭据，不报错也不卡住。
  useEffect(() => {
    if (auth !== "anonymous") return;
    let cancelled = false;
    void (async () => {
      try {
        const methods = await client.sessionMethods?.();
        if (!cancelled && methods) setPasswordEnabled(Boolean(methods.password_enabled));
      } catch {
        if (!cancelled) setPasswordEnabled(false);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [auth, client]);

  // 地址栏的历史栈：浏览器后退 / 前进时按查询参数回到对应视图。
  useEffect(() => {
    if (typeof window === "undefined") return;
    const onPopState = () => {
      const parsed = parseLocation(window.location.search);
      const next: Route = parsed?.route ?? { name: "inbox" };
      setRoute(next);
      routeRef.current = next;
      setBackEntry(null);
      if (next.name === "projects" && next.tab) {
        setProjectTab(next.tab);
        projectTabRef.current = next.tab;
      }
      const fromUrl = parsed?.projectId;
      if (fromUrl) {
        setActiveProjectId(fromUrl);
        activeProjectIdRef.current = fromUrl;
      }
    };
    window.addEventListener("popstate", onPopState);
    return () => window.removeEventListener("popstate", onPopState);
  }, []);

  // 项目列表：侧栏切换器、命令面板与「快速新建项目」都要用。
  const refreshProjects = useCallback(async () => {
    if (typeof client.listProjects !== "function") return;
    try {
      const page = await client.listProjects();
      setProjects(Array.isArray(page?.projects) ? page.projects : []);
    } catch {
      // 读不到项目列表时保留现有内容，不打断当前页面。
    }
  }, [client]);

  useEffect(() => {
    if (auth !== "ready") return;
    void refreshProjects();
  }, [auth, refreshProjects]);

  // 项目列表到了但还没选过项目：默认选第一个。
  useEffect(() => {
    if (auth !== "ready") return;
    if (activeProjectId !== "") return;
    const first = projects[0];
    if (!first) return;
    activeProjectIdRef.current = first.id;
    setActiveProjectId(first.id);
  }, [activeProjectId, auth, projects]);

  // 记住当前项目，下次打开还是它。
  useEffect(() => {
    if (auth !== "ready") return;
    if (activeProjectId !== "") writeStorage(ACTIVE_PROJECT_KEY, activeProjectId);
  }, [activeProjectId, auth]);

  // 外壳级收件箱待处理计数：无论人在哪个页面，侧栏角标都要准。
  const refreshShellInbox = useCallback(async () => {
    if (typeof client.inbox !== "function") return;
    try {
      const page = await client.inbox();
      setPendingCount(Array.isArray(page?.items) ? page.items.length : 0);
      if (typeof page?.cursor === "number") {
        inboxCursorRef.current = page.cursor;
      }
    } catch {
      // 静默容错：读不到就保持当前计数，下一轮再试。
    }
  }, [client]);

  useEffect(() => {
    if (auth !== "ready") return;
    inboxCursorRef.current = 0;
    void refreshShellInbox();
  }, [auth, refreshShellInbox]);

  // 收到业务事件批次（实时流立到即广播；降级时来自 5 秒增量轮询）：
  // 一律刷新外壳收件箱角标，带 project.* 前缀的批次顺带刷新项目列表。
  const handleBusinessEvents = useCallback(
    (batch: BusinessEventBatch) => {
      void refreshShellInbox();
      if (batch.kinds.some((kind) => kind === "project" || kind.startsWith("project."))) {
        void refreshProjects();
      }
    },
    [refreshProjects, refreshShellInbox],
  );

  // commit 切换视图、同步地址栏，并按调用方要求更新返回来源。
  const commit = useCallback(
    (next: Route, options: { back?: BackEntry | null; projectId?: string } = {}) => {
      let projectId = activeProjectIdRef.current;
      if (options.projectId !== undefined) {
        projectId = options.projectId;
        activeProjectIdRef.current = projectId;
        setActiveProjectId(projectId);
      }
      setRoute(next);
      routeRef.current = next;
      if ("back" in options) setBackEntry(options.back ?? null);
      if (typeof window !== "undefined" && typeof window.history?.pushState === "function") {
        try {
          window.history.pushState({}, "", routeToUrl(next, projectId));
        } catch {
          // 写不了地址栏时照常切换视图。
        }
      }
    },
    [],
  );

  const goInbox = useCallback(() => commit({ name: "inbox" }, { back: null }), [commit]);

  const goNodes = useCallback(
    (nodeId?: string) => commit(nodeId ? { name: "nodes", nodeId } : { name: "nodes" }, { back: null }),
    [commit],
  );

  const goTerminals = useCallback(() => commit({ name: "terminals" }, { back: null }), [commit]);

  const goProjects = useCallback(
    () => commit({ name: "projects", tab: projectTabRef.current ?? undefined }, { back: null }),
    [commit],
  );

  const openTasks = useCallback(
    (projectId?: string) => {
      const target = projectId ?? (activeProjectIdRef.current || undefined);
      commit({ name: "tasks", projectId: target }, { back: null, projectId: target });
    },
    [commit],
  );

  const openProjectTab = useCallback(
    (tab: ProjectTab) => {
      setProjectTab(tab);
      projectTabRef.current = tab;
      commit({ name: "projects", tab }, { back: null });
    },
    [commit],
  );

  const selectProject = useCallback(
    (projectId: string) => {
      const current = routeRef.current;
      const next: Route = current.name === "tasks" ? { name: "tasks", projectId } : current;
      commit(next, { projectId });
    },
    [commit],
  );

  const applyActiveProject = useCallback((projectId: string) => {
    activeProjectIdRef.current = projectId;
    setActiveProjectId(projectId);
    writeStorage(ACTIVE_PROJECT_KEY, projectId);
  }, []);

  const rememberTask = useCallback((taskId: string | null) => {
    if (!taskId) return;
    const projectId = activeProjectIdRef.current;
    if (!projectId) return;
    setLastTaskByProject((prev) => (prev[projectId] === taskId ? prev : { ...prev, [projectId]: taskId }));
  }, []);

  const goBack = useCallback(() => {
    const entry = backEntryRef.current;
    if (!entry) return;
    const target = entry.route;
    commit(target, { back: null, projectId: target.name === "tasks" ? target.projectId : undefined });
  }, [commit]);

  const openTaskFromInbox = useCallback(
    (taskId: string, sessionId: string) => {
      commit(
        { name: "task", taskId, sessionId },
        { back: { route: { name: "inbox" }, label: "收件箱" } },
      );
    },
    [commit],
  );

  const openTaskFromTerminal = useCallback(
    (taskId: string, sessionId: string) => {
      commit(
        { name: "task", taskId, sessionId },
        { back: { route: { name: "terminals" }, label: "终端" } },
      );
    },
    [commit],
  );

  const openTasksFromProject = useCallback(
    (projectId: string) => {
      const current = routeRef.current;
      const backRoute: Route =
        current.name === "projects" && current.tab
          ? { name: "projects", tab: current.tab }
          : { name: "projects" };
      commit({ name: "tasks", projectId }, { back: { route: backRoute, label: "项目" }, projectId });
    },
    [commit],
  );

  const openTaskFromTasks = useCallback(
    (taskId: string) => {
      const current = routeRef.current;
      const backRoute: Route =
        current.name === "tasks"
          ? current
          : { name: "tasks", projectId: activeProjectIdRef.current || undefined };
      commit({ name: "task", taskId }, { back: { route: backRoute, label: "任务" } });
    },
    [commit],
  );

  const paletteNavigate = useCallback(
    (next: Route, projectId?: string) => {
      const previous = routeRef.current;
      const options: { back?: BackEntry | null; projectId?: string } = {};
      if (projectId !== undefined) options.projectId = projectId;
      if (previous.name !== next.name) {
        options.back = { route: previous, label: ROUTE_TITLES[previous.name] };
      }
      if (next.name === "projects" && next.tab) {
        setProjectTab(next.tab);
        projectTabRef.current = next.tab;
      }
      commit(next, options);
    },
    [commit],
  );

  // 只在用户主动折叠/展开时写存储：没动过侧栏就不往 localStorage 里留东西。
  const toggleSidebar = useCallback(() => {
    const next = !collapsedRef.current;
    collapsedRef.current = next;
    setCollapsed(next);
    writeStorage(SIDEBAR_COLLAPSED_KEY, next ? "1" : "0");
  }, []);

  // 全局快捷键：⌘K / Ctrl+K 打开命令面板，⌘B / Ctrl+B 折叠侧栏，? 打开快捷键速查。
  // 输入控件里的 Ctrl+K / Ctrl+B 属于控件本身；可写终端里的一切按键归终端程序；
  // 帮助浮层、已打开的模态层里按 ? 也不抢占（`?` 是浮层内容的一部分）。
  useEffect(() => {
    if (auth !== "ready" || typeof window === "undefined") return;
    const isWritableTerminal = (el: HTMLElement | null): boolean =>
      Boolean(el && typeof el.closest === "function" && el.closest(".terminal--writable"));
    const isEditable = (el: HTMLElement | null): boolean => {
      if (!el) return false;
      if (el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT") return true;
      if (el.isContentEditable) return true;
      return typeof el.closest === "function" && Boolean(el.closest('[contenteditable="true"]'));
    };
    const inInfoTip = (el: HTMLElement | null): boolean =>
      Boolean(el && typeof el.closest === "function" && el.closest(".info-tip__popover"));
    const anyModalOpen = (): boolean =>
      typeof document !== "undefined" && Boolean(document.querySelector('[role="dialog"][aria-modal="true"]'));
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.isComposing) return;
      const target = event.target instanceof HTMLElement ? event.target : null;
      const active =
        typeof document !== "undefined" && document.activeElement instanceof HTMLElement
          ? document.activeElement
          : null;
      if (isWritableTerminal(target) || isWritableTerminal(active)) return;
      if (!event.metaKey && !event.ctrlKey) {
        // `?`（Shift+/）打开键盘快捷键速查：输入控件、帮助浮层与已打开的模态层里不抢。
        if (event.key !== "?" || event.altKey) return;
        const editable = isEditable(target) || isEditable(active);
        if (editable || inInfoTip(target) || inInfoTip(active) || anyModalOpen()) return;
        event.preventDefault();
        setHelpOpen(true);
        return;
      }
      const key = event.key.toLowerCase();
      if (key !== "k" && key !== "b") return;
      const editable = isEditable(target) || isEditable(active);
      if (key === "b") {
        // 输入控件里的 Ctrl+B / ⌘B 是光标移动，不能抢。
        if (editable) return;
        event.preventDefault();
        toggleSidebar();
        return;
      }
      // Ctrl+K 在输入控件里是 shell 删行 / 编辑器删行：不拦；⌘K 仍可打开面板。
      if (editable && !event.metaKey) return;
      // 已有任何模态层（抽屉 / 弹窗 / 命令面板本身）开着时不再叠开命令面板（#71 / P1-01）。
      if (anyModalOpen()) return;
      event.preventDefault();
      setPaletteOpen(true);
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [auth, toggleSidebar]);

  const openQuickCreate = useCallback(() => {
    setQuickProjectName("");
    setQuickCreateError(null);
    setQuickCreateOpen(true);
  }, []);

  const closeQuickCreate = useCallback(() => {
    if (quickCreateBusy) return;
    setQuickCreateOpen(false);
    setQuickCreateError(null);
  }, [quickCreateBusy]);

  const submitQuickCreate = useCallback(async () => {
    const name = quickProjectName.trim();
    if (name === "") return;
    if (typeof client.createProject !== "function") {
      setQuickCreateError("当前服务不支持新建项目");
      return;
    }
    setQuickCreateBusy(true);
    setQuickCreateError(null);
    try {
      const created = await client.createProject(name);
      setQuickCreateBusy(false);
      setQuickCreateOpen(false);
      await refreshProjects();
      if (created?.id) {
        activeProjectIdRef.current = created.id;
        setActiveProjectId(created.id);
        writeStorage(ACTIVE_PROJECT_KEY, created.id);
      }
    } catch (err) {
      setQuickCreateBusy(false);
      setQuickCreateError(describeError(err));
    }
  }, [client, quickProjectName, refreshProjects]);

  // ---- 只读恢复模式诊断与显式激活舱（#64）
  // 能力守卫：client.ts 不改，只有当替身 / 服务端各自实现了这些方法时才启用对应能力。
  const recoveryHealthFn = (client as { health?: () => Promise<Record<string, unknown>> }).health;
  const recoveryActivateFn = (
    client as {
      activateInstallation?: (reason: string) => Promise<{ read_only?: boolean } | void>;
    }
  ).activateInstallation;
  const canActivateInstallation = typeof recoveryActivateFn === "function";
  const canReadRecoveryHealth = typeof recoveryHealthFn === "function";

  useEffect(() => {
    if (!recoveryOpen) return;
    setRecoveryHealthError(null);
    if (!canReadRecoveryHealth || typeof recoveryHealthFn !== "function") {
      setRecoveryHealth(null);
      setRecoveryHealthLoading(false);
      return;
    }
    let cancelled = false;
    setRecoveryHealthLoading(true);
    void Promise.resolve()
      .then(() => recoveryHealthFn.call(client))
      .then((data) => {
        if (cancelled) return;
        setRecoveryHealth(data ?? null);
        setRecoveryHealthLoading(false);
      })
      .catch((err) => {
        if (cancelled) return;
        setRecoveryHealth(null);
        setRecoveryHealthError(describeError(err));
        setRecoveryHealthLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [canReadRecoveryHealth, client, recoveryHealthFn, recoveryOpen]);

  const openRecovery = useCallback(() => {
    setRecoveryOpen(true);
    setRecoveryConfirmed(false);
    setRecoveryReason("");
    setRecoveryError(null);
  }, []);

  const closeRecovery = useCallback(() => {
    if (recoveryBusy) return;
    setRecoveryOpen(false);
    setRecoveryError(null);
  }, [recoveryBusy]);

  const activateInstallation = useCallback(async () => {
    const reason = recoveryReason.trim();
    if (!recoveryActivateFn || !recoveryConfirmed || reason === "") return;
    setRecoveryBusy(true);
    setRecoveryError(null);
    try {
      await recoveryActivateFn.call(client, reason);
      setRecoveryBusy(false);
      setReadOnly(false);
      setRecoveryOpen(false);
      setRecoveryConfirmed(false);
      setRecoveryReason("");
      pushToast({ kind: "ok", text: "已退出恢复只读模式，实例已切换为可写" });
    } catch (err) {
      setRecoveryBusy(false);
      setRecoveryError(describeError(err));
    }
  }, [client, recoveryActivateFn, recoveryConfirmed, recoveryReason]);

  const recoveryFact = (key: string): string | undefined => {
    const value = recoveryHealth?.[key];
    if (value === undefined || value === null || value === "") return undefined;
    if (typeof value === "boolean") return value ? "是" : "否";
    return String(value);
  };

  if (auth === "checking") {
    return (
      <main className="auth-shell">
        <div className="auth-card auth-card--checking" aria-busy="true">
          <div className="auth-card__brand">
            <span className="brand-mark" aria-hidden="true">
              LW
            </span>
            <div>
              <h1 className="auth-card__title">LuWu 值班台</h1>
              <p className="auth-card__eyebrow">本端会话</p>
            </div>
          </div>
          <p className="auth-card__hint">正在确认本端会话……</p>
        </div>
      </main>
    );
  }

  if (auth !== "ready") {
    return (
      <main className="auth-shell">
        <div className="auth-card">
          <header className="auth-card__brand">
            <span className="brand-mark" aria-hidden="true">
              LW
            </span>
            <div className="auth-card__brand-text">
              <h1 className="auth-card__title">LuWu 值班台</h1>
              <p className="auth-card__eyebrow">本端会话 · 一次性凭据或管理员口令</p>
            </div>
            <ThemeSwitcher mode={theme.mode} onChange={theme.setMode} />
          </header>

          <p className="auth-card__hint">
            {passwordEnabled
              ? "使用管理员口令登录；也可以粘贴一次性引导凭据，或从已登录的另一端生成一次性配对凭据。凭据只能使用一次。"
              : "在可信终端里取得一次性引导凭据，或从已登录的另一端生成一次性配对凭据，粘贴到下面换取本机会话。凭据只能使用一次。"}
          </p>

          {passwordEnabled && (
            <form
              className="auth-form"
              aria-label="管理员口令登录"
              onSubmit={(ev) => {
                ev.preventDefault();
                if (password === "") return;
                void loginWithPassword(password);
              }}
            >
              <div className="auth-form__label-row">
                <label className="label" htmlFor="admin-password">
                  管理员口令
                </label>
                <InfoTip
                  label="管理员口令"
                  info={{
                    summary: "控制服务启用口令登录后的本机管理员密码，换取本端独立的 HttpOnly 会话。",
                    constraints: [
                      "口令只在本次表单提交中发送，不写入页面存储。",
                      "连续尝试过多会被暂时限流，此时可改用下方一次性凭据登录。",
                    ],
                  }}
                />
              </div>
              <div className="auth-form__row">
                <input
                  id="admin-password"
                  className="input auth-form__input"
                  type="password"
                  value={password}
                  onChange={(ev) => setPassword(ev.target.value)}
                  autoComplete="current-password"
                />
                <button type="submit" className="button button--primary" disabled={password === ""}>
                  口令登录
                </button>
              </div>
              {passwordError && (
                <p role="alert" className="auth-form__error">
                  {passwordError}
                </p>
              )}
            </form>
          )}

          {passwordEnabled && (
            <div className="auth-divider">
              <span>或使用一次性引导 / 配对凭据</span>
            </div>
          )}

          <form
            className="auth-form"
            aria-label="一次性凭据换取会话"
            onSubmit={(ev) => {
              ev.preventDefault();
              void bootstrap(credential.trim());
            }}
          >
            <div className="auth-form__label-row">
              <label className="label" htmlFor="bootstrap">
                一次性引导凭据
              </label>
              <InfoTip
                label="一次性引导凭据"
                info={{
                  summary:
                    "在控制服务主机签发的一次性引导凭据，或从已登录的另一端「生成配对凭据」取得；单次兑换即作废，不会写入本地存储。",
                  constraints: [
                    "每串凭据只能兑换一次，重复使用会被拒绝。",
                    "凭据只随本次请求正文提交，不进地址栏、链接或本地存储。",
                  ],
                }}
              />
            </div>
            <div className="auth-form__row">
              <input
                id="bootstrap"
                className="input mono auth-form__input"
                value={credential}
                onChange={(ev) => setCredential(ev.target.value)}
                autoComplete="off"
              />
              <button type="submit" className="button button--primary">
                换取会话
              </button>
            </div>
            {error && (
              <p role="alert" className="auth-form__error">
                {error}
              </p>
            )}
          </form>
        </div>
      </main>
    );
  }

  const crumbClick = (target: Route) => {
    const projectId =
      target.name === "tasks" ? target.projectId : undefined;
    commit(target, { back: null, projectId });
  };

  // 面包屑：根是值班台（回收件箱），任务详情多一层「任务」，项目子页签多一层「项目」。
  const crumbs: { label: string; ariaLabel: string; route: Route }[] = [
    { label: "值班台", ariaLabel: "前往收件箱", route: { name: "inbox" } },
  ];
  if (route.name === "task") {
    crumbs.push({
      label: "任务",
      ariaLabel: "前往任务",
      route: { name: "tasks", projectId: activeProjectId || undefined },
    });
  }
  if (route.name === "projects" && route.tab) {
    crumbs.push({ label: "项目", ariaLabel: "前往项目", route: { name: "projects" } });
  }
  const currentLabel =
    route.name === "projects" && route.tab ? TAB_LABELS[route.tab] : ROUTE_TITLES[route.name];

  const isSubTab = (tab: ProjectTab): boolean => route.name === "projects" && route.tab === tab;

  const navItemClass = (current: boolean, scoped = false): string =>
    `nav-item${scoped ? " nav-item--scoped" : ""}${current ? " nav-item--current" : ""}`;

  const tasksActive =
    route.name === "task" ? activeProjectId : route.name === "tasks" ? route.projectId ?? activeProjectId : "";

  return (
    <EventBusProvider
      client={client}
      socketFactory={props.eventSocketFactory}
      cursorRef={inboxCursorRef}
      onBatch={handleBusinessEvents}
    >
      <div className={`app-shell${collapsed ? " app-shell--collapsed" : ""}`}>
      <SkipLink />
      <aside className="sidebar">
        <div className="sidebar__brand">
          <span className="brand-mark" aria-hidden="true">
            LW
          </span>
          <div className="sidebar__brand-text">
            <h1 className="sidebar__title">LuWu 值班台</h1>
            <span className="sidebar__subtitle">Developer Console</span>
          </div>
        </div>

        <nav className="sidenav" aria-label="主导航">
          {/* 节点是 workspace 级全局机器（#103）：接入一次，所有项目共享，不属于任何项目的就绪跑道。 */}
          <div className="sidenav__group">
            <p className="sidenav__group-title">全局机器（接入一次，所有项目共享）</p>
            <button
              type="button"
              className={`nav-item${route.name === "nodes" ? " nav-item--current" : ""}`}
              aria-label="节点"
              title="节点"
              aria-current={route.name === "nodes" ? "page" : undefined}
              onClick={() => goNodes()}
            >
              <IconServer size={16} />
              <span className="nav-item__label">节点</span>
            </button>
          </div>

          <div className="sidenav__group">
            <p className="sidenav__group-title">本项目就绪（2 步）</p>

            {projects.length > 0 ? (
              <div className="project-switcher">
                <select
                  className="input input--sm"
                  aria-label="当前项目"
                  value={activeProjectId}
                  onChange={(ev) => selectProject(ev.target.value)}
                >
                  {activeProjectId !== "" && !projects.some((project) => project.id === activeProjectId) && (
                    <option value={activeProjectId}>{activeProjectId}</option>
                  )}
                  {projects.map((project) => (
                    <option key={project.id} value={project.id}>
                      {`${project.name} · ${shortEntityId(project.id)}`}
                    </option>
                  ))}
                </select>
                <button
                  type="button"
                  className="icon-button"
                  aria-label="快速新建项目"
                  title="快速新建项目"
                  onClick={openQuickCreate}
                >
                  <IconPlus size={14} />
                </button>
              </div>
            ) : (
              <div className="project-switcher project-switcher--empty">
                <span className="project-switcher__hint">全部项目</span>
                <button
                  type="button"
                  className="button button--sm"
                  aria-label="快速新建项目"
                  title="快速新建项目"
                  onClick={openQuickCreate}
                >
                  <IconPlus size={12} />
                  新建项目
                </button>
              </div>
            )}

            {activeProjectId !== "" && (
              <>
                <button
                  type="button"
                  className={navItemClass(isSubTab("repos"), true)}
                  aria-label="逻辑仓库"
                  title="逻辑仓库"
                  aria-current={isSubTab("repos") ? "page" : undefined}
                  onClick={() => openProjectTab("repos")}
                >
                  <IconGitBranch size={14} />
                  <span className="nav-item__label">逻辑仓库</span>
                  <span className="nav-item__badge" aria-hidden="true">
                    1
                  </span>
                </button>
                <button
                  type="button"
                  className={navItemClass(isSubTab("bindings"), true)}
                  aria-label="仓库绑定"
                  title="仓库绑定"
                  aria-current={isSubTab("bindings") ? "page" : undefined}
                  onClick={() => openProjectTab("bindings")}
                >
                  <IconFolder size={14} />
                  <span className="nav-item__label">仓库绑定</span>
                </button>
                <button
                  type="button"
                  className={navItemClass(isSubTab("bots"), true)}
                  aria-label="Bot 成员"
                  title="Bot 成员"
                  aria-current={isSubTab("bots") ? "page" : undefined}
                  onClick={() => openProjectTab("bots")}
                >
                  <IconBot size={14} />
                  <span className="nav-item__label">Bot 成员</span>
                  <span className="nav-item__badge" aria-hidden="true">
                    2
                  </span>
                </button>
                <button
                  type="button"
                  className={navItemClass(isSubTab("materials"), true)}
                  aria-label="项目材料"
                  title="项目材料"
                  aria-current={isSubTab("materials") ? "page" : undefined}
                  onClick={() => openProjectTab("materials")}
                >
                  <IconListChecks size={14} />
                  <span className="nav-item__label">项目材料</span>
                </button>
              </>
            )}

            <button
              type="button"
              className={`nav-item${route.name === "projects" ? " nav-item--current" : ""}`}
              aria-label="项目"
              title="项目"
              aria-current={route.name === "projects" && !route.tab ? "page" : undefined}
              onClick={goProjects}
            >
              <IconFolder size={16} />
              <span className="nav-item__label">项目</span>
            </button>
          </div>

          <div className="sidenav__group">
            <p className="sidenav__group-title">日常</p>
            <button
              type="button"
              className={navItemClass(route.name === "tasks" || route.name === "task")}
              aria-label="任务"
              title="任务"
              aria-current={route.name === "tasks" ? "page" : undefined}
              onClick={() => openTasks(route.name === "tasks" ? tasksActive || undefined : undefined)}
            >
              <IconCheckSquare size={16} />
              <span className="nav-item__label">任务</span>
            </button>

            {route.name === "task" && (
              <button
                type="button"
                className={navItemClass(true, true)}
                aria-label="任务详情"
                title="任务详情"
                aria-current="page"
              >
                <IconListChecks size={14} />
                <span className="nav-item__label">任务详情</span>
              </button>
            )}

            <button
              type="button"
              className={`nav-item${route.name === "inbox" ? " nav-item--current" : ""}`}
              aria-label="收件箱"
              title="收件箱"
              aria-current={route.name === "inbox" ? "page" : undefined}
              onClick={goInbox}
            >
              <IconInbox size={16} />
              <span className="nav-item__label">收件箱</span>
              {pendingCount > 0 && (
                <span className="nav-item__badge" aria-hidden="true">
                  {pendingCount}
                </span>
              )}
            </button>
            <button
              type="button"
              className={`nav-item${route.name === "terminals" ? " nav-item--current" : ""}`}
              aria-label="终端"
              title="终端"
              aria-current={route.name === "terminals" ? "page" : undefined}
              onClick={goTerminals}
            >
              <IconTerminal size={16} />
              <span className="nav-item__label">终端</span>
            </button>
          </div>
        </nav>

        <button
          type="button"
          className="nav-item sidebar__collapse"
          aria-label={collapsed ? "展开侧边栏" : "折叠侧边栏"}
          title={collapsed ? "展开侧边栏" : "折叠侧边栏"}
          onClick={toggleSidebar}
        >
          <IconSidebar size={16} />
          <span className="nav-item__label">{collapsed ? "展开侧边栏" : "折叠侧边栏"}</span>
        </button>

        <div className="sidebar__foot">
          <p className="sidebar__foot-note">
            <IconLock size={12} />
            终端默认只读，接管输入才可写。
          </p>
          <p className="sidebar__foot-note sidebar__foot-note--quiet">阻塞、四类状态与终端都来自本机控制服务。</p>
        </div>
      </aside>

      <div className="shell-main">
        <header className="topbar">
          <div className="topbar__context">
            {backEntry && (
              <button type="button" className="breadcrumbs__back" onClick={goBack}>
                <IconArrowLeft size={14} />
                返回{backEntry.label}
              </button>
            )}
            <nav className="breadcrumbs" aria-label="面包屑">
              {crumbs.map((crumb) => (
                <Fragment key={crumb.ariaLabel}>
                  <button
                    type="button"
                    className="breadcrumbs__item"
                    aria-label={crumb.ariaLabel}
                    onClick={() => crumbClick(crumb.route)}
                  >
                    {crumb.label}
                  </button>
                  <span className="breadcrumbs__sep" aria-hidden="true">
                    ›
                  </span>
                </Fragment>
              ))}
              <span className="breadcrumbs__current" aria-current="page">
                {currentLabel}
              </span>
            </nav>
            {readOnly && (
              <button
                type="button"
                className="badge badge--warning badge--interactive"
                aria-haspopup="dialog"
                title="查看恢复只读模式的实例诊断并显式激活"
                onClick={openRecovery}
              >
                <IconLock size={12} />
                只读恢复模式
              </button>
            )}
          </div>
          <div className="topbar__tools">
            <SyncModeBadge />
            <button
              type="button"
              className="cmdk-trigger"
              aria-label="打开命令面板"
              onClick={() => setPaletteOpen(true)}
            >
              <IconSearch size={14} />
              <span className="cmdk-trigger__label">搜索与命令</span>
              <kbd>⌘K</kbd>
            </button>
            <button
              type="button"
              className="icon-button"
              aria-label="键盘快捷键速查"
              title="键盘快捷键速查（?）"
              onClick={() => setHelpOpen(true)}
            >
              <span aria-hidden="true" style={{ fontFamily: "var(--mono)", fontSize: 13, fontWeight: 600 }}>
                ?
              </span>
            </button>
            <ThemeSwitcher mode={theme.mode} onChange={theme.setMode} />
            <SessionControls
              client={client}
              readOnly={readOnly}
              passwordEnabled={passwordEnabled}
              onPasswordChanged={(enabled) => setPasswordEnabled(enabled)}
              onLogout={() => {
                setAuth("anonymous");
                setRoute({ name: "inbox" });
                setBackEntry(null);
                setError(null);
                setPasswordError(null);
                setReadOnly(false);
                setPasswordEnabled(false);
                setPendingCount(0);
                setPaletteOpen(false);
                setHelpOpen(false);
                setProjects([]);
                setActiveProjectId("");
                setQuickCreateOpen(false);
                setRecoveryOpen(false);
                setRecoveryConfirmed(false);
                setRecoveryReason("");
                setRecoveryError(null);
                clearToasts();
              }}
            />
          </div>
        </header>

        <main id="workspace-content" tabIndex={-1} className="workspace-content">
          {pendingCount > 0 && (
            <span className="sr-only" role="status" aria-atomic="true">
              待处理阻塞 {pendingCount} 条
            </span>
          )}

          {route.name === "inbox" && (
            <InboxPage
              client={client}
              onPendingCount={setPendingCount}
              onBlocksChanged={refreshShellInbox}
              onLocate={openTaskFromInbox}
            />
          )}
          {route.name === "projects" && (
            <ProjectsPage
              client={client}
              activeProjectId={activeProjectId || undefined}
              // 外壳的 ProjectTab 已含 "materials"；项目页在本次合入前只认旧三项，
              // 这里做一次类型兼容断言，合入项目材料页签后即无缝打通。
              initialTab={route.tab as Parameters<typeof ProjectsPage>[0]["initialTab"]}
              onSelectProject={applyActiveProject}
              onProjectsChanged={refreshProjects}
              onOpenTasks={openTasksFromProject}
              onOpenNodes={() =>
                commit(
                  { name: "nodes" },
                  {
                    back: {
                      route: { name: "projects", tab: projectTabRef.current ?? undefined },
                      label: "项目",
                    },
                  },
                )
              }
            />
          )}
          {route.name === "nodes" && (
            <NodesPage
              client={client}
              initialNodeId={route.nodeId}
              // 选中节点写回地址栏（?view=nodes&node=…），但不重置顶栏的返回来源。
              onNodeFocus={(nodeId) => commit({ name: "nodes", nodeId }, {})}
            />
          )}
          {route.name === "tasks" && (
            <TasksPage
              client={client}
              initialProjectId={route.projectId ?? (activeProjectId || undefined)}
              initialTaskId={activeProjectId ? lastTaskByProject[activeProjectId] ?? null : null}
              onSelectTask={rememberTask}
              onProjectChange={selectProject}
              onPendingBlocksChanged={refreshShellInbox}
              onOpenDetail={openTaskFromTasks}
            />
          )}
          {route.name === "task" && (
            <TaskDetailPage
              client={client}
              taskId={route.taskId}
              sessionId={route.sessionId}
              onBack={backEntry ? goBack : undefined}
              backLabel={backEntry?.label}
              onPendingBlocksChanged={refreshShellInbox}
            />
          )}
          {route.name === "terminals" && <TerminalsPage client={client} onOpenTask={openTaskFromTerminal} />}
        </main>
      </div>

      <CommandPalette
        client={client}
        open={paletteOpen}
        onClose={() => setPaletteOpen(false)}
        projects={projects}
        activeProjectId={activeProjectId}
        pendingCount={pendingCount}
        themeMode={theme.mode}
        collapsed={collapsed}
        onNavigate={paletteNavigate}
        onSwitchProject={selectProject}
        onQuickCreateProject={openQuickCreate}
        onThemeChange={theme.setMode}
        onToggleSidebar={toggleSidebar}
      />

      <ModalDialog
        open={quickCreateOpen}
        title="新建项目"
        subtitle="创建成功后自动切为当前项目。"
        onClose={closeQuickCreate}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeQuickCreate}
              disabled={quickCreateBusy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitQuickCreate()}
              disabled={quickCreateBusy || quickProjectName.trim() === ""}
            >
              创建项目
            </button>
          </>
        }
      >
        <form
          aria-label="快速新建项目表单"
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitQuickCreate();
          }}
        >
          <Field
            label="项目名"
            info={{
              summary: "项目在控制服务里的显示名称，用于侧栏项目切换器、命令面板搜索与所有项目内页面。",
              constraints: ["名称不能为空；创建成功后会自动切为当前项目。"],
              examples: [
                { label: "英文示例", value: "UAV Platform" },
                { label: "中文示例", value: "LuWu 控制面" },
              ],
            }}
          >
            <TextInput
              aria-label="项目名"
              value={quickProjectName}
              onChange={(ev) => setQuickProjectName(ev.target.value)}
              placeholder="例如：LuWu 控制面"
            />
          </Field>
        </form>
        <Alert message={quickCreateError} />
      </ModalDialog>

      <ModalDialog
        open={readOnly && recoveryOpen}
        title="只读恢复模式与实例状态"
        subtitle="核对恢复副本状态后，显式确认才能退出恢复只读模式。"
        onClose={closeRecovery}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeRecovery}
              disabled={recoveryBusy}
            >
              暂不激活
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void activateInstallation()}
              disabled={
                !canActivateInstallation ||
                recoveryBusy ||
                !recoveryConfirmed ||
                recoveryReason.trim() === ""
              }
            >
              激活为可写模式
            </button>
          </>
        }
      >
        {canReadRecoveryHealth && (
          <>
            {recoveryHealthLoading && <SkeletonRows rows={2} label="正在读取实例状态" />}
            {recoveryHealth && (
              <Facts
                rows={[
                  ["状态", recoveryFact("status")],
                  ["模式", recoveryFact("mode")],
                  ["安装 ID", recoveryFact("installation_id")],
                  ["Schema 版本", recoveryFact("schema_version")],
                  ["服务版本", recoveryFact("version")],
                  ["存储故障", recoveryFact("storage_fault")],
                ]}
              />
            )}
            <Alert message={recoveryHealthError} />
          </>
        )}
        <p className="modal__hint">
          恢复副本默认以只读方式打开，防止在核对现场前误写；退出只读模式会连同确认依据记入审计日志。
        </p>
        {!canActivateInstallation && (
          <p className="modal__hint">当前客户端未接入激活接口，暂时无法在这里退出恢复只读模式。</p>
        )}
        <CheckField
          label="我已核对恢复副本状态，确认退出恢复只读模式"
          checked={recoveryConfirmed}
          onChange={setRecoveryConfirmed}
          disabled={recoveryBusy}
        />
        <Field
          label="确认依据"
          info={{
            summary: "说明为什么确认恢复副本状态无误；退出恢复只读模式时，这段依据会随操作记入审计日志。",
            constraints: ["必填", "只随本次激活请求提交，不写入页面存储。"],
            examples: [{ label: "恢复副本核对", value: "已核对恢复副本数据完整，确认退出只读模式" }],
          }}
        >
          <TextInput
            aria-label="确认依据"
            value={recoveryReason}
            onChange={(ev) => setRecoveryReason(ev.target.value)}
            placeholder="例如：已核对恢复副本数据完整，可重新接管写入"
            disabled={recoveryBusy}
          />
        </Field>
        <Alert message={recoveryError} />
      </ModalDialog>
      <ShortcutHelpDialog open={helpOpen} onClose={() => setHelpOpen(false)} />
      <ToastHost />
      </div>
    </EventBusProvider>
  );
}

// ------------------------------------------------- 跳到主内容（skip link，#71 / P2-10）

// styles.css 不在本单的文件边界内：平时视觉隐藏、键盘聚焦时浮到左上角的样式用内联
// style 按 focus 状态切换。href 指向 <main id="workspace-content" tabIndex={-1}>。
const SKIP_LINK_HIDDEN_STYLE: CSSProperties = {
  position: "absolute",
  left: "-9999px",
  top: "auto",
  width: "1px",
  height: "1px",
  overflow: "hidden",
  whiteSpace: "nowrap",
};

const SKIP_LINK_FOCUSED_STYLE: CSSProperties = {
  position: "fixed",
  left: "12px",
  top: "12px",
  zIndex: 200,
  width: "auto",
  height: "auto",
  padding: "8px 12px",
  borderRadius: "4px",
  border: "1px solid var(--fact-action)",
  background: "var(--surface-card)",
  color: "var(--text-primary)",
  fontSize: "13px",
  fontWeight: 600,
  textDecoration: "none",
  whiteSpace: "nowrap",
};

/**
 * SkipLink 是外壳最前的「跳到主内容」链接：只有键盘聚焦（或点中）时才可见。
 * 点击 / 回车不写 hash（外壳路由挂在查询参数上），直接把焦点交给 main。
 */
function SkipLink(): JSX.Element {
  const [focused, setFocused] = useState(false);
  return (
    <a
      className="skip-link"
      href="#workspace-content"
      style={focused ? SKIP_LINK_FOCUSED_STYLE : SKIP_LINK_HIDDEN_STYLE}
      onFocus={() => setFocused(true)}
      onBlur={() => setFocused(false)}
      onClick={(event) => {
        event.preventDefault();
        const target = typeof document !== "undefined" ? document.getElementById("workspace-content") : null;
        if (target && typeof target.focus === "function") target.focus();
      }}
    >
      跳到主内容
    </a>
  );
}

// ------------------------------------------------- 顶栏同步刻度（事件流连接状态）

const SYNC_MODE_VIEW: Record<EventStreamMode, { tick: string; label: string; title: string }> = {
  live: { tick: "tick--ok", label: "实时", title: "业务事件流实时连接中" },
  reconnecting: { tick: "tick--pending", label: "重连中", title: "实时流重连中，已自动降级增量轮询" },
  polling: { tick: "tick--readonly", label: "轮询", title: "增量轮询同步中" },
};

/**
 * SyncModeBadge 是顶栏的只读同步刻度：live 实时 / polling 轮询 / reconnecting 重连中。
 * role="status"（隐含 aria-live="polite"）：实时 → 重连中 / 轮询 的变化会被读屏播报（#71 / P2-09）。
 */
function SyncModeBadge(): JSX.Element {
  const mode = useEventStreamMode();
  const view = SYNC_MODE_VIEW[mode];
  return (
    <span className="badge" role="status" data-sync-mode={mode} title={view.title}>
      <span className={`tick ${view.tick}`} aria-hidden="true" style={{ marginRight: 0, transform: "none" }} />
      {view.label}
    </span>
  );
}
