package database

import (
	"errors"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (f takeoverFixture) snapshot(t *testing.T) *workshopSnapshot {
	t.Helper()
	s, err := loadWorkshopSnapshot(t.Context(), f.db.Pool, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestWorkshopCompatDeleteGear(t *testing.T) {
	db := mapLayerTestDB(t)
	f := switchedCompatFixture(t, db)
	for range 2 {
		if files, err := db.DeleteGear(t.Context(), f.owner, f.gear); err != nil || len(files) > 0 {
			t.Fatalf("delete: %v %v", files, err)
		}
	}
	if got := f.sources(t); f.state(t, workshopGear(f.gear)) != workshop.StatusRetired || got["status/manual"] != 1 {
		t.Fatalf("journal: %v", got)
	}
	if _, err := db.DeleteGear(t.Context(), insertTestUser(t, db), f.gear); !errors.Is(err, ErrGearNotFound) {
		t.Fatalf("gear of another account: %v", err)
	}
}
