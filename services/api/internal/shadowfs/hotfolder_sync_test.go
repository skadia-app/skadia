package shadowfs

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func TestHotfolderDisabledSkipsStartupQuery(t *testing.T) {
	wm := NewWatcherManager(t.TempDir(), func(string, string) error { return nil }, settings.NewStoreForTest(map[string]string{"hotfolder.mode": "disabled"}))
	wm.SyncUsers(t.Context(), nil)
}

func TestHotfolderStopInterruptsStartupScan(t *testing.T) {
	const userID = "00000000-0000-0000-0000-000000000001"
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	wm := NewWatcherManager(t.TempDir(), func(string, string) error {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		return nil
	}, nil)
	defer wm.StopAll()
	dir, err := wm.UserPath(userID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.fit", "b.fit"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := wm.EnableUser(userID, true); err != nil {
		t.Fatal(err)
	}
	w := wm.watchers[userID]
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("startup scan did not start")
	}
	stopped := make(chan struct{})
	go func() { wm.DisableUser(userID); close(stopped) }()
	<-w.stopCh
	close(release)
	<-stopped
	if calls.Load() != 1 {
		t.Fatalf("watcher processed %d files, want only the in-flight file", calls.Load())
	}
}

func TestHotfolderStopDoesNotBlockOtherUsers(t *testing.T) {
	for _, op := range []string{"account", "all accounts", "shutdown"} {
		t.Run(op, func(t *testing.T) {
			const userID = "00000000-0000-0000-0000-000000000001"
			entered := make(chan struct{})
			release := make(chan struct{})
			var calls atomic.Int32
			wm := NewWatcherManager(t.TempDir(), func(id, path string) error {
				if calls.Add(1) == 1 {
					close(entered)
					<-release
				}
				return nil
			}, nil)
			defer wm.StopAll()
			var workers sync.WaitGroup
			defer workers.Wait()
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			dir, err := wm.UserPath(userID)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "one.fit"), []byte("test"), 0600); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{userID, "other"} {
				if err := wm.EnableUser(id, true); err != nil {
					t.Fatal(err)
				}
			}
			wait := func(ch <-chan struct{}, label string) {
				t.Helper()
				select {
				case <-ch:
				case <-time.After(5 * time.Second):
					t.Fatal(label)
				}
			}
			wait(entered, "no import")
			w := wm.watchers[userID]
			stopped := make(chan struct{})
			workers.Go(func() {
				defer close(stopped)
				switch op {
				case "account":
					wm.SyncUser(nil, userID)
				case "all accounts":
					wm.SyncUsers(t.Context(), nil)
				case "shutdown":
					wm.StopAll()
				}
			})
			wait(w.stopCh, "watcher not stopped")
			if op != "shutdown" {
				wait(stopped, "settings change waited for the pending import")
			}
			queried := make(chan struct{})
			workers.Go(func() {
				defer close(queried)
				if wm.IsWatching(userID) || wm.IsWatching("other") != (op == "account") {
					t.Error("unexpected watcher state during shutdown")
				}
				if err := wm.EnableUser("third", true); err != nil {
					t.Error(err)
				}
			})
			wait(queried, "in-flight import blocked status or changes for another account")
			restarted := make(chan struct{})
			workers.Go(func() {
				defer close(restarted)
				if err := wm.EnableUser(userID, true); err != nil {
					t.Error(err)
				}
			})
			select {
			case <-restarted:
				t.Fatal("same account restarted before the first import drained")
			case <-time.After(50 * time.Millisecond):
			}
			unblock()
			wait(stopped, "stop did not finish")
			wait(restarted, "same account did not restart")
			if !wm.IsWatching(userID) {
				t.Fatal("missing restarted watcher")
			}
		})
	}
}
