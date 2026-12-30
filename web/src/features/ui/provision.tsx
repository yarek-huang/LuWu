// 托管装配与分发共用的任务面板：状态徽标、步骤日志、取消 / 重试、核对与认证阻塞提示。
//
// 后端口径（#60 迁移定义）：
//   * kind = node_provision（节点装配）/ repo_distribution（仓库分发）；
//   * state = queued / running / succeeded / failed / cancelled / unknown。
//
// 这里只呈现服务端给出的状态与步骤：
//   * 不认识的状态按「未知」处理，显示核对路径，不推断成成功；
//   * queued / running 才继续轮询，其余状态都停止，避免空转；
//   * unknown 的作业一直占着节点的作业锁（一次只允许一个未结束的任务），所以除了重新
//     核对状态，还要等人在节点上确认过实际结果、显式勾选第二道确认后，才允许用取消接口
//     把这条记录结案；unknown 立刻可用的「重试」是不给的；
//   * 取消只是请求，回执不当作远端已经停手，最终结论仍以服务端任务状态为准；
//   * 认证失败单独用阻塞提示讲清楚下一步，界面不会自动绕过认证。

import { useEffect, useRef, useState, type CSSProperties, type ReactNode } from "react";

import type { LuWuClient, ProvisionJobView } from "../../api/client";
import {
  Alert,
  CheckField,
  CopyButton,
  describeError,
  formatTime,
  type InfoContent,
} from "./controls";
import { IconAlertTriangle, IconCheck, IconRefresh } from "./icons";

/** JOB_POLL_MS 是轮询任务状态的间隔；任务离开 queued / running 就停止轮询。 */
export const JOB_POLL_MS = 2000;

const ACTIVE_STATES = new Set(["queued", "pending", "running", "in_progress", "started"]);

const OK_STATES = new Set(["succeeded", "success", "done", "completed", "ok"]);

const FAILED_STATES = new Set(["failed", "error", "cancelled", "canceled"]);

const UNKNOWN_STATE = "unknown";

const STEP_FAILED_STATES = new Set([
  "failed",
  "error",
  "blocked",
  "waiting",
  "denied",
  "cancelled",
  "canceled",
]);

// AUTH_PATTERN 只用来把认证相关的失败讲得更具体，不参与「是否失败」的判断。
const AUTH_PATTERN = /(auth|permission denied|publickey|unauthorized|认证|授权|凭据)/i;

const JOB_KIND_LABELS: Record<string, string> = {
  node_provision: "装配节点软件",
  repo_distribution: "分发仓库",
};

function stateKey(state: string | undefined | null): string {
  return (state ?? "").trim().toLowerCase();
}

/**
 * hasClientMethod 判断客户端（或测试替身）是否实现了某个方法。
 * 缺失时页面安静地退回旧行为，而不是抛错或编造状态。
 */
export function hasClientMethod(client: LuWuClient, name: string): boolean {
  return typeof (client as unknown as Record<string, unknown>)[name] === "function";
}

/** jobKindLabel 把后端 kind 翻成人话；不认识的 kind 原样显示。 */
export function jobKindLabel(kind: string | undefined | null): string {
  const key = (kind ?? "").trim();
  if (key === "") return "";
  return JOB_KIND_LABELS[key] ?? key;
}

/** isProvisionJobActive 判断任务是否仍在进行（queued / running），这期间才轮询。 */
export function isProvisionJobActive(state: string | undefined | null): boolean {
  return ACTIVE_STATES.has(stateKey(state));
}

/** isProvisionJobFailed 判断任务是否以失败或取消收场；这种状态才允许重试。 */
export function isProvisionJobFailed(state: string | undefined | null): boolean {
  return FAILED_STATES.has(stateKey(state));
}

/** isProvisionJobSucceeded 判断任务是否以成功收场；只有这种状态才看得到可信的结果证据。 */
export function isProvisionJobSucceeded(state: string | undefined | null): boolean {
  return OK_STATES.has(stateKey(state));
}

/**
 * isProvisionJobUnknown 判断任务状态是否无法确认（unknown、空值或任何不认识的状态）。
 * 无法确认不等于完成：界面显示核对路径，由人重新核对后再决定是否重试。
 */
