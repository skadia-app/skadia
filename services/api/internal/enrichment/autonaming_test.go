package enrichment

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

//go:fix inline
func f64(v float64) *float64 { return new(v) }

func TestResolveAutoTitlePointToPoint(t *testing.T) {
	in := AutoTitleInput{
		SportType: "cycling",
		SubType:   "road",
		StartCity: "Beispielstadt West",
		EndCity:   "Muenchen",
		StartLat:  new(48.3705), StartLng: new(10.8978),
		EndLat: new(48.1372), EndLng: new(11.5756),
		MinElevationM: new(float64(480)), MaxElevationM: new(float64(520)),
		WeatherPrefs: model.WeatherPrefs{MountainThresholdM: 500},
	}

	got := ResolveAutoTitle(in)
	if got.Title != "Beispielstadt West nach Muenchen" {
		t.Fatalf("Title = %q, want Augsburg nach Muenchen", got.Title)
	}
	if got.Strategy != AutoTitleStrategyPointToPoint {
		t.Fatalf("Strategy = %q, want %q", got.Strategy, AutoTitleStrategyPointToPoint)
	}
}

func TestResolveAutoTitleNoLoopNameWhenStartEndClose(t *testing.T) {
	in := AutoTitleInput{
		SportType: "running",
		SubType:   "trail",
		StartCity: "Tegernsee",
		EndCity:   "Tegernsee",
		StartLat:  new(47.7080), StartLng: new(11.7580),
		EndLat: new(47.7090), EndLng: new(11.7590),
		MinElevationM: new(float64(740)), MaxElevationM: new(float64(900)),
		WeatherPrefs: model.WeatherPrefs{MountainThresholdM: 500},
	}

	got := ResolveAutoTitle(in)
	if got.Title != "Trailrun ab Tegernsee" {
		t.Fatalf("Title = %q, want Trailrun ab Tegernsee", got.Title)
	}
	if got.Strategy != AutoTitleStrategySportPlace {
		t.Fatalf("Strategy = %q, want %q", got.Strategy, AutoTitleStrategySportPlace)
	}
}

func TestResolveAutoTitleSummitRequiresWeatherMountainGate(t *testing.T) {
	in := AutoTitleInput{
		SportType: "hiking",
		StartCity: "Marquartstein",
		StartLat:  new(47.7580), StartLng: new(12.4620),
		EndLat: new(47.7590), EndLng: new(12.4630),
		MinElevationM: new(float64(600)), MaxElevationM: new(float64(900)),
		WeatherPrefs: model.WeatherPrefs{MountainThresholdM: 500},
		GeoTags: []model.GeoTag{{
			Category: "summit",
			Name:     "Hochplatte",
			Lat:      new(47.7430),
			Lng:      new(12.3980),
			EleM:     new(float64(1586)),
			DistM:    new(float64(20)),
		}},
	}

	got := ResolveAutoTitle(in)
	if got.Title != "Wanderung ab Marquartstein" {
		t.Fatalf("Title = %q, want Wanderung ab Marquartstein", got.Title)
	}
	if got.Strategy != AutoTitleStrategySportPlace {
		t.Fatalf("Strategy = %q, want %q", got.Strategy, AutoTitleStrategySportPlace)
	}
}

func TestResolveAutoTitleSummitWithEndOnSummitSuppressesNachTarget(t *testing.T) {
	in := AutoTitleInput{
		SportType: "hiking",
		StartCity: "Marquartstein",
		EndCity:   "Hochplatte",
		StartLat:  new(47.7580), StartLng: new(12.4620), StartElevationM: new(float64(600)),
		EndLat: new(47.7431), EndLng: new(12.3981), EndElevationM: new(float64(1570)),
		MinElevationM: new(float64(600)), MaxElevationM: new(float64(1586)),
		WeatherPrefs: model.WeatherPrefs{MountainThresholdM: 500},
		GeoTags: []model.GeoTag{{
			Category: "summit",
			Name:     "Hochplatte",
			Lat:      new(47.7430),
			Lng:      new(12.3980),
			EleM:     new(float64(1586)),
			DistM:    new(float64(20)),
		}},
	}

	got := ResolveAutoTitle(in)
	if got.Title != "Hochplatte ab Marquartstein" {
		t.Fatalf("Title = %q, want Hochplatte ab Marquartstein", got.Title)
	}
}

func TestResolveAutoTitleSummitTraversalAddsTargetWhenTargetIsNotSummit(t *testing.T) {
	in := AutoTitleInput{
		SportType: "hiking",
		StartCity: "Marquartstein",
		EndCity:   "Schleching",
		StartLat:  new(47.7580), StartLng: new(12.4620), StartElevationM: new(float64(600)),
		EndLat: new(47.7200), EndLng: new(12.3940), EndElevationM: new(float64(580)),
		MinElevationM: new(float64(580)), MaxElevationM: new(float64(1586)),
		WeatherPrefs: model.WeatherPrefs{MountainThresholdM: 500},
		GeoTags: []model.GeoTag{{
			Category: "summit",
			Name:     "Hochplatte",
			Lat:      new(47.7430),
			Lng:      new(12.3980),
			EleM:     new(float64(1586)),
			DistM:    new(float64(20)),
		}},
	}

	got := ResolveAutoTitle(in)
	if got.Title != "Hochplatte ab Marquartstein nach Schleching" {
		t.Fatalf("Title = %q, want Hochplatte ab Marquartstein nach Schleching", got.Title)
	}
}

func TestResolveAutoTitleSummitStartOnSummit(t *testing.T) {
	in := AutoTitleInput{
		SportType: "hiking",
		StartCity: "Hochplatte",
		EndCity:   "Marquartstein",
		StartLat:  new(47.7431), StartLng: new(12.3981), StartElevationM: new(float64(1570)),
		EndLat: new(47.7580), EndLng: new(12.4620), EndElevationM: new(float64(600)),
		MinElevationM: new(float64(600)), MaxElevationM: new(float64(1586)),
		WeatherPrefs: model.WeatherPrefs{MountainThresholdM: 500},
		GeoTags: []model.GeoTag{{
			Category: "summit",
			Name:     "Hochplatte",
			Lat:      new(47.7430),
			Lng:      new(12.3980),
			EleM:     new(float64(1586)),
			DistM:    new(float64(20)),
		}},
	}

	got := ResolveAutoTitle(in)
	if got.Title != "Hochplatte nach Marquartstein" {
		t.Fatalf("Title = %q, want Hochplatte nach Marquartstein", got.Title)
	}
}

func TestAutoTitleInputFromDBInputCopiesFields(t *testing.T) {
	dbIn := database.AutoTitleActivityInput{
		SportType:     "cycling",
		SubType:       "mountain",
		StartCity:     "Start",
		EndCity:       "End",
		StartLat:      new(47.0),
		StartLng:      new(12.0),
		EndLat:        new(47.1),
		EndLng:        new(12.1),
		MinElevationM: new(float64(500)),
		MaxElevationM: new(float64(1200)),
	}
	got := AutoTitleInputFromDBInput(&dbIn, model.WeatherPrefs{MountainThresholdM: 500}, nil)
	if got.SportType != "cycling" || got.SubType != "mountain" || got.StartCity != "Start" || got.EndCity != "End" {
		t.Fatalf("unexpected copied fields: %+v", got)
	}
	if got.MinElevationM == nil || *got.MinElevationM != 500 || got.MaxElevationM == nil || *got.MaxElevationM != 1200 {
		t.Fatalf("unexpected elevations: %+v", got)
	}
}
