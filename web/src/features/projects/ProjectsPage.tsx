// 项目页：项目本身的列表、创建与改名，以及项目内的逻辑仓库、仓库绑定与 Bot。
//
// 两条与后端一致的口径：
//   * 改名与新增 Bot 版本都要带页面读到的修订（If-Match），服务端不认盲写；
//   * Bot 的改动永远是新增一个不可变版本，不原地改写已有版本。

import { useCallback, useEffect, useRef, useState } from "react";

import type {
  BindingView,
  BotConfigView,
  BotView,
  LuWuClient,
  NodeView,
  ProjectView,
  RepositoryView,
} from "../../api/client";
import { Alert, Field, Facts, Select, TextInput, describeError, formatTime, useAction } from "../ui/controls";

export type ProjectsPageProps = {
  client: LuWuClient;
  /** 从项目跳到任务页时带上这个项目的 id。 */
  onOpenTasks?: (projectId: string) => void;
};

export function ProjectsPage(props: ProjectsPageProps): JSX.Element {
  const { client } = props;
  const [projects, setProjects] = useState<ProjectView[] | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [selectedId, setSelectedId] = useState<string | null>(null);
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

  return (
    <section aria-label="项目">
      <h2 className="page__title">项目</h2>
      <p className="label page__hint">
        项目是任务与仓库的归属。改名要带上页面读到的修订：别人先改了，这里会收到「修订已变化」而不是覆盖掉对方。
      </p>

      <Alert message={loadError} />

      <form
        className="form-row"
        onSubmit={(ev) => {
          ev.preventDefault();
          const name = newName.trim();
          if (!name) return;
          void create.run(async () => {
            await client.createProject(name);
            setNewName("");
            await refresh();
          });
        }}
      >
        <Field label="新建项目">
          <TextInput
            aria-label="项目名"
            value={newName}
            onChange={(ev) => setNewName(ev.target.value)}
            placeholder="例如：LuWu 控制面"
          />
        </Field>
        <button type="submit" className="button button--primary" disabled={create.busy}>
          创建项目
        </button>
      </form>
      <Alert message={create.error} />

      {projects === null && <p className="label">正在读取项目……</p>}

      {projects !== null && projects.length === 0 && (
        <div className="empty">
          <strong>还没有项目</strong>
          先创建一个项目，再往里登记逻辑仓库、绑定与 Bot。
        </div>
      )}

      {projects !== null && projects.length > 0 && (
        <ul className="rows">
          {projects.map((project) => (
            <li className="row" key={project.id}>
              <div>
                <div className="row__headline">
                  <span className="row__title">{project.name}</span>
                  <span className="label mono">修订 {project.revision}</span>
                  {project.archived_at ? <span className="label">已归档</span> : null}
                </div>
                <p className="label mono row__id">{project.id}</p>
                {renaming?.id === project.id && (
                  <form
                    className="form-row"
                    onSubmit={(ev) => {
                      ev.preventDefault();
                      const name = renaming.name.trim();
                      if (!name) return;
                      void rename.run(async () => {
                        await client.renameProject(project.id, name, project.revision);
                        setRenaming(null);
                        await refresh();
                      });
                    }}
                  >
                    <Field label="新的项目名">
                      <TextInput
                        aria-label="新的项目名"
                        value={renaming.name}
                        onChange={(ev) => setRenaming({ id: project.id, name: ev.target.value })}
                      />
                    </Field>
                    <button type="submit" className="button button--primary" disabled={rename.busy}>
                      保存改名
                    </button>
                    <button type="button" className="button button--quiet" onClick={() => setRenaming(null)}>
                      取消
                    </button>
                  </form>
                )}
                <Alert message={renaming?.id === project.id ? rename.error : null} />
              </div>
              <div className="row__actions">
                <button
                  type="button"
                  className="button"
                  onClick={() => setSelectedId(project.id)}
                  aria-current={selectedId === project.id ? "true" : undefined}
                >
                  查看项目
                </button>
                <button
                  type="button"
                  className="button"
                  onClick={() => {
                    rename.clear();
                    setRenaming({ id: project.id, name: project.name });
                  }}
                >
                  改名
                </button>
                {props.onOpenTasks && (
                  <button type="button" className="button button--quiet" onClick={() => props.onOpenTasks?.(project.id)}>
                    看任务
                  </button>
                )}
              </div>
            </li>
          ))}
        </ul>
      )}

      {selected && <ProjectDetail client={client} project={selected} />}
    </section>
  );
}

