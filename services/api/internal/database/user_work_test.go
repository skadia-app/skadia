package database

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func TestAccountSweep(t *testing.T) {
	pool, sw := strict.OpenProbe(t, dbaccount.Strict, map[string]uint64{"invalid identity": 1})
	db := &DB{Pool: pool, Accounts: sw}
	ctx := t.Context()
	ids := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	middle := errors.New("middle")
	var visited []string
	visit := func(account context.Context, id string) (bool, error) {
		var owner string
		if err := pool.QueryRow(account, "SELECT current_setting('app.current_user_id')").Scan(&owner); err != nil || owner != id {
			t.Fatal(owner, id, err)
		}
		visited = append(visited, id)
		if id == ids[1] {
			return false, middle
		}
		return true, nil
	}
	if n, err := db.RunUserWork(ctx, ids, visit); n != 2 || !errors.Is(err, middle) || !slices.Equal(visited, ids) {
		t.Fatal(n, err, visited)
	}
	if n, err := db.RunUserWork(dbaccount.As(ctx, ids[0]), ids[2:], visit); n != 0 || !errors.Is(err, dbaccount.ErrCrossed) || len(visited) != 3 {
		t.Fatal(n, err)
	}
	visited = nil
	if n, err := db.RunUserWork(ctx, []string{ids[0], ids[0], ids[2]}, visit); n != 2 || err == nil || !slices.Equal(visited, []string{ids[0], ids[2]}) {
		t.Fatal(n, err)
	}
	type candidate struct{ Number int }
	page, err := CollectWork[candidate](ctx, db.Pool, "SELECT generate_series(1,$1::integer)", 257)
	if err != nil || len(page) != 257 || page[256].Number != 257 {
		t.Fatal(len(page), err)
	}
	const selection = "SELECT md5(i::text)::uuid user_id FROM generate_series(1,101) i"
	for _, stop := range []bool{true, false} {
		run, cancel := context.WithCancel(ctx)
		var pages []int
		err := db.userPages(run, dbaccount.Upkeep, selection, func(page []string) error {
			pages = append(pages, len(page))
			if stop {
				cancel()
			}
			return nil
		})
		cancel()
		if stop && (!errors.Is(err, context.Canceled) || !slices.Equal(pages, []int{100})) || !stop && (err != nil || !slices.Equal(pages, []int{100, 1})) {
			t.Fatal(err, pages)
		}
	}
}

func TestAccountQueueSweeps(t *testing.T) {
	ctx, setup, db := t.Context(), testdb.Open(t), strictDB(t)
	id := uuid.NewString()
	if _, err := setup.Exec(ctx, "INSERT INTO users (id,username,email,registration_source) VALUES ($1,$2,$3,'test')", id, id, id+"@example.com"); err != nil {
		t.Fatal(err)
	}
	testdb.CleanupAccountsWithoutStreams(t, setup, id)
	t.Cleanup(func() { _, _ = setup.Exec(context.Background(), "DELETE FROM background_jobs WHERE user_id=$1", id) })
	seen := 0
	if err := db.ForEachUser(ctx, func(account context.Context, user string) error {
		if owner, ok := dbaccount.Viewer(account); !ok || owner != user {
			t.Fatal(owner, user)
		}
		if user == id {
			seen++
		}
		return nil
	}); err != nil || seen != 1 {
		t.Fatal(err, seen)
	}
	if _, err := setup.Exec(ctx, `WITH pending AS (
   INSERT INTO workshop_takeover_checks(user_id,outcome) VALUES ($1,'pending') ON CONFLICT DO NOTHING)
   INSERT INTO privacy_track_refreshes(user_id) VALUES ($1)`, id); err != nil {
		t.Fatal(err)
	}
	for _, sweep := range []func(context.Context) (int, error){
		db.EnsureCountingRefreshJobs, db.EnsureValueTransitionJobs, db.EnsureDerivedRecomputeJobs,
		db.EnsureRecordingSportJobs, db.EnsureSportChangeJobs, db.EnsureEffortZoneJobs,
	} {
		if _, err := sweep(ctx); err != nil {
			t.Error(err)
		}
	}
	if _, err := db.EnsureWorkshopTakeoverJobs(ctx, 100000); err != nil {
		t.Error(err)
	}
	results := make(chan error, 2)
	for range 2 {
		go func() { _, err := db.EnsurePrivacyTrackJobs(ctx); results <- err }()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	for _, jobType := range []string{JobTypePrivacyTracks, JobTypeWorkshopTakeover} {
		var n int
		if err := setup.QueryRow(ctx, `SELECT count(*) FROM background_jobs
   WHERE user_id=$1 AND job_type=$2 AND run_params->>'user_id'=$1`, id, jobType).Scan(&n); err != nil || n != 1 {
			t.Fatal(jobType, n, err)
		}
	}
}
