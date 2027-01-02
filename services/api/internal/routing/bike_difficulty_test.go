package routing

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

func TestBikeDifficulty(t *testing.T) {
	t3 := graph.RawTags{Highway: "path", SacScale: "demanding_mountain_hiking"}
	for _, tc := range []struct {
		profile ProfileConfig
		highest string
		above   string
	}{
		{ProfileConfig{Profile: "mtb"}, "2", "3"},
		{ProfileConfig{Profile: "mtb", MaxMtbScale: new(0), MaxSacScale: new(0)}, "0", "1"},
		{ProfileConfig{Profile: "gravel"}, "1", "2"},
		{ProfileConfig{Profile: "trekking"}, "0", "1"},
		{ProfileConfig{Profile: "road"}, "0", "1"},
	} {
		cost := costsOf(t, tc.profile)
		way := t3
		if !cost(encodeTagsFull(&way), 0).Blocked() {
			t.Errorf("%s accepted T3", tc.profile.Profile)
		}
		way.MtbScale = tc.highest
		withBoth := cost(encodeTagsFull(&way), 0)
		way.SacScale = ""
		if withBoth.Blocked() || withBoth != cost(encodeTagsFull(&way), 0) {
			t.Errorf("%s: hiking grade interferes with S%s", tc.profile.Profile, tc.highest)
		}
		way.MtbScale = tc.above
		if !cost(encodeTagsFull(&way), 0).Blocked() {
			t.Errorf("%s accepted S%s", tc.profile.Profile, tc.above)
		}
	}
	for _, tc := range []struct {
		profile ProfileConfig
		limit   int
	}{
		{ProfileConfig{Profile: "mtb", MaxSacScale: new(0)}, 0},
		{ProfileConfig{Profile: "mtb"}, 2},
		{ProfileConfig{Profile: "trekking"}, 1},
		{ProfileConfig{Profile: "road"}, 1},
		{ProfileConfig{Profile: "gravel"}, 1},
	} {
		cost := costsOf(t, tc.profile)
		for grade, name := range []string{"", "hiking", "mountain_hiking"} {
			way := graph.RawTags{Highway: "path", SacScale: name}
			if cost(encodeTagsFull(&way), 0).Blocked() != (grade > tc.limit) {
				t.Errorf("%s T%d ceiling, unexpected result for T%d", tc.profile.Profile, tc.limit, grade)
			}
		}
	}
	for _, limit := range []int{3, -1} {
		cost := costsOf(t, ProfileConfig{Profile: "mtb", MaxSacScale: new(limit)})
		if cost(encodeTagsFull(&t3), 0).Blocked() {
			t.Errorf("limit %d blocked T3", limit)
		}
	}
	for _, bike := range []string{"mtb", "gravel", "trekking", "road"} {
		cost := costsOf(t, ProfileConfig{Profile: bike, MaxViaFerrata: new(6), AllowUnscaledViaFerrata: new(true)})
		for _, hw := range []string{"path", "via_ferrata"} {
			way := graph.RawTags{Highway: hw, ViaFerrataScale: "K1", MtbScale: "0"}
			if !cost(encodeTagsFull(&way), graph.EncodeEdgeTags2(&way, &graph.RawEnrichment{})).Blocked() {
				t.Errorf("%s accepted via ferrata on %s", bike, hw)
			}
		}
	}
}

func TestBikeTrackDifficulty(t *testing.T) {
	for _, bike := range []string{"road", "mtb", "gravel", "trekking"} {
		cost := costsOf(t, ProfileConfig{Profile: bike, MaxSacScale: new(1), MaxMtbScale: new(0)})
		w := graph.RawTags{Highway: "track", Surface: "asphalt"}
		plain := cost(encodeTagsFull(&w), 0)
		w.SacScale = "demanding_mountain_hiking"
		if got := cost(encodeTagsFull(&w), 0); got.Blocked() || got != plain {
			t.Errorf("%s: hiking grade affects track", bike)
		}
		w.MtbScale = "1"
		if !cost(encodeTagsFull(&w), 0).Blocked() {
			t.Errorf("%s: track bypassed bike limit", bike)
		}
	}
}

func TestBikeGravelShortConnection(t *testing.T) {
	cost := costsOf(t, ProfileConfig{Profile: "gravel"})
	for _, hw := range []string{"path", "track"} {
		w := graph.RawTags{Highway: hw, MtbScale: "0"}
		easy := cost(encodeTagsFull(&w), 0)
		w.MtbScale = "1"
		hard := cost(encodeTagsFull(&w), 0)
		if hard.Blocked() || hard.Flat-easy.Flat < 5 || hard.Flat-easy.Flat >= pushingBikePenalty {
			t.Errorf("gravel %s: S0 %+v, S1 %+v", hw, easy, hard)
		}
		w.MtbScale = "2"
		if !cost(encodeTagsFull(&w), 0).Blocked() {
			t.Errorf("gravel %s allowed S2", hw)
		}
	}
}
