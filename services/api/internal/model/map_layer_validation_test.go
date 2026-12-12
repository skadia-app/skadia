package model_test

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestValidateURLTemplate_Valid(t *testing.T) {
	cases := []string{
		"https://tile.openstreetmap.org/{z}/{x}/{y}.png",
		"https://{switch:a,b,c}.tile.example.org/{z}/{x}/{y}.png",
		"https://localhost.example.org/{z}/{x}/{y}", // hostname, not IP literal
		"https://server.arcgisonline.com/ArcGIS/rest/services/World_Imagery/MapServer/tile/{z}/{y}/{x}",
	}
	for _, tpl := range cases {
		if err := model.ValidateURLTemplate(tpl, false); err != nil {
			t.Errorf("expected valid, got error %q for %s", err, tpl)
		}
	}
}

func TestValidateURLTemplate_Invalid(t *testing.T) {
	cases := map[string]string{
		"missing-z":     "https://tile.example.org/{x}/{y}.png",
		"missing-x":     "https://tile.example.org/{z}/{y}.png",
		"missing-y":     "https://tile.example.org/{z}/{x}.png",
		"bad-scheme":    "ftp://tile.example.org/{z}/{x}/{y}.png",
		"data-scheme":   "data:image/png;base64,{z}{x}{y}",
		"unknown-ph":    "https://tile.example.org/{z}/{x}/{y}/{quadkey}",
		"switch-format": "https://{switch:!}.tile.example.org/{z}/{x}/{y}",
		"too-long":      "https://" + strings.Repeat("x", 2050) + "/{z}/{x}/{y}",
	}
	for name, tpl := range cases {
		if err := model.ValidateURLTemplate(tpl, false); err == nil {
			t.Errorf("expected error for %s, got nil", name)
		}
	}
}

// The browser loads layers directly and the page policy allows only https
// servers, so a plain http layer would stay empty: it is rejected at save.
func TestValidateLayerURLs_RejectPlainHTTP(t *testing.T) {
	for _, block := range []bool{false, true} {
		err := model.ValidateURLTemplate("http://tiles.example.org/{z}/{x}/{y}.png", block)
		if !errors.Is(err, model.ErrHTTPSRequired) {
			t.Errorf("url_template http (block=%v): got %v, want ErrHTTPSRequired", block, err)
		}
		err = model.ValidateURLTemplate("HTTP://{switch:a,b}.tiles.example.org/{z}/{x}/{y}.png", block)
		if !errors.Is(err, model.ErrHTTPSRequired) {
			t.Errorf("url_template upper-case HTTP (block=%v): got %v, want ErrHTTPSRequired", block, err)
		}
		err = model.ValidateStyleURL("http://tiles.example.org/styles/basic.json", block)
		if !errors.Is(err, model.ErrHTTPSRequired) {
			t.Errorf("style_url http (block=%v): got %v, want ErrHTTPSRequired", block, err)
		}
	}
	if err := model.ValidateStyleURL("/api/v1/tiles/style.json", true); err != nil {
		t.Errorf("same-origin style path must stay valid: %v", err)
	}
}

// A layer stored before https was required may send its plain http address
// back unchanged; the syntax, scheme and host-literal checks still apply.
func TestValidateStoredLayerURLs_KeepOtherChecks(t *testing.T) {
	if err := model.ValidateStoredURLTemplate("http://203.0.113.10/{z}/{x}/{y}.png"); err != nil {
		t.Errorf("stored http url_template: %v", err)
	}
	if err := model.ValidateStoredStyleURL("http://203.0.113.10/styles/basic.json"); err != nil {
		t.Errorf("stored http style_url: %v", err)
	}
	for _, tpl := range []string{
		"http://127.0.0.1/{z}/{x}/{y}.png",
		"http://localhost/{z}/{x}/{y}.png",
		"http://[fd00::1]/{z}/{x}/{y}.png",
		"http://203.0.113.10/{z}/{x}.png",
		"ftp://203.0.113.10/{z}/{x}/{y}.png",
	} {
		if err := model.ValidateStoredURLTemplate(tpl); err == nil {
			t.Errorf("stored url_template %s: expected error", tpl)
		}
	}
	for _, style := range []string{
		"http://127.0.0.1/style.json",
		"http://postgres/style.json",
		"ftp://203.0.113.10/style.json",
		"http:///style.json",
	} {
		if err := model.ValidateStoredStyleURL(style); err == nil {
			t.Errorf("stored style_url %s: expected error", style)
		}
	}
}

