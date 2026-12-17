package dataimport

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
)

// ---------------------------------------------------------------------------
// Test 24: TestMultiPartSource
// ---------------------------------------------------------------------------

// TestMultiPartSource verifies that a multi-part export (manifest.json with
// multipart:true, metadata.zip for data/, files-0001.zip for files/) is read
// correctly by MultiPartSource and imported via RunImport.
func TestMultiPartSource(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	srcUser := uuid.New().String()
	tagOldID := uuid.New().String()

	dir := t.TempDir()

	// ── Build metadata.zip (contains data/ + columns.json) ──────────────────
	metaZipPath := dir + "/metadata.zip"
	writeZipFile(t, metaZipPath, map[string][]byte{
		"columns.json": mustMarshalJSON(t, map[string][]string{
			"tags": {"id", "user_id", "name", "color", "text_color", "category"},
		}),
		"data/tags.json": mustMarshalJSON(t, []map[string]any{
			{
				"id":         tagOldID,
				"user_id":    srcUser,
				"name":       "MultiPart Tag",
				"color":      "#AABBCC",
				"text_color": "#000000",
				"category":   "custom",
			},
		}),
	})

	// ── Build files-0001.zip (contains files/ entries) ───────────────────────
	part1Path := dir + "/files-0001.zip"
	writeZipFile(t, part1Path, map[string][]byte{
		// No actual file entries needed for this test — tags have no files.
	})

	// ── Compute SHA-256 of files-0001.zip ────────────────────────────────────
	part1SHA256 := fileSHA256(t, part1Path)
	part1Size := fileSize(t, part1Path)

	// ── Write top-level manifest.json ─────────────────────────────────────────
	current := currentSchemaMigration(t, pool)
	manifest := map[string]any{
		"format_version":   1,
		"skadia_version":   "2026.04",
		"schema_migration": current,
		"exported_at":      time.Now().UTC().Format(time.RFC3339),
		"user_id":          srcUser,
		"multipart":        true,
		"parts": []map[string]any{
			{
				"name":       "files-0001.zip",
				"sha256":     part1SHA256,
				"size_bytes": part1Size,
			},
		},
	}
	manifestBytes := mustMarshalJSON(t, manifest)
	if err := os.WriteFile(dir+"/manifest.json", manifestBytes, 0o644); err != nil {
		t.Fatalf("write manifest.json: %v", err)
	}

	// ── Open as MultiPartSource ───────────────────────────────────────────────
	mps, err := NewMultiPartSource(dir)
	if err != nil {
		t.Fatalf("NewMultiPartSource: %v", err)
	}
	t.Cleanup(func() { mps.Close() })

	eng := newEngine(pool)
	_, err = eng.RunImport(context.Background(), ImportInput{
		Source:       mps,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport with MultiPartSource: %v", err)
	}

	assertRowCount(t, pool, "tags", userID, 1)
}

// writeZipFile creates a ZIP archive at path containing the given entries.
func writeZipFile(t *testing.T, path string, entries map[string][]byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("writeZipFile create %q: %v", path, err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("writeZipFile entry %q: %v", name, err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatalf("writeZipFile write %q: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("writeZipFile close: %v", err)
	}
}

// fileSHA256 returns the hex-encoded SHA-256 of the file at path.
func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("fileSHA256 open %q: %v", path, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatalf("fileSHA256 hash %q: %v", path, err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// fileSize returns the size of the file at path in bytes.
func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("fileSize stat %q: %v", path, err)
	}
	return info.Size()
}
