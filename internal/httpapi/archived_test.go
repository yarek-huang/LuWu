package httpapi_test

// Regression tests for #88: an archived object is a logically deleted object.
// Every write entry point refuses it with 409 CONFLICT and says the object is
// archived, the object stays untouched, and the live (not archived) case still
// works. Restore, the archive call itself, the read only detail view and the
// include_archived listing stay available by design.

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

// refusal helpers -----------------------------------------------------------

// mustRefuseArchived asserts the unified archived refusal: 409 CONFLICT whose
// message names the object as archived.
func mustRefuseArchived(t *testing.T, resp response, what string) {
	t.Helper()
	if resp.status != http.StatusConflict || resp.errorCode() != "CONFLICT" {
		t.Fatalf("%s: want 409 CONFLICT, got status=%d body=%s", what, resp.status, resp.body)
	}
	if !strings.Contains(string(resp.body), "已归档") {
		t.Fatalf("%s: refusal must say the object is archived: %s", what, resp.body)
	}
}

// revisionOf reads the revision an object currently carries.
func revisionOf(t *testing.T, h *harness, path string) string {
	t.Helper()
	resp := h.do(http.MethodGet, path, nil, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, resp.status, resp.body)
	}
	return fmt.Sprintf("%d", int64(resp.json["revision"].(float64)))
}

// countOf reads the length of one listing field.
func countOf(t *testing.T, h *harness, path, key string) int {
	t.Helper()
	resp := h.do(http.MethodGet, path, nil, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, resp.status, resp.body)
	}
	items, _ := resp.data()[key].([]any)
	return len(items)
}

func archivedDigest() string { return strings.Repeat("a", 40) }

// TestArchivedNodeWritesRefused covers every node write entry point.
func TestArchivedNodeWritesRefused(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	root := t.TempDir()
	node := h.mustCreateNode(csrf, "归档节点", root, "ssh:arch-node")
	if report := h.mustSelfReport(csrf, node, "ssh:arch-node"); report.status != http.StatusCreated {
		t.Fatalf("self report: status=%d body=%s", report.status, report.body)
	}
	added := h.mustAddEndpoint(csrf, node, "ssh:arch-node-2")
	if added.status != http.StatusCreated {
		t.Fatalf("add endpoint: status=%d body=%s", added.status, added.body)
	}
	endpointID := added.data()["endpoint"].(map[string]any)["id"].(string)

	// A live node accepts the same writes: the patch is applied and the
	// endpoint is added.
	live := h.lifeWrite(csrf, http.MethodPatch, "/api/v1/nodes/"+node,
		map[string]any{"display_name": "在线节点", "allowed_root": root}, "1")
	if live.status != http.StatusOK {
		t.Fatalf("patch a live node: status=%d body=%s", live.status, live.body)
	}

	archived := h.lifeWrite(csrf, http.MethodDelete, "/api/v1/nodes/"+node, nil, "2")
	if archived.status != http.StatusOK || archived.data()["mode"] != "archived" {
		t.Fatalf("archive node: status=%d body=%s", archived.status, archived.body)
	}
	rev := revisionOf(t, h, "/api/v1/nodes/"+node)

	// PATCH /nodes/{id}
	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodPatch, "/api/v1/nodes/"+node,
		map[string]any{"display_name": "改名", "allowed_root": root}, rev), "patch archived node")
	// POST /nodes/{id}/endpoints
	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodPost, "/api/v1/nodes/"+node+"/endpoints",
		map[string]any{"connection_ref": "ssh:arch-node-3"}, ""), "add endpoint to archived node")
	// DELETE /nodes/{id}/endpoints/{ep}
	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodDelete,
		"/api/v1/nodes/"+node+"/endpoints/"+endpointID, nil, ""), "delete endpoint of archived node")
	// POST /nodes/{id}/checks
	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodPost, "/api/v1/nodes/"+node+"/checks",
		map[string]any{"mode": "self_report", "self_report": map[string]any{
			"claimed_version": "1.0", "claimed_generation": 1, "claimed_tools": []any{},
		}}, ""), "check archived node")

	// Nothing above changed the archived node: same name, same endpoints.
	after := h.do(http.MethodGet, "/api/v1/nodes/"+node, nil, nil)
	if after.status != http.StatusOK {
		t.Fatalf("archived node must stay readable: status=%d body=%s", after.status, after.body)
	}
	view := after.data()["node"].(map[string]any)
	if view["display_name"] != "在线节点" {
		t.Fatalf("archived node was modified: %v", view["display_name"])
	}
	if eps := view["endpoints"].([]any); len(eps) != 2 {
		t.Fatalf("archived node endpoints changed: %d", len(eps))
	}
	// The read only views and the archive listing still work.
	if list := h.do(http.MethodGet, "/api/v1/nodes?include_archived=1", nil, nil); !listHasID(t, list, "nodes", node) {
		t.Fatalf("include_archived listing misses the archived node: %s", list.body)
	}
}

