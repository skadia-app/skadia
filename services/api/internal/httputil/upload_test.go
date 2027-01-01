package httputil

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	// Also covers the TLS handshake of the HTTP/2 connections.
	testReadTimeout  = time.Second
	testWriteTimeout = 2 * time.Second
)

// Generous enough for a busy machine, and short enough to wait for.
var testUploadLimits = uploadLimits{stall: 5 * time.Second, minBytes: 1, total: time.Minute}

// uploadServer runs handler behind real connections with the short timeouts.
func uploadServer(t *testing.T, http2 bool, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	// Deadlines have to get through what the router puts around the writer.
	srv := httptest.NewUnstartedServer(httpcache.DefaultNoStore(middleware.Logger(handler)))
	srv.Config.ReadTimeout = testReadTimeout
	srv.Config.WriteTimeout = testWriteTimeout
	srv.Config.IdleTimeout = time.Minute
	srv.EnableHTTP2 = http2
	if http2 {
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(srv.Close)
	return srv
}

// echoLength answers with the number of bytes it received.
func echoLength(limits uploadLimits) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		acceptUpload(w, r, limits)
		n, err := io.Copy(io.Discard, r.Body)
		if WriteUploadStalled(w, r, err) {
			return
		}
		if err != nil {
			WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), "")
			return
		}
		fmt.Fprint(w, n)
	}
}

// slowBody sends chunks of the given size with a pause before each.
type slowBody struct {
	chunks, size int
	pause        time.Duration
}

func (b *slowBody) Read(p []byte) (int, error) {
	if b.chunks == 0 {
		return 0, io.EOF
	}
	b.chunks--
	time.Sleep(b.pause)
	return copy(p, strings.Repeat("x", b.size)), nil
}

func eachProtocol(t *testing.T, run func(t *testing.T, http2 bool)) {
	for name, http2 := range map[string]bool{"HTTP/1.1": false, "HTTP/2": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, http2)
		})
	}
}

func answer(t *testing.T, res *http.Response, err error) (int, string) {
	t.Helper()
	if err != nil {
		t.Fatalf("no answer: %v", err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read answer: %v", err)
	}
	return res.StatusCode, string(body)
}

// The upload takes longer than the read timeout and the write timeout of the
// server, but never pauses for long.
func TestAcceptUploadLetsSteadyUploadFinish(t *testing.T) {
	t.Parallel()
	eachProtocol(t, func(t *testing.T, http2 bool) {
		srv := uploadServer(t, http2, echoLength(testUploadLimits))
		res, err := srv.Client().Post(srv.URL, "application/zip", &slowBody{chunks: 25, size: 10, pause: 100 * time.Millisecond})
		if status, body := answer(t, res, err); status != http.StatusOK || body != "250" {
			t.Fatalf("answer %d %q, want 200 and all 250 bytes", status, body)
		}
	})
}

// A request whose handler does not take files keeps the timeout of the server.
func TestOrdinaryRequestKeepsReadTimeout(t *testing.T) {
	t.Parallel()
	eachProtocol(t, func(t *testing.T, http2 bool) {
		srv := uploadServer(t, http2, func(w http.ResponseWriter, r *http.Request) {
			if _, ok := DecodeJSON[string](w, r); ok {
				w.WriteHeader(http.StatusOK)
			}
		})
		res, err := srv.Client().Post(srv.URL, "application/json", io.MultiReader(
			strings.NewReader(`"`), &slowBody{chunks: 25, size: 10, pause: 100 * time.Millisecond}, strings.NewReader(`"`)))
		if status, _ := answer(t, res, err); status != http.StatusBadRequest {
			t.Fatalf("status %d, want 400", status)
		}
	})
}

func TestAcceptUploadEndsStalledUpload(t *testing.T) {
	t.Parallel()
	eachProtocol(t, func(t *testing.T, http2 bool) {
		limits := testUploadLimits
		limits.stall = 400 * time.Millisecond
		srv := uploadServer(t, http2, echoLength(limits))
		reader, writer := io.Pipe()
		defer writer.Close()
		go func() { _, _ = writer.Write([]byte("start")) }()

		start := time.Now()
		res, err := srv.Client().Post(srv.URL, "application/zip", reader)
		status, body := answer(t, res, err)
		if status != UploadStalledStatus || !strings.Contains(body, UploadStalledCode) {
			t.Fatalf("answer %d %q, want 400 upload_stalled", status, body)
		}
		var problem model.ProblemDetail
		if err := json.Unmarshal([]byte(body), &problem); err != nil || problem.Code != UploadStalledCode {
			t.Errorf("answer %q (%v), want code %q", body, err, UploadStalledCode)
		}
		if waited := time.Since(start); waited < limits.stall {
			t.Errorf("gave up after %v, before the %v were over", waited, limits.stall)
		}
	})
}

// Single bytes keep a connection busy, but are not progress.
func TestAcceptUploadEndsTricklingUpload(t *testing.T) {
	t.Parallel()
	eachProtocol(t, func(t *testing.T, http2 bool) {
		srv := uploadServer(t, http2, echoLength(uploadLimits{stall: 500 * time.Millisecond, minBytes: 1000, total: time.Minute}))
		res, err := srv.Client().Post(srv.URL, "application/zip", &slowBody{chunks: 100, size: 1, pause: 50 * time.Millisecond})
		if status, body := answer(t, res, err); status != UploadStalledStatus || !strings.Contains(body, UploadStalledCode) {
			t.Fatalf("answer %d %q, want 400 upload_stalled", status, body)
		}
	})
}

func TestAcceptUploadEndsAtTotalLimit(t *testing.T) {
	t.Parallel()
	eachProtocol(t, func(t *testing.T, http2 bool) {
		srv := uploadServer(t, http2, echoLength(uploadLimits{stall: time.Minute, minBytes: 1, total: 500 * time.Millisecond}))
		res, err := srv.Client().Post(srv.URL, "application/zip", &slowBody{chunks: 100, size: 10, pause: 50 * time.Millisecond})
		if status, body := answer(t, res, err); status != UploadStalledStatus || !strings.Contains(body, UploadStalledCode) {
			t.Fatalf("answer %d %q, want 400 upload_stalled", status, body)
		}
	})
}

// Storing what has arrived can take longer than the client may pause. The
// pauses also exceed the read timeout, but not the write timeout of the server.
func TestAcceptUploadDoesNotCountTimeOfHandler(t *testing.T) {
	t.Parallel()
	eachProtocol(t, func(t *testing.T, http2 bool) {
		limits := testUploadLimits
		limits.stall = 400 * time.Millisecond
		srv := uploadServer(t, http2, func(w http.ResponseWriter, r *http.Request) {
			acceptUpload(w, r, limits)
			time.Sleep(testReadTimeout * 3 / 2)
			if _, err := io.ReadFull(r.Body, make([]byte, 5)); err != nil {
				WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), "")
				return
			}
			time.Sleep(testReadTimeout * 3 / 2)
			rest, err := io.ReadAll(r.Body)
			if err != nil {
				WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), "")
				return
			}
			fmt.Fprint(w, len(rest))
		})
		res, err := srv.Client().Post(srv.URL, "application/zip", strings.NewReader("0123456789"))
		if status, body := answer(t, res, err); status != http.StatusOK || body != "5" {
			t.Fatalf("answer %d %q, want 200 and the last 5 bytes", status, body)
		}
	})
}

