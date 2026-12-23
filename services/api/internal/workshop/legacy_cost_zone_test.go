package workshop

import (
	"encoding/json"
	"testing"
	"time"
)

// A legacy booking date stays on its calendar day when the workshop zone
// changes after the takeover.
func TestLegacyCostDateFollowsWorkshopZone(t *testing.T) {
	report, _ := legacyReport(t, LegacyEvidence{Items: []LegacyItem{legacyItem("bike", "", ""), legacyItem("part", "bike", "front")},
		Services: LegacyServices{Zone: "Europe/Berlin"},
		Costs:    []LegacyCost{{Record: LegacyReference{"gear_components", "part"}, PartID: "part", Hundredths: 4000, Currency: "EUR", Date: "2026-03-01"}}})
	data, err := json.Marshal(Effects{Legacy: &report.Takeover, Zone: "Europe/Berlin"})
	if err != nil {
		t.Fatal(err)
	}
	takeover := Operation{Kind: "takeover", ID: "takeover", RequestID: "r", Sequence: 1, Source: "legacy", At: report.At, Version: 1, Target: Target{"account", "me"}, Data: data}
	zone := Operation{Kind: "zone", ID: "zone", RequestID: "r2", Sequence: 2, Source: "manual", At: report.At.Add(time.Hour), Version: 1, Target: Target{"account", "me"}, Data: json.RawMessage(`{"zone":"America/New_York"}`)}
	for _, tc := range []struct {
		history []Operation
		zone    string
	}{{[]Operation{takeover}, "Europe/Berlin"}, {[]Operation{takeover, zone}, "America/New_York"}} {
		p, err := Replay(tc.history)
		if err != nil {
			t.Fatal(err)
		}
		loc, err := time.LoadLocation(tc.zone)
		if err != nil {
			t.Fatal(err)
		}
		posting := p.Costs.active[LegacyReference{"gear_components", "part"}.JournalID()]
		if want := time.Date(2026, 3, 1, 0, 0, 0, 0, loc); !posting.At.Equal(want) {
			t.Fatalf("%s: booking at %v, want %v", tc.zone, posting.At, want)
		}
	}
}
