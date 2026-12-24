package mapproxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
	"github.com/skadia-app/skadia/services/api/internal/secretstore/secretstoretest"
)

// storedSecret is a key that was entered for the servers.
func storedSecret(t *testing.T, secrets *secretstore.Ring, scope model.MapLayerScope, secret string, origins ...string) model.MapLayerSecret {
	t.Helper()
	place := secretstore.InstanceMapLayer(origins)
	if scope == model.OwnMapLayer {
		place = secretstore.UserMapLayer(testUser, origins)
	}
	sealed, err := secrets.Seal(place, secret)
	if err != nil {
		t.Fatal(err)
	}
	return model.MapLayerSecret{Encrypted: &sealed, Origins: origins}
}

func TestFetch_Secret(t *testing.T) {
	const secret = "unique key/1"
	tile := pngTile(t)
	var got []*http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r)
		_, _ = w.Write(tile)
	}))
	defer srv.Close()
	const (
		inAddress = "http://nas.example.org/{z}/{x}/{y}.png?key={secret}"
		inPath    = "http://nas.example.org/{secret}/{z}/{x}/{y}.png"
		plain     = "http://nas.example.org/{z}/{x}/{y}.png"
		origin    = "http://nas.example.org:80"
	)
	entered := func(origins ...string) model.MapLayerSecret {
		return storedSecret(t, testSecrets, model.InstanceMapLayer, secret, origins...)
	}
	moved := entered("http://other.example.org:80")
	moved.Origins = []string{origin}
	for name, tc := range map[string]struct {
		address, header string
		secret          model.MapLayerSecret
		code            string // "" for a tile
		wantURI         string
		wantHeader      string
	}{
		"in a parameter":    {inAddress, "", entered(origin), "", "/3/4/2.png?key=unique%20key%2F1", ""},
		"in the path":       {inPath, "", entered(origin), "", "/unique%20key%2F1/3/4/2.png", ""},
		"in a header":       {plain, "x-api-KEY", entered(origin), "", "/3/4/2.png", secret},
		"no key":            {inAddress, "", model.MapLayerSecret{}, CodeSecretMissing, "", ""},
		"no key for header": {plain, "X-Api-Key", model.MapLayerSecret{}, CodeSecretMissing, "", ""},
		"unreadable":        {inAddress, "", storedSecret(t, secretstoretest.Ring(2), model.InstanceMapLayer, secret, origin), CodeSecretUnreadable, "", ""},
		"servers changed":   {inAddress, "", moved, CodeSecretUnreadable, "", ""},
		"other server":      {plain, "X-Api-Key", entered("http://other.example.org:80", "https://nas.example.org:443"), CodeSecretMissing, "", ""},
		"one of two":        {"http://{switch:nas,other}.example.org/{z}/{x}/{y}.png", "X-Api-Key", entered("http://other.example.org:80"), CodeSecretMissing, "", ""},
		"not needed":        {plain, "", entered(origin), "", "/3/4/2.png", ""},
	} {
		t.Run(name, func(t *testing.T) {
			got = nil
			p := testProxy(t, srv, "nas.example.org:80", nil)
			layer := layerAt(tc.address)
			layer.Secret = tc.secret
			if tc.header != "" {
				layer.AuthHeader = &tc.header
			}
			_, failure := fetchLayer(t, p, model.InstanceMapLayer, layer)
			if tc.code != "" {
				if failure == nil || failure.Code != tc.code || len(got) != 0 {
					t.Fatalf("got %v and %d requests, want %s and none", failure, len(got), tc.code)
				}
				if failure.Server != origin {
					t.Errorf("server %q", failure.Server)
				}
				if text := failure.Error(); strings.Contains(text, "unique") || tc.secret.IsSet() && strings.Contains(text, *tc.secret.Encrypted) {
					t.Errorf("the error contains the key: %s", text)
				}
				return
			}
			if failure != nil || len(got) != 1 {
				t.Fatalf("got %v and %d requests", failure, len(got))
			}
			if got[0].RequestURI != tc.wantURI || got[0].Header.Get("X-Api-Key") != tc.wantHeader {
				t.Errorf("asked %s with key %q", got[0].RequestURI, got[0].Header.Get("X-Api-Key"))
			}
		})
	}
}

