package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// A value that is not a color but would add declarations when placed in a
// style string.
const injectedColor = "red;background-image:url(https://example.invalid/x)"

func storedColorsEnv(t *testing.T) (*Handler, *pgxpool.Pool, string) {
	t.Helper()
	pool := fusionTestPool(t)
	userID := uuid.NewString()
	suffix := userID[:8]
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`,
		userID, "colors-"+suffix, "colors-"+suffix+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM tags WHERE user_id = $1`, userID)
		_, _ = pool.Exec(bg, `DELETE FROM user_privacy_zones WHERE user_id = $1`, userID)
		_, _ = pool.Exec(bg, `DELETE FROM custom_maps WHERE user_id = $1`, userID)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = $1`, userID)
	})
	return &Handler{DB: &database.DB{Pool: pool}}, pool, userID
}

func callColorHandler(t *testing.T, fn http.HandlerFunc, userID string, params map[string]string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/test", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	ctx := withUserAndAdmin(req.Context(), userID, false)
	rctx := chi.NewRouteContext()
	for k, v := range params {
		rctx.URLParams.Add(k, v)
	}
	req = req.WithContext(context.WithValue(ctx, chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	fn(w, req)
	return w
}

func expectStatus(t *testing.T, w *httptest.ResponseRecorder, want int, what string) {
	t.Helper()
	if w.Code != want {
		t.Fatalf("%s: status = %d, want %d; body=%s", what, w.Code, want, w.Body.String())
	}
}

func expectBadColor(t *testing.T, w *httptest.ResponseRecorder, field, what string) {
	t.Helper()
	expectStatus(t, w, http.StatusBadRequest, what)
	if !strings.Contains(w.Body.String(), field+" must be a hex color") {
		t.Fatalf("%s: body = %s, want a %s color message", what, w.Body.String(), field)
	}
}

func queryString(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) string {
	t.Helper()
	var v *string
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&v); err != nil {
		t.Fatalf("query %q: %v", sql, err)
	}
	if v == nil {
		return "<null>"
	}
	return *v
}

func countRows(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("query %q: %v", sql, err)
	}
	return n
}

func TestTagColorsAreHexColors(t *testing.T) {
	h, pool, userID := storedColorsEnv(t)
	tagColors := func(name string) string {
		return queryString(t, pool, `SELECT color || ' ' || text_color FROM tags WHERE user_id = $1 AND name = $2`, userID, name)
	}

	w := callColorHandler(t, h.CreateTag, userID, nil, map[string]any{"name": "Synthetic Short", "color": "#a1c", "text_color": "#123456"})
	expectStatus(t, w, http.StatusCreated, "create with short color")
	if got := tagColors("Synthetic Short"); got != "#aa11cc #123456" {
		t.Errorf("short color stored as %q, want #aa11cc #123456", got)
	}

	w = callColorHandler(t, h.CreateTag, userID, nil, map[string]any{"name": "Synthetic Default"})
	expectStatus(t, w, http.StatusCreated, "create without colors")
	if got := tagColors("Synthetic Default"); got != "#6366F1 #FFFFFF" {
		t.Errorf("default colors = %q, want #6366F1 #FFFFFF", got)
	}
	w = callColorHandler(t, h.CreateTag, userID, nil, map[string]any{"name": "Synthetic Blank", "color": "  ", "text_color": " "})
	expectStatus(t, w, http.StatusCreated, "create with blank colors")
	if got := tagColors("Synthetic Blank"); got != "#6366F1 #FFFFFF" {
		t.Errorf("blank colors stored as %q, want the defaults #6366F1 #FFFFFF", got)
	}

	for field, body := range map[string]map[string]any{
		"color":      {"name": "Synthetic Bad", "color": injectedColor},
		"text_color": {"name": "Synthetic Bad", "text_color": "white"},
	} {
		w = callColorHandler(t, h.CreateTag, userID, nil, body)
		expectBadColor(t, w, field, "create with invalid "+field)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM tags WHERE user_id = $1 AND name = 'Synthetic Bad'`, userID); n != 0 {
		t.Fatalf("invalid colors stored %d tag(s)", n)
	}

	tagID := queryString(t, pool, `SELECT id::text FROM tags WHERE user_id = $1 AND name = 'Synthetic Default'`, userID)
	params := map[string]string{"id": tagID}
	w = callColorHandler(t, h.UpdateTag, userID, params, map[string]any{"color": "#0F0", "text_color": "#000000"})
	expectStatus(t, w, http.StatusOK, "update with valid colors")
	if got := tagColors("Synthetic Default"); got != "#00FF00 #000000" {
		t.Errorf("updated colors = %q, want #00FF00 #000000", got)
	}
	w = callColorHandler(t, h.UpdateTag, userID, params, map[string]any{"name": "Synthetic Renamed", "color": " ", "text_color": "  "})
	expectStatus(t, w, http.StatusOK, "update with blank colors")
	if got := tagColors("Synthetic Renamed"); got != "#00FF00 #000000" {
		t.Errorf("colors after rename = %q, want them unchanged", got)
	}
	w = callColorHandler(t, h.UpdateTag, userID, params, map[string]any{"color": injectedColor})
	expectBadColor(t, w, "color", "update with invalid color")
	w = callColorHandler(t, h.UpdateTag, userID, params, map[string]any{"name": "Synthetic Other", "text_color": "#12345"})
	expectBadColor(t, w, "text_color", "update with invalid text_color")
	if got := tagColors("Synthetic Renamed"); got != "#00FF00 #000000" {
		t.Errorf("colors after rejected updates = %q, want them unchanged", got)
	}
}

