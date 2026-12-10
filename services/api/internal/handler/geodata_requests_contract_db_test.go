package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func TestGeodataRequestsAPI_CreateRefusals(t *testing.T) {
	e := newGeoRequestEnv(t)
	e.settings.values[settings.GeodataRequestsEnabledKey] = "true"
	e.settings.values[settings.GeodataMaxBBoxSqDegKey] = "4"
	alice := e.user(false)
	bob := e.user(false)

	// The list names the rectangle limit the server enforces.
	list := decodeAs[GeodataOwnRequests](t, e.as(alice, http.MethodGet, "/api/v1/geodata/requests", ""))
	if list.MaxBBoxSqDeg != 4 {
		t.Fatalf("max_bbox_sq_deg = %v, want the setting", list.MaxBBoxSqDeg)
	}

	// A second pending request for the same region is a duplicate; another
	// user's is not.
	lux := `{"kind":"catalog","region_id":"luxembourg","features":["osm_data"]}`
	e.expect(e.as(alice, http.MethodPost, "/api/v1/geodata/requests", lux), http.StatusCreated, "")
	e.expect(e.as(alice, http.MethodPost, "/api/v1/geodata/requests",
		`{"kind":"catalog","region_id":"luxembourg","features":["osm_data","elevation"]}`),
		http.StatusConflict, geodataErrRequestDuplicate)
	e.expect(e.as(bob, http.MethodPost, "/api/v1/geodata/requests", lux), http.StatusCreated, "")

	// A region that is an area with every requested feature is refused
	// with the area's features; a missing feature can be requested.
	e.create("liechtenstein", "osm_data", "elevation")
	rr := e.as(alice, http.MethodPost, "/api/v1/geodata/requests",
		`{"kind":"catalog","region_id":"liechtenstein","features":["elevation"]}`)
	e.expect(rr, http.StatusUnprocessableEntity, geodata.CodeFeaturesAvailable)
	if !strings.Contains(rr.Body.String(), `"features":["osm_data","elevation"]`) {
		t.Fatalf("refusal does not name the area's features: %s", rr.Body.String())
	}
	e.expect(e.as(alice, http.MethodPost, "/api/v1/geodata/requests",
		`{"kind":"catalog","region_id":"liechtenstein","features":["osm_data","coverage"]}`), http.StatusCreated, "")
}

// The admins are told about a new request without its rectangle and its
// note: those stay in the request, which only admins and the requester
// read.
func TestGeodataRequestsAPI_AdminNotificationLeavesOutRectangleAndNote(t *testing.T) {
	e := newGeoRequestEnv(t)
	e.settings.values[settings.GeodataRequestsEnabledKey] = "true"
	alice := e.user(false)
	admin := e.user(true)
	rr := e.as(alice, http.MethodPost, "/api/v1/geodata/requests", requestRect)
	e.expect(rr, http.StatusCreated, "")
	created := decodeAs[GeodataOwnRequest](t, rr)

	var data string
	if err := e.tx.QueryRow(context.Background(), `
		SELECT data::text FROM notifications
		 WHERE user_id = $1 AND data->>'key' = $2 AND data->'params'->>'request_id' = $3`,
		admin, geodata.NotifyAreaRequestCreated, created.ID).Scan(&data); err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"Wanderungen", "min_lon", "max_lat", "49.6", `"note":`, `"bbox":`} {
		if strings.Contains(data, leak) {
			t.Errorf("admin notification contains %q: %s", leak, data)
		}
	}
	// Negative control: the request itself holds both.
	got, err := geodata.GetAdminAreaRequest(context.Background(), e.tx, created.ID)
	if err != nil || got.BBox == nil || got.Note != "Für Wanderungen" {
		t.Fatalf("stored request = %+v, %v", got, err)
	}
}

