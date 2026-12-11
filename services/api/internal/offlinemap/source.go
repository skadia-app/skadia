package offlinemap

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/RoaringBitmap/roaring/roaring64"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

// Batch and request sizes of a scan (variables so tests can shrink them).
var (
	// leafBatchBytes bounds the compressed leaf directories one scan batch
	// fetches (decoded they are about twelve times larger). A batch always
	// holds at least one target, whatever its leaves weigh.
	leafBatchBytes uint64 = 4 << 20
	// leafRequestBytes bounds one coalesced leaf request.
	leafRequestBytes uint64 = 4 << 20
	// decodedLeafBytes bounds the decoded leaf directories a scan keeps;
	// fetched leaves are held compressed and decoded on use.
	decodedLeafBytes int64 = 64 << 20
	// scanWorkers bounds the targets a scan processes at once; each holds
	// one target's entries (tens of MB for the densest cell at zoom 15).
	scanWorkers = 4
)

// ErrUnsupportedArchive is returned for a source archive the builder cannot
// cut cells from (not vector tiles, or a compression other than gzip or none).
var ErrUnsupportedArchive = errors.New("offlinemap: unsupported source archive")

// sourceBackend reads byte ranges of a source archive.
type sourceBackend interface {
	// readAt reads exactly len(p) bytes at off.
	readAt(ctx context.Context, p []byte, off int64) error
	// openRange streams the bytes [off, off+n).
	openRange(ctx context.Context, off, n int64) (io.ReadCloser, error)
}

// Source is an archive cells are cut from: an upstream build, or a published
// archive in the store (a shrink). It is safe for concurrent use.
type Source struct {
	backend  sourceBackend
	build    string
	upstream bool
	size     int64
	header   pmtiles.HeaderV3
	root     []pmtiles.EntryV3
	metadata []byte
	schema   SchemaVersion

	leafIndexOnce sync.Once
	leafIndex     map[uint64]int // root leaf pointer tile id -> index in root

	bytesRead atomic.Int64
}

// Build returns the upstream build id the source holds.
func (s *Source) Build() string { return s.build }

// Upstream reports whether the source is an upstream build (false for a
// published archive).
func (s *Source) Upstream() bool { return s.upstream }

// Header returns the source's header.
func (s *Source) Header() pmtiles.HeaderV3 { return s.header }

// Schema returns the tile schema version of the source's metadata.
func (s *Source) Schema() SchemaVersion { return s.schema }

// Size returns the size of the source archive in bytes.
func (s *Source) Size() int64 { return s.size }

// BytesRead returns the bytes read from the source since it was opened,
// header and root included.
func (s *Source) BytesRead() int64 { return s.bytesRead.Load() }

// OpenObjectSource opens a published archive as a source, for shrinking a
// cell from its own archive without reading upstream. build is the build the
// archive was cut from (its key's build). The object stays owned by the
// caller, who closes it after the last use of the source.
func OpenObjectSource(ctx context.Context, obj Object, build string) (*Source, error) {
	first, err := readOpenBlock(ctx, obj)
	if err != nil {
		return nil, err
	}
	return openSource(ctx, objectFile{obj}, obj.Size(), first, build, false)
}

