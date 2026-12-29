package httpapi_test

// End-to-end tests of the lifecycle endpoints (#81, #82): real delete vs soft
// archive, include_archived listings and restore, re-creating an archived
// binding in the same slot or directory, revoking managed keys and tokens and
// removing Git host trust, renaming and archiving bots, archiving and restoring
// tasks, and retiring an assignment.

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yarek-huang/LuWu/internal/httpapi"
	"github.com/yarek-huang/LuWu/internal/managedssh"
)

// lifeWrite sends one lifecycle write with the session's CSRF token, Origin, a
// fresh Idempotency-Key and, when given, its If-Match header.
func (h *harness) lifeWrite(csrf, method, path string, body any, ifMatch string) response {
	h.t.Helper()
	headers := h.writeHeaders(csrf, "life-"+uuidKey())
	if ifMatch != "" {
		headers["If-Match"] = ifMatch
	}
	return h.do(method, path, body, headers)
}

// listHasID reports whether a list field of a response carries one id.
func listHasID(t *testing.T, resp response, key, id string) bool {
	t.Helper()
	items, _ := resp.data()[key].([]any)
	for _, item := range items {
		if m, ok := item.(map[string]any); ok && fmt.Sprint(m["id"]) == id {
			return true
		}
	}
	return false
}

func TestLifecycleNodeDeleteArchiveRestore(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	root := t.TempDir()

	// A node nothing references is deleted for real.
	node := h.mustCreateNode(csrf, "一次性节点", root, "ssh:once-1")
	noMatch := h.lifeWrite(csrf, http.MethodDelete, "/api/v1/nodes/"+node, nil, "")
	if noMatch.status != http.StatusPreconditionRequired || noMatch.errorCode() != "PRECONDITION_REQUIRED" {
		t.Fatalf("delete without If-Match: status=%d body=%s", noMatch.status, noMatch.body)
	}
	stale := h.lifeWrite(csrf, http.MethodDelete, "/api/v1/nodes/"+node, nil, "99")
	if stale.status != http.StatusPreconditionFailed || stale.errorCode() != "REVISION_CONFLICT" {
		t.Fatalf("delete with stale If-Match: status=%d body=%s", stale.status, stale.body)
	}
	deleted := h.lifeWrite(csrf, http.MethodDelete, "/api/v1/nodes/"+node, nil, "1")
	if deleted.status != http.StatusOK {
		t.Fatalf("delete node: status=%d body=%s", deleted.status, deleted.body)
	}
	if mode, _ := deleted.data()["mode"].(string); mode != "deleted" {
		t.Fatalf("hard delete mode = %v, want deleted: %s", deleted.data()["mode"], deleted.body)
	}
	if got, _ := deleted.data()["node_id"].(string); got != node {
		t.Fatalf("node_id = %q, want %q", got, node)
	}
	if _, has := deleted.data()["node"]; has {
		t.Fatalf("hard delete returned a node view: %s", deleted.body)
	}
	if got := h.do(http.MethodGet, "/api/v1/nodes/"+node, nil, nil); got.status != http.StatusNotFound {
		t.Fatalf("deleted node is still readable: status=%d body=%s", got.status, got.body)
	}
	for _, query := range []string{"", "?include_archived=1"} {
		list := h.do(http.MethodGet, "/api/v1/nodes"+query, nil, nil)
		if list.status != http.StatusOK {
			t.Fatalf("list nodes%s: status=%d body=%s", query, list.status, list.body)
		}
		if listHasID(t, list, "nodes", node) {
			t.Fatalf("a deleted node is still listed%s: %s", query, list.body)
		}
	}

	// A node history references (a capability snapshot names it) is archived.
	arch := h.mustCreateNode(csrf, "有记录的节点", root, "ssh:snap-2")
	if report := h.mustSelfReport(csrf, arch, "ssh:snap-2"); report.status != http.StatusCreated {
		t.Fatalf("self report: status=%d body=%s", report.status, report.body)
	}
	archived := h.lifeWrite(csrf, http.MethodDelete, "/api/v1/nodes/"+arch, nil, "1")
	if archived.status != http.StatusOK {
		t.Fatalf("archive node: status=%d body=%s", archived.status, archived.body)
	}
	if mode, _ := archived.data()["mode"].(string); mode != "archived" {
		t.Fatalf("archive mode = %v, want archived: %s", archived.data()["mode"], archived.body)
	}
	archView, _ := archived.data()["node"].(map[string]any)
	if archView == nil || archView["archived_at"] == nil {
		t.Fatalf("archived node view lacks archived_at: %s", archived.body)
	}

	// The default listing hides it; include_archived shows it.
	defaultList := h.do(http.MethodGet, "/api/v1/nodes", nil, nil)
	if listHasID(t, defaultList, "nodes", arch) {
		t.Fatalf("default node list shows an archived node: %s", defaultList.body)
	}
	allList := h.do(http.MethodGet, "/api/v1/nodes?include_archived=1", nil, nil)
	if !listHasID(t, allList, "nodes", arch) {
		t.Fatalf("include_archived listing misses the archived node: %s", allList.body)
	}
	trueList := h.do(http.MethodGet, "/api/v1/nodes?include_archived=true", nil, nil)
	if !listHasID(t, trueList, "nodes", arch) {
		t.Fatalf("include_archived=true listing misses the archived node: %s", trueList.body)
	}

	// Restore needs the current revision; a repeated restore is a conflict.
	restoreNoMatch := h.lifeWrite(csrf, http.MethodPost, "/api/v1/nodes/"+arch+"/restore", nil, "")
	if restoreNoMatch.status != http.StatusPreconditionRequired || restoreNoMatch.errorCode() != "PRECONDITION_REQUIRED" {
		t.Fatalf("restore without If-Match: status=%d body=%s", restoreNoMatch.status, restoreNoMatch.body)
	}
	restoreStale := h.lifeWrite(csrf, http.MethodPost, "/api/v1/nodes/"+arch+"/restore", nil, "1")
	if restoreStale.status != http.StatusPreconditionFailed || restoreStale.errorCode() != "REVISION_CONFLICT" {
		t.Fatalf("restore with stale If-Match: status=%d body=%s", restoreStale.status, restoreStale.body)
	}
	restored := h.lifeWrite(csrf, http.MethodPost, "/api/v1/nodes/"+arch+"/restore", nil, "2")
	if restored.status != http.StatusOK {
		t.Fatalf("restore node: status=%d body=%s", restored.status, restored.body)
	}
	nodeView, _ := restored.data()["node"].(map[string]any)
	if nodeView == nil {
		t.Fatalf("restore returned no node: %s", restored.body)
	}
	if nodeView["archived_at"] != nil {
		t.Fatalf("restored node still carries archived_at: %s", restored.body)
	}
	if again := h.lifeWrite(csrf, http.MethodPost, "/api/v1/nodes/"+arch+"/restore", nil, "3"); again.status != http.StatusConflict || again.errorCode() != "CONFLICT" {
		t.Fatalf("restore of a live node: status=%d body=%s", again.status, again.body)
	}
	afterRestore := h.do(http.MethodGet, "/api/v1/nodes", nil, nil)
	if !listHasID(t, afterRestore, "nodes", arch) {
		t.Fatalf("restored node is missing from the default list: %s", afterRestore.body)
	}
}

