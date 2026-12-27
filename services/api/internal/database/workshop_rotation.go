package database

import (
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

var ErrWorkshopRotationPreview = errors.New("select a workshop drive position and preview the rotation change")

// rotationViews uses the same assignment snapshot as maintenance and the
// rest of the workshop. The caller supplies measurements already evaluated at
// the current instant.
func (s *workshopSelection) rotationViews(measurements []workshop.MeasurementStatus) ([]workshop.RotationView, error) {
	p, groups := s.projection, s.projection.Rotations
	if len(groups) == 0 {
		return []workshop.RotationView{}, nil
	}
	// Compatibility readers also select rotations without building item rows.
	if s.mounts == nil {
		s.effective = effectiveByPart(p)
		s.mounts = mountsByPart(p, s.effective)
	}
	parts := make(map[string]workshop.RotationPartEvidence)
	for _, group := range groups {
		for _, id := range group.MemberIDs {
			target := workshopPart(id)
			parts[id] = workshop.RotationPartEvidence{Number: s.byTarget[target].Number, Openings: p.Openings[target]}
		}
	}
	starts, err := s.mountStarts()
	if err != nil {
		return nil, err
	}
	if legacy := p.Legacy; legacy != nil {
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
		AsOf: s.v.Now, Groups: groups, Timeline: p.Timeline, Lifecycle: p.Lifecycle, Usage: s.usage.index,
		Registry: s.registry, Definitions: p.Definitions, Parts: parts, Measurements: measurements,
		SpanEvidence: func(span workshop.Span) workshop.RotationSpanEvidence {
			start := s.mountAt(span.PartID, span.Start).Start
			return workshop.RotationSpanEvidence{
				MountStart:   start,
				Confirmed:    p.Confirmed(workshopPart(span.PartID), start),
				StartUnknown: starts.unknown(span.PartID, start, workshopGear(span.GearID), s.position(span.PartID, start)),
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
