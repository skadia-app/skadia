package database

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) GetUserMapViewport(ctx context.Context, userID string) (*model.MapViewport, error) {
	var raw []byte
	if err := db.Pool.QueryRow(ctx, `SELECT map_viewport FROM users WHERE id=$1 AND deleted_at IS NULL AND is_active`, userID).Scan(&raw); err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, nil
	}
	return model.ParseMapViewport(raw)
}

func (db *DB) SetUserMapViewport(ctx context.Context, userID string, viewport *model.MapViewport) error {
	var value any
	if viewport != nil {
		normalized, err := model.NormalizeMapViewport(*viewport)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(normalized)
		if err != nil {
			return err
		}
		value = raw
	}
	tag, err := db.Pool.Exec(ctx, `UPDATE users SET map_viewport=$2 WHERE id=$1 AND deleted_at IS NULL AND is_active`, userID, value)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return pgx.ErrNoRows
	}
	return nil
}
