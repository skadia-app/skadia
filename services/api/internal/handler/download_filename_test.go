package handler

import (
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// downloadNameCases are user-chosen names with characters that a quoted
// Content-Disposition string cannot carry verbatim, and the file name base
// the download must arrive with.
var downloadNameCases = []struct {
	name     string
	stored   string
	wantBase string
}{
	{"quotes", `Tour "Nord"`, "Tour _Nord_"},
	{"crlf", "Tour\r\nSet-Cookie: x=1", "Tour__Set-Cookie: x=1"},
	{"umlauts", "Größe Übergang", "Größe Übergang"},
	{"slash", "Etappe 1/2", "Etappe 1_2"},
	{"backslash", `Etappe 1\2`, "Etappe 1_2"},
}

// assertAttachmentName checks that cd is an ASCII-only attachment header
// whose filename parses to want, using the RFC 5987 form for non-ASCII names.
func assertAttachmentName(t *testing.T, cd, want string) {
	t.Helper()
	for i := 0; i < len(cd); i++ {
		if cd[i] < 0x20 || cd[i] >= 0x7f {
			t.Fatalf("Content-Disposition %q contains byte %#x outside printable ASCII", cd, cd[i])
		}
	}
	disp, params, err := mime.ParseMediaType(cd)
	if err != nil {
		t.Fatalf("Content-Disposition %q does not parse: %v", cd, err)
	}
	if disp != "attachment" {
		t.Errorf("Content-Disposition type = %q, want attachment (header %q)", disp, cd)
	}
	if params["filename"] != want {
		t.Errorf("Content-Disposition filename = %q, want %q (header %q)", params["filename"], want, cd)
	}
}

func TestExportRouteGPXEncodesRouteName(t *testing.T) {
	pool := fusionTestPool(t)
	h := &Handler{DB: &database.DB{Pool: pool}}
	userID := insertTestUser(t, pool)
	routeID := insertTestRoute(t, h, userID)

	for _, tc := range downloadNameCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pool.Exec(context.Background(), `UPDATE planned_routes SET name = $1 WHERE id = $2`, tc.stored, routeID); err != nil {
				t.Fatalf("rename route: %v", err)
			}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/routes/"+routeID+"/export/gpx", nil)
			routeCtx := chi.NewRouteContext()
			routeCtx.URLParams.Add("id", routeID)
			req = req.WithContext(withUserAndAdmin(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx), userID, false))
			rr := httptest.NewRecorder()
			httpcache.DefaultNoStore(http.HandlerFunc(h.ExportRouteGPX)).ServeHTTP(rr, req)
			assertCachePolicy(t, rr.Header(), httpcache.NoStore)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d; body=%s", rr.Code, rr.Body.String())
			}
			assertAttachmentName(t, rr.Header().Get("Content-Disposition"), tc.wantBase+".gpx")
		})
	}
}

func TestExportSegmentEncodesSegmentName(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Use(httpcache.DefaultNoStore)
	r.Post("/api/v1/segments/export", h.ExportSegments)
	r.Post("/api/v1/segments", h.CreateSegment)
	r.Get("/api/v1/segments/{id}/export", h.ExportSegment)
	userID := insertTestUser(t, pool)

	body := `{
		"name":"synthetic-export-name",
		"sport_group":"bike",
		"course_kind":"checkpoint_sequence",
		"visibility":"private",
		"controls":[
			{"sequence_index":0,"role":"start","primitive":"point","geometry_shape":"point","label":"A","geometry":{"type":"Point","coordinates":[8,49]},"hit_radius_m":30,"required":true},
			{"sequence_index":1,"role":"finish","primitive":"area","geometry_shape":"circle","label":"B","geometry":{"type":"Point","coordinates":[8.02,49.02]},"area_radius_m":80,"required":true}
		]
	}`
	rec := performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments", body, userID)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d; body: %s", rec.Code, rec.Body.String())
	}
	var seg model.Segment
	if err := json.Unmarshal(rec.Body.Bytes(), &seg); err != nil {
		t.Fatalf("unmarshal create response: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, seg.ID)
	})

	zip := performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments/export", `{"ids":["`+seg.ID+`"],"format":"geojson"}`, userID)
	if zip.Code != http.StatusOK || zip.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("segment archive: %d %q", zip.Code, zip.Header().Get("Content-Type"))
	}
	assertCachePolicy(t, zip.Header(), httpcache.NoStore)

	for _, tc := range downloadNameCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pool.Exec(context.Background(), `UPDATE segments SET name = $1 WHERE id = $2`, tc.stored, seg.ID); err != nil {
				t.Fatalf("rename segment: %v", err)
			}
			rec := performSegmentRequest(t, r, http.MethodGet, "/api/v1/segments/"+seg.ID+"/export?format=geojson", "", userID)
			if rec.Code != http.StatusOK {
				t.Fatalf("export status = %d; body: %s", rec.Code, rec.Body.String())
			}
			assertCachePolicy(t, rec.Header(), httpcache.NoStore)
			assertAttachmentName(t, rec.Header().Get("Content-Disposition"), tc.wantBase+".geojson")
		})
	}
}

func TestHandleExportProfileEncodesProfileName(t *testing.T) {
	setup := newTestRoutingHandler(t)
	h := setup.Handler
	pool := fusionTestPool(t)
	h.DB = &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	var profileID string
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO routing_profiles (user_id, name, base_profile, predicates, config)
		VALUES ($1, 'synthetic-profile', 'trekking', '[{"sport":"cycling","sub_type":"mountain"}]'::jsonb, '{}'::jsonb)
		RETURNING id::text`, userID,
	).Scan(&profileID); err != nil {
		t.Fatalf("insert routing profile: %v", err)
	}

	for _, tc := range downloadNameCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pool.Exec(context.Background(), `UPDATE routing_profiles SET name = $1 WHERE id = $2`, tc.stored, profileID); err != nil {
				t.Fatalf("rename profile: %v", err)
			}
			req := httptest.NewRequest(http.MethodGet, "/api/v1/routing/profiles/"+profileID+"/export", nil)
			routeCtx := chi.NewRouteContext()
			routeCtx.URLParams.Add("id", profileID)
			req = req.WithContext(withUserAndAdmin(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx), userID, false))
			rr := httptest.NewRecorder()
			httpcache.DefaultNoStore(http.HandlerFunc(h.HandleExportProfile)).ServeHTTP(rr, req)
			assertCachePolicy(t, rr.Header(), httpcache.NoStore)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d; body=%s", rr.Code, rr.Body.String())
			}
			cd := rr.Header().Get("Content-Disposition")
			if strings.TrimSpace(cd) == "" {
				t.Fatal("missing Content-Disposition")
			}
			assertAttachmentName(t, cd, tc.wantBase+".json")
		})
	}
}
