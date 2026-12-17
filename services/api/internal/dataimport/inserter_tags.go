package dataimport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

func (e *Engine) importTagsTable(
	ctx context.Context,
	tx pgx.Tx,
	spec tableSpec,
	dec *json.Decoder,
	idMap *IDMap,
	userID string,
	targetCols []targetColumn,
	manifestExportCols []string,
	insertCols []string,
	geometryCols map[string]bool,
	colsReady bool,
	exportMigration int,
	result *ImportResult,
	onProgress func(ProgressEvent),
	deferredFKs *[]deferredFK,
) error {
	manifestHasSystemCode := slices.Contains(manifestExportCols, "system_code")

	// Pass 1: decode all tag rows, apply schema transformers, record per-row
	// system_code column presence, and reserve all exact backup tag names.
	type stagedTagRow struct {
		raw                   map[string]any
		hasExplicitSystemCode bool
	}
	var staged []stagedTagRow
	reservedNames := make(map[string]bool)

	for dec.More() {
		var rawRow map[string]any
		if err := dec.Decode(&rawRow); err != nil {
			return fmt.Errorf("importTable %s: decode row %d: %w", spec.Name, len(staged), err)
		}
		if !colsReady {
			exportCols := extractKeysFromRow(rawRow)
			insertCols, geometryCols = computeInsertColumns(exportCols, targetCols)
			colsReady = true
			if len(insertCols) == 0 {
				return nil
			}
		}
		rawRow = applyTransformers(exportMigration, spec.Name, rawRow)
		_, rowHasSystemCode := rawRow["system_code"]
		if name, ok := stringVal(rawRow["name"]); ok && name != "" {
			reservedNames[name] = true
		}
		staged = append(staged, stagedTagRow{
			raw:                   rawRow,
			hasExplicitSystemCode: manifestHasSystemCode || rowHasSystemCode,
		})
	}

	if len(staged) == 0 {
		return nil
	}

	// Pass 2: resolve identities and insert/merge tags with reserved-name-aware
	// disambiguation.
	for rowIndex, item := range staged {
		rawRow := item.raw
		oldID := extractOldID(rawRow, spec)

		var normalizeErr error
		rawRow, normalizeErr = normalizeSportTaxonomyImportRow(spec.Name, rawRow, targetCols)
		if normalizeErr != nil {
			result.EntitiesFailed++
			result.Errors = append(result.Errors, ImportError{
				Phase:    spec.Phase,
				Table:    spec.Name,
				RowIndex: rowIndex,
				OldID:    oldID,
				Error:    normalizeErr.Error(),
			})
			continue
		}

		// Track the imported interval tag by ID, even if its display name
		// is disambiguated or changes before assignment import.
		legacyInterval := exportMigration <= legacyTagMembershipsMaxMigration &&
			rawRow["name"] == "Intervalltraining" && !boolValue(rawRow["is_system"])
		if legacyInterval {
			rawRow["is_auto"] = false
		}
		rowWarnings := normalizeImportColors(spec.Name, rawRow)
		rowInsertCols, rowGeomCols := augmentInsertColumnsForRow(insertCols, geometryCols, targetCols, rawRow)

		rowIDMap := idMap.Clone()
		var localDeferred []deferredFK
		var localCleared []string
		prepared := e.prepareRow(spec, rawRow, rowIDMap, userID, rowInsertCols, &localDeferred, &localCleared)

		if _, err := tx.Exec(ctx, "SAVEPOINT import_row"); err != nil {
			return fmt.Errorf("importTable %s row %d: savepoint: %w", spec.Name, rowIndex, err)
		}
		var localRestoredTag restoredTagRecord
		res, insertErr := e.insertRowWithState(
			ctx, tx, spec, prepared, rowIDMap, oldID, userID,
			rowInsertCols, rowGeomCols, targetCols,
			result.restoredTags, item.hasExplicitSystemCode, reservedNames, &localRestoredTag,
		)
		if res == failed {
			if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT import_row"); err != nil {
				return fmt.Errorf("importTable %s row %d: rollback savepoint after %v: %w", spec.Name, rowIndex, insertErr, err)
			}
			if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT import_row"); err != nil {
				return fmt.Errorf("importTable %s row %d: release failed savepoint: %w", spec.Name, rowIndex, err)
			}
		} else if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT import_row"); err != nil {
			return fmt.Errorf("importTable %s row %d: release savepoint: %w", spec.Name, rowIndex, err)
		}

		if shouldCommitRowState(spec, res) {
			idMap.MergeFrom(rowIDMap)
			if len(localDeferred) > 0 {
				*deferredFKs = append(*deferredFKs, localDeferred...)
			}
			if localRestoredTag.backupName != "" && localRestoredTag.targetID != "" {
				result.recordRestoredTag(localRestoredTag.backupName, localRestoredTag.targetID, localRestoredTag.targetName)
				if legacyInterval && !boolValue(prepared["is_system"]) {
					result.legacyIntervalTagID = localRestoredTag.targetID
				}
			}
			if localRestoredTag.targetName != "" {
				reservedNames[localRestoredTag.targetName] = true
			}
		}

		switch res {
		case inserted:
			result.EntitiesImported++
			result.recordClearedRefs(spec.Name, localCleared)
			for _, w := range rowWarnings {
				result.Warnings = append(result.Warnings,
					fmt.Sprintf("table %s row %d: %s", spec.Name, rowIndex, w))
			}
		case skipped:
			result.EntitiesSkipped++
		case skippedWithWarning:
			result.EntitiesSkipped++
			result.Warnings = append(result.Warnings,
				fmt.Sprintf("table %s row %d: skipped (FK target missing)", spec.Name, rowIndex))
		case failed:
			result.EntitiesFailed++
			errMsg := ""
			if insertErr != nil {
				errMsg = insertErr.Error()
			}
			result.Errors = append(result.Errors, ImportError{
				Phase:    spec.Phase,
				Table:    spec.Name,
				RowIndex: rowIndex,
				OldID:    oldID,
				Error:    errMsg,
			})
		}
	}

	if onProgress != nil {
		onProgress(ProgressEvent{
			Phase:            spec.Phase,
			Table:            spec.Name,
			EntitiesTotal:    len(staged),
			EntitiesImported: result.EntitiesImported,
			EntitiesSkipped:  result.EntitiesSkipped,
			EntitiesFailed:   result.EntitiesFailed,
		})
	}
	return nil
}

