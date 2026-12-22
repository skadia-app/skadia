package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

type SportConflictResolution struct {
	SportType  string
	SubType    string
	IsElectric *bool
	IsIndoor   *bool
	IsVirtual  *bool
}

// SportConflictResult records the decision made against the row-locked state.
type SportConflictResult struct {
	Resolved bool
	Changed  bool
}

var ErrInvalidSportConflictResolution = errors.New("invalid sport conflict resolution")

// ResolveSportConflict retains the existing bool API for callers.
func (db *DB) ResolveSportConflict(ctx context.Context, activityID, userID string, resolution *SportConflictResolution) (bool, error) {
	result, err := db.ResolveSportConflictWithResult(ctx, activityID, userID, resolution)
	return result.Resolved, err
}

// ResolveSportConflictWithResult commits both the activity and its question.
func (db *DB) ResolveSportConflictWithResult(ctx context.Context, activityID, userID string, resolution *SportConflictResolution) (SportConflictResult, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return SportConflictResult{}, fmt.Errorf("resolve sport conflict: begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	result, recheckUsers, err := resolveSportConflictTx(ctx, tx, activityID, userID, resolution)
	if err != nil {
		return SportConflictResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return SportConflictResult{}, fmt.Errorf("resolve sport conflict: commit: %w", err)
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return result, nil
}

func resolveSportConflictTx(ctx context.Context, tx pgx.Tx, activityID, userID string, resolution *SportConflictResolution) (SportConflictResult, []string, error) {
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return SportConflictResult{}, nil, err
	}
	var currentSport, currentSubType string
	var electric, indoor, virtual, pending bool
	if err := tx.QueryRow(ctx, `SELECT id::text, sport_type, COALESCE(sub_type,''),
		is_electric, is_indoor, is_virtual, sport_conflict_pending
		FROM activities WHERE id=$1 AND user_id=$2 FOR UPDATE`, activityID, userID).
		Scan(&activityID, &currentSport, &currentSubType, &electric, &indoor, &virtual, &pending); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SportConflictResult{}, nil, nil
		}
		return SportConflictResult{}, nil, err
	}
	result := SportConflictResult{Resolved: pending}
	var recheckUsers []string
	if pending {
		var query string
		var args []any
		if resolution == nil {
			query = `UPDATE activities SET sport_conflict_pending=false WHERE id=$1 AND user_id=$2`
			args = []any{activityID, userID}
		} else {
			answer := *resolution
			if answer.SportType == "" {
				answer.SportType = currentSport
				answer.SubType = currentSubType
			}
			tuple, patch, err := sport.NormalizeSelectableSportTuple(answer.SportType, answer.SubType)
			if err != nil {
				return SportConflictResult{}, nil, fmt.Errorf("%w: %v", ErrInvalidSportConflictResolution, err)
			}
			answer.SportType, answer.SubType = tuple.SportType, tuple.SubType
			if answer.IsElectric == nil {
				answer.IsElectric = patch.IsElectric
			}
			if answer.IsIndoor == nil {
				answer.IsIndoor = patch.IsIndoor
			}
			result.Changed = answer.SportType != currentSport || answer.SubType != currentSubType ||
				(answer.IsElectric != nil && *answer.IsElectric != electric) ||
				(answer.IsIndoor != nil && *answer.IsIndoor != indoor) ||
				(answer.IsVirtual != nil && *answer.IsVirtual != virtual)
			query = `UPDATE activities SET sport_type=$1, sub_type=NULLIF($2,''),
				is_electric=COALESCE($3,is_electric), is_indoor=COALESCE($4,is_indoor),
				is_virtual=COALESCE($5,is_virtual),
				exclude_from_heatmap=CASE WHEN $5 IS TRUE THEN TRUE WHEN $5 IS FALSE AND is_virtual THEN FALSE ELSE exclude_from_heatmap END,
				sport_type_is_manual=true, has_edits=true, sport_conflict_pending=false
				WHERE id=$6 AND user_id=$7`
			args = []any{answer.SportType, answer.SubType, answer.IsElectric, answer.IsIndoor, answer.IsVirtual, activityID, userID}
		}
		var err error
		recheckUsers, err = watchValueCheckInputsTx(ctx, tx, activityID, userID, func() error {
			_, err := tx.Exec(ctx, query, args...)
			return err
		})
		if err != nil {
			return SportConflictResult{}, nil, err
		}
	}
	// Also close an older question on an already-resolved retry. The ID above
	// is canonical even when the normal request used uppercase UUID text.
	if err := resolveImportQueueByActivity(ctx, tx, userID, activityID); err != nil {
		return SportConflictResult{}, nil, err
	}
	return result, recheckUsers, nil
}

// QueueSportConflict asks the user about an activity's sport: it adds the
// question to the import queue and flags the activity in one transaction. An
// activity has at most one pending question, and what the same platform
// reported is not asked again once the user has answered.
func (db *DB) QueueSportConflict(ctx context.Context, userID, activityID string, metadata map[string]any) error {
	raw, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("queue sport conflict: %w", err)
	}
	platform := maps.Clone(metadata)
	maps.DeleteFunc(platform, func(key string, _ any) bool { return !strings.HasPrefix(key, "platform_") })
	reported, err := json.Marshal(platform)
	if err != nil {
		return fmt.Errorf("queue sport conflict: %w", err)
	}
	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		// Parallel imports wait here and then see each other's question.
		var pending, manual bool
		if err := tx.QueryRow(ctx,
			`SELECT sport_conflict_pending, sport_type_is_manual FROM activities WHERE id = $1 AND user_id = $2 FOR UPDATE`,
			activityID, userID).Scan(&pending, &manual); err != nil {
			return err
		}
		if manual {
			return nil
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO import_queue (user_id, queue_type, original_filename, content_type, metadata)
			SELECT $1::uuid, 'sport_conflict', '', '', $3::jsonb
			WHERE NOT EXISTS (
				SELECT 1 FROM import_queue
				WHERE user_id = $1::uuid AND queue_type = 'sport_conflict' AND status = 'pending'
				  AND metadata->>'activity_id' = $2::text)
			  AND NOT EXISTS (
				SELECT 1 FROM import_queue
				WHERE user_id = $1::uuid AND queue_type = 'sport_conflict' AND status <> 'pending'
				  AND metadata->>'activity_id' = $2::text AND metadata @> $4::jsonb)`,
			userID, activityID, raw, reported); err != nil {
			return err
		}
		if pending {
			return nil
		}
		_, err := tx.Exec(ctx, `
			UPDATE activities SET sport_conflict_pending = true
			WHERE id = $2::text::uuid AND user_id = $1::uuid AND EXISTS (
				SELECT 1 FROM import_queue
				WHERE user_id = $1::uuid AND queue_type = 'sport_conflict' AND status = 'pending'
				  AND metadata->>'activity_id' = $2::text)`, userID, activityID)
		return err
	})
	if err != nil {
		return fmt.Errorf("queue sport conflict: %w", err)
	}
	return nil
}
