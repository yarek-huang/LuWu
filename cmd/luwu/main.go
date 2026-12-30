// Command luwu is the personal LuWu central control service.
//
// Subcommands:
//
//	luwu serve   --data-dir DIR [--listen 127.0.0.1:7777]   run the service
//	luwu backup  --data-dir DIR --out DIR                  snapshot a backup
//	luwu restore --from DIR --data-dir DIR                 restore read-only
//	luwu verify  --from DIR                                verify a backup
//	luwu bootstrap --data-dir DIR                          print a fresh one time credential
//	luwu session revoke-all --data-dir DIR                 end every session, rotate the session key
//	luwu password set --data-dir DIR                       set the optional admin password (stdin)
//	luwu password clear --data-dir DIR                     clear the optional admin password
//	luwu version
//
// Assembly only: the business rules live in internal/app/control, the
// persistence rules in internal/store/sqlite, the browser contract in
// internal/httpapi. Nothing here decides anything about tasks or runs.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/yarek-huang/LuWu/internal/app/control"
	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/blob"
	"github.com/yarek-huang/LuWu/internal/dispatch"
	"github.com/yarek-huang/LuWu/internal/httpapi"
	"github.com/yarek-huang/LuWu/internal/managedssh"
	"github.com/yarek-huang/LuWu/internal/nodeprobe"
	"github.com/yarek-huang/LuWu/internal/operatorauth"
	"github.com/yarek-huang/LuWu/internal/provision"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// stdin is the reader the password commands take the password from. It is a
// variable so a test can feed a line without a terminal.
var stdin io.Reader = os.Stdin

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	command := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command = args[0]
		args = args[1:]
	}
	switch command {
	case "serve":
		return serve(args, stdout, stderr)
	case "backup":
		return backupCmd(args, stdout, stderr)
	case "restore":
		return restoreCmd(args, stdout, stderr)
	case "verify":
		return verifyCmd(args, stdout, stderr)
	case "bootstrap":
		return bootstrapCmd(args, stdout, stderr)
	case "session":
		return sessionCmd(args, stdout, stderr)
	case "password":
		return passwordCmd(args, stdout, stderr)
	case "version":
		fmt.Fprintln(stdout, control.Version)
		return 0
	case "__git-askpass":
		// Hidden helper git runs as GIT_ASKPASS; not listed in usage().
		return provision.RunGitAskpass(args, os.Getenv, stdout, stderr)
	case "help", "-h", "--help":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "未知子命令 %q\n", command)
		usage(stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `luwu — 个人中央控制服务

  luwu serve   --data-dir DIR [--listen 127.0.0.1:7777] [--allow-origin URL ...]
               [--runtime-config FILE] [--managed-nodes-dir DIR]
               [--disable-managed-nodes]
               [--git-http-allow-host host:port ...]
               [--session-ttl 720h] [--idle-ttl 168h]
  luwu backup  --data-dir DIR --out DIR
  luwu restore --from DIR --data-dir DIR
  luwu verify  --from DIR
  luwu bootstrap --data-dir DIR
               向正在运行的服务索取一次性引导凭据（打印到标准输出）
  luwu session revoke-all --data-dir DIR
               撤销全部会话并轮换会话密钥（服务在线走管理通道，离线直接操作数据目录）
  luwu password set --data-dir DIR
               从标准输入读取一行作为管理员登录口令（10 到 256 个字符）
  luwu password clear --data-dir DIR
               清除管理员登录口令
  luwu version
`)
}

