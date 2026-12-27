package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ErrDiveSettingsRead distinguishes a required settings read from ownership
// and transaction failures.
var ErrDiveSettingsRead = errors.New("get dive settings")

// ErrDiveGasesRead distinguishes a required gas read from ownership and
// transaction failures.
var ErrDiveGasesRead = errors.New("get dive gases")

// ActivityDiveRead combines the dive data of an activity. Po2Stats is nil
// for an activity without pO₂ samples.
type ActivityDiveRead struct {
	Settings *model.DiveSettings
	Gases    []model.DiveGas
	Po2Stats *model.DivePo2Stats
}

// GetOwnedActivityDiveInfo reads the visible activity and its dive data in one
// account-bound snapshot. The measurement scope includes only the recording
// itself, never the recordings of a multisport activity's legs.
func (db *DB) GetOwnedActivityDiveInfo(ctx context.Context, userID, activityID string) (ActivityDiveRead, error) {
	var result ActivityDiveRead
	err := db.withOwnedActivityMeasurementTx(ctx, userID, activityID, "self", func(tx pgx.Tx, rootID string) error {
		var err error
		result.Settings, err = getDiveSettings(ctx, tx, rootID)
		if err != nil {
			return err
		}
		result.Gases, err = getDiveGases(ctx, tx, rootID)
		if err != nil {
			return err
		}
		result.Po2Stats, err = getDivePo2StatsFrom(ctx, tx, rootID, "FROM public.skadia_activity_measurement_stream")
		if err != nil {
			return fmt.Errorf("get dive po2 stats: %w", err)
		}
		return nil
	})
	if err != nil {
		return ActivityDiveRead{}, err
	}
	return result, nil
}

// InsertDiveSettings inserts a DiveSettings record for the given activity.
// On conflict (re-import) the existing row is left unchanged.
func (db *DB) InsertDiveSettings(ctx context.Context, ds model.DiveSettings) error {
	batch := &pgx.Batch{}
	queueDiveSettings(batch, ds.ActivityID, ds)
	return db.Pool.SendBatch(ctx, batch).Close()
}

func queueDiveSettings(batch *pgx.Batch, id string, ds model.DiveSettings) {
	batch.Queue(
		`INSERT INTO activity_dive_settings (
			activity_id, gf_low, gf_high, water_type, water_density,
			deco_model, po2_warn, po2_critical, po2_deco,
			safety_stop_enabled, safety_stop_time_s, repeat_dive_interval_s,
			ccr_low_setpoint, ccr_low_setpoint_depth_m,
			ccr_high_setpoint, ccr_high_setpoint_depth_m
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
		ON CONFLICT (activity_id) DO NOTHING`,
		id, ds.GfLow, ds.GfHigh, ds.WaterType, ds.WaterDensity,
		ds.DecoModel, ds.Po2Warn, ds.Po2Critical, ds.Po2Deco,
		ds.SafetyStopEnabled, recordingSmallInt(ds.SafetyStopTimeS), recordingSmallInt(ds.RepeatDiveIntervalS),
		ds.CcrLowSetpoint, ds.CcrLowSetpointDepthM,
		ds.CcrHighSetpoint, ds.CcrHighSetpointDepthM,
	)
}

// getDiveSettings returns the stored settings, or nil when absent.
func getDiveSettings(ctx context.Context, q Querier, activityID string) (*model.DiveSettings, error) {
	row := q.QueryRow(ctx, `
		SELECT activity_id, gf_low, gf_high, water_type, water_density,
			deco_model, po2_warn, po2_critical, po2_deco,
			safety_stop_enabled, safety_stop_time_s, repeat_dive_interval_s,
			ccr_low_setpoint, ccr_low_setpoint_depth_m,
			ccr_high_setpoint, ccr_high_setpoint_depth_m
		FROM public.activity_dive_settings
		WHERE activity_id = $1`, activityID)

	var ds model.DiveSettings
	err := row.Scan(
		&ds.ActivityID, &ds.GfLow, &ds.GfHigh, &ds.WaterType, &ds.WaterDensity,
		&ds.DecoModel, &ds.Po2Warn, &ds.Po2Critical, &ds.Po2Deco,
		&ds.SafetyStopEnabled, &ds.SafetyStopTimeS, &ds.RepeatDiveIntervalS,
		&ds.CcrLowSetpoint, &ds.CcrLowSetpointDepthM,
		&ds.CcrHighSetpoint, &ds.CcrHighSetpointDepthM,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: %w", ErrDiveSettingsRead, err)
	}
	return &ds, nil
}

