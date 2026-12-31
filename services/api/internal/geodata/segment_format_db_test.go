package geodata

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// fmtEnv is a segment env with lookup version 11 whose downloads go through
// the real downloader to a server that offers segments of version served.
type fmtEnv struct {
	*segEnv
	served   int
	missing  map[string]bool // the server answers 404
	now      time.Time
	diskFull bool
	diskFree int64 // the space for new segments when set
	versions []int64
}

func newFmtEnv(t *testing.T, mode string) *fmtEnv {
	t.Helper()
	e := &fmtEnv{segEnv: newSegEnv(t, mode), served: 11, missing: map[string]bool{}, now: time.Now()}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e.missing[strings.TrimSuffix(filepath.Base(r.URL.Path), ".rd5")] {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(osmtest.SegmentBody(e.served, 4600, 'n'))
	}))
	t.Cleanup(srv.Close)
	client := httpfetch.New(httpfetch.Options{AllowedHosts: []string{httpfetch.HostOf(srv.URL)},
		TLSConfig: srv.Client().Transport.(*http.Transport).TLSClientConfig})
	e.download = func(tiles []string, o osm.SegmentDownloadOptions) []osm.SegmentOutcome {
		o.BaseURL, o.Client, o.RetryDelay = srv.URL, client, time.Millisecond
		out, err := osm.DownloadSegments(context.Background(), tiles, e.dirs.BRouter, o)
		if err != nil {
			t.Error(err)
		}
		return out
	}
	e.build = func(b osm.SegmentCellBuild) (osm.SegmentCellResult, error) {
		body := osmtest.SegmentBody(11, 5000, 'b')
		return osm.SegmentCellResult{Bytes: int64(len(body))}, os.WriteFile(filepath.Join(b.SegmentsDir, b.Cell+".rd5"), body, 0o644)
	}
	profiles := filepath.Join(e.dirs.BRouter, "profiles")
	if err := os.CopyFS(profiles, os.DirFS(osmtest.ProfilesDir(t, 11))); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *fmtEnv) formatter() *SegmentFormatter {
	return NewSegmentFormatter(SegmentFormatConfig{DB: e.h.tx, Steps: e.steps,
		Policy: func() Policy { return Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: e.mode} },
		CheckDisk: func(_ context.Context, need tasks.DiskNeed) tasks.DiskCheck {
			free := e.diskFree - int64(len(e.asked)+len(e.builds))*segmentTestBytes
			return tasks.DiskCheck{OK: !e.diskFull && (e.diskFree == 0 || need.Volumes[0].Persistent <= free)}
		},
		VersionChanged: func(_ context.Context, v int64) { e.versions = append(e.versions, v) },
		Now:            func() time.Time { return e.now }})
}

func (e *fmtEnv) runFormat() error {
	e.h.t.Helper()
	return e.formatter().Run(context.Background(), tasks.RunContext{
		JobID: e.h.newJob(SegmentFormatKey, "running", "", time.Time{}), UserID: tasks.SystemUserID})
}

func (e *fmtEnv) due() bool {
	e.h.t.Helper()
	ok, err := e.formatter().Due(context.Background())
	if err != nil {
		e.h.t.Fatal(err)
	}
	return ok
}

// segmentTestBytes is the size of the segments of putTile.
const segmentTestBytes = 3000

func (e *fmtEnv) putTile(cell string, version int) string {
	e.h.t.Helper()
	p := filepath.Join(e.dirs.BRouter, cell+".rd5")
	if err := os.WriteFile(p, osmtest.SegmentBody(version, segmentTestBytes, 'o'), 0o644); err != nil {
		e.h.t.Fatal(err)
	}
	return p
}

func (e *fmtEnv) wantTile(path string, version int) {
	e.h.t.Helper()
	if v, err := osm.SegmentFileVersion(path); err != nil || v != version {
		e.h.t.Fatalf("%s: version %d, %v; want %d", path, v, err, version)
	}
}

func (e *fmtEnv) segArea(id string, b BBox, fs ...Feature) Area {
	e.h.t.Helper()
	e.h.addArea(id, fs...)
	e.h.exec(`UPDATE geo_areas SET min_lon = $2, min_lat = $3, max_lon = $4, max_lat = $5, auto_update = false WHERE id = $1`,
		id, b.MinLon, b.MinLat, b.MaxLon, b.MaxLat)
	return e.h.area(id)
}

