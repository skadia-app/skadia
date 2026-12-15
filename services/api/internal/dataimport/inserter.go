package dataimport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/automation"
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

// restoredTagIndex maps backup tag names from Phase 2 to their target tag UUIDs.
// Exact case-sensitive names are resolved first; case-insensitive lookup is
// allowed only when no two distinct backup tag names share the same folded key.
// Live local tag names are resolved from DB by target tag UUID in later phases;
// targetNamesByID records which target IDs belong to imported tags. Its names
// are only used as a fallback without a DB transaction.
type restoredTagIndex struct {
	legacyConditionNames bool
	legacySystemRules    bool
	byExactName          map[string]string
	byLowerName          map[string]string
	lowerExactOwner      map[string]string
	ambiguousLower       map[string]bool
	targetNamesByID      map[string]string
}

type restoredTagRecord struct {
	backupName string
	targetID   string
	targetName string
}

func newRestoredTagIndex() *restoredTagIndex {
	return &restoredTagIndex{
		byExactName:     make(map[string]string),
		byLowerName:     make(map[string]string),
		lowerExactOwner: make(map[string]string),
		ambiguousLower:  make(map[string]bool),
		targetNamesByID: make(map[string]string),
	}
}

func (idx *restoredTagIndex) isEmpty() bool {
	return idx == nil || len(idx.byExactName) == 0
}

func (idx *restoredTagIndex) record(backupName, targetID, targetName string) {
	if idx == nil || backupName == "" || targetID == "" {
		return
	}
	normID := normalizeIDKey(targetID)
	idx.byExactName[backupName] = normID
	if targetName != "" {
		idx.targetNamesByID[normID] = targetName
	}
	lowerKey := strings.ToLower(strings.TrimSpace(backupName))
	if lowerKey == "" {
		return
	}
	if idx.ambiguousLower[lowerKey] {
		return
	}
	if prevOwner, exists := idx.lowerExactOwner[lowerKey]; exists {
		if prevOwner != backupName || idx.byLowerName[lowerKey] != normID {
			delete(idx.byLowerName, lowerKey)
			idx.ambiguousLower[lowerKey] = true
		}
		return
	}
	idx.lowerExactOwner[lowerKey] = backupName
	idx.byLowerName[lowerKey] = normID
}

// resolveTargetTagID resolves a backup tag name to its mapped target tag UUID.
// Exact case-sensitive match is checked first (then exact trimmed match);
// case-insensitive fallback is permitted only when unambiguous.
func (idx *restoredTagIndex) resolveTargetTagID(name string) (string, bool) {
	if idx == nil || name == "" {
		return "", false
	}
	if id, ok := idx.byExactName[name]; ok {
		return id, true
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", false
	}
	if trimmed != name {
		if id, ok := idx.byExactName[trimmed]; ok {
			return id, true
		}
	}
	lowerKey := strings.ToLower(trimmed)
	if idx.ambiguousLower[lowerKey] {
		return "", false
	}
	id, ok := idx.byLowerName[lowerKey]
	return id, ok
}

// isAmbiguousLower reports whether two or more distinct backup tag names shared
// the same case-folded key during Phase 2 restoration.
func (idx *restoredTagIndex) isAmbiguousLower(name string) bool {
	if idx == nil {
		return false
	}
	lowerKey := strings.ToLower(strings.TrimSpace(name))
	if lowerKey == "" {
		return false
	}
	return idx.ambiguousLower[lowerKey]
}

func (r *ImportResult) recordRestoredTag(backupName, targetID, targetName string) {
	if r == nil || backupName == "" || targetID == "" {
		return
	}
	if r.restoredTags == nil {
		r.restoredTags = newRestoredTagIndex()
	}
	r.restoredTags.record(backupName, targetID, targetName)
}

func resolveLiveTagNamesTx(
	ctx context.Context,
	tx pgx.Tx,
	userID string,
	tagIDs []string,
	idx *restoredTagIndex,
) (map[string]string, error) {
	if len(tagIDs) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(tagIDs))
	if tx == nil || strings.TrimSpace(userID) == "" {
		if idx != nil {
			for _, id := range tagIDs {
				norm := normalizeIDKey(id)
				if name, ok := idx.targetNamesByID[norm]; ok && name != "" {
					out[norm] = name
				}
			}
		}
		return out, nil
	}
	rows, err := tx.Query(ctx,
		`SELECT lower(id::text), name FROM tags WHERE user_id = $1 AND id = ANY($2::uuid[])`,
		userID, tagIDs,
	)
	if err != nil {
		return nil, fmt.Errorf("resolve live tag names: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, fmt.Errorf("scan live tag name: %w", err)
		}
		if name != "" {
			out[id] = name
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate live tag names: %w", err)
	}
	return out, nil
}

