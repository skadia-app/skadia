package auth

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/storedfile"
)

// isValidExportPath validates that a file path from DB metadata points to
// a legitimate export temp file. Defense-in-depth against DB manipulation.
func isValidExportPath(path string) bool {
	cleaned := filepath.Clean(path)
	return strings.HasPrefix(cleaned, os.TempDir()) && strings.Contains(filepath.Base(cleaned), "skadia-export-")
}

const dataExportDownloadTTL = 24 * time.Hour
const dataExportMaxStartsPer24h = 3
const dataExportDownloadSessionCookie = "skadia_gdpr_download"
const dataExportDownloadSessionTTL = time.Minute

func dataExportExpiresAt(updatedAt time.Time) time.Time {
	return updatedAt.Add(dataExportDownloadTTL)
}

func dataExportDownloadExpired(now, updatedAt time.Time) bool {
	return !now.Before(dataExportExpiresAt(updatedAt))
}

func clearDataExportFilePath(ctx context.Context, pool *pgxpool.Pool, jobID string) {
	if _, err := pool.Exec(ctx,
		`UPDATE background_jobs SET metadata = metadata - 'file_path' WHERE id = $1`, jobID); err != nil {
		slog.Warn("gdpr export cleanup: clear file_path failed", "job_id", jobID, "error", err)
	}
}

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

// DataExportLatest handles GET /auth/data-export/latest — returns the latest export job for the current user.
func (h *Handler) DataExportLatest(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())

	var jobID, status, startedAt string
	var updatedAt time.Time
	var errText *string
	var metadata []byte

	err := h.DB.Pool.QueryRow(r.Context(),
		`SELECT id::text, status, started_at::text, COALESCE(updated_at, started_at), error, COALESCE(metadata, '{}'::jsonb)
		 FROM background_jobs
		 WHERE user_id = $1 AND job_type = 'gdpr_export'
		   AND (
		     status IN ('queued', 'running')
		     OR COALESCE(updated_at, started_at) > NOW() - INTERVAL '25 hours'
		   )
		 ORDER BY started_at DESC
		 LIMIT 1`,
		userID).Scan(&jobID, &status, &startedAt, &updatedAt, &errText, &metadata)
	if errors.Is(err, pgx.ErrNoRows) {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	if err != nil {
		slog.Error("gdpr export latest: query failed", "error", err)
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}

	metadata, unavailableReason := h.reconcileExportArtifactForStatus(r.Context(), jobID, userID, metadata)
	resp := buildDataExportStatusResponse(jobID, status, updatedAt, errText, metadata, time.Now())
	if unavailableReason == "artifact_backend_unavailable" {
		stripDataExportDownloadSessionFields(resp)
		resp["unavailable_reason"] = unavailableReason
	}
	resp["started_at"] = startedAt
	httputil.WriteJSONNoCache(w, http.StatusOK, resp)
}

