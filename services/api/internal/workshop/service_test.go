package workshop

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"
)

func serviceAt(h int) time.Time { return time.Date(2026, 1, 1, h, 0, 0, 0, time.UTC) }

func serviceOp(t *testing.T, seq int, id string, target Target, h int, s ServiceChange, prev string) Operation {
	t.Helper()
	data, err := json.Marshal(map[string]ServiceChange{"service": s})
	if err != nil {
		t.Fatal(err)
	}
	op := Operation{ID: id, Sequence: int64(seq), RequestID: "request", Kind: "service", Source: "manual", At: serviceAt(h), Data: data, Version: 1, Target: target, Supersedes: prev}
	if s == (ServiceChange{}) && prev != "" {
		op.Kind = "cancel"
		op.Data = json.RawMessage("{}")
	}
	return op
}

func replayServices(history []Operation, legacy LegacyServices, takeover time.Time, transfers ...identityTransfer) (ServiceLedger, error) {
	j, err := openJournal(history)
	if err != nil {
		return ServiceLedger{}, err
	}
	return (&careReplay{}).buildServices(j, legacy, takeover, "UTC", nil, transfers)
}

func serviceLedgerFor(t *testing.T, history []Operation, legacy LegacyServices) ServiceLedger {
	t.Helper()
	l, err := replayServices(history, legacy, serviceAt(5))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func serviceViewFor(t *testing.T, l ServiceLedger, p Projection, index UsageIndex) ServiceView {
	t.Helper()
	v, err := l.Evaluate(p, index, serviceAt(10))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestServiceJournalTaskSelectionAndImpact(t *testing.T) {
	gear := Target{GearTarget, "ski"}
	p := Projection{Zone: "UTC"}
	var rows []Assignment
	for i := range 6 {
		rows = append(rows, Assignment{ActivityID: fmt.Sprint(i), GearID: gear.ID, StartedAt: serviceAt(i + 1)})
	}
	uses, err := ResolveUsage(rows, nil)
	if err != nil {
		t.Fatal(err)
	}
	index := NewUsageIndex(uses, time.UTC)
	task := func(seq int, key string) Operation {
		d := TaskDefinition{Key: key, Name: "Check", Zone: "UTC", Start: serviceAt(0), Conditions: []MaintenanceCondition{{Metric: Uses, Limit: 6}}}
		return serviceOp(t, seq, key, gear, 0, ServiceChange{Task: &d}, "")
	}
	history := []Operation{task(1, "wax"), task(2, "inspect"), task(3, "renew"), serviceOp(t, 4, "free", gear, 7, ServiceChange{Event: &ServiceWork{Description: "Check"}}, "")}
	view := func() ServiceView { return serviceViewFor(t, serviceLedgerFor(t, history, LegacyServices{}), p, index) }
	before := view()
	board, err := before.Notices(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	page, err := board.Page(NoticeQuery{Target: &gear, Limit: 1})
	if err != nil || page.Counts.Tasks != 3 || page.Matches != 3 || len(page.Rows) != 1 || page.Rows[0].State != Due {
		t.Fatalf("%+v %v", page, err)
	}
	work := ServiceChange{Event: &ServiceWork{TaskIDs: []string{"wax", "inspect"}}}
	history = append(history, serviceOp(t, 5, "both", gear, 7, work, ""), serviceOp(t, 6, "old", gear, 2, work, ""))
	after := view()
	changes := ServiceChanges(before, after)
	if len(changes) != 1 || changes[0].Target != gear || len(after.ForTarget(gear).Tasks) != 3 {
		t.Fatalf("changes %+v", changes)
	}
	for _, a := range after.Tasks {
		if a.ID == "renew" {
			if a.State != Due || a.LastServiceID != "" {
				t.Fatalf("unselected task reset %+v", a)
			}
		} else if a.State != Current || a.LastServiceID != "both" || a.Conditions[0].Value != 0 {
			t.Fatalf("selected task %+v", a)
		}
	}
	history = append(history, serviceOp(t, 7, "correction", gear, 6, work, "both"))
	l := serviceLedgerFor(t, history, LegacyServices{})
	if l.Events[1].ID != "both" || l.Events[1].OperationID != "correction" || view().Tasks[0].Conditions[0].Value != 1 {
		t.Fatalf("unstable correction %+v", l)
	}
	history = append(history, serviceOp(t, 8, "remove", gear, 9, ServiceChange{}, "correction"))
	if a := view().Tasks[0]; a.LastServiceID != "old" || a.Conditions[0].Value != 5 {
		t.Fatalf("did not reveal older service %+v", a)
	}
}

func TestServiceJournalReadingsFollowOrderAndCorrections(t *testing.T) {
	part := Target{PartTarget, "chain"}
	definition := SeriesDefinition{Key: "elongation", Name: "Stretch", Unit: "custom %", Direction: Increasing, Limit: new(0.5)}
	history := []Operation{serviceOp(t, 1, "series", part, 0, ServiceChange{Series: &definition}, "")}
	point := func(seq int, id string, h int, value float64, prev string) Operation {
		return serviceOp(t, seq, id, part, h, ServiceChange{Point: &ReadingValue{SeriesID: "series", Value: &value}}, prev)
	}
	latest := func() MeasurementStatus {
		l := serviceLedgerFor(t, history, LegacyServices{})
		return serviceViewFor(t, l, Projection{}, UsageIndex{}).ForTarget(part).Measurements[0]
	}
	if got := latest(); got.Latest != nil || got.Warning {
		t.Fatal(got)
	}
	history = append(history, point(2, "zero", 4, 0, ""))
	if got := latest(); got.Latest == nil || got.Latest.Value != 0 || got.Warning {
		t.Fatal(got)
	}
	history = append(history, point(3, "limit", 4, .5, ""), point(4, "past", 2, .2, ""), serviceOp(t, 5, "check", part, 5, ServiceChange{Event: &ServiceWork{Notes: "checked"}}, ""))
	definition.Name = "Wear"
	history = append(history, serviceOp(t, 6, "rename", part, 6, ServiceChange{Series: &definition}, "series"))
	if got := latest(); !got.Warning || got.Latest.ID != "limit" || got.ID != "series" {
		t.Fatal(got)
	}
	history = append(history, point(7, "fixed", 4, .4, "limit"))
	if got := latest(); got.Warning || got.Latest.Value != .4 || got.Latest.ID != "limit" {
		t.Fatal(got)
	}
	history = append(history, serviceOp(t, 8, "remove", part, 8, ServiceChange{}, "fixed"))
	if got := latest(); got.Warning || got.Latest.ID != "zero" {
		t.Fatal(got)
	}
}

func TestServiceJournalRejectsDanglingAndAmbiguousActions(t *testing.T) {
	gear, part := Target{GearTarget, "ski"}, Target{PartTarget, "ski"}
	task := ServiceChange{Task: &TaskDefinition{Name: "Wax", Key: "wax", Zone: "UTC", Start: serviceAt(2), Conditions: []MaintenanceCondition{{Metric: Uses, Limit: 6}}}}
	series := ServiceChange{Series: &SeriesDefinition{Name: "Wear", Key: "wear", Unit: "mm", Direction: Decreasing}}
	point := ServiceChange{Point: &ReadingValue{SeriesID: "series", Value: new(0.)}}
	work := ServiceChange{Event: &ServiceWork{TaskIDs: []string{"task"}}}
	base := []Operation{serviceOp(t, 1, "task", gear, 2, task, ""), serviceOp(t, 2, "series", gear, 3, series, ""), serviceOp(t, 3, "event", gear, 4, work, ""), serviceOp(t, 4, "point", gear, 4, point, "")}
	serviceLedgerFor(t, base, LegacyServices{})
	for _, tc := range []struct {
		name   string
		target Target
		change ServiceChange
		prev   string
	}{
		{"task on another target", part, work, ""},
		{"point on another target", part, point, ""},
		{"service before start", gear, work, ""},
		{"duplicate task key", gear, task, ""},
		{"duplicate series key", gear, series, ""},
		{"missing reading", gear, ServiceChange{Point: &ReadingValue{SeriesID: "series"}}, ""},
		{"task still referenced", gear, ServiceChange{}, "task"},
		{"series still referenced", gear, ServiceChange{}, "series"},
		{"mixed effects", gear, ServiceChange{Event: work.Event, Point: point.Point}, ""},
		{"duplicate selection", gear, ServiceChange{Event: &ServiceWork{TaskIDs: []string{"task", "task"}}}, ""},
		{"cross kind", gear, work, "point"},
		{"reinterpret readings", gear, ServiceChange{Series: &SeriesDefinition{Name: "Wear", Key: "wear", Unit: "cm", Direction: Decreasing}}, "series"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := 5
			if tc.name == "service before start" {
				h = 1
			}
			ops := append(slices.Clone(base), serviceOp(t, 5, "invalid", tc.target, h, tc.change, tc.prev))
			if _, err := replayServices(ops, LegacyServices{}, time.Time{}); err == nil {
				t.Fatal("invalid action accepted")
			}
		})
	}
	valid := append(base, serviceOp(t, 5, "remove", gear, 5, ServiceChange{}, "series"), serviceOp(t, 6, "remove-point", gear, 5, ServiceChange{}, "point"))
	serviceLedgerFor(t, valid, LegacyServices{})
}

func TestServiceLegacyReplayKeepsLowerBoundsAndRestoresHistory(t *testing.T) {
	part := Target{PartTarget, "chain"}
	legacy := LegacyServices{Zone: "Europe/Berlin",
		Intervals: []LegacyServiceInterval{
			{ID: "check", PartID: part.ID, Name: "Check", Metric: DistanceM, Limit: 100000, Recurring: new(true), LastServiceAt: serviceAt(3), LastValue: new(500000.)},
			{ID: "date", PartID: part.ID, Name: "Inspect", Metric: ElapsedDays, Limit: 14, Recurring: new(true)},
			{ID: "finished", PartID: part.ID, Name: "Initial", Metric: Uses, Limit: 1, Recurring: new(false), LastServiceAt: serviceAt(2)},
		},
		Events: []LegacyServiceEvent{{ID: "event", PartID: part.ID, IntervalID: "check", At: serviceAt(3), MetricSnapshot: json.RawMessage(`{"distance_m":500000}`)}},
	}
	p := Projection{Zone: "UTC", Openings: map[Target]map[Metric]Opening{part: {DistanceM: {Target: part, At: serviceAt(5), Value: 500000, Source: "legacy"}}}}
	l := serviceLedgerFor(t, nil, legacy)
	if l.Tasks[0].Zone != legacy.Zone || l.Tasks[0].ID != "legacy:check" || l.Events[0].ID != "event" {
		t.Fatal(l)
	}
	evaluate := func(before float64) ServiceView {
		uses, err := ResolveUsage([]Assignment{
			{ActivityID: "old", GearID: "bike", StartedAt: serviceAt(4), DistanceM: &before},
			{ActivityID: "ride", GearID: "bike", StartedAt: serviceAt(6), DistanceM: new(60000.)},
		}, []Span{{GearID: "bike", PartID: part.ID, Start: serviceAt(1)}})
		if err != nil {
			t.Fatal(err)
		}
		return serviceViewFor(t, l, p, NewUsageIndex(uses, time.UTC))
	}
	v := evaluate(0)
	if a := v.Tasks[0]; a.State != Unclear || a.Conditions[0].Minimum != 60000 || a.LastServiceID != "event" {
		t.Fatal(a)
	}
	if a := v.Tasks[1]; a.State != Unclear || !a.DueAt.IsZero() || a.Conditions[0].Complete {
		t.Fatal(a)
	}
	if a := v.Tasks[2]; a.State != Completed || a.LastServiceID != "" {
		t.Fatal(a)
	}
	p.shares = map[shareKey]map[Metric]float64{{part, serviceAt(3)}: {DistanceM: 35000}}
	if a := evaluate(25000).Tasks[0]; a.State != DueSoon || a.Conditions[0].Value != 95000 || !a.Conditions[0].Complete {
		t.Fatal(a)
	}
	if a := evaluate(40000).Tasks[0]; a.State != Due || a.Conditions[0].Minimum != 100000 || !a.Conditions[0].Conflict {
		t.Fatal(a)
	}
	ref := &LegacyReference{Kind: legacyEvent, ID: "event"}
	history := []Operation{serviceOp(t, 1, "delete", part, 9, ServiceChange{Legacy: ref}, "")}
	l = serviceLedgerFor(t, history, legacy)
	if a := evaluate(25000).Tasks[0]; a.State != Unclear || !a.Since.Equal(serviceAt(5)) || a.LastServiceID != "" {
		t.Fatal(a)
	}
	change := ServiceChange{Legacy: ref, Event: &ServiceWork{TaskIDs: []string{"legacy:check"}, Notes: "event"}}
	history = append(history, serviceOp(t, 2, "replace", part, 6, change, "delete"))
	l = serviceLedgerFor(t, history, legacy)
	if a := evaluate(25000).Tasks[0]; a.State != Current || a.LastServiceID != "event" || a.Conditions[0].Value != 60000 {
		t.Fatal(a)
	}
	change.Event.TaskIDs = append(change.Event.TaskIDs, "native")
	if err := change.Remap(func(kind, id string) (string, error) { return kind + "-" + id, nil }); err != nil {
		t.Fatal(err)
	}
	if ref.ID != "gear_service_events-event" || change.Event.TaskIDs[0] != "legacy:gear_service_intervals-check" || change.Event.TaskIDs[1] != "native" || change.Event.Notes != "event" {
		t.Fatal(change)
	}
}

// An unproven interval start neither hides a reminder the account already had
// nor turns it into a proven due date.
func TestServiceKeepsRemindersFromBeforeTakeover(t *testing.T) {
	part := Target{PartTarget, "chain"}
	legacy := LegacyServices{Zone: "UTC", Intervals: []LegacyServiceInterval{
		{ID: "worn", PartID: part.ID, Name: "Change", Metric: DistanceM, Limit: 100000, Recurring: new(true)},
		{ID: "serviced", PartID: part.ID, Name: "Wax", Metric: DistanceM, Limit: 100000, Recurring: new(true), LastValue: new(30000.)},
		{ID: "fresh", PartID: part.ID, Name: "Clean", Metric: DistanceM, Limit: 900000, Recurring: new(true)},
		{ID: "yearly", PartID: part.ID, Name: "Inspect", Metric: ElapsedDays, Limit: 30, Recurring: new(true)},
	}}
	item := LegacyItem{Target: part, InstalledAt: serviceAt(1).AddDate(0, 0, -40), Values: map[Metric]*float64{DistanceM: new(120000.)}}
	p := Projection{Zone: "UTC", Legacy: &Takeover{At: serviceAt(5), Evidence: LegacyEvidence{Services: legacy, Items: []LegacyItem{item}}}}
	uses, err := ResolveUsage([]Assignment{{ActivityID: "ride", GearID: "bike", StartedAt: serviceAt(6), DistanceM: new(4000.)}},
		[]Span{{GearID: "bike", PartID: part.ID, Start: serviceAt(5)}})
	if err != nil {
		t.Fatal(err)
	}
	evaluate := func(history ...Operation) []TaskStatus {
		return serviceViewFor(t, serviceLedgerFor(t, history, legacy), p, NewUsageIndex(uses, time.UTC)).Tasks
	}
	for i, want := range []ReportedUsage{{124000, Overdue}, {94000, DueSoon}, {}, {40, Overdue}} {
		a := evaluate()[i]
		if a.State != Unclear || a.Reported != want.State || !a.DueAt.IsZero() {
			t.Fatalf("%s: %+v", a.ID, a)
		}
		if got := a.Conditions[0].Reported; want.State == "" && got != nil || want.State != "" && (got == nil || *got != want) {
			t.Fatalf("%s: reported %+v, want %+v", a.ID, got, want)
		}
	}
	// Recorded work and a confirmed start both settle the question.
	work := serviceOp(t, 1, "work", part, 7, ServiceChange{Event: &ServiceWork{TaskIDs: []string{"legacy:worn"}}}, "")
	if a := evaluate(work)[0]; a.State != Current || a.Reported != "" {
		t.Fatalf("after work: %+v", a)
	}
	definition := TaskDefinition{Name: "Renamed", Zone: "UTC", Start: serviceAt(5), Conditions: []MaintenanceCondition{{Metric: DistanceM, Limit: 100000}}}
	replace := func(d TaskDefinition) Operation {
		return serviceOp(t, 1, "rename", part, 7, ServiceChange{Task: &d, Legacy: &LegacyReference{Kind: legacyInterval, ID: "worn"}}, "")
	}
	if a := evaluate(replace(definition))[0]; a.State != Current || a.Reported != "" {
		t.Fatalf("confirmed start: %+v", a)
	}
	definition.UnknownStart = true
	if a := evaluate(replace(definition))[0]; a.State != Unclear || a.Reported != Overdue {
		t.Fatalf("renamed with an unknown start: %+v", a)
	}
	if a := evaluate(replace(definition), serviceOp(t, 2, "work", part, 7, ServiceChange{Event: &ServiceWork{TaskIDs: []string{"legacy:worn"}}}, ""))[0]; a.State != Current || !a.Since.Equal(serviceAt(7)) {
		t.Fatalf("renamed and serviced: %+v", a)
	}
	native := serviceOp(t, 1, "native", part, 7, ServiceChange{Task: &definition}, "")
	if _, err := replayServices([]Operation{native}, LegacyServices{}, serviceAt(5)); err == nil {
		t.Fatal("new task without a start accepted")
	}
}

func TestServiceLegacyIrregularIntervalsRetainEvidence(t *testing.T) {
	legacy := LegacyServices{Zone: "UTC", Intervals: []LegacyServiceInterval{
		{ID: "fraction", PartID: "chain", Name: "Check", Metric: Uses, Limit: 1.5, Recurring: new(true)},
		{ID: "single", PartID: "chain", Name: "Change", Metric: Uses, Limit: 5, Recurring: new(false)},
	}, Events: []LegacyServiceEvent{
		{ID: "initial", PartID: "chain", IntervalID: "single", At: serviceAt(1)},
		{ID: "repeat", PartID: "chain", IntervalID: "single", At: serviceAt(3)},
	}}
	l := serviceLedgerFor(t, nil, legacy)
	if len(l.Conflicts) != 2 || len(l.Events) != 2 || !l.Tasks[0].InvalidDefinition {
		t.Fatalf("unreported incomplete evidence %+v", l)
	}
	v := serviceViewFor(t, l, Projection{}, UsageIndex{})
	if len(v.Tasks) != 1 || v.Tasks[0].State != Completed {
		t.Fatalf("irregular intervals %+v", v)
	}
}

// A part can be in use before its task was set up, as when it was entered
// later or mounted in retrospect.
func TestCalendarIntervalBeginsAtFirstMounting(t *testing.T) {
	part := Target{PartTarget, "pads"}
	day := func(d int) time.Time { return time.Date(2026, 1, d, 12, 0, 0, 0, time.UTC) }
	p := Projection{Zone: "UTC"}
	mounted := func(d int) {
		p.Timeline = Timeline{Direct: []DirectSpan{{PartID: "pads", GearID: "bike", Start: day(d)}}}
	}
	for _, tc := range []struct {
		name  string
		edit  func(*TaskDefinition)
		mount int
		work  int
		want  int
	}{
		{"mounted before the task", nil, 5, 0, 5},
		{"mounted after the task", nil, 25, 0, 20},
		{"never mounted", nil, 0, 0, 20},
		{"start named by the user", func(d *TaskDefinition) { d.StartStated = true }, 5, 0, 20},
		{"one-off", func(d *TaskDefinition) { d.OneOff = true }, 5, 0, 20},
		{"work recorded", nil, 5, 22, 22},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := TaskDefinition{Name: "Check", Zone: "UTC", Start: day(20), Conditions: []MaintenanceCondition{{Metric: ElapsedDays, Limit: 90}, {Metric: Uses, Limit: 5}}}
			if tc.edit != nil {
				tc.edit(&d)
			}
			p.Timeline = Timeline{}
			if tc.mount != 0 {
				mounted(tc.mount)
			}
			history := []Operation{serviceOp(t, 1, "check", part, 0, ServiceChange{Task: &d}, "")}
			if tc.work != 0 {
				op := serviceOp(t, 2, "done", part, 0, ServiceChange{Event: &ServiceWork{TaskIDs: []string{"check"}}}, "")
				op.At = day(tc.work)
				history = append(history, op)
			}
			v, err := serviceLedgerFor(t, history, LegacyServices{}).Evaluate(p, UsageIndex{}, day(28))
			if err != nil {
				t.Fatal(err)
			}
			c := v.Tasks[0].Conditions[0]
			due := time.Date(2026, 1, tc.want+90, 0, 0, 0, 0, time.UTC)
			if !c.Since.Equal(day(tc.want)) || c.Value != float64(28-tc.want) || !c.DueAt.Equal(due) || !v.Tasks[0].DueAt.Equal(due) {
				t.Fatalf("%+v, want start %s and due %s", c, day(tc.want), due)
			}
			if uses := v.Tasks[0].Conditions[1]; !uses.Since.IsZero() {
				t.Fatalf("usage condition names a calendar start: %+v", uses)
			}
		})
	}
}

