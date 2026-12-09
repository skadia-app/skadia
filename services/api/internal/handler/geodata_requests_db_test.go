package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// geoRequestEnv is a geoTestEnv whose router also serves the user routes,
// with requests made as a chosen user.
type geoRequestEnv struct {
	*geoTestEnv
	users chi.Router
}

func newGeoRequestEnv(t *testing.T) *geoRequestEnv {
	t.Helper()
	e := newGeoTestEnv(t)
	r := chi.NewRouter()
	r.Route("/api/v1", func(r chi.Router) {
		r.Route("/admin", e.h.Routes)
		e.h.UserRoutes(r)
	})
	return &geoRequestEnv{geoTestEnv: e, users: r}
}

// user inserts a user in the test transaction and returns its id.
func (e *geoRequestEnv) user(admin bool) string {
	e.t.Helper()
	id := uuid.NewString()
	e.exec(`INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
		VALUES ($1, $2, $3, true, 'test', $4)`, id, "greq_"+id[:8], "greq_"+id[:8]+"@example.com", admin)
	return id
}

func (e *geoRequestEnv) as(userID, method, path, body string) *httptest.ResponseRecorder {
	e.t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	e.users.ServeHTTP(rr, req)
	return rr
}

func (e *geoRequestEnv) notifications(userID, key, requestID string) int {
	e.t.Helper()
	var n int
	if err := e.tx.QueryRow(context.Background(), `
		SELECT count(*) FROM notifications
		 WHERE user_id = $1 AND data->>'key' = $2 AND data->'params'->>'request_id' = $3`,
		userID, key, requestID).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

const requestRect = `{"kind":"bbox","bbox":{"min_lon":6.0,"min_lat":49.6,"max_lon":6.2,"max_lat":49.8},` +
	`"features":["osm_data"],"note":"Für Wanderungen"}`

func TestGeodataRequestsAPI_SwitchAndUserLifecycle(t *testing.T) {
	e := newGeoRequestEnv(t)
	alice := e.user(false)
	bob := e.user(false)
	admin := e.user(true)

	// Off by default: the list answers, creating is refused.
	rr := e.as(alice, http.MethodGet, "/api/v1/geodata/requests", "")
	e.expect(rr, http.StatusOK, "")
	list := decodeAs[GeodataOwnRequests](t, rr)
	if list.Enabled || list.MaxPending != geodata.MaxPendingAreaRequests || list.MaxPerDay != geodata.MaxAreaRequestsPerDay ||
		list.MaxBBoxSqDeg <= 0 || list.MaxBBoxSqDeg != e.h.maxBBoxSqDeg() || list.Requests == nil || len(list.Requests) != 0 {
		t.Fatalf("list while off = %+v", list)
	}
	e.expect(e.as(alice, http.MethodPost, "/api/v1/geodata/requests", requestRect), http.StatusForbidden,
		geodataErrRequestsDisabled)

	e.settings.values[settings.GeodataRequestsEnabledKey] = "true"
	rr = e.as(alice, http.MethodPost, "/api/v1/geodata/requests", requestRect)
	e.expect(rr, http.StatusCreated, "")
	created := decodeAs[GeodataOwnRequest](t, rr)
	if created.Status != geodata.RequestPending || created.Kind != geodata.AreaKindBBox || created.BBox == nil ||
		created.Note != "Für Wanderungen" || created.RegionID != nil || created.AreaState != nil {
		t.Fatalf("created = %+v", created)
	}
	var raw map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &raw)
	for _, k := range []string{"user_id", "decided_by", "area_id", "requester"} {
		if _, ok := raw[k]; ok {
			t.Errorf("own request shows %q: %s", k, rr.Body.String())
		}
	}
	if n := e.notifications(admin, geodata.NotifyAreaRequestCreated, created.ID); n != 1 {
		t.Fatalf("admin notifications = %d", n)
	}

	rr = e.as(bob, http.MethodPost, "/api/v1/geodata/requests",
		`{"kind":"catalog","region_id":"luxembourg","features":["osm_data"]}`)
	e.expect(rr, http.StatusCreated, "")
	bobs := decodeAs[GeodataOwnRequest](t, rr)
	if bobs.RegionID == nil || *bobs.RegionID != "luxembourg" || bobs.RegionLabel == "" || bobs.BBox != nil {
		t.Fatalf("bob's request = %+v", bobs)
	}

	// Isolation: each user lists their own; bob cannot withdraw alice's
	// request (404, as for an unknown one) and it stays pending.
	list = decodeAs[GeodataOwnRequests](t, e.as(bob, http.MethodGet, "/api/v1/geodata/requests", ""))
	if !list.Enabled || len(list.Requests) != 1 || list.Requests[0].ID != bobs.ID {
		t.Fatalf("bob's list = %+v", list)
	}
	e.expect(e.as(bob, http.MethodDelete, "/api/v1/geodata/requests/"+created.ID, ""), http.StatusNotFound,
		geodataErrRequestNotFound)
	e.expect(e.as(bob, http.MethodDelete, "/api/v1/geodata/requests/not-a-uuid", ""), http.StatusNotFound,
		geodataErrRequestNotFound)
	list = decodeAs[GeodataOwnRequests](t, e.as(alice, http.MethodGet, "/api/v1/geodata/requests", ""))
	if len(list.Requests) != 1 || list.Requests[0].ID != created.ID || list.Requests[0].Status != geodata.RequestPending {
		t.Fatalf("alice's list = %+v", list)
	}

	// Validation follows the rules of an admin's add.
	for _, tc := range []struct{ body, code string }{
		{`{"kind":"bbox","bbox":{"min_lon":6,"min_lat":49,"max_lon":6.01,"max_lat":50},"features":["osm_data"]}`, geodata.CodeBBoxInvalid},
		{`{"kind":"catalog","region_id":"no-such-region","features":["osm_data"]}`, geodataErrUnknownRegion},
		{`{"kind":"catalog","region_id":"luxembourg","features":["coverage"]}`, geodata.CodeRequirementMissing},
		{`{"kind":"catalog","region_id":"luxembourg","features":["osm_data"],"note":"` + strings.Repeat("x", 1001) + `"}`,
			geodata.CodeRequestNoteTooLong},
		{`{"kind":"area","features":["osm_data"]}`, geodata.CodeRequestKindInvalid},
	} {
		e.expect(e.as(alice, http.MethodPost, "/api/v1/geodata/requests", tc.body), http.StatusUnprocessableEntity, tc.code)
	}
	e.expect(e.as(alice, http.MethodPost, "/api/v1/geodata/requests", `{"kind":"bbox","unknown":1}`),
		http.StatusBadRequest, geodataErrInvalidRequest)

	// Withdraw: once; the request leaves the list.
	e.expect(e.as(alice, http.MethodDelete, "/api/v1/geodata/requests/"+created.ID, ""), http.StatusNoContent, "")
	e.expect(e.as(alice, http.MethodDelete, "/api/v1/geodata/requests/"+created.ID, ""), http.StatusConflict,
		geodataErrRequestNotPending)
	list = decodeAs[GeodataOwnRequests](t, e.as(alice, http.MethodGet, "/api/v1/geodata/requests", ""))
	if len(list.Requests) != 0 {
		t.Fatalf("withdrawn request listed: %+v", list)
	}
}

