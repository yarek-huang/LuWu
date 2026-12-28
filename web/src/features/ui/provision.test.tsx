import { fireEvent, render, screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type { LuWuClient, ProvisionJobView } from "../../api/client";
import {
  JOB_POLL_MS,
  ProvisionJobPanel,
  authBlockedMessages,
  hasClientMethod,
  isProvisionJobActive,
  isProvisionJobFailed,
  isProvisionJobSucceeded,
  isProvisionJobUnknown,
  jobStateLabel,
  useProvisionJobPoll,
} from "./provision";

const job = (over: Partial<ProvisionJobView> = {}): ProvisionJobView => ({
  id: "job-1",
  node_id: "node-1",
  state: "running",
  steps: [],
  kind: "node_provision",
  created_at: Date.UTC(2026, 2, 1, 12, 0, 0),
  ...over,
});

describe("托管任务的状态口径", () => {
  it("queued / running 才算进行中，只有进行中才继续轮询", () => {
    expect(isProvisionJobActive("queued")).toBe(true);
    expect(isProvisionJobActive("running")).toBe(true);
    expect(isProvisionJobActive("succeeded")).toBe(false);
    expect(isProvisionJobActive("failed")).toBe(false);
    expect(isProvisionJobActive("cancelled")).toBe(false);
    expect(isProvisionJobActive("unknown")).toBe(false);
  });

  it("failed 与 cancelled 允许重试，succeeded 与 unknown 不允许", () => {
    expect(isProvisionJobFailed("failed")).toBe(true);
    expect(isProvisionJobFailed("cancelled")).toBe(true);
    expect(isProvisionJobFailed("succeeded")).toBe(false);
    // unknown 不是失败：它只表示结果没记下来，节点仍被它挡住，需要人工核对。
    expect(isProvisionJobFailed("unknown")).toBe(false);
  });

  it("unknown、空值与任何不认识的状态都按「状态未知」处理，不被当成完成", () => {
    expect(isProvisionJobUnknown("unknown")).toBe(true);
    expect(isProvisionJobUnknown("")).toBe(true);
    expect(isProvisionJobUnknown(undefined)).toBe(true);
    expect(isProvisionJobUnknown("self-destructed")).toBe(true);
    expect(isProvisionJobUnknown("succeeded")).toBe(false);
    expect(isProvisionJobUnknown("running")).toBe(false);
    expect(isProvisionJobSucceeded("succeeded")).toBe(true);
    expect(isProvisionJobSucceeded("unknown")).toBe(false);
    expect(isProvisionJobSucceeded("self-destructed")).toBe(false);
  });

  it("状态翻成中文；不认识的状态原样显示而不是说成功", () => {
    expect(jobStateLabel("queued")).toBe("已排队");
    expect(jobStateLabel("running")).toBe("进行中");
    expect(jobStateLabel("succeeded")).toBe("已完成");
    expect(jobStateLabel("failed")).toBe("失败");
    expect(jobStateLabel("cancelled")).toBe("已取消");
    expect(jobStateLabel("unknown")).toBe("状态未知");
    expect(jobStateLabel("")).toBe("状态未知");
    expect(jobStateLabel("self-destructed")).toBe("self-destructed");
  });

  it("认证阻塞只认服务端给的失败原因与失败步骤明细，不看步骤名", () => {
    expect(authBlockedMessages(job({ state: "failed", error: "Permission denied (publickey)" }))).toEqual([
      "Permission denied (publickey)",
    ]);
    expect(
      authBlockedMessages(
        job({
          state: "failed",
          steps: [
            { name: "auth", state: "succeeded", detail: "已就绪" },
            { name: "install", state: "failed", detail: "ssh: 认证被拒绝" },
          ],
        }),
      ),
    ).toEqual(["ssh: 认证被拒绝"]);
    // 步骤名里带 auth 但明细与认证无关时不报成认证失败。
    expect(
      authBlockedMessages(
        job({
          state: "failed",
          error: "disk full",
          steps: [{ name: "auth", state: "failed", detail: "磁盘写满" }],
        }),
      ),
    ).toEqual([]);
  });

  it("hasClientMethod 按替身客户端实际实现的方法判断", () => {
    const bare = {} as LuWuClient;
    expect(hasClientMethod(bare, "getManagedNodes")).toBe(false);
    const withMethod = { getManagedNodes: vi.fn() } as unknown as LuWuClient;
    expect(hasClientMethod(withMethod, "getManagedNodes")).toBe(true);
  });
});

describe("任务面板", () => {
  it("按服务端顺序列出步骤日志与状态，成功之后不再给取消或重试", () => {
    render(
      <ProvisionJobPanel
        job={job({
          state: "succeeded",
          steps: [
            { name: "connect", state: "succeeded", detail: "ssh 握手完成" },
            { name: "install", state: "succeeded", detail: "hc 已装配" },
            { name: "observe", state: "skipped", detail: "没有需要重装的项目" },
          ],
        })}
        label="装配步骤日志"
        onCancel={() => undefined}
        onRetry={() => undefined}
      />,
    );

    const panel = screen.getByRole("region", { name: "装配步骤日志" });
    // 任务徽标与两个成功步骤都写着「已完成」：共三处。
    expect(within(panel).getAllByText("已完成")).toHaveLength(3);
    const steps = within(within(panel).getByLabelText("步骤日志")).getAllByRole("listitem");
    expect(steps).toHaveLength(3);
    expect(within(steps[0]!).getByText("connect")).toBeTruthy();
    expect(within(steps[0]!).getByText("ssh 握手完成")).toBeTruthy();
    expect(within(steps[2]!).getByText("已跳过")).toBeTruthy();
    expect(within(steps[2]!).getByText("没有需要重装的项目")).toBeTruthy();
    expect(within(panel).queryByRole("button", { name: "取消任务" })).toBeNull();
    expect(within(panel).queryByRole("button", { name: /重试/ })).toBeNull();
  });

  it("进行中的任务只给取消，不给重试；取消请求由服务端状态定结论", () => {
    const onCancel = vi.fn();
    const onRetry = vi.fn();
    render(
      <ProvisionJobPanel
        job={job({ state: "running" })}
        label="装配步骤日志"
        onCancel={onCancel}
        onRetry={onRetry}
      />,
    );

    const panel = screen.getByRole("region", { name: "装配步骤日志" });
    expect(within(panel).getByText("服务端还没有给出步骤记录。")).toBeTruthy();
    fireEvent.click(within(panel).getByRole("button", { name: "取消任务" }));
    expect(onCancel).toHaveBeenCalledTimes(1);
    expect(onRetry).not.toHaveBeenCalled();
    expect(within(panel).queryByRole("button", { name: /重试/ })).toBeNull();
  });

  it("失败与取消收场的任务给重试，不给取消", () => {
    const { rerender } = render(
      <ProvisionJobPanel
        job={job({ state: "failed", error: "远端装配失败" })}
        label="装配步骤日志"
        onCancel={() => undefined}
        onRetry={() => undefined}
      />,
    );
    let panel = screen.getByRole("region", { name: "装配步骤日志" });
    expect(within(panel).getByText("远端装配失败")).toBeTruthy();
    expect(within(panel).getByRole("button", { name: /重试/ })).toBeTruthy();
    expect(within(panel).queryByRole("button", { name: "取消任务" })).toBeNull();

    rerender(
      <ProvisionJobPanel
        job={job({ state: "cancelled" })}
        label="装配步骤日志"
        onCancel={() => undefined}
        onRetry={() => undefined}
      />,
    );
    panel = screen.getByRole("region", { name: "装配步骤日志" });
    expect(within(panel).getByText("已取消")).toBeTruthy();
    expect(within(panel).getByRole("button", { name: /重试/ })).toBeTruthy();
  });

  it("状态未知时给出核对路径而不是当成完成，也不给重试", () => {
    const onCheck = vi.fn();
    const onRetry = vi.fn();
    render(
      <ProvisionJobPanel
        job={job({ state: "unknown" })}
        label="装配步骤日志"
        onRetry={onRetry}
        onCheck={onCheck}
      />,
    );

    const panel = screen.getByRole("region", { name: "装配步骤日志" });
    expect(within(panel).getByText("状态未知，需要核对")).toBeTruthy();
    // unknown 只会让人去核对，绝不提供「重试」这条捷径。
    expect(within(panel).queryByRole("button", { name: /重试/ })).toBeNull();
    // 没接上结束入口时不出现这一块。
    expect(within(panel).queryByRole("button", { name: "已核对，结束此作业" })).toBeNull();
    fireEvent.click(within(panel).getByRole("button", { name: /重新核对状态/ }));
    expect(onCheck).toHaveBeenCalledTimes(1);
    expect(onRetry).not.toHaveBeenCalled();
  });

  it("结束未知作业要先在节点上核对过并显式勾选第二道确认，点下去才走取消接口", () => {
    const onResolve = vi.fn();
    const onRetry = vi.fn();
    render(
      <ProvisionJobPanel
        job={job({ state: "unknown" })}
        label="装配步骤日志"
        onRetry={onRetry}
        onResolve={onResolve}
      />,
    );

    const panel = screen.getByRole("region", { name: "装配步骤日志" });
    expect(panel.textContent).toContain("作业锁");
    const resolve = within(panel).getByRole("button", { name: "已核对，结束此作业" }) as HTMLButtonElement;
    // 未勾选之前按钮是锁住的：界面不替人认定远端已经核实过。
    expect(resolve.disabled).toBe(true);
    fireEvent.click(resolve);
    expect(onResolve).not.toHaveBeenCalled();

    fireEvent.click(within(panel).getByLabelText("我已在目标节点上核对过实际结果"));
    expect(resolve.disabled).toBe(false);
    fireEvent.click(resolve);
    expect(onResolve).toHaveBeenCalledTimes(1);
    expect(onRetry).not.toHaveBeenCalled();
  });

  it("换了另一条作业，上一回的确认勾选不带过来", () => {
    const { rerender } = render(
      <ProvisionJobPanel
        job={job({ id: "job-1", state: "unknown" })}
        label="装配步骤日志"
        onResolve={() => undefined}
      />,
    );
    fireEvent.click(screen.getByLabelText("我已在目标节点上核对过实际结果"));
    expect(
      (screen.getByRole("button", { name: "已核对，结束此作业" }) as HTMLButtonElement).disabled,
    ).toBe(false);

    rerender(
      <ProvisionJobPanel
        job={job({ id: "job-2", state: "unknown" })}
        label="装配步骤日志"
        onResolve={() => undefined}
      />,
    );
    expect(
      (screen.getByRole("button", { name: "已核对，结束此作业" }) as HTMLButtonElement).disabled,
    ).toBe(true);
  });

  it("认证被阻塞时单独提示下一步，手工重试仍然要人点", () => {
    const onRetry = vi.fn();
    render(
      <ProvisionJobPanel
        job={job({
          state: "failed",
          error: "Permission denied (publickey)",
          steps: [{ name: "connect", state: "failed", detail: "Permission denied (publickey)" }],
        })}
        label="装配步骤日志"
        onRetry={onRetry}
      />,
    );

    const blocked = screen.getByLabelText("认证被阻塞");
    expect(blocked.textContent).toContain("Permission denied (publickey)");
    expect(blocked.textContent).toContain("authorized_keys");
    expect(onRetry).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: /重试/ }));
    expect(onRetry).toHaveBeenCalledTimes(1);
  });
});