func TestServiceRenameKeepsImportedCompletion(t *testing.T) {
	part := Target{PartTarget, "chain"}
	legacy := LegacyServices{Intervals: []LegacyServiceInterval{
		{ID: "initial", PartID: part.ID, Name: "Initial", Metric: Uses, Limit: 5, Recurring: new(false), LastServiceAt: serviceAt(2)},
	}}
	task := serviceLedgerFor(t, nil, legacy).Tasks[0]
	definition := task.Definition()
	definition.Name = "Initial inspection"
	rename := serviceOp(t, 1, "rename", part, 6, ServiceChange{Task: &definition, Legacy: task.Source()}, "")
	view := func(history ...Operation) TaskStatus {
		l := serviceLedgerFor(t, history, legacy)
		return serviceViewFor(t, l, Projection{Zone: "UTC"}, NewUsageIndex(nil, time.UTC)).Tasks[0]
	}
	if a := view(rename); a.State != Completed || a.LastServiceID != "" || !a.Since.Equal(task.Start) {
		t.Errorf("renamed task lost its completion: %+v", a)
	}

	// Older clients could record work after the rename. Its history must still replay.
	work := serviceOp(t, 2, "work", part, 7, ServiceChange{Event: &ServiceWork{TaskIDs: []string{task.ID}}}, "")
	if a := view(rename, work); a.State != Completed || a.LastServiceID != work.ID {
		t.Fatalf("recorded completion lost: %+v", a)
	}
	cancel := serviceOp(t, 3, "cancel", part, 8, ServiceChange{}, work.ID)
	if a := view(rename, work, cancel); a.State != Completed || a.LastServiceID != "" {
		t.Fatalf("cancelling later work lost the original completion: %+v", a)
	}
}

