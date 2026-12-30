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

// The work queued for a changed activity is the same whether the change
// runs with the account's rights or in a part lent to the agent, where it
// waits until the account has its rights back.
func TestAgentPartQueuesSameWork(t *testing.T) {
	setup, user := activitiesParentTestDB(t)
	id := pendingSportQuestion(t, setup, user)
	own := dbaccount.As(t.Context(), user)
	const state = `SELECT concat_ws(' ',
		(SELECT sport_conflict_pending FROM activities WHERE id=$1),
		(SELECT count(*) FROM import_queue WHERE user_id=$2 AND queue_type='sport_conflict'
			AND metadata->>'activity_id'=$1::text AND status='pending'),
		(SELECT concat_ws(',',recheck_totals,recompute_derived,bulk) FROM activity_derived_recompute_queue WHERE activity_id=$1),
		(SELECT count(*) FROM activity_sport_changes WHERE activity_id=$1))`
	type outcome struct {
		inside, after string
		woken, quiet  []string
	}
	run := func(mode dbaccount.Mode) (got outcome) {
		t.Helper()
		pool, sw := strict.OpenProbe(t, mode, nil)
		db := &DB{Pool: pool, Accounts: sw}
		tx, err := pool.Begin(own)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(t.Context())) //nolint:errcheck
		change := func(ctx context.Context, set string) ([]string, error) {
			return watchValueCheckInputsTx(ctx, tx, id, user, func() error {
				_, err := tx.Exec(ctx, "UPDATE activities SET "+set+" WHERE id=$1 AND user_id=$2", id, user)
				return err
			})
		}
		err = sw.InAgent(own, tx, func(ctx context.Context) error {
			if _, err := db.UpdateActivityMetadataTx(ctx, tx, id, user, &model.ActivityUpdate{SportType: new("running"), SubType: new("")}); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, state, id, user).Scan(&got.inside); err != nil {
				return err
			}
			if got.woken, err = change(ctx, "is_indoor = NOT is_indoor"); err != nil {
				return err
			}
			// A plain tag is no input of the totals and starts no work.
			got.quiet, err = change(ctx, "tags = array_append(tags, 'plain')")
			return err
		})
		if err != nil {
			t.Fatalf("mode %d: %v", mode, err)
		}
		if err := tx.QueryRow(own, state, id, user).Scan(&got.after); err != nil {
			t.Fatal(err)
		}
		return got
	}
	direct, lent := run(dbaccount.Off), run(dbaccount.Strict)
	if direct.inside != direct.after || direct.after != "f 0 t,t,f 0" {
		t.Fatalf("direct work: inside %q, after %q", direct.inside, direct.after)
	}
	if lent.inside != "f 1 0" || lent.after != direct.after {
		t.Fatalf("lent part: inside %q, after %q, want %q", lent.inside, lent.after, direct.after)
	}
	for mode, got := range map[string]outcome{"direct": direct, "lent": lent} {
		if !slices.Equal(got.woken, []string{user}) || len(got.quiet) != 0 {
			t.Errorf("%s: woken %v, after a plain tag %v", mode, got.woken, got.quiet)
		}
	}

	// A transaction of the agent itself cannot hand the work to the account.
	pool, _ := strict.OpenProbe(t, dbaccount.Strict, map[string]uint64{"follow-up work without account": 1})
	agent := dbaccount.AsAgent(own)
	err := pgx.BeginFunc(agent, pool, func(tx pgx.Tx) error {
		_, err := watchValueCheckInputsTx(agent, tx, id, user, func() error {
			_, err := tx.Exec(agent, "UPDATE activities SET is_indoor = NOT is_indoor WHERE id=$1 AND user_id=$2", id, user)
			return err
		})
		return err
	})
	if err == nil {
		t.Fatal("agent transaction queued work")
	}
}

// A change of the moving threshold asks for a new moving time. The request
// is the same in both cases, for an activity with and without an earlier
// request, and so is the user to wake.
func TestAgentPartQueuesTimeCorrection(t *testing.T) {
	f := newRecordingFixture(t)
	fresh, known := f.recording("wheelchair_push", "walk_speed", 0), f.recording("wheelchair_push", "walk_speed", 0)
	var earlier string
	if err := f.db.Pool.QueryRow(t.Context(), `INSERT INTO activity_sport_changes(activity_id, moving_time, claim_id, attempts)
		VALUES ($1, false, gen_random_uuid(), 2) RETURNING version::text`, known).Scan(&earlier); err != nil {
		t.Fatal(err)
	}
	own := dbaccount.As(t.Context(), f.user)
	ids := []string{fresh, known}
	// Per activity: an earlier request, time wanted, unclaimed, attempts, replaced.
	const state = `SELECT coalesce(string_agg(concat_ws(' ', q.activity_id=$2, q.moving_time, q.claim_id IS NULL, q.attempts,
		q.version::text<>$3), ';' ORDER BY q.activity_id=$2), '') FROM activity_sport_changes q WHERE q.activity_id=ANY($1::uuid[])`
	type outcome struct {
		inside, after string
		woken         []string
	}
	run := func(mode dbaccount.Mode) (got outcome) {
		t.Helper()
		pool, sw := strict.OpenProbe(t, mode, nil)
		tx, err := pool.Begin(own)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(t.Context())) //nolint:errcheck
		err = sw.InAgent(own, tx, func(ctx context.Context) error {
			got.woken, err = watchValueCheckInputsOfTx(ctx, tx, f.user, ids, true, func() error {
				_, err := tx.Exec(ctx, `UPDATE activities SET sub_type='run_speed' WHERE user_id=$1 AND id=ANY($2::uuid[])`, f.user, ids)
				return err
			})
			if err != nil {
				return err
			}
			return tx.QueryRow(ctx, state, ids, known, earlier).Scan(&got.inside)
		})
		if err != nil {
			t.Fatalf("mode %d: %v", mode, err)
		}
		if err := tx.QueryRow(own, state, ids, known, earlier).Scan(&got.after); err != nil {
			t.Fatal(err)
		}
		return got
	}
	direct, lent := run(dbaccount.Off), run(dbaccount.Strict)
	const queued = "f t t 0 t;t t t 0 t"
	if direct.inside != queued || direct.after != queued {
		t.Fatalf("direct work: inside %q, after %q", direct.inside, direct.after)
	}
	// In the lent part the earlier request is still untouched.
	if lent.inside != "t f f 2 f" || lent.after != queued {
		t.Fatalf("lent part: inside %q, after %q", lent.inside, lent.after)
	}
	if !slices.Equal(direct.woken, []string{f.user}) || !slices.Equal(lent.woken, direct.woken) {
		t.Fatalf("woken: direct %v, lent %v", direct.woken, lent.woken)
	}
}