func TestPrivacyZoneColorsAreHexColors(t *testing.T) {
	h, pool, userID := storedColorsEnv(t)
	zoneColor := func(name string) string {
		return queryString(t, pool, `SELECT color FROM user_privacy_zones WHERE user_id = $1 AND name = $2`, userID, name)
	}
	zone := func(name string, color any) map[string]any {
		body := map[string]any{"name": name, "lat": 46.5, "lng": 9.5, "radius_m": 150}
		if color != nil {
			body["color"] = color
		}
		return body
	}

	w := callColorHandler(t, h.CreatePrivacyZone, userID, nil, zone("Synthetic Zone", "#abc"))
	expectStatus(t, w, http.StatusCreated, "create with short color")
	if got := zoneColor("Synthetic Zone"); got != "#aabbcc" {
		t.Errorf("short color stored as %q, want #aabbcc", got)
	}
	w = callColorHandler(t, h.CreatePrivacyZone, userID, nil, zone("Synthetic Default Zone", nil))
	expectStatus(t, w, http.StatusCreated, "create without color")
	if got := zoneColor("Synthetic Default Zone"); got != "#F97316" {
		t.Errorf("default color = %q, want #F97316", got)
	}
	w = callColorHandler(t, h.CreatePrivacyZone, userID, nil, zone("Synthetic Blank Zone", " "))
	expectStatus(t, w, http.StatusCreated, "create with blank color")
	if got := zoneColor("Synthetic Blank Zone"); got != "#F97316" {
		t.Errorf("blank color stored as %q, want the default #F97316", got)
	}
	w = callColorHandler(t, h.CreatePrivacyZone, userID, nil, zone("Synthetic Bad Zone", injectedColor))
	expectBadColor(t, w, "color", "create with invalid color")
	if n := countRows(t, pool, `SELECT count(*) FROM user_privacy_zones WHERE user_id = $1 AND name = 'Synthetic Bad Zone'`, userID); n != 0 {
		t.Fatalf("invalid color stored %d zone(s)", n)
	}

	zoneID := queryString(t, pool, `SELECT id::text FROM user_privacy_zones WHERE user_id = $1 AND name = 'Synthetic Zone'`, userID)
	params := map[string]string{"id": zoneID}
	w = callColorHandler(t, h.UpdatePrivacyZone, userID, params, map[string]any{"color": "#224466"})
	expectStatus(t, w, http.StatusOK, "update with valid color")
	w = callColorHandler(t, h.UpdatePrivacyZone, userID, params, map[string]any{"color": ""})
	expectStatus(t, w, http.StatusOK, "update with empty color")
	w = callColorHandler(t, h.UpdatePrivacyZone, userID, params, map[string]any{"color": "   "})
	expectStatus(t, w, http.StatusOK, "update with blank color")
	w = callColorHandler(t, h.UpdatePrivacyZone, userID, params, map[string]any{"name": "Synthetic Moved", "color": injectedColor})
	expectBadColor(t, w, "color", "update with invalid color")
	if got := zoneColor("Synthetic Zone"); got != "#224466" {
		t.Errorf("color after updates = %q, want #224466", got)
	}
}