func TestLifecycleNodeEndpointsAndManagedProfile(t *testing.T) {
	s := newManagedTestSetup(t)

	// The node has one endpoint; pinning makes it the managed connection's
	// connection reference.
	s.pin()
	if _, ok := s.mgr.Profile(s.node); !ok {
		t.Fatal("pin did not register the node with the managed layer")
	}

	added := s.h.mustAddEndpoint(s.csrf, s.node, "ssh:extra-endpoint")
	if added.status != http.StatusCreated {
		t.Fatalf("add endpoint: status=%d body=%s", added.status, added.body)
	}
	extraID := added.data()["endpoint"].(map[string]any)["id"].(string)

	nodeResp := s.h.do(http.MethodGet, "/api/v1/nodes/"+s.node, nil, nil)
	if nodeResp.status != http.StatusOK {
		t.Fatalf("get node: status=%d body=%s", nodeResp.status, nodeResp.body)
	}
	// The managed profile names the connection reference the node was created
	// with; that endpoint is the busy one, the added one is not.
	firstID := ""
	for _, raw := range nodeResp.data()["node"].(map[string]any)["endpoints"].([]any) {
		ep := raw.(map[string]any)
		if ep["connection_ref"] == managedTestConnRef {
			firstID = ep["id"].(string)
		}
	}
	if firstID == "" {
		t.Fatalf("node has no endpoint with connection_ref %s: %s", managedTestConnRef, nodeResp.body)
	}

	// The endpoint the managed profile names cannot be deleted (the extra one
	// can), and the last endpoint can never be deleted.
	busy := s.h.lifeWrite(s.csrf, http.MethodDelete, "/api/v1/nodes/"+s.node+"/endpoints/"+firstID, nil, "")
	if busy.status != http.StatusConflict || busy.errorCode() != "RESOURCE_BUSY" {
		t.Fatalf("delete endpoint referenced by the managed profile: status=%d body=%s", busy.status, busy.body)
	}
	removed := s.h.lifeWrite(s.csrf, http.MethodDelete, "/api/v1/nodes/"+s.node+"/endpoints/"+extraID, nil, "")
	if removed.status != http.StatusOK {
		t.Fatalf("delete extra endpoint: status=%d body=%s", removed.status, removed.body)
	}
	if deleted, _ := removed.data()["deleted"].(bool); !deleted {
		t.Fatalf("delete endpoint did not report deleted: %s", removed.body)
	}
	if got, _ := removed.data()["endpoint_id"].(string); got != extraID {
		t.Fatalf("endpoint_id = %q, want %q", got, extraID)
	}
	remaining := removed.data()["node"].(map[string]any)["endpoints"].([]any)
	if len(remaining) != 1 {
		t.Fatalf("node after endpoint delete has %d endpoints: %s", len(remaining), removed.body)
	}
	last := s.h.lifeWrite(s.csrf, http.MethodDelete, "/api/v1/nodes/"+s.node+"/endpoints/"+firstID, nil, "")
	if last.status != http.StatusConflict || last.errorCode() != "CONFLICT" {
		t.Fatalf("delete last endpoint: status=%d body=%s", last.status, last.body)
	}

	// Rotating the managed profile's credential reference.
	keyResp := s.credentialWrite("/api/v1/managed-credentials/ssh-keys", map[string]any{"name": "rotation-key"})
	if keyResp.status != http.StatusCreated {
		t.Fatalf("create rotation key: status=%d body=%s", keyResp.status, keyResp.body)
	}
	profilePath := "/api/v1/nodes/" + s.node + "/managed-profile"
	noKey := s.h.do(http.MethodPatch, profilePath, map[string]any{"credential_ref": "rotation-key"},
		map[string]string{"Origin": s.h.origin, httpapi.CSRFHeader: s.csrf})
	if noKey.status != http.StatusBadRequest || noKey.errorCode() != "IDEMPOTENCY_KEY_REQUIRED" {
		t.Fatalf("profile rotate without Idempotency-Key: status=%d body=%s", noKey.status, noKey.body)
	}
	missing := s.h.lifeWrite(s.csrf, http.MethodPatch, profilePath, map[string]any{"credential_ref": "not-there"}, "")
	if missing.status != http.StatusUnprocessableEntity || missing.errorCode() != "INVALID_BODY" {
		t.Fatalf("rotate to a missing credential: status=%d body=%s", missing.status, missing.body)
	}
	rotated := s.h.lifeWrite(s.csrf, http.MethodPatch, profilePath, map[string]any{"credential_ref": "rotation-key"}, "")
	if rotated.status != http.StatusOK {
		t.Fatalf("rotate credential: status=%d body=%s", rotated.status, rotated.body)
	}
	prof, _ := rotated.data()["profile"].(map[string]any)
	if prof == nil || prof["credential_ref"] != "rotation-key" {
		t.Fatalf("rotated profile = %v, want credential_ref rotation-key: %s", rotated.data()["profile"], rotated.body)
	}
	view := s.managedView()
	var seen bool
	for _, p := range profilesOf(t, view) {
		if p["node_id"] == s.node {
			seen = true
			if p["credential_ref"] != "rotation-key" {
				t.Fatalf("managed view profile credential_ref = %v, want rotation-key", p["credential_ref"])
			}
		}
	}
	if !seen {
		t.Fatalf("managed view lacks the node profile: %v", view)
	}

	// An unfinished job locks the rotation.
	jobID := s.insertJob("node_provision", "queued", "", "", "", "")
	locked := s.h.lifeWrite(s.csrf, http.MethodPatch, profilePath, map[string]any{"credential_ref": "node-key"}, "")
	if locked.status != http.StatusConflict || locked.errorCode() != "RESOURCE_BUSY" {
		t.Fatalf("rotate while a job is unfinished: status=%d body=%s", locked.status, locked.body)
	}
	now := s.h.clock.Now().UTC().UnixMilli()
	if err := s.h.writeRaw(`UPDATE provision_jobs SET state = 'failed', finished_at = ?, updated_at = ? WHERE id = ?`, now, now, jobID); err != nil {
		t.Fatalf("close job: %v", err)
	}
	back := s.h.lifeWrite(s.csrf, http.MethodPatch, profilePath, map[string]any{"credential_ref": "node-key"}, "")
	if back.status != http.StatusOK {
		t.Fatalf("rotate back after the job ended: status=%d body=%s", back.status, back.body)
	}
	if p, _ := back.data()["profile"].(map[string]any); p == nil || p["credential_ref"] != "node-key" {
		t.Fatalf("profile after rotating back = %v: %s", back.data()["profile"], back.body)
	}
}

