package dataimport

import (
	"testing"

	"github.com/google/uuid"
)

func TestImportActivityTimer(t *testing.T) {
	pool := testDB(t)
	current := currentSchemaMigration(t, pool)
	for _, tc := range []struct {
		name, format string
		version      int
		timer        *int
	}{
		{"old timer source", "fit", 445, nil}, {"old GPS", "gpx", 445, nil}, {"current zero", "tcx", current, new(0)}, {"current missing", "fit", current, nil}, {"recorded", "fit", current, new(1410)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := createTestUser(t, pool)
			src := uuid.NewString()
			row := map[string]any{"id": uuid.NewString(), "user_id": src, "sport_type": "running", "started_at": "2033-06-08T09:30:00Z", "elapsed_time_s": 9810, "original_file_format": tc.format}
			if tc.version == current {
				row["timer_time_s"] = tc.timer
			}
			var cols []string
			for k := range row {
				cols = append(cols, k)
			}
			path := buildExportZip(t, zipBuildOpts{sourceUserID: src, schemaMigration: tc.version, columns: map[string][]string{"activities": cols}, activities: []map[string]any{row}})
			result, err := newEngine(pool).RunImport(t.Context(), ImportInput{Source: openZipSource(t, path), TargetUserID: user})
			if err != nil {
				t.Fatal(err)
			}
			var timer *int
			err = pool.QueryRow(t.Context(), "SELECT timer_time_s FROM activities WHERE user_id=$1", user).Scan(&timer)
			if err != nil || (timer == nil) != (tc.timer == nil) || timer != nil && *timer != *tc.timer {
				t.Fatalf("timer=%v err=%v errors=%v", timer, err, result.Errors)
			}
		})
	}
}

func TestImportSplitTiming(t *testing.T) {
	pool := testDB(t)

	src, first, second, original := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, withFile := range []bool{false, true} {
		user := createTestUser(t, pool)
		edits := []map[string]any{
			{"id": uuid.NewString(), "activity_id": first, "user_id": src, "edit_type": "split", "edit_data": map[string]any{"part": 1, "new_activity_id": second}},
			{"id": uuid.NewString(), "activity_id": second, "user_id": src, "edit_type": "split", "edit_data": map[string]any{"part": 2, "original_activity_id": first, "source_activity_id": first, "source_file_id": original, "source_hash": "abc"}},
		}
		extra := map[string][]byte{"data/activity_edits.json": mustMarshalJSON(t, edits)}
		if withFile {
			extra["data/user_files.json"] = mustMarshalJSON(t, []map[string]any{{"id": original, "file_type": "original", "content_type": "application/octet-stream", "file_name": "section.fit", "size_bytes": 5, "status": "active"}})
			extra["files/original/section.fit"] = []byte("hello")
		}
		path := buildExportZip(t, zipBuildOpts{sourceUserID: src, schemaMigration: currentSchemaMigration(t, pool), columns: map[string][]string{
			"activities":     {"id", "user_id", "title", "sport_type", "started_at", "file_id", "import_pending_hash"},
			"activity_edits": {"id", "user_id", "activity_id", "edit_type", "edit_data"}},
			activities: []map[string]any{
				{"id": first, "user_id": src, "title": "Source", "sport_type": "cycling", "started_at": "2033-06-08T09:30:00Z", "file_id": original},
				{"id": second, "user_id": src, "title": "Part", "sport_type": "cycling", "started_at": "2033-06-08T09:40:00Z", "import_pending_hash": "abc"},
			}, extraFiles: extra})
		engine := &Engine{DB: pool, ShadowFS: newDBMockShadowFS(pool)}
		result, err := engine.RunImport(t.Context(), ImportInput{Source: openZipSource(t, path), TargetUserID: user})
		if err != nil {
			t.Fatal(err)
		}
		var ok bool
		err = pool.QueryRow(t.Context(), `SELECT b.import_pending_hash='abc'
    AND e1.edit_data->>'new_activity_id'=b.id::text
    AND e2.edit_data->>'original_activity_id'=a.id::text
    AND e2.edit_data->>'source_activity_id'=a.id::text
    AND e2.edit_data->>'source_file_id'=COALESCE(a.file_id::text,'')
    AND (a.file_id IS NOT NULL)=$2
  FROM activities a JOIN activities b ON b.user_id=a.user_id
  JOIN activity_edits e1 ON e1.activity_id=a.id JOIN activity_edits e2 ON e2.activity_id=b.id
  WHERE a.user_id=$1 AND a.title='Source' AND b.title='Part'`, user, withFile).Scan(&ok)
		if err != nil || !ok {
			t.Errorf("restored split links with file=%t: %v errors=%v", withFile, err, result.Errors)
		}
	}
}
