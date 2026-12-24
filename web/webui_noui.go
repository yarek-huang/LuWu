//go:build !webui

package web

import "net/http"

// Handler answers the page path in a build without embedded artifacts. There is
// nothing to serve and nothing is fabricated: the answer says so, with the
// command that produces the artifacts.
//
// This is what keeps the default `go test ./...` and the API-only build working
// with no Node toolchain installed — no embed pattern, no dist directory, no
// build step.
func Handler() http.Handler {
	const body = "前端产物未构建：本二进制未包含页面。\n" +
		"构建方式：npm --prefix web ci --ignore-scripts --no-audit --no-fund && " +
		"npm --prefix web run build && go build -tags webui ./cmd/luwu\n" +
		"接口不受影响：/api/v1 照常提供。\n"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "该资源只支持 GET", http.StatusMethodNotAllowed)
			return
		}
		if looksLikeAPI(r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusServiceUnavailable)
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write([]byte(body))
	})
}
