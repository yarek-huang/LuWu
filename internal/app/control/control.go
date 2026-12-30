// Package control wires the personal central control service: data directory
// lock, migrations, install identity, the read-only recovery guard and the
// browser entry. It is the reusable entry point main and the tests share.
package control

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/yarek-huang/LuWu/internal/blob"
	"github.com/yarek-huang/LuWu/internal/dispatch"
	"github.com/yarek-huang/LuWu/internal/httpapi"
	"github.com/yarek-huang/LuWu/internal/managedssh"
	"github.com/yarek-huang/LuWu/internal/nodeprobe"
	"github.com/yarek-huang/LuWu/internal/provision"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
	"github.com/yarek-huang/LuWu/internal/terminal"
	"github.com/yarek-huang/LuWu/web"
)

// DispatchFactory 构建派发服务。派发必须用控制服务自己的存储与内容寻址存储，
// 所以装配方给的是一个工厂而不是一个已经建好的服务：Open 在存储就绪之后调用它。
//
// 它拿到的存储就是这一个服务实例的存储，注册也只对这一份存储生效，因此同一个
// 进程里的两个控制服务实例互不可见。
type DispatchFactory func(store *sqlite.Store, blobs *blob.Store) *dispatch.Service

// Version identifies this build in health reports and backup manifests.
const Version = "0.2.5"

// Names of the files that live in a control data directory.
const (
	DatabaseFileName = "luwu.db"
	installMarker    = "install.id"
)

// ErrTargetNotEmpty means a restore refused to write into a directory that
// already holds a control database.
var ErrTargetNotEmpty = errors.New("control: restore target already contains a database")

// Config configures one control service instance.
type Config struct {
	// DataDir is the data directory. It is locked exclusively while running.
	DataDir string
	// ListenAddr is the loopback address main binds; recorded for diagnostics.
	ListenAddr string
	// AllowedHosts / AllowedOrigins extend the browser entry policy. The
	// default is loopback Host plus exact same Origin only.
	AllowedHosts   []string
	AllowedOrigins []string
	Logger         *slog.Logger
	Now            func() time.Time

	SessionTTL   time.Duration
	IdleTTL      time.Duration
	TicketTTL    time.Duration
	BootstrapTTL time.Duration
	// PairingTTL is how long a pairing credential issued by one logged in end
	// for another stays usable. Zero falls back to the httpapi default.
	PairingTTL time.Duration

	// LocalAdminSecret authenticates the loopback administration channel. It
	// is generated per process by `luwu serve` and written to .luwu.admin in
	// the data directory for the local CLI; left empty the channel is disabled
	// and every local-admin request is refused.
	LocalAdminSecret string

	// PasswordIterations is the PBKDF2 cost of a newly set administrator
	// password; zero selects the production default (600 000). Tests lower it
	// to keep a unit test fast.
	PasswordIterations int

	// Web serves the built React page on the API's own origin. Left nil the
	// build's own handler is used (embedded artifacts with `-tags webui`, a
	// "not built" answer otherwise). It is a field so a test can serve a
	// fixture tree without a Node toolchain.
	Web http.Handler

	// Store tunes the SQLite layer.
	Store sqlite.Config

	// CredentialSink receives the one time bootstrap credential. It is the
	// trusted local terminal (stdout); it is never the log sink.
	CredentialSink io.Writer

	// NodeProbe observes a node through its runtime. Left nil, the service can
	// only record client self-reports and says so when a probe is requested:
	// this build has no real node transport.
	NodeProbe nodeprobe.Probe

	// TerminalSource is the node side of the browser terminal stream. Left nil
	// (the default in this build) every terminal endpoint is refused instead of
	// fabricating a terminal: only a simulated source is ever wired in for L1,
	// never a real hc runtime or a coding CLI.
	TerminalSource terminal.Source
	// TerminalOptions tunes the terminal bridge (flow control bounds, control
	// TTL). Zero values fall back to the §6.2 defaults.
	TerminalOptions terminal.Options

	// Dispatch builds the dispatch service once the store and the content
	// addressed store exist. Left nil (the default in this build) no dispatch
	// service is registered and every dispatch endpoint answers 503: this build
	// is not wired to any node runtime, so it cannot dispatch.
	Dispatch DispatchFactory

	// DispatchStop is the node runtime port StopRun uses to ask a node to
	// terminate the process a run started. Left nil, the dispatch service falls
	// back to a node runtime that itself offers StopAndInspect/Interrupt; with
	// neither, StopRun records the stop intent and reports that the runtime is
	// not wired — it never fabricates a stop fact.
	DispatchStop dispatch.StopPort

	// ManagedNodes is the managed connection layer: the SSH registry of the
	// directory an operator opened with --managed-nodes-dir. Left nil (the
	// default) no managed node is reachable at all — GET /managed-nodes answers
	// enabled:false, nothing is scanned or registered, and every assembly or
	// distribution endpoint answers 503. It is opt-in per process because
	// turning it on hands this service the right to install software on the
	// nodes a person registered.
	ManagedNodes *managedssh.Manager

	// GitHTTPAllowHosts is the operator's plaintext HTTP allow list: exact
	// host:port entries already validated by provision.ParseHTTPAllowHosts.
	// Empty (the default) refuses every http:// repository source.
	GitHTTPAllowHosts []string
}

