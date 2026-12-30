package provision

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Fetching a managed package from a URL (issue #61).
//
// The package directory stays the single source of truth: a fetched package is
// staged exactly where an operator would have put it by hand — the file, its
// .version, its .sha256 and a .source.json recording where it came from. What
// makes a download acceptable is the same thing that makes a manual copy
// acceptable: its bytes hash to the digest the request pinned. Nothing is
// fetched without a digest, nothing is staged before the digest matches, and a
// failed download never touches the package already on disk.
//
// The URL must be https:// with no embedded credentials: an account or token
// written into a URL would end up in the audit trail and in the sidecar.

const (
	// packageFetchTimeout bounds one download, body included. It is applied to
	// the request context, so an injected client without a timeout is bounded
	// too.
	packageFetchTimeout = 10 * time.Minute
	// packageFetchMaxRedirects is the most redirects one download may follow.
	// Every hop is re-checked: https only, no userinfo.
	packageFetchMaxRedirects = 5
)

// PackageFetchRequest asks for one managed package to be downloaded and staged
// under <Dir>/packages/linux-<arch>/<name>. Every field is mandatory: the
// digest in particular — a package is never staged on trust.
type PackageFetchRequest struct {
	Name    string `json:"name"`    // hc | git | codex
	Arch    string `json:"arch"`    // amd64 | arm64
	Version string `json:"version"` // a concrete version; never "latest"
	URL     string `json:"url"`     // https:// only, no userinfo
	SHA256  string `json:"sha256"`  // 64 hex digits, compared lower-cased
}

// PackageFetchResult is the staged package after a fetch, or the one already
// on disk when the request matched it byte for byte (Reused=true).
type PackageFetchResult struct {
	Package   Package `json:"package"`
	SourceURL string  `json:"source_url"`
	FetchedAt int64   `json:"fetched_at"`
	Reused    bool    `json:"reused"`
}

// PackageFetchError classifies a refused fetch so the HTTP layer can answer
// with the right status: Code is the HTTP status (422 for a request field that
// is wrong, 502 for a download or digest that failed, 500 for the local
// package directory), and Field names the request field when the refusal is
// about one.
type PackageFetchError struct {
	Field string
	Code  int
	Err   error
}

func (e *PackageFetchError) Error() string { return e.Err.Error() }

func (e *PackageFetchError) Unwrap() error { return e.Err }

// fetchInvalid is a 422: the request itself is wrong, nothing was dialled.
func fetchInvalid(field, format string, args ...any) *PackageFetchError {
	return &PackageFetchError{Field: field, Code: http.StatusUnprocessableEntity, Err: fmt.Errorf(format, args...)}
}

// fetchUpstream is a 502: the URL was well-formed but what came back is not
// what was asked for.
func fetchUpstream(format string, args ...any) *PackageFetchError {
	return &PackageFetchError{Code: http.StatusBadGateway, Err: fmt.Errorf(format, args...)}
}

// fetchLocal is a 500: the package directory itself cannot be used.
func fetchLocal(format string, args ...any) *PackageFetchError {
	return &PackageFetchError{Code: http.StatusInternalServerError, Err: fmt.Errorf(format, args...)}
}

// packageObjectID is the audit/event object id of one staged package file.
func packageObjectID(name, arch string) string {
	return "linux-" + arch + "/" + name
}

// FetchPackage downloads one managed package over HTTPS, checks its SHA-256
// while streaming, and stages it atomically beside the other packages.
//
// The rules, in order:
//   - a disabled service refuses with ErrUnavailable;
//   - the request is validated in full before anything is dialled: name, arch,
//     a concrete version (never "latest"; hc stays pinned), an https URL with
//     a host and no userinfo, and a 64-digit SHA-256;
//   - a package already on disk whose version and digest match the request,
//     and whose bytes verify, is returned as Reused without a second download;
//   - the download streams into a temporary file in the package directory
//     while the digest is computed. A non-200 answer, a redirect off HTTPS, an
//     empty body, a size over MaxPackageBytes or a digest that differs aborts
//     the fetch and removes the temporary file — the package already on disk
//     is left exactly as it was;
//   - only after the digest matches is the file renamed into place, then
//     .version, .sha256 and .source.json are written (the package first, so a
//     failed rename never leaves new sidecars beside an old package); the
//     staged package is read back to confirm it is usable;
//   - the fetch is recorded in one short write transaction: an audit row
//     (AuditPackageFetch) and a business event (EventPackageFetched), neither
//     carrying a credential — the audit names the source host only.
func (s *Service) FetchPackage(ctx context.Context, actorID string, req PackageFetchRequest) (PackageFetchResult, error) {
	if !s.Enabled() {
		return PackageFetchResult{}, ErrUnavailable
	}

	name := strings.ToLower(strings.TrimSpace(req.Name))
	arch := strings.ToLower(strings.TrimSpace(req.Arch))
	version := strings.TrimSpace(req.Version)
	digest := strings.ToLower(strings.TrimSpace(req.SHA256))

	sourceURL, err := validatePackageFetch(name, arch, version, req.URL, digest)
	if err != nil {
		return PackageFetchResult{}, err
	}

	// One fetch per (arch, name) at a time: two concurrent downloads of the
	// same slot would otherwise interleave their temporary files and sidecars.
	unlock := s.lockPackage(arch, name)
	defer unlock()

	dir := s.ConnectorDir()
	pkgDir, exists, err := inspectPackageDir(dir, arch)
	if err != nil {
		return PackageFetchResult{}, err
	}
	if exists {
		if existing := readPackage(dir, name, arch); existing.Available &&
			existing.Version == version && existing.SHA256 == digest {
			if _, verifyErr := VerifyPackage(existing); verifyErr == nil {
				return PackageFetchResult{
					Package:   existing,
					SourceURL: existing.SourceURL,
					FetchedAt: existing.FetchedAt,
					Reused:    true,
				}, nil
			}
		}
	}

	pkgDir, err = ensurePackageDir(dir, arch)
	if err != nil {
		return PackageFetchResult{}, err
	}

	fetchedAt := s.nowMS()
	if err := s.downloadPackage(ctx, pkgDir, name, arch, version, digest, sourceURL, fetchedAt); err != nil {
		return PackageFetchResult{}, err
	}

	pkg := readPackage(dir, name, arch)
	if !pkg.Available {
		return PackageFetchResult{}, fetchLocal("受管包写入后仍不可用：%s", pkg.Detail)
	}
	result := PackageFetchResult{
		Package:   pkg,
		SourceURL: pkg.SourceURL,
		FetchedAt: pkg.FetchedAt,
		Reused:    false,
	}
	if err := s.recordPackageFetch(ctx, actorID, result); err != nil {
		return PackageFetchResult{}, fetchLocal("记录受管包下载审计失败：%v", err)
	}
	return result, nil
}

// validatePackageFetch checks every field of a fetch request and returns the
// cleaned URL. Nothing is dialled or written here.
func validatePackageFetch(name, arch, version, rawURL, digest string) (string, error) {
	if !containsString(SupportedPackageNames, name) {
		return "", fetchInvalid("name", "不支持的受管包 %q，只支持 %s", name, strings.Join(SupportedPackageNames, "、"))
	}
	if !containsString(SupportedArches, arch) {
		return "", fetchInvalid("arch", "不支持的架构 %q，只支持 %s", arch, strings.Join(SupportedArches, "、"))
	}
	if version == "" {
		return "", fetchInvalid("version", "版本号不能为空")
	}
	if strings.EqualFold(version, "latest") {
		return "", fetchInvalid("version", "版本号不能是 latest：受管包必须固定到具体版本")
	}
	if !validVersion(version) {
		return "", fetchInvalid("version", "版本号 %q 不是可用的版本号", version)
	}
	if name == PackageHC && version != HCPinnedVersion {
		return "", fetchInvalid("version", "hc 版本被固定为 %s，收到 %s", HCPinnedVersion, version)
	}
	sourceURL, err := validatePackageURL(rawURL)
	if err != nil {
		return "", err
	}
	if len(digest) != 64 {
		return "", fetchInvalid("sha256", "sha256 必须是 64 位十六进制摘要")
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return "", fetchInvalid("sha256", "sha256 不是合法的十六进制摘要")
	}
	return sourceURL, nil
}

// validatePackageURL accepts only an absolute https:// URL with a host and no
// embedded userinfo: an account or token written into the URL would travel
// into the audit trail, the sidecar and error messages.
func validatePackageURL(raw string) (string, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", fetchInvalid("url", "下载地址不能为空")
	}
	for _, r := range text {
		if r <= 0x20 || r == 0x7f {
			return "", fetchInvalid("url", "下载地址不得包含空白或控制字符")
		}
	}
	parsed, err := url.Parse(text)
	if err != nil {
		return "", fetchInvalid("url", "下载地址无法解析")
	}
	if parsed.Scheme != "https" {
		return "", fetchInvalid("url", "下载地址必须使用 https://，收到 %q", parsed.Scheme)
	}
	if parsed.Opaque != "" || parsed.Hostname() == "" {
		return "", fetchInvalid("url", "下载地址缺少主机名")
	}
	if parsed.User != nil {
		return "", fetchInvalid("url", "下载地址不得内嵌账号或密码")
	}
	return parsed.String(), nil
}

