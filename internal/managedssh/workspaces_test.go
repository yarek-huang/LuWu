package managedssh

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/gitops"
	"github.com/yarek-huang/LuWu/internal/nodeagent"
	"github.com/yarek-huang/LuWu/internal/runtime"
	"github.com/yarek-huang/LuWu/internal/runtime/sim"
)

// dialHCTransport answers one managed hc connection with the two byte pipes of
// the simulated core of the pinned release, so a handshake really happens.
func dialHCTransport(fake *fakeSSH, opts ...sim.Option) {
	fake.handler = func(argv []string) (Process, error) {
		core := sim.NewCore(opts...)
		client, server := net.Pipe()
		go core.Serve(server)
		return &connProc{conn: client}, nil
	}
}

// TestDialHCRunsTheManagedReleaseOverPinnedSsh: the connection to a managed node
// is the same fixed argv, and the remote command is the managed hc by path.
func TestDialHCRunsTheManagedReleaseOverPinnedSsh(t *testing.T) {
	m, fake, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	dialHCTransport(fake)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, snap, err := m.DialHC(ctx, "managed:node-a", "node-a")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()
	if snap.Node != "node-a" {
		t.Fatalf("snapshot node = %q", snap.Node)
	}
	argv := fake.last()
	if argv[len(argv)-1] != cmdHCConnect {
		t.Fatalf("remote command = %q", argv[len(argv)-1])
	}
	if !hasOption(argv, "StrictHostKeyChecking", "yes") {
		t.Fatalf("the connection does not check the host key: %v", argv)
	}
	// The node's own identity comes from the handshake, and it is complete.
	id, err := client.NodeIdentity(ctx)
	if err != nil || !id.Complete() {
		t.Fatalf("identity = %+v (%v)", id, err)
	}
}

// TestDialHCRefusesWhatWasNotRegistered: a reference nobody registered, and a
// reference asked for another node, are refused before a process exists.
func TestDialHCRefusesWhatWasNotRegistered(t *testing.T) {
	m, fake, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	if _, _, err := m.DialHC(context.Background(), "managed:nope", "node-a"); err == nil {
		t.Fatal("an unregistered reference was dialled")
	} else if !errors.Is(err, ErrNotRegistered) {
		t.Fatalf("error = %v", err)
	}
	if _, _, err := m.DialHC(context.Background(), "managed:node-a", "node-b"); err == nil {
		t.Fatal("a reference registered for one node dialled another")
	}
	if len(fake.calls()) != 0 {
		t.Fatalf("a process was started for a refused connection: %v", fake.remotes())
	}
}

// TestWorkspacesPrepareRoutesToTheNode: a managed node runs the agent's own
// prepare; the control service does not touch the path itself. The receipt the
// node sends back names the commit, the branch and the directory this request
// asked for, and that is what is returned.
func TestWorkspacesPrepareRoutesToTheNode(t *testing.T) {
	m, fake, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	baseline := strings.Repeat("a", 40)
	proc := newScriptProc(`{"prepared":{"branch":"attempt/1","canonical_path":"/srv/luwu/wt",`+
		`"head_oid":"`+baseline+`"},"evidence":["worktree=/srv/luwu/wt"]}`, nil)
	fake.handler = func(argv []string) (Process, error) { return proc, nil }

	ws := NewWorkspaces(WorkspacesOptions{Manager: m})
	req := gitops.PrepareRequest{
		NodeOS: "linux", AllowedRoot: p.Root, MainPath: "/srv/luwu/main",
		WorktreePath: "/srv/luwu/wt", Branch: "attempt/1",
		BaselineOID: baseline, BaselineAlgorithm: "sha1",
	}
	prepared, evidence, err := ws.Prepare(context.Background(), "node-a", req)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if prepared.Branch != "attempt/1" || prepared.CanonicalPath != "/srv/luwu/wt" || prepared.HeadOID != baseline {
		t.Fatalf("prepared = %+v", prepared)
	}
	if len(evidence) != 1 {
		t.Fatalf("evidence = %v", evidence)
	}
	// The request really carried the plan and the registered root.
	in := proc.input()
	for _, want := range []string{`"action":"prepare"`, `"root":"` + p.Root + `"`, `"worktree_path":"/srv/luwu/wt"`} {
		if !strings.Contains(in, want) {
			t.Errorf("the request does not carry %s: %q", want, in)
		}
	}
	if got := fake.last()[len(fake.last())-1]; got != cmdNodeAgent {
		t.Fatalf("remote command = %q", got)
	}
}

