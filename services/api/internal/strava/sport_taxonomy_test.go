package strava

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/importmetrics"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestNormalizeStravaSportFields(t *testing.T) {
	tests := []struct {
		input        string
		wantSport    string
		wantSubType  string
		wantElectric bool
		wantIndoor   bool
		wantVirtual  bool
	}{
		{input: "Ride", wantSport: "cycling"},
		{input: "Radfahrt", wantSport: "cycling"},
		{input: "Radfahren", wantSport: "cycling"},
		{input: "E-Bike Ride", wantSport: "cycling", wantElectric: true},
		{input: "EBikeRide", wantSport: "cycling", wantElectric: true},
		{input: "E-Bike-Radfahrt", wantSport: "cycling", wantElectric: true},
		{input: "E-Bike", wantSport: "cycling", wantElectric: true},
		{input: "Mountain Bike Ride", wantSport: "cycling", wantSubType: "mountain"},
		{input: "MountainBikeRide", wantSport: "cycling", wantSubType: "mountain"},
		{input: "Mountainbiking", wantSport: "cycling", wantSubType: "mountain"},
		{input: "Mountainbike-Fahrt", wantSport: "cycling", wantSubType: "mountain"},
		{input: "E-Mountainbike-Fahrt", wantSport: "cycling", wantSubType: "mountain", wantElectric: true},
		{input: "E-Mountain Bike Ride", wantSport: "cycling", wantSubType: "mountain", wantElectric: true},
		{input: "EMountainBikeRide", wantSport: "cycling", wantSubType: "mountain", wantElectric: true},
		{input: "Gravel Ride", wantSport: "cycling", wantSubType: "gravel_cycling"},
		{input: "GravelRide", wantSport: "cycling", wantSubType: "gravel_cycling"},
		{input: "Gravelbike", wantSport: "cycling", wantSubType: "gravel_cycling"},
		{input: "Gravel-Radfahrt", wantSport: "cycling", wantSubType: "gravel_cycling"},
		{input: "Gravel-Fahrt", wantSport: "cycling", wantSubType: "gravel_cycling"},
		{input: "Virtual Ride", wantSport: "cycling", wantVirtual: true},
		{input: "VirtualRide", wantSport: "cycling", wantVirtual: true},
		{input: "Virtuelles Radfahren", wantSport: "cycling", wantVirtual: true},
		{input: "Virtuelle Radfahrt", wantSport: "cycling", wantVirtual: true},
		{input: "Indoor Cycling", wantSport: "cycling", wantSubType: "indoor_cycling", wantIndoor: true},
		{input: "Indoor-Radfahren", wantSport: "cycling", wantSubType: "indoor_cycling", wantIndoor: true},
		{input: "Spinning", wantSport: "cycling", wantSubType: "indoor_cycling", wantIndoor: true},
		{input: "Handcycle", wantSport: "cycling", wantSubType: "hand_cycling"},
		{input: "Handbike-Fahrt", wantSport: "cycling", wantSubType: "hand_cycling"},
		{input: "Velomobile", wantSport: "cycling"},
		{input: "Run", wantSport: "running"},
		{input: "Lauf", wantSport: "running"},
		{input: "Laufen", wantSport: "running"},
		{input: "Trail Run", wantSport: "running", wantSubType: "trail"},
		{input: "TrailRun", wantSport: "running", wantSubType: "trail"},
		{input: "Trailrunning", wantSport: "running", wantSubType: "trail"},
		{input: "Trailrun", wantSport: "running", wantSubType: "trail"},
		{input: "Traillauf", wantSport: "running", wantSubType: "trail"},
		{input: "Treadmill", wantSport: "running", wantSubType: "treadmill", wantIndoor: true},
		{input: "Treadmill-Lauf", wantSport: "running", wantSubType: "treadmill", wantIndoor: true},
		{input: "Laufband", wantSport: "running", wantSubType: "treadmill", wantIndoor: true},
		{input: "Virtual Run", wantSport: "running", wantVirtual: true},
		{input: "VirtualRun", wantSport: "running", wantVirtual: true},
		{input: "Virtuelles Laufen", wantSport: "running", wantVirtual: true},
		{input: "Virtueller Lauf", wantSport: "running", wantVirtual: true},
		{input: "Hike", wantSport: "hiking"},
		{input: "Wandern", wantSport: "hiking"},
		{input: "Wanderung", wantSport: "hiking"},
		{input: "Walk", wantSport: "walking"},
		{input: "Spaziergang", wantSport: "walking"},
		{input: "Swim", wantSport: "swimming"},
		{input: "Schwimmen", wantSport: "swimming"},
		{input: "Open Water Swim", wantSport: "swimming", wantSubType: "open_water"},
		{input: "Freiwasserschwimmen", wantSport: "swimming", wantSubType: "open_water"},
		{input: "Stand Up Paddling", wantSport: "stand_up_paddleboarding"},
		{input: "StandUpPaddling", wantSport: "stand_up_paddleboarding"},
		{input: "Stand-up-Paddeln", wantSport: "stand_up_paddleboarding"},
		{input: "SUP", wantSport: "stand_up_paddleboarding"},
		{input: "Kayaking", wantSport: "kayaking"},
		{input: "Kajak fahren", wantSport: "kayaking"},
		{input: "Kajak", wantSport: "kayaking"},
		{input: "Kayak", wantSport: "kayaking"},
		{input: "Rowing", wantSport: "rowing"},
		{input: "Rudern", wantSport: "rowing"},
		{input: "Canoeing", wantSport: "canoeing"},
		{input: "Kanufahren", wantSport: "canoeing"},
		{input: "Canoe", wantSport: "canoeing"},
		{input: "Virtual Row", wantSport: "rowing", wantVirtual: true},
		{input: "VirtualRow", wantSport: "rowing", wantVirtual: true},
		{input: "Virtuelles Rudern", wantSport: "rowing", wantVirtual: true},
		{input: "Sail", wantSport: "sailing"},
		{input: "Sailing", wantSport: "sailing"},
		{input: "Segeln", wantSport: "sailing"},
		{input: "Surfing", wantSport: "surfing"},
		{input: "Surf", wantSport: "surfing"},
		{input: "Kitesurf", wantSport: "kitesurfing"},
		{input: "Kitesurfen", wantSport: "kitesurfing"},
		{input: "Windsurf", wantSport: "windsurfing"},
		{input: "Windsurfen", wantSport: "windsurfing"},
		{input: "Alpine Ski", wantSport: "alpine_skiing"},
		{input: "AlpineSki", wantSport: "alpine_skiing"},
		{input: "Skifahren", wantSport: "alpine_skiing"},
		{input: "Ski alpin", wantSport: "alpine_skiing"},
		{input: "Nordic Ski", wantSport: "cross_country_skiing"},
		{input: "NordicSki", wantSport: "cross_country_skiing"},
		{input: "Langlauf", wantSport: "cross_country_skiing"},
		{input: "Skilanglauf", wantSport: "cross_country_skiing"},
		{input: "Classic Nordic Ski", wantSport: "cross_country_skiing"},
		{input: "ClassicNordicSki", wantSport: "cross_country_skiing"},
		{input: "Skate Nordic Ski", wantSport: "cross_country_skiing", wantSubType: "skate_skiing"},
		{input: "SkateNordicSki", wantSport: "cross_country_skiing", wantSubType: "skate_skiing"},
		{input: "Backcountry Ski", wantSport: "backcountry_skiing"},
		{input: "BackcountrySki", wantSport: "backcountry_skiing"},
		{input: "Skitour", wantSport: "backcountry_skiing"},
		{input: "Snowboard", wantSport: "snowboarding"},
		{input: "Snowboarden", wantSport: "snowboarding"},
		{input: "Snowshoe", wantSport: "snowshoeing"},
		{input: "Schneeschuhwandern", wantSport: "snowshoeing"},
		{input: "Schneeschuhlaufen", wantSport: "snowshoeing"},
		{input: "Ice Skate", wantSport: "ice_skating"},
		{input: "IceSkate", wantSport: "ice_skating"},
		{input: "Eislaufen", wantSport: "ice_skating"},
		{input: "Roller Ski", wantSport: "cross_country_skiing"},
		{input: "RollerSki", wantSport: "cross_country_skiing"},
		{input: "Weight Training", wantSport: "strength_training", wantIndoor: true},
		{input: "WeightTraining", wantSport: "strength_training", wantIndoor: true},
		{input: "Krafttraining", wantSport: "strength_training", wantIndoor: true},
		{input: "Gewichtheben", wantSport: "strength_training", wantIndoor: true},
		{input: "Yoga", wantSport: "yoga", wantIndoor: true},
		{input: "Pilates", wantSport: "pilates", wantIndoor: true},
		{input: "Crossfit", wantSport: "training", wantIndoor: true},
		{input: "HIIT", wantSport: "hiit", wantIndoor: true},
		{input: "HighIntensityIntervalTraining", wantSport: "hiit", wantIndoor: true},
		{input: "Hybrid Racing", wantSport: "hybrid_racing"},
		{input: "HybridRacing", wantSport: "hybrid_racing"},
		{input: "Workout", wantSport: "training", wantIndoor: true},
		{input: "PhysicalTherapy", wantSport: "mobility", wantIndoor: true},
		{input: "Physical Therapy", wantSport: "mobility", wantIndoor: true},
		{input: "Physiotherapie", wantSport: "mobility", wantIndoor: true},
		{input: "Elliptical", wantSport: "fitness_equipment", wantSubType: "elliptical", wantIndoor: true},
		{input: "Ellipsentrainer", wantSport: "fitness_equipment", wantSubType: "elliptical", wantIndoor: true},
		{input: "Crosstrainer", wantSport: "fitness_equipment", wantSubType: "elliptical", wantIndoor: true},
		{input: "Stair-Stepper", wantSport: "fitness_equipment", wantSubType: "stair_climbing", wantIndoor: true},
		{input: "StairStepper", wantSport: "fitness_equipment", wantSubType: "stair_climbing", wantIndoor: true},
		{input: "Stair Stepper", wantSport: "fitness_equipment", wantSubType: "stair_climbing", wantIndoor: true},
		{input: "Dance", wantSport: "dance", wantIndoor: true},
		{input: "Tanzen", wantSport: "dance", wantIndoor: true},
		{input: "Rock Climbing", wantSport: "rock_climbing"},
		{input: "RockClimbing", wantSport: "rock_climbing"},
		{input: "Rock Climb", wantSport: "rock_climbing"},
		{input: "Klettern", wantSport: "rock_climbing"},
		{input: "Felsenklettern", wantSport: "rock_climbing"},
		{input: "Bouldern", wantSport: "rock_climbing", wantSubType: "bouldering"},
		{input: "Tennis", wantSport: "tennis"},
		{input: "Badminton", wantSport: "racket", wantSubType: "badminton"},
		{input: "Table Tennis", wantSport: "racket", wantSubType: "table_tennis"},
		{input: "TableTennis", wantSport: "racket", wantSubType: "table_tennis"},
		{input: "Tischtennis", wantSport: "racket", wantSubType: "table_tennis"},
		{input: "Squash", wantSport: "racket", wantSubType: "squash"},
		{input: "Pickleball", wantSport: "racket", wantSubType: "pickleball"},
		{input: "Racquetball", wantSport: "racket", wantSubType: "racquetball"},
		{input: "Padel", wantSport: "racket", wantSubType: "padel"},
		{input: "Football (Soccer)", wantSport: "soccer"},
		{input: "Soccer", wantSport: "soccer"},
		{input: "Fußball", wantSport: "soccer"},
		{input: "Golf", wantSport: "golf"},
		{input: "Basketball", wantSport: "basketball"},
		{input: "Volleyball", wantSport: "volleyball"},
		{input: "Cricket", wantSport: "cricket"},
		{input: "Inline Skate", wantSport: "inline_skating"},
		{input: "InlineSkate", wantSport: "inline_skating"},
		{input: "Inlineskaten", wantSport: "inline_skating"},
		{input: "Skateboard", wantSport: "skateboarding"},
		{input: "Skateboarding", wantSport: "skateboarding"},
		{input: "Skateboarden", wantSport: "skateboarding"},
		{input: "Wheelchair", wantSport: "wheelchair_push"},
		{input: "Rollstuhl", wantSport: "wheelchair_push"},
		{input: "Triathlon", wantSport: "multisport"},
		{input: "Multisport", wantSport: "multisport"},
		{input: "Sonstiges", wantSport: "generic"},
		{input: "Andere", wantSport: "generic"},
		{input: "Definitely Unknown Strava Label", wantSport: "unknown"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := normalizeStravaSportFields(tt.input)
			if err != nil {
				t.Fatalf("normalizeStravaSportFields(%q): %v", tt.input, err)
			}
			if got.SportType != tt.wantSport {
				t.Errorf("SportType: got %q, want %q", got.SportType, tt.wantSport)
			}
			if got.SubType != tt.wantSubType {
				t.Errorf("SubType: got %q, want %q", got.SubType, tt.wantSubType)
			}
			if got.IsElectric != tt.wantElectric {
				t.Errorf("IsElectric: got %v, want %v", got.IsElectric, tt.wantElectric)
			}
			if got.IsIndoor != tt.wantIndoor {
				t.Errorf("IsIndoor: got %v, want %v", got.IsIndoor, tt.wantIndoor)
			}
			if got.IsVirtual != tt.wantVirtual {
				t.Errorf("IsVirtual: got %v, want %v", got.IsVirtual, tt.wantVirtual)
			}
		})
	}
}

