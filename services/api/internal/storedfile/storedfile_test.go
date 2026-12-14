package storedfile

import (
	"mime"
	"net/http"
	"strings"
	"testing"
)

func TestServePolicy(t *testing.T) {
	cases := []struct {
		stored     string
		wantType   string
		wantInline bool
	}{
		{"application/pdf", "application/pdf", true},
		{"image/png", "image/png", true},
		{"IMAGE/JPEG", "image/jpeg", true},
		{"image/jpeg; charset=binary", "image/jpeg", true},
		{"image/webp", "image/webp", true},
		{"image/gif", "image/gif", true},
		{"image/tiff", "image/tiff", true},
		{"image/bmp", "image/bmp", true},
		{"image/heic", "image/heic", true},
		{"image/avif", "image/avif", true},
		{"video/mp4", "video/mp4", true},
		{"video/quicktime", "video/quicktime", true},
		{"video/webm", "video/webm", true},
		{"text/html", "application/octet-stream", false},
		{"text/html; charset=utf-8", "application/octet-stream", false},
		{"image/svg+xml", "application/octet-stream", false},
		{"text/javascript", "application/octet-stream", false},
		{"application/javascript", "application/octet-stream", false},
		{"application/xhtml+xml", "application/octet-stream", false},
		{"text/xml", "application/octet-stream", false},
		{"application/xml", "application/octet-stream", false},
		{"text/plain", "application/octet-stream", false},
		{"application/octet-stream", "application/octet-stream", false},
		{"", "application/octet-stream", false},
		{"not a media type", "application/octet-stream", false},
		{"image/png\r\nX-Evil: 1", "application/octet-stream", false},
	}
	for _, tc := range cases {
		gotType, gotInline := ServePolicy(tc.stored)
		if gotType != tc.wantType || gotInline != tc.wantInline {
			t.Errorf("ServePolicy(%q) = (%q, %v), want (%q, %v)", tc.stored, gotType, gotInline, tc.wantType, tc.wantInline)
		}
	}
}

func TestDocumentContentTypesAreServedInline(t *testing.T) {
	for _, ct := range DocumentContentTypes() {
		if served, inline := ServePolicy(ct); !inline || served != ct {
			t.Errorf("document type %q served as (%q, inline=%v), want itself inline", ct, served, inline)
		}
	}
}

func TestIsDocumentContentType(t *testing.T) {
	for _, ct := range []string{"application/pdf", "image/jpeg", "image/png", "image/webp", "image/gif", "image/tiff", "image/bmp"} {
		if !IsDocumentContentType(ct) {
			t.Errorf("IsDocumentContentType(%q) = false, want true", ct)
		}
	}
	for _, ct := range []string{"text/html", "image/svg+xml", "video/mp4", "image/heic", "application/octet-stream", ""} {
		if IsDocumentContentType(ct) {
			t.Errorf("IsDocumentContentType(%q) = true, want false", ct)
		}
	}
}

func TestClassifyDocument(t *testing.T) {
	pdf := []byte("%PDF-1.7\n1 0 obj\n")
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	html := []byte("<!DOCTYPE html><html><script>alert(1)</script></html>")
	cases := []struct {
		name     string
		declared string
		data     []byte
		want     string
	}{
		{"pdf bytes win over declared", "text/html", pdf, "application/pdf"},
		{"pdf with leading whitespace", "", append([]byte("  \n"), pdf...), "application/pdf"},
		{"image bytes win over declared", "application/pdf", png, "image/png"},
		{"declared kept for unrecognised bytes", "image/tiff", []byte("II*\x00\x08\x00\x00\x00"), "image/tiff"},
		{"declared html stays html", "text/html", html, "text/html"},
		{"no declared falls back to detection", "", html, "text/html"},
		{"declared type normalised", "Image/TIFF; x=1", []byte("II*\x00\x08\x00\x00\x00"), "image/tiff"},
		{"declared pdf normalised", "Application/PDF; charset=x", []byte("\x00\x01\x02binary"), "application/pdf"},
		{"unparseable declared type", "not a type", []byte("\x00\x01\x02binary"), "application/octet-stream"},
	}
	for _, tc := range cases {
		if got := ClassifyDocument(tc.declared, tc.data); got != tc.want {
			t.Errorf("%s: ClassifyDocument(%q) = %q, want %q", tc.name, tc.declared, got, tc.want)
		}
	}
}

func TestDocumentContentType(t *testing.T) {
	pdf := []byte("%PDF-1.7\n")
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	html := []byte("<!DOCTYPE html><html></html>")
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)
	cases := []struct {
		name     string
		recorded string
		data     []byte
		want     string
	}{
		{"html recorded and bytes", "text/html", html, "application/octet-stream"},
		{"svg recorded and bytes", "image/svg+xml", svg, "application/octet-stream"},
		{"javascript without bytes", "text/javascript", nil, "application/octet-stream"},
		{"html recorded over pdf bytes", "text/html", pdf, "application/pdf"},
		{"html recorded over png bytes", "text/html", png, "image/png"},
		{"pdf recorded and bytes", "application/pdf", pdf, "application/pdf"},
		{"pdf recorded without bytes", "application/pdf", nil, "application/pdf"},
		{"recorded type normalised", "Application/PDF; x=1", nil, "application/pdf"},
		{"empty without bytes", "", nil, "application/octet-stream"},
	}
	for _, tc := range cases {
		if got := DocumentContentType(tc.recorded, tc.data); got != tc.want {
			t.Errorf("%s: DocumentContentType(%q) = %q, want %q", tc.name, tc.recorded, got, tc.want)
		}
	}
}

