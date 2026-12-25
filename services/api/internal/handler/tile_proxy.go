package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/outbound"
)

// hopByHopHeaders lists headers that must not be forwarded to clients per HTTP/1.1 spec.
var hopByHopHeaders = map[string]bool{
	"Connection":          true,
	"Keep-Alive":          true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Te":                  true,
	"Trailer":             true,
}

// defaultMartinBaseURL is the in-network address of the tile server.
const defaultMartinBaseURL = "http://martin:3000"

// martinBaseURL returns the upstream tile server base URL without a trailing slash.
func (h *Handler) martinBaseURL() string {
	if h.MartinBaseURL != "" {
		return strings.TrimRight(h.MartinBaseURL, "/")
	}
	return defaultMartinBaseURL
}

// martinClient is a reusable HTTP client for proxying tile requests to Martin.
// Timeout is generous because tile rendering for large areas can be slow.
// MaxIdleConnsPerHost is raised to match MapLibre's parallel tile load pattern (8-20+ concurrent).
var martinClient = &http.Client{
	Timeout: 30 * time.Second,
	Transport: &http.Transport{
		MaxIdleConnsPerHost: 32,
	},
}

const (
	martinCatalogCacheTTL            = 30 * time.Second
	martinCatalogMissRefreshCooldown = 2 * time.Second
	martinCatalogProbeTimeout        = 5 * time.Second
	// martinCatalogFailureCooldown suppresses new /catalog fetches after a
	// failed refresh, so an unreachable Martin costs one probe per cooldown
	// instead of one probe per queued tile request.
	martinCatalogFailureCooldown = 5 * time.Second
	martinCatalogMaxBytes        = 1 << 20
)

type martinCatalogCache struct {
	mu          sync.Mutex
	refreshMu   sync.Mutex // serializes /catalog refreshes across concurrent tile requests
	sources     map[string]struct{}
	expiresAt   time.Time
	lastRefresh time.Time
	failedAt    time.Time // time of the last failed refresh
	failErr     error     // error of the last failed refresh
}

// recentFailureLocked reports whether a refresh failed within the failure
// cooldown. When it did, the caller answers from the last snapshot or returns
// the stored error instead of fetching /catalog again. Callers hold mu.
func (c *martinCatalogCache) recentFailureLocked(now time.Time, source string) (handled, allowed bool, err error) {
	if c.failErr == nil || now.Sub(c.failedAt) >= martinCatalogFailureCooldown {
		return false, false, nil
	}
	if c.sources != nil {
		_, ok := c.sources[source]
		return true, ok, nil
	}
	return true, false, c.failErr
}

type parsedTileProxyPath struct {
	isCatalog bool
	source    string
	hasCoords bool
	z, x, y   string
}

// parseTileProxyPath validates that the path after /api/v1/tiles/ matches one of:
//   - "catalog"
//   - "<source>"
//   - "<source>/{z}/{x}/{y}" (with canonical non-negative integer coordinates)
func parseTileProxyPath(raw string) (parsedTileProxyPath, bool) {
	if raw == "" || strings.HasPrefix(raw, "/") || strings.HasSuffix(raw, "/") || strings.Contains(raw, "..") {
		return parsedTileProxyPath{}, false
	}
	if raw == "catalog" {
		return parsedTileProxyPath{isCatalog: true}, true
	}

	parts := strings.Split(raw, "/")
	switch len(parts) {
	case 1:
		if !isSafeMartinSourceSegment(parts[0]) {
			return parsedTileProxyPath{}, false
		}
		return parsedTileProxyPath{source: parts[0]}, true
	case 4:
		if !isSafeMartinSourceSegment(parts[0]) {
			return parsedTileProxyPath{}, false
		}
		if !isCanonicalNonNegativeInt(parts[1]) || !isCanonicalNonNegativeInt(parts[2]) || !isCanonicalNonNegativeInt(parts[3]) {
			return parsedTileProxyPath{}, false
		}
		return parsedTileProxyPath{
			source:    parts[0],
			hasCoords: true,
			z:         parts[1],
			x:         parts[2],
			y:         parts[3],
		}, true
	default:
		return parsedTileProxyPath{}, false
	}
}

