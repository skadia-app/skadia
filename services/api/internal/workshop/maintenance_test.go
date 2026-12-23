package workshop

import (
	"fmt"
	"math"
	"testing"
	"time"
)

func maintenanceTime(hour int) time.Time { return time.Date(2026, 3, 28, hour, 0, 0, 0, time.UTC) }

func maintenanceIndex(t *testing.T, rows ...Assignment) UsageIndex {
	t.Helper()
	for i := range rows {
		rows[i].GearID = "ski"
		rows[i].ActivityID = fmt.Sprint(i)
	}
	uses, err := ResolveUsage(rows, nil)
	if err != nil {
		t.Fatal(err)
	}
	return NewUsageIndex(uses, time.UTC)
}

func maintenanceTask() MaintenanceTask {
	return MaintenanceTask{ID: "wax", Target: Target{GearTarget, "ski"}, Start: maintenanceTime(0), Zone: "Europe/Berlin",
		Conditions: []MaintenanceCondition{{Metric: Uses, Limit: 6}, {Metric: DistanceM, Limit: 100000}}}
}

// evaluateTasks records the tasks and services as a journal and evaluates it.
func evaluateTasks(t *testing.T, x UsageIndex, p Projection, asOf time.Time, tasks []MaintenanceTask, services ...ServiceEvent) ([]TaskStatus, error) {
	t.Helper()
	var history []Operation
	add := func(id string, target Target, at time.Time, s ServiceChange) {
		op := serviceOp(t, len(history)+1, id, target, 0, s, "")
		op.At = at
		history = append(history, op)
	}
	for _, a := range tasks {
		add(a.ID, a.Target, maintenanceTime(0), ServiceChange{Task: &TaskDefinition{Name: a.ID, Start: a.Start, Zone: a.Zone, OneOff: a.OneOff,
			Date: a.Date, LeadDays: a.LeadDays, WarningPercent: a.WarningPercent, Conditions: a.Conditions}})
	}
	for _, e := range services {
		add(e.ID, e.Target, e.At, ServiceChange{Event: &ServiceWork{TaskIDs: e.TaskIDs, Notes: "done"}})
	}
	l, err := replayServices(history, LegacyServices{}, time.Time{})
	if err != nil {
		return nil, err
	}
	v, err := l.Evaluate(p, x, asOf)
	return v.Tasks, err
}

func TestMaintenanceResetsOnlySelectedTaskInOrder(t *testing.T) {
	task := maintenanceTask()
	other := task
	other.ID = "check"
	var rows []Assignment
	for i := 1; i <= 6; i++ {
		rows = append(rows, Assignment{StartedAt: maintenanceTime(i), DistanceM: new(15000.)})
	}
	rows[5].DistanceM = new(25000.)
	index := maintenanceIndex(t, rows...)
	wax := ServiceWork{TaskIDs: []string{task.ID}}
	events := []ServiceEvent{
		{ID: "earlier", At: maintenanceTime(7), Target: task.Target, ServiceWork: wax},
		{ID: "older", At: maintenanceTime(2), Target: task.Target, ServiceWork: wax},
		{ID: "later", At: maintenanceTime(7), Target: task.Target, ServiceWork: wax},
		{ID: "log", At: maintenanceTime(8), Target: task.Target},
	}
	for _, tc := range []struct {
		hour           int
		entries        []ServiceEvent
		last           string
		uses, distance float64
		state          DueState
	}{
		{6, nil, "", 6, 100000, Due},
		{8, events, "later", 0, 0, Current},
		{8, events[:2], "earlier", 0, 0, Current},
		{8, events[1:2], "older", 5, 85000, Current},
		{6, events, "older", 5, 85000, Current},
	} {
		got, err := evaluateTasks(t, index, Projection{}, maintenanceTime(tc.hour), []MaintenanceTask{task, other}, tc.entries...)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].State != tc.state || got[0].LastServiceID != tc.last || got[0].Conditions[0].Value != tc.uses || got[0].Conditions[1].Value != tc.distance || got[1].State != Due || got[1].Conditions[0].State != Due || got[1].Conditions[1].State != Due {
			t.Fatalf("%+v => %+v", tc, got)
		}
	}
}