func TestLifecycleManagedCredentialRevocation(t *testing.T) {
	s := newManagedTestSetup(t)

	// A managed write without Idempotency-Key is refused.
	noKey := s.h.do(http.MethodDelete, "/api/v1/managed-credentials/ssh-keys/deploy", nil,
		map[string]string{"Origin": s.h.origin, httpapi.CSRFHeader: s.csrf})
	if noKey.status != http.StatusBadRequest || noKey.errorCode() != "IDEMPOTENCY_KEY_REQUIRED" {
		t.Fatalf("delete key without Idempotency-Key: status=%d body=%s", noKey.status, noKey.body)
	}

	// SSH key: create, revoke, gone; a second revoke is 404; the reserved name
	// `agent` is refused.
	if resp := s.credentialWrite("/api/v1/managed-credentials/ssh-keys", map[string]any{"name": "deploy"}); resp.status != http.StatusCreated {
		t.Fatalf("create deploy key: status=%d body=%s", resp.status, resp.body)
	}
	deleted := s.h.lifeWrite(s.csrf, http.MethodDelete, "/api/v1/managed-credentials/ssh-keys/deploy", nil, "")
	if deleted.status != http.StatusOK {
		t.Fatalf("delete deploy key: status=%d body=%s", deleted.status, deleted.body)
	}
	if ok, _ := deleted.data()["deleted"].(bool); !ok {
		t.Fatalf("delete key did not report deleted: %s", deleted.body)
	}
	if got, _ := deleted.data()["name"].(string); got != "deploy" {
		t.Fatalf("deleted key name = %q, want deploy", got)
	}
	keys, err := managedssh.ListKeys(s.dir)
	if err != nil {
		t.Fatalf("list keys: %v", err)
	}
	for _, k := range keys {
		if k.Name == "deploy" {
			t.Fatalf("deleted key is still on disk: %+v", keys)
		}
	}
	again := s.h.lifeWrite(s.csrf, http.MethodDelete, "/api/v1/managed-credentials/ssh-keys/deploy", nil, "")
	if again.status != http.StatusNotFound || again.errorCode() != "NOT_FOUND" {
		t.Fatalf("second delete of the same key: status=%d body=%s", again.status, again.body)
	}
	reserved := s.h.lifeWrite(s.csrf, http.MethodDelete, "/api/v1/managed-credentials/ssh-keys/agent", nil, "")
	if reserved.status != http.StatusUnprocessableEntity || reserved.errorCode() != "INVALID_BODY" {
		t.Fatalf("delete reserved key name: status=%d body=%s", reserved.status, reserved.body)
	}

	// Token: save, revoke, gone; a second revoke is 404.
	if resp := s.credentialWrite("/api/v1/managed-credentials/tokens",
		map[string]any{"name": "github", "username": "bot", "token": "secret-token"}); resp.status != http.StatusCreated {
		t.Fatalf("save token: status=%d body=%s", resp.status, resp.body)
	}
	delTok := s.h.lifeWrite(s.csrf, http.MethodDelete, "/api/v1/managed-credentials/tokens/github", nil, "")
	if delTok.status != http.StatusOK {
		t.Fatalf("delete token: status=%d body=%s", delTok.status, delTok.body)
	}
	if ok, _ := delTok.data()["deleted"].(bool); !ok {
		t.Fatalf("delete token did not report deleted: %s", delTok.body)
	}
	tokens, err := managedssh.ListTokens(s.dir)
	if err != nil {
		t.Fatalf("list tokens: %v", err)
	}
	for _, tok := range tokens {
		if tok.Name == "github" {
			t.Fatalf("deleted token is still on disk: %+v", tokens)
		}
	}
	againTok := s.h.lifeWrite(s.csrf, http.MethodDelete, "/api/v1/managed-credentials/tokens/github", nil, "")
	if againTok.status != http.StatusNotFound || againTok.errorCode() != "NOT_FOUND" {
		t.Fatalf("second delete of the same token: status=%d body=%s", againTok.status, againTok.body)
	}

	// A token an unfinished job names is busy.
	if resp := s.credentialWrite("/api/v1/managed-credentials/tokens",
		map[string]any{"name": "gh2", "username": "bot", "token": "secret-token-2"}); resp.status != http.StatusCreated {
		t.Fatalf("save second token: status=%d body=%s", resp.status, resp.body)
	}
	jobID := insertJobWithCredential(t, s.h, s.node, "gh2")
	busyTok := s.h.lifeWrite(s.csrf, http.MethodDelete, "/api/v1/managed-credentials/tokens/gh2", nil, "")
	if busyTok.status != http.StatusConflict || busyTok.errorCode() != "RESOURCE_BUSY" {
		t.Fatalf("delete token an unfinished job names: status=%d body=%s", busyTok.status, busyTok.body)
	}
	now := s.h.clock.Now().UTC().UnixMilli()
	if err := s.h.writeRaw(`UPDATE provision_jobs SET state = 'failed', error = '测试收尾', finished_at = ?, updated_at = ? WHERE id = ?`, now, now, jobID); err != nil {
		t.Fatalf("close job: %v", err)
	}
	freeTok := s.h.lifeWrite(s.csrf, http.MethodDelete, "/api/v1/managed-credentials/tokens/gh2", nil, "")
	if freeTok.status != http.StatusOK {
		t.Fatalf("delete token after the job ended: status=%d body=%s", freeTok.status, freeTok.body)
	}

	// A key a live node's managed profile names is busy; archiving the node
	// frees it and drops the runtime registration + known_hosts pin.
	s.pin()
	busyKey := s.h.lifeWrite(s.csrf, http.MethodDelete, "/api/v1/managed-credentials/ssh-keys/"+managedTestCredRef, nil, "")
	if busyKey.status != http.StatusConflict || busyKey.errorCode() != "RESOURCE_BUSY" {
		t.Fatalf("delete key a live node profile names: status=%d body=%s", busyKey.status, busyKey.body)
	}

	nodeResp := s.h.do(http.MethodGet, "/api/v1/nodes/"+s.node, nil, nil)
	if nodeResp.status != http.StatusOK {
		t.Fatalf("get node: status=%d body=%s", nodeResp.status, nodeResp.body)
	}
	nodeRev := int64(nodeResp.json["revision"].(float64))
	arch := s.h.lifeWrite(s.csrf, http.MethodDelete, "/api/v1/nodes/"+s.node, nil, fmt.Sprintf("%d", nodeRev))
	if arch.status != http.StatusOK {
		t.Fatalf("archive node: status=%d body=%s", arch.status, arch.body)
	}
	if mode, _ := arch.data()["mode"].(string); mode != "archived" {
		t.Fatalf("node delete mode = %v, want archived: %s", arch.data()["mode"], arch.body)
	}
	if _, ok := s.mgr.Profile(s.node); ok {
		t.Fatal("archiving the node left its runtime registration behind")
	}
	freed := s.h.lifeWrite(s.csrf, http.MethodDelete, "/api/v1/managed-credentials/ssh-keys/"+managedTestCredRef, nil, "")
	if freed.status != http.StatusOK {
		t.Fatalf("delete key after the node was archived: status=%d body=%s", freed.status, freed.body)
	}

	// Restoring the node puts its stored managed connection back into the
	// runtime registry.
	archView := arch.data()["node"].(map[string]any)
	archRev := int64(archView["revision"].(float64))
	restored := s.h.lifeWrite(s.csrf, http.MethodPost, "/api/v1/nodes/"+s.node+"/restore", nil, fmt.Sprintf("%d", archRev))
	if restored.status != http.StatusOK {
		t.Fatalf("restore node: status=%d body=%s", restored.status, restored.body)
	}
	if _, ok := s.mgr.Profile(s.node); !ok {
		t.Fatal("restoring the node did not re-register its managed profile")
	}
}

func TestLifecycleGitHostTrustListAndRemove(t *testing.T) {
	s := newManagedTestSetup(t)

	// List starts enabled with whatever was pinned (possibly nothing).
	initial := s.h.do(http.MethodGet, "/api/v1/git-known-hosts", nil, nil)
	if initial.status != http.StatusOK {
		t.Fatalf("list git known hosts: status=%d body=%s", initial.status, initial.body)
	}
	if enabled, _ := initial.data()["enabled"].(bool); !enabled {
		t.Fatalf("managed service reports git known hosts disabled: %s", initial.body)
	}
	if _, ok := initial.data()["hosts"].([]any); !ok {
		t.Fatalf("hosts is not a list: %s", initial.body)
	}

	// Pin one host through the existing trust call, then see it listed.
	trust := s.h.do(http.MethodPost, "/api/v1/git-known-hosts", map[string]any{
		"host": "127.0.0.1", "port": 2222, "host_key": managedTestHostKey,
	}, s.h.writeHeaders(s.csrf, "trust-"+uuidKey()))
	if trust.status != http.StatusOK {
		t.Fatalf("trust git host: status=%d body=%s", trust.status, trust.body)
	}
	listed := s.h.do(http.MethodGet, "/api/v1/git-known-hosts", nil, nil)
	if listed.status != http.StatusOK {
		t.Fatalf("list git known hosts: status=%d body=%s", listed.status, listed.body)
	}
	var found bool
	for _, raw := range listed.data()["hosts"].([]any) {
		entry, _ := raw.(map[string]any)
		if entry != nil && entry["host"] == "127.0.0.1" && entry["port"] == float64(2222) {
			found = true
			if entry["algorithm"] != "ssh-ed25519" {
				t.Fatalf("host entry algorithm = %v: %s", entry["algorithm"], listed.body)
			}
		}
	}
	if !found {
		t.Fatalf("trusted host is not listed: %s", listed.body)
	}

	// Validation: a bad host is refused; an empty port normalises to 22.
	badHost := s.h.lifeWrite(s.csrf, http.MethodPost, "/api/v1/git-known-hosts/remove",
		map[string]any{"host": "-bad", "port": 0}, "")
	if badHost.status != http.StatusUnprocessableEntity || badHost.errorCode() != "INVALID_BODY" {
		t.Fatalf("remove with an invalid host: status=%d body=%s", badHost.status, badHost.body)
	}
	noMatch := s.h.lifeWrite(s.csrf, http.MethodPost, "/api/v1/git-known-hosts/remove",
		map[string]any{"host": "127.0.0.1", "port": 0, "algorithm": ""}, "")
	if noMatch.status != http.StatusNotFound || noMatch.errorCode() != "NOT_FOUND" {
		t.Fatalf("remove on the default port with nothing pinned: status=%d body=%s", noMatch.status, noMatch.body)
	}

	removed := s.h.lifeWrite(s.csrf, http.MethodPost, "/api/v1/git-known-hosts/remove",
		map[string]any{"host": "127.0.0.1", "port": 2222, "algorithm": "ssh-ed25519"}, "")
	if removed.status != http.StatusOK {
		t.Fatalf("remove pinned host: status=%d body=%s", removed.status, removed.body)
	}
	if n, _ := removed.data()["removed"].(float64); n != 1 {
		t.Fatalf("removed = %v, want 1: %s", removed.data()["removed"], removed.body)
	}
	if removed.data()["host"] != "127.0.0.1" || removed.data()["port"] != float64(2222) {
		t.Fatalf("remove response host/port = %v: %s", removed.data(), removed.body)
	}
	again := s.h.lifeWrite(s.csrf, http.MethodPost, "/api/v1/git-known-hosts/remove",
		map[string]any{"host": "127.0.0.1", "port": 2222, "algorithm": "ssh-ed25519"}, "")
	if again.status != http.StatusNotFound || again.errorCode() != "NOT_FOUND" {
		t.Fatalf("remove the already removed host: status=%d body=%s", again.status, again.body)
	}
}

