package handler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/fusion"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// validStreamFields maps each supported selection to a stream column.
// GPS is a bundle of fields and gets its own overlay.
var validStreamFields = map[string]string{
	// Core fields
	"hr":          "heart_rate",
	"power":       "power_w",
	"cadence":     "cadence",
	"temperature": "temperature_c",
	"gps":         "gps",
	"altitude":    "altitude_m",
	"speed":       "speed_ms",
	// Running Dynamics
	"gct":                  "ground_contact_time_ms",
	"vertical_oscillation": "vertical_oscillation_mm",
	"stance_time":          "stance_time_percent",
	"step_length":          "step_length_mm",
	"left_right_balance":   "left_right_balance",
	// Pedal Analytics
	"torque_effectiveness_l": "left_torque_effectiveness_pct",
	"torque_effectiveness_r": "right_torque_effectiveness_pct",
	"pedal_smoothness_l":     "left_pedal_smoothness_pct",
	"pedal_smoothness_r":     "right_pedal_smoothness_pct",
}

// Expand multisport legs only for stream reads. The recording IDs still
// identify the sources in the request, audit record and memberships.
func (m *fusionMergeInput) streamTracks(ctx context.Context, tx database.Querier) (map[string][]string, []string, error) {
	tracks := make(map[string][]string, len(m.req.Sources))
	var streamIDs []string
	for _, id := range m.req.Sources {
		ids := []string{id}
		if m.activities[id].SportType == "multisport" {
			var err error
			ids, err = database.FusionTrackIDsOn(ctx, tx, m.userID, id)
			if err != nil {
				return nil, nil, err
			}
			if len(ids) == 0 {
				return nil, nil, errors.New("no multisport tracks")
			}
		}
		tracks[id] = ids
		streamIDs = append(streamIDs, ids...)
	}

	return tracks, streamIDs, nil
}

// Keep the database cause for conflict detection and diagnostics. Only
// the public message belongs in the response.
type fusionStreamError struct {
	public string
	cause  error
}

func (e *fusionStreamError) Error() string { return e.public + ": " + e.cause.Error() }
func (e *fusionStreamError) Unwrap() error { return e.cause }

// Build the entire timeline in a transaction-local table. Overlays can
// update it even when the source streams are compressed. Publish the
// finished rows and widen the stream time range together.
func (h *Handler) mergeFusionStreamsTx(ctx context.Context, tx pgx.Tx, input *fusionMergeInput, mergedID string) *fusionStreamError {
	req := input.req
	tracks, streamIDs, err := input.streamTracks(ctx, tx)
	if err != nil {
		return &fusionStreamError{"failed to resolve multisport sources", err}
	}
	tempName, err := createTempMergedStreams(ctx, tx)
	if err != nil {
		return &fusionStreamError{"failed to create temp table", err}
	}

	if err := insertUnifiedTimelineInto(ctx, tx, tempName, mergedID, streamIDs); err != nil {
		return &fusionStreamError{"failed to build unified timeline", err}
	}

	// GPS includes altitude, so a separate altitude selection must always
	// run after it, independently of map iteration order.
	if gps := req.FieldMap["gps"]; gps != "" {
		if gps == "fuse" || len(tracks[gps]) > 1 {
			// Stitch each recording's legs before comparing recorders, so the
			// primary selection applies across every leg of the same recording.
			sources, config := req.Sources, req.GPSFusionConfig
			if gps != "fuse" {
				sources, config = []string{gps}, nil
			}
			err = h.fuseGPSTracks(ctx, tx, tempName, mergedID, sources, tracks, config)
		} else {
			err = fusionMergeGPSFromSource(ctx, tx, tempName, tracks[gps][0])
		}
		if err != nil {
			return &fusionStreamError{"GPS merge failed", err}
		}
	}
	for field, sourceID := range req.FieldMap {
		if field == "gps" {
			continue
		}
		col := validStreamFields[field]
		for _, id := range tracks[sourceID] {
			if err := fusionMergeStreamColumn(ctx, tx, tempName, id, col); err != nil {
				return &fusionStreamError{fmt.Sprintf("merge field %s failed", field), err}
			}
		}
	}

	if err := finalizeStreamsMerge(ctx, tx, tempName, mergedID); err != nil {
		return &fusionStreamError{"failed to finalize streams", err}
	}

	return nil
}