func TestMaintenanceWarningThresholds(t *testing.T) {
	task := maintenanceTask()
	for _, tc := range []struct {
		metric       Metric
		value, limit float64
		lead         int
		percent      *float64
		want         DueState
		unreachable  bool
	}{
		{Uses, 5, 6, 0, nil, Current, true},
		{Uses, 5, 6, 1, nil, DueSoon, false},
		{Uses, 5, 6, 0, new(80.), DueSoon, false},
		{Uses, 6, 6, 0, new(0.), Due, false},
		{Uses, 5, 6, 0, new(0.), Current, false},
		{DistanceM, 0.27, 0.3, 0, nil, DueSoon, false},
		{DistanceM, 89.9999, 100, 0, nil, Current, false},
		{DistanceM, 90, 100, 0, nil, DueSoon, false},
		{DistanceM, 90, 100, 0, new(90.001), Current, false},
		{DistanceM, 95, 100, 10, nil, DueSoon, false},
		{DistanceM, 85, 100, 10, new(80.), Current, false},
		{DistanceM, 100.0001, 100, 0, nil, Overdue, false},
		{DistanceM, math.MaxFloat64, math.SmallestNonzeroFloat64, 0, nil, Overdue, false},
	} {
		task.Conditions = []MaintenanceCondition{{Metric: tc.metric, Limit: tc.limit, Lead: tc.lead}}
		task.WarningPercent = tc.percent
		rows := []Assignment{{StartedAt: maintenanceTime(1), DistanceM: &tc.value}}
		if tc.metric == Uses {
			for len(rows) < int(tc.value) {
				rows = append(rows, rows[0])
			}
		}
		got, err := evaluateTasks(t, maintenanceIndex(t, rows...), Projection{}, maintenanceTime(2), []MaintenanceTask{task})
		if err != nil || got[0].State != tc.want || got[0].Conditions[0].UnreachableWarning != tc.unreachable {
			t.Errorf("%+v => %+v %v", tc, got, err)
		}
	}
}

func TestMaintenanceEveryMetricAndCalendar(t *testing.T) {
	task := maintenanceTask()
	task.Conditions = append(task.Conditions,
		MaintenanceCondition{Metric: MovingTimeS, Limit: 10},
		MaintenanceCondition{Metric: ElevationGainM, Limit: 40}, MaintenanceCondition{Metric: ElevationLossM, Limit: 60},
		MaintenanceCondition{Metric: ElapsedDays, Limit: 1})
	row := Assignment{StartedAt: maintenanceTime(1), MovingTimeS: new(int64(11)), ElevationGainM: new(40.), ElevationLossM: new(59.)}
	index := maintenanceIndex(t, row)
	for _, tc := range []struct {
		hour int
		day  DueState
	}{{22, Current}, {23, Due}, {45, Due}, {46, Overdue}} {
		got, err := evaluateTasks(t, index, Projection{}, maintenanceTime(tc.hour), []MaintenanceTask{task})
		if err != nil {
			t.Fatal(err)
		}
		primary := 2
		if tc.day == Overdue {
			primary = 5
		}
		if got[0].State != Overdue || got[0].Primary != primary {
			t.Fatalf("%+v", got)
		}
		for i, state := range []DueState{Current, Unclear, Overdue, Due, DueSoon, tc.day} {
			if got[0].Conditions[i].State != state {
				t.Fatalf("hour %d index %d expected %s: %+v", tc.hour, i, state, got)
			}
		}
		if !got[0].Conditions[5].DueAt.Equal(maintenanceTime(23)) {
			t.Fatal(got)
		}
	}
}