func TestLifecycleGitKnownHostsDisabledAndReadOnly(t *testing.T) {
	// A build without a managed layer reports disabled with an empty list.
	plain := newHarness(t, nil)
	plain.mustBootstrap()
	view := plain.do(http.MethodGet, "/api/v1/git-known-hosts", nil, nil)
	if view.status != http.StatusOK {
		t.Fatalf("list on a disabled build: status=%d body=%s", view.status, view.body)
	}
	if enabled, _ := view.data()["enabled"].(bool); enabled {
		t.Fatalf("disabled build reports git known hosts enabled: %s", view.body)
	}
	if hosts, ok := view.data()["hosts"].([]any); !ok || len(hosts) != 0 {
		t.Fatalf("disabled build hosts is not an empty list: %s", view.body)
	}

	// A read-only recovery copy answers the same read and refuses the write.
	s := newManagedTestSetup(t)
	_, restoredDir := s.h.backupAndRestore(t)
	ro := newHarnessAt(t, restoredDir, func(cfg *controlConfig) { cfg.ManagedNodes = s.mgr })
	roCsrf := ro.mustBootstrap()
	roView := ro.do(http.MethodGet, "/api/v1/git-known-hosts", nil, nil)
	if roView.status != http.StatusOK {
		t.Fatalf("list on a recovery copy: status=%d body=%s", roView.status, roView.body)
	}
	if enabled, _ := roView.data()["enabled"].(bool); enabled {
		t.Fatalf("recovery copy reports git known hosts enabled: %s", roView.body)
	}
	if hosts, ok := roView.data()["hosts"].([]any); !ok || len(hosts) != 0 {
		t.Fatalf("recovery copy hosts is not an empty list: %s", roView.body)
	}
	roWrite := ro.lifeWrite(roCsrf, http.MethodPost, "/api/v1/git-known-hosts/remove",
		map[string]any{"host": "127.0.0.1", "port": 2222}, "")
	if roWrite.status != http.StatusForbidden || roWrite.errorCode() != "RECOVERY_READ_ONLY" {
		t.Fatalf("remove on a recovery copy: status=%d body=%s", roWrite.status, roWrite.body)
	}
}

func TestLifecycleProjectDeleteArchiveRestore(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()

	// An empty project is deleted for real.
	empty := projectID(t, h.createProject(csrf, "life-empty-"+uuidKey(), "空项目"))
	noMatch := h.lifeWrite(csrf, http.MethodDelete, "/api/v1/projects/"+empty, nil, "")
	if noMatch.status != http.StatusPreconditionRequired || noMatch.errorCode() != "PRECONDITION_REQUIRED" {
		t.Fatalf("project delete without If-Match: status=%d body=%s", noMatch.status, noMatch.body)
	}
	stale := h.lifeWrite(csrf, http.MethodDelete, "/api/v1/projects/"+empty, nil, "99")
	if stale.status != http.StatusPreconditionFailed || stale.errorCode() != "REVISION_CONFLICT" {
		t.Fatalf("project delete with stale If-Match: status=%d body=%s", stale.status, stale.body)
	}
	deleted := h.lifeWrite(csrf, http.MethodDelete, "/api/v1/projects/"+empty, nil, "1")
	if deleted.status != http.StatusOK || deleted.data()["mode"] != "deleted" {
		t.Fatalf("project delete: status=%d body=%s", deleted.status, deleted.body)
	}
	if deleted.data()["project_id"] != empty {
		t.Fatalf("project_id = %v, want %s", deleted.data()["project_id"], empty)
	}
	if got := h.do(http.MethodGet, "/api/v1/projects/"+empty, nil, nil); got.status != http.StatusNotFound {
		t.Fatalf("deleted project is still readable: status=%d body=%s", got.status, got.body)
	}
	if list := h.do(http.MethodGet, "/api/v1/projects", nil, nil); listHasID(t, list, "projects", empty) {
		t.Fatalf("deleted project is still listed: %s", list.body)
	}

	// A project with a child is archived; the listing honours include_archived.
	withChild := projectID(t, h.createProject(csrf, "life-keep-"+uuidKey(), "有子项项目"))
	if _, _ = h.mustCreateMaterial(csrf, withChild, "约定", "normal", "内容"); true {
	}
	archived := h.lifeWrite(csrf, http.MethodDelete, "/api/v1/projects/"+withChild, nil, "1")
	if archived.status != http.StatusOK || archived.data()["mode"] != "archived" {
		t.Fatalf("project archive: status=%d body=%s", archived.status, archived.body)
	}
	projView, _ := archived.data()["project"].(map[string]any)
	if projView == nil || projView["archived_at"] == nil {
		t.Fatalf("archived project view lacks archived_at: %s", archived.body)
	}
	if list := h.do(http.MethodGet, "/api/v1/projects", nil, nil); listHasID(t, list, "projects", withChild) {
		t.Fatalf("default project list shows an archived project: %s", list.body)
	}
	if list := h.do(http.MethodGet, "/api/v1/projects?include_archived=1", nil, nil); !listHasID(t, list, "projects", withChild) {
		t.Fatalf("include_archived project list misses the archived project: %s", list.body)
	}

	restoreNoMatch := h.lifeWrite(csrf, http.MethodPost, "/api/v1/projects/"+withChild+"/restore", nil, "")
	if restoreNoMatch.status != http.StatusPreconditionRequired {
		t.Fatalf("project restore without If-Match: status=%d body=%s", restoreNoMatch.status, restoreNoMatch.body)
	}
	restored := h.lifeWrite(csrf, http.MethodPost, "/api/v1/projects/"+withChild+"/restore", nil, "2")
	if restored.status != http.StatusOK {
		t.Fatalf("project restore: status=%d body=%s", restored.status, restored.body)
	}
	if p, _ := restored.data()["project"].(map[string]any); p == nil || p["archived_at"] != nil {
		t.Fatalf("restored project view = %v: %s", restored.data()["project"], restored.body)
	}
	if list := h.do(http.MethodGet, "/api/v1/projects", nil, nil); !listHasID(t, list, "projects", withChild) {
		t.Fatalf("restored project missing from the default list: %s", list.body)
	}
	if again := h.lifeWrite(csrf, http.MethodPost, "/api/v1/projects/"+withChild+"/restore", nil, "3"); again.status != http.StatusConflict {
		t.Fatalf("restore of a live project: status=%d body=%s", again.status, again.body)
	}
}