func createTempMergedStreams(ctx context.Context, q database.Querier) (string, error) {
	tempName := fmt.Sprintf("merged_streams_tmp_%s", strings.ReplaceAll(uuid.New().String(), "-", ""))
	if _, err := q.Exec(ctx, fmt.Sprintf(
		`CREATE TEMP TABLE %s (LIKE activity_streams INCLUDING DEFAULTS INCLUDING CONSTRAINTS INCLUDING GENERATED) ON COMMIT DROP`, tempName,
	)); err != nil {
		return "", fmt.Errorf("create temp table: %w", err)
	}
	if _, err := q.Exec(ctx, fmt.Sprintf(
		`CREATE UNIQUE INDEX ON %s (activity_id, time)`, tempName,
	)); err != nil {
		return "", fmt.Errorf("create unique index on temp table: %w", err)
	}
	return tempName, nil
}

func insertUnifiedTimelineInto(ctx context.Context, q database.Querier, tempName, mergedID string, sourceIDs []string) error {
	if len(sourceIDs) == 0 {
		return nil
	}

	args := make([]any, 0, len(sourceIDs)+1)
	args = append(args, mergedID)

	var unions []string
	for i, id := range sourceIDs {
		paramIdx := i + 2
		unions = append(unions, fmt.Sprintf(
			`SELECT DISTINCT time FROM activity_streams WHERE activity_id = $%d`+fusion.StreamWindowSQL, paramIdx))
		args = append(args, id)
	}

	query := fmt.Sprintf(`
		INSERT INTO %s (activity_id, time)
		SELECT $1, t.time FROM (
			%s
		) t
		GROUP BY t.time
		ORDER BY t.time ASC`,
		tempName, strings.Join(unions, " UNION ALL "))

	_, err := q.Exec(ctx, query, args...)
	return err
}

// The target and staging tables have the same column order. Copy the full
// row before changing its activity ID so new stream columns survive.
func copyTargetStreamsInto(ctx context.Context, q database.Querier, tempName, mergedID, targetID string) error {
	if _, err := q.Exec(ctx, fmt.Sprintf(
		`INSERT INTO %s SELECT * FROM activity_streams WHERE activity_id = $1`+fusion.StreamWindowSQL+` ORDER BY time ASC`,
		tempName,
	), targetID); err != nil {
		return fmt.Errorf("copy target streams: %w", err)
	}
	if _, err := q.Exec(ctx, fmt.Sprintf(
		`UPDATE %s SET activity_id = $1`, tempName,
	), mergedID); err != nil {
		return fmt.Errorf("rewrite activity_id in temp: %w", err)
	}
	return nil
}

func finalizeStreamsMerge(ctx context.Context, q database.Querier, tempName, mergedID string) error {
	// The time span of the rows written widens the merged activity's stream
	// time range (min/max are NULL for an empty TEMP TABLE: nothing to widen).
	var lo, hi *time.Time
	if err := q.QueryRow(ctx, fmt.Sprintf(
		`SELECT min(time), max(time) FROM %s`, tempName,
	)).Scan(&lo, &hi); err != nil {
		return fmt.Errorf("stream time span of the merge: %w", err)
	}
	if _, err := q.Exec(ctx, fmt.Sprintf(
		`INSERT INTO activity_streams SELECT * FROM %s ORDER BY time ASC`, tempName,
	)); err != nil {
		return err
	}
	return database.BumpStreamsRevWidenTx(ctx, q, mergedID, lo, hi)
}

