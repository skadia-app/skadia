package migrations_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestMigration_FusionCacheDefaultsAndInvalidationTS_NewUserAndTrigger(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	// Migration 000307 dropped fn_bump_fusion_cache_seq() and pointed all 3 fusion
	// triggers to invalidate_fusion_cache(). Migration 000393 must preserve that.
	var legacyFnExists bool
	if err := pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM pg_proc WHERE proname = 'fn_bump_fusion_cache_seq')`,
	).Scan(&legacyFnExists); err != nil {
		t.Fatalf("check pg_proc for fn_bump_fusion_cache_seq: %v", err)
	}
	if legacyFnExists {
		t.Fatal("fn_bump_fusion_cache_seq unexpectedly exists after migration 000393")
	}

	var nonCanonicalTriggers int
	if err := pool.QueryRow(ctx, `
		SELECT count(*)
		FROM pg_trigger tg
		JOIN pg_proc p ON p.oid = tg.tgfoid
		WHERE tg.tgname IN ('trg_fusion_cache_ins_del', 'trg_fusion_cache_upd', 'trg_fusion_cache_memberships')
		  AND p.proname != 'invalidate_fusion_cache'`,
	).Scan(&nonCanonicalTriggers); err != nil {
		t.Fatalf("check fusion trigger targets: %v", err)
	}
	if nonCanonicalTriggers != 0 {
		t.Fatalf("found %d fusion triggers not pointing to invalidate_fusion_cache", nonCanonicalTriggers)
	}

	userID := uuid.NewString()
	_, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID,
		"mig_fus_"+userID[:8],
		"mig_fus_"+userID[:8]+"@example.com",
	)
	if err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DELETE FROM users WHERE id = $1", userID)
	})

	var invSeq, compSeq int64
	var invAt *time.Time
	if err := pool.QueryRow(ctx,
		`SELECT fusion_invalidation_seq, fusion_computed_seq, fusion_invalidated_at
		 FROM users WHERE id = $1`,
		userID,
	).Scan(&invSeq, &compSeq, &invAt); err != nil {
		t.Fatalf("query new user fusion cache cols: %v", err)
	}
	if invSeq != 0 || compSeq != 0 {
		t.Fatalf("new user seqs = (%d, %d), want (0, 0)", invSeq, compSeq)
	}
	if invAt != nil {
		t.Fatalf("new user fusion_invalidated_at = %v, want nil", *invAt)
	}

	// Inserting an activity must bump fusion_invalidation_seq and set fusion_invalidated_at.
	actID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO activities (id, user_id, sport_type, started_at, has_gps)
		 VALUES ($1, $2, 'cycling', NOW(), true)`,
		actID, userID,
	); err != nil {
		t.Fatalf("insert test activity: %v", err)
	}

	if err := pool.QueryRow(ctx,
		`SELECT fusion_invalidation_seq, fusion_invalidated_at
		 FROM users WHERE id = $1`,
		userID,
	).Scan(&invSeq, &invAt); err != nil {
		t.Fatalf("query user after activity insert: %v", err)
	}
	if invSeq != 1 {
		t.Fatalf("fusion_invalidation_seq after insert = %d, want 1", invSeq)
	}
	if invAt == nil {
		t.Fatal("fusion_invalidated_at after insert = nil, want non-nil timestamp")
	}

	// Updating started_at must bump fusion_invalidation_seq again.
	if _, err := pool.Exec(ctx,
		`UPDATE activities SET started_at = started_at + INTERVAL '1 minute' WHERE id = $1`,
		actID,
	); err != nil {
		t.Fatalf("update test activity started_at: %v", err)
	}
	var seqAfterUpdate int64
	if err := pool.QueryRow(ctx,
		`SELECT fusion_invalidation_seq FROM users WHERE id = $1`, userID,
	).Scan(&seqAfterUpdate); err != nil {
		t.Fatalf("query seq after update: %v", err)
	}
	if seqAfterUpdate <= invSeq {
		t.Fatalf("seq after UPDATE = %d, want > %d", seqAfterUpdate, invSeq)
	}

	// Deleting the activity must bump fusion_invalidation_seq again.
	if _, err := pool.Exec(ctx, `DELETE FROM activities WHERE id = $1`, actID); err != nil {
		t.Fatalf("delete test activity: %v", err)
	}
	var seqAfterDelete int64
	if err := pool.QueryRow(ctx,
		`SELECT fusion_invalidation_seq FROM users WHERE id = $1`, userID,
	).Scan(&seqAfterDelete); err != nil {
		t.Fatalf("query seq after delete: %v", err)
	}
	if seqAfterDelete <= seqAfterUpdate {
		t.Fatalf("seq after DELETE = %d, want > %d", seqAfterDelete, seqAfterUpdate)
	}
}

