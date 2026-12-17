package auth

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
)

const dataExportDownloadTTL = 24 * time.Hour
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
