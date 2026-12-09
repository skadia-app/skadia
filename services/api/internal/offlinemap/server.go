package offlinemap

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

// Mode is what the router serves the basemap from.
type Mode int

const (
	// ModeNone: no basemap; the routes answer 404.
	ModeNone Mode = iota
	// ModeManaged: the published overview and cell archives of the store.
	ModeManaged
	// ModeLegacy: the manually placed archive TILES_DIR/basemap.pmtiles.
	ModeLegacy
)

func (m Mode) String() string {
	switch m {
	case ModeManaged:
		return "managed"
	case ModeLegacy:
		return "legacy"
	default:
		return "none"
	}
}

var (
	// ErrNoBasemap is returned when neither a managed map nor a legacy
	// archive exists (mode none).
	ErrNoBasemap = errors.New("offlinemap: no basemap")
	// ErrStoreUnavailable is returned when the manifest or an archive could
	// not be read (after one manifest reload for a vanished key).
	ErrStoreUnavailable = errors.New("offlinemap: store unavailable")
)

// unavailableLogInterval limits the log lines of one failing archive.
const unavailableLogInterval = time.Minute

// OutputVersion identifies how the router turns stored tiles into answers:
// overzoom (scaling, buffer, rounding, cleanup), decompression and
// encoding. Increase it with every change that alters the bytes of a tile
// answer. It is part of the TileJSON's cache-busting value and of every
// ETag, so browsers stop using tiles cached for a year under the previous
// output.
const OutputVersion = 1

// outputSuffix is appended to every cache-busting value.
var outputSuffix = "." + strconv.Itoa(OutputVersion)

// managedRev is the cache-busting value of the managed map at manifest
// revision rev: "m<rev>.<OutputVersion>".
func managedRev(rev int64) string {
	return "m" + strconv.FormatInt(rev, 10) + outputSuffix
}

// ServerConfig configures a Server. Zero cache sizes take the defaults.
type ServerConfig struct {
	DB         Querier // manifest source; nil disables the managed mode
	Store      Store   // published archives; nil disables the managed mode
	LegacyPath string  // TILES_DIR/basemap.pmtiles (LegacyPath); "" disables the legacy mode
	Now        func() time.Time

	DirCacheBytes     int64
	ArchiveCacheBytes int64
	Overzoom          OverzoomOptions
}

// Server is the tile router of the basemap: it answers the TileJSON and the
// tiles from the managed store (cells and overview) or from the legacy
// archive, and cuts tiles above an archive's coverage out of their nearest
// stored ancestor. It is safe for concurrent use.
type Server struct {
	manifests *ManifestLoader // nil without DB or store
	store     Store
	legacy    *legacyTracker
	now       func() time.Time

	archives *ArchiveCache
	dirs     *DirCache
	overzoom *Overzoomer

	logMu  sync.Mutex
	logged map[string]time.Time
}

// NewServer returns a Server.
func NewServer(cfg ServerConfig) *Server {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	s := &Server{
		store:    cfg.Store,
		now:      now,
		archives: NewArchiveCache(cfg.ArchiveCacheBytes),
		dirs:     NewDirCache(cfg.DirCacheBytes),
		overzoom: NewOverzoomer(cfg.Overzoom),
		logged:   map[string]time.Time{},
	}
	if cfg.DB != nil && cfg.Store != nil {
		s.manifests = NewManifestLoader(cfg.DB, ManifestLoaderOptions{Now: now, OnChange: s.manifestChanged})
	}
	s.legacy = &legacyTracker{
		path:     cfg.LegacyPath,
		interval: LegacyCheckInterval,
		now:      now,
		onChange: func(old LegacyInfo) { s.archives.Forget(old.ID()) },
	}
	return s
}

// manifestChanged closes the archives of the previous manifest that the new
// one no longer serves. Without it they would stay open until the archive
// cache needs the room, which for a few dozen cells is never; a local store
// would then keep the disk space of every superseded archive after its
// deletion. Requests still reading one keep it until they finish.
func (s *Server) manifestChanged(old, next *Manifest) {
	for _, key := range supersededKeys(old, next) {
		s.archives.Forget(key)
	}
}

// dropSuperseded forgets the archives of m that the current manifest no
// longer serves, after a request that read them under m: the request's open
// may have finished after manifestChanged forgot the key, caching the
// superseded archive again. The loader sets the current manifest before it
// calls manifestChanged, so a request whose open came after that Forget
// sees the newer manifest here and forgets the key itself.
func (s *Server) dropSuperseded(m *Manifest) {
	if cur := s.manifests.current(); cur != nil && cur != m {
		s.manifestChanged(m, cur)
	}
}

