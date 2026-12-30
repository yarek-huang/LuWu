package httpapi_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/yarek-huang/LuWu/internal/nodeprobe"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// insertRawPrerequisite writes a prerequisite straight into storage. The API
// refuses a cycle, so this is how a legacy row is simulated for the preflight
// to catch.
func insertRawPrerequisite(ctx context.Context, tx *sql.Tx, store *sqlite.Store, assignmentID, upstreamID string, revision int64) error {
	return store.InsertPrerequisite(ctx, tx, sqlite.Prerequisite{
		ID:                   "raw-" + assignmentID + "-" + upstreamID,
		AssignmentID:         assignmentID,
		AssignmentRevision:   revision,
		Kind:                 sqlite.PrereqUpstreamDelivered,
		UpstreamAssignmentID: &upstreamID,
		CreatedAt:            1,
	})
}

// ---------------------------------------------------------------------------
// Helpers shared by the preflight acceptance tests. Everything here goes
// through the public API, so the tests exercise the same stack a browser does.
// ---------------------------------------------------------------------------

const (
	testHeadOID    = "aaaa1111bbbb2222cccc3333dddd4444eeee5555"
	testHeadOID2   = "ffff6666eeee7777dddd8888cccc9999bbbb0000"
	testSensitive  = "api_key=should-not-leak-into-the-plan"
	testConvention = "所有改动先写测试，提交信息用中文。"
)

// newProbeHarness starts a control service with a simulated node transport.
// runSub runs one subtest with the harness helpers bound to the subtest, and
// restores the parent binding afterwards so a parent level helper keeps
// reporting on the parent test. Tests here never run in parallel.
func (h *harness) runSub(t *testing.T, name string, fn func(t *testing.T, h *harness)) {
	t.Run(name, func(t *testing.T) {
		saved := h.t
		h.t = t
		defer func() { h.t = saved }()
		fn(t, h)
	})
}

func newProbeHarness(t *testing.T, tune func(*controlConfig)) (*harness, *nodeprobe.Sim) {
	t.Helper()
	probe := nodeprobe.NewSim()
	h := newHarness(t, func(cfg *controlConfig) {
		cfg.NodeProbe = probe
		if tune != nil {
			tune(cfg)
		}
	})
	return h, probe
}

func (h *harness) mustCreateNode(csrf, name, root, connectionRef string) string {
	h.t.Helper()
	resp := h.do(http.MethodPost, "/api/v1/nodes", map[string]any{
		"display_name": name, "allowed_root": root, "os": "linux", "connection_ref": connectionRef,
	}, h.writeHeaders(csrf, "node-"+uuidKey()))
	if resp.status != http.StatusCreated {
		h.t.Fatalf("create node: status=%d body=%s", resp.status, resp.body)
	}
	return resp.data()["node"].(map[string]any)["id"].(string)
}

func (h *harness) mustAddEndpoint(csrf, nodeID, connectionRef string) response {
	h.t.Helper()
	return h.do(http.MethodPost, "/api/v1/nodes/"+nodeID+"/endpoints",
		map[string]any{"connection_ref": connectionRef}, h.writeHeaders(csrf, "ep-"+uuidKey()))
}

func (h *harness) mustProbeNode(csrf, nodeID, connectionRef string) response {
	h.t.Helper()
	return h.do(http.MethodPost, "/api/v1/nodes/"+nodeID+"/checks",
		map[string]any{"mode": "probe", "connection_ref": connectionRef, "note": "L1 模拟节点观测"},
		h.writeHeaders(csrf, "probe-"+uuidKey()))
}

func (h *harness) mustSelfReport(csrf, nodeID, connectionRef string) response {
	h.t.Helper()
	return h.do(http.MethodPost, "/api/v1/nodes/"+nodeID+"/checks", map[string]any{
		"mode": "self_report", "connection_ref": connectionRef,
		"self_report": map[string]any{
			"claimed_version":    "0.1.23",
			"claimed_generation": 1,
			"claimed_tools": []map[string]any{
				{"name": "claude-code", "version": "2.1.0", "available": true},
			},
			"note": "人工看了机器",
		},
	}, h.writeHeaders(csrf, "report-"+uuidKey()))
}

func (h *harness) mustCreateRepo(csrf, projectID, logicalKey string) string {
	h.t.Helper()
	resp := h.do(http.MethodPost, "/api/v1/projects/"+projectID+"/repositories",
		map[string]any{"logical_key": logicalKey}, h.writeHeaders(csrf, "repo-"+uuidKey()))
	if resp.status != http.StatusCreated {
		h.t.Fatalf("create repository: status=%d body=%s", resp.status, resp.body)
	}
	return resp.data()["repository"].(map[string]any)["id"].(string)
}

func (h *harness) mustCreateBinding(csrf, projectID, repoID, nodeID, path string) response {
	h.t.Helper()
	return h.do(http.MethodPost, "/api/v1/projects/"+projectID+"/bindings", map[string]any{
		"repo_id": repoID, "node_id": nodeID, "path": path,
		"confirmed": true, "head_oid": testHeadOID, "dirty": false,
	}, h.writeHeaders(csrf, "bind-"+uuidKey()))
}

// mustBindingWithPath creates a confirmed binding and returns its id, so a test
// can hand the exact checkout to an assignment instead of looking it up again.
func (h *harness) mustBindingWithPath(csrf, projectID, repoID, nodeID, path string) string {
	h.t.Helper()
	resp := h.mustCreateBinding(csrf, projectID, repoID, nodeID, path)
	if resp.status != http.StatusCreated {
		h.t.Fatalf("create binding %s: status=%d body=%s", path, resp.status, resp.body)
	}
	return resp.data()["binding"].(map[string]any)["id"].(string)
}

// bindingIDForPath reads back the binding of a project that points at one path.
func (h *harness) bindingIDForPath(projectID, canonicalPath string) string {
	h.t.Helper()
	resp := h.do(http.MethodGet, "/api/v1/projects/"+projectID+"/bindings", nil, nil)
	if resp.status != http.StatusOK {
		h.t.Fatalf("list bindings: status=%d body=%s", resp.status, resp.body)
	}
	for _, raw := range resp.data()["bindings"].([]any) {
		binding := raw.(map[string]any)
		if fmt.Sprint(binding["canonical_path"]) == canonicalPath {
			return binding["id"].(string)
		}
	}
	h.t.Fatalf("no binding for %s in project %s: %s", canonicalPath, projectID, resp.body)
	return ""
}

func (h *harness) mustCreateMaterial(csrf, projectID, name, sensitivity, content string) (materialID string, revision int64) {
	h.t.Helper()
	resp := h.do(http.MethodPost, "/api/v1/projects/"+projectID+"/materials", map[string]any{
		"name": name, "sensitivity": sensitivity, "content": content,
		"source_ref": "docs/" + name + ".md",
	}, h.writeHeaders(csrf, "mat-"+uuidKey()))
	if resp.status != http.StatusCreated {
		h.t.Fatalf("create material: status=%d body=%s", resp.status, resp.body)
	}
	material := resp.data()["material"].(map[string]any)
	return material["id"].(string), int64(1)
}

func (h *harness) mustAddMaterialVersion(csrf, materialID, content string, ifMatch int) response {
	h.t.Helper()
	headers := h.writeHeaders(csrf, "matver-"+uuidKey())
	headers["If-Match"] = fmt.Sprintf("\"%d\"", ifMatch)
	return h.do(http.MethodPost, "/api/v1/materials/"+materialID+"/versions",
		map[string]any{"content": content, "note": "更新"}, headers)
}

func (h *harness) mustAuthorizeMaterial(csrf, materialID string, revision int, granted bool) response {
	h.t.Helper()
	return h.do(http.MethodPost,
		fmt.Sprintf("/api/v1/materials/%s/versions/%d/authorization", materialID, revision),
		map[string]any{"granted": granted, "reason": "用户在预检里确认"},
		h.writeHeaders(csrf, "auth-"+uuidKey()))
}

func botConfig(materials map[string]bool, budget int) map[string]any {
	list := make([]map[string]any, 0, len(materials))
	ordinal := 1
	for id, required := range materials {
		list = append(list, map[string]any{"material_id": id, "required": required, "ordinal": ordinal})
		ordinal++
	}
	return map[string]any{
		"role":          "backend",
		"scope":         []string{"src/**"},
		"tool":          map[string]any{"name": "claude-code", "mode": "interactive-pty"},
		"allowed_tools": []string{"claude-code"},
		"cost_source":   map[string]any{"category": "subscription", "known": true},
		"budget": map[string]any{
			"input_limit_bytes": budget, "reserved_output_bytes": 512, "reserved_system_bytes": 256,
		},
		"conventions": "只改分配给自己的仓库范围",
		"materials":   list,
	}
}

func (h *harness) mustCreateBot(csrf, projectID, name string, config map[string]any) string {
	h.t.Helper()
	resp := h.do(http.MethodPost, "/api/v1/projects/"+projectID+"/bots", map[string]any{
		"name": name, "max_concurrency": 2, "config": config,
	}, h.writeHeaders(csrf, "bot-"+uuidKey()))
	if resp.status != http.StatusCreated {
		h.t.Fatalf("create bot: status=%d body=%s", resp.status, resp.body)
	}
	return resp.data()["bot"].(map[string]any)["id"].(string)
}

func (h *harness) mustCreateBotVersion(csrf, botID string, config map[string]any, ifMatch int) response {
	h.t.Helper()
	headers := h.writeHeaders(csrf, "botver-"+uuidKey())
	headers["If-Match"] = fmt.Sprintf("\"%d\"", ifMatch)
	return h.do(http.MethodPost, "/api/v1/bots/"+botID+"/versions", map[string]any{"config": config}, headers)
}

func (h *harness) mustCreateTask(csrf, projectID, title string, items []map[string]any) string {
	h.t.Helper()
	resp := h.do(http.MethodPost, "/api/v1/projects/"+projectID+"/tasks", map[string]any{
		"title": title, "goal": "实现并通过验收", "acceptance_items": items,
	}, h.writeHeaders(csrf, "task-"+uuidKey()))
	if resp.status != http.StatusCreated {
		h.t.Fatalf("create task: status=%d body=%s", resp.status, resp.body)
	}
	return resp.data()["task"].(map[string]any)["id"].(string)
}

func (h *harness) mustCreateAssignment(csrf, taskID, botID, bindingID string, prerequisites []map[string]any) string {
	h.t.Helper()
	body := map[string]any{
		"bot_id": botID, "goal": "实现后端登录接口", "expected_delivery": "登录接口和测试",
		"required": true, "prerequisites": prerequisites,
	}
	if bindingID != "" {
		body["binding_id"] = bindingID
	}
	resp := h.do(http.MethodPost, "/api/v1/tasks/"+taskID+"/assignments", body,
		h.writeHeaders(csrf, "asg-"+uuidKey()))
	if resp.status != http.StatusCreated {
		h.t.Fatalf("create assignment: status=%d body=%s", resp.status, resp.body)
	}
	return resp.data()["assignment"].(map[string]any)["id"].(string)
}

func (h *harness) preflight(csrf, assignmentID string, revision int, extra map[string]any) response {
	h.t.Helper()
	body := map[string]any{"note": "预检"}
	for k, v := range extra {
		body[k] = v
	}
	headers := h.writeHeaders(csrf, "pf-"+uuidKey())
	headers["If-Match"] = fmt.Sprintf("\"%d\"", revision)
	return h.do(http.MethodPost, "/api/v1/assignments/"+assignmentID+"/preflights", body, headers)
}

func (h *harness) mustPreflight(csrf, assignmentID string, revision int, extra map[string]any) map[string]any {
	h.t.Helper()
	resp := h.preflight(csrf, assignmentID, revision, extra)
	if resp.status != http.StatusCreated {
		h.t.Fatalf("preflight: status=%d body=%s", resp.status, resp.body)
	}
	return resp.data()["preflight"].(map[string]any)
}

