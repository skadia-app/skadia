package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// ImportDEM starts a background job that runs ANALYZE and VACUUM on
// dem.raster_tiles after a manual raster2pgsql import and optionally adds
// the raster constraints. Admin only; the job holds the geodata slot (409
// while another geodata job runs).
//
// POST /api/v1/admin/dem/import
//
// Optional request body (all fields optional):
//
//	{
//	  "source": "eea10"        // label for log output
//	}
//
// Response: 202 Accepted  { "job_id": "<uuid>" }
//
// Typical workflow:
//  1. scripts/dem-import.sh <source> <dir>   → loads GeoTIFFs into the database via raster2pgsql
//  2. POST /api/v1/admin/dem/import          → ANALYZE + raster constraints in the background
func (h *Handler) ImportDEM(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeatureAvailable(w, r, capabilities.KeyDEMCorrection) || !h.requireAdminWork(w, r) {
		return
	}

	var req struct {
		Source string `json:"source"`
	}
	// Body is optional — ignore decode errors gracefully
	if r.ContentLength > 0 {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	if req.Source == "" {
		req.Source = "unknown"
	}

	jobName := fmt.Sprintf("DEM-Import (%s)", req.Source)
	// 3 phases: analyze → overview → vacuum
	jobID, busy, err := h.insertGeodataJob(r.Context(), userID, "dem_import", nil, &jobName, 3)
	if err != nil {
		slog.Error("dem import: failed to insert background job", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "could not create background job", r.URL.Path)
		return
	}
	if busy {
		writeGeodataBusy(w, "dem_import")
		return
	}

	// Tracked by the shutdown registry, so an orderly stop waits for it and
	// reports it as not drained when it outlives the wait. The job is not
	// cancellable: it ignores the registry's context and runs to its end.
	shutdown.Go(jobID, func(context.Context) { h.runDEMImportJob(jobID, req.Source) })

	httputil.WriteJSON(w, http.StatusAccepted, map[string]string{"job_id": jobID})
}

func (h *Handler) runDEMImportJob(jobID, source string) {
	ctx, ok := h.jobContext(context.Background(), jobID, "dem_import", "")
	if !ok {
		return
	}
	reporter := h.mapJobReporter(ctx, jobID)
	pool := reporter.db.Pool
	structure := dbaccount.MapStructure(ctx)
	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("dem import job panicked", "panic", rec, "job_id", jobID)
			reporter.Fail("")
		}
	}()

	slog.Info("dem import: starting post-import maintenance", "job_id", jobID, "source", source)
	// The elevation rows were loaded before this job: whatever its outcome,
	// readers that remember missing cells look again.
	defer h.recordGeodataChange(pool, geodataChange{kinds: []geodata.ReloadKind{geodata.ReloadElevation}})

	reporter.SetPhase("analyze")
	if _, err := pool.Exec(structure, "ANALYZE dem.raster_tiles"); err != nil {
		slog.Error("dem import: ANALYZE failed", "error", err, "job_id", jobID)
		reporter.Fail("")
		return
	}
	reporter.SetProgress(1)

	reporter.SetPhase("overview")
	_, err := pool.Exec(structure, `
		SELECT AddRasterConstraints('dem', 'raster_tiles', 'rast', TRUE, TRUE, TRUE, TRUE, TRUE, TRUE, FALSE, TRUE, TRUE, TRUE, TRUE, TRUE)
	`)
	if err != nil {
		// Constraints may already exist or the table may be empty.
		slog.Warn("dem import: AddRasterConstraints skipped", "error", err, "job_id", jobID)
	}
	reporter.SetProgress(2)

	reporter.SetPhase("vacuum")
	// VACUUM must run outside a transaction. Keep the child process in legacy mode.
	if h.DB.Accounts.Enabled() {
		_, err = pool.Exec(structure, "VACUUM ANALYZE dem.raster_tiles")
	} else {
		err = runVacuumAnalyzeDEM(ctx, h.childApplicationName())
	}
	if err != nil {
		slog.Warn("dem import: VACUUM ANALYZE skipped", "error", err, "job_id", jobID)
	}
	reporter.SetProgress(3)

	slog.Info("dem import: post-import maintenance complete", "job_id", jobID, "source", source)
	reporter.Complete()
}

// childApplicationName is the application_name of the pool's sessions; a
// server process opens its pool with its task worker's name. Child
// processes that open their own database sessions pass it on (PGAPPNAME),
// so that their sessions count as this worker's. "" when the pool sets none.
func (h *Handler) childApplicationName() string {
	if h == nil || h.DB == nil || h.DB.Pool == nil {
		return ""
	}
	return h.DB.Pool.Config().ConnConfig.RuntimeParams["application_name"]
}

// runVacuumAnalyzeDEM runs VACUUM ANALYZE through a psql child process,
// since VACUUM cannot run inside a pgx transaction. appName, when set,
// becomes the child's application_name (PGAPPNAME).
func runVacuumAnalyzeDEM(ctx context.Context, appName string) error {
	// DATABASE_URL aus Umgebung lesen (wird beim API-Start gesetzt).
	// Fallback: leerer String → psql nutzt PGDATABASE etc.
	dbURL := os.Getenv("DATABASE_URL")

	args := []string{"-c", "VACUUM ANALYZE dem.raster_tiles;"}
	if dbURL != "" {
		args = append([]string{dbURL}, args...)
	}
	cmd := exec.CommandContext(ctx, "psql", args...)
	cmd.Env = psqlChildEnv(os.Environ(), appName)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("psql VACUUM ANALYZE: %w (output: %s)", err, string(out))
	}
	return nil
}

// psqlChildEnv returns env with PGAPPNAME set to appName (replacing any
// inherited value); env unchanged when appName is empty.
func psqlChildEnv(env []string, appName string) []string {
	if appName == "" {
		return env
	}
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, "PGAPPNAME=") {
			out = append(out, entry)
		}
	}
	return append(out, "PGAPPNAME="+appName)
}
