// 项目页：主从双栏工作台（左列项目清单，右列项目详情三子页签），
// 新建 / 改名走模态框，登记仓库 / 绑定 / Bot 走弹窗或分组抽屉，首屏不再铺开 11 个字段的表单墙。
//
// 两条与后端一致的口径：
//   * 改名与新增 Bot 版本都要带页面读到的修订（If-Match），服务端不认盲写；
//   * Bot 的改动永远是新增一个不可变版本，不原地改写已有版本。

import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type ReactNode,
} from "react";

import type {
  BindingView,
  BotConfigView,
  BotView,
  GitHostScanResult,
  LuWuClient,
  MaterialView,
  NodeView,
  ProjectView,
  ProvisionJobView,
  RemoteRefView,
  RepositoryAliasView,
  RepositoryView,
} from "../../api/client";
import { CredentialPicker, type CredentialPickerMode } from "../credentials/CredentialPicker";
import { CredentialsManagerDrawer } from "../credentials/CredentialsManagerDrawer";
import { EntityPeekDrawer, type PeekTarget } from "../peek/EntityPeekDrawer";
import {
  Alert,
  CheckField,
  ConfirmDialog,
  CopyButton,
  Drawer,
  EntityChip,
  Facts,
  Field,
  ModalDialog,
  SegmentedTabs,
  Select,
  TextArea,
  TextInput,
  describeError,
  formatTime,
  handleSelectableRowClick,
  handleSelectableRowKeyDown,
  useAction,
  type InfoContent,
} from "../ui/controls";
import { IconCheck, IconEye, IconFolder, IconKey, IconPlus, IconServer } from "../ui/icons";
import {
  ProvisionJobPanel,
  hasClientMethod,
  isProvisionJobActive,
  isProvisionJobSucceeded,
  useProvisionJobPoll,
} from "../ui/provision";

export type ProjectsPageProps = {
  client: LuWuClient;
  /** 从项目跳到任务页时带上这个项目的 id。 */
  onOpenTasks?: (projectId: string) => void;
  /** 外壳里当前选中的项目：配合 initialTab 打开时自动选中它。 */
  activeProjectId?: string;
  /** 从侧栏子入口进来时直接落到对应子页签（逻辑仓库 / 仓库绑定 / Bot 成员 / 项目材料）。 */
  initialTab?: string;
  /** 用户在本页选中某个项目时通知外壳记住。 */
  onSelectProject?: (projectId: string) => void;
  /** 项目列表发生写操作（新建 / 改名）后通知外壳刷新。 */
  onProjectsChanged?: () => void;
};

// 版式只用既有设计系统的类，个别排布（工具栏、分组栅格）就近用内联样式，
// 不改 styles.css（与并行 #51 零文件交集）。
const TOOLBAR: CSSProperties = { display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" };
const FORM_STACK: CSSProperties = { display: "flex", flexDirection: "column", gap: 12 };
const GROUP_GRID: CSSProperties = {
  display: "grid",
  gridTemplateColumns: "repeat(auto-fit, minmax(190px, 1fr))",
  gap: "10px 12px",
};
const GROUP_LEGEND: CSSProperties = { padding: "0 4px", fontWeight: 600, color: "var(--text-primary)" };
const COPY_ROW: CSSProperties = { display: "inline-flex", alignItems: "center", gap: 6, flexWrap: "wrap" };
const ALIAS_LIST: CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 4,
  listStyle: "none",
  margin: "4px 0 0",
  padding: 0,
};
const ALIAS_ROW: CSSProperties = { display: "inline-flex", alignItems: "center", gap: 6, flexWrap: "wrap" };

/** CopyableValue 把一段等宽文本与它的一键复制按钮并排放在一起；文本原样保留。 */
function CopyableValue(props: { value: string; label: string; children?: ReactNode }): JSX.Element {
  return (
    <span style={COPY_ROW}>
      <span className="mono">{props.children ?? props.value}</span>
      <CopyButton value={props.value} label={props.label} />
    </span>
  );
}

// 表单字段的填写说明（Issue #57）：口径以 docs/usage/project.md 与 docs/usage/bot.md 为准。
const PROJECT_NAME_INFO: InfoContent = {
  summary: "项目是任务与仓库的归属，名字用来在项目列表里辨认它。",
  examples: [{ value: "LuWu 控制面" }],
};

const PROJECT_RENAME_INFO: InfoContent = {
  summary: "改名会带上页面读到的修订（If-Match）防覆盖：别人先改了会提示修订冲突，而不是盖掉对方。",
};

const REPO_KEY_INFO: InfoContent = {
  summary: "逻辑仓库的标识，同一项目内唯一，建议用小写短横线。",
  constraints: ["同一项目内唯一", "建议小写短横线"],
  examples: [{ value: "luwu-core" }],
};

const REPO_BASELINE_INFO: InfoContent = {
  summary: "仓库的默认基线，可留空；留空表示暂不指定基线，保存时不做任何补全。",
  constraints: ["完整 Git 提交 ID（40 位十六进制）"],
  examples: [{ label: "40 位提交 ID", value: "0123456789abcdef0123456789abcdef01234567" }],
};

const REPO_TRUSTED_REMOTE_INFO: InfoContent = {
  summary:
    "可选的默认远程来源：登记后分发到节点时可直接点选这个地址，不必每次手敲；同一个物理仓库的其它可信地址可以之后用「添加远程来源」补登。",
  examples: [
    { label: "SSH 地址", value: "git@github.com:org/luwu.git" },
    { label: "HTTPS 地址", value: "https://github.com/org/luwu.git" },
  ],
};

const REPO_ALIAS_REMOTE_INFO: InfoContent = {
  summary:
    "这条逻辑仓库的另一个可信远程来源（例如换了域名或镜像地址）；经确认的地址会出现在仓库行与分发抽屉的快捷选项里。",
  constraints: ["不含空白或控制字符，不能在地址里写用户名、口令或查询参数"],
  examples: [{ label: "SSH 地址", value: "git@github.com:org/luwu.git" }],
};

const BINDING_REPO_INFO: InfoContent = {
  summary: "要绑定到这个节点上的逻辑仓库；同一逻辑仓库可在多个节点各有一份副本。",
};

const BINDING_NODE_INFO: InfoContent = {
  summary: "绑定落在哪个节点上；同一节点上的重复占用会被拒绝。",
};

const BINDING_PATH_INFO: InfoContent = {
  summary: "该逻辑仓库在节点上的目录，必须在节点的允许根目录内，同一节点不重复占用。",
  examples: [{ label: "Linux", value: "/srv/luwu/core" }],
};

const CONFIRM_HEAD_INFO: InfoContent = {
  summary: "人工核对得到的完整提交 ID，不是节点自报；确认后绑定进入已确认态。",
  constraints: ["40 位或 64 位十六进制提交 ID"],
  examples: [{ label: "40 位提交 ID", value: "0123456789abcdef0123456789abcdef01234567" }],
};

const CONFIRM_DIRTY_INFO: InfoContent = {
  summary: "如实登记工作区是否有未提交改动，供预检与交付判断。",
};

// 分发到节点（Issue #60）：字段说明与后端 /distributions 的入参一一对应。
const DIST_NODE_INFO: InfoContent = {
  summary: "分发到哪个节点：该节点上会准备一份这个逻辑仓库的副本，并形成一条待人工确认的绑定。",
};

const DIST_PATH_INFO: InfoContent = {
  summary: "逻辑仓库在这个节点上的目录，必须在节点的允许根目录内，同一节点不重复占用。",
  examples: [
    { label: "Linux", value: "/srv/luwu/core" },
    { label: "macOS", value: "/Users/you/work/core" },
  ],
};

const DIST_REMOTE_INFO: InfoContent = {
  summary:
    "远程来源：分发时从这个地址取仓库内容。支持公开 / 私有 HTTPS、SSH，以及服务端用 --git-http-allow-host 精确放行的内网 HTTP；离线来源填托管目录 sources/ 下的仓库绝对路径。",
  constraints: [
    "不含空白或控制字符，不能在地址里写用户名、口令或查询参数",
    "明文 HTTP 仅在服务端白名单放行时可用：凭据与代码将明文传输，仅限受信任内网",
  ],
  examples: [
    { label: "SSH 地址", value: "git@github.com:org/luwu.git" },
    { label: "HTTPS 地址", value: "https://example.invalid/org/luwu.git" },
    { label: "内网 HTTP", value: "http://git.internal:8080/org/luwu.git" },
  ],
};

const DIST_REF_INFO: InfoContent = {
  summary:
    "要取的分支、标签或提交。分发结果以节点上实际观测到的 HEAD 为准，不按这里的字面值当结论。",
  examples: [
    { label: "分支", value: "main" },
    { label: "提交", value: "0123456789abcdef0123456789abcdef01234567" },
  ],
};

const DIST_CREDENTIAL_INFO: InfoContent = {
  summary:
    "访问远程来源用的凭据引用，只填文件名或 agent，绝不粘贴凭据正文。SSH 填 agent 或托管目录 keys/ 下的密钥文件名；私有 HTTPS（及白名单内网 HTTP）填托管目录 tokens/ 下的令牌文件名（文件第 1 行用户名、第 2 行令牌，权限 0600）；公开 HTTPS 与离线来源留空。",
  constraints: [
    "只填引用名，绝不粘贴密钥、口令或令牌正文",
    "SSH：agent，或 keys/ 下的文件名（如 deploy_key）",
    "私有 HTTPS / 白名单 HTTP：tokens/ 下的文件名（如 github_ro）",
    "公开 HTTPS / 离线来源：留空",
  ],
  examples: [
    { label: "SSH 密钥", value: "deploy_key" },
    { label: "SSH agent", value: "agent" },
    { label: "HTTPS 令牌", value: "github_ro" },
  ],
};

const BOT_NAME_INFO: InfoContent = {
  summary: "Agent 预设在项目里的显示名。",
  examples: [{ value: "通用开发 · pi" }],
};

const BOT_CONCURRENCY_INFO: InfoContent = {
  summary: "同一个预设同时派发的执行数上限，默认 1。",
  constraints: ["正整数"],
  examples: [{ value: "1" }],
};

const BOT_ROLE_INFO: InfoContent = {
  summary: "预设承担的角色，会写进装配上下文。",
  examples: [{ value: "通用开发工程师" }],
};

const BOT_SOUL_INFO: InfoContent = {
  summary: "写进每次任务上下文的行为设定（Soul），多行 Markdown，原名「约定」，可留空。",
  examples: [
    {
      label: "Markdown 示例",
      value: "## 做事原则\n- 先读懂任务与验收标准，再动手",
    },
  ],
};

const BOT_TOOL_INFO: InfoContent = {
  summary: "预设使用的编程工具；只列已确认机器上实际探测到的可用工具。",
  constraints: [
    "只列可信能力快照里 available=true 的工具",
    "仅填写工具名，不写启动参数；派活的目标节点也必须装着这个工具",
  ],
};

const BOT_ALLOWED_TOOLS_INFO: InfoContent = {
  summary: "允许这个预设选用的工具清单，逗号分隔；留空时按工具名填入。",
  constraints: ["只能在其内选用"],
};

const BOT_SCOPE_INFO: InfoContent = {
  summary: "预设可改动的仓库相对路径，逗号分隔。",
  examples: [{ value: "." }, { value: "src, web" }],
};

const BOT_COST_INFO: InfoContent = {
  summary: "执行成本的来源；无法确认时选「未知」，不会记成零成本。",
};

const BOT_MAX_CONCURRENCY_EDIT_INFO: InfoContent = {
  summary: "调整并发名额上限只影响之后的新派发；已经占用名额的执行会继续占用，直到它们结束或被确认释放。",
  constraints: ["正整数，至少为 1"],
  examples: [{ value: "1" }],
};

// 项目材料（Issue #68）：字段说明口径与 /projects/{id}/materials 接口一致。
const MATERIAL_NAME_INFO: InfoContent = {
  summary: "材料在本项目内的显示名，同一项目内不能重名。",
  constraints: ["同一项目内唯一"],
  examples: [{ label: "设计约定", value: "接口约定" }],
};

const MATERIAL_SCOPE_INFO: InfoContent = {
  summary: "材料的使用边界：项目共用、仅供某个 Bot 使用，或仅供某条任务使用。",
  examples: [{ value: "project" }, { value: "bot" }, { value: "task" }],
};

const MATERIAL_SENSITIVITY_INFO: InfoContent = {
  summary: "敏感材料不会默认进入上下文：每个版本都要单独授予读取授权，授权不会自动延续到新版本。",
  constraints: ["普通：默认可用", "敏感：逐版本显式授权"],
};

const MATERIAL_SOURCE_REF_INFO: InfoContent = {
  summary: "材料出处的引用（例如设计文档路径或链接），只作记录，可为空。",
};

const MATERIAL_CONTENT_INFO: InfoContent = {
  summary: "材料正文会存进服务端本地 blob，接口不会再把正文回传；页面只显示摘要与字节数。",
};

const MATERIAL_NOTE_INFO: InfoContent = {
  summary: "只作记录的备注，可留空。",
};

const MATERIAL_VERSION_CONTENT_INFO: InfoContent = {
  summary: "新版本正文会存成独立版本，旧版本与指向它的预检保持不变。",
};

const MATERIAL_AUTH_REASON_INFO: InfoContent = {
  summary: "写下授予或撤回读取授权的依据，会记入审计。",
};

type ProjectTab = "repos" | "bindings" | "bots" | "materials";

const PROJECT_TABS: readonly ProjectTab[] = ["repos", "bindings", "bots", "materials"];

function isProjectTab(value: string | undefined): value is ProjectTab {
  return value !== undefined && (PROJECT_TABS as readonly string[]).includes(value);
}

/** 一键选用 / 新建 Agent 预设时预填的 Soul 默认模板（多行 Markdown）。 */
const DEFAULT_SOUL = [
  "## 做事原则",
  "- 先读懂任务与验收标准，再动手",
  "- 改动前先跑测试，交付前说明改了什么、为什么",
  "- 遇到不确定的地方先问，不要硬猜",
].join("\n");

/** 一键选用已安装工具时自动填的默认角色。 */
const DEFAULT_PRESET_ROLE = "通用开发工程师";

/**
 * 上下文预算的三个字节数（#105）：用户不需要知情，界面不再展示任何字节输入；
 * 提交时仍按既有默认值附带，满足后端「必须为正数」的校验。
 */
const BOT_BUDGET_DEFAULTS = {
  input_limit_bytes: 200000,
  reserved_output_bytes: 40000,
  reserved_system_bytes: 20000,
} as const;

/** InstalledTool 是从已确认机器的可信能力快照汇总出来的一种已安装编程工具。 */
type InstalledTool = {
  name: string;
  version: string;
  machines: string[];
};

/** groupInstalledTools 把各机器的工具观测按工具名归组并列出可用机器（保持首次出现的顺序）。 */
function groupInstalledTools(
  observations: { tool: string; version: string; machine: string }[],
): InstalledTool[] {
  const out: InstalledTool[] = [];
  for (const obs of observations) {
    const name = obs.tool.trim();
    if (name === "") continue;
    let found = out.find((item) => item.name === name);
    if (!found) {
      found = { name, version: obs.version, machines: [] };
      out.push(found);
    }
    if (found.version === "" && obs.version !== "") found.version = obs.version;
    if (!found.machines.includes(obs.machine)) found.machines.push(obs.machine);
  }
  return out;
}