// A server that repeats the request where the client cannot read it must not
// bring the key into the log.
func TestFetch_SecretInUnreadableAnswer(t *testing.T) {
	const secret = "unique-key"
	for name, answer := range map[string]string{
		"status":  "HTTP/1.1 %s\r\n\r\n",
		"header":  "HTTP/1.1 200 OK\r\n%s\r\n\r\n",
		"trailer": "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n%s\r\n\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				_, _ = fmt.Fprintf(conn, answer, r.Header.Get("X-Api-Key")+r.URL.RawQuery)
			}))
			defer srv.Close()
			for _, header := range []bool{false, true} {
				layer := layerAt("http://nas.example.org/{z}/{x}/{y}.png?key={secret}")
				if header {
					layer = layerAt("http://nas.example.org/{z}/{x}/{y}.png")
					layer.AuthHeader = new("X-Api-Key")
				}
				layer.Secret = storedSecret(t, testSecrets, model.InstanceMapLayer, secret, "http://nas.example.org:80")
				_, failure := fetchLayer(t, testProxy(t, srv, "nas.example.org:80", nil), model.InstanceMapLayer, layer)
				if failure == nil || failure.Code != CodeTimeout || strings.Contains(failure.Error(), secret) {
					t.Errorf("header %t: got %v", header, failure)
				}
			}
		})
	}
}

// Two users can have the same address with different keys. A key the server
// closes the connection for must not pause the map of the other user.
func TestFetch_PauseIsPerSecret(t *testing.T) {
	tile := pngTile(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "right" {
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write(tile)
	}))
	defer srv.Close()
	p := testProxy(t, srv, "nas.example.org:80", nil)
	keyed := func(secret string) *model.MapLayerFields {
		layer := layerAt("http://nas.example.org/{z}/{x}/{y}.png")
		layer.AuthHeader = new("X-Api-Key")
		layer.Secret = storedSecret(t, testSecrets, model.OwnMapLayer, secret, "http://nas.example.org:80")
		return layer
	}
	wrong, right := keyed("wrong"), keyed("right")
	for range pauseAfter {
		if _, failure := fetchLayer(t, p, model.OwnMapLayer, wrong); failure == nil || failure.Code != CodeTimeout {
			t.Fatalf("wrong key: got %v", failure)
		}
	}
	if _, failure := fetchLayer(t, p, model.OwnMapLayer, wrong); failure == nil || failure.Err != nil {
		t.Errorf("wrong key: got %v, want a pause", failure)
	}
	if _, failure := fetchLayer(t, p, model.OwnMapLayer, right); failure != nil {
		t.Errorf("right key: got %v", failure)
	}
}

// The reason why a key cannot be sent is logged for every layer.
func TestFetch_SecretFailuresOfTwoLayers(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	p := testProxy(t, srv, "nas.example.org:80", nil)
	for _, tc := range []struct {
		path     string
		repeated bool
	}{{"a", false}, {"b", false}, {"a", true}} {
		_, failure := fetchLayer(t, p, model.InstanceMapLayer, layerAt("http://nas.example.org/"+tc.path+"/{z}/{x}/{y}.png?key={secret}"))
		if failure == nil || failure.Code != CodeSecretMissing || failure.Repeated != tc.repeated {
			t.Errorf("%s: got %+v", tc.path, failure)
		}
	}
}

func TestFetch_SecretAndRedirect(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Host+r.URL.Path)
		http.Redirect(w, r, "http://other.example.org/tile.png", http.StatusFound)
	}))
	defer srv.Close()
	layer := layerAt("http://nas.example.org/{z}/{x}/{y}.png")
	layer.AuthHeader = new("Authorization")
	layer.Secret = storedSecret(t, testSecrets, model.InstanceMapLayer, "unique-key", "http://nas.example.org:80")
	_, failure := fetchLayer(t, testProxy(t, srv, "nas.example.org:80,other.example.org:80", nil), model.InstanceMapLayer, layer)
	if failure == nil || failure.Code != CodeRedirect || len(paths) != 1 {
		t.Errorf("got %v, asked %v", failure, paths)
	}
}