func (h *harness) getPreflight(csrf, preflightID string) map[string]any {
	h.t.Helper()
	resp := h.do(http.MethodGet, "/api/v1/preflights/"+preflightID, nil, nil)
	if resp.status != http.StatusOK {
		h.t.Fatalf("get preflight: status=%d body=%s", resp.status, resp.body)
	}
	return resp.data()["preflight"].(map[string]any)
}

func (h *harness) eventsSince(ctx context.Context, after int64) []sqlite.BusinessEvent {
	h.t.Helper()
	events, err := h.ctrl.Store().EventsAfter(ctx, h.ctrl.Store().Read(), after, 500)
	if err != nil {
		h.t.Fatalf("read events: %v", err)
	}
	return events
}

func (h *harness) eventHighWater(ctx context.Context) int64 {
	h.t.Helper()
	high, err := h.ctrl.Store().EventHighWater(ctx, h.ctrl.Store().Read())
	if err != nil {
		h.t.Fatalf("event high water: %v", err)
	}
	return high
}

func planOf(t *testing.T, view map[string]any) map[string]any {
	t.Helper()
	plan, ok := view["plan"].(map[string]any)
	if !ok {
		t.Fatalf("preflight has no plan: %v", view)
	}
	return plan
}

func blockerCodesOf(t *testing.T, plan map[string]any) []string {
	t.Helper()
	raw, _ := plan["blockers"].([]any)
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, fmt.Sprint(m["code"]))
		}
	}
	return out
}

func hasCode(codes []string, want string) bool {
	for _, code := range codes {
		if code == want {
			return true
		}
	}
	return false
}

func warningCodesOf(t *testing.T, plan map[string]any) []string {
	t.Helper()
	raw, _ := plan["warnings"].([]any)
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, fmt.Sprint(m["code"]))
		}
	}
	return out
}

// simNode registers one reachable simulated node with the coding program the
// bots ask for.
func (h *harness) simNode(probe *nodeprobe.Sim, csrf, name, root, connectionRef string) string {
	h.t.Helper()
	probe.Set(connectionRef, nodeprobe.Endpoint{
		Version: "0.1.23", Generation: 1, Reachable: true,
		HostFingerprint: "SHA256:luwu-test-host",
		Tools: []nodeprobe.ToolState{
			{Name: "claude-code", Version: "2.1.0", Available: true},
		},
	})
	nodeID := h.mustCreateNode(csrf, name, root, connectionRef)
	resp := h.mustProbeNode(csrf, nodeID, connectionRef)
	if resp.status != http.StatusCreated {
		h.t.Fatalf("probe node: status=%d body=%s", resp.status, resp.body)
	}
	return nodeID
}

// ---------------------------------------------------------------------------
// Criterion 1: shared occupancy, no name merging, path / cycle / prerequisite
// ---------------------------------------------------------------------------

func TestEntryPointsOfOneNodeShareOccupancyAndAliasesCannotBeLoaned(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()

	// A node with two verified entry points.
	nodeID := h.simNode(probe, csrf, "构建机", "/srv/luwu", "ssh:host-a")
	probe.Set("unix:/run/hc.sock", nodeprobe.Endpoint{
		Version: "0.1.23", Generation: 1, Reachable: true,
		HostFingerprint: "SHA256:luwu-test-host",
		Tools:           []nodeprobe.ToolState{{Name: "claude-code", Version: "2.1.0", Available: true}},
	})
	addResp := h.mustAddEndpoint(csrf, nodeID, "unix:/run/hc.sock")
	if addResp.status != http.StatusCreated {
		t.Fatalf("add endpoint: status=%d body=%s", addResp.status, addResp.body)
	}

	h.runSub(t, "both entry points are one node", func(t *testing.T, h *harness) {
		resp := h.do(http.MethodGet, "/api/v1/nodes/"+nodeID, nil, nil)
		endpoints := resp.data()["node"].(map[string]any)["endpoints"].([]any)
		if len(endpoints) != 2 {
			t.Fatalf("endpoints = %v", endpoints)
		}
		refs := []string{}
		for _, e := range endpoints {
			refs = append(refs, fmt.Sprint(e.(map[string]any)["connection_ref"]))
		}
		if !hasCode(refs, "ssh:host-a") || !hasCode(refs, "unix:/run/hc.sock") {
			t.Fatalf("endpoint refs = %v", refs)
		}
	})

	h.runSub(t, "an observation through the second entry point confirms the node", func(t *testing.T, h *harness) {
		resp := h.mustProbeNode(csrf, nodeID, "unix:/run/hc.sock")
		if resp.status != http.StatusCreated {
			t.Fatalf("probe second endpoint: status=%d body=%s", resp.status, resp.body)
		}
		if trusted, _ := resp.data()["trusted"].(bool); !trusted {
			t.Fatal("a probe result must be marked trusted")
		}
		if state := fmt.Sprint(resp.data()["identity_state"]); state != "confirmed" {
			t.Fatalf("identity_state = %q, want confirmed", state)
		}
	})

	h.runSub(t, "the same address cannot be borrowed by another node", func(t *testing.T, h *harness) {
		other := h.mustCreateNode(csrf, "另一台机器", "/srv/other", "ssh:host-b")
		resp := h.mustAddEndpoint(csrf, other, "ssh:host-a")
		if resp.status != http.StatusConflict {
			t.Fatalf("status = %d, want 409: %s", resp.status, resp.body)
		}
		if resp.errorCode() != "ENDPOINT_ALIAS_CONFLICT" {
			t.Fatalf("code = %q", resp.errorCode())
		}
		if owner := resp.errorField("owner_node_id"); fmt.Sprint(owner) != nodeID {
			t.Fatalf("owner_node_id = %v, want %s", owner, nodeID)
		}
	})

	h.runSub(t, "a path bound through one entry point is taken for the whole node", func(t *testing.T, h *harness) {
		projectID := projectID(t, h.createProject(csrf, "p-"+uuidKey(), "登录项目"))
		repoA := h.mustCreateRepo(csrf, projectID, "backend")
		repoB := h.mustCreateRepo(csrf, projectID, "frontend")
		if resp := h.mustCreateBinding(csrf, projectID, repoA, nodeID, "/srv/luwu/backend"); resp.status != http.StatusCreated {
			t.Fatalf("bind backend: status=%d body=%s", resp.status, resp.body)
		}
		// Another repository asking for the same path on the same node is
		// refused, whichever entry point it would use.
		resp := h.mustCreateBinding(csrf, projectID, repoB, nodeID, "/srv/luwu//backend/")
		if resp.status != http.StatusConflict {
			t.Fatalf("status = %d, want 409: %s", resp.status, resp.body)
		}
		// A different node with the same path is a different place.
		elsewhere := h.mustCreateNode(csrf, "备用机", "/srv/luwu", "ssh:host-c")
		if resp := h.mustCreateBinding(csrf, projectID, repoB, elsewhere, "/srv/luwu/backend"); resp.status != http.StatusCreated {
			t.Fatalf("bind on another node: status=%d body=%s", resp.status, resp.body)
		}
	})

	h.runSub(t, "the preflight shows every entry point and the shared bound paths", func(t *testing.T, h *harness) {
		projectID := projectID(t, h.createProject(csrf, "p-"+uuidKey(), "占用项目"))
		repoID := h.mustCreateRepo(csrf, projectID, "backend")
		bindingID := h.mustBindingWithPath(csrf, projectID, repoID, nodeID, "/srv/luwu/repo")
		materialID, _ := h.mustCreateMaterial(csrf, projectID, "约定", "normal", testConvention)
		botID := h.mustCreateBot(csrf, projectID, "后端 Bot", botConfig(map[string]bool{materialID: true}, 8192))
		taskID := h.mustCreateTask(csrf, projectID, "任务", []map[string]any{
			{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test", "input_kind": "code"},
		})
		assignmentID := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)

		view := h.mustPreflight(csrf, assignmentID, 1, nil)
		plan := planOf(t, view)
		resource := plan["resource"].(map[string]any)
		entryPoints, _ := resource["entry_points"].([]any)
		if len(entryPoints) != 2 {
			t.Fatalf("entry_points = %v", entryPoints)
		}
		occupied, _ := resource["occupied_paths"].([]any)
		// Every path bound on the node is listed, including the one an earlier
		// project bound on it: occupancy is per node, not per entry point and
		// not per project.
		paths := []string{}
		for _, raw := range occupied {
			paths = append(paths, fmt.Sprint(raw.(map[string]any)["canonical_path"]))
		}
		if !hasCode(paths, "/srv/luwu/repo") || !hasCode(paths, "/srv/luwu/backend") {
			t.Fatalf("occupied_paths = %v", paths)
		}
		node := plan["node"].(map[string]any)
		if trusted, _ := node["identity_trusted"].(bool); !trusted {
			t.Fatal("the node identity must be reported as trusted after a probe")
		}
		capability := node["capability"].(map[string]any)
		if fmt.Sprint(capability["source"]) != "node_observed" {
			t.Fatalf("capability source = %v", capability["source"])
		}
	})
}

func TestSameNamedRepositoriesFromDifferentSourcesAreNeverMerged(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()
	other, _ := newProbeHarness(t, nil)
	otherCSRF := other.mustBootstrap()

	nodeID := h.simNode(probe, csrf, "构建机", "/srv/luwu", "ssh:host-a")
	projectA := projectID(t, h.createProject(csrf, "p-"+uuidKey(), "项目甲"))
	projectB := projectID(t, other.createProject(otherCSRF, "p-"+uuidKey(), "项目乙"))

	repoA := h.mustCreateRepo(csrf, projectA, "frontend")
	repoB := other.mustCreateRepo(otherCSRF, projectB, "frontend")
	if repoA == repoB {
		t.Fatal("the same logical key in two projects must not share an identity")
	}

	h.runSub(t, "a fork with its own remote is a second logical repository", func(t *testing.T, h *harness) {
		aliasResp := h.do(http.MethodPost,
			"/api/v1/projects/"+projectA+"/repositories/"+repoA+"/aliases",
			map[string]any{"trusted_remote": "git@example.com:team/frontend.git"},
			h.writeHeaders(csrf, "alias-"+uuidKey()))
		if aliasResp.status != http.StatusCreated {
			t.Fatalf("alias: status=%d body=%s", aliasResp.status, aliasResp.body)
		}
		// The second project may confirm the same remote for its own
		// repository: projects do not merge, they are separate boundaries.
		okResp := other.do(http.MethodPost,
			"/api/v1/projects/"+projectB+"/repositories/"+repoB+"/aliases",
			map[string]any{"trusted_remote": "git@example.com:team/frontend.git"},
			other.writeHeaders(otherCSRF, "alias-"+uuidKey()))
		if okResp.status != http.StatusCreated {
			t.Fatalf("alias in project B: status=%d body=%s", okResp.status, okResp.body)
		}
	})

	h.runSub(t, "one remote cannot be claimed by two repositories of one project", func(t *testing.T, h *harness) {
		second := h.mustCreateRepo(csrf, projectA, "frontend-fork")
		resp := h.do(http.MethodPost,
			"/api/v1/projects/"+projectA+"/repositories/"+second+"/aliases",
			map[string]any{"trusted_remote": "git@example.com:team/frontend.git"},
			h.writeHeaders(csrf, "alias-"+uuidKey()))
		if resp.status != http.StatusConflict {
			t.Fatalf("status = %d, want 409: %s", resp.status, resp.body)
		}
		if resp.errorCode() != "REPOSITORY_ALIAS_CONFLICT" {
			t.Fatalf("code = %q", resp.errorCode())
		}
	})

	h.runSub(t, "the same logical key cannot be registered twice in one project", func(t *testing.T, h *harness) {
		resp := h.do(http.MethodPost, "/api/v1/projects/"+projectA+"/repositories",
			map[string]any{"logical_key": "frontend"}, h.writeHeaders(csrf, "repo-"+uuidKey()))
		if resp.status != http.StatusConflict {
			t.Fatalf("status = %d, want 409: %s", resp.status, resp.body)
		}
	})

	h.runSub(t, "two repositories on one node stay separate bindings", func(t *testing.T, h *harness) {
		second := h.mustCreateRepo(csrf, projectA, "docs")
		if resp := h.mustCreateBinding(csrf, projectA, repoA, nodeID, "/srv/luwu/frontend"); resp.status != http.StatusCreated {
			t.Fatalf("bind frontend: %d %s", resp.status, resp.body)
		}
		if resp := h.mustCreateBinding(csrf, projectA, second, nodeID, "/srv/luwu/docs"); resp.status != http.StatusCreated {
			t.Fatalf("bind docs: %d %s", resp.status, resp.body)
		}
		resp := h.do(http.MethodGet, "/api/v1/projects/"+projectA+"/bindings", nil, nil)
		bindings := resp.data()["bindings"].([]any)
		if len(bindings) != 2 {
			t.Fatalf("bindings = %v", bindings)
		}
	})
}

