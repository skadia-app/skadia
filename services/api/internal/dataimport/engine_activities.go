package dataimport

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// runPhase5Activities imports activities with per-activity transactions.
// Files are already imported in Phase 0; no file handling here.
// Uses streaming JSON decoding to avoid loading all activities into memory.
func (e *Engine) runPhase5Activities(
	ctx context.Context,
	input ImportInput,
	idMap *IDMap,
	schemaMap map[string][]targetColumn,
	exportMigration int,
	result *ImportResult,
	deferredFKs *[]deferredFK,
) (int, error) {
	allTbls := allTables()
	allTbls = append(allTbls, healthTables()...)
	activitySpec := findSpec("activities", allTbls)

	rc, err := input.Source.OpenDataStream("data/activities.json")
	if err != nil {
		// No activities file — skip.
		return 0, nil
	}
	defer rc.Close()

	dec := json.NewDecoder(rc)
	openTok, err := dec.Token()
	if err != nil {
		return 0, fmt.Errorf("runPhase5Activities: read opening token: %w", err)
	}
	switch v := openTok.(type) {
	case json.Delim:
		if v != '[' {
			return 0, fmt.Errorf("runPhase5Activities: expected JSON array, got %q", v)
		}
	default:
		return 0, nil // null or scalar → no activities
	}

	// Determine export columns — lazy from first row if metadata unavailable.
	exportCols := exportColumnsForTable(input.Source, "activities")
	targetCols := schemaMap[activitySpec.Name]
	var insertCols []string
	var geometryCols map[string]bool
	colsReady := len(exportCols) > 0
	if colsReady {
		insertCols, geometryCols = computeInsertColumns(exportCols, targetCols)
	}

	activityCount := 0
	activitiesWithMissingFile := 0
	zones := activityZones{known: map[string]bool{}}
	i := 0

	for dec.More() {
		var rawRow map[string]any
		if err := dec.Decode(&rawRow); err != nil {
			return activityCount, fmt.Errorf("runPhase5Activities: decode row %d: %w", i, err)
		}

		if !colsReady {
			exportCols = extractKeysFromRow(rawRow)
			insertCols, geometryCols = computeInsertColumns(exportCols, targetCols)
			colsReady = true
		}

		rawRow = applyTransformers(exportMigration, "activities", rawRow)
		normalizeActivityCounting(rawRow)
		if _, recorded := rawRow["manual_fields"]; !recorded {
			// Older archives do not tell who set the visibility.
			rawRow["manual_fields"] = []any{model.UnknownVisibilityOrigin}
		}

		oldID := extractOldID(rawRow, activitySpec)
		var normalizeErr error
		rawRow, normalizeErr = normalizeSportTaxonomyImportRow("activities", rawRow, targetCols)
		if normalizeErr != nil {
			result.EntitiesFailed++
			result.Errors = append(result.Errors, ImportError{
				Phase:    5,
				Table:    "activities",
				RowIndex: i,
				OldID:    oldID,
				Error:    normalizeErr.Error(),
			})
			i++
			continue
		}
		insertCols, geometryCols = augmentInsertColumnsForRow(insertCols, geometryCols, targetCols, rawRow)

		// Track files referenced but not in export (regression case).
		fileID, hasFileID := stringVal(rawRow["file_id"])
		if hasFileID && fileID != "" {
			if _, exists := idMap.GetIfExists(fileID); !exists {
				activitiesWithMissingFile++
			}
		}

		if err := zones.dropUnknown(ctx, e.DB, rawRow); err != nil {
			return activityCount, fmt.Errorf("activity row %d: check time zone: %w", i, err)
		}

		// Per-activity transaction.
		tx, err := e.DB.Begin(ctx)
		if err != nil {
			return activityCount, fmt.Errorf("activity row %d: begin tx: %w", i, err)
		}

		// Acquire the per-user tag/automation lifecycle advisory lock before
		// resolving live tag names and hold it through activity insert commit so
		// concurrent tag renames/deletes cannot race with activities.tags.
		if err := database.LockUserTagAutomationLifecycleTx(ctx, tx, input.TargetUserID); err != nil {
			tx.Rollback(ctx) //nolint:errcheck
			return activityCount, fmt.Errorf("activity row %d: lock tag automation lifecycle: %w", i, err)
		}
		if err := setImportUserRLS(ctx, tx, input.TargetUserID); err != nil {
			tx.Rollback(ctx) //nolint:errcheck
			return activityCount, fmt.Errorf("activity row %d: set RLS context: %w", i, err)
		}

		rowIDMap := idMap.Clone()
		var localDeferred []deferredFK
		var localCleared []string
		prepared := e.prepareRow(activitySpec, rawRow, rowIDMap, input.TargetUserID, insertCols, &localDeferred, &localCleared)
		if err := rewriteActivityTagsTx(ctx, tx, input.TargetUserID, prepared, result.restoredTags); err != nil {
			tx.Rollback(ctx) //nolint:errcheck
			return activityCount, fmt.Errorf("activity row %d: rewrite tags: %w", i, err)
		}
		if e.afterPhase5TagResolve != nil {
			e.afterPhase5TagResolve(ctx)
		}

		res, insertErr := e.insertRow(ctx, tx, activitySpec, prepared, rowIDMap, oldID, input.TargetUserID, insertCols, geometryCols, targetCols)

		if res == failed {
			tx.Rollback(ctx) //nolint:errcheck
			errMsg := ""
			if insertErr != nil {
				errMsg = insertErr.Error()
			}
			result.EntitiesFailed++
			result.Errors = append(result.Errors, ImportError{
				Phase:    5,
				Table:    "activities",
				RowIndex: i,
				OldID:    oldID,
				Error:    errMsg,
			})
			i++
			continue
		}

		if err := tx.Commit(ctx); err != nil {
			tx.Rollback(ctx) //nolint:errcheck
			return activityCount, fmt.Errorf("activity row %d: commit: %w", i, err)
		}

		if shouldCommitRowState(activitySpec, res) {
			idMap.MergeFrom(rowIDMap)
			if len(localDeferred) > 0 {
				*deferredFKs = append(*deferredFKs, localDeferred...)
			}
		}

		switch res {
		case inserted:
			result.EntitiesImported++
			activityCount++
			if input.ActivityImported != nil {
				input.ActivityImported()
			}
			result.gear.recordActivity(prepared, idMap)
			if exportMigration <= legacyTagMembershipsMaxMigration {
				if id, ok := stringVal(prepared["id"]); ok && id != "" {
					result.legacyTagActivityIDs = append(result.legacyTagActivityIDs, id)
				}
			}
			result.recordClearedRefs(activitySpec.Name, localCleared)
		case skipped:
			result.EntitiesSkipped++
		case skippedWithWarning:
			result.EntitiesSkipped++
			result.Warnings = append(result.Warnings,
				fmt.Sprintf("table activities row %d: skipped (FK target missing)", i))
		}

		// Progress every 50 activities.
		if input.OnProgress != nil && (i+1)%50 == 0 {
			input.OnProgress(ProgressEvent{
				Phase:            5,
				PhaseName:        "activities",
				Table:            "activities",
				EntitiesImported: result.EntitiesImported,
				EntitiesSkipped:  result.EntitiesSkipped,
				EntitiesFailed:   result.EntitiesFailed,
				FilesImported:    result.FilesImported,
				BytesImported:    result.BytesImported,
			})
		}
		i++
	}

	if activitiesWithMissingFile > 0 {
		result.Warnings = append(result.Warnings,
			fmt.Sprintf("%d activities reference files not found in the export — sensor data (streams) cannot be reconstructed", activitiesWithMissingFile))
	}
	if zones.dropped > 0 {
		result.Warnings = append(result.Warnings,
			fmt.Sprintf("%d activities have an unknown time zone — they use the account time zone", zones.dropped))
	}
	result.flushClearedRefWarnings()

	return activityCount, nil
}

