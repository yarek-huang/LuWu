package provision

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yarek-huang/LuWu/internal/store/sqlite"
)

// ---------------------------------------------------------------------------
// Test helpers
// ---------------------------------------------------------------------------

func packageDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// fetchService builds a service over the runner fixture with the given HTTPS
// client — an httptest TLS server's client, so nothing here touches the
// network.
func fetchService(t *testing.T, f *runnerFixture, client *http.Client) *Service {
	t.Helper()
	svc := New(Options{
		Store:             f.store,
		Connector:         f.conn,
		Git:               f.git,
		Probe:             f.probe,
		WorkRoot:          filepath.Join(f.dir, "work-fetch"),
		Now:               f.clock.Now,
		PackageHTTPClient: client,
	})
	if svc == nil {
		t.Fatal("服务没有建起来")
	}
	t.Cleanup(svc.Close)
	return svc
}

// countingServer answers every GET with body and counts the hits. The client
// it returns trusts the test certificate.
func countingServer(t *testing.T, body []byte) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// countingServerPlain is the plaintext twin of countingServer: it is the
// downgrade target the redirect guard must refuse to follow.
func countingServerPlain(t *testing.T, body []byte) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// fetchErr asserts err is a *PackageFetchError with the given status and, when
// field is not empty, the given field.
func fetchErr(t *testing.T, err error, code int, field string) *PackageFetchError {
	t.Helper()
	if err == nil {
		t.Fatalf("应当被拒绝，却成功了")
	}
	var fe *PackageFetchError
	if !errors.As(err, &fe) {
		t.Fatalf("错误类型是 %T（%v），应为 *PackageFetchError", err, err)
	}
	if fe.Code != code {
		t.Fatalf("错误码是 %d（%v），应为 %d", fe.Code, err, code)
	}
	if field != "" && fe.Field != field {
		t.Fatalf("错误字段是 %q（%v），应为 %q", fe.Field, err, field)
	}
	return fe
}

// listTempFiles lists hidden working files left in a package directory.
func listTempFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读不了目录 %s: %v", dir, err)
	}
	var out []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			out = append(out, entry.Name())
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// The happy path
// ---------------------------------------------------------------------------

