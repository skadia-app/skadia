package enrichment

// Integration tests for clearActivityIntervals — verify interval cleanup
// deletes activity_intervals without touching tags, activity_tags, or
// activities.tags (tag ownership lives in the automation rule).
//
// Requires TEST_DATABASE_URL to be set; the whole suite is skipped otherwise.

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func retractTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := testdb.RequireSafeDSN(t)
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect to test DB: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func retractTestUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	ctx := context.Background()
	userID := uuid.New().String()
	_, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID,
		"retract_test_"+userID[:8],
		"retract_test_"+userID[:8]+"@example.com",
	)
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM activities WHERE user_id = $1", userID) //nolint:errcheck
		pool.Exec(context.Background(), "DELETE FROM tags WHERE user_id = $1", userID)       //nolint:errcheck
		pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", userID)           //nolint:errcheck
	})
	return userID
}

func retractTestActivity(t *testing.T, pool *pgxpool.Pool, userID string, initialTags []string) string {
	t.Helper()
	ctx := context.Background()
	activityID := uuid.New().String()
	now := time.Now().UTC().Truncate(time.Second)
	_, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, file_hash, tags)
		VALUES ($1, $2, 'cycling', $3, $4, $5, $6)
	`, activityID, userID, now, now.Add(30*time.Minute), uuid.New().String(), initialTags)
	if err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	return activityID
}

func retractInsertTag(t *testing.T, pool *pgxpool.Pool, userID, name string) string {
	t.Helper()
	var tagID string
	err := pool.QueryRow(context.Background(), `
		INSERT INTO tags (user_id, name, color, text_color, is_auto, category)
		VALUES ($1, $2, '#EF4444', '#FFFFFF', false, 'custom')
		ON CONFLICT (user_id, name) DO UPDATE SET name = tags.name
		RETURNING id
	`, userID, name).Scan(&tagID)
	if err != nil {
		t.Fatalf("insert tag %q: %v", name, err)
	}
	return tagID
}

func retractLinkTag(t *testing.T, pool *pgxpool.Pool, activityID, tagID, assignedBy string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
		VALUES ($1, $2, $3)
		ON CONFLICT (activity_id, tag_id) DO UPDATE SET assigned_by = EXCLUDED.assigned_by
	`, activityID, tagID, assignedBy)
	if err != nil {
		t.Fatalf("link tag: %v", err)
	}
}

// TestClearActivityIntervals_DeletesIntervalsWithoutTouchingTags verifies that
// clearActivityIntervals wipes activity_intervals while leaving tags,
// activity_tags, and activities.tags completely untouched.
func TestClearActivityIntervals_DeletesIntervalsWithoutTouchingTags(t *testing.T) {
	pool := retractTestPool(t)
	db := &database.DB{Pool: pool}
	userID := retractTestUser(t, pool)
	activityID := retractTestActivity(t, pool, userID,
		[]string{"Intervalltraining", "manual-tag"})

	intervalTagID := retractInsertTag(t, pool, userID, "Intervalltraining")
	retractLinkTag(t, pool, activityID, intervalTagID, "rule")

	if _, err := pool.Exec(context.Background(), `
		INSERT INTO activity_intervals
		    (activity_id, segment_num, start_time, end_time, duration_s, intensity)
		VALUES ($1, 1, NOW(), NOW() + INTERVAL '60 seconds', 60, 'hard')
	`, activityID); err != nil {
		t.Fatalf("seed interval: %v", err)
	}

	if err := clearActivityIntervals(t.Context(), db, activityID); err != nil {
		t.Fatal(err)
	}

	var intervalCount int
	if err := pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM activity_intervals WHERE activity_id = $1`,
		activityID).Scan(&intervalCount); err != nil {
		t.Fatalf("count intervals: %v", err)
	}
	if intervalCount != 0 {
		t.Errorf("expected 0 intervals after clearActivityIntervals, got %d", intervalCount)
	}

	var remainingLinks int
	if err := pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM activity_tags WHERE activity_id = $1 AND tag_id = $2
	`, activityID, intervalTagID).Scan(&remainingLinks); err != nil {
		t.Fatalf("count links: %v", err)
	}
	if remainingLinks != 1 {
		t.Errorf("expected rule-assigned interval tag link to remain untouched, got %d", remainingLinks)
	}

	var remainingTags []string
	if err := pool.QueryRow(context.Background(),
		`SELECT COALESCE(tags, '{}') FROM activities WHERE id = $1`,
		activityID).Scan(&remainingTags); err != nil {
		t.Fatalf("fetch tags: %v", err)
	}
	if !slices.Contains(remainingTags, "Intervalltraining") || !slices.Contains(remainingTags, "manual-tag") {
		t.Errorf("activities.tags modified unexpectedly: %v", remainingTags)
	}
}

