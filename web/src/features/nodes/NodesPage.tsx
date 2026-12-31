// 节点页（#103 节点页大减法）：节点是 workspace 级全局机器，接入一次所有项目共享。
//
// 首屏只留「机器状态 + Agent 工具」：
//   * 列表行：名称 + 状态胶囊（可以干活 / 待确认 / 接入失败）+ 工具标签 + 机器地址，整行可点；
//   * 右侧详情：4 项人话事实（机器地址 / 工作目录 / 操作系统 / 身份确认）与直接平铺的 Agent
//     工具卡片，UUID / 修订 / 快照收进底部默认折叠的「技术详情」；
//   * 托管接入与受管软件包缓存收进右上角「运维工具 ▾」菜单，不再糊在首屏；
//   * 唯一主按钮是「+ 接入机器」（托管路径），手工登记降级进菜单。
//
// 任务记录不做常驻入口：运行中在「+ 接入机器」抽屉里看进度；失败就地长在节点详情的红色
// 告警里（失败原因 + 展开失败日志 + 重试接入），成功不留界面痕迹。
//
// 检查只有「一键检查并修复」（固定 mode=probe）：节点自己观测是唯一能确认身份与工具可用性
// 的来源；客户端自报永远不可能解除阻断，因此界面不再提供自报表单。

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
  CapabilityView,
  LuWuClient,
  ManagedNodeProfileView,
  ManagedNodeScanResult,
  ManagedNodesView,
  ManagedPackageFetchResult,
  ManagedPackageView,
  NodeCheckResult,
  NodeEndpointView,
  NodeView,
  ProvisionJobView,
  ToolObservationView,
} from "../../api/client";
import { CredentialPicker } from "../credentials/CredentialPicker";
import { CredentialsManagerDrawer } from "../credentials/CredentialsManagerDrawer";
import {
  Alert,
  CheckField,
  ConfirmDialog,
  CopyButton,
  Drawer,
  Facts,
  Field,
  InfoTip,
  ModalDialog,
  Select,
  TextInput,
  describeError,
  formatTime,
  handleSelectableRowClick,
  handleSelectableRowKeyDown,
  useAction,
  type InfoContent,
} from "../ui/controls";
import {
  JOB_POLL_MS,
  ProvisionJobPanel,
  hasClientMethod,
  isProvisionJobActive,
  isProvisionJobFailed,
  isProvisionJobSucceeded,
  useProvisionJobPoll,
} from "../ui/provision";
import {
  IconAlertTriangle,
  IconCheck,
  IconPlus,
  IconRefresh,
  IconServer,
  IconShieldWarning,
} from "../ui/icons";

export type NodesPageProps = {
  client: LuWuClient;
  /** 从外部定位节点（路由 ?node=…）：加载后自动选中并高亮这台机器。 */
  initialNodeId?: string;
  /** 选中节点变化时通知外壳（把当前节点写进地址栏，便于分享与回跳）。 */
  onNodeFocus?: (nodeId: string) => void;
};

const OS_OPTIONS: { value: string; label: string }[] = [
  { value: "linux", label: "Linux" },
  { value: "darwin", label: "macOS" },
  { value: "windows", label: "Windows" },
  { value: "unknown", label: "未知" },
];

// 表单字段的填写说明：手工登记与托管接入共用同一份约束。
const DISPLAY_NAME_INFO: InfoContent = {
  summary: "给人看的机器名称，只用于界面显示，不参与机器身份识别。",
  examples: [
    { label: "Mac mini", value: "mac-mini" },
    { label: "Ubuntu 构建机", value: "ubuntu-build" },
  ],
};

const ALLOWED_ROOT_INFO: InfoContent = {
  summary: "这台机器上允许放 Agent 代码的绝对路径（工作目录）；不能包含 . 或 .. 路径段。",
  constraints: ["必须是绝对路径", "不能包含 . 或 .. 路径段"],
  examples: [
    { label: "Linux", value: "/srv/luwu" },
    { label: "macOS", value: "/Users/you/work" },
    { label: "Windows", value: "D:/luwu" },
  ],
};

const NODE_OS_INFO: InfoContent = {
  summary: "机器上报与工作树路径规则参考的系统类型，只接受 Linux / macOS / Windows / 未知。",
  constraints: ["只接受 Linux、macOS、Windows、未知四种取值"],
};

const CONNECTION_REF_INFO: InfoContent = {
  summary:
    "这台机器的地址（例如 SSH 地址 ssh://user@host:22），同一地址不能共享给两台机器。手工登记时要与服务端 --runtime-config 里 connections 的键一致。",
  constraints: ["不能为空，不超过 200 字符", "不能含空白或控制字符", "同一地址不能共享给两台机器"],
  examples: [
    { label: "SSH 地址", value: "ssh://user@host:22" },
    { label: "本机地址", value: "local-1" },
  ],
};

// 托管接入（#60）：字段说明同样以「只发引用、不读密钥、不自动信任」为准。
const MANAGED_HOST_INFO: InfoContent = {
  summary: "要接入的机器的 SSH 地址，只写主机名或 IP；也可以直接粘贴 user@host:port 连接串，界面会自动拆成主机、端口与用户。",
  constraints: ["主机名或 IP，不含空白或控制字符"],
  examples: [
    { label: "局域网 IP", value: "10.0.0.2" },
    { label: "主机名", value: "mac-mini.local" },
  ],
};

const MANAGED_PORT_INFO: InfoContent = {
  summary: "SSH 端口，默认 22。",
  constraints: ["1 到 65535 之间的整数"],
  examples: [{ value: "22" }],
};

const MANAGED_USER_INFO: InfoContent = {
  summary: "用哪个 SSH 用户登录这台机器；装配运行环境就用这个用户的身份。",
  examples: [
    { label: "Ubuntu", value: "ubuntu" },
    { label: "macOS", value: "you" },
  ],
};

const MANAGED_CREDENTIAL_INFO: InfoContent = {
  summary:
    "凭据引用指向服务端已配置好的外部密钥或 SSH agent：填 agent，或填托管目录 keys/ 下的密钥文件名。界面只把这段引用原样发给中央服务，不读取、不保存、也不发送任何私钥内容。",
  constraints: ["只填引用名，绝不粘贴私钥正文", "写法以中央服务实际配置的引用名为准"],
  examples: [
    { label: "SSH agent", value: "agent" },
    { label: "外部密钥引用", value: "deploy_key" },
  ],
};

const MANAGED_HOST_KEY_INFO: InfoContent = {
  summary: "首次扫描得到的主机公钥。必须带外核对指纹后才能继续：界面不会替你信任这个公钥。",
  constraints: ["用本机终端的 ssh-keyscan 或向主机所有者索取指纹后逐字比对"],
  examples: [{ label: "指纹写法", value: "SHA256:xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx" }],
};

const MANAGED_VERIFY_INFO: InfoContent = {
  summary:
    "只有勾选才允许接入。勾选表示你已经用带外渠道独立核对过指纹，而不是因为界面把它显示出来了。",
};

// 受管软件包在线拉取（#97）：只发 HTTPS 地址与期望摘要，下载与摘要核对由中央服务完成。
const PACKAGE_FETCH_VERSION_INFO: InfoContent = {
  summary: "这个包的版本号，会写进受管目录的 .version 旁车文件；装配时按它核对，不猜版本。",
  examples: [{ value: "0.1.23" }],
};

const PACKAGE_FETCH_URL_INFO: InfoContent = {
  summary: "中央服务从哪个 HTTPS 地址下载这个包。只允许 https://，地址里不能带账号口令；重定向降级到 http 也会被拒绝。",
  constraints: ["必须以 https:// 开头", "不能含账号信息（user:pass@）"],
  examples: [{ label: "示例", value: "https://downloads.example.org/luwu/hc-0.1.23-linux-amd64" }],
};

const PACKAGE_FETCH_SHA_INFO: InfoContent = {
  summary: "期望的 SHA-256 摘要（64 位十六进制）。服务端下载后逐字节核对，对不上就丢弃，不会写进受管目录，也不会覆盖已有文件。",
  constraints: ["64 位十六进制字符"],
};