// The stored-address check does not resolve the host, so a host that no
// longer resolves (".invalid" never does, RFC 2606) still passes.
func TestValidateStoredLayerURLs_NoLookup(t *testing.T) {
	if err := model.ValidateStoredURLTemplate("http://tiles.example.invalid/{z}/{x}/{y}.png"); err != nil {
		t.Errorf("stored url_template with unresolvable host: %v", err)
	}
	if err := model.ValidateStoredStyleURL("http://tiles.example.invalid/style.json"); err != nil {
		t.Errorf("stored style_url with unresolvable host: %v", err)
	}
	// The full validators still resolve and fail closed, with a fixed message
	// that does not name the resolver.
	err := model.ValidateStyleURL("https://tiles.example.invalid/style.json", true)
	if !errors.Is(err, model.ErrHostResolutionFailed) {
		t.Errorf("ValidateStyleURL with unresolvable host: got %v, want ErrHostResolutionFailed", err)
	} else if err.Error() != model.ErrHostResolutionFailed.Error() {
		t.Errorf("resolution error message = %q, want the fixed text", err.Error())
	}
}

func TestValidateURLTemplate_PrivateIPBlocked(t *testing.T) {
	cases := []string{
		"https://10.0.0.1/{z}/{x}/{y}",
		"https://172.16.0.1/{z}/{x}/{y}",
		"https://192.168.1.1/{z}/{x}/{y}",
		"https://127.0.0.1/{z}/{x}/{y}",
		"https://169.254.0.1/{z}/{x}/{y}",
		"https://[::1]/{z}/{x}/{y}",
		"https://[fc00::1]/{z}/{x}/{y}",
	}
	for _, tpl := range cases {
		if err := model.ValidateURLTemplate(tpl, true); err == nil {
			t.Errorf("expected private-IP block for %s, got nil", tpl)
		}
		// Parameter contract: blockPrivateIPs=false skips the SSRF check
		// (reserved for tests / dry-run paths only — admin AND user handler
		// paths both pass true now).
		if err := model.ValidateURLTemplate(tpl, false); err != nil {
			t.Errorf("blockPrivateIPs=false should skip block for %s: %v", tpl, err)
		}
	}
}

func TestValidateURLTemplate_SwitchPlaceholder(t *testing.T) {
	// Valid switch placeholders.
	valid := []string{
		"https://{switch:a,b,c}.example.org/{z}/{x}/{y}",
		"https://{switch:tile1,tile2}.example.org/{z}/{x}/{y}",
	}
	for _, tpl := range valid {
		if err := model.ValidateURLTemplate(tpl, false); err != nil {
			t.Errorf("expected valid switch placeholder in %s, got %v", tpl, err)
		}
	}

	// Invalid switch: empty or special chars.
	invalid := []string{
		"https://{switch:}.example.org/{z}/{x}/{y}",
		"https://{switch:a,b!}.example.org/{z}/{x}/{y}",
	}
	for _, tpl := range invalid {
		if err := model.ValidateURLTemplate(tpl, false); err == nil {
			t.Errorf("expected error for invalid switch placeholder in %s, got nil", tpl)
		}
	}
}

func TestValidateStyleURL(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		cases := []string{
			"/api/v1/tiles/style.json",
			"https://demotiles.example.org/style.json",
			"https://tiles.example.com/styles/v1/style.json?key=abc",
		}
		for _, s := range cases {
			if err := model.ValidateStyleURL(s, false); err != nil {
				t.Errorf("expected valid for %q, got %v", s, err)
			}
		}
	})

	t.Run("rejects empty", func(t *testing.T) {
		if err := model.ValidateStyleURL("", false); err == nil {
			t.Error("expected error for empty style_url")
		}
	})

	t.Run("rejects too long", func(t *testing.T) {
		long := "https://example.com/" + strings.Repeat("x", 2050)
		err := model.ValidateStyleURL(long, false)
		if err == nil || !strings.Contains(err.Error(), "too long") {
			t.Errorf("expected too-long error, got %v", err)
		}
	})

	t.Run("rejects bad scheme", func(t *testing.T) {
		if err := model.ValidateStyleURL("ftp://x.example.org/style.json", false); err == nil {
			t.Error("expected error for ftp scheme")
		}
	})

	t.Run("rejects relative non-/api/v1/", func(t *testing.T) {
		if err := model.ValidateStyleURL("/etc/passwd", false); err == nil {
			t.Error("expected error for non-/api/v1/ relative path")
		}
	})

	t.Run("blocks private IP when flag set", func(t *testing.T) {
		if err := model.ValidateStyleURL("https://10.0.0.1/style.json", true); err == nil {
			t.Error("expected private-IP block")
		}
		// Parameter contract: blockPrivateIPs=false skips the SSRF check.
		// Both admin and user handler paths now pass true; this exercises the
		// bypass for tests / dry-run callers.
		if err := model.ValidateStyleURL("https://10.0.0.1/style.json", false); err != nil {
			t.Errorf("blockPrivateIPs=false should allow IP literal: %v", err)
		}
	})
}

