package database

import (
	"reflect"
	"testing"
	"time"
)

func TestRuleInputMainRow(t *testing.T) {
	db, userID, gearID, actID := seedGearAndActivity(t)
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	var deviceID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO devices (user_id, type, manufacturer, product_name)
		VALUES ($1, 'recorder', 'Synthetic', 'Recorder') RETURNING id`, userID).Scan(&deviceID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE activities SET recording_device_id = $1, timezone = '+05:45', started_at = '2025-01-31 18:30+00',
			original_file_format = 'gpx', sport_type_is_manual = true
		WHERE id = $2`, deviceID, actID); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`INSERT INTO activity_weather (activity_id, reading_type, temp_c, condition)
		 VALUES ($1,'summit',-3,'snow'), ($1,'start',17,'rain'), ($1,'single',6,'cloudy')`,
		`INSERT INTO activity_climbs (activity_id, climb_number, category)
		 VALUES ($1,1,'HC'), ($1,2,'2'), ($1,3,'4')`,
		`INSERT INTO activity_geo_tags (activity_id, category, name, ele_m, ele)
		 VALUES ($1,'summit','Bravo',200,NULL), ($1,'summit','Alpha',NULL,200),
		        ($1,'summit','Charlie',100,300), ($1,'summit','',400,NULL)`,
		`INSERT INTO activity_enrichments (activity_id, category, type, percentage, length_m)
		 VALUES ($1,'surface','gravel',100,1000)`,
	} {
		if _, err := tx.Exec(ctx, query, actID); err != nil {
			t.Fatal(err)
		}
	}
	m, err := db.GetActivityAsMapTx(ctx, tx, actID, userID)
	if err != nil {
		t.Fatal(err)
	}
	assertRuleInputFields(t, m, map[string]any{
		"recording_device_id": deviceID, "recording_device_manufacturer": "Synthetic",
		"recording_device_product_name": "Recorder", "gear_id": gearID, "gear_name": "TestBike-" + userID[:8],
		"highest_summit": "Alpha", "climb_count": 3, "climb_category_max": 2, "has_hc_climb": true,
		"weather_temp_c": 6.0, "weather_temp_min_c": -3.0, "weather_temp_max_c": 17.0, "weather_condition": "cloudy",
		"surface_row_count": 1, "surface_gravel_pct": 100.0, "surface_paved_pct": 0.0,
		"weekday": 6, "month": 2, "local_start_hour": 0, "is_weekend": true,
		"timezone": "+05:45", "original_file_format": "gpx", "sport_type_is_manual": true,
		"is_group_primary": false, "is_group_secondary": false, "is_manual_entry": false, "is_fused": false,
	})
	batch, err := db.GetActivitiesAsMapBatchTx(ctx, tx, userID, []string{actID})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m, batch[actID]) {
		t.Error("main row differs between single and batch inputs")
	}
	if updated, ok := m["updated_at"].(time.Time); !ok || updated.IsZero() {
		t.Errorf("missing revision timestamp: %v", m["updated_at"])
	}
	if _, err := tx.Exec(ctx, `DELETE FROM activity_weather WHERE activity_id = $1 AND reading_type = 'single'`, actID); err != nil {
		t.Fatal(err)
	}
	m, err = db.GetActivityAsMapTx(ctx, tx, actID, userID)
	if err != nil {
		t.Fatal(err)
	}
	assertRuleInputFields(t, m, map[string]any{"weather_temp_c": 17.0, "weather_condition": "rain"})
}

func assertRuleInputFields(t *testing.T, got, want map[string]any) {
	t.Helper()
	for key, expected := range want {
		if value, ok := got[key]; !ok || !reflect.DeepEqual(value, expected) {
			t.Errorf("%s = %#v (present %t), want %#v", key, value, ok, expected)
		}
	}
}

func TestRuleInputDerivedMetrics(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	ctx := t.Context()
	for _, tc := range []struct {
		manual                          bool
		format                          string
		distance, gain                  float64
		moving, elapsed, hr, watts      int
		wantFormat, wantGain, wantRatio any
	}{
		{false, "GPX", 100, 8, 30, 40, 100, 80, "gpx", 80.0, 75.0},
		{true, "fit", 99, 8, 60, 30, 0, 0, "manual", nil, 100.0},
		{false, "Custom", 2000, 0, 0, 30, 0, 1, "custom", 0.0, 0.0},
		{false, "", 0, 0, 0, 0, 90, 0, nil, nil, nil},
	} {
		var id string
		if err := db.Pool.QueryRow(ctx, `
			INSERT INTO activities(user_id, sport_type, started_at, is_manual_entry, original_file_format,
				distance_m, elevation_gain_m, moving_time_s, elapsed_time_s, max_heart_rate, normalized_power_w)
			VALUES ($1,'cycling',now(),$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id`,
			user, tc.manual, tc.format, tc.distance, tc.gain, tc.moving, tc.elapsed, tc.hr, tc.watts).Scan(&id); err != nil {
			t.Fatal(err)
		}
		m, err := db.GetOwnedRuleInput(ctx, user, id)
		if err != nil {
			t.Fatal(err)
		}
		assertRuleInputFields(t, m, map[string]any{
			"file_format": tc.wantFormat, "elevation_gain_per_km": tc.wantGain, "moving_ratio": tc.wantRatio,
			"has_heart_rate": tc.hr > 0, "has_power": tc.watts > 0,
		})
	}
}
