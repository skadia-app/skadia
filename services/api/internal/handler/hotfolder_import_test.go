package handler

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type invalidOriginalFS struct{ shadowfs.ShadowFS }

func (invalidOriginalFS) Put(context.Context, shadowfs.FileEntry, io.Reader) (shadowfs.FileRecord, error) {
	return shadowfs.FileRecord{ID: "invalid-uuid"}, nil
}

func TestHotfolderLinkFailureKeepsSource(t *testing.T) {
	f := newEditWindowFixture(t)
	pool, uid, h := f.pool, f.userID, f.h
	store := h.ShadowFS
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

	// A repeated file event after storage recovers must finish the same
	// activity, even if the user's duplicate policy is skip.
	if _, err := pool.Exec(t.Context(), "UPDATE users SET import_conflict_strategy='skip' WHERE id=$1", uid); err != nil {
		t.Fatal(err)
	}
	h.ShadowFS = store
	h.ImportService.ShadowFS = h.ShadowFS
	h.ImportService.Stage1Deps = &enrichment.Stage1Deps{Weather: offlineImport{}, Geocoder: offlineImport{}}
	if err := h.UploadFromFile(t.Context(), uid, path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("source after successful retry: %v", err)
	}
	var total, complete int
	if err := pool.QueryRow(t.Context(), `
		SELECT count(*), count(*) FILTER (WHERE a.file_id IS NOT NULL AND a.import_pending_hash IS NULL AND t.point_count=2)
		FROM activities a LEFT JOIN activity_tracks t ON t.activity_id = a.id WHERE a.user_id=$1`, uid).
		Scan(&total, &complete); err != nil || total != 1 || complete != 1 {
		t.Fatalf("after retry: %d activities, %d complete: %v", total, complete, err)
	}
}

// Files that are rejected before they are read still appear in the history.
func TestHotfolderRecordsRejectedSizes(t *testing.T) {
	f := newEditWindowFixture(t)
	t.Setenv("HOTFOLDER_MODE", "self-service")
	f.h.Settings = settings.NewSettingsStore(f.h.DB, "", "local")
	path := filepath.Join(t.TempDir(), "example.gpx")
	for _, tc := range []struct {
		size   int64
		reason string
	}{{0, "unexpected end of file"}, {52428801, "file too large"}} {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, tc.size); err != nil {
			t.Fatal(err)
		}
		if err := f.h.UploadFromFile(t.Context(), f.userID, path); err == nil {
			t.Fatalf("%d bytes: import succeeded", tc.size)
		}
		var status, reason string
		if err := f.pool.QueryRow(t.Context(), `SELECT status, error_msg FROM import_log
			WHERE user_id = $1 AND source_platform = 'hotfolder' AND file_size_bytes = $2`, f.userID, tc.size).Scan(&status, &reason); err != nil {
			t.Fatalf("%d bytes: %v", tc.size, err)
		}
		if status != "error" || reason != tc.reason {
			t.Errorf("%d bytes: history %q (%q), want error (%q)", tc.size, status, reason, tc.reason)
		}
	}
}

type offlineImport struct{}

func (offlineImport) FetchReadings(context.Context, []enrichment.WeatherRequest) ([]model.WeatherReading, error) {
	return nil, nil
}

func (offlineImport) Reverse(context.Context, *database.DB, string, float64, float64) (*enrichment.GeoResult, error) {
	return nil, nil
}

func TestHotfolderRemovalPreservesReplacedInput(t *testing.T) {
	for _, inPlace := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "example.fit")
		write := func(name, value string) {
			t.Helper()
			if err := os.WriteFile(name, []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
		write(path, "first")
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if inPlace {
			write(path, "other")
		} else {
			write(path+".tmp", "other")
			if err := os.Rename(path+".tmp", path); err != nil {
				t.Fatal(err)
			}
		}
		if err := removeImportedInput(path, info, []byte("first")); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != "other" {
			t.Fatalf("replaced input: %q, %v", got, err)
		}
	}
}

type quotaExceededFS struct{ shadowfs.ShadowFS }

func (quotaExceededFS) Put(context.Context, shadowfs.FileEntry, io.Reader) (shadowfs.FileRecord, error) {
	return shadowfs.FileRecord{}, shadowfs.ErrQuotaExceeded
}

func TestHotfolderHealthStorageFailureKeepsSource(t *testing.T) {
	f := newEditWindowFixture(t)
	t.Setenv("HOTFOLDER_MODE", "self-service")
	f.h.Settings = settings.NewSettingsStore(f.h.DB, "", "local")
	f.h.ShadowFS = quotaExceededFS{}
	data, err := os.ReadFile("../garmin/testdata/sample_type32_monitoring_b.fit")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "synthetic.fit")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.h.UploadFromFile(t.Context(), f.userID, path); !errors.Is(err, shadowfs.ErrQuotaExceeded) {
		t.Fatalf("storage error = %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(data) {
		t.Fatalf("source lost or changed: %v", err)
	}
	var status, reason, importType string
	if err := f.pool.QueryRow(t.Context(), "SELECT status, error_msg, import_type FROM import_log WHERE user_id=$1 AND source_platform='hotfolder'", f.userID).Scan(&status, &reason, &importType); err != nil || status != "error" || reason != "storage quota exceeded" || importType != "monitoring" {
		t.Fatalf("import status %q, reason %q, type %q: %v", status, reason, importType, err)
	}
}
