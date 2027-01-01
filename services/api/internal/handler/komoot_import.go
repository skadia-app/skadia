package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/komoot"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// --- Request/Response types ---

type KomootLoginRequest struct {
	Email           string `json:"email"`
	Password        string `json:"password"`
	SaveCredentials bool   `json:"save_credentials"` // false = only use for this session, don't store
}

type KomootScanResult struct {
	TourCount      int  `json:"tour_count"`
	RecordedCount  int  `json:"recorded_count"`
	PlannedCount   int  `json:"planned_count"`
	NewCount       int  `json:"new_count"` // tours not yet imported
	HasCredentials bool `json:"has_credentials"`
}

type KomootStartRequest struct {
	ImportRecorded         bool                 `json:"import_recorded"`
	ImportPlanned          bool                 `json:"import_planned"`
	ImportPhotos           bool                 `json:"import_photos"`
	TourIDs                []int64              `json:"tour_ids,omitempty"` // empty = all new
	Options                importOptionsRequest `json:"options"`
	DeleteCredentialsAfter bool                 `json:"delete_credentials_after"` // delete stored credentials after import completes
}

// --- Handlers ---

func (h *Handler) sealKomootPassword(userID, password string) (string, error) {
	return h.secrets().Seal(secretstore.KomootPassword(userID), password)
}

// openKomootPassword decrypts the stored password of the user. It writes the
// error response and returns false on failure.
func (h *Handler) openKomootPassword(w http.ResponseWriter, r *http.Request, userID, stored string) (string, bool) {
	password, err := h.secrets().Open(secretstore.KomootPassword(userID), stored)
	if errors.Is(err, secretstore.ErrNoKey) {
		writeMissingEncryptionKey(w, r)
		return "", false
	}
	if err != nil {
		slog.Error("komoot: decrypt password failed", "user_id", userID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to decrypt credentials", r.URL.Path)
		return "", false
	}
	return password, true
}

// KomootLogin validates Komoot credentials against the API and saves them encrypted.
//
// POST /api/v1/import/komoot/login
func (h *Handler) KomootLogin(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	req, ok := httputil.DecodeJSON[KomootLoginRequest](w, r)
	if !ok {
		return
	}
	if req.Email == "" || req.Password == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "email and password are required", r.URL.Path)
		return
	}

	if !h.requireEncryptionKey(w, r) {
		return
	}

	// Validate credentials against Komoot API
	client, err := komoot.Login(r.Context(), req.Email, req.Password)
	if err != nil {
		slog.Warn("komoot login failed", "user_id", userID, "error", err)
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "invalid_credentials", "error": "Anmeldung bei Komoot fehlgeschlagen. Bitte E-Mail und Passwort prüfen."})
		return
	}

	// Encrypt password for storage
	encPassword, err := h.sealKomootPassword(userID, req.Password)
	if err != nil {
		slog.Error("komoot: encrypt password failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to encrypt password", r.URL.Path)
		return
	}

	// Always save credentials (import goroutine needs them to re-login).
	// If user chose not to persist, delete_credentials_after will clean up post-import.
	if err := h.DB.SaveKomootCredentials(r.Context(), userID, database.KomootCredentials{
		Email:             req.Email,
		EncryptedPassword: encPassword,
		KomootUserID:      client.UserID(),
		SyncEnabled:       req.SaveCredentials,
		ImportPlanned:     true,
		ImportRecorded:    true,
		ImportPhotos:      true,
	}); err != nil {
		slog.Error("komoot: save credentials failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to save credentials", r.URL.Path)
		return
	}

	response := map[string]any{
		"status":            "ok",
		"komoot_user_id":    client.UserID(),
		"credentials_saved": req.SaveCredentials,
	}
	// The sign-in holds even if the tours cannot be counted. Without counts the
	// page scans again and shows what fails there.
	tours, err := client.ListTours(r.Context(), nil)
	var scan KomootScanResult
	if err == nil {
		scan, err = h.countKomootTours(r.Context(), userID, tours)
	}
	if err != nil {
		slog.Warn("komoot: scan after login failed", "error", err)
	} else {
		scan.HasCredentials = req.SaveCredentials
		response["scan"] = scan
	}
	httputil.WriteJSON(w, http.StatusOK, response)
}