func TestNormalizeStravaSportFieldsWarnsForUnmappedSport(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	got, err := normalizeStravaSportFields("Definitely Unknown Strava Label")
	if err != nil {
		t.Fatalf("normalizeStravaSportFields: %v", err)
	}
	if got.SportType != "unknown" {
		t.Fatalf("SportType = %q, want unknown", got.SportType)
	}
	raw := logs.String()
	if !strings.Contains(raw, "unmapped sport type") || !strings.Contains(raw, "strava") {
		t.Fatalf("warn log = %q, want unmapped strava sport warning", raw)
	}
}

func TestNormalizeStravaSportFieldsRecordsUnmappedSportOnce(t *testing.T) {
	var sources []importmetrics.Source

	got, err := normalizeStravaSportFieldsWithRecorder("Definitely Unknown Strava Label", func(source importmetrics.Source) {
		sources = append(sources, source)
	})
	if err != nil {
		t.Fatalf("normalizeStravaSportFields: %v", err)
	}
	if got.SportType != "unknown" {
		t.Fatalf("SportType = %q, want unknown", got.SportType)
	}
	if len(sources) != 1 || sources[0] != importmetrics.SourceStrava {
		t.Fatalf("recorded sources = %#v, want one Strava event", sources)
	}
}

func TestMergeActivityDataPropagatesParsedModifiers(t *testing.T) {
	base := &model.ActivityData{
		SportType: "cycling",
		SubType:   "",
	}
	parsed := &model.ActivityData{
		SportType:  "cycling",
		SubType:    "indoor_cycling",
		IsElectric: true,
		IsIndoor:   true,
		IsVirtual:  true,
	}

	reported := reportedSport(base)
	mergeActivityData(base, parsed)
	reported.Apply(base)

	if base.SubType != "indoor_cycling" {
		t.Fatalf("SubType = %q, want indoor_cycling", base.SubType)
	}
	if !base.IsElectric {
		t.Error("IsElectric was not propagated")
	}
	if !base.IsIndoor {
		t.Error("IsIndoor was not propagated")
	}
	if !base.IsVirtual {
		t.Error("IsVirtual was not propagated")
	}
}

