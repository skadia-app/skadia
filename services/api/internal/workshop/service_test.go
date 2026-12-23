package workshop

import (
	"encoding/json"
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
	return buildServices(j, legacy, takeover, "UTC", nil, transfers)
}

func serviceLedgerFor(t *testing.T, history []Operation, legacy LegacyServices) ServiceLedger {
	t.Helper()
	l, err := replayServices(history, legacy, serviceAt(5))
	if err != nil {
		t.Fatal(err)
	}
	return l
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
