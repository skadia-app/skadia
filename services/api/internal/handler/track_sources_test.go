package handler

import (
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// A process without routing tiles and without a coverage reader hands the
// track analysis no reader; an absent handle must not turn into a reader
// that fails on its first use.
func TestTrackSources_ProcessWithoutReaders(t *testing.T) {
	for name, h := range map[string]*Handler{
		"nothing configured":  {},
		"graph without tiles": {GraphManager: &routing.GraphManager{}},
	} {
		if got := h.TrackSources(); got.Graph != nil || got.Landscape != nil {
			t.Errorf("%s: sources = %+v, want no reader", name, got)
		}
	}
}

// The coverage reader is passed on as the handle of the process, also before
// its directory exists: grids that appear later are then read without a new
// wiring.
func TestTrackSources_PassesTheCoverageHandle(t *testing.T) {
	handle := coverage.NewReloadable(filepath.Join(t.TempDir(), "coverage"), 16)
	defer handle.Close()
	h := &Handler{CoverageReader: handle}

	got := h.TrackSources()
	if got.Landscape != enrichment.LandscapeReader(handle) {
		t.Fatalf("landscape reader = %v, want the handle of the process", got.Landscape)
	}
	if got.Graph != nil {
		t.Errorf("graph reader = %v, want none without a graph manager", got.Graph)
	}
}
