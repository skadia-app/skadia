package handler

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// effortZonesEnv is a rider with one effort on each of n segments and a new
// zone that touches none of them.
type effortZonesEnv struct {
	*rvtEnv
	segments []string
}

func newEffortZonesEnv(t *testing.T, n int) *effortZonesEnv {
	t.Helper()
	e := &effortZonesEnv{rvtEnv: newRVTEnv(t)}
	owner := insertTestUser(t, e.pool)
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = e.pool.Exec(ctx, `DELETE FROM background_jobs WHERE user_id = $1`, e.userID)
		_, _ = e.pool.Exec(ctx, `DELETE FROM segment_efforts WHERE user_id = $1`, e.userID)
		_, _ = e.pool.Exec(ctx, `DELETE FROM segments WHERE created_by = $1`, owner)
	})
	start := time.Date(2026, 5, 14, 9, 30, 0, 0, time.UTC)
	activity := uuid.NewString()
	e.exec(`INSERT INTO activities (id, user_id, sport_type, sub_type, title, started_at, moving_time_s, elapsed_time_s, file_hash, visibility, enrichment_status)
		VALUES ($1, $2, 'cycling', 'mountain', 'Test ride', $3, 600, 600, $4, 'public', 'complete')`, activity, e.userID, start, "zones-"+activity)
	for range n {
		segment, version := uuid.NewString(), uuid.NewString()
		e.segments = append(e.segments, segment)
		e.exec(`INSERT INTO segments (id, created_by, name, sport_group, segment_type, visibility) VALUES ($1, $2, 'Test course', 'bike', 'standard', 'public')`, segment, owner)
		e.exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, valid_from_at, created_by)
			VALUES ($1, $2, 1, ST_GeomFromText('LINESTRING(10 0, 10.02 0)', 4326), CURRENT_DATE, NULL, $3)`, version, segment, owner)
		e.exec(`INSERT INTO segment_efforts (segment_id, segment_version_id, activity_id, user_id, started_at, elapsed_time_s, is_reverse,
				sport_type, sub_type, in_leaderboard, eligibility_policy_key, eligibility_source_hash, activity_trait_bucket_key, eligibility_policy_version)
			VALUES ($1, $2, $3, $4, $5, 60, false, 'cycling', 'mountain', true, 'legacy_leaderboard_bypass', 'test', 'test', 1)`,
			segment, version, activity, e.userID, start)
	}
	if _, _, err := e.h.DB.CreatePrivacyZone(e.ctx, e.userID, "Zone", 1, 11, 100, model.DefaultPrivacyZoneColor, "circle", nil); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *effortZonesEnv) shown() (n int) {
	e.t.Helper()
	for _, segment := range e.segments {
		efforts, err := e.h.DB.GetSegmentLeaderboard(e.ctx, segment, "", nil, "", "")
		if err != nil {
			e.t.Fatal(err)
		}
		n += len(efforts)
	}
	return n
}

func (e *effortZonesEnv) queued() int64 {
	e.t.Helper()
	n, err := e.h.DB.CountEffortZoneChecks(e.ctx, e.userID)
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

// work claims the job of the user and runs it.
func (e *effortZonesEnv) work(worker string) *database.LeaseJob {
	e.t.Helper()
	job, err := e.h.DB.ClaimUserLeaseJob(e.ctx, worker, e.userID, []string{database.JobTypeSegmentEffortZones}, time.Minute)
	if err != nil || job == nil {
		e.t.Fatalf("claimed %v, error %v", job, err)
	}
	if err := leaseJobHandlers[job.JobType](e.ctx, e.h, job, worker, time.Minute); err != nil {
		e.t.Fatal(err)
	}
	return job
}

func (e *effortZonesEnv) status(jobID string) (status string) {
	e.t.Helper()
	if err := e.pool.QueryRow(e.ctx, `SELECT status FROM background_jobs WHERE id = $1`, jobID).Scan(&status); err != nil {
		e.t.Fatal(err)
	}
	return status
}

func TestSegmentEffortZonesJob(t *testing.T) {
	e := newEffortZonesEnv(t, 5)
	if e.shown() != 0 || e.queued() != 5 {
		t.Fatalf("%d efforts shown, %d checks queued; want 0 and 5", e.shown(), e.queued())
	}
	// The one-time check of the segments does not change that.
	e.exec(`UPDATE segment_effort_zone_checks SET check_segments = true WHERE user_id = $1`, e.userID)
	setLeaseShortRunItems(t, 2)
	for i, want := range []int64{3, 1, 0} {
		job := e.work("worker")
		if got := e.queued(); got != want {
			t.Fatalf("run %d leaves %d checks, want %d", i, got, want)
		}
		// Other segments wait for the rest of the account.
		if want > 0 && (e.shown() != 0 || e.status(job.ID) != "running") {
			t.Fatalf("run %d: %d efforts shown, job %s", i, e.shown(), e.status(job.ID))
		}
	}
	if e.shown() != 5 {
		t.Errorf("%d efforts shown, want 5", e.shown())
	}
	var notifications int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM notifications WHERE user_id = $1`, e.userID).Scan(&notifications); err != nil {
		t.Fatal(err)
	}
	if notifications != 0 {
		t.Errorf("%d notifications for a job nobody started", notifications)
	}
}