// InsertDiveGases inserts all DiveGas records for the given activity.
// On conflict (re-import, same gas_index) the existing row is left unchanged.
func (db *DB) InsertDiveGases(ctx context.Context, gases []model.DiveGas) error {
	batch := &pgx.Batch{}
	for _, g := range gases {
		queueDiveGas(batch, g.ActivityID, g)
	}
	return db.Pool.SendBatch(ctx, batch).Close()
}

func queueDiveGas(batch *pgx.Batch, id string, g model.DiveGas) {
	batch.Queue(
		`INSERT INTO activity_dive_gases (
				activity_id, gas_index, helium_pct, oxygen_pct, status, mode
			) VALUES ($1,$2,$3,$4,$5,$6)
			ON CONFLICT (activity_id, gas_index) DO NOTHING`,
		id, g.GasIndex, g.HeliumPct, g.OxygenPct, g.Status, g.Mode,
	)
}

func getDivePo2Stats(ctx context.Context, q Querier, activityID string) (*model.DivePo2Stats, error) {
	return getDivePo2StatsFrom(ctx, q, activityID, "FROM activity_streams")
}

// getDivePo2StatsFrom pairs the positive extrema with depth from the same
// rows. from is a fixed SQL fragment supplied by the caller. The stored
// time range bounds the read without clipping it to the display window.
func getDivePo2StatsFrom(ctx context.Context, q Querier, activityID, from string) (*model.DivePo2Stats, error) {
	head := `
        WITH ranked AS (
            SELECT
                po2,
                depth_m,
                ROW_NUMBER() OVER (ORDER BY po2 ASC)  AS rn_min,
                ROW_NUMBER() OVER (ORDER BY po2 DESC) AS rn_max
            ` + from + `
            WHERE activity_id = $1
              AND po2 IS NOT NULL
              AND po2 > 0`
	const rest = `
        )
        SELECT
            COALESCE((SELECT po2     FROM ranked WHERE rn_min = 1), 0) AS min_po2,
            (SELECT depth_m FROM ranked WHERE rn_min = 1) AS min_po2_depth,
            COALESCE((SELECT po2     FROM ranked WHERE rn_max = 1), 0) AS max_po2,
            (SELECT depth_m FROM ranked WHERE rn_max = 1) AS max_po2_depth
    `
	// Without rows (a valid empty range runs no statement) the stats stay
	// zero, the aggregate's value over no rows.
	var s model.DivePo2Stats
	var minDepth, maxDepth *float64
	err := loadActivityStreamRows(ctx, q, activityID, head, rest, nil, nil,
		func() { s, minDepth, maxDepth = model.DivePo2Stats{}, nil, nil },
		func(rows pgx.Rows) error { return rows.Scan(&s.MinPo2, &minDepth, &s.MaxPo2, &maxDepth) })
	if err != nil {
		return nil, err
	}
	if s.MinPo2 == 0 && s.MaxPo2 == 0 {
		return nil, nil // no pO₂ data
	}
	s.MinPo2Depth = minDepth
	s.MaxPo2Depth = maxDepth
	return &s, nil
}

// getDiveGases returns all stored gas mixes in their saved order.
func getDiveGases(ctx context.Context, q Querier, activityID string) ([]model.DiveGas, error) {
	rows, err := q.Query(ctx, `
		SELECT activity_id, gas_index, helium_pct, oxygen_pct, status, mode
		FROM public.activity_dive_gases
		WHERE activity_id = $1
		ORDER BY gas_index`, activityID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDiveGasesRead, err)
	}
	defer rows.Close()

	var gases []model.DiveGas
	for rows.Next() {
		var g model.DiveGas
		if err := rows.Scan(&g.ActivityID, &g.GasIndex, &g.HeliumPct, &g.OxygenPct, &g.Status, &g.Mode); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrDiveGasesRead, err)
		}
		gases = append(gases, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDiveGasesRead, err)
	}
	return gases, nil
}
