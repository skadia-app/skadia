// Package storedfile holds the content-type policy for files users store
// (gear and component documents, photos, videos, other uploads): which types a
// document upload accepts, and how any stored file is served back.
//
// The stored content type is treated as data from the upload, a remote
// service or an imported archive. Only the listed passive types (PDF, raster
// images, the stored photo and video formats) are served inline with their
// own type; every other type is sent as an application/octet-stream
// download. Responses carry X-Content-Type-Options: nosniff and a restrictive
// per-response Content-Security-Policy.
package storedfile

import (
	"bytes"
	"mime"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// OctetStream is the content type for files that are not served inline.
const OctetStream = "application/octet-stream"

// ServeCSP is the Content-Security-Policy for stored-file responses. It
// replaces the page policy: a stored file loads nothing, runs no script and,
// when opened directly, is placed in a unique opaque origin.
//
// Because of the sandbox directive, Chromium-based browsers do not render a
// PDF response opened directly in a tab. The web interface fetches stored
// files as blobs and shows them from blob URLs, which this policy does not
// govern.
const ServeCSP = "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; sandbox"

// documentContentTypes is the set a gear or component document upload
// accepts: PDF plus the raster image formats.
var documentContentTypes = map[string]bool{
	"image/jpeg":      true,
	"image/png":       true,
	"image/webp":      true,
	"image/gif":       true,
	"image/tiff":      true,
	"image/bmp":       true,
	"application/pdf": true,
}

// mediaContentTypes are the further passive types the photo and video
// pipelines store: formats recognised by file extension (HEIC/HEIF, JXL,
// AVIF, common video containers) and the video types the byte sniffer
// reports. None of them can carry script a browser executes.
var mediaContentTypes = map[string]bool{
	"image/heic":       true,
	"image/heif":       true,
	"image/jxl":        true,
	"image/avif":       true,
	"video/mp4":        true,
	"video/webm":       true,
	"video/quicktime":  true,
	"video/x-msvideo":  true,
	"video/avi":        true,
	"video/x-matroska": true,
}

// DocumentContentTypes returns the content types a document upload accepts,
// sorted.
func DocumentContentTypes() []string {
	out := make([]string, 0, len(documentContentTypes))
	for ct := range documentContentTypes {
		out = append(out, ct)
	}
	slices.Sort(out)
	return out
}

// IsDocumentContentType reports whether ct is accepted for a document upload.
func IsDocumentContentType(ct string) bool {
	return documentContentTypes[normalize(ct)]
}

// IsPDF reports whether the bytes are those of a PDF. White space may come first.
func IsPDF(data []byte) bool {
	return bytes.HasPrefix(bytes.TrimLeftFunc(data, unicode.IsSpace), []byte("%PDF-"))
}

// ClassifyDocument returns the normalised content type (lower case, without
// parameters) of an uploaded document. The bytes decide when they are a PDF
// or an image; otherwise the declared type is kept (some formats, such as
// TIFF, are not recognised from the bytes), and without one the detected
// type is used. A type that does not parse becomes application/octet-stream.
// The result still has to pass IsDocumentContentType.
func ClassifyDocument(declared string, data []byte) string {
	detected := http.DetectContentType(data)
	ct := detected
	switch {
	case IsPDF(data):
		ct = "application/pdf"
	case strings.HasPrefix(detected, "image/"):
	case declared != "":
		ct = declared
	}
	if n := normalize(ct); n != "" {
		return n
	}
	return OctetStream
}

// DocumentContentType classifies a document whose type was recorded
// elsewhere (for example in an imported archive) with ClassifyDocument and
// returns the normalised type when the upload would accept it, otherwise
// application/octet-stream. data holds the leading bytes of the file, or nil
// when they are not available; then only the recorded type is checked.
func DocumentContentType(recorded string, data []byte) string {
	ct := normalize(ClassifyDocument(recorded, data))
	if documentContentTypes[ct] {
		return ct
	}
	return OctetStream
}

// ServePolicy returns the content type to send for a stored file and whether
// it may be shown inline. Allowlisted types keep their (normalised) type and
// are inline; every other type becomes application/octet-stream and is sent
// as an attachment.
func ServePolicy(storedContentType string) (contentType string, inline bool) {
	ct := normalize(storedContentType)
	if documentContentTypes[ct] || mediaContentTypes[ct] {
		return ct, true
	}
	return OctetStream, false
}

// SetServeHeaders sets Content-Type, Content-Disposition,
// X-Content-Type-Options and Content-Security-Policy for serving a stored
// file and returns the content type it set. Callers set caching headers
// themselves.
func SetServeHeaders(h http.Header, storedContentType, filename string) string {
	ct, inline := ServePolicy(storedContentType)
	disposition := "attachment"
	if inline {
		disposition = "inline"
	}
	h.Set("Content-Type", ct)
	h.Set("Content-Disposition", ContentDisposition(disposition, filename))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", ServeCSP)
	return ct
}

// ContentDisposition builds a Content-Disposition value with the filename
// parameter encoded per RFC 2231/5987 where needed (mime.FormatMediaType).
// Directory parts, control characters, bidirectional overrides and invalid
// UTF-8 are removed from the name first; without a usable name the bare
// disposition is returned.
func ContentDisposition(disposition, filename string) string {
	name := cleanFilename(filename)
	if name == "" {
		return disposition
	}
	if v := mime.FormatMediaType(disposition, map[string]string{"filename": name}); v != "" {
		return v
	}
	return disposition
}

func cleanFilename(name string) string {
	if !utf8.ValidString(name) {
		name = strings.ToValidUTF8(name, "")
	}
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || isBidiControl(r) {
			return -1
		}
		return r
	}, name)
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	return strings.TrimSpace(name)
}

// isBidiControl reports the explicit directional formatting characters,
// which can make a file name display with a different extension.
func isBidiControl(r rune) bool {
	switch {
	case r == '‎' || r == '‏' || r == '؜':
		return true
	case r >= '‪' && r <= '‮':
		return true
	case r >= '⁦' && r <= '⁩':
		return true
	}
	return false
}

// normalize returns the lower-case media type without parameters, or "" when
// ct does not parse.
func normalize(ct string) string {
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return ""
	}
	return mediaType
}