func TestOutOfBoundsPathBlocksOnlyTheAffectedAssignment(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()

	nodeID := h.simNode(probe, csrf, "构建机", "/srv/luwu", "ssh:host-a")
	projectID := projectID(t, h.createProject(csrf, "p-"+uuidKey(), "路径项目"))
	repoID := h.mustCreateRepo(csrf, projectID, "backend")

	h.runSub(t, "a path outside the allowed root is refused at bind time", func(t *testing.T, h *harness) {
		cases := []struct {
			name string
			path string
		}{
			{"segment prefix is not inside", "/srv/luwu-evil/repo"},
			{"parent segment is not resolved", "/srv/luwu/../etc"},
			{"relative path", "srv/luwu/repo"},
			{"root of the filesystem", "/"},
		}
		for _, c := range cases {
			resp := h.mustCreateBinding(csrf, projectID, repoID, nodeID, c.path)
			if c.path == "/srv/luwu" {
				continue
			}
			if resp.status == http.StatusCreated {
				t.Fatalf("%s: %q was accepted as a binding path", c.name, c.path)
			}
		}
	})

	if resp := h.mustCreateBinding(csrf, projectID, repoID, nodeID, "/srv/luwu/backend"); resp.status != http.StatusCreated {
		t.Fatalf("bind: status=%d body=%s", resp.status, resp.body)
	}
	bindingID := h.bindingIDForPath(projectID, "/srv/luwu/backend")

	// A second assignment works on the same repository through another node, so
	// narrowing the first node's root must leave it exactly as it was.
	otherNode := h.simNode(probe, csrf, "备用机", "/srv/luwu", "ssh:host-b")
	otherBinding := h.mustBindingWithPath(csrf, projectID, repoID, otherNode, "/srv/luwu/backend")

	materialID, _ := h.mustCreateMaterial(csrf, projectID, "约定", "normal", testConvention)
	botID := h.mustCreateBot(csrf, projectID, "后端 Bot", botConfig(map[string]bool{materialID: true}, 8192))
	taskID := h.mustCreateTask(csrf, projectID, "任务", []map[string]any{
		{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test", "input_kind": "code"},
	})
	bound := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)
	elsewhere := h.mustCreateAssignment(csrf, taskID, botID, otherBinding, nil)

	h.runSub(t, "a ready preflight shows the target worktree inside the root", func(t *testing.T, h *harness) {
		view := h.mustPreflight(csrf, bound, 1, nil)
		plan := planOf(t, view)
		if fmt.Sprint(plan["verdict"]) != "ready" {
			t.Fatalf("verdict = %v, blockers = %v", plan["verdict"], blockerCodesOf(t, plan))
		}
		worktree := plan["target_worktree"].(map[string]any)
		if inside, _ := worktree["inside_allowed_root"].(bool); !inside {
			t.Fatal("the planned worktree must be inside the allowed root")
		}
	})

	h.runSub(t, "narrowing the root blocks that assignment and keeps the other one", func(t *testing.T, h *harness) {
		// PATCH the node to a root that no longer contains the bound path.
		nodeResp := h.do(http.MethodGet, "/api/v1/nodes/"+nodeID, nil, nil)
		revision := int(nodeResp.data()["node"].(map[string]any)["revision"].(float64))
		headers := h.writeHeaders(csrf, "node-"+uuidKey())
		headers["If-Match"] = fmt.Sprintf("\"%d\"", revision)
		resp := h.do(http.MethodPatch, "/api/v1/nodes/"+nodeID,
			map[string]any{"display_name": "构建机", "allowed_root": "/srv/luwu/other"}, headers)
		if resp.status != http.StatusOK {
			t.Fatalf("patch node: status=%d body=%s", resp.status, resp.body)
		}

		view := h.mustPreflight(csrf, bound, 1, nil)
		plan := planOf(t, view)
		if fmt.Sprint(plan["verdict"]) != "blocked" {
			t.Fatalf("verdict = %v", plan["verdict"])
		}
		if !hasCode(blockerCodesOf(t, plan), "BINDING_PATH_OUT_OF_BOUNDS") {
			t.Fatalf("blockers = %v", blockerCodesOf(t, plan))
		}

		// The assignment on the other node is unaffected by this node's change.
		otherView := h.mustPreflight(csrf, elsewhere, 1, nil)
		otherPlan := planOf(t, otherView)
		if fmt.Sprint(otherPlan["verdict"]) != "ready" {
			t.Fatalf("the other assignment was blocked too: %v", blockerCodesOf(t, otherPlan))
		}
	})

	h.runSub(t, "the recorded preflight is reported stale after the root changed", func(t *testing.T, h *harness) {
		view := h.mustPreflight(csrf, bound, 1, nil)
		id := fmt.Sprint(view["preflight_id"])
		// Restore a permissive root, then read the credential back: it was
		// assembled against a different node state and must say so.
		nodeResp := h.do(http.MethodGet, "/api/v1/nodes/"+nodeID, nil, nil)
		revision := int(nodeResp.data()["node"].(map[string]any)["revision"].(float64))
		headers := h.writeHeaders(csrf, "node-"+uuidKey())
		headers["If-Match"] = fmt.Sprintf("\"%d\"", revision)
		if resp := h.do(http.MethodPatch, "/api/v1/nodes/"+nodeID,
			map[string]any{"display_name": "构建机", "allowed_root": "/srv/luwu"}, headers); resp.status != http.StatusOK {
			t.Fatalf("patch node: status=%d body=%s", resp.status, resp.body)
		}
		got := h.getPreflight(csrf, id)
		if stale, _ := got["stale"].(bool); !stale {
			t.Fatal("a preflight assembled against another node state must be stale")
		}
		if reconfirm, _ := got["reconfirmation_required"].(bool); !reconfirm {
			t.Fatal("a stale preflight must require a new confirmation")
		}
		changes, _ := got["changes"].([]any)
		fields := []string{}
		for _, c := range changes {
			fields = append(fields, fmt.Sprint(c.(map[string]any)["field"]))
		}
		if !hasCode(fields, "node") {
			t.Fatalf("changes = %v", fields)
		}
	})
}

