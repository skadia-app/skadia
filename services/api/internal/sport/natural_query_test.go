package sport

import (
	"errors"
	"reflect"
	"testing"
)

func TestResolveNaturalSportQueryUsesGeneratedAliases(t *testing.T) {
	tests := []struct {
		query     string
		sportType string
		subType   string
	}{
		{"When was my last swim?", "swimming", ""},
		{"letzte Freiwasserschwimmen Aktivität", "swimming", "open_water"},
		{"wie viele Gravel Ride Kilometer", "cycling", "gravel_cycling"},
		{"MTB dieses Jahr", "cycling", "mountain"},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			got, ok := ResolveNaturalSportQuery(tt.query)
			if !ok {
				t.Fatalf("ResolveNaturalSportQuery(%q) returned no match", tt.query)
			}
			if got.Tuple.SportType != tt.sportType || got.Tuple.SubType != tt.subType {
				t.Fatalf("tuple = %#v, want %s/%s", got.Tuple, tt.sportType, tt.subType)
			}
		})
	}
}

func TestQueryContainsKnownSport(t *testing.T) {
	if !QueryContainsKnownSport("Can you tell me about my last swim?") {
		t.Fatal("QueryContainsKnownSport returned false for swim")
	}
	if QueryContainsKnownSport("Was ist heute los?") {
		t.Fatal("QueryContainsKnownSport returned true for query without sport")
	}
}

func TestResolveSportNameTakesCompleteNamesOnly(t *testing.T) {
	for _, tc := range []struct {
		name     string
		tuple    Tuple
		electric *bool
	}{
		{"cycling", Tuple{SportType: "cycling"}, nil},
		{"Rennrad", Tuple{SportType: "cycling", SubType: "road"}, nil},
		{"cycling/mountain", Tuple{SportType: "cycling", SubType: "mountain"}, nil},
		{"  MTB  ", Tuple{SportType: "cycling", SubType: "mountain"}, nil},
		{"E-MTB", Tuple{SportType: "cycling", SubType: "mountain"}, new(true)},
		{"Wandern", Tuple{SportType: "hiking"}, nil},
		{"vélo de route", Tuple{SportType: "cycling", SubType: "road"}, nil},
	} {
		got, err := ResolveSportName(tc.name)
		if err != nil || got.Tuple != tc.tuple {
			t.Errorf("ResolveSportName(%q) = %+v, %v; want %+v", tc.name, got.Tuple, err, tc.tuple)
		}
		if !reflect.DeepEqual(got.Patch.IsElectric, tc.electric) {
			t.Errorf("ResolveSportName(%q) electric = %v, want %v", tc.name, got.Patch.IsElectric, tc.electric)
		}
	}
	for name, want := range map[string]error{
		"":                        ErrSportNameUnknown,
		"1":                       ErrSportNameUnknown,
		"underwater basket":       ErrSportNameUnknown,
		"a relaxed MTB lap":       ErrSportNameUnknown,
		"hiking or cycling":       ErrSportNameUnknown,
		"indoor":                  ErrSportNameAmbiguous,
		"Paragliding":             ErrSportNameAmbiguous,
		"wheelchair push run":     ErrSportNameAmbiguous,
		"Skifahrt":                ErrSportNameAmbiguous,
		"cycling mountain hiking": ErrSportNameUnknown,
	} {
		if got, err := ResolveSportName(name); !errors.Is(err, want) {
			t.Errorf("ResolveSportName(%q) = %+v, %v; want %v", name, got.Tuple, err, want)
		}
	}
	// The search inside a longer text stays as it is.
	if got, ok := ResolveNaturalSportQuery("a relaxed MTB lap"); !ok || got.Tuple.SubType != "mountain" {
		t.Errorf("ResolveNaturalSportQuery = %+v, %v", got.Tuple, ok)
	}
}

// A subtype can settle a modifier, such as an indoor sport.
func TestResolveSportNameIncludesModifiersOfTheSubtype(t *testing.T) {
	got, err := ResolveSportName("Indoor-Radfahren")
	if err != nil || got.Patch.IsIndoor == nil || !*got.Patch.IsIndoor {
		t.Fatalf("ResolveSportName = %+v, %v; want indoor", got, err)
	}
}
