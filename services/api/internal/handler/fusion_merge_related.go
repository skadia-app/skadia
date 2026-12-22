package handler

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// Only these identifiers can appear in the generated staging queries.
var allowedRelatedTables = map[string]struct{}{
	"activity_photos":           {},
	"activity_geo_tags":         {},
	"activity_privacy_sections": {},
	"activity_tag_removals":     {},
	"activity_gear_removals":    {},
	"activity_developer_apps":   {},
	"best_effort_exclusions":    {},
}

// Copy related rows after the merged activity exists. The caller rolls back
// the whole merge if any table fails, including the photo reassignment.
func copyRelatedTablesUnion(ctx context.Context, tx database.Querier, mergedID string, sources []string, metadataSourceID string, userID string) error {
	// Defensive: mergedID is used in SQL identifier construction (TEMP TABLE names).
	// Validate it is a well-formed UUID before any formatting to prevent SQL injection
	// if the call path ever changes to accept external input.
	if _, err := uuid.Parse(mergedID); err != nil {
		return fmt.Errorf("copyRelatedTablesUnion: mergedID not a valid UUID: %w", err)
	}

	// Photo hashes are unique per user. Move the owner's rows, keeping the
	// original activity across nested merges so revert can restore each photo.
	if _, err := tx.Exec(ctx,
		`UPDATE activity_photos
		 SET activity_id = $1,
		     source_activity_id = COALESCE(source_activity_id, activity_id)
		 WHERE activity_id = ANY($2) AND user_id = $3`,
		mergedID, sources, userID,
	); err != nil {
		return fmt.Errorf("activity_photos reassign: %w", err)
	}
	if err := copyRelatedTableUnion(ctx, tx, mergedID, sources, "activity_geo_tags",
		`ON CONFLICT (activity_id, osm_type, osm_id) WHERE osm_id IS NOT NULL DO NOTHING`); err != nil {
		return fmt.Errorf("activity_geo_tags: %w", err)
	}
	if err := copyRelatedTableUnion(ctx, tx, mergedID, sources, "activity_privacy_sections",
		``); err != nil {
		return fmt.Errorf("activity_privacy_sections: %w", err)
	}
	if err := copyRelatedTableUnion(ctx, tx, mergedID, sources, "activity_tag_removals",
		`ON CONFLICT (activity_id, tag_id) DO NOTHING`); err != nil {
		return fmt.Errorf("activity_tag_removals: %w", err)
	}
	if err := copyRelatedTableUnion(ctx, tx, mergedID, sources, "activity_gear_removals",
		`ON CONFLICT (activity_id, gear_id) DO NOTHING`); err != nil {
		return fmt.Errorf("activity_gear_removals: %w", err)
	}
	if err := database.DropAssignedGearRemovalsTx(ctx, tx, userID, mergedID, ""); err != nil {
		return err
	}

	// Metadata-source-wins tables: seed from metadataSource first, then union remainder.
	// The first INSERT claims all rows that might conflict; subsequent union INSERT DO NOTHINGs.
	if err := copyRelatedTableSingle(ctx, tx, mergedID, metadataSourceID, "activity_developer_apps",
		`ON CONFLICT (activity_id, application_id) DO NOTHING`); err != nil {
		return fmt.Errorf("activity_developer_apps (metadata-source seed): %w", err)
	}
	if err := copyRelatedTableUnion(ctx, tx, mergedID, sources, "activity_developer_apps",
		`ON CONFLICT (activity_id, application_id) DO NOTHING`); err != nil {
		return fmt.Errorf("activity_developer_apps (union fallback): %w", err)
	}

	// best_effort_exclusions: metadata-source-wins only — user explicitly excluded an effort
	// from that source; don't blindly import exclusions from other sources.
	if err := copyRelatedTableSingle(ctx, tx, mergedID, metadataSourceID, "best_effort_exclusions",
		`ON CONFLICT DO NOTHING`); err != nil {
		return fmt.Errorf("best_effort_exclusions: %w", err)
	}

	return nil
}

