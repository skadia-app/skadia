// All handlers in this file MUST be registered inside the admin middleware group.
// RequireAdmin authorizes the route before it can dispatch storage work.
package handler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/imageutil"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

// storageDashboardUserRow holds per-user storage statistics.
type storageDashboardUserRow struct {
	UserID           string     `json:"user_id"`
	Username         string     `json:"username"`
	Email            string     `json:"email"`
	LibraryDir       string     `json:"library_dir"`
	DiskUsageBytes   int64      `json:"disk_usage_bytes"`
	FileCount        int64      `json:"file_count"`
	TotalFiles       int64      `json:"total_files"`
	ArchiveSizeBytes int64      `json:"archive_size_bytes"`
	DeletedAt        *time.Time `json:"deleted_at,omitempty"`
}

// storageDashboardResponse is the JSON shape for GET /api/v1/admin/storage.
type storageDashboardResponse struct {
	Backend             string                    `json:"backend"`
	BasePath            string                    `json:"base_path"`
	KeepVersions        *int                      `json:"keep_versions"`
	KeepVersionsSetting settings.CachedSetting    `json:"keep_versions_setting"`
	SyncEnabled         bool                      `json:"sync_enabled"`
	Users               []storageDashboardUserRow `json:"users"`
	TypeCounts          map[string]int64          `json:"type_counts"`
}

// StorageDashboard returns an overview of the unified ShadowFS state.
//
// GET /api/v1/admin/storage
func (h *Handler) StorageDashboard(w http.ResponseWriter, r *http.Request) {
	_, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	ctx := r.Context()

	// ── per-user statistics ────────────────────────────────────────────────
	userRows, err := h.DB.Pool.Query(ctx, `
		SELECT
			u.id::text,
			u.username,
			COALESCE(u.email, '') AS email,
			COALESCE(u.library_dir_name, u.id::text) AS library_dir,
			COALESCE(SUM(uf.size_bytes) FILTER (WHERE uf.status = 'active'),  0) AS disk_usage_bytes,
			COUNT(uf.id)                              FILTER (WHERE uf.status = 'active')   AS file_count,
			COUNT(uf.id)                                                                     AS total_files,
			COALESCE(SUM(uf.size_bytes) FILTER (WHERE uf.status = 'archived'), 0) AS archive_size_bytes,
			u.deleted_at
		FROM users u
		LEFT JOIN user_files uf ON uf.user_id = u.id
		GROUP BY u.id, u.username, u.email, u.library_dir_name, u.deleted_at
		ORDER BY u.id
	`)
	if err != nil {
		slog.Error("admin/storage: query user stats", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "could not query user stats", r.URL.Path)
		return
	}
	defer userRows.Close()

	users := make([]storageDashboardUserRow, 0)
	for userRows.Next() {
		var row storageDashboardUserRow
		if err := userRows.Scan(&row.UserID, &row.Username, &row.Email, &row.LibraryDir, &row.DiskUsageBytes, &row.FileCount, &row.TotalFiles, &row.ArchiveSizeBytes, &row.DeletedAt); err != nil {
			slog.Error("admin/storage: scan user row", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "could not scan user row", r.URL.Path)
			return
		}
		users = append(users, row)
	}
	if err := userRows.Err(); err != nil {
		slog.Error("admin/storage: iterate user rows", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "could not iterate user rows", r.URL.Path)
		return
	}

	// ── per-type counts (all statuses) ────────────────────────────────────
	typeRows, err := h.DB.Pool.Query(ctx, `
		SELECT file_type, COUNT(*) AS cnt
		FROM user_files
		GROUP BY file_type
		ORDER BY file_type
	`)
	if err != nil {
		slog.Error("admin/storage: query type counts", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "could not query type counts", r.URL.Path)
		return
	}
	defer typeRows.Close()

	typeCounts := make(map[string]int64)
	for typeRows.Next() {
		var ft string
		var cnt int64
		if err := typeRows.Scan(&ft, &cnt); err != nil {
			slog.Error("admin/storage: scan type row", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "could not scan type row", r.URL.Path)
			return
		}
		typeCounts[ft] = cnt
	}
	if err := typeRows.Err(); err != nil {
		slog.Error("admin/storage: iterate type rows", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "could not iterate type rows", r.URL.Path)
		return
	}

	// Use a symbolic label instead of the real container path (I9: avoid leaking internal paths).
	basePath := "local"
	if h.Config.StorageBackend == "s3" {
		basePath = "s3"
	}

	retention := h.Settings.KeepVersions(ctx)
	var keepVersions *int
	if n, err := strconv.Atoi(retention.Value); err == nil && !retention.Invalid && !retention.Unavailable {
		keepVersions = &n
	}
	syncEnabled := h.Settings.Get("library.sync_enabled").Value == "true"

	httputil.WriteJSONNoCache(w, http.StatusOK, storageDashboardResponse{
		Backend:             h.Config.StorageBackend,
		BasePath:            basePath,
		KeepVersions:        keepVersions,
		KeepVersionsSetting: retention,
		SyncEnabled:         syncEnabled,
		Users:               users,
		TypeCounts:          typeCounts,
	})
}

