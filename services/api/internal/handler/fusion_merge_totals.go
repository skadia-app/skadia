package handler

import (
	"context"
	"fmt"
	"log/slog"
	"math"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Derive GPS availability and aggregate values from the completed stream.
// Keep the selected sources' totals where the stream has no measurement.
// An aggregate failure also skips elevation, yielding a single warning. GPS
// availability decides about the map and later processing, so it is required.
func (h *Handler) computeFusionTotals(ctx context.Context, tx pgx.Tx, p fusionFinalizeParams) (*database.FileTotals, *fusionWarning, error) {
	if _, err := tx.Exec(ctx, `
		UPDATE activities SET has_gps = EXISTS(
			SELECT 1 FROM activity_streams
			WHERE activity_id = $1 AND lat IS NOT NULL AND lng IS NOT NULL
		) WHERE id = $1`, p.merged.ID,
	); err != nil {
		return nil, nil, fmt.Errorf("determine GPS availability: %w", err)
	}
	// What was copied from the track of a source does not belong to a recording
	// without one. The start names are those of the metadata source: if it has no
	// start, they come from the location set by hand, which stays.
	if _, err := tx.Exec(ctx, `
		UPDATE activities a SET start_location = NULL, end_location = NULL, gps_accuracy_m = NULL,
			nec_lat = NULL, nec_lng = NULL, swc_lat = NULL, swc_lng = NULL,
			visited_country_codes = array_remove(ARRAY[NULLIF(upper(trim(a.location_country_code)), '')]::text[], NULL),
			start_city = CASE WHEN m.start_location IS NULL THEN a.start_city END,
			start_state = CASE WHEN m.start_location IS NULL THEN a.start_state END,
			start_country = CASE WHEN m.start_location IS NULL THEN a.start_country END,
			start_country_code = CASE WHEN m.start_location IS NULL THEN a.start_country_code END,
			end_city = NULL, end_country = NULL, end_country_code = NULL
		FROM activities m
		WHERE a.id = $1 AND NOT a.has_gps AND m.id = $2`, p.merged.ID, p.metadataSourceID,
	); err != nil {
		return nil, nil, fmt.Errorf("clear places without GPS: %w", err)
	}

	totals, err := readFusionTotalsColumns(ctx, tx, p.merged.ID, p.metadataSourceID, p.fieldMap)
	if err != nil {
		return nil, nil, fmt.Errorf("read merged totals: %w", err)
	}
	var streamTotals database.FileTotals
	ok, err := optionalFusionStep(ctx, tx, "fusion_merge_aggregate_recompute_nonfatal", func(sp pgx.Tx) error {
		var err error
		streamTotals, err = recomputeFusionAggregates(ctx, sp, p.merged.ID)
		return err
	}, "merged_id", p.merged.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("recompute aggregates: %w", err)
	}
	if !ok {
		return &totals, &fusionWarning{Code: "values_not_updated", Message: "aggregate recompute failed — merged activity retains metadata-source stats"}, nil
	}
	totals.DistanceM = coalesceF64(streamTotals.DistanceM, totals.DistanceM)
	totals.AvgSpeedMS = coalesceF64(streamTotals.AvgSpeedMS, totals.AvgSpeedMS)
	totals.MaxSpeedMS = coalesceF64(streamTotals.MaxSpeedMS, totals.MaxSpeedMS)

	var gain, loss float64
	var hasData bool
	ok, err = optionalFusionStep(ctx, tx, "fusion_merge_elevation_compute_nonfatal", func(sp pgx.Tx) error {
		var err error
		gain, loss, hasData, err = h.computeElevationFromStreams(ctx, sp, p.merged.ID)
		return err
	}, "merged_id", p.merged.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("compute elevation: %w", err)
	}
	if !ok {
		return &totals, &fusionWarning{Code: "elevation_approximate", Message: "elevation could not be computed from streams — values may be approximate"}, nil
	}
	if hasData {
		totals.ElevationGainM, totals.ElevationLossM = &gain, &loss
		slog.Debug("fusion-merge: elevation computed from streams",
			"activity_id", p.merged.ID, "gain_m", gain, "loss_m", loss)
	}
	return &totals, nil, nil
}

// readFusionTotalsColumns returns the governed totals the merged activity
// starts from: those copied from the metadata source, with the totals of
// each FieldMap field (fieldMapTotals) taken from the source chosen for it
// when that is neither the metadata source nor "fuse". They are written
// only through the totals write path. Fused totals count as
// parser_derived: they are not a device's session values but derived from
// the merged streams.
func readFusionTotalsColumns(ctx context.Context, q database.Querier, mergedID, metadataSourceID string, fieldMap map[string]string) (database.FileTotals, error) {
	ft := database.FileTotals{
		Origins: model.TotalsOrigins{
			Distance:   model.OriginParserDerived,
			Elevation:  model.OriginParserDerived,
			MovingTime: model.OriginParserDerived,
		},
		Only: []valuecheck.Metric{valuecheck.MetricDistance, valuecheck.MetricElevation},
	}
	const totalsSQL = `
		SELECT distance_m, avg_speed_ms, max_speed_ms, elevation_gain_m, elevation_loss_m
		FROM activities WHERE id = $1`
	if err := q.QueryRow(ctx, totalsSQL, mergedID).Scan(
		&ft.DistanceM, &ft.AvgSpeedMS, &ft.MaxSpeedMS, &ft.ElevationGainM, &ft.ElevationLossM); err != nil {
		return ft, err
	}
	for field, sourceID := range fieldMap {
		fields, ok := fieldMapTotals[field]
		if !ok || sourceID == metadataSourceID || sourceID == "fuse" {
			continue
		}
		var src database.FileTotals
		if err := q.QueryRow(ctx, totalsSQL, sourceID).Scan(
			&src.DistanceM, &src.AvgSpeedMS, &src.MaxSpeedMS, &src.ElevationGainM, &src.ElevationLossM); err != nil {
			return ft, fmt.Errorf("read %s totals of source %s: %w", field, sourceID, err)
		}
		dst, from := fields(&ft), fields(&src)
		for i := range dst {
			*dst[i] = *from[i]
		}
	}
	return ft, nil
}

// recomputeFusionAggregates writes the non-governed aggregates of the merged
// activity from its merged streams and returns the stream distance and
// speeds (nil where the streams carry none). The governed totals go through
// the totals write path instead.
func recomputeFusionAggregates(ctx context.Context, q database.Querier, mergedID string) (database.FileTotals, error) {
	var ft database.FileTotals
	power, err := mergedStreamPower(ctx, q, mergedID)
	if err != nil {
		return ft, err
	}
	rows, err := q.Query(ctx, `
		UPDATE activities a SET
			min_speed_ms          = COALESCE(sub.min_speed, a.min_speed_ms),
			avg_heart_rate        = COALESCE(sub.avg_hr,    a.avg_heart_rate),
			max_heart_rate        = COALESCE(sub.max_hr,    a.max_heart_rate),
			min_heart_rate        = COALESCE(sub.min_hr,    a.min_heart_rate),
			avg_power_w           = COALESCE($2::int,      a.avg_power_w),
			max_power_w           = COALESCE($3::int,      a.max_power_w),
			min_power_w           = COALESCE($4::int,      a.min_power_w),
			normalized_power_w    = COALESCE($5::int,      a.normalized_power_w),
			avg_cadence           = COALESCE(sub.avg_cad,   a.avg_cadence),
			max_cadence           = COALESCE(sub.max_cad,   a.max_cadence),
			avg_temperature_c     = COALESCE(sub.avg_temp,  a.avg_temperature_c),
			min_temperature_c     = COALESCE(sub.min_temp,  a.min_temperature_c),
			max_temperature_c     = COALESCE(sub.max_temp,  a.max_temperature_c),
			avg_altitude_m        = COALESCE(sub.avg_alt,   a.avg_altitude_m),
			max_elevation_m       = COALESCE(sub.max_alt,   a.max_elevation_m),
			min_elevation_m       = COALESCE(sub.min_alt,   a.min_elevation_m)
		FROM (
			SELECT
				MAX(distance_m)::double precision                            AS max_dist,
				AVG(speed_ms) FILTER (WHERE speed_ms IS NOT NULL)::real      AS avg_speed,
				MAX(speed_ms)                                                AS max_speed,
				MIN(speed_ms) FILTER (WHERE speed_ms > 0)                    AS min_speed,
				AVG(heart_rate) FILTER (WHERE heart_rate IS NOT NULL)::int   AS avg_hr,
				MAX(heart_rate)                                              AS max_hr,
				MIN(heart_rate) FILTER (WHERE heart_rate > 0)                AS min_hr,
				AVG(cadence) FILTER (WHERE cadence > 0)::int                 AS avg_cad,
				MAX(cadence) FILTER (WHERE cadence > 0)                      AS max_cad,
				AVG(temperature_c) FILTER (WHERE temperature_c IS NOT NULL)::real AS avg_temp,
				MIN(temperature_c) FILTER (WHERE temperature_c IS NOT NULL)   AS min_temp,
				MAX(temperature_c) FILTER (WHERE temperature_c IS NOT NULL)   AS max_temp,
				AVG(altitude_m) FILTER (WHERE altitude_m IS NOT NULL)::real   AS avg_alt,
				MAX(altitude_m)    FILTER (WHERE altitude_m IS NOT NULL)      AS max_alt,
				MIN(altitude_m)    FILTER (WHERE altitude_m IS NOT NULL)      AS min_alt
			FROM activity_streams WHERE activity_id = $1
		) sub
		WHERE a.id = $1
		RETURNING sub.max_dist, sub.avg_speed::double precision, sub.max_speed::double precision`,
		mergedID, positiveWatts(power.AvgW), positiveWatts(float64(power.MaxW)), positiveWatts(float64(power.MinW)), positiveWatts(power.NormalizedW),
	)
	if err != nil {
		return ft, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return ft, err
		}
		return ft, fmt.Errorf("merged activity %s not found", mergedID)
	}
	if err := rows.Scan(&ft.DistanceM, &ft.AvgSpeedMS, &ft.MaxSpeedMS); err != nil {
		return ft, err
	}
	rows.Close()
	return ft, rows.Err()
}

