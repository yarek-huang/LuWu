// 人工验收面板：读取验收视图（带 review_token）、通过或打回、显式重开；
// 并在同一张卡片里完成候选版本清单装配、节点可用性核查、验收证据登记与证据冲突裁决（#67）。
//
// 口径与后端一致：
//   * 通过必须带上验收视图的 review_token，视图一变服务端就要求重读；
//   * 打回要说明原因，重开也要说明原因，旧快照保留不删；
//   * 只有把全部必需项判定的状态摆在同一张卡片里，人才能看出「能不能通过」；
//   * 候选版本不会因新交付静默自动切换：review_due 的候选必须由人重新确认；
//   * 证据冲突解决不等于强制通过：裁决之后仍需要当前有效的通过证据。

import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from "react";

import type {
  AcceptanceInputSuggestionView,
  AcceptanceItemVerdictView,
  AcceptanceReviewView,
  AvailabilityCheckView,
  BlockerView,
  CandidateSetInput,
  CandidateView,
  DeliveryView,
  EvidenceConflictView,
  EvidenceInput,
  EvidenceSummaryView,
  LuWuClient,
  MaterialView,
  NodeView,
  RepositoryView,
  TaskView,
} from "../../api/client";
import {
  Alert,
  CheckField,
  CopyButton,
  Drawer,
  Facts,
  Field,
  InfoTip,
  ModalDialog,
  Select,
  TextArea,
  TextInput,
  describeError,
  formatTime,
  pushToast,
  useAction,
} from "../ui/controls";
import { useBusinessEvents } from "../events/eventBus";
import { BlockerList, type BlockerAction } from "./AssignmentPanel";

/** 任务里某次运行工作树上的已知提交：给「从 Run 带入」用，不新增任何后端接口（#98）。 */
export type RunHeadOption = {
  run_id: string;
  assignment_id?: string;
  attempt_no?: number;
  repo_id?: string;
  branch?: string;
  head_oid: string;
  active?: boolean;
};

/** runHeadLabel 把一次运行工作树的提交写成一个选项：运行 ID、分支与 OID 摘要。 */
export function runHeadLabel(head: RunHeadOption): string {
  const parts = [head.run_id];
  if (typeof head.attempt_no === "number") parts.push(`第 ${head.attempt_no} 次尝试`);
  if (head.branch) parts.push(head.branch);
  parts.push(shortOid(head.head_oid));
  if (head.active) parts.push("仍占用");
  return parts.join(" · ");
}

export type AcceptancePanelProps = {
  client: LuWuClient;
  taskId: string;
  taskRevision: number;
  taskState: string;
  /**
   * 所属任务是否已归档（统一判据：state === "archived" || archived_at != null，#89）。
   * 传了就以它为准，没传时退回验收视图里的任务状态。
   */
  taskArchived?: boolean;
  /** 所属项目是否已归档：归档项目下的既有任务同样只读（#89）。 */
  projectArchived?: boolean;
  /** 写动作之后刷新任务（修订与状态会变）。 */
  onChanged: () => Promise<void>;
  /** 可选上下文：未传时组件按能力守卫静默读取，失败一律降级为空。 */
  task?: TaskView;
  repositories?: RepositoryView[];
  materials?: MaterialView[];
  nodes?: NodeView[];
  /** 可选：从验收阻塞一键回到分工推进页签复核交付（由 TaskWorkbench 提供）。 */
  onGoAssignments?: () => void;
};

// ------------------------------------------------------------------ 枚举口径

/**
 * useDirtySnapshot 记录组件挂载时的表单快照：当前快照与它不一致即 dirty（#72 P1-04）。
 * 候选清单 / 可用性 / 证据登记 / 冲突裁决四个抽屉与弹窗按需挂载（open 才渲染），
 * 卸载即复位，所以这里的「初始快照」就是每次打开时的初始值。
 */
function useDirtySnapshot(snapshot: unknown): boolean {
  const initial = useRef<string | null>(null);
  const serialized = JSON.stringify(snapshot);
  if (initial.current === null) initial.current = serialized;
  return serialized !== initial.current;
}

/** 验证方式的中文文案：新建任务、编辑任务与验收面板共用同一套词表（#72 / P2-05）。 */
export const VERIFICATION_METHOD_LABELS: Record<string, string> = {
  automated_test: "自动化测试",
  manual_test: "人工测试",
  manual_review: "人工评审",
  mixed: "混合验证",
};

const SOURCE_KIND_LABELS: Record<string, string> = {
  automation_run: "自动化运行报告",
  human_execution: "人工执行记录",
  human_review: "人工评审记录",
  mixed: "混合来源",
};

/**
 * 验证方式 → 可选的证据来源（与后端 validateEvidenceShape 的兼容矩阵一致）：
 *   automated_test ↔ automation_run
 *   manual_test    ↔ human_execution
 *   manual_review  ↔ human_review
 *   mixed          ↔ automation_run | human_execution | human_review | mixed
 */
const SOURCE_KINDS_BY_METHOD: Record<string, string[]> = {
  automated_test: ["automation_run"],
  manual_test: ["human_execution"],
  manual_review: ["human_review"],
  mixed: ["automation_run", "human_execution", "human_review", "mixed"],
};

const RESULT_LABELS: Record<string, string> = {
  pass: "通过",
  fail: "失败",
  incomplete: "未完成",
};

const VALIDITY_LABELS: Record<string, string> = {
  current: "当前有效",
  stale: "已过期",
  unverified: "未核实",
};

const ORIGIN_LABELS: Record<string, string> = {
  direct_delivery: "直接交付",
  manual_integration: "人工集成",
  bot_integration: "Bot 集成",
};

const ADOPTION_LABELS: Record<string, string> = {
  full: "完全采纳",
  partial: "部分采纳",
};

const AVAILABILITY_METHOD_OPTIONS: { value: string; label: string; source: string }[] = [
  { value: "node_git_cat_file", label: "节点观测 · git cat-file 检查提交", source: "node_observed" },
  { value: "operator_attestation", label: "运维核实 · 人工确认节点上存在该提交", source: "node_observed" },
  { value: "client_claim", label: "客户端自报 · 仅记录，不能作为可用性证据", source: "client_report" },
];

const AVAILABILITY_RESULT_OPTIONS: { value: string; label: string }[] = [
  { value: "available", label: "可取得（available）" },
  { value: "blocked", label: "不可取得（blocked）" },
  { value: "unknown", label: "未知（unknown）" },
];

const CONFLICT_DECISION_OPTIONS: { value: string; label: string }[] = [
  { value: "superseded_by_retest", label: "以复测证据替代" },
  { value: "environment_issue", label: "环境问题导致" },
  { value: "report_no_longer_applicable", label: "旧报告不再适用" },
];

function verificationMethodLabel(method: string | undefined): string {
  if (!method) return "未注明";
  return VERIFICATION_METHOD_LABELS[method] ?? method;
}

function sourceKindLabel(kind: string): string {
  return SOURCE_KIND_LABELS[kind] ?? kind;
}

function resultLabel(result: string): string {
  return RESULT_LABELS[result] ?? result;
}

function validityLabel(validity: string): string {
  return VALIDITY_LABELS[validity] ?? validity;
}

function originLabel(origin: string): string {
  return ORIGIN_LABELS[origin] ?? origin;
}

function adoptionLabel(adoption: string): string {
  return ADOPTION_LABELS[adoption] ?? adoption;
}

function availabilitySourceOf(method: string): string {
  const found = AVAILABILITY_METHOD_OPTIONS.find((option) => option.value === method);
  return found?.source ?? (method === "client_claim" ? "client_report" : "node_observed");
}

function shortOid(oid: string): string {
  return oid.length > 12 ? `${oid.slice(0, 12)}…` : oid;
}

/** availabilityCheckOptionLabel 把一条可用性检查摘要成下拉选项：对象、目标节点、OID、结果与时间。 */
function availabilityCheckOptionLabel(check: AvailabilityCheckView): string {
  const objectId = check.candidate_id ?? check.delivery_id ?? "—";
  const result = AVAILABILITY_RESULT_OPTIONS.find((option) => option.value === check.result)?.label ?? check.result;
  const proof = check.proves_availability ? "可作为证据" : "不能作为证据";
  return `${check.id} · 对象 ${objectId} · 节点 ${check.target_node_id} · ${check.commit_algorithm} ${shortOid(check.commit_oid)} · ${result} · ${formatTime(check.checked_at)} · ${proof}`;
}

// ------------------------------------------------------------------- 主面板