// TestFetchPackageStagesVerifiedPackageOverHTTPS is the whole path: a package
// over a real TLS server, its digest checked while streaming, the four files
// staged where an operator would have put them by hand, the package readable
// as remote, and one audit row plus one business event recorded.
func TestFetchPackageStagesVerifiedPackageOverHTTPS(t *testing.T) {
	ctx := context.Background()
	f := newRunnerFixture(t)
	body := []byte("codex 1.2.0 remote payload — do not trust without a digest\n")
	digest := packageDigest(body)
	srv, hits := countingServer(t, body)
	url := srv.URL + "/codex-1.2.0-linux-arm64?token=should-not-reach-audit"
	svc := fetchService(t, f, srv.Client())

	// The digest is compared lower-cased: an upper-case hex digest is accepted.
	res, err := svc.FetchPackage(ctx, fxActorID, PackageFetchRequest{
		Name: PackageCodex, Arch: "arm64", Version: "1.2.0", URL: url, SHA256: strings.ToUpper(digest),
	})
	if err != nil {
		t.Fatalf("FetchPackage: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("服务器被请求了 %d 次，应为 1 次", hits.Load())
	}
	if res.Reused {
		t.Fatal("第一次下载不应标记 Reused")
	}
	pkg := res.Package
	if !pkg.Available || pkg.Source != PackageSourceRemote || pkg.SHA256 != digest || pkg.Version != "1.2.0" {
		t.Fatalf("包结果不对: %+v", pkg)
	}
	if pkg.SourceURL != url || pkg.FetchedAt <= 0 || res.FetchedAt != pkg.FetchedAt || res.SourceURL != url {
		t.Fatalf("来源信息不对: pkg=%+v res=%+v", pkg, res)
	}
	if pkg.Size != int64(len(body)) {
		t.Fatalf("大小是 %d，应为 %d", pkg.Size, len(body))
	}

	// The bytes on disk are what was served and verify against the digest.
	payload, err := VerifyPackage(pkg)
	if err != nil {
		t.Fatalf("VerifyPackage: %v", err)
	}
	if !bytes.Equal(payload, body) {
		t.Fatal("落盘的字节与服务器返回的不一致")
	}
	pkgDir := filepath.Join(f.conn.dir, "packages", "linux-arm64")
	for _, name := range []string{PackageCodex, PackageCodex + ".version", PackageCodex + ".sha256", PackageCodex + ".source.json"} {
		info, statErr := os.Stat(filepath.Join(pkgDir, name))
		if statErr != nil {
			t.Fatalf("缺少 %s: %v", name, statErr)
		}
		if perm := info.Mode().Perm(); perm != 0o644 {
			t.Fatalf("%s 的权限是 %o，应为 644", name, perm)
		}
	}
	version, err := os.ReadFile(filepath.Join(pkgDir, PackageCodex+".version"))
	if err != nil || strings.TrimSpace(string(version)) != "1.2.0" {
		t.Fatalf(".version 是 %q（err=%v）", version, err)
	}
	sha, err := os.ReadFile(filepath.Join(pkgDir, PackageCodex+".sha256"))
	if err != nil || !strings.Contains(string(sha), digest) {
		t.Fatalf(".sha256 是 %q（err=%v）", sha, err)
	}
	if temps := listTempFiles(t, pkgDir); len(temps) != 0 {
		t.Fatalf("目录里留下了临时文件: %v", temps)
	}

	// The listing shows the fetched package as remote; the hand-staged ones
	// stay manual and keep every field they had.
	listed := Packages(f.conn.dir)
	var found *Package
	for i := range listed {
		if listed[i].Name == PackageCodex && listed[i].Arch == "arm64" {
			found = &listed[i]
		}
		if listed[i].Arch == "amd64" && listed[i].Source != PackageSourceManual {
			t.Fatalf("手工预置的 %s/%s 来源是 %q，应为 manual", listed[i].Name, listed[i].Arch, listed[i].Source)
		}
	}
	if found == nil || found.Source != PackageSourceRemote || found.SourceURL != url || found.FetchedAt != pkg.FetchedAt {
		t.Fatalf("Packages() 里的远程包不对: %+v", found)
	}

	// One audit row: the actor, the package object, ok, and the source host
	// only — never the path or query of the URL.
	audits, err := f.store.AuditEvents(ctx, f.store.Read(), AuditPackageFetch, 10)
	if err != nil {
		t.Fatalf("AuditEvents: %v", err)
	}
	if len(audits) != 1 {
		t.Fatalf("审计记录有 %d 条，应为 1 条", len(audits))
	}
	rec := audits[0]
	if rec.Result != auditOK || rec.ActorID == nil || *rec.ActorID != fxActorID {
		t.Fatalf("审计记录不对: %+v", rec)
	}
	if rec.ObjectID == nil || *rec.ObjectID != "linux-arm64/codex" {
		t.Fatalf("审计对象是 %v，应为 linux-arm64/codex", rec.ObjectID)
	}
	host := sourceHost(url)
	if !strings.Contains(rec.Summary, host) {
		t.Fatalf("审计摘要 %q 里应写明来源主机 %q", rec.Summary, host)
	}
	if strings.Contains(rec.Summary, "should-not-reach-audit") || strings.Contains(rec.Summary, "/codex-1.2.0") {
		t.Fatalf("审计摘要 %q 不应包含下载地址的路径或查询串", rec.Summary)
	}

	// One business event with the package facts and the host only.
	events, err := f.store.EventsAfter(ctx, f.store.Read(), 0, 50)
	if err != nil {
		t.Fatalf("EventsAfter: %v", err)
	}
	var fetched *sqlite.BusinessEvent
	for i := range events {
		if events[i].Kind == EventPackageFetched {
			fetched = &events[i]
		}
	}
	if fetched == nil {
		t.Fatal("没有记录 provision.package.fetched 事件")
	}
	if fetched.ObjectID == nil || *fetched.ObjectID != "linux-arm64/codex" {
		t.Fatalf("事件对象是 %v", fetched.ObjectID)
	}
	var eventPayload map[string]any
	if err := json.Unmarshal([]byte(fetched.Payload), &eventPayload); err != nil {
		t.Fatalf("事件负载不是 JSON: %v", err)
	}
	if eventPayload["package"] != PackageCodex || eventPayload["arch"] != "arm64" || eventPayload["version"] != "1.2.0" ||
		eventPayload["sha256"] != digest || eventPayload["source_host"] != host {
		t.Fatalf("事件负载不对: %v", eventPayload)
	}
	if _, leaked := eventPayload["source_url"]; leaked {
		t.Fatalf("事件负载不应带完整下载地址: %v", eventPayload)
	}
}

// ---------------------------------------------------------------------------
// Idempotent reuse
// ---------------------------------------------------------------------------

// TestFetchPackageReusesMatchingPackageWithoutDownloading: the same request
// twice downloads once. A hand-staged package whose version and digest match
// is reused as manual without any download either.
func TestFetchPackageReusesMatchingPackageWithoutDownloading(t *testing.T) {
	ctx := context.Background()
	f := newRunnerFixture(t)
	body := []byte("codex 1.3.0 payload\n")
	digest := packageDigest(body)
	srv, hits := countingServer(t, body)
	url := srv.URL + "/codex"
	svc := fetchService(t, f, srv.Client())

	req := PackageFetchRequest{Name: PackageCodex, Arch: "arm64", Version: "1.3.0", URL: url, SHA256: digest}
	first, err := svc.FetchPackage(ctx, fxActorID, req)
	if err != nil {
		t.Fatalf("第一次 FetchPackage: %v", err)
	}
	if first.Reused {
		t.Fatal("第一次不应标记 Reused")
	}
	second, err := svc.FetchPackage(ctx, fxActorID, req)
	if err != nil {
		t.Fatalf("第二次 FetchPackage: %v", err)
	}
	if !second.Reused {
		t.Fatal("第二次应标记 Reused")
	}
	if hits.Load() != 1 {
		t.Fatalf("服务器被请求了 %d 次，应为 1 次（命中缓存不重复下载）", hits.Load())
	}
	if second.FetchedAt != first.FetchedAt || second.SourceURL != url || second.Package.SHA256 != digest {
		t.Fatalf("复用结果与第一次不一致: first=%+v second=%+v", first, second)
	}
	// A reuse is not a download: no second audit row, no second event.
	audits, err := f.store.AuditEvents(ctx, f.store.Read(), AuditPackageFetch, 10)
	if err != nil {
		t.Fatalf("AuditEvents: %v", err)
	}
	if len(audits) != 1 {
		t.Fatalf("审计记录有 %d 条，应为 1 条（复用不重复记）", len(audits))
	}

	// The fixture staged codex/amd64 by hand: version 1.0.0 with its digest.
	manualDigest := f.digests["amd64/"+PackageCodex]
	manual, err := svc.FetchPackage(ctx, fxActorID, PackageFetchRequest{
		Name: PackageCodex, Arch: "amd64", Version: "1.0.0", URL: url, SHA256: manualDigest,
	})
	if err != nil {
		t.Fatalf("复用手工预置包: %v", err)
	}
	if !manual.Reused || manual.Package.Source != PackageSourceManual {
		t.Fatalf("手工预置包应被复用为 manual: %+v", manual)
	}
	if hits.Load() != 1 {
		t.Fatalf("复用手工预置包不应下载，服务器被请求了 %d 次", hits.Load())
	}
	if manual.SourceURL != "" || manual.FetchedAt != 0 {
		t.Fatalf("手工预置包没有来源记录，结果却是 %+v", manual)
	}
	if _, err := os.Stat(filepath.Join(f.conn.dir, "packages", "linux-amd64", PackageCodex+".source.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("复用不应给手工预置包写 .source.json: %v", err)
	}
}

// TestFetchPackageConcurrentRequestsDownloadOnce: two fetches of the same
// (arch, name) slot are serialised, so the server is asked once and one of
// the two callers reuses what the other downloaded.
func TestFetchPackageConcurrentRequestsDownloadOnce(t *testing.T) {
	ctx := context.Background()
	f := newRunnerFixture(t)
	body := []byte("codex concurrent payload\n")
	digest := packageDigest(body)
	var hits atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(40 * time.Millisecond)
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	svc := fetchService(t, f, srv.Client())
	req := PackageFetchRequest{Name: PackageCodex, Arch: "arm64", Version: "2.0.0", URL: srv.URL + "/codex", SHA256: digest}

	type outcome struct {
		res PackageFetchResult
		err error
	}
	out := make(chan outcome, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := svc.FetchPackage(ctx, fxActorID, req)
			out <- outcome{res: res, err: err}
		}()
	}
	wg.Wait()
	close(out)
	reused := 0
	for item := range out {
		if item.err != nil {
			t.Fatalf("并发 FetchPackage: %v", item.err)
		}
		if item.res.Reused {
			reused++
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("并发请求下载了 %d 次，应为 1 次", hits.Load())
	}
	if reused != 1 {
		t.Fatalf("两个并发请求里有 %d 个 Reused，应为 1 个", reused)
	}
}

// ---------------------------------------------------------------------------
// Validation
// ---------------------------------------------------------------------------

// TestFetchPackageRefusesInvalidRequests: every field is checked before
// anything is dialled, and each refusal names its field with a 422.
func TestFetchPackageRefusesInvalidRequests(t *testing.T) {
	ctx := context.Background()
	f := newRunnerFixture(t)
	body := []byte("x")
	digest := packageDigest(body)
	srv, hits := countingServer(t, body)
	svc := fetchService(t, f, srv.Client())
	goodURL := srv.URL + "/pkg"
	good := func() PackageFetchRequest {
		return PackageFetchRequest{Name: PackageCodex, Arch: "arm64", Version: "1.0.0", URL: goodURL, SHA256: digest}
	}

	cases := []struct {
		name   string
		mutate func(*PackageFetchRequest)
		field  string
	}{
		{"未知包名", func(r *PackageFetchRequest) { r.Name = "docker" }, "name"},
		{"空包名", func(r *PackageFetchRequest) { r.Name = " " }, "name"},
		{"未知架构", func(r *PackageFetchRequest) { r.Arch = "riscv64" }, "arch"},
		{"空架构", func(r *PackageFetchRequest) { r.Arch = "" }, "arch"},
		{"版本为空", func(r *PackageFetchRequest) { r.Version = "" }, "version"},
		{"版本为 latest", func(r *PackageFetchRequest) { r.Version = "latest" }, "version"},
		{"版本为 LATEST", func(r *PackageFetchRequest) { r.Version = "LATEST" }, "version"},
		{"版本带路径分隔", func(r *PackageFetchRequest) { r.Version = "1.0.0/../x" }, "version"},
		{"hc 版本不是固定版", func(r *PackageFetchRequest) { r.Name = PackageHC; r.Version = "0.1.24" }, "version"},
		{"明文 HTTP", func(r *PackageFetchRequest) { r.URL = "http://example.test/pkg" }, "url"},
		{"URL 内嵌账号密码", func(r *PackageFetchRequest) { r.URL = "https://user:secret@example.test/pkg" }, "url"},
		{"URL 只有用户名", func(r *PackageFetchRequest) { r.URL = "https://token@example.test/pkg" }, "url"},
		{"URL 没有主机名", func(r *PackageFetchRequest) { r.URL = "https:///pkg" }, "url"},
		{"URL 为空", func(r *PackageFetchRequest) { r.URL = "  " }, "url"},
		{"URL 带控制字符", func(r *PackageFetchRequest) { r.URL = "https://example.test/pkg\nX" }, "url"},
		{"URL 带空白", func(r *PackageFetchRequest) { r.URL = "https://example.test/pkg x" }, "url"},
		{"URL 不是 URL", func(r *PackageFetchRequest) { r.URL = "://bad" }, "url"},
		{"摘要太短", func(r *PackageFetchRequest) { r.SHA256 = "abc123" }, "sha256"},
		{"摘要非十六进制", func(r *PackageFetchRequest) { r.SHA256 = strings.Repeat("z", 64) }, "sha256"},
		{"摘要为空", func(r *PackageFetchRequest) { r.SHA256 = "" }, "sha256"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := good()
			tc.mutate(&req)
			_, err := svc.FetchPackage(ctx, fxActorID, req)
			fetchErr(t, err, http.StatusUnprocessableEntity, tc.field)
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("参数错误的请求仍触达服务器 %d 次", hits.Load())
	}
	// None of those refusals wrote anything.
	if _, err := os.Stat(filepath.Join(f.conn.dir, "packages", "linux-arm64")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("被拒绝的请求不该创建目录: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.conn.dir, "packages", "linux-amd64", PackageCodex)); err != nil {
		t.Fatalf("原有预置包不见了: %v", err)
	}

	// A disabled service refuses with ErrUnavailable, before any validation.
	disabled := New(Options{Store: f.store})
	if _, err := disabled.FetchPackage(ctx, fxActorID, good()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("disabled err = %v, want ErrUnavailable", err)
	}
}

// ---------------------------------------------------------------------------
// Failure never touches the staged package
// ---------------------------------------------------------------------------

// TestFetchPackageFailureLeavesExistingPackageIntact: a digest mismatch, a
// non-200 answer, an empty body and an oversize body all abort, remove the
// temporary file, and leave the package already on disk exactly as it was.
func TestFetchPackageFailureLeavesExistingPackageIntact(t *testing.T) {
	ctx := context.Background()
	f := newRunnerFixture(t)
	pkgDir := filepath.Join(f.conn.dir, "packages", "linux-amd64")
	original, err := os.ReadFile(filepath.Join(pkgDir, PackageCodex))
	if err != nil {
		t.Fatalf("读原有包: %v", err)
	}
	originalVersion, _ := os.ReadFile(filepath.Join(pkgDir, PackageCodex+".version"))
	originalSHA, _ := os.ReadFile(filepath.Join(pkgDir, PackageCodex+".sha256"))

	assertUntouched := func(t *testing.T) {
		t.Helper()
		now, err := os.ReadFile(filepath.Join(pkgDir, PackageCodex))
		if err != nil || !bytes.Equal(now, original) {
			t.Fatalf("原有预置包被改动了（err=%v）", err)
		}
		if got, _ := os.ReadFile(filepath.Join(pkgDir, PackageCodex+".version")); !bytes.Equal(got, originalVersion) {
			t.Fatalf(".version 被改成了 %q", got)
		}
		if got, _ := os.ReadFile(filepath.Join(pkgDir, PackageCodex+".sha256")); !bytes.Equal(got, originalSHA) {
			t.Fatalf(".sha256 被改成了 %q", got)
		}
		if _, err := os.Stat(filepath.Join(pkgDir, PackageCodex+".source.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("失败后不该出现 .source.json: %v", err)
		}
		if temps := listTempFiles(t, pkgDir); len(temps) != 0 {
			t.Fatalf("失败后留下了临时文件: %v", temps)
		}
		pkg := readPackage(f.conn.dir, PackageCodex, "amd64")
		if !pkg.Available || pkg.Version != "1.0.0" || pkg.Source != PackageSourceManual {
			t.Fatalf("原有包不再可用: %+v", pkg)
		}
	}

	t.Run("摘要不一致", func(t *testing.T) {
		body := []byte("what the server actually sent\n")
		srv, hits := countingServer(t, body)
		svc := fetchService(t, f, srv.Client())
		expected := packageDigest([]byte("what the request expected\n"))
		_, err := svc.FetchPackage(ctx, fxActorID, PackageFetchRequest{
			Name: PackageCodex, Arch: "amd64", Version: "9.9.9", URL: srv.URL + "/codex",
			SHA256: expected,
		})
		fe := fetchErr(t, err, http.StatusBadGateway, "")
		// 对外错误只写期望摘要，不把远端响应体算出的实际哈希回显给调用方。
		if !strings.Contains(fe.Error(), expected) {
			t.Fatalf("错误文案应写明期望摘要 %s: %v", expected, fe)
		}
		if actual := packageDigest(body); strings.Contains(fe.Error(), actual) {
			t.Fatalf("错误文案不应回显实际摘要 %s: %v", actual, fe)
		}
		if hits.Load() != 1 {
			t.Fatalf("服务器被请求了 %d 次", hits.Load())
		}
		assertUntouched(t)
	})

	t.Run("非 200 状态", func(t *testing.T) {
		for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError, http.StatusForbidden} {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte("not found"))
			}))
			svc := fetchService(t, f, srv.Client())
			_, err := svc.FetchPackage(ctx, fxActorID, PackageFetchRequest{
				Name: PackageCodex, Arch: "amd64", Version: "9.9.9", URL: srv.URL + "/codex", SHA256: packageDigest([]byte("x")),
			})
			fetchErr(t, err, http.StatusBadGateway, "")
			srv.Close()
			assertUntouched(t)
		}
	})

	t.Run("空文件", func(t *testing.T) {
		srv, _ := countingServer(t, nil)
		svc := fetchService(t, f, srv.Client())
		_, err := svc.FetchPackage(ctx, fxActorID, PackageFetchRequest{
			Name: PackageCodex, Arch: "amd64", Version: "9.9.9", URL: srv.URL + "/codex", SHA256: packageDigest(nil),
		})
		fetchErr(t, err, http.StatusBadGateway, "")
		assertUntouched(t)
	})

	t.Run("超过大小上限", func(t *testing.T) {
		body := bytes.Repeat([]byte("a"), 2048)
		srv, _ := countingServer(t, body)
		svc := fetchService(t, f, srv.Client())
		svc.packageMaxBytes = 512
		_, err := svc.FetchPackage(ctx, fxActorID, PackageFetchRequest{
			Name: PackageCodex, Arch: "amd64", Version: "9.9.9", URL: srv.URL + "/codex", SHA256: packageDigest(body),
		})
		fetchErr(t, err, http.StatusBadGateway, "")
		assertUntouched(t)
	})

	t.Run("流式超过大小上限", func(t *testing.T) {
		// No Content-Length (chunked): the ceiling has to be enforced while
		// reading, not only from the header.
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			flusher, _ := w.(http.Flusher)
			for i := 0; i < 8; i++ {
				_, _ = w.Write(bytes.Repeat([]byte("b"), 128))
				if flusher != nil {
					flusher.Flush()
				}
			}
		}))
		defer srv.Close()
		svc := fetchService(t, f, srv.Client())
		svc.packageMaxBytes = 512
		_, err := svc.FetchPackage(ctx, fxActorID, PackageFetchRequest{
			Name: PackageCodex, Arch: "amd64", Version: "9.9.9", URL: srv.URL + "/codex",
			SHA256: packageDigest(bytes.Repeat([]byte("b"), 1024)),
		})
		fetchErr(t, err, http.StatusBadGateway, "")
		assertUntouched(t)
	})

	// Nothing above reached the store: no audit row, no event.
	if audits, err := f.store.AuditEvents(ctx, f.store.Read(), AuditPackageFetch, 10); err != nil || len(audits) != 0 {
		t.Fatalf("失败的下载不应写审计: %v %v", audits, err)
	}
	if events, err := f.store.EventsAfter(ctx, f.store.Read(), 0, 50); err != nil || len(events) != 0 {
		t.Fatalf("失败的下载不应写事件: %v %v", events, err)
	}
}

