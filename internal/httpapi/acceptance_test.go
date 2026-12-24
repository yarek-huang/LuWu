package httpapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// ---------------------------------------------------------------------------
// Criterion 1: one final candidate per repository, source and partial adoption
// records kept, single repository default, multi repository adjustment, a
// material only review without any repository, and a candidate list that misses
// a required repository is refused.
// ---------------------------------------------------------------------------

func TestOneCandidatePerRepoWithSourcesAndMaterialOnlyReview(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()

	h.runSub(t, "a single repository project defaults a code item to that repository", func(t *testing.T, h *harness) {
		seed := h.seedProject(probe, csrf, []string{"backend"})
		taskID, items := h.mustTaskItems(csrf, seed.projectID, "单仓默认", []map[string]any{
			{"stable_key": "unit", "text": "后端单测通过", "verification_method": "automated_test", "input_kind": "code"},
		})
		// The saved item has no explicit repository: the review reports the
		// single repository of the project as its required input.
		review := h.reviewOf(csrf, taskID)
		verdict := itemVerdict(t, review, items["unit"])
		// The default is visible: the item's required repository is the single
		// repository of the project, and it has no candidate yet.
		if got := stringList(verdict["missing_repos"]); !containsAll(got, seed.repoIDs["backend"]) {
			t.Fatalf("the single repository must be the required input: %v", verdict)
		}
		if !hasBlocker(review, "MISSING_REPO_CANDIDATE") {
			t.Fatalf("a task without a candidate must be blocked: %v", blockerCodes(review))
		}
		suggestions := h.do(http.MethodGet, "/api/v1/tasks/"+taskID+"/acceptance-input-suggestions", nil, nil)
		if suggestions.status != http.StatusOK {
			t.Fatalf("suggestions: status=%d body=%s", suggestions.status, suggestions.body)
		}
		if got := fmt.Sprint(suggestions.data()["basis"]); got != "single_repo_default" {
			t.Fatalf("basis = %q", got)
		}
		// A candidate must keep its source: a direct delivery candidate without
		// one is refused.
		noSource := h.candidateSet(csrf, taskID, h.taskRevisionOf(csrf, taskID),
			[]map[string]any{h.mustCandidateSetEntry(seed.repoIDs["backend"], oidBackend1, "direct_delivery", nil)},
			"无来源候选")
		if noSource.status != http.StatusUnprocessableEntity {
			t.Fatalf("a candidate must keep its source delivery: status=%d body=%s", noSource.status, noSource.body)
		}
		// The single repository candidate list clears that blocker.
		assignment := h.mustCreateAssignment(csrf, taskID, seed.botID,
			h.bindingIDOf(csrf, seed.projectID, seed.repoIDs["backend"]), nil)
		delivery := h.mustCreateDelivery(csrf, assignment, seed.repoIDs["backend"], oidBackend1, "后端交付 B1")
		h.mustCandidateSet(csrf, taskID, h.taskRevisionOf(csrf, taskID),
			[]map[string]any{h.mustCandidateSetEntry(seed.repoIDs["backend"], oidBackend1, "direct_delivery",
				[]map[string]any{{"delivery_id": delivery, "adoption": "full"}})},
			"单仓候选")
		after := h.reviewOf(csrf, taskID)
		if hasBlocker(after, "MISSING_REPO_CANDIDATE") {
			t.Fatalf("the candidate cleared the missing candidate blocker: %v", blockerCodes(after))
		}
		if !hasBlocker(after, "MISSING_EVIDENCE") {
			t.Fatalf("evidence is still missing: %v", blockerCodes(after))
		}
	})

	h.runSub(t, "a multi repository project is adjusted explicitly and a missing repository is refused", func(t *testing.T, h *harness) {
		seed := h.seedProject(probe, csrf, []string{"backend", "frontend"})
		taskID, items := h.mustTaskItems(csrf, seed.projectID, "多仓调整", []map[string]any{
			{"stable_key": "unset", "text": "没有仓库的代码项", "verification_method": "automated_test", "input_kind": "code"},
			{"stable_key": "joint", "text": "两仓联测通过", "verification_method": "automated_test", "input_kind": "code",
				"required_repos": []string{seed.repoIDs["backend"], seed.repoIDs["frontend"]}},
		})
		review := h.reviewOf(csrf, taskID)
		if !hasBlocker(review, "ITEM_INPUT_INCOMPLETE") {
			t.Fatalf("a code item without a required repository must be reported: %v", blockerCodes(review))
		}
		// The suggestion names the repositories the assignments are bound to, and
		// saving it does not change what was already stored.
		h.mustCreateAssignment(csrf, taskID, seed.botID, h.bindingIDOf(csrf, seed.projectID, seed.repoIDs["backend"]), nil)
		suggestions := h.do(http.MethodGet, "/api/v1/tasks/"+taskID+"/acceptance-input-suggestions", nil, nil)
		if suggestions.status != http.StatusOK {
			t.Fatalf("suggestions: status=%d body=%s", suggestions.status, suggestions.body)
		}
		if got := fmt.Sprint(suggestions.data()["basis"]); got != "assignment_bindings" {
			t.Fatalf("basis = %q", got)
		}
		// A candidate list that covers only one of the two required repositories
		// is refused: a joint verification needs both sides (§7.2).
		delivery := h.mustCreateDelivery(csrf, h.do(http.MethodGet, "/api/v1/tasks/"+taskID, nil, nil).data()["task"].(map[string]any)["assignments"].([]any)[0].(map[string]any)["id"].(string),
			seed.repoIDs["backend"], oidBackend1, "后端交付 B1")
		backendSource := []map[string]any{{"delivery_id": delivery, "adoption": "full"}}
		partial := h.candidateSet(csrf, taskID, h.taskRevisionOf(csrf, taskID),
			[]map[string]any{h.mustCandidateSetEntry(seed.repoIDs["backend"], oidBackend1, "direct_delivery", backendSource)},
			"漏仓候选")
		if partial.status != http.StatusUnprocessableEntity {
			t.Fatalf("a list that misses a required repository must be refused: status=%d body=%s",
				partial.status, partial.body)
		}
		if got := stringList(partial.errorField("missing_repos")); !containsAll(got, seed.repoIDs["frontend"]) {
			t.Fatalf("missing_repos = %v", got)
		}
		_ = items
		if partial.errorCode() != "MISSING_REPO_CANDIDATE" {
			t.Fatalf("error code = %s", partial.errorCode())
		}
		// The user adjusts the saved requirement instead: one repository per item
		// is fixed on the item, and the list then covers both.
		frontendAsg := h.mustCreateAssignment(csrf, taskID, seed.botID,
			h.bindingIDOf(csrf, seed.projectID, seed.repoIDs["frontend"]), nil)
		frontendDelivery := h.mustCreateDelivery(csrf, frontendAsg, seed.repoIDs["frontend"], oidFrontend1, "前端交付 F1")
		h.mustCandidateSet(csrf, taskID, h.taskRevisionOf(csrf, taskID), []map[string]any{
			h.mustCandidateSetEntry(seed.repoIDs["backend"], oidBackend1, "direct_delivery", backendSource),
			h.mustCandidateSetEntry(seed.repoIDs["frontend"], oidFrontend1, "direct_delivery",
				[]map[string]any{{"delivery_id": frontendDelivery, "adoption": "full"}}),
		}, "补齐两仓候选")
		fixed := h.reviewOf(csrf, taskID)
		if hasBlocker(fixed, "MISSING_REPO_CANDIDATE") {
			t.Fatalf("both repositories are covered now: %v", blockerCodes(fixed))
		}
		_ = items
	})

	h.runSub(t, "sources and partial adoption stay reviewable and one repository has one candidate", func(t *testing.T, h *harness) {
		seed := h.seedProject(probe, csrf, []string{"backend"})
		taskID, _ := h.mustTaskItems(csrf, seed.projectID, "来源与部分采纳", []map[string]any{
			{"stable_key": "unit", "text": "后端单测通过", "verification_method": "automated_test", "input_kind": "code",
				"required_repos": []string{seed.repoIDs["backend"]}},
		})
		bindingID := h.bindingIDOf(csrf, seed.projectID, seed.repoIDs["backend"])
		first := h.mustCreateAssignment(csrf, taskID, seed.botID, bindingID, nil)
		second := h.mustCreateAssignment(csrf, taskID, seed.botID, bindingID, nil)
		delivery1 := h.mustCreateDelivery(csrf, first, seed.repoIDs["backend"], oidBackend1, "第一次交付")
		delivery2 := h.mustCreateDelivery(csrf, second, seed.repoIDs["backend"], oidBackend2, "第二次交付")

		// Partial adoption without a reason and a review reference is refused.
		bad := h.candidateSet(csrf, taskID, h.taskRevisionOf(csrf, taskID), []map[string]any{
			h.mustCandidateSetEntry(seed.repoIDs["backend"], oidBackend3, "manual_integration",
				[]map[string]any{{"delivery_id": delivery1, "adoption": "partial"}}),
		}, "部分采纳无理由")
		if bad.status != http.StatusUnprocessableEntity {
			t.Fatalf("partial adoption needs a reason and a review: status=%d body=%s", bad.status, bad.body)
		}
		// A second entry for the same repository is refused: one repository, one
		// final candidate.
		duplicate := h.candidateSet(csrf, taskID, h.taskRevisionOf(csrf, taskID), []map[string]any{
			h.mustCandidateSetEntry(seed.repoIDs["backend"], oidBackend3, "manual_integration", nil),
			h.mustCandidateSetEntry(seed.repoIDs["backend"], oidBackend1, "direct_delivery", nil),
		}, "同仓两个候选")
		if duplicate.status != http.StatusUnprocessableEntity {
			t.Fatalf("one repository must have one candidate: status=%d body=%s", duplicate.status, duplicate.body)
		}
		// A source delivery of another assignment of the same task and repository
		// is accepted together with a partial adoption record.
		ok := h.mustCandidateSet(csrf, taskID, h.taskRevisionOf(csrf, taskID), []map[string]any{
			h.mustCandidateSetEntry(seed.repoIDs["backend"], oidBackend3, "manual_integration",
				[]map[string]any{
					{"delivery_id": delivery1, "adoption": "full"},
					{"delivery_id": delivery2, "adoption": "partial",
						"reason": "只采纳登录相关提交", "review_ref": "人工核对 diff 记录 #42"},
				}),
		}, "人工集成 B3")
		if ok.status != http.StatusCreated {
			t.Fatalf("manual integration candidate: status=%d body=%s", ok.status, ok.body)
		}
		entry := ok.data()["candidate_set"].(map[string]any)["entries"].([]any)[0].(map[string]any)
		sources, _ := entry["sources"].([]any)
		if len(sources) != 2 {
			t.Fatalf("sources = %v", sources)
		}
		partialSource := sources[1].(map[string]any)
		if fmt.Sprint(partialSource["adoption"]) != "partial" ||
			fmt.Sprint(partialSource["review_ref"]) == "" {
			t.Fatalf("a partial adoption must keep its reason and review reference: %v", partialSource)
		}
		// The manual integration is visible in the acceptance view without any
		// invented run: the operator is the actor who registered it.
		review := h.reviewOf(csrf, taskID)
		candidates := review["candidates"].([]any)
		if len(candidates) != 1 {
			t.Fatalf("candidates = %v", candidates)
		}
		cand := candidates[0].(map[string]any)
		if fmt.Sprint(cand["origin"]) != "manual_integration" || fmt.Sprint(cand["commit_oid"]) != oidBackend3 {
			t.Fatalf("candidate = %v", cand)
		}
		if got := len(cand["sources"].([]any)); got != 2 {
			t.Fatalf("candidate sources = %v", cand["sources"])
		}
		// Registering an older delivery marks the candidate built on the previous
		// one as waiting for a human re-confirmation instead of switching version.
		h.mustCreateDelivery(csrf, first, seed.repoIDs["backend"], oidBackend1, "新的后端交付")
		due := h.reviewOf(csrf, taskID)
		if !hasBlocker(due, "CANDIDATE_SOURCE_CHANGED") {
			t.Fatalf("a source change must be reported: %v", blockerCodes(due))
		}
		if fmt.Sprint(due["candidates"].([]any)[0].(map[string]any)["commit_oid"]) != oidBackend3 {
			t.Fatal("a new delivery must never silently switch the candidate version")
		}
	})

	h.runSub(t, "a material only review needs no repository, no commit and no run", func(t *testing.T, h *harness) {
		seed := h.seedProject(probe, csrf, []string{"backend"})
		materialID, _ := h.mustCreateMaterial(csrf, seed.projectID, "设计说明", "normal", "评审对象：登录接口设计")
		taskID, items := h.mustTaskItems(csrf, seed.projectID, "材料评审", []map[string]any{
			{"stable_key": "design", "text": "设计说明评审通过", "verification_method": "manual_review",
				"input_kind": "material", "required_materials": []string{materialID}},
		})
		// The review assignment has no binding: it is confirmed by the material
		// evidence, not by an invented delivery or run.
		h.mustCreateAssignment(csrf, taskID, seed.botID, "", nil)
		review := h.reviewOf(csrf, taskID)
		if hasBlocker(review, "ASSIGNMENT_DELIVERY_NOT_CONFIRMED") {
			t.Fatalf("a material review does not need a delivery: %v", blockerCodes(review))
		}
		if hasBlocker(review, "MISSING_REPO_CANDIDATE") {
			t.Fatalf("a material review needs no candidate: %v", blockerCodes(review))
		}
		if !hasBlocker(review, "MISSING_EVIDENCE") {
			t.Fatalf("the review evidence is still missing: %v", blockerCodes(review))
		}
		// A review without an input kind other than material may not claim repos.
		evidence := h.mustRecordEvidence(csrf, taskID, evidenceBody(
			"manual_review", "human_review", "pass", []string{items["design"]}, nil,
			map[string]any{
				"materials":          []map[string]any{materialInput(materialID)},
				"checked_object_ref": "设计说明 v1",
				"notes":              "设计文档逐节核对",
			}))
		ev := evidence.data()["evidence"].(map[string]any)
		if fmt.Sprint(ev["validity"]) != "current" {
			t.Fatalf("a pinned material review must be current: %s", evidence.body)
		}
		if ev["source_run_id"] != nil {
			t.Fatalf("a human review must not invent a run: %s", evidence.body)
		}
		satisfied := h.reviewOf(csrf, taskID)
		if verdict := itemVerdict(t, satisfied, items["design"]); verdict["satisfied"] != true {
			t.Fatalf("the material review must satisfy the item: %v (%v)",
				verdict, blockerCodes(satisfied))
		}
		// Accepting it freezes the material version in the snapshot.
		if satisfied["acceptable"] != true {
			t.Fatalf("the task must be acceptable now: %v", blockerCodes(satisfied))
		}
		token := h.reviewTokenOf(csrf, taskID)
		resp := h.submitAcceptance(csrf, taskID, h.taskRevisionOf(csrf, taskID), token, "pass", "设计评审通过")
		if resp.status != http.StatusCreated {
			t.Fatalf("acceptance: status=%d body=%s", resp.status, resp.body)
		}
		snapshotID := resp.data()["acceptance"].(map[string]any)["snapshot_id"].(string)
		snap, err := h.snapshotRow(snapshotID)
		if err != nil {
			t.Fatalf("read snapshot: %v", err)
		}
		if !strings.Contains(snap.SnapshotJSON, materialID) {
			t.Fatalf("the snapshot must fix the material version: %s", snap.SnapshotJSON)
		}
		if strings.Contains(snap.SnapshotJSON, `"candidate_set":{`) {
			t.Fatalf("a material review has no candidate set: %s", snap.SnapshotJSON)
		}
	})
}

