package database

import (
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// rotationViews uses the same assignment snapshot as maintenance and the
// rest of the workshop. The caller supplies definitions from the effective
// account catalog at asOf and measurements already evaluated at asOf.
func (s *workshopSnapshot) rotationViews(p workshop.Projection, u workshopUsage, groups []workshop.RotationGroup,
	registry catalog.Registry, defs map[workshop.Target]workshop.AssemblyDefinition,
	measurements []workshop.MeasurementStatus, asOf time.Time) ([]workshop.RotationView, error) {
	if len(groups) == 0 {
		return []workshop.RotationView{}, nil
	}
	parts := make(map[string]workshop.RotationPartEvidence)
	for _, group := range groups {
		for _, id := range group.MemberIDs {
			target := workshopPart(id)
			parts[id] = workshop.RotationPartEvidence{Number: s.byTarget[target].Number, Openings: p.Openings[target]}
		}
	}
	type positionKey struct{ part, gear, position string }
	unknownStarts := make(map[positionKey]bool)
	if legacy := p.Legacy; legacy != nil {
		baseline, err := workshop.BuildTimeline(legacy.Baseline)
		if err != nil {
			return nil, err
		}
		for _, span := range baseline.Effective {
			if span.Start.Equal(legacy.At) {
				unknownStarts[positionKey{span.PartID, span.GearID, span.Position}] = true
			}
		}
		for _, item := range legacy.Evidence.Items {
			part, ok := parts[item.Target.ID]
			if !ok || item.Target.Kind != workshop.PartTarget {
				continue
			}
			part.LifetimeGaps = make(map[workshop.Metric]bool)
			for _, m := range workshop.UsageMetrics() {
				_, opened := part.Openings[m]
				part.LifetimeGaps[m] = item.Values[m] == nil && !opened
			}
			parts[item.Target.ID] = part
		}
	}
	return workshop.ProjectRotations(workshop.RotationInput{
		AsOf: asOf, Groups: groups, Timeline: p.Timeline, Lifecycle: p.Lifecycle, Usage: u.index,
		Registry: registry, Definitions: defs, Parts: parts, Measurements: measurements,
		SpanEvidence: func(span workshop.Span) workshop.RotationSpanEvidence {
			return workshop.RotationSpanEvidence{
				Confirmed: p.Confirmed(workshopPart(span.PartID), span.Start),
				StartUnknown: p.Legacy != nil && span.Start.Equal(p.Legacy.At) &&
					unknownStarts[positionKey{span.PartID, span.GearID, span.Position}],
			}
		},
	})
}
