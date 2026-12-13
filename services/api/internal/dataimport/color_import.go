package dataimport

import (
	"fmt"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// importColorColumn is a user-chosen color column of an imported table and
// the value that replaces an imported value which is not a hex color.
type importColorColumn struct {
	name string
	// fallback is the API default. nil only for a nullable column: it
	// stores NULL (a marker without a color shows the color of its map).
	fallback any
}

// importColorColumns lists the tables whose colors the API checks with
// model.NormalizeHexColor. tags.color, tags.text_color,
// user_privacy_zones.color and custom_maps.color are NOT NULL, so their
// fallback is never nil; custom_map_markers.color is nullable.
var importColorColumns = map[string][]importColorColumn{
	"tags": {
		{name: "color", fallback: model.DefaultTagColor},
		{name: "text_color", fallback: model.DefaultTagTextColor},
	},
	"user_privacy_zones": {{name: "color", fallback: model.DefaultPrivacyZoneColor}},
	"custom_maps":        {{name: "color", fallback: model.DefaultCustomMapColor}},
	"custom_map_markers": {{name: "color", fallback: nil}},
}

// normalizeImportColors applies the color check of the API to an imported
// row in place: a hex color is stored in its "#RRGGBB" form; null, an empty
// or blank value and any other value are replaced by the default the API
// uses for an empty color (NULL for a marker). The row is kept, so the
// activities, routes and rules that refer to a tag, or the markers of a
// map, are not lost over a color. A missing column is left to the table
// default. It returns one warning per non-empty value that is not a hex
// color, naming only the column.
func normalizeImportColors(table string, row map[string]any) []string {
	var warnings []string
	for _, col := range importColorColumns[table] {
		v, present := row[col.name]
		if !present {
			continue
		}
		if v == nil {
			// An explicit null would fail the insert into a NOT NULL column.
			row[col.name] = col.fallback
			continue
		}
		if s, ok := v.(string); ok {
			if normalized, ok := model.NormalizeHexColor(s); ok {
				row[col.name] = normalized
				continue
			}
			if strings.TrimSpace(s) == "" {
				// The API stores its default for an empty color too.
				row[col.name] = col.fallback
				continue
			}
		}
		row[col.name] = col.fallback
		warnings = append(warnings, fmt.Sprintf("%s is not a hex color; the default color is used", col.name))
	}
	return warnings
}
