package offlinemap

import (
	"context"
	"os"
	"testing"
	"time"
)

// Server.Legacy answers from the router's tracker: a replaced file is seen
// only after the check interval.
func TestServer_LegacyIsTheRoutersCheck(t *testing.T) {
	ctx := context.Background()
	dir := writeLegacy(t, legacyArchive(t))
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	s := NewServer(ServerConfig{LegacyPath: LegacyPath(dir), Now: func() time.Time { return now }})
	info, ok := s.Legacy(ctx)
	if !ok || info.Path != LegacyPath(dir) || info.Size == 0 {
		t.Fatalf("legacy = %+v %v", info, ok)
	}
	if err := os.Remove(LegacyPath(dir)); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Legacy(ctx); !ok {
		t.Fatal("removed file seen before the check interval")
	}
	now = now.Add(LegacyCheckInterval + time.Second)
	if _, ok := s.Legacy(ctx); ok {
		t.Fatal("removed file still reported after the check interval")
	}
	if _, ok := NewServer(ServerConfig{}).Legacy(ctx); ok {
		t.Fatal("legacy archive without a tiles directory")
	}
}
