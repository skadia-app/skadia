package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// weatherTagMapping maps lowercase mapWeatherCode() output to stable weather tag system_codes.
var weatherTagMapping = map[string]string{
	"sonnig":   "weather_sunny",
	"bewölkt":  "weather_cloudy",
	"regen":    "weather_rain",
	"schnee":   "weather_snow",
	"nebel":    "weather_fog",
	"gewitter": "weather_thunderstorm",
}

// ReplaceActivityWeather commits measurements and their derived system
// tags together. An empty successful fetch removes stale imported data.
func (db *DB) ReplaceActivityWeather(ctx context.Context, userID, activityID string, readings []model.WeatherReading, autoTags bool) error {
	var names []string
	if autoTags {
		for _, r := range readings {
			names = append(names, r.Tags...)
		}
	}
	return db.writeWeather(ctx, userID, activityID, &readings, names)
}

// SyncWeatherTagsToActivityTags updates just the weather assignments.
func (db *DB) SyncWeatherTagsToActivityTags(ctx context.Context, activityID, userID string, weatherTags []string) error {
	return db.writeWeather(ctx, userID, activityID, nil, weatherTags)
}

func (db *DB) writeWeather(ctx context.Context, userID, activityID string, readings *[]model.WeatherReading, weatherTags []string) error {
	var users []string
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
			return err
		}
		var one int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM activities WHERE id=$1 AND user_id=$2 FOR NO KEY UPDATE`, activityID, userID).Scan(&one); err != nil {
			return err
		}
		if readings != nil {
			if err := replaceWeatherReadingsTx(ctx, tx, activityID, *readings); err != nil {
				return err
			}
		}
		var err error
		users, err = watchValueCheckInputsTx(ctx, tx, activityID, userID, func() error {
			return syncWeatherTagsTx(ctx, tx, userID, activityID, weatherTags)
		})
		return err
	})
	if err == nil {
		db.StartQueuedRecompute(ctx, users...)
	}
	return err
}

func syncWeatherTagsTx(ctx context.Context, tx pgx.Tx, userID, activityID string, weatherTags []string) error {
	codes := make([]string, 0, len(weatherTags))
	for _, tag := range weatherTags {
		if code, ok := weatherTagMapping[tag]; ok {
			codes = append(codes, code)
		}
	}
	// Serialize count snapshots for concurrent imports by the same owner.
	if _, err := tx.Exec(ctx, `SELECT id FROM tags WHERE user_id=$1 AND is_system AND category='weather' ORDER BY id FOR NO KEY UPDATE`, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
  DELETE FROM activity_tags atg USING tags t
  WHERE atg.activity_id=$1 AND atg.tag_id=t.id AND atg.assigned_by='enrichment'
    AND t.user_id=$2 AND t.is_system AND t.category='weather'
    AND (COALESCE(t.system_code, '')<>ALL($3::text[]) OR EXISTS (
        SELECT 1 FROM activity_tag_removals r WHERE r.activity_id=$1 AND r.tag_id=t.id))`, activityID, userID, codes); err != nil {
		return fmt.Errorf("remove old weather assignments: %w", err)
	}
	if _, err := tx.Exec(ctx, `
  INSERT INTO activity_tags (activity_id,tag_id,assigned_by)
  SELECT $1,t.id,'enrichment' FROM tags t
  WHERE t.user_id=$2 AND t.is_system AND t.category='weather' AND t.system_code=ANY($3::text[])
    AND NOT EXISTS (SELECT 1 FROM activity_tag_removals r WHERE r.activity_id=$1 AND r.tag_id=t.id)
  ON CONFLICT (activity_id,tag_id) DO NOTHING`, activityID, userID, codes); err != nil {
		return fmt.Errorf("assign weather tags: %w", err)
	}
	if _, err := tx.Exec(ctx, `
  WITH weather AS (SELECT id,name FROM tags WHERE user_id=$2 AND is_system AND category='weather')
  UPDATE activities a SET tags=ARRAY(
      SELECT name FROM unnest(COALESCE(a.tags, ARRAY[]::text[])) name WHERE name NOT IN (SELECT name FROM weather)
  ) || ARRAY(
      SELECT w.name FROM weather w JOIN activity_tags atg ON w.id=atg.tag_id
      WHERE atg.activity_id=a.id ORDER BY w.name
  ) WHERE a.id=$1 AND a.user_id=$2`, activityID, userID); err != nil {
		return fmt.Errorf("sync weather tag cache: %w", err)
	}
	return nil
}

