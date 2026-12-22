package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
)

func (h *Handler) writeImportArtifactObject(ctx context.Context, userID, jobID string, role gdprartifacts.ObjectRole, name, contentType string, expiresAt time.Time, data io.Reader) (gdprartifacts.ObjectRef, error) {
	writer, err := h.ArtifactStore.CreateWriter(ctx, gdprartifacts.ObjectSpec{
		Kind:        "import",
		UserID:      userID,
		JobID:       jobID,
		Role:        role,
		Name:        name,
		ContentType: contentType,
		ExpiresAt:   expiresAt,
	})
	if err != nil {
		return gdprartifacts.ObjectRef{}, err
	}
	if _, err := io.Copy(writer, data); err != nil {
		_ = writer.Abort(context.Background())
		return gdprartifacts.ObjectRef{}, err
	}
	ref, err := writer.Commit(ctx)
	if err != nil {
		_ = writer.Abort(context.Background())
	}
	return ref, err
}

func (h *Handler) loadImportUpload(ctx context.Context, jobID, userID string) ([]byte, importUploadMetadata, error) {
	var metadata []byte
	var status string
	err := h.DB.Pool.QueryRow(ctx, `
		SELECT status, metadata FROM background_jobs
		WHERE id = $1 AND user_id = $2 AND job_type = 'data_import'
		  AND (metadata #>> '{import_upload,expires_at}')::timestamptz > clock_timestamp()`,
		jobID, userID).Scan(&status, &metadata)
	if err != nil {
		return nil, importUploadMetadata{}, err
	}
	if status != "uploading" {
		return nil, importUploadMetadata{}, fmt.Errorf("job is not uploading")
	}
	var envelope struct {
		ImportUpload importUploadMetadata `json:"import_upload"`
	}
	if err := json.Unmarshal(metadata, &envelope); err != nil {
		return nil, importUploadMetadata{}, err
	}
	if envelope.ImportUpload.State == "" {
		return nil, importUploadMetadata{}, fmt.Errorf("import_upload missing")
	}
	return metadata, envelope.ImportUpload, nil
}

func (h *Handler) claimImportUploadPart(ctx context.Context, jobID, userID, partName string) ([]byte, importUploadMetadata, int, error) {
	tx, err := h.DB.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, importUploadMetadata{}, -1, err
	}
	defer tx.Rollback(ctx)
	var metadata []byte
	if err := tx.QueryRow(ctx, `
		SELECT metadata
		FROM background_jobs
		WHERE id = $1 AND user_id = $2 AND job_type = 'data_import' AND status = 'uploading'
		FOR UPDATE`, jobID, userID).Scan(&metadata); err != nil {
		return nil, importUploadMetadata{}, -1, err
	}
	var envelope struct {
		ImportUpload importUploadMetadata `json:"import_upload"`
	}
	if err := json.Unmarshal(metadata, &envelope); err != nil {
		return nil, importUploadMetadata{}, -1, err
	}
	upload := envelope.ImportUpload
	if upload.State == "" {
		return nil, importUploadMetadata{}, -1, fmt.Errorf("import_upload missing")
	}
	now := time.Now().UTC()
	if now.After(upload.ExpiresAt) {
		return nil, importUploadMetadata{}, -1, errImportUploadExpired
	}
	partIndex := -1
	for i := range upload.Parts {
		if upload.Parts[i].Name == partName {
			partIndex = i
			break
		}
	}
	if partIndex < 0 {
		return nil, importUploadMetadata{}, -1, fmt.Errorf("part not expected")
	}
	if upload.Parts[partIndex].Received {
		return nil, importUploadMetadata{}, -1, errImportPartAlreadyHandled
	}
	if upload.Parts[partIndex].Receiving && !isImportPartReceivingLeaseStale(upload.Parts[partIndex], now) {
		return nil, importUploadMetadata{}, -1, errImportPartInProgress
	}
	upload.Parts[partIndex].Receiving = true
	upload.Parts[partIndex].ReceivingStartedAt = &now
	updated, err := mergeImportUploadMetadata(metadata, upload, nil)
	if err != nil {
		return nil, importUploadMetadata{}, -1, err
	}
	if _, err := tx.Exec(ctx, `UPDATE background_jobs SET metadata = $2::jsonb, updated_at = NOW() WHERE id = $1`, jobID, updated); err != nil {
		return nil, importUploadMetadata{}, -1, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, importUploadMetadata{}, -1, err
	}
	return updated, upload, partIndex, nil
}

