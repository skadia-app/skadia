package database

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func storedAnalyticsRestrictedDB(t *testing.T, fixture *pgxpool.Pool) *DB {
	t.Helper()
	cfg := fixture.Config()
	cfg.MaxConns = 1
	role := dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database)
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{role}.Sanitize())
		return err
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &DB{Pool: pool}
}

func TestStoredAnalyticsReadsRejectInvalidAccountID(t *testing.T) {
	db := storedAnalyticsRestrictedDB(t, testdb.Open(t))
	actID := uuid.NewString()
	for _, bad := range []string{"", "not-a-uuid", uuid.Nil.String()} {
		if _, err := db.GetAnalyticsCache(t.Context(), bad, "clusters"); err == nil || errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("GetAnalyticsCache(%q) err = %v, want account validation error", bad, err)
		}
		if _, err := db.GetUserReadinessPreference(t.Context(), bad); err == nil {
			t.Fatalf("GetUserReadinessPreference(%q) expected error", bad)
		}
		if _, err := db.GetReadinessSnapshot(t.Context(), bad); err == nil {
			t.Fatalf("GetReadinessSnapshot(%q) expected error", bad)
		}
		if _, err := db.GetOwnedActivityHRVExtended(t.Context(), bad, actID); err == nil || errors.Is(err, ErrActivityNotFound) {
			t.Fatalf("GetOwnedActivityHRVExtended(%q) err = %v, want account validation error", bad, err)
		}
		if _, _, err := db.GetOwnedActivityFeatures(t.Context(), bad, actID); err == nil || errors.Is(err, ErrActivityNotFound) {
			t.Fatalf("GetOwnedActivityFeatures(%q) err = %v, want account validation error", bad, err)
		}
	}
}

func TestStoredAnalyticsReadsAccountIsolation(t *testing.T) {
	ownerPool := testdb.Open(t)
	db := storedAnalyticsRestrictedDB(t, ownerPool)

	userA, userB := uuid.NewString(), uuid.NewString()
	actA, actB := uuid.NewString(), uuid.NewString()
	for _, uid := range []string{userA, userB} {
		if _, err := ownerPool.Exec(t.Context(), `INSERT INTO users (id, username, registration_source) VALUES ($1, $1::uuid::text, 'test')`, uid); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _ = ownerPool.Exec(ctx, `DELETE FROM user_daily_features WHERE user_id = $1`, uid)
			_, _ = ownerPool.Exec(ctx, `DELETE FROM analytics_cache WHERE user_id = $1`, uid)
			_, _ = ownerPool.Exec(ctx, `DELETE FROM user_readiness_preferences WHERE user_id = $1`, uid)
			_, _ = ownerPool.Exec(ctx, `DELETE FROM activities WHERE user_id = $1`, uid)
			_, _ = ownerPool.Exec(ctx, `DELETE FROM users WHERE id = $1`, uid)
		})
	}
	if _, err := ownerPool.Exec(t.Context(), `INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'running', now()), ($3, $4, 'running', now())`, actA, userA, actB, userB); err != nil {
		t.Fatal(err)
	}
	prefTimeA := time.Date(2026, 2, 2, 10, 0, 0, 0, time.UTC)
	prefTimeB := time.Date(2026, 2, 2, 11, 0, 0, 0, time.UTC)
	if _, err := ownerPool.Exec(t.Context(), `INSERT INTO user_readiness_preferences (user_id, preferred_source, updated_at) VALUES ($1, 'skadia', $2), ($3, 'manufacturer', $4)`, userA, prefTimeA, userB, prefTimeB); err != nil {
		t.Fatal(err)
	}
	if _, err := ownerPool.Exec(t.Context(), `INSERT INTO analytics_cache (user_id, cache_key, computed_at, expires_at, data)
		VALUES ($1, 'readiness', now(), now() + interval '1 hour', '{"score":71}'::jsonb),
		       ($2, 'readiness', now(), now() + interval '1 hour', '{"score":82}'::jsonb)`, userA, userB); err != nil {
		t.Fatal(err)
	}
	// Seed own features + cross-user rows in both directions.
	if _, err := ownerPool.Exec(t.Context(), `INSERT INTO user_daily_features (user_id, date, activity_id, feature_key, value_num, value_json)
		VALUES ($1, '2026-02-02', $2, 'hrv.rmssd', 41.0, NULL),
		       ($1, '2026-02-02', $2, 'tsfel.full_blob', NULL, '{"who":"a"}'::jsonb),
		       ($3, '2026-02-02', $2, 'hrv.foreign_row', 99.0, NULL),
		       ($1, '2026-02-02', $4, 'hrv.cross_activity', 88.0, NULL),
		       ($3, '2026-02-02', $4, 'hrv.rmssd', 52.0, NULL),
		       ($3, '2026-02-02', $4, 'tsfel.full_blob', NULL, '{"who":"b"}'::jsonb)`, userA, actA, userB, actB); err != nil {
		t.Fatal(err)
	}

	// A / B / A checks on ReadinessSnapshot and OwnedActivity features.
	for _, tc := range []struct {
		uid, ownAct, foreignAct, src, who string
		rmssd                             float64
	}{
		{userA, actA, actB, "skadia", "a", 41.0},
		{userB, actB, actA, "manufacturer", "b", 52.0},
		{userA, actA, actB, "skadia", "a", 41.0},
	} {
		snap, err := db.GetReadinessSnapshot(t.Context(), tc.uid)
		if err != nil {
			t.Fatalf("GetReadinessSnapshot(%s): %v", tc.who, err)
		}
		if snap.Cache == nil || snap.Preference == nil || snap.Preference.PreferredSource == nil || *snap.Preference.PreferredSource != tc.src {
			t.Fatalf("unexpected readiness snapshot for %s: %+v", tc.who, snap)
		}
		hrv, err := db.GetOwnedActivityHRVExtended(t.Context(), tc.uid, tc.ownAct)
		if err != nil {
			t.Fatalf("GetOwnedActivityHRVExtended(%s): %v", tc.who, err)
		}
		if len(hrv.Features) != 1 || hrv.Features["rmssd"] != tc.rmssd {
			t.Fatalf("unexpected hrv features for %s: %+v", tc.who, hrv.Features)
		}
		if _, err := db.GetOwnedActivityHRVExtended(t.Context(), tc.uid, tc.foreignAct); !errors.Is(err, ErrActivityNotFound) {
			t.Fatalf("foreign hrv features err = %v, want ErrActivityNotFound", err)
		}
		blob, found, err := db.GetOwnedActivityFeatures(t.Context(), tc.uid, tc.ownAct)
		if err != nil || !found {
			t.Fatalf("GetOwnedActivityFeatures(%s): found=%v err=%v", tc.who, found, err)
		}
		var parsed map[string]string
		if err := json.Unmarshal(blob, &parsed); err != nil || parsed["who"] != tc.who {
			t.Fatalf("unexpected tsfel blob for %s: %s (%v)", tc.who, blob, err)
		}
		if _, _, err := db.GetOwnedActivityFeatures(t.Context(), tc.uid, tc.foreignAct); !errors.Is(err, ErrActivityNotFound) {
			t.Fatalf("foreign tsfel features err = %v, want ErrActivityNotFound", err)
		}
	}
}
