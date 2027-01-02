package workshop

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/gear"
)

// The editor reads the same examples in intervalTransfer.test.ts.
func TestIntervalTransferExamples(t *testing.T) {
	raw, err := os.ReadFile("testdata/interval_transfer.json")
	if err != nil {
		t.Fatal(err)
	}
	var examples struct {
		Parts []struct {
			Name, Old, New string
			Lifetime       map[Metric]float64
			Tasks, Series  int
			TakesOver      bool
		}
		Tasks []struct {
			Name      string
			Task      ServiceTask
			Recurring bool
		}
	}
	if err := json.Unmarshal(raw, &examples); err != nil || len(examples.Parts) == 0 || len(examples.Tasks) == 0 {
		t.Fatalf("examples: %v", err)
	}
	r := gear.Schema.WorkshopCatalog()
	for _, x := range examples.Parts {
		old := AssemblyDefinition{Target: Target{PartTarget, "old"}, TypeKey: x.Old}
		part := newPart(x.New)
		// What belongs to the old part never counts as a record of the new one.
		l := ServiceLedger{Tasks: []ServiceTask{{Target: old.Target}}, Series: []ServiceSeries{{Target: old.Target}}}
		for range x.Tasks {
			l.Tasks = append(l.Tasks, ServiceTask{Target: part.Target})
		}
		for range x.Series {
			l.Series = append(l.Series, ServiceSeries{Target: part.Target})
		}
		lifetime := map[Metric]Counter{}
		for metric, value := range x.Lifetime {
			lifetime[metric] = Counter{Value: value}
		}
		if got := l.TakesOverIntervals(r, old, part, lifetime); got != x.TakesOver {
			t.Errorf("%s: takes over = %v", x.Name, got)
		}
	}
	for _, x := range examples.Tasks {
		if got := x.Task.Recurring(); got != x.Recurring {
			t.Errorf("%s: recurring = %v", x.Name, got)
		}
	}
}

func TestContinuedInterval(t *testing.T) {
	warn := 80.0
	task := ServiceTask{Key: "wax", Name: "Wax", UnknownStart: true, Start: day(1), Zone: "UTC", WarningPercent: &warn, Conditions: []MaintenanceCondition{{Metric: DistanceM, Limit: 300000}}}
	got := task.Continue(day(5), "Europe/Paris")
	if !got.Start.Equal(day(5)) || got.Zone != "Europe/Paris" || got.UnknownStart || !got.StartStated || got.Key != "wax" || got.Name != "Wax" || got.WarningPercent != &warn || len(got.Conditions) != 1 {
		t.Fatalf("%+v", got)
	}
	// Days count from the installation too, although the part was mounted before.
	taken := ServiceTask{Target: Target{PartTarget, "new"}, Start: got.Start, StartStated: got.StartStated}
	if since := taken.calendarStart(day(1)); !since.Equal(day(5)) {
		t.Fatalf("days count from %v", since)
	}
}
