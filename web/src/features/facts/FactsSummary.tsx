// 四类状态的展示：连接、进程、Agent、交付各自独立，不互相派生。
// 未上报与过期都如实显示，不用「正常」这类词把它们糊过去。

import type { FactView, FactsView } from "../../api/client";

const KIND_LABELS: Record<keyof FactsView, string> = {
  connection: "连接",
  process: "进程",
  agent: "Agent",
  delivery: "交付",
};

const STATUS_LABELS: Record<string, string> = {
  online: "在线",
  reconnecting: "重连中",
  offline: "离线",
  unreported: "未上报",
  preparing: "准备中",
  launch_unknown: "启动未确认",
  running: "运行中",
  exited: "已退出",
  stopped: "已停止",
  unknown: "待核对",
  working: "工作中",
  blocked: "等待人工",
  turn_done: "本轮结束",
  idle: "空闲",
  error: "报告错误",
  none: "无",
  review: "待审",
  pass: "通过",
  rejected: "打回",
  stale: "已过期",
};

export function statusText(status: string): string {
  return STATUS_LABELS[status] ?? status;
}

/** tickOf 用刻度区分「已核实」「注意」「未上报」三类，不做成评价。 */
export function tickOf(kind: keyof FactsView, fact: FactView): string {
  if (fact.stale) return "pending";
  if (kind === "agent" && fact.status === "unreported") return "pending";
  if (kind === "connection" && fact.status === "unreported") return "pending";
  if (fact.status === "blocked" || fact.status === "error") return "blocked";
  if (fact.status === "unknown" || fact.status === "launch_unknown") return "pending";
  if (fact.status === "offline") return "off";
  return "ok";
}

export function FactRow(props: { kind: keyof FactsView; fact: FactView }): JSX.Element {
  const { kind, fact } = props;
  return (
    <>
      <dt className="fact-matrix__term">
        <span className={`tick tick--${tickOf(kind, fact)}`} aria-hidden="true" />
        {KIND_LABELS[kind]}
      </dt>
      <dd className="fact-matrix__value">
        <span className="fact-matrix__status">{statusText(fact.status)}</span>
        {fact.source && <span className="four__source">{fact.source}</span>}
        {fact.stale && <span className="four__stale">已过期，不构成当前依据</span>}
      </dd>
    </>
  );
}

/**
 * FactsSummary 是收件箱用的紧凑四格事实条：四类都在，缺一不可。
 * 每个格子里先方刻度，再「维度 取值」——一行读出四类正交事实。
 */
export function FactsSummary(props: { facts: FactsView }): JSX.Element {
  const order: (keyof FactsView)[] = ["connection", "process", "agent", "delivery"];
  return (
    <span className="fact-strip" role="group" aria-label="四类状态">
      {order.map((kind) => {
        const fact = props.facts[kind];
        const tick = tickOf(kind, fact);
        return (
          <span
            key={kind}
            className={`fact-strip__cell fact-strip__cell--${tick}`}
            data-tick={tick}
          >
            <span className={`tick tick--${tick}`} aria-hidden="true" />
            <span className="fact-strip__text">
              {KIND_LABELS[kind]} {statusText(fact.status)}
            </span>
            {fact.stale && <span className="sr-only">（已过期）</span>}
          </span>
        );
      })}
    </span>
  );
}

/**
 * FactsBlock 是详情页的 2×2 四格事实矩阵：每格一个维度，
 * 展示主状态、观测来源，以及过期的醒目提示。
 */
export function FactsBlock(props: { facts: FactsView }): JSX.Element {
  const order: (keyof FactsView)[] = ["connection", "process", "agent", "delivery"];
  return (
    <dl className="four fact-matrix">
      {order.map((kind) => (
        <div className="fact-matrix__cell" key={kind}>
          <FactRow kind={kind} fact={props.facts[kind]} />
        </div>
      ))}
    </dl>
  );
}
