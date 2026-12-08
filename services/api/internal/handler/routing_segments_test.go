package handler

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
)

// segmentTestArea is an area row of the segment build tests.
func segmentTestArea(id, label string, sources ...string) geodata.Area {
	return geodata.Area{
		ID: id, Kind: geodata.AreaKindCatalog, Label: label,
		BBox:      geodata.BBox{MinLon: 10, MinLat: 40, MaxLon: 11, MaxLat: 41},
		Features:  []geodata.Feature{geodata.FeatureOSMData},
		SourceIDs: sources,
	}
}

func TestSegmentBuildSources(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `DELETE FROM geo_areas`); err != nil {
		t.Fatalf("clear areas: %v", err)
	}

	dirs := geodata.Dirs{OSM: t.TempDir()}
	write := func(source string, data []byte) string {
		path := filepath.Join(dirs.OSM, source+geodata.SourceFileSuffix)
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	srcA := write("seg-src-a", []byte("pbf"))
	write("seg-src-empty", nil)

	deleting := segmentTestArea("seg-deleting", "Deleting", "seg-src-a")
	deleting.RequestedOps = []geodata.Op{geodata.OpDelete}
	for _, a := range []geodata.Area{
		segmentTestArea("seg-one", "One", "seg-src-a"),
		segmentTestArea("seg-two", "Two", "seg-src-a", "seg-src-empty"),
		segmentTestArea("seg-none", "None", "seg-src-missing"),
		deleting,
	} {
		if err := geodata.InsertAreaRow(ctx, tx, a); err != nil {
			t.Fatalf("insert %s: %v", a.ID, err)
		}
	}

	t.Run("all areas", func(t *testing.T) {
		labels, files, err := segmentBuildSources(ctx, tx, dirs, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(labels, []string{"One", "Two"}) || !slices.Equal(files, []string{srcA}) {
			t.Fatalf("labels = %v files = %v, want [One Two] and the one source file", labels, files)
		}
	})

	t.Run("named areas", func(t *testing.T) {
		labels, files, err := segmentBuildSources(ctx, tx, dirs, []string{"seg-two", "seg-none"})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(labels, []string{"Two"}) || !slices.Equal(files, []string{srcA}) {
			t.Fatalf("labels = %v files = %v, want [Two] and the one source file", labels, files)
		}
	})

	t.Run("unknown area", func(t *testing.T) {
		_, _, err := segmentBuildSources(ctx, tx, dirs, []string{"seg-one", "seg-unknown"})
		var unknown unknownAreaError
		if !errors.As(err, &unknown) || string(unknown) != "seg-unknown" {
			t.Fatalf("err = %v, want unknown area seg-unknown", err)
		}
	})
}