func TestServiceRenameDoesNotPinCancelledWork(t *testing.T) {
	part := Target{PartTarget, "chain"}
	legacy := LegacyServices{Intervals: []LegacyServiceInterval{
		{ID: "check", PartID: part.ID, Name: "Check", Metric: Uses, Limit: 5, Recurring: new(true)},
	}}
	task := serviceLedgerFor(t, nil, legacy).Tasks[0]
	work := serviceOp(t, 1, "work", part, 7, ServiceChange{Event: &ServiceWork{TaskIDs: []string{task.ID}}}, "")
	done := serviceLedgerFor(t, []Operation{work}, legacy).Tasks[0]
	if done.StartStated || done.UnknownStart || !done.Start.Equal(work.At) {
		t.Errorf("expected a start derived from work: %+v", done)
	}
	d := done.Definition()
	d.Name = "Inspect"
	edit := func(seq int, prev string) Operation {
		return serviceOp(t, seq, fmt.Sprint(seq), part, 8, ServiceChange{Task: &d, Legacy: task.Source()}, prev)
	}
	rename := edit(2, "")
	renamed := serviceLedgerFor(t, []Operation{work, rename}, legacy).Tasks[0]
	if renamed.StartStated || renamed.UnknownStart || !renamed.Start.Equal(work.At) {
		t.Errorf("rename changed start provenance: %+v", renamed)
	}
	cancel := serviceOp(t, 4, "cancel", part, 9, ServiceChange{}, work.ID)
	view := func(history ...Operation) TaskStatus {
		l := serviceLedgerFor(t, history, legacy)
		return serviceViewFor(t, l, Projection{Zone: "UTC"}, NewUsageIndex(nil, time.UTC)).Tasks[0]
	}
	if a := view(work, rename, cancel); a.State != Unclear || !a.Since.Equal(task.Start) || a.LastServiceID != "" {
		t.Errorf("cancelled work still defines the interval: %+v", a)
	}
	// The same instant, deliberately chosen as the start, survives cancellation.
	d.Start, d.StartStated, d.UnknownStart = work.At, true, false
	if a := view(work, rename, edit(3, rename.ID), cancel); a.State != Current || !a.Since.Equal(work.At) {
		t.Fatalf("explicit start lost: %+v", a)
	}
}