// TestWorkspacesPrepareRefusesAReceiptThatIsNotTheRequest: the receipt is a
// claim about a directory, so it is compared with the plan it answered. An
// empty receipt, another commit, another branch, another directory or one
// outside the allowed root is a refusal — never a prepared worktree.
func TestWorkspacesPrepareRefusesAReceiptThatIsNotTheRequest(t *testing.T) {
	m, fake, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	baseline := strings.Repeat("a", 40)
	req := gitops.PrepareRequest{
		NodeOS: "linux", AllowedRoot: p.Root, MainPath: "/srv/luwu/main",
		WorktreePath: "/srv/luwu/wt", Branch: "attempt/1",
		BaselineOID: baseline, BaselineAlgorithm: "sha1",
	}
	good := `{"branch":"attempt/1","canonical_path":"/srv/luwu/wt","head_oid":"` + baseline + `"}`

	cases := []struct {
		name     string
		prepared string
		baseline string
		worktree string
	}{
		{"回执是空的", `{}`, baseline, "/srv/luwu/wt"},
		{"提交不是请求的基线", `{"branch":"attempt/1","canonical_path":"/srv/luwu/wt",` +
			`"head_oid":"` + strings.Repeat("b", 40) + `"}`, baseline, "/srv/luwu/wt"},
		{"分支不是请求的分支", `{"branch":"attempt/2","canonical_path":"/srv/luwu/wt",` +
			`"head_oid":"` + baseline + `"}`, baseline, "/srv/luwu/wt"},
		{"路径不是请求的路径", `{"branch":"attempt/1","canonical_path":"/srv/luwu/other",` +
			`"head_oid":"` + baseline + `"}`, baseline, "/srv/luwu/wt"},
		{"路径在允许根之外", `{"branch":"attempt/1","canonical_path":"/etc/wt",` +
			`"head_oid":"` + baseline + `"}`, baseline, "/srv/luwu/wt"},
		{"路径带点段", `{"branch":"attempt/1","canonical_path":"/srv/luwu/x/../wt",` +
			`"head_oid":"` + baseline + `"}`, baseline, "/srv/luwu/wt"},
		{"回执没有提交", `{"branch":"attempt/1","canonical_path":"/srv/luwu/wt"}`, baseline, "/srv/luwu/wt"},
		// The request itself asked for another directory: the good receipt is
		// then the wrong one.
		{"回执对得上另一个请求", good, baseline, "/srv/luwu/wt-2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake.handler = func(argv []string) (Process, error) {
				return newScriptProc(`{"prepared":`+c.prepared+`}`, nil), nil
			}
			asked := req
			asked.WorktreePath = c.worktree
			asked.BaselineOID = c.baseline
			ws := NewWorkspaces(WorkspacesOptions{Manager: m})
			got, _, err := ws.Prepare(context.Background(), "node-a", asked)
			if !errors.Is(err, ErrBadReceipt) {
				t.Fatalf("error = %v, want a bad receipt", err)
			}
			if got.CanonicalPath != "" || got.Branch != "" || got.HeadOID != "" {
				t.Fatalf("a refused receipt came back as a conclusion: %+v", got)
			}
		})
	}
}

// TestWorkspacesResidualRoutesToTheNode: reading what an attempt left behind is
// the node's read, not the control machine's.
func TestWorkspacesResidualRoutesToTheNode(t *testing.T) {
	m, fake, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	at := time.Unix(1700000000, 0).UTC()
	proc := newScriptProc(`{"status":{"path":"/srv/luwu/wt","checked":true,"dirty":true,"entries":["?? a.txt"]}}`, nil)
	fake.handler = func(argv []string) (Process, error) { return proc, nil }

	ws := NewWorkspaces(WorkspacesOptions{Manager: m})
	status, err := ws.Residual(context.Background(), "node-a", "/srv/luwu/wt", at)
	if err != nil {
		t.Fatalf("residual: %v", err)
	}
	if !status.Checked || !status.Dirty || status.Path != "/srv/luwu/wt" {
		t.Fatalf("status = %+v", status)
	}
	in := proc.input()
	if !strings.Contains(in, `"action":"residual"`) || !strings.Contains(in, `"path":"/srv/luwu/wt"`) {
		t.Fatalf("request = %q", in)
	}
}

