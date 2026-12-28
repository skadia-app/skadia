package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
)

func patchLoadProfile(t *testing.T, h *Handler, user, body string, status int) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPatch, "/api/v1/settings/profile", strings.NewReader(body))
	w := httptest.NewRecorder()
	h.PatchProfile(w, withUserCtx(r, user))
	if w.Code != status {
		t.Fatalf("patch %s: %d %s, want %d", body, w.Code, w.Body.String(), status)
	}
}

func runLoadJob(t *testing.T, h *Handler, user string) {
	t.Helper()
	job, err := h.DB.ClaimUserLeaseJob(t.Context(), "worker", user, []string{database.JobTypeLoadRecompute}, time.Minute)
	if err != nil || job == nil {
		t.Fatalf("claim training load: %v, %v", job, err)
	}
	if err := leaseJobHandlers[job.JobType](t.Context(), h, job, job.LockedBy, time.Minute); err != nil {
		t.Fatal(err)
	}
}

type onLoadPublished func(string)

func (f onLoadPublished) PublishAnalyticsInvalidate(user string) error {
	f(user)
	return nil
}

func TestProfileLoadChanges(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: testdb.Open(t)}
	h := &Handler{DB: db, PMC: &pmc.Service{DB: db}}
	user, other := insertTestUser(t, db.Pool), insertTestUser(t, db.Pool)
	testdb.CleanupUserJobs(t, db.Pool, user)
	if _, err := db.Pool.Exec(ctx, `INSERT INTO activities(user_id,sport_type,fit_sport_id,started_at,moving_time_s,avg_power_w,computed_tss)
          VALUES($1,'cycling',2,now()-interval '2 days',3600,150,99),($2,'cycling',2,now()-interval '2 days',3600,150,99)`, user, other); err != nil {
		t.Fatal(err)
	}
	patchLoadProfile(t, h, user, `{"ftp_w":250}`, 200)
	check := func(id string, want float64) {
		t.Helper()
		var got float64
		if err := db.Pool.QueryRow(ctx, "SELECT computed_tss FROM activities WHERE user_id=$1", id).Scan(&got); err != nil || got != want {
			t.Fatalf("TSS %v, want %v, error %v", got, want, err)
		}
	}
	// A second connection changes the profile after the last write but
	// before the worker can finish its job.
	peer := &Handler{DB: &database.DB{Pool: testdb.Open(t)}}
	h.AnalyticsInvalidator = onLoadPublished(func(account string) {
		if account != user {
			t.Fatalf("published for a different account: %s", account)
		}
		check(user, 36)
		patchLoadProfile(t, peer, user, `{"ftp_w":275}`, 200)
		patchLoadProfile(t, peer, user, `{"ftp_w":300}`, 200)
	})
	runLoadJob(t, h, user)
	h.AnalyticsInvalidator = nil
	runLoadJob(t, h, user)
	check(user, 25)
	check(other, 99)
	var daily float64
	if err := db.Pool.QueryRow(ctx, `SELECT sum(tss) FROM pmc_daily WHERE user_id=$1 AND sport_group='__combined__'`, user).Scan(&daily); err != nil || daily != 25 {
		t.Fatalf("daily load %v, want 25, error %v", daily, err)
	}
	noJob := func() {
		t.Helper()
		if id, err := db.GetRunningBackgroundJobID(ctx, user, database.JobTypeLoadRecompute); err != nil || id != "" {
			t.Fatalf("unexpected job %q, error %v", id, err)
		}
	}
	noJob()
	patchLoadProfile(t, h, user, `{"ftp_w":300,"gender":"F","height_cm":170,"weight_kg":70}`, 200)
	noJob()
	patchLoadProfile(t, h, user, `{"ftp_w":null}`, 200)
	runLoadJob(t, h, user)
	check(user, 56.25)
	patchLoadProfile(t, h, user, `{"ftp_w":null}`, 200)
	noJob()
	for _, body := range []string{`{"ftp_w":200}`, `{"ftp_w":null}`} {
		patchLoadProfile(t, h, user, body, 200)
		noJob()
	}
	for _, body := range []string{`{"birth_date":"1990-02-01"}`, `{"birth_date":null}`, `{"lthr_bpm":160}`, `{"resting_hr_bpm":52}`, `{"max_hr_bpm":180}`} {
		patchLoadProfile(t, h, user, body, 200)
		runLoadJob(t, h, user)
	}
	if raised, err := db.RaiseDetectedMaxHR(ctx, user, 185); err != nil || !raised {
		t.Fatal("raise masked estimate", err)
	}
	patchLoadProfile(t, h, user, `{"birth_date":"1980-02-01"}`, 200)
	noJob()
	patchLoadProfile(t, h, user, `{"max_hr_bpm":null}`, 200)
	runLoadJob(t, h, user)
	if raised, err := db.RaiseDetectedMaxHR(ctx, user, 190); err != nil || !raised {
		t.Fatal("raise estimate", err)
	}
	runLoadJob(t, h, user)
	if raised, err := db.RaiseDetectedMaxHR(ctx, user, 190); err != nil || raised {
		t.Fatal("same estimate", err)
	}
	noJob()
}

