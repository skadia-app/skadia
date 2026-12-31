package tools

import (
	"encoding/json"
	"fmt"
	"testing"
)

func checkLiftPair(t *testing.T, row map[string]any, field string, net, recorded float64) {
	t.Helper()
	checkMetricNumber(t, row[field], net)
	raw, ok := row[field+"_with_lifts"]
	if net == recorded {
		if ok {
			t.Errorf("unexpected %s_with_lifts: %v", field, row)
		}
	} else {
		checkMetricNumber(t, raw, recorded)
	}
}

func TestActivityLiftValues(t *testing.T) {
	f := newActivityFixture(t)
	id := insertActivityToolActivity(t, f.pool, f.userID, "Snow")
	f.exec(t, `UPDATE activities SET sport_type='alpine_skiing',distance_m=40000,elevation_gain_m=2100,elevation_loss_m=2200,
 lift_distance_m=8000,lift_ascent_m=1900,lift_descent_m=100 WHERE id=$1`, id)
	for _, tc := range []struct {
		name, key, distance, gain, args string
		scale                           float64
	}{
		{"query_activities", "activities", "km", "elevation_m", `{"min_distance_km":35}`, 1},
		{"query_records", "records", "km", "elevation_m", `{"min_distance_km":35}`, 1},
		{"get_activity_detail", "activity", "distance_km", "elevation_gain_m", fmt.Sprintf(`{"activity_id":%q}`, id), 1},
		{"search_routes", "routes", "distance_km", "elevation_gain_m", `{}`, 1},
		{"query_activity_terrain_summary", "activities", "distance_m", "elevation_gain_m", `{}`, 1000},
		{"resolve_entity", "matches", "distance_m", "", `{"entity_type":"activity","query":"Snow"}`, 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := f.read(t, tc.name, tc.args)[tc.key]
			row, _ := item.(map[string]any)
			if rows, ok := item.([]map[string]any); ok && len(rows) == 1 {
				row = rows[0]
			}
			if row == nil {
				t.Fatalf("expected one match: %v", item)
			}
			checkLiftPair(t, row, tc.distance, 32*tc.scale, 40*tc.scale)
			if tc.gain != "" {
				checkLiftPair(t, row, tc.gain, 200, 2100)
			}
			if tc.name == "query_records" {
				checkMetricNumber(t, row["record_value"], 32)
			}
			if tc.name == "query_activity_terrain_summary" {
				checkLiftPair(t, row, "elevation_loss_m", 2100, 2200)
			}
		})
	}
	preview, err := executePreviewActivitySelection(t.Context(), &PreviewExecutionDeps{Readonly: f.deps.Readonly, today: selectionToday}, f.userID, json.RawMessage(`{"min_distance_km":35}`))
	if err != nil {
		t.Fatal(err)
	}
	samples := preview.(map[string]any)["sample_activities"].([]map[string]any)
	if len(samples) != 1 {
		t.Fatalf("selection: %v", preview)
	}
	checkLiftPair(t, samples[0], "km", 32, 40)
	checkLiftPair(t, samples[0], "elevation_m", 200, 2100)
	for _, tool := range []string{"aggregate_stats", "aggregate_time_series"} {
		for _, metric := range []string{"total_distance", "avg_distance", "total_elevation"} {
			args := fmt.Sprintf(`{"metric":%q}`, metric)
			if tool == "aggregate_stats" {
				args = fmt.Sprintf(`{"metric":%q,"min_distance_km":35}`, metric)
			}
			row := f.read(t, tool, args)["data"].([]map[string]any)[0]
			if metric == "total_elevation" {
				checkLiftPair(t, row, "value", 200, 2100)
			} else {
				checkLiftPair(t, row, "value", 32, 40)
			}
		}
	}
	f.exec(t, `INSERT INTO activities(user_id,started_at,sport_type,distance_m,elevation_gain_m) VALUES($1,now(),'cycling',37000,800)`, f.userID)
	f.exec(t, `INSERT INTO activities(user_id,started_at,sport_type) VALUES($1,now(),'strength_training')`, f.userID)
	info, err := f.db.GetBestEffortActivityInfo(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	// The ride with more recorded distance and ascent comes second without its
	// lifts, as in the records of the app. Unknown values come last.
	for sort, record := range map[string]string{"distance": "longest_distance", "elevation": "most_elevation"} {
		rows := f.read(t, "query_activities", fmt.Sprintf(`{"sort_by":%q}`, sort))["activities"].([]map[string]any)
		if len(rows) != 3 || rows[1]["id"] != id || rows[0]["sport"] != "cycling" {
			t.Errorf("sort %s: %v", sort, rows)
		}
		records := f.read(t, "query_records", fmt.Sprintf(`{"record_type":%q}`, record))["records"].([]map[string]any)
		if len(records) != 3 || records[1]["id"] != id || records[0]["sport"] != "cycling" || records[2]["record_value"] != nil {
			t.Fatalf("record %s: %v", record, records)
		}
		want := info.DistanceM / 1000
		if sort == "elevation" {
			want = info.ElevationGainM
		}
		checkMetricNumber(t, records[1]["record_value"], want)
	}
	f.exec(t, `UPDATE activities SET exclude_lift_subtraction=true WHERE id=$1`, id)
	rows := f.read(t, "query_activities", `{"sort_by":"distance"}`)["activities"].([]map[string]any)
	checkLiftPair(t, rows[0], "km", 40, 40)
	checkLiftPair(t, rows[0], "elevation_m", 2100, 2100)
	checkLiftPair(t, rows[1], "km", 37, 37)
	checkLiftPair(t, f.read(t, "aggregate_stats", `{"metric":"total_distance"}`)["data"].([]map[string]any)[0], "value", 77, 77)
}

