package workshop

import "testing"

func TestLegacyIDRoundTrip(t *testing.T) {
	for id, want := range map[string]LegacyReference{
		"legacy:check":                 {legacyInterval, "check"},
		"legacy:gear:bike":             {"gear", "bike"},
		"legacy:gear_components:chain": {"gear_components", "chain"},
		"legacy:gear_service_events:e": {legacyEvent, "e"},
	} {
		ref, err := ParseLegacyID(id)
		if err != nil || ref == nil || *ref != want || ref.JournalID() != id {
			t.Errorf("%s: %+v, %v", id, ref, err)
		}
	}
	for _, id := range []string{"legacy:", "legacy:gear:", "legacy:unknown:x", "legacy:gear:a:b"} {
		if ref, err := ParseLegacyID(id); err == nil {
			t.Errorf("%s: accepted as %+v", id, ref)
		}
	}
	if ref, err := ParseLegacyID("native"); ref != nil || err != nil {
		t.Errorf("native identity: %+v, %v", ref, err)
	}
}

// A task field cannot name a cost posting, nor a posting field a task.
func TestLegacyIDRemapKeepsDomainsApart(t *testing.T) {
	resolve := func(kind, id string) (string, error) { return "new-" + id, nil }
	event := ServiceChange{Event: &ServiceWork{TaskIDs: []string{"legacy:gear:bike"}}}
	if err := event.Remap(resolve); err == nil {
		t.Error("posting accepted as a task")
	}
	cost := CostChange{Decision: &CostDecision{PostingID: "legacy:check"}}
	if err := cost.Remap(resolve); err == nil {
		t.Error("task accepted as a posting")
	}
}
