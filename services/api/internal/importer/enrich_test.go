package importer

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

//go:fix inline
func ptr[T any](v T) *T { return new(v) }

// governedTotalsKeys are the columns only ApplyActivityTotals writes.
var governedTotalsKeys = []string{
	"distance_m", "elevation_gain_m", "elevation_loss_m", "moving_time_s",
	"avg_speed_ms", "max_speed_ms", "distance_source", "elevation_source",
}

func fullTotalsData() *model.ActivityData {
	return &model.ActivityData{
		DistanceM: 12000, ElevationGainM: 640, ElevationLossM: 630, MovingTimeS: 7200,
		AvgSpeedMS: 1.6, MaxSpeedMS: 3.1, AvgHeartRate: 130,
	}
}

// TestBuildEnrichFields_NoGovernedTotals: the governed totals go through
// ApplyActivityTotals, never through the enrichment field map.
func TestBuildEnrichFields_NoGovernedTotals(t *testing.T) {
	fields := buildEnrichFields(&model.Activity{}, fullTotalsData())
	for _, key := range governedTotalsKeys {
		if _, ok := fields[key]; ok {
			t.Errorf("%s must not be in buildEnrichFields", key)
		}
	}
	if fields["avg_heart_rate"] != 130.0 {
		t.Errorf("avg_heart_rate = %v, want 130 (other fields still enriched)", fields["avg_heart_rate"])
	}
}

// TestBuildEnrichFields_MaxMinElevation stellt sicher, dass max/min_elevation_m
// propagiert werden wenn fehlend.
func TestBuildEnrichFields_MaxMinElevation(t *testing.T) {
	existing := &model.Activity{}
	newData := &model.ActivityData{MaxElevationM: 2500.0, MinElevationM: 800.0}

	fields := buildEnrichFields(existing, newData)

	if _, ok := fields["max_elevation_m"]; !ok {
		t.Error("max_elevation_m fehlt in fields")
	}
	if _, ok := fields["min_elevation_m"]; !ok {
		t.Error("min_elevation_m fehlt in fields")
	}
}

// TestBuildReplaceFields_NoGovernedTotals: the governed totals go through
// ApplyActivityTotals, never through the replace field map.
func TestBuildReplaceFields_NoGovernedTotals(t *testing.T) {
	fields := buildReplaceFields(nil, fullTotalsData())
	for _, key := range governedTotalsKeys {
		if _, ok := fields[key]; ok {
			t.Errorf("%s must not be in buildReplaceFields", key)
		}
	}
	if fields["avg_heart_rate"] != 130.0 {
		t.Errorf("avg_heart_rate = %v, want 130", fields["avg_heart_rate"])
	}
}

func TestFileTotals(t *testing.T) {
	d := fullTotalsData()
	d.ElevationLossM = 0
	d.TotalsOrigins = model.TotalsOrigins{Distance: model.OriginPlatform}
	ft := FileTotals(d)
	if ft.DistanceM == nil || *ft.DistanceM != 12000 || ft.MovingTimeS == nil || *ft.MovingTimeS != 7200 ||
		ft.ElevationGainM == nil || *ft.ElevationGainM != 640 || ft.AvgSpeedMS == nil || *ft.AvgSpeedMS != 1.6 ||
		ft.MaxSpeedMS == nil || *ft.MaxSpeedMS != 3.1 {
		t.Fatalf("FileTotals = %+v, want the parsed values", ft)
	}
	if ft.ElevationLossM != nil {
		t.Errorf("zero loss = %v, want absent", *ft.ElevationLossM)
	}
	if ft.Origins.Distance != model.OriginPlatform || ft.Origins.Elevation != "" {
		t.Errorf("origins = %+v, want passed through (defaults are the write path's)", ft.Origins)
	}
	if got := FileTotals(&model.ActivityData{}); got.DistanceM != nil || got.MovingTimeS != nil {
		t.Errorf("empty data = %+v, want all absent", got)
	}
}