function ProjectDetail(props: { client: LuWuClient; project: ProjectView }): JSX.Element {
  const { client, project } = props;
  const [repositories, setRepositories] = useState<RepositoryView[] | null>(null);
  const [bindings, setBindings] = useState<BindingView[] | null>(null);
  const [bots, setBots] = useState<BotView[] | null>(null);
  const [nodes, setNodes] = useState<NodeView[]>([]);
  const [error, setError] = useState<string | null>(null);
  // 换了项目之后，晚到的旧响应不许再写回来。
  const loadRef = useRef(0);

  const refresh = useCallback(async () => {
    const ticket = ++loadRef.current;
    setRepositories(null);
    setBindings(null);
    setBots(null);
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
  }, [client, project.id]);

  useEffect(() => {
    void refresh();
    return () => {
      loadRef.current += 1;
    };
  }, [refresh]);

  return (
    <div className="panel" aria-label={`项目 ${project.name}`}>
      <h3 className="panel__title">{project.name}</h3>
      <Facts
        rows={[
          ["项目 ID", <span className="mono">{project.id}</span>],
          ["修订", <span className="mono">{project.revision}</span>],
          ["创建时间", formatTime(project.created_at)],
        ]}
      />
      <Alert message={error} />

      <RepositorySection client={client} projectId={project.id} repositories={repositories} onChanged={refresh} />
      <BindingSection
        client={client}
        projectId={project.id}
        repositories={repositories ?? []}
        nodes={nodes}
        bindings={bindings}
        onChanged={refresh}
      />
      <BotSection client={client} projectId={project.id} bots={bots} onChanged={refresh} />
    </div>
  );
}

