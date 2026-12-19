package imageutil

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMediaCommandsObserveCancellation(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nexec /bin/sleep 2\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	for _, tc := range []struct {
		name string
		run  func(context.Context) error
	}{
		{"thumbnail", func(ctx context.Context) error {
			_, err := GenerateThumbnailFFmpegContext(ctx, []byte("synthetic"), ".mp4", 200, 0)
			return err
		}},
		{"probe", func(ctx context.Context) error {
			_, err := ProbeMediaContext(ctx, []byte("synthetic"), ".mp4")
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
				t.Fatal("media command did not stop with its context")
			}
		})
	}
}
