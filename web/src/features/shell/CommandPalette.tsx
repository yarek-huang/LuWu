// ⌘K 命令与跳转面板：一个输入框里同时搜页面、项目、活跃对象（任务 / 待处理
// 阻塞 / 终端会话 / Bot）与快捷动作。
//
// 打开时并行读取一次所需数据（全都有能力守卫与静默降级），任务与 Bot 跨全部
// 项目读取，meta 标明所属项目名；搜索词按空白拆成多关键词，全部命中才保留。
// ArrowUp / ArrowDown 移动高亮，Enter 立即执行，Escape 关闭并把焦点还给
// 打开前的元素。执行过的对象跳转项记入 localStorage 的最近访问（MRU），搜索词
// 为空时在列表最上方优先展示「最近访问」分组。调色板不监听终端里的按键：
// 可写终端的输入永远归终端程序。

import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import type {
  BotView,
  InboxItem,
  LuWuClient,
  NodeView,
  ProjectView,
  TaskView,
  TerminalSessionView,
} from "../../api/client";
import type { Route } from "../../App";
import { shortEntityId, type ThemeMode } from "../ui/controls";

export type CommandPaletteProps = {
  client: LuWuClient;
  open: boolean;
  onClose: () => void;
  projects: ProjectView[];
  activeProjectId: string;
  pendingCount: number;
  themeMode: ThemeMode;
  collapsed: boolean;
  onNavigate: (route: Route, projectId?: string) => void;
  onSwitchProject: (projectId: string) => void;
  onQuickCreateProject: () => void;
  onThemeChange: (mode: ThemeMode) => void;
  onToggleSidebar: () => void;
};

type PaletteItem = {
  id: string;
  group: string;
  label: string;
  meta?: string;
  keywords?: string;
  /** 执行后保持面板打开（切换主题、折叠侧栏这类不跳页的动作）。 */
  keepOpen?: boolean;
  run: () => void;
};

const GROUP_VIEW = "视图与项目";
const GROUP_OBJECT = "活跃对象";
const GROUP_ACTION = "快捷动作";
const GROUP_RECENT = "最近访问";

const RECENT_STORAGE_KEY = "luwu.cmdkRecent";
const RECENT_LIMIT = 5;

type ProjectTask = { task: TaskView; projectId: string };
type ProjectBot = { bot: BotView; projectId: string };

type PaletteData = {
  inboxItems: InboxItem[];
  nodes: NodeView[];
  sessions: TerminalSessionView[];
  tasks: ProjectTask[];
  bots: ProjectBot[];
  /** 项目 id → 项目名：跨项目条目的 meta 用它标出所属项目。 */
  projectNames: Record<string, string>;
};

const EMPTY_DATA: PaletteData = {
  inboxItems: [],
  nodes: [],
  sessions: [],
  tasks: [],
  bots: [],
  projectNames: {},
};

// readRecentIds 读取最近访问的对象跳转 id 列表（最多 5 条、已去重）。
// localStorage 不可用（隐私模式、配额受限）时静默退回空列表。
function readRecentIds(): string[] {
  if (typeof window === "undefined") return [];
  try {
    const raw = window.localStorage.getItem(RECENT_STORAGE_KEY);
    if (!raw) return [];
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    const ids: string[] = [];
    for (const value of parsed) {
      if (typeof value !== "string" || value === "" || ids.includes(value)) continue;
      ids.push(value);
      if (ids.length >= RECENT_LIMIT) break;
    }
    return ids;
  } catch {
    return [];
  }
}

// rememberRecentId 只在用户真正执行了某条非 keepOpen 命令时调用：
// 把该 id 置顶，去重并截到最近 5 条，写回 localStorage 同样带 try/catch。
function rememberRecentId(id: string): string[] {
  const next = [id, ...readRecentIds().filter((existing) => existing !== id)].slice(0, RECENT_LIMIT);
  if (typeof window !== "undefined") {
    try {
      window.localStorage.setItem(RECENT_STORAGE_KEY, JSON.stringify(next));
    } catch {
      // 写不进存储也不影响本次跳转与当前会话内的最近访问。
    }
  }
  return next;
}

