package handler

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type invalidOriginalFS struct{ shadowfs.ShadowFS }

func (invalidOriginalFS) Put(context.Context, shadowfs.FileEntry, io.Reader) (shadowfs.FileRecord, error) {
	return shadowfs.FileRecord{ID: "invalid-uuid"}, nil
}

func TestHotfolderLinkFailureKeepsSource(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	t.Setenv("HOTFOLDER_MODE", "self-service")
	h.Settings = settings.NewSettingsStore(h.DB, "", "local")
	h.ShadowFS = invalidOriginalFS{}
	h.ImportService = importer.NewService(h.DB, h.ShadowFS, nil)
	defer h.ImportService.Close()
	path := filepath.Join(t.TempDir(), "example.gpx")
	const content = `<gpx version="1.1"><trk><type>running</type><trkseg>
 <trkpt lat="1" lon="1"><time>2026-01-01T10:00:00Z</time></trkpt>
 <trkpt lat="1.001" lon="1"><time>2026-01-01T10:01:00Z</time></trkpt>
 </trkseg></trk></gpx>`
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if err := h.UploadFromFile(t.Context(), uid, path); err == nil || !strings.Contains(err.Error(), "link activity original") {
		t.Fatalf("expected file link failure, got %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != content {
		t.Fatalf("source lost or changed: %v", err)
	}
	var status string
	if err := pool.QueryRow(t.Context(), "SELECT status FROM import_log WHERE user_id=$1 AND source_platform='hotfolder'", uid).Scan(&status); err != nil || status != "error" {
		t.Fatalf("import status %q: %v", status, err)
	}
}