export function AcceptancePanel(props: AcceptancePanelProps): JSX.Element {
  const { client, taskId, taskRevision, taskState, onChanged } = props;
  const { task: propTask, repositories: propRepositories, materials: propMaterials, nodes: propNodes } = props;
  const onGoAssignments = props.onGoAssignments;

  const [view, setView] = useState<AcceptanceReviewView | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [reason, setReason] = useState("");
  const [reopenReason, setReopenReason] = useState("");
  const [decision, setDecision] = useState<string | null>(null);
  const accept = useAction();
  const reopen = useAction();

  // ---- 可选上下文：父组件未传时按能力守卫静默补齐，任何失败都降级为空 ----
  const [loadedTask, setLoadedTask] = useState<TaskView | null>(null);
  const [loadedRepositories, setLoadedRepositories] = useState<RepositoryView[] | null>(null);
  const [loadedMaterials, setLoadedMaterials] = useState<MaterialView[] | null>(null);
  const [loadedNodes, setLoadedNodes] = useState<NodeView[] | null>(null);
  const [deliveries, setDeliveries] = useState<DeliveryView[]>([]);
  // 任务里各次运行工作树上已知的提交（免手抄 OID，从 Run 带入用）。
  const [runHeads, setRunHeads] = useState<RunHeadOption[]>([]);

  useEffect(() => {
    let alive = true;
    setLoadedTask(propTask ?? null);
    setDeliveries([]);
    setRunHeads([]);
    void (async () => {
      let resolvedTask: TaskView | null = propTask ?? null;
      if (!resolvedTask) {
        try {
          const fetched = typeof client.getTask === "function" ? await client.getTask(taskId) : null;
          if (fetched) resolvedTask = fetched;
        } catch {
          resolvedTask = null;
        }
      }
      if (!alive) return;
      setLoadedTask(resolvedTask);

      const projectId = resolvedTask?.project_id;
      if (projectId && !propRepositories && typeof client.listRepositories === "function") {
        try {
          const list = await client.listRepositories(projectId);
          if (alive) setLoadedRepositories(Array.isArray(list) ? list : []);
        } catch {
          // 降级为空：候选条目退回手工填写仓库 ID。
        }
      }
      if (projectId && !propMaterials && typeof client.listMaterials === "function") {
        try {
          const list = await client.listMaterials(projectId);
          if (alive) setLoadedMaterials(Array.isArray(list) ? list : []);
        } catch {
          // 降级为空：材料输入退回手工填写材料 ID。
        }
      }
      if (!propNodes && typeof client.listNodes === "function") {
        try {
          const list = await client.listNodes();
          if (alive) setLoadedNodes(Array.isArray(list) ? list : []);
        } catch {
          // 降级为空：目标节点退回手工填写。
        }
      }
      if (resolvedTask && typeof client.getAssignment === "function") {
        const collected: DeliveryView[] = [];
        const heads: RunHeadOption[] = [];
        for (const assignment of resolvedTask.assignments ?? []) {
          try {
            const detail = await client.getAssignment(assignment.id);
            for (const delivery of detail?.deliveries ?? []) collected.push(delivery);
            // 运行工作树上的最新提交：只用既有的 getAssignment + getRun 读取，不新增接口（#98）。
            for (const summary of detail?.runs ?? []) {
              if (typeof client.getRun !== "function") break;
              try {
                const run = await client.getRun(summary.run_id);
                const oid = run?.worktree?.head_oid?.trim() ?? "";
                if (oid === "") continue;
                heads.push({
                  run_id: run.run_id,
                  ...(run.assignment_id ? { assignment_id: run.assignment_id } : {}),
                  ...(typeof run.attempt_no === "number" ? { attempt_no: run.attempt_no } : {}),
                  ...(run.repo_id ? { repo_id: run.repo_id } : {}),
                  ...(run.worktree?.branch ? { branch: run.worktree.branch } : {}),
                  head_oid: oid,
                  active: run.active,
                });
              } catch {
                // 单条运行的读取失败不影响其他带入项。
              }
              if (!alive) break;
            }
          } catch {
            // 某条分工读取失败不影响其他分工的交付汇总。
          }
        }
        if (alive) {
          setDeliveries(collected);
          setRunHeads(heads);
        }
      }
    })();
    return () => {
      alive = false;
    };
  }, [client, taskId, propTask, propRepositories, propMaterials, propNodes]);

  const task = propTask ?? loadedTask;
  const repositories = propRepositories ?? loadedRepositories ?? [];
  const materials = propMaterials ?? loadedMaterials ?? [];
  const nodes = propNodes ?? loadedNodes ?? [];

  // ---- 新交互层（#67） ----
  const [candidateDrawerOpen, setCandidateDrawerOpen] = useState(false);
  const [availabilityTarget, setAvailabilityTarget] = useState<CandidateView | null>(null);
  const [evidenceDrawerOpen, setEvidenceDrawerOpen] = useState(false);
  const [conflictTarget, setConflictTarget] = useState<EvidenceConflictView | null>(null);
  const [availabilityChecks, setAvailabilityChecks] = useState<Record<string, AvailabilityCheckView>>({});

  const refresh = useCallback(async () => {
    try {
      const loaded = await client.acceptanceReview(taskId);
      setView(loaded);
      setLoadError(null);
    } catch (err) {
      setLoadError(describeError(err));
    }
  }, [client, taskId]);

  useEffect(() => {
    setView(null);
    setDecision(null);
    void refresh();
  }, [refresh]);

  // 事件流（#98）：task / evidence / 冲突 / 验收类事件到达、且属于当前任务时重读验收视图，
  // 免得通过令牌（review_token）在服务端已变更后静默过期。事件不带任务归属时不猜，跳过。
  useBusinessEvents(
    (batch) => {
      const relevant =
        batch.events.length === 0 ||
        batch.events.some((event) => {
          if (event.object_id === taskId) return true;
          const payload = event.payload ?? {};
          return payload.task_id === taskId;
        });
      if (relevant) void refresh();
    },
    ["task.", "evidence.", "conflict.", "acceptance.", "candidate_set.", "delivery."],
  );

  // 任务修订变了（写动作或事件刷新之后）：验收视图的令牌可能随之过期，静默重读一次取新令牌。
  const viewRevisionRef = useRef<{ taskRevision: number; token: string } | null>(null);
  viewRevisionRef.current = view ? { taskRevision: view.task_revision, token: view.review_token } : null;
  useEffect(() => {
    const current = viewRevisionRef.current;
    if (current && current.taskRevision !== taskRevision) void refresh();
  }, [taskRevision, refresh]);

  const itemMeta = useMemo(() => {
    const map = new Map<string, TaskView["acceptance_items"][number]>();
    for (const item of task?.acceptance_items ?? []) map.set(item.item_id, item);
    return map;
  }, [task]);

  const repoLabel = useCallback(
    (repoId: string) => repositories.find((repo) => repo.id === repoId)?.logical_key ?? repoId,
    [repositories],
  );
  const materialLabel = useCallback(
    (materialId: string) => materials.find((material) => material.id === materialId)?.name ?? materialId,
    [materials],
  );
  const itemLabel = useCallback(
    (itemId: string) => {
      const meta = itemMeta.get(itemId);
      return meta ? `${meta.stable_key} · ${meta.text}` : itemId;
    },
    [itemMeta],
  );

  const review = view?.review;
  const effectiveState = view?.task_state ?? taskState;
  const candidates = view?.candidates ?? [];
  const evidenceList = view?.evidence ?? [];
  const openConflicts = view?.open_conflicts ?? [];
  // 可用性检查下选项（#98）：验收视图带回的检查 + 本次会话刚记录过的检查，按 id 去重。
  const availabilityCheckOptions = useMemo<AvailabilityCheckView[]>(() => {
    const byId = new Map<string, AvailabilityCheckView>();
    for (const check of view?.availability_checks ?? []) byId.set(check.id, check);
    for (const check of Object.values(availabilityChecks)) if (!byId.has(check.id)) byId.set(check.id, check);
    return [...byId.values()];
  }, [view, availabilityChecks]);
  // 归档任务 = 逻辑删除（#88）：验收视图只读，通过 / 打回 / 重开 / 证据 / 候选版本 / 冲突裁决都收起。
  // 归档判据统一用父组件传下来的布尔（state === "archived" || archived_at != null，#89），
  // 没传时才退回验收视图里的任务状态；归档项目下的既有任务同样只读。
  const archivedTask = props.taskArchived ?? effectiveState === "archived";
  const projectArchived = props.projectArchived === true;
  /** writesClosed：任务或它的项目已归档时，验收只留只读与查看。 */
  const writesClosed = archivedTask || projectArchived;
  const canAssembleCandidates =
    typeof client.createCandidateSet === "function" &&
    effectiveState !== "accepted" &&
    !writesClosed;
  const canCreateEvidence = typeof client.createEvidence === "function" && !writesClosed;
  const canCheckAvailability =
    typeof client.checkCandidateAvailability === "function" && !writesClosed;
  const canReviewConflict =
    typeof client.reviewEvidenceConflict === "function" && !writesClosed;
  /** canDecideAcceptance：验收通过与打回都是写入口，归档任务下不出现（#88）。 */
  const canDecideAcceptance = !writesClosed;
  const currentRevision = view?.task_revision ?? taskRevision;

  // 未决冲突区的锚点：「去裁决冲突」把焦点落到冲突区的第一个可操作控件上。
  const conflictSectionRef = useRef<HTMLElement | null>(null);
  const focusConflicts = useCallback(() => {
    const section = conflictSectionRef.current;
    if (!section) return;
    if (typeof section.scrollIntoView === "function") {
      try {
        section.scrollIntoView({ block: "start" });
      } catch {
        // 测试环境或不支持滚动参数时忽略，仍把焦点移过去。
      }
    }
    const target =
      typeof section.querySelector === "function"
        ? section.querySelector<HTMLElement>("button, [href], input, select, textarea, [tabindex]")
        : null;
    if (target && typeof target.focus === "function") target.focus();
  }, []);

  /**
   * 可行动阻塞：只为真实存在的验收阻塞码给出就地修复入口；未知码不给动作。
   * 对应的抽屉 / 页签都已在 #67 落地，这里只是把入口挪到阻塞项旁边。
   */
  const acceptanceActions = useCallback(
    (blocker: BlockerView): BlockerAction[] => {
      // 归档 = 逻辑删除（#88 / #89）：阻塞项旁的入口（含「去裁决冲突」「去复核交付」）都是写入口，
      // 任务或它的项目归档后一个都不给，与 AssignmentPanel 的 blockerActions 口径一致。
      if (writesClosed) return [];
      switch (blocker.code) {
        case "MISSING_REPO_CANDIDATE":
          return canAssembleCandidates
            ? [{ label: "装配候选版本清单", onClick: () => setCandidateDrawerOpen(true) }]
            : [];
        case "MISSING_EVIDENCE":
        case "EVIDENCE_STALE":
        case "EVIDENCE_FAILED":
        case "EVIDENCE_UNVERIFIED":
          return canCreateEvidence ? [{ label: "登记验收证据", onClick: () => setEvidenceDrawerOpen(true) }] : [];
        case "EVIDENCE_CONFLICT":
          return [{ label: "去裁决冲突", onClick: focusConflicts }];
        case "ASSIGNMENT_DELIVERY_NOT_CONFIRMED": {
          const go = onGoAssignments;
          return go ? [{ label: "去复核交付", onClick: go }] : [];
        }
        default:
          return [];
      }
    },
    [canAssembleCandidates, canCreateEvidence, focusConflicts, onGoAssignments, writesClosed],
  );

  return (
    <section className="section" aria-label="验收">
      <h4 className="section__title">人工验收</h4>
      <p className="label section__note">
        通过要带上这份验收视图的令牌：条件未满足或视图已变化，服务端都会拒绝，不会替人放行。
      </p>
      <Alert message={loadError} />

      {view === null && <p className="label loading-line">正在读取验收视图……</p>}

      {view && review && (
        <div className="result" role="region" aria-label="验收视图">
          <p
            className="result__headline"
            style={{
              display: "flex",
              alignItems: "center",
              gap: 6,
              color: review.acceptable ? "var(--fact-ok)" : "var(--fact-blocked)",
            }}
          >
            <span className={`tick tick--${review.acceptable ? "ok" : "blocked"}`} aria-hidden="true" />
            {review.acceptable ? "验收条件已满足" : "仍有阻塞，不能通过"}
            <span className="label" style={{ fontWeight: 400, marginLeft: 4 }}>
              · 任务状态 {taskStateLabel(view.task_state)}
            </span>
          </p>
          <Facts
            rows={[
              [
                "验收令牌",
                <span className="entity-chip-group">
                  <span className="mono">{view.review_token}</span>
                  <InfoTip
                    label="验收令牌"
                    info="当前验收视图的 review_token；验收通过必须带上它，视图一变服务端会要求重新读取验收视图。"
                  />
                </span>,
              ],
              ["任务修订", <span className="mono">{view.task_revision}</span>],
              ["范围修订", <span className="mono">{review.scope_revision}</span>],
              ["候选集修订", <span className="mono">{review.candidate_set_revision}</span>],
              ["已留快照", <span className="mono">{view.snapshots.count}</span>],
              ["过期证据", review.stale_evidence_ids.length > 0 ? review.stale_evidence_ids.join("、") : "无"],
            ]}
          />
          <BlockerList blockers={review.blockers} actions={acceptanceActions} />
          {review.changed_inputs.length > 0 && (
            <ul className="blockers" aria-label="变化的输入">
              {review.changed_inputs.map((input, index) => (
                <li key={`${input.item_id ?? input.repo_id ?? input.material_id ?? "input"}-${index}`}>
                  <span className="label">输入变化</span> {input.reason}（{input.before} → {input.after}）
                </li>
              ))}
            </ul>
          )}
          {review.items.length > 0 && (
            <ul className="items" aria-label="验收项判定">
              {review.items.map((item) => {
                const meta = itemMeta.get(item.item_id);
                const missingRepos = item.missing_repos ?? [];
                return (
                  <li className="items__row" key={item.item_id}>
                    <span className={`tick tick--${item.satisfied ? "ok" : "blocked"}`} aria-hidden="true" />
                    <span className="items__text">
                      {meta ? (
                        <>
                          <span className="badge mono">{meta.stable_key}</span>{" "}
                          <span>{meta.text}</span>
                        </>
                      ) : (
                        <span className="mono">{item.item_id}</span>
                      )}
                      <br />
                      <span className="label">
                        {item.required ? "必需" : "可选"} ·{" "}
                        {verificationMethodLabel(meta?.verification_method)} ·{" "}
                        {item.satisfied ? "已满足" : "未满足"} ·{" "}
                        {item.evidence_ids.length > 0
                          ? `有效证据 ${item.evidence_ids.length} 条（${item.evidence_ids.join("、")}）`
                          : "暂无有效证据"}
                        <span className="mono" title={item.item_id}>
                          {" "}
                          · {item.item_id}
                        </span>
                      </span>
                      {missingRepos.length > 0 && (
                        <>
                          <br />
                          <span className="label" style={{ color: "var(--fact-pending)" }}>
                            缺少候选仓库：{missingRepos.map(repoLabel).join("、")}
                          </span>
                        </>
                      )}
                    </span>
                  </li>
                );
              })}
            </ul>
          )}
        </div>
      )}

      {/* ------------------------------------------------ 未决证据冲突（#67） */}
      {view && openConflicts.length > 0 && (
        <section className="section danger-zone" aria-label="未决证据冲突" ref={conflictSectionRef}>
          <h4 className="danger-zone__title">
            未决证据冲突 {openConflicts.length} 条（解决前任务不能通过验收）
          </h4>
          <p className="label section__note">
            同一验收项在相同输入与验证范围下存在互相矛盾的结果。裁决不等于强制通过：裁决之后该项仍需要当前有效的通过证据。
          </p>
          <ul className="items" aria-label="未决证据冲突列表">
            {openConflicts.map((conflict) => (
              <li className="items__row" key={conflict.id}>
                <span className="tick tick--blocked" aria-hidden="true" />
                <span className="items__text">
                  冲突 <span className="mono">{conflict.id}</span> · 验收项 {itemLabel(conflict.item_id)} · 互相矛盾的证据：
                  {conflict.members.length > 0 ? conflict.members.join("、") : "—"}
                </span>
                {canReviewConflict && (
                  <button
                    type="button"
                    className="button button--sm button--danger"
                    onClick={() => setConflictTarget(conflict)}
                  >
                    裁决冲突
                  </button>
                )}
              </li>
            ))}
          </ul>
        </section>
      )}

      {/* ---------------------------------------------- 候选版本清单（#67） */}
      {view && (
        <section className="section" aria-label="候选版本清单">
          <div className="panel__head">
            <h4 className="section__title">任务最终候选版本清单</h4>
            {canAssembleCandidates && (
              <button type="button" className="button button--sm" onClick={() => setCandidateDrawerOpen(true)}>
                装配候选版本清单
              </button>
            )}
          </div>
          <p className="label section__note">
            候选版本是任务联测与验收的一组确定提交；新交付不会静默切换候选，来源交付变化后必须由人重新确认。
          </p>
          {candidates.length === 0 ? (
            <p className="empty">
              <strong>还没有候选版本清单</strong>
              <span>每个参与的逻辑仓库对应一个确定提交；请从分工已登记的交付装配。</span>
            </p>
          ) : (
            <ul className="items" aria-label="当前候选版本">
              {candidates.map((candidate) => {
                const check = availabilityChecks[candidate.candidate_id];
                return (
                  <li className="itemset" key={candidate.candidate_id}>
                    <div className="row__headline">
                      <span className="badge">{repoLabel(candidate.repo_id)}</span>
                      <span className="mono">{candidate.candidate_id}</span>
                      <span className="label">修订 {candidate.revision}</span>
                      <span className="label">来源：{originLabel(candidate.origin)}</span>
                      {candidate.review_due && <span className="badge badge--warning">待人工重新确认</span>}
                    </div>
                    <p className="row__id mono">
                      {candidate.commit_algorithm} · {candidate.commit_oid}
                      <CopyButton
                        value={candidate.commit_oid}
                        label={`复制候选 ${candidate.candidate_id} 的提交 OID`}
                      />
                    </p>
                    {candidate.review_due && (
                      <p className="label" style={{ color: "var(--fact-pending)" }}>
                        来源交付已变化{candidate.review_note ? `：${candidate.review_note}` : ""}
                        ；候选版本不会自动切换，需人工重新确认。
                      </p>
                    )}
                    <p className="label">
                      来源交付：
                      {candidate.sources.length > 0
                        ? candidate.sources
                            .map((source) => `${source.delivery_id}（${adoptionLabel(source.adoption)}）`)
                            .join("、")
                        : "无"}
                    </p>
                    {check && (
                      <p className="label" role="status">
                        已记录可用性检查 <span className="mono">{check.id}</span>：{check.result} · {check.source} ·{" "}
                        {check.proves_availability ? "可作为可用性证据" : "不能作为可用性证据"}
                      </p>
                    )}
                    {canCheckAvailability && (
                      <div className="form-row">
                        <button
                          type="button"
                          className="button button--sm button--quiet"
                          onClick={() => setAvailabilityTarget(candidate)}
                        >
                          记录节点可用性
                        </button>
                      </div>
                    )}
                  </li>
                );
              })}
            </ul>
          )}
        </section>
      )}

      {/* ------------------------------------------------ 验收证据（#67） */}
      {view && (
        <section className="section" aria-label="验收证据">
          <div className="panel__head">
            <h4 className="section__title">验收证据</h4>
            {canCreateEvidence && (
              <button type="button" className="button button--sm" onClick={() => setEvidenceDrawerOpen(true)}>
                登记验收证据
              </button>
            )}
          </div>
          <p className="label section__note">
            证据绑定固定的输入版本、验证方式与来源；过期、未核实或验证方式不匹配的记录不会满足验收项。
          </p>
          {evidenceList.length === 0 ? (
            <p className="empty">
              <strong>还没有登记验收证据</strong>
              <span>人工验证、自动化测试或混合验证都可以登记；每条证据要回答至少一个验收项。</span>
            </p>
          ) : (
            <ul className="items" aria-label="已登记验收证据">
              {evidenceList.map((evidence) => (
                <li className="itemset" key={evidence.id}>
                  <div className="row__headline">
                    <span className="mono">{evidence.id}</span>
                    <span
                      className={`badge ${
                        evidence.result === "pass"
                          ? "badge--ok"
                          : evidence.result === "fail"
                            ? "badge--danger"
                            : "badge--warning"
                      }`}
                    >
                      {resultLabel(evidence.result)}
                    </span>
                    <span className="label">
                      {verificationMethodLabel(evidence.verification_method)} · 来源{" "}
                      {sourceKindLabel(evidence.source_kind)}
                    </span>
                    <span className="label">有效性：{validityLabel(evidence.validity)}</span>
                  </div>
                  <p className="label">
                    关联验收项：
                    {evidence.items.length > 0 ? evidence.items.map((item) => itemLabel(item.item_id)).join("、") : "无"}
                    {evidence.repos.length > 0
                      ? ` · 仓库输入：${evidence.repos
                          .map(
                            (repo) =>
                              `${repoLabel(repo.repo_id)} ${repo.pinned ? "已固定" : "未固定"}${
                                repo.proof_ok ? "" : "（缺可用性证明）"
                              }`,
                          )
                          .join("、")}`
                      : ""}
                    {evidence.materials.length > 0
                      ? ` · 材料：${evidence.materials
                          .map((material) => `${materialLabel(material.material_id)} 版本 ${material.material_revision}`)
                          .join("、")}`
                      : ""}
                  </p>
                  <p className="label">
                    确认人 <span className="mono">{evidence.confirmed_by}</span> · {formatTime(evidence.confirmed_at)}
                    {evidence.supersedes_id ? ` · 替代 ${evidence.supersedes_id}` : ""}
                  </p>
                </li>
              ))}
            </ul>
          )}
        </section>
      )}

      {!canDecideAcceptance && (
        <p className="label section__note" role="note">
          {archivedTask
            ? "任务已归档：验收视图只读，恢复任务后才能验收通过、打回、重开或追加证据。"
            : "项目已归档：验收视图只读，恢复项目后才能验收通过、打回、重开或追加证据。"}
        </p>
      )}
      {canDecideAcceptance && (
      <form
        className="form-row"
        onSubmit={(ev) => {
          ev.preventDefault();
          void accept.run(async () => {
            const result = await client.decideAcceptance(
              taskId,
              {
                decision: "pass",
                reason: reason.trim(),
                ...(view ? { review_token: view.review_token } : {}),
              },
              taskRevision,
            );
            setDecision(
              `已通过，快照 ${result.acceptance.snapshot_id ?? "—"}，任务状态 ${taskStateLabel(result.taskState)}`,
            );
            setReason("");
            await refresh();
            await onChanged();
          });
        }}
      >
        <div className="field">
          <div className="field__head">
            <span className="field__label">验收说明（打回时必填）</span>
            <InfoTip
              label="验收说明"
              info={{
                summary: "通过时可选，打回时必填。",
                constraints: [
                  "验收通过会绑定当前验收视图令牌 review_token；视图变化后要重新读取验收视图。",
                  "打回必须写明原因，任务变为已打回。",
                ],
                examples: [{ label: "打回原因", value: "验收项未覆盖地址切换" }],
              }}
            />
          </div>
          <TextInput
            aria-label="验收说明"
            value={reason}
            placeholder="例如：验收项未覆盖地址切换"
            onChange={(ev) => setReason(ev.target.value)}
          />
        </div>
        <button type="submit" className="button button--primary" disabled={accept.busy || !view}>
          验收通过
        </button>
      </form>
      )}
      <div className="form-row">
        {canDecideAcceptance && (
          <button
            type="button"
            className="button button--danger"
            disabled={accept.busy || !reason.trim()}
            onClick={() =>
              void accept.run(async () => {
                const result = await client.decideAcceptance(
                  taskId,
                  { decision: "reject", reason: reason.trim() },
                  taskRevision,
                );
                setDecision(`已打回，任务状态 ${taskStateLabel(result.taskState)}`);
                setReason("");
                await refresh();
                await onChanged();
              })
            }
          >
            打回
          </button>
        )}
        <button type="button" className="button button--quiet" onClick={() => void refresh()}>
          重新读取验收视图
        </button>
      </div>
      <Alert message={accept.error} />
      {decision && (
        <p className="result__headline" role="status">
          {decision}
        </p>
      )}

      {view && view.decisions.length > 0 && (
        <ul className="history" aria-label="决定历史">
          {view.decisions.map((item) => (
            <li className="history__row" key={item.id}>
              <span className="history__time">{formatTime(item.created_at)}</span>
              <span>
                {decisionLabel(item.action)} · 修订 {item.revision_before} → {item.revision_after}
                {item.reason ? ` · ${item.reason}` : ""}
                {item.snapshot_id ? ` · 快照 ${item.snapshot_id}` : ""}
              </span>
            </li>
          ))}
        </ul>
      )}

      {/* 显式重开也是写入口（#90）：归档任务 / 归档项目下不渲染，恢复之后才有得重开。 */}
      {(taskState === "accepted" || taskState === "rejected") && !writesClosed && (
        <form
          className="form-row"
          onSubmit={(ev) => {
            ev.preventDefault();
            if (!reopenReason.trim()) return;
            void reopen.run(async () => {
              const result = await client.reopenTask(taskId, reopenReason.trim(), taskRevision);
              setDecision(
                `已重开，任务状态 ${taskStateLabel(result.task.state)}，保留快照 ${result.preservedSnapshotIds.length} 份`,
              );
              setReopenReason("");
              await refresh();
              await onChanged();
            });
          }}
        >
          <div className="field">
            <div className="field__head">
              <span className="field__label">重开原因（历史快照仍保留，不会删除）</span>
              <InfoTip
                label="重开原因"
                info={{
                  summary: "说明为什么要重新打开这个任务。",
                  constraints: ["重开只把任务退回草稿；历史验收快照会保留，不会删除。"],
                  examples: [{ label: "漏项", value: "漏了一个验收项" }],
                }}
              />
            </div>
            <TextInput
              aria-label="重开原因"
              value={reopenReason}
              placeholder="例如：漏了一个验收项"
              onChange={(ev) => setReopenReason(ev.target.value)}
            />
          </div>
          <button type="submit" className="button" disabled={reopen.busy}>
            显式重开
          </button>
        </form>
      )}
      <Alert message={reopen.error} />

      {/* ------------------------------------------------ 抽屉与弹窗（#67） */}
      {candidateDrawerOpen && typeof client.createCandidateSet === "function" && (
        <CandidateSetDrawer
          client={client}
          taskId={taskId}
          taskRevision={currentRevision}
          repositories={repositories}
          deliveries={deliveries}
          candidates={candidates}
          runHeads={runHeads}
          onClose={() => setCandidateDrawerOpen(false)}
          onDone={async () => {
            await refresh();
            await onChanged();
          }}
        />
      )}

      {availabilityTarget && typeof client.checkCandidateAvailability === "function" && (
        <AvailabilityDialog
          client={client}
          candidate={availabilityTarget}
          repoLabel={repoLabel}
          nodes={nodes}
          onClose={() => setAvailabilityTarget(null)}
          onDone={(check) => {
            setAvailabilityChecks((prev) => ({ ...prev, [availabilityTarget.candidate_id]: check }));
            setAvailabilityTarget(null);
            void refresh();
          }}
        />
      )}

      {evidenceDrawerOpen && typeof client.createEvidence === "function" && (
        <EvidenceDrawer
          client={client}
          taskId={taskId}
          task={task}
          reviewItems={review?.items ?? []}
          candidates={candidates}
          repositories={repositories}
          materials={materials}
          nodes={nodes}
          deliveries={deliveries}
          availabilityChecks={availabilityChecks}
          availabilityCheckOptions={availabilityCheckOptions}
          runHeads={runHeads}
          onClose={() => setEvidenceDrawerOpen(false)}
          onDone={async () => {
            await refresh();
            await onChanged();
          }}
        />
      )}

      {conflictTarget && typeof client.reviewEvidenceConflict === "function" && (
        <ConflictReviewDialog
          client={client}
          taskId={taskId}
          taskRevision={currentRevision}
          conflict={conflictTarget}
          evidence={evidenceList}
          itemLabel={itemLabel}
          onClose={() => setConflictTarget(null)}
          onDone={async () => {
            await refresh();
            await onChanged();
          }}
        />
      )}
    </section>
  );
}

