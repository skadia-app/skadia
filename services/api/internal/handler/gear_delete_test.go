package handler

import (
	"context"
	"image/color"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestGearComponentDeletePreservesDocumentOnFailure(t *testing.T) {
	pool := fusionTestPool(t)
	user := insertTestUser(t, pool)
	gear := insertTestGear(t, pool, user, "Touring bike", "bike", "bike")
	h := newTestHandler(t, pool)
	h.ShadowFS = newActivityPhotoStorageTestFS(t, pool)
	ctx := t.Context()
	var part string
	if err := pool.QueryRow(ctx, `INSERT INTO gear_components(gear_id,name,type) VALUES($1,'Wheel','other') RETURNING id`, gear).Scan(&part); err != nil {
		t.Fatal(err)
	}
	// A reference without a delete rule makes the first deletion fail.
	release := func() {
		if _, err := pool.Exec(context.WithoutCancel(ctx), `DROP TABLE IF EXISTS gear_component_delete_hold`); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(release)
	if _, err := pool.Exec(ctx, `CREATE TABLE gear_component_delete_hold AS SELECT id FROM gear_components WHERE id=$1::uuid`, part); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `ALTER TABLE gear_component_delete_hold ADD FOREIGN KEY (id) REFERENCES gear_components(id)`); err != nil {
		t.Fatal(err)
	}
	upload := newGearDocumentUploadRequest(t, user, gear, "wheel.jpg", "image/jpeg", jpegTestImage(t, 24, 24, color.RGBA{R: 120, A: 255}, 90), "photo")
	w := httptest.NewRecorder()
	h.UploadGearDocument(w, upload)
	if w.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", w.Code, w.Body.String())
	}
	var file string
	if err := pool.QueryRow(ctx, `UPDATE gear_documents SET gear_id=NULL,component_id=$1 WHERE gear_id=$2 RETURNING file_id`, part, gear).Scan(&file); err != nil {
		t.Fatal(err)
	}
	remove := func(id string) int {
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/gear/components/"+id, nil)
		route := chi.NewRouteContext()
		route.URLParams.Add("id", id)
		req = req.WithContext(context.WithValue(withUserAndAdmin(req.Context(), user, false), chi.RouteCtxKey, route))
		rr := httptest.NewRecorder()
		h.DeleteComponent(rr, req)
		return rr.Code
	}
	if code := remove(part); code < 400 {
		t.Fatalf("deleted a referenced component: %d", code)
	}
	reader, err := h.ShadowFS.Get(ctx, user, file)
	if err != nil {
		t.Fatalf("lost photo after rejected deletion: %v", err)
	}
	reader.Close()
	release()
	if code := remove(part); code != http.StatusNoContent {
		t.Fatalf("delete component: %d", code)
	}
	if reader, err := h.ShadowFS.Get(ctx, user, file); err == nil {
		reader.Close()
		t.Fatal("photo remained after permanent deletion")
	}
}

func TestGearDeleteKeepsSharedFileUntilLastReference(t *testing.T) {
	t.Run("remove service first", func(t *testing.T) { checkSharedGearFile(t, false) })
	t.Run("remove equipment first", func(t *testing.T) { checkSharedGearFile(t, true) })
}

func checkSharedGearFile(t *testing.T, gearFirst bool) {
	pool := fusionTestPool(t)
	user := insertTestUser(t, pool)
	gear := insertTestGear(t, pool, user, "Touring bike", "bike", "bike")
	h := newTestHandler(t, pool)
	h.ShadowFS = newActivityPhotoStorageTestFS(t, pool)
	ctx := t.Context()
	// Deleting equipment takes its own parts along, so the reference that
	// outlives it belongs to a part of other equipment.
	serviced := gear
	if gearFirst {
		serviced = insertTestGear(t, pool, user, "Gravel bike", "bike", "bike")
	}
	var service string
	if err := pool.QueryRow(ctx, `WITH part AS (INSERT INTO gear_components(gear_id,name,type) VALUES($1,'Wheel','other') RETURNING id)
 INSERT INTO gear_service_events(component_id) SELECT id FROM part RETURNING id`, serviced).Scan(&service); err != nil {
		t.Fatal(err)
	}
	upload := newGearDocumentUploadRequest(t, user, gear, "wheel.jpg", "image/jpeg", jpegTestImage(t, 24, 24, color.RGBA{R: 120, A: 255}, 90), "photo")
	w := httptest.NewRecorder()
	h.UploadGearDocument(w, upload)
	if w.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", w.Code, w.Body.String())
	}
	var file string
	if err := pool.QueryRow(ctx, `INSERT INTO gear_documents(user_id,service_event_id,doc_type,original_filename,content_type,file_size_bytes,file_id)
 SELECT user_id,$1,doc_type,original_filename,content_type,file_size_bytes,file_id FROM gear_documents WHERE gear_id=$2 RETURNING file_id`, service, gear).Scan(&file); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.Delete("/gear/services/{id}", h.DeleteServiceEvent)
	router.Delete("/gear/{id}", h.DeleteGear)
	remove := func(path string) {
		t.Helper()
		req := httptest.NewRequestWithContext(withUserAndAdmin(ctx, user, false), http.MethodDelete, path, nil)
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		if rr.Code != http.StatusNoContent {
			t.Fatalf("delete %s: %d %s", path, rr.Code, rr.Body.String())
		}
	}
	first, second := "/gear/services/"+service, "/gear/"+gear
	if gearFirst {
		first, second = second, first
	}
	remove(first)
	reader, err := h.ShadowFS.Get(ctx, user, file)
	if err != nil {
		t.Fatalf("lost shared photo: %v", err)
	}
	reader.Close()
	remove(second)
	if reader, err := h.ShadowFS.Get(ctx, user, file); err == nil {
		reader.Close()
		t.Fatal("photo remained after last document was deleted")
	}
}

func TestGearReviewOfForeignGearIsNotFound(t *testing.T) {
	pool := fusionTestPool(t)
	user, other := insertTestUser(t, pool), insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	foreign := insertTestGear(t, pool, other, "Touring bike", "bike", "bike")
	for _, id := range []string{foreign, uuid.NewString()} {
		for _, status := range []string{"rejected", "confirmed"} {
			req := httptest.NewRequest(http.MethodPatch, "/api/v1/gear/"+id+"/review", strings.NewReader(`{"review_status":"`+status+`"}`))
			req = injectChiURLParam(req.WithContext(withUserAndAdmin(req.Context(), user, false)), "id", id)
			w := httptest.NewRecorder()
			h.PatchGearReview(w, req)
			if w.Code != http.StatusNotFound {
				t.Errorf("%s: %d %s", status, w.Code, w.Body.String())
			}
		}
	}
}
