package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// ErrVersionMismatch is returned by UpdateRoute when the caller-supplied
// expectedVersion does not match the row's current `version` column.
// Handlers translate this into HTTP 412 Precondition Failed (RFC 7232).
// Pass expectedVersion = 0 to skip the optimistic-concurrency check
// (backwards-compatible path for clients that never observed an ETag).
var ErrVersionMismatch = errors.New("planned route version mismatch")

type RouteListFilters struct {
	SportType       string
	SubType         string
	Predicates      []sport.Predicate
	ModifierFilters sport.ModifierFilters
	Search          string
	Sort            string
}

func normalizedRouteFilterPredicates(filter RouteListFilters) ([]sport.Predicate, error) {
	if filter.Predicates != nil {
		return sport.NormalizePredicates(filter.Predicates)
	}
	if filter.SportType == "" {
		return nil, nil
	}
	pred := sport.Predicate{Sport: filter.SportType}
	if filter.SubType != "" {
		pred.SubType = &filter.SubType
	}
	return sport.NormalizePredicates([]sport.Predicate{pred})
}

func appendRouteListWhere(where []string, args []any, filter RouteListFilters) ([]string, []any, error) {
	preds, err := normalizedRouteFilterPredicates(filter)
	if err != nil {
		return nil, nil, err
	}
	if preds != nil {
		raw, err := json.Marshal(preds)
		if err != nil {
			return nil, nil, err
		}
		idx := len(args) + 1
		where = append(where, fmt.Sprintf(`EXISTS (
			SELECT 1
			FROM jsonb_array_elements($%d::jsonb) pred
			WHERE pred->>'sport' = sport_type
			  AND (NOT pred ? 'sub_type' OR pred->>'sub_type' = COALESCE(sub_type, ''))
		)`, idx))
		args = append(args, raw)
	}
	appendBool := func(column string, value *bool) {
		if value == nil {
			return
		}
		idx := len(args) + 1
		where = append(where, fmt.Sprintf("%s = $%d", column, idx))
		args = append(args, *value)
	}
	appendBool("is_electric", filter.ModifierFilters.IsElectric)
	appendBool("is_indoor", filter.ModifierFilters.IsIndoor)
	appendBool("is_virtual", filter.ModifierFilters.IsVirtual)
	appendBool("is_commute", filter.ModifierFilters.IsCommute)

	if search := strings.TrimSpace(filter.Search); search != "" {
		idx := len(args) + 1
		where = append(where, fmt.Sprintf("(name ILIKE '%%' || $%d || '%%' OR COALESCE(description, '') ILIKE '%%' || $%d || '%%')", idx, idx))
		args = append(args, search)
	}
	return where, args, nil
}

// t0SchemaVersion returns 1 if the route data satisfies T0 form-compliance
// (non-empty elevation_profile starting at dist_m=0 with monotonically increasing
// distances), otherwise 0. This is the sole source of truth for
// route_schema_version at write time — the frontend's claim is overridden.
func t0SchemaVersion(segments []model.RouteSegment, elevationProfile json.RawMessage) int16 {
	if routing.IsT0FormCompliant(len(segments), elevationProfile) {
		return 1
	}
	return 0
}

func normalizePlannedRouteSportTuple(sportType string, subType *string) (string, *string, sport.ModifierPatch, error) {
	rawSubType := ""
	if subType != nil {
		rawSubType = *subType
	}
	tuple, patch, err := sport.NormalizeSelectableSportTuple(sportType, rawSubType)
	if err != nil {
		return "", nil, sport.ModifierPatch{}, err
	}
	if tuple.SubType == "" {
		return tuple.SportType, nil, patch, nil
	}
	return tuple.SportType, &tuple.SubType, patch, nil
}

// normalizeStoredRouteSportTuple also accepts the open sport of an imported
// route, so that it can be edited and copied before its sport is assigned.
func normalizeStoredRouteSportTuple(sportType string, subType *string) (string, *string, sport.ModifierPatch, error) {
	if sport.CanonicalSportTypeID(sportType) == sport.UnknownSportType {
		return sport.UnknownSportType, nil, sport.ModifierPatch{}, nil
	}
	return normalizePlannedRouteSportTuple(sportType, subType)
}

// normalizeImportedRouteSportTuple never rejects a route: a sport that cannot
// be planned with is stored as open and assigned by the user afterwards.
func normalizeImportedRouteSportTuple(sportType string, subType *string) (string, *string, sport.ModifierPatch) {
	normalizedType, normalizedSub, patch, err := normalizeStoredRouteSportTuple(sportType, subType)
	if err != nil {
		return sport.UnknownSportType, nil, sport.ModifierPatch{}
	}
	return normalizedType, normalizedSub, patch
}

