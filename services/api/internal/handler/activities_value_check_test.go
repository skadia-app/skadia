package handler

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestValueCheckInputChanged(t *testing.T) {
	sub := "road"
	existing := model.Activity{SportType: "cycling", SubType: &sub}
	other, yes, no := "trail", true, false
	cases := []struct {
		name   string
		update model.ActivityUpdate
		want   bool
	}{
		{"empty", model.ActivityUpdate{}, false},
		{"same sport", model.ActivityUpdate{SportType: &existing.SportType}, false},
		{"sport", model.ActivityUpdate{SportType: &other}, true},
		{"sub type", model.ActivityUpdate{SubType: &other}, true},
		{"same sub type", model.ActivityUpdate{SubType: &sub}, false},
		{"indoor", model.ActivityUpdate{IsIndoor: &yes}, true},
		{"indoor unchanged", model.ActivityUpdate{IsIndoor: &no}, false},
		{"virtual", model.ActivityUpdate{IsVirtual: &yes}, true},
	}
	for _, c := range cases {
		if got := valueCheckInputChanged(c.update, existing); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

// TestValueCheckInputChanged_CoversDatabaseInputs ties the update fields
// valueCheckInputChanged compares to the check-input columns the database
// watches when it queues a re-check: every column needs an update field
// that valueCheckInputChanged reports as a change.
func TestValueCheckInputChanged_CoversDatabaseInputs(t *testing.T) {
	sub := "road"
	existing := model.Activity{SportType: "cycling", SubType: &sub}
	other, yes := "trail", true
	byColumn := map[string]model.ActivityUpdate{
		"sport_type": {SportType: &other},
		"sub_type":   {SubType: &other},
		"is_indoor":  {IsIndoor: &yes},
		"is_virtual": {IsVirtual: &yes},
	}
	cols := database.ValueCheckInputColumns()
	if len(cols) != len(byColumn) {
		t.Errorf("database check inputs %v, this test maps %d columns", cols, len(byColumn))
	}
	for _, col := range cols {
		update, ok := byColumn[col]
		if !ok {
			t.Errorf("check input %s has no update field here; extend valueCheckInputChanged", col)
			continue
		}
		if !valueCheckInputChanged(update, existing) {
			t.Errorf("a change of %s is not reported", col)
		}
	}
}
