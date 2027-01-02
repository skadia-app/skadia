package database

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The view of others counts and draws with the same database functions as the
// owner's map. Zones and releases are read each time.

const sharedMapSummarySQL = `
SELECT count(DISTINCT outing_id), count(DISTINCT outing_id) FILTER (WHERE shared)
FROM skadia_map_shared_matches($1, ARRAY(
	SELECT DISTINCT activity_id FROM heatmap_lines WHERE user_id = $1 AND activity_id IS NOT NULL
), $2)`

// SharedMapSummary counts the trips that the owner's map shows with these
// filters, and those of them that others may see.
func (db *DB) SharedMapSummary(ctx context.Context, userID string, filters map[string]string) (out model.SharedMapSummary, err error) {
	err = withUserTx(ctx, db.Pool, userID, requestReadSnapshot, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, sharedMapSummarySQL, userID, filters).Scan(&out.Total, &out.Shared)
	})
	return out, err
}

// SharedMapTile draws a tile of the owner's map as others may see it: only
// released trips, without the parts in active private zones.
func (db *DB) SharedMapTile(ctx context.Context, userID string, z, x, y uint32, filters map[string]string) (tile []byte, err error) {
	err = withUserTx(ctx, db.Pool, userID, requestReadSnapshot, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT skadia_map_tile($1, $2, $3, $4, $5, true)`, userID, z, x, y, filters).Scan(&tile)
	})
	return tile, err
}