// KomootScan re-scans Komoot tours using stored credentials.
//
// POST /api/v1/import/komoot/scan
func (h *Handler) KomootScan(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	creds, err := h.DB.GetKomootCredentials(r.Context(), userID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load credentials", r.URL.Path)
		return
	}
	if creds == nil {
		httputil.WriteJSON(w, http.StatusOK, KomootScanResult{HasCredentials: false})
		return
	}

	password, ok := h.openKomootPassword(w, r, userID, creds.EncryptedPassword)
	if !ok {
		return
	}

	client, err := komoot.Login(r.Context(), creds.Email, password)
	if err != nil {
		slog.Warn("komoot scan: login with stored credentials failed", "user_id", userID, "error", err)
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "invalid_credentials", "error": "Gespeicherte Komoot-Zugangsdaten ungültig. Bitte erneut anmelden."})
		return
	}

	tours, err := client.ListTours(r.Context(), nil)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list tours", r.URL.Path)
		return
	}

	scan, err := h.countKomootTours(r.Context(), userID, tours)
	if err != nil {
		slog.Error("komoot scan: count new tours failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to count tours", r.URL.Path)
		return
	}
	scan.HasCredentials = true

	httputil.WriteJSON(w, http.StatusOK, scan)
}

// countKomootTours counts the tours by type. New are the recorded tours the
// account has no activity for yet and did not delete.
func (h *Handler) countKomootTours(ctx context.Context, userID string, tours []komoot.Tour) (KomootScanResult, error) {
	result := KomootScanResult{TourCount: len(tours)}
	var recorded []komoot.Tour
	for _, t := range tours {
		switch t.Type {
		case "tour_recorded":
			recorded = append(recorded, t)
		case "tour_planned":
			result.PlannedCount++
		}
	}
	result.RecordedCount = len(recorded)
	var err error
	result.NewCount, err = h.DB.CountNewEntries(ctx, userID, database.KomootTour, komoot.ListedTours(recorded))
	return result, err
}

// KomootStartImport starts an async Komoot import job.
//
// POST /api/v1/import/komoot/start
func (h *Handler) KomootStartImport(w http.ResponseWriter, r *http.Request) {
	h.startKomootImport(w, r, komoot.Login)
}