func TestMigration_FusionCacheDefaultsAndInvalidationTS_BackfillCanonicalizeAndDown(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()

	downSQL, err := os.ReadFile(filepath.Join(".", "000393_fusion_cache_defaults_and_invalidation_ts.down.sql"))
	if err != nil {
		t.Fatalf("read down sql: %v", err)
	}
	upSQL, err := os.ReadFile(filepath.Join(".", "000393_fusion_cache_defaults_and_invalidation_ts.up.sql"))
	if err != nil {
		t.Fatalf("read up sql: %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// 1. Apply down migration and verify post-down schema & trigger behavior.
	if _, err := tx.Exec(ctx, string(downSQL)); err != nil {
		t.Fatalf("apply down sql: %v", err)
	}

	var colExists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'users' AND column_name = 'fusion_invalidated_at'
		)`,
	).Scan(&colExists); err != nil {
		t.Fatalf("check column after down: %v", err)
	}
	if colExists {
		t.Fatal("users.fusion_invalidated_at still exists after down migration")
	}

	var legacyFnAfterDown bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM pg_proc WHERE proname = 'fn_bump_fusion_cache_seq')`,
	).Scan(&legacyFnAfterDown); err != nil {
		t.Fatalf("check pg_proc after down: %v", err)
	}
	if legacyFnAfterDown {
		t.Fatal("fn_bump_fusion_cache_seq was recreated by down migration, want absent")
	}

	emptyUserID := uuid.NewString()
	activeUserID := uuid.NewString()
	for _, u := range []struct {
		id     string
		prefix string
	}{
		{emptyUserID, "mig_empty_"},
		{activeUserID, "mig_active_"},
	} {
		if _, err := tx.Exec(ctx,
			`INSERT INTO users (id, username, email, email_verified, registration_source)
			 VALUES ($1, $2, $3, true, 'test')`,
			u.id, u.prefix+u.id[:8], u.prefix+u.id[:8]+"@example.com",
		); err != nil {
			t.Fatalf("insert pre-000393 user %s: %v", u.prefix, err)
		}
	}

	// Verify down restored default=1 on users.fusion_invalidation_seq.
	var preInv, preComp int64
	if err := tx.QueryRow(ctx,
		`SELECT fusion_invalidation_seq, fusion_computed_seq FROM users WHERE id = $1`,
		emptyUserID,
	).Scan(&preInv, &preComp); err != nil {
		t.Fatalf("query pre-000393 default: %v", err)
	}
	if preInv != 1 || preComp != 0 {
		t.Fatalf("post-down default seqs = (%d, %d), want (1, 0)", preInv, preComp)
	}

	// Seed 3 activities on activeUser and test legacy non-canonical fusion_candidates rows:
	// - pair1 (both (low,high) undismissed AND (high,low) dismissed → merged into canonical dismissed row)
	// - pair2 (only reversed (high2,low2) with richness (9,2) → swapped to (low2,high2) with richness (2,9))
	a1 := uuid.NewString()
	a2 := uuid.NewString()
	a3 := uuid.NewString()
	for _, aid := range []string{a1, a2, a3} {
		if _, err := tx.Exec(ctx,
			`INSERT INTO activities (id, user_id, sport_type, started_at, has_gps)
			 VALUES ($1, $2, 'cycling', NOW(), true)`,
			aid, activeUserID,
		); err != nil {
			t.Fatalf("insert activity %s: %v", aid, err)
		}
	}
	// Reset activeUser back to legacy (1, 0) to verify backfill leaves non-empty users stale.
	if _, err := tx.Exec(ctx,
		`UPDATE users SET fusion_invalidation_seq = 1, fusion_computed_seq = 0 WHERE id = $1`,
		activeUserID,
	); err != nil {
		t.Fatalf("reset activeUser seq: %v", err)
	}

	low1, high1 := a1, a2
	if low1 > high1 {
		low1, high1 = high1, low1
	}
	low2, high2 := a2, a3
	if low2 > high2 {
		low2, high2 = high2, low2
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO fusion_candidates
			(user_id, activity_id_a, activity_id_b, overlap_percent, field_richness_a, field_richness_b, dismissed_at)
		VALUES
			($1, $2, $3, 90.0, 3, 5, NULL),
			($1, $3, $2, 90.0, 5, 3, NOW()),
			($1, $5, $4, 85.0, 9, 2, NULL)`,
		activeUserID, low1, high1, low2, high2,
	); err != nil {
		t.Fatalf("seed non-canonical fusion_candidates: %v", err)
	}

	// 2. Re-apply up migration and verify backfill + canonicalization + trigger integrity.
	if _, err := tx.Exec(ctx, string(upSQL)); err != nil {
		t.Fatalf("re-apply up sql: %v", err)
	}

	var emptyInv, emptyComp int64
	if err := tx.QueryRow(ctx,
		`SELECT fusion_invalidation_seq, fusion_computed_seq FROM users WHERE id = $1`,
		emptyUserID,
	).Scan(&emptyInv, &emptyComp); err != nil {
		t.Fatalf("query emptyUser: %v", err)
	}
	if emptyInv != 1 || emptyComp != 1 {
		t.Fatalf("empty legacy user seqs = (%d, %d), want (1, 1) after backfill", emptyInv, emptyComp)
	}

	var actInv, actComp int64
	if err := tx.QueryRow(ctx,
		`SELECT fusion_invalidation_seq, fusion_computed_seq FROM users WHERE id = $1`,
		activeUserID,
	).Scan(&actInv, &actComp); err != nil {
		t.Fatalf("query activeUser: %v", err)
	}
	if actInv != 1 || actComp != 0 {
		t.Fatalf("non-empty legacy user seqs = (%d, %d), want (1, 0) untouched", actInv, actComp)
	}

	// Verify no non-canonical rows remain and dismissed_at + swapped richness were preserved.
	var nonCanonicalCount int
	if err := tx.QueryRow(ctx,
		`SELECT count(*) FROM fusion_candidates WHERE user_id = $1 AND activity_id_a > activity_id_b`,
		activeUserID,
	).Scan(&nonCanonicalCount); err != nil {
		t.Fatalf("count non-canonical: %v", err)
	}
	if nonCanonicalCount != 0 {
		t.Fatalf("non-canonical rows after up = %d, want 0", nonCanonicalCount)
	}

	var pair1Dismissed *time.Time
	if err := tx.QueryRow(ctx,
		`SELECT dismissed_at FROM fusion_candidates
		 WHERE user_id = $1 AND activity_id_a = $2 AND activity_id_b = $3`,
		activeUserID, low1, high1,
	).Scan(&pair1Dismissed); err != nil {
		t.Fatalf("query canonical pair1: %v", err)
	}
	if pair1Dismissed == nil {
		t.Fatal("pair1 dismissed_at from reversed duplicate was not preserved")
	}

	var pair2RichA, pair2RichB int
	if err := tx.QueryRow(ctx,
		`SELECT field_richness_a, field_richness_b FROM fusion_candidates
		 WHERE user_id = $1 AND activity_id_a = $2 AND activity_id_b = $3`,
		activeUserID, low2, high2,
	).Scan(&pair2RichA, &pair2RichB); err != nil {
		t.Fatalf("query canonical pair2: %v", err)
	}
	if pair2RichA != 2 || pair2RichB != 9 {
		t.Fatalf("pair2 richness = (%d, %d), want (2, 9) after endpoint swap", pair2RichA, pair2RichB)
	}
}
