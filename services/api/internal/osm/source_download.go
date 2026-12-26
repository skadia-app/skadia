package osm

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
)

// CatalogHosts returns the hosts of the catalogue's download and replication
// (update) URLs.
func CatalogHosts() []string {
	var hosts []string
	add := func(u string) {
		if h := httpfetch.HostOf(u); h != "" && !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	for _, r := range Regions {
		add(r.URL)
		add(r.UpdatesURL)
	}
	return hosts
}

// NewDownloadClient returns the download client for source files and
// replication diffs, limited to the catalogue hosts plus extraHosts.
func NewDownloadClient(extraHosts ...string) *httpfetch.Client {
	return httpfetch.New(httpfetch.Options{AllowedHosts: append(CatalogHosts(), extraHosts...)})
}

// PartPath is the path a source download is written to until it is complete.
func PartPath(path string) string { return path + ".part" }

// SourceDownload describes the download of one source file.
type SourceDownload struct {
	// URL is the download URL; redirects are followed by the client.
	URL string
	// Path is the final file path. The download goes to PartPath(Path) and
	// is renamed when complete.
	Path string
	// Validator is the validator stored when the existing part was started
	// ("" = none: an existing part is started over).
	Validator string
	// StoreValidator persists the validator of a download that starts from
	// byte 0, before any byte is written, and is called with "" once the file
	// is complete. May be nil.
	StoreValidator func(validator string) error
	// Progress is called with (bytes in the part, total; -1 unknown). May be
	// nil.
	Progress func(done, total int64)
}

// SourceDownloadResult is the outcome of DownloadSource.
type SourceDownloadResult struct {
	// Size is the size of the complete file.
	Size int64
	// Resumed is true when an existing part was continued.
	Resumed bool
	// Header is the replication information from the file header (empty
	// fields when the file carries none).
	Header PBFHeader
}

// DownloadSource downloads a source file into its part file, continuing an
// existing part when d.Validator is set, and renames the part to d.Path once
// its length is the announced one. The header of the complete file is
// checked before the rename: a file that is not a PBF (an error page) is
// deleted with its validator, so the next attempt starts over.
//
// On an interrupted download the part stays for the next attempt; d.Path is
// never touched before the download is complete.
func DownloadSource(ctx context.Context, client *httpfetch.Client, d SourceDownload) (SourceDownloadResult, error) {
	part := PartPath(d.Path)
	rr, err := client.GetRange(ctx, d.URL, part, d.Validator, d.StoreValidator, d.Progress)
	if err != nil {
		return SourceDownloadResult{Resumed: rr.Resumed}, fmt.Errorf("download source %s: %w", d.URL, err)
	}
	if !rr.Complete {
		return SourceDownloadResult{Resumed: rr.Resumed}, fmt.Errorf("download source %s: incomplete (%d of %d bytes)", d.URL, rr.Size, rr.Total)
	}

	hdr, herr := ReadPBFHeader(part)
	switch {
	case herr == nil:
	case errors.Is(herr, ErrPBFCompression):
		// A valid file with a block compression this reader does not
		// decode: keep it, the header fields stay empty.
		slog.Warn("osm source: header not readable", "path", d.Path, "error", herr)
	default:
		_ = os.Remove(part)
		if d.StoreValidator != nil {
			_ = d.StoreValidator("")
		}
		return SourceDownloadResult{}, fmt.Errorf("download source %s: not a valid PBF file: %w", d.URL, herr)
	}

	if err := os.Rename(part, d.Path); err != nil {
		return SourceDownloadResult{}, fmt.Errorf("download source: rename part: %w", err)
	}
	if d.StoreValidator != nil {
		if err := d.StoreValidator(""); err != nil {
			return SourceDownloadResult{}, fmt.Errorf("download source: clear validator: %w", err)
		}
	}
	return SourceDownloadResult{Size: rr.Size, Resumed: rr.Resumed, Header: hdr}, nil
}

// PBFHeader holds the generator and replication fields of a PBF file header.
type PBFHeader struct {
	// Generator is the writing program (empty when absent).
	Generator string
	// ReplicationURL is the replication base URL ("" when absent). It comes
	// from the file: check it with httpfetch.Client.Allowed before use.
	ReplicationURL string
	// Sequence is the replication sequence number (0 when absent).
	Sequence int
	// Timestamp is the replication timestamp (zero when absent).
	Timestamp time.Time
}

var (
	// ErrNotPBF is returned by ReadPBFHeader for a file that does not start
	// with a PBF header block.
	ErrNotPBF = errors.New("not a PBF file")
	// ErrPBFCompression is returned for a header block with a compression
	// ReadPBFHeader does not decode.
	ErrPBFCompression = errors.New("unsupported PBF block compression")
)

// PBF size limits (file format: BlobHeader ≤ 64 KiB, Blob ≤ 32 MiB).
const (
	maxPBFBlobHeader = 64 << 10
	maxPBFBlob       = 32 << 20
)

// ReadPBFHeader reads the generator and replication fields from the header block of a PBF
// file. It reads only the first block, so it is cheap for files of any size.
// Header blocks stored raw, zlib- or lz4-compressed are decoded; other
// compressions return ErrPBFCompression.
func ReadPBFHeader(path string) (PBFHeader, error) {
	f, err := os.Open(path)
	if err != nil {
		return PBFHeader{}, err
	}
	defer f.Close()
	return readPBFHeader(bufio.NewReader(f))
}

func readPBFHeader(r io.Reader) (PBFHeader, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return PBFHeader{}, fmt.Errorf("%w: %v", ErrNotPBF, err)
	}
	hlen := binary.BigEndian.Uint32(lenBuf[:])
	if hlen == 0 || hlen > maxPBFBlobHeader {
		return PBFHeader{}, fmt.Errorf("%w: blob header length %d", ErrNotPBF, hlen)
	}
	bh := make([]byte, hlen)
	if _, err := io.ReadFull(r, bh); err != nil {
		return PBFHeader{}, fmt.Errorf("%w: %v", ErrNotPBF, err)
	}
	var blobType string
	var dataSize int64 = -1
	if err := walkProto(bh, func(num protowire.Number, typ protowire.Type, v []byte, n uint64) {
		switch {
		case num == 1 && typ == protowire.BytesType:
			blobType = string(v)
		case num == 3 && typ == protowire.VarintType:
			dataSize = int64(n)
		}
	}); err != nil {
		return PBFHeader{}, fmt.Errorf("%w: blob header: %v", ErrNotPBF, err)
	}
	if blobType != "OSMHeader" {
		return PBFHeader{}, fmt.Errorf("%w: first block is %q", ErrNotPBF, blobType)
	}
	if dataSize <= 0 || dataSize > maxPBFBlob {
		return PBFHeader{}, fmt.Errorf("%w: blob size %d", ErrNotPBF, dataSize)
	}
	blob := make([]byte, dataSize)
	if _, err := io.ReadFull(r, blob); err != nil {
		return PBFHeader{}, fmt.Errorf("%w: %v", ErrNotPBF, err)
	}
	block, err := decodePBFBlob(blob)
	if err != nil {
		return PBFHeader{}, err
	}
	var h PBFHeader
	if err := walkProto(block, func(num protowire.Number, typ protowire.Type, v []byte, n uint64) {
		switch {
		case num == 16 && typ == protowire.BytesType:
			h.Generator = string(v)
		case num == 32 && typ == protowire.VarintType:
			if n > 0 {
				h.Timestamp = time.Unix(int64(n), 0).UTC()
			}
		case num == 33 && typ == protowire.VarintType:
			h.Sequence = int(int64(n))
		case num == 34 && typ == protowire.BytesType:
			h.ReplicationURL = string(v)
		}
	}); err != nil {
		return PBFHeader{}, fmt.Errorf("%w: header block: %v", ErrNotPBF, err)
	}
	return h, nil
}

