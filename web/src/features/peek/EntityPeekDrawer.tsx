// 跨对象速览抽屉：不离开当前页面就能看清一个 Bot / 节点 / 绑定 / 逻辑仓库的
// 关键事实，节点还能就地「发起观测检查」（probe）并刷新速览。
//
// 只读为主，所有读取都按替身客户端的能力安全降级：方法缺失时当空列表处理，
// 方法抛错时在抽屉里显示原因，不把上一份旧对象的数据留在画面上（请求带序号，
// 晚到的旧响应不再写回）。

import { useCallback, useEffect, useRef, useState } from "react";

import type {
  BindingView,
  BotView,
  CapabilityView,
  LuWuClient,
  NodeView,
  RepositoryView,
} from "../../api/client";
import {
  Alert,
  Drawer,
  EntityChip,
  Facts,
  describeError,
  formatTime,
} from "../ui/controls";
import { IconRefresh } from "../ui/icons";

export type PeekTarget =
  | { kind: "bot"; projectId: string; botId: string }
  | { kind: "node"; nodeId: string }
  | { kind: "binding"; projectId: string; bindingId: string }
  | { kind: "repo"; projectId: string; repoId: string };

export type EntityPeekDrawerProps = {
  client: LuWuClient;
  target: PeekTarget | null;
  onClose: () => void;
  onChanged?: () => void | Promise<void>;
};

type PeekSnapshot =
  | { kind: "bot"; bot: BotView | null }
  | { kind: "node"; node: NodeView | null; capabilities: CapabilityView[] }
  | { kind: "binding"; binding: BindingView | null; repoLabel: string | null; nodeLabel: string | null }
  | { kind: "repo"; repo: RepositoryView | null };

const PEEK_TITLES: Record<PeekTarget["kind"], string> = {
  bot: "Bot 速览",
  node: "节点速览",
  binding: "绑定速览",
  repo: "逻辑仓库速览",
};

const PEEK_KIND_LABELS: Record<PeekTarget["kind"], string> = {
  bot: "Bot",
  node: "节点",
  binding: "绑定",
  repo: "逻辑仓库",
};

function targetKeyOf(target: PeekTarget | null): string {
  if (!target) return "";
  switch (target.kind) {
    case "bot":
      return `bot:${target.projectId}:${target.botId}`;
    case "node":
      return `node::${target.nodeId}`;
    case "binding":
      return `binding:${target.projectId}:${target.bindingId}`;
    case "repo":
      return `repo:${target.projectId}:${target.repoId}`;
  }
}

function targetIdOf(target: PeekTarget): string {
  switch (target.kind) {
    case "bot":
      return target.botId;
    case "node":
      return target.nodeId;
    case "binding":
      return target.bindingId;
    case "repo":
      return target.repoId;
  }
}

/** safeList 调用一个可选读取方法；方法缺失或抛错时降级为空列表。 */
async function safeList<T>(fn: (() => Promise<T[]> | undefined) | undefined): Promise<T[]> {
  if (typeof fn !== "function") return [];
  try {
    const list = await fn();
    return Array.isArray(list) ? list : [];
  } catch {
    return [];
  }
}

/** latestCapability 取观测时间最新的一条能力快照；没有时返回 undefined。 */
function latestCapability(capabilities: CapabilityView[]): CapabilityView | undefined {
  if (capabilities.length === 0) return undefined;
  return [...capabilities].sort((a, b) => {
    const byObserved = (b.observed_at ?? 0) - (a.observed_at ?? 0);
    if (byObserved !== 0) return byObserved;
    return (b.recorded_at ?? 0) - (a.recorded_at ?? 0);
  })[0];
}