// logger builds the sanitized JSON logger. Every log line passes the audit
// redactor, and the access log never carries a header, query or body.
func logger(w io.Writer, levelFlag string) *slog.Logger {
	level := slog.LevelInfo
	switch strings.ToLower(levelFlag) {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	return audit.NewLogger(w, audit.Options{Level: level})
}

func serve(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "控制服务数据目录（必填）")
	listen := fs.String("listen", "127.0.0.1:7777", "监听地址，必须回环")
	level := fs.String("log-level", "info", "日志级别")
	runtimeConfig := fs.String("runtime-config", "",
		"节点运行时配置（JSON）；不给出时不连接任何节点")
	managedDir := fs.String("managed-nodes-dir", "",
		"托管节点目录（钥匙串、令牌、受管 known_hosts、暂存离线包）；默认 <data-dir>/managed")
	disableManaged := fs.Bool("disable-managed-nodes", false, "禁用受管节点连接与托管钥匙串")
	defaultSessionTTL, err := durationFromEnv("LUWU_SESSION_TTL", 720*time.Hour)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	defaultIdleTTL, err := durationFromEnv("LUWU_IDLE_TTL", 168*time.Hour)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	sessionTTL := fs.Duration("session-ttl", defaultSessionTTL,
		"浏览器会话最长有效期（默认 720h 即 30 天）")
	idleTTL := fs.Duration("idle-ttl", defaultIdleTTL,
		"浏览器会话空闲多久失效（默认 168h 即 7 天）")
	var origins stringList
	fs.Var(&origins, "allow-origin", "额外允许的 Origin（可重复）")
	var httpAllowHosts stringList
	fs.Var(&httpAllowHosts, "git-http-allow-host",
		"允许明文 HTTP 拉取仓库的来源白名单，精确 host:port（可重复；默认全部拒绝）")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "--data-dir 必填")
		return 2
	}
	if *disableManaged && *managedDir != "" {
		fmt.Fprintln(stderr, "--disable-managed-nodes 与 --managed-nodes-dir 不能同时指定：前者禁用受管节点，后者要启用")
		return 2
	}
	allowHosts, err := provision.ParseHTTPAllowHosts(httpAllowHosts.values)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if *sessionTTL <= 0 {
		fmt.Fprintln(stderr, "--session-ttl 必须是正时长")
		return 2
	}
	if *idleTTL <= 0 {
		fmt.Fprintln(stderr, "--idle-ttl 必须是正时长")
		return 2
	}
	// §6.4: loopback only. Never bind a public interface "for convenience".
	if err := requireLoopback(*listen); err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 2
	}

	// The loopback administration channel is authenticated by a secret only
	// this process and the 0600 admin file know: the local CLI reads the file,
	// presents the secret, and never has to restart the service.
	adminSecret, err := newLocalAdminSecret()
	if err != nil {
		fmt.Fprintf(stderr, "无法生成本机管理密钥：%v\n", err)
		return 1
	}

	log := logger(stderr, *level)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The node side exists only when an operator handed over a configuration or
	// a managed directory. A configuration that cannot be read or does not hold
	// up is a start that fails: a service running with a configuration it could
	// not use would look wired and reach nothing.
	var staticCfg *nodeprobe.RuntimeConfig
	if *runtimeConfig != "" {
		cfg, err := nodeprobe.LoadRuntimeConfig(*runtimeConfig)
		if err != nil {
			fmt.Fprintf(stderr, "运行时配置不可用：%v\n", err)
			return 1
		}
		staticCfg = cfg
	}
	// Managed nodes are on by default: the managed directory is the operator's
	// to name or <data-dir>/managed, and on start the keyring and the git host
	// keys are made ready in it. --disable-managed-nodes turns all of it off:
	// no registry, no credential, no host key pin and no staged package is read
	// at all.
	var managed *managedssh.Manager
	if !*disableManaged {
		effectiveManagedDir := *managedDir
		if effectiveManagedDir == "" {
			effectiveManagedDir = filepath.Join(*dataDir, "managed")
		}
		mgr, err := managedssh.New(effectiveManagedDir)
		if err != nil {
			fmt.Fprintf(stderr, "托管节点目录不可用：%v\n", err)
			return 1
		}
		if err := managedssh.BootstrapDir(mgr.Dir()); err != nil {
			_ = mgr.Close()
			fmt.Fprintf(stderr, "托管钥匙串初始化失败：%v\n", err)
			return 1
		}
		managed = mgr
		defer func() { _ = managed.Close() }()
	}

	var wiring *nodeWiring
	if staticCfg != nil || managed != nil {
		wired, err := wireNodeSide(nodeSideOptions{
			Static:     staticCfg,
			Managed:    managed,
			Transports: defaultTransports(),
			Logger:     log,
		})
		if err != nil {
			fmt.Fprintf(stderr, "运行时配置不可用：%v\n", err)
			return 1
		}
		wiring = wired
		// Registered before the control service so that it is released after it:
		// the terminal bridge detaches first, then the connections it read from.
		defer func() {
			if err := wiring.Close(); err != nil {
				fmt.Fprintf(stderr, "关闭节点连接失败：%v\n", err)
			}
		}()
	}

	ctrlCfg := control.Config{
		DataDir:        *dataDir,
		ListenAddr:     *listen,
		AllowedOrigins: origins.values,
		Logger:         log,
		// The bootstrap credential goes to the trusted local terminal only.
		CredentialSink: stdout,
		SessionTTL:     *sessionTTL,
		IdleTTL:        *idleTTL,
		// The loopback admin channel is reachable only with the secret in the
		// 0600 admin file this process writes below.
		LocalAdminSecret:  adminSecret,
		GitHTTPAllowHosts: allowHosts,
	}
	// The registry of managed connections goes to the control service, which is
	// what persists a registration and registers it again when the service
	// opens. Left nil (no managed directory) nothing managed is reachable.
	ctrlCfg.ManagedNodes = managed
	if wiring != nil {
		ctrlCfg.NodeProbe = wiring.probe
		ctrlCfg.TerminalSource = wiring.source
		// The stop port routes StopRun's terminate/interrupt to the node a run
		// was started on, through the same pooled connection the probe and the
		// dispatch ports use. With no pool it stays nil and StopRun reports
		// that the runtime is not wired instead of pretending to stop anything.
		ctrlCfg.DispatchStop = newNodeStopPort(wiring.pool)
		// Dispatch needs the control service's own store and blobs, which exist
		// only once it has opened; the factory is called then, and the service
		// is registered against that one store instance.
		ports := wiring.ports
		// The workspace port is what keeps a worktree on the node it belongs
		// to: a managed node runs its own agent, a node on this machine reuses
		// gitops here, and a remote node without an agent is refused rather
		// than operated on locally.
		workspaces := wiring.workspaces
		ctrlCfg.Dispatch = func(store *sqlite.Store, blobs *blob.Store) *dispatch.Service {
			return dispatch.New(dispatch.Options{
				Store:      store,
				Ports:      ports,
				Workspaces: workspaces,
				Blobs:      blobs,
				Logger:     log,
			})
		}
	}

	ctrl, err := control.Open(ctx, ctrlCfg)
	if err != nil {
		if errors.Is(err, sqlite.ErrDataDirLocked) {
			fmt.Fprintf(stderr, "数据目录已被另一个控制服务实例占用：%s\n", *dataDir)
			return 1
		}
		fmt.Fprintf(stderr, "启动失败：%v\n", err)
		return 1
	}
	defer ctrl.Close()

	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintf(stderr, "监听失败：%v\n", err)
		return 1
	}
	// The admin file says where the service listens and carries the secret of
	// the loopback admin channel: the local CLI reads it to issue a fresh
	// bootstrap credential, revoke every session or reset the password without
	// restarting anything. It is removed when the service stops.
	if err := control.WriteAdminFile(*dataDir, listener.Addr().String(), adminSecret, os.Getpid()); err != nil {
		fmt.Fprintf(stderr, "写入本机管理文件失败：%v\n", err)
		_ = listener.Close()
		return 1
	}
	defer func() { _ = control.RemoveAdminFile(*dataDir) }()
	server := &http.Server{
		Handler: ctrl.Handler(),
		// Route the standard library's error log through the sanitized logger.
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      0, // the event stream is long lived
		IdleTimeout:       120 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		MaxHeaderBytes:    64 << 10,
	}

	serveErr := make(chan error, 1)
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
			return
		}
		serveErr <- nil
	}()
	log.Info("control_listening", "addr", listener.Addr().String(), "version", control.Version)

	select {
	case err := <-serveErr:
		if err != nil {
			fmt.Fprintf(stderr, "服务异常退出：%v\n", err)
			return 1
		}
	case <-ctx.Done():
		log.Info("control_shutdown", "reason", "signal")
	}

	// Normal shutdown: stop accepting new work, let started short transactions
	// finish, then drop the data directory lock. Remote processes are a
	// separate decision and are never stopped by this path (§11.1).
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		_ = server.Close()
	}
	return 0
}