// A mixed-version archive can contain the obsolete flag alongside newer
// settings. Explicit areas take precedence. Never pass the flag to INSERT,
// which would make the compatibility trigger overwrite those settings.
func normalizeActivityCounting(row map[string]any) {
	stats, ok := row["exclude_from_stats"]
	if !ok {
		return
	}
	delete(row, "exclude_from_stats")
	for _, area := range model.LegacyStatsAreas {
		col := model.CountingColumn(area)
		if _, present := row[col]; !present {
			row[col] = stats
		}
	}
}

// Old archives use a category marker for a whole recording. Check its
// owner before remapping and update only the destination account's row.
func restoreRecordExclusion(ctx context.Context, tx pgx.Tx, row map[string]any, ids *IDMap, userID string) (insertResult, error) {
	owner, _ := stringVal(row["user_id"])
	old, _ := stringVal(row["activity_id"])
	id, ok := ids.GetIfExists(old)
	if !ok || owner == "" || normalizeIDKey(owner) != ids.sourceUserID {
		return skippedWithWarning, nil
	}
	tag, err := tx.Exec(ctx, `UPDATE activities SET exclude_from_records = true
		WHERE id = $1 AND user_id = $2`, id, userID)
	if err != nil {
		return failed, err
	}
	if tag.RowsAffected() == 0 {
		return skippedWithWarning, nil
	}
	return inserted, nil
}

