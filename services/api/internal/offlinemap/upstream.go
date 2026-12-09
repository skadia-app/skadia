package offlinemap

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/enrichment/geocoding"
)

const (
	// DefaultUpstreamSlots is the number of concurrent requests a process
	// sends to the upstream build host, shared by builds and plan estimates.
	DefaultUpstreamSlots = 4
	// UpstreamSearchDays is how many days back from today (UTC) the build
	// resolution probes; today counts as day 0.
	UpstreamSearchDays = 14
	// LatestReuse is how long a resolved newest build is reused without a
	// new walk over the days; a 404 for it ends the reuse at once.
	LatestReuse = time.Hour

	defaultBackoffBase  = 30 * time.Second
	defaultBackoffMax   = 15 * time.Minute
	defaultMaxAttempts  = 6
	defaultStallTimeout = 60 * time.Second
)

var (
	// ErrBuildGone is returned when the upstream answers 404 for a build, or
	// when the build's file changed between two requests (another size or
	// entity tag). The cell fails with upstream_build_gone; the next run
	// resolves the build again.
	ErrBuildGone = errors.New("offlinemap: upstream build is gone")
	// ErrUpstreamUnavailable is returned when the upstream keeps failing
	// (429, 5xx or transport errors) after the backoff, or answers with an
	// unexpected status.
	ErrUpstreamUnavailable = errors.New("offlinemap: upstream unavailable")
	// ErrNoBuild is returned when no build is served within the last
	// UpstreamSearchDays days.
	ErrNoBuild = errors.New("offlinemap: no upstream build served")
)

// UpstreamConfig configures the client of the upstream build host.
type UpstreamConfig struct {
	// BaseURL is OFFLINE_MAP_UPSTREAM_URL; a build is <BaseURL>/<YYYYMMDD>.pmtiles.
	BaseURL string
	// Client sends the requests; nil uses a client with dial, TLS and
	// response header timeouts. A whole-request timeout must not be set:
	// tile data streams for minutes. Stalled bodies are cut by StallTimeout.
	Client *http.Client
	// UserAgent defaults to the project's user agent (Skadia/<version>).
	UserAgent string
	// Slots bounds concurrent requests (default DefaultUpstreamSlots).
	Slots int
	// Now defaults to time.Now; build ids are UTC dates.
	Now func() time.Time
	// Sleep waits between attempts (default: a timer honouring ctx).
	Sleep func(ctx context.Context, d time.Duration) error
	// BackoffBase and BackoffMax shape the backoff after 429 and 5xx
	// without Retry-After: BackoffBase doubling up to BackoffMax.
	BackoffBase, BackoffMax time.Duration
	// MaxAttempts is the number of failed attempts after which a request
	// fails with ErrUpstreamUnavailable (default 6).
	MaxAttempts int
	// StallTimeout cuts a response body that delivers no byte for this
	// long; the read resumes with a new range request (default 60 s).
	StallTimeout time.Duration
}

// Upstream is the client of the upstream build host. One instance per
// process: its slots are the process-wide limit of concurrent upstream
// requests, shared by builds and plan estimates.
type Upstream struct {
	base      string
	client    *http.Client
	userAgent string
	slots     chan struct{}
	now       func() time.Time
	sleep     func(ctx context.Context, d time.Duration) error
	backoff   [2]time.Duration
	attempts  int
	stall     time.Duration

	mu       sync.Mutex
	latest   string
	latestAt time.Time
}

// NewUpstream returns a client for cfg.
func NewUpstream(cfg UpstreamConfig) (*Upstream, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("offlinemap: upstream base URL %q must be an http(s) URL without query or fragment", cfg.BaseURL)
	}
	up := &Upstream{
		base:      base,
		client:    cfg.Client,
		userAgent: cfg.UserAgent,
		now:       cfg.Now,
		sleep:     cfg.Sleep,
		backoff:   [2]time.Duration{cfg.BackoffBase, cfg.BackoffMax},
		attempts:  cfg.MaxAttempts,
		stall:     cfg.StallTimeout,
	}
	if up.client == nil {
		up.client = &http.Client{Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   30 * time.Second,
			ResponseHeaderTimeout: 60 * time.Second,
			IdleConnTimeout:       90 * time.Second,
			MaxIdleConnsPerHost:   DefaultUpstreamSlots,
			ForceAttemptHTTP2:     true,
		}}
	}
	if up.userAgent == "" {
		up.userAgent = geocoding.CurrentUserAgent()
	}
	slots := cfg.Slots
	if slots <= 0 {
		slots = DefaultUpstreamSlots
	}
	up.slots = make(chan struct{}, slots)
	if up.now == nil {
		up.now = time.Now
	}
	if up.sleep == nil {
		up.sleep = sleepContext
	}
	if up.backoff[0] <= 0 {
		up.backoff[0] = defaultBackoffBase
	}
	if up.backoff[1] <= 0 {
		up.backoff[1] = defaultBackoffMax
	}
	if up.attempts <= 0 {
		up.attempts = defaultMaxAttempts
	}
	if up.stall <= 0 {
		up.stall = defaultStallTimeout
	}
	return up, nil
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// BuildURL returns the URL of a build.
func (u *Upstream) BuildURL(build string) string { return u.base + "/" + build + ".pmtiles" }

