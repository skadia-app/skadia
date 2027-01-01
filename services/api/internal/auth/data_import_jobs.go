package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

func (h *Handler) insertImportUploadJob(ctx context.Context, jobID, userID string, metadata []byte, reservedBytes int64, expiresAt time.Time) error {
	tx, err := h.DB.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockGDPRTransferAdmission(ctx, tx); err != nil {
		return err
	}
	// Unbound installations still count in the INSERT's own snapshot.
	var uploads *int
	if h.DB.Accounts.Enabled() {
		count, err := transferCount(ctx, tx, "data_import", true)
		if err != nil {
			return err
		}
		uploads = &count
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO background_jobs (id, job_type, user_id, status, started_at, updated_at, metadata)
		SELECT $1, 'data_import', $2, 'uploading', NOW(), NOW(), $3::jsonb
		WHERE NOT EXISTS (
			SELECT 1 FROM background_jobs
			WHERE user_id = $2
			  AND job_type IN ('gdpr_export', 'data_import')
			  AND status IN ('uploading', 'queued', 'running')
		)
		AND COALESCE($4::bigint, (SELECT COUNT(*) FROM background_jobs
		     WHERE job_type = 'data_import'
		     AND status IN ('uploading', 'queued', 'running'))) < 2
		RETURNING true`, jobID, userID, metadata, uploads).Scan(new(bool)); err != nil {
		return err
	}
	if err := h.reserveGDPRArtifactCapacityTx(ctx, tx, gdprArtifactCapacityRequest{
		JobID:         jobID,
		UserID:        userID,
		Backend:       h.gdprArtifactBackendName(),
		Kind:          "import",
		ReservedBytes: reservedBytes,
		ExpiresAt:     expiresAt,
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// importUploadEndContext is for what has to be stored when an upload ends. An
// upload that stalls and a client that leaves cancel the request itself.
func importUploadEndContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
}

// markImportJobFailed also works when the client of ctx has left. Otherwise the
// job would go on blocking the next import.
func (h *Handler) markImportJobFailed(ctx context.Context, jobID, code string) {
	ctx, cancel := importUploadEndContext(ctx)
	defer cancel()
	if _, err := h.DB.Pool.Exec(ctx, `
		UPDATE background_jobs
		SET status = 'failed', error = $2, finished_at = NOW(), updated_at = NOW()
		WHERE id = $1`, jobID, code); err != nil {
		slog.Error("data import: mark job failed", "job_id", jobID, "reason", importdiag.LogReason(err))
	}
}

// failImportWithoutFiles ends the job of an upload that has not stored anything.
func (h *Handler) failImportWithoutFiles(ctx context.Context, jobID, userID, code string) {
	h.markImportJobFailed(ctx, jobID, code)
	ctx, cancel := importUploadEndContext(ctx)
	defer cancel()
	if err := h.releaseGDPRArtifactCapacity(ctx, jobID, userID, 0); err != nil {
		slog.Error("data import: release capacity", "job_id", jobID, "reason", importdiag.LogReason(err))
	}
}

// runImportJob transitions the job to running, executes the import, and updates status on completion.
func (h *Handler) runImportJob(parent context.Context, jobID, userID, zipPath string) {
	h.runAcceptedImport(parent, jobID, userID, zipPath, "queued")
}

func (h *Handler) runAcceptedImport(parent context.Context, jobID, userID, zipPath, status string) {
	ctx, err := h.transferWork(dbaccount.InheritWork(h.shutdownCtx, parent), jobID, "data_import", userID, status)
	if err != nil {
		slog.Error("data import job: resolve work", "job_id", jobID, "error", err)
		return
	}

	// Transition to running.
	if _, err := h.DB.Pool.Exec(ctx,
		`UPDATE background_jobs SET status = 'running', updated_at = NOW() WHERE id = $1`, jobID); err != nil {
		// Log but don't abort — import is more important than status tracking.
		slog.Warn("data import job: failed to set status=running", "job_id", jobID, "error", err)
	}

	// Build engine config from handler config.
	engineCfg := dataimport.EngineConfig{
		StorageBackend:  h.Config.StorageBackend,
		LibraryBasePath: h.Config.LibraryBasePath,
		MaxStorageBytes: h.Config.MaxUserStorageBytes,
	}
	engine := &dataimport.Engine{
		Accounts:      h.DB.Accounts,
		DB:            h.DB.Pool,
		SettingsStore: h.Settings,
		Config:        engineCfg,

		MapLayerProxyTarget: h.MapLayerProxyTarget,
	}
	if h.ShadowFS != nil {
		engine.ShadowFS = h.ShadowFS
	}

	src, artifact, legacyPath, err := h.openImportJobSource(ctx, jobID, userID, zipPath)
	if err != nil {
		slog.Error("data import job: open source failed", "job_id", jobID, "error", err)
		if _, dbErr := h.DB.Pool.Exec(ctx,
			`UPDATE background_jobs SET status = 'failed', error = $2, updated_at = NOW(), finished_at = NOW() WHERE id = $1`,
			jobID, fmt.Sprintf("open source: %s", publicerr.Text(err))); dbErr != nil {
			// Log but don't abort — import is more important than status tracking.
			slog.Warn("data import job: failed to set status=failed", "job_id", jobID, "error", dbErr)
		}
		return
	}
	defer src.Close()
	if artifact != nil && h.ArtifactStore != nil {
		defer h.finishImportCleanup(ctx, jobID, userID)
	} else if legacyPath != "" {
		defer os.Remove(legacyPath)
	}

	// Throttle for progress updates: max 1 DB write per second.
	var lastProgress time.Time
	var phasesTotal int
	onProgress := func(ev dataimport.ProgressEvent) {
		now := time.Now()
		if now.Sub(lastProgress) < time.Second {
			return
		}
		lastProgress = now
		if ev.PhasesTotal > 0 {
			phasesTotal = ev.PhasesTotal
		}
		metaJSON, _ := json.Marshal(map[string]any{
			"phase":             ev.Phase,
			"phase_name":        ev.PhaseName,
			"phases_total":      phasesTotal,
			"table":             ev.Table,
			"entities_imported": ev.EntitiesImported,
			"entities_skipped":  ev.EntitiesSkipped,
			"entities_failed":   ev.EntitiesFailed,
			"files_total":       ev.FilesTotal,
			"files_imported":    ev.FilesImported,
			"bytes_imported":    ev.BytesImported,
			"message":           ev.Message,
		})
		phaseName := dataImportJobPhaseName(ev)
		if _, err := h.DB.Pool.Exec(ctx,
			`UPDATE background_jobs
			 SET progress_current = $2, progress_total = $3,
			     phase = $4,
			     metadata = jsonb_set(COALESCE(metadata, '{}'::jsonb), '{import_progress}', $5::jsonb, true),
			     updated_at = NOW()
			 WHERE id = $1`,
			jobID, ev.Phase, phasesTotal, phaseName, metaJSON); err != nil {
			slog.Warn("data import: update progress failed", "job_id", jobID, "error", err)
		}
	}

	result, err := engine.RunImport(ctx, dataimport.ImportInput{
		ActivityImported: h.DB.ActivityImported,
		Source:           src,
		TargetUserID:     userID,
		OnProgress:       onProgress,
	})
	if err != nil {
		slog.Error("data import job failed", "job_id", jobID, "error", err)
		if _, dbErr := h.DB.Pool.Exec(ctx,
			`UPDATE background_jobs SET status = 'failed', error = $2, updated_at = NOW(), finished_at = NOW() WHERE id = $1`,
			jobID, publicerr.Text(err)); dbErr != nil {
			// Log but don't abort — import is more important than status tracking.
			slog.Warn("data import job: failed to set status=failed", "job_id", jobID, "error", dbErr)
		}
		return
	}

	// Store result summary in metadata.
	resultMeta, _ := json.Marshal(map[string]any{
		"phases_completed":  result.PhasesCompleted,
		"entities_imported": result.EntitiesImported,
		"entities_skipped":  result.EntitiesSkipped,
		"entities_failed":   result.EntitiesFailed,
		"warnings":          result.Warnings,
		// A restore that left the archive's workshop records out; the
		// workshop review explains why.
		"workshop_notice": result.WorkshopNotice,
	})
	if _, err := h.DB.Pool.Exec(ctx,
		`UPDATE background_jobs
		 SET status = 'completed', finished_at = NOW(), updated_at = NOW(),
		     metadata = jsonb_set(COALESCE(metadata, '{}'::jsonb), '{import_result}', $2::jsonb, true)
		 WHERE id = $1`,
		jobID, resultMeta); err != nil {
		// Log but don't abort — import is more important than status tracking.
		slog.Warn("data import job: failed to set status=completed", "job_id", jobID, "error", err)
	}

	slog.Info("data import job completed",
		"job_id", jobID,
		"user_id", userID,
		"entities_imported", result.EntitiesImported,
		"entities_skipped", result.EntitiesSkipped,
		"entities_failed", result.EntitiesFailed,
	)
}

func dataImportJobPhaseName(ev dataimport.ProgressEvent) *string {
	var key string
	switch ev.PhaseName {
	case "files":
		key = "data_import_files"
	case "profile":
		key = "data_import_profile"
	case "activities":
		key = "data_import_activities"
	default:
		switch ev.Phase {
		case 0:
			key = "data_import_files"
		case 1:
			key = "data_import_profile"
		case 5:
			key = "data_import_activities"
		case 7:
			key = "data_import_health"
		default:
			key = fmt.Sprintf("data_import_phase_%d", ev.Phase)
		}
	}
	return &key
}

func (h *Handler) openImportJobSource(ctx context.Context, jobID, userID, fallbackPath string) (dataimport.Source, *gdprartifacts.Artifact, string, error) {
	var metadata []byte
	if err := h.DB.Pool.QueryRow(ctx, `SELECT metadata FROM background_jobs WHERE id = $1`, jobID).Scan(&metadata); err != nil {
		return nil, nil, "", fmt.Errorf("load job metadata: %w", err)
	}
	meta, err := gdprartifacts.DecodeJobMetadata(metadata)
	if err != nil {
		return nil, nil, "", fmt.Errorf("decode job metadata: %w", err)
	}
	if meta.Artifact == nil {
		path := meta.LegacyFilePath
		if path == "" {
			path = fallbackPath
		}
		if path == "" {
			return nil, nil, "", fmt.Errorf("import source missing")
		}
		src, err := dataimport.OpenSource(path)
		if err != nil {
			return nil, nil, "", err
		}
		return src, nil, path, nil
	}
	if err := h.checkTransferObjects(userID, jobID, "import", meta.Artifact.Objects); err != nil {
		return nil, nil, "", err
	}
	if h.ArtifactStore == nil {
		return nil, nil, "", fmt.Errorf("artifact store not configured")
	}
	if meta.Artifact.Format == gdprartifacts.ArtifactFormatMultipart {
		src, err := dataimport.NewArtifactMultiPartSource(ctx, h.ArtifactStore, *meta.Artifact)
		if err != nil {
			return nil, nil, "", err
		}
		return src, meta.Artifact, "", nil
	}
	if meta.Artifact.Format != gdprartifacts.ArtifactFormatSingleZIP {
		return nil, nil, "", fmt.Errorf("unsupported import artifact format %q", meta.Artifact.Format)
	}
	if len(meta.Artifact.Objects) != 1 {
		return nil, nil, "", fmt.Errorf("single import artifact has %d objects", len(meta.Artifact.Objects))
	}
	src, err := dataimport.NewArtifactZipSource(ctx, h.ArtifactStore, meta.Artifact.Objects[0])
	if err != nil {
		return nil, nil, "", err
	}
	return src, meta.Artifact, "", nil
}
