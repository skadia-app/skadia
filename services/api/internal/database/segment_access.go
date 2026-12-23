package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// setSegmentAccessTx changes who may see existing segments, together with
// every copy of that decision. All other code goes through it
// (TestSegmentAccessWriters). The caller has checked the values and holds the
// row locks, taken in ID order.
// Eligible sports do not depend on visibility, so the course eligibility
// projection stays; only its source_hash renews with the next edit.
func setSegmentAccessTx(ctx context.Context, tx pgx.Tx, segmentIDs []string, visibility string, accessScopeID *string) error {
	if len(segmentIDs) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE segments
		SET visibility = $2,
		    access_scope_id = $3,
		    zone_hidden_at = NULL
		WHERE id = ANY($1::uuid[])
	`, segmentIDs, visibility, accessScopeID); err != nil {
		return fmt.Errorf("set segment access: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE segment_versions
		SET eligibility_visibility = $2
		WHERE segment_id = ANY($1::uuid[])
		  AND eligibility_visibility <> $2
	`, segmentIDs, visibility); err != nil {
		return fmt.Errorf("set segment version access: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE route_course_profile_projection
		SET visibility = $2,
		    access_scope_id = $3,
		    generated_at = NOW()
		WHERE subject_kind = 'published_course'
		  AND subject_id = ANY($1::uuid[])
	`, segmentIDs, visibility, accessScopeID); err != nil {
		return fmt.Errorf("set published course access: %w", err)
	}
	return nil
}

// hideSegmentsForZoneTx makes segments private because of a privacy zone. The
// mark tells the owner why; the next call of setSegmentAccessTx removes it.
func hideSegmentsForZoneTx(ctx context.Context, tx pgx.Tx, segmentIDs []string) error {
	if err := setSegmentAccessTx(ctx, tx, segmentIDs, "private", nil); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE segments SET zone_hidden_at = NOW() WHERE id = ANY($1::uuid[])`, segmentIDs); err != nil {
		return fmt.Errorf("mark segments hidden by a privacy zone: %w", err)
	}
	return nil
}

// ownZoneHiddenSQL is the mark of hideSegmentsForZoneTx as the viewer may see
// it: nobody but the owner, admins included, learns about a privacy zone.
func ownZoneHiddenSQL(segment, viewer string) string {
	return "CASE WHEN " + segment + ".created_by = " + viewer + " THEN " + segment + ".zone_hidden_at END"
}
