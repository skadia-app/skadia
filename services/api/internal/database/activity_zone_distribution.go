package database

import (
	"context"
	"errors"
	"fmt"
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
// account-bound snapshot of the requested activity. An activity without
// stored zones, without samples or without a profile has no such inputs;
// every part that cannot be read is an error.
func (db *DB) GetOwnedActivityZoneDistributionInputs(ctx context.Context, userID, activityID string) (ActivityZoneDistributionInputs, error) {
	var result ActivityZoneDistributionInputs
	err := db.withOwnedActivityMeasurementTx(ctx, userID, activityID, "self", func(tx pgx.Tx, rootID string) error {
		var err error
		if result.FITZones, err = getTimeInZones(ctx, tx, rootID, nil, nil); err != nil {
			return err
		}
		if slices.ContainsFunc(result.FITZones, func(zone model.TimeInZone) bool { return zone.ZoneType == "hr" }) {
			return nil
		}

		maxHR, found, err := getZoneProfileMaxHR(ctx, tx)
		if err != nil || !found {
			// Without a profile the heart rate fallback supplies no zones.
			return err
		}
		result.MaxHR = maxHR
		result.HeartRates, err = getActivityZoneHeartRates(ctx, tx, rootID)
		return err
	})
	if err != nil {
		return ActivityZoneDistributionInputs{}, err
	}
	return result, nil
}

// getZoneProfileMaxHR returns the maximum heart rate of the profile that
// belongs to the bound activity. found is false when there is no such profile.
func getZoneProfileMaxHR(ctx context.Context, tx pgx.Tx) (maxHR int, found bool, err error) {
	var profile model.UserProfile
	var birthYear *int
	err = tx.QueryRow(ctx, `SELECT max_hr_bpm, max_hr_detected_bpm, birth_year
        FROM public.skadia_activity_zone_profile`).Scan(&profile.MaxHrBpm, &profile.MaxHrDetectedBpm, &birthYear)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("get heart rate zone profile: %w", err)
	}
	if birthYear != nil {
		formula := maxHRFormulaForBirthYear(*birthYear)
		profile.MaxHrFormulaBpm = &formula
	}
	return profile.EffectiveMaxHR(), true, nil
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
