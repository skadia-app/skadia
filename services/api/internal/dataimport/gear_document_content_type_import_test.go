package dataimport

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// contentDBMockShadowFS returns the stored bytes from Get, so the import can
// inspect the leading bytes of an imported file.
type contentDBMockShadowFS struct {
	*dbMockShadowFS
}

func (m *contentDBMockShadowFS) Get(_ context.Context, _, fileID string) (io.ReadCloser, error) {
	m.mu.Lock()
	data := m.files[fileID]
	m.mu.Unlock()
	return io.NopCloser(strings.NewReader(string(data))), nil
}

func TestGearDocumentImportNormalisesContentType(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	srcUser := uuid.New().String()
	gearOldID := uuid.New().String()

	html := []byte("<!DOCTYPE html><html><body>synthetic</body></html>")
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><text>synthetic</text></svg>`)
	pdf := []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n%%EOF\n")
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00")

	type docCase struct {
		title    string
		recorded string
		fileName string
		data     []byte // nil: no file in the export
		want     string
	}
	cases := []docCase{
		{"html document", "text/html", "page.html", html, "application/octet-stream"},
		{"svg document", "image/svg+xml", "drawing.svg", svg, "application/octet-stream"},
		{"pdf document", "application/pdf", "manual.pdf", pdf, "application/pdf"},
		{"png recorded as html", "text/html", "photo.png", png, "image/png"},
		{"html without file", "text/html", "missing.html", nil, "application/octet-stream"},
		{"pdf without file", "application/pdf", "missing.pdf", nil, "application/pdf"},
	}

	var docs, userFiles []map[string]any
	extra := map[string][]byte{}
	for _, c := range cases {
		doc := map[string]any{
			"id":                uuid.New().String(),
			"user_id":           srcUser,
			"gear_id":           gearOldID,
			"doc_type":          "other",
			"title":             c.title,
			"original_filename": c.fileName,
			"content_type":      c.recorded,
			"file_size_bytes":   len(c.data),
			"file_id":           nil,
		}
		if c.data != nil {
			fileOldID := uuid.New().String()
			doc["file_id"] = fileOldID
			userFiles = append(userFiles, map[string]any{
				"id":           fileOldID,
				"file_type":    "document",
				"content_type": c.recorded,
				"file_name":    c.fileName,
				"size_bytes":   len(c.data),
				"parent_type":  "gear",
				"parent_id":    gearOldID,
				"status":       "active",
			})
			extra["files/document/"+c.fileName] = c.data
		}
		docs = append(docs, doc)
	}
	extra["data/gear_documents.json"] = mustMarshalJSON(t, docs)
	extra["data/user_files.json"] = mustMarshalJSON(t, userFiles)

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"gear": {"id", "user_id", "name", "type"},
			"gear_documents": {
				"id", "user_id", "gear_id", "doc_type", "title",
				"original_filename", "content_type", "file_size_bytes", "file_id",
			},
		},
		gear: []map[string]any{
			{"id": gearOldID, "user_id": srcUser, "name": "Synthetic Import Bike", "type": "bike"},
		},
		extraFiles: extra,
	})

	eng := newEngine(pool)
	eng.ShadowFS = &contentDBMockShadowFS{dbMockShadowFS: newDBMockShadowFS(pool)}
	if _, err := eng.RunImport(context.Background(), ImportInput{
		Source:       openZipSource(t, zipPath),
		TargetUserID: userID,
	}); err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	for _, c := range cases {
		var got string
		var hasFile bool
		if err := pool.QueryRow(context.Background(),
			`SELECT content_type, file_id IS NOT NULL FROM gear_documents WHERE user_id = $1 AND title = $2`,
			userID, c.title,
		).Scan(&got, &hasFile); err != nil {
			t.Fatalf("%s: select imported document: %v", c.title, err)
		}
		if got != c.want {
			t.Errorf("%s: imported content_type = %q, want %q", c.title, got, c.want)
		}
		if hasFile != (c.data != nil) {
			t.Errorf("%s: imported file_id present = %v, want %v", c.title, hasFile, c.data != nil)
		}
	}
}

// TestGearDocumentImportReadsFileFromUnifiedShadowFS runs the import against
// the real file store on a local backend: the file written in the file phase
// must be readable when the gear_documents row is normalised.
func TestGearDocumentImportReadsFileFromUnifiedShadowFS(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	srcUser := uuid.New().String()
	gearOldID := uuid.New().String()
	docOldID := uuid.New().String()
	fileOldID := uuid.New().String()
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00")

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"gear": {"id", "user_id", "name", "type"},
			"gear_documents": {
				"id", "user_id", "gear_id", "doc_type", "title",
				"original_filename", "content_type", "file_size_bytes", "file_id",
			},
		},
		gear: []map[string]any{
			{"id": gearOldID, "user_id": srcUser, "name": "Synthetic Store Bike", "type": "bike"},
		},
		extraFiles: map[string][]byte{
			"data/gear_documents.json": mustMarshalJSON(t, []map[string]any{{
				"id":                docOldID,
				"user_id":           srcUser,
				"gear_id":           gearOldID,
				"doc_type":          "photo",
				"title":             "png recorded as html",
				"original_filename": "photo.png",
				"content_type":      "text/html",
				"file_size_bytes":   len(png),
				"file_id":           fileOldID,
			}}),
			"data/user_files.json": mustMarshalJSON(t, []map[string]any{{
				"id":           fileOldID,
				"file_type":    "document",
				"content_type": "text/html",
				"file_name":    "photo.png",
				"size_bytes":   len(png),
				"parent_type":  "gear",
				"parent_id":    gearOldID,
				"status":       "active",
			}}),
			"files/document/photo.png": png,
		},
	})

	dir := t.TempDir()
	eng := newEngine(pool)
	eng.ShadowFS = shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, 0, "", "", "")
	result, err := eng.RunImport(context.Background(), ImportInput{
		Source:       openZipSource(t, zipPath),
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	if result.FilesImported != 1 {
		t.Fatalf("FilesImported = %d, want 1 (warnings: %v)", result.FilesImported, result.Warnings)
	}

	var docType, fileType string
	if err := pool.QueryRow(context.Background(), `
		SELECT d.content_type, f.content_type
		FROM gear_documents d
		JOIN user_files f ON f.id = d.file_id
		WHERE d.user_id = $1 AND d.title = 'png recorded as html'`, userID,
	).Scan(&docType, &fileType); err != nil {
		t.Fatalf("select imported document and file: %v", err)
	}
	if docType != "image/png" {
		t.Errorf("gear_documents.content_type = %q, want image/png from the stored bytes", docType)
	}
	if fileType != "text/html" {
		t.Errorf("user_files.content_type = %q, want the recorded type unchanged", fileType)
	}
}