// A second process takes over where the first one ended, and skips a segment
// that ended several of them.
func TestSegmentEffortZonesJobTakeover(t *testing.T) {
	e := newEffortZonesEnv(t, 3)
	types := []string{database.JobTypeSegmentEffortZones}
	die := func(worker, item string) {
		t.Helper()
		job, err := e.h.DB.ClaimUserLeaseJob(e.ctx, worker, e.userID, types, time.Minute)
		if err != nil || job == nil {
			t.Fatalf("claimed %v, error %v", job, err)
		}
		run := e.h.DB.StartLeaseRun(e.ctx, job, worker, time.Minute, func() database.LeaseState { return database.LeaseState{Progress: job.ProgressCurrent} })
		if _, err := run.Begin(item); err != nil {
			t.Fatal(err)
		}
		run.Close()
		e.exec(`UPDATE background_jobs SET lease_until = NOW() - interval '1 second' WHERE id = $1`, job.ID)
	}
	// One segment is done, but its row still there.
	check, err := e.h.DB.GetEffortZoneCheck(e.ctx, e.userID, e.segments[0])
	if err != nil || check == nil {
		t.Fatalf("check %v, error %v", check, err)
	}
	e.exec(`UPDATE segment_effort_zone_checks SET hold = false WHERE segment_id = $1`, e.segments[0])
	// The other two segments belong to the rider and are due for their one-time
	// check. Nobody knows whether the one that kept ending the process lies in a
	// zone; the other one does not.
	e.exec(`UPDATE segments SET created_by = $1 WHERE id = ANY($2::uuid[])`, e.userID, e.segments[1:])
	e.exec(`UPDATE segment_effort_zone_checks SET check_segments = true WHERE segment_id = ANY($1::uuid[])`, e.segments[1:])
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = e.pool.Exec(ctx, `DELETE FROM segment_efforts WHERE segment_id = ANY($1::uuid[])`, e.segments)
		_, _ = e.pool.Exec(ctx, `DELETE FROM segments WHERE id = ANY($1::uuid[])`, e.segments)
	})
	for range database.LeaseJobMaxCrashes {
		die("dead", e.segments[1])
	}
	job := e.work("alive")
	if status := e.status(job.ID); status != "completed" || e.queued() != 0 {
		t.Fatalf("job %s, %d checks left", status, e.queued())
	}
	if e.shown() != 2 {
		t.Errorf("%d efforts shown, want all but the one nobody could check", e.shown())
	}
	var inZone string
	if err := e.pool.QueryRow(e.ctx, `SELECT string_agg(segment_id::text, ',') FROM segment_efforts WHERE user_id = $1 AND in_privacy_zone`, e.userID).Scan(&inZone); err != nil {
		t.Fatal(err)
	}
	if inZone != e.segments[1] {
		t.Errorf("marked on %s, want %s", inZone, e.segments[1])
	}
	var visibilities []string
	if err := e.pool.QueryRow(e.ctx, `SELECT array_agg(visibility ORDER BY array_position($1::uuid[], id)) FROM segments WHERE id = ANY($1::uuid[])`,
		e.segments[1:]).Scan(&visibilities); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(visibilities, []string{"private", "public"}) {
		t.Errorf("segments of the rider are %v, want the unchecked one private", visibilities)
	}
}