// InsertWeatherReadings retains the measurements-only path for backfills.
// A deleted activity is a no-op.
func (db *DB) InsertWeatherReadings(ctx context.Context, activityID string, readings []model.WeatherReading) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		var one int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM activities WHERE id=$1 FOR NO KEY UPDATE`, activityID).Scan(&one); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("lock activity for weather readings: %w", err)
		}
		return replaceWeatherReadingsTx(ctx, tx, activityID, readings)
	})
}
func replaceWeatherReadingsTx(ctx context.Context, tx pgx.Tx, activityID string, readings []model.WeatherReading) error {
	if _, err := tx.Exec(ctx, `DELETE FROM activity_weather WHERE activity_id=$1`, activityID); err != nil {
		return err
	}
	if len(readings) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, r := range readings {
		batch.Queue(`
				INSERT INTO activity_weather (
					activity_id, reading_type, label, recorded_at, lat, lng, elevation_m,
					temp_c, apparent_temp_c, precipitation_mm,
					wind_speed_ms, wind_gusts_ms, humidity,
					uv_index, freezing_level_m, condition, tags, model
				) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)`,
			activityID, r.ReadingType, r.Label, r.RecordedAt, r.Lat, r.Lng, r.ElevationM,
			r.TempC, r.ApparentTempC, r.PrecipitationMM,
			r.WindSpeedMS, r.WindGustsMS, r.Humidity,
			r.UVIndex, r.FreezingLevelM, r.Condition, r.Tags, r.Model,
		)
	}
	br := tx.SendBatch(ctx, batch)
	defer br.Close()
	for range readings {
		if _, err := br.Exec(); err != nil {
			return fmt.Errorf("insert weather reading: %w", err)
		}
	}
	return br.Close()
}

// GetWeatherReadings returns all weather readings for an activity, ordered by creation time.
func (db *DB) GetWeatherReadings(ctx context.Context, activityID string) ([]model.WeatherReading, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT id, reading_type, label, recorded_at, lat, lng, elevation_m,
		       temp_c, apparent_temp_c, precipitation_mm,
		       wind_speed_ms, wind_gusts_ms, humidity,
		       uv_index, freezing_level_m, condition, tags, model
		FROM activity_weather
		WHERE activity_id = $1
		ORDER BY created_at`, activityID)
	if err != nil {
		return nil, fmt.Errorf("get weather readings: %w", err)
	}
	defer rows.Close()

	var readings []model.WeatherReading
	for rows.Next() {
		var r model.WeatherReading
		if err := rows.Scan(
			&r.ID, &r.ReadingType, &r.Label, &r.RecordedAt, &r.Lat, &r.Lng, &r.ElevationM,
			&r.TempC, &r.ApparentTempC, &r.PrecipitationMM,
			&r.WindSpeedMS, &r.WindGustsMS, &r.Humidity,
			&r.UVIndex, &r.FreezingLevelM, &r.Condition, &r.Tags, &r.Model,
		); err != nil {
			return nil, fmt.Errorf("scan weather reading: %w", err)
		}
		readings = append(readings, r)
	}
	return readings, rows.Err()
}

