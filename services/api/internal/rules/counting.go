package rules

import (
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// CountingChange is one atomic write. Its individual fields are used for
// comparisons and to advance the state seen by subsequent rules.
type CountingChange struct {
	areas  []string
	counts bool
}

func NewCountingChange(areas, counts any) (CountingChange, bool) {
	include, ok := counts.(bool)
	if !ok {
		return CountingChange{}, false
	}
	var selected []string
	switch list := areas.(type) {
	case []string:
		selected = list
	case []any:
		if len(list) > len(model.CountingAreas) {
			return CountingChange{}, false
		}
		for _, raw := range list {
			area, _ := raw.(string)
			selected = append(selected, area)
		}
	}
	if len(selected) == 0 || len(selected) > len(model.CountingAreas) {
		return CountingChange{}, false
	}
	// Project in catalog order. A duplicate or unknown area makes the
	// projection shorter, invalidating the entire action.
	var ordered []string
	for _, area := range model.CountingAreas {
		if slices.Contains(selected, area) {
			ordered = append(ordered, area)
		}
	}
	if len(ordered) != len(selected) {
		return CountingChange{}, false
	}
	return CountingChange{areas: ordered, counts: include}, true
}

func LegacyCountingChange(field string, excluded bool) (CountingChange, bool) {
	switch field {
	case "exclude_from_stats":
		return NewCountingChange(model.LegacyStatsAreas, !excluded)
	case "exclude_from_heatmap":
		return NewCountingChange([]string{"heatmap"}, !excluded)
	}
	return CountingChange{}, false
}

// Without leaves out the areas whose column is listed.
func (c CountingChange) Without(columns []string) CountingChange {
	c.areas = slices.DeleteFunc(slices.Clone(c.areas), func(area string) bool {
		return slices.Contains(columns, model.CountingColumn(area))
	})
	return c
}

func (c CountingChange) Fields() []ActivityChange {
	fields := make([]ActivityChange, 0, len(c.areas))
	for _, area := range c.areas {
		fields = append(fields, ActivityChange{Field: model.CountingColumn(area), Value: !c.counts})
	}
	return fields
}
