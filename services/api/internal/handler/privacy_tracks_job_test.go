package handler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func claimPrivacyTracks(t *testing.T, h *Handler, userID, worker string) *database.LeaseJob {
	t.Helper()
	job, err := h.DB.ClaimUserLeaseJob(t.Context(), worker, userID, []string{database.JobTypePrivacyTracks}, time.Minute)
	if err != nil || job == nil {
		t.Fatalf("claim track job: %v, %v", job, err)
	}
	return job
}

func runPrivacyTracks(t *testing.T, h *Handler, userID string) {
	t.Helper()
	job := claimPrivacyTracks(t, h, userID, "next")
	if err := leaseJobHandlers[job.JobType](t.Context(), h, job, job.LockedBy, time.Minute); err != nil {
		t.Fatal(err)
	}
}

func TestPrivacyTracksJob(t *testing.T) {
	for _, interrupt := range []bool{false, true} {
		name := "new request during refresh"
		if interrupt {
			name = "takeover after mask commit"
		}
		t.Run(name, func(t *testing.T) {
			e := newRVTEnv(t)
			e.srCleanupJobs()
			db, ctx := e.h.DB, t.Context()
			id := uuid.NewString()
			e.exec(`INSERT INTO activities(id,user_id,sport_type,started_at,has_gps) VALUES ($1,$2,'cycling',now(),true)`, id, e.userID)
			if err := db.InsertTrack(ctx, id, []model.TrackPoint{{Lat: 1, Lng: 10}, {Lat: 1, Lng: 10.001}}); err != nil {
				t.Fatal(err)
			}
			if err := db.RebuildActivityHeatmapAtomic(ctx, e.userID, id); err != nil {
				t.Fatal(err)
			}
			testdb.AssertTrackMasked(t, e.pool, id, false)
			z, _, err := db.CreatePrivacyZone(ctx, e.userID, "Zone", 1, 10, 50, model.DefaultPrivacyZoneColor, "circle", nil)
			if err != nil {
				t.Fatal(err)
			}
			before, _, err := db.PrivacyTrackRequest(ctx, e.userID)
			if err != nil || before.IsZero() {
				t.Fatalf("first request %v, %v", before, err)
			}
			if _, _, err := db.UpdatePrivacyZone(ctx, z.ID, e.userID, &model.PrivacyZoneUpdate{RadiusM: new(300)}); err != nil {
				t.Fatal(err)
			}
			after, _, err := db.PrivacyTrackRequest(ctx, e.userID)
			if err != nil || !after.After(before) {
				t.Fatalf("request after update %v, want after %v, %v", after, before, err)
			}
			tx, err := e.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx) //nolint:errcheck
			// The job waits for the request after it has committed the masks.
			if _, err := tx.Exec(ctx, `SELECT FROM privacy_track_refreshes WHERE user_id = $1 FOR UPDATE`, e.userID); err != nil {
				t.Fatal(err)
			}
			job := claimPrivacyTracks(t, e.h, e.userID, "first")
			work, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- leaseJobHandlers[job.JobType](work, e.h, job, job.LockedBy, time.Minute) }()
			waitForBlocked(t, e.pool, tx.Conn().PgConn().PID())
			if interrupt {
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Fatalf("interrupted worker: %v", err)
				}
				e.exec(`UPDATE background_jobs SET lease_until=now()-interval '1 second' WHERE id=$1`, job.ID)
			} else if _, err := database.ChangePrivacyZonesTx(ctx, tx, e.userID, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `DELETE FROM user_privacy_zones WHERE id = $1`, z.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if !interrupt {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				testdb.AssertTrackMasked(t, e.pool, id, true)
			}
			runPrivacyTracks(t, e.h, e.userID)
			testdb.AssertTrackMasked(t, e.pool, id, interrupt)
			if n := e.srCount(`SELECT count(*) FROM privacy_track_refreshes WHERE user_id=$1`, e.userID); n != 0 {
				t.Fatalf("pending after success: %d", n)
			}
			if interrupt {
				if _, _, err := db.UpdatePrivacyZone(ctx, z.ID, e.userID, &model.PrivacyZoneUpdate{Name: new("Renamed"), Color: new("#112233")}); err != nil {
					t.Fatal(err)
				}
			}
			if n := e.srCount(`SELECT count(*) FROM background_jobs WHERE user_id=$1 AND job_type=$2 AND status='running'`, e.userID, database.JobTypePrivacyTracks); n != 0 {
				t.Fatal("unexpected follow-up job")
			}
		})
	}
}