type stringList struct{ values []string }

func (s *stringList) String() string { return strings.Join(s.values, ",") }

func (s *stringList) Set(v string) error {
	s.values = append(s.values, v)
	return nil
}

// requireLoopback rejects a listen address that is not a loopback interface.
func requireLoopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("监听地址 %q 无法解析：%w", addr, err)
	}
	if host == "" {
		return fmt.Errorf("监听地址 %q 没有主机部分；默认回环监听，不接受所有接口", addr)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("监听地址 %q 不是回环地址；远程访问请使用 SSH 隧道", addr)
	}
	return nil
}

func backupCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "控制服务数据目录（必填）")
	out := fs.String("out", "", "备份输出目录（必填，必须不存在）")
	level := fs.String("log-level", "info", "日志级别")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dataDir == "" || *out == "" {
		fmt.Fprintln(stderr, "--data-dir 与 --out 必填")
		return 2
	}
	manifest, err := control.CreateBackup(context.Background(), *dataDir, *out, control.Config{
		Logger: logger(stderr, *level),
	})
	if err != nil {
		fmt.Fprintf(stderr, "备份失败：%v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "备份完成：%s\n内容摘要=%s 结构版本=%d 审计高水位=%d\n",
		*out, manifest.ContentDigest, manifest.SchemaVersion, manifest.AuditHighWater)
	fmt.Fprintf(stdout, "数据库摘要=%s 大小=%d\n", manifest.Database.Digest, manifest.Database.Size)
	return 0
}

func restoreCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	from := fs.String("from", "", "备份目录（必填）")
	dataDir := fs.String("data-dir", "", "恢复目标数据目录（必填，必须是空目录）")
	level := fs.String("log-level", "info", "日志级别")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *from == "" || *dataDir == "" {
		fmt.Fprintln(stderr, "--from 与 --data-dir 必填")
		return 2
	}
	result, err := control.Restore(context.Background(), *from, *dataDir, control.Config{
		Logger: logger(stderr, *level),
	})
	if err != nil {
		fmt.Fprintf(stderr, "恢复失败：%v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "已恢复到 %s，模式=%s（只读）\n", *dataDir, result.Mode)
	fmt.Fprintf(stdout, "新安装身份=%s 撤销会话=%d 撤销 ticket=%d 失效引导凭据=%d\n",
		result.InstallationID, result.RevokedSessions, result.RevokedTickets, result.ExpiredBootstrapTokens)
	fmt.Fprintf(stdout, "恢复后的一次性引导凭据：%s\n", result.BootstrapCredential)
	fmt.Fprintln(stdout, "恢复副本禁止派发与终端写入；核对节点现场并由用户确认后才能退出只读模式。")
	return 0
}

func verifyCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	from := fs.String("from", "", "备份目录（必填）")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *from == "" {
		fmt.Fprintln(stderr, "--from 必填")
		return 2
	}
	report, err := control.VerifyBackup(context.Background(), *from)
	if err != nil {
		fmt.Fprintf(stderr, "校验失败：%v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "校验通过：结构版本=%d 内容摘要=%s 表数=%d\n",
		report.SchemaVersion, report.ContentDigest, len(report.TableCounts))
	return 0
}

// newLocalAdminSecret returns the 32 byte secret of the loopback admin
// channel, base64url encoded. Like the session path it is compared in constant
// time on the server side.
func newLocalAdminSecret() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// durationFromEnv resolves a duration default: the environment variable when it
// is set and valid, otherwise the built-in default. A malformed value is a
// start that fails rather than a silent fallback to a TTL the operator did not
// ask for.
func durationFromEnv(name string, fallback time.Duration) (time.Duration, error) {
	raw, ok := os.LookupEnv(name)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("环境变量 %s=%q 不是合法的正时长（例如 720h）", name, raw)
	}
	return d, nil
}

