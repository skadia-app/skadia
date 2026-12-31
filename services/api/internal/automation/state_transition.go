package automation

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/rules"
	"github.com/skadia-app/skadia/services/api/internal/sport"
	"github.com/skadia-app/skadia/services/api/internal/tags"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// CommittedChangeOutcome is the actual result of a successful write, or
// the result after applying the equivalent guards in a preview.
type CommittedChangeOutcome struct {
	Field string
	Value any
}

type StateLookup struct {
	tags      map[string]tagInfo
	gearNames map[string]string
}

// Load display names and modifier identities once per user and batch.
func loadStateLookup(ctx context.Context, q database.Querier, userID string, includeGear bool) (StateLookup, error) {
	lookup := StateLookup{tags: map[string]tagInfo{}, gearNames: map[string]string{}}
	sql := `SELECT id::text,name,is_system,COALESCE(system_code,''),false FROM tags WHERE user_id=$1`
	if includeGear {
		sql += `
 UNION ALL SELECT id::text,name,false,'',true FROM gear WHERE user_id=$1 AND ` + workshop.NotConvertedSQL
	}
	rows, err := q.Query(ctx, sql, userID)
	if err != nil {
		return lookup, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var t tagInfo
		var gear bool
		if err := rows.Scan(&id, &t.name, &t.system, &t.systemCode, &gear); err != nil {
			return lookup, err
		}
		if gear {
			lookup.gearNames[id] = t.name
		} else {
			lookup.tags[id] = t
		}
	}
	return lookup, rows.Err()
}

func cloneRuleInput(input map[string]any) map[string]any {
	result := maps.Clone(input)
	if result == nil {
		return map[string]any{}
	}
	for k, raw := range result {
		switch v := raw.(type) {
		case []string:
			result[k] = slices.Clone(v)
		case []map[string]any:
			items := slices.Clone(v)
			for i, item := range items {
				items[i] = cloneRuleInput(item)
			}
			result[k] = items
		}
	}
	return result
}

func setMember(m map[string]any, key, value string, present bool) {
	items, _ := m[key].([]string)
	if present {
		if !slices.Contains(items, value) {
			m[key] = append(items, value)
		}
	} else {
		m[key] = slices.DeleteFunc(items, func(item string) bool { return item == value })
	}
}

func (s *RuleEvalState) projectTag(id string, tag tagInfo, present bool, source string) {
	if present {
		if s.assigned[id] == "" {
			s.assigned[id] = source
		}
		if s.overrideTagRemovals && source == "rule" {
			s.removed = slices.DeleteFunc(s.removed, func(v string) bool { return v == id })
		}
	} else {
		delete(s.assigned, id)
	}
	setMember(s.values, "tag_ids", id, present)
	if tag.name != "" {
		setMember(s.values, "tags", tag.name, present)
	}
}

func (s *RuleEvalState) projectModifier(field string, value bool) {
	previous := s.values[field]
	s.values[field] = value
	switch field {
	case "is_commute":
		s.values["commute_detected"] = value
	case "is_virtual":
		if value {
			if s.values["exclude_from_heatmap"] != true {
				// The heatmap value comes from the rule now, as in a real run.
				s.manual = slices.DeleteFunc(slices.Clone(s.manual), func(v string) bool { return v == "exclude_from_heatmap" })
			}
			s.values["exclude_from_heatmap"] = true
			if previous != true {
				s.sunBeforeVirtual = s.values["sun_elevation"]
			}
			s.values["sun_elevation"] = nil
		} else if previous == true {
			s.values["sun_elevation"] = s.sunBeforeVirtual
			if s.sunBeforeVirtual == nil {
				// An activity already virtual at load time has no saved elevation.
				s.values["sun_elevation"] = rules.SunElevation(s.values)
			}
			s.sunBeforeVirtual = nil
		}
	}
}

func (s *RuleEvalState) syncModifierTag(sync tags.SystemTagSync) {
	want := s.values[sync.ModifierKey] == true && (sync.OnlySportType == "" || s.values["sport_type"] == sync.OnlySportType)
	for id, t := range s.lookup.tags {
		if t.system && t.systemCode == sync.ModifierKey {
			s.projectTag(id, t, want, "system")
			return
		}
	}
}

func (s *RuleEvalState) projectSportTuple(tuple rules.SportTupleChange) {
	normalized, _, err := sport.NormalizeSelectableSportTuple(tuple.SportType, tuple.SubType)
	if err != nil {
		return
	}
	previous := s.values["sport_type"]
	s.values["sport_type"], s.values["sub_type"] = normalized.SportType, nil
	if normalized.SubType != "" {
		s.values["sub_type"] = normalized.SubType
	}
	for _, sync := range tags.SystemTagSyncs {
		if sync.OnlySportType != "" && (previous == sync.OnlySportType) != (normalized.SportType == sync.OnlySportType) {
			s.syncModifierTag(sync)
		}
	}
}

func ApplyOutcomeToRuleState(s *RuleEvalState, outcome CommittedChangeOutcome) {
	field, value := outcome.Field, outcome.Value
	switch field {
	case "counting":
		c, _ := value.(rules.CountingChange)
		for _, change := range c.Fields() {
			if s.fieldReason(change.Field, change.Value) == "" {
				s.values[change.Field] = change.Value
			}
		}
	case "sport_tuple":
		tuple, ok := value.(rules.SportTupleChange)
		if !ok {
			return
		}
		s.projectSportTuple(tuple)
	case "add_tag", "remove_tag", "remove_tag_retract":
		id := strings.ToLower(strings.TrimSpace(value.(string)))
		tag := s.lookup.tags[id]
		present := field == "add_tag"
		s.projectTag(id, tag, present, "rule")
		if _, ok := tags.SystemTagSyncByModifierKey(tag.systemCode); ok && tag.system {
			s.projectModifier(tag.systemCode, present)
		}
	case "gear_id":
		id := strings.ToLower(value.(string))
		s.values["gear_id"] = id
		s.values["gear_name"] = s.lookup.gearNames[id]
	case "set_name_template":
		s.values["title"] = value
	case "notify", "run_task", "webhook":
	default:
		if sync, ok := tags.SystemTagSyncByModifierKey(field); ok {
			s.projectModifier(field, value == true)
			s.syncModifierTag(sync)
		} else {
			s.values[field] = value
		}
	}
}

type tagInfo struct {
	name       string
	system     bool
	systemCode string
}
type RuleEvalState struct {
	templateOptions                         rules.TemplateOptions
	lookup                                  StateLookup
	assigned                                map[string]string
	removed                                 []string
	manual                                  []string // columns set by hand
	overrideTagRemovals, overrideManual     bool
	values                                  map[string]any
	gearBlocks                              map[string]database.GearBlock // by gear that rules assign
	gearKept                                []string                      // gear the user assigned in another role
	gearProtected, titleManual, sportManual bool
	sunBeforeVirtual                        any
}
