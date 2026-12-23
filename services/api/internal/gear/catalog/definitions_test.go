package catalog_test

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

func TestSubtypeDefaultsKeepIndependentDefinitions(t *testing.T) {
	base := catalog.PartDefaults{
		Behavior:     "reusable",
		Icon:         "tire",
		Scopes:       []string{"bike"},
		Measurements: []catalog.MeasurementDefault{{Key: "wear", Limit: new(2.0)}, {Key: "pressure"}},
		Tasks:        []catalog.TaskDefault{{Key: "inspect", Conditions: []catalog.TaskCondition{{Metric: "distance_m", Limit: 1000}}}, {Key: "clean"}},
	}
	child := catalog.PartDefaults{
		Measurements: []catalog.MeasurementDefault{{Key: "wear", Limit: new(0.0)}},
		Tasks:        []catalog.TaskDefault{{Key: "inspect", Conditions: []catalog.TaskCondition{{Metric: "distance_m", Limit: 500}}}},
	}
	got := child.Inherit(base)
	if got.Icon != "tire" || len(got.Scopes) != 1 || got.Scopes[0] != "bike" || len(got.Measurements) != 2 || got.Measurements[0].Limit == nil || *got.Measurements[0].Limit != 0 || got.Measurements[1].Key != "pressure" {
		t.Errorf("wrong inherited values %+v", got)
	}
	if len(got.Tasks) != 2 || got.Tasks[0].Conditions[0].Limit != 500 || got.Tasks[1].Key != "clean" || base.Tasks[0].Conditions[0].Limit != 1000 {
		t.Errorf("wrong task inheritance %+v", got.Tasks)
	}
}

func TestUnknownTemplateInputCannotOverrideExclusion(t *testing.T) {
	s := catalog.WorkshopSlot{When: []catalog.SlotCondition{
		{Ref: "a", Values: []string{"x"}, OptionalValues: []string{"unknown"}},
		{Ref: "b", Values: []string{"y"}},
	}}
	for _, values := range []map[string]string{{"b": "other"}, {"a": "unknown", "b": "other"}, {"a": "other"}} {
		if got := s.Availability(values); got != "excluded" {
			t.Errorf("availability for %v is %q", values, got)
		}
	}
}