// TestWorkspacesResidualRefusesAStatusThatIsNotTheRequest: a status the node
// never read is never clean, and a status about another directory is not this
// attempt's scene.
func TestWorkspacesResidualRefusesAStatusThatIsNotTheRequest(t *testing.T) {
	m, fake, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	at := time.Unix(1700000000, 0).UTC()

	cases := []struct {
		name   string
		status string
	}{
		{"回执是空的", `{}`},
		{"没有读成", `{"path":"/srv/luwu/wt","checked":false}`},
		{"路径不是请求的路径", `{"path":"/srv/luwu/other","checked":true}`},
		{"没有路径", `{"checked":true,"dirty":true}`},
		{"路径带点段", `{"path":"/srv/luwu/x/../wt","checked":true}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake.handler = func(argv []string) (Process, error) {
				return newScriptProc(`{"status":`+c.status+`}`, nil), nil
			}
			ws := NewWorkspaces(WorkspacesOptions{Manager: m})
			got, err := ws.Residual(context.Background(), "node-a", "/srv/luwu/wt", at)
			if !errors.Is(err, ErrBadReceipt) {
				t.Fatalf("error = %v, want a bad receipt", err)
			}
			if got.Checked {
				t.Fatalf("a refused status came back checked: %+v", got)
			}
		})
	}
}

// TestWorkspacesRefusesARemoteNodeWithNoAgent: a static remote node has no agent
// on it, so its workspace is refused — never operated on from this machine.
func TestWorkspacesRefusesARemoteNodeWithNoAgent(t *testing.T) {
	m, fake, _ := testManager(t)
	m.Register(testProfile("managed-a", "managed:managed-a", "a.example.invalid"))
	ws := NewWorkspaces(WorkspacesOptions{Manager: m, Local: []string{"local-a"}})

	if ws.IsLocal("static-remote") {
		t.Fatal("a static remote node is treated as local")
	}
	if _, _, err := ws.Prepare(context.Background(), "static-remote", gitops.PrepareRequest{}); !errors.Is(err, ErrNoWorkspaceRoute) {
		t.Fatalf("prepare error = %v, want a refusal", err)
	}
	if _, err := ws.Residual(context.Background(), "static-remote", "/srv/luwu/wt", time.Now()); !errors.Is(err, ErrNoWorkspaceRoute) {
		t.Fatalf("residual error = %v, want a refusal", err)
	}
	if len(fake.calls()) != 0 {
		t.Fatalf("a process was started for a node with no agent: %v", fake.remotes())
	}
}

// TestWorkspacesMapARefusalBackToGitops: the node runs the same gitops code, so
// the reason code it reports is turned back into the sentinel the dispatcher
// classifies by.
func TestWorkspacesMapARefusalBackToGitops(t *testing.T) {
	m, fake, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	fake.handler = func(argv []string) (Process, error) {
		return newScriptProc(`{"code":"outside-allowed-root","error":"outside-allowed-root: /etc/x is outside the allowed root"}`, nil), nil
	}
	ws := NewWorkspaces(WorkspacesOptions{Manager: m})
	_, _, err := ws.Prepare(context.Background(), "node-a", gitops.PrepareRequest{})
	if err == nil {
		t.Fatal("a refusal came back as success")
	}
	if !errors.Is(err, gitops.ErrPathRefused) {
		t.Fatalf("error = %v, want it to classify as ErrPathRefused", err)
	}

	// A different code classifies as what it stands for.
	fake.handler = func(argv []string) (Process, error) {
		return newScriptProc(`{"code":"git-unavailable","error":"git-unavailable: 没有 git"}`, nil), nil
	}
	if _, _, err := ws.Prepare(context.Background(), "node-a", gitops.PrepareRequest{}); !errors.Is(err, gitops.ErrGitUnavailable) {
		t.Fatalf("error = %v, want ErrGitUnavailable", err)
	}
}

// TestWorkspacesReuseGitopsForALocalNode: a node whose workspace is on this
// machine is served by the same gitops code, with no ssh process at all.
func TestWorkspacesReuseGitopsForALocalNode(t *testing.T) {
	m, fake, _ := testManager(t)
	git := &fakeGit{}
	ws := NewWorkspaces(WorkspacesOptions{Manager: m, Local: []string{"local-a"}, Git: git})

	_, err := ws.Residual(context.Background(), "local-a", t.TempDir(), time.Now())
	if err == nil {
		t.Fatal("a residual check against a failing git came back as success")
	}
	if len(git.calls) == 0 {
		t.Fatal("the local path did not go through gitops")
	}
	if len(fake.calls()) != 0 {
		t.Fatalf("a local node went through ssh: %v", fake.remotes())
	}
}

// fakeGit is a git runner that never starts git.
type fakeGit struct{ calls [][]string }

func (g *fakeGit) Run(_ context.Context, _ string, argv []string) (gitops.Result, error) {
	g.calls = append(g.calls, argv)
	return gitops.Result{Argv: argv, ExitCode: 128, Stderr: "fatal: not a git repository"}, nil
}

// TestSentinelForCodeIsNotGuessed: a code with no gitops sentinel behind it stays
// a plain refusal rather than being classified into something it is not.
func TestSentinelForCodeIsNotGuessed(t *testing.T) {
	if got := sentinelForCode("something-new"); got != nil {
		t.Fatalf("an unknown code classified as %v", got)
	}
	if got := sentinelForCode(nodeagent.CodeOwnership); !errors.Is(got, gitops.ErrVerificationFailed) {
		t.Fatalf("ownership-mismatch classified as %v", got)
	}
	if got := sentinelForCode("not-empty"); !errors.Is(got, gitops.ErrPathRefused) {
		t.Fatalf("not-empty classified as %v", got)
	}
	var _ = runtime.NodeID("")
}

// TestWorkspacesCleanupRoutesToTheNode: cleaning a worktree is the node's own
// cleanup; the receipt names the directory and branch this request asked for,
// and that is what is returned.
func TestWorkspacesCleanupRoutesToTheNode(t *testing.T) {
	m, fake, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	baseline := strings.Repeat("a", 40)
	proc := newScriptProc(`{"cleaned":{"canonical_path":"/srv/luwu/.luwu/runs/run-1",`+
		`"branch":"attempt/1","head_oid":"`+baseline+`","removed":true,"branch_deleted":true},`+
		`"evidence":["worktree_removed=true"]}`, nil)
	fake.handler = func(argv []string) (Process, error) { return proc, nil }

	ws := NewWorkspaces(WorkspacesOptions{Manager: m})
	req := gitops.CleanupRequest{
		NodeOS: "linux", AllowedRoot: p.Root, MainPath: "/srv/luwu/repos/app",
		WorktreePath: "/srv/luwu/.luwu/runs/run-1", Branch: "attempt/1",
		BaselineOID: baseline, BaselineAlgorithm: "sha1",
	}
	cleaned, evidence, err := ws.Cleanup(context.Background(), "node-a", req)
	if err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if !cleaned.Removed || !cleaned.BranchDeleted || cleaned.CanonicalPath != "/srv/luwu/.luwu/runs/run-1" ||
		cleaned.Branch != "attempt/1" || cleaned.HeadOID != baseline {
		t.Fatalf("cleaned = %+v", cleaned)
	}
	if len(evidence) != 1 {
		t.Fatalf("evidence = %v", evidence)
	}
	in := proc.input()
	for _, want := range []string{`"action":"cleanup"`, `"root":"` + p.Root + `"`,
		`"worktree_path":"/srv/luwu/.luwu/runs/run-1"`, `"branch":"attempt/1"`} {
		if !strings.Contains(in, want) {
			t.Errorf("the request does not carry %s: %q", want, in)
		}
	}
	if got := fake.last()[len(fake.last())-1]; got != cmdNodeAgent {
		t.Fatalf("remote command = %q", got)
	}
}

// TestWorkspacesCleanupRefusesAReceiptThatIsNotTheRequest: a cleanup receipt is
// a claim. Not removed, no directory, a directory outside the node's root, a
// path with dot segments or another branch is a refusal — never a cleanup.
func TestWorkspacesCleanupRefusesAReceiptThatIsNotTheRequest(t *testing.T) {
	m, fake, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	req := gitops.CleanupRequest{
		NodeOS: "linux", AllowedRoot: p.Root, MainPath: "/srv/luwu/repos/app",
		WorktreePath: "/srv/luwu/.luwu/runs/run-1", Branch: "attempt/1",
		BaselineOID: strings.Repeat("a", 40), BaselineAlgorithm: "sha1",
	}
	cases := []struct {
		name    string
		cleaned string
	}{
		{"回执是空的", `{}`},
		{"没有移除", `{"canonical_path":"/srv/luwu/.luwu/runs/run-1","branch":"attempt/1","removed":false}`},
		{"没有路径", `{"branch":"attempt/1","removed":true}`},
		{"路径在节点根之外", `{"canonical_path":"/etc/wt","branch":"attempt/1","removed":true}`},
		{"路径带点段", `{"canonical_path":"/srv/luwu/x/../.luwu/run-1","branch":"attempt/1","removed":true}`},
		{"分支不是请求的分支", `{"canonical_path":"/srv/luwu/.luwu/runs/run-1","branch":"attempt/2","removed":true}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake.handler = func(argv []string) (Process, error) {
				return newScriptProc(`{"cleaned":`+c.cleaned+`}`, nil), nil
			}
			ws := NewWorkspaces(WorkspacesOptions{Manager: m})
			got, _, err := ws.Cleanup(context.Background(), "node-a", req)
			if !errors.Is(err, ErrBadReceipt) {
				t.Fatalf("error = %v, want a bad receipt", err)
			}
			if got.Removed || got.CanonicalPath != "" || got.Branch != "" {
				t.Fatalf("a refused receipt came back as a conclusion: %+v", got)
			}
		})
	}
}

