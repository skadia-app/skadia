package geodata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ---------------------------------------------------------------------------
// Areas: reading
// ---------------------------------------------------------------------------

const areaCols = `a.id, a.kind, a.label, a.min_lon, a.min_lat, a.max_lon, a.max_lat, a.features, a.categories,
	a.source_ids, a.auto_update, a.desired_rev, a.applied_rev, a.refresh_requested_at, a.requested_ops,
	a.manual_requested_at, a.manual_ignore_disk, a.attempt, a.osm_generation, a.enriched_generation,
	a.osm_source_timestamp, a.osm_imported_sources, a.derived_generation, a.working_job_id::text,
	a.working_step, a.next_attempt_at, a.last_error, a.last_run_stats - 'osm_read', a.last_run_stats->'osm_read',
	CASE WHEN a.last_run_stats #>> '{osm_read,reading_memory}' = 'true' THEN
	    COALESCE((SELECT ` + lostImportWorker + ` FROM background_jobs j
	               WHERE j.id = (a.last_run_stats #>> '{osm_read,job_id}')::uuid), true)
	ELSE false END, a.offline_max_zoom,
	a.offline_refresh_requested_at, a.created_at, a.updated_at`

func scanArea(row pgx.Row) (Area, error) {
	var (
		a                                                Area
		features, ops                                    []string
		attempt, imported, derived, lastErr, stats, read []byte
		lostRead                                         bool
	)
	err := row.Scan(&a.ID, &a.Kind, &a.Label, &a.BBox.MinLon, &a.BBox.MinLat, &a.BBox.MaxLon, &a.BBox.MaxLat,
		&features, &a.Categories, &a.SourceIDs, &a.AutoUpdate, &a.DesiredRev, &a.AppliedRev,
		&a.RefreshRequestedAt, &ops, &a.ManualRequestedAt, &a.ManualIgnoreDisk, &attempt,
		&a.OSMGeneration, &a.EnrichedGeneration, &a.OSMSourceTimestamp, &imported, &derived,
		&a.WorkingJobID, &a.WorkingStep, &a.NextAttemptAt, &lastErr, &stats, &read, &lostRead, &a.OfflineMaxZoom,
		&a.OfflineRefreshRequestedAt, &a.CreatedAt, &a.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Area{}, ErrNotFound
	}
	if err != nil {
		return Area{}, err
	}
	for _, f := range features {
		a.Features = append(a.Features, Feature(f))
	}
	for _, op := range ops {
		a.RequestedOps = append(a.RequestedOps, Op(op))
	}
	if err := unmarshalJSON(attempt, &a.Attempt); err != nil {
		return Area{}, fmt.Errorf("area %s attempt: %w", a.ID, err)
	}
	if err := unmarshalJSON(imported, &a.OSMImportedSources); err != nil {
		return Area{}, fmt.Errorf("area %s osm_imported_sources: %w", a.ID, err)
	}
	if err := unmarshalJSON(derived, &a.DerivedGeneration); err != nil {
		return Area{}, fmt.Errorf("area %s derived_generation: %w", a.ID, err)
	}
	if len(lastErr) > 0 && string(lastErr) != "null" {
		a.LastError = &ErrorInfo{}
		if err := json.Unmarshal(lastErr, a.LastError); err != nil {
			return Area{}, fmt.Errorf("area %s last_error: %w", a.ID, err)
		}
	}
	if err := unmarshalJSON(stats, &a.LastRunStats); err != nil {
		return Area{}, fmt.Errorf("area %s last_run_stats: %w", a.ID, err)
	}
	if err := unmarshalJSON(read, &a.Import); err != nil {
		return Area{}, fmt.Errorf("area %s import read: %w", a.ID, err)
	}
	a.Import.resolve(a.OSMGeneration, lostRead)
	if a.Categories == nil {
		a.Categories = []string{}
	}
	if a.SourceIDs == nil {
		a.SourceIDs = []string{}
	}
	return a, nil
}

func unmarshalJSON(raw []byte, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return json.Unmarshal(raw, v)
}

// GetArea returns one area; ErrNotFound when it does not exist.
func GetArea(ctx context.Context, q Querier, id string) (Area, error) {
	return scanArea(q.QueryRow(ctx, `SELECT `+areaCols+` FROM geo_areas a WHERE a.id = $1`, id))
}

// GetAreaForUpdate returns one area and locks its row until the end of the
// transaction q belongs to.
func GetAreaForUpdate(ctx context.Context, q Querier, id string) (Area, error) {
	return scanArea(q.QueryRow(ctx, `SELECT `+areaCols+` FROM geo_areas a WHERE a.id = $1 FOR UPDATE`, id))
}

