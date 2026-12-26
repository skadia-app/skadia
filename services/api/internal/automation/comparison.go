package automation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
	"github.com/skadia-app/skadia/services/api/internal/tags"
)

var ErrGearCompare = errors.New("gear preview does not support activity comparison")

const PreviewLimit = 500

type previewEffect struct {
	Type       string `json:"type"`
	Action     string `json:"action"`
	Target     string `json:"target"`
	Executable bool   `json:"executable"`
	Reason     string `json:"reason,omitempty"`
	Counts     *bool  `json:"counts,omitempty"`
	area       string
	// Compare normalized operands internally. Never serialize action arguments.
	value any
}

func newPreviewEffect(kind, action, target, reason string, value any) previewEffect {
	e := previewEffect{Type: kind, Action: action, Target: target, Executable: reason == "", Reason: reason, value: value}
	// Both legacy and current actions resolve to per-area exclusion flags.
	if area, ok := strings.CutPrefix(target, "exclude_from_"); ok && model.CountingColumn(area) != "" {
		e.area = area
		if excluded, ok := value.(bool); ok {
			e.Counts = new(!excluded)
		}
	}
	return e
}

func (e previewEffect) hit(ruleName string, userTags map[string]tagInfo) map[string]any {
	label := e.Action
	if e.Target == "tag" {
		id, _ := e.value.(string)
		if name := userTags[id].name; name != "" {
			label += ": " + name
		}
	}
	hit := map[string]any{"rule_name": ruleName, "action": label, "suppressed": !e.Executable}
	if e.area != "" {
		hit["area"] = e.area
		if e.Counts != nil {
			hit["counts"] = *e.Counts
		}
		if e.Type == "retraction" {
			hit["retracted_field"] = e.Target
		}
	} else if e.Type == "retraction" && e.Action == "set_field" {
		if _, ok := systemRuleRetractionDefault(e.Target); ok {
			hit["retracted_field"] = e.Target
		}
	}
	if e.Reason != "" {
		hit["reason"] = e.Reason
	}
	return hit
}

type previewState struct {
	Status  string          `json:"status"`
	Branch  *int            `json:"branch_index"`
	Effects []previewEffect `json:"effects"`
	Reasons []string        `json:"reasons"`
}

// Preserve match diagnostics, and report a non-match only when applying
// the rule would actually undo a previous system effect.
func (s previewState) includesInSummary(effect previewEffect) bool {
	return s.Status == "matched" || (s.Status == "no_match" && effect.Type == "retraction" && effect.Executable)
}

type changeItem struct {
	ActivityID string       `json:"activity_id"`
	RuleID     string       `json:"rule_id"`
	Kind       string       `json:"kind"`
	Before     previewState `json:"before"`
	After      previewState `json:"after"`
	Uncertain  bool         `json:"before_uncertain,omitempty"`
}
type comparison struct {
	Added     int          `json:"added_count"`
	Removed   int          `json:"removed_count"`
	Changed   int          `json:"changed_count"`
	Skipped   int          `json:"skipped_count"`
	Items     []changeItem `json:"items"`
	Truncated bool         `json:"truncated"`
}

