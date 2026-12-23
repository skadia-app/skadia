package workshop

import (
	"fmt"
	"reflect"
	"slices"
	"time"
)

// ServiceView is the current state. The independently pageable histories
// remain in ServiceLedger.Events and ServiceLedger.Points.
type ServiceView struct {
	Tasks        []TaskStatus        `json:"tasks"`
	Measurements []MeasurementStatus `json:"measurements"`
	Forecasts    []TaskForecast      `json:"forecasts"`
	byTarget     map[Target]*ServiceView
}

func (v ServiceView) ForTarget(t Target) ServiceView {
	if result := v.byTarget[t]; result != nil {
		return *result
	}
	return ServiceView{}
}

func (v ServiceView) Notices(locations map[Target]NoticeLocation, rotations []RotationProgress) (NoticeBoard, error) {
	return BuildNotices(NoticeSet{Tasks: v.Tasks, Measurements: v.Measurements, Forecasts: v.Forecasts, Locations: locations, Rotations: rotations})
}

func (l ServiceLedger) Evaluate(p Projection, x UsageIndex, asOf time.Time) (ServiceView, error) {
	var v ServiceView
	if asOf.IsZero() {
		return v, fmt.Errorf("missing service evaluation time")
	}
	latest := map[string]ServiceEvent{}
	// Work the account already recorded before the takeover does not clarify
	// a reminder that was shown together with it.
	worked := map[string]bool{}
	for _, e := range l.Events {
		if e.At.After(asOf) {
			break
		}
		for _, id := range e.TaskIDs {
			latest[id] = e
			worked[id] = !e.Legacy || p.Legacy == nil || e.At.After(p.Legacy.At)
		}
	}
	reported := newReportedIntervals(p)
	mounted := p.Timeline.FirstMounts()
	v.byTarget = map[Target]*ServiceView{}
	target := func(t Target) *ServiceView {
		if v.byTarget[t] == nil {
			v.byTarget[t] = &ServiceView{}
		}
		return v.byTarget[t]
	}
	taskTargets := map[string]Target{}
	for _, a := range l.Tasks {
		if a.InvalidDefinition || a.Start.After(asOf) {
			continue
		}
		var before map[Metric]float64
		if !worked[a.ID] {
			var err error
			if before, err = reported.usage(a, x, asOf); err != nil {
				return v, err
			}
		}
		status, err := a.evaluate(p, x, asOf, latest[a.ID], before, mounted[a.Target.ID])
		if err != nil {
			return v, err
		}
		taskTargets[a.ID] = a.Target
		v.Tasks = append(v.Tasks, status)
		row := target(a.Target)
		row.Tasks = append(row.Tasks, status)
	}
	series := make([]MeasurementSeries, len(l.Series))
	for i, s := range l.Series {
		series[i] = s.MeasurementSeries
	}
	points := make([]MeasurementPoint, len(l.Points))
	for i, p := range l.Points {
		points[i] = p.MeasurementPoint
	}
	var err error
	v.Measurements, err = EvaluateMeasurements(asOf, series, points)
	if err != nil {
		return v, err
	}
	for _, m := range v.Measurements {
		row := target(m.Target)
		row.Measurements = append(row.Measurements, m)
	}
	if len(v.Tasks) == 0 {
		return v, nil
	}
	zone, err := LoadZone(p.Zone)
	if err != nil {
		return v, err
	}
	v.Forecasts, err = x.Forecast(asOf, zone, v.Tasks, x.ActiveSpans(p), p.Timeline.Effective)
	if err != nil {
		return v, err
	}
	for _, f := range v.Forecasts {
		row := target(taskTargets[f.TaskID])
		row.Forecasts = append(row.Forecasts, f)
	}
	return v, nil
}

// calendarStart is where the calendar days of an interval begin without
// recorded work: at the first mounting of a part that was in use before the
// task was created. A start somebody named, one still unknown and the single
// run of a one-off task stay as they are.
func (a ServiceTask) calendarStart(mounted time.Time) time.Time {
	if a.Target.Kind != PartTarget || a.OneOff || a.StartStated || a.UnknownStart || mounted.IsZero() || !mounted.Before(a.Start) {
		return a.Start
	}
	return mounted
}

func (a ServiceTask) evaluate(p Projection, x UsageIndex, asOf time.Time, last ServiceEvent, reported map[Metric]float64, mounted time.Time) (TaskStatus, error) {
	z, err := LoadZone(a.Zone)
	if err != nil {
		return TaskStatus{}, err
	}
	deadline, err := a.validate(z)
	if err != nil {
		return TaskStatus{}, err
	}
	if a.ImportedCompletion {
		return TaskStatus{ID: a.ID, Target: a.Target, OneOff: true, State: Completed, Since: a.Start, Primary: -1}, nil
	}
	since, calendar := a.Start, a.calendarStart(mounted)
	if last.ID != "" {
		since, calendar = last.At, last.At
	}
	return x.taskStatus(a.MaintenanceTask, asOf, deadline, z, last, MaintenanceEvidence{
		Openings: p.Openings[a.Target], Confirmed: p.Confirmed(a.Target, since), ConfirmedStart: since, CalendarStart: calendar,
		UnknownStart: a.UnknownStart && last.ID == "", Reported: reported,
	})
}

type ServiceImpact struct {
	Target Target      `json:"target"`
	Before ServiceView `json:"before"`
	After  ServiceView `json:"after"`
}

// ServiceChanges compares evaluated facts, including the latest reading.
// Evaluation instants are transient and cannot participate in preview digests.
func ServiceChanges(before, after ServiceView) []ServiceImpact {
	targets := map[Target]bool{}
	for t := range before.byTarget {
		targets[t] = true
	}
	for t := range after.byTarget {
		targets[t] = true
	}
	var out []ServiceImpact
	for t := range targets {
		a, b := before.ForTarget(t), after.ForTarget(t)
		a.Forecasts, b.Forecasts = nil, nil
		if !reflect.DeepEqual(a, b) {
			out = append(out, ServiceImpact{Target: t, Before: a, After: b})
		}
	}
	slices.SortFunc(out, func(a, b ServiceImpact) int {
		return compareTargets(a.Target, b.Target)
	})
	return out
}