// 版式只用既有设计系统的类，个别排布（工具栏、下拉菜单、工具卡片）就近内联，不改 styles.css。
const TOOLBAR: CSSProperties = { display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" };
const FORM_STACK: CSSProperties = { display: "flex", flexDirection: "column", gap: 12 };
const CHECK_GRID: CSSProperties = {
  display: "grid",
  gridTemplateColumns: "repeat(auto-fit, minmax(190px, 1fr))",
  gap: "10px 12px",
};
const PENDING_BOX: CSSProperties = {
  gridColumn: "1 / -1",
  display: "flex",
  gap: 8,
  alignItems: "flex-start",
  padding: "8px 10px",
  border: "1px solid var(--fact-pending)",
  borderRadius: 4,
  background: "var(--fact-pending-soft)",
  color: "var(--text-primary)",
  fontSize: 12.5,
};
const NOTICE_BOX: CSSProperties = {
  padding: "10px 12px",
  border: "1px solid var(--fact-pending)",
  borderRadius: 4,
  background: "var(--fact-pending-soft)",
  color: "var(--text-primary)",
  fontSize: 12.5,
  marginBottom: 12,
};
const NOTICE_TITLE: CSSProperties = {
  margin: "0 0 4px",
  fontSize: 13,
  fontWeight: 650,
};
const LOG_BOX: CSSProperties = {
  margin: "10px 0 0",
  padding: "10px 12px",
  borderRadius: 6,
  background: "#14171a",
  color: "#e6edf3",
  fontFamily: "var(--mono)",
  fontSize: 11,
  whiteSpace: "pre-wrap",
  lineHeight: 1.6,
};
const MENU: CSSProperties = {
  position: "absolute",
  right: 0,
  top: "calc(100% + 4px)",
  zIndex: 30,
  minWidth: 260,
  display: "flex",
  flexDirection: "column",
  gap: 2,
  padding: 6,
  border: "1px solid var(--border-subtle)",
  borderRadius: 6,
  background: "var(--surface-card)",
  boxShadow: "0 6px 20px rgba(0, 0, 0, 0.12)",
};
const MENU_ITEM: CSSProperties = {
  textAlign: "left",
  justifyContent: "flex-start",
  width: "100%",
};
const TOOL_TAGS: CSSProperties = { display: "flex", gap: 6, flexWrap: "wrap", marginTop: 6 };
const TOOL_TAG: CSSProperties = { fontSize: 11 };
const TOOLS_GRID: CSSProperties = {
  display: "grid",
  gridTemplateColumns: "repeat(auto-fill, minmax(180px, 1fr))",
  gap: 10,
};
const TOOL_CARD: CSSProperties = {
  padding: "10px 12px",
  border: "1px solid var(--border-subtle)",
  borderRadius: 6,
  background: "var(--surface-card)",
};
const INLINE_ACTIONS: CSSProperties = { display: "flex", gap: 8, flexWrap: "wrap", marginTop: 10 };
const STEP_LIST: CSSProperties = { marginBottom: 14 };

const DEFAULT_WORK_DIR = "/srv/luwu";

/** CopyableValue 把一段等宽文本与它的一键复制按钮并排放在一起；文本原样保留。 */
function CopyableValue(props: { value: string; label: string; children?: ReactNode }): JSX.Element {
  return (
    <span style={{ display: "inline-flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
      <span className="mono">{props.children ?? props.value}</span>
      <CopyButton value={props.value} label={props.label} />
    </span>
  );
}

type NodeForm = { displayName: string; allowedRoot: string; os: string; connectionRef: string };

function emptyNodeForm(os = "linux"): NodeForm {
  return { displayName: "", allowedRoot: "", os, connectionRef: "" };
}

/**
 * useDirtySnapshot 记录组件挂载时的表单快照：当前快照与它不一致即 dirty（#72 P1-04）。
 * 流程抽屉按需挂载（open 才渲染），卸载即复位，初始快照就是打开时的初始值。
 */
function useDirtySnapshot(snapshot: unknown): boolean {
  const initial = useRef<string | null>(null);
  const serialized = JSON.stringify(snapshot);
  if (initial.current === null) initial.current = serialized;
  return serialized !== initial.current;
}

/** 打开接入抽屉时带的初值：从节点详情的「重新装配」或「更换凭据」进来。 */
type ManagedOpenTarget = {
  nodeId?: string;
  host?: string;
  port?: number;
  user?: string;
  credentialRef?: string;
};

/** 服务端没给出软件包清单时按这三项呈现；最终以服务端返回为准。 */
const MANAGED_PACKAGES_FALLBACK = ["hc", "git", "codex"];

const PACKAGE_LABELS: Record<string, string> = {
  hc: "hc（主机控制器）",
  git: "git（版本控制）",
  codex: "codex（编码程序）",
};

function packageLabel(name: string): string {
  return PACKAGE_LABELS[name] ?? name;
}

// ------------------------------------------------------- 机器状态说人话

type MachineState = "ready" | "failed" | "pending";

const MACHINE_PILL: Record<MachineState, { label: string; className: string }> = {
  ready: { label: "可以干活", className: "badge badge--ok" },
  failed: { label: "接入失败", className: "badge badge--danger" },
  pending: { label: "待确认", className: "badge badge--warning" },
};

/** latestJobFor 只按服务端给出的 created_at 取这台机器最近的一次装配任务。 */
function latestJobFor(jobs: ProvisionJobView[], nodeId: string): ProvisionJobView | null {
  const own = jobs.filter((job) => job.node_id === nodeId);
  if (own.length === 0) return null;
  return [...own].sort((a, b) => (b.created_at ?? 0) - (a.created_at ?? 0))[0] ?? null;
}

/** machineStateOf 只按服务端字段判定：接入失败 > 已确认 > 待确认。 */
function machineStateOf(node: NodeView, job: ProvisionJobView | null): MachineState {
  if (job && isProvisionJobFailed(job.state)) return "failed";
  if (node.identity_state === "confirmed") return "ready";
  return "pending";
}

function MachinePill(props: { state: MachineState }): JSX.Element {
  const view = MACHINE_PILL[props.state];
  return (
    <span className={view.className} data-machine-state={props.state}>
      {view.label}
    </span>
  );
}

/** addressOf 是这台机器的机器地址（第一个连接地址）；对外只用「机器地址」一个词。 */
function addressOf(node: NodeView): string {
  return node.endpoints[0]?.connection_ref ?? "还没有机器地址";
}

/** latestTrustedCapability 取最近一次可信观测（只有节点自己上报的观测才算数）。 */
function latestTrustedCapability(caps: CapabilityView[] | null | undefined): CapabilityView | null {
  if (!caps || caps.length === 0) return null;
  const trusted = caps.filter((cap) => cap.trusted);
  if (trusted.length === 0) return null;
  return [...trusted].sort((a, b) => (b.recorded_at ?? 0) - (a.recorded_at ?? 0))[0] ?? null;
}

/** orderedTools 把已确认可用的工具排在前面，行内与详情卡片都按这个顺序。 */
function orderedTools(cap: CapabilityView | null): ToolObservationView[] {
  if (!cap) return [];
  return [...(cap.tools ?? [])].sort((a, b) => Number(b.available) - Number(a.available));
}

/** unconfirmedReason 把「为什么还没确认」写成人话，只用服务端给出的观测内容。 */
function unconfirmedReason(cap: CapabilityView | null): string {
  if (!cap) {
    return "这台机器还没有完成过观测检查。点下面的按钮，让机器自己报告身份和已装的 Agent 工具。";
  }
  const notes = [...(cap.missing ?? []), ...(cap.degradations ?? [])];
  if (notes.some((item) => /holder/i.test(item))) {
    return "这台机器上的后台会话（holder）未运行，暂时无法完成身份核对。点「一键检查并修复」重新检查。";
  }
  if (notes.length > 0) return `上次检查没通过：${notes.join("、")}。`;
  if (cap.decision && cap.decision !== "available" && cap.decision !== "ok") {
    return `上次检查的结论是「${cap.decision}」，身份还没确认。`;
  }
  return "这台机器还没有通过身份确认。点下面的按钮重新检查一次。";
}

/** failSummary 是失败告警的摘要：优先用服务端给的错误，其次失败步骤的明细。 */
function failSummary(job: ProvisionJobView): string {
  const error = (job.error ?? "").trim();
  if (error !== "") return error;
  const failedStep = (job.steps ?? []).find(
    (step) =>
      step.state === "failed" || step.state === "error" || step.state === "blocked" || step.state === "denied",
  );
  const detail = (failedStep?.detail ?? "").trim();
  if (detail !== "") return detail;
  if (failedStep?.name) return `「${failedStep.name}」这一步没成功。`;
  return "装配任务没有成功，原因以服务端记录为准。";
}

/** jobLogText 把服务端的步骤日志原样拼成一段可展开的失败日志。 */
function jobLogText(job: ProvisionJobView): string {
  const lines: string[] = [];
  for (const step of job.steps ?? []) {
    const detail = (step.detail ?? "").trim();
    lines.push(`[${step.name || "步骤"}] ${step.state}${detail !== "" ? ` · ${detail}` : ""}`);
  }
  const error = (job.error ?? "").trim();
  if (error !== "") lines.push(`错误：${error}`);
  return lines.length > 0 ? lines.join("\n") : "服务端没有给出日志明细。";
}

/** defaultDisplayName 从主机名 / IP 拼一个默认显示名（IP 取最后一段，主机名取第一段）。 */
function defaultDisplayName(host: string): string {
  const clean = host.trim();
  if (clean === "") return "";
  if (/^\d{1,3}(\.\d{1,3}){3}$/.test(clean)) {
    const last = clean.split(".").pop() ?? "";
    return `node-${last}`;
  }
  return clean.split(".")[0] || clean;
}

export function NodesPage(props: NodesPageProps): JSX.Element {
  const { client, initialNodeId, onNodeFocus } = props;
  const [nodes, setNodes] = useState<NodeView[] | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [selectedId, setSelectedId] = useState<string | null>(initialNodeId ?? null);
  const [filter, setFilter] = useState("");
  const [registering, setRegistering] = useState(false);
  const [form, setForm] = useState<NodeForm>(() => emptyNodeForm());
  // 登记节点抽屉打开时的初始快照：dirty = 任一字段偏离它（#72 P1-04）。
  const [registerBaseline, setRegisterBaseline] = useState<NodeForm>(() => emptyNodeForm());
  const create = useAction();
  // 托管接入是显式启用的第二路径：读不到状态、服务端没启用，就整块不出现，
  // 手工登记的旧流程一行都不变。
  const [managed, setManaged] = useState<ManagedNodesView | null>(null);
  const [managedOpen, setManagedOpen] = useState<ManagedOpenTarget | null>(null);
  // 已归档节点默认收起：默认路径只调 listNodes() 不带参，与既有列表契约一致（#83）。
  const [showArchived, setShowArchived] = useState(false);
  const [managerOpen, setManagerOpen] = useState(false);
  // 「运维工具 ▾」菜单与其中的受管软件包缓存面板。
  const [menuOpen, setMenuOpen] = useState(false);
  const [packagesOpen, setPackagesOpen] = useState(false);
  // 恢复只读模式：服务端 health 明确给出 read_only=true 时，受管包在线拉取不可用（#97）。
  const [readOnly, setReadOnly] = useState(false);
  // 每台机器最近一次可信观测（列表行的工具标签用）；按节点 id 索引。
  const [capsByNode, setCapsByNode] = useState<Record<string, CapabilityView[]>>({});
  const capsTicket = useRef(0);

  useEffect(() => {
    if (!hasClientMethod(client, "health")) return;
    let stop = false;
    void Promise.resolve()
      .then(() => client.health())
      .then((info) => {
        if (!stop) setReadOnly(info?.read_only === true);
      })
      .catch(() => {
        // 读不到健康报告时不假装只读，也不假装可写：保持默认，由写请求的服务端回答兜底。
      });
    return () => {
      stop = true;
    };
  }, [client]);

  const loadCapsFor = useCallback(
    async (list: NodeView[]) => {
      if (!hasClientMethod(client, "listNodeCapabilities")) return;
      const ticket = ++capsTicket.current;
      const entries = await Promise.all(
        list.map(async (item) => {
          try {
            const caps = await client.listNodeCapabilities(item.id);
            return [item.id, Array.isArray(caps) ? caps : []] as const;
          } catch {
            return [item.id, [] as CapabilityView[]] as const;
          }
        }),
      );
      if (ticket !== capsTicket.current) return;
      setCapsByNode((prev) => {
        const next = { ...prev };
        for (const [id, caps] of entries) next[id] = caps;
        return next;
      });
    },
    [client],
  );

  const refresh = useCallback(async () => {
    try {
      const list = showArchived ? await client.listNodes(true) : await client.listNodes();
      setNodes(list);
      setLoadError(null);
      void loadCapsFor(list);
    } catch (err) {
      setLoadError(describeError(err));
    }
  }, [client, showArchived, loadCapsFor]);

  const loadManaged = useCallback(async () => {
    if (!hasClientMethod(client, "getManagedNodes")) return;
    try {
      setManaged(await client.getManagedNodes());
    } catch {
      // 读不到托管状态时保持手工登记界面，不显示托管入口，也不假装启用。
      setManaged(null);
    }
  }, [client]);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  useEffect(() => {
    void loadManaged();
  }, [loadManaged]);

  // 托管的写动作之后两边都刷新：节点清单与托管状态各自都可能变了。
  const refreshAll = useCallback(async () => {
    await Promise.all([refresh(), loadManaged()]);
  }, [refresh, loadManaged]);

  const managedEnabled = managed?.enabled === true;
  const managedProfiles = managedEnabled ? managed.profiles : [];
  const managedJobs = managedEnabled ? managed.jobs : [];
  const managedJobRunning = managedJobs.some((job) => isProvisionJobActive(job.state));

  // 只有确实有任务在跑时才轮询：任务结束就停，列表行随之从「待确认」落回最终状态。
  useEffect(() => {
    if (!managedEnabled || !managedJobRunning) return;
    if (!hasClientMethod(client, "getManagedNodes")) return;
    let stop = false;
    const timer = window.setInterval(() => {
      if (stop) return;
      void refreshAll();
    }, JOB_POLL_MS);
    return () => {
      stop = true;
      window.clearInterval(timer);
    };
  }, [client, managedEnabled, managedJobRunning, refreshAll]);

  const openManaged = (target: ManagedOpenTarget = {}) => {
    setManagedOpen(target);
  };
  const closeManaged = () => setManagedOpen(null);

  const selected = (nodes ?? []).find((node) => node.id === selectedId) ?? null;

  // 外部定位（?node=…）：路由参数一变就选中目标节点。
  useEffect(() => {
    if (!initialNodeId) return;
    setSelectedId(initialNodeId);
  }, [initialNodeId]);

  // 列表加载后默认选中第一台机器：右侧详情不再空着等人点。
  useEffect(() => {
    if (nodes === null || nodes.length === 0) return;
    if (selectedId && nodes.some((node) => node.id === selectedId)) return;
    setSelectedId(nodes[0]!.id);
  }, [nodes, selectedId]);

  // 整行点击与键盘切换都走这里：右侧详情跟随，并把当前节点写进地址栏。
  const selectNode = (id: string) => {
    setSelectedId(id);
    onNodeFocus?.(id);
  };

  const visible = useMemo(() => {
    const list = nodes ?? [];
    const q = filter.trim().toLowerCase();
    if (!q) return list;
    return list.filter(
      (node) =>
        node.display_name.toLowerCase().includes(q) ||
        node.id.toLowerCase().includes(q) ||
        node.allowed_root.toLowerCase().includes(q) ||
        node.endpoints.some((ep) => ep.connection_ref.toLowerCase().includes(q)),
    );
  }, [nodes, filter]);

  const openRegister = () => {
    create.clear();
    const next = emptyNodeForm(form.os);
    setForm(next);
    setRegisterBaseline(next);
    setRegistering(true);
  };
  const closeRegister = () => {
    if (create.busy) return;
    setForm(registerBaseline);
    setRegistering(false);
    create.clear();
  };
  const registerDirty = JSON.stringify(form) !== JSON.stringify(registerBaseline);
  const submitRegister = async () => {
    if (!form.displayName.trim() || !form.allowedRoot.trim() || !form.connectionRef.trim()) return;
    const ok = await create.run(async () => {
      const created = await client.createNode({
        display_name: form.displayName.trim(),
        allowed_root: form.allowedRoot.trim(),
        os: form.os,
        connection_ref: form.connectionRef.trim(),
      });
      setForm(emptyNodeForm(form.os));
      await refresh();
      // 登记成功后自动选中新节点。
      if (created?.id) setSelectedId(created.id);
    });
    if (ok) {
      setRegistering(false);
      create.clear();
    }
  };

  const openPackages = () => {
    setMenuOpen(false);
    setPackagesOpen(true);
  };

  return (
    <section aria-label="节点">
      <div className="page__head">
        <div>
          <h2 className="page__title">节点</h2>
          <p className="label page__hint">
            这里的机器接入一次、所有项目共享。看机器能不能干活、上面有哪些 Agent 工具可用。
          </p>
        </div>
        <div style={TOOLBAR}>
          {nodes !== null && nodes.length > 0 && (
            <TextInput
              aria-label="搜索节点"
              placeholder="按名称或机器地址过滤"
              value={filter}
              onChange={(ev) => setFilter(ev.target.value)}
              style={{ width: 200 }}
            />
          )}
          <div
            style={{ position: "relative" }}
            onKeyDown={(ev) => {
              if (ev.key === "Escape") setMenuOpen(false);
            }}
          >
            <button
              type="button"
              className="button"
              aria-haspopup="menu"
              aria-expanded={menuOpen}
              onClick={() => setMenuOpen((value) => !value)}
            >
              运维工具 ▾
            </button>
            {menuOpen && (
              <div role="menu" aria-label="运维工具" style={MENU}>
                <p className="label" style={{ margin: "2px 6px 4px" }}>
                  收起来的低频 / 底层入口
                </p>
                {managedEnabled && hasClientMethod(client, "getManagedCredentials") && (
                  <button
                    type="button"
                    role="menuitem"
                    className="button button--sm button--quiet"
                    style={MENU_ITEM}
                    onClick={() => {
                      setMenuOpen(false);
                      setManagerOpen(true);
                    }}
                  >
                    钥匙与主机信任
                  </button>
                )}
                {managedEnabled && (
                  <button
                    type="button"
                    role="menuitem"
                    className="button button--sm button--quiet"
                    style={MENU_ITEM}
                    onClick={openPackages}
                  >
                    受管软件包缓存（URL / SHA-256）
                  </button>
                )}
                <button
                  type="button"
                  role="menuitem"
                  className="button button--sm button--quiet"
                  style={MENU_ITEM}
                  onClick={() => {
                    setMenuOpen(false);
                    openRegister();
                  }}
                >
                  手工登记已有入口…
                </button>
              </div>
            )}
          </div>
          {managedEnabled ? (
            <button
              type="button"
              className="button button--primary"
              onClick={() => openManaged({})}
            >
              + 接入机器
            </button>
          ) : (
            <button type="button" className="button button--primary" onClick={openRegister}>
              <IconPlus size={14} />
              登记节点
            </button>
          )}
        </div>
      </div>

      <Alert message={loadError} />

      {nodes === null && !loadError && <p className="label loading-line">正在读取节点……</p>}

      {nodes !== null && nodes.length === 0 && (
        <div className="empty">
          <strong>还没有机器</strong>
          {managedEnabled
            ? "不用先登记台账再配端点。给我 SSH 地址，剩下的交给我。"
            : "先登记一台机器和它的机器地址，再发起检查看它能确认什么。"}
          <div style={{ marginTop: 10 }}>
            {managedEnabled ? (
              <button
                type="button"
                className="button button--sm button--primary"
                onClick={() => openManaged({})}
              >
                接入第一台机器
              </button>
            ) : (
              <button type="button" className="button button--sm button--primary" onClick={openRegister}>
                登记第一台机器
              </button>
            )}
          </div>
        </div>
      )}

      {nodes !== null && nodes.length > 0 && visible.length === 0 && (
        <div className="empty">
          <strong>没有匹配的机器</strong>
          换个关键词，或清空筛选框查看全部机器。
        </div>
      )}

      {nodes !== null && nodes.length > 0 && (
        <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap", marginTop: 8 }}>
          <button
            type="button"
            className={`button button--sm${showArchived ? " button--primary" : ""}`}
            aria-pressed={showArchived}
            onClick={() => setShowArchived((value) => !value)}
          >
            显示已归档
          </button>
          {showArchived && <span className="label">已一并列出归档机器（行内带「已归档」徽标，可在详情里恢复）。</span>}
        </div>
      )}

      {visible.length > 0 && (
        <div className="master-detail">
          <ul className="rows master-detail__list" aria-label="节点列表">
            {visible.map((node) => {
              const active = node.id === selectedId;
              const job = latestJobFor(managedJobs, node.id);
              const state = machineStateOf(node, job);
              const located = initialNodeId === node.id;
              return (
                <li
                  className={`row row--selectable${active ? " row--selected" : ""}`}
                  key={node.id}
                  tabIndex={0}
                  data-selectable-row="true"
                  data-located={located ? "true" : undefined}
                  onClick={(ev) => handleSelectableRowClick(ev, () => selectNode(node.id))}
                  onKeyDown={(ev) => handleSelectableRowKeyDown(ev, () => selectNode(node.id))}
                >
                  <div>
                    <div className="row__headline">
                      <IconServer size={14} />
                      <span className="row__title">{node.display_name}</span>
                      <MachinePill state={state} />
                      {node.archived_at != null && <span className="badge">已归档</span>}
                    </div>
                    <ToolTags cap={latestTrustedCapability(capsByNode[node.id])} />
                    <p className="label mono" style={{ margin: "4px 0 0" }}>
                      {addressOf(node)}
                    </p>
                  </div>
                </li>
              );
            })}
          </ul>

          <div className="master-detail__detail">
            {selected ? (
              <NodeDetail
                key={selected.id}
                client={client}
                node={selected}
                profile={managedProfiles.find((item) => item.node_id === selected.id) ?? null}
                latestJob={latestJobFor(managedJobs, selected.id)}
                onOpenManaged={openManaged}
                onChanged={refreshAll}
              />
            ) : (
              <div className="empty">
                <strong>从左侧选择一台机器</strong>
                点任意一行，在右侧查看它的状态与 Agent 工具。
              </div>
            )}
          </div>
        </div>
      )}

      {/* 手工登记已有入口：低频路径，从「运维工具 ▾」进来。 */}
      <Drawer
        open={registering}
        title="手工登记已有入口"
        subtitle="已有现成入口的机器可以手工登记；服务不会扫描、探测或安装任何东西。"
        onClose={closeRegister}
        dirty={registerDirty}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeRegister}
              disabled={create.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitRegister()}
              disabled={
                create.busy ||
                !form.displayName.trim() ||
                !form.allowedRoot.trim() ||
                !form.connectionRef.trim()
              }
            >
              登记节点
            </button>
          </>
        }
      >
        <form
          style={FORM_STACK}
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitRegister();
          }}
        >
          <Field label="显示名" info={DISPLAY_NAME_INFO}>
            <TextInput
              aria-label="节点显示名"
              placeholder="例如：mac-mini"
              value={form.displayName}
              onChange={(ev) => setForm({ ...form, displayName: ev.target.value })}
            />
          </Field>
          <Field label="工作目录" hint="Agent 代码落盘位置；绝对路径，不含 . 或 .. 段" info={ALLOWED_ROOT_INFO}>
            <TextInput
              aria-label="工作目录"
              mono
              placeholder="例如：/srv/luwu"
              value={form.allowedRoot}
              onChange={(ev) => setForm({ ...form, allowedRoot: ev.target.value })}
            />
          </Field>
          <Field label="操作系统" info={NODE_OS_INFO}>
            <Select
              aria-label="操作系统"
              value={form.os}
              onChange={(ev) => setForm({ ...form, os: ev.target.value })}
            >
              {OS_OPTIONS.map((option) => (
                <option key={option.value} value={option.value}>
                  {option.label}
                </option>
              ))}
            </Select>
          </Field>
          <Field label="机器地址" hint="不含空白或控制字符" info={CONNECTION_REF_INFO}>
            <TextInput
              aria-label="机器地址"
              mono
              placeholder="例如：ssh://user@host:22"
              value={form.connectionRef}
              onChange={(ev) => setForm({ ...form, connectionRef: ev.target.value })}
            />
          </Field>
        </form>
        <Alert message={create.error} />
      </Drawer>

      {managedOpen && (
        <ManagedNodeDrawer
          client={client}
          nodes={nodes ?? []}
          packages={managed?.packages ?? []}
          initial={managedOpen}
          onClose={closeManaged}
          onChanged={refreshAll}
          onSelectNode={(nodeId) => {
            setSelectedId(nodeId);
            onNodeFocus?.(nodeId);
          }}
        />
      )}

      {/* 受管软件包缓存：低频后台，从「运维工具 ▾」打开。 */}
      <Drawer
        open={packagesOpen}
        width="lg"
        title="受管软件包缓存"
        subtitle="目录来自中央服务；可以从 HTTPS 地址下载并核对 SHA-256 后缓存进受管目录。"
        onClose={() => setPackagesOpen(false)}
        footer={
          <button type="button" className="button button--quiet" onClick={() => setPackagesOpen(false)}>
            关闭
          </button>
        }
      >
        <ManagedPackagesSection
          client={client}
          packages={managed?.package_details ?? []}
          readOnly={readOnly}
          onChanged={refreshAll}
        />
      </Drawer>

      <CredentialsManagerDrawer
        client={client}
        open={managerOpen}
        onClose={() => setManagerOpen(false)}
        onChanged={refreshAll}
      />
    </section>
  );
}

