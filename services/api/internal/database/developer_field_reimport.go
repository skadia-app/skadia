package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// DeveloperFieldScalesIntegerSQL is a predicate over a developer_field_definitions
// row aliased "d": true when the definition is an integer field whose stored
// values the FIT importer scales (effective Scale <> 1 or Offset <> 0). NULL,
// 0 and 255 mean scale 1; NULL and 127 mean offset 0, mirroring
// fitimport.extractDevFieldValue.
const DeveloperFieldScalesIntegerSQL = `(d.fit_base_type IN (0, 1, 2, 10, 13, 131, 132, 133, 134, 139, 140, 142, 143, 144)
	AND ((d.scale IS NOT NULL AND d.scale NOT IN (0, 1, 255))
	     OR (d."offset" IS NOT NULL AND d."offset" NOT IN (0, 127))))`

// developerFieldReimportSettingKey stores in server_settings the start time
// (RFC 3339) of the last completed developer field re-import pass.
const developerFieldReimportSettingKey = "maintenance.developer_fields_reimport"

// DeveloperFieldReimportCandidate is an activity whose stored developer field
// values may differ from what a fresh import stores.
type DeveloperFieldReimportCandidate struct {
	ActivityID string
	UserID     string
}

// DeveloperFieldReimportFilter narrows the candidate search. The zero value
// searches every activity with one scan over the stream table; a user or a
// creation-time bound switches to per-activity lookups.
type DeveloperFieldReimportFilter struct {
	UserID       string     // only this user's activities
	CreatedSince *time.Time // only activities created at or after this time
}

// developerFieldReimportRowSQL selects stream rows "s" without the format
// marker whose developer fields a fresh import would store differently: a key
// that a scaled integer definition could have produced (its field name, or its
// field number for unnamed fields and imports that stored numeric keys), or a
// field promoted to a stream column whose column is still empty (older imports
// promoted only float values). $1 is the marker key, p.keys the scaled keys.
const developerFieldReimportRowSQL = `NOT s.developer_fields ? $1
	AND ((p.keys IS NOT NULL AND s.developer_fields ?| p.keys)
	     OR (s.developer_fields ? 'running_smoothness' AND s.running_smoothness_pct IS NULL)
	     OR (s.developer_fields ? 'glucose' AND s.glucose_mg_dl IS NULL)
	     OR (s.developer_fields ? 'radar_current' AND s.radar_vehicle_count IS NULL)
	     OR (s.developer_fields ? 'radar_total' AND s.radar_total_count IS NULL)
	     OR (s.developer_fields ? 'radar_ranges' AND s.radar_nearest_range_m IS NULL))`

const developerFieldPossiblyScaledKeysSQL = `possibly_scaled AS (
	SELECT array_agg(DISTINCT k.key) AS keys
	FROM developer_field_definitions d
	CROSS JOIN LATERAL (VALUES (NULLIF(d.field_name, '')), (d.field_definition_number::text)) AS k(key)
	WHERE k.key IS NOT NULL
	  AND ` + DeveloperFieldScalesIntegerSQL + `
)`

// ListDeveloperFieldReimportCandidates returns activities with stream rows
// matching developerFieldReimportRowSQL, ordered by user and activity so
// callers can process users in turn.
func (db *DB) ListDeveloperFieldReimportCandidates(ctx context.Context, filter DeveloperFieldReimportFilter) ([]DeveloperFieldReimportCandidate, error) {
	var query string
	args := []any{model.DeveloperFieldsFormatKey}
	if filter.UserID == "" && filter.CreatedSince == nil {
		// Full pass: one scan of the stream table.
		query = `WITH ` + developerFieldPossiblyScaledKeysSQL + `
			SELECT a.id::text, a.user_id::text
			FROM activities a
			WHERE a.id IN (
				SELECT s.activity_id
				FROM activity_streams s
				CROSS JOIN possibly_scaled p
				WHERE ` + developerFieldReimportRowSQL + `
			)
			ORDER BY a.user_id, a.id`
	} else {
		// Scoped pass: probe the streams of the selected activities only.
		args = append(args, filter.UserID, filter.CreatedSince)
		query = `WITH ` + developerFieldPossiblyScaledKeysSQL + `
			SELECT a.id::text, a.user_id::text
			FROM activities a
			CROSS JOIN possibly_scaled p
			WHERE ($2 = '' OR a.user_id = $2::uuid)
			  AND ($3::timestamptz IS NULL OR a.created_at >= $3::timestamptz)
			  AND EXISTS (
				SELECT 1 FROM activity_streams s
				WHERE s.activity_id = a.id
				  AND ` + developerFieldReimportRowSQL + `
			)
			ORDER BY a.user_id, a.id`
	}
	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list developer field reimport candidates: %w", err)
	}
	defer rows.Close()
	var out []DeveloperFieldReimportCandidate
	for rows.Next() {
		var c DeveloperFieldReimportCandidate
		if err := rows.Scan(&c.ActivityID, &c.UserID); err != nil {
			return nil, fmt.Errorf("scan developer field reimport candidate: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeveloperFieldReimportCompletedAt returns the start time of the last
// completed developer field re-import pass, or nil when none completed.
func (db *DB) DeveloperFieldReimportCompletedAt(ctx context.Context) (*time.Time, error) {
	var value string
	err := db.Pool.QueryRow(ctx,
		`SELECT value FROM server_settings WHERE key = $1`, developerFieldReimportSettingKey).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read developer field reimport state: %w", err)
	}
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return nil, fmt.Errorf("parse developer field reimport state %q: %w", value, err)
	}
	return &t, nil
}

// MarkDeveloperFieldReimportCompleted records passStart as the start time of
// the last completed developer field re-import pass.
func (db *DB) MarkDeveloperFieldReimportCompleted(ctx context.Context, passStart time.Time) error {
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO server_settings (key, value, encrypted, updated_at)
		VALUES ($1, $2, false, now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`,
		developerFieldReimportSettingKey, passStart.UTC().Format(time.RFC3339Nano)); err != nil {
		return fmt.Errorf("record developer field reimport state: %w", err)
	}
	return nil
}