// bootstrapCmd asks the running service for a fresh one time bootstrap
// credential over the loopback admin channel and prints it to stdout. The
// service does not have to be restarted, and no existing session is touched.
func bootstrapCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("bootstrap", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "控制服务数据目录（必填）")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "--data-dir 必填")
		return 2
	}
	admin, err := control.ReadAdminFile(*dataDir)
	if err != nil {
		fmt.Fprintf(stderr, "控制服务未在运行（读不到 %s 里的本机管理文件）：%v\n", *dataDir, err)
		return 1
	}
	var out struct {
		Token     string `json:"token"`
		ExpiresAt int64  `json:"expires_at"`
	}
	if err := control.LocalAdminCall(context.Background(), admin, http.MethodPost,
		"/api/v1/local-admin/bootstrap", nil, &out); err != nil {
		fmt.Fprintf(stderr, "无法通过本机管理通道签发引导凭据：%v\n", err)
		return 1
	}
	if out.Token == "" {
		fmt.Fprintln(stderr, "控制服务没有返回引导凭据")
		return 1
	}
	fmt.Fprintf(stdout, "一次性引导凭据（有效期 %s，请粘贴到浏览器）：%s\n",
		httpapi.DefaultBootstrapTTL, out.Token)
	return 0
}

// sessionCmd dispatches the session maintenance subcommands.
func sessionCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, "用法：luwu session revoke-all --data-dir DIR")
		return 2
	}
	switch args[0] {
	case "revoke-all":
		return sessionRevokeAllCmd(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "未知的 session 子命令 %q（只支持 revoke-all）\n", args[0])
		return 2
	}
}

// sessionRevokeAllCmd ends every session, ticket, pairing credential and unused
// bootstrap credential, and rotates the session key. With the service running
// it goes over the loopback admin channel; with it stopped it takes the data
// directory lock and does the same offline.
func sessionRevokeAllCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("session revoke-all", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "控制服务数据目录（必填）")
	level := fs.String("log-level", "info", "日志级别")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "--data-dir 必填")
		return 2
	}
	ctx := context.Background()
	if admin, err := control.ReadAdminFile(*dataDir); err == nil {
		var out struct {
			RevokedSessions int64 `json:"revoked_sessions"`
		}
		if err := control.LocalAdminCall(ctx, admin, http.MethodPost,
			"/api/v1/local-admin/sessions/revoke-all", nil, &out); err == nil {
			fmt.Fprintf(stdout, "已撤销全部会话（%d 个）并轮换会话密钥\n", out.RevokedSessions)
			return 0
		}
		// A stale admin file (the service stopped without cleaning up) is not
		// fatal: fall through to the offline path. If the service really is
		// running, the data directory lock refuses and says so.
		fmt.Fprintln(stderr, "在线撤销不可用，尝试离线撤销…")
	}
	revoked, err := control.RevokeAllSessionsOffline(ctx, *dataDir, control.Config{
		Logger: logger(stderr, *level),
	})
	if err != nil {
		if errors.Is(err, sqlite.ErrDataDirLocked) {
			fmt.Fprintln(stderr, "控制服务正在运行，但本机管理通道不可用；请重新启动服务后再试")
			return 1
		}
		fmt.Fprintf(stderr, "撤销会话失败：%v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "已离线撤销全部会话（%d 个）并作废旧会话密钥\n", revoked)
	return 0
}

// passwordCmd dispatches the administrator password subcommands.
func passwordCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, "用法：luwu password set|clear --data-dir DIR")
		return 2
	}
	switch args[0] {
	case "set":
		return passwordSetCmd(args[1:], stdout, stderr)
	case "clear":
		return passwordClearCmd(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "未知的 password 子命令 %q（只支持 set 与 clear）\n", args[0])
		return 2
	}
}