// acquire takes one of the process's upstream slots; waiters are served in
// arrival order.
func (u *Upstream) acquire(ctx context.Context) error {
	select {
	case u.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (u *Upstream) release() { <-u.slots }

// SeedLatest sets the newest served build known from elsewhere (the stored
// latest_build and latest_checked_at), so a fresh process need not walk the
// days within LatestReuse.
func (u *Upstream) SeedLatest(build string, checkedAt time.Time) {
	if !ValidBuild(build) {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if checkedAt.After(u.latestAt) {
		u.latest, u.latestAt = build, checkedAt
	}
}

// LatestKnown returns the newest served build found by the last walk and
// when it was found, for storing it.
func (u *Upstream) LatestKnown() (build string, checkedAt time.Time, ok bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.latest, u.latestAt, u.latest != ""
}

// forget ends the reuse of build after it answered 404.
func (u *Upstream) forget(build string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.latest == build {
		u.latest, u.latestAt = "", time.Time{}
	}
}

// Served reports whether the upstream serves build now (HEAD 200). A 404 is
// false without error.
func (u *Upstream) Served(ctx context.Context, build string) (bool, error) {
	if !ValidBuild(build) {
		return false, fmt.Errorf("offlinemap: invalid build id %q", build)
	}
	resp, err := u.do(ctx, http.MethodHead, build, nil)
	if errors.Is(err, ErrBuildGone) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	resp.Body.Close()
	u.release()
	return true, nil
}

// Latest returns the newest served build: the reused one while it is younger
// than LatestReuse and a HEAD shows it still served, else the first served
// day walking back from today (UTC) for at most UpstreamSearchDays days.
func (u *Upstream) Latest(ctx context.Context) (string, error) {
	u.mu.Lock()
	cached, at := u.latest, u.latestAt
	u.mu.Unlock()
	if cached != "" && u.now().Sub(at) < LatestReuse {
		ok, err := u.Served(ctx, cached)
		if err != nil {
			return "", err
		}
		if ok {
			return cached, nil
		}
	}
	today := u.now().UTC()
	for offset := 0; offset <= UpstreamSearchDays; offset++ {
		build := today.AddDate(0, 0, -offset).Format("20060102")
		ok, err := u.Served(ctx, build)
		if err != nil {
			return "", err
		}
		if ok {
			u.mu.Lock()
			u.latest, u.latestAt = build, u.now()
			u.mu.Unlock()
			return build, nil
		}
	}
	return "", fmt.Errorf("%w within the last %d days", ErrNoBuild, UpstreamSearchDays)
}

// Resolution is the result of Resolve.
type Resolution struct {
	// Build is the newest served Monday build, else the newest served
	// build: the target for a move.
	Build string
	// Latest is the newest served build (for area refreshes and stored as
	// latest_build).
	Latest string
}

// Resolve returns the newest served Monday build when one is served within
// the last UpstreamSearchDays days, else the newest served build.
func (u *Upstream) Resolve(ctx context.Context) (Resolution, error) {
	latest, err := u.Latest(ctx)
	if err != nil {
		return Resolution{}, err
	}
	res := Resolution{Build: latest, Latest: latest}
	day, _ := time.Parse("20060102", latest)
	if day.Weekday() == time.Monday {
		return res, nil
	}
	oldest := u.now().UTC().AddDate(0, 0, -UpstreamSearchDays).Format("20060102")
	// Days newer than latest are not served (the walk found none), so only
	// older Mondays can be.
	for d := day.AddDate(0, 0, -1); d.Format("20060102") >= oldest; d = d.AddDate(0, 0, -1) {
		if d.Weekday() != time.Monday {
			continue
		}
		build := d.Format("20060102")
		ok, err := u.Served(ctx, build)
		if err != nil {
			return Resolution{}, err
		}
		if ok {
			res.Build = build
			return res, nil
		}
	}
	return res, nil
}

// statusError is a non-2xx answer.
type statusError struct {
	status     int
	retryAfter time.Duration
}

func (e *statusError) Error() string {
	return "offlinemap: upstream answered " + strconv.Itoa(e.status)
}

func retryable(status int) bool {
	return status == http.StatusTooManyRequests || status >= 500
}

// do sends one request with a slot held, retrying 429, 5xx and transport
// errors with backoff. On success the slot stays held: the caller closes the
// body and calls u.release. rng is the requested byte range [off, off+n).
func (u *Upstream) do(ctx context.Context, method, build string, rng *[2]int64) (*http.Response, error) {
	var failures int
	for {
		resp, err := u.once(ctx, method, build, rng)
		if err == nil {
			return resp, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// A missing build and a host ignoring ranges are final.
		if errors.Is(err, ErrBuildGone) || errors.Is(err, ErrUpstreamUnavailable) {
			return nil, err
		}
		var se *statusError
		if errors.As(err, &se) && !retryable(se.status) {
			return nil, err
		}
		failures++
		if failures >= u.attempts {
			return nil, fmt.Errorf("%w: %d failed attempts: %w", ErrUpstreamUnavailable, failures, err)
		}
		if err := u.sleep(ctx, u.backoffFor(failures, se)); err != nil {
			return nil, err
		}
	}
}

// backoffFor returns the wait after the n-th failure: Retry-After when the
// answer carried one, else BackoffBase doubling, both capped at BackoffMax.
func (u *Upstream) backoffFor(n int, se *statusError) time.Duration {
	if se != nil && se.retryAfter > 0 {
		return min(se.retryAfter, u.backoff[1])
	}
	d := u.backoff[0]
	for i := 1; i < n && d < u.backoff[1]; i++ {
		d *= 2
	}
	return min(d, u.backoff[1])
}

func (u *Upstream) once(ctx context.Context, method, build string, rng *[2]int64) (*http.Response, error) {
	if err := u.acquire(ctx); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u.BuildURL(build), nil)
	if err != nil {
		u.release()
		return nil, err
	}
	req.Header.Set("User-Agent", u.userAgent)
	req.Header.Set("Accept-Encoding", "identity")
	if rng != nil {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(rng[0], 10)+"-"+strconv.FormatInt(rng[0]+rng[1]-1, 10))
	}
	resp, err := u.client.Do(req)
	if err != nil {
		u.release()
		return nil, err
	}
	want := http.StatusOK
	if rng != nil {
		want = http.StatusPartialContent
	}
	if resp.StatusCode == want {
		return resp, nil
	}
	drainClose(resp.Body)
	u.release()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		u.forget(build)
		return nil, fmt.Errorf("%w: %s answered %d", ErrBuildGone, build, resp.StatusCode)
	case rng != nil && resp.StatusCode == http.StatusRequestedRangeNotSatisfiable:
		// Ranges are only asked inside the file read at open: the build
		// was replaced by a shorter file.
		return nil, fmt.Errorf("%w: %s answered %d for bytes from %d", ErrBuildGone, build, resp.StatusCode, rng[0])
	case rng != nil && resp.StatusCode == http.StatusOK:
		// The host ignored the range: reading on would fetch the whole
		// planet. Not retried.
		return nil, fmt.Errorf("%w: range requests not honoured", ErrUpstreamUnavailable)
	}
	return nil, &statusError{status: resp.StatusCode, retryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), u.now())}
}