// Legacy reports the valid legacy archive as the router sees it: the file is
// looked at at most once per LegacyCheckInterval and validated again only
// when its size or modification time changed. Other parts of the process
// (the admin views, the area checks) ask here rather than opening the file
// on every request.
func (s *Server) Legacy(ctx context.Context) (LegacyInfo, bool) {
	return s.legacy.get(ctx)
}

// Close releases the open archives. Requests still holding an archive keep
// it readable until they finish.
func (s *Server) Close() error {
	s.archives.Purge()
	return nil
}

// Tile is one answer of the tile route.
type Tile struct {
	Data  []byte // nil when Empty
	Gzip  bool   // Data is gzip-compressed
	ETag  string // quoted entity tag, "-gz" suffixed for the gzip representation
	Rev   string // current cache-busting value (the TileJSON's mr)
	Empty bool   // no tile and no ancestor, or an empty overzoom result: 204
}

// serveState is the mode with what it serves from.
type serveState struct {
	mode     Mode
	manifest *Manifest  // ModeManaged
	legacy   LegacyInfo // ModeLegacy
}

func (st serveState) rev() string {
	switch st.mode {
	case ModeManaged:
		return managedRev(st.manifest.Rev)
	case ModeLegacy:
		return st.legacy.Rev()
	default:
		return ""
	}
}

// Mode returns what the router serves from right now.
func (s *Server) Mode(ctx context.Context) (Mode, error) {
	st, err := s.state(ctx)
	return st.mode, err
}

// state resolves the mode: managed when the manifest has an overview, else
// legacy when the legacy archive is valid, else none. A manifest that cannot
// be read (and none was read before) is ErrStoreUnavailable.
func (s *Server) state(ctx context.Context) (serveState, error) {
	if s.manifests != nil {
		m, err := s.manifests.Get(ctx)
		switch {
		case err == nil:
			if m.Managed() {
				return serveState{mode: ModeManaged, manifest: m}, nil
			}
		case errors.Is(err, ErrNoState):
			// No state row: nothing published.
		case ctx.Err() != nil:
			return serveState{}, ctx.Err()
		default:
			s.logUnavailable("manifest", err)
			return serveState{}, fmt.Errorf("%w: %w", ErrStoreUnavailable, err)
		}
	}
	if info, ok := s.legacy.get(ctx); ok {
		return serveState{mode: ModeLegacy, legacy: info}, nil
	}
	return serveState{mode: ModeNone}, nil
}

