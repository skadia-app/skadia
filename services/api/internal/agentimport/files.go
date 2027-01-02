package agentimport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The largest content of a file, which can come packed. A FIT file stores a point
// in far fewer bytes than the other formats.
const (
	MaxUnpacked    = 100 << 20
	MaxUnpackedFIT = 25 << 20
)

// maxContent is the largest content of a file, by format.
var maxContent = map[string]int{"gpx": MaxUnpacked, "tcx": MaxUnpacked, "fit": MaxUnpackedFIT, "pdf": model.MaxGearDocumentBytes}

// StoreFile keeps a FIT, GPX, TCX or PDF file for an access, which can then use it by
// its ID. The content decides about the format and the packing, and right whether
// the access may hand over files of a format. The error is
// importutil.ErrUnsupportedFormat, importdiag.ErrFileTooLarge,
// database.ErrAgentFilesFull, database.ErrImportAccessEnded or says nothing about
// the file.
func StoreFile(ctx context.Context, db *database.DB, userID, accessID string, right func(format string, size int) database.ImportRight, raw []byte) (*database.AgentFile, error) {
	if bytes.HasPrefix(raw, []byte{0x1f, 0x8b}) {
		content, err := importutil.DecompressGzip(raw, MaxUnpacked)
		if errors.Is(err, importdiag.ErrFileTooLarge) {
			return nil, err
		}
		if err != nil {
			return nil, importutil.ErrUnsupportedFormat
		}
		raw = content
	}
	file := database.AgentFile{Hash: fmt.Sprintf("%x", sha256.Sum256(raw)), Format: detectFormat(raw), Content: raw}
	switch {
	case len(raw) > MaxUnpacked:
		return nil, importdiag.ErrFileTooLarge
	case file.Format == "":
		return nil, importutil.ErrUnsupportedFormat
	case len(raw) > maxContent[file.Format]:
		return nil, importdiag.ErrFileTooLarge
	}
	var err error
	file.ID, err = db.StoreAgentFile(ctx, userID, accessID, right(file.Format, len(raw)), file)
	return &file, err
}
