package geodata

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
)

// ReloadKind names a group of in-memory readers that depend on geodata
// files or OSM tables and must be re-opened after a change.
type ReloadKind string

// The reload kinds. A step reloads its kind on the process that ran it;
// every other process reloads all kinds when it sees a new geodata.version.
const (
	ReloadElevation ReloadKind = "elevation" // cached missing elevation cells
	ReloadCoverage  ReloadKind = "coverage"  // coverage reader, PNG cache
	ReloadRouting   ReloadKind = "routing"   // tile index, tiled reader, routers, graph readers held by services
	ReloadOSM       ReloadKind = "osm"       // caches of OSM table queries (place search)
)

// ReloadKinds lists every kind in the order ReloadAll runs them.
var ReloadKinds = []ReloadKind{ReloadElevation, ReloadCoverage, ReloadRouting, ReloadOSM}

// Valid reports whether k is a known kind.
func (k ReloadKind) Valid() bool { return slices.Contains(ReloadKinds, k) }

// DefaultVersionCheckInterval is how often a Reloader reads geodata.version.
const DefaultVersionCheckInterval = 30 * time.Second

// versionReadTimeout bounds one read of geodata.version.
const versionReadTimeout = 5 * time.Second

// ReloadHook re-opens one reader.
type ReloadHook func(ctx context.Context) error

type namedHook struct {
	name string
	fn   ReloadHook
}

// ReloaderConfig configures a Reloader.
type ReloaderConfig struct {
	// DB is read for geodata.version (one indexed row per check).
	DB Querier
	// Interval between version checks; zero: DefaultVersionCheckInterval.
	Interval time.Duration
	// Invalidate runs after every reload and every local version bump;
	// nil: capabilities.InvalidateCache.
	Invalidate func()
}

// Reloader holds the reload hooks of this process and watches
// geodata.version: when another process changed geodata, it runs every hook.
// Hooks run one at a time. All methods are safe for concurrent use.
type Reloader struct {
	db         Querier
	interval   time.Duration
	invalidate func()

	hooksMu sync.Mutex
	hooks   map[ReloadKind][]namedHook

	runMu sync.Mutex // serialises hook runs

	versionMu sync.Mutex
	seen      int64
	known     bool
}

// NewReloader returns a reloader without hooks.
func NewReloader(cfg ReloaderConfig) *Reloader {
	r := &Reloader{db: cfg.DB, interval: cfg.Interval, invalidate: cfg.Invalidate, hooks: map[ReloadKind][]namedHook{}}
	if r.interval <= 0 {
		r.interval = DefaultVersionCheckInterval
	}
	if r.invalidate == nil {
		r.invalidate = capabilities.InvalidateCache
	}
	return r
}

// Register adds a hook to kind; hooks of a kind run in the order they were
// registered. It panics on an unknown kind or a nil hook (a wiring error).
func (r *Reloader) Register(kind ReloadKind, name string, fn ReloadHook) {
	if !kind.Valid() || fn == nil {
		panic(fmt.Sprintf("geodata: invalid reload hook %q for kind %q", name, kind))
	}
	r.hooksMu.Lock()
	defer r.hooksMu.Unlock()
	r.hooks[kind] = append(r.hooks[kind], namedHook{name: name, fn: fn})
}

// Reload runs the hooks of kind, then invalidates the capabilities. It
// returns the joined errors of the hooks that failed; the others still ran.
func (r *Reloader) Reload(ctx context.Context, kind ReloadKind) error {
	r.runMu.Lock()
	defer r.runMu.Unlock()
	err := r.runKind(ctx, kind)
	r.invalidate()
	return err
}

// ReloadAll runs the hooks of every kind, then invalidates the
// capabilities.
func (r *Reloader) ReloadAll(ctx context.Context) error {
	r.runMu.Lock()
	defer r.runMu.Unlock()
	var errs []error
	for _, k := range ReloadKinds {
		errs = append(errs, r.runKind(ctx, k))
	}
	r.invalidate()
	return errors.Join(errs...)
}

func (r *Reloader) runKind(ctx context.Context, kind ReloadKind) error {
	r.hooksMu.Lock()
	hooks := slices.Clone(r.hooks[kind])
	r.hooksMu.Unlock()
	var errs []error
	for _, h := range hooks {
		if err := runHook(ctx, h); err != nil {
			slog.Warn("geodata: reload hook failed", "kind", kind, "hook", h.name, "error", err)
			errs = append(errs, fmt.Errorf("%s/%s: %w", kind, h.name, err))
		}
	}
	return errors.Join(errs...)
}

func runHook(ctx context.Context, h namedHook) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return h.fn(ctx)
}

// VersionBumped records a bump of geodata.version by this process (use it
// as ReconcileConfig.VersionChanged): the steps of this process reloaded
// their kinds already, so the next check does not run every hook again.
// When the new value is not the next one after the last seen, another
// process changed geodata in between and the next check reloads all.
func (r *Reloader) VersionBumped(_ context.Context, v int64) {
	r.versionMu.Lock()
	if r.known && v == r.seen+1 {
		r.seen = v
	}
	r.versionMu.Unlock()
	r.invalidate()
}

// CheckVersion reads geodata.version once and runs every hook when it
// changed since the last check. The first successful read only records the
// value: the readers of a starting process are fresh. It reports whether
// the hooks ran.
func (r *Reloader) CheckVersion(ctx context.Context) (bool, error) {
	rctx, cancel := context.WithTimeout(ctx, versionReadTimeout)
	v, err := ReadVersion(rctx, r.db)
	cancel()
	if err != nil {
		return false, err
	}
	r.versionMu.Lock()
	if !r.known || v == r.seen {
		r.seen, r.known = v, true
		r.versionMu.Unlock()
		return false, nil
	}
	prev := r.seen
	r.seen = v
	r.versionMu.Unlock()
	slog.Info("geodata: version changed, reloading readers", "from", prev, "to", v)
	return true, r.ReloadAll(ctx)
}

// Run checks geodata.version at the configured interval until ctx ends.
func (r *Reloader) Run(ctx context.Context) {
	if _, err := r.CheckVersion(ctx); err != nil && ctx.Err() == nil {
		slog.Warn("geodata: reading the geodata version failed", "error", err)
	}
	t := time.NewTicker(r.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := r.CheckVersion(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("geodata: version check failed", "error", err)
			}
		}
	}
}
