// 仓库页（#104）：把「仓库」与「落盘记录」（原仓库绑定）合并成一页 master-detail。
//   * 左列是仓库清单（整行点击选中，行上不再平铺按钮）；右列是选中仓库的详情与「已落盘的机器」；
//   * 「+ 添加仓库」抽屉一张表做完「建仓库 + 建绑定 + 分发」：粘贴 Git 地址自动推出名称、
//     探测默认分支、按「机器允许根目录/仓库名」拼好落盘目录、自动匹配凭据；
//   * 分发完成且观测 HEAD 与分支最新一致、工作区干净 → 自动确认「已就位」；对不上才走琥珀告警，
//     就地给出「核对无误，确认就位」与「同步到最新 <branch>」两个动作，全程不手填 40 位 HEAD。
//
// 后端既有约束，界面不绕：
//   * 同一仓库同一机器只有一条绑定（UNIQUE(project_id, repo_id, node_id)）——已落盘的机器在下拉里禁用；
//   * 同一节点上的目录全平台唯一（UNIQUE(node_id, path_key)）——目录碰撞仍由服务端拒绝并原样显示；
//   * 同一 trusted_remote 在项目内互斥占用——再贴一次同一地址按「已有仓库加机器」处理，不重复建仓库。

import { useCallback, useEffect, useMemo, useRef, useState, type CSSProperties, type ReactNode } from "react";

import type {
  BindingView,
  GitHostScanResult,
  LuWuClient,
  NodeView,
  ProvisionJobView,
  RemoteRefView,
  RepositoryAliasView,
  RepositoryView,
} from "../../api/client";
import { CredentialPicker, type CredentialPickerMode } from "../credentials/CredentialPicker";
import { CredentialsManagerDrawer } from "../credentials/CredentialsManagerDrawer";
import type { PeekTarget } from "../peek/EntityPeekDrawer";
import {
  Alert,
  ConfirmDialog,
  CopyButton,
  Drawer,
  EntityChip,
  Facts,
  Field,
  ModalDialog,
  Select,
  TextInput,
  describeError,
  handleSelectableRowClick,
  handleSelectableRowKeyDown,
  useAction,
  type InfoContent,
} from "../ui/controls";
import { IconAlertTriangle, IconCheck, IconFolder, IconKey, IconPlus } from "../ui/icons";
import {
  ProvisionJobPanel,
  hasClientMethod,
  isProvisionJobActive,
  isProvisionJobSucceeded,
  useProvisionJobPoll,
} from "../ui/provision";

export type RepositorySectionProps = {
  client: LuWuClient;
  projectId: string;
  /** 仓库清单；null 表示还在读。 */
  repositories: RepositoryView[] | null;
  nodes: NodeView[];
  /** 已归档节点（#95）：只用于判定分发作业所属节点已归档，不参与机器下拉。 */
  archivedNodes?: NodeView[];
  bindings: BindingView[] | null;
  /** 分发入口只在托管路径显式启用、且客户端有分发接口时才出现。 */
  canDistribute: boolean;
  /** 所属项目已归档（逻辑删除）：本页只读，只留「查看已归档仓库」与只读清单（#88）。 */
  projectArchived?: boolean;
  /** 是否一并列出已归档仓库（默认 false）。 */
  showArchived: boolean;
  onToggleArchived: () => void;
  onChanged: () => Promise<void>;
  onPeek: (target: PeekTarget) => void;
};

// ------------------------------------------------------------------ 版式

