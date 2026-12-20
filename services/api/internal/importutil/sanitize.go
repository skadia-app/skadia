package importutil

import (
	"path/filepath"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

// SafeErrorReason classifies an error for logs and import history.
func SafeErrorReason(err error) string {
	return importdiag.SafeErrorReason(err)
}

// FileFormatFromName returns a normalized lowercase file extension without a
// leading dot (e.g. "fit", "gpx", "tcx", "jpg") or "unknown" when none is
// recognized. It never returns the file stem or directory path.
func FileFormatFromName(name string) string {
	lower := strings.ToLower(filepath.Base(strings.ReplaceAll(name, "\\", "/")))
	lower = strings.TrimSuffix(lower, ".gz")
	ext := strings.TrimPrefix(filepath.Ext(lower), ".")
	return importdiag.FileFormat(ext)
}

// LogReason is SafeErrorReason plus the database's error code, for logs only.
func LogReason(err error) string {
	return importdiag.LogReason(err)
}
