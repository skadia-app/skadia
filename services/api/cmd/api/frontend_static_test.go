package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func TestMountFrontendStaticServesSPAWithoutMaskingAPI404(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "index.html"), "<!doctype html><div id=\"root\">app</div>")
	writeTestFile(t, filepath.Join(dir, "manifest.webmanifest"), `{"name":"Skadia","start_url":"/"}`)
	writeTestFile(t, filepath.Join(dir, "assets", "app.js"), "console.log('app')")
	writeTestFile(t, filepath.Join(dir, "basemap-assets", "v4-test", "fonts", "Noto Sans Regular", "0-255.pbf"), "glyphs")
	writeTestFile(t, filepath.Join(dir, ".well-known", "security.txt"), "Contact")

	router := chi.NewRouter()
	router.Get("/api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	if !mountFrontendStatic(router, dir) {
		t.Fatal("mountFrontendStatic returned false for an existing frontend directory")
	}

	assertStaticResponse(t, router, "/", http.StatusOK, "text/html", "app")
	assertStaticResponse(t, router, "/manifest.webmanifest", http.StatusOK, "application/manifest+json", `"Skadia"`)
	assertStaticResponse(t, router, "/dashboard", http.StatusOK, "text/html", "app")
	assertStaticResponse(t, router, "/assets/app.js", http.StatusOK, "text/javascript", "console.log")
	assertStaticHeader(t, router, "/assets/app.js", "Cache-Control", "public, max-age=31536000, immutable")
	assertStaticResponse(t, router, "/basemap-assets/v4-test/fonts/Noto%20Sans%20Regular/0-255.pbf", http.StatusOK, "", "glyphs")
	assertStaticHeader(t, router, "/basemap-assets/v4-test/fonts/Noto%20Sans%20Regular/0-255.pbf", "Cache-Control", "public, max-age=31536000, immutable")
	assertStaticResponse(t, router, "/api/v1/health", http.StatusNoContent, "", "")
	assertStaticResponse(t, router, "/api/v1/missing", http.StatusNotFound, "", "")
	assertStaticResponse(t, router, "/assets/missing.js", http.StatusNotFound, "", "")
	assertStaticResponse(t, router, "/.well-known/oauth-protected-resource", http.StatusNotFound, "", "")
	assertStaticResponse(t, router, "/.well-known/oauth-authorization-server/api/v1/mcp", http.StatusNotFound, "", "")
	assertStaticResponse(t, router, "/.well-known/security.txt", http.StatusOK, "", "Contact")
}

func TestMountFrontendStaticLicenses(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "index.html"), "<!doctype html>app")
	router := chi.NewRouter()
	if !mountFrontendStatic(router, dir) {
		t.Fatal("missing frontend")
	}
	assertStaticResponse(t, router, "/licenses", http.StatusOK, "text/html", "app")
	for _, name := range []string{"third-party-notices.json", "third-party-notices.txt", "skadia-license.txt"} {
		mime := "text/plain"
		if strings.HasSuffix(name, ".json") {
			mime = "application/json"
		}
		assertStaticResponse(t, router, "/"+name, http.StatusNotFound, "", "")
		writeTestFile(t, filepath.Join(dir, name), "example")
		assertStaticResponse(t, router, "/"+name, http.StatusOK, mime, "example")
		assertStaticHeader(t, router, "/"+name, "Cache-Control", "no-cache")
		writeTestFile(t, filepath.Join(dir, "assets/legal/new", name), "example")
		assertStaticResponse(t, router, "/assets/legal/old/"+name, http.StatusNotFound, "", "")
		assertStaticHeader(t, router, "/assets/legal/new/"+name, "Cache-Control", "public, max-age=31536000, immutable")
	}
}

// The document viewer loads its worker, fallback decoders, character maps and
// standard fonts from the own origin. Their types must not depend on the
// host's mime tables or on content sniffing.
func TestMountFrontendStaticServesDocumentViewerAssets(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "assets", "pdfjs", "1.2.3")
	writeTestFile(t, filepath.Join(dir, "index.html"), "<!doctype html><div id=\"root\">app</div>")
	writeTestFile(t, filepath.Join(base, "pdf.worker.min.js"), "export {}")
	writeTestFile(t, filepath.Join(base, "wasm", "openjpeg_nowasm_fallback.js"), "export default function A(){}")
	writeTestFile(t, filepath.Join(base, "cmaps", "Test-H.bcmap"), "plain looking cmap data")
	writeTestFile(t, filepath.Join(base, "standard_fonts", "TestSerif.pfb"), "%!PS-AdobeFont-1.0: TestSerif")
	writeTestFile(t, filepath.Join(base, "standard_fonts", "TestSans.ttf"), "plain looking font data")

	router := chi.NewRouter()
	if !mountFrontendStatic(router, dir) {
		t.Fatal("mountFrontendStatic returned false for an existing frontend directory")
	}

	for _, tc := range []struct{ path, contentType string }{
		{"/assets/pdfjs/1.2.3/pdf.worker.min.js", "text/javascript"},
		{"/assets/pdfjs/1.2.3/wasm/openjpeg_nowasm_fallback.js", "text/javascript"},
		{"/assets/pdfjs/1.2.3/cmaps/Test-H.bcmap", "application/octet-stream"},
		{"/assets/pdfjs/1.2.3/standard_fonts/TestSerif.pfb", "application/x-font-type1"},
		{"/assets/pdfjs/1.2.3/standard_fonts/TestSans.ttf", "font/ttf"},
	} {
		assertStaticResponse(t, router, tc.path, http.StatusOK, tc.contentType, "")
		assertStaticHeader(t, router, tc.path, "Cache-Control", "public, max-age=31536000, immutable")
	}
}

func TestMountFrontendStaticRejectsSymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "index.html"), "<!doctype html><div id=\"root\">app</div>")
	writeTestFile(t, filepath.Join(outside, "secret.js"), "secret")
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.js"), filepath.Join(dir, "assets", "leak.js")); err != nil {
		t.Fatal(err)
	}

	router := chi.NewRouter()
	if !mountFrontendStatic(router, dir) {
		t.Fatal("mountFrontendStatic returned false for an existing frontend directory")
	}

	assertStaticResponse(t, router, "/assets/leak.js", http.StatusNotFound, "", "")
}

func TestMountFrontendStaticSkipsMissingDirectory(t *testing.T) {
	router := chi.NewRouter()
	if mountFrontendStatic(router, filepath.Join(t.TempDir(), "missing")) {
		t.Fatal("mountFrontendStatic returned true for a missing directory")
	}

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func assertStaticHeader(t *testing.T, handler http.Handler, path, header, want string) {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if got := rec.Header().Get(header); got != want {
		t.Fatalf("%s %s = %q, want %q", path, header, got, want)
	}
}

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertStaticResponse(t *testing.T, handler http.Handler, path string, wantStatus int, wantContentType, wantBody string) {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != wantStatus {
		t.Fatalf("%s status = %d, want %d; body=%q", path, rec.Code, wantStatus, rec.Body.String())
	}
	if wantContentType != "" && !strings.Contains(rec.Header().Get("Content-Type"), wantContentType) {
		t.Fatalf("%s content-type = %q, want contains %q", path, rec.Header().Get("Content-Type"), wantContentType)
	}
	if wantBody != "" && !strings.Contains(rec.Body.String(), wantBody) {
		t.Fatalf("%s body = %q, want contains %q", path, rec.Body.String(), wantBody)
	}
}

// The frontend files are served by the same router as the API, after the
// security middleware, as main.go composes it: the document viewer's files
// and the SPA fallback get the page policy and nosniff like every response.
func TestLiveRouterSendsSecurityHeadersForFrontendFiles(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "index.html"), "<!doctype html><div id=\"root\">app</div>")
	writeTestFile(t, filepath.Join(dir, "assets", "pdfjs", "1.2.3", "pdf.worker.min.js"), "export {}")
	writeTestFile(t, filepath.Join(dir, "assets", "pdfjs", "1.2.3", "standard_fonts", "TestSans.ttf"), "font")

	r := buildLiveTestRouter(t, nil)
	if !mountFrontendStatic(r, dir) {
		t.Fatal("mountFrontendStatic returned false for an existing frontend directory")
	}

	ref := httptest.NewRecorder()
	middleware.SecurityHeaders(func() bool { return true })(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
		ServeHTTP(ref, httptest.NewRequest(http.MethodGet, "/", nil))
	wantCSP := ref.Header().Get("Content-Security-Policy")
	if !strings.Contains(wantCSP, "script-src 'self'") {
		t.Fatalf("reference policy looks wrong: %q", wantCSP)
	}

	for _, tc := range []struct{ path, contentType string }{
		{"/assets/pdfjs/1.2.3/pdf.worker.min.js", "text/javascript"},
		{"/assets/pdfjs/1.2.3/standard_fonts/TestSans.ttf", "font/ttf"},
		{"/gear/some-gear-id", "text/html"},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d, want 200", tc.path, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); !strings.Contains(got, tc.contentType) {
			t.Errorf("%s Content-Type = %q, want %q", tc.path, got, tc.contentType)
		}
		wantCache := ""
		if strings.HasPrefix(tc.path, "/assets/") {
			wantCache = "public, max-age=31536000, immutable"
		}
		if got := rec.Header().Get("Cache-Control"); got != wantCache {
			t.Errorf("%s Cache-Control = %q, want %q", tc.path, got, wantCache)
		}
		if got := rec.Header().Get("Content-Security-Policy"); got != wantCSP {
			t.Errorf("%s Content-Security-Policy = %q, want %q", tc.path, got, wantCSP)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s X-Content-Type-Options = %q, want nosniff", tc.path, got)
		}
	}
}
