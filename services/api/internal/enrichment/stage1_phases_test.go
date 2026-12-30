package enrichment

import (
	"math"
	"reflect"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestStage1InitialFieldsByMode(t *testing.T) {
	for _, mode := range []stage1Mode{stage1Standalone, stage1Import, stage1Fusion} {
		got := newStage1Fields(mode)
		want := map[string]any{}
		if mode == stage1Import {
			want = map[string]any{
				"intensity": nil, "time_of_day": nil, "sunrise_at": nil, "sunset_at": nil,
				"efficiency_factor": nil, "variability_index": nil, "aerobic_decoupling": nil,
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("mode %d: fields = %v, want %v", mode, got, want)
		}
	}
}

func TestStage1TRIMPUsesValidSamplesAndKeepsCoordinatedLoadPrivate(t *testing.T) {
	for _, mode := range []stage1Mode{stage1Standalone, stage1Import, stage1Fusion} {
		data := &model.ActivityData{TRIMP: 72}
		for range 31 {
			data.Streams = append(data.Streams, model.StreamPoint{HeartRate: new(int16(160))})
		}
		data.Streams = append(data.Streams, model.StreamPoint{}, model.StreamPoint{HeartRate: new(int16(0))}, model.StreamPoint{HeartRate: new(int16(-5))})
		profile := &model.UserProfile{MaxHrBpm: new(200), RestingHrBpm: new(60)}
		fields := map[string]any{}
		addStage1TRIMP(fields, data, profile, mode)
		// 31 valid seconds at 71% heart-rate reserve: Edwards factor 3.
		const want = 31.0 * 3 / 60
		if math.Abs(data.TRIMP-want) > 1e-12 {
			t.Fatalf("mode %d: estimated TRIMP = %v, want %v", mode, data.TRIMP, want)
		}
		stored, present := fields["trimp"]
		if mode == stage1Standalone {
			if !present || stored != data.TRIMP {
				t.Errorf("standalone TRIMP = %v, want estimate %v", stored, data.TRIMP)
			}
		} else if present {
			t.Errorf("mode %d published preliminary TRIMP %v", mode, stored)
		}
	}
}

func TestStage1TRIMPInsufficientOrUnusableHeartRateKeepsInput(t *testing.T) {
	for _, tc := range []struct {
		name      string
		count     int
		heartRate int16
		invalid   bool
	}{
		{"no stream", 0, 160, false},
		{"only thirty valid readings", 30, 160, true},
		{"below resting heart rate", 31, 40, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := &model.ActivityData{TRIMP: 72}
			for range tc.count {
				data.Streams = append(data.Streams, model.StreamPoint{HeartRate: new(tc.heartRate)})
			}
			if tc.invalid {
				// Invalid samples must not make thirty valid readings sufficient.
				data.Streams = append(data.Streams, model.StreamPoint{}, model.StreamPoint{HeartRate: new(int16(0))})
			}
			fields := map[string]any{}
			addStage1TRIMP(fields, data, &model.UserProfile{}, stage1Standalone)
			if data.TRIMP != 72 || len(fields) != 0 {
				t.Errorf("TRIMP=%v fields=%v, want original input and no write", data.TRIMP, fields)
			}
		})
	}
}

func TestStage1AutoTagIntentsAndModifierFields(t *testing.T) {
	for _, tc := range []struct {
		name           string
		data           model.ActivityData
		custom, system []string
		fields         map[string]any
		subType        string
	}{
		{"commute modifiers", model.ActivityData{SportType: "cycling", SubType: "commuting", IsElectric: true, IsIndoor: true, IsVirtual: true, IsManualEntry: true}, nil, []string{"is_commute", "is_electric", "is_indoor", "manual_entry"}, map[string]any{"is_commute": true, "sub_type": "", "exclude_from_heatmap": true}, ""},
		{"running commute stays", model.ActivityData{SportType: "running", SubType: "commuting", IsElectric: true}, nil, nil, map[string]any{}, "commuting"},
		{"strength amrap", model.ActivityData{SportType: "strength_training", SubType: "amrap"}, []string{"AMRAP"}, nil, map[string]any{}, "amrap"},
		{"hiit emom", model.ActivityData{SportType: "hiit", SubType: "emom"}, []string{"EMOM"}, nil, map[string]any{}, "emom"},
		{"unrelated amrap", model.ActivityData{SportType: "running", SubType: "amrap"}, nil, nil, map[string]any{}, "amrap"},
		{"ultra race", model.ActivityData{SportType: "running", SubType: "ultra"}, nil, []string{"race"}, map[string]any{}, "ultra"},
		{"sailing race", model.ActivityData{SportType: "sailing", SubType: "sail_race"}, nil, []string{"race"}, map[string]any{}, "sail_race"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := map[string]any{}
			custom, intents := collectStage1AutoTags(&tc.data, fields)
			var system []string
			for _, intent := range intents {
				system = append(system, intent.systemCode)
				wantRemoval := intent.systemCode == "race" || intent.systemCode == "manual_entry"
				if intent.checkRemoval != wantRemoval {
					t.Errorf("%s removal behavior = %v, want %v", intent.systemCode, intent.checkRemoval, wantRemoval)
				}
			}
			if !slices.Equal(custom, tc.custom) || !slices.Equal(system, tc.system) || !reflect.DeepEqual(fields, tc.fields) || tc.data.SubType != tc.subType {
				t.Errorf("custom=%v system=%v fields=%v sub-type=%q; want %v, %v, %v, %q", custom, system, fields, tc.data.SubType, tc.custom, tc.system, tc.fields, tc.subType)
			}
		})
	}
}
