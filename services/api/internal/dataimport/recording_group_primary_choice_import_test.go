package dataimport

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestRecordingGroupPrimaryChoiceImport verifies how an imported group's
// primary and origin are settled. The membership trigger chooses a primary
// when the members arrive (the primary reference is resolved later); the long
// recording covers more time and is the one the rule chooses, the exported
// primary is the short one.
//   - A user or legacy origin keeps the exported primary.
//   - An automatic origin gets the rule's choice on the target.
//   - An export without the origin column is legacy; an unknown or untrimmed
//     origin is normalized.
//   - An exported primary that was not imported, or no exported primary,
//     leaves the rule's choice with an automatic origin.
func TestRecordingGroupPrimaryChoiceImport(t *testing.T) {
	for _, tc := range []struct {
		name        string
		exported    any // primary_choice in the export; nil = column absent
		primary     string
		wantPrimary string
		wantChoice  string
	}{
		{name: "user choice survives", exported: "user", primary: "short", wantPrimary: "Short recording", wantChoice: "user"},
		{name: "untrimmed user choice is normalized", exported: " User ", primary: "short", wantPrimary: "Short recording", wantChoice: "user"},
		{name: "auto choice is chosen again by the rule", exported: "auto", primary: "short", wantPrimary: "Long recording", wantChoice: "auto"},
		{name: "export without origin is legacy", exported: nil, primary: "short", wantPrimary: "Short recording", wantChoice: "legacy"},
		{name: "unknown origin is legacy", exported: "manual", primary: "short", wantPrimary: "Short recording", wantChoice: "legacy"},
		{name: "unresolved primary becomes auto", exported: "user", primary: "missing", wantPrimary: "Long recording", wantChoice: "auto"},
		{name: "no exported primary becomes auto", exported: "legacy", primary: "", wantPrimary: "Long recording", wantChoice: "auto"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := testDB(t)
			userID := createTestUser(t, pool)

			srcUser := uuid.New().String()
			groupOldID := uuid.New().String()
			longOldID := uuid.New().String()
			shortOldID := uuid.New().String()
			start := time.Date(2026, 5, 9, 6, 0, 0, 0, time.UTC)

			var exportedPrimary any
			switch tc.primary {
			case "short":
				exportedPrimary = shortOldID
			case "missing":
				exportedPrimary = uuid.New().String() // not part of the export
			}
			groupCols := []string{"id", "user_id", "sport_type", "primary_activity_id"}
			groupRow := map[string]any{
				"id":                  groupOldID,
				"user_id":             srcUser,
				"sport_type":          "cycling",
				"primary_activity_id": exportedPrimary,
			}
			if tc.exported != nil {
				groupCols = append(groupCols, "primary_choice")
				groupRow["primary_choice"] = tc.exported
			}

			zipPath := buildExportZip(t, zipBuildOpts{
				columns: map[string][]string{
					"recording_groups":        groupCols,
					"activities":              {"id", "user_id", "title", "sport_type", "started_at", "ended_at", "exclude_from_places", "exclude_from_load"},
					"recording_group_members": {"group_id", "activity_id", "is_fused"},
				},
				activities: []map[string]any{
					{
						"id":                  longOldID,
						"user_id":             srcUser,
						"title":               "Long recording",
						"exclude_from_places": true, "exclude_from_load": false,
						"sport_type": "cycling",
						"started_at": start.Format(time.RFC3339),
						"ended_at":   start.Add(5 * time.Hour).Format(time.RFC3339),
					},
					{
						"id":                  shortOldID,
						"user_id":             srcUser,
						"title":               "Short recording",
						"exclude_from_places": false, "exclude_from_load": true,
						"sport_type": "cycling",
						"started_at": start.Format(time.RFC3339),
						"ended_at":   start.Add(time.Hour).Format(time.RFC3339),
					},
				},
				extraFiles: map[string][]byte{
					"data/recording_groups.json": mustMarshalJSON(t, []map[string]any{groupRow}),
					"data/recording_group_members.json": mustMarshalJSON(t, []map[string]any{
						{"group_id": groupOldID, "activity_id": longOldID, "is_fused": false},
						{"group_id": groupOldID, "activity_id": shortOldID, "is_fused": false},
					}),
				},
			})
			src := openZipSource(t, zipPath)

			if _, err := newEngine(pool).RunImport(context.Background(), ImportInput{
				Source:       src,
				TargetUserID: userID,
			}); err != nil {
				t.Fatalf("RunImport: %v", err)
			}

			var primaryTitle, choice string
			var shortSecondary, longSecondary bool
			if err := pool.QueryRow(context.Background(), `
				SELECT p.title, rg.primary_choice,
				       (SELECT a.is_group_secondary FROM activities a JOIN recording_group_members m ON m.activity_id = a.id
				         WHERE m.group_id = rg.id AND a.title = 'Short recording'),
				       (SELECT a.is_group_secondary FROM activities a JOIN recording_group_members m ON m.activity_id = a.id
				         WHERE m.group_id = rg.id AND a.title = 'Long recording')
				  FROM recording_groups rg
				  JOIN activities p ON p.id = rg.primary_activity_id
				 WHERE rg.user_id = $1`, userID,
			).Scan(&primaryTitle, &choice, &shortSecondary, &longSecondary); err != nil {
				t.Fatalf("load imported group: %v", err)
			}
			if primaryTitle != tc.wantPrimary {
				t.Errorf("imported primary = %q, want %q", primaryTitle, tc.wantPrimary)
			}
			if choice != tc.wantChoice {
				t.Errorf("imported primary_choice = %q, want %q", choice, tc.wantChoice)
			}
			var shortPlaces, longLoad bool
			if err := pool.QueryRow(t.Context(), `
				SELECT bool_or(exclude_from_places) FILTER (WHERE title = 'Short recording'),
				       bool_or(exclude_from_load) FILTER (WHERE title = 'Long recording')
				FROM activities WHERE user_id = $1`, userID).Scan(&shortPlaces, &longLoad); err != nil {
				t.Fatal(err)
			}
			// Only a real change away from the exported automatic primary
			// transfers the short recording's load exclusion.
			wantTransfer := tc.primary == "short" && tc.wantChoice == "auto"
			if shortPlaces || longLoad != wantTransfer {
				t.Errorf("short places exclusion = %v, long load exclusion = %v, want false and %v", shortPlaces, longLoad, wantTransfer)
			}
			wantShortSecondary := tc.wantPrimary != "Short recording"
			if shortSecondary != wantShortSecondary || longSecondary == wantShortSecondary {
				t.Errorf("flags: short secondary = %v, long secondary = %v; want %v, %v",
					shortSecondary, longSecondary, wantShortSecondary, !wantShortSecondary)
			}
		})
	}
}

