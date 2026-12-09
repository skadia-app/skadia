package pmtiles

import (
	"bytes"
	"compress/gzip"
	"errors"
	"math/rand"
	"testing"
)

func TestDirectoryRoundtrip(t *testing.T) {
	for _, c := range []Compression{Gzip, NoCompression} {
		entries := []EntryV3{{0, 0, 0, 0}, {1, 1, 1, 1}, {2, 2, 2, 2}}
		serialized, err := SerializeEntries(entries, c)
		noError(t, err)
		result, err := DeserializeEntries(serialized, c)
		noError(t, err)
		equal(t, entries, result)
	}
}

func TestDirectoryRoundtripContiguousOffsets(t *testing.T) {
	// Offsets that follow the previous entry are stored as 0 and must come
	// back as the same absolute offsets.
	entries := []EntryV3{{10, 0, 100, 1}, {11, 100, 50, 3}, {20, 150, 7, 1}, {30, 500, 9, 1}}
	serialized, err := SerializeEntries(entries, Gzip)
	noError(t, err)
	result, err := DeserializeEntries(serialized, Gzip)
	noError(t, err)
	equal(t, entries, result)
}

func TestDirectoryEmpty(t *testing.T) {
	serialized, err := SerializeEntries(nil, NoCompression)
	noError(t, err)
	result, err := DeserializeEntries(serialized, NoCompression)
	noError(t, err)
	equal(t, 0, len(result))
}

func TestDirectoryUnsupportedCompression(t *testing.T) {
	_, err := SerializeEntries([]EntryV3{{0, 0, 1, 1}}, Brotli)
	if !errors.Is(err, ErrUnsupportedCompression) {
		t.Fatalf("serialize: %v", err)
	}
	_, err = DeserializeEntries([]byte{0}, Zstd)
	if !errors.Is(err, ErrUnsupportedCompression) {
		t.Fatalf("deserialize: %v", err)
	}
	_, err = SerializeMetadata(map[string]interface{}{}, Brotli)
	if !errors.Is(err, ErrUnsupportedCompression) {
		t.Fatalf("metadata: %v", err)
	}
}