func TestGeodataRequestsAPI_ApprovalNoteStateAndAdminPages(t *testing.T) {
	e := newGeoRequestEnv(t)
	e.settings.values[settings.GeodataRequestsEnabledKey] = "true"
	alice := e.user(false)
	gone := e.user(false)
	admin := e.user(true)
	rr := e.as(alice, http.MethodPost, "/api/v1/geodata/requests", `{"kind":"catalog","region_id":"luxembourg","features":["osm_data"]}`)
	e.expect(rr, http.StatusCreated, "")
	req := decodeAs[GeodataOwnRequest](t, rr)
	e.expect(e.as(gone, http.MethodPost, "/api/v1/geodata/requests", requestRect), http.StatusCreated, "")
	e.exec(`UPDATE users SET deleted_at = now() WHERE id = $1`, gone)

	// The add that approves carries a note to the requester; a note that is
	// too long refuses the add.
	e.expect(e.as(admin, http.MethodPost, "/api/v1/admin/geodata/areas",
		`{"kind":"catalog","region_id":"luxembourg","features":["osm_data"],"request_id":"`+req.ID+
			`","request_note":"`+strings.Repeat("x", geodata.MaxAreaRequestNote+1)+`"}`),
		http.StatusUnprocessableEntity, geodata.CodeRequestNoteTooLong)
	e.expect(e.as(admin, http.MethodPost, "/api/v1/admin/geodata/areas",
		`{"kind":"catalog","region_id":"luxembourg","features":["osm_data"],"request_id":"`+req.ID+
			`","request_note":" Etwas kleiner angelegt "}`), http.StatusCreated, "")

	// The requester sees the note and the state of the area, derived from
	// it: preparing until its first run applied it.
	own := decodeAs[GeodataOwnRequests](t, e.as(alice, http.MethodGet, "/api/v1/geodata/requests", ""))
	if len(own.Requests) != 1 || own.Requests[0].DecisionNote == nil ||
		*own.Requests[0].DecisionNote != "Etwas kleiner angelegt" || own.Requests[0].AreaState == nil ||
		*own.Requests[0].AreaState != geodata.RequestAreaPreparing {
		t.Fatalf("own request after the approval = %+v", own.Requests)
	}
	e.exec(`UPDATE geo_areas SET applied_rev = desired_rev WHERE id = 'luxembourg'`)
	own = decodeAs[GeodataOwnRequests](t, e.as(alice, http.MethodGet, "/api/v1/geodata/requests", ""))
	if own.Requests[0].AreaState == nil || *own.Requests[0].AreaState != geodata.RequestAreaReady {
		t.Fatalf("own request after the first run = %+v", own.Requests[0])
	}

	// The admin list pages with limit and cursor and marks a requester in
	// the deletion period.
	seen := map[string]GeodataAdminRequest{}
	path := "/api/v1/admin/geodata/requests?limit=1"
	for range 50 {
		rr := e.as(admin, http.MethodGet, path, "")
		e.expect(rr, http.StatusOK, "")
		page := decodeAs[GeodataAdminRequests](t, rr)
		if len(page.Requests) > 1 {
			t.Fatalf("page of %d with limit 1", len(page.Requests))
		}
		for _, x := range page.Requests {
			seen[x.Requester.ID] = x
		}
		if page.NextCursor == nil {
			break
		}
		path = "/api/v1/admin/geodata/requests?limit=1&cursor=" + *page.NextCursor
	}
	if a, ok := seen[alice]; !ok || a.RequesterDeleted || a.AreaState == nil {
		t.Fatalf("alice's request in the admin list = %+v", a)
	}
	if g, ok := seen[gone]; !ok || !g.RequesterDeleted {
		t.Fatalf("request of the deleted account = %+v", g)
	}
	for _, q := range []string{"limit=0", "limit=201", "limit=x", "cursor=nonsense"} {
		e.expect(e.as(admin, http.MethodGet, "/api/v1/admin/geodata/requests?"+q, ""), http.StatusBadRequest,
			geodataErrInvalidRequest)
	}
}