func TestServiceReportedUsageFollowsCorrectedStart(t *testing.T) {
	part := Target{PartTarget, "chain"}
	legacy := LegacyServices{Intervals: []LegacyServiceInterval{
		{ID: "change", PartID: part.ID, Name: "Change", Metric: DistanceM, Limit: 100000, Recurring: new(true)},
	}}
	item := LegacyItem{Target: part, Values: map[Metric]*float64{DistanceM: new(120000.)}}
	p := Projection{Zone: "UTC", Legacy: &Takeover{At: serviceAt(5), Evidence: LegacyEvidence{Services: legacy, Items: []LegacyItem{item}}}}
	uses, err := ResolveUsage([]Assignment{
		{ActivityID: "before", GearID: "bike", StartedAt: serviceAt(6), DistanceM: new(30000.)},
		{ActivityID: "gap", GearID: "bike", StartedAt: serviceAt(8)},
	}, []Span{{GearID: "bike", PartID: part.ID, Start: serviceAt(5)}})
	if err != nil {
		t.Fatal(err)
	}
	index := NewUsageIndex(uses, time.UTC)
	task := serviceLedgerFor(t, nil, legacy).Tasks[0]
	check := func(t *testing.T, d TaskDefinition, wantOpen int, minimum float64) {
		t.Helper()
		edit := serviceOp(t, 1, "edit", part, 9, ServiceChange{Task: &d, Legacy: task.Source()}, "")
		v := serviceViewFor(t, serviceLedgerFor(t, []Operation{edit}, legacy), p, index)
		a := v.Tasks[0]
		c := a.Conditions[0]
		if a.State != Unclear || c.MissingReadings != 1 || c.Complete || c.Minimum != minimum {
			t.Fatalf("measurement gap or lower bound lost: %+v", a)
		}
		if wantOpen == 0 && (a.Reported != "" || c.Reported != nil) {
			t.Errorf("reported usage outside interval: %+v (%+v)", a, c.Reported)
		}
		if wantOpen == 1 && (a.Reported != Overdue || c.Reported == nil || c.Reported.Value != 150000) {
			t.Errorf("original reminder lost: %+v", a)
		}
		board, err := v.Notices(nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		page := noticePage(t, board, NoticeQuery{Filter: FilterOpen})
		if page.Matches != wantOpen || page.Counts.Open != wantOpen || page.Counts.Unclear != 1 {
			t.Errorf("open notices: %+v", page)
		}
	}
	d := task.Definition()
	d.Name = "Replace"
	check(t, d, 1, 30000)
	d.UnknownStart, d.StartStated = false, true
	check(t, d, 0, 30000)
	d.Start = serviceAt(7)
	check(t, d, 0, 0)

	// A correction before takeover can retain the original dated interval
	// or select a different start inside the old balance.
	legacy.Intervals[0].LastServiceAt = serviceAt(2)
	d.Start = serviceAt(2)
	check(t, d, 1, 30000)
	d.Start = serviceAt(3)
	check(t, d, 0, 30000)
}

func TestServiceReportedUsageMatchesOriginalWork(t *testing.T) {
	part := Target{PartTarget, "chain"}
	legacy := LegacyServices{
		Intervals: []LegacyServiceInterval{
			{ID: "change", PartID: part.ID, Name: "Change", Metric: DistanceM, Limit: 100000, Recurring: new(true), LastServiceAt: serviceAt(1)},
			{ID: "clean", PartID: part.ID, Name: "Clean", Metric: DistanceM, Limit: 100000, Recurring: new(true)},
		},
		Events: []LegacyServiceEvent{{ID: "work", PartID: part.ID, IntervalID: "change", At: serviceAt(1)}},
	}
	item := LegacyItem{Target: part, Values: map[Metric]*float64{DistanceM: new(120000.)}}
	p := Projection{Zone: "UTC", Legacy: &Takeover{At: serviceAt(5), Evidence: LegacyEvidence{Services: legacy, Items: []LegacyItem{item}}}}
	uses, err := ResolveUsage([]Assignment{{ActivityID: "gap", GearID: "bike", StartedAt: serviceAt(8)}},
		[]Span{{GearID: "bike", PartID: part.ID, Start: serviceAt(5)}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		hour, task int
		want       DueState
	}{
		{"text only", 1, 0, Overdue},
		{"changed date", 4, 0, ""},
		{"at takeover", 5, 0, ""},
		{"different task", 1, 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := LegacyTaskID(legacy.Intervals[tc.task].ID)
			change := ServiceChange{Legacy: &LegacyReference{Kind: legacyEvent, ID: "work"}, Event: &ServiceWork{TaskIDs: []string{id}, Notes: "Checked"}}
			edit := serviceOp(t, 1, "edit", part, tc.hour, change, "")
			l := serviceLedgerFor(t, []Operation{edit}, legacy)
			a := serviceViewFor(t, l, p, NewUsageIndex(uses, time.UTC)).Tasks[tc.task]
			if a.State != Unclear || a.Conditions[0].MissingReadings != 1 || a.Reported != tc.want {
				t.Fatalf("unexpected reminder: %+v", a)
			}
		})
	}
}