func applyPlannedRouteModifierPatch(route *model.PlannedRoute, patch sport.ModifierPatch) {
	if patch.IsElectric != nil && *patch.IsElectric {
		route.IsElectric = true
	}
	if patch.IsIndoor != nil && *patch.IsIndoor {
		route.IsIndoor = true
	}
	if patch.IsVirtual != nil && *patch.IsVirtual {
		route.IsVirtual = true
	}
}

func applyRouteImportModifierPatch(route *model.RouteImportData, patch sport.ModifierPatch) {
	if patch.IsElectric != nil && *patch.IsElectric {
		route.IsElectric = true
	}
	if patch.IsIndoor != nil && *patch.IsIndoor {
		route.IsIndoor = true
	}
	if patch.IsVirtual != nil && *patch.IsVirtual {
		route.IsVirtual = true
	}
}

// CreateRoute inserts a new planned route and returns its UUID.
func (db *DB) CreateRoute(ctx context.Context, route *model.PlannedRoute) (string, error) {
	if routing.HasGPXOriginal(route.Segments) {
		return "", routing.ErrGPXOriginal
	}
	return db.createRouteOn(ctx, db.Pool, route, normalizePlannedRouteSportTuple, routeSource{})
}

// CreateRouteTx inserts a planned route using an existing transaction.
func (db *DB) CreateRouteTx(ctx context.Context, tx pgx.Tx, route *model.PlannedRoute) (string, error) {
	if routing.HasGPXOriginal(route.Segments) {
		return "", routing.ErrGPXOriginal
	}
	return db.createRouteOn(ctx, tx, route, normalizePlannedRouteSportTuple, routeSource{})
}

// copyRouteTx creates a route from a stored one, whose sport may still be open.
func (db *DB) copyRouteTx(ctx context.Context, tx pgx.Tx, route *model.PlannedRoute) (string, error) {
	if routing.HasGPXOriginal(route.Segments) {
		if err := routing.NormalizeGPXMetadata(route); err != nil {
			return "", fmt.Errorf("%w: %v", ErrRoutePublicationValidation, err)
		}
	}
	return db.createRouteOn(ctx, tx, route, normalizeStoredRouteSportTuple, routeSource{})
}

type routeSportNormalizer func(sportType string, subType *string) (string, *string, sport.ModifierPatch, error)

func (db *DB) createRouteOn(ctx context.Context, q Querier, route *model.PlannedRoute, normalizeSport routeSportNormalizer, source routeSource) (string, error) {
	if err := normalizeRouteSport(route, normalizeSport); err != nil {
		return "", err
	}
	waypointsJSON, err := json.Marshal(route.Waypoints)
	if err != nil {
		return "", fmt.Errorf("marshal waypoints: %w", err)
	}
	segmentsJSON, err := json.Marshal(route.Segments)
	if err != nil {
		return "", fmt.Errorf("marshal segments: %w", err)
	}

	return insertPlannedRoute(ctx, q, route, waypointsJSON, segmentsJSON, source)
}

// NormalizeNewRouteSport applies the selectable sport and modifier rules before
// request validation and before persistence.
func NormalizeNewRouteSport(route *model.PlannedRoute) error {
	return normalizeRouteSport(route, normalizePlannedRouteSportTuple)
}

func normalizeRouteSport(route *model.PlannedRoute, normalize routeSportNormalizer) error {
	sportType, subType, patch, err := normalize(route.SportType, route.SubType)
	if err != nil {
		return fmt.Errorf("normalize route sport tuple: %w", err)
	}
	route.SportType, route.SubType = sportType, subType
	applyPlannedRouteModifierPatch(route, patch)
	return nil
}

// Source identity is supplied separately so ordinary writes and copies never
// inherit an import key from a route payload.
type routeSource struct {
	platform, id, url      *string
	imported, skipConflict bool
}

