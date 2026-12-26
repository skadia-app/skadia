package handler

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestStravaPrivacyZonesImportCompletesBeforeTrackRefresh(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	ctx := context.Background()

	userID := insertTestUser(t, pool)
	cleanupUserJobsAndNotifs(t, db, userID)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM strava_import_jobs WHERE user_id = $1`, userID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM user_privacy_zones WHERE user_id = $1`, userID)
	})

	// Seed an existing tracked activity so RecomputeAllTrackPublic must UPDATE activity_tracks.
	act, err := db.InsertActivity(ctx, userID, &model.ActivityData{
		Title:        "Seed Track",
		SportType:    "cycling",
		StartedAt:    time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC),
		ElapsedTimeS: 120,
		HasGPS:       true,
		StartLat:     46.0,
		StartLng:     8.000,
		EndLat:       46.0,
		EndLng:       8.030,
	})
	if err != nil {
		t.Fatalf("InsertActivity: %v", err)
	}
	if err := db.InsertTrack(ctx, act.ID, []model.TrackPoint{
		{Lat: 46.0, Lng: 8.000},
		{Lat: 46.0, Lng: 8.015},
		{Lat: 46.0, Lng: 8.030},
	}); err != nil {
		t.Fatalf("InsertTrack: %v", err)
	}

	// Install a trigger that fails UPDATE OF track_public on activity_tracks.
	fn := "fail_job_track_public_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	if _, err := pool.Exec(ctx, `
		CREATE FUNCTION `+fn+`() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'synthetic private detail' USING ERRCODE = '55P03';
		END;
		$$;
		CREATE TRIGGER `+fn+` BEFORE UPDATE OF track_public ON activity_tracks
		FOR EACH ROW WHEN (NEW.activity_id='`+act.ID+`'::uuid) EXECUTE FUNCTION `+fn+`();`); err != nil {
		t.Fatalf("install failure trigger: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS `+fn+` ON activity_tracks; DROP FUNCTION IF EXISTS `+fn+`();`); err != nil {
			t.Error(err)
		}
	})

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	w, err := zw.Create("privacy_zones.csv")
	if err != nil {
		t.Fatalf("create privacy_zones.csv: %v", err)
	}
	if _, err := w.Write([]byte("Adresse,Radius,Breitengrad & Längengrad\nStart Zone,\"0,40 Kilometer\",\"46.000000, 8.000000\"\n")); err != nil {
		t.Fatalf("write privacy_zones.csv: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}

	h := &Handler{
		Config: &HandlerConfig{DeploymentProfile: "full"},
		DB:     db,
	}

	dir := uploadZipScanAsUser(t, h.UploadStravaZIPScan, "/api/v1/import/strava/upload-zip-scan", userID, zipBuf.Bytes())
	startRec := postJSONAsUser(h.StartStravaImport, "/api/v1/import/strava/start", userID, map[string]any{
		"source_path": dir,
		"modules":     []string{"privacy_zones"},
	})
	if startRec.Code != http.StatusAccepted {
		t.Fatalf("StartStravaImport status = %d, want 202 (body=%s)", startRec.Code, startRec.Body.String())
	}
	var startResp struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(startRec.Body.Bytes(), &startResp); err != nil || startResp.JobID == "" {
		t.Fatalf("decode job_id: %v", err)
	}

	job := waitForImportJobTerminal(t, h.GetStravaImportJob, "/api/v1/import/strava/jobs/{id}", "/api/v1/import/strava/jobs/", userID, startResp.JobID)
	if job["status"] != "completed" {
		t.Fatalf("job status = %v, want completed (job=%+v)", job["status"], job)
	}

	// A transient lock conflict leaves the request intact. Replace it with
	// a persistent error and make the delayed lease available immediately.
	logs := captureLogs(t)
	for n := 1; n <= 2; n++ {
		runPrivacyTracks(t, h, userID)
		var retries int
		if err := pool.QueryRow(ctx, `SELECT (metadata->>'lease_retries')::int FROM background_jobs WHERE user_id=$1 AND job_type=$2 AND status='running'`, userID, database.JobTypePrivacyTracks).Scan(&retries); err != nil || retries != n {
			t.Fatalf("transient failure %d: retries=%d, %v", n, retries, err)
		}
		if _, err := pool.Exec(ctx, `UPDATE background_jobs SET lease_until=NULL WHERE user_id=$1 AND job_type=$2 AND status='running'`, userID, database.JobTypePrivacyTracks); err != nil {
			t.Fatal(err)
		}
	}
	var untouched bool
	if err := pool.QueryRow(ctx, `SELECT attempts=0 AND last_error IS NULL FROM privacy_track_refreshes WHERE user_id=$1`, userID).Scan(&untouched); err != nil || !untouched {
		t.Fatalf("transient error counted: %v, %v", untouched, err)
	}
	if _, err := pool.Exec(ctx, `CREATE OR REPLACE FUNCTION `+fn+`() RETURNS trigger LANGUAGE plpgsql AS $$
      BEGIN RAISE EXCEPTION 'synthetic private detail'; END; $$;`); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= 3; attempt++ {
		runPrivacyTracks(t, h, userID)
		var attempts int
		if err := pool.QueryRow(ctx, `SELECT attempts FROM privacy_track_refreshes WHERE user_id=$1 AND last_error IS NOT NULL AND last_error NOT LIKE '%synthetic private detail%' `, userID).Scan(&attempts); err != nil || attempts != attempt {
			t.Fatalf("attempt %d: stored %d, error %v", attempt, attempts, err)
		}
	}
	if strings.Contains(logs.String(), "synthetic private detail") {
		t.Fatal("log contained raw database error")
	}
	if _, err := db.EnsurePrivacyTrackJobs(ctx); err != nil {
		t.Fatal(err)
	}
	if job, err := db.ClaimUserLeaseJob(ctx, "fourth", userID, []string{database.JobTypePrivacyTracks}, time.Minute); err != nil || job != nil {
		t.Fatalf("unexpected fourth attempt %v, %v", job, err)
	}
	if _, err := pool.Exec(ctx, "DROP TRIGGER "+fn+" ON activity_tracks"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.CreatePrivacyZone(ctx, userID, "End", 46, 8.03, 400, model.DefaultPrivacyZoneColor, "circle", nil); err != nil {
		t.Fatal(err)
	}
	runPrivacyTracks(t, h, userID)
	var refreshed bool
	if err := pool.QueryRow(ctx, `SELECT track_public IS NOT NULL AND NOT ST_IsEmpty(track_public)
 AND EXISTS(SELECT FROM heatmap_points WHERE activity_id=$1)
 AND NOT EXISTS(SELECT FROM privacy_track_refreshes WHERE user_id=$2)
 FROM activity_tracks WHERE activity_id=$1`, act.ID, userID).Scan(&refreshed); err != nil || !refreshed {
		t.Fatalf("refresh after a new change: %v, %v", refreshed, err)
	}
}