func TestDependencyCycleIsRefusedOnSaveAndBlocksAStoredCycle(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()
	ctx := context.Background()

	nodeID := h.simNode(probe, csrf, "构建机", "/srv/luwu", "ssh:host-a")
	projectID := projectID(t, h.createProject(csrf, "p-"+uuidKey(), "依赖项目"))
	repoID := h.mustCreateRepo(csrf, projectID, "backend")
	if resp := h.mustCreateBinding(csrf, projectID, repoID, nodeID, "/srv/luwu/backend"); resp.status != http.StatusCreated {
		t.Fatalf("bind: %d %s", resp.status, resp.body)
	}
	bindingsResp := h.do(http.MethodGet, "/api/v1/projects/"+projectID+"/bindings", nil, nil)
	bindingID := bindingsResp.data()["bindings"].([]any)[0].(map[string]any)["id"].(string)
	materialID, _ := h.mustCreateMaterial(csrf, projectID, "约定", "normal", testConvention)
	botID := h.mustCreateBot(csrf, projectID, "后端 Bot", botConfig(map[string]bool{materialID: true}, 8192))
	taskID := h.mustCreateTask(csrf, projectID, "任务", []map[string]any{
		{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test", "input_kind": "code"},
	})

	first := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)

	h.runSub(t, "closing a dependency cycle is refused", func(t *testing.T, h *harness) {
		second := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)
		// first depends on second: no cycle yet.
		dep := h.do(http.MethodPatch, "/api/v1/assignments/"+first, map[string]any{
			"goal": "实现后端登录接口", "reason": "依赖后一份分工",
			"prerequisites": []map[string]any{{"kind": "upstream_delivered", "upstream_assignment_id": second}},
		}, h.withIfMatch(h.writeHeaders(csrf, "asg-"+uuidKey()), 1))
		if dep.status != http.StatusOK {
			t.Fatalf("forward dependency: status=%d body=%s", dep.status, dep.body)
		}
		// second depends on first: that closes the cycle.
		back := h.do(http.MethodPatch, "/api/v1/assignments/"+second, map[string]any{
			"goal": "实现后端登录接口", "reason": "回环依赖",
			"prerequisites": []map[string]any{{"kind": "upstream_delivered", "upstream_assignment_id": first}},
		}, h.withIfMatch(h.writeHeaders(csrf, "asg-"+uuidKey()), 1))
		if back.status != http.StatusConflict {
			t.Fatalf("closing the cycle: status=%d body=%s", back.status, back.body)
		}
		if back.errorCode() != "DEPENDENCY_CYCLE" {
			t.Fatalf("code = %q", back.errorCode())
		}
		// The refused revision did not land: second is still at revision 1
		// without prerequisites.
		got := h.do(http.MethodGet, "/api/v1/assignments/"+second, nil, nil)
		assignment := got.data()["assignment"].(map[string]any)
		if assignment["revision"].(float64) != 1 {
			t.Fatalf("assignment revision = %v, want 1", assignment["revision"])
		}
		if prereqs, _ := assignment["prerequisites"].([]any); len(prereqs) != 0 {
			t.Fatalf("prerequisites = %v, want none", prereqs)
		}
		// Restore `first` to a prerequisite free revision. Clearing is explicit:
		// omitting the field would keep the previous revision's prerequisites.
		restore := h.do(http.MethodPatch, "/api/v1/assignments/"+first, map[string]any{
			"goal": "实现后端登录接口", "reason": "撤销依赖", "prerequisites": []map[string]any{},
		}, h.withIfMatch(h.writeHeaders(csrf, "asg-"+uuidKey()), 2))
		if restore.status != http.StatusOK {
			t.Fatalf("restore: status=%d body=%s", restore.status, restore.body)
		}
	})

	h.runSub(t, "an assignment cannot depend on itself directly", func(t *testing.T, h *harness) {
		resp := h.do(http.MethodPatch, "/api/v1/assignments/"+first, map[string]any{
			"goal": "实现后端登录接口", "reason": "自依赖",
			"prerequisites": []map[string]any{{"kind": "upstream_delivered", "upstream_assignment_id": first}},
		}, h.withIfMatch(h.writeHeaders(csrf, "asg-"+uuidKey()), 3))
		if resp.status != http.StatusConflict {
			t.Fatalf("status = %d, want 409: %s", resp.status, resp.body)
		}
	})

	h.runSub(t, "an unmet prerequisite blocks that assignment only", func(t *testing.T, h *harness) {
		upstream := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)
		dependent := h.mustCreateAssignment(csrf, taskID, botID, bindingID,
			[]map[string]any{{"kind": "upstream_delivered", "upstream_assignment_id": upstream}})

		dependentPlan := planOf(t, h.mustPreflight(csrf, dependent, 1, nil))
		if fmt.Sprint(dependentPlan["verdict"]) != "blocked" {
			t.Fatalf("verdict = %v", dependentPlan["verdict"])
		}
		if !hasCode(blockerCodesOf(t, dependentPlan), "PREREQUISITE_UNSATISFIED") {
			t.Fatalf("blockers = %v", blockerCodesOf(t, dependentPlan))
		}
		prereqs := dependentPlan["prerequisites"].([]any)
		if len(prereqs) != 1 {
			t.Fatalf("prerequisites = %v", prereqs)
		}
		if satisfied, _ := prereqs[0].(map[string]any)["satisfied"].(bool); satisfied {
			t.Fatal("an upstream without a delivery cannot satisfy the prerequisite")
		}

		upstreamPlan := planOf(t, h.mustPreflight(csrf, upstream, 1, nil))
		if fmt.Sprint(upstreamPlan["verdict"]) != "ready" {
			t.Fatalf("the upstream assignment must stay ready: %v", blockerCodesOf(t, upstreamPlan))
		}

		// Registering a delivery for the upstream satisfies it.
		deliveryResp := h.do(http.MethodPost, "/api/v1/assignments/"+upstream+"/deliveries", map[string]any{
			"repo_id": repoID, "commit_algorithm": "sha1", "commit_oid": testHeadOID,
			"summary": "后端登录接口", "location_ref": "branch:task/1/2",
		}, h.writeHeaders(csrf, "delivery-"+uuidKey()))
		if deliveryResp.status != http.StatusCreated {
			t.Fatalf("delivery: status=%d body=%s", deliveryResp.status, deliveryResp.body)
		}
		satisfiedPlan := planOf(t, h.mustPreflight(csrf, dependent, 1, nil))
		if fmt.Sprint(satisfiedPlan["verdict"]) != "ready" {
			t.Fatalf("blockers = %v", blockerCodesOf(t, satisfiedPlan))
		}
		prereq := satisfiedPlan["prerequisites"].([]any)[0].(map[string]any)
		if evidence, _ := prereq["evidence"].(string); !strings.Contains(evidence, "delivery:") {
			t.Fatalf("evidence = %v", prereq["evidence"])
		}
	})

	h.runSub(t, "a client claimed version does not satisfy version_available", func(t *testing.T, h *harness) {
		upstream := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)
		deliveryResp := h.do(http.MethodPost, "/api/v1/assignments/"+upstream+"/deliveries", map[string]any{
			"repo_id": repoID, "commit_algorithm": "sha1", "commit_oid": testHeadOID2,
			"summary": "候选版本",
		}, h.writeHeaders(csrf, "delivery-"+uuidKey()))
		if deliveryResp.status != http.StatusCreated {
			t.Fatalf("delivery: status=%d body=%s", deliveryResp.status, deliveryResp.body)
		}
		deliveryID := deliveryResp.data()["delivery"].(map[string]any)["id"].(string)
		dependent := h.mustCreateAssignment(csrf, taskID, botID, bindingID, []map[string]any{{
			"kind": "version_available", "required_oid": testHeadOID2, "target_node_id": nodeID,
		}})

		claim := h.do(http.MethodPost, "/api/v1/deliveries/"+deliveryID+"/availability-checks", map[string]any{
			"target_node_id": nodeID, "commit_algorithm": "sha1", "commit_oid": testHeadOID2,
			"method": "client_claim", "result": "available",
		}, h.writeHeaders(csrf, "avail-"+uuidKey()))
		if claim.status != http.StatusCreated {
			t.Fatalf("claim: status=%d body=%s", claim.status, claim.body)
		}
		if proves, _ := claim.data()["availability_check"].(map[string]any)["proves_availability"].(bool); proves {
			t.Fatal("a client claim must never prove availability")
		}
		blocked := planOf(t, h.mustPreflight(csrf, dependent, 1, nil))
		if fmt.Sprint(blocked["verdict"]) != "blocked" {
			t.Fatalf("a client claim satisfied a prerequisite: %v", blocked["verdict"])
		}

		observed := h.do(http.MethodPost, "/api/v1/deliveries/"+deliveryID+"/availability-checks", map[string]any{
			"target_node_id": nodeID, "commit_algorithm": "sha1", "commit_oid": testHeadOID2,
			"method": "node_git_cat_file", "source": "node_observed", "result": "available",
			"proof_ref": "sim:git-cat-file",
		}, h.writeHeaders(csrf, "avail-"+uuidKey()))
		if observed.status != http.StatusCreated {
			t.Fatalf("observed availability: status=%d body=%s", observed.status, observed.body)
		}
		ready := planOf(t, h.mustPreflight(csrf, dependent, 1, nil))
		if fmt.Sprint(ready["verdict"]) != "ready" {
			t.Fatalf("blockers = %v", blockerCodesOf(t, ready))
		}
	})

	h.runSub(t, "a stored cycle blocks the preflight even if it got past the API", func(t *testing.T, h *harness) {
		// Write a two way dependency straight into storage: the API refuses to
		// create one, so this is the legacy row the preflight must still catch.
		store := h.ctrl.Store()
		nodeA := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)
		nodeB := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)
		err := store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			return insertRawPrerequisite(ctx, tx, store, nodeA, nodeB, 1)
		})
		if err != nil {
			t.Fatalf("inject cycle: %v", err)
		}
		err = store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			return insertRawPrerequisite(ctx, tx, store, nodeB, nodeA, 1)
		})
		if err != nil {
			t.Fatalf("inject cycle: %v", err)
		}
		plan := planOf(t, h.mustPreflight(csrf, nodeA, 1, nil))
		if !hasCode(blockerCodesOf(t, plan), "DEPENDENCY_CYCLE") {
			t.Fatalf("blockers = %v", blockerCodesOf(t, plan))
		}
		// The cycle must not leak into an unrelated assignment.
		other := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)
		if otherPlan := planOf(t, h.mustPreflight(csrf, other, 1, nil)); fmt.Sprint(otherPlan["verdict"]) != "ready" {
			t.Fatalf("an unrelated assignment was blocked: %v", blockerCodesOf(t, otherPlan))
		}
	})
}

func (h *harness) withIfMatch(headers map[string]string, revision int) map[string]string {
	out := map[string]string{}
	for k, v := range headers {
		out[k] = v
	}
	out["If-Match"] = fmt.Sprintf("\"%d\"", revision)
	return out
}

// ---------------------------------------------------------------------------
// Criterion 2: tool, cost source, sensitive material, budget, worktree, and
// re-confirmation after a change
// ---------------------------------------------------------------------------

func TestPreflightShowsToolCostSensitiveMaterialBudgetAndWorktree(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()

	nodeID := h.simNode(probe, csrf, "构建机", "/srv/luwu", "ssh:host-a")
	projectID := projectID(t, h.createProject(csrf, "p-"+uuidKey(), "预检项目"))
	repoID := h.mustCreateRepo(csrf, projectID, "backend")
	if resp := h.mustCreateBinding(csrf, projectID, repoID, nodeID, "/srv/luwu/backend"); resp.status != http.StatusCreated {
		t.Fatalf("bind: %d %s", resp.status, resp.body)
	}
	bindings := h.do(http.MethodGet, "/api/v1/projects/"+projectID+"/bindings", nil, nil)
	bindingID := bindings.data()["bindings"].([]any)[0].(map[string]any)["id"].(string)

	conventions, _ := h.mustCreateMaterial(csrf, projectID, "约定", "normal", testConvention)
	secret, _ := h.mustCreateMaterial(csrf, projectID, "生产凭据说明", "sensitive", testSensitive)
	botID := h.mustCreateBot(csrf, projectID, "后端 Bot",
		botConfig(map[string]bool{conventions: true, secret: true}, 8192))
	taskID := h.mustCreateTask(csrf, projectID, "任务", []map[string]any{
		{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test",
			"input_kind": "code", "required_repos": []string{repoID}},
	})
	assignmentID := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)

	h.runSub(t, "every confirmed input is shown", func(t *testing.T, h *harness) {
		view := h.mustPreflight(csrf, assignmentID, 1, map[string]any{
			"baseline": map[string]any{"algorithm": "sha1", "oid": testHeadOID},
		})
		plan := planOf(t, view)

		tool := plan["tool"].(map[string]any)
		if fmt.Sprint(tool["name"]) != "claude-code" || fmt.Sprint(tool["mode"]) != "interactive-pty" {
			t.Fatalf("tool = %v", tool)
		}
		if fmt.Sprint(tool["availability"]) != "available" || fmt.Sprint(tool["source"]) != "node_observed" {
			t.Fatalf("tool = %v", tool)
		}
		if fmt.Sprint(tool["version"]) != "2.1.0" {
			t.Fatalf("tool version = %v", tool["version"])
		}
		cost := plan["cost_source"].(map[string]any)
		if fmt.Sprint(cost["category"]) != "subscription" || cost["known"] != true {
			t.Fatalf("cost_source = %v", cost)
		}
		worktree := plan["target_worktree"].(map[string]any)
		if !strings.Contains(fmt.Sprint(worktree["path_template"]), "/srv/luwu/.luwu/worktrees/") {
			t.Fatalf("worktree = %v", worktree)
		}
		if fmt.Sprint(worktree["branch_template"]) == "" {
			t.Fatal("the branch template must be shown")
		}
		budget := plan["budget"].(map[string]any)
		if budget["input_limit_bytes"].(float64) != 8192 {
			t.Fatalf("budget = %v", budget)
		}
		if budget["available_input_bytes"].(float64) != 8192-512-256 {
			t.Fatalf("available budget = %v", budget["available_input_bytes"])
		}

		// The sensitive material is listed, unauthorised and not rendered.
		sensitive := plan["sensitive_materials"].([]any)
		if len(sensitive) != 1 {
			t.Fatalf("sensitive_materials = %v", sensitive)
		}
		section := sensitive[0].(map[string]any)
		if section["authorized"] != false || section["included"] != false {
			t.Fatalf("sensitive section = %v", section)
		}
		if !hasCode(blockerCodesOf(t, plan), "SENSITIVE_MATERIAL_UNAUTHORIZED") {
			t.Fatalf("blockers = %v", blockerCodesOf(t, plan))
		}
		omissions := plan["omissions"].([]any)
		if len(omissions) != 1 || fmt.Sprint(omissions[0].(map[string]any)["reason"]) != "sensitive_unauthorized" {
			t.Fatalf("omissions = %v", omissions)
		}
		// The secret text never reaches the plan document.
		raw, _ := json.Marshal(view)
		if strings.Contains(string(raw), "should-not-leak-into-the-plan") {
			t.Fatal("unauthorised sensitive content reached the plan")
		}
	})

	h.runSub(t, "an authorisation for that exact version unblocks it", func(t *testing.T, h *harness) {
		auth := h.mustAuthorizeMaterial(csrf, secret, 1, true)
		if auth.status != http.StatusCreated {
			t.Fatalf("authorize: status=%d body=%s", auth.status, auth.body)
		}
		plan := planOf(t, h.mustPreflight(csrf, assignmentID, 1, nil))
		if fmt.Sprint(plan["verdict"]) != "ready" {
			t.Fatalf("blockers = %v", blockerCodesOf(t, plan))
		}
		section := plan["sensitive_materials"].([]any)[0].(map[string]any)
		if section["authorized"] != true || section["included"] != true {
			t.Fatalf("sensitive section = %v", section)
		}
		if len(plan["omissions"].([]any)) != 0 {
			t.Fatalf("omissions = %v", plan["omissions"])
		}
	})

	h.runSub(t, "a new sensitive version needs its own authorisation", func(t *testing.T, h *harness) {
		updated := h.mustAddMaterialVersion(csrf, secret, "api_key=rotated-value", 1)
		if updated.status != http.StatusCreated {
			t.Fatalf("new version: status=%d body=%s", updated.status, updated.body)
		}
		plan := planOf(t, h.mustPreflight(csrf, assignmentID, 1, nil))
		if fmt.Sprint(plan["verdict"]) != "blocked" {
			t.Fatalf("verdict = %v", plan["verdict"])
		}
		if !hasCode(blockerCodesOf(t, plan), "SENSITIVE_MATERIAL_UNAUTHORIZED") {
			t.Fatalf("blockers = %v", blockerCodesOf(t, plan))
		}
		section := plan["sensitive_materials"].([]any)[0].(map[string]any)
		if fmt.Sprint(section["revision"]) != "2" {
			t.Fatalf("revision = %v, want 2", section["revision"])
		}
		// Re-authorising the revoked-then-granted version works.
		if resp := h.mustAuthorizeMaterial(csrf, secret, 2, true); resp.status != http.StatusCreated {
			t.Fatalf("authorize v2: status=%d body=%s", resp.status, resp.body)
		}
		if plan := planOf(t, h.mustPreflight(csrf, assignmentID, 1, nil)); fmt.Sprint(plan["verdict"]) != "ready" {
			t.Fatalf("blockers = %v", blockerCodesOf(t, plan))
		}
		// Revoking makes it blocked again.
		if resp := h.mustAuthorizeMaterial(csrf, secret, 2, false); resp.status != http.StatusOK {
			t.Fatalf("revoke: status=%d body=%s", resp.status, resp.body)
		}
		if plan := planOf(t, h.mustPreflight(csrf, assignmentID, 1, nil)); fmt.Sprint(plan["verdict"]) != "blocked" {
			t.Fatalf("verdict after revoke = %v", plan["verdict"])
		}
	})

	h.runSub(t, "an unknown cost source is shown explicitly", func(t *testing.T, h *harness) {
		botResp := h.do(http.MethodGet, "/api/v1/bots/"+botID, nil, nil)
		revision := int(botResp.data()["bot"].(map[string]any)["revision"].(float64))
		config := botConfig(map[string]bool{conventions: true}, 8192)
		config["cost_source"] = map[string]any{"category": "unknown"}
		versionResp := h.mustCreateBotVersion(csrf, botID, config, revision)
		if versionResp.status != http.StatusCreated {
			t.Fatalf("new bot version: status=%d body=%s", versionResp.status, versionResp.body)
		}
		plan := planOf(t, h.mustPreflight(csrf, assignmentID, 1, nil))
		cost := plan["cost_source"].(map[string]any)
		if cost["known"] != false || fmt.Sprint(cost["category"]) != "unknown" {
			t.Fatalf("cost_source = %v", cost)
		}
		if !hasCode(warningCodesOf(t, plan), "COST_SOURCE_UNKNOWN") {
			t.Fatalf("warnings = %v", warningCodesOf(t, plan))
		}
	})
}

