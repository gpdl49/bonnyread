//go:build webui

// Package web serves the compiled SvelteKit client.
package web

import (
	"bytes"
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"
	"strings"
	"time"
)

//go:embed all:build
var assets embed.FS

func Handler(base string) (http.Handler, error) {
	build, err := fs.Sub(assets, "build")
	if err != nil {
		return nil, err
	}
	index, err := fs.ReadFile(build, "index.html")
	if err != nil {
		return nil, err
	}
	baseJSON, err := json.Marshal(strings.TrimSuffix(base, "/"))
	if err != nil {
		return nil, err
	}
	index = bytes.ReplaceAll(index, []byte("/__BONNYREAD_BASE_PATH__"), []byte(strings.TrimSuffix(base, "/")))
	configuration := []byte("<head><base href=\"" + strings.TrimSuffix(base, "/") + "/\"><script>window.__BR_BASE__=" + string(baseJSON) + "</script>")
	index = bytes.Replace(index, []byte("<head>"), configuration, 1)
	files := http.FileServerFS(build)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		rel := strings.TrimPrefix(r.URL.Path, "/")
		if rel != "" && rel != "index.html" {
			info, err := fs.Stat(build, rel)
			if err == nil && info.Mode().IsRegular() {
				if strings.HasPrefix(rel, "_app/immutable/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				files.ServeHTTP(w, r)
				return
			}
			if strings.HasPrefix(rel, "_app/") {
				http.NotFound(w, r)
				return
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(index))
	}), nil
}
