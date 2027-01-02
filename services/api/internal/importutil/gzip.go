package importutil

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

// DecompressGzip decompresses gzip data with bomb protection.
// maxDecompressed limits output size to prevent decompression bombs.
func DecompressGzip(data []byte, maxDecompressed int64) ([]byte, error) {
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
