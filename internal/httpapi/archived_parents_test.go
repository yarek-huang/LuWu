package httpapi_test

// Regression tests for #89 (review of #88): archiving a project closes every
// child object written under it, even the rows that are themselves still live —
// repository, alias, binding, bot, material, task, assignment, delivery,
// preflight and dispatch. The second half covers the preflight blockers for an
// archived node, an archived binding and an archived material, and the audit
// record the distribution path writes when it releases an archived repository's
// remote.

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

// bindingRevOf reads a binding's revision from the project's binding list.
func bindingRevOf(t *testing.T, h *harness, project, bindingID string) string {
	t.Helper()
	resp := h.do(http.MethodGet, "/api/v1/projects/"+project+"/bindings?include_archived=1", nil, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("list bindings: status=%d body=%s", resp.status, resp.body)
	}
	for _, raw := range resp.data()["bindings"].([]any) {
		b, _ := raw.(map[string]any)
		if b != nil && b["id"] == bindingID {
			return fmt.Sprintf("%d", int64(b["revision"].(float64)))
		}
	}
	t.Fatalf("binding %s is not listed: %s", bindingID, resp.body)
	return ""
}

// repoRevOf reads a repository's revision from the project's repository list.
func repoRevOf(t *testing.T, h *harness, project, repoID string) string {
	t.Helper()
	resp := h.do(http.MethodGet, "/api/v1/projects/"+project+"/repositories?include_archived=1", nil, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("list repositories: status=%d body=%s", resp.status, resp.body)
	}
	for _, raw := range resp.data()["repositories"].([]any) {
		r, _ := raw.(map[string]any)
		if r != nil && r["id"] == repoID {
			return fmt.Sprintf("%d", int64(r["revision"].(float64)))
		}
	}
	t.Fatalf("repository %s is not listed: %s", repoID, resp.body)
	return ""
}

// readyFixture builds a live project whose assignment assembles a ready plan,
// so every refusal below can be attributed to the archive mark alone.
type readyFixture struct {
	h            *harness
	csrf         string
	root         string
	node         string
	project      string
	repo         string
	binding      string
	material     string
	materialRev  int64
	materialBody string
	bot          string
	task         string
	assignment   string
	assignmentRv int
}

