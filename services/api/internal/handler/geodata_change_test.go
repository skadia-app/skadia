package handler

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
)

// fakeGeodataReloader records the reloads and version bumps it is told of.
type fakeGeodataReloader struct {
	kinds  []geodata.ReloadKind
	bumped []int64
}

func (f *fakeGeodataReloader) Reload(_ context.Context, k geodata.ReloadKind) error {
	f.kinds = append(f.kinds, k)
	return nil
}

func (f *fakeGeodataReloader) VersionBumped(_ context.Context, v int64) {
	f.bumped = append(f.bumped, v)
}

func TestRecordGeodataChange(t *testing.T) {
	ctx := context.Background()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `DELETE FROM geo_artifacts WHERE kind = $1`, string(geodata.KindBRouterSegment)); err != nil {
		t.Fatal(err)
	}

	segments := t.TempDir()
	rel := &fakeGeodataReloader{}
	h := &Handler{Config: &HandlerConfig{BRouterSegmentsDir: segments}, GeodataReloader: rel}

	before, err := geodata.ReadVersion(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	h.recordGeodataChange(tx, geodataChange{kinds: []geodata.ReloadKind{geodata.ReloadRouting}})
	after, err := geodata.ReadVersion(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if after != before+1 {
		t.Errorf("version %d → %d, want one bump", before, after)
	}
	if !slices.Equal(rel.kinds, []geodata.ReloadKind{geodata.ReloadRouting}) || !slices.Equal(rel.bumped, []int64{after}) {
		t.Errorf("reloads %v, bumps told %v", rel.kinds, rel.bumped)
	}

	// A segment build records the segment files on disk, with no reload.
	if err := os.WriteFile(filepath.Join(segments, "E5_N45.rd5"), []byte("segment"), 0o644); err != nil {
		t.Fatal(err)
	}
	rel.kinds = nil
	h.recordGeodataChange(tx, geodataChange{segments: true})
	rows, err := geodata.ListArtifacts(ctx, tx, geodata.KindBRouterSegment, nil)
	if err != nil {
		t.Fatal(err)
	}
	if a, ok := rows["E5_N45"]; !ok || a.State != geodata.ArtifactPresent || len(rows) != 1 {
		t.Errorf("segment rows = %+v", rows)
	}
	if len(rel.kinds) != 0 || len(rel.bumped) != 2 {
		t.Errorf("segment build: reloads %v, bumps told %v", rel.kinds, rel.bumped)
	}

	// Without a reloader the version is still bumped.
	(&Handler{}).recordGeodataChange(tx, geodataChange{kinds: []geodata.ReloadKind{geodata.ReloadOSM}})
	if v, _ := geodata.ReadVersion(ctx, tx); v != after+2 {
		t.Errorf("version = %d, want %d", v, after+2)
	}
}
