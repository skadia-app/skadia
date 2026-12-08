package osm

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
)

const brouterSegmentsURL = "https://brouter.de/brouter/segments4"

// BRouterTileIDs computes the 5x5 degree BRouter tile IDs that cover the given regions.
func BRouterTileIDs(regions []Region) []string {
	seen := make(map[string]bool)
	var tiles []string
	for _, reg := range regions {
		minLon := int(math.Floor(reg.MinLon/5)) * 5
		minLat := int(math.Floor(reg.MinLat/5)) * 5
		maxLon := int(math.Ceil(reg.MaxLon/5)) * 5
		maxLat := int(math.Ceil(reg.MaxLat/5)) * 5
		for lon := minLon; lon < maxLon; lon += 5 {
			for lat := minLat; lat < maxLat; lat += 5 {
				id := formatBRouterTileID(lon, lat)
				if !seen[id] {
					seen[id] = true
					tiles = append(tiles, id)
				}
			}
		}
	}
	return tiles
}

func formatBRouterTileID(lon, lat int) string {
	lonPrefix := "E"
	if lon < 0 {
		lonPrefix = "W"
		lon = -lon
	}
	latPrefix := "N"
	if lat < 0 {
		latPrefix = "S"
		lat = -lat
	}
	return fmt.Sprintf("%s%d_%s%d", lonPrefix, lon, latPrefix, lat)
}

// CellOutcome is the result of one grid cell in a downloader run.
type CellOutcome string

// Cell outcomes. A failed cell never counts as NoData: only an explicit
// "not found" from the server means that the cell has no data.
const (
	CellDownloaded CellOutcome = "downloaded"
	CellSkipped    CellOutcome = "skipped" // already present on disk
	CellNoData     CellOutcome = "no_data" // the server has no file for the cell
	CellFailed     CellOutcome = "failed"
)

// SegmentOutcome is the outcome of one segment cell.
type SegmentOutcome struct {
	Tile    string
	Outcome CellOutcome
	// Bytes is the size of the file written (downloaded) or found (skipped).
	Bytes int64
	// Err is set for CellFailed.
	Err error
}

// SegmentDownloadOptions configures DownloadSegments. Zero values take the
// defaults.
type SegmentDownloadOptions struct {
	// BaseURL of the segment files; "" = the default segment server.
	BaseURL string
	// Client is the download client; nil = a client allowing only the host
	// of BaseURL.
	Client *httpfetch.Client
	// Workers is the number of parallel downloads (default 3).
	Workers int
	// Attempts per cell (default 2); a "not found" is never retried.
	Attempts int
	// RetryDelay between attempts (default 5 s); the wait ends with ctx.
	RetryDelay time.Duration
	// Progress is called with (cells finished, total). May be nil.
	Progress func(done, total int)
}

// minSegmentBytesWithoutLength is the smallest file accepted when the server
// sent no Content-Length. Valid segments of sparse cells have a few kB; a
// response with a length is checked against that length only.
const minSegmentBytesWithoutLength = 1024

// DownloadSegments downloads the segment files of tiles into outputDir and
// returns one outcome per tile, in the order of tiles. Present files are
// skipped. A cell the server does not have (404/410) is CellNoData; every
// other problem is CellFailed with the error, and the other cells continue.
//
// The returned error is set only when the run as a whole stopped: the output
// directory cannot be created, or ctx ended. In the latter case the outcomes
// of cells that did not finish are CellFailed with the context error.
func DownloadSegments(ctx context.Context, tiles []string, outputDir string, opts SegmentDownloadOptions) ([]SegmentOutcome, error) {
	if opts.BaseURL == "" {
		opts.BaseURL = brouterSegmentsURL
	}
	if opts.Client == nil {
		opts.Client = httpfetch.New(httpfetch.Options{AllowedHosts: []string{httpfetch.HostOf(opts.BaseURL)}})
	}
	if opts.Workers <= 0 {
		opts.Workers = 3
	}
	if opts.Attempts <= 0 {
		opts.Attempts = 2
	}
	if opts.RetryDelay <= 0 {
		opts.RetryDelay = 5 * time.Second
	}
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir %s: %w", outputDir, err)
	}

	total := len(tiles)
	outcomes := make([]SegmentOutcome, total)
	var done atomic.Int32
	finish := func() {
		n := done.Add(1)
		if opts.Progress != nil {
			opts.Progress(int(n), total)
		}
	}

	var g errgroup.Group
	g.SetLimit(opts.Workers)
	for i, tileID := range tiles {
		outcomes[i] = SegmentOutcome{Tile: tileID, Outcome: CellFailed, Err: context.Canceled}
		g.Go(func() error {
			if err := ctx.Err(); err != nil {
				outcomes[i].Err = err
				return nil
			}
			outcomes[i] = downloadSegmentCell(ctx, opts, tileID, outputDir)
			finish()
			return nil
		})
	}
	_ = g.Wait()

	var counts [4]int
	for _, o := range outcomes {
		switch o.Outcome {
		case CellDownloaded:
			counts[0]++
		case CellSkipped:
			counts[1]++
		case CellNoData:
			counts[2]++
		default:
			counts[3]++
		}
	}
	slog.Info("brouter download: complete", "downloaded", counts[0], "skipped", counts[1],
		"no_data", counts[2], "failed", counts[3], "total", total)
	if err := ctx.Err(); err != nil {
		return outcomes, err
	}
	return outcomes, nil
}

