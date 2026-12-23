package database

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Reasons why a restore left its workshop records out. The restore keeps
// the account's own history and restores everything else.
const (
	// The archive's workshop history differs from the account's history.
	WorkshopRestoreHistoryDiffers = "history_differs"
	// An archive from before the workshop history would add equipment to
	// an account that keeps its equipment in the history.
	WorkshopRestoreLegacyIntoHistory = "legacy_into_history"
	// The account holds equipment of its own that has not switched yet; it
	// switches as usual, and the archive's history cannot join it.
	WorkshopRestoreOwnEquipment = "own_equipment"
	// Records of the archive could not be restored, so its history could
	// not be completed; the restored equipment switches like an archive
	// from before the workshop history.
	WorkshopRestoreIncomplete = "incomplete_archive"
)

// WorkshopRestoreNotice is a review point about a restore.
type WorkshopRestoreNotice struct {
	ID         string         `json:"id"`
	Reason     string         `json:"reason"`
	ExportedAt *time.Time     `json:"exportedAt,omitempty"`
	RecordedAt time.Time      `json:"recordedAt"`
	Details    map[string]any `json:"details"`
}

// RecordWorkshopRestoreNotice stores a notice for the restore of an archive
// of the source account archive identifies. Another archive of that account
// with the same outcome reopens its notice instead of adding another one.
func RecordWorkshopRestoreNotice(ctx context.Context, q Querier, userID, archive, reason string, exportedAt *time.Time, details map[string]any) error {
	if details == nil {
		details = map[string]any{}
	}
	body, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `INSERT INTO workshop_restore_notices(user_id,archive,reason,exported_at,details) VALUES($1,$2,$3,$4,$5)
 ON CONFLICT (user_id,archive,reason) DO UPDATE SET exported_at=excluded.exported_at, details=excluded.details,
   recorded_at=now(), dismissed_at=NULL`, userID, archive, reason, exportedAt, body)
	if err != nil {
		return fmt.Errorf("record workshop restore notice: %w", err)
	}
	return nil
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

// DismissWorkshopRestoreNotice closes a restore notice of userID.
func (db *DB) DismissWorkshopRestoreNotice(ctx context.Context, userID, id string) error {
	return db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE workshop_restore_notices SET dismissed_at=coalesce(dismissed_at,now())
 WHERE user_id=$1 AND id=$2`, userID, id)
		if err != nil {
			return fmt.Errorf("dismiss workshop restore notice: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrWorkshopTarget
		}
		return nil
	})
}
