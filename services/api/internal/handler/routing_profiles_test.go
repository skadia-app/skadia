package handler

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// Without loaded route-cost profiles a route request is answered as an
// unavailable feature instead of panicking on a missing cost configuration.
func TestRouteCostConfigWithoutProfiles(t *testing.T) {
	t.Cleanup(func() {
		if _, err := routing.LoadBuiltinProfiles(filepath.Join(findProjectRoot(), "config", "badrouter")); err != nil {
			t.Fatalf("restore profiles: %v", err)
		}
	})
	if cfg, err := routeCostConfig(nil, false); err != nil || cfg == nil {
		t.Fatalf("loaded: %v %v", cfg, err)
	}
	if _, err := routeCostConfig(&routing.ProfileConfig{Profile: "nope"}, false); err == nil || errors.Is(err, routing.ErrProfilesNotLoaded) {
		t.Fatalf("unknown profile: %v", err)
	}
	// An empty profile directory loads no profile.
	_, _ = routing.LoadBuiltinProfiles(t.TempDir())
	up := float32(2)
	for _, c := range []*routing.ProfileConfig{nil, {UphillCost: &up}, {Profile: "trekking"}} {
		if cfg, err := routeCostConfig(c, false); cfg != nil || !errors.Is(err, routing.ErrProfilesNotLoaded) {
			t.Fatalf("config %+v: %v %v", c, cfg, err)
		}
	}
}

// All settings of a request count, also when it names no profile.
func TestRouteCostConfigWithoutAName(t *testing.T) {
	ferry := graph.EncodeOSMTags(&graph.RawTags{Highway: "ferry"})
	for _, name := range []string{"", routing.DefaultProfileName} {
		for _, allowed := range []bool{true, false} {
			request := &routing.ProfileConfig{Profile: name, AllowFerries: &allowed, UphillCost: new(float32(7))}
			cfg, err := routeCostConfig(request, true)
			if err != nil {
				t.Fatal(err)
			}
			if open := !cfg.EdgeCost(ferry, 0).Blocked(); open != allowed || cfg.UphillCost != 7 {
				t.Errorf("profile %q: ferries open %v, want %v, uphill cost %v", name, open, allowed, cfg.UphillCost)
			}
			if request.Profile != name {
				t.Errorf("the request now names %q", request.Profile)
			}
		}
	}
}
