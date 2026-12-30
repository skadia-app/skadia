package handler

import "github.com/skadia-app/skadia/services/api/internal/enrichment"

// TrackSources returns the readers of this process for a track analysis: the
// routing tiles it has loaded now, and its handle on the coverage grids,
// which follows later reloads. Every caller of the track analysis in this
// process takes them from here.
func (h *Handler) TrackSources() enrichment.TrackSources {
	var sources enrichment.TrackSources
	if h.GraphManager != nil {
		sources.Graph = h.GraphManager.Reader()
	}
	// A nil handle must stay a nil interface.
	if h.CoverageReader != nil {
		sources.Landscape = h.CoverageReader
	}
	return sources
}