// The limit fits the calendar when the task is set up. Counted from a later
// service it ends past year 9999, which must not hide the other tasks.
func TestMaintenanceDeadlinePastTheCalendar(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	far, other := maintenanceTask(), maintenanceTask()
	limit := float64(CalendarDays(far.Start, time.Date(9999, 12, 31, 0, 0, 0, 0, zone), zone))
	far.Conditions = []MaintenanceCondition{{Metric: ElapsedDays, Limit: limit}, {Metric: Uses, Limit: 6}}
	other.ID = "check"
	service := ServiceEvent{ID: "done", Target: far.Target, At: maintenanceTime(48), TaskIDs: []string{far.ID}}
	before, err := evaluateTasks(t, maintenanceIndex(t), Projection{}, maintenanceTime(24), []MaintenanceTask{far, other})
	if err != nil || before[0].DueAt.Year() != 9999 {
		t.Fatalf("before the service %+v: %v", before, err)
	}
	got, err := evaluateTasks(t, maintenanceIndex(t), Projection{}, maintenanceTime(96), []MaintenanceTask{far, other}, service)
	if err != nil || len(got) != 2 {
		t.Fatalf("after the service %+v: %v", got, err)
	}
	if s := got[0]; s.ID != far.ID || !s.DueAt.IsZero() || !s.Conditions[0].DueAt.IsZero() || s.State != Current || s.Conditions[0].Value != 2 || s.Conditions[0].Remaining != limit-2 {
		t.Fatalf("after the service %+v", s)
	}
	far.Conditions[0].Limit++
	if _, err := evaluateTasks(t, maintenanceIndex(t), Projection{}, maintenanceTime(24), []MaintenanceTask{far}); err == nil {
		t.Fatal("a new limit past the calendar accepted")
	}
}

func TestMaintenanceOneOff(t *testing.T) {
	dated := maintenanceTask()
	dated.OneOff = true
	dated.Date = "2026-03-29"
	dated.LeadDays = 1
	dated.Conditions = nil
	once := maintenanceTask()
	once.ID = "initial"
	once.OneOff = true
	for _, tc := range []struct {
		hour  int
		state DueState
	}{{0, DueSoon}, {23, Due}, {46, Overdue}, {47, Completed}} {
		got, err := evaluateTasks(t, UsageIndex{}, Projection{}, maintenanceTime(tc.hour), []MaintenanceTask{dated, once},
			ServiceEvent{ID: "waxed", TaskIDs: []string{dated.ID}, Target: dated.Target, At: maintenanceTime(47)},
			ServiceEvent{ID: "done", TaskIDs: []string{once.ID}, Target: once.Target, At: maintenanceTime(47)})
		if err != nil || got[0].State != tc.state || (got[1].State == Completed) != (tc.hour == 47) {
			t.Fatalf("%+v %v", got, err)
		}
	}
}

func TestMaintenanceOpeningMinimum(t *testing.T) {
	task := maintenanceTask()
	opening := Opening{Target: task.Target, At: maintenanceTime(3), Value: 500000, Source: "manual"}
	for _, tc := range []struct {
		before, limit, minimum           float64
		confirmed, provisional, conflict bool
		want                             DueState
	}{
		{0, 50000, 60000, false, false, false, Overdue},
		{0, 100000, 60000, false, false, false, Unclear},
		{25000, 100000, 95000, true, false, false, DueSoon},
		{40000, 100000, 100000, true, false, true, Due},
		{0, 50000, 0, false, true, false, Unclear},
	} {
		task.Conditions[1].Limit = tc.limit
		p := Projection{Openings: map[Target]map[Metric]Opening{task.Target: {DistanceM: opening}}}
		if tc.confirmed {
			p.shares = map[shareKey]map[Metric]float64{{task.Target, task.Start}: {DistanceM: 35000}}
		}
		index := maintenanceIndex(t, Assignment{StartedAt: maintenanceTime(1), DistanceM: &tc.before}, Assignment{StartedAt: maintenanceTime(4), DistanceM: new(60000.), Provisional: tc.provisional})
		got, err := evaluateTasks(t, index, p, maintenanceTime(5), []MaintenanceTask{task})
		if err != nil {
			t.Fatal(err)
		}
		c := got[0].Conditions[1]
		if got[0].State != tc.want || c.Minimum != tc.minimum || c.Conflict != tc.conflict || c.Provisional != tc.provisional {
			t.Fatalf("%+v => %+v", tc, got)
		}
	}
}

