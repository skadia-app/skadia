package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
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
	Closed   int64 // number of questions the decision has closed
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
	var recheckUsers, manual []string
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
			manual = manualEditFields(&model.ActivityUpdate{IsElectric: answer.IsElectric, IsIndoor: answer.IsIndoor, IsVirtual: answer.IsVirtual})
			result.Changed = answer.SportType != currentSport || answer.SubType != currentSubType ||
				(answer.IsElectric != nil && *answer.IsElectric != electric) ||
				(answer.IsIndoor != nil && *answer.IsIndoor != indoor) ||
				(answer.IsVirtual != nil && *answer.IsVirtual != virtual)
			query = `UPDATE activities SET sport_type=$1, sub_type=NULLIF($2,''),
				is_electric=COALESCE($3,is_electric), is_indoor=COALESCE($4,is_indoor),
				is_virtual=COALESCE($5,is_virtual),
				exclude_from_heatmap=` + HeatmapExclusionSQL("", "$5::boolean") + `,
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
		if err := MarkManualFieldsTx(ctx, tx, userID, []string{activityID}, manual); err != nil {
			return SportConflictResult{}, nil, err
		}
	}
	// Also close an older question on an already-resolved retry. The ID above
	// is canonical even when the normal request used uppercase UUID text.
	var err error
	if result.Closed, err = resolveImportQueueByActivity(ctx, tx, userID, activityID); err != nil {
		return SportConflictResult{}, nil, err
	}
	return result, recheckUsers, nil
}

// SportQuestionsRule decides whether the open questions about the sport of an
// activity can be closed. A question that cannot be read is nil.
type SportQuestionsRule func(questions []*model.SportConflictMeta, activity *model.ActivitySummary) bool

// CloseSettledSportQuestions closes the open sport questions of all activities
// of the user for which settled holds; the activities keep their sport. It
// returns the number of closed questions, also together with an error.
func (db *DB) CloseSettledSportQuestions(ctx context.Context, userID string, settled SportQuestionsRule) (int64, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT id::text FROM activities
		WHERE user_id = $1 AND id::text IN (
			SELECT metadata->>'activity_id' FROM import_queue
			WHERE user_id = $1 AND `+openSportQuestionSQL+`)`, userID)
	if err != nil {
		return 0, fmt.Errorf("query activities with a sport question: %w", err)
	}
	activityIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("query activities with a sport question: %w", err)
	}
	var closed int64
	for _, activityID := range activityIDs {
		var result SportConflictResult
		var recheckUsers []string
		if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			var err error
			result, recheckUsers, err = closeSettledSportQuestionsTx(ctx, tx, userID, activityID, settled)
			return err
		}); err != nil {
			return closed, fmt.Errorf("close settled sport questions: %w", err)
		}
		closed += result.Closed
		db.StartQueuedRecompute(ctx, recheckUsers...)
	}
	return closed, nil
}

// closeSettledSportQuestionsTx asks settled about the state behind the locks: a
// sync can have replaced a question or changed the sport since any earlier read.
func closeSettledSportQuestionsTx(ctx context.Context, tx pgx.Tx, userID, activityID string, settled SportQuestionsRule) (SportConflictResult, []string, error) {
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return SportConflictResult{}, nil, err
	}
	var activity model.ActivitySummary
	if err := tx.QueryRow(ctx, `SELECT `+activitySummarySQL("a")+`
		FROM activities a WHERE a.id = $1 AND a.user_id = $2 FOR UPDATE OF a`, activityID, userID).
		Scan(activitySummaryDest(&activity)...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SportConflictResult{}, nil, nil
		}
		return SportConflictResult{}, nil, err
	}
	rows, err := tx.Query(ctx, `SELECT metadata FROM import_queue WHERE `+pendingSportQuestionSQL, userID, activityID)
	if err != nil {
		return SportConflictResult{}, nil, err
	}
	questions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*model.SportConflictMeta, error) {
		var raw []byte
		err := row.Scan(&raw)
		return model.ParseSportConflictMeta(raw), err
	})
	if err != nil || !settled(questions, &activity) {
		return SportConflictResult{}, nil, err
	}
	return resolveSportConflictTx(ctx, tx, activityID, userID, nil)
}