// Only the unreadable segments are replaced, once each although two areas
// share them, also for areas without automatic updates.
func TestSegmentFormat_ReplacesOnlyUnreadableSegments(t *testing.T) {
	e := newFmtEnv(t, BRouterModeDownload)
	e.segArea("sf-a", segBBox, FeatureRoutingBRouter)
	e.segArea("sf-b", segBBox, FeatureRoutingBRouter)
	v := segmentDownloadVersion(httpfetch.Validator{ETag: `"old"`})
	e.putSegment("E5_N45", ArtifactPresent, &v)
	e.putSegment("E10_N45", ArtifactPresent, &v)
	old := e.putTile("E5_N45", 10)
	current := e.putTile("E10_N45", 11)
	before, err := os.Stat(current)
	if err != nil {
		t.Fatal(err)
	}
	stray := e.putTile("W80_N0", 10)
	if !e.due() {
		t.Fatal("not due with unreadable segments")
	}
	if err := e.runFormat(); err != nil {
		t.Fatal(err)
	}
	if len(e.asked) != 1 || !slices.Equal(e.asked[0], []string{"E5_N45"}) {
		t.Fatalf("downloads %v", e.asked)
	}
	e.wantTile(old, 11)
	if after, err := os.Stat(current); err != nil || !os.SameFile(before, after) {
		t.Fatalf("the readable segment was replaced: %v", err)
	}
	if r := e.segRows()["E5_N45"]; r.State != ArtifactPresent || r.InputVersion == nil || *r.InputVersion == v {
		t.Fatalf("row %+v", r)
	}
	rollback := osm.SegmentRollbackDir(e.dirs.BRouter, 10)
	e.wantTile(filepath.Join(rollback, "E5_N45.rd5"), 10)
	e.wantTile(filepath.Join(rollback, "W80_N0.rd5"), 10)
	if !fileGone(t, stray) {
		t.Fatal("the segment outside every area is still in place")
	}
	if len(e.versions) != 1 {
		t.Fatalf("version bumps %v", e.versions)
	}
	if e.due() {
		t.Fatal("still due")
	}
	if err := e.runFormat(); err != nil || len(e.asked) != 1 || len(e.versions) != 1 {
		t.Fatalf("second run: %v, downloads %v, bumps %v", err, e.asked, e.versions)
	}
	if fileGone(t, rollback) {
		t.Fatal("rollback set deleted too early")
	}
	e.now = e.now.Add(31 * 24 * time.Hour)
	if err := e.runFormat(); err != nil || !fileGone(t, rollback) {
		t.Fatalf("rollback set kept after 31 days: %v", err)
	}
}

