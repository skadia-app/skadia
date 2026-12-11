// Package pmtiles reads and writes the PMTiles v3 archive format.
//
// Copied from github.com/protomaps/go-pmtiles v1.31.2 (pmtiles/directory.go),
// trimmed and adapted. Copyright 2021 Protomaps LLC; BSD-3-Clause, see
// LICENSE in this directory. Changes against the original: panics and
// ignored decode errors became errors, directory and metadata decoding is
// bounded, entries are decoded from byte slices, the unused command-line
// helpers were dropped.
package pmtiles

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Limits for data decoded from an archive. They bound the memory that a
// corrupted or hostile archive can make a reader allocate.
const (
	// MaxDirectoryBytes caps one decompressed directory.
	MaxDirectoryBytes = 64 << 20
	// MaxMetadataBytes caps the decompressed metadata JSON.
	MaxMetadataBytes = 16 << 20
	// maxDirectoryDepth is the deepest directory nesting IterateEntries follows.
	maxDirectoryDepth = 3
)

// Errors returned for malformed archives.
var (
	ErrUnsupportedCompression = errors.New("pmtiles: compression not supported")
	ErrInvalidHeader          = errors.New("pmtiles: invalid header")
	ErrInvalidDirectory       = errors.New("pmtiles: invalid directory")
)

// Zxy is a tile coordinate.
type Zxy struct {
	Z uint8
	X uint32
	Y uint32
}

// Compression is the compression algorithm applied to individual tiles (or none)
type Compression uint8

// Compression values as stored in the header.
const (
	UnknownCompression Compression = 0
	NoCompression      Compression = 1
	Gzip               Compression = 2
	Brotli             Compression = 3
	Zstd               Compression = 4
)

// TileType is the format of individual tile contents in the archive.
type TileType uint8

// Tile type values as stored in the header.
const (
	UnknownTileType TileType = 0
	Mvt             TileType = 1
	Png             TileType = 2
	Jpeg            TileType = 3
	Webp            TileType = 4
	Avif            TileType = 5
	Mlt             TileType = 6
)

// HeaderV3LenBytes is the fixed-size binary header size.
const HeaderV3LenBytes = 127

// HeaderV3 is a binary header for PMTiles specification version 3.
type HeaderV3 struct {
	SpecVersion         uint8
	RootOffset          uint64
	RootLength          uint64
	MetadataOffset      uint64
	MetadataLength      uint64
	LeafDirectoryOffset uint64
	LeafDirectoryLength uint64
	TileDataOffset      uint64
	TileDataLength      uint64
	AddressedTilesCount uint64
	TileEntriesCount    uint64
	TileContentsCount   uint64
	Clustered           bool
	InternalCompression Compression
	TileCompression     Compression
	TileType            TileType
	MinZoom             uint8
	MaxZoom             uint8
	MinLonE7            int32
	MinLatE7            int32
	MaxLonE7            int32
	MaxLatE7            int32
	CenterZoom          uint8
	CenterLonE7         int32
	CenterLatE7         int32
}

// HeaderJson is a human-readable representation of parts of the binary header
// that may need to be manually edited.
// Omitted parts are the responsibility of the generator program and not editable.
// The formatting is aligned with the TileJSON / MBTiles specification.
type HeaderJson struct {
	TileCompression string    `json:"tile_compression"`
	TileType        string    `json:"tile_type"`
	MinZoom         int       `json:"minzoom"`
	MaxZoom         int       `json:"maxzoom"`
	Bounds          []float64 `json:"bounds"`
	Center          []float64 `json:"center"`
}

// ContentType returns the media type of the tiles, false for an unknown type.
func (h HeaderV3) ContentType() (string, bool) {
	switch h.TileType {
	case Mvt:
		return "application/x-protobuf", true
	case Png:
		return "image/png", true
	case Jpeg:
		return "image/jpeg", true
	case Webp:
		return "image/webp", true
	case Avif:
		return "image/avif", true
	case Mlt:
		return "application/vnd.maplibre-tile", true
	default:
		return "", false
	}
}

// Ext returns the file extension of the tile type (with dot), "" if unknown.
func (h HeaderV3) Ext() string {
	base := tileTypeToString(h.TileType)
	if base == "" {
		return ""
	}
	return "." + base
}

