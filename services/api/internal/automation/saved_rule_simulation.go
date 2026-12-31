package automation

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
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

// SimulationSources holds what a simulation needs but cannot read within the
// preview transaction, because the restricted role has no access to it.
type SimulationSources struct {
	templates rules.TemplateOptions
	proposals map[database.GearProposal]bool
}

// LoadSimulationSources runs before the preview transaction begins. Without
// includeGear it leaves out the open gear proposals.
func LoadSimulationSources(ctx context.Context, db *database.DB, userID string, includeGear bool) (SimulationSources, error) {
	var s SimulationSources
	var err error
	if s.templates, err = templatePreferences(ctx, db, userID); err != nil || !includeGear {
		return s, err
	}
	s.proposals, err = db.OpenGearProposals(ctx, userID)
	return s, err
}

// TagRemovals reads the tags the user removed by hand from the activities as of
// the snapshot of tx, like database.DB.PreviewTagRemovals.
type TagRemovals func(ctx context.Context, tx pgx.Tx, userID string, ids []string) (map[string][]string, error)

// OwnClimbs corrects the climb fields of rule inputs as of the snapshot of tx,
// like database.DB.PreviewOwnClimbs.
type OwnClimbs func(ctx context.Context, tx pgx.Tx, userID string, inputs map[string]map[string]any) error

// PreviewReads answers within a preview transaction what the restricted role
// cannot read.
type PreviewReads struct {
	TagRemovals TagRemovals
	OwnClimbs   OwnClimbs
}

// DecisionCounts tallies the final decisions of a preview, whether or not they
// have an effect.
type DecisionCounts struct {
	Matched, Otherwise, Missed, Skipped, Invalid int
}

// Add counts a decision. Matches of an else branch count in both Matched and
// Otherwise.
func (c *DecisionCounts) Add(d rules.Decision) {
	switch d.Status {
	case "matched":
		c.Matched++
		if d.BranchType == "else" {
			c.Otherwise++
		}
	case "no_match":
		c.Missed++
	case "skipped":
		c.Skipped++
	default:
		c.Invalid++
	}
}

// ruleHit is the part of a rule's effects on an activity that is reported.
type ruleHit struct {
	rule     string
	decision rules.Decision
	effects  []RuleEffect
}

type activitySimulation struct {
	id                    string
	hits                  []ruleHit // only for the requested page
	reported, executable  bool
	suppressedTagRemovals int
	keptManualValues      int
}

// simulationTally covers all evaluated activities. An activity counts once as
// reported and as executable, however many effects it has.
type simulationTally struct {
	decisions                                             DecisionCounts // one for each rule and activity
	reported, executable                                  int
	suppressedTagRemovals, suppressedTagRemovalActivities int
	keptManualValues, keptManualValueActivities           int
	page                                                  []activitySimulation
}

// simulateActivity evaluates rules in order, applying each rule's simulated
// outcomes before evaluating the next one. Comparison uses a separate state
// and records changes in that same order, even outside the visible page.
func (s *savedRuleSimulation) simulateActivity(id string, templateOptions rules.TemplateOptions, diff *comparison, decisions *DecisionCounts, visible bool, offset, limit int) activitySimulation {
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
	activity := activitySimulation{id: id}
	stopped, oldStopped := false, false
	for _, r := range s.active {
		d := rules.Decide(r, newGuards.values, false)
		if reason := s.blocked[r.ID]; reason != "" {
			d = rules.Decision{Status: "skipped", Reason: reason, BranchIndex: -1}
		}
		if stopped {
			d = rules.Decision{Status: "no_match", BranchIndex: -1, Reason: "stop_on_match"}
		}
		decisions.Add(d)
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
		hit := ruleHit{rule: r.Name, decision: d}
		for _, effect := range newState.Effects {
			if !newState.includesInSummary(effect) {
				continue
			}
			activity.reported = true
			activity.executable = activity.executable || effect.Executable
			switch effect.Reason {
			case "removed_by_user":
				activity.suppressedTagRemovals++
			case reasonSetByHand, reasonUnknownOrigin:
				activity.keptManualValues++
			}
			if visible {
				hit.effects = append(hit.effects, effect.describe(s.userTags))
			}
		}
		if len(hit.effects) > 0 {
			activity.hits = append(activity.hits, hit)
		}
		if d.Status == "matched" && r.StopOnMatch {
			stopped = true
		}
	}
	return activity
}

