package auth

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

const dataExportMaxStartsPer24h = 3

// DataExport handles POST /auth/data-export — starts a background GDPR export job.
func (h *Handler) DataExport(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	ctx := r.Context()

	user, err := h.DB.GetUserByID(ctx, userID)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusForbidden, map[string]string{"error": "account_inactive"})
		return
	}
	if user.DeletedAt != nil {
		httputil.WriteJSONNoCache(w, http.StatusForbidden, map[string]string{"error": "account_inactive"})
		return
	}
	if !user.IsActive {
		errCode := "account_inactive"
		if user.PendingApproval {
			errCode = "account_pending_approval"
		}
		httputil.WriteJSONNoCache(w, http.StatusForbidden, map[string]string{"error": errCode})
		return
	}

	var recentStarts int
	if err := h.DB.Pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM background_jobs
		 WHERE user_id = $1 AND job_type = 'gdpr_export'
		 AND started_at > NOW() - INTERVAL '24 hours'`,
		userID).Scan(&recentStarts); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	if recentStarts >= dataExportMaxStartsPer24h {
		httputil.WriteJSONNoCache(w, http.StatusTooManyRequests, map[string]string{"error": "export_daily_limit"})
		return
	}

	jobID := uuid.New().String()
	expiresAt := time.Now().UTC().Add(dataExportDownloadTTL)
	reservedBytes := h.estimateGDPRExportReservationBytes(ctx, userID)
	tx, err := h.DB.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		slog.Error("gdpr export: begin admission tx failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	defer tx.Rollback(ctx)
	if err := lockGDPRTransferAdmission(ctx, tx); err != nil {
		slog.Error("gdpr export: admission lock failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	var userRunning bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS(
			SELECT 1 FROM background_jobs
			WHERE user_id = $1
			  AND job_type IN ('gdpr_export', 'data_import')
			  AND status IN ('uploading', 'queued', 'running'))`,
		userID).Scan(&userRunning); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	if userRunning {
		httputil.WriteJSONNoCache(w, http.StatusTooManyRequests, map[string]string{"error": "export_already_running"})
		return
	}
	var serverCount int
	if err := tx.QueryRow(ctx,
		`SELECT COUNT(*) FROM background_jobs WHERE job_type = 'gdpr_export' AND status IN ('queued','running')`,
	).Scan(&serverCount); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	if serverCount >= 3 {
		httputil.WriteJSONNoCache(w, http.StatusTooManyRequests, map[string]string{"error": "server_busy"})
		return
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at)
		VALUES ($1, 'gdpr_export', $2, 'queued', NOW(), NOW())
		RETURNING true`, jobID, userID).Scan(new(bool))
	if errors.Is(err, pgx.ErrNoRows) {
		httputil.WriteJSONNoCache(w, http.StatusTooManyRequests, map[string]string{"error": "export_already_running"})
		return
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		httputil.WriteJSONNoCache(w, http.StatusTooManyRequests, map[string]string{"error": "export_already_running"})
		return
	}
	if err != nil {
		slog.Error("gdpr export: insert job failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	if err := h.reserveGDPRArtifactCapacityTx(ctx, tx, gdprArtifactCapacityRequest{
		JobID:         jobID,
		UserID:        userID,
		Backend:       h.gdprArtifactBackendName(),
		Kind:          "export",
		ReservedBytes: reservedBytes,
		ExpiresAt:     expiresAt,
	}); err != nil {
		if isArtifactCapacityError(err) {
			httputil.WriteJSONNoCache(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "artifact_quota_exceeded"})
			return
		}
		slog.Error("gdpr export: reserve artifact capacity failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	if err := tx.Commit(ctx); err != nil {
		slog.Error("gdpr export: commit admission tx failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}

	go h.runExportJob(h.shutdownCtx, jobID, userID)

	go h.DB.LogAuthEvent(h.shutdownCtx, userID, "data_export_requested",
		middleware.ClientIP(r), r.UserAgent(), nil)

	httputil.WriteJSONNoCache(w, http.StatusAccepted, map[string]any{
		"job_id": jobID,
		"status": "queued",
	})
}
