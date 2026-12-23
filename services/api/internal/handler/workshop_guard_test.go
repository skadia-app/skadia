package handler

import (
	"encoding/json"
	"image/color"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

func TestWorkshopGuardLegacyForms(t *testing.T) {
	h, owner, pool := gearCRUDTestHandler(t)
	ctx := t.Context()
	gear := insertTestGear(t, pool, owner, "Tour", "bike", "bike")
	var part string
	if err := pool.QueryRow(ctx, `INSERT INTO gear_components(gear_id,name,type,installed_at) VALUES ($1,'Wheel','wheel',now()-interval '1 day') RETURNING id`, gear).Scan(&part); err != nil {
		t.Fatal(err)
	}
	if res, err := h.DB.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v %v", res, err)
	}
	checkConflict := func(r *httptest.ResponseRecorder) {
		t.Helper()
		var problem struct {
			Code, Reason, Detail string
			Details              struct{ Reason string }
		}
		if r.Code != http.StatusConflict || json.Unmarshal(r.Body.Bytes(), &problem) != nil || problem.Code != "workshop_preview_required" ||
			problem.Reason != database.WorkshopConflictCost || problem.Details.Reason != problem.Reason || problem.Detail == "" {
			t.Fatalf("want workshop conflict, got %d %s", r.Code, r.Body.String())
		}
	}
	rr := doUpdateGear(t, h, owner, gear, map[string]any{"name": "Renamed"})
	if rr.Code != http.StatusOK {
		t.Fatalf("metadata edit: %d %s", rr.Code, rr.Body.String())
	}
	// A price needs a payer the old form cannot name.
	priced := []any{map[string]any{"id": part, "name": "Wheel", "type": "wheel", "purchase_price": 80}}
	checkConflict(doUpdateGear(t, h, owner, gear, map[string]any{"name": "Lost", "components": priced}))
	g, err := h.DB.GetGear(ctx, gear)
	if err != nil || g.Name != "Renamed" || len(g.Components) != 1 || g.Components[0].ID != part {
		t.Fatalf("partial form applied: %+v %v", g, err)
	}
	// The list states every part. One it leaves out goes, but its history stays.
	if rr = doUpdateGear(t, h, owner, gear, map[string]any{"components": []any{}}); rr.Code != http.StatusOK {
		t.Fatalf("drop the parts: %d %s", rr.Code, rr.Body.String())
	}
	var retired bool
	if err := pool.QueryRow(ctx, `SELECT is_retired FROM gear_components WHERE user_id=$1 AND id=$2`, owner, part).Scan(&retired); err != nil || !retired {
		t.Fatalf("retired=%v %v", retired, err)
	}
	// A new item has one meaning and becomes a workshop entry.
	rr = doCreateGear(t, h, owner, map[string]any{"name": "New", "type": "bike"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create after takeover: %d %s", rr.Code, rr.Body.String())
	}
	var entries int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workshop_operations WHERE user_id=$1 AND kind='create'`, owner).Scan(&entries); err != nil || entries != 1 {
		t.Fatalf("create entries=%d %v", entries, err)
	}
}

// Deleting work cancels its entry; the evidence stays with the history.
func TestWorkshopGuardPreservesServiceAttachment(t *testing.T) {
	h, owner, pool := gearCRUDTestHandler(t)
	h.ShadowFS = newActivityPhotoStorageTestFS(t, pool)
	ctx := t.Context()
	gear := insertTestGear(t, pool, owner, "Tour", "bike", "bike")
	var service string
	if err := pool.QueryRow(ctx, `WITH part AS (INSERT INTO gear_components(gear_id,name,type) VALUES($1,'Wheel','other') RETURNING id)
 INSERT INTO gear_service_events(component_id) SELECT id FROM part RETURNING id`, gear).Scan(&service); err != nil {
		t.Fatal(err)
	}
	if res, err := h.DB.RunWorkshopTakeover(ctx, owner, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v %v", res, err)
	}
	upload := newGearDocumentUploadRequest(t, owner, gear, "service.jpg", "image/jpeg", jpegTestImage(t, 24, 24, color.RGBA{R: 120, A: 255}, 90), "photo")
	rr := httptest.NewRecorder()
	h.UploadGearDocument(rr, upload)
	if rr.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", rr.Code, rr.Body.String())
	}
	var file string
	if err := pool.QueryRow(ctx, `UPDATE gear_documents SET gear_id=NULL,service_event_id=$1 WHERE gear_id=$2 RETURNING file_id`, service, gear).Scan(&file); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(withUserAndAdmin(ctx, owner, false), http.MethodDelete, "/gear/services/"+service, nil)
	rr = httptest.NewRecorder()
	h.DeleteServiceEvent(rr, injectChiURLParam(req, "id", service))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rr.Code, rr.Body.String())
	}
	var linked bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM gear_documents WHERE user_id=$1 AND file_id=$2 AND service_event_id=$3)`, owner, file, service).Scan(&linked); err != nil || !linked {
		t.Fatalf("lost service link: %v", err)
	}
	reader, err := h.ShadowFS.Get(ctx, owner, file)
	if err != nil {
		t.Fatalf("lost service attachment: %v", err)
	}
	reader.Close()
}
