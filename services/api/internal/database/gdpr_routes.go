package database

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
)

// Route cleanup shares the purge transaction and preserves publication data
// until its dependent events and relationships have been removed.
func deleteUserRoutePublicationsTx(ctx context.Context, tx pgx.Tx, userID string, userPublicationWhere, userAccessScopeWhere string, recordPurgeFailure func(phase, errMsg string)) error {
	if _, err := tx.Exec(ctx, `
		UPDATE segments
		SET visibility = 'private', access_scope_id = NULL
		WHERE access_scope_id IN (
			SELECT id FROM object_access_scopes
			WHERE owner_user_id = $1 OR created_by = $1
		)
	`, userID); err != nil {
		recordPurgeFailure("phase2_segment_access_scopes", err.Error())
		return fmt.Errorf("GDPR: clear segment access scopes: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE route_course_profile_projection
		SET visibility = 'private', access_scope_id = NULL
		WHERE access_scope_id IN (
			SELECT id FROM object_access_scopes
			WHERE owner_user_id = $1 OR created_by = $1
		)
	`, userID); err != nil {
		recordPurgeFailure("phase2_route_course_projection_access_scopes", err.Error())
		return fmt.Errorf("GDPR: clear route course projection access scopes: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE route_course_publications
		SET visibility_snapshot = 'private', access_scope_id_snapshot = NULL
		WHERE access_scope_id_snapshot IN (
			SELECT id FROM object_access_scopes
			WHERE owner_user_id = $1 OR created_by = $1
		)
	`, userID); err != nil {
		recordPurgeFailure("phase2_route_publication_access_scope_snapshots", err.Error())
		return fmt.Errorf("GDPR: clear route publication access scope snapshots: %w", err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM route_publication_events
		WHERE (subject_kind = 'planned_route'
		       AND subject_id IN (SELECT id FROM planned_routes WHERE user_id = $1))
		   OR (subject_kind = 'planned_route_snapshot'
		       AND subject_id IN (
			       SELECT id FROM planned_route_snapshots
			       WHERE user_id = $1 OR route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)
		       ))
		   OR (subject_kind = 'route_course_publication'
		       AND subject_id IN (SELECT id FROM route_course_publications WHERE %s))
		   OR (subject_kind = 'route_relationship'
		       AND subject_id IN (
			       SELECT id FROM route_relationships
			       WHERE actor_user_id = $1
			          OR source_route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)
			          OR target_route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)
		       ))
		   OR (subject_kind = 'route_course_relationship'
		       AND subject_id IN (
			       SELECT id FROM route_course_relationships
			       WHERE actor_user_id = $1
			          OR source_course_segment_id IN (SELECT id FROM segments WHERE created_by = $1)
			          OR target_course_segment_id IN (SELECT id FROM segments WHERE created_by = $1)
			          OR source_publication_id IN (SELECT id FROM route_course_publications WHERE %s)
			          OR target_publication_id IN (SELECT id FROM route_course_publications WHERE %s)
		       ))
	`, userPublicationWhere, userPublicationWhere, userPublicationWhere), userID); err != nil {
		recordPurgeFailure("phase2_route_publication_events_subjects", err.Error())
		return fmt.Errorf("GDPR: delete route publication events for purged subjects: %w", err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM route_course_relationships
		WHERE actor_user_id = $1
		   OR source_course_segment_id IN (SELECT id FROM segments WHERE created_by = $1)
		   OR target_course_segment_id IN (SELECT id FROM segments WHERE created_by = $1)
		   OR source_publication_id IN (SELECT id FROM route_course_publications WHERE %s)
		   OR target_publication_id IN (SELECT id FROM route_course_publications WHERE %s)
	`, userPublicationWhere, userPublicationWhere), userID); err != nil {
		recordPurgeFailure("phase2_route_course_relationships", err.Error())
		return fmt.Errorf("GDPR: delete route course relationships: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM route_relationships
		WHERE actor_user_id = $1
		   OR source_route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)
		   OR target_route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)
	`, userID); err != nil {
		recordPurgeFailure("phase2_route_relationships", err.Error())
		return fmt.Errorf("GDPR: delete route relationships: %w", err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM route_course_publications
		WHERE %s
	`, userPublicationWhere), userID); err != nil {
		recordPurgeFailure("phase2_route_course_publications", err.Error())
		return fmt.Errorf("GDPR: delete route course publications: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM planned_route_snapshots
		WHERE user_id = $1 OR route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)
	`, userID); err != nil {
		recordPurgeFailure("phase2_planned_route_snapshots", err.Error())
		return fmt.Errorf("GDPR: delete planned route snapshots: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM object_access_grants WHERE principal_user_id = $1`, userID); err != nil {
		recordPurgeFailure("phase2_object_access_grants_principal", err.Error())
		return fmt.Errorf("GDPR: delete object access grants by principal: %w", err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM object_access_scopes
		WHERE %s
	`, userAccessScopeWhere), userID); err != nil {
		recordPurgeFailure("phase2_object_access_scopes", err.Error())
		return fmt.Errorf("GDPR: delete object access scopes: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE route_publication_events SET actor_user_id = NULL WHERE actor_user_id = $1`, userID); err != nil {
		recordPurgeFailure("phase2_route_publication_events_actor", err.Error())
		return fmt.Errorf("GDPR: anonymize route publication event actors: %w", err)
	}

	return nil
}