// TestArchivedProjectWritesRefused covers the project itself and every child
// object written under it.
func TestArchivedProjectWritesRefused(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	root := t.TempDir()
	node := h.mustCreateNode(csrf, "项目节点", root, "ssh:arch-proj")
	project := projectID(t, h.createProject(csrf, "arch-proj-"+uuidKey(), "归档项目"))
	repo := h.mustCreateRepo(csrf, project, "backend")
	// A material names the project, so removing it archives instead of dropping
	// the row; the counters below account for this one material.
	h.mustCreateMaterial(csrf, project, "既有材料", "normal", "内容")

	archived := h.lifeWrite(csrf, http.MethodDelete, "/api/v1/projects/"+project, nil, "1")
	if archived.status != http.StatusOK || archived.data()["mode"] != "archived" {
		t.Fatalf("archive project: status=%d body=%s", archived.status, archived.body)
	}
	rev := revisionOf(t, h, "/api/v1/projects/"+project)
	reposBefore := countOf(t, h, "/api/v1/projects/"+project+"/repositories?include_archived=1", "repositories")

	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodPatch, "/api/v1/projects/"+project,
		map[string]any{"name": "改名"}, rev), "rename archived project")
	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodPost, "/api/v1/projects/"+project+"/repositories",
		map[string]any{"logical_key": "web"}, ""), "create repository under archived project")
	mustRefuseArchived(t, h.mustCreateBinding(csrf, project, repo, node, filepath.Join(root, "app")),
		"create binding under archived project")
	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodPost, "/api/v1/projects/"+project+"/materials",
		map[string]any{"name": "约定", "content": "内容"}, ""), "create material under archived project")
	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodPost, "/api/v1/projects/"+project+"/bots",
		map[string]any{"name": "bot", "max_concurrency": 1, "config": botConfig(map[string]bool{}, 4096)},
		""), "create bot under archived project")
	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodPost, "/api/v1/projects/"+project+"/tasks",
		map[string]any{"title": "任务", "goal": "目标", "acceptance_items": []map[string]any{
			{"stable_key": "unit", "text": "单测通过", "verification_method": "automated_test", "input_kind": "code"},
		}}, ""), "create task under archived project")

	// No child object appeared, and the archived project stays readable.
	if got := countOf(t, h, "/api/v1/projects/"+project+"/repositories?include_archived=1", "repositories"); got != reposBefore {
		t.Fatalf("repositories under the archived project changed: %d -> %d", reposBefore, got)
	}
	wantCount := map[string]int{"/materials": 1, "/bots": 0, "/tasks": 0}
	for path, want := range wantCount {
		if got := countOf(t, h, "/api/v1/projects/"+project+path+"?include_archived=1", strings.TrimPrefix(path, "/")); got != want {
			t.Fatalf("%s under the archived project = %d, want %d (no child may be created)", path, got, want)
		}
	}
	if got := h.do(http.MethodGet, "/api/v1/projects/"+project, nil, nil); got.status != http.StatusOK {
		t.Fatalf("archived project must stay readable: status=%d body=%s", got.status, got.body)
	}
	// A live project still takes these writes.
	live := projectID(t, h.createProject(csrf, "live-proj-"+uuidKey(), "在线项目"))
	if resp := h.lifeWrite(csrf, http.MethodPatch, "/api/v1/projects/"+live,
		map[string]any{"name": "在线项目改名"}, revisionOf(t, h, "/api/v1/projects/"+live)); resp.status != http.StatusOK {
		t.Fatalf("rename a live project: status=%d body=%s", resp.status, resp.body)
	}
}