function RepositorySection(props: {
  client: LuWuClient;
  projectId: string;
  repositories: RepositoryView[] | null;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const { client, projectId, repositories, onChanged } = props;
  const [logicalKey, setLogicalKey] = useState("");
  const [baseline, setBaseline] = useState("");
  const action = useAction();

  return (
    <section className="section" aria-label="逻辑仓库">
      <h4 className="section__title">逻辑仓库</h4>
      <form
        className="form-row"
        onSubmit={(ev) => {
          ev.preventDefault();
          if (!logicalKey.trim()) return;
          void action.run(async () => {
            await client.createRepository(projectId, logicalKey.trim(), baseline);
            setLogicalKey("");
            setBaseline("");
            await onChanged();
          });
        }}
      >
        <Field label="逻辑仓库标识">
          <TextInput aria-label="逻辑仓库标识" value={logicalKey} onChange={(ev) => setLogicalKey(ev.target.value)} />
        </Field>
        <Field label="默认基线（可选）">
          <TextInput aria-label="默认基线" mono value={baseline} onChange={(ev) => setBaseline(ev.target.value)} />
        </Field>
        <button type="submit" className="button" disabled={action.busy}>
          登记仓库
        </button>
      </form>
      <Alert message={action.error} />

      {repositories === null && <p className="label">正在读取仓库……</p>}
      {repositories !== null && repositories.length === 0 && <p className="label">这个项目还没有登记逻辑仓库。</p>}
      {repositories !== null && repositories.length > 0 && (
        <ul className="rows">
          {repositories.map((repo) => (
            <li className="row" key={repo.id}>
              <div>
                <div className="row__headline">
                  <span className="row__title">{repo.logical_key}</span>
                  <span className="label mono">修订 {repo.revision}</span>
                </div>
                <p className="label mono row__id">
                  {repo.id}
                  {repo.default_baseline ? ` · 基线 ${repo.default_baseline}` : " · 未设置基线"}
                </p>
              </div>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function BindingSection(props: {
  client: LuWuClient;
  projectId: string;
  repositories: RepositoryView[];
  nodes: NodeView[];
  bindings: BindingView[] | null;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const { client, projectId, repositories, nodes, bindings, onChanged } = props;
  const [repoId, setRepoId] = useState("");
  const [nodeId, setNodeId] = useState("");
  const [path, setPath] = useState("");
  const [confirming, setConfirming] = useState<{ id: string; headOid: string; dirty: boolean } | null>(null);
  const create = useAction();
  const confirm = useAction();

  return (
    <section className="section" aria-label="仓库绑定">
      <h4 className="section__title">仓库绑定</h4>
      <p className="label section__note">
        绑定把逻辑仓库对到一个节点上的目录。路径必须在节点的允许根目录内，同一节点上的重复占用会被拒绝。
      </p>
      <form
        className="form-row"
        onSubmit={(ev) => {
          ev.preventDefault();
          if (!repoId || !nodeId || !path.trim()) return;
          void create.run(async () => {
            await client.createBinding(projectId, {
              repo_id: repoId,
              node_id: nodeId,
              path: path.trim(),
              confirmed: false,
            });
            setPath("");
            await onChanged();
          });
        }}
      >
        <Field label="逻辑仓库">
          <Select aria-label="绑定的逻辑仓库" value={repoId} onChange={(ev) => setRepoId(ev.target.value)}>
            <option value="">选择仓库</option>
            {repositories.map((repo) => (
              <option key={repo.id} value={repo.id}>
                {repo.logical_key}
              </option>
            ))}
          </Select>
        </Field>
        <Field label="节点">
          <Select aria-label="绑定的节点" value={nodeId} onChange={(ev) => setNodeId(ev.target.value)}>
            <option value="">选择节点</option>
            {nodes.map((node) => (
              <option key={node.id} value={node.id}>
                {node.display_name}
              </option>
            ))}
          </Select>
        </Field>
        <Field label="节点上的目录">
          <TextInput aria-label="绑定目录" mono value={path} onChange={(ev) => setPath(ev.target.value)} />
        </Field>
        <button type="submit" className="button" disabled={create.busy}>
          登记绑定
        </button>
      </form>
      <Alert message={create.error} />

      {bindings === null && <p className="label">正在读取绑定……</p>}
      {bindings !== null && bindings.length === 0 && <p className="label">这个项目还没有绑定。</p>}
      {bindings !== null && bindings.length > 0 && (
        <ul className="rows">
          {bindings.map((binding) => (
            <li className="row" key={binding.id}>
              <div>
                <div className="row__headline">
                  <span className="row__title mono">{binding.canonical_path}</span>
                  <span className="label">{binding.state === "confirmed" ? "已确认" : "待确认"}</span>
                  <span className="label mono">修订 {binding.revision}</span>
                </div>
                <Facts
                  rows={[
                    ["仓库", <span className="mono">{labelOfRepo(repositories, binding.repo_id)}</span>],
                    ["节点", <span className="mono">{binding.node_id}</span>],
                    [
                      "观测到的 HEAD",
                      binding.observed_head ? <span className="mono">{binding.observed_head}</span> : "—",
                    ],
                    ["观测到未提交改动", binding.observed_dirty === true ? "有" : binding.observed_dirty === false ? "无" : "—"],
                    ["观测时间", formatTime(binding.observed_at)],
                  ]}
                />
                {confirming?.id === binding.id && (
                  <form
                    className="form-row"
                    onSubmit={(ev) => {
                      ev.preventDefault();
                      if (!confirming.headOid.trim()) return;
                      void confirm.run(async () => {
                        await client.confirmBinding(binding.id, confirming.headOid.trim(), confirming.dirty, binding.revision);
                        setConfirming(null);
                        await onChanged();
                      });
                    }}
                  >
                    <Field label="人工确认的 HEAD">
                      <TextInput
                        aria-label="确认的 HEAD"
                        mono
                        value={confirming.headOid}
                        onChange={(ev) => setConfirming({ ...confirming, headOid: ev.target.value })}
                      />
                    </Field>
                    <label className="field field--check">
                      <input
                        type="checkbox"
                        checked={confirming.dirty}
                        onChange={(ev) => setConfirming({ ...confirming, dirty: ev.target.checked })}
                      />
                      <span className="field__label">工作区有未提交改动</span>
                    </label>
                    <button type="submit" className="button button--primary" disabled={confirm.busy}>
                      保存确认
                    </button>
                    <button type="button" className="button button--quiet" onClick={() => setConfirming(null)}>
                      取消
                    </button>
                  </form>
                )}
                <Alert message={confirming?.id === binding.id ? confirm.error : null} />
              </div>
              <div className="row__actions">
                <button
                  type="button"
                  className="button"
                  onClick={() => {
                    confirm.clear();
                    setConfirming({ id: binding.id, headOid: binding.observed_head ?? "", dirty: binding.observed_dirty ?? false });
                  }}
                >
                  确认绑定
                </button>
              </div>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function BotSection(props: {
  client: LuWuClient;
  projectId: string;
  bots: BotView[] | null;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const { client, projectId, bots, onChanged } = props;
  const [name, setName] = useState("");
  const [maxConcurrency, setMaxConcurrency] = useState("1");
  const [draft, setDraft] = useState<BotConfigDraft>(emptyDraft());
  const [versioning, setVersioning] = useState<{ bot: BotView; draft: BotConfigDraft } | null>(null);
  const create = useAction();
  const version = useAction();

  return (
    <section className="section" aria-label="Bot">
      <h4 className="section__title">Bot</h4>
      <p className="label section__note">
        Bot 的改动永远是新增一个不可变版本：已有预检仍指向它当初装配的版本，不会在用户脚下换掉。
      </p>
      <form
        className="form-row"
        onSubmit={(ev) => {
          ev.preventDefault();
          if (!name.trim()) return;
          void create.run(async () => {
            await client.createBot(projectId, {
              name: name.trim(),
              max_concurrency: Number(maxConcurrency) || 1,
              enabled: true,
              config: draftToConfig(draft),
            });
            setName("");
            setDraft(emptyDraft());
            await onChanged();
          });
        }}
      >
        <Field label="Bot 名字">
          <TextInput aria-label="Bot 名字" value={name} onChange={(ev) => setName(ev.target.value)} />
        </Field>
        <Field label="并发名额上限">
          <TextInput
            aria-label="并发名额上限"
            mono
            value={maxConcurrency}
            onChange={(ev) => setMaxConcurrency(ev.target.value)}
          />
        </Field>
        <BotConfigFields draft={draft} onChange={setDraft} prefix="新 Bot" />
        <button type="submit" className="button button--primary" disabled={create.busy}>
          创建 Bot
        </button>
      </form>
      <Alert message={create.error} />

      {bots === null && <p className="label">正在读取 Bot……</p>}
      {bots !== null && bots.length === 0 && <p className="label">这个项目还没有 Bot。</p>}
      {bots !== null && bots.length > 0 && (
        <ul className="rows">
          {bots.map((bot) => (
            <li className="row" key={bot.id}>
              <div>
                <div className="row__headline">
                  <span className="row__title">{bot.name}</span>
                  <span className="label">{bot.enabled ? "已启用" : "已停用"}</span>
                  <span className="label mono">修订 {bot.revision}</span>
                </div>
                <Facts
                  rows={[
                    ["并发名额上限", <span className="mono">{bot.max_concurrency}</span>],
                    [
                      "当前版本",
                      bot.current_version
                        ? `第 ${bot.current_version.number} 版 · ${bot.current_version.config.role || "—"} · ${
                            bot.current_version.config.tool?.name || "—"
                          }`
                        : "还没有版本",
                    ],
                    ["版本摘要", bot.current_version ? <span className="mono">{bot.current_version.content_digest.slice(0, 16)}</span> : "—"],
                  ]}
                />
                {versioning?.bot.id === bot.id && (
                  <form
                    className="form-row"
                    onSubmit={(ev) => {
                      ev.preventDefault();
                      void version.run(async () => {
                        await client.createBotVersion(bot.id, draftToConfig(versioning.draft), bot.revision);
                        setVersioning(null);
                        await onChanged();
                      });
                    }}
                  >
                    <BotConfigFields
                      draft={versioning.draft}
                      onChange={(next) => setVersioning({ bot, draft: next })}
                      prefix={`${bot.name} 新版本`}
                    />
                    <button type="submit" className="button button--primary" disabled={version.busy}>
                      保存新版本
                    </button>
                    <button type="button" className="button button--quiet" onClick={() => setVersioning(null)}>
                      取消
                    </button>
                  </form>
                )}
                <Alert message={versioning?.bot.id === bot.id ? version.error : null} />
              </div>
              <div className="row__actions">
                <button
                  type="button"
                  className="button"
                  onClick={() => {
                    version.clear();
                    setVersioning({ bot, draft: draftFromBot(bot) });
                  }}
                >
                  新增版本
                </button>
              </div>
            </li>
          ))}
        </ul>
      )}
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

function BotConfigFields(props: {
  draft: BotConfigDraft;
  onChange: (next: BotConfigDraft) => void;
  prefix: string;
}): JSX.Element {
  const { draft, onChange, prefix } = props;
  const set = (patch: Partial<BotConfigDraft>) => onChange({ ...draft, ...patch });
  return (
    <>
      <Field label="角色">
        <TextInput
          aria-label={`${prefix} 角色`}
          value={draft.role}
          onChange={(ev) => set({ role: ev.target.value })}
          placeholder="例如：实现工程师"
        />
      </Field>
      <Field label="编程工具名">
        <TextInput
          aria-label={`${prefix} 编程工具名`}
          mono
          value={draft.toolName}
          onChange={(ev) => set({ toolName: ev.target.value })}
        />
      </Field>
      <Field label="允许的工具" hint="逗号分隔；留空时按工具名填入">
        <TextInput
          aria-label={`${prefix} 允许的工具`}
          mono
          value={draft.allowedTools}
          onChange={(ev) => set({ allowedTools: ev.target.value })}
        />
      </Field>
      <Field label="作用域" hint="逗号分隔">
        <TextInput aria-label={`${prefix} 作用域`} mono value={draft.scope} onChange={(ev) => set({ scope: ev.target.value })} />
      </Field>
      <Field label="输入上限（字节）">
        <TextInput
          aria-label={`${prefix} 输入上限`}
          mono
          value={draft.inputLimit}
          onChange={(ev) => set({ inputLimit: ev.target.value })}
        />
      </Field>
      <Field label="预留输出（字节）">
        <TextInput
          aria-label={`${prefix} 预留输出`}
          mono
          value={draft.reservedOutput}
          onChange={(ev) => set({ reservedOutput: ev.target.value })}
        />
      </Field>
      <Field label="预留系统（字节）">
        <TextInput
          aria-label={`${prefix} 预留系统`}
          mono
          value={draft.reservedSystem}
          onChange={(ev) => set({ reservedSystem: ev.target.value })}
        />
      </Field>
      <Field label="成本来源">
        <Select
          aria-label={`${prefix} 成本来源`}
          value={draft.costCategory}
          onChange={(ev) => set({ costCategory: ev.target.value })}
        >
          <option value="unknown">未知</option>
          <option value="subscription">订阅</option>
          <option value="api_key">API 密钥</option>
          <option value="local">本地</option>
        </Select>
      </Field>
      <Field label="约定（可选）">
        <TextInput
          aria-label={`${prefix} 约定`}
          value={draft.conventions}
          onChange={(ev) => set({ conventions: ev.target.value })}
        />
      </Field>
    </>
  );
}

function labelOfRepo(repositories: RepositoryView[], repoId: string): string {
  const found = repositories.find((repo) => repo.id === repoId);
  return found ? found.logical_key : repoId;
}
