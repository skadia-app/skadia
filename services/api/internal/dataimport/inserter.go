package dataimport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
)

// ---------------------------------------------------------------------------
// insertResult enum
// ---------------------------------------------------------------------------

type insertResult int

const (
	inserted insertResult = iota
	skipped
	skippedWithWarning
	skippedSystemRule
	skippedLayerLimit
	insertedInactiveRule
	failed
)

// Classify only inserted groups whose archive predates sport decisions.
// At this point the row contains its new ID in the destination account.
func (r *ImportResult) recordLegacySportGroup(table string, columns []string, target []targetColumn, row map[string]any) {
	if table != "recording_groups" || slices.Contains(columns, "sport_choice") || !targetHasColumn(target, "sport_choice") {
		return
	}
	if id, ok := stringVal(row["id"]); ok {
		r.legacySportGroupIDs = append(r.legacySportGroupIDs, id)
	}
}

// ---------------------------------------------------------------------------
// importTable — main entry point for one table
// ---------------------------------------------------------------------------

// importTable imports all rows for spec from source into tx.
func (e *Engine) importTable(
	ctx context.Context,
	tx pgx.Tx,
	spec tableSpec,
	source Source,
	idMap *IDMap,
	userID string,
	targetCols []targetColumn,
	exportMigration int,
	result *ImportResult,
	onProgress func(ProgressEvent),
	deferredFKs *[]deferredFK,
) error {
	// 1. Determine data path.
	dataPath := fmt.Sprintf("data/%s.json", spec.Name)
	if isHealthTable(spec.Name) {
		dataPath = fmt.Sprintf("data/health/%s.json", spec.Name)
	}

	// 2. Open + read JSON array.
	rc, err := source.OpenDataStream(dataPath)
	if err != nil {
		// Missing file is not fatal — table may simply have no rows.
		return nil
	}
	defer rc.Close()
	// An archived assignment is evidence of a use, also when the history has
	// the gear stored or retired by then. The workshop review shows such a
	// contradiction; the restore never drops it.
	if spec.Name == "activity_gear_assignments" {
		result.gear.present = true
	}

	if spec.Name == "automation_rules" {
		if result.restoredTags == nil {
			result.restoredTags = newRestoredTagIndex()
		}
		result.restoredTags.legacyConditionNames = exportMigration <= legacyTagMembershipsMaxMigration
		result.restoredTags.legacySystemRules = exportMigration < lightAndTemperatureDefaultsMigration
	}

	// 2b. Set up streaming JSON decoder.
	dec := json.NewDecoder(rc)

	// Read opening token: must be '[' or 'null'.
	openTok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("importTable %s: read opening token: %w", spec.Name, err)
	}
	switch v := openTok.(type) {
	case json.Delim:
		if v != '[' {
			return fmt.Errorf("importTable %s: expected JSON array, got %q", spec.Name, v)
		}
	default:
		// null or any other scalar — treat as empty array (Finding 25).
		return nil
	}

	// 3. Determine export columns (we need the first row if columns.json is absent).
	manifestExportCols := exportColumnsForTable(source, spec.Name)
	exportCols := manifestExportCols

	// 4. Insertable columns and geometry set — computed after we know exportCols.
	//    When exportCols is empty we defer until the first row is decoded.
	var insertCols []string
	var geometryCols map[string]bool
	colsReady := len(exportCols) > 0
	if colsReady {
		insertCols, geometryCols = computeInsertColumns(exportCols, targetCols)
		if len(insertCols) == 0 {
			return nil
		}
	}

	// 5. For cmReplace: delete existing rows before iterating.
	if spec.Conflict == cmReplace {
		if err := deleteForReplace(ctx, tx, spec, userID); err != nil {
			return fmt.Errorf("importTable %s: deleteForReplace: %w", spec.Name, err)
		}
	}

	// 5b. Two-pass import for tags: collect and reserve all distinct backup tag
	// names before assigning collision suffixes so distinct backup tags can
	// never silently collapse regardless of row ordering.
	if spec.Name == "tags" {
		return e.importTagsTable(
			ctx, tx, spec, dec, idMap, userID, targetCols,
			manifestExportCols, insertCols, geometryCols, colsReady,
			exportMigration, result, onProgress, deferredFKs,
		)
	}

	// 6. Per-row streaming iteration (Finding 24).
	rowIndex := 0
	totalRows := 0
	var recorderRefs map[string]bool
	origins, err := loadWorkshopOrigins(ctx, tx, spec.Name, userID)
	if err != nil {
		return fmt.Errorf("load %s origins: %w", spec.Name, err)
	}
	var componentIDs map[string]string
	var componentParents []deferredFK
	if spec.Name == "gear_components" {
		componentIDs = make(map[string]string)
	}
	// Map layer addresses are checked with one checker per import, so all
	// lookups together are limited and a missing DNS does not delay every row.
	var layerAddresses *model.LayerAddressChecker
	if spec.Name == "user_map_layers" {
		layerAddresses = model.NewLayerAddressChecker(ctx, e.lookupLayerHost)
		layerAddresses.ProxyTarget = e.MapLayerProxyTarget
	}
	for dec.More() {
		var rawRow map[string]any
		if err := dec.Decode(&rawRow); err != nil {
			return fmt.Errorf("importTable %s: decode row %d: %w", spec.Name, rowIndex, err)
		}
		totalRows++

		// Lazily compute columns from first row when columns.json was absent.
		if !colsReady {
			exportCols = extractKeysFromRow(rawRow)
			insertCols, geometryCols = computeInsertColumns(exportCols, targetCols)
			colsReady = true
			if len(insertCols) == 0 {
				return nil
			}
		}

		// Apply schema-migration transformers.
		rawRow = applyTransformers(exportMigration, spec.Name, rawRow)

		// Capture old PK before prepareRow replaces it.
		oldID := extractOldID(rawRow, spec)

		systemRule := spec.Name == "automation_rules" && boolValue(rawRow["is_system"])
		var normalizeErr error
		rawRow, normalizeErr = normalizeSportTaxonomyImportRow(spec.Name, rawRow, targetCols)
		if spec.Name == "workshop_accounts" {
			zone, _ := stringVal(rawRow["zone"])
			if _, err := timezone.Load(zone); err != nil {
				normalizeErr = errors.New("invalid workshop time zone")
			}
		}
		if spec.Name == "activity_gear_assignments" {
			normalizeErr = result.gear.recordAssignment(rawRow, idMap)
		}
		if normalizeErr != nil {
			if systemRule {
				result.EntitiesSkipped++
				result.Warnings = append(result.Warnings, systemRuleWarning(rowIndex))
				rowIndex++
				continue
			}
			result.EntitiesFailed++
			result.Errors = append(result.Errors, ImportError{
				Phase:    spec.Phase,
				Table:    spec.Name,
				RowIndex: rowIndex,
				OldID:    oldID,
				Error:    normalizeErr.Error(),
			})
			rowIndex++
			continue
		}
		// An archive has no keys, and an access without one opens nothing. Rights
		// for a kind of access this version does not know grant nothing either.
		if kind, _ := stringVal(rawRow["kind"]); spec.Name == "agent_accesses" && kind != "assistant" {
			reason := "unknown kind of access"
			if kind == "external" {
				reason = "an external access needs a new key, create it again"
			}
			result.EntitiesSkipped++
			result.Warnings = append(result.Warnings,
				fmt.Sprintf("table %s row %d: skipped (%s)", spec.Name, rowIndex, reason))
			rowIndex++
			continue
		}
		if spec.Name == "recording_groups" {
			normalizeRecordingGroupImportRow(rawRow, targetCols)
		}
		keepLegacyRecorder := false
		if spec.Name == "devices" && legacyExportedRecorder(rawRow) {
			// A legacy serial may have grouped several models. The last
			// product name cannot tell us which model the owner configured.
			if recorderRefs == nil {
				recorderRefs, err = referencedRecorders(ctx, source)
				if err != nil {
					return fmt.Errorf("read recording device rules: %w", err)
				}
			}
			name, _ := stringVal(rawRow["custom_name"])
			keepLegacyRecorder = name != "" || recorderRefs[strings.ToLower(oldID)]
			if !keepLegacyRecorder {
				rawRow["serial_number"] = nil
			}
		}
		if spec.Name == "automation_rules" {
			if err := mapRuleConditionIDs(rawRow, func(kind, old string) string {
				mapped, ok := idMap.GetIfExists(old)
				if !ok {
					return old
				}
				// The shared map also contains account and activity IDs. Those
				// must not replace a tag label or an unresolved tag reference.
				if kind == "tag" && (result.restoredTags == nil || result.restoredTags.targetNamesByID[normalizeIDKey(mapped)] == "") {
					return old
				}
				return mapped
			}); err != nil {
				return fmt.Errorf("remap rule conditions: %w", err)
			}
		}
		// rowWarnings are reported only when the row is actually inserted.
		var rowWarnings []string
		if spec.Name == "user_map_layers" {
			var reason string
			reason, rowWarnings = checkUserMapLayerImportRow(rawRow, layerAddresses)
			if reason != "" {
				result.EntitiesSkipped++
				result.Warnings = append(result.Warnings,
					fmt.Sprintf("table %s row %d: skipped (%s)", spec.Name, rowIndex, reason))
				rowIndex++
				continue
			}
		}
		rowWarnings = append(rowWarnings, normalizeImportColors(spec.Name, rawRow)...)
		insertCols, geometryCols = augmentInsertColumnsForRow(insertCols, geometryCols, targetCols, rawRow)

		rowIDMap := idMap.Clone()
		if origins != nil {
			var garminID *string
			if id, ok := stringVal(rawRow["garmin_gear_id"]); ok && spec.Name == "gear" && result.workshop != nil && result.workshop.keep {
				garminID = &id
			}
			restored, exists, err := origins.resolveHeld(idMap, oldID, garminID)
			if err != nil {
				return err
			}
			if exists {
				// Keep subsequent local edits. Only new rows may restore deferred links.
				idMap.Set(oldID, restored)
				if result.workshop != nil {
					result.workshop.know(spec.Name, oldID)
				}
				if spec.Name == "gear_documents" {
					if err := relinkDocumentFile(ctx, tx, idMap, userID, restored, rawRow); err != nil {
						return err
					}
				}
				if componentIDs != nil {
					componentIDs[normalizeIDKey(oldID)] = restored
				}
				result.EntitiesSkipped++
				rowIndex++
				continue
			}
			rowIDMap.Set(oldID, restored)
		}
		if plan := result.workshop; plan != nil && plan.omitsRow(spec.Name, rawRow) {
			plan.leaveOut(spec.Name, result)
			rowIndex++
			continue
		}
		if origins != nil {
			if componentIDs != nil && rawRow["part_number"] != nil && result.gear != nil && result.gear.hasNumbers {
				delete(rawRow, "part_number")
				rowWarnings = append(rowWarnings, "assigned a local component number to preserve existing inventory")
			}
		}
		var localDeferred []deferredFK
		var localCleared []string
		prepared := e.prepareRow(spec, rawRow, rowIDMap, userID, insertCols, &localDeferred, &localCleared)
		if spec.Name == "activity_tags" && result.legacyIntervalTagID != "" &&
			prepared["tag_id"] == result.legacyIntervalTagID && prepared["assigned_by"] == "auto" {
			prepared["assigned_by"] = "rule"
		}
		if spec.Name == "gear_documents" {
			e.normalizeImportedGearDocumentType(ctx, userID, prepared)
			if clearImportedDocumentAmount(prepared) {
				rowWarnings = append(rowWarnings, "removed a document amount that is not a number")
			}
		}

		if _, err := tx.Exec(ctx, "SAVEPOINT import_row"); err != nil {
			return fmt.Errorf("importTable %s row %d: savepoint: %w", spec.Name, rowIndex, err)
		}
		rowSpec := spec
		if keepLegacyRecorder {
			rowSpec.Conflict = cmInsert
		}
		var res insertResult
		var insertErr error
		var targetLayerID int64
		if spec.Name == "best_effort_exclusions" && rawRow["category"] == "__all__" {
			res, insertErr = restoreRecordExclusion(ctx, tx, rawRow, idMap, userID)
		} else if spec.Name == "user_map_layers" {
			res, targetLayerID, insertErr = e.insertUserMapLayer(ctx, tx, rowSpec, prepared, userID, insertCols, geometryCols, targetCols)
		} else {
			res, insertErr = e.insertRowWithState(ctx, tx, rowSpec, prepared, rowIDMap, oldID, userID, insertCols, geometryCols, targetCols, result.restoredTags)
		}
		if keepLegacyRecorder {
			// Roll back the phase on a serial collision. Continuing would
			// leave the imported rules without their original device.
			if insertErr != nil {
				return fmt.Errorf("cannot keep configured legacy recorder separate: %w", insertErr)
			}
			result.Warnings = append(result.Warnings, "A configured legacy recording device was kept separate. Review its name and rules before reassigning activities.")
		}

		if err := finishImportRowSavepoint(ctx, tx, spec.Name, rowIndex, res, insertErr); err != nil {
			return err
		}

		if spec.Name == "user_map_layers" && insertErr == nil && (res == inserted || res == skipped) {
			result.restoredMapViewport.record(rawRow["id"], rawRow["role"], targetLayerID)
		}

		if shouldCommitRowState(spec, res) {
			idMap.MergeFrom(rowIDMap)
			if origins != nil && result.workshop != nil {
				result.workshop.know(spec.Name, oldID)
			}
			if componentIDs != nil {
				newID, _ := stringVal(prepared[spec.PKField])
				componentIDs[normalizeIDKey(oldID)] = newID
			}
			for _, ref := range localDeferred {
				if componentIDs != nil && ref.column == "parent_component_id" {
					componentParents = append(componentParents, ref)
				} else {
					*deferredFKs = append(*deferredFKs, ref)
				}
			}
		}

		switch res {
		case inserted, insertedInactiveRule:
			if res == insertedInactiveRule {
				result.Warnings = append(result.Warnings, fmt.Sprintf("table automation_rules row %d: restored inactive, check rule settings and references", rowIndex))
			}
			result.recordLegacySportGroup(spec.Name, insertCols, targetCols, prepared)
			result.EntitiesImported++
			result.recordClearedRefs(spec.Name, localCleared)
			for _, w := range rowWarnings {
				result.Warnings = append(result.Warnings,
					fmt.Sprintf("table %s row %d: %s", spec.Name, rowIndex, w))
			}
		case skipped:
			result.EntitiesSkipped++
		case skippedSystemRule:
			result.EntitiesSkipped++
			result.Warnings = append(result.Warnings, systemRuleWarning(rowIndex))
		case skippedLayerLimit:
			result.EntitiesSkipped++
			result.Warnings = append(result.Warnings,
				fmt.Sprintf("map layer %q: skipped (the account has reached the limit of own map layers)", rawRow["name"]))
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
		rowIndex++
	}

	if len(componentParents) > 0 {
		if err := restoreComponentParents(ctx, tx, userID, componentIDs, componentParents, result); err != nil {
			return err
		}
	}
	if spec.Name == "activity_gear_assignments" {
		result.gear.finishTable(dec, totalRows)
	}
	if totalRows == 0 {
		return nil
	}

	// 7. Progress callback.
	if onProgress != nil {
		onProgress(ProgressEvent{
			Phase:            spec.Phase,
			Table:            spec.Name,
			EntitiesTotal:    totalRows,
			EntitiesImported: result.EntitiesImported,
			EntitiesSkipped:  result.EntitiesSkipped,
			EntitiesFailed:   result.EntitiesFailed,
		})
	}

	return nil
}

