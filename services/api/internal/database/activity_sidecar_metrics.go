package database

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// SidecarMetricsOptions selects the optional parts of UpdateSidecarActivityMetrics.
type SidecarMetricsOptions struct {
	Bulk bool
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
		sidecarColumn{name: "timer_time_s", val: data.TimerTimeS},
		// Distance, elevation gain/loss, moving time and the average/maximum
		// speed are governed totals: ApplyActivityTotalsTx writes them
		// (sidecarFileTotals).
		sidecarColumn{name: "max_elevation_m", val: nilIfZeroF64(data.MaxElevationM), keep: true},
		sidecarColumn{name: "min_elevation_m", val: nilIfZeroF64(data.MinElevationM), keep: true},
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

// sidecarFileTotals returns the file values of a sidecar rewrite for
// ApplyActivityTotalsTx. A total the sidecar carries replaces the stored file
// value; a total it does not carry (zero means absent: sidecar numbers are
// written with omitempty) keeps the stored file value and its origin, as the
// column rewrite keeps the other columns. Metrics the sidecar carries
// nothing for are left out (FileTotals.Only); nil when it carries no total.
func sidecarFileTotals(data *model.ActivityData, stored totalsFile) *FileTotals {
	f := FileTotalsFromData(data)
	var only []valuecheck.Metric
	keep := func(dst **float64, v *float64) bool {
		if *dst != nil {
			return true
		}
		*dst = v
		return false
	}
	origin := func(carried bool, parsed, kept model.TotalsOrigin) model.TotalsOrigin {
		if carried {
			return parsed
		}
		return kept
	}
	o := data.TotalsOrigins
	dist := keep(&f.DistanceM, stored.Distance.Value)
	avg := keep(&f.AvgSpeedMS, stored.AvgSpeedMS)
	mx := keep(&f.MaxSpeedMS, stored.MaxSpeedMS)
	if dist || avg || mx {
		only = append(only, valuecheck.MetricDistance)
	}
	f.Origins.Distance = origin(dist, o.Distance, stored.Distance.Origin)
	gain := keep(&f.ElevationGainM, stored.Elevation.Value)
	loss := keep(&f.ElevationLossM, stored.Elevation.Loss)
	if gain || loss {
		only = append(only, valuecheck.MetricElevation)
	}
	f.Origins.Elevation = origin(gain, o.Elevation, stored.Elevation.Origin)
	if keep(&f.MovingTimeS, stored.MovingTime.Value) {
		only = append(only, valuecheck.MetricMovingTime)
	}
	if len(only) == 0 {
		return nil
	}
	f.Only = only
	return f
}

// UpdateSidecarActivityMetrics is the metrics rewrite for activities rebuilt
// from a manual or CSV-import sidecar. It writes only the columns a sidecar
// can carry; every other column keeps its stored value, and the columns marked
// keep above keep theirs when the sidecar has no value for them (zero means
// absent). The governed totals go through ApplyActivityTotalsTx in the same
// transaction (sidecarFileTotals), as in UpdateActivityParserMetrics.
func (db *DB) UpdateSidecarActivityMetrics(ctx context.Context, activityID string, data *model.ActivityData, opts SidecarMetricsOptions) error {
	var ch TotalsChange
	apply := func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ch, err = db.applySidecarMetricsTx(ctx, tx, activityID, data, opts)
		return err
	}
	if !opts.IncludeSportAndModifiers {
		if err := db.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error { return apply(ctx, tx) }); err != nil {
			return fmt.Errorf("update sidecar activity metrics: %w", err)
		}
		return db.afterParserMetrics(ctx, activityID, ch)
	}
	if err := db.WithSystemModifierTagSyncSuspended(ctx, "metrics_sport_modifiers", []string{activityID}, apply); err != nil {
		return fmt.Errorf("update sidecar activity metrics with sport and modifiers: %w", err)
	}
	return db.afterParserMetrics(ctx, activityID, ch)
}

// applySidecarMetricsTx writes the sidecar columns and routes the sidecar's
// totals through ApplyActivityTotalsTx in tx, with the lock order of
// applyParserMetricsTx (stream lock, decision rows, activity row).
func (db *DB) applySidecarMetricsTx(ctx context.Context, tx pgx.Tx, activityID string, data *model.ActivityData, opts SidecarMetricsOptions) (TotalsChange, error) {
	if err := LockActivityStreamsTx(ctx, tx, activityID); err != nil {
		return TotalsChange{ActivityID: activityID}, err
	}
	rows, err := loadValueRowsForUpdate(ctx, tx, activityID)
	if err != nil {
		return TotalsChange{ActivityID: activityID}, err
	}
	act, err := loadTotalsActivityForUpdate(ctx, tx, activityID)
	if err != nil {
		return TotalsChange{ActivityID: activityID}, err
	}
	// A sidecar can omit duration. Keep the original bounds together in
	// that case, repairing incomplete legacy rows before updating the totals.
	var start time.Time
	var end *time.Time
	var elapsed int
	var timer *int
	if err := tx.QueryRow(ctx, `SELECT started_at, ended_at, COALESCE(elapsed_time_s,0),timer_time_s
 FROM activities WHERE id=$1`, activityID).Scan(&start, &end, &elapsed, &timer); err != nil {
		return TotalsChange{ActivityID: activityID}, err
	}
	if data.ElapsedTimeS == 0 {
		copy := *data
		w := activitytime.Window{Start: start}
		if end != nil && end.After(start) {
			w.End = *end
		} else if elapsed > 0 {
			w.End = start.Add(time.Duration(elapsed) * time.Second)
		} else if data.MovingTimeS > 0 {
			w.End = start.Add(time.Duration(data.MovingTimeS) * time.Second)
		}
		if !w.End.IsZero() {
			w.Apply(&copy)
			data = &copy
		}
	}
	changed := !start.Equal(data.StartedAt) || elapsed != data.ElapsedTimeS || timer != nil ||
		(end == nil && !data.EndedAt.IsZero()) || (end != nil && !end.Equal(data.EndedAt))
	file := sidecarFileTotals(data, newTotalsState(rows, act).File)
	query, args := buildSidecarMetricsUpdateSQL(activityID, data, opts)
	if _, err := tx.Exec(ctx, query, args...); err != nil {
		return TotalsChange{ActivityID: activityID}, fmt.Errorf("update sidecar activity metrics: %w", err)
	}
	ch, err := db.ApplyActivityTotalsTx(ctx, tx, activityID, TotalsOptions{File: file, Bulk: opts.Bulk})
	if err != nil || !changed {
		return ch, err
	}
	return QueueWindowChangeTx(ctx, tx, ch)
}
