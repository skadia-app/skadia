package geodata

import (
	"context"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// An explicit category list that names no known category never reaches the
// import (an empty list there means every category): the area waits for an
// admin with categories_unknown.
func TestSteps_ImportRefusesASelectionOfUnknownCategories(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	a := h.addArea("st-cats", FeatureOSMData)
	a.Categories = []string{"no_such_category"}
	if _, err := e.run(StepOSMImport, StepInput{Area: a, Work: Work{Rev: 1}}); stepCode(err) != CodeCategoriesUnknown {
		t.Fatalf("err = %v, want %s", err, CodeCategoriesUnknown)
	}
	if len(e.pipe.imports) != 0 {
		t.Fatalf("pipeline ran: %+v", e.pipe.imports)
	}

	h.exec(`UPDATE geo_areas SET categories = '{no_such_category}' WHERE id = 'st-cats'`)
	e.useRealSteps(StepOSMImport)
	if err := h.run(context.Background(), tasks.TriggerManual); err == nil {
		t.Fatal("want a failed run")
	}
	got := h.area("st-cats")
	if got.LastError == nil || got.LastError.Code != CodeCategoriesUnknown || got.NextAttemptAt != nil {
		t.Fatalf("area: error %+v next %v", got.LastError, got.NextAttemptAt)
	}
	if Eligible(got, time.Now().Add(48*time.Hour)) {
		t.Fatal("categories_unknown is retried automatically")
	}
}
