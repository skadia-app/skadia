package offlinemap

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

func writeLegacy(t *testing.T, data []byte) string {
	t.Helper()
	dir := t.TempDir()
	if data != nil {
		if err := os.WriteFile(filepath.Join(dir, LegacyFileName), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLegacyPath(t *testing.T) {
	if LegacyPath("") != "" {
		t.Fatal("empty tiles dir has a legacy path")
	}
	if got := LegacyPath("/data/tiles"); got != "/data/tiles/basemap.pmtiles" {
		t.Fatalf("LegacyPath = %q", got)
	}
}

func TestCheckLegacyFile(t *testing.T) {
	ctx := context.Background()
	valid := legacyArchive(t)

	dir := writeLegacy(t, valid)
	info, err := CheckLegacyFile(ctx, LegacyPath(dir))
	if err != nil {
		t.Fatalf("valid: %v", err)
	}
	if info.Size != int64(len(valid)) || info.Header.MaxZoom != 2 || info.Path != LegacyPath(dir) {
		t.Fatalf("info = %+v", info)
	}
	if !strings.HasPrefix(info.ID(), "legacy:") || !strings.HasPrefix(info.Rev(), "l") {
		t.Fatalf("ID %q Rev %q", info.ID(), info.Rev())
	}
	if want := "l" + strconv.FormatInt(info.ModTime.UnixNano(), 10) + "-" + strconv.FormatInt(info.Size, 10) + "." + strconv.Itoa(OutputVersion); info.Rev() != want {
		t.Fatalf("Rev = %q, want %q", info.Rev(), want)
	}

	if _, err := CheckLegacyFile(ctx, LegacyPath(writeLegacy(t, nil))); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := CheckLegacyFile(ctx, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no tiles dir: %v", err)
	}
	for name, data := range map[string][]byte{
		"empty":     {},
		"garbage":   []byte(strings.Repeat("x", 200)),
		"truncated": valid[:len(valid)-3],
		"header":    valid[:pmtiles.HeaderV3LenBytes],
	} {
		if _, err := CheckLegacyFile(ctx, LegacyPath(writeLegacy(t, data))); !errors.Is(err, ErrInvalidArchive) {
			t.Errorf("%s: %v, want ErrInvalidArchive", name, err)
		}
	}

	// A directory in place of the file.
	dirInPlace := t.TempDir()
	if err := os.Mkdir(LegacyPath(dirInPlace), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckLegacyFile(ctx, LegacyPath(dirInPlace)); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("directory: %v", err)
	}

	// Raster tiles and unsupported tile compression cannot be served.
	for name, mutate := range map[string]func(*pmtiles.HeaderV3){
		"raster": func(h *pmtiles.HeaderV3) { h.TileType = pmtiles.Png },
		"brotli": func(h *pmtiles.HeaderV3) { h.TileCompression = pmtiles.Brotli },
	} {
		data := legacyArchive(t)
		h, err := pmtiles.DeserializeHeader(data)
		if err != nil {
			t.Fatal(err)
		}
		mutate(&h)
		copy(data, pmtiles.SerializeHeader(h))
		if _, err := CheckLegacyFile(ctx, LegacyPath(writeLegacy(t, data))); !errors.Is(err, ErrInvalidArchive) {
			t.Errorf("%s: %v, want ErrInvalidArchive", name, err)
		}
	}
}

func TestLegacyArchive(t *testing.T) {
	ctx := context.Background()
	if _, ok := LegacyArchive(ctx, writeLegacy(t, legacyArchive(t))); !ok {
		t.Fatal("valid archive not reported")
	}
	if _, ok := LegacyArchive(ctx, writeLegacy(t, []byte("pmtiles"))); ok {
		t.Fatal("invalid archive reported")
	}
	if _, ok := LegacyArchive(ctx, ""); ok {
		t.Fatal("archive reported without a tiles directory")
	}
}

func TestLegacyTracker_ChecksAtMostEveryInterval(t *testing.T) {
	dir := writeLegacy(t, legacyArchive(t))
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	var changed []string
	tr := &legacyTracker{path: LegacyPath(dir), interval: LegacyCheckInterval, now: clock.Now,
		onChange: func(old LegacyInfo) { changed = append(changed, old.ID()) }}
	ctx := context.Background()
	first, ok := tr.get(ctx)
	if !ok {
		t.Fatal("valid file not reported")
	}
	if err := os.Remove(LegacyPath(dir)); err != nil {
		t.Fatal(err)
	}
	clock.Advance(LegacyCheckInterval)
	if _, ok := tr.get(ctx); !ok {
		t.Fatal("file re-checked before the interval passed")
	}
	clock.Advance(time.Millisecond)
	if _, ok := tr.get(ctx); ok {
		t.Fatal("removed file still reported")
	}
	if len(changed) != 1 || changed[0] != first.ID() {
		t.Fatalf("onChange calls = %v", changed)
	}
	// A cancelled request does not mark a restored file invalid.
	if err := os.WriteFile(LegacyPath(dir), legacyArchive(t), 0o644); err != nil {
		t.Fatal(err)
	}
	clock.Advance(LegacyCheckInterval + time.Millisecond)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, ok := tr.get(cctx); !ok {
		t.Fatal("restored file not reported under a cancelled context")
	}
	var nilTracker *legacyTracker
	if _, ok := nilTracker.get(ctx); ok {
		t.Fatal("nil tracker reported a file")
	}
}
