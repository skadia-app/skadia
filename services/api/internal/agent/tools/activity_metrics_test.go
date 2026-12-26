package tools

import (
	"encoding/json"
	"fmt"
	"maps"
	"testing"
)

func TestActivityGroupDistance(t *testing.T) {
	f := newActivityFixture(t)
	f.exec(t, `WITH parent AS (INSERT INTO activities(user_id,started_at,sport_type) VALUES($1,'2025-01-15','multisport') RETURNING id)
 INSERT INTO activities(user_id,started_at,sport_type,sub_type,parent_id,distance_m)
 SELECT $1,'2025-01-15','cycling','road',CASE WHEN d>0 THEN parent.id END,d
 FROM parent CROSS JOIN unnest(ARRAY[1000,3000,NULL,0]) d`, f.userID)
	for group, period := range map[string]string{"week": "2025-01-13", "month": "2025-01-01", "sport": "cycling", "sport_tuple": "cycling/road", "none": ""} {
		for tool, key := range map[string]string{"aggregate_stats": "group_by", "aggregate_time_series": "bucket"} {
			if tool == "aggregate_time_series" && group != "week" && group != "month" {
				continue
			}
			args := fmt.Sprintf(`{"date_from":"2025-01-01","metric":"avg_distance","sport_type":"cycling","%s":"%s"}`, key, group)
			rows := f.read(t, tool, args)["data"].([]map[string]any)
			if len(rows) != 1 || rows[0]["activity_count"] != int64(3) || rows[0]["value"] != 2.0 || (period != "" && rows[0]["period"] != period) {
				t.Errorf("%s %s: %v", tool, group, rows)
			}
		}
	}
}

func checkMetricNumber(t *testing.T, value any, want float64) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var number any
	if err := json.Unmarshal(raw, &number); err != nil || number != want {
		t.Errorf("metric = %s, want JSON number %v", raw, want)
	}
}

func TestActivityMissingMeasurements(t *testing.T) {
	f := newActivityFixture(t)
	f.exec(t, `INSERT INTO activities(user_id,started_at,sport_type) VALUES($1,'2025-01-01','running')`, f.userID)
	for _, metric := range []string{"avg_distance", "avg_speed", "avg_power", "avg_heart_rate", "total_distance", "total_duration", "total_elevation", "count"} {
		for _, tool := range []string{"aggregate_stats", "aggregate_time_series"} {
			for i, day := range []string{"2025-01-02", "2025-01-01"} {
				args := fmt.Sprintf(`{"metric":"%s","date_from":"%s"}`, metric, day)
				rows := f.read(t, tool, args)["data"].([]map[string]any)
				if tool == "aggregate_time_series" && i == 0 {
					if len(rows) != 0 {
						t.Error(rows)
					}
					continue
				}
				if len(rows) != 1 || rows[0]["activity_count"] != int64(i) {
					t.Fatalf("%s %s: %v", tool, args, rows)
				}
				v, ok := rows[0]["value"]
				switch metric {
				case "count":
					if v != int64(i) {
						t.Error(rows)
					}
				case "total_distance", "total_duration", "total_elevation":
					checkMetricNumber(t, v, 0)
				default:
					if !ok || v != nil {
						t.Errorf("%s %s: %v", tool, args, rows)
					}
				}
			}
		}
	}
	got := f.read(t, "compare_periods", `{"period1_start":"2025-01-01","period1_end":"2025-01-01","period2_start":"2025-01-02","period2_end":"2025-01-02"}`)
	if p := got["period1"].(map[string]any); !maps.Equal(p, map[string]any{"count": int64(1), "range": "2025-01-01 - 2025-01-01", "total_distance_km": 0.0, "total_duration_s": int64(0), "total_elevation_m": 0.0, "avg_heart_rate": nil}) {
		t.Error(p)
	}
	if !maps.Equal(got["period2"].(map[string]any), map[string]any{"count": int64(0), "range": "2025-01-02 - 2025-01-02", "total_distance_km": 0.0, "total_duration_s": int64(0), "total_elevation_m": 0.0, "avg_heart_rate": nil}) {
		t.Error(got)
	}
	for _, group := range []string{"week", "month", "sport", "sport_tuple"} {
		if rows := f.read(t, "aggregate_stats", `{"date_from":"2025-01-02","group_by":"`+group+`"}`)["data"].([]map[string]any); len(rows) != 0 {
			t.Error(rows)
		}
	}
	f.exec(t, `UPDATE activities SET distance_m=1250,elapsed_time_s=5400,elevation_gain_m=42 WHERE user_id=$1`, f.userID)
	for metric, want := range map[string]float64{"total_distance": 1.25, "total_duration": 1.5, "total_elevation": 42} {
		for _, tool := range []string{"aggregate_stats", "aggregate_time_series"} {
			rows := f.read(t, tool, `{"date_from":"2025-01-01","metric":"`+metric+`"}`)["data"].([]map[string]any)
			if len(rows) != 1 {
				t.Fatal(rows)
			}
			checkMetricNumber(t, rows[0]["value"], want)
		}
	}
	f.exec(t, `INSERT INTO activities(user_id,started_at,sport_type,avg_power_w) VALUES ($1,'2025-01-01','running',0),($1,'2025-01-01','running',100)`, f.userID)
	for _, tool := range []string{"aggregate_stats", "aggregate_time_series"} {
		rows := f.read(t, tool, `{"metric":"avg_power","date_from":"2025-01-01"}`)["data"].([]map[string]any)
		if len(rows) != 1 || rows[0]["value"] != 50.0 || rows[0]["activity_count"] != int64(3) {
			t.Error(rows)
		}
	}
}

func TestActivitySportOrdering(t *testing.T) {
	f := newActivityFixture(t)
	f.exec(t, `INSERT INTO activities(user_id,started_at,sport_type,avg_heart_rate) VALUES ($1,now(),'running',120),($1,now(),'hiking',NULL),($1,now(),'cycling',120),($1,now(),'swimming',150)`, f.userID)
	for _, group := range []string{"sport", "sport_tuple"} {
		rows := f.read(t, "aggregate_stats", `{"metric":"avg_heart_rate","group_by":"`+group+`"}`)["data"].([]map[string]any)
		if len(rows) != 4 {
			t.Fatal(rows)
		}
		for i, sport := range []string{"swimming", "cycling", "running", "hiking"} {
			want := []any{150.0, 120.0, 120.0, nil}
			value, ok := rows[i]["value"]
			if !ok || value != want[i] || rows[i]["period"] != sport || rows[i]["activity_count"] != int64(1) {
				t.Errorf("%s: %v", group, rows)
				break
			}
		}
	}
}
