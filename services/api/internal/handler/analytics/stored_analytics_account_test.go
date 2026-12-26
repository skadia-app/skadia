package analytics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

type storedAnalyticsTxTracer struct {
	mu           sync.Mutex
	sqls         []string
	afterQuery   func(sql string)
	cancelOnSQL  string
	cancelFunc   context.CancelFunc
	canceledOnce bool
}

func (tr *storedAnalyticsTxTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sql := strings.Join(strings.Fields(data.SQL), " ")
	tr.mu.Lock()
	tr.sqls = append(tr.sqls, sql)
	if tr.cancelOnSQL != "" && !tr.canceledOnce && strings.Contains(sql, tr.cancelOnSQL) {
		tr.canceledOnce = true
		cancel := tr.cancelFunc
		tr.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return ctx
	}
	tr.mu.Unlock()
	return ctx
}

func (tr *storedAnalyticsTxTracer) TraceQueryEnd(_ context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	tr.mu.Lock()
	var last string
	if len(tr.sqls) > 0 {
		last = tr.sqls[len(tr.sqls)-1]
	}
	hook := tr.afterQuery
	tr.mu.Unlock()
	if hook != nil && last != "" {
		hook(last)
	}
}

func (tr *storedAnalyticsTxTracer) reset() {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.sqls = nil
	tr.afterQuery = nil
	tr.cancelOnSQL = ""
	tr.cancelFunc = nil
	tr.canceledOnce = false
}

func (tr *storedAnalyticsTxTracer) snapshot() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	out := make([]string, len(tr.sqls))
	copy(out, tr.sqls)
	return out
}

func storedAnalyticsRestrictedPool(t *testing.T, fixture *pgxpool.Pool, tracer pgx.QueryTracer) (*pgxpool.Pool, string) {
	t.Helper()
	cfg := fixture.Config()
	cfg.MaxConns = 1
	cfg.ConnConfig.Tracer = tracer
	readonlyRole := dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database)
	requestRole := dbrole.ForDatabase(dbrole.Request, cfg.ConnConfig.Database)
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{readonlyRole}.Sanitize())
		return err
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, requestRole
}

func assertSingleRRRORequestTx(t *testing.T, label string, sqls []string, requestRole string) {
	t.Helper()
	var begins, commits, binds, roleSwitches int
	for _, s := range sqls {
		lower := strings.ToLower(s)
		switch {
		case strings.HasPrefix(lower, "begin isolation level repeatable read read only"):
			begins++
		case lower == "commit":
			commits++
		case strings.Contains(lower, "set_config('app.current_user_id'"):
			binds++
		case strings.Contains(s, "SET LOCAL ROLE") && strings.Contains(s, requestRole):
			roleSwitches++
		}
	}
	if begins != 1 || commits != 1 || binds != 1 || roleSwitches != 1 {
		t.Fatalf("%s: expected 1 RR/RO bound request tx (begins=%d commits=%d binds=%d roleSwitches=%d); sqls=%v",
			label, begins, commits, binds, roleSwitches, sqls)
	}
}

type connCheckInvalidator struct {
	pool           *pgxpool.Pool
	calls          []string
	acquiredAtCall []int32
}

func (c *connCheckInvalidator) PublishAnalyticsInvalidate(userID string) error {
	c.calls = append(c.calls, userID)
	c.acquiredAtCall = append(c.acquiredAtCall, c.pool.Stat().AcquiredConns())
	return nil
}