const RUNWAY_BOX: CSSProperties = {
  marginTop: 14,
  padding: "10px 12px",
  border: "1px solid var(--border-subtle)",
  borderRadius: 6,
  background: "var(--surface-card)",
};
const RUNWAY_HEAD: CSSProperties = {
  display: "flex",
  alignItems: "center",
  justifyContent: "space-between",
  gap: 8,
  flexWrap: "wrap",
};
const RUNWAY_LIST: CSSProperties = {
  listStyle: "none",
  margin: "10px 0 0",
  padding: 0,
  display: "flex",
  flexDirection: "column",
  gap: 8,
};
const RUNWAY_STEP: CSSProperties = { display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" };
const RUNWAY_STEP_LABEL: CSSProperties = { fontWeight: 600, minWidth: 76 };

// 渐进式 Bot 表单里的高级设置折叠区与工具快捷芯片。
const ADVANCED_DETAILS: CSSProperties = {
  marginTop: 10,
  padding: "8px 10px",
  border: "1px dashed var(--border-subtle)",
  borderRadius: 4,
};
const ADVANCED_SUMMARY: CSSProperties = {
  cursor: "pointer",
  fontSize: 12.5,
  fontWeight: 600,
  color: "var(--text-secondary)",
};

// Agent 预设（#105）：列表 + 详情、「更多 ▾」菜单、冷启动工具卡与 Soul 预览区。
const PRESET_LAYOUT: CSSProperties = { display: "flex", flexDirection: "column", gap: 12 };
const PRESET_DETAIL: CSSProperties = {
  padding: "10px 12px",
  border: "1px solid var(--border-subtle)",
  borderRadius: 6,
  background: "var(--surface-card)",
};
const PRESET_DETAIL_HEAD: CSSProperties = {
  display: "flex",
  alignItems: "center",
  justifyContent: "space-between",
  gap: 8,
  flexWrap: "wrap",
  marginBottom: 8,
};
const PRESET_MENU: CSSProperties = {
  position: "absolute",
  top: "100%",
  right: 0,
  zIndex: 5,
  marginTop: 4,
  minWidth: 168,
  display: "flex",
  flexDirection: "column",
  gap: 4,
  padding: 6,
  border: "1px solid var(--border-subtle)",
  borderRadius: 6,
  background: "var(--surface-card)",
  boxShadow: "0 4px 12px rgba(0, 0, 0, 0.12)",
};
const PRESET_SOUL_BOX: CSSProperties = {
  marginTop: 10,
  padding: "10px 12px",
  border: "1px solid var(--border-subtle)",
  borderRadius: 6,
  background: "var(--surface-elevated)",
};
const COLD_START_BOX: CSSProperties = {
  padding: "12px 14px",
  border: "1px dashed var(--border-subtle)",
  borderRadius: 6,
  display: "flex",
  flexDirection: "column",
  gap: 6,
};
const TOOL_CARD_GRID: CSSProperties = {
  display: "grid",
  gridTemplateColumns: "repeat(auto-fill, minmax(240px, 1fr))",
  gap: 10,
};
const TOOL_CARD: CSSProperties = {
  padding: "12px 14px",
  border: "1px solid var(--border-subtle)",
  borderRadius: 6,
  background: "var(--surface-card)",
  display: "flex",
  flexDirection: "column",
  gap: 4,
};
const SOUL_INPUT: CSSProperties = {
  width: "100%",
  minHeight: 132,
  resize: "vertical",
  fontFamily: "var(--font-mono, monospace)",
  fontSize: 12.5,
  lineHeight: 1.55,
};
const SOUL_PREVIEW: CSSProperties = {
  marginTop: 8,
  padding: "10px 12px",
  border: "1px solid var(--border-subtle)",
  borderRadius: 6,
  background: "var(--surface-elevated)",
  fontSize: 13,
};

export function ProjectsPage(props: ProjectsPageProps): JSX.Element {
  const { client } = props;
  const [projects, setProjects] = useState<ProjectView[] | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  // 只有带着子入口（initialTab）进来时才顺手选中当前项目；普通进入仍然
  // 保持「先不选中，等用户在左侧点一个项目」的既有行为。
  const [selectedId, setSelectedId] = useState<string | null>(() =>
    props.initialTab ? props.activeProjectId ?? null : null,
  );

  useEffect(() => {
    if (!props.initialTab) return;
    if (props.activeProjectId) setSelectedId(props.activeProjectId);
  }, [props.initialTab, props.activeProjectId]);
  const [filter, setFilter] = useState("");
  const [creating, setCreating] = useState(false);
  const [newName, setNewName] = useState("");
  const [renaming, setRenaming] = useState<{ id: string; name: string } | null>(null);
  // 已归档项目默认收起（#84）：默认路径只调 listProjects() 不带参，与既有列表契约一致。
  const [showArchived, setShowArchived] = useState(false);
  const [removingProject, setRemovingProject] = useState<ProjectView | null>(null);
  const create = useAction();
  const rename = useAction();
  const removeProject = useAction();

  const refresh = useCallback(async (): Promise<ProjectView[] | null> => {
    try {
      const page = showArchived ? await client.listProjects(true) : await client.listProjects();
      setProjects(page.projects);
      setLoadError(null);
      return page.projects;
    } catch (err) {
      setLoadError(describeError(err));
      return null;
    }
  }, [client, showArchived]);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  const selected = (projects ?? []).find((p) => p.id === selectedId) ?? null;
  // 生命周期入口按客户端能力出现：旧替身客户端没有 removeProject 时保持原样（#84）。
  const canArchiveProject = hasClientMethod(client, "removeProject");

  // 整行点击、行内「查看项目」与键盘切换都走这里：右侧详情跟随，同时通知外壳记住当前项目。
  const selectProject = (id: string) => {
    setSelectedId(id);
    props.onSelectProject?.(id);
  };

  const visible = useMemo(() => {
    const list = projects ?? [];
    const q = filter.trim().toLowerCase();
    if (!q) return list;
    return list.filter(
      (p) => p.name.toLowerCase().includes(q) || p.id.toLowerCase().includes(q),
    );
  }, [projects, filter]);

  const openCreate = () => {
    create.clear();
    setNewName("");
    setCreating(true);
  };
  const closeCreate = () => {
    if (create.busy) return;
    setCreating(false);
    setNewName("");
    create.clear();
  };
  const submitCreate = async () => {
    const name = newName.trim();
    if (!name) return;
    const ok = await create.run(async () => {
      const created = await client.createProject(name);
      setNewName("");
      await refresh();
      // 新项目建立后自动选中，右侧直接落到它的详情。
      if (created?.id) {
        setSelectedId(created.id);
        props.onSelectProject?.(created.id);
      }
      props.onProjectsChanged?.();
    });
    if (ok) {
      setCreating(false);
      create.clear();
    }
  };

  const openRename = (project: ProjectView) => {
    rename.clear();
    setRenaming({ id: project.id, name: project.name });
  };
  const closeRename = () => {
    if (rename.busy) return;
    setRenaming(null);
    rename.clear();
  };
  const submitRename = async () => {
    if (!renaming) return;
    const name = renaming.name.trim();
    // 修订取页面刚读到的项目，不另起一份缓存值。
    const target = (projects ?? []).find((p) => p.id === renaming.id);
    if (!name || !target) return;
    const ok = await rename.run(async () => {
      await client.renameProject(target.id, name, target.revision);
      await refresh();
      props.onProjectsChanged?.();
    });
    if (ok) {
      setRenaming(null);
      rename.clear();
    }
  };

  // 移除项目：无历史记录直接删除，有历史记录转为归档收起。
  const openRemoveProject = (project: ProjectView) => {
    removeProject.clear();
    setRemovingProject(project);
  };
  const closeRemoveProject = () => {
    if (removeProject.busy) return;
    setRemovingProject(null);
    removeProject.clear();
  };
  const submitRemoveProject = async () => {
    const target = removingProject;
    if (!target || removeProject.busy) return;
    const ok = await removeProject.run(async () => {
      const result = await client.removeProject(target.id, target.revision);
      const remaining = await refresh();
      // 直接删除后把选中挪到剩余首个项目（没有剩余就清空）；转为归档时选中交由列表决定。
      if (result.mode === "deleted" && remaining !== null) {
        const next = remaining[0] ?? null;
        setSelectedId(next ? next.id : null);
        if (next) props.onSelectProject?.(next.id);
      }
      props.onProjectsChanged?.();
    });
    if (ok) {
      setRemovingProject(null);
      removeProject.clear();
    }
  };

  return (
    <section aria-label="项目">
      <div className="page__head">
        <div>
          <h2 className="page__title">项目</h2>
          <p className="label page__hint">
            项目是任务与仓库的归属。改名要带上页面读到的修订：别人先改了，这里会收到「修订已变化」而不是覆盖掉对方。
          </p>
        </div>
        <div style={TOOLBAR}>
          {projects !== null && projects.length > 0 && (
            <TextInput
              aria-label="搜索项目"
              placeholder="按项目名或 ID 过滤"
              value={filter}
              onChange={(ev) => setFilter(ev.target.value)}
              style={{ width: 210 }}
            />
          )}
          <button type="button" className="button button--primary" onClick={openCreate}>
            <IconPlus size={14} />
            新建项目
          </button>
        </div>
      </div>

      <Alert message={loadError} />

      {projects === null && !loadError && <p className="label loading-line">正在读取项目……</p>}

      {projects !== null && projects.length === 0 && (
        <div className="empty">
          <strong>还没有项目</strong>
          先创建一个项目，再往里登记逻辑仓库、绑定与 Bot。
          <div style={{ marginTop: 10 }}>
            <button
              type="button"
              className="button button--sm button--primary"
              onClick={openCreate}
            >
              <IconPlus size={14} />
              新建第一个项目
            </button>
          </div>
        </div>
      )}

      {projects !== null && projects.length > 0 && visible.length === 0 && (
        <div className="empty">
          <strong>没有匹配的项目</strong>
          换个关键词，或清空筛选框查看全部项目。
        </div>
      )}

      {visible.length > 0 && (
        <div className="master-detail">
          <div>
            {canArchiveProject && (
              <div
                style={{
                  display: "flex",
                  alignItems: "center",
                  gap: 8,
                  flexWrap: "wrap",
                  marginBottom: 8,
                }}
              >
                <button
                  type="button"
                  className={`button button--sm${showArchived ? " button--primary" : ""}`}
                  aria-pressed={showArchived}
                  onClick={() => setShowArchived((value) => !value)}
                >
                  显示已归档
                </button>
                {showArchived && <span className="label">已一并列出归档项目</span>}
              </div>
            )}
            <ul className="rows master-detail__list" aria-label="项目列表">
            {visible.map((project) => {
              const active = project.id === selectedId;
              return (
                <li
                  className={`row row--selectable${active ? " row--selected" : ""}`}
                  key={project.id}
                  tabIndex={0}
                  data-selectable-row="true"
                  onClick={(ev) => handleSelectableRowClick(ev, () => selectProject(project.id))}
                  onKeyDown={(ev) => handleSelectableRowKeyDown(ev, () => selectProject(project.id))}
                >
                  <div>
                    <div className="row__headline">
                      <IconFolder size={14} />
                      <span className="row__title">{project.name}</span>
                      <span className="badge">修订 {project.revision}</span>
                      {project.archived_at ? <span className="badge badge--warning">已归档</span> : null}
                    </div>
                    <p className="label mono row__id">{project.id}</p>
                  </div>
                  <div className="row__actions">
                    <button
                      type="button"
                      className={`button button--sm${active ? " button--primary" : ""}`}
                      aria-pressed={active}
                      onClick={() => selectProject(project.id)}
                    >
                      <IconEye size={14} />
                      查看项目
                    </button>
                    {props.onOpenTasks && (
                      <button
                        type="button"
                        className="button button--sm button--quiet"
                        onClick={() => props.onOpenTasks?.(project.id)}
                      >
                        看任务
                      </button>
                    )}
                  </div>
                </li>
              );
            })}
            </ul>
          </div>

          <div className="master-detail__detail">
            {selected ? (
              <ProjectDetail
                client={client}
                project={selected}
                initialTab={props.initialTab}
                onRename={openRename}
                onOpenTasks={props.onOpenTasks}
                onRemove={openRemoveProject}
                onProjectChanged={async () => {
                  await refresh();
                  props.onProjectsChanged?.();
                }}
              />
            ) : (
              <div className="empty">
                <strong>从左侧选择一个项目</strong>
                点一下项目这一行（或「查看项目」），在右侧查看逻辑仓库、仓库绑定与 Agent 预设。
              </div>
            )}
          </div>
        </div>
      )}

      <ModalDialog
        open={creating}
        title="新建项目"
        subtitle="创建成功后自动选中这个项目。"
        onClose={closeCreate}
        dirty={newName !== ""}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeCreate}
              disabled={create.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitCreate()}
              disabled={create.busy || !newName.trim()}
            >
              创建项目
            </button>
          </>
        }
      >
        <form
          style={FORM_STACK}
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitCreate();
          }}
        >
          <Field label="项目名" info={PROJECT_NAME_INFO}>
            <TextInput
              aria-label="项目名"
              value={newName}
              onChange={(ev) => setNewName(ev.target.value)}
              placeholder="例如：LuWu 控制面"
            />
          </Field>
        </form>
        <Alert message={create.error} />
      </ModalDialog>

      <ModalDialog
        open={renaming !== null}
        title="修改项目名称"
        subtitle="改名带上页面读到的修订：别人先改了，这里会收到修订冲突而不是覆盖掉对方。"
        onClose={closeRename}
        dirty={
          renaming !== null &&
          (projects ?? []).some((project) => project.id === renaming.id && project.name !== renaming.name)
        }
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeRename}
              disabled={rename.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitRename()}
              disabled={rename.busy || !(renaming?.name.trim() ?? "")}
            >
              保存改名
            </button>
          </>
        }
      >
        <form
          style={FORM_STACK}
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitRename();
          }}
        >
          <Field label="新的项目名" info={PROJECT_RENAME_INFO}>
            <TextInput
              aria-label="新的项目名"
              placeholder="例如：LuWu 控制面"
              value={renaming?.name ?? ""}
              onChange={(ev) =>
                setRenaming((cur) => (cur ? { id: cur.id, name: ev.target.value } : cur))
              }
            />
          </Field>
        </form>
        <Alert message={rename.error} />
      </ModalDialog>

      <ConfirmDialog
        open={removingProject !== null}
        danger
        title="移除项目"
        description={
          removingProject
            ? `移除项目「${removingProject.name}」：无任务与历史记录的空项目将直接删除；已有任务、Bot 或材料的项目将转为归档收起，可随时恢复。`
            : "无任务与历史记录的空项目将直接删除；已有任务、Bot 或材料的项目将转为归档收起，可随时恢复"
        }
        confirmLabel="确认移除"
        cancelLabel="先不移除"
        busy={removeProject.busy}
        onCancel={closeRemoveProject}
        onConfirm={() => void submitRemoveProject()}
      >
        <Alert message={removeProject.error} />
      </ConfirmDialog>
    </section>
  );
}

function ProjectDetail(props: {
  client: LuWuClient;
  project: ProjectView;
  initialTab?: string;
  onRename: (project: ProjectView) => void;
  onOpenTasks?: (projectId: string) => void;
  /** 请求移除当前项目：确认弹窗由项目页统一持有（删除后详情会被卸载）。 */
  onRemove: (project: ProjectView) => void;
  /** 项目本身发生写操作（例如恢复归档）后刷新项目列表并通知外壳。 */
  onProjectChanged: () => Promise<void>;
}): JSX.Element {
  const { client, project, initialTab, onRename, onOpenTasks, onRemove, onProjectChanged } = props;
  const [tab, setTab] = useState<ProjectTab>(() => (isProjectTab(initialTab) ? initialTab : "repos"));

  useEffect(() => {
    if (isProjectTab(initialTab)) setTab(initialTab);
  }, [initialTab]);
  const [repositories, setRepositories] = useState<RepositoryView[] | null>(null);
  const [bindings, setBindings] = useState<BindingView[] | null>(null);
  const [bots, setBots] = useState<BotView[] | null>(null);
  const [materials, setMaterials] = useState<MaterialView[] | null>(null);
  // 每个列表的「显示已归档」开关默认关闭：关闭时列表方法只传项目 id，契约与既有行为一致（#84）。
  const [showArchivedRepos, setShowArchivedRepos] = useState(false);
  const [showArchivedBindings, setShowArchivedBindings] = useState(false);
  const [showArchivedBots, setShowArchivedBots] = useState(false);
  const [showArchivedMaterials, setShowArchivedMaterials] = useState(false);
  const [nodes, setNodes] = useState<NodeView[]>([]);
  // #95：归档节点不在默认节点清单里，但分发作业卡要按「作业所属节点是否已归档」收起写按钮，
  // 所以另留一份归档节点；nodes 本身仍只含未归档节点（下拉与就绪跑道口径不变）。
  const [archivedNodes, setArchivedNodes] = useState<NodeView[]>([]);
  const [error, setError] = useState<string | null>(null);
  // 就绪跑道的收起 / 展开由用户决定；null 表示还没手动切过，按「未全齐就展开」走。
  // 不写 localStorage：保持本页无存储的既有行为。
  const [runwayOverride, setRunwayOverride] = useState<boolean | null>(null);
  // 分发属于显式启用的托管路径：null 表示这个客户端报不了托管状态（旧服务 / 替身），
  // 那时只看客户端有没有分发接口；服务端明确报了 enabled=false 就不出现分发入口。
  const [managedEnabled, setManagedEnabled] = useState<boolean | null>(null);
  // 跨对象速览：在绑定列表里点仓库 / 节点芯片，不离开本页就滑出对应速览抽屉。
  const [peek, setPeek] = useState<PeekTarget | null>(null);
  // 换了项目之后，晚到的旧响应不许再写回来。
  const loadRef = useRef(0);
  const restoreProject = useAction();
  const archivedProject = Boolean(project.archived_at);
  const canRemoveProject = !archivedProject && hasClientMethod(client, "removeProject");
  const canRestoreProject = archivedProject && hasClientMethod(client, "restoreProject");

  const refresh = useCallback(async () => {
    const ticket = ++loadRef.current;
    setError(null);
    // 能力守卫：老替身客户端没实现 listMaterials 时按空清单处理，页签照常可用。
    const materialList = hasClientMethod(client, "listMaterials")
      ? (showArchivedMaterials ? client.listMaterials(project.id, true) : client.listMaterials(project.id)).catch(
          () => [] as MaterialView[],
        )
      : Promise.resolve([] as MaterialView[]);
    try {
      const [repos, binds, botList, nodeList, materialRows] = await Promise.all([
        showArchivedRepos ? client.listRepositories(project.id, true) : client.listRepositories(project.id),
        showArchivedBindings ? client.listBindings(project.id, true) : client.listBindings(project.id),
        showArchivedBots ? client.listBots(project.id, true) : client.listBots(project.id),
        client.listNodes(true).catch(() => [] as NodeView[]),
        materialList,
      ]);
      if (ticket !== loadRef.current) return;
      setRepositories(repos);
      setBindings(binds);
      setBots(botList);
      setNodes(nodeList.filter((item) => item.archived_at == null));
      setArchivedNodes(nodeList.filter((item) => item.archived_at != null));
      setMaterials(materialRows);
    } catch (err) {
      if (ticket !== loadRef.current) return;
      setError(describeError(err));
    }
    // 托管状态单独读、读不到不报错：它只决定分发入口出不出来，手工路径照旧。
    if (!hasClientMethod(client, "getManagedNodes")) return;
    try {
      const managed = await client.getManagedNodes();
      if (ticket !== loadRef.current) return;
      setManagedEnabled(managed?.enabled === true);
    } catch {
      if (ticket !== loadRef.current) return;
      setManagedEnabled(false);
    }
  }, [
    client,
    project.id,
    showArchivedRepos,
    showArchivedBindings,
    showArchivedBots,
    showArchivedMaterials,
  ]);

  useEffect(() => {
    void refresh();
    return () => {
      loadRef.current += 1;
    };
  }, [refresh]);

  const submitRestoreProject = async () => {
    if (restoreProject.busy) return;
    await restoreProject.run(async () => {
      await client.restoreProject(project.id, project.revision);
      await onProjectChanged();
    });
  };

  // 换项目时把手动收起 / 展开重置回默认（按新项目的就绪状态决定）。
  useEffect(() => {
    setRunwayOverride(null);
  }, [project.id]);

  // 归档项目 = 逻辑删除（#88）：分发是写入口，归档项目下连入口都不给。
  const canDistribute =
    !archivedProject &&
    hasClientMethod(client, "distributeRepository") &&
    (managedEnabled === null || managedEnabled);

  // 四步就绪跑道：只按当前已读到的 nodes / repositories / bindings / bots 计算，绝不编造状态。
  const runwayLoading = repositories === null || bindings === null || bots === null;
  const confirmedNodes = nodes.filter((n) => n.identity_state === "confirmed").length;
  const repoCount = (repositories ?? []).filter((r) => !r.archived_at).length;
  const bindingRows = (bindings ?? []).filter((b) => !b.archived_at);
  const confirmedBindings = bindingRows.filter((b) => b.state === "confirmed").length;
  const botRows = bots ?? [];
  const usableBots = botRows.filter(
    (b) => !b.archived_at && b.enabled && Boolean(b.current_version),
  ).length;
  const runwaySteps: {
    key: string;
    label: string;
    done: boolean;
    summary: string;
    action?: { label: string; onClick: () => void };
    hint?: string;
  }[] = [
    {
      key: "node",
      label: "可信节点",
      done: confirmedNodes > 0,
      summary: nodes.length === 0 ? "还没有登记节点" : `${confirmedNodes}/${nodes.length} 台节点身份已确认`,
      action:
        confirmedNodes > 0
          ? undefined
          : { label: "刷新就绪状态", onClick: () => void refresh() },
      hint:
        confirmedNodes > 0
          ? undefined
          : nodes.length === 0
            ? "先到「节点」页登记一台节点并发起观测检查。"
            : "到「节点」页发起观测检查并确认身份后，再刷新这里。",
    },
    {
      key: "repo",
      label: "逻辑仓库",
      done: repoCount > 0,
      summary: repoCount > 0 ? `已登记 ${repoCount} 个逻辑仓库` : "还没有登记逻辑仓库",
      action: repoCount > 0 ? undefined : { label: "去登记仓库", onClick: () => setTab("repos") },
    },
    {
      key: "binding",
      label: "已确认绑定",
      done: confirmedBindings > 0,
      summary:
        bindingRows.length === 0
          ? "还没有仓库绑定"
          : `已确认 ${confirmedBindings}/${bindingRows.length} 条绑定`,
      action:
        confirmedBindings > 0
          ? undefined
          : { label: "去确认绑定", onClick: () => setTab("bindings") },
    },
    {
      key: "bot",
      label: "可用 Bot",
      done: usableBots > 0,
      summary:
        botRows.length === 0
          ? "还没有 Bot"
          : `可用 Bot ${usableBots}/${botRows.length} 个`,
      action: usableBots > 0 ? undefined : { label: "去准备 Bot", onClick: () => setTab("bots") },
    },
  ];
  const readyCount = runwaySteps.filter((step) => step.done).length;
  const allReady = readyCount === runwaySteps.length;
  const runwayExpanded = runwayOverride ?? !allReady;

  return (
    <>
      <div className="panel__head">
        <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
          <h3 className="section__title" style={{ margin: 0 }}>
            {project.name}
          </h3>
          {archivedProject && <span className="badge badge--warning">已归档</span>}
        </div>
        <div className="row__actions">
          {/* 归档项目 = 逻辑删除（#88）：只留恢复与只读查看，改名同样收起。 */}
          {!archivedProject && (
            <button type="button" className="button button--sm" onClick={() => onRename(project)}>
              改名
            </button>
          )}
          {canRemoveProject && (
            <button
              type="button"
              className="button button--sm button--danger"
              onClick={() => onRemove(project)}
            >
              移除项目
            </button>
          )}
          {canRestoreProject && (
            <button
              type="button"
              className="button button--sm button--primary"
              disabled={restoreProject.busy}
              onClick={() => void submitRestoreProject()}
            >
              恢复项目
            </button>
          )}
          {onOpenTasks && (
            <button
              type="button"
              className="button button--sm button--primary"
              onClick={() => onOpenTasks(project.id)}
            >
              看任务
            </button>
          )}
        </div>
      </div>
      <Alert message={restoreProject.error} />
      {archivedProject && (
        <p className="label section__note" role="note">
          项目已归档：各页签只读（仓库、绑定、Agent 预设、材料与任务都不能新建或修改），恢复项目后才能继续操作。
        </p>
      )}

      <Facts
        rows={[
          ["项目 ID", <CopyableValue value={project.id} label="复制项目 ID" />],
          ["修订", <span className="mono">{project.revision}</span>],
          ["创建时间", formatTime(project.created_at)],
        ]}
      />
      <Alert message={error} />

      <section aria-label="项目就绪进度" style={RUNWAY_BOX}>
        {runwayLoading ? (
          <p className="label loading-line" style={{ margin: 0 }}>
            正在读取项目就绪状态……
          </p>
        ) : (
          <>
            <div style={RUNWAY_HEAD}>
              <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
                <span
                  className={`tick tick--${allReady ? "ok" : "pending"}`}
                  style={{ marginRight: 0 }}
                  aria-hidden="true"
                />
                <span style={{ fontWeight: 600 }}>项目就绪跑道</span>
                <span className="label" style={{ margin: 0 }}>
                  {allReady
                    ? "四步就绪：可信节点、逻辑仓库、已确认绑定、可用 Bot 均已就绪"
                    : `已完成 ${readyCount}/${runwaySteps.length} 步`}
                </span>
              </div>
              <button
                type="button"
                className="button button--sm button--quiet"
                aria-expanded={runwayExpanded}
                onClick={() => setRunwayOverride(!runwayExpanded)}
              >
                {runwayExpanded ? "收起引导" : "展开就绪引导"}
              </button>
            </div>
            {runwayExpanded && (
              <ol aria-label="就绪步骤" style={RUNWAY_LIST}>
                {runwaySteps.map((step) => (
                  <li key={step.key} style={RUNWAY_STEP}>
                    <span
                      className={`tick tick--${step.done ? "ok" : "pending"}`}
                      style={{ marginRight: 0 }}
                      aria-hidden="true"
                    />
                    <span style={RUNWAY_STEP_LABEL}>{step.label}</span>
                    <span className="label" style={{ margin: 0 }}>
                      {step.summary}
                    </span>
                    {!step.done && step.action && (
                      <button
                        type="button"
                        className="button button--sm"
                        onClick={step.action.onClick}
                      >
                        {step.action.label}
                      </button>
                    )}
                    {!step.done && step.hint && (
                      <span className="label" style={{ margin: 0 }}>
                        {step.hint}
                      </span>
                    )}
                  </li>
                ))}
              </ol>
            )}
          </>
        )}
      </section>

      <div style={{ marginTop: 14 }}>
        <SegmentedTabs<ProjectTab>
          label="项目子视图"
          value={tab}
          onChange={setTab}
          options={[
            { value: "repos", label: "逻辑仓库", count: repositories?.length },
            { value: "bindings", label: "仓库绑定", count: bindings?.length },
            { value: "bots", label: "Agent 预设", count: bots?.length },
            { value: "materials", label: "项目材料", count: materials?.length },
          ]}
        />
      </div>

      <div style={{ marginTop: 14 }}>
        {tab === "repos" && (
          <RepositorySection
            client={client}
            projectId={project.id}
            repositories={repositories}
            nodes={nodes}
            archivedNodes={archivedNodes}
            bindings={bindings}
            canDistribute={canDistribute}
            projectArchived={archivedProject}
            showArchived={showArchivedRepos}
            onToggleArchived={() => setShowArchivedRepos((value) => !value)}
            onChanged={refresh}
          />
        )}
        {tab === "bindings" && (
          <BindingSection
            client={client}
            projectId={project.id}
            repositories={repositories ?? []}
            nodes={nodes}
            bindings={bindings}
            projectArchived={archivedProject}
            showArchived={showArchivedBindings}
            onToggleArchived={() => setShowArchivedBindings((value) => !value)}
            onChanged={refresh}
            onPeek={setPeek}
          />
        )}
        {tab === "bots" && (
          <BotSection
            client={client}
            projectId={project.id}
            bots={bots}
            nodes={nodes}
            projectArchived={archivedProject}
            showArchived={showArchivedBots}
            onToggleArchived={() => setShowArchivedBots((value) => !value)}
            onChanged={refresh}
          />
        )}
        {tab === "materials" && (
          <MaterialSection
            client={client}
            projectId={project.id}
            materials={materials}
            projectArchived={archivedProject}
            showArchived={showArchivedMaterials}
            onToggleArchived={() => setShowArchivedMaterials((value) => !value)}
            onChanged={refresh}
          />
        )}
      </div>

      <EntityPeekDrawer
        client={client}
        target={peek}
        onClose={() => setPeek(null)}
        onChanged={refresh}
      />
    </>
  );
}

