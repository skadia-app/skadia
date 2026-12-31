package auth

import (
	"context"
	"io"
	"log/slog"
	"strconv"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

// importUploadRenewEvery is how often a running upload says that it is still
// alive. The maintenance gives up an upload after 30 minutes without a sign,
// and importPartReceivingLeaseTTL lets another request take over its part.
// A variable for tests.
var importUploadRenewEvery = 5 * time.Minute

// renewingReader calls renew while data keeps coming in, and ends with its error.
type renewingReader struct {
	io.Reader
	renew func() error
	last  time.Time
}

func (r *renewingReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 && time.Since(r.last) >= importUploadRenewEvery {
		if err := r.renew(); err != nil {
			return n, err
		}
		r.last = time.Now()
	}
	return n, err
}

// renewImportUpload returns src so that reading it keeps the upload of the job
// alive. Reading ends with errImportUploadExpired if the job no longer waits
// for the upload.
func (h *Handler) renewImportUpload(ctx context.Context, src io.Reader, jobID, userID string) io.Reader {
	return h.renewUpload(ctx, src, jobID, `
		UPDATE background_jobs SET updated_at = NOW()
		WHERE id = $1 AND user_id = $2 AND job_type = 'data_import' AND status = 'uploading'`, jobID, userID)
}

// renewImportUploadPart is renewImportUpload for one part of a multipart
// upload. The parts of a job keep their order. Reading also ends if another
// request has taken over the part.
func (h *Handler) renewImportUploadPart(ctx context.Context, src io.Reader, jobID, userID string, partIndex int, receivingID string) io.Reader {
	return h.renewUpload(ctx, src, jobID, `
		UPDATE background_jobs
		SET updated_at = NOW(),
		    metadata = jsonb_set(metadata, ARRAY['import_upload', 'parts', $3::text, 'receiving_started_at'], to_jsonb(NOW()))
		WHERE id = $1 AND user_id = $2 AND job_type = 'data_import' AND status = 'uploading'
		  AND metadata #>> ARRAY['import_upload', 'parts', $3::text, 'receiving_id'] = $4`,
		jobID, userID, strconv.Itoa(partIndex), receivingID)
}

func (h *Handler) renewUpload(ctx context.Context, src io.Reader, jobID, query string, args ...any) io.Reader {
	return &renewingReader{Reader: src, last: time.Now(), renew: func() error {
		tag, err := h.DB.Pool.Exec(ctx, query, args...)
		if err != nil {
			// The next renewal is still in time.
			slog.Warn("data import: renew upload failed", "job_id", jobID, "reason", importdiag.LogReason(err))
			return nil
		}
		if tag.RowsAffected() == 0 {
			return errImportUploadExpired
		}
		return nil
	}}
}