// mergedStreamPower summarizes the power of the merged streams; the zero value
// stands for no power measurement.
func mergedStreamPower(ctx context.Context, q database.Querier, mergedID string) (pmc.PowerTotals, error) {
	kind, err := database.LoadRecordingKind(ctx, q, mergedID)
	if err != nil {
		return pmc.PowerTotals{}, fmt.Errorf("load recording kind: %w", err)
	}
	kind.Merged = true
	rows, err := q.Query(ctx, `SELECT time, power_w, `+database.DeveloperPowerSQL+`
		FROM activity_streams WHERE activity_id = $1 ORDER BY time`, mergedID)
	if err != nil {
		return pmc.PowerTotals{}, fmt.Errorf("load merged power: %w", err)
	}
	points, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (p model.StreamPoint, err error) {
		var developer *float64
		err = row.Scan(&p.Time, &p.PowerW, &developer)
		activityutil.SetDeveloperPower(&p, developer)
		return p, err
	})
	if err != nil {
		return pmc.PowerTotals{}, fmt.Errorf("load merged power: %w", err)
	}
	activityutil.FillStreamPower(points, kind)
	totals, _ := pmc.PowerTotalsOf(points)
	return totals, nil
}

// positiveWatts returns whole watts, nil for none.
func positiveWatts(watts float64) *int {
	if watts <= 0 {
		return nil
	}
	return new(int(math.Round(watts)))
}

