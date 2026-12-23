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
	}
	child := catalog.PartDefaults{
		Measurements: []catalog.MeasurementDefault{{Key: "wear", Limit: new(0.0)}},
	}
	got := child.Inherit(base)
	if got.Icon != "tire" || len(got.Scopes) != 1 || got.Scopes[0] != "bike" || len(got.Measurements) != 2 || got.Measurements[0].Limit == nil || *got.Measurements[0].Limit != 0 || got.Measurements[1].Key != "pressure" {
		t.Errorf("wrong inherited values %+v", got)
	}
}
