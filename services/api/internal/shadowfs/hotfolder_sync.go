package shadowfs

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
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
	userID = id.String()
	wm.mu.Lock()
	defer wm.mu.Unlock()

	// The change is already committed. A disconnected client must not cancel it.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !wm.hotfolderEnabled(ctx) {
		wm.disableUserLocked(userID)
		return
	}
	enabled, err := db.HotfolderEligible(ctx, userID)
	if err != nil {
		slog.Warn("hotfolder: account lookup failed", "error", err)
	}
	if !enabled || err != nil {
		wm.disableUserLocked(userID)
		return
	}
	wm.startConfiguredUserLocked(userID)
}

// SyncUsers reconciles startup, mode changes and changes made on other API
// instances. Persisted preferences survive deactivation and soft deletion.
func (wm *WatcherManager) SyncUsers(ctx context.Context, db *database.DB) {
	wm.mu.Lock()
	defer wm.mu.Unlock()
	var ids []string
	if wm.hotfolderEnabled(ctx) {
		var err error
		ids, err = db.GetUsersWithHotfolderEnabled(ctx)
		if err != nil {
			slog.Warn("hotfolder: failed to load enabled users", "error", err)
			return
		}
	}
	enabled := make(map[string]bool, len(ids))
	for _, id := range ids {
		enabled[id] = true
	}
	for userID := range wm.watchers {
		if !enabled[userID] {
			wm.disableUserLocked(userID)
		}
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		wm.startConfiguredUserLocked(id)
	}
}

func (wm *WatcherManager) hotfolderEnabled(ctx context.Context) bool {
	mode, err := wm.settings.HotfolderMode(ctx)
	if err != nil {
		slog.Warn("hotfolder: mode lookup failed", "error", err)
		return false
	}
	return mode != "disabled"
}

func (wm *WatcherManager) startConfiguredUserLocked(userID string) {
	if wm.watchers[userID] != nil {
		return
	}
	// The server applies previously authorized preferences in either enabled mode.
	if err := wm.enableUserLocked(userID); err != nil {
		slog.Warn("hotfolder: watcher start failed", "user_id", userID, "error", err)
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
