// Package httpfetch is the HTTP client for geodata downloads: source files,
// replication diffs and their state files.
//
// The client
//   - speaks HTTPS only; an http:// URL on an allowed host is requested over
//     https://, because the download servers redirect with http:// locations
//     to paths they serve over https:// as well;
//   - talks only to an allow-list of hosts (on the default HTTPS port unless
//     an entry names another port) and checks the host and port of every
//     redirect hop;
//   - follows at most MaxRedirects redirects in its own loop;
//   - gives up when the response header does not arrive within HeaderTimeout
//     or when the body stalls for IdleTimeout;
//   - can continue a partial download with Range and If-Range (GetRange);
//   - can ask whether a resource changed since a validator (GetIfChanged),
//     where 304 Not Modified is an answer, not an error.
package httpfetch

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Defaults of Options.
const (
	DefaultHeaderTimeout = 30 * time.Second
	DefaultIdleTimeout   = 60 * time.Second
	DefaultMaxRedirects  = 5
	// MetadataLimit caps bodies read by GetMetadata (state files and similar).
	MetadataLimit = 64 << 10
)

var (
	// ErrHostNotAllowed is returned for a URL or redirect location whose host
	// is not on the allow-list.
	ErrHostNotAllowed = errors.New("httpfetch: host not allowed")
	// ErrScheme is returned for a URL that is neither https:// nor http://.
	ErrScheme = errors.New("httpfetch: unsupported URL scheme")
	// ErrTooManyRedirects is returned after MaxRedirects hops.
	ErrTooManyRedirects = errors.New("httpfetch: too many redirects")
	// ErrIdleTimeout is returned when a response body delivers no data for
	// IdleTimeout.
	ErrIdleTimeout = errors.New("httpfetch: download stalled")
	// ErrTooLarge is returned by GetMetadata for a body above MetadataLimit.
	ErrTooLarge = errors.New("httpfetch: metadata body too large")
)

// StatusError is returned for a final response with an unexpected status.
type StatusError struct {
	StatusCode int
	URL        string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("httpfetch: HTTP %d for %s", e.StatusCode, e.URL)
}

// IsNotFound reports whether err is a StatusError with status 404 or 410.
func IsNotFound(err error) bool {
	se, ok := errors.AsType[*StatusError](err)
	return ok && (se.StatusCode == http.StatusNotFound || se.StatusCode == http.StatusGone)
}

// Options configures a Client. Zero durations and counts take the defaults.
type Options struct {
	// AllowedHosts are the hosts the client may talk to (case-insensitive).
	// A bare host name allows only the default HTTPS port 443; "host:port"
	// allows that host on exactly that port (HostOf builds the entry from a
	// URL). An empty list allows no host.
	AllowedHosts  []string
	HeaderTimeout time.Duration
	IdleTimeout   time.Duration
	MaxRedirects  int
	// TLSConfig overrides the TLS configuration (tests trust a local
	// server's certificate with it).
	TLSConfig *tls.Config
}

// Client is safe for concurrent use.
type Client struct {
	hc           *http.Client
	allowed      map[string]bool
	idleTimeout  time.Duration
	maxRedirects int
}

// New builds a Client.
func New(opts Options) *Client {
	if opts.HeaderTimeout <= 0 {
		opts.HeaderTimeout = DefaultHeaderTimeout
	}
	if opts.IdleTimeout <= 0 {
		opts.IdleTimeout = DefaultIdleTimeout
	}
	if opts.MaxRedirects <= 0 {
		opts.MaxRedirects = DefaultMaxRedirects
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = opts.HeaderTimeout
	tr.TLSHandshakeTimeout = opts.HeaderTimeout
	tr.DialContext = (&net.Dialer{Timeout: opts.HeaderTimeout, KeepAlive: 30 * time.Second}).DialContext
	// Transparent decompression would hide Content-Length and break Range.
	tr.DisableCompression = true
	if opts.TLSConfig != nil {
		tr.TLSClientConfig = opts.TLSConfig
	}
	allowed := make(map[string]bool, len(opts.AllowedHosts))
	for _, h := range opts.AllowedHosts {
		if key := allowKey(h); key != "" {
			allowed[key] = true
		}
	}
	return &Client{
		hc: &http.Client{
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		allowed:      allowed,
		idleTimeout:  opts.IdleTimeout,
		maxRedirects: opts.MaxRedirects,
	}
}

// Allowed reports whether rawURL passes the scheme and host check. Callers use
// it for URLs taken from untrusted places (a file header) before storing them.
func (c *Client) Allowed(rawURL string) bool {
	_, err := c.normalize(rawURL)
	return err == nil
}

// HostOf returns the allow-list entry for rawURL: the lower-case host name,
// followed by ":port" when the URL names a port other than the default one of
// its scheme (80 for http://, which the client upgrades, 443 for https://).
// It returns "" when rawURL does not parse. Helper for building allow-lists
// from catalogue URLs.
func HostOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" || port == "443" || (port == "80" && strings.EqualFold(u.Scheme, "http")) {
		return host
	}
	return net.JoinHostPort(host, port)
}