func insertPlannedRoute(ctx context.Context, q Querier, route *model.PlannedRoute, waypointsJSON, segmentsJSON []byte, source routeSource) (string, error) {
	schemaVersion := t0SchemaVersion(route.Segments, route.ElevationProfile)

	conflict := ""
	if source.skipConflict {
		conflict = ` ON CONFLICT (user_id, source_platform, source_id)
			WHERE source_platform IS NOT NULL AND source_id IS NOT NULL DO NOTHING`
	}
	var id string
	err := q.QueryRow(ctx, `
		INSERT INTO planned_routes (
			user_id, name, description, sport_type, sub_type,
			is_electric, is_indoor, is_virtual, is_commute,
			difficulty, profile,
			geometry, waypoints, segments,
			total_distance_m, total_elevation_gain, total_elevation_loss,
			estimated_time_min, time_override, auto_tag,
			elevation_profile, enrichment, routing_engine,
			route_schema_version, source_platform, source_id, source_url, geometry_hash
		) VALUES (
			$1, $2, $3, $4, $5,
			$6, $7, $8, $9,
			$10, $11,
			ST_Force2D(ST_GeomFromGeoJSON($12)), $13, $14,
			$15, $16, $17,
			$18, $19, $20,
			$21, $22, $23,
			$24, $25, $26, $27, CASE WHEN $28 THEN `+routeGeometryHash("$12")+` END
		)`+conflict+` RETURNING id, version
	`,
		route.UserID, route.Name, route.Description, route.SportType, route.SubType,
		route.IsElectric, route.IsIndoor, route.IsVirtual, route.IsCommute,
		route.Difficulty, route.Profile,
		route.GeometryGeoJSON, waypointsJSON, segmentsJSON,
		route.TotalDistanceM, route.TotalElevationGain, route.TotalElevationLoss,
		route.EstimatedTimeMin, route.TimeOverride, route.AutoTag,
		route.ElevationProfile, route.Enrichment, route.RoutingEngine,
		schemaVersion, source.platform, source.id, source.url, source.imported,
	).Scan(&id, &route.Version)
	if err != nil {
		return "", fmt.Errorf("create route: %w", err)
	}
	route.RouteSchemaVersion = schemaVersion
	return id, nil
}

