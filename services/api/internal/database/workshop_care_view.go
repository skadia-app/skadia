package database

import (
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

type WorkshopCare struct {
	workshop.ServiceView
	Definitions []workshop.ServiceTask   `json:"definitions"`
	Series      []workshop.ServiceSeries `json:"series"`
}

type workshopCareIndex struct {
	care      map[workshop.Target]*WorkshopCare
	locations map[workshop.Target]workshop.NoticeLocation
	board     workshop.NoticeBoard
	rank      map[workshop.Target]int
	cards     map[string]*workshop.NoticePage
}

// Today's reminders follow the current effective root even when the caller
// selects a previous installation, an old activity or a comparison period.
func (x *workshopSelection) today() error {
	p, v, q := x.projection, x.v, x.q
	service, err := p.Services.Evaluate(p, x.usage.index, v.Now)
	if err != nil {
		return err
	}
	registry := x.catalog.WorkshopCatalog()
	groups, err := x.rotationViews(p, x.usage, p.Rotations, registry, p.Definitions, service.Measurements, v.Now)
	if err != nil {
		return err
	}
	zone, err := workshop.LoadZone(p.Zone)
	if err != nil {
		return err
	}
	if err = x.usage.index.ForecastRotations(v.Now, zone, groups, x.usage.index.ActiveSpans(p), p.Timeline.Effective); err != nil {
		return err
	}
	x.care = map[workshop.Target]*WorkshopCare{}
	byTarget := func(t workshop.Target) *WorkshopCare {
		if x.care[t] == nil {
			x.care[t] = &WorkshopCare{ServiceView: service.ForTarget(t)}
		}
		return x.care[t]
	}
	labels := map[workshop.NoticeKind]map[string]workshop.NoticeLabel{workshop.TaskNotice: {}, workshop.MeasurementNotice: {}, workshop.RotationNotice: {}}
	for _, task := range p.Services.Tasks {
		c := byTarget(task.Target)
		c.Definitions = append(c.Definitions, task)
		labels[workshop.TaskNotice][task.ID] = workshop.NoticeLabel{Name: task.Name, Key: task.Key}
	}
	for _, series := range p.Services.Series {
		c := byTarget(series.Target)
		c.Series = append(c.Series, series)
		labels[workshop.MeasurementNotice][series.ID] = workshop.NoticeLabel{Name: series.Name, Key: series.Key}
	}
	v.Rotations = []workshop.RotationView{}
	for _, g := range groups {
		labels[workshop.RotationNotice][g.ID] = workshop.NoticeLabel{Name: g.Name}
		if (q.Gear == "" || q.Gear == g.GearID) && (q.Part == "" || slices.Contains(g.MemberIDs, q.Part)) {
			v.Rotations = append(v.Rotations, g)
		}
	}
	names := map[workshop.Target]string{}
	x.locations = map[workshop.Target]workshop.NoticeLocation{}
	for _, item := range x.items {
		t := item.Target
		names[t] = item.Name
		loc := p.Lifecycle.At(t, v.Now)
		here := workshop.NoticeLocation{GearID: loc.GearID, PresumedGearID: loc.PresumedGearID, Position: x.position(t.ID, v.Now), Retired: !loc.Reminders, Stored: loc.State == workshop.StatusStored || loc.State == workshop.StatusNew}
		if t.Kind == workshop.PartTarget && loc.GearID == "" {
			if d := p.Definitions[t].Defaults; d != nil {
				here.Categories = d.Scopes
			} else if d, ok := registry.Part(item.TypeKey); ok {
				here.Categories = d.Scopes
			}
		} else {
			root := item
			if t.Kind == workshop.PartTarget {
				root = x.byTarget[workshopGear(loc.GearID)]
			}
			scope := root.Scope
			if scope == "" {
				scope = registry.GearTypes[root.TypeKey].Scope
			}
			if scope != "" {
				here.Categories = []string{scope}
			}
		}
		x.locations[t] = here
	}
	x.board, err = service.Notices(x.locations, workshop.RotationNotices(groups))
	if err != nil {
		return err
	}
	x.cards, x.rank = x.board.Summaries(names, labels)
	selection := workshop.NoticeQuery{GearID: q.Gear, Category: q.Category, Filter: workshop.NoticeFilter(q.Maintenance), Limit: 1}
	if q.Maintenance == "withoutInterval" {
		selection.Filter = ""
	}
	if q.Part != "" {
		t := workshopPart(q.Part)
		selection.Target = &t
		selection.GearID = ""
	}
	if q.Section == "notices" {
		selection.Limit = q.Limit
		selection.Offset = x.offset
	}
	v.Notices, err = x.board.Page(selection)
	if err != nil {
		return err
	}
	v.Counts.Notices = v.Notices.Matches
	if q.Section == "notices" && v.Notices.Matches > x.offset+q.Limit {
		x.more = true
	}
	return nil
}

func (x *workshopSelection) serviceHistory() {
	q, v := x.q, x.v
	matches := func(t workshop.Target, at time.Time) bool {
		if !v.Range.Contains(at) || q.Part != "" && t != workshopPart(q.Part) {
			return false
		}
		if q.Gear == "" && q.Position == "" {
			return true
		}
		if t.Kind == workshop.GearTarget {
			return t.ID == q.Gear && q.Position == ""
		}
		loc := x.location(t, at)
		return x.matchGear(loc.GearID) && (q.Position == "" || q.Position == loc.Position)
	}
	v.Events = []workshop.ServiceEvent{}
	v.Points = []workshop.ServicePoint{}
	for _, e := range slices.Backward(x.projection.Services.Events) {
		if matches(e.Target, e.At) && x.include("events", &v.Counts.Events) {
			v.Events = append(v.Events, e)
		}
	}
	for _, p := range slices.Backward(x.projection.Services.Points) {
		if matches(p.Target, p.At) && x.include("points", &v.Counts.Points) {
			v.Points = append(v.Points, p)
		}
	}
}