func (c Config) normalize() Config {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.DiscardHandler)
	}
	if c.BootstrapTTL <= 0 {
		c.BootstrapTTL = httpapi.DefaultBootstrapTTL
	}
	if c.CredentialSink == nil {
		c.CredentialSink = io.Discard
	}
	if c.Web == nil {
		c.Web = web.Handler()
	}
	c.Store.Path = filepath.Join(c.DataDir, DatabaseFileName)
	if c.Store.Now == nil {
		c.Store.Now = c.Now
	}
	return c
}

// Control is one running control service instance.
type Control struct {
	cfg             Config
	store           *sqlite.Store
	terminals       *terminal.Bridge
	dispatch        *dispatch.Service
	provision       *provision.Service
	lock            *sqlite.DirLock
	api             *httpapi.Server
	installation    sqlite.Installation
	identity        sqlite.Identity
	freshToken      string
	recoveredCopy   bool
	closed          bool
	previousInstall string
	// freshTokenFirstSession records that the credential printed at startup
	// stays valid until the first session exists rather than for BootstrapTTL.
	freshTokenFirstSession bool

	// Startup maintenance of the dispatch service runs in the background: it
	// reconciles the active runs a previous process left behind and rebuilds
	// the first-instruction readiness retry for the runs still waiting for it.
	// It never blocks Open; Close cancels it and waits for it to finish.
	bgMu     sync.Mutex
	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgWG     sync.WaitGroup
	scanDone chan struct{}
}

