package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/mapproxy"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The names every test proxy knows. All connections end at the test server.
const (
	homeMapHost   = "maps.home.example" // in the private network and listed
	secretMapHost = "nas.home.example"  // in the private network, not listed
	otherMapHost  = "other.example.org" // public and listed
)

func newTestMapProxy(t *testing.T, upstream http.HandlerFunc) *mapproxy.Proxy {
	t.Helper()
	srv := httptest.NewServer(upstream)
	t.Cleanup(srv.Close)
	allowlist, err := mapproxy.ParseAllowedEndpoints(homeMapHost + ":80," + otherMapHost + ":80")
	if err != nil {
		t.Fatal(err)
	}
	return mapproxy.New(mapproxy.Config{
		Allowlist: allowlist,
		Secret:    []byte("test"),
		Secrets:   testSecrets,
		Lookup: func(_ context.Context, host string) ([]string, error) {
			switch host {
			case homeMapHost, secretMapHost:
				return []string{"192.168.1.50"}, nil
			case "unknown.example":
				return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
			}
			return []string{"8.8.4.4"}, nil
		},
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, srv.Listener.Addr().String())
		},
	})
}

func requestTile(ctx context.Context, h *Handler, path string) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	r.Get("/map-layers/{id}/tiles/{z}/{x}/{y}", h.GetMapLayerTile)
	r.Get("/map-layers/user/{id}/tiles/{z}/{x}/{y}", h.GetUserMapLayerTile)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/map-layers/"+path, nil).WithContext(ctx))
	return rr
}

func anyUser(t *testing.T) context.Context {
	t.Helper()
	return withUserAndAdmin(t.Context(), "any-user", false)
}

func insertProxiedMapLayer(t *testing.T, h *Handler, address string) int64 {
	t.Helper()
	id := insertTestMapLayer(t, h, "proxied-"+strconv.FormatInt(time.Now().UnixNano(), 36), "Proxied")
	if _, err := h.DB.Pool.Exec(context.Background(),
		`UPDATE map_layers SET proxy_through_backend = true, url_template = $2, max_zoom = 10 WHERE id = $1`, id, address); err != nil {
		t.Fatal(err)
	}
	return id
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return &logs
}

