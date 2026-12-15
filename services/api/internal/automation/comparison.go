package automation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sixdouglas/suncalc"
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
	// Compare normalized operands internally. Never serialize action arguments.
	value any
}
type previewState struct {
	Status  string          `json:"status"`
	Branch  *int            `json:"branch_index"`
	Effects []previewEffect `json:"effects"`
	Reasons []string        `json:"reasons"`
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
type tagInfo struct {
	name       string
	system     bool
	systemCode string
}
type previewGuards struct {
	tags                                 map[string]tagInfo
	assigned                             map[string]string
	removed                              []string
	values                               map[string]any
	eligibleGear                         []string
	gearManual, titleManual, sportManual bool
}

func (g *previewGuards) load(ctx context.Context, tx pgx.Tx, userID, id string) error {
	return tx.QueryRow(ctx, `SELECT COALESCE(a.title_is_manual,false),COALESCE(a.sport_type_is_manual,false) OR (a.sport_type='multisport' AND a.parent_id IS NULL),
 EXISTS(SELECT FROM activity_gear_assignments WHERE user_id=a.user_id AND activity_id=a.id AND role_key='primary' AND source='user'),
 COALESCE((SELECT jsonb_object_agg(at.tag_id::text,at.assigned_by) FROM activity_tags at WHERE at.activity_id=a.id),'{}'::jsonb),
 ARRAY(SELECT g.id::text FROM gear g WHERE g.user_id=a.user_id AND
 (NOT g.is_retired OR (g.retired_at IS NOT NULL AND a.started_at::date<=g.retired_at)))
 FROM activities a WHERE a.user_id=$1 AND a.id=$2`, userID, id).Scan(&g.titleManual, &g.sportManual, &g.gearManual, &g.assigned, &g.eligibleGear)
}

// Conditions and templates see the original inputs. Write guards, however,
// must see the preceding effects on their own side of the comparison.
func (g previewGuards) fork(input map[string]any) previewGuards {
	g.values = maps.Clone(input)
	g.assigned = maps.Clone(g.assigned)
	return g
}

func (g previewGuards) setTag(id string, present bool) {
	if present {
		g.assigned[id] = "rule"
	} else {
		delete(g.assigned, id)
	}
	if t := g.tags[id]; t.system && t.systemCode != "" {
		for _, sync := range tags.SystemTagSyncs {
			if sync.ModifierKey == t.systemCode {
				g.values[sync.ModifierKey] = present
			}
		}
	}
}

func (g previewGuards) state(r model.AutomationRule, d rules.Decision, input map[string]any) previewState {
	s := previewState{Status: d.Status, Branch: branchIndex(d), Effects: []previewEffect{}, Reasons: []string{}}
	if d.Reason != "" {
		s.Reasons = append(s.Reasons, d.Reason)
	}
	add := func(kind, name, target, reason string, value any) {
		s.Effects = append(s.Effects, previewEffect{kind, name, target, reason == "", reason, value})
		if reason != "" {
			return
		}
		switch target {
		case "tag":
			id, _ := value.(string)
			g.setTag(id, name == "add_tag")
		case "gear":
			g.values["gear_id"] = value
		case "notify", "webhook", "run_task":
		case "sport_tuple":
			if tuple, ok := value.(rules.SportTupleChange); ok {
				g.values["sport_type"], g.values["sub_type"] = tuple.SportType, tuple.SubType
			}
		default:
			g.values[target] = value
			if sync, ok := tags.SystemTagSyncByModifierKey(target); ok {
				for id, t := range g.tags {
					if t.system && t.systemCode == sync.ModifierKey {
						if value == true && g.assigned[id] == "" {
							g.assigned[id] = "system"
						}
						if value == false {
							delete(g.assigned, id)
						}
					}
				}
			}
		}
	}
	if d.Status == "no_match" && d.Reason == "" && r.IsSystem && r.SystemType != nil && !r.HasBranches() {
		spec, ok := SystemRuleSpecByType(*r.SystemType)
		if !ok {
			return s
		}
		id := ""
		for k, t := range g.tags {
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
		add("retraction", "remove_tag", "tag", reason, id)
		for _, a := range spec.Actions {
			if a["action"] != "set_field" {
				continue
			}
			params, _ := a["params"].(map[string]any)
			field, _ := params["field"].(string)
			if v, ok := systemRuleRetractionDefault(field); ok {
				why := ""
				if g.assigned[id] == "manual" {
					why = "manual_assignment"
				} else if reflect.DeepEqual(g.values[field], v) {
					why = "unchanged"
				}
				add("retraction", "set_field", field, why, v)
			}
		}
	}
	for i, a := range d.Actions {
		changes := rules.Apply([]rules.Action{a})
		if len(changes) == 0 {
			add("action", a.Action, "activity", "invalid_params", nil)
			continue
		}
		change := changes[0]
		target, reason := change.Field, d.Suppressed[i]
		if reason != "" {
			reason = "external_suppressed"
		}
		value := change.Value
		switch change.Field {
		case "add_tag", "remove_tag":
			target = "tag"
			id, _ := value.(string)
			tag, ok := g.tags[id]
			switch {
			case !ok:
				reason = "missing_target"
			case change.Field == "add_tag" && tag.system && slices.Contains(g.removed, id):
				reason = "removed_by_user"
			case (change.Field == "add_tag") == (g.assigned[id] != ""):
				reason = "unchanged"
			}
		case "gear_id":
			target = "gear"
			if id, _ := value.(string); !slices.Contains(g.eligibleGear, id) {
				reason = "missing_target"
			} else if g.gearManual {
				reason = "manual_assignment"
			} else if g.values["gear_id"] == value {
				reason = "unchanged"
			}
		case "set_name_template":
			target = "title"
			value = resolveNameTemplate(value.(string), input)
			if g.titleManual {
				reason = "manual_assignment"
			} else if g.values["title"] == value {
				reason = "unchanged"
			}
		case "sport_tuple":
			if g.sportManual {
				reason = "manual_assignment"
			} else if tuple, ok := value.(rules.SportTupleChange); ok {
				sub, _ := g.values["sub_type"].(string)
				if g.values["sport_type"] == tuple.SportType && sub == tuple.SubType {
					reason = "unchanged"
				}
			}
		default:
			if reason == "" && reflect.DeepEqual(g.values[change.Field], value) {
				reason = "unchanged"
			}
		}
		add("action", a.Action, target, reason, value)
	}
	return s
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
	old := maps.Clone(input)
	for _, key := range newOnly {
		delete(old, key)
	}
	if input["is_virtual"] == true {
		started, _ := input["started_at"].(time.Time)
		lat, latOK := input["start_lat"].(float64)
		lon, lonOK := input["start_lon"].(float64)
		if latOK && lonOK && !started.IsZero() {
			old["sun_elevation"] = suncalc.GetPosition(started, lat, lon).Altitude * 180 / math.Pi
		}
	}
	return old
}

// SimulateSavedRules compares both matchers against the same bounded, owned
// selection. Statements run on the same connection, never a nested pool lease.
func SimulateSavedRules(ctx context.Context, db *database.DB, userID, ruleID string, compare bool, offset, limit int) (map[string]any, error) {
	result := map[string]any{}
	err := db.RulePreviewTx(ctx, userID, func(tx pgx.Tx) error {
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
			if err := database.ValidateRuleTargets(ctx, tx, userID, r); err != nil {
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
		tags := map[string]tagInfo{}
		rows, err := tx.Query(ctx, "SELECT id::text,name,is_system,COALESCE(system_code,'') FROM tags WHERE user_id=$1", userID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			var t tagInfo
			if err := rows.Scan(&id, &t.name, &t.system, &t.systemCode); err != nil {
				rows.Close()
				return err
			}
			tags[id] = t
		}
		if err = rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT id::text,count(*) OVER() FROM activities WHERE user_id=$1 ORDER BY started_at DESC NULLS LAST,id DESC LIMIT $2`, userID, PreviewLimit)
		if err != nil {
			return err
		}
		var ids []string
		var total int
		for rows.Next() {
			var id string
			if err := rows.Scan(&id, &total); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		if err = rows.Err(); err != nil {
			return err
		}
		inputs := make(map[string]map[string]any, len(ids))
		for _, id := range ids {
			input, err := db.GetActivityAsMapTx(ctx, tx, id, userID)
			if err != nil {
				return err
			}
			if input == nil {
				return database.ErrNotFound
			}
			inputs[id] = input
		}
		var newOnly []string
		if compare {
			var specs []rules.GeofenceTrackSpec
			specs, newOnly = comparisonGeofences(active)
			injectTrackSpecs(ctx, db, tx, ids, inputs, specs)
		} else {
			InjectTrackGeofenceResultsBatchTx(ctx, db, tx, ids, inputs, active)
		}
		var oldEfforts map[string][]map[string]any
		var removed map[string][]string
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
			removed, err = db.PreviewTagRemovals(ctx, tx, userID, ids)
			if err != nil {
				return err
			}
		}
		matches := []map[string]any{}
		diff := comparison{Items: []changeItem{}}
		count := 0
		for _, id := range ids {
			input := inputs[id]
			guards := previewGuards{tags: tags, removed: removed[id]}
			var oldGuards, newGuards previewGuards
			if compare {
				if err := guards.load(ctx, tx, userID, id); err != nil {
					return err
				}
				oldGuards, newGuards = guards.fork(input), guards.fork(input)
			}
			oldInput := input
			if compare {
				oldInput = legacyProjection(input, newOnly)
				if oldEfforts != nil {
					oldInput["segment_efforts"] = oldEfforts[id]
				}
			}
			templates := map[string]map[string]any{}
			var hits []map[string]any
			stopped, oldStopped := false, false
			for _, r := range active {
				d := rules.Decide(r, input, false)
				if reason := blocked[r.ID]; reason != "" {
					d = rules.Decision{Status: "skipped", Reason: reason, BranchIndex: -1}
				}
				if stopped {
					d = rules.Decision{Status: "no_match", BranchIndex: -1, Reason: "stop_on_match"}
				}
				if compare {
					before := rules.LegacyDecision(r, oldInput)
					if oldStopped {
						before = rules.Decision{Status: "no_match", BranchIndex: -1, Reason: "stop_on_match"}
					}
					if before.Status == "matched" && r.StopOnMatch {
						oldStopped = true
					}
					if templates[r.TriggerEvent] == nil && slices.ContainsFunc(d.Actions, func(a rules.Action) bool { return a.Action == "set_name" }) {
						templates[r.TriggerEvent] = rules.TemplateInput(r.TriggerEvent, input)
					}
					diff.record(id, r.ID, oldGuards.state(r, before, oldInput), newGuards.state(r, d, templates[r.TriggerEvent]), uncertainEfforts(r, oldInput), offset, limit)
				}
				if d.Status != "matched" {
					continue
				}
				for i, a := range d.Actions {
					label := a.Action
					if label == "add_tag" || label == "remove_tag" {
						var p struct {
							ID string `json:"tag_id"`
						}
						if json.Unmarshal(a.Params, &p) == nil && tags[p.ID].name != "" {
							label += ": " + tags[p.ID].name
						}
					}
					hits = append(hits, map[string]any{"rule_name": r.Name, "action": label, "suppressed": d.Suppressed[i] != ""})
				}
				if r.StopOnMatch {
					stopped = true
				}
			}
			if len(hits) == 0 {
				continue
			}
			count++
			if count <= offset || len(matches) >= limit {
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
		if compare {
			result["comparison"] = diff
		}
		return nil
	})
	return result, err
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
