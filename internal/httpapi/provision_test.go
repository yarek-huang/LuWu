package httpapi_test

// Security regression tests of the managed node endpoints (#60).
//
// These tests never touch a host, a key or a credential: the managed connection
// layer is a real internal/managedssh manager whose process starter is replaced
// by a stub, so every "remote call" is a count in this file and nothing is
// dialled. What is exercised for real is the HTTP entry, the control service's
// own store, the pinned connection records and the audit trail.

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/managedssh"
	"github.com/yarek-huang/LuWu/internal/provision"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

const (
	managedTestHost    = "192.0.2.44" // RFC 5737 documentation range: nothing real
	managedTestPort    = 2222
	managedTestUser    = "luwu"
	managedTestCredRef = "node-key"
	managedTestConnRef = "ssh:managed-test-node"
)

// managedTestHostKey is a syntactically valid ed25519 host key; whether its
// base64 is a real key does not matter, because nothing is ever dialled.
const managedTestHostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"

// managedOtherHostKey is the key a "changed" host would present: the pinned one
// must win over it, and it must never be handed out.
const managedOtherHostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIB1YxJmS1uVc8m6cQx1t7Eo7Z5n3wQ2bH0K5fF1sQwEr"

// stubSSH stands in for the ssh and ssh-keyscan binaries. It records every
// argv and answers the three shapes this feature reads:
//   - a key scan prints the host key a host presents;
//   - a platform probe prints the kernel and machine of a Linux node;
//   - anything else fails, so a command this service should not be running is
//     visible in the test.
type stubSSH struct {
	mu    sync.Mutex
	calls [][]string
	// key is the host key the "host" presents right now.
	key string
}

func (s *stubSSH) start(argv []string) (managedssh.Process, error) {
	s.mu.Lock()
	s.calls = append(s.calls, append([]string(nil), argv...))
	key := s.key
	s.mu.Unlock()
	switch {
	case strings.Contains(argv[0], "keyscan"):
		// ssh-keyscan <options...> <host>: one line per algorithm.
		return &stubProcess{
			out: strings.NewReader("192.0.2.44 " + key + "\n# comment\n"),
		}, nil
	default:
		return &stubProcess{fail: true}, nil
	}
}

// count is how many processes were started, optionally filtered by a substring
// of the program name.
func (s *stubSSH) count(program string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, argv := range s.calls {
		if program == "" || strings.Contains(argv[0], program) {
			n++
		}
	}
	return n
}

// setKey changes the host key the stubbed host presents, which is how a test
// exercises the comparison against a key a person already pinned.
func (s *stubSSH) setKey(key string) {
	s.mu.Lock()
	s.key = key
	s.mu.Unlock()
}

func (s *stubSSH) call(a, b int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := make([]string, 0, len(s.calls))
	for _, argv := range s.calls {
		all = append(all, strings.Join(argv, " "))
	}
	return all[a:b]
}

// stubProcess is one fake ssh process: it prints what it was told to and reports
// whether it "failed".
type stubProcess struct {
	out  io.Reader
	fail bool
	done bool

	mu sync.Mutex
}

func (p *stubProcess) Read(b []byte) (int, error) {
	if p.out == nil {
		return 0, io.EOF
	}
	return p.out.Read(b)
}

func (p *stubProcess) Write(b []byte) (int, error) { return len(b), nil }

func (p *stubProcess) CloseStdin() error { return nil }

func (p *stubProcess) Close() error {
	p.mu.Lock()
	p.done = true
	p.mu.Unlock()
	return nil
}

func (p *stubProcess) Wait() error {
	if p.fail {
		return fmt.Errorf("stub ssh: refused")
	}
	return nil
}

func (p *stubProcess) Stderr() (int, string) {
	if p.fail {
		return 0, "远程命令被测试替身拒绝"
	}
	return 0, ""
}

// managedTestSetup is one control service wired with a managed connection layer
// backed by the stub.
type managedTestSetup struct {
	h     *harness
	mgr   *managedssh.Manager
	ssh   *stubSSH
	dir   string
	csrf  string
	root  string
	node  string
	proj  string
	repos []string
}

// newManagedTestSetup starts a control service whose managed directory holds one
// staged credential and one pinned host key — staged by a person, in the shape
// the connector accepts.
func newManagedTestSetup(t *testing.T) *managedTestSetup {
	t.Helper()
	return newManagedTestSetupWith(t, nil)
}

func newManagedTestSetupWith(t *testing.T, tune func(*controlConfig)) *managedTestSetup {
	t.Helper()
	dir := t.TempDir()
	ssh := &stubSSH{key: managedTestHostKey}
	mgr, err := managedssh.New(dir)
	if err != nil {
		t.Fatalf("managed directory: %v", err)
	}
	mgr.WithStarter(ssh.start).WithBinaries("ssh-stub", "ssh-keyscan-stub")
	if err := os.MkdirAll(filepath.Join(dir, managedssh.KeysDir), 0o700); err != nil {
		t.Fatalf("stage keys dir: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, provision.TokensDir), 0o700); err != nil {
		t.Fatalf("stage tokens dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, managedssh.KeysDir, managedTestCredRef),
		[]byte("test double: not a key\n"), 0o600); err != nil {
		t.Fatalf("stage credential: %v", err)
	}

	h := newHarness(t, func(cfg *controlConfig) {
		cfg.ManagedNodes = mgr
		if tune != nil {
			tune(cfg)
		}
	})
	csrf := h.mustBootstrap()
	root := filepath.Join(t.TempDir(), "node-root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("node root: %v", err)
	}
	s := &managedTestSetup{h: h, mgr: mgr, ssh: ssh, dir: dir, csrf: csrf, root: root}
	s.node = h.mustCreateNode(csrf, "受管节点", root, managedTestConnRef)
	s.proj = projectID(t, h.createProject(csrf, "prov-"+uuidKey(), "受管项目"))
	s.repos = []string{h.mustCreateRepo(csrf, s.proj, "backend")}
	return s
}

func (s *managedTestSetup) scan(credRef string) response {
	s.h.t.Helper()
	return s.h.do(http.MethodPost, "/api/v1/managed-nodes/scan", map[string]any{
		"host": managedTestHost, "port": managedTestPort,
		"user": managedTestUser, "credential_ref": credRef,
	}, s.h.writeHeaders(s.csrf, "scan-"+uuidKey()))
}

func (s *managedTestSetup) provisionBody(host, hostKey string, packages []string) map[string]any {
	return map[string]any{
		"host": host, "port": managedTestPort, "user": managedTestUser,
		"credential_ref": managedTestCredRef, "host_key": hostKey, "packages": packages,
	}
}

func (s *managedTestSetup) provision(host, hostKey string, packages []string) response {
	s.h.t.Helper()
	return s.h.do(http.MethodPost, "/api/v1/nodes/"+s.node+"/provision",
		s.provisionBody(host, hostKey, packages), s.h.writeHeaders(s.csrf, "prov-"+uuidKey()))
}

func (s *managedTestSetup) distribute(repoID, path, remote, ref string) response {
	s.h.t.Helper()
	return s.distributeWithCred(repoID, path, remote, ref, managedTestCredRef)
}

func (s *managedTestSetup) distributeWithCred(repoID, path, remote, ref, credRef string) response {
	s.h.t.Helper()
	return s.h.do(http.MethodPost, "/api/v1/projects/"+s.proj+"/distributions", map[string]any{
		"node_id": s.node, "repo_id": repoID, "path": path,
		"remote": remote, "ref": ref, "credential_ref": credRef,
	}, s.h.writeHeaders(s.csrf, "dist-"+uuidKey()))
}

// managedJobOf reads one job through the API.
func (s *managedTestSetup) managedJobOf(resp response) map[string]any {
	s.h.t.Helper()
	job, ok := resp.data()["job"].(map[string]any)
	if !ok {
		s.h.t.Fatalf("response carries no job: status=%d body=%s", resp.status, resp.body)
	}
	return job
}

// pin makes the node a registered managed node: the one call that pins a host
// key. The job it starts is pushed aside so a test can look at the record
// without racing the worker: the row is what this call is about.
func (s *managedTestSetup) pin() string {
	s.h.t.Helper()
	resp := s.provision(managedTestHost, managedTestHostKey, []string{"hc"})
	if resp.status < 200 || resp.status >= 300 {
		s.h.t.Fatalf("provision: status=%d body=%s", resp.status, resp.body)
	}
	job := s.managedJobOf(resp)
	id, _ := job["id"].(string)
	if id == "" {
		s.h.t.Fatalf("provision returned no job id: %s", resp.body)
	}
	// The node is now pinned. Whatever the worker does with the job from here
	// on is the executor's business; this test is about the API around it.
	s.settle(id)
	return id
}

// settle waits until a job is no longer running, so a following assertion about
// the node sees a record that is not moving.
func (s *managedTestSetup) settle(jobID string) {
	s.h.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		job, err := s.h.ctrl.Store().ProvisionJob(context.Background(),
			s.h.ctrl.Store().Read(), jobID)
		if err != nil {
			s.h.t.Fatalf("read job %s: %v", jobID, err)
		}
		if job.State == "queued" || job.State == "running" {
			if time.Now().After(deadline) {
				s.h.t.Fatalf("job %s is still %s", jobID, job.State)
			}
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if job.State == "unknown" {
			// A worker whose remote step was refused leaves the job `unknown`,
			// which keeps the node locked. These tests are about the API around
			// a job, not about the node's answer, so the record is closed here.
			now := s.h.clock.Now().UTC().UnixMilli()
			if err := s.h.writeRaw(
				`UPDATE provision_jobs SET state = 'failed', error = ?, finished_at = ?, updated_at = ? WHERE id = ?`,
				"测试收尾：远端步骤未得到答案", now, now, jobID); err != nil {
				s.h.t.Fatalf("close job %s: %v", jobID, err)
			}
		}
		return
	}
}

// insertJob writes a job row directly, which is how a test reaches a state only
// a crashed process or a nocturnal write would produce (`unknown`).
func (s *managedTestSetup) insertJob(kind, state, path, remote, ref, oid string) string {
	s.h.t.Helper()
	id := "job-" + uuidKey()
	projectID, repoID := any(nil), any(nil)
	packages := "[]"
	if kind == "node_provision" {
		packages = `["hc"]`
	} else {
		projectID, repoID = s.proj, s.repos[0]
	}
	now := s.h.clock.Now().UTC().UnixMilli()
	var finished any
	if state == "succeeded" || state == "failed" || state == "cancelled" {
		finished = now
	}
	err := s.h.writeRaw(`INSERT INTO provision_jobs
		   (id, kind, node_id, project_id, repo_id, state, error, head, dirty, binding_id,
		    path, remote, ref, oid, credential_ref, packages_json, request_digest,
		    retry_of, created_by, created_at, started_at, finished_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, '', NULL, NULL, NULL, ?, ?, ?, ?, '', ?, ?, NULL, NULL, ?, NULL, ?, ?)`,
		id, kind, s.node, projectID, repoID, state, path, remote, ref, oid,
		packages, "digest-"+id, now, finished, now)
	if err != nil {
		s.h.t.Fatalf("insert job: %v", err)
	}
	return id
}

// auditSummaries returns every audit summary recorded for one action, so a test
// can prove what the trail says — and what it never says.
func (s *managedTestSetup) auditSummaries(action string) []string {
	s.h.t.Helper()
	rows, err := s.h.ctrl.Store().AuditEvents(context.Background(),
		s.h.ctrl.Store().Read(), action, 200)
	if err != nil {
		s.h.t.Fatalf("audit events: %v", err)
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.Summary)
	}
	return out
}

// managedView reads GET /managed-nodes.
func (s *managedTestSetup) managedView() map[string]any {
	s.h.t.Helper()
	resp := s.h.do(http.MethodGet, "/api/v1/managed-nodes", nil, nil)
	if resp.status != http.StatusOK {
		s.h.t.Fatalf("managed nodes: status=%d body=%s", resp.status, resp.body)
	}
	return resp.data()
}

func profilesOf(t *testing.T, view map[string]any) []map[string]any {
	t.Helper()
	raw, _ := view["profiles"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if p, ok := item.(map[string]any); ok {
			out = append(out, p)
		}
	}
	return out
}

func jobsOf(t *testing.T, view map[string]any) []map[string]any {
	t.Helper()
	raw, _ := view["jobs"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if j, ok := item.(map[string]any); ok {
			out = append(out, j)
		}
	}
	return out
}

func stepNames(job map[string]any) []string {
	raw, _ := job["steps"].([]any)
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		step, _ := item.(map[string]any)
		name, _ := step["name"].(string)
		out = append(out, name)
	}
	return out
}

