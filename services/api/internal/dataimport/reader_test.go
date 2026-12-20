package dataimport

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
)

// createTestZip builds a minimal in-memory ZIP containing:
//
//	manifest.json
//	columns.json
//	data/activities.json
//
// The ZIP is written to a temp file; the caller is responsible for cleanup via t.Cleanup.
func createTestZip(t *testing.T) string {
	t.Helper()

	f, err := os.CreateTemp(t.TempDir(), "testexport-*.zip")
	if err != nil {
		t.Fatalf("createTestZip: create temp file: %v", err)
	}
	defer f.Close()

	zw := zip.NewWriter(f)

	writeEntry := func(name string, v any) {
		t.Helper()
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("createTestZip: create entry %q: %v", name, err)
		}
		if err := json.NewEncoder(w).Encode(v); err != nil {
			t.Fatalf("createTestZip: encode %q: %v", name, err)
		}
	}

	writeEntry("manifest.json", map[string]any{
		"format_version":   1,
		"skadia_version":   "2026.04",
		"schema_migration": 293,
		"exported_at":      "2026-04-12T10:00:00Z",
		"user_id":          "test-user-uuid",
		"entity_counts":    map[string]int{"activities": 42},
	})

	writeEntry("columns.json", map[string]any{
		"activities": []string{"id", "user_id", "name"},
	})

	writeEntry("data/activities.json", []map[string]any{
		{"id": "act-1", "name": "Morning Run"},
	})

	if err := zw.Close(); err != nil {
		t.Fatalf("createTestZip: close zip: %v", err)
	}

	return f.Name()
}

// TestZipSource_Manifest checks that format_version and user_id are read correctly.
func TestZipSource_Manifest(t *testing.T) {
	path := createTestZip(t)

	src, err := NewZipSource(path)
	if err != nil {
		t.Fatalf("NewZipSource: %v", err)
	}
	defer src.Close()

	m, err := src.Manifest()
	if err != nil {
		t.Fatalf("Manifest(): %v", err)
	}

	if m.FormatVersion != 1 {
		t.Errorf("FormatVersion: want 1, got %d", m.FormatVersion)
	}
	if m.UserID != "test-user-uuid" {
		t.Errorf("UserID: want %q, got %q", "test-user-uuid", m.UserID)
	}
	if m.SchemaMigration != 293 {
		t.Errorf("SchemaMigration: want 293, got %d", m.SchemaMigration)
	}
}

// TestZipSource_OpenData verifies that data/activities.json can be read from the ZIP.
func TestZipSource_OpenData(t *testing.T) {
	path := createTestZip(t)

	src, err := NewZipSource(path)
	if err != nil {
		t.Fatalf("NewZipSource: %v", err)
	}
	defer src.Close()

	rc, err := src.OpenData("data/activities.json")
	if err != nil {
		t.Fatalf("OpenData: %v", err)
	}
	defer rc.Close()

	raw, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}

	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if len(rows) != 1 || rows[0]["name"] != "Morning Run" {
		t.Errorf("unexpected activities data: %v", rows)
	}
}

// TestZipSource_PathTraversal confirms that a path containing "../" is rejected.
func TestZipSource_PathTraversal(t *testing.T) {
	// Build a ZIP that contains a path-traversal entry.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("../etc/passwd")
	if err != nil {
		t.Fatalf("create entry: %v", err)
	}
	if _, err := w.Write([]byte("root:x:0:0")); err != nil {
		t.Fatalf("write entry: %v", err)
	}
	zw.Close()

	f, err := os.CreateTemp(t.TempDir(), "traversal-*.zip")
	if err != nil {
		t.Fatalf("create temp: %v", err)
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		t.Fatalf("write zip: %v", err)
	}
	f.Close()

	src, err := NewZipSource(f.Name())
	if err != nil {
		t.Fatalf("NewZipSource: %v", err)
	}
	defer src.Close()

	// The traversal path must be rejected by OpenData.
	_, err = src.OpenData("../etc/passwd")
	if err == nil {
		t.Fatal("OpenData with path-traversal should have returned an error")
	}
}

