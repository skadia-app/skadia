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
