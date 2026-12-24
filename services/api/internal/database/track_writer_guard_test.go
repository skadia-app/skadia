package database

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// activityTrackWriters are the files that may write activity_tracks. The
// writes in track_window.go start with beginTrackWriteTx, which limits the
// track to the part of the recording the activity shows.
var activityTrackWriters = map[string]int{
	"internal/database/track_window.go":    2, // from points, from stream points
	"internal/database/activity_tracks.go": 1, // removal
	"internal/database/privacy_db.go":      1, // the privacy mask of the stored geometry
}

var activityTrackWriteRe = regexp.MustCompile(`(?i)\b(insert\s+into|update|delete\s+from|truncate(\s+table)?|copy)\s+(only\s+)?(public\.)?"?activity_tracks\b`)

func TestEveryActivityTrackWriterFollowsTheEditWindow(t *testing.T) {
	root := "../.."
	got := map[string]int{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if slices.Contains([]string{"testdata", "node_modules", "migrate"}, d.Name()) || isTestOnlyDir(root, path) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if n := len(activityTrackWriteRe.FindAllIndex(src, -1)); n > 0 {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			got[filepath.ToSlash(rel)] = n
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for file, n := range got {
		if activityTrackWriters[file] != n {
			t.Errorf("%s writes activity_tracks %d times, want %d: write tracks through beginTrackWriteTx", file, n, activityTrackWriters[file])
		}
	}
	for file := range activityTrackWriters {
		if got[file] == 0 {
			t.Errorf("%s no longer writes activity_tracks", file)
		}
	}
}