// openSource parses the header, root directory and metadata of an archive of
// size bytes whose first bytes are first.
func openSource(ctx context.Context, b sourceBackend, size int64, first []byte, build string, upstream bool) (*Source, error) {
	h, err := pmtiles.DeserializeHeader(first)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidArchive, err)
	}
	if err := checkSections(h, size); err != nil {
		return nil, err
	}
	if h.TileType != pmtiles.Mvt {
		return nil, fmt.Errorf("%w: tile type %d", ErrUnsupportedArchive, h.TileType)
	}
	for _, c := range []pmtiles.Compression{h.TileCompression, h.InternalCompression} {
		if c != pmtiles.Gzip && c != pmtiles.NoCompression {
			return nil, fmt.Errorf("%w: compression %d", ErrUnsupportedArchive, c)
		}
	}
	s := &Source{backend: b, build: build, upstream: upstream, size: size, header: h}
	s.bytesRead.Add(int64(len(first)))
	section := sectionReader(first, func(p []byte, off int64) error { return s.readAt(ctx, p, off) })
	rootBytes, err := section(h.RootOffset, h.RootLength)
	if err != nil {
		return nil, err
	}
	if s.root, err = pmtiles.DeserializeEntries(rootBytes, h.InternalCompression); err != nil {
		return nil, fmt.Errorf("%w: root directory: %w", ErrInvalidArchive, err)
	}
	metaBytes, err := section(h.MetadataOffset, h.MetadataLength)
	if err != nil {
		return nil, err
	}
	if s.metadata, err = pmtiles.DeserializeMetadataBytes(bytes.NewReader(metaBytes), h.InternalCompression); err != nil {
		return nil, fmt.Errorf("%w: metadata: %w", ErrInvalidArchive, err)
	}
	if s.schema, err = ParseSchemaVersion(s.metadata); err != nil {
		return nil, err
	}
	if err := CheckSchema(s.schema); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Source) readAt(ctx context.Context, p []byte, off int64) error {
	if err := s.backend.readAt(ctx, p, off); err != nil {
		return err
	}
	s.bytesRead.Add(int64(len(p)))
	return nil
}

// openRange streams [off, off+n) of the source and counts the bytes read.
func (s *Source) openRange(ctx context.Context, off, n int64) (io.ReadCloser, error) {
	rc, err := s.backend.openRange(ctx, off, n)
	if err != nil {
		return nil, err
	}
	return &countingReader{rc: rc, n: &s.bytesRead}, nil
}

type countingReader struct {
	rc io.ReadCloser
	n  *atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.rc.Read(p)
	c.n.Add(int64(n))
	return n, err
}

func (c *countingReader) Close() error { return c.rc.Close() }

// objectFile is a published archive as a source backend.
type objectFile struct{ obj Object }

func (f objectFile) readAt(ctx context.Context, p []byte, off int64) error {
	return readFull(ctx, f.obj, p, off)
}

func (f objectFile) openRange(ctx context.Context, off, n int64) (io.ReadCloser, error) {
	if off < 0 || n < 0 || off+n > f.obj.Size() {
		return nil, fmt.Errorf("%w: range [%d, +%d) outside the object", ErrInvalidArchive, off, n)
	}
	return &objectRange{ctx: ctx, obj: f.obj, off: off, left: n}, nil
}

type objectRange struct {
	ctx  context.Context
	obj  Object
	off  int64
	left int64
}

