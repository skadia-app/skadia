package handler

import (
	"bytes"
	"context"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// uploadedDocument is a stored gear document with what its evaluation needs.
type uploadedDocument struct {
	*model.GearDocument
	// evaluate says that the caller has to start the evaluation once it has
	// recorded that one is coming.
	evaluate bool
	file     shadowfs.FileRecord
	text     *string
}

// storeUploadedDocument stores the document of an uploaded file and, if process
// is set, the text of a PDF. It alone decides whether the document service
// evaluates the PDF, which never happens to a receipt that a program recorded.
// On an error the file is left to the caller.
func (h *Handler) storeUploadedDocument(ctx context.Context, doc *model.GearDocument, file shadowfs.FileRecord, data []byte, process bool) (*uploadedDocument, error) {
	process = process && doc.ContentType == "application/pdf"
	out := &uploadedDocument{file: file, evaluate: process && h.DocumentUploadedPublisher != nil &&
		h.featureNotAvailableReasonWithContext(ctx, capabilities.KeyDocumentML) == ""}
	doc.ProcessingStatus = "idle"
	if out.evaluate {
		doc.ProcessingStatus = "pending"
	}
	if file.ID != "" {
		doc.FileID = &file.ID
	}
	var err error
	if out.evaluate {
		out.GearDocument, out.evaluate, err = h.DB.InsertEvaluatedDocument(ctx, doc)
	} else {
		out.GearDocument, err = h.DB.InsertGearDocument(ctx, doc)
	}
	if err != nil {
		return nil, err
	}
	if process {
		h.storeDocumentText(ctx, out, data)
	}
	return out, nil
}

// storeDocumentText adds the text that can be read without the document
// service. A document without it is complete.
func (h *Handler) storeDocumentText(ctx context.Context, doc *uploadedDocument, data []byte) {
	text := extractPDFText(ctx, data)
	if text == "" {
		return
	}
	doc.text = &text
	store := h.DB.UpdateGearDocumentText
	if doc.evaluate {
		store = h.DB.UpdateGearDocumentExtractedText
	}
	if err := store(ctx, doc.UserID, doc.ID, text); err != nil {
		slog.Warn("store text of document failed", "doc_id", doc.ID, "reason", importdiag.LogReason(err))
		return
	}
	doc.ExtractedText = &text
	if !doc.evaluate {
		doc.ProcessingStatus = "processed"
	}
}

// startDocumentEvaluation hands a stored document to the document service.
func (h *Handler) startDocumentEvaluation(ctx context.Context, doc *uploadedDocument) error {
	err := h.DocumentUploadedPublisher.PublishDocumentUploaded(event.DocumentUploadedEvent{
		DocID:          doc.ID,
		GearID:         doc.GearID,
		ComponentID:    doc.ComponentID,
		UserID:         doc.UserID,
		ContentType:    doc.ContentType,
		IsTextPDF:      doc.text != nil,
		ExtractedText:  doc.text,
		FileID:         doc.file.ID,
		FileType:       doc.file.FileType,
		StorageBackend: doc.file.StorageBackend,
		StoragePath:    doc.file.StoragePath,
		SizeBytes:      doc.file.SizeBytes,
	})
	if err == nil {
		return nil
	}
	slog.Warn("start evaluation of document failed", "doc_id", doc.ID, "reason", importdiag.LogReason(err))
	if statusErr := h.DB.UpdateGearDocumentProcessingStatus(ctx, doc.UserID, doc.ID, "failed"); statusErr != nil {
		slog.Warn("mark failed evaluation of document failed", "doc_id", doc.ID, "reason", importdiag.LogReason(statusErr))
	} else {
		doc.ProcessingStatus = "failed"
	}
	return err
}

// KeepReceipt stores the PDF of a receipt that a program handed over, as an
// uploaded document. discard removes it unless a document refers to it by then.
func (h *Handler) KeepReceipt(ctx context.Context, userID, name, hash string, content []byte) (fileID string, discard func(), err error) {
	if h.ShadowFS == nil {
		return "", nil, agent.ErrFunctionUnavailable
	}
	file, err := h.ShadowFS.Put(ctx, shadowfs.FileEntry{UserID: userID, FileType: "document", ContentType: "application/pdf", FileName: name,
		SizeBytes: int64(len(content)), FileHash: hash, Tags: map[string]string{"doc_type": "receipt"}}, bytes.NewReader(content))
	if err != nil {
		return "", nil, err
	}
	return file.ID, func() { h.discardUploadedFile(ctx, userID, file.ID) }, nil
}
