package database

import (
	"context"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) GetUserSportColors(ctx context.Context, userID string) (map[string]string, error) {
	var colors map[string]string
	err := db.Pool.QueryRow(ctx, `SELECT sport_colors FROM users
		WHERE id = $1 AND deleted_at IS NULL AND is_active`, userID).Scan(&colors)
	return colors, err
}

// PatchUserSportColors merges against the locked row so concurrent edits to
// different sports survive. Strip nulls after merging to remove individual keys.
func (db *DB) PatchUserSportColors(ctx context.Context, userID string, changes map[string]any, reset bool) (map[string]string, error) {
	if err := model.ValidateSportColors(changes, true); err != nil {
		return nil, err
	}
	var colors map[string]string
	err := db.Pool.QueryRow(ctx, `UPDATE users
		SET sport_colors = jsonb_strip_nulls(
			(CASE WHEN $2 THEN '{}'::jsonb ELSE sport_colors END) || $3::jsonb)
		WHERE id = $1 AND deleted_at IS NULL AND is_active
		RETURNING sport_colors`, userID, reset, changes).Scan(&colors)
	return colors, err
}