export function EntityPeekDrawer(props: EntityPeekDrawerProps): JSX.Element | null {
  const { client, target, onClose } = props;
  const [snapshot, setSnapshot] = useState<PeekSnapshot | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [probeBusy, setProbeBusy] = useState(false);
  const [probeNote, setProbeNote] = useState<string | null>(null);

  // 请求序号：换了对象之后，晚到的旧响应不许再写回来。
  const ticketRef = useRef(0);
  // 最新的目标与回调放在 ref 里：父组件每次渲染新建的对象不会引发重复读取。
  const targetRef = useRef(target);
  targetRef.current = target;
  const onChangedRef = useRef(props.onChanged);
  onChangedRef.current = props.onChanged;

  const key = targetKeyOf(target);

  const loadSnapshot = useCallback(
    async (current: PeekTarget): Promise<PeekSnapshot> => {
      switch (current.kind) {
        case "bot": {
          // #95：归档 = 逻辑删除，但历史引用仍要能速览到（带「已归档」徽标），所以连归档一起读。
          const bots = await safeList<BotView>(() =>
            typeof client.listBots === "function" ? client.listBots(current.projectId, true) : undefined,
          );
          return { kind: "bot", bot: bots.find((bot) => bot.id === current.botId) ?? null };
        }
        case "node": {
          const [nodes, capabilities] = await Promise.all([
            safeList<NodeView>(() =>
              typeof client.listNodes === "function" ? client.listNodes(true) : undefined,
            ),
            safeList<CapabilityView>(() =>
              typeof client.listNodeCapabilities === "function"
                ? client.listNodeCapabilities(current.nodeId)
                : undefined,
            ),
          ]);
          return {
            kind: "node",
            node: nodes.find((node) => node.id === current.nodeId) ?? null,
            capabilities,
          };
        }
        case "binding": {
          const [bindings, repos, nodes] = await Promise.all([
            safeList<BindingView>(() =>
              typeof client.listBindings === "function"
                ? client.listBindings(current.projectId, true)
                : undefined,
            ),
            safeList<RepositoryView>(() =>
              typeof client.listRepositories === "function"
                ? client.listRepositories(current.projectId, true)
                : undefined,
            ),
            safeList<NodeView>(() =>
              typeof client.listNodes === "function" ? client.listNodes(true) : undefined,
            ),
          ]);
          const binding = bindings.find((item) => item.id === current.bindingId) ?? null;
          const repo = binding ? repos.find((item) => item.id === binding.repo_id) : undefined;
          const node = binding ? nodes.find((item) => item.id === binding.node_id) : undefined;
          return {
            kind: "binding",
            binding,
            repoLabel: repo ? repo.logical_key : null,
            nodeLabel: node ? node.display_name : null,
          };
        }
        case "repo": {
          const repos = await safeList<RepositoryView>(() =>
            typeof client.listRepositories === "function"
              ? client.listRepositories(current.projectId, true)
              : undefined,
          );
          return { kind: "repo", repo: repos.find((item) => item.id === current.repoId) ?? null };
        }
      }
    },
    [client],
  );

  useEffect(() => {
    const current = targetRef.current;
    if (!current) {
      ticketRef.current += 1;
      setSnapshot(null);
      setError(null);
      setLoading(false);
      setProbeBusy(false);
      setProbeNote(null);
      return;
    }
    const ticket = ++ticketRef.current;
    setSnapshot(null);
    setError(null);
    setProbeNote(null);
    setProbeBusy(false);
    setLoading(true);
    void (async () => {
      try {
        const next = await loadSnapshot(current);
        if (ticket !== ticketRef.current) return;
        setSnapshot(next);
      } catch (err) {
        if (ticket !== ticketRef.current) return;
        setError(describeError(err));
      } finally {
        if (ticket === ticketRef.current) setLoading(false);
      }
    })();
  }, [key, loadSnapshot]);

  const runProbe = useCallback(async () => {
    const current = targetRef.current;
    if (!current || current.kind !== "node") return;
    if (typeof client.nodeCheck !== "function") return;
    const ticket = ++ticketRef.current;
    setProbeBusy(true);
    setError(null);
    setProbeNote(null);
    setLoading(true);
    try {
      const result = await client.nodeCheck(current.nodeId, { mode: "probe" });
      const refreshed = await loadSnapshot(current);
      if (ticket !== ticketRef.current) return;
      setSnapshot(refreshed);
      const decision = result?.check?.decision;
      const identity = result?.identity_state;
      setProbeNote(
        `已发起观测检查${identity ? ` · 身份 ${identity}` : ""}${decision ? ` · 结论 ${decision}` : ""}`,
      );
      try {
        await onChangedRef.current?.();
      } catch {
        // 通知外壳刷新失败不影响速览里的观测结果。
      }
    } catch (err) {
      if (ticket === ticketRef.current) setError(describeError(err));
    } finally {
      if (ticket === ticketRef.current) {
        setLoading(false);
        setProbeBusy(false);
      }
    }
  }, [client, loadSnapshot]);

  if (!target) return null;

  const id = targetIdOf(target);
  const title = PEEK_TITLES[target.kind];
  const subtitle = `${PEEK_KIND_LABELS[target.kind]} · ${id}`;
  const snapshotMatches = snapshot !== null && snapshot.kind === target.kind;

  return (
    <Drawer
      open
      title={title}
      subtitle={subtitle}
      width="md"
      onClose={onClose}
      footer={
        <button type="button" className="button button--quiet" onClick={onClose}>
          关闭
        </button>
      }
    >
      <Alert message={error} />
      {loading && !snapshotMatches && <p className="label loading-line">正在读取速览……</p>}
      {!loading && !error && snapshotMatches && snapshot.kind === "bot" && (
        <BotPeek bot={snapshot.bot} />
      )}
      {!loading && !error && snapshotMatches && snapshot.kind === "node" && (
        <NodePeek
          node={snapshot.node}
          capabilities={snapshot.capabilities}
          probeBusy={probeBusy}
          probeNote={probeNote}
          probeAvailable={typeof client.nodeCheck === "function"}
          onProbe={() => void runProbe()}
        />
      )}
      {!loading && !error && snapshotMatches && snapshot.kind === "binding" && (
        <BindingPeek
          binding={snapshot.binding}
          repoLabel={snapshot.repoLabel}
          nodeLabel={snapshot.nodeLabel}
        />
      )}
      {!loading && !error && snapshotMatches && snapshot.kind === "repo" && (
        <RepoPeek repo={snapshot.repo} />
      )}
    </Drawer>
  );
}