func TestRequiredInputIsNeverTruncatedSilently(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()

	nodeID := h.simNode(probe, csrf, "构建机", "/srv/luwu", "ssh:host-a")
	projectID := projectID(t, h.createProject(csrf, "p-"+uuidKey(), "预算项目"))
	repoID := h.mustCreateRepo(csrf, projectID, "backend")
	h.mustCreateBinding(csrf, projectID, repoID, nodeID, "/srv/luwu/backend")
	bindings := h.do(http.MethodGet, "/api/v1/projects/"+projectID+"/bindings", nil, nil)
	bindingID := bindings.data()["bindings"].([]any)[0].(map[string]any)["id"].(string)

	big := strings.Repeat("长材料内容。", 200) // > 3000 bytes
	required, _ := h.mustCreateMaterial(csrf, projectID, "必需规范", "normal", big)
	optional, _ := h.mustCreateMaterial(csrf, projectID, "可选记忆", "normal", big)
	// The budget leaves about 1.2 KiB of input room, so one big material fits
	// at most.
	botID := h.mustCreateBot(csrf, projectID, "后端 Bot",
		botConfig(map[string]bool{required: true, optional: false}, 2048))
	taskID := h.mustCreateTask(csrf, projectID, "任务", []map[string]any{
		{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test", "input_kind": "code"},
	})
	assignmentID := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)

	plan := planOf(t, h.mustPreflight(csrf, assignmentID, 1, nil))
	if fmt.Sprint(plan["verdict"]) != "blocked" {
		t.Fatalf("verdict = %v", plan["verdict"])
	}
	if !hasCode(blockerCodesOf(t, plan), "REQUIRED_INPUT_OVER_BUDGET") {
		t.Fatalf("blockers = %v", blockerCodesOf(t, plan))
	}
	omissions := plan["omissions"].([]any)
	if len(omissions) == 0 {
		t.Fatal("the omitted inputs must be listed")
	}
	sawRequired := false
	sawOptional := false
	for _, raw := range omissions {
		m := raw.(map[string]any)
		if m["required"] == true {
			sawRequired = true
		} else {
			sawOptional = true
		}
		if fmt.Sprint(m["reason"]) != "budget" {
			t.Fatalf("omission = %v", m)
		}
		if fmt.Sprint(m["impact"]) == "" {
			t.Fatalf("an omission must explain its impact: %v", m)
		}
	}
	if !sawRequired {
		t.Fatalf("the required material that did not fit must be listed: %v", omissions)
	}
	if !sawOptional {
		t.Fatalf("the optional material that did not fit must be listed: %v", omissions)
	}
	if !hasCode(warningCodesOf(t, plan), "OPTIONAL_INPUT_OMITTED") {
		t.Fatalf("warnings = %v", warningCodesOf(t, plan))
	}
	budget := plan["budget"].(map[string]any)
	if budget["over_by_bytes"].(float64) <= 0 {
		t.Fatalf("budget = %v", budget)
	}
	if budget["rendered_bytes"].(float64) > budget["available_input_bytes"].(float64) {
		t.Fatalf("the rendered context exceeded the budget: %v", budget)
	}
}

// ---------------------------------------------------------------------------
// Trust boundary: a client self report proves nothing
// ---------------------------------------------------------------------------

func TestClientSelfReportIsNeverTreatedAsProof(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()

	// The node is reachable, but nothing has been observed yet: the only
	// record is what a person typed in.
	probe.Set("ssh:host-a", nodeprobe.Endpoint{
		Version: "0.1.23", Generation: 1, Reachable: true,
		HostFingerprint: "SHA256:luwu-test-host",
		Tools:           []nodeprobe.ToolState{{Name: "claude-code", Version: "2.1.0", Available: true}},
	})
	nodeID := h.mustCreateNode(csrf, "构建机", "/srv/luwu", "ssh:host-a")

	report := h.mustSelfReport(csrf, nodeID, "ssh:host-a")
	if report.status != http.StatusCreated {
		t.Fatalf("self report: status=%d body=%s", report.status, report.body)
	}
	if trusted, _ := report.data()["trusted"].(bool); trusted {
		t.Fatal("a client self report was reported as trusted")
	}
	if state := fmt.Sprint(report.data()["identity_state"]); state == "confirmed" {
		t.Fatalf("a client self report confirmed the node identity: %q", state)
	}
	check := report.data()["check"].(map[string]any)
	if fmt.Sprint(check["source"]) != "client_report" || check["trusted"] != false {
		t.Fatalf("self report check = %v", check)
	}

	h.runSub(t, "the node view keeps the report as a record, not as its observation", func(t *testing.T, h *harness) {
		resp := h.do(http.MethodGet, "/api/v1/nodes/"+nodeID, nil, nil)
		node := resp.data()["node"].(map[string]any)
		if node["trusted_capability_snapshot_id"] != nil {
			t.Fatalf("the node points at a trusted snapshot after a self report: %v",
				node["trusted_capability_snapshot_id"])
		}
		if state := fmt.Sprint(node["identity_state"]); state == "confirmed" {
			t.Fatalf("identity_state = %q after a self report", state)
		}
		if _, ok := resp.data()["capability"]; ok {
			t.Fatalf("a self report was published as the node capability: %s", resp.body)
		}
		latest, ok := resp.data()["latest_self_report"].(map[string]any)
		if !ok || latest["trusted"] != false {
			t.Fatalf("latest_self_report = %v", resp.data()["latest_self_report"])
		}
	})

	projectID := projectID(t, h.createProject(csrf, "p-"+uuidKey(), "自报项目"))
	repoID := h.mustCreateRepo(csrf, projectID, "backend")
	bindingID := h.mustBindingWithPath(csrf, projectID, repoID, nodeID, "/srv/luwu/backend")
	materialID, _ := h.mustCreateMaterial(csrf, projectID, "约定", "normal", testConvention)
	botID := h.mustCreateBot(csrf, projectID, "后端 Bot", botConfig(map[string]bool{materialID: true}, 8192))
	taskID := h.mustCreateTask(csrf, projectID, "任务", []map[string]any{
		{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test", "input_kind": "code"},
	})
	assignmentID := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)

	h.runSub(t, "the preflight blocks on unproven identity and an unproven tool", func(t *testing.T, h *harness) {
		plan := planOf(t, h.mustPreflight(csrf, assignmentID, 1, nil))
		if fmt.Sprint(plan["verdict"]) != "blocked" {
			t.Fatalf("verdict = %v", plan["verdict"])
		}
		codes := blockerCodesOf(t, plan)
		if !hasCode(codes, "NODE_IDENTITY_UNVERIFIED") {
			t.Fatalf("blockers = %v", codes)
		}
		if !hasCode(codes, "TOOL_UNVERIFIED") {
			t.Fatalf("blockers = %v", codes)
		}
		tool := plan["tool"].(map[string]any)
		if fmt.Sprint(tool["availability"]) == "available" {
			t.Fatalf("a self report made the tool available: %v", tool)
		}
		if fmt.Sprint(tool["source"]) != "client_report" {
			t.Fatalf("tool source = %v, want the self report to be named as its source", tool["source"])
		}
		// The claimed version is shown, clearly attributed to the report.
		if fmt.Sprint(tool["version"]) != "2.1.0" {
			t.Fatalf("tool version = %v", tool["version"])
		}
		node := plan["node"].(map[string]any)
		if trusted, _ := node["identity_trusted"].(bool); trusted {
			t.Fatal("the plan trusts a node whose only record is a self report")
		}
		if _, hasCapability := node["capability"]; hasCapability && node["capability"] != nil {
			t.Fatalf("the plan built a capability section from a self report: %v", node["capability"])
		}
		self, ok := node["latest_self_report"].(map[string]any)
		if !ok || self["trusted"] != false {
			t.Fatalf("latest_self_report = %v", node["latest_self_report"])
		}
	})

	h.runSub(t, "a node observation replaces the claim and unblocks the assignment", func(t *testing.T, h *harness) {
		probed := h.mustProbeNode(csrf, nodeID, "ssh:host-a")
		if probed.status != http.StatusCreated {
			t.Fatalf("probe: status=%d body=%s", probed.status, probed.body)
		}
		if trusted, _ := probed.data()["trusted"].(bool); !trusted {
			t.Fatal("a node observation must be marked trusted")
		}
		plan := planOf(t, h.mustPreflight(csrf, assignmentID, 1, nil))
		if fmt.Sprint(plan["verdict"]) != "ready" {
			t.Fatalf("blockers = %v", blockerCodesOf(t, plan))
		}
		tool := plan["tool"].(map[string]any)
		if fmt.Sprint(tool["availability"]) != "available" || fmt.Sprint(tool["source"]) != "node_observed" {
			t.Fatalf("tool = %v", tool)
		}
		node := plan["node"].(map[string]any)
		if trusted, _ := node["identity_trusted"].(bool); !trusted {
			t.Fatal("a probed node must be reported as trusted")
		}
	})
}

// ---------------------------------------------------------------------------
// Criterion 2: any change to a shown input invalidates the old confirmation
// ---------------------------------------------------------------------------