// ReadRoute reads a route and its photos for a response to its owner, in one
// account-bound, read-only snapshot. It returns pgx.ErrNoRows when the account
// has no such route. Nothing is returned before the snapshot has committed.
func (db *DB) ReadRoute(ctx context.Context, id, userID string) (*model.PlannedRoute, error) {
	var route *model.PlannedRoute
	err := db.withRequestReadSnapshot(ctx, userID, func(tx pgx.Tx, accountID string) error {
		var err error
		route, err = getRoute(ctx, tx, id, accountID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return route, nil
}

// GetRoute loads a route over the pool. The write paths of routes use it for
// their ownership check, and the handlers that serve a route's photos still
// do until those reads are bound to the account. Responses that return the
// route to its owner use ReadRoute.
// Returns pgx.ErrNoRows if not found or ownership check fails.
func (db *DB) GetRoute(ctx context.Context, id, userID string) (*model.PlannedRoute, error) {
	return getRoute(ctx, db.Pool, id, userID)
}

func getRoute(ctx context.Context, q Querier, id, userID string) (*model.PlannedRoute, error) {
	route := &model.PlannedRoute{}
	var waypointsJSON, segmentsJSON []byte

	err := q.QueryRow(ctx, `
		SELECT id, user_id, name, description, sport_type, sub_type,
			is_electric, is_indoor, is_virtual, is_commute,
			difficulty, profile,
			ST_AsGeoJSON(geometry) AS geometry_geojson,
			waypoints, segments,
			total_distance_m, total_elevation_gain, total_elevation_loss,
			estimated_time_min, time_override, auto_tag,
			created_at, updated_at,
			elevation_profile, enrichment, routing_engine,
			route_schema_version, version
		FROM public.planned_routes
		WHERE id = $1 AND user_id = $2
	`, id, userID).Scan(
		&route.ID, &route.UserID, &route.Name, &route.Description,
		&route.SportType, &route.SubType,
		&route.IsElectric, &route.IsIndoor, &route.IsVirtual, &route.IsCommute,
		&route.Difficulty, &route.Profile,
		&route.GeometryGeoJSON,
		&waypointsJSON, &segmentsJSON,
		&route.TotalDistanceM, &route.TotalElevationGain, &route.TotalElevationLoss,
		&route.EstimatedTimeMin, &route.TimeOverride, &route.AutoTag,
		&route.CreatedAt, &route.UpdatedAt,
		&route.ElevationProfile, &route.Enrichment, &route.RoutingEngine,
		&route.RouteSchemaVersion, &route.Version,
	)
	if err != nil {
		return nil, err // caller checks pgx.ErrNoRows
	}

	if err := json.Unmarshal(waypointsJSON, &route.Waypoints); err != nil {
		return nil, fmt.Errorf("unmarshal waypoints: %w", err)
	}
	if err := json.Unmarshal(segmentsJSON, &route.Segments); err != nil {
		return nil, fmt.Errorf("unmarshal segments: %w", err)
	}
	// ST_AsGeoJSON rounds coordinates. A metadata edit or fork must never
	// feed this rounded copy back into the stored line.
	if routing.HasGPXOriginal(route.Segments) {
		line, err := routing.StoredLine(route, nil)
		if err != nil || len(line) < 2 {
			return nil, routing.ErrGPXOriginal
		}
		route.GeometryGeoJSON, err = routing.LineJSON(line)
		if err != nil {
			return nil, err
		}
	}
	photos, err := getRoutePhotos(ctx, q, route.ID, userID)
	if err != nil {
		return nil, fmt.Errorf("get route photos: %w", err)
	}
	route.Photos = photos
	return route, nil
}

// ListRoutes returns one page of an account's routes, with simplified geometry
// for mini-map display, and the number of all its routes that match the
// filter. Both come from one account-bound, read-only snapshot; nothing is
// returned before it has committed.
// E13: geometry_simplified uses ST_Simplify(geometry, 0.001) to reduce payload size.
func (db *DB) ListRoutes(ctx context.Context, userID string, limit, offset int, filter RouteListFilters) ([]model.PlannedRoute, int, error) {
	var routes []model.PlannedRoute
	var total int
	err := db.withRequestReadSnapshot(ctx, userID, func(tx pgx.Tx, accountID string) error {
		var err error
		if routes, err = listRoutes(ctx, tx, accountID, limit, offset, filter); err != nil {
			return err
		}
		total, err = countRoutes(ctx, tx, accountID, filter)
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	return routes, total, nil
}

func listRoutes(ctx context.Context, q Querier, userID string, limit, offset int, filter RouteListFilters) ([]model.PlannedRoute, error) {
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	orderBy := "updated_at DESC"
	switch filter.Sort {
	case "created_at":
		orderBy = "created_at DESC"
	case "name":
		orderBy = "name ASC, updated_at DESC"
	case "distance":
		orderBy = "total_distance_m DESC NULLS LAST, updated_at DESC"
	case "elevation":
		orderBy = "total_elevation_gain DESC NULLS LAST, updated_at DESC"
	}

	where := []string{"user_id = $1"}
	args := []any{userID, limit, offset}
	where, args, err := appendRouteListWhere(where, args, filter)
	if err != nil {
		return nil, fmt.Errorf("normalize route filters: %w", err)
	}

	query := fmt.Sprintf(`
		SELECT id, user_id, name, description, sport_type, sub_type, difficulty, profile,
			is_electric, is_indoor, is_virtual, is_commute,
			ST_AsGeoJSON(ST_Simplify(geometry, 0.001)) AS geometry_simplified,
			total_distance_m, total_elevation_gain, total_elevation_loss,
			estimated_time_min, time_override, auto_tag,
			created_at, updated_at,
			route_schema_version, version
		FROM public.planned_routes
		WHERE %s
		ORDER BY %s
		LIMIT $2 OFFSET $3
	`, strings.Join(where, " AND "), orderBy)
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list routes: %w", err)
	}
	defer rows.Close()

	var routes []model.PlannedRoute
	for rows.Next() {
		var r model.PlannedRoute
		if err := rows.Scan(
			&r.ID, &r.UserID, &r.Name, &r.Description,
			&r.SportType, &r.SubType, &r.Difficulty, &r.Profile,
			&r.IsElectric, &r.IsIndoor, &r.IsVirtual, &r.IsCommute,
			&r.GeometryGeoJSON,
			&r.TotalDistanceM, &r.TotalElevationGain, &r.TotalElevationLoss,
			&r.EstimatedTimeMin, &r.TimeOverride, &r.AutoTag,
			&r.CreatedAt, &r.UpdatedAt,
			&r.RouteSchemaVersion, &r.Version,
		); err != nil {
			return nil, fmt.Errorf("scan route: %w", err)
		}
		routes = append(routes, r)
	}
	// E15: check for iteration errors
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list routes: %w", err)
	}

	if routes == nil {
		routes = []model.PlannedRoute{}
	}
	return routes, nil
}

var ErrRouteVersionRequired = errors.New("If-Match is required for a route with GPX originals")

// EditRoute binds the read, version check, validation and write to the same
// account and row. On a stale version it returns the current route unchanged.
func (db *DB) EditRoute(ctx context.Context, id, userID string, expectedVersion int64, edit func(*model.PlannedRoute) error) (*model.PlannedRoute, error) {
	var current *model.PlannedRoute
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		var version int64
		if err := tx.QueryRow(ctx, `SELECT version FROM planned_routes WHERE id=$1 AND user_id=$2 FOR UPDATE`, id, userID).Scan(&version); err != nil {
			return err
		}
		var err error
		current, err = getRoute(ctx, tx, id, userID)
		if err != nil {
			return err
		}
		if expectedVersion > 0 && version != expectedVersion {
			return ErrVersionMismatch
		}
		if expectedVersion == 0 && routing.HasGPXOriginal(current.Segments) {
			return ErrRouteVersionRequired
		}
		if err := edit(current); err != nil {
			return err
		}
		return updateRouteTx(ctx, tx, current, version)
	})
	return current, err
}

// UpdateRoute is the full replacement path for ordinary, unprotected routes.
func (db *DB) UpdateRoute(ctx context.Context, route *model.PlannedRoute, expectedVersion int64) error {
	updated, err := db.EditRoute(ctx, route.ID, route.UserID, expectedVersion, func(current *model.PlannedRoute) error {
		if routing.HasGPXOriginal(current.Segments) || routing.HasGPXOriginal(route.Segments) {
			return routing.ErrGPXOriginal
		}
		*current = *route
		return nil
	})
	if err == nil {
		*route = *updated
	}
	return err
}

func updateRouteTx(ctx context.Context, tx pgx.Tx, route *model.PlannedRoute, expectedVersion int64) error {
	if err := normalizeRouteSport(route, normalizeStoredRouteSportTuple); err != nil {
		return err
	}
	waypointsJSON, err := json.Marshal(route.Waypoints)
	if err != nil {
		return fmt.Errorf("marshal waypoints: %w", err)
	}
	segmentsJSON, err := json.Marshal(route.Segments)
	if err != nil {
		return fmt.Errorf("marshal segments: %w", err)
	}

	schemaVersion := t0SchemaVersion(route.Segments, route.ElevationProfile)

	args := []any{
		route.ID, route.UserID,
		route.Name, route.Description, route.SportType, route.SubType,
		route.IsElectric, route.IsIndoor, route.IsVirtual, route.IsCommute,
		route.Difficulty, route.Profile,
		route.GeometryGeoJSON, waypointsJSON, segmentsJSON,
		route.TotalDistanceM, route.TotalElevationGain, route.TotalElevationLoss,
		route.EstimatedTimeMin, route.TimeOverride, route.AutoTag,
		route.ElevationProfile, route.Enrichment, route.RoutingEngine,
		schemaVersion, expectedVersion,
	}
	query := `
		UPDATE planned_routes SET
			name               = $3,
			description        = $4,
			sport_type         = $5,
			sub_type           = $6,
			is_electric        = $7,
			is_indoor          = $8,
			is_virtual         = $9,
			is_commute         = $10,
			difficulty         = $11,
			profile            = $12,
			geometry           = ST_Force2D(ST_GeomFromGeoJSON($13)),
			waypoints          = $14,
			segments           = $15,
			total_distance_m   = $16,
			total_elevation_gain = $17,
			total_elevation_loss = $18,
			estimated_time_min = $19,
			time_override      = $20,
			auto_tag           = $21,
			elevation_profile  = $22,
			enrichment         = $23,
			routing_engine     = $24,
			route_schema_version = $25,
			version            = version + 1
		WHERE id = $1 AND user_id = $2 AND version = $26
		RETURNING version
	`

	var newVersion int64
	err = tx.QueryRow(ctx, query, args...).Scan(&newVersion)
	if err != nil {
		return fmt.Errorf("update route: %w", err)
	}
	route.Version = newVersion
	route.RouteSchemaVersion = schemaVersion
	return nil
}

// DeleteRoute removes a route, and remembers a planned Komoot tour as deleted.
// Returns pgx.ErrNoRows if the route does not exist or belongs to another user.
func (db *DB) DeleteRoute(ctx context.Context, id, userID string) error {
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		var tour string
		if err := tx.QueryRow(ctx, `DELETE FROM planned_routes WHERE id = $1 AND user_id = $2
			RETURNING CASE WHEN source_platform = 'komoot' THEN COALESCE(source_id, '') ELSE '' END`, id, userID).Scan(&tour); err != nil {
			return err
		}
		tourID, err := strconv.ParseInt(tour, 10, 64)
		if err != nil {
			return nil // no tour of Komoot
		}
		return rememberDeletedRecordingsTx(ctx, tx, userID, recordingMarks{entries: []string{KomootRoute.mark(tourID)}})
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("delete route: %w", err)
	}
	return err
}

