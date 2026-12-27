package importutil

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

type fakeOriginalFiles struct {
	content map[string][]byte // file_id -> bytes
	onGet   map[string]func() // file_id -> hook run before returning the file
}

func (f *fakeOriginalFiles) Get(_ context.Context, _ string, fileID string) (io.ReadCloser, error) {
	if hook := f.onGet[fileID]; hook != nil {
		hook()
	}
	b, ok := f.content[fileID]
	if !ok {
		return nil, errors.New("not found")
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

type formatRepairFixture struct {
	pool       *pgxpool.Pool
	files      *fakeOriginalFiles
	activities int // start-time counter, unique per inserted activity
}

func newFormatRepairFixture(t *testing.T) *formatRepairFixture {
	t.Helper()
	return &formatRepairFixture{
		pool:  testdb.Open(t),
		files: &fakeOriginalFiles{content: map[string][]byte{}, onGet: map[string]func(){}},
	}
}

func (f *formatRepairFixture) addUser(t *testing.T, ctx context.Context) string {
	t.Helper()
	username := "format-repair-" + uuid.NewString()
	var userID string
	if err := f.pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test')
		RETURNING id`, username, username+"@example.test").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return userID
}

func (f *formatRepairFixture) addFile(t *testing.T, ctx context.Context, userID string, content []byte) string {
	t.Helper()
	var fileID string
	if err := f.pool.QueryRow(ctx, `
		INSERT INTO user_files (user_id, file_type, storage_backend, storage_path, content_type, file_name, size_bytes)
		VALUES ($1, 'activity', 's3', $2, 'application/octet-stream', 'synthetic.bin', 64)
		RETURNING id`, userID, userID+"/activities/"+uuid.NewString()).Scan(&fileID); err != nil {
		t.Fatalf("insert user_files: %v", err)
	}
	if content != nil {
		f.files.content[fileID] = content
	}
	return fileID
}

// addActivity inserts an activity of userID labeled with format whose stored
// original holds content. A nil content registers a file without readable
// bytes.
func (f *formatRepairFixture) addActivity(t *testing.T, ctx context.Context, userID, format string, content []byte) (activityID, fileID string) {
	t.Helper()
	fileID = f.addFile(t, ctx, userID, content)
	f.activities++
	start := time.Date(2026, 5, 3, 8, 0, 0, 0, time.UTC).Add(time.Duration(f.activities) * time.Hour)
	if err := f.pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, file_hash, file_id, original_file_format, original_filename)
		VALUES ($1, 'cycling', $2, $3, $4, $5, $6, 'synthetic.bin')
		RETURNING id`, userID, start, start.Add(time.Minute), "hash-"+uuid.NewString(), fileID, format).Scan(&activityID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return activityID, fileID
}

func (f *formatRepairFixture) format(t *testing.T, ctx context.Context, activityID string) string {
	t.Helper()
	var format string
	if err := f.pool.QueryRow(ctx, `SELECT original_file_format FROM activities WHERE id = $1`, activityID).Scan(&format); err != nil {
		t.Fatalf("read format: %v", err)
	}
	return format
}

func TestRepairActivityFileFormats_RelabelsToDetectedContent(t *testing.T) {
	ctx := context.Background()
	f := newFormatRepairFixture(t)
	user := f.addUser(t, ctx)
	other := f.addUser(t, ctx)

	// A sidecar larger than the 1 KiB track probe must still be recognised.
	largeSidecar := `{"schema_version":1,"file_format":"strava_csv","description":"` + strings.Repeat("x", 3000) + `"}`

	gpxOnFIT, _ := f.addActivity(t, ctx, user, "gpx", syntheticFITHeader())
	tcxOnFIT, _ := f.addActivity(t, ctx, user, "tcx", syntheticFIT12Header())
	csvOnFIT, _ := f.addActivity(t, ctx, user, "strava_csv", syntheticFITHeader())
	gpxOnTCX, _ := f.addActivity(t, ctx, user, "gpx", []byte(syntheticTCX))
	fitOnSidecar, _ := f.addActivity(t, ctx, user, "fit", []byte(largeSidecar))
	realGPX, _ := f.addActivity(t, ctx, user, "gpx", []byte(syntheticGPX))
	realManual, _ := f.addActivity(t, ctx, user, "manual", []byte(syntheticManualSidecar))
	emptyCSV, _ := f.addActivity(t, ctx, user, "strava_csv", []byte{})
	unreadable, _ := f.addActivity(t, ctx, user, "gpx", nil)
	otherUsers, _ := f.addActivity(t, ctx, other, "gpx", syntheticFITHeader())

	// Dry run reports but writes nothing.
	stats, err := RepairActivityFileFormats(ctx, f.pool, f.files, user, true)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if stats.Checked != 8 || stats.Repaired != 5 || stats.Errors != 1 {
		t.Fatalf("dry run stats = %+v, want Checked=8 Repaired=5 Errors=1", stats)
	}
	if got := f.format(t, ctx, gpxOnFIT); got != "gpx" {
		t.Fatalf("dry run changed format to %q", got)
	}

	stats, err = RepairActivityFileFormats(ctx, f.pool, f.files, user, false)
	if err != nil {
		t.Fatalf("repair: %v", err)
	}
	if stats.Checked != 8 || stats.Repaired != 5 || stats.Errors != 1 {
		t.Fatalf("repair stats = %+v, want Checked=8 Repaired=5 Errors=1", stats)
	}
	wantRelabels := map[string]int{"gpx->fit": 1, "tcx->fit": 1, "strava_csv->fit": 1, "gpx->tcx": 1, "fit->strava_csv": 1}
	for k, v := range wantRelabels {
		if stats.Relabels[k] != v {
			t.Errorf("Relabels[%s] = %d, want %d (all: %v)", k, stats.Relabels[k], v, stats.Relabels)
		}
	}
	want := map[string]string{
		gpxOnFIT:     "fit",
		tcxOnFIT:     "fit",
		csvOnFIT:     "fit",
		gpxOnTCX:     "tcx",
		fitOnSidecar: "strava_csv",
		realGPX:      "gpx",
		realManual:   "manual",
		emptyCSV:     "strava_csv",
		unreadable:   "gpx",
		otherUsers:   "gpx", // outside the -user scope
	}
	for id, wantFormat := range want {
		if got := f.format(t, ctx, id); got != wantFormat {
			t.Errorf("activity %s format = %q, want %q", id, got, wantFormat)
		}
	}

	// Second run is a no-op.
	stats, err = RepairActivityFileFormats(ctx, f.pool, f.files, user, false)
	if err != nil {
		t.Fatalf("second repair: %v", err)
	}
	if stats.Repaired != 0 || stats.Checked != 8 {
		t.Fatalf("second run stats = %+v, want Repaired=0 Checked=8", stats)
	}
}

// TestRepairActivityFileFormats_SkipsActivityChangedAfterRead relinks the
// activity to another file while its original is being read: the update must
// not apply the stale detection.
func TestRepairActivityFileFormats_SkipsActivityChangedAfterRead(t *testing.T) {
	ctx := context.Background()
	f := newFormatRepairFixture(t)
	user := f.addUser(t, ctx)

	activityID, fileID := f.addActivity(t, ctx, user, "gpx", syntheticFITHeader())
	replacement := f.addFile(t, ctx, user, []byte(syntheticGPX))
	f.files.onGet[fileID] = func() {
		if _, err := f.pool.Exec(ctx, `UPDATE activities SET file_id = $2 WHERE id = $1`, activityID, replacement); err != nil {
			t.Errorf("relink during read: %v", err)
		}
	}

	stats, err := RepairActivityFileFormats(ctx, f.pool, f.files, user, false)
	if err != nil {
		t.Fatalf("repair: %v", err)
	}
	if stats.Checked != 1 || stats.Repaired != 0 {
		t.Fatalf("stats = %+v, want Checked=1 Repaired=0", stats)
	}
	if got := f.format(t, ctx, activityID); got != "gpx" {
		t.Fatalf("format = %q, want gpx (relinked activity must not be relabeled)", got)
	}
}

func TestRepairActivityFileFormatsSkipsClaimed(t *testing.T) {
	f := newFormatRepairFixture(t)
	user := f.addUser(t, t.Context())
	activity, _ := f.addActivity(t, t.Context(), user, "gpx", syntheticFITHeader())
	if _, err := f.pool.Exec(t.Context(), `UPDATE users SET is_active=false,deleted_at=now(),purge_started_at=now() WHERE id=$1`, user); err != nil {
		t.Fatal(err)
	}
	stats, err := RepairActivityFileFormats(t.Context(), f.pool, f.files, user, false)
	if err != nil || stats.Checked != 0 || stats.Errors != 0 || f.format(t, t.Context(), activity) != "gpx" {
		t.Fatalf("claimed account checked: %+v, %v", stats, err)
	}
}
