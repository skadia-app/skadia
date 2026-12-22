package database

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestMergeGearRequiresTwoItemsOfTheAccount(t *testing.T) {
	db, user := gearTestDB(t)
	_, other := gearTestDB(t)
	ctx := t.Context()
	create := func(owner, name string) string {
		t.Helper()
		item, err := db.CreateGear(ctx, owner, &model.GearCreate{Name: name, Type: "bike"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, `UPDATE gear SET notes=$2 WHERE id=$1`, item.ID, name); err != nil {
			t.Fatal(err)
		}
		id := insertGearAssignmentTestActivity(t, db, owner, name)
		if _, err := db.AddActivityGearAssignment(ctx, owner, id, item.ID, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, `INSERT INTO gear_components(gear_id,name,type) VALUES ($1,$2,'chain')`, item.ID, name); err != nil {
			t.Fatal(err)
		}
		return item.ID
	}
	own, second, outside := create(user, "own"), create(user, "second"), create(other, "outside")
	if _, err := db.Pool.Exec(ctx, `UPDATE gear SET notes=NULL WHERE id=$1`, own); err != nil {
		t.Fatal(err)
	}
	state := func() (s string) {
		t.Helper()
		if err := db.Pool.QueryRow(ctx, `SELECT jsonb_agg(jsonb_build_array(g.name,g.notes,g.brand,
			ARRAY(SELECT name FROM gear_components WHERE gear_id=g.id ORDER BY name),
			(SELECT count(*) FROM activity_gear_assignments WHERE gear_id=g.id)) ORDER BY g.name)::text
			FROM gear g WHERE id=ANY($1::uuid[])`, []string{own, second, outside}).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := state()
	for _, tc := range []struct{ name, target, source string }{
		{"source not in account", own, outside},
		{"target not in account", outside, own},
		{"unknown source", own, uuid.NewString()},
		{"same item", second, second},
		{"same item in upper case", second, strings.ToUpper(second)},
	} {
		if err := db.MergeGear(ctx, user, tc.target, tc.source); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", tc.name, err)
		}
		if after := state(); after != before {
			t.Errorf("%s changed gear: %s, want %s", tc.name, after, before)
			before = after
		}
	}
	if err := db.MergeGear(ctx, user, own, second); err != nil {
		t.Fatal(err)
	}
	if after := state(); after == before {
		t.Error("merging two own items changed nothing")
	}
}
