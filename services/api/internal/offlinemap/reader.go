package offlinemap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

const (
	// DefaultDirCacheBytes bounds the leaf directory cache of a process.
	DefaultDirCacheBytes = 64 << 20
	// DefaultArchiveCacheBytes bounds the cache of open archives of a
	// process.
	DefaultArchiveCacheBytes = 32 << 20
	// MaxTileBytes is the largest stored tile the reader returns; a larger
	// entry marks a corrupt archive.
	MaxTileBytes = 32 << 20

	// openBlockBytes is read first when an archive is opened: the header
	// and, in the usual layout, the root directory and the metadata.
	openBlockBytes = 16 << 10
	// maxLeafDepth is the deepest leaf directory level followed (the root
	// is level 0).
	maxLeafDepth = 3
	// entryBytes is the decoded size of one directory entry.
	entryBytes = 24
	// archiveOverheadBytes is added to the decoded size of every archive.
	archiveOverheadBytes = 512
	// maxAcquireAttempts bounds how often Acquire reloads an archive that
	// was evicted between its load and the caller's reference.
	maxAcquireAttempts = 8
)

// ErrInvalidArchive is returned for an object that is not a readable
// archive (bad header, sections outside the object, undecodable
// directories or metadata).
var ErrInvalidArchive = errors.New("offlinemap: invalid archive")

// Archive is an opened archive with its header, the metadata fields the
// TileJSON passes on and the root directory read. It is safe for concurrent
// use.
type Archive struct {
	id       string
	obj      Object
	header   pmtiles.HeaderV3
	metadata ArchiveMetadata
	root     []pmtiles.EntryV3
	size     int64 // bytes held in memory, the archive cache's measure

	refs      atomic.Int64
	closeOnce sync.Once
	closeErr  error
}

// ArchiveMetadata holds the fields of an archive's metadata that the
// TileJSON passes on, each as the archive's own JSON (nil when absent or
// null). Only these are kept, so an open archive holds no more of its
// metadata than it serves.
type ArchiveMetadata struct {
	Name         json.RawMessage `json:"name"`
	VectorLayers json.RawMessage `json:"vector_layers"`
	Attribution  json.RawMessage `json:"attribution"`
	Description  json.RawMessage `json:"description"`
	Version      json.RawMessage `json:"version"`
}

// decodeArchiveMetadata decodes the metadata JSON (an object or null) and
// keeps copies of the TileJSON fields, so the decoded document is not
// retained.
func decodeArchiveMetadata(b []byte) (ArchiveMetadata, error) {
	var m ArchiveMetadata
	if err := json.Unmarshal(b, &m); err != nil {
		return ArchiveMetadata{}, err
	}
	for _, f := range m.fields() {
		if bytes.Equal(*f, []byte("null")) {
			*f = nil
		} else {
			*f = bytes.Clone(*f)
		}
	}
	return m, nil
}

func (m *ArchiveMetadata) fields() []*json.RawMessage {
	return []*json.RawMessage{&m.Name, &m.VectorLayers, &m.Attribution, &m.Description, &m.Version}
}

// bytes returns the bytes the kept fields occupy.
func (m *ArchiveMetadata) bytes() int64 {
	var n int64
	for _, f := range m.fields() {
		n += int64(len(*f))
	}
	return n
}

// cachedBytes returns the bytes obj keeps in memory while it is open, for
// objects that report them (the bucket store keeps the first block of the
// object).
func cachedBytes(obj Object) int64 {
	if c, ok := obj.(interface{ CachedBytes() int64 }); ok {
		return max(c.CachedBytes(), 0)
	}
	return 0
}

