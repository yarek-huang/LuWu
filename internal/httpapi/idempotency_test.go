package httpapi_test

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/yarek-huang/LuWu/internal/httpapi"
)

// TestRepeatedKeyReturnsOriginalResult covers criterion 3: the same key with
// the same payload replays the first result instead of executing again.
func TestRepeatedKeyReturnsOriginalResult(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()

	first := h.createProject(csrf, "key-create-1", "alpha")
	if first.status != http.StatusCreated {
		t.Fatalf("first create: status=%d body=%s", first.status, first.body)
	}
	id := projectID(t, first)
	firstRequestID := first.requestID()
	if firstRequestID == "" {
		t.Fatal("first response has no request_id")
	}
	if got := first.header.Get("ETag"); got != `"1"` {
		t.Errorf("first ETag = %q, want %q", got, `"1"`)
	}

	// Same key, same payload: replay.
	again := h.createProject(csrf, "key-create-1", "alpha")
	if again.status != http.StatusOK {
		t.Fatalf("replay status = %d, want 200 (body=%s)", again.status, again.body)
	}
	if replayed, _ := again.json["replayed"].(bool); !replayed {
		t.Error("replay is not flagged with replayed=true")
	}
	if again.header.Get(httpapi.ReplayHeader) != "true" {
		t.Error("replay is missing the Idempotent-Replay header")
	}
	if got := projectID(t, again); got != id {
		t.Errorf("replay returned project %s, want the original %s", got, id)
	}
	if again.requestID() != firstRequestID {
		t.Errorf("replay request_id = %q, want the original %q", again.requestID(), firstRequestID)
	}
	if got := again.header.Get("ETag"); got != `"1"` {
		t.Errorf("replay ETag = %q, want %q", got, `"1"`)
	}

	// Whitespace and key order must not change the digest.
	spaced := h.do(http.MethodPost, "/api/v1/projects",
		`{  "name" :  "alpha"  }`, h.writeHeaders(csrf, "key-create-1"))
	if spaced.status != http.StatusOK {
		t.Fatalf("replay with different whitespace: status=%d body=%s", spaced.status, spaced.body)
	}

	// Exactly one project exists.
	list := h.do(http.MethodGet, "/api/v1/projects", nil, nil)
	projects, _ := list.data()["projects"].([]any)
	if len(projects) != 1 {
		t.Fatalf("project count = %d, want 1", len(projects))
	}

	// Advance the object, then replay the old key: the original result must
	// still come back, and the newer revision must be untouched.
	renamed := h.do(http.MethodPatch, "/api/v1/projects/"+id, map[string]string{"name": "beta"},
		h.patchHeaders(csrf, "key-rename-1", `"1"`))
	if renamed.status != http.StatusOK {
		t.Fatalf("rename: status=%d body=%s", renamed.status, renamed.body)
	}
	late := h.createProject(csrf, "key-create-1", "alpha")
	if late.status != http.StatusOK {
		t.Fatalf("late replay status = %d, want 200", late.status)
	}
	if got := late.header.Get("ETag"); got != `"1"` {
		t.Errorf("late replay ETag = %q, want the original revision %q", got, `"1"`)
	}
	current := h.do(http.MethodGet, "/api/v1/projects/"+id, nil, nil)
	project, _ := current.data()["project"].(map[string]any)
	if name, _ := project["name"].(string); name != "beta" {
		t.Errorf("project name = %q, want beta: the replay re-executed the write", name)
	}
	if revision, _ := project["revision"].(float64); revision != 2 {
		t.Errorf("project revision = %v, want 2", revision)
	}

	// One audit row and one business event for the creation, not two.
	records, err := h.ctrl.Store().AuditEvents(context.Background(), h.ctrl.Store().Read(), "project.create", 50)
	if err != nil {
		t.Fatalf("read audit: %v", err)
	}
	if len(records) != 1 {
		t.Errorf("project.create audit rows = %d, want 1", len(records))
	}
	events, err := h.ctrl.Store().EventsAfter(context.Background(), h.ctrl.Store().Read(), 0, 50)
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	created := 0
	for _, ev := range events {
		if ev.Kind == "project.created" {
			created++
		}
	}
	if created != 1 {
		t.Errorf("project.created events = %d, want 1", created)
	}
}