// allowKey normalizes an AllowedHosts entry: lower case, a bare host for the
// default port 443, "host:port" for any other port. It returns "" for an
// empty entry.
func allowKey(entry string) string {
	entry = strings.ToLower(strings.TrimSpace(entry))
	if entry == "" {
		return ""
	}
	host, port, err := net.SplitHostPort(entry)
	if err != nil {
		// No port: a bare host name or IPv6 literal (with or without
		// brackets).
		return strings.Trim(entry, "[]")
	}
	if port == "" || port == "443" {
		return host
	}
	return net.JoinHostPort(host, port)
}

// urlKey is the allow-list key of a normalized https:// URL.
func urlKey(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	if port := u.Port(); port != "" && port != "443" {
		return net.JoinHostPort(host, port)
	}
	return host
}

// normalize checks scheme and host of rawURL and upgrades http:// to https://.
func (c *Client) normalize(rawURL string) (*url.URL, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("httpfetch: parse %q: %w", rawURL, err)
	}
	return c.normalizeURL(u)
}

func (c *Client) normalizeURL(u *url.URL) (*url.URL, error) {
	switch strings.ToLower(u.Scheme) {
	case "https":
	case "http":
		v := *u
		v.Scheme = "https"
		if v.Port() == "80" {
			v.Host = v.Hostname()
			if strings.Contains(v.Host, ":") { // IPv6 literal
				v.Host = "[" + v.Host + "]"
			}
		}
		u = &v
	default:
		return nil, fmt.Errorf("%w: %q", ErrScheme, u.Scheme)
	}
	// The port is part of the check: an allowed host name on another port
	// may be a different service.
	if key := urlKey(u); !c.allowed[key] {
		return nil, fmt.Errorf("%w: %q", ErrHostNotAllowed, key)
	}
	return u, nil
}

// Do sends a request and follows redirects with the client's own loop. The
// headers are sent on every hop. The caller closes the returned body; it
// fails with ErrIdleTimeout when it stalls. Any final status is returned as
// is (redirects excepted); use Get for a 2xx check.
func (c *Client) Do(ctx context.Context, method, rawURL string, header http.Header) (*http.Response, error) {
	u, err := c.normalize(rawURL)
	if err != nil {
		return nil, err
	}
	for hop := 0; ; hop++ {
		resp, err := c.once(ctx, method, u, header)
		if err != nil {
			return nil, err
		}
		if !isRedirect(resp.StatusCode) {
			return resp, nil
		}
		loc := resp.Header.Get("Location")
		resp.Body.Close()
		if loc == "" {
			return nil, fmt.Errorf("httpfetch: redirect %d from %s without Location", resp.StatusCode, u.Redacted())
		}
		if hop+1 > c.maxRedirects {
			return nil, fmt.Errorf("%w: more than %d from %s", ErrTooManyRedirects, c.maxRedirects, rawURL)
		}
		next, err := u.Parse(loc)
		if err != nil {
			return nil, fmt.Errorf("httpfetch: bad redirect location %q: %w", loc, err)
		}
		if u, err = c.normalizeURL(next); err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusSeeOther && method != http.MethodHead {
			method = http.MethodGet
		}
	}
}

