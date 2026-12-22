package shadowfs

import (
	"errors"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"syscall"

	"github.com/fsnotify/fsnotify"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

// newFileWatch creates the kernel watch instance. Tests replace it to simulate
// an exhausted instance limit; such tests must not run in parallel.
var newFileWatch = fsnotify.NewWatcher

// sharedWatch delivers file events for every hot folder of a WatcherManager
// through one kernel watch instance. The number of watch instances per system
// user is limited (often to 128), while the number of watched directories is
// limited far higher, so one instance per account does not scale.
//
// Events are routed by their parent directory to the account's Watcher. The
// dispatcher only filters events, arms debounce timers and requests scans;
// imports run in timer and scan goroutines, so a slow import never delays
// other accounts.
type sharedWatch struct {
	fsw *fsnotify.Watcher

	mu     sync.RWMutex
	routes map[string]*Watcher // cleaned directory → account watcher
	closed bool

	wg sync.WaitGroup // dispatcher
}

func newSharedWatch() (*sharedWatch, error) {
	fsw, err := newFileWatch()
	if err != nil {
		return nil, err
	}
	s := &sharedWatch{
		fsw:    fsw,
		routes: make(map[string]*Watcher),
	}
	s.wg.Go(s.dispatch)
	return s, nil
}

// add routes events of dir to w and starts watching dir. The route exists
// before the kernel watch so that no event of the new watch is dropped.
//
// The kernel keeps one watch per inode, so two route directories on the same
// inode (a symlink or bind mount inside the base path) would share it. The
// manager only adds the directories it created for validated account IDs.
func (s *sharedWatch) add(dir string, w *Watcher) error {
	dir = filepath.Clean(dir)
	s.mu.Lock()
	s.routes[dir] = w
	s.mu.Unlock()
	if err := s.fsw.Add(dir); err != nil {
		s.mu.Lock()
		if s.routes[dir] == w {
			delete(s.routes, dir)
		}
		s.mu.Unlock()
		return err
	}
	return nil
}

// remove detaches dir from its watcher first, so events the dispatcher reads
// from now on are dropped, then ends the kernel watch.
func (s *sharedWatch) remove(dir string) {
	dir = filepath.Clean(dir)
	s.mu.Lock()
	delete(s.routes, dir)
	s.mu.Unlock()
	// An event that fsnotify decoded just before this call can still reach
	// the dispatcher. It finds no route, or, if the same account was enabled
	// again meanwhile, arms a timer for a file in that account's own
	// directory, like any late event of that file. The import guard skips a
	// file that is being imported or already gone.
	err := s.fsw.Remove(dir)
	switch {
	case err == nil:
	case errors.Is(err, fsnotify.ErrNonExistentWatch), errors.Is(err, syscall.EINVAL):
		// The directory was deleted or moved and its watch already ended.
		slog.Debug("hotfolder: watch already gone", "reason", importdiag.LogReason(err))
	default:
		slog.Warn("hotfolder: unwatch failed", "reason", importdiag.LogReason(err))
	}
}

// close releases the kernel instance and waits for the dispatcher, which
// never blocks on an import. The manager calls it with its lock held once no
// account is watched; each stopped watcher's drain waits for its own scans
// and imports.
func (s *sharedWatch) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	clear(s.routes)
	s.mu.Unlock()
	if err := s.fsw.Close(); err != nil {
		slog.Warn("hotfolder: closing file watch failed", "reason", importdiag.LogReason(err))
	}
	s.wg.Wait()
}

func (s *sharedWatch) dispatch() {
	for {
		select {
		case evt, ok := <-s.fsw.Events:
			if !ok {
				return
			}
			s.mu.RLock()
			w := s.routes[filepath.Dir(evt.Name)]
			s.mu.RUnlock()
			// Events of a removed directory and of the directory itself
			// have no route and are dropped.
			if w != nil {
				w.handleEvent(evt)
			}
		case err, ok := <-s.fsw.Errors:
			if !ok {
				return
			}
			if errors.Is(err, fsnotify.ErrEventOverflow) {
				// The kernel dropped events of unknown directories. Files
				// that arrived meanwhile would wait for the next restart.
				slog.Error("hotfolder: file events were lost, rescanning all hot folders", "reason", importdiag.LogReason(err))
				s.rescanAll()
				continue
			}
			slog.Error("hotfolder watcher error", "reason", importdiag.LogReason(err))
		}
	}
}

// rescanAll asks every watched account for a scan. Each account scans in its
// own goroutine, so this returns at once.
func (s *sharedWatch) rescanAll() {
	s.mu.RLock()
	watchers := slices.Collect(maps.Values(s.routes))
	s.mu.RUnlock()
	for _, w := range watchers {
		w.requestScan()
	}
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// releaseEventsIfIdleLocked closes the shared watch once no account uses it,
// for example after the hot folder was disabled for everyone.
func (wm *WatcherManager) releaseEventsIfIdleLocked() {
	if wm.events != nil && len(wm.watchers) == 0 {
		wm.events.close()
		wm.events = nil
	}
}

// requestScan imports the files present in the directory, one after the
// other, at start and after lost events. A request during a scan is merged
// into one more pass. Scans add to wg under mu after checking stopCh, so
// none starts once drain has begun.
func (w *Watcher) requestScan() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if isClosed(w.stopCh) {
		return
	}
	if w.scanning {
		w.scanAgain = true
		return
	}
	w.scanning = true
	w.wg.Go(func() {
		for {
			w.scanExisting()
			w.mu.Lock()
			if !w.scanAgain || isClosed(w.stopCh) {
				w.scanning = false
				w.mu.Unlock()
				return
			}
			w.scanAgain = false
			w.mu.Unlock()
		}
	})
}
