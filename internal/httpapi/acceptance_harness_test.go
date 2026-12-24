package httpapi_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/yarek-huang/LuWu/internal/nodeprobe"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// Commit ids used by the acceptance tests. Every one is a complete 40 character
// hex object id: a short id is refused everywhere (§3.3).
const (
	oidBackend1  = "1111111111111111111111111111111111111111"
	oidBackend2  = "2222222222222222222222222222222222222222"
	oidBackend3  = "3333333333333333333333333333333333333333"
	oidFrontend1 = "4444444444444444444444444444444444444444"
	oidFrontend2 = "5555555555555555555555555555555555555555"
	oidSide1     = "6666666666666666666666666666666666666666"
)

// ---------------------------------------------------------------------------
// Helpers. Everything goes through the public API, so the tests exercise the
// same stack a browser does. Nothing here starts a product, a node, SSH or a
// coding CLI: the node transport is the L1 simulation.
// ---------------------------------------------------------------------------

func (h *harness) mustCreateRepoKey(csrf, projectID, logicalKey string) string {
	h.t.Helper()
	return h.mustCreateRepo(csrf, projectID, logicalKey)
}

func (h *harness) mustCreateDelivery(csrf, assignmentID, repoID, oid, summary string) string {
	h.t.Helper()
	resp := h.do(http.MethodPost, "/api/v1/assignments/"+assignmentID+"/deliveries", map[string]any{
		"repo_id": repoID, "commit_algorithm": "sha1", "commit_oid": oid,
		"summary": summary, "location_ref": "node:/srv/luwu/worktree",
	}, h.writeHeaders(csrf, "delivery-"+uuidKey()))
	if resp.status != http.StatusCreated {
		h.t.Fatalf("create delivery: status=%d body=%s", resp.status, resp.body)
	}
	return resp.data()["delivery"].(map[string]any)["id"].(string)
}

func (h *harness) mustReviewDelivery(csrf, deliveryID, decision, reason string) response {
	h.t.Helper()
	return h.do(http.MethodPost, "/api/v1/deliveries/"+deliveryID+"/reviews",
		map[string]any{"decision": decision, "reason": reason},
		h.writeHeaders(csrf, "review-"+uuidKey()))
}

func (h *harness) mustCandidateSetEntry(repoID, oid string, origin string, sources []map[string]any) map[string]any {
	entry := map[string]any{
		"repo_id": repoID, "commit_algorithm": "sha1", "commit_oid": oid,
		"origin": origin, "location_ref": "bundle:incoming",
	}
	if len(sources) > 0 {
		entry["sources"] = sources
	}
	return entry
}

func (h *harness) candidateSet(csrf, taskID string, ifMatch int, entries []map[string]any, reason string) response {
	h.t.Helper()
	headers := h.writeHeaders(csrf, "candset-"+uuidKey())
	if ifMatch > 0 {
		headers["If-Match"] = fmt.Sprintf("\"%d\"", ifMatch)
	}
	return h.do(http.MethodPost, "/api/v1/tasks/"+taskID+"/candidate-sets",
		map[string]any{"reason": reason, "entries": entries}, headers)
}

func (h *harness) mustCandidateSet(csrf, taskID string, ifMatch int, entries []map[string]any, reason string) response {
	h.t.Helper()
	resp := h.candidateSet(csrf, taskID, ifMatch, entries, reason)
	if resp.status != http.StatusCreated {
		h.t.Fatalf("create candidate set: status=%d body=%s", resp.status, resp.body)
	}
	return resp
}

func candidateIDOf(t *testing.T, resp response, repoID string) string {
	t.Helper()
	if repoID == "" {
		entries := resp.data()["candidate_set"].(map[string]any)["entries"].([]any)
		return entries[0].(map[string]any)["candidate_id"].(string)
	}
	for _, raw := range resp.data()["candidate_set"].(map[string]any)["entries"].([]any) {
		entry := raw.(map[string]any)
		if fmt.Sprint(entry["repo_id"]) == repoID {
			return entry["candidate_id"].(string)
		}
	}
	t.Fatalf("no candidate entry for repo %s in %s", repoID, resp.body)
	return ""
}

