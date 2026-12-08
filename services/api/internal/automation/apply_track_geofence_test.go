package automation

import (
	"encoding/json"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func TestCollectTrackGeofencesUsesEngineParsing(t *testing.T) {
	groups := `[{"logic":"and","conditions":[
		{"field":"geofence","op":"eq","value":{"check":"track","mode":"inside","shape":"circle","lat":"51.5","lon":"10.25","radius_m":"500"}},
		{"field":"geofence","op":"eq","value":{"check":"track","mode":"outside","shape":"circle"}},
		{"field":"geofence","op":"eq","value":{"check":"track","mode":"outside","lat":1,"lon":1,"radius_m":0}},
		{"field":"geofence","op":"eq","value":{"check":"track","mode":"inside","lat":51.5,"lon":10.25,"radius_m":500}}
	]}]`
	branches := `[{"type":"if","condition_groups":[{"logic":"and","conditions":[
		{"field":"geofence","op":"eq","value":{"check":"dwell","lat":"48","lon":11,"radius_m":300,"min_dwell_s":"1800"}},
		{"field":"geofence","op":"eq","value":{"check":"dwell","lat":"abc","lon":11,"radius_m":300}}
	]}],"actions":[]}]`
	allRules := []model.AutomationRule{
		{IsActive: true, ConditionGroups: json.RawMessage(groups), Branches: json.RawMessage(branches)},
		{IsActive: false, ConditionGroups: json.RawMessage(`[{"conditions":[{"field":"geofence","value":{"check":"track","lat":2,"lon":2,"radius_m":5}}]}]`)},
	}

	got := collectTrackGeofences(allRules)
	if len(got) != 2 {
		t.Fatalf("collected %d geofences, want 2 (invalid, duplicate and inactive skipped): %+v", len(got), got)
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
