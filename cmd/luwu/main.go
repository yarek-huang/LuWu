// Command luwu is the personal LuWu central control service.
//
// Subcommands:
//
//	luwu serve   --data-dir DIR [--listen 127.0.0.1:7777]   run the service
//	luwu backup  --data-dir DIR --out DIR                  snapshot a backup
//	luwu restore --from DIR --data-dir DIR                 restore read-only
//	luwu verify  --from DIR                                verify a backup
//	luwu version
//
// Assembly only: the business rules live in internal/app/control, the
// persistence rules in internal/store/sqlite, the browser contract in
// internal/httpapi. Nothing here decides anything about tasks or runs.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/yarek-huang/LuWu/internal/app/control"
	"github.com/yarek-huang/LuWu/internal/audit"
	"github.com/yarek-huang/LuWu/internal/blob"
	"github.com/yarek-huang/LuWu/internal/dispatch"
	"github.com/yarek-huang/LuWu/internal/nodeprobe"
	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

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
	case "version":
		fmt.Fprintln(stdout, control.Version)
		return 0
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
               [--runtime-config FILE]
  luwu backup  --data-dir DIR --out DIR
  luwu restore --from DIR --data-dir DIR
  luwu verify  --from DIR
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
	var origins stringList
	fs.Var(&origins, "allow-origin", "额外允许的 Origin（可重复）")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "--data-dir 必填")
		return 2
	}
	// §6.4: loopback only. Never bind a public interface "for convenience".
	if err := requireLoopback(*listen); err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 2
	}

	log := logger(stderr, *level)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The node side exists only when an operator handed over a configuration.
	// A configuration that cannot be read or does not hold up is a start that
	// fails: a service running with a configuration it could not use would look
	// wired and reach nothing.
	var wiring *nodeWiring
	if *runtimeConfig != "" {
		cfg, err := nodeprobe.LoadRuntimeConfig(*runtimeConfig)
		if err != nil {
			fmt.Fprintf(stderr, "运行时配置不可用：%v\n", err)
			return 1
		}
		wiring, err = wireNodes(cfg, defaultTransports(), log)
		if err != nil {
			fmt.Fprintf(stderr, "运行时配置不可用：%v\n", err)
			return 1
		}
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
	}
	if wiring != nil {
		ctrlCfg.NodeProbe = wiring.probe
		ctrlCfg.TerminalSource = wiring.source
		// Dispatch needs the control service's own store and blobs, which exist
		// only once it has opened; the factory is called then, and the service
		// is registered against that one store instance.
		ports := wiring.ports
		ctrlCfg.Dispatch = func(store *sqlite.Store, blobs *blob.Store) *dispatch.Service {
			return dispatch.New(dispatch.Options{
				Store:  store,
				Ports:  ports,
				Blobs:  blobs,
				Logger: log,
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