// What cannot be replaced stays in place, fails the run and keeps its rollback
// file and the lookup table, however old they are. The files of the other
// cells are deleted.
func TestSegmentFormat_FailureKeepsSegmentAndRollback(t *testing.T) {
	for name, prepare := range map[string]func(e *fmtEnv){
		"other format offered": func(e *fmtEnv) { e.served = 12 },
		"gone upstream":        func(e *fmtEnv) { e.missing["E10_N45"] = true },
		"disk full":            func(e *fmtEnv) { e.diskFull = true },
	} {
		t.Run(name, func(t *testing.T) {
			e := newFmtEnv(t, BRouterModeDownload)
			e.segArea("sf-fail", segBBox, FeatureRoutingBRouter)
			tile := e.putTile("E10_N45", 10)
			rollback := osm.SegmentRollbackDir(e.dirs.BRouter, 10)
			if err := os.MkdirAll(rollback, 0o755); err != nil {
				t.Fatal(err)
			}
			kept, other := filepath.Join(rollback, "E10_N45.rd5"), filepath.Join(rollback, "E5_N45.rd5")
			lookups := filepath.Join(e.dirs.BRouter, "profiles", osm.LookupsFile+".rollback-10")
			for _, p := range []string{kept, other, lookups} {
				if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			prepare(e)
			e.now = e.now.Add(60 * 24 * time.Hour)
			if err := e.runFormat(); err == nil {
				t.Fatal("run succeeded")
			}
			e.wantTile(tile, 10)
			if fileGone(t, kept) || fileGone(t, lookups) || !fileGone(t, other) {
				t.Fatalf("gone: segment of the unreadable cell %v, lookup table %v, segment of another cell %v",
					fileGone(t, kept), fileGone(t, lookups), fileGone(t, other))
			}
			if !e.due() {
				t.Fatal("no longer due")
			}
		})
	}
}

// Without space for all cells of an area, as many as fit are replaced.
func TestSegmentFormat_ReplacesWhatFitsOnTheDisk(t *testing.T) {
	e := newFmtEnv(t, BRouterModeDownload)
	e.segArea("sf-space", segBBox, FeatureRoutingBRouter)
	e.diskFree = segmentTestBytes
	tiles := []string{e.putTile("E5_N45", 10), e.putTile("E10_N45", 10)}
	replaced := func() (n int) {
		for _, p := range tiles {
			if v, err := osm.SegmentFileVersion(p); err != nil {
				t.Fatal(err)
			} else if v == 11 {
				n++
			}
		}
		return n
	}
	if err := e.runFormat(); err == nil || !strings.Contains(err.Error(), "not enough disk space to replace 1 segments") {
		t.Fatalf("err = %v", err)
	}
	if n := replaced(); n != 1 || len(e.versions) != 1 {
		t.Fatalf("%d segments replaced, bumps %v", n, e.versions)
	}
	e.diskFree = 0
	if err := e.runFormat(); err != nil || replaced() != 2 {
		t.Fatalf("with enough space: %v, %d segments replaced", err, replaced())
	}
}

// Files that only end in .rd5 are left alone. A damaged segment outside every
// area may still be on its way there: it is set aside later.
func TestSegmentFormat_LeavesForeignAndArrivingFiles(t *testing.T) {
	e := newFmtEnv(t, BRouterModeDownload)
	foreign := e.putTile("E5_N45.backup", 10)
	if e.due() {
		t.Fatal("due for a file that is no tile")
	}
	arriving := filepath.Join(e.dirs.BRouter, "W80_N0.rd5")
	if err := os.WriteFile(arriving, osmtest.SegmentBody(11, segmentTestBytes, 'h')[:1000], 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.runFormat(); err != nil || fileGone(t, arriving) || len(e.versions) != 0 {
		t.Fatalf("file being copied: %v, gone %v, bumps %v", err, fileGone(t, arriving), e.versions)
	}
	e.now = e.now.Add(2 * time.Hour)
	if err := e.runFormat(); err != nil || !fileGone(t, arriving) {
		t.Fatalf("damaged file: %v, gone %v", err, fileGone(t, arriving))
	}
	if fileGone(t, filepath.Join(e.dirs.BRouter, "rollback-unknown", "W80_N0.rd5")) {
		t.Fatal("the damaged file was not kept")
	}
	e.wantTile(foreign, 10)
}

// In build mode the area with imported map data builds the shared cell.
func TestSegmentFormat_BuildMode(t *testing.T) {
	e := newFmtEnv(t, BRouterModeBuild)
	e.segArea("sf-0", recBBox, FeatureRoutingBRouter)
	e.importedArea("sf-1", AreaKindCatalog, recBBox, []string{"sf-1"}, FeatureOSMData, FeatureRoutingBRouter)
	e.writeFile("sf-1"+SourceFileSuffix, 4000)
	tile := e.putTile("E10_N45", 10)
	if err := e.runFormat(); err != nil {
		t.Fatal(err)
	}
	if len(e.builds) != 1 || e.builds[0].Cell != "E10_N45" || len(e.asked) != 0 {
		t.Fatalf("builds %+v, downloads %v", e.builds, e.asked)
	}
	e.wantTile(tile, 11)
}

// A process that cannot build does not switch to downloads.
func TestSegmentFormat_BuildUnavailable(t *testing.T) {
	e := newFmtEnv(t, BRouterModeBuild)
	e.importedArea("sf-nobuild", AreaKindCatalog, recBBox, []string{"sf-nobuild"}, FeatureOSMData, FeatureRoutingBRouter)
	tile := e.putTile("E10_N45", 10)
	f := e.formatter()
	f.cfg.Policy = func() Policy {
		return Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeBuild, SegmentBuildUnavailable: true}
	}
	err := f.Run(context.Background(), tasks.RunContext{
		JobID: e.h.newJob(SegmentFormatKey, "running", "", time.Time{}), UserID: tasks.SystemUserID})
	if se, ok := errors.AsType[*StepError](err); !ok || se.Code != CodeBuildUnavailable {
		t.Fatalf("err = %v", err)
	}
	if len(e.asked)+len(e.builds) != 0 {
		t.Fatalf("downloads %v, builds %v", e.asked, e.builds)
	}
	e.wantTile(tile, 10)
}

// A cell the build finds empty keeps its old segment for a rollback.
func TestSegmentFormat_BuildWithoutData(t *testing.T) {
	e := newFmtEnv(t, BRouterModeBuild)
	e.importedArea("sf-empty", AreaKindCatalog, recBBox, []string{"sf-empty"}, FeatureOSMData, FeatureRoutingBRouter)
	e.writeFile("sf-empty"+SourceFileSuffix, 4000)
	tile := e.putTile("E10_N45", 10)
	e.build = func(osm.SegmentCellBuild) (osm.SegmentCellResult, error) {
		return osm.SegmentCellResult{NoData: true}, nil
	}
	if err := e.runFormat(); err != nil {
		t.Fatal(err)
	}
	if !fileGone(t, tile) || len(e.versions) != 1 {
		t.Fatalf("segment gone %v, bumps %v", fileGone(t, tile), e.versions)
	}
	e.wantTile(filepath.Join(osm.SegmentRollbackDir(e.dirs.BRouter, 10), "E10_N45.rd5"), 10)
}

// A file that cannot be read may be fine: a build without data keeps it.
func TestSegmentFormat_BuildWithoutDataKeepsAFileItCannotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	e := newFmtEnv(t, BRouterModeBuild)
	e.importedArea("sf-empty", AreaKindCatalog, recBBox, []string{"sf-empty"}, FeatureOSMData, FeatureRoutingBRouter)
	e.writeFile("sf-empty"+SourceFileSuffix, 4000)
	tile := e.putTile("E10_N45", 10)
	e.build = func(osm.SegmentCellBuild) (osm.SegmentCellResult, error) {
		return osm.SegmentCellResult{NoData: true}, os.Chmod(tile, 0)
	}
	if err := e.runFormat(); err == nil || fileGone(t, tile) || len(e.builds) != 1 {
		t.Fatalf("err = %v, gone %v, builds %d", err, fileGone(t, tile), len(e.builds))
	}
	// The next run knows before it builds.
	if err := e.runFormat(); err == nil || fileGone(t, tile) || len(e.builds) != 1 {
		t.Fatalf("second run: err = %v, gone %v, builds %d", err, fileGone(t, tile), len(e.builds))
	}
}

