package automation

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func TestCollectTrackGeofencesUsesEngineParsing(t *testing.T) {
	trackCondition := `{"field":"geofence","op":"eq","value":{"check":"track","mode":"inside","shape":"circle","lat":"51.5","lon":"10.25","radius_m":"500"}}`
	actions := json.RawMessage(`[{"action":"notify","params":{"template":"ok"}}]`)
	branches := `[{"type":"if","condition_groups":[{"logic":"and","conditions":[{"field":"geofence","op":"eq","value":{"check":"dwell","mode":"inside","lat":"48","lon":11,"radius_m":300,"min_dwell_s":"1800"}}]}],"actions":` + string(actions) + `}]`
	allRules := []model.AutomationRule{
		{IsActive: true, TriggerEvent: "on_import", Conditions: json.RawMessage("[" + trackCondition + "," + trackCondition + "]"), Actions: actions},
		{IsActive: false, TriggerEvent: "on_import", Branches: json.RawMessage(branches)},
	}
	got := collectTrackGeofences(allRules)
	if len(got) != 2 {
		t.Fatalf("collected %d geofences, want 2 (flat and inactive branch, duplicate skipped): %+v", len(got), got)
	}

	track := got[0]
	wantTrackKey := rules.GeofenceTrackKey(map[string]any{"lat": "51.5", "lon": "10.25", "radius_m": "500"})
	if track.Dwell || track.Key != wantTrackKey || track.Lat != 51.5 || track.Lon != 10.25 || track.RadiusM != 500 {
		t.Fatalf("track = %+v, want key %q with parsed string coordinates", track, wantTrackKey)
	}
	dwell := got[1]
	if !dwell.Dwell || dwell.Lat != 48 || dwell.Lon != 11 || dwell.RadiusM != 300 || dwell.MinDwellS != 1800 {
		t.Fatalf("dwell = %+v", dwell)
	}
}

func TestComparisonUsesOriginalTrackAndVirtualLightInputs(t *testing.T) {
	flat := model.AutomationRule{IsActive: true, TriggerEvent: "on_import", Conditions: json.RawMessage(
		`[{"field":"geofence","op":"eq","value":{"check":"track","mode":"inside","shape":"circle","lat":11,"lon":12,"radius_m":500}}]`),
		Actions: json.RawMessage(`[{"action":"notify","params":{"template":"ok"}}]`)}
	all, newOnly := comparisonGeofences([]model.AutomationRule{flat})
	if len(all) != 1 || len(newOnly) != 1 {
		t.Fatalf("flat-only track: %v %v", all, newOnly)
	}
	key := all[0].Key
	input := map[string]any{key: true, "is_virtual": true, "started_at": time.Date(2030, 6, 1, 12, 0, 0, 0, time.UTC), "start_lat": 11.0, "start_lon": 12.0, "sun_elevation": nil}
	old := legacyProjection(input, newOnly)
	if rules.LegacyDecision(flat, old).Status != "no_match" || rules.Decide(flat, input, false).Status != "skipped" || old["sun_elevation"] == nil || input["sun_elevation"] != nil {
		t.Fatalf("incorrect comparison inputs: old=%v new=%v", old, input)
	}
	current := RuleEvalState{}.fork(input)
	ApplyOutcomeToRuleState(current, CommittedChangeOutcome{"is_virtual", false})
	if rules.Decide(flat, current.values, false).Status != "matched" || current.values["sun_elevation"] != old["sun_elevation"] {
		t.Fatalf("virtual flag cleared without restoring track and light: %v", current.values)
	}
	// The old batch shared any keys prepared by a grouped rule.
	grouped := flat
	grouped.ConditionGroups = json.RawMessage(`[{"logic":"and","conditions":` + string(flat.Conditions) + `}]`)
	all, newOnly = comparisonGeofences([]model.AutomationRule{flat, grouped})
	if len(all) != 1 || len(newOnly) != 0 || rules.LegacyDecision(flat, legacyProjection(input, newOnly)).Status != "matched" {
		t.Fatalf("shared track: %v %v", all, newOnly)
	}
}