func TestIsDifferentFile(t *testing.T) {
	h := "abc"
	empty := ""
	cases := []struct {
		name     string
		existing *string
		newHash  string
		want     bool
	}{
		{"same hash", &h, "abc", false},
		{"other hash", &h, "def", true},
		{"no stored hash", nil, "abc", true},
		{"empty stored hash", &empty, "abc", true},
		{"no new hash", &h, "", true},
	}
	for _, c := range cases {
		got := isDifferentFile(&model.Activity{FileHash: c.existing}, &model.ActivityData{FileHash: c.newHash})
		if got != c.want {
			t.Errorf("%s: isDifferentFile = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestBuildReplaceFields_MaxMinElevation stellt sicher, dass max/min_elevation_m
// in ReplaceActivity enthalten sind.
func TestBuildReplaceFields_MaxMinElevation(t *testing.T) {
	newData := &model.ActivityData{MaxElevationM: 3000.0, MinElevationM: 500.0}

	fields := buildReplaceFields(nil, newData)

	if _, ok := fields["max_elevation_m"]; !ok {
		t.Error("max_elevation_m fehlt in buildReplaceFields")
	}
	if _, ok := fields["min_elevation_m"]; !ok {
		t.Error("min_elevation_m fehlt in buildReplaceFields")
	}
}

func TestBuildReplaceFieldsIncludesSportTupleAndModifiers(t *testing.T) {
	newData := &model.ActivityData{
		SportType:  "cycling",
		SubType:    "mountain",
		IsElectric: true,
		IsIndoor:   true,
		IsVirtual:  true,
	}

	fields := buildReplaceFields(nil, newData)

	for _, key := range []string{"sport_type", "sub_type", "parsed_sport_type", "parsed_sub_type", "is_electric", "is_indoor", "is_virtual", "exclude_from_heatmap"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("%s fehlt in buildReplaceFields", key)
		}
	}
}

func TestBuildReplaceFieldsPreservesManualSportTupleAndModifiers(t *testing.T) {
	existing := &model.Activity{
		SportTypeIsManual: true,
	}
	newData := &model.ActivityData{
		SportType:  "cycling",
		SubType:    "mountain",
		IsElectric: true,
		IsIndoor:   true,
		IsVirtual:  true,
	}

	fields := buildReplaceFields(existing, newData)

	for _, key := range []string{"sport_type", "sub_type", "is_electric", "is_indoor", "is_virtual", "exclude_from_heatmap"} {
		if _, ok := fields[key]; ok {
			t.Fatalf("%s must not be overwritten for manual sport decisions", key)
		}
	}
	if fields["parsed_sport_type"] != "cycling" || fields["parsed_sub_type"] != "mountain" {
		t.Fatalf("parsed tuple = %#v/%#v, want cycling/mountain import snapshot", fields["parsed_sport_type"], fields["parsed_sub_type"])
	}
}

func TestDuplicateSportUpdateFieldsRefinesTupleAndAdditiveModifiers(t *testing.T) {
	existing := &model.Activity{SportType: "cycling"}
	newData := &model.ActivityData{
		SportType:  "cycling",
		SubType:    "mountain",
		IsElectric: true,
		IsVirtual:  true,
	}

	fields := duplicateSportUpdateFields(existing, newData)

	if fields["sub_type"] != "mountain" {
		t.Fatalf("sub_type update = %#v, want mountain", fields["sub_type"])
	}
	if fields["is_electric"] != true {
		t.Fatalf("is_electric update = %#v, want true", fields["is_electric"])
	}
	if fields["is_virtual"] != true {
		t.Fatalf("is_virtual update = %#v, want true", fields["is_virtual"])
	}
	if fields["exclude_from_heatmap"] != true {
		t.Fatalf("exclude_from_heatmap update = %#v, want true", fields["exclude_from_heatmap"])
	}
}

func TestDuplicateSportUpdateFieldsPreservesManualSportDecision(t *testing.T) {
	existing := &model.Activity{SportType: "cycling", SportTypeIsManual: true}
	newData := &model.ActivityData{
		SportType:  "cycling",
		SubType:    "mountain",
		IsElectric: true,
		IsVirtual:  true,
	}

	fields := duplicateSportUpdateFields(existing, newData)

	if len(fields) != 0 {
		t.Fatalf("duplicate sport update fields = %#v, want none for manual sport decision", fields)
	}
}
