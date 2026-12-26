package handler

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// The validator of a stored file names exactly one version of it. A browser
// that sends back what it got for the earlier content is not told "unchanged"
// once the content differs, whatever the modification time of the new file.
func TestStoredFileValidatorNamesOneVersion(t *testing.T) {
	modified := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		newModified time.Time
	}{
		{"new content within the same second", modified.Add(500 * time.Millisecond)},
		{"new content with an earlier modification time", modified.Add(-time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "file")
			resolved := shadowfs.ResolvedFile{Type: "local", FileID: "00000000-0000-4000-8000-00000000000a", Path: path, ContentType: "image/jpeg", FileName: "a.jpg"}
			write := func(content string, at time.Time) {
				t.Helper()
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, at, at); err != nil {
					t.Fatal(err)
				}
			}
			serve := func(validators http.Header) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/files/x", nil)
				if v := validators.Get("ETag"); v != "" {
					req.Header.Set("If-None-Match", v)
				}
				if v := validators.Get("Last-Modified"); v != "" {
					req.Header.Set("If-Modified-Since", v)
				}
				rr := httptest.NewRecorder()
				serveResolvedFile(rr, req, resolved)
				return rr
			}

			write("first content", modified)
			first := serve(nil)
			if first.Code != http.StatusOK || first.Body.String() != "first content" {
				t.Fatalf("first answer: status = %d, body = %q", first.Code, first.Body.String())
			}
			if again := serve(first.Header()); again.Code != http.StatusNotModified || again.Body.Len() != 0 {
				t.Fatalf("unchanged file: status = %d, want 304 without a body", again.Code)
			}

			// Same length as the first content: only the time tells them apart.
			const content = "other content"
			write(content, tc.newModified)
			changed := serve(first.Header())
			if changed.Code != http.StatusOK || changed.Body.String() != content {
				t.Fatalf("changed file: status = %d, body = %q; want 200 with the new content", changed.Code, changed.Body.String())
			}
		})
	}
}
