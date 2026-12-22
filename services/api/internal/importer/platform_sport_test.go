package importer

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestPlatformSportRule(t *testing.T) {
	type snap = SportSnapshot
	for _, tc := range []struct {
		name               string
		recorded, reported snap
		contradicts        bool
		kept, corrected    snap // the result without and with Corrects
	}{
		{"same sport", snap{Sport: "tennis"}, snap{Sport: "tennis"}, false, snap{Sport: "tennis"}, snap{Sport: "tennis"}},
		{"no recorded sport", snap{Sport: "unknown", IsVirtual: true}, snap{Sport: "cycling", SubType: "mountain", IsElectric: true}, false,
			snap{"cycling", "mountain", true, false, true}, snap{"cycling", "mountain", true, false, true}},
		{"subtype and settings added", snap{Sport: "cycling"}, snap{"cycling", "gravel_cycling", true, false, false}, false,
			snap{"cycling", "gravel_cycling", true, false, false}, snap{"cycling", "gravel_cycling", true, false, false}},
		{"recording knows more", snap{"cycling", "indoor_cycling", true, true, true}, snap{Sport: "cycling"}, false,
			snap{"cycling", "indoor_cycling", true, true, true}, snap{"cycling", "indoor_cycling", true, true, true}},
		{"specific recorded sport of a broad report", snap{Sport: "kayaking"}, snap{Sport: "paddling"}, false, snap{Sport: "kayaking"}, snap{Sport: "kayaking"}},
		{"broad recorded sport", snap{Sport: "paddling"}, snap{Sport: "kayaking"}, false, snap{Sport: "kayaking"}, snap{Sport: "kayaking"}},
		{"strength within training", snap{Sport: "strength_training"}, snap{Sport: "training"}, false, snap{Sport: "strength_training"}, snap{Sport: "strength_training"}},
		{"any sport within general training", snap{Sport: "tennis"}, snap{Sport: "training", IsIndoor: true}, false, snap{Sport: "tennis"}, snap{Sport: "tennis"}},
		{"a machine within general training", snap{"fitness_equipment", "elliptical", false, true, false}, snap{Sport: "training", IsIndoor: true}, false,
			snap{"fitness_equipment", "elliptical", false, true, false}, snap{"fitness_equipment", "elliptical", false, true, false}},
		{"a machine instead of general training", snap{Sport: "training"}, snap{"fitness_equipment", "stair_climbing", false, true, false}, false,
			snap{"fitness_equipment", "stair_climbing", false, true, false}, snap{"fitness_equipment", "stair_climbing", false, true, false}},
		{"a rowing machine within general training", snap{"fitness_equipment", "indoor_rowing", false, true, false}, snap{Sport: "training", IsIndoor: true}, false,
			snap{"fitness_equipment", "indoor_rowing", false, true, false}, snap{"fitness_equipment", "indoor_rowing", false, true, false}},
		{"a rowing machine instead of general training", snap{Sport: "training"}, snap{"fitness_equipment", "indoor_rowing", false, true, false}, false,
			snap{"fitness_equipment", "indoor_rowing", false, true, false}, snap{"fitness_equipment", "indoor_rowing", false, true, false}},
		{"a rowing machine reported as some machine", snap{"fitness_equipment", "indoor_rowing", false, true, false}, snap{Sport: "fitness_equipment", IsIndoor: true}, false,
			snap{"fitness_equipment", "indoor_rowing", false, true, false}, snap{"fitness_equipment", "indoor_rowing", false, true, false}},
		{"a rowing machine is rowing", snap{"fitness_equipment", "indoor_rowing", false, true, false}, snap{Sport: "rowing"}, false,
			snap{"fitness_equipment", "indoor_rowing", false, true, false}, snap{"fitness_equipment", "indoor_rowing", false, true, false}},
		{"a hike with the wrong profile is outdoors", snap{Sport: "fitness_equipment", IsIndoor: true}, snap{Sport: "hiking"}, true,
			snap{Sport: "fitness_equipment", IsIndoor: true}, snap{Sport: "hiking"}},
		{"a run on a machine stays indoors", snap{Sport: "fitness_equipment", IsIndoor: true}, snap{Sport: "running"}, true,
			snap{Sport: "fitness_equipment", IsIndoor: true}, snap{Sport: "running", IsIndoor: true}},
		{"downhill is a mountain bike ride", snap{Sport: "cycling", SubType: "downhill"}, snap{Sport: "cycling", SubType: "mountain", IsElectric: true}, false,
			snap{Sport: "cycling", SubType: "downhill", IsElectric: true}, snap{Sport: "cycling", SubType: "downhill", IsElectric: true}},
		{"more precise kind of cycling", snap{Sport: "cycling", SubType: "mountain"}, snap{Sport: "cycling", SubType: "downhill"}, false,
			snap{Sport: "cycling", SubType: "downhill"}, snap{Sport: "cycling", SubType: "downhill"}},
		{"a run is no general training", snap{Sport: "running"}, snap{Sport: "training"}, true, snap{Sport: "running"}, snap{Sport: "training"}},
		{"a kind of training", snap{Sport: "training", SubType: "hiit"}, snap{Sport: "tennis"}, true, snap{Sport: "training", SubType: "hiit"}, snap{Sport: "tennis"}},
		{"different subtype", snap{"cycling", "road", false, true, false}, snap{Sport: "cycling", SubType: "mountain", IsElectric: true}, true,
			snap{"cycling", "road", false, true, false}, snap{"cycling", "mountain", true, true, false}},
		{"different sport", snap{"cycling", "road", true, true, false}, snap{Sport: "hiking"}, true, snap{"cycling", "road", true, true, false}, snap{Sport: "hiking"}},
		{"a virtual recording stays virtual", snap{Sport: "cycling", IsVirtual: true}, snap{Sport: "running"}, true, snap{Sport: "cycling", IsVirtual: true}, snap{Sport: "running", IsVirtual: true}},
		{"different sports without a segment group", snap{Sport: "tennis"}, snap{Sport: "yoga"}, true, snap{Sport: "tennis"}, snap{Sport: "yoga"}},
		{"another name of the discipline", snap{Sport: "alpine_skiing", SubType: "backcountry"}, snap{Sport: "backcountry_skiing"}, false,
			snap{Sport: "alpine_skiing", SubType: "backcountry"}, snap{Sport: "alpine_skiing", SubType: "backcountry"}},
	} {
		for _, corrects := range []bool{false, true} {
			p := &PlatformSport{Source: "example", Reported: tc.reported, Corrects: corrects}
			data := &model.ActivityData{
				SportType: tc.recorded.Sport, SubType: tc.recorded.SubType,
				IsElectric: tc.recorded.IsElectric, IsIndoor: tc.recorded.IsIndoor, IsVirtual: tc.recorded.IsVirtual,
			}
			p.Apply(data)
			want := tc.kept
			if corrects {
				want = tc.corrected
			}
			if got := SportSnapshotOf(data); got != want || p.ContradictsRecording() != tc.contradicts {
				t.Errorf("%s, corrects=%v: %+v contradiction=%v, want %+v contradiction=%v", tc.name, corrects, got, p.ContradictsRecording(), want, tc.contradicts)
			}
		}
	}
	var none *PlatformSport
	none.Apply(&model.ActivityData{SportType: "cycling"})
}