// tally counts all evaluated activities but only describes the effects on the
// requested page of reported ones. The comparison has its own pagination,
// independent of the activities reported by the current matcher.
func (s *savedRuleSimulation) tally(templateOptions rules.TemplateOptions, diff *comparison, offset, limit int) simulationTally {
	var t simulationTally
	for _, id := range s.ids {
		visible := t.reported >= offset && len(t.page) < limit
		activity := s.simulateActivity(id, templateOptions, diff, &t.decisions, visible, offset, limit)
		t.suppressedTagRemovals += activity.suppressedTagRemovals
		if activity.suppressedTagRemovals > 0 {
			t.suppressedTagRemovalActivities++
		}
		t.keptManualValues += activity.keptManualValues
		if activity.keptManualValues > 0 {
			t.keptManualValueActivities++
		}
		if activity.executable {
			t.executable++
		}
		if !activity.reported {
			continue
		}
		t.reported++
		if visible {
			t.page = append(t.page, activity)
		}
	}
	return t
}

// summarize renders the simulation for the preview of the app.
func (s *savedRuleSimulation) summarize(templateOptions rules.TemplateOptions, offset, limit int) map[string]any {
	diff := comparison{Items: []changeItem{}}
	t := s.tally(templateOptions, &diff, offset, limit)
	matches := []map[string]any{}
	for _, activity := range t.page {
		hits := []map[string]any{}
		for _, hit := range activity.hits {
			for _, effect := range hit.effects {
				hits = append(hits, effect.hit(hit.rule))
			}
		}
		id := activity.id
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
		matches = append(matches, map[string]any{"activity_id": id, "activity_title": title, "rules": hits, "started_at": started.Format("2006-01-02"), "sport_type": sport, "distance_m": rules.ToFloat(input["distance_m"])})
	}
	result := map[string]any{
		"matches":                       matches,
		"total_matches":                 t.reported,
		"truncated":                     t.reported-offset > limit,
		"scanned_activities":            len(s.ids),
		"total_activities":              s.total,
		"scan_capped":                   len(s.ids) < s.total,
		"suppressed_tag_removals_total": t.suppressedTagRemovals,
		"suppressed_tag_removal_activities_total": t.suppressedTagRemovalActivities,
		"kept_manual_values_total":                t.keptManualValues,
		"kept_manual_value_activities_total":      t.keptManualValueActivities,
	}
	if s.compare {
		result["comparison"] = diff
	}
	return result
}

// RuleEffects tells what applying one stored rule by hand would do to the
// newest activities that pass a filter.
type RuleEffects struct {
	Decisions                                             DecisionCounts
	Selected, Evaluated                                   int // all activities that pass the filter, and those evaluated
	Reported, Executable                                  int // activities with such an effect
	SuppressedTagRemovals, SuppressedTagRemovalActivities int
	KeptManualValues                                      int
	Examples                                              []RuleEffectExample
}

// RuleEffectExample is a reported activity with all its reported effects.
type RuleEffectExample struct {
	ActivityID string
	StartedAt  time.Time // zero if unknown
	Decision   rules.Decision
	Effects    []RuleEffect
}

// Executable counts the effects that are not held back.
func (e RuleEffectExample) Executable() (n int) {
	for _, effect := range e.Effects {
		if !effect.Suppressed {
			n++
		}
	}
	return n
}

// RuleEffectOptions selects the activities, and the examples among them.
type RuleEffectOptions struct {
	Filter        database.ActivityRuleFilter
	Offset, Limit int
	Uncheckable   string // why the conditions cannot be checked: skips every activity
}

// SimulateRuleEffects evaluates one valid stored rule of the user like the
// preview of the app, within the caller's preview transaction. It respects tags
// removed and values set by hand. Gear is read only if the rule depends on it.
func SimulateRuleEffects(ctx context.Context, tx pgx.Tx, userID string, rule model.AutomationRule, sources SimulationSources, reads PreviewReads, opts RuleEffectOptions) (RuleEffects, error) {
	s := savedRuleSimulation{active: []model.AutomationRule{rule}, blocked: map[string]string{rule.ID: opts.Uncheckable}}
	if err := s.loadActivities(ctx, tx, userID, sources, reads, ApplyOptions{Filter: opts.Filter}, rules.NeedsGear(rule)); err != nil {
		return RuleEffects{}, err
	}
	t := s.tally(sources.templates, nil, opts.Offset, opts.Limit)
	out := RuleEffects{
		Decisions: t.decisions, Selected: s.total, Evaluated: len(s.ids), Reported: t.reported, Executable: t.executable,
		SuppressedTagRemovals: t.suppressedTagRemovals, SuppressedTagRemovalActivities: t.suppressedTagRemovalActivities,
		KeptManualValues: t.keptManualValues,
	}
	for _, activity := range t.page {
		started, _ := s.inputs[activity.id]["started_at"].(time.Time)
		hit := activity.hits[0]
		out.Examples = append(out.Examples, RuleEffectExample{ActivityID: activity.id, StartedAt: started, Decision: hit.decision, Effects: hit.effects})
	}
	return out, nil
}
