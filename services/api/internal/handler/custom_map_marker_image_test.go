package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type markerImageEnv struct {
	h        *Handler
	pool     *pgxpool.Pool
	ownerID  string
	otherID  string
	mapID    string
	markerID string
}

func newMarkerImageEnv(t *testing.T) markerImageEnv {
	t.Helper()
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	ownerID := insertTestUser(t, pool)
	otherID := insertTestUser(t, pool)
	ctx := context.Background()
	cm, err := db.CreateCustomMap(ctx, ownerID, "Synthetic Map", "#112233", nil)
	if err != nil {
		t.Fatalf("CreateCustomMap: %v", err)
	}
	mk, err := db.CreateCustomMapMarker(ctx, cm.ID, ownerID, model.CreateMarkerRequest{Name: "Synthetic Marker", Lat: 46.5, Lng: 9.5})
	if err != nil {
		t.Fatalf("CreateCustomMapMarker: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM custom_maps WHERE user_id = $1`, ownerID)
	})
	return markerImageEnv{
		h:        &Handler{DB: db, ShadowFS: newActivityPhotoStorageTestFS(t, pool)},
		pool:     pool,
		ownerID:  ownerID,
		otherID:  otherID,
		mapID:    cm.ID,
		markerID: mk.ID,
	}
}

func markerImageRequest(method, userID, mapID, markerID string, body *bytes.Buffer, contentType string) *http.Request {
	if body == nil {
		body = &bytes.Buffer{}
	}
	req := httptest.NewRequest(method, "/api/v1/custom-maps/"+mapID+"/markers/"+markerID+"/image", body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mapID", mapID)
	rctx.URLParams.Add("markerID", markerID)
	ctx := context.WithValue(withUserAndAdmin(req.Context(), userID, false), chi.RouteCtxKey, rctx)
	return req.WithContext(ctx)
}

func (e markerImageEnv) upload(t *testing.T, userID, mapID, markerID string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", "synthetic-marker.jpg")
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatalf("write part: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	w := httptest.NewRecorder()
	e.h.UploadCustomMapMarkerImage(w, markerImageRequest(http.MethodPost, userID, mapID, markerID, &body, mw.FormDataContentType()))
	return w
}

func (e markerImageEnv) serve(userID, mapID, markerID string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	e.h.ServeCustomMapMarkerImage(w, markerImageRequest(http.MethodGet, userID, mapID, markerID, nil, ""))
	return w
}

func (e markerImageEnv) clear(userID, mapID, markerID string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	e.h.ClearCustomMapMarkerImage(w, markerImageRequest(http.MethodDelete, userID, mapID, markerID, nil, ""))
	return w
}

func decodeMarker(t *testing.T, w *httptest.ResponseRecorder) model.CustomMapMarker {
	t.Helper()
	var mk model.CustomMapMarker
	if err := json.Unmarshal(w.Body.Bytes(), &mk); err != nil {
		t.Fatalf("decode marker: %v (%s)", err, w.Body.String())
	}
	return mk
}

func (e markerImageEnv) storedFiles(t *testing.T, fileID string) int {
	t.Helper()
	return countRows(t, e.pool, `SELECT count(*) FROM user_files WHERE id = $1`, fileID)
}

func TestCustomMapMarkerImageLifecycle(t *testing.T) {
	e := newMarkerImageEnv(t)
	first := jpegPatternTestImage(t, 64, 64, 90)
	second := jpegPatternTestImage(t, 48, 32, 80)

	w := e.serve(e.ownerID, e.mapID, e.markerID)
	expectStatus(t, w, http.StatusNotFound, "serve before upload")

	w = e.upload(t, e.ownerID, e.mapID, e.markerID, first)
	expectStatus(t, w, http.StatusOK, "first upload")
	firstID := decodeMarker(t, w).ImageFileID
	if firstID == nil {
		t.Fatalf("upload response carries no image_file_id: %s", w.Body.String())
	}

	// The list reports the image, the image can be fetched.
	markers, err := e.h.DB.ListCustomMapMarkers(context.Background(), e.mapID, e.ownerID)
	if err != nil || len(markers) != 1 {
		t.Fatalf("ListCustomMapMarkers = %d markers, err %v", len(markers), err)
	}
	if markers[0].ImageFileID == nil || *markers[0].ImageFileID != *firstID {
		t.Fatalf("listed image_file_id = %v, want %s", markers[0].ImageFileID, *firstID)
	}
	w = e.serve(e.ownerID, e.mapID, e.markerID)
	expectStatus(t, w, http.StatusOK, "serve after upload")
	if !bytes.Equal(w.Body.Bytes(), first) {
		t.Fatalf("served %d bytes, want the %d uploaded bytes", w.Body.Len(), len(first))
	}
	if ct := w.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("Content-Type = %q, want image/jpeg", ct)
	}
	if cache := w.Header().Get("Cache-Control"); cache != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cache)
	}

	// A replacement points the marker at a new file and deletes the old one.
	w = e.upload(t, e.ownerID, e.mapID, e.markerID, second)
	expectStatus(t, w, http.StatusOK, "replacing upload")
	secondID := decodeMarker(t, w).ImageFileID
	if secondID == nil || *secondID == *firstID {
		t.Fatalf("replacement image_file_id = %v, want an ID other than %s", secondID, *firstID)
	}
	if n := e.storedFiles(t, *firstID); n != 0 {
		t.Fatalf("replaced image file still stored (%d rows)", n)
	}
	w = e.serve(e.ownerID, e.mapID, e.markerID)
	expectStatus(t, w, http.StatusOK, "serve after replacement")
	if !bytes.Equal(w.Body.Bytes(), second) {
		t.Fatalf("served the replaced image after the replacement")
	}
	stale := markerImageRequest(http.MethodGet, e.ownerID, e.mapID, e.markerID, nil, "")
	stale.URL.RawQuery = "v=" + *firstID
	w = httptest.NewRecorder()
	e.h.ServeCustomMapMarkerImage(w, stale)
	expectStatus(t, w, http.StatusNotFound, "serve old image version")

	// Removing the image deletes the file and clears the reference.
	w = e.clear(e.ownerID, e.mapID, e.markerID)
	expectStatus(t, w, http.StatusOK, "remove image")
	if got := decodeMarker(t, w).ImageFileID; got != nil {
		t.Fatalf("image_file_id after removal = %v, want null", *got)
	}
	if n := e.storedFiles(t, *secondID); n != 0 {
		t.Fatalf("removed image file still stored (%d rows)", n)
	}
	w = e.serve(e.ownerID, e.mapID, e.markerID)
	expectStatus(t, w, http.StatusNotFound, "serve after removal")

	// Removing a missing image is not an error.
	w = e.clear(e.ownerID, e.mapID, e.markerID)
	expectStatus(t, w, http.StatusOK, "remove missing image")
}

