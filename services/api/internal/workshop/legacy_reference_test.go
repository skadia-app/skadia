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

func TestRemapAssemblyServiceReferences(t *testing.T) {
	resolve := func(kind, id string) (string, error) { return kind + "-" + id, nil }
	choices := []ConversionChoice{
		{Source: LegacyReference{legacyEvent, "log"}, Target: LegacyReference{operationRecord, "work:part"}},
		{Source: LegacyReference{operationRecord, "service"}, Target: LegacyReference{operationRecord, "point"}},
	}
	r := remapper{resolve: resolve}
	r.choices(choices)
	if r.err != nil || choices[0].Source.ID != "gear_service_events-log" || choices[0].Target.ID != "work:part-part" ||
		choices[1].Source.ID != "service" || choices[1].Target.ID != "point" {
		t.Fatalf("mapped choices %+v: %v", choices, r.err)
	}
	for _, bad := range []string{":part", "work:", "work:part:extra"} {
		r := remapper{resolve: resolve}
		r.service(&bad)
		if r.err == nil {
			t.Errorf("accepted malformed assembly reference %q", bad)
		}
	}
}