// applyFusionTotals stores the merged activity's totals through the totals
// write path: it carries the GPS source's distance decision over
// (gpsSourceID is empty for fused GPS) and re-evaluates the merged
// activity on its own stream. It must run after the time window,
// memberships and group integration, so the check sees
// the final window, the fused sources are not taken for multisport
// children and group siblings are current.
func (h *Handler) applyFusionTotals(ctx context.Context, tx pgx.Tx, mergedID, gpsSourceID string, totals *database.FileTotals) (database.TotalsChange, error) {
	if gpsSourceID != "" {
		if _, err := database.CarryOverDistanceDecisionTx(ctx, tx, gpsSourceID, mergedID); err != nil {
			return database.TotalsChange{}, fmt.Errorf("carry over distance decision: %w", err)
		}
	}
	return h.DB.ApplyActivityTotalsTx(ctx, tx, mergedID, database.TotalsOptions{File: totals})
}

func coalesceF64(a, b *float64) *float64 {
	if a != nil {
		return a
	}
	return b
}

// computeElevationFromStreams filters missing samples before applying a
// 3 m dead band (Garmin/Strava convention). The time limit allows short
// dropouts but avoids bridging long gaps between recordings. Only a
// qualifying delta replaces the metadata source's elevation totals.
func (h *Handler) computeElevationFromStreams(ctx context.Context, tx database.Querier, activityID string) (gain, loss float64, hasData bool, err error) {
	const (
		deadBandM          = 3.0
		maxElevationGapSec = 120.0 // gaps > 120 s between altitude samples are excluded (R4-9)
	)
	err = tx.QueryRow(ctx, `
		WITH non_null AS (
			SELECT altitude_m, time
			FROM activity_streams
			WHERE activity_id = $1 AND altitude_m IS NOT NULL
			ORDER BY time
		),
		diffs AS (
			SELECT
				altitude_m - LAG(altitude_m) OVER (ORDER BY time) AS delta,
				EXTRACT(EPOCH FROM (time - LAG(time) OVER (ORDER BY time))) AS time_delta_s
			FROM non_null
		),
		filtered AS (
			SELECT delta
			FROM diffs
			WHERE delta IS NOT NULL AND ABS(delta) > $2
			  AND time_delta_s IS NOT NULL AND time_delta_s <= $3
		)
		SELECT
			COALESCE(SUM(delta) FILTER (WHERE delta > 0), 0)::double precision,
			COALESCE(-SUM(delta) FILTER (WHERE delta < 0), 0)::double precision,
			COUNT(*) > 0
		FROM filtered
	`, activityID, deadBandM, maxElevationGapSec).Scan(&gain, &loss, &hasData)
	return
}
