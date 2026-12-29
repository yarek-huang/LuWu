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

describe("管理员口令登录与口令管理", () => {
  const sessionInfo = {
    session_id: "ses-1",
    actor_id: "act-1",
    csrf_token: "csrf-from-login",
    expires_at: 2_000_000,
    mode: "active",
    read_only: false,
    password_enabled: true,
  };

  it("sessionMethods 走 GET，不带 CSRF 与幂等键", async () => {
    const { client, calls } = clientWith({ password_enabled: true, mode: "active", read_only: false });
    const methods = await client.sessionMethods();

    expect(methods).toEqual({ password_enabled: true, mode: "active", read_only: false });
    expect(calls[0]?.url).toBe("/api/v1/session/methods");
    expect(calls[0]?.init.method).toBe("GET");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBeUndefined();
    expect(calls[0]?.init.headers["Idempotency-Key"]).toBeUndefined();
  });

  it("loginWithPassword 走正文 POST，不带 CSRF 与幂等键，成功后保存返回的 CSRF", async () => {
    const calls: Call[] = [];
    const client = new LuWuClient({ fetchImpl: fakeFetch(sessionInfo, calls) });
    // 即便客户端手里已有旧令牌，口令登录也不该带 CSRF。
    client.setCSRF("stale-csrf");

    const info = await client.loginWithPassword("correct horse battery");

    expect(info.csrf_token).toBe("csrf-from-login");
    expect(calls[0]?.url).toBe("/api/v1/session/password");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBeUndefined();
    expect(calls[0]?.init.headers["Idempotency-Key"]).toBeUndefined();
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ password: "correct horse battery" });

    // 之后的写动作带上刚换回来的 CSRF 令牌。
    await client.logout();
    expect(calls[1]?.init.headers["X-LuWu-CSRF"]).toBe("csrf-from-login");
  });

  it("setPassword 首次设置只传新口令，带 CSRF、不带幂等键", async () => {
    const { client, calls } = clientWith({ password_enabled: true, updated_at: 123 });
    const result = await client.setPassword("a-long-enough-password");

    expect(result).toEqual({ password_enabled: true, updated_at: 123 });
    expect(calls[0]?.url).toBe("/api/v1/session/password");
    expect(calls[0]?.init.method).toBe("PUT");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBe("csrf-1");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toBeUndefined();
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ new_password: "a-long-enough-password" });
  });

  it("setPassword 修改已有口令时同时传当前口令", async () => {
    const { client, calls } = clientWith({ password_enabled: true, updated_at: 456 });
    await client.setPassword("new-password-123", "old-password-123");

    expect(calls[0]?.init.method).toBe("PUT");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBe("csrf-1");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({
      current_password: "old-password-123",
      new_password: "new-password-123",
    });
  });

  it("clearPassword 走 POST /clear，带 CSRF、不带幂等键", async () => {
    const { client, calls } = clientWith({ password_enabled: false });
    const result = await client.clearPassword("old-password-123");

    expect(result).toEqual({ password_enabled: false });
    expect(calls[0]?.url).toBe("/api/v1/session/password/clear");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBe("csrf-1");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toBeUndefined();
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ current_password: "old-password-123" });
  });
});