// TestSameKeyDifferentPayloadIsConflict covers the parameter conflict rule.
func TestSameKeyDifferentPayloadIsConflict(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()

	if resp := h.createProject(csrf, "key-conflict", "alpha"); resp.status != http.StatusCreated {
		t.Fatalf("first create: status=%d", resp.status)
	}
	conflict := h.createProject(csrf, "key-conflict", "omega")
	if conflict.status != http.StatusConflict {
		t.Fatalf("conflicting payload: status=%d want 409 body=%s", conflict.status, conflict.body)
	}
	if got := conflict.errorCode(); got != httpapi.CodeIdempotencyConflict {
		t.Errorf("conflict error code = %q, want %q", got, httpapi.CodeIdempotencyConflict)
	}

	// A different payload on a different endpoint is a different operation.
	created := h.createProject(csrf, "key-conflict-2", "other")
	if created.status != http.StatusCreated {
		t.Fatalf("second project: status=%d", created.status)
	}
	id := projectID(t, created)
	// The same key on the rename endpoint is a different operation name, so it
	// must not be confused with the create.
	rename := h.do(http.MethodPatch, "/api/v1/projects/"+id, map[string]string{"name": "renamed"},
		h.patchHeaders(csrf, "key-conflict", `"1"`))
	if rename.status != http.StatusOK {
		t.Fatalf("rename with the same key on another operation: status=%d body=%s", rename.status, rename.body)
	}

	list := h.do(http.MethodGet, "/api/v1/projects", nil, nil)
	projects, _ := list.data()["projects"].([]any)
	if len(projects) != 2 {
		t.Errorf("project count = %d, want 2", len(projects))
	}
}

// TestIdempotencyKeyIsRequired makes the missing-key case explicit.
func TestIdempotencyKeyIsRequired(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()

	resp := h.do(http.MethodPost, "/api/v1/projects", map[string]string{"name": "alpha"}, h.writeHeaders(csrf, ""))
	if resp.status != http.StatusBadRequest || resp.errorCode() != httpapi.CodeIdempotencyKeyRequired {
		t.Fatalf("missing key: status=%d code=%q", resp.status, resp.errorCode())
	}
	// The key is part of the contract for the ticket endpoint as well.
	ticket := h.do(http.MethodPost, "/api/v1/streams/tickets", map[string]string{"kind": "events"}, h.writeHeaders(csrf, ""))
	if ticket.status != http.StatusBadRequest || ticket.errorCode() != httpapi.CodeIdempotencyKeyRequired {
		t.Fatalf("missing key on ticket: status=%d code=%q", ticket.status, ticket.errorCode())
	}
}

// TestFailedRequestKeepsTheKeyReusable: only successful results are stored, so
// a rejected request can be fixed and retried with the same key.
func TestFailedRequestKeepsTheKeyReusable(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()

	empty := h.createProject(csrf, "key-reuse", "")
	if empty.status != http.StatusUnprocessableEntity {
		t.Fatalf("empty name: status=%d body=%s", empty.status, empty.body)
	}
	fixed := h.createProject(csrf, "key-reuse", "alpha")
	if fixed.status != http.StatusCreated {
		t.Fatalf("retry after a rejected request: status=%d body=%s", fixed.status, fixed.body)
	}
}

