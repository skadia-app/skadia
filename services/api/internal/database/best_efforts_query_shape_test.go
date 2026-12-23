package database

import (
	"os"
	"strings"
	"testing"
)

func TestBestEffortQueriesUseSharedEligibilityPredicate(t *testing.T) {
	source, err := os.ReadFile("best_efforts.go")
	if err != nil {
		t.Fatalf("read best_efforts.go: %v", err)
	}
	const predicateNeedle = "NOT COALESCE(%s.exclude_from_stats, false)"
	if !strings.Contains(string(source), predicateNeedle) {
		t.Fatalf("best_efforts.go must define the shared eligibility predicate format %q", predicateNeedle)
	}
	if got := strings.Count(string(source), "NOT COALESCE(a.exclude_from_stats, false)"); got != 0 {
		t.Fatalf("best-effort queries repeat concrete activity eligibility %d times; use sharedBestEffortActivityEligibilitySQL", got)
	}
}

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
		"FROMpublic.best_effort_exclusionsexc": {1, "bestEffortPoolFilterSQL"},
		"elapsed_time_sASCNULLSLAST":           {1, "bestEffortPerformanceOrderSQL"},
		// The definition, bestEffortPoolFilterSQL and three queries that read
		// activities without their efforts.
		"bestEffortActivityEligibilitySQL(": {5, "bestEffortPoolFilterSQL in queries of best_efforts"},
	} {
		if got := strings.Count(compact, part); got != want.count {
			t.Errorf("%q occurs %d times in best_efforts.go, want %d; use %s", part, got, want.count, want.use)
		}
	}
}