// TestManagedNodesAreOffWithoutAManagedConnectionLayer is the default state of
// this build: nothing is offered and nothing is written.
func TestManagedNodesAreOffWithoutAManagedConnectionLayer(t *testing.T) {
	h := newHarness(t, nil)
	csrf := h.mustBootstrap()
	root := filepath.Join(t.TempDir(), "root")
	nodeID := h.mustCreateNode(csrf, "节点", root, managedTestConnRef)
	project := projectID(t, h.createProject(csrf, "key-off-1", "项目"))
	repoID := h.mustCreateRepo(csrf, project, "backend")

	view := h.do(http.MethodGet, "/api/v1/managed-nodes", nil, nil)
	if view.status != http.StatusOK {
		t.Fatalf("managed nodes: status=%d body=%s", view.status, view.body)
	}
	if enabled, _ := view.data()["enabled"].(bool); enabled {
		t.Fatalf("a build without a managed connection layer says enabled: %s", view.body)
	}
	for _, key := range []string{"profiles", "jobs", "packages"} {
		items, ok := view.data()[key].([]any)
		if !ok || len(items) != 0 {
			t.Fatalf("%s is not an empty list on a disabled service: %s", key, view.body)
		}
	}

	// Every managed write answers 503 and leaves nothing behind.
	scan := h.do(http.MethodPost, "/api/v1/managed-nodes/scan", map[string]any{
		"host": managedTestHost, "port": managedTestPort,
		"user": managedTestUser, "credential_ref": managedTestCredRef,
	}, h.writeHeaders(csrf, "scan-off-1"))
	if scan.status != http.StatusServiceUnavailable {
		t.Fatalf("scan on a disabled service: status=%d body=%s", scan.status, scan.body)
	}
	prov := h.do(http.MethodPost, "/api/v1/nodes/"+nodeID+"/provision", map[string]any{
		"host": managedTestHost, "port": managedTestPort, "user": managedTestUser,
		"credential_ref": managedTestCredRef, "host_key": managedTestHostKey,
		"packages": []string{"hc"},
	}, h.writeHeaders(csrf, "prov-off-1"))
	if prov.status != http.StatusServiceUnavailable {
		t.Fatalf("provision on a disabled service: status=%d body=%s", prov.status, prov.body)
	}
	dist := h.do(http.MethodPost, "/api/v1/projects/"+project+"/distributions", map[string]any{
		"node_id": nodeID, "repo_id": repoID, "path": filepath.Join(root, "backend"),
		"remote": "https://example.invalid/luwu/backend.git", "ref": "main", "credential_ref": "",
	}, h.writeHeaders(csrf, "dist-off-1"))
	if dist.status != http.StatusServiceUnavailable {
		t.Fatalf("distribution on a disabled service: status=%d body=%s", dist.status, dist.body)
	}
	job := h.do(http.MethodGet, "/api/v1/provision-jobs/any", nil, nil)
	if job.status != http.StatusServiceUnavailable {
		t.Fatalf("read job on a disabled service: status=%d body=%s", job.status, job.body)
	}
	// Nothing was written anywhere: no job row, no profile, no alias.
	for _, table := range []string{"provision_jobs", "managed_node_profiles", "repository_aliases"} {
		if n := countRows(t, h, table); n != 0 {
			t.Fatalf("%s has %d rows after a disabled call", table, n)
		}
	}
}

func countRows(t *testing.T, h *harness, table string) int {
	t.Helper()
	var n int
	row := h.ctrl.Store().Read().QueryRow(`SELECT count(*) FROM ` + table)
	if err := row.Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// TestManagedNodeWritesNeedSessionOriginCSRFAndIdempotency walks the admission
// chain of the state changing endpoints: none of them may dial a host, write an
// audit line or create a job for a request that did not pass all four checks.
func TestManagedNodeWritesNeedSessionOriginCSRFAndIdempotency(t *testing.T) {
	s := newManagedTestSetup(t)
	body := map[string]any{
		"host": managedTestHost, "port": managedTestPort,
		"user": managedTestUser, "credential_ref": managedTestCredRef,
	}

	// 1. No session at all: a second client with an empty cookie jar.
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookie jar: %v", err)
	}
	anon := &harness{
		t: t, baseURL: s.h.baseURL, origin: s.h.origin,
		client: &http.Client{Jar: jar, Timeout: 10 * time.Second},
	}
	noSession := anon.do(http.MethodPost, "/api/v1/managed-nodes/scan", body, map[string]string{
		"Origin": s.h.origin, "X-LuWu-CSRF": s.csrf, "Idempotency-Key": "anon-1",
	})
	if noSession.status != http.StatusUnauthorized {
		t.Fatalf("scan without a session: status=%d body=%s", noSession.status, noSession.body)
	}
	// A read without a session is refused as well: the view names hosts.
	anonView := anon.do(http.MethodGet, "/api/v1/managed-nodes", nil, nil)
	if anonView.status != http.StatusUnauthorized {
		t.Fatalf("managed nodes without a session: status=%d body=%s", anonView.status, anonView.body)
	}

	// 2. A foreign Origin.
	headers := s.h.writeHeaders(s.csrf, "scan-origin-1")
	headers["Origin"] = "https://evil.example"
	if resp := s.h.do(http.MethodPost, "/api/v1/managed-nodes/scan", body, headers); resp.status != http.StatusForbidden {
		t.Fatalf("scan with a foreign Origin: status=%d body=%s", resp.status, resp.body)
	}

	// 3. A missing or wrong CSRF token.
	noCSRF := s.h.do(http.MethodPost, "/api/v1/managed-nodes/scan", body,
		map[string]string{"Origin": s.h.origin, "Idempotency-Key": "scan-csrf-1"})
	if noCSRF.status != http.StatusForbidden || noCSRF.errorCode() != "CSRF_REQUIRED" {
		t.Fatalf("scan without CSRF: status=%d body=%s", noCSRF.status, noCSRF.body)
	}
	wrongCSRF := s.h.do(http.MethodPost, "/api/v1/managed-nodes/scan", body,
		map[string]string{"Origin": s.h.origin, "X-LuWu-CSRF": "not-the-token", "Idempotency-Key": "scan-csrf-2"})
	if wrongCSRF.status != http.StatusForbidden || wrongCSRF.errorCode() != "CSRF_INVALID" {
		t.Fatalf("scan with a wrong CSRF: status=%d body=%s", wrongCSRF.status, wrongCSRF.body)
	}

	// 4. No Idempotency-Key: a state changing call without one is refused.
	noKey := s.h.do(http.MethodPost, "/api/v1/managed-nodes/scan", body,
		map[string]string{"Origin": s.h.origin, "X-LuWu-CSRF": s.csrf})
	if noKey.status != http.StatusBadRequest || noKey.errorCode() != "IDEMPOTENCY_KEY_REQUIRED" {
		t.Fatalf("scan without an Idempotency-Key: status=%d body=%s", noKey.status, noKey.body)
	}
	writes := []struct {
		path string
		body any
	}{
		{"/api/v1/nodes/" + s.node + "/provision", s.provisionBody(managedTestHost, managedTestHostKey, []string{"hc"})},
		{"/api/v1/projects/" + s.proj + "/distributions", map[string]any{
			"node_id": s.node, "repo_id": s.repos[0], "path": filepath.Join(s.root, "backend"),
			"remote": "git@example.invalid:luwu/backend.git", "ref": "main", "credential_ref": "",
		}},
		{"/api/v1/provision-jobs/" + s.insertJob("node_provision", "queued", "", "", "", "") + "/cancel", map[string]any{}},
		{"/api/v1/provision-jobs/" + s.insertJob("node_provision", "failed", "", "", "", "") + "/retry", map[string]any{}},
	}
	for _, write := range writes {
		resp := s.h.do(http.MethodPost, write.path, write.body, map[string]string{
			"Origin": s.h.origin, "X-LuWu-CSRF": s.csrf,
		})
		if resp.status != http.StatusBadRequest || resp.errorCode() != "IDEMPOTENCY_KEY_REQUIRED" {
			t.Fatalf("%s without an Idempotency-Key: status=%d body=%s", write.path, resp.status, resp.body)
		}
	}

	// Nothing above reached a host, and nothing was written as an alias.
	if n := s.ssh.count(""); n != 0 {
		t.Fatalf("a refused request started %d processes: %v", n, s.ssh.call(0, n))
	}
	if n := countRows(t, s.h, "repository_aliases"); n != 0 {
		t.Fatalf("a refused request wrote %d repository aliases", n)
	}
}

