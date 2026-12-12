package middleware

import (
	"bufio"
	"errors"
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
