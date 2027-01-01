package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/garmin"
	"github.com/skadia-app/skadia/services/api/internal/garminconnect"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// GarminFetchTaskKey is the task that fetches the activities of one account
// from Garmin. It is started for an account, never scheduled by it: the
// connection knows when it is due.
const GarminFetchTaskKey = "garmin.fetch"

const (
	// A fetch begins with no recording after half an hour. This only ends one
	// that hangs.
	garminFetchMaxRuntime = 2 * time.Hour
	garminReadTime        = 5 * time.Minute
)

// GarminFetchTaskDefinition returns the task. Its runs send no general
// notices, and one without anything to import leaves no row.
func (h *Handler) GarminFetchTaskDefinition() tasks.Definition {
	return tasks.Definition{
		Key:        GarminFetchTaskKey,
		Scope:      tasks.ScopeUser,
		Locality:   tasks.Cluster,
		Resource:   tasks.ResourceUserFetch,
		MaxRuntime: garminFetchMaxRuntime,
		OwnNotices: true,
		VolumesFn:  func(context.Context, pgx.Tx) ([]string, error) { return h.originalVolumes(), nil },
		Run: func(ctx context.Context, rc tasks.RunContext) error {
			return garminconnect.Fetcher{
				Service:    h.garmin(),
				Recordings: garmin.RecordingImporter{DB: h.DB, Service: h.ImportService, Files: h.ShadowFS, ReadTime: garminReadTime},
			}.Fetch(ctx, rc.UserID, rc.Reporter)
		},
	}
}

// StartDueGarminFetches starts a fetch for every connection that is due and
// notifies accounts whose key expires soon. It never asks Garmin itself.
func (h *Handler) StartDueGarminFetches(ctx context.Context) error {
	return errors.Join(
		h.DB.ForEachDueGarminConnection(ctx, func(ctx context.Context, userID string) error {
			_, err := tasks.StartUserRun(ctx, userID, GarminFetchTaskKey, nil)
			return err
		}),
		h.DB.TellExpiringGarminKeys(ctx),
	)
}

// startDueGarminFetch has the fetch run now that an action of the account made
// due. Otherwise the timer starts it within minutes.
func (h *Handler) startDueGarminFetch(ctx context.Context, userID string, c *database.GarminConnection) {
	if !c.FetchDue() {
		return
	}
	if _, err := tasks.StartUserRun(ctx, userID, GarminFetchTaskKey, nil); err != nil && !errors.Is(err, tasks.ErrNoEngine) {
		slog.Warn("start Garmin fetch", "error", err)
	}
}

// FetchGarmin makes the next fetch due now. It changes nothing while the
// connection is paused, and does not shorten a wait that Garmin asked for.
//
// POST /api/v1/import/garmin/connection/fetch
func (h *Handler) FetchGarmin(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	c, err := h.DB.UpdateGarminConnection(r.Context(), userID, func(*database.GarminConnection) error { return nil })
	h.afterGarminAction(w, r, userID, c, err)
}

// RetryGarminFailures has every activity imported again whose import failed.
//
// POST /api/v1/import/garmin/connection/retry
func (h *Handler) RetryGarminFailures(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	c, err := h.DB.RetryGarminFailures(r.Context(), userID)
	h.afterGarminAction(w, r, userID, c, err)
}