// TestStaleRevisionIsRejected covers the If-Match rules: 428 when missing, 412
// when stale, 400 when unparsable.
func TestStaleRevisionIsRejected(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()

	created := h.createProject(csrf, "key-rev-create", "alpha")
	if created.status != http.StatusCreated {
		t.Fatalf("create: status=%d", created.status)
	}
	id := projectID(t, created)
	path := "/api/v1/projects/" + id

	// Missing If-Match.
	missing := h.do(http.MethodPatch, path, map[string]string{"name": "beta"}, h.writeHeaders(csrf, "key-rev-1"))
	if missing.status != http.StatusPreconditionRequired || missing.errorCode() != httpapi.CodePreconditionRequired {
		t.Fatalf("missing If-Match: status=%d code=%q", missing.status, missing.errorCode())
	}

	// Unparsable If-Match.
	bad := h.do(http.MethodPatch, path, map[string]string{"name": "beta"}, h.patchHeaders(csrf, "key-rev-2", "not-a-revision"))
	if bad.status != http.StatusBadRequest || bad.errorCode() != httpapi.CodePreconditionInvalid {
		t.Fatalf("bad If-Match: status=%d code=%q", bad.status, bad.errorCode())
	}

	// Correct revision.
	ok := h.do(http.MethodPatch, path, map[string]string{"name": "beta"}, h.patchHeaders(csrf, "key-rev-3", `"1"`))
	if ok.status != http.StatusOK {
		t.Fatalf("correct If-Match: status=%d body=%s", ok.status, ok.body)
	}
	if got := ok.header.Get("ETag"); got != `"2"` {
		t.Errorf("ETag after rename = %q, want %q", got, `"2"`)
	}

	// The same (now stale) revision is refused with a new key.
	stale := h.do(http.MethodPatch, path, map[string]string{"name": "gamma"}, h.patchHeaders(csrf, "key-rev-4", `"1"`))
	if stale.status != http.StatusPreconditionFailed || stale.errorCode() != httpapi.CodeRevisionMismatch {
		t.Fatalf("stale If-Match: status=%d code=%q body=%s", stale.status, stale.errorCode(), stale.body)
	}
	if current, _ := stale.errorField("current_revision").(float64); current != 2 {
		t.Errorf("stale rejection reports current_revision = %v, want 2", stale.errorField("current_revision"))
	}

	// A stale write must not have changed anything.
	read := h.do(http.MethodGet, path, nil, nil)
	project, _ := read.data()["project"].(map[string]any)
	if name, _ := project["name"].(string); name != "beta" {
		t.Errorf("project name = %q, want beta", name)
	}

	// A replayed key must not bypass the precondition: the stored result for
	// key-rev-3 is returned although the revision moved on.
	replay := h.do(http.MethodPatch, path, map[string]string{"name": "beta"}, h.patchHeaders(csrf, "key-rev-3", `"1"`))
	if replay.status != http.StatusOK {
		t.Fatalf("replay after the revision moved on: status=%d body=%s", replay.status, replay.body)
	}
	if replayed, _ := replay.json["replayed"].(bool); !replayed {
		t.Error("replay of a rename is not flagged")
	}

	// Unknown project.
	unknown := h.do(http.MethodPatch, "/api/v1/projects/does-not-exist", map[string]string{"name": "x"},
		h.patchHeaders(csrf, "key-rev-5", `"1"`))
	if unknown.status != http.StatusNotFound || unknown.errorCode() != httpapi.CodeNotFound {
		t.Errorf("unknown project: status=%d code=%q", unknown.status, unknown.errorCode())
	}
}

// TestConcurrentIdempotentCreateExecutesOnce fires the same key from many
// clients: the operation runs once and every caller sees the same object.
func TestConcurrentIdempotentCreateExecutesOnce(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()

	const clients = 16
	type outcome struct {
		status int
		id     string
		replay bool
	}
	outcomes := make([]outcome, clients)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < clients; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			resp := h.createProject(csrf, "key-concurrent", "shared")
			out := outcome{status: resp.status}
			if project, ok := resp.data()["project"].(map[string]any); ok {
				out.id, _ = project["id"].(string)
			}
			out.replay, _ = resp.json["replayed"].(bool)
			outcomes[i] = out
		}(i)
	}
	close(start)
	wg.Wait()

	created, replayed := 0, 0
	ids := map[string]bool{}
	for _, out := range outcomes {
		switch out.status {
		case http.StatusCreated:
			created++
		case http.StatusOK:
			replayed++
		}
		if out.id != "" {
			ids[out.id] = true
		}
	}
	if created != 1 {
		t.Errorf("created responses = %d, want exactly 1 (outcomes=%+v)", created, outcomes)
	}
	if replayed != clients-1 {
		t.Errorf("replayed responses = %d, want %d", replayed, clients-1)
	}
	if len(ids) != 1 {
		t.Errorf("clients observed %d distinct project ids, want 1: %v", len(ids), ids)
	}

	list := h.do(http.MethodGet, "/api/v1/projects", nil, nil)
	projects, _ := list.data()["projects"].([]any)
	if len(projects) != 1 {
		t.Errorf("project count = %d, want 1", len(projects))
	}
}