// The work after an upload must not be cancelled by a deadline of the upload,
// also when the handler reads on after the end as a multipart reader does.
func TestAcceptUploadLeavesRequestAloneAfterUpload(t *testing.T) {
	t.Parallel()
	eachProtocol(t, func(t *testing.T, http2 bool) {
		limits := testUploadLimits
		limits.stall = 200 * time.Millisecond
		srv := uploadServer(t, http2, func(w http.ResponseWriter, r *http.Request) {
			acceptUpload(w, r, limits)
			_, _ = io.Copy(io.Discard, r.Body)
			_, _ = r.Body.Read(make([]byte, 1))
			select {
			case <-r.Context().Done():
				WriteError(w, http.StatusInternalServerError, "Cancelled", context.Cause(r.Context()).Error(), "")
			case <-time.After(2 * limits.stall):
				w.WriteHeader(http.StatusOK)
			}
		})
		res, err := srv.Client().Post(srv.URL, "application/zip", strings.NewReader("data"))
		if status, body := answer(t, res, err); status != http.StatusOK {
			t.Fatalf("answer %d %q, want 200", status, body)
		}
	})
}

// The connection of a slow upload serves the next request, and that one has
// the ordinary time again.
func TestConnectionAfterUploadHasOrdinaryTimeout(t *testing.T) {
	t.Parallel()
	srv := uploadServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/upload" {
			echoLength(testUploadLimits)(w, r)
			return
		}
		if _, err := io.ReadAll(r.Body); err != nil {
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("read ended with %v, want the deadline", err)
			}
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	answers := bufio.NewReader(conn)
	send := func(text string) {
		t.Helper()
		if _, err := io.WriteString(conn, text); err != nil {
			t.Fatalf("send: %v", err)
		}
	}
	expect := func(want int) {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		res, err := http.ReadResponse(answers, nil)
		if status, _ := answer(t, res, err); status != want {
			t.Fatalf("status %d, want %d", status, want)
		}
	}

	send("POST /upload HTTP/1.1\r\nHost: test\r\nContent-Length: 25\r\n\r\n")
	for range 25 {
		time.Sleep(100 * time.Millisecond)
		send("x")
	}
	expect(http.StatusOK)

	// Longer than the read timeout: an idle connection is not cut off.
	time.Sleep(testReadTimeout * 3 / 2)
	send("POST /json HTTP/1.1\r\nHost: test\r\nContent-Length: 2\r\n\r\n{}")
	expect(http.StatusNoContent)

	start := time.Now()
	send("POST /json HTTP/1.1\r\nHost: test\r\nContent-Length: 2\r\n\r\n{")
	expect(http.StatusBadRequest)
	if waited := time.Since(start); waited >= testUploadLimits.stall {
		t.Errorf("an ordinary request had %v, want the %v of the server", waited, testReadTimeout)
	}
}

func TestAcceptUploadWithoutBody(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequest(http.MethodPost, "/", http.NoBody)
	AcceptUpload(httptest.NewRecorder(), r)
	if r.Body != http.NoBody {
		t.Error("an empty body was wrapped")
	}
}
