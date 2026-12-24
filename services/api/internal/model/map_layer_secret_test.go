package model

import (
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/secretstore/secretstoretest"
)

const testUser = "11111111-2222-4333-8444-555555555555"

var testSecrets = secretstoretest.Ring(1)

const (
	homeTemplate   = "http://nas.example.org:8080/{z}/{x}/{y}.png"
	secretTemplate = homeTemplate + "?key={secret}"
	homeOrigin     = "http://nas.example.org:8080"
)

// withKey seals a key like the API does.
func withKey(t *testing.T, values map[string]any, secret string) map[string]any {
	t.Helper()
	values["auth_secret"] = secret
	if err := SealMapLayerSecret(values, testSecrets, OwnMapLayer, testUser); err != nil {
		t.Fatal(err)
	}
	return values
}

// keyLayer is a stored layer with the key in the address or in a header.
func keyLayer(header bool) MapLayerFields {
	f := rasterFields()
	proxied(&f, secretTemplate)
	if header {
		f.URLTemplate, f.AuthHeader = new(homeTemplate), new("X-Api-Key")
	}
	f.Secret = MapLayerSecret{Encrypted: new("stored"), Origins: []string{homeOrigin}}
	return f
}

func TestSealMapLayerSecret(t *testing.T) {
	for name, value := range map[string]any{
		"empty": "", "too long": strings.Repeat("k", 1025), "line break": "key\n", "not ASCII": "schlüssel", "number": 5.0, "tab": "a\tb",
		"space before": " key", "space after": "key ", "only a space": " ",
	} {
		values := map[string]any{"auth_secret": value}
		if got := fieldErrorCode(SealMapLayerSecret(values, testSecrets, OwnMapLayer, testUser)); got != "invalid_secret" {
			t.Errorf("%s: code %q", name, got)
		}
	}
	for _, values := range []map[string]any{{}, {"auth_secret": nil}} {
		if err := SealMapLayerSecret(values, nil, OwnMapLayer, testUser); err != nil {
			t.Errorf("%v: %v", values, err)
		}
	}
	err := SealMapLayerSecret(map[string]any{"auth_secret": "unique-key"}, nil, OwnMapLayer, testUser)
	if got := fieldErrorCode(err); got != "encryption_not_configured" || strings.Contains(err.Error(), "unique-key") {
		t.Errorf("without a server key: %v", err)
	}

	secret := "Bearer " + strings.Repeat("~", 1017)
	layer, err := NewMapLayerFields(OwnMapLayer, withKey(t, map[string]any{
		"name": "Contours", "url_template": homeTemplate, "proxy_through_backend": true, "auth_header": " X-Api-Key ",
	}, secret), &addressRecorder{})
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := layer.Secret.Open(testSecrets, OwnMapLayer, testUser); err != nil || plain != secret {
		t.Errorf("decrypted %q, %v", plain, err)
	}
	if *layer.AuthHeader != "X-Api-Key" || !slices.Equal(layer.Secret.Origins, []string{homeOrigin}) {
		t.Errorf("header %q, origins %q", *layer.AuthHeader, layer.Secret.Origins)
	}
	raw, err := json.Marshal(UserMapLayer{MapLayerFields: layer})
	if err != nil || !strings.Contains(string(raw), `"has_secret":true`) || strings.Contains(string(raw), *layer.Secret.Encrypted) || strings.Contains(string(raw), "origins") {
		t.Errorf("JSON %s, %v", raw, err)
	}
}

// Only a key that SealMapLayerSecret has encrypted is taken.
func TestNewMapLayerFields_PlainSecret(t *testing.T) {
	_, err := NewMapLayerFields(OwnMapLayer, map[string]any{
		"name": "Contours", "url_template": secretTemplate, "proxy_through_backend": true, "auth_secret": "plain",
	}, &addressRecorder{})
	if got := fieldErrorCode(err); got != "invalid_secret" {
		t.Errorf("code %q", got)
	}
}