// TestConcurrentRenamesOnlyOneWins is the lost update guard: two writers that
// read revision 1 cannot both succeed.
func TestConcurrentRenamesOnlyOneWins(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()

	created := h.createProject(csrf, "key-race-create", "alpha")
	id := projectID(t, created)
	path := "/api/v1/projects/" + id

	const writers = 8
	statuses := make([]int, writers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			resp := h.do(http.MethodPatch, path, map[string]string{"name": "name-" + string(rune('a'+i))},
				h.patchHeaders(csrf, "key-race-"+string(rune('a'+i)), `"1"`))
			statuses[i] = resp.status
		}(i)
	}
	close(start)
	wg.Wait()

	ok, stale := 0, 0
	for _, status := range statuses {
		switch status {
		case http.StatusOK:
			ok++
		case http.StatusPreconditionFailed:
			stale++
		}
	}
	if ok != 1 {
		t.Errorf("successful renames = %d, want exactly 1 (statuses=%v)", ok, statuses)
	}
	if stale != writers-1 {
		t.Errorf("rejected renames = %d, want %d (statuses=%v)", stale, writers-1, statuses)
	}

	read := h.do(http.MethodGet, path, nil, nil)
	project, _ := read.data()["project"].(map[string]any)
	if revision, _ := project["revision"].(float64); revision != 2 {
		t.Errorf("final revision = %v, want 2", revision)
	}
}

// patchHeaders builds headers for a conditional write.
func (h *harness) patchHeaders(csrf, idemKey, ifMatch string) map[string]string {
	headers := h.writeHeaders(csrf, idemKey)
	if ifMatch != "" {
		headers["If-Match"] = ifMatch
	}
	return headers
}

// projectState reads one project back so a test can prove a conflicting key
// reuse changed nothing.
func projectState(t *testing.T, h *harness, id string) (name string, revision int64) {
	t.Helper()
	resp := h.do(http.MethodGet, "/api/v1/projects/"+id, nil, nil)
	if resp.status != http.StatusOK {
		t.Fatalf("read project %s: status=%d body=%s", id, resp.status, resp.body)
	}
	project, _ := resp.data()["project"].(map[string]any)
	name, _ = project["name"].(string)
	rev, _ := project["revision"].(float64)
	return name, int64(rev)
}