// TestValidateURLTemplate_LocalhostHostname verifies the hostname-blocklist
// short-circuit: even when DNS would lie, "localhost" by name must be rejected
// when blockPrivateIPs=true.
func TestValidateURLTemplate_LocalhostHostname(t *testing.T) {
	cases := []string{
		"https://localhost/{z}/{x}/{y}",
		"https://LOCALHOST/{z}/{x}/{y}", // case-insensitive
		"https://localhost.localdomain/{z}/{x}/{y}",
		"https://postgres/{z}/{x}/{y}",
		"https://api/{z}/{x}/{y}",
		"https://garage/{z}/{x}/{y}",
	}
	for _, tpl := range cases {
		if err := model.ValidateURLTemplate(tpl, true); err == nil {
			t.Errorf("expected hostname block for %s, got nil", tpl)
		}
		// Parameter contract: blockPrivateIPs=false bypasses the hostname
		// blocklist. Both admin and user handler paths now pass true; this
		// branch only exercises the bypass for tests / dry-run callers.
		if err := model.ValidateURLTemplate(tpl, false); err != nil {
			t.Errorf("blockPrivateIPs=false should skip block for %s: %v", tpl, err)
		}
	}
}

// TestValidateURLTemplate_HostnameResolvesPrivate verifies DNS-based SSRF
// blocking: a hostname whose A record points into a private range must be
// rejected. We use the public 127.0.0.1.nip.io wildcard DNS service which
// resolves to 127.0.0.1. If DNS is unavailable the test will fail open with
// a generic resolution error — accept either as a pass to avoid flakiness in
// sandboxed CI environments without network access.
func TestValidateURLTemplate_HostnameResolvesPrivate(t *testing.T) {
	tpl := "https://127.0.0.1.nip.io/{z}/{x}/{y}"
	err := model.ValidateURLTemplate(tpl, true)
	if err == nil {
		t.Fatalf("expected DNS-resolves-to-private block, got nil")
	}
	// Either the private-IP sentinel (DNS worked) or a resolution-failed wrap
	// (no DNS in test env) is acceptable here.
	if !errors.Is(err, model.ErrPrivateIPBlocked) &&
		!errors.Is(err, model.ErrHostResolutionFailed) {
		t.Errorf("unexpected error: %v", err)
	}
}

// TestValidateStyleURL_LocalhostHostname mirrors the URL-template hostname
// block for the style_url validator.
func TestValidateStyleURL_LocalhostHostname(t *testing.T) {
	cases := []string{
		"https://localhost/style.json",
		"https://postgres/style.json",
	}
	for _, s := range cases {
		if err := model.ValidateStyleURL(s, true); err == nil {
			t.Errorf("expected hostname block for %s, got nil", s)
		}
		if err := model.ValidateStyleURL(s, false); err != nil {
			t.Errorf("blockPrivateIPs=false should skip block for %s: %v", s, err)
		}
	}
}

// TestValidateMapLayer_TrimsLeadingWhitespace verifies that a URL pasted with
// surrounding whitespace is accepted (net/url would otherwise emit "first path
// segment in URL cannot contain colon").
func TestValidateMapLayer_TrimsLeadingWhitespace(t *testing.T) {
	cases := []string{
		" https://tile.openstreetmap.org/{z}/{x}/{y}.png",
		"  https://tile.openstreetmap.org/{z}/{x}/{y}.png  ",
		"\thttps://tile.openstreetmap.org/{z}/{x}/{y}.png",
	}
	for _, tpl := range cases {
		if err := model.ValidateURLTemplate(tpl, false); err != nil {
			t.Errorf("expected valid after TrimSpace for %q, got %v", tpl, err)
		}
	}
}

// TestValidateStyleURL_TrimsLeadingWhitespace mirrors the URL-template trim test
// for the style_url validator.
func TestValidateStyleURL_TrimsLeadingWhitespace(t *testing.T) {
	cases := []string{
		" https://demotiles.example.org/style.json",
		"  https://demotiles.example.org/style.json  ",
		"\thttps://demotiles.example.org/style.json",
	}
	for _, s := range cases {
		if err := model.ValidateStyleURL(s, false); err != nil {
			t.Errorf("expected valid after TrimSpace for %q, got %v", s, err)
		}
	}
}

