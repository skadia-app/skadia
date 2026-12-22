package handler

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

func TestExtractZipToTempDirRejectsTraversalAndSymlinks(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	addEntry := func(name, content string, mode fs.FileMode) {
		t.Helper()
		hdr := &zip.FileHeader{Name: name}
		hdr.SetMode(mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("create zip entry %q: %v", name, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("write zip entry %q: %v", name, err)
		}
	}

	addEntry("nested/valid.txt", "safe", 0o644)
	addEntry("../escape.txt", "evil", 0o644)
	addEntry("nested/../../escape2.txt", "evil", 0o644)
	addEntry("/abs/escape.txt", "evil", 0o644)
	addEntry(`..\win-escape.txt`, "evil", 0o644)
	addEntry(".", "dot-file", 0o644)
	addEntry("link.txt", "/etc/passwd", fs.ModeSymlink|0o777)

	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}

	tmpDir, err := extractZipToTempDir(&buf, "00000000-0000-0000-0000-000000000001")
	if err != nil {
		t.Fatalf("extractZipToTempDir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	data, err := os.ReadFile(filepath.Join(tmpDir, "nested", "valid.txt"))
	if err != nil {
		t.Fatalf("expected valid nested file to be extracted: %v", err)
	}
	if string(data) != "safe" {
		t.Fatalf("valid file content = %q, want %q", string(data), "safe")
	}

	if _, err := os.Lstat(filepath.Join(tmpDir, "link.txt")); !os.IsNotExist(err) {
		t.Fatalf("symlink entry should not have been extracted, stat err=%v", err)
	}
	parentEscape := filepath.Join(filepath.Dir(tmpDir), "escape.txt")
	if _, err := os.Lstat(parentEscape); !os.IsNotExist(err) {
		t.Fatalf("traversal entry escaped temp dir: %s", parentEscape)
	}
}

func TestArchivePrivacyZonesMustBeUnambiguous(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	for _, name := range []string{"privacy_zones.csv", "./privacy_zones.csv", "../privacy_zones.csv", "nested/privacy_zones.csv"} {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		if _, err := zw.Create("privacy_zones.csv"); err != nil {
			t.Fatal(err)
		}
		hdr := &zip.FileHeader{Name: name}
		if name == "privacy_zones.csv" {
			hdr.SetMode(fs.ModeSymlink | 0777)
		}
		if _, err := zw.CreateHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := extractZipToTempDir(&buf, "owner"); err != errInvalidZones {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// Entries that cannot be stored next to each other are the archive's fault,
// not the server's.
func TestArchiveConflictingEntriesAreInvalid(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	for _, name := range []string{"activities", "activities/track.fit", strings.Repeat("x", 300)} {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		// A regular file prevents creating a directory for another entry.
		for _, path := range []string{"activities", name} {
			if _, err := zw.Create(path); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := extractZipToTempDir(&buf, "owner"); err != zip.ErrFormat {
			t.Fatalf("entry %q: %v", name, err)
		}
	}
}

func TestZIPProblemSeparatesArchiveFromServer(t *testing.T) {
	for err, want := range map[error]int{
		importutil.ErrImportLockUnavailable:               http.StatusServiceUnavailable,
		importdiag.ErrFileTooLarge:                        http.StatusRequestEntityTooLarge,
		zip.ErrFormat:                                     http.StatusBadRequest,
		&fs.PathError{Op: "write", Err: fs.ErrPermission}: http.StatusInternalServerError,
	} {
		rr := httptest.NewRecorder()
		writeZIPProblem(rr, "/imports", err)
		if rr.Code != want {
			t.Errorf("%v: status %d, want %d", err, rr.Code, want)
		}
	}
}
