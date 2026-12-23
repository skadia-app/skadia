package dataimport

import (
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// workshopLinkColumns are the columns through which records outside the
// workshop history refer to equipment, with the table each one refers to.
// These records restore whenever the account holds their equipment, also
// when the archive's equipment and history stay out.
var workshopLinkColumns = map[string]map[string]string{
	"activity_gear_assignments":   {"gear_id": "gear"},
	"activity_gear_removals":      {"gear_id": "gear"},
	"workshop_assignment_reviews": {"gear_id": "gear"},
	"bike_setups":                 {"gear_id": "gear"},
	"gear_distinct_pairs":         {"gear_a": "gear", "gear_b": "gear"},
	"gear_documents":              optionalRefColumns["gear_documents"],
}

// omitsTable reports whether the restore leaves out a whole archive table.
func (p *workshopRestore) omitsTable(table string) bool {
	return p.reason != "" && slices.Contains(workshopOwnTables, table)
}

// know records that the account holds the archive record old as id.
func (p *workshopRestore) know(table, old string) {
	if p.known[table] == nil {
		p.known[table] = map[string]bool{}
	}
	p.known[table][normalizeIDKey(old)] = true
}

// omitsRow reports whether the restore leaves out an archive row the account
// does not hold yet. An account that keeps its equipment takes no equipment
// from the archive, apart from suggestions still waiting for review, and no
// record of equipment it does not hold.
func (p *workshopRestore) omitsRow(table string, row map[string]any) bool {
	if !p.keep {
		return false
	}
	if slices.Contains(workshopLegacyTables, table) {
		review, _ := stringVal(row["review_status"])
		return p.reason != "" || review != workshop.ReviewPending
	}
	columns, linked := workshopLinkColumns[table]
	if !linked {
		return false
	}
	links, held := 0, 0
	for column, target := range columns {
		if old, _ := stringVal(row[column]); old != "" {
			links++
			if p.known[target][normalizeIDKey(old)] {
				held++
			}
		}
	}
	if table == "gear_documents" {
		// A document belongs to the account and to any of its subjects.
		return links > 0 && held == 0
	}
	return held < links
}

// leaveOut counts a row that stays out.
func (p *workshopRestore) leaveOut(table string, result *ImportResult) {
	p.skipped[table]++
	result.EntitiesSkipped++
}