// ---------------------------------------------------------------------------
// Criterion 2: changing the frontend version only invalidates the reports that
// depended on it.
// ---------------------------------------------------------------------------

func TestFrontendChangeInvalidatesOnlyTheReportsThatDependOnIt(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()
	seed := h.seedProject(probe, csrf, []string{"backend", "frontend"})
	taskID, items := h.mustTaskItems(csrf, seed.projectID, "两仓联测", []map[string]any{
		{"stable_key": "backend-unit", "text": "后端单测通过", "verification_method": "automated_test",
			"input_kind": "code", "required_repos": []string{seed.repoIDs["backend"]}},
		{"stable_key": "frontend-unit", "text": "前端单测通过", "verification_method": "automated_test",
			"input_kind": "code", "required_repos": []string{seed.repoIDs["frontend"]}},
		{"stable_key": "joint", "text": "两仓联测通过", "verification_method": "automated_test",
			"input_kind": "code", "required_repos": []string{seed.repoIDs["backend"], seed.repoIDs["frontend"]}},
	})
	backendBinding := h.bindingIDOf(csrf, seed.projectID, seed.repoIDs["backend"])
	frontendBinding := h.bindingIDOf(csrf, seed.projectID, seed.repoIDs["frontend"])
	backendAsg := h.mustCreateAssignment(csrf, taskID, seed.botID, backendBinding, nil)
	frontendAsg := h.mustCreateAssignment(csrf, taskID, seed.botID, frontendBinding, nil)
	backendDelivery := h.mustCreateDelivery(csrf, backendAsg, seed.repoIDs["backend"], oidBackend1, "后端交付 B1")
	frontendDelivery := h.mustCreateDelivery(csrf, frontendAsg, seed.repoIDs["frontend"], oidFrontend1, "前端交付 F1")
	if resp := h.mustReviewDelivery(csrf, backendDelivery, "pass", "后端交付核对通过"); resp.status != http.StatusCreated {
		t.Fatalf("review backend delivery: status=%d body=%s", resp.status, resp.body)
	}
	if resp := h.mustReviewDelivery(csrf, frontendDelivery, "pass", "前端交付核对通过"); resp.status != http.StatusCreated {
		t.Fatalf("review frontend delivery: status=%d body=%s", resp.status, resp.body)
	}

	set := h.mustCandidateSet(csrf, taskID, h.taskRevisionOf(csrf, taskID), []map[string]any{
		h.mustCandidateSetEntry(seed.repoIDs["backend"], oidBackend1, "direct_delivery",
			[]map[string]any{{"delivery_id": backendDelivery, "adoption": "full"}}),
		h.mustCandidateSetEntry(seed.repoIDs["frontend"], oidFrontend1, "direct_delivery",
			[]map[string]any{{"delivery_id": frontendDelivery, "adoption": "full"}}),
	}, "F1+B1 候选")
	backendCandidate := candidateIDOf(t, set, seed.repoIDs["backend"])
	frontendCandidate := candidateIDOf(t, set, seed.repoIDs["frontend"])
	h.mustCandidateAvailable(csrf, backendCandidate, seed.nodeID, oidBackend1)
	h.mustCandidateAvailable(csrf, frontendCandidate, seed.nodeID, oidFrontend1)

	backendEvidence := h.mustRecordEvidence(csrf, taskID, evidenceBody(
		"automated_test", "automation_run", "pass", []string{items["backend-unit"]},
		[]map[string]any{repoInput(seed.repoIDs["backend"], backendCandidate, oidBackend1, seed.nodeID)}, nil))
	frontendEvidence := h.mustRecordEvidence(csrf, taskID, evidenceBody(
		"automated_test", "automation_run", "pass", []string{items["frontend-unit"]},
		[]map[string]any{repoInput(seed.repoIDs["frontend"], frontendCandidate, oidFrontend1, seed.nodeID)}, nil))
	jointEvidence := h.mustRecordEvidence(csrf, taskID, evidenceBody(
		"automated_test", "automation_run", "pass", []string{items["joint"]},
		[]map[string]any{
			repoInput(seed.repoIDs["backend"], backendCandidate, oidBackend1, seed.nodeID),
			repoInput(seed.repoIDs["frontend"], frontendCandidate, oidFrontend1, seed.nodeID),
		}, nil))
	backendEvidenceID := backendEvidence.data()["evidence"].(map[string]any)["id"].(string)
	frontendEvidenceID := frontendEvidence.data()["evidence"].(map[string]any)["id"].(string)
	jointEvidenceID := jointEvidence.data()["evidence"].(map[string]any)["id"].(string)

	// okToken is the review token of the page a human is looking at while the
	// frontend is still F1: it stays useful as an old page after the change.
	var okToken string
	h.runSub(t, "the joint verification of B1+F1 satisfies all three items", func(t *testing.T, h *harness) {
		review := h.reviewOf(csrf, taskID)
		if review["acceptable"] != true {
			t.Fatalf("candidates and evidence are in place: %v", blockerCodes(review))
		}
		okToken = fmt.Sprint(review["review_token"])
	})

	// The frontend is reworked to F2. Registering the new frontend delivery does
	// not switch the candidate on its own, and the review of the old frontend
	// candidate waits for a human.
	newFrontendDelivery := h.mustCreateDelivery(csrf, frontendAsg, seed.repoIDs["frontend"], oidFrontend2, "前端交付 F2")
	if resp := h.mustReviewDelivery(csrf, newFrontendDelivery, "pass", "前端返工交付核对通过"); resp.status != http.StatusCreated {
		t.Fatalf("review new frontend delivery: status=%d body=%s", resp.status, resp.body)
	}
	due := h.reviewOf(csrf, taskID)
	if !hasBlocker(due, "CANDIDATE_SOURCE_CHANGED") {
		t.Fatalf("the F1 candidate must wait for a re-confirmation: %v", blockerCodes(due))
	}

	newSet := h.mustCandidateSet(csrf, taskID, h.taskRevisionOf(csrf, taskID), []map[string]any{
		h.mustCandidateSetEntry(seed.repoIDs["backend"], oidBackend1, "direct_delivery",
			[]map[string]any{{"delivery_id": backendDelivery, "adoption": "full"}}),
		h.mustCandidateSetEntry(seed.repoIDs["frontend"], oidFrontend2, "direct_delivery",
			[]map[string]any{{"delivery_id": newFrontendDelivery, "adoption": "full"}}),
	}, "F2+B1 候选")
	if got := stringList(newSet.data()["candidate_set"].(map[string]any)["invalidated_evidence_ids"]); len(got) != 2 {
		t.Fatalf("exactly two reports depend on the frontend: %v", got)
	}
	newFrontendCandidate := candidateIDOf(t, newSet, seed.repoIDs["frontend"])
	if newFrontendCandidate == frontendCandidate {
		t.Fatal("a changed version must be a new candidate revision")
	}

	h.runSub(t, "only the reports that pinned the frontend become stale", func(t *testing.T, h *harness) {
		backendValidity, err := h.rawEvidence(taskID, backendEvidenceID)
		if err != nil {
			t.Fatalf("read backend evidence: %v", err)
		}
		if backendValidity != "current" {
			t.Fatalf("the backend unit test does not depend on the frontend: %s", backendValidity)
		}
		for _, id := range []string{frontendEvidenceID, jointEvidenceID} {
			validity, err := h.rawEvidence(taskID, id)
			if err != nil {
				t.Fatalf("read evidence %s: %v", id, err)
			}
			if validity != "stale" {
				t.Fatalf("evidence %s must be stale after the frontend change, got %s", id, validity)
			}
		}
		review := h.reviewOf(csrf, taskID)
		backend := itemVerdict(t, review, items["backend-unit"])
		if backend["satisfied"] != true {
			t.Fatalf("the backend unit test still counts: %v", backend)
		}
		for _, key := range []string{"frontend-unit", "joint"} {
			verdict := itemVerdict(t, review, items[key])
			if verdict["satisfied"] == true {
				t.Fatalf("item %s must not be satisfied by a stale report: %v", key, verdict)
			}
		}
		if !hasBlocker(review, "EVIDENCE_STALE") {
			t.Fatalf("stale evidence must block: %v", blockerCodes(review))
		}
		details := blockerDetails(t, review, "EVIDENCE_STALE", items["joint"])
		if got := stringList(details["evidence_ids"]); !containsAll(got, jointEvidenceID) {
			t.Fatalf("evidence_ids = %v", got)
		}
		// A page read before the change, and one read after it, are both refused
		// at the door: staleness is a blocker, not a page state.
		stalePage := h.submitAcceptance(csrf, taskID, h.taskRevisionOf(csrf, taskID),
			h.reviewTokenOf(csrf, taskID), "pass", "带着过期证据通过")
		if stalePage.status != http.StatusUnprocessableEntity {
			t.Fatalf("stale evidence must refuse acceptance: status=%d body=%s",
				stalePage.status, stalePage.body)
		}
		if stalePage.errorCode() != "EVIDENCE_STALE" {
			t.Fatalf("error code = %s", stalePage.errorCode())
		}
		oldPage := h.submitAcceptance(csrf, taskID, h.taskRevisionOf(csrf, taskID),
			okToken, "pass", "旧页面带着过期证据通过")
		if oldPage.status != http.StatusConflict || oldPage.errorCode() != "REVIEW_STALE" {
			t.Fatalf("an old page must be refused as stale: status=%d body=%s",
				oldPage.status, oldPage.body)
		}
		if !containsAll(responseBlockerCodes(oldPage), "EVIDENCE_STALE") {
			t.Fatalf("the refusal must name the stale evidence: %s", oldPage.body)
		}
		// The old report keeps its original content: only validity moved.
		stale, err := h.rawEvidence(taskID, jointEvidenceID)
		if err != nil || stale != "stale" {
			t.Fatalf("joint evidence = %q err=%v", stale, err)
		}
		if changed := h.do(http.MethodGet, "/api/v1/tasks/"+taskID+"/acceptance-review", nil, nil); changed.status != http.StatusOK {
			t.Fatalf("acceptance review: %d", changed.status)
		}
	})

	h.runSub(t, "a fresh joint report for F2+B1 is a new record, never an edit of the old one", func(t *testing.T, h *harness) {
		h.mustCandidateAvailable(csrf, newFrontendCandidate, seed.nodeID, oidFrontend2)
		newFrontendEvidence := h.mustRecordEvidence(csrf, taskID, evidenceBody(
			"automated_test", "automation_run", "pass", []string{items["frontend-unit"]},
			[]map[string]any{repoInput(seed.repoIDs["frontend"], newFrontendCandidate, oidFrontend2, seed.nodeID)},
			map[string]any{"supersedes_id": frontendEvidenceID}))
		newJoint := h.mustRecordEvidence(csrf, taskID, evidenceBody(
			"automated_test", "automation_run", "pass", []string{items["joint"]},
			[]map[string]any{
				repoInput(seed.repoIDs["backend"], backendCandidate, oidBackend1, seed.nodeID),
				repoInput(seed.repoIDs["frontend"], newFrontendCandidate, oidFrontend2, seed.nodeID),
			}, map[string]any{"supersedes_id": jointEvidenceID}))
		if fmt.Sprint(newFrontendEvidence.data()["evidence"].(map[string]any)["validity"]) != "current" {
			t.Fatalf("the new frontend report must be current: %s", newFrontendEvidence.body)
		}
		if fmt.Sprint(newJoint.data()["evidence"].(map[string]any)["validity"]) != "current" {
			t.Fatalf("the new joint report must be current: %s", newJoint.body)
		}
		review := h.reviewOf(csrf, taskID)
		if review["acceptable"] != true {
			t.Fatalf("F2+B1 is fully verified: %v", blockerCodes(review))
		}
		// The stale report is still readable and still stale.
		validity, err := h.rawEvidence(taskID, jointEvidenceID)
		if err != nil || validity != "stale" {
			t.Fatalf("the old joint report must stay stale: %q err=%v", validity, err)
		}
	})

	h.runSub(t, "a report cannot claim a version other than the candidate it names", func(t *testing.T, h *harness) {
		wrong := h.recordEvidence(csrf, taskID, evidenceBody(
			"automated_test", "automation_run", "pass", []string{items["backend-unit"]},
			[]map[string]any{repoInput(seed.repoIDs["backend"], backendCandidate, oidFrontend2, seed.nodeID)}, nil))
		if wrong.status != http.StatusUnprocessableEntity {
			t.Fatalf("a report with another version must be refused: status=%d body=%s", wrong.status, wrong.body)
		}
		// Re-running the old report against the new frontend version is refused
		// as well: an old input stays the input it was written against.
		rewritten := h.recordEvidence(csrf, taskID, evidenceBody(
			"automated_test", "automation_run", "pass", []string{items["joint"]},
			[]map[string]any{
				repoInput(seed.repoIDs["backend"], backendCandidate, oidBackend1, seed.nodeID),
				repoInput(seed.repoIDs["frontend"], frontendCandidate, oidFrontend2, seed.nodeID),
			}, nil))
		if rewritten.status != http.StatusUnprocessableEntity {
			t.Fatalf("rewriting the old report to F2 must be refused: status=%d body=%s",
				rewritten.status, rewritten.body)
		}
	})
}

