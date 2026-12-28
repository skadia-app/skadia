package dataimport

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

func (e *Engine) triggerRecalculations(ctx context.Context, userID string, activityCount int, idMap *IDMap, result *ImportResult) {
	// Restore requires an empty account and loads the profile and zones
	// before the activities. Recalculate all formats, independently of
	// the smaller selection that needs its other derived values rebuilt.
	if activityCount > 0 {
		db := &database.DB{Pool: e.DB}
		if err := db.RequestLoadRecompute(ctx, userID); err != nil {
			result.warnFailure("training load recalculation not started", err)
			if err := db.QueueAllDerivedRecompute(ctx, userID); err != nil {
				result.warnFailure("fallback recalculation not queued", err)
			}
		}
	}
	if err := triggerEnrichment(ctx, e.DB, userID, activityCount, idMap); err != nil {
		result.warnFailure("recalculation of the imported data not started", err)
	}
}

// triggerEnrichment inserts background jobs that process imported activity data.
// Five jobs are queued: data_import_enrichment (activityCount total), then
// heatmap_rebuild, pmc_recalc, best_efforts_recalc, and segment_matching
// (each with total=1). The imported FIT recordings and all trimmed or split
// activities are also queued for the recompute of their stored results: an
// archive of an earlier version holds totals that do not follow the current
// rules.
func triggerEnrichment(ctx context.Context, pool *pgxpool.Pool, userID string, activityCount int, idMap *IDMap) error {
	type jobSpec struct {
		jobType string
		total   int64
	}
	jobs := []jobSpec{
		{"data_import_enrichment", int64(activityCount)},
		{"heatmap_rebuild", 1},
		{"pmc_recalc", 1},
		{"best_efforts_recalc", 1},
		{"segment_matching", 1},
	}

	for _, j := range jobs {
		id := uuid.New().String()
		_, err := pool.Exec(ctx, `
			INSERT INTO background_jobs (id, user_id, job_type, status, progress_total)
			VALUES ($1, $2, $3, 'queued', $4)
		`, id, userID, j.jobType, j.total)
		if err != nil {
			return fmt.Errorf("triggerEnrichment: insert %s: %w", j.jobType, err)
		}
	}

	rows, err := pool.Query(ctx, `SELECT id::text FROM activities
		WHERE user_id = $1 AND id = ANY($2::uuid[])
		  AND (COALESCE(original_file_format, 'fit') = 'fit'
		       OR `+database.WindowEditedSQL("activities.id")+`)`,
		userID, slices.Collect(maps.Keys(idMap.NewIDSet())))
	if err != nil {
		return fmt.Errorf("triggerEnrichment: list imported recordings: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("triggerEnrichment: list imported recordings: %w", err)
	}
	db := &database.DB{Pool: pool}
	return db.QueueDerivedRecompute(ctx, userID, ids)
}
