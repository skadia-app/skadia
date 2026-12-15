package dataimport

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Migration 000442 made activity_tags authoritative for rule conditions.
const legacyTagMembershipsMaxMigration = 441

// Run after importing both explicit assignments and removals, before the
// recount and conversion of legacy rule conditions. The caller holds the
// lifecycle lock and passes only the activities committed by this import.
func restoreLegacyTagMembershipsTx(ctx context.Context, tx pgx.Tx, userID string, activityIDs []string) error {
	// Older enrichment wrote these names directly to activities.tags, so
	// the archive need not contain corresponding tag definitions.
	if _, err := tx.Exec(ctx, `
		INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto)
		SELECT DISTINCT a.user_id, v.name, '#6366F1', '#FFFFFF', 'custom', false, false
		FROM activities a
		CROSS JOIN (VALUES ('AMRAP'), ('EMOM')) AS v(name)
		WHERE a.user_id = $1 AND a.id = ANY($2::uuid[]) AND v.name = ANY(a.tags)
		ON CONFLICT (user_id, name) DO NOTHING`, userID, activityIDs); err != nil {
		return fmt.Errorf("create legacy enrichment tags: %w", err)
	}
	// The phase-wide recount also covers explicitly imported assignments.
	_, err := tx.Exec(ctx, `SELECT skadia_materialize_legacy_tag_memberships($1, $2::uuid[])`, userID, activityIDs)
	return err
}