// Outside every area such a file stays together with its row.
func TestSegmentFormat_UnassignedFileItCannotReadKeepsItsRow(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	e := newFmtEnv(t, BRouterModeDownload)
	tile := e.putTile("E10_N45", 10)
	e.putSegment("E10_N45", ArtifactPresent, nil)
	if err := os.Chmod(tile, 0); err != nil {
		t.Fatal(err)
	}
	if err := e.runFormat(); err == nil || fileGone(t, tile) || len(e.segRows()) != 1 {
		t.Fatalf("err = %v, gone %v, rows %+v", err, fileGone(t, tile), e.segRows())
	}
}

// The purpose of the map data may set a segment outside every area aside.
func TestSegmentFormat_WorksForTheMapPurpose(t *testing.T) {
	pool, _ := strict.OpenFresh(t, migrate.Run)
	ctx, dir := dbaccount.System(t.Context(), dbaccount.Maps), t.TempDir()
	if size, err := DatabaseSizeFunc(pool)(ctx); err != nil || size <= 0 {
		t.Errorf("size %d: %v", size, err)
	}
	tile := filepath.Join(dir, "E10_N45.rd5")
	if err := os.WriteFile(tile, osmtest.SegmentBody(10, segmentTestBytes, 'o'), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO geo_artifacts (kind,cell,state,origin) VALUES ($1,'E10_N45','present','download')`, KindBRouterSegment); err != nil {
		t.Fatal(err)
	}
	f := NewSegmentFormatter(SegmentFormatConfig{DB: pool, VersionChanged: func(context.Context, int64) {},
		Steps: NewSteps(StepsConfig{DB: pool, Dirs: Dirs{BRouter: dir}, Segments: SegmentStepConfig{ProfilesDir: osmtest.ProfilesDir(t, 11)}})})
	if err := f.Run(ctx, tasks.RunContext{}); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM geo_artifacts WHERE kind=$1`, KindBRouterSegment).Scan(&rows); err != nil || rows != 0 || !fileGone(t, tile) {
		t.Errorf("rows %d, segment gone %v: %v", rows, fileGone(t, tile), err)
	}
}

