package geodata

import (
	"encoding/json"
	"errors"
	"fmt"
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

	// The offline detail alone is a change.
	if p, err := ParseChangeAreaParams(json.RawMessage(`{"area_id":"testland",` + at + `,"offline_detail":12}`)); err != nil ||
		p.OfflineDetail == nil || *p.OfflineDetail != 12 || p.editRequest().OfflineMaxZoom != p.OfflineDetail ||
		p.editRequest().ConfirmLegacyReplace {
		t.Fatalf("detail alone: %+v, %v", p, err)
	}
	areaCode := func(err error) string {
		if ae, ok := errors.AsType[*AreaError](err); ok {
			return ae.Code
		}
		return ""
	}
	featureCode := func(err error) string {
		if fe, ok := errors.AsType[*FeatureError](err); ok {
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
		{"offline detail out of range", `{"area_id":"testland",` + at + `,"offline_detail":16}`,
			func(e error) bool { return areaCode(e) == CodeOfflineDetailInvalid }},
		{"offline detail with its feature removed", `{"area_id":"testland",` + at +
			`,"remove_features":["offline_map"],"offline_detail":12}`,
			func(e error) bool { return areaCode(e) == CodeOfflineDetailWithoutFeature }},
		{"removal with an offline detail", `{"area_id":"testland",` + at + `,"delete":true,"confirmed":true,"offline_detail":12}`,
			func(e error) bool { return errors.Is(e, ErrInvalidArea) && areaCode(e) == "" }},
	} {
		_, err := ParseChangeAreaParams(json.RawMessage(tc.raw))
		if err == nil || !tc.check(err) {
			t.Errorf("%s: err = %v", tc.name, err)
		}
	}
}

func TestChangeAreaNotificationParams(t *testing.T) {
	on := true
	p := ChangeAreaParams{AreaID: "andorra", Label: "Testland", Kind: AreaKindCatalog,
		AddFeatures: []Feature{FeatureElevation}, AutoUpdate: &on}
	raw, err := json.Marshal(p.planned().notificationParams(p.subject(), ""))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(raw); got != `{"add_features":["elevation"],"area_id":"andorra","auto_update":true,"delete":false,`+
		`"iso":["AD"],"kind":"catalog","label":"Testland","label_default":false,"offline_detail":null,"reason":null,`+
		`"region_id":"andorra","remove_features":[]}` {
		t.Fatalf("applied params = %s", got)
	}
	// A rectangle has no region; without kind (planned before kinds were
	// stored) both are null; without a label the id stands in.
	gone := ChangeAreaParams{AreaID: "rect-1", Kind: AreaKindBBox, Delete: true}
	raw, err = json.Marshal(gone.planned().notificationParams(gone.subject(), SkipAreaGone))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(raw); got != `{"add_features":[],"area_id":"rect-1","auto_update":null,"delete":true,`+
		`"iso":[],"kind":"bbox","label":"rect-1","label_default":false,"offline_detail":null,"reason":"area_gone",`+
		`"region_id":null,"remove_features":[]}` {
		t.Fatalf("skipped params = %s", got)
	}
	detail := ChangeAreaParams{AreaID: "rect-2", Kind: AreaKindBBox, OfflineDetail: new(14)}
	if got := detail.planned().notificationParams(detail.subject(), ""); got["offline_detail"] != 14 {
		t.Fatalf("detail params = %v", got)
	}
	old := ChangeAreaParams{AreaID: "andorra", Label: "Andorra"}
	if got := old.subject().params(); got["kind"] != nil || got["region_id"] != nil || got["label_default"] != false ||
		len(got["iso"].([]string)) != 0 {
		t.Fatalf("params without kind = %v", got)
	}
	// A catalogue area that keeps the region's label names it by default;
	// without a planned label the region's label stands in.
	for _, p := range []ChangeAreaParams{
		{AreaID: "andorra", Label: "Andorra", Kind: AreaKindCatalog},
		{AreaID: "andorra", Kind: AreaKindCatalog},
	} {
		got := p.subject().params()
		if got["label"] != "Andorra" || got["label_default"] != true || !slices.Equal(got["iso"].([]string), []string{"AD"}) {
			t.Fatalf("default label: %v", got)
		}
	}
}

func TestChangeAreaEffectiveDelta(t *testing.T) {
	before := Area{Features: []Feature{FeatureOSMData, FeatureCoverage}, AutoUpdate: true}
	after := Area{Features: []Feature{FeatureOSMData, FeatureElevation}, AutoUpdate: true}
	d := effectiveDelta(before, after, false)
	if !slices.Equal(d.add, []Feature{FeatureElevation}) || !slices.Equal(d.remove, []Feature{FeatureCoverage}) ||
		d.autoUpdate != nil || d.delete || !d.changesFeatures() {
		t.Fatalf("delta = %+v", d)
	}
	after.Features, after.AutoUpdate = before.Features, false
	d = effectiveDelta(before, after, false)
	if len(d.add) != 0 || len(d.remove) != 0 || d.autoUpdate == nil || *d.autoUpdate || d.changesFeatures() {
		t.Fatalf("auto update only = %+v", d)
	}
	if d := effectiveDelta(before, before, true); !d.delete || !d.changesFeatures() {
		t.Fatalf("removal = %+v", d)
	}
}

func TestChangeAreaRefusalParams(t *testing.T) {
	s := changeSubject{label: "Testland", areaID: "andorra", kind: AreaKindCatalog}
	for _, tc := range []struct {
		err                       error
		reason, feature, requires any
	}{
		{&FeatureError{Code: CodeRequirementMissing, Feature: FeatureRoutingBRouter, Requires: FeatureOSMData},
			CodeRequirementMissing, "routing_brouter", "osm_data"},
		{fmt.Errorf("x: %w", &FeatureError{Code: CodeFeatureNotOffered, Feature: FeatureElevation}),
			CodeFeatureNotOffered, "elevation", nil},
		{&FeatureError{Code: CodeNoFeature}, CodeNoFeature, nil, nil},
		{ErrConfirmRequired, "confirm_required", nil, nil},
		{fmt.Errorf("%w: broken", ErrInvalidArea), "invalid_area", nil, nil},
	} {
		got := refusalParams(s, tc.err)
		if got["reason"] != tc.reason || got["feature"] != tc.feature || got["requires"] != tc.requires ||
			got["label"] != "Testland" || got["area_id"] != "andorra" || got["kind"] != AreaKindCatalog ||
			got["region_id"] != "andorra" || got["label_default"] != false ||
			!slices.Equal(got["iso"].([]string), []string{"AD"}) || len(got) != 9 {
			t.Errorf("%v: params = %v", tc.err, got)
		}
	}
}

func TestChangeAreaWorkingRetryBacksOff(t *testing.T) {
	want := []time.Duration{10 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 2 * time.Hour, 2 * time.Hour}
	for n, w := range want {
		if got := workingRetryAfter(n); got != w {
			t.Errorf("after %d skips: %s, want %s", n, got, w)
		}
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