func TestDwellOutsideRequiresUsableTrack(t *testing.T) {
	db, ctx := openAutomationTestDB(t)
	owner := insertAutomationTestUser(t, db, ctx)
	var id string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO activities(user_id,started_at,sport_type,has_gps) VALUES($1,now(),'running',false) RETURNING id`, owner).Scan(&id); err != nil {
		t.Fatal(err)
	}
	zone := map[string]any{"mode": "outside", "shape": "polygon", "check": "dwell", "min_dwell_s": 0, "polygon": `{"type":"Polygon","coordinates":[[[0,0],[1,0],[1,1],[0,0]]]}`}
	create := func() (*model.AutomationRule, error) {
		raw, _ := json.Marshal([]rules.Condition{{Field: "geofence", Op: "eq", Value: zone}})
		return db.CreateRule(ctx, owner, &model.AutomationRuleCreate{Name: "Stop", Conditions: raw, Actions: json.RawMessage(`[{"action":"set_visibility","params":{"visibility":"private"}}]`)})
	}
	rule, err := create()
	if err != nil {
		t.Fatal(err)
	}
	key := rules.GeofenceDwellKey(zone)
	input := map[string]any{key: false}
	if err := collectRecordingReads([]model.AutomationRule{*rule}).addTo(ctx, db.Pool, owner, []string{id}, map[string]map[string]any{id: input}); err != nil {
		t.Fatal(err)
	}
	if _, ok := input[key]; ok || rules.Decide(*rule, input, false).Status == "matched" {
		t.Fatal("missing track counted as outside")
	}
	zone["polygon"] = `{"type":"Polygon","coordinates":[[[0,0],[2,2],[2,0],[0,2],[0,0]]]}`
	if _, err := create(); err == nil {
		t.Fatal("self-intersection accepted")
	}
}

func TestTrackQueryFailureStopsApplicationAndPreview(t *testing.T) {
	db, ctx := openAutomationTestDB(t)
	owner := insertAutomationTestUser(t, db, ctx)
	id := insertTagConditionActivity(t, db, ctx, owner, "cycling")
	rule, err := db.CreateRule(ctx, owner, &model.AutomationRuleCreate{
		Name: "Track", TriggerEvent: "on_manual_apply",
		Conditions: json.RawMessage(`[{"field":"geofence","op":"eq","value":{"check":"track","mode":"outside","shape":"circle","lat":11,"lon":12,"radius_m":500}}]`),
		Actions:    json.RawMessage(`[{"action":"set_visibility","params":{"visibility":"private"}}]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	count := 3
	if err := db.SetRuleEvaluation(ctx, rule.ID, owner, &count); err != nil {
		t.Fatal(err)
	}

	// Leave metadata available to GetActivity but fail geometry reads on
	// every connection in this test pool, including the preview transaction.
	cfg := db.Pool.Config()
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "CREATE TEMP TABLE activity_tracks(activity_id uuid, point_count integer, is_high_rate boolean)")
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	broken := &database.DB{Pool: pool}
	check := func(path string, err error) {
		t.Helper()
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "42703" {
			t.Errorf("%s lost the geometry column error: %v", path, err)
		}
	}
	job := RuleApplication{UserID: owner, IDs: []string{id}, Rules: []model.AutomationRule{*rule}, Reconciler: &activitysync.Reconciler{DB: broken}}
	changed, err := ApplyRulesToActivity(ctx, broken, id, owner, job.Rules, Manual)
	check("single", err)
	if changed {
		t.Error("single application mutated an activity")
	}
	check("batch", job.run(ctx))
	check("stale reload", job.apply(ctx, id, nil, collectRecordingReads(job.Rules), applyContext{trigger: string(Manual)}))
	matches, err := PreviewRuleMatches(ctx, broken, nil, owner, *rule, job.IDs)
	check("preview", err)
	if matches != nil {
		t.Error("returned matches after failed preview")
	}
	for _, compare := range []bool{false, true} {
		result, err := SimulateSavedRules(ctx, broken, owner, rule.ID, compare, 0, 10)
		check("saved preview", err)
		if result != nil {
			t.Error("returned a partial simulation")
		}
	}
	got, err := db.GetRule(ctx, rule.ID, owner)
	if err != nil || got.LastMatchedCount != count {
		t.Fatalf("failed evaluation changed the last match count: %+v, %v", got, err)
	}
}
