package model_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// tileTemplateCases are shared with frontend/src/lib/tileTemplate.test.ts, so
// both sides accept and reject the same addresses with the same codes.
type tileTemplateCases struct {
	Valid []struct {
		Name     string `json:"name"`
		Template string `json:"template"`
		Tiles    []struct {
			Z   int    `json:"z"`
			X   int    `json:"x"`
			Y   int    `json:"y"`
			URL string `json:"url"`
		} `json:"tiles"`
	} `json:"valid"`
	Invalid []struct {
		Name     string `json:"name"`
		Template string `json:"template"`
		Code     string `json:"code"`
	} `json:"invalid"`
	// Proxied are addresses the Skadia server loads; Code is empty for valid ones.
	Proxied []struct {
		Name     string `json:"name"`
		Template string `json:"template"`
		Code     string `json:"code"`
	} `json:"proxied"`
}

func readTileTemplateCases(t *testing.T) tileTemplateCases {
	t.Helper()
	raw, err := os.ReadFile("testdata/tile_templates.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases tileTemplateCases
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases.Valid) == 0 || len(cases.Invalid) == 0 || len(cases.Proxied) == 0 {
		t.Fatal("no cases read")
	}
	return cases
}

func tileTemplateCode(err error) string {
	if form, ok := errors.AsType[*model.TileTemplateError](err); ok {
		return form.Code
	}
	if errors.Is(err, model.ErrHTTPSRequired) {
		return "https_required"
	}
	return "invalid_url"
}

func TestValidateURLTemplate_SharedCases(t *testing.T) {
	cases := readTileTemplateCases(t)
	for _, tc := range cases.Valid {
		t.Run(tc.Name, func(t *testing.T) {
			if err := model.ValidateURLTemplate(t.Context(), tc.Template, false); err != nil {
				t.Errorf("%s: %v", tc.Template, err)
			}
		})
	}
	for _, tc := range cases.Invalid {
		t.Run(tc.Name, func(t *testing.T) {
			err := model.ValidateURLTemplate(t.Context(), tc.Template, false)
			if err == nil {
				t.Fatalf("%s: accepted, want %s", tc.Template, tc.Code)
			}
			if code := tileTemplateCode(err); code != tc.Code {
				t.Errorf("%s: code %s (%v), want %s", tc.Template, code, err, tc.Code)
			}
		})
	}
}

// An address is refused for the same reason when it is saved and when a tile is
// loaded.
func TestProxiedURLTemplate_SharedCases(t *testing.T) {
	address := model.NewLayerAddress{Context: t.Context(), ProxyTarget: func(context.Context, model.TileServer) error { return nil }}
	for _, tc := range readTileTemplateCases(t).Proxied {
		_, _, loading := model.TileURL(tc.Template, model.TileCoordinate{Z: 1}, 256, "key")
		for when, err := range map[string]error{"saving": address.ProxiedURLTemplate(tc.Template), "loading": loading} {
			if code := tileTemplateCode(err); err == nil && tc.Code != "" || err != nil && code != tc.Code {
				t.Errorf("%s, %s: got %v, want code %q", tc.Name, when, err, tc.Code)
			}
		}
	}
}

// The Skadia server asks for the same address as the browser.
func TestTileURL_SharedCases(t *testing.T) {
	filled := 0
	for _, tc := range readTileTemplateCases(t).Valid {
		for _, tile := range tc.Tiles {
			filled++
			got, server, err := model.TileURL(tc.Template, model.TileCoordinate{Z: tile.Z, X: tile.X, Y: tile.Y}, 256, "")
			if err != nil {
				t.Errorf("%s: %v", tc.Name, err)
				continue
			}
			// Browsers do not send the fragment either.
			want, _, _ := strings.Cut(tile.URL, "#")
			if got.String() != want || server.Host != got.Hostname() {
				t.Errorf("%s: got %s from %s, want %s", tc.Name, got, server, want)
			}
		}
	}
	if filled == 0 {
		t.Fatal("no tiles read")
	}
}

