package handler

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// insertGeodataJob inserts the top-level running row of a handler-started
// geodata job while the cluster-wide geodata slot is free (one job that
// writes OSM tables or geodata files at a time, scheduled runs included).
// busy reports that another geodata job holds the slot; no row is inserted
// then.
func (h *Handler) insertGeodataJob(ctx context.Context, userID, jobType string, entityID, entityName *string, total int64) (jobID string, busy bool, err error) {
	busy, err = h.DB.BeginGeodataJob(ctx, func(tx pgx.Tx) error {
		var insErr error
		jobID, insErr = h.DB.InsertBackgroundJobTx(ctx, tx, userID, jobType, entityID, entityName, total)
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