// ---------------------------------------------------------------------------
// Redirect guard
// ---------------------------------------------------------------------------

// TestFetchPackageRedirectGuard: an https redirect is followed, a redirect
// that downgrades to http or carries userinfo is refused, and the chain stops
// after five hops.
func TestFetchPackageRedirectGuard(t *testing.T) {
	ctx := context.Background()
	body := []byte("redirected codex payload\n")
	digest := packageDigest(body)

	t.Run("https 重定向放行", func(t *testing.T) {
		f := newRunnerFixture(t)
		var hits atomic.Int64
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			if r.URL.Path == "/start" {
				http.Redirect(w, r, "/final", http.StatusFound)
				return
			}
			_, _ = w.Write(body)
		}))
		defer srv.Close()
		svc := fetchService(t, f, srv.Client())
		res, err := svc.FetchPackage(ctx, fxActorID, PackageFetchRequest{
			Name: PackageCodex, Arch: "arm64", Version: "3.0.0", URL: srv.URL + "/start", SHA256: digest,
		})
		if err != nil {
			t.Fatalf("https 重定向应当放行: %v", err)
		}
		if res.Package.SourceURL != srv.URL+"/start" {
			t.Fatalf("来源应记请求时的地址，得到 %q", res.Package.SourceURL)
		}
		if hits.Load() != 2 {
			t.Fatalf("服务器被请求了 %d 次，应为 2 次", hits.Load())
		}
	})

	// The refused redirects share one fixture and never stage anything.
	f := newRunnerFixture(t)

	t.Run("拒绝降级到 http", func(t *testing.T) {
		// The downgrade target is a real plaintext server that would serve the
		// right bytes: without the guard the fetch would succeed.
		plain, _ := countingServerPlain(t, body)
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, plain.URL+"/downgraded", http.StatusFound)
		}))
		defer srv.Close()
		svc := fetchService(t, f, srv.Client())
		_, err := svc.FetchPackage(ctx, fxActorID, PackageFetchRequest{
			Name: PackageCodex, Arch: "arm64", Version: "3.0.0", URL: srv.URL + "/start", SHA256: digest,
		})
		fe := fetchErr(t, err, http.StatusBadGateway, "")
		if !strings.Contains(fe.Error(), "https") {
			t.Fatalf("错误应说明重定向目标必须是 https: %v", err)
		}
	})

	t.Run("拒绝带账号密码的重定向", func(t *testing.T) {
		var srv *httptest.Server
		srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/start" {
				http.Redirect(w, r, strings.Replace(srv.URL, "https://", "https://user:pass@", 1)+"/final", http.StatusFound)
				return
			}
			_, _ = w.Write(body)
		}))
		defer srv.Close()
		svc := fetchService(t, f, srv.Client())
		_, err := svc.FetchPackage(ctx, fxActorID, PackageFetchRequest{
			Name: PackageCodex, Arch: "arm64", Version: "3.0.0", URL: srv.URL + "/start", SHA256: digest,
		})
		fe := fetchErr(t, err, http.StatusBadGateway, "")
		if !strings.Contains(fe.Error(), "账号") {
			t.Fatalf("错误应说明重定向目标不得内嵌账号或密码: %v", err)
		}
	})

	t.Run("重定向最多五次", func(t *testing.T) {
		var hits atomic.Int64
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			http.Redirect(w, r, "/loop", http.StatusFound)
		}))
		defer srv.Close()
		svc := fetchService(t, f, srv.Client())
		_, err := svc.FetchPackage(ctx, fxActorID, PackageFetchRequest{
			Name: PackageCodex, Arch: "arm64", Version: "3.0.0", URL: srv.URL + "/loop", SHA256: digest,
		})
		fe := fetchErr(t, err, http.StatusBadGateway, "")
		if !strings.Contains(fe.Error(), "重定向超过 5 次") {
			t.Fatalf("错误应说明重定向超过上限: %v", err)
		}
		if got := hits.Load(); got > 6 {
			t.Fatalf("重定向循环被请求了 %d 次，应在 5 次后停下", got)
		}
	})

	// None of the refused redirects staged anything for arm64.
	if _, err := os.Stat(filepath.Join(f.conn.dir, "packages", "linux-arm64", PackageCodex)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("被拒绝的重定向不该落盘: %v", err)
	}
	if temps := listTempFiles(t, filepath.Join(f.conn.dir, "packages", "linux-arm64")); len(temps) != 0 {
		t.Fatalf("被拒绝的重定向留下了临时文件: %v", temps)
	}
}

