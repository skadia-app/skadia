package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

const gearDocSelectCols = `id, user_id, gear_id, component_id, service_event_id, doc_type, title, original_filename, content_type, file_size_bytes, file_hash, file_id, document_date::text, document_amount::double precision, document_currency, extracted_text, extracted_data, processing_status, created_at`

func scanGearDocument(row pgx.Row) (*model.GearDocument, error) {
	doc, err := scanOptionalRow(row, scanGearDocumentRow)
	if err != nil {
		return nil, fmt.Errorf("scan gear document: %w", err)
	}
	return doc, nil
}

func scanGearDocumentRow(d *model.GearDocument, row pgx.Row) error {
	return row.Scan(
		&d.ID, &d.UserID, &d.GearID, &d.ComponentID, &d.ServiceEventID,
		&d.DocType, &d.Title, &d.OriginalFilename, &d.ContentType, &d.FileSizeBytes,
		&d.FileHash, &d.FileID, &d.DocumentDate, &d.DocumentAmount, &d.DocumentCurrency,
		&d.ExtractedText, &d.ExtractedData, &d.ProcessingStatus, &d.CreatedAt,
	)
}

func (db *DB) GearDocumentExistsByHash(ctx context.Context, userID, hash string) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM gear_documents WHERE user_id = $1 AND file_hash = $2)`,
		userID, hash,
	).Scan(&exists)
	return exists, err
}

func (db *DB) GearDocumentExistsByHashAndGear(ctx context.Context, userID, hash, gearID string) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM gear_documents WHERE user_id = $1 AND file_hash = $2 AND gear_id = $3)`,
		userID, hash, gearID,
	).Scan(&exists)
	return exists, err
}

func (db *DB) GearDocumentExistsByHashAndComponent(ctx context.Context, userID, hash, componentID string) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM gear_documents WHERE user_id = $1 AND file_hash = $2 AND component_id = $3)`,
		userID, hash, componentID,
	).Scan(&exists)
	return exists, err
}

func (db *DB) InsertGearDocument(ctx context.Context, doc *model.GearDocument) (*model.GearDocument, error) {
	processingStatus := doc.ProcessingStatus
	if processingStatus == "" {
		processingStatus = "idle"
	}
	return scanGearDocument(db.Pool.QueryRow(ctx, `
		INSERT INTO gear_documents (user_id, gear_id, component_id, service_event_id, doc_type, title, original_filename, content_type, file_size_bytes, file_hash, file_id, document_date, document_amount, document_currency, processing_status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::date, $13, COALESCE($14, 'EUR'), $15)
		RETURNING `+gearDocSelectCols,
		doc.UserID, doc.GearID, doc.ComponentID, doc.ServiceEventID, doc.DocType, doc.Title, doc.OriginalFilename, doc.ContentType, doc.FileSizeBytes, doc.FileHash, doc.FileID, doc.DocumentDate, doc.DocumentAmount, doc.DocumentCurrency, processingStatus,
	))
}

func (db *DB) ListGearDocuments(ctx context.Context, gearID string) ([]model.GearDocument, error) {
	rows, err := db.Pool.Query(ctx, `SELECT `+gearDocSelectCols+` FROM gear_documents WHERE gear_id = $1 ORDER BY created_at DESC`, gearID)
	if err != nil {
		return nil, fmt.Errorf("list gear documents: %w", err)
	}
	return scanList(rows, scanGearDocumentRow, "gear document", "gear documents")
}

func (db *DB) ListComponentDocuments(ctx context.Context, componentID string) ([]model.GearDocument, error) {
	rows, err := db.Pool.Query(ctx, `SELECT `+gearDocSelectCols+` FROM gear_documents WHERE component_id = $1 ORDER BY created_at DESC`, componentID)
	if err != nil {
		return nil, fmt.Errorf("list component documents: %w", err)
	}
	return scanList(rows, scanGearDocumentRow, "component document", "component documents")
}

func (db *DB) GetGearDocument(ctx context.Context, docID string) (*model.GearDocument, error) {
	return scanGearDocument(db.Pool.QueryRow(ctx, `SELECT `+gearDocSelectCols+` FROM gear_documents WHERE id = $1`, docID))
}

// DeleteGearDocument deletes a gear document and returns its file_id for cleanup.
func (db *DB) DeleteGearDocument(ctx context.Context, docID, userID string) (fileID string, err error) {
	var fID *string
	err = db.Pool.QueryRow(ctx,
		`DELETE FROM gear_documents WHERE id = $1 AND user_id = $2 RETURNING file_id::text`,
		docID, userID,
	).Scan(&fID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("delete gear document: %w", err)
	}
	if fID != nil {
		return *fID, nil
	}
	return "", nil
}

// UpdateGearDocumentFileID sets the file_id (ShadowFS registry ID) on a gear document.
func (db *DB) UpdateGearDocumentFileID(ctx context.Context, docID, fileID string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE gear_documents SET file_id = $1 WHERE id = $2`,
		fileID, docID)
	return err
}

