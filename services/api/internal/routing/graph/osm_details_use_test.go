package graph_test

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// The tags and details of a way, followed to the decision who may use it.
func TestDetailsDecideWhoMayUseAWay(t *testing.T) {
	if _, err := routing.LoadBuiltinProfiles("../../../../../config/badrouter"); err != nil {
		t.Fatal(err)
	}
	const closed, open, destination, pushing = "closed", "open", "open to the destination", "pushing the bike"
	type tags = graph.RawTags
	type details = map[string]string

	for _, tc := range []struct {
		name             string
		tags             tags
		details          details
		bike, back, foot string // riding along and against the line, and walking
	}{
		// Roads for motor vehicles only.
		{"motorroad, all released", tags{Highway: "primary", Bicycle: "yes", Foot: "yes", Sidewalk: "both"},
			details{"motorroad": "yes", "mtb": "designated", "vehicle": "yes"}, closed, closed, closed},
		{"motorroad with a one-way for walkers", tags{Highway: "primary", Bicycle: "yes", Foot: "yes"},
			details{"motorroad": "yes", "oneway:foot": "yes", "oneway:bicycle": "-1"}, closed, closed, closed},
		{"motorway, all released", tags{Highway: "motorway", Bicycle: "yes", Foot: "yes"},
			details{"vehicle": "yes", "mtb": "designated"}, closed, closed, closed},

		// The tag for vehicles closes a way without a value for bikes ...
		{"vehicle=no", tags{Highway: "track"}, details{"vehicle": "no"}, pushing, pushing, open},
		{"vehicle=private", tags{Highway: "track", Foot: "yes"}, details{"vehicle": "private"}, closed, closed, open},
		{"vehicle=no, bicycle=yes", tags{Highway: "track", Bicycle: "yes"}, details{"vehicle": "no"}, open, open, open},
		{"vehicle=no, bicycle=forestry", tags{Highway: "path", Bicycle: "forestry"}, details{"vehicle": "no"}, pushing, pushing, open},
		{"vehicle=private, bicycle=use_sidepath", tags{Highway: "path", Bicycle: "use_sidepath"}, details{"vehicle": "private"}, closed, closed, open},
		{"vehicle=private, bicycle=dismount", tags{Highway: "path", Bicycle: "dismount"}, details{"vehicle": "private"}, closed, closed, open},
		{"vehicle=no, access=private", tags{Highway: "track", Access: "private", Foot: "yes"}, details{"vehicle": "no"}, closed, closed, open},
		{"vehicle=private, access=no", tags{Highway: "footway", Access: "no", Foot: "yes"}, details{"vehicle": "private"}, closed, closed, open},
		{"vehicle=no, access=no", tags{Highway: "footway", Access: "no", Foot: "yes"}, details{"vehicle": "no"}, pushing, pushing, open},
		// ... and never opens one.
		{"vehicle=yes, access=private", tags{Highway: "track", Access: "private", Foot: "yes"}, details{"vehicle": "yes"}, closed, closed, open},
		{"vehicle=yes, access=no", tags{Highway: "track", Access: "no"}, details{"vehicle": "yes"}, closed, closed, closed},
		{"vehicle=yes on a trunk road", tags{Highway: "trunk", Foot: "yes"}, details{"vehicle": "yes"}, closed, closed, open},
		{"vehicle=destination, access=destination", tags{Highway: "track", Access: "destination"}, details{"vehicle": "destination"}, destination, destination, destination},

		// One-way tags.
		{"oneway:mtb=-1 in a one-way street", tags{Highway: "residential", Oneway: true, OnewayBicycle: true},
			details{"oneway:mtb": "-1"}, open, closed, open},
		{"oneway:foot=yes, oneway:bicycle=-1", tags{Highway: "path", Foot: "yes", Bicycle: "designated"},
			details{"oneway:foot": "yes", "oneway:bicycle": "-1"}, open, closed, closed},
		{"oneway:foot=yes, released for bikes", tags{Highway: "path", Bicycle: "yes"}, details{"oneway:foot": "yes"}, open, open, closed},
		{"oneway:foot=yes", tags{Highway: "path"}, details{"oneway:foot": "yes"}, open, closed, open},
		{"oneway:foot=yes, oneway:bicycle=-1, private for bikes", tags{Highway: "path", Foot: "yes", Bicycle: "private"},
			details{"oneway:foot": "yes", "oneway:bicycle": "-1"}, closed, closed, open},
		{"oneway:foot=yes, oneway:bicycle=-1, access=private", tags{Highway: "path", Access: "private", Foot: "yes"},
			details{"oneway:foot": "yes", "oneway:bicycle": "-1"}, closed, closed, open},
	} {
		use := func(profile string, tags1 uint64) string {
			cfg, err := routing.BuildCostConfig(routing.ProfileConfig{Profile: profile})
			if err != nil {
				t.Fatal(err)
			}
			released := graph.EncodeOSMTags(&tags{Highway: tc.tags.Highway, Bicycle: "yes", Foot: "yes"})
			tags2 := graph.EncodeEdgeTags2(&tc.tags, &graph.RawEnrichment{})
			got := cfg.EdgeCost(tags1, tags2)
			// Pushing the bike costs many times more than having no destination there.
			switch more := got.Flat - cfg.EdgeCost(released, tags2).Flat; {
			case got.Blocked():
				return closed
			case more > 10:
				return pushing
			case more > 0.5:
				return destination
			default:
				return open
			}
		}
		way := tc.tags
		way.ApplyDetails(tc.details)
		along := graph.EncodeOSMTags(&way)
		for _, want := range []struct{ who, got, use string }{
			{"bike along", use("trekking", along), tc.bike},
			{"bike against", use("trekking", graph.OppositeDirection(along)), tc.back},
			{"walker", use("hiking", along), tc.foot},
		} {
			if want.got != want.use {
				t.Errorf("%s: %s: %s, want %s", tc.name, want.who, want.got, want.use)
			}
		}
	}
}

