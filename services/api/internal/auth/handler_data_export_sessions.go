package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

const dataExportDownloadSessionCookie = "skadia_gdpr_download"
const dataExportDownloadSessionTTL = time.Minute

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
	artifact, responseStatus, errorCode := downloadSessionArtifact(status, metadata)
	if responseStatus != http.StatusOK {
		httputil.WriteJSONNoCache(w, responseStatus, map[string]string{"error": errorCode})
		return
	}

	allowedRefs, err := selectDownloadSessionObjects(*artifact, req.Single, req.Part, req.All)
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusBadRequest, map[string]string{"error": "invalid_part"})
		return
	}
	if err := h.checkTransferObjects(userID, jobID, "export", allowedRefs); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusGone, map[string]string{"error": "artifact_unavailable"})
		return
	}
	for _, ref := range allowedRefs {
		stat, err := h.ArtifactStore.Stat(ctx, ref)
		if err != nil || stat.State != gdprartifacts.ObjectPresent {
			httputil.WriteJSONNoCache(w, http.StatusGone, map[string]string{"error": "artifact_unavailable"})
			return
		}
	}

	// Keep object-store I/O outside the row lock. Merge into the latest owned
	// job metadata only after checking that the selected objects still match.
	tx, err := h.DB.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "session_failed"})
		return
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx,
		`SELECT status, COALESCE(metadata, '{}'::jsonb)
		 FROM background_jobs
		 WHERE id = $1 AND user_id = $2 AND job_type = 'gdpr_export'
		 FOR UPDATE`, jobID, userID).Scan(&status, &metadata); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	artifact, responseStatus, errorCode = downloadSessionArtifact(status, metadata)
	if responseStatus != http.StatusOK {
		httputil.WriteJSONNoCache(w, responseStatus, map[string]string{"error": errorCode})
		return
	}
	currentRefs, err := selectDownloadSessionObjects(*artifact, req.Single, req.Part, req.All)
	if err != nil || !slices.Equal(allowedRefs, currentRefs) {
		httputil.WriteJSONNoCache(w, http.StatusGone, map[string]string{"error": "artifact_unavailable"})
		return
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
	if _, err := tx.Exec(ctx, `UPDATE background_jobs SET metadata=$3::jsonb, updated_at=updated_at WHERE id=$1 AND user_id=$2 AND job_type='gdpr_export'`, jobID, userID, string(updated)); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "session_failed"})
		return
	}
	if err := tx.Commit(ctx); err != nil {
		httputil.WriteJSONNoCache(w, http.StatusInternalServerError, map[string]string{"error": "session_failed"})
		return
	}

	h.setRequestSchemeCookie(w, r, dataExportDownloadCookie(rawSecret, expiresAt))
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

func downloadSessionArtifact(status string, metadata []byte) (*gdprartifacts.Artifact, int, string) {
	if status != "completed" && status != "failed" {
		return nil, http.StatusConflict, "not_completed"
	}
	meta, err := gdprartifacts.DecodeJobMetadata(metadata)
	if err != nil || meta.Artifact == nil {
		return nil, http.StatusNotFound, "not_found"
	}
	if !time.Now().Before(meta.Artifact.ExpiresAt) {
		return nil, http.StatusGone, "file_expired"
	}
	return meta.Artifact, http.StatusOK, ""
}

func (h *Handler) consumeDataExportDownloadSession(ctx context.Context, jobID, sessionID, rawSecret, objectName string) (gdprartifacts.ObjectRef, bool, int, string) {
	return h.resolveDataExportDownloadSession(ctx, jobID, sessionID, rawSecret, objectName, true)
}

func (h *Handler) resolveDataExportDownloadSession(ctx context.Context, jobID, sessionID, rawSecret, objectName string, markUsed bool) (gdprartifacts.ObjectRef, bool, int, string) {
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
	tx, err := h.DB.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return gdprartifacts.ObjectRef{}, false, http.StatusInternalServerError, "download_session_invalid"
	}
	defer tx.Rollback(ctx)

	var owner string
	var metadata []byte
	if err := tx.QueryRow(ctx,
		`SELECT user_id, COALESCE(metadata, '{}'::jsonb)
		 FROM background_jobs
		 WHERE id = $1 AND job_type = 'gdpr_export'
		 FOR UPDATE`,
		jobID).Scan(&owner, &metadata); err != nil {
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
	if h.DB.Accounts.Enabled() && session.UserID != owner {
		_ = h.DB.Accounts.WorkConflict()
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
	if h.checkTransferObjects(owner, jobID, "export", []gdprartifacts.ObjectRef{ref}) != nil || ref.Role != allowed.Role || ref.SHA256 != allowed.SHA256 || ref.SizeBytes != allowed.SizeBytes {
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

// dataExportDownloadCookie describes the download-session cookie. It is only
// read back on the origin of the request that set it, so it goes through
// setRequestSchemeCookie.
func dataExportDownloadCookie(secret string, expires time.Time) authCookie {
	return authCookie{
		name:     dataExportDownloadSessionCookie,
		value:    secret,
		path:     "/api/v1/downloads/gdpr/data-export/",
		sameSite: http.SameSiteLaxMode,
		maxAge:   int(dataExportDownloadSessionTTL.Seconds()),
		expires:  expires,
	}
}

// clearedDataExportDownloadCookie describes the deletion of the
// download-session cookie: empty value, Max-Age=0 and the Unix epoch as its
// Expires date.
func clearedDataExportDownloadCookie() authCookie {
	return dataExportDownloadCookie("", time.Unix(0, 0)).cleared()
}
