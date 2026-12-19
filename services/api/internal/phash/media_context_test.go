package phash

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMediaHashCommandsObserveCancellation(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte("#!/bin/sh\nexec /bin/sleep 2\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	for _, tc := range []struct {
		name string
		run  func(context.Context) error
	}{
		{"still", func(ctx context.Context) error {
			_, err := ComputeViaFFmpegWithExtContext(ctx, []byte("synthetic"), ".jxl")
			return err
		}},
		{"video", func(ctx context.Context) error {
			_, err := ComputeVideoHashContext(ctx, []byte("synthetic"), 30)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
			defer cancel()
			started := time.Now()
			if err := tc.run(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("error = %v, want deadline", err)
			}
			if time.Since(started) > time.Second {
				t.Fatal("hash command did not stop with its context")
			}
		})
	}
}