func TestNewMapLayerFields_SecretRules(t *testing.T) {
	for name, tc := range map[string]struct {
		values map[string]any
		key    bool
		code   string
	}{
		"key in the address":             {map[string]any{"url_template": secretTemplate}, true, ""},
		"key in the path":                {map[string]any{"url_template": "http://nas.example.org/{secret}/{z}/{x}/{y}.png"}, true, ""},
		"key in a header":                {map[string]any{"url_template": homeTemplate, "auth_header": "Authorization"}, true, ""},
		"key in the host name":           {map[string]any{"url_template": "https://{secret}.example.org/{z}/{x}/{y}.png"}, true, TileTemplatePlaceholderInHost},
		"both ways":                      {map[string]any{"url_template": secretTemplate, "auth_header": "X-Api-Key"}, true, "auth_ambiguous"},
		"key for nothing":                {map[string]any{"url_template": homeTemplate}, true, "secret_not_used"},
		"address without its key":        {map[string]any{"url_template": secretTemplate}, false, "secret_missing"},
		"header without its key":         {map[string]any{"url_template": homeTemplate, "auth_header": "X-Api-Key"}, false, "secret_missing"},
		"switched off, no key":           {map[string]any{"url_template": secretTemplate, "enabled": false}, false, ""},
		"key after #":                    {map[string]any{"url_template": homeTemplate + "#{secret}"}, true, "secret_not_used"},
		"browser, key in the address":    {map[string]any{"url_template": "https://tiles.example.org/{z}/{x}/{y}?key={secret}", "proxy_through_backend": false}, true, "secret_requires_proxy"},
		"browser, address without a key": {map[string]any{"url_template": "https://tiles.example.org/{z}/{x}/{y}?key={secret}", "proxy_through_backend": false}, false, "secret_requires_proxy"},
		"browser, key in a header":       {map[string]any{"url_template": testTemplate, "auth_header": "X-Api-Key", "proxy_through_backend": false}, true, "secret_requires_proxy"},
		"browser, unused key":            {map[string]any{"url_template": testTemplate, "proxy_through_backend": false}, true, "secret_requires_proxy"},
	} {
		t.Run(name, func(t *testing.T) {
			values := map[string]any{"name": "Contours", "proxy_through_backend": true}
			maps.Copy(values, tc.values)
			if tc.key {
				withKey(t, values, "k")
			}
			var addresses LayerAddressValidator = &addressRecorder{}
			if tc.code == TileTemplatePlaceholderInHost {
				addresses = NewLayerAddress{Context: t.Context()}
			}
			_, err := NewMapLayerFields(OwnMapLayer, values, addresses)
			if got := fieldErrorCode(err); got != tc.code {
				t.Errorf("code %q, want %q", got, tc.code)
			}
		})
	}
}

func TestMapLayerPatch_Secret(t *testing.T) {
	const otherTemplate = "http://nas.example.org:8081/{z}/{x}/{y}.png?key={secret}"
	type result struct {
		code    string
		kept    bool // the stored key
		checked int
	}
	for name, tc := range map[string]struct {
		header bool
		values map[string]any
		newKey bool
		want   result
	}{
		"other path":                    {false, map[string]any{"url_template": "http://nas.example.org:8080/other/{z}/{x}/{y}.png?key={secret}"}, false, result{"", true, 1}},
		"other port":                    {false, map[string]any{"url_template": otherTemplate}, false, result{"secret_required_for_new_host", true, 0}},
		"other scheme":                  {false, map[string]any{"url_template": "https://nas.example.org:8080/{z}/{x}/{y}.png?key={secret}"}, false, result{"secret_required_for_new_host", true, 0}},
		"one more server":               {false, map[string]any{"url_template": "http://{switch:nas,b}.example.org:8080/{z}/{x}/{y}.png?key={secret}"}, false, result{"secret_required_for_new_host", true, 0}},
		"other server, header":          {true, map[string]any{"url_template": "http://b.example.org:8080/{z}/{x}/{y}.png"}, false, result{"secret_required_for_new_host", true, 0}},
		"other port, new key":           {false, map[string]any{"url_template": otherTemplate}, true, result{"", false, 1}},
		"new key":                       {false, map[string]any{}, true, result{"", false, 1}},
		"from address to header":        {false, map[string]any{"url_template": homeTemplate, "auth_header": "X-Api-Key"}, false, result{"", true, 1}},
		"address no longer needs a key": {false, map[string]any{"url_template": homeTemplate}, false, result{"", false, 1}},
		"other header":                  {true, map[string]any{"auth_header": "X-Other"}, false, result{"", true, 1}},
		"no header":                     {true, map[string]any{"auth_header": nil}, false, result{"", false, 0}},
		"key deleted":                   {true, map[string]any{"auth_secret": nil}, false, result{"secret_missing", false, 0}},
		"key deleted, switched off":     {true, map[string]any{"auth_secret": nil, "enabled": false}, false, result{"", false, 0}},
		"browser":                       {true, map[string]any{"url_template": testTemplate, "proxy_through_backend": false}, false, result{"", false, 1}},
		"browser, key in the address":   {false, map[string]any{"url_template": testTemplate + "?key={secret}", "proxy_through_backend": false}, false, result{"secret_requires_proxy", false, 0}},
		"browser, new key":              {true, map[string]any{"url_template": testTemplate, "proxy_through_backend": false}, true, result{"secret_requires_proxy", false, 0}},
		"renamed":                       {true, map[string]any{"name": "Renamed"}, false, result{"", true, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.newKey {
				withKey(t, tc.values, "new")
			}
			addresses := &addressRecorder{}
			patch, err := PrepareMapLayerPatch(OwnMapLayer, tc.values, func() (MapLayerFields, error) { return keyLayer(tc.header), nil }, addresses)
			if err != nil {
				t.Fatal(err)
			}
			layer := keyLayer(tc.header)
			err = patch.Apply(&layer)
			kept := layer.Secret.IsSet() && *layer.Secret.Encrypted == "stored"
			if got := (result{fieldErrorCode(err), kept, len(addresses.checked)}); got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
			if err != nil {
				return
			}
			if layer.Secret.IsSet() != (tc.newKey || tc.want.kept) || !layer.ProxyThroughBackend && layer.AuthHeader != nil {
				t.Errorf("stored %+v", layer)
			}
			if tc.newKey && !slices.Equal(layer.Secret.Origins, layer.origins()) {
				t.Errorf("new key for %q, address %q", layer.Secret.Origins, *layer.URLTemplate)
			}
		})
	}
}

