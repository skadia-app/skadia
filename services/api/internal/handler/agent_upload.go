package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agentimport"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

const (
	AgentUploadPath  = "/api/v1/mcp/files"
	uploadsPerAccess = 2
	uploadsPerServer = 4
)

type uploadURLKey struct{}

// Keep the authority the caller reached. Never infer one from a chain of
// forwarded values, and never turn a secure request into a cleartext upload.
func (h *Handler) uploadURL(r *http.Request) string {
	host := r.Host
	configured, err := h.Settings.AppURL()
	if err != nil {
		return ""
	}
	secure := r.TLS != nil || strings.HasPrefix(configured, "https://")
	if len(r.Header.Values("X-Forwarded-Host")) > 1 || len(r.Header.Values("X-Forwarded-Proto")) > 1 {
		return ""
	}
	if !middleware.IsFromTrustedProxy(r.Context()) {
		if !uploadOriginMatches(r, configured) {
			return ""
		}
	} else {
		if value := r.Header.Get("X-Forwarded-Host"); value != "" {
			host = value
		}
		switch strings.ToLower(r.Header.Get("X-Forwarded-Proto")) {
		case "https":
			secure = true
		case "http", "":
		default:
			return ""
		}
	}
	return fileUploadAddress(host, secure)
}

// A proxy outside the trust list can confirm the configured origin but
// cannot supply a different host, port or scheme.
func uploadOriginMatches(r *http.Request, configured string) bool {
	if len(r.Header.Values("Forwarded")) > 0 {
		return false
	}
	host, proto := r.Header.Get("X-Forwarded-Host"), r.Header.Get("X-Forwarded-Proto")
	if host == "" && proto == "" {
		return true
	}
	origin, err := url.Parse(configured)
	return err == nil && strings.EqualFold(r.Host, origin.Host) &&
		(host == "" || strings.EqualFold(host, origin.Host)) &&
		(proto == "" || strings.EqualFold(proto, origin.Scheme)) &&
		(r.TLS == nil || origin.Scheme == "https")
}

func fileUploadAddress(host string, secure bool) string {
	if strings.Contains(host, ",") || strings.HasSuffix(host, ":") {
		return ""
	}
	host, ok := sanitizeTileProxyHost(host)
	if !ok {
		return ""
	}
	address, err := url.Parse("http://" + host)
	if err != nil {
		return ""
	}
	if strings.ContainsAny(host, "[]") || strings.Count(host, ":") > 1 {
		ip, err := netip.ParseAddr(address.Hostname())
		if err != nil || !ip.Is6() || !strings.HasPrefix(host, "[") {
			return ""
		}
	}
	if port := address.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return ""
		}
	}
	if secure {
		address.Scheme = "https"
	}
	address.Path = AgentUploadPath
	return address.String()
}

func (h *Handler) uploadLimit() int64 {
	return min(h.effectiveMaxUploadBytes(defaultActivityUploadLimit), agentimport.MaxUnpacked)
}

func (h *Handler) PrepareUpload(secret []byte) func(context.Context, string) (any, error) {
	return func(ctx context.Context, user string) (any, error) {
		address, _ := ctx.Value(uploadURLKey{}).(string)
		if address == "" {
			return nil, agent.ToolInputError("the upload address is ambiguous. Check the installation address and trusted proxy settings")
		}
		grant := middleware.UploadGrant{User: user, Access: agent.AccessFrom(ctx).ExternalID(), Key: middleware.GetAPIKeyID(ctx), Expires: time.Now().UTC().Add(time.Hour).Truncate(time.Second)}
		formats := agent.UploadFormats(agent.AccessRightsFrom(ctx))
		if len(secret) == 0 || len(formats) == 0 || user != middleware.GetUserID(ctx) || grant.Key == "" || grant.Access != middleware.GetAPIKeyAccessID(ctx) {
			return nil, agent.ErrToolForbidden
		}
		return map[string]any{
			"url": address, "token": middleware.SignUpload(secret, grant), "expires_at": grant.Expires,
			"max_upload_bytes": h.uploadLimit(), "max_unpacked_bytes": formats, "max_files": database.MaxAgentFiles, "max_total_bytes": database.MaxAgentFilesBytes,
			"parallel_uploads": uploadsPerAccess, "recording_points": agentimport.MaxRecordingPoints, "route_bytes": routing.MaxGPXFileBytes, "route_points": routing.MaxGPXFilePoints,
			"curl":         "curl -q --max-redirs 0 --fail-with-body -H 'Authorization: Upload TOKEN' --data-binary @FILE '" + address + "'",
			"instructions": "Replace TOKEN and FILE. Never follow redirects. Retry busy later. For storage_full, use the uploaded files first and allow 15 minutes after use. Unused files expire after 24 hours.",
		}, nil
	}
}