// TestManagedScanReportsAKeyWithoutTrustingIt proves the two halves of a scan:
// it reports the key and its fingerprint, it writes one audit line, and it
// trusts nothing — no profile, no known_hosts entry, no job.
func TestManagedScanReportsAKeyWithoutTrustingIt(t *testing.T) {
	s := newManagedTestSetup(t)

	// A credential reference naming a key nobody staged is refused before any
	// process is started: the operator's own ~/.ssh is never a fallback.
	missing := s.scan("no-such-key")
	if missing.status != http.StatusUnprocessableEntity {
		t.Fatalf("scan with an unstaged credential: status=%d body=%s", missing.status, missing.body)
	}
	if n := s.ssh.count(""); n != 0 {
		t.Fatalf("a scan with no staged key started %d processes: %v", n, s.ssh.call(0, n))
	}

	resp := s.scan(managedTestCredRef)
	if resp.status != http.StatusOK {
		t.Fatalf("scan: status=%d body=%s", resp.status, resp.body)
	}
	hostKey, _ := resp.data()["host_key"].(string)
	fingerprint, _ := resp.data()["fingerprint"].(string)
	if hostKey != managedTestHostKey {
		t.Fatalf("scan host key = %q, want %q", hostKey, managedTestHostKey)
	}
	if fingerprint == "" {
		t.Fatalf("scan returned no fingerprint: %s", resp.body)
	}
	wantFingerprint, err := provision.Fingerprint(managedTestHostKey)
	if err != nil {
		t.Fatalf("fingerprint: %v", err)
	}
	if fingerprint != wantFingerprint {
		t.Fatalf("scan fingerprint = %q, want %q", fingerprint, wantFingerprint)
	}
	if n := s.ssh.count("keyscan"); n != 1 {
		t.Fatalf("a scan ran %d key scans, want exactly 1: %v", n, s.ssh.call(0, n))
	}

	// A scan trusts nothing: no registration, no pinned key, no job.
	if profiles := profilesOf(t, s.managedView()); len(profiles) != 0 {
		t.Fatalf("a scan registered a profile: %v", profiles)
	}
	for _, table := range []string{"managed_node_profiles", "provision_jobs"} {
		if n := countRows(t, s.h, table); n != 0 {
			t.Fatalf("a scan wrote %d rows into %s", n, table)
		}
	}
	if _, err := os.Stat(filepath.Join(s.dir, managedssh.KnownHostsFile)); !os.IsNotExist(err) {
		t.Fatalf("a scan wrote the managed known_hosts (err=%v)", err)
	}

	// The audit trail records that a person looked at a key, with the
	// fingerprint as evidence — and never the credential reference's value.
	summaries := s.auditSummaries(provision.AuditScan)
	if len(summaries) != 1 {
		t.Fatalf("scan audit records = %d, want 1", len(summaries))
	}
	if !strings.Contains(summaries[0], managedTestHost) {
		t.Fatalf("the scan audit line does not say what host was scanned: %q", summaries[0])
	}
	if strings.Contains(summaries[0], managedTestCredRef) ||
		strings.Contains(summaries[0], "not a key") {
		t.Fatalf("the scan audit line carries credential material: %q", summaries[0])
	}

	// The same Idempotency-Key replays the answer and dials nothing again.
	key := "scan-replay-1"
	headers := s.h.writeHeaders(s.csrf, key)
	first := s.h.do(http.MethodPost, "/api/v1/managed-nodes/scan", map[string]any{
		"host": managedTestHost, "port": managedTestPort,
		"user": managedTestUser, "credential_ref": managedTestCredRef,
	}, headers)
	if first.status != http.StatusOK {
		t.Fatalf("scan: status=%d body=%s", first.status, first.body)
	}
	before := s.ssh.count("keyscan")
	replay := s.h.do(http.MethodPost, "/api/v1/managed-nodes/scan", map[string]any{
		"host": managedTestHost, "port": managedTestPort,
		"user": managedTestUser, "credential_ref": managedTestCredRef,
	}, headers)
	if replay.status != http.StatusOK || replay.header.Get("Idempotent-Replay") != "true" {
		t.Fatalf("scan replay: status=%d headers=%v body=%s", replay.status, replay.header, replay.body)
	}
	if got := s.ssh.count("keyscan"); got != before {
		t.Fatalf("a replayed scan dialled the host again: %d key scans, want %d", got, before)
	}
	// The same key with another host is a different request, not a replay.
	conflict := s.h.do(http.MethodPost, "/api/v1/managed-nodes/scan", map[string]any{
		"host": "192.0.2.45", "port": managedTestPort,
		"user": managedTestUser, "credential_ref": managedTestCredRef,
	}, headers)
	if conflict.status != http.StatusConflict || conflict.errorCode() != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("scan with the same key and another host: status=%d body=%s", conflict.status, conflict.body)
	}
}

// TestManagedProvisionPinsTheConnectionAndRefusesARebind is the pinning rule:
// the first submission pins host, port, account, host key and allowed root, and
// every later submission is measured against it.
func TestManagedProvisionPinsTheConnectionAndRefusesARebind(t *testing.T) {
	s := newManagedTestSetup(t)

	// A host key that cannot be read is refused before anything is stored.
	bad := s.h.do(http.MethodPost, "/api/v1/nodes/"+s.node+"/provision", map[string]any{
		"host": managedTestHost, "port": managedTestPort, "user": managedTestUser,
		"credential_ref": managedTestCredRef, "host_key": "not a host key",
		"packages": []string{"hc"},
	}, s.h.writeHeaders(s.csrf, "prov-bad-key-1"))
	if bad.status != http.StatusUnprocessableEntity {
		t.Fatalf("provision with an unreadable host key: status=%d body=%s", bad.status, bad.body)
	}
	// An unknown package is refused, not quietly dropped.
	unknownPkg := s.provision(managedTestHost, managedTestHostKey, []string{"docker"})
	if unknownPkg.status != http.StatusUnprocessableEntity {
		t.Fatalf("provision with an unknown package: status=%d body=%s", unknownPkg.status, unknownPkg.body)
	}
	// A package list that installs nothing is refused.
	empty := s.provision(managedTestHost, managedTestHostKey, nil)
	if empty.status != http.StatusUnprocessableEntity {
		t.Fatalf("provision with no packages: status=%d body=%s", empty.status, empty.body)
	}
	// A credential nobody staged is refused before any process is started.
	missing := s.h.do(http.MethodPost, "/api/v1/nodes/"+s.node+"/provision", map[string]any{
		"host": managedTestHost, "port": managedTestPort, "user": managedTestUser,
		"credential_ref": "no-such-key", "host_key": managedTestHostKey,
		"packages": []string{"hc"},
	}, s.h.writeHeaders(s.csrf, "prov-missing-key-1"))
	if missing.status != http.StatusUnprocessableEntity {
		t.Fatalf("provision with an unstaged credential: status=%d body=%s", missing.status, missing.body)
	}
	if n := countRows(t, s.h, "managed_node_profiles"); n != 0 {
		t.Fatalf("a refused provision pinned %d connections", n)
	}

	jobID := s.pin()

	// The plan is written with the job, in the order it runs.
	job := s.h.do(http.MethodGet, "/api/v1/provision-jobs/"+jobID, nil, nil)
	if job.status != http.StatusOK {
		t.Fatalf("read job: status=%d body=%s", job.status, job.body)
	}
	view := s.managedJobOf(job)
	wantSteps := []string{"verify_host_key", "bootstrap", "inventory", "install:hc", "probe"}
	if got := strings.Join(stepNames(view), ","); got != strings.Join(wantSteps, ",") {
		t.Fatalf("provision plan = %q, want %q", got, strings.Join(wantSteps, ","))
	}
	for _, field := range []string{"id", "node_id", "type", "kind", "state", "error",
		"created_at", "head", "dirty", "binding_id"} {
		if _, ok := view[field]; !ok {
			t.Fatalf("job view has no %q: %v", field, view)
		}
	}
	if got, _ := view["type"].(string); got != "node_provision" {
		t.Fatalf("job type = %q, want node_provision", got)
	}

	// The registration is readable through the view, with the reference only.
	profiles := profilesOf(t, s.managedView())
	if len(profiles) != 1 {
		t.Fatalf("managed profiles = %d, want 1: %v", len(profiles), profiles)
	}
	profile := profiles[0]
	for key, want := range map[string]any{
		"node_id": s.node, "host": managedTestHost, "user": managedTestUser,
		"credential_ref": managedTestCredRef, "host_key": managedTestHostKey,
	} {
		if got := fmt.Sprint(profile[key]); got != fmt.Sprint(want) {
			t.Fatalf("profile %s = %q, want %v", key, got, want)
		}
	}
	if got, _ := profile["port"].(float64); int(got) != managedTestPort {
		t.Fatalf("profile port = %v, want %d", profile["port"], managedTestPort)
	}
	if _, ok := profile["credential"]; ok {
		t.Fatalf("the profile view carries a credential value: %v", profile)
	}

	// Another host key for the same node is the case the pin exists for.
	otherKey := s.provision(managedTestHost, managedOtherHostKey, []string{"hc"})
	if otherKey.status != http.StatusConflict || otherKey.errorCode() != "HOST_KEY_MISMATCH" {
		t.Fatalf("provision with another host key: status=%d body=%s", otherKey.status, otherKey.body)
	}
	// Another machine behind the same node is a conflict, never a rebind.
	otherHost := s.provision("192.0.2.45", managedTestHostKey, []string{"hc"})
	if otherHost.status != http.StatusConflict || otherHost.errorCode() != "PROVISION_CONFLICT" {
		t.Fatalf("provision for another host: status=%d body=%s", otherHost.status, otherHost.body)
	}
	// One node runs one unfinished job: the partial unique index is the guard.
	if pending := s.insertJob("node_provision", "queued", "", "", "", ""); pending == "" {
		t.Fatal("no pending job was inserted")
	}
	busy := s.provision(managedTestHost, managedTestHostKey, []string{"hc"})
	if busy.status != http.StatusConflict || busy.errorCode() != "PROVISION_CONFLICT" {
		t.Fatalf("provision while the node has an unfinished job: status=%d body=%s", busy.status, busy.body)
	}
}