// ---------------------------------------------------------------------------
// Criterion 2 (continued): contradictory reports block the task, the human
// resolution is traceable, and a manual record never replaces an automated
// requirement.
// ---------------------------------------------------------------------------

func TestContradictoryReportsBlockUntilAHumanReview(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()
	seed := h.seedProject(probe, csrf, []string{"backend"})
	taskID, items := h.mustTaskItems(csrf, seed.projectID, "冲突与复核", []map[string]any{
		{"stable_key": "unit", "text": "后端单测通过", "verification_method": "automated_test",
			"input_kind": "code", "required_repos": []string{seed.repoIDs["backend"]}},
	})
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

	h.runSub(t, "two contradictory results for the same inputs block acceptance", func(t *testing.T, h *harness) {
		review := h.reviewOf(csrf, taskID)
		if review["acceptable"] != false {
			t.Fatal("a contradiction must keep the task from being accepted")
		}
		if !hasBlocker(review, "EVIDENCE_CONFLICT") {
			t.Fatalf("blockers = %v", blockerCodes(review))
		}
		details := blockerDetails(t, review, "EVIDENCE_CONFLICT", items["unit"])
		members := stringList(details["members"])
		if !containsAll(members, passID, failID) {
			t.Fatalf("both reports must stay members: %v", members)
		}
		// Both reports are still readable: nothing was deleted and the newest
		// result did not simply win.
		for _, id := range []string{passID, failID} {
			validity, err := h.rawEvidence(taskID, id)
			if err != nil || validity != "current" {
				t.Fatalf("report %s = %q err=%v", id, validity, err)
			}
		}
		// Submitting the current token still fails: a conflict is not a page
		// state, it is a blocker.
		token := h.reviewTokenOf(csrf, taskID)
		resp := h.submitAcceptance(csrf, taskID, h.taskRevisionOf(csrf, taskID), token, "pass", "试图通过")
		if resp.status != http.StatusUnprocessableEntity {
			t.Fatalf("a conflict must refuse acceptance: status=%d body=%s", resp.status, resp.body)
		}
		if resp.errorCode() != "EVIDENCE_CONFLICT" {
			t.Fatalf("error code = %s", resp.errorCode())
		}
	})

	h.runSub(t, "a human resolution keeps the reviewer, the time, the reason and a replacement report", func(t *testing.T, h *harness) {
		retest := h.mustRecordEvidence(csrf, taskID, evidenceBody(
			"automated_test", "automation_run", "pass", []string{items["unit"]}, repos,
			map[string]any{"supersedes_id": failID}))
		replacementID := retest.data()["evidence"].(map[string]any)["id"].(string)

		// Without the current task revision the review is refused.
		noRevision := h.do(http.MethodPost,
			"/api/v1/tasks/"+taskID+"/evidence-conflicts/"+conflictID+"/reviews",
			map[string]any{"decision": "superseded_by_retest", "reason": "复测通过",
				"replacement_evidence_id": replacementID},
			h.writeHeaders(csrf, "conflict-"+uuidKey()))
		if noRevision.status != http.StatusPreconditionRequired {
			t.Fatalf("a conflict review must name the revision: status=%d body=%s",
				noRevision.status, noRevision.body)
		}
		// A supersedes link alone resolves nothing: the conflict is still open.
		stillOpen := h.reviewOf(csrf, taskID)
		if !hasBlocker(stillOpen, "EVIDENCE_CONFLICT") {
			t.Fatalf("a replacement link must not resolve the conflict by itself: %v", blockerCodes(stillOpen))
		}
		// Replacing with one of the conflicting members is refused.
		badReplacement := h.submitConflictReview(csrf, taskID, conflictID, h.taskRevisionOf(csrf, taskID),
			"superseded_by_retest", "用冲突里的旧报告", passID)
		if badReplacement.status != http.StatusUnprocessableEntity {
			t.Fatalf("a conflict member cannot be its own replacement: status=%d body=%s",
				badReplacement.status, badReplacement.body)
		}
		resolved := h.submitConflictReview(csrf, taskID, conflictID, h.taskRevisionOf(csrf, taskID),
			"superseded_by_retest", "环境问题，已复测通过", replacementID)
		if resolved.status != http.StatusCreated {
			t.Fatalf("resolve conflict: status=%d body=%s", resolved.status, resolved.body)
		}
		conflict := resolved.data()["conflict"].(map[string]any)
		if fmt.Sprint(conflict["state"]) != "resolved" {
			t.Fatalf("conflict = %v", conflict)
		}
		review := conflict["review"].(map[string]any)
		if fmt.Sprint(review["reviewer_id"]) == "" || fmt.Sprint(review["reviewed_at"]) == "" {
			t.Fatalf("the review must keep who and when: %v", review)
		}
		if fmt.Sprint(review["replacement_evidence_id"]) != replacementID {
			t.Fatalf("the review must name the replacement: %v", review)
		}
		// A second review of an already resolved conflict is refused.
		again := h.submitConflictReview(csrf, taskID, conflictID, h.taskRevisionOf(csrf, taskID),
			"environment_issue", "再复核一次", "")
		if again.status != http.StatusConflict {
			t.Fatalf("an already resolved conflict must be refused: status=%d body=%s", again.status, again.body)
		}
		after := h.reviewOf(csrf, taskID)
		if hasBlocker(after, "EVIDENCE_CONFLICT") {
			t.Fatalf("the resolved conflict no longer blocks: %v", blockerCodes(after))
		}
		if verdict := itemVerdict(t, after, items["unit"]); verdict["satisfied"] != true {
			t.Fatalf("the item is satisfied by the current passing report: %v", verdict)
		}
		if after["acceptable"] != true {
			t.Fatalf("blockers after resolution: %v", blockerCodes(after))
		}
	})
}