// TestWorkspacesCleanupMapsARefusalBackToGitops: the node runs the same gitops
// code, so the reason code it reports is turned back into the sentinel the
// dispatcher classifies by.
func TestWorkspacesCleanupMapsARefusalBackToGitops(t *testing.T) {
	m, fake, _ := testManager(t)
	p := testProfile("node-a", "managed:node-a", "box.example.invalid")
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}
	cases := []struct {
		code   string
		target error
	}{
		{"worktree-dirty", gitops.ErrWorktreeDirty},
		{"ownership-mismatch", gitops.ErrVerificationFailed},
		{"not-in-worktree-container", gitops.ErrPathRefused},
		{"worktree-is-symlink", gitops.ErrPathRefused},
		{"outside-allowed-root", gitops.ErrPathRefused},
		{"git-unavailable", gitops.ErrGitUnavailable},
	}
	for _, c := range cases {
		t.Run(c.code, func(t *testing.T) {
			fake.handler = func(argv []string) (Process, error) {
				return newScriptProc(`{"code":"`+c.code+`","error":"`+c.code+`: refused"}`, nil), nil
			}
			ws := NewWorkspaces(WorkspacesOptions{Manager: m})
			_, _, err := ws.Cleanup(context.Background(), "node-a", gitops.CleanupRequest{})
			if err == nil {
				t.Fatal("a refusal came back as success")
			}
			if !errors.Is(err, c.target) {
				t.Fatalf("error = %v, want it to classify as %v", err, c.target)
			}
		})
	}
}