func TestPrivacyTracksJobCrashLimit(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	db, ctx := e.h.DB, t.Context()
	z, _, err := db.CreatePrivacyZone(ctx, e.userID, "Zone", 1, 10, 50, model.DefaultPrivacyZoneColor, "circle", nil)
	if err != nil {
		t.Fatal(err)
	}
	at, _, err := db.PrivacyTrackRequest(ctx, e.userID)
	if err != nil {
		t.Fatal(err)
	}
	crash := func() {
		e.exec(`UPDATE background_jobs SET lease_claims=$3,lease_item=$4 WHERE user_id=$1 AND job_type=$2 AND status='running'`, e.userID, database.JobTypePrivacyTracks, database.LeaseJobMaxCrashes, at.UTC().Format(time.RFC3339Nano))
	}
	crash()
	runPrivacyTracks(t, e.h, e.userID)
	if e.srCount(`SELECT attempts FROM privacy_track_refreshes WHERE user_id=$1 AND last_error IS NOT NULL`, e.userID) != 3 {
		t.Fatal("repeated crashes must exhaust the request")
	}
	if err := db.DeletePrivacyZone(ctx, z.ID, e.userID); err != nil {
		t.Fatal(err)
	}
	// An old version's crash history cannot exhaust a newer request.
	crash()
	runPrivacyTracks(t, e.h, e.userID)
	runPrivacyTracks(t, e.h, e.userID)
	if e.srCount(`SELECT count(*) FROM privacy_track_refreshes WHERE user_id=$1`, e.userID) != 0 {
		t.Fatal("new request not completed")
	}
}

// The last failure is committed, but the worker dies before closing the job.
func TestPrivacyTracksJobInterruptedAfterLastFailure(t *testing.T) {
	e := newRVTEnv(t)
	e.srCleanupJobs()
	db, ctx := e.h.DB, t.Context()
	polygon := `{"type":"Polygon","coordinates":[[[10.0000000004,1],[10.01,1],[10.01,1.01],[10.0000000004,1]]]}`
	zone, _, err := db.CreatePrivacyZone(ctx, e.userID, "Zone", 1, 10, 300, model.DefaultPrivacyZoneColor, "polygon", &polygon)
	if err != nil {
		t.Fatal(err)
	}
	job := claimPrivacyTracks(t, e.h, e.userID, "first")
	e.exec(`UPDATE privacy_track_refreshes SET attempts=3,last_error='failed' WHERE user_id=$1`, e.userID)
	e.exec(`UPDATE background_jobs SET lease_until=now()-interval '1 second' WHERE id=$1`, job.ID)
	runPrivacyTracks(t, e.h, e.userID)
	if e.srCount(`SELECT count(*) FROM background_jobs WHERE id=$1 AND status='failed'`, job.ID) != 1 {
		t.Fatal("takeover reported success after the last failure")
	}

	// A metadata-only edit from the editor leaves the original vertices
	// and the exhausted request untouched, even when the response rounded them.
	before, _, err := db.PrivacyTrackRequest(ctx, e.userID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.UpdatePrivacyZone(ctx, zone.ID, e.userID, &model.PrivacyZoneUpdate{Name: new("Changed"), Color: new("#112233")}); err != nil {
		t.Fatal(err)
	}
	after, exhausted, err := db.PrivacyTrackRequest(ctx, e.userID)
	if err != nil || !exhausted || !after.Equal(before) {
		t.Fatalf("metadata edit changed failed request: %v, %v, %v", after, exhausted, err)
	}
}