func TestActivityLiftThresholds(t *testing.T) {
	f := newActivityFixture(t)
	id := insertActivityToolActivity(t, f.pool, f.userID, "Snow")
	for _, tc := range []struct{ distance, ascent, km, height, rawKM, rawHeight, avg, rawAvg float64 }{
		{30, 0.4, 12, 500, 12, 500, 12.03, 12.03},
		{99.9, 0.99, 12, 500, 12, 500, 11.96, 11.96},
		{100, 1, 12, 500, 12.1, 501, 11.96, 12.06},
		{13000, 600, 0, 0, 12.1, 501, 0, 12.06},
	} {
		f.exec(t, `UPDATE activities SET distance_m=12060,elevation_gain_m=500.5,lift_distance_m=$2,lift_ascent_m=$3 WHERE id=$1`, id, tc.distance, tc.ascent)
		row := f.read(t, "query_activities", `{}`)["activities"].([]map[string]any)[0]
		checkLiftPair(t, row, "km", tc.km, tc.rawKM)
		checkLiftPair(t, row, "elevation_m", tc.height, tc.rawHeight)
		checkLiftPair(t, f.read(t, "aggregate_stats", `{"metric":"avg_distance"}`)["data"].([]map[string]any)[0], "value", tc.avg, tc.rawAvg)
	}
}

func TestActivityLiftMultisport(t *testing.T) {
	f := newActivityFixture(t)
	id := insertActivityToolActivity(t, f.pool, f.userID, "Whole")
	f.exec(t, `UPDATE activities SET sport_type='multisport', distance_m=13000,elevation_gain_m=200,lift_distance_m=5000 WHERE id=$1`, id)
	f.exec(t, `INSERT INTO activities(user_id,parent_id,started_at,sport_type,distance_m,elevation_gain_m,lift_distance_m,lift_ascent_m)
 VALUES ($1,$2,now(),'cycling',8000,100,6000,150),($1,$2,now(),'running',5000,100,0,0),($1,$2,now(),'walking',NULL,NULL,3000,70)`, f.userID, id)
	detail := func() map[string]any {
		return f.read(t, "get_activity_detail", fmt.Sprintf(`{"activity_id":%q}`, id))["activity"].(map[string]any)
	}
	sum := func() map[string]any {
		return f.read(t, "aggregate_stats", `{"metric":"total_distance"}`)["data"].([]map[string]any)[0]
	}
	checkLiftPair(t, detail(), "distance_km", 7, 13)
	checkLiftPair(t, detail(), "elevation_gain_m", 100, 200)
	checkLiftPair(t, sum(), "value", 7, 13)
	for _, group := range []string{"sport", "sport_tuple"} {
		rows := f.read(t, "aggregate_stats", fmt.Sprintf(`{"metric":"total_distance","group_by":%q}`, group))["data"].([]map[string]any)
		if len(rows) != 3 || rows[0]["period"] != "running" || rows[1]["period"] != "cycling" {
			t.Fatal(rows)
		}
		checkLiftPair(t, rows[0], "value", 5, 5)
		checkLiftPair(t, rows[1], "value", 2, 8)
		checkLiftPair(t, rows[2], "value", 0, 0)
	}
	f.exec(t, `UPDATE activities SET exclude_from_stats=true WHERE parent_id=$1 AND sport_type='cycling'`, id)
	checkLiftPair(t, sum(), "value", 5, 5)
	checkLiftPair(t, detail(), "distance_km", 7, 13)
	f.exec(t, `UPDATE activities SET distance_m=14000,exclude_lift_subtraction=true WHERE id=$1`, id)
	checkLiftPair(t, detail(), "distance_km", 14, 14)
	checkLiftPair(t, f.read(t, "query_activities", `{"sport_type":"cycling"}`)["activities"].([]map[string]any)[0], "km", 8, 8)
	f.exec(t, `UPDATE activities SET exclude_lift_subtraction=false WHERE id=$1`, id)
	checkLiftPair(t, detail(), "distance_km", 8, 14)
}

