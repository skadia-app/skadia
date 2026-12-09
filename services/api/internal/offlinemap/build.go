package offlinemap

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/RoaringBitmap/roaring/roaring64"
	"github.com/paulmach/orb/maptile"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

const (
	// Overfetch is the share of extra bytes a download may read to merge
	// neighbouring tile ranges into one request.
	Overfetch = 0.05
	// progressStep is how many written bytes pass between progress calls.
	progressStep = 4 << 20
	// tempSuffix ends every file the builder writes in scratch; it never
	// ends in ".pmtiles".
	tempSuffix = ".tmp"
)

// maxPieceBytes bounds the bytes one tile data request reads, so a slot is
// not held for minutes and a broken request is cheap to resume (a variable so
// tests can shrink it).
var maxPieceBytes uint64 = 32 << 20

// ErrNothingToBuild is returned for a cell whose relevance set is empty: no
// input reaches into its tiles, so the cell is removed instead.
var ErrNothingToBuild = errors.New("offlinemap: relevance set is empty")

// Target is an archive the builder writes: the overview or one cell.
type Target struct {
	Overview bool
	Cell     CellID
}

// OverviewTarget is the overview archive.
var OverviewTarget = Target{Overview: true}

// CellTarget returns the target of a cell archive.
func CellTarget(c CellID) Target { return Target{Cell: c} }

// String returns the geo_offline_cells.cell value: "overview" or "6/<x>/<y>".
func (t Target) String() string {
	if t.Overview {
		return OverviewID
	}
	return t.Cell.String()
}

// ParseTarget parses "overview" or a cell id.
func ParseTarget(s string) (Target, error) {
	if s == OverviewID {
		return OverviewTarget, nil
	}
	c, err := ParseCellID(s)
	if err != nil {
		return Target{}, err
	}
	return CellTarget(c), nil
}

// fileStem is the target in a file name: "overview" or "6-<x>-<y>".
func (t Target) fileStem() string {
	if t.Overview {
		return OverviewID
	}
	return strings.ReplaceAll(t.Cell.String(), "/", "-")
}

// validJobID reports whether id can be part of a temp file name.
func validJobID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// TempFileName returns the scratch file name of the archive of t written by
// job jobID: "<cell>.<job id>.tmp" with the cell as "6-<x>-<y>" or
// "overview". It never ends in ".pmtiles". ok is false for a job id that is
// not plain letters, digits, '-' or '_'.
func TempFileName(t Target, jobID string) (string, bool) {
	if !validJobID(jobID) {
		return "", false
	}
	return t.fileStem() + "." + jobID + tempSuffix, true
}

// ParseTempFileName parses a name TempFileName returns, so a clean-up can
// tell which job's file it is.
func ParseTempFileName(name string) (Target, string, bool) {
	rest, ok := strings.CutSuffix(name, tempSuffix)
	if !ok {
		return Target{}, "", false
	}
	stem, job, ok := strings.Cut(rest, ".")
	if !ok || !validJobID(job) {
		return Target{}, "", false
	}
	if stem == OverviewID {
		return OverviewTarget, job, true
	}
	c, err := ParseCellID(strings.ReplaceAll(stem, "-", "/"))
	if err != nil || !strings.HasPrefix(stem, "6-") {
		return Target{}, "", false
	}
	return CellTarget(c), job, true
}

// TargetEstimate is the exact size of one archive cut from a source.
type TargetEstimate struct {
	Target Target
	// Empty is set for a cell whose relevance set is empty (no archive).
	Empty   bool
	MinZoom uint8
	MaxZoom uint8
	// Tiles is the number of addressed tiles (run lengths summed),
	// Contents the number of distinct tile contents stored.
	Tiles    uint64
	Contents uint64
	// TileBytes is the tile data section: the distinct tile contents.
	TileBytes uint64
	// DirBytes is the root and leaf directories, MetadataBytes the
	// compressed metadata; FileBytes the whole file with the header.
	DirBytes      uint64
	MetadataBytes uint64
	FileBytes     uint64
	// DownloadBytes is what a build of the target reads from the source:
	// the tile data in merged ranges (with Overfetch) and LeafBytes, the
	// leaf directories it needs.
	DownloadBytes uint64
	LeafBytes     uint64
}

