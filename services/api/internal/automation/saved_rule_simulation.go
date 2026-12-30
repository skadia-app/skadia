package automation

import (
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

// savedRuleSimulation holds the common snapshot and rules for the current
// matcher, and the optional historical projection used for comparison.
type savedRuleSimulation struct {
	active            []model.AutomationRule
	blocked           map[string]string
	compare           bool
	ids               []string
	total             int
	inputs            map[string]map[string]any
	guardsByActivity  map[string]*RuleEvalState
	userTags          map[string]tagInfo
	newOnly           []string
	oldEfforts        map[string][]map[string]any
	removed           map[string][]string
	tagNamesByLowerID map[string]string
}

type activitySimulation struct {
	hits                  []map[string]any
	reported              bool
	suppressedTagRemovals int
}

// simulateActivity evaluates rules in order, applying each rule's simulated
// outcomes before evaluating the next one. Comparison uses a separate state
// and records changes in that same order, even outside the visible page.
func (s *savedRuleSimulation) simulateActivity(id string, templateOptions rules.TemplateOptions, diff *comparison, visible bool, offset, limit int) activitySimulation {
	input := s.inputs[id]
	guards := s.guardsByActivity[id]
	guards.templateOptions = templateOptions
	guards.removed = s.removed[id]
	var oldGuards *RuleEvalState
	oldInput := input
	if s.compare {
		oldGuards = guards.fork(input)
		oldInput = legacyProjection(input, s.newOnly)
		if s.oldEfforts != nil {
			oldInput["segment_efforts"] = s.oldEfforts[id]
		}
	}
	newGuards := guards.fork(input)
	var activity activitySimulation
	stopped, oldStopped := false, false
	for _, r := range s.active {
		d := rules.Decide(r, newGuards.values, false)
		if reason := s.blocked[r.ID]; reason != "" {
			d = rules.Decision{Status: "skipped", Reason: reason, BranchIndex: -1}
		}
		if stopped {
			d = rules.Decision{Status: "no_match", BranchIndex: -1, Reason: "stop_on_match"}
		}
		var newState previewState
		if s.compare || d.Status == "matched" || (d.Status == "no_match" && r.IsSystem) {
			var renderedInput map[string]any
			if slices.ContainsFunc(d.Actions, func(a rules.Action) bool {
				switch a.Action {
				case "set_name", "prepend_title", "append_title", "set_description":
					return true
				}
				return false
			}) {
				renderedInput = rules.BuildTemplateContext(r.TriggerEvent, newGuards.values)
			}
			newState = newGuards.state(r, d, renderedInput)
		}

		if s.compare {
			before := rules.LegacyDecisionWithTagNames(r, oldInput, s.tagNamesByLowerID)
			if oldStopped {
				before = rules.Decision{Status: "no_match", BranchIndex: -1, Reason: "stop_on_match"}
			}
			if before.Status == "matched" && r.StopOnMatch {
				oldStopped = true
			}
			diff.record(id, r.ID, oldGuards.state(r, before, oldInput), newState, uncertainEfforts(r, oldInput), offset, limit)
		}
		for _, effect := range newState.Effects {
			if !newState.includesInSummary(effect) {
				continue
			}
			activity.reported = true
			if effect.Reason == "removed_by_user" {
				activity.suppressedTagRemovals++
			}
			if visible {
				activity.hits = append(activity.hits, effect.hit(r.Name, s.userTags))
			}
		}
		if d.Status == "matched" && r.StopOnMatch {
			stopped = true
		}
	}
	return activity
}

// summarize counts all evaluated activities but only materializes hits for
// the requested page. The comparison has its own pagination, independent of
// the activities reported by the current matcher.
func (s *savedRuleSimulation) summarize(templateOptions rules.TemplateOptions, offset, limit int) map[string]any {
	matches := []map[string]any{}
	diff := comparison{Items: []changeItem{}}
	count := 0
	suppressedTagRemovalsTotal := 0
	suppressedTagRemovalActivitiesTotal := 0
	for _, id := range s.ids {
		visible := count >= offset && len(matches) < limit
		activity := s.simulateActivity(id, templateOptions, &diff, visible, offset, limit)
		suppressedTagRemovalsTotal += activity.suppressedTagRemovals
		if activity.suppressedTagRemovals > 0 {
			suppressedTagRemovalActivitiesTotal++
		}
		if !activity.reported {
			continue
		}
		count++
		if !visible {
			continue
		}
		input := s.inputs[id]
		title, _ := input["title"].(string)
		sport, _ := input["sport_type"].(string)
		if title == "" {
			title = sport
			if city, ok := input["start_city"].(string); ok && city != "" {
				title += " – " + city
			}
		}
		started, _ := input["started_at"].(time.Time)
		matches = append(matches, map[string]any{"activity_id": id, "activity_title": title, "rules": activity.hits, "started_at": started.Format("2006-01-02"), "sport_type": sport, "distance_m": rules.ToFloat(input["distance_m"])})
	}
	result := map[string]any{
		"matches":                       matches,
		"total_matches":                 count,
		"truncated":                     count-offset > limit,
		"scanned_activities":            len(s.ids),
		"total_activities":              s.total,
		"scan_capped":                   len(s.ids) < s.total,
		"suppressed_tag_removals_total": suppressedTagRemovalsTotal,
		"suppressed_tag_removal_activities_total": suppressedTagRemovalActivitiesTotal,
	}
	if s.compare {
		result["comparison"] = diff
	}
	return result
}