// SportCorrection is the sport an activity keeps although its recording names
// another one.
type SportCorrection struct {
	SportType  string
	SubType    string
	IsElectric bool
	IsIndoor   bool
	IsVirtual  bool
	// The sport of the recording, the reference for later edits. If empty,
	// the stored reference stays.
	ParsedSportType string
	ParsedSubType   string
	// Recording is the parsed original of the activity. If set, the moving
	// time follows the sport. That of a trimmed or split activity always does.
	Recording *model.ActivityData
}

// ReportSportConflict adds the question which sport an activity has to the
// import queue, flags the activity and applies the correction, if any, in one
// transaction. It reports whether a correction was written.
//
// An activity has at most one pending question. A correction brings its own
// question and replaces an older one. What the same service reported is
// neither asked nor applied again once the user has answered, and a sport the
// user has chosen stays. A corrected sport counts as chosen, so later imports,
// rules and reprocessing keep it; until the user answers, only another
// correction can replace it.
func (db *DB) ReportSportConflict(ctx context.Context, userID, activityID string, metadata map[string]any, correction *SportCorrection) (bool, error) {
	return db.settleSport(ctx, func(tx pgx.Tx) (SportSettlement, error) {
		return db.ReportSportConflictTx(ctx, tx, userID, activityID, metadata, correction)
	})
}

// ReportSportConflictTx is ReportSportConflict within a transaction. The caller
// passes the result to AfterSportSettlement once it has committed.
func (db *DB) ReportSportConflictTx(ctx context.Context, tx pgx.Tx, userID, activityID string, metadata map[string]any, correction *SportCorrection) (SportSettlement, error) {
	metadata = maps.Clone(metadata)
	if correction != nil {
		metadata[correctedKey] = true
	}
	raw, err := json.Marshal(metadata)
	if err != nil {
		return SportSettlement{}, fmt.Errorf("report sport conflict: %w", err)
	}
	return db.settleReportedSportTx(ctx, tx, userID, activityID, metadata, correction, true, func() error {
		if correction != nil {
			if err := deletePendingSportQuestion(ctx, tx, userID, activityID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO import_queue (user_id, queue_type, original_filename, content_type, metadata)
			SELECT $1::uuid, 'sport_conflict', '', '', $3::jsonb
			WHERE NOT EXISTS (SELECT 1 FROM import_queue WHERE `+pendingSportQuestionSQL+`)`,
			userID, activityID, raw); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE activities SET sport_conflict_pending = true
			WHERE id = $1 AND user_id = $2 AND NOT sport_conflict_pending`, activityID, userID)
		return err
	})
}

// SettleReportedSport gives an activity a sport that needs no question,
// because the service and the recording do not contradict each other. It
// withdraws an open correction and drops the pending question. As with
// ReportSportConflict, what the user has settled stays. It reports whether the
// sport was written.
func (db *DB) SettleReportedSport(ctx context.Context, userID, activityID string, metadata map[string]any, agreed *SportCorrection) (bool, error) {
	return db.settleSport(ctx, func(tx pgx.Tx) (SportSettlement, error) {
		return db.SettleReportedSportTx(ctx, tx, userID, activityID, metadata, agreed)
	})
}

// SettleReportedSportTx is SettleReportedSport within a transaction. The caller
// passes the result to AfterSportSettlement once it has committed.
func (db *DB) SettleReportedSportTx(ctx context.Context, tx pgx.Tx, userID, activityID string, metadata map[string]any, agreed *SportCorrection) (SportSettlement, error) {
	return db.settleReportedSportTx(ctx, tx, userID, activityID, metadata, agreed, false, func() error {
		return deletePendingSportQuestion(ctx, tx, userID, activityID)
	})
}

// SportSettlement is what settling a reported sport has changed.
type SportSettlement struct {
	written      bool
	recheckUsers []string
	totals       TotalsChange
}

// settleSport runs settle in a transaction of its own. It reports whether the
// sport was written, also together with an error if only the work after the
// commit failed.
func (db *DB) settleSport(ctx context.Context, settle func(pgx.Tx) (SportSettlement, error)) (bool, error) {
	var change SportSettlement
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) (err error) {
		change, err = settle(tx)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("settle reported sport: %w", err)
	}
	return change.written, db.AfterSportSettlement(ctx, change)
}

