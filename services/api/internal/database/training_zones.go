package database

import (
	"cmp"
	"context"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// UpsertTrainingZones saves the zones of one sport, sub-sport and zone type.
// They replace the stored ones as a whole, unless those come from a source
// that ranks higher in source_type_priority(): an import never changes zones
// the user entered. It only updates the thresholds stored with them that belong
// to other types of zones, and the maximum heart rate: a device writes them, the
// editor does not.
func (db *DB) UpsertTrainingZones(ctx context.Context, zone *model.TrainingZone) error {
	tag, err := db.Pool.Exec(ctx, `
		INSERT INTO training_zones (
			user_id, sport, sub_sport, zone_type,
			max_heart_rate, threshold_heart_rate, functional_threshold_power,
			hr_calc_type, pwr_calc_type,
			zone_names, zone_highs, source_type, threshold_speed_mps
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		ON CONFLICT (user_id, sport, sub_sport, zone_type) DO UPDATE SET
			max_heart_rate             = EXCLUDED.max_heart_rate,
			threshold_heart_rate       = EXCLUDED.threshold_heart_rate,
			functional_threshold_power = EXCLUDED.functional_threshold_power,
			hr_calc_type               = EXCLUDED.hr_calc_type,
			pwr_calc_type              = EXCLUDED.pwr_calc_type,
			zone_names                 = EXCLUDED.zone_names,
			zone_highs                 = EXCLUDED.zone_highs,
			threshold_speed_mps        = EXCLUDED.threshold_speed_mps,
			source_type                = EXCLUDED.source_type,
			updated_at                 = NOW()
		WHERE source_type_priority(EXCLUDED.source_type) >= source_type_priority(training_zones.source_type)`,
		zone.UserID, zone.Sport, zone.SubSport, zone.ZoneType,
		zone.MaxHeartRate, zone.ThresholdHeartRate, zone.FunctionalThresholdPower,
		zone.HrCalcType, zone.PwrCalcType,
		zone.ZoneNames, zone.ZoneHighs, zone.SourceType, zone.ThresholdSpeedMps)
	if err != nil || tag.RowsAffected() > 0 {
		return err
	}
	_, err = db.Pool.Exec(ctx, `
		UPDATE training_zones SET
			max_heart_rate             = COALESCE($5, max_heart_rate),
			threshold_heart_rate       = CASE zone_type WHEN 'hr' THEN threshold_heart_rate ELSE COALESCE($6, threshold_heart_rate) END,
			functional_threshold_power = CASE zone_type WHEN 'power' THEN functional_threshold_power ELSE COALESCE($7, functional_threshold_power) END
		WHERE user_id = $1 AND sport = $2 AND sub_sport = $3 AND zone_type = $4 AND source_type = $8`,
		zone.UserID, zone.Sport, zone.SubSport, zone.ZoneType,
		zone.MaxHeartRate, zone.ThresholdHeartRate, zone.FunctionalThresholdPower, model.ZoneSourceManual)
	return err
}

// UpsertTrainingZonesManual saves zones the user entered. Their source ranks
// highest, so they replace whatever is stored. Thresholds a device stored with
// these zones stay unless the user entered them: the training load can depend
// on them.
func (db *DB) UpsertTrainingZonesManual(ctx context.Context, zone *model.TrainingZone) error {
	stored, err := db.GetTrainingZones(ctx, zone.UserID, &zone.Sport, &zone.SubSport)
	if err != nil {
		return err
	}
	manual := *zone
	manual.SourceType = model.ZoneSourceManual
	for _, z := range stored {
		if z.ZoneType != zone.ZoneType {
			continue
		}
		manual.MaxHeartRate = cmp.Or(zone.MaxHeartRate, z.MaxHeartRate)
		manual.ThresholdHeartRate = cmp.Or(zone.ThresholdHeartRate, z.ThresholdHeartRate)
		manual.FunctionalThresholdPower = cmp.Or(zone.FunctionalThresholdPower, z.FunctionalThresholdPower)
		if zone.ZoneType != model.ZoneTypeSpeed { // the user can clear it there
			manual.ThresholdSpeedMps = cmp.Or(zone.ThresholdSpeedMps, z.ThresholdSpeedMps)
		}
	}
	return db.UpsertTrainingZones(ctx, &manual)
}

// GetTrainingZones returns the training zones of a user, optionally of one
// sport and sub-sport. Older rows of device files without a sub-sport hold 255,
// the FIT value for "not set"; they count for the sport as a whole.
func (db *DB) GetTrainingZones(ctx context.Context, userID string, sport, subSport *int16) ([]model.TrainingZone, error) {
	query := `
		SELECT DISTINCT ON (sport, sub.id, zone_type)
		       z.id, user_id, sport, sub.id, zone_type,
		       max_heart_rate, threshold_heart_rate, functional_threshold_power,
		       threshold_speed_mps,
		       hr_calc_type, pwr_calc_type,
		       zone_names, zone_highs, source_type, created_at, updated_at
		FROM training_zones z
		CROSS JOIN LATERAL (SELECT CASE sub_sport WHEN 255 THEN 0 ELSE sub_sport END::smallint AS id) sub
		WHERE user_id = $1`
	args := []any{userID}

	if sport != nil {
		query += ` AND sport = $2`
		args = append(args, *sport)
		if subSport != nil {
			query += ` AND sub.id = $3`
			args = append(args, *subSport)
		}
	}
	query += ` ORDER BY sport, sub.id, zone_type, source_type_priority(source_type) DESC, updated_at DESC`

	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query training zones: %w", err)
	}
	defer rows.Close()

	var zones []model.TrainingZone
	for rows.Next() {
		var z model.TrainingZone
		if err := rows.Scan(
			&z.ID, &z.UserID, &z.Sport, &z.SubSport, &z.ZoneType,
			&z.MaxHeartRate, &z.ThresholdHeartRate, &z.FunctionalThresholdPower,
			&z.ThresholdSpeedMps,
			&z.HrCalcType, &z.PwrCalcType,
			&z.ZoneNames, &z.ZoneHighs, &z.SourceType, &z.CreatedAt, &z.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan training zone: %w", err)
		}
		zones = append(zones, z)
	}
	return zones, rows.Err()
}

// GetAllTrainingZoneSports returns the union of:
//   - sports that already have stored zone rows for the user
//   - distinct fit_sport_id values present in the user's activities
//
// This gives the complete list of sports for which the zone editor should
// offer configuration UI, even when no zones have been saved yet.
func (db *DB) GetAllTrainingZoneSports(ctx context.Context, userID string) ([]int16, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT DISTINCT sport AS sport_id FROM training_zones WHERE user_id = $1
		UNION
		SELECT DISTINCT fit_sport_id AS sport_id FROM activities WHERE user_id = $1 AND fit_sport_id IS NOT NULL
		ORDER BY sport_id
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("query training zone sports: %w", err)
	}
	defer rows.Close()

	var ids []int16
	for rows.Next() {
		var id int16
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan training zone sport: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
