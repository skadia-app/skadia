package database

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ActivityZoneDistributionInputs contains stored session zones, and raw
// heart-rate samples with a maximum heart rate only when FIT HR zones are
// absent. The samples are for the requested recording, not its children.
type ActivityZoneDistributionInputs struct {
	FITZones   []model.TimeInZone
	HeartRates []int16
	MaxHR      int
}

// GetOwnedActivityZoneDistributionInputs reads the zone inputs in one
// account-bound snapshot of the requested activity.
func (db *DB) GetOwnedActivityZoneDistributionInputs(ctx context.Context, userID, activityID string) (ActivityZoneDistributionInputs, error) {
	var result ActivityZoneDistributionInputs
	err := db.withOwnedActivityMeasurementTx(ctx, userID, activityID, "self", func(tx pgx.Tx, rootID string) error {
		readErr, err := optionalActivityMeasurementRead(ctx, tx, func(sp pgx.Tx) error {
			var err error
			result.FITZones, err = getTimeInZones(ctx, sp, rootID, nil, nil)
			return err
		})
		if err != nil {
			return err
		}
		if readErr != nil {
			slog.Warn("get time in zones failed", "activity_id", rootID, "error", readErr)
		}
		if slices.ContainsFunc(result.FITZones, func(zone model.TimeInZone) bool { return zone.ZoneType == "hr" }) {
			return nil
		}

		readErr, err = optionalActivityMeasurementRead(ctx, tx, func(sp pgx.Tx) error {
			var err error
			result.MaxHR, err = getZoneProfileMaxHR(ctx, sp)
			return err
		})
		if err != nil {
			return err
		}
		if readErr != nil {
			// No available profile means the HR fallback supplies no zones.
			return nil
		}
		_, err = optionalActivityMeasurementRead(ctx, tx, func(sp pgx.Tx) error {
			var err error
			result.HeartRates, err = getActivityZoneHeartRates(ctx, sp, rootID)
			return err
		})
		return err
	})
	if err != nil {
		return ActivityZoneDistributionInputs{}, err
	}
	return result, nil
}

func getZoneProfileMaxHR(ctx context.Context, tx pgx.Tx) (int, error) {
	var profile model.UserProfile
	var birthYear *int
	if err := tx.QueryRow(ctx, `SELECT max_hr_bpm, max_hr_detected_bpm, birth_year
        FROM public.skadia_activity_zone_profile`).Scan(&profile.MaxHrBpm, &profile.MaxHrDetectedBpm, &birthYear); err != nil {
		return 0, fmt.Errorf("get heart rate zone profile: %w", err)
	}
	if birthYear != nil {
		formula := maxHRFormulaForBirthYear(*birthYear)
		profile.MaxHrFormulaBpm = &formula
	}
	return profile.EffectiveMaxHR(), nil
}

func getActivityZoneHeartRates(ctx context.Context, tx pgx.Tx, activityID string) ([]int16, error) {
	var samples []int16
	err := loadActivityStreamRows(ctx, tx, activityID, `SELECT heart_rate
        FROM public.skadia_activity_measurement_stream
        WHERE activity_id = $1 AND heart_rate IS NOT NULL`, "", nil, nil,
		func() { samples = nil }, func(rows pgx.Rows) error {
			var sample int16
			if err := rows.Scan(&sample); err != nil {
				return err
			}
			samples = append(samples, sample)
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("get stored heart rate samples: %w", err)
	}
	return samples, nil
}