func TestGetMapLayerTile(t *testing.T) {
	h := newMapLayerHandler(t)
	var tile bytes.Buffer
	if err := png.Encode(&tile, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	h.MapProxy = newTestMapProxy(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/3/4/2.png":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Cache-Control", "public, max-age=600")
			w.Header().Set("Set-Cookie", "upstream=1")
			_, _ = w.Write(tile.Bytes())
		case "/3/4/3.png":
			w.WriteHeader(http.StatusNoContent)
		case "/3/4/4.png":
			w.WriteHeader(http.StatusInternalServerError)
		case "/3/4/5.png":
			http.Redirect(w, r, "/login", http.StatusFound)
		case "/3/4/6.png":
			_, _ = w.Write([]byte("<html>please sign in</html>"))
		default:
			http.NotFound(w, r)
		}
	})
	const address = "http://" + homeMapHost + "/{z}/{x}/{y}.png?key=topsecret"
	id := insertProxiedMapLayer(t, h, address)
	logs := captureLogs(t)

	rr := requestTile(anyUser(t), h, fmt.Sprintf("%d/tiles/3/4/2", id))
	if rr.Code != http.StatusOK || !bytes.Equal(rr.Body.Bytes(), tile.Bytes()) {
		t.Fatalf("tile: got %d with %d bytes: %s", rr.Code, rr.Body.Len(), rr.Body.String())
	}
	for name, want := range map[string]string{
		"Content-Type": "image/png", "Cache-Control": "private, max-age=600",
		"X-Content-Type-Options": "nosniff", "Set-Cookie": "", "Vary": "",
	} {
		if got := rr.Header().Get(name); got != want {
			t.Errorf("tile: %s = %q, want %q", name, got, want)
		}
	}
	if rr := requestTile(anyUser(t), h, fmt.Sprintf("%d/tiles/3/4/3", id)); rr.Code != http.StatusNoContent || rr.Body.Len() != 0 {
		t.Errorf("empty tile: got %d with %d bytes", rr.Code, rr.Body.Len())
	}

	direct := insertTestMapLayer(t, h, "direct-"+strconv.FormatInt(time.Now().UnixNano(), 36), "Direct")
	disabled := insertProxiedMapLayer(t, h, address)
	if _, err := h.DB.Pool.Exec(t.Context(), `UPDATE map_layers SET enabled = false WHERE id = $1`, disabled); err != nil {
		t.Fatal(err)
	}
	notAllowed := insertProxiedMapLayer(t, h, "https://"+secretMapHost+"/{z}/{x}/{y}.png")
	for path, want := range map[string]struct {
		status   int
		code     string
		upstream int
	}{
		fmt.Sprintf("%d/tiles/3/4/1", id):          {http.StatusNotFound, "tile_not_found", 0},
		fmt.Sprintf("%d/tiles/3/4/4", id):          {http.StatusBadGateway, "tile_upstream_status", 500},
		fmt.Sprintf("%d/tiles/3/4/5", id):          {http.StatusBadGateway, "tile_upstream_redirect", 302},
		fmt.Sprintf("%d/tiles/3/4/6", id):          {http.StatusBadGateway, "tile_upstream_no_image", 200},
		fmt.Sprintf("%d/tiles/3/8/2", id):          {http.StatusNotFound, "tile_not_found", 0},
		fmt.Sprintf("%d/tiles/11/4/2", id):         {http.StatusNotFound, "tile_not_found", 0},
		fmt.Sprintf("%d/tiles/3/04/2", id):         {http.StatusNotFound, "tile_not_found", 0},
		fmt.Sprintf("%d/tiles/3/-4/2", id):         {http.StatusNotFound, "tile_not_found", 0},
		fmt.Sprintf("%d/tiles/3/4/2.png", id):      {http.StatusNotFound, "tile_not_found", 0},
		fmt.Sprintf("%d/tiles/3/4294967300/2", id): {http.StatusNotFound, "tile_not_found", 0},
		fmt.Sprintf("%d/tiles/3/4/2", direct):      {http.StatusNotFound, "tile_not_found", 0},
		fmt.Sprintf("%d/tiles/3/4/2", disabled):    {http.StatusNotFound, "tile_not_found", 0},
		fmt.Sprintf("%d/tiles/3/4/2", id+100_000):  {http.StatusNotFound, "tile_not_found", 0},
		"x/tiles/3/4/2":                            {http.StatusNotFound, "tile_not_found", 0},
		fmt.Sprintf("%d/tiles/3/4/2", notAllowed):  {http.StatusForbidden, "proxy_target_not_allowed", 0},
	} {
		rr := requestTile(anyUser(t), h, path)
		var problem model.ProblemDetail
		_ = json.Unmarshal(rr.Body.Bytes(), &problem)
		if rr.Code != want.status || problem.Code != want.code || problem.UpstreamStatus != want.upstream {
			t.Errorf("%s: got %d %+v, want %+v", path, rr.Code, problem, want)
		}
		if rr.Header().Get("Cache-Control") != "no-store" || rr.Header().Get("Content-Type") != "application/problem+json" {
			t.Errorf("%s: headers %v", path, rr.Header())
		}
		if strings.Contains(rr.Body.String(), "home.example") || strings.Contains(rr.Body.String(), "topsecret") {
			t.Errorf("%s: the answer names the server: %s", path, rr.Body.String())
		}
	}
	if strings.Contains(logs.String(), "topsecret") {
		t.Errorf("the log contains the key: %s", logs)
	}
	if !strings.Contains(logs.String(), homeMapHost) || strings.Contains(logs.String(), "tile_not_found") {
		t.Errorf("the log must name the server of real failures only: %s", logs)
	}

	h.MapProxy = nil
	if rr := requestTile(anyUser(t), h, fmt.Sprintf("%d/tiles/3/4/2", id)); rr.Code != http.StatusNotFound {
		t.Errorf("without proxy: got %d", rr.Code)
	}
}

