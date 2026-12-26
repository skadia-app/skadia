package database

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
)

// The target cleanup helpers share the caller's purge transaction. Failures
// use its recorder, which rolls back before recording the failed attempt.
//
// deleteUserTargetAccessTx returns the collections whose stored numbers change
// with the account, for deleteUserTargetObjectsTx.
func deleteUserTargetAccessTx(ctx context.Context, tx pgx.Tx, userID string, userPublicationWhere string, recordPurgeFailure func(phase, errMsg string)) (changedCollections []string, err error) {
	for _, stmt := range []struct {
		name string
		sql  string
	}{
		{
			name: "target_places",
			sql: `
				WITH affected AS (
					UPDATE target_places
					SET visibility = 'private', access_scope_id = NULL
					WHERE access_scope_id IN (
						SELECT id FROM object_access_scopes
						WHERE owner_user_id = $1 OR created_by = $1
					)
					RETURNING id
				)
				UPDATE target_object_search_projection p
				SET visibility = 'private', access_scope_id = NULL
				FROM affected
				WHERE p.object_kind = 'place' AND p.object_id = affected.id
			`,
		},
		{
			name: "target_regions",
			sql: `
				WITH affected AS (
					UPDATE target_regions
					SET visibility = 'private', access_scope_id = NULL
					WHERE access_scope_id IN (
						SELECT id FROM object_access_scopes
						WHERE owner_user_id = $1 OR created_by = $1
					)
					RETURNING id
				)
				UPDATE target_object_search_projection p
				SET visibility = 'private', access_scope_id = NULL
				FROM affected
				WHERE p.object_kind = 'region' AND p.object_id = affected.id
			`,
		},
	} {
		if _, err := tx.Exec(ctx, stmt.sql, userID); err != nil {
			recordPurgeFailure("phase2_target_access_scopes", err.Error())
			return nil, fmt.Errorf("GDPR: clear %s access scopes: %w", stmt.name, err)
		}
	}
	changedCollections, err = returnedIDsTx(ctx, tx, `
		UPDATE target_collections
		SET visibility = 'private', access_scope_id = NULL
		WHERE access_scope_id IN (
			SELECT id FROM object_access_scopes
			WHERE owner_user_id = $1 OR created_by = $1
		)
		RETURNING id`, userID)
	if err != nil {
		recordPurgeFailure("phase2_target_access_scopes", err.Error())
		return nil, fmt.Errorf("GDPR: clear target_collections access scopes: %w", err)
	}

	removedFrom, err := returnedIDsTx(ctx, tx, fmt.Sprintf(`
		WITH removed AS (DELETE FROM target_collection_members
		WHERE added_by = $1
		   OR collection_id IN (
			   SELECT id FROM target_collections
			   WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
		   )
		   OR (member_kind = 'place' AND member_id IN (
			   SELECT id FROM target_places
			   WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
		   ))
		   OR (member_kind = 'region' AND member_id IN (
			   SELECT id FROM target_regions
			   WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
		   ))
		   OR (member_kind = 'collection' AND member_id IN (
			   SELECT id FROM target_collections
			   WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
		   ))
		   OR (member_kind = 'course' AND member_id IN (
			   SELECT id FROM segments WHERE created_by = $1
		   ))
		   OR (member_kind = 'route_publication' AND member_id IN (
			   SELECT id FROM route_course_publications WHERE %s
		   ))
		RETURNING collection_id, removed_at)
		SELECT DISTINCT collection_id FROM removed WHERE removed_at IS NULL
	`, userPublicationWhere), userID)
	if err != nil {
		recordPurgeFailure("phase2_target_collection_members", err.Error())
		return nil, fmt.Errorf("GDPR: delete target collection members: %w", err)
	}
	changedCollections = append(changedCollections, removedFrom...)
	if _, err := tx.Exec(ctx, `
		DELETE FROM target_collection_member_reverse_index
		WHERE collection_member_id NOT IN (
			SELECT id FROM target_collection_members WHERE removed_at IS NULL
		)
	`); err != nil {
		recordPurgeFailure("phase2_target_collection_reverse_index", err.Error())
		return nil, fmt.Errorf("GDPR: delete target collection reverse index: %w", err)
	}
	// Bindings and roles of the account also carry rights in scopes of
	// others. The objects they name are derived anew once they are gone. The
	// caller holds the lock for that (lockGovernanceDerivationTx).
	var governedKinds, governedIDs []string
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(array_agg(named.target_kind), '{}'), COALESCE(array_agg(named.target_id::text), '{}')
		FROM (
			SELECT DISTINCT b.target_kind, b.target_id
			FROM governance_scope_target_bindings b
			WHERE b.created_by = $1
			   OR b.scope_id IN (
				   SELECT id FROM governance_scopes
				   WHERE owner_scope = 'user' AND owner_user_id = $1
			   )
			   OR b.scope_id IN (
				   SELECT scope_id FROM governance_actor_roles
				   WHERE actor_user_id = $1 OR created_by = $1
			   )
		) named
	`, userID).Scan(&governedKinds, &governedIDs); err != nil {
		recordPurgeFailure("phase2_governance_targets", err.Error())
		return nil, fmt.Errorf("GDPR: list governed objects: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM governance_actor_target_projection
		WHERE actor_user_id = $1
		   OR scope_id IN (
			   SELECT id FROM governance_scopes
			   WHERE owner_scope = 'user' AND owner_user_id = $1
		   )
	`, userID); err != nil {
		recordPurgeFailure("phase2_governance_projection", err.Error())
		return nil, fmt.Errorf("GDPR: delete governance projection: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM governance_scope_target_bindings
		WHERE created_by = $1
		   OR scope_id IN (
			   SELECT id FROM governance_scopes
			   WHERE owner_scope = 'user' AND owner_user_id = $1
		   )
	`, userID); err != nil {
		recordPurgeFailure("phase2_governance_bindings", err.Error())
		return nil, fmt.Errorf("GDPR: delete governance bindings: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM governance_actor_roles
		WHERE actor_user_id = $1
		   OR created_by = $1
		   OR scope_id IN (
			   SELECT id FROM governance_scopes
			   WHERE owner_scope = 'user' AND owner_user_id = $1
		   )
	`, userID); err != nil {
		recordPurgeFailure("phase2_governance_roles", err.Error())
		return nil, fmt.Errorf("GDPR: delete governance roles: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM governance_scopes
		WHERE owner_scope = 'user' AND owner_user_id = $1
	`, userID); err != nil {
		recordPurgeFailure("phase2_governance_scopes", err.Error())
		return nil, fmt.Errorf("GDPR: delete governance scopes: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE governance_scopes SET created_by = NULL WHERE created_by = $1`, userID); err != nil {
		recordPurgeFailure("phase2_governance_creator", err.Error())
		return nil, fmt.Errorf("GDPR: anonymize governance scope creators: %w", err)
	}
	if err := rebuildGovernanceTargetRightsTx(ctx, tx,
		`SELECT * FROM unnest($1::text[], $2::uuid[]) AS named(target_kind, target_id)`, governedKinds, governedIDs); err != nil {
		recordPurgeFailure("phase2_governance_rights", err.Error())
		return nil, fmt.Errorf("GDPR: %w", err)
	}
	return changedCollections, nil
}

func deleteUserTargetOverlaysTx(ctx context.Context, tx pgx.Tx, userID string, recordPurgeFailure func(phase, errMsg string)) error {
	userOverlaySubjectWhere := `
		(overlay_subject_kind = 'course' AND subject_id IN (SELECT id FROM segments WHERE created_by = $1))
		OR (overlay_subject_kind = 'route_publication' AND subject_id IN (
			SELECT id FROM route_course_publications
			WHERE actor_user_id = $1
			   OR route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)
			   OR route_snapshot_id IN (
					SELECT id FROM planned_route_snapshots
					WHERE user_id = $1 OR route_id IN (SELECT id FROM planned_routes WHERE user_id = $1)
			   )
			   OR course_segment_id IN (SELECT id FROM segments WHERE created_by = $1)
		))
		OR (overlay_subject_kind = 'place' AND subject_id IN (
			SELECT id FROM target_places WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
		))
		OR (overlay_subject_kind = 'region' AND subject_id IN (
			SELECT id FROM target_regions WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
		))
		OR (overlay_subject_kind = 'collection' AND subject_id IN (
			SELECT id FROM target_collections WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
		))
	`
	type overlaySummarySubject struct {
		kind      string
		id        string
		versionID *string
	}
	affectedOverlaySubjects := map[string]overlaySummarySubject{}
	affectedRows, err := tx.Query(ctx, fmt.Sprintf(`
		SELECT overlay_subject_kind, subject_id, target_version_id
		FROM target_activity_observations
		WHERE user_id = $1
		   OR activity_id IN (SELECT id FROM activities WHERE user_id = $1)
		   OR %s
		UNION
		SELECT overlay_subject_kind, subject_id, target_version_id
		FROM target_reports
		WHERE author_user_id = $1
		   OR source_activity_id IN (SELECT id FROM activities WHERE user_id = $1)
		   OR %s
		UNION
		SELECT overlay_subject_kind, subject_id, target_version_id
		FROM target_user_content
		WHERE user_id = $1
		   OR activity_id IN (SELECT id FROM activities WHERE user_id = $1)
		   OR %s
	`, userOverlaySubjectWhere, userOverlaySubjectWhere, userOverlaySubjectWhere), userID)
	if err != nil {
		recordPurgeFailure("phase2_target_overlay_summary_subjects", err.Error())
		return fmt.Errorf("GDPR: collect target overlay summary subjects: %w", err)
	}
	for affectedRows.Next() {
		var subject overlaySummarySubject
		if err := affectedRows.Scan(&subject.kind, &subject.id, &subject.versionID); err != nil {
			affectedRows.Close()
			recordPurgeFailure("phase2_target_overlay_summary_subjects", err.Error())
			return fmt.Errorf("GDPR: scan target overlay summary subjects: %w", err)
		}
		key := subject.kind + "\x00" + subject.id
		if subject.versionID != nil {
			key += "\x00" + *subject.versionID
		}
		affectedOverlaySubjects[key] = subject
	}
	if err := affectedRows.Err(); err != nil {
		affectedRows.Close()
		recordPurgeFailure("phase2_target_overlay_summary_subjects", err.Error())
		return fmt.Errorf("GDPR: scan target overlay summary subjects: %w", err)
	}
	affectedRows.Close()
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM target_activity_observations
		WHERE user_id = $1
		   OR activity_id IN (SELECT id FROM activities WHERE user_id = $1)
		   OR %s
	`, userOverlaySubjectWhere), userID); err != nil {
		recordPurgeFailure("phase2_target_activity_observations", err.Error())
		return fmt.Errorf("GDPR: delete target activity observations: %w", err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM target_reports
		WHERE author_user_id = $1
		   OR source_activity_id IN (SELECT id FROM activities WHERE user_id = $1)
		   OR %s
	`, userOverlaySubjectWhere), userID); err != nil {
		recordPurgeFailure("phase2_target_reports", err.Error())
		return fmt.Errorf("GDPR: delete target reports: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE target_report_status_events
		SET actor_user_id = NULL
		WHERE actor_user_id = $1
	`, userID); err != nil {
		recordPurgeFailure("phase2_target_report_status_events", err.Error())
		return fmt.Errorf("GDPR: anonymize target report status events: %w", err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM target_user_content
		WHERE user_id = $1
		   OR activity_id IN (SELECT id FROM activities WHERE user_id = $1)
		   OR %s
	`, userOverlaySubjectWhere), userID); err != nil {
		recordPurgeFailure("phase2_target_user_content", err.Error())
		return fmt.Errorf("GDPR: delete target user content: %w", err)
	}
	for _, key := range slices.Sorted(maps.Keys(affectedOverlaySubjects)) {
		subject := affectedOverlaySubjects[key]
		if err := rebuildTargetOverlaySummaryTx(ctx, tx, subject.kind, subject.id, subject.versionID); err != nil {
			recordPurgeFailure("phase2_target_overlay_summaries", err.Error())
			return fmt.Errorf("GDPR: rebuild target overlay summary: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM target_overlay_summary_projection
		WHERE %s
	`, userOverlaySubjectWhere), userID); err != nil {
		recordPurgeFailure("phase2_target_overlay_summaries", err.Error())
		return fmt.Errorf("GDPR: delete target overlay summaries: %w", err)
	}
	return nil
}

// deleteUserTargetObjectsTx deletes the objects of the account and rebuilds the
// numbers of changedCollections. All other collections stay unlocked.
func deleteUserTargetObjectsTx(ctx context.Context, tx pgx.Tx, userID string, changedCollections []string, recordPurgeFailure func(phase, errMsg string)) error {
	if _, err := tx.Exec(ctx, `UPDATE target_change_events SET actor_user_id = NULL WHERE actor_user_id = $1`, userID); err != nil {
		recordPurgeFailure("phase2_target_change_events_actor", err.Error())
		return fmt.Errorf("GDPR: anonymize target change events: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		WITH doomed AS (
			SELECT id
			FROM target_revision_snapshots
			WHERE redaction_policy = 'owner_private'
			  AND (
				created_by = $1
				OR (subject_type = 'place' AND subject_id IN (
					SELECT id FROM target_places
					WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
				))
				OR (subject_type = 'region' AND subject_id IN (
					SELECT id FROM target_regions
					WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
				))
				OR (subject_type = 'collection' AND subject_id IN (
					SELECT id FROM target_collections
					WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
				))
			  )
		)
		UPDATE target_change_events
		SET before_snapshot_id = NULL
		WHERE before_snapshot_id IN (SELECT id FROM doomed)
	`, userID); err != nil {
		recordPurgeFailure("phase2_target_snapshot_links", err.Error())
		return fmt.Errorf("GDPR: clear target before-snapshot links: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		WITH doomed AS (
			SELECT id
			FROM target_revision_snapshots
			WHERE redaction_policy = 'owner_private'
			  AND (
				created_by = $1
				OR (subject_type = 'place' AND subject_id IN (
					SELECT id FROM target_places
					WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
				))
				OR (subject_type = 'region' AND subject_id IN (
					SELECT id FROM target_regions
					WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
				))
				OR (subject_type = 'collection' AND subject_id IN (
					SELECT id FROM target_collections
					WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
				))
			  )
		)
		UPDATE target_change_events
		SET after_snapshot_id = NULL
		WHERE after_snapshot_id IN (SELECT id FROM doomed)
	`, userID); err != nil {
		recordPurgeFailure("phase2_target_snapshot_links", err.Error())
		return fmt.Errorf("GDPR: clear target after-snapshot links: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM target_revision_snapshots
		WHERE redaction_policy = 'owner_private'
		  AND (
			created_by = $1
			OR (subject_type = 'place' AND subject_id IN (
				SELECT id FROM target_places
				WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
			))
			OR (subject_type = 'region' AND subject_id IN (
				SELECT id FROM target_regions
				WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
			))
			OR (subject_type = 'collection' AND subject_id IN (
				SELECT id FROM target_collections
				WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
			))
		  )
	`, userID); err != nil {
		recordPurgeFailure("phase2_target_revision_snapshots", err.Error())
		return fmt.Errorf("GDPR: delete private target revision snapshots: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE target_revision_snapshots SET created_by = NULL WHERE created_by = $1`, userID); err != nil {
		recordPurgeFailure("phase2_target_revision_snapshot_creator", err.Error())
		return fmt.Errorf("GDPR: anonymize target revision snapshot creators: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM target_object_search_projection
		WHERE (object_kind = 'place' AND object_id IN (
			SELECT id FROM target_places
			WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
		))
		   OR (object_kind = 'region' AND object_id IN (
			SELECT id FROM target_regions
			WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
		))
	`, userID); err != nil {
		recordPurgeFailure("phase2_target_search_projection", err.Error())
		return fmt.Errorf("GDPR: delete target search projections: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM target_collections
		WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
	`, userID); err != nil {
		recordPurgeFailure("phase2_target_collections", err.Error())
		return fmt.Errorf("GDPR: delete target collections: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM target_regions
		WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
	`, userID); err != nil {
		recordPurgeFailure("phase2_target_regions", err.Error())
		return fmt.Errorf("GDPR: delete target regions: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM target_places
		WHERE lifecycle_owner_kind = 'user' AND owner_user_id = $1
	`, userID); err != nil {
		recordPurgeFailure("phase2_target_places", err.Error())
		return fmt.Errorf("GDPR: delete target places: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE target_collections SET created_by = NULL WHERE created_by = $1`, userID); err != nil {
		recordPurgeFailure("phase2_target_collection_creator", err.Error())
		return fmt.Errorf("GDPR: anonymize target collection creators: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE target_regions SET created_by = NULL WHERE created_by = $1`, userID); err != nil {
		recordPurgeFailure("phase2_target_region_creator", err.Error())
		return fmt.Errorf("GDPR: anonymize target region creators: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE target_places SET created_by = NULL WHERE created_by = $1`, userID); err != nil {
		recordPurgeFailure("phase2_target_place_creator", err.Error())
		return fmt.Errorf("GDPR: anonymize target place creators: %w", err)
	}
	if err := rebuildTargetCollectionSummariesTx(ctx, tx, `archived_at IS NULL AND id = ANY($1)`, changedCollections); err != nil {
		recordPurgeFailure("phase2_target_collection_summaries", err.Error())
		return fmt.Errorf("GDPR: rebuild target collection summaries: %w", err)
	}

	return nil
}

// returnedIDsTx runs a statement and returns the IDs it reports.
func returnedIDsTx(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
