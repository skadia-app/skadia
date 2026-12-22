package handler

// Integration tests: a PATCH is checked on the whole layer as it is stored.
//
// Requires TEST_DATABASE_URL; skipped when unset.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

type mapLayerPatchTarget struct {
	name  string
	table string
	id    int64
	patch func(body string) *httptest.ResponseRecorder
}

// mapLayerPatchTargets returns one layer of the instance and one of a user,
// both with zoom 4 to 12.
func mapLayerPatchTargets(t *testing.T) (*Handler, []mapLayerPatchTarget) {
	t.Helper()
	h := newUserMapLayerHandler(t)
	uid := insertTestUser(t, h.DB.Pool)
	suffix := fmt.Sprint(time.Now().UnixNano())
	admin := insertTestMapLayer(t, h, "patch-"+suffix, "Patched")
	user := insertTestUserMapLayer(t, h, uid, "Patched "+suffix)
	targets := []mapLayerPatchTarget{
		{"instance", "map_layers", admin, func(body string) *httptest.ResponseRecorder { return patchMapLayerRaw(t, h, admin, body) }},
		{"user", "user_map_layers", user, func(body string) *httptest.ResponseRecorder { return patchUserMapLayerRaw(t, h, uid, user, body) }},
	}
	for _, target := range targets {
		execMapLayer(t, h, target, `UPDATE %s SET min_zoom = 4, max_zoom = 12, attribution = 'Example' WHERE id = $1`)
	}
	return h, targets
}

func execMapLayer(t *testing.T, h *Handler, target mapLayerPatchTarget, sql string) {
	t.Helper()
	if _, err := h.DB.Pool.Exec(context.Background(), fmt.Sprintf(sql, target.table), target.id); err != nil {
		t.Fatal(err)
	}
}

func TestPatchMapLayers_NullClearsAField(t *testing.T) {
	h, targets := mapLayerPatchTargets(t)
	for _, target := range targets {
		if rr := target.patch(`{"attribution": null, "min_zoom": null, "max_zoom": null}`); rr.Code != http.StatusNoContent {
			t.Fatalf("%s: got %d: %s", target.name, rr.Code, rr.Body.String())
		}
		var cleared bool
		if err := h.DB.Pool.QueryRow(context.Background(), fmt.Sprintf(
			`SELECT attribution IS NULL AND min_zoom IS NULL AND max_zoom IS NULL FROM %s WHERE id = $1`, target.table), target.id).Scan(&cleared); err != nil {
			t.Fatal(err)
		}
		if !cleared {
			t.Errorf("%s: the fields kept their values", target.name)
		}
	}
}

// TestPatchMapLayers_TileSizeAndArea also reads the values back as the API
// lists them.
func TestPatchMapLayers_TileSizeAndArea(t *testing.T) {
	h, targets := mapLayerPatchTargets(t)
	stored := func(target mapLayerPatchTarget) string {
		t.Helper()
		var text string
		if err := h.DB.Pool.QueryRow(context.Background(), fmt.Sprintf(
			`SELECT concat_ws(' ', tile_size, bounds_west, bounds_south, bounds_east, bounds_north) FROM %s WHERE id = $1`,
			target.table), target.id).Scan(&text); err != nil {
			t.Fatal(err)
		}
		return text
	}
	for _, target := range targets {
		if got := stored(target); got != "256" {
			t.Errorf("%s: a new layer has %q", target.name, got)
		}
		for _, step := range []struct{ body, code, want string }{
			{`{"tile_size": 512, "bounds_west": 10.5, "bounds_south": 47, "bounds_east": 12, "bounds_north": 48.25}`, "", "512 10.5 47 12 48.25"},
			{`{"tile_size": null}`, "invalid_tile_size", "512 10.5 47 12 48.25"},
			{`{"tile_size": 300}`, "invalid_tile_size", "512 10.5 47 12 48.25"},
			{`{"bounds_west": 11}`, "invalid_bounds", "512 10.5 47 12 48.25"},
			{`{"bounds_west": 13, "bounds_south": 47, "bounds_east": 12, "bounds_north": 48}`, "invalid_bounds", "512 10.5 47 12 48.25"},
			{`{"max_zoom": 11}`, "", "512 10.5 47 12 48.25"},
			{`{"bounds_west": null, "bounds_south": null, "bounds_east": null, "bounds_north": null}`, "", "512"},
		} {
			rr := target.patch(step.body)
			if step.code == "" && rr.Code != http.StatusNoContent {
				t.Errorf("%s %s: got %d %s", target.name, step.body, rr.Code, rr.Body.String())
			}
			if step.code != "" && (rr.Code != http.StatusUnprocessableEntity || errorCode(t, rr) != step.code) {
				t.Errorf("%s %s: got %d %s, want 422 %s", target.name, step.body, rr.Code, rr.Body.String(), step.code)
			}
			if got := stored(target); got != step.want {
				t.Errorf("%s %s: stored %q, want %q", target.name, step.body, got, step.want)
			}
		}
	}
	execMapLayer(t, h, targets[0], `UPDATE %s SET is_system = true WHERE id = $1`)
	if rr := targets[0].patch(`{"tile_size": 256}`); errorCode(t, rr) != "system_layer_field_immutable" {
		t.Errorf("built-in layer: got %d %s", rr.Code, rr.Body.String())
	}
}