func (r *objectRange) Read(p []byte) (int, error) {
	if r.left <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > r.left {
		p = p[:r.left]
	}
	n, err := r.obj.ReadAtContext(r.ctx, p, r.off)
	r.off += int64(n)
	r.left -= int64(n)
	if n > 0 && errors.Is(err, io.EOF) {
		err = nil
	}
	if n == 0 && err == nil {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

func (r *objectRange) Close() error { return nil }

// rootLeafIndex returns the index in the root of the leaf pointer with
// tileID.
func (s *Source) rootLeafIndex(tileID uint64) (int, bool) {
	s.leafIndexOnce.Do(func() {
		s.leafIndex = make(map[uint64]int)
		for i, e := range s.root {
			if e.RunLength == 0 {
				s.leafIndex[e.TileID] = i
			}
		}
	})
	i, ok := s.leafIndex[tileID]
	return i, ok
}

// leafEnd returns the end of the tile id range the root entry i covers.
func (s *Source) leafEnd(i int) uint64 {
	if i+1 < len(s.root) {
		return s.root[i+1].TileID
	}
	return zoomStart(min(s.header.MaxZoom, pmtiles.MaxSupportedZoom) + 1)
}

// readLeaf reads and decodes one leaf directory (offset relative to the
// leaf section).
func (s *Source) readLeaf(ctx context.Context, off uint64, length uint32) ([]pmtiles.EntryV3, error) {
	if err := s.checkLeaf(off, uint64(length)); err != nil {
		return nil, err
	}
	p := make([]byte, length)
	if err := s.readAt(ctx, p, int64(s.header.LeafDirectoryOffset+off)); err != nil {
		return nil, err
	}
	entries, err := pmtiles.DeserializeEntries(p, s.header.InternalCompression)
	if err != nil {
		return nil, fmt.Errorf("%w: leaf directory: %w", ErrInvalidArchive, err)
	}
	return entries, nil
}

func (s *Source) checkLeaf(off, length uint64) error {
	if length > pmtiles.MaxDirectoryBytes || off+length < off || off+length > s.header.LeafDirectoryLength {
		return fmt.Errorf("%w: leaf directory [%d, +%d) outside the leaf section", ErrInvalidArchive, off, length)
	}
	return nil
}

// scanTarget is one archive a scan collects source entries for.
type scanTarget struct {
	target Target
	// lookups returns the tile id sets to collect entries for. It is called
	// when the target joins a batch, so the sets of targets far ahead are
	// not held.
	lookups func() []*roaring64.Bitmap
}

// scanned is the result of a scan for one target.
type scanned struct {
	// lookups are the sets the entries were collected for.
	lookups []*roaring64.Bitmap
	// entries holds, per lookup, the source's tile entries in the lookup
	// set (runs trimmed to it), sorted by tile id.
	entries [][]pmtiles.EntryV3
	// leafBytes is, per lookup, the compressed size of the leaf
	// directories that set alone needs: what a build of it reads besides
	// the tile data.
	leafBytes []uint64
}

// scanState is a batch member during a scan.
type scanState struct {
	idx     int
	lookups []*roaring64.Bitmap
	leaves  []int // root indexes of the leaves the target needs
}

// scan collects the entries of every target, in order, reading each needed
// leaf directory once: targets join a batch until its new leaves reach
// leafBatchBytes; the batch's leaves are fetched in coalesced requests
// (concurrently, within the upstream slots), the targets are processed in
// parallel, and every leaf no later target can need is dropped. Targets must
// be sorted: the overview first, then cells in tile id order; the
// descendants of later cells then lie further along every zoom, so memory
// stays bounded by a batch plus the few leaves shared with later cells.
//
// process is called once per target, possibly concurrently for different
// targets.
func (s *Source) scan(ctx context.Context, targets []scanTarget, process func(i int, r scanned) error) error {
	maxZoom := min(s.header.MaxZoom, pmtiles.MaxSupportedZoom)
	leaves := newLeafStore(s)
	for next := 0; next < len(targets); {
		var batch []*scanState
		var need []int
		pending := map[int]bool{}
		var newBytes uint64
		for next < len(targets) && (len(batch) == 0 || newBytes < leafBatchBytes) {
			st := &scanState{idx: next, lookups: targets[next].lookups()}
			seen := map[int]bool{}
			for _, bm := range st.lookups {
				_, ls := pmtiles.RelevantEntries(bm, maxZoom, s.root)
				for _, l := range ls {
					i, ok := s.rootLeafIndex(l.TileID)
					if !ok || seen[i] {
						continue
					}
					seen[i] = true
					st.leaves = append(st.leaves, i)
					if !leaves.has(i) && !pending[i] {
						pending[i] = true
						need = append(need, i)
						newBytes += uint64(s.root[i].Length)
					}
				}
			}
			batch = append(batch, st)
			next++
		}
		if err := s.fetchLeaves(ctx, need, leaves.put); err != nil {
			return err
		}
		if err := s.processBatch(ctx, batch, leaves, maxZoom, process); err != nil {
			return err
		}
		for _, i := range leaves.keys() {
			if next == len(targets) || s.leafDead(i, targets[next].target) {
				leaves.drop(i)
			}
		}
	}
	return nil
}

// leafStore holds a scan's fetched leaf directories compressed and a
// bounded cache of decoded ones.
type leafStore struct {
	s       *Source
	mu      sync.Mutex
	raw     map[int][]byte
	decoded *byteLRU[int, []pmtiles.EntryV3]
}

func newLeafStore(s *Source) *leafStore {
	return &leafStore{s: s, raw: map[int][]byte{}, decoded: newByteLRU[int, []pmtiles.EntryV3](decodedLeafBytes, nil)}
}

func (l *leafStore) has(i int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.raw[i]
	return ok
}

func (l *leafStore) put(i int, raw []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.raw[i] = raw
}

func (l *leafStore) keys() []int {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]int, 0, len(l.raw))
	for i := range l.raw {
		out = append(out, i)
	}
	return out
}