// TestExtractIntervalsFromSplits_DoesNotWriteTags verifies that Tier-1 split
// extraction persists activity_intervals without creating or linking tags.
func TestExtractIntervalsFromSplits_DoesNotWriteTags(t *testing.T) {
	pool := retractTestPool(t)
	db := &database.DB{Pool: pool}
	userID := retractTestUser(t, pool)
	activityID := retractTestActivity(t, pool, userID, []string{})
	now := time.Now().UTC().Truncate(time.Second)

	for i, st := range []string{"interval_warmup", "interval_active", "interval_rest"} {
		start := now.Add(time.Duration(i*60) * time.Second)
		end := start.Add(60 * time.Second)
		if _, err := pool.Exec(context.Background(), `
			INSERT INTO activity_splits (activity_id, message_index, split_type, start_time, end_time, total_elapsed_time_s)
			VALUES ($1, $2, $3, $4, $5, 60)
		`, activityID, i, st, start, end); err != nil {
			t.Fatalf("seed split %d: %v", i, err)
		}
	}

	count, err := extractIntervalsFromSplits(context.Background(), db, activityID, userID)
	if err != nil {
		t.Fatalf("extractIntervalsFromSplits: %v", err)
	}
	if count != 3 {
		t.Fatalf("extracted interval count = %d, want 3", count)
	}

	var tagCount int
	if err := pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM tags WHERE user_id = $1 AND name = 'Intervalltraining'`,
		userID).Scan(&tagCount); err != nil {
		t.Fatalf("count tags: %v", err)
	}
	if tagCount != 0 {
		t.Fatalf("extractIntervalsFromSplits must not create Intervalltraining tag, found %d", tagCount)
	}

	var actTags []string
	if err := pool.QueryRow(context.Background(),
		`SELECT COALESCE(tags, '{}') FROM activities WHERE id = $1`,
		activityID).Scan(&actTags); err != nil {
		t.Fatalf("read activities.tags: %v", err)
	}
	if len(actTags) != 0 {
		t.Fatalf("activities.tags = %v, want empty", actTags)
	}
}

func TestRunStreamEnrichmentPropagatesIntervalCleanupFailure(t *testing.T) {
	pool := retractTestPool(t)
	ctx := t.Context()
	userID := retractTestUser(t, pool)
	id := retractTestActivity(t, pool, userID, []string{})
	if _, err := pool.Exec(ctx, `INSERT INTO activity_streams (activity_id, time) VALUES ($1, now())`, id); err != nil {
		t.Fatal(err)
	}
	cfg := pool.Config()
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	readOnly, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	db := &database.DB{Pool: readOnly}
	for _, strict := range []bool{false, true} {
		err := RunStreamEnrichment(ctx, db, userID, id, StreamEnrichmentSettings{
			EnableIntervalDetection: true, FailOnModuleError: strict,
		})
		if err == nil || !strings.Contains(err.Error(), "intervals: clear stale evidence") {
			t.Fatalf("strict=%t: expected interval cleanup failure, got %v", strict, err)
		}
	}
}

func TestRecommendedIntervalRuleIsOptionalAndAdditive(t *testing.T) {
	pool := retractTestPool(t)
	ctx := t.Context()
	db := &database.DB{Pool: pool}
	userID := retractTestUser(t, pool)
	db.SeedRecommendedRules(ctx, userID)
	id := retractTestActivity(t, pool, userID, []string{})
	if _, err := pool.Exec(ctx, `INSERT INTO activity_intervals
		(activity_id, segment_num, start_time, end_time, duration_s, intensity)
		VALUES ($1, 1, now(), now()+interval '60 seconds',60,'hard')`, id); err != nil {
		t.Fatal(err)
	}
	all, err := db.ListRules(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	for i := range all {
		if all[i].Name != "Intervalltraining" || all[i].IsSystem {
			continue
		}
		rule := all[i : i+1]
		apply := func(enabled, want bool) {
			t.Helper()
			rule[0].IsActive = enabled
			if _, err := automation.ApplyRulesToActivity(ctx, db, id, userID, rule, automation.Enriched); err != nil {
				t.Fatal(err)
			}
			var linked bool
			if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM activity_tags a JOIN tags t ON t.id=a.tag_id
				WHERE a.activity_id=$1 AND t.user_id=$2 AND t.name='Intervalltraining' AND a.assigned_by='rule')`, id, userID).Scan(&linked); err != nil || linked != want {
				t.Fatalf("enabled=%v linked=%v want=%v err=%v", enabled, linked, want, err)
			}
		}
		apply(false, false)
		apply(true, true)
		if err := enrichStreamIntervalsHeuristic(ctx, db, userID, id, nil, false); err != nil {
			t.Fatal(err)
		}
		apply(true, true)
		return
	}
	t.Fatal("recommended interval rule missing")
}
