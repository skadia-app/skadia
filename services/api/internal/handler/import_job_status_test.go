package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func importJobStatusRequest(h *Handler, source, userID, jobID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/import/"+source+"/jobs/"+jobID, nil)
	route := chi.NewRouteContext()
	route.URLParams.Add("id", jobID)
	ctx := context.WithValue(req.Context(), chi.RouteCtxKey, route)
	req = req.WithContext(context.WithValue(ctx, middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	if source == "garmin" {
		h.GetGarminImportJob(rr, req)
	} else {
		h.GetStravaImportJob(rr, req)
	}
	return rr
}

func TestExportImportJobUnavailable(t *testing.T) {
	// A closed pool produces a real database read error without opening a connection.
	pool, err := pgxpool.New(context.Background(), "host=127.0.0.1 port=1 dbname=skadia_test_000000000000 user=test")
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	h := &Handler{DB: &database.DB{Pool: pool}}
	for _, source := range []string{"garmin", "strava"} {
		t.Run(source, func(t *testing.T) {
			rr := importJobStatusRequest(h, source, uuid.NewString(), uuid.NewString())
			if rr.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500; body %s", rr.Code, rr.Body.String())
			}
			if strings.Contains(rr.Body.String(), "closed pool") {
				t.Fatal("response exposed database internals")
			}
		})
	}
}

func TestExportImportJobFoundAndMissing(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}
	ctx := context.Background()
	userID := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, email_verified, registration_source)
 VALUES ($1, $2, $3, true, 'test')`, userID, "import-"+userID, "import-"+userID+"@example.com"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID) })
	for _, source := range []string{"garmin", "strava"} {
		t.Run(source, func(t *testing.T) {
			rr := importJobStatusRequest(h, source, userID, uuid.NewString())
			if rr.Code != http.StatusNotFound {
				t.Fatalf("missing status = %d, want 404; body %s", rr.Code, rr.Body.String())
			}
			create := db.CreateGarminImportJob
			if source == "strava" {
				create = db.CreateStravaImportJob
			}
			id, err := create(ctx, userID, "synthetic-export")
			if err != nil {
				t.Fatal(err)
			}
			rr = importJobStatusRequest(h, source, userID, id)
			if rr.Code != http.StatusOK {
				t.Fatalf("found status = %d, want 200; body %s", rr.Code, rr.Body.String())
			}
		})
	}
}

// A run with errors that achieved nothing is a failed job, and the counts per
// kind of item stay readable either way.
func TestExportImportJobReportsOutcome(t *testing.T) {
	pool := testdb.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool}}
	ctx := t.Context()
	userID := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, email_verified, registration_source)
 VALUES ($1, $2, $3, true, 'test')`, userID, "import-"+userID, "import-"+userID+"@example.com"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID) })
	note := importutil.ReviewNote{Reason: importutil.ReviewPartPlace, Count: 2, Names: []string{"Chain"}}
	for source, cb := range map[string]importJobCallbacks{"garmin": h.garminJobCallbacks(), "strava": h.stravaJobCallbacks()} {
		for _, tc := range []struct {
			status string
			report importutil.RunReport
		}{
			{"completed", importutil.RunReport{Kinds: []importutil.KindResult{{Kind: "gear", Failed: 1}, {Kind: "parts", Created: 2, Review: []importutil.ReviewNote{note}}}, Errors: []string{"gear/gear row 1: database error"}}},
			{"failed", importutil.RunReport{Kinds: []importutil.KindResult{{Kind: "gear", Failed: 1}}, Errors: []string{"gear/gear row 1: database error"}}},
			{"completed", importutil.RunReport{Kinds: []importutil.KindResult{{Kind: "gear"}}}},
		} {
			id, err := cb.createJob(ctx, userID, "synthetic-export")
			if err != nil {
				t.Fatal(err)
			}
			if !cb.finish(ctx, id, tc.report, nil) {
				t.Fatal("run did not end")
			}
			var job struct {
				Status  string                  `json:"status"`
				Results []importutil.KindResult `json:"module_results"`
				Errors  []string                `json:"errors"`
			}
			if err := json.Unmarshal(importJobStatusRequest(h, source, userID, id).Body.Bytes(), &job); err != nil {
				t.Fatal(err)
			}
			if job.Status != tc.status || !reflect.DeepEqual(job.Results, tc.report.Kinds) || !reflect.DeepEqual(job.Errors, tc.report.Errors) {
				t.Fatalf("%s job: %+v, want %s %+v", source, job, tc.status, tc.report)
			}
		}
	}
}