func newReadyFixture(t *testing.T) *readyFixture {
	t.Helper()
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()
	f := &readyFixture{h: h, csrf: csrf, root: "/srv/luwu"}
	f.node = h.simNode(probe, csrf, "预检节点", "/srv/luwu", "ssh:host-a")
	f.project = projectID(t, h.createProject(csrf, "ready-"+uuidKey(), "预检项目"))
	f.repo = h.mustCreateRepo(csrf, f.project, "backend")
	f.binding = h.mustBindingWithPath(csrf, f.project, f.repo, f.node, "/srv/luwu/backend")
	f.materialBody = "归档材料正文-" + uuidKey()
	f.material, f.materialRev = h.mustCreateMaterial(csrf, f.project, "约定", "normal", f.materialBody)
	f.bot = h.mustCreateBot(csrf, f.project, "后端 Bot", botConfig(map[string]bool{f.material: true}, 8192))
	f.task = h.mustCreateTask(csrf, f.project, "预检任务", []map[string]any{
		{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test", "input_kind": "code"},
	})
	f.assignment = h.mustCreateAssignment(csrf, f.task, f.bot, f.binding, nil)
	f.assignmentRv = mustInt(revisionOf(t, h, "/api/v1/assignments/"+f.assignment))
	if plan := planOf(t, h.mustPreflight(csrf, f.assignment, f.assignmentRv, nil)); fmt.Sprint(plan["verdict"]) != "ready" {
		t.Fatalf("fixture preflight is not ready: blockers=%v", blockerCodesOf(t, plan))
	}
	return f
}

// TestArchivedProjectClosesItsChildWrites covers P1-1: every child write entry
// point of an existing, still live object answers 409 once its project is
// archived.
func TestArchivedProjectClosesItsChildWrites(t *testing.T) {
	f := newReadyFixture(t)
	h := f.h

	// A live project accepts the alias and the binding confirmation first: the
	// refusals below must come from the archive mark, not from the shape.
	aliasPath := "/api/v1/projects/" + f.project + "/repositories/" + f.repo
	alias := h.lifeWrite(f.csrf, http.MethodPost, aliasPath+"/aliases",
		map[string]any{"trusted_remote": "git@example.invalid:luwu/closed.git"}, "")
	if alias.status != http.StatusCreated {
		t.Fatalf("create alias: status=%d body=%s", alias.status, alias.body)
	}
	aliasID := alias.data()["alias"].(map[string]any)["id"].(string)
	assignPath := "/api/v1/assignments/" + f.assignment
	bindingPath := "/api/v1/bindings/" + f.binding
	taskPath := "/api/v1/tasks/" + f.task

	archived := h.lifeWrite(f.csrf, http.MethodDelete, "/api/v1/projects/"+f.project, nil,
		revisionOf(t, h, "/api/v1/projects/"+f.project))
	if archived.status != http.StatusOK {
		t.Fatalf("archive project: status=%d body=%s", archived.status, archived.body)
	}
	preflightsBefore := countOf(t, h, "/api/v1/projects/"+f.project+"/tasks", "tasks")

	// Task edit and a new assignment under the task.
	mustRefuseArchived(t, h.lifeWrite(f.csrf, http.MethodPatch, taskPath,
		map[string]any{"reason": "改范围"}, revisionOf(t, h, taskPath)), "patch a task of an archived project")
	mustRefuseArchived(t, h.lifeWrite(f.csrf, http.MethodPost, taskPath+"/assignments",
		map[string]any{"bot_id": f.bot, "goal": "新分工"}, ""), "assignment under a task of an archived project")
	// A delivery under the existing assignment.
	mustRefuseArchived(t, h.lifeWrite(f.csrf, http.MethodPost, assignPath+"/deliveries",
		map[string]any{"repo_id": f.repo, "commit_algorithm": "sha1", "commit_oid": archivedDigest(),
			"summary": "交付"}, ""), "delivery under an assignment of an archived project")
	// A new preflight for the existing assignment.
	mustRefuseArchived(t, h.lifeWrite(f.csrf, http.MethodPost, assignPath+"/preflights",
		map[string]any{}, revisionOf(t, h, assignPath)), "preflight of an archived project")
	// Confirming the binding and moving it.
	mustRefuseArchived(t, h.lifeWrite(f.csrf, http.MethodPost, bindingPath+"/confirmation",
		map[string]any{"head_oid": archivedDigest(), "dirty": false},
		bindingRevOf(t, h, f.project, f.binding)), "confirm a binding of an archived project")
	mustRefuseArchived(t, h.lifeWrite(f.csrf, http.MethodPatch, bindingPath,
		map[string]any{"path": filepath.Join(f.root, "moved")},
		bindingRevOf(t, h, f.project, f.binding)), "move a binding of an archived project")
	// The repository itself and its alias.
	mustRefuseArchived(t, h.lifeWrite(f.csrf, http.MethodPatch, aliasPath,
		map[string]any{"logical_key": "renamed"}, repoRevOf(t, h, f.project, f.repo)),
		"update a repository of an archived project")
	mustRefuseArchived(t, h.lifeWrite(f.csrf, http.MethodDelete, aliasPath+"/aliases/"+aliasID, nil, ""),
		"delete an alias of an archived project")
	// The archive list stays readable, and nothing above created a task.
	if got := countOf(t, h, "/api/v1/projects/"+f.project+"/tasks", "tasks"); got != preflightsBefore {
		t.Fatalf("tasks under the archived project = %d, want %d", got, preflightsBefore)
	}
}

// TestArchivedRepositoryAliasDeleteRefused covers the second half of the alias
// guard: an archived repository of a live project may not have its alias
// removed either.
func TestArchivedRepositoryAliasDeleteRefused(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	project := projectID(t, h.createProject(csrf, "arch-repo-"+uuidKey(), "归档仓库项目"))
	repo := h.mustCreateRepo(csrf, project, "backend")
	repoPath := "/api/v1/projects/" + project + "/repositories/" + repo

	alias := h.lifeWrite(csrf, http.MethodPost, repoPath+"/aliases",
		map[string]any{"trusted_remote": "git@example.invalid:luwu/archived.git"}, "")
	if alias.status != http.StatusCreated {
		t.Fatalf("create alias: status=%d body=%s", alias.status, alias.body)
	}
	aliasID := alias.data()["alias"].(map[string]any)["id"].(string)

	// History (a finished job naming the repository) makes the delete archive
	// the row instead of dropping it.
	histNode := h.mustCreateNode(csrf, "历史节点", t.TempDir(), "ssh:hist-"+uuidKey())
	insertFinishedJob(t, h, histNode, project, repo)
	archived := h.lifeWrite(csrf, http.MethodDelete, repoPath, nil, "1")
	if archived.status != http.StatusOK || archived.data()["mode"] != "archived" {
		t.Fatalf("archive repository: status=%d body=%s", archived.status, archived.body)
	}
	mustRefuseArchived(t, h.lifeWrite(csrf, http.MethodDelete, repoPath+"/aliases/"+aliasID, nil, ""),
		"delete an alias of an archived repository")
	// The alias row is still there: the refusal changed nothing.
	if got := h.do(http.MethodGet, "/api/v1/projects/"+project+"/repositories?include_archived=1", nil, nil); !listHasID(t, got, "repositories", repo) {
		t.Fatalf("archived repository must stay in the include_archived listing: %s", got.body)
	}
}

// TestArchivedObjectsBlockPreflight covers P1-2 end to end: a readiness preview
// and a new preflight both name the archived node, binding and material, and an
// archived material's body never reaches the recorded snapshot.
func TestArchivedObjectsBlockPreflight(t *testing.T) {
	t.Run("an archived material blocks and its body is not read", func(t *testing.T) {
		f := newReadyFixture(t)
		h, csrf := f.h, f.csrf
		archived := h.lifeWrite(csrf, http.MethodDelete, "/api/v1/materials/"+f.material, nil, "")
		if archived.status != http.StatusOK || archived.data()["mode"] != "archived" {
			t.Fatalf("archive material: status=%d body=%s", archived.status, archived.body)
		}
		readiness := h.do(http.MethodGet, "/api/v1/assignments/"+f.assignment+"/readiness", nil, nil)
		if readiness.status != http.StatusOK {
			t.Fatalf("readiness: status=%d body=%s", readiness.status, readiness.body)
		}
		if ready, _ := readiness.data()["readiness"].(map[string]any)["ready"].(bool); ready {
			t.Fatalf("readiness is still ready with an archived material: %s", readiness.body)
		}
		if !strings.Contains(string(readiness.body), "材料已归档") {
			t.Fatalf("readiness must name the archived material: %s", readiness.body)
		}
		view := h.mustPreflight(csrf, f.assignment, f.assignmentRv, nil)
		plan := planOf(t, view)
		if fmt.Sprint(plan["verdict"]) == "ready" || !hasCode(blockerCodesOf(t, plan), "MATERIAL_ARCHIVED") {
			t.Fatalf("verdict=%v blockers=%v", plan["verdict"], blockerCodesOf(t, plan))
		}
		recorded := h.do(http.MethodGet, "/api/v1/preflights/"+fmt.Sprint(view["preflight_id"]), nil, nil)
		if recorded.status != http.StatusOK {
			t.Fatalf("get preflight: status=%d body=%s", recorded.status, recorded.body)
		}
		if strings.Contains(string(recorded.body), f.materialBody) {
			t.Fatal("the body of an archived material reached the recorded preflight")
		}
	})

	t.Run("an archived binding blocks", func(t *testing.T) {
		f := newReadyFixture(t)
		h, csrf := f.h, f.csrf
		bindingPath := "/api/v1/bindings/" + f.binding
		archived := h.lifeWrite(csrf, http.MethodDelete, bindingPath, nil, bindingRevOf(t, h, f.project, f.binding))
		if archived.status != http.StatusOK || archived.data()["mode"] != "archived" {
			t.Fatalf("archive binding: status=%d body=%s", archived.status, archived.body)
		}
		if got := h.do(http.MethodGet, "/api/v1/assignments/"+f.assignment+"/readiness", nil, nil); got.status != http.StatusOK ||
			!strings.Contains(string(got.body), "绑定已归档") {
			t.Fatalf("readiness must name the archived binding: status=%d body=%s", got.status, got.body)
		}
		plan := planOf(t, h.mustPreflight(csrf, f.assignment, f.assignmentRv, nil))
		if fmt.Sprint(plan["verdict"]) == "ready" || !hasCode(blockerCodesOf(t, plan), "BINDING_ARCHIVED") {
			t.Fatalf("verdict=%v blockers=%v", plan["verdict"], blockerCodesOf(t, plan))
		}
	})

	t.Run("an archived node blocks", func(t *testing.T) {
		f := newReadyFixture(t)
		h, csrf := f.h, f.csrf
		// A live node may not be archived while one of its bindings is live, so
		// the row the plan reads is archived directly: this is the state the
		// preflight has to refuse, whatever wrote it.
		now := h.clock.Now().UTC().UnixMilli()
		if err := h.writeRaw(`UPDATE nodes SET archived_at = ?, revision = revision + 1, updated_at = ? WHERE id = ?`,
			now, now, f.node); err != nil {
			t.Fatalf("archive node row: %v", err)
		}
		if got := h.do(http.MethodGet, "/api/v1/assignments/"+f.assignment+"/readiness", nil, nil); got.status != http.StatusOK ||
			!strings.Contains(string(got.body), "节点已归档") {
			t.Fatalf("readiness must name the archived node: status=%d body=%s", got.status, got.body)
		}
		plan := planOf(t, h.mustPreflight(csrf, f.assignment, f.assignmentRv, nil))
		if fmt.Sprint(plan["verdict"]) == "ready" || !hasCode(blockerCodesOf(t, plan), "NODE_ARCHIVED") {
			t.Fatalf("verdict=%v blockers=%v", plan["verdict"], blockerCodesOf(t, plan))
		}
	})
}

// TestArchivedProjectDispatchRefused covers the dispatch path: an existing
// assignment of an archived project cannot be dispatched even though its task,
// bot, binding and preflight credential are all still live.
func TestArchivedProjectDispatchRefused(t *testing.T) {
	f := newDispatchFixture(t)
	preflightID, digest := f.freshPreflight(f.assignmentID)

	archived := f.h.lifeWrite(f.csrf, http.MethodDelete, "/api/v1/projects/"+f.projectID, nil,
		revisionOf(t, f.h, "/api/v1/projects/"+f.projectID))
	if archived.status != http.StatusOK {
		t.Fatalf("archive project: status=%d body=%s", archived.status, archived.body)
	}
	resp := f.dispatch(f.assignmentID, "dispatch-archived-"+uuidKey(), preflightID, digest)
	if resp.status != http.StatusConflict || resp.errorCode() != "CONFLICT" {
		t.Fatalf("dispatch of an archived project: want 409 CONFLICT, got status=%d body=%s",
			resp.status, resp.body)
	}
	if !strings.Contains(string(resp.body), "项目已归档，不能派发") {
		t.Fatalf("the refusal must name the archived project: %s", resp.body)
	}
	if runs := countRunsOf(t, f); runs != 0 {
		t.Fatalf("a refused dispatch created %d runs", runs)
	}
}

// countRunsOf counts every run row of the fixture's data directory.
func countRunsOf(t *testing.T, f *dispatchFixture) int {
	t.Helper()
	var n int
	if err := f.h.ctrl.Store().Read().QueryRowContext(context.Background(),
		`SELECT count(*) FROM runs WHERE assignment_id = ?`, f.assignmentID).Scan(&n); err != nil {
		t.Fatalf("count runs: %v", err)
	}
	return n
}

// TestDistributionTrustAuditsReleasedArchivedAlias covers P2-3: the distribution
// path that trusts its source is the third way a remote is claimed, and it
// leaves the same repository.alias_release audit record as the other two.
func TestDistributionTrustAuditsReleasedArchivedAlias(t *testing.T) {
	s := newManagedTestSetup(t)
	s.pin()
	const remote = "git@example.invalid:luwu/audit.git"
	oid := strings.Repeat("b", 40)

	first := s.repos[0]
	dist := s.distribute(first, filepath.Join(s.root, "backend"), remote, oid)
	if dist.status < 200 || dist.status >= 300 {
		t.Fatalf("first distribution: status=%d body=%s", dist.status, dist.body)
	}
	s.settle(fmt.Sprint(s.managedJobOf(dist)["id"]))

	// The distribution gave the repository history, so a delete archives it and
	// it keeps its alias row while no longer owning the remote.
	archive := s.h.lifeWrite(s.csrf, http.MethodDelete,
		"/api/v1/projects/"+s.proj+"/repositories/"+first, nil, "1")
	if archive.status != http.StatusOK || archive.data()["mode"] != "archived" {
		t.Fatalf("archive repository: status=%d body=%s", archive.status, archive.body)
	}
	before := len(s.auditSummaries("repository.alias_release"))

	fork := s.h.mustCreateRepo(s.csrf, s.proj, "audit-fork")
	second := s.distribute(fork, filepath.Join(s.root, "audit-fork"), remote, oid)
	if second.status < 200 || second.status >= 300 {
		t.Fatalf("distribution claiming an archived owner's remote: status=%d body=%s",
			second.status, second.body)
	}
	s.settle(fmt.Sprint(s.managedJobOf(second)["id"]))

	summaries := s.auditSummaries("repository.alias_release")
	if len(summaries) != before+1 {
		t.Fatalf("repository.alias_release audits = %d, want %d (one release recorded by the distribution)",
			len(summaries), before+1)
	}
	if !strings.Contains(summaries[0], remote) {
		t.Fatalf("alias release audit = %q, want the released remote named", summaries[0])
	}
}