// decodePBFBlob returns the uncompressed payload of a Blob message.
func decodePBFBlob(blob []byte) ([]byte, error) {
	var raw, zdata, lz4data []byte
	var rawSize int64 = -1
	other := ""
	if err := walkProto(blob, func(num protowire.Number, typ protowire.Type, v []byte, n uint64) {
		switch num {
		case 1:
			raw = v
		case 2:
			if typ == protowire.VarintType {
				rawSize = int64(n)
			}
		case 3:
			zdata = v
		case 4:
			other = "lzma"
		case 5:
			other = "bzip2"
		case 6:
			lz4data = v
		case 7:
			other = "zstd"
		}
	}); err != nil {
		return nil, fmt.Errorf("%w: blob: %v", ErrNotPBF, err)
	}
	switch {
	case raw != nil:
		return raw, nil
	case zdata != nil:
		zr, err := zlib.NewReader(bytes.NewReader(zdata))
		if err != nil {
			return nil, fmt.Errorf("%w: zlib: %v", ErrNotPBF, err)
		}
		defer zr.Close()
		out, err := io.ReadAll(io.LimitReader(zr, maxPBFBlob+1))
		if err != nil || len(out) > maxPBFBlob {
			return nil, fmt.Errorf("%w: zlib payload: %v", ErrNotPBF, err)
		}
		return out, nil
	case lz4data != nil:
		if rawSize < 0 || rawSize > maxPBFBlob {
			return nil, fmt.Errorf("%w: lz4 raw size %d", ErrNotPBF, rawSize)
		}
		out, err := lz4DecodeBlock(lz4data, int(rawSize))
		if err != nil {
			return nil, fmt.Errorf("%w: lz4: %v", ErrNotPBF, err)
		}
		return out, nil
	case other != "":
		return nil, fmt.Errorf("%w: %s", ErrPBFCompression, other)
	}
	return nil, fmt.Errorf("%w: empty blob", ErrNotPBF)
}