// OpenArchive reads the header, root directory and metadata of obj. id
// identifies the archive's immutable content (the store key, or for the
// legacy file its path with modification time and size); the directory
// cache keys leaf directories by it. Opening costs one read of the first
// 16 KiB, plus one read each for a root directory or metadata outside it.
func OpenArchive(ctx context.Context, id string, obj Object) (*Archive, error) {
	first, err := readOpenBlock(ctx, obj)
	if err != nil {
		return nil, err
	}
	size := obj.Size()
	h, err := pmtiles.DeserializeHeader(first)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidArchive, err)
	}
	if err := checkSections(h, size); err != nil {
		return nil, err
	}
	section := sectionReader(first, func(p []byte, off int64) error { return readFull(ctx, obj, p, off) })
	rootBytes, err := section(h.RootOffset, h.RootLength)
	if err != nil {
		return nil, err
	}
	root, err := pmtiles.DeserializeEntries(rootBytes, h.InternalCompression)
	if err != nil {
		return nil, fmt.Errorf("%w: root directory: %w", ErrInvalidArchive, err)
	}
	var metadata ArchiveMetadata
	if h.MetadataLength > 0 {
		raw, err := section(h.MetadataOffset, h.MetadataLength)
		if err != nil {
			return nil, err
		}
		metadataJSON, err := pmtiles.DeserializeMetadataBytes(bytes.NewReader(raw), h.InternalCompression)
		if err != nil {
			return nil, fmt.Errorf("%w: metadata: %w", ErrInvalidArchive, err)
		}
		if metadata, err = decodeArchiveMetadata(metadataJSON); err != nil {
			return nil, fmt.Errorf("%w: metadata: %w", ErrInvalidArchive, err)
		}
	}
	a := &Archive{
		id:       id,
		obj:      obj,
		header:   h,
		metadata: metadata,
		root:     root,
		size:     archiveOverheadBytes + int64(len(root))*entryBytes + metadata.bytes() + cachedBytes(obj),
	}
	return a, nil
}

// readOpenBlock reads the first openBlockBytes of obj (all of a smaller
// object); an object too small for a header is ErrInvalidArchive.
func readOpenBlock(ctx context.Context, obj Object) ([]byte, error) {
	size := obj.Size()
	if size < pmtiles.HeaderV3LenBytes {
		return nil, fmt.Errorf("%w: %d bytes", ErrInvalidArchive, size)
	}
	first := make([]byte, min(int64(openBlockBytes), size))
	if err := readFull(ctx, obj, first, 0); err != nil {
		return nil, err
	}
	return first, nil
}

// sectionReader returns a reader of the section [off, off+length) of an
// archive whose first bytes are first: a slice of first when the section
// lies inside it, else a new buffer filled by read.
func sectionReader(first []byte, read func(p []byte, off int64) error) func(off, length uint64) ([]byte, error) {
	return func(off, length uint64) ([]byte, error) {
		if off+length <= uint64(len(first)) {
			return first[off : off+length], nil
		}
		p := make([]byte, length)
		if err := read(p, int64(off)); err != nil {
			return nil, err
		}
		return p, nil
	}
}

// checkSections verifies that every section of the header lies inside an
// object of size bytes and that the directory sections are within the
// format limits.
func checkSections(h pmtiles.HeaderV3, size int64) error {
	within := func(name string, off, length uint64) error {
		end := off + length
		if end < off || end > uint64(size) {
			return fmt.Errorf("%w: %s [%d, +%d) outside the object of %d bytes", ErrInvalidArchive, name, off, length, size)
		}
		return nil
	}
	if h.RootLength == 0 {
		return fmt.Errorf("%w: empty root directory", ErrInvalidArchive)
	}
	if h.RootLength > pmtiles.MaxDirectoryBytes {
		return fmt.Errorf("%w: root directory of %d bytes", ErrInvalidArchive, h.RootLength)
	}
	if h.MetadataLength > pmtiles.MaxMetadataBytes {
		return fmt.Errorf("%w: metadata of %d bytes", ErrInvalidArchive, h.MetadataLength)
	}
	for _, s := range []struct {
		name        string
		off, length uint64
	}{
		{"root directory", h.RootOffset, h.RootLength},
		{"metadata", h.MetadataOffset, h.MetadataLength},
		{"leaf directories", h.LeafDirectoryOffset, h.LeafDirectoryLength},
		{"tile data", h.TileDataOffset, h.TileDataLength},
	} {
		if err := within(s.name, s.off, s.length); err != nil {
			return err
		}
	}
	return nil
}

// ID returns the identity the archive was opened with.
func (a *Archive) ID() string { return a.id }

// Header returns the archive header.
func (a *Archive) Header() pmtiles.HeaderV3 { return a.header }

// Metadata returns the metadata fields the TileJSON passes on (shared; read
// only).
func (a *Archive) Metadata() ArchiveMetadata { return a.metadata }

// Close closes the underlying object. Archives held by an ArchiveCache are
// closed by the cache.
func (a *Archive) Close() error {
	a.closeOnce.Do(func() { a.closeErr = a.obj.Close() })
	return a.closeErr
}

// TileRef locates one stored tile inside an archive.
type TileRef struct {
	Z      uint8
	X, Y   uint32
	ID     uint64 // tile id of (Z, X, Y)
	offset uint64 // relative to the tile data section
	length uint32
}

// Zxy returns the tile coordinates of the reference.
func (r TileRef) Zxy() pmtiles.Zxy { return pmtiles.Zxy{Z: r.Z, X: r.X, Y: r.Y} }