// ListAreas returns every area ordered by id.
func ListAreas(ctx context.Context, q Querier) ([]Area, error) {
	rows, err := q.Query(ctx, `SELECT `+areaCols+` FROM geo_areas a ORDER BY a.id`)
	if err != nil {
		return nil, fmt.Errorf("list areas: %w", err)
	}
	defer rows.Close()
	var out []Area
	for rows.Next() {
		a, err := scanArea(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AreaWorking reports whether a running job is applying the area
// (working_job_id names a background job that is still running).
func AreaWorking(ctx context.Context, q Querier, a Area) (bool, error) {
	if a.WorkingJobID == nil {
		return false, nil
	}
	var running bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM background_jobs WHERE id = $1::uuid AND status = 'running')`,
		*a.WorkingJobID).Scan(&running)
	if err != nil {
		return false, fmt.Errorf("check working job of area %s: %w", a.ID, err)
	}
	return running, nil
}

// ---------------------------------------------------------------------------
// Areas: writing
// ---------------------------------------------------------------------------

func marshalJSON(v any, empty string) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if string(b) == "null" {
		return []byte(empty), nil
	}
	return b, nil
}

func opStrings(ops []Op) []string {
	out := make([]string, len(ops))
	for i, op := range ops {
		out[i] = string(op)
	}
	return out
}

// InsertAreaRow inserts a complete area row as given (adoption and tests).
// It validates the id, kind, label, bbox, features and the offline detail
// (set exactly with offline_map); it does not set the manual marker or touch
// geo_sources. CreatedAt and UpdatedAt are set by the database.
// ErrAreaExists when the id is taken.
func InsertAreaRow(ctx context.Context, q Querier, a Area) error {
	if !ValidID(a.ID) {
		return fmt.Errorf("%w: id %q", ErrInvalidArea, a.ID)
	}
	if a.Kind != AreaKindCatalog && a.Kind != AreaKindBBox {
		return fmt.Errorf("%w: kind %q", ErrInvalidArea, a.Kind)
	}
	// Rectangle ids and catalogue ids are disjoint (their files share the
	// OSM data directory and the name pattern).
	if (a.Kind == AreaKindBBox) != strings.HasPrefix(a.ID, RectangleIDPrefix) {
		return fmt.Errorf("%w: id %q does not fit kind %s", ErrInvalidArea, a.ID, a.Kind)
	}
	if err := validLabel(a.Label); err != nil {
		return err
	}
	if err := a.BBox.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidArea, err)
	}
	if err := CheckRequirements(a.Features); err != nil {
		return err
	}
	if err := checkOfflineDetail(a.OfflineMaxZoom); err != nil {
		return err
	}
	if a.HasFeature(FeatureOfflineMap) != (a.OfflineMaxZoom != nil) {
		if a.OfflineMaxZoom != nil {
			return errOfflineDetailWithoutFeature()
		}
		return fmt.Errorf("%w: area %s has offline_map without a detail", ErrInvalidArea, a.ID)
	}
	attempt, err := marshalJSON(a.Attempt, "{}")
	if err != nil {
		return err
	}
	imported, err := marshalJSON(a.OSMImportedSources, "{}")
	if err != nil {
		return err
	}
	derived, err := marshalJSON(a.DerivedGeneration, "{}")
	if err != nil {
		return err
	}
	stats, err := marshalJSON(a.LastRunStats, "{}")
	if err != nil {
		return err
	}
	var lastErr []byte
	if a.LastError != nil {
		if lastErr, err = json.Marshal(a.LastError); err != nil {
			return err
		}
	}
	categories := a.Categories
	if categories == nil {
		categories = []string{}
	}
	sourceIDs := a.SourceIDs
	if sourceIDs == nil {
		sourceIDs = []string{}
	}
	tag, err := q.Exec(ctx, `
		INSERT INTO geo_areas (id, kind, label, min_lon, min_lat, max_lon, max_lat, features, categories,
		                       source_ids, auto_update, desired_rev, applied_rev, refresh_requested_at,
		                       requested_ops, manual_requested_at, manual_ignore_disk, attempt,
		                       osm_generation, enriched_generation, osm_source_timestamp,
		                       osm_imported_sources, derived_generation, working_job_id, working_step,
		                       next_attempt_at, last_error, last_run_stats, offline_max_zoom,
		                       offline_refresh_requested_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18,
		        $19, $20, $21, $22, $23, $24::uuid, $25, $26, $27, $28, $29, $30)
		ON CONFLICT (id) DO NOTHING`,
		a.ID, a.Kind, strings.TrimSpace(a.Label), a.BBox.MinLon, a.BBox.MinLat, a.BBox.MaxLon, a.BBox.MaxLat,
		FeatureStrings(SortFeatures(a.Features)), categories, sourceIDs, a.AutoUpdate, a.DesiredRev, a.AppliedRev,
		a.RefreshRequestedAt, opStrings(SortOps(a.RequestedOps)), a.ManualRequestedAt, a.ManualIgnoreDisk, attempt,
		a.OSMGeneration, a.EnrichedGeneration, a.OSMSourceTimestamp, imported, derived, a.WorkingJobID,
		a.WorkingStep, a.NextAttemptAt, lastErr, stats, a.OfflineMaxZoom, a.OfflineRefreshRequestedAt)
	if err != nil {
		return fmt.Errorf("insert area %s: %w", a.ID, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrAreaExists
	}
	return nil
}

// BumpRevision increments desired_rev of an area and returns the new
// value. Low-level: callers that act for an admin use the Request*
// functions, which also set the manual marker.
func BumpRevision(ctx context.Context, q Querier, id string) (int64, error) {
	var rev int64
	err := q.QueryRow(ctx, `UPDATE geo_areas SET desired_rev = desired_rev + 1, updated_at = now()
		WHERE id = $1 RETURNING desired_rev`, id).Scan(&rev)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("bump revision of area %s: %w", id, err)
	}
	return rev, nil
}

// AddOps adds ops to requested_ops (kept sorted, without repeats) without
// touching the revision or the manual marker. Low-level, see BumpRevision.
func AddOps(ctx context.Context, q Querier, id string, ops ...Op) error {
	for _, op := range ops {
		if !slices.Contains(AllOps, op) {
			return fmt.Errorf("%w: op %q", ErrInvalidArea, op)
		}
	}
	tag, err := q.Exec(ctx, `
		UPDATE geo_areas a
		   SET requested_ops = ARRAY(SELECT o FROM unnest($2::text[]) WITH ORDINALITY AS t(o, n)
		                              WHERE o = ANY(a.requested_ops || $3::text[]) ORDER BY n),
		       updated_at = now()
		 WHERE a.id = $1`, id, opStrings(AllOps), opStrings(ops))
	if err != nil {
		return fmt.Errorf("add ops to area %s: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