func isSafeMartinSourceSegment(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if c <= 0x20 || c >= 0x7f || c == '/' || c == '\\' || c == '?' || c == '#' || c == '%' {
			return false
		}
	}
	return true
}

func isCanonicalNonNegativeInt(s string) bool {
	if s == "" || len(s) > 10 {
		return false
	}
	if len(s) > 1 && s[0] == '0' {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	_, err := strconv.ParseUint(s, 10, 32)
	return err == nil
}

func (p parsedTileProxyPath) upstreamPath() string {
	if p.isCatalog {
		return "/catalog"
	}
	if p.hasCoords {
		return "/" + url.PathEscape(p.source) + "/" + p.z + "/" + p.x + "/" + p.y
	}
	return "/" + url.PathEscape(p.source)
}

func (h *Handler) isAllowedMartinSource(ctx context.Context, source string) (bool, error) {
	now := time.Now()

	h.martinCatalog.mu.Lock()
	cacheFresh := h.martinCatalog.sources != nil && now.Before(h.martinCatalog.expiresAt)
	if cacheFresh {
		if _, ok := h.martinCatalog.sources[source]; ok {
			h.martinCatalog.mu.Unlock()
			return true, nil
		}
		if now.Sub(h.martinCatalog.lastRefresh) < martinCatalogMissRefreshCooldown {
			h.martinCatalog.mu.Unlock()
			return false, nil
		}
	}
	if handled, allowed, err := h.martinCatalog.recentFailureLocked(now, source); handled {
		h.martinCatalog.mu.Unlock()
		return allowed, err
	}
	h.martinCatalog.mu.Unlock()

	// Coalesce concurrent catalog refreshes when TTL expires or on cache miss.
	h.martinCatalog.refreshMu.Lock()
	defer h.martinCatalog.refreshMu.Unlock()

	now = time.Now()
	h.martinCatalog.mu.Lock()
	staleSources := h.martinCatalog.sources
	cacheFresh = staleSources != nil && now.Before(h.martinCatalog.expiresAt)
	if cacheFresh {
		if _, ok := staleSources[source]; ok {
			h.martinCatalog.mu.Unlock()
			return true, nil
		}
		if now.Sub(h.martinCatalog.lastRefresh) < martinCatalogMissRefreshCooldown {
			h.martinCatalog.mu.Unlock()
			return false, nil
		}
	}
	if handled, allowed, err := h.martinCatalog.recentFailureLocked(now, source); handled {
		h.martinCatalog.mu.Unlock()
		return allowed, err
	}
	h.martinCatalog.mu.Unlock()

	// The refresh is shared by every request queued on refreshMu, so it must
	// not be aborted when the requesting client cancels its tile request.
	sources, err := h.fetchMartinTileSources(context.WithoutCancel(ctx))
	if err != nil {
		h.martinCatalog.mu.Lock()
		h.martinCatalog.failedAt = time.Now()
		h.martinCatalog.failErr = err
		h.martinCatalog.mu.Unlock()
		// Fall back to the last known catalog snapshot on transient Martin errors
		// so a brief hiccup does not fail all tile requests with 502.
		if staleSources != nil {
			slog.Warn("tile proxy: martin catalog refresh failed; using cached sources", "err", err)
			_, allowed := staleSources[source]
			return allowed, nil
		}
		return false, err
	}

	refreshedAt := time.Now()
	h.martinCatalog.mu.Lock()
	h.martinCatalog.sources = sources
	h.martinCatalog.expiresAt = refreshedAt.Add(martinCatalogCacheTTL)
	h.martinCatalog.lastRefresh = refreshedAt
	h.martinCatalog.failedAt = time.Time{}
	h.martinCatalog.failErr = nil
	_, allowed := sources[source]
	h.martinCatalog.mu.Unlock()

	return allowed, nil
}

func (h *Handler) fetchMartinTileSources(ctx context.Context) (map[string]struct{}, error) {
	probeCtx, cancel := context.WithTimeout(ctx, martinCatalogProbeTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, h.martinBaseURL()+"/catalog", nil)
	if err != nil {
		return nil, fmt.Errorf("create catalog request: %w", err)
	}
	resp, err := martinClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch martin catalog: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("martin catalog returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, martinCatalogMaxBytes))
	if err != nil {
		return nil, fmt.Errorf("read martin catalog: %w", err)
	}

	var catalog struct {
		Tiles map[string]json.RawMessage `json:"tiles"`
	}
	if err := json.Unmarshal(body, &catalog); err != nil {
		return nil, fmt.Errorf("decode martin catalog: %w", err)
	}

	sources := make(map[string]struct{}, len(catalog.Tiles))
	for name := range catalog.Tiles {
		sources[name] = struct{}{}
	}
	return sources, nil
}

// ProxyMartinTile reverse-proxies tile and catalog requests to the internal Martin tile server.
// The basemap source is answered by the API's tile router (Handler.OfflineMap) when it is set.
// Only `catalog`, `<source>` (TileJSON), and `<source>/{z}/{x}/{y}` for sources listed in
// Martin's `/catalog` are allowed; all other paths return 404.
// It enforces per-user isolation by always overriding the user_id query parameter
// with the authenticated user's ID for every proxied source.
//
// GET /api/v1/tiles/*
func (h *Handler) ProxyMartinTile(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	// Extract and validate the path after /api/v1/tiles/ against the allowlist.
	tilePath := chi.URLParam(r, "*")
	parsed, valid := parseTileProxyPath(tilePath)
	if !valid {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}

	// The basemap is served by the API's own tile router, never by the tile
	// server, even while the tile server still lists a basemap source.
	if h.OfflineMap != nil && !parsed.isCatalog && parsed.source == offlinemap.BasemapSource {
		h.serveBasemap(w, r, parsed)
		return
	}

	if !parsed.isCatalog {
		allowed, err := h.isAllowedMartinSource(r.Context(), parsed.source)
		if err != nil {
			if errors.Is(err, context.Canceled) || r.Context().Err() != nil {
				return
			}
			slog.Error("tile proxy: martin catalog lookup failed", "err", err, "source", parsed.source)
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
			return
		}
		if !allowed {
			http.Error(w, "Not Found", http.StatusNotFound)
			return
		}
	}

	// #4: Always inject the authenticated user_id for every proxied source.
	q := r.URL.Query()
	q.Set("user_id", userID)

	upstream := h.martinBaseURL()
	targetURL := upstream + parsed.upstreamPath()
	if encoded := q.Encode(); encoded != "" {
		targetURL += "?" + encoded
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, targetURL, nil)
	if err != nil {
		slog.Error("tile proxy: failed to create request", "err", outbound.WithoutURL(err))
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	resp, err := martinClient.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) || r.Context().Err() != nil {
			return
		}
		// The address names the account and the position of the tile.
		slog.Error("tile proxy: martin request failed", "err", outbound.WithoutURL(err), "source", parsed.source)
		http.Error(w, "Bad Gateway", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	// #10: Forward all response headers except hop-by-hop headers.
	for key, values := range resp.Header {
		if hopByHopHeaders[http.CanonicalHeaderKey(key)] {
			continue
		}
		for _, v := range values {
			w.Header().Add(key, v)
		}
	}

	contentType := resp.Header.Get("Content-Type")
	isJSON := strings.Contains(contentType, "application/json")

	// #12: Every response gets a `private` Cache-Control because every
	// proxied tile request is scoped to the authenticated user_id.
	// Catalog and TileJSON use `no-cache` so replacing a PMTiles extract
	// immediately updates bounds/maxzoom in browsers.
	// Other statuses (e.g. 204 for an empty tile) must not keep Martin's
	// shareable Cache-Control either.
	switch {
	case resp.StatusCode != http.StatusOK:
		httpcache.Set(w.Header(), httpcache.PrivateRevalidate)
	case isJSON || parsed.isCatalog || !parsed.hasCoords:
		httpcache.Set(w.Header(), httpcache.PrivateRevalidate)
	default:
		httpcache.Set(w.Header(), httpcache.PrivateMaxAge(time.Hour))
	}
	// The response depends on the authenticated user (JWT or API key), so a cache
	// must not serve it to a request carrying different credentials.
	w.Header().Add("Vary", "Authorization")
	w.Header().Add("Vary", "X-API-Key")

	// #2/#9: URL-rewriting for JSON responses (TileJSON, catalog).
	if isJSON {
		// Determine and strictly validate the public base URL; forwarded headers are only
		// honored when the direct peer matched TRUSTED_PROXY_CIDRS so untrusted clients
		// cannot spoof host/scheme values into rewritten TileJSON URLs.
		replacement, baseOK := resolveTileProxyBaseURL(r)
		if !baseOK {
			http.Error(w, "Bad Request", http.StatusBadRequest)
			return
		}

		body, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			slog.Error("tile proxy: failed to read JSON body for rewriting", "err", readErr)
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
			return
		}

		var parsed any
		if unmarshalErr := json.Unmarshal(body, &parsed); unmarshalErr != nil {
			slog.Error("tile proxy: upstream JSON body invalid", "err", unmarshalErr)
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
			return
		}
		rewritten := rewriteMartinJSONURLs(parsed, upstream, replacement)
		encoded, marshalErr := json.Marshal(rewritten)
		if marshalErr != nil {
			slog.Error("tile proxy: failed to marshal rewritten JSON body", "err", marshalErr)
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}

		// Content-Length is now stale — remove it so the client doesn't truncate.
		w.Header().Del("Content-Length")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Add("Vary", "Host")
		if middleware.IsFromTrustedProxy(r.Context()) {
			w.Header().Add("Vary", "X-Forwarded-Host")
			w.Header().Add("Vary", "X-Forwarded-Proto")
		}

		w.WriteHeader(resp.StatusCode)
		if _, copyErr := w.Write(encoded); copyErr != nil {
			slog.Warn("tile proxy: failed to write rewritten JSON body", "err", copyErr)
		}
		return
	}

	w.WriteHeader(resp.StatusCode)

	// #11: Log io.Copy errors.
	if _, copyErr := io.Copy(w, resp.Body); copyErr != nil {
		slog.Warn("tile proxy: failed to copy tile response body", "err", copyErr)
	}
}

func resolveTileProxyBaseURL(r *http.Request) (string, bool) {
	trusted := middleware.IsFromTrustedProxy(r.Context())

	var scheme string
	if trusted {
		if xfp := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); xfp != "" {
			scheme = sanitizeTileProxyScheme(xfp)
		}
	}
	if scheme == "" {
		if r.TLS != nil {
			scheme = "https"
		} else {
			scheme = "http"
		}
	}

	rawHost := ""
	if trusted {
		rawHost = r.Header.Get("X-Forwarded-Host")
	}
	if rawHost == "" {
		rawHost = r.Host
	}
	host, ok := sanitizeTileProxyHost(rawHost)
	if !ok {
		return "", false
	}
	return scheme + "://" + host + "/api/v1/tiles", true
}

func sanitizeTileProxyScheme(raw string) string {
	// X-Forwarded-Proto may contain a comma-separated proxy chain; take the first hop.
	if first, _, ok := strings.Cut(raw, ","); ok {
		raw = first
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "http":
		return "http"
	default:
		return "https"
	}
}

func sanitizeTileProxyHost(raw string) (string, bool) {
	if first, _, ok := strings.Cut(raw, ","); ok {
		raw = first
	}
	host := strings.TrimSpace(raw)
	if host == "" || len(host) > 255 {
		return "", false
	}
	for i := range len(host) {
		c := host[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') &&
			(c < '0' || c > '9') && c != '.' && c != '-' && c != ':' && c != '[' && c != ']' {
			return "", false
		}
	}
	u, err := url.Parse("https://" + host)
	if err != nil || u.Host != host || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	return host, true
}

func rewriteMartinJSONURLs(v any, upstream, replacement string) any {
	switch val := v.(type) {
	case string:
		s := strings.ReplaceAll(val, upstream+"/", replacement+"/")
		return strings.ReplaceAll(s, upstream, replacement)
	case []any:
		for i := range val {
			val[i] = rewriteMartinJSONURLs(val[i], upstream, replacement)
		}
		return val
	case map[string]any:
		for k, elem := range val {
			val[k] = rewriteMartinJSONURLs(elem, upstream, replacement)
		}
		return val
	default:
		return v
	}
}