func (l *leafStore) drop(i int) {
	l.mu.Lock()
	delete(l.raw, i)
	l.mu.Unlock()
	l.decoded.remove(i)
}

// get returns the decoded root leaf i, which must have been fetched.
func (l *leafStore) get(ctx context.Context, i int) ([]pmtiles.EntryV3, error) {
	return l.decoded.getOrLoad(ctx, i, func(context.Context) ([]pmtiles.EntryV3, int64, error) {
		l.mu.Lock()
		raw, ok := l.raw[i]
		l.mu.Unlock()
		if !ok {
			return nil, 0, fmt.Errorf("offlinemap: leaf %d not fetched", i)
		}
		entries, err := pmtiles.DeserializeEntries(raw, l.s.header.InternalCompression)
		if err != nil {
			return nil, 0, fmt.Errorf("%w: leaf directory: %w", ErrInvalidArchive, err)
		}
		return entries, dirEntryBytes(entries), nil
	})
}

// leafDead reports whether no target from next on can need root leaf i.
func (s *Source) leafDead(i int, next Target) bool {
	lo, hi := s.root[i].TileID, s.leafEnd(i)
	if hi <= lo {
		return true
	}
	zLo, _, _ := pmtiles.IDToZxy(lo)
	zHi, _, _ := pmtiles.IDToZxy(hi - 1)
	for z := zLo; z <= zHi && z <= MaxTileZoom; z++ {
		if z <= CellZoom {
			if next.Overview {
				return false
			}
			continue
		}
		if next.Overview {
			return false
		}
		segEnd := min(hi, zoomStart(z+1))
		start, _ := CellRange(next.Cell, z)
		if segEnd > start {
			return false
		}
	}
	return true
}

