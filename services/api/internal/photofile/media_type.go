// Package photofile reads what the file of a photo or video says about itself.
package photofile

import (
	"net/http"
	"path/filepath"
	"strings"
)

const unknownMediaType = "application/octet-stream"

// DetectMediaType returns the MIME type of a photo or video. The content
// decides; the extension of filename only counts for content that says
// nothing, as with HEIC, AVIF and some videos, and for an empty file. named
// reports that the type comes from the extension alone.
func DetectMediaType(data []byte, filename string) (contentType string, named bool) {
	if len(data) > 0 {
		contentType = http.DetectContentType(data) // reads at most 512 bytes
		if contentType != unknownMediaType && contentType != "application/zip" {
			return contentType, false
		}
	}
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".jpg", ".jpeg":
		return "image/jpeg", true
	case ".png":
		return "image/png", true
	case ".webp":
		return "image/webp", true
	case ".heic", ".heif":
		return "image/heic", true
	case ".jxl":
		return "image/jxl", true
	case ".avif":
		return "image/avif", true
	case ".mp4", ".m4v":
		return "video/mp4", true
	case ".mov":
		return "video/quicktime", true
	case ".avi":
		return "video/x-msvideo", true
	case ".mkv":
		return "video/x-matroska", true
	case ".webm":
		return "video/webm", true
	}
	return unknownMediaType, false
}
