package dataimport

import (
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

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
	// WorkshopNotice names the reason of the workshop review notice when
	// the archive's workshop records were not restored; "" otherwise.
	WorkshopNotice  string
	importedFileIDs []string
	// Newly inserted groups from archives predating explicit sport choices.
	legacySportGroupIDs []string
	// Only committed activity IDs from archives predating UUID tag conditions.
	legacyTagActivityIDs []string
	legacyIntervalTagID  string
	// clearedRefs counts imported rows per table and column whose optional
	// reference was cleared because the target row was not imported.
	clearedRefs         map[clearedRefKey]int
	gear                *restoredGear
	restoredTags        *restoredTagIndex
	restoredMapViewport *restoredMapViewport
	workshop            *workshopRestore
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

// warnFailure notes for the user what did not work. The note only has a fixed
// reason: the error itself can name paths and servers and is in the log.
func (r *ImportResult) warnFailure(what string, err error) {
	slog.Warn("dataimport: "+what, "error", err)
	r.Warnings = append(r.Warnings, what+": "+importdiag.SafeErrorReason(err))
}