// fetchLeaves reads the root leaves need in coalesced requests and hands
// each leaf's compressed bytes to store.
func (s *Source) fetchLeaves(ctx context.Context, need []int, store func(int, []byte)) error {
	if len(need) == 0 {
		return nil
	}
	slices.SortFunc(need, func(a, b int) int { return cmp.Compare(s.root[a].Offset, s.root[b].Offset) })
	var groups [][]int
	for _, i := range need {
		e := s.root[i]
		if err := s.checkLeaf(e.Offset, uint64(e.Length)); err != nil {
			return err
		}
		if n := len(groups); n > 0 {
			g := groups[n-1]
			first, last := s.root[g[0]], s.root[g[len(g)-1]]
			if last.Offset+uint64(last.Length) == e.Offset && e.Offset+uint64(e.Length)-first.Offset <= leafRequestBytes {
				groups[n-1] = append(g, i)
				continue
			}
		}
		groups = append(groups, []int{i})
	}
	work := make(chan []int)
	var wg sync.WaitGroup
	var firstErr error
	var errOnce sync.Once
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for range min(DefaultUpstreamSlots, len(groups)) {
		wg.Go(func() {
			for g := range work {
				if err := s.fetchGroup(ctx, g, store); err != nil {
					errOnce.Do(func() { firstErr = err; cancel() })
				}
			}
		})
	}
	for _, g := range groups {
		select {
		case work <- g:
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

func (s *Source) fetchGroup(ctx context.Context, g []int, store func(int, []byte)) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	first, last := s.root[g[0]], s.root[g[len(g)-1]]
	buf := make([]byte, last.Offset+uint64(last.Length)-first.Offset)
	if err := s.readAt(ctx, buf, int64(s.header.LeafDirectoryOffset+first.Offset)); err != nil {
		return err
	}
	for _, i := range g {
		e := s.root[i]
		part := buf[e.Offset-first.Offset : e.Offset-first.Offset+uint64(e.Length)]
		if len(g) > 1 {
			part = bytes.Clone(part) // let the request buffer go with the first dropped leaf
		}
		store(i, part)
	}
	return nil
}

// processBatch collects the entries of the batch's targets in parallel.
func (s *Source) processBatch(ctx context.Context, batch []*scanState, leaves *leafStore, maxZoom uint8, process func(int, scanned) error) error {
	workers := min(len(batch), scanWorkers, max(1, runtime.GOMAXPROCS(0)))
	work := make(chan *scanState)
	var wg sync.WaitGroup
	var firstErr error
	var errOnce sync.Once
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for range workers {
		wg.Go(func() {
			for st := range work {
				r, err := s.collect(ctx, st, leaves, maxZoom)
				if err == nil {
					err = process(st.idx, r)
				}
				if err != nil {
					errOnce.Do(func() { firstErr = err; cancel() })
				}
			}
		})
	}
	for _, st := range batch {
		select {
		case work <- st:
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

// collect gathers the entries of one target from the root and the cached
// leaves. Leaves nested below a leaf (not written by the upstream builds)
// are read directly.
func (s *Source) collect(ctx context.Context, st *scanState, leaves *leafStore, maxZoom uint8) (scanned, error) {
	r := scanned{lookups: st.lookups, entries: make([][]pmtiles.EntryV3, len(st.lookups)), leafBytes: make([]uint64, len(st.lookups))}
	for k, bm := range st.lookups {
		var nested atomic.Uint64
		windows := lookupWindows(bm)
		tiles, ls := pmtiles.RelevantEntries(bm, maxZoom, s.root)
		for _, l := range ls {
			i, ok := s.rootLeafIndex(l.TileID)
			if !ok {
				return scanned{}, fmt.Errorf("offlinemap: leaf %d not in the root", l.TileID)
			}
			dir, err := leaves.get(ctx, i)
			if err != nil {
				return scanned{}, err
			}
			r.leafBytes[k] += uint64(l.Length)
			more, err := s.collectLeaf(ctx, bm, windows, maxZoom, dir, 2, &nested)
			if err != nil {
				return scanned{}, err
			}
			tiles = append(tiles, more...)
		}
		slices.SortFunc(tiles, func(a, b pmtiles.EntryV3) int { return cmp.Compare(a.TileID, b.TileID) })
		r.entries[k] = tiles
		r.leafBytes[k] += nested.Load()
	}
	return r, nil
}

// collectLeaf returns the tile entries of dir in bm, following nested
// leaves. A leaf spans many cells at low zooms; only the parts of dir inside
// bm's windows are walked, which keeps a scan over many cells linear.
func (s *Source) collectLeaf(ctx context.Context, bm *roaring64.Bitmap, windows []idWindow, maxZoom uint8, dir []pmtiles.EntryV3, depth int, nested *atomic.Uint64) ([]pmtiles.EntryV3, error) {
	var tiles, leaves []pmtiles.EntryV3
	if parts, ok := windowParts(dir, windows); ok {
		for k, w := range windows {
			t, _ := pmtiles.RelevantEntries(bm, maxZoom, dir[parts[k][0]:parts[k][1]])
			tiles = clipEntries(tiles, t, w)
		}
	} else {
		tiles, leaves = pmtiles.RelevantEntries(bm, maxZoom, dir)
	}
	if len(leaves) > 0 && depth >= maxLeafDepth {
		return nil, fmt.Errorf("%w: directories nested deeper than %d levels", ErrInvalidArchive, maxLeafDepth)
	}
	for _, l := range leaves {
		sub, err := s.readLeaf(ctx, l.Offset, l.Length)
		if err != nil {
			return nil, err
		}
		nested.Add(uint64(l.Length))
		more, err := s.collectLeaf(ctx, bm, windows, maxZoom, sub, depth+1, nested)
		if err != nil {
			return nil, err
		}
		tiles = append(tiles, more...)
	}
	return tiles, nil
}

// idWindow is a tile id range [lo, hi).
type idWindow struct{ lo, hi uint64 }

// lookupWindows returns disjoint ascending id ranges holding every member
// of bm: one for zooms 0–6 and one per zoom above, as narrow as the
// descendants of one cell (CellRange) when the members of the zoom lie in
// one cell, else the whole zoom.
func lookupWindows(bm *roaring64.Bitmap) []idWindow {
	if bm.IsEmpty() {
		return nil
	}
	var out []idWindow
	it := bm.Iterator()
	maxZ, _, _ := pmtiles.IDToZxy(bm.Maximum())
	for z, _, _ := pmtiles.IDToZxy(bm.Minimum()); z <= maxZ; z++ {
		it.AdvanceIfNeeded(zoomStart(z))
		if !it.HasNext() {
			break
		}
		f := it.PeekNext()
		if fz, _, _ := pmtiles.IDToZxy(f); fz != z {
			z = fz - 1
			continue
		}
		if z <= CellZoom {
			out = append(out, idWindow{f, zoomStart(CellZoom + 1)})
			z = CellZoom
			continue
		}
		end := zoomStart(z + 1)
		span := uint64(1) << (2 * uint64(z-CellZoom))
		cellLo := zoomStart(z) + (f-zoomStart(z))/span*span
		hi := cellLo + span
		if bm.Rank(hi-1) != bm.Rank(end-1) {
			hi = end // members beyond one cell's span: walk the whole zoom
		}
		out = append(out, idWindow{f, hi})
	}
	return out
}

// windowParts returns, per window, the slice of dir that can hold its
// tiles (from the entry covering the window's start). ok is false when a
// part holds a leaf pointer; the caller then walks dir whole.
func windowParts(dir []pmtiles.EntryV3, windows []idWindow) ([][2]int, bool) {
	parts := make([][2]int, len(windows))
	for k, w := range windows {
		a, _ := slices.BinarySearchFunc(dir, w.lo, func(e pmtiles.EntryV3, id uint64) int { return cmp.Compare(e.TileID, id) })
		if a == len(dir) || dir[a].TileID > w.lo {
			a = max(a-1, 0)
		}
		b, _ := slices.BinarySearchFunc(dir, w.hi, func(e pmtiles.EntryV3, id uint64) int { return cmp.Compare(e.TileID, id) })
		for _, e := range dir[a:b] {
			if e.RunLength == 0 {
				return nil, false
			}
		}
		parts[k] = [2]int{a, b}
	}
	return parts, true
}

// clipEntries appends the parts of entries inside w to dst.
func clipEntries(dst, entries []pmtiles.EntryV3, w idWindow) []pmtiles.EntryV3 {
	for _, e := range entries {
		lo, hi := max(e.TileID, w.lo), min(e.TileID+uint64(e.RunLength), w.hi)
		if lo >= hi {
			continue
		}
		e.TileID, e.RunLength = lo, uint32(hi-lo)
		dst = append(dst, e)
	}
	return dst
}
