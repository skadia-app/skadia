package importer

import (
	"encoding/json"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestSportConflictMetadataKeepsTupleAndModifiers(t *testing.T) {
	meta := SportConflict{
		PlatformSource: "strava",
		Platform:       SportSnapshot{Sport: "cycling", SubType: "road", IsElectric: true},
		FileSource:     "fit",
		File:           SportSnapshot{Sport: "cycling", SubType: "mountain", IsIndoor: true, IsVirtual: true},
	}.metadata("example")

	if meta["platform_sub_type"] != "road" {
		t.Fatalf("platform_sub_type = %#v, want road", meta["platform_sub_type"])
	}
	if meta["file_sub_type"] != "mountain" {
		t.Fatalf("file_sub_type = %#v, want mountain", meta["file_sub_type"])
	}
	if meta["platform_is_electric"] != true {
		t.Fatalf("platform_is_electric = %#v, want true", meta["platform_is_electric"])
	}
	if meta["file_is_indoor"] != true || meta["file_is_virtual"] != true {
		t.Fatalf("file modifiers = indoor %#v virtual %#v, want true/true", meta["file_is_indoor"], meta["file_is_virtual"])
	}
}

func TestSportQuestionsSettled(t *testing.T) {
	type snap = SportSnapshot
	for _, tc := range []struct {
		name                    string
		platform, file, current snap
		want                    bool
	}{
		{"same sport everywhere", snap{Sport: "cycling", SubType: "road"}, snap{Sport: "cycling", SubType: "road"}, snap{Sport: "cycling", SubType: "road"}, true},
		{"the activity has the detail of one side", snap{Sport: "cycling", SubType: "mountain", IsElectric: true}, snap{Sport: "cycling"}, snap{Sport: "cycling", SubType: "mountain", IsElectric: true}, true},
		{"the default of a broad report", snap{Sport: "training", IsIndoor: true}, snap{Sport: "tennis"}, snap{Sport: "tennis"}, true},
		{"another setting of a broad report is missing", snap{Sport: "training", IsVirtual: true}, snap{Sport: "tennis"}, snap{Sport: "tennis"}, false},
		{"a machine is not indoors", snap{Sport: "fitness_equipment"}, snap{Sport: "rowing"}, snap{Sport: "rowing"}, false},
		{"a setting of a broad report", snap{Sport: "training", IsIndoor: true}, snap{Sport: "tennis"}, snap{Sport: "tennis", IsIndoor: true}, true},
		{"a setting of a compatible sport is missing", snap{Sport: "fitness_equipment", SubType: "indoor_rowing", IsIndoor: true}, snap{Sport: "rowing"}, snap{Sport: "rowing"}, false},
		{"a report without a sport", snap{Sport: "generic"}, snap{Sport: "running"}, snap{Sport: "running"}, true},
		{"an old name of the sport", snap{Sport: "ride"}, snap{Sport: "cycling"}, snap{Sport: "cycling"}, true},
		{"a subtype is missing", snap{Sport: "cycling", SubType: "mountain"}, snap{Sport: "cycling"}, snap{Sport: "cycling"}, false},
		{"a subtype of the file is missing", snap{Sport: "cycling"}, snap{Sport: "cycling", SubType: "mountain"}, snap{Sport: "cycling"}, false},
		{"a setting is missing", snap{Sport: "cycling", IsElectric: true}, snap{Sport: "cycling"}, snap{Sport: "cycling"}, false},
		{"a setting the subtype implies is missing", snap{Sport: "running", SubType: "treadmill"}, snap{Sport: "running"}, snap{Sport: "running", SubType: "treadmill"}, false},
		{"different sports", snap{Sport: "running"}, snap{Sport: "cycling"}, snap{Sport: "cycling"}, false},
		{"different subtypes", snap{Sport: "cycling", SubType: "mountain"}, snap{Sport: "cycling", SubType: "road"}, snap{Sport: "cycling", SubType: "road"}, false},
		{"the activity has another sport", snap{Sport: "cycling"}, snap{Sport: "cycling"}, snap{Sport: "running"}, false},
		{"the activity has more detail than both sides", snap{Sport: "cycling"}, snap{Sport: "cycling"}, snap{Sport: "cycling", SubType: "mountain"}, true},
		{"no side names a specific sport", snap{Sport: "generic"}, snap{Sport: "training"}, snap{Sport: "running"}, false},
		{"settings no side names", snap{Sport: "running"}, snap{Sport: "running"}, snap{Sport: "running", IsIndoor: true, IsVirtual: true}, false},
		{"an electric motor no side names", snap{Sport: "cycling"}, snap{Sport: "cycling"}, snap{Sport: "cycling", IsElectric: true}, false},
		{"settings one side names", snap{Sport: "running", IsIndoor: true}, snap{Sport: "running"}, snap{Sport: "running", IsIndoor: true}, true},
		{"nobody knows the sport", snap{Sport: "generic"}, snap{Sport: "generic"}, snap{Sport: "generic"}, false},
		{"only one side is known", snap{Sport: "cycling"}, snap{}, snap{Sport: "cycling"}, false},
		{"an unknown name", snap{Sport: "synthetic_sport"}, snap{Sport: "cycling"}, snap{Sport: "cycling"}, false},
	} {
		activity := &model.ActivitySummary{SportType: tc.current.Sport, IsElectric: tc.current.IsElectric, IsIndoor: tc.current.IsIndoor, IsVirtual: tc.current.IsVirtual}
		if tc.current.SubType != "" {
			activity.SubType = &tc.current.SubType
		}
		question := storedQuestion(t, SportConflict{Platform: tc.platform, File: tc.file}.metadata("example"))
		if got := SportQuestionsSettled([]*model.SportConflictMeta{question}, activity); got != tc.want {
			t.Errorf("%s: settled = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSportQuestionsSettledNeedsEveryQuestion(t *testing.T) {
	activity := &model.ActivitySummary{SportType: "cycling"}
	question := func(platform string) *model.SportConflictMeta {
		return storedQuestion(t, SportConflict{Platform: SportSnapshot{Sport: platform}, File: SportSnapshot{Sport: "cycling"}}.metadata("example"))
	}
	malformed := storedQuestion(t, map[string]any{"platform_sport": 7, "file_sport": true})
	for name, tc := range map[string]struct {
		questions []*model.SportConflictMeta
		want      bool
	}{
		"all":       {[]*model.SportConflictMeta{question("cycling"), question("cycling")}, true},
		"one real":  {[]*model.SportConflictMeta{question("cycling"), question("running")}, false},
		"malformed": {[]*model.SportConflictMeta{question("cycling"), malformed}, false},
		"none":      {nil, false},
	} {
		if got := SportQuestionsSettled(tc.questions, activity); got != tc.want {
			t.Errorf("%s: settled = %v, want %v", name, got, tc.want)
		}
	}
}

func storedQuestion(t *testing.T, metadata map[string]any) *model.SportConflictMeta {
	t.Helper()
	raw, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	return model.ParseSportConflictMeta(raw)
}
