package dataimport

import (
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// omitsTable reports whether the restore leaves out a whole archive table.
func (p *workshopRestore) omitsTable(table string) bool {
	return p.reason != "" && slices.Contains(workshopOwnTables, table)
}

// omitsRow reports whether the restore leaves out an archive row the account
// does not hold yet. An account that keeps its equipment takes no equipment
// from the archive, apart from suggestions still waiting for review.
func (p *workshopRestore) omitsRow(table string, row map[string]any) bool {
	if !p.keep {
		return false
	}
	if slices.Contains(workshopLegacyTables, table) {
		review, _ := stringVal(row["review_status"])
		return p.reason != "" || review != workshop.ReviewPending
	}
	return false
}

// leaveOut counts a row that stays out.
func (p *workshopRestore) leaveOut(table string, result *ImportResult) {
	p.skipped[table]++
	result.EntitiesSkipped++
}
