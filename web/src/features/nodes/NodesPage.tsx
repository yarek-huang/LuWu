// 节点页：主从双栏工作台（左列节点清单，右列节点详情双子页签）。
// 登记节点走抽屉，追加端点走弹窗，发起检查收进独立分区卡片，首屏不再铺开四字段表单。
//
// 检查的两种模式严格分开，界面也分开呈现：
//   * probe 让节点自己观测，是唯一能确认身份与工具可用性的来源；
//   * self_report 只是把人填的内容记下来，永远标为不可信，界面上不写成「已确认」。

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
import {
  JOB_POLL_MS,
  ProvisionJobPanel,
  hasClientMethod,
  isProvisionJobActive,
  useProvisionJobPoll,
} from "../ui/provision";
import {
  IconAlertTriangle,
  IconCheck,
  IconEye,
  IconKey,
  IconPlus,
  IconServer,
  IconShieldWarning,
} from "../ui/icons";

export type NodesPageProps = { client: LuWuClient };

const OS_OPTIONS: { value: string; label: string }[] = [
  { value: "linux", label: "Linux" },
  { value: "darwin", label: "macOS" },
  { value: "windows", label: "Windows" },
  { value: "unknown", label: "未知" },
];

// 表单字段的填写说明（Issue #57）：登记节点与追加端点共用同一份连接地址约束。
const DISPLAY_NAME_INFO: InfoContent = {
  summary: "给人看的节点名称，只用于界面显示，不参与节点身份识别。",
  examples: [
    { label: "Mac mini", value: "mac-mini" },
    { label: "Ubuntu 构建机", value: "ubuntu-build" },
  ],
};

const ALLOWED_ROOT_INFO: InfoContent = {
  summary: "节点上允许仓库副本存在的绝对路径；不能包含 . 或 .. 路径段。",
  constraints: ["必须是绝对路径", "不能包含 . 或 .. 路径段"],
  examples: [
    { label: "Linux", value: "/srv/luwu" },
    { label: "macOS", value: "/Users/you/work" },
    { label: "Windows", value: "D:/luwu" },
  ],
};

const NODE_OS_INFO: InfoContent = {
  summary: "节点上报与工作树路径规则参考的系统类型，只接受 Linux / macOS / Windows / 未知。",
  constraints: ["只接受 Linux、macOS、Windows、未知四种取值"],
};

const CONNECTION_REF_INFO: InfoContent = {
  summary:
    "这是你自己起的连接引用（例如 SSH 别名或本机端点名），需与服务端 --runtime-config 里 connections 的键一致。",
  constraints: ["不能为空，不超过 200 字符", "不能含空白或控制字符", "同一地址不能共享给两个节点"],
  examples: [
    { label: "SSH 别名", value: "mac-mini" },
    { label: "本机端点", value: "local-1" },
  ],
};

const CHECK_MODE_INFO: InfoContent = {
  summary:
    "观测（probe）是唯一可信来源，需要服务启动时带 --runtime-config；客户端自报只是人工记录，永远标为不可信、不能当证据。",
};

const CHECK_ENDPOINT_INFO: InfoContent = {
  summary: "指定这次检查走哪个端点；留空使用该节点的第一个端点。",
};

const CHECK_NOTE_INFO: InfoContent = {
  summary: "只作记录说明，不参与可信判定。",
};

const SELF_REPORT_VERSION_INFO: InfoContent = {
  summary: "客户端自报的版本号，只作记录，永远标为不可信。",
  examples: [{ value: "0.4.0" }],
};

const SELF_REPORT_GENERATION_INFO: InfoContent = {
  summary: "客户端自报的整数代号，只作记录，永远标为不可信。",
  examples: [{ value: "7" }],
};

const SELF_REPORT_TOOLS_INFO: InfoContent = {
  summary: "客户端自报的工具清单，只作记录，永远标为不可信。",
  constraints: ["每行一个工具，格式：名字:版本:可用(y/n)"],
  examples: [{ value: "codex:1.2.0:y" }],
};

