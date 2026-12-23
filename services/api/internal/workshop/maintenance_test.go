package workshop

import (
	"fmt"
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
