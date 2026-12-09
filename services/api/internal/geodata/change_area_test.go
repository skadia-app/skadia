package geodata

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func TestParseChangeAreaParams(t *testing.T) {
	const at = `"area_created_at":"2026-12-01T08:15:30.123456Z"`
	p, err := ParseChangeAreaParams(json.RawMessage(`{"area_id":"testland",` + at +
		`,"label":"Testland","add_features":["coverage","elevation"],"remove_features":["routing_brouter"],"auto_update":false}`))
	if err != nil {
		t.Fatalf("valid params: %v", err)
	}
	want := time.Date(2026, 12, 1, 8, 15, 30, 123456000, time.UTC)
	if p.AreaID != "testland" || !p.AreaCreatedAt.Equal(want) || p.Label != "Testland" || p.Delete || p.Confirmed {
		t.Fatalf("params = %+v", p)
	}
	// Canonical order.
	if !slices.Equal(p.AddFeatures, []Feature{FeatureElevation, FeatureCoverage}) ||
		!slices.Equal(p.RemoveFeatures, []Feature{FeatureRoutingBRouter}) || p.AutoUpdate == nil || *p.AutoUpdate {
		t.Fatalf("change = %+v", p)
	}
	if _, err := ParseChangeAreaParams(json.RawMessage(`{"area_id":"testland",` + at + `,"delete":true,"confirmed":true}`)); err != nil {
		t.Fatalf("planned removal: %v", err)
	}
	if _, err := ParseChangeAreaParams(json.RawMessage(`{"area_id":"testland",` + at +
		`,"remove_features":["osm_data","coverage"],"confirmed":true}`)); err != nil {
		t.Fatalf("confirmed removal of osm_data: %v", err)
	}

	featureCode := func(err error) string {
		var fe *FeatureError
		if errors.As(err, &fe) {
			return fe.Code
		}
		return ""
	}
	for _, tc := range []struct {
		name, raw string
		check     func(error) bool
	}{
		{"not an object", `[]`, func(e error) bool { return errors.Is(e, ErrInvalidArea) }},
		{"unknown field", `{"area_id":"testland",` + at + `,"auto_update":true,"set_features":["osm_data"]}`,
			func(e error) bool { return errors.Is(e, ErrInvalidArea) }},
		{"invalid id", `{"area_id":"Test Land",` + at + `,"auto_update":true}`, func(e error) bool { return errors.Is(e, ErrInvalidArea) }},
		{"no creation time", `{"area_id":"testland","auto_update":true}`, func(e error) bool { return errors.Is(e, ErrInvalidArea) }},
		{"unknown feature", `{"area_id":"testland",` + at + `,"add_features":["sea"]}`,
			func(e error) bool { return featureCode(e) == CodeUnknownFeature }},
		{"repeated feature", `{"area_id":"testland",` + at + `,"add_features":["elevation","elevation"]}`,
			func(e error) bool { return featureCode(e) == CodeDuplicateFeature }},
		{"added and removed", `{"area_id":"testland",` + at + `,"add_features":["elevation"],"remove_features":["elevation"]}`,
			func(e error) bool { return featureCode(e) == CodeDuplicateFeature }},
		{"removal with a change", `{"area_id":"testland",` + at + `,"delete":true,"confirmed":true,"auto_update":true}`,
			func(e error) bool { return errors.Is(e, ErrInvalidArea) }},
		{"nothing planned", `{"area_id":"testland",` + at + `,"add_features":[]}`, func(e error) bool {
			ae, ok := errors.AsType[*AreaError](e)
			return ok && ae.Code == CodeNothingPlanned
		}},
		{"removal without confirmation", `{"area_id":"testland",` + at + `,"delete":true}`,
			func(e error) bool { return errors.Is(e, ErrConfirmRequired) }},
		{"osm_data removal without confirmation", `{"area_id":"testland",` + at + `,"remove_features":["osm_data"]}`,
			func(e error) bool { return errors.Is(e, ErrConfirmRequired) }},
	} {
		_, err := ParseChangeAreaParams(json.RawMessage(tc.raw))
		if err == nil || !tc.check(err) {
			t.Errorf("%s: err = %v", tc.name, err)
		}
	}
}

func TestChangeAreaNotificationParams(t *testing.T) {
	on := true
	p := ChangeAreaParams{AddFeatures: []Feature{FeatureElevation}, AutoUpdate: &on}
	raw, err := json.Marshal(p.notificationParams("Testland", ""))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(raw); got != `{"add_features":["elevation"],"auto_update":true,"delete":false,"label":"Testland","reason":null,"remove_features":[]}` {
		t.Fatalf("applied params = %s", got)
	}
	raw, err = json.Marshal(ChangeAreaParams{Delete: true}.notificationParams("Testland", SkipAreaGone))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(raw); got != `{"add_features":[],"auto_update":null,"delete":true,"label":"Testland","reason":"area_gone","remove_features":[]}` {
		t.Fatalf("skipped params = %s", got)
	}
}

// A planned change runs once: the definition offers admins once schedules
// only.
func TestChangeAreaDefinition_OnceOnly(t *testing.T) {
	def := ChangeAreaDefinition(NewAreaChanger(ChangeAreaConfig{}), NewAdoptionGate(nil))
	if !slices.Equal(def.ScheduleKinds, []string{tasks.KindOnce}) {
		t.Fatalf("schedule kinds = %v", def.ScheduleKinds)
	}
	for _, k := range []string{tasks.KindInterval, tasks.KindCalendar} {
		if def.OffersKind(k) {
			t.Errorf("offers %s", k)
		}
	}
}
