package dataimport

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

type deferredFK struct {
	table    string
	rowID    string
	column   string
	oldValue string
}

// runSingleTXPhase imports all tables for phase within a single DB transaction.
func (e *Engine) runSingleTXPhase(
	ctx context.Context,
	phase int,
	specs []tableSpec,
	input ImportInput,
	idMap *IDMap,
	schemaMap map[string][]targetColumn,
	exportMigration int,
	result *ImportResult,
	deferredFKs *[]deferredFK,
) error {
	tx, err := e.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("phase %d begin tx: %w", phase, err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Equipment and its records are written in phases 3, 4 and 6. Wait for
	// other workshop writers there instead of failing single rows.
	if phase == 3 || phase == 4 || phase == 6 {
		if err := database.LockWorkshopAssignmentsTx(ctx, tx, input.TargetUserID); err != nil {
			return err
		}
	}

	// Segments, places and regions are written in phase 3.
	if phase == 3 {
		if err := database.LockZonesForNewObjectsTx(ctx, tx, input.TargetUserID); err != nil {
			return err
		}
	}

	// Acquire the per-user tag/automation lifecycle advisory lock before any
	// table row locks in phases that mutate tags, junctions, or rules.
	if phase == 2 || phase == 6 || phase == 9 {
		if err := database.LockUserTagAutomationLifecycleTx(ctx, tx, input.TargetUserID); err != nil {
			return fmt.Errorf("phase %d lock tag automation lifecycle: %w", phase, err)
		}
	}
	if err := setImportUserRLS(ctx, tx, input.TargetUserID); err != nil {
		return fmt.Errorf("phase %d set RLS context: %w", phase, err)
	}

	if phase == 2 || phase == 6 {
		if err := setRestoringCountingTx(ctx, tx, true); err != nil {
			return err
		}
	}

	if phase == 4 && result.gear != nil {
		// Capture the destination allocator before the archive restores its
		// own in this phase.
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM workshop_accounts WHERE user_id=$1 AND last_part_number>0)`, input.TargetUserID).Scan(&result.gear.hasNumbers); err != nil {
			return fmt.Errorf("check existing component numbers: %w", err)
		}
	}

	if phase == 6 && len(result.legacyTagActivityIDs) > 0 {
		// Canonicalization writes activities.tags. Lock those rows before
		// the table import takes locks on the tags.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM activities
			WHERE user_id = $1 AND id = ANY($2::uuid[]) ORDER BY id FOR NO KEY UPDATE`,
			input.TargetUserID, result.legacyTagActivityIDs); err != nil {
			return fmt.Errorf("lock restored activities for tag repair: %w", err)
		}
	}

	for _, spec := range specs {
		if spec.Skip {
			continue
		}
		if plan := result.workshop; plan != nil && plan.omitsTable(spec.Name) {
			result.EntitiesSkipped += plan.skipped[spec.Name]
			continue
		}
		if plan := result.workshop; plan != nil && plan.adoptAccount && spec.Name == "workshop_accounts" {
			spec.adoptAccount = true
		}
		if input.OnProgress != nil {
			input.OnProgress(ProgressEvent{
				Phase:            phase,
				Table:            spec.Name,
				Message:          fmt.Sprintf("Importing %s...", spec.Name),
				EntitiesImported: result.EntitiesImported,
				EntitiesSkipped:  result.EntitiesSkipped,
				EntitiesFailed:   result.EntitiesFailed,
				FilesImported:    result.FilesImported,
				BytesImported:    result.BytesImported,
			})
		}
		targetCols := schemaMap[spec.Name]
		importTable := func(tx pgx.Tx) error {
			return e.importTable(ctx, tx, spec, input.Source, idMap, input.TargetUserID, targetCols, exportMigration, result, input.OnProgress, deferredFKs)
		}
		var err error
		if spec.Name == "user_privacy_zones" {
			_, err = database.ChangePrivacyZonesTx(ctx, tx, input.TargetUserID, importTable)
		} else {
			err = importTable(tx)
		}
		if err != nil {
			return fmt.Errorf("phase %d table %s: %w", phase, spec.Name, err)
		}
		if err := settleRestoredTableTx(ctx, tx, spec.Name, input.TargetUserID); err != nil {
			return fmt.Errorf("phase %d table %s: %w", phase, spec.Name, err)
		}
	}

	if phase == 6 && len(result.legacyTagActivityIDs) > 0 {
		if err := restoreLegacyTagMembershipsTx(ctx, tx, input.TargetUserID, result.legacyTagActivityIDs); err != nil {
			return fmt.Errorf("restore legacy tag memberships: %w", err)
		}
		result.legacyTagActivityIDs = nil
	}
	if phase == 9 {
		if err := database.RefreshTagAutomationTx(ctx, tx, input.TargetUserID); err != nil {
			return fmt.Errorf("phase 9 refresh tag automation state: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("phase %d commit: %w", phase, err)
	}
	// Report reference clears only once the rows they belong to are committed.
	result.flushClearedRefWarnings()
	return nil
}

// settleRestoredTableTx adapts the rows of a table that depend on data the
// export leaves out, in the transaction that inserted them.
func settleRestoredTableTx(ctx context.Context, tx pgx.Tx, table, userID string) error {
	switch table {
	case "activity_lift_candidates":
		return detachRestoredLiftsTx(ctx, tx, userID)
	case "activity_value_decisions":
		return markImportedDEMDecisionsFallbackTx(ctx, tx, userID)
	}
	return nil
}

// resolvedRefs names the rows whose references need a follow-up in phase 8.
type resolvedRefs struct {
	// groupIDs are the recording groups with an exported primary,
	// unresolvedGroupIDs those whose primary was not imported.
	groupIDs, unresolvedGroupIDs []string
	// childIDs are the activities linked to a parent.
	childIDs []string
}

// resolveDeferredFKsTx writes the deferred references whose targets were imported.
func resolveDeferredFKsTx(ctx context.Context, tx pgx.Tx, idMap *IDMap, deferredFKs []deferredFK) (refs resolvedRefs, err error) {
	for _, dfk := range deferredFKs {
		isGroupPrimary := dfk.table == "recording_groups" && dfk.column == "primary_activity_id"
		if isGroupPrimary {
			refs.groupIDs = append(refs.groupIDs, dfk.rowID)
		}
		newValue, ok := idMap.GetIfExists(dfk.oldValue)
		isComponentParent := dfk.table == "gear_components" && dfk.column == "parent_component_id"
		if !ok || (isComponentParent && newValue == dfk.rowID) {
			// Leave missing targets and self-parenting components unlinked.
			if isGroupPrimary {
				refs.unresolvedGroupIDs = append(refs.unresolvedGroupIDs, dfk.rowID)
			}
			continue
		}
		query := fmt.Sprintf(
			"UPDATE %s SET %s = $1 WHERE id = $2",
			pgx.Identifier{dfk.table}.Sanitize(),
			pgx.Identifier{dfk.column}.Sanitize(),
		)
		if _, err := tx.Exec(ctx, query, newValue, dfk.rowID); err != nil {
			return refs, fmt.Errorf("phase5b deferred FK %s.%s row %s: %w", dfk.table, dfk.column, dfk.rowID, err)
		}
		if dfk.table == "activities" && dfk.column == "parent_id" {
			refs.childIDs = append(refs.childIDs, dfk.rowID)
		}
	}
	return refs, nil
}

// runPhase5b resolves deferred FK columns collected during earlier phases.
// All updates are wrapped in a single transaction for atomicity.
func (e *Engine) runPhase5b(ctx context.Context, userID string, idMap *IDMap, deferredFKs []deferredFK, result *ImportResult) error {
	if len(deferredFKs) == 0 && len(result.legacySportGroupIDs) == 0 {
		return nil
	}

	tx, err := e.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("phase5b begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := setImportUserRLS(ctx, tx, userID); err != nil {
		return fmt.Errorf("phase5b set RLS context: %w", err)
	}

	if err := setRestoringCountingTx(ctx, tx, true); err != nil {
		return err
	}
	refs, err := resolveDeferredFKsTx(ctx, tx, idMap, deferredFKs)
	if err != nil {
		return err
	}

	// Older exports can contain a leg that is also a member of a group. The
	// re-check this queues starts with the next sweep of the job runner.
	releasedLegs, err := database.ReleaseMultisportLegsFromGroupsTx(ctx, tx, refs.childIDs)
	if err != nil {
		return fmt.Errorf("phase5b: %w", err)
	}

	if err := database.CorrectMixedMultisportFlagsTx(ctx, tx, refs.childIDs); err != nil {
		return fmt.Errorf("phase5b: %w", err)
	}

	// A real automatic change from the exported primary carries its
	// exclusions forward, unlike the temporary choices during import.
	if err := setRestoringCountingTx(ctx, tx, false); err != nil {
		return err
	}
	if err := settleImportedRecordingGroupPrimariesTx(ctx, tx, refs.groupIDs, refs.unresolvedGroupIDs); err != nil {
		return fmt.Errorf("phase5b: %w", err)
	}

	// Classify after restoring all members and removing any multisport legs.
	if len(result.legacySportGroupIDs) > 0 {
		if _, err := tx.Exec(ctx, "SELECT public.classify_recording_group_sports($1, $2)", userID, result.legacySportGroupIDs); err != nil {
			return fmt.Errorf("restore recording group sport choices: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("phase5b commit: %w", err)
	}
	// The restored gear totals are those of the export, but the steps above can
	// change which recording counts.
	(&database.DB{Pool: e.DB}).StartCountingRefresh(ctx, userID)
	if releasedLegs > 0 {
		result.Warnings = append(result.Warnings, fmt.Sprintf(
			"Taken out of their group of recordings because they are part of a multisport activity: %d. The other recordings of these groups can now count separately.", releasedLegs))
	}
	return nil
}

// groupByPhase groups tableSpecs by their Phase field.
func groupByPhase(tables []tableSpec) map[int][]tableSpec {
	result := make(map[int][]tableSpec)
	for _, spec := range tables {
		if spec.Skip {
			continue
		}
		result[spec.Phase] = append(result[spec.Phase], spec)
	}
	return result
}

// findSpec returns the tableSpec with the given name from the list.
// Returns a zero-value tableSpec if not found.
func findSpec(name string, tables []tableSpec) tableSpec {
	for _, spec := range tables {
		if spec.Name == name {
			return spec
		}
	}
	return tableSpec{}
}