func TestCustomMapMarkerImageRoutesCheckOwnership(t *testing.T) {
	e := newMarkerImageEnv(t)
	data := jpegPatternTestImage(t, 32, 32, 90)

	w := e.upload(t, e.ownerID, e.mapID, e.markerID, data)
	expectStatus(t, w, http.StatusOK, "owner upload")
	ownerFileID := *decodeMarker(t, w).ImageFileID

	// Another user, and a map that does not hold the marker, reach nothing.
	otherMapID := queryString(t, e.pool,
		`INSERT INTO custom_maps (user_id, name, color) VALUES ($1, 'Synthetic Other Map', '#445566') RETURNING id::text`, e.ownerID)
	for name, c := range map[string]struct{ userID, mapID string }{
		"other user":      {e.otherID, e.mapID},
		"other users map": {e.otherID, otherMapID},
		"wrong map":       {e.ownerID, otherMapID},
	} {
		expectStatus(t, e.serve(c.userID, c.mapID, e.markerID), http.StatusNotFound, name+": serve")
		expectStatus(t, e.upload(t, c.userID, c.mapID, e.markerID, data), http.StatusNotFound, name+": upload")
		expectStatus(t, e.clear(c.userID, c.mapID, e.markerID), http.StatusNotFound, name+": remove")
	}

	if n := countRows(t, e.pool, `SELECT count(*) FROM user_files WHERE user_id = $1`, e.otherID); n != 0 {
		t.Fatalf("rejected uploads stored %d file(s) for the other user", n)
	}
	if n := countRows(t, e.pool, `SELECT count(*) FROM user_files WHERE user_id = $1`, e.ownerID); n != 1 {
		t.Fatalf("owner has %d stored file(s), want only the marker image", n)
	}
	if n := e.storedFiles(t, ownerFileID); n != 1 {
		t.Fatalf("owner image file was removed by a foreign request")
	}
	expectStatus(t, e.serve(e.ownerID, e.mapID, e.markerID), http.StatusOK, "owner serve after foreign requests")
}

func TestCustomMapMarkerImageUploadNeedsStorage(t *testing.T) {
	e := newMarkerImageEnv(t)
	e.h.ShadowFS = nil

	w := e.upload(t, e.ownerID, e.mapID, e.markerID, jpegPatternTestImage(t, 32, 32, 90))
	expectStatus(t, w, http.StatusServiceUnavailable, "upload without storage")
	mk, err := e.h.DB.GetCustomMapMarker(context.Background(), e.markerID, e.mapID, e.ownerID)
	if err != nil || mk.ImageFileID != nil {
		t.Fatalf("marker after rejected upload: image %v, err %v; want no image", mk.ImageFileID, err)
	}
}

