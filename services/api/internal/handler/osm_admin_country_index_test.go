package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// countryIndexTestLockKey is the key the osm, database and migrations tests
// use to serialize tests that touch the country boundary index tables.
const countryIndexTestLockKey int64 = 0x7465737463696478

// This test commits to the shared test database: one synthetic
// osm_import_regions row and one country row of that region, both removed by
// the handler, and their index row, which the background refresh removes.
func TestDeleteOSMRegionRefreshesCountryIndexInBackground(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	defer db.Close()

	lockConn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire lock connection: %v", err)
	}
	defer lockConn.Release()
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock($1)`, countryIndexTestLockKey); err != nil {
		t.Fatalf("lock country index tests: %v", err)
	}
	defer lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, countryIndexTestLockKey)

	const (
		region = "country-index-delete-test"
		osmID  = 990200001
	)
	cleanup := func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM public.osm_import_regions WHERE region_id = $1`, region)
		_, _ = pool.Exec(context.Background(), `DELETE FROM public.osm_boundaries WHERE osm_id = $1`, osmID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM public.background_jobs WHERE job_type = 'osm_delete' AND entity_id = $1`, region)
		_, _ = osm.RefreshCountryBoundaryIndex(context.Background(), pool, true)
	}
	cleanup()
	defer cleanup()
	if _, err := pool.Exec(ctx, `
		INSERT INTO public.osm_import_regions (region_id, label, continent, categories, status)
		VALUES ($1, 'Test', 'test', '{}', 'imported')`, region); err != nil {
		t.Fatalf("insert region: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO public.osm_boundaries (osm_id, name, boundary_type, admin_level, source_region, geom)
		VALUES ($1, 'Deleteland', 'administrative', 2, $2,
		        ST_GeomFromText('POLYGON((-120 -47, -118 -47, -118 -45, -120 -45, -120 -47))', 4326))`, osmID, region); err != nil {
		t.Fatalf("insert country: %v", err)
	}
	if _, err := osm.RefreshCountryBoundaryIndex(ctx, pool, true); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	indexRows := func() int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM public.osm_country_boundary_sources WHERE osm_id = $1`, osmID).Scan(&n); err != nil {
			t.Fatalf("count index rows: %v", err)
		}
		return n
	}
	if indexRows() != 1 {
		t.Fatal("country row not indexed before the delete")
	}

	h := &Handler{DB: db, Config: &HandlerConfig{
		DeploymentProfile:       "full",
		DeploymentProfileSource: "env",
		StorageMode:             "local",
		StorageBackend:          "local",
		OSMDataDir:              t.TempDir(),
	}}
	req := withRouteParam(httptest.NewRequest(http.MethodDelete, "/api/v1/admin/osm-regions/"+region, nil), "regionID", region)
	rec := httptest.NewRecorder()
	h.DeleteOSMRegion(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	var jobStatus, jobUser string
	if err := pool.QueryRow(ctx, `
		SELECT status, user_id FROM public.background_jobs
		WHERE job_type = 'osm_delete' AND entity_id = $1`, region).Scan(&jobStatus, &jobUser); err != nil {
		t.Fatalf("osm_delete job row: %v", err)
	}
	if jobStatus != "completed" || jobUser != database.SystemJobUserID {
		t.Fatalf("osm_delete job = (%s, %s), want (completed, %s)", jobStatus, jobUser, database.SystemJobUserID)
	}

	deadline := time.Now().Add(30 * time.Second)
	for indexRows() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("index row of the removed country kept after deleting its region")
		}
		time.Sleep(100 * time.Millisecond)
	}
}
