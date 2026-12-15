package handler

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestValueCheckInputChanged(t *testing.T) {
	before := model.Activity{SportType: "cycling", SubType: new("road")}
	after := model.Activity{SportType: "cycling", SubType: new("road")}
	if activitysync.ValueCheckInputChanged(&before, &after) {
		t.Error("equivalent sport contexts must not trigger a check")
	}
	after.IsElectric = true
	if !activitysync.ValueCheckInputChanged(&before, &after) {
		t.Error("electric modifier change missed")
	}
}

// Every input watched by the database must also trigger synchronous reconciliation.
func TestValueCheckInputChanged_CoversDatabaseInputs(t *testing.T) {
	var before model.Activity
	byColumn := map[string]model.Activity{
		"sport_type": {SportType: "cycling"},
		"sub_type":   {SubType: new("road")},
		"is_indoor":  {IsIndoor: true},
		"is_virtual": {IsVirtual: true},
	}
	cols := database.ValueCheckInputColumns()
	if len(cols) != len(byColumn) {
		t.Errorf("database check inputs %v, this test maps %d columns", cols, len(byColumn))
	}
	for _, col := range cols {
		after, ok := byColumn[col]
		if !ok || !activitysync.ValueCheckInputChanged(&before, &after) {
			t.Errorf("a change of %s is not reported", col)
		}
	}
}