function RepositorySection(props: {
  client: LuWuClient;
  projectId: string;
  repositories: RepositoryView[] | null;
  nodes: NodeView[];
  /** 已归档节点（#95）：只用于判定分发作业所属节点已归档，不参与节点下拉。 */
  archivedNodes?: NodeView[];
  bindings: BindingView[] | null;
  /** 分发入口只在托管路径显式启用、且客户端有分发接口时才出现。 */
  canDistribute: boolean;
  /** 所属项目已归档（逻辑删除）：本页签只读，只留「显示已归档」与只读清单（#88）。 */
  projectArchived?: boolean;
  /** 是否一并列出已归档仓库（默认 false）。 */
  showArchived: boolean;
  onToggleArchived: () => void;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const {
    client,
    projectId,
    repositories,
    nodes,
    archivedNodes = [],
    bindings,
    canDistribute,
    projectArchived = false,
    showArchived,
    onToggleArchived,
    onChanged,
  } = props;
  const [open, setOpen] = useState(false);
  const [logicalKey, setLogicalKey] = useState("");
  const [baseline, setBaseline] = useState("");
  const [trustedRemote, setTrustedRemote] = useState("");
  const [distributing, setDistributing] = useState<RepositoryView | null>(null);
  const [aliasTarget, setAliasTarget] = useState<RepositoryView | null>(null);
  const [aliasRemote, setAliasRemote] = useState("");
  // #84：编辑 / 移除 / 恢复逻辑仓库与移除远程来源。
  const [editTarget, setEditTarget] = useState<{
    repo: RepositoryView;
    logicalKey: string;
    baseline: string;
  } | null>(null);
  const [removeTarget, setRemoveTarget] = useState<RepositoryView | null>(null);
  const [aliasRemoval, setAliasRemoval] = useState<{
    repo: RepositoryView;
    alias: RepositoryAliasView;
  } | null>(null);
  const action = useAction();
  const aliasAction = useAction();
  const editAction = useAction();
  const removeAction = useAction();
  const deleteAliasAction = useAction();
  const restoreAction = useAction();
  // 归档项目 = 逻辑删除（#88）：写入口一律收起；「显示已归档」这类只读开关只看客户端能力。
  const canToggleArchived = hasClientMethod(client, "removeRepository");
  const canCreate = !projectArchived;
  const canAddAlias = hasClientMethod(client, "createRepositoryAlias") && !projectArchived;
  const canUpdateRepository = hasClientMethod(client, "updateRepository") && !projectArchived;
  const canRemoveRepository = hasClientMethod(client, "removeRepository") && !projectArchived;
  const canRestoreRepository = hasClientMethod(client, "restoreRepository") && !projectArchived;
  const canDeleteAlias = hasClientMethod(client, "deleteRepositoryAlias") && !projectArchived;

  const openDialog = () => {
    action.clear();
    setLogicalKey("");
    setBaseline("");
    setTrustedRemote("");
    setOpen(true);
  };
  const closeDialog = () => {
    if (action.busy) return;
    setOpen(false);
    setLogicalKey("");
    setBaseline("");
    setTrustedRemote("");
    action.clear();
  };
  const submit = async () => {
    const key = logicalKey.trim();
    if (!key) return;
    const remote = trustedRemote.trim();
    const ok = await action.run(async () => {
      // 远程来源留空时保持三参数调用：请求体与既有约定完全一致，不在前端补空字段。
      if (remote === "") {
        await client.createRepository(projectId, key, baseline);
      } else {
        await client.createRepository(projectId, key, baseline, remote);
      }
      await onChanged();
    });
    if (ok) {
      setOpen(false);
      setLogicalKey("");
      setBaseline("");
      setTrustedRemote("");
      action.clear();
    }
  };

  const openAliasDialog = (repo: RepositoryView) => {
    aliasAction.clear();
    setAliasTarget(repo);
    setAliasRemote("");
  };
  const closeAliasDialog = () => {
    if (aliasAction.busy) return;
    setAliasTarget(null);
    setAliasRemote("");
    aliasAction.clear();
  };
  const submitAlias = async () => {
    if (!aliasTarget) return;
    const remote = aliasRemote.trim();
    if (remote === "") return;
    const ok = await aliasAction.run(async () => {
      await client.createRepositoryAlias(projectId, aliasTarget.id, remote);
      await onChanged();
    });
    if (ok) {
      setAliasTarget(null);
      setAliasRemote("");
      aliasAction.clear();
    }
  };

  const openEdit = (repo: RepositoryView) => {
    editAction.clear();
    setEditTarget({ repo, logicalKey: repo.logical_key, baseline: repo.default_baseline ?? "" });
  };
  const closeEdit = () => {
    if (editAction.busy) return;
    setEditTarget(null);
    editAction.clear();
  };
  const editDirty =
    editTarget !== null &&
    (editTarget.logicalKey !== editTarget.repo.logical_key ||
      editTarget.baseline !== (editTarget.repo.default_baseline ?? ""));
  const submitEdit = async () => {
    if (!editTarget) return;
    const key = editTarget.logicalKey.trim();
    if (!key) return;
    const target = editTarget.repo;
    const baselineValue = editTarget.baseline.trim();
    const ok = await editAction.run(async () => {
      await client.updateRepository(
        projectId,
        target.id,
        { logical_key: key, default_baseline: baselineValue },
        target.revision,
      );
      await onChanged();
    });
    if (ok) {
      setEditTarget(null);
      editAction.clear();
    }
  };

  const submitRemove = async () => {
    const target = removeTarget;
    if (!target || removeAction.busy) return;
    const ok = await removeAction.run(async () => {
      await client.removeRepository(projectId, target.id, target.revision);
      await onChanged();
    });
    if (ok) {
      setRemoveTarget(null);
      removeAction.clear();
    }
  };

  const submitRestore = async (repo: RepositoryView) => {
    if (restoreAction.busy) return;
    await restoreAction.run(async () => {
      await client.restoreRepository(projectId, repo.id, repo.revision);
      await onChanged();
    });
  };

  const submitDeleteAlias = async () => {
    const target = aliasRemoval;
    if (!target || deleteAliasAction.busy) return;
    const ok = await deleteAliasAction.run(async () => {
      await client.deleteRepositoryAlias(projectId, target.repo.id, target.alias.id);
      await onChanged();
    });
    if (ok) {
      setAliasRemoval(null);
      deleteAliasAction.clear();
    }
  };

  return (
    <section aria-label="逻辑仓库">
      <div className="panel__head">
        <h4 className="section__title">逻辑仓库</h4>
        <div className="row__actions">
          {canToggleArchived && (
            <button
              type="button"
              className={`button button--sm${showArchived ? " button--primary" : ""}`}
              aria-pressed={showArchived}
              onClick={onToggleArchived}
            >
              显示已归档
            </button>
          )}
          {canCreate && (
            <button type="button" className="button button--sm" onClick={openDialog}>
              <IconPlus size={14} />
              登记仓库
            </button>
          )}
        </div>
      </div>
      <p className="label section__note">一个逻辑仓库对应一份源码基线；绑定负责把它落到具体节点上的目录。</p>
      <Alert message={restoreAction.error} />

      {repositories === null && <p className="label loading-line">正在读取仓库……</p>}
      {repositories !== null && repositories.length === 0 && (
        <p className="label">这个项目还没有登记逻辑仓库。</p>
      )}
      {repositories !== null && repositories.length > 0 && (
        <ul className="rows">
          {repositories.map((repo) => {
            const archived = Boolean(repo.archived_at);
            return (
            <li className="row" key={repo.id}>
              <div>
                <div className="row__headline">
                  <IconFolder size={14} />
                  <span className="row__title">{repo.logical_key}</span>
                  {archived && <span className="badge badge--warning">已归档</span>}
                  <span className="badge">修订 {repo.revision}</span>
                </div>
                <p className="label row__id">
                  <CopyableValue value={repo.id} label="复制仓库 ID" />
                  <span> · </span>
                  {repo.default_baseline ? (
                    <>
                      基线{" "}
                      <CopyableValue value={repo.default_baseline} label="复制默认基线" />
                    </>
                  ) : (
                    "未设置基线"
                  )}
                </p>
                {repo.aliases && repo.aliases.length > 0 && (
                  <ul className="label" style={ALIAS_LIST} aria-label="已登记远程来源">
                    {repo.aliases.map((alias: RepositoryAliasView) => (
                      <li key={alias.id} style={ALIAS_ROW}>
                        <span className="mono">{alias.trusted_remote}</span>
                        <CopyButton
                          value={alias.trusted_remote}
                          label={`复制远程来源 ${alias.trusted_remote}`}
                        />
                        {!archived && canDeleteAlias && (
                          <button
                            type="button"
                            className="button button--sm button--quiet"
                            aria-label={`移除远程来源 ${alias.trusted_remote}`}
                            onClick={() => {
                              deleteAliasAction.clear();
                              setAliasRemoval({ repo, alias });
                            }}
                          >
                            移除来源
                          </button>
                        )}
                      </li>
                    ))}
                  </ul>
                )}
              </div>
              {(archived
                ? canRestoreRepository
                : canDistribute || canAddAlias || canUpdateRepository || canRemoveRepository) && (
                <div className="row__actions">
                  {!archived && canUpdateRepository && (
                    <button
                      type="button"
                      className="button button--sm"
                      onClick={() => openEdit(repo)}
                    >
                      编辑仓库
                    </button>
                  )}
                  {!archived && canAddAlias && (
                    <button
                      type="button"
                      className="button button--sm"
                      onClick={() => openAliasDialog(repo)}
                    >
                      添加远程来源
                    </button>
                  )}
                  {!archived && canDistribute && (
                    <button
                      type="button"
                      className="button button--sm"
                      onClick={() => setDistributing(repo)}
                    >
                      <IconServer size={14} />
                      分发到节点
                    </button>
                  )}
                  {!archived && canRemoveRepository && (
                    <button
                      type="button"
                      className="button button--sm button--danger"
                      onClick={() => {
                        removeAction.clear();
                        setRemoveTarget(repo);
                      }}
                    >
                      移除仓库
                    </button>
                  )}
                  {archived && canRestoreRepository && (
                    <button
                      type="button"
                      className="button button--sm button--primary"
                      disabled={restoreAction.busy}
                      onClick={() => void submitRestore(repo)}
                    >
                      恢复仓库
                    </button>
                  )}
                </div>
              )}
            </li>
            );
          })}
        </ul>
      )}

      {canDistribute && distributing && (
        <DistributionDrawer
          key={distributing.id}
          client={client}
          projectId={projectId}
          repo={distributing}
          nodes={nodes}
          archivedNodes={archivedNodes}
          bindings={bindings}
          onClose={() => setDistributing(null)}
          onChanged={onChanged}
        />
      )}

      <ModalDialog
        open={open}
        title="登记逻辑仓库"
        subtitle="默认基线与默认远程来源都可选：留空表示暂不指定，保存时不做任何补全。"
        onClose={closeDialog}
        dirty={logicalKey !== "" || baseline !== "" || trustedRemote !== ""}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeDialog}
              disabled={action.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submit()}
              disabled={action.busy || !logicalKey.trim()}
            >
              登记仓库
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
          <Field label="逻辑仓库标识" info={REPO_KEY_INFO}>
            <TextInput
              aria-label="逻辑仓库标识"
              value={logicalKey}
              onChange={(ev) => setLogicalKey(ev.target.value)}
              placeholder="例如：luwu-core"
            />
          </Field>
          <Field label="默认基线（可选）" info={REPO_BASELINE_INFO}>
            <TextInput
              aria-label="默认基线"
              mono
              placeholder="例如：40 位提交 ID"
              value={baseline}
              onChange={(ev) => setBaseline(ev.target.value)}
            />
          </Field>
          <Field label="默认远程来源（可选）" info={REPO_TRUSTED_REMOTE_INFO}>
            <TextInput
              aria-label="默认远程来源"
              mono
              placeholder="例如：git@github.com:org/luwu.git 或 https://..."
              value={trustedRemote}
              onChange={(ev) => setTrustedRemote(ev.target.value)}
            />
          </Field>
        </form>
        <Alert message={action.error} />
      </ModalDialog>

      <ModalDialog
        open={aliasTarget !== null}
        title="添加远程来源"
        subtitle={
          aliasTarget
            ? `为逻辑仓库 ${aliasTarget.logical_key} 补一条经确认的可信远程来源。`
            : "为逻辑仓库补一条经确认的可信远程来源。"
        }
        onClose={closeAliasDialog}
        dirty={aliasRemote !== ""}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeAliasDialog}
              disabled={aliasAction.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitAlias()}
              disabled={aliasAction.busy || aliasRemote.trim() === ""}
            >
              保存远程来源
            </button>
          </>
        }
      >
        <form
          style={FORM_STACK}
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitAlias();
          }}
        >
          <Field label="可信远程来源" info={REPO_ALIAS_REMOTE_INFO}>
            <TextInput
              aria-label="可信远程来源"
              mono
              placeholder="例如：git@github.com:org/luwu.git"
              value={aliasRemote}
              onChange={(ev) => setAliasRemote(ev.target.value)}
            />
          </Field>
        </form>
        <Alert message={aliasAction.error} />
      </ModalDialog>

      <ModalDialog
        open={editTarget !== null}
        title="编辑逻辑仓库"
        subtitle="修改标识或默认基线；默认基线留空表示不指定。保存会带上页面读到的仓库修订。"
        onClose={closeEdit}
        dirty={editDirty}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeEdit}
              disabled={editAction.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitEdit()}
              disabled={editAction.busy || !(editTarget?.logicalKey.trim() ?? "")}
            >
              保存修改
            </button>
          </>
        }
      >
        <form
          style={FORM_STACK}
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitEdit();
          }}
        >
          <Field label="逻辑仓库标识" info={REPO_KEY_INFO}>
            <TextInput
              aria-label="逻辑仓库标识"
              value={editTarget?.logicalKey ?? ""}
              onChange={(ev) =>
                setEditTarget((cur) => (cur ? { ...cur, logicalKey: ev.target.value } : cur))
              }
              placeholder="例如：luwu-core"
            />
          </Field>
          <Field label="默认基线（可选）" info={REPO_BASELINE_INFO}>
            <TextInput
              aria-label="默认基线"
              mono
              placeholder="留空表示不指定基线"
              value={editTarget?.baseline ?? ""}
              onChange={(ev) =>
                setEditTarget((cur) => (cur ? { ...cur, baseline: ev.target.value } : cur))
              }
            />
          </Field>
        </form>
        <Alert message={editAction.error} />
      </ModalDialog>

      <ConfirmDialog
        open={removeTarget !== null}
        danger
        title="移除逻辑仓库"
        description={
          removeTarget
            ? `移除逻辑仓库「${removeTarget.logical_key}」：没有任何绑定与历史引用时直接删除；已有历史记录时转为归档收起，可随时恢复。`
            : "没有任何绑定与历史引用时直接删除；已有历史记录时转为归档收起，可随时恢复。"
        }
        confirmLabel="确认移除"
        cancelLabel="先不移除"
        busy={removeAction.busy}
        onCancel={() => {
          if (removeAction.busy) return;
          setRemoveTarget(null);
          removeAction.clear();
        }}
        onConfirm={() => void submitRemove()}
      >
        <Alert message={removeAction.error} />
      </ConfirmDialog>

      <ConfirmDialog
        open={aliasRemoval !== null}
        danger
        title="移除远程来源"
        description={
          aliasRemoval
            ? `移除逻辑仓库「${aliasRemoval.repo.logical_key}」的可信远程来源「${aliasRemoval.alias.trusted_remote}」。移除后它会从仓库行与分发抽屉的快捷选项里消失，并释放同项目内该远端的互斥占用。`
            : "移除后它会从仓库行与分发抽屉的快捷选项里消失，并释放同项目内该远端的互斥占用。"
        }
        confirmLabel="确认移除"
        cancelLabel="先不移除"
        busy={deleteAliasAction.busy}
        onCancel={() => {
          if (deleteAliasAction.busy) return;
          setAliasRemoval(null);
          deleteAliasAction.clear();
        }}
        onConfirm={() => void submitDeleteAlias()}
      >
        <Alert message={deleteAliasAction.error} />
      </ConfirmDialog>
    </section>
  );
}

