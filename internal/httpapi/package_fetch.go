package httpapi

// 受管包的在线拉取（#96）：把 provision.Service.FetchPackage 暴露成浏览器契约。
//
// 写入口的规矩与其它受管端点一致：会话、Origin、CSRF，恢复只读先拒绝（403），
// 受管层未装配 503，写动作要带 Idempotency-Key，下载在写事务之外发生——下载
// 失败不会碰已预置的包，也不会留下任何幂等记录，修正参数后可以用另一个键重试。

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/yarek-huang/LuWu/internal/provision"
)

// CodePackageFetchFailed: 受管包下载或摘要校验失败（502，可重试）。
const CodePackageFetchFailed = "PACKAGE_FETCH_FAILED"

// managedPackageFetchRequest 与 provision.PackageFetchRequest 的字段一字不差：
// 五个字段全部必填，摘要尤其不能省——包永远不凭信任落盘。
type managedPackageFetchRequest struct {
	Name    string `json:"name"`
	Arch    string `json:"arch"`
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
}

// managedPackageFetchView 是 POST /managed-nodes/packages/fetch 的响应 data。
// Package 与 GET /managed-nodes 的 packages 元素是同一个 provision.Package。
type managedPackageFetchView struct {
	Package   provision.Package `json:"package"`
	SourceURL string            `json:"source_url"`
	FetchedAt int64             `json:"fetched_at"`
	Reused    bool              `json:"reused"`
}

// handleFetchManagedPackage 让中央服务按 HTTPS 地址下载一个受管软件包，核对
// SHA-256 后写进受管包目录缓存。
//
// 已缓存同一摘要的包直接复用（reused=true），不再下载；下载或校验失败按
// provision.PackageFetchError 的 Code 映射状态码（422 / 502 / 500），错误里
// 不回显任何凭据——请求本来就不接受内嵌账号的 URL。
func (s *Server) handleFetchManagedPackage(w http.ResponseWriter, r *http.Request) {
	r, sc, svc, ok := s.managedWriteGate(w, r)
	if !ok {
		return
	}
	var req managedPackageFetchRequest
	body, apiErr := s.decodeBody(w, r, &req)
	if apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	// 信封规则先于下载检查：一个不会被记录的请求不该先去拨号。
	if apiErr := preflightWrite(r); apiErr != nil {
		writeError(w, r, apiErr)
		return
	}
	key := idempotencyKey(r)

	// 下载与校验在写事务之外；同一 key 的重放不再下载，直接回放已存结果。
	var view managedPackageFetchView
	if !s.hasStoredResult(r.Context(), sc.actorID, "package.fetch", key) {
		fetched, err := svc.FetchPackage(r.Context(), sc.actorID, provision.PackageFetchRequest{
			Name: req.Name, Arch: req.Arch, Version: req.Version,
			URL: req.URL, SHA256: req.SHA256,
		})
		if err != nil {
			writeError(w, r, packageFetchError(err))
			return
		}
		view = managedPackageFetchView{
			Package: fetched.Package, SourceURL: fetched.SourceURL,
			FetchedAt: fetched.FetchedAt, Reused: fetched.Reused,
		}
	}

	s.runIdempotent(w, r, sc, idemRequest{operation: "package.fetch"}, body,
		func(ctx context.Context, tx *sql.Tx, in idemInput) (result, error) {
			if apiErr := s.requireWritable(ctx, tx); apiErr != nil {
				return result{}, apiErr
			}
			return result{status: http.StatusOK, data: view}, nil
		})
}

// packageFetchError 把拉取的错误映射成状态码：请求字段不合法是 422（带
// field），下载或摘要不符是 502（可重试），本地受管包目录不可用是 500。
func packageFetchError(err error) *apiError {
	if errors.Is(err, provision.ErrUnavailable) {
		return newError(http.StatusServiceUnavailable, CodeProvisionUnavailable,
			"本服务没有接入受管节点连接层：未配置托管目录，无法下载受管包")
	}
	var fetchErr *provision.PackageFetchError
	if errors.As(err, &fetchErr) {
		switch fetchErr.Code {
		case http.StatusUnprocessableEntity:
			apiErr := newError(http.StatusUnprocessableEntity, CodeInvalidBody, fetchErr.Error())
			if fetchErr.Field != "" {
				apiErr = apiErr.with("field", fetchErr.Field)
			}
			return apiErr
		case http.StatusBadGateway:
			return newError(http.StatusBadGateway, CodePackageFetchFailed, fetchErr.Error()).retryable(true)
		default:
			return newError(http.StatusInternalServerError, CodeInternal, fetchErr.Error())
		}
	}
	return storeError(err)
}
