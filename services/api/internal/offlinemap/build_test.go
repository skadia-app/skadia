package offlinemap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RoaringBitmap/roaring/roaring64"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

// buildFixture is a synthetic upstream with one build holding four cells up
// to zoom 10, and an area across them.
type buildFixture struct {
	f     *fakeUpstream
	u     *Upstream
	sleep *sleepLog
	synth synthArchive
	area  AreaSpec // detail 10
	cells []CellID // CellsOf(area)
	dir   string
}

var fixtureCells = []CellID{{33, 22}, {34, 22}, {33, 23}, {34, 23}}

func newBuildFixture(t *testing.T) *buildFixture {
	t.Helper()
	fx := &buildFixture{f: newFakeUpstream(t), dir: t.TempDir()}
	fx.synth = buildSynthArchive(t, synthOptions{cells: fixtureCells, maxZoom: 10, leafSize: 40})
	fx.f.set(day(0), fx.synth.data)
	fx.u, _, fx.sleep = testUpstream(t, fx.f, testNow)
	fx.area = mustArea(t, "area", mustBbox(t, 8.1, 43.9, 13.7, 48.5), 10)
	fx.cells = CellsOf(fx.area)
	if len(fx.cells) != 4 {
		t.Fatalf("fixture area touches %v", fx.cells)
	}
	for _, c := range fx.cells {
		if !containsCell(fixtureCells, c) {
			t.Fatalf("fixture area touches cell %v without data", c)
		}
	}
	return fx
}

func containsCell(cells []CellID, c CellID) bool {
	for _, x := range cells {
		if x == c {
			return true
		}
	}
	return false
}

func (fx *buildFixture) open(t *testing.T) *Source {
	t.Helper()
	src, err := fx.u.Open(context.Background(), day(0))
	if err != nil {
		t.Fatal(err)
	}
	return src
}

func (fx *buildFixture) tempPath(t *testing.T, target Target) string {
	t.Helper()
	name, ok := TempFileName(target, "job-1")
	if !ok {
		t.Fatal("temp name")
	}
	return filepath.Join(fx.dir, name)
}

// checkArchive opens the archive at path and checks that it holds exactly
// the tiles of relevance with the source's bytes.
func checkArchive(t *testing.T, path string, synth synthArchive, relevance *roaring64.Bitmap, bound *roaring64.Bitmap) pmtiles.HeaderV3 {
	t.Helper()
	obj, err := OpenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	a, err := OpenArchive(context.Background(), "check", obj)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	dirs := NewDirCache(0)
	it := bound.Iterator()
	var present uint64
	for it.HasNext() {
		id := it.Next()
		got, ok, err := a.Tile(context.Background(), id, dirs)
		if err != nil {
			t.Fatal(err)
		}
		want, inSource := synth.tiles[id]
		if relevance.Contains(id) && inSource {
			if !ok || !bytes.Equal(got, want) {
				z, x, y := pmtiles.IDToZxy(id)
				t.Fatalf("tile %d/%d/%d: present %v, bytes equal %v", z, x, y, ok, bytes.Equal(got, want))
			}
			present++
		} else if ok {
			z, x, y := pmtiles.IDToZxy(id)
			t.Fatalf("tile %d/%d/%d outside the relevance set is stored", z, x, y)
		}
	}
	if present == 0 {
		t.Fatal("no tile checked")
	}
	return a.Header()
}