func TestGetMapLayerTile_ServerWithoutAnswer(t *testing.T) {
	h := newMapLayerHandler(t)
	h.MapProxy = newTestMapProxy(t, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	id := insertProxiedMapLayer(t, h, "http://"+homeMapHost+"/{z}/{x}/{y}.png")
	logs := captureLogs(t)

	rr := requestTile(anyUser(t), h, fmt.Sprintf("%d/tiles/3/4/2", id))
	var problem model.ProblemDetail
	_ = json.Unmarshal(rr.Body.Bytes(), &problem)
	if rr.Code != http.StatusGatewayTimeout || problem.Code != "tile_upstream_timeout" ||
		problem.RetryAfter < 1 || rr.Header().Get("Retry-After") != strconv.Itoa(problem.RetryAfter) {
		t.Errorf("got %d, Retry-After %q: %s", rr.Code, rr.Header().Get("Retry-After"), rr.Body.String())
	}
	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("headers %v", rr.Header())
	}

	// The other tiles fail in the same way, which is not worth a line each.
	for range 5 {
		if rr := requestTile(anyUser(t), h, fmt.Sprintf("%d/tiles/3/4/2", id)); rr.Code != http.StatusGatewayTimeout {
			t.Errorf("got %d", rr.Code)
		}
	}
	if lines := strings.Count(logs.String(), "map tile proxy"); lines != 1 {
		t.Errorf("%d log lines for 6 tiles, want 1: %s", lines, logs)
	}

	logs.Reset()
	h.MapProxy = newTestMapProxy(t, http.NotFound)
	gone, cancel := context.WithCancel(anyUser(t))
	cancel()
	requestTile(gone, h, fmt.Sprintf("%d/tiles/3/4/2", id))
	if logs.Len() != 0 {
		t.Errorf("a client that has gone away is logged as a failure: %s", logs)
	}
}

// A user has a limited number of tiles at a time; each must free its place,
// whatever the answer is.
func TestGetMapLayerTile_ManyInARow(t *testing.T) {
	h := newMapLayerHandler(t)
	id := insertProxiedMapLayer(t, h, "http://"+homeMapHost+"/{z}/{x}/{y}.png")
	for want, upstream := range map[int]http.HandlerFunc{
		http.StatusNoContent:  func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) },
		http.StatusNotFound:   http.NotFound,
		http.StatusBadGateway: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) },
	} {
		h.MapProxy = newTestMapProxy(t, upstream)
		for range 40 {
			if rr := requestTile(anyUser(t), h, fmt.Sprintf("%d/tiles/3/4/2", id)); rr.Code != want {
				t.Fatalf("got %d, want %d: %s", rr.Code, want, rr.Body.String())
			}
		}
	}
}

