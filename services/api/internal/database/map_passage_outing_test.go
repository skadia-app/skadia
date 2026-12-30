package database

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

func TestMapPassageSourcesForOuting(t *testing.T) {
	f := newPassageSourceFixture(t)
	main := f.track("running", passageSourceLine, nil, checkpointSecond(0))
	second := f.track("cycling", passageSourceLine, nil, checkpointSecond(10))
	other := f.track("running", passageSourceLine, nil, checkpointSecond(100))
	if _, err := f.db.CreateRecordingGroup(t.Context(), f.user, []string{main, second}, main, ""); err != nil {
		t.Fatal(err)
	}
	ctx := dbaccount.As(t.Context(), f.user)
	check := func(id string, want ...string) {
		t.Helper()
		var got []string
		err := withUserTx(ctx, f.reader.Pool, f.user, requestReadSnapshot, func(tx pgx.Tx) error {
			return visitMapPassageSources(ctx, tx, f.user, nil, id, mapPassageCourse{}, func(s mapPassageSource) error {
				got = append(got, s.ActivityID)
				return nil
			})
		})
		slices.Sort(got)
		slices.Sort(want)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("outing %q: got %v, want %v: %v", id, got, want, err)
		}
	}
	check("", main, second, other)
	check(main, main, second)
	check(second)
	check(other, other)
}
