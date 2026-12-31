// 项目页：主从双栏工作台（左列项目清单，右列项目详情三个子页签：仓库 / Bot 成员 / 项目材料）。
// 新建 / 改名走模态框，仓库与落盘机器合并成一页（见 RepositoryPage.tsx，#104），Bot 走分组抽屉，
// 首屏不再铺开 11 个字段的表单墙。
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
  LuWuClient,
  MaterialView,
  NodeView,
  ProjectView,
  RepositoryView,
} from "../../api/client";
import { EntityPeekDrawer, type PeekTarget } from "../peek/EntityPeekDrawer";
import { RepositorySection } from "./RepositoryPage";
import {
  Alert,
  ConfirmDialog,
  CopyButton,
  Drawer,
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
import { IconEye, IconFolder, IconPlus } from "../ui/icons";
import { hasClientMethod } from "../ui/provision";

export type ProjectsPageProps = {
  client: LuWuClient;
  /** 从项目跳到任务页时带上这个项目的 id。 */
  onOpenTasks?: (projectId: string) => void;
  /** 去「节点」页（全局机器）：项目跑道不再把节点当步骤，只在没有已确认机器时给一条提示。 */
  onOpenNodes?: () => void;
  /** 外壳里当前选中的项目：配合 initialTab 打开时自动选中它。 */
  activeProjectId?: string;
  /** 从侧栏子入口进来时直接落到对应子页签（仓库 / Bot 成员 / 项目材料）；旧入口 "bindings" 也落到仓库。 */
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

const BOT_NAME_INFO: InfoContent = {
  summary: "Bot 在项目里的显示名。",
  examples: [{ value: "实现 Bot" }],
};

const BOT_CONCURRENCY_INFO: InfoContent = {
  summary: "同一个 Bot 同时派发的执行数上限，默认 1。",
  constraints: ["正整数"],
  examples: [{ value: "1" }],
};

const BOT_ROLE_INFO: InfoContent = {
  summary: "Bot 承担的角色，会写进装配上下文。",
  examples: [{ value: "实现工程师" }],
};

const BOT_CONVENTIONS_INFO: InfoContent = {
  summary: "写进上下文的角色交付约定，可选。",
  examples: [{ value: "交付前先补测试" }],
};

const BOT_TOOL_INFO: InfoContent = {
  summary: "节点上已安装的编程工具名。",
  constraints: ["与节点上实际安装的工具名一致"],
  examples: [{ value: "codex" }, { value: "claude" }, { value: "pi" }],
};

const BOT_ALLOWED_TOOLS_INFO: InfoContent = {
  summary: "允许这个 Bot 选用的工具清单，逗号分隔；留空时按工具名填入。",
  constraints: ["只能在其内选用"],
  examples: [{ value: "codex, claude" }],
};

const BOT_SCOPE_INFO: InfoContent = {
  summary: "Bot 可改动的仓库相对路径，逗号分隔。",
  examples: [{ value: "." }, { value: "src, web" }],
};

const BOT_INPUT_LIMIT_INFO: InfoContent = {
  summary: "一次装配允许的输入字节预算，默认 200000。",
  examples: [{ value: "200000" }],
};

const BOT_RESERVED_OUTPUT_INFO: InfoContent = {
  summary: "一次装配为输出预留的字节预算，默认 40000。",
  examples: [{ value: "40000" }],
};

const BOT_RESERVED_SYSTEM_INFO: InfoContent = {
  summary: "一次装配为系统提示预留的字节预算，默认 20000。",
  examples: [{ value: "20000" }],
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

/**
 * 项目子页签（#104）：仓库与落盘记录合并成「仓库」一页，不再有独立的「仓库绑定」页签。
 * "bindings" 只作为旧入口（侧栏子菜单 / 命令面板 / 旧地址栏）的别名保留，一律落到「仓库」。
 */
type ProjectTab = "repos" | "bindings" | "bots" | "materials";

/** 真正渲染出来的子页签：bindings 被并进 repos。 */
type VisibleTab = "repos" | "bots" | "materials";

const PROJECT_TABS: readonly ProjectTab[] = ["repos", "bindings", "bots", "materials"];

function isProjectTab(value: string | undefined): value is ProjectTab {
  return value !== undefined && (PROJECT_TABS as readonly string[]).includes(value);
}

/** normalizeTab 把旧的 bindings 子入口并到「仓库」；不认识的取值回到默认的「仓库」。 */
function normalizeTab(value: string | undefined): VisibleTab {
  if (value === "bots" || value === "materials") return value;
  return "repos";
}

/** 常见编程工具预设：节点能力快照读不到时也能一键点选，不用手敲。 */
const DEFAULT_TOOL_PRESETS = ["codex", "claude", "pi"];

/** 合并探测到的工具名与预设工具名，保持顺序并去重。 */
function mergeToolNames(detected: string[]): string[] {
  const out: string[] = [];
  for (const raw of [...detected, ...DEFAULT_TOOL_PRESETS]) {
    const name = raw.trim();
    if (name !== "" && !out.includes(name)) out.push(name);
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
                onOpenNodes={props.onOpenNodes}
                onRemove={openRemoveProject}
                onProjectChanged={async () => {
                  await refresh();
                  props.onProjectsChanged?.();
                }}
              />
            ) : (
              <div className="empty">
                <strong>从左侧选择一个项目</strong>
                点一下项目这一行（或「查看项目」），在右侧查看逻辑仓库、仓库绑定与 Bot 成员。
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
  onOpenNodes?: () => void;
  /** 请求移除当前项目：确认弹窗由项目页统一持有（删除后详情会被卸载）。 */
  onRemove: (project: ProjectView) => void;
  /** 项目本身发生写操作（例如恢复归档）后刷新项目列表并通知外壳。 */
  onProjectChanged: () => Promise<void>;
}): JSX.Element {
  const { client, project, initialTab, onRename, onOpenTasks, onOpenNodes, onRemove, onProjectChanged } = props;
  const [tab, setTabState] = useState<VisibleTab>(() => normalizeTab(initialTab));
  // 跑道等既有入口仍可能点 setTab("bindings")：统一收口到「仓库」页，旧入口不落空。
  const setTab = useCallback((next: ProjectTab) => setTabState(normalizeTab(next)), []);

  useEffect(() => {
    if (isProjectTab(initialTab)) setTabState(normalizeTab(initialTab));
  }, [initialTab]);
  const [repositories, setRepositories] = useState<RepositoryView[] | null>(null);
  const [bindings, setBindings] = useState<BindingView[] | null>(null);
  const [bots, setBots] = useState<BotView[] | null>(null);
  const [materials, setMaterials] = useState<MaterialView[] | null>(null);
  // 每个列表的「显示已归档」开关默认关闭：关闭时列表方法只传项目 id，契约与既有行为一致（#84）。
  const [showArchivedRepos, setShowArchivedRepos] = useState(false);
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
        // 仓库页合并后落盘记录跟着仓库一起列出 / 收起（#104）：同一个「查看已归档仓库」开关。
        showArchivedRepos ? client.listBindings(project.id, true) : client.listBindings(project.id),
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
  }, [client, project.id, showArchivedRepos, showArchivedBots, showArchivedMaterials]);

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

  // 两步就绪跑道（#103）：机器是 workspace 级全局资源，项目跑道只算「仓库（含绑定）」与
  // 「Agent 预设」两步，节点不再是项目的一步。只按当前已读到的 repositories / bindings / bots
  // 计算，绝不编造状态。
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
      key: "repo",
      label: "仓库（含绑定）",
      done: repoCount > 0 && confirmedBindings > 0,
      summary:
        repoCount === 0
          ? "还没有登记仓库"
          : confirmedBindings > 0
            ? `已登记 ${repoCount} 个仓库、已确认 ${confirmedBindings} 条绑定`
            : `已登记 ${repoCount} 个仓库，还没有确认绑定`,
      action:
        repoCount === 0
          ? { label: "去登记仓库", onClick: () => setTab("repos") }
          : confirmedBindings === 0
            ? { label: "去确认绑定", onClick: () => setTab("bindings") }
            : undefined,
    },
    {
      key: "bot",
      label: "Agent 预设",
      done: usableBots > 0,
      summary:
        botRows.length === 0
          ? "还没有 Agent 预设"
          : `可用 Agent 预设 ${usableBots}/${botRows.length} 个`,
      action: usableBots > 0 ? undefined : { label: "去准备 Agent 预设", onClick: () => setTab("bots") },
    },
  ];
  const readyCount = runwaySteps.filter((step) => step.done).length;
  const allReady = readyCount === runwaySteps.length;
  const runwayExpanded = runwayOverride ?? !allReady;
  // 全局机器是共享资源：项目页不把节点当步骤，只在全空间没有已确认机器时给一条去节点页的提示。
  const nodeHint =
    confirmedNodes > 0
      ? null
      : nodes.length === 0
        ? "还没有机器：先去「节点」页接入一台机器，接入一次所有项目共享。"
        : "还没有已确认的机器：去「节点」页完成身份确认后，这个项目才能在机器上干活。";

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
          项目已归档：各页签只读（仓库、绑定、Bot、材料与任务都不能新建或修改），恢复项目后才能继续操作。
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
                    ? "两步就绪：仓库（含绑定）与 Agent 预设均已就绪"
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
            {nodeHint && (
              <p className="label" role="note" style={{ margin: "8px 0 0" }} data-runway-node-hint="true">
                {nodeHint}{" "}
                {onOpenNodes && (
                  <button type="button" className="button button--sm" onClick={onOpenNodes}>
                    去节点页接入机器
                  </button>
                )}
              </p>
            )}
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
            { value: "repos", label: "仓库", count: repositories?.length },
            { value: "bots", label: "Bot 成员", count: bots?.length },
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
  const [draft, setDraft] = useState<BotConfigDraft>(emptyDraft);
  const [versioning, setVersioning] = useState<{ bot: BotView; draft: BotConfigDraft } | null>(null);
  const [concurrencyTarget, setConcurrencyTarget] = useState<{ bot: BotView; value: string } | null>(
    null,
  );
  // #84：Bot 改名 / 归档 / 恢复。
  const [renameTarget, setRenameTarget] = useState<{ bot: BotView; name: string } | null>(null);
  const [archiveTarget, setArchiveTarget] = useState<BotView | null>(null);
  // 编程工具快捷芯片：节点能力快照里观测到的可用工具在前，常见预设兜底在后。
  const [toolSuggestions, setToolSuggestions] = useState<string[]>(() => mergeToolNames([]));
  const create = useAction();
  const version = useAction();
  const toggleAction = useAction();
  const concurrencyAction = useAction();
  const renameAction = useAction();
  const archiveAction = useAction();
  const restoreAction = useAction();
  // 归档项目 = 逻辑删除（#88）：写入口一律收起；「显示已归档」只看客户端能力。
  const canToggleArchived = hasClientMethod(client, "archiveBot");
  const canCreateBot = !projectArchived;
  const canCreateVersion = !projectArchived;
  const canUpdateBot = hasClientMethod(client, "updateBot") && !projectArchived;
  const canArchiveBot = hasClientMethod(client, "archiveBot") && !projectArchived;
  const canRestoreBot = hasClientMethod(client, "restoreBot") && !projectArchived;

  // 只读有可信快照的节点的工具观测；读不到就退回预设，不编造工具名。
  const snapshotKey = nodes
    .filter((node) => Boolean(node.trusted_capability_snapshot_id))
    .map((node) => `${node.id}|${node.trusted_capability_snapshot_id}`)
    .join(",");

  useEffect(() => {
    if (!hasClientMethod(client, "listNodeCapabilities") || snapshotKey === "") {
      setToolSuggestions(mergeToolNames([]));
      return;
    }
    let cancelled = false;
    void (async () => {
      const detected: string[] = [];
      for (const entry of snapshotKey.split(",")) {
        const nodeId = entry.split("|")[0] ?? "";
        if (nodeId === "") continue;
        try {
          const caps = await client.listNodeCapabilities(nodeId);
          for (const cap of caps ?? []) {
            if (!cap.trusted) continue;
            for (const tool of cap.tools ?? []) {
              if (tool.available && tool.name) detected.push(tool.name);
            }
          }
        } catch {
          // 单个节点的能力读不到不影响其它节点与预设工具名。
        }
      }
      if (cancelled) return;
      setToolSuggestions(mergeToolNames(detected));
    })();
    return () => {
      cancelled = true;
    };
  }, [client, snapshotKey]);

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

  const openCreate = () => {
    create.clear();
    setVersioning(null);
    setName("");
    setMaxConcurrency("1");
    setDraft(emptyDraft());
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
  const submitCreate = async () => {
    const botName = name.trim();
    if (!botName) return;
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

  const openVersion = (bot: BotView) => {
    version.clear();
    setCreating(false);
    setVersioning({ bot, draft: draftFromBot(bot) });
  };
  const closeVersion = () => {
    if (version.busy) return;
    setVersioning(null);
    version.clear();
  };
  const submitVersion = async () => {
    if (!versioning) return;
    const ok = await version.run(async () => {
      await client.createBotVersion(
        versioning.bot.id,
        draftToConfig(versioning.draft),
        versioning.bot.revision,
      );
      await onChanged();
    });
    if (ok) {
      setVersioning(null);
      version.clear();
    }
  };

  return (
    <section aria-label="Bot 成员">
      <div className="panel__head">
        <h4 className="section__title">Bot 成员</h4>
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
              创建 Bot
            </button>
          )}
        </div>
      </div>
      <p className="label section__note">
        Bot 的改动永远是新增一个不可变版本：已有预检仍指向它当初装配的版本，不会在用户脚下换掉。
      </p>
      <Alert message={restoreAction.error} />

      {bots === null && <p className="label loading-line">正在读取 Bot……</p>}
      {bots !== null && bots.length === 0 && <p className="label">这个项目还没有 Bot。</p>}
      {bots !== null && bots.length > 0 && (
        <ul className="rows">
          {bots.map((bot) => {
            const archived = Boolean(bot.archived_at);
            return (
            <li className="row" key={bot.id}>
              <div>
                <div className="row__headline">
                  <span className="row__title">{bot.name}</span>
                  <span className="badge">{bot.enabled ? "已启用" : "已停用"}</span>
                  {archived && <span className="badge badge--warning">已归档</span>}
                  <span className="badge">修订 {bot.revision}</span>
                </div>
                <Facts
                  rows={[
                    ["Bot ID", <CopyableValue value={bot.id} label="复制 Bot ID" />],
                    ["并发名额上限", <span className="mono">{bot.max_concurrency}</span>],
                    [
                      "当前版本",
                      bot.current_version
                        ? `第 ${bot.current_version.number} 版 · ${bot.current_version.config.role || "—"} · ${
                            bot.current_version.config.tool?.name || "—"
                          }`
                        : "还没有版本",
                    ],
                    [
                      "版本摘要",
                      bot.current_version ? (
                        <span className="mono">{bot.current_version.content_digest.slice(0, 16)}</span>
                      ) : (
                        "—"
                      ),
                    ],
                  ]}
                />
              </div>
              <div className="row__actions">
                {!archived && canUpdateBot && (
                  <>
                    <button
                      type="button"
                      className="button button--sm"
                      onClick={() => void toggleEnabled(bot)}
                      disabled={toggleAction.busy}
                    >
                      {bot.enabled ? "停用" : "启用"}
                    </button>
                    <button
                      type="button"
                      className="button button--sm"
                      onClick={() => openConcurrency(bot)}
                      disabled={concurrencyAction.busy}
                    >
                      调整并发
                    </button>
                    <button
                      type="button"
                      className="button button--sm"
                      onClick={() => openRename(bot)}
                    >
                      改名
                    </button>
                  </>
                )}
                {!archived && canCreateVersion && (
                  <button type="button" className="button button--sm" onClick={() => openVersion(bot)}>
                    新增版本
                  </button>
                )}
                {!archived && canArchiveBot && (
                  <button
                    type="button"
                    className="button button--sm button--danger"
                    onClick={() => {
                      archiveAction.clear();
                      setArchiveTarget(bot);
                    }}
                  >
                    归档 Bot
                  </button>
                )}
                {archived && canRestoreBot && (
                  <button
                    type="button"
                    className="button button--sm button--primary"
                    disabled={restoreAction.busy}
                    onClick={() => void submitRestore(bot)}
                  >
                    恢复 Bot
                  </button>
                )}
              </div>
            </li>
            );
          })}
        </ul>
      )}
      <Alert message={toggleAction.error} />

      <Drawer
        open={creating}
        width="lg"
        title="创建 Bot"
        subtitle="先填名字、角色与编程工具三项核心；并发、作用域与预算已设推荐默认值，需要时展开高级设置。"
        onClose={closeCreate}
        dirty={
          name !== "" || maxConcurrency !== "1" || JSON.stringify(draft) !== JSON.stringify(emptyDraft())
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
              disabled={create.busy || !name.trim()}
            >
              创建 Bot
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
            toolSuggestions={toolSuggestions}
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
        open={versioning !== null}
        width="lg"
        title={versioning ? `${versioning.bot.name} · 新增不可变版本` : "新增不可变版本"}
        subtitle="改动会追加一个不可变版本，并带上页面读到的 Bot 修订。"
        onClose={closeVersion}
        dirty={
          versioning !== null &&
          JSON.stringify(versioning.draft) !== JSON.stringify(draftFromBot(versioning.bot))
        }
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeVersion}
              disabled={version.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitVersion()}
              disabled={version.busy}
            >
              保存新版本
            </button>
          </>
        }
      >
        <form
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitVersion();
          }}
        >
          <BotConfigGroups
            draft={versioning?.draft ?? emptyDraft()}
            onChange={(next) => setVersioning((cur) => (cur ? { ...cur, draft: next } : cur))}
            toolSuggestions={toolSuggestions}
            advancedOpen
          />
        </form>
        <Alert message={version.error} />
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
        title="修改 Bot 名字"
        subtitle="只改 Bot 的显示名，不改它已有的不可变版本；保存会带上页面读到的 Bot 修订。"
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
          <Field label="Bot 名字" info={BOT_NAME_INFO}>
            <TextInput
              aria-label="新的 Bot 名字"
              value={renameTarget?.name ?? ""}
              placeholder="例如：实现 Bot"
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
        title="归档 Bot"
        description={
          archiveTarget
            ? `归档 Bot「${archiveTarget.name}」后，它不再出现在默认清单与派发选择里；已有执行与不可变版本保持不变，可随时恢复。`
            : "归档后 Bot 不再出现在默认清单与派发选择里；已有执行与不可变版本保持不变，可随时恢复。"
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

/** BotConfigDraft 是配置表单的原始输入：数字与列表都先按文本收，提交时才转换。 */
type BotConfigDraft = {
  role: string;
  toolName: string;
  allowedTools: string;
  scope: string;
  inputLimit: string;
  reservedOutput: string;
  reservedSystem: string;
  costCategory: string;
  conventions: string;
};

function emptyDraft(): BotConfigDraft {
  return {
    role: "",
    toolName: "",
    allowedTools: "",
    scope: "",
    inputLimit: "200000",
    reservedOutput: "40000",
    reservedSystem: "20000",
    costCategory: "unknown",
    conventions: "",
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
    inputLimit: String(config.budget?.input_limit_bytes ?? ""),
    reservedOutput: String(config.budget?.reserved_output_bytes ?? ""),
    reservedSystem: String(config.budget?.reserved_system_bytes ?? ""),
    costCategory: config.cost_source?.category ?? "unknown",
    conventions: config.conventions ?? "",
  };
}

/** draftToConfig 只把表单里的字面值搬成请求体，不做补全：缺什么由服务端拒绝。 */
function draftToConfig(draft: BotConfigDraft): BotConfigView {
  const toolName = draft.toolName.trim();
  const allowed = splitList(draft.allowedTools);
  const config: BotConfigView = {
    role: draft.role.trim(),
    scope: splitList(draft.scope),
    tool: { name: toolName, mode: "interactive-pty" },
    allowed_tools: allowed.length > 0 ? allowed : toolName ? [toolName] : [],
    cost_source: { category: draft.costCategory, known: draft.costCategory !== "unknown" },
    budget: {
      input_limit_bytes: Number(draft.inputLimit),
      reserved_output_bytes: Number(draft.reservedOutput),
      reserved_system_bytes: Number(draft.reservedSystem),
    },
    materials: [],
  };
  if (draft.conventions.trim() !== "") config.conventions = draft.conventions.trim();
  return config;
}

function splitList(raw: string): string[] {
  return raw
    .split(",")
    .map((part) => part.trim())
    .filter((part) => part !== "");
}

/**
 * BotConfigGroups 把配置项分三组排布（身份与调度 / 编程工具与作用域 / 上下文预算与成本）。
 * 渐进式披露（Issue #68）：首屏只突出「Bot 名字、角色、编程工具名」三项核心，
 * 低频高级项（并发名额、约定、允许的工具、作用域、上下文预算与成本）收进语义化
 * `<details>`；控件始终留在 DOM 中，既有按 aria-label 查找的用法照常可用。
 * 创建 Bot 时额外带上只属于 Bot 本体的两项：名字与并发名额上限。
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
  /** 候选编程工具名（探测到的可用工具 + 常见预设），点一下就填入工具名。 */
  toolSuggestions?: string[];
  /** 高级项是否默认展开：新建时收起，追加版本时展开看全量配置。 */
  advancedOpen?: boolean;
}): JSX.Element {
  const { draft, identity, onChange } = props;
  const set = (patch: Partial<BotConfigDraft>) => onChange({ ...draft, ...patch });
  const tools = props.toolSuggestions ?? mergeToolNames([]);
  const [schedulingOpen, setSchedulingOpen] = useState(props.advancedOpen === true);
  const [toolScopeOpen, setToolScopeOpen] = useState(props.advancedOpen === true);
  const [budgetOpen, setBudgetOpen] = useState(props.advancedOpen === true);
  return (
    <>
      <fieldset className="itemset">
        <legend style={GROUP_LEGEND}>身份与调度</legend>
        <div style={GROUP_GRID}>
          {identity && (
            <Field label="Bot 名字" info={BOT_NAME_INFO}>
              <TextInput
                aria-label="Bot 名字"
                value={identity.name}
                onChange={(ev) => identity.onNameChange(ev.target.value)}
                placeholder="例如：实现 Bot"
              />
            </Field>
          )}
          <Field label="角色" info={BOT_ROLE_INFO}>
            <TextInput
              aria-label="角色"
              value={draft.role}
              onChange={(ev) => set({ role: ev.target.value })}
              placeholder="例如：实现工程师"
            />
          </Field>
        </div>
        <details style={ADVANCED_DETAILS} open={schedulingOpen}>
          <summary
            style={ADVANCED_SUMMARY}
            onClick={(ev) => {
              ev.preventDefault();
              setSchedulingOpen((open) => !open);
            }}
          >
            {identity
              ? "高级调度：并发名额上限 · 约定（已设推荐默认值）"
              : "高级：约定（可选）"}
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
            <Field label="约定（可选）" info={BOT_CONVENTIONS_INFO}>
              <TextInput
                aria-label="约定（可选）"
                value={draft.conventions}
                onChange={(ev) => set({ conventions: ev.target.value })}
                placeholder="例如：交付前先补测试"
              />
            </Field>
          </div>
        </details>
      </fieldset>

      <fieldset className="itemset">
        <legend style={GROUP_LEGEND}>编程工具与作用域</legend>
        <div style={GROUP_GRID}>
          <Field label="编程工具名" info={BOT_TOOL_INFO}>
            <TextInput
              aria-label="编程工具名"
              mono
              placeholder="例如：codex"
              value={draft.toolName}
              onChange={(ev) => set({ toolName: ev.target.value })}
            />
          </Field>
        </div>
        {tools.length > 0 && (
          <div
            className="chip-row"
            role="group"
            aria-label="候选编程工具"
            style={ADVANCED_DETAILS}
          >
            {tools.map((tool) => (
              <button
                key={tool}
                type="button"
                className="chip"
                aria-pressed={draft.toolName.trim() === tool}
                onClick={() => set({ toolName: tool })}
              >
                {tool}
              </button>
            ))}
          </div>
        )}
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
                placeholder="例如：codex, claude"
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
        <legend style={GROUP_LEGEND}>上下文预算与成本</legend>
        <details style={ADVANCED_DETAILS} open={budgetOpen}>
          <summary
            style={ADVANCED_SUMMARY}
            onClick={(ev) => {
              ev.preventDefault();
              setBudgetOpen((open) => !open);
            }}
          >
            高级：上下文预算与成本（已设推荐默认值 200000 / 40000 / 20000）
          </summary>
          <div style={GROUP_GRID}>
            <Field label="输入上限（字节）" info={BOT_INPUT_LIMIT_INFO}>
              <TextInput
                aria-label="输入上限（字节）"
                mono
                placeholder="200000"
                value={draft.inputLimit}
                onChange={(ev) => set({ inputLimit: ev.target.value })}
              />
            </Field>
            <Field label="预留输出（字节）" info={BOT_RESERVED_OUTPUT_INFO}>
              <TextInput
                aria-label="预留输出（字节）"
                mono
                placeholder="40000"
                value={draft.reservedOutput}
                onChange={(ev) => set({ reservedOutput: ev.target.value })}
              />
            </Field>
            <Field label="预留系统（字节）" info={BOT_RESERVED_SYSTEM_INFO}>
              <TextInput
                aria-label="预留系统（字节）"
                mono
                placeholder="20000"
                value={draft.reservedSystem}
                onChange={(ev) => set({ reservedSystem: ev.target.value })}
              />
            </Field>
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
