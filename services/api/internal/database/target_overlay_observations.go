package database

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) CreateTargetActivityObservation(ctx context.Context, actor model.TargetOverlayActor, input model.CreateTargetActivityObservationInput) (*model.TargetActivityObservation, error) {
	if err := validateCreateTargetObservationInput(input); err != nil {
		return nil, err
	}
	if !actor.System {
		if strings.TrimSpace(actor.UserID) == "" {
			return nil, fmt.Errorf("%w: actor is required", ErrTargetOverlayValidation)
		}
		scopes, err := db.targetOverlayVisibleScopesForUser(ctx, actor.UserID)
		if err != nil {
			return nil, err
		}
		visible, err := db.CanViewTargetOverlaySubject(ctx, actor.UserID, false, input.SubjectKind, input.SubjectID, scopes)
		if err != nil {
			return nil, err
		}
		if !visible {
			return nil, ErrTargetNotFound
		}
		if input.ActivityID != nil {
			if owns, err := db.userOwnsActivity(ctx, actor.UserID, *input.ActivityID); err != nil {
				return nil, err
			} else if !owns {
				return nil, ErrTargetNotFound
			}
		}
		if input.UserID != nil && *input.UserID != actor.UserID {
			return nil, fmt.Errorf("%w: user_id must match actor", ErrTargetOverlayValidation)
		}
		if err := db.validateTargetOverlayAccessScopeForSubject(ctx, actor.UserID, input.SubjectKind, input.SubjectID, targetOverlayVisibilityOrDefault(input.Visibility), input.AccessScopeID); err != nil {
			return nil, err
		}
	}
	if err := validateTargetOverlayVersion(ctx, db.Pool, input.SubjectKind, input.SubjectID, input.TargetVersionID); err != nil {
		return nil, err
	}
	userID := input.UserID
	if userID == nil && strings.TrimSpace(actor.UserID) != "" {
		userID = &actor.UserID
	}
	visibility := targetOverlayVisibilityOrDefault(input.Visibility)
	visibilitySnapshot := strings.TrimSpace(input.VisibilitySnapshot)
	if visibilitySnapshot == "" {
		visibilitySnapshot = visibility
	}
	privacyPolicy := strings.TrimSpace(input.PrivacyPolicyKey)
	if privacyPolicy == "" {
		privacyPolicy = "live_source_activity_v1"
	}
	authorizationMode := strings.TrimSpace(input.AuthorizationMode)
	if authorizationMode == "" {
		authorizationMode = "live_source_activity"
	}
	occurredAt := input.OccurredAt
	if occurredAt.IsZero() {
		occurredAt = time.Now().UTC()
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin create target activity observation: %w", err)
	}
	defer tx.Rollback(ctx)
	observation := &model.TargetActivityObservation{}
	if err := tx.QueryRow(ctx, `
		INSERT INTO target_activity_observations (
			overlay_subject_kind, subject_id, target_version_id, activity_id, user_id,
			observation_type, source_type, source_id, source_occurrence_key,
			source_match_id, source_effort_id, source_effort_started_at, source_effort_segment_version_id,
			activity_tuple, stats, visibility, access_scope_id, visibility_snapshot,
			privacy_policy_key, authorization_mode, redaction_policy_key, occurred_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22)
		ON CONFLICT (
			overlay_subject_kind, subject_id, target_version_id, source_type, source_id,
			source_occurrence_key, observation_type
		) WHERE superseded_at IS NULL
		DO UPDATE SET created_at = target_activity_observations.created_at
		RETURNING id, overlay_subject_kind, subject_id, target_version_id, activity_id, user_id,
		          observation_type, source_type, source_id, source_occurrence_key,
		          source_match_id, source_effort_id, source_effort_started_at, source_effort_segment_version_id,
		          activity_tuple, stats, visibility, access_scope_id, visibility_snapshot,
		          privacy_policy_key, authorization_mode, redaction_policy_key, occurred_at, created_at, superseded_at
	`, input.SubjectKind, input.SubjectID, input.TargetVersionID, input.ActivityID, userID,
		input.ObservationType, input.SourceType, input.SourceID, input.SourceOccurrenceKey,
		input.SourceMatchID, input.SourceEffortID, input.SourceEffortStartedAt, input.SourceEffortSegmentVersionID,
		rawOrDefault(input.ActivityTuple, `{}`), rawOrDefault(input.Stats, `{}`), visibility, input.AccessScopeID, visibilitySnapshot,
		privacyPolicy, authorizationMode, input.RedactionPolicyKey, occurredAt).Scan(
		&observation.ID, &observation.SubjectKind, &observation.SubjectID, &observation.TargetVersionID, &observation.ActivityID, &observation.UserID,
		&observation.ObservationType, &observation.SourceType, &observation.SourceID, &observation.SourceOccurrenceKey,
		&observation.SourceMatchID, &observation.SourceEffortID, &observation.SourceEffortStartedAt, &observation.SourceEffortSegmentVersionID,
		&observation.ActivityTuple, &observation.Stats, &observation.Visibility, &observation.AccessScopeID, &observation.VisibilitySnapshot,
		&observation.PrivacyPolicyKey, &observation.AuthorizationMode, &observation.RedactionPolicyKey, &observation.OccurredAt, &observation.CreatedAt, &observation.SupersededAt,
	); err != nil {
		return nil, fmt.Errorf("insert target activity observation: %w", err)
	}
	if err := rebuildTargetOverlaySummaryTx(ctx, tx, observation.SubjectKind, observation.SubjectID, observation.TargetVersionID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit create target activity observation: %w", err)
	}
	return observation, nil
}