func TestPreflightGoesStaleWhenAnInputChanges(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()

	nodeID := h.simNode(probe, csrf, "构建机", "/srv/luwu", "ssh:host-a")
	projectID := projectID(t, h.createProject(csrf, "p-"+uuidKey(), "失效项目"))
	repoID := h.mustCreateRepo(csrf, projectID, "backend")
	bindingID := h.mustBindingWithPath(csrf, projectID, repoID, nodeID, "/srv/luwu/backend")

	conventions, _ := h.mustCreateMaterial(csrf, projectID, "约定", "normal", testConvention)
	secret, _ := h.mustCreateMaterial(csrf, projectID, "生产凭据说明", "sensitive", testSensitive)
	botID := h.mustCreateBot(csrf, projectID, "后端 Bot",
		botConfig(map[string]bool{conventions: true, secret: true}, 8192))
	taskID := h.mustCreateTask(csrf, projectID, "任务", []map[string]any{
		{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test", "input_kind": "code"},
	})
	assignmentID := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)
	if resp := h.mustAuthorizeMaterial(csrf, secret, 1, true); resp.status != http.StatusCreated {
		t.Fatalf("authorize: status=%d body=%s", resp.status, resp.body)
	}

	// One ready preflight is the credential the user confirmed.
	confirmed := h.mustPreflight(csrf, assignmentID, 1, nil)
	plan := planOf(t, confirmed)
	if fmt.Sprint(plan["verdict"]) != "ready" {
		t.Fatalf("blockers = %v", blockerCodesOf(t, plan))
	}
	preflightID := fmt.Sprint(confirmed["preflight_id"])
	confirmedDigest := fmt.Sprint(confirmed["plan_digest"])
	confirmedPlan, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("encode plan: %v", err)
	}
	botBefore := fmt.Sprint(plan["bot"].(map[string]any)["version_id"])

	// Every later change must leave the recorded plan exactly as it was and
	// report the credential as stale.
	stillRecorded := func(t *testing.T) map[string]any {
		t.Helper()
		got := h.getPreflight(csrf, preflightID)
		if fmt.Sprint(got["plan_digest"]) != confirmedDigest {
			t.Fatalf("plan_digest changed: %v, want %s", got["plan_digest"], confirmedDigest)
		}
		stored, err := json.Marshal(planOf(t, got))
		if err != nil {
			t.Fatalf("encode stored plan: %v", err)
		}
		if string(stored) != string(confirmedPlan) {
			t.Fatal("the recorded plan was rewritten after the change")
		}
		if stale, _ := got["stale"].(bool); !stale {
			t.Fatalf("the credential must be stale: %v", got)
		}
		if reconfirm, _ := got["reconfirmation_required"].(bool); !reconfirm {
			t.Fatal("a stale credential must require a new confirmation")
		}
		if expired, _ := got["expired"].(bool); expired {
			t.Fatal("the fixture expired; staleness must come from the change alone")
		}
		return got
	}
	changedFields := func(t *testing.T, got map[string]any) []string {
		t.Helper()
		fields := []string{}
		for _, raw := range got["changes"].([]any) {
			fields = append(fields, fmt.Sprint(raw.(map[string]any)["field"]))
		}
		return fields
	}

	h.runSub(t, "revoking a sensitive authorisation invalidates the confirmation", func(t *testing.T, h *harness) {
		if resp := h.mustAuthorizeMaterial(csrf, secret, 1, false); resp.status != http.StatusOK {
			t.Fatalf("revoke: status=%d body=%s", resp.status, resp.body)
		}
		got := stillRecorded(t)
		fields := changedFields(t, got)
		if !hasCode(fields, "sensitive_materials") {
			t.Fatalf("changes = %v", fields)
		}
		if !hasCode(fields, "verdict") {
			t.Fatalf("changes = %v", fields)
		}
		// The old credential still records a ready plan: the change is
		// reported, never patched into the record.
		if fmt.Sprint(planOf(t, got)["verdict"]) != "ready" {
			t.Fatalf("the recorded verdict was rewritten: %v", planOf(t, got)["verdict"])
		}
		// Re-confirming produces a new record with a new digest.
		fresh := h.mustPreflight(csrf, assignmentID, 1, nil)
		if fmt.Sprint(fresh["preflight_id"]) == preflightID {
			t.Fatal("re-confirmation reused the old credential")
		}
		if fmt.Sprint(fresh["plan_digest"]) == confirmedDigest {
			t.Fatal("a changed plan kept the same digest")
		}
		if fmt.Sprint(planOf(t, fresh)["verdict"]) != "blocked" {
			t.Fatalf("verdict = %v", planOf(t, fresh)["verdict"])
		}
	})

	h.runSub(t, "a new sensitive version needs its own confirmation", func(t *testing.T, h *harness) {
		if resp := h.mustAddMaterialVersion(csrf, secret, "api_key=rotated-value", 1); resp.status != http.StatusCreated {
			t.Fatalf("new version: status=%d body=%s", resp.status, resp.body)
		}
		got := stillRecorded(t)
		fields := changedFields(t, got)
		if !hasCode(fields, "materials") {
			t.Fatalf("changes = %v", fields)
		}
		if fmt.Sprint(planOf(t, got)["materials"].([]any)[0].(map[string]any)["revision"]) == "" {
			t.Fatal("the recorded plan lost its material version")
		}
		for _, raw := range planOf(t, got)["materials"].([]any) {
			section := raw.(map[string]any)
			if fmt.Sprint(section["material_id"]) == secret && fmt.Sprint(section["revision"]) != "1" {
				t.Fatalf("the recorded plan followed the material to revision %v", section["revision"])
			}
		}
	})

	h.runSub(t, "a change of the fee source invalidates the confirmation", func(t *testing.T, h *harness) {
		botResp := h.do(http.MethodGet, "/api/v1/bots/"+botID, nil, nil)
		revision := int(botResp.data()["bot"].(map[string]any)["revision"].(float64))
		config := botConfig(map[string]bool{conventions: true, secret: true}, 8192)
		config["cost_source"] = map[string]any{"category": "api_key", "known": true}
		newVersion := h.mustCreateBotVersion(csrf, botID, config, revision)
		if newVersion.status != http.StatusCreated {
			t.Fatalf("new bot version: status=%d body=%s", newVersion.status, newVersion.body)
		}
		got := stillRecorded(t)
		fields := changedFields(t, got)
		if !hasCode(fields, "cost_source") {
			t.Fatalf("changes = %v", fields)
		}
		if !hasCode(fields, "bot") {
			t.Fatalf("changes = %v", fields)
		}
		// The recorded plan still names the version the user confirmed.
		recordedBot := planOf(t, got)["bot"].(map[string]any)
		if fmt.Sprint(recordedBot["version_id"]) != botBefore {
			t.Fatalf("the recorded plan moved to version %v", recordedBot["version_id"])
		}
		if fmt.Sprint(planOf(t, got)["cost_source"].(map[string]any)["category"]) != "subscription" {
			t.Fatalf("the recorded plan moved to another fee source: %v", planOf(t, got)["cost_source"])
		}
		// The next preflight shows the new version and the new fee source.
		fresh := planOf(t, h.mustPreflight(csrf, assignmentID, 1, nil))
		if fmt.Sprint(fresh["bot"].(map[string]any)["version_id"]) == botBefore {
			t.Fatal("the new preflight still used the old bot version")
		}
		if fmt.Sprint(fresh["cost_source"].(map[string]any)["category"]) != "api_key" {
			t.Fatalf("cost_source = %v", fresh["cost_source"])
		}
	})

	h.runSub(t, "the recorded snapshot keeps the frozen material rows", func(t *testing.T, h *harness) {
		got := h.getPreflight(csrf, preflightID)
		snapshotID := fmt.Sprint(got["snapshot_id"])
		snapshot, err := h.ctrl.Store().InputSnapshot(context.Background(), h.ctrl.Store().Read(), snapshotID)
		if err != nil {
			t.Fatalf("read snapshot: %v", err)
		}
		if !strings.Contains(snapshot.ConfigJSON, botBefore) {
			t.Fatalf("the snapshot followed the bot to another version: %s", snapshot.ConfigJSON)
		}
		rows, err := h.ctrl.Store().SnapshotMaterials(context.Background(), h.ctrl.Store().Read(), snapshotID)
		if err != nil {
			t.Fatalf("read snapshot materials: %v", err)
		}
		for _, row := range rows {
			if row.MaterialID == secret && row.MaterialRevision != 1 {
				t.Fatalf("the frozen material row followed the material to revision %d", row.MaterialRevision)
			}
		}
	})
}

// ---------------------------------------------------------------------------
// Criterion 3: readiness is a reminder, never a start
// ---------------------------------------------------------------------------

// eventPayloadsOf returns the decoded payloads of every business event of one
// kind since a cursor.
func eventPayloadsOf(t *testing.T, events []sqlite.BusinessEvent, kind string) []map[string]any {
	t.Helper()
	out := []map[string]any{}
	for _, e := range events {
		if e.Kind != kind {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(e.Payload), &payload); err != nil {
			t.Fatalf("event %s payload = %q: %v", e.Kind, e.Payload, err)
		}
		out = append(out, payload)
	}
	return out
}

func TestReadinessOnlyRemindsAndNeverStartsWork(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()
	ctx := context.Background()

	nodeID := h.simNode(probe, csrf, "构建机", "/srv/luwu", "ssh:host-a")
	projectID := projectID(t, h.createProject(csrf, "p-"+uuidKey(), "提醒项目"))
	repoID := h.mustCreateRepo(csrf, projectID, "backend")
	bindingID := h.mustBindingWithPath(csrf, projectID, repoID, nodeID, "/srv/luwu/backend")
	materialID, _ := h.mustCreateMaterial(csrf, projectID, "约定", "normal", testConvention)
	botID := h.mustCreateBot(csrf, projectID, "后端 Bot", botConfig(map[string]bool{materialID: true}, 8192))
	taskID := h.mustCreateTask(csrf, projectID, "任务", []map[string]any{
		{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test", "input_kind": "code"},
	})
	assignmentID := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)

	h.runSub(t, "a readiness preview records nothing and starts nothing", func(t *testing.T, h *harness) {
		high := h.eventHighWater(ctx)
		resp := h.do(http.MethodGet, "/api/v1/assignments/"+assignmentID+"/readiness", nil, nil)
		if resp.status != http.StatusOK {
			t.Fatalf("readiness: status=%d body=%s", resp.status, resp.body)
		}
		readiness := resp.data()["readiness"].(map[string]any)
		if ready, _ := readiness["ready"].(bool); !ready {
			t.Fatalf("ready = %v, blockers = %v", readiness["ready"], readiness["blockers"])
		}
		if dispatch, _ := readiness["auto_dispatch"].(bool); dispatch {
			t.Fatal("readiness claimed to dispatch automatically")
		}
		if needs, _ := readiness["requires_user_ok"].(bool); !needs {
			t.Fatal("readiness must say that a user confirmation is required")
		}
		if fmt.Sprint(readiness["note"]) == "" {
			t.Fatal("readiness must explain that it is only a reminder")
		}
		if events := h.eventsSince(ctx, high); len(events) != 0 {
			t.Fatalf("a preview wrote %d business events", len(events))
		}
	})

	h.runSub(t, "recording the credential announces readiness as a reminder", func(t *testing.T, h *harness) {
		high := h.eventHighWater(ctx)
		view := h.mustPreflight(csrf, assignmentID, 1, nil)
		if dispatch, _ := view["auto_dispatch"].(bool); dispatch {
			t.Fatal("a preflight claimed to dispatch automatically")
		}
		if view["consumed_by_request"] != nil {
			t.Fatalf("the credential was consumed by %v before any start request", view["consumed_by_request"])
		}
		confirmation := planOf(t, view)["confirmation"].(map[string]any)
		if required, _ := confirmation["required"].(bool); !required {
			t.Fatal("a preflight must always ask for a confirmation")
		}
		if dispatch, _ := confirmation["auto_dispatch"].(bool); dispatch {
			t.Fatal("the confirmation section claimed automatic dispatch")
		}
		if fmt.Sprint(confirmation["items"].([]any)[0]) == "" {
			t.Fatalf("the confirmation must list what is being confirmed: %v", confirmation["items"])
		}

		ready := eventPayloadsOf(t, h.eventsSince(ctx, high), "assignment.ready")
		if len(ready) != 1 {
			t.Fatalf("assignment.ready events = %v", ready)
		}
		if dispatch, _ := ready[0]["auto_dispatch"].(bool); dispatch {
			t.Fatal("the readiness event claimed automatic dispatch")
		}
		if needs, _ := ready[0]["requires_user_ok"].(bool); !needs {
			t.Fatal("the readiness event must say a user confirmation is required")
		}
		if fmt.Sprint(ready[0]["assignment_id"]) != assignmentID {
			t.Fatalf("the reminder names %v", ready[0]["assignment_id"])
		}
		if fmt.Sprint(ready[0]["preflight_id"]) != fmt.Sprint(view["preflight_id"]) {
			t.Fatalf("the reminder names preflight %v", ready[0]["preflight_id"])
		}

		// Nothing was started: the assignment is untouched and the credential
		// is still waiting for a start request to claim it.
		got := h.do(http.MethodGet, "/api/v1/assignments/"+assignmentID, nil, nil)
		if revision := got.data()["assignment"].(map[string]any)["revision"].(float64); revision != 1 {
			t.Fatalf("assignment revision = %v after a preflight, want 1", revision)
		}
		stored := h.getPreflight(csrf, fmt.Sprint(view["preflight_id"]))
		if stored["consumed_by_request"] != nil {
			t.Fatalf("consumed_by_request = %v, want nobody", stored["consumed_by_request"])
		}
	})

	h.runSub(t, "a blocked assignment is reminded with its blockers", func(t *testing.T, h *harness) {
		high := h.eventHighWater(ctx)
		// A prerequisite that cannot be satisfied yet turns the reminder into a
		// blocked one, and it still dispatches nothing.
		upstream := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)
		dependent := h.mustCreateAssignment(csrf, taskID, botID, bindingID,
			[]map[string]any{{"kind": "upstream_delivered", "upstream_assignment_id": upstream}})
		h.mustPreflight(csrf, dependent, 1, nil)

		blocked := eventPayloadsOf(t, h.eventsSince(ctx, high), "assignment.blocked")
		if len(blocked) != 1 {
			t.Fatalf("assignment.blocked events = %v", blocked)
		}
		if codes, _ := blocked[0]["blockers"].([]any); len(codes) == 0 || !hasCode(strsOf(codes), "PREREQUISITE_UNSATISFIED") {
			t.Fatalf("blockers = %v", blocked[0]["blockers"])
		}
		if dispatch, _ := blocked[0]["auto_dispatch"].(bool); dispatch {
			t.Fatal("a blocked reminder claimed automatic dispatch")
		}
	})
}