describe("任务轮询", () => {
  function PollHarness(props: {
    client: LuWuClient;
    job: ProvisionJobView | null;
    onJob: (job: ProvisionJobView) => void;
  }): null {
    useProvisionJobPoll(props.client, props.job, props.onJob, () => undefined);
    return null;
  }

  it("只在 queued / running 时按间隔轮询，任务有结论就停", async () => {
    vi.useFakeTimers();
    try {
      const getProvisionJob = vi.fn(async () => job({ state: "succeeded" }));
      const client = { getProvisionJob } as unknown as LuWuClient;
      const onJob = vi.fn();
      const { rerender } = render(
        <PollHarness client={client} job={job({ state: "running" })} onJob={onJob} />,
      );

      await vi.advanceTimersByTimeAsync(JOB_POLL_MS);
      expect(getProvisionJob).toHaveBeenCalledTimes(1);
      expect(getProvisionJob).toHaveBeenCalledWith("job-1");
      expect(onJob).toHaveBeenCalledTimes(1);

      // 服务端给出结论之后不再轮询：空转只会多打接口，不会带来新事实。
      rerender(<PollHarness client={client} job={job({ state: "succeeded" })} onJob={onJob} />);
      await vi.advanceTimersByTimeAsync(JOB_POLL_MS * 3);
      expect(getProvisionJob).toHaveBeenCalledTimes(1);
    } finally {
      vi.useRealTimers();
    }
  });

  it("替身客户端没有轮询方法时安静跳过，不报错也不猜状态", async () => {
    vi.useFakeTimers();
    try {
      const client = {} as LuWuClient;
      const onJob = vi.fn();
      render(<PollHarness client={client} job={job({ state: "queued" })} onJob={onJob} />);
      await vi.advanceTimersByTimeAsync(JOB_POLL_MS * 2);
      expect(onJob).not.toHaveBeenCalled();
    } finally {
      vi.useRealTimers();
    }
  });

  it("读任务状态失败时把原因交给 onError，不改写任务状态", async () => {
    vi.useFakeTimers();
    try {
      const getProvisionJob = vi.fn(async () => {
        throw new Error("读不到任务");
      });
      const client = { getProvisionJob } as unknown as LuWuClient;
      const onJob = vi.fn();
      const onError = vi.fn();
      function ErrorHarness(): null {
        useProvisionJobPoll(client, job({ state: "running" }), onJob, onError);
        return null;
      }
      render(<ErrorHarness />);
      await vi.advanceTimersByTimeAsync(JOB_POLL_MS);
      expect(onError).toHaveBeenCalledWith("读不到任务");
      expect(onJob).not.toHaveBeenCalled();
    } finally {
      vi.useRealTimers();
    }
  });
});