// executeExportJobOnce performs the export in a single REPEATABLE READ transaction.
//
// Architecture:
//   - Schema introspection runs PRE-TX via the connection pool (information_schema
//     reads do not need snapshot consistency, and a per-table data-query failure
//     inside the TX must NOT poison subsequent introspection reads — that's the
//     SQLSTATE 25P02 cascade we hit before).
//   - All data queries run inside one REPEATABLE READ ReadOnly TX so the export
//     is a consistent snapshot of the user's data.
//   - Per-table errors are collected; an export with any errors is marked as
//     `failed` (not `completed`), the partial ZIP is kept on disk for debug
//     download, and `background_jobs.metadata.export_errors` lists the failures.
func (h *Handler) executeExportJobOnce(ctx context.Context, jobID, userID string) (retErr error) {
	// 1. Build the static table list (no DB).
	specs := gdprExportTables()
	healthTables := database.AllHealthTables()
	allNames := gdprAllTableNames(specs, healthTables)

	// 2a. Read schema migration version BEFORE introspection. This is the
	//     baseline we will compare against inside the TX (regression case defense).
	//     On error we use 0 — a mismatch will then always trigger on any non-zero
	//     in-TX version, which is the conservative/safe direction.
	preIntrospectMigration, err := migrate.ReadSchemaVersion(ctx, h.DB.Pool)
	if err != nil {
		slog.Warn("gdpr export: could not read pre-introspect schema version, defaulting to 0", "error", err)
		preIntrospectMigration = 0
	}

	// 2b. Pre-TX column introspection via the pool. Failures here mean a table
	//     was renamed/dropped without the export code being updated; they are
	//     surfaced via the export_errors list, not by aborting the whole job.
	colCache, introspectErrs := introspectAllTables(ctx, h.DB.Pool, allNames)

	// 3. Open REPEATABLE READ read-only TX for a consistent data snapshot.
	tx, err := h.DB.Pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, "SELECT set_config('app.current_user_id', $1, true)", userID); err != nil {
		return fmt.Errorf("set export rls context: %w", err)
	}

	// 4. Read schema version from the TX snapshot so it matches the exported data.
	schemaMigration, err := migrate.ReadSchemaVersion(ctx, tx)
	if err != nil {
		return fmt.Errorf("read schema_migrations: %w", err)
	}

	// Defense-in-depth: if a schema migration ran between step 2a and now,
	// the column cache built in step 2b may be stale — data queries inside the
	// TX could fail with "column X does not exist". Abort conservatively so the
	// caller gets a clean error rather than a silently-broken export.
	// TODO: executeExportJob's serialization-failure retry loop could be extended
	// to also retry on this migration-race error class; left out of scope for now.
	if schemaMigration != preIntrospectMigration {
		return fmt.Errorf("schema migration ran during introspection (pre=%d, in_tx=%d) — please retry", preIntrospectMigration, schemaMigration)
	}
	schemaMigrationInt := int(schemaMigration)

	if h.shouldUseMultipartExport(ctx, userID) {
		return h.executeMultipartExportJobOnce(ctx, jobID, userID, tx, schemaMigrationInt, colCache, specs, healthTables, introspectErrs)
	}

	// 5. Create artifact-backed ZIP writer.
	if h.ArtifactStore == nil {
		return fmt.Errorf("artifact_store_unconfigured")
	}
	expiresAt := time.Now().UTC().Add(dataExportDownloadTTL)
	artifactWriter, err := h.ArtifactStore.CreateWriter(ctx, gdprartifacts.ObjectSpec{
		Kind:        "export",
		UserID:      userID,
		JobID:       jobID,
		Role:        gdprartifacts.RoleSingleZIP,
		Name:        fmt.Sprintf("skadia-export-%s.zip", time.Now().Format("2006-01-02")),
		ContentType: "application/zip",
		ExpiresAt:   expiresAt,
	})
	if err != nil {
		return fmt.Errorf("create artifact writer: %w", err)
	}
	artifactCommitted := false
	keepArtifacts := false
	storageWritten := false
	defer func() {
		if !keepArtifacts && storageWritten && h.ArtifactStore != nil {
			if cleanupErr := h.cleanupUnpublishedExportArtifacts(context.Background(), userID, jobID); cleanupErr != nil {
				retErr = wrapUnpublishedExportCleanupError(retErr, cleanupErr)
			}
		}
	}()
	defer func() {
		if !artifactCommitted {
			if abortErr := artifactWriter.Abort(ctx); abortErr != nil {
				storageWritten = true
			}
		}
	}()

	zw := zip.NewWriter(artifactWriter)

	// 6. Export all tables via the TX.
	entityCounts, exportErrs := h.exportAllTables(ctx, zw, tx, userID, colCache, specs, healthTables)

	// 7. Commit TX (release snapshot). Data writes are done; remaining steps
	//    only touch the ZIP and the (immutable) ShadowFS file store.
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}

	// 8. ShadowFS files (outside TX — files are content-addressed and immutable).
	//    failedFiles captures zip-entry paths that could not be fully written
	//    (e.g. corrupt S3 blobs). The list is surfaced in the manifest so the
	//    user knows which files in the ZIP are empty/truncated.
	var failedFiles []string
	if h.ShadowFS != nil {
		fp, err := h.ShadowFS.StreamToZip(ctx, userID, zw)
		if err != nil {
			slog.Error("data export: file store stream failed", "error", err)
		}
		failedFiles = fp
	} else if basePath := h.Config.ShadowFSBasePath; basePath != "" {
		slog.Warn("data export: ShadowFS nil, falling back to legacy basePath",
			"user_id", userID, "base_path", basePath)
		streamShadowFSToZip(basePath, userID, zw)
	}

	// 9. columns.json — built from the pre-TX introspection cache, so it is
	//    consistent with the exported data even if a schema migration runs
	//    between TX commit and ZIP finalisation. No fresh DB call.
	writeZipJSON(zw, "columns.json", columnsMapToExported(colCache))

	// 10. manifest.json — MUST be the LAST file in the ZIP (so entity_counts,
	//     incomplete_tables, failed_files and export_errors reflect the final
	//     state). export_errors is included verbatim so a user inspecting the
	//     ZIP offline can see what failed without DB access.
	allErrs := append([]exportTableError{}, introspectErrs...)
	allErrs = append(allErrs, exportErrs...)
	manifest := map[string]any{
		"format_version":   1,
		"skadia_version":   skadiaExportVersion,
		"schema_migration": schemaMigrationInt,
		"exported_at":      time.Now().Format(time.RFC3339),
		"user_id":          userID,
		"entity_counts":    entityCounts,
		"categories":       gdprCategoriesForManifest(),
	}
	if len(allErrs) > 0 {
		incompleteTables := make([]string, 0, len(allErrs))
		for _, e := range allErrs {
			incompleteTables = append(incompleteTables, e.Table)
		}
		manifest["incomplete_tables"] = incompleteTables
		manifest["export_errors"] = allErrs
	}
	if len(failedFiles) > 0 {
		manifest["failed_files"] = failedFiles
	}
	writeZipJSON(zw, "manifest.json", manifest)

	// 11. Close ZIP and commit artifact object.
	if err := zw.Close(); err != nil {
		return fmt.Errorf("close zip: %w", err)
	}
	storageWritten = true
	ref, err := artifactWriter.Commit(ctx)
	if err != nil {
		return fmt.Errorf("commit export artifact: %w", err)
	}
	artifactCommitted = true
	if err := h.commitGDPRArtifactCapacity(ctx, jobID, userID, ref.SizeBytes); err != nil {
		return fmt.Errorf("commit artifact reservation: %w", err)
	}

	// 13a. Partial-export path: errors present → mark failed, keep ZIP for debug.
	if len(allErrs) > 0 {
		errPayload, mErr := json.Marshal(allErrs)
		if mErr != nil {
			errPayload = []byte("[]")
		}
		incomplete := make([]string, 0, len(allErrs))
		for _, e := range allErrs {
			incomplete = append(incomplete, e.Table)
		}
		incompletePayload, mErr := json.Marshal(incomplete)
		if mErr != nil {
			incompletePayload = []byte("[]")
		}
		// topMsg omits the raw error string intentionally: SQL error messages can
		// leak schema internals (column names, constraint names, PostgreSQL hints).
		// Full error details are stored in metadata.export_errors[] which is only
		// visible in the admin UI, not returned to the end user.
		topMsg := fmt.Sprintf("export incomplete: %d table(s) errored, first failure on %q",
			len(allErrs), allErrs[0].Table)
		metadata, metaErr := buildSingleExportArtifactMetadata(ref, expiresAt, errPayload, incompletePayload)
		if metaErr != nil {
			return fmt.Errorf("build partial-fail metadata: %w", metaErr)
		}
		keepArtifacts, err = h.publishExportArtifact(ctx, jobID, userID, metadata, topMsg)
		return err
	}

	// 13b. Success path: atomically store metadata, mark completed, and notify.
	metadata, err := buildSingleExportArtifactMetadata(ref, expiresAt, nil, nil)
	if err != nil {
		return fmt.Errorf("build metadata: %w", err)
	}
	keepArtifacts, err = h.publishExportArtifact(ctx, jobID, userID, metadata, "")
	return err
}