func TestMapLayerProxy_SaveAndList(t *testing.T) {
	h := newMapLayerHandler(t)
	h.MapProxy = newTestMapProxy(t, http.NotFound)
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	create := func(name, address string, proxied bool) *httptest.ResponseRecorder {
		return serveMapLayer(h.CreateMapLayer, http.MethodPost, 0, "", map[string]any{
			"key": name + "-" + suffix, "role": "base", "name": name, "source_kind": "raster_tiles",
			"url_template": address, "proxy_through_backend": proxied, "enabled": true,
		})
	}
	for name, tc := range map[string]struct {
		address string
		proxied bool
		want    string
	}{
		"http-direct":     {"http://" + homeMapHost + "/{z}/{x}/{y}.png", false, "proxy_required"},
		"unlisted":        {"https://" + secretMapHost + "/{z}/{x}/{y}.png", true, "proxy_target_not_allowed"},
		"unlisted-http":   {"http://tiles.example/{z}/{x}/{y}.png", true, "proxy_target_not_allowed"},
		"service":         {"http://postgres:5432/{z}/{x}/{y}.png", true, "proxy_target_blocked"},
		"unknown-address": {"https://unknown.example/{z}/{x}/{y}.png", true, "host_resolution_failed"},
	} {
		if rr := create(name, tc.address, tc.proxied); rr.Code != http.StatusUnprocessableEntity || errorCode(t, rr) != tc.want {
			t.Errorf("%s: got %d %s, want 422 %s", name, rr.Code, rr.Body.String(), tc.want)
		}
	}

	rr := create("proxied-list", "http://"+homeMapHost+"/{z}/{x}/{y}.png", true)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rr.Code, rr.Body.String())
	}
	var created model.MapLayer
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = h.DB.Pool.Exec(context.Background(), `DELETE FROM map_layers WHERE id = $1`, created.ID)
	})

	list := func(serve http.HandlerFunc) map[string]any {
		t.Helper()
		var resp struct {
			Layers []map[string]any `json:"layers"`
		}
		rr := serveMapLayer(serve, http.MethodGet, 0, "", nil)
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		var found map[string]any
		for _, layer := range resp.Layers {
			_, versioned := layer["tile_version"]
			if versioned != (layer["proxy_through_backend"] == true) {
				t.Errorf("%v: tile_version %v, proxied %v", layer["key"], layer["tile_version"], layer["proxy_through_backend"])
			}
			if layer["id"] == float64(created.ID) {
				found = layer
			}
		}
		if found == nil {
			t.Fatal("the layer is missing in the list")
		}
		return found
	}
	public, admin := list(h.GetMapLayers), list(h.GetAdminMapLayers)
	if address, ok := public["url_template"]; ok && address != nil {
		t.Errorf("the public list contains the address %v", address)
	}
	if admin["url_template"] != "http://"+homeMapHost+"/{z}/{x}/{y}.png" {
		t.Errorf("the admin list has the address %v", admin["url_template"])
	}
	if version, _ := public["tile_version"].(string); version == "" || version != admin["tile_version"] {
		t.Errorf("tile_version: public %v, admin %v", public["tile_version"], admin["tile_version"])
	}
	if created.TileVersion != admin["tile_version"] {
		t.Errorf("tile_version: created with %q, listed with %v", created.TileVersion, admin["tile_version"])
	}

	// Loading directly is a change of the server the browser talks to.
	patch := map[string]any{"proxy_through_backend": false, "url_template": handlerTestRasterURLTemplate}
	if rr := serveMapLayer(h.PatchMapLayer, http.MethodPatch, created.ID, "", patch); rr.Code != http.StatusPreconditionRequired {
		t.Errorf("proxy change without If-Match: got %d %s", rr.Code, rr.Body.String())
	}
	updatedAt, _ := admin["updated_at"].(string)
	if rr := serveMapLayer(h.PatchMapLayer, http.MethodPatch, created.ID, updatedAt, patch); rr.Code != http.StatusNoContent {
		t.Fatalf("patch: %d %s", rr.Code, rr.Body.String())
	}
	if public := list(h.GetMapLayers); public["url_template"] != handlerTestRasterURLTemplate {
		t.Errorf("a layer loaded directly comes with the address %v", public["url_template"])
	}
}