func (h *Handler) startKomootImport(w http.ResponseWriter, r *http.Request, login func(context.Context, string, string) (*komoot.Client, error)) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	req, ok := httputil.DecodeJSON[KomootStartRequest](w, r)
	if !ok {
		return
	}

	options, ok := h.resolveImportOptions(w, r, userID, req.Options)
	if !ok {
		return
	}

	creds, err := h.DB.GetKomootCredentials(r.Context(), userID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load credentials", r.URL.Path)
		return
	}
	if creds == nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "no Komoot credentials stored — login first", r.URL.Path)
		return
	}

	password, ok := h.openKomootPassword(w, r, userID, creds.EncryptedPassword)
	if !ok {
		return
	}

	// Check for already-running import
	alreadyRunning, err := h.DB.HasActiveKomootImportJob(r.Context(), userID)
	if err != nil {
		slog.Error("komoot: check active job failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to check active jobs", r.URL.Path)
		return
	}
	if alreadyRunning {
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "already_running"})
		return
	}

	// Create background job
	entityName := "Komoot Import"
	jobID, err := h.registerJob(r.Context(), userID, "komoot_import", nil, &entityName, 0)
	if err != nil {
		slog.Error("komoot: create background job failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create import job", r.URL.Path)
		return
	}

	deleteCredentialsAfter := shouldDeleteKomootCredentialsAfterImport(req, creds)

	// Run async. The run can be cancelled and stops with the server. Should it
	// fail to end its job, the heartbeat of this instance does that.
	h.goLegacyJob(r.Context(), jobID, "komoot_import", userID, func(bgCtx context.Context) {
		jobs := dbaccount.System(bgCtx, dbaccount.Jobs)
		var report importutil.RunReport
		ran := false
		// Every run ends here, however it went.
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("komoot import: panic", "job_id", jobID, "panic", rec)
				ran = false
			}
			// Credentials first: ending the job can take its retries.
			if deleteCredentialsAfter {
				h.deleteTemporaryKomootCredentials(bgCtx, userID, jobID)
			}
			// A stopped run records why. Any other run without a result only fails.
			stopCode := tasks.LegacyJobStopCode(bgCtx)
			if stopCode == "" && !ran {
				h.failKomootImport(jobID)
				return
			}
			endKomootImport(jobID, func(ctx context.Context) error {
				return h.finishKomootImport(ctx, userID, jobID, stopCode, report)
			})
		}()
		client, err := login(bgCtx, creds.Email, password)
		if err != nil {
			slog.Error("komoot import: login failed", "job_id", jobID, "error", err)
			return
		}

		_ = h.DB.UpdateBackgroundJobPhase(jobs, jobID, "import")

		params := komoot.KomootImportParams{
			DB:            h.DB,
			ShadowFS:      h.ShadowFS,
			ImportService: h.ImportService,
			UserID:        userID,
			BatchID:       jobID,
			TourIDs:       req.TourIDs,
			Options:       options,
			OnProgress: func(current, total int, msg string) {
				updateKomootImportProgress(jobs, h.DB, jobID, current, total)
				slog.Debug("komoot import progress", "job_id", jobID, "current", current, "total", total, "msg", msg)
			},
		}

		add := func(kind string, result *komoot.KomootImportResult, err error) {
			if result == nil {
				result = &komoot.KomootImportResult{}
			}
			report.AddModule(kind, &result.ImportResult, err)
		}
		tourActivityMap := make(map[int64]string)

		// Import recorded activities
		if req.ImportRecorded {
			actImporter := &komoot.ActivitiesImporter{Client: client}
			actResult, err := actImporter.Import(bgCtx, params)
			if err != nil {
				slog.Error("komoot import: activities failed", "job_id", jobID, "reason", importutil.LogReason(err))
			}
			add("activities", actResult, err)
			if actResult != nil {
				maps.Copy(tourActivityMap, actResult.TourActivityMap)
			}
		}

		// Import planned routes
		if req.ImportPlanned {
			routeImporter := &komoot.RoutesImporter{Client: client}
			routeResult, err := routeImporter.Import(bgCtx, params)
			if err != nil {
				slog.Error("komoot import: routes failed", "job_id", jobID, "reason", importutil.LogReason(err))
			}
			add("routes", routeResult, err)
		}

		// Import photos (after activities — needs tourActivityMap)
		if req.ImportPhotos && len(tourActivityMap) > 0 {
			photoImporter := &komoot.PhotosImporter{
				Client:          client,
				TourActivityMap: tourActivityMap,
			}
			photoResult, err := photoImporter.Import(bgCtx, params)
			if err != nil {
				slog.Error("komoot import: photos failed", "job_id", jobID, "reason", importutil.LogReason(err))
			}
			add("media", photoResult, err)
		}

		ran = true

		// Only a run without errors has synced all it was asked for.
		if tasks.LegacyJobStopCode(bgCtx) == "" && len(report.Errors) == 0 {
			if err := h.DB.UpdateKomootLastSync(bgCtx, userID, client.UserID()); err != nil {
				slog.Warn("komoot import: record last sync", "job_id", jobID, "error", err)
			}
		}

		slog.Info("komoot import completed",
			"job_id", jobID,
			"errors", len(report.Errors),
			"tour_activity_map_size", len(tourActivityMap),
		)
	})

	httputil.WriteJSON(w, http.StatusAccepted, map[string]string{"job_id": jobID})
}