func (h *harness) submitConflictReview(csrf, taskID, conflictID string, ifMatch int, decision, reason, replacementID string) response {
	h.t.Helper()
	body := map[string]any{"decision": decision, "reason": reason}
	if replacementID != "" {
		body["replacement_evidence_id"] = replacementID
	}
	headers := h.writeHeaders(csrf, "conflict-"+uuidKey())
	if ifMatch > 0 {
		headers["If-Match"] = fmt.Sprintf("\"%d\"", ifMatch)
	}
	return h.do(http.MethodPost, "/api/v1/tasks/"+taskID+"/evidence-conflicts/"+conflictID+"/reviews",
		body, headers)
}

// TestManualRecordCannotReplaceAnAutomatedRequirement is the second half of the
// rule: a pure human record may satisfy a manual item on its own, but it never
// stands in for an automated requirement (§7.3).
func TestManualRecordCannotReplaceAnAutomatedRequirement(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()
	seed := h.seedProject(probe, csrf, []string{"backend"})
	taskID, items := h.mustTaskItems(csrf, seed.projectID, "人工与自动化", []map[string]any{
		{"stable_key": "unit", "text": "后端单测（自动化）通过", "verification_method": "automated_test",
			"input_kind": "code", "required_repos": []string{seed.repoIDs["backend"]}},
		{"stable_key": "check", "text": "人工检查接口可用", "verification_method": "manual_test",
			"input_kind": "code", "required_repos": []string{seed.repoIDs["backend"]}},
	})
	bindingID := h.bindingIDOf(csrf, seed.projectID, seed.repoIDs["backend"])
	assignment := h.mustCreateAssignment(csrf, taskID, seed.botID, bindingID, nil)
	delivery := h.mustCreateDelivery(csrf, assignment, seed.repoIDs["backend"], oidBackend1, "后端交付 B1")
	if resp := h.mustReviewDelivery(csrf, delivery, "pass", "交付核对通过"); resp.status != http.StatusCreated {
		t.Fatalf("review delivery: %d", resp.status)
	}
	set := h.mustCandidateSet(csrf, taskID, h.taskRevisionOf(csrf, taskID), []map[string]any{
		h.mustCandidateSetEntry(seed.repoIDs["backend"], oidBackend1, "direct_delivery",
			[]map[string]any{{"delivery_id": delivery, "adoption": "full"}}),
	}, "B1 候选")
	candidate := candidateIDOf(t, set, seed.repoIDs["backend"])
	h.mustCandidateAvailable(csrf, candidate, seed.nodeID, oidBackend1)
	repos := []map[string]any{repoInput(seed.repoIDs["backend"], candidate, oidBackend1, seed.nodeID)}

	// A manual record with a node proof and fixed inputs is current and satisfies
	// the manual item on its own: no run and no session is invented (§7.3).
	manual := h.mustRecordEvidence(csrf, taskID, evidenceBody(
		"manual_test", "human_execution", "pass", []string{items["unit"], items["check"]}, repos,
		map[string]any{"notes": "人工点了一遍"}))

	review := h.reviewOf(csrf, taskID)
	if !hasBlocker(review, "AUTOMATED_REQUIRED") {
		t.Fatalf("a manual record must not satisfy an automated requirement: %v", blockerCodes(review))
	}
	details := blockerDetails(t, review, "AUTOMATED_REQUIRED", items["unit"])
	if fmt.Sprint(details["required_method"]) != "automated_test" {
		t.Fatalf("details = %v", details)
	}
	if manualVerdict := itemVerdict(t, review, items["check"]); manualVerdict["satisfied"] != true {
		t.Fatalf("the manual item is satisfied by the manual record: %v", manualVerdict)
	}
	if autoVerdict := itemVerdict(t, review, items["unit"]); autoVerdict["satisfied"] == true {
		t.Fatalf("the automated item must stay unsatisfied: %v", autoVerdict)
	}
	if review["acceptable"] != false {
		t.Fatal("the task cannot be accepted")
	}
	// The same evidence recorded as an automated run with a report does satisfy
	// the automated item.
	evidenceID := manual.data()["evidence"].(map[string]any)["id"].(string)
	if evidenceID == "" {
		t.Fatal("no evidence id")
	}
	h.mustRecordEvidence(csrf, taskID, evidenceBody(
		"automated_test", "automation_run", "pass", []string{items["unit"], items["check"]}, repos,
		map[string]any{"supersedes_id": evidenceID}))
	after := h.reviewOf(csrf, taskID)
	if after["acceptable"] != true {
		t.Fatalf("an automated report satisfies both items: %v", blockerCodes(after))
	}
	// A record that claims an automated run without any report is not usable.
	noReport := h.mustRecordEvidence(csrf, taskID, evidenceBody(
		"automated_test", "automation_run", "pass", []string{items["unit"]}, repos,
		map[string]any{"report": ""}))
	if fmt.Sprint(noReport.data()["evidence"].(map[string]any)["validity"]) != "unverified" {
		t.Fatalf("an automated record without a report must be unverified: %s", noReport.body)
	}
}