// DataExportStatus handles GET /auth/data-export/{jobID} — returns export job status.
func (h *Handler) DataExportStatus(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	jobID := chi.URLParam(r, "jobID")

	var status, startedAt string
	var updatedAt time.Time
	var errText *string
	var metadata []byte

	err := h.DB.Pool.QueryRow(r.Context(),
		`SELECT status, started_at::text, COALESCE(updated_at, started_at), error, COALESCE(metadata, '{}'::jsonb)
		 FROM background_jobs
		 WHERE id = $1 AND user_id = $2 AND job_type = 'gdpr_export'`,
		jobID, userID).Scan(&status, &startedAt, &updatedAt, &errText, &metadata)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}

	metadata, unavailableReason := h.reconcileExportArtifactForStatus(r.Context(), jobID, userID, metadata)
	resp := buildDataExportStatusResponse(jobID, status, updatedAt, errText, metadata, time.Now())
	if unavailableReason == "artifact_backend_unavailable" {
		stripDataExportDownloadSessionFields(resp)
		resp["unavailable_reason"] = unavailableReason
	}
	resp["started_at"] = startedAt
	httputil.WriteJSONNoCache(w, http.StatusOK, resp)
}

func buildDataExportStatusResponse(
	jobID, status string,
	updatedAt time.Time,
	errText *string,
	metadata []byte,
	now time.Time,
) map[string]any {
	resp := map[string]any{
		"job_id":     jobID,
		"status":     status,
		"updated_at": updatedAt.Format(time.RFC3339),
	}

	// Surface metadata for both completed AND failed (partial-export) jobs.
	// A failed job may still have a downloadable ZIP for debugging — the
	// `partial: true` flag tells the frontend to warn the user.
	if (status == "completed" || status == "failed") && len(metadata) > 0 {
		if jobMeta, err := gdprartifacts.DecodeJobMetadata(metadata); err == nil && jobMeta.Artifact != nil {
			var rawMeta map[string]json.RawMessage
			_ = json.Unmarshal(metadata, &rawMeta)
			artifactMissing := len(rawMeta["artifact_missing_at"]) > 0

			artifact := jobMeta.Artifact
			resp["artifact_format"] = string(artifact.Format)
			resp["expires_at"] = artifact.ExpiresAt.Format(time.RFC3339)
			if len(artifact.Objects) > 0 {
				resp["sha256"] = artifact.Objects[0].SHA256
				resp["size_bytes"] = artifact.Objects[0].SizeBytes
			}
			if now.Before(artifact.ExpiresAt) && !artifactMissing {
				switch artifact.Format {
				case gdprartifacts.ArtifactFormatSingleZIP:
					resp["download_session_url"] = fmt.Sprintf("/api/v1/auth/data-export/%s/download-session", jobID)
				case gdprartifacts.ArtifactFormatMultipart:
					resp["manifest_download_session_url"] = fmt.Sprintf("/api/v1/auth/data-export/%s/download-session", jobID)
					parts := make([]map[string]any, 0, len(artifact.Objects))
					for _, ref := range artifact.Objects {
						parts = append(parts, map[string]any{
							"name":                 ref.Name,
							"role":                 ref.Role,
							"download_session_url": fmt.Sprintf("/api/v1/auth/data-export/%s/download-session", jobID),
							"sha256":               ref.SHA256,
							"size_bytes":           ref.SizeBytes,
							"web_import_supported": ref.Role != gdprartifacts.RoleFilesZIP || ref.SizeBytes <= 4<<30,
						})
					}
					resp["parts"] = parts
				}
				if status == "failed" {
					resp["partial"] = true
				}
			} else if artifactMissing {
				resp["unavailable_reason"] = "artifact_missing"
			}
			if raw := rawMeta["incomplete_tables"]; len(raw) > 0 {
				var incompleteTables []string
				if json.Unmarshal(raw, &incompleteTables) == nil {
					resp["incomplete_tables"] = incompleteTables
				}
			}
			return resp
		}

		var meta map[string]any
		if json.Unmarshal(metadata, &meta) == nil {
			if v, ok := meta["sha256"]; ok {
				resp["sha256"] = v
			}
			if v, ok := meta["size_bytes"]; ok {
				resp["size_bytes"] = v
			}
			if filePath, ok := meta["file_path"].(string); ok && filePath != "" {
				expiresAt := dataExportExpiresAt(updatedAt)
				resp["expires_at"] = expiresAt.Format(time.RFC3339)
				if !dataExportDownloadExpired(now, updatedAt) {
					resp["download_url"] = fmt.Sprintf("/api/v1/auth/data-export/%s/download", jobID)
					if status == "failed" {
						resp["partial"] = true
					}
				}
			}
			if v, ok := meta["incomplete_tables"]; ok {
				resp["incomplete_tables"] = v
			}
		}
	}

	if status == "failed" && errText != nil {
		// Don't leak internal SQL/error details, but distinguish between
		// stale-pod failures and real export failures so the frontend can
		// pick the right user-facing message.
		resp["error"] = "export_failed"
	}

	return resp
}

