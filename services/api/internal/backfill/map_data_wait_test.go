package backfill

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
)

// runningJobRow inserts a running job row that is removed after the test.
func runningJobRow(t *testing.T, db *database.DB, jobType string, resourceClass *string) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := db.Pool.Exec(t.Context(), `
		INSERT INTO background_jobs (id, user_id, job_type, status, resource_class)
		VALUES ($1, 'backfill-wait-test', $2, 'running', $3)`, id, jobType, resourceClass); err != nil {
		t.Fatalf("insert running %s: %v", jobType, err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE id = $1`, id)
	})
	return id
}

// mapDataJob is a running job of the resource class geodata whose job type
// says nothing about map data.
func mapDataJob(t *testing.T, db *database.DB) string {
	t.Helper()
	class := database.ResourceClassGeodata
	return runningJobRow(t, db, "wait_test_job", &class)
}

func endJobRow(t *testing.T, db *database.DB, id string) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), `UPDATE background_jobs SET status = 'completed' WHERE id = $1`, id); err != nil {
		t.Fatalf("end job: %v", err)
	}
}

func jobStateOf(t *testing.T, db *database.DB, id string) JobState {
	t.Helper()
	var raw []byte
	if err := db.Pool.QueryRow(t.Context(), `SELECT metadata FROM background_jobs WHERE id = $1`, id).Scan(&raw); err != nil {
		t.Fatalf("read metadata: %v", err)
	}
	s, err := ReadJobState(raw)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func jobProgressOf(t *testing.T, db *database.DB, id string) (phase string, current, total int64) {
	t.Helper()
	if err := db.Pool.QueryRow(t.Context(), `
		SELECT COALESCE(phase, ''), COALESCE(progress_current, 0), COALESCE(progress_total, 0)
		  FROM background_jobs WHERE id = $1`, id).Scan(&phase, &current, &total); err != nil {
		t.Fatalf("read progress: %v", err)
	}
	return phase, current, total
}

func fastMapDataPoll(t *testing.T) {
	t.Helper()
	poll, retry := mapDataPoll, mapDataRetry
	mapDataPoll, mapDataRetry = 20*time.Millisecond, time.Millisecond
	t.Cleanup(func() { mapDataPoll, mapDataRetry = poll, retry })
}

// waitUntilMarked returns once the row says that its job waits. A run that
// ends before that did not wait.
func waitUntilMarked(t *testing.T, db *database.DB, id string, done <-chan error) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !jobStateOf(t, db, id).WaitingForMapData; {
		select {
		case err := <-done:
			t.Fatalf("the backfill ended beside a running map data job: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatal("the row never said that its job waits")
		}
	}
}

// Both backfills started beside a running map data job wait for it and then
// go on by themselves, with the activities there are at that time.
func TestBackfillsWaitForARunningMapDataJob(t *testing.T) {
	fastMapDataPoll(t)
	fixture, db := activityEnrichmentsTestDB(t), strictBackfillDB(t)
	for kind, run := range map[string]func(context.Context, string) error{
		ActivityEnrichmentsJobType: func(ctx context.Context, id string) error {
			return RunActivityEnrichmentsBackfill(ctx, db, noTrackSources, BackfillOptions{OwnedJobID: id})
		},
		ActivityCountriesJobType: func(ctx context.Context, id string) error {
			_, err := RunActivityCountriesBackfill(ctx, db, ActivityCountriesOptions{OwnedJobID: id})
			return err
		},
	} {
		t.Run(kind, func(t *testing.T) {
			mapData := mapDataJob(t, fixture)
			own := runningJobRow(t, fixture, kind, nil)
			done := make(chan error, 1)
			go func() { done <- run(t.Context(), own) }()
			waitUntilMarked(t, fixture, own, done)
			if phase, _, _ := jobProgressOf(t, fixture, own); phase != PhaseWaitingForMapData {
				t.Errorf("phase while waiting = %q", phase)
			}
			// What the start or an earlier process wrote is out of date by now.
			if _, err := fixture.Pool.Exec(t.Context(), `UPDATE background_jobs SET progress_current = 7000, progress_total = 9000 WHERE id = $1`, own); err != nil {
				t.Fatal(err)
			}

			// Arrives while the backfill waits.
			activity := insertBackfillTestActivity(t, fixture, insertBackfillTestUser(t, fixture), time.Now())
			if _, err := fixture.Pool.Exec(t.Context(), `UPDATE activities SET start_country_code = 'IT' WHERE id = $1`, activity); err != nil {
				t.Fatal(err)
			}
			endJobRow(t, fixture, mapData)

			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("backfill after the wait: %v", err)
				}
			case <-time.After(60 * time.Second):
				t.Fatal("the backfill did not go on after the map data job")
			}
			state := jobStateOf(t, fixture, own)
			if state.WaitingForMapData || state.WorkStartedAt == nil {
				t.Errorf("state after the wait: %+v, want no mark and the start of the work", state)
			}
			var processed int
			if err := fixture.Pool.QueryRow(t.Context(), `SELECT (metadata->>'processed')::int FROM background_jobs WHERE id = $1`, own).Scan(&processed); err != nil || processed < 1 {
				t.Errorf("processed %d activities (%v), want the one that arrived during the wait", processed, err)
			}
			if phase, current, total := jobProgressOf(t, fixture, own); phase != "" || total < 1 || total >= 7000 || current > total {
				t.Errorf("after the wait: phase %q, progress %d of %d, want no phase and the activities of now", phase, current, total)
			}
		})
	}
}

// A map data job that starts during a run stops it before the next activity.
func TestBackfillsWaitBetweenActivities(t *testing.T) {
	fastMapDataPoll(t)
	fixture, db := activityEnrichmentsTestDB(t), strictBackfillDB(t)
	mapDataJob(t, fixture)

	t.Run("enrichments", func(t *testing.T) {
		own := runningJobRow(t, fixture, ActivityEnrichmentsJobType, nil)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- runActivityEnrichmentsBackfill(ctx, db, noTrackSources, BackfillOptions{OwnedJobID: own},
				[]activityEnrichmentBackfillCandidate{{ActivityID: uuid.NewString(), UserID: uuid.NewString()}})
		}()
		waitUntilMarked(t, fixture, own, done)
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("stopped while waiting: %v, want context.Canceled", err)
		}
		if !jobStateOf(t, fixture, own).WaitingForMapData {
			t.Error("the mark is gone; the process that takes the job over needs it")
		}
	})
	t.Run("countries", func(t *testing.T) {
		store := &fakeCountryStore{candidates: countryCandidates(3), waitErrAt: 2}
		res, _, _, err := runActivityCountriesBackfill(t.Context(), store, ActivityCountriesOptions{}, 0)
		if !errors.Is(err, errFakeWait) || res.Processed != 1 || len(store.calls) != 1 {
			t.Fatalf("processed %d, calls %v, err %v, want a stop before the second activity", res.Processed, store.calls, err)
		}
	})
}

// A dry run only counts: it answers at once.
func TestDryRunDoesNotWaitForMapData(t *testing.T) {
	db := activityEnrichmentsTestDB(t)
	mapDataJob(t, db)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := RunActivityEnrichmentsBackfill(ctx, strictBackfillDB(t), noTrackSources, BackfillOptions{DryRun: true}); err != nil {
		t.Fatalf("dry run beside a map data job: %v", err)
	}
}

// The start of the work is written once per wait: a run taken over without a
// new wait keeps it, or its age would never reach the limit for takeovers.
func TestStartOfWorkIsKeptWithoutANewWait(t *testing.T) {
	db := activityEnrichmentsTestDB(t)
	strictDB := strictBackfillDB(t)
	own := runningJobRow(t, db, ActivityEnrichmentsJobType, nil)

	if err := startAfterMapData(t.Context(), strictDB, own, nil); err != nil {
		t.Fatal(err)
	}
	if s := jobStateOf(t, db, own); s.WorkStartedAt != nil {
		t.Fatalf("a run that never waited has a start of work: %v", s.WorkStartedAt)
	}
	if _, err := db.Pool.Exec(t.Context(), `UPDATE background_jobs SET metadata = '{"force": true, "waiting_for_map_data": true}' WHERE id = $1`, own); err != nil {
		t.Fatal(err)
	}
	if err := startAfterMapData(t.Context(), strictDB, own, nil); err != nil {
		t.Fatal(err)
	}
	first := jobStateOf(t, db, own)
	if first.WaitingForMapData || first.WorkStartedAt == nil || first.Force == nil || !*first.Force {
		t.Fatalf("state after a taken-over wait: %+v", first)
	}
	if err := startAfterMapData(t.Context(), strictDB, own, nil); err != nil {
		t.Fatal(err)
	}
	if again := jobStateOf(t, db, own); again.WorkStartedAt == nil || !again.WorkStartedAt.Equal(*first.WorkStartedAt) {
		t.Fatalf("start of work moved from %v to %v", first.WorkStartedAt, again.WorkStartedAt)
	}
}

// A failed look is repeated: one failure costs a run of hours nothing, and
// failures in between do not add up. Only a lasting one ends the run.
func TestWaitForMapDataRepeatsAFailedCheck(t *testing.T) {
	fastMapDataPoll(t)
	db := strictBackfillDB(t)
	errDown := errors.New("connection refused")
	calls := 0
	failing := func(times int) ReadyFunc {
		calls = 0
		return func(context.Context) error {
			calls++
			if calls <= times {
				return errDown
			}
			return nil
		}
	}
	if err := waitForMapData(t.Context(), db, "", failing(mapDataTries-1)); err != nil || calls != mapDataTries {
		t.Fatalf("after %d failures: %v (%d looks), want to go on", mapDataTries-1, err, calls)
	}
	if err := waitForMapData(t.Context(), db, "", failing(mapDataTries)); !errors.Is(err, errDown) || calls != mapDataTries {
		t.Fatalf("after %d failures: %v (%d looks), want the error", mapDataTries, err, calls)
	}
	ctx, cancel := context.WithCancel(t.Context())
	stopped := waitForMapData(ctx, db, "", func(context.Context) error { cancel(); return errDown })
	if !errors.Is(stopped, context.Canceled) {
		t.Fatalf("stopped during a failure: %v, want context.Canceled", stopped)
	}
}

// The track sources are asked for each activity after the check, so tiles
// built during the wait are used.
func TestEnrichmentSourcesAreReadAfterTheCheck(t *testing.T) {
	db := strictBackfillDB(t)
	var order []string
	err := runActivityEnrichmentsBackfill(t.Context(), db,
		func() enrichment.TrackSources { order = append(order, "sources"); return noTrackSources() },
		BackfillOptions{Ready: func(context.Context) error { order = append(order, "ready"); return nil }},
		[]activityEnrichmentBackfillCandidate{{ActivityID: uuid.NewString(), UserID: uuid.NewString()}})
	if err != nil {
		t.Logf("unknown activity: %v", err)
	}
	if !slices.Equal(order, []string{"ready", "sources"}) {
		t.Fatalf("order = %v, want the check, then the sources", order)
	}
}
