package geocoding

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Spot is a position whose place name is wanted: an end of the track of an
// activity, or a place without a track, such as one set by hand.
type Spot struct {
	Lat, Lng float64
	// ActivityID is the activity whose track starts here. Empty for a place
	// without a track.
	ActivityID string
	// End: the track ends here instead.
	End bool
}

// OutsidePosition is a position that may be sent to an external service,
// rounded as it is sent. Only OutsideZones returns one, so a provider cannot be
// asked about a position that was not checked. The zero value is no position.
type OutsidePosition struct {
	lat, lng float64
	known    bool
}

var errNoPosition = errors.New("no position outside the privacy zones")

func (p OutsidePosition) coordinates() (lat, lng float64, err error) {
	if !p.known {
		return 0, 0, errNoPosition
	}
	return p.lat, p.lng, nil
}

// OutsideZones returns what an external service may learn about spot, given
// the zones the user has now:
//   - without an active zone: spot itself;
//   - for an end of a stored track: its first or last recorded position
//     outside every zone, none if there is no such position;
//   - otherwise: spot itself if it lies outside every zone, else none.
//
// The result is rounded (roundCoordSQL). Rounding can move a position into a
// zone, so both the position and its rounded value must lie outside.
//
// The recorded positions are checked here instead of reading track_public,
// which follows a changed zone only later. The stored track holds just the part
// of a recording that the activity shows. The row of the user's settings has
// the same access rule as the zones: a connection that may not see the zones
// gets no position instead of finding no zone.
func OutsideZones(ctx context.Context, pool *pgxpool.Pool, userID string, spot Spot) (OutsidePosition, error) {
	at := OutsidePosition{known: true}
	// The positions are sorted before they are checked, so that the search ends
	// at the first match.
	err := pool.QueryRow(ctx, `
		SELECT p.lat, p.lng
		FROM user_enrichment_settings s
		CROSS JOIN LATERAL (SELECT skadia_privacy_zones_geom(s.user_id) AS zones OFFSET 0) z
		LEFT JOIN activities a ON a.id = NULLIF($4, '')::uuid AND a.user_id = s.user_id
		LEFT JOIN activity_tracks t ON t.activity_id = a.id
		CROSS JOIN LATERAL (
			SELECT r.lat, r.lng
			FROM (
				SELECT 0 AS i, ST_SetSRID(ST_MakePoint($3, $2), 4326) AS geom
				WHERE z.zones IS NULL OR t.track_full IS NULL
				UNION ALL
				SELECT CASE WHEN $5 THEN -d.path[1] ELSE d.path[1] END, d.geom
				FROM ST_DumpPoints(t.track_full) d
				WHERE z.zones IS NOT NULL
				ORDER BY i
				OFFSET 0
			) v
			CROSS JOIN LATERAL (
				SELECT `+roundCoordSQL("ST_Y(v.geom)")+` AS lat, `+roundCoordSQL("ST_X(v.geom)")+` AS lng
				OFFSET 0
			) r
			WHERE z.zones IS NULL
			   OR NOT ST_Intersects(v.geom, z.zones)
			  AND NOT ST_Intersects(ST_SetSRID(ST_MakePoint(r.lng, r.lat), 4326), z.zones)
			ORDER BY v.i
			LIMIT 1
		) p
		WHERE s.user_id = $1`,
		userID, spot.Lat, spot.Lng, spot.ActivityID, spot.End,
	).Scan(&at.lat, &at.lng)
	if errors.Is(err, pgx.ErrNoRows) {
		return OutsidePosition{}, nil
	}
	if err != nil {
		return OutsidePosition{}, fmt.Errorf("position outside the privacy zones: %w", err)
	}
	return at, nil
}
