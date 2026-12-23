package middleware

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type failedFlush struct{ *httptest.ResponseRecorder }

var errDisconnected = errors.New("connection lost")

func (failedFlush) FlushError() error { return errDisconnected }

func TestLoggerPropagatesFlushError(t *testing.T) {
	Logger(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := http.NewResponseController(w).Flush(); !errors.Is(err, errDisconnected) {
			t.Fatalf("flush error = %v", err)
		}
	})).ServeHTTP(failedFlush{httptest.NewRecorder()}, httptest.NewRequest("GET", "/", nil))
}

func TestLoggerChatDeadlineAndDisconnect(t *testing.T) {
	stopped := make(chan struct{})
	server := httptest.NewUnstartedServer(Logger(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(stopped)
		w.Header().Set("Content-Type", "text/event-stream")
		controller := http.NewResponseController(w)
		if err := controller.SetWriteDeadline(time.Time{}); err != nil {
			t.Error(err)
			return
		}
		time.Sleep(120 * time.Millisecond)
		_, _ = w.Write([]byte(": ping\n\n"))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			t.Error("disconnect did not cancel request")
		}
	})))
	server.Config.WriteTimeout = 50 * time.Millisecond
	server.Start()
	defer server.Close()
	resp, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	resp.Body.Close()
	if err != nil || line != ": ping\n" {
		t.Fatalf("heartbeat %q: %v", line, err)
	}
	<-stopped
}

// A client that leaves is no server error; a failure or a timeout while the
// client still waits is one.
func TestLoggerSeparatesClosedRequestsFromFailures(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	closed, closeRequest := context.WithCancel(t.Context())
	closeRequest()
	expired, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer stop()
	answer := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
	}
	for name, tc := range map[string]struct {
		ctx     context.Context
		handler http.HandlerFunc
		status  int
		level   string
	}{
		"closed, server error":    {closed, answer(http.StatusServiceUnavailable), 503, "ERROR"},
		"closed, left unanswered": {closed, func(http.ResponseWriter, *http.Request) {}, 499, "INFO"},
		"closed after the answer": {closed, answer(http.StatusOK), 200, "INFO"},
		"closed after a body":     {closed, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) }, 200, "INFO"},
		"failure":                 {t.Context(), answer(http.StatusInternalServerError), 500, "ERROR"},
		"timeout":                 {expired, answer(http.StatusServiceUnavailable), 503, "ERROR"},
	} {
		logged.Reset()
		Logger(tc.handler).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(tc.ctx, http.MethodGet, "/", nil))
		var entry struct {
			Level  string
			Status int
		}
		if err := json.Unmarshal(logged.Bytes(), &entry); err != nil || entry.Status != tc.status || entry.Level != tc.level {
			t.Errorf("%s: %s %v", name, &logged, err)
		}
	}
}