// TestManagedDistributionValidatesScopeAndRecordsTheTrustedSource covers the
// rules a distribution is submitted under: the project owns the repository, the
// path stays inside the node's allowed root, the node has a pinned connection,
// and the explicitly submitted source is recorded — once, and for one
// repository only.
func TestManagedDistributionValidatesScopeAndRecordsTheTrustedSource(t *testing.T) {
	s := newManagedTestSetup(t)
	const remote = "git@example.invalid:luwu/backend.git"
	oid := strings.Repeat("a", 40)

	// Without a pinned connection there is nothing that says which machine this
	// is: a distribution is refused rather than sent to an unpinned host.
	unpinned := s.distribute(s.repos[0], filepath.Join(s.root, "backend"), remote, oid)
	if unpinned.status != http.StatusConflict {
		t.Fatalf("distribution before the node was pinned: status=%d body=%s", unpinned.status, unpinned.body)
	}

	s.pin()
	// A pinned node with an unfinished job is still refused, and so is a
	// distribution whose job would collide with it.
	busy := s.insertJob("node_provision", "queued", "", "", "", "")
	if busy == "" {
		t.Fatal("no pending job was inserted")
	}
	collides := s.distribute(s.repos[0], filepath.Join(s.root, "backend"), remote, oid)
	if collides.status != http.StatusConflict || collides.errorCode() != "PROVISION_CONFLICT" {
		t.Fatalf("distribution while the node has an unfinished job: status=%d body=%s",
			collides.status, collides.body)
	}
	// Clear the blocker by cancelling it through the API, which is the only way
	// a queued job goes away.
	cancel := s.h.do(http.MethodPost, "/api/v1/provision-jobs/"+busy+"/cancel", map[string]any{},
		s.h.writeHeaders(s.csrf, "cancel-"+uuidKey()))
	if cancel.status != http.StatusOK {
		t.Fatalf("cancel the queued job: status=%d body=%s", cancel.status, cancel.body)
	}

	// A path outside the node's allowed root is refused before anything runs.
	outside := s.distribute(s.repos[0], filepath.Join(t.TempDir(), "elsewhere"), remote, oid)
	if outside.status != http.StatusUnprocessableEntity || outside.errorCode() != "INVALID_PATH" {
		t.Fatalf("distribution outside the allowed root: status=%d body=%s", outside.status, outside.body)
	}
	// A relative path and a relative-with-dots path are refused as well.
	for _, path := range []string{"backend", "../backend", "/srv/../etc"} {
		resp := s.distribute(s.repos[0], path, remote, oid)
		if resp.status != http.StatusUnprocessableEntity || resp.errorCode() != "INVALID_PATH" {
			t.Fatalf("distribution to %q: status=%d body=%s", path, resp.status, resp.body)
		}
	}
	// A repository of another project is not this project's business.
	otherProject := projectID(t, s.h.createProject(s.csrf, "prov-"+uuidKey(), "另一个项目"))
	otherRepo := s.h.mustCreateRepo(s.csrf, otherProject, "backend")
	foreign := s.distribute(otherRepo, filepath.Join(s.root, "backend"), remote, oid)
	if foreign.status != http.StatusNotFound {
		t.Fatalf("distribution of a repository of another project: status=%d body=%s",
			foreign.status, foreign.body)
	}
	// A source that is not a repository address is refused: no ext::, no file:.
	for _, bad := range []string{"ext::sh -c id", "file:///etc/passwd", "http://example.invalid/a.git"} {
		resp := s.distribute(s.repos[0], filepath.Join(s.root, "backend"), bad, oid)
		if resp.status != http.StatusUnprocessableEntity {
			t.Fatalf("distribution from %q: status=%d body=%s", bad, resp.status, resp.body)
		}
	}
	if n := countRows(t, s.h, "repository_aliases"); n != 0 {
		t.Fatalf("a refused distribution wrote %d aliases", n)
	}

	// The valid submission: the source is recorded with it, so no second call
	// is needed to trust it.
	resp := s.distribute(s.repos[0], filepath.Join(s.root, "backend"), remote, oid)
	if resp.status < 200 || resp.status >= 300 {
		t.Fatalf("distribution: status=%d body=%s", resp.status, resp.body)
	}
	job := s.managedJobOf(resp)
	if got, _ := job["oid"].(string); got != oid {
		t.Fatalf("a distribution naming a commit did not pin it: %v", job)
	}
	if got, _ := job["type"].(string); got != "repo_distribution" {
		t.Fatalf("distribution job type = %q", got)
	}
	steps := strings.Join(stepNames(job), ",")
	if want := "verify_host_key,resolve_source,fetch_bundle,distribute,binding"; steps != want {
		t.Fatalf("distribution plan = %q, want %q", steps, want)
	}
	var owner string
	if err := s.h.ctrl.Store().Read().QueryRow(
		`SELECT repo_id FROM repository_aliases WHERE project_id = ? AND trusted_remote = ?`,
		s.proj, remote).Scan(&owner); err != nil {
		t.Fatalf("the distribution did not record the source: %v", err)
	}
	if owner != s.repos[0] {
		t.Fatalf("the recorded source belongs to %q, want %q", owner, s.repos[0])
	}
	s.settle(fmt.Sprint(job["id"]))

	// The same source for another repository of the same project is a conflict:
	// a remote is never re-pointed at a different logical repository.
	second := s.h.mustCreateRepo(s.csrf, s.proj, "frontend")
	rebind := s.distribute(second, filepath.Join(s.root, "frontend"), remote, oid)
	if rebind.status != http.StatusConflict || rebind.errorCode() != "REPOSITORY_ALIAS_CONFLICT" {
		t.Fatalf("distribution of a source recorded for another repository: status=%d body=%s",
			rebind.status, rebind.body)
	}
}

// TestManagedUnknownJobIsResolvedOnlyByAManualCancel is the rule a lost job
// follows: `unknown` keeps its node locked, a retry is refused outright, and the
// one call that releases the node is an explicit cancel — the receipt of a
// person who checked the node.
func TestManagedUnknownJobIsResolvedOnlyByAManualCancel(t *testing.T) {
	s := newManagedTestSetup(t)
	s.pin()
	unknown := s.insertJob("node_provision", "unknown", "", "", "", "")
	remote := "git@example.invalid:luwu/backend.git"
	oid := strings.Repeat("b", 40)

	// The lock is real: the same node refuses another submission.
	blocked := s.distribute(s.repos[0], filepath.Join(s.root, "backend"), remote, oid)
	if blocked.status != http.StatusConflict || blocked.errorCode() != "PROVISION_CONFLICT" {
		t.Fatalf("submission while the node is locked by an unknown job: status=%d body=%s",
			blocked.status, blocked.body)
	}
	// A retry of the unknown job is refused, with the way out spelled out.
	retry := s.h.do(http.MethodPost, "/api/v1/provision-jobs/"+unknown+"/retry", map[string]any{},
		s.h.writeHeaders(s.csrf, "retry-"+uuidKey()))
	if retry.status != http.StatusConflict || retry.errorCode() != "PROVISION_JOB_UNKNOWN" {
		t.Fatalf("retry of an unknown job: status=%d body=%s", retry.status, retry.body)
	}
	if got, _ := retry.errorField("state").(string); got != "unknown" {
		t.Fatalf("the refusal does not name the state: %s", retry.body)
	}

	// The cancel is the one transition out of `unknown`.
	cancel := s.h.do(http.MethodPost, "/api/v1/provision-jobs/"+unknown+"/cancel", map[string]any{},
		s.h.writeHeaders(s.csrf, "cancel-"+uuidKey()))
	if cancel.status != http.StatusOK {
		t.Fatalf("cancel of an unknown job: status=%d body=%s", cancel.status, cancel.body)
	}
	job := s.managedJobOf(cancel)
	if got, _ := job["state"].(string); got != "cancelled" {
		t.Fatalf("cancel of an unknown job left it %q", got)
	}
	// The audit line says a person resolved it, not the service.
	summaries := s.auditSummaries(provision.AuditJobCancel)
	if len(summaries) != 1 || !strings.Contains(summaries[0], "unknown") {
		t.Fatalf("cancel audit = %v", summaries)
	}
	// Cancelling it again is refused: history is never rewritten.
	again := s.h.do(http.MethodPost, "/api/v1/provision-jobs/"+unknown+"/cancel", map[string]any{},
		s.h.writeHeaders(s.csrf, "cancel-"+uuidKey()))
	if again.status != http.StatusConflict || again.errorCode() != "PROVISION_CONFLICT" {
		t.Fatalf("cancel of a finished job: status=%d body=%s", again.status, again.body)
	}

	// The node is free again: the same distribution is accepted now.
	freed := s.distribute(s.repos[0], filepath.Join(s.root, "backend"), remote, oid)
	if freed.status < 200 || freed.status >= 300 {
		t.Fatalf("submission after the lock was released: status=%d body=%s", freed.status, freed.body)
	}
	s.settle(fmt.Sprint(s.managedJobOf(freed)["id"]))
}