// The new segments may need the space of the old rollback files.
func TestSegmentFormat_OldRollbackFilesGoFirst(t *testing.T) {
	e := newFmtEnv(t, BRouterModeBuild)
	e.importedArea("sf-first", AreaKindCatalog, recBBox, []string{"sf-first"}, FeatureOSMData, FeatureRoutingBRouter)
	e.writeFile("sf-first"+SourceFileSuffix, 4000)
	e.putTile("E10_N45", 10)
	old := filepath.Join(osm.SegmentRollbackDir(e.dirs.BRouter, 9), "E5_N45.rd5")
	if err := os.MkdirAll(filepath.Dir(old), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	build := e.build
	e.build = func(b osm.SegmentCellBuild) (osm.SegmentCellResult, error) {
		if !fileGone(t, old) {
			t.Error("built before the old rollback files were deleted")
		}
		return build(b)
	}
	e.now = e.now.Add(31 * 24 * time.Hour)
	rep := &recReporter{}
	if err := e.formatter().Run(context.Background(), tasks.RunContext{Reporter: rep,
		JobID: e.h.newJob(SegmentFormatKey, "running", "", time.Time{}), UserID: tasks.SystemUserID}); err != nil {
		t.Fatal(err)
	}
	if len(e.builds) != 1 || !slices.Equal(rep.paused, []bool{true, false}) {
		t.Fatalf("builds %d, disk guard pauses %v", len(e.builds), rep.paused)
	}
}

// An installation without BRouter data has no lookups.dat to compare with.
func TestSegmentFormat_NothingInstalled(t *testing.T) {
	e := newFmtEnv(t, BRouterModeDownload)
	if err := os.Remove(filepath.Join(e.dirs.BRouter, "profiles", "lookups.dat")); err != nil {
		t.Fatal(err)
	}
	if err := e.runFormat(); err != nil || e.due() {
		t.Fatalf("run: %v", err)
	}
	e.putTile("E10_N45", 10)
	if err := e.runFormat(); err == nil {
		t.Fatal("segments without lookups.dat accepted")
	}
}

// Segments no area has lose their rows with the file: a new area over such a
// cell downloads it, also when the directory is empty afterwards.
func TestSegmentFormat_UnassignedCellIsDownloadedForANewArea(t *testing.T) {
	e := newFmtEnv(t, BRouterModeDownload)
	e.putTile("E10_N45", 10)
	e.putSegment("E10_N45", ArtifactPresent, nil)
	if err := e.runFormat(); err != nil {
		t.Fatal(err)
	}
	if rows := e.segRows(); len(rows) != 0 {
		t.Fatalf("rows left: %+v", rows)
	}
	a := e.segArea("sf-new", recBBox, FeatureRoutingBRouter)
	if res, err := e.run(StepBRouterSegments, StepInput{Area: a}); err != nil || !res.Wrote {
		t.Fatalf("new area: %+v, %v", res, err)
	}
	e.wantTile(filepath.Join(e.dirs.BRouter, "E10_N45.rd5"), 11)
}

// The failure of one area does not hold up the others, and a stopped run
// leaves whole files and is due again.
func TestSegmentFormat_PartialFailureAndStop(t *testing.T) {
	e := newFmtEnv(t, BRouterModeDownload)
	e.segArea("sf-1", BBox{MinLon: 6, MinLat: 46, MaxLon: 7, MaxLat: 47}, FeatureRoutingBRouter)
	e.segArea("sf-2", recBBox, FeatureRoutingBRouter)
	first, second := e.putTile("E5_N45", 10), e.putTile("E10_N45", 10)
	e.missing["E5_N45"] = true
	rep := &messageReporter{}
	rc := tasks.RunContext{JobID: e.h.newJob(SegmentFormatKey, "running", "", time.Time{}), UserID: tasks.SystemUserID, Reporter: rep}
	if err := e.formatter().Run(context.Background(), rc); err == nil || tasks.IsNotified(err) {
		t.Fatalf("err = %v, notified %v", err, tasks.IsNotified(err))
	}
	e.wantTile(first, 10)
	e.wantTile(second, 11)
	if rep.code != MessageSegmentsNotReplaced || rep.params["failed"] != 1 {
		t.Fatalf("message %q %v", rep.code, rep.params)
	}
	// The first daily run that fails tells the admins, a repetition does not.
	rc.TriggeredBy = tasks.TriggerSchedule
	for _, failures := range []int{0, 1} {
		e.putSchedule(failures)
		if err := e.formatter().Run(context.Background(), rc); err == nil || tasks.IsNotified(err) != (failures > 0) {
			t.Fatalf("daily run after %d failures: %v, notified %v", failures, err, tasks.IsNotified(err))
		}
	}

	e.missing = map[string]bool{}
	ctx, cancel := context.WithCancel(context.Background())
	download := e.download
	e.download = func(tiles []string, _ osm.SegmentDownloadOptions) []osm.SegmentOutcome {
		cancel()
		return []osm.SegmentOutcome{{Tile: tiles[0], Outcome: osm.CellFailed, Err: context.Canceled}}
	}
	if err := e.formatter().Run(ctx, rc); err == nil {
		t.Fatal("stopped run succeeded")
	}
	e.wantTile(first, 10)
	if !e.due() {
		t.Fatal("not due after a stop")
	}
	e.download = download
	if err := e.runFormat(); err != nil {
		t.Fatal(err)
	}
	e.wantTile(first, 11)
}

// putSchedule stores the task's schedule with n failures in a row and
// returns its id.
func (e *fmtEnv) putSchedule(n int) string {
	e.h.t.Helper()
	var id string
	if err := e.h.tx.QueryRow(context.Background(), `
		INSERT INTO task_schedules (task_key, builtin_key, scope, kind, interval_seconds, consecutive_failures)
		VALUES ($1, $1, 'system', 'interval', 86400, $2)
		ON CONFLICT (builtin_key) DO UPDATE SET consecutive_failures = excluded.consecutive_failures
		RETURNING id::text`, SegmentFormatKey, n).Scan(&id); err != nil {
		e.h.t.Fatal(err)
	}
	return id
}

// An area removed while the run works is left alone; a cell it shared goes to
// the other area in the same run.
func TestSegmentFormat_AreaGoneDuringTheRun(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(fmt.Sprintf("shared cell %v", shared), func(t *testing.T) {
			e := newFmtEnv(t, BRouterModeDownload)
			e.segArea("sf-1", BBox{MinLon: 6, MinLat: 46, MaxLon: 7, MaxLat: 47}, FeatureRoutingBRouter)
			e.segArea("sf-2", recBBox, FeatureRoutingBRouter)
			if shared {
				e.segArea("sf-3", recBBox, FeatureRoutingBRouter)
			}
			e.putTile("E5_N45", 10)
			tile := e.putTile("E10_N45", 10)
			download := e.download
			e.download = func(tiles []string, o osm.SegmentDownloadOptions) []osm.SegmentOutcome {
				e.h.exec(`DELETE FROM geo_areas WHERE id = 'sf-2'`)
				return download(tiles, o)
			}
			if err := e.runFormat(); err != nil {
				t.Fatal(err)
			}
			if shared {
				e.wantTile(tile, 11)
			} else if len(e.asked) != 1 || !fileGone(t, tile) {
				t.Fatalf("downloads %v, segment of no area gone %v", e.asked, fileGone(t, tile))
			}
		})
	}
}

