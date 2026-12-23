package database

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// WorkshopRestoreNotice is a review point about a restore.
type WorkshopRestoreNotice struct {
	ID         string         `json:"id"`
	Reason     string         `json:"reason"`
	ExportedAt *time.Time     `json:"exportedAt,omitempty"`
	RecordedAt time.Time      `json:"recordedAt"`
	Details    map[string]any `json:"details"`
}

func loadWorkshopRestoreNotices(ctx context.Context, q Querier, userID string) ([]WorkshopRestoreNotice, error) {
	rows, err := q.Query(ctx, `SELECT id::text,reason,exported_at,recorded_at,details FROM workshop_restore_notices
 WHERE user_id=$1 AND dismissed_at IS NULL ORDER BY recorded_at,id`, userID)
	if err != nil {
		return nil, fmt.Errorf("read workshop restore notices: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (WorkshopRestoreNotice, error) {
		var n WorkshopRestoreNotice
		var details []byte
		if err := row.Scan(&n.ID, &n.Reason, &n.ExportedAt, &n.RecordedAt, &details); err != nil {
			return n, err
		}
		return n, json.Unmarshal(details, &n.Details)
	})
}