// TestManagedCancelOfARunningJobLeavesTheDecisionToTheWorker proves the one
// case in which a cancel must not write a final state: a job whose step may be
// writing to the node keeps `running`, and only the worker that ran the step can
// say whether it stopped in time.
func TestManagedCancelOfARunningJobLeavesTheDecisionToTheWorker(t *testing.T) {
	s := newManagedTestSetup(t)
	s.pin()
	running := s.insertJob("node_provision", "running", "", "", "", "")

	cancel := s.h.do(http.MethodPost, "/api/v1/provision-jobs/"+running+"/cancel", map[string]any{},
		s.h.writeHeaders(s.csrf, "cancel-"+uuidKey()))
	if cancel.status != http.StatusOK {
		t.Fatalf("cancel of a running job: status=%d body=%s", cancel.status, cancel.body)
	}
	job := s.managedJobOf(cancel)
	if got, _ := job["state"].(string); got != "running" {
		t.Fatalf("cancel of a running job wrote state %q; the worker decides that", got)
	}
	// The record is still what says the job is unfinished, so the node stays
	// locked until the worker reports how it ended.
	locked := s.distribute(s.repos[0], filepath.Join(s.root, "backend"),
		"git@example.invalid:luwu/backend.git", strings.Repeat("c", 40))
	if locked.status != http.StatusConflict {
		t.Fatalf("a running job after a cancel request: status=%d body=%s", locked.status, locked.body)
	}
	summaries := s.auditSummaries(provision.AuditJobCancel)
	if len(summaries) != 1 || !strings.Contains(summaries[0], "running") {
		t.Fatalf("cancel audit = %v", summaries)
	}
}

