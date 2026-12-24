package database

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// A commute is known by its flag or by the system tag: an account can lack the
// tag, and a tag set by hand does not set the flag.
func TestCommuteFilterKnowsFlagAndTag(t *testing.T) {
	ctx := t.Context()
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedOutings(t, db.Pool)
	id := seed.Activities
	if _, err := db.Pool.Exec(ctx, `UPDATE activities SET is_commute = true WHERE id = $1`, id["other triathlon run"]); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, account string
		commute       bool
		want          []string
	}{
		{"flag of a part", seed.OtherID, true, []string{"other triathlon"}},
		{"no flag", seed.OtherID, false, []string{"other ride"}},
		{"tag", seed.UserID, true, []string{"ride"}},
		{"no tag", seed.UserID, false, []string{"triathlon", "skiing", "duathlon", "partial", "multisport", "merged"}},
	} {
		var filter OutingFilter
		filter.Commute(&tt.commute)
		rows, err := db.Pool.Query(ctx, `WITH `+CountedOutingsSQL(CountingTotals, filter)+` SELECT id::text FROM outings`, filter.QueryArgs(tt.account)...)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		for _, name := range tt.want {
			want = append(want, id[name])
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: outings %v, want %v (%v)", tt.name, got, want, tt.want)
		}
	}
}
