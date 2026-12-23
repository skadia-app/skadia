package osm

import (
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
)

func putFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantVersion(t *testing.T, path string, want int) {
	t.Helper()
	if v, err := SegmentFileVersion(path); err != nil || v != want {
		t.Fatalf("%s: version %d, %v; want %d", path, v, err, want)
	}
}

func TestDownloadKeepsTheReplacedVersion(t *testing.T) {
	body := osmtest.SegmentBody(testLookupVersion, 4600, 'n')
	srv, client := segmentTestServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) })
	dir, old := t.TempDir(), testLookupVersion-1
	putFile(t, filepath.Join(dir, "E5_N45.rd5"), osmtest.SegmentBody(old, 300, 'o'))                // other version: kept
	putFile(t, filepath.Join(dir, "E10_N45.rd5"), osmtest.SegmentBody(testLookupVersion, 300, 'o')) // same version: not kept
	putFile(t, filepath.Join(dir, "E15_N45.rd5"), []byte("damaged"))                                // nothing to go back to
	out, err := DownloadSegments(t.Context(), []string{"E5_N45", "E10_N45", "E15_N45"}, dir,
		SegmentDownloadOptions{ProfilesDir: osmtest.ProfilesDir(t, testLookupVersion), BaseURL: srv.URL, Client: client, Replace: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range out {
		if o.Outcome != CellDownloaded {
			t.Fatalf("%+v", o)
		}
		wantVersion(t, filepath.Join(dir, o.Tile+".rd5"), testLookupVersion)
	}
	wantVersion(t, filepath.Join(SegmentRollbackDir(dir, old), "E5_N45.rd5"), old)
	kept, err := filepath.Glob(filepath.Join(dir, "rollback-*", "*"))
	if err != nil || len(kept) != 1 {
		t.Fatalf("kept %v, %v", kept, err)
	}
}

// When the old segment cannot be kept, it is not replaced.
func TestInstallSegmentFileNeedsTheRollbackCopy(t *testing.T) {
	dir := t.TempDir()
	out, tmp := filepath.Join(dir, "E5_N45.rd5"), filepath.Join(dir, "new")
	putFile(t, out, osmtest.SegmentBody(10, 300, 'o'))
	putFile(t, tmp, osmtest.SegmentBody(11, 300, 'n'))
	putFile(t, SegmentRollbackDir(dir, 10), nil) // a file where the directory belongs
	if err := installSegmentFile(t.Context(), tmp, out, stateOf(t, out)); err == nil {
		t.Fatal("replaced without a rollback copy")
	}
	wantVersion(t, out, 10)
}

// A present file that cannot be read may be fine: it is not replaced.
func TestInstallSegmentFileKeepsAFileItCannotRead(t *testing.T) {
	dir := t.TempDir()
	out, tmp := filepath.Join(dir, "E5_N45.rd5"), filepath.Join(dir, "new")
	putFile(t, tmp, osmtest.SegmentBody(11, 300, 'n'))
	if err := os.Symlink("E5_N45.rd5", out); err != nil { // opening it fails, also for root
		t.Fatal(err)
	}
	if err := installSegmentFile(t.Context(), tmp, out, stateOf(t, out)); err == nil {
		t.Fatal("replaced without a rollback copy")
	}
	if fi, err := os.Lstat(out); err != nil || fi.Mode().Type() != os.ModeSymlink {
		t.Fatalf("present file replaced: %v, %v", fi, err)
	}
}

// The downloader does not ask the server for a file it could not install.
func TestDownloadKeepsAFileItCannotRead(t *testing.T) {
	srv, client := segmentTestServer(t, func(http.ResponseWriter, *http.Request) { t.Error("requested") })
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "E5_N45.rd5"), 0o755); err != nil { // reading it fails, like an I/O error
		t.Fatal(err)
	}
	out, err := DownloadSegments(t.Context(), []string{"E5_N45"}, dir,
		SegmentDownloadOptions{ProfilesDir: osmtest.ProfilesDir(t, testLookupVersion), BaseURL: srv.URL, Client: client, Replace: true})
	if err != nil || out[0].Outcome != CellFailed || out[0].Err == nil {
		t.Fatalf("%+v, %v", out, err)
	}
}

