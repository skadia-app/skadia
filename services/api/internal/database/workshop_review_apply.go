package database

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Acquire after the account writer lock, before any gear row locks. A
// primary-role deletion can also update the activity's processing state.
func lockWorkshopConversionActivities(ctx context.Context, tx pgx.Tx, owner string, conversions []workshop.Conversion) error {
	var ids []string
	for _, v := range conversions {
		for _, a := range v.Assignments {
			ids = append(ids, a.ActivityID)
		}
	}
	return lockWorkshopActivities(ctx, tx, owner, ids)
}

func lockWorkshopActivities(ctx context.Context, tx pgx.Tx, owner string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `SELECT id FROM activities WHERE user_id=$1 AND id=ANY($2::uuid[]) ORDER BY id FOR UPDATE`, owner, ids)
	return err
}

// Only the newly approved operations are written. The caller has compared
// the fresh digest, inserted new parts and holds all owner inventory locks.
// A stale dependency aborts the same transaction as the journal append.
func applyWorkshopConversions(ctx context.Context, tx pgx.Tx, owner string, conversions []workshop.Conversion) error {
	for _, v := range conversions {
		if err := v.Validate(workshop.Target{Kind: workshop.GearTarget, ID: v.SourceGearID}); err != nil {
			return invalidWorkshop(WorkshopInvalidData, err)
		}
		if v.Action == "keep" {
			tag, err := tx.Exec(ctx, `UPDATE gear SET type=$4,scope=$5,garmin_type_settled=`+garminTypeSettledSQL(`true`)+` WHERE user_id=$1 AND id=$2 AND type=$3
 AND `+workshop.ConfirmedSQL, owner, v.SourceGearID, v.SourceTypeKey, v.TypeKey, v.Scope)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return ErrWorkshopStale
			}
			continue
		}
		if err := applyWorkshopConversion(ctx, tx, owner, v); err != nil {
			return err
		}
	}
	return nil
}

func applyWorkshopConversion(ctx context.Context, tx pgx.Tx, owner string, v workshop.Conversion) error {
	blockers, err := workshopConversionDependencies(ctx, tx, owner, v.SourceGearID)
	if err != nil {
		return err
	}
	if len(blockers) > 0 {
		return ErrWorkshopStale
	}
	current := v
	if err := loadWorkshopConversionEvidence(ctx, tx, owner, &current); err != nil {
		return err
	}
	if len(v.Assignments) != len(current.Assignments) || len(v.Assignments) > 0 && !reflect.DeepEqual(v.Assignments, current.Assignments) ||
		!slices.Equal(v.DocumentIDs, current.DocumentIDs) {
		return ErrWorkshopStale
	}
	// Retain original purchase, document provenance and UUID. Reimport of the
	// same source still finds this row. It is no longer available as equipment.
	tag, err := tx.Exec(ctx, `UPDATE gear SET review_status='converted',status='retired',is_retired=true
 WHERE user_id=$1 AND id=$2 AND type=$3 AND `+workshop.ConfirmedSQL+`
 AND EXISTS(SELECT FROM gear_components WHERE user_id=$1 AND id=$4 AND `+workshop.ConfirmedSQL+`)`,
		owner, v.SourceGearID, v.SourceTypeKey, v.PartID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrWorkshopStale
	}
	deleted, err := moveConvertedEvidenceTx(ctx, tx, owner, v.SourceGearID, v.PartID)
	if err != nil {
		return err
	}
	if deleted != int64(len(v.Assignments)) {
		return ErrWorkshopStale
	}
	return nil
}

// moveConvertedEvidenceTx releases what refers to gear that became a part:
// its documents follow the part, activities and segment efforts no longer
// name it. Imports no longer offer the gear either, so what the user took off
// activities and the proposals that a later choice answered go as well. The
// result counts the removed activity assignments.
func moveConvertedEvidenceTx(ctx context.Context, tx pgx.Tx, owner, gearID, partID string) (int64, error) {
	if _, err := tx.Exec(ctx, `UPDATE gear_documents SET gear_id=NULL,component_id=coalesce(component_id,$3)
 WHERE user_id=$1 AND gear_id=$2`, owner, gearID, partID); err != nil {
		return 0, fmt.Errorf("move documents of converted gear: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE segment_efforts SET gear_id=NULL WHERE user_id=$1 AND gear_id=$2`, owner, gearID); err != nil {
		return 0, fmt.Errorf("release segment efforts of converted gear: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM activity_gear_removals r USING activities a WHERE a.id=r.activity_id AND a.user_id=$1 AND r.gear_id=$2`, owner, gearID); err != nil {
		return 0, fmt.Errorf("drop removals of converted gear: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM workshop_assignment_reviews WHERE user_id=$1 AND gear_id=$2`, owner, gearID); err != nil {
		return 0, fmt.Errorf("drop proposals of converted gear: %w", err)
	}
	tag, err := tx.Exec(ctx, `DELETE FROM activity_gear_assignments WHERE user_id=$1 AND gear_id=$2`, owner, gearID)
	if err != nil {
		return 0, fmt.Errorf("release activities of converted gear: %w", err)
	}
	return tag.RowsAffected(), nil
}
