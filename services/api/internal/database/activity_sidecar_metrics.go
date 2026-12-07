package database

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// SidecarMetricsOptions selects the optional parts of UpdateSidecarActivityMetrics.
type SidecarMetricsOptions struct {
	// IncludeSportAndModifiers also rewrites the sport tuple, the FIT sport
	// ids (a sidecar has none, so they become NULL) and the four modifier flags.
	IncludeSportAndModifiers bool
	// ManualEntry marks the row as a manual entry. Manual sidecars always are
	// one, which repairs rows an earlier full metrics rewrite had reset.
	ManualEntry bool
}

// sidecarColumn is one SET clause of the sidecar metrics rewrite. A keep
// column is written as COALESCE($n, col): a sidecar that carries no value for
// it (zero in the parsed data) leaves the stored value in place, atomically
// inside the UPDATE.
type sidecarColumn struct {
	name string
	val  any
	keep bool
}

func sidecarMetricColumns(data *model.ActivityData, opts SidecarMetricsOptions) []sidecarColumn {
	cols := []sidecarColumn{
		{name: "parsed_sport_type", val: data.SportType},
		{name: "parsed_sub_type", val: nilIfEmpty(data.SubType)},
		{name: "started_at", val: data.StartedAt},
	}
	if opts.IncludeSportAndModifiers {
		cols = append(cols,
			sidecarColumn{name: "sport_type", val: data.SportType},
			sidecarColumn{name: "sub_type", val: nilIfEmpty(data.SubType)},
			sidecarColumn{name: "fit_sport_id", val: nilIfZeroI16(data.FitSportID)},
			sidecarColumn{name: "fit_sub_sport_id", val: nilIfZeroI16(data.FitSubSportID)},
			sidecarColumn{name: "is_indoor", val: data.IsIndoor},
			sidecarColumn{name: "is_electric", val: data.IsElectric},
			sidecarColumn{name: "is_virtual", val: data.IsVirtual},
			sidecarColumn{name: "is_commute", val: data.IsCommute},
		)
	}
	return append(cols,
		sidecarColumn{name: "source", val: nilIfEmpty(data.Source), keep: true},
		sidecarColumn{name: "ended_at", val: nilIfZeroTime(data.EndedAt), keep: true},
		sidecarColumn{name: "elapsed_time_s", val: nilIfZeroInt(data.ElapsedTimeS), keep: true},
		sidecarColumn{name: "moving_time_s", val: nilIfZeroInt(data.MovingTimeS), keep: true},
		sidecarColumn{name: "distance_m", val: nilIfZeroF64(data.DistanceM), keep: true},
		sidecarColumn{name: "elevation_gain_m", val: nilIfZeroF64(data.ElevationGainM), keep: true},
		sidecarColumn{name: "elevation_loss_m", val: nilIfZeroF64(data.ElevationLossM), keep: true},
		sidecarColumn{name: "max_elevation_m", val: nilIfZeroF64(data.MaxElevationM), keep: true},
		sidecarColumn{name: "min_elevation_m", val: nilIfZeroF64(data.MinElevationM), keep: true},
		sidecarColumn{name: "avg_speed_ms", val: nilIfZeroF64(data.AvgSpeedMS), keep: true},
		sidecarColumn{name: "max_speed_ms", val: nilIfZeroF64(data.MaxSpeedMS), keep: true},
		sidecarColumn{name: "avg_heart_rate", val: nilIfZeroF64(data.AvgHeartRate), keep: true},
		sidecarColumn{name: "max_heart_rate", val: nilIfZeroInt(data.MaxHeartRate), keep: true},
		sidecarColumn{name: "avg_cadence", val: nilIfZeroF64(data.AvgCadence), keep: true},
		sidecarColumn{name: "total_calories", val: nilIfZeroInt(data.TotalCalories), keep: true},
		sidecarColumn{name: "avg_temperature_c", val: nilIfZeroF64(data.AvgTemperatureC), keep: true},
	)
}

func buildSidecarMetricsUpdateSQL(activityID string, data *model.ActivityData, opts SidecarMetricsOptions) (string, []any) {
	args := []any{activityID}
	var sets []string
	for _, c := range sidecarMetricColumns(data, opts) {
		args = append(args, c.val)
		n := len(args)
		if c.keep {
			sets = append(sets, fmt.Sprintf("%s = COALESCE($%d, %s)", c.name, n, c.name))
		} else {
			sets = append(sets, fmt.Sprintf("%s = $%d", c.name, n))
		}
	}
	if opts.ManualEntry {
		sets = append(sets, "is_manual_entry = true")
	}
	sets = append(sets, "enrichment_status = 'pending'")
	return fmt.Sprintf("UPDATE activities SET %s WHERE id = $1", strings.Join(sets, ", ")), args
}

// UpdateSidecarActivityMetrics is the metrics rewrite for activities rebuilt
// from a manual or CSV-import sidecar. It writes only the columns a sidecar
// can carry; every other column keeps its stored value, and the columns marked
// keep above keep theirs when the sidecar has no value for them (zero means
// absent).
func (db *DB) UpdateSidecarActivityMetrics(ctx context.Context, activityID string, data *model.ActivityData, opts SidecarMetricsOptions) error {
	query, args := buildSidecarMetricsUpdateSQL(activityID, data, opts)
	if !opts.IncludeSportAndModifiers {
		if _, err := db.Pool.Exec(ctx, query, args...); err != nil {
			return fmt.Errorf("update sidecar activity metrics: %w", err)
		}
		return db.refreshGearUsageForActivity(ctx, activityID)
	}
	err := db.WithSystemModifierTagSyncSuspended(ctx, "metrics_sport_modifiers", []string{activityID}, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			return fmt.Errorf("update sidecar activity metrics (with modifiers): %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("update sidecar activity metrics with sport and modifiers: %w", err)
	}
	return db.refreshGearUsageForActivity(ctx, activityID)
}
