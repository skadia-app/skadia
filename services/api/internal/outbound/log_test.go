package outbound

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The client itself logs what a server sends beyond its response.
func TestLogWriter(t *testing.T) {
	lines := make(chan string, 1)
	before := log.Writer()
	log.SetOutput(LogWriter(writerFunc(func(line []byte) (int, error) {
		lines <- string(line)
		return len(line), nil
	})))
	defer log.SetOutput(before)

	log.Print("another line")
	if got := <-lines; !strings.Contains(got, "another line") {
		t.Errorf("log line %q", got)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 204 No Content\r\n\r\nno tile for %s", r.RequestURI)
	}))
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL + "/a?token=secret")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	select {
	case got := <-lines:
		if !strings.Contains(got, string(unsolicitedResponse)) || strings.Contains(got, "secret") {
			t.Errorf("log line %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Error("the client logged nothing")
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(line []byte) (int, error) { return f(line) }
