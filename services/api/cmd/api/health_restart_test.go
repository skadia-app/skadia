package main

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

const accountRestartHealthTables = `'public.health_blood_pressure','public.health_daily_summary','public.health_fitness_age',
	'public.health_hrv_night_values','public.health_readiness_scores','public.health_sleep','public.health_snapshots',
	'public.health_spo2_snapshots','public.health_stress_snapshots','public.health_training_load','public.health_weight_entries'`

// seedAccountRestartHealth gives the account a height, a weight and a resting
// heart rate on the day of its activity. The values differ per account.
func seedAccountRestartHealth(t *testing.T, db *database.DB, account *accountRestartFixture, start time.Time, index int) {
	t.Helper()
	account.heightCM = 170 + 15*index
	account.weightG = 70000 + 8000*index
	account.restingHR = 44 + 7*index
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, table := range []string{"health_weight_entries", "health_daily_summary"} {
			if _, err := db.Pool.Exec(ctx, "DELETE FROM "+table+" WHERE user_id=$1", account.user); err != nil {
				t.Error("could not remove synthetic health values")
			}
		}
	})
	for _, seed := range []struct {
		query string
		args  []any
	}{
		{`UPDATE users SET height_cm=$2 WHERE id=$1`, []any{account.user, account.heightCM}},
		{`INSERT INTO health_weight_entries(user_id,measured_at_utc,weight_g,source_type) VALUES($1,$2,$3,'manual')`,
			[]any{account.user, start.Add(time.Hour), account.weightG}},
		{`INSERT INTO health_daily_summary(user_id,calendar_date,resting_heart_rate,source_type) VALUES($1,$2::date,$3,'manual')`,
			[]any{account.user, start.Format(time.DateOnly), account.restingHR}},
	} {
		if _, err := db.Pool.Exec(t.Context(), seed.query, seed.args...); err != nil {
			t.Fatal("could not seed synthetic health values")
		}
	}
}

// assertAccountRestartHealthReads checks that the health readers answer the
// account with its own values and its own height, and no other account's
// activity.
func assertAccountRestartHealthReads(t *testing.T, client *http.Client, baseURL, token string, account, foreign accountRestartFixture) {
	t.Helper()
	get := func(path string, status int) []byte {
		return accountRestartRequest(t, client, baseURL, http.MethodGet, path, token, nil, status)
	}
	const days = "?from=2026-01-01&to=2026-01-03"
	bmi := math.Round(float64(account.weightG)*10/float64(account.heightCM*account.heightCM)*10) / 10
	type weight struct {
		UserID  string   `json:"user_id"`
		WeightG int      `json:"weight_g"`
		BMI     *float64 `json:"bmi"`
	}
	own := func(w weight) bool {
		return w.UserID == account.user && w.WeightG == account.weightG && w.BMI != nil && *w.BMI == bmi
	}
	var weights []weight
	if json.Unmarshal(get("/api/v1/health/weight"+days, http.StatusOK), &weights) != nil || len(weights) != 1 || !own(weights[0]) {
		t.Fatal("own weight list changed or includes another account")
	}
	var overview struct {
		Weight *weight `json:"latest_weight"`
		Day    *struct {
			UserID    string `json:"user_id"`
			RestingHR *int   `json:"resting_heart_rate"`
		} `json:"latest_daily_summary"`
	}
	if json.Unmarshal(get("/api/v1/health/overview", http.StatusOK), &overview) != nil || overview.Weight == nil || !own(*overview.Weight) ||
		overview.Day == nil || overview.Day.UserID != account.user || overview.Day.RestingHR == nil || *overview.Day.RestingHR != account.restingHR {
		t.Fatal("own health overview changed or includes another account")
	}
	var activity struct {
		RestingHR *int `json:"resting_hr"`
	}
	if json.Unmarshal(get("/api/v1/activities/"+account.activity+"/health-context", http.StatusOK), &activity) != nil ||
		activity.RestingHR == nil || *activity.RestingHR != account.restingHR {
		t.Fatal("health context of the own activity changed or includes another account")
	}
	for _, id := range []string{foreign.activity, uuid.NewString()} {
		get("/api/v1/activities/"+id+"/health-context", http.StatusNotFound)
	}
	var analysis struct {
		Points []struct {
			WeightKg float64 `json:"weight_kg"`
		} `json:"points"`
	}
	if json.Unmarshal(get("/api/v1/analytics/weight"+days, http.StatusOK), &analysis) != nil || len(analysis.Points) != 1 ||
		analysis.Points[0].WeightKg != float64(account.weightG)/1000 {
		t.Fatal("own weight analysis changed or includes another account")
	}
}

// accountRestartHealthState returns the rights and rules of the health tables
// and of the profile projection, after checking those of the request role.
func accountRestartHealthState(t *testing.T, db *database.DB) string {
	t.Helper()
	var valid bool
	if err := db.Pool.QueryRow(t.Context(), `SELECT
		has_table_privilege(r.oid,'public.skadia_account_profile','SELECT')
		AND NOT has_table_privilege(r.oid,'public.skadia_account_profile','INSERT,UPDATE,DELETE')
		AND has_function_privilege(r.oid,'public.skadia_account_profile_guard()','EXECUTE')
		AND (SELECT bool_and(has_any_column_privilege(r.oid,c.oid,'SELECT')
				AND NOT has_table_privilege(r.oid,c.oid,'SELECT,INSERT,UPDATE,DELETE') AND c.relrowsecurity)
			FROM pg_class c WHERE c.oid = ANY(ARRAY[`+accountRestartHealthTables+`]::regclass[]))
		FROM pg_roles r WHERE rolname=public.skadia_db_role('skadia_request')`).Scan(&valid); err != nil || !valid {
		t.Fatal("health read grants of the request role are invalid")
	}
	var snapshot string
	if err := db.Pool.QueryRow(t.Context(), `SELECT jsonb_build_object(
		'relations',(SELECT jsonb_agg(jsonb_build_array(c.relname,c.relowner,c.relacl,c.reloptions,c.relrowsecurity,c.relforcerowsecurity,
				CASE WHEN c.relkind='v' THEN pg_get_viewdef(c.oid,true) END,
				(SELECT jsonb_agg(jsonb_build_array(attname,attacl) ORDER BY attnum)
					FROM pg_attribute WHERE attrelid=c.oid AND attnum>0 AND NOT attisdropped),
				(SELECT jsonb_agg(jsonb_build_array(polname,polcmd,polpermissive,polroles,pg_get_expr(polqual,polrelid),pg_get_expr(polwithcheck,polrelid)) ORDER BY polname)
					FROM pg_policy WHERE polrelid=c.oid)) ORDER BY c.relname)
			FROM pg_class c WHERE c.oid = ANY(ARRAY['public.skadia_account_profile',`+accountRestartHealthTables+`]::regclass[])),
		'functions',(SELECT jsonb_agg(jsonb_build_array(p.proname,p.proowner,p.proacl,p.prosecdef,p.proconfig,pg_get_functiondef(p.oid)) ORDER BY p.oid::regprocedure::text)
			FROM pg_proc p WHERE p.pronamespace='public'::regnamespace AND p.proname IN ('skadia_account_profile_guard','health_hrv_days'))
		)::text`).Scan(&snapshot); err != nil {
		t.Fatal("could not snapshot synthetic health read permissions")
	}
	return snapshot
}