/** archiveRows 只在对象确实有归档时间时补一行归档状态；未归档不新增多余行（#84）。 */
function archiveRows(archivedAt: number | null | undefined): [string, string][] {
  return archivedAt ? [["归档状态", "已归档"]] : [];
}

function BotPeek(props: { bot: BotView | null }): JSX.Element {
  const { bot } = props;
  if (!bot) {
    return <p className="label">没有找到这个 Bot。</p>;
  }
  const version = bot.current_version;
  const config = version?.config;
  return (
    <>
      <Facts
        rows={[
          ["名称", <span>{bot.name}</span>],
          ["ID", <EntityChip kind="bot" id={bot.id} copyable />],
          ["启用状态", <span>{bot.enabled ? "已启用" : "已停用"}</span>],
          ["并发上限", <span className="mono">{bot.max_concurrency}</span>],
          ["修订", <span className="mono">{bot.revision}</span>],
          ...archiveRows(bot.archived_at),
          ["当前版本", version ? <span className="mono">第 {version.number} 版</span> : "—"],
        ]}
      />

      <section className="section" aria-label="当前版本配置">
        <h3 className="section__title">当前版本配置</h3>
        {config ? (
          <Facts
            rows={[
              ["角色", config.role],
              ["工具", `${config.tool?.name ?? "—"} · ${config.tool?.mode ?? "—"}`],
              [
                "允许工具",
                config.allowed_tools && config.allowed_tools.length > 0
                  ? config.allowed_tools.join("、")
                  : "—",
              ],
              [
                "作用域",
                config.scope && config.scope.length > 0 ? config.scope.join("、") : "—",
              ],
              [
                "成本来源",
                config.cost_source
                  ? `${config.cost_source.category}${config.cost_source.known ? "" : "（未确认）"}`
                  : "—",
              ],
              [
                "预算",
                config.budget
                  ? `输入 ${config.budget.input_limit_bytes} B · 预留输出 ${config.budget.reserved_output_bytes} B · 预留系统 ${config.budget.reserved_system_bytes} B`
                  : "—",
              ],
            ]}
          />
        ) : (
          <p className="label">这个 Bot 还没有可用版本配置。</p>
        )}
      </section>
    </>
  );
}

