package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func assertCachePolicy(t *testing.T, h http.Header, want httpcache.Policy) {
	t.Helper()
	if got := h.Values("Cache-Control"); len(got) != 1 || got[0] != want.String() {
		t.Errorf("Cache-Control = %q, want one %q", got, want)
	}
	if got := h.Get("Expires"); got != "" {
		t.Errorf("Expires = %q, want none", got)
	}
}

// A stored file is reused by the browser only after the server confirmed it,
// and is not stored at all where the answer has no validator.
func TestServeResolvedFileCachePolicy(t *testing.T) {
	body := []byte("synthetic file body")
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	modified := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
	storedVersion := `"stored-version"`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// What the object store says about caching must not reach the browser.
		w.Header().Set("Cache-Control", "public, max-age=600")
		if storedVersion != "" {
			w.Header().Set("ETag", storedVersion)
		}
		_, _ = w.Write(body)
	}))
	defer upstream.Close()

	const fileID = "00000000-0000-4000-8000-00000000000b"
	local := shadowfs.ResolvedFile{Type: "local", FileID: fileID, Path: path, ContentType: "image/jpeg", FileName: "a.jpg"}
	stored := shadowfs.ResolvedFile{Type: "s3", FileID: fileID, URL: upstream.URL, ContentType: "image/jpeg", FileName: "c.jpg"}
	serve := func(resolved shadowfs.ResolvedFile, prepare func(http.Header, *http.Request)) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/files/x", nil)
		if prepare != nil {
			prepare(rr.Header(), req)
		}
		httpcache.DefaultNoStore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			serveResolvedFile(w, r, resolved)
		})).ServeHTTP(rr, req)
		return rr
	}
	ifNoneMatch := func(version string) func(http.Header, *http.Request) {
		return func(_ http.Header, req *http.Request) { req.Header.Set("If-None-Match", version) }
	}

	for name, resolved := range map[string]shadowfs.ResolvedFile{"local file": local, "object store": stored} {
		t.Run(name, func(t *testing.T) {
			first := serve(resolved, nil)
			if first.Code != http.StatusOK || !bytes.Equal(first.Body.Bytes(), body) {
				t.Fatalf("status = %d, body = %q", first.Code, first.Body.String())
			}
			assertCachePolicy(t, first.Header(), httpcache.PrivateRevalidate)
			version := first.Header().Get("ETag")
			if version == "" || version == storedVersion || strings.Contains(version, fileID) {
				t.Fatalf("ETag = %q, want a value of its own that shows neither the file ID nor the mark of the object store", version)
			}
			if got := first.Header().Get("Last-Modified"); got != "" {
				t.Errorf("Last-Modified = %q, want none: only the ETag confirms a copy", got)
			}

			again := serve(resolved, ifNoneMatch(version))
			if again.Code != http.StatusNotModified || again.Body.Len() != 0 {
				t.Fatalf("unchanged file: status = %d, body length = %d, want 304 without a body", again.Code, again.Body.Len())
			}
			assertCachePolicy(t, again.Header(), httpcache.PrivateRevalidate)

			other := serve(resolved, ifNoneMatch(`"another-version"`))
			if other.Code != http.StatusOK || !bytes.Equal(other.Body.Bytes(), body) {
				t.Fatalf("other version: status = %d, body = %q", other.Code, other.Body.String())
			}
			byTime := serve(resolved, func(_ http.Header, req *http.Request) {
				req.Header.Set("If-Modified-Since", modified.Add(time.Hour).Format(http.TimeFormat))
			})
			if byTime.Code != http.StatusOK || !bytes.Equal(byTime.Body.Bytes(), body) {
				t.Fatalf("a time alone confirmed the copy: status = %d", byTime.Code)
			}
		})
	}
	t.Run("the same content under another file ID is another version", func(t *testing.T) {
		otherFile := local
		otherFile.FileID = "00000000-0000-4000-8000-00000000000c"
		if a, b := serve(local, nil).Header().Get("ETag"), serve(otherFile, nil).Header().Get("ETag"); a == b {
			t.Fatalf("both files carry the ETag %q", a)
		}
	})
	t.Run("without a validator nothing is stored", func(t *testing.T) {
		unnamed := local
		unnamed.FileID = ""
		storedVersion = ""
		for name, resolved := range map[string]shadowfs.ResolvedFile{"local file without an ID": unnamed, "object store without a version": stored} {
			rr := serve(resolved, nil)
			if rr.Code != http.StatusOK || !bytes.Equal(rr.Body.Bytes(), body) {
				t.Fatalf("%s: status = %d, body = %q", name, rr.Code, rr.Body.String())
			}
			assertCachePolicy(t, rr.Header(), httpcache.NoStore)
			if got := rr.Header().Get("ETag") + rr.Header().Get("Last-Modified"); got != "" {
				t.Errorf("%s: validator %q, want none", name, got)
			}
		}
	})
	t.Run("policy of the caller wins", func(t *testing.T) {
		rr := serve(local, func(h http.Header, _ *http.Request) { httpcache.Set(h, httpcache.NoStore) })
		assertCachePolicy(t, rr.Header(), httpcache.NoStore)
	})
}