// DuplicateRoute creates a copy of an existing route owned by the same user.
// Returns the new route's UUID.
// route_schema_version is copied from the source row: a Pre-T0 duplicate remains
// Pre-T0 (triggering migration on next load) rather than being silently promoted.
func (db *DB) DuplicateRoute(ctx context.Context, id, userID string) (string, error) {
	const suffix = " (Kopie)"
	stemLimit := routing.MaxGPXNameRunes - utf8.RuneCountInString(suffix)
	var newID string
	err := db.Pool.QueryRow(ctx, `
		INSERT INTO planned_routes (
			user_id, name, description, sport_type, sub_type,
			is_electric, is_indoor, is_virtual, is_commute, difficulty,
			profile, geometry, waypoints, segments,
			total_distance_m, total_elevation_gain, total_elevation_loss,
			estimated_time_min, time_override, auto_tag,
			elevation_profile, enrichment, routing_engine,
			route_schema_version
		)
		SELECT
			user_id,
			CASE WHEN char_length(name) > $3::int AND segments @> '[{"gpx_original":true}]'::jsonb
				THEN left(name, $3 - 1) || '…'
				ELSE name
			END || $4::text,
			description, sport_type, sub_type,
			is_electric, is_indoor, is_virtual, is_commute, difficulty,
			profile, geometry, waypoints, segments,
			total_distance_m, total_elevation_gain, total_elevation_loss,
			estimated_time_min, time_override, auto_tag,
			elevation_profile, enrichment, routing_engine,
			route_schema_version
		FROM planned_routes
		WHERE id = $1 AND user_id = $2
		RETURNING id
	`, id, userID, stemLimit, suffix).Scan(&newID)
	if err != nil {
		return "", fmt.Errorf("duplicate route: %w", err)
	}
	return newID, nil
}

