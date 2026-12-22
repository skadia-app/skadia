// Legacy ShadowFS functions retained for backward compatibility with the hotfolder watcher
// and the legacy rename handlers. Do not add new code to this file.
package shadowfs

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// FileCallback is called when a new file is detected in the hotfolder.
// The callback receives the full file path. It should return nil on success
// or an error if the file could not be imported.
type FileCallback func(filePath string) error

// Watcher handles the file events of one hotfolder directory. The events come
// from the WatcherManager's shared file watch (see sharedWatch).
type Watcher struct {
	dir       string
	callback  FileCallback
	debounce  time.Duration
	stopCh    chan struct{} // closed when the account's watch ends
	wg        sync.WaitGroup
	processWg sync.WaitGroup // tracks in-flight processFile goroutines

	mu        sync.Mutex
	pending   map[string]*pendingEntry
	scanning  bool // a scan goroutine is running
	scanAgain bool // scan once more when the running scan ends
}

func newWatcher(dir string, callback FileCallback) *Watcher {
	return &Watcher{
		dir:      dir,
		callback: callback,
		debounce: 500 * time.Millisecond,
		stopCh:   make(chan struct{}),
		pending:  make(map[string]*pendingEntry),
	}
}

// pendingEntry tracks an in-flight debounce timer with pointer identity so we
// can detect when a newer event has superseded an older one before it fires.
type pendingEntry struct {
	timer *time.Timer
}

// handleEvent debounces a file event. It never blocks on an import, so the
// shared dispatcher can serve the next account at once.
func (w *Watcher) handleEvent(evt fsnotify.Event) {
	// Only watch for Create and Write events
	if evt.Op&(fsnotify.Create|fsnotify.Write) == 0 {
		return
	}

	// Skip directories, dotfiles, and .meta files
	name := filepath.Base(evt.Name)
	if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".meta") {
		return
	}

	// Check it's a supported activity file type (including .gz variants)
	if !isValidActivityExt(name) {
		return
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	// stopCh closes before drain clears the timers under mu, so a stopped
	// watcher never arms a new one.
	if isClosed(w.stopCh) {
		return
	}

	// Stop any previous timer for this path and create a fresh entry.
	// Using pointer identity (entry vs. pending[filePath]) prevents the
	// race where a just-fired AfterFunc goroutine processes a file that
	// was superseded by a newer write event.
	if old, exists := w.pending[evt.Name]; exists {
		old.timer.Stop()
		delete(w.pending, evt.Name)
	}
	filePath := evt.Name
	entry := &pendingEntry{}
	w.pending[filePath] = entry
	entry.timer = time.AfterFunc(w.debounce, func() {
		w.mu.Lock()
		if w.pending[filePath] != entry {
			// Superseded by a newer event or stopped — skip.
			w.mu.Unlock()
			return
		}
		delete(w.pending, filePath)
		// Add to processWg inside the lock to prevent race with drain.
		w.processWg.Add(1)
		w.mu.Unlock()
		defer w.processWg.Done()
		w.processFile(filePath)
	})
}

func (w *Watcher) processFile(filePath string) {
	select {
	case <-w.stopCh:
		return
	default:
	}
	slog.Info("hotfolder: processing file")
	if err := w.callback(filePath); err != nil {
		slog.Error("hotfolder: import failed, file left in place",
			"reason", importdiag.LogReason(err),
		)
		return
	}
	slog.Info("hotfolder: import succeeded")
}

// readActivityEntries lists the hotfolder directory without following a
// directory symlink out of it.
func readActivityEntries(dir string) ([]os.DirEntry, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dirFile, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	entries, err := dirFile.ReadDir(-1)
	_ = dirFile.Close()
	return entries, err
}

// scanExisting processes any files already present in the hotfolder directory
// when the watcher starts or events were lost. This handles files dropped while
// the server was down and error files left from previous runs.
// Files are processed sequentially to avoid overwhelming DB/S3. A file with a
// pending debounce timer is left to that timer, which fires once the file has
// not changed for the debounce time.
func (w *Watcher) scanExisting() {
	entries, err := readActivityEntries(w.dir)
	if err != nil {
		slog.Warn("hotfolder: scan failed", "reason", importdiag.LogReason(err))
		return
	}
	count := 0
	for _, e := range entries {
		if e.IsDir() || !isValidActivityExt(e.Name()) {
			continue
		}
		filePath := filepath.Join(w.dir, e.Name())
		w.mu.Lock()
		// drain closes stopCh before it takes mu, so no import is added to
		// processWg once drain waits for it.
		if isClosed(w.stopCh) {
			w.mu.Unlock()
			return
		}
		if _, pending := w.pending[filePath]; pending {
			w.mu.Unlock()
			continue
		}
		w.processWg.Add(1)
		w.mu.Unlock()
		count++
		func() {
			defer w.processWg.Done()
			w.processFile(filePath)
		}()
	}
	if count > 0 {
		slog.Info("hotfolder: scan complete", "files", count)
	}
}