// ---------------------------------------------------------------------------
// Symlink escape
// ---------------------------------------------------------------------------

// TestFetchPackageRefusesSymlinkedPackageDirectory: a symlink at any of the
// three directory levels is refused, and nothing is written through it.
func TestFetchPackageRefusesSymlinkedPackageDirectory(t *testing.T) {
	ctx := context.Background()
	body := []byte("codex payload\n")
	digest := packageDigest(body)
	srv, hits := countingServer(t, body)

	t.Run("linux-arch 目录是符号链接", func(t *testing.T) {
		f := newRunnerFixture(t)
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(f.conn.dir, "packages", "linux-arm64")); err != nil {
			t.Fatalf("建符号链接: %v", err)
		}
		svc := fetchService(t, f, srv.Client())
		_, err := svc.FetchPackage(ctx, fxActorID, PackageFetchRequest{
			Name: PackageCodex, Arch: "arm64", Version: "1.0.0", URL: srv.URL + "/codex", SHA256: digest,
		})
		fetchErr(t, err, http.StatusInternalServerError, "")
		entries, _ := os.ReadDir(outside)
		if len(entries) != 0 {
			t.Fatalf("写入穿过了符号链接，目标目录里有 %d 项", len(entries))
		}
		if hits.Load() != 0 {
			t.Fatalf("目录不安全时不应发起下载，服务器被请求了 %d 次", hits.Load())
		}
	})

	t.Run("packages 目录是符号链接", func(t *testing.T) {
		f := newRunnerFixture(t)
		outside := t.TempDir()
		if err := os.RemoveAll(filepath.Join(f.conn.dir, "packages")); err != nil {
			t.Fatalf("移除 packages: %v", err)
		}
		if err := os.Symlink(outside, filepath.Join(f.conn.dir, "packages")); err != nil {
			t.Fatalf("建符号链接: %v", err)
		}
		svc := fetchService(t, f, srv.Client())
		_, err := svc.FetchPackage(ctx, fxActorID, PackageFetchRequest{
			Name: PackageCodex, Arch: "amd64", Version: "1.0.0", URL: srv.URL + "/codex", SHA256: digest,
		})
		fetchErr(t, err, http.StatusInternalServerError, "")
		entries, _ := os.ReadDir(outside)
		if len(entries) != 0 {
			t.Fatalf("写入穿过了符号链接，目标目录里有 %d 项", len(entries))
		}
	})

	t.Run("托管目录本身是符号链接", func(t *testing.T) {
		f := newRunnerFixture(t)
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(outside, "managed")); err != nil {
			t.Fatalf("建符号链接: %v", err)
		}
		f.conn.dir = filepath.Join(outside, "managed")
		svc := fetchService(t, f, srv.Client())
		_, err := svc.FetchPackage(ctx, fxActorID, PackageFetchRequest{
			Name: PackageCodex, Arch: "amd64", Version: "1.0.0", URL: srv.URL + "/codex", SHA256: digest,
		})
		fetchErr(t, err, http.StatusInternalServerError, "")
	})
}

