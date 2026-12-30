package enrichment

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// LandscapeReader answers the value of a coverage layer at a point, or an
// error that says why it has none. *coverage.Reloadable implements it.
type LandscapeReader interface {
	ValueAt(layer string, lat, lon float64) (uint8, error)
}

// TrackSources are the readers of the running process that a track analysis
// uses besides the database. Callers pass the handles of their process, not
// a state read at start-up: tiles and coverage files may appear or change
// while the process runs. The zero value has no reader.
type TrackSources struct {
	// Graph reads the routing tiles; nil when the process has none loaded.
	Graph routing.GraphReader
	// Landscape reads the coverage layers for the forest and the
	// protected-area share of the SQL fallback; nil when the process has no
	// coverage reader. The graph path takes both from the tiles.
	Landscape LandscapeReader
}

// EnrichTrackAnalysis writes the unified per-track OSM-derived analysis.
//
// It replaces the old surfaces-only worker for callers that can supply user
// settings. Nil settings intentionally mean "disabled/no-op"; callers that
// need the historical default must pass explicit settings.
func EnrichTrackAnalysis(
	ctx context.Context,
	db *database.DB,
	activityID string,
	settings *model.EnrichmentSettings,
	sources TrackSources,
	stream []EnrichmentStreamPoint,
) error {
	if settings == nil || (!settings.EnableSurfaceDetection && !settings.EnableDifficultyScales) {
		return nil
	}
	if db == nil {
		return fmt.Errorf("track_analysis: db is nil for active enrichment")
	}

	if graphReader := sources.Graph; graphReader != nil && len(stream) > 0 {
		bbox := streamBBox(stream)
		if graphReader.HasTilesFor(bbox.minLat, bbox.minLon, bbox.maxLat, bbox.maxLon) {
			if err := enrichTrackAnalysisGraph(ctx, db, graphReader.GraphAt, activityID, stream, settings); err != nil {
				if ctx.Err() != nil {
					return err
				}
				slog.Warn("track_analysis: graph path failed, falling back to SQL",
					"activity_id", activityID, "error", err)
			} else {
				return nil
			}
		}
	}

	return enrichTrackAnalysisSQL(ctx, db, sources.Landscape, activityID, settings)
}

// lockActivityForTrackAnalysisTx takes a parent-row FOR NO KEY UPDATE lock on
// activities before any child-table DELETE/INSERT on activity_enrichments so
// concurrent EnrichTrackAnalysis calls serialize without duplicate-key errors
// and lock ordering matches DELETE FROM activities -> ON DELETE CASCADE.
// Returns (false, nil) when the activity no longer exists.
func lockActivityForTrackAnalysisTx(ctx context.Context, tx pgx.Tx, activityID string) (bool, error) {
	var one int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM activities WHERE id = $1 FOR NO KEY UPDATE`, activityID).Scan(&one); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("track_analysis: lock activity row: %w", err)
	}
	return true, nil
}

func deleteExistingTrackAnalysisTx(ctx context.Context, tx pgx.Tx, activityID string) error {
	if _, err := tx.Exec(ctx, "DELETE FROM activity_enrichments WHERE activity_id = $1", activityID); err != nil {
		return fmt.Errorf("track_analysis: delete existing enrichments: %w", err)
	}
	return nil
}

// defaultSurfaceTrackAnalysisSettings returns the fallback settings used when a
// caller has no per-user enrichment settings on hand. Both gates default to true
// to reflect the merged surfaces+scales toggle UX — the historical split
// (surface=true, scales=false) encoded a legacy preference that the UI no
// longer exposes independently.
func defaultSurfaceTrackAnalysisSettings() *model.EnrichmentSettings {
	return &model.EnrichmentSettings{
		EnableSurfaceDetection:    true,
		EnableDifficultyScales:    true,
		EnableValueAutoCorrection: true,
	}
}