func TestBuildCellFromUpstream(t *testing.T) {
	fx := newBuildFixture(t)
	src := fx.open(t)
	ctx := context.Background()
	c := fx.cells[0]
	spec := CellSpec{Cell: c, Inputs: []AreaSpec{fx.area}}
	rel := spec.Relevance()
	plan, err := PrepareCell(ctx, src, CellTarget(c), rel)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Contents >= plan.Tiles {
		t.Fatalf("no deduplicated contents: %d contents for %d tiles", plan.Contents, plan.Tiles)
	}
	path := fx.tempPath(t, CellTarget(c))
	var lastDone, lastTotal atomic.Int64
	res, err := plan.Write(ctx, path, func(done, total int64) { lastDone.Store(done); lastTotal.Store(total) })
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if uint64(st.Size()) != plan.FileBytes || res.FileBytes != plan.FileBytes {
		t.Fatalf("file %d bytes, plan %d", st.Size(), plan.FileBytes)
	}
	if lastDone.Load() != lastTotal.Load() || lastTotal.Load() != st.Size() {
		t.Fatalf("progress ended at %d of %d", lastDone.Load(), lastTotal.Load())
	}
	h := checkArchive(t, path, fx.synth, rel, CellBitmap(c, MaxTileZoom))
	// The estimate is the file minus header and directories.
	dirs := uint64(pmtiles.HeaderV3LenBytes) + h.RootLength + h.MetadataLength + h.LeafDirectoryLength
	if plan.TileBytes != uint64(st.Size())-dirs || plan.DirBytes != h.RootLength+h.LeafDirectoryLength || plan.MetadataBytes != h.MetadataLength {
		t.Fatalf("estimate %+v, file %d with %d bytes of header and directories", plan.TargetEstimate, st.Size(), dirs)
	}
	if h.MinZoom != 7 || h.MaxZoom != 10 || !h.Clustered || h.TileCompression != pmtiles.Gzip {
		t.Fatalf("header %+v", h)
	}
	if h.AddressedTilesCount != plan.Tiles || h.TileContentsCount != plan.Contents {
		t.Fatalf("header counts %d/%d, plan %d/%d", h.AddressedTilesCount, h.TileContentsCount, plan.Tiles, plan.Contents)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if v := metadataOf(t, b)["version"]; v != "4.15.2" {
		t.Fatalf("metadata version %v", v)
	}
	if res.Build != day(0) || res.Schema.Major != SchemaMajor {
		t.Fatalf("result %+v", res)
	}
	// The one-pass estimate gives the same figures as the plan.
	est, err := Estimate(ctx, fx.open(t), EstimateRequest{Cells: []CellSpec{spec}})
	if err != nil {
		t.Fatal(err)
	}
	if len(est.Targets) != 1 || est.Targets[0] != plan.TargetEstimate {
		t.Fatalf("estimate %+v, plan %+v", est.Targets, plan.TargetEstimate)
	}
	if _, _, maxInflight := fx.f.stats(); maxInflight > DefaultUpstreamSlots {
		t.Fatalf("%d concurrent requests", maxInflight)
	}
}

func TestBuildOverview(t *testing.T) {
	fx := newBuildFixture(t)
	plan, err := PrepareCell(context.Background(), fx.open(t), OverviewTarget, OverviewRelevance())
	if err != nil {
		t.Fatal(err)
	}
	path := fx.tempPath(t, OverviewTarget)
	if _, err := plan.Write(context.Background(), path, nil); err != nil {
		t.Fatal(err)
	}
	h := checkArchive(t, path, fx.synth, OverviewRelevance(), OverviewRelevance())
	if h.MinZoom != 0 || h.MaxZoom != 6 || plan.Tiles != zoomStart(7) || h.MinLonE7 != -1800000000 {
		t.Fatalf("overview header %+v, %d tiles", h, plan.Tiles)
	}
}

func TestBuildConcurrencyWithinUpstreamSlots(t *testing.T) {
	fx := newBuildFixture(t)
	defer func(p, b, r uint64) { maxPieceBytes, leafBatchBytes, leafRequestBytes = p, b, r }(maxPieceBytes, leafBatchBytes, leafRequestBytes)
	maxPieceBytes, leafBatchBytes, leafRequestBytes = 2<<10, 1<<10, 1<<10
	fx.f.mu.Lock()
	fx.f.delay = 3 * time.Millisecond
	fx.f.mu.Unlock()
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for _, c := range fx.cells {
		wg.Go(func() {
			src, err := fx.u.Open(ctx, day(0))
			if err != nil {
				errs <- err
				return
			}
			plan, err := PrepareCell(ctx, src, CellTarget(c), CellSpec{Cell: c, Inputs: []AreaSpec{fx.area}}.Relevance())
			if err != nil {
				errs <- err
				return
			}
			if _, err := plan.Write(ctx, fx.tempPath(t, CellTarget(c)), nil); err != nil {
				errs <- err
			}
		})
	}
	// A plan estimate shares the same slots.
	wg.Go(func() {
		src, err := fx.u.Open(ctx, day(0))
		if err == nil {
			_, err = Estimate(ctx, src, EstimateRequest{Overview: true, Area: &fx.area})
		}
		if err != nil {
			errs <- err
		}
	})
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	gets, n, maxInflight := fx.f.stats()
	if maxInflight > DefaultUpstreamSlots || maxInflight < 2 {
		t.Fatalf("max %d concurrent requests (%d requests, %d bytes)", maxInflight, gets, n)
	}
	t.Logf("%d requests, %d bytes, at most %d concurrent", gets, n, maxInflight)
}

func TestBuildCancelMidDownloadLeavesNoFile(t *testing.T) {
	fx := newBuildFixture(t)
	src := fx.open(t)
	c := fx.cells[0]
	plan, err := PrepareCell(context.Background(), src, CellTarget(c), CellSpec{Cell: c, Inputs: []AreaSpec{fx.area}}.Relevance())
	if err != nil {
		t.Fatal(err)
	}
	dataStart := int64(src.Header().TileDataOffset)
	started := make(chan struct{})
	var once sync.Once
	fx.f.hook = func(w http.ResponseWriter, r *http.Request, build string) bool {
		start, _, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("Range"), "bytes="), "-")
		if off, _ := strconv.ParseInt(start, 10, 64); off >= dataStart {
			once.Do(func() { close(started) })
			<-r.Context().Done()
			return true
		}
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	path := fx.tempPath(t, CellTarget(c))
	done := make(chan error, 1)
	go func() {
		_, err := plan.Write(ctx, path, nil)
		done <- err
	}()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temp file left: %v", err)
	}
	if left, _ := os.ReadDir(fx.dir); len(left) != 0 {
		t.Fatalf("scratch holds %v", left)
	}
	if len(fx.u.slots) != 0 {
		t.Fatal("a slot leaked")
	}
}

