package pmc

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The pool keeps sessions open, so a lock left behind would make every later
// recalculation on another connection wait in vain.
func TestRecalculatePMCReleasesUserLock(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	svc := &Service{DB: &database.DB{Pool: pool}}

	var user string
	name := "pmc-lock-" + uuid.NewString()
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source) VALUES ($1, $2, 'test') RETURNING id::text`,
		name, name+"@example.test").Scan(&user); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user) })
	if err := svc.RecalculatePMC(ctx, user, time.Time{}); err != nil {
		t.Fatalf("recalculate without activities: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO activities (user_id, sport_type, started_at, ended_at, computed_tss)
		VALUES ($1, 'cycling', NOW() - INTERVAL '2 hours', NOW() - INTERVAL '1 hour', 50)`, user); err != nil {
		t.Fatal(err)
	}
	if err := svc.RecalculatePMC(ctx, user, time.Time{}); err != nil {
		t.Fatalf("recalculate: %v", err)
	}
	var held int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_locks
		WHERE locktype = 'advisory' AND objsubid = 1
		  AND (classid::bigint << 32) | objid::bigint = $1`, pmcLockKey(user)).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held != 0 {
		t.Fatalf("%d sessions still hold the recalculation lock", held)
	}
}

// A running recalculation may have read the activities before a later change.
// The next ones wait for it instead of leaving the old curve in place.
func TestRecalculatePMCWaitsForRunningRecalculation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	svc := &Service{DB: db}
	var user string
	name := "pmc-wait-" + uuid.NewString()
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source) VALUES ($1, $2, 'test') RETURNING id::text`,
		name, name+"@example.test").Scan(&user); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user) })

	unlock, acquired, err := db.TryAcquireSessionAdvisoryLock(ctx, pmcLockKey(user), "test")
	if err != nil || !acquired {
		t.Fatalf("hold the recalculation lock: %t, %v", acquired, err)
	}
	defer unlock()
	if _, err := pool.Exec(ctx, `INSERT INTO activities (user_id, sport_type, started_at, ended_at, computed_tss)
		VALUES ($1, 'cycling', NOW() - INTERVAL '2 hours', NOW() - INTERVAL '1 hour', 50)`, user); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	for range cap(done) {
		go func() { done <- svc.RecalculatePMC(ctx, user, time.Time{}) }()
	}
	select {
	case err := <-done:
		t.Fatalf("recalculation did not wait: %v", err)
	case <-time.After(5 * pmcLockPoll):
	}
	unlock()
	for range cap(done) {
		if err := <-done; err != nil {
			t.Fatalf("waiting recalculation: %v", err)
		}
	}
	var load float64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(tss), 0) FROM pmc_daily
		WHERE user_id = $1 AND sport_group = '__combined__'`, user).Scan(&load); err != nil || load != 50 {
		t.Fatalf("stored load = %v, err = %v; want 50", load, err)
	}
}