// shadowfsMigrationJobTypes lists all job types that operate on the user_files
// registry or the library filesystem. These are mutually exclusive: running two
// simultaneously would produce conflicting journal entries and race on file moves.
var shadowfsMigrationJobTypes = []string{
	"shadowfs_reconcile",
}

// hasRunningShadowfsJob returns true if any of the shadowfs migration/reconcile
// job types is currently running. Used for cross-job mutual exclusion (M23).
func (h *Handler) hasRunningShadowfsJob(ctx context.Context) (bool, error) {
	for _, jt := range shadowfsMigrationJobTypes {
		running, err := h.DB.HasRunningJobGlobal(dbaccount.System(ctx, dbaccount.Jobs), jt)
		if err != nil {
			return false, err
		}
		if running {
			return true, nil
		}
	}
	return false, nil
}

// NewStorageReconcileJob gives scheduled and administrator-triggered runs
// the same storage backends, bucket routing and retention policy.
func (h *Handler) NewStorageReconcileJob() *shadowfs.ReconcileJob {
	cfg := h.Config
	job := shadowfs.NewReconcileJob(h.DB.Pool, cfg.LocalBE, cfg.S3BE, cfg.LibraryBasePath,
		cfg.BucketFn, shadowfs.NewSchemaRenderer(), h.Settings)
	job.KeepMissing = cfg.AllowStorageMismatch
	return job
}

// StartReconciliation triggers a one-off shadowfs reconciliation job that
// checks consistency between the filesystem and the user_files registry.
//
// POST /api/v1/admin/storage/reconcile
func (h *Handler) StartReconciliation(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok || !h.requireAdminWork(w, r) {
		return
	}

	if h.Config.LibraryBasePath == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request",
			"LIBRARY_BASE_PATH not configured", r.URL.Path)
		return
	}

	// L33: Reconcile only makes sense for local storage — it walks the local filesystem.
	if h.Config.StorageBackend != "local" {
		httputil.WriteJSON(w, http.StatusOK, map[string]string{
			"status": "skipped",
			"reason": "reconciliation only applies to storage_backend=local",
		})
		return
	}

	// M23: prevent concurrent shadowfs jobs of any type.
	if running, err := h.hasRunningShadowfsJob(r.Context()); err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "could not check running jobs", r.URL.Path)
		return
	} else if running {
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "already_running"})
		return
	}

	jobID, inserted, err := h.registerJobGuarded(
		dbaccount.System(r.Context(), dbaccount.Jobs),
		userID,
		"shadowfs_reconcile",
		nil, nil,
		shadowfs.ReconcileChecks,
	)
	if err != nil {
		slog.Error("admin: failed to insert shadowfs_reconcile job", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error",
			"could not create job", r.URL.Path)
		return
	}
	if !inserted {
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "already_running"})
		return
	}

	job := h.NewStorageReconcileJob()

	db := h.DB
	h.goLocalJob(context.Background(), jobID, jobID, "shadowfs_reconcile", "", func(ctx context.Context) {
		_, runErr := job.Run(ctx, func(current int) {
			db.UpdateBackgroundJobProgress(dbaccount.System(ctx, dbaccount.Jobs), jobID, int64(current)) //nolint:errcheck
		})
		if runErr != nil {
			slog.Error("admin: shadowfs reconciliation failed", "job_id", jobID, "error", runErr)
			_ = h.endJob(jobID, true, legacyJobErrorText(ctx, runErr), database.CompleteJobOptions{})
			return
		}
		_ = h.endJob(jobID, false, "", database.CompleteJobOptions{})
	})

	httputil.WriteJSON(w, http.StatusOK, map[string]string{
		"status": "started",
		"job_id": jobID,
	})
}

func (h *Handler) fileBackfillReady(w http.ResponseWriter, r *http.Request, kind string) (string, bool) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok || !h.requireAdminWork(w, r) {
		return "", false
	}
	if h.ShadowFS == nil {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": "skipped", "reason": "ShadowFS not configured"})
		return "", false
	}
	var running bool
	if err := h.DB.Pool.QueryRow(dbaccount.System(r.Context(), dbaccount.Jobs),
		`SELECT EXISTS(SELECT 1 FROM background_jobs WHERE job_type=$1 AND status IN ('pending','running'))`, kind).Scan(&running); err != nil {
		slog.Error("file backfill: check running job failed", "job_type", kind, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "could not check running jobs", r.URL.Path)
		return "", false
	}
	if running {
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "already_running"})
	}
	return userID, !running
}