// ---------------------------------------------------------------------------
// Source sidecar and backward compatibility
// ---------------------------------------------------------------------------

// TestReadPackageSourceMetadata: a package with no .source.json reads as
// manual; one with a sidecar reads as remote with its URL and time; a
// malformed sidecar still marks it remote but never makes it unusable; and an
// unusable package carries no source.
func TestReadPackageSourceMetadata(t *testing.T) {
	dir := t.TempDir()
	pkgDir := filepath.Join(dir, "packages", "linux-amd64")
	if err := os.MkdirAll(pkgDir, 0o700); err != nil {
		t.Fatalf("建目录: %v", err)
	}
	body := []byte("codex payload\n")
	digest := packageDigest(body)
	writePkg := func(name, version string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(pkgDir, name), body, 0o644); err != nil {
			t.Fatalf("写包: %v", err)
		}
		if err := os.WriteFile(filepath.Join(pkgDir, name+".version"), []byte(version+"\n"), 0o644); err != nil {
			t.Fatalf("写版本: %v", err)
		}
		if err := os.WriteFile(filepath.Join(pkgDir, name+".sha256"), []byte(digest+"  "+name+"\n"), 0o644); err != nil {
			t.Fatalf("写摘要: %v", err)
		}
	}

	writePkg(PackageCodex, "1.0.0")
	manual := readPackage(dir, PackageCodex, "amd64")
	if !manual.Available || manual.Source != PackageSourceManual || manual.SourceURL != "" || manual.FetchedAt != 0 {
		t.Fatalf("手工预置包不对: %+v", manual)
	}
	// The new fields are omitempty: a manual package's JSON has source only,
	// and every field that existed before is unchanged.
	raw, err := json.Marshal(manual)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if fields["source"] != PackageSourceManual {
		t.Fatalf("source = %v，应为 manual", fields["source"])
	}
	for _, absent := range []string{"source_url", "fetched_at"} {
		if _, ok := fields[absent]; ok {
			t.Fatalf("手工预置包的 JSON 不应有 %s: %s", absent, raw)
		}
	}
	for _, present := range []string{"name", "os", "arch", "version", "sha256", "path", "size", "available", "detail"} {
		if _, ok := fields[present]; !ok {
			t.Fatalf("既有字段 %s 不见了: %s", present, raw)
		}
	}

	writePkg(PackageGit, "1.0.0")
	source := packageSource{Source: PackageSourceRemote, SourceURL: "https://example.test/git-1.0.0", FetchedAt: 1_700_000_000_123}
	rawSource, _ := json.Marshal(source)
	if err := os.WriteFile(filepath.Join(pkgDir, PackageGit+".source.json"), rawSource, 0o644); err != nil {
		t.Fatalf("写 source.json: %v", err)
	}
	remote := readPackage(dir, PackageGit, "amd64")
	if !remote.Available || remote.Source != PackageSourceRemote ||
		remote.SourceURL != "https://example.test/git-1.0.0" || remote.FetchedAt != 1_700_000_000_123 {
		t.Fatalf("远程包不对: %+v", remote)
	}

	writePkg(PackageHC, HCPinnedVersion)
	if err := os.WriteFile(filepath.Join(pkgDir, PackageHC+".source.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatalf("写坏 source.json: %v", err)
	}
	broken := readPackage(dir, PackageHC, "amd64")
	if !broken.Available || broken.Source != PackageSourceRemote || broken.SourceURL != "" || broken.FetchedAt != 0 {
		t.Fatalf("坏 source.json 不应让包不可用，只丢来源细节: %+v", broken)
	}

	// A package that is not there has no source at all.
	missing := readPackage(dir, PackageCodex, "arm64")
	if missing.Available || missing.Source != "" {
		t.Fatalf("不存在的包不该有来源: %+v", missing)
	}
}