// TestDirSource_Manifest creates a temp directory with a manifest.json and verifies parsing.
func TestDirSource_Manifest(t *testing.T) {
	dir := t.TempDir()

	manifest := map[string]any{
		"format_version":   1,
		"skadia_version":   "2026.04",
		"schema_migration": 293,
		"exported_at":      "2026-04-12T10:00:00Z",
		"user_id":          "dir-user-uuid",
	}
	raw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0o600); err != nil {
		t.Fatalf("write manifest.json: %v", err)
	}

	src := NewDirSource(dir)
	defer src.Close()

	m, err := src.Manifest()
	if err != nil {
		t.Fatalf("Manifest(): %v", err)
	}

	if m.FormatVersion != 1 {
		t.Errorf("FormatVersion: want 1, got %d", m.FormatVersion)
	}
	if m.UserID != "dir-user-uuid" {
		t.Errorf("UserID: want %q, got %q", "dir-user-uuid", m.UserID)
	}
}

func TestManifestPartRoleBackwardsCompatibility(t *testing.T) {
	dir := t.TempDir()
	metadataPath := writeZipFileForReaderTest(t, filepath.Join(dir, "metadata.zip"), map[string][]byte{
		"columns.json":         []byte(`{"activities":["id"]}`),
		"data/activities.json": []byte(`[]`),
	})
	filesPath := writeZipFileForReaderTest(t, filepath.Join(dir, "files-0001.zip"), map[string][]byte{
		"files/activity/one.fit": []byte("one"),
	})
	writeManifestForReaderTest(t, dir, "reader-test-user", 293, []ManifestPart{{
		Name:      "files-0001.zip",
		SHA256:    sha256FileForReaderTest(t, filesPath),
		SizeBytes: fileSizeForReaderTest(t, filesPath),
	}})

	src, err := NewMultiPartSource(dir)
	if err != nil {
		t.Fatalf("NewMultiPartSource: %v", err)
	}
	defer src.Close()

	manifest, err := src.Manifest()
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	if part := manifestPartByNameForReaderTest(manifest.Parts, "metadata.zip"); part == nil {
		t.Fatalf("metadata.zip was not inferred into legacy manifest parts: %#v", manifest.Parts)
	} else if part.Role != "metadata" {
		t.Fatalf("metadata.zip role = %q, want metadata", part.Role)
	}
	if part := manifestPartByNameForReaderTest(manifest.Parts, "files-0001.zip"); part == nil {
		t.Fatalf("files-0001.zip missing from manifest parts: %#v", manifest.Parts)
	} else if part.Role != "files" {
		t.Fatalf("files-0001.zip role = %q, want files", part.Role)
	}
	if _, err := os.Stat(metadataPath); err != nil {
		t.Fatalf("metadata.zip should exist for legacy multipart source: %v", err)
	}
}

func TestMultiPartSourceAcceptsListedMetadataZipAndVerifiesChecksum(t *testing.T) {
	dir := t.TempDir()
	metadataPath := writeZipFileForReaderTest(t, filepath.Join(dir, "metadata.zip"), map[string][]byte{
		"columns.json":         []byte(`{"activities":["id"]}`),
		"data/activities.json": []byte(`[]`),
	})
	filesPath := writeZipFileForReaderTest(t, filepath.Join(dir, "files-0001.zip"), map[string][]byte{
		"files/activity/one.fit": []byte("one"),
	})
	writeManifestForReaderTest(t, dir, "reader-test-user", 293, []ManifestPart{
		{Name: "metadata.zip", Role: "metadata", SHA256: sha256FileForReaderTest(t, metadataPath), SizeBytes: fileSizeForReaderTest(t, metadataPath)},
		{Name: "files-0001.zip", Role: "files", SHA256: sha256FileForReaderTest(t, filesPath), SizeBytes: fileSizeForReaderTest(t, filesPath)},
	})

	src, err := NewMultiPartSource(dir)
	if err != nil {
		t.Fatalf("NewMultiPartSource: %v", err)
	}
	defer src.Close()

	if _, err := src.OpenData("data/activities.json"); err != nil {
		t.Fatalf("OpenData from listed metadata.zip: %v", err)
	}

	writeManifestForReaderTest(t, dir, "reader-test-user", 293, []ManifestPart{
		{Name: "metadata.zip", Role: "metadata", SHA256: strings.Repeat("0", 64), SizeBytes: fileSizeForReaderTest(t, metadataPath)},
		{Name: "files-0001.zip", Role: "files", SHA256: sha256FileForReaderTest(t, filesPath), SizeBytes: fileSizeForReaderTest(t, filesPath)},
	})
	if _, err := NewMultiPartSource(dir); err == nil {
		t.Fatal("NewMultiPartSource accepted metadata.zip with wrong checksum")
	}
}