func stripDataExportDownloadSessionFields(resp map[string]any) {
	delete(resp, "download_session_url")
	delete(resp, "manifest_download_session_url")
	if parts, ok := resp["parts"].([]map[string]any); ok {
		for _, part := range parts {
			delete(part, "download_session_url")
		}
	}
}

// DataExportDownloadSession handles POST /auth/data-export/{jobID}/download-session.
func (h *Handler) DataExportDownloadSession(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	jobID := chi.URLParam(r, "jobID")
	ctx := r.Context()
	if h.ArtifactStore == nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "artifact_store_unconfigured"})
		return
	}

	var req struct {
		Single bool   `json:"single"`
		Part   string `json:"part"`
		All    bool   `json:"all"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}

	var status string
	var metadata []byte
	err := h.DB.Pool.QueryRow(ctx,
		`SELECT status, COALESCE(metadata, '{}'::jsonb)
		 FROM background_jobs
		 WHERE id = $1 AND user_id = $2 AND job_type = 'gdpr_export'`,
		jobID, userID).Scan(&status, &metadata)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	if status != "completed" && status != "failed" {
		httputil.WriteJSONNoCache(w, http.StatusConflict, map[string]string{"error": "not_completed"})
		return
	}
	meta, err := gdprartifacts.DecodeJobMetadata(metadata)
	if err != nil || meta.Artifact == nil {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	if !time.Now().Before(meta.Artifact.ExpiresAt) {
		httputil.WriteJSONNoCache(w, http.StatusGone, map[string]string{"error": "file_expired"})
		return
	}

	allowedRefs, err := selectDownloadSessionObjects(*meta.Artifact, req.Single, req.Part, req.All)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_part"})
		return
	}
	for _, ref := range allowedRefs {
		stat, err := h.ArtifactStore.Stat(ctx, ref)
		if err != nil || stat.State != gdprartifacts.ObjectPresent {
			httputil.WriteJSONNoCache(w, http.StatusGone, map[string]string{"error": "artifact_unavailable"})
			return
		}
	}

	sessionID := uuid.NewString()
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "session_failed"})
		return
	}
	rawSecret := base64.RawURLEncoding.EncodeToString(secret)
	expiresAt := time.Now().UTC().Add(dataExportDownloadSessionTTL)
	session := gdprartifacts.DownloadSessionRecord{
		SessionID:  sessionID,
		SecretHash: gdprartifacts.HashDownloadSessionSecret([]byte(rawSecret)),
		UserID:     userID,
		JobID:      jobID,
		ExpiresAt:  expiresAt,
		CreatedAt:  time.Now().UTC(),
	}
	for _, ref := range allowedRefs {
		session.AllowedObjects = append(session.AllowedObjects, gdprartifacts.DownloadSessionObject{
			Name: ref.Name, Role: ref.Role, SHA256: ref.SHA256, SizeBytes: ref.SizeBytes,
		})
	}
	updated, err := gdprartifacts.AddDownloadSessionJSON(metadata, session)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "session_failed"})
		return
	}
	if _, err := h.DB.Pool.Exec(ctx, `UPDATE background_jobs SET metadata=$2::jsonb, updated_at=updated_at WHERE id=$1`, jobID, string(updated)); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "session_failed"})
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     dataExportDownloadSessionCookie,
		Value:    rawSecret,
		Path:     "/api/v1/downloads/gdpr/data-export/",
		Expires:  expiresAt,
		MaxAge:   int(dataExportDownloadSessionTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.isHTTPS || isRequestHTTPS(r),
	})
	first := allowedRefs[0]
	downloadURL := dataExportDownloadURL(jobID, first.Name, sessionID)
	type downloadSessionObjectResponse struct {
		Name      string                   `json:"name"`
		Role      gdprartifacts.ObjectRole `json:"role"`
		URL       string                   `json:"url"`
		SHA256    string                   `json:"sha256"`
		SizeBytes int64                    `json:"size_bytes"`
	}
	objects := make([]downloadSessionObjectResponse, 0, len(allowedRefs))
	for _, ref := range allowedRefs {
		objects = append(objects, downloadSessionObjectResponse{
			Name: ref.Name, Role: ref.Role, URL: dataExportDownloadURL(jobID, ref.Name, sessionID), SHA256: ref.SHA256, SizeBytes: ref.SizeBytes,
		})
	}
	go h.DB.LogAuthEvent(h.shutdownCtx, userID, "data_export_download_session_issued",
		middleware.ClientIP(r), r.UserAgent(), map[string]string{"job_id": jobID})
	httputil.WriteJSONNoCache(w, http.StatusOK, map[string]any{
		"url":        downloadURL,
		"expires_at": expiresAt.Format(time.RFC3339),
		"objects":    objects,
	})
}

func (h *Handler) DataExportDownloadManifest(w http.ResponseWriter, r *http.Request) {
	h.streamDataExportArtifact(w, r, "manifest.json")
}

func (h *Handler) DataExportDownloadPart(w http.ResponseWriter, r *http.Request) {
	h.streamDataExportArtifact(w, r, chi.URLParam(r, "partName"))
}

func (h *Handler) streamDataExportArtifact(w http.ResponseWriter, r *http.Request, objectName string) {
	jobID := chi.URLParam(r, "jobID")
	sessionID := r.URL.Query().Get("session_id")
	cookie, err := r.Cookie(dataExportDownloadSessionCookie)
	if err != nil || sessionID == "" || objectName == "" {
		httputil.WriteJSONNoCache(w, http.StatusUnauthorized, map[string]string{"error": "download_session_invalid"})
		return
	}
	ref, _, status, errorCode := h.resolveDataExportDownloadSession(r.Context(), jobID, sessionID, cookie.Value, objectName, false)
	if status != http.StatusOK {
		httputil.WriteJSONNoCache(w, status, map[string]string{"error": errorCode})
		return
	}
	rangeSpec, statusCode, err := parseRangeHeader(r.Header.Get("Range"))
	if err != nil {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", ref.SizeBytes))
		httputil.WriteJSONNoCache(w, http.StatusRequestedRangeNotSatisfiable, map[string]string{"error": "invalid_range"})
		return
	}
	contentRange := ""
	if rangeSpec != nil {
		start := int64(0)
		if rangeSpec.Start != nil {
			start = *rangeSpec.Start
		}
		if start >= ref.SizeBytes {
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", ref.SizeBytes))
			httputil.WriteJSONNoCache(w, http.StatusRequestedRangeNotSatisfiable, map[string]string{"error": "invalid_range"})
			return
		}
		end := ref.SizeBytes - 1
		if rangeSpec.End != nil && *rangeSpec.End < end {
			end = *rangeSpec.End
		}
		rangeSpec.End = &end
		contentRange = fmt.Sprintf("bytes %d-%d/%d", start, end, ref.SizeBytes)
	}
	reader, err := h.ArtifactStore.Open(r.Context(), ref, rangeSpec)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusGone, map[string]string{"error": "artifact_unavailable"})
		return
	}
	defer reader.Close()
	confirmedRef, clearCookie, status, errorCode := h.consumeDataExportDownloadSession(r.Context(), jobID, sessionID, cookie.Value, objectName)
	if status != http.StatusOK {
		httputil.WriteJSONNoCache(w, status, map[string]string{"error": errorCode})
		return
	}
	ref = confirmedRef

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Type", defaultDownloadContentType(ref.ContentType))
	w.Header().Set("Content-Disposition", storedfile.ContentDisposition("attachment", sanitizeDownloadFilename(ref.Name)))
	w.Header().Set("X-Checksum-SHA256", ref.SHA256)
	if contentRange != "" {
		w.Header().Set("Content-Range", contentRange)
	}
	if clearCookie {
		http.SetCookie(w, &http.Cookie{
			Name:     dataExportDownloadSessionCookie,
			Value:    "",
			Path:     "/api/v1/downloads/gdpr/data-export/",
			Expires:  time.Unix(0, 0),
			MaxAge:   -1,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   h.isHTTPS || isRequestHTTPS(r),
		})
	}
	if reader.Size() >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(reader.Size(), 10))
	}
	if statusCode != 0 {
		w.WriteHeader(statusCode)
	}
	if _, err := io.Copy(w, reader); err != nil {
		slog.Warn("gdpr export download stream failed", "job_id", jobID, "object", objectName, "error", err)
		return
	}
	go h.DB.LogAuthEvent(h.shutdownCtx, ref.UserID, "data_export_download_started",
		middleware.ClientIP(r), r.UserAgent(), map[string]string{"job_id": jobID, "part_name": objectName})
}

func (h *Handler) consumeDataExportDownloadSession(ctx context.Context, jobID, sessionID, rawSecret, objectName string) (gdprartifacts.ObjectRef, bool, int, string) {
	return h.resolveDataExportDownloadSession(ctx, jobID, sessionID, rawSecret, objectName, true)
}

func (h *Handler) resolveDataExportDownloadSession(ctx context.Context, jobID, sessionID, rawSecret, objectName string, markUsed bool) (gdprartifacts.ObjectRef, bool, int, string) {
	tx, err := h.DB.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return gdprartifacts.ObjectRef{}, false, http.StatusInternalServerError, "download_session_invalid"
	}
	defer tx.Rollback(ctx)

	var metadata []byte
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(metadata, '{}'::jsonb)
		 FROM background_jobs
		 WHERE id = $1 AND job_type = 'gdpr_export'
		 FOR UPDATE`,
		jobID).Scan(&metadata); err != nil {
		return gdprartifacts.ObjectRef{}, false, http.StatusNotFound, "not_found"
	}
	meta, err := gdprartifacts.DecodeJobMetadata(metadata)
	if err != nil || meta.Artifact == nil {
		return gdprartifacts.ObjectRef{}, false, http.StatusUnauthorized, "download_session_invalid"
	}
	now := time.Now().UTC()
	if !now.Before(meta.Artifact.ExpiresAt) {
		return gdprartifacts.ObjectRef{}, false, http.StatusGone, "file_expired"
	}
	session, ok := meta.DownloadSessions[sessionID]
	if !ok || session.JobID != jobID || now.After(session.ExpiresAt) {
		return gdprartifacts.ObjectRef{}, false, http.StatusUnauthorized, "download_session_invalid"
	}
	if subtle.ConstantTimeCompare([]byte(session.SecretHash), []byte(gdprartifacts.HashDownloadSessionSecret([]byte(rawSecret)))) != 1 {
		return gdprartifacts.ObjectRef{}, false, http.StatusUnauthorized, "download_session_invalid"
	}
	var allowed *gdprartifacts.DownloadSessionObject
	for i := range session.AllowedObjects {
		if session.AllowedObjects[i].Name == objectName {
			allowed = &session.AllowedObjects[i]
			break
		}
	}
	if allowed == nil {
		return gdprartifacts.ObjectRef{}, false, http.StatusForbidden, "download_session_invalid"
	}
	if allowed.UsedAt != nil {
		return gdprartifacts.ObjectRef{}, false, http.StatusUnauthorized, "download_session_invalid"
	}
	ref, ok := findArtifactObject(*meta.Artifact, objectName)
	if !ok {
		return gdprartifacts.ObjectRef{}, false, http.StatusGone, "artifact_unavailable"
	}
	if ref.Role != allowed.Role || ref.SHA256 != allowed.SHA256 || ref.SizeBytes != allowed.SizeBytes {
		return gdprartifacts.ObjectRef{}, false, http.StatusUnauthorized, "download_session_invalid"
	}
	if !markUsed {
		return ref, false, http.StatusOK, ""
	}
	updated, err := gdprartifacts.MarkDownloadSessionObjectUsedJSON(metadata, sessionID, objectName, now)
	if err != nil {
		return gdprartifacts.ObjectRef{}, false, http.StatusInternalServerError, "download_session_invalid"
	}
	if _, err := tx.Exec(ctx, `UPDATE background_jobs SET metadata=$2::jsonb, updated_at=updated_at WHERE id=$1`, jobID, string(updated)); err != nil {
		return gdprartifacts.ObjectRef{}, false, http.StatusInternalServerError, "download_session_invalid"
	}
	if err := tx.Commit(ctx); err != nil {
		return gdprartifacts.ObjectRef{}, false, http.StatusInternalServerError, "download_session_invalid"
	}
	clearCookie := true
	for _, object := range session.AllowedObjects {
		if object.Name != objectName && object.UsedAt == nil {
			clearCookie = false
			break
		}
	}
	return ref, clearCookie, http.StatusOK, ""
}

