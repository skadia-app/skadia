package dataimport

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// findByNaturalKey queries for an existing row matching the natural key
// (spec.NaturalKey columns plus the user column) and returns its ID.
// Returns ("", false, nil) when no natural key is defined, when the user
// column is absent ("none"), or when any natural-key value in row is nil.
// devices use a dedicated lookup (findDeviceByNaturalKey) because their
// identity is not plain column equality.
func findByNaturalKey(ctx context.Context, tx pgx.Tx, spec tableSpec, userID string, row map[string]any) (string, bool, error) {
	if spec.Name == "devices" {
		return findDeviceByNaturalKey(ctx, tx, userID, row)
	}
	if len(spec.NaturalKey) == 0 {
		return "", false, nil
	}

	userCol := getUserCol(spec)
	if userCol == "" {
		return "", false, nil
	}

	// Collect args: $1 = userID, $2...$N = natural-key values.
	args := make([]any, 0, 1+len(spec.NaturalKey))
	args = append(args, userID)

	conditions := make([]string, 0, 1+len(spec.NaturalKey))
	conditions = append(conditions, fmt.Sprintf("%s = $1", pgx.Identifier{userCol}.Sanitize()))

	for i, col := range spec.NaturalKey {
		val, ok := row[col]
		if !ok || val == nil {
			// NULL natural-key value — cannot reliably match.
			return "", false, nil
		}
		conditions = append(conditions, fmt.Sprintf("%s = $%d", pgx.Identifier{col}.Sanitize(), i+2))
		args = append(args, val)
	}

	query := fmt.Sprintf(
		"SELECT id FROM %s WHERE %s LIMIT 1",
		pgx.Identifier{spec.Name}.Sanitize(),
		strings.Join(conditions, " AND "),
	)

	var existingID string
	err := tx.QueryRow(ctx, query, args...).Scan(&existingID)
	if err == pgx.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("findByNaturalKey %s: %w", spec.Name, err)
	}

	return existingID, true, nil
}

// findDeviceByNaturalKey returns the target user's device that an exported
// device row would collide with on one of the per-user unique indexes. The
// lookup mirrors those indexes and the device lookup in
// (*database.DB).UpsertHWDevice, so the import merges into the same device
// that a file upload of that device would update:
//
//   - serial_number set: idx_devices_serial, (user_id, type,
//     skadia_device_manufacturer_family(manufacturer_id), serial_number)
//   - else ant_device_number set: idx_devices_ant, (user_id, type,
//     manufacturer_id, ant_device_number)
//   - else: idx_devices_name, (user_id, type, COALESCE(manufacturer_id, 0),
//     product_name)
//
// A NULL in a compared column never matches, as in the unique indexes, where
// such rows cannot conflict either.
func findDeviceByNaturalKey(ctx context.Context, tx pgx.Tx, userID string, row map[string]any) (string, bool, error) {
	var (
		query string
		args  []any
	)
	switch {
	case row["serial_number"] != nil:
		query = `SELECT id FROM devices
			 WHERE user_id = $1 AND type = $2 AND serial_number = $3::bigint
			   AND skadia_device_manufacturer_family(manufacturer_id) = skadia_device_manufacturer_family($4::integer)
			 LIMIT 1`
		args = []any{userID, row["type"], row["serial_number"], row["manufacturer_id"]}
	case row["ant_device_number"] != nil:
		query = `SELECT id FROM devices
			 WHERE user_id = $1 AND type = $2 AND manufacturer_id = $3::integer
			   AND ant_device_number = $4::integer AND serial_number IS NULL
			 LIMIT 1`
		args = []any{userID, row["type"], row["manufacturer_id"], row["ant_device_number"]}
	default:
		query = `SELECT id FROM devices
			 WHERE user_id = $1 AND type = $2
			   AND COALESCE(manufacturer_id, 0) = COALESCE($3::integer, 0)
			   AND product_name = $4::text
			   AND serial_number IS NULL AND ant_device_number IS NULL
			 LIMIT 1`
		args = []any{userID, row["type"], row["manufacturer_id"], row["product_name"]}
	}

	var existingID string
	err := tx.QueryRow(ctx, query, args...).Scan(&existingID)
	if err == pgx.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("findDeviceByNaturalKey: %w", err)
	}
	return existingID, true, nil
}

// deleteForReplace removes all rows belonging to userID from the table
// described by spec. Returns an error if the table has no user column.
func deleteForReplace(ctx context.Context, tx pgx.Tx, spec tableSpec, userID string) error {
	userCol := getUserCol(spec)
	if userCol == "" {
		return fmt.Errorf("deleteForReplace: table %q has no user column", spec.Name)
	}

	query := fmt.Sprintf(
		"DELETE FROM %s WHERE %s = $1",
		pgx.Identifier{spec.Name}.Sanitize(),
		pgx.Identifier{userCol}.Sanitize(),
	)

	_, err := tx.Exec(ctx, query, userID)
	if err != nil {
		return fmt.Errorf("deleteForReplace %s: %w", spec.Name, err)
	}

	return nil
}