const TOOLBAR: CSSProperties = { display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" };
const MENU_WRAP: CSSProperties = { position: "relative", display: "inline-block" };
const MENU: CSSProperties = {
  position: "absolute",
  right: 0,
  top: "calc(100% + 4px)",
  zIndex: 20,
  minWidth: 196,
  display: "flex",
  flexDirection: "column",
  gap: 2,
  padding: 6,
  border: "1px solid var(--border-subtle)",
  borderRadius: 6,
  background: "var(--surface-elevated)",
  boxShadow: "0 6px 18px rgba(0, 0, 0, 0.12)",
};
const MENU_ITEM: CSSProperties = { justifyContent: "flex-start", width: "100%" };
const MENU_RULE: CSSProperties = {
  border: 0,
  borderTop: "1px solid var(--border-subtle)",
  margin: "4px 0",
};
const COPY_ROW: CSSProperties = { display: "inline-flex", alignItems: "center", gap: 6, flexWrap: "wrap" };
const ALIAS_ROW: CSSProperties = { display: "inline-flex", alignItems: "center", gap: 6, flexWrap: "wrap" };
const FORM_STACK: CSSProperties = { display: "flex", flexDirection: "column", gap: 12 };
const DIST_ACTIONS: CSSProperties = { display: "flex", gap: 8, flexWrap: "wrap", marginTop: 10 };
const CARD_ACTIONS: CSSProperties = { display: "flex", gap: 8, flexWrap: "wrap", marginTop: 8 };
const BIND_CARD: CSSProperties = {
  padding: "10px 12px",
  border: "1px solid var(--border-subtle)",
  borderRadius: 6,
  background: "var(--surface-card)",
};
const BIND_CARD_WARN: CSSProperties = { ...BIND_CARD, borderColor: "var(--fact-pending)" };
const PENDING_NOTE: CSSProperties = {
  margin: "6px 0 0",
  color: "var(--fact-pending)",
  fontSize: 13,
  lineHeight: 1.5,
};
const SETTLE_WARN: CSSProperties = {
  marginTop: 8,
  padding: "8px 10px",
  border: "1px solid var(--fact-pending)",
  borderRadius: 6,
  background: "var(--fact-pending-soft)",
  color: "var(--fact-pending)",
  fontSize: 13,
  lineHeight: 1.5,
};
const SETTLE_OK: CSSProperties = {
  display: "flex",
  alignItems: "center",
  gap: 6,
  margin: "8px 0 0",
  color: "var(--fact-ok)",
  fontSize: 13,
};
const CARD_STACK: CSSProperties = { display: "flex", flexDirection: "column", gap: 10 };
const TECH_DETAILS: CSSProperties = {
  marginTop: 12,
  padding: "8px 10px",
  border: "1px dashed var(--border-subtle)",
  borderRadius: 4,
};
const TECH_SUMMARY: CSSProperties = {
  cursor: "pointer",
  fontSize: 12.5,
  fontWeight: 600,
  color: "var(--text-secondary)",
};
const TECH_LINE: CSSProperties = { margin: "4px 0 0", display: "flex", gap: 6, flexWrap: "wrap" };

/** CopyableValue 把一段等宽文本与它的一键复制按钮并排放在一起；文本原样保留。 */
function CopyableValue(props: { value: string; label: string; children?: ReactNode }): JSX.Element {
  return (
    <span style={COPY_ROW}>
      <span className="mono">{props.children ?? props.value}</span>
      <CopyButton value={props.value} label={props.label} />
    </span>
  );
}

// ------------------------------------------------------------ 字段说明（口径沿用后端）

const REPO_NAME_INFO: InfoContent = {
  summary: "仓库名称按 Git 地址自动推导（取地址末段并去掉 .git），可以改；同一项目内唯一，建议小写短横线。",
  constraints: ["同一项目内唯一"],
  examples: [{ value: "luwu-core" }],
};

const GIT_ADDRESS_INFO: InfoContent = {
  summary:
    "要放到机器上的 Git 地址：支持公开 / 私有 HTTPS、SSH，以及服务端用 --git-http-allow-host 精确放行的内网 HTTP；离线来源填托管目录 sources/ 下的仓库绝对路径。同一个地址在项目里只能归属一个仓库，再贴一次会直接给已有仓库加一台机器。",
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

const BRANCH_INFO: InfoContent = {
  summary:
    "从远端自动探测得到的分支下拉，默认选中 main / master 这类主干分支，可以改；分发结果以节点上实际观测到的 HEAD 为准。",
  examples: [
    { label: "分支", value: "main" },
    { label: "标签或提交", value: "v1.0.0" },
  ],
};

const TARGET_MACHINE_INFO: InfoContent = {
  summary: "代码落到哪台机器上；同一台机器上同一个仓库只能有一条落盘记录，已经落过的机器在下拉里禁用。",
};

const PLACEMENT_PATH_INFO: InfoContent = {
  summary: "仓库在机器上的目录，自动按「机器的允许根目录/仓库名」拼好，可以改；改过之后换机器不再跟着覆盖。同一机器上的目录全平台唯一。",
  examples: [
    { label: "Linux", value: "/srv/luwu/core" },
    { label: "macOS", value: "/Users/you/work/core" },
  ],
};

const CREDENTIAL_INFO: InfoContent = {
  summary:
    "访问 Git 地址用的凭据引用，只填文件名或 agent，绝不粘贴凭据正文。SSH 填 agent 或托管目录 keys/ 下的密钥文件名；私有 HTTPS（及白名单内网 HTTP）填托管目录 tokens/ 下的令牌文件名（文件第 1 行用户名、第 2 行令牌，权限 0600）；公开 HTTPS 与离线来源留空。",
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

const REPO_ALIAS_REMOTE_INFO: InfoContent = {
  summary:
    "这条仓库的另一个可信远程地址（例如换了域名或镜像）。保存后只作为拉取备选，显示在 Git 地址下方，不占用新的仓库条目；同一个地址在项目内只能归属一个仓库。",
  constraints: ["不含空白或控制字符，不能在地址里写用户名、口令或查询参数"],
  examples: [{ label: "SSH 地址", value: "git@github.com:org/luwu.git" }],
};

// ------------------------------------------------------------ 自动推导

/** deriveRepoName 从 Git 地址推导仓库名称：取地址末段并去掉 .git 后缀。 */
export function deriveRepoName(remote: string): string {
  const clean = remote
    .trim()
    .split(/[?#]/)[0]!
    .replace(/\/+$/, "")
    .replace(/\.git$/i, "");
  const segments = clean.split(/[/:\\]/).filter((part) => part !== "");
  return segments.length > 0 ? segments[segments.length - 1]! : "";
}

/** shortRemote 把 Git 地址去掉协议、用户与 .git 后缀，便于在清单里辨认。 */
export function shortRemote(remote: string): string {
  return remote
    .trim()
    .replace(/^[a-z][a-z0-9+.-]*:\/\//i, "")
    .replace(/^git@/, "")
    .replace(/\.git$/i, "")
    .replace(":", "/")
    .replace(/\/+$/, "");
}

/** primaryRemote 取仓库的主 Git 地址：已登记地址里的第一条。 */
export function primaryRemote(repo: RepositoryView | null | undefined): string {
  const aliases = repo?.aliases ?? [];
  return aliases.length > 0 ? aliases[0]!.trusted_remote : "";
}

const PREFERRED_BRANCHES = ["main", "master", "trunk", "develop", "dev"] as const;

/** pickDefaultBranch 从探测到的引用里挑默认分支：先认主干名，其次唯一分支 / 第一个分支。 */
export function pickDefaultBranch(refs: RemoteRefView[]): string {
  const names = refs.filter((item) => item.kind === "branch").map((item) => item.name);
  if (names.length === 0) return "";
  for (const candidate of PREFERRED_BRANCHES) {
    if (names.includes(candidate)) return candidate;
  }
  return names[0]!;
}

/** autoPlacementPath 按「机器允许根目录/仓库名」拼出落盘目录。 */
export function autoPlacementPath(allowedRoot: string | undefined, repoName: string): string {
  const root = (allowedRoot ?? "").trim().replace(/\/+$/, "");
  const name = repoName.trim();
  if (root === "") return "";
  return name === "" ? root : `${root}/${name}`;
}

/** findExistingRepository 判断这次填的地址 / 名称是不是已经在项目里登记过。 */
function findExistingRepository(
  repositories: RepositoryView[],
  remote: string,
  name: string,
): { repo: RepositoryView; via: "remote" | "name" } | null {
  const live = repositories.filter((repo) => !repo.archived_at);
  const url = remote.trim();
  if (url !== "") {
    const byRemote = live.find((repo) =>
      (repo.aliases ?? []).some((alias) => alias.trusted_remote === url),
    );
    if (byRemote) return { repo: byRemote, via: "remote" };
  }
  const key = name.trim();
  if (key !== "") {
    const byName = live.find((repo) => repo.logical_key === key);
    if (byName) return { repo: byName, via: "name" };
  }
  return null;
}

/** remoteLooksComplete 只对「像是填完了」的地址自动探测分支，避免边打字边发请求。 */
function remoteLooksComplete(remote: string): boolean {
  const value = remote.trim();
  if (/\s/.test(value)) return false;
  if (/^(https?|ssh):\/\/[^\s/]+\/\S+/.test(value)) return true;
  return /^[^@\s/]+@[^:\s/]+:\S+/.test(value);
}

/** errorCodeOf 读服务端错误码：ApiFailure 把信封放在 err.error 里，替身也可能直接挂在 err 上。 */
function errorCodeOf(err: unknown): string {
  const failure = err as { error?: { code?: string }; code?: string };
  return failure?.error?.code ?? failure?.code ?? "";
}

/** pickerModeForRemote 按 Git 地址推断凭据类型：HTTPS/HTTP 用令牌，SSH 用钥匙，其余自动。 */
function pickerModeForRemote(remote: string): CredentialPickerMode {
  const r = remote.trim();
  if (/^https?:\/\//i.test(r)) return "token";
  if (/^\//.test(r)) return "auto";
  if (r !== "") return "ssh";
  return "auto";
}

/** isSSHRemote 判断 Git 地址是不是 SSH（ssh:// 或 git@host:org/repo.git 写法）。 */
function isSSHRemote(remote: string): boolean {
  const r = remote.trim();
  return /^ssh:\/\//i.test(r) || /^[^@\s/]+@[^:\s/]+:/i.test(r);
}

function labelOfNode(nodes: NodeView[], nodeId: string): string {
  const found = nodes.find((node) => node.id === nodeId);
  return found ? found.display_name : nodeId;
}

/** 本页会话里记住的「上次往这台仓库放代码时用的分支 / 凭据 / 探测到的最新提交」。服务端不存分支。 */
type PlacementMemo = { ref: string; credentialRef: string; latestOid: string | null };

// ------------------------------------------------------ 自动就位的判定

type SettlementKind = "idle" | "waiting" | "auto" | "confirming" | "settled" | "manual";

/**
 * settlementOf 是自动就位的唯一判据：分发成功、工作区干净、节点观测到的 HEAD 等于分支最新提交，
 * 而且绑定清单里已经读回这条绑定，才自动确认；任何一项对不上都交给人看一眼并说清原因。
 */
function settlementOf(
  job: ProvisionJobView | null,
  binding: BindingView | null,
  latestOid: string | null,
  branch: string,
): { kind: SettlementKind; reason: string } {
  if (!job || !isProvisionJobSucceeded(job.state)) return { kind: "idle", reason: "" };
  if (binding && binding.state === "confirmed") return { kind: "settled", reason: "" };
  if (binding === null) {
    if (job.binding_id) {
      return { kind: "waiting", reason: "正在从服务端读回这次分发留下的绑定……" };
    }
    return { kind: "manual", reason: "服务端没有给出这次分发对应的绑定，没法确认就位。" };
  }
  if (job.dirty === true) {
    return { kind: "manual", reason: "节点上的工作区有未提交的改动，没有自动就位。" };
  }
  if (job.dirty !== false) {
    return { kind: "manual", reason: "服务端没有报告工作区是否干净，没法自动判断，所以没有自动就位。" };
  }
  if (!job.head) {
    return { kind: "manual", reason: "服务端没有给出节点上报的 HEAD，没法确认是否与最新提交一致。" };
  }
  if (latestOid === null || latestOid === "") {
    return {
      kind: "manual",
      reason: `没有探测到 ${branch} 的最新提交，没法自动判断是否一致：核对后点「核对无误，确认就位」，或先同步一次。`,
    };
  }
  if (latestOid.toLowerCase() !== job.head.toLowerCase()) {
    return {
      kind: "manual",
      reason: `节点上的 HEAD（${job.head.slice(0, 7)}）不是 ${branch} 的最新提交（${latestOid.slice(0, 7)}）：可能落后或不是同一个提交。`,
    };
  }
  return { kind: "auto", reason: "" };
}

/**
 * useDistributionSettlement 在分发作业成功后按观测值自动确认就位：
 *   * 只看服务端给出的 job.head / job.dirty 与探测到的分支最新提交，不猜；
 *   * 自动确认走既有的 confirmBinding（带页面刚读到的绑定修订）；
 *   * 每个作业最多自动尝试一次，失败或对不上就停手交给人。
 */
function useDistributionSettlement(args: {
  client: LuWuClient;
  job: ProvisionJobView | null;
  bindings: BindingView[] | null;
  latestOid: string | null;
  branch: string;
  onChanged: () => Promise<void>;
}): { kind: SettlementKind; reason: string; binding: BindingView | null; error: string | null } {
  const { client, job, bindings, latestOid, branch, onChanged } = args;
  const binding = job?.binding_id
    ? ((bindings ?? []).find((item) => item.id === job.binding_id) ?? null)
    : null;
  const base = settlementOf(job, binding, latestOid, branch);
  const [override, setOverride] = useState<{
    jobId: string;
    kind: "confirming" | "settled" | "manual";
    reason: string;
  } | null>(null);
  const [error, setError] = useState<string | null>(null);
  const attempted = useRef("");

  useEffect(() => {
    if (!job || base.kind !== "auto") return;
    if (attempted.current === job.id) return;
    const target = binding;
    if (!target) return;
    attempted.current = job.id;
    const jobId = job.id;
    const head = job.head ?? "";
    setOverride({ jobId, kind: "confirming", reason: "" });
    // 每个作业只自动尝试一次：轮询刷新作业对象时不会重复提交，也不会半途把结论丢掉。
    void (async () => {
      try {
        await client.confirmBinding(target.id, head, false, target.revision);
        setError(null);
        setOverride({ jobId, kind: "settled", reason: "" });
        await onChanged();
      } catch (err) {
        setError(describeError(err));
        setOverride({
          jobId,
          kind: "manual",
          reason: `自动确认没有成功：${describeError(err)}。核对后点「核对无误，确认就位」。`,
        });
      }
    })();
    // base.kind 是本判据的结论；binding 的修订与作业值变了都会重新进入这个分支。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [job, base.kind, binding, client, onChanged]);

  if (base.kind === "settled") return { kind: "settled", reason: "", binding, error };
  if (override && job && override.jobId === job.id) {
    return { kind: override.kind, reason: override.reason, binding, error };
  }
  return { kind: base.kind, reason: base.reason, binding, error };
}

/** SettlementNote 把自动就位的结论与「对不上时」的两个就地动作画成同一段提示。 */
function SettlementNote(props: {
  kind: SettlementKind;
  reason: string;
  branch: string;
  error?: string | null;
  onConfirm?: () => void;
  onSync?: () => void;
  confirmDisabled?: boolean;
  syncDisabled?: boolean;
}): JSX.Element | null {
  const { kind, reason, branch, onConfirm, onSync } = props;
  if (kind === "idle") return null;
  if (kind === "settled") {
    return (
      <p role="status" style={SETTLE_OK}>
        <IconCheck size={14} />
        已就位：节点上的 HEAD 与 {branch === "" ? "分支最新提交" : branch} 一致、工作区干净，已自动确认。
      </p>
    );
  }
  if (kind === "confirming" || kind === "auto") {
    return (
      <p role="status" className="label" style={{ margin: "8px 0 0" }}>
        正在核对观测值：HEAD 一致且工作区干净时会自动确认就位……
      </p>
    );
  }
  if (kind === "waiting") {
    return (
      <p role="status" className="label" style={{ margin: "8px 0 0" }}>
        {reason}
      </p>
    );
  }
  return (
    <div role="note" aria-label="待人工确认" style={SETTLE_WARN}>
      <p style={{ margin: 0, display: "flex", gap: 6, alignItems: "flex-start" }}>
        <IconAlertTriangle size={14} />
        <span>{reason}</span>
      </p>
      <div style={CARD_ACTIONS}>
        {onConfirm && (
          <button
            type="button"
            className="button button--sm button--primary"
            disabled={props.confirmDisabled === true}
            onClick={onConfirm}
          >
            <IconCheck size={14} />
            核对无误，确认就位
          </button>
        )}
        {onSync && (
          <button
            type="button"
            className="button button--sm"
            disabled={props.syncDisabled === true}
            onClick={onSync}
          >
            同步到最新{branch === "" ? "" : ` ${branch}`}
          </button>
        )}
      </div>
    </div>
  );
}

// ------------------------------------------------------------ 仓库页

/** 仓库行的状态胶囊：未落盘 / N 台待确认 / 已就位 N 台；归档行只标已归档。 */
function repoStatusBadge(repo: RepositoryView, bindings: BindingView[]): JSX.Element {
  if (repo.archived_at) return <span className="badge badge--warning">已归档</span>;
  const live = bindings.filter((item) => !item.archived_at);
  if (live.length === 0) return <span className="badge">未落盘</span>;
  const pending = live.filter((item) => item.state !== "confirmed").length;
  if (pending > 0) {
    return (
      <span className="badge badge--warning">
        <IconAlertTriangle size={12} />
        {pending} 台待确认
      </span>
    );
  }
  return (
    <span className="badge badge--ok">
      <IconCheck size={12} />
      已就位 {live.length} 台
    </span>
  );
}

/** pendingReasonText 用大白话说清一条待确认的落盘记录差在哪。 */
function pendingReasonText(binding: BindingView, branch: string, latestOid: string | null): string {
  if (binding.observed_dirty === true) {
    return "这台机器上的工作区有未提交改动：核对改动后再确认就位。";
  }
  if (!binding.observed_head) {
    return "还没有观测到这台机器上的 HEAD：先同步一次，或等分发结果回报。";
  }
  if (latestOid && branch !== "" && binding.observed_head.toLowerCase() !== latestOid.toLowerCase()) {
    return `这台机器上的 HEAD（${binding.observed_head.slice(0, 7)}）不是 ${branch} 的最新提交（${latestOid.slice(0, 7)}）：点「同步到最新 ${branch}」把代码对齐，或核对后确认就位。`;
  }
  return "还没有确认就位：核对这台机器上的目录与提交，没问题就点「核对无误，确认就位」。";
}

export function RepositorySection(props: RepositorySectionProps): JSX.Element {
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
    onPeek,
  } = props;

  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [moreOpen, setMoreOpen] = useState(false);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [placement, setPlacement] = useState<PlacementMode | null>(null);
  // 上次在本页放代码时用过的分支 / 凭据 / 最新提交：只活在本页会话里（服务端不存分支）。
  const [memos, setMemos] = useState<Record<string, PlacementMemo>>({});

  // #84 维护动作：改名 / 归档 / 远程地址 / 目录 / 移除记录 / 恢复。
  const [renameTarget, setRenameTarget] = useState<{ repo: RepositoryView; logicalKey: string } | null>(null);
  const [archiveTarget, setArchiveTarget] = useState<RepositoryView | null>(null);
  const [aliasTarget, setAliasTarget] = useState<RepositoryView | null>(null);
  const [aliasRemote, setAliasRemote] = useState("");
  const [aliasRemoval, setAliasRemoval] = useState<{
    repo: RepositoryView;
    alias: RepositoryAliasView;
  } | null>(null);
  const [pathTarget, setPathTarget] = useState<{ binding: BindingView; path: string } | null>(null);
  const [removeBindingTarget, setRemoveBindingTarget] = useState<BindingView | null>(null);
  // 就地把已落盘的那份代码同步到最新：同一时间只跟一条同步作业。
  const [sync, setSync] = useState<{ bindingId: string; repoId: string; job: ProvisionJobView } | null>(null);
  const [syncError, setSyncError] = useState<string | null>(null);

  const renameAction = useAction();
  const archiveAction = useAction();
  const aliasAction = useAction();
  const deleteAliasAction = useAction();
  const restoreAction = useAction();
  const pathAction = useAction();
  const removeBindingAction = useAction();
  const confirmAction = useAction();
  const syncAction = useAction();

  // 归档项目 = 逻辑删除（#88）：写入口一律收起；「查看已归档仓库」这类只读开关只看客户端能力。
  const canToggleArchived =
    hasClientMethod(client, "removeRepository") || hasClientMethod(client, "removeBinding");
  const canCreate = !projectArchived;
  const canAddAlias = hasClientMethod(client, "createRepositoryAlias") && !projectArchived;
  const canUpdateRepository = hasClientMethod(client, "updateRepository") && !projectArchived;
  const canRemoveRepository = hasClientMethod(client, "removeRepository") && !projectArchived;
  const canRestoreRepository = hasClientMethod(client, "restoreRepository") && !projectArchived;
  const canDeleteAlias = hasClientMethod(client, "deleteRepositoryAlias") && !projectArchived;
  const canConfirm = hasClientMethod(client, "confirmBinding") && !projectArchived;
  const canEditPath = hasClientMethod(client, "updateBindingPath") && !projectArchived;
  const canRemoveBinding = hasClientMethod(client, "removeBinding") && !projectArchived;
  const canRestoreBinding = hasClientMethod(client, "restoreBinding") && !projectArchived;
  const canDistributeHere = canDistribute && !projectArchived;

  const allRepos = repositories ?? [];
  const liveRepos = allRepos.filter((repo) => !repo.archived_at);
  const selected = allRepos.find((repo) => repo.id === selectedId) ?? liveRepos[0] ?? allRepos[0] ?? null;

  const bindingsOf = useCallback(
    (repoId: string): BindingView[] => (bindings ?? []).filter((item) => item.repo_id === repoId),
    [bindings],
  );

  // ---------------------------------------- 就地同步作业的轮询与自动就位
  useProvisionJobPoll(
    client,
    sync?.job ?? null,
    (next) => setSync((cur) => (cur ? { ...cur, job: next } : cur)),
    (message) => setSyncError(message),
  );
  const syncRefreshedFor = useRef("");
  useEffect(() => {
    const current = sync?.job;
    if (!current) return;
    if (isProvisionJobActive(current.state)) return;
    const key = `${current.id}:${current.state}`;
    if (syncRefreshedFor.current === key) return;
    syncRefreshedFor.current = key;
    void onChanged();
  }, [sync, onChanged]);
  const syncMemo = sync ? memos[sync.repoId] ?? null : null;
  const syncSettlement = useDistributionSettlement({
    client,
    job: sync?.job ?? null,
    bindings,
    latestOid: syncMemo?.latestOid ?? null,
    branch: syncMemo?.ref ?? "",
    onChanged,
  });

  // ---------------------------------------- 动作
  const remember = (repoId: string, memo: PlacementMemo) => {
    setMemos((cur) => ({ ...cur, [repoId]: memo }));
  };

  const confirmNow = async (binding: BindingView) => {
    const head = binding.observed_head ?? "";
    if (!head || confirmAction.busy) return;
    await confirmAction.run(async () => {
      await client.confirmBinding(binding.id, head, binding.observed_dirty === true, binding.revision);
      await onChanged();
    });
  };

  const syncBinding = async (repo: RepositoryView, binding: BindingView) => {
    const memo = memos[repo.id] ?? null;
    const remote = primaryRemote(repo);
    if (!memo || !remote) {
      // 不知道分支 / 凭据（例如刷新过页面）：打开抽屉，探测后由人选一次。
      setPlacement({ kind: "resync", repo, binding });
      return;
    }
    if (syncAction.busy) return;
    setSyncError(null);
    await syncAction.run(async () => {
      const created = await client.distributeRepository(projectId, {
        node_id: binding.node_id,
        repo_id: repo.id,
        path: binding.canonical_path,
        remote,
        ref: memo.ref,
        credential_ref: memo.credentialRef,
      });
      setSync({ bindingId: binding.id, repoId: repo.id, job: created });
    });
  };

  const submitRename = async () => {
    if (!renameTarget) return;
    const key = renameTarget.logicalKey.trim();
    if (!key) return;
    const target = renameTarget.repo;
    const ok = await renameAction.run(async () => {
      await client.updateRepository(
        projectId,
        target.id,
        { logical_key: key, default_baseline: target.default_baseline ?? "" },
        target.revision,
      );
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
      await client.removeRepository(projectId, target.id, target.revision);
      await onChanged();
    });
    if (ok) {
      setArchiveTarget(null);
      archiveAction.clear();
    }
  };

  const submitRestore = async (repo: RepositoryView) => {
    if (restoreAction.busy) return;
    await restoreAction.run(async () => {
      await client.restoreRepository(projectId, repo.id, repo.revision);
      await onChanged();
    });
  };

  const openAliasDialog = (repo: RepositoryView) => {
    aliasAction.clear();
    setSettingsOpen(false);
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

  const submitRemoveBinding = async () => {
    const target = removeBindingTarget;
    if (!target || removeBindingAction.busy) return;
    const ok = await removeBindingAction.run(async () => {
      await client.removeBinding(target.id, target.revision);
      await onChanged();
    });
    if (ok) {
      setRemoveBindingTarget(null);
      removeBindingAction.clear();
    }
  };

  const submitRestoreBinding = async (binding: BindingView) => {
    if (restoreAction.busy) return;
    await restoreAction.run(async () => {
      await client.restoreBinding(binding.id, binding.revision);
      await onChanged();
    });
  };

  // ---------------------------------------- 详情里的「已落盘的机器」卡片
  const renderBindingCard = (repo: RepositoryView, binding: BindingView): JSX.Element => {
    const archived = Boolean(binding.archived_at);
    const nodeName = labelOfNode(nodes, binding.node_id);
    const memo = memos[repo.id] ?? null;
    const branch = memo?.ref ?? "";
    const latestOid = memo?.latestOid ?? null;
    const pending = !archived && binding.state !== "confirmed";
    const syncing = sync !== null && sync.bindingId === binding.id;
    return (
      <article
        key={binding.id}
        style={pending ? BIND_CARD_WARN : BIND_CARD}
        aria-label={`机器 ${nodeName}`}
      >
        <div className="row__headline">
          <EntityChip
            kind="node"
            id={binding.node_id}
            name={nodeName}
            onPeek={() => onPeek({ kind: "node", nodeId: binding.node_id })}
            copyable
          />
          {archived ? (
            <span className="badge badge--warning">已归档</span>
          ) : binding.state === "confirmed" ? (
            <span className="badge badge--ok">
              <IconCheck size={12} />
              已就位
            </span>
          ) : (
            <span className="badge badge--warning">
              <IconAlertTriangle size={12} />
              待人工确认
            </span>
          )}
        </div>
        <p className="label" style={{ margin: "6px 0 0" }}>
          目录：<span className="mono">{binding.canonical_path}</span>{" "}
          <CopyButton value={binding.canonical_path} label="复制绑定路径" />
          {branch !== "" && (
            <>
              {" "}
              · 分支：<span className="mono">{branch}</span>
            </>
          )}
        </p>
        <p className="label" style={{ margin: "4px 0 0" }}>
          当前提交：
          {binding.observed_head ? (
            <>
              <span className="mono">{binding.observed_head.slice(0, 7)}</span>{" "}
              <CopyButton value={binding.observed_head} label="复制观测 HEAD" />
              {binding.observed_dirty === true
                ? "（工作区有未提交改动）"
                : binding.observed_dirty === false
                  ? "（工作区干净）"
                  : ""}
            </>
          ) : (
            "还没有观测到"
          )}
        </p>
        {pending && (
          <p role="note" style={PENDING_NOTE}>
            {pendingReasonText(binding, branch, latestOid)}
          </p>
        )}
        {(!archived || canRestoreBinding) && (
          <div style={CARD_ACTIONS}>
            {pending && canConfirm && (
              <button
                type="button"
                className="button button--sm button--primary"
                disabled={confirmAction.busy || !binding.observed_head}
                onClick={() => void confirmNow(binding)}
              >
                <IconCheck size={14} />
                核对无误，确认就位
              </button>
            )}
            {!archived && canDistributeHere && (
              <button
                type="button"
                className={`button button--sm${pending ? "" : " button--quiet"}`}
                disabled={syncAction.busy || syncing}
                onClick={() => void syncBinding(repo, binding)}
              >
                同步到最新{branch === "" ? "" : ` ${branch}`}
              </button>
            )}
            {!archived && canEditPath && (
              <button
                type="button"
                className="button button--sm button--quiet"
                onClick={() => {
                  pathAction.clear();
                  setPathTarget({ binding, path: binding.canonical_path });
                }}
              >
                修改目录
              </button>
            )}
            {!archived && canRemoveBinding && (
              <button
                type="button"
                className="button button--sm button--quiet"
                onClick={() => {
                  removeBindingAction.clear();
                  setRemoveBindingTarget(binding);
                }}
              >
                移除记录
              </button>
            )}
            {archived && canRestoreBinding && (
              <button
                type="button"
                className="button button--sm button--primary"
                disabled={restoreAction.busy}
                onClick={() => void submitRestoreBinding(binding)}
              >
                恢复记录
              </button>
            )}
          </div>
        )}
        {syncing && sync && (
          <div style={{ marginTop: 10 }}>
            <ProvisionJobPanel
              job={sync.job}
              label="同步步骤日志"
              archived={archivedNodes.some((item) => item.id === sync.job.node_id)}
              busy={false}
              cancelLabel="取消同步"
              retryLabel="重试同步"
              onCancel={
                hasClientMethod(client, "cancelProvisionJob")
                  ? () =>
                      void (async () => {
                        try {
                          const next = await client.cancelProvisionJob(sync.job.id);
                          setSync((cur) => (cur ? { ...cur, job: next } : cur));
                        } catch (err) {
                          setSyncError(describeError(err));
                        }
                      })()
                  : undefined
              }
              onRetry={
                hasClientMethod(client, "retryProvisionJob")
                  ? () =>
                      void (async () => {
                        try {
                          const next = await client.retryProvisionJob(sync.job.id);
                          setSync((cur) => (cur ? { ...cur, job: next } : cur));
                        } catch (err) {
                          setSyncError(describeError(err));
                        }
                      })()
                  : undefined
              }
              onCheck={
                hasClientMethod(client, "getProvisionJob")
                  ? () =>
                      void (async () => {
                        try {
                          const next = await client.getProvisionJob(sync.job.id);
                          setSync((cur) => (cur ? { ...cur, job: next } : cur));
                        } catch (err) {
                          setSyncError(describeError(err));
                        }
                      })()
                  : undefined
              }
              onResolve={
                hasClientMethod(client, "cancelProvisionJob")
                  ? () =>
                      void (async () => {
                        try {
                          const next = await client.cancelProvisionJob(sync.job.id);
                          setSync((cur) => (cur ? { ...cur, job: next } : cur));
                        } catch (err) {
                          setSyncError(describeError(err));
                        }
                      })()
                  : undefined
              }
            />
            <Alert message={syncError} />
            <SettlementNote
              kind={syncSettlement.kind}
              reason={syncSettlement.reason}
              branch={syncMemo?.ref ?? ""}
              onConfirm={
                canConfirm && syncSettlement.binding && syncSettlement.binding.observed_head
                  ? () => void confirmNow(syncSettlement.binding!)
                  : undefined
              }
              confirmDisabled={confirmAction.busy}
              onSync={canDistributeHere ? () => void syncBinding(repo, binding) : undefined}
              syncDisabled={syncAction.busy}
            />
            <Alert message={syncSettlement.error} />
          </div>
        )}
      </article>
    );
  };

  // ---------------------------------------- 详情
  const detail = selected === null ? null : (
    <div>
      <div className="panel__head">
        <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
          <h5 className="section__title" style={{ margin: 0 }}>
            {selected.logical_key}
          </h5>
          {repoStatusBadge(selected, bindingsOf(selected.id))}
        </div>
        <div className="row__actions">
          {!selected.archived_at && (canAddAlias || canUpdateRepository || canRemoveRepository) && (
            <div style={MENU_WRAP}>
              <button
                type="button"
                className="button button--sm"
                aria-haspopup="menu"
                aria-expanded={settingsOpen}
                onClick={() => setSettingsOpen((open) => !open)}
              >
                仓库设置 ▾
              </button>
              {settingsOpen && (
                <div role="menu" aria-label="仓库设置" style={MENU}>
                  {canAddAlias && (
                    <button
                      type="button"
                      role="menuitem"
                      className="button button--sm button--quiet"
                      style={MENU_ITEM}
                      onClick={() => openAliasDialog(selected)}
                    >
                      添加镜像 / 备用地址…
                    </button>
                  )}
                  {canUpdateRepository && (
                    <button
                      type="button"
                      role="menuitem"
                      className="button button--sm button--quiet"
                      style={MENU_ITEM}
                      onClick={() => {
                        setSettingsOpen(false);
                        renameAction.clear();
                        setRenameTarget({ repo: selected, logicalKey: selected.logical_key });
                      }}
                    >
                      修改仓库名称…
                    </button>
                  )}
                  {canRemoveRepository && (
                    <>
                      <hr style={MENU_RULE} />
                      <button
                        type="button"
                        role="menuitem"
                        className="button button--sm button--quiet"
                        style={MENU_ITEM}
                        onClick={() => {
                          setSettingsOpen(false);
                          archiveAction.clear();
                          setArchiveTarget(selected);
                        }}
                      >
                        归档仓库
                      </button>
                    </>
                  )}
                </div>
              )}
            </div>
          )}
          {selected.archived_at && canRestoreRepository && (
            <button
              type="button"
              className="button button--sm button--primary"
              disabled={restoreAction.busy}
              onClick={() => void submitRestore(selected)}
            >
              恢复仓库
            </button>
          )}
        </div>
      </div>

      {(() => {
        const aliases = selected.aliases ?? [];
        const primary = primaryRemote(selected);
        const mirrors = aliases.slice(1);
        return (
          <>
            <Facts
              rows={[
                [
                  "Git 地址",
                  primary === "" ? (
                    "还没有登记 Git 地址"
                  ) : (
                    <CopyableValue value={primary} label="复制 Git 地址">
                      <span className="mono">{primary}</span>
                    </CopyableValue>
                  ),
                ],
                ...(memoRef(selected) === ""
                  ? []
                  : ([["分支", <span className="mono">{memoRef(selected)}</span>]] as [string, ReactNode][])),
                ...(selected.default_baseline
                  ? ([
                      [
                        "默认基线",
                        <CopyableValue value={selected.default_baseline} label="复制默认基线" />,
                      ],
                    ] as [string, ReactNode][])
                  : []),
              ]}
            />
            {primary !== "" && !selected.archived_at && canDeleteAlias && (
              <button
                type="button"
                className="button button--sm button--quiet"
                aria-label={`移除远程来源 ${primary}`}
                onClick={() => {
                  deleteAliasAction.clear();
                  setAliasRemoval({ repo: selected, alias: aliases[0]! });
                }}
              >
                移除主地址
              </button>
            )}
            {mirrors.length > 0 && (
              <p className="label" style={{ margin: "4px 0 0" }} aria-label="备用镜像">
                备用镜像：
                {mirrors.map((alias) => (
                  <span key={alias.id} style={{ ...ALIAS_ROW, marginRight: 8 }}>
                    <span className="mono">{alias.trusted_remote}</span>
                    {!selected.archived_at && canDeleteAlias && (
                      <button
                        type="button"
                        className="button button--sm button--quiet"
                        aria-label={`移除远程来源 ${alias.trusted_remote}`}
                        onClick={() => {
                          deleteAliasAction.clear();
                          setAliasRemoval({ repo: selected, alias });
                        }}
                      >
                        移除
                      </button>
                    )}
                  </span>
                ))}
              </p>
            )}
          </>
        );
      })()}

      <section className="section" aria-label="已落盘的机器">
        <div className="panel__head">
          <h4 className="section__title">
            已落盘的机器（{bindingsOf(selected.id).length}）
          </h4>
          {!selected.archived_at && canDistributeHere && (
            <button
              type="button"
              className="button button--sm"
              onClick={() => setPlacement({ kind: "machine", repo: selected })}
            >
              <IconPlus size={14} />
              放到另一台机器
            </button>
          )}
        </div>
        {bindings === null ? (
          <p className="label loading-line">正在读取落盘记录……</p>
        ) : bindingsOf(selected.id).length === 0 ? (
          <p className="label">
            还没有落到任何机器上。点「+ 放到另一台机器」，代码就会送到目标机器的目录里。
          </p>
        ) : (
          <div style={CARD_STACK}>{bindingsOf(selected.id).map((binding) => renderBindingCard(selected, binding))}</div>
        )}
        <Alert message={confirmAction.error} />
        <Alert message={syncAction.error} />
        <Alert message={restoreAction.error} />
      </section>

      <details style={TECH_DETAILS}>
        <summary style={TECH_SUMMARY}>技术详情（仓库与绑定内部 ID）</summary>
        <p style={TECH_LINE}>
          <span className="label">仓库</span>
          <EntityChip
            kind="repo"
            id={selected.id}
            name={selected.logical_key}
            onPeek={() => onPeek({ kind: "repo", projectId, repoId: selected.id })}
            copyable
          />
          <span className="label">修订 {selected.revision}</span>
        </p>
        {bindingsOf(selected.id).map((binding) => (
          <p key={binding.id} style={TECH_LINE}>
            <span className="label">{labelOfNode(nodes, binding.node_id)} 绑定 ID</span>
            <CopyableValue value={binding.id} label="复制绑定 ID" />
            <span className="label">修订 {binding.revision}</span>
          </p>
        ))}
      </details>
    </div>
  );

  // 分支当前值：只在本页会话里记住（服务端不存分支）。
  function memoRef(repo: RepositoryView): string {
    return memos[repo.id]?.ref ?? "";
  }

  return (
    <section aria-label="仓库">
      <div className="panel__head">
        <h4 className="section__title">仓库</h4>
        <div style={TOOLBAR}>
          {canToggleArchived && (
            <div style={MENU_WRAP}>
              <button
                type="button"
                className="button button--sm"
                aria-haspopup="menu"
                aria-expanded={moreOpen}
                onClick={() => setMoreOpen((open) => !open)}
              >
                更多 ▾
              </button>
              {moreOpen && (
                <div role="menu" aria-label="更多" style={MENU}>
                  <button
                    type="button"
                    role="menuitem"
                    className="button button--sm button--quiet"
                    style={MENU_ITEM}
                    aria-pressed={showArchived}
                    onClick={() => {
                      setMoreOpen(false);
                      onToggleArchived();
                    }}
                  >
                    {showArchived ? "收起已归档仓库" : "查看已归档仓库"}
                  </button>
                </div>
              )}
            </div>
          )}
          {canCreate && (
            <button
              type="button"
              className="button button--sm button--primary"
              onClick={() => setPlacement({ kind: "add" })}
            >
              <IconPlus size={14} />
              添加仓库
            </button>
          )}
        </div>
      </div>
      <p className="label section__note">
        一份代码仓库可以直接落到多台机器上：贴上 Git 地址、选一台机器，代码落盘后就能直接派活；点选左边仓库，在右边管理它放在哪些机器、哪个目录。
      </p>
      <Alert message={pathAction.error} />
      <Alert message={deleteAliasAction.error} />

      {repositories === null && <p className="label loading-line">正在读取仓库……</p>}
      {repositories !== null && allRepos.length === 0 && (
        <p className="label">这个项目还没有仓库。点「+ 添加仓库」粘贴 Git 地址即可。</p>
      )}
      {repositories !== null && allRepos.length > 0 && (
        <div className="master-detail">
          <div>
            <ul className="rows master-detail__list" aria-label="仓库列表">
              {allRepos.map((repo) => {
                const active = selected !== null && repo.id === selected.id;
                const aliases = repo.aliases ?? [];
                const remote = primaryRemote(repo);
                return (
                  <li
                    className={`row row--selectable${active ? " row--selected" : ""}`}
                    key={repo.id}
                    tabIndex={0}
                    data-selectable-row="true"
                    onClick={(ev) => handleSelectableRowClick(ev, () => setSelectedId(repo.id))}
                    onKeyDown={(ev) => handleSelectableRowKeyDown(ev, () => setSelectedId(repo.id))}
                  >
                    <div>
                      <div className="row__headline">
                        <IconFolder size={14} />
                        <span className="row__title">{repo.logical_key}</span>
                        {repoStatusBadge(repo, bindingsOf(repo.id))}
                      </div>
                      <p className="label mono row__id">
                        {remote === "" ? "未登记 Git 地址" : shortRemote(remote)}
                        {aliases.length > 1 ? ` · 含 ${aliases.length - 1} 个镜像` : ""}
                        {memoRef(repo) === "" ? "" : ` · 分支 ${memoRef(repo)}`}
                      </p>
                    </div>
                  </li>
                );
              })}
            </ul>
          </div>
          <div className="master-detail__detail">
            {detail ?? (
              <div className="empty">
                <strong>从左侧选择一个仓库</strong>
                点选左边仓库，在右边管理它放在哪些机器、哪个目录。
              </div>
            )}
          </div>
        </div>
      )}

      {placement !== null && (
        <PlacementDrawer
          client={client}
          projectId={projectId}
          mode={placement}
          repositories={allRepos}
          nodes={nodes}
          archivedNodes={archivedNodes}
          bindings={bindings}
          memos={memos}
          canPlace={canDistributeHere}
          onClose={() => setPlacement(null)}
          onChanged={onChanged}
          onRemembered={remember}
        />
      )}

      <ModalDialog
        open={aliasTarget !== null}
        title="添加镜像 / 备用地址"
        subtitle={
          aliasTarget
            ? `为仓库 ${aliasTarget.logical_key} 补一条可信远程地址；它只作拉取备选，不占用新的仓库条目。`
            : "补一条可信远程地址；它只作拉取备选，不占用新的仓库条目。"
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
              保存地址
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
          <Field label="可信远程地址" info={REPO_ALIAS_REMOTE_INFO}>
            <TextInput
              aria-label="可信远程地址"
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
        open={renameTarget !== null}
        title="修改仓库名称"
        subtitle="只改显示名称（同一项目内唯一）；保存会带上页面读到的仓库修订。"
        onClose={() => {
          if (renameAction.busy) return;
          setRenameTarget(null);
          renameAction.clear();
        }}
        dirty={
          renameTarget !== null && renameTarget.logicalKey.trim() !== renameTarget.repo.logical_key
        }
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={() => {
                if (renameAction.busy) return;
                setRenameTarget(null);
                renameAction.clear();
              }}
              disabled={renameAction.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitRename()}
              disabled={renameAction.busy || (renameTarget?.logicalKey.trim() ?? "") === ""}
            >
              保存名称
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
          <Field label="仓库名称" info={REPO_NAME_INFO}>
            <TextInput
              aria-label="仓库名称"
              value={renameTarget?.logicalKey ?? ""}
              onChange={(ev) =>
                setRenameTarget((cur) => (cur ? { ...cur, logicalKey: ev.target.value } : cur))
              }
              placeholder="例如：luwu-core"
            />
          </Field>
        </form>
        <Alert message={renameAction.error} />
      </ModalDialog>

      <ConfirmDialog
        open={archiveTarget !== null}
        title="归档仓库"
        description={
          archiveTarget
            ? `归档仓库「${archiveTarget.logical_key}」？归档后它会从列表收起，随时可以从「更多 → 查看已归档仓库」恢复；还没有任何绑定的空仓库会直接收进归档。归档不会删除任何机器上的代码目录。`
            : "归档后仓库会从列表收起，可以从「更多 → 查看已归档仓库」恢复；不会删除任何机器上的代码目录。"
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

      <ConfirmDialog
        open={aliasRemoval !== null}
        danger
        title="移除远程来源"
        description={
          aliasRemoval
            ? `移除仓库「${aliasRemoval.repo.logical_key}」的可信远程地址「${aliasRemoval.alias.trusted_remote}」。移除后它不再显示在 Git 地址一行，并释放同项目内该地址的互斥占用。`
            : "移除后它不再显示在 Git 地址一行，并释放同项目内该地址的互斥占用。"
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

      <ModalDialog
        open={pathTarget !== null}
        title="修改落盘目录"
        subtitle="修改目录后这条记录会回到「待确认」状态并使既有预检过期；不会移动或删除机器上的原目录。"
        onClose={() => {
          if (pathAction.busy) return;
          setPathTarget(null);
          pathAction.clear();
        }}
        dirty={pathTarget !== null && pathTarget.path !== pathTarget.binding.canonical_path}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={() => {
                if (pathAction.busy) return;
                setPathTarget(null);
                pathAction.clear();
              }}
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
            修改目录后这条记录会回到「待确认」状态，既有预检随之过期；机器上的原目录不会被移动或删除。
          </p>
          <Field label="新的落盘目录" info={PLACEMENT_PATH_INFO}>
            <TextInput
              aria-label="新的落盘目录"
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
        open={removeBindingTarget !== null}
        danger
        title="移除落盘记录"
        description={
          removeBindingTarget
            ? `移除「${labelOfNode(nodes, removeBindingTarget.node_id)}」上目录「${removeBindingTarget.canonical_path}」的记录：只移除这条目录记录，不删除机器上的任何文件；没有历史引用时记录直接删除，有历史引用时转为归档、可随时恢复。`
            : "只移除这条目录记录，不删除机器上的任何文件。"
        }
        confirmLabel="确认移除"
        cancelLabel="先不移除"
        busy={removeBindingAction.busy}
        onCancel={() => {
          if (removeBindingAction.busy) return;
          setRemoveBindingTarget(null);
          removeBindingAction.clear();
        }}
        onConfirm={() => void submitRemoveBinding()}
      >
        <Alert message={removeBindingAction.error} />
      </ConfirmDialog>
    </section>
  );
}

// ------------------------------------------------- 添加仓库 / 放到另一台机器 抽屉

type PlacementMode =
  | { kind: "add" }
  | { kind: "machine"; repo: RepositoryView }
  | { kind: "resync"; repo: RepositoryView; binding: BindingView };

/**
 * PlacementDrawer 是「建仓库 + 建绑定 + 分发」的唯一入口：
 *   * add：粘贴 Git 地址自动推导名称、探测默认分支、拼落盘目录、匹配凭据，一次提交三件事一起做完；
 *   * machine：仓库已登记，只选一台还没落过这份代码的机器与目录；
 *   * resync：就地把这台机器上的代码同步到最新（机器与目录锁定）。
 * 分发完成后按观测值自动确认就位；对不上时给出琥珀告警与两个就地动作，不弹 40 位 HEAD 的确认框。
 */
function PlacementDrawer(props: {
  client: LuWuClient;
  projectId: string;
  mode: PlacementMode;
  repositories: RepositoryView[];
  nodes: NodeView[];
  archivedNodes?: NodeView[];
  bindings: BindingView[] | null;
  memos: Record<string, PlacementMemo>;
  /** 分发是否可用（托管路径启用且有分发接口）：不可用时「添加仓库」只登记仓库，不落盘。 */
  canPlace: boolean;
  onClose: () => void;
  onChanged: () => Promise<void>;
  onRemembered: (repoId: string, memo: PlacementMemo) => void;
}): JSX.Element {
  const {
    client,
    projectId,
    mode,
    repositories,
    nodes,
    archivedNodes = [],
    bindings,
    memos,
    canPlace,
    onClose,
    onChanged,
    onRemembered,
  } = props;
  const lockedRepo = mode.kind === "add" ? null : mode.repo;
  const lockedBinding = mode.kind === "resync" ? mode.binding : null;
  const seedMemo = lockedRepo ? memos[lockedRepo.id] ?? null : null;

  const [remote, setRemote] = useState(() => (lockedRepo ? primaryRemote(lockedRepo) : ""));
  const [remoteTouched, setRemoteTouched] = useState(false);
  const [name, setName] = useState(() => (lockedRepo ? lockedRepo.logical_key : ""));
  const [nameTouched, setNameTouched] = useState(false);
  const [credentialRef, setCredentialRef] = useState(() => seedMemo?.credentialRef ?? "");
  const [credTouched, setCredTouched] = useState(false);
  const [credHint, setCredHint] = useState<string | null>(null);
  const [nodeId, setNodeId] = useState(() => {
    if (lockedBinding) return lockedBinding.node_id;
    if (lockedRepo) {
      // 「放到另一台机器」默认挑一台还没落过这份代码的机器；都落过了就退回第一台（并说明原因）。
      const used = new Set(
        (bindings ?? [])
          .filter((item) => !item.archived_at && item.repo_id === lockedRepo.id)
          .map((item) => item.node_id),
      );
      return (nodes.find((item) => !used.has(item.id)) ?? nodes[0])?.id ?? "";
    }
    return nodes[0]?.id ?? "";
  });
  const [nodeTouched, setNodeTouched] = useState(false);
  const [path, setPath] = useState(() => (lockedBinding ? lockedBinding.canonical_path : ""));
  const [pathTouched, setPathTouched] = useState(() => lockedBinding !== null);
  const [branch, setBranch] = useState(() => seedMemo?.ref ?? "");
  const [branchTouched, setBranchTouched] = useState(false);
  const [refs, setRefs] = useState<RemoteRefView[]>([]);
  const [probing, setProbing] = useState(false);
  const [probed, setProbed] = useState(false);
  const [probeError, setProbeError] = useState<string | null>(null);
  const [untrustedHost, setUntrustedHost] = useState<GitHostScanResult | null>(null);
  const [trustBusy, setTrustBusy] = useState(false);
  const [trustError, setTrustError] = useState<string | null>(null);
  const [job, setJob] = useState<ProvisionJobView | null>(null);
  const [jobError, setJobError] = useState<string | null>(null);
  const [managerOpen, setManagerOpen] = useState(false);
  const [credEpoch, setCredEpoch] = useState(0);
  const submit = useAction();
  const jobAction = useAction();
  const confirmAction = useAction();

  const selectedNode = nodes.find((node) => node.id === nodeId) ?? null;
  const nodeEndpoint = selectedNode?.endpoints?.[0]?.connection_ref ?? "";
  const pickerMode = pickerModeForRemote(remote);
  const plaintextHTTP = /^http:\/\/\S/i.test(remote.trim());
  const existing = lockedRepo === null ? findExistingRepository(repositories, remote, name) : null;
  const targetRepoId = lockedRepo ? lockedRepo.id : existing?.repo.id ?? "";
  const occupiedNodeIds = useMemo(() => {
    const set = new Set<string>();
    for (const item of bindings ?? []) {
      if (!item.archived_at && item.repo_id === targetRepoId) set.add(item.node_id);
    }
    return set;
  }, [bindings, targetRepoId]);
  // 同一台机器上同一个仓库只能有一条落盘记录；「把代码同步到最新」那条锁定的是它自己那条记录，不算占用。
  const nodeOccupied =
    nodeId !== "" && occupiedNodeIds.has(nodeId) && nodeId !== lockedBinding?.node_id;
  const pathName = lockedRepo ? lockedRepo.logical_key : name.trim();
  const branchNames = refs.filter((item) => item.kind === "branch").map((item) => item.name);
  const latestOid = refs.find((item) => item.name === branch.trim())?.oid ?? null;
  const canListRefs = hasClientMethod(client, "listDistributionRefs");
  const canOpenCredManager =
    hasClientMethod(client, "listGitKnownHosts") || hasClientMethod(client, "deleteManagedSSHKey");
  const canConfirmHere = hasClientMethod(client, "confirmBinding");
  const lockedRemote = lockedRepo ? primaryRemote(lockedRepo) : "";
  // 已有仓库还没有登记 Git 地址时，抽屉里仍可填一次地址（填完就补成它的主地址）。
  const showRemoteInput = lockedRepo === null || lockedRemote === "";
  const canSubmit =
    !submit.busy &&
    remote.trim() !== "" &&
    (lockedRepo !== null || name.trim() !== "") &&
    (!canPlace ||
      (branch.trim() !== "" && nodeId !== "" && path.trim() !== "" && !nodeOccupied));

  // 落盘目录按「机器允许根目录/仓库名」自动拼：换机器跟随，用户手改后不再覆盖。
  useEffect(() => {
    if (pathTouched) return;
    setPath(autoPlacementPath(selectedNode?.allowed_root, pathName));
  }, [selectedNode, pathName, pathTouched]);

  // 选中的机器已经落过这份代码（例如刚认出是已有仓库）：自动挪到第一台还没落过的机器，用户手选过就不动。
  useEffect(() => {
    if (nodeTouched || lockedBinding !== null) return;
    if (nodeId === "" || !occupiedNodeIds.has(nodeId)) return;
    const free = nodes.find((item) => !occupiedNodeIds.has(item.id));
    if (free) setNodeId(free.id);
  }, [lockedBinding, nodeId, nodeTouched, nodes, occupiedNodeIds]);

  // 名称跟着地址自动推导（用户手改过就不再覆盖）。
  const changeRemote = (next: string) => {
    setRemote(next);
    setRemoteTouched(true);
    setProbed(false);
    setRefs([]);
    setProbeError(null);
    setUntrustedHost(null);
    setTrustError(null);
    if (!nameTouched) setName(deriveRepoName(next));
    if (!branchTouched) setBranch("");
  };

  // 凭据自动匹配：公开 HTTPS 留空；SSH 选默认钥匙（或唯一那把）；手选过就不再覆盖。
  useEffect(() => {
    if (credTouched) return;
    const target = remote.trim();
    if (target === "") {
      setCredHint(null);
      setCredentialRef("");
      return;
    }
    if (/^https?:\/\//i.test(target)) {
      setCredentialRef("");
      setCredHint("公开 HTTPS 仓库：凭据自动留空；私有仓库请在下面选一枚只读令牌。");
      return;
    }
    if (!isSSHRemote(target)) {
      setCredHint(null);
      return;
    }
    if (!hasClientMethod(client, "getManagedCredentials")) {
      setCredHint("SSH 地址：请在下面选一把受管 SSH 钥匙（或填 agent）。");
      return;
    }
    let alive = true;
    void (async () => {
      try {
        const creds = await client.getManagedCredentials();
        if (!alive) return;
        const keys = creds?.enabled === true ? creds.keys ?? [] : [];
        const picked =
          keys.find((key) => key.name === "luwu-default") ?? (keys.length === 1 ? keys[0]! : null);
        if (picked) {
          setCredentialRef(picked.name);
          setCredHint(`已自动匹配钥匙 ${picked.name}（可在下面换一把）。`);
        } else {
          setCredHint("SSH 地址：没有找到能自动匹配的钥匙，请在下面选一把或新建。");
        }
      } catch {
        if (alive) setCredHint("SSH 地址：读取受管凭据失败，请在下面手动选凭据引用。");
      }
    })();
    return () => {
      alive = false;
    };
  }, [client, remote, credTouched]);

  // ---------------------------------------------------- 探测远端默认分支
  const probeKey = useRef("");
  const probeTicket = useRef(0);

  const runProbe = useCallback(
    async (force: boolean) => {
      if (!canListRefs || !canPlace) return;
      const target = remote.trim();
      const cred = credentialRef.trim();
      if (!remoteLooksComplete(target)) return;
      if (isSSHRemote(target) && cred === "") return;
      const key = `${target}|${cred}`;
      if (!force && probeKey.current === key) return;
      probeKey.current = key;
      const ticket = ++probeTicket.current;
      setProbing(true);
      setProbeError(null);
      setTrustError(null);
      setUntrustedHost(null);
      try {
        const result = await client.listDistributionRefs(projectId, {
          remote: target,
          credential_ref: cred,
        });
        if (ticket !== probeTicket.current) return;
        const list = Array.isArray(result?.refs) ? result.refs : [];
        setRefs(list);
        setProbed(true);
        const picked = pickDefaultBranch(list);
        if (picked !== "" && !branchTouched) setBranch(picked);
      } catch (err) {
        if (ticket !== probeTicket.current) return;
        if (errorCodeOf(err) === "GIT_HOST_UNTRUSTED" && hasClientMethod(client, "scanGitKnownHost")) {
          try {
            const scanned = await client.scanGitKnownHost({ remote: target });
            if (ticket !== probeTicket.current) return;
            setUntrustedHost(scanned);
          } catch (scanErr) {
            if (ticket !== probeTicket.current) return;
            setProbeError(describeError(scanErr));
          }
        } else {
          setProbeError(`${describeError(err)} 可以核对地址与凭据后重试，或在下面直接手填分支名。`);
        }
      } finally {
        if (ticket === probeTicket.current) setProbing(false);
      }
    },
    [branchTouched, canListRefs, canPlace, client, credentialRef, projectId, remote],
  );

  useEffect(() => {
    if (!canListRefs || !canPlace) return;
    void runProbe(false);
  }, [canListRefs, canPlace, runProbe]);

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
    probeKey.current = "";
    await runProbe(true);
  };

  // ---------------------------------------------------- 分发作业与自动就位
  useProvisionJobPoll(
    client,
    job,
    (next) => setJob(next),
    (message) => setJobError(message),
  );
  const refreshedFor = useRef("");
  useEffect(() => {
    if (!job) return;
    if (isProvisionJobActive(job.state)) return;
    const key = `${job.id}:${job.state}`;
    if (refreshedFor.current === key) return;
    refreshedFor.current = key;
    void onChanged();
  }, [job, onChanged]);

  const settlement = useDistributionSettlement({
    client,
    job,
    bindings,
    latestOid,
    branch: branch.trim(),
    onChanged,
  });

  const submitDistribution = async () => {
    if (!canSubmit) return;
    const targetPath = path.trim();
    const targetRemote = remote.trim();
    const targetRef = branch.trim();
    const cred = credentialRef.trim();
    const oid = refs.find((item) => item.name === targetRef)?.oid ?? null;
    const ok = await submit.run(async () => {
      let repo = lockedRepo;
      if (repo === null) {
        const match = findExistingRepository(repositories, targetRemote, name.trim());
        if (match?.via === "remote") {
          repo = match.repo;
        } else if (match?.via === "name") {
          // 同名仓库：这个地址登记成它的备用镜像，再给这台机器加副本。
          repo = match.repo;
          const known = (repo.aliases ?? []).some((alias) => alias.trusted_remote === targetRemote);
          if (!known && hasClientMethod(client, "createRepositoryAlias")) {
            await client.createRepositoryAlias(projectId, repo.id, targetRemote);
          }
        } else {
          repo = await client.createRepository(projectId, name.trim(), "", targetRemote);
        }
      } else {
        // 已有仓库本来没有登记 Git 地址：这次填的地址顺手补成它的主地址。
        const known = (repo.aliases ?? []).some((alias) => alias.trusted_remote === targetRemote);
        if (!known && hasClientMethod(client, "createRepositoryAlias")) {
          await client.createRepositoryAlias(projectId, repo.id, targetRemote);
        }
      }
      if (!canPlace) {
        // 托管分发未启用：只登记仓库与 Git 地址，不把代码落到机器上。
        await onChanged();
        return;
      }
      const created = await client.distributeRepository(projectId, {
        node_id: nodeId,
        repo_id: repo.id,
        path: targetPath,
        remote: targetRemote,
        ref: targetRef,
        credential_ref: cred,
      });
      setJob(created);
      setJobError(null);
      onRemembered(repo.id, { ref: targetRef, credentialRef: cred, latestOid: oid });
      await onChanged();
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

  const confirmFromResult = async () => {
    const binding = settlement.binding;
    if (!binding || confirmAction.busy) return;
    const head = binding.observed_head ?? job?.head ?? "";
    if (!head) return;
    const dirty = binding.observed_dirty === true || (binding.observed_dirty === null && job?.dirty === true);
    await confirmAction.run(async () => {
      await client.confirmBinding(binding.id, head, dirty, binding.revision);
      await onChanged();
    });
  };

  const canCancelJob = hasClientMethod(client, "cancelProvisionJob");
  const canRetryJob = hasClientMethod(client, "retryProvisionJob");
  const succeeded = job !== null && isProvisionJobSucceeded(job.state);

  const title =
    mode.kind === "add"
      ? canPlace
        ? "添加仓库并放到机器上"
        : "添加仓库"
      : mode.kind === "machine"
        ? `把仓库放到另一台机器：${mode.repo.logical_key}`
        : `把代码同步到最新：${mode.repo.logical_key}`;
  const subtitle =
    mode.kind === "add"
      ? canPlace
        ? "粘贴 Git 地址，名称、分支与落盘目录都会自动填好；保存时一次完成建仓库、建绑定与分发。"
        : "托管分发未启用：保存只登记仓库与它的 Git 地址，不会把代码落到机器上。"
      : mode.kind === "machine"
        ? "仓库已经登记好了，这次只选一台还没落过这份代码的机器和目录。"
        : "用同一个仓库与目录重新分发一次，把机器上的代码对齐到分支最新。";
  const submitLabel =
    mode.kind === "add"
      ? canPlace
        ? "添加并放到机器上"
        : "登记仓库"
      : mode.kind === "machine"
        ? "放到这台机器"
        : "重新分发";

  // 脏表单只看用户动过的字段：自动推导 / 自动匹配填好的值不算未保存改动，Esc 可以直接关。
  const dirty =
    remoteTouched || nameTouched || branchTouched || pathTouched || credTouched || nodeTouched;

  return (
    <>
      <Drawer
        open
        width="lg"
        title={title}
        subtitle={subtitle}
        onClose={() => {
          if (submit.busy || jobAction.busy) return;
          onClose();
        }}
        dirty={dirty}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={onClose}
              disabled={submit.busy}
            >
              关闭
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitDistribution()}
              disabled={!canSubmit}
            >
              {submitLabel}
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
          <section className="section" aria-label="代码在哪">
            <h4 className="section__title">1. 代码在哪</h4>
            {showRemoteInput ? (
              <>
                <Field
                  label="Git 地址"
                  hint={
                    lockedRepo === null
                      ? undefined
                      : "这个仓库还没有登记 Git 地址：填一次，之后它也会成为这个仓库的主地址。"
                  }
                  info={GIT_ADDRESS_INFO}
                >
                  <TextInput
                    aria-label="Git 地址"
                    mono
                    placeholder="例如：git@github.com:org/luwu.git 或 https://…"
                    value={remote}
                    disabled={submit.busy}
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
                {lockedRepo === null ? (
                  <>
                    <Field
                      label="仓库名称"
                      hint="按 Git 地址自动推导（取地址末段并去 .git），可以改"
                      info={REPO_NAME_INFO}
                    >
                      <TextInput
                        aria-label="仓库名称"
                        placeholder="例如：luwu-core"
                        value={name}
                        disabled={submit.busy}
                        onChange={(ev) => {
                          setNameTouched(true);
                          setName(ev.target.value);
                        }}
                      />
                    </Field>
                    {existing !== null && (
                      <p role="note" aria-label="已有仓库提示" className="label" style={{ margin: 0 }}>
                        {existing.via === "remote"
                          ? `这个地址已经登记过：就是仓库「${existing.repo.logical_key}」。这次不会重复建仓库，直接给所选机器加一份落盘副本。`
                          : `已有同名仓库「${existing.repo.logical_key}」：这个地址会登记成它的备用镜像，再给所选机器加一份落盘副本。`}
                      </p>
                    )}
                  </>
                ) : (
                  <Facts rows={[["仓库名称", <span className="mono">{lockedRepo.logical_key}</span>]]} />
                )}
              </>
            ) : (
              <Facts
                rows={[
                  ["Git 地址", <CopyableValue value={remote} label="复制 Git 地址" />],
                  ...(lockedRepo === null
                    ? []
                    : ([["仓库名称", <span className="mono">{lockedRepo.logical_key}</span>]] as [
                        string,
                        ReactNode,
                      ][])),
                ]}
              />
            )}
            {canPlace && (
              <Field
                label="分支"
                hint={
                  probing
                    ? "正在探测远端默认分支……"
                    : probed && branchNames.length > 0
                      ? `已探测到 ${branchNames.length} 个分支，默认选中 ${branch}，可以在下拉里改`
                      : "自动探测远端默认分支；探测不到时可以直接手填分支名"
                }
                info={BRANCH_INFO}
              >
                {branchNames.length > 0 ? (
                  <Select
                    aria-label="分支"
                    value={branch}
                    disabled={submit.busy}
                    onChange={(ev) => {
                      setBranchTouched(true);
                      setBranch(ev.target.value);
                    }}
                  >
                    {branch === "" && <option value="">选择分支</option>}
                    {branch !== "" && !branchNames.includes(branch) && (
                      <option value={branch}>{branch}</option>
                    )}
                    {branchNames.map((item) => (
                      <option key={item} value={item}>
                        {item}
                      </option>
                    ))}
                  </Select>
                ) : (
                  <TextInput
                    aria-label="分支"
                    mono
                    placeholder="例如：main"
                    value={branch}
                    disabled={submit.busy}
                    onChange={(ev) => {
                      setBranchTouched(true);
                      setBranch(ev.target.value);
                    }}
                  />
                )}
              </Field>
            )}
            {probeError && (
              <div role="alert" className="alert" aria-label="探测分支失败">
                {probeError}
              </div>
            )}
            {canPlace && untrustedHost && (
              <section className="section" aria-label="信任 Git 主机公钥">
                <h4 className="section__title">核对并信任 Git 主机公钥</h4>
                <p className="label section__note">
                  这个 Git 主机还没有被信任。先用带外渠道逐字核对下面的主机、指纹与公钥，确认无误后再信任；信任后它会被写入中央服务的
                  known_hosts，并自动继续探测默认分支。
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
                    disabled={trustBusy || probing}
                  >
                    {trustBusy ? "正在信任…" : "信任主机并继续探测"}
                  </button>
                </div>
                <Alert message={trustError} />
              </section>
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
              info={CREDENTIAL_INFO}
              value={credentialRef}
              onChange={(next) => {
                setCredTouched(true);
                setCredentialRef(next);
              }}
              disabled={submit.busy}
            />
            {credHint !== null && (
              <p className="label" style={{ margin: 0 }} aria-label="凭据匹配提示">
                {credHint}
              </p>
            )}
            {canPlace && canListRefs && (
              <div style={DIST_ACTIONS}>
                <button
                  type="button"
                  className="button button--sm"
                  onClick={() => {
                    probeKey.current = "";
                    void runProbe(true);
                  }}
                  disabled={remote.trim() === "" || probing || submit.busy}
                >
                  {probing ? "正在探测…" : "重新探测默认分支"}
                </button>
                {probing && <span className="label">正在用当前凭据连接远端，列出分支……</span>}
              </div>
            )}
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
          </section>

          {canPlace && (
            <section className="section" aria-label="先放到哪台机器">
              <h4 className="section__title">2. 先放到哪台机器</h4>
              <Field label="目标机器" info={TARGET_MACHINE_INFO}>
                <Select
                  aria-label="目标机器"
                  value={nodeId}
                  disabled={submit.busy || lockedBinding !== null}
                  onChange={(ev) => {
                    setNodeTouched(true);
                    setNodeId(ev.target.value);
                  }}
                >
                  <option value="">选择机器</option>
                  {nodes.map((node) => {
                    const used = occupiedNodeIds.has(node.id) && node.id !== lockedBinding?.node_id;
                    return (
                      <option key={node.id} value={node.id} disabled={used}>
                        {node.display_name}
                        {used ? "（已有这份代码）" : ""}
                      </option>
                    );
                  })}
                </Select>
              </Field>
              {nodes.length === 0 && (
                <p className="label" style={{ margin: 0 }}>
                  还没有可选的机器：先在节点页登记或托管接入一台节点。
                </p>
              )}
              {nodeOccupied && (
                <p role="note" className="label" style={{ margin: 0 }}>
                  这台机器上已经有这个仓库的副本了：换一台机器，或在右边把那条落盘记录移除后再来。
                </p>
              )}
              {selectedNode && (
                <Facts
                  rows={[
                    ["节点 ID", <CopyableValue value={selectedNode.id} label="复制分发的节点 ID" />],
                    [
                      "允许的根目录",
                      <CopyableValue value={selectedNode.allowed_root} label="复制节点的允许根目录" />,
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
                label="落盘目录"
                hint="按「机器的允许根目录/仓库名」自动拼好；改过之后换机器不再覆盖。须在允许根目录内，同一机器的目录全平台唯一"
                info={PLACEMENT_PATH_INFO}
              >
                <TextInput
                  aria-label="落盘目录"
                  mono
                  placeholder="例如：/srv/luwu/core"
                  value={path}
                  disabled={submit.busy}
                  onChange={(ev) => {
                    setPathTouched(true);
                    setPath(ev.target.value);
                  }}
                />
              </Field>
              <p className="label" style={{ margin: 0 }}>
                保存时会自动登记仓库，并把代码放到这台机器的这个目录里。代码由中央服务拉取后安全推送到目标机器，节点本身无需配置任何 Git 密钥。
              </p>
            </section>
          )}

          <p className="label" style={{ margin: 0 }}>
            提交时只发送这几项：机器 ID、仓库 ID、路径、Git 地址、分支与凭据引用。凭据正文不会经过这个界面。
          </p>
        </form>
        <Alert message={submit.error} />

        {job && (
          <section className="section" aria-label="分发任务">
            <h4 className="section__title">分发任务</h4>
            <ProvisionJobPanel
              job={job}
              label="分发步骤日志"
              archived={archivedNodes.some((item) => item.id === job.node_id)}
              busy={jobAction.busy}
              cancelLabel="取消分发"
              retryLabel="重试分发"
              onCancel={
                canCancelJob ? () => void runJobAction(() => client.cancelProvisionJob(job.id)) : undefined
              }
              onRetry={
                canRetryJob ? () => void runJobAction(() => client.retryProvisionJob(job.id)) : undefined
              }
              onCheck={() => void recheckJob()}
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
              下面是节点在分发后自己报回来的观测，以及刚才探测到的分支最新提交。两者一致且工作区干净时自动确认就位；对不上时请你核对一眼。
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
                  `${branch.trim() === "" ? "分支" : branch.trim()} 最新提交`,
                  latestOid ? (
                    <CopyableValue value={latestOid} label="复制分支最新提交" />
                  ) : (
                    "还没有探测到"
                  ),
                ],
              ]}
            />
            {!settlement.binding && settlement.kind === "waiting" && (
              <div style={DIST_ACTIONS}>
                <button
                  type="button"
                  className="button button--sm"
                  onClick={() => void onChanged()}
                >
                  重新读取落盘记录
                </button>
              </div>
            )}
            <SettlementNote
              kind={settlement.kind}
              reason={settlement.reason}
              branch={branch.trim()}
              onConfirm={
                canConfirmHere && settlement.binding && (settlement.binding.observed_head || job.head)
                  ? () => void confirmFromResult()
                  : undefined
              }
              confirmDisabled={confirmAction.busy}
              onSync={
                submit.busy || settlement.kind !== "manual"
                  ? undefined
                  : () => void submitDistribution()
              }
              syncDisabled={submit.busy}
            />
            <Alert message={confirmAction.error} />
            <Alert message={settlement.error} />
          </section>
        )}
      </Drawer>

      <CredentialsManagerDrawer
        client={client}
        open={managerOpen}
        onClose={() => setManagerOpen(false)}
        onChanged={() => setCredEpoch((value) => value + 1)}
      />
    </>
  );
}