// drainClose reads a little of an unwanted body so the connection can be
// reused, then closes it.
func drainClose(body io.ReadCloser) {
	_, _ = io.CopyN(io.Discard, body, 4<<10)
	_ = body.Close()
}

func parseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if s, err := strconv.Atoi(v); err == nil {
		if s < 0 {
			return 0
		}
		return time.Duration(s) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}

// remoteFile is one upstream build as a source backend. Every response must
// report the same total size and (when the host sends one) entity tag as the
// first; otherwise the build changed and reading fails with ErrBuildGone.
type remoteFile struct {
	u     *Upstream
	build string

	mu   sync.Mutex
	size int64
	etag string
}

// get requests [off, off+n) and checks the answer; it returns the number of
// bytes the answer carries (less than n only at the end of the file). The
// slot stays held.
func (f *remoteFile) get(ctx context.Context, off, n int64) (*http.Response, int64, error) {
	resp, err := f.u.do(ctx, http.MethodGet, f.build, &[2]int64{off, n})
	if err != nil {
		return nil, 0, err
	}
	got, err := f.check(resp, off, n)
	if err != nil {
		drainClose(resp.Body)
		f.u.release()
		return nil, 0, err
	}
	return resp, got, nil
}

func (f *remoteFile) check(resp *http.Response, off, n int64) (int64, error) {
	start, end, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
	if !ok || start != off || end > off+n-1 || (end < off+n-1 && end != total-1) {
		return 0, fmt.Errorf("%w: unexpected content range %q for bytes %d-%d", ErrUpstreamUnavailable, resp.Header.Get("Content-Range"), off, off+n-1)
	}
	etag := resp.Header.Get("ETag")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.size == 0 {
		f.size, f.etag = total, etag
	} else if total != f.size || (etag != "" && f.etag != "" && etag != f.etag) {
		return 0, fmt.Errorf("%w: build %s changed (size %d, now %d)", ErrBuildGone, f.build, f.size, total)
	}
	return end - start + 1, nil
}