func TestUserMapLayerProxy(t *testing.T) {
	h := newUserMapLayerHandler(t)
	h.DB = &database.DB{Pool: fusionTestPool(t)}
	owner, other := insertTestUser(t, h.DB.Pool), insertTestUser(t, h.DB.Pool)
	var tile bytes.Buffer
	if err := png.Encode(&tile, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	h.MapProxy = newTestMapProxy(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(tile.Bytes()) })
	send := func(serve http.HandlerFunc, method string, id int64, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		content, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		route := chi.NewRouteContext()
		route.URLParams.Add("id", strconv.FormatInt(id, 10))
		ctx := context.WithValue(withUserAndAdmin(t.Context(), owner, false), chi.RouteCtxKey, route)
		rr := httptest.NewRecorder()
		serve(rr, httptest.NewRequest(method, "/", bytes.NewReader(content)).WithContext(ctx))
		return rr
	}

	// Unlike the layers of the installation, own ones need an entry for a
	// public https server too.
	const listed = "http://" + homeMapHost + "/{z}/{x}/{y}.png"
	for address, want := range map[string]string{
		"https://tiles.example/{z}/{x}/{y}.png":          "proxy_target_not_allowed",
		"https://" + secretMapHost + "/{z}/{x}/{y}":      "proxy_target_not_allowed",
		"http://" + homeMapHost + ":81/{z}/{x}/{y}":      "proxy_target_not_allowed",
		"http://localhost/{z}/{x}/{y}.png":               "proxy_target_blocked",
		"http://169.254.169.254/latest/{z}/{x}/{y}":      "proxy_target_blocked",
		"http://user:pw@" + homeMapHost + "/{z}/{x}/{y}": "credentials_in_url",
	} {
		rr := send(h.CreateUserMapLayer, http.MethodPost, 0, map[string]any{"name": "Refused", "url_template": address, "proxy_through_backend": true})
		if rr.Code != http.StatusUnprocessableEntity || errorCode(t, rr) != want {
			t.Errorf("%s: got %d %s, want 422 %s", address, rr.Code, rr.Body.String(), want)
		}
	}
	rr := send(h.CreateUserMapLayer, http.MethodPost, 0, map[string]any{"name": "Home", "url_template": listed, "proxy_through_backend": true})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rr.Code, rr.Body.String())
	}
	var layer model.UserMapLayer
	if err := json.Unmarshal(rr.Body.Bytes(), &layer); err != nil {
		t.Fatal(err)
	}

	// The owner sees the address, and a version that follows it.
	version := func() string {
		t.Helper()
		var layers []model.UserMapLayer
		rr := send(h.GetUserMapLayers, http.MethodGet, 0, nil)
		if err := json.Unmarshal(rr.Body.Bytes(), &layers); err != nil || len(layers) != 1 {
			t.Fatalf("list: %v %s", err, rr.Body.String())
		}
		if layers[0].URLTemplate == nil {
			t.Error("the list misses the address")
		}
		return layers[0].TileVersion
	}
	before := version()
	if layer.TileVersion != before {
		t.Errorf("tile_version: created with %q, listed with %q", layer.TileVersion, before)
	}

	path := fmt.Sprintf("user/%d/tiles/3/4/2", layer.ID)
	rr = requestTile(withUserAndAdmin(t.Context(), owner, false), h, path)
	if rr.Code != http.StatusOK || !bytes.Equal(rr.Body.Bytes(), tile.Bytes()) || strings.Join(rr.Header().Values("Vary"), ",") != "Authorization,X-API-Key" {
		t.Errorf("own tile: got %d, headers %v: %s", rr.Code, rr.Header(), rr.Body.String())
	}
	for name, ctx := range map[string]context.Context{
		"another user":  withUserAndAdmin(t.Context(), other, false),
		"administrator": withUserAndAdmin(t.Context(), other, true),
	} {
		foreign, unknown := requestTile(ctx, h, path), requestTile(ctx, h, "user/999999999/tiles/3/4/2")
		if foreign.Code != http.StatusNotFound {
			t.Errorf("%s: got %d", name, foreign.Code)
		}
		// The answer must not tell that the layer exists.
		sameText := strings.ReplaceAll(foreign.Body.String(), fmt.Sprintf("/user/%d/", layer.ID), "/user/999999999/") == unknown.Body.String()
		if foreign.Code != unknown.Code || !maps.EqualFunc(foreign.Header(), unknown.Header(), slices.Equal) || !sameText {
			t.Errorf("%s: %s differs from an unknown layer: %s", name, foreign.Body.String(), unknown.Body.String())
		}
	}
	if rr := requestTile(t.Context(), h, path); rr.Code != http.StatusUnauthorized {
		t.Errorf("nobody signed in: got %d", rr.Code)
	}
	if rr := requestTile(withUserAndAdmin(t.Context(), owner, false), h, fmt.Sprintf("%d/tiles/3/4/2", layer.ID)); rr.Code == http.StatusOK {
		t.Error("the route of the installation serves the layer of a user")
	}

	for name, tc := range map[string]struct {
		change map[string]any
		status int
		code   string
	}{
		"directly":     {map[string]any{"proxy_through_backend": false}, http.StatusUnprocessableEntity, "proxy_required"},
		"other server": {map[string]any{"url_template": "https://" + secretMapHost + "/{z}/{x}/{y}"}, http.StatusUnprocessableEntity, "proxy_target_not_allowed"},
		"other path":   {map[string]any{"url_template": "http://" + homeMapHost + "/other/{z}/{x}/{y}.png"}, http.StatusNoContent, ""},
	} {
		rr := send(h.PatchUserMapLayer, http.MethodPatch, layer.ID, tc.change)
		if rr.Code != tc.status || tc.code != "" && errorCode(t, rr) != tc.code {
			t.Errorf("%s: got %d %s, want %d %s", name, rr.Code, rr.Body.String(), tc.status, tc.code)
		}
	}
	if after := version(); before == "" || after == before {
		t.Errorf("tile_version %q before, %q after another address", before, after)
	}
}