func (h *harness) mustCandidateAvailable(csrf, candidateID, nodeID, oid string) {
	h.t.Helper()
	resp := h.do(http.MethodPost, "/api/v1/candidates/"+candidateID+"/availability-checks", map[string]any{
		"target_node_id": nodeID, "commit_algorithm": "sha1", "commit_oid": oid,
		"method": "node_git_cat_file", "source": "node_observed", "result": "available",
		"location_revision": "rev-1", "proof_ref": "sim:git-cat-file",
	}, h.writeHeaders(csrf, "candavail-"+uuidKey()))
	if resp.status != http.StatusCreated {
		h.t.Fatalf("candidate availability: status=%d body=%s", resp.status, resp.body)
	}
	check := resp.data()["availability_check"].(map[string]any)
	if proves, _ := check["proves_availability"].(bool); !proves {
		h.t.Fatalf("a node observation must prove availability: %s", resp.body)
	}
}

// evidenceRequest builds one evidence body. Inputs are named by candidate so the
// server checks the version instead of trusting the report.
func evidenceBody(method, sourceKind, result string, itemIDs []string, repos []map[string]any, extra map[string]any) map[string]any {
	body := map[string]any{
		"source_kind": sourceKind, "verification_method": method, "result": result,
		"checked_object_ref": "joint-verification-" + result,
		"commands":           []string{"go test ./..."},
		"environment":        map[string]any{"node": "sim", "simulated": true},
		"report":             "L1 模拟联测报告：" + result,
	}
	items := make([]map[string]any, 0, len(itemIDs))
	for _, id := range itemIDs {
		items = append(items, map[string]any{"item_id": id})
	}
	body["items"] = items
	if len(repos) > 0 {
		body["repos"] = repos
	}
	for k, v := range extra {
		body[k] = v
	}
	return body
}

func (h *harness) recordEvidence(csrf, taskID string, body map[string]any) response {
	h.t.Helper()
	return h.do(http.MethodPost, "/api/v1/tasks/"+taskID+"/evidence", body,
		h.writeHeaders(csrf, "evidence-"+uuidKey()))
}

func (h *harness) mustRecordEvidence(csrf, taskID string, body map[string]any) response {
	h.t.Helper()
	resp := h.recordEvidence(csrf, taskID, body)
	if resp.status != http.StatusCreated {
		h.t.Fatalf("record evidence: status=%d body=%s", resp.status, resp.body)
	}
	return resp
}

func (h *harness) acceptanceView(csrf, taskID string) map[string]any {
	h.t.Helper()
	resp := h.do(http.MethodGet, "/api/v1/tasks/"+taskID+"/acceptance-review", nil, nil)
	if resp.status != http.StatusOK {
		h.t.Fatalf("acceptance review: status=%d body=%s", resp.status, resp.body)
	}
	return resp.data()
}

func (h *harness) reviewOf(csrf, taskID string) map[string]any {
	h.t.Helper()
	view := h.acceptanceView(csrf, taskID)
	review, ok := view["review"].(map[string]any)
	if !ok {
		h.t.Fatalf("acceptance view has no review: %v", view)
	}
	return review
}

func (h *harness) reviewTokenOf(csrf, taskID string) string {
	h.t.Helper()
	token, _ := h.acceptanceView(csrf, taskID)["review_token"].(string)
	if token == "" {
		h.t.Fatal("acceptance view returned no review token")
	}
	return token
}

func (h *harness) taskRevisionOf(csrf, taskID string) int {
	h.t.Helper()
	resp := h.do(http.MethodGet, "/api/v1/tasks/"+taskID, nil, nil)
	if resp.status != http.StatusOK {
		h.t.Fatalf("get task: status=%d body=%s", resp.status, resp.body)
	}
	revision, ok := resp.json["revision"].(float64)
	if !ok {
		h.t.Fatalf("task response has no revision: %s", resp.body)
	}
	return int(revision)
}

