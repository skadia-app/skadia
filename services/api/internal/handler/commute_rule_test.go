package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestCommuteRouteExists(t *testing.T) {
	const (
		start  = `{"field":"geofence","value":{"check":"start","lat":11,"lon":12}}`
		end    = `{"field":"geofence","value":{"check":"end","lat":13,"lon":14}}`
		home   = `{"field":"geofence","value":{"check":"end","lat":11,"lon":12}}`
		dwell  = `{"field":"geofence","value":{"check":"dwell","lat":13,"lon":14}}`
		scalar = `{"field":"has_gps","value":true}`
		split  = ` ]},{"conditions":[ `
	)
	for _, tc := range []struct {
		name, conditions string
		roundTrip, want  bool
	}{
		{"reverse", `{"field":"geofence","value":{"check":"start","lat":13,"lon":14}},{"field":"geofence","value":{"check":"end","lat":11,"lon":12}}`, false, false},
		{"second group after scalar", scalar + split + start + "," + end, false, true},
		{"scalar alongside route", start + "," + scalar + "," + end, false, true},
		{"different groups", start + split + end, false, false},
		{"round trip", scalar + split + start + "," + home + "," + dwell, true, true},
		{"unrelated dwell", start + "," + home + split + dwell, false, false},
		{"missing end", start + "," + dwell, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := model.AutomationRule{Branches: json.RawMessage(`[{"type":"if","condition_groups":[{"conditions":[` + tc.conditions + `]}]}]`)}
			if !json.Valid(rule.Branches) {
				t.Fatal("invalid fixture")
			}
			if got := commuteRouteExists(commuteRoutes(rule.Branches), commuteRoute{11, 12, 13, 14, tc.roundTrip}); got != tc.want {
				t.Fatalf("matched = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCommuteRuleRejectsContradictoryOrPartialInput(t *testing.T) {
	for _, body := range []string{
		`{"activity_id":"a","dest_lat":1}`,
		`{"activity_id":"a","dest_lon":2}`,
		`{"activity_id":"a","dest_lat":null,"dest_lon":2}`,
		`{"activity_id":"a","dest_lat":90.1,"dest_lon":0}`,
		`{"activity_id":"a","dest_lat":0,"dest_lon":-180.1}`,
		`{"activity_id":"a","dest_lat":0,"dest_lon":0,"dest_zone_id":"b"}`,
		`{"activity_id":"a","start_zone_id":"b","end_zone_id":"c"}`,
		`{"start_zone_id":"b"}`,
		`{"end_zone_id":"c"}`,
	} {
		rr := httptest.NewRecorder()
		h := &Handler{}
		h.CreateOrExtendCommuteRule(rr, ruleSafetyRequest(http.MethodPost, "/api/v1/automation-rules/commute", "owner", "", body))
		if rr.Code != http.StatusBadRequest {
			t.Errorf("%s: got HTTP %d, want 400", body, rr.Code)
		}
	}
}

func TestValidLatLng(t *testing.T) {
	for _, tc := range []struct {
		lat, lon float64
		want     bool
	}{
		{-90, 180, true}, {90, -180, true}, {0, 0, true},
		{-90.01, 0, false}, {0, 180.01, false},
		{math.Inf(1), 0, false}, {0, math.Inf(-1), false},
		{math.NaN(), 0, false}, {0, math.NaN(), false},
	} {
		if got := validLatLng(tc.lat, tc.lon); got != tc.want {
			t.Errorf("validLatLng(%v, %v) = %v, want %v", tc.lat, tc.lon, got, tc.want)
		}
	}
}

func TestInsertCommuteBranchesBeforeElseAtLimit(t *testing.T) {
	const (
		tag      = "00000000-0000-4000-8000-000000000001"
		body     = `,"condition_groups":[{"logic":"and","conditions":[{"field":"has_gps","op":"eq","value":true}]}],"actions":[{"action":"add_tag","params":{"tag_id":"` + tag + `"}}]}`
		fallback = `{"type":"else","actions":[{"action":"add_tag","params":{"tag_id":"` + tag + `"}}]}`
	)
	// 36 conditional branches plus the fallback leave room for one round trip.
	base := json.RawMessage(`[{"type":"if"` + body + strings.Repeat(`,{"type":"else_if"`+body, 35) + "," + fallback + "]")
	extra := makeCommuteRoundtripBranches("else_if", 11, 12, 13, 14, commuteRadiusM, tag)
	all, err := insertCommuteBranches(base, extra)
	if err != nil {
		t.Fatal(err)
	}
	var branches []json.RawMessage
	if err := json.Unmarshal(all, &branches); err != nil {
		t.Fatal(err)
	}
	if len(branches) != 40 || string(branches[39]) != fallback {
		t.Fatalf("want 40 branches ending in original fallback, got %s", all)
	}
	if _, err := insertCommuteBranches(all, makeCommuteBranches("else_if", 21, 22, 23, 24, commuteRadiusM, tag)); !errors.Is(err, errCommuteLimit) {
		t.Fatalf("over limit: %v", err)
	}
}

func TestCommuteAddMissingDirectionsAndStops(t *testing.T) {
	const tag = "00000000-0000-4000-8000-000000000001"
	var legs []json.RawMessage
	if err := json.Unmarshal(makeCommuteBranches("if", 11, 12, 13, 14, commuteRadiusM, tag), &legs); err != nil {
		t.Fatal(err)
	}
	saved, err := json.Marshal(legs[:1])
	if err != nil {
		t.Fatal(err)
	}
	for i, trip := range []json.RawMessage{
		makeCommuteRoundtripBranches("else_if", 11, 12, 13, 14, commuteRadiusM, tag),
		makeCommuteRoundtripBranches("else_if", 13, 14, 11, 12, commuteRadiusM, tag),
	} {
		saved, err = insertCommuteBranches(saved, trip)
		if err != nil || len(commuteRoutes(saved)) != 3+i {
			t.Fatalf("extend trip %d: %s %v", i, saved, err)
		}
		if _, err := insertCommuteBranches(saved, trip); !errors.Is(err, errCommuteDuplicate) {
			t.Fatalf("repeated trip %d: %v", i, err)
		}
	}
}

func TestCommuteRuleExtensionUsesLockedBranches(t *testing.T) {
	_, db, userID, _ := systemSyncHandlerEnv(t)
	ctx := t.Context()
	tag, err := db.GetSystemTagIDByCode(ctx, userID, commuteTagSystemCode)
	if err != nil {
		t.Fatal(err)
	}
	id, err := createCommuteRule(ctx, db, userID, 11, 12, 13, 14, commuteRadiusM, tag)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := db.GetRule(ctx, id, userID)
	if err != nil {
		t.Fatal(err)
	}

	// An editor saved a different route after the handler's initial lookup.
	edited := makeCommuteBranches("if", 21, 22, 23, 24, commuteRadiusM, tag)
	if _, err := db.Pool.Exec(ctx, `
		UPDATE automation_rules SET branches = $1::jsonb, version = 7, updated_at = '2000-01-01'
		WHERE id = $2 AND user_id = $3`, edited, id, userID); err != nil {
		t.Fatal(err)
	}
	reverse := makeCommuteBranches("else_if", 23, 24, 21, 22, commuteRadiusM, tag)
	if _, err := extendCommuteRuleRaw(ctx, db, stale, reverse); !errors.Is(err, errCommuteDuplicate) {
		t.Fatalf("duplicate of edited route: %v", err)
	}
	extra := makeCommuteRoundtripBranches("else_if", 11, 12, 13, 14, commuteRadiusM, tag)
	if _, err := extendCommuteRuleRaw(ctx, db, stale, extra); err != nil {
		t.Fatal(err)
	}

	var version, count int
	var updated bool
	var saved model.AutomationRule
	if err := db.Pool.QueryRow(ctx, `
		SELECT version, updated_at > '2000-01-01', jsonb_array_length(branches), branches
		FROM automation_rules WHERE id = $1 AND user_id = $2`, id, userID).Scan(&version, &updated, &count, &saved.Branches); err != nil {
		t.Fatal(err)
	}
	if version != 8 || !updated || count != 5 ||
		!commuteRouteExists(commuteRoutes(saved.Branches), commuteRoute{21, 22, 23, 24, false}) ||
		!commuteRouteExists(commuteRoutes(saved.Branches), commuteRoute{11, 12, 13, 14, false}) {
		t.Fatalf("version=%d updated=%t branches=%s", version, updated, saved.Branches)
	}
}

func TestCommuteRuleRoundTripHTTP(t *testing.T) {
	h, db, userID, _ := systemSyncHandlerEnv(t)
	var activityID string
	if err := db.Pool.QueryRow(t.Context(), `
		INSERT INTO activities(user_id, sport_type, started_at, start_location, end_location)
		VALUES ($1, 'cycling', NOW(), ST_SetSRID(ST_Point(12, 11), 4326), ST_SetSRID(ST_Point(12, 11), 4326))
		RETURNING id`, userID).Scan(&activityID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dest string
		want int
	}{
		{"", http.StatusUnprocessableEntity},
		{`,"dest_lat":13,"dest_lon":14`, http.StatusCreated},
		{`,"dest_lat":13,"dest_lon":14`, http.StatusConflict},
		{`,"dest_lat":15,"dest_lon":16`, http.StatusOK},
	} {
		body := `{"activity_id":"` + activityID + `"` + tc.dest + `}`
		rr := httptest.NewRecorder()
		h.CreateOrExtendCommuteRule(rr, ruleSafetyRequest(http.MethodPost, "/api/v1/automation-rules/commute", userID, "", body))
		if rr.Code == http.StatusOK || rr.Code == http.StatusCreated {
			var result commuteRuleResponse
			if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil || !result.Saved || result.Applied || result.Reason != "unchanged" {
				t.Fatalf("short round trip: %v %s", err, rr.Body)
			}
		}
		if rr.Code != tc.want {
			t.Fatalf("destination %q: HTTP %d, want %d: %s", tc.dest, rr.Code, tc.want, rr.Body.String())
		}
	}
}

func TestCommuteRuleAppliesOnlySavedRouteAfterUnlock(t *testing.T) {
	h, db, user, _ := systemSyncHandlerEnv(t)
	ctx := t.Context()
	tag, err := db.GetSystemTagIDByCode(ctx, user, commuteTagSystemCode)
	if err != nil {
		t.Fatal(err)
	}
	ruleSafetyRule(t, db.Pool, user, true, nil, `[{"action":"set_visibility","params":{"visibility":"public"}}]`)
	// The tag write must be able to take the same lock on its own connection.
	fn := "test_commute_lock_" + user[:8]
	key := dbutil.AdvisoryLockKey(user + "_commute_rule")
	if _, err := db.Pool.Exec(ctx, fmt.Sprintf(`
		CREATE FUNCTION %[1]s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NOT pg_try_advisory_xact_lock(%[2]d::bigint) THEN RAISE EXCEPTION 'save lock held'; END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER %[1]s BEFORE INSERT ON activity_tags
		FOR EACH ROW WHEN (NEW.tag_id='%[3]s'::uuid) EXECUTE FUNCTION %[1]s();`, fn, key, tag)); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Pool.Exec(context.Background(), `DROP TRIGGER `+fn+` ON activity_tags; DROP FUNCTION `+fn+`();`); err != nil {
			t.Error(err)
		}
	}()
	for i, reason := range []string{"", "", "unchanged", "unchanged", "rule_inactive"} {
		var id string
		if err := db.Pool.QueryRow(ctx, `INSERT INTO activities(user_id, sport_type, started_at, start_location, end_location, has_gps, distance_m)
			VALUES ($1,'cycling',now(),ST_SetSRID(ST_Point(12,11),4326),ST_SetSRID(ST_Point($2,14),4326),true,5500)
			RETURNING id`, user, float64(13+i)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		switch i {
		case 2:
			if err := db.RecordTagRemoval(ctx, id, tag); err != nil {
				t.Fatal(err)
			}
		case 3: // the user switched the flag off
			if _, err := db.Pool.Exec(ctx, `UPDATE activities SET manual_fields='{is_commute}' WHERE id=$1`, id); err != nil {
				t.Fatal(err)
			}
		}
		if reason == "rule_inactive" {
			if _, err := db.Pool.Exec(ctx, `UPDATE automation_rules SET is_active=false WHERE user_id=$1 AND system_type='commute_auto'`, user); err != nil {
				t.Fatal(err)
			}
		}
		rr := httptest.NewRecorder()
		h.CreateOrExtendCommuteRule(rr, ruleSafetyRequest(http.MethodPost, "/api/v1/automation-rules/commute", user, "", `{"activity_id":"`+id+`"}`))
		var result commuteRuleResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil || !result.Saved || result.Created != (i == 0) || result.Applied != (reason == "") || result.Reason != reason {
			t.Fatalf("route %d: %s (%v)", i, rr.Body, err)
		}
		var valid bool
		if err := db.Pool.QueryRow(ctx, `SELECT is_commute=$3 AND visibility<>'public' FROM activities WHERE user_id=$1 AND id=$2`,
			user, id, result.Applied).Scan(&valid); err != nil || !valid {
			t.Fatalf("route %d: unexpected commute or unrelated mutation: %v", i, err)
		}
	}
}

// The rule is saved under a session lock. When the release of that lock is
// not confirmed, the handler must not go on to apply the rule.
func TestCommuteRuleDoesNotApplyAfterAnUnconfirmedRelease(t *testing.T) {
	h, db, user, _ := systemSyncHandlerEnv(t)
	ctx := t.Context()
	var id string
	if err := db.Pool.QueryRow(ctx, `INSERT INTO activities(user_id, sport_type, started_at, start_location, end_location, has_gps, distance_m)
		VALUES ($1,'cycling',now(),ST_SetSRID(ST_Point(12,11),4326),ST_SetSRID(ST_Point(13,14),4326),true,5500)
		RETURNING id`, user).Scan(&id); err != nil {
		t.Fatal(err)
	}
	h.DB = &database.DB{Pool: testdb.OpenFailing(t, "pg_advisory_unlock")}

	rr := httptest.NewRecorder()
	h.CreateOrExtendCommuteRule(rr, ruleSafetyRequest(http.MethodPost, "/api/v1/automation-rules/commute", user, "", `{"activity_id":"`+id+`"}`))
	var result commuteRuleResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil || rr.Code != http.StatusCreated ||
		!result.Saved || result.Applied || result.Reason != "apply_failed" {
		t.Fatalf("HTTP %d: %s (%v)", rr.Code, rr.Body, err)
	}
	var commute bool
	if err := db.Pool.QueryRow(ctx, `SELECT is_commute FROM activities WHERE id=$1`, id).Scan(&commute); err != nil || commute {
		t.Fatalf("activity marked as commute = %t, %v", commute, err)
	}
	testdb.WaitAdvisoryLockFree(t, db.Pool, dbutil.AdvisoryLockKey(user+"_commute_rule"))
}