export function isProvisionJobUnknown(state: string | undefined | null): boolean {
  const key = stateKey(state);
  if (key === "" || key === UNKNOWN_STATE) return true;
  return !ACTIVE_STATES.has(key) && !OK_STATES.has(key) && !FAILED_STATES.has(key);
}

export function jobStateLabel(state: string | undefined | null): string {
  switch (stateKey(state)) {
    case "queued":
      return "已排队";
    case "pending":
      return "待开始";
    case "running":
    case "in_progress":
      return "进行中";
    case "succeeded":
    case "success":
    case "done":
    case "completed":
      return "已完成";
    case "failed":
    case "error":
      return "失败";
    case "cancelled":
    case "canceled":
      return "已取消";
    case UNKNOWN_STATE:
      return "状态未知";
    case "":
      return "状态未知";
    default:
      return state ?? "状态未知";
  }
}

function stepStateLabel(state: string | undefined | null): string {
  switch (stateKey(state)) {
    case "queued":
    case "pending":
      return "待开始";
    case "running":
    case "in_progress":
      return "进行中";
    case "succeeded":
    case "success":
    case "ok":
    case "done":
    case "completed":
      return "已完成";
    case "skipped":
      return "已跳过";
    case "failed":
    case "error":
      return "失败";
    case "blocked":
    case "waiting":
      return "被阻塞";
    case "cancelled":
    case "canceled":
      return "已取消";
    case UNKNOWN_STATE:
    case "":
      return "状态未知";
    default:
      return state ?? "状态未知";
  }
}

/**
 * authBlockedMessages 找出与认证相关的阻塞信息（失败原因或失败步骤的明细）。
 * 只认服务端给出的字面内容，不把「步骤名里带 auth」当成认证失败。
 */
export function authBlockedMessages(job: ProvisionJobView): string[] {
  const out: string[] = [];
  const error = (job.error ?? "").trim();
  if (error !== "" && AUTH_PATTERN.test(error)) out.push(error);
  for (const step of job.steps ?? []) {
    const detail = (step.detail ?? "").trim();
    if (detail === "") continue;
    if (!STEP_FAILED_STATES.has(stateKey(step.state))) continue;
    if (!AUTH_PATTERN.test(detail)) continue;
    if (!out.includes(detail)) out.push(detail);
  }
  return out;
}

const AUTH_BOX: CSSProperties = { marginTop: 10 };
const UNKNOWN_BOX: CSSProperties = {
  marginTop: 10,
  padding: "8px 10px",
  border: "1px solid var(--fact-pending)",
  borderRadius: 4,
  background: "var(--fact-pending-soft)",
  color: "var(--text-primary)",
  fontSize: 12.5,
};
const UNKNOWN_TITLE: CSSProperties = {
  margin: "0 0 4px",
  fontSize: 13,
  fontWeight: 650,
  color: "var(--fact-pending)",
};
const ACTIONS: CSSProperties = { display: "flex", gap: 8, flexWrap: "wrap", marginTop: 10 };
const STEP_DETAIL: CSSProperties = { margin: "4px 0 0" };
const STEPS: CSSProperties = { marginTop: 10 };
// RESOLVE_BOX 是结束未知作业这一步的次级区块：和上面重新核对的按钮隔开，说明与第二道确认都在其中。
const RESOLVE_BOX: CSSProperties = { marginTop: 10, paddingTop: 10, borderTop: "1px solid var(--border-subtle)" };

/** 结束未知作业前的第二道确认：说明为什么要人去节点上看一眼，界面不替人判断。 */
const RESOLVE_CONFIRM_INFO: InfoContent = {
  summary:
    "勾选表示你已经到目标节点上确认过这次任务到底做成了没有。结束只把服务端的记录结案、释放节点的作业锁，不对节点重放写入。",
  constraints: ["核实不了就不要结束：先重新核对状态，或找主机所有者确认"],
  examples: [{ label: "在节点上看", value: "检查目标目录与已装的受管软件" }],
};