// countRoutes returns how many routes of a user match the filter (for
// pagination metadata).
func countRoutes(ctx context.Context, q Querier, userID string, filter RouteListFilters) (int, error) {
	var count int
	where, args, err := appendRouteListWhere([]string{"user_id = $1"}, []any{userID}, filter)
	if err != nil {
		return 0, fmt.Errorf("normalize route filters: %w", err)
	}
	query := fmt.Sprintf(`SELECT COUNT(*) FROM public.planned_routes WHERE %s`, strings.Join(where, " AND "))
	if err := q.QueryRow(ctx, query, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("count routes: %w", err)
	}
	return count, nil
}

// GetRouteTags returns an account's current assignments for this route.
func (db *DB) GetRouteTags(ctx context.Context, routeID, userID string) ([]model.Tag, error) {
	return getRouteTags(ctx, db.Pool, routeID, userID)
}

func getRouteTags(ctx context.Context, q Querier, routeID, userID string) ([]model.Tag, error) {
	rows, err := q.Query(ctx, `
		SELECT `+tagSelectColsAliased("t")+`
		FROM tags t
		JOIN route_tags rt ON rt.tag_id = t.id
		JOIN planned_routes r ON r.id = rt.route_id AND r.user_id = t.user_id
		WHERE rt.route_id = $1 AND r.user_id = $2
		ORDER BY t.name ASC
	`, routeID, userID)
	if err != nil {
		return nil, fmt.Errorf("get route tags: %w", err)
	}
	defer rows.Close()

	var tags []model.Tag
	for rows.Next() {
		t, err := scanTag(rows)
		if err != nil {
			return nil, fmt.Errorf("scan route tag: %w", err)
		}
		tags = append(tags, t)
	}
	// E15: check for iteration errors
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get route tags: %w", err)
	}
	if tags == nil {
		tags = []model.Tag{}
	}
	return tags, nil
}