func downloadSegmentCell(ctx context.Context, opts SegmentDownloadOptions, tileID, outputDir string) SegmentOutcome {
	out := SegmentOutcome{Tile: tileID}
	outPath := filepath.Join(outputDir, tileID+".rd5")
	if info, err := os.Stat(outPath); err == nil && info.Size() > 0 {
		out.Outcome, out.Bytes = CellSkipped, info.Size()
		return out
	}
	url := fmt.Sprintf("%s/%s.rd5", opts.BaseURL, tileID)
	var lastErr error
	for attempt := range opts.Attempts {
		if attempt > 0 {
			t := time.NewTimer(opts.RetryDelay)
			select {
			case <-ctx.Done():
				t.Stop()
				out.Outcome, out.Err = CellFailed, ctx.Err()
				return out
			case <-t.C:
			}
		}
		n, err := downloadSegmentFile(ctx, opts.Client, url, outPath)
		if err == nil {
			out.Outcome, out.Bytes = CellDownloaded, n
			return out
		}
		if httpfetch.IsNotFound(err) {
			out.Outcome = CellNoData
			return out
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
	}
	slog.Warn("brouter download: tile failed", "tile", tileID, "error", lastErr)
	out.Outcome, out.Err = CellFailed, lastErr
	return out
}

// downloadSegmentFile writes url to outPath through a temp file and a rename.
func downloadSegmentFile(ctx context.Context, client *httpfetch.Client, url, outPath string) (int64, error) {
	resp, err := client.Get(ctx, url)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	tmpPath := outPath + ".tmp"
	f, err := os.Create(tmpPath)
	if err != nil {
		return 0, err
	}
	written, err := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(tmpPath)
		return 0, err
	}
	// Verify completeness: a partial download (proxy timeout, connection
	// reset) would leave a truncated file the router cannot read.
	if resp.ContentLength >= 0 && written != resp.ContentLength {
		os.Remove(tmpPath)
		return 0, fmt.Errorf("incomplete download: got %d bytes, expected %d: %s", written, resp.ContentLength, url)
	}
	if resp.ContentLength < 0 && written < minSegmentBytesWithoutLength {
		os.Remove(tmpPath)
		return 0, fmt.Errorf("download too small (%d bytes) and no length announced: %s", written, url)
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		os.Remove(tmpPath)
		return 0, err
	}
	return written, nil
}

// DownloadResult holds the outcome counts of a segment download run.
type DownloadResult struct {
	Downloaded int
	Skipped    int
	Failed     int
	Total      int
}

// DownloadBRouterSegments downloads rd5 segment files from brouter.de.
//
// Deprecated: wrapper with counters for the legacy handler; use
// DownloadSegments for per-cell outcomes. Cells the server does not have are
// counted as Failed here.
func DownloadBRouterSegments(ctx context.Context, tiles []string, outputDir string,
	progressFn func(downloaded, total int)) (DownloadResult, error) {
	outcomes, err := DownloadSegments(ctx, tiles, outputDir, SegmentDownloadOptions{Progress: progressFn})
	if err != nil {
		return DownloadResult{}, err
	}
	res := DownloadResult{Total: len(tiles)}
	for _, o := range outcomes {
		switch o.Outcome {
		case CellDownloaded:
			res.Downloaded++
		case CellSkipped:
			res.Skipped++
		default:
			res.Failed++
		}
	}
	return res, nil
}