export type ProvisionJobPanelProps = {
  job: ProvisionJobView;
  /** 面板的无障碍名称，例如「装配步骤日志」。 */
  label: string;
  busy?: boolean;
  /**
   * 任务所属节点已归档时，标题行带「已归档」徽标（只有打开了「显示已归档」才会看到）。
   * 归档 = 逻辑删除（#88）：这时取消 / 重试 / 结束未知作业这些写按钮一律不渲染，
   * 只留步骤日志与「重新核对状态」这条只读路径。
   */
  archived?: boolean;
  cancelLabel?: string;
  retryLabel?: string;
  /** resolveLabel 是结束未知作业那一步的按钮文案。 */
  resolveLabel?: string;
  onCancel?: () => void;
  onRetry?: () => void;
  /** onCheck 重新读取任务状态：状态未知时的核对路径。 */
  onCheck?: () => void;
  /**
   * onResolve 结束一个状态未知的作业（走取消接口）：只把服务端的记录结案、释放这台
   * 主机的作业锁，不对节点重放任何写入。点之前必须先人工勾选第二道确认。
   */
  onResolve?: () => void;
  /** 面板下方的补充内容（例如分发结果里的观测证据与人工确认入口）。 */
  children?: ReactNode;
};

/** ProvisionJobPanel 是一张只读的任务卡：状态、步骤日志与取消 / 重试 / 核对入口。 */
export function ProvisionJobPanel(props: ProvisionJobPanelProps): JSX.Element {
  const { job, busy } = props;
  // 归档 = 逻辑删除（#88）：写按钮（取消 / 重试 / 结束未知作业）全收起，只留只读路径。
  const archivedJob = props.archived === true;
  const active = isProvisionJobActive(job.state);
  const failed = isProvisionJobFailed(job.state);
  const unknown = isProvisionJobUnknown(job.state);
  const authBlocked = authBlockedMessages(job);
  const steps = job.steps ?? [];
  const kindText = jobKindLabel(job.kind ?? job.type);
  // 结束未知作业是第二道确认：每次换了作业都要重新勾，不沿用上一条的勾选。
  const [resolved, setResolved] = useState(false);
  useEffect(() => {
    setResolved(false);
  }, [job.id]);

  return (
    <section className="result" aria-label={props.label}>
      <div className="row__headline">
        {jobStateBadge(job.state)}
        {props.archived && <span className="badge">已归档</span>}
        <span className="label mono">{job.id}</span>
        <CopyButton value={job.id} label="复制任务 ID" />
        {kindText !== "" && (
          <span className="label">
            类型 <span className="mono">{job.kind ?? job.type ?? ""}</span>（{kindText}）
          </span>
        )}
        <span className="label">{formatTime(job.created_at)}</span>
      </div>
      <Alert message={job.error} />

      {unknown && (
        <div style={UNKNOWN_BOX} role="note" aria-label="任务状态未知">
          <p style={UNKNOWN_TITLE}>状态未知，需要核对</p>
          <p className="label" style={{ margin: "0 0 6px" }}>
            服务端没有给出这次任务的确定结论（可能中途重启、或结果没有记下来）。界面不会把它当作完成，也不会自动重试。
            状态未知的作业会一直占着这台节点的作业锁：在核对清楚之前，节点不会接第二个任务。
          </p>
          {props.onCheck && (
            <button type="button" className="button button--sm" onClick={props.onCheck} disabled={busy}>
              <IconRefresh size={14} />
              重新核对状态
            </button>
          )}
          {props.onResolve && !archivedJob && (
            <div style={RESOLVE_BOX} role="group" aria-label="结束未知作业">
              <p className="label" style={{ margin: "0 0 6px" }}>
                到目标节点上核对过这次任务的实际结果、确认远端状态之后，才可以结束这条未知作业。结束会走取消接口把这条记录结案并释放节点的作业锁，不对节点重放任何写入，也不会自动重试。
              </p>
              <CheckField
                label="我已在目标节点上核对过实际结果"
                checked={resolved}
                onChange={setResolved}
                info={RESOLVE_CONFIRM_INFO}
              />
              <div style={ACTIONS}>
                <button
                  type="button"
                  className="button button--sm"
                  onClick={props.onResolve}
                  disabled={busy || !resolved}
                >
                  {props.resolveLabel ?? "已核对，结束此作业"}
                </button>
              </div>
            </div>
          )}
        </div>
      )}

      {authBlocked.length > 0 && (
        <div className="danger-zone" role="note" style={AUTH_BOX} aria-label="认证被阻塞">
          <p className="danger-zone__title">认证被阻塞</p>
          <p className="label" style={{ margin: "0 0 4px" }}>
            {authBlocked.join("；")}
          </p>
          <p className="label" style={{ margin: 0 }}>
            中央服务没能用这条凭据登录目标主机。请确认凭据引用指向的密钥已在对方的授权列表里（例如
            ~/.ssh/authorized_keys），或 SSH agent 里已经加载了对应密钥；界面不会自动重试或绕过认证，处理好后再显式重试。
          </p>
        </div>
      )}

      {steps.length === 0 ? (
        <p className="label" style={{ margin: "8px 0 0" }}>
          服务端还没有给出步骤记录。
        </p>
      ) : (
        <ol className="rows" aria-label="步骤日志" style={STEPS}>
          {steps.map((step, index) => (
            <li className="row row--stack" key={`${step.name || "step"}-${index}`}>
              <div>
                <div className="row__headline">
                  <span className="row__title mono">{step.name || "步骤"}</span>
                  {stepStateBadge(step.state)}
                </div>
                {step.detail && (
                  <p className="label" style={STEP_DETAIL}>
                    {step.detail}
                  </p>
                )}
              </div>
            </li>
          ))}
        </ol>
      )}

      {!archivedJob && ((props.onCancel && active) || (props.onRetry && failed)) && (
        <div style={ACTIONS}>
          {props.onCancel && active && (
            <button type="button" className="button button--sm" onClick={props.onCancel} disabled={busy}>
              {props.cancelLabel ?? "取消任务"}
            </button>
          )}
          {props.onRetry && failed && (
            <button
              type="button"
              className="button button--sm"
              onClick={props.onRetry}
              disabled={busy}
            >
              <IconRefresh size={14} />
              {props.retryLabel ?? "重试"}
            </button>
          )}
        </div>
      )}

      {props.children}
    </section>
  );
}

