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
  LuWuClient,
  NodeView,
  ProjectView,
  ProvisionJobView,
  RepositoryView,
} from "../../api/client";
import { EntityPeekDrawer, type PeekTarget } from "../peek/EntityPeekDrawer";
import {
  Alert,
  CheckField,
  CopyButton,
  Drawer,
  EntityChip,
  Facts,
  Field,
  ModalDialog,
  SegmentedTabs,
  Select,
  TextInput,
  describeError,
  formatTime,
  handleSelectableRowClick,
  handleSelectableRowKeyDown,
  useAction,
  type InfoContent,
} from "../ui/controls";
import { IconCheck, IconEye, IconFolder, IconPlus, IconServer } from "../ui/icons";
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
  /** 从侧栏子入口进来时直接落到对应子页签（逻辑仓库 / 仓库绑定 / Bot 成员）。 */
  initialTab?: ProjectTab;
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

type ProjectTab = "repos" | "bindings" | "bots";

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
  const create = useAction();
  const rename = useAction();

  const refresh = useCallback(async () => {
    try {
      const page = await client.listProjects();
      setProjects(page.projects);
      setLoadError(null);
    } catch (err) {
      setLoadError(describeError(err));
    }
  }, [client]);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  const selected = (projects ?? []).find((p) => p.id === selectedId) ?? null;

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

          <div className="master-detail__detail">
            {selected ? (
              <ProjectDetail
                client={client}
                project={selected}
                initialTab={props.initialTab}
                onRename={openRename}
                onOpenTasks={props.onOpenTasks}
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
    </section>
  );
}