// inspectPackageDir looks at the three directory levels a package lives under
// — the managed directory, packages/ and packages/linux-<arch>/ — and refuses
// a symlink (or a non-directory) at any of them: a link there would let a
// download write outside the managed directory. exists is false when one of
// the levels is not there yet.
func inspectPackageDir(dir, arch string) (pkgDir string, exists bool, err error) {
	base := strings.TrimSpace(dir)
	if base == "" {
		return "", false, fetchLocal("未配置受管包目录，无法下载受管包")
	}
	levels := packageDirLevels(base, arch)
	for _, level := range levels {
		info, statErr := os.Lstat(level)
		if errors.Is(statErr, os.ErrNotExist) {
			return levels[len(levels)-1], false, nil
		}
		if statErr != nil {
			return "", false, fetchLocal("读不到受管包目录 %s", level)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", false, fetchLocal("受管包目录 %s 是符号链接，拒绝写入", level)
		}
		if !info.IsDir() {
			return "", false, fetchLocal("受管包目录 %s 不是目录", level)
		}
	}
	return levels[len(levels)-1], true, nil
}

// ensurePackageDir creates the package directory levels that are missing and
// re-checks every level with Lstat: a level created (or replaced) as a symlink
// is refused, never followed.
func ensurePackageDir(dir, arch string) (string, error) {
	pkgDir, exists, err := inspectPackageDir(dir, arch)
	if err != nil || exists {
		return pkgDir, err
	}
	base := strings.TrimSpace(dir)
	if _, statErr := os.Lstat(base); errors.Is(statErr, os.ErrNotExist) {
		if mkErr := os.MkdirAll(base, 0o755); mkErr != nil {
			return "", fetchLocal("创建受管目录失败：%v", mkErr)
		}
	}
	for _, level := range packageDirLevels(base, arch) {
		if mkErr := os.Mkdir(level, 0o755); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
			return "", fetchLocal("创建受管包目录 %s 失败", level)
		}
		info, statErr := os.Lstat(level)
		if statErr != nil {
			return "", fetchLocal("读不到受管包目录 %s", level)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fetchLocal("受管包目录 %s 不是目录", level)
		}
	}
	return filepath.Join(base, "packages", "linux-"+arch), nil
}