func TestProfileLoadQueueFailure(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	user := insertTestUser(t, db.Pool)
	h := &Handler{DB: &database.DB{Pool: testdb.OpenFailing(t, "INSERT INTO background_jobs")}, PMC: &pmc.Service{DB: db}}
	patchLoadProfile(t, h, user, `{"ftp_w":250}`, 500)
	if p, err := db.GetUserProfile(t.Context(), user); err != nil || p.FtpW != nil {
		t.Fatalf("failed scheduling left a new threshold: %+v, %v", p, err)
	}
}

func TestProfileLoadWaitsForImport(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: testdb.Open(t)}
	user := insertTestUser(t, db.Pool)
	testdb.CleanupUserJobs(t, db.Pool, user)
	h := &Handler{DB: db, PMC: &pmc.Service{DB: db}}
	id, err := db.CreateGarminImportJob(ctx, user, "archive.zip")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetUserProfileFieldsIfNull(ctx, user, &model.UserProfileImport{RunningFTP: 300}); err != nil {
		t.Fatal(err)
	}
	runLoadJob(t, h, user)
	var delayed bool
	if err := db.Pool.QueryRow(ctx, `SELECT locked_by IS NULL AND lease_until IS NOT NULL FROM background_jobs
 WHERE user_id=$1 AND job_type=$2 AND status='running'`, user, database.JobTypeLoadRecompute).Scan(&delayed); err != nil || !delayed {
		t.Fatalf("expected deferred job, got %v, %v", delayed, err)
	}
	if err := db.CompleteGarminImportJob(ctx, id, database.ImportJobOutcome{}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE background_jobs SET lease_until=now()-interval '1 second' WHERE user_id=$1 AND job_type=$2`, user, database.JobTypeLoadRecompute); err != nil {
		t.Fatal(err)
	}
	runLoadJob(t, h, user)
	if err := db.SetUserProfileFieldsIfNull(ctx, user, &model.UserProfileImport{RunningFTP: 325}); err != nil {
		t.Fatal(err)
	}
	if id, err := db.GetRunningBackgroundJobID(ctx, user, database.JobTypeLoadRecompute); err != nil || id != "" {
		t.Fatalf("reimport scheduled another job %q, error %v", id, err)
	}
}

func TestProfileLoadZonePriority(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: testdb.Open(t)}
	user := insertTestUser(t, db.Pool)
	testdb.CleanupUserJobs(t, db.Pool, user)
	h := &Handler{DB: db, PMC: &pmc.Service{DB: db}}
	z := &model.TrainingZone{UserID: user, Sport: model.FITSportRunning, ZoneType: model.ZoneTypePower, FunctionalThresholdPower: new(int32(250)), ZoneNames: []string{"easy", "hard"}, ZoneHighs: []float64{200, 400}}
	if err := db.UpsertTrainingZonesManual(ctx, z); err != nil {
		t.Fatal(err)
	}
	runLoadJob(t, h, user)
	z.ZoneHighs[0] = 210
	if err := db.UpsertTrainingZonesManual(ctx, z); err != nil {
		t.Fatal(err)
	}
	if err := db.SetUserProfileFieldsIfNull(ctx, user, &model.UserProfileImport{RunningFTP: 300}); err != nil {
		t.Fatal(err)
	}
	if id, err := db.GetRunningBackgroundJobID(ctx, user, database.JobTypeLoadRecompute); err != nil || id != "" {
		t.Fatalf("unchanged effective zone scheduled job %q, error %v", id, err)
	}
}

func TestProfileLoadRollbackOtherWriters(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: testdb.Open(t)}
	user := insertTestUser(t, db.Pool)
	failing := &database.DB{Pool: testdb.OpenFailing(t, "INSERT INTO background_jobs")}
	if err := failing.UpsertTrainingZonesManual(ctx, &model.TrainingZone{UserID: user, Sport: model.FITSportRunning, ZoneType: model.ZoneTypePower, FunctionalThresholdPower: new(int32(300)), ZoneNames: []string{"easy", "hard"}, ZoneHighs: []float64{200, 400}}); err == nil {
		t.Fatal("saved zones without a job")
	}
	if err := failing.SetUserProfileFieldsIfNull(ctx, user, &model.UserProfileImport{FTP: 250, RunningFTP: 300}); err == nil {
		t.Fatal("saved imported thresholds without a job")
	}
	if zones, err := db.GetTrainingZones(ctx, user, nil, nil); err != nil || len(zones) != 0 {
		t.Fatalf("zones after rollback: %v, %v", zones, err)
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO activities(user_id,sport_type,started_at,max_heart_rate) VALUES($1,'cycling',now(),187)`, user); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	(&Handler{DB: failing}).DetectMaxHR(w, withUserCtx(httptest.NewRequest("POST", "/", nil), user))
	if w.Code != 500 {
		t.Fatalf("detection returned %d, want 500", w.Code)
	}
	if p, err := db.GetUserProfile(ctx, user); err != nil || p.FtpW != nil || p.MaxHrDetectedBpm != nil {
		t.Fatalf("profile after rollback: %+v, %v", p, err)
	}
}