// Two updates that are fine on their own: one enters a key for the address it
// saw, the other changes the address. Whatever comes first, the key does not go
// to a server it was not entered for.
func TestMapLayerPatch_SecretAndAddressAtTheSameTime(t *testing.T) {
	stored := func() (MapLayerFields, error) { return keyLayer(false), nil }
	prepare := func(values map[string]any) *MapLayerPatch {
		t.Helper()
		patch, err := PrepareMapLayerPatch(OwnMapLayer, values, stored, &addressRecorder{})
		if err != nil {
			t.Fatal(err)
		}
		return patch
	}
	entersKey := prepare(withKey(t, map[string]any{}, "for the old server"))
	changesServer := prepare(withKey(t, map[string]any{"url_template": "http://b.example.org/{z}/{x}/{y}?key={secret}"}, "for the new server"))
	for name, order := range map[string][2]*MapLayerPatch{
		"key first":    {entersKey, changesServer},
		"server first": {changesServer, entersKey},
	} {
		layer, _ := stored()
		if err := order[0].Apply(&layer); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		before := layer
		if err := order[1].Apply(&layer); !errors.Is(err, ErrMapLayerChanged) || !reflect.DeepEqual(layer, before) {
			t.Errorf("%s: got %v, layer %+v", name, err, layer)
		}
	}
}

// A layer from before {secret} had a meaning: loading it through Skadia needs the key.
func TestMapLayerPatch_ProxyWithoutSecret(t *testing.T) {
	stored := func() (MapLayerFields, error) {
		f := rasterFields()
		f.URLTemplate = new(testTemplate + "?key={secret}")
		return f, nil
	}
	patch, err := PrepareMapLayerPatch(OwnMapLayer, map[string]any{"proxy_through_backend": true}, stored, &addressRecorder{})
	if err != nil {
		t.Fatal(err)
	}
	layer, _ := stored()
	if got := fieldErrorCode(patch.Apply(&layer)); got != MapLayerSecretMissing {
		t.Errorf("code %q", got)
	}
}

func TestValidAuthHeader(t *testing.T) {
	for _, name := range []string{"Authorization", "X-Api-Key", "X-Auth-Token", "X-Client-Id", "apikey", "x_token", strings.Repeat("k", 64)} {
		if !validAuthHeader(&name) {
			t.Errorf("%q refused", name)
		}
	}
	for _, name := range []string{
		"", "Host", "host", "COOKIE", "Content-Length", "Connection", "Transfer-Encoding", "Upgrade", "TE", "Trailer", "Proxy-Authorization",
		"User-Agent", "Accept", "Accept-Encoding", "Referer", "Range", "If-None-Match", "X-Forwarded-For", "Sec-Fetch-Mode",
		"X-Real-IP", "True-Client-IP", "X-Client-IP", "Remote-User", "Remote_User", "X-Remote-User", "X-Auth-Request-User", "X-WebAuth-User",
		"X-Original-URL", "X-Rewrite-URL", "X-HTTP-Method", "X-HTTP-Method-Override", "X-Method-Override",
		"Proxy", "X-Forwarded", "X_Forwarded_For", "X_HTTP_METHOD_OVERRIDE", "Content_Length", "Transfer_Encoding",
		"X Key", "X-Key:", "X-Key\r\nHost", "Schlüssel", strings.Repeat("k", 65),
	} {
		if validAuthHeader(&name) {
			t.Errorf("%q accepted", name)
		}
	}
}

func TestTileURL_Secret(t *testing.T) {
	const secret = "a/b?c&d=%2F #+é"
	for template, want := range map[string]string{
		"https://tiles.example.org/{secret}/{z}/{x}/{y}.png":     "https://tiles.example.org/a%2Fb%3Fc%26d%3D%252F%20%23%2B%C3%A9/3/4/2.png",
		"https://tiles.example.org/{z}/{x}/{y}.png?key={secret}": "https://tiles.example.org/3/4/2.png?key=a%2Fb%3Fc%26d%3D%252F%20%23%2B%C3%A9",
	} {
		address, server, err := TileURL(template, TileCoordinate{Z: 3, X: 4, Y: 2}, 256, secret)
		if err != nil || address.String() != want || server.Host != "tiles.example.org" {
			t.Errorf("got %v from %v, %v; want %s", address, server, err, want)
		}
	}
}
