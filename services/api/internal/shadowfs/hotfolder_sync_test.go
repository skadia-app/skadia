package shadowfs

import (
	"os"
	"path/filepath"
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
	dir := t.TempDir()
	for _, name := range []string{"a.fit", "b.fit"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	w := NewWatcher(dir, func(string) error {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		return nil
	})
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(release)
		w.Stop()
		t.Fatal("startup scan did not start")
	}
	stopped := make(chan struct{})
	go func() { w.Stop(); close(stopped) }()
	<-w.stopCh
	close(release)
	<-stopped
	if calls.Load() != 1 {
		t.Fatalf("watcher processed %d files, want only the in-flight file", calls.Load())
	}
}
