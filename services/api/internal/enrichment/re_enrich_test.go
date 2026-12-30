package enrichment

import (
	"context"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A surfaces re-evaluation turns both analyses on for its own run. The
// settings it was given belong to all workers of the batch and stay as they
// were loaded.
func TestReEnrichActivity_SurfacesKeepsSharedSettings(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	activityID := insertTrackAnalysisActivity(t, pool, trackTestLine)
	insertTrackTestWay(t, pool, -8300021, trackTestLine, "path", ", surface, sac_scale", ", 'gravel', 'mountain_hiking'")
	var userID string
	if err := pool.QueryRow(ctx, `SELECT user_id FROM activities WHERE id = $1`, activityID).Scan(&userID); err != nil {
		t.Fatalf("read user: %v", err)
	}

	settings := &model.EnrichmentSettings{SummitDetectionRadiusM: 75}
	loaded := *settings
	var segments database.SegmentCollector
	if err := reEnrichActivity(ctx, &database.DB{Pool: pool}, userID, activityID, []string{"surfaces"}, settings, TrackSources{}, &segments); err != nil {
		t.Fatalf("reEnrichActivity: %v", err)
	}

	if *settings != loaded {
		t.Errorf("shared settings changed by the run: surfaces = %v, difficulty scales = %v, want both off as loaded",
			settings.EnableSurfaceDetection, settings.EnableDifficultyScales)
	}
	got := readStoredEnrichments(t, pool, activityID)
	requirePercentage(t, got, "surface/gravel", 100)
	requirePercentage(t, got, "sac_scale/T2", 100)
}