// TestFetchPackageReplacesStalePackageOnlyAfterDigestMatches: a package on
// disk whose digest does not match the request (or whose bytes no longer
// verify) is replaced by the verified download.
func TestFetchPackageReplacesStalePackageOnlyAfterDigestMatches(t *testing.T) {
	ctx := context.Background()
	f := newRunnerFixture(t)
	pkgDir := filepath.Join(f.conn.dir, "packages", "linux-amd64")
	// Corrupt the staged codex file so its bytes no longer match its .sha256.
	if err := os.WriteFile(filepath.Join(pkgDir, PackageCodex), []byte("corrupted\n"), 0o644); err != nil {
		t.Fatalf("破坏原有包: %v", err)
	}
	body := []byte("fresh codex 1.0.0 payload\n")
	digest := packageDigest(body)
	srv, _ := countingServer(t, body)
	svc := fetchService(t, f, srv.Client())

	res, err := svc.FetchPackage(ctx, fxActorID, PackageFetchRequest{
		Name: PackageCodex, Arch: "amd64", Version: "1.0.0", URL: srv.URL + "/codex", SHA256: digest,
	})
	if err != nil {
		t.Fatalf("FetchPackage: %v", err)
	}
	if res.Reused || res.Package.Source != PackageSourceRemote || res.Package.SHA256 != digest {
		t.Fatalf("损坏的旧包应被新下载替换: %+v", res)
	}
	payload, err := VerifyPackage(res.Package)
	if err != nil || !bytes.Equal(payload, body) {
		t.Fatalf("替换后的包校验失败: %v", err)
	}
}
