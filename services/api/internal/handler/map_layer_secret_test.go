package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
	"github.com/skadia-app/skadia/services/api/internal/secretstore/secretstoretest"
)

var testSecrets = secretstoretest.Ring(1)

// secretCheck collects everything that leaves the API and fails if the key is
// part of it.
type secretCheck struct {
	t      *testing.T
	secret string
}

func (c secretCheck) absent(where, text string) {
	c.t.Helper()
	for _, form := range []string{c.secret, url.PathEscape(c.secret), url.QueryEscape(c.secret), strings.ReplaceAll(url.QueryEscape(c.secret), "+", "%20")} {
		if strings.Contains(text, form) {
			c.t.Errorf("%s contains the key: %s", where, text)
		}
	}
}

func serveUserMapLayer(t *testing.T, serve http.HandlerFunc, userID, method string, id int64, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	content, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	route := chi.NewRouteContext()
	route.URLParams.Add("id", strconv.FormatInt(id, 10))
	ctx := context.WithValue(withUserAndAdmin(context.Background(), userID, false), chi.RouteCtxKey, route)
	rr := httptest.NewRecorder()
	serve(rr, httptest.NewRequest(method, "/", bytes.NewReader(content)).WithContext(ctx))
	return rr
}

func TestUserMapLayerSecret(t *testing.T) {
	const secret = "Unique key/7"
	h := newUserMapLayerHandler(t)
	owner := insertTestUser(t, h.DB.Pool)
	var tile bytes.Buffer
	if err := png.Encode(&tile, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	var asked []*http.Request
	h.MapProxy = newTestMapProxy(t, func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r)
		if r.URL.Query().Get("key") != secret && r.Header.Get("X-Api-Key") != secret {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write(tile.Bytes())
	})
	logs := captureLogs(t)
	check := secretCheck{t, secret}
	send := func(serve http.HandlerFunc, method string, id int64, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		rr := serveUserMapLayer(t, serve, owner, method, id, body)
		check.absent("the answer", rr.Body.String())
		return rr
	}
	expect := func(rr *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if rr.Code != status || code != "" && errorCode(t, rr) != code {
			t.Errorf("got %d %s, want %d %s", rr.Code, rr.Body.String(), status, code)
		}
	}

	const address = "http://" + homeMapHost + "/{z}/{x}/{y}.png"
	layer := map[string]any{"name": "Key", "url_template": address + "?key={secret}", "proxy_through_backend": true, "auth_secret": secret}
	expect(send(h.CreateUserMapLayer, http.MethodPost, 0, layer), http.StatusUnprocessableEntity, "encryption_not_configured")
	h.Config = &HandlerConfig{Secrets: testSecrets}
	rr := send(h.CreateUserMapLayer, http.MethodPost, 0, layer)
	expect(rr, http.StatusCreated, "")
	var created map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	id := int64(created["id"].(float64))

	stored := func() (encrypted *string, origins []string) {
		t.Helper()
		if err := h.DB.Pool.QueryRow(t.Context(),
			`SELECT auth_secret_enc, auth_secret_origins FROM user_map_layers WHERE id = $1`, id).Scan(&encrypted, &origins); err != nil {
			t.Fatal(err)
		}
		return encrypted, origins
	}
	encrypted, origins := stored()
	if encrypted == nil || fmt.Sprint(origins) != "[http://"+homeMapHost+":80]" {
		t.Fatalf("stored %v for %v", encrypted, origins)
	}
	check.absent("the database", *encrypted)
	listed := func() map[string]any {
		t.Helper()
		rr := send(h.GetUserMapLayers, http.MethodGet, id, nil)
		var layers []map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &layers); err != nil || len(layers) != 1 {
			t.Fatalf("list: %v %s", err, rr.Body.String())
		}
		if strings.Contains(rr.Body.String(), *encrypted) || strings.Contains(rr.Body.String(), "origins") {
			t.Errorf("the list contains the stored key: %s", rr.Body.String())
		}
		return layers[0]
	}
	before := listed()
	if before["has_secret"] != true || created["has_secret"] != true {
		t.Errorf("has_secret %v, after creating %v", before["has_secret"], created["has_secret"])
	}
	loadTile := func(status int, code string) {
		t.Helper()
		rr := requestTile(withUserAndAdmin(t.Context(), owner, false), h, fmt.Sprintf("user/%d/tiles/3/4/2", id))
		check.absent("the answer", rr.Body.String()+fmt.Sprint(rr.Header()))
		var problem model.ProblemDetail
		_ = json.Unmarshal(rr.Body.Bytes(), &problem)
		if rr.Code != status || problem.Code != code {
			t.Errorf("tile: got %d %q, want %d %q", rr.Code, problem.Code, status, code)
		}
	}
	loadTile(http.StatusOK, "")

	// The key stays when it is not sent, and moves to a header with the address.
	expect(send(h.PatchUserMapLayer, http.MethodPatch, id, map[string]any{"url_template": address, "auth_header": "X-Api-Key"}), http.StatusNoContent, "")
	loadTile(http.StatusOK, "")
	if after := listed(); after["auth_header"] != "X-Api-Key" || after["tile_version"] == before["tile_version"] {
		t.Errorf("after the change: %v, version before %v", after, before["tile_version"])
	}

	for name, tc := range map[string]struct {
		values map[string]any
		code   string
	}{
		"other port":       {map[string]any{"url_template": "http://" + homeMapHost + ":81/{z}/{x}/{y}.png"}, "secret_required_for_new_host"},
		"empty key":        {map[string]any{"auth_secret": ""}, "invalid_secret"},
		"forbidden header": {map[string]any{"auth_header": "Cookie"}, "auth_header_not_allowed"},
		"key only deleted": {map[string]any{"auth_secret": nil}, "secret_missing"},
		"stored form":      {map[string]any{"auth_secret_enc": *encrypted}, "unknown_field"},
	} {
		status := http.StatusUnprocessableEntity
		if tc.code == "unknown_field" {
			status = http.StatusBadRequest
		}
		if rr := send(h.PatchUserMapLayer, http.MethodPatch, id, tc.values); rr.Code != status || errorCode(t, rr) != tc.code {
			t.Errorf("%s: got %d %s", name, rr.Code, rr.Body.String())
		}
	}
	if now, _ := stored(); now == nil || *now != *encrypted {
		t.Error("a refused change has changed the key")
	}

	// A wrong key, one that cannot be read and one for another server.
	expect(send(h.PatchUserMapLayer, http.MethodPatch, id, map[string]any{"auth_secret": "wrong"}), http.StatusNoContent, "")
	loadTile(http.StatusBadGateway, "tile_upstream_status")
	requests := len(asked)
	set := func(column string, value any) {
		t.Helper()
		if _, err := h.DB.Pool.Exec(t.Context(), `UPDATE user_map_layers SET `+column+` = $2 WHERE id = $1`, id, value); err != nil {
			t.Fatal(err)
		}
	}
	entered, _ := stored()
	other := []string{"https://other.example.org:443"}
	set("auth_secret_origins", other)
	loadTile(http.StatusBadGateway, "secret_unreadable")
	forOther, err := testSecrets.Seal(secretstore.UserMapLayer(owner, other), "wrong")
	if err != nil {
		t.Fatal(err)
	}
	set("auth_secret_enc", forOther)
	loadTile(http.StatusBadGateway, "secret_missing")
	set("auth_secret_origins", origins)
	loadTile(http.StatusBadGateway, "secret_unreadable")
	set("auth_secret_enc", *entered)
	loadTile(http.StatusBadGateway, "tile_upstream_status")
	requests++
	set("auth_secret_enc", "unreadable")
	loadTile(http.StatusBadGateway, "secret_unreadable")
	if len(asked) != requests {
		t.Error("the server was asked without a usable key")
	}

	expect(send(h.PatchUserMapLayer, http.MethodPatch, id, map[string]any{"auth_secret": nil, "enabled": false}), http.StatusNoContent, "")
	if now, origins := stored(); now != nil || origins != nil || listed()["has_secret"] != false {
		t.Errorf("after deleting: %v for %v", now, origins)
	}
	expect(send(h.PatchUserMapLayer, http.MethodPatch, id, map[string]any{"enabled": true}), http.StatusUnprocessableEntity, "secret_missing")

	// Loading directly drops the header and the key.
	expect(send(h.PatchUserMapLayer, http.MethodPatch, id, map[string]any{"auth_secret": secret, "enabled": true}), http.StatusNoContent, "")
	expect(send(h.PatchUserMapLayer, http.MethodPatch, id, map[string]any{"proxy_through_backend": false, "url_template": handlerTestRasterURLTemplate}), http.StatusNoContent, "")
	if now, _ := stored(); now != nil || listed()["auth_header"] != nil {
		t.Errorf("loaded directly, the layer keeps the key: %v", listed())
	}
	check.absent("the log", logs.String())
}

