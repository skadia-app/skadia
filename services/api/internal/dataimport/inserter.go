package dataimport

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ---------------------------------------------------------------------------
// Result types
// ---------------------------------------------------------------------------

// ImportResult summarises a completed import run.
type ImportResult struct {
	UserID           string
	PhasesCompleted  int
	EntitiesImported int
	EntitiesSkipped  int
	EntitiesFailed   int
	FilesImported    int
	BytesImported    int64
	Errors           []ImportError
	Warnings         []string
	Duration         time.Duration
	importedFileIDs  []string
	// Only committed activity IDs from archives predating UUID tag conditions.
	legacyTagActivityIDs []string
	legacyIntervalTagID  string
	// clearedRefs counts imported rows per table and column whose optional
	// reference was cleared because the target row was not imported.
	clearedRefs  map[clearedRefKey]int
	gear         *restoredGear
	restoredTags *restoredTagIndex
}

// clearedRefKey identifies one optional reference column (see
// optionalRefColumns).
type clearedRefKey struct {
	table  string
	column string
}

// recordClearedRefs counts the optional reference columns that prepareRow
// cleared on one row that was actually inserted.
func (r *ImportResult) recordClearedRefs(table string, columns []string) {
	if len(columns) == 0 {
		return
	}
	if r.clearedRefs == nil {
		r.clearedRefs = make(map[clearedRefKey]int)
	}
	for _, col := range columns {
		r.clearedRefs[clearedRefKey{table: table, column: col}]++
	}
}

// flushClearedRefWarnings turns the counted reference clears into one log line
// and one user-facing warning per table and column, then resets the counters.
func (r *ImportResult) flushClearedRefWarnings() {
	if len(r.clearedRefs) == 0 {
		return
	}
	keys := make([]clearedRefKey, 0, len(r.clearedRefs))
	for k := range r.clearedRefs {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].table != keys[j].table {
			return keys[i].table < keys[j].table
		}
		return keys[i].column < keys[j].column
	})
	for _, k := range keys {
		n := r.clearedRefs[k]
		slog.Warn("dataimport: optional references not in import, cleared",
			"table", k.table, "column", k.column, "rows", n)
		r.Warnings = append(r.Warnings, fmt.Sprintf(
			"table %s column %s: %d rows referenced a row that is not in the export or failed to import — reference cleared",
			k.table, k.column, n))
	}
	r.clearedRefs = nil
}

// ImportError captures a single row-level import failure.
type ImportError struct {
	Phase    int
	Table    string
	RowIndex int
	OldID    string
	Error    string
}

// ---------------------------------------------------------------------------
// insertResult enum
// ---------------------------------------------------------------------------

type insertResult int

const (
	inserted insertResult = iota
	skipped
	skippedWithWarning
	skippedSystemRule
	insertedInactiveRule
	failed
)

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
	// Map layer addresses are checked with one checker per import, so each
	// host is looked up once and a missing DNS does not delay every row.
	var layerAddresses *model.LayerAddressChecker
	if spec.Name == "user_map_layers" {
		layerAddresses = model.NewLayerAddressChecker(ctx, e.lookupLayerHost)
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
		var localDeferred []deferredFK
		var localCleared []string
		prepared := e.prepareRow(spec, rawRow, rowIDMap, userID, insertCols, &localDeferred, &localCleared)
		if spec.Name == "activity_tags" && result.legacyIntervalTagID != "" &&
			prepared["tag_id"] == result.legacyIntervalTagID && prepared["assigned_by"] == "auto" {
			prepared["assigned_by"] = "rule"
		}
		if spec.Name == "gear_documents" {
			e.normalizeImportedGearDocumentType(ctx, userID, prepared)
		}

		if _, err := tx.Exec(ctx, "SAVEPOINT import_row"); err != nil {
			return fmt.Errorf("importTable %s row %d: savepoint: %w", spec.Name, rowIndex, err)
		}
		rowSpec := spec
		if keepLegacyRecorder {
			rowSpec.Conflict = cmInsert
		}
		res, insertErr := e.insertRowWithState(ctx, tx, rowSpec, prepared, rowIDMap, oldID, userID, insertCols, geometryCols, targetCols, result.restoredTags, false, nil, nil)
		if keepLegacyRecorder {
			// Roll back the phase on a serial collision. Continuing would
			// leave the imported rules without their original device.
			if insertErr != nil {
				return fmt.Errorf("cannot keep configured legacy recorder separate: %w", insertErr)
			}
			result.Warnings = append(result.Warnings, "A configured legacy recording device was kept separate. Review its name and rules before reassigning activities.")
		}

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
		}

		switch res {
		case inserted, insertedInactiveRule:
			if res == insertedInactiveRule {
				result.Warnings = append(result.Warnings, fmt.Sprintf("table automation_rules row %d: restored inactive, check rule settings and references", rowIndex))
			}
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
	return e.insertRowWithState(ctx, tx, spec, row, idMap, oldID, userID, insertCols, geometryCols, targetCols, nil, false, nil, nil)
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
	hasExplicitSystemCode bool,
	reservedTagNames map[string]bool,
	restoredTagOut *restoredTagRecord,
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
	if spec.Name == "tags" {
		return e.insertTagRow(ctx, tx, spec, row, idMap, oldID, userID, insertCols, geometryCols, targetCols, hasExplicitSystemCode, reservedTagNames, restoredTagOut)
	}
	if spec.Name == "automation_rules" {
		return e.insertAutomationRule(ctx, tx, spec, row, idMap, oldID, userID, insertCols, geometryCols, restoredTags)
	}
	if isTargetOverlayImportTable(spec.Name) {
		importable, err := targetOverlayRowImportable(ctx, tx, row)
		if err != nil {
			return failed, err
		}
		if !importable {
			return skippedWithWarning, nil
		}
		return e.doInsert(ctx, tx, spec, row, insertCols, geometryCols, targetCols)
	}

	switch spec.Conflict {
	case cmMergeID:
		existingID, found, err := findByNaturalKey(ctx, tx, spec, userID, row)
		if err != nil {
			return failed, err
		}
		if found {
			if spec.Name == "devices" {
				if err := fillMergedDevice(ctx, tx, existingID, row); err != nil {
					return failed, err
				}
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

	default: // cmInsert, cmReplace (delete already done), cmUpsert
		return e.doInsert(ctx, tx, spec, row, insertCols, geometryCols, targetCols)
	}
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
	if _, err := tx.Exec(ctx, "SELECT set_config('app.current_user_id', $1, true)", userID); err != nil {
		return fmt.Errorf("set import RLS context: %w", err)
	}
	return nil
}