// --------------------------------------------------------------- 分发到节点

const DIST_ACTIONS: CSSProperties = { display: "flex", gap: 8, flexWrap: "wrap", marginTop: 10 };

/** errorCodeOf 读服务端错误码：ApiFailure 把信封放在 err.error 里，替身也可能直接挂在 err 上。 */
function errorCodeOf(err: unknown): string {
  const failure = err as { error?: { code?: string }; code?: string };
  return failure?.error?.code ?? failure?.code ?? "";
}

/** pickerModeForRemote 按远程来源推断凭据类型：HTTPS/HTTP 用令牌，SSH 用钥匙，其余自动。 */
function pickerModeForRemote(remote: string): CredentialPickerMode {
  const r = remote.trim();
  if (/^https?:\/\//i.test(r)) return "token";
  if (/^\//.test(r)) return "auto";
  if (r !== "") return "ssh";
  return "auto";
}

/** isSSHRemote 判断远程来源是不是 SSH（ssh:// 或 git@host:org/repo.git 写法）。 */
function isSSHRemote(remote: string): boolean {
  const r = remote.trim();
  return /^ssh:\/\//i.test(r) || /^[^@\s/]+@[^:\s/]+:/i.test(r);
}

/**
 * DistributionDrawer 把一个逻辑仓库分发到节点上：
 *   * 表单只发远程来源、ref、凭据引用与节点上的路径，凭据只发引用名；
 *   * 提交后看服务端给的任务与步骤日志，取消 / 重试 / 重新核对都只按服务端状态走；
 *   * 只有任务成功才展示观测证据（HEAD、未提交改动、待确认绑定），确认走和手工绑定
 *     同一张人工确认弹窗，界面不替人确认。
 */
function DistributionDrawer(props: {
  client: LuWuClient;
  projectId: string;
  repo: RepositoryView;
  nodes: NodeView[];
  /** 已归档节点（#95）：节点不在未归档清单里时，靠它认出作业所属节点已归档。 */
  archivedNodes?: NodeView[];
  bindings: BindingView[] | null;
  onClose: () => void;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const { client, projectId, repo, nodes, archivedNodes = [], bindings, onClose, onChanged } = props;
  const [nodeId, setNodeId] = useState("");
  const [path, setPath] = useState("");
  const [remote, setRemote] = useState("");
  const [gitRef, setGitRef] = useState("");
  const [credentialRef, setCredentialRef] = useState("");
  const [job, setJob] = useState<ProvisionJobView | null>(null);
  const [jobError, setJobError] = useState<string | null>(null);
  const [confirming, setConfirming] = useState<BindingConfirmDraft | null>(null);
  // #75：测试连接并获取分支/标签；遇到未知 Git 主机时先就地展示指纹让人核对信任。
  const [remoteRefs, setRemoteRefs] = useState<RemoteRefView[]>([]);
  const [probeBusy, setProbeBusy] = useState(false);
  const [probeError, setProbeError] = useState<string | null>(null);
  const [untrustedHost, setUntrustedHost] = useState<GitHostScanResult | null>(null);
  const [trustBusy, setTrustBusy] = useState(false);
  const [trustError, setTrustError] = useState<string | null>(null);
  // #84：就在分发抽屉里管理 SSH 钥匙 / HTTPS 令牌 / Git 主机信任；变更后重挂凭据选择器重读列表。
  const [managerOpen, setManagerOpen] = useState(false);
  const [credEpoch, setCredEpoch] = useState(0);
  const submit = useAction();
  const jobAction = useAction();
  const reload = useAction();

  const selectedNode = nodes.find((node) => node.id === nodeId) ?? null;
  const nodeEndpoint = selectedNode?.endpoints?.[0]?.connection_ref ?? "";
  const canSubmit =
    nodeId !== "" && path.trim() !== "" && remote.trim() !== "" && gitRef.trim() !== "" && !submit.busy;
  const plaintextHTTP = /^http:\/\//i.test(remote.trim());
  const pickerMode = pickerModeForRemote(remote);
  const canListRefs = hasClientMethod(client, "listDistributionRefs");
  const canOpenCredManager =
    hasClientMethod(client, "listGitKnownHosts") || hasClientMethod(client, "deleteManagedSSHKey");

  // 远程来源或凭据引用一改，旧的分支列表与未信任主机提示就作废，避免张冠李戴。
  const clearProbe = () => {
    setRemoteRefs([]);
    setProbeError(null);
    setUntrustedHost(null);
    setTrustError(null);
  };
  const changeRemote = (next: string) => {
    setRemote(next);
    clearProbe();
  };
  const changeCredential = (next: string) => {
    setCredentialRef(next);
    clearProbe();
  };

  const probeFailureMessage = (err: unknown): string => {
    const base = describeError(err);
    const guide =
      pickerMode === "ssh" && credentialRef.trim() !== ""
        ? "若刚选了 SSH 钥匙：请确认已把上方显示的 SSH 公钥添加到该 Git 仓库的 Deploy Keys（只读），并核对远程地址与分支/标签名。"
        : "请核对远程地址、分支/标签名与凭据引用后重试。";
    return `${base} ${guide}`;
  };

  const scanUntrustedHost = async () => {
    if (!hasClientMethod(client, "scanGitKnownHost")) {
      setProbeError(
        "这个 Git 主机还没有被信任；当前客户端不支持扫描主机公钥，请先在中央服务里把主机公钥加入 known_hosts。",
      );
      return;
    }
    try {
      const scanned = await client.scanGitKnownHost({ remote: remote.trim() });
      setUntrustedHost(scanned);
    } catch (err) {
      setUntrustedHost(null);
      setProbeError(describeError(err));
    }
  };

  const probeRefs = async () => {
    const target = remote.trim();
    if (target === "" || probeBusy) return;
    if (isSSHRemote(target) && credentialRef.trim() === "") {
      setProbeError(
        "这是 SSH 远程来源：先在「凭据引用」里选一把受管 SSH 钥匙（或填 agent），再测试连接并获取分支。",
      );
      return;
    }
    setProbeBusy(true);
    setProbeError(null);
    setTrustError(null);
    setUntrustedHost(null);
    setRemoteRefs([]);
    try {
      const result = await client.listDistributionRefs(projectId, {
        remote: target,
        credential_ref: credentialRef.trim(),
      });
      setRemoteRefs(Array.isArray(result?.refs) ? result.refs : []);
    } catch (err) {
      if (errorCodeOf(err) === "GIT_HOST_UNTRUSTED") {
        await scanUntrustedHost();
      } else {
        setProbeError(probeFailureMessage(err));
      }
    } finally {
      setProbeBusy(false);
    }
  };

  const trustHostAndProbe = async () => {
    if (!untrustedHost || trustBusy) return;
    setTrustBusy(true);
    setTrustError(null);
    let trusted = false;
    try {
      await client.trustGitKnownHost({
        host: untrustedHost.host,
        port: untrustedHost.port,
        host_key: untrustedHost.host_key,
      });
      trusted = true;
    } catch (err) {
      setTrustError(describeError(err));
    } finally {
      setTrustBusy(false);
    }
    if (!trusted) return;
    setUntrustedHost(null);
    await probeRefs();
  };

  useProvisionJobPoll(
    client,
    job,
    (next) => setJob(next),
    (message) => setJobError(message),
  );

  // 任务一有结论就重读项目的绑定清单：待确认的绑定和它的修订只认服务端读回来的那条，
  // 不在界面上自己造一条。
  const refreshedFor = useRef("");
  useEffect(() => {
    if (!job) return;
    if (isProvisionJobActive(job.state)) return;
    const key = `${job.id}:${job.state}`;
    if (refreshedFor.current === key) return;
    refreshedFor.current = key;
    void onChanged();
  }, [job, onChanged]);

  const submitDistribution = async () => {
    if (!canSubmit) return;
    const ok = await submit.run(async () => {
      const created = await client.distributeRepository(projectId, {
        node_id: nodeId,
        repo_id: repo.id,
        path: path.trim(),
        remote: remote.trim(),
        ref: gitRef.trim(),
        credential_ref: credentialRef.trim(),
      });
      setJob(created);
      setJobError(null);
    });
    if (ok) await onChanged();
  };

  const runJobAction = async (run: () => Promise<ProvisionJobView>) => {
    const ok = await jobAction.run(async () => {
      const next = await run();
      setJob(next);
      setJobError(null);
    });
    if (ok) await onChanged();
  };

  const recheckJob = async () => {
    if (!job) return;
    if (!hasClientMethod(client, "getProvisionJob")) return;
    await jobAction.run(async () => {
      setJob(await client.getProvisionJob(job.id));
      setJobError(null);
    });
  };

  const reloadBindings = async () => {
    await reload.run(async () => {
      await onChanged();
    });
  };

  // 人工确认的弹窗在自己这一层时，Esc 只关弹窗，不连抽屉一起关掉。
  const close = () => {
    if (confirming !== null) return;
    if (submit.busy || jobAction.busy) return;
    onClose();
  };

  const canCancelJob = hasClientMethod(client, "cancelProvisionJob");
  const canRetryJob = hasClientMethod(client, "retryProvisionJob");
  const succeeded = job !== null && isProvisionJobSucceeded(job.state);
  const pendingBinding = job?.binding_id
    ? ((bindings ?? []).find((b) => b.id === job.binding_id) ?? null)
    : null;

  return (
    <>
      <Drawer
        open
        width="lg"
        title={`分发到节点：${repo.logical_key}`}
        subtitle={`把这份逻辑仓库送到一个节点上的目录里。分发只留下一条待确认的绑定，绑定要人工核对节点上的实际 HEAD 之后才确认。`}
        onClose={close}
        dirty={nodeId !== "" || path !== "" || remote !== "" || gitRef !== "" || credentialRef !== ""}
        footer={
          <>
            <button type="button" className="button button--quiet" onClick={close} disabled={submit.busy}>
              关闭
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitDistribution()}
              disabled={!canSubmit}
            >
              开始分发
            </button>
          </>
        }
      >
        <form
          style={FORM_STACK}
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitDistribution();
          }}
        >
          <p className="label" style={{ margin: 0 }}>
            代码由中央服务拉取后安全推送到目标节点，节点本身无需配置任何 Git 密钥。
          </p>
          <Field label="分发到节点" info={DIST_NODE_INFO}>
            <Select value={nodeId} onChange={(ev) => setNodeId(ev.target.value)}>
              <option value="">选择节点</option>
              {nodes.map((node) => (
                <option key={node.id} value={node.id}>
                  {node.display_name}
                </option>
              ))}
            </Select>
          </Field>
          {nodes.length === 0 && (
            <p className="label" style={{ margin: 0 }}>
              还没有可选的节点：先在节点页登记或托管接入一个节点。
            </p>
          )}
          {selectedNode && (
            <Facts
              rows={[
                ["节点 ID", <CopyableValue value={selectedNode.id} label="复制分发的节点 ID" />],
                [
                  "允许的根目录",
                  <CopyableValue
                    value={selectedNode.allowed_root}
                    label="复制节点的允许根目录"
                  />,
                ],
                [
                  "第一个连接地址",
                  nodeEndpoint ? (
                    <CopyableValue value={nodeEndpoint} label="复制节点的第一个连接地址" />
                  ) : (
                    "这个节点还没有连接地址，分发会被服务端拒绝"
                  ),
                ],
              ]}
            />
          )}
          <Field
            label="节点上的路径"
            hint="必须在上面这个节点的允许根目录内；同一节点上重复占用会被拒绝"
            info={DIST_PATH_INFO}
          >
            <TextInput
              mono
              placeholder="例如：/srv/luwu/core"
              value={path}
              onChange={(ev) => setPath(ev.target.value)}
            />
          </Field>
          {repo.aliases && repo.aliases.length > 0 && (
            <div className="chip-row" role="group" aria-label="已登记远程来源">
              <span className="label">已登记远程来源</span>
              {repo.aliases.map((alias) => (
                <button
                  key={alias.id}
                  type="button"
                  className="chip"
                  aria-pressed={remote.trim() === alias.trusted_remote}
                  onClick={() => changeRemote(alias.trusted_remote)}
                >
                  <span className="mono">{alias.trusted_remote}</span>
                </button>
              ))}
            </div>
          )}
          <Field label="远程来源" info={DIST_REMOTE_INFO}>
            <TextInput
              mono
              placeholder="例如：https://github.com/org/luwu.git 或 git@github.com:org/luwu.git"
              value={remote}
              onChange={(ev) => changeRemote(ev.target.value)}
            />
          </Field>
          {plaintextHTTP && (
            <Alert
              message={
                "明文 HTTP：只有服务端在启动时用 --git-http-allow-host 精确放行该 host:port 时才可用；凭据与代码将明文传输，仅限受信任内网。"
              }
            />
          )}
          <CredentialPicker
            key={credEpoch}
            client={client}
            mode={pickerMode}
            usageTarget="git"
            allowEmpty
            label="凭据引用"
            inputAriaLabel="凭据引用"
            hint="SSH 填 agent 或 keys/ 下文件名；私有 HTTPS 填 tokens/ 下文件名；公开 HTTPS 与离线来源留空；不要粘贴任何凭据正文"
            info={DIST_CREDENTIAL_INFO}
            value={credentialRef}
            onChange={changeCredential}
            disabled={submit.busy}
          />
          {canOpenCredManager && (
            <div style={DIST_ACTIONS}>
              <button
                type="button"
                className="button button--sm"
                onClick={() => setManagerOpen(true)}
              >
                <IconKey size={14} />
                管理钥匙与主机信任
              </button>
              <span className="label">生成 / 撤销 SSH 钥匙、保存 HTTPS 令牌与核对 Git 主机指纹。</span>
            </div>
          )}
          {canListRefs && (
            <div style={DIST_ACTIONS}>
              <button
                type="button"
                className="button button--sm"
                onClick={() => void probeRefs()}
                disabled={remote.trim() === "" || probeBusy || submit.busy}
              >
                {probeBusy ? "正在探测…" : "测试连接并获取分支"}
              </button>
              {probeBusy && (
                <span className="label">正在用当前凭据连接远程来源，列出分支与标签……</span>
              )}
            </div>
          )}
          <Alert message={probeError} />
          {untrustedHost && (
            <section className="section" aria-label="信任 Git 主机公钥">
              <h4 className="section__title">核对并信任 Git 主机公钥</h4>
              <p className="label section__note">
                这个 Git 主机还没有被信任。先用带外渠道逐字核对下面的主机、指纹与公钥，确认无误后再信任；信任后它会被写入中央服务的
                known_hosts，并自动继续探测分支与标签。
              </p>
              <Facts
                rows={[
                  [
                    "目标主机",
                    <span className="mono">
                      {untrustedHost.host}:{untrustedHost.port}
                    </span>,
                  ],
                  ["SHA256 指纹", <span className="mono">{untrustedHost.fingerprint}</span>],
                  [
                    "主机公钥",
                    <CopyableValue value={untrustedHost.host_key} label="复制 Git 主机公钥" />,
                  ],
                ]}
              />
              <p className="label" style={{ margin: "6px 0 0" }}>
                指纹对不上就不要信任：那可能意味着连接被中间人拦截。
              </p>
              <div style={DIST_ACTIONS}>
                <button
                  type="button"
                  className="button button--primary"
                  onClick={() => void trustHostAndProbe()}
                  disabled={trustBusy || probeBusy}
                >
                  {trustBusy ? "正在信任…" : "信任主机并继续探测"}
                </button>
              </div>
              <Alert message={trustError} />
            </section>
          )}
          <Field
            label="引用（ref）"
            hint="分支、标签或完整提交 ID；分发后以节点上实际观测到的 HEAD 为准"
            info={DIST_REF_INFO}
          >
            <TextInput
              mono
              placeholder="例如：main"
              value={gitRef}
              onChange={(ev) => setGitRef(ev.target.value)}
            />
          </Field>
          {remoteRefs.length > 0 && (
            <div className="chip-row" role="group" aria-label="远端分支与标签">
              <span className="label">探测到的分支 / 标签（点选填入引用）</span>
              {remoteRefs.map((item) => (
                <button
                  key={`${item.kind}:${item.name}`}
                  type="button"
                  className="chip"
                  aria-pressed={gitRef.trim() === item.name}
                  onClick={() => setGitRef(item.name)}
                >
                  <span className="mono">{item.name}</span>
                  <span className="label">
                    {" "}
                    · {item.kind === "tag" ? "标签" : "分支"}
                    {item.oid ? ` · ${item.oid.slice(0, 7)}` : ""}
                  </span>
                </button>
              ))}
            </div>
          )}
          <p className="label" style={{ margin: 0 }}>
            提交时只发送上面这几项：节点 ID、仓库 ID、路径、远程来源、ref 与凭据引用。凭据正文不会经过这个界面。
          </p>
        </form>
        <Alert message={submit.error} />

        {job && (
          <section className="section" aria-label="分发任务">
            <h4 className="section__title">分发任务</h4>
            <ProvisionJobPanel
              job={job}
              label="分发步骤日志"
              // 任务所属节点归档时，抽屉里的任务卡同样只留只读路径（#89 / #95）：
              // 归档节点不在未归档清单里，要看带归档读回来的那一份。
              archived={archivedNodes.some((item) => item.id === job.node_id)}
              busy={jobAction.busy}
              cancelLabel="取消分发"
              retryLabel="重试分发"
              onCancel={canCancelJob ? () => void runJobAction(() => client.cancelProvisionJob(job.id)) : undefined}
              onRetry={canRetryJob ? () => void runJobAction(() => client.retryProvisionJob(job.id)) : undefined}
              onCheck={() => void recheckJob()}
              // 状态未知的作业占着节点锁：人核对过远端结果后走取消接口把它结案。
              onResolve={
                canCancelJob ? () => void runJobAction(() => client.cancelProvisionJob(job.id)) : undefined
              }
            />
            <Alert message={jobError} />
            <Alert message={jobAction.error} />
            <p className="label" style={{ margin: "8px 0 0" }}>
              任务状态与步骤日志来自中央服务。取消只是请求：远端是否停手以服务端后续状态为准，界面按服务端返回的状态显示。
            </p>
          </section>
        )}

        {job && succeeded && (
          <section className="section" aria-label="分发结果观测">
            <h4 className="section__title">分发结果观测</h4>
            <p className="label section__note">
              下面是节点在分发后自己报回来的观测。分发只留下一条待确认的绑定：绑定要在人工核对过节点上的实际
              HEAD 之后才确认，界面不会替你确认。
            </p>
            <Facts
              rows={[
                [
                  "观测到的 HEAD",
                  job.head ? (
                    <CopyableValue value={job.head} label="复制观测到的 HEAD" />
                  ) : (
                    "服务端没有给出 HEAD"
                  ),
                ],
                [
                  "未提交改动",
                  job.dirty === true ? "有" : job.dirty === false ? "无" : "未观测",
                ],
                [
                  "待确认绑定",
                  job.binding_id ? (
                    <CopyableValue value={job.binding_id} label="复制待确认绑定 ID" />
                  ) : (
                    "服务端没有给出绑定"
                  ),
                ],
              ]}
            />
            {job.binding_id !== undefined && job.binding_id !== null && job.binding_id !== "" && (
              <>
                {pendingBinding === null ? (
                  <>
                    <p className="label" style={{ margin: "8px 0 0" }}>
                      绑定清单里还没有这条绑定（分发刚结束时可能还没读回来）。重新读取后再确认。
                    </p>
                    <div style={DIST_ACTIONS}>
                      <button
                        type="button"
                        className="button button--sm"
                        onClick={() => void reloadBindings()}
                        disabled={reload.busy}
                      >
                        重新读取绑定清单
                      </button>
                    </div>
                    <Alert message={reload.error} />
                  </>
                ) : pendingBinding.state === "confirmed" ? (
                  <p className="label" style={{ margin: "8px 0 0" }}>
                    <IconCheck size={12} /> 这条绑定已经人工确认，不需要再确认一次。
                  </p>
                ) : (
                  <div style={DIST_ACTIONS}>
                    <button
                      type="button"
                      className="button button--sm"
                      onClick={() =>
                        setConfirming({
                          id: pendingBinding.id,
                          headOid: job.head ?? "",
                          dirty: job.dirty === true,
                        })
                      }
                    >
                      <IconCheck size={14} />
                      确认绑定
                    </button>
                  </div>
                )}
              </>
            )}
          </section>
        )}
      </Drawer>

      <BindingConfirmDialog
        client={client}
        bindings={bindings}
        target={confirming}
        onChange={setConfirming}
        onClose={() => setConfirming(null)}
        onChanged={onChanged}
      />

      <CredentialsManagerDrawer
        client={client}
        open={managerOpen}
        onClose={() => setManagerOpen(false)}
        onChanged={() => setCredEpoch((value) => value + 1)}
      />
    </>
  );
}

