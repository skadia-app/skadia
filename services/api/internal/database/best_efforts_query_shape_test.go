package database

import (
	"os"
	"strings"
	"testing"
)

func TestBestEffortQueriesShareExclusionRuleAndOrder(t *testing.T) {
	source, err := os.ReadFile("best_efforts.go")
	if err != nil {
		t.Fatalf("read best_efforts.go: %v", err)
	}
	// Compared without spaces and line breaks, so the formatting of a query
	// does not hide a copy.
	compact := strings.Join(strings.Fields(string(source)), "")
	for part, want := range map[string]struct {
		count int
		use   string
	}{
		"FROMpublic.best_effort_exclusionsexc": {1, "bestEffortNotExcludedSQL"},
		"elapsed_time_sASCNULLSLAST":           {1, "bestEffortPerformanceOrderSQL"},
		"num_sessions":                         {2, "bestEffortSingleSportSQL"},
		"(CountingRecords":                     {1, "bestEffortActivityFilterSQL"},
	} {
		if got := strings.Count(compact, part); got != want.count {
			t.Errorf("%q occurs %d times in best_efforts.go, want %d; use %s", part, got, want.count, want.use)
		}
	}
}
