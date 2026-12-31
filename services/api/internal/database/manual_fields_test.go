package database

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A sport the user chooses in the assistant, for a question or for a group
// also sets the flags that belong to it.
func TestSportChoicesMarkTheirFlags(t *testing.T) {
	setup, user := activitiesParentTestDB(t)
	own := dbaccount.As(t.Context(), user)
	pool, sw := strict.Open(t)
	db := &DB{Pool: pool, Accounts: sw}
	for name, tt := range map[string]struct {
		choose func(id string) error
		want   []string
	}{
		"assistant": {func(id string) error {
			return pgx.BeginFunc(own, pool, func(tx pgx.Tx) error {
				return sw.InAgent(own, tx, func(ctx context.Context) error {
					_, err := db.UpdateActivityMetadataTx(ctx, tx, id, user, &model.ActivityUpdate{SportType: new("cycling"), SubType: new("indoor_cycling")})
					return err
				})
			})
		}, []string{"is_indoor"}},
		"question": {func(id string) error {
			_, err := db.ResolveSportConflict(own, id, user, &SportConflictResolution{IsVirtual: new(false)})
			return err
		}, []string{"is_virtual"}},
		"group": {func(id string) error {
			group, err := setup.CreateRecordingGroup(t.Context(), user, []string{id, pendingSportQuestion(t, setup, user)}, id, "")
			if err != nil {
				return err
			}
			_, err = db.SetRecordingGroupSportType(own, user, group.ID, RecordingGroupSportTuple{IsIndoor: new(false)})
			return err
		}, []string{"is_indoor"}},
	} {
		t.Run(name, func(t *testing.T) {
			id := pendingSportQuestion(t, setup, user)
			if err := tt.choose(id); err != nil {
				t.Fatal(err)
			}
			var got []string
			if err := setup.Pool.QueryRow(t.Context(), `SELECT manual_fields FROM activities WHERE id = $1`, id).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("set by hand = %v, want %v", got, tt.want)
			}
		})
	}
}

// Merging a tag into a modifier tag sets the flag of the activities that can
// have it. Other marks reach the comparison with the state before the merge.
func TestTagMergeMarksTheModifier(t *testing.T) {
	setup, user := activitiesParentTestDB(t)
	own := dbaccount.As(t.Context(), user)
	pool, sw := strict.Open(t)
	db := &DB{Pool: pool, Accounts: sw}
	var target, source string
	if err := setup.Pool.QueryRow(t.Context(), `INSERT INTO tags (user_id, name, is_system, system_code)
		VALUES ($1, 'E-Bike', true, 'is_electric') RETURNING id::text`, user).Scan(&target); err != nil {
		t.Fatal(err)
	}
	if err := setup.Pool.QueryRow(t.Context(), `INSERT INTO tags (user_id, name) VALUES ($1, 'Motor') RETURNING id::text`, user).Scan(&source); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{}
	for sportType, fields := range map[string][]string{"cycling": {"hide_map", "is_electric"}, "running": {"hide_map"}} {
		var id string
		if err := setup.Pool.QueryRow(t.Context(), `INSERT INTO activities (user_id, sport_type, started_at, tags, manual_fields)
			VALUES ($1, $2, now(), '{Motor}', '{hide_map}') RETURNING id::text`, user, sportType).Scan(&id); err != nil {
			t.Fatal(err)
		}
		want[id] = fields
	}
	if err := pgx.BeginFunc(own, pool, func(tx pgx.Tx) error {
		return sw.InAgent(own, tx, func(ctx context.Context) error {
			res, err := db.MergeTagTxWithResult(ctx, tx, target, source, user)
			if err != nil {
				return err
			}
			for id := range want {
				if before := res.BeforeSnapshots[id]; before == nil || !slices.Equal(before.ManualFields, []string{"hide_map"}) {
					t.Errorf("state before the merge = %+v", before)
				}
			}
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	for id, fields := range want {
		var got []string
		if err := setup.Pool.QueryRow(t.Context(), `SELECT manual_fields FROM activities WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, fields) {
			t.Errorf("set by hand = %v, want %v", got, fields)
		}
	}
}