func selectDownloadSessionObjects(artifact gdprartifacts.Artifact, single bool, part string, all bool) ([]gdprartifacts.ObjectRef, error) {
	if all {
		return artifact.Objects, nil
	}
	if single {
		for _, ref := range artifact.Objects {
			if ref.Role == gdprartifacts.RoleSingleZIP {
				return []gdprartifacts.ObjectRef{ref}, nil
			}
		}
		return nil, fmt.Errorf("single artifact missing")
	}
	if part != "" {
		ref, ok := findArtifactObject(artifact, part)
		if !ok {
			return nil, fmt.Errorf("part not found")
		}
		return []gdprartifacts.ObjectRef{ref}, nil
	}
	return nil, fmt.Errorf("object selector required")
}

func findArtifactObject(artifact gdprartifacts.Artifact, name string) (gdprartifacts.ObjectRef, bool) {
	for _, ref := range artifact.Objects {
		if ref.Name == name {
			return ref, true
		}
	}
	return gdprartifacts.ObjectRef{}, false
}

func dataExportDownloadURL(jobID, objectName, sessionID string) string {
	return fmt.Sprintf("/api/v1/downloads/gdpr/data-export/%s/parts/%s?session_id=%s",
		url.PathEscape(jobID), url.PathEscape(objectName), url.QueryEscape(sessionID))
}

