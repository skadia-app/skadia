package automation

import (
	"encoding/json"
	"testing"
	"time"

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
	if rules.LegacyDecision(flat, old).Status != "no_match" || rules.Decide(flat, input, false).Status != "matched" || old["sun_elevation"] == nil || input["sun_elevation"] != nil {
		t.Fatalf("incorrect comparison inputs: old=%v new=%v", old, input)
	}
	// The old batch shared any keys prepared by a grouped rule.
	grouped := flat
	grouped.ConditionGroups = json.RawMessage(`[{"logic":"and","conditions":` + string(flat.Conditions) + `}]`)
	all, newOnly = comparisonGeofences([]model.AutomationRule{flat, grouped})
	if len(all) != 1 || len(newOnly) != 0 || rules.LegacyDecision(flat, legacyProjection(input, newOnly)).Status != "matched" {
		t.Fatalf("shared track: %v %v", all, newOnly)
	}
}