// ------------------------------------------------------------- 候选清单抽屉

type CandidateDraftSource = {
  delivery_id: string;
  adoption: string;
  reason: string;
  review_ref: string;
};

type CandidateDraftEntry = {
  repo_id: string;
  commit_algorithm: string;
  commit_oid: string;
  origin: string;
  location_ref: string;
  integration_delivery_id: string;
  sources: CandidateDraftSource[];
};

function emptyCandidateEntry(): CandidateDraftEntry {
  return {
    repo_id: "",
    commit_algorithm: "sha1",
    commit_oid: "",
    origin: "direct_delivery",
    location_ref: "",
    integration_delivery_id: "",
    sources: [],
  };
}

function emptyDraftSource(): CandidateDraftSource {
  return { delivery_id: "", adoption: "full", reason: "", review_ref: "" };
}

/** validateCandidateDraft 与后端 handleCreateCandidateSet 的校验规则逐条对应。 */
function validateCandidateDraft(entries: CandidateDraftEntry[]): string | null {
  if (entries.length === 0) return "候选版本清单至少要有一个仓库的候选条目";
  const seenRepos = new Set<string>();
  for (let index = 0; index < entries.length; index += 1) {
    const entry = entries[index];
    if (!entry) continue;
    const n = index + 1;
    const repoId = entry.repo_id.trim();
    if (!repoId) return `候选条目 ${n} 还没有选择逻辑仓库`;
    if (seenRepos.has(repoId)) return `同一仓库只能有一个候选条目：${repoId}`;
    seenRepos.add(repoId);
    if (!entry.commit_oid.trim()) return `候选条目 ${n} 还缺提交对象 ID`;
    if (entry.origin === "bot_integration") {
      const integrationId = entry.integration_delivery_id.trim();
      if (!integrationId) return `候选条目 ${n} 的 Bot 集成必须关联集成分工的交付（integration_delivery_id）`;
      if (!entry.sources.some((source) => source.delivery_id.trim() === integrationId)) {
        return `候选条目 ${n} 的 Bot 集成必须把集成交付列在来源交付里`;
      }
    }
    if (entry.origin === "manual_integration" && entry.integration_delivery_id.trim()) {
      return `候选条目 ${n} 是人工集成，不关联 Bot 集成交付`;
    }
    if (entry.origin !== "manual_integration") {
      if (entry.sources.length === 0) return `候选条目 ${n} 必须保留来源交付`;
      const seenSources = new Set<string>();
      for (let sIndex = 0; sIndex < entry.sources.length; sIndex += 1) {
        const source = entry.sources[sIndex];
        if (!source) continue;
        const sn = sIndex + 1;
        const deliveryId = source.delivery_id.trim();
        if (!deliveryId) return `候选条目 ${n} 的来源交付 ${sn} 还缺交付 ID`;
        if (seenSources.has(deliveryId)) return `候选条目 ${n} 的来源交付重复：${deliveryId}`;
        seenSources.add(deliveryId);
        if (source.adoption === "partial" && (!source.reason.trim() || !source.review_ref.trim())) {
          return `候选条目 ${n} 的来源交付 ${sn} 是部分采纳，必须写明原因与复核依据`;
        }
      }
    }
  }
  return null;
}

