package gear

import (
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// Brake pad wear depends mostly on descent and conditions, so a usage
// interval would only produce a misleading forecast. Pads are inspected
// instead; a user may still set an interval of their own.
func TestBrakePadsHaveNoDefaultUsageInterval(t *testing.T) {
	r := Schema.WorkshopCatalog()
	check := func(where string, tasks []catalog.TaskDefault) {
		for _, task := range tasks {
			for _, c := range task.Conditions {
				if c.Metric != "elapsed_days" {
					t.Errorf("%s: task %q has a usage interval on %s", where, task.Key, c.Metric)
				}
			}
		}
	}
	pads := 0
	for key := range r.ComponentTypes {
		if !strings.Contains(key, "brake_pad") {
			continue
		}
		pads++
		if part, ok := r.Part(key); ok {
			check(key, part.Tasks)
		}
	}
	for key, template := range r.Templates {
		for _, slot := range template.Slots {
			if !strings.Contains(slot.ComponentType, "brake_pad") {
				continue
			}
			part, _ := r.Part(slot.ComponentType)
			check(key+"/"+slot.Key, slot.Defaults(part).Tasks)
		}
	}
	if pads < 3 {
		t.Fatalf("expected the brake pad types, found %d", pads)
	}
}

// Rim tape is suggested for disposal when removed; other parts, the tyre
// and tube included, are stored by default.
func TestRimTapeRemovalDefault(t *testing.T) {
	r := Schema.WorkshopCatalog()
	tape, ok := r.Part("bike.rim_tape")
	if !ok || tape.RemovalDefault != catalog.RemovalRetire || tape.Behavior != "reusable" {
		t.Fatalf("rim tape %+v", tape)
	}
	for _, key := range []string{"bike.tire", "bike.tube", "bike.chain", "bike.tubeless_sealant"} {
		if p, _ := r.Part(key); p.RemovalDefault != "" {
			t.Errorf("%s removal default %q", key, p.RemovalDefault)
		}
	}
}
