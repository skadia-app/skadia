package handler

// Unit tests for GetSettingsLimits — no DB required.

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func newLimitsHandler(t *testing.T, overrides map[string]string) *Handler {
	t.Helper()
	defaults := map[string]string{
		"library.user_map_layer_limit":                "50",
		"library.user_map_layer_rate_limit_per_10min": "60",
	}
	maps.Copy(defaults, overrides)
	return &Handler{
		Settings: settings.NewStoreForTest(defaults),
	}
}

func TestGetSettingsLimits_Authed(t *testing.T) {
	h := newLimitsHandler(t, nil)
	uid := uuid.New().String()

	req := httptest.NewRequest(http.MethodGet, "/settings/limits", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.GetSettingsLimits(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]int
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["user_map_layer_limit"] != 50 {
		t.Errorf("user_map_layer_limit: want 50, got %d", resp["user_map_layer_limit"])
	}
	if resp["user_map_layer_rate_limit_per_10min"] != 60 {
		t.Errorf("user_map_layer_rate_limit_per_10min: want 60, got %d", resp["user_map_layer_rate_limit_per_10min"])
	}
}

func TestGetSettingsLimits_CustomValues(t *testing.T) {
	h := newLimitsHandler(t, map[string]string{
		"library.user_map_layer_limit":                "25",
		"library.user_map_layer_rate_limit_per_10min": "10",
	})
	uid := uuid.New().String()

	req := httptest.NewRequest(http.MethodGet, "/settings/limits", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.GetSettingsLimits(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp map[string]int
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["user_map_layer_limit"] != 25 {
		t.Errorf("user_map_layer_limit: want 25, got %d", resp["user_map_layer_limit"])
	}
	if resp["user_map_layer_rate_limit_per_10min"] != 10 {
		t.Errorf("user_map_layer_rate_limit_per_10min: want 10, got %d", resp["user_map_layer_rate_limit_per_10min"])
	}
}

func TestGetMeIncludesLocaleAndUnits(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	uid := insertTestUser(t, pool)

	if _, err := pool.Exec(context.Background(),
		`UPDATE users SET locale = 'fr', units = 'imperial' WHERE id = $1`, uid); err != nil {
		t.Fatalf("set user preferences: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.GetMe(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Locale string `json:"locale"`
		Units  string `json:"units"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Locale != "fr" {
		t.Fatalf("locale = %q, want fr", resp.Locale)
	}
	if resp.Units != "imperial" {
		t.Fatalf("units = %q, want imperial", resp.Units)
	}
}

func TestUpdateMePersistsLocaleAndUnits(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	uid := insertTestUser(t, pool)

	req := httptest.NewRequest(http.MethodPatch, "/api/v1/me",
		strings.NewReader(`{"locale":"it","units":"imperial"}`))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.UpdateMe(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Locale string `json:"locale"`
		Units  string `json:"units"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Locale != "it" || resp.Units != "imperial" {
		t.Fatalf("response locale/units = %q/%q, want it/imperial", resp.Locale, resp.Units)
	}

	var locale, units string
	if err := pool.QueryRow(context.Background(),
		`SELECT locale, units FROM users WHERE id = $1`, uid).Scan(&locale, &units); err != nil {
		t.Fatalf("select user preferences: %v", err)
	}
	if locale != "it" || units != "imperial" {
		t.Fatalf("stored locale/units = %q/%q, want it/imperial", locale, units)
	}
}

func TestUpdateMeCurrencyIsOptional(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	uid := insertTestUser(t, pool)

	for _, step := range []struct {
		body string
		want string
	}{
		{body: `{"units":"metric"}`},
		{body: `{"currency":"CHF"}`, want: "CHF"},
		{body: `{"units":"imperial"}`, want: "CHF"},
		{body: `{"currency":""}`},
	} {
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/me", strings.NewReader(step.body))
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
		rr := httptest.NewRecorder()
		h.UpdateMe(rr, req)
		var resp struct {
			Currency *string `json:"currency"`
		}
		if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil || rr.Code != http.StatusOK {
			t.Fatalf("%s: status %d, %v", step.body, rr.Code, err)
		}
		if got := resp.Currency; (got == nil) != (step.want == "") || got != nil && *got != step.want {
			t.Fatalf("%s: currency = %v, want %q", step.body, got, step.want)
		}
	}
}

func TestUpdateMeRejectsInvalidLocaleAndUnits(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	uid := insertTestUser(t, pool)

	tests := []struct {
		name string
		body string
	}{
		{name: "locale", body: `{"locale":"pt"}`},
		{name: "units", body: `{"units":"nautical"}`},
		{name: "currency", body: `{"currency":"ABC"}`},
		{name: "timezone_empty", body: `{"timezone":""}`},
		{name: "timezone_local", body: `{"timezone":"Local"}`},
		{name: "timezone_unknown", body: `{"timezone":"Mars/Base"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPatch, "/api/v1/me", strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")
			req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
			rr := httptest.NewRecorder()
			h.UpdateMe(rr, req)

			if rr.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestGetAndUpdateMeTimezone(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	uid := insertTestUser(t, pool)

	// Default timezone on GET /api/v1/me.
	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	getReq = getReq.WithContext(context.WithValue(getReq.Context(), middleware.UserIDKey, uid))
	getRR := httptest.NewRecorder()
	h.GetMe(getRR, getReq)
	if getRR.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/me: expected 200, got %d: %s", getRR.Code, getRR.Body.String())
	}
	type profileCalendar struct {
		Timezone     string                    `json:"timezone"`
		AccountToday string                    `json:"account_today"`
		Presets      map[string]calendar.Range `json:"date_presets"`
	}
	var getResp profileCalendar
	if err := json.NewDecoder(getRR.Body).Decode(&getResp); err != nil {
		t.Fatalf("decode GET response: %v", err)
	}
	if getResp.Timezone != "UTC" {
		t.Fatalf("default timezone = %q, want UTC", getResp.Timezone)
	}

	// Update timezone via PATCH /api/v1/me.
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/v1/me",
		strings.NewReader(`{"timezone":"Europe/Berlin"}`))
	patchReq.Header.Set("Content-Type", "application/json")
	patchReq = patchReq.WithContext(context.WithValue(patchReq.Context(), middleware.UserIDKey, uid))
	patchRR := httptest.NewRecorder()
	h.UpdateMe(patchRR, patchReq)
	if patchRR.Code != http.StatusOK {
		t.Fatalf("PATCH /api/v1/me: expected 200, got %d: %s", patchRR.Code, patchRR.Body.String())
	}
	var patchResp profileCalendar
	if err := json.NewDecoder(patchRR.Body).Decode(&patchResp); err != nil {
		t.Fatalf("decode PATCH response: %v", err)
	}
	if patchResp.Timezone != "Europe/Berlin" {
		t.Fatalf("response timezone = %q, want Europe/Berlin", patchResp.Timezone)
	}

	for method, rr := range map[string]*httptest.ResponseRecorder{"GET": getRR, "PATCH": patchRR} {
		if got := rr.Result().Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s /api/v1/me: Cache-Control = %q, want no-store", method, got)
		}
	}
	for _, resp := range []profileCalendar{getResp, patchResp} {
		today, err := time.Parse(time.DateOnly, resp.AccountToday)
		if err != nil || !maps.Equal(resp.Presets, calendar.Presets(today)) {
			t.Errorf("inconsistent profile calendar: %+v", resp)
		}
	}

	var stored string
	if err := pool.QueryRow(context.Background(),
		`SELECT timezone FROM users WHERE id = $1`, uid).Scan(&stored); err != nil {
		t.Fatalf("select users.timezone: %v", err)
	}
	if stored != "Europe/Berlin" {
		t.Fatalf("stored users.timezone = %q, want Europe/Berlin", stored)
	}
}

func patchMe(t *testing.T, h *Handler, uid, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/me", strings.NewReader(body))
	req = req.WithContext(context.WithValue(t.Context(), middleware.UserIDKey, uid))
	rr := httptest.NewRecorder()
	h.UpdateMe(rr, req)
	return rr
}

func TestUpdateMeTimezoneQueuesMovedTrainingDays(t *testing.T) {
	e := newTrainingDayEnv(t)
	e.checkDays(t, 125, 0)
	other := newTrainingDayEnv(t)

	// The queue row commits with the zone: nothing depends on this process.
	if rr := patchMe(t, e.h, e.uid, `{"timezone":"Europe/Berlin"}`); rr.Code != http.StatusOK {
		t.Fatalf("change zone: %d %s", rr.Code, rr.Body.String())
	}
	e.checkQueued(t, e.moving)
	other.checkQueued(t)
	drainQueuedRecompute(t, t.Context(), e.h, e.uid)
	e.checkDays(t, 25, 100) // Only the activity without a recorded zone moves.

	for _, body := range []string{
		`{"timezone":"Europe/Berlin"}`, // unchanged
		`{"units":"imperial"}`,
		`{"timezone":"Europe/Vienna"}`, // another zone with the same days
	} {
		if rr := patchMe(t, e.h, e.uid, body); rr.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", body, rr.Code, rr.Body.String())
		}
		e.checkQueued(t)
	}
}

// Cached results can depend on the account's current day.
func TestUpdateMeTimezoneDropsAnalyticsCache(t *testing.T) {
	e, other := newTrainingDayEnv(t), newTrainingDayEnv(t)
	for _, uid := range []string{e.uid, other.uid} {
		if _, err := e.h.DB.Pool.Exec(t.Context(), `
			INSERT INTO analytics_cache (user_id, cache_key, data) VALUES ($1, 'test', '{}')`, uid); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct {
		body string
		want int
	}{{`{"units":"imperial"}`, 2}, {`{"timezone":"Europe/Berlin"}`, 1}} {
		if rr := patchMe(t, e.h, e.uid, step.body); rr.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", step.body, rr.Code, rr.Body.String())
		}
		var n int
		if err := e.h.DB.Pool.QueryRow(t.Context(),
			`SELECT count(*) FROM analytics_cache WHERE user_id = ANY($1::uuid[])`, []string{e.uid, other.uid}).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != step.want {
			t.Errorf("%s: %d cached results, want %d", step.body, n, step.want)
		}
	}
}

// An open transaction that stored a row of the user holds a key-share lock on
// the user until it commits.
func TestUpdateMeTimezoneDoesNotWaitForReferences(t *testing.T) {
	e := newTrainingDayEnv(t)
	tx, err := e.h.DB.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context())) //nolint:errcheck
	if _, err := tx.Exec(t.Context(), `SELECT 1 FROM users WHERE id = $1 FOR KEY SHARE`, e.uid); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	zone := "Europe/Berlin"
	if err := e.h.DB.UpdateAccount(ctx, e.uid, database.AccountUpdate{Timezone: &zone}); err != nil {
		t.Fatalf("zone change next to an open reference: %v", err)
	}
}

// A zone only one side knows must not reach users.timezone.
func TestUpdateMeRejectsUnknownTimezone(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	uid := insertTestUser(t, pool)
	for _, zone := range []string{"", "Local", "local", "localtime", "Nowhere/Land", "+02:00", "UTC+3"} {
		rr := patchMe(t, h, uid, `{"units":"imperial","timezone":"`+zone+`"}`)
		if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "invalid_timezone") {
			t.Errorf("zone %q: %d %s", zone, rr.Code, rr.Body.String())
		}
	}
	var zone, units string
	if err := pool.QueryRow(t.Context(), `SELECT timezone, units FROM users WHERE id = $1`, uid).Scan(&zone, &units); err != nil {
		t.Fatal(err)
	}
	if zone != "UTC" || units != "metric" {
		t.Fatalf("rejected update stored zone %q, units %q", zone, units)
	}
}

// A zone another release or a restored archive left behind must not lock the
// account out of a valid one.
func TestUpdateMeReplacesUnknownStoredTimezone(t *testing.T) {
	e := newTrainingDayEnv(t)
	for _, broken := range []string{"", "Mars/Base"} {
		if _, err := e.h.DB.Pool.Exec(t.Context(), `UPDATE users SET timezone = $2 WHERE id = $1`, e.uid, broken); err != nil {
			t.Fatal(err)
		}
		if rr := patchMe(t, e.h, e.uid, `{"timezone":"Europe/Berlin"}`); rr.Code != http.StatusOK {
			t.Fatalf("replace account zone %q: %d %s", broken, rr.Code, rr.Body.String())
		}
		e.checkQueued(t, e.moving)
		drainQueuedRecompute(t, t.Context(), e.h, e.uid)
		e.checkDays(t, 25, 100)
	}
}

// Without recorded zones, the load of a multisport activity counts for its day in
// the zone of the account, and once although the whole has a load as well.
func TestTimezoneChangeMovesMultisportActivity(t *testing.T) {
	e := newTrainingDayEnv(t)
	if _, err := e.h.DB.Pool.Exec(t.Context(), `
		INSERT INTO activities (user_id, sport_type, started_at, parent_id, moving_time_s, avg_power_w, computed_tss)
		VALUES ($1, 'cycling', $2, $3, 3600, 200, 100)`, e.uid, e.start, e.moving); err != nil {
		t.Fatal(err)
	}
	if rr := patchMe(t, e.h, e.uid, `{"timezone":"Europe/Berlin"}`); rr.Code != http.StatusOK {
		t.Fatalf("change zone: %d %s", rr.Code, rr.Body.String())
	}
	drainQueuedRecompute(t, t.Context(), e.h, e.uid)
	e.checkDays(t, 25, 100)
}

// waitForBlocked waits until another backend waits for a lock that pid holds.
func waitForBlocked(t *testing.T, pool *pgxpool.Pool, pid uint32) (blocked uint32) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		err := pool.QueryRow(t.Context(), `SELECT pid FROM pg_stat_activity
			WHERE datname = current_database() AND $1 = ANY(pg_blocking_pids(pid)) LIMIT 1`, int32(pid)).Scan(&blocked)
		if err == nil {
			return blocked
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
	}
	t.Fatal("nothing waits for the lock")
	return 0
}

// Other writers take the user's row and queue rows in either order. A zone
// change that meets one of them must let it finish and then succeed itself.
func TestUpdateMeTimezoneNextToOtherWriters(t *testing.T) {
	changeZone := func(t *testing.T, e *trainingDayEnv) <-chan error {
		done := make(chan error, 1)
		go func() {
			zone := "Europe/Berlin"
			done <- e.h.DB.UpdateAccount(t.Context(), e.uid, database.AccountUpdate{Timezone: &zone})
		}()
		return done
	}
	begin := func(t *testing.T, e *trainingDayEnv) pgx.Tx {
		tx, err := e.h.DB.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
		return tx
	}

	// The delete queues the activity whose value comes from the deleted one,
	// then updates the user's row.
	t.Run("delete", func(t *testing.T) {
		e := newTrainingDayEnv(t)
		if _, err := e.h.DB.Pool.Exec(t.Context(), `
			INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin, source_activity_id, applied_value)
			VALUES ($1, $2, 'distance', 'group', 'user', $3, 1)`, e.moving, e.uid, e.fixed); err != nil {
			t.Fatal(err)
		}
		// Holds the delete between the two.
		gate := begin(t, e)
		if _, err := gate.Exec(t.Context(), `
			SELECT 1 FROM activity_value_decisions WHERE source_activity_id = $1 FOR SHARE`, e.fixed); err != nil {
			t.Fatal(err)
		}
		deleted := make(chan error, 1)
		go func() { deleted <- e.h.DB.DeleteActivity(t.Context(), e.uid, e.fixed) }()
		deleting := waitForBlocked(t, e.h.DB.Pool, gate.Conn().PgConn().PID())
		changed := changeZone(t, e)
		waitForBlocked(t, e.h.DB.Pool, deleting)
		if err := gate.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-deleted; err != nil {
			t.Errorf("delete: %v", err)
		}
		if err := <-changed; err != nil {
			t.Errorf("zone change: %v", err)
		}
		e.checkQueued(t, e.moving)
	})

	// The deleted activity is itself one the zone change queues.
	t.Run("delete a moved activity", func(t *testing.T) {
		e := newTrainingDayEnv(t)
		tx := begin(t, e)
		if _, err := tx.Exec(t.Context(), `SELECT 1 FROM activities WHERE id = $1 FOR UPDATE`, e.moving); err != nil {
			t.Fatal(err)
		}
		changed := changeZone(t, e)
		waitForBlocked(t, e.h.DB.Pool, tx.Conn().PgConn().PID())
		if _, err := tx.Exec(t.Context(), `DELETE FROM activities WHERE id = $1`, e.moving); err != nil {
			t.Errorf("delete: %v", err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Error(err)
		}
		if err := <-changed; err != nil {
			t.Errorf("zone change: %v", err)
		}
		e.checkQueued(t)
	})

	// A changed recording window updates the user's row, then queues the
	// activity.
	t.Run("recording window", func(t *testing.T) {
		e := newTrainingDayEnv(t)
		tx := begin(t, e)
		if _, err := tx.Exec(t.Context(), `UPDATE activities SET ended_at = started_at + interval '1 hour' WHERE id = $1`, e.moving); err != nil {
			t.Fatal(err)
		}
		changed := changeZone(t, e)
		waitForBlocked(t, e.h.DB.Pool, tx.Conn().PgConn().PID())
		if _, err := database.QueueWindowChangeTx(t.Context(), tx, database.TotalsChange{ActivityID: e.moving, UserID: e.uid}); err != nil {
			t.Errorf("queue the changed window: %v", err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Error(err)
		}
		if err := <-changed; err != nil {
			t.Errorf("zone change: %v", err)
		}
		e.checkQueued(t, e.moving)
	})
}

// An activity whose recorded zone the database does not know follows the
// account zone.
func TestUpdateMeTimezoneMovesUnknownActivityZone(t *testing.T) {
	e := newTrainingDayEnv(t)
	if _, err := e.h.DB.Pool.Exec(t.Context(), `UPDATE activities SET timezone = 'Mars/Base' WHERE id = $1`, e.moving); err != nil {
		t.Fatal(err)
	}
	if rr := patchMe(t, e.h, e.uid, `{"timezone":"Europe/Berlin"}`); rr.Code != http.StatusOK {
		t.Fatalf("change zone: %d %s", rr.Code, rr.Body.String())
	}
	e.checkQueued(t, e.moving)
	drainQueuedRecompute(t, t.Context(), e.h, e.uid)
	e.checkDays(t, 25, 100)
}

func TestGetMeDistinguishesFailedProfileRead(t *testing.T) {
	pool := fusionTestPool(t)
	uid := insertTestUser(t, pool)
	broken := hookedTestPool(t, queryHook{text: "FROM users WHERE id", fail: func(string) bool { return true }})
	for _, tc := range []struct {
		pool *pgxpool.Pool
		user string
		want int
	}{
		{pool, uuid.NewString(), http.StatusUnauthorized}, {broken, uid, http.StatusInternalServerError},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
		w := httptest.NewRecorder()
		newTestHandler(t, tc.pool).GetMe(w, r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, tc.user)))
		if w.Code != tc.want || strings.Contains(w.Body.String(), "account_today") {
			t.Errorf("want %d without a day, got %d: %s", tc.want, w.Code, w.Body.String())
		}
	}
}
