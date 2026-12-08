package dem

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
)

// demTestServer serves cell tiles by the cell part of the object key
// ("N47_00_E011_00"); handler decides per key.
func demTestServer(t *testing.T, h func(key string, w http.ResponseWriter, r *http.Request)) (*httptest.Server, *httpfetch.Client, func() map[string]int) {
	t.Helper()
	var mu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Base(r.URL.Path)
		key := strings.TrimSuffix(strings.TrimPrefix(name, "Copernicus_DSM_COG_10_"), "_DEM.tif")
		mu.Lock()
		hits[key]++
		mu.Unlock()
		h(key, w, r)
	}))
	t.Cleanup(srv.Close)
	client := httpfetch.New(httpfetch.Options{
		AllowedHosts: []string{"127.0.0.1"},
		TLSConfig:    srv.Client().Transport.(*http.Transport).TLSClientConfig,
	})
	return srv, client, func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		out := map[string]int{}
		maps.Copy(out, hits)
		return out
	}
}

func testDEMConfig(t *testing.T, srv *httptest.Server, client *httpfetch.Client) DEMSourceConfig {
	t.Helper()
	dir := t.TempDir()
	return DEMSourceConfig{
		ID: "glo30", BaseURL: srv.URL, Client: client,
		OutputDir: filepath.Join(dir, "glo30"), TempDir: filepath.Join(dir, "glo30_tiles"),
		SkipDiskCheck: true,
	}
}

func TestDownloadCellsOutcomes(t *testing.T) {
	srv, client, hits := demTestServer(t, func(key string, w http.ResponseWriter, r *http.Request) {
		switch key {
		case "N10_00_E010_00": // ocean
			http.NotFound(w, r)
		case "N11_00_E010_00": // server error
			http.Error(w, "boom", http.StatusInternalServerError)
		case "N12_00_E010_00": // forbidden: not "no data"
			http.Error(w, "denied", http.StatusForbidden)
		case "N13_00_E010_00": // not a GeoTIFF: conversion fails (or tool absent)
			_, _ = w.Write([]byte("not a tiff"))
		default:
			t.Errorf("unexpected request for %s", key)
			http.Error(w, "unexpected", http.StatusTeapot)
		}
	})
	cfg := testDEMConfig(t, srv, client)
	if err := os.MkdirAll(cfg.OutputDir, 0o755); err != nil {
		t.Fatal(err)
	}
	present := HGTCell{Lat: 9, Lon: 10}
	if err := os.WriteFile(filepath.Join(cfg.OutputDir, present.FileName()), []byte("hgt"), 0o644); err != nil {
		t.Fatal(err)
	}
	knownOcean := HGTCell{Lat: 8, Lon: 10}
	ts := LoadTileStatus(cfg.OutputDir)
	ts.Set(knownOcean.FileName(), tileStatusOcean)
	if err := ts.Save(); err != nil {
		t.Fatal(err)
	}
	// A file of another tool in TempDir must survive the call.
	if err := os.MkdirAll(cfg.TempDir, 0o755); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(cfg.TempDir, "Copernicus_DSM_COG_10_N50_00_E010_00_DEM.tif")
	if err := os.WriteFile(foreign, []byte("kept"), 0o644); err != nil {
		t.Fatal(err)
	}

	cells := []HGTCell{present, knownOcean, {Lat: 10, Lon: 10}, {Lat: 11, Lon: 10}, {Lat: 12, Lon: 10}, {Lat: 13, Lon: 10}}
	var progressMu sync.Mutex
	var progressMax int64
	results, err := DownloadCells(context.Background(), cfg, cells, func(done, total int64) {
		if total != 4 {
			t.Errorf("progress total = %d, want 4 cells that need a request", total)
		}
		progressMu.Lock()
		progressMax = max(progressMax, done)
		progressMu.Unlock()
	})
	if err != nil {
		t.Fatalf("DownloadCells: %v", err)
	}
	want := []CellOutcome{CellSkipped, CellNoData, CellNoData, CellFailed, CellFailed, CellFailed}
	for i, r := range results {
		if r.Cell != cells[i] {
			t.Fatalf("result %d is for %v", i, r.Cell)
		}
		if r.Outcome != want[i] {
			t.Errorf("%s: outcome %s (err %v), want %s", r.Cell.FileName(), r.Outcome, r.Err, want[i])
		}
		if (r.Outcome == CellFailed) != (r.Err != nil) {
			t.Errorf("%s: outcome %s with err %v", r.Cell.FileName(), r.Outcome, r.Err)
		}
	}
	if progressMax != 4 {
		t.Errorf("progress reached %d, want 4", progressMax)
	}
	h := hits()
	if h["N10_00_E010_00"] != 1 {
		t.Errorf("404 requested %d times, want 1 (no retry)", h["N10_00_E010_00"])
	}
	if h["N11_00_E010_00"] != 2 {
		t.Errorf("500 requested %d times, want 2 (one retry)", h["N11_00_E010_00"])
	}
	if h["N08_00_E010_00"] != 0 {
		t.Error("known ocean cell was requested")
	}

	// The 404 is remembered, failures are not.
	ts = LoadTileStatus(cfg.OutputDir)
	if s, _ := ts.Get(HGTCell{Lat: 10, Lon: 10}.FileName()); s != tileStatusOcean {
		t.Errorf("404 cell status %q, want ocean", s)
	}
	for _, c := range []HGTCell{{Lat: 11, Lon: 10}, {Lat: 12, Lon: 10}, {Lat: 13, Lon: 10}} {
		if s, ok := ts.Get(c.FileName()); ok && s == tileStatusOcean {
			t.Errorf("failed cell %s recorded as ocean", c.FileName())
		}
		if _, err := os.Stat(filepath.Join(cfg.OutputDir, c.FileName())); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("failed cell %s left an HGT file", c.FileName())
		}
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Errorf("foreign file in TempDir removed: %v", err)
	}
	if entries, _ := os.ReadDir(cfg.TempDir); len(entries) != 1 {
		t.Errorf("TempDir has %d entries after the call, want only the foreign file", len(entries))
	}

	// The legacy wrapper counts the same outcomes.
	res, err := DownloadMissingTiles(context.Background(), cfg, cells[:3], nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != 1 || res.OceanSkip != 2 || res.Failed != 0 {
		t.Fatalf("legacy result = %+v", res)
	}
}

