package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/observability"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func TestAdoptsGeodata(t *testing.T) {
	all := []string{tasks.VolumeOSM, tasks.VolumeDEM, tasks.VolumeRouting, tasks.VolumeBRouter, tasks.VolumeCoverage}
	for _, tc := range []struct {
		name      string
		runsTasks bool
		volumes   []string
		want      bool
	}{
		{"every geodata volume", true, all, true},
		{"every volume", true, tasks.AllVolumes, true},
		{"no task worker", false, tasks.AllVolumes, false},
		{"missing coverage", true, all[:4], false},
		{"library only", true, []string{tasks.VolumeLibrary}, false},
		// The offline map is built by its own run: its volume is neither
		// needed for nor enough for the adoption.
		{"offline map only", true, []string{tasks.VolumeOfflineMap}, false},
		{"every geodata volume and the offline map", true, append(slices.Clone(all), tasks.VolumeOfflineMap), true},
	} {
		if got := adoptsGeodata(tc.runsTasks, tc.volumes); got != tc.want {
			t.Errorf("%s: adoptsGeodata = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The storage view runs the inventory pass only on the process that adopts
// the installation; elsewhere it reads the recorded cells.
func TestStorageInventory(t *testing.T) {
	p := geodata.NewInventoryPass(nil, geodata.Dirs{})
	for _, tc := range []struct {
		name            string
		worker, volumes string
		want            bool
	}{
		{"defaults: every task, every volume", "", "", true},
		{"every geodata volume", "all", "osm,dem,routing,brouter,coverage", true},
		{"no task worker", "none", "", false},
		{"missing coverage", "all", "osm,dem,routing,brouter", false},
		{"invalid worker mode", "sometimes", "", false},
	} {
		cfg := &config.Config{TaskWorker: tc.worker, TaskVolumes: tc.volumes}
		if got := storageInventory(cfg, p) == p; got != tc.want {
			t.Errorf("%s: pass wired = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestRegisterGeodataTasks_GatedUntilAdoption registers the geodata tasks
// and checks that none is claimable before the existing installation was
// adopted, and all are once the adoption ran.
func TestRegisterGeodataTasks_GatedUntilAdoption(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `DELETE FROM server_settings WHERE key = $1`, geodata.AdoptedKey); err != nil {
		t.Fatalf("clear adoption marker: %v", err)
	}

	gate := geodata.NewAdoptionGate(tx)
	rec := geodata.NewReconciler(geodata.ReconcileConfig{DB: tx, Steps: geodata.StepSet{}})
	ref := geodata.NewRefresher(geodata.RefreshConfig{DB: tx})
	reb := geodata.NewDerivedRebuilder(geodata.RebuildDerivedConfig{DB: tx})
	sf := geodata.NewSegmentFormatter(geodata.SegmentFormatConfig{DB: tx, Steps: geodata.NewSteps(geodata.StepsConfig{DB: tx})})
	chg := geodata.NewAreaChanger(geodata.ChangeAreaConfig{DB: tx})
	off := geodata.NewOfflineBuilder(geodata.OfflineConfig{DB: tx})
	cat := tasks.NewCatalog()
	registerGeodataTasks(cat.Register, rec, ref, reb, sf, chg, off, gate)

	if _, ok := cat.Lookup("geodata.osm_update"); ok {
		t.Error("the retired geodata.osm_update is still registered")
	}
	var defs []*tasks.Definition
	for _, key := range []string{geodata.ReconcileKey, geodata.RefreshKey, geodata.RebuildDerivedKey, geodata.SegmentFormatKey, geodata.ChangeAreaKey,
		geodata.OfflineMapKey} {
		def, ok := cat.Lookup(key)
		if !ok {
			t.Fatalf("%s not registered", key)
		}
		if o := def.Origin(); o.Source != dbaccount.Instance || o.Purpose != dbaccount.Maps {
			t.Fatalf("%s: incorrect map origin", key)
		}
		if def.Enabled == nil {
			t.Fatalf("%s has no adoption gate", key)
		}
		if ok, _ := def.Enabled(); ok {
			t.Errorf("%s enabled before the adoption", key)
		}
		if def.DisabledCode != geodata.DisabledNotAdopted {
			t.Errorf("%s disabled code = %q", key, def.DisabledCode)
		}
		defs = append(defs, def)
	}
	rc, _ := cat.Lookup(geodata.ReconcileKey)
	if rc.Resource != tasks.ResourceGeodata || rc.VolumesFn == nil || rc.RunNow == nil || rc.Builtin == nil || !rc.Builtin.Required {
		t.Errorf("reconcile definition = resource %q, volumesFn %v, runNow %v, builtin %+v",
			rc.Resource, rc.VolumesFn != nil, rc.RunNow != nil, rc.Builtin)
	}

	rd, _ := cat.Lookup(geodata.RebuildDerivedKey)
	if rd.Resource != tasks.ResourceNone || rd.Builtin == nil || rd.Builtin.Required ||
		rd.Builtin.Timing.Frequency != tasks.FreqMonthly || rd.Builtin.Timing.Day != 1 || rd.Builtin.Timing.Time != "02:00" ||
		len(rd.Requests) != 1 || rd.Requests[0] != geodata.ReconcileKey {
		t.Errorf("rebuild_derived definition = resource %q, builtin %+v, requests %v", rd.Resource, rd.Builtin, rd.Requests)
	}

	sfd, _ := cat.Lookup(geodata.SegmentFormatKey)
	if sfd.Resource != tasks.ResourceGeodata || sfd.Builtin == nil || !sfd.Builtin.Required || !sfd.DiskGuard {
		t.Errorf("segment_format definition = resource %q, builtin %+v, disk guard %v", sfd.Resource, sfd.Builtin, sfd.DiskGuard)
	}
	if vs, err := sfd.VolumesFn(t.Context(), nil); err != nil || !slices.Contains(vs, tasks.VolumeBRouter) {
		t.Errorf("segment_format volumes = %v, %v", vs, err)
	}

	ca, _ := cat.Lookup(geodata.ChangeAreaKey)
	if ca.Resource != tasks.ResourceNone || ca.Builtin != nil || ca.MaxRuntime != 15*time.Minute ||
		!slices.Equal(ca.Retry, []time.Duration{5 * time.Minute, 30 * time.Minute}) ||
		!slices.Equal(ca.Requests, []string{geodata.ReconcileKey, geodata.OfflineMapKey}) || ca.ValidateParams == nil || ca.Hidden {
		t.Errorf("change_area definition = resource %q, builtin %+v, max %s, retry %v, requests %v, validate %v, hidden %v",
			ca.Resource, ca.Builtin, ca.MaxRuntime, ca.Retry, ca.Requests, ca.ValidateParams != nil, ca.Hidden)
	}

	om, _ := cat.Lookup(geodata.OfflineMapKey)
	if om.Resource != tasks.ResourceOfflineMap || !slices.Equal(om.NeedsVolumes, []string{tasks.VolumeOfflineMap}) ||
		om.Ended == nil || om.Builtin == nil || !om.Builtin.Required {
		t.Errorf("offline_map definition = resource %q, volumes %v, ended %v, builtin %+v",
			om.Resource, om.NeedsVolumes, om.Ended != nil, om.Builtin)
	}
	// Without a builder (an unusable upstream URL) the run is not offered.
	bare := tasks.NewCatalog()
	registerGeodataTasks(bare.Register, rec, ref, reb, sf, chg, nil, gate)
	if _, ok := bare.Lookup(geodata.OfflineMapKey); ok {
		t.Error("offline_map registered without a builder")
	}

	runGeodataAdoption(ctx, tx, geodata.AdoptEnv{}, gate, time.Millisecond)

	if _, ok, err := geodata.ReadAdopted(ctx, tx); err != nil || !ok {
		t.Fatalf("adoption marker after the adoption: ok=%v err=%v", ok, err)
	}
	for _, def := range defs {
		if ok, reason := def.Enabled(); !ok {
			t.Errorf("%s still disabled after the adoption: %s", def.Key, reason)
		}
	}
	// A second process finds the marker and opens its gate without
	// adopting again.
	other := geodata.NewAdoptionGate(tx)
	runGeodataAdoption(ctx, tx, geodata.AdoptEnv{}, other, time.Millisecond)
	if ok, _ := other.Enabled(); !ok {
		t.Error("gate of a second process stays closed")
	}
}

// TestRunGeodataAdoption_StopsWithContext ends the retry loop when the
// context ends.
func TestRunGeodataAdoption_StopsWithContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() {
		runGeodataAdoption(ctx, failingDB{}, geodata.AdoptEnv{}, geodata.NewAdoptionGate(failingDB{}), time.Hour)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("adoption loop did not stop with its context")
	}
}

// failingDB is a geodata.DB whose transactions cannot start.
type failingDB struct{ geodata.Querier }

func (failingDB) Begin(context.Context) (pgx.Tx, error) { return nil, context.Canceled }

// TestGeodataAdopted_ReadsTheMarkerUntilFound checks the adoption state the
// geodata API uses: it reads the marker on every call until it exists, then
// opens the gate of the tasks.
func TestGeodataAdopted_ReadsTheMarkerUntilFound(t *testing.T) {
	ctx := context.Background()
	tx := geodataWiringTx(t)
	gate := geodata.NewAdoptionGate(tx)
	adopted := geodataAdopted(gate, tx)

	if ok, err := adopted(ctx); err != nil || ok {
		t.Fatalf("before the marker: ok=%v err=%v", ok, err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO server_settings (key, value, encrypted, updated_at)
		VALUES ($1, 'test', false, now())`, geodata.AdoptedKey); err != nil {
		t.Fatalf("write marker: %v", err)
	}
	// Found at once, not only after the gate's recheck interval.
	if ok, err := adopted(ctx); err != nil || !ok {
		t.Fatalf("after the marker: ok=%v err=%v", ok, err)
	}
	if ok, _ := gate.Enabled(); !ok {
		t.Error("the marker found by the API did not open the gate")
	}
	if _, err := geodataAdopted(geodata.NewAdoptionGate(failingDB{errorQuerier{}}), errorQuerier{})(ctx); err == nil {
		t.Error("a failed read of the marker is not reported")
	}
}

func TestWarnGeodataAdoption(t *testing.T) {
	ctx := context.Background()
	tx := geodataWiringTx(t)
	all := []string{tasks.VolumeOSM, tasks.VolumeDEM, tasks.VolumeRouting, tasks.VolumeBRouter, tasks.VolumeCoverage}

	if !warnGeodataAdoption(ctx, tx, true, []string{tasks.VolumeOSM}) {
		t.Error("a task worker without every geodata volume did not warn before the adoption")
	}
	if warnGeodataAdoption(ctx, tx, true, all) {
		t.Error("the adopting worker warned")
	}
	if warnGeodataAdoption(ctx, tx, false, nil) {
		t.Error("a process without tasks warned")
	}
	if !warnGeodataAdoption(ctx, errorQuerier{}, true, nil) {
		t.Error("a failed read of the marker did not warn")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO server_settings (key, value, encrypted, updated_at)
		VALUES ($1, 'test', false, now())`, geodata.AdoptedKey); err != nil {
		t.Fatalf("write marker: %v", err)
	}
	if warnGeodataAdoption(ctx, tx, true, []string{tasks.VolumeOSM}) {
		t.Error("warned after the adoption")
	}
}

// geodataWiringTx returns a transaction without the adoption marker that
// is rolled back when the test ends.
func geodataWiringTx(t *testing.T) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `DELETE FROM server_settings WHERE key = $1`, geodata.AdoptedKey); err != nil {
		t.Fatalf("clear adoption marker: %v", err)
	}
	return tx
}

// errorQuerier is a geodata.Querier whose reads fail.
type errorQuerier struct{ geodata.Querier }

func (errorQuerier) QueryRow(context.Context, string, ...any) pgx.Row { return errorRow{} }

type errorRow struct{}

func (errorRow) Scan(...any) error { return errors.New("database unavailable") }

// The reconcile run's change event reaches a user's "after map updates"
// schedule of the bulk recompute through the installed engine.
func TestEmitTaskEvent_ReachesTheRecomputeEventSchedule(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	cat := tasks.NewCatalog()
	cat.Register((&handler.Handler{}).RecomputeTaskDefinition())
	engine, err := tasks.New(pool, tasks.Config{
		Catalog: cat,
		Metrics: observability.NewTaskMetrics(prometheus.NewRegistry()),
	}, tasks.Hooks{})
	if err != nil {
		t.Fatal(err)
	}

	prev := tasks.Default()
	tasks.SetDefault(nil)
	t.Cleanup(func() { tasks.SetDefault(prev) })
	payload, err := json.Marshal(geodata.ChangedEvent{BBoxes: [][4]float64{{7.1, 46.1, 7.4, 46.3}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := emitTaskEvent(ctx, geodata.EventChanged, payload); !errors.Is(err, tasks.ErrNoEngine) {
		t.Fatalf("without engine: err = %v, want ErrNoEngine", err)
	}
	tasks.SetDefault(engine)

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`,
		userID, "emit_"+userID[:8], "emit_"+userID[:8]+"@example.test"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID) })
	s, err := engine.CreateUserSchedule(ctx, userID, tasks.CreateScheduleInput{
		TaskKey: handler.RecomputeTaskKey,
		Timing:  tasks.Timing{Kind: tasks.KindEvent, EventKey: geodata.EventChanged},
	})
	if err != nil {
		t.Fatalf("create event schedule: %v", err)
	}

	if err := emitTaskEvent(ctx, geodata.EventChanged, payload); err != nil {
		t.Fatalf("emit: %v", err)
	}
	var pending []byte
	var trigger *string
	if err := pool.QueryRow(ctx, `SELECT pending_event, next_trigger FROM task_schedules WHERE id = $1`, s.ID).
		Scan(&pending, &trigger); err != nil {
		t.Fatal(err)
	}
	var got geodata.ChangedEvent
	if err := json.Unmarshal(pending, &got); err != nil {
		t.Fatalf("pending event %s: %v", pending, err)
	}
	if len(got.BBoxes) != 1 || got.BBoxes[0] != [4]float64{7.1, 46.1, 7.4, 46.3} || trigger == nil || *trigger != tasks.TriggerEvent {
		t.Fatalf("pending event = %s, trigger %v", pending, trigger)
	}
}

// writeLegacyArchive writes a minimal servable vector archive (one tile)
// as the legacy file of tilesDir.
func writeLegacyArchive(t *testing.T, tilesDir string) {
	t.Helper()
	if err := os.WriteFile(offlinemap.LegacyPath(tilesDir), syntheticArchive(t, map[string]any{"name": "synthetic"}), 0o644); err != nil {
		t.Fatal(err)
	}
}

// syntheticArchive returns a minimal servable vector archive (one tile) with
// the given metadata.
func syntheticArchive(t *testing.T, metadata map[string]any) []byte {
	t.Helper()
	var tile bytes.Buffer
	zw := gzip.NewWriter(&tile)
	_, _ = zw.Write([]byte("synthetic tile"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	root, err := pmtiles.SerializeEntries([]pmtiles.EntryV3{{TileID: 0, Length: uint32(tile.Len()), RunLength: 1}}, pmtiles.Gzip)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := pmtiles.SerializeMetadata(metadata, pmtiles.Gzip)
	if err != nil {
		t.Fatal(err)
	}
	h := pmtiles.HeaderV3{SpecVersion: 3, Clustered: true, InternalCompression: pmtiles.Gzip,
		TileCompression: pmtiles.Gzip, TileType: pmtiles.Mvt, AddressedTilesCount: 1, TileEntriesCount: 1,
		TileContentsCount: 1}
	h.RootOffset, h.RootLength = pmtiles.HeaderV3LenBytes, uint64(len(root))
	h.MetadataOffset, h.MetadataLength = h.RootOffset+h.RootLength, uint64(len(meta))
	h.LeafDirectoryOffset = h.MetadataOffset + h.MetadataLength
	h.TileDataOffset, h.TileDataLength = h.LeafDirectoryOffset, uint64(tile.Len())
	var out bytes.Buffer
	out.Write(pmtiles.SerializeHeader(h))
	out.Write(root)
	out.Write(meta)
	out.Write(tile.Bytes())
	return out.Bytes()
}

// The offline gate of the planned area changes reads the worker state and
// the legacy archive at each call.
func TestOfflineGate(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	exec := func(q string) {
		t.Helper()
		if _, err := tx.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`DELETE FROM task_workers`)
	exec(`UPDATE geo_offline_state SET store_probe_errors = '{}'`)
	dir := t.TempDir()
	gate := offlineGate(tx, func(ctx context.Context) (offlinemap.LegacyInfo, bool) {
		return offlinemap.LegacyArchive(ctx, dir)
	})

	g, err := gate(ctx)
	if err != nil || g == nil || g.Unavailable != geodata.OfflineNoWorker || g.LegacyArchive {
		t.Fatalf("no worker, no archive: %+v %v", g, err)
	}
	exec(`INSERT INTO task_workers (worker_id, hostname, runs_tasks, volumes) VALUES ('w-om', 'h', true, '{offline_map}')`)
	writeLegacyArchive(t, dir)
	if g, err = gate(ctx); err != nil || g.Unavailable != "" || !g.LegacyArchive {
		t.Fatalf("worker and archive: %+v %v", g, err)
	}
	// An unreadable file is no legacy archive.
	if err := os.WriteFile(offlinemap.LegacyPath(dir), []byte("not an archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	if g, err = gate(ctx); err != nil || g.LegacyArchive {
		t.Fatalf("invalid archive: %+v %v", g, err)
	}
	// Without a legacy check there is none either.
	if g, err = offlineGate(tx, nil)(ctx); err != nil || g.LegacyArchive || g.Unavailable != "" {
		t.Fatalf("no legacy check: %+v %v", g, err)
	}
}

func TestRequestSegmentFormat(t *testing.T) {
	waits := []time.Duration{0, time.Millisecond, time.Millisecond}
	for _, tc := range []struct {
		name               string
		due                []bool // per check; the last one repeats
		running, cancelled bool   // after the first request
		busy               bool   // a run works from the start
		requestErr         error
		wantRequests       int
	}{
		{name: "readable", due: []bool{false}},
		{name: "replaced by the first run", due: []bool{true, false}, wantRequests: 1},
		{name: "lookup file replaced after the start", due: []bool{false, true, false}, wantRequests: 1},
		{name: "keeps failing", due: []bool{true}, wantRequests: len(waits)},
		{name: "still running", due: []bool{true}, running: true, wantRequests: 1},
		{name: "cancelled", due: []bool{true}, cancelled: true, wantRequests: 1},
		{name: "run of another process", due: []bool{true}, busy: true},
		{name: "request refused", due: []bool{true}, requestErr: errors.New("no task engine"), wantRequests: len(waits)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checks, requests := 0, 0
			requestSegmentFormat(t.Context(), segmentFormatRuns{
				due: func(context.Context) (bool, error) {
					d := tc.due[min(checks, len(tc.due)-1)]
					checks++
					return d, nil
				},
				state: func(context.Context, time.Time) (bool, bool, error) {
					return tc.busy || (requests > 0 && tc.running), requests > 0 && tc.cancelled, nil
				},
				request: func(context.Context) error { requests++; return tc.requestErr },
			}, waits)
			if requests != tc.wantRequests {
				t.Fatalf("requests = %d, want %d", requests, tc.wantRequests)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	requestSegmentFormat(ctx, segmentFormatRuns{
		due:     func(context.Context) (bool, error) { return true, nil },
		request: func(context.Context) error { t.Error("requested after the stop"); return nil },
	}, []time.Duration{time.Hour})
}