// rewriteActivityTagsTx rewrites backup tag names in activities.tags to the
// current authoritative local tag names resolved by mapped target tag IDs
// inside tx, deduplicating any resulting duplicates while preserving order.
func rewriteActivityTagsTx(
	ctx context.Context,
	tx pgx.Tx,
	userID string,
	row map[string]any,
	restoredTags *restoredTagIndex,
) error {
	if restoredTags == nil || restoredTags.isEmpty() {
		return nil
	}
	raw, ok := row["tags"]
	if !ok || raw == nil {
		return nil
	}
	items, ok := valueSlice(raw)
	if !ok || len(items) == 0 {
		return nil
	}

	resolvedIDs := make([]string, len(items))
	uniqueIDs := make([]string, 0, len(items))
	seenID := make(map[string]bool, len(items))
	for i, item := range items {
		if item == nil {
			continue
		}
		name := fmt.Sprint(item)
		if targetID, found := restoredTags.resolveTargetTagID(name); found {
			resolvedIDs[i] = targetID
			if !seenID[targetID] {
				seenID[targetID] = true
				uniqueIDs = append(uniqueIDs, targetID)
			}
		}
	}
	if len(uniqueIDs) == 0 {
		return nil
	}

	liveNames, err := resolveLiveTagNamesTx(ctx, tx, userID, uniqueIDs, restoredTags)
	if err != nil {
		return err
	}

	rewritten := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	changed := false
	for i, item := range items {
		if item == nil {
			continue
		}
		name := fmt.Sprint(item)
		target := name
		if id := resolvedIDs[i]; id != "" {
			liveName := liveNames[id]
			if liveName == "" {
				// Mapped target tag no longer exists (e.g. deleted concurrently
				// after Phase 2); omit it instead of re-introducing a stale name.
				changed = true
				continue
			}
			if liveName != name {
				changed = true
			}
			target = liveName
		}
		if !seen[target] {
			seen[target] = true
			rewritten = append(rewritten, target)
		} else {
			changed = true
		}
	}
	if changed {
		row["tags"] = rewritten
	}
	return nil
}

