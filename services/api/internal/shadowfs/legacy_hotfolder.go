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
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// FileCallback is called when a new file is detected in the hotfolder.
// The callback receives the full file path. It should return nil on success
// or an error if the file could not be imported.
type FileCallback func(filePath string) error

// Watcher monitors a hotfolder directory for new files.
type Watcher struct {
	dir       string
	callback  FileCallback
	watcher   *fsnotify.Watcher
	debounce  time.Duration
	stopCh    chan struct{}
	wg        sync.WaitGroup
	processWg sync.WaitGroup // tracks in-flight processFile goroutines
}

// NewWatcher creates a new hotfolder watcher.
func NewWatcher(dir string, callback FileCallback) *Watcher {
	return &Watcher{
		dir:      dir,
		callback: callback,
		debounce: 500 * time.Millisecond,
		stopCh:   make(chan struct{}),
	}
}

// Start begins watching the hotfolder directory.
func (w *Watcher) Start() error {
	if err := EnsureDir(w.dir); err != nil {
		return err
	}

	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	w.watcher = fsw

	if err := fsw.Add(w.dir); err != nil {
		fsw.Close()
		return err
	}

	w.wg.Go(func() { w.loop() })

	// Scan for files already present (dropped while server was down).
	w.wg.Go(func() { w.scanExisting() })

	slog.Info("hotfolder watcher started", "dir", w.dir)
	return nil
}

// Stop gracefully stops the watcher.
func (w *Watcher) Stop() {
	close(w.stopCh)
	if w.watcher != nil {
		w.watcher.Close()
	}
	w.wg.Wait()
	w.processWg.Wait() // wait for in-flight imports to complete
	slog.Info("hotfolder watcher stopped", "dir", w.dir)
}

// pendingEntry tracks an in-flight debounce timer with pointer identity so we
// can detect when a newer event has superseded an older one before it fires.
type pendingEntry struct {
	timer *time.Timer
}

func (w *Watcher) loop() {
	pending := make(map[string]*pendingEntry)
	var mu sync.Mutex

	// Either channel can close during Stop. Invalidate timer entries on every
	// exit so callbacks already queued cannot start work after Stop returns.
	defer func() {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range pending {
			e.timer.Stop()
		}
		clear(pending)
	}()
	for {
		select {
		case <-w.stopCh:
			return

		case evt, ok := <-w.watcher.Events:
			if !ok {
				return
			}

			// Only watch for Create and Write events
			if evt.Op&(fsnotify.Create|fsnotify.Write) == 0 {
				continue
			}

			// Skip directories, dotfiles, and .meta files
			name := filepath.Base(evt.Name)
			if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".meta") {
				continue
			}

			// Check it's a supported activity file type (including .gz variants)
			if !isValidActivityExt(name) {
				continue
			}

			// Stop any previous timer for this path and create a fresh entry.
			// Using pointer identity (entry vs. pending[filePath]) prevents the
			// race where a just-fired AfterFunc goroutine processes a file that
			// was superseded by a newer write event.
			mu.Lock()
			if old, exists := pending[evt.Name]; exists {
				old.timer.Stop()
				delete(pending, evt.Name)
			}
			filePath := evt.Name
			entry := &pendingEntry{}
			pending[filePath] = entry
			entry.timer = time.AfterFunc(w.debounce, func() {
				mu.Lock()
				if pending[filePath] != entry {
					// Superseded by a newer event — skip.
					mu.Unlock()
					return
				}
				delete(pending, filePath)
				// Add to processWg inside the lock to prevent race with Stop().
				w.processWg.Add(1)
				mu.Unlock()
				defer w.processWg.Done()
				w.processFile(filePath)
			})
			mu.Unlock()

		case err, ok := <-w.watcher.Errors:
			if !ok {
				return
			}
			slog.Error("hotfolder watcher error", "error", err)
		}
	}
}

func (w *Watcher) processFile(filePath string) {
	select {
	case <-w.stopCh:
		return
	default:
	}
	slog.Info("hotfolder: processing file", "path", filePath)
	if err := w.callback(filePath); err != nil {
		slog.Error("hotfolder: import failed, file left in place",
			"path", filePath,
			"error", err,
		)
		return
	}
	slog.Info("hotfolder: import succeeded", "path", filePath)
}

// scanExisting processes any files already present in the hotfolder directory
// when the watcher starts. This handles files dropped while the server was down
// and error files left from previous runs.
// Files are processed sequentially to avoid overwhelming DB/S3 on startup.
func (w *Watcher) scanExisting() {
	root, err := os.OpenRoot(w.dir)
	if err != nil {
		slog.Warn("hotfolder: startup scan failed", "dir", w.dir, "error", err)
		return
	}
	defer root.Close()
	dirFile, err := root.Open(".")
	if err != nil {
		slog.Warn("hotfolder: startup scan open failed", "dir", w.dir, "error", err)
		return
	}
	entries, err := dirFile.ReadDir(-1)
	_ = dirFile.Close()
	if err != nil {
		slog.Warn("hotfolder: startup scan failed", "dir", w.dir, "error", err)
		return
	}
	count := 0
	for _, e := range entries {
		select {
		case <-w.stopCh:
			return
		default:
		}
		if e.IsDir() || !isValidActivityExt(e.Name()) {
			continue
		}
		filePath := filepath.Join(w.dir, e.Name())
		count++
		w.processWg.Add(1)
		func() {
			defer w.processWg.Done()
			w.processFile(filePath)
		}()
	}
	if count > 0 {
		slog.Info("hotfolder: startup scan complete", "dir", w.dir, "files", count)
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
type WatcherManager struct {
	basePath string
	callback func(userID, filePath string) error
	settings *settings.SettingsStore
	mu       sync.RWMutex
	watchers map[string]*Watcher // userID → Watcher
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
	wm.mu.Lock()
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
	w := NewWatcher(userPath, func(filePath string) error {
		return wm.callback(userID, filePath)
	})
	if err := w.Start(); err != nil {
		return err
	}
	wm.watchers[userID] = w
	return nil
}

// DisableUser stops and removes the watcher for the given user.
func (wm *WatcherManager) DisableUser(userID string) {
	wm.mu.Lock()
	defer wm.mu.Unlock()
	wm.disableUserLocked(userID)
}

func (wm *WatcherManager) disableUserLocked(userID string) {
	if w, exists := wm.watchers[userID]; exists {
		w.Stop()
		delete(wm.watchers, userID)
	}
}

// StopAll stops all running watchers. Call on server shutdown or when the
// hotfolder mode is changed to "disabled".
func (wm *WatcherManager) StopAll() {
	wm.mu.Lock()
	defer wm.mu.Unlock()
	for uid, w := range wm.watchers {
		w.Stop()
		delete(wm.watchers, uid)
	}
	slog.Info("hotfolder: all watchers stopped (mode changed to disabled)")
}
