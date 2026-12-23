package workshop

import (
	"fmt"
	"testing"
	"time"
)

func counterAt(hour int) time.Time {
	return time.Date(2026, 1, 1, hour, 0, 0, 0, time.UTC)
}

func counterRow(hour int, gear string, metres float64) Assignment {
	return Assignment{ActivityID: fmt.Sprint(hour), GearID: gear, StartedAt: counterAt(hour), DistanceM: &metres}
}

func counterIndex(t testing.TB, rows []Assignment, spans ...Span) UsageIndex {
	t.Helper()
	facts, err := ResolveUsage(rows, spans)
	if err != nil {
		t.Fatal(err)
	}
	return NewUsageIndex(facts, time.UTC)
}