// walkProto calls fn for every field of a protobuf message. Groups and fixed
// types are skipped; v is the payload of a bytes field, n the value of a
// varint.
func walkProto(b []byte, fn func(num protowire.Number, typ protowire.Type, v []byte, n uint64)) error {
	for len(b) > 0 {
		num, typ, l := protowire.ConsumeTag(b)
		if l < 0 {
			return protowire.ParseError(l)
		}
		b = b[l:]
		switch typ {
		case protowire.VarintType:
			n, l := protowire.ConsumeVarint(b)
			if l < 0 {
				return protowire.ParseError(l)
			}
			fn(num, typ, nil, n)
			b = b[l:]
		case protowire.BytesType:
			v, l := protowire.ConsumeBytes(b)
			if l < 0 {
				return protowire.ParseError(l)
			}
			fn(num, typ, v, 0)
			b = b[l:]
		default:
			l := protowire.ConsumeFieldValue(num, typ, b)
			if l < 0 {
				return protowire.ParseError(l)
			}
			b = b[l:]
		}
	}
	return nil
}

// lz4DecodeBlock decodes one LZ4 block (no frame) of known decoded size.
func lz4DecodeBlock(src []byte, size int) ([]byte, error) {
	dst := make([]byte, 0, size)
	i := 0
	readLen := func(base int) (int, error) {
		n := base
		if base != 15 {
			return n, nil
		}
		for {
			if i >= len(src) {
				return 0, errors.New("truncated length")
			}
			b := int(src[i])
			i++
			n += b
			if n > size {
				return 0, errors.New("length exceeds output")
			}
			if b != 255 {
				return n, nil
			}
		}
	}
	for i < len(src) {
		token := src[i]
		i++
		lit, err := readLen(int(token >> 4))
		if err != nil {
			return nil, err
		}
		if i+lit > len(src) || len(dst)+lit > size {
			return nil, errors.New("literals out of range")
		}
		dst = append(dst, src[i:i+lit]...)
		i += lit
		if i >= len(src) {
			break // the last sequence has literals only
		}
		if i+2 > len(src) {
			return nil, errors.New("truncated offset")
		}
		offset := int(src[i]) | int(src[i+1])<<8
		i += 2
		if offset == 0 || offset > len(dst) {
			return nil, errors.New("bad match offset")
		}
		ml, err := readLen(int(token & 0x0f))
		if err != nil {
			return nil, err
		}
		ml += 4
		if len(dst)+ml > size {
			return nil, errors.New("match exceeds output")
		}
		start := len(dst) - offset
		for k := range ml { // byte by byte: matches may overlap
			dst = append(dst, dst[start+k])
		}
	}
	if len(dst) != size {
		return nil, fmt.Errorf("decoded %d bytes, want %d", len(dst), size)
	}
	return dst, nil
}