// rewriteActivityTags is a convenience wrapper for unit tests without a DB tx.
func rewriteActivityTags(row map[string]any, restoredTags *restoredTagIndex) {
	_ = rewriteActivityTagsTx(context.Background(), nil, "", row, restoredTags)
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
// prepareRow
// ---------------------------------------------------------------------------

// prepareRow transforms a raw export row into a values map ready for INSERT:
//   - replaces user column with target userID
//   - remaps PK through IDMap (generating a new UUID)
//   - remaps FK columns; deferred FKs are set to nil and recorded
//   - clears optional references whose target was not imported and records
//     the column in clearedRefsOut (may be nil)
//   - applies table-specific field overrides
//   - remaps embedded UUIDs in JSONB columns
func (e *Engine) prepareRow(
	spec tableSpec,
	row map[string]any,
	idMap *IDMap,
	userID string,
	insertCols []string,
	deferredFKsOut *[]deferredFK,
	clearedRefsOut *[]string,
) map[string]any {
	out := make(map[string]any, len(row))
	maps.Copy(out, row)

	// 1. User column.
	if userCol := getUserCol(spec); userCol != "" {
		out[userCol] = userID
	}

	// 2. PK remap.
	if spec.PKField != "" {
		if oldID, ok := stringVal(out[spec.PKField]); ok && oldID != "" {
			out[spec.PKField] = idMap.Get(oldID)
		}
	}

	// 3. FK fields remap (skip deferred ones).
	for _, fk := range spec.FKFields {
		if isDeferred(spec, fk) {
			continue
		}
		val := out[fk]
		if val == nil {
			continue
		}
		if oldRef, ok := stringVal(val); ok && oldRef != "" {
			// File-reference columns: use GetIfExists to avoid phantom UUIDs
			// for files that weren't in the export.
			// Required references resolve the same way: a target that was
			// not imported becomes NULL, and insertRow skips the row.
			if isFileRefColumn(spec.Name, fk) || isRequiredRefColumn(spec.Name, fk) {
				if newRef, exists := idMap.GetIfExists(oldRef); exists {
					out[fk] = newRef
				} else {
					out[fk] = nil // Target missing from the export or not imported
				}
			} else if isOptionalRefColumn(spec.Name, fk) {
				if newRef, exists := idMap.GetIfExists(oldRef); exists {
					out[fk] = newRef
				} else {
					// Per row at Debug only; the caller aggregates the
					// counts into one warning per table and column.
					slog.Debug("dataimport: optional reference not in import, cleared",
						"table", spec.Name, "column", fk)
					out[fk] = nil
					if clearedRefsOut != nil {
						*clearedRefsOut = append(*clearedRefsOut, fk)
					}
				}
			} else {
				out[fk] = idMap.Get(oldRef)
			}
		}
	}

	// 4. Deferred FKs: set to nil and record for Phase 5b resolution.
	if spec.PKField != "" {
		for _, fk := range spec.Deferred {
			val := out[fk]
			if val == nil {
				continue
			}
			oldRef, ok := stringVal(val)
			if !ok || oldRef == "" {
				out[fk] = nil
				continue
			}
			// The row's new PK has already been set in step 2.
			newPK, _ := stringVal(out[spec.PKField])
			*deferredFKsOut = append(*deferredFKsOut, deferredFK{
				table:    spec.Name,
				rowID:    newPK,
				column:   fk,
				oldValue: oldRef,
			})
			out[fk] = nil
		}
	}

	// 5. file_attachments: remap entity_id.
	if spec.Name == "file_attachments" {
		if oldEntityID, ok := stringVal(out["entity_id"]); ok && oldEntityID != "" {
			if newEntityID, exists := idMap.GetIfExists(oldEntityID); exists {
				out["entity_id"] = newEntityID
			} else {
				out["entity_id"] = nil
			}
		}
	}

	// 6. deleted_at → nil.
	if _, has := out["deleted_at"]; has {
		out["deleted_at"] = nil
	}

	// 7. oauth_connections: sanitise sensitive fields.
	if spec.Name == "oauth_connections" {
		out["access_token"] = nil
		out["refresh_token"] = nil
		out["token_expiry"] = nil
		out["status"] = "reconnection_required"
	}
	switch spec.Name {
	case "segments":
		out["visibility"] = "private"
		out["access_scope_id"] = nil
		out["source_activity_publish_confirmed_at"] = nil
		out["source_activity_publish_confirmed_by"] = nil
	case "target_places", "target_regions", "target_collections":
		out["lifecycle_owner_kind"] = "user"
		out["lifecycle_owner_ref"] = nil
		out["created_by"] = userID
		out["visibility"] = "private"
		out["access_scope_id"] = nil
	case "target_collection_members":
		out["added_by"] = userID
	case "target_activity_observations":
		out["visibility"] = "private"
		out["access_scope_id"] = nil
		out["visibility_snapshot"] = "private"
		out["authorization_mode"] = "owner"
		out["source_match_id"] = nil
		out["source_effort_id"] = nil
		if oldVersionID, ok := stringVal(out["source_effort_segment_version_id"]); ok && oldVersionID != "" {
			if newVersionID, exists := idMap.GetIfExists(oldVersionID); exists {
				out["source_effort_segment_version_id"] = newVersionID
			} else {
				out["source_effort_segment_version_id"] = nil
			}
		}
	case "target_reports", "target_user_content":
		out["visibility"] = "private"
		out["access_scope_id"] = nil
	case "chat_sessions":
		// A per-session write-trust grant is consent given in the source
		// account; the imported account confirms each write again. The
		// foreign-content marker is kept because it only tightens checks.
		out["auto_confirm_identity"] = nil
	}

	return out
}

// ---------------------------------------------------------------------------
// JSONB remap helpers
// ---------------------------------------------------------------------------

// walkAndRemap recursively traverses a JSONB value (decoded as any) and
// replaces any string value whose key is listed in jsonbRemapKeys with
// its IDMap-mapped counterpart.
func walkAndRemap(val any, idMap *IDMap) any {
	switch v := val.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, child := range v {
			// Check if this key is a remap target across any table.
			if isJSONBRemapKey(k) {
				if s, ok := stringVal(child); ok && s != "" {
					if mapped, exists := idMap.GetIfExists(s); exists {
						out[k] = mapped
					} else {
						out[k] = child // preserve original — entity not in export
					}
					continue
				}
			}
			out[k] = walkAndRemap(child, idMap)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = walkAndRemap(item, idMap)
		}
		return out
	default:
		return val
	}
}

