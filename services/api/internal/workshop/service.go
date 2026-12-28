package workshop

import (
	"fmt"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// ServiceChange describes one operation on op.Target. The operation time is
// the performed or measured instant. An imported record can be replaced by
// naming its source, or removed by providing just the source reference.
type ServiceChange struct {
	Task   *TaskDefinition   `json:"task,omitempty"`
	Event  *ServiceWork      `json:"event,omitempty"`
	Series *SeriesDefinition `json:"series,omitempty"`
	Point  *ReadingValue     `json:"point,omitempty"`
	Legacy *LegacyReference  `json:"legacy,omitempty"`
}

// Removing an imported record requires a durable source-only change.
// Cancelling its correction would expose the original evidence again.
func (s *ServiceChange) allowsCancel() bool {
	return s == nil || s.Legacy == nil
}

type TaskDefinition struct {
	Key   string    `json:"key,omitempty"`
	Name  string    `json:"name"`
	Start time.Time `json:"start"`
	// UnknownStart keeps the start of a corrected imported interval open.
	UnknownStart bool `json:"unknownStart,omitempty"`
	// StartStated marks a start somebody named, as against the moment the
	// task was created; see ServiceTask.calendarStart.
	StartStated    bool                   `json:"startStated,omitempty"`
	Zone           string                 `json:"zone"`
	OneOff         bool                   `json:"oneOff,omitempty"`
	Date           string                 `json:"date,omitempty"`
	LeadDays       int                    `json:"leadDays,omitempty"`
	WarningPercent *float64               `json:"warningPercent,omitempty"`
	Conditions     []MaintenanceCondition `json:"conditions,omitempty"`
}

func (d TaskDefinition) task(id string, t Target) MaintenanceTask {
	return MaintenanceTask{ID: id, Target: t, Start: d.Start.UTC(), Zone: d.Zone, OneOff: d.OneOff, Date: d.Date, LeadDays: d.LeadDays, WarningPercent: d.WarningPercent, Conditions: movingConditions(d.Conditions)}
}

// An empty selection records work without resetting any task. A cost can
// point to one event even when several tasks were serviced together.
type ServiceWork struct {
	TaskIDs     []string `json:"taskIds,omitempty"`
	Description string   `json:"description,omitempty"`
	Notes       string   `json:"notes,omitempty"`
	// DistanceM is the distance older clients state for the part at the time
	// of the work. It is kept as stated; tasks count from the activities.
	DistanceM *float64 `json:"distanceM,omitempty"`
}

type SeriesDefinition struct {
	Name      string        `json:"name"`
	Key       string        `json:"key"`
	Unit      string        `json:"unit"`
	Direction WearDirection `json:"direction"`
	Limit     *float64      `json:"limit,omitempty"`
}

func (d SeriesDefinition) series(id string, t Target) MeasurementSeries {
	return MeasurementSeries{ID: id, Target: t, Key: d.Key, Unit: d.Unit, Direction: d.Direction, Limit: d.Limit}
}

type ReadingValue struct {
	SeriesID string   `json:"seriesId"`
	Value    *float64 `json:"value"`
}

func (s *ServiceChange) Validate(op Operation) error {
	if s == nil || op.Kind != "service" || !op.Target.valid() {
		return fmt.Errorf("invalid service target or payload")
	}
	count := 0
	for _, present := range []bool{s.Task != nil, s.Event != nil, s.Series != nil, s.Point != nil} {
		if present {
			count++
		}
	}
	if count > 1 || count == 0 && s.Legacy == nil {
		return fmt.Errorf("expected a single service action")
	}
	if r := s.Legacy; r != nil {
		if r.ID == "" || op.Target.Kind != PartTarget || (r.Kind != legacyInterval && r.Kind != legacyEvent) ||
			(count > 0 && (r.Kind != legacyInterval || s.Task == nil) && (r.Kind != legacyEvent || s.Event == nil)) {
			return fmt.Errorf("invalid service source reference")
		}
	}
	switch {
	case s.Task != nil:
		d := s.Task
		zone, err := LoadZone(d.Zone)
		if err != nil || strings.TrimSpace(d.Name) == "" || d.Key != strings.TrimSpace(d.Key) {
			return fmt.Errorf("invalid task key, name or zone")
		}
		if d.UnknownStart && (s.Legacy == nil || d.Date != "") {
			return fmt.Errorf("only an imported interval can keep an unknown start")
		}
		_, err = d.task(op.ID, op.Target).validate(zone)
		return err
	case s.Event != nil:
		e := s.Event
		if len(e.TaskIDs) == 0 && strings.TrimSpace(e.Description) == "" && strings.TrimSpace(e.Notes) == "" && e.DistanceM == nil {
			return fmt.Errorf("empty service entry")
		}
		if e.DistanceM != nil && !validBalance(DistanceM, *e.DistanceM) {
			return fmt.Errorf("invalid distance of a service entry")
		}
		if !catalog.Unique(e.TaskIDs) {
			return fmt.Errorf("missing or duplicate task selection")
		}
	case s.Series != nil:
		d := s.Series
		if strings.TrimSpace(d.Name) == "" || strings.TrimSpace(d.Unit) == "" || strings.TrimSpace(d.Key) == "" || strings.TrimSpace(d.Key) != d.Key {
			return fmt.Errorf("invalid measurement definition")
		}
		_, err := EvaluateMeasurements(op.At, []MeasurementSeries{d.series(op.ID, op.Target)}, nil)
		return err
	case s.Point != nil:
		if s.Point.SeriesID == "" || s.Point.Value == nil || !finiteMeasurement(*s.Point.Value) {
			return fmt.Errorf("invalid measurement")
		}
	}
	return nil
}

func (s *ServiceChange) Remap(resolve ReferenceMapper) error {
	r := remapper{resolve: resolve}
	if s.Legacy != nil {
		r.records(s.Legacy)
	}
	if s.Event != nil {
		r.tasks(s.Event.TaskIDs)
	}
	return r.err
}