func TestMaintenanceValidation(t *testing.T) {
	for _, mutate := range []func(*MaintenanceTask){
		func(a *MaintenanceTask) { a.Target.Kind = "user" }, func(a *MaintenanceTask) { a.Target.ID = "" }, func(a *MaintenanceTask) { a.Start = time.Time{} },
		func(a *MaintenanceTask) { a.Conditions = nil }, func(a *MaintenanceTask) { a.Conditions[0].Metric = "other" },
		func(a *MaintenanceTask) { a.Conditions[0].Limit = 1.5 }, func(a *MaintenanceTask) { a.Conditions[0].Limit = 0 },
		func(a *MaintenanceTask) { a.Conditions[0].Lead = 6 }, func(a *MaintenanceTask) { a.Conditions[1].Lead = 100000 }, func(a *MaintenanceTask) { a.Conditions[1].Lead = -1 },
		func(a *MaintenanceTask) { a.WarningPercent = new(100.) }, func(a *MaintenanceTask) { a.WarningPercent = new(-1.) },
		func(a *MaintenanceTask) { a.Date = "2026-03-29" }, func(a *MaintenanceTask) { a.Zone = "Local" },
	} {
		task := maintenanceTask()
		mutate(&task)
		if _, err := evaluateTasks(t, UsageIndex{}, Projection{}, maintenanceTime(5), []MaintenanceTask{task}); err == nil {
			t.Errorf("accepted %+v", task)
		}
	}
	task := maintenanceTask()
	wax := ServiceWork{TaskIDs: []string{task.ID}}
	for _, event := range []ServiceEvent{
		{ID: "a", At: maintenanceTime(3), TaskIDs: []string{"absent"}, Target: task.Target},
		{ID: "b", At: maintenanceTime(3), ServiceWork: wax, Target: Target{PartTarget, task.Target.ID}},
		{ID: "c", At: maintenanceTime(-1), ServiceWork: wax, Target: task.Target},
	} {
		if _, err := evaluateTasks(t, UsageIndex{}, Projection{}, maintenanceTime(5), []MaintenanceTask{task}, event); err == nil {
			t.Errorf("accepted %+v", event)
		}
	}
}

// Rotations follow the same rule as tasks, whatever flags they expose.
func TestRotationProgressSharesDueRule(t *testing.T) {
	interval := RotationInterval{Metric: DistanceM, Limit: 100}
	for _, tc := range []struct {
		minimum  float64
		complete bool
		want     DueState
	}{{99, true, Current}, {99, false, Unclear}, {100, true, Due}, {100, false, Due}, {101, false, Overdue}} {
		usage := RotationUsage{Minimum: tc.minimum, Complete: tc.complete}
		p := rotationProgress(interval, usage, true, false)
		task := MaintenanceCondition{Metric: DistanceM, Limit: 100}.due(tc.minimum, tc.complete, 0)
		if p.State != tc.want || task != tc.want || p.Due != (tc.want == Due || tc.want == Overdue) || p.Unclear != (tc.want == Unclear) {
			t.Fatalf("%v complete=%v: rotation %+v, task %s, want %s", tc.minimum, tc.complete, p, task, tc.want)
		}
		if paused := rotationProgress(interval, usage, true, true); paused.Due || paused.Unclear {
			t.Fatalf("paused rotation raises a reminder: %+v", paused)
		}
	}
}