// isJSONBRemapKey reports whether key is a UUID-bearing key that must be
// remapped during JSONB traversal. Keys are defined in jsonbRemapKeys.
func isJSONBRemapKey(key string) bool {
	return jsonbRemapKeys[key]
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

func isTargetOverlayImportTable(name string) bool {
	switch name {
	case "target_activity_observations", "target_reports", "target_user_content":
		return true
	default:
		return false
	}
}

func targetOverlayRowImportable(ctx context.Context, tx pgx.Tx, row map[string]any) (bool, error) {
	subjectKind, _ := stringVal(row["overlay_subject_kind"])
	subjectID, ok := stringVal(row["subject_id"])
	subjectKind = strings.TrimSpace(subjectKind)
	if !ok || strings.TrimSpace(subjectID) == "" {
		return false, nil
	}

	var subjectTable string
	switch subjectKind {
	case "course":
		subjectTable = "segments"
	case "route_publication":
		subjectTable = "route_course_publications"
	case "place":
		subjectTable = "target_places"
	case "region":
		subjectTable = "target_regions"
	case "collection":
		subjectTable = "target_collections"
	default:
		return false, nil
	}
	subjectExists, err := uuidExists(ctx, tx, subjectTable, "id", subjectID)
	if err != nil || !subjectExists {
		return subjectExists, err
	}

	targetVersionID, hasTargetVersion := stringVal(row["target_version_id"])
	if hasTargetVersion && strings.TrimSpace(targetVersionID) != "" {
		switch subjectKind {
		case "course":
			var exists bool
			if err := tx.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM segment_versions
					WHERE id = $1 AND segment_id = $2
				)
			`, targetVersionID, subjectID).Scan(&exists); err != nil {
				return false, fmt.Errorf("target overlay import course version: %w", err)
			}
			if !exists {
				return false, nil
			}
		case "route_publication":
			var exists bool
			if err := tx.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM route_course_publications
					WHERE id = $1 AND course_segment_version_id = $2 AND retired_at IS NULL
				)
			`, subjectID, targetVersionID).Scan(&exists); err != nil {
				return false, fmt.Errorf("target overlay import publication version: %w", err)
			}
			if !exists {
				return false, nil
			}
		default:
			return false, nil
		}
	}

	for _, activityCol := range []string{"activity_id", "source_activity_id"} {
		activityID, ok := stringVal(row[activityCol])
		if !ok || strings.TrimSpace(activityID) == "" {
			continue
		}
		exists, err := uuidExists(ctx, tx, "activities", "id", activityID)
		if err != nil || !exists {
			return exists, err
		}
	}

	return true, nil
}

func uuidExists(ctx context.Context, tx pgx.Tx, table, column, id string) (bool, error) {
	var exists bool
	if err := tx.QueryRow(ctx,
		fmt.Sprintf(
			"SELECT EXISTS(SELECT 1 FROM %s WHERE %s = $1)",
			pgx.Identifier{table}.Sanitize(),
			pgx.Identifier{column}.Sanitize(),
		),
		id,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("target overlay import lookup %s.%s: %w", table, column, err)
	}
	return exists, nil
}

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

func deriveLegacySystemTagCode(name string) string {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		return ""
	}
	for _, spec := range automation.SystemTags {
		if strings.ToLower(spec.Name) == key {
			return spec.Code
		}
	}
	for _, spec := range automation.WeatherTagSpecs {
		if strings.ToLower(spec.Name) == key {
			return spec.Code
		}
	}
	return ""
}

