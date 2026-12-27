package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/outbound"
)

const maxImportDownload = 100 << 20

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

	if parsedURL.Hostname() == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid format", "")
		return
	}

	// Datei herunterladen (mit Timeout + Size-Limit)
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	client := newImportURLClient(nil, nil)
	defer client.CloseIdleConnections()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid format", "")
		return
	}
	dlResp, err := client.Do(httpReq)
	if errors.Is(err, errImportURLInternal) {
		slog.Warn("import-url: address refused")
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "permission denied", "")
		return
	}
	if err != nil {
		slog.Error("import-url: download failed", "reason", importdiag.LogReason(err))
		httputil.WriteError(w, http.StatusBadGateway, "Download Failed", importdiag.SafeErrorReason(err), "")
		return
	}
	defer dlResp.Body.Close()

	fileBytes, ok := readImportDownload(w, dlResp, maxImportDownload)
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

	h.processDownloadedBytes(w, r, userID, filename, fileBytes)
}

func (h *Handler) processDownloadedBytes(w http.ResponseWriter, r *http.Request, userID, filename string, fileBytes []byte) {
	result, importErr := h.importSingleFile(r.Context(), userID, fileURL, filename, fileBytes, maxImportDownload)
	if importErr != nil {
		fileURL.writeImportFileError(w, r, importErr)
		return
	}

	if result.nonActivityFIT != nil {
		httputil.WriteJSON(w, http.StatusOK, fitImportResponse(*result.nonActivityFIT))
		return
	}

	// Resuming before the first link counts as creation. Other changes to an
	// existing single activity count as duplicates on this endpoint.
	if result.status == "skipped" || !result.multisport && !result.resumeStorage && result.status != "created" {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"status": "duplicate_handled",
		})
		return
	}

	activity := h.importedActivity(r.Context(), userID, result)
	if result.multisport {
		if activity != nil {
			httputil.WriteJSON(w, http.StatusCreated, activity)
		} else {
			httputil.WriteJSON(w, http.StatusCreated, map[string]string{"status": "multisport_imported"})
		}

		return
	}

	httputil.WriteJSON(w, http.StatusCreated, newActivityUploadResponse(activity, result.overlapID))
}

// importURLBlocked holds the classes a file must not be fetched from.
// Transition addresses with a known layout count as their IPv4 address.
// Documentation and benchmark ranges retain their existing treatment.
const importURLBlocked = ^(outbound.Public | outbound.Documentation | outbound.Benchmark)

var errImportURLInternal = errors.New("connection to internal address blocked")

// newImportURLClient returns a client that connects only to addresses allowed
// for file downloads, also after a redirect; otherwise its error is
// errImportURLInternal. Tests replace lookup and dial, nil uses the system's.
func newImportURLClient(lookup outbound.LookupFunc, dial outbound.DialFunc) *http.Client {
	dialer := &outbound.Dialer{
		CheckHost: func(host string, _ uint16) error {
			if host == "localhost" {
				return fmt.Errorf("%w: %s", errImportURLInternal, host)
			}
			return nil
		},
		CheckAddr: func(_ context.Context, host string, _ uint16, addr netip.Addr) error {
			if importURLBlocked.MayReach(addr) {
				return fmt.Errorf("%w: %s at %s", errImportURLInternal, host, addr)
			}
			return nil
		},
		Lookup:  lookup,
		Timeout: 10 * time.Second,
		Dial:    dial,
	}
	return &http.Client{
		Transport: dialer.Transport(),
		CheckRedirect: func(redirectReq *http.Request, via []*http.Request) error {
			if redirectReq.URL.Scheme != "http" && redirectReq.URL.Scheme != "https" {
				return fmt.Errorf("redirect to disallowed scheme blocked")
			}
			if len(via) >= 10 {
				return fmt.Errorf("too many redirects")
			}
			return nil
		},
		Timeout: 30 * time.Second,
	}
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