// Open locks the data directory, migrates the database, resolves the install
// identity and prepares the HTTP entry.
//
// Three startup cases are distinguished (§11.1, §11.3):
//   - empty database: a brand new installation, writable, credential printed;
//   - marker matches the database: ordinary restart, mode kept as stored;
//   - marker missing or different: this database was copied or restored, so it
//     gets a new installation identity, recovery read-only mode, revoked
//     sessions and tickets, and a fresh bootstrap credential.
func Open(ctx context.Context, cfg Config) (*Control, error) {
	cfg = cfg.normalize()
	if strings.TrimSpace(cfg.DataDir) == "" {
		return nil, errors.New("control: empty data directory")
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("control: create data directory: %w", err)
	}

	lock, err := sqlite.AcquireDirLock(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	store, err := sqlite.Open(cfg.Store)
	if err != nil {
		_ = lock.Release()
		return nil, err
	}
	applied, err := store.Migrate(ctx)
	if err != nil {
		_ = store.Close()
		_ = lock.Release()
		return nil, err
	}
	if applied > 0 {
		cfg.Logger.Info("migrations_applied", "count", applied)
	}

	c := &Control{cfg: cfg, store: store, lock: lock}
	newInstallation, err := c.prepareInstallation(ctx)
	if err != nil {
		_ = store.Close()
		_ = lock.Release()
		return nil, err
	}

	// The session key lives in session.key so browser sessions survive an
	// ordinary restart; a fresh installation, a recovered copy or a restore
	// rotates it, which is what kills the sessions of the previous one.
	sessionKey, err := loadOrCreateSessionKey(cfg.DataDir, newInstallation || c.recoveredCopy)
	if err != nil {
		_ = store.Close()
		_ = lock.Release()
		return nil, err
	}

	blobs, err := blob.New(cfg.DataDir)
	if err != nil {
		_ = store.Close()
		_ = lock.Release()
		return nil, err
	}

	if cfg.TerminalSource != nil {
		termOpts := cfg.TerminalOptions
		termOpts.Logger = cfg.Logger
		if termOpts.Now == nil {
			termOpts.Now = cfg.Now
		}
		if termOpts.Writable == nil {
			// The control service itself must be writable: a copy running in
			// read-only recovery mode grants no input authority.
			termOpts.Writable = func() bool {
				inst, err := store.Installation(context.Background(), store.Read())
				if err != nil {
					return false
				}
				return inst.Mode == sqlite.ModeActive
			}
		}
		c.terminals = terminal.NewBridge(store, cfg.TerminalSource, termOpts)
	}

	// Dispatch is registered against this store instance, after the store and
	// the blobs exist and before the browser entry can serve a request. Without
	// a factory nothing is registered and the dispatch endpoints answer 503.
	if cfg.Dispatch != nil {
		if svc := cfg.Dispatch(store, blobs); svc != nil {
			if cfg.DispatchStop != nil {
				svc.SetStopPort(cfg.DispatchStop)
			}
			httpapi.RegisterDispatch(store, svc)
			c.dispatch = svc
		}
	}

	// Managed nodes come after the store exists and before the browser entry:
	// the service reconciles the jobs a previous process left unfinished and
	// hands the registrations a person already recorded to the connector, so
	// the first request reads a service that is really wired.
	if err := c.openProvision(ctx); err != nil {
		c.stopDispatch()
		_ = store.Close()
		_ = lock.Release()
		return nil, err
	}

	c.api, err = httpapi.New(httpapi.Deps{
		Store:        store,
		NodeProbe:    cfg.NodeProbe,
		Terminals:    c.terminals,
		Blobs:        blobs,
		Provision:    c.provision,
		Logger:       cfg.Logger,
		Now:          cfg.Now,
		SessionTTL:   cfg.SessionTTL,
		IdleTTL:      cfg.IdleTTL,
		TicketTTL:    cfg.TicketTTL,
		PairingTTL:   cfg.PairingTTL,
		SessionKey:   sessionKey,
		Web:          cfg.Web,
		AllowedHosts: cfg.AllowedHosts,
		// The browser entry accepts the request's own origin, and the SSH
		// tunnel case is an explicit opt-in here rather than a wildcard.
		AllowedOrigins:     cfg.AllowedOrigins,
		Version:            Version,
		PasswordIterations: cfg.PasswordIterations,
		LocalAdminSecret:   cfg.LocalAdminSecret,
		LocalAdmin: httpapi.LocalAdminHooks{
			// The running service answers the loopback admin channel: the
			// closures read c.api at call time, after it has been built.
			IssueBootstrap: func(ctx context.Context) (string, int64, error) {
				plain, err := c.IssueBootstrapToken(ctx)
				if err != nil {
					return "", 0, err
				}
				expiresAt := cfg.Now().UTC().UnixMilli() + cfg.BootstrapTTL.Milliseconds()
				return plain, expiresAt, nil
			},
			RevokeAll: func(ctx context.Context, requestID string) (int64, error) {
				return c.RevokeAllSessions(ctx, requestID)
			},
		},
	})
	if err != nil {
		// The registration is keyed by this store instance; a start that fails
		// must not leave it (or the service's goroutines) behind.
		c.stopDispatch()
		// The provisioning workers write to the store this start is unwinding,
		// so they stop before it is closed.
		c.closeProvision()
		_ = store.Close()
		_ = lock.Release()
		return nil, err
	}

	// The credential goes to the trusted terminal, never to the log. With no
	// live session at all (a fresh installation, or a recovered copy nobody
	// has logged into yet) it stays valid until the first session exists, so
	// setting the machine up cannot be raced by the 30 minute window.
	if err := c.issueStartupCredential(ctx); err != nil {
		c.stopDispatch()
		c.closeProvision()
		_ = store.Close()
		_ = lock.Release()
		return nil, err
	}
	fmt.Fprintf(cfg.CredentialSink, "LuWu 控制服务已就绪 数据目录=%s 模式=%s 安装=%s\n",
		cfg.DataDir, c.installation.Mode, c.installation.ID)
	if c.freshToken != "" {
		if c.freshTokenFirstSession {
			fmt.Fprintf(cfg.CredentialSink,
				"一次性引导凭据（首次登录前有效，单次使用，请粘贴到浏览器）：%s\n", c.freshToken)
		} else {
			fmt.Fprintf(cfg.CredentialSink,
				"一次性引导凭据（有效期 %s，请粘贴到浏览器）：%s\n", cfg.BootstrapTTL, c.freshToken)
		}
	}
	// A previous process may have left active runs behind (a crashed sender, a
	// CLI that never reported idle, a stop that was never confirmed): reconcile
	// them and rebuild the first-instruction readiness retry in the background.
	// It never delays this return and Close waits for it.
	c.startDispatchMaintenance()
	return c, nil
}

// Handler is the HTTP entry of the service.
func (c *Control) Handler() http.Handler { return c.api.Handler() }

// Store exposes the persistence layer for backup and maintenance commands.
func (c *Control) Store() *sqlite.Store { return c.store }

// Installation is the resolved installation identity at startup.
func (c *Control) Installation() sqlite.Installation { return c.installation }

// Identity is the personal actor and workspace.
func (c *Control) Identity() sqlite.Identity { return c.identity }

// BootstrapCredential is the one time credential issued during Open.
func (c *Control) BootstrapCredential() string { return c.freshToken }

// RecoveredCopy reports whether Open detected a copied or restored database.
func (c *Control) RecoveredCopy() bool { return c.recoveredCopy }

// PreviousInstallationID is the identity the restored copy used to carry.
func (c *Control) PreviousInstallationID() string { return c.previousInstall }

// CurrentInstallation reads the installation row, so callers see mode changes
// made through the API rather than a stale startup value.
func (c *Control) CurrentInstallation(ctx context.Context) (sqlite.Installation, error) {
	inst, err := c.store.Installation(ctx, c.store.Read())
	if err != nil {
		return sqlite.Installation{}, err
	}
	return *inst, nil
}

// firstSessionCredentialLifetime is how long a credential issued while nobody
// was logged in stays valid: effectively until it is used. It exists only to
// give the row an expiry; the credential is retired the moment the first
// session is created (see sqlite.ExpireFirstSessionBootstrapTokens).
const firstSessionCredentialLifetime = 100 * 365 * 24 * time.Hour

// IssueBootstrapToken mints a fresh one time credential and invalidates any
// unused one, then returns the plain value for the local terminal. It is the
// on-demand path (`luwu bootstrap`, the loopback admin channel) and always
// issues a short lived credential (BootstrapTTL, 30 minutes by default).
func (c *Control) IssueBootstrapToken(ctx context.Context) (string, error) {
	return c.issueBootstrapToken(ctx, false, c.cfg.BootstrapTTL)
}

// issueBootstrapToken mints one credential, retiring every unused one first so
// exactly one bootstrap credential is ever live. untilFirstSession marks the
// credential printed at startup for an installation with no session at all.
func (c *Control) issueBootstrapToken(ctx context.Context, untilFirstSession bool, lifetime time.Duration) (string, error) {
	plain, digest, err := newCredential()
	if err != nil {
		return "", err
	}
	now := c.cfg.Now().UTC().UnixMilli()
	inst, err := c.CurrentInstallation(ctx)
	if err != nil {
		return "", err
	}
	err = c.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := c.store.ExpireOpenBootstrapTokens(ctx, tx, now); err != nil {
			return err
		}
		return c.store.InsertBootstrapToken(ctx, tx, sqlite.BootstrapToken{
			ID:                uuid.NewString(),
			InstallationID:    inst.ID,
			Hash:              digest,
			CreatedAt:         now,
			ExpiresAt:         now + lifetime.Milliseconds(),
			UntilFirstSession: untilFirstSession,
		})
	})
	if err != nil {
		return "", err
	}
	return plain, nil
}

