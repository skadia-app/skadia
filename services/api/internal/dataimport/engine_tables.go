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

// recomputeTagActivityCountsTx recomputes tags.activity_count for userID from
// the authoritative activity_tags junctions inside tx. It locks the user's tag
// rows in deterministic PK order before recounting so READ COMMITTED sees a
// fresh post-lock snapshot.
func recomputeTagActivityCountsTx(ctx context.Context, tx pgx.Tx, userID string) error {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM tags WHERE user_id = $1 ORDER BY id FOR NO KEY UPDATE`, userID); err != nil {
		return fmt.Errorf("recompute tag activity counts: lock tags: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE tags t
		SET activity_count = (
			SELECT COUNT(*)
			FROM activity_tags atg
			WHERE atg.tag_id = t.id
		)
		WHERE t.user_id = $1
	`, userID); err != nil {
		return fmt.Errorf("recompute tag activity counts: %w", err)
	}
	return nil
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

	if phase == 6 && len(result.legacyTagActivityIDs) > 0 {
		// Canonicalization writes activities.tags. Lock those rows before
		// the junction triggers can acquire tag locks during table import.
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
		if err := e.importTable(ctx, tx, spec, input.Source, idMap, input.TargetUserID, targetCols, exportMigration, result, input.OnProgress, deferredFKs); err != nil {
			return fmt.Errorf("phase %d table %s: %w", phase, spec.Name, err)
		}
		if spec.Name == "activity_value_decisions" {
			if err := markImportedDEMDecisionsFallbackTx(ctx, tx, input.TargetUserID); err != nil {
				return fmt.Errorf("phase %d table %s: %w", phase, spec.Name, err)
			}
		}
	}

	if phase == 6 {
		if len(result.legacyTagActivityIDs) > 0 {
			if err := restoreLegacyTagMembershipsTx(ctx, tx, input.TargetUserID, result.legacyTagActivityIDs); err != nil {
				return fmt.Errorf("restore legacy tag memberships: %w", err)
			}
			result.legacyTagActivityIDs = nil
		}
		if err := recomputeTagActivityCountsTx(ctx, tx, input.TargetUserID); err != nil {
			return fmt.Errorf("phase %d recompute tag activity counts: %w", phase, err)
		}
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

// runPhase5b resolves deferred FK columns collected during earlier phases.
// All updates are wrapped in a single transaction for atomicity.
func (e *Engine) runPhase5b(ctx context.Context, userID string, idMap *IDMap, deferredFKs []deferredFK) error {
	if len(deferredFKs) == 0 {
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

	var groupIDs, unresolvedGroupIDs []string
	for _, dfk := range deferredFKs {
		isGroupPrimary := dfk.table == "recording_groups" && dfk.column == "primary_activity_id"
		if isGroupPrimary {
			groupIDs = append(groupIDs, dfk.rowID)
		}
		newValue, ok := idMap.GetIfExists(dfk.oldValue)
		isComponentParent := dfk.table == "gear_components" && dfk.column == "parent_component_id"
		if !ok || (isComponentParent && newValue == dfk.rowID) {
			// Leave missing targets and self-parenting components unlinked.
			if isGroupPrimary {
				unresolvedGroupIDs = append(unresolvedGroupIDs, dfk.rowID)
			}
			continue
		}
		query := fmt.Sprintf(
			"UPDATE %s SET %s = $1 WHERE id = $2",
			pgx.Identifier{dfk.table}.Sanitize(),
			pgx.Identifier{dfk.column}.Sanitize(),
		)
		if _, err := tx.Exec(ctx, query, newValue, dfk.rowID); err != nil {
			return fmt.Errorf("phase5b deferred FK %s.%s row %s: %w", dfk.table, dfk.column, dfk.rowID, err)
		}
	}

	if err := settleImportedRecordingGroupPrimariesTx(ctx, tx, groupIDs, unresolvedGroupIDs); err != nil {
		return fmt.Errorf("phase5b: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("phase5b commit: %w", err)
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