function BindingSection(props: {
  client: LuWuClient;
  projectId: string;
  repositories: RepositoryView[];
  nodes: NodeView[];
  bindings: BindingView[] | null;
  /** 所属项目已归档（逻辑删除）：本页签只读，只留「显示已归档」与只读清单（#88）。 */
  projectArchived?: boolean;
  /** 是否一并列出已归档绑定（默认 false）。 */
  showArchived: boolean;
  onToggleArchived: () => void;
  onChanged: () => Promise<void>;
  onPeek: (target: PeekTarget) => void;
}): JSX.Element {
  const {
    client,
    projectId,
    repositories,
    nodes,
    bindings,
    projectArchived = false,
    showArchived,
    onToggleArchived,
    onChanged,
    onPeek,
  } = props;
  const [createOpen, setCreateOpen] = useState(false);
  const [repoId, setRepoId] = useState("");
  const [nodeId, setNodeId] = useState("");
  const [path, setPath] = useState("");
  const [confirming, setConfirming] = useState<BindingConfirmDraft | null>(null);
  // #84：修改绑定目录 / 解除绑定 / 恢复绑定。
  const [pathTarget, setPathTarget] = useState<{
    binding: BindingView;
    path: string;
  } | null>(null);
  const [removeTarget, setRemoveTarget] = useState<BindingView | null>(null);
  const create = useAction();
  const pathAction = useAction();
  const removeAction = useAction();
  const restoreAction = useAction();
  // 归档项目 = 逻辑删除（#88）：写入口一律收起；「显示已归档」只看客户端能力。
  const canToggleArchived = hasClientMethod(client, "removeBinding");
  const canCreateBinding = !projectArchived;
  const canConfirmBinding = !projectArchived;
  const canEditPath = hasClientMethod(client, "updateBindingPath") && !projectArchived;
  const canRemoveBinding = hasClientMethod(client, "removeBinding") && !projectArchived;
  const canRestoreBinding = hasClientMethod(client, "restoreBinding") && !projectArchived;

  const openCreate = () => {
    create.clear();
    setRepoId("");
    setNodeId("");
    setPath("");
    setCreateOpen(true);
  };
  const closeCreate = () => {
    if (create.busy) return;
    setCreateOpen(false);
    setRepoId("");
    setNodeId("");
    setPath("");
    create.clear();
  };
  const submitCreate = async () => {
    if (!repoId || !nodeId || !path.trim()) return;
    const ok = await create.run(async () => {
      await client.createBinding(projectId, {
        repo_id: repoId,
        node_id: nodeId,
        path: path.trim(),
        confirmed: false,
      });
      await onChanged();
    });
    if (ok) {
      setCreateOpen(false);
      create.clear();
    }
  };

  const openConfirm = (binding: BindingView) => {
    setConfirming({
      id: binding.id,
      headOid: binding.observed_head ?? "",
      dirty: binding.observed_dirty ?? false,
    });
  };

  const openEditPath = (binding: BindingView) => {
    pathAction.clear();
    setPathTarget({ binding, path: binding.canonical_path });
  };
  const closeEditPath = () => {
    if (pathAction.busy) return;
    setPathTarget(null);
    pathAction.clear();
  };
  const pathDirty = pathTarget !== null && pathTarget.path !== pathTarget.binding.canonical_path;
  const submitEditPath = async () => {
    if (!pathTarget) return;
    const nextPath = pathTarget.path.trim();
    if (nextPath === "") return;
    const target = pathTarget.binding;
    const ok = await pathAction.run(async () => {
      await client.updateBindingPath(target.id, nextPath, target.revision);
      await onChanged();
    });
    if (ok) {
      setPathTarget(null);
      pathAction.clear();
    }
  };

  const submitRemove = async () => {
    const target = removeTarget;
    if (!target || removeAction.busy) return;
    const ok = await removeAction.run(async () => {
      await client.removeBinding(target.id, target.revision);
      await onChanged();
    });
    if (ok) {
      setRemoveTarget(null);
      removeAction.clear();
    }
  };

  const submitRestore = async (binding: BindingView) => {
    if (restoreAction.busy) return;
    await restoreAction.run(async () => {
      await client.restoreBinding(binding.id, binding.revision);
      await onChanged();
    });
  };

  return (
    <section aria-label="仓库绑定">
      <div className="panel__head">
        <h4 className="section__title">仓库绑定</h4>
        <div className="row__actions">
          {canToggleArchived && (
            <button
              type="button"
              className={`button button--sm${showArchived ? " button--primary" : ""}`}
              aria-pressed={showArchived}
              onClick={onToggleArchived}
            >
              显示已归档
            </button>
          )}
          {canCreateBinding && (
            <button type="button" className="button button--sm" onClick={openCreate}>
              <IconPlus size={14} />
              登记绑定
            </button>
          )}
        </div>
      </div>
      <p className="label section__note">
        绑定把逻辑仓库对到一个节点上的目录。路径必须在节点的允许根目录内，同一节点上的重复占用会被拒绝。
      </p>
      <Alert message={restoreAction.error} />

      {bindings === null && <p className="label loading-line">正在读取绑定……</p>}
      {bindings !== null && bindings.length === 0 && <p className="label">这个项目还没有绑定。</p>}
      {bindings !== null && bindings.length > 0 && (
        <ul className="rows">
          {bindings.map((binding) => {
            const archived = Boolean(binding.archived_at);
            return (
            <li className="row" key={binding.id}>
              <div>
                <div className="row__headline">
                  <span className="row__title mono">{binding.canonical_path}</span>
                  <CopyButton value={binding.canonical_path} label="复制绑定路径" />
                  {binding.state === "confirmed" ? (
                    <span className="badge">
                      <IconCheck size={12} />
                      已确认
                    </span>
                  ) : (
                    <span className="badge badge--warning">待确认</span>
                  )}
                  {archived && <span className="badge badge--warning">已归档</span>}
                </div>
                <Facts
                  rows={[
                    [
                      "仓库",
                      <EntityChip
                        kind="repo"
                        id={binding.repo_id}
                        name={labelOfRepo(repositories, binding.repo_id)}
                        onPeek={() => onPeek({ kind: "repo", projectId, repoId: binding.repo_id })}
                        copyable
                      />,
                    ],
                    [
                      "节点",
                      <EntityChip
                        kind="node"
                        id={binding.node_id}
                        name={labelOfNode(nodes, binding.node_id)}
                        onPeek={() => onPeek({ kind: "node", nodeId: binding.node_id })}
                        copyable
                      />,
                    ],
                    [
                      "观测到的 HEAD",
                      binding.observed_head ? (
                        <CopyableValue value={binding.observed_head} label="复制观测 HEAD" />
                      ) : (
                        "—"
                      ),
                    ],
                    [
                      "未提交改动",
                      binding.observed_dirty === true
                        ? "有"
                        : binding.observed_dirty === false
                          ? "无"
                          : "未观测",
                    ],
                    ["观测时间", formatTime(binding.observed_at)],
                  ]}
                />
              </div>
              <div className="row__actions">
                {!archived && canConfirmBinding && (
                  <button
                    type="button"
                    className="button button--sm"
                    onClick={() => openConfirm(binding)}
                  >
                    确认绑定
                  </button>
                )}
                {!archived && canEditPath && (
                  <button
                    type="button"
                    className="button button--sm"
                    onClick={() => openEditPath(binding)}
                  >
                    修改目录
                  </button>
                )}
                {!archived && canRemoveBinding && (
                  <button
                    type="button"
                    className="button button--sm button--danger"
                    onClick={() => {
                      removeAction.clear();
                      setRemoveTarget(binding);
                    }}
                  >
                    解除绑定
                  </button>
                )}
                {archived && canRestoreBinding && (
                  <button
                    type="button"
                    className="button button--sm button--primary"
                    disabled={restoreAction.busy}
                    onClick={() => void submitRestore(binding)}
                  >
                    恢复绑定
                  </button>
                )}
              </div>
            </li>
            );
          })}
        </ul>
      )}

      <Drawer
        open={createOpen}
        title="登记仓库绑定"
        subtitle="路径必须在节点的允许根目录内；同一节点上的重复占用会被拒绝。"
        onClose={closeCreate}
        dirty={repoId !== "" || nodeId !== "" || path !== ""}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeCreate}
              disabled={create.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitCreate()}
              disabled={create.busy || !repoId || !nodeId || !path.trim()}
            >
              登记绑定
            </button>
          </>
        }
      >
        <form
          style={FORM_STACK}
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitCreate();
          }}
        >
          <Field label="逻辑仓库" info={BINDING_REPO_INFO}>
            <Select
              aria-label="绑定的逻辑仓库"
              value={repoId}
              onChange={(ev) => setRepoId(ev.target.value)}
            >
              <option value="">选择仓库</option>
              {repositories.map((repo) => (
                <option key={repo.id} value={repo.id}>
                  {repo.logical_key}
                </option>
              ))}
            </Select>
          </Field>
          <Field label="节点" info={BINDING_NODE_INFO}>
            <Select
              aria-label="绑定的节点"
              value={nodeId}
              onChange={(ev) => setNodeId(ev.target.value)}
            >
              <option value="">选择节点</option>
              {nodes.map((node) => (
                <option key={node.id} value={node.id}>
                  {node.display_name}
                </option>
              ))}
            </Select>
          </Field>
          <Field label="节点上的目录" info={BINDING_PATH_INFO}>
            <TextInput
              aria-label="绑定目录"
              mono
              placeholder="例如：/srv/luwu/core"
              value={path}
              onChange={(ev) => setPath(ev.target.value)}
            />
          </Field>
        </form>
        <Alert message={create.error} />
      </Drawer>

      <BindingConfirmDialog
        client={client}
        bindings={bindings}
        target={confirming}
        onChange={setConfirming}
        onClose={() => setConfirming(null)}
        onChanged={onChanged}
      />

      <ModalDialog
        open={pathTarget !== null}
        title="修改绑定目录"
        subtitle="修改目录后绑定将回到「待确认」状态并使既有预检过期；不会移动或删除节点上的原目录。"
        onClose={closeEditPath}
        dirty={pathDirty}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeEditPath}
              disabled={pathAction.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitEditPath()}
              disabled={pathAction.busy || (pathTarget?.path.trim() ?? "") === ""}
            >
              保存新目录
            </button>
          </>
        }
      >
        <form
          style={FORM_STACK}
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitEditPath();
          }}
        >
          <p className="label" style={{ margin: 0 }}>
            修改目录后绑定会回到「待确认」状态，既有预检随之过期；节点上的原目录不会被移动或删除。
          </p>
          <Field label="绑定目录" info={BINDING_PATH_INFO}>
            <TextInput
              aria-label="新的绑定目录"
              mono
              placeholder="例如：/srv/luwu/core"
              value={pathTarget?.path ?? ""}
              onChange={(ev) =>
                setPathTarget((cur) => (cur ? { ...cur, path: ev.target.value } : cur))
              }
            />
          </Field>
        </form>
        <Alert message={pathAction.error} />
      </ModalDialog>

      <ConfirmDialog
        open={removeTarget !== null}
        danger
        title="解除仓库绑定"
        description="未被分工引用的绑定将直接删除；已有历史分工记录的绑定将归档退役并释放该节点目录占用，不会删除节点磁盘上的代码目录"
        confirmLabel="确认解除"
        cancelLabel="先不解除"
        busy={removeAction.busy}
        onCancel={() => {
          if (removeAction.busy) return;
          setRemoveTarget(null);
          removeAction.clear();
        }}
        onConfirm={() => void submitRemove()}
      >
        <Alert message={removeAction.error} />
      </ConfirmDialog>
    </section>
  );
}

/** 人工确认要提交的两个值：核对到的完整提交 ID 与工作区是否有未提交改动。 */
type BindingConfirmDraft = { id: string; headOid: string; dirty: boolean };

/**
 * BindingConfirmDialog 是人工确认仓库绑定的唯一入口：手工绑定列表与分发结果共用同一张表单、
 * 同一句口径与同一个提交路径（修订取页面刚读到的绑定，服务端按 If-Match 核对）。
 */
