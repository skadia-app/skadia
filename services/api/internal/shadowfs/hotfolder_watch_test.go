package shadowfs

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/google/uuid"
)

type hotfolderImport struct{ userID, path string }

func newRecordingManager(t *testing.T) (*WatcherManager, <-chan hotfolderImport) {
	t.Helper()
	imported := make(chan hotfolderImport, 16)
	wm := NewWatcherManager(t.TempDir(), func(userID, path string) error {
		imported <- hotfolderImport{userID, path}
		return nil
	}, nil)
	t.Cleanup(wm.StopAll)
	return wm, imported
}

// waitStartupScans keeps the startup scans from racing with dropped files, so
// each test file is reported once, by its event.
func waitStartupScans(wm *WatcherManager) {
	wm.mu.Lock()
	watchers := slices.Collect(maps.Values(wm.watchers))
	wm.mu.Unlock()
	for _, w := range watchers {
		w.wg.Wait()
	}
}

// hasRoute reports whether the shared watch routes events of the account.
func hasRoute(t *testing.T, wm *WatcherManager, userID string) bool {
	t.Helper()
	dir, err := wm.UserPath(userID)
	if err != nil {
		t.Fatal(err)
	}
	wm.mu.Lock()
	events := wm.events
	wm.mu.Unlock()
	if events == nil {
		return false
	}
	events.mu.RLock()
	defer events.mu.RUnlock()
	return events.routes[dir] != nil
}

func sharedEvents(wm *WatcherManager) *sharedWatch {
	wm.mu.Lock()
	defer wm.mu.Unlock()
	return wm.events
}

func dropHotfolderFile(t *testing.T, wm *WatcherManager, userID, name string) string {
	t.Helper()
	dir, err := wm.UserPath(userID)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func waitImport(t *testing.T, imported <-chan hotfolderImport) hotfolderImport {
	t.Helper()
	select {
	case got := <-imported:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("file was not imported")
		return hotfolderImport{}
	}
}

// inotifyInstances counts the kernel file watch instances of this process.
func inotifyInstances(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if target, err := os.Readlink(filepath.Join("/proc/self/fd", e.Name())); err == nil && target == "anon_inode:inotify" {
			n++
		}
	}
	return n
}

func TestHotfolderSharesOneWatchInstance(t *testing.T) {
	wm, imported := newRecordingManager(t)
	before := 0
	if runtime.GOOS == "linux" {
		before = inotifyInstances(t)
	}
	// Well above the common per-user instance limit of 128.
	users := make([]string, 300)
	for i := range users {
		users[i] = uuid.NewString()
		if err := wm.EnableUser(users[i], true); err != nil {
			t.Fatalf("user %d: %v", i, err)
		}
	}
	if runtime.GOOS == "linux" {
		if added := inotifyInstances(t) - before; added > 1 {
			t.Fatalf("hot folders use %d watch instances, want 1", added)
		}
	}
	waitStartupScans(wm)
	last := users[len(users)-1]
	path := dropHotfolderFile(t, wm, last, "ride.fit")
	if got := waitImport(t, imported); got != (hotfolderImport{last, path}) {
		t.Fatalf("import %+v, want %s for %s", got, path, last)
	}

	wm.StopAll()
	if wm.events != nil {
		t.Fatal("shared watch kept after all accounts stopped")
	}
	if runtime.GOOS == "linux" {
		if added := inotifyInstances(t) - before; added != 0 {
			t.Fatalf("%d watch instances left after StopAll", added)
		}
	}
}

func TestHotfolderDisabledAccountIgnoresNewFiles(t *testing.T) {
	wm, imported := newRecordingManager(t)
	stopped, active := uuid.NewString(), uuid.NewString()
	for _, id := range []string{stopped, active} {
		if err := wm.EnableUser(id, true); err != nil {
			t.Fatal(err)
		}
	}
	wm.DisableUser(stopped)
	waitStartupScans(wm)
	if wm.IsWatching(stopped) || !wm.IsWatching(active) {
		t.Fatal("unexpected watcher state after disable")
	}
	if hasRoute(t, wm, stopped) || !hasRoute(t, wm, active) {
		t.Fatal("disabled account still routed")
	}
	dropHotfolderFile(t, wm, stopped, "ignored.fit")
	path := dropHotfolderFile(t, wm, active, "ride.gpx")
	if got := waitImport(t, imported); got != (hotfolderImport{active, path}) {
		t.Fatalf("import %+v, want %s for %s", got, path, active)
	}
	// Give a misrouted event of the disabled account its debounce time.
	select {
	case got := <-imported:
		t.Fatalf("disabled account imported %+v", got)
	case <-time.After(time.Second):
	}

	// Enabling the account again picks up the file left meanwhile.
	if err := wm.EnableUser(stopped, true); err != nil {
		t.Fatal(err)
	}
	if got := waitImport(t, imported); got.userID != stopped || filepath.Base(got.path) != "ignored.fit" {
		t.Fatalf("re-enabled import %+v", got)
	}
}

