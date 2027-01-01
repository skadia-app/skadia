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

// RuleEffect is what a preview tells about one effect. It never contains the
// arguments of the action.
type RuleEffect struct {
	Action         string `json:"action"`
	Tag            string `json:"tag,omitempty"`  // name, if the tag still exists
	Area           string `json:"area,omitempty"` // what the activity counts in
	Counts         *bool  `json:"counts,omitempty"`
	Retraction     bool   `json:"retraction,omitempty"`
	RetractedField string `json:"retracted_field,omitempty"`
	Suppressed     bool   `json:"suppressed"`
	Reason         string `json:"reason,omitempty"`
}

func (e previewEffect) describe(userTags map[string]tagInfo) RuleEffect {
	d := RuleEffect{Action: e.Action, Area: e.area, Retraction: e.Type == "retraction", Suppressed: !e.Executable, Reason: e.Reason}
	if e.Target == "tag" {
		id, _ := e.value.(string)
		d.Tag = userTags[id].name
	}
	if e.area != "" {
		d.Counts = e.Counts
	}
	if d.Retraction {
		_, known := systemRuleRetractionDefault(e.Target)
		if e.area != "" || e.Action == "set_field" && known {
			d.RetractedField = e.Target
		}
	}
	return d
}

func (e RuleEffect) hit(ruleName string) map[string]any {
	label := e.Action
	if e.Tag != "" {
		label += ": " + e.Tag
	}
	hit := map[string]any{"rule_name": ruleName, "action": label, "suppressed": e.Suppressed}
	if e.Area != "" {
		hit["area"] = e.Area
	}
	if e.Counts != nil {
		hit["counts"] = *e.Counts
	}
	if e.RetractedField != "" {
		hit["retracted_field"] = e.RetractedField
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

// loadComparisonDetails reads what protects the activities from a rule. Without
// includeGear it leaves out everything about gear.
func loadComparisonDetails(ctx context.Context, tx pgx.Tx, userID string, ids []string, active []model.AutomationRule, proposals map[database.GearProposal]bool, states map[string]*RuleEvalState, includeGear bool) error {
	var gearBlocks map[string]map[string]database.GearBlock
	if includeGear {
		var targets []string
		for _, r := range active {
			// A rule with a malformed reference is skipped as invalid.
			if _, gearIDs, _, err := rules.ExtractReferencedActionIDs(r.Actions, r.Branches); err == nil {
				targets = append(targets, gearIDs...)
			}
		}
		var err error
		if gearBlocks, err = database.RuleGearBlocks(ctx, tx, userID, ids, targets, proposals); err != nil {
			return err
		}
	}
	gear, args := `false,'{}'::text[]`, []any{userID, ids}
	if includeGear {
		gear = `EXISTS(SELECT FROM activity_gear_assignments WHERE user_id=a.user_id AND activity_id=a.id AND role_key='primary' AND source = ANY($3::text[])),
 ARRAY(SELECT gear_id::text FROM activity_gear_assignments WHERE user_id=a.user_id AND activity_id=a.id AND role_key<>'primary' AND source = ANY($3::text[]))`
		args = append(args, database.ProtectedPrimaryGearSources())
	}
	rows, err := tx.Query(ctx, `SELECT a.id::text,COALESCE(a.title_is_manual,false),a.manual_fields,`+gear+`
 FROM activities a WHERE a.user_id=$1 AND a.id=ANY($2::uuid[])`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var titleManual, gearProtected bool
		var manual, gearKept []string
		if err := rows.Scan(&id, &titleManual, &manual, &gearProtected, &gearKept); err != nil {
			return err
		}
		g := states[id]
		g.titleManual, g.manual, g.gearProtected, g.gearKept, g.gearBlocks = titleManual, manual, gearProtected, gearKept, gearBlocks[id]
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

// Reasons for an action that the option to replace values set by hand allows.
const (
	reasonSetByHand     = "set_by_hand"
	reasonUnknownOrigin = "unknown_origin" // it might have been set by hand
)

// manualReason tells why the run keeps the value of field.
func (g RuleEvalState) manualReason(field string, value any) string {
	if g.overrideManual {
		return ""
	}
	visibility, _ := g.values["visibility"].(string)
	write, ok := database.KeepManualValues(rules.ActivityChange{Field: field, Value: value}, g.manual, visibility)
	switch {
	case !ok:
		return reasonSetByHand
	case field == "visibility" && write.Value != value:
		return reasonUnknownOrigin
	}
	return ""
}

// valueReason is the reason why a rule does not change field to value, if any.
func (g RuleEvalState) valueReason(field string, value any) string {
	if reason := g.fieldReason(field, value); reason != "" {
		return reason
	}
	return g.manualReason(field, value)
}

// modifierTagReason protects the flag of a modifier tag that is set by hand.
func (g RuleEvalState) modifierTagReason(tag tagInfo, present bool) string {
	if !tag.system {
		return ""
	}
	return g.manualReason(tag.systemCode, present)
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
		case reason == "":
			reason = g.modifierTagReason(tag, change.Field == "add_tag")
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
			reason = g.valueReason(change.Field, value)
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
	var result map[string]any
	sources, err := LoadSimulationSources(ctx, db, userID, true)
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
			result = map[string]any{}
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
			if err := database.ValidatePreviewRuleTargets(ctx, tx, db.PreviewSegments(tx, false), userID, r); err != nil {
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
		simulation := savedRuleSimulation{active: active, blocked: blocked, compare: compare}
		if err := simulation.loadActivities(ctx, tx, userID, sources, PreviewReads{TagRemovals: db.PreviewTagRemovals, OwnClimbs: db.PreviewOwnClimbs}, opts, true); err != nil {
			return err
		}
		result = simulation.summarize(sources.templates, offset, limit)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// loadActivities prepares the activity snapshot used by both simulations. It
// runs inside the caller's preview transaction, before the in-memory cascade.
// Without includeGear, which only rules independent of gear allow, it reads
// neither gear nor its assignments.
func (s *savedRuleSimulation) loadActivities(ctx context.Context, tx pgx.Tx, userID string, sources SimulationSources, preview PreviewReads, opts ApplyOptions, includeGear bool) error {
	active, compare := s.active, s.compare
	lookup, err := loadStateLookup(ctx, tx, userID, includeGear)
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
		guardsByActivity[id] = &RuleEvalState{lookup: lookup, overrideTagRemovals: opts.OverrideTagRemovals, overrideManual: opts.OverrideManualValues}
	}
	if len(ids) > 0 {
		if err := loadComparisonDetails(ctx, tx, userID, ids, active, sources.proposals, guardsByActivity, includeGear); err != nil {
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
	reads := collectRecordingReads(active)
	if compare {
		reads.tracks, newOnly = comparisonGeofences(active)
	}
	for chunk := range slices.Chunk(ids, ruleBatchSize) {
		batch, err := database.PreviewRuleInputs(ctx, tx, userID, chunk, includeGear)
		if err != nil {
			return err
		}
		if len(batch) != len(chunk) {
			return database.ErrNotFound
		}
		if err := reads.addToPreview(ctx, tx, preview.OwnClimbs, userID, chunk, batch); err != nil {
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
		removed, err = preview.TagRemovals(ctx, tx, userID, ids)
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
	s.ids, s.total, s.inputs = ids, total, inputs
	s.guardsByActivity, s.userTags, s.removed = guardsByActivity, userTags, removed
	s.newOnly, s.oldEfforts, s.tagNamesByLowerID = newOnly, oldEfforts, tagNamesByLowerID
	return nil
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
	result["kept_manual_values_total"] = 0
	result["kept_manual_value_activities_total"] = 0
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