function NodePeek(props: {
  node: NodeView | null;
  capabilities: CapabilityView[];
  probeBusy: boolean;
  probeNote: string | null;
  probeAvailable: boolean;
  onProbe: () => void;
}): JSX.Element {
  const { node, capabilities, probeBusy, probeNote, probeAvailable, onProbe } = props;
  if (!node) {
    return <p className="label">没有找到这个节点。</p>;
  }
  const latest = latestCapability(capabilities);
  const availableTools = latest ? latest.tools.filter((tool) => tool.available).length : 0;
  const totalTools = latest ? latest.tools.length : 0;
  // 归档节点 = 逻辑删除（#88 / #89）：速览里唯一写入口是「发起观测检查」，归档后不出现。
  const archived = node.archived_at != null;

  return (
    <>
      <Facts
        rows={[
          ["名称", <span>{node.display_name}</span>],
          ["ID", <EntityChip kind="node" id={node.id} copyable />],
          ["身份确认状态", <span className="mono">{node.identity_state}</span>],
          ["系统", node.os],
          ["允许根目录", <span className="mono">{node.allowed_root}</span>],
          ["修订", <span className="mono">{node.revision}</span>],
          ...archiveRows(node.archived_at),
        ]}
      />

      <section className="section" aria-label="端点清单">
        <h3 className="section__title">端点清单</h3>
        {node.endpoints.length === 0 ? (
          <p className="label">这个节点还没有登记端点。</p>
        ) : (
          <ul className="items">
            {node.endpoints.map((endpoint) => (
              <li className="items__row" key={endpoint.id}>
                <span className="tick tick--off" aria-hidden="true" />
                <span className="items__text mono">{endpoint.connection_ref}</span>
                <span className="items__method">{endpoint.state}</span>
              </li>
            ))}
          </ul>
        )}
      </section>

      <section className="section" aria-label="能力快照">
        <h3 className="section__title">能力快照</h3>
        {latest ? (
          <Facts
            rows={[
              ["快照 ID", <span className="mono">{latest.id}</span>],
              ["来源", `${latest.source}${latest.trusted ? "（可信）" : "（不可信）"}`],
              ["版本", latest.version],
              ["代次", <span className="mono">{latest.generation}</span>],
              ["结论", `${latest.decision} · ${latest.result}`],
              ["工具", `${availableTools} / ${totalTools} 可用`],
              ["缺失", latest.missing.length > 0 ? latest.missing.join("、") : "—"],
              ["降级", latest.degradations.length > 0 ? latest.degradations.join("、") : "—"],
              ["观测时间", formatTime(latest.observed_at)],
            ]}
          />
        ) : (
          <p className="label">还没有能力观测快照。</p>
        )}
        {/* 归档节点 = 逻辑删除（#88 / #89）：观测检查是写入口，归档后不渲染，只留只读快照。 */}
        {archived ? (
          <p className="label section__note" role="note">
            节点已归档：观测检查已收起，恢复节点后才能再发起。
          </p>
        ) : (
          <div className="form-row">
            <button
              type="button"
              className="button button--primary"
              onClick={onProbe}
              disabled={probeBusy || !probeAvailable}
            >
              <IconRefresh size={14} />
              发起观测检查
            </button>
          </div>
        )}
        {probeNote && <p className="label">{probeNote}</p>}
      </section>
    </>
  );
}

function BindingPeek(props: {
  binding: BindingView | null;
  repoLabel: string | null;
  nodeLabel: string | null;
}): JSX.Element {
  const { binding, repoLabel, nodeLabel } = props;
  if (!binding) {
    return <p className="label">没有找到这个绑定。</p>;
  }
  const dirtyText =
    binding.observed_dirty === true
      ? "有未提交改动"
      : binding.observed_dirty === false
        ? "无未提交改动"
        : "未上报";
  return (
    <Facts
      rows={[
        ["绑定 ID", <EntityChip kind="binding" id={binding.id} copyable />],
        [
          "逻辑仓库",
          <EntityChip kind="repo" id={binding.repo_id} name={repoLabel} copyable />,
        ],
        ["节点", <EntityChip kind="node" id={binding.node_id} name={nodeLabel} copyable />],
        ["绑定路径", <span className="mono">{binding.canonical_path}</span>],
        ["确认状态", <span className="mono">{binding.state}</span>],
        ["观测到的 HEAD", <span className="mono">{binding.observed_head ?? "—"}</span>],
        ["未提交改动", dirtyText],
        ["观测时间", formatTime(binding.observed_at)],
        ["修订", <span className="mono">{binding.revision}</span>],
        ...archiveRows(binding.archived_at),
      ]}
    />
  );
}

function RepoPeek(props: { repo: RepositoryView | null }): JSX.Element {
  const { repo } = props;
  if (!repo) {
    return <p className="label">没有找到这个逻辑仓库。</p>;
  }
  return (
    <Facts
      rows={[
        ["逻辑键", <span className="mono">{repo.logical_key}</span>],
        ["ID", <EntityChip kind="repo" id={repo.id} copyable />],
        ["默认基线", repo.default_baseline ? <span className="mono">{repo.default_baseline}</span> : "—"],
        [
          "远程来源",
          repo.aliases && repo.aliases.length > 0 ? (
            <span>
              {repo.aliases.map((alias) => (
                <span key={alias.id} className="mono" style={{ display: "block" }}>
                  {alias.trusted_remote}
                </span>
              ))}
            </span>
          ) : (
            "—"
          ),
        ],
        ["修订", <span className="mono">{repo.revision}</span>],
        ...archiveRows(repo.archived_at),
      ]}
    />
  );
}