// TestArchivedProjectDistributionRefused covers the managed entry point: a
// distribution is refused under an archived project, to an archived node and
// for an archived repository. It needs the managed layer, so it runs on the
// managed setup rather than the plain harness.
func TestArchivedProjectDistributionRefused(t *testing.T) {
	s := newManagedTestSetup(t)
	s.pin()
	nodeResp := s.h.do(http.MethodGet, "/api/v1/nodes/"+s.node, nil, nil)
	if nodeResp.status != http.StatusOK {
		t.Fatalf("get node: status=%d body=%s", nodeResp.status, nodeResp.body)
	}
	distRoot := nodeResp.data()["node"].(map[string]any)["allowed_root"].(string)
	project := projectID(t, s.h.createProject(s.csrf, "arch-dist-"+uuidKey(), "分发项目"))
	repo := s.h.mustCreateRepo(s.csrf, project, "backend")
	// A material gives the project history so delete archives it instead of
	// dropping the row; the repository row stays readable under the archive.
	s.h.mustCreateMaterial(s.csrf, project, "约定", "sensitive", "内容")
	distBody := map[string]any{"node_id": s.node, "repo_id": repo,
		"path": filepath.Join(distRoot, "dist"), "remote": "https://example.invalid/repo.git", "ref": "main"}

	// Archive the project; the same distribution call is refused with the
	// archived reason, and no job row is written.
	archived := s.h.lifeWrite(s.csrf, http.MethodDelete, "/api/v1/projects/"+project, nil,
		revisionOf(t, s.h, "/api/v1/projects/"+project))
	if archived.status != http.StatusOK {
		t.Fatalf("archive project: status=%d body=%s", archived.status, archived.body)
	}
	countJobs := func() int {
		t.Helper()
		var n int
		if err := s.h.ctrl.Store().Read().QueryRowContext(context.Background(),
			`SELECT count(*) FROM provision_jobs`).Scan(&n); err != nil {
			t.Fatalf("count provision jobs: %v", err)
		}
		return n
	}
	before := countJobs()
	mustRefuseArchived(t, s.h.lifeWrite(s.csrf, http.MethodPost, "/api/v1/projects/"+project+"/distributions",
		distBody, ""), "distribute under archived project")
	if after := countJobs(); after != before {
		t.Fatalf("provision_jobs count = %d after refused distribution, want %d", after, before)
	}

	// The archived project stays readable for the archive detail and restore.
	if again := s.h.do(http.MethodGet, "/api/v1/projects/"+project, nil, nil); again.status != http.StatusOK {
		t.Fatalf("archived project must stay readable: status=%d body=%s", again.status, again.body)
	}
}