function CandidateSetDrawer(props: {
  client: LuWuClient;
  taskId: string;
  taskRevision: number;
  repositories: RepositoryView[];
  deliveries: DeliveryView[];
  candidates: CandidateView[];
  /** 当前任务里运行工作树上的已知提交：从 Run 带入完整 OID（#98）。 */
  runHeads?: RunHeadOption[];
  onClose: () => void;
  onDone: () => Promise<void>;
}): JSX.Element {
  const { client, taskId, taskRevision, repositories, deliveries, candidates, runHeads = [], onClose, onDone } = props;
  const [reason, setReason] = useState("");
  const [entries, setEntries] = useState<CandidateDraftEntry[]>(() => {
    if (candidates.length === 0) return [emptyCandidateEntry()];
    return candidates.map((candidate) => ({
      repo_id: candidate.repo_id,
      commit_algorithm: candidate.commit_algorithm,
      commit_oid: candidate.commit_oid,
      origin: candidate.origin,
      location_ref: "",
      integration_delivery_id:
        candidate.origin === "bot_integration" ? (candidate.sources[0]?.delivery_id ?? "") : "",
      sources: candidate.sources.map((source) => ({
        delivery_id: source.delivery_id,
        adoption: source.adoption || "full",
        reason: source.reason ?? "",
        review_ref: source.review_ref ?? "",
      })),
    }));
  });
  const [formError, setFormError] = useState<string | null>(null);
  const action = useAction();
  const dirty = useDirtySnapshot({ reason, entries });

  const repoLabel = (repoId: string) => repositories.find((repo) => repo.id === repoId)?.logical_key ?? repoId;

  const updateEntry = (index: number, patch: Partial<CandidateDraftEntry>) => {
    setEntries((prev) => prev.map((entry, i) => (i === index ? { ...entry, ...patch } : entry)));
  };

  const updateSource = (entryIndex: number, sourceIndex: number, patch: Partial<CandidateDraftSource>) => {
    setEntries((prev) =>
      prev.map((entry, i) =>
        i === entryIndex
          ? {
              ...entry,
              sources: entry.sources.map((source, si) => (si === sourceIndex ? { ...source, ...patch } : source)),
            }
          : entry,
      ),
    );
  };

  const applyDelivery = (entryIndex: number, deliveryId: string) => {
    const delivery = deliveries.find((item) => item.id === deliveryId);
    if (!delivery) return;
    updateEntry(entryIndex, {
      repo_id: delivery.repo_id,
      commit_algorithm: delivery.commit_algorithm,
      commit_oid: delivery.commit_oid,
      origin: "direct_delivery",
      integration_delivery_id: "",
      sources: [{ delivery_id: delivery.id, adoption: "full", reason: "", review_ref: "" }],
    });
  };

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    const problem = validateCandidateDraft(entries);
    if (problem) {
      setFormError(problem);
      return;
    }
    setFormError(null);
    void action.run(async () => {
      const payload: CandidateSetInput = {
        ...(reason.trim() ? { reason: reason.trim() } : {}),
        entries: entries.map((entry) => ({
          repo_id: entry.repo_id.trim(),
          commit_algorithm: entry.commit_algorithm,
          commit_oid: entry.commit_oid.trim(),
          origin: entry.origin,
          ...(entry.location_ref.trim() ? { location_ref: entry.location_ref.trim() } : {}),
          ...(entry.origin === "bot_integration"
            ? { integration_delivery_id: entry.integration_delivery_id.trim() }
            : {}),
          ...(entry.origin !== "manual_integration"
            ? {
                sources: entry.sources.map((source) => ({
                  delivery_id: source.delivery_id.trim(),
                  adoption: source.adoption,
                  ...(source.adoption === "partial"
                    ? { reason: source.reason.trim(), review_ref: source.review_ref.trim() }
                    : {}),
                })),
              }
            : {}),
        })),
      };
      const set = await client.createCandidateSet(taskId, payload, taskRevision);
      pushToast({ kind: "ok", text: `已登记候选版本清单（修订 ${set.revision}）` });
      onClose();
      await onDone();
    });
  };

  return (
    <Drawer
      open
      width="lg"
      title="装配候选版本清单"
      subtitle={`任务修订 ${taskRevision} · 提交时带上任务修订`}
      onClose={() => {
        if (!action.busy) onClose();
      }}
      dirty={dirty}
    >
      <form
        aria-label="候选版本清单表单"
        style={{ display: "flex", flexDirection: "column", gap: 12 }}
        onSubmit={submit}
      >
        <p className="label section__note">
          每个参与的逻辑仓库只能有一个候选条目。直接交付与 Bot 集成必须保留来源交付；人工集成直接登记仓库候选，不关联
          Bot 交付。部分采纳必须写明原因与复核依据。
        </p>
        <Field label="装配原因（可选）" hint="记入候选清单修订说明，便于回看为什么更换候选版本。">
          <TextInput
            aria-label="装配原因"
            value={reason}
            placeholder="例如：联测前固定各仓库版本"
            onChange={(ev) => setReason(ev.target.value)}
          />
        </Field>

        {entries.map((entry, entryIndex) => {
          const n = entryIndex + 1;
          return (
            <fieldset className="itemset" key={entryIndex} aria-label={`候选条目 ${n}`}>
              <legend className="label">候选条目 {n}</legend>
              {deliveries.length > 0 && (
                <Field label={`从分工交付带入（候选 ${n}）`} hint="带入后自动填好仓库、提交与来源交付（direct_delivery / full）。">
                  <Select
                    aria-label={`候选 ${n} 从交付带入`}
                    value=""
                    onChange={(ev) => {
                      if (ev.target.value) applyDelivery(entryIndex, ev.target.value);
                    }}
                  >
                    <option value="">选择一份已登记交付…</option>
                    {deliveries.map((delivery) => (
                      <option key={delivery.id} value={delivery.id}>
                        {delivery.id} · {repoLabel(delivery.repo_id)} · {shortOid(delivery.commit_oid)}
                      </option>
                    ))}
                  </Select>
                </Field>
              )}
              <Field label={`逻辑仓库（候选 ${n}）`}>
                {repositories.length > 0 ? (
                  <Select
                    aria-label={`候选 ${n} 逻辑仓库`}
                    value={entry.repo_id}
                    onChange={(ev) => updateEntry(entryIndex, { repo_id: ev.target.value })}
                  >
                    <option value="">选择逻辑仓库…</option>
                    {repositories.map((repo) => (
                      <option key={repo.id} value={repo.id}>
                        {repo.logical_key}
                      </option>
                    ))}
                  </Select>
                ) : (
                  <TextInput
                    aria-label={`候选 ${n} 逻辑仓库`}
                    mono
                    value={entry.repo_id}
                    placeholder="例如：repo-1"
                    onChange={(ev) => updateEntry(entryIndex, { repo_id: ev.target.value })}
                  />
                )}
              </Field>
              <Field label={`提交算法（候选 ${n}）`}>
                <Select
                  aria-label={`候选 ${n} 提交算法`}
                  value={entry.commit_algorithm}
                  onChange={(ev) => updateEntry(entryIndex, { commit_algorithm: ev.target.value })}
                >
                  <option value="sha1">sha1</option>
                  <option value="sha256">sha256</option>
                </Select>
              </Field>
              <Field label={`提交对象 ID（候选 ${n}）`} hint="完整提交对象 ID：sha1 为 40 位、sha256 为 64 位十六进制。">
                <TextInput
                  aria-label={`候选 ${n} 提交对象 ID`}
                  mono
                  value={entry.commit_oid}
                  placeholder="40 位或 64 位完整提交 ID"
                  onChange={(ev) => updateEntry(entryIndex, { commit_oid: ev.target.value })}
                />
              </Field>
              {runHeads.length > 0 && (
                <Field
                  label={`从 Run 带入提交（候选 ${n}）`}
                  hint="用当前任务里某次运行工作树上的最新提交填入提交对象 ID 与算法；仓库与来源交付不自动改。"
                >
                  <Select
                    aria-label={`候选 ${n} 从 Run 带入`}
                    value=""
                    onChange={(ev) => {
                      const head = runHeads.find((item) => item.run_id === ev.target.value);
                      if (!head) return;
                      updateEntry(entryIndex, {
                        commit_oid: head.head_oid,
                        commit_algorithm: head.head_oid.length === 64 ? "sha256" : "sha1",
                      });
                    }}
                  >
                    <option value="">选择运行工作树里的提交…</option>
                    {runHeads.map((head) => (
                      <option key={head.run_id} value={head.run_id}>
                        {runHeadLabel(head)}
                      </option>
                    ))}
                  </Select>
                </Field>
              )}
              <Field label={`来源类型（候选 ${n}）`}>
                <Select
                  aria-label={`候选 ${n} 来源类型`}
                  value={entry.origin}
                  onChange={(ev) => {
                    const next = ev.target.value;
                    updateEntry(entryIndex, {
                      origin: next,
                      ...(next === "bot_integration" ? {} : { integration_delivery_id: "" }),
                      ...(next === "manual_integration" ? { sources: [] } : {}),
                    });
                  }}
                >
                  <option value="direct_delivery">直接交付（direct_delivery）</option>
                  <option value="manual_integration">人工集成（manual_integration）</option>
                  <option value="bot_integration">Bot 集成（bot_integration）</option>
                </Select>
              </Field>
              <Field label={`位置引用（候选 ${n}，可选）`}>
                <TextInput
                  aria-label={`候选 ${n} 位置引用`}
                  mono
                  value={entry.location_ref}
                  placeholder="例如：分支、PR 或目录"
                  onChange={(ev) => updateEntry(entryIndex, { location_ref: ev.target.value })}
                />
              </Field>
              {entry.origin === "bot_integration" && (
                <Field
                  label={`集成交付 ID（候选 ${n}）`}
                  hint="必须是同任务同仓库的一份已登记交付，并且列在下方来源交付里。"
                >
                  <TextInput
                    aria-label={`候选 ${n} 集成交付 ID`}
                    mono
                    value={entry.integration_delivery_id}
                    placeholder="例如：del-1"
                    onChange={(ev) => updateEntry(entryIndex, { integration_delivery_id: ev.target.value })}
                  />
                </Field>
              )}
              {entry.origin !== "manual_integration" && (
                <div>
                  <p className="label">
                    来源交付（{adoptionTextHint()}）：
                  </p>
                  {entry.sources.map((source, sourceIndex) => {
                    const sn = sourceIndex + 1;
                    const repoDeliveries = entry.repo_id
                      ? deliveries.filter((delivery) => delivery.repo_id === entry.repo_id)
                      : deliveries;
                    return (
                      <div className="itemset" key={sourceIndex} role="group" aria-label={`候选 ${n} 来源交付 ${sn}`}>
                        <Field label={`交付 ID（候选 ${n} 来源 ${sn}）`}>
                          {repoDeliveries.length > 0 ? (
                            <Select
                              aria-label={`候选 ${n} 来源 ${sn} 交付 ID`}
                              value={source.delivery_id}
                              onChange={(ev) => updateSource(entryIndex, sourceIndex, { delivery_id: ev.target.value })}
                            >
                              <option value="">选择来源交付…</option>
                              {repoDeliveries.map((delivery) => (
                                <option key={delivery.id} value={delivery.id}>
                                  {delivery.id} · {shortOid(delivery.commit_oid)}
                                </option>
                              ))}
                            </Select>
                          ) : (
                            <TextInput
                              aria-label={`候选 ${n} 来源 ${sn} 交付 ID`}
                              mono
                              value={source.delivery_id}
                              placeholder="例如：del-1"
                              onChange={(ev) =>
                                updateSource(entryIndex, sourceIndex, { delivery_id: ev.target.value })
                              }
                            />
                          )}
                        </Field>
                        <Field label={`采纳程度（候选 ${n} 来源 ${sn}）`}>
                          <Select
                            aria-label={`候选 ${n} 来源 ${sn} 采纳程度`}
                            value={source.adoption}
                            onChange={(ev) => updateSource(entryIndex, sourceIndex, { adoption: ev.target.value })}
                          >
                            <option value="full">完全采纳（full）</option>
                            <option value="partial">部分采纳（partial）</option>
                          </Select>
                        </Field>
                        {source.adoption === "partial" && (
                          <>
                            <Field label={`部分采纳原因（候选 ${n} 来源 ${sn}）`}>
                              <TextInput
                                aria-label={`候选 ${n} 来源 ${sn} 部分采纳原因`}
                                value={source.reason}
                                placeholder="例如：只采纳仓库中该模块的改动"
                                onChange={(ev) =>
                                  updateSource(entryIndex, sourceIndex, { reason: ev.target.value })
                                }
                              />
                            </Field>
                            <Field label={`复核依据（候选 ${n} 来源 ${sn}）`}>
                              <TextInput
                                aria-label={`候选 ${n} 来源 ${sn} 复核依据`}
                                value={source.review_ref}
                                placeholder="例如：reviews/del-1#1"
                                onChange={(ev) =>
                                  updateSource(entryIndex, sourceIndex, { review_ref: ev.target.value })
                                }
                              />
                            </Field>
                          </>
                        )}
                        <button
                          type="button"
                          className="button button--sm button--quiet"
                          disabled={action.busy}
                          onClick={() =>
                            setEntries((prev) =>
                              prev.map((item, i) =>
                                i === entryIndex
                                  ? { ...item, sources: item.sources.filter((_, si) => si !== sourceIndex) }
                                  : item,
                              ),
                            )
                          }
                        >
                          移除来源交付 {sn}
                        </button>
                      </div>
                    );
                  })}
                  <button
                    type="button"
                    className="button button--sm"
                    disabled={action.busy}
                    onClick={() =>
                      setEntries((prev) =>
                        prev.map((item, i) =>
                          i === entryIndex ? { ...item, sources: [...item.sources, emptyDraftSource()] } : item,
                        ),
                      )
                    }
                  >
                    添加来源交付（候选 {n}）
                  </button>
                </div>
              )}
              <div className="form-row">
                <button
                  type="button"
                  className="button button--sm button--quiet"
                  disabled={action.busy || entries.length === 1}
                  onClick={() => setEntries((prev) => prev.filter((_, i) => i !== entryIndex))}
                >
                  移除候选条目 {n}
                </button>
              </div>
            </fieldset>
          );
        })}

        <div className="form-row">
          <button
            type="button"
            className="button button--sm"
            disabled={action.busy}
            onClick={() => setEntries((prev) => [...prev, emptyCandidateEntry()])}
          >
            添加候选条目
          </button>
        </div>

        <Alert message={formError} />
        <Alert message={action.error} />
        <div className="form-row">
          <button type="submit" className="button button--primary" disabled={action.busy}>
            提交候选版本清单
          </button>
          <button type="button" className="button button--quiet" disabled={action.busy} onClick={onClose}>
            先不提交
          </button>
        </div>
      </form>
    </Drawer>
  );
}