func TestLifecycleRepositoryUpdateDeleteRestoreAndAlias(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	project := projectID(t, h.createProject(csrf, "life-repo-"+uuidKey(), "仓库项目"))
	repo := h.mustCreateRepo(csrf, project, "backend")
	repoPath := "/api/v1/projects/" + project + "/repositories/" + repo

	// PATCH: revision preconditions, edit, clear baseline, duplicate key.
	noMatch := h.lifeWrite(csrf, http.MethodPatch, repoPath, map[string]any{"logical_key": "core"}, "")
	if noMatch.status != http.StatusPreconditionRequired || noMatch.errorCode() != "PRECONDITION_REQUIRED" {
		t.Fatalf("repo PATCH without If-Match: status=%d body=%s", noMatch.status, noMatch.body)
	}
	stale := h.lifeWrite(csrf, http.MethodPatch, repoPath, map[string]any{"logical_key": "core"}, "99")
	if stale.status != http.StatusPreconditionFailed || stale.errorCode() != "REVISION_CONFLICT" {
		t.Fatalf("repo PATCH with stale If-Match: status=%d body=%s", stale.status, stale.body)
	}
	emptyKey := h.lifeWrite(csrf, http.MethodPatch, repoPath, map[string]any{"logical_key": "  "}, "1")
	if emptyKey.status != http.StatusUnprocessableEntity || emptyKey.errorCode() != "INVALID_BODY" {
		t.Fatalf("repo PATCH with empty logical_key: status=%d body=%s", emptyKey.status, emptyKey.body)
	}
	baseline := strings.Repeat("a", 40)
	patched := h.lifeWrite(csrf, http.MethodPatch, repoPath,
		map[string]any{"logical_key": "core", "default_baseline": baseline}, "1")
	if patched.status != http.StatusOK {
		t.Fatalf("repo PATCH: status=%d body=%s", patched.status, patched.body)
	}
	rv, _ := patched.data()["repository"].(map[string]any)
	if rv == nil || rv["logical_key"] != "core" || rv["default_baseline"] != baseline {
		t.Fatalf("patched repository = %v: %s", patched.data()["repository"], patched.body)
	}
	if rev, _ := rv["revision"].(float64); rev != 2 {
		t.Fatalf("patched repository revision = %v, want 2", rv["revision"])
	}
	cleared := h.lifeWrite(csrf, http.MethodPatch, repoPath,
		map[string]any{"logical_key": "core", "default_baseline": ""}, "2")
	if cleared.status != http.StatusOK {
		t.Fatalf("repo PATCH clearing baseline: status=%d body=%s", cleared.status, cleared.body)
	}
	cv := cleared.data()["repository"].(map[string]any)
	if cv["default_baseline"] != nil || cv["revision"] != float64(3) {
		t.Fatalf("cleared repository = %v: %s", cv, cleared.body)
	}
	other := h.mustCreateRepo(csrf, project, "api")
	dup := h.lifeWrite(csrf, http.MethodPatch, "/api/v1/projects/"+project+"/repositories/"+other,
		map[string]any{"logical_key": "core"}, "1")
	if dup.status != http.StatusConflict || dup.errorCode() != "CONFLICT" {
		t.Fatalf("repo PATCH to a taken key: status=%d body=%s", dup.status, dup.body)
	}

	// Alias delete: 200 once, 404 afterwards.
	aliasResp := h.lifeWrite(csrf, http.MethodPost, repoPath+"/aliases",
		map[string]any{"trusted_remote": "git@example.invalid:luwu/core.git"}, "")
	if aliasResp.status != http.StatusCreated {
		t.Fatalf("create alias: status=%d body=%s", aliasResp.status, aliasResp.body)
	}
	aliasID := aliasResp.data()["alias"].(map[string]any)["id"].(string)
	delAlias := h.lifeWrite(csrf, http.MethodDelete, repoPath+"/aliases/"+aliasID, nil, "")
	if delAlias.status != http.StatusOK {
		t.Fatalf("delete alias: status=%d body=%s", delAlias.status, delAlias.body)
	}
	if ok, _ := delAlias.data()["deleted"].(bool); !ok || delAlias.data()["alias_id"] != aliasID {
		t.Fatalf("delete alias response = %v: %s", delAlias.data(), delAlias.body)
	}
	if again := h.lifeWrite(csrf, http.MethodDelete, repoPath+"/aliases/"+aliasID, nil, ""); again.status != http.StatusNotFound {
		t.Fatalf("delete alias again: status=%d body=%s", again.status, again.body)
	}

	// A repository nothing references is deleted for real.
	noMatchDel := h.lifeWrite(csrf, http.MethodDelete, repoPath, nil, "")
	if noMatchDel.status != http.StatusPreconditionRequired {
		t.Fatalf("repo DELETE without If-Match: status=%d body=%s", noMatchDel.status, noMatchDel.body)
	}
	deleted := h.lifeWrite(csrf, http.MethodDelete, repoPath, nil, "3")
	if deleted.status != http.StatusOK || deleted.data()["mode"] != "deleted" {
		t.Fatalf("repo DELETE: status=%d body=%s", deleted.status, deleted.body)
	}
	if deleted.data()["repository_id"] != repo {
		t.Fatalf("repository_id = %v, want %s", deleted.data()["repository_id"], repo)
	}
	if list := h.do(http.MethodGet, "/api/v1/projects/"+project+"/repositories", nil, nil); listHasID(t, list, "repositories", repo) {
		t.Fatalf("deleted repository is still listed: %s", list.body)
	}
}

// insertFinishedJob writes a finished provision job row naming one repository,
// so a repository has history and is archived instead of deleted.
func insertFinishedJob(t *testing.T, h *harness, nodeID, projectID, repoID string) string {
	t.Helper()
	id := "job-" + uuidKey()
	now := h.clock.Now().UTC().UnixMilli()
	err := h.writeRaw(`INSERT INTO provision_jobs
	   (id, kind, node_id, project_id, repo_id, state, error, head, dirty, binding_id,
	    path, remote, ref, oid, credential_ref, packages_json, request_digest,
	    retry_of, created_by, created_at, started_at, finished_at, updated_at)
	 VALUES (?, 'repo_distribution', ?, ?, ?, 'failed', '', NULL, NULL, NULL,
	         '/srv/backend', 'git@example.invalid:luwu/backend.git', 'main', '', '', '[]', ?, NULL, NULL, ?, NULL, ?, ?)`,
		id, nodeID, projectID, repoID, "digest-"+id, now, now, now)
	if err != nil {
		t.Fatalf("insert provision job: %v", err)
	}
	return id
}

// insertJobWithCredential writes one queued node assembly job whose request
// names a credential reference, so a test can observe the credential-in-use
// guard without waiting on a worker.
func insertJobWithCredential(t *testing.T, h *harness, nodeID, credentialRef string) string {
	t.Helper()
	id := "job-" + uuidKey()
	now := h.clock.Now().UTC().UnixMilli()
	err := h.writeRaw(`INSERT INTO provision_jobs
	   (id, kind, node_id, project_id, repo_id, state, error, head, dirty, binding_id,
	    path, remote, ref, oid, credential_ref, packages_json, request_digest,
	    retry_of, created_by, created_at, started_at, finished_at, updated_at)
	 VALUES (?, 'node_provision', ?, NULL, NULL, 'queued', '', NULL, NULL, NULL,
	         '', '', '', '', ?, '["hc"]', ?, NULL, NULL, ?, NULL, NULL, ?)`,
		id, nodeID, credentialRef, "digest-"+id, now, now)
	if err != nil {
		t.Fatalf("insert provision job: %v", err)
	}
	return id
}

