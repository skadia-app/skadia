package database

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (f takeoverFixture) sources(t *testing.T) map[string]int {
	t.Helper()
	rows, err := f.db.Pool.Query(t.Context(), `SELECT kind||'/'||source FROM workshop_operations WHERE user_id=$1`, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		out[k]++
	}
	return out
}

// Parts recorded under an older short key or a localized name enter the
// workshop with their catalog type. A type without a match keeps its text.
func TestWorkshopTakeoverResolvesPartTypes(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	want := map[string]string{"chain": "bike.chain", "Kettenführung": "bike.chain_guide", "Kettenöl": "Kettenöl", "other": "other"}
	ids := map[string]string{}
	for recorded := range want {
		var id string
		if err := db.Pool.QueryRow(t.Context(), `INSERT INTO gear_components(gear_id,name,type) VALUES($1,$2,$2) RETURNING id::text`, f.gear, recorded).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[id] = recorded
	}
	check := func(step string) {
		t.Helper()
		s, err := loadWorkshopSnapshot(t.Context(), db.Pool, f.owner)
		if err != nil {
			t.Fatal(err)
		}
		for id, recorded := range ids {
			target := workshop.Target{Kind: workshop.PartTarget, ID: id}
			if got := s.byTarget[target].TypeKey; got != want[recorded] {
				t.Errorf("%s: %q has type %q, want %q", step, recorded, got, want[recorded])
			}
			if s.takeover == nil {
				continue
			}
			if identity := s.projection.Identities[target]; identity == nil || identity.TypeKey != want[recorded] || identity.Definition.TypeKey != want[recorded] {
				t.Errorf("%s: %q journaled as %+v", step, recorded, identity)
			}
		}
	}
	check("before")
	if r := f.run(t, WorkshopTakeoverOptions{}); r.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v", r)
	}
	check("after")
}
