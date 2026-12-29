package httpapi_test

import (
	"fmt"
	"net/http"
	"testing"
)

// ---------------------------------------------------------------------------
// 只读视图增量字段：
//   * GET /assignments/{id} 增量返回 runs 与 deliveries（刷新后不丢历史）；
//   * GET /tasks/{id} 与 GET /projects/{id}/tasks 增量返回 active_run_count
//     与 assignments[].current_delivery_id；
//   * GET /tasks/{id}/acceptance-review 增量返回 candidates、evidence 与
//     open_conflicts。
// 这些都是既有查询方法拼出的读模型：不改 schema，也不改已有字段语义。
// ---------------------------------------------------------------------------

func TestAssignmentReadModelKeepsRunsAndDeliveriesAcrossRefresh(t *testing.T) {
	f := newDispatchFixture(t)
	preflightID, digest := f.freshPreflight(f.assignmentID)
	resp := f.dispatch(f.assignmentID, "read-model-dispatch", preflightID, digest)
	if resp.status != http.StatusAccepted {
		t.Fatalf("dispatch: status=%d body=%s", resp.status, resp.body)
	}
	runID := fmt.Sprint(resp.data()["dispatch"].(map[string]any)["run_id"])

	assignmentView := func() map[string]any {
		t.Helper()
		got := f.h.do(http.MethodGet, "/api/v1/assignments/"+f.assignmentID, nil, nil)
		if got.status != http.StatusOK {
			t.Fatalf("get assignment: status=%d body=%s", got.status, got.body)
		}
		return got.data()["assignment"].(map[string]any)
	}
	taskView := func() map[string]any {
		t.Helper()
		got := f.h.do(http.MethodGet, "/api/v1/tasks/"+f.taskID, nil, nil)
		if got.status != http.StatusOK {
			t.Fatalf("get task: status=%d body=%s", got.status, got.body)
		}
		return got.data()["task"].(map[string]any)
	}

	// A run that has never been isolated or released: listed, active, not isolated.
	before := assignmentView()
	runs, ok := before["runs"].([]any)
	if !ok || len(runs) != 1 {
		t.Fatalf("assignment runs = %v (want exactly one attempt)", before["runs"])
	}
	run := runs[0].(map[string]any)
	if fmt.Sprint(run["run_id"]) != runID {
		t.Fatalf("run_id = %v want %s", run["run_id"], runID)
	}
	if run["attempt_no"] != float64(1) || run["active"] != true || run["isolated"] != false {
		t.Fatalf("run summary = %v", run)
	}
	if run["bot_slot_released"] != false {
		t.Fatalf("a new run must still hold its bot slot: %v", run)
	}
	for _, key := range []string{"phase", "created_at", "updated_at"} {
		if _, ok := run[key]; !ok {
			t.Fatalf("run summary misses %s: %v", key, run)
		}
	}
	if _, ok := before["deliveries"].([]any); !ok {
		t.Fatalf("assignment deliveries must be a list: %v", before["deliveries"])
	}
	// The task view counts the active run without guessing a state.
	task := taskView()
	if task["active_run_count"] != float64(1) {
		t.Fatalf("active_run_count = %v want 1", task["active_run_count"])
	}

	// A registered delivery shows up on refresh, with its commit and state.
	deliveryID := f.h.mustCreateDelivery(f.csrf, f.assignmentID, f.repoID, "1234567890123456789012345678901234567890", "读模型交付")
	afterDelivery := assignmentView()
	deliveries := afterDelivery["deliveries"].([]any)
	if len(deliveries) != 1 {
		t.Fatalf("deliveries = %v (want one)", afterDelivery["deliveries"])
	}
	delivery := deliveries[0].(map[string]any)
	if fmt.Sprint(delivery["id"]) != deliveryID || fmt.Sprint(delivery["repo_id"]) != f.repoID {
		t.Fatalf("delivery summary = %v", delivery)
	}
	if fmt.Sprint(delivery["commit_algorithm"]) != "sha1" ||
		fmt.Sprint(delivery["commit_oid"]) != "1234567890123456789012345678901234567890" {
		t.Fatalf("delivery commit = %v", delivery)
	}
	if fmt.Sprint(delivery["summary"]) == "" || fmt.Sprint(delivery["state"]) != "submitted" {
		t.Fatalf("delivery summary fields = %v", delivery)
	}
	if _, ok := delivery["location_ref"]; !ok {
		t.Fatalf("delivery summary misses location_ref: %v", delivery)
	}

	// A human review names the current delivery on both the assignment and the
	// task-level assignment summary.
	if review := f.h.mustReviewDelivery(f.csrf, deliveryID, "pass", "核对通过"); review.status != http.StatusCreated {
		t.Fatalf("review delivery: status=%d body=%s", review.status, review.body)
	}
	reviewed := assignmentView()
	if fmt.Sprint(reviewed["current_delivery_id"]) != deliveryID {
		t.Fatalf("current_delivery_id = %v want %s", reviewed["current_delivery_id"], deliveryID)
	}
	if fmt.Sprint(reviewed["review_state"]) != "passed" {
		t.Fatalf("review_state = %v want passed", reviewed["review_state"])
	}
	reviewedTask := taskView()
	summaries := reviewedTask["assignments"].([]any)
	if len(summaries) != 1 || fmt.Sprint(summaries[0].(map[string]any)["current_delivery_id"]) != deliveryID {
		t.Fatalf("task assignments summary = %v", reviewedTask["assignments"])
	}
	// The project task list uses the same read model.
	list := f.h.do(http.MethodGet, "/api/v1/projects/"+f.projectID+"/tasks", nil, nil)
	if list.status != http.StatusOK {
		t.Fatalf("list tasks: status=%d body=%s", list.status, list.body)
	}
	listed := list.data()["tasks"].([]any)[0].(map[string]any)
	if listed["active_run_count"] != float64(1) {
		t.Fatalf("listed active_run_count = %v want 1", listed["active_run_count"])
	}
	if got := listed["assignments"].([]any)[0].(map[string]any)["current_delivery_id"]; fmt.Sprint(got) != deliveryID {
		t.Fatalf("listed current_delivery_id = %v want %s", got, deliveryID)
	}

	// Isolation is recorded on the run but releases neither the assignment nor
	// the bot slot.
	iso := f.h.do(http.MethodPost, "/api/v1/runs/"+runID+"/isolations",
		map[string]any{"reason": "状态不明", "risk_acknowledged": true},
		f.h.writeHeaders(f.csrf, "read-model-isolate"))
	if iso.status != http.StatusCreated {
		t.Fatalf("isolate: status=%d body=%s", iso.status, iso.body)
	}
	isolated := assignmentView()["runs"].([]any)[0].(map[string]any)
	if isolated["isolated"] != true || isolated["active"] != true || isolated["bot_slot_released"] != false {
		t.Fatalf("isolated run summary = %v", isolated)
	}

	// The separately confirmed slot release shows up on the run while the run
	// stays active.
	release := f.h.do(http.MethodPost, "/api/v1/runs/"+runID+"/bot-slot-releases",
		map[string]any{"reason": "用户另行确认", "billing_risk_acknowledged": true},
		f.h.writeHeaders(f.csrf, "read-model-release"))
	if release.status != http.StatusCreated {
		t.Fatalf("release bot slot: status=%d body=%s", release.status, release.body)
	}
	released := assignmentView()["runs"].([]any)[0].(map[string]any)
	if released["bot_slot_released"] != true || released["active"] != true {
		t.Fatalf("released run summary = %v", released)
	}
}