// TestWorkspacesCleanupRefusesARemoteNodeWithNoAgent: a node with neither a
// local workspace nor a managed connection is refused, never cleaned here.
func TestWorkspacesCleanupRefusesARemoteNodeWithNoAgent(t *testing.T) {
	m, fake, _ := testManager(t)
	m.Register(testProfile("managed-a", "managed:managed-a", "a.example.invalid"))
	ws := NewWorkspaces(WorkspacesOptions{Manager: m, Local: []string{"local-a"}})

	if _, _, err := ws.Cleanup(context.Background(), "static-remote", gitops.CleanupRequest{}); !errors.Is(err, ErrNoWorkspaceRoute) {
		t.Fatalf("cleanup error = %v, want a refusal", err)
	}
	if len(fake.calls()) != 0 {
		t.Fatalf("a process was started for a node with no agent: %v", fake.remotes())
	}
}

// TestWorkspacesCleanupReusesGitopsForALocalNode: a local node runs gitops here,
// with no ssh process at all.
func TestWorkspacesCleanupReusesGitopsForALocalNode(t *testing.T) {
	m, fake, _ := testManager(t)
	git := &fakeGit{}
	ws := NewWorkspaces(WorkspacesOptions{Manager: m, Local: []string{"local-a"}, Git: git})

	req := gitops.CleanupRequest{
		NodeOS: "linux", AllowedRoot: "/srv/luwu", MainPath: "/srv/luwu/repos/app",
		WorktreePath: "/srv/luwu/.luwu/run-1", Branch: "attempt/1",
	}
	if _, _, err := ws.Cleanup(context.Background(), "local-a", req); err == nil {
		t.Fatal("a cleanup against a failing git came back as success")
	}
	if len(git.calls) == 0 {
		t.Fatal("the local path did not go through gitops")
	}
	if len(fake.calls()) != 0 {
		t.Fatalf("a local node went through ssh: %v", fake.remotes())
	}
}

// TestCleanupActionIsWhitelisted: cleanup is one of the actions this package is
// willing to send; anything else is still refused before a process exists.
func TestCleanupActionIsWhitelisted(t *testing.T) {
	if err := validAction(ActionCleanup); err != nil {
		t.Fatalf("cleanup action refused: %v", err)
	}
	if err := validAction("shell"); err == nil {
		t.Fatal("an unknown action was accepted")
	}
}