// A failed refresh can leave older readings in place. Include those
// activities in a retry even when the previous rows still exist.
const weatherBackfillFrom = `
 FROM activities a
 LEFT JOIN activities p ON p.id=a.parent_id AND p.user_id=a.user_id
 LEFT JOIN LATERAL (
     SELECT t.lat, t.lng FROM activity_tags atg
     JOIN tags t ON t.id=atg.tag_id AND t.user_id=a.user_id
     WHERE atg.activity_id=a.id AND NOT a.has_gps
       AND t.lat BETWEEN -90 AND 90 AND t.lng BETWEEN -180 AND 180
       AND (t.lat<>0 OR t.lng<>0)
     ORDER BY t.id LIMIT 1
 ) location ON true
 WHERE a.user_id=$1 AND NOT a.is_virtual
   AND a.import_pending_hash IS NULL AND p.import_pending_hash IS NULL
   AND ((a.has_gps AND a.start_location IS NOT NULL) OR location.lat IS NOT NULL)
   AND ('weather'=ANY(a.rule_unavailable_sources) OR
        NOT EXISTS (SELECT FROM activity_weather aw WHERE aw.activity_id=a.id))`

// WeatherBackfillIDs queues identities only. WeatherBackfillInput repeats
// the eligibility check after the post-process lock has been acquired.
func (db *DB) WeatherBackfillIDs(ctx context.Context, userID string) ([]string, error) {
	rows, err := db.Pool.Query(ctx, "SELECT a.id"+weatherBackfillFrom+" ORDER BY a.started_at DESC", userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (db *DB) WeatherBackfillInput(ctx context.Context, userID, id string) (*model.ActivityData, error) {
	var data model.ActivityData
	err := db.Pool.QueryRow(ctx, `
        SELECT a.has_gps, a.started_at,
            CASE WHEN a.has_gps THEN ST_Y(a.start_location) ELSE location.lat END,
            CASE WHEN a.has_gps THEN ST_X(a.start_location) ELSE location.lng END,
            COALESCE(a.elapsed_time_s,0), COALESCE(a.min_elevation_m,0), COALESCE(a.max_elevation_m,0)`+
		weatherBackfillFrom+" AND a.id=$2", userID, id).Scan(&data.HasGPS, &data.StartedAt,
		&data.StartLat, &data.StartLng, &data.ElapsedTimeS, &data.MinElevationM, &data.MaxElevationM)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &data, nil
}

// GetWeatherPrefs returns the weather preferences for a user.
func (db *DB) GetWeatherPrefs(ctx context.Context, userID string) (model.WeatherPrefs, error) {
	var p model.WeatherPrefs
	err := db.Pool.QueryRow(ctx, `
		SELECT weather_reading_mode, weather_mountain_threshold_m,
		       weather_long_duration_s, weather_display_fields, weather_auto_tags
		FROM users WHERE id = $1`, userID,
	).Scan(&p.ReadingMode, &p.MountainThresholdM, &p.LongDurationS, &p.DisplayFields, &p.AutoTags)
	if err != nil {
		return model.DefaultWeatherPrefs(), fmt.Errorf("get weather prefs: %w", err)
	}
	if p.MountainThresholdM == 0 {
		p.MountainThresholdM = 500
	}
	if p.LongDurationS == 0 {
		p.LongDurationS = 14400
	}
	if len(p.DisplayFields) == 0 {
		p.DisplayFields = model.DefaultWeatherPrefs().DisplayFields
	}
	return p, nil
}

// UpdateWeatherPrefs updates the user's weather preference columns.
func (db *DB) UpdateWeatherPrefs(ctx context.Context, userID string, p model.WeatherPrefs) error {
	_, err := db.Pool.Exec(ctx, `
		UPDATE users
		SET weather_reading_mode         = $2,
		    weather_mountain_threshold_m = $3,
		    weather_long_duration_s      = $4,
		    weather_display_fields       = $5,
		    weather_auto_tags            = $6
		WHERE id = $1`,
		userID, p.ReadingMode, p.MountainThresholdM, p.LongDurationS, p.DisplayFields, p.AutoTags,
	)
	return err
}