func TestTileURL(t *testing.T) {
	tile := model.TileCoordinate{Z: 3, X: 4, Y: 2}
	for _, tc := range []struct{ name, template, url, server string }{
		{"plain http", "http://nas.example.org:8080/{z}/{x}/{y}.png", "http://nas.example.org:8080/3/4/2.png", "http://nas.example.org:8080"},
		{"default port", "HTTPS://Tiles.Example.org:443/{z}/{x}/{y}.png", "https://tiles.example.org/3/4/2.png", "https://tiles.example.org:443"},
		{"trailing dot", "https://tiles.example.org./{z}/{x}/{y}.png", "https://tiles.example.org/3/4/2.png", "https://tiles.example.org:443"},
		{"IPv6 address", "http://[FD12::5]:80/{z}/{x}/{y}.png", "http://[fd12::5]/3/4/2.png", "http://[fd12::5]:80"},
		{"short IPv4 address", "http://10.5/{z}/{x}/{y}.png", "http://10.0.0.5/3/4/2.png", "http://10.0.0.5:80"},
		{"umlauts", "https://bücher.example/ä b/{z}/{x}/{y}?q=ü \"{ratio}|'#part", "https://xn--bcher-kva.example/%C3%A4%20b/3/4/2?q=%C3%BC%20%22|%27", "https://xn--bcher-kva.example:443"},
		{"escaped slash", "https://tiles.example.org/a%2Fb/ü/{z}/{x}/{y}", "https://tiles.example.org/a%2Fb/%C3%BC/3/4/2", "https://tiles.example.org:443"},
		{"map extent of a larger image", "https://maps.example.org/wms?BBOX={bbox-epsg-3857}&WIDTH={width}",
			"https://maps.example.org/wms?BBOX=0,5009377.085697312,5009377.085697312,10018754.17139462&WIDTH=512", "https://maps.example.org:443"},
	} {
		got, server, err := model.TileURL(tc.template, tile, 512, "")
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if got.String() != tc.url || server.String() != tc.server {
			t.Errorf("%s: got %s from %s, want %s from %s", tc.name, got, server, tc.url, tc.server)
		}
	}
	// Older forms are not loaded by the server: the check did not see every host.
	for _, template := range []string{
		"https://{x}.example.org/{z}/{y}.png", "https://user:hunter2@tiles.example.org/{z}/{x}/{y}.png",
		"https://tiles.example.org/{z}/{x}/{y}.png?{other}", "file:///{z}/{x}/{y}",
	} {
		if got, _, err := model.TileURL(template, tile, 256, ""); err == nil {
			t.Errorf("%s: filled as %s", template, got)
		}
	}
}

func TestNewLayerAddress_ProxiedURLTemplate(t *testing.T) {
	var asked []string
	address := model.NewLayerAddress{Context: t.Context(), ProxyTarget: func(_ context.Context, server model.TileServer) error {
		asked = append(asked, server.String())
		if server.Host == "b.example.org" {
			return model.ErrProxyTargetNotAllowed
		}
		return nil
	}}
	if err := address.ProxiedURLTemplate("http://a.example.org:8080/{z}/{x}/{y}.png"); err != nil {
		t.Error(err)
	}
	if err := address.ProxiedURLTemplate("http://{switch:a,b}.example.org/{z}/{x}/{y}.png"); !errors.Is(err, model.ErrProxyTargetNotAllowed) {
		t.Errorf("second server not allowed: got %v", err)
	}
	if want := []string{"http://a.example.org:8080", "http://a.example.org:80", "http://b.example.org:80"}; !slices.Equal(asked, want) {
		t.Errorf("asked about %v, want %v", asked, want)
	}
	if code := tileTemplateCode(address.ProxiedURLTemplate("http://a.example.org/{z}/{x}.png")); code != model.TileTemplateAddressMissing {
		t.Errorf("wrong form: code %s", code)
	}
	address.ProxyTarget = nil
	if err := address.ProxiedURLTemplate("https://a.example.org/{z}/{x}/{y}.png"); !errors.Is(err, model.ErrProxyTargetNotAllowed) {
		t.Errorf("no proxy: got %v", err)
	}
}