// archiveLayout is a target's archive before its tile data is copied.
type archiveLayout struct {
	header   pmtiles.HeaderV3
	root     []byte
	metadata []byte
	leaves   []byte
	ranges   []pmtiles.SrcDstRange
	est      TargetEstimate
}

// layoutTarget lays out the archive of t from the source entries of its
// relevance set (sorted by tile id).
func layoutTarget(t Target, src *Source, entries []pmtiles.EntryV3, maxZoom uint8, leafBytes uint64) (archiveLayout, error) {
	reencoded, ranges, tileBytes, addressed, contents := pmtiles.ReencodeEntries(entries)
	metadata, err := gzipBest(src.metadata)
	if err != nil {
		return archiveLayout{}, err
	}
	rootTarget := max(4096, openBlockBytes-pmtiles.HeaderV3LenBytes-len(metadata))
	root, leaves, _, err := pmtiles.BuildDirectories(reencoded, rootTarget, pmtiles.Gzip)
	if err != nil {
		return archiveLayout{}, err
	}
	h := pmtiles.HeaderV3{
		SpecVersion:         3,
		AddressedTilesCount: addressed,
		TileEntriesCount:    uint64(len(reencoded)),
		TileContentsCount:   contents,
		Clustered:           true,
		InternalCompression: pmtiles.Gzip,
		TileCompression:     src.header.TileCompression,
		TileType:            src.header.TileType,
		MaxZoom:             maxZoom,
	}
	off := uint64(pmtiles.HeaderV3LenBytes)
	h.RootOffset, h.RootLength = off, uint64(len(root))
	off += h.RootLength
	h.MetadataOffset, h.MetadataLength = off, uint64(len(metadata))
	off += h.MetadataLength
	h.LeafDirectoryOffset, h.LeafDirectoryLength = off, uint64(len(leaves))
	off += h.LeafDirectoryLength
	h.TileDataOffset, h.TileDataLength = off, tileBytes
	setBounds(&h, t)

	_, merged := pmtiles.MergeRanges(ranges, Overfetch)
	if len(ranges) == 0 {
		merged = 0
	}
	return archiveLayout{
		header:   h,
		root:     root,
		metadata: metadata,
		leaves:   leaves,
		ranges:   ranges,
		est: TargetEstimate{
			Target:        t,
			MinZoom:       h.MinZoom,
			MaxZoom:       maxZoom,
			Tiles:         addressed,
			Contents:      contents,
			TileBytes:     tileBytes,
			DirBytes:      uint64(len(root) + len(leaves)),
			MetadataBytes: uint64(len(metadata)),
			FileBytes:     off + tileBytes,
			DownloadBytes: merged + leafBytes,
			LeafBytes:     leafBytes,
		},
	}, nil
}

// setBounds writes min zoom, bounds and center of t into h: the overview
// covers the world from zoom 0, a cell its own z6 tile from zoom 7.
func setBounds(h *pmtiles.HeaderV3, t Target) {
	minLon, minLat, maxLon, maxLat := -180.0, -MaxLatitude, 180.0, MaxLatitude
	if !t.Overview {
		h.MinZoom = MinCellTileZoom
		b := maptile.New(t.Cell.X, t.Cell.Y, CellZoom).Bound()
		minLon, minLat, maxLon, maxLat = b.Min[0], b.Min[1], b.Max[0], b.Max[1]
	}
	e7 := func(v float64) int32 { return int32(math.Round(v * 1e7)) }
	h.MinLonE7, h.MinLatE7, h.MaxLonE7, h.MaxLatE7 = e7(minLon), e7(minLat), e7(maxLon), e7(maxLat)
	h.CenterLonE7, h.CenterLatE7 = e7((minLon+maxLon)/2), e7((minLat+maxLat)/2)
	h.CenterZoom = h.MinZoom
}