// Files of an account are streamed without a validator and are therefore
// never stored: gear documents, route photos and queued imports.
func TestAccountFileStreamsAreNotStored(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	ctx := context.Background()

	t.Run("gear document", func(t *testing.T) {
		fs := newActivityPhotoStorageTestFS(t, pool)
		h := &Handler{DB: db, ShadowFS: fs}
		gearID := insertTestGear(t, pool, userID, "Synthetic Bike", "bike", "bike")
		docID := insertStoredGearDocument(t, pool, fs, userID, gearID, "application/pdf", "manual.pdf", []byte("%PDF-1.4\n%%EOF\n"))
		rr := httptest.NewRecorder()
		h.DownloadGearDocument(rr, newGearDocumentDownloadRequest(userID, docID))
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d; body=%s", rr.Code, rr.Body.String())
		}
		assertCachePolicy(t, rr.Header(), httpcache.NoStore)
	})

	t.Run("route photo", func(t *testing.T) {
		h := &Handler{DB: db, ShadowFS: newRoutePhotoStorageTestFS(t, pool, "local")}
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
		rr := httptest.NewRecorder()
		h.StreamRoutePhotoFull(rr, newRoutePhotoStreamRequest(userID, routeID, uploaded.ID, "full"))
		if rr.Code != http.StatusOK {
			t.Fatalf("stream status = %d; body=%s", rr.Code, rr.Body.String())
		}
		assertCachePolicy(t, rr.Header(), httpcache.NoStore)
	})

	t.Run("queued import", func(t *testing.T) {
		fs := newActivityPhotoStorageTestFS(t, pool)
		h := &Handler{DB: db, ShadowFS: fs}
		put := func(name string) string {
			data := []byte("synthetic image bytes")
			rec, err := fs.Put(ctx, shadowfs.FileEntry{
				UserID: userID, FileType: "media", ContentType: "image/jpeg", FileName: name, SizeBytes: int64(len(data)),
			}, bytes.NewReader(data))
			if err != nil {
				t.Fatalf("put %s: %v", name, err)
			}
			return rec.ID
		}
		request := func(queueID, kind string) *http.Request {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/import-queue/"+queueID+"/"+kind, nil)
			routeCtx := chi.NewRouteContext()
			routeCtx.URLParams.Add("id", queueID)
			return req.WithContext(withUserAndAdmin(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx), userID, false))
		}
		for _, tc := range []struct {
			name     string
			metadata map[string]any
			serve    func(http.ResponseWriter, *http.Request)
			kind     string
		}{
			{"original as preview", map[string]any{"file_store_id": put("queued.jpg")}, h.GetImportQueueItemPreview, "preview"},
			{"thumbnail as preview", map[string]any{"file_store_id_thumb": put("queued-thumb.jpg")}, h.GetImportQueueItemPreview, "preview"},
			{"thumbnail", map[string]any{"file_store_id_thumb": put("thumb.jpg")}, h.GetImportQueueItemThumb, "thumb"},
			{"original as thumbnail", map[string]any{"file_store_id": put("original.jpg")}, h.GetImportQueueItemThumb, "thumb"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				queueID, err := db.CreateImportQueueItem(ctx, database.ImportQueueItem{
					UserID: userID, QueueType: "image_no_exif", OriginalFilename: "queued.jpg", ContentType: "image/jpeg", Metadata: tc.metadata,
				})
				if err != nil {
					t.Fatalf("create queue item: %v", err)
				}
				rr := httptest.NewRecorder()
				tc.serve(rr, request(queueID, tc.kind))
				if rr.Code != http.StatusOK {
					t.Fatalf("status = %d; body=%s", rr.Code, rr.Body.String())
				}
				assertCachePolicy(t, rr.Header(), httpcache.NoStore)
			})
		}
	})
}

// A validator never answers before the access check: another account that
// sends the validator of the owner's copy gets the same refusal as without it.
func TestStoredFileIsNotConfirmedForAnotherAccount(t *testing.T) {
	pool := fusionTestPool(t)
	owner := insertTestUser(t, pool)
	other := insertTestUser(t, pool)
	fs := newActivityPhotoStorageTestFS(t, pool)
	h := &Handler{DB: &database.DB{Pool: pool}, ShadowFS: fs}

	data := []byte("synthetic image bytes")
	rec, err := fs.Put(context.Background(), shadowfs.FileEntry{
		UserID: owner, FileType: "media", ContentType: "image/jpeg", FileName: "cover.jpg", SizeBytes: int64(len(data)),
	}, bytes.NewReader(data))
	if err != nil {
		t.Fatalf("put file: %v", err)
	}
	serve := func(userID, ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/files/"+rec.ID, nil)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		routeCtx := chi.NewRouteContext()
		routeCtx.URLParams.Add("fileID", rec.ID)
		req = req.WithContext(withUserAndAdmin(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx), userID, false))
		rr := httptest.NewRecorder()
		h.ServeFile(rr, req)
		return rr
	}

	first := serve(owner, "")
	validator := first.Header().Get("ETag")
	if first.Code != http.StatusOK || validator == "" {
		t.Fatalf("owner: status = %d, ETag = %q", first.Code, validator)
	}
	assertCachePolicy(t, first.Header(), httpcache.PrivateRevalidate)

	if again := serve(owner, validator); again.Code != http.StatusNotModified {
		t.Fatalf("owner with validator: status = %d, want 304", again.Code)
	}

	plain := serve(other, "")
	withValidator := serve(other, validator)
	if plain.Code != http.StatusNotFound || withValidator.Code != plain.Code {
		t.Fatalf("other account: status = %d without and %d with the validator, want 404 twice", plain.Code, withValidator.Code)
	}
	if withValidator.Body.String() != plain.Body.String() {
		t.Errorf("other account: the validator changed the refusal")
	}
	for _, rr := range []*httptest.ResponseRecorder{plain, withValidator} {
		if got := rr.Header().Get("ETag") + rr.Header().Get("Last-Modified") + rr.Header().Get("Cache-Control"); got != "" {
			t.Errorf("refusal carries file headers %q", got)
		}
	}
}
