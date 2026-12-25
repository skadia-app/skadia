package mapproxy

import (
	"net/http"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestCacheControl(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ name, cacheControl, expires, want string }{
		{"nothing stated", "", "", "private, max-age=3600"},
		{"other directives only", "public", "", "private, max-age=3600"},
		{"max-age", "public, Max-Age=600, s-maxage=5", "", "private, max-age=600"},
		{"at most a day", "max-age=31536000", "", "private, max-age=86400"},
		{"zero", "max-age=0", "", "private, max-age=0"},
		{"unreadable max-age", "max-age=x", "", "private, max-age=3600"},
		{"no-store", "max-age=600, no-store", "", "private, no-store"},
		{"no-cache", "no-cache", "", "private, no-cache"},
		{"Expires", "", "Sun, 01 Mar 2026 12:10:00 GMT", "private, max-age=600"},
		{"expired", "", "Sun, 01 Mar 2026 11:00:00 GMT", "private, max-age=0"},
		{"Expires without a date", "", "0", "private, max-age=0"},
		{"max-age before Expires", "max-age=60", "Sun, 01 Mar 2026 12:10:00 GMT", "private, max-age=60"},
	} {
		header := http.Header{}
		if tc.cacheControl != "" {
			header.Set("Cache-Control", tc.cacheControl)
		}
		if tc.expires != "" {
			header.Set("Expires", tc.expires)
		}
		if got := cacheControl(header, now).String(); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestCacheControl_Age(t *testing.T) {
	for age, want := range map[string]string{
		"590": "private, max-age=10", "900": "private, max-age=0", "-5": "private, max-age=600", "x": "private, max-age=600",
	} {
		header := http.Header{"Cache-Control": {"max-age=600"}, "Age": {age}}
		if got := cacheControl(header, time.Now()).String(); got != want {
			t.Errorf("Age %s: got %q, want %q", age, got, want)
		}
	}
}

func TestVersion(t *testing.T) {
	p := New(Config{Secret: []byte("a")})
	layer := layerAt("https://tiles.example.org/{z}/{x}/{y}.png")
	version := p.Version(model.InstanceMapLayer, 1, layer)
	if len(version) != 16 || version != New(Config{Secret: []byte("a")}).Version(model.InstanceMapLayer, 1, layer) {
		t.Errorf("version %q differs between processes", version)
	}
	if version == New(Config{Secret: []byte("b")}).Version(model.InstanceMapLayer, 1, layer) {
		t.Error("version does not depend on the secret")
	}

	if version == p.Version(model.InstanceMapLayer, 2, layer) || version == p.Version(model.OwnMapLayer, 1, layer) {
		t.Error("another layer with the same address has the same version")
	}

	layer.Name, layer.DefaultOpacity, layer.SortOrder = "Renamed", 50, 7
	if p.Version(model.InstanceMapLayer, 1, layer) != version {
		t.Error("a new name or opacity changes the version")
	}
	for name, edit := range map[string]func(*model.MapLayerFields){
		"address":   func(f *model.MapLayerFields) { f.URLTemplate = new("https://tiles.example.org/{z}/{x}/{-y}.png") },
		"tile size": func(f *model.MapLayerFields) { f.TileSize = 512 },
		"min zoom":  func(f *model.MapLayerFields) { f.MinZoom = new(int16(4)) },
		"max zoom":  func(f *model.MapLayerFields) { f.MaxZoom = new(int16(4)) },
		"header":    func(f *model.MapLayerFields) { f.AuthHeader = new("X-Api-Key") },
		"key":       func(f *model.MapLayerFields) { f.Secret.Encrypted = new("other") },
		"area":      func(f *model.MapLayerFields) { f.BoundsNorth = new(48.0) },
	} {
		changed := *layer
		edit(&changed)
		if p.Version(model.InstanceMapLayer, 1, &changed) == version {
			t.Errorf("%s: version unchanged", name)
		}
	}
}