// TestManagedRetryKeepsThePinnedCommitAndNeverRewritesTheOriginal covers the
// retry contract: a new row, the same frozen request, the same pinned commit,
// and an original record that is left exactly as it was.
func TestManagedRetryKeepsThePinnedCommitAndNeverRewritesTheOriginal(t *testing.T) {
	s := newManagedTestSetup(t)
	s.pin()
	oid := strings.Repeat("d", 40)
	const remote = "git@example.invalid:luwu/backend.git"
	original := s.insertJob("repo_distribution", "failed", filepath.Join(s.root, "backend"),
		remote, oid, oid)
	// A failed distribution has a source to check a retry against.
	if err := s.h.ctrl.Store().WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO repository_aliases (id, repo_id, project_id, trusted_remote, confirmed_by, confirmed_at)
			 SELECT ?, ?, ?, ?, id, 1 FROM actors LIMIT 1`,
			"alias-"+uuidKey(), s.repos[0], s.proj, remote)
		return err
	}); err != nil {
		t.Fatalf("seed alias: %v", err)
	}

	retry := s.h.do(http.MethodPost, "/api/v1/provision-jobs/"+original+"/retry", map[string]any{},
		s.h.writeHeaders(s.csrf, "retry-"+uuidKey()))
	if retry.status < 200 || retry.status >= 300 {
		t.Fatalf("retry: status=%d body=%s", retry.status, retry.body)
	}
	next := s.managedJobOf(retry)
	nextID, _ := next["id"].(string)
	if nextID == "" || nextID == original {
		t.Fatalf("a retry must be a new job: %v", next)
	}
	if got, _ := next["oid"].(string); got != oid {
		t.Fatalf("the retry lost the pinned commit: %v", next)
	}
	if got, _ := next["retry_of"].(string); got != original {
		t.Fatalf("the retry does not name the job it repeats: %v", next)
	}
	if got, _ := next["type"].(string); got != "repo_distribution" {
		t.Fatalf("the retry changed the kind of job: %v", next)
	}
	// The original record is history: same state, same error, untouched.
	before := s.h.do(http.MethodGet, "/api/v1/provision-jobs/"+original, nil, nil)
	beforeJob := s.managedJobOf(before)
	if got, _ := beforeJob["state"].(string); got != "failed" {
		t.Fatalf("the original job moved to %q", got)
	}
	if got, _ := beforeJob["oid"].(string); got != oid {
		t.Fatalf("the original job lost its commit: %v", beforeJob)
	}
	s.settle(nextID)

	// A job that is still queued is not retried at all.
	queued := s.insertJob("node_provision", "queued", "", "", "", "")
	pending := s.h.do(http.MethodPost, "/api/v1/provision-jobs/"+queued+"/retry", map[string]any{},
		s.h.writeHeaders(s.csrf, "retry-"+uuidKey()))
	if pending.status != http.StatusConflict || pending.errorCode() != "PROVISION_CONFLICT" {
		t.Fatalf("retry of a queued job: status=%d body=%s", pending.status, pending.body)
	}
	// Close the queued job so the node is free for the next record.
	if err := s.h.writeRaw(
		`UPDATE provision_jobs SET state = 'cancelled', error = ?, finished_at = ?, updated_at = ? WHERE id = ?`,
		"测试收尾", s.h.clock.Now().UTC().UnixMilli(), s.h.clock.Now().UTC().UnixMilli(), queued); err != nil {
		t.Fatalf("close queued job: %v", err)
	}
	// An unknown job is not retried: the way out is a manual cancel.
	unknown := s.insertJob("node_provision", "unknown", "", "", "", "")
	refused := s.h.do(http.MethodPost, "/api/v1/provision-jobs/"+unknown+"/retry", map[string]any{},
		s.h.writeHeaders(s.csrf, "retry-"+uuidKey()))
	if refused.status != http.StatusConflict || refused.errorCode() != "PROVISION_JOB_UNKNOWN" {
		t.Fatalf("retry of an unknown job: status=%d body=%s", refused.status, refused.body)
	}
}

// TestManagedNodesAreDisabledOnAReadOnlyRecoveryCopy proves the read-only red
// line end to end: a restored copy offers no managed write, reports itself as
// disabled, and starts no process while refusing.
func TestManagedNodesAreDisabledOnAReadOnlyRecoveryCopy(t *testing.T) {
	s := newManagedTestSetup(t)
	// One real record so the copy has something a writable service would act on.
	if err := s.h.ctrl.Store().WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		now := s.h.clock.Now().UTC().UnixMilli()
		return s.h.ctrl.Store().InsertProvisionProfile(ctx, tx, sqlite.ProvisionProfile{
			NodeID: s.node, ConnectionRef: managedTestConnRef, Host: managedTestHost,
			Port: managedTestPort, User: managedTestUser, CredentialRef: managedTestCredRef,
			HostKey: managedTestHostKey, AllowedRoot: s.root, CreatedAt: now, UpdatedAt: now,
		})
	}); err != nil {
		t.Fatalf("seed profile: %v", err)
	}

	_, restoredDir := s.h.backupAndRestore(t)
	ro := newHarnessAt(t, restoredDir, func(cfg *controlConfig) { cfg.ManagedNodes = s.mgr })
	csrf := ro.mustBootstrap()

	view := ro.do(http.MethodGet, "/api/v1/managed-nodes", nil, nil)
	if view.status != http.StatusOK {
		t.Fatalf("managed nodes on a recovery copy: status=%d body=%s", view.status, view.body)
	}
	if enabled, _ := view.data()["enabled"].(bool); enabled {
		t.Fatalf("a read-only recovery copy reports managed nodes as enabled: %s", view.body)
	}

	before := s.ssh.count("")
	scan := ro.do(http.MethodPost, "/api/v1/managed-nodes/scan", map[string]any{
		"host": managedTestHost, "port": managedTestPort,
		"user": managedTestUser, "credential_ref": managedTestCredRef,
	}, ro.writeHeaders(csrf, "scan-ro-1"))
	if scan.status != http.StatusServiceUnavailable && scan.status != http.StatusForbidden {
		t.Fatalf("scan on a recovery copy: status=%d body=%s", scan.status, scan.body)
	}
	prov := ro.do(http.MethodPost, "/api/v1/nodes/"+s.node+"/provision",
		s.provisionBody(managedTestHost, managedTestHostKey, []string{"hc"}),
		ro.writeHeaders(csrf, "prov-ro-1"))
	if prov.status != http.StatusServiceUnavailable && prov.status != http.StatusForbidden {
		t.Fatalf("provision on a recovery copy: status=%d body=%s", prov.status, prov.body)
	}
	dist := ro.do(http.MethodPost, "/api/v1/projects/"+s.proj+"/distributions", map[string]any{
		"node_id": s.node, "repo_id": s.repos[0], "path": filepath.Join(s.root, "backend"),
		"remote": "git@example.invalid:luwu/backend.git", "ref": strings.Repeat("e", 40),
		"credential_ref": "",
	}, ro.writeHeaders(csrf, "dist-ro-1"))
	if dist.status != http.StatusServiceUnavailable && dist.status != http.StatusForbidden {
		t.Fatalf("distribution on a recovery copy: status=%d body=%s", dist.status, dist.body)
	}
	if got := s.ssh.count(""); got != before {
		t.Fatalf("a read-only recovery copy started %d processes: %v", got-before, s.ssh.call(before, got))
	}
}

// TestManagedDistributionValidatesSourceCredentials covers the submission
// checks of a distribution source: the remote shape (with the plaintext HTTP
// allow list applied) and the credential reference of that kind of source —
// existence, permissions and, for a token, the two-line format — are refused
// with 422 before any job or alias is written.
func TestManagedDistributionValidatesSourceCredentials(t *testing.T) {
	s := newManagedTestSetup(t)
	s.pin()
	oid := strings.Repeat("f", 40)
	target := filepath.Join(s.root, "backend")

	submit := func(remote, credRef string) response {
		return s.h.do(http.MethodPost, "/api/v1/projects/"+s.proj+"/distributions", map[string]any{
			"node_id": s.node, "repo_id": s.repos[0], "path": target,
			"remote": remote, "ref": oid, "credential_ref": credRef,
		}, s.h.writeHeaders(s.csrf, "cred-"+uuidKey()))
	}
	expectField := func(name string, resp response, want string) {
		t.Helper()
		if resp.status != http.StatusUnprocessableEntity || resp.errorCode() != "INVALID_BODY" {
			t.Fatalf("%s: status=%d body=%s, want 422 INVALID_BODY", name, resp.status, resp.body)
		}
		if got, _ := resp.errorField("field").(string); got != want {
			t.Fatalf("%s: field = %q, want %q (%s)", name, got, want, resp.body)
		}
	}

	const sshRemote = "git@git.example.invalid:luwu/backend.git"
	const httpsRemote = "https://git.example.invalid/luwu/backend.git"

	// SSH requires a credential reference, and a named key must be staged and
	// 0600.
	expectField("ssh without credential_ref", submit(sshRemote, ""), "credential_ref")
	expectField("ssh unknown key", submit(sshRemote, "no-such-key"), "credential_ref")
	looseKey := filepath.Join(s.dir, managedssh.KeysDir, "loose-key")
	if err := os.WriteFile(looseKey, []byte("test double\n"), 0o644); err != nil {
		t.Fatalf("stage loose key: %v", err)
	}
	expectField("ssh loose key", submit(sshRemote, "loose-key"), "credential_ref")

	// HTTPS and allow-listed HTTP: "agent" is SSH only; a named token file must
	// exist, be 0600, stay inside DIR and have the two-line format.
	expectField("https with agent", submit(httpsRemote, "agent"), "credential_ref")
	expectField("https missing token", submit(httpsRemote, "github_ro"), "credential_ref")

	tokenDir := filepath.Join(s.dir, provision.TokensDir)
	writeToken := func(name, body string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(tokenDir, name), []byte(body), mode); err != nil {
			t.Fatalf("stage token %s: %v", name, err)
		}
	}
	writeToken("loose_token", "alice\nsecret-token-value\n", 0o644)
	expectField("token with loose permissions", submit(httpsRemote, "loose_token"), "credential_ref")
	writeToken("one_line", "only-a-username\n", 0o600)
	expectField("token with one line", submit(httpsRemote, "one_line"), "credential_ref")
	writeToken("three_lines", "alice\nsecret-token-value\nextra\n", 0o600)
	expectField("token with three lines", submit(httpsRemote, "three_lines"), "credential_ref")
	writeToken("blank_line", "alice\n\n", 0o600)
	expectField("token with empty token", submit(httpsRemote, "blank_line"), "credential_ref")
	writeToken("control_char", "alice\nsecret\x01value\n", 0o600)
	expectField("token with control char", submit(httpsRemote, "control_char"), "credential_ref")
	writeToken("too_big", "alice\n"+strings.Repeat("x", 9000)+"\n", 0o600)
	expectField("token over size limit", submit(httpsRemote, "too_big"), "credential_ref")
	outside := filepath.Join(t.TempDir(), "outside-token")
	if err := os.WriteFile(outside, []byte("alice\nsecret-token-value\n"), 0o600); err != nil {
		t.Fatalf("stage outside token: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(tokenDir, "escaping_token")); err != nil {
		t.Fatalf("symlink token: %v", err)
	}
	expectField("token symlink escaping DIR", submit(httpsRemote, "escaping_token"), "credential_ref")

	// Offline sources under DIR/sources take no credential reference.
	expectField("local source with credential_ref",
		submit(filepath.Join(s.dir, provision.SourcesDir, "app"), "github_ro"), "credential_ref")

	// http:// is refused by default and the refusal belongs to the remote field.
	expectField("plaintext http by default",
		submit("http://git.internal:8080/org/app.git", ""), "remote")

	if n := countRows(t, s.h, "repository_aliases"); n != 0 {
		t.Fatalf("a refused distribution wrote %d aliases", n)
	}
	var distributionJobs int
	if err := s.h.ctrl.Store().Read().QueryRow(
		`SELECT count(*) FROM provision_jobs WHERE kind = 'repo_distribution'`).Scan(&distributionJobs); err != nil {
		t.Fatalf("count distribution jobs: %v", err)
	}
	if distributionJobs != 0 {
		t.Fatalf("a refused distribution wrote %d distribution jobs", distributionJobs)
	}

	// A valid token file is accepted; the job records only the reference and
	// never the username or the token value.
	writeToken("github_ro", "alice\nsecret-token-value\n", 0o600)
	resp := submit(httpsRemote, "github_ro")
	if resp.status < 200 || resp.status >= 300 {
		t.Fatalf("valid https token distribution: status=%d body=%s", resp.status, resp.body)
	}
	job := s.managedJobOf(resp)
	var recorded string
	if err := s.h.ctrl.Store().Read().QueryRow(
		`SELECT credential_ref FROM provision_jobs WHERE id = ?`, fmt.Sprint(job["id"])).Scan(&recorded); err != nil {
		t.Fatalf("read job credential_ref: %v", err)
	}
	if recorded != "github_ro" {
		t.Fatalf("job credential_ref = %q, want github_ro", recorded)
	}
	for _, summary := range s.auditSummaries(provision.AuditDistRequest) {
		if strings.Contains(summary, "secret-token-value") || strings.Contains(summary, "alice") {
			t.Fatalf("distribution audit summary carries token material: %q", summary)
		}
	}
	s.settle(fmt.Sprint(job["id"]))
}

// TestManagedDistributionPlainHTTPAllowList proves http:// stays refused until
// the operator allow-lists its exact host:port, and that an allowed plaintext
// HTTP distribution is marked 明文 HTTP in the audit summary.
func TestManagedDistributionPlainHTTPAllowList(t *testing.T) {
	oid := strings.Repeat("9", 40)

	// Default: every http:// source is refused as a remote field error.
	denied := newManagedTestSetup(t)
	denied.pin()
	body := map[string]any{
		"node_id": denied.node, "repo_id": denied.repos[0],
		"path": filepath.Join(denied.root, "backend"), "ref": oid,
		"remote": "http://git.internal:8080/org/app.git", "credential_ref": "",
	}
	resp := denied.h.do(http.MethodPost, "/api/v1/projects/"+denied.proj+"/distributions",
		body, denied.h.writeHeaders(denied.csrf, "http-denied-"+uuidKey()))
	if resp.status != http.StatusUnprocessableEntity || resp.errorCode() != "INVALID_BODY" {
		t.Fatalf("http without allow list: status=%d body=%s", resp.status, resp.body)
	}
	if got, _ := resp.errorField("field").(string); got != "remote" {
		t.Fatalf("http without allow list: field = %q, want remote", got)
	}

	// With the exact host:port allow-listed the same source is accepted.
	allowed := newManagedTestSetupWith(t, func(cfg *controlConfig) {
		cfg.GitHTTPAllowHosts = []string{"git.internal:8080"}
	})
	allowed.pin()
	submit := func(remote string) response {
		return allowed.h.do(http.MethodPost, "/api/v1/projects/"+allowed.proj+"/distributions", map[string]any{
			"node_id": allowed.node, "repo_id": allowed.repos[0],
			"path": filepath.Join(allowed.root, "backend"), "ref": oid,
			"remote": remote, "credential_ref": "",
		}, allowed.h.writeHeaders(allowed.csrf, "http-"+uuidKey()))
	}
	// Exact match only: another port, or the default :80 spelling, is refused.
	for _, remote := range []string{
		"http://git.internal:8081/org/app.git",
		"http://git.internal/org/app.git",
		"http://sub.git.internal:8080/org/app.git",
	} {
		if got := submit(remote); got.status != http.StatusUnprocessableEntity {
			t.Fatalf("http %q outside the allow list: status=%d body=%s", remote, got.status, got.body)
		}
	}
	ok := submit("http://git.internal:8080/org/app.git")
	if ok.status < 200 || ok.status >= 300 {
		t.Fatalf("allowed http distribution: status=%d body=%s", ok.status, ok.body)
	}
	job := allowed.managedJobOf(ok)
	marked := false
	for _, summary := range allowed.auditSummaries(provision.AuditDistRequest) {
		if strings.Contains(summary, "明文 HTTP") {
			marked = true
		}
	}
	if !marked {
		t.Fatalf("allowed http distribution audit does not mark 明文 HTTP: %v",
			allowed.auditSummaries(provision.AuditDistRequest))
	}
	allowed.settle(fmt.Sprint(job["id"]))
}

// TestArchivedRepositoryReleasesTrustedRemote pins #85 over HTTP: an archived
// logical repository keeps its history but no longer occupies its trusted
// remote, so a new repository of the same project can confirm that remote
// through all three entries — a distribution naming the source, a repository
// created with trusted_remote, and the alias endpoint — while two live
// repositories of one project still conflict.
func TestArchivedRepositoryReleasesTrustedRemote(t *testing.T) {
	s := newManagedTestSetup(t)
	s.pin()
	oid := strings.Repeat("c", 40)
	const remote = "git@example.invalid:luwu/backend.git"

	// aliasOwners lists the repositories of the project a remote is recorded
	// for, straight from the table.
	aliasOwners := func(trusted string) []string {
		t.Helper()
		rows, err := s.h.ctrl.Store().Read().QueryContext(context.Background(),
			`SELECT repo_id FROM repository_aliases
			  WHERE project_id = ? AND trusted_remote = ? ORDER BY confirmed_at ASC, id ASC`,
			s.proj, trusted)
		if err != nil {
			t.Fatalf("read alias owners: %v", err)
		}
		defer rows.Close()
		out := []string{}
		for rows.Next() {
			var repoID string
			if err := rows.Scan(&repoID); err != nil {
				t.Fatalf("scan alias owner: %v", err)
			}
			out = append(out, repoID)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("alias owner rows: %v", err)
		}
		return out
	}
	// archiveRepo gives the repository a distribution history — so DELETE
	// archives it instead of deleting it for real — and archives it.
	archiveRepo := func(repoID string) {
		t.Helper()
		now := s.h.clock.Now().UTC().UnixMilli()
		id := "hist-" + uuidKey()
		if err := s.h.writeRaw(`INSERT INTO provision_jobs
			   (id, kind, node_id, project_id, repo_id, state, error, path, remote, ref, oid,
			    credential_ref, packages_json, request_digest, created_at, started_at, finished_at, updated_at)
			 VALUES (?, 'repo_distribution', ?, ?, ?, 'succeeded', '', ?, ?, 'refs/heads/main', ?, '', '[]', ?, ?, ?, ?, ?)`,
			id, s.node, s.proj, repoID, "/srv/luwu/history/"+repoID,
			"git@example.invalid:luwu/history.git", oid, "digest-"+id, now, now, now, now); err != nil {
			t.Fatalf("insert history for %s: %v", repoID, err)
		}
		resp := s.h.lifeWrite(s.csrf, http.MethodDelete,
			"/api/v1/projects/"+s.proj+"/repositories/"+repoID, nil, "1")
		if resp.status != http.StatusOK || resp.data()["mode"] != "archived" {
			t.Fatalf("archive %s: status=%d body=%s", repoID, resp.status, resp.body)
		}
	}

	// The first repository owns the remote: a distribution names it as the
	// source and records the alias with that submission.
	first := s.distribute(s.repos[0], filepath.Join(s.root, "backend"), remote, oid)
	if first.status < 200 || first.status >= 300 {
		t.Fatalf("distribution of the first repository: status=%d body=%s", first.status, first.body)
	}
	s.settle(fmt.Sprint(s.managedJobOf(first)["id"]))
	if owners := aliasOwners(remote); len(owners) != 1 || owners[0] != s.repos[0] {
		t.Fatalf("alias owners = %v, want [%s]", owners, s.repos[0])
	}
	archiveRepo(s.repos[0])

	// 1. 分发信任来源: a new repository of the project names the same remote as
	// its source and is trusted. The archived owner no longer holds it.
	fork := s.h.mustCreateRepo(s.csrf, s.proj, "backend-fork")
	dist := s.distribute(fork, filepath.Join(s.root, "backend-fork"), remote, oid)
	if dist.status < 200 || dist.status >= 300 {
		t.Fatalf("distribution with an archived owner's remote: status=%d body=%s", dist.status, dist.body)
	}
	s.settle(fmt.Sprint(s.managedJobOf(dist)["id"]))
	if owners := aliasOwners(remote); len(owners) != 1 || owners[0] != fork {
		t.Fatalf("alias owners after the distribution = %v, want [%s]", owners, fork)
	}

	// 2. 创建仓库带 trusted_remote: the next owner of another remote is
	// archived, and the repository created with that remote is accepted.
	const frontendRemote = "git@example.invalid:luwu/frontend.git"
	frontend := s.h.mustCreateRepo(s.csrf, s.proj, "frontend")
	if r := s.distribute(frontend, filepath.Join(s.root, "frontend"), frontendRemote, oid); r.status < 200 || r.status >= 300 {
		t.Fatalf("distribution of the frontend repository: status=%d body=%s", r.status, r.body)
	} else {
		s.settle(fmt.Sprint(s.managedJobOf(r)["id"]))
	}
	archiveRepo(frontend)
	created := s.h.do(http.MethodPost, "/api/v1/projects/"+s.proj+"/repositories", map[string]any{
		"logical_key": "frontend-v2", "trusted_remote": frontendRemote,
	}, s.h.writeHeaders(s.csrf, "repo-"+uuidKey()))
	if created.status != http.StatusCreated {
		t.Fatalf("create a repository naming an archived owner's remote: status=%d body=%s",
			created.status, created.body)
	}
	view, _ := created.data()["repository"].(map[string]any)
	nextFrontend, _ := view["id"].(string)
	if nextFrontend == "" {
		t.Fatalf("created repository view = %v: %s", created.data(), created.body)
	}
	if owners := aliasOwners(frontendRemote); len(owners) != 1 || owners[0] != nextFrontend {
		t.Fatalf("alias owners of %s = %v, want [%s]", frontendRemote, owners, nextFrontend)
	}

	// 3. 确认别名: the alias endpoint accepts the remote of an archived owner
	// for a live repository.
	const docsRemote = "git@example.invalid:luwu/docs.git"
	docs := s.h.mustCreateRepo(s.csrf, s.proj, "docs-old")
	if r := s.distribute(docs, filepath.Join(s.root, "docs"), docsRemote, oid); r.status < 200 || r.status >= 300 {
		t.Fatalf("distribution of the docs repository: status=%d body=%s", r.status, r.body)
	} else {
		s.settle(fmt.Sprint(s.managedJobOf(r)["id"]))
	}
	archiveRepo(docs)
	liveDocs := s.h.mustCreateRepo(s.csrf, s.proj, "docs")
	alias := s.h.lifeWrite(s.csrf, http.MethodPost,
		"/api/v1/projects/"+s.proj+"/repositories/"+liveDocs+"/aliases",
		map[string]any{"trusted_remote": docsRemote}, "")
	if alias.status != http.StatusCreated {
		t.Fatalf("confirm an alias whose owner was archived: status=%d body=%s", alias.status, alias.body)
	}
	if owners := aliasOwners(docsRemote); len(owners) != 1 || owners[0] != liveDocs {
		t.Fatalf("alias owners of %s = %v, want [%s]", docsRemote, owners, liveDocs)
	}

	// Two live repositories of the project still cannot share one remote.
	late := s.h.mustCreateRepo(s.csrf, s.proj, "late")
	conflict := s.h.lifeWrite(s.csrf, http.MethodPost,
		"/api/v1/projects/"+s.proj+"/repositories/"+late+"/aliases",
		map[string]any{"trusted_remote": remote}, "")
	if conflict.status != http.StatusConflict || conflict.errorCode() != "REPOSITORY_ALIAS_CONFLICT" {
		t.Fatalf("alias of a remote held by a live repository: status=%d body=%s",
			conflict.status, conflict.body)
	}
	if owners := aliasOwners(remote); len(owners) != 1 || owners[0] != fork {
		t.Fatalf("alias owners after the refused alias = %v, want [%s]", owners, fork)
	}

	// Releasing a remote an archived repository held leaves an audit record.
	if got := s.auditSummaries("repository.alias_release"); len(got) == 0 {
		t.Fatal("no audit record of a released remote alias")
	}
}

// nodeRevision reads the revision a lifecycle write has to present in If-Match.
func (s *managedTestSetup) nodeRevision(nodeID string) string {
	s.h.t.Helper()
	resp := s.h.do(http.MethodGet, "/api/v1/nodes/"+nodeID, nil, nil)
	if resp.status != http.StatusOK {
		s.h.t.Fatalf("get node %s: status=%d body=%s", nodeID, resp.status, resp.body)
	}
	node, _ := resp.data()["node"].(map[string]any)
	if node == nil {
		s.h.t.Fatalf("node %s has no view: %s", nodeID, resp.body)
	}
	return fmt.Sprint(node["revision"])
}

// listedNode finds one node in the include_archived listing, which is where an
// archived node stays readable.
func (s *managedTestSetup) listedNode(nodeID string) map[string]any {
	s.h.t.Helper()
	resp := s.h.do(http.MethodGet, "/api/v1/nodes?include_archived=1", nil, nil)
	if resp.status != http.StatusOK {
		s.h.t.Fatalf("list nodes: status=%d body=%s", resp.status, resp.body)
	}
	items, _ := resp.data()["nodes"].([]any)
	for _, item := range items {
		node, _ := item.(map[string]any)
		if node != nil && node["id"] == nodeID {
			return node
		}
	}
	s.h.t.Fatalf("node %s is missing from the include_archived listing: %s", nodeID, resp.body)
	return nil
}

// nodeAddresses is the displayed connection references of a node view.
func nodeAddresses(node map[string]any) []string {
	endpoints, _ := node["endpoints"].([]any)
	out := make([]string, 0, len(endpoints))
	for _, raw := range endpoints {
		ep, _ := raw.(map[string]any)
		if ep == nil {
			continue
		}
		ref, _ := ep["connection_ref"].(string)
		out = append(out, ref)
	}
	return out
}

// TestArchivedManagedNodeReleasesItsAddressAndConnection pins #87 over HTTP: a
// node that has a managed connection is archived rather than deleted, and its
// entry point address and its host and port stop being occupied — so a new node
// registers the same connection reference and is assembled on the same machine,
// while a live registration still refuses both, and restoring the archived node
// into what somebody took in the meantime is a conflict.
func TestArchivedManagedNodeReleasesItsAddressAndConnection(t *testing.T) {
	s := newManagedTestSetup(t)
	s.pin()

	// The node has history (its pinned connection and its assembly job), so
	// DELETE archives it and returns the archived view.
	archived := s.h.lifeWrite(s.csrf, http.MethodDelete, "/api/v1/nodes/"+s.node,
		nil, s.nodeRevision(s.node))
	if archived.status != http.StatusOK || archived.data()["mode"] != "archived" {
		t.Fatalf("archive a managed node: status=%d body=%s", archived.status, archived.body)
	}
	archView, _ := archived.data()["node"].(map[string]any)
	if archView == nil || archView["archived_at"] == nil {
		t.Fatalf("archived node view lacks archived_at: %s", archived.body)
	}
	// The archived node still reports the address it was registered with: the
	// record stays readable, it just no longer holds the address.
	if got := nodeAddresses(s.listedNode(s.node)); len(got) != 1 || got[0] != managedTestConnRef {
		t.Fatalf("archived node addresses = %v, want [%s]", got, managedTestConnRef)
	}

	// A new node registers the connection reference the archived node held.
	root := filepath.Join(t.TempDir(), "next-root")
	created := s.h.do(http.MethodPost, "/api/v1/nodes", map[string]any{
		"display_name": "接手节点", "allowed_root": root, "os": "linux",
		"connection_ref": managedTestConnRef,
	}, s.h.writeHeaders(s.csrf, "node-"+uuidKey()))
	if created.status != http.StatusCreated {
		t.Fatalf("create a node on an archived node's connection reference: status=%d body=%s",
			created.status, created.body)
	}
	nextView, _ := created.data()["node"].(map[string]any)
	next, _ := nextView["id"].(string)
	if next == "" || next == s.node {
		t.Fatalf("new node id = %q: %s", next, created.body)
	}
	// The address is occupied again: a third node cannot take it while the
	// second one is live.
	third := s.h.do(http.MethodPost, "/api/v1/nodes", map[string]any{
		"display_name": "第三个节点", "allowed_root": root, "os": "linux",
		"connection_ref": managedTestConnRef,
	}, s.h.writeHeaders(s.csrf, "node-"+uuidKey()))
	if third.status != http.StatusConflict || third.errorCode() != "ENDPOINT_ALIAS_CONFLICT" {
		t.Fatalf("register an address a live node holds: status=%d body=%s", third.status, third.body)
	}

	// The machine is free as well: the new node is assembled on the same host
	// and port instead of being refused as already registered.
	prov := s.h.do(http.MethodPost, "/api/v1/nodes/"+next+"/provision",
		s.provisionBody(managedTestHost, managedTestHostKey, []string{"hc"}),
		s.h.writeHeaders(s.csrf, "prov-"+uuidKey()))
	if prov.status != http.StatusAccepted {
		t.Fatalf("assemble a new node on an archived node's host and port: status=%d body=%s",
			prov.status, prov.body)
	}
	s.settle(fmt.Sprint(s.managedJobOf(prov)["id"]))

	// Restoring the archived node while the new one holds its address and its
	// machine is refused: the archive keeps the record, not a second claim.
	blocked := s.h.lifeWrite(s.csrf, http.MethodPost, "/api/v1/nodes/"+s.node+"/restore",
		nil, s.nodeRevision(s.node))
	if blocked.status != http.StatusConflict || blocked.errorCode() != "CONFLICT" {
		t.Fatalf("restore into a taken address: status=%d body=%s", blocked.status, blocked.body)
	}
	if node := s.listedNode(s.node); node["archived_at"] == nil {
		t.Fatalf("a refused restore left the node live: %v", node)
	}

	// The new node is archived in its turn — which is what releases the address
	// and the machine again — and the archived node restores, address and all.
	released := s.h.lifeWrite(s.csrf, http.MethodDelete, "/api/v1/nodes/"+next,
		nil, s.nodeRevision(next))
	if released.status != http.StatusOK || released.data()["mode"] != "archived" {
		t.Fatalf("archive the new node: status=%d body=%s", released.status, released.body)
	}
	restored := s.h.lifeWrite(s.csrf, http.MethodPost, "/api/v1/nodes/"+s.node+"/restore",
		nil, s.nodeRevision(s.node))
	if restored.status != http.StatusOK {
		t.Fatalf("restore the archived node: status=%d body=%s", restored.status, restored.body)
	}
	nodeView, _ := restored.data()["node"].(map[string]any)
	if nodeView == nil || nodeView["archived_at"] != nil {
		t.Fatalf("restored node view = %v: %s", restored.data()["node"], restored.body)
	}
	if got := nodeAddresses(nodeView); len(got) != 1 || got[0] != managedTestConnRef {
		t.Fatalf("restored node addresses = %v, want [%s]", got, managedTestConnRef)
	}
	// The address is occupied once more, so nobody else can take it.
	late := s.h.do(http.MethodPost, "/api/v1/nodes", map[string]any{
		"display_name": "太晚的节点", "allowed_root": root, "os": "linux",
		"connection_ref": managedTestConnRef,
	}, s.h.writeHeaders(s.csrf, "node-"+uuidKey()))
	if late.status != http.StatusConflict || late.errorCode() != "ENDPOINT_ALIAS_CONFLICT" {
		t.Fatalf("register the address a restored node holds: status=%d body=%s", late.status, late.body)
	}
}

// TestArchivedNodeNoLongerPinsTheScanOfItsMachine pins #87 (3) over HTTP: a scan
// of a host a live node is pinned to compares what the host presents with the
// pinned key and refuses another one; after the node was archived the same scan
// is a candidate again, so the machine the archive released can be registered
// instead of being refused by a node nobody has any more.
func TestArchivedNodeNoLongerPinsTheScanOfItsMachine(t *testing.T) {
	s := newManagedTestSetup(t)
	s.pin()

	// The scan of a machine a node is pinned to is refused when the host
	// presents another key, and the refusal names the node whose registration
	// the key was compared with — whichever of the two guards answered first:
	// the connector comparing with the registered profile, or the handler
	// comparing with the pinned record.
	refusedFor := func(resp response, nodeID string) {
		t.Helper()
		if resp.status == http.StatusOK {
			t.Fatalf("scan of a pinned host presenting another key was accepted: %s", resp.body)
		}
		if code := resp.errorCode(); code != "HOST_KEY_MISMATCH" && code != "PROVISION_SCAN_FAILED" {
			t.Fatalf("scan refusal code = %q, want a host key pin refusal: %s", code, resp.body)
		}
		if !strings.Contains(string(resp.body), nodeID) {
			t.Fatalf("scan refusal does not name the pinned node %s: %s", nodeID, resp.body)
		}
	}

	// While the node is live, a host presenting another key is the case the pin
	// exists for.
	s.ssh.setKey(managedOtherHostKey)
	refusedFor(s.scan(managedTestCredRef), s.node)

	// The node is archived: its registration is kept for the record but no
	// longer pins the machine.
	archived := s.h.lifeWrite(s.csrf, http.MethodDelete, "/api/v1/nodes/"+s.node,
		nil, s.nodeRevision(s.node))
	if archived.status != http.StatusOK || archived.data()["mode"] != "archived" {
		t.Fatalf("archive a managed node: status=%d body=%s", archived.status, archived.body)
	}
	fresh := s.scan(managedTestCredRef)
	if fresh.status != http.StatusOK {
		t.Fatalf("scan of a machine whose only registration was archived: status=%d body=%s",
			fresh.status, fresh.body)
	}
	hostKey, _ := fresh.data()["host_key"].(string)
	if hostKey != managedOtherHostKey {
		t.Fatalf("scan host key = %q, want the key the host now presents", hostKey)
	}

	// And the machine can be registered again: the candidate the scan just
	// reported is what a new node's assembly pins.
	root := filepath.Join(t.TempDir(), "next-root")
	created := s.h.do(http.MethodPost, "/api/v1/nodes", map[string]any{
		"display_name": "接手节点", "allowed_root": root, "os": "linux",
		"connection_ref": managedTestConnRef,
	}, s.h.writeHeaders(s.csrf, "node-"+uuidKey()))
	if created.status != http.StatusCreated {
		t.Fatalf("create a node on the archived node's connection reference: status=%d body=%s",
			created.status, created.body)
	}
	nextView, _ := created.data()["node"].(map[string]any)
	next, _ := nextView["id"].(string)
	prov := s.h.do(http.MethodPost, "/api/v1/nodes/"+next+"/provision",
		s.provisionBody(managedTestHost, managedOtherHostKey, []string{"hc"}),
		s.h.writeHeaders(s.csrf, "prov-"+uuidKey()))
	if prov.status != http.StatusAccepted {
		t.Fatalf("assemble a new node on an archived node's host and port: status=%d body=%s",
			prov.status, prov.body)
	}
	s.settle(fmt.Sprint(s.managedJobOf(prov)["id"]))
	// The new registration is the pin now, and it is measured against the key
	// the person just verified.
	s.ssh.setKey(managedTestHostKey)
	refusedFor(s.scan(managedTestCredRef), next)
}