func TestNormalizeRecordingGroupImportRow(t *testing.T) {
	cols := []targetColumn{{Name: "primary_choice"}}
	for _, tc := range []struct {
		name string
		row  map[string]any
		want any
	}{
		{name: "user", row: map[string]any{"primary_activity_id": "p", "primary_choice": "user"}, want: "user"},
		{name: "auto", row: map[string]any{"primary_activity_id": "p", "primary_choice": "auto"}, want: "auto"},
		{name: "legacy", row: map[string]any{"primary_activity_id": "p", "primary_choice": "legacy"}, want: "legacy"},
		{name: "trimmed and lower-cased", row: map[string]any{"primary_activity_id": "p", "primary_choice": "  AUTO\t"}, want: "auto"},
		{name: "missing", row: map[string]any{"primary_activity_id": "p"}, want: "legacy"},
		{name: "empty", row: map[string]any{"primary_activity_id": "p", "primary_choice": "  "}, want: "legacy"},
		{name: "unknown", row: map[string]any{"primary_activity_id": "p", "primary_choice": "manual"}, want: "legacy"},
		{name: "not a string", row: map[string]any{"primary_activity_id": "p", "primary_choice": 3.0}, want: "legacy"},
		{name: "no primary", row: map[string]any{"primary_activity_id": nil, "primary_choice": "user"}, want: "auto"},
		{name: "blank primary", row: map[string]any{"primary_activity_id": " ", "primary_choice": "legacy"}, want: "auto"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			normalizeRecordingGroupImportRow(tc.row, cols)
			if got := tc.row["primary_choice"]; got != tc.want {
				t.Errorf("primary_choice = %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("target without the column", func(t *testing.T) {
		row := map[string]any{"primary_activity_id": "p", "primary_choice": "manual"}
		normalizeRecordingGroupImportRow(row, nil)
		if got := row["primary_choice"]; got != "manual" {
			t.Errorf("primary_choice = %v, want the row unchanged", got)
		}
	})
}
