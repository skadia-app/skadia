package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// TestSuggestionViews_JSONShape is the golden of the response: catalogue
// label and ISO codes added, nulls for a missing box and area, the id as
// label for a region the catalogue does not know.
func TestSuggestionViews_JSONShape(t *testing.T) {
	area := "australia"
	got, err := json.Marshal(suggestionViews([]geodata.Suggestion{
		{RegionID: "australia", OwnActivities: 2, OtherUsers: 0,
			OwnBBox: &geodata.BBox{MinLon: 133.5, MinLat: -25.5, MaxLon: 134.5, MaxLat: -24.5}, AreaID: &area},
		{RegionID: "gone-region", OwnActivities: 0, OtherUsers: 4},
	}))
	if err != nil {
		t.Fatal(err)
	}
	const want = `[` +
		`{"region_id":"australia","label":"Australien","iso":["AU"],"own_activities":2,"other_users":0,` +
		`"own_bbox":{"min_lon":133.5,"min_lat":-25.5,"max_lon":134.5,"max_lat":-24.5},"area_id":"australia"},` +
		`{"region_id":"gone-region","label":"gone-region","iso":[],"own_activities":0,"other_users":4,` +
		`"own_bbox":null,"area_id":null}]`
	if string(got) != want {
		t.Fatalf("JSON\n got %s\nwant %s", got, want)
	}
	if got, _ := json.Marshal(suggestionViews(nil)); string(got) != `[]` {
		t.Fatalf("empty: %s", got)
	}
}

// suggestionsRequest calls the handler through a router as user (admin or
// not).
func suggestionsRequest(h *GeodataHandler, user string, admin bool) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	r.Get("/api/v1/admin/geodata/suggestions", h.Suggestions)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/geodata/suggestions", nil)
	ctx := context.WithValue(req.Context(), middleware.UserIDKey, user)
	ctx = context.WithValue(ctx, middleware.IsAdminKey, admin)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

func TestGeodataSuggestions_Access(t *testing.T) {
	if rec := suggestionsRequest(&GeodataHandler{}, uuid.NewString(), true); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("without DB: %d", rec.Code)
	}
	// The admin check comes before any database access.
	h := &GeodataHandler{DB: failingGeodataDB{}}
	if rec := suggestionsRequest(h, uuid.NewString(), false); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin: %d %s", rec.Code, rec.Body)
	}
	if rec := suggestionsRequest(h, "", true); rec.Code != http.StatusForbidden {
		t.Fatalf("no user: %d %s", rec.Code, rec.Body)
	}
}

// failingGeodataDB is a geodata.DB every call of which panics: the test
// fails if the handler reaches the database.
type failingGeodataDB struct{ geodata.DB }

func TestGeodataSuggestions_DB(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `DELETE FROM geo_areas`); err != nil {
		t.Fatal(err)
	}
	user := func() string {
		id := uuid.NewString()
		if _, err := tx.Exec(ctx, `
			INSERT INTO users (id, username, email, email_verified, registration_source, is_admin, is_active)
			VALUES ($1, $2, $3, true, 'test', false, true)`, id, "sugg-"+id, "sugg-"+id+"@example.test"); err != nil {
			t.Fatal(err)
		}
		return id
	}
	start := func(user string, lon, lat float64) {
		if _, err := tx.Exec(ctx, `
			INSERT INTO activities (user_id, sport_type, started_at, start_location)
			VALUES ($1, 'cycling', now(), ST_SetSRID(ST_MakePoint($2, $3), 4326))`, user, lon, lat); err != nil {
			t.Fatal(err)
		}
	}
	// Synthetic start points in the Australian interior.
	admin, b, c, d := user(), user(), user(), user()
	start(admin, 133.5, -25.5)
	start(admin, 134.5, -24.5)
	start(b, 133.1, -26.1)
	start(c, 135.2, -23.8)
	start(d, 136.0, -27.0)
	// The region is an area without OSM data: it is named for a change.
	if err := geodata.InsertAreaRow(ctx, tx, geodata.Area{
		ID: "australia", Kind: geodata.AreaKindCatalog, Label: "Testland",
		BBox:     geodata.BBox{MinLon: 112, MinLat: -44, MaxLon: 154, MaxLat: -10},
		Features: []geodata.Feature{geodata.FeatureElevation},
	}); err != nil {
		t.Fatal(err)
	}

	rec := suggestionsRequest(&GeodataHandler{DB: tx}, admin, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	var got []GeodataSuggestion
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	var au *GeodataSuggestion
	for i := range got {
		if got[i].RegionID == "australia" {
			au = &got[i]
		}
	}
	if au == nil {
		t.Fatalf("australia missing: %s", rec.Body)
	}
	if au.OwnActivities != 2 || au.OtherUsers != 3 || au.AreaID == nil || *au.AreaID != "australia" ||
		au.OwnBBox == nil || *au.OwnBBox != (geodata.BBox{MinLon: 133.5, MinLat: -25.5, MaxLon: 134.5, MaxLat: -24.5}) ||
		au.Label != "Australien" || len(au.ISO) != 1 || au.ISO[0] != "AU" {
		t.Fatalf("australia: %+v", *au)
	}
}