// AfterSportSettlement does what follows from a changed sport after the commit.
func (db *DB) AfterSportSettlement(ctx context.Context, change SportSettlement) error {
	db.StartQueuedRecompute(ctx, change.recheckUsers...)
	if err := db.AfterTotalsChange(ctx, change.totals); err != nil {
		return fmt.Errorf("settle reported sport: %w", err)
	}
	return nil
}

// settleReportedSportTx updates the question about an activity's sport with
// question and writes the sport, if any, unless the user has settled what the
// service reports. open tells whether the question stays open.
func (db *DB) settleReportedSportTx(ctx context.Context, tx pgx.Tx, userID, activityID string, metadata map[string]any, sport *SportCorrection, open bool, question func() error) (change SportSettlement, err error) {
	platform := maps.Clone(metadata)
	maps.DeleteFunc(platform, func(key string, _ any) bool { return !strings.HasPrefix(key, "platform_") })
	reported, err := json.Marshal(platform)
	if err != nil {
		return change, err
	}
	if sport != nil {
		if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
			return change, err
		}
		// The import holds the lock that a trim or split also needs.
		edited, err := IsWindowEdited(ctx, tx, activityID)
		if err != nil {
			return change, err
		}
		if sport.Recording != nil || edited {
			// Lock order of the totals: streams, decisions, activity.
			if err := LockActivityStreamsTx(ctx, tx, activityID); err != nil {
				return change, err
			}
			if _, err := loadValueRowsForUpdate(ctx, tx, activityID); err != nil {
				return change, err
			}
		}
	}
	settled, err := lockSportQuestionTx(ctx, tx, userID, activityID, reported, sport != nil)
	if err != nil || settled {
		return change, err
	}
	if err := question(); err != nil || sport == nil {
		return change, err
	}
	change.written = true
	if change.recheckUsers, err = correctSportTx(ctx, tx, userID, activityID, sport, open); err != nil {
		return change, err
	}
	change.totals, err = db.correctMovingTimeTx(ctx, tx, userID, activityID, sport)
	return change, err
}

// correctMovingTimeTx applies the sport to the moving time of the recording, or
// of the part of it that an edited activity covers.
func (db *DB) correctMovingTimeTx(ctx context.Context, tx pgx.Tx, userID, activityID string, sport *SportCorrection) (TotalsChange, error) {
	file, _, err := recordingMovingTimeTx(ctx, tx, userID, activityID, sport)
	if err != nil {
		return TotalsChange{}, err
	}
	if file == nil {
		return TotalsChange{}, nil
	}
	change, err := db.ApplyActivityTotalsTx(ctx, tx, activityID, TotalsOptions{File: file})
	if err != nil {
		return change, err
	}
	return change, retireMovingTimeRequestTx(ctx, tx, userID, activityID, file)
}

// recordingMovingTimeTx gives an edit window precedence over the full recording.
// Even an empty window must never fall back to points outside the edit.
func recordingMovingTimeTx(ctx context.Context, tx pgx.Tx, userID, activityID string, sport *SportCorrection) (*FileTotals, bool, error) {
	file, edited, err := windowMovingTimeTx(ctx, tx, userID, activityID, sport.SportType, sport.SubType)
	if err != nil {
		return nil, edited, err
	}
	if !edited && sport.Recording != nil {
		recording := *sport.Recording
		activityutil.RecomputeMovingTimeForSport(&recording, sport.SportType, sport.SubType)
		file = FileTotalsFromData(&recording)
		if file != nil {
			file.Only = []valuecheck.Metric{valuecheck.MetricMovingTime}
		}
	}
	return file, edited, nil
}