func gzipBest(b []byte) ([]byte, error) {
	var buf bytes.Buffer
	w, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(b); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// relevanceMaxZoom returns the archive max zoom of a relevance set.
func relevanceMaxZoom(t Target, relevance *roaring64.Bitmap) uint8 {
	if t.Overview {
		return CellZoom
	}
	z, _, _ := pmtiles.IDToZxy(relevance.Maximum())
	return z
}

// CellPlan is a target ready to be written: its exact sizes (for the disk
// check) and the layout that Write copies the tile data into. It holds the
// target's directory entries, a few MB for the densest cell.
type CellPlan struct {
	TargetEstimate
	Build  string
	Schema SchemaVersion

	src    *Source
	layout archiveLayout
}

// PrepareCell reads the directories of src the target's relevance set needs
// (once each, coalesced) and lays out the target's archive. relevance is R_c
// for a cell (CellSpec.Relevance) or OverviewRelevance for the overview; it
// must not reach outside the target.
func PrepareCell(ctx context.Context, src *Source, t Target, relevance *roaring64.Bitmap) (*CellPlan, error) {
	if relevance.IsEmpty() {
		return nil, ErrNothingToBuild
	}
	var bound *roaring64.Bitmap
	if t.Overview {
		bound = OverviewRelevance()
	} else {
		if !t.Cell.Valid() {
			return nil, fmt.Errorf("%w: %v", ErrInvalidCellID, t.Cell)
		}
		bound = CellBitmap(t.Cell, MaxTileZoom)
	}
	if !roaring64.AndNot(relevance, bound).IsEmpty() {
		return nil, fmt.Errorf("offlinemap: relevance set of %s reaches outside it", t)
	}
	var plan *CellPlan
	err := src.scan(ctx, []scanTarget{{target: t, lookups: func() []*roaring64.Bitmap { return []*roaring64.Bitmap{relevance} }}},
		func(_ int, r scanned) error {
			layout, err := layoutTarget(t, src, r.entries[0], relevanceMaxZoom(t, relevance), r.leafBytes[0])
			if err != nil {
				return err
			}
			plan = &CellPlan{TargetEstimate: layout.est, Build: src.build, Schema: src.schema, src: src, layout: layout}
			return nil
		})
	if err != nil {
		return nil, err
	}
	return plan, nil
}

// BuildResult describes a written and verified archive.
type BuildResult struct {
	TargetEstimate
	Path   string
	Build  string
	Schema SchemaVersion
	// BytesRead is what the source delivered for the plan and the write.
	BytesRead int64
}

// Write writes the archive to path in one pass (header and directories
// first, then the tile data at their offsets), verifies it and syncs it.
// The tile data is read in merged ranges, at most DefaultUpstreamSlots at a
// time (an upstream source also takes the process's upstream slots).
// progress, when set, is called with bytes written and the file size, from
// several goroutines. On any error, cancellation included, the file is
// removed; path must not exist.
func (p *CellPlan) Write(ctx context.Context, path string, progress func(done, total int64)) (_ BuildResult, err error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return BuildResult{}, err
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(path)
		}
	}()
	l := &p.layout
	total := int64(p.FileBytes)
	if err := f.Truncate(total); err != nil {
		return BuildResult{}, err
	}
	head := make([]byte, 0, l.header.TileDataOffset)
	head = append(head, pmtiles.SerializeHeader(l.header)...)
	head = append(head, l.root...)
	head = append(head, l.metadata...)
	head = append(head, l.leaves...)
	if _, err := f.WriteAt(head, 0); err != nil {
		return BuildResult{}, err
	}
	var done atomic.Int64
	var reported atomic.Int64
	report := func(n int64) {
		d := done.Add(n)
		if progress == nil {
			return
		}
		if last := reported.Load(); d-last >= progressStep || d == total {
			if reported.CompareAndSwap(last, d) {
				progress(d, total)
			}
		}
	}
	report(int64(len(head)))
	if err := p.copyTiles(ctx, f, report); err != nil {
		return BuildResult{}, err
	}
	if err := verifyFile(ctx, f, VerifyExpect{
		Tiles: p.Tiles, Entries: l.header.TileEntriesCount, TileBytes: p.TileBytes, FileBytes: p.FileBytes,
	}); err != nil {
		return BuildResult{}, err
	}
	if err := f.Sync(); err != nil {
		return BuildResult{}, err
	}
	if err := f.Close(); err != nil {
		return BuildResult{}, err
	}
	return BuildResult{TargetEstimate: p.TargetEstimate, Path: path, Build: p.Build, Schema: p.Schema, BytesRead: p.src.BytesRead()}, nil
}

// piece is one tile data request: read the source from src on, alternating
// wanted bytes (written from dst on) and skipped bytes.
type piece struct {
	src, dst uint64
	length   uint64
	ops      []pmtiles.CopyDiscard
}

