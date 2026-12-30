package provision

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/nodeprobe"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// The fixtures below cover the two flows a person drives from the browser:
// assembling a blank node, and distributing one repository of a project onto a
// node. Everything is local: the store is a real migrated database in a
// temporary directory, the connection layer is a fake that answers the way a
// node agent does, and no network, no ssh and no package installation happens.

const (
	fxActorID   = "actor-1"
	fxWorkspace = "ws-1"
	fxProject   = "proj-1"
	fxNodeID    = "node-1"
	fxRepoID    = "repo-1"
	fxEndpoint  = "ep-1"
	fxConnRef   = "ssh:node-1"
	fxRoot      = "/srv/luwu"

	// fxHostKey is a placeholder ed25519 host key: a valid "algorithm base64"
	// line, which is all the pin comparison looks at.
	fxHostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"
	// fxOtherHostKey is a different machine answering on the same address.
	fxOtherHostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

	fxTrustedRemote = "https://git.example.test/luwu/app.git"
	fxOtherRemote   = "https://git.example.test/elsewhere/app.git"
	fxCommit        = "0123456789abcdef0123456789abcdef01234567"
)

// testClock is a monotone clock, so every write has a strictly later timestamp
// than the one before it and the store's ordering checks hold.
type testClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.at.IsZero() {
		c.at = time.UnixMilli(1_700_000_000_000)
	}
	c.at = c.at.Add(time.Millisecond)
	return c.at
}

// fakeConnector stands in for internal/managedssh.Manager. It records every
// call it is given — which is how a test proves that a refusal happened before
// anything reached the node.
type fakeConnector struct {
	dir string

	mu           sync.Mutex
	hostKey      string
	scanErr      error
	bootstrapErr error
	registerErr  error
	answers      map[string]func(context.Context, Request) (Response, error)
	calls        []Request
	payloadSizes []int64
	bootstraps   int
	scans        int
	registers    []Profile
}

func newFakeConnector(dir, hostKey string) *fakeConnector {
	return &fakeConnector{
		dir:     dir,
		hostKey: hostKey,
		answers: map[string]func(context.Context, Request) (Response, error){},
	}
}

// on installs the answer to one request. The key is the action, or
// "<action>:<package>" when one action has to answer differently per package.
func (f *fakeConnector) on(key string, fn func(context.Context, Request) (Response, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[key] = fn
}

func (f *fakeConnector) Dir() string { return f.dir }

func (f *fakeConnector) Scan(_ context.Context, _ Profile) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scans++
	return f.hostKey, f.scanErr
}

func (f *fakeConnector) Register(p Profile) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.registers = append(f.registers, p)
	return f.registerErr
}

func (f *fakeConnector) Bootstrap(_ context.Context, _ Profile) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bootstraps++
	return f.bootstrapErr
}

func (f *fakeConnector) Call(ctx context.Context, _ Profile, req Request, payload io.Reader) (Response, error) {
	var size int64
	if payload != nil {
		size, _ = io.Copy(io.Discard, payload)
	}
	f.mu.Lock()
	f.calls = append(f.calls, req)
	f.payloadSizes = append(f.payloadSizes, size)
	answer := f.answers[req.Action+":"+req.Package]
	if answer == nil {
		answer = f.answers[req.Action]
	}
	f.mu.Unlock()
	if answer == nil {
		return Response{}, errors.New("fake connector: 这个请求没有配置应答")
	}
	return answer(ctx, req)
}

func (f *fakeConnector) recordedCalls() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Request(nil), f.calls...)
}

func (f *fakeConnector) recordedSizes() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int64(nil), f.payloadSizes...)
}

// stubFetcher stands in for the central Git source: it resolves a ref to a
// commit and writes one bundle file, recording what it was asked for.
type stubFetcher struct {
	mu         sync.Mutex
	resolveOID string
	resolveErr error
	bundleBody string
	bundleErr  error
	resolved   []FetchInput
	bundled    []string
	dir        string
}

func (f *stubFetcher) Resolve(_ context.Context, in FetchInput) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolved = append(f.resolved, in)
	if f.resolveErr != nil {
		return "", f.resolveErr
	}
	return f.resolveOID, nil
}

func (f *stubFetcher) Bundle(_ context.Context, in FetchInput, oid string) (Bundle, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bundled = append(f.bundled, oid)
	if f.bundleErr != nil {
		return Bundle{}, f.bundleErr
	}
	body := f.bundleBody
	if body == "" {
		body = "# v2 git bundle\n" + oid + "\n"
	}
	path := filepath.Join(f.dir, "bundle-"+oid+".bundle")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		return Bundle{}, err
	}
	return Bundle{Path: path, Size: int64(len(body)), OID: oid, Detail: "stub"}, nil
}

// stubProbe stands in for the node runtime observation.
type stubProbe struct {
	mu  sync.Mutex
	obs nodeprobe.Observation
	err error
	req []nodeprobe.Request
}

func (p *stubProbe) Observe(_ context.Context, req nodeprobe.Request) (nodeprobe.Observation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.req = append(p.req, req)
	if p.err != nil {
		return nodeprobe.Observation{}, p.err
	}
	return p.obs, nil
}

// runnerFixture is one migrated store with one project, one node, one logical
// repository and the staged packages a node assembly needs.
type runnerFixture struct {
	t     *testing.T
	store *sqlite.Store
	conn  *fakeConnector
	git   *stubFetcher
	probe *stubProbe
	svc   *Service
	clock *testClock
	dir   string

	digests map[string]string
}

func newRunnerFixture(t *testing.T) *runnerFixture {
	t.Helper()
	dir := t.TempDir()
	store, err := sqlite.Open(sqlite.Config{Path: filepath.Join(dir, "luwu.db")})
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("迁移: %v", err)
	}

	f := &runnerFixture{t: t, store: store, dir: dir, clock: &testClock{}}
	f.conn = newFakeConnector(dir, fxHostKey)
	f.git = &stubFetcher{dir: dir, resolveOID: fxCommit}
	f.probe = &stubProbe{}
	f.digests = stagePackages(t, dir)
	f.seed(ctx)
	return f
}

