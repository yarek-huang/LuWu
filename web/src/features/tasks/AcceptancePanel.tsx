// 人工验收面板：读取验收视图（带 review_token）、通过或打回、显式重开。
//
// 口径与后端一致：
//   * 通过必须带上验收视图的 review_token，视图一变服务端就要求重读；
//   * 打回要说明原因，重开也要说明原因，旧快照保留不删；
//   * 只有把全部必需项判定的状态摆在同一张卡片里，人才能看出「能不能通过」。

import { useCallback, useEffect, useState } from "react";

import type { AcceptanceReviewView, LuWuClient } from "../../api/client";
import { Alert, Facts, InfoTip, TextInput, describeError, formatTime, useAction } from "../ui/controls";
import { BlockerList } from "./AssignmentPanel";

export type AcceptancePanelProps = {
  client: LuWuClient;
  taskId: string;
  taskRevision: number;
  taskState: string;
  /** 写动作之后刷新任务（修订与状态会变）。 */
  onChanged: () => Promise<void>;
};

export function AcceptancePanel(props: AcceptancePanelProps): JSX.Element {
  const { client, taskId, taskRevision, taskState, onChanged } = props;
  const [view, setView] = useState<AcceptanceReviewView | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [reason, setReason] = useState("");
  const [reopenReason, setReopenReason] = useState("");
  const [decision, setDecision] = useState<string | null>(null);
  const accept = useAction();
  const reopen = useAction();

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

  const review = view?.review;

  return (
    <section className="section" aria-label="验收">
      <h4 className="section__title">人工验收</h4>
      <p className="label section__note">
        通过要带上这份验收视图的令牌：条件未满足或视图已变化，服务端都会拒绝，不会替人放行。
      </p>
      <Alert message={loadError} />

      {view === null && <p className="label loading-line">正在读取验收视图……</p>}

      {view && review && (
        <div className="result" aria-label="验收视图">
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
          <BlockerList blockers={review.blockers} />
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
              {review.items.map((item) => (
                <li className="items__row" key={item.item_id}>
                  <span className={`tick tick--${item.satisfied ? "ok" : "blocked"}`} aria-hidden="true" />
                  <span className="items__text mono">{item.item_id}</span>
                  <span className="items__method">
                    {item.required ? "必需" : "可选"} · {item.satisfied ? "已满足" : "未满足"}
                  </span>
                </li>
              ))}
            </ul>
          )}
        </div>
      )}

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
      <div className="form-row">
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

      {(taskState === "accepted" || taskState === "rejected") && (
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
    </section>
  );
}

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