// endKomootImport writes how a run ended, with the retries of retryJobEnd: a
// job left "running" blocks further imports of the account. An attempt that
// fails after its write was committed is followed by one that finds the job
// ended, and then nobody is notified.
func endKomootImport(jobID string, write func(context.Context) error) {
	err := retryJobEnd(completeJobPause, func(ctx context.Context) error {
		err := write(ctx)
		if errors.Is(err, database.ErrBackgroundJobNotTransitioned) {
			slog.Warn("komoot import: job had already ended", "job_id", jobID)
			return nil
		}
		return err
	})
	if err != nil {
		slog.Error("komoot import: record job result", "job_id", jobID, "error", err)
	}
}

// failKomootImport ends a run without a result. It notifies nobody.
func (h *Handler) failKomootImport(jobID string) {
	endKomootImport(jobID, func(ctx context.Context) error { return h.DB.FailBackgroundJob(ctx, jobID) })
}

// deleteTemporaryKomootCredentials removes the credentials a run was not to
// keep, also when the run was cancelled or the server stops.
func (h *Handler) deleteTemporaryKomootCredentials(run context.Context, userID, jobID string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(run), completeJobTimeout)
	defer cancel()
	if err := h.DB.DeleteKomootCredentials(ctx, userID); err != nil {
		slog.Error("komoot import: delete credentials failed", "job_id", jobID, "error", err)
		return
	}
	slog.Info("komoot import: credentials deleted after import", "job_id", jobID)
}

// Keep only the public result rows in job metadata. The tour assignment
// and per-file diagnostics belong to the running import.
func (h *Handler) finishKomootImport(ctx context.Context, userID, jobID, stopCode string, report importutil.RunReport) error {
	metadata, err := json.Marshal(map[string]any{"module_results": report.Kinds})
	if err != nil {
		return err
	}
	failed := len(report.Errors) > 0 || stopCode != ""
	return h.DB.CompleteOwnedBackgroundJobWithMetadata(ctx, jobID, userID, "komoot_import", failed, stopCode, metadata, database.CompleteJobOptions{})
}

func shouldDeleteKomootCredentialsAfterImport(req KomootStartRequest, creds *database.KomootCredentials) bool {
	return req.DeleteCredentialsAfter || (creds != nil && !creds.SyncEnabled)
}

type komootProgressUpdater interface {
	UpdateBackgroundJobProgress(ctx context.Context, jobID string, current int64) error
	UpdateBackgroundJobTotal(ctx context.Context, jobID string, total int64) error
}

func updateKomootImportProgress(ctx context.Context, db komootProgressUpdater, jobID string, current, total int) {
	_ = db.UpdateBackgroundJobTotal(ctx, jobID, int64(total))
	_ = db.UpdateBackgroundJobProgress(ctx, jobID, int64(current))
}

// GetKomootImportJob returns the status of a Komoot import job.
//
// GET /api/v1/import/komoot/jobs/{id}
func (h *Handler) GetKomootImportJob(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	jobID := chi.URLParam(r, "id")

	job, err := h.DB.GetKomootImportJob(r.Context(), userID, jobID)
	if httputil.HandleDBErr(w, r, err, "job not found") {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, job)
}

// KomootCredentialsStatus checks if stored Komoot credentials exist for the user.
//
// GET /api/v1/import/komoot/credentials
func (h *Handler) KomootCredentialsStatus(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	creds, err := h.DB.GetKomootCredentials(r.Context(), userID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to check credentials", r.URL.Path)
		return
	}
	if creds != nil && !creds.SyncEnabled {
		if err := h.DB.DeleteKomootCredentials(r.Context(), userID); err != nil {
			slog.Warn("komoot: delete temporary credentials during status check failed", "user_id", userID, "error", err)
		}
		creds = nil
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"has_credentials": creds != nil,
		"email": func() string {
			if creds != nil {
				return creds.Email
			}
			return ""
		}(),
	})
}

// KomootDeleteCredentials removes stored Komoot credentials.
//
// DELETE /api/v1/import/komoot/credentials
func (h *Handler) KomootDeleteCredentials(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	if err := h.DB.DeleteKomootCredentials(r.Context(), userID); err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete credentials", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
