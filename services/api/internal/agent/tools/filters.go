package tools

import (
	"fmt"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

type ActivityFilters struct {
	TableAlias        string
	matchEmptySubtype bool
	SportType         string
	SubType           *string
	IsElectric        *bool
	IsIndoor          *bool
	IsVirtual         *bool
	IsCommute         *bool
	CountryCodes      []string
}

type SegmentEffortFilters struct {
	Dates         calendar.Range
	SportType     string
	SubType       *string
	IsElectric    *bool
	IsIndoor      *bool
	IsVirtual     *bool
	IsCommute     *bool
	InLeaderboard *bool
}

// visibleUnlessNamed leaves out recordings hidden by a merge or a recording
// group, so a search returns each recording once. An activity named by its ID
// stays reachable. The activity row must be aliased as a.
func visibleUnlessNamed(conditions []string, named bool) []string {
	if named {
		return conditions
	}
	return append(conditions, database.VisibleActivitySQL())
}

// commuteColumn is the value is_commute of a listed recording a of the user $1, by
// the rule of the filter on commutes. Rows such a filter selected have its value.
func commuteColumn(filter *bool) string {
	if filter == nil {
		return database.CommuteSQL(true) + " AS is_commute"
	}
	return fmt.Sprintf("%t AS is_commute", *filter)
}

// applyActivityFilters limits the recordings of the user $1. For a filter on
// commutes the activity row must be aliased as a.
func applyActivityFilters(conditions []string, params []any, filters ActivityFilters) ([]string, []any) {
	prefix := ""
	if filters.TableAlias != "" {
		prefix = filters.TableAlias + "."
	}
	if filters.SportType != "" {
		params = append(params, filters.SportType)
		conditions = append(conditions, fmt.Sprintf("%ssport_type = $%d", prefix, len(params)))
	}
	if filters.SubType != nil {
		if *filters.SubType == "" && filters.matchEmptySubtype {
			conditions = append(conditions, "COALESCE("+prefix+"sub_type, '') = ''")
		} else if *filters.SubType == "" {
			conditions = append(conditions, prefix+"sub_type IS NULL")
		} else {
			params = append(params, *filters.SubType)
			conditions = append(conditions, fmt.Sprintf("%ssub_type = $%d", prefix, len(params)))
		}
	}
	for _, item := range []struct {
		field string
		value *bool
	}{
		{"is_electric", filters.IsElectric},
		{"is_indoor", filters.IsIndoor},
		{"is_virtual", filters.IsVirtual},
	} {
		if item.value == nil {
			continue
		}
		params = append(params, *item.value)
		conditions = append(conditions, fmt.Sprintf("%s%s = $%d", prefix, item.field, len(params)))
	}
	if filters.IsCommute != nil {
		conditions = append(conditions, database.CommuteSQL(*filters.IsCommute))
	}
	if codes := normalizeAgentCountryCodes(filters.CountryCodes); len(codes) > 0 {
		params = append(params, codes)
		conditions = append(conditions, fmt.Sprintf("%svisited_country_codes && $%d::text[]", prefix, len(params)))
	}
	return conditions, params
}

func normalizeAgentCountryCodes(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		code := strings.ToUpper(strings.TrimSpace(raw))
		if len(code) != 2 || seen[code] {
			continue
		}
		seen[code] = true
		out = append(out, code)
	}
	return out
}

// applySegmentEffortFilters limits the efforts se. The dates are those of local_day,
// the day shown for an effort (OutingCalendar.RecordingDaySQL).
func applySegmentEffortFilters(conditions []string, params []any, filters SegmentEffortFilters) ([]string, []any) {
	conditions, params = dayConditions(filters.Dates, conditions, params)
	if filters.SportType != "" {
		params = append(params, filters.SportType)
		conditions = append(conditions, fmt.Sprintf("se.sport_type = $%d", len(params)))
	}
	if filters.SubType != nil {
		if *filters.SubType == "" {
			conditions = append(conditions, "(se.sub_type IS NULL OR se.sub_type = 'generic')")
		} else {
			params = append(params, *filters.SubType)
			conditions = append(conditions, fmt.Sprintf("se.sub_type = $%d", len(params)))
		}
	}
	if filters.InLeaderboard != nil {
		params = append(params, *filters.InLeaderboard)
		conditions = append(conditions, fmt.Sprintf("se.in_leaderboard = $%d", len(params)))
	}
	return applyActivityFilters(conditions, params, ActivityFilters{
		TableAlias: "a",
		IsElectric: filters.IsElectric,
		IsIndoor:   filters.IsIndoor,
		IsVirtual:  filters.IsVirtual,
		IsCommute:  filters.IsCommute,
	})
}
