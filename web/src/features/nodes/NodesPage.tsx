// 节点页：节点列表与登记、追加端点、发起检查、查看能力快照。
//
// 检查的两种模式严格分开，界面也分开呈现：
//   * probe 让节点自己观测，是唯一能确认身份与工具可用性的来源；
//   * self_report 只是把人填的内容记下来，永远标为不可信，界面上不写成「已确认」。

import { useCallback, useEffect, useRef, useState } from "react";

import type { CapabilityView, LuWuClient, NodeCheckResult, NodeView } from "../../api/client";
import { Alert, Field, Facts, Select, TextArea, TextInput, describeError, formatTime, useAction } from "../ui/controls";

export type NodesPageProps = { client: LuWuClient };

const OS_OPTIONS: { value: string; label: string }[] = [
  { value: "linux", label: "Linux" },
  { value: "darwin", label: "macOS" },
  { value: "windows", label: "Windows" },
  { value: "unknown", label: "未知" },
];

export function NodesPage(props: NodesPageProps): JSX.Element {
  const { client } = props;
  const [nodes, setNodes] = useState<NodeView[] | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [form, setForm] = useState({ displayName: "", allowedRoot: "", os: "linux", connectionRef: "" });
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

  return (
    <section aria-label="节点">
      <h2 className="page__title">节点</h2>
      <p className="label page__hint">
        节点按人工登记：服务不会扫描、探测或安装任何东西。连接地址是节点的入口，同一个地址不能共享给两个节点。
      </p>

      <Alert message={loadError} />

      <form
        className="form-row"
        onSubmit={(ev) => {
          ev.preventDefault();
          if (!form.displayName.trim() || !form.allowedRoot.trim() || !form.connectionRef.trim()) return;
          void create.run(async () => {
            const node = await client.createNode({
              display_name: form.displayName.trim(),
              allowed_root: form.allowedRoot.trim(),
              os: form.os,
              connection_ref: form.connectionRef.trim(),
            });
            setForm({ displayName: "", allowedRoot: "", os: form.os, connectionRef: "" });
            await refresh();
            setSelectedId(node.id);
          });
        }}
      >
        <Field label="显示名">
          <TextInput
            aria-label="节点显示名"
            value={form.displayName}
            onChange={(ev) => setForm({ ...form, displayName: ev.target.value })}
          />
        </Field>
        <Field label="允许的根目录" hint="绝对路径，不含 . 或 .. 段">
          <TextInput
            aria-label="允许的根目录"
            mono
            value={form.allowedRoot}
            onChange={(ev) => setForm({ ...form, allowedRoot: ev.target.value })}
          />
        </Field>
        <Field label="操作系统">
          <Select aria-label="操作系统" value={form.os} onChange={(ev) => setForm({ ...form, os: ev.target.value })}>
            {OS_OPTIONS.map((option) => (
              <option key={option.value} value={option.value}>
                {option.label}
              </option>
            ))}
          </Select>
        </Field>
        <Field label="连接地址" hint="不含空白或控制字符">
          <TextInput
            aria-label="连接地址"
            mono
            value={form.connectionRef}
            onChange={(ev) => setForm({ ...form, connectionRef: ev.target.value })}
          />
        </Field>
        <button type="submit" className="button button--primary" disabled={create.busy}>
          登记节点
        </button>
      </form>
      <Alert message={create.error} />

      {nodes === null && <p className="label">正在读取节点……</p>}

      {nodes !== null && nodes.length === 0 && (
        <div className="empty">
          <strong>还没有节点</strong>
          先登记一个节点和它的第一个入口，再发起检查看它能确认什么。
        </div>
      )}

      {nodes !== null && nodes.length > 0 && (
        <ul className="rows">
          {nodes.map((node) => (
            <li className="row" key={node.id}>
              <div>
                <div className="row__headline">
                  <span className="row__title">{node.display_name}</span>
                  <span className="label">{identityLabel(node.identity_state)}</span>
                  <span className="label mono">修订 {node.revision}</span>
                </div>
                <Facts
                  rows={[
                    ["操作系统", node.os],
                    ["允许的根目录", <span className="mono">{node.allowed_root}</span>],
                    [
                      "入口",
                      node.endpoints.length === 0
                        ? "还没有入口"
                        : node.endpoints
                            .map((ep) => `${ep.connection_ref}（${ep.state === "verified" ? "已核实" : "待核实"}）`)
                            .join("、"),
                    ],
                    ["可信能力快照", node.trusted_capability_snapshot_id ? <span className="mono">{node.trusted_capability_snapshot_id}</span> : "还没有"],
                  ]}
                />
              </div>
              <div className="row__actions">
                <button
                  type="button"
                  className="button"
                  onClick={() => setSelectedId(node.id)}
                  aria-current={selectedId === node.id ? "true" : undefined}
                >
                  查看节点
                </button>
              </div>
            </li>
          ))}
        </ul>
      )}

      {selected && <NodeDetail client={client} node={selected} onChanged={refresh} />}
    </section>
  );
}