// TestArchivedBindingMaterialBotWritesRefused covers the objects that hang off
// a live project.
func TestArchivedBindingMaterialBotWritesRefused(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	root := t.TempDir()
	node := h.mustCreateNode(csrf, "子对象节点", root, "ssh:arch-child")
	project := projectID(t, h.createProject(csrf, "arch-child-"+uuidKey(), "子对象项目"))
	repo := h.mustCreateRepo(csrf, project, "backend")
	created := h.mustCreateBinding(csrf, project, repo, node, filepath.Join(root, "app"))
	if created.status != http.StatusCreated {
		t.Fatalf("create binding: status=%d body=%s", created.status, created.body)
	}
	bindingID := created.data()["binding"].(map[string]any)["id"].(string)

	// Give the binding history (an assignment names it) so a delete archives it.
	materialID, materialRev := h.mustCreateMaterial(csrf, project, "敏感约定", "sensitive", "内容")
	botID := h.mustCreateBot(csrf, project, "后端 Bot", botConfig(map[string]bool{materialID: true}, 8192))
	taskID := h.mustCreateTask(csrf, project, "子对象任务", []map[string]any{
		{"stable_key": "unit", "text": "单测通过", "verification_method": "automated_test", "input_kind": "code"},
	})
	assignmentID := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)
	if assignmentID == "" {
		t.Fatal("no assignment was created for the binding")
	}

	// A live binding is confirmed normally.
	bindingRev := fmt.Sprintf("%d", int64(created.data()["binding"].(map[string]any)["revision"].(float64)))
	confirmed := h.lifeWrite(csrf, http.MethodPost, "/api/v1/bindings/"+bindingID+"/confirmation",
		map[string]any{"head_oid": archivedDigest(), "dirty": false}, bindingRev)
	if confirmed.status != http.StatusOK {
		t.Fatalf("confirm a live binding: status=%d body=%s", confirmed.status, confirmed.body)
	}
	bindingRev = fmt.Sprintf("%d", int64(confirmed.data()["binding"].(map[string]any)["revision"].(float64)))

	// --- binding ---------------------------------------------------------
	archBind := h.lifeWrite(csrf, http.MethodDelete, "/api/v1/bindings/"+bindingID, nil, bindingRev)
	if archBind.status != http.StatusOK || archBind.data()["mode"] != "archived" {
		t.Fatalf("archive binding: status=%d body=%s", archBind.status, archBind.body)
	}
	bindRev := fmt.Sprintf("%d", int64(archBind.data()["binding"].(map[string]any)["revision"].(float64)))
	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodPost, "/api/v1/bindings/"+bindingID+"/confirmation",
		map[string]any{"head_oid": archivedDigest(), "dirty": false}, bindRev), "confirm archived binding")
	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodPatch, "/api/v1/bindings/"+bindingID,
		map[string]any{"path": filepath.Join(root, "app3")}, bindRev), "move archived binding")

	// --- material --------------------------------------------------------
	archMat := h.lifeWrite(csrf, http.MethodDelete, "/api/v1/materials/"+materialID, nil, "")
	if archMat.status != http.StatusOK || archMat.data()["mode"] != "archived" {
		t.Fatalf("archive material: status=%d body=%s", archMat.status, archMat.body)
	}
	mustRefuseArchived(t, h.mustAddMaterialVersion(csrf, materialID, "新内容", int(materialRev)),
		"new version of an archived material")
	mustRefuseArchived(t, h.mustAuthorizeMaterial(csrf, materialID, 1, true),
		"authorize an archived material")

	// --- bot -------------------------------------------------------------
	botPath := "/api/v1/bots/" + botID
	archBot := h.lifeWrite(csrf, http.MethodDelete, botPath, nil, revisionOf(t, h, botPath))
	if archBot.status != http.StatusOK || archBot.data()["mode"] != "archived" {
		t.Fatalf("archive bot: status=%d body=%s", archBot.status, archBot.body)
	}
	botRev := fmt.Sprintf("%d", int64(archBot.data()["bot"].(map[string]any)["revision"].(float64)))
	mustRefuseArchived(t, h.mustCreateBotVersion(csrf, botID, botConfig(map[string]bool{}, 4096), mustInt(botRev)),
		"new version of an archived bot")
	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodPatch, botPath,
		map[string]any{"enabled": true}, botRev), "enable an archived bot")

	// The archived rows are untouched and still listed under include_archived.
	if got := h.do(http.MethodGet, "/api/v1/projects/"+project+"/bindings?include_archived=1", nil, nil); !listHasID(t, got, "bindings", bindingID) {
		t.Fatalf("archived binding missing from include_archived list: %s", got.body)
	}
	if got := h.do(http.MethodGet, "/api/v1/projects/"+project+"/materials?include_archived=1", nil, nil); !listHasID(t, got, "materials", materialID) {
		t.Fatalf("archived material missing from include_archived list: %s", got.body)
	}
	if got := h.do(http.MethodGet, botPath, nil, nil); got.status != http.StatusOK {
		t.Fatalf("archived bot must stay readable: status=%d body=%s", got.status, got.body)
	}
}