func packageDirLevels(base, arch string) []string {
	return []string{
		base,
		filepath.Join(base, "packages"),
		filepath.Join(base, "packages", "linux-"+arch),
	}
}

// lockPackage serialises fetches of one (arch, name) slot.
func (s *Service) lockPackage(arch, name string) func() {
	key := arch + "/" + name
	s.pkgMu.Lock()
	if s.pkgLocks == nil {
		s.pkgLocks = map[string]*sync.Mutex{}
	}
	slot, ok := s.pkgLocks[key]
	if !ok {
		slot = &sync.Mutex{}
		s.pkgLocks[key] = slot
	}
	s.pkgMu.Unlock()
	slot.Lock()
	return slot.Unlock
}

// packageClient is the HTTPS client of one download. The redirect guard is
// always applied — also over an injected client — so every hop must be https
// with no userinfo and no more than five redirects are followed.
func (s *Service) packageClient() *http.Client {
	base := s.packageHTTPClient
	if base == nil {
		base = &http.Client{Timeout: packageFetchTimeout}
	}
	client := *base
	client.CheckRedirect = guardPackageRedirect(base.CheckRedirect)
	return &client
}

func guardPackageRedirect(next func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) > packageFetchMaxRedirects {
			return fmt.Errorf("重定向超过 %d 次", packageFetchMaxRedirects)
		}
		if req.URL == nil || req.URL.Scheme != "https" {
			scheme := ""
			if req.URL != nil {
				scheme = req.URL.Scheme
			}
			return fmt.Errorf("重定向目标必须是 https://，拒绝跳转到 %q", scheme)
		}
		if req.URL.User != nil {
			return fmt.Errorf("重定向目标不得内嵌账号或密码")
		}
		if req.URL.Hostname() == "" {
			return fmt.Errorf("重定向目标缺少主机名")
		}
		if next != nil {
			return next(req, via)
		}
		return nil
	}
}