func TestProfileLoadImportRetriesSchedulingFailure(t *testing.T) {
	attempts := 0
	pool := hookedTestPool(t, queryHook{text: "INSERT INTO background_jobs", fail: func(string) bool { attempts++; return attempts == 1 }})
	user := insertTestUser(t, pool)
	testdb.CleanupUserJobs(t, pool, user)
	db := &database.DB{Pool: pool}
	if err := db.SetUserProfileFieldsIfNull(t.Context(), user, &model.UserProfileImport{FTP: 250}); err != nil {
		t.Fatal(err)
	}
	if p, err := db.GetUserProfile(t.Context(), user); err != nil || p.FtpW == nil || *p.FtpW != 250 || attempts != 2 {
		t.Fatalf("profile %+v, attempts %d, error %v", p, attempts, err)
	}
}

func TestProfileLoadOldWorker(t *testing.T) {
	ctx := t.Context()
	db := &database.DB{Pool: testdb.Open(t)}
	user := insertTestUser(t, db.Pool)
	testdb.CleanupUserJobs(t, db.Pool, user)
	if _, err := db.Pool.Exec(ctx, `INSERT INTO activities(user_id,sport_type,started_at) VALUES($1,'cycling',now())`, user); err != nil {
		t.Fatal(err)
	}
	id, ok, err := db.InsertBackgroundJobGuarded(ctx, user, database.JobTypeLoadRecompute, nil, nil, 0)
	if err != nil || !ok {
		t.Fatal("seed old job", err)
	}
	patchLoadProfile(t, &Handler{DB: db}, user, `{"ftp_w":250}`, 200)
	var queued bool
	if err := db.Pool.QueryRow(ctx, `SELECT run_params IS NULL AND EXISTS(SELECT FROM activity_derived_recompute_queue WHERE user_id=$2::uuid AND recompute_derived)
        FROM background_jobs WHERE id=$1 AND status='running'`, id, user).Scan(&queued); err != nil || !queued {
		t.Fatalf("old job preserved and fallback queued: %v, %v", queued, err)
	}
}