/** ToolTags 是列表行的工具小标签：✓ pi / ✓ claude，已确认可用的排前面。 */
function ToolTags(props: { cap: CapabilityView | null }): JSX.Element {
  const tools = orderedTools(props.cap);
  if (tools.length === 0) {
    return (
      <p className="label" style={{ margin: "4px 0 0" }}>
        尚未探测到 Agent 工具
      </p>
    );
  }
  return (
    <div style={TOOL_TAGS} aria-label="可用工具">
      {tools.map((tool) => (
        <span
          key={tool.name}
          className={`badge${tool.available ? " badge--ok" : ""}`}
          style={TOOL_TAG}
        >
          {tool.available ? "✓" : "✕"} {tool.name}
        </span>
      ))}
    </div>
  );
}

const EDIT_ALLOWED_ROOT_INFO: InfoContent = {
  summary:
    "修改工作目录后，基于旧目录的既有预检会变为过期，需要重新生成；绑定目录仍必须落在新的工作目录内。",
  constraints: ["必须是绝对路径", "不能包含 . 或 .. 路径段"],
  examples: [
    { label: "Linux", value: "/srv/luwu" },
    { label: "macOS", value: "/Users/you/work" },
  ],
};

function NodeDetail(props: {
  client: LuWuClient;
  node: NodeView;
  profile: ManagedNodeProfileView | null;
  latestJob: ProvisionJobView | null;
  onOpenManaged: (target: ManagedOpenTarget) => void;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const { client, node, profile, latestJob, onOpenManaged, onChanged } = props;
  const [capabilities, setCapabilities] = useState<CapabilityView[] | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const loadRef = useRef(0);
  const [checkResult, setCheckResult] = useState<NodeCheckResult | null>(null);
  const runCheck = useAction();
  const [showLog, setShowLog] = useState(false);
  // 编辑节点：只有客户端实现了 updateNode 才出现入口（老替身 / 老服务安静隐藏）。
  const [editing, setEditing] = useState(false);
  const [editName, setEditName] = useState(node.display_name);
  const [editRoot, setEditRoot] = useState(node.allowed_root);
  const edit = useAction();
  const archived = node.archived_at != null;
  const confirmed = node.identity_state === "confirmed";
  const jobFailed = latestJob !== null && isProvisionJobFailed(latestJob.state);
  const canEditNode = hasClientMethod(client, "updateNode") && !archived;
  const canRemoveNode = hasClientMethod(client, "removeNode") && !archived;
  const canRestoreNode = hasClientMethod(client, "restoreNode") && archived;
  const canRetryProvision = hasClientMethod(client, "retryProvisionJob") && !archived && latestJob !== null;
  const canUpdateCredential =
    hasClientMethod(client, "updateManagedNodeCredential") && profile !== null && !archived;
  const canReprovision = profile !== null && !archived;
  const [confirmRemove, setConfirmRemove] = useState(false);
  const [removedNotice, setRemovedNotice] = useState<string | null>(null);
  const removeAction = useAction();
  const restoreAction = useAction();
  const retryAction = useAction();
  const [credOpen, setCredOpen] = useState(false);
  const [credRef, setCredRef] = useState("");
  const credAction = useAction();

  const submitRemoveNode = () => {
    if (removeAction.busy) return;
    void removeAction.run(async () => {
      const result = await client.removeNode(node.id, node.revision);
      setConfirmRemove(false);
      setRemovedNotice(
        result.mode === "deleted"
          ? "节点没有历史记录，已彻底删除。"
          : "节点已有历史记录，已转为归档收起；节点磁盘上的任何文件都没有被删除。",
      );
      await onChanged();
    });
  };

  const submitRestoreNode = () => {
    if (restoreAction.busy) return;
    void restoreAction.run(async () => {
      await client.restoreNode(node.id, node.revision);
      setRemovedNotice(null);
      await onChanged();
    });
  };

  const openEdit = () => {
    edit.clear();
    setEditName(node.display_name);
    setEditRoot(node.allowed_root);
    setEditing(true);
  };
  const closeEdit = () => {
    if (edit.busy) return;
    setEditName(node.display_name);
    setEditRoot(node.allowed_root);
    setEditing(false);
    edit.clear();
  };
  // 编辑弹窗的脏态：显示名或工作目录偏离节点当前值（#72 P1-04）。
  const editDirty = editName !== node.display_name || editRoot !== node.allowed_root;
  const submitEdit = async () => {
    const displayName = editName.trim();
    const allowedRoot = editRoot.trim();
    if (!displayName || !allowedRoot) return;
    const ok = await edit.run(async () => {
      await client.updateNode(
        node.id,
        { display_name: displayName, allowed_root: allowedRoot },
        node.revision,
      );
      await onChanged();
    });
    if (ok) {
      setEditing(false);
      edit.clear();
    }
  };

  const loadCapabilities = useCallback(async () => {
    const ticket = ++loadRef.current;
    setLoadError(null);
    try {
      const list = await client.listNodeCapabilities(node.id);
      if (ticket !== loadRef.current) return;
      setCapabilities(Array.isArray(list) ? list : []);
    } catch (err) {
      if (ticket !== loadRef.current) return;
      setLoadError(describeError(err));
    }
  }, [client, node.id]);

  useEffect(() => {
    setCapabilities(null);
    setCheckResult(null);
    void loadCapabilities();
    return () => {
      loadRef.current += 1;
    };
  }, [loadCapabilities]);

  // 一键检查并修复：固定走节点自观测（probe），检查后刷新 Agent 工具与节点身份。
  const runProbeCheck = async () => {
    if (runCheck.busy) return;
    await runCheck.run(async () => {
      const result = await client.nodeCheck(node.id, { mode: "probe" });
      setCheckResult(result);
      await loadCapabilities();
      await onChanged();
    });
  };

  const retryProvision = () => {
    if (!latestJob || retryAction.busy) return;
    void retryAction.run(async () => {
      await client.retryProvisionJob(latestJob.id);
      await onChanged();
    });
  };

  const openCredDialog = () => {
    credAction.clear();
    setCredRef(profile?.credential_ref ?? "");
    setCredOpen(true);
  };
  const closeCredDialog = () => {
    if (credAction.busy) return;
    setCredOpen(false);
    credAction.clear();
  };
  const submitCredential = () => {
    const ref = credRef.trim();
    if (!profile || ref === "" || credAction.busy) return;
    void credAction.run(async () => {
      await client.updateManagedNodeCredential(node.id, ref);
      setCredOpen(false);
      await onChanged();
    });
  };

  const latestCap = latestTrustedCapability(capabilities);
  const tools = orderedTools(latestCap);
  const authChecks = latestCap && Array.isArray(latestCap.auth) ? latestCap.auth : [];

  return (
    <>
      <div className="panel__head">
        <div>
          <h3 className="section__title" style={{ margin: 0 }}>
            {node.display_name}
          </h3>
          <div className="row__headline" style={{ marginTop: 6 }}>
            <MachinePill state={machineStateOf(node, latestJob)} />
            {archived && <span className="badge">已归档</span>}
          </div>
        </div>
        <div className="row__actions">
          {!archived && confirmed && (
            <button
              type="button"
              className="button button--sm"
              onClick={() => void runProbeCheck()}
              disabled={runCheck.busy}
            >
              <IconRefresh size={14} />
              重新检查
            </button>
          )}
          {canReprovision && (
            <button
              type="button"
              className="button button--sm"
              onClick={() =>
                onOpenManaged({
                  nodeId: node.id,
                  host: profile?.host,
                  port: profile?.port,
                  user: profile?.user,
                  credentialRef: profile?.credential_ref,
                })
              }
            >
              重新装配
            </button>
          )}
          {canUpdateCredential && (
            <button type="button" className="button button--sm" onClick={openCredDialog}>
              更换凭据
            </button>
          )}
          {canEditNode && (
            <button type="button" className="button button--sm" onClick={openEdit}>
              编辑节点
            </button>
          )}
          {canRemoveNode && (
            <button
              type="button"
              className="button button--sm button--danger"
              onClick={() => {
                removeAction.clear();
                setConfirmRemove(true);
              }}
            >
              移除节点
            </button>
          )}
          {canRestoreNode && (
            <button
              type="button"
              className="button button--sm button--primary"
              disabled={restoreAction.busy}
              onClick={() => void submitRestoreNode()}
            >
              恢复节点
            </button>
          )}
        </div>
      </div>
      <Alert message={removedNotice} />
      <Alert message={restoreAction.error} />

      {/* 接入失败就地在节点详情里说清楚：原因 + 重试接入 + 可展开的失败日志。 */}
      {latestJob && jobFailed && (
        <div className="danger-zone" role="alert" aria-label="接入失败" style={{ marginBottom: 12 }}>
          <p className="danger-zone__title">上次接入没成功：{failSummary(latestJob)}</p>
          <div style={INLINE_ACTIONS}>
            {canRetryProvision && (
              <button
                type="button"
                className="button button--sm button--primary"
                onClick={retryProvision}
                disabled={retryAction.busy}
              >
                <IconRefresh size={14} />
                重试接入
              </button>
            )}
            <button
              type="button"
              className="button button--sm"
              aria-expanded={showLog}
              onClick={() => setShowLog((value) => !value)}
            >
              {showLog ? "收起失败日志" : "展开失败日志"}
            </button>
          </div>
          {showLog && (
            <pre aria-label="失败日志" style={LOG_BOX}>
              {jobLogText(latestJob)}
            </pre>
          )}
          <Alert message={retryAction.error} />
        </div>
      )}

      {/* 未确认：用人话讲清原因，只留一个「一键检查并修复」按钮。 */}
      {!confirmed && !jobFailed && (
        <div style={NOTICE_BOX} role="note" aria-label="未确认原因">
          <p style={NOTICE_TITLE}>为什么还没确认？</p>
          <p style={{ margin: "0 0 4px" }}>{unconfirmedReason(latestCap)}</p>
          {!archived && (
            <div style={{ marginTop: 8 }}>
              <button
                type="button"
                className="button button--sm button--primary"
                onClick={() => void runProbeCheck()}
                disabled={runCheck.busy}
              >
                一键检查并修复
              </button>
            </div>
          )}
        </div>
      )}
      <Alert message={runCheck.error} />

      <Facts
        rows={[
          ["机器地址", <CopyableValue value={addressOf(node)} label="复制机器地址" />],
          [
            "工作目录（Agent 代码落盘位置）",
            <CopyableValue value={node.allowed_root} label="复制工作目录" />,
          ],
          ["操作系统", node.os],
          ["身份确认", confirmed ? "已通过可信观测确认" : "尚未确认"],
        ]}
      />

      {checkResult && (
        <div className="result" role="region" aria-label="检查结果" style={{ marginTop: 12 }}>
          <div className="row__headline">
            {checkResult.trusted ? (
              <span className="badge badge--ok">
                <span className="tick tick--ok" style={{ marginRight: 0 }} aria-hidden="true" />
                节点观测（可信）
              </span>
            ) : (
              <span className="badge badge--warning">
                <IconAlertTriangle size={12} />
                客户端自报（不可信）
              </span>
            )}
            <span className="label" aria-hidden="true">
              ·
            </span>
            <span className="label">身份 {identityLabel(checkResult.identity_state)}</span>
          </div>
          {checkResult.note && (
            <p className="label" style={{ margin: "4px 0 0" }}>
              {checkResult.note}
            </p>
          )}
          <CapabilityFacts capability={checkResult.check} />
        </div>
      )}

      <section className="section" aria-label="Agent 工具" style={{ marginTop: 14 }}>
        <div className="panel__head">
          <h4 className="section__title">Agent 工具</h4>
          <span className="label">派活时只会分配已确认可用的工具</span>
        </div>
        {capabilities === null && <p className="label loading-line">正在读取 Agent 工具……</p>}
        {capabilities !== null && tools.length === 0 && (
          <p className="label">
            还没有探测到 Agent 工具。点「一键检查并修复」后，这里会列出这台机器上可用的 Agent 工具。
          </p>
        )}
        {tools.length > 0 && (
          <div style={TOOLS_GRID}>
            {tools.map((tool) => {
              const checks = authChecks.filter((check) => cliOfAuthCheck(check.name) === tool.name);
              return (
                <div key={tool.name} style={TOOL_CARD} data-tool={tool.name}>
                  <div className="row__headline" style={{ margin: 0 }}>
                    <span className="row__title">{tool.name}</span>
                    <span className={`badge${tool.available ? " badge--ok" : ""}`}>
                      {tool.available ? "可用" : "未安装"}
                    </span>
                  </div>
                  <p className="label" style={{ margin: "4px 0 0" }}>
                    {tool.available
                      ? `版本 ${tool.version || "未报告"}`
                      : "如需使用，请先在节点安装后重新检查"}
                  </p>
                  {checks.length > 0 && (
                    <p className="label" style={{ margin: "2px 0 0" }}>
                      认证：{checks.map(authCheckText).join("；")}
                    </p>
                  )}
                </div>
              );
            })}
          </div>
        )}
      </section>

      {/* 归档 = 逻辑删除（#88）：机器地址与检查的写入口全部收起，只留只读清单。 */}
      {archived && (
        <p className="label section__note" role="note">
          节点已归档：机器地址与检查都只读，恢复节点后才能追加 / 移除机器地址或发起检查。
        </p>
      )}
      <EndpointSection client={client} node={node} onChanged={onChanged} />
      <Alert message={loadError} />

      <details style={{ marginTop: 14 }}>
        <summary className="label" style={{ cursor: "pointer" }}>
          检查记录（{capabilities?.length ?? 0} 条）
        </summary>
        <div style={{ marginTop: 8 }}>
          <CapabilitySection capabilities={capabilities} />
        </div>
      </details>

      <details style={{ marginTop: 14 }}>
        <summary className="label" style={{ cursor: "pointer" }}>
          技术详情（节点 ID、修订）
        </summary>
        <div style={{ marginTop: 8 }}>
          <Facts
            rows={[
              ["节点 ID", <CopyableValue value={node.id} label="复制节点 ID" />],
              ["修订", <span className="mono">{node.revision}</span>],
              [
                "可信能力快照",
                node.trusted_capability_snapshot_id ? (
                  <CopyableValue
                    value={node.trusted_capability_snapshot_id}
                    label="复制可信能力快照 ID"
                  />
                ) : (
                  "还没有"
                ),
              ],
            ]}
          />
        </div>
      </details>

      {canEditNode && (
        <ModalDialog
          open={editing}
          title="编辑节点"
          subtitle="修改显示名与工作目录；保存带上页面读到的修订（If-Match），别人先改了会收到修订冲突。"
          onClose={closeEdit}
          dirty={editDirty}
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
                disabled={edit.busy || !editName.trim() || !editRoot.trim()}
              >
                保存节点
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
            <Field label="节点显示名" info={DISPLAY_NAME_INFO}>
              <TextInput
                aria-label="节点显示名"
                value={editName}
                onChange={(ev) => setEditName(ev.target.value)}
                placeholder="例如：mac-mini"
              />
            </Field>
            <Field
              label="工作目录"
              hint="绝对路径，不含 . 或 .. 段；修改后既有预检需重新生成"
              info={EDIT_ALLOWED_ROOT_INFO}
            >
              <TextInput
                aria-label="工作目录"
                mono
                placeholder="例如：/srv/luwu"
                value={editRoot}
                onChange={(ev) => setEditRoot(ev.target.value)}
              />
            </Field>
            <p className="label" style={{ margin: 0 }}>
              修改工作目录后，基于旧目录的既有预检会变为过期，需要重新生成。
            </p>
          </form>
          <Alert message={edit.error} />
        </ModalDialog>
      )}

      {profile !== null && canUpdateCredential && (
        <ModalDialog
          open={credOpen}
          title="更换凭据"
          subtitle="只为这台已托管机器换一个 SSH 凭据引用；界面只发引用名，不读取也不发送任何私钥内容。"
          onClose={closeCredDialog}
          dirty={credOpen && credRef !== profile.credential_ref}
          footer={
            <>
              <button
                type="button"
                className="button button--quiet"
                onClick={closeCredDialog}
                disabled={credAction.busy}
              >
                取消
              </button>
              <button
                type="button"
                className="button button--primary"
                onClick={submitCredential}
                disabled={credAction.busy || credRef.trim() === ""}
              >
                保存凭据
              </button>
            </>
          }
        >
          <CredentialPicker
            client={client}
            mode="ssh"
            usageTarget="node"
            label="凭据引用"
            inputAriaLabel="凭据引用"
            hint="选一把受管 SSH 钥匙，或填外部密钥名 / agent；不要粘贴私钥正文。"
            value={credRef}
            onChange={setCredRef}
            disabled={credAction.busy}
          />
          <Alert message={credAction.error} />
        </ModalDialog>
      )}

      <ConfirmDialog
        open={confirmRemove}
        danger
        title="移除节点"
        description="未产生观测快照或作业记录的节点将直接彻底删除；已有历史记录的节点将转为归档收起，不会删除节点磁盘上的任何文件。"
        confirmLabel="确认移除"
        cancelLabel="先不移除"
        busy={removeAction.busy}
        onCancel={() => {
          if (removeAction.busy) return;
          setConfirmRemove(false);
          removeAction.clear();
        }}
        onConfirm={submitRemoveNode}
      >
        <Alert message={removeAction.error} />
      </ConfirmDialog>
    </>
  );
}

/** EndpointSection 是「机器地址」区：对外只用「机器地址」一个词，不再叫入口 / 端点。 */
function EndpointSection(props: {
  client: LuWuClient;
  node: NodeView;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const { client, node, onChanged } = props;
  const [open, setOpen] = useState(false);
  const [endpointRef, setEndpointRef] = useState("");
  const addEndpoint = useAction();
  // 归档节点 = 逻辑删除（#88）：机器地址清单只读，追加 / 移除都不再出现。
  const archived = node.archived_at != null;
  // 移除机器地址：只在至少还有一个别的地址、且客户端实现了 deleteNodeEndpoint 时才出现（#83）。
  const canRemoveEndpoint =
    !archived && hasClientMethod(client, "deleteNodeEndpoint") && node.endpoints.length > 1;
  const [removingEndpoint, setRemovingEndpoint] = useState<NodeEndpointView | null>(null);
  const removeEndpoint = useAction();

  const openDialog = () => {
    addEndpoint.clear();
    setEndpointRef("");
    setOpen(true);
  };
  const closeDialog = () => {
    if (addEndpoint.busy) return;
    setOpen(false);
    setEndpointRef("");
    addEndpoint.clear();
  };
  const submit = async () => {
    const ref = endpointRef.trim();
    if (!ref) return;
    const ok = await addEndpoint.run(async () => {
      await client.addNodeEndpoint(node.id, ref);
      await onChanged();
    });
    if (ok) {
      setOpen(false);
      addEndpoint.clear();
    }
  };
  const submitRemove = () => {
    const target = removingEndpoint;
    if (!target || removeEndpoint.busy) return;
    void removeEndpoint.run(async () => {
      await client.deleteNodeEndpoint(node.id, target.id);
      setRemovingEndpoint(null);
      await onChanged();
    });
  };

  return (
    <section className="section" aria-label="机器地址">
      <div className="panel__head">
        <h4 className="section__title">机器地址</h4>
        {!archived && (
          <button type="button" className="button button--sm" onClick={openDialog}>
            <IconPlus size={14} />
            追加机器地址
          </button>
        )}
      </div>
      <p className="label section__note">
        追加的机器地址与已有地址共享这台机器的身份、路径保护与资源占用。
      </p>

      {node.endpoints.length === 0 ? (
        <p className="label">这台机器还没有机器地址。</p>
      ) : (
        <ul className="rows">
          {node.endpoints.map((ep) => (
            <li className="row" key={ep.id}>
              <div>
                <div className="row__headline">
                  <span className="row__title mono">{ep.connection_ref}</span>
                  <CopyButton value={ep.connection_ref} label={`复制机器地址 ${ep.connection_ref}`} />
                  {ep.state === "verified" ? (
                    <span className="badge badge--ok">
                      <IconCheck size={12} />
                      已核实
                    </span>
                  ) : (
                    <span className="badge badge--warning">待核实</span>
                  )}
                </div>
                <Facts
                  rows={[
                    [
                      "身份依据",
                      ep.identity_evidence_ref ? (
                        <span className="mono">{ep.identity_evidence_ref}</span>
                      ) : (
                        "—"
                      ),
                    ],
                    ["核实时间", formatTime(ep.verified_at)],
                  ]}
                />
              </div>
              {canRemoveEndpoint && (
                <div className="row__actions">
                  <button
                    type="button"
                    className="button button--sm button--danger"
                    aria-label={`移除机器地址 ${ep.connection_ref}`}
                    onClick={() => {
                      removeEndpoint.clear();
                      setRemovingEndpoint(ep);
                    }}
                  >
                    移除机器地址
                  </button>
                </div>
              )}
            </li>
          ))}
        </ul>
      )}

      <ConfirmDialog
        open={removingEndpoint !== null}
        danger
        title="移除机器地址"
        description={`移除机器地址「${removingEndpoint?.connection_ref ?? ""}」后，这个地址不再指向这台机器，也不会再被检查或派发使用。机器至少要保留一个机器地址。`}
        confirmLabel="确认移除"
        cancelLabel="先不移除"
        busy={removeEndpoint.busy}
        onCancel={() => {
          if (removeEndpoint.busy) return;
          setRemovingEndpoint(null);
          removeEndpoint.clear();
        }}
        onConfirm={submitRemove}
      >
        <Alert message={removeEndpoint.error} />
      </ConfirmDialog>

      <ModalDialog
        open={open}
        title="追加机器地址"
        subtitle="机器地址不含空白或控制字符；同一地址不能共享给两台机器。"
        onClose={closeDialog}
        dirty={endpointRef !== ""}
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeDialog}
              disabled={addEndpoint.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submit()}
              disabled={addEndpoint.busy || !endpointRef.trim()}
            >
              追加机器地址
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
          <Field label="新的机器地址" info={CONNECTION_REF_INFO}>
            <TextInput
              aria-label="新的机器地址"
              mono
              placeholder="例如：ssh://user@host:22"
              value={endpointRef}
              onChange={(ev) => setEndpointRef(ev.target.value)}
            />
          </Field>
        </form>
        <Alert message={addEndpoint.error} />
      </ModalDialog>
    </section>
  );
}

function CapabilitySection(props: { capabilities: CapabilityView[] | null }): JSX.Element {
  const { capabilities } = props;
  return (
    <section aria-label="能力快照记录">
      {capabilities === null && <p className="label loading-line">正在读取检查记录……</p>}
      {capabilities !== null && capabilities.length === 0 && (
        <p className="label">这台机器还没有检查记录。点「一键检查并修复」才会产生记录。</p>
      )}
      {capabilities !== null && capabilities.length > 0 && (
        <ul className="rows">
          {capabilities.map((cap) => (
            <li className="row row--stack" key={cap.id}>
              <div>
                <div className="row__headline">
                  {cap.trusted ? (
                    <span className="badge badge--ok">
                      <span className="tick tick--ok" style={{ marginRight: 0 }} aria-hidden="true" />
                      节点观测
                    </span>
                  ) : (
                    <span className="badge badge--warning">
                      <IconAlertTriangle size={12} />
                      客户端自报
                    </span>
                  )}
                  <span className="label">{cap.decision}</span>
                  <span className="label mono">{formatTime(cap.observed_at)}</span>
                </div>
                <CapabilityFacts capability={cap} />
              </div>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function CapabilityFacts(props: { capability: CapabilityView }): JSX.Element {
  const { capability } = props;
  const auth = Array.isArray(capability.auth) ? capability.auth : [];
  const rows: [string, ReactNode][] = [
    ["来源", capability.source],
    ["可信", capability.trusted ? "是（节点观测）" : "否（客户端自报）"],
    ["机器地址", <span className="mono">{capability.connection_ref}</span>],
    ["代号", <span className="mono">{capability.generation}</span>],
    ["版本", capability.version || "—"],
    ["结论", capability.decision],
    ["结果", capability.result],
    ["缺失", capability.missing.length > 0 ? capability.missing.join("、") : "无"],
    ["降级", capability.degradations.length > 0 ? capability.degradations.join("、") : "无"],
    [
      "工具",
      capability.tools.length === 0
        ? "没有记录"
        : capability.tools
            .map(
              (tool) =>
                `${tool.name}${tool.version ? ` ${tool.version}` : ""}：${tool.available ? "可用" : "不可用"}`,
            )
            .join("；"),
    ],
  ];
  // 认证检查只在服务端真的返回了 auth 时列出；老服务端不带这个字段，就不假装检查过。
  if (auth.length > 0) rows.push(["认证检查", auth.map(authCheckText).join("；")]);
  rows.push(["记录时间", formatTime(capability.recorded_at)]);
  return (
    <>
      <Facts rows={rows} />
      <CliProbeList capability={capability} />
    </>
  );
}

// ---------------------------------------------------------- 多 CLI 探测（#97）

/** 三款编码 CLI 的可读名称；按服务端返回的 tools / auth 数组渲染，不写死白名单外的判断。 */
const CLI_LABELS: Record<string, string> = {
  claude: "Claude Code（claude）",
  codex: "Codex（codex）",
  pi: "Pi（pi）",
};

const CLI_AUTH_LABELS: Record<string, string> = {
  "codex-login": "codex 登录状态",
  "codex-auth": "codex 凭据文件",
  "claude-auth": "claude 凭据文件",
  "pi-auth": "pi 凭据文件",
};

const CLI_ORDER = ["claude", "codex", "pi"];

/** cliOfAuthCheck 按检查名前缀把认证检查归到三款 CLI；不认识的名字返回空串。 */
function cliOfAuthCheck(name: string): string {
  if (name.startsWith("claude")) return "claude";
  if (name.startsWith("codex")) return "codex";
  if (name.startsWith("pi")) return "pi";
  return "";
}

/** authCheckText 把一条认证检查写成一句人话：只报在不在 / 登没登录，不含凭据内容。 */
function authCheckText(check: { name: string; present: boolean; detail?: string }): string {
  const label = CLI_AUTH_LABELS[check.name] ?? check.name;
  const state =
    check.name === "codex-login"
      ? check.present
        ? "已登录"
        : "未登录"
      : check.present
        ? "已找到凭据"
        : "未找到凭据";
  return `${label}：${state}${check.detail ? `（${check.detail}）` : ""}`;
}

/**
 * CliProbeList 按服务端返回的 tools / auth 数组逐条呈现 claude / codex / pi：
 * 可读名称、版本、可用状态与认证状态。服务端没报某款 CLI 就不显示它；
 * 报了这一款但没报认证，就写「未报告」，不猜成已认证或未认证。
 */
function CliProbeList(props: { capability: CapabilityView }): JSX.Element | null {
  const { capability } = props;
  const auth = Array.isArray(capability.auth) ? capability.auth : [];
  const names = CLI_ORDER.filter(
    (name) =>
      capability.tools.some((tool) => tool.name === name) ||
      auth.some((check) => cliOfAuthCheck(check.name) === name),
  );
  if (names.length === 0) return null;
  return (
    <ul className="rows" aria-label="CLI 探测">
      {names.map((name) => {
        const tool = capability.tools.find((item) => item.name === name) ?? null;
        const checks = auth.filter((check) => cliOfAuthCheck(check.name) === name);
        return (
          <li className="row" key={name}>
            <div>
              <div className="row__headline">
                <span className="row__title">{CLI_LABELS[name]}</span>
                <span
                  className={`badge${
                    tool?.available === true ? " badge--ok" : tool ? " badge--warning" : ""
                  }`}
                >
                  {tool === null ? "未报告安装" : tool.available ? "可用" : "不可用"}
                </span>
                <span className="label">版本 {tool?.version || "未报告"}</span>
              </div>
              <p className="label" style={{ margin: "4px 0 0" }}>
                认证：{checks.length === 0 ? "未报告" : checks.map(authCheckText).join("；")}
              </p>
            </div>
          </li>
        );
      })}
    </ul>
  );
}

function identityLabel(state: string): string {
  switch (state) {
    case "confirmed":
      return "已确认";
    case "unverified":
      return "未确认";
    default:
      return state;
  }
}

// ------------------------------------------------------ 受管软件包（#97）

/** 受管连接层只支持 Linux 的两种架构；目录项与在线拉取都按这组取值。 */
const PACKAGE_ARCH_OPTIONS = ["amd64", "arm64"];
const PACKAGE_NAME_OPTIONS = ["hc", "git", "codex"];

/** packageSourceText 只按服务端给出的 source 呈现来源：手工预置还是在线缓存。 */
function packageSourceText(pkg: ManagedPackageView): string {
  if (pkg.source === "remote") return "在线缓存";
  if (pkg.source === "manual") return "手工预置";
  return "未报告";
}

function packageAvailabilityText(pkg: ManagedPackageView): string {
  if (pkg.available === true) return "可用";
  if (pkg.available === false) return "不可用";
  return "未报告";
}

/**
 * packageRows 给出逐行可操作的目录项。服务端给出目录项就原样逐条呈现（含不可用项）；
 * 一条都没有时按 3 个包 × 2 种架构列出空行，让在线拉取仍有一个可点入口。
 */
function packageRows(packages: ManagedPackageView[]): ManagedPackageView[] {
  if (packages.length > 0) return packages;
  return PACKAGE_ARCH_OPTIONS.flatMap((arch) =>
    PACKAGE_NAME_OPTIONS.map((name) => ({ name, arch })),
  );
}

/**
 * ManagedPackagesSection 呈现受管软件包目录与在线拉取缓存（#103 起收进「运维工具 ▾」抽屉）：
 *   * 每个包一行：可用性、版本、摘要、来源（手工预置 / 在线缓存）、来源 URL 与抓取时间；
 *   * 「从 URL 下载并校验」只在客户端支持、受管层启用且不是恢复只读模式时出现；
 *   * 成功后按服务端回执呈现，失败（422 / 502 / 403）把服务端说明显示在表单处，不吞掉。
 */
function ManagedPackagesSection(props: {
  client: LuWuClient;
  packages: ManagedPackageView[];
  readOnly: boolean;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const { client, packages, readOnly, onChanged } = props;
  const canFetch = hasClientMethod(client, "fetchManagedPackage");
  const rows = packageRows(packages);
  const [target, setTarget] = useState<ManagedPackageView | null>(null);
  const [form, setForm] = useState({ name: "", arch: "amd64", version: "", url: "", sha256: "" });
  const [result, setResult] = useState<ManagedPackageFetchResult | null>(null);
  const fetchAction = useAction();

  const openFetch = (pkg: ManagedPackageView) => {
    fetchAction.clear();
    setTarget(pkg);
    setForm({
      name: pkg.name,
      arch: pkg.arch ?? "amd64",
      version: pkg.version ?? "",
      url: "",
      sha256: "",
    });
  };
  const closeFetch = () => {
    if (fetchAction.busy) return;
    setTarget(null);
    fetchAction.clear();
  };

  const version = form.version.trim();
  const url = form.url.trim();
  const sha256 = form.sha256.trim();
  const urlValid = /^https:\/\/\S+$/i.test(url);
  const shaValid = /^[0-9a-f]{64}$/i.test(sha256);
  const ready = form.name !== "" && form.arch !== "" && version !== "" && urlValid && shaValid;
  const formHint =
    version === ""
      ? "请填写版本。"
      : !urlValid
        ? "URL 必须以 https:// 开头。"
        : !shaValid
          ? "SHA-256 必须是 64 位十六进制字符。"
          : "";

  const submitFetch = async () => {
    if (!ready || fetchAction.busy) return;
    await fetchAction.run(async () => {
      const fetched = await client.fetchManagedPackage({
        name: form.name,
        arch: form.arch,
        version,
        url,
        sha256,
      });
      setTarget(null);
      setResult(fetched);
      await onChanged();
    });
  };

  return (
    <section className="section" aria-label="受管软件包">
      <p className="label section__note">
        目录来自中央服务：逐条写明是否可用、版本、来源（手工预置 / 在线缓存）与来源地址。可以从 HTTPS 地址下载并核对 SHA-256 后缓存进受管目录；下载与摘要校验由中央服务完成，界面只发地址与期望摘要。
      </p>

      {readOnly && (
        <p className="label" role="note">
          当前是恢复只读模式：受管包在线拉取已禁用，先在顶部退出恢复模式后才能下载缓存。
        </p>
      )}
      {!readOnly && !canFetch && (
        <p className="label" role="note">
          当前客户端不支持受管包在线拉取，只展示已有目录项。
        </p>
      )}

      <ul className="rows" aria-label="受管软件包列表">
        {rows.map((pkg) => {
          const facts: [string, ReactNode][] = [
            ["版本", pkg.version || "未报告"],
            ["是否可用", packageAvailabilityText(pkg)],
            [
              "SHA-256",
              pkg.sha256 ? (
                <CopyableValue value={pkg.sha256} label={`复制 ${pkg.name} 的 SHA-256`} />
              ) : (
                "未报告"
              ),
            ],
            ["来源", packageSourceText(pkg)],
            [
              "来源 URL",
              pkg.source_url ? (
                <CopyableValue value={pkg.source_url} label={`复制 ${pkg.name} 的来源 URL`} />
              ) : (
                "—"
              ),
            ],
            ["抓取时间", pkg.fetched_at ? formatTime(pkg.fetched_at) : "—"],
          ];
          if (pkg.detail) facts.push(["说明", pkg.detail]);
          return (
            <li className="row" key={`${pkg.name}/${pkg.arch ?? "?"}`}>
              <div>
                <div className="row__headline">
                  <span className="row__title">{packageLabel(pkg.name)}</span>
                  <span className="badge mono">{`linux/${pkg.arch ?? "未知架构"}`}</span>
                  <span
                    className={`badge${
                      pkg.available === true
                        ? " badge--ok"
                        : pkg.available === false
                          ? " badge--warning"
                          : ""
                    }`}
                  >
                    {packageAvailabilityText(pkg)}
                  </span>
                </div>
                <Facts rows={facts} />
              </div>
              <div className="row__actions">
                {canFetch && !readOnly && (
                  <button type="button" className="button button--sm" onClick={() => openFetch(pkg)}>
                    从 URL 下载并校验
                  </button>
                )}
              </div>
            </li>
          );
        })}
      </ul>

      {result && (
        <div className="result" role="status" aria-label="受管包拉取结果">
          <p style={{ margin: 0 }}>
            已缓存 {packageLabel(result.package.name)}（{result.package.arch ?? form.arch}
            {result.package.version ? ` · ${result.package.version}` : ""}）：SHA-256 已由服务端核对。
          </p>
          <p className="label" style={{ margin: "4px 0 0" }}>
            {result.reused
              ? "服务端已有同一摘要的缓存文件，本次直接复用（reused），没有重复下载。"
              : "服务端本次新下载了文件并写入受管目录缓存（非复用）。"}
            来源：{result.source_url || "—"}，抓取时间：{formatTime(result.fetched_at)}。
          </p>
        </div>
      )}

      <ModalDialog
        open={target !== null}
        title="从 URL 下载并校验受管包"
        subtitle={
          target
            ? `目标包：${packageLabel(target.name)}（${target.name}）。下载、SHA-256 核对与写入受管目录都由中央服务完成，界面只发地址与期望摘要。`
            : ""
        }
        onClose={closeFetch}
        dirty={
          target !== null &&
          (url !== "" || sha256 !== "" || version !== (target.version ?? ""))
        }
        footer={
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={closeFetch}
              disabled={fetchAction.busy}
            >
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitFetch()}
              disabled={fetchAction.busy || !ready}
            >
              下载并校验
            </button>
          </>
        }
      >
        <form
          style={FORM_STACK}
          onSubmit={(ev) => {
            ev.preventDefault();
            void submitFetch();
          }}
        >
          <p className="label" style={{ margin: 0 }}>
            名称：{target ? packageLabel(target.name) : "—"}（由这一行固定）
          </p>
          <div style={CHECK_GRID}>
            <Field label="架构">
              <Select
                aria-label="包架构"
                value={form.arch}
                onChange={(ev) => setForm({ ...form, arch: ev.target.value })}
                disabled={fetchAction.busy}
              >
                {PACKAGE_ARCH_OPTIONS.map((arch) => (
                  <option key={arch} value={arch}>
                    {arch}
                  </option>
                ))}
              </Select>
            </Field>
            <Field label="版本" info={PACKAGE_FETCH_VERSION_INFO}>
              <TextInput
                aria-label="包版本"
                mono
                placeholder="例如：0.1.23"
                value={form.version}
                onChange={(ev) => setForm({ ...form, version: ev.target.value })}
                disabled={fetchAction.busy}
              />
            </Field>
          </div>
          <Field label="HTTPS URL" hint="必须以 https:// 开头，不含账号信息" info={PACKAGE_FETCH_URL_INFO}>
            <TextInput
              aria-label="包 HTTPS URL"
              mono
              placeholder="https://…"
              value={form.url}
              onChange={(ev) => setForm({ ...form, url: ev.target.value })}
              disabled={fetchAction.busy}
            />
          </Field>
          <Field label="SHA-256" hint="64 位十六进制" info={PACKAGE_FETCH_SHA_INFO}>
            <TextInput
              aria-label="包 SHA-256"
              mono
              placeholder="64 位十六进制摘要"
              value={form.sha256}
              onChange={(ev) => setForm({ ...form, sha256: ev.target.value })}
              disabled={fetchAction.busy}
            />
          </Field>
          {formHint && (
            <p className="label" style={{ margin: 0 }}>
              {formHint}
            </p>
          )}
        </form>
        <Alert message={fetchAction.error} />
      </ModalDialog>
    </section>
  );
}

// ---------------------------------------------------------- 接入机器（两步）

/**
 * parseSSHHostInput 把粘贴进来的 user@host[:port] 或 ssh://user@host[:port] 拆成
 * 用户、主机与可选端口；不含 @ 的普通主机名 / IP 返回 null（保持原样输入）。
 */
function parseSSHHostInput(raw: string): { host: string; user: string; port?: string } | null {
  if (!raw.includes("@")) return null;
  const trimmed = raw.trim().replace(/^ssh:\/\//i, "");
  const at = trimmed.lastIndexOf("@");
  if (at < 0) return null;
  const user = trimmed.slice(0, at).trim();
  let rest = trimmed.slice(at + 1).trim().replace(/\/.*$/, "");
  if (rest === "") return null;
  let host = rest;
  let port: string | undefined;
  const colon = rest.lastIndexOf(":");
  if (colon > 0) {
    const maybePort = rest.slice(colon + 1);
    const parsedPort = Number(maybePort);
    if (/^\d+$/.test(maybePort) && Number.isInteger(parsedPort) && parsedPort > 0 && parsedPort <= 65535) {
      port = maybePort;
      host = rest.slice(0, colon);
    }
  }
  if (host === "") return null;
  return { host, user, ...(port === undefined ? {} : { port }) };
}

/**
 * ManagedNodeDrawer 是「+ 接入机器」两步抽屉（#103）：
 *   1. 连接信息：SSH 主机（支持粘贴 user@host:port 自动拆解）、端口、登录用户、凭据；
 *   2. 核对指纹并接入：展示指纹并显式勾选信任；高级设置（显示名、工作目录）默认折叠、自动预填。
 * 确认后自动装配 → 探测 → 身份确认，运行进度就在抽屉里看；不再回来手动「发起检查」。
 * 连接信息一改，上一次扫描就作废，必须重新核对——界面绝不把「扫到了」当成「核对过」。
 */
function ManagedNodeDrawer(props: {
  client: LuWuClient;
  nodes: NodeView[];
  packages: string[];
  initial: ManagedOpenTarget;
  onClose: () => void;
  onChanged: () => Promise<void>;
  onSelectNode?: (nodeId: string) => void;
}): JSX.Element {
  const { client, nodes, initial, onClose, onChanged, onSelectNode } = props;
  const packageOptions = props.packages.length > 0 ? props.packages : MANAGED_PACKAGES_FALLBACK;
  const existingTarget = initial.nodeId ? nodes.find((node) => node.id === initial.nodeId) ?? null : null;
  const existing = existingTarget !== null;

  const [form, setForm] = useState(() => ({
    host: initial.host ?? "",
    port: String(initial.port ?? 22),
    user: initial.user ?? "",
    credentialRef: initial.credentialRef ?? "",
  }));
  const [step, setStep] = useState<1 | 2>(1);
  const [scan, setScan] = useState<ManagedNodeScanResult | null>(null);
  const [verified, setVerified] = useState(false);
  // 高级设置：显示名与工作目录，默认折叠、自动预填。
  const [displayName, setDisplayName] = useState(() =>
    initial.host ? defaultDisplayName(initial.host) : "",
  );
  const [workDir, setWorkDir] = useState(DEFAULT_WORK_DIR);
  const [os, setOs] = useState("linux");
  const [targetNodeId, setTargetNodeId] = useState(initial.nodeId ?? "");
  const [job, setJob] = useState<ProvisionJobView | null>(null);
  const [jobError, setJobError] = useState<string | null>(null);
  const scanAction = useAction();
  const provisionAction = useAction();
  const jobAction = useAction();
  // 表单脏态（#72 P1-04）：任一输入偏离打开时的初始值；开始装配后不再算脏（关闭不拦）。
  const snapshotDirty = useDirtySnapshot({ form, verified, displayName, workDir, os });
  const dirty = job === null && snapshotDirty;

  const portNumber = Number(form.port);
  const portValid = Number.isInteger(portNumber) && portNumber > 0 && portNumber <= 65535;
  const connectReady =
    form.host.trim() !== "" &&
    form.user.trim() !== "" &&
    form.credentialRef.trim() !== "" &&
    portValid;
  const nodeReady = existing || (displayName.trim() !== "" && workDir.trim() !== "");
  const busy = scanAction.busy || provisionAction.busy;

  const updateForm = (patch: Partial<typeof form>) => {
    setForm((cur) => ({ ...cur, ...patch }));
    // 连接信息一变，上一次扫到的主机公钥就不再对应这台机器：作废，必须重新扫描核对。
    setScan(null);
    setVerified(false);
  };

  const submitScan = async () => {
    if (!connectReady || busy) return;
    await scanAction.run(async () => {
      const result = await client.scanManagedNode({
        host: form.host.trim(),
        port: portNumber,
        user: form.user.trim(),
        credential_ref: form.credentialRef.trim(),
      });
      setScan(result);
      setVerified(false);
      setStep(2);
      const host = form.host.trim();
      setDisplayName((cur) => (cur.trim() === "" ? defaultDisplayName(host) : cur));
    });
  };

  const submitProvision = async () => {
    if (!scan || !verified || !nodeReady || busy) return;
    setJobError(null);
    await provisionAction.run(async () => {
      let nodeId = targetNodeId;
      if (!existing) {
        const created = await client.createNode({
          display_name: displayName.trim(),
          allowed_root: workDir.trim(),
          os,
          connection_ref: `ssh://${form.user.trim()}@${form.host.trim()}:${portNumber}`,
        });
        nodeId = created?.id ?? "";
        setTargetNodeId(nodeId);
        // 节点已经建出来了：即使后面装配失败也要刷新列表，别让人以为没建。
        await onChanged();
        if (nodeId === "") throw new Error("新建节点没有返回节点 ID，未发起装配。");
      }
      const next = await client.provisionNode(nodeId, {
        host: form.host.trim(),
        port: portNumber,
        user: form.user.trim(),
        credential_ref: form.credentialRef.trim(),
        host_key: scan.host_key,
        packages: [...packageOptions],
      });
      setJob(next);
      await onChanged();
      onSelectNode?.(nodeId);
    });
  };

  const runJobAction = async (run: () => Promise<ProvisionJobView>) => {
    await jobAction.run(async () => {
      const next = await run();
      setJob(next);
      setJobError(null);
      await onChanged();
    });
  };

  // 状态未知时的核对路径：重新读一次这次接入；读不到就如实报错，不猜结果。
  const recheckJob = async () => {
    if (!job) return;
    if (!hasClientMethod(client, "getProvisionJob")) {
      setJobError("当前客户端没有读取任务状态的方法，无法核对状态。");
      return;
    }
    await runJobAction(() => client.getProvisionJob(job.id));
  };

  useProvisionJobPoll(
    client,
    job,
    (next) => {
      setJob(next);
      setJobError(null);
      if (!isProvisionJobActive(next.state)) {
        void onChanged();
        if (isProvisionJobSucceeded(next.state) && targetNodeId !== "") onSelectNode?.(targetNodeId);
      }
    },
    (message) => setJobError(message),
  );

  const steps: { key: 1 | 2; index: string; label: string }[] = [
    { key: 1, index: "1", label: "连接信息" },
    { key: 2, index: "2", label: "核对指纹并接入" },
  ];
  const jobSucceeded = job !== null && isProvisionJobSucceeded(job.state);

  return (
    <Drawer
      open
      width="lg"
      title="接入机器"
      subtitle="填好连接信息，剩下的装配、探测和身份确认一次做完；界面不读取任何私钥内容。"
      onClose={busy ? () => undefined : onClose}
      dirty={dirty}
      footer={
        job !== null ? (
          <button type="button" className="button button--quiet" onClick={onClose} disabled={busy}>
            关闭
          </button>
        ) : step === 1 ? (
          <>
            <button type="button" className="button button--quiet" onClick={onClose} disabled={busy}>
              取消
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitScan()}
              disabled={!connectReady || busy}
            >
              <IconShieldWarning size={14} />
              连接并扫描指纹
            </button>
          </>
        ) : (
          <>
            <button
              type="button"
              className="button button--quiet"
              onClick={() => setStep(1)}
              disabled={busy}
            >
              上一步
            </button>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitProvision()}
              disabled={!scan || !verified || !nodeReady || busy}
            >
              确认接入
            </button>
          </>
        )
      }
    >
      <ol className="stepper" aria-label="接入机器步骤" style={STEP_LIST}>
        {steps.map((item) => (
          <li
            className="stepper__item"
            key={item.key}
            aria-current={step === item.key ? "step" : undefined}
          >
            <span className="stepper__index">{item.index}</span>
            <span className="stepper__label">{item.label}</span>
          </li>
        ))}
      </ol>

      {step === 1 && (
        <>
          <form
            style={FORM_STACK}
            onSubmit={(ev) => {
              ev.preventDefault();
              void submitScan();
            }}
          >
            <Field label="SSH 主机" info={MANAGED_HOST_INFO}>
              <TextInput
                aria-label="SSH 主机"
                mono
                placeholder="例如：ubuntu@10.0.0.2:2222（可粘贴连接串自动拆解）"
                value={form.host}
                onChange={(ev) => {
                  const raw = ev.target.value;
                  const parsed = parseSSHHostInput(raw);
                  if (parsed === null) {
                    updateForm({ host: raw });
                    return;
                  }
                  // 粘贴了 user@host[:port]：一次拆填用户、主机与端口，省得逐个字段再敲。
                  updateForm({
                    host: parsed.host,
                    ...(parsed.user !== "" ? { user: parsed.user } : {}),
                    ...(parsed.port === undefined ? {} : { port: parsed.port }),
                  });
                }}
              />
            </Field>
            <div style={CHECK_GRID}>
              <Field label="端口" info={MANAGED_PORT_INFO}>
                <TextInput
                  aria-label="SSH 端口"
                  mono
                  inputMode="numeric"
                  placeholder="22"
                  value={form.port}
                  onChange={(ev) => updateForm({ port: ev.target.value })}
                />
              </Field>
              <Field label="登录用户" info={MANAGED_USER_INFO}>
                <TextInput
                  aria-label="登录用户"
                  mono
                  placeholder="例如：ubuntu"
                  value={form.user}
                  onChange={(ev) => updateForm({ user: ev.target.value })}
                />
              </Field>
            </div>
            <CredentialPicker
              client={client}
              mode="ssh"
              usageTarget="node"
              label="SSH 凭据"
              inputAriaLabel="凭据引用"
              hint="选择受管 SSH 钥匙（复制下方一键授权命令到节点执行即可免密连通），或填外部密钥名 / agent；不要粘贴私钥"
              info={MANAGED_CREDENTIAL_INFO}
              placeholder="例如：luwu-default、agent 或 deploy_key"
              value={form.credentialRef}
              onChange={(next) => updateForm({ credentialRef: next })}
              disabled={busy}
            />
            <p className="label" style={{ margin: 0 }}>
              改了主机、端口、用户或凭据，上一次扫描就作废，需要重新扫描并核对主机指纹。
            </p>
            <span className="sr-only" role="note">
              {existingTarget ? `装配目标：${existingTarget.display_name}` : ""}
            </span>
          </form>
          <Alert message={scanAction.error} />
        </>
      )}

      {step === 2 && scan && (
        <>
          <section className="section" aria-label="核对指纹">
            <div className="panel__head">
              <h4 className="section__title">核对主机指纹</h4>
              <InfoTip label="主机公钥" info={MANAGED_HOST_KEY_INFO} />
            </div>
            <p className="label section__note">
              这是首次扫描得到的主机公钥与指纹。请用带外渠道独立核对后再继续：界面不会自动信任这个指纹。
            </p>
            <Facts
              rows={[
                [
                  "扫描目标",
                  <span className="mono">
                    {form.user.trim()}@{form.host.trim()}:{portNumber}
                  </span>,
                ],
                ["主机公钥", <CopyableValue value={scan.host_key} label="复制主机公钥" />],
                ["指纹", <CopyableValue value={scan.fingerprint} label="复制主机指纹" />],
              ]}
            />
            <div style={PENDING_BOX} role="note">
              <IconShieldWarning
                size={16}
                style={{ color: "var(--fact-pending)", flex: "none", marginTop: 1 }}
              />
              <span>
                带外核对：在本机终端用 ssh-keyscan、或向主机所有者索取指纹后逐字比对。指纹对不上就不要继续。
              </span>
            </div>
            <div style={{ marginTop: 8 }}>
              <CheckField
                label="指纹无误，信任这台机器"
                checked={verified}
                onChange={setVerified}
                info={MANAGED_VERIFY_INFO}
              />
              <p className="label" style={{ margin: "6px 0 0" }}>
                未勾选之前不能接入：界面不把「扫描到了」当成「已经核对过」。
              </p>
            </div>
          </section>

          <section className="section" aria-label="接入设置">
            <h4 className="section__title">接入设置</h4>
            {existing && existingTarget ? (
              <Facts
                rows={[
                  ["装配目标", existingTarget.display_name],
                  ["工作目录", <CopyableValue value={existingTarget.allowed_root} label="复制工作目录" />],
                  ["机器地址", <CopyableValue value={addressOf(existingTarget)} label="复制机器地址" />],
                ]}
              />
            ) : (
              <p className="label section__note">
                确认后会新建一台机器并自动装配、探测与确认身份；受管运行组件：{packageOptions.join("、")}。
              </p>
            )}
            <details style={{ marginTop: 10 }}>
              <summary className="label" style={{ cursor: "pointer" }}>
                高级设置（已自动填好）
              </summary>
              <div style={{ ...FORM_STACK, marginTop: 10 }}>
                <Field label="显示名称" info={DISPLAY_NAME_INFO}>
                  <TextInput
                    aria-label="显示名称"
                    value={displayName}
                    onChange={(ev) => setDisplayName(ev.target.value)}
                    disabled={existing || busy}
                  />
                </Field>
                <Field
                  label="工作目录"
                  hint="Agent 代码落盘位置；绝对路径，不含 . 或 .. 段"
                  info={ALLOWED_ROOT_INFO}
                >
                  <TextInput
                    aria-label="工作目录"
                    mono
                    value={workDir}
                    onChange={(ev) => setWorkDir(ev.target.value)}
                    disabled={existing || busy}
                  />
                </Field>
                <Field label="操作系统" info={NODE_OS_INFO}>
                  <Select
                    aria-label="操作系统"
                    value={os}
                    onChange={(ev) => setOs(ev.target.value)}
                    disabled={existing || busy}
                  >
                    {OS_OPTIONS.map((option) => (
                      <option key={option.value} value={option.value}>
                        {option.label}
                      </option>
                    ))}
                  </Select>
                </Field>
              </div>
            </details>
            <p className="label" style={{ margin: "8px 0 0" }}>
              点「确认接入」后自动完成：装配 → 探测 Agent 工具 → 确认身份。受管运行组件：
              {packageOptions.join("、")}（一次装配全部）。
            </p>
          </section>
        </>
      )}
      <Alert message={provisionAction.error} />

      {job && (
        <div className="section">
          <h4 className="section__title">接入进度</h4>
          {jobSucceeded && (
            <p className="result" role="status" style={{ marginBottom: 8 }}>
              接入完成：这台机器已可以干活。
            </p>
          )}
          <ProvisionJobPanel
            job={job}
            label="接入进度"
            // 任务所属节点归档时，抽屉里的进度卡同样只留只读路径（#89）。
            archived={nodes.some((item) => item.id === job.node_id && item.archived_at != null)}
            busy={jobAction.busy}
            cancelLabel="取消接入"
            retryLabel="重试接入"
            onCancel={() => void runJobAction(() => client.cancelProvisionJob(job.id))}
            onRetry={() => void runJobAction(() => client.retryProvisionJob(job.id))}
            onCheck={() => void recheckJob()}
            // 状态未知的作业占着节点锁：人核对过远端结果后走取消接口把它结案。
            onResolve={
              hasClientMethod(client, "cancelProvisionJob")
                ? () => void runJobAction(() => client.cancelProvisionJob(job.id))
                : undefined
            }
          />
          <Alert message={jobError} />
          <p className="label" style={{ margin: "8px 0 0" }}>
            任务状态与步骤日志来自中央服务；取消只是请求，远端是否停手以服务端后续状态为准。
          </p>
        </div>
      )}

    </Drawer>
  );
}