func TestBuildFailsWhenTheBuildIsGone(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace []byte
	}{
		{"404", nil},
		{"replaced by a shorter file", []byte("a different file of another size")},
		{"replaced by a longer file", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newBuildFixture(t)
			src := fx.open(t)
			c := fx.cells[1]
			plan, err := PrepareCell(context.Background(), src, CellTarget(c), CellSpec{Cell: c, Inputs: []AreaSpec{fx.area}}.Relevance())
			if err != nil {
				t.Fatal(err)
			}
			replace := tc.replace
			if strings.Contains(tc.name, "longer") {
				replace = append(bytes.Clone(fx.synth.data), make([]byte, 100)...)
			}
			fx.f.set(day(0), replace)
			path := fx.tempPath(t, CellTarget(c))
			if _, err := plan.Write(context.Background(), path, nil); !errors.Is(err, ErrBuildGone) {
				t.Fatalf("err = %v", err)
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("temp file left")
			}
		})
	}
}

func TestBuildResumesBrokenBody(t *testing.T) {
	fx := newBuildFixture(t)
	src := fx.open(t)
	c := fx.cells[2]
	rel := CellSpec{Cell: c, Inputs: []AreaSpec{fx.area}}.Relevance()
	plan, err := PrepareCell(context.Background(), src, CellTarget(c), rel)
	if err != nil {
		t.Fatal(err)
	}
	dataStart := int64(src.Header().TileDataOffset)
	var broken atomic.Int32
	fx.f.hook = func(w http.ResponseWriter, r *http.Request, build string) bool {
		spec := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
		a, b, _ := strings.Cut(spec, "-")
		start, _ := strconv.ParseInt(a, 10, 64)
		end, _ := strconv.ParseInt(b, 10, 64)
		if start < dataStart || end-start < 64 || !broken.CompareAndSwap(0, 1) {
			return false
		}
		data := fx.synth.data
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.Header().Set("ETag", `"`+build+`"`)
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(data[start : start+(end-start)/2])
		return true // the server closes the connection short of Content-Length
	}
	path := fx.tempPath(t, CellTarget(c))
	if _, err := plan.Write(context.Background(), path, nil); err != nil {
		t.Fatal(err)
	}
	if broken.Load() != 1 || len(fx.sleep.log()) != 1 {
		t.Fatalf("broken bodies %d, sleeps %v", broken.Load(), fx.sleep.log())
	}
	checkArchive(t, path, fx.synth, rel, CellBitmap(c, MaxTileZoom))
}