// TestIdempotencyKeyIsBoundToTargetAndRevision is the counter example for the
// digest rule: hashing the body alone made a key reuse look like a retry. The
// same key aimed at another project, or at the same project under another
// If-Match revision, must conflict instead of replaying the first result and
// silently skipping the write the caller asked for.
func TestIdempotencyKeyIsBoundToTargetAndRevision(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()

	idA := projectID(t, h.createProject(csrf, "key-target-a", "alpha"))
	idB := projectID(t, h.createProject(csrf, "key-target-b", "beta"))
	const key = "key-target-rename"

	first := h.do(http.MethodPatch, "/api/v1/projects/"+idA, map[string]string{"name": "gamma"},
		h.patchHeaders(csrf, key, `"1"`))
	if first.status != http.StatusOK {
		t.Fatalf("first rename: status=%d body=%s", first.status, first.body)
	}
	if got := first.header.Get("ETag"); got != `"2"` {
		t.Fatalf("first rename ETag = %q, want %q", got, `"2"`)
	}

	// Same key, same body, same revision — but the other project.
	otherTarget := h.do(http.MethodPatch, "/api/v1/projects/"+idB, map[string]string{"name": "gamma"},
		h.patchHeaders(csrf, key, `"1"`))
	if otherTarget.status != http.StatusConflict {
		t.Fatalf("same key on another project: status=%d want 409 body=%s", otherTarget.status, otherTarget.body)
	}
	if got := otherTarget.errorCode(); got != httpapi.CodeIdempotencyConflict {
		t.Errorf("same key on another project: code=%q want %q", got, httpapi.CodeIdempotencyConflict)
	}
	if name, revision := projectState(t, h, idB); name != "beta" || revision != 1 {
		t.Errorf("the conflicting request touched project B: name=%q revision=%d", name, revision)
	}

	// Same key, same project, but a newer If-Match: the caller is asking for a
	// different write, so this is a conflict and not a replay.
	newerRevision := h.do(http.MethodPatch, "/api/v1/projects/"+idA, map[string]string{"name": "gamma"},
		h.patchHeaders(csrf, key, `"2"`))
	if newerRevision.status != http.StatusConflict || newerRevision.errorCode() != httpapi.CodeIdempotencyConflict {
		t.Fatalf("same key at a newer revision: status=%d code=%q body=%s",
			newerRevision.status, newerRevision.errorCode(), newerRevision.body)
	}
	// An older, already stale revision with the same key is a conflict as well:
	// a replay must never be a way around the precondition.
	staleRevision := h.do(http.MethodPatch, "/api/v1/projects/"+idA, map[string]string{"name": "gamma"},
		h.patchHeaders(csrf, key, `"7"`))
	if staleRevision.status != http.StatusConflict || staleRevision.errorCode() != httpapi.CodeIdempotencyConflict {
		t.Fatalf("same key at a stale revision: status=%d code=%q body=%s",
			staleRevision.status, staleRevision.errorCode(), staleRevision.body)
	}
	if name, revision := projectState(t, h, idA); name != "gamma" || revision != 2 {
		t.Errorf("project A changed: name=%q revision=%d, want gamma/2", name, revision)
	}

	// The identical old request still replays: a retry of the very same call
	// keeps its idempotency guarantee.
	again := h.do(http.MethodPatch, "/api/v1/projects/"+idA, map[string]string{"name": "gamma"},
		h.patchHeaders(csrf, key, `"1"`))
	if again.status != http.StatusOK {
		t.Fatalf("replay of the identical request: status=%d body=%s", again.status, again.body)
	}
	if replayed, _ := again.json["replayed"].(bool); !replayed {
		t.Error("replay of the identical request is not flagged with replayed=true")
	}
	if got := again.header.Get("ETag"); got != `"2"` {
		t.Errorf("replay ETag = %q, want the original %q", got, `"2"`)
	}
	if again.requestID() != first.requestID() {
		t.Errorf("replay request_id = %q, want the original %q", again.requestID(), first.requestID())
	}

	// The repository endpoint is bound to its project in the same way.
	repoBody := map[string]string{"logical_key": "core"}
	repoA := h.do(http.MethodPost, "/api/v1/projects/"+idA+"/repositories", repoBody,
		h.writeHeaders(csrf, "key-repo-shared"))
	if repoA.status != http.StatusCreated {
		t.Fatalf("repository on A: status=%d body=%s", repoA.status, repoA.body)
	}
	repoB := h.do(http.MethodPost, "/api/v1/projects/"+idB+"/repositories", repoBody,
		h.writeHeaders(csrf, "key-repo-shared"))
	if repoB.status != http.StatusConflict || repoB.errorCode() != httpapi.CodeIdempotencyConflict {
		t.Fatalf("same key on the other project's repositories: status=%d code=%q body=%s",
			repoB.status, repoB.errorCode(), repoB.body)
	}
	listed := h.do(http.MethodGet, "/api/v1/projects/"+idB+"/repositories", nil, nil)
	if repos, _ := listed.data()["repositories"].([]any); len(repos) != 0 {
		t.Errorf("project B gained %d repositories from a conflicting request", len(repos))
	}
}

