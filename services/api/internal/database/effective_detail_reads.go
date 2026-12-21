package database

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetOwnedEffectiveLaps reads adjusted laps in the activity's account-bound transaction.
func (db *DB) GetOwnedEffectiveLaps(ctx context.Context, userID, activityID string) ([]model.LapResponse, []string, error) {
	var laps []model.LapResponse
	var fields []string
	err := db.withOwnedEffectiveDetailRequestTx(ctx, userID, activityID, func(tx pgx.Tx) error {
		var err error
		laps, fields, err = getEffectiveLaps(ctx, tx, activityID, queryRequestDetailWindow)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return laps, fields, nil
}

// GetOwnedEffectiveSplits reads adjusted splits and summaries in the activity's account-bound transaction.
func (db *DB) GetOwnedEffectiveSplits(ctx context.Context, userID, activityID string) ([]model.SplitResponse, []model.SplitSummaryResponse, []string, error) {
	var splits []model.SplitResponse
	var summaries []model.SplitSummaryResponse
	var fields []string
	err := db.withOwnedEffectiveDetailRequestTx(ctx, userID, activityID, func(tx pgx.Tx) error {
		var err error
		splits, summaries, fields, err = getEffectiveSplits(ctx, tx, activityID, queryRequestDetailWindow)
		return err
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return splits, summaries, fields, nil
}

// GetOwnedEffectiveSegmentLaps reads a page of adjusted segment laps in the activity's account-bound transaction.
func (db *DB) GetOwnedEffectiveSegmentLaps(ctx context.Context, userID, activityID string, limit, offset int) ([]model.SegmentLapRecord, []string, error) {
	var laps []model.SegmentLapRecord
	var fields []string
	err := db.withOwnedEffectiveDetailRequestTx(ctx, userID, activityID, func(tx pgx.Tx) error {
		var err error
		laps, fields, err = getEffectiveSegmentLaps(ctx, tx, activityID, limit, offset, queryRequestDetailWindow)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return laps, fields, nil
}

func (db *DB) withOwnedEffectiveDetailRequestTx(ctx context.Context, userID, activityID string, read func(pgx.Tx) error) error {
	// The window read from activities and the view's authoritative window
	// must use the same snapshot, including during trim or split updates.
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	return db.withRequestTxOptions(ctx, userID, opts, activityID,
		readOwnedActivity(ctx, activityID, withActivityDetailReadError(read)))
}

func queryRequestDetailWindow(ctx context.Context, q Querier, src model.EffectiveStreamSources) (pgx.Rows, error) {
	// The view authorizes the scoped activity and enforces its window. These
	// identical bounds let the planner prune chunks and never grant access.
	// As in queryEffectiveWindow, cache the description, not a prepared plan.
	return q.Query(ctx, `
		SELECT time, lat, lng, speed_ms, altitude_m, distance_m, gps_accuracy_m
		FROM public.skadia_activity_detail_stream
		WHERE time >= $1::timestamptz AND ($2::timestamptz IS NULL OR time <= $2)
		ORDER BY time ASC, distance_m ASC NULLS LAST`,
		pgx.QueryExecModeCacheDescribe, src.StartedAt, src.EndedAt,
	)
}