// The length counts characters, like the limit of the database column.
func TestValidateURLTemplate_LengthInCharacters(t *testing.T) {
	address := "https://tiles.example.org/{z}/{x}/{y}.png?name="
	fits := address + strings.Repeat("ü", 2048-len(address))
	if err := model.ValidateURLTemplate(t.Context(), "  "+fits+"  ", false); err != nil {
		t.Errorf("2048 characters: %v", err)
	}
	if code := tileTemplateCode(model.ValidateURLTemplate(t.Context(), fits+"ü", false)); code != model.TileTemplateTooLong {
		t.Errorf("2049 characters: code %s", code)
	}
}

// Error texts reach API responses and import reports.
func TestValidateLayerAddress_ErrorsDoNotRepeatTheAddress(t *testing.T) {
	for _, tpl := range []string{
		"https://user:hunter2@tiles.example.org/{z}/{x}/{y}.png",
		"https://user:hunter2@tiles.example.org:port/{z}/{x}/{y}.png",
		"https://tiles.example.org:hunter2/{z}/{x}/{y}.png",
		"https://tiles.example.org/{z}/{x}/{y}.png?key={hunter2}",
		"https://tiles.example.org/{z}/{x}/{y}.png?key={switch:hunter2!}",
		"https://tiles.example.org/{z}/{x}/{y}.png?key=hunter2%zz",
		"https://maps.example.org/wms?key=hunter2&crs=hunter2&bbox={bbox-epsg-3857}",
		"hunter2/{z}/{x}/{y}.png",
	} {
		for name, err := range map[string]error{
			"new":      model.ValidateURLTemplate(t.Context(), tpl, false),
			"imported": model.NewLayerAddressChecker(context.Background(), nil).URLTemplate(tpl),
		} {
			if err == nil || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("%s %s: got %v", name, tpl, err)
			}
		}
	}
	for _, style := range []string{"https://user:hunter2@tiles.example.org:port/style.json", "/api/v1/hunter2%zz"} {
		if err := model.ValidateStyleURL(t.Context(), style, false); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: got %v", style, err)
		}
	}
}

func TestValidateURLTemplate_TooLong(t *testing.T) {
	err := model.ValidateURLTemplate(t.Context(), "https://tiles.example.org/"+strings.Repeat("a", 2048)+"/{z}/{x}/{y}.png", false)
	if code := tileTemplateCode(err); code != model.TileTemplateTooLong {
		t.Errorf("code %s (%v)", code, err)
	}
}

