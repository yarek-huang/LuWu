import { describe, expect, it } from "vitest";

import { LuWuClient } from "./client";

// 这一组用例只验证客户端外壳的安全边界：写动作一定带 CSRF 与幂等键，修订只在
// 调用方给出时才发 If-Match（没有修订的写就是盲写，服务端会拒），并且不改写
// 服务端返回的字段。

type Call = { url: string; init: RequestInit & { headers: Record<string, string> } };

function fakeFetch(data: unknown, calls: Call[]): typeof fetch {
  return (async (url: string, init: RequestInit) => {
    calls.push({ url: String(url), init: init as Call["init"] });
    return {
      ok: true,
      status: 200,
      text: async () => JSON.stringify({ data, request_id: "req-1" }),
    } as unknown as Response;
  }) as unknown as typeof fetch;
}

function clientWith(data: unknown): { client: LuWuClient; calls: Call[] } {
  const calls: Call[] = [];
  const client = new LuWuClient({ fetchImpl: fakeFetch(data, calls) });
  client.setCSRF("csrf-1");
  return { client, calls };
}

describe("客户端的写边界", () => {
  it("改名带 If-Match、CSRF 与幂等键", async () => {
    const { client, calls } = clientWith({ project: { id: "p1", name: "新名字", revision: 8 } });
    await client.renameProject("p1", "新名字", 7);

    expect(calls[0]?.url).toBe("/api/v1/projects/p1");
    expect(calls[0]?.init.method).toBe("PATCH");
    expect(calls[0]?.init.headers["If-Match"]).toBe("7");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBe("csrf-1");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ name: "新名字" });
  });

  it("没有修订的写不发 If-Match：不冒充带修订的请求", async () => {
    const { client, calls } = clientWith({ dispatch: { run_id: "run-1" } });
    await client.dispatch("asg-1", { preflight_id: "pf-1", plan_digest: "dig", confirmed: true });

    expect(calls[0]?.init.headers["If-Match"]).toBeUndefined();
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({
      preflight_id: "pf-1",
      plan_digest: "dig",
      confirmed: true,
    });
  });

  it("预检带分工修订，路径与既有接口一致", async () => {
    const { client, calls } = clientWith({ preflight: { preflight_id: "pf-1" } });
    await client.createPreflight("asg-1", { note: "第一次" }, 4);

    expect(calls[0]?.url).toBe("/api/v1/assignments/asg-1/preflights");
    expect(calls[0]?.init.headers["If-Match"]).toBe("4");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ note: "第一次" });
  });

  it("读动作不带幂等键与 If-Match", async () => {
    const { client, calls } = clientWith({ run: { run_id: "run-1" } });
    await client.getRun("run-1");

    expect(calls[0]?.init.method).toBe("GET");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toBeUndefined();
    expect(calls[0]?.init.headers["If-Match"]).toBeUndefined();
  });

  it("节点自报的请求体如实带上自报内容", async () => {
    const { client, calls } = clientWith({ check: { id: "cap-1" }, trusted: false, identity_state: "unverified" });
    await client.nodeCheck("node-1", {
      mode: "self_report",
      self_report: {
        claimed_version: "0.4.0",
        claimed_generation: 3,
        claimed_tools: [{ name: "codex", version: "1.2", available: true }],
      },
    });

    expect(calls[0]?.url).toBe("/api/v1/nodes/node-1/checks");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({
      mode: "self_report",
      self_report: {
        claimed_version: "0.4.0",
        claimed_generation: 3,
        claimed_tools: [{ name: "codex", version: "1.2", available: true }],
      },
    });
  });

  it("验收通过带 review_token 与任务修订", async () => {
    const { client, calls } = clientWith({ acceptance: { task_id: "task-1" }, task_state: "accepted" });
    await client.decideAcceptance("task-1", { decision: "pass", reason: "核对过", review_token: "tok-1" }, 5);

    expect(calls[0]?.url).toBe("/api/v1/tasks/task-1/acceptance");
    expect(calls[0]?.init.headers["If-Match"]).toBe("5");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({
      decision: "pass",
      reason: "核对过",
      review_token: "tok-1",
    });
  });
});
