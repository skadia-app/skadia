package main

import (
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/httpcache"
)

func mountFrontendStatic(r chi.Router, dir string) bool {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return false
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		slog.Warn("frontend static directory is invalid", "dir", dir, "error", err)
		return false
	}
	realDir, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		slog.Warn("frontend static directory is invalid", "dir", absDir, "error", err)
		return false
	}
	root, err := os.OpenRoot(realDir)
	if err != nil {
		slog.Warn("frontend static directory could not be opened", "dir", realDir, "error", err)
		return false
	}
	if info, err := root.Stat("index.html"); err != nil || info.IsDir() {
		_ = root.Close()
		slog.Warn("frontend static directory does not contain index.html", "dir", realDir, "error", err)
		return false
	}

	r.NotFound(frontendStaticHandler(root))
	return true
}

// staticContentTypes pins the types of frontend files that neither Go's
// built-in table nor every container's mime tables know, so the response
// does not depend on the host or on content sniffing. The document viewer
// fetches its character maps (.bcmap) and standard fonts (.pfb, .ttf), and
// browsers fetch the PWA manifest (.webmanifest).
var staticContentTypes = map[string]string{
	".json":        "application/json",
	".txt":         "text/plain; charset=utf-8",
	".bcmap":       "application/octet-stream",
	".pfb":         "application/x-font-type1",
	".ttf":         "font/ttf",
	".webmanifest": "application/manifest+json",
}

func frontendStaticHandler(root *os.Root) http.HandlerFunc {
	serveFromRoot := func(w http.ResponseWriter, r *http.Request, rel string) bool {
		f, err := root.Open(rel)
		if err != nil {
			return false
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || info.IsDir() {
			return false
		}
		if ct, ok := staticContentTypes[strings.ToLower(path.Ext(rel))]; ok {
			w.Header().Set("Content-Type", ct)
		}
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
		return true
	}

	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		if isBackendPath(r.URL.Path) {
			http.NotFound(w, r)
			return
		}

		if rel, ok := frontendStaticRelPath(r.URL.Path); ok {
			switch rel {
			case "third-party-notices.json", "third-party-notices.txt", "skadia-license.txt":
				httpcache.Set(w.Header(), httpcache.NoCache)
			}
			if strings.HasPrefix(r.URL.Path, "/assets/") || strings.HasPrefix(r.URL.Path, "/basemap-assets/") {
				if info, err := root.Stat(rel); err == nil && !info.IsDir() {
					httpcache.Set(w.Header(), httpcache.PublicImmutable)
				}
			}
			if serveFromRoot(w, r, rel) {
				return
			}
		}
		// Programs look under /.well-known/ for descriptions of the server.
		// The application shell would look like one.
		if path.Ext(r.URL.Path) != "" || strings.HasPrefix(r.URL.Path, "/.well-known/") {
			http.NotFound(w, r)
			return
		}
		if !serveFromRoot(w, r, "index.html") {
			http.NotFound(w, r)
		}
	}
}

func frontendStaticRelPath(requestPath string) (string, bool) {
	clean := strings.TrimPrefix(path.Clean("/"+requestPath), "/")
	if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", false
	}
	return clean, true
}

func isBackendPath(p string) bool {
	switch {
	case p == "/api" || strings.HasPrefix(p, "/api/"):
		return true
	case p == "/internal" || strings.HasPrefix(p, "/internal/"):
		return true
	case p == "/livez", p == "/readyz", p == "/healthz", p == "/health", p == "/metrics":
		return true
	default:
		return false
	}
}