// 托管接入（Issue #60）：只在中央服务明确启用时出现，字段说明同样以「只发引用、
// 不读密钥、不自动信任」为准。
const MANAGED_HOST_INFO: InfoContent = {
  summary: "目标主机的 SSH 地址，只写主机名或 IP，不带协议前缀，端口单独填。",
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
  summary: "用哪个 SSH 用户登录目标主机；装配受管软件就用这个用户的身份。",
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

const MANAGED_TARGET_INFO: InfoContent = {
  summary:
    "新建节点会先按手工登记的字段建出节点再装配；装配现有节点则复用该节点已登记的允许根目录与第一个连接地址。",
};

const MANAGED_VERIFY_INFO: InfoContent = {
  summary:
    "只有勾选才允许发起装配。勾选表示你已经用带外渠道独立核对过指纹，而不是因为界面把它显示出来了。",
};

const MANAGED_CONNECTION_REF_INFO: InfoContent = {
  summary:
    "新节点的第一个连接地址，装配会读取它；它与上面填的 SSH 主机、端口、用户和凭据引用一起决定连到哪里。可以改名，只要不与已有节点重复。",
  constraints: ["不能为空，不超过 200 字符", "不能含空白或控制字符", "同一地址不能共享给两个节点"],
  examples: [{ label: "SSH", value: "ssh://ubuntu@10.0.0.2:22" }],
};

const MANAGED_PACKAGE_INFO: InfoContent = {
  summary: "勾选要在这台主机上装配的受管软件。提交时只带勾选的项目，一个都不选就不能提交。",
  examples: [{ value: "hc" }, { value: "git" }, { value: "codex" }],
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

// 版式只用既有设计系统的类，个别排布（工具栏、检查卡栅格、琥珀提示框）就近内联，不改 styles.css。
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

type NodeForm = { displayName: string; allowedRoot: string; os: string; connectionRef: string };
type NodeTab = "endpoints" | "capabilities";

function emptyNodeForm(os = "linux"): NodeForm {
  return { displayName: "", allowedRoot: "", os, connectionRef: "" };
}

/**
 * useDirtySnapshot 记录组件挂载时的表单快照：当前快照与它不一致即 dirty（#72 P1-04）。
 * 托管接入抽屉按需挂载（open 才渲染），卸载即复位，初始快照就是打开时的初始值。
 */
function useDirtySnapshot(snapshot: unknown): boolean {
  const initial = useRef<string | null>(null);
  const serialized = JSON.stringify(snapshot);
  if (initial.current === null) initial.current = serialized;
  return serialized !== initial.current;
}

export function NodesPage(props: NodesPageProps): JSX.Element {
  const { client } = props;
  const [nodes, setNodes] = useState<NodeView[] | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [selectedId, setSelectedId] = useState<string | null>(null);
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
  // 恢复只读模式：服务端 health 明确给出 read_only=true 时，受管包在线拉取不可用（#97）。
  // 读不到 health（老替身 / 老服务）就按可写处理，由服务端 403 兜底并如实显示。
  const [readOnly, setReadOnly] = useState(false);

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

  const refresh = useCallback(async () => {
    try {
      const list = showArchived ? await client.listNodes(true) : await client.listNodes();
      setNodes(list);
      setLoadError(null);
    } catch (err) {
      setLoadError(describeError(err));
    }
  }, [client, showArchived]);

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

  // 只有确实有任务在跑时才轮询托管状态，任务结束就停。
  useEffect(() => {
    if (!managedEnabled || !managedJobRunning) return;
    if (!hasClientMethod(client, "getManagedNodes")) return;
    let stop = false;
    const timer = window.setInterval(() => {
      if (stop) return;
      void loadManaged();
    }, JOB_POLL_MS);
    return () => {
      stop = true;
      window.clearInterval(timer);
    };
  }, [client, managedEnabled, managedJobRunning, loadManaged]);

  const openManaged = (target: ManagedOpenTarget = {}) => {
    setManagedOpen(target);
  };
  const closeManaged = () => setManagedOpen(null);

  const selected = (nodes ?? []).find((node) => node.id === selectedId) ?? null;

  // 整行点击、行内「查看节点」与键盘切换都走这里：右侧详情跟随。
  const selectNode = (id: string) => {
    setSelectedId(id);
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

  return (
    <section aria-label="节点">
      <div className="page__head">
        <div>
          <h2 className="page__title">节点</h2>
          <p className="label page__hint">
            {managedEnabled
              ? "手工登记保持原样；托管接入在中央服务启用时可用：先填 SSH 连接信息，扫描主机公钥并带外核对指纹，再装配受管软件。"
              : "节点按人工登记：服务不会扫描、探测或安装任何东西。连接地址是节点的入口，同一个地址不能共享给两个节点。"}
          </p>
        </div>
        <div style={TOOLBAR}>
          {nodes !== null && nodes.length > 0 && (
            <TextInput
              aria-label="搜索节点"
              placeholder="按名称、ID 或入口过滤"
              value={filter}
              onChange={(ev) => setFilter(ev.target.value)}
              style={{ width: 220 }}
            />
          )}
          {managedEnabled && hasClientMethod(client, "getManagedCredentials") && (
            <button type="button" className="button" onClick={() => setManagerOpen(true)}>
              <IconKey size={14} />
              钥匙与主机信任
            </button>
          )}
          {managedEnabled && (
            <button type="button" className="button" onClick={() => openManaged({})}>
              <IconServer size={14} />
              托管接入节点
            </button>
          )}
          <button type="button" className="button button--primary" onClick={openRegister}>
            <IconPlus size={14} />
            登记节点
          </button>
        </div>
      </div>

      <Alert message={loadError} />

      {managedEnabled && (
        <ManagedAccessSection
          client={client}
          profiles={managedProfiles}
          jobs={managedJobs}
          nodes={nodes}
          onOpenDrawer={openManaged}
          onChanged={refreshAll}
        />
      )}

      {managedEnabled && (
        <ManagedPackagesSection
          client={client}
          packages={managed?.package_details ?? []}
          readOnly={readOnly}
          onChanged={refreshAll}
        />
      )}

      {nodes === null && !loadError && <p className="label loading-line">正在读取节点……</p>}

      {nodes !== null && nodes.length === 0 && (
        <div className="empty">
          <strong>还没有节点</strong>
          先登记一个节点和它的第一个入口，再发起检查看它能确认什么。
          <div style={{ marginTop: 10 }}>
            <button
              type="button"
              className="button button--sm button--primary"
              onClick={openRegister}
            >
              <IconPlus size={14} />
              登记第一个节点
            </button>
          </div>
        </div>
      )}

      {nodes !== null && nodes.length > 0 && visible.length === 0 && (
        <div className="empty">
          <strong>没有匹配的节点</strong>
          换个关键词，或清空筛选框查看全部节点。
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
          {showArchived && <span className="label">已一并列出归档节点（行内带「已归档」徽标，可在详情里恢复）。</span>}
        </div>
      )}

      {visible.length > 0 && (
        <div className="master-detail">
          <ul className="rows master-detail__list" aria-label="节点列表">
            {visible.map((node) => {
              const active = node.id === selectedId;
              return (
                <li
                  className={`row row--selectable${active ? " row--selected" : ""}`}
                  key={node.id}
                  tabIndex={0}
                  data-selectable-row="true"
                  onClick={(ev) => handleSelectableRowClick(ev, () => selectNode(node.id))}
                  onKeyDown={(ev) => handleSelectableRowKeyDown(ev, () => selectNode(node.id))}
                >
                  <div>
                    <div className="row__headline">
                      <IconServer size={14} />
                      <span className="row__title">{node.display_name}</span>
                      {identityBadge(node.identity_state)}
                      {node.archived_at != null && <span className="badge">已归档</span>}
                      <span className="badge">修订 {node.revision}</span>
                    </div>
                    <p className="label mono row__id">{node.id}</p>
                    <p className="label" style={{ margin: "4px 0 0" }}>
                      {node.os} · {node.allowed_root}
                    </p>
                    <p className="label" style={{ margin: "2px 0 0" }}>
                      {endpointSummary(node)}
                    </p>
                  </div>
                  <div className="row__actions">
                    <button
                      type="button"
                      className={`button button--sm${active ? " button--primary" : ""}`}
                      aria-pressed={active}
                      onClick={() => selectNode(node.id)}
                    >
                      <IconEye size={14} />
                      查看节点
                    </button>
                  </div>
                </li>
              );
            })}
          </ul>

          <div className="master-detail__detail">
            {selected ? (
              <NodeDetail key={selected.id} client={client} node={selected} onChanged={refresh} />
            ) : (
              <div className="empty">
                <strong>从左侧选择一个节点</strong>
                点击「查看节点」，在右侧查看端点、发起检查与能力快照记录。
              </div>
            )}
          </div>
        </div>
      )}

      <Drawer
        open={registering}
        title="登记节点"
        subtitle="节点按人工登记：服务不会扫描、探测或安装任何东西。"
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
          <Field label="允许的根目录" hint="绝对路径，不含 . 或 .. 段" info={ALLOWED_ROOT_INFO}>
            <TextInput
              aria-label="允许的根目录"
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
          <Field label="连接地址" hint="不含空白或控制字符" info={CONNECTION_REF_INFO}>
            <TextInput
              aria-label="连接地址"
              mono
              placeholder="例如：mac-mini"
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
        />
      )}

      <CredentialsManagerDrawer
        client={client}
        open={managerOpen}
        onClose={() => setManagerOpen(false)}
        onChanged={refreshAll}
      />
    </section>
  );
}

const EDIT_ALLOWED_ROOT_INFO: InfoContent = {
  summary:
    "修改允许的根目录后，基于旧根目录的既有预检会变为过期，需要重新生成；绑定目录仍必须落在新的允许根目录内。",
  constraints: ["必须是绝对路径", "不能包含 . 或 .. 路径段"],
  examples: [
    { label: "Linux", value: "/srv/luwu" },
    { label: "macOS", value: "/Users/you/work" },
  ],
};

function NodeDetail(props: {
  client: LuWuClient;
  node: NodeView;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const { client, node, onChanged } = props;
  const [tab, setTab] = useState<NodeTab>("endpoints");
  const [capabilities, setCapabilities] = useState<CapabilityView[] | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const loadRef = useRef(0);
  // 编辑节点：只有客户端实现了 updateNode 才出现入口（老替身 / 老服务安静隐藏）。
  const [editing, setEditing] = useState(false);
  const [editName, setEditName] = useState(node.display_name);
  const [editRoot, setEditRoot] = useState(node.allowed_root);
  const edit = useAction();
  const archived = node.archived_at != null;
  const canEditNode = hasClientMethod(client, "updateNode") && !archived;
  // 移除 / 恢复节点：客户端实现了对应方法才出现；归档节点给「恢复节点」。
  const canRemoveNode = hasClientMethod(client, "removeNode") && !archived;
  const canRestoreNode = hasClientMethod(client, "restoreNode") && archived;
  const [confirmRemove, setConfirmRemove] = useState(false);
  const [removedNotice, setRemovedNotice] = useState<string | null>(null);
  const removeAction = useAction();
  const restoreAction = useAction();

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
  // 编辑节点弹窗的脏态：显示名或允许根目录偏离节点当前值（#72 P1-04）。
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
      setCapabilities(list);
    } catch (err) {
      if (ticket !== loadRef.current) return;
      setLoadError(describeError(err));
    }
  }, [client, node.id]);

  useEffect(() => {
    setCapabilities(null);
    void loadCapabilities();
    return () => {
      loadRef.current += 1;
    };
  }, [loadCapabilities]);

  const onChecked = useCallback(async () => {
    await loadCapabilities();
    await onChanged();
  }, [loadCapabilities, onChanged]);

  return (
    <>
      <div className="panel__head">
        <div>
          <h3 className="section__title" style={{ margin: 0 }}>
            {node.display_name}
          </h3>
          <div className="row__headline" style={{ marginTop: 6 }}>
            {identityBadge(node.identity_state)}
            {archived && <span className="badge">已归档</span>}
            <span className="badge">修订 {node.revision}</span>
          </div>
        </div>
        <div className="row__actions">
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
      <Facts
        rows={[
          ["节点 ID", <CopyableValue value={node.id} label="复制节点 ID" />],
          ["身份", identityLabel(node.identity_state)],
          ["操作系统", node.os],
          ["允许的根目录", <CopyableValue value={node.allowed_root} label="复制允许的根目录" />],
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
      <Alert message={loadError} />

      <div style={{ marginTop: 14 }}>
        <SegmentedTabs<NodeTab>
          label="节点子视图"
          value={tab}
          onChange={setTab}
          options={[
            { value: "endpoints", label: "端点与检查" },
            { value: "capabilities", label: "能力快照记录", count: capabilities?.length },
          ]}
        />
      </div>

      <div style={{ marginTop: 14 }}>
        {tab === "endpoints" && (
          <>
            {/* 归档 = 逻辑删除（#88）：端点与检查的写入口全部收起，只留只读的端点清单。 */}
            {archived && (
              <p className="label section__note" role="note">
                节点已归档：端点与检查都只读，恢复节点后才能追加 / 移除端点或发起检查。
              </p>
            )}
            <EndpointSection client={client} node={node} onChanged={onChanged} />
            {!archived && <CheckSection client={client} node={node} onChecked={onChecked} />}
          </>
        )}
        {tab === "capabilities" && <CapabilitySection capabilities={capabilities} />}
      </div>

      {canEditNode && (
        <ModalDialog
          open={editing}
          title="编辑节点"
          subtitle="修改显示名与允许的根目录；保存带上页面读到的修订（If-Match），别人先改了会收到修订冲突。"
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
              label="允许的根目录"
              hint="绝对路径，不含 . 或 .. 段；修改后既有预检需重新生成"
              info={EDIT_ALLOWED_ROOT_INFO}
            >
              <TextInput
                aria-label="允许的根目录"
                mono
                placeholder="例如：/srv/luwu"
                value={editRoot}
                onChange={(ev) => setEditRoot(ev.target.value)}
              />
            </Field>
            <p className="label" style={{ margin: 0 }}>
              修改允许根目录后，基于旧根目录的既有预检会变为过期，需要重新生成。
            </p>
          </form>
          <Alert message={edit.error} />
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

function EndpointSection(props: {
  client: LuWuClient;
  node: NodeView;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const { client, node, onChanged } = props;
  const [open, setOpen] = useState(false);
  const [endpointRef, setEndpointRef] = useState("");
  const addEndpoint = useAction();
  // 归档节点 = 逻辑删除（#88）：端点清单只读，追加 / 移除都不再出现。
  const archived = node.archived_at != null;
  // 移除端点：只在至少还有一个别的入口、且客户端实现了 deleteNodeEndpoint 时才出现（#83）。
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
    <section className="section" aria-label="端点">
      <div className="panel__head">
        <h4 className="section__title">端点</h4>
        {!archived && (
          <button type="button" className="button button--sm" onClick={openDialog}>
            <IconPlus size={14} />
            追加端点
          </button>
        )}
      </div>
      <p className="label section__note">
        追加的入口与已有入口共享这个节点的身份、路径保护与资源占用。
      </p>

      {node.endpoints.length === 0 ? (
        <p className="label">这个节点还没有端点。</p>
      ) : (
        <ul className="rows">
          {node.endpoints.map((ep) => (
            <li className="row" key={ep.id}>
              <div>
                <div className="row__headline">
                  <span className="row__title mono">{ep.connection_ref}</span>
                  <CopyButton value={ep.connection_ref} label="复制连接地址" />
                  {ep.state === "verified" ? (
                    <span className="badge">
                      <IconCheck size={12} />
                      已核实
                    </span>
                  ) : (
                    <span className="badge badge--warning">待核实</span>
                  )}
                </div>
                <Facts
                  rows={[
                    ["端点 ID", <CopyableValue value={ep.id} label="复制端点 ID" />],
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
                    aria-label={`移除端点 ${ep.connection_ref}`}
                    onClick={() => {
                      removeEndpoint.clear();
                      setRemovingEndpoint(ep);
                    }}
                  >
                    移除端点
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
        title="移除端点"
        description={`移除端点「${removingEndpoint?.connection_ref ?? ""}」后，这个连接地址不再指向该节点，也不会再被检查或派发使用。节点至少要保留一个入口。`}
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
        title="追加连接端点"
        subtitle="连接地址不含空白或控制字符；同一地址不能共享给两个节点。"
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
              追加端点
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
          <Field label="新的连接地址" info={CONNECTION_REF_INFO}>
            <TextInput
              aria-label="新的连接地址"
              mono
              placeholder="例如：mac-mini"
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

function CheckSection(props: {
  client: LuWuClient;
  node: NodeView;
  onChecked: () => Promise<void>;
}): JSX.Element {
  const { client, node, onChecked } = props;
  const [mode, setMode] = useState<"probe" | "self_report">("probe");
  const [endpointId, setEndpointId] = useState("");
  const [note, setNote] = useState("");
  const [selfReport, setSelfReport] = useState({ version: "", generation: "0", tools: "", note: "" });
  const [check, setCheck] = useState<NodeCheckResult | null>(null);
  const runCheck = useAction();

  const submit = async () => {
    await runCheck.run(async () => {
      const result = await client.nodeCheck(
        node.id,
        mode === "probe"
          ? {
              mode: "probe",
              ...(endpointId ? { endpoint_id: endpointId } : {}),
              ...(note.trim() ? { note: note.trim() } : {}),
            }
          : {
              mode: "self_report",
              ...(endpointId ? { endpoint_id: endpointId } : {}),
              ...(note.trim() ? { note: note.trim() } : {}),
              self_report: {
                claimed_version: selfReport.version.trim(),
                claimed_generation: Number(selfReport.generation) || 0,
                claimed_tools: parseTools(selfReport.tools),
                ...(selfReport.note.trim() ? { note: selfReport.note.trim() } : {}),
              },
            },
      );
      setCheck(result);
      await onChecked();
    });
  };

  return (
    <section className="section" aria-label="发起检查">
      <h4 className="section__title">发起检查</h4>
      <p className="label section__note">
        观测会问节点自己，是唯一能确认身份与工具可用性的来源；客户端自报只作记录，节点身份与工具可用性仍按未确认处理。
      </p>
      <div className="itemset">
        <form
          style={CHECK_GRID}
          onSubmit={(ev) => {
            ev.preventDefault();
            void submit();
          }}
        >
          <Field label="检查方式" info={CHECK_MODE_INFO}>
            <Select
              aria-label="检查方式"
              value={mode}
              onChange={(ev) => setMode(ev.target.value as "probe" | "self_report")}
            >
              <option value="probe">观测（节点自己回答）</option>
              <option value="self_report">客户端自报（不可信）</option>
            </Select>
          </Field>
          <Field label="指定端点（可选）" hint="留空则用这个节点的第一个端点" info={CHECK_ENDPOINT_INFO}>
            <Select
              aria-label="检查的端点"
              value={endpointId}
              onChange={(ev) => setEndpointId(ev.target.value)}
            >
              <option value="">默认端点</option>
              {node.endpoints.map((ep) => (
                <option key={ep.id} value={ep.id}>
                  {ep.connection_ref}
                </option>
              ))}
            </Select>
          </Field>
          <Field label="备注（可选）" info={CHECK_NOTE_INFO}>
            <TextInput
              aria-label="检查备注"
              placeholder="例如：升级后复查"
              value={note}
              onChange={(ev) => setNote(ev.target.value)}
            />
          </Field>
          {mode === "self_report" && (
            <div style={PENDING_BOX} role="note">
              <IconShieldWarning
                size={16}
                style={{ color: "var(--fact-pending)", flex: "none", marginTop: 1 }}
              />
              <span>客户端自报只作记录，不会确认节点身份或工具可用性；结论永远标为「不可信」。</span>
            </div>
          )}
          {mode === "self_report" && (
            <>
              <Field label="自报的版本" info={SELF_REPORT_VERSION_INFO}>
                <TextInput
                  aria-label="自报的版本"
                  mono
                  placeholder="例如：0.4.0"
                  value={selfReport.version}
                  onChange={(ev) => setSelfReport({ ...selfReport, version: ev.target.value })}
                />
              </Field>
              <Field label="自报的代号" info={SELF_REPORT_GENERATION_INFO}>
                <TextInput
                  aria-label="自报的代号"
                  mono
                  placeholder="例如：7"
                  value={selfReport.generation}
                  onChange={(ev) => setSelfReport({ ...selfReport, generation: ev.target.value })}
                />
              </Field>
              <Field label="自报的工具" hint="每行一个：名字:版本:可用(y/n)" info={SELF_REPORT_TOOLS_INFO}>
                <TextArea
                  aria-label="自报的工具"
                  rows={2}
                  placeholder="codex:1.2.0:y"
                  value={selfReport.tools}
                  onChange={(ev) => setSelfReport({ ...selfReport, tools: ev.target.value })}
                />
              </Field>
            </>
          )}
          <div style={{ gridColumn: "1 / -1" }}>
            <button type="submit" className="button button--primary" disabled={runCheck.busy}>
              发起检查
            </button>
          </div>
        </form>
        <Alert message={runCheck.error} />

        {check && (
          <div className="result" role="region" aria-label="检查结果">
            <div className="row__headline">
              {check.trusted ? (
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
              <span className="label">身份 {identityLabel(check.identity_state)}</span>
            </div>
            {check.note && (
              <p className="label" style={{ margin: "4px 0 0" }}>
                {check.note}
              </p>
            )}
            <CapabilityFacts capability={check.check} />
          </div>
        )}
      </div>
    </section>
  );
}

function CapabilitySection(props: { capabilities: CapabilityView[] | null }): JSX.Element {
  const { capabilities } = props;
  return (
    <section aria-label="能力快照记录">
      {capabilities === null && <p className="label loading-line">正在读取能力记录……</p>}
      {capabilities !== null && capabilities.length === 0 && (
        <p className="label">这个节点还没有能力记录。发起一次检查才会产生记录。</p>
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
    ["连接地址", <span className="mono">{capability.connection_ref}</span>],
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

/** endpointSummary 是列表项里的入口核实摘要：逐条写明待核实 / 已核实。 */
function endpointSummary(node: NodeView): string {
  if (node.endpoints.length === 0) return "还没有入口";
  return node.endpoints
    .map((ep) => `${ep.connection_ref}（${ep.state === "verified" ? "已核实" : "待核实"}）`)
    .join("、");
}

/** identityBadge 只按服务端返回的 identity_state 呈现，不自行推断已确认。 */
function identityBadge(state: string): JSX.Element {
  if (state === "confirmed") {
    return (
      <span className="badge">
        <IconCheck size={12} />
        已确认
      </span>
    );
  }
  return <span className="badge badge--warning">未确认</span>;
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

/** parseTools 把「名字:版本:可用(y/n)」逐行解析成自报工具列表。 */
function parseTools(raw: string): { name: string; version: string; available: boolean }[] {
  return raw
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter((line) => line !== "")
    .map((line) => {
      const [name = "", version = "", available = ""] = line.split(":").map((part) => part.trim());
      return { name, version, available: available.toLowerCase() === "y" };
    })
    .filter((tool) => tool.name !== "");
}

// ---------------------------------------------------------------- 托管接入

/** 打开托管接入抽屉时可以带上的初值：从已托管的连接画像或入口点进来。 */
type ManagedOpenTarget = {
  nodeId?: string;
  host?: string;
  port?: number;
  user?: string;
  credentialRef?: string;
};

type ManagedStage = "connect" | "verify" | "provision";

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

const STEP_LIST: CSSProperties = { marginBottom: 14 };
const INLINE_ACTIONS: CSSProperties = { display: "flex", gap: 8, flexWrap: "wrap", marginTop: 10 };

/**
 * ManagedAccessSection 是托管接入的记录区：已托管的连接画像与装配任务。
 * 它是只读展示加取消 / 重试，真正的接入流程在托管接入抽屉里。
 */
function ManagedAccessSection(props: {
  client: LuWuClient;
  profiles: ManagedNodeProfileView[];
  jobs: ProvisionJobView[];
  /** 当前可见的节点清单；null 表示还没读到（这时无从判断归档，先不过滤）。 */
  nodes: NodeView[] | null;
  onOpenDrawer: (target: ManagedOpenTarget) => void;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const { client, profiles, jobs, nodes, onOpenDrawer, onChanged } = props;
  const [busyJobId, setBusyJobId] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  // 节点清单是判定归档的唯一依据：默认视图里归档节点不在清单中，它的画像与任务跟着收起，
  // 打开「显示已归档」后节点回到清单里，这些行再出现并带「已归档」徽标（#86）。
  // 清单还没读到（null）时不做判断，免得把「还没读到」当成「全部归档」；
  // 节点已被彻底删掉时它的画像与任务也不在清单里，一样收起，不留在页面上当空行。
  const nodesById = useMemo(
    () => (nodes === null ? null : new Map(nodes.map((node) => [node.id, node]))),
    [nodes],
  );
  const nodeListed = (nodeId: string) => nodesById === null || nodesById.has(nodeId);
  const visibleProfiles = profiles.filter((profile) => nodeListed(profile.node_id));
  const visibleJobs = jobs.filter((job) => nodeListed(job.node_id));
  const archivedNode = (nodeId: string) => nodesById?.get(nodeId)?.archived_at != null;
  const hiddenCount = profiles.length - visibleProfiles.length + (jobs.length - visibleJobs.length);
  // 取消与重试只在这个客户端真有这两个方法时才给出按钮：缺失时不装作能取消。
  const canCancel = hasClientMethod(client, "cancelProvisionJob");
  const canRetry = hasClientMethod(client, "retryProvisionJob");
  // 更换凭据：为已托管节点轮换 SSH 凭据引用（#83）；方法缺失时不出现入口。
  const canUpdateCredential = hasClientMethod(client, "updateManagedNodeCredential");
  const [credTarget, setCredTarget] = useState<ManagedNodeProfileView | null>(null);
  const [credRef, setCredRef] = useState("");
  const credAction = useAction();

  const openCredDialog = (profile: ManagedNodeProfileView) => {
    credAction.clear();
    setCredRef(profile.credential_ref);
    setCredTarget(profile);
  };
  const closeCredDialog = () => {
    if (credAction.busy) return;
    setCredTarget(null);
    credAction.clear();
  };
  const submitCredential = () => {
    const target = credTarget;
    const ref = credRef.trim();
    if (!target || ref === "" || credAction.busy) return;
    void credAction.run(async () => {
      await client.updateManagedNodeCredential(target.node_id, ref);
      setCredTarget(null);
      await onChanged();
    });
  };

  const runJobAction = async (jobId: string, run: () => Promise<ProvisionJobView>) => {
    setBusyJobId(jobId);
    setError(null);
    try {
      await run();
      await onChanged();
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusyJobId(null);
    }
  };

  // 状态未知时的核对路径：重新向服务端读一次这个任务，再刷新列表，不猜结果。
  const recheckJob = async (jobId: string) => {
    setBusyJobId(jobId);
    setError(null);
    try {
      if (hasClientMethod(client, "getProvisionJob")) await client.getProvisionJob(jobId);
      await onChanged();
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusyJobId(null);
    }
  };

  return (
    <section className="section" aria-label="托管接入">
      <h3 className="section__title">托管接入</h3>
      <p className="label section__note">
        托管接入由中央服务用你填的 SSH 连接信息扫描主机公钥、核对后再装配受管软件。下面的连接画像与任务记录都来自服务端，界面不改写也不补默认值。
      </p>

      {visibleProfiles.length === 0 && visibleJobs.length === 0 && hiddenCount === 0 && (
        <p className="label">
          还没有托管接入的记录。点右上角「托管接入节点」：先扫描主机公钥，带外核对指纹后再装配。
        </p>
      )}

      {hiddenCount > 0 && (
        <p className="label">
          另有 {hiddenCount} 条记录所属的节点已归档，未在此列出；打开「显示已归档」可一并查看。
        </p>
      )}

      {visibleProfiles.length > 0 && (
        <ul className="rows" aria-label="托管节点">
          {visibleProfiles.map((profile) => (
            <li className="row" key={profile.node_id}>
              <div>
                <div className="row__headline">
                  <IconServer size={14} />
                  <span className="row__title mono">
                    {profile.host}:{profile.port}
                  </span>
                  <span className="badge">已托管</span>
                  {archivedNode(profile.node_id) && <span className="badge">已归档</span>}
                </div>
                <Facts
                  rows={[
                    ["节点", nodeLabelOf(nodes, profile.node_id)],
                    ["节点 ID", <CopyableValue value={profile.node_id} label="复制托管节点 ID" />],
                    ["SSH 用户", profile.user],
                    ["凭据引用", <CopyableValue value={profile.credential_ref} label="复制凭据引用" />],
                    ["主机公钥", <CopyableValue value={profile.host_key} label="复制主机公钥" />],
                  ]}
                />
              </div>
              <div className="row__actions">
                {/* 归档节点的画像只读（#88）：更换凭据与重新装配都是写入口，恢复节点后才出现。 */}
                {!archivedNode(profile.node_id) && canUpdateCredential && (
                  <button
                    type="button"
                    className="button button--sm"
                    onClick={() => openCredDialog(profile)}
                  >
                    更换凭据
                  </button>
                )}
                {!archivedNode(profile.node_id) && (
                  <button
                    type="button"
                    className="button button--sm"
                    onClick={() =>
                      onOpenDrawer({
                        nodeId: profile.node_id,
                        host: profile.host,
                        port: profile.port,
                        user: profile.user,
                        credentialRef: profile.credential_ref,
                      })
                    }
                  >
                    重新装配
                  </button>
                )}
              </div>
            </li>
          ))}
        </ul>
      )}

      {visibleJobs.length > 0 && (
        <div className="section" role="region" aria-label="托管任务">
          <h4 className="section__title">任务记录</h4>
          {visibleJobs.map((job) => (
            <ProvisionJobPanel
              key={job.id}
              job={job}
              label={`托管任务 ${job.id}`}
              archived={archivedNode(job.node_id)}
              busy={busyJobId === job.id}
              cancelLabel="取消装配"
              retryLabel="重试装配"
              onCancel={
                canCancel
                  ? () => void runJobAction(job.id, () => client.cancelProvisionJob(job.id))
                  : undefined
              }
              onRetry={
                canRetry
                  ? () => void runJobAction(job.id, () => client.retryProvisionJob(job.id))
                  : undefined
              }
              onCheck={() => void recheckJob(job.id)}
              // 状态未知的作业占着节点锁：人核对过远端结果后走取消接口把它结案。
              onResolve={
                canCancel
                  ? () => void runJobAction(job.id, () => client.cancelProvisionJob(job.id))
                  : undefined
              }
            />
          ))}
        </div>
      )}

      <Alert message={error} />

      <ModalDialog
        open={credTarget !== null}
        title="更换凭据"
        subtitle="只为这个已托管节点换一个 SSH 凭据引用；界面只发引用名，不读取也不发送任何私钥内容。"
        onClose={closeCredDialog}
        dirty={credTarget !== null && credRef !== credTarget.credential_ref}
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
    </section>
  );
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
 * ManagedPackagesSection 呈现受管软件包目录与在线拉取缓存：
 *   * 每个包一行：可用性、版本、摘要、来源（手工预置 / 在线缓存）、来源 URL 与抓取时间；
 *   * 「从 URL 下载并校验」只在客户端支持、受管层启用且不是恢复只读模式时出现；
 *   * 成功后的 reused 提示与来源都按服务端回执呈现，失败（422 / 502 / 403）把服务端说明
 *     显示在表单处，不吞掉。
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
      <h3 className="section__title">受管软件包</h3>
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
 * ManagedNodeDrawer 是托管接入的三步流程：
 *   1. 填 SSH 主机 / 端口 / 用户 / 外部密钥引用或 agent；
 *   2. 首次扫描得到主机公钥与指纹，必须带外核对并显式勾选；
 *   3. 选择新建节点并装配、或装配现有节点，再勾选受管软件。
 * 连接信息一改，上一次扫描就作废，必须重新核对——界面绝不把「扫到了」当成「核对过」。
 */
function ManagedNodeDrawer(props: {
  client: LuWuClient;
  nodes: NodeView[];
  packages: string[];
  initial: ManagedOpenTarget;
  onClose: () => void;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const { client, nodes, initial, onClose, onChanged } = props;
  const packageOptions = props.packages.length > 0 ? props.packages : MANAGED_PACKAGES_FALLBACK;

  const [form, setForm] = useState(() => ({
    host: initial.host ?? "",
    port: String(initial.port ?? 22),
    user: initial.user ?? "",
    credentialRef: initial.credentialRef ?? "",
  }));
  const [scan, setScan] = useState<ManagedNodeScanResult | null>(null);
  const [verified, setVerified] = useState(false);
  const [mode, setMode] = useState<"new" | "existing">(initial.nodeId ? "existing" : "new");
  const [existingNodeId, setExistingNodeId] = useState(initial.nodeId ?? "");
  const [nodeForm, setNodeForm] = useState<NodeForm>(() => emptyNodeForm());
  const [picked, setPicked] = useState<string[]>(() => [...packageOptions]);
  const [job, setJob] = useState<ProvisionJobView | null>(null);
  const [jobError, setJobError] = useState<string | null>(null);
  const scanAction = useAction();
  const provisionAction = useAction();
  const jobAction = useAction();
  // 托管接入抽屉的脏态（#72 P1-04）：任一输入或扫描结论偏离初始值。抽屉按需挂载，卸载即复位。
  const dirty = useDirtySnapshot({ form, scan, verified, mode, existingNodeId, nodeForm, picked });

  const portNumber = Number(form.port);
  const portValid = Number.isInteger(portNumber) && portNumber > 0 && portNumber <= 65535;
  const connectReady =
    form.host.trim() !== "" &&
    form.user.trim() !== "" &&
    form.credentialRef.trim() !== "" &&
    portValid;

  const stage: ManagedStage = job !== null ? "provision" : !scan ? "connect" : !verified ? "verify" : "provision";
  const busy = scanAction.busy || provisionAction.busy;
  const selectedPackages = packageOptions.filter((name) => picked.includes(name));

  const existingNode = nodes.find((node) => node.id === existingNodeId) ?? null;
  const existingEndpoint = existingNode?.endpoints?.[0]?.connection_ref ?? "";
  const nodeReady =
    mode === "existing"
      ? existingNodeId !== ""
      : nodeForm.displayName.trim() !== "" &&
        nodeForm.allowedRoot.trim() !== "" &&
        nodeForm.connectionRef.trim() !== "";
  const canProvision = scan !== null && verified && nodeReady && selectedPackages.length > 0;

  const updateForm = (patch: Partial<typeof form>) => {
    setForm((cur) => ({ ...cur, ...patch }));
    // 连接信息一变，上一次扫到的主机公钥就不再对应这台主机：作废，必须重新扫描核对。
    setScan(null);
    setVerified(false);
  };

  const submitScan = async () => {
    if (!connectReady) return;
    await scanAction.run(async () => {
      const result = await client.scanManagedNode({
        host: form.host.trim(),
        port: portNumber,
        user: form.user.trim(),
        credential_ref: form.credentialRef.trim(),
      });
      setScan(result);
      setVerified(false);
      // 新建节点时给一个可编辑的入口地址建议，避免留空；用户随时可以改。
      setNodeForm((cur) =>
        cur.connectionRef.trim() === ""
          ? { ...cur, connectionRef: `ssh://${form.user.trim()}@${form.host.trim()}:${portNumber}` }
          : cur,
      );
    });
  };

  const submitProvision = async () => {
    if (!scan || !verified || !canProvision) return;
    setJobError(null);
    await provisionAction.run(async () => {
      let targetNodeId = existingNodeId;
      if (mode === "new") {
        const created = await client.createNode({
          display_name: nodeForm.displayName.trim(),
          allowed_root: nodeForm.allowedRoot.trim(),
          os: nodeForm.os,
          connection_ref: nodeForm.connectionRef.trim(),
        });
        targetNodeId = created?.id ?? "";
        // 节点已经建出来了：即使后面装配失败也要刷新列表，别让人以为没建。
        await onChanged();
        if (targetNodeId === "") throw new Error("新建节点没有返回节点 ID，未发起装配。");
      }
      const next = await client.provisionNode(targetNodeId, {
        host: form.host.trim(),
        port: portNumber,
        user: form.user.trim(),
        credential_ref: form.credentialRef.trim(),
        host_key: scan.host_key,
        packages: [...selectedPackages],
      });
      setJob(next);
      await onChanged();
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

  // 状态未知时的核对路径：重新读一次这个任务；读不到就如实报错，不猜结果。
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
      if (!isProvisionJobActive(next.state)) void onChanged();
    },
    (message) => setJobError(message),
  );

  const steps: { key: ManagedStage; index: string; label: string }[] = [
    { key: "connect", index: "1", label: "连接信息" },
    { key: "verify", index: "2", label: "核对主机公钥" },
    { key: "provision", index: "3", label: "装配受管软件" },
  ];

  return (
    <Drawer
      open
      width="lg"
      title="托管接入节点"
      subtitle="先用 SSH 连接信息扫描主机公钥，带外核对指纹后再装配受管软件；界面不读取任何私钥内容。"
      onClose={busy ? () => undefined : onClose}
      dirty={dirty}
      footer={
        <button type="button" className="button button--quiet" onClick={onClose} disabled={busy}>
          关闭
        </button>
      }
    >
      <ol className="stepper" aria-label="托管接入步骤" style={STEP_LIST}>
        {steps.map((step) => (
          <li
            className="stepper__item"
            key={step.key}
            aria-current={stage === step.key ? "step" : undefined}
          >
            <span className="stepper__index">{step.index}</span>
            <span className="stepper__label">{step.label}</span>
          </li>
        ))}
      </ol>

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
            placeholder="例如：10.0.0.2，也可粘贴 ubuntu@10.0.0.2:2222"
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
        <Field label="SSH 端口" info={MANAGED_PORT_INFO}>
          <TextInput
            aria-label="SSH 端口"
            mono
            inputMode="numeric"
            placeholder="22"
            value={form.port}
            onChange={(ev) => updateForm({ port: ev.target.value })}
          />
        </Field>
        <Field label="SSH 用户" info={MANAGED_USER_INFO}>
          <TextInput
            aria-label="SSH 用户"
            mono
            placeholder="例如：ubuntu"
            value={form.user}
            onChange={(ev) => updateForm({ user: ev.target.value })}
          />
        </Field>
        <CredentialPicker
          client={client}
          mode="ssh"
          usageTarget="node"
          label="凭据引用"
          inputAriaLabel="凭据引用"
          hint="选择受管 SSH 钥匙（复制下方一键授权命令到节点执行即可免密连通），或填外部密钥名 / agent；不要粘贴私钥"
          info={MANAGED_CREDENTIAL_INFO}
          placeholder="例如：luwu-default、agent 或 deploy_key"
          value={form.credentialRef}
          onChange={(next) => updateForm({ credentialRef: next })}
          disabled={busy}
        />
        <p className="label" style={{ margin: 0 }}>
          改了主机、端口、用户或凭据引用，上一次扫描就作废，需要重新扫描并核对主机公钥。
        </p>
        <div style={INLINE_ACTIONS}>
          <button type="submit" className="button button--primary" disabled={!connectReady || busy}>
            <IconShieldWarning size={14} />
            扫描主机公钥
          </button>
        </div>
      </form>
      <Alert message={scanAction.error} />

      {scan && (
        <section className="section" aria-label="主机公钥指纹">
          <h4 className="section__title">核对主机公钥</h4>
          <div className="field__head" style={{ marginBottom: 2 }}>
            <span className="field__label">主机公钥与指纹</span>
            <InfoTip label="主机公钥" info={MANAGED_HOST_KEY_INFO} />
          </div>
          <p className="label section__note">
            这是首次扫描得到的主机公钥与指纹。请用带外渠道独立核对后再继续：界面不会自动信任这个公钥。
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
              label="我已带外核对指纹"
              checked={verified}
              onChange={setVerified}
              info={MANAGED_VERIFY_INFO}
            />
            <p className="label" style={{ margin: "6px 0 0" }}>
              未勾选之前不能发起装配：界面不把「扫描到了」当成「已经核对过」。
            </p>
          </div>
        </section>
      )}

      {scan && verified && (
        <section className="section" aria-label="装配受管软件">
          <h4 className="section__title">装配受管软件</h4>
          <p className="label section__note">
            装配会用上面核对过的连接信息与主机公钥。装配现有节点时，服务端读取该节点已登记的允许根目录与第一个连接地址。
          </p>

          <Field label="装配目标" info={MANAGED_TARGET_INFO}>
            <SegmentedTabs<"new" | "existing">
              label="装配目标"
              value={mode}
              onChange={setMode}
              options={[
                { value: "new", label: "新建节点并装配" },
                { value: "existing", label: "装配现有节点" },
              ]}
            />
            <p className="label" style={{ margin: "6px 0 0" }}>
              {mode === "new"
                ? "先按手工登记同样的字段建出节点，再对新建的节点发起装配。"
                : "复用该节点已登记的允许根目录与第一个连接地址，不新建节点。"}
            </p>
          </Field>

          {mode === "new" ? (
            <div style={CHECK_GRID}>
              <Field label="节点显示名" info={DISPLAY_NAME_INFO}>
                <TextInput
                  aria-label="节点显示名"
                  placeholder="例如：mac-mini"
                  value={nodeForm.displayName}
                  onChange={(ev) => setNodeForm({ ...nodeForm, displayName: ev.target.value })}
                />
              </Field>
              <Field label="允许的根目录" hint="绝对路径，不含 . 或 .. 段" info={ALLOWED_ROOT_INFO}>
                <TextInput
                  aria-label="允许的根目录"
                  mono
                  placeholder="例如：/srv/luwu"
                  value={nodeForm.allowedRoot}
                  onChange={(ev) => setNodeForm({ ...nodeForm, allowedRoot: ev.target.value })}
                />
              </Field>
              <Field label="操作系统" info={NODE_OS_INFO}>
                <Select
                  aria-label="操作系统"
                  value={nodeForm.os}
                  onChange={(ev) => setNodeForm({ ...nodeForm, os: ev.target.value })}
                >
                  {OS_OPTIONS.map((option) => (
                    <option key={option.value} value={option.value}>
                      {option.label}
                    </option>
                  ))}
                </Select>
              </Field>
              <Field label="连接地址" hint="新节点的第一个入口" info={MANAGED_CONNECTION_REF_INFO}>
                <TextInput
                  aria-label="连接地址"
                  mono
                  placeholder="例如：ssh://ubuntu@10.0.0.2:22"
                  value={nodeForm.connectionRef}
                  onChange={(ev) => setNodeForm({ ...nodeForm, connectionRef: ev.target.value })}
                />
              </Field>
            </div>
          ) : (
            <>
              <Field label="装配到已有节点" info={MANAGED_TARGET_INFO}>
                <Select
                  aria-label="装配到已有节点"
                  value={existingNodeId}
                  onChange={(ev) => setExistingNodeId(ev.target.value)}
                >
                  <option value="">选择节点</option>
                  {/* 归档节点不能作为装配目标（#88）：它是逻辑删除，要从候选里拿掉。 */}
                  {nodes
                    .filter((node) => node.archived_at == null)
                    .map((node) => (
                      <option key={node.id} value={node.id}>
                        {node.display_name}
                      </option>
                    ))}
                </Select>
              </Field>
              {existingNode ? (
                <Facts
                  rows={[
                    ["节点 ID", <CopyableValue value={existingNode.id} label="复制装配节点 ID" />],
                    [
                      "允许的根目录",
                      <CopyableValue
                        value={existingNode.allowed_root}
                        label="复制节点的允许根目录"
                      />,
                    ],
                    [
                      "第一个连接地址",
                      existingEndpoint ? (
                        <CopyableValue value={existingEndpoint} label="复制节点的第一个连接地址" />
                      ) : (
                        "这个节点还没有连接地址，装配会被服务端拒绝"
                      ),
                    ],
                  ]}
                />
              ) : (
                <p className="label" style={{ margin: "8px 0 0" }}>
                  还没有选择节点。
                </p>
              )}
            </>
          )}

          <FormFieldGroup label="受管软件" info={MANAGED_PACKAGE_INFO} note="提交时只带勾选的项目；一个都不选就不能提交。">
            {packageOptions.map((name) => (
              <CheckField
                key={name}
                label={packageLabel(name)}
                checked={picked.includes(name)}
                onChange={(checked) =>
                  setPicked((cur) =>
                    checked ? (cur.includes(name) ? cur : [...cur, name]) : cur.filter((item) => item !== name),
                  )
                }
              />
            ))}
          </FormFieldGroup>
          <p className="label" style={{ margin: 0 }}>
            将装配：{selectedPackages.length > 0 ? selectedPackages.join("、") : "还没有选择任何受管软件"}
          </p>

          <div style={INLINE_ACTIONS}>
            <button
              type="button"
              className="button button--primary"
              onClick={() => void submitProvision()}
              disabled={!canProvision || busy}
            >
              装配
            </button>
          </div>
        </section>
      )}
      <Alert message={provisionAction.error} />

      {job && (
        <div className="section">
          <h4 className="section__title">装配任务</h4>
          <ProvisionJobPanel
            job={job}
            label="装配步骤日志"
            // 任务所属节点归档时，抽屉里的任务卡同样只留只读路径（#89）。
            archived={nodes.some((item) => item.id === job.node_id && item.archived_at != null)}
            busy={jobAction.busy}
            cancelLabel="取消装配"
            retryLabel="重试装配"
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

/** FormFieldGroup 是带 InfoTip 的字段组：组标题旁给说明，下面放若干复选项。 */
function FormFieldGroup(props: {
  label: string;
  info: InfoContent;
  note?: string;
  children: ReactNode;
}): JSX.Element {
  return (
    <div className="field">
      <div className="field__head">
        <span className="field__label">{props.label}</span>
        <InfoTip label={props.label} info={props.info} />
      </div>
      {props.note && (
        <p className="label" style={{ margin: "2px 0 4px" }}>
          {props.note}
        </p>
      )}
      <div style={CHECK_GRID}>{props.children}</div>
    </div>
  );
}

function nodeLabelOf(nodes: NodeView[] | null, nodeId: string): string {
  const found = (nodes ?? []).find((node) => node.id === nodeId);
  return found ? found.display_name : nodeId;
}