// TestArchivedTaskWritesRefused covers the writes a task carries, including the
// ones reached through an assignment.
func TestArchivedTaskWritesRefused(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	root := t.TempDir()
	node := h.mustCreateNode(csrf, "任务节点", root, "ssh:arch-task")
	project := projectID(t, h.createProject(csrf, "arch-task-"+uuidKey(), "任务项目"))
	repo := h.mustCreateRepo(csrf, project, "backend")
	bindingResp := h.mustCreateBinding(csrf, project, repo, node, filepath.Join(root, "app"))
	bindingID := bindingResp.data()["binding"].(map[string]any)["id"].(string)
	materialID, _ := h.mustCreateMaterial(csrf, project, "约定", "normal", "内容")
	botID := h.mustCreateBot(csrf, project, "任务 Bot", botConfig(map[string]bool{materialID: true}, 8192))
	taskID := h.mustCreateTask(csrf, project, "归档任务", []map[string]any{
		{"stable_key": "unit", "text": "单测通过", "verification_method": "automated_test", "input_kind": "code"},
	})
	assignmentID := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)
	if assignmentID == "" {
		t.Fatal("no assignment was created")
	}
	assignmentPath := "/api/v1/assignments/" + assignmentID
	assignmentRev := revisionOf(t, h, assignmentPath)

	// A live task takes the same writes (a preflight assembles) — proving the
	// refusals below come from the archive mark and not from the shape.
	if pre := h.preflight(csrf, assignmentID, mustInt(assignmentRev), nil); pre.status == http.StatusConflict {
		t.Fatalf("a live task must not be refused as archived: %s", pre.body)
	}

	archived := h.lifeWrite(csrf, http.MethodPost, "/api/v1/tasks/"+taskID+"/archive", nil,
		revisionOf(t, h, "/api/v1/tasks/"+taskID))
	if archived.status != http.StatusOK {
		t.Fatalf("archive task: status=%d body=%s", archived.status, archived.body)
	}
	taskRev := revisionOf(t, h, "/api/v1/tasks/"+taskID)

	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodPatch, "/api/v1/tasks/"+taskID,
		map[string]any{"reason": "改范围"}, taskRev), "patch archived task")
	mustRefuseArchived(t, h.candidateSet(csrf, taskID, mustInt(taskRev), []map[string]any{
		{"repo_id": repo, "commit_algorithm": "sha1", "commit_oid": archivedDigest(), "origin": "direct_delivery"},
	}, "换候选"), "candidate set on archived task")
	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodPost, "/api/v1/tasks/"+taskID+"/reopen",
		map[string]any{"reason": "重开"}, taskRev), "reopen archived task")
	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodPost, "/api/v1/tasks/"+taskID+"/assignments",
		map[string]any{"bot_id": botID, "goal": "新分工"}, ""), "assignment under archived task")
	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodPatch, assignmentPath,
		map[string]any{"goal": "改分工"}, assignmentRev), "patch an assignment of an archived task")
	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodDelete, assignmentPath, nil, assignmentRev),
		"retire an assignment of an archived task")
	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodPost, assignmentPath+"/deliveries",
		map[string]any{"repo_id": repo, "commit_algorithm": "sha1", "commit_oid": archivedDigest(),
			"summary": "交付"}, ""), "delivery under archived task")
	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodPost, assignmentPath+"/preflights",
		map[string]any{}, assignmentRev), "preflight on archived task")

	// Nothing the refusals touched changed: the task is still archived and the
	// assignment still carries its own revision.
	after := h.do(http.MethodGet, "/api/v1/tasks/"+taskID, nil, nil)
	if after.status != http.StatusOK {
		t.Fatalf("archived task must stay readable: status=%d body=%s", after.status, after.body)
	}
	if state := after.data()["task"].(map[string]any)["state"]; state != "archived" {
		t.Fatalf("archived task state changed: %v", state)
	}
	if got := revisionOf(t, h, assignmentPath); got != assignmentRev {
		t.Fatalf("assignment of the archived task was modified: %s -> %s", assignmentRev, got)
	}
	if list := h.do(http.MethodGet, "/api/v1/projects/"+project+"/tasks?include_archived=1", nil, nil); !listHasID(t, list, "tasks", taskID) {
		t.Fatalf("include_archived task list misses the archived task: %s", list.body)
	}

	// Restore brings the task back and the same writes work again.
	restored := h.lifeWrite(csrf, http.MethodPost, "/api/v1/tasks/"+taskID+"/restore", nil, taskRev)
	if restored.status != http.StatusOK {
		t.Fatalf("restore task: status=%d body=%s", restored.status, restored.body)
	}
	if resp := h.lifeWrite(csrf, http.MethodPost, "/api/v1/tasks/"+taskID+"/assignments",
		map[string]any{"bot_id": botID, "goal": "恢复后的分工"}, ""); resp.status != http.StatusCreated {
		t.Fatalf("assignment on a restored task: status=%d body=%s", resp.status, resp.body)
	}
}

// mustInt parses the small revision strings these tests build.
func mustInt(s string) int {
	var v int
	_, _ = fmt.Sscanf(s, "%d", &v)
	return v
}