func TestCustomMapColorsAreHexColors(t *testing.T) {
	h, pool, userID := storedColorsEnv(t)
	mapColor := func(name string) string {
		return queryString(t, pool, `SELECT color FROM custom_maps WHERE user_id = $1 AND name = $2`, userID, name)
	}

	w := callColorHandler(t, h.CreateCustomMap, userID, nil, map[string]any{"name": "Synthetic Map", "color": "#123"})
	expectStatus(t, w, http.StatusCreated, "create map with short color")
	if got := mapColor("Synthetic Map"); got != "#112233" {
		t.Errorf("short color stored as %q, want #112233", got)
	}
	w = callColorHandler(t, h.CreateCustomMap, userID, nil, map[string]any{"name": "Synthetic Default Map", "color": " "})
	expectStatus(t, w, http.StatusCreated, "create map without color")
	if got := mapColor("Synthetic Default Map"); got != "#F97316" {
		t.Errorf("default color = %q, want #F97316", got)
	}
	w = callColorHandler(t, h.CreateCustomMap, userID, nil, map[string]any{"name": "Synthetic Bad Map", "color": injectedColor})
	expectBadColor(t, w, "color", "create map with invalid color")
	if n := countRows(t, pool, `SELECT count(*) FROM custom_maps WHERE user_id = $1 AND name = 'Synthetic Bad Map'`, userID); n != 0 {
		t.Fatalf("invalid color stored %d map(s)", n)
	}

	mapID := queryString(t, pool, `SELECT id::text FROM custom_maps WHERE user_id = $1 AND name = 'Synthetic Map'`, userID)
	mapParams := map[string]string{"mapID": mapID}
	w = callColorHandler(t, h.UpdateCustomMap, userID, mapParams, map[string]any{"color": "#ABCDEF"})
	expectStatus(t, w, http.StatusOK, "update map with valid color")
	w = callColorHandler(t, h.UpdateCustomMap, userID, mapParams, map[string]any{"color": ""})
	expectStatus(t, w, http.StatusOK, "update map with empty color")
	w = callColorHandler(t, h.UpdateCustomMap, userID, mapParams, map[string]any{"color": "  "})
	expectStatus(t, w, http.StatusOK, "update map with blank color")
	w = callColorHandler(t, h.UpdateCustomMap, userID, mapParams, map[string]any{"color": injectedColor})
	expectBadColor(t, w, "color", "update map with invalid color")
	if got := mapColor("Synthetic Map"); got != "#ABCDEF" {
		t.Errorf("map color after updates = %q, want #ABCDEF", got)
	}

	markerColor := func(name string) string {
		return queryString(t, pool, `SELECT color FROM custom_map_markers WHERE user_id = $1 AND name = $2`, userID, name)
	}
	marker := func(name string, color any) map[string]any {
		body := map[string]any{"name": name, "lat": 46.5, "lng": 9.5}
		if color != nil {
			body["color"] = color
		}
		return body
	}
	w = callColorHandler(t, h.CreateCustomMapMarker, userID, mapParams, marker("Synthetic Marker", "#f00"))
	expectStatus(t, w, http.StatusCreated, "create marker with short color")
	if got := markerColor("Synthetic Marker"); got != "#ff0000" {
		t.Errorf("marker color stored as %q, want #ff0000", got)
	}
	// A marker without a color shows the color of its map.
	w = callColorHandler(t, h.CreateCustomMapMarker, userID, mapParams, marker("Synthetic Plain Marker", nil))
	expectStatus(t, w, http.StatusCreated, "create marker without color")
	w = callColorHandler(t, h.CreateCustomMapMarker, userID, mapParams, marker("Synthetic Empty Marker", ""))
	expectStatus(t, w, http.StatusCreated, "create marker with empty color")
	w = callColorHandler(t, h.CreateCustomMapMarker, userID, mapParams, marker("Synthetic Blank Marker", "  "))
	expectStatus(t, w, http.StatusCreated, "create marker with blank color")
	for _, name := range []string{"Synthetic Plain Marker", "Synthetic Empty Marker", "Synthetic Blank Marker"} {
		if got := markerColor(name); got != "<null>" {
			t.Errorf("%s color = %q, want NULL", name, got)
		}
	}
	w = callColorHandler(t, h.CreateCustomMapMarker, userID, mapParams, marker("Synthetic Bad Marker", injectedColor))
	expectBadColor(t, w, "color", "create marker with invalid color")
	if n := countRows(t, pool, `SELECT count(*) FROM custom_map_markers WHERE user_id = $1 AND name = 'Synthetic Bad Marker'`, userID); n != 0 {
		t.Fatalf("invalid color stored %d marker(s)", n)
	}

	markerID := queryString(t, pool, `SELECT id::text FROM custom_map_markers WHERE user_id = $1 AND name = 'Synthetic Marker'`, userID)
	markerParams := map[string]string{"mapID": mapID, "markerID": markerID}
	w = callColorHandler(t, h.UpdateCustomMapMarker, userID, markerParams, map[string]any{"color": "#00aa00"})
	expectStatus(t, w, http.StatusOK, "update marker with valid color")
	w = callColorHandler(t, h.UpdateCustomMapMarker, userID, markerParams, map[string]any{"color": " "})
	expectStatus(t, w, http.StatusOK, "update marker with blank color")
	w = callColorHandler(t, h.UpdateCustomMapMarker, userID, markerParams, map[string]any{"color": injectedColor})
	expectBadColor(t, w, "color", "update marker with invalid color")
	if got := markerColor("Synthetic Marker"); got != "#00aa00" {
		t.Errorf("marker color after updates = %q, want #00aa00", got)
	}
}