// activityZones checks the time zones of imported activities, each zone once.
type activityZones struct {
	known   map[string]bool
	dropped int
}

// dropUnknown clears the row's time zone when the database cannot compute
// local days in it (database.KnowsTimeZone).
func (z *activityZones) dropUnknown(ctx context.Context, db *pgxpool.Pool, row map[string]any) error {
	zone, ok := stringVal(row["timezone"])
	if !ok || zone == "" {
		return nil
	}
	known, checked := z.known[zone]
	if !checked {
		var err error
		if known, err = database.KnowsTimeZone(ctx, db, zone); err != nil {
			return err
		}
		z.known[zone] = known
	}
	if !known {
		row["timezone"] = nil
		z.dropped++
	}
	return nil
}

// finishRestoredGear fills legacy assignments and releases known empty
// activities. Primary assignment writes release their source via trigger.
func (e *Engine) finishRestoredGear(ctx context.Context, userID string, restored *restoredGear) error {
	empty := restored.knownEmpty()
	if len(restored.legacy) == 0 && len(empty) == 0 {
		return nil
	}
	tx, err := e.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("backfill legacy aga: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := setImportUserRLS(ctx, tx, userID); err != nil {
		return fmt.Errorf("backfill legacy aga: set RLS context: %w", err)
	}

	if err := database.LockWorkshopAssignmentsTx(ctx, tx, userID); err != nil {
		return err
	}
	for activityID, gearID := range restored.legacy {
		// Bind aga.user_id and assert via the activities/gear FK that they
		// actually belong to userID — the user_match trigger does the deep
		// check; this guard pre-rejects orphan keys early with a clean message.
		_, err := tx.Exec(ctx, `
			INSERT INTO activity_gear_assignments
				(id, user_id, activity_id, gear_id, role_key, source, quantity)
			SELECT gen_random_uuid(), $1::uuid, a.id, g.id, 'primary', 'legacy', 1
			FROM activities a
			JOIN gear g ON g.id = $3::uuid AND g.user_id = $1::uuid
			WHERE a.id = $2::uuid AND a.user_id = $1::uuid
			ON CONFLICT (activity_id) WHERE role_key = 'primary' DO NOTHING
		`, userID, activityID, gearID)
		if err != nil {
			return fmt.Errorf("backfill legacy aga (act=%s gear=%s): %w", activityID, gearID, err)
		}
	}

	if len(empty) > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE activities SET rule_unavailable_sources=array_remove(rule_unavailable_sources,'gear')
			WHERE user_id=$1 AND id=ANY($2::uuid[]) AND 'gear'=ANY(rule_unavailable_sources)
		`, userID, empty); err != nil {
			return fmt.Errorf("confirm empty gear assignments: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("restore gear: commit: %w", err)
	}
	return nil
}
