package tools

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

// ObjectScope says how many objects a write tool touches.
type ObjectScope string

const (
	// ObjectsOne is a write on exactly one object.
	ObjectsOne ObjectScope = "one"
	// ObjectsMany is a write on more than one object whose count is not
	// always known before execution.
	ObjectsMany ObjectScope = "many"
	// ObjectsDynamic is a write whose object count follows from its
	// (prepared) arguments; Impact.CountObjects computes it.
	ObjectsDynamic ObjectScope = "dynamic"
)

// Impact classifies what a write tool does. It decides whether a write may
// run without an explicit click under a write-trust level. Whether a write
// is destructive follows from Permission == PermissionWriteDestructive.
type Impact struct {
	// Broad marks writes that act on future data or on many existing records
	// (rules, default predicates, recomputes).
	Broad bool
	// BroadWhen marks single calls of an otherwise not broad write as broad,
	// judged from the prepared arguments. It must return true when it cannot
	// read them.
	BroadWhen func(args json.RawMessage) bool
	// Objects is the object scope; the zero value means "not classified".
	Objects ObjectScope
	// CountObjects returns the number of objects for the prepared arguments
	// (the arguments that are executed after PrepareWrite). Required for
	// ObjectsDynamic; optional for ObjectsMany.
	CountObjects func(args json.RawMessage) (int, error)
}

// Classified reports whether the impact was declared.
func (i Impact) Classified() bool {
	return i.Objects == ObjectsOne || i.Objects == ObjectsMany || i.Objects == ObjectsDynamic
}

// WriteImpactFor resolves the impact of a write with the given prepared
// arguments. It fails closed: an unclassified (or nil) tool is destructive,
// broad and of unknown size; a BroadWhen that cannot read the arguments
// makes the write broad; a missing count function or an argument error
// leaves the object count unknown.
func (t *Tool) WriteImpactFor(preparedArgs json.RawMessage) agent.WriteImpact {
	if t == nil || !t.Impact.Classified() {
		return agent.WriteImpact{Destructive: true, Broad: true}
	}
	impact := agent.WriteImpact{
		Destructive: t.Permission == PermissionWriteDestructive,
		Broad:       t.Impact.Broad || (t.Impact.BroadWhen != nil && t.Impact.BroadWhen(preparedArgs)),
	}
	switch {
	case t.Impact.Objects == ObjectsOne:
		impact.Objects, impact.ObjectsKnown = 1, true
	case t.Impact.CountObjects != nil:
		if n, err := t.Impact.CountObjects(preparedArgs); err == nil && n >= 0 {
			impact.Objects, impact.ObjectsKnown = n, true
		}
	}
	return impact
}

var (
	impactSingle      = Impact{Objects: ObjectsOne}
	impactBroadSingle = Impact{Broad: true, Objects: ObjectsOne}
)

// toolImpacts is the impact table of all write tools. Register copies the
// entry into Tool.Impact when the tool does not declare one itself.
var toolImpacts = map[string]Impact{
	// Destructive (PermissionWriteDestructive).
	"delete_tag":             impactSingle,
	"delete_automation_rule": impactSingle,
	// Moves every assignment of the source tag and deletes it.
	"merge_tags": {Objects: ObjectsMany},

	// Broad: acts on future data or on many existing records.
	"create_automation_rule":              impactBroadSingle,
	"update_automation_rule":              impactBroadSingle,
	"enable_automation_rule":              impactBroadSingle,
	"update_gear_default_predicates":      impactBroadSingle,
	"apply_automation_rule_retroactively": {Broad: true, Objects: ObjectsMany},
	"start_recompute_activities":          {Broad: true, Objects: ObjectsDynamic, CountObjects: countStartRecomputeActivities},

	// Multiple objects.
	"bulk_tag_activities":     {Objects: ObjectsDynamic, CountObjects: countBoundActivities},
	"batch_set_activity_gear": {Objects: ObjectsDynamic, CountObjects: countBatchSetActivityGear},
	// Broad for a call that sets applicable_sport_predicates: the gear then
	// becomes the default for future activities of those sports.
	"create_gear":           {Objects: ObjectsDynamic, CountObjects: countCreateGear, BroadWhen: createGearSetsDefaults},
	"create_chain_rotation": {Objects: ObjectsMany, CountObjects: countCreateChainRotation},

	// Single object.
	"update_gear_metadata":           impactSingle,
	"retire_gear":                    impactSingle,
	"set_activity_gear":              impactSingle,
	"update_activity_metadata":       impactSingle,
	"rename_activity":                impactSingle,
	"tag_activity":                   impactSingle,
	"record_health_metric":           impactSingle,
	"create_tag":                     impactSingle,
	"update_tag":                     impactSingle,
	"disable_automation_rule":        impactSingle,
	"add_gear_component":             impactSingle,
	"update_gear_component_status":   impactSingle,
	"record_gear_service_event":      impactSingle,
	"create_routing_profile_variant": impactSingle,
	"save_planned_route":             impactSingle,
}

// countBoundActivities counts the recordings of a prepared change. The request
// of a caller names only a preview and has no known count.
func countBoundActivities(args json.RawMessage) (int, error) {
	var in struct {
		ActivityIDs []string `json:"activity_ids"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return 0, err
	}
	if len(in.ActivityIDs) == 0 {
		return 0, fmt.Errorf("count requires prepared activity_ids")
	}
	return countDistinctNonEmpty(in.ActivityIDs), nil
}

// countBatchSetActivityGear counts the distinct activity IDs of the prepared
// arguments. Arguments that still carry a selection have no known count.
func countBatchSetActivityGear(args json.RawMessage) (int, error) {
	var in batchSetActivityGearArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return 0, err
	}
	if sel := strings.TrimSpace(string(in.Selection)); sel != "" && sel != "null" && sel != "{}" {
		return 0, fmt.Errorf("batch_set_activity_gear count requires prepared activity_ids")
	}
	return countDistinctNonEmpty(in.ActivityIDs), nil
}

// countCreateGear counts the gear item plus its initial components.
func countCreateGear(args json.RawMessage) (int, error) {
	var in createGearArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return 0, err
	}
	return 1 + len(in.Components), nil
}

// createGearSetsDefaults reports whether create_gear sets default sport
// predicates. Unreadable arguments count as setting them.
func createGearSetsDefaults(args json.RawMessage) bool {
	var in createGearArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return true
	}
	return in.ApplicableSportPredicates != nil && len(*in.ApplicableSportPredicates) > 0
}

// countCreateChainRotation counts the rotation group plus its members.
func countCreateChainRotation(args json.RawMessage) (int, error) {
	var in createChainRotationArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return 0, err
	}
	return 1 + countDistinctNonEmpty(in.ComponentIDs), nil
}

func countStartRecomputeActivities(args json.RawMessage) (int, error) {
	var in startRecomputeActivitiesArgs
	if err := json.Unmarshal(args, &in); err != nil {
		return 0, err
	}
	return countDistinctNonEmpty(in.ActivityIDs), nil
}

func countDistinctNonEmpty(values []string) int {
	seen := make(map[string]struct{}, len(values))
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		seen[v] = struct{}{}
	}
	return len(seen)
}
