package main

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func activityDiveZonesTestPool(t *testing.T, fixture *pgxpool.Pool) (*pgxpool.Pool, func(*testing.T)) {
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
	checkIdle := func(t *testing.T) {
		t.Helper()
		var session, effective, account, root, mode string
		var canReadUsers bool
		if err := pool.QueryRow(t.Context(), `SELECT session_user, current_user,
			COALESCE(current_setting('app.current_user_id',true),''),
			COALESCE(current_setting('skadia.activity_measurement_id',true),''),
			COALESCE(current_setting('skadia.activity_measurement_mode',true),''),
			has_any_column_privilege(current_user,'public.users','SELECT')`).
			Scan(&session, &effective, &account, &root, &mode, &canReadUsers); err != nil {
			t.Fatal(err)
		}
		if session != cfg.ConnConfig.User || effective != role || account != "" || root != "" || mode != "" || canReadUsers {
			t.Fatalf("expected idle readonly session without account scope or direct profile reads; role=%s account=%t root=%t mode=%t users=%t",
				effective, account != "", root != "", mode != "", canReadUsers)
		}
	}
	return pool, checkIdle
}

func activityDiveZonesProblem(t *testing.T, res *httptest.ResponseRecorder, path string, status int, title, detail string) {
	t.Helper()
	var got model.ProblemDetail
	dec := json.NewDecoder(res.Body)
	dec.DisallowUnknownFields()
	want := model.ProblemDetail{Type: "https://skadia.io/errors/" + strings.ReplaceAll(http.StatusText(status), " ", "-"),
		Title: title, Status: status, Detail: detail, Instance: path}
	if err := dec.Decode(&got); err != nil || got != want || res.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("unexpected problem: %+v (%v), want %+v", got, err, want)
	}
}

func activityDiveZonesAssertZone(t *testing.T, got []model.TimeInZone, typ string, index int, high float64, seconds int) {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("%s zones=%+v, want one", typ, got)
	}
	z := got[0]
	if z.ZoneType != typ || z.ZoneIndex != index || z.ZoneHigh == nil || math.Abs(*z.ZoneHigh-high) > 1e-6 ||
		z.Seconds != seconds || z.LapID != nil || z.SegmentLapID != nil {
		t.Fatalf("unexpected session zone: %+v, want %s/%d/high %g/%d seconds", z, typ, index, high, seconds)
	}
}

func TestActivityDiveAndZonesAfterWebSignIn(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	pool, checkIdle := activityDiveZonesTestPool(t, db.Pool)
	cfg := &config.Config{JWTSecret: strings.Repeat("ab", 32), JWTSecretBytes: []byte(strings.Repeat("a", 32)), AppURL: "https://skadia.test"}
	st := settings.NewStoreForTest(map[string]string{"app.url": cfg.AppURL, "auth.api_keys_enabled": "true"})
	rl := middleware.NewRateLimiter(t.Context())
	login := auth.NewHandler(db, cfg, st, &auth.Mailer{}, rl, t.Context())
	// Signed-in user revalidation and refresh-token writes use the normal pool.
	// The actual activity handler must use its account-bound transaction.
	h := &handler.Handler{DB: &database.DB{Pool: pool}, Settings: st}
	router := buildRouter(cfg, db, st, rl, login, h, analyticshandler.NewHandler(db, nil), t.Context())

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
			body, err = json.Marshal(payload)
			if err != nil {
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
			t.Fatalf("%s %s: HTTP %d, want %d", method, path, res.Code, status)
		}
		if method == http.MethodGet {
			checkIdle(t)
		}
		return res
	}
	const password = "synthetic dive and zone integration fixture"
	hash, err := argon2id.CreateHash(password, auth.GetArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	signIn := func() (string, string) {
		t.Helper()
		id := uuid.NewString()
		username := "test_dive_zones_" + id[:8]
		email := username + "@example.test"
		exec(t, `INSERT INTO users (id,username,email,password_hash,registration_source,email_verified,is_active)
			VALUES ($1,$2,$3,$4,'test',true,true)`, id, username, email, hash)
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := db.Pool.Exec(ctx, `DELETE FROM activities WHERE user_id=$1`, id); err != nil {
				t.Errorf("delete synthetic activities: %v", err)
			}
			if _, err := db.Pool.Exec(ctx, `DELETE FROM users WHERE id=$1`, id); err != nil {
				t.Errorf("delete synthetic user: %v", err)
			}
		})
		res := request(t, http.MethodPost, "/api/v1/auth/login", "", "", map[string]string{"email": email, "password": password}, http.StatusOK)
		var decoded struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &decoded); err != nil || decoded.Token == "" {
			t.Fatalf("login did not return a session: %v", err)
		}
		return id, decoded.Token
	}
	checkIdle(t)
	a, tokenA := signIn()
	b, tokenB := signIn()
	start := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	activity := func(user, sport string, parent *string) string {
		t.Helper()
		id := uuid.NewString()
		if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `INSERT INTO activities (id,user_id,sport_type,parent_id,started_at,ended_at,is_indoor)
				VALUES ($1,$2,$3,$4,$5,$6,true)`, id, user, sport, parent, start, start.Add(time.Minute)); err != nil {
				return err
			}
			return database.InitNewActivityStreamTimeRangeTx(t.Context(), tx, id)
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	own, foreign, empty := activity(a, "multisport", nil), activity(b, "running", nil), activity(a, "running", nil)
	leg := activity(a, "running", &own)
	seed := func(id string, points ...model.StreamPoint) {
		t.Helper()
		if err := db.InsertStreams(t.Context(), id, points); err != nil {
			t.Fatal(err)
		}
	}
	// Both root reads are stored and single-recording: include the outside
	// sample, but leave the contrasting samples from the eligible leg out.
	seed(own,
		model.StreamPoint{Time: start.Add(10 * time.Second), HeartRate: new(int16(120)), Po2: new(0.7), DepthM: new(18.0)},
		model.StreamPoint{Time: start.Add(15 * time.Second), HeartRate: new(int16(0)), Po2: new(0.0), DepthM: new(60.0)},
		model.StreamPoint{Time: start.Add(17 * time.Second), HeartRate: new(int16(-1)), Po2: new(-0.2), DepthM: new(70.0)},
		model.StreamPoint{Time: start.Add(19 * time.Second), DepthM: new(40.0)},
		model.StreamPoint{Time: start.Add(2 * time.Minute), HeartRate: new(int16(120)), Po2: new(1.4), DepthM: new(7.0)})
	seed(leg, model.StreamPoint{Time: start.Add(20 * time.Second), HeartRate: new(int16(150)), Po2: new(2.8), DepthM: new(30.0)})
	seed(foreign, model.StreamPoint{Time: start.Add(25 * time.Second), HeartRate: new(int16(180)), Po2: new(1.9)})
	if err := db.InsertDiveSettings(t.Context(), model.DiveSettings{ActivityID: own, GfLow: 35, GfHigh: 75, WaterType: "salt", WaterDensity: 1025}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertDiveGases(t.Context(), []model.DiveGas{
		{ActivityID: own, GasIndex: 2, OxygenPct: 50, Status: "enabled", Mode: "open_circuit"},
		{ActivityID: own, GasIndex: 0, OxygenPct: 21, Status: "enabled", Mode: "open_circuit"},
	}); err != nil {
		t.Fatal(err)
	}

	path := func(id, endpoint string) string { return "/api/v1/activities/" + id + "/" + endpoint }
	get := func(t *testing.T, id, endpoint, token string) *httptest.ResponseRecorder {
		t.Helper()
		res := request(t, http.MethodGet, path(id, endpoint), token, "", nil, http.StatusOK)
		if res.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("%s: expected JSON", endpoint)
		}
		return res
	}
	t.Run("ownership-and-id-contract", func(t *testing.T) {
		for _, endpoint := range []string{"dive", "zone-distribution"} {
			u := request(t, http.MethodGet, path(own, endpoint), "", "", nil, http.StatusUnauthorized)
			if u.Header().Get("Content-Type") != "application/json" || strings.TrimSpace(u.Body.String()) != `{"error":"missing or invalid Authorization header"}` {
				t.Fatalf("%s: unexpected anonymous body %s", endpoint, u.Body)
			}
			for _, tc := range [][2]string{{own, tokenB}, {foreign, tokenA}, {uuid.NewString(), tokenA}} {
				p := path(tc[0], endpoint)
				r := request(t, http.MethodGet, p, tc[1], "", nil, http.StatusNotFound)
				activityDiveZonesProblem(t, r, p, http.StatusNotFound, "Not Found", "activity not found")
			}
		}
		for _, tc := range []struct {
			endpoint      string
			status        int
			title, detail string
		}{
			{"dive", http.StatusNotFound, "Not Found", "activity not found"},
			{"zone-distribution", http.StatusInternalServerError, "Internal Error", "failed to load activity"},
		} {
			p := path("not-a-uuid", tc.endpoint)
			r := request(t, http.MethodGet, p, tokenA, "", nil, tc.status)
			activityDiveZonesProblem(t, r, p, tc.status, tc.title, tc.detail)
		}
	})
	t.Run("dive-stored-samples", func(t *testing.T) {
		var dive, separate handler.DiveInfo
		res := get(t, own, "dive", tokenA)
		if err := json.Unmarshal(res.Body.Bytes(), &dive); err != nil {
			t.Fatal(err)
		}
		if s := dive.Settings; s == nil || s.ActivityID != own || s.GfLow != 35 || s.GfHigh != 75 || s.WaterType != "salt" || s.WaterDensity != 1025 {
			t.Fatalf("unexpected dive settings: %+v", s)
		}
		if g := dive.Gases; len(g) != 2 || g[0].ActivityID != own || g[1].ActivityID != own || g[0].GasIndex != 0 || g[1].GasIndex != 2 || g[0].OxygenPct != 21 || g[1].OxygenPct != 50 {
			t.Fatalf("unexpected dive gases: %+v", g)
		}
		if p := dive.Po2Stats; p == nil || math.Abs(p.MinPo2-0.7) > 1e-6 || math.Abs(p.MaxPo2-1.4) > 1e-6 ||
			p.MinPo2Depth == nil || *p.MinPo2Depth != 18 || p.MaxPo2Depth == nil || *p.MaxPo2Depth != 7 {
			t.Fatalf("unexpected primary-recording pO2/depth pairs: %+v", p)
		}
		if err := json.Unmarshal(get(t, foreign, "dive", tokenB).Body.Bytes(), &separate); err != nil {
			t.Fatal(err)
		}
		if p := separate.Po2Stats; p == nil || math.Abs(p.MinPo2-1.9) > 1e-6 || math.Abs(p.MaxPo2-1.9) > 1e-6 || p.MinPo2Depth != nil || p.MaxPo2Depth != nil ||
			separate.Settings != nil || separate.Gases == nil || len(separate.Gases) != 0 {
			t.Fatalf("unexpected other account's own dive: %+v", separate)
		}
		if got := strings.TrimSpace(get(t, empty, "dive", tokenA).Body.String()); got != `{"gases":[]}` {
			t.Fatalf("empty dive=%s", got)
		}
	})

	t.Run("zones-session-priority-and-own-profile", func(t *testing.T) {
		lap := uuid.NewString()
		exec(t, `INSERT INTO activity_laps (id,activity_id,message_index) VALUES ($1,$2,1)`, lap, own)
		zone := func(typ string, index int, high float64, seconds int) model.TimeInZoneData {
			return model.TimeInZoneData{ZoneType: typ, ZoneIndex: index, ZoneHigh: high, Seconds: seconds}
		}
		save := func(lap *string, zones ...model.TimeInZoneData) {
			t.Helper()
			if err := db.SaveTimeInZones(t.Context(), own, lap, nil, zones); err != nil {
				t.Fatal(err)
			}
		}
		read := func(t *testing.T, id, token string) model.ZoneDistributionResponse {
			t.Helper()
			var got model.ZoneDistributionResponse
			if err := json.Unmarshal(get(t, id, "zone-distribution", token).Body.Bytes(), &got); err != nil || got.HRZones == nil || got.PowerZones == nil {
				t.Fatalf("invalid zone response: %+v (%v)", got, err)
			}
			return got
		}
		configureProfile := func(t *testing.T, manual, detected, birth any) {
			t.Helper()
			exec(t, `UPDATE users SET max_hr_bpm=$2,max_hr_detected_bpm=$3,birth_date=$4::date WHERE id=$1`, a, manual, detected, birth)
		}
		birth := time.Date(time.Now().Year()-40, 1, 2, 0, 0, 0, 0, time.UTC)
		configureProfile(t, 200, 160, birth)
		save(&lap, zone("hr", 4, 193, 999))
		power := zone("power", 2, 250, 43)
		save(nil, zone("hr", 3, 170, 37), power)
		fit := read(t, own, tokenA)
		if !fit.HasFitZones {
			t.Fatal("missing session FIT zones")
		}
		activityDiveZonesAssertZone(t, fit.HRZones, "hr", 3, 170, 37)
		activityDiveZonesAssertZone(t, fit.PowerZones, "power", 2, 250, 43)

		save(nil, power)
		mixed := read(t, own, tokenA)
		if !mixed.HasFitZones {
			t.Fatal("power-only session lost FIT attribution")
		}
		activityDiveZonesAssertZone(t, mixed.HRZones, "hr", 1, 140, 2)
		activityDiveZonesAssertZone(t, mixed.PowerZones, "power", 2, 250, 43)
		save(nil)
		for _, tc := range []struct {
			name                    string
			manual, detected, birth any
			index                   int
			high                    float64
		}{
			{"manual", 200, 160, birth, 1, 140}, {"detected", nil, 160, birth, 2, 128},
			{"formula", nil, nil, birth, 1, 126}, {"default", nil, nil, nil, 0, 132},
		} {
			t.Run(tc.name, func(t *testing.T) {
				configureProfile(t, tc.manual, tc.detected, tc.birth)
				got := read(t, own, tokenA)
				if got.HasFitZones || len(got.PowerZones) != 0 {
					t.Fatalf("lap FIT data must not supply session zones: %+v", got)
				}
				activityDiveZonesAssertZone(t, got.HRZones, "hr", tc.index, tc.high, 2)
			})
		}
		exec(t, `UPDATE users SET max_hr_bpm=200 WHERE id=$1`, b)
		other := read(t, foreign, tokenB)
		if other.HasFitZones || len(other.PowerZones) != 0 {
			t.Fatalf("unexpected other account zones: %+v", other)
		}
		activityDiveZonesAssertZone(t, other.HRZones, "hr", 4, 202, 1)
		if got := read(t, empty, tokenA); got.HasFitZones || len(got.HRZones) != 0 || len(got.PowerZones) != 0 {
			t.Fatalf("empty zone distribution=%+v", got)
		}
	})

	t.Run("api-key-scope", func(t *testing.T) {
		issue := func(scope string) string {
			t.Helper()
			res := request(t, http.MethodPost, "/api/v1/auth/api-keys", tokenA, "", map[string]any{"name": "Synthetic activity scope", "scopes": []string{scope}}, http.StatusCreated)
			var issued struct {
				Key string `json:"key"`
			}
			if err := json.Unmarshal(res.Body.Bytes(), &issued); err != nil || issued.Key == "" {
				t.Fatalf("key issue response invalid: %v", err)
			}
			return issued.Key
		}
		readKey, uploadKey := issue(middleware.ScopeActivitiesRead), issue(middleware.ScopeActivitiesUpload)
		for _, endpoint := range []string{"dive", "zone-distribution"} {
			p := path(own, endpoint)
			want := get(t, own, endpoint, tokenA)
			got := request(t, http.MethodGet, p, "", readKey, nil, http.StatusOK)
			if !bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
				t.Fatalf("%s: read key changed own data", endpoint)
			}
			foreignPath := path(foreign, endpoint)
			missing := request(t, http.MethodGet, foreignPath, "", readKey, nil, http.StatusNotFound)
			activityDiveZonesProblem(t, missing, foreignPath, http.StatusNotFound, "Not Found", "activity not found")
			res := request(t, http.MethodGet, p, "", uploadKey, nil, http.StatusForbidden)
			var deny struct {
				Error    string   `json:"error"`
				Required []string `json:"required_scopes"`
			}
			if err := json.Unmarshal(res.Body.Bytes(), &deny); err != nil || deny.Error != "insufficient_scope" || !slices.Contains(deny.Required, middleware.ScopeActivitiesRead) {
				t.Fatalf("%s: upload-only key should require activities:read", endpoint)
			}
		}
	})
}