function adoptionTextHint(): string {
  return "直接交付与 Bot 集成至少要有一条来源交付；部分采纳须写明原因与复核依据";
}

// ------------------------------------------------------------- 节点可用性弹窗

function AvailabilityDialog(props: {
  client: LuWuClient;
  candidate: CandidateView;
  repoLabel: (repoId: string) => string;
  nodes: NodeView[];
  onClose: () => void;
  onDone: (check: AvailabilityCheckView) => void;
}): JSX.Element {
  const { client, candidate, repoLabel, nodes, onClose, onDone } = props;
  const [nodeId, setNodeId] = useState(nodes[0]?.id ?? "");
  const [method, setMethod] = useState("node_git_cat_file");
  const [result, setResult] = useState("available");
  const action = useAction();
  const source = availabilitySourceOf(method);
  const proofCapable = source === "node_observed";
  const dirty = useDirtySnapshot({ nodeId, method, result });

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    if (!nodeId.trim()) return;
    void action.run(async () => {
      const check = await client.checkCandidateAvailability(candidate.candidate_id, {
        target_node_id: nodeId.trim(),
        commit_algorithm: candidate.commit_algorithm,
        commit_oid: candidate.commit_oid,
        method,
        result,
      });
      pushToast({
        kind: check.proves_availability ? "ok" : "info",
        text: check.proves_availability
          ? `已记录可用性检查 ${check.id}（可作为可用性证据）`
          : `已记录可用性检查 ${check.id}（不能作为可用性证据）`,
      });
      onDone(check);
    });
  };

  return (
    <ModalDialog
      open
      title="记录节点可用性"
      subtitle={`${repoLabel(candidate.repo_id)} · ${candidate.commit_algorithm} ${shortOid(candidate.commit_oid)}`}
      onClose={() => {
        if (!action.busy) onClose();
      }}
      dirty={dirty}
    >
      <form
        aria-label="节点可用性检查表单"
        style={{ display: "flex", flexDirection: "column", gap: 12 }}
        onSubmit={submit}
      >
        <p className="label section__note">
          检查对象是候选版本的提交：只有节点观测（node_observed）且结果为可取得才能作为可用性证据；客户端自报（client_report）只留记录，不能当证据。
        </p>
        <Field label="目标节点">
          {nodes.length > 0 ? (
            <Select aria-label="目标节点" value={nodeId} onChange={(ev) => setNodeId(ev.target.value)}>
              <option value="">选择目标节点…</option>
              {nodes.map((node) => (
                <option key={node.id} value={node.id}>
                  {node.display_name} · {node.id}
                </option>
              ))}
            </Select>
          ) : (
            <TextInput
              aria-label="目标节点"
              mono
              value={nodeId}
              placeholder="例如：node-1"
              onChange={(ev) => setNodeId(ev.target.value)}
            />
          )}
        </Field>
        <Field label="检查方式">
          <Select aria-label="检查方式" value={method} onChange={(ev) => setMethod(ev.target.value)}>
            {AVAILABILITY_METHOD_OPTIONS.map((option) => (
              <option key={option.value} value={option.value}>
                {option.label}
              </option>
            ))}
          </Select>
        </Field>
        <Field label="检查结果">
          <Select aria-label="检查结果" value={result} onChange={(ev) => setResult(ev.target.value)}>
            {AVAILABILITY_RESULT_OPTIONS.map((option) => (
              <option key={option.value} value={option.value}>
                {option.label}
              </option>
            ))}
          </Select>
        </Field>
        <p className="label" role="note">
          证据口径：{source === "node_observed" ? "节点观测（node_observed）" : "客户端自报（client_report）"} ·{" "}
          {proofCapable ? "可作为可用性证据" : "仅记录，不能作为可用性证据"}
        </p>
        <Alert message={action.error} />
        <div className="form-row">
          <button type="submit" className="button button--primary" disabled={action.busy || !nodeId.trim()}>
            记录可用性检查
          </button>
          <button type="button" className="button button--quiet" disabled={action.busy} onClick={onClose}>
            关闭
          </button>
        </div>
      </form>
    </ModalDialog>
  );
}

