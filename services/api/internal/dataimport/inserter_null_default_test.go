package dataimport

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

func TestNullFallsBackToDefault(t *testing.T) {
	cols := []targetColumn{
		{Name: "is_indoor", UDTName: "bool", IsNullable: false, HasDefault: true},
		{Name: "hide_map", UDTName: "bool", IsNullable: true, HasDefault: true},
		{Name: "is_round_trip", UDTName: "bool", IsNullable: false, HasDefault: false},
		{Name: "title", UDTName: "text", IsNullable: false, HasDefault: true},
	}
	cases := []struct {
		table, col string
		want       bool
	}{
		{"activities", "is_indoor", true},
		{"activities", "hide_map", false},      // still nullable: NULL is valid
		{"activities", "is_round_trip", false}, // no default to fall back to
		{"activities", "title", false},         // not on the explicit list
		{"activities", "missing", false},       // not in target metadata
		{"segment_versions", "is_indoor", false},
	}
	for _, tc := range cases {
		if got := nullFallsBackToDefault(tc.table, tc.col, cols); got != tc.want {
			t.Errorf("nullFallsBackToDefault(%s, %s) = %v, want %v", tc.table, tc.col, got, tc.want)
		}
	}
}

// TestImportActivityWithNullFlags imports activities from an older export that
// carries explicit NULLs for flags that are now NOT NULL. The rows must import
// with the column defaults instead of failing (which would drop the activity
// and its children).
func TestImportActivityWithNullFlags(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	if err := automation.EnsureSystemArtifacts(context.Background(), &database.DB{Pool: pool}, userID); err != nil {
		t.Fatalf("EnsureSystemArtifacts: %v", err)
	}
	srcUser := uuid.New().String()
	startedAt := time.Date(2024, 5, 7, 10, 0, 0, 0, time.UTC)

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"activities": {"id", "user_id", "title", "sport_type", "started_at", "tags", "is_indoor", "hide_map", "is_round_trip"},
		},
		activities: []map[string]any{
			{
				"id":            uuid.New().String(),
				"user_id":       srcUser,
				"title":         "Null Flags Plain",
				"sport_type":    "running",
				"started_at":    startedAt.Format(time.RFC3339),
				"tags":          nil,
				"is_indoor":     nil,
				"hide_map":      nil,
				"is_round_trip": nil,
			},
			{
				"id":            uuid.New().String(),
				"user_id":       srcUser,
				"title":         "Null Flags Indoor",
				"sport_type":    "running",
				"started_at":    startedAt.Add(time.Hour).Format(time.RFC3339),
				"tags":          []any{"Indoor"},
				"is_indoor":     nil,
				"hide_map":      nil,
				"is_round_trip": nil,
			},
		},
	})
	src := openZipSource(t, zipPath)

	result, err := newEngine(pool).RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	if len(result.Errors) > 0 {
		t.Fatalf("RunImport errors: %+v", result.Errors)
	}

	want := map[string]bool{"Null Flags Plain": false, "Null Flags Indoor": true}
	for title, wantIndoor := range want {
		var isIndoor, hideMap, isRoundTrip bool
		if err := pool.QueryRow(context.Background(), `
			SELECT is_indoor, hide_map, is_round_trip
			FROM activities WHERE user_id = $1 AND title = $2
		`, userID, title).Scan(&isIndoor, &hideMap, &isRoundTrip); err != nil {
			t.Fatalf("select %q: %v", title, err)
		}
		if isIndoor != wantIndoor || hideMap || isRoundTrip {
			t.Fatalf("%q flags = (indoor=%v, hide_map=%v, round_trip=%v), want (%v, false, false)",
				title, isIndoor, hideMap, isRoundTrip, wantIndoor)
		}
	}
}