// seed writes the smallest world a job can exist in: one personal workspace,
// one project, one node with one entry point, one logical repository with a
// remote a person confirmed, and the managed connection of that node.
func (f *runnerFixture) seed(ctx context.Context) {
	f.t.Helper()
	now := int64(1_700_000_000_000)
	err := f.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		rows := []struct {
			stmt string
			args []any
		}{
			{`INSERT INTO actors (id, display_name, created_at) VALUES (?, ?, ?)`,
				[]any{fxActorID, "操作者", now}},
			{`INSERT INTO workspaces (id, owner_actor_id, kind, display_name, created_at)
			  VALUES (?, ?, 'personal', ?, ?)`,
				[]any{fxWorkspace, fxActorID, "个人", now}},
			{`INSERT INTO projects (id, workspace_id, owner_actor_id, name, revision, created_at, updated_at)
			  VALUES (?, ?, ?, ?, 1, ?, ?)`,
				[]any{fxProject, fxWorkspace, fxActorID, "项目", now, now}},
			{`INSERT INTO nodes (id, workspace_id, owner_actor_id, display_name, identity_state, os,
			                     allowed_root, revision, created_at, updated_at)
			  VALUES (?, ?, ?, ?, 'unverified', 'linux', ?, 1, ?, ?)`,
				[]any{fxNodeID, fxWorkspace, fxActorID, "节点", fxRoot, now, now}},
			{`INSERT INTO node_endpoints (id, node_id, connection_ref, state, revision, created_at, updated_at)
			  VALUES (?, ?, ?, 'pending', 1, ?, ?)`,
				[]any{fxEndpoint, fxNodeID, fxConnRef, now, now}},
			{`INSERT INTO repositories (id, project_id, logical_key, revision, created_at, updated_at)
			  VALUES (?, ?, 'app', 1, ?, ?)`,
				[]any{fxRepoID, fxProject, now, now}},
			{`INSERT INTO repositories (id, project_id, logical_key, revision, created_at, updated_at)
			  VALUES ('repo-2', ?, 'other', 1, ?, ?)`,
				[]any{fxProject, now, now}},
			{`INSERT INTO repository_aliases (id, repo_id, project_id, trusted_remote, confirmed_by, confirmed_at)
			  VALUES ('alias-1', ?, ?, ?, ?, ?)`,
				[]any{fxRepoID, fxProject, fxTrustedRemote, fxActorID, now}},
			{`INSERT INTO repository_aliases (id, repo_id, project_id, trusted_remote, confirmed_by, confirmed_at)
			  VALUES ('alias-2', 'repo-2', ?, ?, ?, ?)`,
				[]any{fxProject, fxOtherRemote, fxActorID, now}},
		}
		for _, row := range rows {
			if _, err := tx.ExecContext(ctx, row.stmt, row.args...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		f.t.Fatalf("写入测试世界: %v", err)
	}
	if err := f.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return f.store.InsertProvisionProfile(ctx, tx, sqlite.ProvisionProfile{
			NodeID: fxNodeID, ConnectionRef: fxConnRef, Host: "10.0.0.5", Port: 22, User: "luwu",
			CredentialRef: "agent", HostKey: fxHostKey, AllowedRoot: fxRoot,
			CreatedAt: now, UpdatedAt: now,
		})
	}); err != nil {
		f.t.Fatalf("登记受管连接: %v", err)
	}
}

// service builds the service under test over the fixture's connector, git
// source and probe.
func (f *runnerFixture) service(probe nodeprobe.Probe) *Service {
	f.t.Helper()
	svc := New(Options{
		Store:     f.store,
		Connector: f.conn,
		Git:       f.git,
		Probe:     probe,
		WorkRoot:  filepath.Join(f.dir, "work"),
		Now:       f.clock.Now,
	})
	if svc == nil {
		f.t.Fatal("服务没有建起来")
	}
	f.svc = svc
	f.t.Cleanup(svc.Close)
	return svc
}

// stagePackages writes the staged package directory an operator prepares:
// DIR/packages/linux-amd64/<name> with a .version and a .sha256 beside each.
func stagePackages(t *testing.T, dir string) map[string]string {
	t.Helper()
	versions := map[string]string{
		PackageHC:    HCPinnedVersion,
		PackageGit:   "2.45.2",
		PackageCodex: "1.0.0",
	}
	digests := map[string]string{}
	for _, arch := range []string{"amd64"} {
		pkgDir := filepath.Join(dir, "packages", "linux-"+arch)
		if err := os.MkdirAll(pkgDir, 0o700); err != nil {
			t.Fatalf("创建预置包目录: %v", err)
		}
		for name, version := range versions {
			body := []byte("payload of " + name + " " + version + "\n")
			sum := sha256.Sum256(body)
			digest := hex.EncodeToString(sum[:])
			if err := os.WriteFile(filepath.Join(pkgDir, name), body, 0o600); err != nil {
				t.Fatalf("写入预置包: %v", err)
			}
			if err := os.WriteFile(filepath.Join(pkgDir, name+".version"), []byte(version+"\n"), 0o600); err != nil {
				t.Fatalf("写入版本: %v", err)
			}
			if err := os.WriteFile(filepath.Join(pkgDir, name+".sha256"), []byte(digest+"  "+name+"\n"), 0o600); err != nil {
				t.Fatalf("写入摘要: %v", err)
			}
			digests[arch+"/"+name] = digest
		}
	}
	return digests
}

// newNodeJob records a queued node assembly with its step plan, exactly as the
// HTTP layer does: the record exists before any worker runs.
func (f *runnerFixture) newNodeJob(packages ...string) string {
	f.t.Helper()
	if len(packages) == 0 {
		packages = []string{PackageHC, PackageGit, PackageCodex}
	}
	now := f.clock.Now().UTC().UnixMilli()
	id := "job-node-" + strings.Join(packages, "-")
	err := f.store.WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		if err := f.store.InsertProvisionJob(ctx, tx, sqlite.ProvisionJob{
			ID: id, Kind: sqlite.ProvKindNodeProvision, NodeID: fxNodeID,
			State: sqlite.ProvQueued, PackagesJSON: PackagesJSON(packages),
			RequestDigest: "digest-node-" + id, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return f.store.InsertProvisionSteps(ctx, tx, StepsOfJob(id, NodeSteps(packages), now))
	})
	if err != nil {
		f.t.Fatalf("记录装配作业: %v", err)
	}
	return id
}

// newDistributionJob records a queued repository distribution.
func (f *runnerFixture) newDistributionJob(id, repoID, remote, ref, path string) string {
	f.t.Helper()
	now := f.clock.Now().UTC().UnixMilli()
	projectID := fxProject
	err := f.store.WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		if err := f.store.InsertProvisionJob(ctx, tx, sqlite.ProvisionJob{
			ID: id, Kind: sqlite.ProvKindRepoDistribution, NodeID: fxNodeID,
			ProjectID: &projectID, RepoID: &repoID, State: sqlite.ProvQueued,
			Path: path, Remote: remote, Ref: ref, PackagesJSON: "[]",
			RequestDigest: "digest-dist-" + id, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return f.store.InsertProvisionSteps(ctx, tx, StepsOfJob(id, DistributionSteps(), now))
	})
	if err != nil {
		f.t.Fatalf("记录分发作业: %v", err)
	}
	return id
}

// run starts a recorded job and waits for it to reach a state that is not
// queued or running.
func (f *runnerFixture) run(jobID string) *sqlite.ProvisionJob {
	f.t.Helper()
	f.svc.Enqueue(jobID)
	return f.await(jobID)
}

