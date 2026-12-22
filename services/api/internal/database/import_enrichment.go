package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// lockImportedActivity reads the current owner and tuple in totals lock order.
// Its caller already holds the activity-stream lock.
func lockImportedActivity(ctx context.Context, tx pgx.Tx, userID, id string) (*model.Activity, error) {
	if _, err := loadValueRowsForUpdate(ctx, tx, id); err != nil {
		return nil, err
	}
	var ownedID string
	if err := tx.QueryRow(ctx, `SELECT id::text FROM activities WHERE id=$1 AND user_id=$2 FOR UPDATE`, id, userID).Scan(&ownedID); err != nil {
		return nil, err
	}
	stored, err := getActivity(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if stored == nil || stored.UserID != userID {
		return nil, pgx.ErrNoRows
	}
	return stored, nil
}

// addImportedSportDetails uses the locked tuple, not the importer's older snapshot.
func addImportedSportDetails(ctx context.Context, tx pgx.Tx, stored *model.Activity, data *model.ActivityData, preserveSport bool) (*model.Activity, int, error) {
	fields := activityutil.ImportedSportFields(stored, data, preserveSport)
	if len(fields) == 0 {
		return stored, 0, nil
	}
	if err := updateEnrichmentFieldsExec(ctx, tx, stored.ID, "sport_type_is_manual IS NOT TRUE", fields); err != nil {
		return nil, 0, err
	}
	current, err := getActivity(ctx, tx, stored.ID)
	return current, len(fields), err
}

// EnrichImportedActivity commits missing scalar values, sport details and totals
// together. A concurrent manual choice is authoritative for movement time too.
func (db *DB) EnrichImportedActivity(ctx context.Context, userID, id string, data *model.ActivityData, preserveSport bool) (int, error) {
	if data == nil {
		return 0, nil
	}
	var change TotalsChange
	var submitted int
	snapshot := *data
	err := db.WithActivityStreamsLock(ctx, id, func(tx pgx.Tx) error {
		stored, err := lockImportedActivity(ctx, tx, userID, id)
		if err != nil {
			return err
		}
		fields := activityutil.ImportedEnrichmentFields(stored, data)
		for col := range activityutil.ImportedSportFields(stored, data, false) {
			delete(fields, col)
		}
		if err := updateEnrichmentFieldsSafeExec(ctx, tx, id, fields); err != nil {
			return err
		}
		current, count, err := addImportedSportDetails(ctx, tx, stored, data, preserveSport)
		if err != nil {
			return err
		}
		activityutil.RecomputeMovingTimeForSport(&snapshot, current.SportType, derefOr(current.SubType, ""))
		change, err = db.ApplyActivityTotalsTx(ctx, tx, id, TotalsOptions{File: FileTotalsFromData(&snapshot), FillMissingOnly: true})
		if err != nil {
			return fmt.Errorf("apply imported totals: %w", err)
		}
		submitted = len(fields) + count + len(change.Metrics)
		return nil
	})
	if err != nil {
		return 0, err
	}
	data.MovingTimeS, data.TotalsOrigins = snapshot.MovingTimeS, snapshot.TotalsOrigins
	return submitted, db.AfterTotalsChange(ctx, change)
}