// ---------------------------------------------------------------------------
// Criterion 3: an old page fails, a pass freezes an immutable snapshot, and an
// explicit reopen keeps the history.
// ---------------------------------------------------------------------------

func TestOldPageFailsAndSnapshotIsImmutableAcrossAReopen(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()
	seed := h.seedProject(probe, csrf, []string{"backend"})
	taskID, items := h.mustTaskItems(csrf, seed.projectID, "验收与重开", []map[string]any{
		{"stable_key": "unit", "text": "后端单测通过", "verification_method": "automated_test",
			"input_kind": "code", "required_repos": []string{seed.repoIDs["backend"]}},
	})
	bindingID := h.bindingIDOf(csrf, seed.projectID, seed.repoIDs["backend"])
	assignment := h.mustCreateAssignment(csrf, taskID, seed.botID, bindingID, nil)
	delivery := h.mustCreateDelivery(csrf, assignment, seed.repoIDs["backend"], oidBackend1, "后端交付 B1")

	// An unreviewed delivery blocks acceptance: an exit code is not a review.
	unreviewed := h.reviewOf(csrf, taskID)
	if !hasBlocker(unreviewed, "ASSIGNMENT_DELIVERY_NOT_CONFIRMED") {
		t.Fatalf("an unreviewed delivery must block: %v", blockerCodes(unreviewed))
	}
	if resp := h.mustReviewDelivery(csrf, delivery, "pass", "交付核对通过"); resp.status != http.StatusCreated {
		t.Fatalf("review delivery: status=%d body=%s", resp.status, resp.body)
	}
	set := h.mustCandidateSet(csrf, taskID, h.taskRevisionOf(csrf, taskID), []map[string]any{
		h.mustCandidateSetEntry(seed.repoIDs["backend"], oidBackend1, "direct_delivery",
			[]map[string]any{{"delivery_id": delivery, "adoption": "full"}}),
	}, "B1 候选")
	candidate := candidateIDOf(t, set, seed.repoIDs["backend"])
	h.mustCandidateAvailable(csrf, candidate, seed.nodeID, oidBackend1)
	h.mustRecordEvidence(csrf, taskID, evidenceBody(
		"automated_test", "automation_run", "pass", []string{items["unit"]},
		[]map[string]any{repoInput(seed.repoIDs["backend"], candidate, oidBackend1, seed.nodeID)}, nil))

	view := h.acceptanceView(csrf, taskID)
	token := fmt.Sprint(view["review_token"])
	revision := h.taskRevisionOf(csrf, taskID)

	// A submission without a token is refused: the page must have been read.
	if resp := h.submitAcceptance(csrf, taskID, revision, "", "pass", "无 token"); resp.status != http.StatusPreconditionRequired {
		t.Fatalf("a submission without a token must be refused: status=%d body=%s", resp.status, resp.body)
	}
	// A submission without If-Match is refused as well.
	if resp := h.submitAcceptance(csrf, taskID, 0, token, "pass", "无 If-Match"); resp.status != http.StatusPreconditionRequired {
		t.Fatalf("a submission without If-Match must be refused: status=%d body=%s", resp.status, resp.body)
	}

	// A required item is added: the old page is now looking at another scope.
	update := h.do(http.MethodPatch, "/api/v1/tasks/"+taskID, map[string]any{
		"reason": "新增必需项",
		"acceptance_items": []map[string]any{
			{"stable_key": "unit", "text": "后端单测通过", "verification_method": "automated_test",
				"input_kind": "code", "required_repos": []string{seed.repoIDs["backend"]}},
			{"stable_key": "extra", "text": "补充回归通过", "verification_method": "automated_test",
				"input_kind": "code", "required_repos": []string{seed.repoIDs["backend"]}},
		},
	}, h.patchHeaders(csrf, "scope-"+uuidKey(), fmt.Sprintf("%d", revision)))
	if update.status != http.StatusOK {
		t.Fatalf("revise the acceptance scope: status=%d body=%s", update.status, update.body)
	}

	h.runSub(t, "an old page is refused with its revision and its token", func(t *testing.T, h *harness) {
		stale := h.submitAcceptance(csrf, taskID, revision, token, "pass", "旧页面提交")
		if stale.status != http.StatusPreconditionFailed {
			t.Fatalf("an old revision must be refused: status=%d body=%s", stale.status, stale.body)
		}
		if stale.errorCode() != "REVISION_MISMATCH" {
			t.Fatalf("error code = %s", stale.errorCode())
		}
		// With the current revision but the old token the scope change is still
		// detected, and the response names what moved.
		current := h.taskRevisionOf(csrf, taskID)
		oldToken := h.submitAcceptance(csrf, taskID, current, token, "pass", "旧 token 提交")
		if oldToken.status != http.StatusConflict {
			t.Fatalf("an old review token must be refused: status=%d body=%s", oldToken.status, oldToken.body)
		}
		if oldToken.errorCode() != "REVIEW_STALE" {
			t.Fatalf("error code = %s", oldToken.errorCode())
		}
		changed := stringList(oldToken.errorField("changed_sections"))
		if !containsAll(changed, "scope") {
			t.Fatalf("changed_sections = %v", changed)
		}
	})

	h.runSub(t, "an inconsistent page token fails even when every field looks right", func(t *testing.T, h *harness) {
		current := h.taskRevisionOf(csrf, taskID)
		forged := h.submitAcceptance(csrf, taskID, current, "v1:000000000000.000000000000.000000000000.000000000000.000000000000", "pass", "伪造 token")
		if forged.status != http.StatusConflict {
			t.Fatalf("a wrong token must be refused: status=%d body=%s", forged.status, forged.body)
		}
		// The client's own readiness claim is not an input at all: an unknown
		// field is refused, and the decision plus the token are the only way in.
		ready := h.do(http.MethodPost, "/api/v1/tasks/"+taskID+"/acceptance",
			map[string]any{"decision": "pass", "reason": "前端说已就绪", "ready": true,
				"review_token": h.reviewTokenOf(csrf, taskID)},
			h.patchHeaders(csrf, "ready-"+uuidKey(), fmt.Sprintf("%d", h.taskRevisionOf(csrf, taskID))))
		if ready.status == http.StatusCreated {
			t.Fatalf("a client ready flag must never be enough: %s", ready.body)
		}
		if ready.status != http.StatusUnprocessableEntity && ready.status != http.StatusConflict {
			t.Fatalf("status=%d body=%s", ready.status, ready.body)
		}
	})

	// Verify the new required item so the task can be accepted.
	h.runSub(t, "a pass freezes an immutable snapshot of the agreed facts", func(t *testing.T, h *harness) {
		extraItem := h.do(http.MethodGet, "/api/v1/tasks/"+taskID, nil, nil)
		extraID := itemIDsOf(h.t, extraItem)["extra"]
		h.mustRecordEvidence(csrf, taskID, evidenceBody(
			"automated_test", "automation_run", "pass", []string{extraID},
			[]map[string]any{repoInput(seed.repoIDs["backend"], candidate, oidBackend1, seed.nodeID)}, nil))
		review := h.reviewOf(csrf, taskID)
		if review["acceptable"] != true {
			t.Fatalf("both items are verified: %v", blockerCodes(review))
		}
		current := h.taskRevisionOf(csrf, taskID)
		resp := h.submitAcceptance(csrf, taskID, current, h.reviewTokenOf(csrf, taskID), "pass", "人工验收通过")
		if resp.status != http.StatusCreated {
			t.Fatalf("acceptance: status=%d body=%s", resp.status, resp.body)
		}
		acceptanceData := resp.data()["acceptance"].(map[string]any)
		snapshotID := fmt.Sprint(acceptanceData["snapshot_id"])
		snap, err := h.snapshotRow(snapshotID)
		if err != nil {
			t.Fatalf("read snapshot: %v", err)
		}
		for _, want := range []string{
			oidBackend1, candidate, items["unit"], seed.repoIDs["backend"],
			"人工验收通过", seed.projectID,
		} {
			if !strings.Contains(snap.SnapshotJSON, want) {
				t.Fatalf("the snapshot must freeze %q: %s", want, snap.SnapshotJSON)
			}
		}
		// The same revision cannot produce a second snapshot.
		again := h.submitAcceptance(csrf, taskID, current, h.reviewTokenOf(csrf, taskID), "pass", "重复通过")
		if again.status == http.StatusCreated {
			t.Fatalf("a second snapshot for the same revision must not be created: %s", again.body)
		}
		// Storage refuses to rewrite or delete the snapshot.
		if err := h.writeRaw(`UPDATE acceptance_snapshots SET snapshot_json = '{}' WHERE id = ?`, snapshotID); err == nil {
			t.Fatal("an acceptance snapshot must not be updatable")
		}
		if err := h.writeRaw(`DELETE FROM acceptance_snapshots WHERE id = ?`, snapshotID); err == nil {
			t.Fatal("an acceptance snapshot must not be deletable")
		}
		// An accepted task refuses scope changes: the only way is a reopen.
		blocked := h.do(http.MethodPatch, "/api/v1/tasks/"+taskID, map[string]any{
			"reason": "已验收后调整",
			"acceptance_items": []map[string]any{
				{"stable_key": "unit", "text": "后端单测通过", "verification_method": "automated_test",
					"input_kind": "code", "required_repos": []string{seed.repoIDs["backend"]}},
			},
		}, h.patchHeaders(csrf, "scope2-"+uuidKey(), fmt.Sprintf("%d", h.taskRevisionOf(csrf, taskID))))
		if blocked.status != http.StatusConflict || blocked.errorCode() != "REQUIRE_REOPEN" {
			t.Fatalf("an accepted task must require a reopen: status=%d body=%s", blocked.status, blocked.body)
		}
		// A new candidate is refused for the same reason.
		candidateBlocked := h.candidateSet(csrf, taskID, h.taskRevisionOf(csrf, taskID), []map[string]any{
			h.mustCandidateSetEntry(seed.repoIDs["backend"], oidBackend2, "direct_delivery", nil),
		}, "已验收后换候选")
		if candidateBlocked.status != http.StatusConflict || candidateBlocked.errorCode() != "REQUIRE_REOPEN" {
			t.Fatalf("a new candidate must require a reopen: status=%d body=%s",
				candidateBlocked.status, candidateBlocked.body)
		}
	})

	h.runSub(t, "an explicit reopen keeps every old snapshot and the decision chain", func(t *testing.T, h *harness) {
		view := h.acceptanceView(csrf, taskID)
		if got := view["task_state"]; fmt.Sprint(got) != "accepted" {
			t.Fatalf("task state = %v", got)
		}
		// A reopen needs a reason.
		noReason := h.do(http.MethodPost, "/api/v1/tasks/"+taskID+"/reopen",
			map[string]any{"reason": ""},
			h.patchHeaders(csrf, "reopen-"+uuidKey(), fmt.Sprintf("%d", h.taskRevisionOf(csrf, taskID))))
		if noReason.status != http.StatusUnprocessableEntity {
			t.Fatalf("a reopen must state a reason: status=%d body=%s", noReason.status, noReason.body)
		}
		reopened := h.do(http.MethodPost, "/api/v1/tasks/"+taskID+"/reopen",
			map[string]any{"reason": "前端范围调整，需要重新验收"},
			h.patchHeaders(csrf, "reopen-"+uuidKey(), fmt.Sprintf("%d", h.taskRevisionOf(csrf, taskID))))
		if reopened.status != http.StatusOK {
			t.Fatalf("reopen: status=%d body=%s", reopened.status, reopened.body)
		}
		preserved := stringList(reopened.data()["preserved_snapshot_ids"])
		if len(preserved) != 1 {
			t.Fatalf("the old snapshot must be preserved: %v", preserved)
		}
		// The scope can be revised again and the old snapshot is untouched.
		before, err := h.snapshotRow(preserved[0])
		if err != nil {
			t.Fatalf("read snapshot: %v", err)
		}
		revise := h.do(http.MethodPatch, "/api/v1/tasks/"+taskID, map[string]any{
			"reason": "重开后调整范围",
			"acceptance_items": []map[string]any{
				{"stable_key": "unit", "text": "后端单测通过", "verification_method": "automated_test",
					"input_kind": "code", "required_repos": []string{seed.repoIDs["backend"]}},
			},
		}, h.patchHeaders(csrf, "scope3-"+uuidKey(), fmt.Sprintf("%d", h.taskRevisionOf(csrf, taskID))))
		if revise.status != http.StatusOK {
			t.Fatalf("revise after reopen: status=%d body=%s", revise.status, revise.body)
		}
		after, err := h.snapshotRow(preserved[0])
		if err != nil {
			t.Fatalf("read snapshot: %v", err)
		}
		if before.SnapshotJSON != after.SnapshotJSON || before.Digest != after.Digest {
			t.Fatal("a later scope change must not rewrite an accepted snapshot")
		}
		// The decision chain still shows the acceptance and the reopen.
		chain := h.acceptanceView(csrf, taskID)["decisions"].([]any)
		actions := make([]string, 0, len(chain))
		for _, raw := range chain {
			actions = append(actions, fmt.Sprint(raw.(map[string]any)["action"]))
		}
		if !containsAll(actions, "accepted", "reopened") {
			t.Fatalf("decision chain = %v", actions)
		}
	})
}

