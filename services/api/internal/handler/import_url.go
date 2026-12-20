package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/garmin"
	"github.com/skadia-app/skadia/services/api/internal/gpximport"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/tcximport"
)

// importBytesResult holds the outcome of importFileBytes.
type importBytesResult struct {
	Activity          *model.Activity
	OverlapActivityID string
	// Duplicate is true when the file was a duplicate and was handled per the
	// user's conflict strategy. In this case Activity may be nil.
	Duplicate bool
	// Multisport is true when a multi-session FIT file was imported. In this
	// case Activity holds the parent activity.
	Multisport bool
	// MonitoringHandled is true when the file was a non-activity FIT (monitoring,
	// HRV, sleep, course, workout, segment) and was routed to its respective
	// table instead of becoming an activity.
	MonitoringHandled bool
}

// ImportFromURL imports an activity from an external URL.
// A non-2xx download or failed read returns 502. A successful response
// exceeding 100 MiB returns 413, even without a Content-Length header.
// Neither failure reaches the activity parser.
// POST /api/v1/import/from-url
// Body: { "url": "https://example.com/activity.fit" }
func (h *Handler) ImportFromURL(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON", "")
		return
	}

	if req.URL == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid format", "")
		return
	}

	// URL validieren
	parsedURL, err := url.Parse(req.URL)
	if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid format", "")
		return
	}

	// SSRF-Schutz: Interne Netzwerke blocken
	host := parsedURL.Hostname()
	if isInternalHost(host) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "permission denied", "")
		return
	}

	// Datei herunterladen (mit Timeout + Size-Limit)
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	// Sicherer HTTP-Client: verhindert SSRF via Redirects und DNS-Rebinding.
	secureTransport := &http.Transport{
		DialContext: func(dialCtx context.Context, network, addr string) (net.Conn, error) {
			host, port, splitErr := net.SplitHostPort(addr)
			if splitErr != nil {
				return nil, fmt.Errorf("invalid address: %w", splitErr)
			}
			ips, lookupErr := net.DefaultResolver.LookupIPAddr(dialCtx, host)
			if lookupErr != nil {
				return nil, lookupErr
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("no IPs resolved for host")
			}
			for _, ip := range ips {
				if isPrivateIP(ip.IP) {
					return nil, fmt.Errorf("connection to private IP blocked")
				}
			}
			// Bereits aufgelöste IP direkt verwenden — verhindert zweite DNS-Auflösung
			// (TOCTOU-DNS-Rebinding: TTL=0 könnte beim zweiten Lookup eine private IP liefern).
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(dialCtx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
	}
	defer secureTransport.CloseIdleConnections()
	secureClient := &http.Client{
		Transport: secureTransport,
		CheckRedirect: func(redirectReq *http.Request, via []*http.Request) error {
			if redirectReq.URL.Scheme != "http" && redirectReq.URL.Scheme != "https" {
				return fmt.Errorf("redirect to disallowed scheme blocked")
			}
			if isInternalHost(redirectReq.URL.Hostname()) {
				return fmt.Errorf("redirect to internal host blocked")
			}
			if len(via) >= 10 {
				return fmt.Errorf("too many redirects")
			}
			return nil
		},
		Timeout: 30 * time.Second,
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid format", "")
		return
	}
	dlResp, err := secureClient.Do(httpReq)
	if err != nil {
		slog.Error("import-url: download failed", "reason", importdiag.LogReason(err))
		httputil.WriteError(w, http.StatusBadGateway, "Download Failed", importdiag.SafeErrorReason(err), "")
		return
	}
	defer dlResp.Body.Close()

	fileBytes, ok := readImportDownload(w, dlResp, 100<<20)
	if !ok {
		return
	}
	// Prefer the filename supplied by the server.
	filename := path.Base(parsedURL.Path)
	if cd := dlResp.Header.Get("Content-Disposition"); cd != "" {
		if _, params, parseErr := mime.ParseMediaType(cd); parseErr == nil {
			if fn, ok := params["filename"]; ok {
				filename = fn
			}
		}
	}
	if filename == "" || filename == "." {
		filename = "imported.fit"
	}

	result, importErr := h.importFileBytes(r.Context(), userID, fileBytes, filename)
	if importErr != nil {
		writeImportFileError(w, r, importErr)
		return
	}

	if result.MonitoringHandled {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"status":    "completed",
			"data_type": "non_activity",
		})
		return
	}

	if result.Duplicate {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"status": "duplicate_handled",
		})
		return
	}

	if result.Multisport {
		if result.Activity != nil {
			httputil.WriteJSON(w, http.StatusCreated, result.Activity)
		} else {
			httputil.WriteJSON(w, http.StatusCreated, map[string]string{"status": "multisport_imported"})
		}

		return
	}

	httputil.WriteJSON(w, http.StatusCreated, newActivityUploadResponse(result.Activity, result.OverlapActivityID))
}