describe("#65 闲置后端接口补齐：路径、动词、If-Match 与响应解包", () => {
  it("health 走 GET，不带 CSRF 与幂等键，直接返回健康报告", async () => {
    const report = {
      status: "ok",
      mode: "active",
      read_only: false,
      installation_id: "inst-1",
      schema_version: 10,
      version: "0.2.1",
    };
    const { client, calls } = clientWith(report);

    const got = await client.health();

    expect(got).toEqual(report);
    expect(calls[0]?.url).toBe("/api/v1/health");
    expect(calls[0]?.init.method).toBe("GET");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBeUndefined();
    expect(calls[0]?.init.headers["Idempotency-Key"]).toBeUndefined();
  });

  it("activateInstallation 走 POST /control/activation，正文带 confirm 与 reason", async () => {
    const activated = { installation_id: "inst-1", mode: "active", read_only: false, activated_at: 11 };
    const { client, calls } = clientWith(activated);

    const got = await client.activateInstallation("现场已核对");

    expect(got).toEqual(activated);
    expect(calls[0]?.url).toBe("/api/v1/control/activation");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["X-LuWu-CSRF"]).toBe("csrf-1");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ confirm: true, reason: "现场已核对" });
  });

  it("updateNode 走 PATCH /nodes/{id}，带 If-Match 与展示字段", async () => {
    const { client, calls } = clientWith({ node: { id: "node-1", revision: 3 } });

    const got = await client.updateNode("node-1", { display_name: "新名字", allowed_root: "/srv/x" }, 2);

    expect(got).toEqual({ id: "node-1", revision: 3 });
    expect(calls[0]?.url).toBe("/api/v1/nodes/node-1");
    expect(calls[0]?.init.method).toBe("PATCH");
    expect(calls[0]?.init.headers["If-Match"]).toBe("2");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ display_name: "新名字", allowed_root: "/srv/x" });
  });

  it("updateBot 只发送给出的字段，带 If-Match", async () => {
    const { client, calls } = clientWith({ bot: { id: "bot-1", revision: 5 } });

    const got = await client.updateBot("bot-1", { enabled: false }, 4);

    expect(got).toEqual({ id: "bot-1", revision: 5 });
    expect(calls[0]?.url).toBe("/api/v1/bots/bot-1");
    expect(calls[0]?.init.method).toBe("PATCH");
    expect(calls[0]?.init.headers["If-Match"]).toBe("4");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ enabled: false });
  });

  it("updateTask 走 PATCH /tasks/{id}，带 If-Match 并解包 task", async () => {
    const updated = { id: "task-1", title: "改过的标题", revision: 4 };
    const { client, calls } = clientWith({ task: updated });

    const got = await client.updateTask(
      "task-1",
      {
        title: "改过的标题",
        goal: "新目标",
        acceptance_items: [
          { stable_key: "k1", text: "验收项一", required: true, verification_method: "automated_test", change_reason: "补充" },
        ],
        reason: "补验收项",
      },
      3,
    );

    expect(got).toEqual(updated);
    expect(calls[0]?.url).toBe("/api/v1/tasks/task-1");
    expect(calls[0]?.init.method).toBe("PATCH");
    expect(calls[0]?.init.headers["If-Match"]).toBe("3");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({
      title: "改过的标题",
      goal: "新目标",
      acceptance_items: [
        { stable_key: "k1", text: "验收项一", required: true, verification_method: "automated_test", change_reason: "补充" },
      ],
      reason: "补验收项",
    });
  });

  it("updateAssignment 走 PATCH /assignments/{id}，带 If-Match 与前置条件", async () => {
    const updated = { id: "asg-1", revision: 3 };
    const { client, calls } = clientWith({ assignment: updated });

    const got = await client.updateAssignment(
      "asg-1",
      {
        binding_id: "bind-1",
        goal: "补绑后继续",
        prerequisites: [{ kind: "upstream_delivered", upstream_assignment_id: "asg-0" }],
        reason: "补绑仓库",
      },
      2,
    );

    expect(got).toEqual(updated);
    expect(calls[0]?.url).toBe("/api/v1/assignments/asg-1");
    expect(calls[0]?.init.method).toBe("PATCH");
    expect(calls[0]?.init.headers["If-Match"]).toBe("2");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({
      binding_id: "bind-1",
      goal: "补绑后继续",
      prerequisites: [{ kind: "upstream_delivered", upstream_assignment_id: "asg-0" }],
      reason: "补绑仓库",
    });
  });

  it("releaseBotSlot 走 POST /runs/{id}/bot-slot-releases，正文带计费风险确认", async () => {
    const release = {
      release_id: "rel-1",
      run_id: "run-1",
      isolation_id: "iso-1",
      reason: "用户确认释放",
      released_at: 99,
      assignment_still_occupied: true,
      old_process_risk: true,
    };
    const { client, calls } = clientWith({ bot_slot_release: release });

    const got = await client.releaseBotSlot("run-1", { reason: "用户确认释放", billing_risk_acknowledged: true });

    expect(got).toEqual(release);
    expect(calls[0]?.url).toBe("/api/v1/runs/run-1/bot-slot-releases");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["If-Match"]).toBeUndefined();
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({
      reason: "用户确认释放",
      billing_risk_acknowledged: true,
    });
  });

  it("listMaterials 与 createMaterial 对准项目材料接口", async () => {
    const { client, calls } = clientWith({
      materials: [{ id: "mat-1", name: "约定", current_revision: 1 }],
      project_id: "proj-1",
    });

    const list = await client.listMaterials("proj-1");
    expect(list).toHaveLength(1);
    expect(list[0]?.id).toBe("mat-1");
    expect(calls[0]?.url).toBe("/api/v1/projects/proj-1/materials");
    expect(calls[0]?.init.method).toBe("GET");
    expect(calls[0]?.init.headers["Idempotency-Key"]).toBeUndefined();

    const second = clientWith({ material: { id: "mat-1", name: "约定", current_revision: 1 } });
    const created = await second.client.createMaterial("proj-1", {
      name: "约定",
      scope: "project",
      sensitivity: "normal",
      content: "内容",
    });
    expect(created.id).toBe("mat-1");
    expect(second.calls[0]?.url).toBe("/api/v1/projects/proj-1/materials");
    expect(second.calls[0]?.init.method).toBe("POST");
    expect(JSON.parse(String(second.calls[0]?.init.body))).toEqual({
      name: "约定",
      scope: "project",
      sensitivity: "normal",
      content: "内容",
    });
  });

  it("createMaterialVersion 带 If-Match，解包新版本与修订", async () => {
    const version = {
      revision: 2,
      content_digest: "sha256:abc",
      byte_size: 10,
      blob_ref: "blob:sha256:abc",
      confirmed_by: "act-1",
      created_at: 5,
      authorized: false,
    };
    const { client, calls } = clientWith({
      material: { id: "mat-1", current_revision: 2, sensitivity: "sensitive" },
      version,
    });

    const got = await client.createMaterialVersion("mat-1", { content: "新内容", note: "补充" }, 1);

    expect(got).toEqual({ materialId: "mat-1", currentRevision: 2, version });
    expect(calls[0]?.url).toBe("/api/v1/materials/mat-1/versions");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["If-Match"]).toBe("1");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ content: "新内容", note: "补充" });
  });

  it("authorizeMaterialVersion 对准版本级授权路由", async () => {
    const auth = { material_id: "mat-1", revision: 2, authorized: true, content_digest: "sha256:abc", authorized_by: "act-1" };
    const { client, calls } = clientWith(auth);

    const got = await client.authorizeMaterialVersion("mat-1", 2, { granted: true, reason: "本轮联测需要" });

    expect(got).toEqual(auth);
    expect(calls[0]?.url).toBe("/api/v1/materials/mat-1/versions/2/authorization");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["If-Match"]).toBeUndefined();
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ granted: true, reason: "本轮联测需要" });
  });

  it("acceptanceInputSuggestions 走 GET，解包建议、修订与依据", async () => {
    const { client, calls } = clientWith({
      suggestions: [{ item_id: "item-1", stable_key: "k1", recommended_repos: ["repo-1"] }],
      task_revision: 6,
      basis: "all_project_repos",
    });

    const got = await client.acceptanceInputSuggestions("task-1");

    expect(got.suggestions).toHaveLength(1);
    expect(got.taskRevision).toBe(6);
    expect(got.basis).toBe("all_project_repos");
    expect(calls[0]?.url).toBe("/api/v1/tasks/task-1/acceptance-input-suggestions");
    expect(calls[0]?.init.method).toBe("GET");
    expect(calls[0]?.init.headers["If-Match"]).toBeUndefined();
  });

  it("createCandidateSet 带任务 If-Match 并解包 candidate_set", async () => {
    const set = { id: "set-1", task_id: "task-1", revision: 1, task_revision: 7, entries: [] };
    const { client, calls } = clientWith({ candidate_set: set });

    const got = await client.createCandidateSet(
      "task-1",
      {
        reason: "首版候选",
        entries: [
          {
            repo_id: "repo-1",
            commit_algorithm: "sha1",
            commit_oid: "a".repeat(40),
            origin: "direct_delivery",
            sources: [{ delivery_id: "del-1", adoption: "full" }],
          },
        ],
      },
      6,
    );

    expect(got).toEqual(set);
    expect(calls[0]?.url).toBe("/api/v1/tasks/task-1/candidate-sets");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["If-Match"]).toBe("6");
    expect(JSON.parse(String(calls[0]?.init.body)).entries[0]).toEqual({
      repo_id: "repo-1",
      commit_algorithm: "sha1",
      commit_oid: "a".repeat(40),
      origin: "direct_delivery",
      sources: [{ delivery_id: "del-1", adoption: "full" }],
    });
  });

  it("checkCandidateAvailability 与 checkDeliveryAvailability 分别对准候选与交付路由", async () => {
    const input = {
      target_node_id: "node-1",
      commit_algorithm: "sha1",
      commit_oid: "a".repeat(40),
      method: "node_git_cat_file",
      source: "node_observed",
      result: "available",
      proof_ref: "sim:cat-file",
    };
    const candidateCheck = { id: "chk-1", candidate_id: "cand-1", proves_availability: true };
    const { client, calls } = clientWith({ availability_check: candidateCheck });

    const got = await client.checkCandidateAvailability("cand-1", input);
    expect(got).toEqual(candidateCheck);
    expect(calls[0]?.url).toBe("/api/v1/candidates/cand-1/availability-checks");
    expect(calls[0]?.init.method).toBe("POST");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual(input);

    const deliveryCheck = { id: "chk-2", delivery_id: "del-1", proves_availability: true };
    const second = clientWith({ availability_check: deliveryCheck });
    const gotDelivery = await second.client.checkDeliveryAvailability("del-1", input);
    expect(gotDelivery).toEqual(deliveryCheck);
    expect(second.calls[0]?.url).toBe("/api/v1/deliveries/del-1/availability-checks");
    expect(second.calls[0]?.init.method).toBe("POST");
  });

  it("createEvidence 解包证据、冲突 ID 与任务修订", async () => {
    const evidence = { id: "ev-1", result: "fail", validity: "current", items: [], materials: [] };
    const { client, calls } = clientWith({ evidence, conflict_ids: ["cf-1"], task_revision: 9 });

    const got = await client.createEvidence("task-1", {
      source_kind: "automation_run",
      verification_method: "automated_test",
      result: "fail",
      items: [{ item_id: "item-1" }],
      repos: [{ repo_id: "repo-1", commit_algorithm: "sha1", commit_oid: "b".repeat(40) }],
    });

    expect(got.evidence).toEqual(evidence);
    expect(got.conflictIds).toEqual(["cf-1"]);
    expect(got.taskRevision).toBe(9);
    expect(calls[0]?.url).toBe("/api/v1/tasks/task-1/evidence");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["If-Match"]).toBeUndefined();
    expect(JSON.parse(String(calls[0]?.init.body)).items).toEqual([{ item_id: "item-1" }]);
  });

  it("reviewEvidenceConflict 带任务 If-Match 并解包已复核的冲突", async () => {
    const conflict = { id: "cf-1", item_id: "item-1", state: "resolved", members: ["ev-1", "ev-2"] };
    const { client, calls } = clientWith({ conflict });

    const got = await client.reviewEvidenceConflict(
      "task-1",
      "cf-1",
      { decision: "superseded_by_retest", reason: "复测通过", replacement_evidence_id: "ev-3" },
      8,
    );

    expect(got).toEqual(conflict);
    expect(calls[0]?.url).toBe("/api/v1/tasks/task-1/evidence-conflicts/cf-1/reviews");
    expect(calls[0]?.init.method).toBe("POST");
    expect(calls[0]?.init.headers["If-Match"]).toBe("8");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({
      decision: "superseded_by_retest",
      reason: "复测通过",
      replacement_evidence_id: "ev-3",
    });
  });

  it("eventsTicket 走 POST /streams/tickets，kind 为 events，可带 signal", async () => {
    const ticket = { ticket_id: "tkt-1", ticket: "secret", kind: "events", expires_at: 5, path: "/api/v1/events/ws" };
    const { client, calls } = clientWith({ ticket });
    const controller = new AbortController();

    const got = await client.eventsTicket(controller.signal);

    expect(got).toEqual(ticket);
    expect(calls[0]?.url).toBe("/api/v1/streams/tickets");
    expect(calls[0]?.init.method).toBe("POST");
    expect(JSON.parse(String(calls[0]?.init.body))).toEqual({ kind: "events" });
    expect(calls[0]?.init.signal).toBe(controller.signal);
    expect(calls[0]?.init.headers["Idempotency-Key"]).toMatch(/^web-/);
  });
});