// isValidActivityExt returns true if name has a valid activity file extension,
// including .gz variants (.fit, .gpx, .tcx, .fit.gz, .gpx.gz, .tcx.gz).
func isValidActivityExt(name string) bool {
	lower := strings.ToLower(name)
	for _, ext := range []string{".fit", ".gpx", ".tcx"} {
		if strings.HasSuffix(lower, ext) || strings.HasSuffix(lower, ext+".gz") {
			return true
		}
	}
	return false
}

// ── WatcherManager ────────────────────────────────────────────────────────────

// WatcherManager manages one hotfolder Watcher per user.
// Each user gets an isolated subdirectory: {BasePath}/{userID}/.
// Files dropped into a user's directory are only imported for that user.
// All directories share one kernel watch instance, which exists while at
// least one account is watched.
type WatcherManager struct {
	basePath string
	callback func(userID, filePath string) error
	settings *settings.SettingsStore
	mu       sync.RWMutex
	watchers map[string]*Watcher      // userID → Watcher
	stopping map[string]chan struct{} // closed once the previous import has drained
	events   *sharedWatch             // nil while no account is watched
}

// NewWatcherManager creates a manager rooted at basePath.
// callback is invoked with the owning userID and the full file path.
// settings is used to read the hotfolder.mode setting for mode-based access control.
func NewWatcherManager(basePath string, callback func(userID, filePath string) error, settings *settings.SettingsStore) *WatcherManager {
	return &WatcherManager{
		basePath: basePath,
		callback: callback,
		settings: settings,
		watchers: make(map[string]*Watcher),
		stopping: make(map[string]chan struct{}),
	}
}

// UserPath returns the hotfolder path for a specific user.
// Returns an error if userID contains path traversal sequences.
func (wm *WatcherManager) UserPath(userID string) (string, error) {
	if userID == "" || userID == "." || strings.Contains(userID, "..") || strings.ContainsAny(userID, "/\\") {
		return "", fmt.Errorf("invalid userID: %q", userID)
	}
	return filepath.Join(wm.basePath, userID), nil
}

// EnableUser starts a watcher for the user's hotfolder subdirectory.
// isAdmin must be true if the caller is acting with admin privileges.
// Returns an error if the hotfolder.mode setting prohibits enabling for this user.
// If a watcher is already running for this user, this is a no-op.
func (wm *WatcherManager) EnableUser(userID string, isAdmin bool) error {
	wm.lockAfterStop(userID)
	defer wm.mu.Unlock()

	if wm.settings != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		mode, err := wm.settings.HotfolderMode(ctx)
		if err != nil {
			return err
		}
		switch mode {
		case "disabled":
			return fmt.Errorf("hotfolder is globally disabled")
		case "admin-only":
			if !isAdmin {
				return fmt.Errorf("hotfolder is admin-only")
			}
		}
	}

	return wm.enableUserLocked(userID)
}

func (wm *WatcherManager) enableUserLocked(userID string) error {
	userPath, err := wm.UserPath(userID)
	if err != nil {
		return err
	}

	if _, exists := wm.watchers[userID]; exists {
		return nil
	}
	if err := os.MkdirAll(wm.basePath, 0o755); err != nil {
		return fmt.Errorf("hotfolder: create base dir: %w", err)
	}
	root, err := os.OpenRoot(wm.basePath)
	if err != nil {
		return fmt.Errorf("hotfolder: open base dir: %w", err)
	}
	if err := root.MkdirAll(userID, 0o755); err != nil {
		_ = root.Close()
		return fmt.Errorf("hotfolder: create user dir: %w", err)
	}
	_ = root.Close()
	w := newWatcher(userPath, func(filePath string) error {
		return wm.callback(userID, filePath)
	})
	if wm.events == nil {
		events, err := newSharedWatch()
		if err != nil {
			return fmt.Errorf("hotfolder: create file watch: %w", err)
		}
		wm.events = events
	}
	if err := wm.events.add(userPath, w); err != nil {
		wm.releaseEventsIfIdleLocked()
		return fmt.Errorf("hotfolder: watch user dir: %w", err)
	}
	wm.watchers[userID] = w
	// Import files dropped while the server was down.
	w.requestScan()
	slog.Info("hotfolder watcher started")
	return nil
}
