package osm

import (
	"context"
	"errors"
	"log/slog"
)

// RunEnrichmentAndSplitting runs spatial enrichment.
// It can run as a separate background job after the import.
func (p *Pipeline) RunEnrichmentAndSplitting(ctx context.Context,
	regionFilter string, reporter ProgressReporter) {
	if err := p.RunEnrichmentAndSplittingErr(ctx, regionFilter, EnrichmentOptions{}, reporter); err != nil {
		if pe, ok := errors.AsType[*PipelineError](err); ok {
			reportPipelineFailure(reporter, pe.Code, pe.Params, pe.Message)
		} else {
			reporter.Fail(err.Error())
		}
		return
	}
	reporter.Complete()
}

// EnrichmentOptions tunes RunEnrichmentAndSplittingErr.
type EnrichmentOptions struct {
	// NoGlobalFallback: a region filter that selects no ways is an error
	// (code "osm.enrichment.empty_extent"), never an enrichment of all ways.
	NoGlobalFallback bool
	// Extent, when set, replaces the expanded extent of the region's ways
	// (SpatialEnrichmentOptions.Extent).
	Extent *ExtractBBox
	// JobID and AreaID name the job that applies the area
	// (SpatialEnrichmentOptions.JobID).
	JobID, AreaID string
}

// RunEnrichmentAndSplittingErr runs the spatial enrichment for regionFilter
// and returns its outcome (*PipelineError on failure) instead of calling
// reporter.Complete or Fail.
func (p *Pipeline) RunEnrichmentAndSplittingErr(ctx context.Context, regionFilter string,
	opts EnrichmentOptions, reporter PhaseReporter) error {
	reporter.SetPhase("enrichment")
	reporter.SetProgress(0)
	slog.Info("osm enrichment: starting spatial enrichment")

	// Landscape values (forest, land use, protected areas, noise, traffic,
	// urbanization, rivers) are not written here: the coverage builder
	// rasterizes them into files that the routing tiles read.

	if err := RunSpatialEnrichmentOpts(ctx, p.Pool, regionFilter,
		SpatialEnrichmentOptions(opts), func(current, total int64) {
			if current == 0 && total > 0 {
				reporter.SetTotal(total)
			}
			reporter.SetProgress(current)
		}); err != nil {
		slog.Error("osm enrichment: spatial enrichment failed", "error", err)
		code := "osm.enrichment.spatial_failed"
		if errors.Is(err, ErrEmptyEnrichmentExtent) {
			code = "osm.enrichment.empty_extent"
		}
		return &PipelineError{
			Code:    code,
			Params:  map[string]any{"error": err.Error()},
			Message: "Spatial Enrichment fehlgeschlagen: " + err.Error(),
			Err:     err,
		}
	}

	// SplitAtIntersections removed: osm_ways_noded is no longer consumed.
	// The Go-side topology builder (routing/graph/topology.go: BuildTopology)
	// reads osm_ways directly and creates per-vertex-pair edges with
	// coordinate-hashing for intersection detection. pgr_createTopology
	// was already non-fatal (removed in pgRouting 4.0+).

	slog.Info("osm enrichment: completed")
	return nil
}

// RunTopologyOnly was removed: pgr_createTopology was removed in pgRouting 4.0.1,
// and BadRouter's CSR graph builder (routing/graph/topology.go) computes topology
// directly from osm_ways coordinates. No SQL-based topology needed.