// makeTestGeoTIFF converts a tiny ASCII grid covering cell into a GeoTIFF.
func makeTestGeoTIFF(t *testing.T, cell HGTCell) []byte {
	t.Helper()
	dir := t.TempDir()
	asc := filepath.Join(dir, "in.asc")
	content := "ncols 2\nnrows 2\nxllcorner " + strconv.Itoa(cell.Lon) + "\nyllcorner " + strconv.Itoa(cell.Lat) +
		"\ncellsize 0.5\n100 200\n300 400\n"
	if err := os.WriteFile(asc, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	tif := filepath.Join(dir, "in.tif")
	if out, err := exec.Command("gdal_translate", "-q", "-of", "GTiff", "-a_srs", "EPSG:4326", asc, tif).CombinedOutput(); err != nil {
		t.Skipf("gdal_translate cannot build a test GeoTIFF: %v: %s", err, out)
	}
	b, err := os.ReadFile(tif)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDownloadCellsConvertsAtomically(t *testing.T) {
	if _, err := exec.LookPath("gdal_translate"); err != nil {
		t.Skip("gdal_translate not found in PATH; conversion test needs it")
	}
	cell := HGTCell{Lat: 47, Lon: 11}
	tif := makeTestGeoTIFF(t, cell)
	srv, client, _ := demTestServer(t, func(_ string, w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(tif)
	})
	cfg := testDEMConfig(t, srv, client)

	results, err := DownloadCells(context.Background(), cfg, []HGTCell{cell}, nil)
	if err != nil {
		t.Fatalf("DownloadCells: %v", err)
	}
	r := results[0]
	if r.Outcome != CellDownloaded || r.Err != nil {
		t.Fatalf("result = %+v", r)
	}
	info, err := os.Stat(filepath.Join(cfg.OutputDir, cell.FileName()))
	if err != nil {
		t.Fatalf("HGT file missing: %v", err)
	}
	if info.Size() != 3601*3601*2 || r.Bytes != info.Size() {
		t.Fatalf("HGT size %d, result bytes %d", info.Size(), r.Bytes)
	}
	if entries, _ := os.ReadDir(cfg.TempDir); len(entries) != 0 {
		t.Fatalf("TempDir not cleaned: %d entries", len(entries))
	}
	// A second call skips the present cell.
	results, err = DownloadCells(context.Background(), cfg, []HGTCell{cell}, nil)
	if err != nil || results[0].Outcome != CellSkipped {
		t.Fatalf("second call: %+v %v", results, err)
	}
}

func TestDownloadCellsCancelled(t *testing.T) {
	srv, client, _ := demTestServer(t, func(_ string, w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	})
	cfg := testDEMConfig(t, srv, client)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	results, err := DownloadCells(ctx, cfg, []HGTCell{{Lat: 1, Lon: 1}, {Lat: 2, Lon: 2}}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	for _, r := range results {
		if r.Outcome != CellFailed {
			t.Fatalf("%s: %s after cancel, want failed", r.Cell.FileName(), r.Outcome)
		}
	}
	ts := LoadTileStatus(cfg.OutputDir)
	if ts.HasManifest() {
		t.Fatal("cancelled cells were recorded in the manifest")
	}
}
