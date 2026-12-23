package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// storedFileWant is the expected header shape of a stored-file response.
type storedFileWant struct {
	contentType string
	disposition string
	filename    string
}

func assertStoredFileHeaders(t *testing.T, h http.Header, want storedFileWant) {
	t.Helper()
	if got := h.Get("Content-Type"); got != want.contentType {
		t.Errorf("Content-Type = %q, want %q", got, want.contentType)
	}
	cd := h.Get("Content-Disposition")
	disp, params, err := mime.ParseMediaType(cd)
	if err != nil {
		t.Errorf("Content-Disposition %q does not parse: %v", cd, err)
	} else {
		if disp != want.disposition {
			t.Errorf("Content-Disposition type = %q, want %q (header %q)", disp, want.disposition, cd)
		}
		if params["filename"] != want.filename {
			t.Errorf("Content-Disposition filename = %q, want %q (header %q)", params["filename"], want.filename, cd)
		}
	}
	if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	csp := h.Values("Content-Security-Policy")
	if len(csp) != 1 || !cspHasDirective(csp[0], "sandbox") || !cspHasDirective(csp[0], "default-src 'none'") {
		t.Errorf("Content-Security-Policy = %q, want one policy with sandbox and default-src 'none'", csp)
	}
}

func cspHasDirective(policy, directive string) bool {
	for d := range strings.SplitSeq(policy, ";") {
		if strings.TrimSpace(d) == directive {
			return true
		}
	}
	return false
}

// insertStoredGearDocument stores data in ShadowFS and links it to a
// gear_documents row with the given stored content type, the way an account
// import writes it.
func insertStoredGearDocument(t *testing.T, pool *pgxpool.Pool, fs shadowfs.ShadowFS, userID, gearID, contentType, filename string, data []byte) string {
	t.Helper()
	ctx := context.Background()
	rec, err := fs.Put(ctx, shadowfs.FileEntry{
		UserID:      userID,
		FileType:    "document",
		ContentType: contentType,
		FileName:    "stored-" + filepath.Base(t.Name()) + ".bin",
		SizeBytes:   int64(len(data)),
		ParentType:  new("gear"),
		ParentID:    new(gearID),
	}, bytes.NewReader(data))
	if err != nil {
		t.Fatalf("put document file: %v", err)
	}
	var docID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO gear_documents (user_id, gear_id, doc_type, original_filename, content_type, file_size_bytes, file_id)
		VALUES ($1, $2, 'other', $3, $4, $5, $6)
		RETURNING id::text`,
		userID, gearID, filename, contentType, len(data), rec.ID,
	).Scan(&docID); err != nil {
		t.Fatalf("insert gear document: %v", err)
	}
	return docID
}

func newGearDocumentDownloadRequest(userID, docID string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/gear/documents/"+docID+"/download", nil)
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("docId", docID)
	ctx := context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx)
	return req.WithContext(withUserAndAdmin(ctx, userID, false))
}

func TestDownloadGearDocumentServesOnlyAllowlistedTypesInline(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	gearID := insertTestGear(t, pool, userID, "Synthetic Bike", "bike", "bike")
	fs := newActivityPhotoStorageTestFS(t, pool)
	h := &Handler{DB: db, ShadowFS: fs}

	html := []byte("<!DOCTYPE html><html><body><script>document.title='x'</script></body></html>")
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>void 0</script></svg>`)
	js := []byte("void 0;")
	pdf := []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n%%EOF\n")
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00")

	cases := []struct {
		name        string
		storedType  string
		filename    string
		data        []byte
		want        storedFileWant
		wantBodyLen int
	}{
		{"html", "text/html", "page.html", html, storedFileWant{"application/octet-stream", "attachment", "page.html"}, len(html)},
		{"html with charset", "text/html; charset=utf-8", "page.htm", html, storedFileWant{"application/octet-stream", "attachment", "page.htm"}, len(html)},
		{"svg", "image/svg+xml", "drawing.svg", svg, storedFileWant{"application/octet-stream", "attachment", "drawing.svg"}, len(svg)},
		{"javascript", "text/javascript", "app.js", js, storedFileWant{"application/octet-stream", "attachment", "app.js"}, len(js)},
		{"pdf", "application/pdf", "manual.pdf", pdf, storedFileWant{"application/pdf", "inline", "manual.pdf"}, len(pdf)},
		{"png", "image/png", "photo.png", png, storedFileWant{"image/png", "inline", "photo.png"}, len(png)},
		{"quoted filename", "application/pdf", `inv"oice".pdf`, pdf, storedFileWant{"application/pdf", "inline", `inv"oice".pdf`}, len(pdf)},
		{"crlf filename", "application/pdf", "a\r\nSet-Cookie: x=1.pdf", pdf, storedFileWant{"application/pdf", "inline", "aSet-Cookie: x=1.pdf"}, len(pdf)},
		{"umlaut filename", "application/pdf", "Rechnung Größe Übersicht.pdf", pdf, storedFileWant{"application/pdf", "inline", "Rechnung Größe Übersicht.pdf"}, len(pdf)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			docID := insertStoredGearDocument(t, pool, fs, userID, gearID, tc.storedType, tc.filename, tc.data)
			rr := httptest.NewRecorder()
			h.DownloadGearDocument(rr, newGearDocumentDownloadRequest(userID, docID))
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", rr.Code, rr.Body.String())
			}
			assertStoredFileHeaders(t, rr.Header(), tc.want)
			if rr.Body.Len() != tc.wantBodyLen {
				t.Errorf("body length = %d, want %d", rr.Body.Len(), tc.wantBodyLen)
			}
		})
	}
}

