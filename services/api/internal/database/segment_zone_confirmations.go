package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// recordSegmentZoneConfirmationTx stores that actorID confirmed publishing or
// sharing this version. The table is visible to the API only.
func recordSegmentZoneConfirmationTx(ctx context.Context, tx pgx.Tx, segmentID, versionID, actorID string) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO segment_zone_confirmations (segment_id, segment_version_id, confirmed_by)
		VALUES ($1, $2, $3)
		ON CONFLICT (segment_id) DO UPDATE SET
			segment_version_id = EXCLUDED.segment_version_id,
			confirmed_by = EXCLUDED.confirmed_by,
			confirmed_at = NOW()
	`, segmentID, versionID, actorID); err != nil {
		return fmt.Errorf("store segment privacy zone confirmation: %w", err)
	}
	return nil
}