async function safeArray<T>(fn: (() => Promise<T[]> | undefined) | undefined): Promise<T[]> {
  if (typeof fn !== "function") return [];
  try {
    const list = await fn();
    return Array.isArray(list) ? list : [];
  } catch {
    return [];
  }
}

export function CommandPalette(props: CommandPaletteProps): JSX.Element | null {
  const {
    client,
    open,
    projects,
    activeProjectId,
    pendingCount,
    themeMode,
    collapsed,
  } = props;

  const [query, setQuery] = useState("");
  const [activeIndex, setActiveIndex] = useState(0);
  const [data, setData] = useState<PaletteData>(EMPTY_DATA);
  const [loading, setLoading] = useState(false);
  const [recentIds, setRecentIds] = useState<string[]>([]);
  const inputRef = useRef<HTMLInputElement>(null);
  const requestRef = useRef(0);
  const propsRef = useRef(props);
  propsRef.current = props;

  // 打开时清空关键词、回到第一项，并读取最近访问记忆（只读，不写存储）；
  // 关闭时作废在途读取。
  useEffect(() => {
    if (!open) {
      requestRef.current += 1;
      return;
    }
    setQuery("");
    setActiveIndex(0);
    setRecentIds(readRecentIds());
    const previous = typeof document !== "undefined" ? (document.activeElement as HTMLElement | null) : null;
    const node = inputRef.current;
    if (node && typeof node.focus === "function") node.focus();
    return () => {
      if (previous && previous.isConnected !== false && typeof previous.focus === "function") {
        try {
          previous.focus();
        } catch {
          // 原来的焦点元素已经不在了也不影响面板关闭。
        }
      }
    };
  }, [open]);

  // 打开时并行读取活跃对象（替身客户端缺方法或报错都降级为空）。
  // 任务与 Bot 跨全部项目读取；没有项目列表时退回当前项目，保持向后兼容。
  useEffect(() => {
    if (!open) return;
    const ticket = ++requestRef.current;
    setLoading(true);
    const projectNames: Record<string, string> = {};
    for (const project of projects) projectNames[project.id] = project.name;
    const targetProjectIds =
      projects.length > 0
        ? projects.map((project) => project.id)
        : activeProjectId
          ? [activeProjectId]
          : [];
    void (async () => {
      const [inboxItems, nodes, sessions, taskLists, botLists] = await Promise.all([
        (async (): Promise<InboxItem[]> => {
          if (typeof client.inbox !== "function") return [];
          try {
            const page = await client.inbox();
            return Array.isArray(page?.items) ? page.items : [];
          } catch {
            return [];
          }
        })(),
        safeArray<NodeView>(() => (typeof client.listNodes === "function" ? client.listNodes() : undefined)),
        safeArray<TerminalSessionView>(() =>
          typeof client.listTerminalSessions === "function" ? client.listTerminalSessions() : undefined,
        ),
        Promise.all(
          targetProjectIds.map((projectId) =>
            safeArray<TaskView>(() =>
              typeof client.listTasks === "function" ? client.listTasks(projectId) : undefined,
            ),
          ),
        ),
        Promise.all(
          targetProjectIds.map((projectId) =>
            safeArray<BotView>(() =>
              typeof client.listBots === "function" ? client.listBots(projectId) : undefined,
            ),
          ),
        ),
      ]);
      if (ticket !== requestRef.current) return;
      const taskSeen = new Set<string>();
      const tasks: ProjectTask[] = [];
      taskLists.forEach((list, index) => {
        const projectId = targetProjectIds[index] ?? "";
        for (const task of list) {
          if (!task || typeof task.id !== "string" || taskSeen.has(task.id)) continue;
          taskSeen.add(task.id);
          tasks.push({ task, projectId });
        }
      });
      const botSeen = new Set<string>();
      const bots: ProjectBot[] = [];
      botLists.forEach((list, index) => {
        const projectId = targetProjectIds[index] ?? "";
        for (const bot of list) {
          if (!bot || typeof bot.id !== "string" || botSeen.has(bot.id)) continue;
          botSeen.add(bot.id);
          bots.push({ bot, projectId });
        }
      });
      setData({ inboxItems, nodes, sessions, tasks, bots, projectNames });
      setLoading(false);
    })();
  }, [open, client, activeProjectId, projects]);

  // Escape 关闭：可写终端里的 Escape 归终端程序，绝不在这里拦截。
  useEffect(() => {
    if (!open) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      const target = event.target as HTMLElement | null;
      if (target && typeof target.closest === "function" && target.closest(".terminal--writable")) return;
      event.stopPropagation();
      propsRef.current.onClose();
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, [open]);

  const items = useMemo<PaletteItem[]>(() => {
    const list: PaletteItem[] = [];
    const navigate = (route: Route, projectId?: string) => () => propsRef.current.onNavigate(route, projectId);

    // 视图与项目跳转
    list.push({
      id: "view:inbox",
      group: GROUP_VIEW,
      label: "去收件箱",
      meta: pendingCount > 0 ? `待处理 ${pendingCount} 条` : "待处理",
      keywords: "inbox 收件箱 待处理 阻塞",
      run: navigate({ name: "inbox" }),
    });
    list.push({
      id: "view:nodes",
      group: GROUP_VIEW,
      label: "去节点",
      meta: "节点",
      keywords: "nodes 节点 机器 执行节点",
      run: navigate({ name: "nodes" }),
    });
    list.push({
      id: "view:terminals",
      group: GROUP_VIEW,
      label: "去终端",
      meta: "终端",
      keywords: "terminals 终端 会话",
      run: navigate({ name: "terminals" }),
    });
    list.push({
      id: "view:projects",
      group: GROUP_VIEW,
      label: "去项目",
      meta: "项目",
      keywords: "projects 项目 管理",
      run: navigate({ name: "projects" }),
    });
    if (activeProjectId) {
      list.push({
        id: "project:repos",
        group: GROUP_VIEW,
        label: "当前项目 · 逻辑仓库",
        meta: shortEntityId(activeProjectId),
        keywords: "repos 逻辑仓库 仓库",
        run: navigate({ name: "projects", tab: "repos" }),
      });
      list.push({
        id: "project:bindings",
        group: GROUP_VIEW,
        label: "当前项目 · 仓库绑定",
        meta: shortEntityId(activeProjectId),
        keywords: "bindings 仓库绑定 绑定 路径",
        run: navigate({ name: "projects", tab: "bindings" }),
      });
      list.push({
        id: "project:bots",
        group: GROUP_VIEW,
        label: "当前项目 · Bot 成员",
        meta: shortEntityId(activeProjectId),
        keywords: "bots bot 成员",
        run: navigate({ name: "projects", tab: "bots" }),
      });
    }
    for (const project of projects) {
      list.push({
        id: `switch-project:${project.id}`,
        group: GROUP_VIEW,
        label: `切换到项目 ${project.name}`,
        meta: shortEntityId(project.id),
        keywords: `project ${project.id} 项目 切换`,
        run: () => propsRef.current.onSwitchProject(project.id),
      });
    }

    // 活跃对象直达：任务与 Bot 覆盖全部项目，meta 标明所属项目，
    // 执行时带上项目 id，由外壳同步切换当前项目空间。
    for (const { task, projectId } of data.tasks) {
      const ownerProjectId = task.project_id || projectId;
      const projectName = data.projectNames[ownerProjectId] ?? data.projectNames[projectId] ?? "";
      list.push({
        id: `task:${task.id}`,
        group: GROUP_OBJECT,
        label: `任务 · ${task.title}`,
        meta: projectName ? `${projectName} · ${task.id}` : task.id,
        keywords: `${task.id} ${task.goal ?? ""} task 任务 ${projectName}`,
        run: navigate({ name: "task", taskId: task.id }, ownerProjectId || undefined),
      });
    }
    for (const { bot, projectId } of data.bots) {
      const ownerProjectId = bot.project_id || projectId;
      const projectName = data.projectNames[ownerProjectId] ?? data.projectNames[projectId] ?? "";
      const config = bot.current_version?.config;
      const toolName = config?.tool?.name ?? "";
      const role = config?.role ?? "";
      list.push({
        id: `bot:${bot.id}`,
        group: GROUP_OBJECT,
        label: `Bot · ${bot.name}`,
        meta: [projectName, toolName || shortEntityId(bot.id)].filter(Boolean).join(" · "),
        keywords: `${bot.id} ${role} ${toolName} bot 成员 ${projectName}`.trim(),
        run: navigate({ name: "projects", tab: "bots" }, ownerProjectId || undefined),
      });
    }
    for (const item of data.inboxItems) {
      const taskId = item.session.task_id;
      list.push({
        id: `block:${item.block.block_id}`,
        group: GROUP_OBJECT,
        label: `待处理 · ${item.block.kind}`,
        meta: item.session.display_name,
        keywords: `${item.block.block_id} ${item.block.detail ?? ""} 阻塞 待处理`,
        run: taskId
          ? navigate({ name: "task", taskId, sessionId: item.block.session_id })
          : navigate({ name: "inbox" }),
      });
    }
    for (const session of data.sessions) {
      const taskId = session.binding?.task_id;
      list.push({
        id: `session:${session.session_id}`,
        group: GROUP_OBJECT,
        label: `终端 · ${session.display_name}`,
        meta: session.session_id,
        keywords: `${session.session_id} ${session.node_label ?? ""} 终端 会话`,
        run: taskId
          ? navigate({ name: "task", taskId, sessionId: session.session_id })
          : navigate({ name: "terminals" }),
      });
    }
    for (const node of data.nodes) {
      list.push({
        id: `node:${node.id}`,
        group: GROUP_OBJECT,
        label: `节点 · ${node.display_name}`,
        meta: node.id,
        keywords: `${node.id} 节点 ${node.os}`,
        run: navigate({ name: "nodes" }),
      });
    }

    // 快捷动作
    list.push({
      id: "action:new-project",
      group: GROUP_ACTION,
      label: "快速新建项目",
      meta: "action",
      keywords: "create project 新建 项目",
      run: () => propsRef.current.onQuickCreateProject(),
    });
    const themes: { mode: ThemeMode; label: string }[] = [
      { mode: "light", label: "切换主题 · 亮色" },
      { mode: "dark", label: "切换主题 · 暗色" },
      { mode: "system", label: "切换主题 · 跟随系统" },
    ];
    for (const theme of themes) {
      list.push({
        id: `action:theme:${theme.mode}`,
        group: GROUP_ACTION,
        label: theme.label,
        meta: theme.mode === themeMode ? "当前" : "外观主题",
        keywords: `theme 主题 ${theme.mode} ${theme.label}`,
        keepOpen: true,
        run: () => propsRef.current.onThemeChange(theme.mode),
      });
    }
    list.push({
      id: "action:toggle-sidebar",
      group: GROUP_ACTION,
      label: collapsed ? "展开侧边栏" : "折叠侧边栏",
      meta: "⌘B",
      keywords: "sidebar 侧边栏 折叠 展开 切换",
      keepOpen: true,
      run: () => propsRef.current.onToggleSidebar(),
    });

    return list;
  }, [activeProjectId, collapsed, data, pendingCount, projects, themeMode]);

  const normalizedQuery = query.trim().toLowerCase();
  // 多关键词匹配：按空白拆成多个 token，全部命中 haystack 才保留。
  const filtered = useMemo(() => {
    const tokens = normalizedQuery.split(/\s+/).filter(Boolean);
    if (tokens.length === 0) return items;
    return items.filter((item) => {
      const haystack = `${item.label} ${item.meta ?? ""} ${item.group} ${item.keywords ?? ""}`.toLowerCase();
      return tokens.every((token) => haystack.includes(token));
    });
  }, [items, normalizedQuery]);

  // 最近访问（MRU）：只在搜索词为空时、把当前仍存在的最近执行项放到列表最上方。
  const recentItems = useMemo(() => {
    if (normalizedQuery !== "") return [];
    const byId = new Map<string, PaletteItem>();
    for (const item of items) {
      if (!byId.has(item.id)) byId.set(item.id, item);
    }
    const out: PaletteItem[] = [];
    for (const id of recentIds) {
      const item = byId.get(id);
      if (item) out.push(item);
    }
    return out;
  }, [items, normalizedQuery, recentIds]);

  type DisplayEntry = { item: PaletteItem; index: number; key: string };
  const flatEntries: DisplayEntry[] = [];
  const groups: { name: string; entries: DisplayEntry[] }[] = [];
  let nextIndex = 0;
  if (recentItems.length > 0) {
    const entries = recentItems.map((item) => {
      // key 加 recent: 前缀，避免与下方原分组里同一 item.id 冲突。
      const entry: DisplayEntry = { item, index: nextIndex++, key: `recent:${item.id}` };
      flatEntries.push(entry);
      return entry;
    });
    groups.push({ name: GROUP_RECENT, entries });
  }
  for (const item of filtered) {
    const entry: DisplayEntry = { item, index: nextIndex++, key: item.id };
    flatEntries.push(entry);
    const last = groups[groups.length - 1];
    if (last && last.name === item.group) {
      last.entries.push(entry);
    } else {
      groups.push({ name: item.group, entries: [entry] });
    }
  }

  const clampedActive = flatEntries.length === 0 ? 0 : Math.min(activeIndex, flatEntries.length - 1);

  const runItem = useCallback((item: PaletteItem) => {
    item.run();
    if (!item.keepOpen) {
      // 只有真正执行了跳转项才写最近访问记忆；仅打开或 mount 不写 localStorage。
      setRecentIds(rememberRecentId(item.id));
      propsRef.current.onClose();
    }
  }, []);

  if (!open) return null;

  const onInputKeyDown = (event: React.KeyboardEvent<HTMLInputElement>) => {
    // 中文输入法合成期间的 Enter / 方向键属于候选词选择，不能误触发命令跳转。
    if (event.nativeEvent.isComposing || event.keyCode === 229) return;
    if (event.key === "ArrowDown") {
      event.preventDefault();
      if (flatEntries.length === 0) return;
      setActiveIndex((index) => (Math.min(index, flatEntries.length - 1) + 1) % flatEntries.length);
      return;
    }
    if (event.key === "ArrowUp") {
      event.preventDefault();
      if (flatEntries.length === 0) return;
      setActiveIndex((index) => (Math.min(index, flatEntries.length - 1) - 1 + flatEntries.length) % flatEntries.length);
      return;
    }
    if (event.key === "Enter") {
      event.preventDefault();
      const entry = flatEntries[clampedActive];
      if (entry) runItem(entry.item);
      return;
    }
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      propsRef.current.onClose();
    }
  };

  return (
    <div
      className="cmdk-backdrop"
      role="presentation"
      onMouseDown={(event) => {
        if (event.target === event.currentTarget) props.onClose();
      }}
    >
      <div
        className="cmdk"
        role="dialog"
        aria-modal="true"
        aria-label="命令面板"
        onKeyDown={(event) => {
          // 焦点在对话框内其他元素时也保证 Escape 能关闭（可写终端除外）。
          if (event.key !== "Escape") return;
          const target = event.target as HTMLElement | null;
          if (target && typeof target.closest === "function" && target.closest(".terminal--writable")) return;
          event.stopPropagation();
          props.onClose();
        }}
      >
        <input
          ref={inputRef}
          className="cmdk__input"
          type="text"
          aria-label="搜索与命令"
          aria-controls="cmdk-list"
          placeholder="搜索页面、项目、任务、终端或命令……"
          value={query}
          autoComplete="off"
          spellCheck={false}
          onChange={(event) => {
            setQuery(event.target.value);
            setActiveIndex(0);
          }}
          onKeyDown={onInputKeyDown}
        />
        <div className="cmdk__list" id="cmdk-list" role="listbox" aria-label="命令结果">
          {flatEntries.length === 0 && (
            <p className="cmdk__empty">{loading ? "正在读取……" : `没有匹配「${query.trim()}」的结果`}</p>
          )}
          {groups.map((group) => (
            <div className="cmdk__group" role="group" aria-label={group.name} key={group.name}>
              <div className="cmdk__group-title" aria-hidden="true">
                {group.name}
              </div>
              {group.entries.map(({ item, index, key }) => {
                const active = index === clampedActive;
                return (
                  <button
                    key={key}
                    type="button"
                    role="option"
                    aria-selected={active}
                    className={`cmdk__item${active ? " cmdk__item--active" : ""}`}
                    onMouseEnter={() => setActiveIndex(index)}
                    onClick={() => runItem(item)}
                  >
                    <span className="cmdk__label">{item.label}</span>
                    {item.meta && <span className="cmdk__meta">{item.meta}</span>}
                  </button>
                );
              })}
            </div>
          ))}
        </div>
      </div>
    </div>
  );
}