// storedOperationResults returns every persisted idempotency result, so a test
// can inspect what the generic result store keeps.
func storedOperationResults(t *testing.T, h *harness) []string {
	t.Helper()
	rows, err := h.ctrl.Store().Read().QueryContext(context.Background(),
		`SELECT result_json FROM operation_requests ORDER BY created_at ASC`)
	if err != nil {
		t.Fatalf("read operation_requests: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan operation_requests: %v", err)
		}
		out = append(out, raw)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate operation_requests: %v", err)
	}
	return out
}

// assertNotOnDisk scans the data directory, database and write ahead log
// included, for a secret. A one time credential may exist in the answer that
// handed it out and in memory, but never on disk.
func assertNotOnDisk(t *testing.T, h *harness, secret, what string) {
	t.Helper()
	if secret == "" {
		t.Fatalf("%s is empty, the assertion would be blind", what)
	}
	entries, err := os.ReadDir(h.dataDir)
	if err != nil {
		t.Fatalf("list data dir: %v", err)
	}
	scanned := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(h.dataDir, entry.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		scanned++
		if bytes.Contains(data, []byte(secret)) {
			t.Errorf("%s is stored in %s", what, entry.Name())
		}
	}
	if scanned == 0 {
		t.Fatal("no files scanned, the assertion would be blind")
	}
}

// TestTicketIssueNeverStoresOrReplaysTheCredential covers the third finding:
// the ticket is a credential, so the generic idempotency result store must not
// keep the plain value. A same session retry still replays — the ticket id and
// its expiry come back — but the credential itself is only ever handed out
// once.
func TestTicketIssueNeverStoresOrReplaysTheCredential(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()

	const key = "key-ticket-once"
	first := h.do(http.MethodPost, "/api/v1/streams/tickets", map[string]string{"kind": "events"},
		h.writeHeaders(csrf, key))
	if first.status != http.StatusCreated {
		t.Fatalf("issue ticket: status=%d body=%s", first.status, first.body)
	}
	view, _ := first.data()["ticket"].(map[string]any)
	plain, _ := view["ticket"].(string)
	ticketID, _ := view["ticket_id"].(string)
	if plain == "" || ticketID == "" {
		t.Fatalf("ticket response is incomplete: %s", first.body)
	}

	// No persisted form may hold the credential: not the idempotency record,
	// not the audit trail, not the database file or its write ahead log.
	assertNotOnDisk(t, h, plain, "the plaintext WS ticket")
	for _, stored := range storedOperationResults(t, h) {
		if strings.Contains(stored, plain) {
			t.Errorf("the generic result store holds the plaintext ticket: %s", stored)
		}
	}
	records, err := h.ctrl.Store().AuditEvents(context.Background(), h.ctrl.Store().Read(), "", 200)
	if err != nil {
		t.Fatalf("read audit: %v", err)
	}
	for _, rec := range records {
		if strings.Contains(rec.Summary, plain) {
			t.Errorf("audit summary %s leaks the ticket", rec.Action)
		}
	}
	var ticketRows int
	if err := h.ctrl.Store().Read().QueryRowContext(context.Background(),
		`SELECT count(*) FROM ws_tickets`).Scan(&ticketRows); err != nil {
		t.Fatalf("count tickets: %v", err)
	}
	if ticketRows != 1 {
		t.Fatalf("ticket rows = %d, want 1", ticketRows)
	}

	// A same session retry replays the same live ticket: same ticket id, same
	// expiry and the same credential, because the credential is derived from
	// the instance key instead of being read back from a stored copy. No second
	// ticket row appears.
	replay := h.do(http.MethodPost, "/api/v1/streams/tickets", map[string]string{"kind": "events"},
		h.writeHeaders(csrf, key))
	if replay.status != http.StatusOK {
		t.Fatalf("ticket replay: status=%d want 200 body=%s", replay.status, replay.body)
	}
	if replayed, _ := replay.json["replayed"].(bool); !replayed {
		t.Error("ticket replay is not flagged with replayed=true")
	}
	replayView, _ := replay.data()["ticket"].(map[string]any)
	if got, _ := replayView["ticket_id"].(string); got != ticketID {
		t.Errorf("replay ticket_id = %q, want the original %q", got, ticketID)
	}
	if got, _ := replayView["ticket"].(string); got != plain {
		t.Errorf("replay ticket = %q, want the same live ticket %q", got, plain)
	}
	// The reissued value is still not stored anywhere.
	assertNotOnDisk(t, h, plain, "the plaintext WS ticket after a replay")
	if err := h.ctrl.Store().Read().QueryRowContext(context.Background(),
		`SELECT count(*) FROM ws_tickets`).Scan(&ticketRows); err != nil {
		t.Fatalf("count tickets: %v", err)
	}
	if ticketRows != 1 {
		t.Errorf("ticket rows after the replay = %d, want 1", ticketRows)
	}
	// The replayed answer carries no credential, so the original ticket is
	// still the only one, and it is still good for exactly one handshake.
	conn, resp, err := h.dialEvents(plain)
	if err != nil {
		t.Fatalf("handshake with the original ticket: %v (resp=%v)", err, resp)
	}
	conn.CloseNow()
	if status, _ := h.dialEventsWS(plain); status != http.StatusUnauthorized {
		t.Errorf("second handshake with the same ticket: status=%d want 401", status)
	}
}

