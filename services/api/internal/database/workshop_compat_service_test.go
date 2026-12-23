package database

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (f takeoverFixture) intervals(t *testing.T, part string) map[string]model.GearServiceInterval {
	t.Helper()
	list, err := f.db.ListServiceIntervals(t.Context(), f.owner, part)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]model.GearServiceInterval{}
	for _, i := range list {
		out[i.ID] = i
	}
	return out
}

func (f takeoverFixture) events(t *testing.T, part string) []model.GearServiceEvent {
	t.Helper()
	events, err := f.db.ListServiceEvents(t.Context(), f.owner, part)
	if err != nil {
		t.Fatal(err)
	}
	return events
}