// Only validated column names from validStreamFields may enter the query.
func fusionMergeStreamColumn(ctx context.Context, q database.Querier, tempName, sourceID, column string) error {
	if column == "power_w" {
		return fusionMergeStreamPower(ctx, q, tempName, sourceID)
	}
	query := fmt.Sprintf(`
		UPDATE %s t
		SET %s = s.%s
		FROM (
			SELECT DISTINCT ON (time) time, %s
			FROM activity_streams
			WHERE activity_id = $1`+fusion.StreamWindowSQL+`
			  AND %s IS NOT NULL
			ORDER BY time, %s DESC
		) s
		WHERE t.time = s.time`,
		tempName, column, column, column, column, column)
	_, err := q.Exec(ctx, query, sourceID)
	return err
}

// fusionMergeStreamPower copies both power channels of the source, the device
// and the developer field: which one applies is decided on reading
// (activityutil.FillPower). A channel the source does not have at a point is
// removed there.
func fusionMergeStreamPower(ctx context.Context, q database.Querier, tempName, sourceID string) error {
	_, err := q.Exec(ctx, fmt.Sprintf(`
		UPDATE %[1]s t
		SET power_w = s.power_w,
		    developer_fields = CASE
		        WHEN s.developer IS NULL THEN NULLIF(t.developer_fields - '%[2]s', '{}'::jsonb)
		        ELSE COALESCE(t.developer_fields, jsonb_strip_nulls(jsonb_build_object('%[3]s', s.format)))
		             || jsonb_build_object('%[2]s', s.developer)
		    END
		FROM (
			SELECT time, MAX(power_w) AS power_w, MAX(developer) AS developer, MAX(format) AS format
			FROM (
				SELECT activity_id, time, power_w, %[4]s AS developer,
				       (developer_fields->>'%[3]s')::float8 AS format
				FROM activity_streams
			) activity_streams
			WHERE activity_id = $1%[5]s
			  AND (power_w IS NOT NULL OR developer IS NOT NULL)
			GROUP BY time
		) s
		WHERE t.time = s.time`, tempName, model.DeveloperPowerField, model.DeveloperFieldsFormatKey,
		database.DeveloperPowerSQL, fusion.StreamWindowSQL), sourceID)
	return err
}

func fusionMergeGPSFromSource(ctx context.Context, q database.Querier, tempName, sourceID string) error {
	// Copy the whole GPS package (position + derived metrics) in one UPDATE.
	// Without distance_m/speed_ms/altitude_m the merged activity's stream chart has
	// no x-axis (all points collapse at distance=0) and no speed/pace curve.
	// altitude_m is included here even though it has its own FieldMap key — the
	// separate "altitude" overlay runs afterwards and overwrites this value when
	// the user picked a different source for altitude.
	_, err := q.Exec(ctx, fmt.Sprintf(`
		UPDATE %s t
		SET lat            = s.lat,
		    lng            = s.lng,
		    altitude_m     = COALESCE(s.altitude_m,     t.altitude_m),
		    distance_m     = COALESCE(s.distance_m,     t.distance_m),
		    speed_ms       = COALESCE(s.speed_ms,       t.speed_ms),
		    gps_accuracy_m = COALESCE(s.gps_accuracy_m, t.gps_accuracy_m),
		    heading        = COALESCE(s.heading,        t.heading)
		FROM (
			SELECT DISTINCT ON (time)
			       time, lat, lng, altitude_m, distance_m, speed_ms, gps_accuracy_m, heading
			FROM activity_streams
			WHERE activity_id = $1`+fusion.StreamWindowSQL+`
			  AND lat IS NOT NULL
			  AND lng IS NOT NULL
			ORDER BY time,
			         altitude_m DESC NULLS LAST,
			         distance_m DESC NULLS LAST,
			         speed_ms DESC NULLS LAST,
			         gps_accuracy_m ASC NULLS LAST,
			         heading DESC NULLS LAST,
			         lat, lng
		) s
		WHERE t.time = s.time`, tempName),
		sourceID)
	return err
}

