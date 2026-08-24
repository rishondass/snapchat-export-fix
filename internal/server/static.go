package server

import (
	"io/fs"
	"net/http"
	"path"
	"strings"
)

const notBuiltPage = `<!doctype html><meta charset="utf-8"><title>snapfix</title>
<body style="font-family:system-ui;max-width:40rem;margin:4rem auto;line-height:1.6">
<h1>snapfix is running</h1>
<p>The web UI has not been built into this binary. The REST API is live under <code>/api/</code>.</p>
<p>To get the UI, build the frontend first (<code>cd web && npm install && npm run build</code>)
and rebuild snapfix — or use the official release binaries / Docker image, which include it.</p>`

// handleStatic serves the embedded SPA with client-side-routing fallback to
// index.html.
func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	if s.static == nil {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(notBuiltPage))
		return
	}
	p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if p == "" {
		p = "index.html"
	}
	if _, err := fs.Stat(s.static, p); err != nil {
		p = "index.html" // SPA fallback
	}
	if _, err := fs.Stat(s.static, p); err != nil {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(notBuiltPage))
		return
	}
	http.ServeFileFS(w, r, s.static, p)
}