func adoptSystemTagPresentation(ctx context.Context, tx pgx.Tx, existingID, userID string, row map[string]any) error {
	color, _ := stringVal(row["color"])
	color = strings.TrimSpace(color)
	textColor, _ := stringVal(row["text_color"])
	textColor = strings.TrimSpace(textColor)
	var desc *string
	if d, ok := stringVal(row["description"]); ok {
		desc = &d
	}
	if color == "" && textColor == "" && desc == nil {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE tags
		SET color = COALESCE(NULLIF($3, ''), color),
		    text_color = COALESCE(NULLIF($4, ''), text_color),
		    description = COALESCE($5, description)
		WHERE id = $1 AND user_id = $2`,
		existingID, userID, color, textColor, desc,
	); err != nil {
		return fmt.Errorf("adopt system tag presentation: %w", err)
	}
	return nil
}

func (e *Engine) insertTagRow(
	ctx context.Context,
	tx pgx.Tx,
	spec tableSpec,
	row map[string]any,
	idMap *IDMap,
	oldID string,
	userID string,
	insertCols []string,
	geometryCols map[string]bool,
	targetCols []targetColumn,
	hasExplicitSystemCode bool,
	reservedNames map[string]bool,
	restoredTagOut *restoredTagRecord,
) (insertResult, error) {
	backupName, _ := stringVal(row["name"])
	isSystem := boolValue(row["is_system"])
	isAuto := boolValue(row["is_auto"])
	systemCode := ""
	if sc, ok := stringVal(row["system_code"]); ok {
		systemCode = strings.TrimSpace(sc)
	}
	if systemCode == "" {
		if _, hasKey := row["system_code"]; hasKey {
			row["system_code"] = nil
		}
	}

	// Ignore backup counters and flags. Recount memberships after importing
	// activity tags and refresh automation flags after importing rules.
	if _, hasCol := targetColumnByName(targetCols, "activity_count"); len(targetCols) == 0 || hasCol {
		row["activity_count"] = 0
	}
	if _, hasCol := targetColumnByName(targetCols, "has_automation"); len(targetCols) == 0 || hasCol {
		row["has_automation"] = false
	}

	record := func(targetID, targetName string) {
		if restoredTagOut != nil && backupName != "" && targetID != "" {
			*restoredTagOut = restoredTagRecord{
				backupName: backupName,
				targetID:   targetID,
				targetName: targetName,
			}
		}
	}

	// Only pre-system_code backups (where the backup schema/row omitted
	// system_code entirely) derive system_code from the canonical default name
	// or consolidate legacy automatic "Wettkampf" tags into system_code="race".
	// Modern backups carrying explicit "system_code": null preserve uncoded rows
	// independently instead of collapsing them into a coded system tag.
	if systemCode == "" {
		if derived, promotedLegacyAutoRace := inferLegacySystemTagCode(backupName, isSystem, isAuto, hasExplicitSystemCode); derived != "" {
			systemCode = derived
			row["system_code"] = systemCode
			if promotedLegacyAutoRace {
				row["is_system"] = true
				row["is_auto"] = false
				row["category"] = "system"
				for _, col := range []string{"is_auto", "category"} {
					if _, hasCol := targetColumnByName(targetCols, col); len(targetCols) == 0 || hasCol {
						if !slices.Contains(insertCols, col) {
							insertCols = append(slices.Clip(insertCols), col)
						}
					}
				}
			}
		}
	}
	if systemCode != "" {
		if _, hasCol := targetColumnByName(targetCols, "system_code"); len(targetCols) == 0 || hasCol {
			if !slices.Contains(insertCols, "system_code") {
				insertCols = append(slices.Clip(insertCols), "system_code")
			}
		}
		var existingID, existingName string
		err := tx.QueryRow(ctx,
			`SELECT id::text, name FROM tags WHERE user_id = $1 AND system_code = $2 LIMIT 1`,
			userID, systemCode,
		).Scan(&existingID, &existingName)
		if err == nil {
			if err := adoptSystemTagPresentation(ctx, tx, existingID, userID, row); err != nil {
				return failed, err
			}
			if oldID != "" {
				idMap.Set(oldID, existingID)
			}
			record(existingID, existingName)
			return skipped, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return failed, fmt.Errorf("find system tag by code %q: %w", systemCode, err)
		}
		// Ensure DB constraint chk_tags_system_code_requires_system is satisfied.
		row["is_system"] = true
		if _, hasCol := targetColumnByName(targetCols, "is_system"); len(targetCols) == 0 || hasCol {
			if !slices.Contains(insertCols, "is_system") {
				insertCols = append(slices.Clip(insertCols), "is_system")
			}
		}
		finalName := backupName
		if strings.TrimSpace(backupName) != "" {
			var dErr error
			finalName, dErr = disambiguateImportedSystemTagName(ctx, tx, userID, backupName, systemCode, reservedNames)
			if dErr != nil {
				return failed, dErr
			}
			if finalName != backupName {
				row["name"] = finalName
			}
		}
		res, insErr := e.doInsert(ctx, tx, spec, row, insertCols, geometryCols, targetCols)
		if res == inserted {
			newID, _ := stringVal(row["id"])
			record(newID, finalName)
		}
		return res, insErr
	}

	if isSystem {
		// Uncoded system tag: match strictly against existing uncoded system
		// tags (system_code IS NULL), never collapsing into a coded system tag.
		finalName := backupName
		if strings.TrimSpace(backupName) != "" {
			var existingID, existingName string
			err := tx.QueryRow(ctx,
				`SELECT id::text, name FROM tags WHERE user_id = $1 AND name = $2 AND is_system = true AND system_code IS NULL LIMIT 1`,
				userID, backupName,
			).Scan(&existingID, &existingName)
			if err == nil {
				if err := adoptSystemTagPresentation(ctx, tx, existingID, userID, row); err != nil {
					return failed, err
				}
				if oldID != "" {
					idMap.Set(oldID, existingID)
				}
				record(existingID, existingName)
				return skipped, nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return failed, fmt.Errorf("find uncoded system tag %q: %w", backupName, err)
			}
			var dErr error
			finalName, dErr = disambiguateImportedCustomTagName(ctx, tx, userID, backupName, reservedNames)
			if dErr != nil {
				return failed, dErr
			}
			if finalName != backupName {
				row["name"] = finalName
			}
		}
		res, insErr := e.doInsert(ctx, tx, spec, row, insertCols, geometryCols, targetCols)
		if res == inserted {
			newID, _ := stringVal(row["id"])
			record(newID, finalName)
		}
		return res, insErr
	}

	// Custom tag: match strictly against existing custom tags (is_system = false).
	// Never merge a custom tag into a locally seeded system tag.
	finalName := backupName
	if strings.TrimSpace(backupName) != "" {
		var existingID, existingName string
		err := tx.QueryRow(ctx,
			`SELECT id::text, name FROM tags WHERE user_id = $1 AND name = $2 AND is_system = false LIMIT 1`,
			userID, backupName,
		).Scan(&existingID, &existingName)
		if err == nil {
			if oldID != "" {
				idMap.Set(oldID, existingID)
			}
			record(existingID, existingName)
			return skipped, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return failed, fmt.Errorf("find custom tag %q: %w", backupName, err)
		}
		var dErr error
		finalName, dErr = disambiguateImportedCustomTagName(ctx, tx, userID, backupName, reservedNames)
		if dErr != nil {
			return failed, dErr
		}
		if finalName != backupName {
			row["name"] = finalName
		}
	}
	res, insErr := e.doInsert(ctx, tx, spec, row, insertCols, geometryCols, targetCols)
	if res == inserted {
		newID, _ := stringVal(row["id"])
		record(newID, finalName)
	}
	return res, insErr
}
