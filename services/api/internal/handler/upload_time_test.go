package handler

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

const uploadTestUser = "00000000-0000-0000-0000-0000000000aa"

// formWithoutFile returns a form that every upload refuses once it is complete.
func formWithoutFile(t *testing.T) (contentType string, body []byte) {
	t.Helper()
	var buf bytes.Buffer
	form := multipart.NewWriter(&buf)
	if err := form.WriteField("note", strings.Repeat("x", 100)); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	return form.FormDataContentType(), buf.Bytes()
}

// pausingReader waits before each piece of the body.
type pausingReader struct {
	rest  []byte
	piece int
	pause time.Duration
}

func (r *pausingReader) Read(p []byte) (int, error) {
	if len(r.rest) == 0 {
		return 0, io.EOF
	}
	time.Sleep(r.pause)
	n := copy(p, r.rest[:min(r.piece, len(r.rest))])
	r.rest = r.rest[n:]
	return n, nil
}

// These bodies take three times the read timeout of the server. Each handler
// gets to the point where it looks at the complete content.
func TestSlowUploadsArriveCompletely(t *testing.T) {
	t.Parallel()
	h := &Handler{}
	formType, form := formWithoutFile(t)
	for name, tc := range map[string]struct {
		handler     http.HandlerFunc
		contentType string
		body        []byte
		want        string
	}{
		"activity file": {h.Upload, formType, form, "file not found"},
		"photos":        {h.UploadMedia, formType, form, "file not found"},
		"GPX route":     {h.CreateGPXRoute, "application/json", bytes.Repeat([]byte("x"), 200), "invalid GPX route"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tc.handler(w, r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, uploadTestUser)))
			}))
			srv.Config.ReadTimeout = 300 * time.Millisecond
			srv.Start()
			defer srv.Close()

			res, err := srv.Client().Post(srv.URL, tc.contentType, &pausingReader{rest: tc.body, piece: len(tc.body)/9 + 1, pause: 100 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(body), tc.want) {
				t.Errorf("answer %d %s, want %q", res.StatusCode, body, tc.want)
			}
		})
	}
}

type stalledReader struct{}

func (stalledReader) Read([]byte) (int, error) { return 0, httputil.ErrUploadStalled }

// A stalled upload is neither a broken nor a too large file.
func TestStalledUploadsAreAnsweredAsSuch(t *testing.T) {
	t.Parallel()
	h := &Handler{}
	formType, form := formWithoutFile(t)
	for name, handler := range map[string]http.HandlerFunc{
		"activity file": h.Upload,
		"photos":        h.UploadMedia,
		"GPX route":     h.CreateGPXRoute,
		"archive": func(w http.ResponseWriter, r *http.Request) {
			if _, ok := parseUploadedZIP(w, r, uploadTestUser, r.URL.Path); ok {
				t.Error("a stalled archive was accepted")
			}
		},
		"document": func(w http.ResponseWriter, r *http.Request) {
			h.processDocumentUpload(w, r, uploadTestUser, docUploadConfig{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequest(http.MethodPost, "/", io.MultiReader(bytes.NewReader(form[:len(form)/2]), stalledReader{}))
			r.Header.Set("Content-Type", formType)
			w := httptest.NewRecorder()
			handler(w, r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, uploadTestUser)))
			if w.Code != httputil.UploadStalledStatus || !strings.Contains(w.Body.String(), `"code":"upload_stalled"`) {
				t.Errorf("answer %d %s, want 400 upload_stalled", w.Code, w.Body)
			}
		})
	}
}

// Files above maxFormMemory are kept on disk. The handler has to remove them
// itself, because the router passes on a copy of the request of the server.
func TestUploadsLeaveNoTemporaryFiles(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	var buf bytes.Buffer
	form := multipart.NewWriter(&buf)
	file, err := form.CreateFormFile("other", "large.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(file, zeros{}, maxFormMemory+1); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	h := &Handler{}
	for name, handler := range map[string]http.HandlerFunc{
		"activity file": h.Upload,
		"photos":        h.UploadMedia,
		"archive": func(w http.ResponseWriter, r *http.Request) {
			parseUploadedZIP(w, r, uploadTestUser, r.URL.Path)
		},
	} {
		// The second address is reported as an error after the form has been read.
		for _, address := range []string{"/", "/?a=%zz"} {
			t.Run(name+" "+address, func(t *testing.T) {
				spooled := false
				body := io.MultiReader(bytes.NewReader(buf.Bytes()[:buf.Len()-10]), readerFunc(func([]byte) (int, error) {
					files, err := os.ReadDir(dir)
					spooled = err == nil && len(files) > 0
					return 0, io.EOF
				}), bytes.NewReader(buf.Bytes()[buf.Len()-10:]))
				r := httptest.NewRequest(http.MethodPost, address, body)
				r.Header.Set("Content-Type", form.FormDataContentType())
				w := httptest.NewRecorder()
				handler(w, r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, uploadTestUser)))
				if w.Code != http.StatusBadRequest {
					t.Errorf("answer %d %s, want 400 for a form without the expected file", w.Code, w.Body)
				}
				if !spooled {
					t.Error("the file was held in memory")
				}
				if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
					t.Errorf("%d temporary files are left (%v)", len(files), err)
				}
			})
		}
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }
