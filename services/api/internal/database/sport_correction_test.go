package database

import (
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestCorrectionReplacesTheOpenQuestion(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	id := pendingSportQuestion(t, db, user)
	if _, err := db.Pool.Exec(t.Context(), `UPDATE activities SET exclude_from_heatmap = true WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	correct := func(userID, reported string) (bool, error) {
		return db.ReportSportConflict(t.Context(), userID, id, map[string]any{
			"activity_id": id, "platform_source": "strava", "platform_sport": reported,
		}, &SportCorrection{SportType: reported, ParsedSportType: "cycling"})
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if ok, err := correct(user, "hiking"); err != nil || !ok {
				t.Errorf("corrected=%v err=%v", ok, err)
			}
		})
	}
	wg.Wait()
	var source, sportType, reference string
	var manual, excluded bool
	read := func() {
		t.Helper()
		if err := db.Pool.QueryRow(t.Context(), `SELECT q.metadata->>'platform_source', a.sport_type, a.parsed_sport_type, a.sport_type_is_manual, a.exclude_from_heatmap
			FROM activities a JOIN import_queue q ON q.metadata->>'activity_id' = a.id::text WHERE a.id = $1`, id).Scan(&source, &sportType, &reference, &manual, &excluded); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if pending, questions := sportQuestionState(t, db.Pool, user, id); !pending || questions != 1 {
		t.Fatalf("pending=%v questions=%d", pending, questions)
	}
	if source != "strava" || sportType != "hiking" || reference != "cycling" || !manual || !excluded {
		t.Fatalf("source=%s sport=%s reference=%s manual=%v excluded=%v", source, sportType, reference, manual, excluded)
	}
	// Another account can neither read nor change it.
	_, stranger := activitiesParentTestDB(t)
	if ok, err := correct(stranger, "running"); err == nil || ok {
		t.Fatalf("foreign correction: %v, %v", ok, err)
	}
	if _, err := db.UpdateActivity(t.Context(), id, user, &model.ActivityUpdate{IsElectric: new(true)}); err != nil {
		t.Fatal(err)
	}
	for _, reported := range []string{"hiking", "running"} {
		if ok, err := correct(user, reported); err != nil || ok {
			t.Fatalf("answered sport corrected to %s: %v, %v", reported, ok, err)
		}
	}
	if read(); sportType != "hiking" {
		t.Fatalf("sport=%s", sportType)
	}
}

func TestGroupSportAnswersMemberQuestions(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	first, second, other := pendingSportQuestion(t, db, user), pendingSportQuestion(t, db, user), pendingSportQuestion(t, db, user)
	group, err := db.CreateRecordingGroup(t.Context(), user, []string{first, second}, first, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		tuple     RecordingGroupSportTuple
		questions int
	}{
		{RecordingGroupSportTuple{}, 1},
		{RecordingGroupSportTuple{SportType: "hiking"}, 0},
	} {
		if _, err := db.SetRecordingGroupSportType(t.Context(), user, group.ID, step.tuple); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{first, second} {
			if pending, questions := sportQuestionState(t, db.Pool, user, id); pending != (step.questions > 0) || questions != step.questions {
				t.Fatalf("member after %+v: pending=%v questions=%d", step.tuple, pending, questions)
			}
		}
	}
	if pending, questions := sportQuestionState(t, db.Pool, user, other); !pending || questions != 1 {
		t.Fatalf("activity outside the group: pending=%v questions=%d", pending, questions)
	}
}

func TestGroupModifierAnswersMemberQuestionsAsForOneActivity(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	single, first, second := pendingSportQuestion(t, db, user), pendingSportQuestion(t, db, user), pendingSportQuestion(t, db, user)
	group, err := db.CreateRecordingGroup(t.Context(), user, []string{first, second}, first, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpdateActivity(t.Context(), single, user, &model.ActivityUpdate{IsIndoor: new(true)}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetRecordingGroupSportType(t.Context(), user, group.ID, RecordingGroupSportTuple{IsIndoor: new(true)}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{single, first, second} {
		if pending, questions := sportQuestionState(t, db.Pool, user, id); pending || questions != 0 {
			t.Fatalf("pending=%v questions=%d", pending, questions)
		}
	}
}

func TestParserMetricsKeepSportChosenMeanwhile(t *testing.T) {
	db, user := activitiesParentTestDB(t)
	start := time.Date(2025, 8, 10, 7, 0, 0, 0, time.UTC)
	data := &model.ActivityData{SportType: "cycling", StartedAt: start, EndedAt: start.Add(time.Hour), ElapsedTimeS: 3600}
	activity, err := db.InsertActivity(t.Context(), user, data)
	if err != nil {
		t.Fatal(err)
	}
	info, err := db.GetActivityReprocessInfo(t.Context(), activity.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpdateActivity(t.Context(), activity.ID, user, &model.ActivityUpdate{SportType: new("hiking"), SubType: new("")}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReplayParserMetrics(t.Context(), activity.ID, info, data, true, RecordingRows{}); err != nil {
		t.Fatal(err)
	}
	if !info.SportTypeIsManual || info.SportType != "hiking" {
		t.Fatalf("the caller continues with %s, chosen %v", info.SportType, info.SportTypeIsManual)
	}
	if stored, err := db.GetActivity(t.Context(), activity.ID); err != nil || stored.SportType != "hiking" {
		t.Fatalf("stored %+v, error %v", stored, err)
	}
}