// openSportQuestionSQL selects the sport questions nobody has answered yet.
const openSportQuestionSQL = `queue_type = 'sport_conflict' AND status = 'pending'`

// pendingSportQuestionSQL selects the open question of user $1 about the sport
// of activity $2.
const pendingSportQuestionSQL = `user_id = $1::uuid AND ` + openSportQuestionSQL + `
	AND metadata->>'activity_id' = $2::uuid::text`

func deletePendingSportQuestion(ctx context.Context, tx pgx.Tx, userID, activityID string) error {
	_, err := tx.Exec(ctx, `DELETE FROM import_queue
		WHERE `+pendingSportQuestionSQL, userID, activityID)
	return err
}

// CopySportQuestionTx asks the open question about the sport of an activity
// for its copy as well.
func CopySportQuestionTx(ctx context.Context, tx pgx.Tx, userID, activityID, copyID string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO import_queue (user_id, queue_type, original_filename, content_type, metadata)
		SELECT user_id, queue_type, original_filename, content_type, jsonb_set(metadata, '{activity_id}', to_jsonb($3::uuid::text))
		FROM import_queue
		WHERE `+pendingSportQuestionSQL, userID, activityID, copyID)
	if err != nil {
		return fmt.Errorf("copy sport question: %w", err)
	}
	return nil
}

// correctedKey marks a question whose activity already has the reported
// sport. Without it, a manual sport next to an open question is the user's.
const correctedKey = "corrected"

// lockSportQuestionTx locks the activity and reports whether the user has
// settled what is reported. Parallel imports wait here and then see each
// other's question.
func lockSportQuestionTx(ctx context.Context, tx pgx.Tx, userID, activityID string, reported []byte, corrects bool) (settled bool, err error) {
	var manual, pending bool
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(sport_type_is_manual, false), sport_conflict_pending
		FROM activities WHERE user_id = $1 AND id = $2 FOR UPDATE`,
		userID, activityID).Scan(&manual, &pending); err != nil {
		return false, err
	}
	if manual && !corrects {
		return true, nil
	}
	var corrected, answered bool
	err = tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM import_queue
			WHERE `+pendingSportQuestionSQL+` AND metadata @> '{"`+correctedKey+`": true}'), EXISTS (
			SELECT 1 FROM import_queue
			WHERE user_id = $1 AND queue_type = 'sport_conflict' AND status <> 'pending'
			  AND metadata->>'activity_id' = $2::uuid::text AND metadata @> $3::jsonb)`,
		userID, activityID, reported).Scan(&corrected, &answered)
	return answered || manual && (!pending || !corrected), err
}

// correctSportTx needs the activity row lock. An open correction counts as
// chosen, a settled sport leaves neither choice nor question. The heatmap
// exclusion is never lifted, because the user can have set it as well.
func correctSportTx(ctx context.Context, tx pgx.Tx, userID, activityID string, c *SportCorrection, open bool) ([]string, error) {
	return watchValueCheckInputsTx(ctx, tx, activityID, userID, func() error {
		_, err := tx.Exec(ctx, `UPDATE activities SET
			parsed_sub_type = CASE WHEN $8 <> '' THEN NULLIF($9,'') WHEN parsed_sport_type IS NULL THEN sub_type ELSE parsed_sub_type END,
			parsed_sport_type = COALESCE(NULLIF($8,''), parsed_sport_type, sport_type),
			sport_type=$3, sub_type=NULLIF($4,''), is_electric=$5, is_indoor=$6, is_virtual=$7,
			sport_type_is_manual=$10, sport_conflict_pending=$10
			WHERE id=$1 AND user_id=$2`,
			activityID, userID, c.SportType, c.SubType, c.IsElectric, c.IsIndoor, c.IsVirtual, c.ParsedSportType, c.ParsedSubType, open)
		return err
	})
}