func TestDirectoryCorrupt(t *testing.T) {
	good, err := SerializeEntries([]EntryV3{{0, 0, 10, 1}, {5, 10, 20, 1}, {9, 100, 30, 2}}, NoCompression)
	noError(t, err)

	t.Run("every truncation is an error or a clean prefix", func(t *testing.T) {
		for n := 0; n < len(good); n++ {
			// must not panic; a cut directory must not decode as complete
			if _, err := DeserializeEntries(good[:n], NoCompression); err == nil {
				t.Fatalf("truncated to %d of %d bytes decoded without error", n, len(good))
			}
		}
	})
	t.Run("entry count larger than the data", func(t *testing.T) {
		_, err := DeserializeEntries([]byte{0xff, 0xff, 0xff, 0xff, 0x0f, 1, 2, 3}, NoCompression)
		if !errors.Is(err, ErrInvalidDirectory) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("overlong varint", func(t *testing.T) {
		raw := bytes.Repeat([]byte{0xff}, 12)
		_, err := DeserializeEntries(raw, NoCompression)
		isError(t, err)
	})
	t.Run("first entry without offset", func(t *testing.T) {
		// one entry: id 0, run 1, length 1, offset column 0
		_, err := DeserializeEntries([]byte{1, 0, 1, 1, 0}, NoCompression)
		if !errors.Is(err, ErrInvalidDirectory) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("length beyond 32 bit", func(t *testing.T) {
		// one entry whose length column is 2^32
		raw := []byte{1, 0, 1, 0x80, 0x80, 0x80, 0x80, 0x10, 1}
		_, err := DeserializeEntries(raw, NoCompression)
		if !errors.Is(err, ErrInvalidDirectory) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("not gzip", func(t *testing.T) {
		_, err := DeserializeEntries([]byte("definitely not gzip"), Gzip)
		isError(t, err)
	})
	t.Run("truncated gzip", func(t *testing.T) {
		z, err := SerializeEntries([]EntryV3{{0, 0, 10, 1}, {5, 10, 20, 1}}, Gzip)
		noError(t, err)
		_, err = DeserializeEntries(z[:len(z)-6], Gzip)
		isError(t, err)
	})
	t.Run("decompression bomb", func(t *testing.T) {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		_, err := w.Write(make([]byte, MaxDirectoryBytes+1))
		noError(t, err)
		noError(t, w.Close())
		_, err = DeserializeEntries(b.Bytes(), Gzip)
		if !errors.Is(err, ErrInvalidDirectory) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("tile id overflow", func(t *testing.T) {
		// two entries with deltas 2^64-1 and 2
		raw := []byte{2}
		raw = append(raw, bytes.Repeat([]byte{0xff}, 9)...)
		raw = append(raw, 0x01, 2) // delta 1<<64 - 1, then 2
		raw = append(raw, 1, 1, 1, 1, 1, 1)
		_, err := DeserializeEntries(raw, NoCompression)
		isError(t, err)
	})
}

func TestMetadataCorrupt(t *testing.T) {
	_, err := DeserializeMetadata(bytes.NewReader([]byte("{not json")), NoCompression)
	isError(t, err)
	_, err = DeserializeMetadata(bytes.NewReader([]byte("plain")), Gzip)
	isError(t, err)
	big := bytes.Repeat([]byte{'a'}, MaxMetadataBytes+1)
	_, err = DeserializeMetadata(bytes.NewReader(big), NoCompression)
	isError(t, err)
}

func TestHeaderRoundtrip(t *testing.T) {
	header := HeaderV3{
		RootOffset: 1, RootLength: 2, MetadataOffset: 3, MetadataLength: 4,
		LeafDirectoryOffset: 5, LeafDirectoryLength: 6, TileDataOffset: 7, TileDataLength: 8,
		AddressedTilesCount: 9, TileEntriesCount: 10, TileContentsCount: 11,
		Clustered: true, InternalCompression: Gzip, TileCompression: Brotli, TileType: Mvt,
		MinZoom: 1, MaxZoom: 2,
		MinLonE7: 11000000, MinLatE7: 21000000, MaxLonE7: 12000000, MaxLatE7: 22000000,
		CenterZoom: 3, CenterLonE7: 31000000, CenterLatE7: -32000000,
	}
	b := SerializeHeader(header)
	equal(t, HeaderV3LenBytes, len(b))
	result, err := DeserializeHeader(b)
	noError(t, err)
	header.SpecVersion = 3
	equal(t, header, result)
}

func TestHeaderCorrupt(t *testing.T) {
	good := SerializeHeader(HeaderV3{})

	for _, n := range []int{0, 1, 7, 8, HeaderV3LenBytes - 1} {
		_, err := DeserializeHeader(good[:n])
		if !errors.Is(err, ErrInvalidHeader) {
			t.Fatalf("truncated to %d: %v", n, err)
		}
	}
	_, err := DeserializeHeader(nil)
	if !errors.Is(err, ErrInvalidHeader) {
		t.Fatalf("nil: %v", err)
	}

	badMagic := append([]byte(nil), good...)
	badMagic[0] = 'X'
	_, err = DeserializeHeader(badMagic)
	if !errors.Is(err, ErrInvalidHeader) {
		t.Fatalf("magic: %v", err)
	}

	for _, v := range []byte{0, 2, 4, 255} {
		bad := append([]byte(nil), good...)
		bad[7] = v
		_, err = DeserializeHeader(bad)
		if !errors.Is(err, ErrInvalidHeader) {
			t.Fatalf("version %d: %v", v, err)
		}
	}
}

func TestHeaderJSON(t *testing.T) {
	header := HeaderV3{
		TileCompression: Brotli, TileType: Mvt, MinZoom: 1, MaxZoom: 3,
		MinLonE7: 11000000, MinLatE7: 21000000, MaxLonE7: 12000000, MaxLatE7: 22000000,
		CenterZoom: 2, CenterLonE7: 31000000, CenterLatE7: 32000000,
	}
	j := header.JSON()
	equal(t, "br", j.TileCompression)
	equal(t, "mvt", j.TileType)
	equal(t, 1, j.MinZoom)
	equal(t, 3, j.MaxZoom)
	equal(t, []float64{1.1, 2.1, 1.2, 2.2}, j.Bounds)
	equal(t, []float64{3.1, 3.2, 2}, j.Center)
}

func TestBuildDirectories(t *testing.T) {
	entries := []EntryV3{{0, 0, 100, 1}}
	_, leavesBytes, numLeaves, err := BuildDirectories(entries, 100, Gzip)
	noError(t, err)
	equal(t, 0, len(leavesBytes))
	equal(t, 0, numLeaves)

	r := rand.New(rand.NewSource(3857))
	entries = nil
	var offset uint64
	for i := uint64(0); i < 1000; i++ {
		size := r.Intn(1000000)
		entries = append(entries, EntryV3{i, offset, uint32(size), 1})
		offset += uint64(size)
	}
	rootBytes, leavesBytes, numLeaves, err := BuildDirectories(entries, 1024, Gzip)
	noError(t, err)
	if len(rootBytes) > 1024 {
		t.Fatalf("root has %d bytes", len(rootBytes))
	}
	if numLeaves == 0 || len(leavesBytes) == 0 {
		t.Fatal("expected leaf directories")
	}

	// the leaf pointers resolve every entry
	root, err := DeserializeEntries(rootBytes, Gzip)
	noError(t, err)
	var got []EntryV3
	for _, p := range root {
		leaf, err := DeserializeEntries(leavesBytes[p.Offset:p.Offset+uint64(p.Length)], Gzip)
		noError(t, err)
		got = append(got, leaf...)
	}
	equal(t, entries, got)
}

func TestBuildDirectoriesImpossibleRoot(t *testing.T) {
	entries := []EntryV3{{0, 0, 100, 1}, {1, 100, 100, 1}}
	// a root of one byte can hold no directory; this must end, not loop
	_, _, _, err := BuildDirectories(entries, 1, NoCompression)
	isError(t, err)
	_, _, _, err = BuildDirectories(nil, 0, NoCompression)
	isError(t, err)
}

func TestFindTile(t *testing.T) {
	_, ok := FindTile(nil, 0)
	equal(t, false, ok)

	entries := []EntryV3{{TileID: 100, Offset: 1, Length: 1, RunLength: 1}}
	entry, ok := FindTile(entries, 100)
	equal(t, true, ok)
	equal(t, uint64(1), entry.Offset)
	_, ok = FindTile(entries, 101)
	equal(t, false, ok)
	_, ok = FindTile(entries, 99)
	equal(t, false, ok)

	entries = []EntryV3{
		{TileID: 50, Offset: 1, Length: 1, RunLength: 2},
		{TileID: 100, Offset: 2, Length: 2, RunLength: 1},
		{TileID: 150, Offset: 3, Length: 3, RunLength: 1},
	}
	entry, ok = FindTile(entries, 51)
	equal(t, true, ok)
	equal(t, uint64(1), entry.Offset)
	_, ok = FindTile(entries, 52)
	equal(t, false, ok)
	_, ok = FindTile(entries, 1<<63+5) // far beyond the last entry
	equal(t, false, ok)

	// a leaf pointer covers every id up to the next entry
	entries = []EntryV3{{TileID: 100, Offset: 1, Length: 1, RunLength: 0}}
	entry, ok = FindTile(entries, 150)
	equal(t, true, ok)
	equal(t, uint32(1), entry.Length)
}

func TestBuildRootsLeaves(t *testing.T) {
	entries := []EntryV3{{TileID: 100, Offset: 1, Length: 1, RunLength: 0}}
	_, _, numLeaves, err := buildRootsLeaves(entries, 1, Gzip)
	noError(t, err)
	equal(t, 1, numLeaves)
}

func TestTileTypeAndCompressionNames(t *testing.T) {
	equal(t, "", HeaderV3{}.Ext())
	equal(t, ".mvt", HeaderV3{TileType: Mvt}.Ext())
	equal(t, ".png", HeaderV3{TileType: Png}.Ext())
	equal(t, ".jpg", HeaderV3{TileType: Jpeg}.Ext())
	equal(t, ".webp", HeaderV3{TileType: Webp}.Ext())
	equal(t, ".avif", HeaderV3{TileType: Avif}.Ext())
	equal(t, ".mlt", HeaderV3{TileType: Mlt}.Ext())

	for _, n := range []string{"mvt", "png", "jpg", "webp", "avif", "mlt", ""} {
		equal(t, n, tileTypeToString(stringToTileType(n)))
	}

	for _, c := range []struct {
		name string
		has  bool
	}{{"gzip", true}, {"br", true}, {"zstd", true}, {"none", false}, {"unknown", false}} {
		s, has := compressionToString(stringToCompression(c.name))
		equal(t, c.has, has)
		equal(t, c.name, s)
	}

	ct, ok := HeaderV3{TileType: Mvt}.ContentType()
	equal(t, true, ok)
	equal(t, "application/x-protobuf", ct)
	_, ok = HeaderV3{}.ContentType()
	equal(t, false, ok)
}

func TestMetadataRoundtrip(t *testing.T) {
	data := map[string]interface{}{"foo": "bar"}
	for _, c := range []Compression{NoCompression, Gzip} {
		b, err := SerializeMetadata(data, c)
		noError(t, err)
		newData, err := DeserializeMetadata(bytes.NewReader(b), c)
		noError(t, err)
		equal(t, "bar", newData["foo"])
	}
}

func TestArchiveRoundtrip(t *testing.T) {
	tiles := map[Zxy][]byte{}
	for z := uint8(0); z <= 4; z++ {
		for x := uint32(0); x < 1<<z; x++ {
			for y := uint32(0); y < 1<<z; y++ {
				tiles[Zxy{z, x, y}] = []byte{byte(z), byte(x), byte(y), 0xAA}
			}
		}
	}
	meta := map[string]interface{}{"schema_version": "4.15.2"}
	header := HeaderV3{TileType: Mvt, TileCompression: Gzip, MinLonE7: -1800000000, MaxLonE7: 1800000000}

	for _, tc := range []struct {
		name     string
		leafSize int
		comp     Compression
	}{
		{"root only", 0, Gzip},
		{"root only, uncompressed", 0, NoCompression},
		{"leaf directories", 7, Gzip},
		{"leaf directories of one entry", 1, NoCompression},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archive := fakeArchive(t, header, meta, tiles, tc.leafSize, tc.comp)

			h, err := DeserializeHeader(archive)
			noError(t, err)
			equal(t, uint8(4), h.MaxZoom)
			equal(t, uint64(len(tiles)), h.AddressedTilesCount)
			equal(t, tc.leafSize > 0, h.LeafDirectoryLength > 0)

			md, err := DeserializeMetadata(bytes.NewReader(archive[h.MetadataOffset:h.MetadataOffset+h.MetadataLength]), h.InternalCompression)
			noError(t, err)
			equal(t, "4.15.2", md["schema_version"])

			got := map[Zxy][]byte{}
			var lastID uint64
			var ordered = true
			err = IterateEntries(h, sliceFetch(archive), func(e EntryV3) {
				equal(t, uint32(1), e.RunLength)
				if e.TileID < lastID {
					ordered = false
				}
				lastID = e.TileID
				z, x, y := IDToZxy(e.TileID)
				start := h.TileDataOffset + e.Offset
				got[Zxy{z, x, y}] = archive[start : start+uint64(e.Length)]
			})
			noError(t, err)
			equal(t, true, ordered)
			equal(t, tiles, got)
		})
	}
}

func TestIterateEntriesErrors(t *testing.T) {
	tiles := map[Zxy][]byte{{1, 0, 0}: {1}, {1, 1, 0}: {2}, {1, 0, 1}: {3}, {1, 1, 1}: {4}}
	archive := fakeArchive(t, HeaderV3{TileType: Mvt}, map[string]interface{}{}, tiles, 2, Gzip)
	h, err := DeserializeHeader(archive)
	noError(t, err)

	t.Run("truncated file", func(t *testing.T) {
		err := IterateEntries(h, sliceFetch(archive[:int(h.LeafDirectoryOffset)+3]), func(EntryV3) {})
		isError(t, err)
	})
	t.Run("fetch failure", func(t *testing.T) {
		err := IterateEntries(h, func(uint64, uint64) ([]byte, error) { return nil, errShortRead }, func(EntryV3) {})
		if !errors.Is(err, errShortRead) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("leaf that points at itself", func(t *testing.T) {
		// a root with one leaf pointer whose leaf is the same directory
		root, err := SerializeEntries([]EntryV3{{0, 0, 0, 0}}, NoCompression)
		noError(t, err)
		h := HeaderV3{InternalCompression: NoCompression, RootOffset: 0, RootLength: uint64(len(root)), LeafDirectoryOffset: 0}
		// every fetch returns the root again, so the pointer recurses
		err = IterateEntries(h, func(uint64, uint64) ([]byte, error) { return root, nil }, func(EntryV3) {})
		isError(t, err)
	})
	t.Run("corrupt root", func(t *testing.T) {
		bad := append([]byte(nil), archive...)
		for i := h.RootOffset; i < h.RootOffset+h.RootLength; i++ {
			bad[i] = 0xff
		}
		isError(t, IterateEntries(h, sliceFetch(bad), func(EntryV3) {}))
	})
}

// FuzzDeserialize feeds arbitrary bytes to the decoders; they must return
// errors, never panic or allocate without bound.
func FuzzDeserialize(f *testing.F) {
	good, _ := SerializeEntries([]EntryV3{{0, 0, 10, 1}, {5, 10, 20, 1}, {9, 100, 30, 2}}, NoCompression)
	gz, _ := SerializeEntries([]EntryV3{{0, 0, 10, 1}, {5, 10, 20, 0}}, Gzip)
	f.Add(good, uint8(NoCompression))
	f.Add(gz, uint8(Gzip))
	f.Add(SerializeHeader(HeaderV3{MaxZoom: 7}), uint8(Gzip))
	f.Fuzz(func(t *testing.T, data []byte, c uint8) {
		_, _ = DeserializeHeader(data)
		entries, err := DeserializeEntries(data, Compression(c))
		if err == nil {
			// whatever decodes must encode again
			if _, err := SerializeEntries(entries, NoCompression); err != nil {
				t.Fatal(err)
			}
		}
		_, _ = DeserializeMetadata(bytes.NewReader(data), Compression(c))
	})
}
