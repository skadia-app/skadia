package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

var (
	ErrGPXOperationConflict = errors.New("operation already used for a different request")
	ErrGPXTags              = errors.New("invalid route tag selection")
)

// GPXDuplicateError means that the account has a route with exactly this line.
type GPXDuplicateError struct{ RouteID string }

func (e *GPXDuplicateError) Error() string { return "route already exists" }

type GPXImport struct {
	Route       model.PlannedRoute
	Line        orb.LineString
	OperationID string
	InputHash   string
	AllowCopy   bool
	TagIDs      []string
	// Admit can refuse the route with an error. It is asked last before the route
	// is created, when no other import of the account can add one.
	Admit func(context.Context, pgx.Tx) error
}

// SaveGPXRouteTx runs in the caller's account transaction. The first statement
// serializes this account's imports across processes. At read committed the
// next statement sees the previous holder's commit.
func (db *DB) SaveGPXRouteTx(ctx context.Context, tx pgx.Tx, in GPXImport) (*model.PlannedRoute, bool, error) {
	userID := in.Route.UserID
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('skadia_gpx_routes'),hashtext($1::text))`, userID); err != nil {
		return nil, false, err
	}
	var id, source string
	created := false
	prefix := in.OperationID + ":"
	// Holding a share lock keeps the route stable through the tag read, even
	// when tags have changed independently of the route version.
	err := tx.QueryRow(ctx, `SELECT id,source_id FROM planned_routes
		WHERE user_id=$1 AND source_platform='gpx' AND source_id LIKE $2 FOR SHARE`, userID, prefix+"%").Scan(&id, &source)
	switch {
	case err == nil:
		if source != prefix+in.InputHash {
			return nil, false, ErrGPXOperationConflict
		}
	case errors.Is(err, pgx.ErrNoRows):
		created = true
		id, err = db.insertGPXRouteTx(ctx, tx, in, prefix+in.InputHash)
		if err != nil {
			return nil, false, err
		}
	default:
		return nil, false, err
	}
	route, err := getRoute(ctx, tx, id, userID)
	if err != nil {
		return nil, false, err
	}
	route.Tags, err = getRouteTags(ctx, tx, id, userID)
	if err != nil {
		return nil, false, err
	}
	return route, created, nil
}

func (db *DB) insertGPXRouteTx(ctx context.Context, tx pgx.Tx, in GPXImport, sourceID string) (string, error) {
	userID := in.Route.UserID
	if err := checkGPXDuplicate(ctx, tx, in); err != nil {
		return "", err
	}
	if in.Admit != nil {
		if err := in.Admit(ctx, tx); err != nil {
			return "", err
		}
	}
	if len(in.TagIDs) > 0 {
		if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
			return "", err
		}
		rows, err := tx.Query(ctx, `SELECT id FROM tags
			WHERE user_id = $1 AND id = ANY($2::uuid[]) AND NOT is_system
			ORDER BY id FOR UPDATE`, userID, in.TagIDs)
		if err != nil {
			return "", err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return "", err
		}
		if !slices.Equal(ids, in.TagIDs) {
			return "", ErrGPXTags
		}
	}
	source := routeSource{platform: new("gpx"), id: &sourceID, imported: true}
	id, err := db.createRouteOn(ctx, tx, &in.Route, normalizePlannedRouteSportTuple, source)
	if err != nil {
		return "", err
	}
	n, err := insertRouteTagsTx(ctx, tx, id, userID, in.TagIDs)
	if err != nil {
		return "", err
	}
	if n != int64(len(in.TagIDs)) {
		return "", ErrGPXTags
	}
	return id, nil
}

func checkGPXDuplicate(ctx context.Context, tx pgx.Tx, in GPXImport) error {
	// The incoming bounding box covers the entire line, including any
	// approaches that were stored separately by earlier planners, so the
	// geometry of a route with the same line lies within it. Include
	// both spellings of the date line in the spatial preselection. The
	// subquery reads the line once and not for every stored route.
	area := `WHERE user_id=$1 AND geometry @ (SELECT ST_Expand(ST_GeomFromGeoJSON($2)::geometry, 0.0001))`
	if slices.ContainsFunc(in.Line, func(p orb.Point) bool { return p[0] == -180 }) {
		area = `WHERE user_id=$1 AND geometry && (SELECT ST_MakeEnvelope(-180,ST_YMin(line),180,ST_YMax(line),4326) FROM ST_GeomFromGeoJSON($2) line)`
	}
	rows, err := tx.Query(ctx, `SELECT id::text,waypoints,segments,ST_AsBinary(geometry) FROM planned_routes `+area, in.Route.UserID, in.Route.GeometryGeoJSON)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var waypoints, segments, wkb []byte
		if err := rows.Scan(&id, &waypoints, &segments, &wkb); err != nil {
			return err
		}
		var route model.PlannedRoute
		if err := json.Unmarshal(waypoints, &route.Waypoints); err != nil {
			return err
		}
		if err := json.Unmarshal(segments, &route.Segments); err != nil {
			return err
		}
		geometry, err := geo.UnmarshalWKB(wkb)
		if err != nil {
			return err
		}
		fallback, ok := geometry.(orb.LineString)
		if !ok {
			return fmt.Errorf("invalid stored route geometry")
		}
		line, err := routing.StoredLine(&route, fallback)
		if err != nil {
			return err
		}
		if slices.Equal(line, in.Line) {
			if in.AllowCopy {
				return nil
			}
			return &GPXDuplicateError{id}
		}
	}
	return rows.Err()
}
