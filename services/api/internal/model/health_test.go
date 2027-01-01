package model

import (
	"testing"
	"time"
)

func TestExportState(t *testing.T) {
	zone := time.FixedZone("", 9*3600)
	state := ExportStateAt(time.Date(2026, 6, 15, 15, 4, 5, 999, time.UTC).In(zone))
	if state != "2026-06-16T00:04:05" {
		t.Errorf("state %q", state)
	}
	for _, s := range []string{state, "2026-06-16"} {
		if _, ok := ValidExportState(s); !ok {
			t.Errorf("%q is not valid", s)
		}
		for day, want := range map[string]bool{"2026-06-15": false, "2026-06-16": true, "2026-06-17": true} {
			if got := RunningInExport(day, s); got != want {
				t.Errorf("%s in the state %s: running %v", day, s, got)
			}
		}
	}
	if RunningInExport("2026-06-16", "") {
		t.Error("a day runs without a state")
	}
}
