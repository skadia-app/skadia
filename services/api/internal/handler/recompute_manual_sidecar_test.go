package handler

import (
	"reflect"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func TestActivityDataFromManualSidecarPreservesModifierState(t *testing.T) {
	startedAt := time.Date(2026, 5, 6, 12, 30, 0, 0, time.UTC)
	manual := &sidecar.ManualActivityFile{
		FileFormat:     "manual",
		Source:         "manual",
		SportType:      "cycling",
		SubType:        "mountain",
		StartedAt:      startedAt,
		ElapsedTimeS:   3600,
		MovingTimeS:    3500,
		DistanceM:      12345,
		ElevationGainM: 450,
		ElevationLossM: 440,
	}
	setGeneratedManualSidecarModifierFields(t, manual, true)
	data := activityDataFromManualSidecar(manual)

	for _, key := range sport.SportModifierKeysWithCapability("activity_state") {
		modifier, _ := sport.SportModifierByKey(key)
		if !reflect.ValueOf(data).Elem().FieldByName(modifier.GoField).Bool() {
			t.Fatalf("activity data %s = false, want true", modifier.GoField)
		}
	}
	if !data.EndedAt.Equal(startedAt.Add(time.Hour)) {
		t.Fatalf("EndedAt = %v, want %v", data.EndedAt, startedAt.Add(time.Hour))
	}
}

func TestManualSidecarEnrichmentFieldsPreservesManualTitle(t *testing.T) {
	title := "Parsed sidecar title"
	description := "Parsed sidecar description"
	manual := &sidecar.ManualActivityFile{
		Title:       title,
		Description: description,
	}

	fields := manualSidecarEnrichmentFields(manual, &model.Activity{TitleIsManual: true})
	if _, ok := fields["title"]; ok {
		t.Fatal("manual title was included in enrichment fields")
	}
	if got := fields["description"]; got != description {
		t.Fatalf("description = %#v, want %q", got, description)
	}

	fields = manualSidecarEnrichmentFields(manual, &model.Activity{TitleIsManual: false})
	if got := fields["title"]; got != title {
		t.Fatalf("title = %#v, want %q", got, title)
	}
}

func setGeneratedManualSidecarModifierFields(t *testing.T, value *sidecar.ManualActivityFile, selected bool) {
	t.Helper()
	target := reflect.ValueOf(value).Elem()
	for _, key := range sport.SportModifierKeysWithCapability("activity_state") {
		modifier, _ := sport.SportModifierByKey(key)
		field := target.FieldByName(modifier.GoField)
		if !field.IsValid() || !field.CanSet() || field.Kind() != reflect.Bool {
			t.Fatalf("ManualActivityFile missing settable bool field %s", modifier.GoField)
		}
		field.SetBool(selected)
	}
}

func TestKeepStoredTotalsAbsentFromSidecar(t *testing.T) {
	old := []byte(`{"schema_version":1,"file_format":"strava_csv","sport_type":"cycling","started_at":"2026-05-03T09:08:00Z","elapsed_time_s":3600,"distance_m":1000,"elevation_gain_m":50,"created_at":"2026-05-03T09:08:00Z"}`)
	mf, err := sidecar.ParseManualActivityFile(old)
	if err != nil {
		t.Fatal(err)
	}
	data := activityDataFromManualSidecar(mf)
	moving, elapsed := 3000, 9999
	loss, avg, max, gain := 40.0, 2.5, 8.0, 999.0
	keepStoredTotalsAbsentFromSidecar(data, &model.Activity{
		ElapsedTimeS: &elapsed, MovingTimeS: &moving, ElevationGainM: &gain,
		ElevationLossM: &loss, AvgSpeedMS: &avg, MaxSpeedMS: &max,
	})
	if data.MovingTimeS != 3000 || data.ElevationLossM != 40 || data.AvgSpeedMS != 2.5 || data.MaxSpeedMS != 8 {
		t.Fatalf("absent totals not kept: %+v", data)
	}
	if data.ElapsedTimeS != 3600 || data.ElevationGainM != 50 {
		t.Fatalf("sidecar totals overridden: elapsed %d gain %v", data.ElapsedTimeS, data.ElevationGainM)
	}
	keepStoredTotalsAbsentFromSidecar(data, nil)
}

func TestKeepStoredTotalsAbsentFromSidecarKeepsHeartRateAndElevationExtremes(t *testing.T) {
	mf := &sidecar.ManualActivityFile{FileFormat: "strava_csv", SportType: "cycling", AvgHeartRate: 140}
	data := activityDataFromManualSidecar(mf)
	maxHR, maxElev, minElev, cad, temp := 170, 900.0, 300.0, 80.0, 12.0
	cal := 500
	avgHR := 99.0
	keepStoredTotalsAbsentFromSidecar(data, &model.Activity{
		AvgHeartRate: &avgHR, MaxHeartRate: &maxHR, MaxElevationM: &maxElev, MinElevationM: &minElev,
		AvgCadence: &cad, AvgTemperatureC: &temp, TotalCalories: &cal,
	})
	if data.AvgHeartRate != 140 {
		t.Fatalf("sidecar avg HR overridden: %v", data.AvgHeartRate)
	}
	if data.MaxHeartRate != 170 || data.MaxElevationM != 900 || data.MinElevationM != 300 ||
		data.AvgCadence != 80 || data.AvgTemperatureC != 12 || data.TotalCalories != 500 {
		t.Fatalf("stored values not kept: %+v", data)
	}
}
