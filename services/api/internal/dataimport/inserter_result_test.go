package dataimport

import (
	"io/fs"
	"slices"
	"testing"
)

// The notes are shown to the user, so they must not name paths of the server.
func TestWarnFailureNotesOnlyAFixedReason(t *testing.T) {
	var result ImportResult
	result.warnFailure("Phase 0 file 1 (ride.fit)", &fs.PathError{Op: "mkdir", Path: "/srv/library/1", Err: fs.ErrPermission})
	if want := []string{"Phase 0 file 1 (ride.fit): permission denied"}; !slices.Equal(result.Warnings, want) {
		t.Errorf("warnings = %q, want %q", result.Warnings, want)
	}
}