func fusionSourceWindow(a *model.Activity) activitytime.Window {
	w, _ := activitytime.Stored(a.StartedAt, a.EndedAt, a.ElapsedTimeS, a.TimerTimeS)
	return w
}

// Unsampled starts, ends and summary-only recordings contribute to the
// window. Samples may extend it for a legacy recording missing its end.
// Parallel recorders describe one activity. Use the complete metadata
// recorder first, then a complete recorder in request order. Keep the timer
// and its transitions together, never infer them from partial recorders.
func updateFusionWindowTx(ctx context.Context, tx pgx.Tx, p *fusionFinalizeParams) error {
	windows := make([]activitytime.Window, 0, len(p.allSourceIDs)+1)
	for _, id := range p.allSourceIDs {
		a := p.activities[id]
		w := fusionSourceWindow(a)
		windows = append(windows, w)
		original := fusionOriginal{source: a, windows: []activitytime.Window{w}}
		if a.SportType == "multisport" {
			rows, err := tx.Query(ctx, `SELECT a.started_at,a.ended_at,a.elapsed_time_s,
           a.file_id,a.file_hash,a.original_file_format
      FROM activities a WHERE a.parent_id=$1 AND a.user_id=$2
       AND NOT EXISTS(SELECT FROM activity_fusion_memberships m WHERE m.source_id=a.id)
      ORDER BY a.started_at,a.id`, id, p.userID)
			if err != nil {
				return err
			}
			legs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*model.Activity, error) {
				var leg model.Activity
				err := row.Scan(&leg.StartedAt, &leg.EndedAt, &leg.ElapsedTimeS, &leg.FileID, &leg.FileHash, &leg.OriginalFileFormat)
				return &leg, err
			})
			if err != nil {
				return err
			}
			if len(legs) > 0 {
				original.windows = nil
				for _, leg := range legs {
					lw := fusionSourceWindow(leg)
					original.windows = append(original.windows, lw)
					windows = append(windows, lw)
					if a.FileID == nil {
						p.originals = append(p.originals, fusionOriginal{source: leg, windows: []activitytime.Window{lw}})
					}
				}
				if a.FileID == nil {
					continue
				}
			}
		}
		p.originals = append(p.originals, original)
	}
	var first, last *time.Time
	if err := tx.QueryRow(ctx, `SELECT min(time),max(time) FROM activity_streams WHERE activity_id=$1`, p.merged.ID).Scan(&first, &last); err != nil {
		return err
	}
	if first != nil && last != nil {
		windows = append(windows, activitytime.Window{Start: *first, End: *last})
	}
	span := activitytime.Union(windows)
	elapsed := span.Elapsed()
	var recorder string
	var timer *int
	for _, id := range append([]string{p.metadataSourceID}, p.allSourceIDs...) {
		if p.activities[id] == nil {
			continue
		}
		w := fusionSourceWindow(p.activities[id])
		if w.Start.Equal(span.Start) && w.End.Equal(span.End) && w.Known() {
			timer, recorder = w.Timer, id
			break
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE activities SET started_at=$3,ended_at=$4,elapsed_time_s=$5,timer_time_s=$6
    WHERE id=$1 AND user_id=$2`, p.merged.ID, p.userID, span.Start, span.End, elapsed, timer); err != nil {
		return err
	}
	if recorder == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO activity_events (activity_id,timestamp,event,event_type,event_group,data)
   SELECT $1,timestamp,event,event_type,event_group,data FROM activity_events
   WHERE activity_id=$2 AND event=0 AND timestamp BETWEEN $3 AND $4`, p.merged.ID, recorder, span.Start, span.End)
	return err
}