func (h *harness) submitAcceptance(csrf, taskID string, ifMatch int, token, decision, reason string) response {
	h.t.Helper()
	body := map[string]any{"decision": decision, "reason": reason}
	if token != "" {
		body["review_token"] = token
	}
	headers := h.writeHeaders(csrf, "accept-"+uuidKey())
	if ifMatch > 0 {
		headers["If-Match"] = fmt.Sprintf("\"%d\"", ifMatch)
	}
	return h.do(http.MethodPost, "/api/v1/tasks/"+taskID+"/acceptance", body, headers)
}

// blockerCodes lists the blocker codes of a review.
func blockerCodes(review map[string]any) []string {
	var out []string
	if raw, ok := review["blockers"].([]any); ok {
		for _, item := range raw {
			if m, ok := item.(map[string]any); ok {
				out = append(out, fmt.Sprint(m["code"]))
			}
		}
	}
	return out
}

// responseBlockerCodes lists the blocker codes carried by a refused request.
func responseBlockerCodes(resp response) []string {
	var out []string
	raw, ok := resp.errorField("blockers").([]any)
	if !ok {
		return out
	}
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, fmt.Sprint(m["code"]))
		}
	}
	return out
}

func hasBlocker(review map[string]any, code string) bool {
	for _, got := range blockerCodes(review) {
		if got == code {
			return true
		}
	}
	return false
}

// blockerDetails returns the details map of the first blocker with this code
// (optionally naming one item).
func blockerDetails(t *testing.T, review map[string]any, code, itemID string) map[string]any {
	t.Helper()
	for _, raw := range review["blockers"].([]any) {
		b := raw.(map[string]any)
		if fmt.Sprint(b["code"]) != code {
			continue
		}
		if itemID != "" && fmt.Sprint(b["item_id"]) != itemID {
			continue
		}
		details, _ := b["details"].(map[string]any)
		return details
	}
	t.Fatalf("no blocker %s for item %q in %v", code, itemID, blockerCodes(review))
	return nil
}

// itemVerdict returns the verdict of one acceptance item.
func itemVerdict(t *testing.T, review map[string]any, itemID string) map[string]any {
	t.Helper()
	for _, raw := range review["items"].([]any) {
		v := raw.(map[string]any)
		if fmt.Sprint(v["item_id"]) == itemID {
			return v
		}
	}
	t.Fatalf("no verdict for item %s", itemID)
	return nil
}

// rawEvidence reads the validity column straight from storage, which is how a
// test proves a projection moved without any page being involved.
func (h *harness) rawEvidence(taskID, evidenceID string) (string, error) {
	var validity string
	err := h.ctrl.Store().WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `SELECT validity FROM evidence WHERE id = ? AND task_id = ?`,
			evidenceID, taskID)
		return row.Scan(&validity)
	})
	return validity, err
}

// seedAcceptanceProject builds one project with a node, the given repositories
// bound on that node, a bot and a task whose required acceptance items are the
// ones the test names.
type projectSeed struct {
	projectID  string
	nodeID     string
	repoIDs    map[string]string
	botID      string
	materialID string
}

func (h *harness) seedProject(probe *nodeprobe.Sim, csrf string, repos []string) projectSeed {
	h.t.Helper()
	seed := projectSeed{repoIDs: map[string]string{}}
	resp := h.createProject(csrf, "p-"+uuidKey(), "联测项目 "+uuidKey())
	if resp.status != http.StatusCreated {
		h.t.Fatalf("create project: status=%d body=%s", resp.status, resp.body)
	}
	seed.projectID = projectID(h.t, resp)
	// The node is the L1 simulation: it reports a reachable host with the
	// coding program the bot asks for. No SSH, no product and no CLI is started.
	seed.nodeID = h.simNode(probe, csrf, "节点-"+uuidKey(), "/srv/luwu", "unix:/run/hc-"+uuidKey()+".sock")
	for _, key := range repos {
		repoID := h.mustCreateRepo(csrf, seed.projectID, key)
		seed.repoIDs[key] = repoID
		binding := h.mustCreateBinding(csrf, seed.projectID, repoID, seed.nodeID, "/srv/luwu/"+key)
		if binding.status != http.StatusCreated {
			h.t.Fatalf("create binding: status=%d body=%s", binding.status, binding.body)
		}
	}
	seed.botID = h.mustCreateBot(csrf, seed.projectID, "验收 Bot-"+uuidKey(), botConfig(map[string]bool{}, 8192))
	return seed
}