// finishImportRowSavepoint rolls back failed inserts before releasing the
// savepoint. Only then may the caller publish staged state for an eligible result.
func finishImportRowSavepoint(ctx context.Context, tx pgx.Tx, table string, rowIndex int, result insertResult, insertErr error) error {
	if result == failed {
		if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT import_row"); err != nil {
			return fmt.Errorf("importTable %s row %d: rollback savepoint after %v: %w", table, rowIndex, insertErr, err)
		}
	}
	if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT import_row"); err != nil {
		if result == failed {
			return fmt.Errorf("importTable %s row %d: release failed savepoint: %w", table, rowIndex, err)
		}
		return fmt.Errorf("importTable %s row %d: release savepoint: %w", table, rowIndex, err)
	}
	return nil
}

func shouldCommitRowState(spec tableSpec, res insertResult) bool {
	if res == inserted || res == insertedInactiveRule {
		return true
	}
	return res == skipped && spec.Conflict == cmMergeID
}

// exportColumnsForTable reads columns.json from source and returns the column
// list for the given table. Returns nil if columns.json is absent or does not
// contain an entry for table.
func exportColumnsForTable(source Source, table string) []string {
	colMap, err := source.Columns()
	if err != nil || len(colMap) == 0 {
		return nil
	}
	return colMap[table]
}