function BindingConfirmDialog(props: {
  client: LuWuClient;
  bindings: BindingView[] | null;
  target: BindingConfirmDraft | null;
  onChange: (next: BindingConfirmDraft) => void;
  onClose: () => void;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const { client, bindings, target, onChange, onClose, onChanged } = props;
  const confirm = useAction();
  // 人工确认的初始快照（#72 P1-04）：按绑定 id 记录打开时的 HEAD 与未提交改动；
  // 输入偏离它即 dirty，关闭后清空，下次打开重新取初始值。
  const initialRef = useRef<{ id: string; headOid: string; dirty: boolean } | null>(null);
  if (target === null) initialRef.current = null;
  else if (initialRef.current === null || initialRef.current.id !== target.id) {
    initialRef.current = { id: target.id, headOid: target.headOid, dirty: target.dirty };
  }
  const confirmDirty =
    target !== null &&
    initialRef.current !== null &&
    (target.headOid !== initialRef.current.headOid || target.dirty !== initialRef.current.dirty);

  // 关掉之后再打开时不带上一回的失败原因。
  useEffect(() => {
    if (target === null) confirm.clear();
  }, [target, confirm.clear]);

  const close = () => {
    if (confirm.busy) return;
    confirm.clear();
    onClose();
  };
  const submit = async () => {
    if (!target) return;
    const head = target.headOid.trim();
    // 修订取页面刚读到的绑定，服务端按 If-Match 核对。
    const found = (bindings ?? []).find((b) => b.id === target.id);
    if (!head || !found) return;
    const ok = await confirm.run(async () => {
      await client.confirmBinding(found.id, head, target.dirty, found.revision);
      await onChanged();
    });
    if (ok) {
      confirm.clear();
      onClose();
    }
  };

  return (
    <ModalDialog
      open={target !== null}
      title="人工确认仓库绑定"
      subtitle="确认的 HEAD 来自人工核对，不是节点自报。确认后绑定进入已确认态。"
      onClose={close}
      dirty={confirmDirty}
      footer={
        <>
          <button type="button" className="button button--quiet" onClick={close} disabled={confirm.busy}>
            取消
          </button>
          <button
            type="button"
            className="button button--primary"
            onClick={() => void submit()}
            disabled={confirm.busy || !(target?.headOid.trim() ?? "")}
          >
            保存确认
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
        <Field label="人工确认的 HEAD" info={CONFIRM_HEAD_INFO}>
          <TextInput
            aria-label="确认的 HEAD"
            mono
            placeholder="例如：40 位或 64 位提交 ID"
            value={target?.headOid ?? ""}
            onChange={(ev) => {
              if (target) onChange({ ...target, headOid: ev.target.value });
            }}
          />
        </Field>
        <CheckField
          label="工作区有未提交改动"
          checked={target?.dirty ?? false}
          onChange={(checked) => {
            if (target) onChange({ ...target, dirty: checked });
          }}
          info={CONFIRM_DIRTY_INFO}
        />
      </form>
      <Alert message={confirm.error} />
    </ModalDialog>
  );
}

// ---------------------------------------------------------------- 项目材料

function materialScopeLabel(scope: string): string {
  switch (scope) {
    case "project":
      return "项目";
    case "bot":
      return "Bot";
    case "task":
      return "任务";
    default:
      return scope || "—";
  }
}

const MATERIAL_LIST: CSSProperties = { marginTop: 10 };

/**
 * MaterialSection 是项目详情的第 4 个子页签：材料正文不回传，页面只展示摘要与大小；
 * 敏感材料的读取授权按「材料 + 版本」生效，追加新版本或撤回后都要重新确认。
 */
function MaterialSection(props: {
  client: LuWuClient;
  projectId: string;
  materials: MaterialView[] | null;
  /** 所属项目已归档（逻辑删除）：本页签只读，只留「显示已归档」与只读清单（#88）。 */
  projectArchived?: boolean;
  /** 是否一并列出已归档材料（默认 false）。 */
  showArchived: boolean;
  onToggleArchived: () => void;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const {
    client,
    projectId,
    materials,
    projectArchived = false,
    showArchived,
    onToggleArchived,
    onChanged,
  } = props;
  const [createOpen, setCreateOpen] = useState(false);
  const [name, setName] = useState("");
  const [scope, setScope] = useState("project");
  const [sensitivity, setSensitivity] = useState("normal");
  const [sourceRef, setSourceRef] = useState("");
  const [content, setContent] = useState("");
  const [note, setNote] = useState("");
  const [versionTarget, setVersionTarget] = useState<MaterialView | null>(null);
  const [versionContent, setVersionContent] = useState("");
  const [versionNote, setVersionNote] = useState("");
  const [authTarget, setAuthTarget] = useState<{ material: MaterialView; granted: boolean } | null>(
    null,
  );
  const [authReason, setAuthReason] = useState("");
  // #84：编辑材料信息 / 归档 / 恢复。
  const [editTarget, setEditTarget] = useState<{
    material: MaterialView;
    name: string;
    sourceRef: string;
  } | null>(null);
  const [archiveTarget, setArchiveTarget] = useState<MaterialView | null>(null);
  const create = useAction();
  const versionAction = useAction();
  const authAction = useAction();
  const editAction = useAction();
  const archiveAction = useAction();
  const restoreAction = useAction();

  // 归档项目 = 逻辑删除（#88）：写入口一律收起；「显示已归档」只看客户端能力。
  const canToggleArchived = hasClientMethod(client, "archiveMaterial");
  const canCreate = hasClientMethod(client, "createMaterial") && !projectArchived;
  const canVersion = hasClientMethod(client, "createMaterialVersion") && !projectArchived;
  const canAuthorize = hasClientMethod(client, "authorizeMaterialVersion") && !projectArchived;
  const canUpdate = hasClientMethod(client, "updateMaterial") && !projectArchived;
  const canArchive = hasClientMethod(client, "archiveMaterial") && !projectArchived;
  const canRestore = hasClientMethod(client, "restoreMaterial") && !projectArchived;

  const openCreate = () => {
    create.clear();
    setName("");
    setScope("project");
    setSensitivity("normal");
    setSourceRef("");
    setContent("");
    setNote("");
    setCreateOpen(true);
  };
  const closeCreate = () => {
    if (create.busy) return;
    setCreateOpen(false);
    setName("");
    setScope("project");
    setSensitivity("normal");
    setSourceRef("");
    setContent("");
    setNote("");
    create.clear();
  };
  // 登记材料抽屉的脏态：任一输入偏离初始值（#72 P1-04）。
  const createDirty =
    name !== "" ||
    scope !== "project" ||
    sensitivity !== "normal" ||
    sourceRef !== "" ||
    content !== "" ||
    note !== "";
  const submitCreate = async () => {
    const materialName = name.trim();
    if (!materialName || content.trim() === "") return;
    const ok = await create.run(async () => {
      await client.createMaterial(projectId, {
        name: materialName,
        scope,
        sensitivity,
        source_ref: sourceRef.trim(),
        content,
        note: note.trim(),
      });
      await onChanged();
    });
    if (ok) {
      setCreateOpen(false);
      create.clear();
    }
  };

  const openVersion = (material: MaterialView) => {
    versionAction.clear();
    setVersionContent("");
    setVersionNote("");
    setVersionTarget(material);
  };
  const closeVersion = () => {
    if (versionAction.busy) return;
    setVersionTarget(null);
    setVersionContent("");
    setVersionNote("");
    versionAction.clear();
  };
  const submitVersion = async () => {
    if (!versionTarget || versionContent.trim() === "") return;
    const target = versionTarget;
    const ok = await versionAction.run(async () => {
      await client.createMaterialVersion(
        target.id,
        { content: versionContent, note: versionNote.trim() },
        target.current_revision,
      );
      await onChanged();
    });
    if (ok) {
      setVersionTarget(null);
      versionAction.clear();
    }
  };

  const openAuth = (material: MaterialView, granted: boolean) => {
    authAction.clear();
    setAuthReason("");
    setAuthTarget({ material, granted });
  };
  const closeAuth = () => {
    if (authAction.busy) return;
    setAuthTarget(null);
    setAuthReason("");
    authAction.clear();
  };
  const submitAuth = async () => {
    if (!authTarget) return;
    const { material, granted } = authTarget;
    const ok = await authAction.run(async () => {
      await client.authorizeMaterialVersion(material.id, material.current_revision, {
        granted,
        reason: authReason.trim(),
      });
      await onChanged();
    });
    if (ok) {
      setAuthTarget(null);
      authAction.clear();
    }
  };

  const openEdit = (material: MaterialView) => {
    editAction.clear();
    setEditTarget({ material, name: material.name, sourceRef: material.source_ref ?? "" });
  };
  const closeEdit = () => {
    if (editAction.busy) return;
    setEditTarget(null);
    editAction.clear();
  };
  const editDirty =
    editTarget !== null &&
    (editTarget.name !== editTarget.material.name ||
      editTarget.sourceRef !== (editTarget.material.source_ref ?? ""));
  const submitEdit = async () => {
    if (!editTarget) return;
    const nextName = editTarget.name.trim();
    if (nextName === "") return;
    const target = editTarget.material;
    const sourceRefValue = editTarget.sourceRef.trim();
    const ok = await editAction.run(async () => {
      await client.updateMaterial(target.id, { name: nextName, source_ref: sourceRefValue });
      await onChanged();
    });
    if (ok) {
      setEditTarget(null);
      editAction.clear();
    }
  };

  const submitArchive = async () => {
    const target = archiveTarget;
    if (!target || archiveAction.busy) return;
    const ok = await archiveAction.run(async () => {
      await client.archiveMaterial(target.id);
      await onChanged();
    });
    if (ok) {
      setArchiveTarget(null);
      archiveAction.clear();
    }
  };

  const submitRestore = async (material: MaterialView) => {
    if (restoreAction.busy) return;
    await restoreAction.run(async () => {
      await client.restoreMaterial(material.id);
      await onChanged();
    });
  };

  return (
    <section aria-label="项目材料">
      <div className="panel__head">
        <h4 className="section__title">项目材料</h4>
        <div className="row__actions">
          {canToggleArchived && (
            <button
              type="button"
              className={`button button--sm${showArchived ? " button--primary" : ""}`}
              aria-pressed={showArchived}
              onClick={onToggleArchived}
            >
              显示已归档
            </button>
          )}
          {canCreate && (
            <button type="button" className="button button--sm" onClick={openCreate}>
              <IconPlus size={14} />
              登记材料
            </button>
          )}
        </div>
      </div>
      <p className="label section__note">
        材料正文保存在服务端本地，接口不回传正文。敏感材料不会默认进入上下文：每个版本要单独授予读取授权，追加新版本后旧授权不会自动延续。
      </p>
      <Alert message={restoreAction.error} />

      {materials === null && <p className="label loading-line">正在读取材料……</p>}
      {materials !== null && materials.length === 0 && <p className="label">这个项目还没有登记材料。</p>}
      {materials !== null && materials.length > 0 && (
        <ul className="rows" aria-label="材料列表" style={MATERIAL_LIST}>
          {materials.map((material) => {
            const sensitive = material.sensitivity === "sensitive";
            const version = material.version ?? null;
            const digest = version?.content_digest ?? "";
            const authorized = version?.authorized === true;
            const archived = Boolean(material.archived_at);
            return (
              <li className="row" key={material.id}>
                <div>
                  <div className="row__headline">
                    <span className="row__title">{material.name}</span>
                    {sensitive ? (
                      <span className="badge badge--warning">敏感</span>
                    ) : (
                      <span className="badge">普通</span>
                    )}
                    {archived && <span className="badge badge--warning">已归档</span>}
                    <span className="badge">修订 {material.current_revision}</span>
                  </div>
                  <Facts
                    rows={[
                      ["材料 ID", <CopyableValue value={material.id} label="复制材料 ID" />],
                      ["作用域", materialScopeLabel(material.scope)],
                      ["当前修订", `第 ${material.current_revision} 版`],
                      [
                        "内容摘要",
                        digest ? (
                          <span style={{ overflowWrap: "anywhere" }}>
                            <CopyableValue value={digest} label="复制材料内容摘要" />
                          </span>
                        ) : (
                          "—"
                        ),
                      ],
                      ["字节数", version ? `${version.byte_size} 字节` : "—"],
                      [
                        "授权状态",
                        sensitive ? (
                          authorized ? (
                            <span className="badge badge--ok">已授权</span>
                          ) : (
                            <span className="badge badge--danger">未授权</span>
                          )
                        ) : (
                          <span className="badge badge--ok">普通材料默认可用</span>
                        ),
                      ],
                      ["来源引用", material.source_ref || "—"],
                      ["备注", version?.note || "—"],
                    ]}
                  />
                </div>
                <div className="row__actions">
                  {!archived && canVersion && (
                    <button
                      type="button"
                      className="button button--sm"
                      onClick={() => openVersion(material)}
                    >
                      追加新版本
                    </button>
                  )}
                  {!archived && sensitive && canAuthorize && (
                    <button
                      type="button"
                      className="button button--sm"
                      onClick={() => openAuth(material, !authorized)}
                    >
                      {authorized ? "撤回读取授权" : "授予读取授权"}
                    </button>
                  )}
                  {!archived && canUpdate && (
                    <button
                      type="button"
                      className="button button--sm"
                      onClick={() => openEdit(material)}
                    >
                      编辑材料
                    </button>
                  )}
                  {!archived && canArchive && (
                    <button
                      type="button"
                      className="button button--sm button--danger"
                      onClick={() => {
                        archiveAction.clear();
                        setArchiveTarget(material);
                      }}
                    >
                      归档材料
                    </button>
                  )}
                  {archived && canRestore && (
                    <button
                      type="button"
                      className="button button--sm button--primary"
                      disabled={restoreAction.busy}
                      onClick={() => void submitRestore(material)}
                    >
                      恢复材料
                    </button>
                  )}
                </div>
              </li>
            );
          })}
        </ul>
      )}

      <Drawer
        open={createOpen}
        width="lg"
        title="登记材料"
        subtitle="登记后当前版本是第 1 版；敏感材料登记后需要显式授权才能进入上下文。"
        onClose={closeCreate}
        dirty={createDirty}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeCreate}
              disabled={create.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitCreate()}
              disabled={create.busy || !name.trim() || content.trim() === ""}
            >
              登记材料
            </button>
          </>
        }
      >
        <form
          style={FORM_STACK}
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitCreate();
          }}
        >
          <Field label="材料名称" info={MATERIAL_NAME_INFO}>
            <TextInput
              aria-label="材料名称"
              value={name}
              placeholder="例如：接口约定"
              onChange={(ev) => setName(ev.target.value)}
            />
          </Field>
          <Field label="作用域" info={MATERIAL_SCOPE_INFO}>
            <Select
              aria-label="作用域"
              value={scope}
              onChange={(ev) => setScope(ev.target.value)}
            >
              <option value="project">项目（project）</option>
              <option value="bot">Bot（bot）</option>
              <option value="task">任务（task）</option>
            </Select>
          </Field>
          <Field label="敏感级别" info={MATERIAL_SENSITIVITY_INFO}>
            <Select
              aria-label="敏感级别"
              value={sensitivity}
              onChange={(ev) => setSensitivity(ev.target.value)}
            >
              <option value="normal">普通（默认可用）</option>
              <option value="sensitive">敏感（逐版本显式授权）</option>
            </Select>
          </Field>
          <Field label="来源引用（可选）" info={MATERIAL_SOURCE_REF_INFO}>
            <TextInput
              aria-label="来源引用"
              value={sourceRef}
              placeholder="例如：docs/contract.md"
              onChange={(ev) => setSourceRef(ev.target.value)}
            />
          </Field>
          <Field label="材料正文" info={MATERIAL_CONTENT_INFO}>
            <TextArea
              aria-label="材料正文"
              rows={5}
              value={content}
              placeholder="粘贴材料正文；正文不会经接口回传"
              onChange={(ev) => setContent(ev.target.value)}
            />
          </Field>
          <Field label="备注（可选）" info={MATERIAL_NOTE_INFO}>
            <TextInput
              aria-label="备注"
              value={note}
              placeholder="例如：与客户端第 2 版对齐"
              onChange={(ev) => setNote(ev.target.value)}
            />
          </Field>
        </form>
        <Alert message={create.error} />
      </Drawer>

      <ModalDialog
        open={versionTarget !== null}
        title={versionTarget ? `追加新版本：${versionTarget.name}` : "追加新版本"}
        subtitle="新版本会带上页面读到的材料修订（If-Match）；旧版本与引用它的预检保持不变。"
        onClose={closeVersion}
        dirty={versionContent !== "" || versionNote !== ""}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeVersion}
              disabled={versionAction.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitVersion()}
              disabled={versionAction.busy || versionContent.trim() === ""}
            >
              保存新版本
            </button>
          </>
        }
      >
        <form
          style={FORM_STACK}
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitVersion();
          }}
        >
          <p className="label" style={{ margin: 0 }}>
            敏感材料追加新版本后，旧版本上的读取授权不会自动延续，必须对新版本重新授权。
          </p>
          <Field label="新版本正文" info={MATERIAL_VERSION_CONTENT_INFO}>
            <TextArea
              aria-label="新版本正文"
              rows={5}
              value={versionContent}
              placeholder="粘贴新版本材料正文"
              onChange={(ev) => setVersionContent(ev.target.value)}
            />
          </Field>
          <Field label="版本备注（可选）" info={MATERIAL_NOTE_INFO}>
            <TextInput
              aria-label="版本备注"
              value={versionNote}
              placeholder="例如：补充第 3 节验收口径"
              onChange={(ev) => setVersionNote(ev.target.value)}
            />
          </Field>
        </form>
        <Alert message={versionAction.error} />
      </ModalDialog>

      <ModalDialog
        open={authTarget !== null}
        title={
          authTarget?.granted
            ? `授予读取授权：${authTarget.material.name}`
            : `撤回读取授权：${authTarget ? authTarget.material.name : ""}`
        }
        subtitle={
          authTarget
            ? `作用范围仅限当前第 ${authTarget.material.current_revision} 版；追加新版本后需要重新授权。`
            : undefined
        }
        onClose={closeAuth}
        dirty={authReason !== ""}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeAuth}
              disabled={authAction.busy}
            >
              取消
            </button>
            <button
              type="button"
              className={`button ${authTarget?.granted ? "button--primary" : "button--danger"}`}
              onClick={() => void submitAuth()}
              disabled={authAction.busy}
            >
              {authTarget?.granted ? "确认授予" : "确认撤回"}
            </button>
          </>
        }
      >
        <form
          style={FORM_STACK}
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitAuth();
          }}
        >
          <p className="label" style={{ margin: 0 }}>
            {authTarget?.granted
              ? `授权后，第 ${authTarget.material.current_revision} 版的敏感材料可以被装配读取。授权只对这一版生效，追加新版本不会自动继承。`
              : authTarget
                ? `撤回后，第 ${authTarget.material.current_revision} 版的敏感材料不再进入上下文，直到重新授权。`
                : ""}
          </p>
          <Field label="依据（可选）" info={MATERIAL_AUTH_REASON_INFO}>
            <TextInput
              aria-label="授权依据"
              value={authReason}
              placeholder={
                authTarget?.granted ? "例如：已核对脱敏范围" : "例如：材料已作废"
              }
              onChange={(ev) => setAuthReason(ev.target.value)}
            />
          </Field>
        </form>
        <Alert message={authAction.error} />
      </ModalDialog>

      <ModalDialog
        open={editTarget !== null}
        title="编辑材料信息"
        subtitle="只改显示名与来源引用；材料正文只能通过「追加新版本」更新。"
        onClose={closeEdit}
        dirty={editDirty}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeEdit}
              disabled={editAction.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitEdit()}
              disabled={editAction.busy || (editTarget?.name.trim() ?? "") === ""}
            >
              保存修改
            </button>
          </>
        }
      >
        <form
          style={FORM_STACK}
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitEdit();
          }}
        >
          <Field label="材料名称" info={MATERIAL_NAME_INFO}>
            <TextInput
              aria-label="材料名称"
              value={editTarget?.name ?? ""}
              placeholder="例如：接口约定"
              onChange={(ev) =>
                setEditTarget((cur) => (cur ? { ...cur, name: ev.target.value } : cur))
              }
            />
          </Field>
          <Field label="来源引用（可选）" info={MATERIAL_SOURCE_REF_INFO}>
            <TextInput
              aria-label="来源引用"
              value={editTarget?.sourceRef ?? ""}
              placeholder="例如：docs/contract.md"
              onChange={(ev) =>
                setEditTarget((cur) => (cur ? { ...cur, sourceRef: ev.target.value } : cur))
              }
            />
          </Field>
        </form>
        <Alert message={editAction.error} />
      </ModalDialog>

      <ConfirmDialog
        open={archiveTarget !== null}
        danger
        title="归档材料"
        description={
          archiveTarget
            ? `归档材料「${archiveTarget.name}」后，它不再出现在默认清单与上下文装配里；已有历史记录保持不变，可随时恢复。`
            : "归档后材料不再出现在默认清单与上下文装配里；已有历史记录保持不变，可随时恢复。"
        }
        confirmLabel="确认归档"
        cancelLabel="先不归档"
        busy={archiveAction.busy}
        onCancel={() => {
          if (archiveAction.busy) return;
          setArchiveTarget(null);
          archiveAction.clear();
        }}
        onConfirm={() => void submitArchive()}
      >
        <Alert message={archiveAction.error} />
      </ConfirmDialog>
    </section>
  );
}

