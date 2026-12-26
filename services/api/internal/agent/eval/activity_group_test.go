package eval

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestActivityLeadingGroup(t *testing.T) {
	pool := testdb.Open(t)
	seed := testdb.SeedOutings(t, pool)
	runtime := productionRuntime(newFixtureRegistry(), agent.DefaultAccessSettings())
	runtime.Deps.Readonly = testdb.OpenReadonly(t)
	for _, tc := range []struct {
		group string
		sizes map[int]int
	}{
		{"sport", map[int]int{1000: 5, 500: 5, 400: 3, 200: 0}},
		{"sport_tuple", map[int]int{1000: 5, 500: 3, 400: 2, 200: 0}},
	} {
		args := `{"group_by":"` + tc.group + `","metric":"avg_heart_rate","all_history":true}`
		views := activityViews(t, runtime, seed.UserID, "aggregate_stats", args)
		checkActivityPrefixes(t, views, "data", 5, tc.sizes, map[string]any{"all_history": true})
		all := views[10000].Data["data"].([]any)
		for i, period := range []string{"running", "cycling", "swimming", "alpine_skiing", "multisport"} {
			row := all[i].(map[string]any)
			if row["period"] != period || i == 0 && (row["value"] != 155.0 || row["activity_count"] != 3.0) {
				t.Error(all)
			}
		}
		filters := `"date_from":"2026-01-01","date_to":"2026-12-31","is_indoor":false`
		if tc.group == "sport" {
			filters += `,"min_distance_km":0,"is_commute":false,"is_electric":false,"is_virtual":false`
		}
		narrow, _ := activityReply(t, runtime, seed.UserID, "aggregate_stats", `{"group_by":"`+tc.group+`","metric":"avg_heart_rate",`+filters+`}`, 2)
		var one struct {
			agent.ResultStatus
			Data struct{ Data []any }
		}
		if err := json.Unmarshal([]byte(narrow), &one); err != nil || !one.DetailsLimited || !reflect.DeepEqual(one.Data.Data, all[:1]) {
			t.Errorf("expected only the leading group: %s", narrow)
		}
	}
}