// downloadPackage streams one URL into the package directory. The bytes land
// in a temporary file in the same directory and are renamed over <name> only
// after the digest matches: every failure path removes the temporary file and
// leaves the package already staged untouched.
func (s *Service) downloadPackage(ctx context.Context, pkgDir, name, arch, version, digest, sourceURL string, fetchedAt int64) error {
	maxBytes := s.maxPackageBytes()
	reqCtx, cancel := context.WithTimeout(ctx, packageFetchTimeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, sourceURL, nil)
	if err != nil {
		return fetchInvalid("url", "下载地址无法构造请求")
	}
	httpReq.Header.Set("Accept", "application/octet-stream")

	resp, err := s.packageClient().Do(httpReq)
	if err != nil {
		return fetchUpstream("下载受管包失败：%s", fetchTransportError(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fetchUpstream("下载受管包失败：服务器返回 HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return fetchUpstream("下载的受管包超过大小上限（%d 字节）", maxBytes)
	}

	tmp, err := os.CreateTemp(pkgDir, "."+name+".fetch-*")
	if err != nil {
		return fetchLocal("无法在受管包目录创建临时文件：%v", err)
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	sum := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(tmp, sum), io.LimitReader(resp.Body, maxBytes+1))
	if copyErr != nil {
		return fetchUpstream("下载受管包中断：%s", fetchTransportError(copyErr))
	}
	if written == 0 {
		return fetchUpstream("下载的受管包是空文件")
	}
	if written > maxBytes {
		return fetchUpstream("下载的受管包超过大小上限（%d 字节）", maxBytes)
	}
	got := hex.EncodeToString(sum.Sum(nil))
	if got != digest {
		// 实际哈希只记服务端日志，不回显给调用方：远端响应体的哈希不是调用方
		// 需要的信息，也不该出现在对外错误文案里。
		s.log.Warn("managed_package_digest_mismatch",
			"name", name, "arch", arch, "expected", digest, "actual", got)
		return fetchUpstream("下载内容的 SHA-256 与请求的固定摘要不一致（期望 %s）", digest)
	}
	if err := tmp.Chmod(0o644); err != nil {
		return fetchLocal("设置受管包权限失败：%v", err)
	}
	if err := tmp.Close(); err != nil {
		return fetchLocal("写入受管包临时文件失败：%v", err)
	}

	// 先把包文件本身原子换到最终位置，再写 sidecar：如果 Rename 失败，目录里
	// 原有的旧版包及其 .version/.sha256/.source.json 仍完整有效，不会被先写的
	// 新 sidecar 破坏。
	if err := os.Rename(tmpPath, filepath.Join(pkgDir, name)); err != nil {
		return fetchLocal("把下载的受管包放到 %s 失败：%v", name, err)
	}
	committed = true
	if err := writeFileAtomic(pkgDir, name+".version", []byte(version+"\n"), 0o644); err != nil {
		return fetchLocal("写入 .version 失败：%v", err)
	}
	if err := writeFileAtomic(pkgDir, name+".sha256", []byte(digest+"  "+name+"\n"), 0o644); err != nil {
		return fetchLocal("写入 .sha256 失败：%v", err)
	}

	raw, err := json.Marshal(packageSource{
		Source:    PackageSourceRemote,
		SourceURL: sourceURL,
		FetchedAt: fetchedAt,
	})
	if err != nil {
		return fetchLocal("编码 .source.json 失败：%v", err)
	}
	if err := writeFileAtomic(pkgDir, name+".source.json", append(raw, '\n'), 0o644); err != nil {
		return fetchLocal("写入 .source.json 失败：%v", err)
	}
	return nil
}

// maxPackageBytes is the size ceiling of one downloaded package.
func (s *Service) maxPackageBytes() int64 {
	if s.packageMaxBytes > 0 {
		return s.packageMaxBytes
	}
	return MaxPackageBytes
}

// writeFileAtomic writes data to a temporary file in dir and renames it into
// place, so a reader never sees a half-written sidecar.
func writeFileAtomic(dir, name string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(dir, "."+name+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, filepath.Join(dir, name)); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// fetchTransportError strips the URL out of a transport error: the URL may
// carry a signed query string, and an error message is read by people and
// written to logs.
func fetchTransportError(err error) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		if urlErr.Err != nil {
			return urlErr.Err.Error()
		}
		return "请求失败"
	}
	return err.Error()
}

// sourceHost is scheme://host of a URL, the only part of a download address
// that ever reaches the audit trail or the event stream.
func sourceHost(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}

// recordPackageFetch writes the audit row and the business event of one
// completed download in a single short write transaction. Neither carries a
// credential: the source is named by its host only.
func (s *Service) recordPackageFetch(ctx context.Context, actorID string, result PackageFetchResult) error {
	objectID := packageObjectID(result.Package.Name, result.Package.Arch)
	host := sourceHost(result.SourceURL)
	summary := fmt.Sprintf("下载受管包 %s/%s %s（sha256 %s，来源 %s）",
		result.Package.Name, result.Package.Arch, result.Package.Version, result.Package.SHA256, host)
	return s.store.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := s.audit(ctx, tx, auditRecord{
			objectID: objectID,
			actorID:  actorID,
			action:   AuditPackageFetch,
			result:   auditOK,
			summary:  summary,
		}); err != nil {
			return err
		}
		_, err := s.store.AppendBusinessEvent(ctx, tx, EventPackageFetched, objectID, map[string]any{
			"package":     result.Package.Name,
			"arch":        result.Package.Arch,
			"version":     result.Package.Version,
			"sha256":      result.Package.SHA256,
			"source_host": host,
			"fetched_at":  result.FetchedAt,
		}, result.FetchedAt)
		return err
	})
}