// --------------------------------------------------------------- 证据登记抽屉

type EvidenceRepoRow = {
  repo_id: string;
  candidate_id: string;
  delivery_id: string;
  commit_algorithm: string;
  commit_oid: string;
  target_node_id: string;
  availability_check_id: string;
  note: string;
};

type EvidenceMaterialRow = { material_id: string; material_revision: string };

type EvidenceItemOption = {
  item_id: string;
  stable_key: string;
  text: string;
  revision: number;
  verification_method: string;
};

function emptyEvidenceRepoRow(): EvidenceRepoRow {
  return {
    repo_id: "",
    candidate_id: "",
    delivery_id: "",
    commit_algorithm: "sha1",
    commit_oid: "",
    target_node_id: "",
    availability_check_id: "",
    note: "",
  };
}

function EvidenceDrawer(props: {
  client: LuWuClient;
  taskId: string;
  task: TaskView | null;
  reviewItems: AcceptanceItemVerdictView[];
  candidates: CandidateView[];
  repositories: RepositoryView[];
  materials: MaterialView[];
  nodes: NodeView[];
  deliveries: DeliveryView[];
  availabilityChecks: Record<string, AvailabilityCheckView>;
  /** 可用性检查下拉候选（验收视图带回 + 本次会话记录的，按 id 去重）；为空时回退到文本输入（#98）。 */
  availabilityCheckOptions?: AvailabilityCheckView[];
  /** 当前任务里运行工作树上的已知提交：从 Run 带入完整 OID（#98）。 */
  runHeads?: RunHeadOption[];
  onClose: () => void;
  onDone: () => Promise<void>;
}): JSX.Element {
  const {
    client,
    taskId,
    task,
    reviewItems,
    candidates,
    repositories,
    materials,
    nodes,
    deliveries,
    availabilityChecks,
    onClose,
    onDone,
  } = props;
  const availabilityCheckOptions = props.availabilityCheckOptions ?? Object.values(availabilityChecks);
  const runHeads = props.runHeads ?? [];

  const [suggestions, setSuggestions] = useState<AcceptanceInputSuggestionView[]>([]);
  const [method, setMethod] = useState("automated_test");
  const [sourceKind, setSourceKind] = useState("automation_run");
  const [result, setResult] = useState("pass");
  const [selectedItemIds, setSelectedItemIds] = useState<string[]>([]);
  const [repoRows, setRepoRows] = useState<EvidenceRepoRow[]>([emptyEvidenceRepoRow()]);
  const [materialRows, setMaterialRows] = useState<EvidenceMaterialRow[]>([
    { material_id: "", material_revision: "" },
  ]);
  const [commandsText, setCommandsText] = useState("");
  const [report, setReport] = useState("");
  const [notes, setNotes] = useState("");
  const [supersedesId, setSupersedesId] = useState("");
  const [formError, setFormError] = useState<string | null>(null);
  const action = useAction();

  useEffect(() => {
    let alive = true;
    void (async () => {
      try {
        if (typeof client.acceptanceInputSuggestions !== "function") return;
        const response = await client.acceptanceInputSuggestions(taskId);
        if (alive && Array.isArray(response?.suggestions)) setSuggestions(response.suggestions);
      } catch {
        // 建议读取失败不阻塞登记：仍可手工选择验收项与输入版本。
      }
    })();
    return () => {
      alive = false;
    };
  }, [client, taskId]);

  const itemOptions = useMemo<EvidenceItemOption[]>(() => {
    const suggestionById = new Map(suggestions.map((item) => [item.item_id, item]));
    const reviewById = new Map(reviewItems.map((item) => [item.item_id, item]));
    const revisionOf = (itemId: string, fallback?: number): number =>
      suggestionById.get(itemId)?.revision ?? reviewById.get(itemId)?.revision ?? fallback ?? 0;
    if (task && task.acceptance_items.length > 0) {
      return task.acceptance_items.map((item) => ({
        item_id: item.item_id,
        stable_key: item.stable_key,
        text: item.text,
        revision: revisionOf(item.item_id, item.revision),
        verification_method: item.verification_method,
      }));
    }
    if (suggestions.length > 0) {
      return suggestions.map((suggestion) => ({
        item_id: suggestion.item_id,
        stable_key: suggestion.stable_key,
        text: suggestion.stable_key,
        revision: suggestion.revision,
        verification_method: suggestion.verification_method,
      }));
    }
    return reviewItems.map((item) => ({
      item_id: item.item_id,
      stable_key: item.item_id,
      text: item.item_id,
      revision: item.revision,
      verification_method: "",
    }));
  }, [task, suggestions, reviewItems]);

  const compatibleSourceKinds = SOURCE_KINDS_BY_METHOD[method] ?? [sourceKind];

  const changeMethod = (next: string) => {
    setMethod(next);
    const allowed = SOURCE_KINDS_BY_METHOD[next] ?? [];
    if (!allowed.includes(sourceKind)) setSourceKind(allowed[0] ?? "");
  };

  const toggleItem = (itemId: string, checked: boolean) => {
    setSelectedItemIds((prev) =>
      checked ? (prev.includes(itemId) ? prev : [...prev, itemId]) : prev.filter((id) => id !== itemId),
    );
  };

  const setRepoRow = (index: number, patch: Partial<EvidenceRepoRow>) => {
    setRepoRows((prev) => prev.map((row, i) => (i === index ? { ...row, ...patch } : row)));
  };

  const applyCandidateToRepoRow = (row: EvidenceRepoRow, candidate: CandidateView): EvidenceRepoRow => {
    const check = availabilityChecks[candidate.candidate_id];
    return {
      ...row,
      repo_id: candidate.repo_id,
      candidate_id: candidate.candidate_id,
      delivery_id: "",
      commit_algorithm: candidate.commit_algorithm,
      commit_oid: candidate.commit_oid,
      ...(check
        ? { target_node_id: check.target_node_id, availability_check_id: check.id }
        : {}),
    };
  };

  const changeRepo = (index: number, repoId: string) => {
    setRepoRows((prev) =>
      prev.map((row, i) => {
        if (i !== index) return row;
        const candidate = candidates.find((item) => item.repo_id === repoId);
        if (candidate) return applyCandidateToRepoRow({ ...row, repo_id: repoId }, candidate);
        const delivery = deliveries.find((item) => item.repo_id === repoId);
        if (delivery) {
          return {
            ...row,
            repo_id: repoId,
            candidate_id: "",
            delivery_id: delivery.id,
            commit_algorithm: delivery.commit_algorithm,
            commit_oid: delivery.commit_oid,
          };
        }
        return {
          ...row,
          repo_id: repoId,
          candidate_id: "",
          delivery_id: "",
          commit_algorithm: row.commit_algorithm || "sha1",
          commit_oid: "",
        };
      }),
    );
  };

  const changeRepoVersion = (index: number, value: string) => {
    const separator = value.indexOf(":");
    if (separator <= 0) return;
    const kind = value.slice(0, separator);
    const id = value.slice(separator + 1);
    setRepoRows((prev) =>
      prev.map((row, i) => {
        if (i !== index) return row;
        if (kind === "candidate") {
          const candidate = candidates.find((item) => item.candidate_id === id);
          if (candidate) return applyCandidateToRepoRow(row, candidate);
        }
        if (kind === "delivery") {
          const delivery = deliveries.find((item) => item.id === id);
          if (delivery) {
            return {
              ...row,
              candidate_id: "",
              delivery_id: delivery.id,
              commit_algorithm: delivery.commit_algorithm,
              commit_oid: delivery.commit_oid,
            };
          }
        }
        return row;
      }),
    );
  };

  const setMaterialRow = (index: number, patch: Partial<EvidenceMaterialRow>) => {
    setMaterialRows((prev) => prev.map((row, i) => (i === index ? { ...row, ...patch } : row)));
  };

  // 验收输入建议里的推荐仓库：默认那条还空着的仓库输入自动带入并挂上当前候选/交付。
  const recommendedRepo = useMemo(() => {
    for (const item of suggestions) {
      for (const repoId of item.recommended_repos ?? []) {
        if (repoId) return repoId;
      }
    }
    return "";
  }, [suggestions]);

  useEffect(() => {
    if (!recommendedRepo) return;
    setRepoRows((prev) => {
      if (prev.length !== 1) return prev;
      const only = prev[0];
      if (!only || only.repo_id || only.commit_oid || only.candidate_id || only.delivery_id) return prev;
      const candidate = candidates.find((item) => item.repo_id === recommendedRepo);
      if (candidate) return [applyCandidateToRepoRow({ ...only, repo_id: recommendedRepo }, candidate)];
      const delivery = deliveries.find((item) => item.repo_id === recommendedRepo);
      if (delivery) {
        return [
          {
            ...only,
            repo_id: recommendedRepo,
            candidate_id: "",
            delivery_id: delivery.id,
            commit_algorithm: delivery.commit_algorithm,
            commit_oid: delivery.commit_oid,
          },
        ];
      }
      return [{ ...only, repo_id: recommendedRepo }];
    });
  }, [recommendedRepo, candidates, deliveries, availabilityChecks]);

  // 脏态（#72 P1-04）：任一输入偏离初始值。推荐仓库由验收输入建议自动带入，属于初始值而不是用户改动。
  const initialRepoRows = useMemo<EvidenceRepoRow[]>(() => {
    if (!recommendedRepo) return [emptyEvidenceRepoRow()];
    const candidate = candidates.find((item) => item.repo_id === recommendedRepo);
    if (candidate) return [applyCandidateToRepoRow(emptyEvidenceRepoRow(), candidate)];
    const delivery = deliveries.find((item) => item.repo_id === recommendedRepo);
    if (delivery) {
      return [
        {
          ...emptyEvidenceRepoRow(),
          repo_id: recommendedRepo,
          delivery_id: delivery.id,
          commit_algorithm: delivery.commit_algorithm,
          commit_oid: delivery.commit_oid,
        },
      ];
    }
    return [{ ...emptyEvidenceRepoRow(), repo_id: recommendedRepo }];
  }, [recommendedRepo, candidates, deliveries, availabilityChecks]);

  const dirty =
    method !== "automated_test" ||
    sourceKind !== "automation_run" ||
    result !== "pass" ||
    selectedItemIds.length > 0 ||
    JSON.stringify(repoRows) !== JSON.stringify(initialRepoRows) ||
    JSON.stringify(materialRows) !== JSON.stringify([{ material_id: "", material_revision: "" }]) ||
    commandsText !== "" ||
    report !== "" ||
    notes !== "" ||
    supersedesId !== "";

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    const selected = itemOptions.filter((option) => selectedItemIds.includes(option.item_id));
    if (selected.length === 0) {
      setFormError("证据至少要回答一个验收项");
      return;
    }
    if (!(SOURCE_KINDS_BY_METHOD[method] ?? []).includes(sourceKind)) {
      setFormError("验证方式与证据来源不一致");
      return;
    }
    const repoPayload: NonNullable<EvidenceInput["repos"]> = [];
    for (let index = 0; index < repoRows.length; index += 1) {
      const row = repoRows[index];
      if (!row) continue;
      const touched =
        row.repo_id.trim() !== "" ||
        row.commit_oid.trim() !== "" ||
        row.candidate_id !== "" ||
        row.delivery_id !== "" ||
        row.target_node_id !== "" ||
        row.availability_check_id !== "";
      if (!touched) continue;
      const n = index + 1;
      const repoId = row.repo_id.trim();
      if (!repoId) {
        setFormError(`证据仓库 ${n} 还缺逻辑仓库`);
        return;
      }
      if (!row.candidate_id && !row.delivery_id) {
        setFormError(`证据仓库 ${n} 必须且只能关联一个当前候选或一份已登记交付`);
        return;
      }
      if (!row.commit_oid.trim()) {
        setFormError(`证据仓库 ${n} 还缺完整的提交对象 ID`);
        return;
      }
      repoPayload.push({
        repo_id: repoId,
        ...(row.candidate_id ? { candidate_id: row.candidate_id } : {}),
        ...(row.delivery_id ? { delivery_id: row.delivery_id } : {}),
        commit_algorithm: row.commit_algorithm,
        commit_oid: row.commit_oid.trim(),
        ...(row.target_node_id.trim() ? { target_node_id: row.target_node_id.trim() } : {}),
        ...(row.availability_check_id.trim()
          ? { availability_check_id: row.availability_check_id.trim() }
          : {}),
        ...(row.note.trim() ? { note: row.note.trim() } : {}),
      });
    }
    const materialPayload: NonNullable<EvidenceInput["materials"]> = [];
    for (let index = 0; index < materialRows.length; index += 1) {
      const row = materialRows[index];
      if (!row || !row.material_id.trim()) continue;
      const n = index + 1;
      const revisionText = row.material_revision.trim();
      if (revisionText === "") {
        materialPayload.push({ material_id: row.material_id.trim(), material_revision: 0 });
        continue;
      }
      const revision = Number(revisionText);
      if (!Number.isInteger(revision) || revision <= 0) {
        setFormError(`证据材料 ${n} 的版本号必须是正整数`);
        return;
      }
      materialPayload.push({ material_id: row.material_id.trim(), material_revision: revision });
    }
    const commands = commandsText
      .split("\n")
      .map((line) => line.trim())
      .filter((line) => line.length > 0);
    setFormError(null);
    const payload: EvidenceInput = {
      source_kind: sourceKind,
      verification_method: method,
      result,
      items: selected.map((option) => ({
        item_id: option.item_id,
        ...(option.revision > 0 ? { item_revision: option.revision } : {}),
      })),
      ...(repoPayload.length > 0 ? { repos: repoPayload } : {}),
      ...(materialPayload.length > 0
        ? {
            materials: materialPayload.map((item) => ({
              material_id: item.material_id,
              material_revision: item.material_revision,
            })),
          }
        : {}),
      ...(commands.length > 0 ? { commands } : {}),
      ...(report.trim() ? { report: report.trim() } : {}),
      ...(notes.trim() ? { notes: notes.trim() } : {}),
      ...(supersedesId.trim() ? { supersedes_id: supersedesId.trim() } : {}),
    };
    void action.run(async () => {
      const response = await client.createEvidence(taskId, payload);
      pushToast(
        response.conflictIds.length > 0
          ? {
              kind: "warning",
              text: `已登记证据 ${response.evidence.id}，但新开 ${response.conflictIds.length} 条证据冲突`,
            }
          : { kind: "ok", text: `已登记验收证据 ${response.evidence.id}` },
      );
      onClose();
      await onDone();
    });
  };

  return (
    <Drawer
      open
      width="lg"
      title="登记验收证据"
      subtitle="回答验收项时带上精确的验收项修订，并固定输入版本"
      onClose={() => {
        if (!action.busy) onClose();
      }}
      dirty={dirty}
    >
      <form
        aria-label="验收证据登记表单"
        style={{ display: "flex", flexDirection: "column", gap: 12 }}
        onSubmit={submit}
      >
        <p className="label section__note">
          验证方式与证据来源必须匹配：自动化测试对应自动化运行报告，人工测试对应人工执行记录，人工评审对应人工评审记录，混合验证可用任意来源。自动化测试与混合验证要附复核报告正文，否则证据会记为未核实。
        </p>

        <Field label="验证方式">
          <Select aria-label="验证方式" value={method} onChange={(ev) => changeMethod(ev.target.value)}>
            {Object.keys(SOURCE_KINDS_BY_METHOD).map((option) => (
              <option key={option} value={option}>
                {verificationMethodLabel(option)}（{option}）
              </option>
            ))}
          </Select>
        </Field>
        <Field label="证据来源" hint="只列出与当前验证方式兼容的来源。">
          <Select aria-label="证据来源" value={sourceKind} onChange={(ev) => setSourceKind(ev.target.value)}>
            {compatibleSourceKinds.map((kind) => (
              <option key={kind} value={kind}>
                {sourceKindLabel(kind)}（{kind}）
              </option>
            ))}
          </Select>
        </Field>
        <Field label="证据结论">
          <Select aria-label="证据结论" value={result} onChange={(ev) => setResult(ev.target.value)}>
            <option value="pass">通过（pass）</option>
            <option value="fail">失败（fail）</option>
            <option value="incomplete">未完成（incomplete）</option>
          </Select>
        </Field>

        <fieldset className="itemset">
          <legend className="label">本次证据回答的验收项（自动带上当前修订）</legend>
          {itemOptions.length === 0 && <p className="label">还没有可选的验收项。</p>}
          {itemOptions.map((option) => (
            <CheckField
              key={option.item_id}
              label={`${option.stable_key} · ${option.text}${
                option.verification_method ? `（${verificationMethodLabel(option.verification_method)} · 修订 ${option.revision}）` : ""
              }`}
              checked={selectedItemIds.includes(option.item_id)}
              onChange={(checked) => toggleItem(option.item_id, checked)}
            />
          ))}
        </fieldset>

        <div>
          <p className="label">关联仓库版本（固定到当前候选或一份已登记交付）：</p>
          {repoRows.map((row, index) => {
            const n = index + 1;
            const candidate = candidates.find((item) => item.repo_id === row.repo_id);
            const repoDeliveries = deliveries.filter((delivery) => delivery.repo_id === row.repo_id);
            const currentSource = row.candidate_id
              ? `candidate:${row.candidate_id}`
              : row.delivery_id
                ? `delivery:${row.delivery_id}`
                : "";
            return (
              <div className="itemset" key={index} role="group" aria-label={`证据仓库输入 ${n}`}>
                <Field label={`逻辑仓库（证据仓库 ${n}）`}>
                  {repositories.length > 0 ? (
                    <Select
                      aria-label={`证据仓库 ${n} 逻辑仓库`}
                      value={row.repo_id}
                      onChange={(ev) => changeRepo(index, ev.target.value)}
                    >
                      <option value="">选择逻辑仓库…</option>
                      {repositories.map((repo) => (
                        <option key={repo.id} value={repo.id}>
                          {repo.logical_key}
                        </option>
                      ))}
                    </Select>
                  ) : (
                    <TextInput
                      aria-label={`证据仓库 ${n} 逻辑仓库`}
                      mono
                      value={row.repo_id}
                      placeholder="例如：repo-1"
                      onChange={(ev) => setRepoRow(index, { repo_id: ev.target.value, candidate_id: "", delivery_id: "" })}
                    />
                  )}
                </Field>
                {(candidate || repoDeliveries.length > 0) && (
                  <Field label={`版本来源（证据仓库 ${n}）`} hint="必须且只能关联一个当前候选或一份已登记交付。">
                    <Select
                      aria-label={`证据仓库 ${n} 版本来源`}
                      value={currentSource}
                      onChange={(ev) => changeRepoVersion(index, ev.target.value)}
                    >
                      <option value="">选择版本来源…</option>
                      {candidate && (
                        <option value={`candidate:${candidate.candidate_id}`}>
                          当前候选 {candidate.candidate_id} · {candidate.commit_algorithm} {shortOid(candidate.commit_oid)}
                        </option>
                      )}
                      {repoDeliveries.map((delivery) => (
                        <option key={delivery.id} value={`delivery:${delivery.id}`}>
                          已登记交付 {delivery.id} · {delivery.commit_algorithm} {shortOid(delivery.commit_oid)}
                        </option>
                      ))}
                    </Select>
                  </Field>
                )}
                <Field label={`提交对象 ID（证据仓库 ${n}）`}>
                  <TextInput
                    aria-label={`证据仓库 ${n} 提交对象 ID`}
                    mono
                    value={row.commit_oid}
                    placeholder="40 位或 64 位完整提交 ID"
                    onChange={(ev) => setRepoRow(index, { commit_oid: ev.target.value })}
                  />
                </Field>
                {runHeads.length > 0 && (
                  <Field
                    label={`从 Run 带入提交（证据仓库 ${n}）`}
                    hint="用当前任务里某次运行工作树上的最新提交填入提交对象 ID 与算法；带入后请核对与所选候选 / 交付的提交一致。"
                  >
                    <Select
                      aria-label={`证据仓库 ${n} 从 Run 带入`}
                      value=""
                      onChange={(ev) => {
                        const head = runHeads.find((item) => item.run_id === ev.target.value);
                        if (!head) return;
                        setRepoRow(index, {
                          commit_oid: head.head_oid,
                          commit_algorithm: head.head_oid.length === 64 ? "sha256" : "sha1",
                          ...(row.repo_id === "" && head.repo_id ? { repo_id: head.repo_id } : {}),
                        });
                      }}
                    >
                      <option value="">选择运行工作树里的提交…</option>
                      {runHeads.map((head) => (
                        <option key={head.run_id} value={head.run_id}>
                          {runHeadLabel(head)}
                        </option>
                      ))}
                    </Select>
                  </Field>
                )}
                <Field label={`目标节点（证据仓库 ${n}，可选）`}>
                  {nodes.length > 0 ? (
                    <Select
                      aria-label={`证据仓库 ${n} 目标节点`}
                      value={row.target_node_id}
                      onChange={(ev) => setRepoRow(index, { target_node_id: ev.target.value })}
                    >
                      <option value="">不指定</option>
                      {nodes.map((node) => (
                        <option key={node.id} value={node.id}>
                          {node.display_name} · {node.id}
                        </option>
                      ))}
                    </Select>
                  ) : (
                    <TextInput
                      aria-label={`证据仓库 ${n} 目标节点`}
                      mono
                      value={row.target_node_id}
                      placeholder="例如：node-1"
                      onChange={(ev) => setRepoRow(index, { target_node_id: ev.target.value })}
                    />
                  )}
                </Field>
                <Field
                  label={`可用性检查 ID（证据仓库 ${n}，可选）`}
                  hint="只认节点观测（node_observed）且可取得的检查；客户端自报不能作为可用性证据。"
                >
                  {availabilityCheckOptions.length > 0 ? (
                    <Select
                      aria-label={`证据仓库 ${n} 可用性检查 ID`}
                      value={row.availability_check_id}
                      onChange={(ev) => setRepoRow(index, { availability_check_id: ev.target.value })}
                    >
                      <option value="">不使用可用性检查</option>
                      {row.availability_check_id !== "" &&
                        !availabilityCheckOptions.some((check) => check.id === row.availability_check_id) && (
                          <option value={row.availability_check_id}>{row.availability_check_id}</option>
                        )}
                      {availabilityCheckOptions.map((check) => (
                        <option key={check.id} value={check.id}>
                          {availabilityCheckOptionLabel(check)}
                        </option>
                      ))}
                    </Select>
                  ) : (
                    <TextInput
                      aria-label={`证据仓库 ${n} 可用性检查 ID`}
                      mono
                      value={row.availability_check_id}
                      placeholder="例如：chk-1"
                      onChange={(ev) => setRepoRow(index, { availability_check_id: ev.target.value })}
                    />
                  )}
                </Field>
                <Field label={`输入备注（证据仓库 ${n}，可选）`}>
                  <TextInput
                    aria-label={`证据仓库 ${n} 备注`}
                    value={row.note}
                    onChange={(ev) => setRepoRow(index, { note: ev.target.value })}
                  />
                </Field>
                <button
                  type="button"
                  className="button button--sm button--quiet"
                  disabled={action.busy || repoRows.length === 1}
                  onClick={() => setRepoRows((prev) => prev.filter((_, i) => i !== index))}
                >
                  移除仓库输入 {n}
                </button>
              </div>
            );
          })}
          <button
            type="button"
            className="button button--sm"
            disabled={action.busy}
            onClick={() => setRepoRows((prev) => [...prev, emptyEvidenceRepoRow()])}
          >
            添加仓库输入
          </button>
        </div>

        <div>
          <p className="label">关联项目材料版本（可选）：</p>
          {materialRows.map((row, index) => {
            const n = index + 1;
            return (
              <div className="itemset" key={index} role="group" aria-label={`证据材料输入 ${n}`}>
                <Field label={`材料（证据材料 ${n}）`}>
                  {materials.length > 0 ? (
                    <Select
                      aria-label={`证据材料 ${n} 材料`}
                      value={row.material_id}
                      onChange={(ev) => {
                        const material = materials.find((item) => item.id === ev.target.value);
                        setMaterialRow(index, {
                          material_id: ev.target.value,
                          ...(material ? { material_revision: String(material.current_revision) } : {}),
                        });
                      }}
                    >
                      <option value="">选择项目材料…</option>
                      {materials.map((material) => (
                        <option key={material.id} value={material.id}>
                          {material.name} · 当前版本 {material.current_revision}
                        </option>
                      ))}
                    </Select>
                  ) : (
                    <TextInput
                      aria-label={`证据材料 ${n} 材料`}
                      mono
                      value={row.material_id}
                      placeholder="例如：mat-1"
                      onChange={(ev) => setMaterialRow(index, { material_id: ev.target.value })}
                    />
                  )}
                </Field>
                <Field label={`材料版本（证据材料 ${n}）`} hint="留空表示使用当前版本；填写时必须是存在的版本号。">
                  <TextInput
                    aria-label={`证据材料 ${n} 材料版本`}
                    mono
                    value={row.material_revision}
                    placeholder="留空使用当前版本"
                    onChange={(ev) => setMaterialRow(index, { material_revision: ev.target.value })}
                  />
                </Field>
                <button
                  type="button"
                  className="button button--sm button--quiet"
                  disabled={action.busy || materialRows.length === 1}
                  onClick={() => setMaterialRows((prev) => prev.filter((_, i) => i !== index))}
                >
                  移除材料输入 {n}
                </button>
              </div>
            );
          })}
          <button
            type="button"
            className="button button--sm"
            disabled={action.busy}
            onClick={() => setMaterialRows((prev) => [...prev, { material_id: "", material_revision: "" }])}
          >
            添加材料输入
          </button>
        </div>

        <Field label="执行命令（每行一条，可选）">
          <TextArea
            aria-label="执行命令"
            rows={3}
            value={commandsText}
            placeholder={"go test ./...\nnpm test"}
            onChange={(ev) => setCommandsText(ev.target.value)}
          />
        </Field>
        <Field label="复核报告正文" hint="自动化测试与混合验证需要附复核报告正文，否则证据会记为未核实（unverified）。">
          <TextArea
            aria-label="复核报告正文"
            rows={4}
            value={report}
            placeholder="贴入测试输出摘要或人工复核报告正文"
            onChange={(ev) => setReport(ev.target.value)}
          />
        </Field>
        <Field label="证据备注（可选）">
          <TextInput aria-label="证据备注" value={notes} onChange={(ev) => setNotes(ev.target.value)} />
        </Field>
        <Field label="替代旧证据 ID（可选）" hint="以新报告替代一条旧证据；被替代的旧记录仍保留可查。">
          <TextInput
            aria-label="替代旧证据 ID"
            mono
            value={supersedesId}
            placeholder="例如：ev-1"
            onChange={(ev) => setSupersedesId(ev.target.value)}
          />
        </Field>

        <Alert message={formError} />
        <Alert message={action.error} />
        <div className="form-row">
          <button type="submit" className="button button--primary" disabled={action.busy}>
            提交验收证据
          </button>
          <button type="button" className="button button--quiet" disabled={action.busy} onClick={onClose}>
            先不登记
          </button>
        </div>
      </form>
    </Drawer>
  );
}

