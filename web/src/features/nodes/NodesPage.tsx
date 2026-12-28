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

import type { CapabilityView, LuWuClient, NodeCheckResult, NodeView } from "../../api/client";
import {
  Alert,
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
import {
  IconAlertTriangle,
  IconCheck,
  IconEye,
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
const TRUSTED_BADGE: CSSProperties = {
  borderColor: "var(--fact-ok)",
  background: "var(--fact-ok-soft)",
  color: "var(--fact-ok)",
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

export function NodesPage(props: NodesPageProps): JSX.Element {
  const { client } = props;
  const [nodes, setNodes] = useState<NodeView[] | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [filter, setFilter] = useState("");
  const [registering, setRegistering] = useState(false);
  const [form, setForm] = useState<NodeForm>(() => emptyNodeForm());
  const create = useAction();

  const refresh = useCallback(async () => {
    try {
      const list = await client.listNodes();
      setNodes(list);
      setLoadError(null);
    } catch (err) {
      setLoadError(describeError(err));
    }
  }, [client]);

  useEffect(() => {
    void refresh();
  }, [refresh]);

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
    setForm((cur) => emptyNodeForm(cur.os));
    setRegistering(true);
  };
  const closeRegister = () => {
    if (create.busy) return;
    setRegistering(false);
    create.clear();
  };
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
            节点按人工登记：服务不会扫描、探测或安装任何东西。连接地址是节点的入口，同一个地址不能共享给两个节点。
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
          <button type="button" className="button button--primary" onClick={openRegister}>
            <IconPlus size={14} />
            登记节点
          </button>
        </div>
      </div>

      <Alert message={loadError} />

      {nodes === null && !loadError && <p className="label">正在读取节点……</p>}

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
    </section>
  );
}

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
            <span className="badge">修订 {node.revision}</span>
          </div>
        </div>
      </div>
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
            <EndpointSection client={client} node={node} onChanged={onChanged} />
            <CheckSection client={client} node={node} onChecked={onChecked} />
          </>
        )}
        {tab === "capabilities" && <CapabilitySection capabilities={capabilities} />}
      </div>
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

  const openDialog = () => {
    addEndpoint.clear();
    setEndpointRef("");
    setOpen(true);
  };
  const closeDialog = () => {
    if (addEndpoint.busy) return;
    setOpen(false);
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

  return (
    <section className="section" aria-label="端点">
      <div className="panel__head">
        <h4 className="section__title">端点</h4>
        <button type="button" className="button button--sm" onClick={openDialog}>
          <IconPlus size={14} />
          追加端点
        </button>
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
            </li>
          ))}
        </ul>
      )}

      <ModalDialog
        open={open}
        title="追加连接端点"
        subtitle="连接地址不含空白或控制字符；同一地址不能共享给两个节点。"
        onClose={closeDialog}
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
          <div className="result" aria-label="检查结果">
            <div className="row__headline">
              {check.trusted ? (
                <span className="badge" style={TRUSTED_BADGE}>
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
      {capabilities === null && <p className="label">正在读取能力记录……</p>}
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
                    <span className="badge" style={TRUSTED_BADGE}>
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
  return (
    <Facts
      rows={[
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
        ["记录时间", formatTime(capability.recorded_at)],
      ]}
    />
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
