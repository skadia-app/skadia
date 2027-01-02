package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/handler"
)

type uploadBody struct {
	io.Reader
	start func()
}

func (b *uploadBody) Read(p []byte) (int, error) {
	if b.start != nil {
		b.start()
		b.start = nil
	}
	return b.Reader.Read(p)
}

func (s *agentServer) uploadToken(key string) string {
	s.t.Helper()
	reply := s.use(key, "prepare_file_upload", "{}")
	if reply.cacheControl != "no-store" {
		s.t.Fatalf("upload token response: Cache-Control = %q, want no-store", reply.cacheControl)
	}
	var offer struct{ URL, Token string }
	if json.Unmarshal([]byte(reply.text()), &offer) != nil || offer.Token == "" || offer.URL != "https://example.com"+handler.AgentUploadPath {
		s.t.Fatalf("no usable upload address or token (error %t)", reply.Result.IsError)
	}
	return offer.Token
}

func (s *agentServer) upload(router http.Handler, token string, body io.Reader, status int) string {
	s.t.Helper()
	req := httptest.NewRequest(http.MethodPost, handler.AgentUploadPath, body)
	req.Header.Set("Authorization", "Upload "+token)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != status {
		s.t.Fatalf("upload: %d, want %d: %s", w.Code, status, w.Body.String())
	}
	if status != 200 {
		return w.Body.String()
	}
	var file struct {
		ID     string `json:"file_id"`
		Format string
		Size   int `json:"size_bytes"`
	}
	if json.Unmarshal(w.Body.Bytes(), &file) != nil || file.ID == "" || file.Format != "gpx" && file.Format != "pdf" || file.Size <= 0 {
		s.t.Fatal("no file returned")
	}
	return file.ID
}

func TestExternalFileUpload(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user := s.user(false)
		scopes := []string{"activities"}
		access := s.writer(user, scopes, scopes)
		token := s.uploadToken(access.Key)
		other := buildLiveTestRouter(t, s.db)
		body := func() io.Reader { return strings.NewReader("<gpx/>") }
		id := s.upload(other, token, body(), 200)
		if s.upload(s.router, token, body(), 200) != id {
			t.Fatal("second copy")
		}
		second := s.writer(user, scopes, scopes)
		if s.upload(other, s.uploadToken(second.Key), body(), 200) == id {
			t.Fatal("shared across accesses")
		}
		s.upload(other, token, strings.NewReader("unknown"), 415)
		s.upload(other, access.Key, body(), 401)
		s.upload(other, token+"x", body(), 401)
		if s.offer(token).status != 401 {
			t.Fatal("upload credential opened the tool endpoint")
		}
		s.upload(buildTestRouterWithKeys(t, s.db, false), token, body(), 403)
		s.upload(other, token, &uploadBody{strings.NewReader("<gpx>new</gpx>"), func() { s.permit(user, access.Access.ID, scopes, []string{}) }}, 403)
		if s.count("SELECT count(*) FROM agent_files WHERE user_id=$1", user.id) != 2 {
			t.Fatal("stored after withdrawal")
		}
		if slices.Contains(s.offer(access.Key).tools(), "prepare_file_upload") {
			t.Fatal("offered without rights")
		}
		s.permit(user, access.Access.ID, scopes, scopes)
		s.issue(user, "/agent/accesses/"+access.Access.ID+"/key", `{"expires_in_days":null}`)
		s.upload(other, token, &uploadBody{body(), func() { t.Fatal("read after renewal") }}, 403)
	})
}

func TestExternalUploadLimits(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user := s.user(false)
		areas := []string{"activities"}
		access := s.writer(user, areas, areas)
		token := s.uploadToken(access.Key)
		body := func() io.Reader { return strings.NewReader("<gpx/>") }
		if got := s.upload(s.router, token, iotest.ErrReader(os.ErrDeadlineExceeded), 400); !strings.Contains(got, "upload_stalled") {
			t.Fatal(got)
		}
		req := httptest.NewRequest(http.MethodPost, handler.AgentUploadPath, body())
		req.Header.Set("Authorization", "Upload "+token)
		req.ContentLength = 1 << 30
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, req)
		if w.Code != 413 {
			t.Fatalf("oversize: %d", w.Code)
		}
		s.upload(s.router, token, &uploadBody{body(), func() {
			s.upload(s.router, token, &uploadBody{body(), func() {
				s.upload(s.router, token, body(), 429)
			}}, 200)
		}}, 200)
		s.exec(`INSERT INTO agent_files (user_id, access_id, content_hash, format, content, expires_at)
 SELECT $1,$2,lpad(to_hex(n),64,'0'),'gpx','',now()+interval '1 hour' FROM generate_series(1,$3) n`, user.id, access.Access.ID, database.MaxAgentFiles-1)
		s.upload(s.router, token, strings.NewReader("<gpx>other</gpx>"), 409)
	})
}