// parseContentRange parses "bytes <start>-<end>/<total>".
func parseContentRange(v string) (start, end, total int64, ok bool) {
	rest, found := strings.CutPrefix(v, "bytes ")
	if !found {
		return 0, 0, 0, false
	}
	r, t, found := strings.Cut(rest, "/")
	if !found {
		return 0, 0, 0, false
	}
	s, e, found := strings.Cut(r, "-")
	if !found {
		return 0, 0, 0, false
	}
	var err1, err2, err3 error
	start, err1 = strconv.ParseInt(s, 10, 64)
	end, err2 = strconv.ParseInt(e, 10, 64)
	total, err3 = strconv.ParseInt(t, 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || start < 0 || end < start || total <= end {
		return 0, 0, 0, false
	}
	return start, end, total, true
}

// readAt reads exactly len(p) bytes at off.
func (f *remoteFile) readAt(ctx context.Context, p []byte, off int64) error {
	rc, err := f.openRange(ctx, off, int64(len(p)))
	if err != nil {
		return err
	}
	defer rc.Close()
	_, err = io.ReadFull(rc, p)
	return err
}

// openRange streams [off, off+n). A body that breaks off or stalls is
// resumed with a new range request from the first byte not yet read, with
// the same backoff and attempt limit as a failed request.
func (f *remoteFile) openRange(ctx context.Context, off, n int64) (io.ReadCloser, error) {
	b := &resumingBody{f: f, ctx: ctx, off: off, left: n}
	if err := b.open(); err != nil {
		return nil, err
	}
	return b, nil
}

type resumingBody struct {
	f        *remoteFile
	ctx      context.Context
	off      int64 // next byte to read
	left     int64
	failures int

	body   io.ReadCloser
	cancel context.CancelFunc
	timer  *time.Timer
}

func (b *resumingBody) open() error {
	rctx, cancel := context.WithCancel(b.ctx)
	resp, got, err := b.f.get(rctx, b.off, b.left)
	if err != nil {
		cancel()
		return err
	}
	b.left = got
	b.body, b.cancel = resp.Body, cancel
	b.timer = time.AfterFunc(b.f.u.stall, cancel)
	return nil
}

// drop closes the current response and gives its slot back.
func (b *resumingBody) drop() {
	if b.body == nil {
		return
	}
	b.timer.Stop()
	_ = b.body.Close()
	b.cancel()
	b.f.u.release()
	b.body = nil
}

func (b *resumingBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		return 0, io.EOF
	}
	for {
		if b.body == nil {
			if err := b.open(); err != nil {
				return 0, err
			}
		}
		if int64(len(p)) > b.left {
			p = p[:b.left]
		}
		n, err := b.body.Read(p)
		if n > 0 {
			b.timer.Reset(b.f.u.stall)
			b.off += int64(n)
			b.left -= int64(n)
			if b.left == 0 {
				b.drop()
			}
			return n, nil
		}
		if err == nil {
			continue
		}
		// The body ended early, broke off or stalled: resume.
		b.drop()
		if b.ctx.Err() != nil {
			return 0, b.ctx.Err()
		}
		b.failures++
		if b.failures >= b.f.u.attempts {
			return 0, fmt.Errorf("%w: body of %s broke off %d times: %w", ErrUpstreamUnavailable, b.f.build, b.failures, err)
		}
		if err := b.f.u.sleep(b.ctx, b.f.u.backoffFor(b.failures, nil)); err != nil {
			return 0, err
		}
	}
}

func (b *resumingBody) Close() error {
	b.drop()
	b.left = 0
	return nil
}

// Open reads the header, root directory and metadata of build and returns it
// as a source. The build must be served (ErrBuildGone otherwise) and carry
// the supported schema major (a *SchemaMismatchError otherwise).
func (u *Upstream) Open(ctx context.Context, build string) (*Source, error) {
	if !ValidBuild(build) {
		return nil, fmt.Errorf("offlinemap: invalid build id %q", build)
	}
	f := &remoteFile{u: u, build: build}
	rc, err := f.openRange(ctx, 0, openBlockBytes)
	if err != nil {
		return nil, err
	}
	first, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	size := f.size
	f.mu.Unlock()
	return openSource(ctx, f, size, first, build, true)
}
