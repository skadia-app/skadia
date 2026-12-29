package handler

import (
	"context"
	"net/http"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// jobInsertTimeout bounds the INSERT of a background job.
const jobInsertTimeout = 10 * time.Second

// jobInsertContext returns the context for the INSERT of a background job
// that the request then has to start: the client cannot cancel it, since a
// disconnect right after the commit would otherwise report an error for a
// row that exists and leave the job without anyone to finish it, and it ends
// after jobInsertTimeout, so a stalled database does not hold the request
// without bound.
//
// The context is cut off from every cancellation of parent, a shutdown
// included. A background loop that registers jobs checks its own context
// before each of them.
func jobInsertContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), jobInsertTimeout)
}

// registerJob registers a background job that the caller then starts. The
// insert does not end with ctx, see jobInsertContext. Handlers register
// their jobs here or through registerJobGuarded; one that needs another
// insert function runs it with jobInsertContext itself
// (TestHandlersRegisterJobsIndependentlyOfTheRequest).
//
// What stays possible: when the time limit passes or the connection is lost
// while the row is committed, the caller gets an error for a row that may
// exist.
func (h *Handler) registerJob(ctx context.Context, userID, jobType string, entityID, entityName *string, total int64) (string, error) {
	insertCtx, cancel := jobInsertContext(ctx)
	defer cancel()
	return h.DB.InsertBackgroundJob(insertCtx, userID, jobType, entityID, entityName, total)
}

// registerJobGuarded is registerJob for a job type of which one may run per
// user; registered is false when one is already running.
func (h *Handler) registerJobGuarded(ctx context.Context, userID, jobType string, entityID, entityName *string, total int64) (jobID string, registered bool, err error) {
	insertCtx, cancel := jobInsertContext(ctx)
	defer cancel()
	return h.DB.InsertBackgroundJobGuarded(insertCtx, userID, jobType, entityID, entityName, total)
}

// requireAdminWork checks the route's authority before handing a selection
// to an independent worker. A restricted caller cannot start an account sweep.
func (h *Handler) requireAdminWork(w http.ResponseWriter, r *http.Request) bool {
	if h.DB.Accounts.AllowsAdminWork(r.Context()) {
		return true
	}
	httputil.WriteError(w, http.StatusForbidden, "Forbidden", "admin required", r.URL.Path)
	return false
}