func strsOf(raw []any) []string {
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		out = append(out, fmt.Sprint(v))
	}
	return out
}

// ---------------------------------------------------------------------------
// Cross project boundaries
// ---------------------------------------------------------------------------

func TestReferencesAcrossProjectsAreRefused(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()

	nodeID := h.simNode(probe, csrf, "构建机", "/srv/luwu", "ssh:host-a")
	projectA := projectID(t, h.createProject(csrf, "pA-"+uuidKey(), "项目甲"))
	projectB := projectID(t, h.createProject(csrf, "pB-"+uuidKey(), "项目乙"))

	repoA := h.mustCreateRepo(csrf, projectA, "backend")
	repoB := h.mustCreateRepo(csrf, projectB, "backend")
	materialA, _ := h.mustCreateMaterial(csrf, projectA, "约定甲", "normal", testConvention)
	materialB, _ := h.mustCreateMaterial(csrf, projectB, "约定乙", "normal", testConvention)
	botA := h.mustCreateBot(csrf, projectA, "后端 Bot", botConfig(map[string]bool{materialA: true}, 8192))
	botB := h.mustCreateBot(csrf, projectB, "后端 Bot", botConfig(map[string]bool{materialB: true}, 8192))
	bindingA := h.mustBindingWithPath(csrf, projectA, repoA, nodeID, "/srv/luwu/a")
	bindingB := h.mustBindingWithPath(csrf, projectB, repoB, nodeID, "/srv/luwu/b")
	taskA := h.mustCreateTask(csrf, projectA, "任务甲", []map[string]any{
		{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test", "input_kind": "code"},
	})

	h.runSub(t, "a binding cannot point at another project's repository", func(t *testing.T, h *harness) {
		resp := h.mustCreateBinding(csrf, projectA, repoB, nodeID, "/srv/luwu/c")
		if resp.status != http.StatusNotFound {
			t.Fatalf("status = %d, want 404: %s", resp.status, resp.body)
		}
	})

	h.runSub(t, "two projects cannot occupy the same path on one node", func(t *testing.T, h *harness) {
		resp := h.mustCreateBinding(csrf, projectB, repoB, nodeID, "/srv/luwu/a")
		if resp.status != http.StatusConflict {
			t.Fatalf("status = %d, want 409: %s", resp.status, resp.body)
		}
	})

	h.runSub(t, "a bot version cannot select another project's material", func(t *testing.T, h *harness) {
		resp := h.do(http.MethodPost, "/api/v1/projects/"+projectA+"/bots", map[string]any{
			"name": "越界 Bot", "max_concurrency": 1,
			"config": botConfig(map[string]bool{materialB: true}, 8192),
		}, h.writeHeaders(csrf, "bot-"+uuidKey()))
		if resp.status != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422: %s", resp.status, resp.body)
		}
		if fmt.Sprint(resp.errorField("material_id")) != materialB {
			t.Fatalf("material_id = %v, want %s", resp.errorField("material_id"), materialB)
		}
	})

	h.runSub(t, "an acceptance item cannot name another project's material", func(t *testing.T, h *harness) {
		resp := h.do(http.MethodPost, "/api/v1/projects/"+projectA+"/tasks", map[string]any{
			"title": "越界任务", "goal": "实现并通过验收",
			"acceptance_items": []map[string]any{{
				"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test",
				"input_kind": "code", "required_materials": []string{materialB},
			}},
		}, h.writeHeaders(csrf, "task-"+uuidKey()))
		if resp.status != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422: %s", resp.status, resp.body)
		}
	})

	h.runSub(t, "an acceptance item cannot name another project's repository", func(t *testing.T, h *harness) {
		resp := h.do(http.MethodPost, "/api/v1/projects/"+projectA+"/tasks", map[string]any{
			"title": "越界任务", "goal": "实现并通过验收",
			"acceptance_items": []map[string]any{{
				"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test",
				"input_kind": "code", "required_repos": []string{repoB},
			}},
		}, h.writeHeaders(csrf, "task-"+uuidKey()))
		if resp.status != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422: %s", resp.status, resp.body)
		}
	})

	h.runSub(t, "an assignment cannot use another project's bot or binding", func(t *testing.T, h *harness) {
		wrongBot := h.do(http.MethodPost, "/api/v1/tasks/"+taskA+"/assignments", map[string]any{
			"bot_id": botB, "binding_id": bindingA, "goal": "实现后端登录接口",
		}, h.writeHeaders(csrf, "asg-"+uuidKey()))
		if wrongBot.status != http.StatusUnprocessableEntity {
			t.Fatalf("foreign bot: status=%d want 422 body=%s", wrongBot.status, wrongBot.body)
		}
		wrongBinding := h.do(http.MethodPost, "/api/v1/tasks/"+taskA+"/assignments", map[string]any{
			"bot_id": botA, "binding_id": bindingB, "goal": "实现后端登录接口",
		}, h.writeHeaders(csrf, "asg-"+uuidKey()))
		if wrongBinding.status != http.StatusUnprocessableEntity {
			t.Fatalf("foreign binding: status=%d want 422 body=%s", wrongBinding.status, wrongBinding.body)
		}
	})

	h.runSub(t, "each project's preflight shows only its own inputs", func(t *testing.T, h *harness) {
		taskB := h.mustCreateTask(csrf, projectB, "任务乙", []map[string]any{
			{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test", "input_kind": "code"},
		})
		assignmentA := h.mustCreateAssignment(csrf, taskA, botA, bindingA, nil)
		assignmentB := h.mustCreateAssignment(csrf, taskB, botB, bindingB, nil)

		planA := planOf(t, h.mustPreflight(csrf, assignmentA, 1, nil))
		planB := planOf(t, h.mustPreflight(csrf, assignmentB, 1, nil))
		if fmt.Sprint(planA["verdict"]) != "ready" || fmt.Sprint(planB["verdict"]) != "ready" {
			t.Fatalf("verdicts = %v / %v (blockers %v / %v)", planA["verdict"], planB["verdict"],
				blockerCodesOf(t, planA), blockerCodesOf(t, planB))
		}
		idsOf := func(plan map[string]any) []string {
			out := []string{}
			for _, raw := range plan["materials"].([]any) {
				out = append(out, fmt.Sprint(raw.(map[string]any)["material_id"]))
			}
			return out
		}
		if ids := idsOf(planA); len(ids) != 1 || ids[0] != materialA {
			t.Fatalf("project A materials = %v", ids)
		}
		if ids := idsOf(planB); len(ids) != 1 || ids[0] != materialB {
			t.Fatalf("project B materials = %v", ids)
		}
		// Both assignments share the node, so each one sees the other node
		// occupancy but only its own binding.
		if fmt.Sprint(planA["binding"].(map[string]any)["binding_id"]) != bindingA {
			t.Fatalf("project A binding = %v", planA["binding"])
		}
		occupied := planA["resource"].(map[string]any)["occupied_paths"].([]any)
		if len(occupied) != 2 {
			t.Fatalf("occupied_paths = %v, want both bindings of the node", occupied)
		}
	})
}

// ---------------------------------------------------------------------------
// Prerequisites: a confirmed delivery needs a human confirmation
// ---------------------------------------------------------------------------

func TestDeliveryConfirmationPrerequisiteNeedsAHumanReview(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()

	nodeID := h.simNode(probe, csrf, "构建机", "/srv/luwu", "ssh:host-a")
	projectID := projectID(t, h.createProject(csrf, "p-"+uuidKey(), "交付确认项目"))
	repoID := h.mustCreateRepo(csrf, projectID, "backend")
	bindingID := h.mustBindingWithPath(csrf, projectID, repoID, nodeID, "/srv/luwu/backend")
	materialID, _ := h.mustCreateMaterial(csrf, projectID, "约定", "normal", testConvention)
	botID := h.mustCreateBot(csrf, projectID, "后端 Bot", botConfig(map[string]bool{materialID: true}, 8192))
	taskID := h.mustCreateTask(csrf, projectID, "任务", []map[string]any{
		{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test", "input_kind": "code"},
	})

	upstream := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)
	deliveryResp := h.do(http.MethodPost, "/api/v1/assignments/"+upstream+"/deliveries", map[string]any{
		"repo_id": repoID, "commit_algorithm": "sha1", "commit_oid": testHeadOID,
		"summary": "后端登录接口", "location_ref": "branch:task/1/2",
	}, h.writeHeaders(csrf, "delivery-"+uuidKey()))
	if deliveryResp.status != http.StatusCreated {
		t.Fatalf("delivery: status=%d body=%s", deliveryResp.status, deliveryResp.body)
	}
	deliveryID := deliveryResp.data()["delivery"].(map[string]any)["id"].(string)

	dependent := h.mustCreateAssignment(csrf, taskID, botID, bindingID,
		[]map[string]any{{"kind": "delivery_confirmed", "delivery_id": deliveryID}})

	prereqOf := func(t *testing.T, plan map[string]any) map[string]any {
		t.Helper()
		prereqs := plan["prerequisites"].([]any)
		if len(prereqs) != 1 {
			t.Fatalf("prerequisites = %v", prereqs)
		}
		return prereqs[0].(map[string]any)
	}

	h.runSub(t, "an unreviewed delivery does not satisfy the prerequisite", func(t *testing.T, h *harness) {
		plan := planOf(t, h.mustPreflight(csrf, dependent, 1, nil))
		if fmt.Sprint(plan["verdict"]) != "blocked" {
			t.Fatalf("verdict = %v", plan["verdict"])
		}
		if !hasCode(blockerCodesOf(t, plan), "PREREQUISITE_UNSATISFIED") {
			t.Fatalf("blockers = %v", blockerCodesOf(t, plan))
		}
		if satisfied, _ := prereqOf(t, plan)["satisfied"].(bool); satisfied {
			t.Fatal("a delivery nobody reviewed satisfied the prerequisite")
		}
	})

	h.runSub(t, "a rejected delivery keeps the dependent blocked", func(t *testing.T, h *harness) {
		resp := h.do(http.MethodPost, "/api/v1/deliveries/"+deliveryID+"/reviews",
			map[string]any{"decision": "reject", "reason": "测试没跑过"},
			h.writeHeaders(csrf, "review-"+uuidKey()))
		if resp.status != http.StatusCreated {
			t.Fatalf("review: status=%d body=%s", resp.status, resp.body)
		}
		plan := planOf(t, h.mustPreflight(csrf, dependent, 1, nil))
		if fmt.Sprint(plan["verdict"]) != "blocked" {
			t.Fatalf("verdict = %v", plan["verdict"])
		}
		if satisfied, _ := prereqOf(t, plan)["satisfied"].(bool); satisfied {
			t.Fatal("a rejected delivery satisfied the prerequisite")
		}
	})

	h.runSub(t, "a passed review satisfies it with the review as evidence", func(t *testing.T, h *harness) {
		resp := h.do(http.MethodPost, "/api/v1/deliveries/"+deliveryID+"/reviews",
			map[string]any{"decision": "pass", "reason": "人工核对通过"},
			h.writeHeaders(csrf, "review-"+uuidKey()))
		if resp.status != http.StatusCreated {
			t.Fatalf("review: status=%d body=%s", resp.status, resp.body)
		}
		plan := planOf(t, h.mustPreflight(csrf, dependent, 1, nil))
		if fmt.Sprint(plan["verdict"]) != "ready" {
			t.Fatalf("blockers = %v", blockerCodesOf(t, plan))
		}
		prereq := prereqOf(t, plan)
		if satisfied, _ := prereq["satisfied"].(bool); !satisfied {
			t.Fatalf("prerequisite = %v", prereq)
		}
		if evidence := fmt.Sprint(prereq["evidence"]); !strings.HasPrefix(evidence, "review:") {
			t.Fatalf("evidence = %q, want the review it rests on", evidence)
		}
		// Satisfying a prerequisite is a reminder only: the dependent is not
		// started and its queued credential is not consumed.
		got := h.do(http.MethodGet, "/api/v1/assignments/"+dependent, nil, nil)
		if revision := got.data()["assignment"].(map[string]any)["revision"].(float64); revision != 1 {
			t.Fatalf("assignment revision = %v, want 1", revision)
		}
	})
}