func parseRangeHeader(header string) (*gdprartifacts.RangeSpec, int, error) {
	if header == "" {
		return nil, 0, nil
	}
	if !strings.HasPrefix(header, "bytes=") {
		return nil, 0, fmt.Errorf("unsupported range")
	}
	bounds := strings.TrimPrefix(header, "bytes=")
	startText, endText, ok := strings.Cut(bounds, "-")
	if !ok || startText == "" {
		return nil, 0, fmt.Errorf("invalid range")
	}
	start, err := strconv.ParseInt(startText, 10, 64)
	if err != nil || start < 0 {
		return nil, 0, fmt.Errorf("invalid range start")
	}
	spec := &gdprartifacts.RangeSpec{Start: &start}
	if endText != "" {
		end, err := strconv.ParseInt(endText, 10, 64)
		if err != nil || end < start {
			return nil, 0, fmt.Errorf("invalid range end")
		}
		spec.End = &end
	}
	return spec, http.StatusPartialContent, nil
}

func defaultDownloadContentType(contentType string) string {
	if contentType == "" {
		return "application/octet-stream"
	}
	return contentType
}

func sanitizeDownloadFilename(name string) string {
	name = strings.ReplaceAll(name, `"`, "")
	name = filepath.Base(name)
	if name == "." || name == "/" || name == "" {
		return "download.bin"
	}
	return name
}

func isRequestHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if !middleware.IsFromTrustedProxy(r.Context()) {
		return false
	}
	xfp := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if idx := strings.LastIndexByte(xfp, ','); idx >= 0 {
		xfp = strings.TrimSpace(xfp[idx+1:])
	}
	return strings.EqualFold(xfp, "https")
}

// DataExportDownload handles GET /auth/data-export/{jobID}/download — streams the export ZIP.
func (h *Handler) DataExportDownload(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	jobID := chi.URLParam(r, "jobID")
	ctx := r.Context()

	// Rate-limit: max 5 downloads per hour.
	var dlCount int
	if err := h.DB.Pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM auth_audit_log
		 WHERE user_id = $1::uuid AND event_type = 'data_export_download' AND created_at > NOW() - INTERVAL '1 hour'`,
		userID).Scan(&dlCount); err != nil {
		slog.Error("gdpr export download: rate limit query failed", "error", err)
	}
	if dlCount >= 5 {
		httputil.WriteJSONNoCache(w, http.StatusTooManyRequests, map[string]string{"error": "download_rate_limit"})
		return
	}

	var status string
	var updatedAt time.Time
	var metadata []byte
	err := h.DB.Pool.QueryRow(ctx,
		`SELECT status, COALESCE(updated_at, started_at), COALESCE(metadata, '{}'::jsonb)
		 FROM background_jobs
		 WHERE id = $1 AND user_id = $2 AND job_type = 'gdpr_export'`,
		jobID, userID).Scan(&status, &updatedAt, &metadata)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	// Allow downloading partial-export ZIPs from failed jobs, too — they are
	// useful for debugging "why is my export incomplete?". The DataExportStatus
	// response sets `partial: true` for these so the UI can warn the user.
	if status != "completed" && status != "failed" {
		httputil.WriteJSONNoCache(w, http.StatusConflict, map[string]string{"error": "not_completed"})
		return
	}

	var meta map[string]any
	if err := json.Unmarshal(metadata, &meta); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "invalid_metadata"})
		return
	}

	filePath, _ := meta["file_path"].(string)
	if filePath == "" || !isValidExportPath(filePath) {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}

	if dataExportDownloadExpired(time.Now(), updatedAt) {
		os.Remove(filePath)
		clearDataExportFilePath(ctx, h.DB.Pool, jobID)
		httputil.WriteJSONNoCache(w, http.StatusGone, map[string]string{"error": "file_expired"})
		return
	}

	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		httputil.WriteJSONNoCache(w, http.StatusGone, map[string]string{"error": "file_expired"})
		return
	}

	checksum, _ := meta["sha256"].(string)

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition",
		storedfile.ContentDisposition("attachment", "skadia-export-"+time.Now().Format("2006-01-02")+".zip"))
	if checksum != "" {
		w.Header().Set("X-Checksum-SHA256", checksum)
	}

	http.ServeFile(w, r, filePath)

	go h.DB.LogAuthEvent(h.shutdownCtx, userID, "data_export_download",
		middleware.ClientIP(r), r.UserAgent(), map[string]string{"job_id": jobID})
}
