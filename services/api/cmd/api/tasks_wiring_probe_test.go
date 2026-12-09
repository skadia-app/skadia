package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// failingStore is an offline map store whose write probe fails.
type failingStore struct{ offlinemap.Store }

func (failingStore) Probe(context.Context) error { return errors.New("bucket missing") }

func probeCode(t *testing.T, err error) string {
	t.Helper()
	pe, ok := errors.AsType[*offlineProbeError](err)
	if !ok {
		t.Fatalf("error %v is not a probe error", err)
	}
	return pe.code
}

func TestProbeOfflineMap(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := offlinemap.NewLocalStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := probeOfflineMap(ctx, dir, store); err != nil {
		t.Fatalf("probe of a writable directory: %v", err)
	}
	for _, sub := range []string{"scratch", "store"} {
		entries, err := os.ReadDir(filepath.Join(dir, sub))
		if err != nil || len(entries) != 0 {
			t.Fatalf("%s after the probe = %v, %v; want empty", sub, entries, err)
		}
	}

	if err := probeOfflineMap(ctx, dir, failingStore{}); probeCode(t, err) != offlineProbeStoreUnwritable {
		t.Fatalf("store failure code = %q", probeCode(t, err))
	}

	// A scratch path that cannot be a directory.
	blocked := t.TempDir()
	if err := os.WriteFile(filepath.Join(blocked, "scratch"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := probeOfflineMap(ctx, blocked, store); probeCode(t, err) != offlineProbeScratchUnwritable {
		t.Fatalf("scratch failure code = %q", probeCode(t, err))
	}
	if err := probeScratch("relative/scratch"); err == nil {
		t.Fatal("relative scratch directory accepted")
	}
}

func TestTaskVolumeProbesStore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	upstream := config.DefaultOfflineMapUpstreamURL
	local := taskVolumeProbes(&config.Config{OfflineMapDir: dir, OfflineMapStore: "local", OfflineMapUpstreamURL: upstream})
	if err := local[tasks.VolumeOfflineMap].Probe(ctx); err != nil {
		t.Fatalf("local store probe: %v", err)
	}
	// Without a usable upstream URL the process builds nothing: the probe
	// fails, so the worker does not list the volume.
	for _, u := range []string{"", "ftp://tiles.example.invalid"} {
		p := taskVolumeProbes(&config.Config{OfflineMapDir: dir, OfflineMapStore: "local", OfflineMapUpstreamURL: u})
		if err := p[tasks.VolumeOfflineMap].Probe(ctx); probeCode(t, err) != offlineProbeUpstreamUnusable {
			t.Fatalf("upstream %q: code = %q", u, probeCode(t, err))
		}
	}
	// A bucket store that cannot be built fails its probe as unwritable.
	s3 := taskVolumeProbes(&config.Config{OfflineMapDir: dir, OfflineMapStore: "s3", OfflineMapUpstreamURL: upstream})
	if err := s3[tasks.VolumeOfflineMap].Probe(ctx); probeCode(t, err) != offlineProbeStoreUnwritable {
		t.Fatalf("unbuildable store code = %q", probeCode(t, err))
	}
}

func TestRecordOfflineMapProbe(t *testing.T) {
	ctx := context.Background()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	me, peer, gone := "probe-me-"+uuid.NewString()[:8], "probe-peer-"+uuid.NewString()[:8], "probe-gone-"+uuid.NewString()[:8]
	for _, w := range []string{me, peer} {
		if _, err := tx.Exec(ctx, `INSERT INTO task_workers (worker_id, hostname, runs_tasks, volumes) VALUES ($1, 'h', true, '{}')`, w); err != nil {
			t.Fatalf("insert worker: %v", err)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE geo_offline_state SET store_probe_errors = jsonb_build_object(
		$1::text, jsonb_build_object('code', 'store_unwritable', 'at', now()),
		$2::text, jsonb_build_object('code', 'store_unwritable', 'at', now()))`, peer, gone); err != nil {
		t.Fatal(err)
	}
	type entry struct {
		Code string    `json:"code"`
		At   time.Time `json:"at"`
	}
	load := func() map[string]entry {
		t.Helper()
		var raw []byte
		if err := tx.QueryRow(ctx, `SELECT store_probe_errors FROM geo_offline_state`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		out := map[string]entry{}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("store_probe_errors %s: %v", raw, err)
		}
		return out
	}
	keys := func(m map[string]entry) []string {
		var k []string
		for key := range m {
			k = append(k, key)
		}
		slices.Sort(k)
		return k
	}

	scratchErr := &offlineProbeError{code: offlineProbeScratchUnwritable, err: errors.New("read-only")}
	if err := recordOfflineMapProbe(ctx, tx, me, scratchErr); err != nil {
		t.Fatal(err)
	}
	got := load()
	if want := []string{me, peer}; !slices.Equal(keys(got), slices.Sorted(slices.Values(want))) {
		t.Fatalf("entries = %v, want %v (the entry of the worker without a row dropped)", keys(got), want)
	}
	if got[me].Code != offlineProbeScratchUnwritable || got[me].At.IsZero() {
		t.Fatalf("own entry = %+v", got[me])
	}

	// An error without a code counts as an unwritable store.
	if err := recordOfflineMapProbe(ctx, tx, me, errors.New("other")); err != nil {
		t.Fatal(err)
	}
	if got := load(); got[me].Code != offlineProbeStoreUnwritable {
		t.Fatalf("own entry = %+v", got[me])
	}

	// An unusable upstream URL is no fault of the store: no entry.
	upstreamErr := &offlineProbeError{code: offlineProbeUpstreamUnusable, err: errors.New("no URL")}
	if err := recordOfflineMapProbe(ctx, tx, me, upstreamErr); err != nil {
		t.Fatal(err)
	}
	if got := load(); !slices.Equal(keys(got), []string{peer}) {
		t.Fatalf("entries after an unusable upstream = %v, want only %s", keys(got), peer)
	}
	if err := recordOfflineMapProbe(ctx, tx, me, scratchErr); err != nil {
		t.Fatal(err)
	}

	// A success removes the own entry and keeps the peer's.
	if err := recordOfflineMapProbe(ctx, tx, me, nil); err != nil {
		t.Fatal(err)
	}
	if got := load(); !slices.Equal(keys(got), []string{peer}) {
		t.Fatalf("entries after success = %v, want only %s", keys(got), peer)
	}
}