// fkTargetExists verifies that the external FK target referenced by row
// exists in its parent table. Tables that are not explicitly handled default
// to (true, nil), meaning the row is assumed importable.
func fkTargetExists(ctx context.Context, tx pgx.Tx, spec tableSpec, row map[string]any) (bool, error) {
	switch spec.Name {
	case "segment_favorites":
		var exists bool
		err := tx.QueryRow(ctx,
			"SELECT EXISTS(SELECT 1 FROM segments WHERE id = $1)",
			row["segment_id"],
		).Scan(&exists)
		if err != nil {
			return false, fmt.Errorf("fkTargetExists segment_favorites: %w", err)
		}
		return exists, nil

	case "target_collection_members":
		var collectionExists bool
		if err := tx.QueryRow(ctx,
			"SELECT EXISTS(SELECT 1 FROM target_collections WHERE id = $1)",
			row["collection_id"],
		).Scan(&collectionExists); err != nil {
			return false, fmt.Errorf("fkTargetExists target_collection_members collection: %w", err)
		}
		if !collectionExists {
			return false, nil
		}
		memberKind, _ := stringVal(row["member_kind"])
		if memberKind == "external_ref" {
			memberRef, _ := stringVal(row["member_ref"])
			return strings.TrimSpace(memberRef) != "", nil
		}
		memberID, ok := stringVal(row["member_id"])
		if !ok || strings.TrimSpace(memberID) == "" {
			return false, nil
		}
		var table string
		switch memberKind {
		case "course":
			table = "segments"
		case "place":
			table = "target_places"
		case "region":
			table = "target_regions"
		case "collection":
			table = "target_collections"
		case "privacy_zone":
			table = "user_privacy_zones"
		case "tag_zone":
			table = "tag_zones"
		default:
			return false, nil
		}
		var exists bool
		err := tx.QueryRow(ctx,
			fmt.Sprintf("SELECT EXISTS(SELECT 1 FROM %s WHERE id = $1)", pgx.Identifier{table}.Sanitize()),
			memberID,
		).Scan(&exists)
		if err != nil {
			return false, fmt.Errorf("fkTargetExists target_collection_members member: %w", err)
		}
		return exists, nil

	case "target_activity_observations", "target_reports", "target_user_content":
		exists, err := overlaySubjectTargetExists(ctx, tx, row)
		if err != nil || !exists {
			return exists, err
		}
		if exists, err := optionalUUIDTargetExists(ctx, tx, "segment_versions", "target_version_id", row); err != nil || !exists {
			return exists, err
		}
		switch spec.Name {
		case "target_activity_observations", "target_user_content":
			if exists, err := optionalUUIDTargetExists(ctx, tx, "activities", "activity_id", row); err != nil || !exists {
				return exists, err
			}
		case "target_reports":
			if exists, err := optionalUUIDTargetExists(ctx, tx, "activities", "source_activity_id", row); err != nil || !exists {
				return exists, err
			}
		}
		return true, nil

	default:
		return false, fmt.Errorf("fkTargetExists: unhandled cmSkipWarn table %q — add an explicit case", spec.Name)
	}
}

func overlaySubjectTargetExists(ctx context.Context, tx pgx.Tx, row map[string]any) (bool, error) {
	subjectKind, _ := stringVal(row["overlay_subject_kind"])
	subjectID, ok := stringVal(row["subject_id"])
	if !ok || strings.TrimSpace(subjectID) == "" {
		return false, nil
	}
	var table string
	switch strings.TrimSpace(subjectKind) {
	case "course":
		table = "segments"
	case "place":
		table = "target_places"
	case "region":
		table = "target_regions"
	case "collection":
		table = "target_collections"
	default:
		return false, nil
	}
	var exists bool
	if err := tx.QueryRow(ctx,
		fmt.Sprintf("SELECT EXISTS(SELECT 1 FROM %s WHERE id = $1)", pgx.Identifier{table}.Sanitize()),
		subjectID,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("fkTargetExists overlay subject: %w", err)
	}
	return exists, nil
}

func optionalUUIDTargetExists(ctx context.Context, tx pgx.Tx, table, column string, row map[string]any) (bool, error) {
	id, ok := stringVal(row[column])
	if !ok || strings.TrimSpace(id) == "" {
		return true, nil
	}
	var exists bool
	if err := tx.QueryRow(ctx,
		fmt.Sprintf("SELECT EXISTS(SELECT 1 FROM %s WHERE id = $1)", pgx.Identifier{table}.Sanitize()),
		id,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("fkTargetExists %s.%s: %w", table, column, err)
	}
	return exists, nil
}