// ---------------------------------------------------------------------------
// insertRow
// ---------------------------------------------------------------------------

// insertRow dispatches to the appropriate conflict-mode handler and executes
// the INSERT (or skip) for a single prepared row.
//
// oldID is the source-side PK value before remapping; it is used to update
// the IDMap when an existing row is found via natural-key lookup (cmMergeID).
func (e *Engine) insertRow(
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
) (insertResult, error) {
	return e.insertRowWithState(ctx, tx, spec, row, idMap, oldID, userID, insertCols, geometryCols, targetCols, nil)
}

func (e *Engine) insertRowWithState(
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
	restoredTags *restoredTagIndex,
) (insertResult, error) {
	// Backup content is never proof of delivery consent or an in-flight import.
	switch spec.Name {
	case "automation_rules":
		delete(row, "gear_delivery_digest")
	case "activities":
		delete(row, "rule_pending_gear_ids")
		delete(row, "rule_gear_handoff_until")
		// Related rows are imported later and may be absent from an archive.
		// Let each successful recomputation release its own sources.
		row["rule_unavailable_sources"] = append(database.ImportRuleSources(), "gear", "track")
		if !slices.Contains(insertCols, "rule_unavailable_sources") {
			insertCols = append(slices.Clip(insertCols), "rule_unavailable_sources")
		}
	}
	if spec.Name == "file_attachments" && (row["file_id"] == nil || row["entity_id"] == nil) {
		return skippedWithWarning, nil
	}
	if missingRequiredRef(spec.Name, row) {
		return skippedWithWarning, nil
	}
	if spec.Name == "automation_rules" {
		return e.insertAutomationRule(ctx, tx, spec, row, idMap, oldID, userID, insertCols, geometryCols, restoredTags)
	}

	switch spec.Conflict {
	case cmMergeID:
		existingID, found, err := findByNaturalKey(ctx, tx, spec, userID, row)
		if err != nil {
			return failed, err
		}
		if found {
			if err := fillMergedRow(ctx, tx, spec, existingID, userID, row); err != nil {
				return failed, err
			}
			// Re-map oldID → existingID so all downstream FK references resolve to
			// the pre-existing row rather than a fresh UUID that was never inserted.
			if oldID != "" {
				idMap.Set(oldID, existingID)
			}
			return skipped, nil
		}
		return e.doInsert(ctx, tx, spec, row, insertCols, geometryCols, targetCols)

	case cmSkipWarn:
		exists, err := fkTargetExists(ctx, tx, spec, row)
		if err != nil {
			return failed, err
		}
		if !exists {
			return skippedWithWarning, nil
		}
		return e.doInsert(ctx, tx, spec, row, insertCols, geometryCols, targetCols)

	case cmReplaceSetting:
		// In the savepoint of the row: a failed INSERT brings the old row back.
		if err := deleteForReplace(ctx, tx, spec, userID); err != nil {
			return failed, err
		}
		return e.doInsert(ctx, tx, spec, row, insertCols, geometryCols, targetCols)

	default: // cmInsert, cmReplace (delete already done), cmUpsert
		return e.doInsert(ctx, tx, spec, row, insertCols, geometryCols, targetCols)
	}
}