func TestCustomMapMarkerImageRemovalRetainsSharedFiles(t *testing.T) {
	e := newMarkerImageEnv(t)
	data := jpegPatternTestImage(t, 32, 32, 90)
	w := e.upload(t, e.ownerID, e.mapID, e.markerID, data)
	expectStatus(t, w, http.StatusOK, "upload")
	fileID := decodeMarker(t, w).ImageFileID
	if fileID == nil {
		t.Fatal("upload response omitted image_file_id")
	}
	other, err := e.h.DB.CreateCustomMapMarker(t.Context(), e.mapID, e.ownerID, model.CreateMarkerRequest{
		Name: "Marker with the same restored image",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.h.DB.SetCustomMapMarkerImage(t.Context(), other.ID, e.mapID, e.ownerID, fileID); err != nil {
		t.Fatal(err)
	}

	expectStatus(t, e.clear(e.ownerID, e.mapID, e.markerID), http.StatusOK, "remove first reference")
	w = e.serve(e.ownerID, e.mapID, other.ID)
	expectStatus(t, w, http.StatusOK, "serve the remaining reference")
	if !bytes.Equal(w.Body.Bytes(), data) {
		t.Fatal("remaining marker lost its image")
	}

	expectStatus(t, e.clear(e.ownerID, e.mapID, other.ID), http.StatusOK, "remove the last reference")
	if n := e.storedFiles(t, *fileID); n != 0 {
		t.Fatalf("unreferenced image still stored (%d rows)", n)
	}
}

func TestCustomMapMarkerImageRemovalReportsIncompleteCleanup(t *testing.T) {
	e := newMarkerImageEnv(t)
	w := e.upload(t, e.ownerID, e.mapID, e.markerID, jpegPatternTestImage(t, 32, 32, 90))
	expectStatus(t, w, http.StatusOK, "upload")
	fileID := decodeMarker(t, w).ImageFileID
	if fileID == nil {
		t.Fatal("upload response omitted image_file_id")
	}

	e.h.ShadowFS = nil
	w = e.clear(e.ownerID, e.mapID, e.markerID)
	expectStatus(t, w, http.StatusOK, "remove image without storage")
	var result struct {
		model.CustomMapMarker
		CleanupPending bool `json:"cleanup_pending"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.ImageFileID != nil || !result.CleanupPending {
		t.Fatalf("want a detached image with pending cleanup, got %s", w.Body.String())
	}
	if n := e.storedFiles(t, *fileID); n != 1 {
		t.Fatalf("stored image count = %d, want 1 while storage is unavailable", n)
	}
}

func TestDeleteCustomMapMarkerRemovesImageFile(t *testing.T) {
	e := newMarkerImageEnv(t)
	w := e.upload(t, e.ownerID, e.mapID, e.markerID, jpegPatternTestImage(t, 32, 32, 90))
	expectStatus(t, w, http.StatusOK, "upload")
	fileID := *decodeMarker(t, w).ImageFileID

	del := markerImageRequest(http.MethodDelete, e.ownerID, e.mapID, e.markerID, nil, "")
	dw := httptest.NewRecorder()
	e.h.DeleteCustomMapMarker(dw, del)
	expectStatus(t, dw, http.StatusNoContent, "delete marker")
	if n := e.storedFiles(t, fileID); n != 0 {
		t.Fatalf("image file of the deleted marker still stored (%d rows)", n)
	}

	dw = httptest.NewRecorder()
	e.h.DeleteCustomMapMarker(dw, markerImageRequest(http.MethodDelete, e.ownerID, e.mapID, e.markerID, nil, ""))
	expectStatus(t, dw, http.StatusNotFound, "delete marker again")
}

func TestDeleteCustomMapRemovesMarkerImageFile(t *testing.T) {
	e := newMarkerImageEnv(t)
	w := e.upload(t, e.ownerID, e.mapID, e.markerID, jpegPatternTestImage(t, 32, 32, 90))
	expectStatus(t, w, http.StatusOK, "upload")
	fileID := *decodeMarker(t, w).ImageFileID

	_, err := e.h.DB.CreateCustomMapMarker(t.Context(), e.mapID, e.ownerID, model.CreateMarkerRequest{
		Name: "Marker without an image",
	})
	if err != nil {
		t.Fatal(err)
	}

	w = httptest.NewRecorder()
	e.h.DeleteCustomMap(w, markerImageRequest(http.MethodDelete, e.ownerID, e.mapID, "", nil, ""))
	expectStatus(t, w, http.StatusNoContent, "delete map")
	if n := e.storedFiles(t, fileID); n != 0 {
		t.Fatalf("image file of the deleted map still stored (%d rows)", n)
	}
}
