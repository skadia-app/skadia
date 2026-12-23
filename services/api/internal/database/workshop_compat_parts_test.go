package database

import (
	"testing"
)

func (f takeoverFixture) snapshot(t *testing.T) *workshopSnapshot {
	t.Helper()
	s, err := loadWorkshopSnapshot(t.Context(), f.db.Pool, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
