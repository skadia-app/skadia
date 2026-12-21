package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

var (
	ErrTrackSummaryEnrichments = errors.New("read track summary enrichments")
	ErrTrackSummaryGeoTags     = errors.New("read track summary geo tags")
	ErrTrackSummaryMeta        = errors.New("read track summary metadata")
)

// TrackSummaryEnrichmentRow contains a stored coverage or route range.
type TrackSummaryEnrichmentRow struct {
	Category   string
	Type       string
	Percentage float64
	LengthM    *float64
	Ranges     []model.CoordRange
}

// TrackSummaryGeoTagRow contains a stored waypoint with its position along the track.
type TrackSummaryGeoTagRow struct {
	ID       string
	Category string
	Name     string
	OSMType  *string
	OSMID    *int64
	Lat      *float64
	Lng      *float64
	EleM     *float64
	DistM    *float64
	TrackPos *float64
}

// TrackSummaryReads groups data loaded in a single request snapshot.
type TrackSummaryReads struct {
	Enrichments    []TrackSummaryEnrichmentRow
	GeoTags        []TrackSummaryGeoTagRow
	EnrichmentPath *string
}

// GetOwnedTrackSummary checks ownership before fetching stored enrichment data.
// Capability-driven read flags affect only optional reads, never authorization.
func (db *DB) GetOwnedTrackSummary(ctx context.Context, userID, activityID string, readEnrichments, readGeoTags bool) (TrackSummaryReads, error) {
	var result TrackSummaryReads
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	err := db.withRequestTxOptions(ctx, userID, opts, "", func(tx pgx.Tx, accountID string) error {
		return readOwnedActivity(ctx, activityID, func(tx pgx.Tx) error {
			var err error
			if readEnrichments {
				result.Enrichments, err = readTrackSummaryEnrichments(ctx, tx, activityID)
				if err != nil {
					return fmt.Errorf("%w: %w", ErrTrackSummaryEnrichments, err)
				}
			}
			if readGeoTags {
				result.GeoTags, err = readTrackSummaryGeoTags(ctx, tx, activityID, accountID)
				if err != nil {
					return fmt.Errorf("%w: %w", ErrTrackSummaryGeoTags, err)
				}
			}
			result.EnrichmentPath, err = readTrackSummaryEnrichmentPath(ctx, tx, activityID)
			if err != nil {
				return fmt.Errorf("%w: %w", ErrTrackSummaryMeta, err)
			}
			return nil
		})(tx, accountID)
	})
	if err != nil {
		return TrackSummaryReads{}, err
	}
	return result, nil
}

func readTrackSummaryEnrichments(ctx context.Context, tx pgx.Tx, activityID string) ([]TrackSummaryEnrichmentRow, error) {
	rows, err := tx.Query(ctx, `
		SELECT category, type, percentage, length_m, ranges
		FROM public.activity_enrichments
		WHERE activity_id = $1
		ORDER BY category, type
	`, activityID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []TrackSummaryEnrichmentRow
	for rows.Next() {
		var row TrackSummaryEnrichmentRow
		var rangesJSON []byte
		if err := rows.Scan(&row.Category, &row.Type, &row.Percentage, &row.LengthM, &rangesJSON); err != nil {
			return nil, err
		}
		ranges, err := decodeTrackSummaryRanges(rangesJSON)
		if err != nil {
			return nil, fmt.Errorf("decode ranges for %s/%s: %w", row.Category, row.Type, err)
		}
		row.Ranges = ranges
		out = append(out, row)
	}
	return out, rows.Err()
}

func readTrackSummaryGeoTags(ctx context.Context, tx pgx.Tx, activityID, accountID string) ([]TrackSummaryGeoTagRow, error) {
	// Keep the activity/account predicate in addition to the request policies.
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT ON (g.osm_type, g.osm_id, g.category)
			g.id::text,
			g.category,
			g.name,
			g.osm_type,
			g.osm_id,
			g.lat,
			g.lng,
			COALESCE(g.ele_m, g.ele) AS ele_m,
			g.dist_m,
			CASE
				WHEN g.lat IS NOT NULL AND g.lng IS NOT NULL AND t.track_full IS NOT NULL
				THEN ST_LineLocatePoint(t.track_full, ST_SetSRID(ST_MakePoint(g.lng, g.lat), 4326))
				ELSE NULL
			END AS track_pos
		FROM public.activity_geo_tags g
		JOIN public.activity_tracks t ON t.activity_id = g.activity_id
		WHERE g.activity_id = $1
		  AND g.category IN ('summit', 'pass', 'still_water', 'flowing_water', 'settlement')
		  AND EXISTS (SELECT 1 FROM public.activities a WHERE a.id = $1 AND a.user_id = $2)
		ORDER BY g.osm_type, g.osm_id, g.category, g.dist_m NULLS LAST
	`, activityID, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []TrackSummaryGeoTagRow
	for rows.Next() {
		var row TrackSummaryGeoTagRow
		if err := rows.Scan(
			&row.ID,
			&row.Category,
			&row.Name,
			&row.OSMType,
			&row.OSMID,
			&row.Lat,
			&row.Lng,
			&row.EleM,
			&row.DistM,
			&row.TrackPos,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// readTrackSummaryEnrichmentPath reads the persisted enrichment path for an activity from
// activity_enrichment_meta. Returns nil when no row exists (not yet enriched).
// Returns "graph" or "sql" otherwise.
func readTrackSummaryEnrichmentPath(ctx context.Context, tx pgx.Tx, activityID string) (*string, error) {
	var path string
	err := tx.QueryRow(ctx, `
		SELECT path FROM public.activity_enrichment_meta WHERE activity_id = $1
	`, activityID).Scan(&path)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &path, nil
}

func decodeTrackSummaryRanges(raw []byte) ([]model.CoordRange, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var ranges []model.CoordRange
	if err := json.Unmarshal(raw, &ranges); err != nil {
		return nil, err
	}
	return ranges, nil
}