func (db *DB) ListTargetActivityObservations(ctx context.Context, params model.ListTargetActivityObservationsParams) ([]model.TargetActivityObservation, error) {
	if ok, err := db.CanViewTargetOverlaySubject(ctx, params.UserID, params.Admin, params.SubjectKind, params.SubjectID, params.VisibleAccessScopeIDs); err != nil {
		return nil, err
	} else if !ok {
		return nil, nil
	}
	args := []any{params.SubjectKind, params.SubjectID, params.TargetVersionID, targetLimit(params.Limit), targetOffset(params.Offset)}
	where := `o.overlay_subject_kind = $1 AND o.subject_id = $2 AND o.target_version_id IS NOT DISTINCT FROM $3 AND o.superseded_at IS NULL`
	where += overlayVisibilitySQL("o", "user_id", params.UserID, params.VisibleAccessScopeIDs, params.Admin, &args)
	where += liveActivityAuthorizationSQL("o", params.UserID, params.Admin, &args)
	where += observedEffortSQL("o", "$2", params.UserID, params.Admin, &args)
	rows, err := db.Pool.Query(ctx, `
		SELECT id, overlay_subject_kind, subject_id, target_version_id, activity_id, user_id,
		       observation_type, source_type, source_id, source_occurrence_key,
		       source_match_id, source_effort_id, source_effort_started_at, source_effort_segment_version_id,
		       activity_tuple, stats, visibility, access_scope_id, visibility_snapshot,
		       privacy_policy_key, authorization_mode, redaction_policy_key, occurred_at, created_at, superseded_at
		FROM target_activity_observations o
		WHERE `+where+`
		ORDER BY o.occurred_at DESC, o.id DESC
		LIMIT $4 OFFSET $5
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("list target activity observations: %w", err)
	}
	defer rows.Close()
	var observations []model.TargetActivityObservation
	for rows.Next() {
		var observation model.TargetActivityObservation
		if err := rows.Scan(
			&observation.ID, &observation.SubjectKind, &observation.SubjectID, &observation.TargetVersionID, &observation.ActivityID, &observation.UserID,
			&observation.ObservationType, &observation.SourceType, &observation.SourceID, &observation.SourceOccurrenceKey,
			&observation.SourceMatchID, &observation.SourceEffortID, &observation.SourceEffortStartedAt, &observation.SourceEffortSegmentVersionID,
			&observation.ActivityTuple, &observation.Stats, &observation.Visibility, &observation.AccessScopeID, &observation.VisibilitySnapshot,
			&observation.PrivacyPolicyKey, &observation.AuthorizationMode, &observation.RedactionPolicyKey, &observation.OccurredAt, &observation.CreatedAt, &observation.SupersededAt,
		); err != nil {
			return nil, err
		}
		observations = append(observations, observation)
	}
	return observations, rows.Err()
}

// observedEffortSQL shows the observation of an effort on the segment only while
// the effort exists and counts, and to nobody but the rider if a privacy zone
// keeps it from others or the account is deleted. That includes admins: they
// could otherwise tell which efforts lie in a zone. Whether the primary
// recording is public does not matter to them, as in
// liveActivityAuthorizationSQL. An account import stores observations without
// their efforts; only the rider sees them. Observations from other sources
// follow the account as well.
//
// The efforts that count are determined once for the segment. Looking for them
// at each observation would read all efforts of the rider each time. A traversal
// stored for two versions of the segment has an observation in both.
func observedEffortSQL(alias, segment, userID string, admin bool, args *[]any) string {
	var userArg any
	if strings.TrimSpace(userID) != "" {
		userArg = strings.TrimSpace(userID)
	}
	*args = append(*args, userArg)
	shownToOthers := "counting.shown_to_others IS TRUE"
	if admin {
		shownToOthers = "true"
	}
	return fmt.Sprintf(` AND (
		%[1]s.source_type <> 'segment_effort' AND (%[1]s.user_id IS NULL OR %[1]s.user_id = $%[2]d::uuid OR %[5]s)
		OR %[1]s.source_effort_id IS NULL AND %[1]s.user_id = $%[2]d::uuid
		OR (%[1]s.source_effort_id, %[1]s.source_effort_started_at) IN (
			SELECT id, started_at
			FROM (
				SELECT se.id, se.started_at, %[9]s AS counts,
				       se.user_id = $%[2]d::uuid OR %[8]s AND %[3]s AND %[4]s AND %[6]s AS shown
				FROM segment_efforts se%[7]s
				WHERE se.segment_id = %[10]s AND se.superseded_at IS NULL
			) efforts
			WHERE counts AND shown
		)
	)`, alias, len(*args), effortOutsideZonesSQL("se"), effortNotHeldSQL("se"),
		accesssql.AccountNotDeletedSQL(alias+".user_id"), accesssql.AccountNotDeletedSQL("se.user_id"), effortCountingJoin, shownToOthers,
		effortCountsSQL("se.segment_version_id"), segment)
}
