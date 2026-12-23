package workshop

import (
	"maps"
	"slices"
)

type ConversionConflict struct {
	Code       string           `json:"code"`
	ActivityID string           `json:"activityId,omitempty"`
	PartID     string           `json:"partId,omitempty"`
	Mount      *Span            `json:"mount,omitempty"`
	Source     *ConversionEvent `json:"source,omitempty"`
	Target     *ConversionEvent `json:"target,omitempty"`
}

// CheckActivities compares resolved activity evidence before dropping any
// source roles. An activity of the chosen bike cannot be inferred merely
// from having a direct assignment to the old equipment.
func (v Conversion) CheckActivities(before, after []Use) []ConversionConflict {
	if v.Action == "keep" {
		return nil
	}
	source, target := Target{GearTarget, v.SourceGearID}, v.Destination()
	old := map[string]bool{}
	for _, u := range before {
		if u.Target == target && !u.Suppressed {
			old[u.ActivityID] = true
		}
	}
	from, to := map[string]Use{}, map[string]Use{}
	for _, u := range after {
		if u.Suppressed {
			continue
		}
		switch u.Target {
		case source:
			from[u.ActivityID] = u
		case target:
			to[u.ActivityID] = u
		}
	}
	var issues []ConversionConflict
	add := func(code, id string) { issues = append(issues, ConversionConflict{Code: code, ActivityID: id}) }
	for _, id := range slices.Sorted(maps.Keys(from)) {
		a, b := from[id], to[id]
		if b.ActivityUsage == nil || b.GearID == source.ID {
			add("conversionMissingActivity", id)
			continue
		}
		if a.Provisional || b.Provisional {
			add("conversionStatusConflict", id)
			continue
		}
		for _, m := range []Metric{DistanceM, MovingTimeS} {
			x, y := a.Reading(m), b.Reading(m)
			if x.Source == Conflicting || y.Source == Conflicting || x.Value != y.Value || (x.Source == Missing) != (y.Source == Missing) {
				add("conversionOverrideConflict", id)
				break
			}
		}
	}
	allowed := map[string]bool{}
	for _, id := range v.AdditionalActivities {
		allowed[id] = true
	}
	for _, id := range slices.Sorted(maps.Keys(to)) {
		if _, ok := from[id]; ok || old[id] {
			continue
		}
		if !allowed[id] {
			add("conversionAdditionalActivity", id)
		}
		delete(allowed, id)
	}
	for _, id := range slices.Sorted(maps.Keys(allowed)) {
		add("conversionStaleActivity", id)
	}
	return issues
}

// CheckMounts requires each displaced target interval and each old child to
// be acknowledged explicitly. The proposed graph is already cycle-checked.
func (v Conversion) CheckMounts(before, after Timeline) []ConversionConflict {
	if v.Action == "keep" {
		return nil
	}
	var issues []ConversionConflict
	children := map[string]bool{}
	for _, m := range after.Direct {
		if m.GearID == v.SourceGearID {
			children[m.PartID] = true
		}
	}
	for _, id := range v.ChildIDs {
		if !children[id] {
			issues = append(issues, ConversionConflict{Code: "conversionStaleChild", PartID: id})
		}
		delete(children, id)
	}
	for _, id := range slices.Sorted(maps.Keys(children)) {
		issues = append(issues, ConversionConflict{Code: "conversionChild", PartID: id})
	}
	spanKey := func(s Span) Span { s.Start, s.End = s.Start.UTC(), s.End.UTC(); return s }
	proposed, allowed := map[Span]bool{}, map[Span]bool{}
	for _, s := range after.Effective {
		if s.PartID == v.PartID {
			proposed[spanKey(s)] = true
		}
	}
	for _, s := range v.ReplacedMounts {
		allowed[spanKey(s)] = true
	}
	for _, m := range before.Effective {
		if m.PartID != v.PartID || proposed[spanKey(m)] {
			continue
		}
		if !allowed[spanKey(m)] {
			issues = append(issues, ConversionConflict{Code: "conversionReplacedMount", Mount: &m})
		}
		delete(allowed, spanKey(m))
	}
	if len(allowed) > 0 {
		issues = append(issues, ConversionConflict{Code: "conversionStaleMount"})
	}
	return issues
}