func TestMultiPartSourceRejectsDuplicateAndInvalidPartNames(t *testing.T) {
	dir := t.TempDir()
	metadataPath := writeZipFileForReaderTest(t, filepath.Join(dir, "metadata.zip"), map[string][]byte{
		"columns.json": []byte(`{}`),
	})
	filesPath := writeZipFileForReaderTest(t, filepath.Join(dir, "files-0001.zip"), map[string][]byte{
		"files/activity/one.fit": []byte("one"),
	})

	writeManifestForReaderTest(t, dir, "reader-test-user", 293, []ManifestPart{
		{Name: "metadata.zip", Role: "metadata", SHA256: sha256FileForReaderTest(t, metadataPath), SizeBytes: fileSizeForReaderTest(t, metadataPath)},
		{Name: "files-0001.zip", Role: "files", SHA256: sha256FileForReaderTest(t, filesPath), SizeBytes: fileSizeForReaderTest(t, filesPath)},
		{Name: "files-0001.zip", Role: "files", SHA256: sha256FileForReaderTest(t, filesPath), SizeBytes: fileSizeForReaderTest(t, filesPath)},
	})
	if _, err := NewMultiPartSource(dir); err == nil {
		t.Fatal("NewMultiPartSource accepted duplicate part names")
	}

	writeManifestForReaderTest(t, dir, "reader-test-user", 293, []ManifestPart{
		{Name: "metadata.zip", Role: "metadata", SHA256: sha256FileForReaderTest(t, metadataPath), SizeBytes: fileSizeForReaderTest(t, metadataPath)},
		{Name: "../files-0001.zip", Role: "files", SHA256: sha256FileForReaderTest(t, filesPath), SizeBytes: fileSizeForReaderTest(t, filesPath)},
	})
	if _, err := NewMultiPartSource(dir); err == nil {
		t.Fatal("NewMultiPartSource accepted invalid part name")
	}
}