// passwordSetCmd reads the password from stdin (never from a command line
// argument, which would end up in the shell history and the process list) and
// writes it either through the running service or, with the service stopped,
// straight into the data directory.
func passwordSetCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("password set", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "控制服务数据目录（必填）")
	level := fs.String("log-level", "info", "日志级别")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "--data-dir 必填")
		return 2
	}
	password, err := readPasswordLine(stderr)
	if err != nil {
		fmt.Fprintf(stderr, "读取口令失败：%v\n", err)
		return 1
	}
	if err := operatorauth.ValidatePassword(password); err != nil {
		fmt.Fprintln(stderr, "新口令长度需在 10 到 256 个字符之间")
		return 2
	}
	ctx := context.Background()
	if admin, err := control.ReadAdminFile(*dataDir); err == nil {
		var out map[string]any
		if err := control.LocalAdminCall(ctx, admin, http.MethodPost, "/api/v1/local-admin/password",
			map[string]string{"action": "set", "password": password}, &out); err == nil {
			fmt.Fprintln(stdout, "管理员登录口令已设置（对运行中的服务立即生效）")
			return 0
		}
		fmt.Fprintln(stderr, "在线设置不可用，尝试离线写入…")
	}
	if _, err := control.SetOperatorPasswordOffline(ctx, *dataDir, password, control.Config{
		Logger: logger(stderr, *level),
	}); err != nil {
		switch {
		case errors.Is(err, control.ErrRecoveryReadOnly):
			fmt.Fprintln(stderr, "该数据目录处于只读恢复模式，不允许设置登录口令")
		case errors.Is(err, sqlite.ErrDataDirLocked):
			fmt.Fprintln(stderr, "控制服务正在运行，但本机管理通道不可用；请重新启动服务后再试")
		default:
			fmt.Fprintf(stderr, "设置口令失败：%v\n", err)
		}
		return 1
	}
	fmt.Fprintln(stdout, "管理员登录口令已写入数据目录（下次启动生效）")
	return 0
}

// passwordClearCmd removes the administrator password, through the running
// service when there is one and offline otherwise.
func passwordClearCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("password clear", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", "", "控制服务数据目录（必填）")
	level := fs.String("log-level", "info", "日志级别")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "--data-dir 必填")
		return 2
	}
	ctx := context.Background()
	if admin, err := control.ReadAdminFile(*dataDir); err == nil {
		var out map[string]any
		if err := control.LocalAdminCall(ctx, admin, http.MethodPost, "/api/v1/local-admin/password",
			map[string]string{"action": "clear"}, &out); err == nil {
			fmt.Fprintln(stdout, "管理员登录口令已清除（对运行中的服务立即生效）")
			return 0
		}
		fmt.Fprintln(stderr, "在线清除不可用，尝试离线清除…")
	}
	if err := control.ClearOperatorPasswordOffline(ctx, *dataDir, control.Config{
		Logger: logger(stderr, *level),
	}); err != nil {
		switch {
		case errors.Is(err, control.ErrRecoveryReadOnly):
			fmt.Fprintln(stderr, "该数据目录处于只读恢复模式，不允许修改登录口令")
		case errors.Is(err, sqlite.ErrDataDirLocked):
			fmt.Fprintln(stderr, "控制服务正在运行，但本机管理通道不可用；请重新启动服务后再试")
		default:
			fmt.Fprintf(stderr, "清除口令失败：%v\n", err)
		}
		return 1
	}
	fmt.Fprintln(stdout, "管理员登录口令已从数据目录清除")
	return 0
}

// readPasswordLine reads one line from stdin as the password: the trailing
// newline (CRLF included) is dropped, nothing else is trimmed — leading and
// trailing spaces are part of the password. An interactive terminal gets a
// prompt on stderr so stdout stays clean for a pipe.
func readPasswordLine(promptTo io.Writer) (string, error) {
	if isTerminal(stdin) {
		fmt.Fprint(promptTo, "请输入管理员登录口令（10 到 256 个字符，按回车结束）：")
	}
	reader := bufio.NewReader(stdin)
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		if err != nil {
			return "", errors.New("标准输入没有内容")
		}
		return "", errors.New("口令为空")
	}
	return line, nil
}

// isTerminal reports whether r is a terminal, so the prompt only appears when
// a person is looking at it.
func isTerminal(r io.Reader) bool {
	file, ok := r.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}