// serve runs fn against the current state. fn names the archive it failed
// on. When a managed archive vanished from the store (a superseded key read
// under a stale manifest), the manifest is reloaded and fn runs once more;
// any other failure, or a second one, is ErrStoreUnavailable.
func (s *Server) serve(ctx context.Context, fn func(serveState) (string, error)) error {
	st, err := s.state(ctx)
	if err != nil {
		return err
	}
	if st.mode == ModeNone {
		return ErrNoBasemap
	}
	inner := fn
	fn = func(st serveState) (string, error) {
		failed, err := inner(st)
		if st.mode == ModeManaged {
			s.dropSuperseded(st.manifest)
		}
		return failed, err
	}
	failed, err := fn(st)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if failed != "" {
		s.archives.Forget(failed)
	}
	if st.mode == ModeManaged && errors.Is(err, ErrNotFound) {
		if _, rerr := s.manifests.Reload(ctx); rerr != nil {
			err = rerr
		} else if st, err = s.state(ctx); err == nil {
			if st.mode == ModeNone {
				return ErrNoBasemap
			}
			failed, err = fn(st)
			if err == nil {
				return nil
			}
			if failed != "" {
				s.archives.Forget(failed)
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, ErrStoreUnavailable) {
			return err
		}
	}
	if failed == "" {
		failed = st.mode.String()
	}
	s.logUnavailable(failed, err)
	return fmt.Errorf("%w: %w", ErrStoreUnavailable, err)
}

// logUnavailable logs a read failure at most once per key and minute.
func (s *Server) logUnavailable(key string, err error) {
	if s.shouldLog(key) {
		slog.Warn("offline map: store read failed", "key", key, "error", err)
	}
}

// logUndecodable logs a stored tile that cannot be decoded at most once per
// archive, tile and minute.
func (s *Server) logUndecodable(archiveID string, tile pmtiles.Zxy, err error) {
	name := strconv.Itoa(int(tile.Z)) + "/" + strconv.FormatUint(uint64(tile.X), 10) + "/" + strconv.FormatUint(uint64(tile.Y), 10)
	if s.shouldLog("tile:" + archiveID + ":" + name) {
		slog.Warn("offline map: stored tile cannot be decoded, answering it as empty", "key", archiveID, "tile", name, "error", err)
	}
}

// shouldLog reports whether key was not logged within the last
// unavailableLogInterval, and records it as logged now.
func (s *Server) shouldLog(key string) bool {
	now := s.now()
	s.logMu.Lock()
	defer s.logMu.Unlock()
	if last, ok := s.logged[key]; ok && now.Sub(last) < unavailableLogInterval {
		return false
	}
	if len(s.logged) >= 1024 {
		for k, t := range s.logged {
			if now.Sub(t) >= unavailableLogInterval {
				delete(s.logged, k)
			}
		}
	}
	s.logged[key] = now
	return true
}

// archiveSource names an archive and how to open it.
type archiveSource struct {
	id   string
	open func(context.Context) (Object, error)
}

func (s *Server) storeSource(k Key) archiveSource {
	key := k.String()
	return archiveSource{id: key, open: func(ctx context.Context) (Object, error) { return s.store.Open(ctx, key) }}
}

func legacySource(info LegacyInfo) archiveSource {
	return archiveSource{id: info.ID(), open: func(context.Context) (Object, error) { return OpenFile(info.Path) }}
}

// Tile answers tile (z, x, y). Errors: ErrOutOfRange (z above MaxTileZoom,
// x or y not below 2^z), ErrNoBasemap, ErrStoreUnavailable, or the context's
// error.
//
// Resolution: in managed mode, a tile of zoom 7 or more comes from its cell's
// archive (the tile or its nearest ancestor down to zoom 7); otherwise, or
// when the cell has neither, from the overview (the tile or its nearest
// ancestor from min(z, 6) down to 0). In legacy mode the tile or its nearest
// ancestor in the legacy archive. Nothing found is an empty tile. One answer
// is always cut from one archive.
func (s *Server) Tile(ctx context.Context, z, x, y uint32, acceptGzip bool) (Tile, error) {
	if err := CheckTile(z, x, y); err != nil {
		return Tile{}, err
	}
	target := pmtiles.Zxy{Z: uint8(z), X: x, Y: y}
	var out Tile
	err := s.serve(ctx, func(st serveState) (string, error) {
		var (
			t      Tile
			failed string
			err    error
		)
		switch st.mode {
		case ModeManaged:
			t, failed, err = s.managedTile(ctx, st.manifest, target, acceptGzip)
		default:
			src := legacySource(st.legacy)
			var found bool
			t, found, err = s.tileFrom(ctx, src, target, target.Z, 0, acceptGzip)
			if err != nil {
				return src.id, err
			}
			if !found {
				t = emptyTile(src.id, target)
			}
		}
		if err != nil {
			return failed, err
		}
		t.Rev = st.rev()
		out = t
		return "", nil
	})
	if err != nil {
		return Tile{}, err
	}
	return out, nil
}

func (s *Server) managedTile(ctx context.Context, m *Manifest, target pmtiles.Zxy, acceptGzip bool) (Tile, string, error) {
	if c, ok := CellOfTile(target.Z, target.X, target.Y); ok {
		if e, ok := m.Cell(c); ok {
			src := s.storeSource(e.Key)
			t, found, err := s.tileFrom(ctx, src, target, target.Z, CellZoom+1, acceptGzip)
			if err != nil {
				return Tile{}, src.id, err
			}
			if found {
				return t, "", nil
			}
		}
	}
	src := s.storeSource(m.Overview.Key)
	t, found, err := s.tileFrom(ctx, src, target, min(target.Z, CellZoom), 0, acceptGzip)
	if err != nil {
		return Tile{}, src.id, err
	}
	if !found {
		return emptyTile(src.id, target), "", nil
	}
	return t, "", nil
}

// tileFrom answers target from archive src: the stored tile at target's
// zoom, or one cut from its nearest ancestor between startZ (≤ target.Z) and
// minZoom. found is false when the archive holds neither. A stored tile that
// cannot be decoded (ErrUndecodableTile) is answered as empty and logged:
// the archive is fine, so neither a retry nor reopening it would help.
func (s *Server) tileFrom(ctx context.Context, src archiveSource, target pmtiles.Zxy, startZ, minZoom uint8, acceptGzip bool) (Tile, bool, error) {
	a, release, err := s.archives.Acquire(ctx, src.id, src.open)
	if err != nil {
		return Tile{}, false, err
	}
	defer release()
	shift := target.Z - startZ
	ref, ok, err := a.Resolve(ctx, startZ, target.X>>shift, target.Y>>shift, minZoom, s.dirs)
	if err != nil || !ok {
		return Tile{}, false, err
	}
	targetID := pmtiles.ZxyToID(target.Z, target.X, target.Y)
	// empty answers a cut that leaves nothing, or an undecodable stored tile.
	empty := func() Tile { return Tile{Empty: true, ETag: tileETag(src.id, ref.ID, targetID, false)} }
	if ref.Z == target.Z {
		raw, err := a.ReadTile(ctx, ref)
		if err != nil {
			return Tile{}, false, err
		}
		if len(raw) == 0 {
			return emptyTile(src.id, target), true, nil
		}
		data, gz, err := storedRepresentation(raw, a.Header().TileCompression, acceptGzip)
		if errors.Is(err, ErrUndecodableTile) {
			s.logUndecodable(src.id, ref.Zxy(), err)
			return empty(), true, nil
		}
		if err != nil {
			return Tile{}, false, fmt.Errorf("tile %d/%d/%d of %s: %w", target.Z, target.X, target.Y, src.id, err)
		}
		return Tile{Data: data, Gzip: gz, ETag: tileETag(src.id, ref.ID, targetID, gz)}, true, nil
	}
	res, err := s.overzoom.Overzoom(ctx, a, ref, target, acceptGzip)
	if errors.Is(err, ErrUndecodableTile) {
		s.logUndecodable(src.id, ref.Zxy(), err)
		return empty(), true, nil
	}
	if err != nil {
		return Tile{}, false, err
	}
	if res.Empty {
		return empty(), true, nil
	}
	return Tile{Data: res.Data, Gzip: res.Gzip, ETag: tileETag(src.id, ref.ID, targetID, res.Gzip)}, true, nil
}

// emptyTileAncestor marks the ETag of an answer without any stored tile.
const emptyTileAncestor = ^uint64(0)

func emptyTile(archiveID string, target pmtiles.Zxy) Tile {
	return Tile{Empty: true, ETag: tileETag(archiveID, emptyTileAncestor, pmtiles.ZxyToID(target.Z, target.X, target.Y), false)}
}

// storedRepresentation returns the bytes to send for a stored tile: gzip
// bytes as stored when the client accepts gzip, decompressed otherwise;
// uncompressed tiles as stored.
func storedRepresentation(raw []byte, c pmtiles.Compression, acceptGzip bool) ([]byte, bool, error) {
	switch c {
	case pmtiles.Gzip:
		if acceptGzip {
			return raw, true, nil
		}
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, false, fmt.Errorf("%w: %w", ErrUndecodableTile, err)
		}
		defer zr.Close()
		data, err := io.ReadAll(io.LimitReader(zr, maxDecodedTileBytes+1))
		if err != nil {
			return nil, false, fmt.Errorf("%w: %w", ErrUndecodableTile, err)
		}
		if len(data) > maxDecodedTileBytes {
			return nil, false, fmt.Errorf("%w: tile decodes to more than %d bytes", ErrUndecodableTile, maxDecodedTileBytes)
		}
		return data, false, nil
	case pmtiles.NoCompression, pmtiles.UnknownCompression:
		return raw, false, nil
	default:
		return nil, false, fmt.Errorf("%w: tile compression %d", ErrInvalidArchive, c)
	}
}

// tileETag is "<16 hex>" over the output version, the archive identity, the
// stored tile's id and the target id, suffixed "-gz" for the gzip
// representation.
func tileETag(archiveID string, ancestorID, targetID uint64, gz bool) string {
	return versionedTileETag(OutputVersion, archiveID, ancestorID, targetID, gz)
}

func versionedTileETag(outputVersion uint32, archiveID string, ancestorID, targetID uint64, gz bool) string {
	h := sha256.New()
	var version [4]byte
	binary.BigEndian.PutUint32(version[:], outputVersion)
	h.Write(version[:])
	h.Write([]byte(archiveID))
	var ids [17]byte
	binary.BigEndian.PutUint64(ids[1:9], ancestorID)
	binary.BigEndian.PutUint64(ids[9:], targetID)
	h.Write(ids[:])
	sum := h.Sum(nil)
	tag := `"` + hex.EncodeToString(sum[:8])
	if gz {
		tag += "-gz"
	}
	return tag + `"`
}