func TestAcceptanceReviewReadModelListsCandidatesEvidenceAndOpenConflicts(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()
	seed := h.seedProject(probe, csrf, []string{"backend"})
	taskID, items := h.mustTaskItems(csrf, seed.projectID, "验收读模型", []map[string]any{
		{"stable_key": "unit", "text": "后端单测通过", "verification_method": "automated_test",
			"input_kind": "code", "required_repos": []string{seed.repoIDs["backend"]}},
	})

	// A fresh task: all three lists are present and are arrays (never null).
	fresh := h.acceptanceView(csrf, taskID)
	for _, key := range []string{"candidates", "evidence", "open_conflicts"} {
		raw, ok := fresh[key].([]any)
		if !ok || len(raw) != 0 {
			t.Fatalf("fresh %s = %#v (want an empty array)", key, fresh[key])
		}
	}

	bindingID := h.bindingIDOf(csrf, seed.projectID, seed.repoIDs["backend"])
	assignment := h.mustCreateAssignment(csrf, taskID, seed.botID, bindingID, nil)
	delivery := h.mustCreateDelivery(csrf, assignment, seed.repoIDs["backend"], oidBackend1, "后端交付 B1")
	if resp := h.mustReviewDelivery(csrf, delivery, "pass", "交付核对通过"); resp.status != http.StatusCreated {
		t.Fatalf("review delivery: status=%d body=%s", resp.status, resp.body)
	}
	set := h.mustCandidateSet(csrf, taskID, h.taskRevisionOf(csrf, taskID), []map[string]any{
		h.mustCandidateSetEntry(seed.repoIDs["backend"], oidBackend1, "direct_delivery",
			[]map[string]any{{"delivery_id": delivery, "adoption": "full"}}),
	}, "B1 候选")
	candidate := candidateIDOf(t, set, seed.repoIDs["backend"])
	h.mustCandidateAvailable(csrf, candidate, seed.nodeID, oidBackend1)

	repos := []map[string]any{repoInput(seed.repoIDs["backend"], candidate, oidBackend1, seed.nodeID)}
	passEvidence := h.mustRecordEvidence(csrf, taskID, evidenceBody(
		"automated_test", "automation_run", "pass", []string{items["unit"]}, repos, nil))
	failEvidence := h.mustRecordEvidence(csrf, taskID, evidenceBody(
		"automated_test", "automation_run", "fail", []string{items["unit"]}, repos, nil))
	passID := passEvidence.data()["evidence"].(map[string]any)["id"].(string)
	failID := failEvidence.data()["evidence"].(map[string]any)["id"].(string)
	conflictIDs := stringList(failEvidence.data()["conflict_ids"])
	if len(conflictIDs) == 0 {
		t.Fatalf("a contradictory report must open a conflict: %s", failEvidence.body)
	}
	conflictID := conflictIDs[0]

	view := h.acceptanceView(csrf, taskID)

	candidates := view["candidates"].([]any)
	if len(candidates) != 1 {
		t.Fatalf("candidates = %v", view["candidates"])
	}
	cand := candidates[0].(map[string]any)
	if fmt.Sprint(cand["repo_id"]) != seed.repoIDs["backend"] ||
		fmt.Sprint(cand["candidate_id"]) != candidate ||
		fmt.Sprint(cand["commit_algorithm"]) != "sha1" ||
		fmt.Sprint(cand["commit_oid"]) != oidBackend1 ||
		fmt.Sprint(cand["origin"]) != "direct_delivery" {
		t.Fatalf("candidate read model = %v", cand)
	}
	if cand["revision"] != float64(1) || cand["review_due"] != false {
		t.Fatalf("candidate revision/review_due = %v / %v", cand["revision"], cand["review_due"])
	}
	sources := cand["sources"].([]any)
	if len(sources) != 1 {
		t.Fatalf("candidate sources = %v", cand["sources"])
	}
	source := sources[0].(map[string]any)
	if fmt.Sprint(source["delivery_id"]) != delivery || fmt.Sprint(source["adoption"]) != "full" {
		t.Fatalf("candidate source = %v", source)
	}

	evidence := view["evidence"].([]any)
	if len(evidence) != 2 {
		t.Fatalf("evidence = %v (want two records)", view["evidence"])
	}
	byID := map[string]map[string]any{}
	for _, raw := range evidence {
		record := raw.(map[string]any)
		byID[fmt.Sprint(record["id"])] = record
	}
	if _, ok := byID[passID]; !ok {
		t.Fatalf("passing report %s missing from evidence: %v", passID, view["evidence"])
	}
	ev := byID[failID]
	if ev == nil {
		t.Fatalf("failing report %s missing from evidence", failID)
	}
	if fmt.Sprint(ev["result"]) != "fail" ||
		fmt.Sprint(ev["verification_method"]) != "automated_test" ||
		fmt.Sprint(ev["source_kind"]) != "automation_run" ||
		fmt.Sprint(ev["validity"]) != "current" {
		t.Fatalf("evidence read model = %v", ev)
	}
	for _, key := range []string{"confirmed_by", "confirmed_at", "items", "repos", "materials"} {
		if _, ok := ev[key]; !ok {
			t.Fatalf("evidence read model misses %s: %v", key, ev)
		}
	}
	if gotItems := ev["items"].([]any); len(gotItems) != 1 ||
		fmt.Sprint(gotItems[0].(map[string]any)["item_id"]) != items["unit"] {
		t.Fatalf("evidence items = %v", ev["items"])
	}
	gotRepos := ev["repos"].([]any)
	if len(gotRepos) != 1 {
		t.Fatalf("evidence repos = %v", ev["repos"])
	}
	repoRef := gotRepos[0].(map[string]any)
	if fmt.Sprint(repoRef["repo_id"]) != seed.repoIDs["backend"] ||
		fmt.Sprint(repoRef["commit_oid"]) != oidBackend1 {
		t.Fatalf("evidence repo input = %v", repoRef)
	}

	conflicts := view["open_conflicts"].([]any)
	if len(conflicts) != 1 {
		t.Fatalf("open_conflicts = %v", view["open_conflicts"])
	}
	conflict := conflicts[0].(map[string]any)
	if fmt.Sprint(conflict["id"]) != conflictID ||
		fmt.Sprint(conflict["item_id"]) != items["unit"] ||
		conflict["item_revision"] != float64(1) ||
		fmt.Sprint(conflict["state"]) != "open" {
		t.Fatalf("open conflict read model = %v", conflict)
	}
	if _, ok := conflict["scope_ref"]; !ok {
		t.Fatalf("open conflict read model misses scope_ref: %v", conflict)
	}
	if members := stringList(conflict["members"]); !containsAll(members, passID, failID) {
		t.Fatalf("open conflict members = %v (want both reports)", members)
	}

	// Once a human resolves the conflict it is history: the list is empty again
	// and is still an array.
	retest := h.mustRecordEvidence(csrf, taskID, evidenceBody(
		"automated_test", "automation_run", "pass", []string{items["unit"]}, repos,
		map[string]any{"supersedes_id": failID}))
	replacementID := retest.data()["evidence"].(map[string]any)["id"].(string)
	resolved := h.submitConflictReview(csrf, taskID, conflictID, h.taskRevisionOf(csrf, taskID),
		"superseded_by_retest", "复测通过", replacementID)
	if resolved.status != http.StatusCreated {
		t.Fatalf("resolve conflict: status=%d body=%s", resolved.status, resolved.body)
	}
	after := h.acceptanceView(csrf, taskID)
	remaining, ok := after["open_conflicts"].([]any)
	if !ok || len(remaining) != 0 {
		t.Fatalf("resolved conflict must drop out of open_conflicts: %#v", after["open_conflicts"])
	}
	if got := len(after["evidence"].([]any)); got != 3 {
		t.Fatalf("evidence count after retest = %d want 3", got)
	}
}
