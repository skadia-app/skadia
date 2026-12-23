package handler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Only a request its client closed stays without a log entry and an answer.
func TestWorkshopResponseServerErrors(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	closed, closeRequest := context.WithCancel(t.Context())
	closeRequest()
	expired, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer stop()
	for name, tc := range map[string]struct {
		ctx   context.Context
		err   error
		quiet bool
	}{
		"closed by the client":         {closed, fmt.Errorf("read: %w", context.Canceled), true},
		"failure before the close":     {closed, errors.New("broken row"), false},
		"cancelled by the server":      {t.Context(), context.Canceled, false},
		"timeout of the request":       {expired, context.DeadlineExceeded, false},
		"timeout with a closed client": {closed, context.DeadlineExceeded, false},
	} {
		logged.Reset()
		rec := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(tc.ctx, http.MethodGet, "/api/v1/gear/workshop", nil)
		workshopResponse(rec, r, nil, tc.err)
		if quiet := rec.Body.Len() == 0 && logged.Len() == 0; quiet != tc.quiet {
			t.Errorf("%s: quiet %v, body %q, log %q", name, quiet, rec.Body, &logged)
		}
		if !tc.quiet && rec.Code != http.StatusInternalServerError {
			t.Errorf("%s: status %d", name, rec.Code)
		}
		if handled := writeWorkshopConflict(httptest.NewRecorder(), r, tc.err); handled != tc.quiet {
			t.Errorf("%s: older route handled %v", name, handled)
		}
	}
}