func (h *Handler) clearImportUploadPartReceiving(ctx context.Context, jobID, userID, partName string) error {
	tx, err := h.DB.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var metadata []byte
	if err := tx.QueryRow(ctx, `
		SELECT metadata
		FROM background_jobs
		WHERE id = $1 AND user_id = $2 AND job_type = 'data_import' AND status = 'uploading'
		FOR UPDATE`, jobID, userID).Scan(&metadata); err != nil {
		return err
	}
	var envelope struct {
		ImportUpload importUploadMetadata `json:"import_upload"`
	}
	if err := json.Unmarshal(metadata, &envelope); err != nil {
		return err
	}
	upload := envelope.ImportUpload
	for i := range upload.Parts {
		if upload.Parts[i].Name == partName && !upload.Parts[i].Received {
			upload.Parts[i].Receiving = false
			upload.Parts[i].ReceivingStartedAt = nil
			updated, err := mergeImportUploadMetadata(metadata, upload, nil)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE background_jobs SET metadata = $2::jsonb, updated_at = NOW() WHERE id = $1`, jobID, updated); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
	}
	return tx.Commit(ctx)
}

func (h *Handler) storeImportUploadMetadata(ctx context.Context, jobID string, existing []byte, upload importUploadMetadata, artifact *gdprartifacts.Artifact) error {
	updated, err := mergeImportUploadMetadata(existing, upload, artifact)
	if err != nil {
		return err
	}
	_, err = h.DB.Pool.Exec(ctx, `UPDATE background_jobs SET metadata = $2::jsonb, updated_at = NOW() WHERE id = $1`, jobID, updated)
	return err
}

func (h *Handler) markImportUploadPartReceived(ctx context.Context, jobID, userID, partName string, ref gdprartifacts.ObjectRef, receivedAt time.Time) error {
	tx, err := h.DB.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var metadata []byte
	var upload importUploadMetadata
	err = tx.QueryRow(ctx, `
		SELECT metadata
		FROM background_jobs
		WHERE id = $1 AND user_id = $2 AND job_type = 'data_import' AND status = 'uploading'
		FOR UPDATE`, jobID, userID).Scan(&metadata)
	if err != nil {
		return err
	}
	var envelope struct {
		ImportUpload importUploadMetadata `json:"import_upload"`
	}
	if err := json.Unmarshal(metadata, &envelope); err != nil {
		return err
	}
	upload = envelope.ImportUpload
	partIndex := -1
	for i := range upload.Parts {
		if upload.Parts[i].Name == partName {
			partIndex = i
			break
		}
	}
	if partIndex < 0 {
		return fmt.Errorf("part not expected")
	}
	if upload.Parts[partIndex].Received {
		return fmt.Errorf("part already received")
	}
	upload.Parts[partIndex].Received = true
	upload.Parts[partIndex].Receiving = false
	upload.Parts[partIndex].ReceivingStartedAt = nil
	upload.Parts[partIndex].Artifact = &ref
	upload.Parts[partIndex].SizeBytes = ref.SizeBytes
	upload.ReceivedBytes += ref.SizeBytes
	upload.LastPartReceivedAt = &receivedAt
	updated, err := mergeImportUploadMetadata(metadata, upload, nil)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE background_jobs SET metadata = $2::jsonb, updated_at = NOW() WHERE id = $1`, jobID, updated); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