func TestCustomMapMarkerColorCanBeCleared(t *testing.T) {
	h, pool, userID := storedColorsEnv(t)

	w := callColorHandler(t, h.CreateCustomMap, userID, nil, map[string]any{"name": "Synthetic Map", "color": "#123456"})
	expectStatus(t, w, http.StatusCreated, "create map")
	mapID := queryString(t, pool, `SELECT id::text FROM custom_maps WHERE user_id = $1`, userID)
	w = callColorHandler(t, h.CreateCustomMapMarker, userID, map[string]string{"mapID": mapID},
		map[string]any{"name": "Synthetic Marker", "lat": 46.5, "lng": 9.5})
	expectStatus(t, w, http.StatusCreated, "create marker without color")
	markerID := queryString(t, pool, `SELECT id::text FROM custom_map_markers WHERE user_id = $1`, userID)
	params := map[string]string{"mapID": mapID, "markerID": markerID}

	// Every step runs on the state the previous one left behind.
	for _, step := range []struct {
		what string
		body map[string]any
		want string
	}{
		{"rename a marker without color", map[string]any{"name": "Renamed"}, "<null>"},
		{"set a color", map[string]any{"color": "#0a0"}, "#00aa00"},
		{"move without a color field", map[string]any{"lat": 46.6, "lng": 9.6}, "#00aa00"},
		{"empty color", map[string]any{"color": ""}, "#00aa00"},
		{"blank color", map[string]any{"color": "  "}, "#00aa00"},
		{"null color", map[string]any{"color": nil}, "<null>"},
		{"null color again", map[string]any{"color": nil}, "<null>"},
		{"set a color again", map[string]any{"color": "#ABCDEF"}, "#ABCDEF"},
		{"null color with another field", map[string]any{"name": "Cleared", "color": nil}, "<null>"},
	} {
		w = callColorHandler(t, h.UpdateCustomMapMarker, userID, params, step.body)
		expectStatus(t, w, http.StatusOK, step.what)
		if got := queryString(t, pool, `SELECT color FROM custom_map_markers WHERE id = $1`, markerID); got != step.want {
			t.Errorf("%s: color = %q, want %q", step.what, got, step.want)
		}
	}
	if got := queryString(t, pool, `SELECT name FROM custom_map_markers WHERE id = $1`, markerID); got != "Cleared" {
		t.Errorf("name = %q, want Cleared", got)
	}
	w = callColorHandler(t, h.UpdateCustomMapMarker, userID, params, map[string]any{"color": 7})
	expectStatus(t, w, http.StatusBadRequest, "number as color")
}