func writeImportFileError(w http.ResponseWriter, r *http.Request, importErr *importError) {
	switch importErr.kind {
	case importErrQuota:
		writeMediaUploadProblem(w, r, shadowfs.ErrQuotaExceeded)
	case importErrBadFormat:
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", importdiag.SafeErrorReason(importErr), "")
	case importErrParse:
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Parse Error", importdiag.SafeErrorReason(importErr), "")
	case importErrStorage:
		httputil.WriteError(w, http.StatusInternalServerError, "Storage Error", importdiag.SafeErrorReason(importErr), "")
	default:
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", importdiag.SafeErrorReason(importErr), "")
	}
}

type importErrKind int

const (
	importErrGeneral   importErrKind = iota
	importErrBadFormat importErrKind = iota
	importErrParse     importErrKind = iota
	importErrStorage   importErrKind = iota
	importErrQuota     importErrKind = iota
)

type importError struct {
	kind    importErrKind
	message string
}

func (e *importError) Error() string { return e.message }

// importFileBytes parses and persists the given file bytes on behalf of userID.
// Returns (result, nil) on success, or (nil, *importError) on failure.
// When result.Duplicate is true the duplicate was handled and no new activity was created.
func (h *Handler) importFileBytes(ctx context.Context, userID string, fileBytes []byte, filename string) (*importBytesResult, *importError) {
	format := detectFormat(fileBytes, filename)
	if format == "" {
		return nil, &importError{importErrBadFormat, "unsupported format"}
	}

	// Compute SHA256 hash on file bytes before any parsing
	hash := sha256.Sum256(fileBytes)
	hashStr := hex.EncodeToString(hash[:])

	// Route non-activity FIT files (monitoring, HRV, course, workout, segment, ...)
	// before attempting activity parse. Without this, monitoring FITs would be
	// treated as broken activities. Mirrors the pattern in upload.go and hotfolder.go.
	if format == "fit" {
		ftype := garmin.ReadFITFileType(fileBytes)
		handled, routeErr := garmin.RouteFITByType(ctx, h.DB, h.ShadowFS, fileBytes, userID, ftype)
		if routeErr != nil {
			sz := int64(len(fileBytes))
			monTracker := h.DB.NewImportTracker(ctx, userID, "url", filename, &sz, nil, garmin.ImportTypeForFITType(ftype))
			monTracker.Processing(ctx)
			monTracker.SetFileHash(ctx, hashStr)
			monTracker.Error(ctx, routeErr)
			if errors.Is(routeErr, shadowfs.ErrQuotaExceeded) {
				return nil, &importError{importErrQuota, importdiag.SafeErrorReason(routeErr)}
			}
			return nil, &importError{importErrGeneral, importdiag.SafeErrorReason(routeErr)}
		}
		if handled {
			sz := int64(len(fileBytes))
			monTracker := h.DB.NewImportTracker(ctx, userID, "url", filename, &sz, nil, garmin.ImportTypeForFITType(ftype))
			monTracker.Processing(ctx)
			monTracker.SetFileHash(ctx, hashStr)
			monTracker.Completed(ctx, "")
			return &importBytesResult{MonitoringHandled: true}, nil
		}
		// handled==false → activity FIT → continue below
	}

	// Resolve user's conflict strategy for duplicate handling
	var conflictStrategy importer.ConflictStrategy
	if importSettings, settErr := h.DB.GetImportSettings(ctx, userID); settErr == nil && importSettings != nil {
		conflictStrategy = importer.ConflictStrategy(importSettings.ConflictStrategy)
	}

	// For FIT files: try multi-session parsing first to detect multisport activities
	var actData *model.ActivityData
	if format == "fit" {
		sessions, multiErr := fitimport.ParseMultiSessionFIT(fileBytes, filename)
		if multiErr != nil {
			return nil, &importError{importErrParse, importdiag.SafeErrorReason(multiErr)}
		}
		if len(sessions) == 1 {
			actData = sessions[0]
		}
		if len(sessions) >= 2 {
			msSz := int64(len(fileBytes))
			msTracker := h.DB.NewImportTracker(ctx, userID, "url", filename, &msSz, nil, model.ImportTypeActivity)
			msTracker.Processing(ctx)
			msTracker.SetFileHash(ctx, hashStr)

			// Upload file to ShadowFS.
			var msFileID string
			rec, putErr := h.ShadowFS.Put(ctx, shadowfs.FileEntry{
				UserID:      userID,
				FileType:    "activity",
				ContentType: "application/octet-stream",
				FileName:    filename,
				SizeBytes:   int64(len(fileBytes)),
				FileHash:    hashStr,
				Tags:        shadowfs.ActivitySchemaTags(importer.MultisportActivitySchemaTagsInput(format, "url_import", sessions)),
			}, bytes.NewReader(fileBytes))
			if putErr != nil {
				slog.Error("import_url: ShadowFS.Put multisport failed", "reason", importdiag.LogReason(putErr))
				msTracker.Error(ctx, fmt.Errorf("ShadowFS upload: %w", putErr))
				return nil, &importError{importErrStorage, importdiag.SafeErrorReason(putErr)}
			}
			msFileID = rec.ID

			msResult, msErr := h.ImportService.ProcessMultisport(
				ctx, userID, sessions, fileBytes, hashStr,
				msFileID, format, filename,
				importer.ImportMetadata{
					SourcePlatform:   "url",
					ConflictStrategy: conflictStrategy,
				},
			)
			if msErr != nil {
				msTracker.Error(ctx, fmt.Errorf("process multisport: %w", msErr))
				return nil, &importError{importErrGeneral, importdiag.SafeErrorReason(msErr)}
			}
			if msResult.Status == "skipped" {
				msTracker.Skipped(ctx, "duplicate", &msResult.ParentID)
				return &importBytesResult{Duplicate: true}, nil
			}
			msTracker.Completed(ctx, msResult.ParentID)

			parentAct, _ := h.DB.GetActivity(ctx, msResult.ParentID)
			return &importBytesResult{Activity: parentAct, Multisport: true}, nil
		}
	}

	var err error
	switch format {
	case "gpx":
		actData, err = gpximport.ParseGPX(bytes.NewReader(fileBytes), filename)
	case "tcx":
		actData, err = tcximport.ParseTCX(bytes.NewReader(fileBytes), filename)
	}
	if err != nil {
		slog.Error("import_url: parse failed", "format", importdiag.FileFormat(format), "reason", importdiag.LogReason(err))
		return nil, &importError{importErrParse, importdiag.SafeErrorReason(err)}
	}

	actData.FileHash = hashStr

	if actData.SportType == "unknown" {
		slog.Warn("import_url: sport type unknown", "format", importdiag.FileFormat(format))
	}

	// Import tracking
	sz := int64(len(fileBytes))
	tracker := h.DB.NewImportTracker(ctx, userID, "url", filename, &sz, nil, model.ImportTypeActivity)
	tracker.Processing(ctx)
	tracker.SetFileHash(ctx, hashStr)

	overlapID := h.uploadOverlapID(ctx, userID, actData)

	// Delegate duplicate detection + insert to ImportService
	result, processErr := h.ImportService.ProcessActivity(ctx, userID, actData, fileBytes, importer.ImportMetadata{SourcePlatform: "url", ConflictStrategy: conflictStrategy})
	if processErr != nil {
		slog.Error("import_url: process activity failed", "reason", importdiag.LogReason(processErr))
		tracker.Error(ctx, processErr)
		return nil, &importError{importErrGeneral, importdiag.SafeErrorReason(processErr)}
	}

	// enriched/replaced are successful operations — mark as completed
	if !result.ResumeStorage && (result.Status == "enriched" || result.Status == "replaced") {
		slog.Info("import_url: activity enriched/replaced", "id", result.ActivityID, "status", result.Status)
		if result.ShouldPostProcess() {
			if postErr := h.ImportService.PostProcess(ctx, userID, result.ActivityID, actData, "", format, filename, result.Origin()); postErr != nil {
				tracker.Error(ctx, postErr)
				return nil, &importError{importErrGeneral, importdiag.SafeErrorReason(postErr)}
			}
		}
		tracker.Completed(ctx, result.ActivityID)
		return &importBytesResult{Duplicate: true}, nil
	}

	// skipped = true duplicate, no new activity
	if result.Status == "skipped" {
		slog.Info("import_url: duplicate skipped", "id", result.ActivityID)
		tracker.Skipped(ctx, "duplicate", &result.ActivityID)
		return &importBytesResult{Duplicate: true}, nil
	}

	// New activity created: store file via ShadowFS (preferred) or legacy S3, then PostProcess
	contentType := "application/octet-stream"
	if format == "gpx" || format == "tcx" {
		contentType = "application/xml"
	}
	var fileID string
	{
		rec, putErr := h.ShadowFS.Put(ctx, shadowfs.FileEntry{
			UserID:      userID,
			FileType:    "activity",
			ContentType: contentType,
			FileName:    filename,
			SizeBytes:   int64(len(fileBytes)),
			FileHash:    hashStr,
			Tags: shadowfs.ActivitySchemaTags(shadowfs.ActivitySchemaTagsInput{
				Format:         format,
				Source:         "url_import",
				StartedAt:      actData.StartedAt,
				SportType:      actData.SportType,
				SubType:        actData.SubType,
				Title:          actData.Title,
				DistanceM:      actData.DistanceM,
				ElapsedTimeS:   actData.ElapsedTimeS,
				ElevationGainM: actData.ElevationGainM,
				IsElectric:     actData.IsElectric,
				IsIndoor:       actData.IsIndoor,
				IsVirtual:      actData.IsVirtual,
			}),
		}, bytes.NewReader(fileBytes))
		if putErr != nil {
			slog.Error("import_url: ShadowFS.Put failed", "reason", importdiag.LogReason(putErr))
			tracker.Error(ctx, putErr)
			return nil, &importError{importErrStorage, importdiag.SafeErrorReason(putErr)}
		}
		fileID = rec.ID
	}

	if format == "fit" && actData.UserProfileImport != nil {
		if profErr := h.DB.SetUserProfileFieldsIfNull(ctx, userID, actData.UserProfileImport); profErr != nil {
			slog.Warn("import_url: set user profile fields failed", "reason", importdiag.LogReason(profErr))
		}
	}

	activity, getErr := h.DB.GetActivity(ctx, result.ActivityID)
	if getErr != nil || activity == nil {
		slog.Error("import_url: failed to fetch inserted activity", "id", result.ActivityID, "reason", importdiag.LogReason(getErr))
		tracker.Error(ctx, fmt.Errorf("database error"))
		return nil, &importError{importErrGeneral, "database error"}
	}

	if postErr := h.ImportService.PostProcess(ctx, userID, result.ActivityID, actData, fileID, format, filename, result.Origin()); postErr != nil {
		tracker.Error(ctx, postErr)
		return nil, &importError{importErrGeneral, importdiag.SafeErrorReason(postErr)}
	}

	tracker.Completed(ctx, result.ActivityID)

	// Re-fetch full activity for response
	full, err := h.DB.GetActivity(ctx, result.ActivityID)
	if err != nil || full == nil {
		full = activity
	}

	slog.Info("import_url: activity imported", "id", result.ActivityID, "format", importdiag.FileFormat(format))
	return &importBytesResult{Activity: full, OverlapActivityID: overlapID}, nil
}