func TestVerifyRejectsDamagedArchives(t *testing.T) {
	fx := newBuildFixture(t)
	c := fx.cells[0]
	plan, err := PrepareCell(context.Background(), fx.open(t), CellTarget(c), CellSpec{Cell: c, Inputs: []AreaSpec{fx.area}}.Relevance())
	if err != nil {
		t.Fatal(err)
	}
	path := fx.tempPath(t, CellTarget(c))
	if _, err := plan.Write(context.Background(), path, nil); err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := VerifyExpect{Tiles: plan.Tiles, Entries: plan.layout.header.TileEntriesCount, TileBytes: plan.TileBytes, FileBytes: plan.FileBytes}
	if err := VerifyArchive(context.Background(), path, want); err != nil {
		t.Fatal(err)
	}
	h, _ := pmtiles.DeserializeHeader(good)
	damaged := map[string][]byte{
		"truncated":       good[:len(good)-10],
		"truncated tile":  good[:len(good)-1],
		"no tile data":    good[:h.TileDataOffset],
		"magic":           append([]byte("XMTiles"), good[7:]...),
		"root directory":  flip(good, int(h.RootOffset)+3),
		"last tile bytes": flip(good, len(good)-3),
	}
	for name, b := range damaged {
		p := filepath.Join(t.TempDir(), "damaged")
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		w := want
		if len(b) != len(good) {
			w.FileBytes = uint64(len(b)) // the size alone must not be the only check
		}
		if err := VerifyArchive(context.Background(), p, w); !errors.Is(err, ErrVerifyFailed) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	// An archive with leaf directories: the synthetic source itself.
	src := fx.open(t)
	sh := src.Header()
	srcPath := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(srcPath, fx.synth.data, 0o644); err != nil {
		t.Fatal(err)
	}
	srcWant := VerifyExpect{Tiles: sh.AddressedTilesCount, Entries: sh.TileEntriesCount, TileBytes: sh.TileDataLength, FileBytes: uint64(len(fx.synth.data))}
	if sh.LeafDirectoryLength == 0 {
		t.Fatal("source without leaves")
	}
	if err := VerifyArchive(context.Background(), srcPath, srcWant); err != nil {
		t.Fatal(err)
	}
	for _, at := range []int{int(sh.LeafDirectoryOffset) + 20, int(sh.LeafDirectoryOffset+sh.LeafDirectoryLength) - 4} {
		if err := os.WriteFile(srcPath, flip(fx.synth.data, at), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := VerifyArchive(context.Background(), srcPath, srcWant); !errors.Is(err, ErrVerifyFailed) {
			t.Fatalf("leaf byte %d flipped: err = %v", at, err)
		}
	}
	other := want
	other.Tiles++
	if err := VerifyArchive(context.Background(), path, other); !errors.Is(err, ErrVerifyFailed) {
		t.Fatalf("tile count: err = %v", err)
	}
}

func flip(b []byte, i int) []byte {
	out := bytes.Clone(b)
	out[i] ^= 0xff
	return out
}

func TestShrinkFromLocalArchiveReadsNoUpstreamByte(t *testing.T) {
	fx := newBuildFixture(t)
	ctx := context.Background()
	c := fx.cells[3]
	sub := mustArea(t, "sub", mustBbox(t, 9.0, 44.5, 12.0, 47.0), 10)
	inputs := []AreaSpec{fx.area, sub}
	full := CellSpec{Cell: c, Inputs: inputs}
	plan, err := PrepareCell(ctx, fx.open(t), CellTarget(c), full.Relevance())
	if err != nil {
		t.Fatal(err)
	}
	storeDir := t.TempDir()
	store, err := NewLocalStore(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ScratchDir(storeDir), 0o755); err != nil {
		t.Fatal(err)
	}
	built := filepath.Join(ScratchDir(storeDir), "6-x.job.tmp")
	if _, err := plan.Write(ctx, built, nil); err != nil {
		t.Fatal(err)
	}
	key := Key{Cell: c, Build: day(0), Rev: 1}.String()
	if err := store.Put(ctx, key, built); err != nil {
		t.Fatal(err)
	}

	// The area is removed and the subdivision lowered to zoom 9.
	lowered := sub
	lowered.MaxZoom = 9
	shrunk := CellSpec{Cell: c, Inputs: []AreaSpec{lowered}}
	if !ShrinkableFrom(shrunk.InputRefs(), full.InputRefs()) {
		t.Fatal("not shrinkable")
	}
	gets, n, _ := fx.f.stats()
	obj, err := store.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer obj.Close()
	src, err := OpenObjectSource(ctx, obj, day(0))
	if err != nil {
		t.Fatal(err)
	}
	if src.Upstream() || src.Build() != day(0) {
		t.Fatal("source kind")
	}
	rel := shrunk.Relevance()
	splan, err := PrepareCell(ctx, src, CellTarget(c), rel)
	if err != nil {
		t.Fatal(err)
	}
	path := fx.tempPath(t, CellTarget(c))
	if _, err := splan.Write(ctx, path, nil); err != nil {
		t.Fatal(err)
	}
	if g2, n2, _ := fx.f.stats(); g2 != gets || n2 != n {
		t.Fatalf("shrink read upstream: %d requests, %d bytes", g2-gets, n2-n)
	}
	h := checkArchive(t, path, fx.synth, rel, CellBitmap(c, MaxTileZoom))
	if h.MaxZoom != 9 {
		t.Fatalf("max zoom %d", h.MaxZoom)
	}
	// The shrunk archive equals one cut from upstream directly.
	direct, err := PrepareCell(ctx, fx.open(t), CellTarget(c), rel)
	if err != nil {
		t.Fatal(err)
	}
	if direct.TileBytes != splan.TileBytes || direct.Tiles != splan.Tiles || direct.FileBytes != splan.FileBytes {
		t.Fatalf("shrunk %+v, direct %+v", splan.TargetEstimate, direct.TargetEstimate)
	}
}

func TestEstimateOnePass(t *testing.T) {
	fx := newBuildFixture(t)
	defer func(b, r uint64) { leafBatchBytes, leafRequestBytes = b, r }(leafBatchBytes, leafRequestBytes)
	leafBatchBytes, leafRequestBytes = 600, 900 // several batches and requests
	ctx := context.Background()
	other := mustArea(t, "other", mustBbox(t, 5.7, 47.0, 9.0, 48.5), 9)
	var specs []CellSpec
	for _, c := range fx.cells {
		inputs := []AreaSpec{fx.area}
		if containsCell(CellsOf(other), c) {
			inputs = append(inputs, other)
		}
		specs = append(specs, CellSpec{Cell: c, Inputs: inputs})
	}
	area15 := fx.area
	area15.MaxZoom = 15
	src := fx.open(t)
	fx.f.mu.Lock()
	fx.f.ranges = nil
	fx.f.mu.Unlock()
	est, err := Estimate(ctx, src, EstimateRequest{Overview: true, Cells: specs, Area: &area15})
	if err != nil {
		t.Fatal(err)
	}
	// Every leaf byte was read once.
	h := src.Header()
	leafLo, leafHi := int64(h.LeafDirectoryOffset), int64(h.LeafDirectoryOffset+h.LeafDirectoryLength)
	fx.f.mu.Lock()
	ranges := fx.f.ranges
	fx.f.mu.Unlock()
	read := map[int64]bool{}
	for _, r := range ranges {
		if r[0] < leafLo || r[1] >= leafHi {
			t.Fatalf("estimate read [%d, %d] outside the leaf section", r[0], r[1])
		}
		for b := r[0]; b <= r[1]; b++ {
			if read[b] {
				t.Fatalf("leaf byte %d read twice", b)
			}
			read[b] = true
		}
	}
	if len(ranges) < 2 {
		t.Fatalf("%d leaf requests", len(ranges))
	}
	// Per target the same figures as a plan of it alone.
	if len(est.Targets) != 1+len(specs) || !est.Targets[0].Target.Overview {
		t.Fatalf("targets %+v", est.Targets)
	}
	for i, spec := range specs {
		plan, err := PrepareCell(ctx, fx.open(t), CellTarget(spec.Cell), spec.Relevance())
		if err != nil {
			t.Fatal(err)
		}
		if got := est.Targets[i+1]; got != plan.TargetEstimate {
			t.Fatalf("cell %v: estimate %+v, plan %+v", spec.Cell, got, plan.TargetEstimate)
		}
	}
	// By detail level: the area's own tiles, deduplicated per cell.
	for z := 7; z <= 15; z++ {
		var want uint64
		for _, c := range CellsOf(area15) {
			seen := map[string]bool{}
			for id := range idsOf(roaring64.And(AreaCover(area15, z), CellBitmap(c, MaxTileZoom))) {
				stored, ok := fx.synth.tiles[id]
				if !ok {
					continue
				}
				tz, tx, ty := pmtiles.IDToZxy(id)
				if key := synthContent(tz, tx, ty); !seen[key] {
					seen[key] = true
					want += uint64(len(stored))
				}
			}
		}
		if est.AreaByZoom[z] != want {
			t.Fatalf("z%d: %d bytes, want %d", z, est.AreaByZoom[z], want)
		}
	}
	if est.AreaByZoom[10] == 0 || est.AreaByZoom[15] != est.AreaByZoom[10] {
		t.Fatalf("by zoom %v (the source ends at zoom 10)", est.AreaByZoom)
	}
}

func idsOf(b *roaring64.Bitmap) map[uint64]struct{} {
	out := make(map[uint64]struct{}, b.GetCardinality())
	it := b.Iterator()
	for it.HasNext() {
		out[it.Next()] = struct{}{}
	}
	return out
}

func TestPrepareCellRejects(t *testing.T) {
	fx := newBuildFixture(t)
	src := fx.open(t)
	if _, err := PrepareCell(context.Background(), src, CellTarget(fx.cells[0]), roaring64.New()); !errors.Is(err, ErrNothingToBuild) {
		t.Fatalf("empty: err = %v", err)
	}
	foreign := CellBitmap(fx.cells[1], 8)
	if _, err := PrepareCell(context.Background(), src, CellTarget(fx.cells[0]), foreign); err == nil {
		t.Fatal("relevance of another cell accepted")
	}
	est, err := Estimate(context.Background(), src, EstimateRequest{Cells: []CellSpec{{Cell: CellID{0, 0}, Inputs: []AreaSpec{fx.area}}}})
	if err != nil || len(est.Targets) != 1 || !est.Targets[0].Empty {
		t.Fatalf("estimate of an untouched cell: %+v, %v", est.Targets, err)
	}
}

func TestSplitPieces(t *testing.T) {
	ranges := []pmtiles.OverfetchRange{
		{Rng: pmtiles.SrcDstRange{SrcOffset: 100, DstOffset: 0, Length: 70},
			CopyDiscards: []pmtiles.CopyDiscard{{Wanted: 25, Discard: 5}, {Wanted: 30, Discard: 3}, {Wanted: 7}}},
		{Rng: pmtiles.SrcDstRange{SrcOffset: 1000, DstOffset: 62, Length: 4}, CopyDiscards: []pmtiles.CopyDiscard{{Wanted: 4}}},
	}
	pieces := splitPieces(ranges, 20)
	var wanted uint64
	dst := map[uint64]uint64{} // dst offset -> src offset of every wanted byte
	for _, p := range pieces {
		if p.length > 20 {
			t.Fatalf("piece of %d bytes", p.length)
		}
		if last := p.ops[len(p.ops)-1]; last.Discard != 0 {
			t.Fatalf("piece ends with a skip: %+v", p)
		}
		var n uint64
		s, d := p.src, p.dst
		for _, op := range p.ops {
			for i := range op.Wanted {
				dst[d+i] = s + i
			}
			s += op.Wanted + op.Discard
			d += op.Wanted
			n += op.Wanted + op.Discard
			wanted += op.Wanted
		}
		if n != p.length {
			t.Fatalf("piece length %d, ops %d", p.length, n)
		}
	}
	if wanted != 66 || len(dst) != 66 {
		t.Fatalf("wanted %d bytes", wanted)
	}
	// Source offsets as the unsplit ranges place them.
	want := map[uint64]uint64{}
	for i := range uint64(25) {
		want[i] = 100 + i
	}
	for i := range uint64(30) {
		want[25+i] = 130 + i
	}
	for i := range uint64(7) {
		want[55+i] = 163 + i
	}
	for i := range uint64(4) {
		want[62+i] = 1000 + i
	}
	for d, s := range want {
		if dst[d] != s {
			t.Fatalf("dst %d from src %d, want %d", d, dst[d], s)
		}
	}
}

func TestTempFileName(t *testing.T) {
	for _, tc := range []Target{OverviewTarget, CellTarget(CellID{33, 22}), CellTarget(CellID{0, 63})} {
		name, ok := TempFileName(tc, "7f3a-b_2")
		if !ok || strings.HasSuffix(name, ".pmtiles") || strings.Contains(name, "/") {
			t.Fatalf("%v: %q", tc, name)
		}
		got, job, ok := ParseTempFileName(name)
		if !ok || got != tc || job != "7f3a-b_2" {
			t.Fatalf("%q parsed to %v %q %v", name, got, job, ok)
		}
		if p, err := ParseTarget(tc.String()); err != nil || p != tc {
			t.Fatalf("ParseTarget(%q) = %v, %v", tc.String(), p, err)
		}
	}
	for _, job := range []string{"", "a/b", "a.b", strings.Repeat("x", 65)} {
		if _, ok := TempFileName(OverviewTarget, job); ok {
			t.Fatalf("job id %q accepted", job)
		}
	}
	for _, name := range []string{"6-33-22.job.pmtiles", "6-33-22.tmp", "7-1-1.job.tmp", "6-64-0.job.tmp", "6-01-2.job.tmp", "x.job.tmp", "6-1-2.a.b.tmp"} {
		if _, _, ok := ParseTempFileName(name); ok {
			t.Fatalf("%q parsed", name)
		}
	}
}

func TestLookupWindows(t *testing.T) {
	area := mustArea(t, "w", mustBbox(t, 8.1, 43.9, 13.7, 48.5), 12)
	c := CellsOf(area)[0]
	single := roaring64.And(AreaCover(area, 12), CellBitmap(c, MaxTileZoom))
	both := single.Clone()
	both.Or(OverviewRelevance())
	for name, tc := range map[string]struct {
		bm      *roaring64.Bitmap
		narrow  bool
		windows int
	}{
		"one cell":          {single, true, 6},
		"overview and cell": {both, true, 7},
		"several cells":     {AreaCover(area, 12), false, 6},
		"overview only":     {OverviewRelevance(), true, 1},
	} {
		ws := lookupWindows(tc.bm)
		if len(ws) != tc.windows {
			t.Fatalf("%s: %d windows %v", name, len(ws), ws)
		}
		for k, w := range ws {
			if w.lo >= w.hi || (k > 0 && ws[k-1].hi > w.lo) {
				t.Fatalf("%s: windows %v", name, ws)
			}
			if z, _, _ := pmtiles.IDToZxy(w.lo); z > CellZoom && tc.narrow && w.hi-w.lo > uint64(1)<<(2*(z-CellZoom)) {
				t.Fatalf("%s: window %v wider than a cell", name, w)
			}
		}
		it := tc.bm.Iterator()
		for it.HasNext() {
			id := it.Next()
			in := false
			for _, w := range ws {
				in = in || (id >= w.lo && id < w.hi)
			}
			if !in {
				t.Fatalf("%s: member %d outside %v", name, id, ws)
			}
		}
	}
	if lookupWindows(roaring64.New()) != nil {
		t.Fatal("windows of an empty set")
	}
}