// ---------------------------------------------------------------------------
// Concurrency: two windows and a candidate change racing one acceptance.
// ---------------------------------------------------------------------------

func TestConcurrentAcceptanceAndCandidateChange(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()

	h.runSub(t, "two submissions of the same page produce exactly one snapshot", func(t *testing.T, h *harness) {
		seed := h.seedProject(probe, csrf, []string{"backend"})
		taskID, items := h.mustTaskItems(csrf, seed.projectID, "并发验收", []map[string]any{
			{"stable_key": "unit", "text": "后端单测通过", "verification_method": "automated_test",
				"input_kind": "code", "required_repos": []string{seed.repoIDs["backend"]}},
		})
		bindingID := h.bindingIDOf(csrf, seed.projectID, seed.repoIDs["backend"])
		assignment := h.mustCreateAssignment(csrf, taskID, seed.botID, bindingID, nil)
		delivery := h.mustCreateDelivery(csrf, assignment, seed.repoIDs["backend"], oidBackend1, "后端交付 B1")
		if resp := h.mustReviewDelivery(csrf, delivery, "pass", "交付核对通过"); resp.status != http.StatusCreated {
			t.Fatalf("review delivery: %d", resp.status)
		}
		set := h.mustCandidateSet(csrf, taskID, h.taskRevisionOf(csrf, taskID), []map[string]any{
			h.mustCandidateSetEntry(seed.repoIDs["backend"], oidBackend1, "direct_delivery",
				[]map[string]any{{"delivery_id": delivery, "adoption": "full"}}),
		}, "B1 候选")
		candidate := candidateIDOf(t, set, seed.repoIDs["backend"])
		h.mustCandidateAvailable(csrf, candidate, seed.nodeID, oidBackend1)
		h.mustRecordEvidence(csrf, taskID, evidenceBody(
			"automated_test", "automation_run", "pass", []string{items["unit"]},
			[]map[string]any{repoInput(seed.repoIDs["backend"], candidate, oidBackend1, seed.nodeID)}, nil))

		token := h.reviewTokenOf(csrf, taskID)
		revision := h.taskRevisionOf(csrf, taskID)

		results := make([]response, 2)
		var wg sync.WaitGroup
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func(slot int) {
				defer wg.Done()
				// Two windows submit the very same page: same revision, same token.
				results[slot] = h.submitAcceptance(csrf, taskID, revision, token, "pass", "两个窗口")
			}(i)
		}
		wg.Wait()
		created := 0
		for _, resp := range results {
			if resp.status == http.StatusCreated {
				created++
				continue
			}
			if resp.status != http.StatusPreconditionFailed && resp.status != http.StatusConflict &&
				resp.status != http.StatusUnprocessableEntity {
				t.Fatalf("unexpected failure: status=%d body=%s", resp.status, resp.body)
			}
		}
		if created != 1 {
			t.Fatalf("exactly one window may produce a snapshot, got %d (%v)", created, results)
		}
		view := h.acceptanceView(csrf, taskID)
		snapshots := view["snapshots"].(map[string]any)
		if fmt.Sprint(snapshots["count"]) != "1" {
			t.Fatalf("snapshot count = %v", snapshots)
		}
	})

	h.runSub(t, "an acceptance racing a candidate change ends in one of the two consistent ways", func(t *testing.T, h *harness) {
		seed := h.seedProject(probe, csrf, []string{"backend", "frontend"})
		taskID, items := h.mustTaskItems(csrf, seed.projectID, "并发候选", []map[string]any{
			{"stable_key": "unit", "text": "后端单测通过", "verification_method": "automated_test",
				"input_kind": "code", "required_repos": []string{seed.repoIDs["backend"]}},
			{"stable_key": "joint", "text": "两仓联测通过", "verification_method": "automated_test",
				"input_kind":     "code",
				"required_repos": []string{seed.repoIDs["backend"], seed.repoIDs["frontend"]}},
		})
		bindingID := h.bindingIDOf(csrf, seed.projectID, seed.repoIDs["backend"])
		assignment := h.mustCreateAssignment(csrf, taskID, seed.botID, bindingID, nil)
		delivery := h.mustCreateDelivery(csrf, assignment, seed.repoIDs["backend"], oidBackend1, "后端交付 B1")
		if resp := h.mustReviewDelivery(csrf, delivery, "pass", "交付核对通过"); resp.status != http.StatusCreated {
			t.Fatalf("review delivery: %d", resp.status)
		}
		frontendAsg := h.mustCreateAssignment(csrf, taskID, seed.botID,
			h.bindingIDOf(csrf, seed.projectID, seed.repoIDs["frontend"]), nil)
		frontendDelivery := h.mustCreateDelivery(csrf, frontendAsg, seed.repoIDs["frontend"], oidFrontend1, "前端交付 F1")
		if resp := h.mustReviewDelivery(csrf, frontendDelivery, "pass", "交付核对通过"); resp.status != http.StatusCreated {
			t.Fatalf("review frontend delivery: %d", resp.status)
		}
		newFrontendDelivery := h.mustCreateDelivery(csrf, frontendAsg, seed.repoIDs["frontend"], oidFrontend2, "前端交付 F2")
		_ = newFrontendDelivery
		set := h.mustCandidateSet(csrf, taskID, h.taskRevisionOf(csrf, taskID), []map[string]any{
			h.mustCandidateSetEntry(seed.repoIDs["backend"], oidBackend1, "direct_delivery",
				[]map[string]any{{"delivery_id": delivery, "adoption": "full"}}),
			h.mustCandidateSetEntry(seed.repoIDs["frontend"], oidFrontend1, "direct_delivery",
				[]map[string]any{{"delivery_id": frontendDelivery, "adoption": "full"}}),
		}, "B1+F1 候选")
		backendCandidate := candidateIDOf(t, set, seed.repoIDs["backend"])
		frontendCandidate := candidateIDOf(t, set, seed.repoIDs["frontend"])
		h.mustCandidateAvailable(csrf, backendCandidate, seed.nodeID, oidBackend1)
		h.mustCandidateAvailable(csrf, frontendCandidate, seed.nodeID, oidFrontend1)
		h.mustRecordEvidence(csrf, taskID, evidenceBody(
			"automated_test", "automation_run", "pass", []string{items["unit"]},
			[]map[string]any{repoInput(seed.repoIDs["backend"], backendCandidate, oidBackend1, seed.nodeID)}, nil))
		h.mustRecordEvidence(csrf, taskID, evidenceBody(
			"automated_test", "automation_run", "pass", []string{items["joint"]},
			[]map[string]any{
				repoInput(seed.repoIDs["backend"], backendCandidate, oidBackend1, seed.nodeID),
				repoInput(seed.repoIDs["frontend"], frontendCandidate, oidFrontend1, seed.nodeID),
			}, nil))

		token := h.reviewTokenOf(csrf, taskID)
		revision := h.taskRevisionOf(csrf, taskID)

		var (
			wg           sync.WaitGroup
			accept       response
			candidateSet response
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			accept = h.submitAcceptance(csrf, taskID, revision, token, "pass", "并发验收")
		}()
		go func() {
			defer wg.Done()
			candidateSet = h.candidateSet(csrf, taskID, revision, []map[string]any{
				h.mustCandidateSetEntry(seed.repoIDs["backend"], oidBackend1, "direct_delivery",
					[]map[string]any{{"delivery_id": delivery, "adoption": "full"}}),
				h.mustCandidateSetEntry(seed.repoIDs["frontend"], oidFrontend2, "direct_delivery",
					[]map[string]any{{"delivery_id": newFrontendDelivery, "adoption": "full"}}),
			}, "并发换前端候选")
		}()
		wg.Wait()

		switch {
		case accept.status == http.StatusCreated:
			// The acceptance won the race: its snapshot freezes the F1 candidate
			// set it was reviewed against, never F2.
			snapshotID := accept.data()["acceptance"].(map[string]any)["snapshot_id"].(string)
			snap, err := h.snapshotRow(snapshotID)
			if err != nil {
				t.Fatalf("read snapshot: %v", err)
			}
			frozen := snapshotCandidateOIDs(t, snap.SnapshotJSON)
			if !containsAll(frozen, oidFrontend1) {
				t.Fatalf("the snapshot must freeze the reviewed frontend version: %v", frozen)
			}
			if containsAll(frozen, oidFrontend2) {
				t.Fatalf("the snapshot must not contain a later candidate: %v", frozen)
			}
			// The candidate change must then be refused: an accepted task can only
			// take a new candidate after an explicit reopen.
			if candidateSet.status == http.StatusCreated {
				t.Fatalf("a candidate change must not succeed on a freshly accepted task: %s", candidateSet.body)
			}
			if candidateSet.status != http.StatusConflict && candidateSet.status != http.StatusPreconditionFailed {
				t.Fatalf("unexpected refusal: status=%d body=%s", candidateSet.status, candidateSet.body)
			}
		default:
			// The candidate change won: the acceptance must be refused, never
			// silently applied to the new version.
			if accept.status != http.StatusConflict && accept.status != http.StatusPreconditionFailed {
				t.Fatalf("a losing acceptance must be refused: status=%d body=%s", accept.status, accept.body)
			}
			if accept.errorCode() != "REVIEW_STALE" && accept.errorCode() != "REVISION_MISMATCH" {
				t.Fatalf("error code = %s (%s)", accept.errorCode(), accept.body)
			}
			if candidateSet.status != http.StatusCreated {
				t.Fatalf("the candidate change should have succeeded: status=%d body=%s",
					candidateSet.status, candidateSet.body)
			}
			if count := h.acceptanceView(csrf, taskID)["snapshots"].(map[string]any)["count"]; fmt.Sprint(count) != "0" {
				t.Fatalf("no snapshot may exist after a refused acceptance: %v", count)
			}
			// The new candidate invalidated the joint report: the task cannot be
			// accepted until the new version is verified.
			review := h.reviewOf(csrf, taskID)
			if review["acceptable"] != false || !hasBlocker(review, "EVIDENCE_STALE") {
				t.Fatalf("the new candidate must leave the task unverified: %v", blockerCodes(review))
			}
		}
	})
}

