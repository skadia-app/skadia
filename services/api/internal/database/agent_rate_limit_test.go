package database

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgentRateLimitGuardsAndFixedWindow(t *testing.T) {
	db, userID := chatPrefsTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 14, 23, 10, 0, time.UTC)

	// Invalid window returns error.
	if _, err := db.AllowAgentRateLimitAt(ctx, userID, "chat:send", 0, 10, now); err == nil {
		t.Fatal("expected error for zero window")
	}
	if _, err := db.AllowAgentRateLimitAt(ctx, userID, "chat:send", -time.Minute, 10, now); err == nil {
		t.Fatal("expected error for negative window")
	}

	// Non-positive limit fails closed without inserting a row.
	res, err := db.AllowAgentRateLimitAt(ctx, userID, "chat:zero", time.Minute, 0, now)
	if err != nil {
		t.Fatalf("AllowAgentRateLimitAt(limit=0): %v", err)
	}
	if res.Allowed || res.Limit != 0 || res.Remaining != 0 {
		t.Fatalf("unexpected limit=0 result: %+v", res)
	}
	var rows int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM agent_rate_limits WHERE user_id = $1 AND bucket_key = 'chat:zero'`, userID).Scan(&rows); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if rows != 0 {
		t.Fatalf("expected 0 rows inserted for limit<=0, got %d", rows)
	}

	// Peek before any consumption reports full capacity.
	peek, err := db.PeekAgentRateLimitAt(ctx, userID, "chat:send", time.Minute, 2, now)
	if err != nil {
		t.Fatalf("PeekAgentRateLimitAt: %v", err)
	}
	if !peek.Allowed || peek.Remaining != 2 || peek.Limit != 2 {
		t.Fatalf("unexpected initial peek: %+v", peek)
	}

	// First two requests succeed, third is rejected.
	r1, err := db.AllowAgentRateLimitAt(ctx, userID, "chat:send", time.Minute, 2, now)
	if err != nil || !r1.Allowed || r1.Remaining != 1 {
		t.Fatalf("r1 = %+v, err=%v", r1, err)
	}
	r2, err := db.AllowAgentRateLimitAt(ctx, userID, "chat:send", time.Minute, 2, now.Add(15*time.Second))
	if err != nil || !r2.Allowed || r2.Remaining != 0 {
		t.Fatalf("r2 = %+v, err=%v", r2, err)
	}
	r3, err := db.AllowAgentRateLimitAt(ctx, userID, "chat:send", time.Minute, 2, now.Add(30*time.Second))
	if err != nil || r3.Allowed || r3.Remaining != 0 {
		t.Fatalf("r3 = %+v, err=%v", r3, err)
	}

	// Separate bucket for the same user is isolated.
	other, err := db.AllowAgentRateLimitAt(ctx, userID, "chat:preferences", time.Minute, 60, now)
	if err != nil || !other.Allowed || other.Remaining != 59 {
		t.Fatalf("other bucket = %+v, err=%v", other, err)
	}

	// Next window resets counter.
	nextWin, err := db.AllowAgentRateLimitAt(ctx, userID, "chat:send", time.Minute, 2, now.Add(time.Minute))
	if err != nil || !nextWin.Allowed || nextWin.Remaining != 1 {
		t.Fatalf("nextWin = %+v, err=%v", nextWin, err)
	}

	// Expired rows are removed by CleanupExpiredAgentRateLimits.
	oldTime := time.Now().Add(-2 * time.Hour)
	if _, err := db.AllowAgentRateLimitAt(ctx, userID, "chat:expired", time.Minute, 5, oldTime); err != nil {
		t.Fatalf("insert expired window: %v", err)
	}
	if err := db.CleanupExpiredAgentRateLimits(ctx); err != nil {
		t.Fatalf("CleanupExpiredAgentRateLimits: %v", err)
	}
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM agent_rate_limits WHERE user_id = $1 AND bucket_key = 'chat:expired'`, userID).Scan(&rows); err != nil {
		t.Fatalf("count expired rows: %v", err)
	}
	if rows != 0 {
		t.Fatalf("expected expired row cleaned up, got %d", rows)
	}
}

func TestAgentRateLimitConcurrentAcrossReplicas(t *testing.T) {
	db, userID := chatPrefsTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 15, 0, 5, 0, time.UTC)

	// Simulate two separate replica DB handles sharing the same Postgres table.
	replicaA := &DB{Pool: db.Pool}
	replicaB := &DB{Pool: db.Pool}

	const limit = 5
	const totalCalls = 16
	var allowed atomic.Int32
	var wg sync.WaitGroup
	wg.Add(totalCalls)
	for i := 0; i < totalCalls; i++ {
		target := replicaA
		if i%2 == 1 {
			target = replicaB
		}
		go func(d *DB) {
			defer wg.Done()
			res, err := d.AllowAgentRateLimitAt(ctx, userID, "tool:concurrent", time.Hour, limit, now)
			if err != nil {
				t.Errorf("AllowAgentRateLimitAt: %v", err)
				return
			}
			if res.Allowed {
				allowed.Add(1)
			}
		}(target)
	}
	wg.Wait()

	if got := allowed.Load(); got != limit {
		t.Fatalf("allowed across two replicas = %d, want %d", got, limit)
	}
}
