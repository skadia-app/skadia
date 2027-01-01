package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// HeartRateSample is one recorded heart rate, 0 when the sensor had none.
type HeartRateSample struct {
	Time time.Time
	BPM  int16
}

// ActivityZoneDistributionInputs contains stored session zones, and raw
// heart-rate samples in time order with a maximum heart rate only when FIT HR
// zones are absent. The samples are for the part the requested activity shows
// of its recording, not for its children.
type ActivityZoneDistributionInputs struct {
	FITZones   []model.TimeInZone
	HeartRates []HeartRateSample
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
        FROM skadia_activity_zone_profile`).Scan(&profile.MaxHrBpm, &profile.MaxHrDetectedBpm, &birthYear)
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

func getActivityZoneHeartRates(ctx context.Context, tx pgx.Tx, activityID string) ([]HeartRateSample, error) {
	var samples []HeartRateSample
	err := loadActivityStreamRows(ctx, tx, activityID, `SELECT time, heart_rate
        FROM public.skadia_activity_measurement_stream s
        WHERE activity_id = $1 AND heart_rate IS NOT NULL
          AND EXISTS (SELECT 1 FROM activities a WHERE a.id = s.activity_id AND `+ShownPointSQL("a", "s.time")+`)`, " ORDER BY time", nil, nil,
		func() { samples = nil }, func(rows pgx.Rows) error {
			var sample HeartRateSample
			if err := rows.Scan(&sample.Time, &sample.BPM); err != nil {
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
