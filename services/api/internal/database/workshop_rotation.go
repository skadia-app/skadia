package database

import (
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

var ErrWorkshopRotationPreview = errors.New("select a workshop drive position and preview the rotation change")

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

// gearRotation finds the group of a request that names only the gear. Gear
// with several drives requires a position selection in the workshop.
func gearRotation(gearID string, views []workshop.RotationView) (*workshop.RotationView, error) {
	var view *workshop.RotationView
	for i := range views {
		if views[i].GearID == gearID {
			if view != nil {
				return nil, ErrWorkshopRotationPreview
			}
			view = &views[i]
		}
	}
	return view, nil
}

// legacyRotation adapts the already projected group to the legacy response
// shape.
func (s *workshopSnapshot) legacyRotation(gearID string, views []workshop.RotationView) (*model.ChainRotationGroup, error) {
	view, err := gearRotation(gearID, views)
	if err != nil || view == nil {
		return nil, err
	}
	g := &model.ChainRotationGroup{
		ID: view.ID, UserID: s.owner, GearID: gearID, Name: view.Name,
		Members: make([]model.ChainRotationMember, 0, len(view.Rows)),
	}
	if !view.CreatedAt.IsZero() {
		g.CreatedAt = view.CreatedAt.Format(time.RFC3339Nano)
	}
	setLegacyInterval(g, view.Interval)
	ids := make(map[string]string)
	if s.projection.Legacy != nil && view.Legacy {
		for _, old := range s.projection.Legacy.Evidence.Members {
			if old.GroupID == view.ID {
				ids[old.PartID] = old.ID
			}
		}
	}
	order := make(map[string]int, len(view.Order))
	for i, id := range view.Order {
		order[id] = i + 1
	}
	for i, row := range view.Rows {
		id := ids[row.PartID]
		if id == "" {
			id = uuid.NewSHA1(uuid.NameSpaceOID, []byte(view.ID+":"+row.PartID)).String()
		}
		position := order[row.PartID]
		if len(order) == 0 {
			position = i + 1
		}
		totals := projectTotals(func(m workshop.Metric) float64 { return row.Lifetime[m].Value })
		m := model.ChainRotationMember{
			ID: id, GroupID: g.ID, ComponentID: row.PartID, ComponentName: s.byTarget[workshopPart(row.PartID)].Name,
			Position: position, IsActive: row.PartID == view.ActivePartID,
			TotalDistanceM: totals.Distance, TotalElevationGainM: totals.Gain, TotalElevationLossM: totals.Loss,
			TotalMovingTimeS: totals.Moving, TotalTimeS: totals.Elapsed, TotalActivities: int(totals.Uses),
		}
		if s := row.Installation; s != nil && !s.End.IsZero() {
			m.LastSwappedAt = new(s.End.Format(time.RFC3339Nano))
		}
		g.Members = append(g.Members, m)
	}
	slices.SortFunc(g.Members, func(a, b model.ChainRotationMember) int { return a.Position - b.Position })
	return g, nil
}

func setLegacyInterval(g *model.ChainRotationGroup, interval *workshop.RotationInterval) {
	if interval == nil {
		return
	}
	l := interval.Legacy()
	g.SwapIntervalMetricKey, g.SwapIntervalValue = new(string(l.Metric)), l.Value
	g.SwapIntervalKM, g.SwapIntervalHM = l.KM, l.HM
}
