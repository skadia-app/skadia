package dataimport

import (
	"context"
	"io"
	"log/slog"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/storedfile"
)

// documentSniffLen is the number of leading bytes the content type is
// detected from (http.DetectContentType reads at most 512).
const documentSniffLen = 512

// normalizeImportedGearDocumentType sets content_type of a prepared
// gear_documents row the way a document upload would: the bytes of the
// imported file decide when they are a PDF or an image, and a type the
// upload does not accept becomes application/octet-stream. Rows are kept
// rather than skipped, so a document whose recorded type is unexpected
// still arrives with its metadata and file and is offered as a download.
// row["file_id"] must already hold the new file ID.
func (e *Engine) normalizeImportedGearDocumentType(ctx context.Context, userID string, row map[string]any) {
	recorded, _ := stringVal(row["content_type"])
	fileID, _ := stringVal(row["file_id"])
	head := e.importedFileHead(ctx, userID, fileID)
	ct := storedfile.DocumentContentType(recorded, head)
	if ct != recorded {
		slog.InfoContext(ctx, "dataimport: gear document content type normalised",
			"recorded", recorded, "stored", ct, "has_file", head != nil)
	}
	row["content_type"] = ct
}

// importedFileHead returns the leading bytes of an imported file, or nil
// when there is no file or it cannot be read.
func (e *Engine) importedFileHead(ctx context.Context, userID, fileID string) []byte {
	if fileID == "" || e.ShadowFS == nil {
		return nil
	}
	rc, err := e.ShadowFS.Get(ctx, userID, fileID)
	if err != nil {
		slog.WarnContext(ctx, "dataimport: read imported gear document failed", "file_id", fileID, "error", err)
		return nil
	}
	defer rc.Close()
	head, err := io.ReadAll(io.LimitReader(rc, documentSniffLen))
	if err != nil || len(head) == 0 {
		return nil
	}
	return head
}

// clearImportedDocumentAmount removes the amount "NaN", which uploads of
// earlier versions stored and the database now rejects. The document is kept
// without it.
func clearImportedDocumentAmount(row map[string]any) bool {
	amount, ok := stringVal(row["document_amount"])
	if !ok || !strings.EqualFold(amount, "NaN") {
		return false
	}
	row["document_amount"] = nil
	return true
}
