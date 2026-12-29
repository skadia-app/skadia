package shadowfs

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

// SyncUser applies the committed account state, including changes made by a
// concurrent request. Serialize the read with watcher changes so an older
// startup or restart snapshot cannot resurrect a disabled watcher.
func (wm *WatcherManager) SyncUser(db *database.DB, userID string) {
	if wm == nil {
		return
	}
	id, err := uuid.Parse(userID)
	if err != nil {
		return
	}
	// The change is already committed. A disconnected client must not cancel it.
	wm.syncUser(dbaccount.As(context.Background(), id.String()), db, id.String())
}

func (wm *WatcherManager) syncUser(ctx context.Context, db *database.DB, userID string) {
	wm.lockAfterStop(userID)
	if ctx.Err() != nil {
		wm.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if wm.hotfolderEnabled(ctx) {
		if wm.watchers[userID] == nil {
			wm.startEligibleUserLocked(ctx, db, userID)
			wm.mu.Unlock()
			return
		}
		enabled, err := db.HotfolderEligible(ctx, userID)
		if err != nil {
			slog.Warn("hotfolder: account lookup failed", "reason", importdiag.LogReason(err))
		} else if enabled {
			wm.mu.Unlock()
			return
		}
	}
	wm.stopLocked(userID)
	wm.mu.Unlock()
}

// SyncUsers reconciles startup, mode changes and changes made on other API
// instances. Persisted preferences survive deactivation and soft deletion.
func (wm *WatcherManager) SyncUsers(ctx context.Context, db *database.DB) {
	wm.mu.Lock()
	var ids []string
	if wm.hotfolderEnabled(ctx) {
		var err error
		ids, err = db.GetUsersWithHotfolderEnabled(ctx)
		if err != nil {
			wm.mu.Unlock()
			slog.Warn("hotfolder: failed to load enabled users", "reason", importdiag.LogReason(err))
			return
		}
	}
	enabled := make(map[string]bool, len(ids))
	for _, id := range ids {
		enabled[id] = true
	}
	for userID := range wm.watchers {
		if !enabled[userID] {
			wm.stopLocked(userID)
		}
	}
	var retry []string
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		if wm.stopping[id] != nil {
			retry = append(retry, id)
			continue
		}
		wm.startEligibleUserLocked(dbaccount.As(ctx, id), db, id)
	}
	wm.mu.Unlock()

	// Recheck the committed state after a concurrent stop. The original
	// snapshot may be stale by the time the previous import finishes.
	for _, id := range retry {
		if ctx.Err() != nil {
			break
		}
		wm.syncUser(dbaccount.As(ctx, id), db, id)
	}
}

func (wm *WatcherManager) hotfolderEnabled(ctx context.Context) bool {
	mode, err := wm.settings.HotfolderMode(dbaccount.System(ctx, dbaccount.Settings))
	if err != nil {
		slog.Warn("hotfolder: mode lookup failed", "reason", importdiag.LogReason(err))
		return false
	}
	return mode != "disabled"
}

func (wm *WatcherManager) startEligibleUserLocked(ctx context.Context, db *database.DB, userID string) {
	if wm.watchers[userID] != nil {
		return
	}
	if err := db.StartHotfolderIfEligible(ctx, userID, func() {
		wm.startConfiguredUserLocked(userID)
	}); err != nil {
		slog.Error("hotfolder: account lookup failed", "reason", importdiag.LogReason(err))
	}
}

func (wm *WatcherManager) startConfiguredUserLocked(userID string) {
	if err := wm.enableUserLocked(userID); err != nil {
		slog.Error("hotfolder: watcher start failed", "user_id", userID, "reason", importdiag.LogReason(err))
	}
}

func (wm *WatcherManager) IsWatching(userID string) bool {
	if wm == nil {
		return false
	}
	wm.mu.RLock()
	defer wm.mu.RUnlock()
	return wm.watchers[userID] != nil
}

// lockAfterStop returns with mu held. A new watcher must never scan the
// directory while the old one is still importing a file from it.
func (wm *WatcherManager) lockAfterStop(userID string) {
	wm.mu.Lock()
	for wm.stopping[userID] != nil {
		done := wm.stopping[userID]
		wm.mu.Unlock()
		<-done
		wm.mu.Lock()
	}
}

// drain runs after stopCh is closed. Debounce timers that have not started an
// import yet are dropped; a running scan and running imports are awaited.
func (w *Watcher) drain() {
	w.mu.Lock()
	for _, e := range w.pending {
		e.timer.Stop()
	}
	clear(w.pending)
	w.mu.Unlock()
	w.wg.Wait()
	w.processWg.Wait() // wait for in-flight imports to complete
	slog.Info("hotfolder watcher stopped")
}

// stopLocked detaches a watcher immediately. Wait for the returned channel
// only after releasing mu, so unrelated accounts can still be managed.
func (wm *WatcherManager) stopLocked(userID string) <-chan struct{} {
	w := wm.watchers[userID]
	if w == nil {
		return wm.stopping[userID]
	}
	delete(wm.watchers, userID)
	// Unroute first: the dispatcher no longer finds this watcher. An event
	// it already holds arms at most a timer, which drain discards.
	wm.events.remove(w.dir)
	wm.releaseEventsIfIdleLocked()
	done := make(chan struct{})
	wm.stopping[userID] = done
	close(w.stopCh)
	go func() {
		w.drain()
		wm.mu.Lock()
		delete(wm.stopping, userID)
		close(done)
		wm.mu.Unlock()
	}()
	return done
}

// DisableUser stops the watcher and waits for in-flight imports.
func (wm *WatcherManager) DisableUser(userID string) {
	wm.mu.Lock()
	done := wm.stopLocked(userID)
	wm.mu.Unlock()
	if done != nil {
		<-done
	}
}

// StopAll waits for both newly detached watchers and any concurrent stops.
func (wm *WatcherManager) StopAll() {
	wm.mu.Lock()
	for id := range wm.watchers {
		wm.stopLocked(id)
	}
	stopped := slices.Collect(maps.Values(wm.stopping))
	wm.mu.Unlock()
	for _, done := range stopped {
		<-done
	}
	slog.Info("hotfolder: all watchers stopped")
}
