package database

import (
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// CountingColumnsSQL lists the stored flags in CountingAreas order for
// projections and INSERT ... SELECT copies. The alias is internal SQL.
func CountingColumnsSQL(alias string) string {
	if alias != "" {
		alias += "."
	}
	columns := make([]string, len(model.CountingAreas))
	for i, area := range model.CountingAreas {
		columns[i] = alias + model.CountingColumn(area)
	}
	return strings.Join(columns, ", ")
}

// AddCountingExclusionsSQL extends an UPDATE's SET list for restore and
// fusion. Keep the target's own exclusions, even if a source counts.
func AddCountingExclusionsSQL(counts model.Counting) string {
	var sets strings.Builder
	for _, area := range model.CountingAreas {
		if enabled, ok := counts[area]; ok && !enabled {
			sets.WriteString(", ")
			sets.WriteString(model.CountingColumn(area))
			sets.WriteString(" = true")
		}
	}
	return sets.String()
}
