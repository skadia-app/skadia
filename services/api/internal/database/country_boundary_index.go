package database

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// The country lookups use the country boundary index for every country row
// it covers (osm/country_boundary_index.go). The OSM import refreshes it when
// it finishes; this file refreshes it in the background when a lookup meets
// a country row without a current index row, e.g. right after the migration,
// after a region was removed, or after an import outside the API wrote the
// table. A refresh builds only the missing rows. Lookups never wait for it:
// until it commits they test such rows against the whole boundary.

const (
	// countryIndexRetryInterval spaces lookup-triggered refreshes of one
	// process; a refresh elsewhere usually finishes within it.
	countryIndexRetryInterval = time.Minute
	// countryIndexErrorRetryInterval spaces attempts after a failed refresh.
	// A country row whose own build fails is stored as exact_only and not
	// retried, so this covers database errors only.
	countryIndexErrorRetryInterval = 10 * time.Minute
	// countryIndexRefreshTimeout bounds one background refresh. An
	// interrupted refresh keeps the rows it finished.
	countryIndexRefreshTimeout = 30 * time.Minute
)

// countryIndexRefresher runs at most one background refresh per DB handle.
// Across processes the refresh itself serializes on an advisory lock.
type countryIndexRefresher struct {
	mu        sync.Mutex
	running   bool
	rerun     bool      // a forced refresh was requested while one ran
	notBefore time.Time // earliest start of the next lookup-triggered refresh
	closed    bool
	cancel    context.CancelFunc
	wg        sync.WaitGroup
}

// countryIndexStale is called by lookups that met a country row without a
// current index row.
func (db *DB) countryIndexStale() {
	db.startCountryIndexRefresh(false)
}

// RefreshCountryBoundaryIndexInBackground refreshes the country boundary
// index in the background after osm_boundaries was changed, without waiting
// for it. Call it after writes that do not refresh it themselves.
func (db *DB) RefreshCountryBoundaryIndexInBackground() {
	db.startCountryIndexRefresh(true)
}

// startCountryIndexRefresh starts a background refresh unless one runs. A
// forced request bypasses the retry interval, waits for a refresh running in
// another process, and is queued behind a running refresh of this process,
// whose snapshot may predate the change.
func (db *DB) startCountryIndexRefresh(force bool) {
	r := &db.countryIndex
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || db.Pool == nil {
		return
	}
	if r.running {
		r.rerun = r.rerun || force
		return
	}
	if !force && time.Now().Before(r.notBefore) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), countryIndexRefreshTimeout)
	r.running, r.cancel = true, cancel
	r.wg.Go(func() {
		defer cancel()
		db.runCountryIndexRefresh(ctx, force)
	})
}

func (db *DB) runCountryIndexRefresh(ctx context.Context, wait bool) {
	r := &db.countryIndex
	for {
		start := time.Now()
		stats, err := osm.RefreshCountryBoundaryIndex(dbaccount.System(ctx, dbaccount.Maps), db.MapPool(), wait)
		retry := countryIndexRetryInterval
		switch {
		case err != nil:
			retry = countryIndexErrorRetryInterval
			if ctx.Err() == nil {
				slog.Warn("country boundary index: background refresh failed", "error", err)
			}
		case stats.Added > 0 || stats.Removed > 0:
			slog.Info("country boundary index: refreshed in the background",
				"removed", stats.Removed, "added", stats.Added,
				"duration_ms", time.Since(start).Milliseconds())
		}

		r.mu.Lock()
		r.notBefore = time.Now().Add(retry)
		if r.rerun && !r.closed && ctx.Err() == nil {
			r.rerun, wait = false, true
			r.mu.Unlock()
			continue
		}
		r.running, r.rerun, r.cancel = false, false, nil
		r.mu.Unlock()
		return
	}
}

// close stops a running background refresh and waits for it.
func (r *countryIndexRefresher) close() {
	r.mu.Lock()
	r.closed = true
	if r.cancel != nil {
		r.cancel()
	}
	r.mu.Unlock()
	r.wg.Wait()
}
