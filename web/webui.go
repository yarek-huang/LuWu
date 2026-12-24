//go:build webui

package web

import (
	"embed"
	"io/fs"
	"net/http"
)

// dist is the built React page. `all:` includes files whose names start with a
// dot or an underscore, so a build artifact is never quietly left out.
//
//go:embed all:dist
var dist embed.FS

// Handler serves the embedded build. Building this flavour needs the artifacts
// to exist:
//
//	npm --prefix web ci --ignore-scripts --no-audit --no-fund
//	npm --prefix web run build
//	go build -tags webui ./cmd/luwu
func Handler() http.Handler {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		// fs.Sub only fails on an invalid path, which is a constant here. A
		// build that reached this line is broken; refusing is better than
		// serving an empty tree silently.
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "前端产物无法读取", http.StatusInternalServerError)
		})
	}
	return HandlerFor(sub)
}
