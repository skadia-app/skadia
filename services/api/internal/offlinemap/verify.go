package offlinemap

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

// ErrVerifyFailed is returned when a written archive does not match its
// plan; the cell fails with verify_failed and nothing is published.
var ErrVerifyFailed = errors.New("offlinemap: archive verification failed")

// VerifyExpect is what a written archive must hold.
type VerifyExpect struct {
	// Tiles is the number of source tiles in the relevance set (run
	// lengths summed, not entries).
	Tiles uint64
	// Entries is the number of directory entries written.
	Entries uint64
	// TileBytes is the length of the tile data section.
	TileBytes uint64
	// FileBytes is the size of the file.
	FileBytes uint64
}

// VerifyArchive checks the archive at path before it is published: magic
// and version, every section inside the file, every directory decodes, the
// run lengths sum to want.Tiles, the last tile ends where the tile data
// ends, and the first and last tile decompress.
func VerifyArchive(ctx context.Context, path string, want VerifyExpect) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return verifyFile(ctx, f, want)
}

func verifyFile(ctx context.Context, f *os.File, want VerifyExpect) error {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrVerifyFailed, fmt.Sprintf(format, args...))
	}
	st, err := f.Stat()
	if err != nil {
		return err
	}
	size := st.Size()
	if uint64(size) != want.FileBytes {
		return fail("file has %d bytes, want %d", size, want.FileBytes)
	}
	head := make([]byte, pmtiles.HeaderV3LenBytes)
	if _, err := f.ReadAt(head, 0); err != nil {
		return fail("header: %v", err)
	}
	h, err := pmtiles.DeserializeHeader(head)
	if err != nil {
		return fail("%v", err)
	}
	if err := checkSections(h, size); err != nil {
		return fail("%v", err)
	}
	if h.TileDataOffset+h.TileDataLength != uint64(size) || h.TileDataLength != want.TileBytes {
		return fail("tile data [%d, +%d) in a file of %d bytes, want %d tile bytes", h.TileDataOffset, h.TileDataLength, size, want.TileBytes)
	}
	meta := make([]byte, h.MetadataLength)
	if _, err := f.ReadAt(meta, int64(h.MetadataOffset)); err != nil {
		return fail("metadata: %v", err)
	}
	if _, err := pmtiles.DeserializeMetadata(bytes.NewReader(meta), h.InternalCompression); err != nil {
		return fail("metadata: %v", err)
	}

	var tiles, entries, end uint64
	var first, last pmtiles.EntryV3
	var lastID uint64
	var badEntry error
	fetch := func(off, length uint64) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if length > pmtiles.MaxDirectoryBytes || off+length > uint64(size) {
			return nil, fail("directory [%d, +%d) outside the file", off, length)
		}
		p := make([]byte, length)
		if _, err := f.ReadAt(p, int64(off)); err != nil {
			return nil, err
		}
		return p, nil
	}
	err = pmtiles.IterateEntries(h, fetch, func(e pmtiles.EntryV3) {
		if entries == 0 {
			first = e
		} else if e.TileID <= lastID && badEntry == nil {
			badEntry = fail("tile ids not increasing at %d", e.TileID)
		}
		if e.Offset+uint64(e.Length) > h.TileDataLength && badEntry == nil {
			badEntry = fail("tile %d [%d, +%d) outside the tile data", e.TileID, e.Offset, e.Length)
		}
		lastID = e.TileID + uint64(e.RunLength) - 1
		last = e
		entries++
		tiles += uint64(e.RunLength)
		end = max(end, e.Offset+uint64(e.Length))
	})
	if err != nil {
		if errors.Is(err, ErrVerifyFailed) || ctx.Err() != nil {
			return err
		}
		return fail("directories: %v", err)
	}
	if badEntry != nil {
		return badEntry
	}
	if tiles != want.Tiles || tiles != h.AddressedTilesCount {
		return fail("%d tiles addressed (header %d), want %d", tiles, h.AddressedTilesCount, want.Tiles)
	}
	if entries != want.Entries || entries != h.TileEntriesCount {
		return fail("%d entries (header %d), want %d", entries, h.TileEntriesCount, want.Entries)
	}
	if end != h.TileDataLength {
		return fail("last tile ends at %d, tile data has %d bytes", end, h.TileDataLength)
	}
	if entries == 0 {
		return nil
	}
	for _, e := range []pmtiles.EntryV3{first, last} {
		if err := verifyTile(f, h, e); err != nil {
			return fail("tile %d: %v", e.TileID, err)
		}
	}
	return nil
}

// verifyTile reads one tile and, when the tiles are gzipped, decompresses
// it completely.
func verifyTile(f *os.File, h pmtiles.HeaderV3, e pmtiles.EntryV3) error {
	if e.Length > MaxTileBytes {
		return fmt.Errorf("%d bytes", e.Length)
	}
	p := make([]byte, e.Length)
	if _, err := f.ReadAt(p, int64(h.TileDataOffset+e.Offset)); err != nil {
		return err
	}
	if h.TileCompression != pmtiles.Gzip {
		return nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(p))
	if err != nil {
		return err
	}
	defer zr.Close()
	_, err = io.Copy(io.Discard, io.LimitReader(zr, 64<<20))
	return err
}