// ---------------------------------------------------------------------------
// The confirmation credential is single use
// ---------------------------------------------------------------------------

// TestConfirmedCredentialIsConsumedOnlyOnce covers the storage claim behind a
// start request: the credential the user confirmed authorises exactly one
// start, and it is frozen from the moment it is consumed. Consuming it is the
// start request's job, so the claim is exercised on the store while the record
// itself is created and read through the API.
func TestConfirmedCredentialIsConsumedOnlyOnce(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()
	ctx := context.Background()

	nodeID := h.simNode(probe, csrf, "构建机", "/srv/luwu", "ssh:host-a")
	projectID := projectID(t, h.createProject(csrf, "p-"+uuidKey(), "单次消费项目"))
	repoID := h.mustCreateRepo(csrf, projectID, "backend")
	bindingID := h.mustBindingWithPath(csrf, projectID, repoID, nodeID, "/srv/luwu/backend")
	materialID, _ := h.mustCreateMaterial(csrf, projectID, "约定", "normal", testConvention)
	botID := h.mustCreateBot(csrf, projectID, "后端 Bot", botConfig(map[string]bool{materialID: true}, 8192))
	taskID := h.mustCreateTask(csrf, projectID, "任务", []map[string]any{
		{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test", "input_kind": "code"},
	})
	assignmentID := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)

	view := h.mustPreflight(csrf, assignmentID, 1, nil)
	preflightID := fmt.Sprint(view["preflight_id"])
	digest := fmt.Sprint(view["plan_digest"])
	if fmt.Sprint(planOf(t, view)["verdict"]) != "ready" {
		t.Fatalf("blockers = %v", blockerCodesOf(t, planOf(t, view)))
	}

	store := h.ctrl.Store()
	consume := func(requestID string) error {
		return store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			return store.ConsumePreflight(ctx, tx, preflightID, requestID, store.NowMS())
		})
	}

	if err := consume("req-first"); err != nil {
		t.Fatalf("first consumption: %v", err)
	}
	err := consume("req-second")
	if err == nil {
		t.Fatal("the same credential authorised a second start")
	}
	if !errors.Is(err, sqlite.ErrConflict) {
		t.Fatalf("second consumption error = %v, want ErrConflict", err)
	}

	// The API view names the one request that claimed it, and the plan the
	// user confirmed is unchanged.
	got := h.getPreflight(csrf, preflightID)
	if fmt.Sprint(got["consumed_by_request"]) != "req-first" {
		t.Fatalf("consumed_by_request = %v, want req-first", got["consumed_by_request"])
	}
	if fmt.Sprint(got["plan_digest"]) != digest {
		t.Fatalf("plan_digest = %v, want %s", got["plan_digest"], digest)
	}
	if stale, _ := got["stale"].(bool); stale {
		t.Fatalf("the credential went stale without any input changing: %v", got["changes"])
	}

	// A consumed credential is frozen: it cannot be re-stamped or revived.
	err = store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, execErr := tx.ExecContext(ctx,
			`UPDATE preflights SET consumed_by_request = 'req-third' WHERE id = ?`, preflightID)
		return execErr
	})
	if err == nil {
		t.Fatal("a consumed credential was re-stamped")
	}
	again := h.getPreflight(csrf, preflightID)
	if fmt.Sprint(again["consumed_by_request"]) != "req-first" {
		t.Fatalf("consumed_by_request = %v after a refused re-stamp", again["consumed_by_request"])
	}
}

// TestRepositoryCreationRecordsTrustedRemoteAndListsAliases covers #74 at the
// HTTP boundary: a trusted remote given at registration is stored as the
// repository's confirmed alias, every repository view carries its aliases as an
// array (never null), and a remote already owned by another repository of the
// project refuses the whole registration instead of leaving a repository
// without its alias behind.
func TestRepositoryCreationRecordsTrustedRemoteAndListsAliases(t *testing.T) {
	h, _ := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()

	project := projectID(t, h.createProject(csrf, "p-"+uuidKey(), "别名项目"))
	const remote = "git@example.com:team/app.git"

	h.runSub(t, "registration with a trusted remote records and returns the alias", func(t *testing.T, h *harness) {
		resp := h.do(http.MethodPost, "/api/v1/projects/"+project+"/repositories",
			map[string]any{"logical_key": "app", "trusted_remote": remote},
			h.writeHeaders(csrf, "repo-"+uuidKey()))
		if resp.status != http.StatusCreated {
			t.Fatalf("create repository: status=%d body=%s", resp.status, resp.body)
		}
		repo := resp.data()["repository"].(map[string]any)
		repoID := fmt.Sprint(repo["id"])
		aliases, ok := repo["aliases"].([]any)
		if !ok || len(aliases) != 1 {
			t.Fatalf("created repository aliases = %#v, want one alias", repo["aliases"])
		}
		alias := aliases[0].(map[string]any)
		if alias["trusted_remote"] != remote || alias["repo_id"] != repoID || alias["project_id"] != project {
			t.Fatalf("alias = %#v", alias)
		}
		if alias["id"] == "" || alias["confirmed_by"] == "" || alias["confirmed_at"].(float64) <= 0 {
			t.Fatalf("alias misses confirmation fields: %#v", alias)
		}
		if strings.Contains(string(resp.body), `"aliases":null`) {
			t.Fatalf("aliases serialized as null: %s", resp.body)
		}

		// The registration audit trail records the alias confirmation too.
		ctx := context.Background()
		rows, err := h.ctrl.Store().Read().QueryContext(ctx,
			`SELECT COUNT(*) FROM audit_events WHERE object_id = ? AND action = ?`,
			repoID, "repository.alias_create")
		if err != nil {
			t.Fatalf("query audit: %v", err)
		}
		defer rows.Close()
		var audits int
		if rows.Next() {
			if err := rows.Scan(&audits); err != nil {
				t.Fatalf("scan audit: %v", err)
			}
		}
		if audits != 1 {
			t.Fatalf("alias audit events = %d, want 1", audits)
		}

		list := h.do(http.MethodGet, "/api/v1/projects/"+project+"/repositories", nil, nil)
		if list.status != http.StatusOK {
			t.Fatalf("list repositories: status=%d body=%s", list.status, list.body)
		}
		repos := list.data()["repositories"].([]any)
		if len(repos) != 1 {
			t.Fatalf("repositories = %s", list.body)
		}
		listed := repos[0].(map[string]any)
		listedAliases, ok := listed["aliases"].([]any)
		if !ok || len(listedAliases) != 1 {
			t.Fatalf("listed aliases = %#v, want one", listed["aliases"])
		}
		if got := listedAliases[0].(map[string]any)["trusted_remote"]; got != remote {
			t.Fatalf("listed trusted_remote = %v, want %q", got, remote)
		}
		if strings.Contains(string(list.body), `"aliases":null`) {
			t.Fatalf("listed aliases serialized as null: %s", list.body)
		}
	})

	h.runSub(t, "a conflicting trusted remote refuses creation and leaves no dirty repository", func(t *testing.T, h *harness) {
		resp := h.do(http.MethodPost, "/api/v1/projects/"+project+"/repositories",
			map[string]any{"logical_key": "app-fork", "trusted_remote": remote},
			h.writeHeaders(csrf, "repo-"+uuidKey()))
		if resp.status != http.StatusConflict {
			t.Fatalf("status = %d, want 409: %s", resp.status, resp.body)
		}
		if got := resp.errorCode(); got != "REPOSITORY_ALIAS_CONFLICT" {
			t.Fatalf("code = %q, want REPOSITORY_ALIAS_CONFLICT", got)
		}
		if got := resp.errorField("trusted_remote"); got != remote {
			t.Fatalf("details.trusted_remote = %v", got)
		}
		if repoID, _ := resp.errorField("repo_id").(string); repoID == "" {
			t.Fatalf("details.repo_id missing: %s", resp.body)
		}

		list := h.do(http.MethodGet, "/api/v1/projects/"+project+"/repositories", nil, nil)
		repos := list.data()["repositories"].([]any)
		if len(repos) != 1 {
			t.Fatalf("conflicting creation left a repository behind: %s", list.body)
		}
		if key := repos[0].(map[string]any)["logical_key"]; key != "app" {
			t.Fatalf("logical_key = %v, want app", key)
		}
	})

	h.runSub(t, "registration without a trusted remote lists aliases as an empty array", func(t *testing.T, h *harness) {
		resp := h.do(http.MethodPost, "/api/v1/projects/"+project+"/repositories",
			map[string]any{"logical_key": "docs"},
			h.writeHeaders(csrf, "repo-"+uuidKey()))
		if resp.status != http.StatusCreated {
			t.Fatalf("create repository: status=%d body=%s", resp.status, resp.body)
		}
		repo := resp.data()["repository"].(map[string]any)
		aliases, ok := repo["aliases"].([]any)
		if !ok || len(aliases) != 0 {
			t.Fatalf("aliases = %#v, want empty array", repo["aliases"])
		}
		if strings.Contains(string(resp.body), `"aliases":null`) {
			t.Fatalf("aliases serialized as null: %s", resp.body)
		}

		list := h.do(http.MethodGet, "/api/v1/projects/"+project+"/repositories", nil, nil)
		if strings.Contains(string(list.body), `"aliases":null`) {
			t.Fatalf("listed aliases serialized as null: %s", list.body)
		}
		for _, raw := range list.data()["repositories"].([]any) {
			repo := raw.(map[string]any)
			aliases, ok := repo["aliases"].([]any)
			if !ok {
				t.Fatalf("repository %v has no aliases array: %s", repo["logical_key"], list.body)
			}
			switch repo["logical_key"] {
			case "docs":
				if len(aliases) != 0 {
					t.Fatalf("docs aliases = %v, want empty", aliases)
				}
			case "app":
				if len(aliases) != 1 {
					t.Fatalf("app aliases = %v, want one", aliases)
				}
			default:
				t.Fatalf("unexpected repository %v", repo["logical_key"])
			}
		}
	})
}