func TestSanitizeAttribution(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		badTerms []string
		goodTerm string
	}{
		{
			name:     "legitimate link preserved",
			input:    `&copy; <a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a>`,
			badTerms: nil,
			goodTerm: "OpenStreetMap",
		},
		{
			name:     "script stripped",
			input:    `<script>alert(1)</script>OSM`,
			badTerms: []string{"<script"},
			goodTerm: "",
		},
		{
			name:     "javascript href stripped",
			input:    `<a href="javascript:alert(1)">x</a>`,
			badTerms: []string{"javascript:"},
			goodTerm: "",
		},
		{
			name:     "img onerror stripped",
			input:    `<img src=x onerror=alert(1)>`,
			badTerms: []string{"onerror"},
			goodTerm: "",
		},
		{
			name:     "svg onload stripped",
			input:    `<svg/onload=alert(1)>`,
			badTerms: []string{"onload"},
			goodTerm: "",
		},
		{
			name:     "plain text passes through",
			input:    `OpenStreetMap contributors`,
			badTerms: []string{"<script", "javascript:", "onerror", "onload"},
			goodTerm: "OpenStreetMap",
		},
		{
			// bluemonday's AllowURLSchemes("http","https") must reject schemeless
			// href values like "example" (relative URLs). The link text may survive
			// but the <a> element (or at least the href) must be stripped.
			name:     "schemeless href stripped",
			input:    `<a href="example">text</a>`,
			badTerms: []string{`href="example"`},
			goodTerm: "",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got := model.SanitizeAttribution(tc.input)
			for _, bad := range tc.badTerms {
				if strings.Contains(got, bad) {
					t.Errorf("XSS vector not stripped: found %q in output %q", bad, got)
				}
			}
			if tc.goodTerm != "" && !strings.Contains(got, tc.goodTerm) {
				t.Errorf("legitimate content lost: expected %q in output %q", tc.goodTerm, got)
			}
		})
	}
}

// Every entry point checks the host the way browsers read it: other IPv4
// notations, a trailing dot and names below localhost are blocked before
// any lookup, as are hosts browsers reject.
func TestLayerURLHostsReadLikeBrowsers(t *testing.T) {
	noLookup := func(ctx context.Context, host string) ([]net.IPAddr, error) {
		t.Errorf("unexpected lookup of %s", host)
		return nil, errors.New("no lookup expected")
	}
	blocked := map[string]error{
		"127.1":           model.ErrPrivateIPBlocked,
		"2130706433":      model.ErrPrivateIPBlocked,
		"0x7f000001":      model.ErrPrivateIPBlocked,
		"0177.0.0.1":      model.ErrPrivateIPBlocked,
		"192.168.1":       model.ErrPrivateIPBlocked,
		"10.1":            model.ErrPrivateIPBlocked,
		"127.0.0.1.":      model.ErrPrivateIPBlocked,
		"[::ffff:7f00:1]": model.ErrPrivateIPBlocked,
		"１２７．０．０．１":       model.ErrPrivateIPBlocked,
		"localhost.":      model.ErrBlockedHostname,
		"LOCALHOST":       model.ErrBlockedHostname,
		"tiles.localhost": model.ErrBlockedHostname,
		"postgres.":       model.ErrBlockedHostname,
		"1.2.3.4.5":       model.ErrInvalidHost,
		"256.1.1.1":       model.ErrInvalidHost,
	}
	for host, want := range blocked {
		tpl := "https://" + host + "/{z}/{x}/{y}.png"
		style := "https://" + host + "/style.json"
		checker := model.NewLayerAddressChecker(context.Background(), noLookup)
		for entry, err := range map[string]error{
			"ValidateURLTemplate":       model.ValidateURLTemplate(tpl, true),
			"ValidateStoredURLTemplate": model.ValidateStoredURLTemplate(tpl),
			"checker.URLTemplate":       checker.URLTemplate(tpl),
			"ValidateStyleURL":          model.ValidateStyleURL(style, true),
			"ValidateStoredStyleURL":    model.ValidateStoredStyleURL(style),
			"checker.StyleURL":          checker.StyleURL(style),
		} {
			if !errors.Is(err, want) {
				t.Errorf("%s(%s): got %v, want %v", entry, host, err, want)
			}
		}
	}

	// A missing host (browsers would take it from the path) and a
	// percent-encoded host are rejected.
	for _, tpl := range []string{
		"https:///127.0.0.1/{z}/{x}/{y}.png",
		"https:127.0.0.1/{z}/{x}/{y}.png",
		"https://%31%32%37.1/{z}/{x}/{y}.png",
	} {
		if err := model.ValidateStoredURLTemplate(tpl); err == nil {
			t.Errorf("%s: expected an error", tpl)
		}
	}
	for _, style := range []string{"https:///127.0.0.1/style.json", "https://:443/style.json"} {
		if err := model.ValidateStoredStyleURL(style); err == nil {
			t.Errorf("%s: expected an error", style)
		}
	}

	// Public addresses in other notations and names with a trailing dot pass
	// the checks that need no lookup.
	for _, host := range []string{"0xcb00710a", "203.0.113.10.", "tiles.example.org."} {
		if err := model.ValidateStoredURLTemplate("https://" + host + "/{z}/{x}/{y}.png"); err != nil {
			t.Errorf("%s: %v", host, err)
		}
	}
}
