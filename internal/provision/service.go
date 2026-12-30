package provision

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yarek-huang/LuWu/internal/managedssh"
	"github.com/yarek-huang/LuWu/internal/nodeprobe"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// ErrUnavailable means this build has no managed connection layer: the managed
// node endpoints answer 503 instead of pretending to work.
var ErrUnavailable = errors.New("provision: 本构建没有接入受管节点连接层")

// SourceValidationError tags a refusal of a repository source with the request
// field it belongs to ("remote" or "credential_ref"), so the HTTP layer can
// report a 422 against the right field.
type SourceValidationError struct {
	Field string
	Err   error
}

func (e *SourceValidationError) Error() string { return e.Err.Error() }

func (e *SourceValidationError) Unwrap() error { return e.Err }

// Audit action names for the managed node flow. They follow the
// `<object>.<verb>` shape of internal/audit and belong there; they are declared
// here because this change owns no file in that package. No summary ever
// carries a credential, a private key or a package payload.
const (
	AuditScan         = "provision.scan"
	AuditNodeRequest  = "provision.node_request"
	AuditDistRequest  = "provision.distribution_request"
	AuditJob          = "provision.job"
	AuditJobCancel    = "provision.job_cancel"
	AuditJobRetry     = "provision.job_retry"
	AuditJobRecovered = "provision.job_recovered"
	// AuditPackageFetch records one managed package downloaded from a URL.
	AuditPackageFetch = "provision.package_fetch"
)

// Business event kinds published on the event stream of the control service.
const (
	EventNodeQueued    = "provision.node.queued"
	EventDistQueued    = "provision.distribution.queued"
	EventJobFinished   = "provision.job.finished"
	EventJobCancelled  = "provision.job.cancelled"
	EventJobRetried    = "provision.job.retried"
	EventJobUnknown    = "provision.job.unknown"
	EventScanObserved  = "provision.scan.observed"
	EventPackageIssues = "provision.packages.blocked"
	// EventPackageFetched is published after a managed package was downloaded
	// and staged from a URL.
	EventPackageFetched = "provision.package.fetched"
)

// Options builds one provisioning service.
type Options struct {
	// Store is the control service's own store. It is the only thing this
	// service persists to.
	Store *sqlite.Store
	// Connector is the managed connection layer. Left nil the service is
	// disabled: nothing is scanned, registered or started.
	Connector Connector
	// Git is the central Git source. Left nil one is built over WorkRoot.
	Git Fetcher
	// Probe observes a node through its runtime. It is the only source of a
	// trusted capability snapshot; left nil a job records that it could not
	// observe the node and confirms nothing.
	Probe nodeprobe.Probe
	// WorkRoot holds the bundle files and the git mirrors. Defaults to
	// <data dir>/provision when empty.
	WorkRoot string
	// GitHTTPAllowHosts is the operator's plaintext HTTP allow list: exact
	// host:port entries already validated by ParseHTTPAllowHosts. Empty refuses
	// every http:// source.
	GitHTTPAllowHosts []string
	// PackageHTTPClient is the HTTPS client managed packages are downloaded
	// with. Left nil a client with a bounded timeout is built. The redirect
	// guard (https only, no userinfo, at most five hops) is always applied on
	// top of it, so a test may inject an httptest TLS server's client without
	// weakening the guard.
	PackageHTTPClient *http.Client
	Now               func() time.Time
	Logger            *slog.Logger
}

// Service runs the managed node jobs. It owns no transport: every remote call
// goes through Connector, so a test drives the whole flow with a fake.
type Service struct {
	store    *sqlite.Store
	conn     Connector
	git      Fetcher
	probe    nodeprobe.Probe
	workRoot string
	now      func() time.Time
	log      *slog.Logger

	// gitHTTPAllowHosts is the plaintext HTTP allow list this service validates
	// sources against; the default fetcher gets the same list.
	gitHTTPAllowHosts []string

	// packageHTTPClient is the HTTPS client package downloads use; nil builds
	// a default one with a bounded timeout.
	packageHTTPClient *http.Client
	// packageMaxBytes is the download size ceiling; zero means MaxPackageBytes.
	// Tests lower it to exercise the limit without moving 256 MiB.
	packageMaxBytes int64
	// pkgMu guards pkgLocks, the per-(arch, name) fetch locks.
	pkgMu    sync.Mutex
	pkgLocks map[string]*sync.Mutex

	mu      sync.Mutex
	running map[string]context.CancelFunc
	closed  bool
	wg      sync.WaitGroup
}

