package httpapi_test

import (
	"context"
	"net/http"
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