func TestMergeActivityDataKeepsStravaElectricEvidence(t *testing.T) {
	base := &model.ActivityData{
		SportType:  "cycling",
		IsElectric: true,
	}
	parsed := &model.ActivityData{
		SportType: "cycling",
		SubType:   "road",
	}

	reported := reportedSport(base)
	mergeActivityData(base, parsed)
	reported.Apply(base)

	if base.SubType != "road" {
		t.Fatalf("SubType = %q, want road from parsed file", base.SubType)
	}
	if !base.IsElectric {
		t.Fatal("IsElectric = false, want Strava CSV electric evidence preserved")
	}
}

func TestMergeActivityDataUsesTaxonomyBroadFallbackRefinements(t *testing.T) {
	base := &model.ActivityData{
		SportType: "paddling",
	}
	parsed := &model.ActivityData{
		SportType: "kayaking",
	}

	reported := reportedSport(base)
	mergeActivityData(base, parsed)
	reported.Apply(base)

	if base.SportType != "kayaking" {
		t.Fatalf("SportType = %q, want kayaking", base.SportType)
	}
}

func TestMergeActivityDataKeepsUserCorrectedDifferentFamily(t *testing.T) {
	base := &model.ActivityData{
		SportType: "swimming",
	}
	parsed := &model.ActivityData{
		SportType: "diving",
	}

	reported := reportedSport(base)
	mergeActivityData(base, parsed)
	reported.Apply(base)

	if base.SportType != "swimming" {
		t.Fatalf("SportType = %q, want swimming", base.SportType)
	}
}

