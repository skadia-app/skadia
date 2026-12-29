package handler

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// GeodataReloader reloads the geodata readers of this process
// (*geodata.Reloader).
type GeodataReloader interface {
	Reload(ctx context.Context, kind geodata.ReloadKind) error
	VersionBumped(ctx context.Context, v int64)
}

var _ GeodataReloader = (*geodata.Reloader)(nil)

// geodataBumpTimeout bounds the bump of geodata.version and the scan of
// the segment inventory after an expert job.
const geodataBumpTimeout = time.Minute

// geodataChange is what an expert job changed.
type geodataChange struct {
	kinds    []geodata.ReloadKind // readers of this process to reload
	segments bool                 // segment files: record the segment inventory again
}

// recordGeodataChange is called when an expert job that writes OSM tables or
// geodata files ended, whatever its outcome (a failed or stopped job may
// have written part of its output). It reloads the readers of the kinds in
// this process, records the segment inventory again when segment files
// changed (the area overview counts them), and bumps geodata.version, so
// that every other instance reloads its readers and clients stop using
// cached tiles. Failures are logged: the job's own outcome stands.
func (h *Handler) recordGeodataChange(q geodata.Querier, c geodataChange) {
	maps := dbaccount.System(context.Background(), dbaccount.Maps)
	for _, k := range c.kinds {
		if h.GeodataReloader == nil {
			break
		}
		if err := h.GeodataReloader.Reload(maps, k); err != nil {
			slog.Warn("geodata: reloading after an expert job failed", "kind", k, "error", err)
		}
	}
	ctx, cancel := context.WithTimeout(maps, geodataBumpTimeout)
	defer cancel()
	if c.segments && h.Config != nil && h.Config.BRouterSegmentsDir != "" {
		inv, err := geodata.ScanInventory(geodata.Dirs{BRouter: h.Config.BRouterSegmentsDir},
			geodata.ScanScope{Kinds: []geodata.CellKind{geodata.KindBRouterSegment}})
		if err == nil {
			err = geodata.RecordInventory(ctx, q, inv, geodata.OriginBuild)
		}
		if err != nil {
			slog.Warn("geodata: recording the segment inventory after a build failed", "error", err)
		}
	}
	v, err := geodata.BumpVersion(ctx, q)
	if err != nil {
		slog.Warn("geodata: bumping the geodata version after an expert job failed", "error", err)
		return
	}
	if h.GeodataReloader != nil {
		h.GeodataReloader.VersionBumped(ctx, v)
	}
}

// insertGeodataJob inserts the top-level running row of a handler-started
// geodata job while the cluster-wide geodata slot is free (one job that
// writes OSM tables or geodata files at a time, scheduled runs included).
// busy reports that another geodata job holds the slot; no row is inserted
// then. The claim does not end with ctx, see jobInsertContext.
func (h *Handler) insertGeodataJob(ctx context.Context, userID, jobType string, entityID, entityName *string, total int64) (jobID string, busy bool, err error) {
	insertCtx, cancel := jobInsertContext(dbaccount.System(ctx, dbaccount.Jobs))
	defer cancel()
	busy, err = h.DB.BeginGeodataJob(insertCtx, func(tx pgx.Tx) error {
		var insErr error
		jobID, insErr = h.DB.InsertBackgroundJobTx(insertCtx, tx, userID, jobType, entityID, entityName, total)
		return insErr
	})
	if err != nil || busy {
		return "", busy, err
	}
	return jobID, false, nil
}

// writeGeodataBusy answers 409 for a geodata job that cannot start because
// another one holds the geodata slot.
func writeGeodataBusy(w http.ResponseWriter, jobType string) {
	httputil.WriteJSON(w, http.StatusConflict, adminJobConflictResponse("geodata job already running", adminJobI18n{
		MessageCode: "admin.jobs.already_running",
		StatusCode:  "already_running",
		EntityKey:   "background_job",
		Params:      map[string]any{"job_type": jobType},
	}))
}