func TestLifecycleRepositoryArchiveRestore(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	root := t.TempDir()
	node := h.mustCreateNode(csrf, "历史节点", root, "ssh:repo-history")
	project := projectID(t, h.createProject(csrf, "life-repo-arch-"+uuidKey(), "仓库归档项目"))
	repo := h.mustCreateRepo(csrf, project, "backend")
	insertFinishedJob(t, h, node, project, repo)

	archived := h.lifeWrite(csrf, http.MethodDelete, "/api/v1/projects/"+project+"/repositories/"+repo, nil, "1")
	if archived.status != http.StatusOK || archived.data()["mode"] != "archived" {
		t.Fatalf("repository archive: status=%d body=%s", archived.status, archived.body)
	}
	rv, _ := archived.data()["repository"].(map[string]any)
	if rv == nil || rv["archived_at"] == nil || rv["logical_key"] != "backend" {
		t.Fatalf("archived repository view = %v: %s", archived.data()["repository"], archived.body)
	}
	if list := h.do(http.MethodGet, "/api/v1/projects/"+project+"/repositories", nil, nil); listHasID(t, list, "repositories", repo) {
		t.Fatalf("default repository list shows an archived repository: %s", list.body)
	}
	all := h.do(http.MethodGet, "/api/v1/projects/"+project+"/repositories?include_archived=1", nil, nil)
	if !listHasID(t, all, "repositories", repo) {
		t.Fatalf("include_archived repository list misses the archived repository: %s", all.body)
	}

	// A new repository may take the freed logical key while the old one waits.
	twin := h.mustCreateRepo(csrf, project, "backend")
	if twin == repo {
		t.Fatal("new repository reused the archived id")
	}

	restoreNoMatch := h.lifeWrite(csrf, http.MethodPost, "/api/v1/projects/"+project+"/repositories/"+repo+"/restore", nil, "")
	if restoreNoMatch.status != http.StatusPreconditionRequired {
		t.Fatalf("repository restore without If-Match: status=%d body=%s", restoreNoMatch.status, restoreNoMatch.body)
	}
	// The twin took the key, so the restore is refused until it is gone.
	blocked := h.lifeWrite(csrf, http.MethodPost, "/api/v1/projects/"+project+"/repositories/"+repo+"/restore", nil, "2")
	if blocked.status != http.StatusConflict || blocked.errorCode() != "CONFLICT" {
		t.Fatalf("repository restore while the key is taken: status=%d body=%s", blocked.status, blocked.body)
	}
	if del := h.lifeWrite(csrf, http.MethodDelete, "/api/v1/projects/"+project+"/repositories/"+twin, nil, "1"); del.status != http.StatusOK || del.data()["mode"] != "deleted" {
		t.Fatalf("delete the twin repository: status=%d body=%s", del.status, del.body)
	}
	restored := h.lifeWrite(csrf, http.MethodPost, "/api/v1/projects/"+project+"/repositories/"+repo+"/restore", nil, "2")
	if restored.status != http.StatusOK {
		t.Fatalf("repository restore: status=%d body=%s", restored.status, restored.body)
	}
	if rv, _ := restored.data()["repository"].(map[string]any); rv == nil || rv["archived_at"] != nil || rv["logical_key"] != "backend" {
		t.Fatalf("restored repository = %v: %s", restored.data()["repository"], restored.body)
	}
	if list := h.do(http.MethodGet, "/api/v1/projects/"+project+"/repositories", nil, nil); !listHasID(t, list, "repositories", repo) {
		t.Fatalf("restored repository missing from the default list: %s", list.body)
	}
}

