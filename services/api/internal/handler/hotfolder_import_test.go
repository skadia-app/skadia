package handler

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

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
	h.Settings = settings.NewSettingsStore(h.DB, nil, "local")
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

// The recording of an edited activity stays. A file with another one is kept,
// since nothing else has it, and the history names the reason.
func TestHotfolderKeepsEditsAndOtherRecording(t *testing.T) {
	f := newEditWindowFixture(t)
	t.Setenv("HOTFOLDER_MODE", "self-service")
	f.h.Settings = settings.NewSettingsStore(f.h.DB, nil, "local")
	f.h.ImportService = importer.NewService(f.h.DB, f.h.ShadowFS, nil)
	defer f.h.ImportService.Close()
	f.h.ImportService.Stage1Deps = &enrichment.Stage1Deps{Weather: offlineImport{}, Geocoder: offlineImport{}}
	if _, err := f.pool.Exec(t.Context(), "UPDATE users SET import_conflict_strategy='replace_all' WHERE id=$1", f.userID); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ride.gpx")
	put := func(content []byte) (kept bool) {
		t.Helper()
		if err := os.WriteFile(path, content, 0600); err != nil {
			t.Fatal(err)
		}
		if err := f.h.UploadFromFile(t.Context(), f.userID, path); err != nil {
			t.Fatal(err)
		}
		_, err := os.Stat(path)
		return err == nil
	}
	recording := buildEditWindowGPX(0)
	if put(recording) {
		t.Fatal("the imported file was not removed")
	}
	var id string
	if err := f.pool.QueryRow(t.Context(), `SELECT id FROM activities WHERE user_id = $1`, f.userID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	splitAt := editWindowBase.Add(12 * time.Minute)
	f.postEdit(t, "split", id, map[string]string{"split_at": splitAt.Format(time.RFC3339)})
	parts := func() string {
		t.Helper()
		var state string
		if err := f.pool.QueryRow(t.Context(), `SELECT string_agg(concat_ws(' ', id, started_at, ended_at, elapsed_time_s, moving_time_s,
				round(distance_m::numeric, 1), (SELECT count(*) FROM activity_streams s WHERE s.activity_id = a.id)), E'\n' ORDER BY started_at)
			FROM activities a WHERE user_id = $1`, f.userID).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := parts()

	other := bytes.Replace(buildEditWindowGPX(500*time.Millisecond), []byte("<type>cycling<"), []byte("<type>mountain_biking<"), 1)
	if !put(other) {
		t.Error("the file with another recording was removed")
	}
	var subType string
	if err := f.pool.QueryRow(t.Context(), `SELECT COALESCE(sub_type, '') FROM activities WHERE id = $1`, id).Scan(&subType); err != nil || subType != "mountain" {
		t.Errorf("the file did not add the kind of ride: %q, %v", subType, err)
	}
	var status, reason string
	var started bool
	if err := f.pool.QueryRow(t.Context(), `SELECT status, COALESCE(skip_reason, ''), metadata ? 'started_at' FROM import_log WHERE user_id = $1 ORDER BY created_at DESC LIMIT 1`,
		f.userID).Scan(&status, &reason, &started); err != nil || status != "skipped" || reason != "edits_kept" || !started {
		t.Errorf("history = %s %q, start %t, %v, want skipped edits_kept with the start", status, reason, started, err)
	}
	if put(recording) {
		t.Error("the stored recording was not removed")
	}
	if after := parts(); after != before {
		t.Errorf("the imports changed the parts:\n%s\n\nwant\n%s", after, before)
	}
}

// A file that stays in the folder is imported again with every scan. It must not
// leave another stored copy each time.
func TestHotfolderStoresMultisportFileOnlyWhenNeeded(t *testing.T) {
	f := newEditWindowFixture(t)
	t.Setenv("HOTFOLDER_MODE", "self-service")
	f.h.Settings = settings.NewSettingsStore(f.h.DB, nil, "local")
	f.h.ImportService = importer.NewService(f.h.DB, f.h.ShadowFS, nil)
	defer f.h.ImportService.Close()
	f.h.ImportService.Stage1Deps = &enrichment.Stage1Deps{Weather: offlineImport{}, Geocoder: offlineImport{}}
	if _, err := f.pool.Exec(t.Context(), "UPDATE users SET import_conflict_strategy='skip' WHERE id=$1", f.userID); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "legs.fit")
	recording := twoLegFIT(t)
	put := func() (kept bool, stored int) {
		t.Helper()
		if err := os.WriteFile(path, recording, 0600); err != nil {
			t.Fatal(err)
		}
		if err := f.h.UploadFromFile(t.Context(), f.userID, path); err != nil {
			t.Fatal(err)
		}
		if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM user_files WHERE user_id = $1`, f.userID).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		_, err := os.Stat(path)
		return err == nil, stored
	}
	if kept, stored := put(); kept || stored != 1 {
		t.Fatalf("first import: file kept = %v, %d stored, want 1", kept, stored)
	}
	for range 2 {
		if kept, stored := put(); !kept || stored != 1 {
			t.Errorf("known recording: file kept = %v, %d stored, want it kept and 1", kept, stored)
		}
	}
}

// twoLegFIT returns a recording with a cycling and a running leg.
func twoLegFIT(t *testing.T) []byte {
	t.Helper()
	fileID := mesgdef.NewFileId(nil)
	fileID.Type, fileID.TimeCreated = typedef.FileActivity, editWindowBase
	msgs := []proto.Message{fileID.ToMesg(nil)}
	for i, legSport := range []typedef.Sport{typedef.SportCycling, typedef.SportRunning} {
		at := editWindowBase.Add(time.Duration(i) * 40 * time.Second)
		for s := range 3 {
			r := mesgdef.NewRecord(nil)
			r.Timestamp, r.Distance = at.Add(time.Duration(s)*15*time.Second), uint32(s*5000)
			msgs = append(msgs, r.ToMesg(nil))
		}
		leg := mesgdef.NewSession(nil)
		leg.Sport, leg.StartTime, leg.Timestamp = legSport, at, at.Add(30*time.Second)
		leg.TotalElapsedTime, leg.TotalTimerTime, leg.TotalDistance = 30000, 30000, 10000
		msgs = append(msgs, leg.ToMesg(nil))
	}
	var buf bytes.Buffer
	if err := encoder.New(&buf, encoder.WithProtocolVersion(proto.V2)).Encode(&proto.FIT{Messages: msgs}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Files that are rejected before they are read still appear in the history.
func TestHotfolderRecordsRejectedSizes(t *testing.T) {
	f := newEditWindowFixture(t)
	t.Setenv("HOTFOLDER_MODE", "self-service")
	f.h.Settings = settings.NewSettingsStore(f.h.DB, nil, "local")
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

func (offlineImport) Reverse(context.Context, *database.DB, string, enrichment.Spot) (*enrichment.GeoResult, error) {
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
	f.h.Settings = settings.NewSettingsStore(f.h.DB, nil, "local")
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
