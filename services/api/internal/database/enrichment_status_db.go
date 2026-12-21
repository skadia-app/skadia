package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// BackfillActivity holds the minimal data needed for backfill operations.
type BackfillActivity struct {
	ID        string
	Lat       float64
	Lng       float64
	EndLat    float64
	EndLng    float64
	StartedAt time.Time
	EndedAt   time.Time
	SportType string
	AvgHR     float64
	MaxHR     int
}

// ListActivitiesForBackfill returns activity data needed for enrichment backfill.
func (db *DB) ListActivitiesForBackfill(ctx context.Context, userID string) ([]BackfillActivity, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT a.id,
			COALESCE(ST_Y(a.start_location), 0) AS lat,
			COALESCE(ST_X(a.start_location), 0) AS lng,
			COALESCE(ST_Y(a.end_location), 0) AS end_lat,
			COALESCE(ST_X(a.end_location), 0) AS end_lng,
			a.started_at, COALESCE(a.ended_at, a.started_at), a.sport_type,
			COALESCE(a.avg_heart_rate, 0), COALESCE(a.max_heart_rate, 0)
		FROM activities a
		WHERE a.user_id = $1
		ORDER BY a.started_at DESC`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list activities for backfill: %w", err)
	}
	defer rows.Close()

	var activities []BackfillActivity
	for rows.Next() {
		var a BackfillActivity
		if err := rows.Scan(
			&a.ID, &a.Lat, &a.Lng, &a.EndLat, &a.EndLng,
			&a.StartedAt, &a.EndedAt, &a.SportType, &a.AvgHR, &a.MaxHR,
		); err != nil {
			return nil, fmt.Errorf("scan backfill activity: %w", err)
		}
		activities = append(activities, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list activities for backfill: %w", err)
	}
	return activities, nil
}

// GetOwnedEnrichmentStatus reads the activity status and its modules in one account-bound snapshot.
func (db *DB) GetOwnedEnrichmentStatus(ctx context.Context, userID, activityID string) (string, []model.EnrichmentModuleStatus, error) {
	var status string
	var modules []model.EnrichmentModuleStatus
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	readModules := withActivityDetailReadError(func(tx pgx.Tx) error {
		var err error
		modules, err = getEnrichmentModuleStatus(ctx, tx, activityID)
		return err
	})
	err := db.withRequestTxOptions(ctx, userID, opts, "", func(tx pgx.Tx, accountID string) error {
		err := tx.QueryRow(ctx, `
			SELECT enrichment_status
			FROM public.activities
			WHERE id = $1 AND user_id = $2
		`, activityID, accountID).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrActivityNotFound
		}
		if err != nil {
			return fmt.Errorf("load activity enrichment status: %w", err)
		}
		return readModules(tx)
	})
	if err != nil {
		return "", nil, err
	}
	return status, modules, nil
}

func getEnrichmentModuleStatus(ctx context.Context, q dbQueryer, activityID string) ([]model.EnrichmentModuleStatus, error) {
	// 1) Fetch errors from enrichment_errors
	errorRows, err := q.Query(ctx,
		`SELECT module, error_message FROM public.enrichment_errors WHERE activity_id = $1`,
		activityID)
	if err != nil {
		return nil, fmt.Errorf("get enrichment errors: %w", err)
	}
	defer errorRows.Close()

	errs := map[string]string{}
	for errorRows.Next() {
		var module, msg string
		if err := errorRows.Scan(&module, &msg); err != nil {
			return nil, fmt.Errorf("scan enrichment error: %w", err)
		}
		errs[module] = msg
	}
	if err := errorRows.Err(); err != nil {
		return nil, fmt.Errorf("get enrichment errors: %w", err)
	}

	// 2) Check data presence in one query
	var summitCount, settlementCount, waterCount, forestCount, borderCount int
	var stopCount, surfaceCount, climbCount, liftCount, intervalCount int
	var hasGastronomy bool
	err = q.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM public.activity_geo_tags WHERE activity_id = $1 AND category IN ('summit', 'pass')),
			(SELECT count(*) FROM public.activity_geo_tags WHERE activity_id = $1 AND category = 'settlement'),
			(SELECT count(*) FROM public.activity_geo_tags WHERE activity_id = $1 AND category IN ('still_water', 'flowing_water')),
			(SELECT count(*) FROM public.activity_geo_tags WHERE activity_id = $1 AND category = 'forest'),
			(SELECT count(*) FROM public.activity_geo_tags WHERE activity_id = $1 AND category = 'border'),
			(SELECT count(*) FROM public.activity_stops WHERE activity_id = $1),
			(SELECT count(*) FROM public.activity_enrichments WHERE activity_id = $1 AND category IN ('surface', 'highway')),
			(SELECT count(*) FROM public.activity_climbs WHERE activity_id = $1),
			(SELECT count(*) FROM public.activity_lift_candidates WHERE activity_id = $1),
			(SELECT count(*) FROM public.activity_intervals WHERE activity_id = $1),
			(SELECT count(*) FROM public.activity_geo_tags WHERE activity_id = $1 AND category = 'gastronomy') > 0
	`, activityID).Scan(
		&summitCount, &settlementCount, &waterCount, &forestCount, &borderCount,
		&stopCount, &surfaceCount, &climbCount, &liftCount, &intervalCount,
		&hasGastronomy,
	)
	if err != nil {
		return nil, fmt.Errorf("get enrichment data presence: %w", err)
	}

	modules := []struct {
		name    string
		hasData bool
		count   int
	}{
		{"summits", summitCount > 0, summitCount},
		{"lifts", liftCount > 0, liftCount},
		{"settlements", settlementCount > 0, settlementCount},
		{"borders", borderCount > 0, borderCount},
		{"water", waterCount > 0, waterCount},
		{"forests", forestCount > 0, forestCount},
		{"surfaces", surfaceCount > 0, surfaceCount},
		{"stops", stopCount > 0 || hasGastronomy, stopCount},
		{"intervals", intervalCount > 0, intervalCount},
		{"ascents", climbCount > 0, climbCount},
		{"embeddings", false, 0}, // skeleton — not yet implemented
	}

	result := make([]model.EnrichmentModuleStatus, 0, len(modules))
	for _, m := range modules {
		ms := model.EnrichmentModuleStatus{
			Name:  m.name,
			Count: m.count,
		}
		if errMsg, ok := errs[m.name]; ok {
			ms.Status = "error"
			ms.Error = errMsg
		} else if m.hasData {
			ms.Status = "completed"
		} else {
			ms.Status = "no_data"
		}
		result = append(result, ms)
	}

	return result, nil
}