function BotSection(props: {
  client: LuWuClient;
  projectId: string;
  bots: BotView[] | null;
  nodes: NodeView[];
  /** 所属项目已归档（逻辑删除）：本页签只读，只留「显示已归档」与只读清单（#88）。 */
  projectArchived?: boolean;
  /** 是否一并列出已归档 Bot（默认 false）。 */
  showArchived: boolean;
  onToggleArchived: () => void;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const {
    client,
    projectId,
    bots,
    nodes,
    projectArchived = false,
    showArchived,
    onToggleArchived,
    onChanged,
  } = props;
  const [creating, setCreating] = useState(false);
  const [name, setName] = useState("");
  const [maxConcurrency, setMaxConcurrency] = useState("1");
  const [draft, setDraft] = useState<BotConfigDraft>(() => emptyDraft());
  // 新建抽屉的初始草稿：用来判断「有没有改过」做脏表单守卫。
  const [createBaseline, setCreateBaseline] = useState<BotConfigDraft>(() => emptyDraft());
  // 编辑已有预设（#105）：改完即保存，后端仍按不可变版本落库；界面不再提「版本」。
  const [editing, setEditing] = useState<{ bot: BotView; draft: BotConfigDraft } | null>(null);
  const [concurrencyTarget, setConcurrencyTarget] = useState<{ bot: BotView; value: string } | null>(
    null,
  );
  // #84：改名 / 归档 / 恢复；#105：收进「更多 ▾」菜单。
  const [renameTarget, setRenameTarget] = useState<{ bot: BotView; name: string } | null>(null);
  const [archiveTarget, setArchiveTarget] = useState<BotView | null>(null);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [menuOpen, setMenuOpen] = useState(false);
  // 已确认机器的可信能力快照汇总出的已安装工具；null 表示还在读。
  const [installedTools, setInstalledTools] = useState<InstalledTool[] | null>(null);
  // 正在一键创建的工具有哪个（给按钮 busy 状态用）。
  const [quickTool, setQuickTool] = useState<string | null>(null);
  const create = useAction();
  const edit = useAction();
  const quick = useAction();
  const toggleAction = useAction();
  const concurrencyAction = useAction();
  const renameAction = useAction();
  const archiveAction = useAction();
  const restoreAction = useAction();
  // 归档项目 = 逻辑删除（#88）：写入口一律收起；「显示已归档」只看客户端能力。
  const canToggleArchived = hasClientMethod(client, "archiveBot");
  const canCreateBot = !projectArchived;
  const canEditPreset = hasClientMethod(client, "createBotVersion") && !projectArchived;
  const canUpdateBot = hasClientMethod(client, "updateBot") && !projectArchived;
  const canArchiveBot = hasClientMethod(client, "archiveBot") && !projectArchived;
  const canRestoreBot = hasClientMethod(client, "restoreBot") && !projectArchived;

  // 工具候选只来自「已确认机器」的可信能力快照（#105）：不再拼固定预设兜底，
  // 没装在某台已确认机器上的工具不会出现在可选项里。
  const confirmedNodes = nodes.filter((node) => node.identity_state === "confirmed");
  const snapshotEntries = confirmedNodes
    .filter((node) => Boolean(node.trusted_capability_snapshot_id))
    .map((node) => ({ id: node.id, machine: node.display_name }));
  const snapshotKey = JSON.stringify(snapshotEntries);

  useEffect(() => {
    if (!hasClientMethod(client, "listNodeCapabilities") || snapshotKey === "[]") {
      setInstalledTools([]);
      return;
    }
    let cancelled = false;
    const entries = JSON.parse(snapshotKey) as { id: string; machine: string }[];
    void (async () => {
      const observations: { tool: string; version: string; machine: string }[] = [];
      for (const entry of entries) {
        try {
          const caps = await client.listNodeCapabilities(entry.id);
          for (const cap of caps ?? []) {
            if (!cap.trusted) continue;
            for (const tool of cap.tools ?? []) {
              if (tool.available && tool.name) {
                observations.push({
                  tool: tool.name,
                  version: tool.version ?? "",
                  machine: entry.machine,
                });
              }
            }
          }
        } catch {
          // 单台机器的能力读不到不影响其它机器；读不到就不编造工具名。
        }
      }
      if (cancelled) return;
      setInstalledTools(groupInstalledTools(observations));
    })();
    return () => {
      cancelled = true;
    };
  }, [client, snapshotKey]);

  const tools = installedTools ?? [];
  const installedByName = new Map(tools.map((tool) => [tool.name, tool]));
  const botList = bots ?? [];
  // 选中项：默认第一个未归档预设；刷新后选中项不在了就回落到第一个。
  const selected =
    botList.find((bot) => bot.id === selectedId) ??
    botList.find((bot) => !bot.archived_at) ??
    botList[0] ??
    null;
  const selectBot = (id: string) => {
    setSelectedId(id);
    setMenuOpen(false);
  };
  // 状态胶囊：可用 = 启用中 + 工具在已确认机器上探测到；否则「无机器可用」（#105）。
  const statusOf = (bot: BotView): { label: string; className: string } => {
    if (bot.archived_at) return { label: "已归档", className: "badge badge--warning" };
    if (!bot.enabled) return { label: "已停用", className: "badge" };
    const toolName = bot.current_version?.config.tool?.name ?? "";
    if (toolName !== "" && installedByName.has(toolName)) {
      return { label: "● 可用", className: "badge badge--ok" };
    }
    return { label: "● 无机器可用", className: "badge badge--warning" };
  };
  const installedNote = (toolName: string): string => {
    const found = toolName !== "" ? installedByName.get(toolName) : undefined;
    if (found) return `已安装在：${found.machines.join("、")}`;
    if (confirmedNodes.length === 0) return "还没有已确认的机器";
    return "目前没有已确认的机器安装了这个工具";
  };

  const toggleEnabled = async (bot: BotView) => {
    if (!canUpdateBot) return;
    await toggleAction.run(async () => {
      await client.updateBot(bot.id, { enabled: !bot.enabled }, bot.revision);
      await onChanged();
    });
  };

  const openConcurrency = (bot: BotView) => {
    concurrencyAction.clear();
    setConcurrencyTarget({ bot, value: String(bot.max_concurrency) });
  };
  const closeConcurrency = () => {
    if (concurrencyAction.busy) return;
    setConcurrencyTarget(null);
    concurrencyAction.clear();
  };
  const concurrencyValue = concurrencyTarget?.value.trim() ?? "";
  const parsedConcurrencyEdit = Number.parseInt(concurrencyValue, 10);
  const validConcurrencyEdit =
    /^\d+$/.test(concurrencyValue) && Number.isFinite(parsedConcurrencyEdit) && parsedConcurrencyEdit > 0;
  const submitConcurrency = async () => {
    if (!concurrencyTarget || !validConcurrencyEdit) return;
    const target = concurrencyTarget.bot;
    const ok = await concurrencyAction.run(async () => {
      await client.updateBot(target.id, { max_concurrency: parsedConcurrencyEdit }, target.revision);
      await onChanged();
    });
    if (ok) {
      setConcurrencyTarget(null);
      concurrencyAction.clear();
    }
  };

  const openRename = (bot: BotView) => {
    renameAction.clear();
    setRenameTarget({ bot, name: bot.name });
  };
  const closeRename = () => {
    if (renameAction.busy) return;
    setRenameTarget(null);
    renameAction.clear();
  };
  const renameDirty = renameTarget !== null && renameTarget.name !== renameTarget.bot.name;
  const submitRename = async () => {
    if (!renameTarget) return;
    const nextName = renameTarget.name.trim();
    if (nextName === "") return;
    const target = renameTarget.bot;
    const ok = await renameAction.run(async () => {
      await client.updateBot(target.id, { name: nextName }, target.revision);
      await onChanged();
    });
    if (ok) {
      setRenameTarget(null);
      renameAction.clear();
    }
  };

  const submitArchive = async () => {
    const target = archiveTarget;
    if (!target || archiveAction.busy) return;
    const ok = await archiveAction.run(async () => {
      await client.archiveBot(target.id, target.revision);
      await onChanged();
    });
    if (ok) {
      setArchiveTarget(null);
      archiveAction.clear();
    }
  };

  const submitRestore = async (bot: BotView) => {
    if (restoreAction.busy) return;
    await restoreAction.run(async () => {
      await client.restoreBot(bot.id, bot.revision);
      await onChanged();
    });
  };

  // 新建预设的默认草稿：工具预选第一个已安装工具（没有就留空），Soul 预填默认模板。
  const freshPresetDraft = (): BotConfigDraft => ({
    ...emptyDraft(tools[0]?.name ?? ""),
    soul: DEFAULT_SOUL,
  });
  const openCreate = () => {
    create.clear();
    setEditing(null);
    setMenuOpen(false);
    setName("");
    setMaxConcurrency("1");
    const initial = freshPresetDraft();
    setDraft(initial);
    setCreateBaseline(initial);
    setCreating(true);
  };
  const closeCreate = () => {
    if (create.busy) return;
    setCreating(false);
    setName("");
    setMaxConcurrency("1");
    setDraft(emptyDraft());
    create.clear();
  };
  const canSubmitCreate =
    name.trim() !== "" && draft.role.trim() !== "" && draft.toolName.trim() !== "";
  const submitCreate = async () => {
    const botName = name.trim();
    if (!botName || !canSubmitCreate) return;
    const ok = await create.run(async () => {
      await client.createBot(projectId, {
        name: botName,
        max_concurrency: Number(maxConcurrency) || 1,
        enabled: true,
        config: draftToConfig(draft),
      });
      await onChanged();
    });
    if (ok) {
      setCreating(false);
      create.clear();
    }
  };

  // 一键选用已安装工具（方案 B）：建出「通用开发 · <tool>」，角色与 Soul 用默认值。
  const createFromTool = async (tool: InstalledTool) => {
    if (!canCreateBot || quick.busy) return;
    setQuickTool(tool.name);
    await quick.run(async () => {
      await client.createBot(projectId, {
        name: `通用开发 · ${tool.name}`,
        max_concurrency: 1,
        enabled: true,
        config: draftToConfig({
          ...emptyDraft(tool.name, DEFAULT_SOUL),
          role: DEFAULT_PRESET_ROLE,
        }),
      });
      await onChanged();
    });
    setQuickTool(null);
  };

  const openEdit = (bot: BotView) => {
    edit.clear();
    setCreating(false);
    setMenuOpen(false);
    setEditing({ bot, draft: draftFromBot(bot) });
  };
  const closeEdit = () => {
    if (edit.busy) return;
    setEditing(null);
    edit.clear();
  };
  const canSubmitEdit =
    editing !== null &&
    editing.draft.role.trim() !== "" &&
    editing.draft.toolName.trim() !== "";
  const submitEdit = async () => {
    if (!editing || !canSubmitEdit) return;
    const target = editing.bot;
    const ok = await edit.run(async () => {
      await client.createBotVersion(target.id, draftToConfig(editing.draft), target.revision);
      await onChanged();
    });
    if (ok) {
      setEditing(null);
      edit.clear();
    }
  };

  const selectedConfig = selected?.current_version?.config;
  const selectedToolName = selectedConfig?.tool?.name ?? "";
  const selectedSoul = selectedConfig?.conventions ?? "";
  const selectedStatus = selected ? statusOf(selected) : null;

  return (
    <section aria-label="Agent 预设">
      <div className="panel__head">
        <h4 className="section__title">Agent 预设</h4>
        <div className="row__actions">
          {canToggleArchived && (
            <button
              type="button"
              className={`button button--sm${showArchived ? " button--primary" : ""}`}
              aria-pressed={showArchived}
              onClick={onToggleArchived}
            >
              显示已归档
            </button>
          )}
          {canCreateBot && (
            <button type="button" className="button button--sm" onClick={openCreate}>
              <IconPlus size={14} />
              新建预设
            </button>
          )}
        </div>
      </div>
      <p className="label section__note">
        每个预设 = 角色 + 一个已安装的 Agent 工具 + Soul（行为设定）；派活时选一个预设。改完即生效，已派出的任务不受影响。
      </p>
      <Alert message={restoreAction.error} />

      {bots === null && <p className="label loading-line">正在读取 Agent 预设……</p>}

      {bots !== null && bots.length === 0 &&
        (projectArchived ? (
          <p className="label">这个项目还没有 Agent 预设。</p>
        ) : confirmedNodes.length === 0 ? (
          <div style={COLD_START_BOX}>
            <h5 style={{ margin: 0 }}>还没有可用机器</h5>
            <p className="label" style={{ margin: 0 }}>
              先到「节点」页接入一台机器、发起观测检查并确认身份，才能看到它上面已经装了哪些 Agent。
            </p>
          </div>
        ) : tools.length === 0 ? (
          <div style={COLD_START_BOX}>
            <h5 style={{ margin: 0 }}>机器上还没探测到可用的 Agent 工具</h5>
            <p className="label" style={{ margin: 0 }}>
              先到「节点」页对机器点一次「重新检查」，确认机器上装了 Agent 工具，再回来一键选用。
            </p>
          </div>
        ) : (
          <>
            <p className="label section__note">
              选一个机器上已经装好的 Agent，点一下就能就绪。以后要拆多个角色，再「新建预设」。
            </p>
            <div style={TOOL_CARD_GRID} role="list" aria-label="已安装的 Agent 工具">
              {tools.map((tool) => (
                <div key={tool.name} role="listitem" style={TOOL_CARD}>
                  <div className="row__headline" style={{ justifyContent: "space-between" }}>
                    <span className="row__title mono">{tool.name}</span>
                    <span className="badge badge--ok">已安装</span>
                  </div>
                  <p className="label" style={{ margin: 0 }}>
                    版本 {tool.version || "未报告"}
                  </p>
                  <p className="label" style={{ margin: 0 }}>
                    可用机器：{tool.machines.join("、")}
                  </p>
                  <div style={{ marginTop: 8 }}>
                    <button
                      type="button"
                      className="button button--sm button--primary"
                      disabled={quick.busy}
                      onClick={() => void createFromTool(tool)}
                    >
                      {quick.busy && quickTool === tool.name
                        ? `正在创建 ${tool.name} 预设……`
                        : `就用 ${tool.name} 开始`}
                    </button>
                  </div>
                </div>
              ))}
            </div>
            <Alert message={quick.error} />
          </>
        ))}

      {bots !== null && bots.length > 0 && (
        <div style={PRESET_LAYOUT}>
          <ul className="rows" aria-label="Agent 预设列表">
            {bots.map((bot) => {
              const status = statusOf(bot);
              const role = bot.current_version?.config.role ?? "";
              const toolName = bot.current_version?.config.tool?.name ?? "";
              const active = selected?.id === bot.id;
              return (
                <li
                  key={bot.id}
                  className={`row row--selectable${active ? " row--selected" : ""}`}
                  tabIndex={0}
                  data-selectable-row="true"
                  onClick={(ev) => handleSelectableRowClick(ev, () => selectBot(bot.id))}
                  onKeyDown={(ev) => handleSelectableRowKeyDown(ev, () => selectBot(bot.id))}
                >
                  <div>
                    <div className="row__headline">
                      <span className="row__title">{bot.name}</span>
                      <span className={status.className}>{status.label}</span>
                    </div>
                    <p className="label" style={{ margin: 0 }}>
                      {role || "未设角色"} · <span className="mono">{toolName || "未设工具"}</span>
                    </p>
                  </div>
                </li>
              );
            })}
          </ul>
          {selected !== null && selectedStatus !== null && (
            <div style={PRESET_DETAIL} aria-label={`预设详情：${selected.name}`}>
              <div style={PRESET_DETAIL_HEAD}>
                <div className="row__headline">
                  <span className="row__title">{selected.name}</span>
                  <span className={selectedStatus.className}>{selectedStatus.label}</span>
                </div>
                <div className="row__actions">
                  {!selected.archived_at && canEditPreset && (
                    <button
                      type="button"
                      className="button button--sm button--primary"
                      onClick={() => openEdit(selected)}
                    >
                      编辑
                    </button>
                  )}
                  {!selected.archived_at && (canUpdateBot || canArchiveBot) && (
                    <div style={{ position: "relative", display: "inline-flex" }}>
                      <button
                        type="button"
                        className="button button--sm"
                        aria-haspopup="menu"
                        aria-expanded={menuOpen}
                        onClick={() => setMenuOpen((open) => !open)}
                      >
                        更多 ▾
                      </button>
                      {menuOpen && (
                        <div role="menu" aria-label="预设维护" style={PRESET_MENU}>
                          {canUpdateBot && (
                            <>
                              <button
                                type="button"
                                role="menuitem"
                                className="button button--sm button--quiet"
                                disabled={toggleAction.busy}
                                onClick={() => {
                                  setMenuOpen(false);
                                  void toggleEnabled(selected);
                                }}
                              >
                                {selected.enabled ? "停用" : "启用"}
                              </button>
                              <button
                                type="button"
                                role="menuitem"
                                className="button button--sm button--quiet"
                                disabled={concurrencyAction.busy}
                                onClick={() => {
                                  setMenuOpen(false);
                                  openConcurrency(selected);
                                }}
                              >
                                调整并发名额上限
                              </button>
                              <button
                                type="button"
                                role="menuitem"
                                className="button button--sm button--quiet"
                                onClick={() => {
                                  setMenuOpen(false);
                                  openRename(selected);
                                }}
                              >
                                改名
                              </button>
                            </>
                          )}
                          {canArchiveBot && (
                            <button
                              type="button"
                              role="menuitem"
                              className="button button--sm button--quiet"
                              onClick={() => {
                                setMenuOpen(false);
                                archiveAction.clear();
                                setArchiveTarget(selected);
                              }}
                            >
                              归档预设
                            </button>
                          )}
                        </div>
                      )}
                    </div>
                  )}
                  {selected.archived_at && canRestoreBot && (
                    <button
                      type="button"
                      className="button button--sm button--primary"
                      disabled={restoreAction.busy}
                      onClick={() => void submitRestore(selected)}
                    >
                      恢复预设
                    </button>
                  )}
                </div>
              </div>
              <Facts
                rows={[
                  ["角色", selectedConfig?.role || "—"],
                  [
                    "编程工具",
                    <span>
                      <span className="mono">{selectedToolName || "—"}</span>
                      {selectedToolName !== "" && (
                        <>
                          {" "}
                          <span className="label" style={{ margin: 0 }}>
                            {installedNote(selectedToolName)}
                          </span>
                        </>
                      )}
                    </span>,
                  ],
                ]}
              />
              <div style={PRESET_SOUL_BOX}>
                <div className="row__headline" style={{ justifyContent: "space-between" }}>
                  <span style={{ fontWeight: 600 }}>Soul（行为设定）</span>
                  <span className="label" style={{ margin: 0 }}>
                    写进每次任务上下文 · 支持 Markdown
                  </span>
                </div>
                <div style={{ marginTop: 6 }}>
                  {selectedSoul.trim() !== "" ? (
                    <SoulMarkdown source={selectedSoul} />
                  ) : (
                    <span className="label">还没有 Soul 内容</span>
                  )}
                </div>
              </div>
              <details style={ADVANCED_DETAILS}>
                <summary style={ADVANCED_SUMMARY}>技术详情（预设 ID、并发名额上限）</summary>
                <Facts
                  rows={[
                    ["预设 ID", <CopyableValue value={selected.id} label="复制预设 ID" />],
                    ["并发名额上限", <span className="mono">{selected.max_concurrency}</span>],
                  ]}
                />
              </details>
            </div>
          )}
        </div>
      )}
      <Alert message={toggleAction.error} />

      <Drawer
        open={creating}
        width="lg"
        title="新建 Agent 预设"
        subtitle="给这个 Agent 起个名字、定个角色，选一个已安装的编程工具，再写它的 Soul（行为设定）。"
        onClose={closeCreate}
        dirty={
          name !== "" ||
          maxConcurrency !== "1" ||
          JSON.stringify(draft) !== JSON.stringify(createBaseline)
        }
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeCreate}
              disabled={create.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitCreate()}
              disabled={create.busy || !canSubmitCreate}
            >
              创建预设
            </button>
          </>
        }
      >
        <form
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitCreate();
          }}
        >
          <BotConfigGroups
            draft={draft}
            onChange={setDraft}
            installedTools={tools}
            identity={{
              name,
              onNameChange: setName,
              maxConcurrency,
              onMaxConcurrencyChange: setMaxConcurrency,
            }}
          />
        </form>
        <Alert message={create.error} />
      </Drawer>

      <Drawer
        open={editing !== null}
        width="lg"
        title={editing ? `${editing.bot.name} · 编辑预设` : "编辑预设"}
        subtitle="改完点保存即可；后端会把它记成一个新版本，已经派出去的任务不受影响。"
        onClose={closeEdit}
        dirty={
          editing !== null &&
          JSON.stringify(editing.draft) !== JSON.stringify(draftFromBot(editing.bot))
        }
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeEdit}
              disabled={edit.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitEdit()}
              disabled={edit.busy || !canSubmitEdit}
            >
              保存
            </button>
          </>
        }
      >
        <form
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitEdit();
          }}
        >
          <BotConfigGroups
            draft={editing?.draft ?? emptyDraft()}
            onChange={(next) => setEditing((cur) => (cur ? { ...cur, draft: next } : cur))}
            installedTools={tools}
          />
        </form>
        <Alert message={edit.error} />
      </Drawer>

      <ModalDialog
        open={concurrencyTarget !== null}
        title={
          concurrencyTarget
            ? `调整并发名额上限：${concurrencyTarget.bot.name}`
            : "调整并发名额上限"
        }
        subtitle="只影响之后的新派发；已经占用名额的执行会继续占用，直到它们结束或被确认释放。"
        onClose={closeConcurrency}
        dirty={
          concurrencyTarget !== null &&
          concurrencyTarget.value !== String(concurrencyTarget.bot.max_concurrency)
        }
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeConcurrency}
              disabled={concurrencyAction.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitConcurrency()}
              disabled={concurrencyAction.busy || !validConcurrencyEdit}
            >
              保存并发上限
            </button>
          </>
        }
      >
        <form
          style={FORM_STACK}
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitConcurrency();
          }}
        >
          <Field label="并发名额上限" info={BOT_MAX_CONCURRENCY_EDIT_INFO}>
            <TextInput
              aria-label="并发名额上限"
              mono
              type="number"
              min={1}
              value={concurrencyTarget?.value ?? ""}
              onChange={(ev) =>
                setConcurrencyTarget((cur) => (cur ? { ...cur, value: ev.target.value } : cur))
              }
            />
          </Field>
        </form>
        <Alert message={concurrencyAction.error} />
      </ModalDialog>

      <ModalDialog
        open={renameTarget !== null}
        title="修改预设名字"
        subtitle="只改预设的显示名，不改它的角色、工具与 Soul；保存会带上页面读到的修订。"
        onClose={closeRename}
        dirty={renameDirty}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeRename}
              disabled={renameAction.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitRename()}
              disabled={renameAction.busy || (renameTarget?.name.trim() ?? "") === ""}
            >
              保存名字
            </button>
          </>
        }
      >
        <form
          style={FORM_STACK}
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitRename();
          }}
        >
          <Field label="预设名字" info={BOT_NAME_INFO}>
            <TextInput
              aria-label="新的预设名字"
              value={renameTarget?.name ?? ""}
              placeholder="例如：通用开发 · pi"
              onChange={(ev) =>
                setRenameTarget((cur) => (cur ? { ...cur, name: ev.target.value } : cur))
              }
            />
          </Field>
        </form>
        <Alert message={renameAction.error} />
      </ModalDialog>

      <ConfirmDialog
        open={archiveTarget !== null}
        danger
        title="归档预设"
        description={
          archiveTarget
            ? `归档预设「${archiveTarget.name}」后，它不再出现在默认清单与派发选择里；已有执行与配置保持不变，可随时恢复。`
            : "归档后预设不再出现在默认清单与派发选择里；已有执行与配置保持不变，可随时恢复。"
        }
        confirmLabel="确认归档"
        cancelLabel="先不归档"
        busy={archiveAction.busy}
        onCancel={() => {
          if (archiveAction.busy) return;
          setArchiveTarget(null);
          archiveAction.clear();
        }}
        onConfirm={() => void submitArchive()}
      >
        <Alert message={archiveAction.error} />
      </ConfirmDialog>
    </section>
  );
}

