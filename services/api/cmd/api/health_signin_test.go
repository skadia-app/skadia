package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// healthSignInAccount is one synthetic account with values that no other
// account of the test shares.
type healthSignInAccount struct {
	id, token     string
	zone          string
	height        int
	weightAt      string // instant whose local day differs from the UTC day
	weightDay     string
	n             float64 // distinguishes every stored value
	activity      string  // has health values on its day
	bare          string  // has none
	legacyZone    string  // recorded under an older zone name
	unknownZone   string  // recorded zone that the database does not know
	storesUnknown bool    // whether the account has that activity
}

func (a healthSignInAccount) bmi() float64 {
	grams := 70000 + a.n*1000
	return float64(int(grams*10/float64(a.height*a.height)*10+0.5)) / 10
}

// The health readers answer two signed-in accounts and their API keys only
// with their own values. The handlers get a pool that cannot read profiles or
// unbound health rows, so every answer has to come from the account-bound
// transaction.
func TestHealthReadsAfterWebSignIn(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	pool, checkIdle := accountProfileReadTestPool(t, db.Pool)
	cfg := &config.Config{JWTSecret: strings.Repeat("ab", 32), JWTSecretBytes: []byte(strings.Repeat("a", 32)), AppURL: "https://skadia.test"}
	st := settings.NewStoreForTest(map[string]string{"app.url": cfg.AppURL, "auth.api_keys_enabled": "true"})
	rl := middleware.NewRateLimiter(t.Context())
	login := auth.NewHandler(db, cfg, st, &auth.Mailer{}, rl, t.Context())
	// Sign-in and credential checks use the normal pool. Both handler sets
	// with health routes only get the restricted one.
	restricted := &database.DB{Pool: pool}
	h := &handler.Handler{DB: restricted, Settings: st}
	router := buildRouter(cfg, db, st, rl, login, h, analyticshandler.NewHandler(restricted, nil), t.Context())

	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	request := func(t *testing.T, method, path, token, key string, payload any, status int) *httptest.ResponseRecorder {
		t.Helper()
		var body []byte
		if payload != nil {
			var err error
			if body, err = json.Marshal(payload); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		req := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(body))
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if key != "" {
			req.Header.Set("X-API-Key", key)
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("%s %s: HTTP %d, want %d: %s", method, path, res.Code, status, res.Body)
		}
		if method == http.MethodGet {
			checkIdle(t)
		}
		return res
	}
	const password = "synthetic health integration fixture"
	hash, err := argon2id.CreateHash(password, auth.GetArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	issueKey := func(token, scope string) string {
		t.Helper()
		issued := request(t, http.MethodPost, "/api/v1/auth/api-keys", token, "", map[string]any{"name": "Synthetic " + scope, "scopes": []string{scope}}, http.StatusCreated)
		var key struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(issued.Body.Bytes(), &key); err != nil || key.Key == "" {
			t.Fatalf("issue key: %v", err)
		}
		return key.Key
	}
	signIn := func(a healthSignInAccount) healthSignInAccount {
		t.Helper()
		a.id = uuid.NewString()
		username := "test_health_" + a.id[:8]
		email := username + "@example.test"
		exec(t, `INSERT INTO users (id,username,email,password_hash,registration_source,email_verified,is_active,timezone,height_cm)
			VALUES ($1,$2,$3,$4,'test',true,true,$5,$6)`, a.id, username, email, hash, a.zone, a.height)
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for table := range strings.FieldsSeq(`health_blood_pressure health_daily_summary health_fitness_age health_hrv_night_values
				health_readiness_scores health_sleep health_snapshots health_spo2_snapshots health_stress_snapshots
				health_training_load health_weight_entries activities`) {
				if _, err := db.Pool.Exec(ctx, "DELETE FROM "+table+" WHERE user_id=$1", a.id); err != nil {
					t.Errorf("delete synthetic rows of %s: %v", table, err)
				}
			}
			if _, err := db.Pool.Exec(ctx, `DELETE FROM users WHERE id=$1`, a.id); err != nil {
				t.Errorf("delete synthetic account: %v", err)
			}
		})
		res := request(t, http.MethodPost, "/api/v1/auth/login", "", "", map[string]string{"email": email, "password": password}, http.StatusOK)
		var decoded struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &decoded); err != nil || decoded.Token == "" {
			t.Fatalf("login did not return a session: %v", err)
		}
		a.token = decoded.Token

		n := a.n
		for _, query := range []string{
			`INSERT INTO health_daily_summary(user_id,calendar_date,total_steps,resting_heart_rate,stress_avg,body_battery_max,source_type)
				VALUES($1,'2026-06-16',10000+$2,40+$2,20+$2,60+$2,'garmin'),($1,'2026-06-17',10100+$2,50+$2,NULL,NULL,'garmin')`,
			`INSERT INTO health_sleep(user_id,calendar_date,sleep_start_utc,sleep_end_utc,deep_seconds,light_seconds,rem_seconds,score_overall,source_type)
				VALUES($1,'2026-06-16','2026-06-15T10:00:00Z','2026-06-15T18:00:00Z',3600,14400,5400,70+$2,'garmin')`,
			`INSERT INTO health_snapshots(user_id,measured_at_utc,rmssd_ms,source_type) VALUES($1,'2026-06-16T19:00:00Z',40.5+$2,'garmin')`,
			`INSERT INTO health_hrv_night_values(user_id,ts,rmssd_ms,source_type,calendar_date) VALUES($1,'2026-06-14T15:00:00Z',80.5+$2,'garmin_fit','2026-06-15')`,
			`INSERT INTO health_readiness_scores(user_id,calendar_date,score,hrv_weekly_avg_ms,source_type) VALUES($1,'2026-06-16',50+$2,45+$2,'garmin')`,
			`INSERT INTO health_training_load(user_id,calendar_date,atl_acute,source_type) VALUES($1,'2026-06-16',110.5+$2,'garmin')`,
			`INSERT INTO health_stress_snapshots(user_id,measured_at_utc,stress_level,source_type) VALUES($1,'2026-06-16T03:00:00Z',30+$2,'garmin')`,
			`INSERT INTO health_spo2_snapshots(user_id,measured_at_utc,spo2_pct,source_type) VALUES($1,'2026-06-16T03:00:00Z',90+$2,'garmin')`,
			`INSERT INTO health_blood_pressure(user_id,measured_at_utc,systolic,diastolic,source_type) VALUES($1,'2026-06-16T03:00:00Z',110+$2,70+$2,'garmin')`,
			`INSERT INTO health_fitness_age(user_id,calendar_date,fitness_age,source_type) VALUES($1,'2026-06-16',30+$2,'garmin')`,
		} {
			exec(t, query, a.id, n)
		}
		// The stored BMI belongs to another weight, so the height decides.
		exec(t, `INSERT INTO health_weight_entries(user_id,measured_at_utc,weight_g,bmi,metric_meta,source_type)
			VALUES($1,$2::text::timestamptz,70000+$3*1000,99,'{"bmi":{"weight_g":1}}','garmin')`, a.id, a.weightAt, n)
		activity := func(start, zone string, tss float64) string {
			t.Helper()
			id := uuid.NewString()
			exec(t, `INSERT INTO activities(id,user_id,sport_type,started_at,timezone,tss) VALUES($1,$2,'running',$3::text::timestamptz,NULLIF($4,''),$5)`,
				id, a.id, start, zone, tss)
			return id
		}
		// 05:00 UTC is the afternoon of the same day in Auckland and the
		// evening of the day before on the American west coast.
		a.activity = activity("2026-06-17T05:00:00Z", "", 0)
		a.bare = activity("2026-03-01T05:00:00Z", "", 0)
		a.legacyZone = activity("2026-06-17T05:00:00Z", "PST", 0)
		if a.storesUnknown {
			a.unknownZone = activity("2026-06-17T05:00:00Z", "Mars/Olympus", 0)
		}
		// The load of the day before the weekly mean of 16 June.
		activity("2026-06-15T12:00:00Z", "UTC", 70+n)
		return a
	}
	checkIdle(t)
	accounts := []healthSignInAccount{
		signIn(healthSignInAccount{zone: "Pacific/Auckland", height: 180, n: 1, weightAt: "2026-06-15T13:00:00Z", weightDay: "2026-06-16"}),
		signIn(healthSignInAccount{zone: "America/Los_Angeles", height: 160, n: 5, weightAt: "2026-06-15T03:00:00Z", weightDay: "2026-06-14"}),
	}
	accountDay := map[string]string{"Pacific/Auckland": "2026-06-17", "America/Los_Angeles": "2026-06-16"}

	const days = "?from=2026-06-01&to=2026-06-30"
	type row = map[string]any
	list := func(t *testing.T, body []byte) []row {
		t.Helper()
		var rows []row
		if err := json.Unmarshal(body, &rows); err != nil {
			t.Fatalf("decode list: %v: %s", err, body)
		}
		return rows
	}
	object := func(t *testing.T, body []byte) row {
		t.Helper()
		var value row
		if err := json.Unmarshal(body, &value); err != nil {
			t.Fatalf("decode object: %v: %s", err, body)
		}
		return value
	}
	// own reports whether every row belongs to the account and one of them
	// holds the value.
	own := func(rows []row, account healthSignInAccount, field string, want any) bool {
		found := false
		for _, r := range rows {
			if r["user_id"] != account.id {
				return false
			}
			found = found || r[field] == want
		}
		return found
	}
	point := func(rows []any, field string, want any) bool {
		for _, r := range rows {
			if p, ok := r.(row); ok && p[field] == want {
				return true
			}
		}
		return false
	}

	check := func(t *testing.T, a, other healthSignInAccount, token, key string) {
		t.Helper()
		get := func(path string, status int) []byte {
			t.Helper()
			res := request(t, http.MethodGet, path, token, key, nil, status)
			for _, foreign := range []string{other.id, other.activity} {
				if strings.Contains(res.Body.String(), foreign) {
					t.Fatalf("%s names another account: %s", path, res.Body)
				}
			}
			return res.Body.Bytes()
		}
		n := a.n
		for _, tc := range []struct {
			path, field string
			want        any
			rows        int
		}{
			{"/api/v1/health/daily-summary", "total_steps", 10000 + n, 2},
			{"/api/v1/health/sleep", "score_overall", 70 + n, 1},
			{"/api/v1/health/readiness", "score", 50 + n, 1},
			{"/api/v1/health/training-load", "atl_acute", 110.5 + n, 1},
			{"/api/v1/health/stress", "stress_level", 30 + n, 1},
			{"/api/v1/health/spo2", "spo2_pct", 90 + n, 1},
			{"/api/v1/health/blood-pressure", "systolic", 110 + n, 1},
			{"/api/v1/health/fitness-age", "fitness_age", 30 + n, 1},
			{"/api/v1/health/weight", "weight_g", 70000 + n*1000, 1},
		} {
			rows := list(t, get(tc.path+days, http.StatusOK))
			if len(rows) != tc.rows || !own(rows, a, tc.field, tc.want) {
				t.Fatalf("%s: %v, want %d own rows with %s=%v", tc.path, rows, tc.rows, tc.field, tc.want)
			}
		}
		// The local day and the BMI follow the zone and height of the account.
		weight := list(t, get("/api/v1/health/weight"+days, http.StatusOK))[0]
		if weight["calendar_date"] != a.weightDay || weight["bmi"] != a.bmi() {
			t.Fatalf("weight day and BMI = %v %v, want %s %v", weight["calendar_date"], weight["bmi"], a.weightDay, a.bmi())
		}
		if rows := list(t, get("/api/v1/health/weight?from="+a.weightDay+"&to="+a.weightDay, http.StatusOK)); len(rows) != 1 {
			t.Fatalf("weight of its local day: %v", rows)
		}
		hrv := list(t, get("/api/v1/health/hrv"+days, http.StatusOK))
		if !own(hrv, a, "rmssd_ms", 40.5+n) || !own(hrv, a, "rmssd_ms", 80.5+n) || !own(hrv, a, "weekly_avg_ms", 45+n) {
			t.Fatalf("hrv series: %v", hrv)
		}
		// Sorted, empty and default ranges keep their form.
		summaries := list(t, get("/api/v1/health/daily-summary"+days, http.StatusOK))
		if summaries[0]["calendar_date"] != "2026-06-16" || summaries[1]["calendar_date"] != "2026-06-17" || summaries[1]["stress_avg"] != nil {
			t.Fatalf("daily summaries out of order or without null: %v", summaries)
		}
		for _, path := range []string{"daily-summary", "sleep", "hrv", "weight", "readiness", "training-load", "stress", "spo2", "blood-pressure", "fitness-age"} {
			if body := strings.TrimSpace(string(get("/api/v1/health/"+path+"?from=2020-01-01&to=2020-01-31", http.StatusOK))); body != "[]" {
				t.Fatalf("%s without rows = %s, want []", path, body)
			}
			if body := strings.TrimSpace(string(get("/api/v1/health/"+path, http.StatusOK))); body != "[]" {
				t.Fatalf("%s of the last month = %s, want []", path, body)
			}
		}

		overview := object(t, get("/api/v1/health/overview", http.StatusOK))
		for key, want := range map[string][2]any{
			"latest_daily_summary":  {"total_steps", 10100 + n},
			"latest_sleep":          {"score_overall", 70 + n},
			"latest_hrv":            {"rmssd_ms", 40.5 + n},
			"latest_weight":         {"weight_g", 70000 + n*1000},
			"latest_readiness":      {"score", 50 + n},
			"latest_training_load":  {"atl_acute", 110.5 + n},
			"latest_stress":         {"stress_level", 30 + n},
			"latest_spo2":           {"spo2_pct", 90 + n},
			"latest_blood_pressure": {"systolic", 110 + n},
			"latest_fitness_age":    {"fitness_age", 30 + n},
		} {
			entry, _ := overview[key].(row)
			if entry == nil || entry["user_id"] != a.id || entry[want[0].(string)] != want[1] {
				t.Fatalf("overview %s = %v, want %v", key, overview[key], want)
			}
		}
		if latest := overview["latest_weight"].(row); latest["bmi"] != a.bmi() || latest["calendar_date"] != a.weightDay {
			t.Fatalf("overview weight = %v", latest)
		}

		// The day of an activity is that of its recorded zone, else of the
		// account. An older zone name still counts; an unknown one does not.
		contextOf := func(activity string) row {
			t.Helper()
			return object(t, get("/api/v1/activities/"+activity+"/health-context", http.StatusOK))
		}
		restingOn := map[string]float64{"2026-06-16": 40 + n, "2026-06-17": 50 + n}
		hc := contextOf(a.activity)
		if hc["resting_hr"] != restingOn[accountDay[a.zone]] || hc["sleep_score"] != 70+n || hc["sleep_duration_min"] != float64(390) || hc["hrv_rmssd"] != 40.5+n {
			t.Fatalf("health context of the account day %s = %v", accountDay[a.zone], hc)
		}
		if legacy := contextOf(a.legacyZone); legacy["resting_hr"] != restingOn["2026-06-16"] {
			t.Fatalf("health context in the recorded zone = %v", legacy)
		}
		if body := get("/api/v1/activities/"+a.bare+"/health-context", http.StatusNoContent); len(body) != 0 {
			t.Fatalf("activity without health values: %s", body)
		}
		for _, missing := range []string{other.activity, other.bare, uuid.NewString(), "not-a-uuid"} {
			res := request(t, http.MethodGet, "/api/v1/activities/"+missing+"/health-context", token, key, nil, http.StatusNotFound)
			if !strings.Contains(res.Body.String(), "activity not found") {
				t.Fatalf("foreign or unknown activity: %s", res.Body)
			}
		}

		analysis := object(t, get("/api/v1/analytics/hrv"+days, http.StatusOK))
		points, _ := analysis["points"].([]any)
		if !point(points, "rmssd", 45+n) || !point(points, "day_rmssd", 40.5+n) || !point(points, "day_rmssd", 80.5+n) {
			t.Fatalf("hrv analysis: %v", analysis)
		}
		correlation := object(t, get("/api/v1/analytics/hrv/correlation?from=2026-06-16&to=2026-06-16", http.StatusOK))
		points, _ = correlation["points"].([]any)
		if len(points) != 1 || !point(points, "daily_tss", 70+n) || !point(points, "rmssd", 45+n) {
			t.Fatalf("hrv correlation: %v", correlation)
		}
		sleep := object(t, get("/api/v1/analytics/sleep"+days, http.StatusOK))
		points, _ = sleep["points"].([]any)
		if len(points) != 1 || !point(points, "score_overall", 70+n) || !point(points, "duration_min", float64(390)) {
			t.Fatalf("sleep analytics: %v", sleep)
		}
		weights := object(t, get("/api/v1/analytics/weight"+days, http.StatusOK))
		points, _ = weights["points"].([]any)
		if len(points) != 1 || !point(points, "weight_kg", 70+n) || !point(points, "date", a.weightDay) {
			t.Fatalf("weight analytics: %v", weights)
		}
		// Without a range the analytics end on the present day of the account.
		for _, path := range []string{"hrv", "hrv/correlation", "sleep", "weight", "health-metrics"} {
			get("/api/v1/analytics/"+path, http.StatusOK)
		}
		metrics := object(t, get("/api/v1/analytics/health-metrics"+days, http.StatusOK))
		got := map[string]float64{}
		for _, m := range metrics["metrics"].([]any) {
			metric := m.(row)
			got[metric["name"].(string)] = metric["current"].(float64)
		}
		want := map[string]float64{
			"rhr": 50 + n, "hrv_day": 40.5 + n, "hrv_rmssd": 45 + n, "sleep_duration": 390, "sleep_score": 70 + n,
			"weight": 70 + n, "steps": 10100 + n, "stress": 20 + n, "body_battery": 60 + n,
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("health metrics = %v, want %v", got, want)
		}
	}

	a, b := accounts[0], accounts[1]
	// A recorded zone that the database does not know counts as not recorded:
	// the day is that of the account, read in the same answer.
	c := signIn(healthSignInAccount{zone: "Pacific/Auckland", height: 170, n: 9, weightAt: "2026-06-15T13:00:00Z", weightDay: "2026-06-16", storesUnknown: true})
	for _, reader := range []struct {
		account healthSignInAccount
		status  int
	}{{c, http.StatusOK}, {a, http.StatusNotFound}, {c, http.StatusOK}} {
		res := request(t, http.MethodGet, "/api/v1/activities/"+c.unknownZone+"/health-context", reader.account.token, "", nil, reader.status)
		if reader.status != http.StatusOK {
			continue
		}
		var hc struct {
			RestingHR float64 `json:"resting_hr"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &hc); err != nil || hc.RestingHR != 50+c.n {
			t.Fatalf("health context with an unknown recorded zone = %s (%v)", res.Body, err)
		}
	}
	for _, turn := range []struct{ own, other healthSignInAccount }{{a, b}, {b, a}, {a, b}} {
		t.Run("session "+turn.own.zone, func(t *testing.T) { check(t, turn.own, turn.other, turn.own.token, "") })
		// A key per turn: one key answers a limited number of requests in a row.
		key := issueKey(turn.own.token, middleware.ScopeHealthRead)
		t.Run("key "+turn.own.zone, func(t *testing.T) { check(t, turn.own, turn.other, "", key) })
	}

	// Requests without a session or without the health scope end before any
	// health reader takes a connection.
	routes := []string{
		"/api/v1/health/daily-summary", "/api/v1/health/sleep", "/api/v1/health/hrv", "/api/v1/health/weight",
		"/api/v1/health/readiness", "/api/v1/health/training-load", "/api/v1/health/stress", "/api/v1/health/spo2",
		"/api/v1/health/blood-pressure", "/api/v1/health/fitness-age", "/api/v1/health/overview",
		"/api/v1/activities/" + a.activity + "/health-context",
		"/api/v1/analytics/hrv", "/api/v1/analytics/hrv/correlation", "/api/v1/analytics/hrv/today", "/api/v1/analytics/sleep",
		"/api/v1/analytics/weight", "/api/v1/analytics/health-metrics",
	}
	if len(routes) != 18 {
		t.Fatalf("%d health routes, want 18", len(routes))
	}
	otherScope := issueKey(a.token, middleware.ScopeActivitiesRead)
	acquired := pool.Stat().AcquireCount()
	for _, path := range routes {
		request(t, http.MethodGet, path, "", "", nil, http.StatusUnauthorized)
		denied := request(t, http.MethodGet, path, "", otherScope, nil, http.StatusForbidden)
		if body := denied.Body.String(); !strings.Contains(body, "insufficient_scope") || !strings.Contains(body, middleware.ScopeHealthRead) {
			t.Fatalf("%s with another scope: %s", path, denied.Body)
		}
	}
	// checkIdle takes the connection once per request, the readers never.
	if got, want := pool.Stat().AcquireCount()-acquired, int64(2*len(routes)); got != want {
		t.Fatalf("refused requests took the reader connection %d times, want %d idle checks only", got, want)
	}
}
