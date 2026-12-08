package routing

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRebuildLandmarksInProgress(t *testing.T) {
	m := &GraphManager{}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, err := m.RebuildLandmarks(context.Background(), nil, LandmarkOptions{TileDir: t.TempDir()}); !errors.Is(err, ErrRebuildInProgress) {
		t.Fatalf("err = %v", err)
	}
}

// A preprocessing without tiles fails and returns its error (the caller
// records it); Fresh removes the checkpoints of an earlier stopped run first.
func TestRebuildLandmarksReturnsTheFailure(t *testing.T) {
	dir := t.TempDir()
	ckpt := filepath.Join(dir, "landmark_checkpoint_S0_L00.bin")
	if err := os.WriteFile(ckpt, []byte{1, 2, 3, 4}, 0o644); err != nil {
		t.Fatal(err)
	}
	m := &GraphManager{}
	if _, err := m.RebuildLandmarks(context.Background(), nil, LandmarkOptions{TileDir: dir}); err == nil {
		t.Fatal("no error without tiles")
	}
	if _, err := os.Stat(ckpt); err != nil {
		t.Fatalf("checkpoint removed without Fresh: %v", err)
	}
	if _, err := m.RebuildLandmarks(context.Background(), nil, LandmarkOptions{TileDir: dir, Fresh: true}); err == nil {
		t.Fatal("no error without tiles")
	}
	if _, err := os.Stat(ckpt); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("checkpoint kept with Fresh: %v", err)
	}
}
