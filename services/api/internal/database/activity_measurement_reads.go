package database

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ErrInvalidStreamValues is returned only after the requested activity has
// been authorized, preserving ownership-before-parameter error precedence.
var ErrInvalidStreamValues = errors.New("values must be effective or stored")

const measurementStoredSQL = `SELECT ` + streamPointColumnsSQL + `
    FROM public.skadia_activity_measurement_stream WHERE activity_id = $1`

var measurementEffectiveLoad = effectiveLoad{
	window:   effectiveFullCols + ` FROM public.skadia_activity_measurement_stream` + effectiveWindowFilterSQL,
	all:      measurementStoredSQL,
	allOrder: effectiveAllOrderSQL,
}

// withOwnedActivityMeasurementTx authorizes the root and reads all dependent
// rows under one account-bound snapshot. It never uses the pool inside read.
func (db *DB) withOwnedActivityMeasurementTx(ctx context.Context, userID, activityID, mode string, read func(pgx.Tx, string) error) error {
	if mode != "self" && mode != "stored" {
		return fmt.Errorf("unsupported activity measurement scope")
	}
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	scope := requestActivityScope{measurementID: activityID, measurementMode: mode}
	return db.withRequestActivityScope(ctx, userID, opts, scope, func(tx pgx.Tx, accountID string) error {
		var rootID string
		err := tx.QueryRow(ctx, `SELECT id::text FROM public.activities
            WHERE id = $1 AND user_id = $2`, activityID, accountID).Scan(&rootID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrActivityNotFound
		}
		if err != nil {
			return fmt.Errorf("check activity ownership: %w", err)
		}
		return withActivityDetailReadError(func(tx pgx.Tx) error { return read(tx, rootID) })(tx)
	})
}

// GetOwnedActivityStreams returns effective values by default, or all stored
// rows of the authorized recording sources when values is "stored". Parent
// authorization, source selection, bounds and derivation share one snapshot.
func (db *DB) GetOwnedActivityStreams(ctx context.Context, userID, activityID, values string) ([]model.StreamResponse, EffectiveStreamMeta, error) {
	mode := "self"
	if values == "stored" {
		mode = "stored"
	}
	var streams []model.StreamResponse
	var meta EffectiveStreamMeta
	err := db.withOwnedActivityMeasurementTx(ctx, userID, activityID, mode, func(tx pgx.Tx, rootID string) error {
		var err error
		switch values {
		case "", "effective":
			streams, meta, err = getEffectiveStreamsWithLoad(ctx, tx, rootID, measurementEffectiveLoad)
		case "stored":
			streams, err = getMeasurementStoredStreams(ctx, tx)
		default:
			return ErrInvalidStreamValues
		}
		return err
	})
	if err != nil {
		return nil, EffectiveStreamMeta{}, err
	}
	return streams, meta, nil
}

func getMeasurementStoredStreams(ctx context.Context, tx pgx.Tx) ([]model.StreamResponse, error) {
	rows, err := tx.Query(ctx, `SELECT activity_id::text
        FROM public.skadia_activity_measurement_sources
        ORDER BY source_started_at, activity_id`)
	if err != nil {
		return nil, fmt.Errorf("resolve activity measurement sources: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("scan activity measurement sources: %w", err)
	}
	streams := []model.StreamResponse{}
	for _, id := range ids {
		points, err := getStreamsWithQuery(ctx, tx, id, measurementStoredSQL)
		if err != nil {
			return nil, err
		}
		if len(ids) == 1 {
			streams = points
		} else {
			streams = append(streams, points...)
		}
	}
	if len(ids) > 1 {
		// Equal times retain the source order (start, ID), as in fusion.
		slices.SortStableFunc(streams, func(a, b model.StreamResponse) int { return a.Time.Compare(b.Time) })
	}
	return streams, nil
}