func TestHotfolderRescanFindsFilesAfterLostEvents(t *testing.T) {
	wm, imported := newRecordingManager(t)
	userID := uuid.NewString()
	if err := wm.EnableUser(userID, true); err != nil {
		t.Fatal(err)
	}
	dir, err := wm.UserPath(userID)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate lost events: the file appears while the kernel watch is gone,
	// after the startup scan has finished.
	waitStartupScans(wm)
	events := sharedEvents(wm)
	if err := events.fsw.Remove(dir); err != nil {
		t.Fatal(err)
	}
	path := dropHotfolderFile(t, wm, userID, "lost.tcx")
	select {
	case got := <-imported:
		t.Fatalf("import without a watch: %+v", got)
	case <-time.After(700 * time.Millisecond):
	}
	// The kernel reports a queue overflow through the error channel.
	events.fsw.Errors <- fsnotify.ErrEventOverflow
	if got := waitImport(t, imported); got != (hotfolderImport{userID, path}) {
		t.Fatalf("rescan import %+v, want %s", got, path)
	}
}

func TestHotfolderRescanLeavesPendingFilesToTheirTimer(t *testing.T) {
	wm, imported := newRecordingManager(t)
	userID := uuid.NewString()
	if err := wm.EnableUser(userID, true); err != nil {
		t.Fatal(err)
	}
	waitStartupScans(wm)
	wm.mu.Lock()
	w := wm.watchers[userID]
	wm.mu.Unlock()
	// A longer debounce keeps the timer pending while the rescan runs, so a
	// slow scheduler cannot let the timer fire first.
	w.mu.Lock()
	w.debounce = 2 * time.Second
	w.mu.Unlock()
	path := dropHotfolderFile(t, wm, userID, "ride.fit")
	deadline := time.Now().Add(5 * time.Second)
	for {
		w.mu.Lock()
		_, pending := w.pending[path]
		w.mu.Unlock()
		if pending {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("file event did not arm a timer")
		}
		time.Sleep(5 * time.Millisecond)
	}
	sharedEvents(wm).fsw.Errors <- fsnotify.ErrEventOverflow
	if got := waitImport(t, imported); got != (hotfolderImport{userID, path}) {
		t.Fatalf("import %+v, want %s", got, path)
	}
	select {
	case got := <-imported:
		t.Fatalf("file imported twice: %+v", got)
	case <-time.After(time.Second):
	}
}

func TestHotfolderSharedWatchDropsEventsWithoutRoute(t *testing.T) {
	dir := t.TempDir()
	imported := make(chan string, 4)
	w := newWatcher(dir, func(path string) error {
		imported <- path
		return nil
	})
	s, err := newSharedWatch()
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	defer func() { close(w.stopCh); w.drain() }()
	if err := s.add(dir, w); err != nil {
		t.Fatal(err)
	}
	// Drop only the route; the kernel watch keeps reporting events.
	s.mu.Lock()
	delete(s.routes, dir)
	s.mu.Unlock()
	if err := os.WriteFile(filepath.Join(dir, "unrouted.fit"), []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-imported:
		t.Fatalf("unrouted file imported: %s", got)
	case <-time.After(time.Second):
	}
	// Control: the same kernel watch delivers once the route is back.
	s.mu.Lock()
	s.routes[dir] = w
	s.mu.Unlock()
	routed := filepath.Join(dir, "routed.fit")
	if err := os.WriteFile(routed, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-imported:
		if got != routed {
			t.Fatalf("imported %s, want %s", got, routed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("routed file was not imported")
	}
}

func TestHotfolderFailedWatchRollsBack(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs inotify permission checks")
	}
	if os.Geteuid() == 0 {
		t.Skip("root may watch unreadable directories")
	}
	wm, imported := newRecordingManager(t)
	before := inotifyInstances(t)
	active, failing := uuid.NewString(), uuid.NewString()
	if err := wm.EnableUser(active, true); err != nil {
		t.Fatal(err)
	}
	// A directory without read permission cannot be watched.
	dir, err := wm.UserPath(failing)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	events := sharedEvents(wm)
	if err := wm.EnableUser(failing, true); err == nil {
		t.Fatal("enable succeeded for an unreadable directory")
	}
	if wm.IsWatching(failing) || hasRoute(t, wm, failing) {
		t.Fatal("failed account left watching or routed")
	}
	if sharedEvents(wm) != events {
		t.Fatal("failed account replaced the shared watch of the active account")
	}
	waitStartupScans(wm)
	path := dropHotfolderFile(t, wm, active, "ride.fit")
	if got := waitImport(t, imported); got != (hotfolderImport{active, path}) {
		t.Fatalf("import %+v, want %s for %s", got, path, active)
	}

	// Alone, the failing account releases the instance it created.
	wm.DisableUser(active)
	if err := wm.EnableUser(failing, true); err == nil {
		t.Fatal("enable succeeded for an unreadable directory")
	}
	if sharedEvents(wm) != nil || wm.IsWatching(failing) {
		t.Fatal("shared watch kept for a failed account")
	}
	if added := inotifyInstances(t) - before; added != 0 {
		t.Fatalf("%d watch instances left after the failed start", added)
	}
}

func TestHotfolderWatchFailureLeavesAccountInactive(t *testing.T) {
	wm, _ := newRecordingManager(t)
	orig := newFileWatch
	t.Cleanup(func() { newFileWatch = orig })
	newFileWatch = func() (*fsnotify.Watcher, error) { return nil, errors.New("too many open files") }

	userID := uuid.NewString()
	if err := wm.EnableUser(userID, true); err == nil {
		t.Fatal("enable succeeded without a file watch")
	}
	wm.mu.Lock()
	wm.startConfiguredUserLocked(userID)
	wm.mu.Unlock()
	if wm.IsWatching(userID) {
		t.Fatal("failed watch reported as active")
	}

	newFileWatch = orig
	if err := wm.EnableUser(userID, true); err != nil || !wm.IsWatching(userID) {
		t.Fatalf("enable after recovery: %v", err)
	}
}