func TestContentDisposition(t *testing.T) {
	cases := []struct {
		name        string
		disposition string
		filename    string
		wantName    string
	}{
		{"plain", "inline", "receipt.pdf", "receipt.pdf"},
		{"quotes", "attachment", `a"b".pdf`, `a"b".pdf`},
		{"backslash", "attachment", `a\b.pdf`, "b.pdf"},
		{"crlf stripped", "attachment", "evil\r\nX-Injected: 1.pdf", "evilX-Injected: 1.pdf"},
		{"nul and tab stripped", "inline", "na\x00me\t.pdf", "name.pdf"},
		{"umlauts", "inline", "Rechnung Fahrradgeschäft Größe.pdf", "Rechnung Fahrradgeschäft Größe.pdf"},
		{"path components dropped", "inline", "../../etc/passwd", "passwd"},
		{"bidi override stripped", "attachment", "invoice\u202efdp.exe", "invoicefdp.exe"},
		{"invalid utf8 dropped", "attachment", "bad\xffname.pdf", "badname.pdf"},
	}
	for _, tc := range cases {
		got := ContentDisposition(tc.disposition, tc.filename)
		if strings.ContainsAny(got, "\r\n\x00") {
			t.Errorf("%s: header contains control characters: %q", tc.name, got)
		}
		disp, params, err := mime.ParseMediaType(got)
		if err != nil {
			t.Errorf("%s: ContentDisposition(%q) = %q does not parse: %v", tc.name, tc.filename, got, err)
			continue
		}
		if disp != tc.disposition {
			t.Errorf("%s: disposition = %q, want %q", tc.name, disp, tc.disposition)
		}
		if params["filename"] != tc.wantName {
			t.Errorf("%s: filename = %q, want %q (header %q)", tc.name, params["filename"], tc.wantName, got)
		}
	}
}

func TestContentDispositionUsesExtendedNotationForNonASCII(t *testing.T) {
	got := ContentDisposition("inline", "Größe.pdf")
	if !strings.Contains(got, "filename*=utf-8''") {
		t.Fatalf("ContentDisposition non-ASCII = %q, want RFC 5987 filename*", got)
	}
}

func TestContentDispositionWithoutUsableName(t *testing.T) {
	for _, name := range []string{"", "   ", "\r\n", "dir/"} {
		if got := ContentDisposition("attachment", name); got != "attachment" {
			t.Errorf("ContentDisposition(%q) = %q, want bare disposition", name, got)
		}
	}
}

func TestSetServeHeaders(t *testing.T) {
	t.Run("allowlisted type inline", func(t *testing.T) {
		h := http.Header{}
		got := SetServeHeaders(h, "application/pdf", "manual.pdf")
		if got != "application/pdf" || h.Get("Content-Type") != "application/pdf" {
			t.Fatalf("Content-Type = %q (returned %q), want application/pdf", h.Get("Content-Type"), got)
		}
		if h.Get("Content-Disposition") != `inline; filename=manual.pdf` {
			t.Fatalf("Content-Disposition = %q", h.Get("Content-Disposition"))
		}
		assertSandboxHeaders(t, h)
	})
	t.Run("active type downloaded", func(t *testing.T) {
		h := http.Header{}
		// The middleware's page policy is replaced, not merged.
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'")
		got := SetServeHeaders(h, "image/svg+xml", "logo.svg")
		if got != "application/octet-stream" || h.Get("Content-Type") != "application/octet-stream" {
			t.Fatalf("Content-Type = %q (returned %q), want application/octet-stream", h.Get("Content-Type"), got)
		}
		if h.Get("Content-Disposition") != `attachment; filename=logo.svg` {
			t.Fatalf("Content-Disposition = %q", h.Get("Content-Disposition"))
		}
		assertSandboxHeaders(t, h)
	})
}

func assertSandboxHeaders(t *testing.T, h http.Header) {
	t.Helper()
	if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	csp := h.Values("Content-Security-Policy")
	if len(csp) != 1 {
		t.Fatalf("Content-Security-Policy values = %q, want exactly one", csp)
	}
	directives := map[string]bool{}
	for d := range strings.SplitSeq(csp[0], ";") {
		directives[strings.TrimSpace(d)] = true
	}
	for _, want := range []string{"sandbox", "default-src 'none'", "frame-ancestors 'none'"} {
		if !directives[want] {
			t.Errorf("Content-Security-Policy %q lacks %q", csp[0], want)
		}
	}
}