func TestActivityLiftMissingDistance(t *testing.T) {
	f := newActivityFixture(t)
	f.exec(t, `INSERT INTO activities(user_id,started_at,sport_type,distance_m,lift_distance_m) VALUES
 ($1,'2025-01-01','cycling',NULL,1000),($1,'2025-01-02','cycling',0,0),($1,'2025-01-03','cycling',10000,0)`, f.userID)
	for _, group := range []string{"none", "sport", "sport_tuple"} {
		for _, end := range []string{"2025-01-01", "2025-01-03"} {
			args := fmt.Sprintf(`{"metric":"avg_distance","group_by":%q,"date_from":"2025-01-01","date_to":%q}`, group, end)
			row := f.read(t, "aggregate_stats", args)["data"].([]map[string]any)[0]
			if end == "2025-01-01" {
				if v, ok := row["value"]; !ok || v != nil {
					t.Error(row)
				}
			} else {
				checkLiftPair(t, row, "value", 5, 5)
			}
		}
	}
}

// An unknown distance or ascent stays apart from a known zero in every single activity.
func TestActivityUnknownValues(t *testing.T) {
	f := newActivityFixture(t)
	for _, tc := range []struct {
		name   string
		stored any
		want   any
	}{{"unknown", nil, nil}, {"known zero", 0, 0.0}} {
		t.Run(tc.name, func(t *testing.T) {
			f.exec(t, `DELETE FROM activities WHERE user_id=$1`, f.userID)
			id := insertActivityToolActivity(t, f.pool, f.userID, "Strength")
			f.exec(t, `UPDATE activities SET distance_m=$2,elevation_gain_m=$2 WHERE id=$1`, id, tc.stored)
			check := func(tool string, row map[string]any, fields ...string) {
				t.Helper()
				for _, field := range fields {
					value, ok := row[field]
					if n, isNumber := value.(float32); isNumber {
						value = float64(n)
					}
					if !ok || value != tc.want {
						t.Errorf("%s %s = %#v, want %v", tool, field, row[field], tc.want)
					}
				}
			}
			for tool, key := range map[string]string{"query_activities": "activities", "query_records": "records"} {
				rows := f.read(t, tool, `{}`)[key].([]map[string]any)
				if len(rows) != 1 {
					t.Fatalf("%s: %v", tool, rows)
				}
				check(tool, rows[0], "km", "elevation_m")
			}
			detail := f.read(t, "get_activity_detail", fmt.Sprintf(`{"activity_id":%q}`, id))["activity"].(map[string]any)
			check("get_activity_detail", detail, "distance_km", "elevation_gain_m")
			preview, err := executePreviewActivitySelection(t.Context(), &PreviewExecutionDeps{Readonly: f.deps.Readonly, today: selectionToday}, f.userID, fmt.Appendf(nil, `{"activity_ids":[%q]}`, id))
			if err != nil {
				t.Fatal(err)
			}
			check("preview_activity_selection", preview.(map[string]any)["sample_activities"].([]map[string]any)[0], "km", "elevation_m")
		})
	}
}
