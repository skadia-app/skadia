package dataimport

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestLegacyRecordingGroupSports(t *testing.T) {
	for _, manual := range []bool{false, true} {
		t.Run(map[bool]string{true: "chosen", false: "copied"}[manual], func(t *testing.T) {
			pool := testDB(t)
			user := createTestUser(t, pool)
			old, group := uuid.NewString(), uuid.NewString()
			var activities, members []map[string]any
			for i := range 2 {
				id := uuid.NewString()
				activities = append(activities, map[string]any{"id": id, "user_id": old, "sport_type": "cycling", "sport_type_is_manual": manual, "started_at": time.Date(2026, 1, 1, i, 0, 0, 0, time.UTC).Format(time.RFC3339)})
				members = append(members, map[string]any{"group_id": group, "activity_id": id})
			}
			source := openZipSource(t, buildExportZip(t, zipBuildOpts{
				columns: map[string][]string{
					"activities":              {"id", "user_id", "sport_type", "sport_type_is_manual", "started_at"},
					"recording_groups":        {"id", "user_id", "sport_type"},
					"recording_group_members": {"group_id", "activity_id"},
				}, activities: activities, extraFiles: map[string][]byte{
					"data/recording_groups.json":        mustMarshalJSON(t, []map[string]any{{"id": group, "user_id": old, "sport_type": "cycling"}}),
					"data/recording_group_members.json": mustMarshalJSON(t, members),
				},
			}))
			result, err := newEngine(pool).RunImport(t.Context(), ImportInput{Source: source, TargetUserID: user})
			if err != nil || len(result.Errors) > 0 {
				t.Fatalf("restore: %v, %v", result, err)
			}
			var valid bool
			err = pool.QueryRow(t.Context(), `SELECT count(*)=2 AND bool_and(CASE WHEN $2 THEN
         sport_choice='chosen' AND sport_type='cycling' AND sport_sync='matched'
            AND sport_baseline IS NOT DISTINCT FROM '["cycling",null,false,false]'::jsonb
         ELSE sport_choice='auto' AND sport_type IS NULL AND sport_sync='new' AND sport_baseline IS NULL END)
      FROM recording_groups g JOIN recording_group_members m ON g.id=m.group_id WHERE user_id=$1`, user, manual).Scan(&valid)
			if err != nil || !valid {
				t.Fatalf("legacy sport classification: %v, %v", valid, err)
			}
		})
	}
}