func TestDownloadGearDocumentMissingFileSendsNoFileHeaders(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	gearID := insertTestGear(t, pool, userID, "Synthetic Bike", "bike", "bike")
	fs := newActivityPhotoStorageTestFS(t, pool)
	h := &Handler{DB: db, ShadowFS: fs}

	var docID string
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO gear_documents (user_id, gear_id, doc_type, original_filename, content_type, file_size_bytes)
		VALUES ($1, $2, 'other', 'gone.pdf', 'application/pdf', 1)
		RETURNING id::text`, userID, gearID,
	).Scan(&docID); err != nil {
		t.Fatalf("insert gear document: %v", err)
	}
	rr := httptest.NewRecorder()
	h.DownloadGearDocument(rr, newGearDocumentDownloadRequest(userID, docID))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rr.Code)
	}
	if cd := rr.Header().Get("Content-Disposition"); cd != "" {
		t.Errorf("error response carries Content-Disposition %q", cd)
	}
}

func TestServeResolvedFileNeutralisesActiveTypes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "blob")
	body := []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatalf("write blob: %v", err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(body)
	}))
	defer upstream.Close()

	cases := []struct {
		name     string
		resolved shadowfs.ResolvedFile
		want     storedFileWant
	}{
		{"local svg", shadowfs.ResolvedFile{Type: "local", Path: path, ContentType: "image/svg+xml", FileName: "x.svg"}, storedFileWant{"application/octet-stream", "attachment", "x.svg"}},
		{"local html", shadowfs.ResolvedFile{Type: "local", Path: path, ContentType: "text/html", FileName: "x.html"}, storedFileWant{"application/octet-stream", "attachment", "x.html"}},
		{"local jpeg", shadowfs.ResolvedFile{Type: "local", Path: path, ContentType: "image/jpeg", FileName: "x.jpg"}, storedFileWant{"image/jpeg", "inline", "x.jpg"}},
		{"local video", shadowfs.ResolvedFile{Type: "local", Path: path, ContentType: "video/mp4", FileName: "x.mp4"}, storedFileWant{"video/mp4", "inline", "x.mp4"}},
		{"s3 svg", shadowfs.ResolvedFile{Type: "s3", URL: upstream.URL, ContentType: "image/svg+xml", FileName: "y.svg"}, storedFileWant{"application/octet-stream", "attachment", "y.svg"}},
		{"s3 javascript", shadowfs.ResolvedFile{Type: "s3", URL: upstream.URL, ContentType: "application/javascript", FileName: "y.js"}, storedFileWant{"application/octet-stream", "attachment", "y.js"}},
		{"s3 png", shadowfs.ResolvedFile{Type: "s3", URL: upstream.URL, ContentType: "image/png", FileName: "y.png"}, storedFileWant{"image/png", "inline", "y.png"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/files/x", nil)
			serveResolvedFile(rr, req, tc.resolved)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", rr.Code, rr.Body.String())
			}
			assertStoredFileHeaders(t, rr.Header(), tc.want)
			if !bytes.Equal(rr.Body.Bytes(), body) {
				t.Errorf("body = %q, want stored bytes", rr.Body.String())
			}
		})
	}
}

func TestServeFileNeutralisesStoredActiveType(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	fs := newActivityPhotoStorageTestFS(t, pool)
	h := &Handler{DB: db, ShadowFS: fs}

	data := []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)
	rec, err := fs.Put(context.Background(), shadowfs.FileEntry{
		UserID:      userID,
		FileType:    "media",
		ContentType: "image/svg+xml",
		FileName:    "cover.svg",
		SizeBytes:   int64(len(data)),
	}, bytes.NewReader(data))
	if err != nil {
		t.Fatalf("put file: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/files/"+rec.ID, nil)
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("fileID", rec.ID)
	req = req.WithContext(withUserAndAdmin(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx), userID, false))
	rr := httptest.NewRecorder()
	h.ServeFile(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rr.Code, rr.Body.String())
	}
	assertStoredFileHeaders(t, rr.Header(), storedFileWant{"application/octet-stream", "attachment", "cover.svg"})
}

func TestRoutePhotoStreamNeutralisesStoredActiveType(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	fs := newRoutePhotoStorageTestFS(t, pool, "local")
	h := &Handler{DB: db, ShadowFS: fs}
	routeID := insertTestRoute(t, h, userID)

	uploadRR := httptest.NewRecorder()
	h.UploadRoutePhoto(uploadRR, newRoutePhotoUploadRequest(t, userID, routeID, "synthetic-route-photo.jpg", jpegPatternTestImage(t, 64, 64, 90)))
	if uploadRR.Code != http.StatusCreated {
		t.Fatalf("UploadRoutePhoto status = %d; body=%s", uploadRR.Code, uploadRR.Body.String())
	}
	var uploaded model.RoutePhoto
	if err := json.NewDecoder(uploadRR.Body).Decode(&uploaded); err != nil {
		t.Fatalf("decode upload: %v", err)
	}

	stream := func() *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		h.StreamRoutePhotoFull(rr, newRoutePhotoStreamRequest(userID, routeID, uploaded.ID, "full"))
		if rr.Code != http.StatusOK {
			t.Fatalf("stream status = %d; body=%s", rr.Code, rr.Body.String())
		}
		return rr
	}
	assertStoredFileHeaders(t, stream().Header(), storedFileWant{"image/jpeg", "inline", "synthetic-route-photo.jpg"})

	// Stored metadata that claims an active type (as an imported archive may)
	// must not change how the bytes are served.
	if _, err := pool.Exec(context.Background(), `
		UPDATE user_files SET content_type = 'text/html'
		WHERE id = (SELECT file_id FROM route_photos WHERE id = $1)`, uploaded.ID); err != nil {
		t.Fatalf("update stored content type: %v", err)
	}
	assertStoredFileHeaders(t, stream().Header(), storedFileWant{"application/octet-stream", "attachment", "synthetic-route-photo.jpg"})
}

func TestImportQueuePreviewNeutralisesStoredActiveType(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	fs := newActivityPhotoStorageTestFS(t, pool)
	h := &Handler{DB: db, ShadowFS: fs}
	ctx := context.Background()

	data := []byte("<!DOCTYPE html><html></html>")
	rec, err := fs.Put(ctx, shadowfs.FileEntry{
		UserID:      userID,
		FileType:    "media",
		ContentType: "text/html",
		FileName:    "queued.html",
		SizeBytes:   int64(len(data)),
	}, bytes.NewReader(data))
	if err != nil {
		t.Fatalf("put queued file: %v", err)
	}
	queueID, err := db.CreateImportQueueItem(ctx, database.ImportQueueItem{
		UserID:           userID,
		QueueType:        "image_no_exif",
		OriginalFilename: "queued.html",
		ContentType:      "text/html",
		Metadata:         map[string]any{"file_store_id": rec.ID},
	})
	if err != nil {
		t.Fatalf("create queue item: %v", err)
	}

	for _, serve := range []struct {
		name string
		fn   func(http.ResponseWriter, *http.Request)
	}{
		{"preview", h.GetImportQueueItemPreview},
		{"thumb", h.GetImportQueueItemThumb},
	} {
		t.Run(serve.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/import-queue/"+queueID+"/"+serve.name, nil)
			routeCtx := chi.NewRouteContext()
			routeCtx.URLParams.Add("id", queueID)
			req = req.WithContext(withUserAndAdmin(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx), userID, false))
			rr := httptest.NewRecorder()
			serve.fn(rr, req)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", rr.Code, rr.Body.String())
			}
			assertStoredFileHeaders(t, rr.Header(), storedFileWant{"application/octet-stream", "attachment", "queued.html"})
		})
	}
}

func TestUploadGearDocumentStoresNormalisedContentType(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	gearID := insertTestGear(t, pool, userID, "Synthetic Bike", "bike", "bike")
	fs := newActivityPhotoStorageTestFS(t, pool)
	h := &Handler{DB: db, ShadowFS: fs}

	cases := []struct {
		filename string
		declared string
		data     []byte
		want     string
	}{
		// TIFF and a PDF with leading binary bytes are not recognised from
		// the bytes, so the declared type decides.
		{"scan.tiff", "Image/TIFF; x=1", []byte("II*\x00\x08\x00\x00\x00synthetic"), "image/tiff"},
		{"manual.pdf", "Application/PDF; charset=x", []byte("\x00\x01\x02\x03%PDF-1.4\n%%EOF\n"), "application/pdf"},
	}
	for _, tc := range cases {
		t.Run(tc.filename, func(t *testing.T) {
			rr := httptest.NewRecorder()
			h.UploadGearDocument(rr, newGearDocumentUploadRequest(t, userID, gearID, tc.filename, tc.declared, tc.data, "other"))
			if rr.Code != http.StatusCreated {
				t.Fatalf("UploadGearDocument status = %d; body=%s", rr.Code, rr.Body.String())
			}
			var got string
			if err := pool.QueryRow(context.Background(),
				`SELECT content_type FROM gear_documents WHERE user_id = $1 AND original_filename = $2`,
				userID, tc.filename,
			).Scan(&got); err != nil {
				t.Fatalf("select stored content type: %v", err)
			}
			if got != tc.want {
				t.Errorf("stored content_type = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDownloadGearDocumentThroughSecurityMiddlewareSendsOneSandboxPolicy(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	gearID := insertTestGear(t, pool, userID, "Synthetic Bike", "bike", "bike")
	fs := newActivityPhotoStorageTestFS(t, pool)
	h := &Handler{DB: db, ShadowFS: fs}
	docID := insertStoredGearDocument(t, pool, fs, userID, gearID, "text/html", "page.html", []byte("<!DOCTYPE html><html></html>"))

	for _, https := range []bool{false, true} {
		handler := middleware.SecurityHeaders(func() bool { return https })(http.HandlerFunc(h.DownloadGearDocument))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, newGearDocumentDownloadRequest(userID, docID))
		if rr.Code != http.StatusOK {
			t.Fatalf("https=%v: status = %d; body=%s", https, rr.Code, rr.Body.String())
		}
		csp := rr.Header().Values("Content-Security-Policy")
		if len(csp) != 1 {
			t.Fatalf("https=%v: Content-Security-Policy values = %q, want exactly one", https, csp)
		}
		if !cspHasDirective(csp[0], "sandbox") || !cspHasDirective(csp[0], "default-src 'none'") {
			t.Errorf("https=%v: Content-Security-Policy = %q, want the stored-file policy", https, csp[0])
		}
		if got := rr.Header().Values("X-Content-Type-Options"); len(got) != 1 || got[0] != "nosniff" {
			t.Errorf("https=%v: X-Content-Type-Options = %q, want one nosniff", https, got)
		}
		assertStoredFileHeaders(t, rr.Header(), storedFileWant{"application/octet-stream", "attachment", "page.html"})
	}
}

func TestServeResolvedFileErrorsCarryNoFileHeaders(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "gone", http.StatusInternalServerError)
	}))
	defer failing.Close()
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()

	cases := []struct {
		name       string
		resolved   shadowfs.ResolvedFile
		wantStatus int
	}{
		{"local missing", shadowfs.ResolvedFile{Type: "local", Path: filepath.Join(t.TempDir(), "missing"), ContentType: "application/pdf", FileName: "a.pdf"}, http.StatusNotFound},
		{"s3 upstream error", shadowfs.ResolvedFile{Type: "s3", URL: failing.URL, ContentType: "application/pdf", FileName: "b.pdf"}, http.StatusBadGateway},
		{"s3 unreachable", shadowfs.ResolvedFile{Type: "s3", URL: closedURL, ContentType: "application/pdf", FileName: "c.pdf"}, http.StatusBadGateway},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			serveResolvedFile(rr, httptest.NewRequest(http.MethodGet, "/api/v1/files/x", nil), tc.resolved)
			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", rr.Code, tc.wantStatus)
			}
			if cd := rr.Header().Get("Content-Disposition"); cd != "" {
				t.Errorf("error response carries Content-Disposition %q", cd)
			}
			if cc := rr.Header().Get("Cache-Control"); cc != "" {
				t.Errorf("error response carries Cache-Control %q", cc)
			}
		})
	}
}

func TestRoutePhotoStreamErrorCarriesNoFileHeaders(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	fs := newRoutePhotoStorageTestFS(t, pool, "local")
	h := &Handler{DB: db, ShadowFS: fs}
	routeID := insertTestRoute(t, h, userID)

	uploadRR := httptest.NewRecorder()
	h.UploadRoutePhoto(uploadRR, newRoutePhotoUploadRequest(t, userID, routeID, "synthetic-route-photo.jpg", jpegPatternTestImage(t, 64, 64, 90)))
	if uploadRR.Code != http.StatusCreated {
		t.Fatalf("UploadRoutePhoto status = %d; body=%s", uploadRR.Code, uploadRR.Body.String())
	}
	var uploaded model.RoutePhoto
	if err := json.NewDecoder(uploadRR.Body).Decode(&uploaded); err != nil {
		t.Fatalf("decode upload: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `
		UPDATE user_files SET storage_path = 'missing/synthetic.jpg'
		WHERE id = (SELECT file_id FROM route_photos WHERE id = $1)`, uploaded.ID); err != nil {
		t.Fatalf("point file at a missing blob: %v", err)
	}

	rr := httptest.NewRecorder()
	h.StreamRoutePhotoFull(rr, newRoutePhotoStreamRequest(userID, routeID, uploaded.ID, "full"))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body=%s", rr.Code, rr.Body.String())
	}
	if cd := rr.Header().Get("Content-Disposition"); cd != "" {
		t.Errorf("error response carries Content-Disposition %q", cd)
	}
}

func TestServeResolvedFileDoesNotLogTheAddress(t *testing.T) {
	upstream := httptest.NewServer(http.NotFoundHandler())
	upstream.Close()
	logs := captureLogs(t)

	rec := httptest.NewRecorder()
	serveResolvedFile(rec, httptest.NewRequest(http.MethodGet, "/", nil), shadowfs.ResolvedFile{
		Type: "s3", URL: upstream.URL + "/bucket/photo.jpg?X-Amz-Signature=abc123", ContentType: "image/jpeg", FileName: "photo.jpg",
	})

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rec.Code)
	}
	if !strings.Contains(logs.String(), "fetch S3") || !strings.Contains(logs.String(), "refused") {
		t.Fatalf("the failure is not logged with its cause: %s", logs)
	}
	if strings.Contains(logs.String(), "bucket") || strings.Contains(logs.String(), "abc123") {
		t.Errorf("the log names the address of the file: %s", logs)
	}
}