// isPrivateIP returns true if the given net.IP is in a private/loopback/link-local range.
func isPrivateIP(ip net.IP) bool {
	return isBlockedIP(ip.String())
}

var importURLCGNATRange = func() *net.IPNet {
	_, cidr, _ := net.ParseCIDR("100.64.0.0/10")
	return cidr
}()

// isInternalHost returns true for RFC-1918 / loopback / link-local hosts to
// prevent SSRF attacks. It resolves hostnames to IPs before checking.
func isInternalHost(host string) bool {
	normalized := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if normalized == "" || normalized == "localhost" {
		return true
	}

	// Resolve hostname to IPs and check each resolved address
	ips, err := net.LookupHost(normalized)
	if err != nil {
		// If we can't resolve, also check the raw host string as an IP
		ips = []string{normalized}
	}

	return slices.ContainsFunc(ips, isBlockedIP)
}

// isBlockedIP checks whether a single IP string belongs to a private/loopback/link-local/CGNAT range.
func isBlockedIP(ipStr string) bool {
	// Block IPv4-mapped IPv6 addresses (::ffff:x.x.x.x) — extract the IPv4 part
	if after, ok := strings.CutPrefix(ipStr, "::ffff:"); ok {
		ipStr = after
	}

	ip := net.ParseIP(ipStr)
	if ip == nil {
		return false
	}

	// Explicit zero address
	if ip.Equal(net.IPv4zero) || ipStr == "0.0.0.0" {
		return true
	}

	// Carrier-grade NAT / shared address space (100.64.0.0/10)
	if importURLCGNATRange.Contains(ip) {
		return true
	}

	// Loopback (127.0.0.0/8, ::1)
	if ip.IsLoopback() {
		return true
	}

	// Link-local (169.254.0.0/16, fe80::/10) & multicast
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return true
	}

	// Private (10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, fc00::/7)
	if ip.IsPrivate() {
		return true
	}

	// Unspecified (0.0.0.0, ::)
	if ip.IsUnspecified() {
		return true
	}

	return false
}

func readImportDownload(w http.ResponseWriter, dlResp *http.Response, maxDownload int64) ([]byte, bool) {
	if dlResp.StatusCode < 200 || dlResp.StatusCode >= 300 {
		reason := "network request failed"
		switch dlResp.StatusCode {
		case http.StatusTooManyRequests:
			reason = "rate limited"
		case http.StatusForbidden, http.StatusUnauthorized:
			reason = "permission denied"
		}
		httputil.WriteError(w, http.StatusBadGateway, "Download Failed", reason, "")
		return nil, false
	}
	if dlResp.ContentLength > maxDownload {
		httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Payload Too Large", "file too large", "")
		return nil, false
	}
	// Chunked responses and incorrect lengths still require a bounded read.
	limitedReader := io.LimitReader(dlResp.Body, maxDownload+1)
	fileBytes, err := io.ReadAll(limitedReader)
	if err != nil {
		httputil.WriteError(w, http.StatusBadGateway, "Download Failed", importdiag.SafeErrorReason(err), "")
		return nil, false
	}

	if int64(len(fileBytes)) > maxDownload {
		httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Payload Too Large", "file too large", "")
		return nil, false
	}
	return fileBytes, true
}
