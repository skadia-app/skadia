package auth

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// checkedImportHandlerForTest returns a handler whose queries are checked for
// their account, and one of the fixture to prepare and look at the rows.
func checkedImportHandlerForTest(t *testing.T) (checked *Handler, userID string, fixture *Handler) {
	t.Helper()
	fixture, userID, _ = newMultipartImportHandlerForTest(t)
	pool, sw := strict.Open(t)
	return &Handler{
		DB:            &database.DB{Pool: pool, Accounts: sw},
		Config:        fixture.Config,
		ArtifactStore: fixture.ArtifactStore,
		shutdownCtx:   canceledContext(),
	}, userID, fixture
}

func asAccount(r *http.Request, userID string) *http.Request {
	return r.WithContext(dbaccount.As(r.Context(), userID))
}

// impatientWriter shortens the time an upload may stall. The deadline itself
// is a real one of the connection.
type impatientWriter struct{ http.ResponseWriter }

func (w impatientWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w impatientWriter) SetReadDeadline(deadline time.Time) error {
	if soon := time.Now().Add(500 * time.Millisecond); deadline.After(soon) {
		deadline = soon
	}
	return http.NewResponseController(w.ResponseWriter).SetReadDeadline(deadline)
}

// importConnection serves handler on a real HTTP/1.1 connection with the
// context of like. ended receives the state of the request context once the
// handler is done.
func importConnection(t *testing.T, like *http.Request, handler http.HandlerFunc) (conn net.Conn, ended <-chan error) {
	t.Helper()
	done := make(chan error, 1)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := valuesOf{r.Context(), like.Context()}
		handler(impatientWriter{w}, r.WithContext(ctx))
		done <- r.Context().Err()
	}))
	srv.Config.ReadTimeout = 300 * time.Millisecond
	srv.Start()
	t.Cleanup(srv.Close)
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn, done
}

// valuesOf is a request context with the account and the route of another one.
type valuesOf struct {
	context.Context
	values context.Context
}

func (c valuesOf) Value(key any) any {
	if v := c.values.Value(key); v != nil {
		return v
	}
	return c.Context.Value(key)
}

func sendStart(t *testing.T, conn net.Conn, req *http.Request, body []byte, length int) {
	t.Helper()
	if _, err := fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n%s",
		req.Header.Get("Content-Type"), length, body); err != nil {
		t.Fatal(err)
	}
}

// The part takes longer than the read timeout of the server.
func TestSlowImportPartArrives(t *testing.T) {
	h, userID, fixture := checkedImportHandlerForTest(t)
	data := minimalImportZip(t)
	jobID := createMultipartImportSessionForTest(t, fixture, userID, []multipartExpectedPart{{name: "metadata.zip", role: "metadata", data: data}})
	req := asAccount(newPartUploadRequest(t, userID, jobID, "metadata.zip", nil), userID)
	conn, _ := importConnection(t, req, h.DataImportMultipartPart)
	sendStart(t, conn, req, nil, len(data))
	const pieces = 10
	for i := range pieces {
		time.Sleep(100 * time.Millisecond)
		if _, err := conn.Write(data[len(data)*i/pieces : len(data)*(i+1)/pieces]); err != nil {
			t.Fatalf("piece %d: %v", i, err)
		}
	}
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no answer: %v", err)
	}
	defer res.Body.Close()
	if answer, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusAccepted {
		t.Errorf("answer %d %s, want 202", res.StatusCode, answer)
	}
}
