package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

type documentProcessedMessage struct {
	DocID          string `json:"doc_id"`
	UserID         string `json:"user_id"`
	FileID         string `json:"file_id"`
	Success        bool   `json:"success"`
	MarkdownStatus string `json:"markdown_status"`
}

func (h *Handler) HandleDocumentProcessedMessage(ctx context.Context, data []byte) error {
	var msg documentProcessedMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		return fmt.Errorf("decode document processed message: %w", err)
	}
	if sw := h.DB.Accounts; sw.Enabled() {
		if _, err := uuid.Parse(msg.DocID); err != nil {
			return sw.WorkConflict()
		}
		var owner, file string
		var same bool
		err := h.DB.Pool.QueryRow(dbaccount.System(ctx, dbaccount.Jobs), "SELECT * FROM public.skadia_document_source($1)", msg.DocID).Scan(&owner, &file, &same)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil && (!same || msg.FileID != file) {
			return sw.WorkConflict()
		}
		ctx, err = (dbaccount.WorkOrigin{Source: dbaccount.StoredObject}).Bind(ctx, sw, owner, msg.UserID)
		if err != nil {
			return err
		}
	}
	return h.DB.CompleteDocumentImportLog(ctx, msg.UserID, msg.DocID, msg.FileID, msg.Success, msg.MarkdownStatus)
}