// Length returns the stored size of the tile in bytes.
func (r TileRef) Length() uint32 { return r.length }

// Locate finds the tile id in the directories. Leaf directories are read
// through dirs (nil reads them uncached). found is false when the archive
// does not hold the tile.
func (a *Archive) Locate(ctx context.Context, id uint64, dirs *DirCache) (TileRef, bool, error) {
	entries := a.root
	for depth := 0; ; depth++ {
		e, ok := pmtiles.FindTile(entries, id)
		if !ok {
			return TileRef{}, false, nil
		}
		if e.RunLength > 0 {
			if e.Length > MaxTileBytes {
				return TileRef{}, false, fmt.Errorf("%w: tile %d of %d bytes", ErrInvalidArchive, id, e.Length)
			}
			if end := e.Offset + uint64(e.Length); end < e.Offset || end > a.header.TileDataLength {
				return TileRef{}, false, fmt.Errorf("%w: tile %d outside the tile data", ErrInvalidArchive, id)
			}
			z, x, y := pmtiles.IDToZxy(id)
			return TileRef{Z: z, X: x, Y: y, ID: id, offset: e.Offset, length: e.Length}, true, nil
		}
		if depth >= maxLeafDepth {
			return TileRef{}, false, fmt.Errorf("%w: directories nested deeper than %d levels", ErrInvalidArchive, maxLeafDepth)
		}
		var err error
		entries, err = a.leaf(ctx, e.Offset, uint64(e.Length), dirs)
		if err != nil {
			return TileRef{}, false, err
		}
	}
}

// ReadTile returns the stored bytes of a located tile (compressed as the
// header's TileCompression says). One read.
func (a *Archive) ReadTile(ctx context.Context, ref TileRef) ([]byte, error) {
	b := make([]byte, ref.length)
	if ref.length == 0 {
		return b, nil
	}
	if err := readFull(ctx, a.obj, b, int64(a.header.TileDataOffset+ref.offset)); err != nil {
		return nil, err
	}
	return b, nil
}

// Tile returns the stored bytes of tile id; found is false when the archive
// does not hold it.
func (a *Archive) Tile(ctx context.Context, id uint64, dirs *DirCache) ([]byte, bool, error) {
	ref, ok, err := a.Locate(ctx, id, dirs)
	if err != nil || !ok {
		return nil, false, err
	}
	b, err := a.ReadTile(ctx, ref)
	if err != nil {
		return nil, false, err
	}
	return b, true, nil
}

// Resolve finds tile (z, x, y) or, when the archive does not hold it, its
// nearest ancestor of zoom minZoom or higher. Zooms outside the header's
// zoom range are not looked up. The caller has checked x, y < 2^z.
func (a *Archive) Resolve(ctx context.Context, z uint8, x, y uint32, minZoom uint8, dirs *DirCache) (TileRef, bool, error) {
	if minZoom > z {
		return TileRef{}, false, nil
	}
	top := min(z, a.header.MaxZoom)
	bottom := max(minZoom, a.header.MinZoom)
	for zz := int(top); zz >= int(bottom); zz-- {
		shift := z - uint8(zz)
		ref, ok, err := a.Locate(ctx, pmtiles.ZxyToID(uint8(zz), x>>shift, y>>shift), dirs)
		if err != nil {
			return TileRef{}, false, err
		}
		if ok {
			return ref, true, nil
		}
	}
	return TileRef{}, false, nil
}

func (a *Archive) leaf(ctx context.Context, off, length uint64, dirs *DirCache) ([]pmtiles.EntryV3, error) {
	if end := off + length; end < off || end > a.header.LeafDirectoryLength {
		return nil, fmt.Errorf("%w: leaf directory [%d, +%d) outside the leaf section", ErrInvalidArchive, off, length)
	}
	if length == 0 || length > pmtiles.MaxDirectoryBytes {
		return nil, fmt.Errorf("%w: leaf directory of %d bytes", ErrInvalidArchive, length)
	}
	load := func(ctx context.Context) ([]pmtiles.EntryV3, int64, error) {
		b := make([]byte, length)
		if err := readFull(ctx, a.obj, b, int64(a.header.LeafDirectoryOffset+off)); err != nil {
			return nil, 0, err
		}
		entries, err := pmtiles.DeserializeEntries(b, a.header.InternalCompression)
		if err != nil {
			return nil, 0, fmt.Errorf("%w: leaf directory: %w", ErrInvalidArchive, err)
		}
		return entries, dirEntryBytes(entries), nil
	}
	if dirs == nil {
		entries, _, err := load(ctx)
		return entries, err
	}
	return dirs.lru.getOrLoad(ctx, dirKey{archive: a.id, offset: off}, load)
}