func TestStoredAnalyticsSingleRRROTransactionAndReadinessSnapshot(t *testing.T) {
	ownerPool := testdb.Open(t)
	tracer := &storedAnalyticsTxTracer{}
	pool, requestRole := storedAnalyticsRestrictedPool(t, ownerPool, tracer)

	uid := uuid.NewString()
	actID := uuid.NewString()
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
	if _, err := ownerPool.Exec(t.Context(), `INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'running', now())`, actID, uid); err != nil {
		t.Fatal(err)
	}
	prefTime := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	if _, err := ownerPool.Exec(t.Context(), `INSERT INTO user_readiness_preferences (user_id, preferred_source, updated_at) VALUES ($1, 'skadia', $2)`, uid, prefTime); err != nil {
		t.Fatal(err)
	}
	expires := time.Now().UTC().Add(4 * time.Hour)
	readinessBody := `{"refused":false,"score":81,"level":"optimal","factors":[],"missing_factors":[],"computed_at":"2026-02-01T10:05:00Z","data_window_end":null,"preferences_version":"` + prefTime.Format(time.RFC3339Nano) + `","confidence":"high","recommendation_code":null,"signal_modifier":null,"degraded":null}`
	if _, err := ownerPool.Exec(t.Context(), `INSERT INTO analytics_cache (user_id, cache_key, computed_at, expires_at, data)
		VALUES ($1, 'readiness', now() - interval '10 minutes', $2, $3::jsonb),
		       ($1, 'clusters', now(), $2, '{"ok":true}'::jsonb)`, uid, expires, readinessBody); err != nil {
		t.Fatal(err)
	}
	if _, err := ownerPool.Exec(t.Context(), `INSERT INTO user_daily_features (user_id, date, activity_id, feature_key, value_num, value_json)
		VALUES ($1, '2026-02-01', $2, 'hrv.rmssd', 51.2, NULL),
		       ($1, '2026-02-01', $2, 'tsfel.full_blob', NULL, '{"f":1}'::jsonb)`, uid, actID); err != nil {
		t.Fatal(err)
	}

	inv := &connCheckInvalidator{pool: pool}
	h := NewHandler(&database.DB{Pool: pool}, inv)

	// 1. Verify cache GET, feature GETs, and readiness GET each use exactly 1 RR/RO request tx.
	for _, tc := range []struct {
		name string
		fn   http.HandlerFunc
		path string
	}{
		{"clusters", h.GetInsightsClusters, "/analytics/insights/clusters"},
		{"hrv-extended", h.GetHRVExtended, "/analytics/hrv-extended?activity_id=" + actID},
		{"features", h.GetActivityFeatures, "/analytics/features?activity_id=" + actID},
		{"readiness", h.GetReadiness, "/analytics/readiness"},
	} {
		tracer.reset()
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
		rr := httptest.NewRecorder()
		tc.fn(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: status %d, want 200; body=%s", tc.name, rr.Code, rr.Body.String())
		}
		assertSingleRRRORequestTx(t, tc.name, tracer.snapshot(), requestRole)
	}

	// 2. Snapshot consistency: commit a concurrent preference update on ownerPool
	// immediately after analytics_cache is read inside GetReadiness. Inside a single
	// REPEATABLE READ snapshot, GetReadiness must still see the matching prefTime
	// and serve fresh (not degraded).
	tracer.reset()
	var updatedConcurrently bool
	tracer.afterQuery = func(sql string) {
		if !updatedConcurrently && strings.Contains(sql, "FROM public.analytics_cache") {
			updatedConcurrently = true
			if _, err := ownerPool.Exec(context.Background(),
				`UPDATE user_readiness_preferences SET updated_at = $2 WHERE user_id = $1`,
				uid, prefTime.Add(2*time.Hour)); err != nil {
				t.Errorf("concurrent preference update: %v", err)
			}
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/analytics/readiness", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.GetReadiness(rr, req)
	if !updatedConcurrently {
		t.Fatal("expected concurrent preference update hook to fire after analytics_cache query")
	}
	if rr.Code != http.StatusOK {
		t.Fatalf("readiness snapshot status %d: %s", rr.Code, rr.Body.String())
	}
	var snapResp map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &snapResp); err != nil {
		t.Fatal(err)
	}
	if snapResp["degraded"] != nil {
		t.Fatalf("readiness saw mid-request preference update (not a single RR snapshot): %s", rr.Body.String())
	}
	assertSingleRRRORequestTx(t, "readiness snapshot", tracer.snapshot(), requestRole)

	// 3. Next GetReadiness sees the committed newer preference, triggers invalidation,
	// AND must have already released the DB connection before PublishAnalyticsInvalidate runs.
	tracer.reset()
	inv.calls = nil
	inv.acquiredAtCall = nil
	req = httptest.NewRequest(http.MethodGet, "/analytics/readiness", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr = httptest.NewRecorder()
	h.GetReadiness(rr, req)
	var degradedResp map[string]any
	if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &degradedResp) != nil || degradedResp["degraded"] != "service_unavailable" {
		t.Fatalf("expected degraded readiness after committed pref update, got %d %s", rr.Code, rr.Body.String())
	}
	if len(inv.calls) != 1 || inv.calls[0] != uid {
		t.Fatalf("expected 1 invalidation call, got %v", inv.calls)
	}
	if inv.acquiredAtCall[0] != 0 {
		t.Fatalf("DB connection was still held during PublishAnalyticsInvalidate (acquired=%d)", inv.acquiredAtCall[0])
	}

	// 3b. Cache-miss invalidation also runs only after releasing the DB connection.
	tracer.reset()
	inv.calls = nil
	inv.acquiredAtCall = nil
	missUID := uuid.NewString()
	req = httptest.NewRequest(http.MethodGet, "/analytics/readiness", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, missUID))
	rr = httptest.NewRecorder()
	h.GetReadiness(rr, req)
	if rr.Code != http.StatusOK || len(inv.calls) != 1 || inv.calls[0] != missUID {
		t.Fatalf("expected cache-miss refusal + invalidation, got %d calls=%v", rr.Code, inv.calls)
	}
	if inv.acquiredAtCall[0] != 0 {
		t.Fatalf("DB connection was still held during cache-miss PublishAnalyticsInvalidate (acquired=%d)", inv.acquiredAtCall[0])
	}
	assertSingleRRRORequestTx(t, "readiness cache miss", tracer.snapshot(), requestRole)

	// 4. Failure on user_readiness_preferences inside GetReadiness must return 500,
	// never mask the error as "preferences match".
	tracer.reset()
	failCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tracer.cancelOnSQL = "user_readiness_preferences"
	tracer.cancelFunc = cancel
	req = httptest.NewRequest(http.MethodGet, "/analytics/readiness", nil)
	req = req.WithContext(context.WithValue(failCtx, middleware.UserIDKey, uid))
	rr = httptest.NewRecorder()
	h.GetReadiness(rr, req)
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("preference read failure in GetReadiness must return 500 (not mask error), got %d: %s", rr.Code, rr.Body.String())
	}

	// 5. Failure on user_daily_features inside GetHRVExtended and GetActivityFeatures
	// must return 500, never mask as 404 or empty features.
	for _, tc := range []struct {
		name string
		fn   http.HandlerFunc
		path string
	}{
		{"hrv-extended", h.GetHRVExtended, "/analytics/hrv-extended?activity_id=" + actID},
		{"features", h.GetActivityFeatures, "/analytics/features?activity_id=" + actID},
	} {
		tracer.reset()
		fCtx, fCancel := context.WithCancel(t.Context())
		tracer.cancelOnSQL = "user_daily_features"
		tracer.cancelFunc = fCancel
		req = httptest.NewRequest(http.MethodGet, tc.path, nil)
		req = req.WithContext(context.WithValue(fCtx, middleware.UserIDKey, uid))
		rr = httptest.NewRecorder()
		tc.fn(rr, req)
		fCancel()
		if rr.Code != http.StatusInternalServerError {
			t.Fatalf("%s failure must return 500, got %d: %s", tc.name, rr.Code, rr.Body.String())
		}
	}
}