// inferLegacySystemTagCode derives a system_code only for pre-system_code
// backups where the system_code column/key was omitted from the export.
// Modern backups carrying an explicit "system_code": null preserve uncoded
// rows independently. For pre-column backups, legacy automatic "Wettkampf"
// rows (is_auto=true, is_system=false) are consolidated into system_code="race"
// matching migration 000441.
func inferLegacySystemTagCode(name string, isSystem, isAuto, hasExplicitSystemCode bool) (code string, promotedLegacyAutoRace bool) {
	if hasExplicitSystemCode {
		return "", false
	}
	if isSystem {
		return deriveLegacySystemTagCode(name), false
	}
	if isAuto && strings.ToLower(strings.TrimSpace(name)) == "wettkampf" {
		return "race", true
	}
	return "", false
}

func tagNameExistsTx(ctx context.Context, tx pgx.Tx, userID, name string) (bool, error) {
	var exists bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM tags WHERE user_id = $1 AND name = $2)`,
		userID, name,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("check tag name collision: %w", err)
	}
	return exists, nil
}

func disambiguateImportedCustomTagName(ctx context.Context, tx pgx.Tx, userID, baseName string, reservedNames map[string]bool) (string, error) {
	exists, err := tagNameExistsTx(ctx, tx, userID, baseName)
	if err != nil || !exists {
		return baseName, err
	}
	for i := range 1000 {
		var candidate string
		if i == 0 {
			candidate = baseName + " (Import)"
		} else {
			candidate = fmt.Sprintf("%s (Import %d)", baseName, i+1)
		}
		if reservedNames[candidate] {
			continue
		}
		taken, err := tagNameExistsTx(ctx, tx, userID, candidate)
		if err != nil {
			return "", err
		}
		if !taken {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("disambiguate imported tag %q: no free name available", baseName)
}

func disambiguateImportedSystemTagName(ctx context.Context, tx pgx.Tx, userID, baseName, systemCode string, reservedNames map[string]bool) (string, error) {
	exists, err := tagNameExistsTx(ctx, tx, userID, baseName)
	if err != nil || !exists {
		return baseName, err
	}
	candidates := []string{
		baseName + " (System)",
		fmt.Sprintf("%s (%s)", baseName, systemCode),
	}
	for _, candidate := range candidates {
		if reservedNames[candidate] {
			continue
		}
		taken, err := tagNameExistsTx(ctx, tx, userID, candidate)
		if err != nil {
			return "", err
		}
		if !taken {
			return candidate, nil
		}
	}
	for i := 2; i <= 1000; i++ {
		candidate := fmt.Sprintf("%s (%s-%d)", baseName, systemCode, i)
		if reservedNames[candidate] {
			continue
		}
		taken, err := tagNameExistsTx(ctx, tx, userID, candidate)
		if err != nil {
			return "", err
		}
		if !taken {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("disambiguate imported system tag %q: no free name available", baseName)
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

func (e *Engine) insertAutomationRule(
	ctx context.Context,
	tx pgx.Tx,
	spec tableSpec,
	row map[string]any,
	idMap *IDMap,
	oldID string,
	userID string,
	insertCols []string,
	geometryCols map[string]bool,
	restoredTags *restoredTagIndex,
) (insertResult, error) {
	if err := setImportUserRLS(ctx, tx, userID); err != nil {
		return failed, err
	}
	isSystem, valid := row["is_system"].(bool)
	if (!valid && row["is_system"] != nil) || (!isSystem && row["system_type"] != nil) {
		return skippedSystemRule, nil
	}
	// Revisions are local to this installation. Preserve the source timestamp
	// even for older archives that only recorded creation time.
	delete(row, "version")
	if row["updated_at"] == nil {
		row["updated_at"] = row["created_at"]
	}
	if row["updated_at"] == nil {
		delete(row, "updated_at") // use the database default on insert
	} else if !slices.Contains(insertCols, "updated_at") {
		insertCols = append(slices.Clip(insertCols), "updated_at")
	}
	row["is_system"] = isSystem
	existingID, found, err := findAutomationRuleForImport(ctx, tx, userID, row, isSystem)
	if err != nil {
		return failed, err
	}
	if isSystem || !found {
		var disposition insertResult
		insertCols, disposition, err = prepareImportedRule(ctx, tx, userID, existingID, row, insertCols, idMap, restoredTags)
		if err != nil || disposition == skippedSystemRule {
			return disposition, err
		}
		if !found {
			res, err := e.doInsert(ctx, tx, spec, row, insertCols, geometryCols, nil)
			if res == inserted {
				return disposition, nil
			}
			return res, err
		}
		if oldID != "" {
			idMap.Set(oldID, existingID)
		}
		if err := updateExistingSystemAutomationRule(ctx, tx, existingID, userID, row, insertCols); err != nil {
			return failed, err
		}
		return skipped, nil
	}

	// Non-system rule matched an existing local rule by name. If the local rule
	// is still an unmodified, unused SeedRecommendedRules default, replace it
	// completely from the backup; otherwise keep the user's local rule untouched.
	unmodifiedSeed, err := isUnmodifiedSeededRecommendedRule(ctx, tx, userID, existingID)
	if err != nil {
		return failed, err
	}
	if !unmodifiedSeed {
		if oldID != "" {
			idMap.Set(oldID, existingID)
		}
		return skipped, nil
	}
	replacement, disposition, err := prepareRecommendedRuleReplacement(ctx, tx, userID, existingID, row, idMap, restoredTags)
	if err != nil {
		return failed, err
	}
	if err := replaceRecommendedAutomationRule(ctx, tx, existingID, userID, replacement, row["updated_at"]); err != nil {
		return failed, err
	}
	if oldID != "" {
		idMap.Set(oldID, existingID)
	}
	return disposition, nil
}

func replaceRecommendedAutomationRule(ctx context.Context, tx pgx.Tx, existingID, userID string, r *model.AutomationRule, updatedAt any) error {
	conditions := []byte(r.Conditions)
	if len(bytes.TrimSpace(conditions)) == 0 || string(bytes.TrimSpace(conditions)) == "null" {
		conditions = []byte("[]")
	}
	actions := []byte(r.Actions)
	if len(bytes.TrimSpace(actions)) == 0 || string(bytes.TrimSpace(actions)) == "null" {
		actions = []byte("[]")
	}
	var condGroups any
	if len(bytes.TrimSpace(r.ConditionGroups)) > 0 && string(bytes.TrimSpace(r.ConditionGroups)) != "null" {
		condGroups = []byte(r.ConditionGroups)
	}
	var branches any
	if len(bytes.TrimSpace(r.Branches)) > 0 && string(bytes.TrimSpace(r.Branches)) != "null" {
		branches = []byte(r.Branches)
	}
	tag, err := tx.Exec(ctx, `
		UPDATE automation_rules
		SET name = $1,
		    is_active = $2,
		    priority = $3,
		    conditions = $4::jsonb,
		    conditions_logic = $5,
		    condition_groups = $6::jsonb,
		    actions = $7::jsonb,
		    branches = $8::jsonb,
		    trigger_event = $9,
		    stop_on_match = $10,
		    apply_retroactively = $11,
		    last_warning_at = $12,
		    last_warning_code = $13,
		    last_warning_message = $14,
		    version = version + 1,
		    updated_at = COALESCE($17::timestamptz, NOW())
		WHERE id = $15 AND user_id = $16 AND is_system = false`,
		r.Name,
		r.IsActive,
		r.Priority,
		conditions,
		r.ConditionsLogic,
		condGroups,
		actions,
		branches,
		r.TriggerEvent,
		r.StopOnMatch,
		r.ApplyRetroactive,
		r.LastWarningAt,
		r.LastWarningCode,
		r.LastWarningMsg,
		existingID,
		userID,
		updatedAt,
	)
	if err != nil {
		return fmt.Errorf("replace recommended automation rule: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("replace recommended automation rule: target rule %s not updated", existingID)
	}
	return nil
}

func findAutomationRuleForImport(ctx context.Context, tx pgx.Tx, userID string, row map[string]any, isSystem bool) (string, bool, error) {
	var query string
	var args []any
	if isSystem {
		systemType, ok := stringVal(row["system_type"])
		if !ok || strings.TrimSpace(systemType) == "" {
			return "", false, nil
		}
		query = `
			SELECT id::text
			FROM automation_rules
			WHERE user_id = $1 AND is_system = true AND system_type = $2
			LIMIT 1 FOR UPDATE`
		args = []any{userID, systemType}
	} else {
		name, ok := stringVal(row["name"])
		if !ok || strings.TrimSpace(name) == "" {
			return "", false, nil
		}
		query = `
			SELECT id::text
			FROM automation_rules
			WHERE user_id = $1 AND is_system = false AND name = $2
			LIMIT 1 FOR UPDATE`
		args = []any{userID, name}
	}

	var existingID string
	err := tx.QueryRow(ctx, query, args...).Scan(&existingID)
	if err == pgx.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("find automation_rules import match: %w", err)
	}
	return existingID, true, nil
}

func updateExistingSystemAutomationRule(ctx context.Context, tx pgx.Tx, existingID, userID string, row map[string]any, insertCols []string) error {
	mutable := map[string]bool{
		"name":                true,
		"is_active":           true,
		"priority":            true,
		"conditions":          true,
		"conditions_logic":    true,
		"condition_groups":    true,
		"actions":             true,
		"trigger_event":       true,
		"stop_on_match":       true,
		"apply_retroactively": true,
		"branches":            true,
	}
	var sets []string
	var args []any
	for _, col := range insertCols {
		if !mutable[col] {
			continue
		}
		val, ok := row[col]
		if !ok {
			continue
		}
		converted, err := convertValue(val, col)
		if err != nil {
			return fmt.Errorf("update automation_rules.%s: %w", col, err)
		}
		args = append(args, converted)
		sets = append(sets, fmt.Sprintf("%s = $%d", pgx.Identifier{col}.Sanitize(), len(args)))
	}
	if len(sets) == 0 {
		return nil
	}
	args = append(args, row["updated_at"])
	sets = append(sets, "version = version + 1", fmt.Sprintf("updated_at = COALESCE($%d::timestamptz, NOW())", len(args)))
	args = append(args, existingID, userID)
	query := fmt.Sprintf(
		`UPDATE automation_rules SET %s WHERE id = $%d AND user_id = $%d AND is_system = true`,
		strings.Join(sets, ", "),
		len(args)-1,
		len(args),
	)
	if _, err := tx.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("update existing system automation rule: %w", err)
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

// ---------------------------------------------------------------------------
// Helper functions
// ---------------------------------------------------------------------------

// nullDefaultColumns lists columns that became NOT NULL with a default after
// older exports were written. Those exports may carry an explicit NULL, which
// the target now rejects; omitting the column lets the default apply instead.
//
// This is deliberately an explicit list rather than every NOT NULL + default
// column: some tables (e.g. segment_versions eligibility_* snapshot columns)
// have BEFORE INSERT triggers that derive a value from other rows when the
// incoming value is NULL, and substituting the column default would bypass
// that derivation. The activities flags below have no such NULL-specific
// derivation: sync_system_flags_and_tags coalesces is_indoor to false before
// OR-ing in the 'Indoor' tag, so the default yields the same result.
var nullDefaultColumns = map[string]map[string]bool{
	"activities":    {"is_indoor": true, "hide_map": true, "is_round_trip": true},
	"activity_tags": {"assigned_by": true},
}

// nullFallsBackToDefault reports whether a NULL export value for table.col
// should be omitted from the INSERT so the target column default applies. The
// target metadata must confirm the column is NOT NULL and has a default.
func nullFallsBackToDefault(table, col string, targetCols []targetColumn) bool {
	if !nullDefaultColumns[table][col] {
		return false
	}
	target, ok := targetColumnByName(targetCols, col)
	return ok && !target.IsNullable && target.HasDefault
}

// convertValue coerces val into a type that pgx can bind directly.
// Maps and slices are JSON-marshalled to []byte so pgx sends them as JSONB.
// col is included in error messages for diagnostics.
func convertValue(val any, col string) (any, error) {
	if val == nil {
		return nil, nil
	}
	switch val.(type) {
	case map[string]any, []any:
		b, err := json.Marshal(val)
		if err != nil {
			return nil, fmt.Errorf("convertValue: marshal column %q: %w", col, err)
		}
		return b, nil
	default:
		return val, nil
	}
}

func convertValueForTargetColumn(val any, col string, target targetColumn) (any, error) {
	if isPostgresArrayUDT(target.UDTName) {
		return convertArrayValue(val, col, target.UDTName)
	}
	return convertValue(val, col)
}

func isPostgresArrayUDT(udtName string) bool {
	return strings.HasPrefix(udtName, "_")
}

func convertArrayValue(val any, col, udtName string) (any, error) {
	if val == nil {
		return nil, nil
	}
	items, ok := valueSlice(val)
	if !ok {
		return val, nil
	}
	switch udtName {
	case "_text":
		out := make([]string, len(items))
		for i, item := range items {
			if item == nil {
				return nil, fmt.Errorf("convertArrayValue: column %q contains null element", col)
			}
			out[i] = fmt.Sprint(item)
		}
		return out, nil
	case "_bool":
		out := make([]bool, len(items))
		for i, item := range items {
			v, ok := item.(bool)
			if !ok {
				return nil, fmt.Errorf("convertArrayValue: column %q has non-boolean value %v", col, item)
			}
			out[i] = v
		}
		return out, nil
	case "_int2":
		out := make([]int16, len(items))
		for i, item := range items {
			n, err := int64ArrayValue(item, col)
			if err != nil {
				return nil, err
			}
			if n < -32768 || n > 32767 {
				return nil, fmt.Errorf("convertArrayValue: column %q value %d overflows int2", col, n)
			}
			out[i] = int16(n)
		}
		return out, nil
	case "_int4":
		out := make([]int32, len(items))
		for i, item := range items {
			n, err := int64ArrayValue(item, col)
			if err != nil {
				return nil, err
			}
			if n < -2147483648 || n > 2147483647 {
				return nil, fmt.Errorf("convertArrayValue: column %q value %d overflows int4", col, n)
			}
			out[i] = int32(n)
		}
		return out, nil
	case "_int8":
		out := make([]int64, len(items))
		for i, item := range items {
			n, err := int64ArrayValue(item, col)
			if err != nil {
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	case "_float4":
		out := make([]float32, len(items))
		for i, item := range items {
			n, err := float64ArrayValue(item, col)
			if err != nil {
				return nil, err
			}
			out[i] = float32(n)
		}
		return out, nil
	case "_float8":
		out := make([]float64, len(items))
		for i, item := range items {
			n, err := float64ArrayValue(item, col)
			if err != nil {
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	default:
		return nil, fmt.Errorf("convertArrayValue: unsupported SQL array type %q for column %q", udtName, col)
	}
}

func valueSlice(val any) ([]any, bool) {
	switch v := val.(type) {
	case []any:
		return v, true
	case []string:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out, true
	case []int:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out, true
	case []int16:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out, true
	case []int32:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out, true
	case []int64:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out, true
	case []float32:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out, true
	case []float64:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out, true
	default:
		return nil, false
	}
}

func int64ArrayValue(val any, col string) (int64, error) {
	switch v := val.(type) {
	case int:
		return int64(v), nil
	case int16:
		return int64(v), nil
	case int32:
		return int64(v), nil
	case int64:
		return v, nil
	case float64:
		if v != float64(int64(v)) {
			return 0, fmt.Errorf("convertArrayValue: column %q has non-integer value %v", col, v)
		}
		return int64(v), nil
	default:
		return 0, fmt.Errorf("convertArrayValue: column %q has non-integer value %v", col, val)
	}
}

func float64ArrayValue(val any, col string) (float64, error) {
	switch v := val.(type) {
	case int:
		return float64(v), nil
	case int16:
		return float64(v), nil
	case int32:
		return float64(v), nil
	case int64:
		return float64(v), nil
	case float32:
		return float64(v), nil
	case float64:
		return v, nil
	default:
		return 0, fmt.Errorf("convertArrayValue: column %q has non-numeric value %v", col, val)
	}
}

// marshalGeoJSON marshals a GeoJSON value (string or map) to []byte suitable
// for ST_GeomFromGeoJSON.
func marshalGeoJSON(val any) ([]byte, error) {
	switch v := val.(type) {
	case string:
		return []byte(v), nil
	default:
		return json.Marshal(v)
	}
}

// isDeferred reports whether col appears in spec.Deferred.
func isDeferred(spec tableSpec, col string) bool {
	return slices.Contains(spec.Deferred, col)
}

// isHealthTable reports whether name belongs to the health_ table family.
func isHealthTable(name string) bool {
	return strings.HasPrefix(name, "health_")
}

// extractOldID returns the original (pre-remap) PK value from a raw export row.
// After prepareRow the PK is already replaced; callers should pass the raw row.
func extractOldID(row map[string]any, spec tableSpec) string {
	if spec.PKField == "" {
		return ""
	}
	id, _ := stringVal(row[spec.PKField])
	return id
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

// stringVal asserts val as string. Returns ("", false) for nil or non-string.
func stringVal(val any) (string, bool) {
	if val == nil {
		return "", false
	}
	s, ok := val.(string)
	return s, ok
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