func TestReportedSportSetsTheMovingTime(t *testing.T) {
	start := time.Date(2025, 8, 10, 7, 0, 0, 0, time.UTC)
	recording := func() *model.ActivityData {
		d := &model.ActivityData{SportType: "unknown", FileFormat: "gpx", StartedAt: start, ElapsedTimeS: 60, MovingTimeS: 60}
		for s := range 61 {
			// About 0.33 m/s, too slow for a ride.
			d.Streams = append(d.Streams, model.StreamPoint{Time: start.Add(time.Duration(s) * time.Second), Lat: new(49 + float64(s)*3e-6), Lng: new(8.0)})
		}
		return d
	}
	base := &model.ActivityData{SportType: "cycling", FileFormat: "gpx", StartedAt: start}
	reported := reportedSport(base)
	mergeActivityData(base, recording())
	reported.Apply(base)
	if base.SportType != "cycling" || base.MovingTimeS >= 60 {
		t.Fatalf("sport %s with %d s moving, want a ride with less than 60 s", base.SportType, base.MovingTimeS)
	}
}

func TestApplyTags(t *testing.T) {
	for _, tc := range []struct {
		activityType, tags string
		want               normalizedStravaSport
	}{
		{"Ride", "", normalizedStravaSport{SportType: "cycling"}},
		{"Radfahrt", "riding", normalizedStravaSport{SportType: "cycling"}},
		{"Radfahrt", "offroad|riding", normalizedStravaSport{SportType: "cycling", SubType: "mountain"}},
		{"Radfahrt", "commute | E_Riding", normalizedStravaSport{SportType: "cycling", IsElectric: true}},
		{"Ride", "offroad|e_riding", normalizedStravaSport{SportType: "cycling", SubType: "mountain", IsElectric: true}},
		{"Gravel Ride", "offroad|riding", normalizedStravaSport{SportType: "cycling", SubType: "gravel_cycling"}},
		{"Sonstiges", "e_riding", normalizedStravaSport{SportType: "cycling", IsElectric: true}},
		{"Wandern", "offroad", normalizedStravaSport{SportType: "hiking"}},
	} {
		t.Run(tc.activityType+" "+tc.tags, func(t *testing.T) {
			got, err := normalizeStravaSportFields(tc.activityType)
			if err != nil {
				t.Fatal(err)
			}
			tags := stravaTags([]string{tc.tags}, map[string]int{"Tag": 0})
			got.applyElectricTag(tags)
			applyOffroadTag(got.SportType, &got.SubType, tags)
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}