func dirEntryBytes(entries []pmtiles.EntryV3) int64 {
	return 64 + int64(cap(entries))*entryBytes
}

func (a *Archive) tryAcquire() bool {
	for {
		n := a.refs.Load()
		if n <= 0 {
			return false
		}
		if a.refs.CompareAndSwap(n, n+1) {
			return true
		}
	}
}

func (a *Archive) release() {
	if a.refs.Add(-1) == 0 {
		_ = a.Close()
	}
}

// DirCache holds decoded leaf directories of any number of archives in one
// byte-bounded LRU, keyed by archive id and directory offset. Archive
// content is immutable, so entries never go stale.
type DirCache struct {
	lru *byteLRU[dirKey, []pmtiles.EntryV3]
}

type dirKey struct {
	archive string
	offset  uint64
}

// NewDirCache returns a leaf directory cache of at most maxBytes decoded
// bytes (DefaultDirCacheBytes when maxBytes <= 0).
func NewDirCache(maxBytes int64) *DirCache {
	if maxBytes <= 0 {
		maxBytes = DefaultDirCacheBytes
	}
	return &DirCache{lru: newByteLRU[dirKey, []pmtiles.EntryV3](maxBytes, nil)}
}

// Stats returns the number of cached directories and their decoded size.
func (c *DirCache) Stats() (entries int, bytes int64) { return c.lru.stats() }

// ArchiveCache keeps open archives in a byte-bounded LRU counted by the
// bytes they hold in memory: decoded root directory, kept metadata fields
// and the bytes their object caches. An evicted archive is closed once its last user released
// it, and reopened on the next Acquire.
type ArchiveCache struct {
	maxBytes int64
	lru      *byteLRU[string, *Archive]
}

// NewArchiveCache returns an archive cache of at most maxBytes decoded bytes
// (DefaultArchiveCacheBytes when maxBytes <= 0).
func NewArchiveCache(maxBytes int64) *ArchiveCache {
	if maxBytes <= 0 {
		maxBytes = DefaultArchiveCacheBytes
	}
	return &ArchiveCache{
		maxBytes: maxBytes,
		lru:      newByteLRU[string, *Archive](maxBytes, func(_ string, a *Archive) { a.release() }),
	}
}

// Acquire returns the open archive id, opening it with open on a miss (one
// open per id at a time). The caller must call release when done with the
// archive; the archive stays readable until then even if the cache evicts
// it meanwhile.
func (c *ArchiveCache) Acquire(ctx context.Context, id string, open func(context.Context) (Object, error)) (*Archive, func(), error) {
	load := func(ctx context.Context) (*Archive, int64, error) {
		obj, err := open(ctx)
		if err != nil {
			return nil, 0, err
		}
		a, err := OpenArchive(ctx, id, obj)
		if err != nil {
			_ = obj.Close()
			return nil, 0, err
		}
		a.refs.Store(1) // the cache's reference
		// An archive larger than the cache still has to be cacheable, or
		// every Acquire would reopen it.
		return a, min(a.size, c.maxBytes), nil
	}
	for range maxAcquireAttempts {
		a, err := c.lru.getOrLoad(ctx, id, load)
		if err != nil {
			return nil, nil, err
		}
		if a.tryAcquire() {
			var once sync.Once
			return a, func() { once.Do(a.release) }, nil
		}
		// Evicted and closed between the load and this reference.
	}
	return nil, nil, fmt.Errorf("offlinemap: archive %s evicted while opening", id)
}

// AcquireKey acquires the archive of a store key.
func (c *ArchiveCache) AcquireKey(ctx context.Context, store Store, key string) (*Archive, func(), error) {
	return c.Acquire(ctx, key, func(ctx context.Context) (Object, error) { return store.Open(ctx, key) })
}

// Forget drops id from the cache (for example after its object vanished).
func (c *ArchiveCache) Forget(id string) { c.lru.remove(id) }

// Purge drops every archive from the cache and closes the cache (at
// shutdown). An archive still in use is closed when its last user releases
// it; an archive whose open was running is closed as soon as it is opened,
// and later Acquire calls fail.
func (c *ArchiveCache) Purge() { c.lru.close() }

// Stats returns the number of cached archives and their counted size.
func (c *ArchiveCache) Stats() (entries int, bytes int64) { return c.lru.stats() }