// splitPieces turns merged ranges into requests of at most maxPieceBytes.
func splitPieces(ranges []pmtiles.OverfetchRange, limit uint64) []piece {
	var out []piece
	for _, r := range ranges {
		src, dst := r.Rng.SrcOffset, r.Rng.DstOffset
		cur := piece{src: src, dst: dst}
		flush := func() {
			if n := len(cur.ops); n > 0 {
				cur.length -= cur.ops[n-1].Discard // a trailing skip is never read
				cur.ops[n-1].Discard = 0
				out = append(out, cur)
			}
			cur = piece{src: src, dst: dst}
		}
		for _, cd := range r.CopyDiscards {
			for w := cd.Wanted; w > 0; {
				if cur.length >= limit {
					flush()
				}
				take := min(w, limit-cur.length)
				cur.ops = append(cur.ops, pmtiles.CopyDiscard{Wanted: take})
				cur.length += take
				src += take
				dst += take
				w -= take
			}
			if cd.Discard > 0 {
				if n := len(cur.ops); n > 0 {
					cur.ops[n-1].Discard += cd.Discard
					cur.length += cd.Discard
				}
				src += cd.Discard
				if len(cur.ops) == 0 {
					cur.src = src
				}
			}
		}
		flush()
	}
	return out
}

func (p *CellPlan) copyTiles(ctx context.Context, f *os.File, report func(int64)) error {
	if len(p.layout.ranges) == 0 {
		return nil
	}
	list, _ := pmtiles.MergeRanges(p.layout.ranges, Overfetch)
	merged := make([]pmtiles.OverfetchRange, 0, list.Len())
	for e := list.Front(); e != nil; e = e.Next() {
		merged = append(merged, e.Value.(pmtiles.OverfetchRange))
	}
	pieces := splitPieces(merged, maxPieceBytes)
	srcBase := p.src.header.TileDataOffset
	dstBase := p.layout.header.TileDataOffset

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	work := make(chan piece)
	var wg sync.WaitGroup
	var firstErr error
	var errOnce sync.Once
	for range min(DefaultUpstreamSlots, len(pieces)) {
		wg.Go(func() {
			buf := make([]byte, 256<<10)
			for pc := range work {
				if err := p.copyPiece(ctx, f, pc, srcBase, dstBase, buf, report); err != nil {
					errOnce.Do(func() { firstErr = err; cancel() })
				}
			}
		})
	}
	for _, pc := range pieces {
		select {
		case work <- pc:
		case <-ctx.Done():
		}
	}
	close(work)
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	return ctx.Err()
}

func (p *CellPlan) copyPiece(ctx context.Context, f *os.File, pc piece, srcBase, dstBase uint64, buf []byte, report func(int64)) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	rc, err := p.src.openRange(ctx, int64(srcBase+pc.src), int64(pc.length))
	if err != nil {
		return err
	}
	defer rc.Close()
	w := io.NewOffsetWriter(f, int64(dstBase+pc.dst))
	for _, op := range pc.ops {
		n, err := io.CopyBuffer(w, io.LimitReader(rc, int64(op.Wanted)), buf)
		if err == nil && n != int64(op.Wanted) {
			err = io.ErrUnexpectedEOF
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		report(n)
		if op.Discard > 0 {
			if _, err := io.CopyN(io.Discard, rc, int64(op.Discard)); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return err
			}
		}
	}
	return nil
}

// EstimateRequest selects what Estimate sizes in its one pass.
type EstimateRequest struct {
	// Overview sizes the overview.
	Overview bool
	// Cells are sized with their R_c.
	Cells []CellSpec
	// Area, when set, is tallied by detail level over its own tile set at
	// zoom 15 (CellsOf(Area)), for the dialog's sizes per detail level.
	Area *AreaSpec
}

// EstimateResult is the outcome of Estimate.
type EstimateResult struct {
	Build string
	// Targets holds the overview (when requested) and the requested cells
	// in tile id order.
	Targets []TargetEstimate
	// AreaByZoom maps each detail level 7–15 to the tile bytes of the
	// area's own tile set at that level, deduplicated per cell as the cell
	// archives store them (empty without Area).
	AreaByZoom map[int]uint64
	// BytesRead is what the estimate read from the source (directories).
	BytesRead int64
}

