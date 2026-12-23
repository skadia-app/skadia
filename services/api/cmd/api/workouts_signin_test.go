package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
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
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func TestWorkoutsAfterWebSignIn(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	pool, checkIdle := accountProfileReadTestPool(t, db.Pool)
	cfg := &config.Config{JWTSecret: strings.Repeat("ab", 32), JWTSecretBytes: []byte(strings.Repeat("a", 32)), AppURL: "https://skadia.test"}
	st := settings.NewStoreForTest(map[string]string{"app.url": cfg.AppURL, "auth.api_keys_enabled": "true"})
	rl := middleware.NewRateLimiter(t.Context())
	login := auth.NewHandler(db, cfg, st, &auth.Mailer{}, rl, t.Context())
	// Signed-in user revalidation and refresh-token writes use the normal pool.
	// The workout handlers must use their account-bound transactions.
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
	const password = "synthetic workout integration fixture"
	hash, err := argon2id.CreateHash(password, auth.GetArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	signIn := func() (string, string) {
		t.Helper()
		id := uuid.NewString()
		username := "test_workouts_" + id[:8]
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

	seed := func(user string) (string, string) {
		t.Helper()
		id, empty := uuid.NewString(), uuid.NewString()
		exec(t, `INSERT INTO workouts(id,user_id,name,created_at) VALUES($1,$2,'Synthetic intervals','2026-01-02T03:04:00Z'),($3,$2,'Empty template','2026-01-01T03:04:00Z')`, id, user, empty)
		exec(t, `INSERT INTO workout_steps(workout_id,message_index,step_name,notes,duration_type,duration_value,target_type,target_value,
   custom_target_low,custom_target_high,intensity,exercise_category,exercise_name,exercise_weight_kg,weight_display_unit,equipment,
   secondary_target_type,secondary_target_value,secondary_custom_target_low,secondary_custom_target_high)
   VALUES($1,2,'Intervals','Synthetic notes',1,60,2,130,100,150,3,4,5,6.5,7,8,9,10,11,12),($1,0,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL)`, id)
		exec(t, `INSERT INTO activities(user_id,workout_id,sport_type,started_at,title,title_auto,title_is_manual,elapsed_time_s)
   VALUES($1,$2,'running','2026-01-03T03:04:00Z',' ','Generated title',false,120),
   ($1,$2,'running','2026-01-02T03:04:00Z','Manual title','Ignored',true,60)`, user, id)
		return id, empty
	}
	own, emptyA := seed(a)
	foreign, _ := seed(b)
	// A stored foreign reference must not contribute to count or detail.
	exec(t, `INSERT INTO activities(user_id,workout_id,sport_type,started_at,title) VALUES($1,$2,'running','2026-01-04T03:04:00Z','Other account')`, b, own)
	type detail struct {
		Workout    model.WorkoutRecord        `json:"workout"`
		Steps      []model.WorkoutStepRecord  `json:"steps"`
		Activities []model.WorkoutActivityRef `json:"activities"`
	}
	for _, tc := range []struct{ token, id string }{{tokenA, own}, {tokenB, foreign}, {tokenA, own}} {
		res := request(t, http.MethodGet, "/api/v1/workouts?limit=1", tc.token, "", nil, http.StatusOK)
		var list struct {
			Workouts []model.WorkoutRecord `json:"workouts"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || len(list.Workouts) != 1 || list.Workouts[0].ID != tc.id || list.Workouts[0].SourceHash != "" || list.Workouts[0].ActivityCount == nil || *list.Workouts[0].ActivityCount != 2 {
			t.Fatalf("unexpected list: %s (%v)", res.Body, err)
		}
		res = request(t, http.MethodGet, "/api/v1/workouts/"+tc.id, tc.token, "", nil, http.StatusOK)
		var got detail
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		expected := []model.WorkoutStepRecord{
			{MessageIndex: 0},
			{MessageIndex: 2, StepName: new("Intervals"), Notes: new("Synthetic notes"), DurationType: new(int16(1)), DurationValue: new(int32(60)), TargetType: new(int16(2)), TargetValue: new(int32(130)), CustomTargetLow: new(int32(100)), CustomTargetHigh: new(int32(150)), Intensity: new(int16(3)), ExerciseCategory: new(int16(4)), ExerciseName: new(int16(5)), ExerciseWeightKg: new(6.5), WeightDisplayUnit: new(int16(7)), Equipment: new(int16(8)), SecondaryTargetType: new(int16(9)), SecondaryTargetValue: new(int32(10)), SecondaryCustomTargetLow: new(int32(11)), SecondaryCustomTargetHigh: new(int32(12))},
		}
		if got.Workout.ID != tc.id || got.Workout.SourceHash != "" || !reflect.DeepEqual(got.Steps, expected) || len(got.Activities) != 2 {
			t.Fatalf("unexpected detail: %+v", got)
		}
		for i, want := range []struct {
			title   string
			seconds int
		}{{"Generated title", 120}, {"Manual title", 60}} {
			ref := got.Activities[i]
			if ref.Title == nil || *ref.Title != want.title || ref.ElapsedTimeS == nil || *ref.ElapsedTimeS != want.seconds {
				t.Fatalf("reference %d = %+v", i, ref)
			}
		}
	}
	res := request(t, http.MethodGet, "/api/v1/workouts/"+emptyA, tokenA, "", nil, http.StatusOK)
	var empty detail
	if err := json.Unmarshal(res.Body.Bytes(), &empty); err != nil || empty.Steps == nil || empty.Activities == nil || len(empty.Steps) != 0 || len(empty.Activities) != 0 {
		t.Fatalf("empty arrays: %s (%v)", res.Body, err)
	}
	res = request(t, http.MethodGet, "/api/v1/workouts?offset=2", tokenA, "", nil, http.StatusOK)
	if strings.TrimSpace(res.Body.String()) != `{"workouts":[]}` {
		t.Fatalf("empty page: %s", res.Body)
	}
	for _, tc := range []struct {
		path, token string
		status      int
	}{
		{"/api/v1/workouts", "", http.StatusUnauthorized},
		{"/api/v1/workouts/" + own, "", http.StatusUnauthorized},
		{"/api/v1/workouts/" + foreign, tokenA, http.StatusNotFound},
		{"/api/v1/workouts/" + own, tokenB, http.StatusNotFound},
		{"/api/v1/workouts/" + uuid.NewString(), tokenA, http.StatusNotFound},
		{"/api/v1/workouts/not-a-uuid", tokenA, http.StatusInternalServerError},
	} {
		res := request(t, http.MethodGet, tc.path, tc.token, "", nil, tc.status)
		if tc.status == http.StatusNotFound || tc.status == http.StatusInternalServerError {
			var p model.ProblemDetail
			want := "workout not found"
			if tc.status == http.StatusInternalServerError {
				want = "database error"
			}
			if err := json.Unmarshal(res.Body.Bytes(), &p); err != nil || p.Detail != want {
				t.Fatalf("unexpected error: %s (%v)", res.Body, err)
			}
		}
	}
	issued := request(t, http.MethodPost, "/api/v1/auth/api-keys", tokenA, "", map[string]any{"name": "Synthetic workout scope", "scopes": []string{middleware.ScopeActivitiesRead}}, http.StatusCreated)
	var key struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(issued.Body.Bytes(), &key); err != nil || key.Key == "" {
		t.Fatalf("issue key: %v", err)
	}
	for _, path := range []string{"/api/v1/workouts", "/api/v1/workouts/" + own} {
		denied := request(t, http.MethodGet, path, "", key.Key, nil, http.StatusForbidden)
		if !strings.Contains(denied.Body.String(), "scope_not_allowed") {
			t.Fatalf("workouts must not gain API-key access: %s", denied.Body)
		}
	}
}
