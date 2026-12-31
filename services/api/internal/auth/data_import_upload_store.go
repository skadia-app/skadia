package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"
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
		_ = writer.Abort(context.WithoutCancel(ctx))
		return gdprartifacts.ObjectRef{}, err
	}
	ref, err := writer.Commit(ctx)
	if err != nil {
		_ = writer.Abort(context.WithoutCancel(ctx))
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
	return decodeImportUpload(metadata)
}

func decodeImportUpload(metadata []byte) ([]byte, importUploadMetadata, error) {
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

// Check the manifest and all previously received parts under the same row
// lock that guards the receiving lease. A job must stay on a single store.
func (h *Handler) lockImportUpload(ctx context.Context, tx pgx.Tx, jobID, userID string) ([]byte, importUploadMetadata, error) {
	var metadata []byte
	var backend string
	if err := tx.QueryRow(ctx, `
		SELECT j.metadata, COALESCE(r.backend,'')
		FROM background_jobs j
		LEFT JOIN gdpr_artifact_reservations r ON r.job_id=j.id AND r.user_id::text=j.user_id
		WHERE j.id=$1 AND j.user_id=$2 AND j.job_type='data_import' AND j.status='uploading'
		FOR UPDATE OF j`, jobID, userID).Scan(&metadata, &backend); err != nil {
		return nil, importUploadMetadata{}, err
	}
	_, upload, err := decodeImportUpload(metadata)
	if err != nil {
		return nil, importUploadMetadata{}, err
	}
	if upload.Manifest == nil {
		return nil, importUploadMetadata{}, fmt.Errorf("incomplete import upload")
	}
	if !time.Now().Before(upload.ExpiresAt) {
		return nil, importUploadMetadata{}, errImportUploadExpired
	}
	if h.previousTransferBackend(backend) {
		return nil, importUploadMetadata{}, gdprartifacts.ErrPreviousStore
	}
	prefix := gdprartifacts.ArtifactPrefix{Kind: "import", UserID: userID, JobID: jobID}
	if err := gdprartifacts.CheckJobStore(ctx, h.ArtifactStore, prefix, artifactFromImportUpload(upload).Objects); err != nil {
		return nil, importUploadMetadata{}, err
	}
	return metadata, upload, nil
}

func (h *Handler) claimImportUploadPart(ctx context.Context, jobID, userID, partName string) ([]byte, importUploadMetadata, int, error) {
	tx, err := h.DB.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, importUploadMetadata{}, -1, err
	}
	defer tx.Rollback(ctx)
	metadata, upload, err := h.lockImportUpload(ctx, tx, jobID, userID)
	if err != nil {
		return nil, importUploadMetadata{}, -1, err
	}
	now := time.Now().UTC()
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
	upload.Parts[partIndex].ReceivingID = uuid.NewString()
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

// clearImportUploadPartReceiving lets the part be sent again. It leaves the
// claim of a request alone that has taken over the part, and also works when
// the client of ctx has left.
func (h *Handler) clearImportUploadPartReceiving(ctx context.Context, jobID, userID, partName, receivingID string) error {
	ctx, cancel := importUploadEndContext(ctx)
	defer cancel()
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
		if upload.Parts[i].Name == partName && !upload.Parts[i].Received && upload.Parts[i].ReceivingID == receivingID {
			upload.Parts[i].Receiving = false
			upload.Parts[i].ReceivingID = ""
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

func (h *Handler) markImportUploadPartReceived(ctx context.Context, jobID, userID, partName, receivingID string, ref gdprartifacts.ObjectRef, receivedAt time.Time) error {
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
	if upload.Parts[partIndex].ReceivingID != receivingID {
		return errImportUploadExpired
	}
	upload.Parts[partIndex].Received = true
	upload.Parts[partIndex].Receiving = false
	upload.Parts[partIndex].ReceivingID = ""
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
