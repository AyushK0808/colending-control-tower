package httpapi

import (
	"io/fs"
	"net/http"
	"path"
	"strings"

	"colending/web"
)

// spaHandler serves the embedded single-page UI.
//
// Unknown paths without a file extension fall back to index.html so that
// client-side routes survive a page reload. Paths that look like assets return
// 404 rather than HTML, because serving index.html for a missing script is how
// a build error turns into a baffling syntax error in the browser console.
func spaHandler() http.Handler {
	dist := web.Dist()
	files := http.FileServer(http.FS(dist))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clean := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if clean == "" || clean == "." {
			serveIndex(w, r, dist)
			return
		}

		if _, err := fs.Stat(dist, clean); err == nil {
			// Vite emits content-hashed asset filenames, so they are safe to
			// cache indefinitely. index.html never is.
			if strings.HasPrefix(clean, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			files.ServeHTTP(w, r)
			return
		}

		if path.Ext(clean) != "" {
			http.NotFound(w, r)
			return
		}
		serveIndex(w, r, dist)
	})
}

func serveIndex(w http.ResponseWriter, r *http.Request, dist fs.FS) {
	body, err := fs.ReadFile(dist, "index.html")
	if err != nil {
		http.Error(w, "UI is not built: run `npm ci && npm run build` in web/", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(body)
	_ = r
}