// ---------------------------------------------------------------------------
// Cross project and cross task references are refused everywhere.
// ---------------------------------------------------------------------------

func TestAcceptanceReferencesAcrossProjectsAndTasksAreRefused(t *testing.T) {
	h, probe := newProbeHarness(t, nil)
	csrf := h.mustBootstrap()
	alpha := h.seedProject(probe, csrf, []string{"backend"})
	beta := h.seedProject(probe, csrf, []string{"backend"})

	alphaTask, alphaItems := h.mustTaskItems(csrf, alpha.projectID, "甲项目任务", []map[string]any{
		{"stable_key": "unit", "text": "后端单测通过", "verification_method": "automated_test",
			"input_kind": "code", "required_repos": []string{alpha.repoIDs["backend"]}},
	})
	betaTask, betaItems := h.mustTaskItems(csrf, beta.projectID, "乙项目任务", []map[string]any{
		{"stable_key": "unit", "text": "后端单测通过", "verification_method": "automated_test",
			"input_kind": "code", "required_repos": []string{beta.repoIDs["backend"]}},
	})
	alphaAsg := h.mustCreateAssignment(csrf, alphaTask, alpha.botID,
		h.bindingIDOf(csrf, alpha.projectID, alpha.repoIDs["backend"]), nil)
	betaAsg := h.mustCreateAssignment(csrf, betaTask, beta.botID,
		h.bindingIDOf(csrf, beta.projectID, beta.repoIDs["backend"]), nil)
	alphaDelivery := h.mustCreateDelivery(csrf, alphaAsg, alpha.repoIDs["backend"], oidBackend1, "甲交付")
	betaDelivery := h.mustCreateDelivery(csrf, betaAsg, beta.repoIDs["backend"], oidBackend2, "乙交付")
	betaMaterial, _ := h.mustCreateMaterial(csrf, beta.projectID, "乙材料", "normal", "乙项目材料内容")
	alphaSet := h.mustCandidateSet(csrf, alphaTask, h.taskRevisionOf(csrf, alphaTask), []map[string]any{
		h.mustCandidateSetEntry(alpha.repoIDs["backend"], oidBackend1, "direct_delivery",
			[]map[string]any{{"delivery_id": alphaDelivery, "adoption": "full"}}),
	}, "甲候选")
	alphaCandidate := candidateIDOf(t, alphaSet, alpha.repoIDs["backend"])
	betaSet := h.mustCandidateSet(csrf, betaTask, h.taskRevisionOf(csrf, betaTask), []map[string]any{
		h.mustCandidateSetEntry(beta.repoIDs["backend"], oidBackend2, "direct_delivery",
			[]map[string]any{{"delivery_id": betaDelivery, "adoption": "full"}}),
	}, "乙候选")
	betaCandidate := candidateIDOf(t, betaSet, beta.repoIDs["backend"])

	cases := []struct {
		name    string
		run     func() response
		wantNot int
	}{
		{
			name: "a candidate entry cannot use another project's repository",
			run: func() response {
				return h.candidateSet(csrf, alphaTask, h.taskRevisionOf(csrf, alphaTask), []map[string]any{
					h.mustCandidateSetEntry(beta.repoIDs["backend"], oidBackend2, "direct_delivery", nil),
				}, "越项目仓库")
			},
			wantNot: http.StatusCreated,
		},
		{
			name: "a candidate source cannot use another task's delivery",
			run: func() response {
				return h.candidateSet(csrf, alphaTask, h.taskRevisionOf(csrf, alphaTask), []map[string]any{
					h.mustCandidateSetEntry(alpha.repoIDs["backend"], oidBackend3, "manual_integration",
						[]map[string]any{{"delivery_id": betaDelivery, "adoption": "full"}}),
				}, "越项目来源交付")
			},
			wantNot: http.StatusCreated,
		},
		{
			name: "a bot integration candidate needs a delivery of the same task",
			run: func() response {
				return h.candidateSet(csrf, alphaTask, h.taskRevisionOf(csrf, alphaTask), []map[string]any{
					h.mustCandidateSetEntry(alpha.repoIDs["backend"], oidBackend3, "bot_integration",
						[]map[string]any{{"delivery_id": alphaDelivery, "adoption": "full"}}),
				}, "Bot 集成缺集成交付")
			},
			wantNot: http.StatusCreated,
		},
		{
			name: "evidence cannot reference another task's candidate",
			run: func() response {
				return h.recordEvidence(csrf, alphaTask, evidenceBody(
					"automated_test", "automation_run", "pass", []string{alphaItems["unit"]},
					[]map[string]any{repoInput(alpha.repoIDs["backend"], betaCandidate, oidBackend2, alpha.nodeID)}, nil))
			},
			wantNot: http.StatusCreated,
		},
		{
			name: "evidence cannot reference another task's acceptance item",
			run: func() response {
				return h.recordEvidence(csrf, alphaTask, evidenceBody(
					"automated_test", "automation_run", "pass", []string{betaItems["unit"]},
					[]map[string]any{repoInput(alpha.repoIDs["backend"], alphaCandidate, oidBackend1, alpha.nodeID)}, nil))
			},
			wantNot: http.StatusCreated,
		},
		{
			name: "evidence cannot pin another project's material",
			run: func() response {
				return h.recordEvidence(csrf, alphaTask, evidenceBody(
					"manual_review", "human_review", "pass", []string{alphaItems["unit"]}, nil,
					map[string]any{"materials": []map[string]any{materialInput(betaMaterial)}}))
			},
			wantNot: http.StatusCreated,
		},
		{
			name: "availability checks cannot name a commit other than the candidate",
			run: func() response {
				return h.do(http.MethodPost, "/api/v1/candidates/"+alphaCandidate+"/availability-checks",
					map[string]any{"target_node_id": alpha.nodeID, "commit_algorithm": "sha1",
						"commit_oid": oidBackend2, "method": "node_git_cat_file",
						"source": "node_observed", "result": "available"},
					h.writeHeaders(csrf, "avail-"+uuidKey()))
			},
			wantNot: http.StatusCreated,
		},
	}
	for _, tc := range cases {
		resp := tc.run()
		if resp.status == tc.wantNot {
			t.Fatalf("%s: unexpectedly accepted: %s", tc.name, resp.body)
		}
		if resp.status < 400 || resp.status >= 500 {
			t.Fatalf("%s: status=%d body=%s", tc.name, resp.status, resp.body)
		}
	}
	// Both projects still have their own review, unaffected by the refusals.
	for _, taskID := range []string{alphaTask, betaTask} {
		review := h.reviewOf(csrf, taskID)
		if hasBlocker(review, "MISSING_REPO_CANDIDATE") {
			t.Fatalf("task %s lost its own candidate: %v", taskID, blockerCodes(review))
		}
		if len(review["candidates"].([]any)) != 1 {
			t.Fatalf("task %s candidates = %v", taskID, review["candidates"])
		}
	}
}

// snapshotCandidateOIDs lists the per repository candidate commit ids frozen in
// one acceptance snapshot.
func snapshotCandidateOIDs(t *testing.T, raw string) []string {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	set, ok := decoded["candidate_set"].(map[string]any)
	if !ok {
		return nil
	}
	var out []string
	for _, entry := range set["entries"].([]any) {
		out = append(out, fmt.Sprint(entry.(map[string]any)["commit_oid"]))
	}
	return out
}
