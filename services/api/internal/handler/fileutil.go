package handler

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/storedfile"
)

// decompressGzip decompresses gzip data with bomb protection.
// maxDecompressed limits output size to prevent decompression bombs.
func decompressGzip(data []byte, maxDecompressed int64) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("gzip: open reader: %w", err)
	}
	defer r.Close()
	lr := &io.LimitedReader{R: r, N: maxDecompressed + 1}
	out, err := io.ReadAll(lr)
	if err != nil {
		return nil, fmt.Errorf("gzip: decompress: %w", err)
	}
	if lr.N == 0 {
		return nil, importdiag.ErrFileTooLarge
	}
	return out, nil
}

// maxUnpackedSize lets a packed file unpack to the size the import path accepts
// for a plain file, because XML tracks often shrink to less than a tenth. Larger
// contents are bound to ten times the packed size and ten times that limit.
// Nothing may exceed 500 MiB.
func maxUnpackedSize(packedSize, maxSize int64) int64 {
	const maxAbsolute = 500 << 20
	return min(max(maxSize, 10*min(packedSize, maxSize, maxAbsolute/10)), maxAbsolute)
}

// A download may already have been decoded by the HTTP transport. Prefer
// gzip magic over a track signature inside a gzip header.
func detectFormatAndDecompress(raw []byte, filename string, packed bool, maxSize int64) ([]byte, string, error) {
	if packed && (bytes.HasPrefix(raw, []byte{0x1f, 0x8b}) || importutil.DetectFormat(raw, "") == "") {
		var err error
		raw, err = decompressGzip(raw, maxUnpackedSize(int64(len(raw)), maxSize))
		if err != nil {
			return nil, "", fmt.Errorf("decompress .gz: %w", err)
		}
	}
	format := importutil.DetectFormat(raw, filename)
	if format == "" {
		return nil, "", fmt.Errorf("unsupported format")
	}
	return raw, format, nil
}

// sanitizeFilename turns a user-chosen name (route, segment, profile) into a
// download file name: quotes, path separators and line breaks become
// underscores. Unicode letters and digits (including umlauts like ä, ö, ü,
// ß) are preserved.
func sanitizeFilename(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '"' || r == '\\' || r == '/' || r == '\n' || r == '\r' {
			return '_'
		}
		return r
	}, name)
}

// attachmentDisposition returns the Content-Disposition value for a download
// named name, with the name sanitised and encoded by
// storedfile.ContentDisposition (RFC 5987 form for non-ASCII names).
func attachmentDisposition(name string) string {
	return storedfile.ContentDisposition("attachment", sanitizeFilename(name))
}