// Estimate computes exact sizes from src's directories in one pass: every
// leaf directory the selection needs is read once (coalesced requests,
// within the upstream slots), targets are processed cell by cell in tile id
// order and every leaf is dropped once no later cell needs it. Memory stays
// bounded by a batch of leaves (see scan) whatever the selection, the world
// at zoom 15 included.
func Estimate(ctx context.Context, src *Source, req EstimateRequest) (EstimateResult, error) {
	type cellJob struct {
		spec *CellSpec
		area bool
	}
	jobs := map[CellID]*cellJob{}
	for i := range req.Cells {
		c := req.Cells[i].Cell
		if !c.Valid() {
			return EstimateResult{}, fmt.Errorf("%w: %v", ErrInvalidCellID, c)
		}
		if _, dup := jobs[c]; dup {
			return EstimateResult{}, fmt.Errorf("offlinemap: cell %s requested twice", c)
		}
		jobs[c] = &cellJob{spec: &req.Cells[i]}
	}
	var areaCover *roaring64.Bitmap
	if req.Area != nil {
		areaCover = AreaCover(*req.Area, MaxTileZoom)
		for _, c := range CellsOf(*req.Area) {
			if j, ok := jobs[c]; ok {
				j.area = true
			} else {
				jobs[c] = &cellJob{area: true}
			}
		}
	}
	cells := make([]CellID, 0, len(jobs))
	for c := range jobs {
		cells = append(cells, c)
	}
	SortCells(cells)

	var targets []scanTarget
	var kinds [][2]int // per target: lookup index of R_c and of the area part (-1 = none)
	if req.Overview {
		targets = append(targets, scanTarget{target: OverviewTarget, lookups: func() []*roaring64.Bitmap {
			return []*roaring64.Bitmap{OverviewRelevance()}
		}})
		kinds = append(kinds, [2]int{0, -1})
	}
	for _, c := range cells {
		j := jobs[c]
		k := [2]int{-1, -1}
		n := 0
		if j.spec != nil {
			k[0] = n
			n++
		}
		if j.area {
			k[1] = n
		}
		targets = append(targets, scanTarget{target: CellTarget(c), lookups: func() []*roaring64.Bitmap {
			var out []*roaring64.Bitmap
			if j.spec != nil {
				out = append(out, j.spec.Relevance())
			}
			if j.area {
				out = append(out, roaring64.And(areaCover, CellBitmap(c, MaxTileZoom)))
			}
			return out
		}})
		kinds = append(kinds, k)
	}

	estimates := make([]*TargetEstimate, len(targets))
	byZoom := make([][MaxTileZoom + 1]uint64, len(targets))
	err := src.scan(ctx, targets, func(i int, r scanned) error {
		t := targets[i].target
		if k := kinds[i][0]; k >= 0 {
			if r.lookups[k].IsEmpty() {
				estimates[i] = &TargetEstimate{Target: t, Empty: true}
			} else {
				layout, err := layoutTarget(t, src, r.entries[k], relevanceMaxZoom(t, r.lookups[k]), r.leafBytes[k])
				if err != nil {
					return err
				}
				estimates[i] = &layout.est
			}
		}
		if k := kinds[i][1]; k >= 0 {
			seen := make(map[uint64]struct{}, len(r.entries[k]))
			for _, e := range r.entries[k] {
				if _, ok := seen[e.Offset]; ok {
					continue
				}
				seen[e.Offset] = struct{}{}
				z, _, _ := pmtiles.IDToZxy(e.TileID)
				byZoom[i][z] += uint64(e.Length)
			}
		}
		return nil
	})
	if err != nil {
		return EstimateResult{}, err
	}
	res := EstimateResult{Build: src.build, BytesRead: src.BytesRead()}
	for _, e := range estimates {
		if e != nil {
			res.Targets = append(res.Targets, *e)
		}
	}
	if req.Area != nil {
		res.AreaByZoom = make(map[int]uint64, MaxTileZoom-MinCellTileZoom+1)
		var cum uint64
		for z := MinCellTileZoom; z <= MaxTileZoom; z++ {
			for i := range byZoom {
				cum += byZoom[i][z]
			}
			res.AreaByZoom[z] = cum
		}
	}
	return res, nil
}