func TestGeodataRequestsAPI_Limits(t *testing.T) {
	e := newGeoRequestEnv(t)
	e.settings.values[settings.GeodataRequestsEnabledKey] = "true"
	user := e.user(false)
	// One rectangle per request: a second pending request for the same
	// rectangle is a duplicate.
	body := func(i int) string {
		lon := 6 + 0.25*float64(i)
		b, err := json.Marshal(map[string]any{
			"kind":     "bbox",
			"bbox":     map[string]float64{"min_lon": lon, "min_lat": 49.6, "max_lon": lon + 0.2, "max_lat": 49.8},
			"features": []string{"osm_data"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	var ids []string
	for i := range geodata.MaxPendingAreaRequests {
		rr := e.as(user, http.MethodPost, "/api/v1/geodata/requests", body(i))
		e.expect(rr, http.StatusCreated, "")
		ids = append(ids, decodeAs[GeodataOwnRequest](t, rr).ID)
	}
	e.expect(e.as(user, http.MethodPost, "/api/v1/geodata/requests", body(geodata.MaxPendingAreaRequests)),
		http.StatusConflict, geodataErrRequestLimit)
	for i := range geodata.MaxAreaRequestsPerDay - geodata.MaxPendingAreaRequests {
		e.expect(e.as(user, http.MethodDelete, "/api/v1/geodata/requests/"+ids[i], ""), http.StatusNoContent, "")
		e.expect(e.as(user, http.MethodPost, "/api/v1/geodata/requests", body(geodata.MaxPendingAreaRequests+i)),
			http.StatusCreated, "")
	}
	list := decodeAs[GeodataOwnRequests](t, e.as(user, http.MethodGet, "/api/v1/geodata/requests", ""))
	e.expect(e.as(user, http.MethodDelete, "/api/v1/geodata/requests/"+list.Requests[0].ID, ""), http.StatusNoContent, "")
	rr := e.as(user, http.MethodPost, "/api/v1/geodata/requests", body(geodata.MaxAreaRequestsPerDay))
	e.expect(rr, http.StatusTooManyRequests, geodataErrRequestRate)
	var rate struct {
		Details struct {
			MaxPerDay  int `json:"max_per_day"`
			RetryAfter int `json:"retry_after"`
		} `json:"details"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &rate); err != nil {
		t.Fatal(err)
	}
	header, err := strconv.Atoi(rr.Header().Get("Retry-After"))
	if err != nil || header < 1 || header > int(geodata.AreaRequestWindow.Seconds()) {
		t.Fatalf("Retry-After = %q, want seconds within the window", rr.Header().Get("Retry-After"))
	}
	if rate.Details.MaxPerDay != geodata.MaxAreaRequestsPerDay || rate.Details.RetryAfter != header {
		t.Fatalf("details = %+v, want max_per_day %d and retry_after %d", rate.Details, geodata.MaxAreaRequestsPerDay, header)
	}
}

func TestGeodataRequestsAPI_AdminDecisions(t *testing.T) {
	e := newGeoRequestEnv(t)
	e.settings.values[settings.GeodataRequestsEnabledKey] = "true"
	alice := e.user(false)
	admin := e.user(true)
	newRequest := func(body string) GeodataOwnRequest {
		t.Helper()
		rr := e.as(alice, http.MethodPost, "/api/v1/geodata/requests", body)
		e.expect(rr, http.StatusCreated, "")
		return decodeAs[GeodataOwnRequest](t, rr)
	}
	rect := newRequest(requestRect)
	cat := newRequest(`{"kind":"catalog","region_id":"luxembourg","features":["osm_data"]}`)
	toDecline := newRequest(`{"kind":"catalog","region_id":"liechtenstein","features":["osm_data"]}`)
	toLink := newRequest(`{"kind":"catalog","region_id":"andorra","features":["osm_data"]}`)

	// The admin list shows the rectangle, the note and the requester.
	rr := e.as(admin, http.MethodGet, "/api/v1/admin/geodata/requests?status=pending", "")
	e.expect(rr, http.StatusOK, "")
	var found *GeodataAdminRequest
	for _, x := range decodeAs[GeodataAdminRequests](t, rr).Requests {
		if x.ID == rect.ID {
			found = &x
		}
	}
	if found == nil || found.Requester.ID != alice || found.Requester.Username == "" || found.BBox == nil ||
		found.Note != "Für Wanderungen" {
		t.Fatalf("admin view = %+v", found)
	}
	e.expect(e.as(admin, http.MethodGet, "/api/v1/admin/geodata/requests?status=withdrawn", ""),
		http.StatusBadRequest, geodataErrInvalidRequest)

	// Decline with a note; a second decision is refused.
	rr = e.as(admin, http.MethodPost, "/api/v1/admin/geodata/requests/"+toDecline.ID+"/decline", `{"note":"Zu groß"}`)
	e.expect(rr, http.StatusOK, "")
	declined := decodeAs[GeodataAdminRequest](t, rr)
	if declined.Status != geodata.RequestDeclined || declined.DecisionNote == nil || *declined.DecisionNote != "Zu groß" ||
		declined.DecidedBy == nil || *declined.DecidedBy != admin {
		t.Fatalf("declined = %+v", declined)
	}
	if n := e.notifications(alice, geodata.NotifyAreaRequestDeclined, toDecline.ID); n != 1 {
		t.Fatalf("decline notifications = %d", n)
	}
	e.expect(e.as(admin, http.MethodPost, "/api/v1/admin/geodata/requests/"+toDecline.ID+"/decline", ""),
		http.StatusConflict, geodataErrRequestNotPending)
	e.expect(e.as(admin, http.MethodPost, "/api/v1/admin/geodata/requests/"+uuid.NewString()+"/decline", ""),
		http.StatusNotFound, geodataErrRequestNotFound)

	// Approve by creating the area: rectangle and catalogue add carry
	// request_id; the request is approved in the same transaction.
	runs := e.runs
	rr = e.as(admin, http.MethodPost, "/api/v1/admin/geodata/areas",
		`{"kind":"bbox","label":"Tal","bbox":{"min_lon":6.0,"min_lat":49.6,"max_lon":6.2,"max_lat":49.8},`+
			`"features":["osm_data"],"request_id":"`+rect.ID+`"}`)
	e.expect(rr, http.StatusCreated, "")
	area := decodeAs[GeodataAreaView](t, rr)
	got, err := geodata.GetAdminAreaRequest(context.Background(), e.tx, rect.ID)
	if err != nil || got.Status != geodata.RequestApproved || got.AreaID == nil || *got.AreaID != area.ID ||
		got.DecidedBy == nil || *got.DecidedBy != admin {
		t.Fatalf("request after the add = %+v, %v", got, err)
	}
	if n := e.notifications(alice, geodata.NotifyAreaRequestApproved, rect.ID); n != 1 {
		t.Fatalf("approve notifications = %d", n)
	}
	if e.runs != runs+1 {
		t.Fatalf("runs requested = %d", e.runs-runs)
	}
	// The same request again: 409 and no further area.
	before := len(decodeAs[[]GeodataAreaView](t, e.do(http.MethodGet, "/api/v1/admin/geodata/areas", "")))
	e.expect(e.as(admin, http.MethodPost, "/api/v1/admin/geodata/areas",
		`{"kind":"bbox","label":"Tal 2","bbox":{"min_lon":6.0,"min_lat":49.6,"max_lon":6.2,"max_lat":49.8},`+
			`"features":["osm_data"],"request_id":"`+rect.ID+`"}`), http.StatusConflict, geodataErrRequestNotPending)
	e.expect(e.as(admin, http.MethodPost, "/api/v1/admin/geodata/areas",
		`{"kind":"catalog","region_id":"liechtenstein","features":["osm_data"],"request_id":"`+toDecline.ID+`"}`),
		http.StatusConflict, geodataErrRequestNotPending)
	if after := len(decodeAs[[]GeodataAreaView](t, e.do(http.MethodGet, "/api/v1/admin/geodata/areas", ""))); after != before {
		t.Fatalf("areas %d → %d after refused adds", before, after)
	}
	e.expect(e.as(admin, http.MethodPost, "/api/v1/admin/geodata/areas",
		`{"kind":"catalog","region_id":"luxembourg","features":["osm_data"],"request_id":"`+cat.ID+`"}`),
		http.StatusCreated, "")
	if got, _ := geodata.GetAdminAreaRequest(context.Background(), e.tx, cat.ID); got.AreaID == nil || *got.AreaID != "luxembourg" {
		t.Fatalf("catalogue request after the add = %+v", got)
	}

	// Approve by linking an existing area: idempotent; a missing area is
	// refused.
	e.expect(e.as(admin, http.MethodPost, "/api/v1/admin/geodata/requests/"+toLink.ID+"/approve", `{"area_id":"no-such-area"}`),
		http.StatusUnprocessableEntity, geodataErrAreaNotFound)
	e.expect(e.as(admin, http.MethodPost, "/api/v1/admin/geodata/requests/"+toLink.ID+"/approve", `{}`),
		http.StatusUnprocessableEntity, geodataErrAreaNotFound)
	runs = e.runs
	for range 2 {
		rr = e.as(admin, http.MethodPost, "/api/v1/admin/geodata/requests/"+toLink.ID+"/approve", `{"area_id":"luxembourg"}`)
		e.expect(rr, http.StatusOK, "")
		linked := decodeAs[GeodataAdminRequest](t, rr)
		if linked.Status != geodata.RequestApproved || linked.AreaID == nil || *linked.AreaID != "luxembourg" ||
			linked.AreaLabel == nil {
			t.Fatalf("linked = %+v", linked)
		}
	}
	if n := e.notifications(alice, geodata.NotifyAreaRequestApproved, toLink.ID); n != 1 {
		t.Fatalf("link notifications = %d", n)
	}
	if e.runs != runs+1 {
		t.Fatalf("runs requested by the link = %d", e.runs-runs)
	}
	e.expect(e.as(admin, http.MethodPost, "/api/v1/admin/geodata/requests/"+toLink.ID+"/approve", `{"area_id":"`+area.ID+`"}`),
		http.StatusConflict, geodataErrRequestNotPending)

	// The requester sees the area's label, not its id or the admin.
	list := decodeAs[GeodataOwnRequests](t, e.as(alice, http.MethodGet, "/api/v1/geodata/requests", ""))
	labels := 0
	for _, x := range list.Requests {
		if x.Status == geodata.RequestApproved && x.AreaLabel != nil {
			labels++
		}
	}
	if labels != 3 {
		t.Fatalf("approved requests with a label = %d: %+v", labels, list.Requests)
	}
}

func TestGeodataRequestsAPI_UserCatalogue(t *testing.T) {
	e := newGeoRequestEnv(t)
	alice := e.user(false)
	e.create("liechtenstein", "osm_data")

	// Any signed-in user reads it, without admin rights.
	rr := e.as(alice, http.MethodGet, "/api/v1/geodata/catalog", "")
	e.expect(rr, http.StatusOK, "")
	entries := decodeAs[[]GeodataUserCatalogEntry](t, rr)

	missing := map[string]bool{}
	want := 0
	for _, reg := range osm.Regions {
		if reg.SourceMissing {
			missing[reg.ID] = true
			continue
		}
		want++
	}
	if len(missing) == 0 {
		t.Fatal("the catalogue has no region without a source: the test cannot show they are left out")
	}
	if len(entries) != want {
		t.Fatalf("entries = %d, want %d requestable regions", len(entries), want)
	}
	for _, c := range entries {
		if missing[c.ID] {
			t.Errorf("region %q has no source upstream but is offered", c.ID)
		}
		switch c.ID {
		case "liechtenstein":
			if !c.Installed || c.Continent == "" || c.BBox.MaxLon <= c.BBox.MinLon || c.ISO == nil ||
				!slices.Equal(c.AreaFeatures, []string{"osm_data"}) {
				t.Errorf("liechtenstein = %+v", c)
			}
		case "austria":
			if c.Installed || c.AreaFeatures == nil || len(c.AreaFeatures) != 0 {
				t.Errorf("austria = %+v", c)
			}
		}
	}

	// Neither the download size nor the source state is part of the answer.
	var raw []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"size_mb", "source_missing"} {
		if _, ok := raw[0][k]; ok {
			t.Errorf("user catalogue shows %q", k)
		}
	}
}
