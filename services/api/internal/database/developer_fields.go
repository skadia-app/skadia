package database

import (
	"context"
	"fmt"
	"maps"
	"math"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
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
	maps.Copy(stored, fields)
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

// GetOwnedActivityDeveloperFields resolves only keys stored on the requested
// activity, in the same account-bound snapshot as its ownership check.
func (db *DB) GetOwnedActivityDeveloperFields(ctx context.Context, userID, activityID string) ([]DeveloperFieldInfo, error) {
	result := []DeveloperFieldInfo{}
	err := db.withOwnedActivityMeasurementTx(ctx, userID, activityID, "self", func(tx pgx.Tx, _ string) error {
		rows, err := tx.Query(ctx, `SELECT field_key, field_name, units, app_id
            FROM public.skadia_activity_measurement_fields ORDER BY field_key`)
		if err != nil {
			return fmt.Errorf("get developer fields for activity: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var info DeveloperFieldInfo
			if err := rows.Scan(&info.FieldKey, &info.FieldName, &info.Units, &info.AppID); err != nil {
				return fmt.Errorf("scan developer fields for activity: %w", err)
			}
			result = append(result, info)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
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

	br := db.Pool.SendBatch(dbaccount.System(ctx, dbaccount.Common), batch)
	defer br.Close()

	for range defs {
		if _, err := br.Exec(); err != nil {
			return fmt.Errorf("upsert developer field def: %w", err)
		}
	}
	return nil
}
