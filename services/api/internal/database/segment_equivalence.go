package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

func applyEquivalenceDecisionTx(ctx context.Context, tx pgx.Tx, segmentID, versionID, continueFromVersionID, actorUserID, operationID, decision, reason string, evidence map[string]any) error {
	decision = strings.TrimSpace(decision)
	if decision == "" {
		decision = "continue_group"
	}
	var groupID string
	var joinSourceVersionID string
	if decision == "continue_group" {
		if strings.TrimSpace(continueFromVersionID) != "" {
			if err := validateTrustedSegmentVersionCompatibilityEvidence(segmentID, continueFromVersionID, versionID, actorUserID, evidence); err != nil {
				return err
			}
		}
		var currentGroupID string
		err := tx.QueryRow(ctx, `
			SELECT group_id
			FROM segment_leaderboard_equivalence_group_versions
			WHERE segment_version_id = $1
			  AND leaderboard_surface = 'default'
			  AND retired_at IS NULL
			LIMIT 1
		`, versionID).Scan(&currentGroupID)
		if err == nil && currentGroupID != "" && strings.TrimSpace(continueFromVersionID) == "" {
			return nil
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("load current equivalence group: %w", err)
		}
		if strings.TrimSpace(continueFromVersionID) != "" {
			var sourceGroupKind string
			err = tx.QueryRow(ctx, `
				SELECT gv.group_id, g.equivalence_kind
				FROM segment_leaderboard_equivalence_group_versions gv
				JOIN segment_leaderboard_equivalence_groups g ON g.id = gv.group_id
				WHERE gv.segment_version_id = $1
				  AND gv.leaderboard_surface = 'default'
				  AND gv.retired_at IS NULL
				LIMIT 1
			`, continueFromVersionID).Scan(&groupID, &sourceGroupKind)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return fmt.Errorf("%w: source version has no active equivalence group to continue", ErrSegmentValidation)
				}
				return fmt.Errorf("load source equivalence group: %w", err)
			}
			if sourceGroupKind == "version_specific" {
				joinSourceVersionID = continueFromVersionID
				groupID = ""
			}
		} else {
			decision = "version_specific"
		}
	}
	if decision != "continue_group" && decision != "new_group" && decision != "version_specific" {
		return fmt.Errorf("%w: unsupported equivalence decision %q", ErrSegmentValidation, decision)
	}
	if groupID == "" {
		equivalenceKind := "same_course"
		if decision == "version_specific" {
			equivalenceKind = "version_specific"
		}
		changeKey := "operation:" + stableOperationHash(operationID, decision) + ":" + decision
		metadata, err := json.Marshal(map[string]any{
			"operation_id_hash": stableOperationHash(operationID, "metadata"),
			"decision":          decision,
			"evidence":          evidence,
		})
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO segment_leaderboard_equivalence_groups (
				segment_id, change_key, policy_key, policy_version, equivalence_kind,
				created_by, reason, metadata
			)
			VALUES ($1, $2, 'segment_leaderboard_equivalence', 1, $3, $4, NULLIF($5, ''), $6)
			ON CONFLICT (segment_id, policy_key, policy_version, change_key) DO UPDATE
				SET reason = COALESCE(EXCLUDED.reason, segment_leaderboard_equivalence_groups.reason),
				    metadata = EXCLUDED.metadata
			RETURNING id
		`, segmentID, changeKey, equivalenceKind, actorUserID, reason, metadata).Scan(&groupID); err != nil {
			return fmt.Errorf("upsert segment leaderboard equivalence group: %w", err)
		}
	}
	members := equivalenceRetireVersionIDs(versionID, joinSourceVersionID)
	return setSegmentGroupTx(ctx, tx, groupID, decision, members, members)
}

// Release all previous memberships before joining a version-specific group.
func setSegmentGroupTx(ctx context.Context, tx pgx.Tx, groupID, decision string, retireIDs, joinIDs []string) error {
	if _, err := tx.Exec(ctx, `
		UPDATE segment_leaderboard_equivalence_group_versions
		SET retired_at = GREATEST(NOW(), joined_at + interval '1 microsecond')
		WHERE segment_version_id = ANY($1::uuid[])
		  AND leaderboard_surface = 'default'
		  AND retired_at IS NULL
	`, retireIDs); err != nil {
		return fmt.Errorf("retire previous equivalence membership: %w", err)
	}
	for _, versionID := range joinIDs {
		if _, err := tx.Exec(ctx, `
		INSERT INTO segment_leaderboard_equivalence_group_versions (
			group_id, segment_version_id, leaderboard_surface, join_reason
		)
		VALUES ($1, $2, 'default', $3)
		ON CONFLICT (group_id, segment_version_id, leaderboard_surface) DO UPDATE
			SET retired_at = NULL,
			    join_reason = EXCLUDED.join_reason
	`, groupID, versionID, decision); err != nil {
			return fmt.Errorf("insert equivalence membership: %w", err)
		}
	}
	return nil
}

func trustedSegmentVersionCompatibilityEvidenceTx(ctx context.Context, tx pgx.Tx, segmentID, targetVersionID, newVersionID, actorUserID string) (map[string]any, error) {
	var targetVersionNumber, newVersionNumber int
	var targetContractKey, newContractKey string
	var targetContractVersion, newContractVersion int
	var targetLengthM, lengthM, startDistanceM, endDistanceM, reverseStartDistanceM, reverseEndDistanceM float64
	if err := tx.QueryRow(ctx, `
		WITH target AS (
			SELECT id, segment_id, version_number, track, start_point, end_point,
			       matching_contract_key, matching_contract_version
			FROM segment_versions
			WHERE id = $2 AND segment_id = $1 AND validity_basis <> 'rollback_retired'
		),
		candidate AS (
			SELECT id, segment_id, version_number, track, start_point, end_point,
			       matching_contract_key, matching_contract_version
			FROM segment_versions
			WHERE id = $3 AND segment_id = $1 AND validity_basis <> 'rollback_retired'
		)
		SELECT target.version_number,
		       candidate.version_number,
		       target.matching_contract_key,
		       target.matching_contract_version,
		       candidate.matching_contract_key,
		       candidate.matching_contract_version,
		       ST_Length(target.track::geography),
		       ST_Length(candidate.track::geography),
		       ST_Distance(ST_StartPoint(target.track)::geography, ST_StartPoint(candidate.track)::geography),
		       ST_Distance(ST_EndPoint(target.track)::geography, ST_EndPoint(candidate.track)::geography),
		       ST_Distance(ST_StartPoint(target.track)::geography, ST_EndPoint(candidate.track)::geography),
		       ST_Distance(ST_EndPoint(target.track)::geography, ST_StartPoint(candidate.track)::geography)
		FROM target, candidate
	`, segmentID, targetVersionID, newVersionID).Scan(
		&targetVersionNumber, &newVersionNumber,
		&targetContractKey, &targetContractVersion,
		&newContractKey, &newContractVersion,
		&targetLengthM, &lengthM,
		&startDistanceM, &endDistanceM,
		&reverseStartDistanceM, &reverseEndDistanceM,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("%w: compatibility versions must belong to the segment", ErrSegmentValidation)
		}
		return nil, fmt.Errorf("build segment version compatibility evidence: %w", err)
	}
	if targetContractKey != newContractKey || targetContractVersion != newContractVersion {
		return nil, fmt.Errorf("%w: cannot continue equivalence group across matching contracts", ErrSegmentValidation)
	}
	direction := "forward"
	if reverseStartDistanceM+reverseEndDistanceM < startDistanceM+endDistanceM {
		direction = "reverse"
	}
	lengthDeltaM := lengthM - targetLengthM
	lengthDeltaRatio := 0.0
	if targetLengthM > 0 {
		lengthDeltaRatio = lengthDeltaM / targetLengthM
	}
	return map[string]any{
		"source":                    "server",
		"policy_key":                "segment_version_compatibility",
		"policy_version":            1,
		"actor_user_id":             actorUserID,
		"target_version_id":         targetVersionID,
		"new_version_id":            newVersionID,
		"target_version_number":     targetVersionNumber,
		"new_version_number":        newVersionNumber,
		"matching_contract_key":     newContractKey,
		"matching_contract_version": newContractVersion,
		"target_length_m":           targetLengthM,
		"length_m":                  lengthM,
		"length_delta_m":            lengthDeltaM,
		"length_delta_ratio":        lengthDeltaRatio,
		"start_distance_m":          startDistanceM,
		"end_distance_m":            endDistanceM,
		"reverse_start_distance_m":  reverseStartDistanceM,
		"reverse_end_distance_m":    reverseEndDistanceM,
		"direction":                 direction,
		"compatible":                true,
	}, nil
}

func validateTrustedSegmentVersionCompatibilityEvidence(segmentID, targetVersionID, newVersionID, actorUserID string, evidence map[string]any) error {
	if len(evidence) == 0 {
		return fmt.Errorf("%w: trusted server compatibility evidence is required when a new geometry continues an existing leaderboard group", ErrSegmentValidation)
	}
	required := []string{
		"source", "actor_user_id", "target_version_id", "new_version_id",
		"matching_contract_key", "matching_contract_version", "target_length_m",
		"length_m", "length_delta_ratio", "start_distance_m", "end_distance_m",
		"direction", "compatible",
	}
	for _, key := range required {
		if _, ok := evidence[key]; !ok {
			return fmt.Errorf("%w: trusted compatibility evidence missing %s", ErrSegmentValidation, key)
		}
	}
	if fmt.Sprint(evidence["source"]) != "server" ||
		fmt.Sprint(evidence["actor_user_id"]) != actorUserID ||
		fmt.Sprint(evidence["target_version_id"]) != targetVersionID ||
		fmt.Sprint(evidence["new_version_id"]) != newVersionID {
		return fmt.Errorf("%w: compatibility evidence is not trusted for this equivalence operation", ErrSegmentValidation)
	}
	if fmt.Sprint(evidence["matching_contract_key"]) == "" || fmt.Sprint(evidence["direction"]) == "" {
		return fmt.Errorf("%w: trusted compatibility evidence is incomplete", ErrSegmentValidation)
	}
	_ = segmentID
	return nil
}

func equivalenceRetireVersionIDs(versionID, sourceVersionID string) []string {
	if sourceVersionID == "" {
		return []string{versionID}
	}
	return []string{versionID, sourceVersionID}
}
