package database

import (
	"context"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// storedDeveloperFields returns the developer_fields JSONB value to persist
// for a stream point. A non-zero format version is written as the format
// marker; the caller's map is never modified.
func storedDeveloperFields(fields map[string]any, format int) map[string]any {
	if len(fields) == 0 {
		return nil
	}
	if format == 0 {
		return fields
	}
	stored := make(map[string]any, len(fields)+1)
	for k, v := range fields {
		stored[k] = v
	}
	stored[model.DeveloperFieldsFormatKey] = format
	return stored
}

// splitStoredDeveloperFields removes the format marker from a freshly scanned
// developer_fields value and returns its format version unchanged (0 without
// marker), so a rewrite stores the same version again. A marker that is not a
// positive whole number is treated as legacy.
func splitStoredDeveloperFields(stored map[string]any) (map[string]any, int) {
	marker, ok := stored[model.DeveloperFieldsFormatKey]
	if !ok {
		return stored, 0
	}
	delete(stored, model.DeveloperFieldsFormatKey)
	if len(stored) == 0 {
		stored = nil
	}
	// JSON numbers decode as float64.
	version, isNumber := marker.(float64)
	if !isNumber || version < 1 || version != math.Trunc(version) || version > math.MaxInt32 {
		return stored, 0
	}
	return stored, int(version)
}

// DeveloperFieldInfo describes a single developer field key present in an activity's streams.
type DeveloperFieldInfo struct {
	FieldKey  string `json:"field_key"`
	FieldName string `json:"field_name,omitempty"` // human-readable display name
	Units     string `json:"units,omitempty"`
	AppID     string `json:"app_id,omitempty"`
}

// GetDeveloperFieldsForActivity returns the distinct developer field keys
// actually present in the streams of the given activity, enriched with
// metadata (units, app name) from developer_field_definitions where possible.
//
// Streams may use either named keys ("Power") written by the current parser
// or legacy numeric keys ("0") from pre-Phase-3c imports. Both formats are
// resolved to a human-readable field_name via the definition lookup.
//
// The stream rows are bounded by the stored stream time range when that is
// valid (loadActivityStreamRows).
func (db *DB) GetDeveloperFieldsForActivity(ctx context.Context, activityID string) ([]DeveloperFieldInfo, error) {
	return getDeveloperFieldsForActivity(ctx, db.Pool, activityID)
}

func getDeveloperFieldsForActivity(ctx context.Context, q Querier, activityID string) ([]DeveloperFieldInfo, error) {
	var result []DeveloperFieldInfo
	err := loadActivityStreamRows(ctx, q, activityID, `
		WITH stream_keys AS (
			SELECT DISTINCT jsonb_object_keys(developer_fields) AS field_key
			FROM (
				-- Drop the stored format marker; it is not a developer field.
				SELECT developer_fields - $2::text AS developer_fields
				FROM activity_streams
				WHERE activity_id = $1
				  AND developer_fields IS NOT NULL`, `
				-- The first rows in time: the same key set on every call.
				ORDER BY time
				LIMIT 5000
			) sub
		),
		-- For legacy numeric keys: find the app that covers the most stream keys.
		-- This resolves ambiguity when multiple apps share the same field_definition_number.
		-- NULL application_id entries are excluded (no useful metadata).
		-- developer_field_definitions is a global lookup table (not per-activity).
		-- Activity-specific context comes from stream_keys above.
		-- We pick the app whose field_definition_numbers best cover THIS activity's keys.
		best_app AS (
			SELECT dfd.application_id, dfd.developer_data_index
			FROM stream_keys sk
			JOIN developer_field_definitions dfd
				ON sk.field_key ~ '^\d+$'
				AND dfd.field_definition_number = sk.field_key::smallint
				AND dfd.application_id IS NOT NULL
			GROUP BY dfd.application_id, dfd.developer_data_index
			ORDER BY COUNT(*) DESC
			LIMIT 1
		)
		SELECT DISTINCT ON (sk.field_key)
			sk.field_key,
			COALESCE(dfd.field_name, sk.field_key) AS field_name,
			COALESCE(dfd.units, '') AS units,
			COALESCE(encode(dfd.application_id, 'hex'), '') AS app_id
		FROM stream_keys sk
		LEFT JOIN developer_field_definitions dfd ON (
			-- Named keys (new format): direct match on field_name
			dfd.field_name = sk.field_key
			OR (
				-- Numeric keys (legacy format): match via best app's field_definition_number
				sk.field_key ~ '^\d+$'
				AND dfd.field_definition_number = sk.field_key::smallint
				AND dfd.application_id IS NOT NULL
				AND EXISTS (
					SELECT 1 FROM best_app ba
					WHERE ba.application_id = dfd.application_id
					  AND ba.developer_data_index = dfd.developer_data_index
				)
			)
		)
		ORDER BY sk.field_key, dfd.units DESC NULLS LAST
	`, []any{model.DeveloperFieldsFormatKey}, nil, func() { result = nil },
		func(rows pgx.Rows) error {
			var info DeveloperFieldInfo
			if err := rows.Scan(&info.FieldKey, &info.FieldName, &info.Units, &info.AppID); err != nil {
				return err
			}
			result = append(result, info)
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("get developer fields for activity: %w", err)
	}
	return result, nil
}

func (db *DB) UpsertDeveloperFieldDefs(ctx context.Context, defs []model.DeveloperFieldDef) error {
	if len(defs) == 0 {
		return nil
	}

	batch := &pgx.Batch{}
	for _, d := range defs {
		batch.Queue(`
			INSERT INTO developer_field_definitions (
				application_id, developer_data_index, field_definition_number,
				field_name, units, native_mesg_num, native_field_num,
				fit_base_type, scale, "offset"
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (application_id, developer_data_index, field_definition_number) DO NOTHING`,
			d.ApplicationID, d.DeveloperDataIndex, d.FieldDefinitionNumber,
			d.FieldName, d.Units, d.NativeMesgNum, d.NativeFieldNum,
			d.FitBaseType, d.Scale, d.Offset,
		)
	}

	br := db.Pool.SendBatch(ctx, batch)
	defer br.Close()

	for range defs {
		if _, err := br.Exec(); err != nil {
			return fmt.Errorf("upsert developer field def: %w", err)
		}
	}
	return nil
}