// ListGearDocumentFileIDsByGearID returns all (docID, fileID) pairs for documents
// belonging to a gear item (directly or via its components).
// Used by DeleteGear to clean up file storage.
func (db *DB) ListGearDocumentFileIDsByGearID(ctx context.Context, gearID string) ([]struct {
	DocID  string
	FileID string
}, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT id, COALESCE(file_id::text, '')
		FROM gear_documents
		WHERE gear_id = $1
		   OR component_id IN (SELECT id FROM gear_components WHERE gear_id = $1)
	`, gearID)
	if err != nil {
		return nil, fmt.Errorf("list gear document file ids: %w", err)
	}
	defer rows.Close()

	var results []struct {
		DocID  string
		FileID string
	}
	for rows.Next() {
		var e struct {
			DocID  string
			FileID string
		}
		if err := rows.Scan(&e.DocID, &e.FileID); err != nil {
			return nil, fmt.Errorf("scan gear document file id: %w", err)
		}
		results = append(results, e)
	}
	return results, rows.Err()
}

// ListGearDocumentFileIDsByServiceEventID returns the file_id for all documents
// linked to a service event. Used by DeleteServiceEvent to clean up files before DB delete.
func (db *DB) ListGearDocumentFileIDsByServiceEventID(ctx context.Context, eventID string) ([]struct {
	FileID string
}, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT COALESCE(file_id::text, '')
		FROM gear_documents
		WHERE service_event_id = $1
	`, eventID)
	if err != nil {
		return nil, fmt.Errorf("list service event document file ids: %w", err)
	}
	defer rows.Close()

	var results []struct {
		FileID string
	}
	for rows.Next() {
		var e struct {
			FileID string
		}
		if err := rows.Scan(&e.FileID); err != nil {
			return nil, fmt.Errorf("scan service event document file id: %w", err)
		}
		results = append(results, e)
	}
	return results, rows.Err()
}

func (db *DB) GetGearDocumentsByGearIDs(ctx context.Context, gearIDs []string) (map[string]string, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT DISTINCT ON (gear_id) gear_id, id
		FROM gear_documents
		WHERE gear_id = ANY($1) AND doc_type = 'photo' AND content_type LIKE 'image/%'
		ORDER BY gear_id, created_at ASC`, gearIDs)
	if err != nil {
		return nil, fmt.Errorf("get gear preview docs: %w", err)
	}
	defer rows.Close()
	result := make(map[string]string)
	for rows.Next() {
		var gearID, docID string
		if err := rows.Scan(&gearID, &docID); err != nil {
			return nil, fmt.Errorf("scan gear preview doc: %w", err)
		}
		result[gearID] = docID
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get gear preview docs: %w", err)
	}
	return result, nil
}

// UpdateGearDocumentText updates the extracted_text field of a gear document.
func (db *DB) UpdateGearDocumentText(ctx context.Context, userID, docID, text string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE gear_documents SET extracted_text = $1, processing_status = 'processed' WHERE id = $2 AND user_id = $3`,
		text, docID, userID,
	)
	return err
}

// UpdateGearDocumentExtractedText stores extracted text without changing the async processing state.
func (db *DB) UpdateGearDocumentExtractedText(ctx context.Context, userID, docID, text string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE gear_documents SET extracted_text = $1 WHERE id = $2 AND user_id = $3`,
		text, docID, userID,
	)
	return err
}

func (db *DB) UpdateGearDocumentProcessingStatus(ctx context.Context, userID, docID, status string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE gear_documents SET processing_status = $1 WHERE id = $2 AND user_id = $3`,
		status, docID, userID,
	)
	return err
}

// VerifyGearDocumentOwnership returns nil if the gear document belongs to the user.
func (db *DB) VerifyGearDocumentOwnership(ctx context.Context, docID, userID string) error {
	var id string
	return db.Pool.QueryRow(ctx,
		`SELECT id FROM gear_documents WHERE id = $1 AND user_id = $2`, docID, userID,
	).Scan(&id)
}