// Exercise every value of the five-bit way kind and all eight packed
// access values, including combinations hidden by tag precedence.
func TestPathBanAccessMatrix(t *testing.T) {
	if _, err := routing.LoadBuiltinProfiles("../../../../../config/badrouter"); err != nil {
		t.Fatal(err)
	}
	values := []string{"", "yes", "no", "private", "permissive", "destination", "customers", "designated"}
	allowed := [32]bool{graph.HighwayPath: true, graph.HighwayTrack: true, graph.HighwayCycleway: true, graph.HighwayFootway: true, graph.HighwayBridleway: true}
	for _, profile := range []string{"hiking", "trekking", "mtb", "gravel", "road"} {
		p := routing.ProfileConfig{Profile: profile}
		normal, err := routing.BuildCostConfig(p)
		if err != nil {
			t.Fatal(err)
		}
		opted, err := routing.RouteCosts(p, true)
		if err != nil {
			t.Fatal(err)
		}
		simple := func(value string) bool { return value != "private" && value != "customers" && value != "destination" }
		for hw, eligible := range allowed {
			for _, foot := range values {
				for _, access := range values {
					for _, bike := range values {
						for _, vehicle := range values {
							tags := graph.RawTags{Access: access, Bicycle: bike, Foot: foot}
							tags.ApplyDetails(map[string]string{"ban_candidate": "1", "vehicle": vehicle})
							word := graph.EncodeOSMTags(&tags) | uint64(hw)
							want := normal.EdgeCost(word, 0)
							ban := bike == "no" || bike == "" && (access == "no" || vehicle == "no")
							walking := foot != "no" && (foot != "" || access != "no")
							if eligible && profile != "hiking" && ban && walking && simple(foot) && simple(access) && simple(vehicle) {
								plain := graph.RawTags{Access: access, Foot: foot}
								if access == "no" {
									plain.Access = ""
								}
								want = normal.EdgeCost(graph.EncodeOSMTags(&plain)|uint64(hw), 0)
							}
							if got := opted.EdgeCost(word, 0); got != want {
								t.Fatalf("%s kind %d access=%q bicycle=%q vehicle=%q foot=%q: got %+v, want %+v", profile, hw, access, bike, vehicle, foot, got, want)
							}
						}
					}
				}
			}
		}
	}
}