func loadComparisonDetails(ctx context.Context, tx pgx.Tx, userID string, ids []string, active []model.AutomationRule, proposals map[database.GearProposal]bool, states map[string]*RuleEvalState) error {
	var targets []string
	for _, r := range active {
		// A rule with a malformed reference is skipped as invalid.
		if _, gearIDs, _, err := rules.ExtractReferencedActionIDs(r.Actions, r.Branches); err == nil {
			targets = append(targets, gearIDs...)
		}
	}
	gearBlocks, err := database.RuleGearBlocks(ctx, tx, userID, ids, targets, proposals)
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT a.id::text,COALESCE(a.title_is_manual,false),
 EXISTS(SELECT FROM activity_gear_assignments WHERE user_id=a.user_id AND activity_id=a.id AND role_key='primary' AND source = ANY($3::text[])),
 ARRAY(SELECT gear_id::text FROM activity_gear_assignments WHERE user_id=a.user_id AND activity_id=a.id AND role_key<>'primary' AND source = ANY($3::text[]))
 FROM activities a WHERE a.user_id=$1 AND a.id=ANY($2::uuid[])`, userID, ids, database.ProtectedPrimaryGearSources())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var titleManual, gearProtected bool
		var gearKept []string
		if err := rows.Scan(&id, &titleManual, &gearProtected, &gearKept); err != nil {
			return err
		}
		g := states[id]
		g.titleManual, g.gearProtected, g.gearKept, g.gearBlocks = titleManual, gearProtected, gearKept, gearBlocks[id]
	}
	return rows.Err()
}

// Keep legacy and current simulations isolated, including all mutable slices.
func (g RuleEvalState) fork(input map[string]any) *RuleEvalState {
	g.values = cloneRuleInput(input)
	g.removed = slices.Clone(g.removed)
	g.assigned = maps.Clone(g.assigned)
	if g.assigned == nil {
		g.assigned = map[string]string{}
	}
	return &g
}

// fieldReason mirrors live field updates, including retractions. A virtual
// activity must stay excluded even if the exclusion was set by an earlier action.
func (g RuleEvalState) fieldReason(field string, value any) string {
	switch {
	case field == "exclude_from_heatmap" && value == false && g.values["is_virtual"] == true:
		return "protected_modifier"
	case field == "is_virtual" && value == true && g.values["exclude_from_heatmap"] != true:
		// Setting virtual also repairs a missing exclusion.
		return ""
	case reflect.DeepEqual(g.values[field], value):
		return "unchanged"
	default:
		return ""
	}
}

func (g *RuleEvalState) state(r model.AutomationRule, d rules.Decision, input map[string]any) previewState {
	s := previewState{Status: d.Status, Branch: branchIndex(d), Effects: []previewEffect{}, Reasons: []string{}}
	if d.Reason != "" {
		s.Reasons = append(s.Reasons, d.Reason)
	}
	add := func(kind, name, target, reason string, value any) {
		s.Effects = append(s.Effects, newPreviewEffect(kind, name, target, reason, value))
		if reason != "" {
			return
		}
		field := target
		switch target {
		case "tag":
			field = name
		case "gear":
			field = "gear_id"
		}
		ApplyOutcomeToRuleState(g, CommittedChangeOutcome{field, value})
	}
	if d.Status == "no_match" && d.Reason == "" && r.IsSystem && r.SystemType != nil && !r.HasBranches() {
		spec, ok := SystemRuleSpecByType(*r.SystemType)
		if !ok {
			return s
		}
		id := ""
		for k, t := range g.lookup.tags {
			if t.system && t.systemCode == spec.TagCode {
				id = k
				break
			}
		}
		reason := ""
		switch g.assigned[id] {
		case "rule", "system", "enrichment":
		case "":
			reason = "unchanged"
		default:
			reason = "manual_assignment"
		}
		if id == "" {
			s.Reasons = append(s.Reasons, "missing_target")
			return s
		}
		if reason == "" {
			sportType, _ := g.values["sport_type"].(string)
			isVirtual, _ := g.values["is_virtual"].(bool)
			if allowed, modReason := tags.ModifierTagActionAllowed("remove_tag_retract", g.lookup.tags[id].system, g.lookup.tags[id].systemCode, tags.ModifierActivityState{
				SportType: sportType,
				IsVirtual: isVirtual,
			}); !allowed {
				reason = modReason
			}
		}
		add("retraction", "remove_tag", "tag", reason, id)
		for _, a := range spec.Actions {
			write, ok := systemRuleRetraction(a)
			if !ok {
				continue
			}
			for _, change := range write.Fields() {
				why := g.fieldReason(change.Field, change.Value)
				if g.assigned[id] == "manual" {
					why = "manual_assignment"
				}
				add("retraction", a["action"].(string), change.Field, why, change.Value)
			}
		}
	}
	for i, a := range d.Actions {
		changes := rules.Apply([]rules.Action{a})
		if len(changes) == 0 {
			add("action", a.Action, "activity", "invalid_params", nil)
			continue
		}
		for _, change := range changes {
			target, reason, value := g.previewChange(change, d.Suppressed[i], input)
			add("action", a.Action, target, reason, value)
		}
	}
	return s
}

func (g *RuleEvalState) previewChange(change rules.ActivityChange, reason string, input map[string]any) (string, string, any) {
	target := change.Field
	if reason != "" {
		reason = "external_suppressed"
	}
	value := change.Value
	switch change.Field {
	case "add_tag", "remove_tag":
		target = "tag"
		id, _ := value.(string)
		id = strings.ToLower(strings.TrimSpace(id))
		value = id
		tag, ok := g.lookup.tags[id]
		sportType, _ := g.values["sport_type"].(string)
		isVirtual, _ := g.values["is_virtual"].(bool)
		allowed, modReason := tags.ModifierTagActionAllowed(change.Field, tag.system, tag.systemCode, tags.ModifierActivityState{
			SportType: sportType,
			IsVirtual: isVirtual,
		})
		switch {
		case !ok:
			reason = "missing_target"
		case !allowed:
			reason = modReason
		case (change.Field == "add_tag") == (g.assigned[id] != ""):
			reason = "unchanged"
		case change.Field == "add_tag" && !g.overrideTagRemovals && slices.Contains(g.removed, id):
			reason = "removed_by_user"
		}
	case "gear_id":
		target = "gear"
		id, _ := value.(string)
		if block, exists := g.gearBlocks[strings.ToLower(id)]; !exists {
			reason = string(database.GearMissing)
		} else if block != "" {
			reason = string(block)
		} else if g.gearProtected {
			reason = "manual_assignment"
		} else if g.values["gear_id"] == value {
			reason = "unchanged"
		} else if slices.Contains(g.gearKept, strings.ToLower(id)) {
			reason = "gear_assigned"
		}
	case "set_name_template", "prepend_title", "append_title", "set_description":
		field, edit := renderTextChange(change, input, g.templateOptions)
		target = field
		current, _ := g.values[target].(string)
		value, reason = edit.Resolve(change.Field, current, g.titleManual)
	case "sport_tuple":
		sportType, _ := g.values["sport_type"].(string)
		if database.RuleSportTypeProtected(g.sportManual, sportType, g.values["is_multisport_child"] == true) {
			reason = "manual_assignment"
		} else if tuple, ok := value.(rules.SportTupleChange); ok {
			sub, _ := g.values["sub_type"].(string)
			if g.values["sport_type"] == tuple.SportType && sub == tuple.SubType {
				reason = "unchanged"
			}
		}
	default:
		if reason == "" {
			reason = g.fieldReason(change.Field, value)
		}
	}
	return target, reason, value
}

func uncertainEfforts(r model.AutomationRule, input map[string]any) bool {
	efforts, _ := input["segment_efforts"].([]map[string]any)
	if len(efforts) < 2 {
		return false
	}
	for _, cond := range rules.ActiveConditions(r) {
		if cond.Field != "segment_effort_rank" && cond.Field != "segment_effort_time_s" {
			continue
		}
		value, _ := cond.Value.(map[string]any)
		n := 0
		for _, effort := range efforts {
			if effort["segment_id"] == value["segment_id"] {
				n++
			}
		}
		if n > 1 {
			return true
		}
	}
	return false
}

func (c *comparison) record(id, ruleID string, before, after previewState, uncertain bool, offset, limit int) {
	kind := ""
	switch {
	case after.Status == "skipped" || after.Status == "invalid" || before.Status == "invalid":
		kind = "skipped"
		c.Skipped++
	case reflect.DeepEqual(before, after):
		if !uncertain {
			return
		}
		kind = "skipped"
		c.Skipped++
	case before.Status == "no_match" && len(before.Effects) == 0 && after.Status == "matched":
		kind = "added"
		c.Added++
	case before.Status == "matched" && after.Status == "no_match" && len(after.Effects) == 0:
		kind = "removed"
		c.Removed++
	default:
		kind = "changed"
		c.Changed++
	}
	if c.Skipped+c.Changed+c.Added+c.Removed <= offset {
		return
	}
	if len(c.Items) >= limit {
		c.Truncated = true
		return
	}
	c.Items = append(c.Items, changeItem{id, ruleID, kind, before, after, uncertain})
}

// The previous batch prepared only group and branch checks. All rules in
// that batch could use the resulting keys, including flat rules. Query each
// geometry once and omit the new-only keys from the historical projection.
func comparisonGeofences(active []model.AutomationRule) ([]rules.GeofenceTrackSpec, []string) {
	legacy := map[string]rules.GeofenceTrackSpec{}
	add := func(groups []rules.ConditionGroup) {
		for _, group := range groups {
			for _, c := range group.Conditions {
				if c.Field == "geofence" {
					if spec, ok := rules.ParseGeofenceTrackSpec(c.Value); ok {
						legacy[spec.Key] = spec
					}
				}
			}
		}
	}
	for _, r := range active {
		if !r.IsActive {
			continue
		}
		var groups []rules.ConditionGroup
		if json.Unmarshal(r.ConditionGroups, &groups) == nil {
			add(groups)
		}
		for _, b := range rules.ParseBranches(r.Branches) {
			add(b.ConditionGroups)
		}
	}
	all := collectTrackGeofences(active)
	var newOnly []string
	for _, spec := range all {
		if _, ok := legacy[spec.Key]; !ok {
			newOnly = append(newOnly, spec.Key)
		}
		delete(legacy, spec.Key)
	}
	for _, key := range slices.Sorted(maps.Keys(legacy)) {
		all = append(all, legacy[key])
	}
	return all, newOnly
}

func legacyProjection(input map[string]any, newOnly []string) map[string]any {
	old := cloneRuleInput(input)
	for _, key := range newOnly {
		delete(old, key)
	}
	if input["is_virtual"] == true {
		old["sun_elevation"] = rules.SunElevation(input)
	}
	return old
}

// SimulateSavedRules compares both matchers against the same bounded, owned
// selection. Statements run on the same connection, except for the few the
// restricted role may not run. Those take one from the application pool, never a
// second one from the pool of the preview.
func SimulateSavedRules(ctx context.Context, db *database.DB, userID, ruleID string, compare bool, offset, limit int) (map[string]any, error) {
	return SimulateSavedRulesWithOptions(ctx, db, userID, ruleID, compare, offset, limit, ApplyOptions{})
}

// SimulateSavedRulesWithOptions simulates saved rules for manual preview with
// explicit ApplyOptions (e.g. OverrideTagRemovals for manual re-run previews).
func SimulateSavedRulesWithOptions(ctx context.Context, db *database.DB, userID, ruleID string, compare bool, offset, limit int, opts ApplyOptions) (map[string]any, error) {
	result := map[string]any{}
	templateOptions, err := templatePreferences(ctx, db, userID)
	if err != nil {
		return nil, err
	}
	proposals, err := db.OpenGearProposals(ctx, userID)
	if err != nil {
		return nil, err
	}
	err = db.RulePreviewTx(ctx, userID, func(tx pgx.Tx) error {
		candidates, err := db.PreviewRulesTx(ctx, tx, userID, ruleID)
		if err != nil {
			return err
		}
		if ruleID != "" && candidates[0].TriggerEvent == "on_gear_usage_update" {
			if compare {
				return ErrGearCompare
			}
			return simulateGear(ctx, tx, candidates[0], offset, limit, result)
		}
		blocked := map[string]string{}
		var active []model.AutomationRule
		for _, r := range candidates {
			if ruleID != "" {
				r.IsActive = true
			}
			if !CanApplyManually(r) {
				continue
			}
			active = append(active, r)
			if err := database.ValidatePreviewRuleTargets(ctx, tx, db.PreviewSegments(), userID, r); err != nil {
				if errors.Is(err, database.ErrRuleReference) {
					blocked[r.ID] = "invalid_reference"
					if e, ok := errors.AsType[*rules.ValidationError](err); ok {
						blocked[r.ID] = e.Code
					}
				} else if _, ok := errors.AsType[*rules.ValidationError](err); !ok {
					return err
				}
			}
		}
		lookup, err := loadStateLookup(ctx, tx, userID)
		if err != nil {
			return err
		}
		userTags := lookup.tags
		ids, total, err := database.ListActivityIDsForUserFiltered(ctx, tx, userID, opts.Filter, PreviewLimit)
		if err != nil {
			return err
		}
		guardsByActivity := make(map[string]*RuleEvalState, len(ids))
		for _, id := range ids {
			guardsByActivity[id] = &RuleEvalState{lookup: lookup, overrideTagRemovals: opts.OverrideTagRemovals}
		}
		if len(ids) > 0 {
			if err := loadComparisonDetails(ctx, tx, userID, ids, active, proposals, guardsByActivity); err != nil {
				return err
			}
			assignRows, err := tx.Query(ctx, `
				SELECT at.activity_id::text, lower(at.tag_id::text), at.assigned_by
				FROM activity_tags at
				JOIN activities a ON a.id = at.activity_id
				WHERE a.user_id = $1 AND a.id = ANY($2::uuid[])`,
				userID, ids)
			if err != nil {
				return err
			}
			for assignRows.Next() {
				var actID, tagID, assignedBy string
				if err := assignRows.Scan(&actID, &tagID, &assignedBy); err != nil {
					assignRows.Close()
					return err
				}
				guards := guardsByActivity[actID]
				if guards.assigned == nil {
					guards.assigned = map[string]string{}
				}
				guards.assigned[tagID] = assignedBy
			}
			if err := assignRows.Err(); err != nil {
				return err
			}
		}
		inputs := make(map[string]map[string]any, len(ids))
		var newOnly []string
		var specs []rules.GeofenceTrackSpec
		if compare {
			specs, newOnly = comparisonGeofences(active)
		} else {
			specs = collectTrackGeofences(active)
		}
		for chunk := range slices.Chunk(ids, ruleBatchSize) {
			batch, err := db.GetActivitiesAsMapBatchTx(ctx, tx, userID, chunk)
			if err != nil {
				return err
			}
			if len(batch) != len(chunk) {
				return database.ErrNotFound
			}
			if err := injectTrackSpecs(ctx, tx, chunk, batch, specs); err != nil {
				return err
			}
			for id, input := range batch {
				guardsByActivity[id].sportManual, _ = input["sport_type_is_manual"].(bool)
			}
			maps.Copy(inputs, batch)
		}
		var oldEfforts map[string][]map[string]any
		var removed map[string][]string
		if !opts.OverrideTagRemovals {
			removed, err = db.PreviewTagRemovals(ctx, tx, userID, ids)
			if err != nil {
				return err
			}
		}
		var tagNamesByLowerID map[string]string
		if compare {
			if slices.ContainsFunc(active, func(r model.AutomationRule) bool {
				return slices.ContainsFunc(rules.ActiveConditions(r), func(c rules.Condition) bool {
					return c.Field == "has_segment_effort" || c.Field == "segment_effort_rank" || c.Field == "segment_effort_time_s"
				})
			}) {
				oldEfforts, err = database.LegacyRuleEfforts(ctx, tx, userID, ids)
				if err != nil {
					return err
				}
			}
			tagNamesByLowerID = buildTagNamesByLowerID(userTags)
		}
		matches := []map[string]any{}
		diff := comparison{Items: []changeItem{}}
		count := 0
		suppressedTagRemovalsTotal := 0
		suppressedTagRemovalActivitiesTotal := 0
		for _, id := range ids {
			input := inputs[id]
			guards := guardsByActivity[id]
			guards.templateOptions = templateOptions
			guards.removed = removed[id]
			var oldGuards *RuleEvalState
			oldInput := input
			if compare {
				oldGuards = guards.fork(input)
				oldInput = legacyProjection(input, newOnly)
				if oldEfforts != nil {
					oldInput["segment_efforts"] = oldEfforts[id]
				}
			}
			newGuards := guards.fork(input)
			var hits []map[string]any
			visible := count >= offset && len(matches) < limit
			reported := false
			stopped, oldStopped := false, false
			actHadSuppressedRemoval := false
			for _, r := range active {
				d := rules.Decide(r, newGuards.values, false)
				if reason := blocked[r.ID]; reason != "" {
					d = rules.Decision{Status: "skipped", Reason: reason, BranchIndex: -1}
				}
				if stopped {
					d = rules.Decision{Status: "no_match", BranchIndex: -1, Reason: "stop_on_match"}
				}
				var newState previewState
				if compare || d.Status == "matched" || (d.Status == "no_match" && r.IsSystem) {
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

				if compare {
					before := rules.LegacyDecisionWithTagNames(r, oldInput, tagNamesByLowerID)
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
					reported = true
					if effect.Reason == "removed_by_user" {
						suppressedTagRemovalsTotal++
						actHadSuppressedRemoval = true
					}
					if visible {
						hits = append(hits, effect.hit(r.Name, userTags))
					}
				}
				if d.Status == "matched" && r.StopOnMatch {
					stopped = true
				}
			}
			if actHadSuppressedRemoval {
				suppressedTagRemovalActivitiesTotal++
			}
			if !reported {
				continue
			}
			count++
			if !visible {
				continue
			}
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
		result["matches"], result["total_matches"], result["truncated"] = matches, count, count-offset > limit
		result["scanned_activities"], result["total_activities"], result["scan_capped"] = len(ids), total, len(ids) < total
		result["suppressed_tag_removals_total"] = suppressedTagRemovalsTotal
		result["suppressed_tag_removal_activities_total"] = suppressedTagRemovalActivitiesTotal
		if compare {
			result["comparison"] = diff
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func buildTagNamesByLowerID(tags map[string]tagInfo) map[string]string {
	if len(tags) == 0 {
		return nil
	}
	namesByLowerID := make(map[string]string, len(tags))
	for id, info := range tags {
		if info.name != "" {
			namesByLowerID[strings.ToLower(id)] = info.name
		}
	}
	return namesByLowerID
}

func simulateGear(ctx context.Context, tx pgx.Tx, r model.AutomationRule, offset, limit int, result map[string]any) error {
	items, total, err := database.RuleGearMaps(ctx, tx, r.UserID)
	if err != nil {
		return err
	}
	matches := []map[string]any{}
	count := 0
	if err := database.ValidateRuleTargets(ctx, tx, r.UserID, r); err == nil {
		for _, item := range items {
			d := rules.Decide(r, item, false)
			if d.Status != "matched" {
				continue
			}
			count++
			if count > offset && len(matches) < limit {
				matches = append(matches, map[string]any{"gear_id": item["gear_id"], "branch_index": branchIndex(d), "delivery_enabled": r.DeliveryEnabled})
			}
		}
		result["definition_digest"] = database.GearDefinitionDigest(r)
		result["definition"] = publicGearDefinition(r)
	} else if _, ok := errors.AsType[*rules.ValidationError](err); !ok && !errors.Is(err, database.ErrRuleReference) {
		return err
	}
	result["target"], result["matches"], result["gear_matches"] = "gear", []any{}, matches
	result["scanned_activities"], result["total_activities"] = 0, 0
	result["scanned_gear"], result["total_gear"], result["scan_capped"] = len(items), total, len(items) < total
	result["suppressed_tag_removals_total"] = 0
	result["suppressed_tag_removal_activities_total"] = 0
	result["total_matches"], result["truncated"] = count, count-offset > limit
	return nil
}

// Only the origin belongs in confirmations. Never echo webhook credentials,
// query strings, paths, arbitrary extra parameters or persisted warnings.
func publicGearDefinition(r model.AutomationRule) map[string]any {
	var out map[string]any
	raw, _ := json.Marshal(r)
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	delete(out, "last_warning_message")
	redact := func(list any) {
		actions, _ := list.([]any)
		for _, raw := range actions {
			a, _ := raw.(map[string]any)
			p, _ := a["params"].(map[string]any)
			if a["action"] == "notify" {
				a["params"] = map[string]any{"template": p["template"]}
				continue
			}
			a["params"] = map[string]any{}
			if u, err := url.Parse(fmt.Sprint(p["url"])); err == nil && u.Host != "" {
				a["params"] = map[string]string{"url": u.Scheme + "://" + u.Host}
			}
		}
	}
	redact(out["actions"])
	branches, _ := out["branches"].([]any)
	for _, raw := range branches {
		br, _ := raw.(map[string]any)
		redact(br["actions"])
	}
	return out
}
