package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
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
			if err != nil || len(ids) == 0 {
				return nil, nil, errors.New("failed to resolve multisport sources")
			}
		}
		tracks[id] = ids
		streamIDs = append(streamIDs, ids...)
	}

	return tracks, streamIDs, nil
}

// Build the entire timeline in a transaction-local table. Overlays can
// update it even when the source streams are compressed. Publish the
// finished rows and widen the stream time range together.
func (h *Handler) mergeFusionStreamsTx(ctx context.Context, tx pgx.Tx, input *fusionMergeInput, mergedID string) error {
	req := input.req
	tracks, streamIDs, err := input.streamTracks(ctx, tx)
	if err != nil {
		return err
	}
	tempName, err := createTempMergedStreams(ctx, tx)
	if err != nil {
		slog.Error("fusion-merge: create temp table failed", "error", err)
		return errors.New("failed to create temp table")
	}

	if err := insertUnifiedTimelineInto(ctx, tx, tempName, mergedID, streamIDs); err != nil {
		slog.Error("fusion-merge: build unified timeline failed", "error", err)
		return errors.New("failed to build unified timeline")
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
			if err := h.fuseGPSTracks(ctx, tx, tempName, mergedID, sources, tracks, config); err != nil {
				return err
			}
		} else if err := fusionMergeGPSFromSource(ctx, tx, tempName, tracks[gps][0]); err != nil {
			slog.Error("fusion-merge: GPS merge failed", "error", err)
			return errors.New("GPS merge failed")
		}
	}
	for field, sourceID := range req.FieldMap {
		if field == "gps" {
			continue
		}
		col := validStreamFields[field]
		for _, id := range tracks[sourceID] {
			if err := fusionMergeStreamColumn(ctx, tx, tempName, id, col); err != nil {
				slog.Error("fusion-merge: stream column merge failed", "field", field, "col", col, "error", err)
				return fmt.Errorf("merge field %s failed", field)
			}
		}
	}

	if err := finalizeStreamsMerge(ctx, tx, tempName, mergedID); err != nil {
		slog.Error("fusion-merge: finalize streams merge failed", "error", err)
		return errors.New("failed to finalize streams")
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
			`SELECT DISTINCT time FROM activity_streams WHERE activity_id = $%d`, paramIdx))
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
		`INSERT INTO %s SELECT * FROM activity_streams WHERE activity_id = $1 ORDER BY time ASC`,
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
	query := fmt.Sprintf(`
		UPDATE %s t
		SET %s = s.%s
		FROM (
			SELECT DISTINCT ON (time) time, %s
			FROM activity_streams
			WHERE activity_id = $1
			  AND %s IS NOT NULL
			ORDER BY time, %s DESC
		) s
		WHERE t.time = s.time`,
		tempName, column, column, column, column, column)
	_, err := q.Exec(ctx, query, sourceID)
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
			WHERE activity_id = $1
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

// Empty streams keep the time bounds copied from the metadata source.
func updateFusionWindowTx(ctx context.Context, tx pgx.Tx, mergedID string) {
	if _, err := tx.Exec(ctx, `
		UPDATE activities SET
			started_at = COALESCE((SELECT MIN(time) FROM activity_streams WHERE activity_id = $1), started_at),
			ended_at   = COALESCE((SELECT MAX(time) FROM activity_streams WHERE activity_id = $1), ended_at)
		WHERE id = $1`, mergedID); err != nil {
		slog.Warn("fusion-merge: update time bounds failed", "error", err)
	}
}