func tileTypeToString(t TileType) string {
	switch t {
	case Mvt:
		return "mvt"
	case Png:
		return "png"
	case Jpeg:
		return "jpg"
	case Webp:
		return "webp"
	case Avif:
		return "avif"
	case Mlt:
		return "mlt"
	default:
		return ""
	}
}

func stringToTileType(t string) TileType {
	switch t {
	case "mvt":
		return Mvt
	case "png":
		return Png
	case "jpg":
		return Jpeg
	case "webp":
		return Webp
	case "avif":
		return Avif
	case "mlt":
		return Mlt
	default:
		return UnknownTileType
	}
}

func compressionToString(compression Compression) (string, bool) {
	switch compression {
	case NoCompression:
		return "none", false
	case Gzip:
		return "gzip", true
	case Brotli:
		return "br", true
	case Zstd:
		return "zstd", true
	default:
		return "unknown", false
	}
}

func stringToCompression(s string) Compression {
	switch s {
	case "none":
		return NoCompression
	case "gzip":
		return Gzip
	case "br":
		return Brotli
	case "zstd":
		return Zstd
	default:
		return UnknownCompression
	}
}

// JSON returns the human-readable form of the header.
func (h HeaderV3) JSON() HeaderJson {
	compressionString, _ := compressionToString(h.TileCompression)
	return HeaderJson{
		TileCompression: compressionString,
		TileType:        tileTypeToString(h.TileType),
		MinZoom:         int(h.MinZoom),
		MaxZoom:         int(h.MaxZoom),
		Bounds:          []float64{float64(h.MinLonE7) / 10000000, float64(h.MinLatE7) / 10000000, float64(h.MaxLonE7) / 10000000, float64(h.MaxLatE7) / 10000000},
		Center:          []float64{float64(h.CenterLonE7) / 10000000, float64(h.CenterLatE7) / 10000000, float64(h.CenterZoom)},
	}
}

// EntryV3 is an entry in a PMTiles spec version 3 directory. RunLength 0
// marks a pointer to a leaf directory (Offset and Length address the leaf
// relative to the leaf section), anything else a tile run.
type EntryV3 struct {
	TileID    uint64
	Offset    uint64
	Length    uint32
	RunLength uint32
}

// SerializeMetadata encodes the metadata JSON, uncompressed or gzipped.
func SerializeMetadata(metadata map[string]interface{}, compression Compression) ([]byte, error) {
	jsonBytes, err := json.Marshal(metadata)
	if err != nil {
		return nil, err
	}
	switch compression {
	case NoCompression:
		return jsonBytes, nil
	case Gzip:
		return gzipBytes(jsonBytes)
	default:
		return nil, ErrUnsupportedCompression
	}
}

