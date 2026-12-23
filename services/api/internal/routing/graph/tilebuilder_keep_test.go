package graph

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

type fakeInfo struct {
	os.FileInfo
	size int64
	mod  time.Time
}

func (f fakeInfo) Size() int64        { return f.size }
func (f fakeInfo) ModTime() time.Time { return f.mod }

func TestKeepExistingTile(t *testing.T) {
	start := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	older := fakeInfo{size: 10, mod: start.Add(-time.Hour)}
	newer := fakeInfo{size: 10, mod: start.Add(time.Minute)}
	empty := fakeInfo{size: 0, mod: start.Add(time.Minute)}
	for _, tc := range []struct {
		name string
		info os.FileInfo
		opts TileBuildOptions
		keep bool
	}{
		{"existing without force", older, TileBuildOptions{}, true},
		{"existing with force", older, TileBuildOptions{Force: true}, false},
		{"newer than start, force", newer, TileBuildOptions{Force: true, KeepNewerThan: start}, true},
		{"older than start, force", older, TileBuildOptions{Force: true, KeepNewerThan: start}, false},
		{"older than start, no force", older, TileBuildOptions{KeepNewerThan: start}, true},
		{"empty file", empty, TileBuildOptions{KeepNewerThan: start}, false},
	} {
		if got := keepExistingTile(tc.info, tc.opts); got != tc.keep {
			t.Errorf("%s: keep = %v, want %v", tc.name, got, tc.keep)
		}
	}
}

// stopCoverage cancels the build when the first tile starts.
type stopCoverage struct {
	cancel   context.CancelFunc
	preloads atomic.Int32
}

func (s *stopCoverage) SampleWay(orb.LineString) CoverageData { return CoverageData{} }
func (s *stopCoverage) PreloadTile(context.Context, uint32) error {
	s.preloads.Add(1)
	s.cancel()
	return nil
}

// insertTestWay adds a way in an otherwise empty ocean tile and returns the
// tile id and a filter bbox for it.
func insertTestWay(t *testing.T) (uint32, [4]float64) {
	t.Helper()
	pool := testdb.Open(t)
	const wayID = -876543210
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		INSERT INTO osm_ways (osm_id, highway, geom)
		VALUES ($1, 'path', ST_GeomFromText('LINESTRING(-120.6 -45.6, -120.4 -45.4)', 4326))`, wayID); err != nil {
		t.Fatalf("insert way: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM osm_ways WHERE osm_id = $1`, wayID)
	})
	return TileIDFromCoord(-45.5, -120.5), [4]float64{-120.6, -45.6, -120.4, -45.4}
}

// A forced rebuild that is stopped keeps the old tile file.
func TestBuildAllTilesStoppedKeepsOldTile(t *testing.T) {
	pool := testdb.Open(t)
	tileID, bbox := insertTestWay(t)
	dir := t.TempDir()
	path := TileFilePath(dir, tileID)
	if err := os.WriteFile(path, []byte("old tile"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cov := &stopCoverage{cancel: cancel}
	_, err := BuildAllTilesOpts(ctx, pool, dir, nil, cov, TileBuildOptions{FilterBBox: bbox, Force: true, Workers: 1})
	if err == nil {
		t.Fatal("want an error from the stopped build")
	}
	if cov.preloads.Load() != 1 {
		t.Fatalf("tile build started %d times, want 1", cov.preloads.Load())
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "old tile" {
		t.Fatalf("old tile lost: %q %v", got, err)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(matches) != 0 {
		t.Fatalf("temporary files left: %v", matches)
	}
}

// unreadableCoverage stands for coverage files that exist but are damaged.
type unreadableCoverage struct{}

func (unreadableCoverage) SampleWay(orb.LineString) CoverageData { return CoverageData{} }
func (unreadableCoverage) PreloadTile(context.Context, uint32) error {
	return errUnreadableCoverage
}

var errUnreadableCoverage = errors.New("damaged file")

// Without readable coverage a tile would lose its weights, so the old one
// stays.
func TestBuildAllTilesUnreadableCoverageKeepsOldTile(t *testing.T) {
	pool := testdb.Open(t)
	tileID, bbox := insertTestWay(t)
	dir := t.TempDir()
	path := TileFilePath(dir, tileID)
	if err := os.WriteFile(path, []byte("old tile"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := BuildAllTilesOpts(t.Context(), pool, dir, nil, unreadableCoverage{}, TileBuildOptions{FilterBBox: bbox, Force: true, Workers: 1})
	if !errors.Is(err, errUnreadableCoverage) {
		t.Fatalf("err = %v, want the coverage error", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "old tile" {
		t.Fatalf("old tile lost: %q %v", got, err)
	}
}

// A continued build skips a tile written after the stopped build began, also
// with force.
func TestBuildAllTilesKeepsNewerTileWithForce(t *testing.T) {
	pool := testdb.Open(t)
	tileID, bbox := insertTestWay(t)
	dir := t.TempDir()
	path := TileFilePath(dir, tileID)
	start := time.Now().Add(-time.Minute)
	if err := os.WriteFile(path, []byte("built by the stopped run"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cov := &stopCoverage{cancel: cancel}
	var progressed atomic.Int32
	res, err := BuildAllTilesOpts(ctx, pool, dir, nil, cov, TileBuildOptions{
		FilterBBox: bbox, Force: true, KeepNewerThan: start, Workers: 1,
		Progress: func(id uint32, _ string, pct int) {
			if id == tileID && pct == 100 {
				progressed.Add(1)
			}
		},
	})
	if err != nil {
		t.Fatalf("BuildAllTilesOpts: %v", err)
	}
	if len(res) != 0 || cov.preloads.Load() != 0 {
		t.Fatalf("tile was rebuilt: results %d, preloads %d", len(res), cov.preloads.Load())
	}
	if progressed.Load() != 1 {
		t.Fatal("kept tile not reported as done")
	}
}
