package dataimport

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// Exports of earlier versions contain columns that segments no longer has.
func TestImportSkipsRemovedSegmentColumns(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	name := "legacy columns " + uuid.NewString()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM segments WHERE name = $1", name)
	})

	source := uuid.NewString()
	src := openZipSource(t, buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"segments": {
				"id", "created_by", "name", "sport_group", "segment_type",
				"source_activity_publish_confirmed_at",
				"source_activity_publish_confirmed_by",
				"source_activity_publish_confirmed_segment_version_id",
			},
		},
		segments: []map[string]any{{
			"id": uuid.NewString(), "created_by": source, "name": name, "sport_group": "running", "segment_type": "standard",
			"source_activity_publish_confirmed_at":                 "2025-06-01T12:00:00Z",
			"source_activity_publish_confirmed_by":                 source,
			"source_activity_publish_confirmed_segment_version_id": uuid.NewString(),
		}},
	}))
	if _, err := newEngine(pool).RunImport(context.Background(), ImportInput{Source: src, TargetUserID: userID}); err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	var imported int
	if err := pool.QueryRow(context.Background(),
		"SELECT COUNT(*) FROM segments WHERE name = $1 AND created_by = $2", name, userID).Scan(&imported); err != nil {
		t.Fatalf("count segments: %v", err)
	}
	if imported != 1 {
		t.Errorf("imported segments = %d, want 1", imported)
	}
}