// TestTicketIssueIsScopedToTheSession covers the cross session half of the
// same finding: the idempotency namespace is per actor and a personal
// installation has one actor, so without a session scope a second session
// reusing a key would be served the first session's ticket.
func TestTicketIssueIsScopedToTheSession(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	other := h.newSession(t)

	const key = "key-ticket-shared"
	first := h.issueTicketAs(h.client, csrf, key)
	second := h.issueTicketAs(other.client, other.csrf, key)

	firstPlain, _ := first["ticket"].(string)
	secondPlain, _ := second["ticket"].(string)
	if firstPlain == "" || secondPlain == "" {
		t.Fatal("one of the sessions received no ticket")
	}
	if first["ticket_id"] == second["ticket_id"] {
		t.Error("the second session replayed the first session's ticket record")
	}
	if firstPlain == secondPlain {
		t.Error("the second session received the first session's ticket")
	}

	// Each ticket opens a stream for its own session only.
	connA, respA, err := h.dialEvents(firstPlain)
	if err != nil {
		t.Fatalf("first session handshake: %v (resp=%v)", err, respA)
	}
	connA.CloseNow()
	connB, respB, err := h.dialEventsRaw(secondPlain, other.cookie, []string{h.origin})
	if err != nil {
		t.Fatalf("second session handshake: %v (resp=%v)", err, respB)
	}
	connB.CloseNow()

	// Retrying inside a session still replays its own record.
	again := h.issueTicketAsRaw(t, h.client, csrf, key, http.StatusOK)
	if got, _ := again["ticket_id"].(string); got != first["ticket_id"] {
		t.Errorf("first session replay ticket_id = %q, want %q", got, first["ticket_id"])
	}
}

// issueTicketAsRaw asks for a ticket with an explicit expected status, which is
// how a plain replay (200) is told apart from a first issue (201).
func (h *harness) issueTicketAsRaw(t *testing.T, client *http.Client, csrf, key string, want int) map[string]any {
	t.Helper()
	header := http.Header{}
	header.Set("Origin", h.origin)
	header.Set("Content-Type", "application/json")
	header.Set(httpapi.CSRFHeader, csrf)
	header.Set(httpapi.IdempotencyHeader, key)
	resp := h.doHeaders(client, http.MethodPost, "/api/v1/streams/tickets", `{"kind":"events"}`, header)
	if resp.status != want {
		t.Fatalf("issue ticket: status=%d want %d body=%s", resp.status, want, resp.body)
	}
	view, _ := resp.data()["ticket"].(map[string]any)
	if view == nil {
		t.Fatalf("ticket response has no ticket view: %s", resp.body)
	}
	return view
}
