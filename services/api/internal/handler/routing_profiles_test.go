package handler

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// Without loaded route-cost profiles a route request is answered as an
// unavailable feature instead of panicking on a missing cost configuration.
func TestRouteCostConfigWithoutProfiles(t *testing.T) {
	t.Cleanup(func() {
		if _, err := routing.LoadBuiltinProfiles(filepath.Join(findProjectRoot(), "config", "badrouter")); err != nil {
			t.Fatalf("restore profiles: %v", err)
		}
	})
	if cfg, err := routeCostConfig(nil); err != nil || cfg == nil {
		t.Fatalf("loaded: %v %v", cfg, err)
	}
	if _, err := routeCostConfig(&routing.ProfileConfig{Profile: "nope"}); err == nil || errors.Is(err, routing.ErrProfilesNotLoaded) {
		t.Fatalf("unknown profile: %v", err)
	}
	// An empty profile directory loads no profile.
	_, _ = routing.LoadBuiltinProfiles(t.TempDir())
	up := float32(2)
	for _, c := range []*routing.ProfileConfig{nil, {UphillCost: &up}, {Profile: "trekking"}} {
		if cfg, err := routeCostConfig(c); cfg != nil || !errors.Is(err, routing.ErrProfilesNotLoaded) {
			t.Fatalf("config %+v: %v %v", c, cfg, err)
		}
	}
}