func TestLifecycleBindingLifecycleAndRevival(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	root := t.TempDir()
	node := h.mustCreateNode(csrf, "绑定节点", root, "ssh:bind-node")
	project := projectID(t, h.createProject(csrf, "life-bind-"+uuidKey(), "绑定项目"))
	repo := h.mustCreateRepo(csrf, project, "backend")
	appPath := filepath.Join(root, "app")

	created := h.mustCreateBinding(csrf, project, repo, node, appPath)
	if created.status != http.StatusCreated {
		t.Fatalf("create binding: status=%d body=%s", created.status, created.body)
	}
	view := created.data()["binding"].(map[string]any)
	bindingID := view["id"].(string)

	// PATCH path: preconditions, allowed root, success returns the binding to
	// pending with the new canonical path.
	pathURL := "/api/v1/bindings/" + bindingID
	noMatch := h.lifeWrite(csrf, http.MethodPatch, pathURL, map[string]any{"path": filepath.Join(root, "app2")}, "")
	if noMatch.status != http.StatusPreconditionRequired {
		t.Fatalf("binding PATCH without If-Match: status=%d body=%s", noMatch.status, noMatch.body)
	}
	stale := h.lifeWrite(csrf, http.MethodPatch, pathURL, map[string]any{"path": filepath.Join(root, "app2")}, "99")
	if stale.status != http.StatusPreconditionFailed || stale.errorCode() != "REVISION_CONFLICT" {
		t.Fatalf("binding PATCH with stale If-Match: status=%d body=%s", stale.status, stale.body)
	}
	outside := h.lifeWrite(csrf, http.MethodPatch, pathURL, map[string]any{"path": "/etc/evil"}, "1")
	if outside.status != http.StatusUnprocessableEntity || outside.errorCode() != "INVALID_PATH" {
		t.Fatalf("binding PATCH outside the allowed root: status=%d body=%s", outside.status, outside.body)
	}
	app2 := filepath.Join(root, "app2")
	moved := h.lifeWrite(csrf, http.MethodPatch, pathURL, map[string]any{"path": app2}, "1")
	if moved.status != http.StatusOK {
		t.Fatalf("binding PATCH: status=%d body=%s", moved.status, moved.body)
	}
	mv := moved.data()["binding"].(map[string]any)
	if mv["canonical_path"] != app2 || mv["state"] != "pending" || mv["revision"] != float64(2) {
		t.Fatalf("moved binding = %v: %s", mv, moved.body)
	}

	// Give the binding history (an assignment names it) so a delete archives it.
	matID, _ := h.mustCreateMaterial(csrf, project, "约定", "normal", "内容")
	botID := h.mustCreateBot(csrf, project, "后端 Bot", botConfig(map[string]bool{matID: true}, 8192))
	taskID := h.mustCreateTask(csrf, project, "绑定任务", []map[string]any{
		{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test", "input_kind": "code"},
	})
	assignmentID := h.mustCreateAssignment(csrf, taskID, botID, bindingID, nil)
	if assignmentID == "" {
		t.Fatal("no assignment was created for the binding")
	}

	delNoMatch := h.lifeWrite(csrf, http.MethodDelete, pathURL, nil, "")
	if delNoMatch.status != http.StatusPreconditionRequired {
		t.Fatalf("binding DELETE without If-Match: status=%d body=%s", delNoMatch.status, delNoMatch.body)
	}
	archived := h.lifeWrite(csrf, http.MethodDelete, pathURL, nil, "2")
	if archived.status != http.StatusOK || archived.data()["mode"] != "archived" {
		t.Fatalf("binding archive: status=%d body=%s", archived.status, archived.body)
	}
	av, _ := archived.data()["binding"].(map[string]any)
	if av == nil || av["archived_at"] == nil || av["canonical_path"] != app2 {
		t.Fatalf("archived binding view = %v: %s", archived.data()["binding"], archived.body)
	}
	if list := h.do(http.MethodGet, "/api/v1/projects/"+project+"/bindings", nil, nil); listHasID(t, list, "bindings", bindingID) {
		t.Fatalf("default binding list shows an archived binding: %s", list.body)
	}
	if list := h.do(http.MethodGet, "/api/v1/projects/"+project+"/bindings?include_archived=1", nil, nil); !listHasID(t, list, "bindings", bindingID) {
		t.Fatalf("include_archived binding list misses the archived binding: %s", list.body)
	}

	// Restore through the dedicated route: back under the original path key.
	restoreNoMatch := h.lifeWrite(csrf, http.MethodPost, pathURL+"/restore", nil, "")
	if restoreNoMatch.status != http.StatusPreconditionRequired {
		t.Fatalf("binding restore without If-Match: status=%d body=%s", restoreNoMatch.status, restoreNoMatch.body)
	}
	restored := h.lifeWrite(csrf, http.MethodPost, pathURL+"/restore", nil, "3")
	if restored.status != http.StatusOK {
		t.Fatalf("binding restore: status=%d body=%s", restored.status, restored.body)
	}
	if rv := restored.data()["binding"].(map[string]any); rv["archived_at"] != nil || rv["canonical_path"] != app2 {
		t.Fatalf("restored binding = %v: %s", rv, restored.body)
	}

	// Archive again and re-create the same (project, repo, node) slot: the
	// archived binding is revived in place instead of colliding with the slot.
	reArchived := h.lifeWrite(csrf, http.MethodDelete, pathURL, nil, "4")
	if reArchived.status != http.StatusOK || reArchived.data()["mode"] != "archived" {
		t.Fatalf("binding archive again: status=%d body=%s", reArchived.status, reArchived.body)
	}
	revived := h.mustCreateBinding(csrf, project, repo, node, appPath)
	if revived.status != http.StatusCreated {
		t.Fatalf("re-create binding in the same slot: status=%d body=%s", revived.status, revived.body)
	}
	rv := revived.data()["binding"].(map[string]any)
	if rv["id"] != bindingID {
		t.Fatalf("revived binding id = %v, want the archived %s: %s", rv["id"], bindingID, revived.body)
	}
	if rv["archived_at"] != nil || rv["state"] != "confirmed" || rv["canonical_path"] != appPath {
		t.Fatalf("revived binding = %v: %s", rv, revived.body)
	}
	list := h.do(http.MethodGet, "/api/v1/projects/"+project+"/bindings", nil, nil)
	var count int
	for _, raw := range list.data()["bindings"].([]any) {
		if b, _ := raw.(map[string]any); b != nil && b["id"] == bindingID {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("revived binding appears %d times in the live list: %s", count, list.body)
	}

	// The same directory can be bound to a different repository once the old
	// binding is archived: its path key moved aside.
	if arch := h.lifeWrite(csrf, http.MethodDelete, pathURL, nil, fmt.Sprint(int(rv["revision"].(float64)))); arch.status != http.StatusOK {
		t.Fatalf("archive revived binding: status=%d body=%s", arch.status, arch.body)
	}
	repo2 := h.mustCreateRepo(csrf, project, "frontend")
	other := h.mustCreateBinding(csrf, project, repo2, node, appPath)
	if other.status != http.StatusCreated {
		t.Fatalf("bind another repository at the freed directory: status=%d body=%s", other.status, other.body)
	}
	if oid := other.data()["binding"].(map[string]any)["id"]; oid == bindingID {
		t.Fatalf("another repository reused the archived binding id: %s", other.body)
	}
}

func TestLifecycleBotRenameArchiveRestore(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	project := projectID(t, h.createProject(csrf, "life-bot-"+uuidKey(), "Bot 项目"))
	bot := h.mustCreateBot(csrf, project, "coder", botConfig(map[string]bool{}, 8192))
	botURL := "/api/v1/bots/" + bot
	created := h.do(http.MethodGet, botURL, nil, nil)
	if created.status != http.StatusOK {
		t.Fatalf("get bot: status=%d body=%s", created.status, created.body)
	}
	base := int64(created.json["revision"].(float64))

	// Name-only PATCH keeps the other metadata and bumps the revision by one.
	renamed := h.lifeWrite(csrf, http.MethodPatch, botURL, map[string]any{"name": "coder-2"}, fmt.Sprintf("%d", base))
	if renamed.status != http.StatusOK {
		t.Fatalf("rename bot: status=%d body=%s", renamed.status, renamed.body)
	}
	bv := renamed.data()["bot"].(map[string]any)
	if bv["name"] != "coder-2" || bv["enabled"] != true || bv["max_concurrency"] != float64(2) || bv["revision"] != float64(base+1) {
		t.Fatalf("renamed bot = %v: %s", bv, renamed.body)
	}
	// Name plus enabled/max_concurrency in one request: every field lands and
	// none undoes another.
	combined := h.lifeWrite(csrf, http.MethodPatch, botURL,
		map[string]any{"name": "coder-3", "enabled": false, "max_concurrency": 3}, fmt.Sprintf("%d", base+1))
	if combined.status != http.StatusOK {
		t.Fatalf("rename + update bot: status=%d body=%s", combined.status, combined.body)
	}
	cv := combined.data()["bot"].(map[string]any)
	if cv["name"] != "coder-3" || cv["enabled"] != false || cv["max_concurrency"] != float64(3) || cv["revision"] != float64(base+4) {
		t.Fatalf("combined bot update = %v: %s", cv, combined.body)
	}
	// An empty body is still refused, and so is a name another bot carries.
	empty := h.lifeWrite(csrf, http.MethodPatch, botURL, map[string]any{}, fmt.Sprintf("%d", base+4))
	if empty.status != http.StatusUnprocessableEntity || empty.errorCode() != "INVALID_BODY" {
		t.Fatalf("empty bot PATCH: status=%d body=%s", empty.status, empty.body)
	}
	if blank := h.lifeWrite(csrf, http.MethodPatch, botURL, map[string]any{"name": "  "}, fmt.Sprintf("%d", base+4)); blank.status != http.StatusUnprocessableEntity {
		t.Fatalf("blank bot name: status=%d body=%s", blank.status, blank.body)
	}
	other := h.mustCreateBot(csrf, project, "other", botConfig(map[string]bool{}, 4096))
	dup := h.lifeWrite(csrf, http.MethodPatch, botURL, map[string]any{"name": "other"}, fmt.Sprintf("%d", base+4))
	if dup.status != http.StatusConflict || dup.errorCode() != "CONFLICT" {
		t.Fatalf("rename bot to a taken name: status=%d body=%s", dup.status, dup.body)
	}
	_ = other

	// Archive: the bot is disabled, its name moves aside, the view shows the
	// original name and archived_at.
	archNoMatch := h.lifeWrite(csrf, http.MethodDelete, botURL, nil, "")
	if archNoMatch.status != http.StatusPreconditionRequired {
		t.Fatalf("bot DELETE without If-Match: status=%d body=%s", archNoMatch.status, archNoMatch.body)
	}
	archived := h.lifeWrite(csrf, http.MethodDelete, botURL, nil, fmt.Sprintf("%d", base+4))
	if archived.status != http.StatusOK || archived.data()["mode"] != "archived" {
		t.Fatalf("bot archive: status=%d body=%s", archived.status, archived.body)
	}
	if archived.data()["bot_id"] != bot {
		t.Fatalf("bot_id = %v, want %s", archived.data()["bot_id"], bot)
	}
	abv := archived.data()["bot"].(map[string]any)
	if abv["archived_at"] == nil || abv["name"] != "coder-3" || abv["enabled"] != false {
		t.Fatalf("archived bot view = %v: %s", abv, archived.body)
	}
	if list := h.do(http.MethodGet, "/api/v1/projects/"+project+"/bots", nil, nil); listHasID(t, list, "bots", bot) {
		t.Fatalf("default bot list shows an archived bot: %s", list.body)
	}
	if list := h.do(http.MethodGet, "/api/v1/projects/"+project+"/bots?include_archived=1", nil, nil); !listHasID(t, list, "bots", bot) {
		t.Fatalf("include_archived bot list misses the archived bot: %s", list.body)
	}

	// The freed name can be taken by a new bot; that blocks the restore.
	replacement := h.mustCreateBot(csrf, project, "coder-3", botConfig(map[string]bool{}, 4096))
	archRev := int(abv["revision"].(float64))
	blocked := h.lifeWrite(csrf, http.MethodPost, botURL+"/restore", nil, fmt.Sprintf("%d", archRev))
	if blocked.status != http.StatusConflict || blocked.errorCode() != "CONFLICT" {
		t.Fatalf("bot restore while the name is taken: status=%d body=%s", blocked.status, blocked.body)
	}
	repGet := h.do(http.MethodGet, "/api/v1/bots/"+replacement, nil, nil)
	if repGet.status != http.StatusOK {
		t.Fatalf("get replacement bot: status=%d body=%s", repGet.status, repGet.body)
	}
	if del := h.lifeWrite(csrf, http.MethodDelete, "/api/v1/bots/"+replacement, nil,
		fmt.Sprintf("%d", int64(repGet.json["revision"].(float64)))); del.status != http.StatusOK {
		t.Fatalf("archive replacement bot: status=%d body=%s", del.status, del.body)
	}
	restored := h.lifeWrite(csrf, http.MethodPost, botURL+"/restore", nil, fmt.Sprintf("%d", archRev))
	if restored.status != http.StatusOK {
		t.Fatalf("bot restore: status=%d body=%s", restored.status, restored.body)
	}
	rbv := restored.data()["bot"].(map[string]any)
	if rbv["name"] != "coder-3" || rbv["archived_at"] != nil || rbv["enabled"] != false {
		t.Fatalf("restored bot = %v: %s", rbv, restored.body)
	}
}

func TestLifecycleMaterialLifecycle(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	project := projectID(t, h.createProject(csrf, "life-mat-"+uuidKey(), "材料项目"))
	matID, _ := h.mustCreateMaterial(csrf, project, "规格", "normal", "第一版内容")
	matURL := "/api/v1/materials/" + matID

	// Edit name and source_ref.
	patched := h.do(http.MethodPatch, matURL, map[string]any{"name": "规格v2", "source_ref": "docs/v2.md"},
		h.writeHeaders(csrf, "mat-patch-"+uuidKey()))
	if patched.status != http.StatusOK {
		t.Fatalf("material PATCH: status=%d body=%s", patched.status, patched.body)
	}
	mv := patched.data()["material"].(map[string]any)
	if mv["name"] != "规格v2" || mv["source_ref"] != "docs/v2.md" {
		t.Fatalf("patched material = %v: %s", mv, patched.body)
	}
	blank := h.do(http.MethodPatch, matURL, map[string]any{"name": " "}, h.writeHeaders(csrf, "mat-patch-"+uuidKey()))
	if blank.status != http.StatusUnprocessableEntity || blank.errorCode() != "INVALID_BODY" {
		t.Fatalf("material PATCH with a blank name: status=%d body=%s", blank.status, blank.body)
	}

	// Archive, list with include_archived, restore.
	archived := h.lifeWrite(csrf, http.MethodDelete, matURL, nil, "")
	if archived.status != http.StatusOK || archived.data()["mode"] != "archived" {
		t.Fatalf("material archive: status=%d body=%s", archived.status, archived.body)
	}
	if archived.data()["material_id"] != matID {
		t.Fatalf("material_id = %v, want %s", archived.data()["material_id"], matID)
	}
	av := archived.data()["material"].(map[string]any)
	if av["archived_at"] == nil || av["name"] != "规格v2" {
		t.Fatalf("archived material view = %v: %s", av, archived.body)
	}
	if list := h.do(http.MethodGet, "/api/v1/projects/"+project+"/materials", nil, nil); listHasID(t, list, "materials", matID) {
		t.Fatalf("default material list shows an archived material: %s", list.body)
	}
	if list := h.do(http.MethodGet, "/api/v1/projects/"+project+"/materials?include_archived=1", nil, nil); !listHasID(t, list, "materials", matID) {
		t.Fatalf("include_archived material list misses the archived material: %s", list.body)
	}
	restored := h.lifeWrite(csrf, http.MethodPost, matURL+"/restore", nil, "")
	if restored.status != http.StatusOK {
		t.Fatalf("material restore: status=%d body=%s", restored.status, restored.body)
	}
	if rv := restored.data()["material"].(map[string]any); rv["archived_at"] != nil || rv["name"] != "规格v2" {
		t.Fatalf("restored material = %v: %s", rv, restored.body)
	}
	if again := h.lifeWrite(csrf, http.MethodPost, matURL+"/restore", nil, ""); again.status != http.StatusConflict {
		t.Fatalf("restore of a live material: status=%d body=%s", again.status, again.body)
	}

	// The archived name is free for a new material; that blocks the old restore.
	if arch := h.lifeWrite(csrf, http.MethodDelete, matURL, nil, ""); arch.status != http.StatusOK {
		t.Fatalf("archive again: status=%d body=%s", arch.status, arch.body)
	}
	if _, _ = h.mustCreateMaterial(csrf, project, "规格v2", "normal", "新内容"); true {
	}
	blocked := h.lifeWrite(csrf, http.MethodPost, matURL+"/restore", nil, "")
	if blocked.status != http.StatusConflict || blocked.errorCode() != "CONFLICT" {
		t.Fatalf("material restore while the name is taken: status=%d body=%s", blocked.status, blocked.body)
	}
}

func TestLifecycleTaskArchiveRestoreAndAssignmentRetire(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	project := projectID(t, h.createProject(csrf, "life-task-"+uuidKey(), "任务项目"))
	items := []map[string]any{
		{"stable_key": "test", "text": "接口测试通过", "verification_method": "automated_test", "input_kind": "code"},
	}
	taskID := h.mustCreateTask(csrf, project, "生命周期任务", items)
	taskURL := "/api/v1/tasks/" + taskID
	before := h.do(http.MethodGet, taskURL, nil, nil)
	if before.status != http.StatusOK {
		t.Fatalf("get task: status=%d body=%s", before.status, before.body)
	}
	stateBefore := before.data()["task"].(map[string]any)["state"]
	revBefore := int64(before.json["revision"].(float64))

	// Archive: revision precondition, state becomes archived.
	noMatch := h.lifeWrite(csrf, http.MethodPost, taskURL+"/archive", map[string]any{}, "")
	if noMatch.status != http.StatusPreconditionRequired {
		t.Fatalf("task archive without If-Match: status=%d body=%s", noMatch.status, noMatch.body)
	}
	stale := h.lifeWrite(csrf, http.MethodPost, taskURL+"/archive", map[string]any{}, "999")
	if stale.status != http.StatusPreconditionFailed || stale.errorCode() != "REVISION_CONFLICT" {
		t.Fatalf("task archive with stale If-Match: status=%d body=%s", stale.status, stale.body)
	}
	archived := h.lifeWrite(csrf, http.MethodPost, taskURL+"/archive",
		map[string]any{}, fmt.Sprintf("%d", revBefore))
	if archived.status != http.StatusOK {
		t.Fatalf("task archive: status=%d body=%s", archived.status, archived.body)
	}
	av := archived.data()["task"].(map[string]any)
	if av["state"] != "archived" || av["archived_at"] == nil {
		t.Fatalf("archived task view = %v: %s", av, archived.body)
	}
	archRev := int64(av["revision"].(float64))
	if archRev != revBefore+1 {
		t.Fatalf("archived task revision = %d, want %d", archRev, revBefore+1)
	}

	// Restore puts the previous state back.
	restoreNoMatch := h.lifeWrite(csrf, http.MethodPost, taskURL+"/restore", map[string]any{}, "")
	if restoreNoMatch.status != http.StatusPreconditionRequired {
		t.Fatalf("task restore without If-Match: status=%d body=%s", restoreNoMatch.status, restoreNoMatch.body)
	}
	restored := h.lifeWrite(csrf, http.MethodPost, taskURL+"/restore",
		map[string]any{}, fmt.Sprintf("%d", archRev))
	if restored.status != http.StatusOK {
		t.Fatalf("task restore: status=%d body=%s", restored.status, restored.body)
	}
	rv := restored.data()["task"].(map[string]any)
	if rv["state"] != stateBefore || rv["archived_at"] != nil {
		t.Fatalf("restored task = %v, want state %v: %s", rv, stateBefore, restored.body)
	}
	if again := h.lifeWrite(csrf, http.MethodPost, taskURL+"/restore",
		map[string]any{}, fmt.Sprintf("%d", int64(rv["revision"].(float64)))); again.status != http.StatusConflict {
		t.Fatalf("restore of a live task: status=%d body=%s", again.status, again.body)
	}

	// Retiring an assignment: revision precondition, then retired once.
	botID := h.mustCreateBot(csrf, project, "任务 Bot", botConfig(map[string]bool{}, 4096))
	assignmentID := h.mustCreateAssignment(csrf, taskID, botID, "", nil)
	asgURL := "/api/v1/assignments/" + assignmentID
	asgNoMatch := h.lifeWrite(csrf, http.MethodDelete, asgURL, nil, "")
	if asgNoMatch.status != http.StatusPreconditionRequired {
		t.Fatalf("assignment retire without If-Match: status=%d body=%s", asgNoMatch.status, asgNoMatch.body)
	}
	asgStale := h.lifeWrite(csrf, http.MethodDelete, asgURL, nil, "99")
	if asgStale.status != http.StatusPreconditionFailed || asgStale.errorCode() != "REVISION_CONFLICT" {
		t.Fatalf("assignment retire with stale If-Match: status=%d body=%s", asgStale.status, asgStale.body)
	}
	retired := h.lifeWrite(csrf, http.MethodDelete, asgURL, nil, "1")
	if retired.status != http.StatusOK {
		t.Fatalf("assignment retire: status=%d body=%s", retired.status, retired.body)
	}
	if ok, _ := retired.data()["retired"].(bool); !ok || retired.data()["assignment_id"] != assignmentID {
		t.Fatalf("assignment retire response = %v: %s", retired.data(), retired.body)
	}
	if again := h.lifeWrite(csrf, http.MethodDelete, asgURL, nil, "1"); again.status != http.StatusPreconditionFailed || again.errorCode() != "REVISION_CONFLICT" {
		t.Fatalf("assignment retire with the old revision: status=%d body=%s", again.status, again.body)
	}
}
