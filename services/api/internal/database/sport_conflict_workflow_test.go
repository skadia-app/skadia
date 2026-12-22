package database

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func pendingSportQuestion(t *testing.T, db *DB, userID string) string {
	t.Helper()
	activity, err := db.InsertActivity(t.Context(), userID, &model.ActivityData{
		SportType: "cycling", SubType: "road", StartedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReportSportConflict(t.Context(), userID, activity.ID, map[string]any{
		"activity_id": activity.ID, "platform_source": "garmin", "platform_sport": "running",
	}, nil); err != nil {
		t.Fatal(err)
	}
	return activity.ID
}

func sportQuestionState(t *testing.T, q Querier, userID, id string) (bool, int) {
	t.Helper()
	var pending bool
	var questions int
	if err := q.QueryRow(t.Context(), `SELECT sport_conflict_pending FROM activities WHERE id = $1 AND user_id = $2`, id, userID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if err := q.QueryRow(t.Context(), `SELECT count(*) FROM import_queue WHERE user_id = $1 AND queue_type = 'sport_conflict'
		AND metadata->>'activity_id' = $2 AND status = 'pending'`, userID, id).Scan(&questions); err != nil {
		t.Fatal(err)
	}
	return pending, questions
}

func TestSportAnswerCommitsAndRepeatsWithQueue(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	id := pendingSportQuestion(t, db, user)
	result, err := db.ResolveSportConflictWithResult(t.Context(), strings.ToUpper(id), user, &SportConflictResolution{IsElectric: new(true)})
	if err != nil || !result.Resolved || !result.Changed {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if pending, questions := sportQuestionState(t, db.Pool, user, id); pending || questions != 0 {
		t.Fatalf("pending=%v questions=%d", pending, questions)
	}
	result, err = db.ResolveSportConflictWithResult(t.Context(), strings.ToUpper(id), user, &SportConflictResolution{SportType: "running"})
	if err != nil || result.Resolved || result.Changed {
		t.Fatalf("repeat=%+v err=%v", result, err)
	}
	activity, err := db.GetActivity(t.Context(), id)
	if err != nil || activity.SportType != "cycling" || activity.SubType == nil || *activity.SubType != "road" {
		t.Fatalf("activity=%+v err=%v", activity, err)
	}
}

func TestSportAnswerRollbackKeepsQuestionAndActivity(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	id := pendingSportQuestion(t, db, user)
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	result, _, err := resolveSportConflictTx(t.Context(), tx, id, user, &SportConflictResolution{SportType: "running"})
	if err != nil || !result.Resolved || !result.Changed {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if pending, questions := sportQuestionState(t, tx, user, id); pending || questions != 0 {
		t.Fatalf("inside transaction pending=%v questions=%d", pending, questions)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if pending, questions := sportQuestionState(t, db.Pool, user, id); !pending || questions != 1 {
		t.Fatalf("after rollback pending=%v questions=%d", pending, questions)
	}
	activity, err := db.GetActivity(t.Context(), id)
	if err != nil || activity.SportType != "cycling" {
		t.Fatalf("activity=%+v err=%v", activity, err)
	}
}

func TestSportAnswerPartialValuesUseCurrentTuple(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	id := pendingSportQuestion(t, db, user)
	// Ordinary earlier edit has already committed before the answer is applied.
	if _, err := db.Pool.Exec(t.Context(), `UPDATE activities SET sport_type = 'running', sub_type = 'trail', is_electric = false WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	result, err := db.ResolveSportConflictWithResult(t.Context(), id, user, &SportConflictResolution{IsElectric: new(false)})
	if err != nil || !result.Resolved || result.Changed {
		t.Fatalf("unchanged partial answer result=%+v err=%v", result, err)
	}
	activity, err := db.GetActivity(t.Context(), id)
	if err != nil || activity.SportType != "running" || activity.SubType == nil || *activity.SubType != "trail" || activity.IsElectric {
		t.Fatalf("current tuple was replaced: %+v err=%v", activity, err)
	}
}

func TestManualSportEditResolvesQueueBeforeCommit(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	id := pendingSportQuestion(t, db, user)
	if _, err := db.UpdateActivity(t.Context(), id, user, &model.ActivityUpdate{SportType: new("running"), SubType: new("")}); err != nil {
		t.Fatal(err)
	}
	if pending, questions := sportQuestionState(t, db.Pool, user, id); pending || questions != 0 {
		t.Fatalf("pending=%v questions=%d", pending, questions)
	}
	for _, source := range []string{"garmin", "komoot", "strava"} {
		if _, err := db.ReportSportConflict(t.Context(), user, id, map[string]any{
			"activity_id": id, "platform_source": source, "platform_sport": "cycling",
		}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if pending, questions := sportQuestionState(t, db.Pool, user, id); pending || questions != 0 {
		t.Fatalf("manual choice reopened: pending=%v questions=%d", pending, questions)
	}
}

func TestManualMetadataSportRollbackIncludesQueue(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	id := pendingSportQuestion(t, db, user)
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := db.UpdateActivityMetadataTx(t.Context(), tx, strings.ToUpper(id), user, &model.ActivityUpdate{SportType: new("running"), SubType: new("")}); err != nil {
		t.Fatal(err)
	}
	if pending, questions := sportQuestionState(t, tx, user, id); pending || questions != 0 {
		t.Fatalf("inside transaction pending=%v questions=%d", pending, questions)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if pending, questions := sportQuestionState(t, db.Pool, user, id); !pending || questions != 1 {
		t.Fatalf("after rollback pending=%v questions=%d", pending, questions)
	}
}

func TestManualMetadataSportUppercaseCommitsAndRepeatsWithQueue(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	id := pendingSportQuestion(t, db, user)
	for attempt := range 2 {
		tx, err := db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background()) //nolint:errcheck
		activity, err := db.UpdateActivityMetadataTx(t.Context(), tx, strings.ToUpper(id), user, &model.ActivityUpdate{SportType: new("running"), SubType: new("")})
		if err != nil {
			t.Fatal(err)
		}
		if activity.ID != id || activity.SportType != "running" {
			t.Fatalf("attempt=%d activity=%+v", attempt, activity)
		}
		if pending, questions := sportQuestionState(t, tx, user, id); pending || questions != 0 {
			t.Fatalf("attempt=%d inside transaction pending=%v questions=%d", attempt, pending, questions)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if pending, questions := sportQuestionState(t, db.Pool, user, id); pending || questions != 0 {
			t.Fatalf("attempt=%d after commit pending=%v questions=%d", attempt, pending, questions)
		}
	}
}

func TestResolvedActivityRetryClosesOldPendingQuestion(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	id := pendingSportQuestion(t, db, user)
	if _, err := db.Pool.Exec(t.Context(), `UPDATE activities SET sport_conflict_pending = false WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	result, err := db.ResolveSportConflictWithResult(t.Context(), id, user, nil)
	if err != nil || result.Resolved || result.Changed {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if pending, questions := sportQuestionState(t, db.Pool, user, id); pending || questions != 0 {
		t.Fatalf("pending=%v questions=%d", pending, questions)
	}
}

func TestSportAnswerWithoutSportKeepsCurrentSubtype(t *testing.T) {
	for _, modifier := range []bool{false, true} {
		t.Run(map[bool]string{false: "subtype only", true: "modifier with subtype"}[modifier], func(t *testing.T) {
			db, user := activitiesParentTestDB(t)
			id := pendingSportQuestion(t, db, user)
			answer := &SportConflictResolution{SubType: "mountain"}
			if modifier {
				answer.IsElectric = new(true)
			}
			result, err := db.ResolveSportConflictWithResult(t.Context(), id, user, answer)
			if err != nil || !result.Resolved || result.Changed != modifier {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			activity, err := db.GetActivity(t.Context(), id)
			if err != nil || activity.SportType != "cycling" || activity.SubType == nil || *activity.SubType != "road" || activity.IsElectric != modifier {
				t.Fatalf("activity=%+v err=%v", activity, err)
			}
			if pending, questions := sportQuestionState(t, db.Pool, user, id); pending || questions != 0 {
				t.Fatalf("pending=%v questions=%d", pending, questions)
			}
		})
	}
}

func TestEditAnswersSportQuestionWithRecordedSport(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	recorded := &model.ActivityUpdate{SportType: new("cycling"), SubType: new("road")}
	for name, edit := range map[string]func(id string) error{
		"activity": func(id string) error {
			_, err := db.UpdateActivity(t.Context(), id, user, recorded)
			return err
		},
		"metadata": func(id string) error {
			return pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
				_, err := db.UpdateActivityMetadataTx(t.Context(), tx, id, user, recorded)
				return err
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			id := pendingSportQuestion(t, db, user)
			// The first edit answers the question, the second one repeats the answer.
			for range 2 {
				if err := edit(id); err != nil {
					t.Fatal(err)
				}
				activity, err := db.GetActivity(t.Context(), id)
				if err != nil || !activity.SportTypeIsManual || activity.SportConflictPending {
					t.Fatalf("chosen %v, pending %v, error %v", activity.SportTypeIsManual, activity.SportConflictPending, err)
				}
			}
		})
	}
}