// fillMergedRow adds what the imported row knows about an item that already
// exists. Values of the existing row win.
func fillMergedRow(ctx context.Context, tx pgx.Tx, spec tableSpec, existingID, userID string, row map[string]any) error {
	switch spec.Name {
	case "devices":
		return fillMergedDevice(ctx, tx, existingID, row)
	case "gear":
		if row["garmin_type_settled"] != true {
			return nil
		}
		// Keep the user's decision if both sides agree on the type.
		if _, err := tx.Exec(ctx, `UPDATE gear SET garmin_type_settled=true
			WHERE id=$1 AND user_id=$2 AND type=$3 AND scope=$4`, existingID, userID, row["type"], row["scope"]); err != nil {
			return fmt.Errorf("keep gear type decision: %w", err)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// doInsert
// ---------------------------------------------------------------------------

// doInsert executes the parameterised INSERT for one row.
// Geometry columns are wrapped with ST_GeomFromGeoJSON($n).
// JSONB/array columns are marshalled to []byte so pgx sends them as JSON.
func (e *Engine) doInsert(
	ctx context.Context,
	tx pgx.Tx,
	spec tableSpec,
	row map[string]any,
	insertCols []string,
	geometryCols map[string]bool,
	targetCols []targetColumn,
) (insertResult, error) {
	colParts := make([]string, 0, len(insertCols))
	insertedCols := make([]string, 0, len(insertCols))
	valParts := make([]string, 0, len(insertCols))
	args := make([]any, 0, len(insertCols))

	n := 1
	for _, col := range insertCols {
		val, ok := row[col]
		if !ok {
			continue
		}
		if val == nil && nullFallsBackToDefault(spec.Name, col, targetCols) {
			continue
		}
		colParts = append(colParts, pgx.Identifier{col}.Sanitize())
		insertedCols = append(insertedCols, col)
		if geometryCols[col] {
			if val == nil {
				valParts = append(valParts, fmt.Sprintf("$%d", n))
				args = append(args, nil)
				n++
				continue
			}
			// Value is a GeoJSON string/object from export.
			b, err := marshalGeoJSON(val)
			if err != nil {
				return failed, fmt.Errorf("doInsert %s.%s: marshal geojson: %w", spec.Name, col, err)
			}
			valParts = append(valParts, fmt.Sprintf("ST_GeomFromGeoJSON($%d)", n))
			args = append(args, string(b))
		} else {
			target, _ := targetColumnByName(targetCols, col)
			converted, cvErr := convertValueForTargetColumn(val, col, target)
			if cvErr != nil {
				return failed, fmt.Errorf("doInsert %s.%s: %w", spec.Name, col, cvErr)
			}
			valParts = append(valParts, fmt.Sprintf("$%d", n))
			args = append(args, converted)
		}
		n++
	}

	if len(colParts) == 0 {
		return skipped, nil
	}

	query := fmt.Sprintf(
		"INSERT INTO %s (%s) VALUES (%s)",
		pgx.Identifier{spec.Name}.Sanitize(),
		strings.Join(colParts, ", "),
		strings.Join(valParts, ", "),
	)

	ignoreConflicts := isHealthTable(spec.Name) || spec.IgnoreConflicts
	if spec.Conflict == cmUpsert && len(spec.ConflictKeys) > 0 {
		conflictTargets := make([]string, len(spec.ConflictKeys))
		for i, k := range spec.ConflictKeys {
			conflictTargets[i] = pgx.Identifier{k}.Sanitize()
		}
		var updateParts []string
		for _, col := range insertedCols {
			if slices.Contains(spec.ConflictKeys, col) {
				continue
			}
			ident := pgx.Identifier{col}.Sanitize()
			updateParts = append(updateParts, fmt.Sprintf("%s = EXCLUDED.%s", ident, ident))
		}
		if len(updateParts) > 0 {
			query += fmt.Sprintf(
				" ON CONFLICT (%s) DO UPDATE SET %s",
				strings.Join(conflictTargets, ", "),
				strings.Join(updateParts, ", "),
			)
		} else {
			ignoreConflicts = true
			query += fmt.Sprintf(" ON CONFLICT (%s) DO NOTHING", strings.Join(conflictTargets, ", "))
		}
	} else if spec.adoptAccount {
		// An account without workshop records (fresh, or reset from an
		// empty switch) takes the archive's time zone; its allocator never
		// moves back, so no part number is used twice.
		query += ` ON CONFLICT (user_id) DO UPDATE SET zone = EXCLUDED.zone,
			last_part_number = greatest(workshop_accounts.last_part_number, EXCLUDED.last_part_number)
			WHERE workshop_accounts.taken_over_at IS NULL
			  AND NOT EXISTS (SELECT FROM workshop_operations o WHERE o.user_id = workshop_accounts.user_id)`
	} else if spec.Name == "user_map_layers" {
		// Its allocator retries only occupied sequence IDs left by old restores.
		// Other uniqueness/constraint errors must still fail the row.
		query += " ON CONFLICT (id) DO NOTHING"
		ignoreConflicts = true
	} else if ignoreConflicts {
		query += " ON CONFLICT DO NOTHING"
	}

	tag, err := tx.Exec(ctx, query, args...)
	if err != nil {
		return failed, fmt.Errorf("doInsert %s: %w", spec.Name, err)
	}
	if ignoreConflicts && tag.RowsAffected() == 0 {
		return skipped, nil
	}
	return inserted, nil
}

// isHealthTable reports whether name belongs to the health_ table family.
func isHealthTable(name string) bool {
	return strings.HasPrefix(name, "health_")
}

// extractKeysFromRow returns the map keys of a single row, used as a
// fallback when columns.json is absent in the streaming import path.
func extractKeysFromRow(row map[string]any) []string {
	keys := make([]string, 0, len(row))
	for k := range row {
		keys = append(keys, k)
	}
	return keys
}

func setImportUserRLS(ctx context.Context, tx pgx.Tx, userID string) error {
	if strings.TrimSpace(userID) == "" {
		return fmt.Errorf("set import RLS context: userID is required")
	}
	if err := dbaccount.SetAccount(ctx, tx, userID); err != nil {
		return fmt.Errorf("set import RLS context: %w", err)
	}
	return nil
}
