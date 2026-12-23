package handler

import (
	"context"
	"time"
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
