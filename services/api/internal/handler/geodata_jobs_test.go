package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
)

// A running geodata job of another type occupies the cluster-wide slot: a
// handler-started geodata job (enrichment retry, elevation import) inserts
// no row and answers 409.
func TestGeodataJobsAnswerConflictWhileSlotBusy(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, userID)
	})
	name := "blocking update"
	if _, err := db.InsertBackgroundJob(context.Background(), userID, "osm_update", nil, &name, 0); err != nil {
		t.Fatalf("insert blocking job: %v", err)
	}
	h := &Handler{DB: db}

	for _, jobType := range []string{"osm_enrichment", "dem_import"} {
		t.Run(jobType, func(t *testing.T) {
			jobName := "slot test"
			jobID, busy, err := h.insertGeodataJob(context.Background(), userID, jobType, nil, &jobName, 1)
			if err != nil {
				t.Fatalf("insert: %v", err)
			}
			if !busy || jobID != "" {
				t.Fatalf("busy = %v, job = %q; want busy without a job", busy, jobID)
			}
			rec := httptest.NewRecorder()
			writeGeodataBusy(rec, jobType)
			if rec.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409; body %s", rec.Code, rec.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode body: %v", err)
			}
			if body["status_code"] != "already_running" || body["error_code"] != "admin.jobs.already_running" {
				t.Fatalf("body = %v, want already_running codes", body)
			}
			var n int
			if err := pool.QueryRow(context.Background(),
				`SELECT count(*) FROM background_jobs WHERE user_id = $1 AND job_type = $2`, userID, jobType).Scan(&n); err != nil {
				t.Fatalf("count jobs: %v", err)
			}
			if n != 0 {
				t.Fatalf("%d %s rows inserted while the slot was busy", n, jobType)
			}
		})
	}
}

func TestDirectMapJobsBound(t *testing.T) {
	t.Setenv("SKADIA_WRITE_COVERAGE_TO_DB", "")
	admin := uuid.NewString()
	pool, _ := strict.OpenFresh(t, func(ctx context.Context, setup *pgxpool.Pool) error {
		if err := migrate.Run(ctx, setup); err != nil {
			return err
		}
		if _, err := setup.Exec(ctx, "INSERT INTO users (id,username,email,is_admin,registration_source) VALUES ($1,'operator','operator@example.invalid',true,'test')", admin); err != nil {
			return err
		}
		_, err := setup.Exec(ctx, "INSERT INTO dem.raster_tiles(source,resolution_m,rast) VALUES ('probe',1,ST_AddBand(ST_MakeEmptyRaster(2,2,0,0,1,-1,0,0,4326),'32BF'::text,1,0))")
		return err
	})
	ctx := t.Context()
	dsn := pool.Config().ConnString()
	db, err := database.NewSetup(ctx, dsn, "map-jobs", dbaccount.Strict)
	if err != nil {
		t.Fatal("setup pool")
	}
	defer db.Close()
	if err := db.StartRuntime(ctx, dsn); err != nil {
		t.Fatal("runtime pools")
	}
	h := &Handler{DB: db, Config: &HandlerConfig{}}
	jobs := dbaccount.System(ctx, dbaccount.Jobs)
	version, err := geodata.ReadVersion(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	var start time.Time
	if err := pool.QueryRow(jobs, "SELECT clock_timestamp()").Scan(&start); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"dem_import", "osm_enrichment"} {
		id, busy, err := h.insertGeodataJob(dbaccount.Authenticated(ctx, admin, true, true), admin, kind, nil, nil, 3)
		if busy || err != nil {
			t.Fatal(kind, busy, err)
		}
		if kind == "dem_import" {
			h.runDEMImportJob(id, "probe")
		} else {
			work, ok := h.jobContext(ctx, id, kind, "")
			if !ok {
				t.Fatal("missing map context")
			}
			h.runOSMEnrichment(work, id, "")
		}
		var done bool
		err = pool.QueryRow(jobs, "SELECT status='completed' AND progress_current=progress_total AND progress_total>0 AND phase<>'' FROM background_jobs WHERE id=$1", id).Scan(&done)
		if err != nil || !done || db.Accounts.Reports() != 0 {
			t.Fatal(kind, done, db.Accounts.ReportCounts(), err)
		}
	}
	if v, err := geodata.ReadVersion(ctx, pool); err != nil || v != version+2 {
		t.Fatal(v, version, err)
	}
	// A maintenance statement may return success after skipping a table.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var n int
		err := pool.QueryRow(jobs, `SELECT count(*) FROM pg_stat_all_tables WHERE last_analyze > $1 AND (
			(schemaname='dem' AND relname='raster_tiles' AND last_vacuum > $1 AND analyze_count >= 2)
			OR (schemaname='public' AND relname='osm_ways'))`, start).Scan(&n)
		if err != nil || time.Now().After(deadline) {
			t.Fatal("map maintenance", n, err)
		}
		if n == 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
}