// An admin's cancellation counts only since the given time, and a run that
// works is seen next to an older cancelled one.
func TestSegmentFormat_RunState(t *testing.T) {
	e := newFmtEnv(t, BRouterModeDownload)
	id := e.putSchedule(1)
	state := func(since time.Duration) [2]bool {
		running, cancelled, err := e.formatter().RunState(context.Background(), time.Now().Add(-since))
		if err != nil {
			t.Fatal(err)
		}
		return [2]bool{running, cancelled}
	}
	job := e.h.newJob(SegmentFormatKey, "running", "", time.Time{})
	e.h.exec(`UPDATE background_jobs SET schedule_id = $1::uuid, status = 'failed', error = 'cancelled',
		finished_at = now() - interval '1 hour' WHERE id = $2::uuid`, id, job)
	if got := state(2 * time.Hour); got != [2]bool{false, true} {
		t.Fatalf("cancelled since: %v", got)
	}
	if got := state(time.Minute); got != [2]bool{false, false} {
		t.Fatalf("cancelled before: %v", got)
	}
	job = e.h.newJob(SegmentFormatKey, "running", "", time.Time{})
	e.h.exec(`UPDATE background_jobs SET schedule_id = $1::uuid WHERE id = $2::uuid`, id, job)
	if got := state(time.Minute); got != [2]bool{true, false} {
		t.Fatalf("running: %v", got)
	}
}