// SetRouteTags replaces all tags on a route with the given tag IDs (PUT semantics).
// Ownership of the route must be verified by the caller before invoking this function.
// Tags not owned by userID are silently ignored (they won't appear in the join).
func (db *DB) SetRouteTags(ctx context.Context, routeID, userID string, tagIDs []string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("set route tags begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Delete all existing route_tags entries for this route.
	if _, err := tx.Exec(ctx,
		`DELETE FROM route_tags WHERE route_id = $1`, routeID,
	); err != nil {
		return fmt.Errorf("set route tags delete: %w", err)
	}

	if _, err := insertRouteTagsTx(ctx, tx, routeID, userID, tagIDs); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func insertRouteTagsTx(ctx context.Context, tx pgx.Tx, routeID, userID string, tagIDs []string) (int64, error) {
	if len(tagIDs) == 0 {
		return 0, nil
	}
	result, err := tx.Exec(ctx, `
		INSERT INTO route_tags (route_id, tag_id)
		SELECT $1, id FROM tags WHERE id = ANY($2::uuid[]) AND user_id = $3
		ORDER BY id ON CONFLICT DO NOTHING
	`, routeID, tagIDs, userID)
	if err != nil {
		return 0, fmt.Errorf("insert route tags: %w", err)
	}
	return result.RowsAffected(), nil
}

// AssignRouteTag adds a single tag to a route.
// Silently succeeds if the tag is already present (ON CONFLICT DO NOTHING).
// Only tags owned by userID are accepted.
func (db *DB) AssignRouteTag(ctx context.Context, routeID, tagID, userID string) error {
	_, err := db.Pool.Exec(ctx, `
		INSERT INTO route_tags (route_id, tag_id)
		SELECT $1, id FROM tags WHERE id = $2 AND user_id = $3
		ON CONFLICT DO NOTHING
	`, routeID, tagID, userID)
	if err != nil {
		return fmt.Errorf("assign route tag: %w", err)
	}
	return nil
}

// RemoveRouteTag removes a single tag from a route.
// Returns nil if the tag was not present (idempotent).
func (db *DB) RemoveRouteTag(ctx context.Context, routeID, tagID string) error {
	_, err := db.Pool.Exec(ctx,
		`DELETE FROM route_tags WHERE route_id = $1 AND tag_id = $2`,
		routeID, tagID,
	)
	if err != nil {
		return fmt.Errorf("remove route tag: %w", err)
	}
	return nil
}

// CheckRouteBySource checks if a route from this platform+id already exists.
// Returns the existing route's ID, or nil if not found.
func (db *DB) CheckRouteBySource(ctx context.Context, userID, platform, sourceID string) (*string, error) {
	var id string
	err := db.Pool.QueryRow(ctx,
		`SELECT id FROM planned_routes
		 WHERE user_id = $1 AND source_platform = $2 AND source_id = $3`,
		userID, platform, sourceID,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &id, nil
}

// RouteSourcesAmong returns which of the identifiers of a platform belong to
// imported routes.
func (db *DB) RouteSourcesAmong(ctx context.Context, userID, platform string, sourceIDs []string) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT source_id FROM planned_routes
		WHERE user_id = $1 AND source_platform = $2 AND source_id = ANY($3)`,
		userID, platform, sourceIDs)
	if err != nil {
		return nil, fmt.Errorf("find route sources: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("find route sources: %w", err)
	}
	return found, nil
}

// RenameRouteSource gives an imported route with one of the old identifiers a
// new one of its platform and reports whether there was one. The route has to
// have the course of geojson or, unless sameCourse is set, at least lie in the
// same area. Nothing changes when another route already has the new identifier.
// The version stays, as nothing that can be edited changes.
func (db *DB) RenameRouteSource(ctx context.Context, userID, platform string, oldIDs []string, newID, geojson string, sameCourse bool) (bool, error) {
	// About one kilometre around the course.
	match := "geometry && ST_Expand(ST_GeomFromGeoJSON($5), 0.01)"
	if sameCourse {
		match = "geometry_hash = " + routeGeometryHash("$5")
	}
	tag, err := db.Pool.Exec(ctx, `
		UPDATE planned_routes SET source_id = $4
		WHERE id = (SELECT id FROM planned_routes
		      WHERE user_id = $1 AND source_platform = $2 AND source_id = ANY($3)
		        AND `+match+`
		      ORDER BY created_at, id LIMIT 1)
		  AND NOT EXISTS (SELECT FROM planned_routes
		      WHERE user_id = $1 AND source_platform = $2 AND source_id = $4)`, userID, platform, oldIDs, newID, geojson)
	if err != nil {
		return false, fmt.Errorf("rename route source: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// routeGeometryHash is the SQL for the geometry hash of a GeoJSON parameter.
// Elevation is left out, as stored geometries are two-dimensional.
func routeGeometryHash(geojson string) string {
	return routeGeometryHashExpression("ST_GeomFromGeoJSON(" + geojson + ")")
}

// A short or stationary line can collapse on the grid. Hash its exact 2D
// coordinates instead of an empty geometry shared by unrelated locations.
func routeGeometryHashExpression(geometry string) string {
	flat := "ST_Force2D(" + geometry + ")"
	snapped := "ST_SnapToGrid(" + flat + ", 0.00001)"
	canonical := "CASE WHEN " + snapped + " IS NULL OR ST_IsEmpty(" + snapped + ") THEN " + flat + " ELSE " + snapped + " END"
	return "encode(digest(ST_AsEWKB(" + canonical + "), 'sha256'), 'hex')"
}

// CheckRouteByGeometryHashFromGeoJSON computes the geometry hash in DB from GeoJSON and checks for duplicates.
// Hash is always computed in DB to avoid Go/DB float rounding inconsistency.
func CheckRouteByGeometryHashFromGeoJSON(ctx context.Context, q Querier, userID, geojson string) (*string, error) {
	var id string
	err := q.QueryRow(ctx,
		`SELECT id FROM planned_routes
		 WHERE user_id = $1 AND geometry_hash = `+routeGeometryHash("$2"),
		userID, geojson,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &id, nil
}

// RouteCandidate is a stored route in the area of another one.
type RouteCandidate struct {
	ID   string
	Line orb.LineString
}

// VisitRouteCandidates visits the routes of the account near a line in GeoJSON
// whose length differs from distanceM by at most lengthDiffM, until visit returns
// false. An unknown length, also a distanceM of 0, differs from none.
func VisitRouteCandidates(ctx context.Context, q Querier, userID, geojson string, distanceM, lengthDiffM float64, visit func(RouteCandidate) bool) error {
	// The subquery reads the line once and not for every stored route.
	rows, err := q.Query(ctx, `SELECT id::text, ST_AsBinary(geometry) FROM planned_routes
		WHERE user_id = $1 AND ST_Intersects((SELECT ST_Expand(ST_GeomFromGeoJSON($2)::geometry, 0.01)), geometry)
			AND ($3::float8 <= 0 OR total_distance_m IS NULL OR abs(total_distance_m - $3) <= $4)`, userID, geojson, distanceM, lengthDiffM)
	if err != nil {
		return fmt.Errorf("find route candidates: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var c RouteCandidate
		var wkb []byte
		if err := rows.Scan(&c.ID, &wkb); err != nil {
			return fmt.Errorf("scan route candidate: %w", err)
		}
		geometry, err := geo.UnmarshalWKB(wkb)
		if err != nil {
			return fmt.Errorf("read route candidate: %w", err)
		}
		c.Line, _ = geometry.(orb.LineString)
		if !visit(c) {
			return nil
		}
	}
	return rows.Err()
}

// CreateRouteFromImport inserts a route with source tracking and DB-computed geometry hash.
// Imported routes rarely carry a T0 elevation_profile, so route_schema_version is
// validated dynamically — importers that do supply a compliant profile get v=1.
func (db *DB) CreateRouteFromImport(ctx context.Context, userID string, r *model.RouteImportData) (string, error) {
	return db.createRouteFromImport(ctx, userID, r, false)
}

func (db *DB) createRouteFromImport(ctx context.Context, userID string, r *model.RouteImportData, skipSourceConflict bool) (string, error) {
	sportType, subType, patch := normalizeImportedRouteSportTuple(r.SportType, r.SubType)
	r.SportType = sportType
	r.SubType = subType
	applyRouteImportModifierPatch(r, patch)

	// Decode the segments JSON to count segments for T0 validation.
	var segs []model.RouteSegment
	if r.SegmentsJSON != "" && r.SegmentsJSON != "[]" {
		_ = json.Unmarshal([]byte(r.SegmentsJSON), &segs) // best-effort; invalid JSON → empty slice → v=0
	}
	if routing.HasGPXOriginal(segs) {
		return "", routing.ErrGPXOriginal
	}
	route := &model.PlannedRoute{
		UserID: userID, Name: r.Name, Description: r.Description, SportType: r.SportType, SubType: r.SubType,
		IsElectric: r.IsElectric, IsIndoor: r.IsIndoor, IsVirtual: r.IsVirtual, IsCommute: r.IsCommute,
		Profile: r.Profile, GeometryGeoJSON: r.GeometryGeoJSON, Segments: segs,
		TotalDistanceM: r.TotalDistanceM, TotalElevationGain: r.TotalElevationGain, TotalElevationLoss: r.TotalElevationLoss,
		ElevationProfile: r.ElevationProfile,
	}
	return insertPlannedRoute(ctx, db.Pool, route, []byte(r.WaypointsJSON), []byte(r.SegmentsJSON), routeSource{
		platform: r.SourcePlatform, id: r.SourceID, url: r.SourceURL, imported: true, skipConflict: skipSourceConflict,
	})
}

// GetKnownKomootRouteIDs returns the set of Komoot tour IDs already imported as
// planned routes for a user. Used to enable incremental sync (skip already-known tours).
func (db *DB) GetKnownKomootRouteIDs(ctx context.Context, userID string) (map[int64]bool, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT source_id FROM planned_routes
		 WHERE user_id = $1 AND source_platform = 'komoot' AND source_id IS NOT NULL`,
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[int64]bool{}
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err != nil {
			continue
		}
		id, err := strconv.ParseInt(sid, 10, 64)
		if err == nil {
			result[id] = true
		}
	}
	return result, rows.Err()
}

// GetUserSpeedFactor computes the ratio between the user's actual moving speed
// and the Tobler baseline speed for the given sport type, averaged over the
// user's 20 most recent activities.
//
// A value of 1.0 means the user matches the Tobler hiking-function baseline
// exactly. Values > 1.0 indicate the user is slower than baseline (takes more
// time per km); values < 1.0 indicate a faster athlete. If no qualifying
// activities are found, or if the
// computed factor is non-positive, 1.0 is returned (safe fallback).
//
// The Tobler speed used here treats the average slope of each activity
// (net elevation change / distance) as a single representative gradient.
// This is an intentional simplification — segment-level slopes are applied
// during route-time estimation in the routing package.
func (db *DB) GetUserSpeedFactor(ctx context.Context, userID string, sportType string) (float64, error) {
	var factor float64
	err := db.Pool.QueryRow(ctx, `
		SELECT COALESCE(AVG(
			(moving_time_seconds / 60.0) /
			NULLIF(distance_m / (6.0 * EXP(-3.5 * ABS(
				(total_elevation_gain - total_elevation_loss) / NULLIF(distance_m, 0) + 0.05
			)) * 1000.0 / 60.0), 0)
		), 1.0) AS speed_factor
		FROM (
			SELECT moving_time_seconds, distance_m, total_elevation_gain, total_elevation_loss
			FROM activities
			WHERE user_id = $1 AND sport_type = $2 AND moving_time_seconds > 600
			ORDER BY started_at DESC LIMIT 20
		) recent
	`, userID, sportType).Scan(&factor)
	if err != nil || factor <= 0 {
		return 1.0, nil
	}
	return factor, nil
}
