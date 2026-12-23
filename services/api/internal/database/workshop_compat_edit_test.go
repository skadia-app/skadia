package database

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (f takeoverFixture) identity(t *testing.T, target workshop.Target) workshop.IdentityInput {
	t.Helper()
	s, err := loadWorkshopSnapshot(t.Context(), f.db.Pool, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	i := s.projection.Identities[target]
	if i == nil {
		t.Fatalf("no identity for %v", target)
	}
	return i.IdentityInput
}

func (f takeoverFixture) state(t *testing.T, target workshop.Target) string {
	t.Helper()
	s, err := loadWorkshopSnapshot(t.Context(), f.db.Pool, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	return s.projection.Lifecycle.At(target, time.Now()).State
}

type componentUpdateArgs struct {
	name, typ, brand, notes, purchased, serial *string

	price   *float64
	weight  *int
	retired *bool
}