func TestSetAsideSegment(t *testing.T) {
	dir := t.TempDir()
	first := osmtest.SegmentBody(10, 300, '1')
	kept := filepath.Join(SegmentRollbackDir(dir, 10), "W75_N0.rd5")
	putFile(t, kept, first)
	putFile(t, filepath.Join(dir, "W75_N0.rd5"), osmtest.SegmentBody(10, 300, '2'))
	putFile(t, filepath.Join(dir, "E75_N25.rd5"), []byte("damaged"))
	for _, tile := range []string{"W75_N0", "E75_N25", "E0_N0"} { // E0_N0 does not exist
		if moved, err := SetAsideSegment(t.Context(), dir, tile, 11); err != nil || moved != (tile != "E0_N0") {
			t.Fatalf("%s: moved %v, %v", tile, moved, err)
		}
		if _, err := os.Stat(filepath.Join(dir, tile+".rd5")); !os.IsNotExist(err) {
			t.Fatalf("%s still there: %v", tile, err)
		}
	}
	if got, err := os.ReadFile(kept); err != nil || !slices.Equal(got, first) {
		t.Fatalf("the file kept first was replaced: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "rollback-unknown", "E75_N25.rd5")); err != nil {
		t.Fatal(err)
	}
}

func TestCopyFile(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	putFile(t, src, []byte("content"))
	if err := copyFile(src, dst); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "content" {
		t.Fatalf("%q, %v", got, err)
	}
}

// The shell half of the naming scheme: every lookups.dat the install script
// replaces is kept, and RemoveRollback finds all of them.
func TestInstallScriptKeepsReplacedLookups(t *testing.T) {
	src, dst := osmtest.ProfilesDir(t, 11), osmtest.ProfilesDir(t, 10)
	lookups := filepath.Join(dst, LookupsFile)
	first, err := os.ReadFile(lookups)
	if err != nil {
		t.Fatal(err)
	}
	second := append(slices.Clone(first), "# edited\n"...)
	for _, content := range [][]byte{first, second, first} {
		putFile(t, lookups, content)
		script := filepath.Join("..", "..", "..", "..", "config", "brouter", "install-profiles.sh")
		if out, err := exec.Command("sh", script, src, dst).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if v, err := ReadLookupVersion(dst); err != nil || v != 11 {
			t.Fatalf("installed lookup version %d, %v", v, err)
		}
	}
	for name, want := range map[string][]byte{"lookups.dat.rollback-10": first, "lookups.dat.rollback-10.2": second} {
		if got, err := os.ReadFile(filepath.Join(dst, name)); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	if removed, err := RemoveRollback("", dst, time.Now().Add(time.Hour), nil); err != nil || !slices.Equal(removed, []string{"10"}) {
		t.Fatalf("removed %v, %v", removed, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dst, "*rollback*")); len(left) > 0 {
		t.Fatalf("left %v", left)
	}
}

func TestSetAsideSegmentLeavesUnreadableFiles(t *testing.T) {
	dir := t.TempDir()
	foreign := filepath.Join(dir, "E5_N45.backup.rd5")
	putFile(t, foreign, osmtest.SegmentBody(10, 300, 'o'))
	if moved, err := SetAsideSegment(t.Context(), dir, "E5_N45.backup", 11); err == nil || moved {
		t.Fatalf("a name that is no tile: moved %v, %v", moved, err)
	}
	wantVersion(t, foreign, 10)
	path := filepath.Join(dir, "E5_N45.rd5")
	if err := os.MkdirAll(path, 0o755); err != nil { // reading it fails, like an I/O error
		t.Fatal(err)
	}
	if _, err := SetAsideSegment(t.Context(), dir, "E5_N45", 11); err == nil {
		t.Fatal("no error")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	// Replaced by a readable one since the check.
	putFile(t, filepath.Join(dir, "E10_N45.rd5"), osmtest.SegmentBody(11, 300, 'n'))
	if moved, err := SetAsideSegment(t.Context(), dir, "E10_N45", 11); err != nil || moved {
		t.Fatalf("readable segment: moved %v, %v", moved, err)
	}
	wantVersion(t, filepath.Join(dir, "E10_N45.rd5"), 11)
	link := filepath.Join(dir, "E15_N45.rd5")
	if err := os.Symlink("nowhere", link); err != nil {
		t.Fatal(err)
	}
	if moved, err := SetAsideSegment(t.Context(), dir, "E15_N45", 11); err != nil || !moved {
		t.Fatalf("dangling link: moved %v, %v", moved, err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("dangling link left: %v", err)
	}
}

// Two downloads of the same tile at once leave a whole file the router, which
// runs as another user, can read. The first one installs its file; the
// second finds the segment changed and keeps that file.
func TestDownloadSameSegmentTwiceAtOnce(t *testing.T) {
	body := osmtest.SegmentBody(testLookupVersion, 1<<20, 'n')
	var both sync.WaitGroup
	both.Add(2)
	srv, client := segmentTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(body[:1<<19])
		w.(http.Flusher).Flush()
		both.Done()
		both.Wait()
		_, _ = w.Write(body[1<<19:])
	})
	dir := t.TempDir()
	profiles := osmtest.ProfilesDir(t, testLookupVersion)
	var wg sync.WaitGroup
	outcomes := make([]CellOutcome, 2)
	for i := range 2 {
		wg.Go(func() {
			out, err := DownloadSegments(t.Context(), []string{"E5_N45"}, dir,
				SegmentDownloadOptions{ProfilesDir: profiles, BaseURL: srv.URL, Client: client, Attempts: 1})
			if err != nil || out[0].Err != nil {
				t.Errorf("%+v, %v", out, err)
			}
			outcomes[i] = out[0].Outcome
		})
	}
	wg.Wait()
	slices.Sort(outcomes)
	if want := []CellOutcome{CellDownloaded, CellSkipped}; !slices.Equal(outcomes, want) {
		t.Fatalf("outcomes %v, want %v", outcomes, want)
	}
	path := filepath.Join(dir, "E5_N45.rd5")
	if got, err := os.ReadFile(path); err != nil || !slices.Equal(got, body) {
		t.Fatalf("damaged file: %d bytes, %v", len(got), err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v, %v", fi.Mode(), err)
	}
	noDownloadTemps(t, dir)
}

func TestRemoveRollback(t *testing.T) {
	segments, profiles := t.TempDir(), t.TempDir()
	now := time.Now()
	old, cutoff := now.Add(-40*24*time.Hour), now.Add(-30*24*time.Hour)
	put := func(path string, at time.Time) {
		putFile(t, path, []byte("x"))
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	putDir := func(name string, at time.Time) {
		put(filepath.Join(segments, name, "E5_N45.rd5"), old)
		if err := os.Chtimes(filepath.Join(segments, name), at, at); err != nil {
			t.Fatal(err)
		}
	}
	putDir("rollback-9", old)
	put(filepath.Join(profiles, "lookups.dat.rollback-9"), old)
	putDir("rollback-10", now) // a segment was replaced lately: the lookup file stays, too
	put(filepath.Join(profiles, "lookups.dat.rollback-10"), old)
	putDir("rollback-mine", old) // not a name of the scheme
	put(filepath.Join(profiles, "lookups.dat"), old)
	put(filepath.Join(segments, "E5_N45.rd5"), old)

	removed, err := RemoveRollback(segments, profiles, cutoff, nil)
	if err != nil || !slices.Equal(removed, []string{"9"}) {
		t.Fatalf("removed %v, %v", removed, err)
	}
	for path, want := range map[string]bool{
		filepath.Join(segments, "rollback-9"):              false,
		filepath.Join(profiles, "lookups.dat.rollback-9"):  false,
		filepath.Join(segments, "rollback-10"):             true,
		filepath.Join(profiles, "lookups.dat.rollback-10"): true,
		filepath.Join(segments, "rollback-mine"):           true,
		filepath.Join(profiles, "lookups.dat"):             true,
		filepath.Join(segments, "E5_N45.rd5"):              true,
	} {
		if _, err := os.Stat(path); (err == nil) != want {
			t.Errorf("%s: exists = %v, want %v", path, err == nil, want)
		}
	}
	if _, err := RemoveRollback(filepath.Join(segments, "missing"), "", cutoff, nil); err != nil {
		t.Errorf("missing directory: %v", err)
	}
}

// A directory of the user may have a name of the scheme: only tiles are
// and their unfinished copies are deleted. The segments of keep stay, and with
// them the lookup tables; deleting the others does not extend their time.
func TestRemoveRollbackKeepsOtherFiles(t *testing.T) {
	segments, profiles := t.TempDir(), t.TempDir()
	after := time.Now().Add(-time.Hour)
	added := after.Add(-time.Hour).Truncate(time.Second)
	in := func(name string) string { return filepath.Join(segments, "rollback-10", name) }
	for _, name := range []string{"E5_N45.rd5", "E10_N45.rd5", "E5_N45.backup.rd5", "notes.txt", "sub/E15_N45.rd5", "E10_N45.rd5.123.tmp"} {
		putFile(t, in(name), []byte("x"))
	}
	lookups := filepath.Join(profiles, "lookups.dat.rollback-10")
	putFile(t, lookups, []byte("x"))
	putFile(t, filepath.Join(profiles, "lookups.dat.rollback-9", "x"), []byte("x"))
	putFile(t, filepath.Join(segments, "rollback-9.2", "E5_N45.rd5"), []byte("x"))
	putFile(t, filepath.Join(segments, "rollback-8"), []byte("x"))
	for _, path := range []string{lookups, in("")} {
		if err := os.Chtimes(path, added, added); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want ...string) {
		t.Helper()
		var got []string
		for _, dir := range []string{segments, profiles} {
			if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					rel, _ := filepath.Rel(dir, path)
					got = append(got, rel)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		slices.Sort(got)
		want = append(want, "rollback-10/E5_N45.backup.rd5", "rollback-10/notes.txt", "rollback-10/sub/E15_N45.rd5",
			"rollback-8", "rollback-9.2/E5_N45.rd5", "lookups.dat.rollback-9/x")
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("left %v, want %v", got, want)
		}
	}
	removed, err := RemoveRollback(segments, profiles, after, []string{"E10_N45"})
	if err != nil || !slices.Equal(removed, []string{"10"}) {
		t.Fatalf("removed %v, %v", removed, err)
	}
	check("rollback-10/E10_N45.rd5", "lookups.dat.rollback-10")
	if fi, err := os.Stat(in("")); err != nil || !fi.ModTime().Equal(added) {
		t.Fatalf("time of the directory: %v, %v; want %v", fi.ModTime(), err, added)
	}
	if removed, err := RemoveRollback(segments, profiles, after, nil); err != nil || !slices.Equal(removed, []string{"10"}) {
		t.Fatalf("removed %v, %v", removed, err)
	}
	check()
	if removed, err := RemoveRollback(segments, profiles, after, nil); err != nil || len(removed) != 0 {
		t.Fatalf("nothing left to delete: removed %v, %v", removed, err)
	}
}