func isRedirect(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// once sends one request; the body of the response is guarded by the idle
// timer.
func (c *Client) once(ctx context.Context, method string, u *url.URL, header http.Header) (*http.Response, error) {
	reqCtx, cancel := context.WithCancelCause(ctx)
	req, err := http.NewRequestWithContext(reqCtx, method, u.String(), nil)
	if err != nil {
		cancel(nil)
		return nil, err
	}
	for k, vs := range header {
		req.Header[k] = append([]string(nil), vs...)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		cancel(nil)
		return nil, err
	}
	resp.Body = newIdleBody(resp.Body, c.idleTimeout, reqCtx, cancel)
	return resp, nil
}

// idleBody cancels the request when no data arrives for the idle timeout.
type idleBody struct {
	rc     io.ReadCloser
	ctx    context.Context
	cancel context.CancelCauseFunc
	idle   time.Duration
	timer  *time.Timer
	once   sync.Once
}

func newIdleBody(rc io.ReadCloser, idle time.Duration, ctx context.Context, cancel context.CancelCauseFunc) *idleBody {
	b := &idleBody{rc: rc, ctx: ctx, cancel: cancel, idle: idle}
	b.timer = time.AfterFunc(idle, func() { cancel(ErrIdleTimeout) })
	return b
}

func (b *idleBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if n > 0 {
		b.timer.Reset(b.idle)
	}
	if err != nil && err != io.EOF && errors.Is(context.Cause(b.ctx), ErrIdleTimeout) {
		err = fmt.Errorf("%w (no data for %s)", ErrIdleTimeout, b.idle)
	}
	return n, err
}

func (b *idleBody) Close() error {
	err := b.rc.Close()
	b.once.Do(func() {
		b.timer.Stop()
		b.cancel(nil)
	})
	return err
}

// Get sends a GET and returns the response when its status is 2xx; any
// other final status is closed and returned as *StatusError.
func (c *Client) Get(ctx context.Context, rawURL string) (*http.Response, error) {
	return c.expect2xx(ctx, http.MethodGet, rawURL, nil)
}

// Head sends a HEAD (redirects followed) and returns the response when its
// status is 2xx. Its ContentLength is the announced size, -1 when unknown.
func (c *Client) Head(ctx context.Context, rawURL string) (*http.Response, error) {
	resp, err := c.expect2xx(ctx, http.MethodHead, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	return resp, nil
}

func (c *Client) expect2xx(ctx context.Context, method, rawURL string, header http.Header) (*http.Response, error) {
	resp, err := c.Do(ctx, method, rawURL, header)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		resp.Body.Close()
		return nil, &StatusError{StatusCode: resp.StatusCode, URL: rawURL}
	}
	return resp, nil
}

// Validator is what a server said about the version of a resource: its
// ETag and Last-Modified response headers, as sent. A conditional request
// sends them back.
type Validator struct {
	ETag         string `json:"etag,omitempty"`
	LastModified string `json:"last_modified,omitempty"`
}

// IsZero reports whether v holds neither header.
func (v Validator) IsZero() bool { return v.ETag == "" && v.LastModified == "" }

// ValidatorOf returns the validator headers of a response.
func ValidatorOf(h http.Header) Validator {
	return Validator{ETag: h.Get("ETag"), LastModified: h.Get("Last-Modified")}
}

// Conditional is the outcome of GetIfChanged.
type Conditional struct {
	// Response is the 2xx response (the resource changed, or the request
	// was unconditional); nil when NotModified. The caller closes its body.
	Response *http.Response
	// NotModified reports a 304 Not Modified: the resource still matches
	// the validator sent.
	NotModified bool
	// Validator is the validator of the response. For a 304 that carried
	// none it is the validator sent.
	Validator Validator
}

// GetIfChanged sends a GET conditional on v: If-None-Match with its ETag,
// If-Modified-Since with its LastModified (a server that knows the ETag
// ignores the date). A zero v sends a plain GET. A 304 Not Modified is not
// an error: it returns NotModified. Any other final status outside 2xx is
// closed and returned as *StatusError.
func (c *Client) GetIfChanged(ctx context.Context, rawURL string, v Validator) (Conditional, error) {
	h := http.Header{}
	if v.ETag != "" {
		h.Set("If-None-Match", v.ETag)
	}
	if v.LastModified != "" {
		h.Set("If-Modified-Since", v.LastModified)
	}
	resp, err := c.Do(ctx, http.MethodGet, rawURL, h)
	if err != nil {
		return Conditional{}, err
	}
	switch {
	case resp.StatusCode == http.StatusNotModified && !v.IsZero():
		resp.Body.Close()
		got := ValidatorOf(resp.Header)
		if got.IsZero() {
			got = v
		}
		return Conditional{NotModified: true, Validator: got}, nil
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		resp.Body.Close()
		return Conditional{}, &StatusError{StatusCode: resp.StatusCode, URL: rawURL}
	}
	return Conditional{Response: resp, Validator: ValidatorOf(resp.Header)}, nil
}

// GetMetadata fetches a small document (a state file) and returns its body.
// Bodies above MetadataLimit fail with ErrTooLarge.
func (c *Client) GetMetadata(ctx context.Context, rawURL string) ([]byte, error) {
	resp, err := c.Get(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, MetadataLimit+1))
	if err != nil {
		return nil, err
	}
	if len(body) > MetadataLimit {
		return nil, fmt.Errorf("%w: %s", ErrTooLarge, rawURL)
	}
	return body, nil
}

// Download writes the body of a GET to w and returns the number of bytes
// written. progress (may be nil) is called with (written, total) at most every
// two seconds and once at the end; total is -1 when the server sent no length.
// A body shorter than the announced length is an error.
func (c *Client) Download(ctx context.Context, rawURL string, w io.Writer, progress func(done, total int64)) (int64, error) {
	resp, err := c.Get(ctx, rawURL)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	n, err := copyWithProgress(w, resp.Body, 0, resp.ContentLength, progress)
	if err != nil {
		return n, err
	}
	if resp.ContentLength >= 0 && n != resp.ContentLength {
		return n, fmt.Errorf("httpfetch: short body from %s: %d of %d bytes", rawURL, n, resp.ContentLength)
	}
	return n, nil
}

// copyWithProgress copies src to dst. done counts from base; total is the
// final size (-1 unknown).
func copyWithProgress(dst io.Writer, src io.Reader, base, total int64, progress func(done, total int64)) (int64, error) {
	buf := make([]byte, 256<<10)
	var n int64
	var last time.Time
	for {
		m, rerr := src.Read(buf)
		if m > 0 {
			if _, werr := dst.Write(buf[:m]); werr != nil {
				return n, werr
			}
			n += int64(m)
			if progress != nil && time.Since(last) >= 2*time.Second {
				progress(base+n, total)
				last = time.Now()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return n, rerr
		}
	}
	if progress != nil {
		progress(base+n, total)
	}
	return n, nil
}
