package enrichment

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

func summitPointForWeather(ctx context.Context, pool *pgxpool.Pool, activityID string) (lat, lng, altM float64, at time.Time, ok bool, readErr error) {
	err := pool.QueryRow(ctx, `
		SELECT lat, lng, altitude_m, time
		FROM activity_streams s JOIN activities a ON a.id = s.activity_id
		WHERE s.activity_id = $1 AND `+database.ShownPointSQL("a", "s.time")+`
		  AND lat BETWEEN -90 AND 90 AND lng BETWEEN -180 AND 180 AND (lat<>0 OR lng<>0) AND altitude_m IS NOT NULL
		ORDER BY altitude_m DESC
		LIMIT 1`, activityID,
	).Scan(&lat, &lng, &altM, &at)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = nil
		}
		return 0, 0, 0, time.Time{}, false, err
	}
	return lat, lng, altM, at, true, nil
}

func midpointGPSForWeather(ctx context.Context, pool *pgxpool.Pool, activityID string) (lat, lng, meanAltM float64, at time.Time, ok bool, readErr error) {
	var (
		midLat  *float64
		midLng  *float64
		midTime *time.Time
		meanAlt *float64
		total   int
	)
	err := pool.QueryRow(ctx, `
		WITH gps AS (
			SELECT lat, lng, time, altitude_m,
			       ROW_NUMBER() OVER (ORDER BY time) - 1 AS rn,
			       COUNT(*)    OVER ()                   AS cnt
			FROM activity_streams s JOIN activities a ON a.id = s.activity_id
			WHERE s.activity_id = $1 AND `+database.ShownPointSQL("a", "s.time")+`
			  AND lat BETWEEN -90 AND 90 AND lng BETWEEN -180 AND 180 AND (lat<>0 OR lng<>0)
		)
		SELECT
			MAX(lat)        FILTER (WHERE rn = cnt / 2) AS mid_lat,
			MAX(lng)        FILTER (WHERE rn = cnt / 2) AS mid_lng,
			MAX(time)       FILTER (WHERE rn = cnt / 2) AS mid_time,
			AVG(altitude_m)                             AS mean_alt,
			COALESCE(MAX(cnt),0)                        AS total
		FROM gps`, activityID,
	).Scan(&midLat, &midLng, &midTime, &meanAlt, &total)

	if err != nil || total < 2 || midLat == nil || midLng == nil || midTime == nil {
		return 0, 0, 0, time.Time{}, false, err
	}
	if meanAlt != nil {
		meanAltM = *meanAlt
	}
	return *midLat, *midLng, meanAltM, *midTime, true, nil
}
