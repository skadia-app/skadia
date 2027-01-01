package tools

import (
	"encoding/json"
	"fmt"
	"maps"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The sums, series, comparisons and records of the assistant count a multisport
// activity once, like the statistics of the app, with the rights of its
// restricted database login. The activities are those of testdb.SeedOutings.
func TestAssistantCountsOutings(t *testing.T) {
	pool := testdb.Open(t)
	seed := testdb.SeedOutings(t, pool)
	deps := &Deps{Readonly: testdb.OpenReadonly(t)}
	names := map[string]string{}
	for name, id := range seed.Activities {
		names[id] = name
	}
	if _, err := pool.Exec(t.Context(), `UPDATE activities SET title = $2 WHERE id = $1`, seed.Activities["triathlon run"], "Hot run"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE activities SET sub_type = 'road' WHERE id = $1`, seed.Activities["triathlon bike"]); err != nil {
		t.Fatal(err)
	}
	// The change between two disciplines has the highest values of all.
	if _, err := pool.Exec(t.Context(), `UPDATE activities a SET avg_heart_rate = v.heart_rate, max_heart_rate = v.heart_rate + 10, avg_speed_ms = v.speed, avg_power_w = v.power
		FROM (VALUES ($1::uuid, 190, 20.0, 900), ($2::uuid, 145, 10.0, 200), ($3::uuid, 130, 5.0, 100)) v(id, heart_rate, speed, power) WHERE a.id = v.id`,
		seed.Activities["triathlon change 1"], seed.Activities["triathlon bike"], seed.Activities["ride"]); err != nil {
		t.Fatal(err)
	}
	call := func(tool, args, user string) map[string]any {
		t.Helper()
		for _, candidate := range ActivityTools() {
			if candidate.Name != tool {
				continue
			}
			result, err := candidate.ExecuteRead(t.Context(), deps, user, json.RawMessage(args))
			if err != nil {
				t.Fatalf("%s %s: %v", tool, args, err)
			}
			return result.(map[string]any)
		}
		t.Fatalf("no tool %s", tool)
		return nil
	}
	number := func(value any) string {
		// As the model receives it.
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var decoded *float64
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded == nil {
			return "-"
		}
		return fmt.Sprintf("%.4g", *decoded)
	}

	for _, tt := range []struct {
		args, value string
		count       int
	}{
		{`"metric":"count"`, "7", 7},
		{`"metric":"total_distance"`, "176", 7},
		{`"metric":"total_duration"`, "10.52", 7}, // 37,860 s with the gaps between the legs
		{`"metric":"total_elevation"`, "1340", 7},
		{`"metric":"avg_distance"`, "25.14", 7},
		{`"metric":"avg_heart_rate"`, "142.5", 7}, // of the ride and the counted legs of the triathlons
		{`"metric":"avg_speed"`, "27", 7},
		{`"metric":"avg_power"`, "150", 7},
		{`"metric":"avg_heart_rate","sport_type":"transition"`, "140", 3},
		{`"metric":"avg_heart_rate","sport_type":"running"`, "155", 3},
		{`"metric":"total_distance","sport_type":"running"`, "30", 3},
		{`"metric":"total_duration","sport_type":"running"`, "2.194", 3},
		{`"metric":"avg_distance","sport_type":"running"`, "10", 3},
		{`"metric":"total_distance","sport_type":"multisport"`, "109", 4},
		{`"metric":"total_distance","sub_type":"road"`, "40", 1},
		{`"metric":"total_distance","sport_type":"cycling","sub_type":""`, "75", 3},
		{`"metric":"total_distance","min_distance_km":50`, "52", 1},
		{`"metric":"total_distance","min_distance_km":50,"sport_type":"cycling"`, "0", 0},
		{`"metric":"total_distance","max_distance_km":20,"sport_type":"running"`, "30", 3},
		{`"metric":"total_distance","tag_name":"BRICK"`, "52", 1},
		{`"metric":"total_distance","title_search":"hot"`, "52", 1},
		{`"metric":"total_distance","gear_id":"` + seed.Bike + `"`, "70", 2},
		{`"metric":"total_distance","gear_id":"` + seed.Shoes + `"`, "42", 2},
		{`"metric":"total_distance","is_electric":true`, "20", 1},
		{`"metric":"total_distance","is_electric":false,"sport_type":"cycling"`, "95", 3},
		{`"metric":"total_distance","is_commute":true`, "30", 1},
		{`"metric":"total_distance","country_codes":["ch"]`, "82", 2},
		{`"metric":"total_distance","date_from":"2026-02-01","date_to":"2026-02-28"`, "12", 1},
	} {
		// The last of two equal keys applies.
		args := `{"date_from":"2026-01-01",` + tt.args + `}`
		rows := call("aggregate_stats", args, seed.UserID)["data"].([]map[string]any)
		if len(rows) != 1 || number(rows[0]["value"]) != tt.value || rows[0]["activity_count"] != int64(tt.count) {
			t.Errorf("%s = %v, want %s of %d activities", tt.args, rows, tt.value, tt.count)
		}
	}

	for _, tt := range []struct {
		tool, args, user string
		want             map[string]string
	}{
		{"aggregate_stats", `{"all_history":true,"metric":"count","group_by":"sport"}`, seed.UserID,
			map[string]string{"cycling": "4", "running": "3", "swimming": "2", "alpine_skiing": "1", "multisport": "1"}},
		{"aggregate_stats", `{"all_history":true,"metric":"total_distance","group_by":"sport"}`, seed.OtherID,
			map[string]string{"cycling": "47", "running": "10", "swimming": "2"}},
		{"aggregate_stats", `{"all_history":true,"metric":"avg_distance","group_by":"sport_tuple","sport_type":"cycling"}`, seed.UserID,
			map[string]string{"cycling": "25", "cycling/road": "40"}},
		{"aggregate_stats", `{"all_history":true,"metric":"total_distance","group_by":"month"}`, seed.UserID,
			map[string]string{"2026-01-01": "52", "2026-02-01": "12", "2026-03-01": "60", "2026-04-01": "27", "2026-05-01": "25"}},
		{"aggregate_time_series", `{"date_from":"2026-01-01","metric":"total_duration","bucket":"month"}`, seed.UserID,
			map[string]string{"2026-01-01": "2.778", "2026-02-01": "2", "2026-03-01": "2.672", "2026-04-01": "2.067", "2026-05-01": "1"}},
		{"aggregate_stats", `{"all_history":true,"metric":"avg_heart_rate","group_by":"sport"}`, seed.UserID,
			map[string]string{"cycling": "137.5", "running": "155", "swimming": "135", "alpine_skiing": "-", "multisport": "-"}},
		{"aggregate_stats", `{"all_history":true,"metric":"avg_heart_rate","group_by":"month"}`, seed.UserID,
			map[string]string{"2026-01-01": "145", "2026-02-01": "-", "2026-03-01": "130", "2026-04-01": "145", "2026-05-01": "-"}},
		{"aggregate_time_series", `{"date_from":"2026-01-01","metric":"avg_heart_rate","bucket":"month"}`, seed.UserID,
			map[string]string{"2026-01-01": "145", "2026-02-01": "-", "2026-03-01": "130", "2026-04-01": "145", "2026-05-01": "-"}},
		{"aggregate_time_series", `{"date_from":"2026-01-01","metric":"avg_heart_rate","bucket":"month","sport_type":"running"}`, seed.UserID,
			map[string]string{"2026-01-01": "155", "2026-03-01": "-", "2026-04-01": "155"}},
		{"aggregate_time_series", `{"date_from":"2026-01-01","metric":"count","bucket":"year"}`, seed.OtherID,
			map[string]string{"2026-01-01": "2"}},
	} {
		got := map[string]string{}
		for _, row := range call(tt.tool, tt.args, tt.user)["data"].([]map[string]any) {
			got[dateString(row["period"])] = number(row["value"])
		}
		if !maps.Equal(got, tt.want) {
			t.Errorf("%s %s = %v, want %v", tt.tool, tt.args, got, tt.want)
		}
	}

	// The first period ends on the day on which the triathlon began; its last
	// legs are on the next one.
	compared := call("compare_periods", `{"period1_start":"2026-01-01","period1_end":"2026-01-31","period2_start":"2026-02-01","period2_end":"2026-04-30"}`, seed.UserID)
	for period, want := range map[string]map[string]any{
		"period1": {"range": "2026-01-01 - 2026-01-31", "count": int64(1), "total_distance_km": 52.0, "total_duration_s": int64(10000), "avg_heart_rate": 145.0, "total_elevation_m": 450.0},
		"period2": {"range": "2026-02-01 - 2026-04-30", "count": int64(5), "total_distance_km": 99.0, "total_distance_km_with_lifts": 107.0, "total_duration_s": int64(24260), "avg_heart_rate": 140.0, "total_elevation_m": 690.0, "total_elevation_m_with_lifts": 1590.0},
	} {
		if got := compared[period].(map[string]any); !maps.Equal(got, want) {
			t.Errorf("%s = %v, want %v", period, got, want)
		}
	}

	for _, tt := range []struct {
		args, user string
		want       []string
	}{
		{`{"date_from":"2026-01-01","limit":3}`, seed.UserID, []string{"triathlon bike", "ride", "merged"}},
		{`{"date_from":"2026-01-01","max_distance_km":20,"limit":2}`, seed.UserID, []string{"duathlon bike", "multisport"}}, // 20 km of skiing with 8 km on lifts
		{`{"date_from":"2026-01-01","record_type":"longest_duration","sport_type":"running","limit":1}`, seed.UserID, []string{"partial run"}},
		{`{"date_from":"2026-01-01","record_type":"highest_hr","limit":2}`, seed.UserID, []string{"triathlon bike", "ride"}},
		{`{"date_from":"2026-01-01","record_type":"highest_avg_speed","limit":1}`, seed.UserID, []string{"triathlon bike"}},
		{`{"date_from":"2026-01-01","record_type":"highest_avg_power","limit":1}`, seed.UserID, []string{"triathlon bike"}},
		{`{"date_from":"2026-01-01","record_type":"highest_hr","sport_type":"transition","limit":1}`, seed.UserID, []string{"triathlon change 1"}},
		{`{"date_from":"2026-01-01","max_distance_km":0.5,"record_type":"highest_hr"}`, seed.UserID, nil}, // only the changes are that short
		{`{"date_from":"2026-01-01","limit":2}`, seed.OtherID, []string{"other triathlon bike", "other triathlon run"}},
	} {
		var got []string
		for _, record := range call("query_records", tt.args, tt.user)["records"].([]map[string]any) {
			got = append(got, names[record["id"].(string)])
		}
		if fmt.Sprint(got) != fmt.Sprint(tt.want) {
			t.Errorf("records %s = %v, want %v", tt.args, got, tt.want)
		}
	}
}