// Every server of a {switch:...} is checked.
func TestTileTemplate_ChecksEveryServer(t *testing.T) {
	var asked []string
	lookup := func(_ context.Context, host string) ([]net.IPAddr, error) {
		asked = append(asked, host)
		switch {
		case strings.HasPrefix(host, "inside."):
			return []net.IPAddr{{IP: net.ParseIP("10.0.0.8")}}, nil
		case strings.HasPrefix(host, "gone."):
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		return []net.IPAddr{{IP: net.ParseIP("203.0.113.8")}}, nil
	}
	check := func(tpl string) error {
		return model.NewLayerAddressChecker(context.Background(), lookup).URLTemplate(tpl)
	}

	if err := check("https://{switch:a,b}.example.org/{z}/{x}/{y}.png"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.example.org", "b.example.org"}; !slices.Equal(asked, want) {
		t.Errorf("looked up %v, want %v", asked, want)
	}
	if err := check("https://{switch:a,inside}.example.org/{z}/{x}/{y}.png"); !errors.Is(err, model.ErrPrivateIPBlocked) {
		t.Errorf("second server on a private address: got %v", err)
	}
	// A blocked server decides, also behind one that cannot be resolved, which
	// an import would only report.
	if err := check("https://{switch:gone,inside}.example.org/{z}/{x}/{y}.png"); !errors.Is(err, model.ErrPrivateIPBlocked) {
		t.Errorf("private address behind an unknown server: got %v", err)
	}
	if err := check("https://{switch:gone,a}.example.org/{z}/{x}/{y}.png"); !errors.Is(err, model.ErrHostResolutionFailed) {
		t.Errorf("unknown server before a public one: got %v", err)
	}
	if err := model.ValidateURLTemplate(t.Context(), "https://{switch:postgres,localhost}/{z}/{x}/{y}.png", true); !errors.Is(err, model.ErrBlockedHostname) {
		t.Errorf("blocked server names: got %v", err)
	}
}

// Addresses that were valid before the current form was required can still be
// imported, but not be entered anew.
func TestTileTemplate_OlderForm(t *testing.T) {
	lookup := func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("203.0.113.8")}}, nil
	}
	imported := func(tpl string) error {
		return model.NewLayerAddressChecker(context.Background(), lookup).URLTemplate(tpl)
	}
	for _, tpl := range []string{
		"https://{switch:a,b}.example.org/{switch:c,d}/{z}/{x}/{y}.png",
		"https://t{x}.example.org/{z}/{x}/{y}.png",
	} {
		if err := model.ValidateURLTemplate(t.Context(), tpl, false); err == nil {
			t.Errorf("new %s: accepted", tpl)
		}
		if err := imported(tpl); err != nil {
			t.Errorf("imported %s: %v", tpl, err)
		}
	}

	// The first server list is checked server by server in this form too.
	lookup = func(_ context.Context, host string) ([]net.IPAddr, error) {
		if host == "inside.example.org" {
			return []net.IPAddr{{IP: net.ParseIP("10.0.0.8")}}, nil
		}
		return []net.IPAddr{{IP: net.ParseIP("203.0.113.8")}}, nil
	}
	for tpl, want := range map[string]error{
		"https://{switch:a,inside}.example.org/{z}/{x}/{y}.png?x=100%":   model.ErrPrivateIPBlocked,
		"https://{switch:a,inside}.example.org/{switch:c,d}/{z}/{x}/{y}": model.ErrPrivateIPBlocked,
		"https://{switch:a,localhost}/{z}/{x}/{y}.png?x=%":               model.ErrBlockedHostname,
		"https://{switch:2130706433}/{z}/{x}/{y}.png?x=%":                model.ErrPrivateIPBlocked,
		"https://10.0.0.{switch:1,256}/{z}/{x}/{y}.png":                  model.ErrPrivateIPBlocked,
	} {
		if err := imported(tpl); !errors.Is(err, want) {
			t.Errorf("imported %s: got %v, want %v", tpl, err, want)
		}
	}

	// Credentials are never imported, whatever else the address contains.
	for _, tpl := range []string{
		"https://user:secret@tiles.example.org/{z}/{x}/{y}.png",
		"https://user:secret@{switch:a,b}.example.org/{switch:c,d}/{z}/{x}/{y}.png",
	} {
		if code := tileTemplateCode(imported(tpl)); code != model.TileTemplateCredentials {
			t.Errorf("imported address with credentials: code %s", code)
		}
	}

	// An address that fits neither form reports what is wrong with the current one.
	if code := tileTemplateCode(imported("https://{s}.example.org/{z}/{x}/{y}.png")); code != model.TileTemplateUnsupportedPlaceholder {
		t.Errorf("imported unknown placeholder: code %s", code)
	}
	if err := imported("http://{switch:a,b}.example.org/{switch:c,d}/{z}/{x}/{y}.png"); err == nil {
		t.Error("imported plain http address of the older form: accepted")
	}
}
