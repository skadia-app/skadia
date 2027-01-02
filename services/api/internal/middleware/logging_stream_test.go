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
	"strings"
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

func TestLoggerLeavesOutThePositionOfTiles(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	for path, want := range map[string]string{
		"/api/v1/tiles/heatmap_lines/14/8647/5761":        "/api/v1/tiles/heatmap_lines/{z}/{x}/{y}",
		"/api/v1/tiles/basemap/14/8647/5761@2x":           "/api/v1/tiles/basemap/{z}/{x}/{y}",
		"/api/v1/tiles/basemap/14/8647/5761%0A":           "/api/v1/tiles/basemap/{z}/{x}/{y}",
		"/api/v1/tiles/basemap/14%2F8647%2F5761":          "/api/v1/tiles/basemap/{z}/{x}/{y}",
		"/api/v1/coverage/tiles/hiking/14/8647/5761.png":  "/api/v1/coverage/tiles/hiking/{z}/{x}/{y}",
		"/api/v1/coverage/tiles/hiking/+14/8647/5.png/x":  "/api/v1/coverage/tiles/hiking/{z}/{x}/{y}",
		"/api/v1/map-layers/7/tiles/14/8647/5761":         "/api/v1/map-layers/7/tiles/{z}/{x}/{y}",
		"/api/v1/map-layers/user/7/tiles/14/-1/123456789": "/api/v1/map-layers/user/7/tiles/{z}/{x}/{y}",
		"/api/v1/geo-notices/tiles/14/8647/5761":          "/api/v1/geo-notices/tiles/{z}/{x}/{y}",
		"/api/v1/geo-notices/avalanche/tiles/7/67/44":     "/api/v1/geo-notices/avalanche/tiles/{z}/{x}/{y}",
		"/api/v1/geo-notices/weather/tiles/7/67/44":       "/api/v1/geo-notices/weather/tiles/{z}/{x}/{y}",
		"/api/v1/shared-map/tiles/14/8647/5761":           "/api/v1/shared-map/tiles/{z}/{x}/{y}",
		"/api/v1/geo-notices/7":                           "/api/v1/geo-notices/7",
		"/api/v1/tiles/heatmap_lines":                     "/api/v1/tiles/heatmap_lines",
		"/api/v1/map-layers/user/7":                       "/api/v1/map-layers/user/7",
		"/reports/2026/12/24":                             "/reports/2026/12/24",
	} {
		logged.Reset()
		var served string
		Logger(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { served = r.URL.Path })).
			ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
		var entry struct{ Path string }
		if err := json.Unmarshal(logged.Bytes(), &entry); err != nil || entry.Path != want || served != strings.NewReplacer("%2F", "/", "%0A", "\n").Replace(path) {
			t.Errorf("%s: logged %q, served %q, %v", path, entry.Path, served, err)
		}
	}
}