func TestProfileLoadInterruptedWorker(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	db := &database.DB{Pool: testdb.Open(t)}
	user := insertTestUser(t, db.Pool)
	testdb.CleanupUserJobs(t, db.Pool, user)
	if _, err := db.Pool.Exec(ctx, `INSERT INTO activities(user_id,sport_type,fit_sport_id,started_at,moving_time_s,avg_power_w)
        VALUES($1,'cycling',2,now(),3600,150)`, user); err != nil {
		t.Fatal(err)
	}
	stopping := &database.DB{Pool: hookedTestPool(t, queryHook{text: "FROM training_zones", onStart: cancel})}
	h := &Handler{DB: db, PMC: &pmc.Service{DB: stopping}}
	patchLoadProfile(t, h, user, `{"ftp_w":250}`, 200)
	job, err := db.ClaimUserLeaseJob(ctx, "worker", user, []string{database.JobTypeLoadRecompute}, time.Minute)
	if err != nil || job == nil {
		t.Fatal("claim", err)
	}
	newLeaseJobRunner(h).run(ctx, job, job.LockedBy)
	var queued int
	if err := db.Pool.QueryRow(t.Context(), "SELECT count(*) FROM activity_derived_recompute_queue WHERE user_id=$1", user).Scan(&queued); err != nil || queued != 0 || ctx.Err() == nil {
		t.Fatalf("interrupted run queued %d, query %v, context %v", queued, err, ctx.Err())
	}
	h.PMC.DB = db
	runLoadJob(t, h, user)
	var load float64
	if err := db.Pool.QueryRow(t.Context(), "SELECT computed_tss FROM activities WHERE user_id=$1", user).Scan(&load); err != nil || load != 36 {
		t.Fatalf("load after restart %v, error %v", load, err)
	}
}

func TestProfileLoadNotificationsPreserveOrigin(t *testing.T) {
	for _, manual := range []bool{false, true} {
		ctx := t.Context()
		db := &database.DB{Pool: testdb.Open(t)}
		user := insertTestUser(t, db.Pool)
		testdb.CleanupUserJobs(t, db.Pool, user)
		h := &Handler{DB: db, PMC: &pmc.Service{DB: db}}
		if manual {
			if _, created, err := h.startLoadRecompute(ctx, user); err != nil || !created {
				t.Fatal("start manual job", err)
			}
		} else {
			patchLoadProfile(t, h, user, `{"ftp_w":250}`, 200)
		}
		h.AnalyticsInvalidator = onLoadPublished(func(string) {
			patchLoadProfile(t, h, user, `{"ftp_w":275}`, 200)
		})
		runLoadJob(t, h, user)
		h.AnalyticsInvalidator = nil
		runLoadJob(t, h, user)
		jobs, err := db.ListActiveBackgroundJobs(ctx, user, false, nil)
		if err != nil || len(jobs) != 1 || jobs[0].Status != "completed" || (jobs[0].Params["automatic"] == true) == manual {
			t.Fatalf("manual %v, job list %+v, error %v", manual, jobs, err)
		}
		var notified bool
		if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM notifications WHERE user_id=$1 AND category='job' AND data->'params'->>'jobType'=$2)`, user, database.JobTypeLoadRecompute).Scan(&notified); err != nil || notified != manual {
			t.Fatalf("manual %v, notified %v, error %v", manual, notified, err)
		}
	}
}