func TestPatchMapLayers_ChecksTheMergedLayer(t *testing.T) {
	h, targets := mapLayerPatchTargets(t)
	for _, target := range targets {
		for body, code := range map[string]string{
			`{"min_zoom": 13}`:           "invalid_zoom_range",
			`{"max_zoom": 3}`:            "invalid_zoom_range",
			`{"url_template": null}`:     "url_source_kind_mismatch",
			`{"name": null}`:             "invalid_name",
			`{"enabled": "yes"}`:         "invalid_enabled",
			`{"sort_order": 4000000000}`: "invalid_sort_order",
			`{"attribution": "` + strings.Repeat("a", 501) + `"}`: "attribution_too_long",
		} {
			rr := target.patch(body)
			if rr.Code != http.StatusUnprocessableEntity || errorCode(t, rr) != code {
				t.Errorf("%s %.40s: got %d %s, want 422 %s", target.name, body, rr.Code, rr.Body.String(), code)
			}
		}
		// Both limits together may move past the stored ones.
		if rr := target.patch(`{"min_zoom": 14, "max_zoom": 18}`); rr.Code != http.StatusNoContent {
			t.Errorf("%s: both limits: got %d: %s", target.name, rr.Code, rr.Body.String())
		}
		// A layer that already breaks a rule keeps its other fields editable.
		execMapLayer(t, h, target, `UPDATE %s SET min_zoom = 15, max_zoom = 5 WHERE id = $1`)
		if rr := target.patch(`{"default_opacity": 40, "min_zoom": 15}`); rr.Code != http.StatusNoContent {
			t.Errorf("%s: other field: got %d: %s", target.name, rr.Code, rr.Body.String())
		}
		if rr := target.patch(`{"min_zoom": 14}`); errorCode(t, rr) != "invalid_zoom_range" {
			t.Errorf("%s: still swapped: got %d: %s", target.name, rr.Code, rr.Body.String())
		}
	}
}

// Values that break a rule only because somebody else changed the layer are
// answered as outdated.
func TestPatchMapLayer_StaleBeforeRules(t *testing.T) {
	h, targets := mapLayerPatchTargets(t)
	id := targets[0].id
	for _, body := range []string{
		`{"min_zoom": 13}`,
		`{"min_zoom": 13, "url_template": "` + handlerTestRasterURLTemplate + `"}`,
		`{"min_zoom": 13, "url_template": "https://203.0.113.21/{z}/{x}/{y}.png"}`,
	} {
		req := httptest.NewRequest(http.MethodPatch, "/admin/map-layers/"+fmt.Sprint(id), strings.NewReader(body))
		req.Header.Set("X-If-Match-Updated-At", time.Now().Add(-time.Hour).Format(time.RFC3339Nano))
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", fmt.Sprint(id))
		rr := httptest.NewRecorder()
		h.PatchMapLayer(rr, req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx)))
		if rr.Code != http.StatusPreconditionFailed || errorCode(t, rr) != "stale" {
			t.Errorf("%s: got %d: %s", body, rr.Code, rr.Body.String())
		}
	}
}

func TestPatchUserMapLayer_OfAnotherUser(t *testing.T) {
	h, targets := mapLayerPatchTargets(t)
	other := insertTestUser(t, h.DB.Pool)
	for _, body := range []string{`{"name": "Taken over"}`, `{"url_template": "https://203.0.113.21/{z}/{x}/{y}.png"}`, `{"url_template": null}`} {
		if rr := patchUserMapLayerRaw(t, h, other, targets[1].id, body); rr.Code != http.StatusNotFound {
			t.Errorf("%s: got %d: %s", body, rr.Code, rr.Body.String())
		}
	}
}

// Each of two updates is fine on its own, but together they would swap the
// zoom limits: only one may succeed.
func TestPatchMapLayers_ConcurrentUpdatesCannotSwapZoomLimits(t *testing.T) {
	h, targets := mapLayerPatchTargets(t)
	for _, target := range targets {
		for range 15 {
			execMapLayer(t, h, target, `UPDATE %s SET min_zoom = 4, max_zoom = 12 WHERE id = $1`)
			bodies := []string{`{"min_zoom": 10}`, `{"max_zoom": 6}`}
			codes := make([]int, len(bodies))
			var wg sync.WaitGroup
			for i, body := range bodies {
				wg.Go(func() { codes[i] = target.patch(body).Code })
			}
			wg.Wait()
			slices.Sort(codes)
			if !slices.Equal(codes, []int{http.StatusNoContent, http.StatusUnprocessableEntity}) {
				t.Fatalf("%s: got %v", target.name, codes)
			}
		}
	}
}

// The server of a new address is looked up before the row is locked. When
// another request changes the address in between, the update is refused.
func TestPatchUserMapLayer_AddressChangedMeanwhile(t *testing.T) {
	ctx := context.Background()
	h, targets := mapLayerPatchTargets(t)
	target := targets[1]
	const theirs = "https://203.0.113.20/{z}/{x}/{y}.png"

	tx, err := h.DB.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `UPDATE user_map_layers SET url_template = $1 WHERE id = $2`, theirs, target.id); err != nil {
		t.Fatal(err)
	}
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- target.patch(`{"url_template": "https://203.0.113.21/{z}/{x}/{y}.png"}`) }()

	var waiting bool
	for deadline := time.Now().Add(10 * time.Second); !waiting && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if err := h.DB.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%user_map_layers%')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if !waiting {
		t.Fatal("the update did not wait for the row")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if rr := <-answer; rr.Code != http.StatusPreconditionFailed || errorCode(t, rr) != "stale" {
		t.Errorf("got %d: %s", rr.Code, rr.Body.String())
	}
	var stored string
	if err := h.DB.Pool.QueryRow(ctx, `SELECT url_template FROM user_map_layers WHERE id = $1`, target.id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != theirs {
		t.Errorf("stored %s", stored)
	}
}