// Use separate staging tables for the metadata seed and the union. Both
// can run for the same table in one transaction.
func copyRelatedTableUnion(ctx context.Context, tx database.Querier, mergedID string, sources []string, tableName string, onConflictClause string) error {
	if _, ok := allowedRelatedTables[tableName]; !ok {
		return fmt.Errorf("copyRelatedTableUnion: table %q not in allow-list", tableName)
	}
	tempName := fmt.Sprintf("tmp_merge_%s_%s", tableName, strings.ReplaceAll(mergedID, "-", ""))

	if err := createFusionRelatedTemp(ctx, tx, tempName, tableName); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`INSERT INTO %s SELECT * FROM %s WHERE activity_id = ANY($1)`,
		tempName, tableName,
	), sources); err != nil {
		return fmt.Errorf("copy sources to %s: %w", tempName, err)
	}

	if err := rewriteFusionRelatedIDs(ctx, tx, tempName, tableName, mergedID); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`INSERT INTO %s SELECT * FROM %s %s`, tableName, tempName, onConflictClause,
	)); err != nil {
		return fmt.Errorf("insert %s from temp: %w", tableName, err)
	}
	return nil
}

// copyRelatedTableSingle is the single-source variant of copyRelatedTableUnion.
// Used for metadata-source-wins tables where only one source's rows should seed the merged activity.
func copyRelatedTableSingle(ctx context.Context, tx database.Querier, mergedID string, sourceID string, tableName string, onConflictClause string) error {
	if _, err := uuid.Parse(mergedID); err != nil {
		return fmt.Errorf("copyRelatedTableSingle: mergedID not a valid UUID: %w", err)
	}
	if _, err := uuid.Parse(sourceID); err != nil {
		return fmt.Errorf("copyRelatedTableSingle: sourceID not a valid UUID: %w", err)
	}
	if _, ok := allowedRelatedTables[tableName]; !ok {
		return fmt.Errorf("copyRelatedTableSingle: table %q not in allow-list", tableName)
	}
	tempName := fmt.Sprintf("tmp_single_%s_%s", tableName, strings.ReplaceAll(mergedID, "-", ""))

	if err := createFusionRelatedTemp(ctx, tx, tempName, tableName); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`INSERT INTO %s SELECT * FROM %s WHERE activity_id = $1`,
		tempName, tableName,
	), sourceID); err != nil {
		return fmt.Errorf("copy source to %s: %w", tempName, err)
	}

	if err := rewriteFusionRelatedIDs(ctx, tx, tempName, tableName, mergedID); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`INSERT INTO %s SELECT * FROM %s %s`, tableName, tempName, onConflictClause,
	)); err != nil {
		return fmt.Errorf("insert %s from temp (single): %w", tableName, err)
	}
	return nil
}

// LIKE keeps the full column set, including columns added after the copy
// code was written. Both callers use the allow-list before constructing SQL.
func createFusionRelatedTemp(ctx context.Context, tx database.Querier, tempName, tableName string) error {
	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`CREATE TEMP TABLE %s (LIKE %s INCLUDING DEFAULTS INCLUDING CONSTRAINTS INCLUDING GENERATED) ON COMMIT DROP`,
		tempName, tableName,
	)); err != nil {
		return fmt.Errorf("create temp %s: %w", tempName, err)
	}
	return nil
}

func rewriteFusionRelatedIDs(ctx context.Context, tx database.Querier, tempName, tableName, mergedID string) error {
	if relatedTableHasOwnUUIDPK(tableName) {
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			`UPDATE %s SET activity_id = $1, id = gen_random_uuid()`, tempName),
			mergedID); err != nil {
			return fmt.Errorf("rewrite activity_id+id on %s: %w", tempName, err)
		}
	} else {
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			`UPDATE %s SET activity_id = $1`, tempName),
			mergedID); err != nil {
			return fmt.Errorf("rewrite activity_id on %s: %w", tempName, err)
		}
	}
	return nil
}

// relatedTableHasOwnUUIDPK returns true when a related table has a standalone
// UUID `id` column that must be re-rolled during the TEMP-pattern INSERT to prevent
// PK or unique-constraint collisions on the target table.
//
// Tables with compound PKs (activity_id, other_col) and NO separate id column
// return false — activity_id rewrite alone suffices.
func relatedTableHasOwnUUIDPK(table string) bool {
	switch table {
	case "activity_photos":
		return true // PK: id UUID
	case "activity_geo_tags":
		return true // PK: id UUID
	case "activity_privacy_sections":
		return true // PK: id UUID
	case "activity_developer_apps":
		return true // id UUID (unique idx), PK (activity_id, application_id)
	default:
		return false // compound PK, no standalone id
	}
}