func (h *harness) taskWithItems(csrf, projectID, title string, items []map[string]any) string {
	h.t.Helper()
	resp := h.do(http.MethodPost, "/api/v1/projects/"+projectID+"/tasks", map[string]any{
		"title": title, "goal": "两仓联测并通过人工验收", "acceptance_items": items,
	}, h.writeHeaders(csrf, "task-"+uuidKey()))
	if resp.status != http.StatusCreated {
		h.t.Fatalf("create task: status=%d body=%s", resp.status, resp.body)
	}
	task := resp.data()["task"].(map[string]any)
	return task["id"].(string)
}

// itemIDsOf maps the stable key of every acceptance item to its item id.
func itemIDsOf(t *testing.T, resp response) map[string]string {
	t.Helper()
	task := resp.data()["task"].(map[string]any)
	out := map[string]string{}
	for _, raw := range task["acceptance_items"].([]any) {
		item := raw.(map[string]any)
		out[fmt.Sprint(item["stable_key"])] = fmt.Sprint(item["item_id"])
	}
	return out
}

func (h *harness) mustTaskItems(csrf, projectID, title string, items []map[string]any) (string, map[string]string) {
	h.t.Helper()
	resp := h.do(http.MethodPost, "/api/v1/projects/"+projectID+"/tasks", map[string]any{
		"title": title, "goal": "两仓联测并通过人工验收", "acceptance_items": items,
	}, h.writeHeaders(csrf, "task-"+uuidKey()))
	if resp.status != http.StatusCreated {
		h.t.Fatalf("create task: status=%d body=%s", resp.status, resp.body)
	}
	task := resp.data()["task"].(map[string]any)
	return task["id"].(string), itemIDsOf(h.t, resp)
}

func (h *harness) bindingIDOf(csrf, projectID, repoID string) string {
	h.t.Helper()
	resp := h.do(http.MethodGet, "/api/v1/projects/"+projectID+"/bindings", nil, nil)
	if resp.status != http.StatusOK {
		h.t.Fatalf("list bindings: status=%d body=%s", resp.status, resp.body)
	}
	for _, raw := range resp.data()["bindings"].([]any) {
		binding := raw.(map[string]any)
		if fmt.Sprint(binding["repo_id"]) == repoID {
			return binding["id"].(string)
		}
	}
	h.t.Fatalf("no binding for repo %s: %s", repoID, resp.body)
	return ""
}

func repoInput(repoID, candidateID, oid, nodeID string) map[string]any {
	return map[string]any{
		"repo_id": repoID, "candidate_id": candidateID,
		"commit_algorithm": "sha1", "commit_oid": oid, "target_node_id": nodeID,
	}
}

func materialInput(materialID string) map[string]any {
	return map[string]any{"material_id": materialID}
}

// stringList extracts a []string from a JSON array.
func stringList(v any) []string {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		out = append(out, fmt.Sprint(item))
	}
	return out
}

func containsAll(have []string, want ...string) bool {
	seen := map[string]bool{}
	for _, v := range have {
		seen[v] = true
	}
	for _, w := range want {
		if !seen[w] {
			return false
		}
	}
	return true
}

// snapshotRow reads one acceptance snapshot straight from storage.
func (h *harness) snapshotRow(snapshotID string) (sqlite.AcceptanceSnapshot, error) {
	var out sqlite.AcceptanceSnapshot
	err := h.ctrl.Store().WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		snap, err := h.ctrl.Store().AcceptanceSnapshotByID(ctx, tx, snapshotID)
		if err != nil {
			return err
		}
		out = *snap
		return nil
	})
	return out, err
}

// writeRaw runs one statement against storage, bypassing the API, so a test can
// prove a database guard holds even if the service code were wrong.
func (h *harness) writeRaw(query string, args ...any) error {
	return h.ctrl.Store().WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, query, args...)
		return err
	})
}

func hasText(body []byte, want string) bool {
	return strings.Contains(string(body), want)
}