// New builds the service. A nil store is refused: without it nothing can be
// recorded, and a job with no record is exactly what this design forbids.
func New(o Options) *Service {
	if o.Store == nil {
		return nil
	}
	s := &Service{
		store:             o.Store,
		conn:              o.Connector,
		probe:             o.Probe,
		workRoot:          strings.TrimSpace(o.WorkRoot),
		now:               o.Now,
		log:               o.Logger,
		gitHTTPAllowHosts: append([]string(nil), o.GitHTTPAllowHosts...),
		packageHTTPClient: o.PackageHTTPClient,
		running:           map[string]context.CancelFunc{},
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	if s.workRoot == "" {
		s.workRoot = filepath.Join(filepath.Dir(o.Store.Path()), "provision")
	}
	s.git = o.Git
	if s.git == nil {
		// The default source keeps one bare mirror per trusted remote and one
		// bundle per distribution under the data directory.
		s.git = &GitFetcher{
			CacheDir:       filepath.Join(s.workRoot, "git"),
			WorkDir:        filepath.Join(s.workRoot, "bundles"),
			Credentials:    DirCredentialSource{Dir: s.connDir()},
			HTTPAllowHosts: s.gitHTTPAllowHosts,
			Now:            s.now,
		}
	}
	return s
}

// Enabled reports whether this build can drive a managed node at all. It is the
// `enabled` field of GET /managed-nodes: without a connector nothing here is
// offered, and no node is ever adopted silently.
func (s *Service) Enabled() bool { return s != nil && s.conn != nil }

// ConnectorDir is the staged-package directory, empty when disabled.
func (s *Service) ConnectorDir() string {
	if !s.Enabled() {
		return ""
	}
	return s.conn.Dir()
}

func (s *Service) connDir() string {
	if !s.Enabled() {
		return ""
	}
	return s.conn.Dir()
}

// ValidateRemote checks one repository source against this service's policy,
// including the plaintext HTTP allow list configured at startup.
func (s *Service) ValidateRemote(remote string) (string, error) {
	return ValidateRemoteWithHTTPAllowHosts(remote, s.gitHTTPAllowHosts)
}

// CheckDistributionSource validates a distribution's source as a whole: the
// remote shape and protocol (including the plaintext HTTP allow list), the
// credential reference rule of that kind of source, and that a referenced
// file really exists in the managed directory with safe permissions and, for
// a token, the two-line format. The returned error is a
// *SourceValidationError naming the field it belongs to.
func (s *Service) CheckDistributionSource(remote, credentialRef string) (string, error) {
	dir := s.connDir()
	src, err := parseRemoteWithAllowHosts(remote, s.gitHTTPAllowHosts)
	if err != nil {
		return "", &SourceValidationError{Field: "remote", Err: err}
	}
	ref := strings.TrimSpace(credentialRef)
	switch src.Kind {
	case remoteLocal:
		if ref != "" {
			return "", &SourceValidationError{Field: "credential_ref",
				Err: fmt.Errorf("%w: 离线本地来源不接受凭据引用", GitError)}
		}
	case remoteSSH:
		if ref == "" {
			return "", &SourceValidationError{Field: "credential_ref",
				Err: fmt.Errorf("%w: SSH 来源必须给出凭据引用（agent 或 %s/ 下的密钥文件名）", GitError, KeysDir)}
		}
		if ref != agentCredential {
			if _, kerr := managedKeyFile(dir, ref); kerr != nil {
				return "", &SourceValidationError{Field: "credential_ref",
					Err: fmt.Errorf("%w: %v", GitError, kerr)}
			}
		}
	case remoteHTTPS, remoteHTTP:
		if ref != "" {
			if ref == agentCredential {
				return "", &SourceValidationError{Field: "credential_ref",
					Err: fmt.Errorf("%w: agent 只能用于 SSH 凭据；%s 来源请填写 %s/ 下的令牌文件名或留空", GitError, src.Kind, TokensDir)}
			}
			if _, _, terr := managedTokenFile(dir, ref); terr != nil {
				return "", &SourceValidationError{Field: "credential_ref",
					Err: fmt.Errorf("%w: %v", GitError, terr)}
			}
		}
	}
	return src.Value, nil
}

// ListRemoteRefs lists the branches and tags a trusted remote advertises,
// through the same source validation and credential reference rule a
// distribution uses. The returned source is the cleaned remote that was
// validated. A *SourceValidationError is returned as is so the HTTP layer can
// name the request field; nothing is dialled before it passes.
func (s *Service) ListRemoteRefs(ctx context.Context, remote, credentialRef string) (string, []RemoteRef, error) {
	if !s.Enabled() {
		return "", nil, ErrUnavailable
	}
	cleaned, err := s.CheckDistributionSource(remote, credentialRef)
	if err != nil {
		return "", nil, err
	}
	lister, ok := s.git.(RefLister)
	if !ok || lister == nil {
		return "", nil, fmt.Errorf("%w: 当前的 Git 来源实现不支持列出远端引用", GitError)
	}
	refs, err := lister.ListRefs(ctx, FetchInput{Remote: cleaned, CredentialRef: strings.TrimSpace(credentialRef)})
	if err != nil {
		return "", nil, err
	}
	if refs == nil {
		refs = []RemoteRef{}
	}
	return cleaned, refs, nil
}

// Packages lists the staged packages with cheap metadata checks only: a poll
// from the browser must not hash hundreds of megabytes. The digest is verified
// when a package is actually sent (VerifyPackage).
func (s *Service) Packages() []Package { return Packages(s.ConnectorDir()) }

// NowMS is the service clock in UTC milliseconds.
func (s *Service) nowMS() int64 { return s.now().UTC().UnixMilli() }

// Scan observes the host key a node presents, before anything is pinned. It
// writes nothing: a host key is only trusted once a person has compared it and
// registered it.
func (s *Service) Scan(ctx context.Context, p Profile) (hostKey, fingerprint string, err error) {
	if !s.Enabled() {
		return "", "", ErrUnavailable
	}
	observed, err := s.conn.Scan(ctx, p)
	if err != nil {
		return "", "", err
	}
	normalized, err := NormalizeHostKey(observed)
	if err != nil {
		return "", "", err
	}
	fingerprint, err = Fingerprint(normalized)
	if err != nil {
		return "", "", err
	}
	return normalized, fingerprint, nil
}

// ProfileChecker is implemented by a connection layer that can validate a
// registration without making it: the read-only half of Register.
type ProfileChecker interface {
	Check(p Profile) error
}

// CheckProfile validates one registration against the connection layer without
// registering it and without writing a single byte. A connector that cannot
// check accepts everything, and nothing here decides a policy of its own.
func (s *Service) CheckProfile(p Profile) error {
	if !s.Enabled() {
		return ErrUnavailable
	}
	if c, ok := s.conn.(ProfileChecker); ok {
		return c.Check(p)
	}
	return nil
}

// Recover reconciles the jobs a previous process left unfinished.
//
// It touches this database only: a job that was queued or running when the
// service stopped becomes `unknown` with the reason, because the outcome of the
// remote write cannot be known from here. Nothing is replayed against a node —
// a retry re-observes the node first, and only a person starts it.
func (s *Service) Recover(ctx context.Context) ([]string, error) {
	if s == nil || s.store == nil {
		return nil, nil
	}
	note := "服务重启时作业仍未结束，结果未知：仅在本地核对，不会重放远端写入；请先核对节点现状再决定重试或取消"
	var changed []string
	err := s.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		ids, err := s.store.MarkInterruptedProvisionJobsUnknown(ctx, tx, note, s.nowMS())
		if err != nil {
			return err
		}
		changed = ids
		for _, id := range ids {
			if aerr := s.audit(ctx, tx, auditRecord{
				objectID: id, action: AuditJobRecovered, result: auditFailed,
				summary: "作业在服务重启时未结束，标记为结果未知（未重放远端写入）",
			}); aerr != nil {
				return aerr
			}
			if _, aerr := s.store.AppendBusinessEvent(ctx, tx, EventJobUnknown, id,
				map[string]any{"job_id": id, "state": sqlite.ProvUnknown}, s.nowMS()); aerr != nil {
				return aerr
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return changed, nil
}

// RegisterStored registers every managed connection a person already recorded,
// so a restarted service can call the nodes it was allowed to call without
// asking again. A read-only (recovery) start must not call it: no connection is
// registered and no assembly is resumed there.
//
// An archived node's registration is skipped: archiving dropped it from the
// runtime registry on purpose, and a restart must not quietly put a connection
// to a node nobody has any more back in force (issue #87).
func (s *Service) RegisterStored(ctx context.Context) (int, error) {
	if !s.Enabled() {
		return 0, nil
	}
	profiles, err := s.store.ListProvisionProfiles(ctx, s.store.Read())
	if err != nil {
		return 0, err
	}
	registered := 0
	for _, p := range profiles {
		if p.ArchivedAt != nil {
			continue
		}
		if err := s.conn.Register(profileOf(p)); err != nil {
			return registered, fmt.Errorf("provision: 登记节点 %s 的受管连接失败: %w", p.NodeID, err)
		}
		registered++
	}
	return registered, nil
}

// ForgetNode drops one node's runtime registration and its host key pin from
// the managed connection layer. It is the thin wrapper a lifecycle delete or
// archive calls after its transaction committed: the stored record is already
// gone (or archived), so a node that was never registered is not an error here.
// A build without a managed layer, or a connection layer that cannot forget,
// does nothing.
func (s *Service) ForgetNode(nodeID string) error {
	if !s.Enabled() || strings.TrimSpace(nodeID) == "" {
		return nil
	}
	forgetter, ok := s.conn.(interface{ Forget(string) error })
	if !ok {
		return nil
	}
	if err := forgetter.Forget(nodeID); err != nil && !errors.Is(err, managedssh.ErrNotRegistered) {
		return err
	}
	return nil
}

// RegisterProfile registers one node's managed connection with the connection
// layer. A node restored from the archive is re-registered from its stored
// profile through this wrapper, so its runtime registration and known_hosts
// entry exist again before the next job or probe needs them.
func (s *Service) RegisterProfile(p Profile) error {
	if !s.Enabled() {
		return ErrUnavailable
	}
	return s.conn.Register(p)
}

// profileOf turns the stored registration into the connector's profile. Every
// field comes from the record; nothing is filled in or guessed.
func profileOf(p sqlite.ProvisionProfile) Profile {
	return Profile{
		NodeID:        p.NodeID,
		ConnectionRef: p.ConnectionRef,
		Host:          p.Host,
		User:          p.User,
		CredentialRef: p.CredentialRef,
		HostKey:       p.HostKey,
		Root:          p.AllowedRoot,
		Port:          p.Port,
	}
}

// Enqueue starts one job that is already recorded as queued.
//
// Recording comes first (the caller wrote the job and its steps in one
// transaction): a process that dies after the record and before this call
// leaves a queued job, which the next start turns into `unknown` rather than
// losing.
func (s *Service) Enqueue(jobID string) {
	if !s.Enabled() || strings.TrimSpace(jobID) == "" {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if _, dup := s.running[jobID]; dup {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.running[jobID] = cancel
	s.wg.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			delete(s.running, jobID)
			s.mu.Unlock()
			cancel()
		}()
		s.runJob(ctx, jobID)
	}()
}

// Cancel stops one running job. It ends the work in flight at the next step
// boundary and reports whether a worker was running this job here.
//
// When it reports true the caller must not finalize the job itself: the worker
// records how it ended. That is a cancel at a step boundary for a read or a
// local step, and an `unknown` outcome — which keeps the node locked — when a
// remote write was in flight and its answer never arrived, because only the
// node can say whether that write landed. A caller that wrote `cancelled` first
// would release a node whose state is exactly the one nobody knows.
func (s *Service) Cancel(jobID string) bool {
	s.mu.Lock()
	cancel, ok := s.running[jobID]
	s.mu.Unlock()
	if !ok {
		return false
	}
	cancel()
	return true
}

// Close cancels every job in flight and waits for the workers to stop, so a
// closing service never leaves a goroutine writing to a closed store.
func (s *Service) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	cancels := make([]context.CancelFunc, 0, len(s.running))
	for _, cancel := range s.running {
		cancels = append(cancels, cancel)
	}
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	s.wg.Wait()
}

// Steps returns the plan of one job: what a person sees before the first write
// reaches the node, in the order the steps run.
func NodeSteps(packages []string) []string {
	steps := []string{StepVerifyHostKey, StepBootstrap, StepInventory}
	for _, name := range packages {
		steps = append(steps, StepInstallPrefix+name)
	}
	return append(steps, StepProbe)
}

// DistributionSteps is the plan of a repository distribution.
func DistributionSteps() []string {
	return []string{
		StepVerifyHostKey, StepResolveSource, StepFetchBundle, StepDistribute, StepBinding,
	}
}

// The step names. They are stable: a job record is read by a person and by the
// page, and a name that changed with a release would make two records of the
// same flow look like different flows.
const (
	StepVerifyHostKey = "verify_host_key"
	StepBootstrap     = "bootstrap"
	StepInventory     = "inventory"
	StepInstallPrefix = "install:"
	StepProbe         = "probe"
	StepResolveSource = "resolve_source"
	StepFetchBundle   = "fetch_bundle"
	StepDistribute    = "distribute"
	StepBinding       = "binding"
)

// StepsOfJob writes the initial step rows of a job: every step starts pending
// and in order.
func StepsOfJob(jobID string, names []string, now int64) []sqlite.ProvisionStep {
	steps := make([]sqlite.ProvisionStep, 0, len(names))
	for i, name := range names {
		steps = append(steps, sqlite.ProvisionStep{
			JobID: jobID, Ordinal: i + 1, Name: name, State: sqlite.StepPending,
			CreatedAt: now, UpdatedAt: now,
		})
	}
	return steps
}

// PackagesJSON encodes the package list of a node assembly job for the record.
func PackagesJSON(packages []string) string {
	raw, err := json.Marshal(packages)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

// PackagesOfJob decodes the package list from a job record.
func PackagesOfJob(raw string) []string {
	var out []string
	if strings.TrimSpace(raw) == "" {
		return []string{}
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return []string{}
	}
	if out == nil {
		return []string{}
	}
	return out
}