// ------------------------------------------------------------ 证据冲突裁决弹窗

function ConflictReviewDialog(props: {
  client: LuWuClient;
  taskId: string;
  taskRevision: number;
  conflict: EvidenceConflictView;
  evidence: EvidenceSummaryView[];
  itemLabel: (itemId: string) => string;
  onClose: () => void;
  onDone: () => Promise<void>;
}): JSX.Element {
  const { client, taskId, taskRevision, conflict, evidence, itemLabel, onClose, onDone } = props;
  const [decision, setDecision] = useState("superseded_by_retest");
  const [replacementId, setReplacementId] = useState("");
  const [reason, setReason] = useState("");
  const [formError, setFormError] = useState<string | null>(null);
  const action = useAction();
  const dirty = useDirtySnapshot({ decision, replacementId, reason });

  const eligibleReplacements = evidence.filter(
    (item) =>
      item.validity === "current" &&
      item.result === "pass" &&
      item.items?.some((ref) => ref.item_id === conflict.item_id) &&
      !conflict.members.includes(item.id),
  );

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    const trimmedReason = reason.trim();
    if (!trimmedReason) {
      setFormError("必须写明裁决原因");
      return;
    }
    if (decision === "superseded_by_retest" && !replacementId.trim()) {
      setFormError("以复测替代必须指明同验收项的替代证据");
      return;
    }
    setFormError(null);
    void action.run(async () => {
      await client.reviewEvidenceConflict(
        taskId,
        conflict.id,
        {
          decision,
          reason: trimmedReason,
          ...(decision === "superseded_by_retest" ? { replacement_evidence_id: replacementId.trim() } : {}),
        },
        taskRevision,
      );
      pushToast({ kind: "ok", text: `已裁决证据冲突 ${conflict.id}` });
      onClose();
      await onDone();
    });
  };

  return (
    <ModalDialog
      open
      title="裁决证据冲突"
      subtitle={`冲突 ${conflict.id} · 验收项 ${itemLabel(conflict.item_id)}`}
      onClose={() => {
        if (!action.busy) onClose();
      }}
      dirty={dirty}
    >
      <form
        aria-label="证据冲突裁决表单"
        style={{ display: "flex", flexDirection: "column", gap: 12 }}
        onSubmit={submit}
      >
        <p className="label section__note">
          互相矛盾的证据：{conflict.members.length > 0 ? conflict.members.join("、") : "—"}。裁决保留两份报告与复核记录，不等于强制通过。
        </p>
        <Field label="裁决结论">
          <Select aria-label="裁决结论" value={decision} onChange={(ev) => setDecision(ev.target.value)}>
            {CONFLICT_DECISION_OPTIONS.map((option) => (
              <option key={option.value} value={option.value}>
                {option.label}（{option.value}）
              </option>
            ))}
          </Select>
        </Field>
        {decision === "superseded_by_retest" && (
          <Field
            label="替代证据 ID"
            hint="必须是同验收项、当前有效、结论为通过且不在本冲突成员里的新报告。"
          >
            {eligibleReplacements.length > 0 ? (
              <Select
                aria-label="替代证据 ID"
                value={replacementId}
                onChange={(ev) => setReplacementId(ev.target.value)}
              >
                <option value="">选择替代证据…</option>
                {eligibleReplacements.map((item) => (
                  <option key={item.id} value={item.id}>
                    {item.id} · {verificationMethodLabel(item.verification_method)} · {resultLabel(item.result)}
                  </option>
                ))}
              </Select>
            ) : (
              <TextInput
                aria-label="替代证据 ID"
                mono
                value={replacementId}
                placeholder="例如：ev-2"
                onChange={(ev) => setReplacementId(ev.target.value)}
              />
            )}
          </Field>
        )}
        <Field label="裁决原因">
          <TextInput
            aria-label="裁决原因"
            value={reason}
            placeholder="例如：重跑后新报告覆盖旧结论"
            onChange={(ev) => setReason(ev.target.value)}
          />
        </Field>
        <Alert message={formError} />
        <Alert message={action.error} />
        <div className="form-row">
          <button type="submit" className="button button--primary" disabled={action.busy}>
            提交裁决
          </button>
          <button type="button" className="button button--quiet" disabled={action.busy} onClick={onClose}>
            先不裁决
          </button>
        </div>
      </form>
    </ModalDialog>
  );
}

// ------------------------------------------------------------------- 标签

export function taskStateLabel(state: string): string {
  switch (state) {
    case "draft":
      return "草稿";
    case "accepted":
      return "已验收";
    case "rejected":
      return "已打回";
    case "cancelled":
      return "已取消";
    case "archived":
      return "已归档";
    default:
      return state;
  }
}

function decisionLabel(action: string): string {
  switch (action) {
    case "accepted":
      return "验收通过";
    case "rejected":
      return "验收打回";
    case "reopened":
      return "显式重开";
    default:
      return action;
  }
}