func gzipBytes(data []byte) ([]byte, error) {
	var b bytes.Buffer
	w, err := gzip.NewWriterLevel(&b, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(data); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// decompress returns data decoded per compression, failing when the decoded
// size exceeds limit.
func decompress(data []byte, compression Compression, limit int64) ([]byte, error) {
	switch compression {
	case NoCompression:
		if int64(len(data)) > limit {
			return nil, fmt.Errorf("%w: %d bytes exceed the limit of %d", ErrInvalidDirectory, len(data), limit)
		}
		return data, nil
	case Gzip:
		zr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		out, err := io.ReadAll(io.LimitReader(zr, limit+1))
		if err != nil {
			return nil, err
		}
		if int64(len(out)) > limit {
			return nil, fmt.Errorf("%w: decoded data exceeds the limit of %d bytes", ErrInvalidDirectory, limit)
		}
		return out, nil
	default:
		return nil, ErrUnsupportedCompression
	}
}

// DeserializeMetadataBytes returns the decoded metadata JSON.
func DeserializeMetadataBytes(reader io.Reader, compression Compression) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(reader, MaxMetadataBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxMetadataBytes {
		return nil, fmt.Errorf("pmtiles: metadata exceeds %d bytes", MaxMetadataBytes)
	}
	return decompress(raw, compression, MaxMetadataBytes)
}

// DeserializeMetadata decodes the metadata JSON object.
func DeserializeMetadata(reader io.Reader, compression Compression) (map[string]interface{}, error) {
	jsonBytes, err := DeserializeMetadataBytes(reader, compression)
	if err != nil {
		return nil, err
	}
	var metadata map[string]interface{}
	if err := json.Unmarshal(jsonBytes, &metadata); err != nil {
		return nil, err
	}
	return metadata, nil
}

// SerializeEntries encodes a directory. Entries must be sorted by TileID.
func SerializeEntries(entries []EntryV3, compression Compression) ([]byte, error) {
	var raw bytes.Buffer
	tmp := make([]byte, binary.MaxVarintLen64)
	put := func(v uint64) {
		n := binary.PutUvarint(tmp, v)
		raw.Write(tmp[:n])
	}

	put(uint64(len(entries)))

	lastID := uint64(0)
	for _, entry := range entries {
		put(entry.TileID - lastID)
		lastID = entry.TileID
	}
	for _, entry := range entries {
		put(uint64(entry.RunLength))
	}
	for _, entry := range entries {
		put(uint64(entry.Length))
	}
	for i, entry := range entries {
		if i > 0 && entry.Offset == entries[i-1].Offset+uint64(entries[i-1].Length) {
			put(0)
		} else {
			put(entry.Offset + 1) // add 1 to not conflict with 0
		}
	}

	switch compression {
	case NoCompression:
		return raw.Bytes(), nil
	case Gzip:
		return gzipBytes(raw.Bytes())
	default:
		return nil, ErrUnsupportedCompression
	}
}

// DeserializeEntries decodes a directory. A truncated, malformed or
// oversized directory is an error.
func DeserializeEntries(data []byte, compression Compression) ([]EntryV3, error) {
	raw, err := decompress(data, compression, MaxDirectoryBytes)
	if err != nil {
		return nil, err
	}
	pos := 0
	next := func() (uint64, error) {
		v, n := binary.Uvarint(raw[pos:])
		if n <= 0 {
			return 0, fmt.Errorf("%w: truncated or overlong varint", ErrInvalidDirectory)
		}
		pos += n
		return v, nil
	}

	numEntries, err := next()
	if err != nil {
		return nil, err
	}
	// Every entry takes at least one byte in each of the four columns.
	if numEntries > uint64(len(raw)-pos)/4 {
		return nil, fmt.Errorf("%w: %d entries do not fit the data", ErrInvalidDirectory, numEntries)
	}

	entries := make([]EntryV3, numEntries)

	lastID := uint64(0)
	for i := range entries {
		delta, err := next()
		if err != nil {
			return nil, err
		}
		if lastID+delta < lastID {
			return nil, fmt.Errorf("%w: tile id overflow", ErrInvalidDirectory)
		}
		lastID += delta
		entries[i].TileID = lastID
	}
	for i := range entries {
		v, err := next()
		if err != nil {
			return nil, err
		}
		if v > 1<<32-1 {
			return nil, fmt.Errorf("%w: run length %d out of range", ErrInvalidDirectory, v)
		}
		entries[i].RunLength = uint32(v)
	}
	for i := range entries {
		v, err := next()
		if err != nil {
			return nil, err
		}
		if v > 1<<32-1 {
			return nil, fmt.Errorf("%w: length %d out of range", ErrInvalidDirectory, v)
		}
		entries[i].Length = uint32(v)
	}
	for i := range entries {
		v, err := next()
		if err != nil {
			return nil, err
		}
		switch {
		case i > 0 && v == 0:
			entries[i].Offset = entries[i-1].Offset + uint64(entries[i-1].Length)
		case v == 0:
			return nil, fmt.Errorf("%w: first entry has no offset", ErrInvalidDirectory)
		default:
			entries[i].Offset = v - 1
		}
	}

	return entries, nil
}

// FindTile looks a tile id up in a sorted directory. For a leaf pointer
// (RunLength 0) it returns the leaf entry that covers the id.
func FindTile(entries []EntryV3, tileID uint64) (EntryV3, bool) {
	m := 0
	n := len(entries) - 1
	for m <= n {
		k := (n + m) >> 1
		switch {
		case tileID > entries[k].TileID:
			m = k + 1
		case tileID < entries[k].TileID:
			n = k - 1
		default:
			return entries[k], true
		}
	}

	// at this point, m > n
	if n >= 0 {
		if entries[n].RunLength == 0 {
			return entries[n], true
		}
		if tileID-entries[n].TileID < uint64(entries[n].RunLength) {
			return entries[n], true
		}
	}
	return EntryV3{}, false
}

// SerializeHeader encodes the fixed-size header.
func SerializeHeader(header HeaderV3) []byte {
	b := make([]byte, HeaderV3LenBytes)
	copy(b[0:7], "PMTiles")

	b[7] = 3
	binary.LittleEndian.PutUint64(b[8:8+8], header.RootOffset)
	binary.LittleEndian.PutUint64(b[16:16+8], header.RootLength)
	binary.LittleEndian.PutUint64(b[24:24+8], header.MetadataOffset)
	binary.LittleEndian.PutUint64(b[32:32+8], header.MetadataLength)
	binary.LittleEndian.PutUint64(b[40:40+8], header.LeafDirectoryOffset)
	binary.LittleEndian.PutUint64(b[48:48+8], header.LeafDirectoryLength)
	binary.LittleEndian.PutUint64(b[56:56+8], header.TileDataOffset)
	binary.LittleEndian.PutUint64(b[64:64+8], header.TileDataLength)
	binary.LittleEndian.PutUint64(b[72:72+8], header.AddressedTilesCount)
	binary.LittleEndian.PutUint64(b[80:80+8], header.TileEntriesCount)
	binary.LittleEndian.PutUint64(b[88:88+8], header.TileContentsCount)
	if header.Clustered {
		b[96] = 0x1
	}
	b[97] = uint8(header.InternalCompression)
	b[98] = uint8(header.TileCompression)
	b[99] = uint8(header.TileType)
	b[100] = header.MinZoom
	b[101] = header.MaxZoom
	binary.LittleEndian.PutUint32(b[102:102+4], uint32(header.MinLonE7))
	binary.LittleEndian.PutUint32(b[106:106+4], uint32(header.MinLatE7))
	binary.LittleEndian.PutUint32(b[110:110+4], uint32(header.MaxLonE7))
	binary.LittleEndian.PutUint32(b[114:114+4], uint32(header.MaxLatE7))
	b[118] = header.CenterZoom
	binary.LittleEndian.PutUint32(b[119:119+4], uint32(header.CenterLonE7))
	binary.LittleEndian.PutUint32(b[123:123+4], uint32(header.CenterLatE7))
	return b
}

// DeserializeHeader decodes the fixed-size header from d, which must hold at
// least HeaderV3LenBytes bytes.
func DeserializeHeader(d []byte) (HeaderV3, error) {
	h := HeaderV3{}
	if len(d) < HeaderV3LenBytes {
		return h, fmt.Errorf("%w: %d bytes, need %d", ErrInvalidHeader, len(d), HeaderV3LenBytes)
	}
	if string(d[0:7]) != "PMTiles" {
		return h, fmt.Errorf("%w: magic number not detected, not a PMTiles archive", ErrInvalidHeader)
	}

	specVersion := d[7]
	if specVersion != 3 {
		return h, fmt.Errorf("%w: archive is spec version %d, only version 3 is supported", ErrInvalidHeader, specVersion)
	}

	h.SpecVersion = specVersion
	h.RootOffset = binary.LittleEndian.Uint64(d[8 : 8+8])
	h.RootLength = binary.LittleEndian.Uint64(d[16 : 16+8])
	h.MetadataOffset = binary.LittleEndian.Uint64(d[24 : 24+8])
	h.MetadataLength = binary.LittleEndian.Uint64(d[32 : 32+8])
	h.LeafDirectoryOffset = binary.LittleEndian.Uint64(d[40 : 40+8])
	h.LeafDirectoryLength = binary.LittleEndian.Uint64(d[48 : 48+8])
	h.TileDataOffset = binary.LittleEndian.Uint64(d[56 : 56+8])
	h.TileDataLength = binary.LittleEndian.Uint64(d[64 : 64+8])
	h.AddressedTilesCount = binary.LittleEndian.Uint64(d[72 : 72+8])
	h.TileEntriesCount = binary.LittleEndian.Uint64(d[80 : 80+8])
	h.TileContentsCount = binary.LittleEndian.Uint64(d[88 : 88+8])
	h.Clustered = (d[96] == 0x1)
	h.InternalCompression = Compression(d[97])
	h.TileCompression = Compression(d[98])
	h.TileType = TileType(d[99])
	h.MinZoom = d[100]
	h.MaxZoom = d[101]
	h.MinLonE7 = int32(binary.LittleEndian.Uint32(d[102 : 102+4]))
	h.MinLatE7 = int32(binary.LittleEndian.Uint32(d[106 : 106+4]))
	h.MaxLonE7 = int32(binary.LittleEndian.Uint32(d[110 : 110+4]))
	h.MaxLatE7 = int32(binary.LittleEndian.Uint32(d[114 : 114+4]))
	h.CenterZoom = d[118]
	h.CenterLonE7 = int32(binary.LittleEndian.Uint32(d[119 : 119+4]))
	h.CenterLatE7 = int32(binary.LittleEndian.Uint32(d[123 : 123+4]))

	return h, nil
}

func buildRootsLeaves(entries []EntryV3, leafSize int, compression Compression) ([]byte, []byte, int, error) {
	rootEntries := make([]EntryV3, 0)
	leavesBytes := make([]byte, 0)
	numLeaves := 0

	for idx := 0; idx < len(entries); idx += leafSize {
		numLeaves++
		end := idx + leafSize
		if idx+leafSize > len(entries) {
			end = len(entries)
		}
		serialized, err := SerializeEntries(entries[idx:end], compression)
		if err != nil {
			return nil, nil, 0, err
		}

		rootEntries = append(rootEntries, EntryV3{entries[idx].TileID, uint64(len(leavesBytes)), uint32(len(serialized)), 0})
		leavesBytes = append(leavesBytes, serialized...)
	}

	rootBytes, err := SerializeEntries(rootEntries, compression)
	if err != nil {
		return nil, nil, 0, err
	}
	return rootBytes, leavesBytes, numLeaves, nil
}

// BuildDirectories splits sorted entries into a root directory of at most
// targetRootLen bytes and, when the entries do not fit, leaf directories. It
// returns the root bytes, the concatenated leaf bytes and the leaf count.
func BuildDirectories(entries []EntryV3, targetRootLen int, compression Compression) ([]byte, []byte, int, error) {
	if len(entries) < 16384 {
		testRootBytes, err := SerializeEntries(entries, compression)
		if err != nil {
			return nil, nil, 0, err
		}
		// Case 1: the entire directory fits into the target len
		if len(testRootBytes) <= targetRootLen {
			return testRootBytes, make([]byte, 0), 0, nil
		}
	}

	// Case 3: the root directory holds leaf pointers only. Increase the leaf
	// size until the root fits.
	leafSize := float32(len(entries)) / 3500
	if leafSize < 4096 {
		leafSize = 4096
	}

	for {
		rootBytes, leavesBytes, numLeaves, err := buildRootsLeaves(entries, int(leafSize), compression)
		if err != nil {
			return nil, nil, 0, err
		}
		if len(rootBytes) <= targetRootLen {
			return rootBytes, leavesBytes, numLeaves, nil
		}
		if numLeaves <= 1 {
			// A single leaf pointer is the smallest possible root.
			return nil, nil, 0, fmt.Errorf("pmtiles: root directory cannot fit %d bytes", targetRootLen)
		}
		leafSize *= 1.2
	}
}

// IterateEntries calls operation for every tile entry (RunLength > 0) of the
// archive, following leaf directories read through fetch.
func IterateEntries(header HeaderV3, fetch func(offset, length uint64) ([]byte, error), operation func(EntryV3)) error {
	var collect func(dirOffset, dirLength uint64, depth int) error

	collect = func(dirOffset, dirLength uint64, depth int) error {
		if depth > maxDirectoryDepth {
			return fmt.Errorf("%w: directories nested deeper than %d levels", ErrInvalidDirectory, maxDirectoryDepth)
		}
		data, err := fetch(dirOffset, dirLength)
		if err != nil {
			return err
		}

		directory, err := DeserializeEntries(data, header.InternalCompression)
		if err != nil {
			return err
		}
		for _, entry := range directory {
			if entry.RunLength > 0 {
				operation(entry)
			} else if err := collect(header.LeafDirectoryOffset+entry.Offset, uint64(entry.Length), depth+1); err != nil {
				return err
			}
		}
		return nil
	}

	return collect(header.RootOffset, header.RootLength, 1)
}
