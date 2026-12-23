package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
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

// GearDocumentByHashAndGear returns the document of a piece of equipment with
// this file content, or nil.
func (db *DB) GearDocumentByHashAndGear(ctx context.Context, userID, hash, gearID string) (*model.GearDocument, error) {
	return scanGearDocument(db.Pool.QueryRow(ctx,
		`SELECT `+gearDocSelectCols+` FROM gear_documents WHERE user_id = $1 AND file_hash = $2 AND gear_id = $3 ORDER BY created_at, id LIMIT 1`,
		userID, hash, gearID))
}

// GearDocumentByHashAndComponent returns the document of a part with this file
// content, or nil.
func (db *DB) GearDocumentByHashAndComponent(ctx context.Context, userID, hash, componentID string) (*model.GearDocument, error) {
	return scanGearDocument(db.Pool.QueryRow(ctx,
		`SELECT `+gearDocSelectCols+` FROM gear_documents WHERE user_id = $1 AND file_hash = $2 AND component_id = $3 ORDER BY created_at, id LIMIT 1`,
		userID, hash, componentID))
}

// InsertGearDocument stores a document. An amount without a currency takes the
// currency set for the account; without one it stays unknown. The equipment,
// part or service entry it belongs to must be one the account still uses.
func (db *DB) InsertGearDocument(ctx context.Context, doc *model.GearDocument) (*model.GearDocument, error) {
	processingStatus := doc.ProcessingStatus
	if processingStatus == "" {
		processingStatus = "idle"
	}
	// Lock the subject in the same statement as the insert. A merge or
	// conversion that committed after the upload started must not leave a new
	// link behind.
	created, err := scanGearDocument(db.Pool.QueryRow(ctx, `
		INSERT INTO gear_documents (user_id, gear_id, component_id, service_event_id, doc_type, title, original_filename, content_type, file_size_bytes, file_hash, file_id, document_date, document_amount, document_currency, processing_status)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::date, $13,
		       COALESCE($14, (SELECT currency FROM users WHERE id = $1 AND $13::numeric IS NOT NULL)), $15
		WHERE ($2::uuid IS NULL OR EXISTS (
			SELECT FROM gear WHERE user_id=$1 AND id=$2 AND `+workshop.NotConvertedSQL+` FOR SHARE
		)) AND ($3::uuid IS NULL OR EXISTS (
			SELECT FROM gear_components WHERE user_id=$1 AND id=$3 AND `+workshop.NotConvertedSQL+` FOR SHARE
		)) AND ($4::uuid IS NULL OR EXISTS (
			SELECT FROM gear_service_events e JOIN gear_components c ON c.id=e.component_id
			WHERE c.user_id=$1 AND e.id=$4 AND c.`+workshop.NotConvertedSQL+` FOR SHARE
		))
		RETURNING `+gearDocSelectCols,
		doc.UserID, doc.GearID, doc.ComponentID, doc.ServiceEventID, doc.DocType, doc.Title, doc.OriginalFilename, doc.ContentType, doc.FileSizeBytes, doc.FileHash, doc.FileID, doc.DocumentDate, doc.DocumentAmount, doc.DocumentCurrency, processingStatus,
	))
	if err != nil || created != nil {
		return created, err
	}
	switch {
	case doc.ServiceEventID != nil:
		return nil, ErrServiceEventNotFound
	case doc.ComponentID != nil:
		return nil, ErrComponentNotFound
	}
	return nil, ErrGearNotFound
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
// The account lock orders the deletion against the publication of new links
// and the takeover. A receipt the journal refers to may be deleted: its
// bookings keep their amounts and the cost view marks the receipt as deleted.
func (db *DB) DeleteGearDocument(ctx context.Context, docID, userID string) (fileID string, err error) {
	var fID *string
	err = db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		if err := lockWorkshop(ctx, tx, userID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `DELETE FROM gear_documents WHERE id = $1 AND user_id = $2 RETURNING file_id::text`, docID, userID).Scan(&fID)
	})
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

// deleteSubjectPhotos deletes the photos that match where ($2 is the
// subject ID) and returns their files as cleanup candidates.
func deleteSubjectPhotos(ctx context.Context, tx pgx.Tx, userID, where, subjectID string) ([]string, error) {
	var files []string
	err := tx.QueryRow(ctx, `WITH photos AS (
 DELETE FROM gear_documents WHERE user_id=$1 AND doc_type='photo' AND `+where+` RETURNING file_id)
 SELECT coalesce(array_agg(file_id::text) FILTER (WHERE file_id IS NOT NULL), '{}') FROM photos`, userID, subjectID).Scan(&files)
	if err != nil {
		return nil, fmt.Errorf("delete photos: %w", err)
	}
	return files, nil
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
