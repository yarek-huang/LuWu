// 缺前置资源时就地补齐的小弹窗：新建 Bot 与登记绑定。
//
// 分工抽屉里一旦发现「这个项目还没有 Bot / 还没有绑定」，不再把人打发去项目页
// 折返：就在这里建一个，建好之后由外层刷新列表并把新建的 Bot / 绑定自动回填进
// 分工表单。所有写动作只走既有接口；Bot 的首个版本配置按 BotConfigView 的必填
// 字段给合理默认值（工具模式 interactive-pty、预算、成本来源等），人随时可以在
// 项目页追加版本。绑定登记为待确认（confirmed: false），确认动作仍在项目页完成；
// 还没有仓库时可以先在弹窗里建一个仓库再绑定。

import { useCallback, useEffect, useState, type CSSProperties } from "react";

import type { BindingView, BotView, LuWuClient, NodeView, RepositoryView } from "../../api/client";
import {
  Alert,
  CheckField,
  Field,
  ModalDialog,
  Select,
  TextInput,
  describeError,
  useAction,
  type InfoContent,
} from "../ui/controls";
import { IconPlus } from "../ui/icons";

// ------------------------------------------------------------- 新建 Bot

const DEFAULT_TOOL_NAME = "codex";
const DEFAULT_MAX_CONCURRENCY = "1";
/** 常见编程工具预设：节点能力快照读不到时也能一键点选，不用手敲。 */
const DEFAULT_TOOL_PRESETS = ["codex", "claude", "pi"];

function mergeToolNames(detected: string[]): string[] {
  const out: string[] = [];
  for (const raw of [...detected, ...DEFAULT_TOOL_PRESETS]) {
    const name = raw.trim();
    if (name !== "" && !out.includes(name)) out.push(name);
  }
  return out;
}

const TOOL_NAME_INFO: InfoContent = {
  summary: "Bot 使用的编程工具名，需要是该节点已安装的工具。",
  constraints: ["默认取已探测到的第一个可用工具（探测不到时用 codex）。", "仅填写工具名，不写启动参数。"],
  examples: [{ value: "codex" }, { value: "claude" }],
};

const CONFIRM_HEAD_INFO: InfoContent = {
  summary: "人工核对得到的完整提交 ID，不是节点自报；确认后绑定进入已确认态。",
  constraints: ["40 位或 64 位十六进制提交 ID"],
  examples: [{ label: "40 位提交 ID", value: "0123456789abcdef0123456789abcdef01234567" }],
};

const CONFIRM_DIRTY_INFO: InfoContent = {
  summary: "如实登记工作区是否有未提交改动，供预检与交付判断。",
};