type uploadPlaces struct {
	mu     sync.Mutex
	total  int
	active map[string]int
}

func (p *uploadPlaces) take(access string) func() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.total >= uploadsPerServer || p.active[access] >= uploadsPerAccess {
		return nil
	}
	if p.active == nil {
		p.active = make(map[string]int)
	}
	p.active[access]++
	p.total++
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.total--
		p.active[access]--
		if p.active[access] == 0 {
			delete(p.active, access)
		}
	}
}

func (h *Handler) ReceiveAgentFile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	grant := middleware.UploadFrom(ctx)
	fail := func(status int, code string) { httputil.WriteJSONNoCache(w, status, map[string]string{"error": code}) }
	if grant.User == "" || !h.Settings.APIKeysEnabled() {
		fail(403, "upload_forbidden")
		return
	}
	release := h.uploadPlaces.take(grant.Access)
	if release == nil {
		w.Header().Set("Retry-After", "5")
		fail(429, "busy")
		return
	}
	defer release()
	current := func(access *database.ExternalAccess) bool {
		return grant.Key == access.KeyID && time.Now().Before(grant.Expires) && len(agent.UploadFormats(agent.ExternalRights(access))) > 0
	}
	if err := h.DB.CheckUploadAccess(ctx, grant.User, grant.Access, current); err != nil {
		if errors.Is(err, database.ErrImportAccessEnded) {
			fail(403, "upload_forbidden")
		} else {
			fail(503, "unavailable")
		}
		return
	}
	raw, ok := h.readAgentFile(w, r, grant.Expires, fail)
	if !ok {
		return
	}
	if !h.Settings.APIKeysEnabled() {
		fail(403, "upload_forbidden")
		return
	}
	var refused error
	right := func(format string, size int) database.ImportRight {
		return func(access *database.ExternalAccess) bool {
			if !current(access) {
				return false
			}
			limit, ok := agent.UploadFormats(agent.ExternalRights(access))[format]
			switch {
			case !ok:
				refused = importutil.ErrUnsupportedFormat
			case size > limit:
				refused = importdiag.ErrFileTooLarge
			default:
				return true
			}
			return false
		}
	}
	file, err := agentimport.StoreFile(ctx, h.DB, grant.User, grant.Access, right, raw)
	if errors.Is(err, database.ErrImportAccessEnded) && refused != nil {
		err = refused
	}
	switch {
	case errors.Is(err, importdiag.ErrFileTooLarge):
		fail(413, "too_large")
	case errors.Is(err, importutil.ErrUnsupportedFormat):
		fail(415, "unsupported_format")
	case errors.Is(err, database.ErrImportAccessEnded):
		fail(403, "upload_forbidden")
	case errors.Is(err, database.ErrAgentFilesFull):
		fail(409, "storage_full")
	case err != nil:
		fail(503, "unavailable")
	default:
		httputil.WriteJSONNoCache(w, 200, map[string]any{"file_id": file.ID, "size_bytes": len(file.Content), "format": file.Format})
	}
}

func (h *Handler) readAgentFile(w http.ResponseWriter, r *http.Request, expires time.Time, fail func(int, string)) ([]byte, bool) {
	limit := h.uploadLimit()
	if r.ContentLength > limit {
		fail(413, "too_large")
		return nil, false
	}
	httputil.AcceptUploadWithin(w, r, min(20*time.Minute, time.Until(expires)))
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		if errors.Is(err, httputil.ErrUploadStalled) {
			fail(httputil.UploadStalledStatus, httputil.UploadStalledCode)
		} else if _, large := errors.AsType[*http.MaxBytesError](err); large {
			fail(413, "too_large")
		} else {
			fail(400, "unreadable")
		}
		return nil, false
	}

	return raw, true
}