function NodeDetail(props: {
  client: LuWuClient;
  node: NodeView;
  onChanged: () => Promise<void>;
}): JSX.Element {
  const { client, node, onChanged } = props;
  const [endpointRef, setEndpointRef] = useState("");
  const [capabilities, setCapabilities] = useState<CapabilityView[] | null>(null);
  const [check, setCheck] = useState<NodeCheckResult | null>(null);
  const [mode, setMode] = useState<"probe" | "self_report">("probe");
  const [endpointId, setEndpointId] = useState("");
  const [note, setNote] = useState("");
  const [selfReport, setSelfReport] = useState({ version: "", generation: "0", tools: "", note: "" });
  const [error, setError] = useState<string | null>(null);
  const addEndpoint = useAction();
  const runCheck = useAction();
  const loadRef = useRef(0);

  const loadCapabilities = useCallback(async () => {
    const ticket = ++loadRef.current;
    setError(null);
    try {
      const list = await client.listNodeCapabilities(node.id);
      if (ticket !== loadRef.current) return;
      setCapabilities(list);
    } catch (err) {
      if (ticket !== loadRef.current) return;
      setError(describeError(err));
    }
  }, [client, node.id]);

  useEffect(() => {
    setCapabilities(null);
    setCheck(null);
    void loadCapabilities();
    return () => {
      loadRef.current += 1;
    };
  }, [loadCapabilities]);

  return (
    <div className="panel" aria-label={`节点 ${node.display_name}`}>
      <h3 className="panel__title">{node.display_name}</h3>
      <Facts
        rows={[
          ["节点 ID", <span className="mono">{node.id}</span>],
          ["身份", identityLabel(node.identity_state)],
          ["操作系统", node.os],
          ["允许的根目录", <span className="mono">{node.allowed_root}</span>],
        ]}
      />
      <Alert message={error} />

      <section className="section" aria-label="端点">
        <h4 className="section__title">端点</h4>
        <p className="label section__note">
          追加的入口与已有入口共享这个节点的身份、路径保护与资源占用。
        </p>
        <form
          className="form-row"
          onSubmit={(ev) => {
            ev.preventDefault();
            if (!endpointRef.trim()) return;
            void addEndpoint.run(async () => {
              await client.addNodeEndpoint(node.id, endpointRef.trim());
              setEndpointRef("");
              await onChanged();
            });
          }}
        >
          <Field label="新的连接地址">
            <TextInput
              aria-label="新的连接地址"
              mono
              value={endpointRef}
              onChange={(ev) => setEndpointRef(ev.target.value)}
            />
          </Field>
          <button type="submit" className="button" disabled={addEndpoint.busy}>
            追加端点
          </button>
        </form>
        <Alert message={addEndpoint.error} />
        {node.endpoints.length === 0 ? (
          <p className="label">这个节点还没有端点。</p>
        ) : (
          <ul className="rows">
            {node.endpoints.map((ep) => (
              <li className="row" key={ep.id}>
                <div>
                  <div className="row__headline">
                    <span className="row__title mono">{ep.connection_ref}</span>
                    <span className="label">{ep.state === "verified" ? "已核实" : "待核实"}</span>
                  </div>
                  <Facts
                    rows={[
                      ["端点 ID", <span className="mono">{ep.id}</span>],
                      ["身份依据", ep.identity_evidence_ref ? <span className="mono">{ep.identity_evidence_ref}</span> : "—"],
                      ["核实时间", formatTime(ep.verified_at)],
                    ]}
                  />
                </div>
              </li>
            ))}
          </ul>
        )}
      </section>

      <section className="section" aria-label="发起检查">
        <h4 className="section__title">发起检查</h4>
        <p className="label section__note">
          观测会问节点自己，是唯一能确认身份与工具可用性的来源；客户端自报只作记录，节点身份与工具可用性仍按未确认处理。
        </p>
        <form
          className="form-row"
          onSubmit={(ev) => {
            ev.preventDefault();
            void runCheck.run(async () => {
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
              await loadCapabilities();
              await onChanged();
            });
          }}
        >
          <Field label="检查方式">
            <Select aria-label="检查方式" value={mode} onChange={(ev) => setMode(ev.target.value as "probe" | "self_report")}>
              <option value="probe">观测（节点自己回答）</option>
              <option value="self_report">客户端自报（不可信）</option>
            </Select>
          </Field>
          <Field label="指定端点（可选）" hint="留空则用这个节点的第一个端点">
            <Select aria-label="检查的端点" value={endpointId} onChange={(ev) => setEndpointId(ev.target.value)}>
              <option value="">默认端点</option>
              {node.endpoints.map((ep) => (
                <option key={ep.id} value={ep.id}>
                  {ep.connection_ref}
                </option>
              ))}
            </Select>
          </Field>
          <Field label="备注（可选）">
            <TextInput aria-label="检查备注" value={note} onChange={(ev) => setNote(ev.target.value)} />
          </Field>
          {mode === "self_report" && (
            <>
              <Field label="自报的版本">
                <TextInput
                  aria-label="自报的版本"
                  mono
                  value={selfReport.version}
                  onChange={(ev) => setSelfReport({ ...selfReport, version: ev.target.value })}
                />
              </Field>
              <Field label="自报的代号">
                <TextInput
                  aria-label="自报的代号"
                  mono
                  value={selfReport.generation}
                  onChange={(ev) => setSelfReport({ ...selfReport, generation: ev.target.value })}
                />
              </Field>
              <Field label="自报的工具" hint="每行一个：名字:版本:可用(y/n)">
                <TextArea
                  aria-label="自报的工具"
                  rows={2}
                  value={selfReport.tools}
                  onChange={(ev) => setSelfReport({ ...selfReport, tools: ev.target.value })}
                />
              </Field>
            </>
          )}
          <button type="submit" className="button" disabled={runCheck.busy}>
            发起检查
          </button>
        </form>
        <Alert message={runCheck.error} />

        {check && (
          <div className="result" aria-label="检查结果">
            <p className="result__headline">
              {check.trusted ? "节点观测（可信）" : "客户端自报（不可信）"} · 身份 {identityLabel(check.identity_state)}
            </p>
            {check.note && <p className="label">{check.note}</p>}
            <CapabilityFacts capability={check.check} />
          </div>
        )}
      </section>

      <section className="section" aria-label="能力">
        <h4 className="section__title">能力</h4>
        {capabilities === null && <p className="label">正在读取能力记录……</p>}
        {capabilities !== null && capabilities.length === 0 && (
          <p className="label">这个节点还没有能力记录。发起一次检查才会产生记录。</p>
        )}
        {capabilities !== null && capabilities.length > 0 && (
          <ul className="rows">
            {capabilities.map((cap) => (
              <li className="row" key={cap.id}>
                <div>
                  <div className="row__headline">
                    <span className="row__title">{cap.trusted ? "节点观测" : "客户端自报"}</span>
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
    </div>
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
                .map((tool) => `${tool.name}${tool.version ? ` ${tool.version}` : ""}：${tool.available ? "可用" : "不可用"}`)
                .join("；"),
        ],
        ["记录时间", formatTime(capability.recorded_at)],
      ]}
    />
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