const ADVANCED_DETAILS: CSSProperties = {
  marginTop: 4,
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

/** 40 位或 64 位十六进制提交 ID：对不上就不能点确认。 */
function isFullOid(value: string): boolean {
  return /^(?:[0-9a-fA-F]{40}|[0-9a-fA-F]{64})$/.test(value.trim());
}

// BotConfigView 除角色与工具名之外都是固定默认值：首个版本可跑就够，后续改动
// 走追加版本。
function buildBotConfig(role: string, toolName: string) {
  return {
    role,
    scope: ["."],
    tool: { name: toolName, mode: "interactive-pty" },
    allowed_tools: [toolName],
    cost_source: { category: "subscription", known: true },
    budget: {
      input_limit_bytes: 200000,
      reserved_output_bytes: 40000,
      reserved_system_bytes: 20000,
    },
    materials: [] as { material_id: string; required: boolean; ordinal: number }[],
  };
}

export type BotQuickCreateDialogProps = {
  client: LuWuClient;
  projectId: string;
  open: boolean;
  onClose: () => void;
  /** 创建成功：外层刷新 Bot 列表并把新 Bot 回填进分工表单。 */
  onCreated: (bot: BotView) => void | Promise<void>;
};

export function BotQuickCreateDialog(props: BotQuickCreateDialogProps): JSX.Element | null {
  const { client, projectId, open, onClose } = props;
  const [name, setName] = useState("");
  const [role, setRole] = useState("");
  const [toolName, setToolName] = useState(DEFAULT_TOOL_NAME);
  // #105 对齐：探测到已确认机器上可用的工具时，默认取第一个可用工具；探测不到才用 codex。
  const [defaultTool, setDefaultTool] = useState(DEFAULT_TOOL_NAME);
  const [concurrency, setConcurrency] = useState(DEFAULT_MAX_CONCURRENCY);
  // 智能工具推荐：打开时读有可信快照节点的可用工具，读不到就退回常见预设。
  const [toolSuggestions, setToolSuggestions] = useState<string[]>(() => mergeToolNames([]));
  // 渐进式披露：并发名额上限收进默认收起的高级折叠区（默认值 1 仍随表单提交）。
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const action = useAction();

  const reset = useCallback(() => {
    setName("");
    setRole("");
    setToolName(DEFAULT_TOOL_NAME);
    setDefaultTool(DEFAULT_TOOL_NAME);
    setConcurrency(DEFAULT_MAX_CONCURRENCY);
    setToolSuggestions(mergeToolNames([]));
    setAdvancedOpen(false);
    action.clear();
  }, [action]);

  useEffect(() => {
    if (open) reset();
    // 只在打开的那一帧清空表单；action 的回调是稳定的。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  useEffect(() => {
    if (!open) return;
    if (typeof client.listNodes !== "function" || typeof client.listNodeCapabilities !== "function") {
      return;
    }
    let cancelled = false;
    void (async () => {
      const detected: string[] = [];
      try {
        const list = await client.listNodes();
        for (const node of Array.isArray(list) ? list : []) {
          if (!node.trusted_capability_snapshot_id) continue;
          try {
            const caps = await client.listNodeCapabilities(node.id);
            for (const cap of caps ?? []) {
              if (!cap.trusted) continue;
              for (const tool of cap.tools ?? []) {
                if (tool.available && tool.name) detected.push(tool.name);
              }
            }
          } catch {
            // 单个节点读不到不影响其它节点与预设。
          }
        }
      } catch {
        // 节点清单读不到就只用预设工具名。
      }
      if (cancelled) return;
      setToolSuggestions(mergeToolNames(detected));
      const preferred = detected.map((name) => name.trim()).find((name) => name !== "") ?? "";
      if (preferred !== "") {
        setDefaultTool(preferred);
        // 用户已经自己填过工具名就不覆盖（仍是初始默认值时才换成探测到的第一个可用工具）。
        setToolName((cur) => (cur === DEFAULT_TOOL_NAME ? preferred : cur));
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [open, client]);

  const close = useCallback(() => {
    if (action.busy) return;
    onClose();
  }, [action.busy, onClose]);

  const trimmedName = name.trim();
  const trimmedRole = role.trim();
  const parsedConcurrency = Number.parseInt(concurrency, 10);
  const validConcurrency = Number.isFinite(parsedConcurrency) && parsedConcurrency > 0;
  const canSubmit = trimmedName !== "" && trimmedRole !== "" && validConcurrency;
  // 脏表单守卫（#72 P1-04）：任一输入偏离初始值即 dirty；打开时 reset()、成功后父组件关闭并卸载。
  const guardDirty =
    name !== "" || role !== "" || toolName !== defaultTool || concurrency !== DEFAULT_MAX_CONCURRENCY;

  const submit = () => {
    if (!canSubmit) return;
    void action.run(async () => {
      const tool = toolName.trim() || defaultTool;
      const created = await client.createBot(projectId, {
        name: trimmedName,
        max_concurrency: parsedConcurrency,
        enabled: true,
        config: buildBotConfig(trimmedRole, tool),
      });
      await props.onCreated(created);
    });
  };

  return (
    <ModalDialog
      open={open}
      title="就地新建 Bot"
      subtitle="建好的 Bot 会自动回填进「创建分工」的 Bot 下拉框。"
      onClose={close}
      dirty={guardDirty}
      footer={
        <>
          <button type="button" className="button button--quiet" onClick={close} disabled={action.busy}>
            取消
          </button>
          <button
            type="button"
            className="button button--primary"
            onClick={submit}
            disabled={action.busy || !canSubmit}
          >
            创建 Bot
          </button>
        </>
      }
    >
      {open && (
        <form
          aria-label="就地新建 Bot 表单"
          style={{ display: "flex", flexDirection: "column", gap: 12 }}
          onSubmit={(ev) => {
            ev.preventDefault();
            submit();
          }}
        >
          <Field
            label="Bot 名字"
            info={{
              summary: "这个 Bot 在本项目里的显示名称。",
              examples: [{ label: "实现", value: "实现 Bot" }],
            }}
          >
            <TextInput
              aria-label="Bot 名字"
              value={name}
              placeholder="例如：实现 Bot"
              onChange={(ev) => setName(ev.target.value)}
            />
          </Field>
          <Field
            label="角色"
            info={{
              summary: "这个 Bot 承担的职责，会写进 Bot 的首个版本配置。",
              examples: [{ label: "实现", value: "实现工程师" }],
            }}
          >
            <TextInput
              aria-label="Bot 角色"
              value={role}
              placeholder="例如：实现工程师"
              onChange={(ev) => setRole(ev.target.value)}
            />
          </Field>
          <Field label="编程工具名" hint={`默认 ${defaultTool}`} info={TOOL_NAME_INFO}>
            <TextInput
              aria-label="编程工具名"
              mono
              value={toolName}
              placeholder="例如：codex"
              onChange={(ev) => setToolName(ev.target.value)}
            />
          </Field>
          {toolSuggestions.length > 0 && (
            <div className="chip-row" role="group" aria-label="候选编程工具">
              {toolSuggestions.map((tool) => (
                <button
                  key={tool}
                  type="button"
                  className="chip"
                  aria-pressed={toolName.trim() === tool}
                  onClick={() => setToolName(tool)}
                >
                  {tool}
                </button>
              ))}
            </div>
          )}
          <details style={ADVANCED_DETAILS} open={advancedOpen}>
            <summary
              style={ADVANCED_SUMMARY}
              onClick={(ev) => {
                ev.preventDefault();
                setAdvancedOpen((open) => !open);
              }}
            >
              高级：并发名额上限（默认 1）
            </summary>
            <Field
              label="并发名额上限"
              info={{
                summary: "这个 Bot 同时可占用的执行名额上限；占满后新的派发要等名额释放。",
                constraints: ["正整数，至少为 1。"],
                examples: [{ value: "1" }],
              }}
            >
              <TextInput
                aria-label="并发名额上限"
                type="number"
                min={1}
                value={concurrency}
                placeholder="例如：1"
                onChange={(ev) => setConcurrency(ev.target.value)}
              />
            </Field>
          </details>
          <Alert message={action.error} />
        </form>
      )}
    </ModalDialog>
  );
}

// ----------------------------------------------------------- 登记绑定

export type BindingQuickCreateDialogProps = {
  client: LuWuClient;
  projectId: string;
  open: boolean;
  repositories: RepositoryView[];
  onClose: () => void;
  /** 登记成功：外层刷新绑定列表并把新绑定回填进分工表单。 */
  onCreated: (binding: BindingView) => void | Promise<void>;
  /** 在弹窗里顺手新建的仓库：外层把它并进自己的仓库列表。 */
  onRepositoryCreated?: (repo: RepositoryView) => void;
};

export function BindingQuickCreateDialog(props: BindingQuickCreateDialogProps): JSX.Element | null {
  const { client, projectId, open, repositories, onClose } = props;
  const [repoList, setRepoList] = useState<RepositoryView[]>(repositories);
  const [repoId, setRepoId] = useState("");
  const [nodes, setNodes] = useState<NodeView[]>([]);
  const [nodeId, setNodeId] = useState("");
  const [path, setPath] = useState("");
  const [repoKey, setRepoKey] = useState("");
  const [nodesNote, setNodesNote] = useState<string | null>(null);
  // 第 2 步：绑定登记成功后的「人工核对并确认」（可选）。null 表示还停在第 1 步。
  const [pending, setPending] = useState<BindingView | null>(null);
  const [headOid, setHeadOid] = useState("");
  // 「工作区有未提交改动」的勾选值：与脏表单守卫无关，勿混用（#72 P1-04 注）。
  const [dirty, setDirty] = useState(false);
  // 第 2 步「人工核对并确认」的初始快照：HEAD 与未提交改动偏离它即 dirty。
  const [confirmBaseline, setConfirmBaseline] = useState<{ headOid: string; dirty: boolean } | null>(null);
  const action = useAction();
  const repoAction = useAction();
  const confirmAction = useAction();
  const canConfirm = typeof client.confirmBinding === "function";

  // 打开的那一帧初始化：仓库清单只在打开时取 props 的快照，之后在弹窗里新建的
  // 仓库由 createRepository 自己并进 repoList，不再被 props 的变化重置表单。
  // eslint-disable-next-line react-hooks/exhaustive-deps
  useEffect(() => {
    if (!open) return;
    setRepoList(repositories);
    setRepoId("");
    setNodeId("");
    setPath("");
    setRepoKey("");
    setNodesNote(null);
    setPending(null);
    setHeadOid("");
    setDirty(false);
    setConfirmBaseline(null);
    action.clear();
    repoAction.clear();
    confirmAction.clear();
    // 节点清单在打开时读一次：登记绑定要选一个节点。
    let cancelled = false;
    void (async () => {
      if (typeof client.listNodes !== "function") {
        setNodes([]);
        return;
      }
      try {
        const list = await client.listNodes();
        if (cancelled) return;
        setNodes(Array.isArray(list) ? list : []);
      } catch (err) {
        if (cancelled) return;
        setNodes([]);
        setNodesNote(describeError(err));
      }
    })();
    return () => {
      cancelled = true;
    };
    // 只在打开的那一帧初始化。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  const close = useCallback(() => {
    if (action.busy || repoAction.busy || confirmAction.busy) return;
    if (pending) {
      // 第 1 步已经登记成功：关弹窗时按「暂不确认」把待确认绑定回填，避免把已登记的绑定丢掉。
      void props.onCreated(pending);
      return;
    }
    onClose();
  }, [action.busy, repoAction.busy, confirmAction.busy, pending, props, onClose]);

  const canSubmit = repoId !== "" && nodeId !== "" && path.trim() !== "";

  const createRepository = () => {
    const key = repoKey.trim();
    if (key === "" || typeof client.createRepository !== "function") return;
    void repoAction.run(async () => {
      const created = await client.createRepository(projectId, key, "");
      setRepoList((prev) => (prev.some((repo) => repo.id === created.id) ? prev : [...prev, created]));
      setRepoId(created.id);
      setRepoKey("");
      props.onRepositoryCreated?.(created);
    });
  };

  const submit = () => {
    if (!canSubmit) return;
    void action.run(async () => {
      const created = await client.createBinding(projectId, {
        repo_id: repoId,
        node_id: nodeId,
        path: path.trim(),
        confirmed: false,
      });
      // 向后兼容守卫：老替身客户端没有 confirmBinding 时保持原行为，登记成功即回填并关闭。
      if (!canConfirm) {
        await props.onCreated(created);
        return;
      }
      // 真实客户端：进入第 2 步「人工核对并确认（可选）」，预填服务端观测值。
      confirmAction.clear();
      setPending(created);
      setHeadOid(created.observed_head ?? "");
      setDirty(created.observed_dirty ?? false);
      setConfirmBaseline({ headOid: created.observed_head ?? "", dirty: created.observed_dirty ?? false });
    });
  };

  // 脏表单守卫（#72 P1-04）：第 1 步任一输入偏离初始值，或第 2 步 HEAD / 未提交改动偏离预填值。
  const guardDirty = pending
    ? confirmBaseline !== null &&
      (headOid !== confirmBaseline.headOid || dirty !== confirmBaseline.dirty)
    : repoId !== "" || nodeId !== "" || path !== "" || repoKey !== "";

  const skipConfirm = () => {
    if (!pending) {
      onClose();
      return;
    }
    void props.onCreated(pending);
  };

  const submitConfirm = () => {
    if (!pending || !isFullOid(headOid)) return;
    void confirmAction.run(async () => {
      const confirmed = await client.confirmBinding(
        pending.id,
        headOid.trim(),
        dirty,
        pending.revision,
      );
      // 确认后的绑定回填给分工表单。
      await props.onCreated(confirmed);
    });
  };

  return (
    <ModalDialog
      open={open}
      title={
        pending
          ? "就地登记绑定 · 第 2 步：人工核对并确认绑定（可选）"
          : "就地登记绑定"
      }
      subtitle={
        pending
          ? "绑定已登记为待确认。能核对节点上的实际 HEAD 就现在确认；也可以先跳过，稍后在项目页确认。"
          : "登记后的绑定是待确认状态；登记好会自动回填进「创建分工」的绑定下拉框。"
      }
      onClose={close}
      dirty={guardDirty}
      footer={
        pending ? (
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={skipConfirm}
              disabled={confirmAction.busy}
            >
              暂不确认，直接使用待确认绑定
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={submitConfirm}
              disabled={confirmAction.busy || !isFullOid(headOid)}
            >
              核对无误，确认绑定并回填
            </button>
          </>
        ) : (
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={close}
              disabled={action.busy || repoAction.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={submit}
              disabled={action.busy || !canSubmit}
            >
              登记绑定
            </button>
          </>
        )
      }
    >
      {open && pending && (
        <form
          aria-label="就地核对确认绑定表单"
          style={{ display: "flex", flexDirection: "column", gap: 12 }}
          onSubmit={(ev) => {
            ev.preventDefault();
            submitConfirm();
          }}
        >
          <p className="label" style={{ margin: 0 }}>
            第 1 步已登记的待确认绑定：<span className="mono">{pending.id}</span>
          </p>
          <p className="label" style={{ margin: 0 }}>
            下面预填的是服务端观测到的 HEAD 与未提交改动；请人工核对节点上的实际提交后再确认，确认的 HEAD
            以你核对的结果为准。
          </p>
          <Field label="人工确认的 HEAD" info={CONFIRM_HEAD_INFO}>
            <TextInput
              aria-label="确认的 HEAD"
              mono
              placeholder="例如：40 位或 64 位提交 ID"
              value={headOid}
              onChange={(ev) => setHeadOid(ev.target.value)}
            />
          </Field>
          <CheckField
            label="工作区有未提交改动"
            checked={dirty}
            onChange={setDirty}
            info={CONFIRM_DIRTY_INFO}
          />
          <Alert message={confirmAction.error} />
        </form>
      )}
      {open && !pending && (
        <form
          aria-label="就地登记绑定表单"
          style={{ display: "flex", flexDirection: "column", gap: 12 }}
          onSubmit={(ev) => {
            ev.preventDefault();
            submit();
          }}
        >
          <Field
            label="仓库"
            info={{
              summary: "这次绑定对应的仓库；还没有仓库时，用下方「仓库标识」先登记一个。",
            }}
          >
            <Select
              aria-label="绑定的仓库"
              value={repoId}
              onChange={(ev) => setRepoId(ev.target.value)}
            >
              <option value="">选择仓库</option>
              {repoList.map((repo) => (
                <option key={repo.id} value={repo.id}>
                  {repo.logical_key}
                </option>
              ))}
            </Select>
          </Field>

          {typeof client.createRepository === "function" && (
            <div className="form-row" style={{ alignItems: "flex-end" }}>
              <Field
                label="仓库标识"
                hint="还没有仓库时就在这里先建一个"
                info={{
                  summary: "仓库在本项目内的稳定标识。",
                  constraints: ["同一项目内唯一。"],
                  examples: [{ label: "核心仓库", value: "luwu-core" }],
                }}
              >
                <TextInput
                  aria-label="仓库标识"
                  mono
                  value={repoKey}
                  placeholder="例如：luwu-core"
                  onChange={(ev) => setRepoKey(ev.target.value)}
                />
              </Field>
              <button
                type="button"
                className="button button--sm"
                disabled={repoAction.busy || repoKey.trim() === ""}
                onClick={createRepository}
              >
                <IconPlus size={14} />
                登记仓库
              </button>
            </div>
          )}
          <Alert message={repoAction.error} />

          <Field
            label="节点"
            info={{
              summary: "这条绑定所在的执行节点，只列出已登记的节点。",
              constraints: ["列表为空时先到节点页登记一个执行节点。"],
            }}
          >
            <Select aria-label="绑定的节点" value={nodeId} onChange={(ev) => setNodeId(ev.target.value)}>
              <option value="">选择节点</option>
              {nodes.map((node) => (
                <option key={node.id} value={node.id}>
                  {node.display_name}
                </option>
              ))}
            </Select>
          </Field>
          {nodesNote && <Alert message={nodesNote} />}
          {nodes.length === 0 && !nodesNote && (
            <p className="label">还没有登记节点：先到节点页登记一个执行节点，再回来绑定。</p>
          )}

          <Field
            label="节点上的目录"
            info={{
              summary: "代码仓库在该节点上的实际目录。",
              constraints: [
                "必须在该节点允许的根目录之内。",
                "登记后的绑定是待确认状态，确认在项目页完成。",
              ],
              examples: [{ label: "节点目录", value: "/srv/luwu/core" }],
            }}
          >
            <TextInput
              aria-label="节点上的目录"
              mono
              value={path}
              placeholder="例如：/srv/luwu/core"
              onChange={(ev) => setPath(ev.target.value)}
            />
          </Field>

          <Alert message={action.error} />
        </form>
      )}
    </ModalDialog>
  );
}