function jobStateBadge(state: string): JSX.Element {
  const key = stateKey(state);
  if (OK_STATES.has(key)) {
    return (
      <span className="badge badge--ok">
        <IconCheck size={12} />
        {jobStateLabel(state)}
      </span>
    );
  }
  if (FAILED_STATES.has(key)) {
    return (
      <span className="badge badge--danger">
        <IconAlertTriangle size={12} />
        {jobStateLabel(state)}
      </span>
    );
  }
  return <span className="badge badge--warning">{jobStateLabel(state)}</span>;
}

function stepStateBadge(state: string): JSX.Element {
  const key = stateKey(state);
  if (OK_STATES.has(key)) {
    return (
      <span className="badge badge--ok">
        <IconCheck size={12} />
        {stepStateLabel(state)}
      </span>
    );
  }
  if (key === "failed" || key === "error" || key === "blocked" || key === "denied") {
    return (
      <span className="badge badge--danger">
        <IconAlertTriangle size={12} />
        {stepStateLabel(state)}
      </span>
    );
  }
  if (key === "skipped" || key === "cancelled" || key === "canceled") {
    return <span className="badge">{stepStateLabel(state)}</span>;
  }
  return <span className="badge badge--warning">{stepStateLabel(state)}</span>;
}

/**
 * useProvisionJobPoll 按任务 id 轮询仍在进行的任务（queued / running）：
 * 拿到新状态就交给 onJob，读失败只在 onError 里报一次，不推断任务结果；
 * 任务离开 queued / running 或卸载时停止轮询。
 */
export function useProvisionJobPoll(
  client: LuWuClient,
  job: ProvisionJobView | null,
  onJob: (job: ProvisionJobView) => void,
  onError?: (message: string) => void,
): void {
  const jobId = job?.id ?? "";
  const active = job ? isProvisionJobActive(job.state) : false;
  const onJobRef = useRef(onJob);
  const onErrorRef = useRef(onError);
  onJobRef.current = onJob;
  onErrorRef.current = onError;

  useEffect(() => {
    if (jobId === "" || !active) return;
    // 替身客户端可能没有实现轮询方法：缺失时安静跳过，不报错也不猜状态。
    if (!hasClientMethod(client, "getProvisionJob")) return;
    let stop = false;
    const timer = window.setInterval(() => {
      if (stop) return;
      void Promise.resolve()
        .then(() => client.getProvisionJob(jobId))
        .then((next) => {
          if (stop || !next) return;
          onJobRef.current(next);
        })
        .catch((err) => {
          if (stop) return;
          onErrorRef.current?.(describeError(err));
        });
    }, JOB_POLL_MS);
    return () => {
      stop = true;
      window.clearInterval(timer);
    };
  }, [client, jobId, active]);
}
