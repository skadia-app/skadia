package pmtiles

import (
	"reflect"
	"sort"
	"testing"
)

// equal fails the test when want and got differ.
func equal(t *testing.T, want, got any) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("want %#v, got %#v", want, got)
	}
}

func noError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func isError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
}

// fakeArchive writes a synthetic archive: distinct tile bytes in tile id
// order (one entry per tile, run length 1), a root directory or, with
// leafSize > 0, a root of leaf pointers over leaves of leafSize entries.
func fakeArchive(t *testing.T, header HeaderV3, metadata map[string]interface{}, tiles map[Zxy][]byte, leafSize int, internalCompression Compression) []byte {
	t.Helper()
	byTileID := make(map[uint64][]byte)
	ids := make([]uint64, 0, len(tiles))
	for zxy, b := range tiles {
		header.MaxZoom = max(header.MaxZoom, zxy.Z)
		id := ZxyToID(zxy.Z, zxy.X, zxy.Y)
		byTileID[id] = b
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	var entries []EntryV3
	var tileData []byte
	for _, id := range ids {
		b := byTileID[id]
		entries = append(entries, EntryV3{TileID: id, Offset: uint64(len(tileData)), Length: uint32(len(b)), RunLength: 1})
		tileData = append(tileData, b...)
	}

	metadataBytes, err := SerializeMetadata(metadata, internalCompression)
	noError(t, err)
	var rootBytes, leavesBytes []byte
	if leafSize > 0 {
		rootBytes, leavesBytes, _, err = buildRootsLeaves(entries, leafSize, internalCompression)
	} else {
		rootBytes, err = SerializeEntries(entries, internalCompression)
	}
	noError(t, err)

	header.Clustered = true
	header.InternalCompression = internalCompression
	header.RootOffset = HeaderV3LenBytes
	header.RootLength = uint64(len(rootBytes))
	header.MetadataOffset = header.RootOffset + header.RootLength
	header.MetadataLength = uint64(len(metadataBytes))
	header.LeafDirectoryOffset = header.MetadataOffset + header.MetadataLength
	header.LeafDirectoryLength = uint64(len(leavesBytes))
	header.TileDataOffset = header.LeafDirectoryOffset + header.LeafDirectoryLength
	header.TileDataLength = uint64(len(tileData))
	header.AddressedTilesCount = uint64(len(entries))
	header.TileEntriesCount = uint64(len(entries))
	header.TileContentsCount = uint64(len(entries))

	out := SerializeHeader(header)
	out = append(out, rootBytes...)
	out = append(out, metadataBytes...)
	out = append(out, leavesBytes...)
	out = append(out, tileData...)
	return out
}

// sliceFetch serves directory reads from an in-memory archive.
func sliceFetch(archive []byte) func(offset, length uint64) ([]byte, error) {
	return func(offset, length uint64) ([]byte, error) {
		if offset+length > uint64(len(archive)) {
			return nil, errShortRead
		}
		return archive[offset : offset+length], nil
	}
}

type shortReadError struct{}

func (shortReadError) Error() string { return "short read" }

var errShortRead error = shortReadError{}