// BackfillThumbnails generates missing thumbnails for all activity photos whose
// original media file is stored in ShadowFS but that have no 'thumb' derivative.
// It runs globally across all users (admin-only endpoint).
//
// POST /api/v1/admin/storage/backfill-thumbnails
func (h *Handler) BackfillThumbnails(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.fileBackfillReady(w, r, "thumbnail_backfill")
	if !ok {
		return
	}
	// Collect photos without thumbnails across all users (admin-global scope).
	missing, err := h.DB.PhotosWithoutThumb(r.Context())
	if err != nil {
		slog.Error("thumbnail backfill: list missing thumbs failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "could not list photos without thumbnails", r.URL.Path)
		return
	}

	if len(missing) == 0 {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "processed": 0})
		return
	}

	jobID, err := h.registerJob(dbaccount.System(r.Context(), dbaccount.Jobs), userID, "thumbnail_backfill", nil, nil, int64(len(missing)))
	if err != nil {
		slog.Error("thumbnail backfill: insert job failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "could not create job", r.URL.Path)
		return
	}

	h.goLocalJob(context.Background(), jobID, jobID, "thumbnail_backfill", "", func(ctx context.Context) {
		h.runFileBackfill(ctx, jobID, 0, filePhase{missing, h.writeMissingThumbnail})
	})
	httputil.WriteJSON(w, http.StatusAccepted, map[string]any{
		"job_id": jobID,
		"queued": len(missing),
	})
}

func (h *Handler) writeMissingThumbnail(ctx context.Context, row database.FileBackfillRow) error {
	if pending, err := h.DB.ThumbnailPending(ctx, row); err != nil || !pending {
		return err
	}
	rc, err := h.ShadowFS.Get(ctx, row.UserID, row.FileID)
	if err != nil {
		return err
	}
	data, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		return err
	}
	thumbData, err := imageutil.Resize(data, 200, 200, 80)
	if err != nil {
		return err
	}
	if thumbData == nil {
		return errors.New("thumbnail backfill: image did not resize")
	}
	_, err = h.ShadowFS.Put(ctx, shadowfs.PhotoDerivative(row.UserID, row.ParentID, row.FileID, "thumb", thumbData), bytes.NewReader(thumbData))
	return err
}

var errIncompletePhotoLocation = errors.New("incomplete photo location")

const missingSidecarSQL = `uf.has_sidecar=false AND ` + database.ActiveFileSQL

// BackfillMetaSidecars generates missing .meta companions for:
//   - Phase 1: activity files that don't have a sidecar yet (has_sidecar=false)
//   - Phase 2: photo files with manually assigned locations (has_sidecar=false)
//
// Runs as a background job with 4 concurrent workers.
//
// POST /api/v1/admin/storage/backfill-meta
func (h *Handler) BackfillMetaSidecars(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.fileBackfillReady(w, r, "meta_backfill")
	if !ok {
		return
	}
	missing, err := database.CollectWork[database.FileBackfillRow](r.Context(), h.DB.Pool, `
		SELECT uf.id, a.id, uf.user_id FROM user_files uf
		JOIN activities a ON a.file_id=uf.id
		WHERE uf.file_type='activity' AND `+missingSidecarSQL+` ORDER BY a.started_at`)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "could not query activities", r.URL.Path)
		return
	}
	// A manual latitude without longitude used to fail the preflight scan.
	// Validate the pair without reading the coordinates outside the account.
	var missingPhotos []database.FileBackfillRow
	err = database.ScanWork(r.Context(), h.DB.Pool, `
		SELECT uf.id, ap.id, uf.user_id, ap.lng IS NOT NULL
		FROM activity_photos ap JOIN user_files uf ON uf.id=ap.file_id
		WHERE ap.lat IS NOT NULL AND ap.location_source='manual' AND `+missingSidecarSQL, func(row pgx.CollectableRow) error {
		var file database.FileBackfillRow
		var complete bool
		if err := row.Scan(&file.FileID, &file.ParentID, &file.UserID, &complete); err != nil {
			return err
		}
		if !complete {
			return errIncompletePhotoLocation
		}
		missingPhotos = append(missingPhotos, file)
		return nil
	})
	if err != nil {
		message := "could not query photos"
		if errors.Is(err, errIncompletePhotoLocation) {
			message = "scan photo row failed"
		}
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", message, r.URL.Path)
		return
	}
	total := len(missing) + len(missingPhotos)
	if total == 0 {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "processed": 0})
		return
	}

	jobID, err := h.registerJob(dbaccount.System(r.Context(), dbaccount.Jobs), userID, "meta_backfill", nil, nil, int64(total))
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "could not create job", r.URL.Path)
		return
	}

	h.goLocalJob(context.Background(), jobID, jobID, "meta_backfill", "", func(ctx context.Context) {
		h.runFileBackfill(ctx, jobID, 5, filePhase{missing, h.writeActivityCompanion}, filePhase{missingPhotos, h.writePhotoCompanion})
	})
	httputil.WriteJSON(w, http.StatusAccepted, map[string]any{
		"job_id":            jobID,
		"queued":            total,
		"queued_activities": len(missing),
		"queued_photos":     len(missingPhotos),
	})
}

