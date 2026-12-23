package garmin

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type monitoringHistoryRow struct {
	importType, status, reason string
	size                       int64
	hashed                     bool
}

func readMonitoringHistory(t *testing.T, db *database.DB, userID string) []monitoringHistoryRow {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), `
		SELECT import_type, status, COALESCE(error_msg, ''), COALESCE(file_size_bytes, 0), file_hash IS NOT NULL
		FROM import_log WHERE user_id = $1 ORDER BY created_at`, userID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []monitoringHistoryRow
	for rows.Next() {
		var r monitoringHistoryRow
		if err := rows.Scan(&r.importType, &r.status, &r.reason, &r.size, &r.hashed); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// monitoringTestDB includes the daily aggregate the API creates on startup.
func monitoringTestDB(t *testing.T) *database.DB {
	t.Helper()
	pool := testdb.Open(t)
	if err := EnsureMonitoringDailyCA(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	return &database.DB{Pool: pool}
}

func monitoringExport(t *testing.T, archives ...[][2]string) *DirSource {
	t.Helper()
	dir := t.TempDir()
	zipDir := filepath.Join(dir, "DI_CONNECT", "DI-Connect-Uploaded-Files")
	if err := os.MkdirAll(zipDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, entries := range archives {
		writeActivityTestZip(t, filepath.Join(zipDir, "UploadedFiles_"+string(rune('0'+i))+".zip"), entries)
	}
	return NewDirSource(dir)
}

func monitoringFixture(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("testdata/sample_type32_monitoring_b.fit")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestMonitoringImportKeepsOneHistoryEntryPerArchive(t *testing.T) {
	db := monitoringTestDB(t)
	userID := insertGarminProgressTestUser(t, db)
	fit := monitoringFixture(t)
	src := monitoringExport(t,
		[][2]string{{"a.fit", fit}, {"b.fit", fit}, {"c.fit", fit}},
		[][2]string{{"broken.fit", "not a FIT"}, {"a.fit", fit}},
		[][2]string{{"broken.fit", "not a FIT"}, {"note.txt", "text"}},
	)

	var progress []string
	result, err := (&MonitoringFITImporter{}).Import(context.Background(), ImportParams{
		Source: src, UserID: userID, DB: db,
		OnProgress: func(_, _ int, msg string) { progress = append(progress, msg) }, ShadowFS: &archiveOnly{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Imported != 4 {
		t.Errorf("imported = %d, want 4", result.Imported)
	}
	want := []string{"monitoring file 2 row 1 (fit): invalid format", "monitoring file 3 row 1 (fit): invalid format"}
	if !slices.Equal(result.Errors, want) {
		t.Errorf("errors = %q, want %q", result.Errors, want)
	}
	if len(progress) < 2 || progress[0] != "monitoring: 1/4" || progress[len(progress)-1] != "monitoring: 4/4" {
		t.Errorf("progress = %q, want the first and the last file", progress)
	}

	rows := readMonitoringHistory(t, db, userID)
	if len(rows) != 2 {
		t.Fatalf("history = %+v, want one entry for each archive with sensor files", rows)
	}
	for i, reason := range []string{"", "invalid format"} {
		r := rows[i]
		if r.importType != "monitoring" || r.status != "completed" || r.reason != reason || r.size == 0 || r.hashed {
			t.Errorf("history entry %d = %+v, want completed with reason %q", i, r, reason)
		}
	}
}

func TestMonitoringImportReportsFailedArchive(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	userID := insertGarminProgressTestUser(t, db)
	src := monitoringExport(t, [][2]string{{"a.fit", monitoringFixture(t)}})

	result, err := (&MonitoringFITImporter{}).Import(context.Background(), ImportParams{
		Source: src, UserID: userID, DB: db, ShadowFS: failingHealthStorage{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Imported != 0 || len(result.Errors) != 1 || !strings.HasSuffix(result.Errors[0], "storage quota exceeded") {
		t.Errorf("result = %+v", result)
	}
	rows := readMonitoringHistory(t, db, userID)
	if len(rows) != 1 || rows[0].status != "error" || rows[0].reason != "storage quota exceeded" {
		t.Errorf("history = %+v", rows)
	}
}

// cancelingHealthStorage cancels the import while the first file is stored.
type cancelingHealthStorage struct {
	shadowfs.ShadowFS
	cancel context.CancelFunc
}

func (c cancelingHealthStorage) Put(ctx context.Context, _ shadowfs.FileEntry, _ io.Reader) (shadowfs.FileRecord, error) {
	c.cancel()
	return shadowfs.FileRecord{}, ctx.Err()
}

func TestMonitoringImportClosesHistoryWhenCanceled(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	userID := insertGarminProgressTestUser(t, db)
	fit := monitoringFixture(t)
	src := monitoringExport(t, [][2]string{{"a.fit", fit}, {"b.fit", fit}})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := (&MonitoringFITImporter{}).Import(ctx, ImportParams{
		Source: src, UserID: userID, DB: db, ShadowFS: cancelingHealthStorage{cancel: cancel},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want canceled", err)
	}
	rows := readMonitoringHistory(t, db, userID)
	if len(rows) != 1 || rows[0].status != "error" || rows[0].reason != "canceled" {
		t.Errorf("history = %+v, want one canceled entry", rows)
	}
}

func TestMonitoringHistoryStaysActiveDuringLongArchives(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	ctx := context.Background()
	userID := insertGarminProgressTestUser(t, db)
	run := &monitoringImport{params: ImportParams{UserID: userID, DB: db}}
	var history monitoringArchiveHistory
	history.begin(ctx, run)

	updatedAt := func() (at time.Time) {
		if err := db.Pool.QueryRow(ctx, `SELECT updated_at FROM import_log WHERE user_id = $1`, userID).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	first := updatedAt()
	history.refresh(ctx)
	if !updatedAt().Equal(first) {
		t.Error("entry updated for every file")
	}
	history.touched = time.Now().Add(-monitoringHistoryRefresh)
	history.refresh(ctx)
	if !updatedAt().After(first) {
		t.Error("entry not refreshed after the interval")
	}
}

func TestMonitoringImportKeepsHistoryPerCourse(t *testing.T) {
	db := monitoringTestDB(t)
	userID := insertGarminProgressTestUser(t, db)
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM routes WHERE user_id = $1`, userID)
	})
	src := monitoringExport(t, [][2]string{{"course.fit", string(syntheticCourseFIT(t))}, {"a.fit", monitoringFixture(t)}})

	result, err := (&MonitoringFITImporter{}).Import(context.Background(), ImportParams{Source: src, UserID: userID, DB: db, ShadowFS: &archiveOnly{}})
	if err != nil || result.Imported != 2 || len(result.Errors) != 0 {
		t.Fatalf("import = %+v, %v", result, err)
	}
	rows := readMonitoringHistory(t, db, userID)
	if len(rows) != 2 || rows[0].importType != "route" || rows[0].status != "completed" || !rows[0].hashed || rows[1].importType != "monitoring" {
		t.Errorf("history = %+v, want the course and the archive", rows)
	}
}

func TestMonitoringProgressIsThrottled(t *testing.T) {
	var reports []int
	run := &monitoringImport{total: 100, params: ImportParams{OnProgress: func(current, _ int, _ string) { reports = append(reports, current) }}}
	for range 50 {
		run.progress()
	}
	run.reported = time.Now().Add(-2 * time.Second)
	for range 49 {
		run.progress()
	}
	run.reported = time.Now().Add(time.Hour)
	run.progress()
	if want := []int{1, 51, 100}; !slices.Equal(reports, want) {
		t.Errorf("reports = %v, want %v", reports, want)
	}
}

// Device files are found with and without the enclosing export directory.
func TestMonitoringImportFindsExtractedArchives(t *testing.T) {
	db := monitoringTestDB(t)
	dir := t.TempDir()
	zipDir := filepath.Join(dir, "DI-Connect-Uploaded-Files")
	if err := os.MkdirAll(zipDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeActivityTestZip(t, filepath.Join(zipDir, "UploadedFiles_0.zip"), [][2]string{{"a.fit", monitoringFixture(t)}})
	src := NewDirSource(dir)
	if available, count, err := (&MonitoringFITImporter{}).Detect(src); err != nil || !available || count != 1 {
		t.Errorf("detect: %v, %d, %v", available, count, err)
	}
	result, err := (&MonitoringFITImporter{}).Import(t.Context(), ImportParams{Source: src, UserID: insertGarminProgressTestUser(t, db), DB: db, ShadowFS: &archiveOnly{}})
	if err != nil || result.Imported != 1 || len(result.Errors) > 0 {
		t.Errorf("import: %+v, %v", result, err)
	}
}