function ProjectDetail(props: {
  client: LuWuClient;
  project: ProjectView;
  initialTab?: ProjectTab;
  onRename: (project: ProjectView) => void;
  onOpenTasks?: (projectId: string) => void;
}): JSX.Element {
  const { client, project, initialTab, onRename, onOpenTasks } = props;
  const [tab, setTab] = useState<ProjectTab>(initialTab ?? "repos");

  useEffect(() => {
    if (initialTab) setTab(initialTab);
  }, [initialTab]);
  const [repositories, setRepositories] = useState<RepositoryView[] | null>(null);
  const [bindings, setBindings] = useState<BindingView[] | null>(null);
  const [bots, setBots] = useState<BotView[] | null>(null);
  const [nodes, setNodes] = useState<NodeView[]>([]);
  const [error, setError] = useState<string | null>(null);
  // 分发属于显式启用的托管路径：null 表示这个客户端报不了托管状态（旧服务 / 替身），
  // 那时只看客户端有没有分发接口；服务端明确报了 enabled=false 就不出现分发入口。
  const [managedEnabled, setManagedEnabled] = useState<boolean | null>(null);
  // 跨对象速览：在绑定列表里点仓库 / 节点芯片，不离开本页就滑出对应速览抽屉。
  const [peek, setPeek] = useState<PeekTarget | null>(null);
  // 换了项目之后，晚到的旧响应不许再写回来。
  const loadRef = useRef(0);

  const refresh = useCallback(async () => {
    const ticket = ++loadRef.current;
    setError(null);
    try {
      const [repos, binds, botList, nodeList] = await Promise.all([
        client.listRepositories(project.id),
        client.listBindings(project.id),
        client.listBots(project.id),
        client.listNodes().catch(() => [] as NodeView[]),
      ]);
      if (ticket !== loadRef.current) return;
      setRepositories(repos);
      setBindings(binds);
      setBots(botList);
      setNodes(nodeList);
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
  }, [client, project.id]);

  useEffect(() => {
    void refresh();
    return () => {
      loadRef.current += 1;
    };
  }, [refresh]);

  const canDistribute =
    hasClientMethod(client, "distributeRepository") && (managedEnabled === null || managedEnabled);

  return (
    <>
      <div className="panel__head">
        <h3 className="section__title" style={{ margin: 0 }}>
          {project.name}
        </h3>
        <div className="row__actions">
          <button type="button" className="button button--sm" onClick={() => onRename(project)}>
            改名
          </button>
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

      <Facts
        rows={[
          ["项目 ID", <CopyableValue value={project.id} label="复制项目 ID" />],
          ["修订", <span className="mono">{project.revision}</span>],
          ["创建时间", formatTime(project.created_at)],
        ]}
      />
      <Alert message={error} />

      <div style={{ marginTop: 14 }}>
        <SegmentedTabs<ProjectTab>
          label="项目子视图"
          value={tab}
          onChange={setTab}
          options={[
            { value: "repos", label: "逻辑仓库", count: repositories?.length },
            { value: "bindings", label: "仓库绑定", count: bindings?.length },
            { value: "bots", label: "Bot 成员", count: bots?.length },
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
            bindings={bindings}
            canDistribute={canDistribute}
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
            onChanged={refresh}
            onPeek={setPeek}
          />
        )}
        {tab === "bots" && (
          <BotSection client={client} projectId={project.id} bots={bots} onChanged={refresh} />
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
  bindings: BindingView[] | null;
  /** 分发入口只在托管路径显式启用、且客户端有分发接口时才出现。 */
  canDistribute: boolean;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const { client, projectId, repositories, nodes, bindings, canDistribute, onChanged } = props;
  const [open, setOpen] = useState(false);
  const [logicalKey, setLogicalKey] = useState("");
  const [baseline, setBaseline] = useState("");
  const [distributing, setDistributing] = useState<RepositoryView | null>(null);
  const action = useAction();

  const openDialog = () => {
    action.clear();
    setLogicalKey("");
    setBaseline("");
    setOpen(true);
  };
  const closeDialog = () => {
    if (action.busy) return;
    setOpen(false);
    action.clear();
  };
  const submit = async () => {
    const key = logicalKey.trim();
    if (!key) return;
    const ok = await action.run(async () => {
      await client.createRepository(projectId, key, baseline);
      await onChanged();
    });
    if (ok) {
      setOpen(false);
      action.clear();
    }
  };

  return (
    <section aria-label="逻辑仓库">
      <div className="panel__head">
        <h4 className="section__title">逻辑仓库</h4>
        <button type="button" className="button button--sm" onClick={openDialog}>
          <IconPlus size={14} />
          登记仓库
        </button>
      </div>
      <p className="label section__note">一个逻辑仓库对应一份源码基线；绑定负责把它落到具体节点上的目录。</p>

      {repositories === null && <p className="label loading-line">正在读取仓库……</p>}
      {repositories !== null && repositories.length === 0 && (
        <p className="label">这个项目还没有登记逻辑仓库。</p>
      )}
      {repositories !== null && repositories.length > 0 && (
        <ul className="rows">
          {repositories.map((repo) => (
            <li className="row" key={repo.id}>
              <div>
                <div className="row__headline">
                  <IconFolder size={14} />
                  <span className="row__title">{repo.logical_key}</span>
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
              </div>
              {canDistribute && (
                <div className="row__actions">
                  <button
                    type="button"
                    className="button button--sm"
                    onClick={() => setDistributing(repo)}
                  >
                    <IconServer size={14} />
                    分发到节点
                  </button>
                </div>
              )}
            </li>
          ))}
        </ul>
      )}

      {canDistribute && distributing && (
        <DistributionDrawer
          key={distributing.id}
          client={client}
          projectId={projectId}
          repo={distributing}
          nodes={nodes}
          bindings={bindings}
          onClose={() => setDistributing(null)}
          onChanged={onChanged}
        />
      )}

      <ModalDialog
        open={open}
        title="登记逻辑仓库"
        subtitle="默认基线可选：留空表示暂不指定基线，保存时不做任何补全。"
        onClose={closeDialog}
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
        </form>
        <Alert message={action.error} />
      </ModalDialog>
    </section>
  );
}

// --------------------------------------------------------------- 分发到节点

const DIST_ACTIONS: CSSProperties = { display: "flex", gap: 8, flexWrap: "wrap", marginTop: 10 };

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
  bindings: BindingView[] | null;
  onClose: () => void;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const { client, projectId, repo, nodes, bindings, onClose, onChanged } = props;
  const [nodeId, setNodeId] = useState("");
  const [path, setPath] = useState("");
  const [remote, setRemote] = useState("");
  const [gitRef, setGitRef] = useState("");
  const [credentialRef, setCredentialRef] = useState("");
  const [job, setJob] = useState<ProvisionJobView | null>(null);
  const [jobError, setJobError] = useState<string | null>(null);
  const [confirming, setConfirming] = useState<BindingConfirmDraft | null>(null);
  const submit = useAction();
  const jobAction = useAction();
  const reload = useAction();

  const selectedNode = nodes.find((node) => node.id === nodeId) ?? null;
  const nodeEndpoint = selectedNode?.endpoints?.[0]?.connection_ref ?? "";
  const canSubmit =
    nodeId !== "" && path.trim() !== "" && remote.trim() !== "" && gitRef.trim() !== "" && !submit.busy;
  const plaintextHTTP = /^http:\/\//i.test(remote.trim());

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
          <Field label="远程来源" info={DIST_REMOTE_INFO}>
            <TextInput
              mono
              placeholder="例如：https://github.com/org/luwu.git 或 git@github.com:org/luwu.git"
              value={remote}
              onChange={(ev) => setRemote(ev.target.value)}
            />
          </Field>
          {plaintextHTTP && (
            <Alert
              message={
                "明文 HTTP：只有服务端在启动时用 --git-http-allow-host 精确放行该 host:port 时才可用；凭据与代码将明文传输，仅限受信任内网。"
              }
            />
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
          <Field
            label="凭据引用"
            hint="SSH 填 agent 或 keys/ 下文件名；私有 HTTPS 填 tokens/ 下文件名；公开 HTTPS 与离线来源留空；不要粘贴任何凭据正文"
            info={DIST_CREDENTIAL_INFO}
          >
            <TextInput
              mono
              placeholder="SSH：agent 或 deploy_key；私有 HTTPS：github_ro；公开来源留空"
              value={credentialRef}
              onChange={(ev) => setCredentialRef(ev.target.value)}
            />
          </Field>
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
    </>
  );
}

function BindingSection(props: {
  client: LuWuClient;
  projectId: string;
  repositories: RepositoryView[];
  nodes: NodeView[];
  bindings: BindingView[] | null;
  onChanged: () => Promise<void>;
  onPeek: (target: PeekTarget) => void;
}): JSX.Element {
  const { client, projectId, repositories, nodes, bindings, onChanged, onPeek } = props;
  const [createOpen, setCreateOpen] = useState(false);
  const [repoId, setRepoId] = useState("");
  const [nodeId, setNodeId] = useState("");
  const [path, setPath] = useState("");
  const [confirming, setConfirming] = useState<BindingConfirmDraft | null>(null);
  const create = useAction();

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

  return (
    <section aria-label="仓库绑定">
      <div className="panel__head">
        <h4 className="section__title">仓库绑定</h4>
        <button type="button" className="button button--sm" onClick={openCreate}>
          <IconPlus size={14} />
          登记绑定
        </button>
      </div>
      <p className="label section__note">
        绑定把逻辑仓库对到一个节点上的目录。路径必须在节点的允许根目录内，同一节点上的重复占用会被拒绝。
      </p>

      {bindings === null && <p className="label loading-line">正在读取绑定……</p>}
      {bindings !== null && bindings.length === 0 && <p className="label">这个项目还没有绑定。</p>}
      {bindings !== null && bindings.length > 0 && (
        <ul className="rows">
          {bindings.map((binding) => (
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
                <button type="button" className="button button--sm" onClick={() => openConfirm(binding)}>
                  确认绑定
                </button>
              </div>
            </li>
          ))}
        </ul>
      )}

      <Drawer
        open={createOpen}
        title="登记仓库绑定"
        subtitle="路径必须在节点的允许根目录内；同一节点上的重复占用会被拒绝。"
        onClose={closeCreate}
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

function BotSection(props: {
  client: LuWuClient;
  projectId: string;
  bots: BotView[] | null;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const { client, projectId, bots, onChanged } = props;
  const [creating, setCreating] = useState(false);
  const [name, setName] = useState("");
  const [maxConcurrency, setMaxConcurrency] = useState("1");
  const [draft, setDraft] = useState<BotConfigDraft>(emptyDraft);
  const [versioning, setVersioning] = useState<{ bot: BotView; draft: BotConfigDraft } | null>(null);
  const create = useAction();
  const version = useAction();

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
        <button type="button" className="button button--sm" onClick={openCreate}>
          <IconPlus size={14} />
          创建 Bot
        </button>
      </div>
      <p className="label section__note">
        Bot 的改动永远是新增一个不可变版本：已有预检仍指向它当初装配的版本，不会在用户脚下换掉。
      </p>

      {bots === null && <p className="label loading-line">正在读取 Bot……</p>}
      {bots !== null && bots.length === 0 && <p className="label">这个项目还没有 Bot。</p>}
      {bots !== null && bots.length > 0 && (
        <ul className="rows">
          {bots.map((bot) => (
            <li className="row" key={bot.id}>
              <div>
                <div className="row__headline">
                  <span className="row__title">{bot.name}</span>
                  <span className="badge">{bot.enabled ? "已启用" : "已停用"}</span>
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
                <button type="button" className="button button--sm" onClick={() => openVersion(bot)}>
                  新增版本
                </button>
              </div>
            </li>
          ))}
        </ul>
      )}

      <Drawer
        open={creating}
        width="lg"
        title="创建 Bot"
        subtitle="配置项按三组排布；缺必填项不做前端补全，交服务端校验并把错误码原样带回。"
        onClose={closeCreate}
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
          />
        </form>
        <Alert message={version.error} />
      </Drawer>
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
}): JSX.Element {
  const { draft, identity, onChange } = props;
  const set = (patch: Partial<BotConfigDraft>) => onChange({ ...draft, ...patch });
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
          <Field label="角色" info={BOT_ROLE_INFO}>
            <TextInput
              aria-label="角色"
              value={draft.role}
              onChange={(ev) => set({ role: ev.target.value })}
              placeholder="例如：实现工程师"
            />
          </Field>
          <Field label="约定（可选）" info={BOT_CONVENTIONS_INFO}>
            <TextInput
              aria-label="约定（可选）"
              value={draft.conventions}
              onChange={(ev) => set({ conventions: ev.target.value })}
              placeholder="例如：交付前先补测试"
            />
          </Field>
        </div>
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
      </fieldset>

      <fieldset className="itemset">
        <legend style={GROUP_LEGEND}>上下文预算与成本</legend>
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