// TestMultiPartSource imports a tag from a legacy multipart archive whose
// manifest lists only the empty files part, without part roles.
func TestMultiPartSource(t *testing.T) {
	pool := testdb.Open(t)
	ctx := t.Context()
	current, err := migrate.ReadSchemaVersion(ctx, pool)
	if err != nil {
		t.Fatalf("read test database schema version: %v", err)
	}

	db := &database.DB{Pool: pool}
	username := "multipart_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:20]
	user, err := db.CreateUserWithoutPassword(ctx, username+"@example.test", username, "test", nil, true)
	if err != nil {
		t.Fatalf("create multipart import user: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		tx, err := pool.Begin(cleanupCtx)
		if err != nil {
			t.Errorf("begin multipart test cleanup: %v", err)
			return
		}
		defer tx.Rollback(cleanupCtx) //nolint:errcheck

		// Import queues jobs even for a tag-only archive. Jobs have no user FK.
		if _, err := tx.Exec(cleanupCtx, `DELETE FROM public.background_jobs WHERE user_id = $1`, user.ID); err != nil {
			t.Errorf("delete multipart test jobs: %v", err)
			return
		}
		tag, err := tx.Exec(cleanupCtx, `DELETE FROM public.users WHERE id = $1`, user.ID)
		if err != nil {
			t.Errorf("delete multipart test user: %v", err)
			return
		}
		if tag.RowsAffected() != 1 {
			t.Errorf("deleted %d multipart test users, want 1", tag.RowsAffected())
			return
		}
		if err := tx.Commit(cleanupCtx); err != nil {
			t.Errorf("commit multipart test cleanup: %v", err)
		}
	})

	const (
		name      = "MultiPart Tag"
		color     = "#AABBCC"
		textColor = "#000000"
		category  = "custom"
	)
	srcUser, oldTagID := uuid.NewString(), uuid.NewString()
	tags, err := json.Marshal([]map[string]string{{
		"id": oldTagID, "user_id": srcUser, "name": name,
		"color": color, "text_color": textColor, "category": category,
	}})
	if err != nil {
		t.Fatalf("marshal multipart tags: %v", err)
	}

	dir := t.TempDir()
	writeZipFileForReaderTest(t, filepath.Join(dir, "metadata.zip"), map[string][]byte{
		"columns.json":   []byte(`{"tags":["id","user_id","name","color","text_color","category"]}`),
		"data/tags.json": tags,
	})
	filesPath := writeZipFileForReaderTest(t, filepath.Join(dir, "files-0001.zip"), nil)
	writeManifestForReaderTest(t, dir, srcUser, int(current), []ManifestPart{{
		Name:      "files-0001.zip",
		SHA256:    sha256FileForReaderTest(t, filesPath),
		SizeBytes: fileSizeForReaderTest(t, filesPath),
	}})

	src, err := NewMultiPartSource(dir)
	if err != nil {
		t.Fatalf("NewMultiPartSource: %v", err)
	}
	t.Cleanup(func() {
		if err := src.Close(); err != nil {
			t.Errorf("close multipart source: %v", err)
		}
	})

	// No user_files index or attachments: neither import file phase calls storage.
	eng := &Engine{DB: pool}
	if _, err := eng.RunImport(ctx, ImportInput{Source: src, TargetUserID: user.ID}); err != nil {
		t.Fatalf("RunImport with MultiPartSource: %v", err)
	}

	var gotID, gotName, gotColor, gotTextColor, gotCategory string
	var count int
	if err := pool.QueryRow(ctx, `
		SELECT id, name, color, text_color, category, COUNT(*) OVER ()
		FROM public.tags WHERE user_id = $1
	`, user.ID).Scan(&gotID, &gotName, &gotColor, &gotTextColor, &gotCategory, &count); err != nil {
		t.Fatalf("read remapped multipart tag: %v", err)
	}
	if count != 1 || gotID == "" || gotID == oldTagID ||
		gotName != name || gotColor != color || gotTextColor != textColor || gotCategory != category {
		t.Fatalf("unexpected multipart tag: count=%d id=%q name=%q color=%q text_color=%q category=%q",
			count, gotID, gotName, gotColor, gotTextColor, gotCategory)
	}
}

func writeManifestForReaderTest(t *testing.T, dir, userID string, schemaMigration int, parts []ManifestPart) {
	t.Helper()
	raw, err := json.Marshal(Manifest{
		FormatVersion:   1,
		SkadiaVersion:   "2026.04",
		SchemaMigration: schemaMigration,
		ExportedAt:      time.Date(2026, 5, 12, 12, 0, 0, 0, time.UTC),
		UserID:          userID,
		Multipart:       true,
		Parts:           parts,
	})
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0o600); err != nil {
		t.Fatalf("write manifest.json: %v", err)
	}
}

func writeZipFileForReaderTest(t *testing.T, path string, entries map[string][]byte) string {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create zip %q: %v", path, err)
	}
	zw := zip.NewWriter(f)
	for name, data := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create entry %q: %v", name, err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatalf("write entry %q: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip %q: %v", path, err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close file %q: %v", path, err)
	}
	return path
}

func sha256FileForReaderTest(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read file %q: %v", path, err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func fileSizeForReaderTest(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat file %q: %v", path, err)
	}
	return info.Size()
}

func manifestPartByNameForReaderTest(parts []ManifestPart, name string) *ManifestPart {
	for i := range parts {
		if parts[i].Name == name {
			return &parts[i]
		}
	}
	return nil
}
