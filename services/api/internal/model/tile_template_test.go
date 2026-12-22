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
	} `json:"valid"`
	Invalid []struct {
		Name     string `json:"name"`
		Template string `json:"template"`
		Code     string `json:"code"`
	} `json:"invalid"`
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
	if len(cases.Valid) == 0 || len(cases.Invalid) == 0 {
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
			if err := model.ValidateURLTemplate(tc.Template, false); err != nil {
				t.Errorf("%s: %v", tc.Template, err)
			}
			if err := model.ValidateStoredURLTemplate(tc.Template); err != nil {
				t.Errorf("stored %s: %v", tc.Template, err)
			}
		})
	}
	for _, tc := range cases.Invalid {
		t.Run(tc.Name, func(t *testing.T) {
			err := model.ValidateURLTemplate(tc.Template, false)
			if err == nil {
				t.Fatalf("%s: accepted, want %s", tc.Template, tc.Code)
			}
			if code := tileTemplateCode(err); code != tc.Code {
				t.Errorf("%s: code %s (%v), want %s", tc.Template, code, err, tc.Code)
			}
		})
	}
}

// The length counts characters, like the limit of the database column.
func TestValidateURLTemplate_LengthInCharacters(t *testing.T) {
	address := "https://tiles.example.org/{z}/{x}/{y}.png?name="
	fits := address + strings.Repeat("ü", 2048-len(address))
	if err := model.ValidateURLTemplate("  "+fits+"  ", false); err != nil {
		t.Errorf("2048 characters: %v", err)
	}
	if code := tileTemplateCode(model.ValidateURLTemplate(fits+"ü", false)); code != model.TileTemplateTooLong {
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
			"new":      model.ValidateURLTemplate(tpl, false),
			"imported": model.NewLayerAddressChecker(context.Background(), nil).URLTemplate(tpl),
		} {
			if err == nil || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("%s %s: got %v", name, tpl, err)
			}
		}
	}
	for _, style := range []string{"https://user:hunter2@tiles.example.org:port/style.json", "/api/v1/hunter2%zz"} {
		if err := model.ValidateStyleURL(style, false); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: got %v", style, err)
		}
	}
}

func TestValidateURLTemplate_TooLong(t *testing.T) {
	err := model.ValidateURLTemplate("https://tiles.example.org/"+strings.Repeat("a", 2048)+"/{z}/{x}/{y}.png", false)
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
	if err := model.ValidateURLTemplate("https://{switch:postgres,localhost}/{z}/{x}/{y}.png", true); !errors.Is(err, model.ErrBlockedHostname) {
		t.Errorf("blocked server names: got %v", err)
	}
}

// Addresses that were valid before the current form was required stay valid
// for a stored layer and for an import, but not for a new address.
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
		if err := model.ValidateURLTemplate(tpl, false); err == nil {
			t.Errorf("new %s: accepted", tpl)
		}
		if err := model.ValidateStoredURLTemplate(tpl); err != nil {
			t.Errorf("stored %s: %v", tpl, err)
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
	if err := model.ValidateStoredURLTemplate("https://{switch:a,localhost}/{z}/{x}/{y}.png?x=%"); err == nil {
		t.Error("stored address with a blocked second server: accepted")
	}

	// Credentials: kept in a stored layer, never imported, whatever else the
	// address contains.
	for _, tpl := range []string{
		"https://user:secret@tiles.example.org/{z}/{x}/{y}.png",
		"https://user:secret@{switch:a,b}.example.org/{switch:c,d}/{z}/{x}/{y}.png",
	} {
		if err := model.ValidateStoredURLTemplate(tpl); err != nil {
			t.Errorf("stored address with credentials: %v", err)
		}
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