/** renderSoulInline 渲染 Soul 预览里的行内 Markdown：**粗体** 与 `行内代码`。 */
function renderSoulInline(text: string, keyPrefix: string): ReactNode[] {
  const nodes: ReactNode[] = [];
  const pattern = /(\*\*[^*]+\*\*|`[^`]+`)/g;
  let last = 0;
  let index = 0;
  let match: RegExpExecArray | null;
  while ((match = pattern.exec(text)) !== null) {
    if (match.index > last) nodes.push(text.slice(last, match.index));
    const token = match[0];
    const key = `${keyPrefix}-${index}`;
    if (token.startsWith("**")) {
      nodes.push(<strong key={key}>{token.slice(2, -2)}</strong>);
    } else {
      nodes.push(<code key={key}>{token.slice(1, -1)}</code>);
    }
    last = match.index + token.length;
    index += 1;
  }
  if (last < text.length) nodes.push(text.slice(last));
  return nodes;
}

/**
 * SoulMarkdown 把 Soul 的多行 Markdown 渲染成只读预览（#105）：
 * 支持 `# / ## / ###` 标题、`- ` 列表、`**粗体**` 与行内代码；其余按普通段落。
 */
function SoulMarkdown(props: { source: string }): JSX.Element {
  const blocks: JSX.Element[] = [];
  let listItems: string[] = [];
  const flushList = () => {
    if (listItems.length === 0) return;
    const items = listItems;
    listItems = [];
    const key = `ul-${blocks.length}`;
    blocks.push(
      <ul key={key} style={{ margin: "4px 0 8px 18px", padding: 0 }}>
        {items.map((item, itemIndex) => (
          <li key={`${key}-${itemIndex}`}>{renderSoulInline(item, `${key}-${itemIndex}`)}</li>
        ))}
      </ul>,
    );
  };
  for (const raw of props.source.split("\n")) {
    const line = raw.trim();
    if (line.startsWith("- ")) {
      listItems.push(line.slice(2));
      continue;
    }
    flushList();
    if (line === "") continue;
    const key = `block-${blocks.length}`;
    if (line.startsWith("### ")) {
      blocks.push(
        <h4 key={key} style={{ margin: "10px 0 4px", fontSize: 13 }}>
          {renderSoulInline(line.slice(4), key)}
        </h4>,
      );
    } else if (line.startsWith("## ")) {
      blocks.push(
        <h3 key={key} style={{ margin: "12px 0 6px", fontSize: 14 }}>
          {renderSoulInline(line.slice(3), key)}
        </h3>,
      );
    } else if (line.startsWith("# ")) {
      blocks.push(
        <h2 key={key} style={{ margin: "12px 0 6px", fontSize: 15 }}>
          {renderSoulInline(line.slice(2), key)}
        </h2>,
      );
    } else {
      blocks.push(
        <p key={key} style={{ margin: "4px 0" }}>
          {renderSoulInline(line, key)}
        </p>,
      );
    }
  }
  flushList();
  if (blocks.length === 0) return <span className="label">（还没有 Soul 内容）</span>;
  return <div>{blocks}</div>;
}

/** BotConfigDraft 是 Agent 预设表单的原始输入：列表先按文本收，提交时才转换。 */
type BotConfigDraft = {
  role: string;
  toolName: string;
  allowedTools: string;
  scope: string;
  costCategory: string;
  /** Soul（行为设定）：多行 Markdown，提交到 config.conventions。 */
  soul: string;
};

function emptyDraft(toolName = "", soul = ""): BotConfigDraft {
  return {
    role: "",
    toolName,
    allowedTools: "",
    scope: "",
    costCategory: "unknown",
    soul,
  };
}

function draftFromBot(bot: BotView): BotConfigDraft {
  const config = bot.current_version?.config;
  if (!config) return emptyDraft();
  return {
    role: config.role ?? "",
    toolName: config.tool?.name ?? "",
    allowedTools: (config.allowed_tools ?? []).join(", "),
    scope: (config.scope ?? []).join(", "),
    costCategory: config.cost_source?.category ?? "unknown",
    soul: config.conventions ?? "",
  };
}

/**
 * draftToConfig 只把表单里的字面值搬成请求体，不做补全：缺什么由服务端拒绝。
 * 三个上下文预算字节数界面不再提供输入（#105），这里按既有默认值附带。
 */
function draftToConfig(draft: BotConfigDraft): BotConfigView {
  const toolName = draft.toolName.trim();
  const allowed = splitList(draft.allowedTools);
  const config: BotConfigView = {
    role: draft.role.trim(),
    scope: splitList(draft.scope),
    tool: { name: toolName, mode: "interactive-pty" },
    allowed_tools: allowed.length > 0 ? allowed : toolName ? [toolName] : [],
    cost_source: { category: draft.costCategory, known: draft.costCategory !== "unknown" },
    budget: { ...BOT_BUDGET_DEFAULTS },
    materials: [],
  };
  if (draft.soul.trim() !== "") config.conventions = draft.soul.trim();
  return config;
}

function splitList(raw: string): string[] {
  return raw
    .split(",")
    .map((part) => part.trim())
    .filter((part) => part !== "");
}

/**
 * BotConfigGroups 是 Agent 预设的表单（#105）：
 *   - 身份：预设名字（仅新建）/ 角色；
 *   - 编程工具：下拉只列已确认机器上探测到的已安装工具，并标注可用机器；
 *   - Soul（行为设定）：多行 Markdown 文本框 + 「预览 Markdown」；
 *   - 高级设置折叠区：并发名额上限（仅新建，属于预设本体）与成本来源；
 *     允许的工具与作用域另收在一个折叠区里。
 * 三个上下文预算字节数已从界面移除，提交时按默认值附带。
 */
function BotConfigGroups(props: {
  draft: BotConfigDraft;
  onChange: (next: BotConfigDraft) => void;
  identity?: {
    name: string;
    onNameChange: (value: string) => void;
    maxConcurrency: string;
    onMaxConcurrencyChange: (value: string) => void;
  };
  /** 已确认机器上探测到的可用工具（可信快照汇总）：只列这些做可选项（#105）。 */
  installedTools?: InstalledTool[];
  /** 高级项是否默认展开。 */
  advancedOpen?: boolean;
}): JSX.Element {
  const { draft, identity, onChange } = props;
  const set = (patch: Partial<BotConfigDraft>) => onChange({ ...draft, ...patch });
  const installed = props.installedTools ?? [];
  const [schedulingOpen, setSchedulingOpen] = useState(props.advancedOpen === true);
  const [toolScopeOpen, setToolScopeOpen] = useState(props.advancedOpen === true);
  const [soulPreviewOpen, setSoulPreviewOpen] = useState(false);
  const toolValue = draft.toolName.trim();
  // 编辑一个工具当前没装在已确认机器上的预设时，保留原值供保存，不偷偷换成别的工具。
  const staleTool = toolValue !== "" && !installed.some((tool) => tool.name === toolValue);
  return (
    <>
      <fieldset className="itemset">
        <legend style={GROUP_LEGEND}>身份</legend>
        <div style={GROUP_GRID}>
          {identity && (
            <Field label="预设名字" info={BOT_NAME_INFO}>
              <TextInput
                aria-label="预设名字"
                value={identity.name}
                onChange={(ev) => identity.onNameChange(ev.target.value)}
                placeholder="例如：通用开发 · pi"
              />
            </Field>
          )}
          <Field label="角色" info={BOT_ROLE_INFO}>
            <TextInput
              aria-label="角色"
              value={draft.role}
              onChange={(ev) => set({ role: ev.target.value })}
              placeholder="例如：通用开发工程师"
            />
          </Field>
        </div>
      </fieldset>

      <fieldset className="itemset">
        <legend style={GROUP_LEGEND}>编程工具</legend>
        <div style={GROUP_GRID}>
          <Field label="编程工具" hint="只列已确认机器上已安装的工具" info={BOT_TOOL_INFO}>
            <Select
              aria-label="编程工具"
              value={toolValue}
              onChange={(ev) => set({ toolName: ev.target.value })}
            >
              {toolValue === "" && <option value="">（还没有已安装的工具可选）</option>}
              {staleTool && (
                <option value={toolValue}>
                  {toolValue}（当前预设用 · 未在任何已确认机器上探测到）
                </option>
              )}
              {installed.map((tool) => (
                <option key={tool.name} value={tool.name}>
                  {tool.name}（已安装在 {tool.machines.join("、")}）
                </option>
              ))}
            </Select>
          </Field>
        </div>
        <p className="label" style={{ margin: "6px 0 0" }}>
          没装在这台机器上的工具不会出现在这里，避免选完派活才发现用不了。
        </p>
        <details style={ADVANCED_DETAILS} open={toolScopeOpen}>
          <summary
            style={ADVANCED_SUMMARY}
            onClick={(ev) => {
              ev.preventDefault();
              setToolScopeOpen((open) => !open);
            }}
          >
            高级：允许的工具 · 作用域（默认按工具名与当前目录）
          </summary>
          <div style={GROUP_GRID}>
            <Field label="允许的工具" hint="逗号分隔；留空时按工具名填入" info={BOT_ALLOWED_TOOLS_INFO}>
              <TextInput
                aria-label="允许的工具"
                mono
                placeholder="留空即只用这一个工具"
                value={draft.allowedTools}
                onChange={(ev) => set({ allowedTools: ev.target.value })}
              />
            </Field>
            <Field label="作用域" hint="逗号分隔" info={BOT_SCOPE_INFO}>
              <TextInput
                aria-label="作用域"
                mono
                placeholder="例如：. 或 src, web"
                value={draft.scope}
                onChange={(ev) => set({ scope: ev.target.value })}
              />
            </Field>
          </div>
        </details>
      </fieldset>

      <fieldset className="itemset">
        <legend style={GROUP_LEGEND}>Soul（行为设定）</legend>
        <Field
          label="Soul（行为设定）"
          hint="写进每次任务的上下文，告诉 Agent 该怎么做事、交付前要遵守什么。原名「约定」，支持 Markdown。"
          info={BOT_SOUL_INFO}
        >
          <TextArea
            aria-label="Soul（行为设定）"
            rows={7}
            style={SOUL_INPUT}
            value={draft.soul}
            onChange={(ev) => set({ soul: ev.target.value })}
            placeholder={"## 做事原则\n- 先读懂任务与验收标准，再动手\n- 交付前说明改了什么、为什么"}
          />
        </Field>
        <div style={{ display: "flex", justifyContent: "flex-end", marginTop: 6 }}>
          <button
            type="button"
            className="button button--sm button--quiet"
            aria-expanded={soulPreviewOpen}
            onClick={() => setSoulPreviewOpen((open) => !open)}
          >
            {soulPreviewOpen ? "收起预览" : "预览 Markdown"}
          </button>
        </div>
        {soulPreviewOpen && (
          <div style={SOUL_PREVIEW} aria-label="Soul Markdown 预览">
            <SoulMarkdown source={draft.soul} />
          </div>
        )}
      </fieldset>

      <fieldset className="itemset">
        <legend style={GROUP_LEGEND}>高级设置</legend>
        <details style={ADVANCED_DETAILS} open={schedulingOpen}>
          <summary
            style={ADVANCED_SUMMARY}
            onClick={(ev) => {
              ev.preventDefault();
              setSchedulingOpen((open) => !open);
            }}
          >
            高级设置（一般不用改）：{identity ? "并发名额上限 · " : ""}成本来源
          </summary>
          <div style={GROUP_GRID}>
            {identity && (
              <Field label="并发名额上限" info={BOT_CONCURRENCY_INFO}>
                <TextInput
                  aria-label="并发名额上限"
                  mono
                  placeholder="例如：1"
                  value={identity.maxConcurrency}
                  onChange={(ev) => identity.onMaxConcurrencyChange(ev.target.value)}
                />
              </Field>
            )}
            <Field label="成本来源" info={BOT_COST_INFO}>
              <Select
                aria-label="成本来源"
                value={draft.costCategory}
                onChange={(ev) => set({ costCategory: ev.target.value })}
              >
                <option value="unknown">未知</option>
                <option value="subscription">订阅</option>
                <option value="api_key">API 密钥</option>
                <option value="local">本地</option>
              </Select>
            </Field>
          </div>
        </details>
      </fieldset>
    </>
  );
}

function labelOfRepo(repositories: RepositoryView[], repoId: string): string {
  const found = repositories.find((repo) => repo.id === repoId);
  return found ? found.logical_key : repoId;
}

function labelOfNode(nodes: NodeView[], nodeId: string): string {
  const found = nodes.find((node) => node.id === nodeId);
  return found ? found.display_name : nodeId;
}