// issueStartupCredential issues the credential printed to the trusted terminal
// when the service starts. When the installation has no live session at all
// (a fresh install, or a recovered copy nobody has logged into yet) it stays
// valid until the first session exists; when there are live sessions it is the
// ordinary 30 minute credential.
func (c *Control) issueStartupCredential(ctx context.Context) error {
	now := c.cfg.Now().UTC().UnixMilli()
	inst, err := c.CurrentInstallation(ctx)
	if err != nil {
		return err
	}
	live, err := c.store.CountLiveSessions(ctx, c.store.Read(), inst.ID, now, c.cfg.IdleTTL.Milliseconds())
	if err != nil {
		return err
	}
	if live == 0 {
		plain, err := c.issueBootstrapToken(ctx, true, firstSessionCredentialLifetime)
		if err != nil {
			return err
		}
		c.freshToken = plain
		c.freshTokenFirstSession = true
		return nil
	}
	plain, err := c.IssueBootstrapToken(ctx)
	if err != nil {
		return err
	}
	c.freshToken = plain
	c.freshTokenFirstSession = false
	return nil
}

// Close releases the database and the data directory lock.
func (c *Control) Close() error {
	if c.closed {
		return nil
	}
	c.closed = true
	var first error
	if c.terminals != nil {
		// Detaching every terminal connection comes first: no input frame may
		// outlive the store it would be recorded in.
		c.terminals.Close()
	}
	// The provisioning workers go next, for the same reason: a job still
	// running would write to the store this close is about to release, and it
	// is released only once every worker has stopped.
	c.closeProvision()
	// The dispatch service is registered against this store instance and runs
	// background goroutines against it (startup reconcile, first-instruction
	// readiness retry): they are cancelled and waited for before the store is
	// released, so a later instance of the same data directory never finds a
	// service pointing at a closed store.
	c.stopDispatch()
	if c.store != nil {
		if err := c.store.Close(); err != nil {
			first = err
		}
	}
	if c.lock != nil {
		if err := c.lock.Release(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// startDispatchMaintenance launches the one background pass a restarted control
// service does for dispatch: reconcile every active run (read-only observation
// plus the same conservative rules as a manual check), then rebuild the
// first-instruction readiness retry for the runs still waiting for it.
//
// It returns immediately and does nothing without a dispatch service or in a
// read-only recovery copy. DispatchScanDone reports when the pass finished.
func (c *Control) startDispatchMaintenance() {
	if c.dispatch == nil || c.installation.Mode != sqlite.ModeActive {
		return
	}
	c.bgMu.Lock()
	if c.bgCancel != nil {
		c.bgMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	c.bgCtx, c.bgCancel, c.scanDone = ctx, cancel, done
	c.bgMu.Unlock()

	svc := c.dispatch
	c.bgWG.Add(1)
	go func() {
		defer c.bgWG.Done()
		defer close(done)
		// Observed facts only: a run whose node cannot be reached, whose
		// record cannot be bound or whose residual writes were not checked
		// stays active; only a proven conclusion releases it.
		results, err := svc.ReconcileActiveOnce(ctx)
		if err != nil && ctx.Err() == nil {
			c.cfg.Logger.Warn("dispatch_startup_reconcile_failed", "reason", err.Error())
		}
		if len(results) > 0 {
			released := 0
			for _, r := range results {
				if r.Released {
					released++
				}
			}
			c.cfg.Logger.Info("dispatch_startup_reconciled",
				"checked", len(results), "released", released)
		}
		if ctx.Err() != nil {
			return
		}
		scheduled, rerr := svc.ResumeFirstInstructionRetries(ctx)
		if rerr != nil && ctx.Err() == nil {
			c.cfg.Logger.Warn("dispatch_startup_retry_failed", "reason", rerr.Error())
		}
		if scheduled > 0 {
			c.cfg.Logger.Info("dispatch_startup_instruction_retries", "runs", scheduled)
		}
	}()
}

// DispatchScanDone returns a channel closed once the startup dispatch pass has
// finished (nil when no dispatch service or background pass was started). A
// test waits on it instead of polling.
func (c *Control) DispatchScanDone() <-chan struct{} {
	c.bgMu.Lock()
	defer c.bgMu.Unlock()
	if c.scanDone == nil {
		return nil
	}
	return c.scanDone
}

// stopDispatch cancels the background pass and the dispatch service's own
// goroutines, waits for both, unregisters the service from the HTTP entry and
// forgets it. Safe before the pass was started and safe to call twice.
func (c *Control) stopDispatch() {
	c.bgMu.Lock()
	cancel := c.bgCancel
	c.bgCancel = nil
	c.bgMu.Unlock()
	if cancel != nil {
		cancel()
	}
	c.bgWG.Wait()
	svc := c.dispatch
	c.dispatch = nil
	if svc == nil {
		return
	}
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelWait()
	_ = svc.Close(waitCtx)
	if c.store != nil {
		httpapi.UnregisterDispatch(c.store)
	}
}

// openProvision builds the managed node provisioning service when this build
// has a managed connection layer and the installation is writable.
//
// Both start up steps belong to opening, not to serving: a job that was still
// queued or running when the previous process stopped becomes `unknown` here,
// because its outcome cannot be known from this side and nothing is ever
// replayed against the node; and every registration a person already recorded
// is handed to the connector, so a restarted service can reach the nodes it was
// allowed to reach without asking again.
//
// A recovery copy gets no service at all: it is read-only, so it writes
// nothing, registers nothing and runs no assembly or distribution.
func (c *Control) openProvision(ctx context.Context) error {
	if c.cfg.ManagedNodes == nil || c.installation.Mode != sqlite.ModeActive {
		return nil
	}
	svc := provision.New(provision.Options{
		Store:             c.store,
		Connector:         c.cfg.ManagedNodes,
		Probe:             c.cfg.NodeProbe,
		GitHTTPAllowHosts: c.cfg.GitHTTPAllowHosts,
		Now:               c.cfg.Now,
		Logger:            c.cfg.Logger,
	})
	if svc == nil || !svc.Enabled() {
		return nil
	}
	recovered, err := svc.Recover(ctx)
	if err != nil {
		svc.Close()
		return fmt.Errorf("control: 受管节点作业恢复失败: %w", err)
	}
	if len(recovered) > 0 {
		c.cfg.Logger.Warn("provision_jobs_set_unknown", "count", len(recovered))
	}
	registered, err := svc.RegisterStored(ctx)
	if err != nil {
		svc.Close()
		return fmt.Errorf("control: 恢复已登记的受管节点连接失败: %w", err)
	}
	if registered > 0 {
		c.cfg.Logger.Info("managed_nodes_registered", "count", registered)
	}
	c.provision = svc
	return nil
}

// closeProvision stops every provisioning worker and forgets the service. It
// waits for the workers, so a close never leaves a goroutine writing to a store
// that is released right after it.
func (c *Control) closeProvision() {
	if c.provision != nil {
		c.provision.Close()
		c.provision = nil
	}
}

// newCredential returns a random credential and its digest.
func newCredential() (string, []byte, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", nil, err
	}
	plain := base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(plain))
	return plain, sum[:], nil
}
