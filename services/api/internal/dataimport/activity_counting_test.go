package dataimport

import (
	"slices"
	"testing"

	"github.com/google/uuid"
)

func TestImportActivityCounting(t *testing.T) {
	pool := testDB(t)
	src, user := uuid.NewString(), createTestUser(t, pool)
	stats, records, mixed := uuid.NewString(), uuid.NewString(), uuid.NewString()
	path := buildExportZip(t, zipBuildOpts{
		sourceUserID: src,
		columns: map[string][]string{
			"activities":             {"id", "user_id", "title", "sport_type", "started_at", "exclude_from_stats", "exclude_from_heatmap"},
			"best_effort_exclusions": {"user_id", "activity_id", "category"},
		},
		activities: []map[string]any{
			{"id": stats, "user_id": src, "title": "Stats", "sport_type": "running", "started_at": "2033-06-08T09:30:00Z",
				"exclude_from_stats": true, "exclude_from_heatmap": false},
			{"id": records, "user_id": src, "title": "Records", "sport_type": "running", "started_at": "2033-06-09T09:30:00Z",
				"exclude_from_stats": false, "exclude_from_heatmap": true},
			// A transitional export may still contain the obsolete flag.
			{"id": mixed, "user_id": src, "title": "Mixed", "sport_type": "running", "started_at": "2033-06-10T09:30:00Z",
				"exclude_from_stats": true, "exclude_from_totals": false, "exclude_from_load": true, "exclude_from_records": false,
				"exclude_from_segments": true, "exclude_from_places": false, "exclude_from_heatmap": false, "exclude_from_gear": true,
				"manual_fields": []string{"exclude_from_load", "hide_map"}},
		},
		extraFiles: map[string][]byte{
			"data/best_effort_exclusions.json": mustMarshalJSON(t, []map[string]any{
				{"user_id": src, "activity_id": records, "category": "__all__"},
				{"user_id": src, "activity_id": records, "category": "5km"},
				{"user_id": uuid.NewString(), "activity_id": mixed, "category": "__all__"},
			}),
		},
	})
	result, err := newEngine(pool).RunImport(t.Context(), ImportInput{Source: openZipSource(t, path), TargetUserID: user})
	if err != nil {
		t.Fatal(err)
	}
	if result.EntitiesFailed != 0 {
		t.Fatalf("restore errors: %v", result.Errors)
	}

	for title, want := range map[string][]bool{
		"Stats":   {true, true, true, true, true, false, false},
		"Records": {false, false, true, false, false, true, false},
		"Mixed":   {false, true, false, true, false, false, true},
	} {
		var got []bool
		if err := pool.QueryRow(t.Context(), `
			SELECT ARRAY[exclude_from_totals, exclude_from_load, exclude_from_records, exclude_from_segments,
			             exclude_from_places, exclude_from_heatmap, exclude_from_gear]
			FROM activities WHERE user_id = $1 AND title = $2`, user, title).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s exclusions = %v, want %v", title, got, want)
		}
	}
	for title, want := range map[string][]string{
		"Stats": {"unknown_visibility"},
		"Mixed": {"exclude_from_load", "hide_map"},
	} {
		var got []string
		if err := pool.QueryRow(t.Context(), `SELECT manual_fields FROM activities WHERE user_id = $1 AND title = $2`, user, title).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s set by hand = %v, want %v", title, got, want)
		}
	}
	var categories []string
	if err := pool.QueryRow(t.Context(), `
		SELECT ARRAY(SELECT category FROM best_effort_exclusions WHERE user_id = $1)`, user).Scan(&categories); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(categories, []string{"5km"}) {
		t.Errorf("restored categories = %v, want only 5km", categories)
	}
}