// Several updates change the server and the key at the same time. In no order
// may the key of one server be stored for another.
func TestUserMapLayerSecret_ConcurrentUpdates(t *testing.T) {
	h := newUserMapLayerHandler(t)
	h.Config = &HandlerConfig{Secrets: testSecrets}
	h.MapProxy = newTestMapProxy(t, http.NotFound)
	owner := insertTestUser(t, h.DB.Pool)
	template := func(host string) string { return "http://" + host + "/{z}/{x}/{y}.png?key={secret}" }
	rr := serveUserMapLayer(t, h.CreateUserMapLayer, owner, http.MethodPost, 0, map[string]any{
		"name": "Key", "url_template": template(homeMapHost), "proxy_through_backend": true, "auth_secret": homeMapHost,
	})
	var created model.UserMapLayer
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil || rr.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rr.Code, rr.Body.String())
	}
	for round := range 20 {
		from, to := homeMapHost, otherMapHost
		if round%2 == 1 {
			from, to = to, from
		}
		var updates sync.WaitGroup
		for _, values := range []map[string]any{
			{"url_template": template(from), "auth_secret": from},
			{"url_template": template(to), "auth_secret": to},
			{"url_template": template(to)},
		} {
			updates.Go(func() {
				rr := serveUserMapLayer(t, h.PatchUserMapLayer, owner, http.MethodPatch, created.ID, values)
				switch rr.Code {
				case http.StatusNoContent, http.StatusPreconditionFailed, http.StatusUnprocessableEntity:
				default:
					t.Errorf("round %d: %d %s", round, rr.Code, rr.Body.String())
				}
			})
		}
		updates.Wait()
		layer, err := h.DB.GetUserMapLayer(t.Context(), owner, created.ID)
		if err != nil {
			t.Fatal(err)
		}
		key, err := layer.Secret.Open(testSecrets, model.OwnMapLayer, owner)
		if err != nil || *layer.URLTemplate != template(key) || fmt.Sprint(layer.Secret.Origins) != "[http://"+key+":80]" {
			t.Fatalf("round %d: key %q for %v with address %s, %v", round, key, layer.Secret.Origins, *layer.URLTemplate, err)
		}
		if key != to {
			rr := serveUserMapLayer(t, h.PatchUserMapLayer, owner, http.MethodPatch, created.ID, map[string]any{"url_template": template(to), "auth_secret": to})
			if rr.Code != http.StatusNoContent {
				t.Fatalf("round %d: %d %s", round, rr.Code, rr.Body.String())
			}
		}
	}
}