func (f *runnerFixture) await(jobID string) *sqlite.ProvisionJob {
	f.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		job, err := f.store.ProvisionJob(context.Background(), f.store.Read(), jobID)
		if err != nil {
			f.t.Fatalf("读取作业: %v", err)
		}
		if job.State != sqlite.ProvQueued && job.State != sqlite.ProvRunning {
			return job
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("作业 %s 没有在 10 秒内结束（state=%s）", jobID, job.State)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (f *runnerFixture) stepStates(jobID string) ([]string, []sqlite.ProvisionStep) {
	f.t.Helper()
	steps, err := f.store.ProvisionJobSteps(context.Background(), f.store.Read(), jobID)
	if err != nil {
		f.t.Fatalf("读取步骤: %v", err)
	}
	out := make([]string, 0, len(steps))
	for _, s := range steps {
		out = append(out, s.State)
	}
	return out, steps
}

func (f *runnerFixture) stepDetail(steps []sqlite.ProvisionStep, name string) string {
	for _, s := range steps {
		if s.Name == name {
			return s.Detail
		}
	}
	return ""
}

// installAnswers makes the fake node answer inventory and install the way the
// node agent does.
func (f *runnerFixture) installAnswers() {
	f.conn.on(ActionInventory, func(context.Context, Request) (Response, error) {
		return Response{
			OS: "linux", Arch: "amd64",
			Tools: []Tool{{Name: PackageHC, Version: HCPinnedVersion, Available: true}},
		}, nil
	})
	f.conn.on(ActionInstall, func(_ context.Context, req Request) (Response, error) {
		return Response{Install: &Installation{
			Package: req.Package, Version: req.Version, SHA256: req.SHA256,
			Format: req.Format, Changed: true, Verified: true,
		}}, nil
	})
}

func TestNodeProvisionInstallsWhatTheNodeReportedAndLeavesIdentityUnverified(t *testing.T) {
	f := newRunnerFixture(t)
	f.installAnswers()
	f.service(nil)

	job := f.run(f.newNodeJob())
	if job.State != sqlite.ProvSucceeded {
		t.Fatalf("作业状态 = %s，期望 succeeded（%s）", job.State, job.Error)
	}
	states, steps := f.stepStates(job.ID)
	want := []string{"succeeded", "succeeded", "succeeded", "succeeded", "succeeded", "succeeded", "skipped"}
	if strings.Join(states, ",") != strings.Join(want, ",") {
		t.Fatalf("步骤状态 = %v，期望 %v", states, want)
	}

	calls := f.conn.recordedCalls()
	if len(calls) != 4 {
		t.Fatalf("节点调用数 = %d，期望 1 次清单 + 3 次安装", len(calls))
	}
	if calls[0].Action != ActionInventory {
		t.Fatalf("第一次调用是 %s，期望先读清单", calls[0].Action)
	}
	for i, name := range []string{PackageHC, PackageGit, PackageCodex} {
		got := calls[i+1]
		if got.Action != ActionInstall || got.Package != name {
			t.Fatalf("第 %d 次安装请求 = %+v", i+1, got)
		}
		wantFormat := FormatFile
		if name == PackageGit {
			wantFormat = FormatTar
		}
		if got.Format != wantFormat {
			t.Errorf("包 %s 的形态 = %q，期望 %q", name, got.Format, wantFormat)
		}
		if got.SHA256 != f.digests["amd64/"+name] {
			t.Errorf("包 %s 的摘要 = %q，期望 %q", name, got.SHA256, f.digests["amd64/"+name])
		}
		if got.Root != fxRoot {
			t.Errorf("包 %s 的根目录 = %q，期望 %q", name, got.Root, fxRoot)
		}
	}
	sizes := f.conn.recordedSizes()
	if len(sizes) != 4 {
		t.Fatalf("负载大小记录 = %v，期望 1 次无负载的清单加 3 次安装", sizes)
	}
	if sizes[0] != 0 {
		t.Errorf("清单请求带了 %d 字节负载，期望不带", sizes[0])
	}
	for i, size := range sizes[1:] {
		if size <= 0 {
			t.Errorf("第 %d 次安装的负载是空的", i+1)
		}
	}

	// The probe was not configured: the step says so and nothing was confirmed.
	detail := f.stepDetail(steps, StepProbe)
	if !strings.Contains(detail, "不能调度") {
		t.Errorf("未配置观测时的说明 = %q，期望明确说该节点不能调度", detail)
	}
	node, err := f.store.Node(context.Background(), f.store.Read(), fxNodeID)
	if err != nil {
		t.Fatalf("读取节点: %v", err)
	}
	if node.IdentityState != "unverified" || node.CapabilitySnapshotID != nil {
		t.Fatalf("装配成功不能把节点记成已认证：identity=%s snapshot=%v",
			node.IdentityState, node.CapabilitySnapshotID)
	}
}

func TestHostKeyMismatchStopsBeforeAnyWrite(t *testing.T) {
	f := newRunnerFixture(t)
	f.installAnswers()
	f.conn.hostKey = fxOtherHostKey
	f.service(nil)

	job := f.run(f.newNodeJob())
	if job.State != sqlite.ProvFailed {
		t.Fatalf("作业状态 = %s，期望 failed", job.State)
	}
	states, steps := f.stepStates(job.ID)
	want := []string{"failed", "skipped", "skipped", "skipped", "skipped", "skipped", "skipped"}
	if strings.Join(states, ",") != strings.Join(want, ",") {
		t.Fatalf("步骤状态 = %v，期望 %v", states, want)
	}
	detail := f.stepDetail(steps, StepVerifyHostKey)
	if !strings.Contains(detail, "主机指纹不匹配") {
		t.Errorf("失败说明 = %q，期望说明指纹不匹配", detail)
	}
	if calls := f.conn.recordedCalls(); len(calls) != 0 {
		t.Fatalf("指纹不匹配后仍然调用了节点：%+v", calls)
	}
	if f.conn.bootstraps != 0 {
		t.Fatalf("指纹不匹配后仍然做了 bootstrap")
	}
	records, err := f.store.AuditEvents(context.Background(), f.store.Read(), AuditJob, 20)
	if err != nil {
		t.Fatalf("读取审计: %v", err)
	}
	var denied bool
	for _, rec := range records {
		if rec.Result == "denied" && strings.Contains(rec.Summary, "主机指纹不匹配") {
			denied = true
		}
	}
	if !denied {
		t.Fatalf("主机指纹不匹配没有留下 denied 的审计：%+v", records)
	}
}

func TestAssemblyWithoutARegisteredConnectionIsRefused(t *testing.T) {
	f := newRunnerFixture(t)
	f.installAnswers()
	f.service(nil)
	// Remove the registration by writing a node without one in a fresh store is
	// not possible: the row is pinned and never deleted. Instead the job is
	// recorded for a node that has no profile, which is the shape a person sees
	// when they never registered one.
	ctx := context.Background()
	now := f.clock.Now().UTC().UnixMilli()
	second := "node-2"
	err := f.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO nodes (id, workspace_id, owner_actor_id, display_name, identity_state, os,
			                    allowed_root, revision, created_at, updated_at)
			 VALUES (?, ?, ?, '未登记节点', 'unverified', 'linux', ?, 1, ?, ?)`,
			second, fxWorkspace, fxActorID, fxRoot, now, now); err != nil {
			return err
		}
		id := "job-no-profile"
		if err := f.store.InsertProvisionJob(ctx, tx, sqlite.ProvisionJob{
			ID: id, Kind: sqlite.ProvKindNodeProvision, NodeID: second,
			State: sqlite.ProvQueued, PackagesJSON: PackagesJSON([]string{PackageHC}),
			RequestDigest: "digest-no-profile", CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		return f.store.InsertProvisionSteps(ctx, tx, StepsOfJob(id, NodeSteps([]string{PackageHC}), now))
	})
	if err != nil {
		t.Fatalf("准备未登记节点: %v", err)
	}
	job := f.run("job-no-profile")
	if job.State != sqlite.ProvFailed {
		t.Fatalf("作业状态 = %s，期望 failed", job.State)
	}
	_, steps := f.stepStates(job.ID)
	if detail := f.stepDetail(steps, StepVerifyHostKey); !strings.Contains(detail, "没有登记受管连接") {
		t.Errorf("失败说明 = %q，期望说明节点没有登记受管连接", detail)
	}
	if calls := f.conn.recordedCalls(); len(calls) != 0 {
		t.Fatalf("没有登记受管连接时仍然调用了节点：%+v", calls)
	}
}

func TestInstallRefusesAPackageWhoseContentDoesNotMatchItsDigest(t *testing.T) {
	f := newRunnerFixture(t)
	f.installAnswers()
	// The staged hc no longer matches its .sha256: the file changed after the
	// operator staged it.
	path := filepath.Join(f.dir, "packages", "linux-amd64", PackageHC)
	if err := os.WriteFile(path, []byte("tampered\n"), 0o600); err != nil {
		t.Fatalf("改写预置包: %v", err)
	}
	f.service(nil)

	job := f.run(f.newNodeJob(PackageHC))
	if job.State != sqlite.ProvFailed {
		t.Fatalf("作业状态 = %s，期望 failed", job.State)
	}
	_, steps := f.stepStates(job.ID)
	if detail := f.stepDetail(steps, StepInstallPrefix+PackageHC); !strings.Contains(detail, "不一致") {
		t.Errorf("失败说明 = %q，期望说明摘要不一致", detail)
	}
	for _, call := range f.conn.recordedCalls() {
		if call.Action == ActionInstall {
			t.Fatalf("摘要不一致的包仍然被发给了节点：%+v", call)
		}
	}
}

func TestAssemblyRefusesAnHCAtAnotherVersion(t *testing.T) {
	f := newRunnerFixture(t)
	f.installAnswers()
	version := filepath.Join(f.dir, "packages", "linux-amd64", PackageHC+".version")
	if err := os.WriteFile(version, []byte("0.1.24\n"), 0o600); err != nil {
		t.Fatalf("改写版本: %v", err)
	}
	f.service(nil)

	job := f.run(f.newNodeJob(PackageHC))
	if job.State != sqlite.ProvFailed {
		t.Fatalf("作业状态 = %s，期望 failed", job.State)
	}
	_, steps := f.stepStates(job.ID)
	if detail := f.stepDetail(steps, StepInstallPrefix+PackageHC); !strings.Contains(detail, HCPinnedVersion) {
		t.Errorf("失败说明 = %q，期望说明 hc 固定在 %s", detail, HCPinnedVersion)
	}
	for _, call := range f.conn.recordedCalls() {
		if call.Action == ActionInstall {
			t.Fatalf("非固定版本的 hc 仍然被安装：%+v", call)
		}
	}
}

func TestDistributionRequiresAConfirmedTrustedRemote(t *testing.T) {
	f := newRunnerFixture(t)
	f.service(nil)
	id := f.newDistributionJob("job-dist-untrusted", fxRepoID, fxOtherRemote, fxCommit, "/srv/luwu/repos/app")

	job := f.run(id)
	if job.State != sqlite.ProvFailed {
		t.Fatalf("作业状态 = %s，期望 failed", job.State)
	}
	_, steps := f.stepStates(job.ID)
	if detail := f.stepDetail(steps, StepResolveSource); !strings.Contains(detail, "不是该仓库已确认的可信来源") {
		t.Errorf("失败说明 = %q，期望拒绝未确认的远端", detail)
	}
	if len(f.git.resolved) != 0 || len(f.git.bundled) != 0 {
		t.Fatalf("未确认的远端仍然被拉取：%+v", f.git.resolved)
	}
	for _, call := range f.conn.recordedCalls() {
		if call.Action == ActionDistribute {
			t.Fatalf("未确认的远端仍然被分发：%+v", call)
		}
	}
}

func TestDistributionRefusesAPathOutsideTheAllowedRoot(t *testing.T) {
	f := newRunnerFixture(t)
	f.service(nil)
	id := f.newDistributionJob("job-dist-outside", fxRepoID, fxTrustedRemote, fxCommit, "/etc/cron.d")

	job := f.run(id)
	if job.State != sqlite.ProvFailed {
		t.Fatalf("作业状态 = %s，期望 failed", job.State)
	}
	_, steps := f.stepStates(job.ID)
	if detail := f.stepDetail(steps, StepResolveSource); !strings.Contains(detail, "不在节点授权根目录内") {
		t.Errorf("失败说明 = %q，期望拒绝越界路径", detail)
	}
	if len(f.git.bundled) != 0 {
		t.Fatalf("越界路径仍然生成了 bundle：%v", f.git.bundled)
	}
}

func TestDistributionPinsTheCommitAndLeavesAPendingBinding(t *testing.T) {
	f := newRunnerFixture(t)
	f.conn.on(ActionDistribute, func(_ context.Context, req Request) (Response, error) {
		return Response{
			Head:  req.OID,
			Dirty: false,
			Distributed: &Distribution{
				Path: req.Path, Branch: "luwu-baseline", Head: req.OID, Changed: true, Verified: true,
			},
		}, nil
	})
	f.service(nil)

	id := f.newDistributionJob("job-dist-ok", fxRepoID, fxTrustedRemote, "main", fxRoot+"/repos/app")
	job := f.run(id)
	if job.State != sqlite.ProvSucceeded {
		t.Fatalf("作业状态 = %s，期望 succeeded（%s）", job.State, job.Error)
	}
	states, _ := f.stepStates(job.ID)
	want := []string{"succeeded", "succeeded", "succeeded", "succeeded", "succeeded"}
	if strings.Join(states, ",") != strings.Join(want, ",") {
		t.Fatalf("步骤状态 = %v，期望 %v", states, want)
	}

	// The ref was resolved to one commit and pinned in the record.
	stored, err := f.store.ProvisionJob(context.Background(), f.store.Read(), id)
	if err != nil {
		t.Fatalf("读取作业: %v", err)
	}
	if stored.OID != fxCommit {
		t.Errorf("固定提交 = %q，期望 %q", stored.OID, fxCommit)
	}
	if len(f.git.bundled) != 1 || f.git.bundled[0] != fxCommit {
		t.Fatalf("bundle 的提交 = %v，期望只有固定的 %s", f.git.bundled, fxCommit)
	}
	if stored.Head == nil || *stored.Head != fxCommit {
		t.Errorf("作业记录的 head = %v，期望 %s", stored.Head, fxCommit)
	}
	if stored.Dirty == nil || *stored.Dirty {
		t.Errorf("作业记录的 dirty = %v，期望 false", stored.Dirty)
	}

	// What reached the node is the pinned commit and the bundle's own digest.
	calls := f.conn.recordedCalls()
	if len(calls) != 1 || calls[0].Action != ActionDistribute {
		t.Fatalf("节点调用 = %+v，期望只有一次分发", calls)
	}
	if calls[0].OID != fxCommit {
		t.Errorf("分发请求的提交 = %q，期望 %q", calls[0].OID, fxCommit)
	}
	if calls[0].SHA256 == "" {
		t.Error("分发请求没有带 bundle 的摘要")
	}
	if calls[0].Root != fxRoot {
		t.Errorf("分发请求的根目录 = %q，期望 %q", calls[0].Root, fxRoot)
	}
	if sizes := f.conn.recordedSizes(); len(sizes) != 1 || sizes[0] == 0 {
		t.Fatalf("分发的负载大小 = %v，期望发了 bundle", sizes)
	}

	// A binding is left pending, never confirmed by a job.
	if stored.BindingID == nil {
		t.Fatal("分发没有留下绑定")
	}
	binding, err := f.store.Binding(context.Background(), f.store.Read(), *stored.BindingID)
	if err != nil {
		t.Fatalf("读取绑定: %v", err)
	}
	if binding.State != bindingPending {
		t.Errorf("绑定状态 = %q，期望 pending（作业不确认绑定）", binding.State)
	}
	if binding.ObservedHead == nil || *binding.ObservedHead != fxCommit {
		t.Errorf("绑定的观测 head = %v，期望 %s", binding.ObservedHead, fxCommit)
	}
	if binding.CanonicalPath != fxRoot+"/repos/app" {
		t.Errorf("绑定的路径 = %q", binding.CanonicalPath)
	}
	if binding.Revision != 1 {
		t.Errorf("绑定的 revision = %d，期望 1", binding.Revision)
	}

	// The bundle transfer file is cleaned up: what the job carried is the
	// record, not a file left behind on the control machine.
	if _, err := os.Stat(filepath.Join(f.dir, "bundle-"+fxCommit+".bundle")); !os.IsNotExist(err) {
		t.Errorf("bundle 传输文件没有清理：%v", err)
	}
}

func TestDistributionNeverRewritesAnExistingBinding(t *testing.T) {
	f := newRunnerFixture(t)
	f.conn.on(ActionDistribute, func(_ context.Context, req Request) (Response, error) {
		return Response{
			Head: req.OID,
			Distributed: &Distribution{
				Path: req.Path, Branch: "luwu-baseline", Head: req.OID, Changed: false, Verified: true,
			},
		}, nil
	})
	f.service(nil)

	path := fxRoot + "/repos/app"
	first := f.run(f.newDistributionJob("job-dist-1", fxRepoID, fxTrustedRemote, fxCommit, path))
	if first.State != sqlite.ProvSucceeded || first.BindingID == nil {
		t.Fatalf("第一次分发没有成功：%s（%s）", first.State, first.Error)
	}
	before, err := f.store.Binding(context.Background(), f.store.Read(), *first.BindingID)
	if err != nil {
		t.Fatalf("读取绑定: %v", err)
	}

	second := f.run(f.newDistributionJob("job-dist-2", fxRepoID, fxTrustedRemote, fxCommit, path))
	if second.State != sqlite.ProvSucceeded {
		t.Fatalf("第二次分发状态 = %s，期望 succeeded（%s）", second.State, second.Error)
	}
	if second.BindingID == nil || *second.BindingID != before.ID {
		t.Fatalf("第二次分发新建了绑定：%v，期望复用 %s", second.BindingID, before.ID)
	}
	after, err := f.store.Binding(context.Background(), f.store.Read(), before.ID)
	if err != nil {
		t.Fatalf("读取绑定: %v", err)
	}
	if after.Revision != before.Revision || after.State != before.State {
		t.Fatalf("已有绑定被改写：revision %d→%d state %s→%s",
			before.Revision, after.Revision, before.State, after.State)
	}

	// Another repository claiming the same path is a conflict, not an overwrite.
	clash := f.run(f.newDistributionJob("job-dist-clash", "repo-2", fxOtherRemote, fxCommit, path))
	if clash.State != sqlite.ProvFailed {
		t.Fatalf("另一个仓库占同一路径的状态 = %s，期望 failed", clash.State)
	}
	if clash.BindingID != nil {
		t.Fatalf("冲突时仍然留下了绑定：%v", *clash.BindingID)
	}
	_, steps := f.stepStates(clash.ID)
	if detail := f.stepDetail(steps, StepBinding); !strings.Contains(detail, "已绑定") {
		t.Errorf("冲突说明 = %q，期望说明该路径已绑定", detail)
	}
}

func TestAnUnknownOutcomeKeepsTheNodeLocked(t *testing.T) {
	f := newRunnerFixture(t)
	f.installAnswers()
	// The node answered the inventory, then the connection dropped in the
	// middle of the install: whether anything landed is not known.
	f.conn.on(ActionInstall, func(context.Context, Request) (Response, error) {
		return Response{}, errors.New("ssh: connection reset by peer")
	})
	f.service(nil)

	job := f.run(f.newNodeJob(PackageHC))
	if job.State != sqlite.ProvUnknown {
		t.Fatalf("作业状态 = %s，期望 unknown（远端写入结果不明不能算失败）", job.State)
	}
	states, steps := f.stepStates(job.ID)
	// The step that was in flight never concluded: it stays running with the
	// reason beside it, and nothing behind it ran.
	want := []string{"succeeded", "succeeded", "succeeded", "running", "skipped"}
	if strings.Join(states, ",") != strings.Join(want, ",") {
		t.Fatalf("步骤状态 = %v，期望 %v", states, want)
	}
	detail := f.stepDetail(steps, StepInstallPrefix+PackageHC)
	if !strings.Contains(detail, "结果未知") || !strings.Contains(detail, "节点保持锁定") {
		t.Errorf("结果未知的说明 = %q，期望说明结果未知且节点保持锁定", detail)
	}
	if states[4] != sqlite.StepSkipped || f.stepDetail(steps, StepProbe) == "" {
		t.Errorf("结果未知之后的步骤没有被标为跳过：%v", states[4:])
	}

	// The node is still locked: one unfinished job per node.
	now := f.clock.Now().UTC().UnixMilli()
	err := f.store.WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		return f.store.InsertProvisionJob(ctx, tx, sqlite.ProvisionJob{
			ID: "job-second", Kind: sqlite.ProvKindNodeProvision, NodeID: fxNodeID,
			State: sqlite.ProvQueued, PackagesJSON: PackagesJSON([]string{PackageHC}),
			RequestDigest: "digest-second", CreatedAt: now, UpdatedAt: now,
		})
	})
	if !errors.Is(err, sqlite.ErrConflict) {
		t.Fatalf("结果未知时仍能提交第二个作业：err=%v", err)
	}
	for _, call := range f.conn.recordedCalls() {
		if call.Action == ActionInstall && call.Package == PackageGit {
			t.Fatal("结果未知之后仍然继续安装下一个包")
		}
	}
}

func TestANodeThatRefusesIsADefiniteFailureAndReleasesTheNode(t *testing.T) {
	f := newRunnerFixture(t)
	f.installAnswers()
	f.conn.on(ActionInstall, func(_ context.Context, req Request) (Response, error) {
		return Response{
			Action: ActionInstall,
			Error:  "digest-mismatch: 负载摘要与请求不一致",
			Code:   "digest-mismatch",
		}, errors.New("节点报告 install 失败：digest-mismatch")
	})
	f.service(nil)

	job := f.run(f.newNodeJob(PackageHC))
	if job.State != sqlite.ProvFailed {
		t.Fatalf("作业状态 = %s，期望 failed（节点有明确回执）", job.State)
	}
	states, steps := f.stepStates(job.ID)
	if states[3] != sqlite.StepFailed {
		t.Fatalf("安装步骤状态 = %s，期望 failed", states[3])
	}
	if detail := f.stepDetail(steps, StepInstallPrefix+PackageHC); !strings.Contains(detail, "digest-mismatch") {
		t.Errorf("失败说明 = %q，期望带上节点的回执", detail)
	}

	// A definite failure releases the node for the next submission.
	now := f.clock.Now().UTC().UnixMilli()
	err := f.store.WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		return f.store.InsertProvisionJob(ctx, tx, sqlite.ProvisionJob{
			ID: "job-after-failure", Kind: sqlite.ProvKindNodeProvision, NodeID: fxNodeID,
			State: sqlite.ProvQueued, PackagesJSON: PackagesJSON([]string{PackageHC}),
			RequestDigest: "digest-after-failure", CreatedAt: now, UpdatedAt: now,
		})
	})
	if err != nil {
		t.Fatalf("明确失败后节点仍然被锁住：%v", err)
	}
}

func TestBootstrapWithoutAnAnswerIsUnknown(t *testing.T) {
	f := newRunnerFixture(t)
	f.installAnswers()
	f.conn.bootstrapErr = errors.New("ssh: i/o timeout")
	f.service(nil)

	job := f.run(f.newNodeJob(PackageHC))
	if job.State != sqlite.ProvUnknown {
		t.Fatalf("作业状态 = %s，期望 unknown", job.State)
	}
	states, _ := f.stepStates(job.ID)
	want := []string{"succeeded", "running", "skipped", "skipped", "skipped"}
	if strings.Join(states, ",") != strings.Join(want, ",") {
		t.Fatalf("步骤状态 = %v，期望 %v", states, want)
	}
	if calls := f.conn.recordedCalls(); len(calls) != 0 {
		t.Fatalf("bootstrap 结果未知后仍然调用了节点：%+v", calls)
	}
}

func TestAProbeThatCannotObserveLeavesTheNodeUnverified(t *testing.T) {
	f := newRunnerFixture(t)
	f.installAnswers()
	probe := &stubProbe{err: nodeprobe.ErrUnavailable}
	f.service(probe)

	job := f.run(f.newNodeJob(PackageHC))
	if job.State != sqlite.ProvSucceeded {
		t.Fatalf("作业状态 = %s，期望 succeeded（安装本身成功）", job.State)
	}
	states, steps := f.stepStates(job.ID)
	if states[len(states)-1] != sqlite.StepSkipped {
		t.Fatalf("观测步骤状态 = %s，期望 skipped", states[len(states)-1])
	}
	if detail := f.stepDetail(steps, StepProbe); !strings.Contains(detail, "不能调度") {
		t.Errorf("观测不可用的说明 = %q，期望明确说该节点不能调度", detail)
	}
	node, err := f.store.Node(context.Background(), f.store.Read(), fxNodeID)
	if err != nil {
		t.Fatalf("读取节点: %v", err)
	}
	if node.IdentityState != "unverified" || node.CapabilitySnapshotID != nil {
		t.Fatalf("观测不可用时节点被记成已认证：identity=%s snapshot=%v",
			node.IdentityState, node.CapabilitySnapshotID)
	}
	snaps, err := f.store.ListCapabilitySnapshots(context.Background(), f.store.Read(), fxNodeID, 10)
	if err != nil {
		t.Fatalf("读取能力快照: %v", err)
	}
	if len(snaps) != 0 {
		t.Fatalf("观测不可用时仍然写了能力快照：%+v", snaps)
	}
}

func TestAProbeThatDoesNotConfirmIdentityRecordsTheObservationOnly(t *testing.T) {
	f := newRunnerFixture(t)
	f.installAnswers()
	probe := &stubProbe{obs: nodeprobe.Observation{
		ConnectionRef:   fxConnRef,
		ConnectionEpoch: "managed-epoch-1",
		Generation:      3,
		Version:         "0.2.0",
		Decision:        "compatible",
		Result:          "unknown",
		ObservedAt:      time.UnixMilli(1_700_000_000_500),
	}}
	f.service(probe)

	job := f.run(f.newNodeJob(PackageHC))
	if job.State != sqlite.ProvSucceeded {
		t.Fatalf("作业状态 = %s，期望 succeeded", job.State)
	}
	_, steps := f.stepStates(job.ID)
	detail := f.stepDetail(steps, StepProbe)
	if !strings.Contains(detail, "identity=unconfirmed") || !strings.Contains(detail, "不能调度") {
		t.Errorf("观测结论 = %q，期望说明身份未确认且不能调度", detail)
	}

	snaps, err := f.store.ListCapabilitySnapshots(context.Background(), f.store.Read(), fxNodeID, 10)
	if err != nil {
		t.Fatalf("读取能力快照: %v", err)
	}
	if len(snaps) != 1 || snaps[0].Source != sqlite.SourceNodeObserved {
		t.Fatalf("能力快照 = %+v，期望一条 node_observed 观测", snaps)
	}
	node, err := f.store.Node(context.Background(), f.store.Read(), fxNodeID)
	if err != nil {
		t.Fatalf("读取节点: %v", err)
	}
	if node.IdentityState != "unverified" || node.CapabilitySnapshotID != nil {
		t.Fatalf("未确认身份的观测把节点记成已认证：identity=%s snapshot=%v",
			node.IdentityState, node.CapabilitySnapshotID)
	}
}

func TestAProbeThatConfirmsIdentityUpdatesTheNodeCapability(t *testing.T) {
	f := newRunnerFixture(t)
	f.installAnswers()
	probe := &stubProbe{obs: nodeprobe.Observation{
		ConnectionRef:       fxConnRef,
		ConnectionEpoch:     "managed-epoch-1",
		RuntimeInstanceRef:  "core#42",
		Generation:          3,
		Version:             "0.2.0",
		Decision:            "compatible",
		Result:              "pass",
		IdentityConfirmed:   true,
		IdentityEvidenceRef: "host-key:sha256:abc",
		ObservedAt:          time.UnixMilli(1_700_000_000_500),
		Tools:               []nodeprobe.ToolState{{Name: PackageHC, Version: HCPinnedVersion, Available: true}},
	}}
	f.service(probe)

	job := f.run(f.newNodeJob(PackageHC))
	if job.State != sqlite.ProvSucceeded {
		t.Fatalf("作业状态 = %s，期望 succeeded", job.State)
	}
	_, steps := f.stepStates(job.ID)
	if detail := f.stepDetail(steps, StepProbe); !strings.Contains(detail, "identity=confirmed") {
		t.Errorf("观测结论 = %q，期望确认身份", detail)
	}
	node, err := f.store.Node(context.Background(), f.store.Read(), fxNodeID)
	if err != nil {
		t.Fatalf("读取节点: %v", err)
	}
	if node.IdentityState != "confirmed" || node.CapabilitySnapshotID == nil {
		t.Fatalf("可信观测没有更新节点能力：identity=%s snapshot=%v",
			node.IdentityState, node.CapabilitySnapshotID)
	}
	endpoint, err := f.store.NodeEndpointByAddress(context.Background(), f.store.Read(), fxConnRef)
	if err != nil {
		t.Fatalf("读取节点入口: %v", err)
	}
	if endpoint.State != "verified" {
		t.Errorf("节点入口状态 = %q，期望 verified", endpoint.State)
	}
}

func TestCancelStopsAtAStepBoundaryAndRecordsWhatDidNotRun(t *testing.T) {
	f := newRunnerFixture(t)
	started := make(chan struct{}, 1)
	f.conn.on(ActionInventory, func(ctx context.Context, _ Request) (Response, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return Response{}, ctx.Err()
	})
	f.service(nil)

	id := f.newNodeJob(PackageHC)
	f.svc.Enqueue(id)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("作业没有走到清单步骤")
	}
	f.svc.Cancel(id)
	job := f.await(id)
	if job.State != sqlite.ProvCancelled {
		t.Fatalf("作业状态 = %s，期望 cancelled（取消发生在读步骤，没有写入）", job.State)
	}
	states, steps := f.stepStates(job.ID)
	want := []string{"succeeded", "succeeded", "cancelled", "skipped", "skipped"}
	if strings.Join(states, ",") != strings.Join(want, ",") {
		t.Fatalf("步骤状态 = %v，期望 %v", states, want)
	}
	if detail := f.stepDetail(steps, StepInstallPrefix+PackageHC); !strings.Contains(detail, "未执行") {
		t.Errorf("未执行步骤的说明 = %q", detail)
	}
	for _, call := range f.conn.recordedCalls() {
		if call.Action == ActionInstall {
			t.Fatalf("取消后仍然安装了包：%+v", call)
		}
	}
}

func TestRecoverMarksAnUnfinishedJobUnknownWithoutReplayingIt(t *testing.T) {
	f := newRunnerFixture(t)
	f.installAnswers()
	f.service(nil)

	// A job that was recorded but never ran: the shape a process leaves when it
	// stops between the record and the first remote call.
	id := f.newNodeJob(PackageHC)
	changed, err := f.svc.Recover(context.Background())
	if err != nil {
		t.Fatalf("核对被中断的作业: %v", err)
	}
	if len(changed) != 1 || changed[0] != id {
		t.Fatalf("被核对的作业 = %v，期望 [%s]", changed, id)
	}
	job, err := f.store.ProvisionJob(context.Background(), f.store.Read(), id)
	if err != nil {
		t.Fatalf("读取作业: %v", err)
	}
	if job.State != sqlite.ProvUnknown {
		t.Fatalf("作业状态 = %s，期望 unknown", job.State)
	}
	if job.FinishedAt != nil {
		t.Errorf("结果未知的作业写了结束时间：%v", *job.FinishedAt)
	}
	if calls := f.conn.recordedCalls(); len(calls) != 0 {
		t.Fatalf("核对被中断的作业时重放了远端调用：%+v", calls)
	}
	// The node stays locked until a person resolves it.
	now := f.clock.Now().UTC().UnixMilli()
	err = f.store.WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		return f.store.InsertProvisionJob(ctx, tx, sqlite.ProvisionJob{
			ID: "job-blocked", Kind: sqlite.ProvKindNodeProvision, NodeID: fxNodeID,
			State: sqlite.ProvQueued, PackagesJSON: PackagesJSON([]string{PackageHC}),
			RequestDigest: "digest-blocked", CreatedAt: now, UpdatedAt: now,
		})
	})
	if !errors.Is(err, sqlite.ErrConflict) {
		t.Fatalf("结果未知的作业没有锁住节点：err=%v", err)
	}
}

func TestASecondJobOnTheSameNodeIsRefusedWhileOneIsUnfinished(t *testing.T) {
	f := newRunnerFixture(t)
	f.installAnswers()
	f.service(nil)

	first := f.newNodeJob(PackageHC)
	now := f.clock.Now().UTC().UnixMilli()
	err := f.store.WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		return f.store.InsertProvisionJob(ctx, tx, sqlite.ProvisionJob{
			ID: "job-second", Kind: sqlite.ProvKindNodeProvision, NodeID: fxNodeID,
			State: sqlite.ProvQueued, PackagesJSON: PackagesJSON([]string{PackageHC}),
			RequestDigest: "digest-second", CreatedAt: now, UpdatedAt: now,
		})
	})
	if !errors.Is(err, sqlite.ErrConflict) {
		t.Fatalf("同一节点同时有两个未结束作业：%v", err)
	}
	_ = first
}

// TestDistributionPlainHTTPIsRefusedByDefaultAndMarkedWhenAllowed proves the
// runner side of the plaintext HTTP switch: the source is validated through
// the service's allow list, a refused http:// source never reaches the fetcher,
// and an allowed one is marked 明文 HTTP in the resolve/fetch step details and
// the audit trail.
func TestDistributionPlainHTTPIsRefusedByDefaultAndMarkedWhenAllowed(t *testing.T) {
	f := newRunnerFixture(t)
	now := f.clock.Now().UTC().UnixMilli()
	const httpRemote = "http://git.internal:8080/org/app.git"
	err := f.store.WriteTx(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO repositories (id, project_id, logical_key, revision, created_at, updated_at)
			 VALUES ('repo-http', ?, 'http-app', 1, ?, ?)`, fxProject, now, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO repository_aliases (id, repo_id, project_id, trusted_remote, confirmed_by, confirmed_at)
			 VALUES ('alias-http', 'repo-http', ?, ?, ?, ?)`, fxProject, httpRemote, fxActorID, now)
		return err
	})
	if err != nil {
		t.Fatalf("写入 http 仓库与可信别名: %v", err)
	}
	f.conn.on(ActionDistribute, func(_ context.Context, req Request) (Response, error) {
		return Response{
			Head: req.OID, Dirty: false,
			Distributed: &Distribution{
				Path: req.Path, Branch: "luwu-baseline", Head: req.OID, Changed: true, Verified: true,
			},
		}, nil
	})

	// Default: refused before any fetch; the reason names the allow-host switch.
	f.service(nil)
	deniedID := f.newDistributionJob("job-http-denied", "repo-http", httpRemote, fxCommit, fxRoot+"/repos/http-denied")
	denied := f.run(deniedID)
	if denied.State != sqlite.ProvFailed {
		t.Fatalf("未放行 http 作业状态 = %s，期望 failed", denied.State)
	}
	_, deniedSteps := f.stepStates(denied.ID)
	if detail := f.stepDetail(deniedSteps, StepResolveSource); !strings.Contains(detail, "未获放行") {
		t.Errorf("未放行 http 的拒绝说明 = %q", detail)
	}
	if len(f.git.bundled) != 0 {
		t.Fatalf("未放行的 http 来源仍然被拉取: %v", f.git.bundled)
	}
	f.svc.Close()

	// Allowed: the same source succeeds and every step detail / audit line
	// carries the plaintext HTTP marker.
	allowed := New(Options{
		Store: f.store, Connector: f.conn, Git: f.git, Probe: nil,
		WorkRoot: filepath.Join(f.dir, "work"), Now: f.clock.Now,
		GitHTTPAllowHosts: []string{"git.internal:8080"},
	})
	if allowed == nil {
		t.Fatal("带白名单的服务没有建起来")
	}
	f.svc = allowed
	t.Cleanup(allowed.Close)

	allowedID := f.newDistributionJob("job-http-allowed", "repo-http", httpRemote, fxCommit, fxRoot+"/repos/http-allowed")
	job := f.run(allowedID)
	if job.State != sqlite.ProvSucceeded {
		t.Fatalf("放行 http 作业状态 = %s，期望 succeeded（%s）", job.State, job.Error)
	}
	if len(f.git.bundled) != 1 || f.git.bundled[0] != fxCommit {
		t.Fatalf("放行 http 的 bundle = %v, 期望 %s", f.git.bundled, fxCommit)
	}
	_, steps := f.stepStates(job.ID)
	for _, name := range []string{StepResolveSource, StepFetchBundle} {
		if detail := f.stepDetail(steps, name); !strings.Contains(detail, "明文 HTTP") {
			t.Errorf("%s 的步骤详情没有标注明文 HTTP: %q", name, detail)
		}
	}
	records, err := f.store.AuditEvents(context.Background(), f.store.Read(), AuditJob, 30)
	if err != nil {
		t.Fatalf("读取审计: %v", err)
	}
	marked := false
	for _, rec := range records {
		if strings.Contains(rec.Summary, "明文 HTTP") {
			marked = true
		}
	}
	if !marked {
		t.Fatalf("审计记录没有标注明文 HTTP: %+v", records)
	}
}

// TestDistributionRevivesAnArchivedBindingInTheSameSlot pins #87 (4): a project,
// repository and node keep one slot — UNIQUE(project_id, repo_id, node_id) still
// covers an archived row — so the next distribution onto that node brings the
// binding the person archived back instead of inserting a second row. The row
// keeps its id, drops its archive mark and moves to the path the distribution
// wrote, pending a person's confirmation as always.
func TestDistributionRevivesAnArchivedBindingInTheSameSlot(t *testing.T) {
	f := newRunnerFixture(t)
	f.conn.on(ActionDistribute, func(_ context.Context, req Request) (Response, error) {
		return Response{
			Head: req.OID,
			Distributed: &Distribution{
				Path: req.Path, Branch: "luwu-baseline", Head: req.OID, Changed: false, Verified: true,
			},
		}, nil
	})
	f.service(nil)
	ctx := context.Background()

	first := f.run(f.newDistributionJob("job-revive-1", fxRepoID, fxTrustedRemote, fxCommit, fxRoot+"/repos/app"))
	if first.State != sqlite.ProvSucceeded || first.BindingID == nil {
		t.Fatalf("第一次分发没有成功：%s（%s）", first.State, first.Error)
	}
	bindingID := *first.BindingID
	before, err := f.store.Binding(ctx, f.store.Read(), bindingID)
	if err != nil {
		t.Fatalf("读取绑定: %v", err)
	}

	// 人把这个绑定归档了：它有分发作业记录，所以留档而不是真的删除。
	now := f.clock.Now().UTC().UnixMilli()
	if err := f.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		mode, _, err := f.store.RemoveOrArchiveBinding(ctx, tx, bindingID, before.Revision, now)
		if err != nil {
			return err
		}
		if mode != "archived" {
			return errors.New("绑定被真的删除了，模式是 " + mode)
		}
		return nil
	}); err != nil {
		t.Fatalf("归档绑定: %v", err)
	}
	archived, err := f.store.Binding(ctx, f.store.Read(), bindingID)
	if err != nil {
		t.Fatalf("读取归档后的绑定: %v", err)
	}
	if archived.ArchivedAt == nil {
		t.Fatalf("归档后 archived_at 仍为空: %+v", archived)
	}

	// 再往这台节点分发同一个仓库，这一次落在另一个路径上。
	const movedPath = fxRoot + "/repos/app-moved"
	second := f.run(f.newDistributionJob("job-revive-2", fxRepoID, fxTrustedRemote, fxCommit, movedPath))
	if second.State != sqlite.ProvSucceeded {
		t.Fatalf("第二次分发状态 = %s，期望 succeeded（%s）", second.State, second.Error)
	}
	if second.BindingID == nil || *second.BindingID != bindingID {
		t.Fatalf("第二次分发新建了绑定 %v，期望复活原绑定 %s", second.BindingID, bindingID)
	}
	after, err := f.store.Binding(ctx, f.store.Read(), bindingID)
	if err != nil {
		t.Fatalf("读取复活后的绑定: %v", err)
	}
	if after.ArchivedAt != nil {
		t.Errorf("复活后的绑定仍带 archived_at: %+v", after)
	}
	if after.CanonicalPath != movedPath {
		t.Errorf("复活后的路径 = %q，期望 %q", after.CanonicalPath, movedPath)
	}
	if after.State != bindingPending {
		t.Errorf("复活后的绑定状态 = %q，期望 %q（仍需人工确认）", after.State, bindingPending)
	}
	if after.Revision <= before.Revision {
		t.Errorf("复活后的 revision = %d，期望晚于归档前的 %d", after.Revision, before.Revision)
	}

	// 该（项目、仓库、节点）三元组在库里仍然只有一行。
	rows, err := f.store.Read().QueryContext(ctx,
		`SELECT COUNT(*) FROM bindings WHERE project_id = ? AND repo_id = ? AND node_id = ?`,
		fxProject, fxRepoID, fxNodeID)
	if err != nil {
		t.Fatalf("统计三元组的绑定行: %v", err)
	}
	defer rows.Close()
	count := 0
	if !rows.Next() {
		t.Fatal("统计三元组的绑定行没有结果")
	}
	if err := rows.Scan(&count); err != nil {
		t.Fatalf("读取三元组的绑定行数: %v", err)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("三元组的绑定行数: %v", err)
	}
	if count != 1 {
		t.Fatalf("该（项目、仓库、节点）三元组有 %d 行绑定，期望 1 行", count)
	}

	// 步骤说明写明这是复活，而不是新建。
	_, steps := f.stepStates(second.ID)
	if detail := f.stepDetail(steps, StepBinding); !strings.Contains(detail, "归档") {
		t.Errorf("复活步骤的说明 = %q，期望说明复活了已归档的绑定", detail)
	}
}
