package osm

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// downloadWithProgress downloads a file and calls progress(downloaded, total).
func downloadWithProgress(ctx context.Context, url, destPath string, progress func(downloaded, total int64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed: HTTP %d", resp.StatusCode)
	}

	total := resp.ContentLength
	// Exclusive creation retains normal file permissions and the process umask.
	tmpPath := filepath.Join(filepath.Dir(destPath), "."+filepath.Base(destPath)+"-"+rand.Text()+".part")
	f, err := os.OpenFile(tmpPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if info, err := os.Stat(destPath); err == nil {
		if err := f.Chmod(info.Mode().Perm()); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	var downloaded int64
	var lastProgressAt time.Time
	buf := make([]byte, 256*1024)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			downloaded += int64(n)
			if time.Since(lastProgressAt) >= 2*time.Second {
				progress(downloaded, total)
				lastProgressAt = time.Now()
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", destPath, err)
	}
	if err := os.Rename(f.Name(), destPath); err != nil {
		return fmt.Errorf("replace %s: %w", destPath, err)
	}
	progress(downloaded, total) // Final update
	return nil
}

// prepareRegionSource resolves the source path and downloads it only when needed.
func (p *Pipeline) prepareRegionSource(ctx context.Context, reg Region, config PipelineConfig,
	reporter ProgressReporter) (string, bool) {
	// === Phase 1: Download PBF ===
	reporter.SetPhase("download")
	reporter.SetProgress(0)

	pbfPath := filepath.Join(p.DataDir, reg.ID+"-latest.osm.pbf")
	if config.SourcePath != "" {
		pbfPath = config.SourcePath
	}
	const maxPBFAge = 7 * 24 * time.Hour

	skipDownload := false
	if config.LocalPBFOnly {
		if _, statErr := os.Stat(pbfPath); statErr != nil {
			slog.Error("osm import: source file missing", "region", reg.ID, "path", pbfPath, "error", statErr)
			reportPipelineFailure(reporter, CodeSourceMissing, map[string]any{
				"region_id": reg.ID,
				"file":      filepath.Base(pbfPath),
			}, fmt.Sprintf("Quelldatei fehlt: %s", filepath.Base(pbfPath)))
			return "", false
		}
		skipDownload = true
	} else if info, statErr := os.Stat(pbfPath); statErr == nil {
		age := time.Since(info.ModTime())
		if age < maxPBFAge {
			slog.Info("osm import: reusing existing PBF",
				"region", reg.ID, "age", age.Round(time.Hour), "size", info.Size())
			skipDownload = true
		}
	}

	if !skipDownload {
		// Require free disk space of at least eight times the PBF size.
		var stat syscall.Statfs_t
		if sysErr := syscall.Statfs(p.DataDir, &stat); sysErr == nil && !config.SkipDiskCheck {
			freeBytes := stat.Bavail * uint64(stat.Bsize)
			requiredBytes := uint64(reg.SizeMB) * 1024 * 1024 * 8
			if freeBytes < requiredBytes {
				slog.Error("osm import: insufficient disk space",
					"free_mb", freeBytes/1024/1024,
					"required_mb", requiredBytes/1024/1024,
					"region", reg.ID)
				freeMB := freeBytes / 1024 / 1024
				requiredMB := requiredBytes / 1024 / 1024
				reportPipelineFailure(reporter, "osm.import.insufficient_disk_space", map[string]any{
					"free_mb":     freeMB,
					"required_mb": requiredMB,
					"region_id":   reg.ID,
				}, fmt.Sprintf("Zu wenig Speicherplatz: %d MB frei, ~%d MB benötigt", freeMB, requiredMB))
				return "", false
			}
		}

		slog.Info("osm import: downloading", "region", reg.ID, "url", reg.URL)
		if err := downloadWithProgress(ctx, reg.URL, pbfPath, func(downloaded, total int64) {
			if total > 0 {
				reporter.SetProgress(downloaded)
			}
		}); err != nil {
			slog.Error("osm import: download failed", "region", reg.ID, "error", err)
			reportPipelineFailure(reporter, "osm.import.download_failed", map[string]any{
				"region_id": reg.ID,
				"label":     reg.Label,
				"error":     err.Error(),
			}, fmt.Sprintf("Download fehlgeschlagen (%s): %s", reg.Label, err.Error()))
			return "", false
		}
	}

	return pbfPath, true
}