func TestMapLayerSecret_Admin(t *testing.T) {
	const secret = "Unique key/8"
	h := newMapLayerHandler(t)
	h.Config = &HandlerConfig{Secrets: testSecrets}
	h.MapProxy = newTestMapProxy(t, http.NotFound)
	check := secretCheck{t, secret}
	key := "secret-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	rr := serveMapLayer(h.CreateMapLayer, http.MethodPost, 0, "", map[string]any{
		"key": key, "role": "base", "name": "Key", "source_kind": "raster_tiles", "enabled": true,
		"url_template": "https://tiles.example/{z}/{x}/{y}.png", "proxy_through_backend": true, "auth_header": "Authorization", "auth_secret": secret,
	})
	check.absent("the answer", rr.Body.String())
	var created model.MapLayer
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil || rr.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rr.Code, rr.Body.String())
	}
	t.Cleanup(func() {
		_, _ = h.DB.Pool.Exec(context.Background(), `DELETE FROM map_layers WHERE id = $1`, created.ID)
	})
	list := func(serve http.HandlerFunc) map[string]any {
		t.Helper()
		rr := serveMapLayer(serve, http.MethodGet, 0, "", nil)
		check.absent("the list", rr.Body.String())
		var resp struct {
			Layers []map[string]any `json:"layers"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		for _, layer := range resp.Layers {
			if layer["key"] == key {
				return layer
			}
		}
		t.Fatal("the layer is missing in the list")
		return nil
	}
	if public := list(h.GetMapLayers); public["auth_header"] != nil || public["url_template"] != nil {
		t.Errorf("users see %v", public)
	}
	admin := list(h.GetAdminMapLayers)
	if admin["auth_header"] != "Authorization" || admin["has_secret"] != true {
		t.Errorf("administrators see %v", admin)
	}

	updatedAt, _ := admin["updated_at"].(string)
	for _, values := range []map[string]any{{"auth_secret": "other"}, {"auth_header": "X-Api-Key"}, {"auth_secret": nil, "enabled": false}} {
		if rr := serveMapLayer(h.PatchMapLayer, http.MethodPatch, created.ID, "", values); rr.Code != http.StatusPreconditionRequired {
			t.Errorf("%v without If-Match: got %d %s", values, rr.Code, rr.Body.String())
		}
	}
	if rr := serveMapLayer(h.PatchMapLayer, http.MethodPatch, created.ID, updatedAt, map[string]any{"auth_secret": "other"}); rr.Code != http.StatusNoContent {
		t.Errorf("new key: %d %s", rr.Code, rr.Body.String())
	}
	if rr := serveMapLayer(h.PatchMapLayer, http.MethodPatch, created.ID, updatedAt, map[string]any{"auth_secret": "third"}); rr.Code != http.StatusPreconditionFailed {
		t.Errorf("new key with an old version: %d %s", rr.Code, rr.Body.String())
	}
}