func (db *DB) deleteUserRouteDependentsTx(ctx context.Context, tx pgx.Tx, userID string, recordPurgeFailure func(phase, errMsg string)) error {
	// segment_versions: created_by REFERENCES users(id) — NO ACTION.
	if _, err := tx.Exec(ctx, `DELETE FROM segment_versions WHERE created_by = $1`, userID); err != nil {
		slog.Warn("GDPR: delete segment_versions failed", "error", err)
	}

	// segments: created_by REFERENCES users(id) — NO ACTION. Hard fail if
	// this DELETE errors out — without it, the final DELETE FROM users will
	// fail with FK violation.
	if _, err := tx.Exec(ctx, `DELETE FROM segments WHERE created_by = $1`, userID); err != nil {
		recordPurgeFailure("phase2_segments", err.Error())
		return fmt.Errorf("GDPR: delete segments: %w", err)
	}

	// Delete route_photos user_files entries BEFORE deleting planned_routes
	// (which cascades to route_photos). Runs inside the TX for atomicity.
	db.deleteRoutePhotoFiles(ctx, tx, userID)

	// route_photos: user_id REFERENCES users(id) — NO ACTION.
	if _, err := tx.Exec(ctx, `DELETE FROM route_photos WHERE user_id = $1`, userID); err != nil {
		slog.Warn("GDPR: delete route_photos failed", "error", err)
	}

	// planned_routes: user_id REFERENCES users(id) — NO ACTION.
	if _, err := tx.Exec(ctx, `DELETE FROM planned_routes WHERE user_id = $1`, userID); err != nil {
		slog.Warn("GDPR: delete planned_routes failed", "error", err)
	}

	return nil
}

// deleteRoutePhotoFiles collects file IDs from route_photos for the user and
// deletes the corresponding user_files entries. This MUST be called
// BEFORE planned_routes are deleted (which would CASCADE-delete route_photos).
// M46: Runs inside the GDPR transaction for atomicity.
// L38: Queries route_photos first, then deletes user_files (correct ordering).
func (db *DB) deleteRoutePhotoFiles(ctx context.Context, tx pgx.Tx, userID string) {
	rows, err := tx.Query(ctx,
		`SELECT COALESCE(rp.file_id::text, '')
		 FROM route_photos rp
		 JOIN planned_routes pr ON rp.route_id = pr.id
		 WHERE pr.user_id = $1 AND rp.file_id IS NOT NULL`, userID)
	if err != nil {
		slog.Warn("GDPR: query route_photos file IDs failed", "user_id", userID, "error", err)
		return
	}
	defer rows.Close()

	var fileIDs []string
	for rows.Next() {
		var fileID string
		if err := rows.Scan(&fileID); err != nil {
			continue
		}
		if fileID != "" {
			fileIDs = append(fileIDs, fileID)
		}
	}
	if len(fileIDs) > 0 {
		slog.Info("GDPR: route_photos file IDs collected for deletion",
			"user_id", userID, "count", len(fileIDs))
		for _, fid := range fileIDs {
			if _, err := tx.Exec(ctx,
				`DELETE FROM user_files WHERE user_id = $1 AND id = $2`,
				userID, fid); err != nil {
				slog.Warn("GDPR: delete route_photo user_file failed",
					"user_id", userID, "file_id", fid, "error", err)
			}
		}
	}
}