func (h *Handler) companionPending(ctx context.Context, row database.FileBackfillRow) (bool, error) {
	var pending bool
	err := h.DB.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM user_files uf
		WHERE uf.id=$1 AND uf.user_id=$2 AND `+missingSidecarSQL+")", row.FileID, row.UserID).Scan(&pending)
	return pending, err
}

func (h *Handler) writeActivityCompanion(ctx context.Context, row database.FileBackfillRow) error {
	act, err := h.DB.GetActivity(ctx, row.ParentID)
	if err != nil {
		return err
	}
	if act == nil || act.UserID != row.UserID || act.FileID == nil || *act.FileID != row.FileID {
		return fmt.Errorf("%s: activity not found", row.ParentID)
	}
	if pending, err := h.companionPending(ctx, row); err != nil || !pending {
		return err
	}
	return sidecar.WriteMetaCompanionErr(ctx, h.ShadowFS, h.DB, row.UserID, row.ParentID, row.FileID, nil, act)
}

func (h *Handler) writePhotoCompanion(ctx context.Context, row database.FileBackfillRow) error {
	photo, err := h.DB.GetActivityPhoto(ctx, row.ParentID, row.UserID)
	if err != nil {
		return err
	}
	if photo.FileID == nil || *photo.FileID != row.FileID || photo.Lat == nil || photo.LocationSource == nil || *photo.LocationSource != "manual" {
		return nil
	}
	if pending, err := h.companionPending(ctx, row); err != nil || !pending {
		return err
	}
	if photo.Lng == nil {
		return errIncompletePhotoLocation
	}
	err = h.writePhotoMetaSidecar(ctx, row.UserID, row.FileID, patchPhotoLocationRequest{
		Lat: photo.Lat, Lng: photo.Lng, TakenAt: photo.TakenAt, LocationSource: *photo.LocationSource,
	})
	if err != nil {
		return fmt.Errorf("photo %s: %w", row.FileID, err)
	}
	return nil
}

type filePhase struct {
	rows  []database.FileBackfillRow
	write func(context.Context, database.FileBackfillRow) error
}

// Wait for each phase before starting the next. Serialize the counter with
// its write so a late worker cannot publish an earlier progress value.
func (h *Handler) runFileBackfill(ctx context.Context, jobID string, maxErrors int, phases ...filePhase) {
	jobs := dbaccount.System(ctx, dbaccount.Jobs)
	var mu sync.Mutex
	var failures, processed, total int
	var messages []string
	record := func(row database.FileBackfillRow, err error) {
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			slog.Warn("file backfill failed", "file_id", row.FileID, "error", err)
			failures++
			if len(messages) < maxErrors {
				messages = append(messages, publicerr.Text(err))
			}
		}
		processed++
		_ = h.DB.UpdateBackgroundJobProgress(jobs, jobID, int64(processed))
	}
	for _, phase := range phases {
		total += len(phase.rows)
		h.runFilePhase(ctx, phase, record)
	}
	reporter := jobReporter{db: h.DB, jobID: jobID, stop: ctx}
	if ctx.Err() != nil || processed != total {
		reporter.Fail("file backfill incomplete")
	} else if failures > 0 {
		reporter.Fail(strings.Join(messages, "; "))
	} else {
		reporter.Complete()
	}
}

func (h *Handler) runFilePhase(ctx context.Context, phase filePhase, record func(database.FileBackfillRow, error)) {
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
dispatch:
	for _, row := range phase.rows {
		select {
		case <-ctx.Done():
			break dispatch
		case sem <- struct{}{}:
		}
		wg.Go(func() {
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			account, err := h.DB.Accounts.WorkAccount(ctx, row.UserID)
			if err == nil {
				err = phase.write(account, row)
			}
			record(row, err)
		})
	}
	wg.Wait()
}
